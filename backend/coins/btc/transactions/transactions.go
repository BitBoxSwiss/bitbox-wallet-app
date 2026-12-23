// SPDX-License-Identifier: Apache-2.0

package transactions

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/accounts"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/blockchain"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/headers"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/util"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/coin"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/errp"
	btcdBlockchain "github.com/btcsuite/btcd/blockchain"
	"github.com/btcsuite/btcd/btcutil/v2"
	"github.com/btcsuite/btcd/chaincfg/v2"
	"github.com/btcsuite/btcd/chainhash/v2"
	"github.com/btcsuite/btcd/mempool"
	"github.com/btcsuite/btcd/wire/v2"
	"github.com/sirupsen/logrus"
)

// NumConfirmationsComplete is the depth at which the wallet considers a transaction complete.
const NumConfirmationsComplete = 6

// SpendableOutput is an unspent coin.
type SpendableOutput struct {
	TxOut           *wire.TxOut
	HeaderTimestamp *time.Time
}

// ScriptHashHex returns the hash of the PkScript of the output, in hex format.
func (txOut *SpendableOutput) ScriptHashHex() blockchain.ScriptHashHex {
	return getScriptHashHex(txOut.TxOut)
}

func getScriptHashHex(txOut *wire.TxOut) blockchain.ScriptHashHex {
	return blockchain.NewScriptHashHex(txOut.PkScript)
}

func ensureTxHash(txHash chainhash.Hash, tx *wire.MsgTx) error {
	if tx == nil {
		return errp.Newf("missing transaction %s", txHash)
	}
	actualTxHash := tx.TxHash()
	if actualTxHash != txHash {
		return errp.New("transaction hash mismatch")
	}
	return nil
}

// Interface is the interface for the Transactions struct.
//
//go:generate moq -pkg mocks -out mocks/transactions.go . Interface
type Interface interface {
	// Balance computes the confirmed and unconfirmed balance of the account.
	Balance() (*accounts.Balance, error)

	// Close cleans up when finished using.
	Close()

	// SpendableOutputs includes verified funding and eligible locally signed change.
	SpendableOutputs() (map[wire.OutPoint]*SpendableOutput, error)

	SubmitSigned(tx *wire.MsgTx, change int, owned []uint32) error

	// Transactions returns an ordered list of transactions.
	Transactions(isChange func(blockchain.ScriptHashHex) bool) (accounts.OrderedTransactions, error)

	// UpdateAddressHistory should be called when initializing a wallet address, or when the history of
	// an address changes (a new transaction that touches it appears or disappears). The transactions
	// are downloaded and indexed.
	UpdateAddressHistory(scriptHashHex blockchain.ScriptHashHex, txs []*blockchain.TxInfo) error
}

// Transactions handles wallet transactions: keeping an index of the transactions, inputs, (unspent)
// outputs, etc.
type Transactions struct {
	net     *chaincfg.Params
	db      DBInterface
	headers headers.Interface

	verifyWake          chan struct{}
	deferredReconcile   atomic.Bool
	proofRefreshPending atomic.Bool
	quit                chan struct{}

	unsubscribeHeadersEvent func()

	onChange   func()
	blockchain blockchain.Interface
	notifier   accounts.Notifier
	log        *logrus.Entry

	closeOnce sync.Once
}

// NewTransactions creates a new instance of Transactions.
func NewTransactions(
	net *chaincfg.Params,
	db DBInterface,
	headers headers.Interface,
	onChange func(),
	blockchain blockchain.Interface,
	notifier accounts.Notifier,
	log *logrus.Entry,
) *Transactions {
	transactions := &Transactions{
		net:        net,
		verifyWake: make(chan struct{}, 1),
		quit:       make(chan struct{}),
		db:         db,
		headers:    headers,

		onChange:   onChange,
		blockchain: blockchain,
		notifier:   notifier,
		log:        log.WithFields(logrus.Fields{"group": "transactions", "net": net.Name}),
	}
	transactions.unsubscribeHeadersEvent = headers.SubscribeEvent(transactions.onHeadersEvent)
	go transactions.runVerifier()
	return transactions
}

// Close cleans up when finished using.
func (transactions *Transactions) Close() {
	transactions.closeOnce.Do(func() {
		close(transactions.quit)
		transactions.unsubscribeHeadersEvent()
	})
}

func (transactions *Transactions) isClosed() bool {
	select {
	case <-transactions.quit:
		return true
	default:
		return false
	}
}

// SpendableOutputs returns eligible unspent outputs, including designated local change.
func (transactions *Transactions) SpendableOutputs() (map[wire.OutPoint]*SpendableOutput, error) {
	outputs, _, err := transactions.walletOutputs()
	return outputs, err
}

// A history update reads other addresses only when their confirmation
// claims conflict. Transactions sharing an address reuse its indexed history.
type historyUpdate struct {
	db      DBTxInterface
	address blockchain.ScriptHashHex
	others  map[string]map[chainhash.Hash]*blockchain.TxInfo
}

func (u *historyUpdate) otherReport(address string, hash chainhash.Hash) (*blockchain.TxInfo, error) {
	if u.others[address] == nil {
		history, err := u.db.AddressHistory(blockchain.ScriptHashHex(address))
		if err != nil {
			return nil, err
		}
		entries := make(map[chainhash.Hash]*blockchain.TxInfo, len(history))
		for _, entry := range history {
			entries[entry.TXHash.Hash()] = entry
		}
		u.others[address] = entries
	}
	return u.others[address][hash], nil
}

// putTx applies one address's report, or nil when the address drops the transaction.
// Keep a reported height while any history still claims it. Even a verified
// payment needs that height if a reorg invalidates the proof. Once the last
// claim is gone, check the highest remaining reported height.
func (u *historyUpdate) putTx(info *DBTxInfo, report *blockchain.TxInfo) error {
	if info.Height > 0 && info.Inclusion != nil {
		if report != nil && report.Height == info.Height {
			return nil
		}
		for other := range info.Addresses {
			if other == string(u.address) {
				continue
			}
			entry, err := u.otherReport(other, info.TxHash)
			if err != nil {
				return err
			}
			if entry == nil {
				continue
			}
			if entry.Height == info.Height {
				return nil
			}
			if report == nil || entry.Height > report.Height {
				report = entry
			}
		}
	}
	if report == nil {
		return nil
	}
	return u.db.PutTx(info.TxHash, info.Tx, report.Height)
}

// remove drops the address association and reports whether to clear the
// notification after the DB update commits.
func (u *historyUpdate) remove(hash chainhash.Hash) (bool, error) {
	info, err := u.db.RemoveAddressFromTx(hash, u.address)
	if err != nil || info == nil {
		return false, errp.WithMessage(err, "failed to remove address from tx")
	}
	if len(info.Addresses) != 0 {
		return false, u.putTx(info, nil)
	}
	// A withdrawal cannot undo a verified spend. Recheck a legacy proof
	// at its recorded height while its inputs remain reserved.
	if info.LegacyHeight > 0 || info.Inclusion.HasProof() {
		return false, u.db.PutTx(hash, info.Tx, 0)
	}
	return true, u.db.DeleteTx(hash)
}

// UpdateAddressHistory should be called when initializing a wallet address, or when the history of
// an address changes (a new transaction that touches it appears or disappears). The transactions
// are downloaded and indexed.
func (transactions *Transactions) UpdateAddressHistory(scriptHashHex blockchain.ScriptHashHex, txs []*blockchain.TxInfo) error {
	if transactions.isClosed() {
		transactions.log.Debug("UpdateAddressHistory after the instance was closed")
		return nil
	}
	var historyChanged bool
	var removed []chainhash.Hash
	err := DBUpdate(transactions.db, func(dbTx DBTxInterface) error {
		// Track the previous report for each incoming transaction. A nil
		// entry means it was absent from the last history.
		previous := make(map[chainhash.Hash]*blockchain.TxInfo, len(txs))
		for _, report := range txs {
			previous[report.TXHash.Hash()] = nil
		}
		if len(previous) != len(txs) {
			return errp.New("duplicate tx ids in address history returned by server")
		}
		previousHistory, err := dbTx.AddressHistory(scriptHashHex)
		if err != nil {
			return err
		}
		update := &historyUpdate{
			db:      dbTx,
			address: scriptHashHex,
			others:  make(map[string]map[chainhash.Hash]*blockchain.TxInfo),
		}
		for _, entry := range previousHistory {
			hash := entry.TXHash.Hash()
			if _, present := previous[hash]; present {
				previous[hash] = entry
				continue
			}
			historyChanged = true
			clearNotification, err := update.remove(hash)
			if err != nil {
				return err
			}
			if clearNotification {
				removed = append(removed, hash)
			}
		}

		if err := dbTx.PutAddressHistory(scriptHashHex, txs); err != nil {
			return err
		}
		txsToCheck := map[chainhash.Hash]*wire.MsgTx{}
		newOutputs := map[wire.OutPoint]struct{}{}
		for _, report := range txs {
			txHash := report.TXHash.Hash()
			prior := previous[txHash]
			if prior != nil && prior.Height == report.Height {
				// History and its indexes were committed atomically for this address.
				continue
			}
			historyChanged = true
			info, err := transactions.getTransactionCached(dbTx, txHash)
			if err != nil {
				return err
			}
			if err := update.putTx(info, report); err != nil {
				return err
			}
			if err := dbTx.AddAddressToTx(txHash, scriptHashHex); err != nil {
				return err
			}
			for index, txOut := range info.Tx.TxOut {
				if getScriptHashHex(txOut) != scriptHashHex {
					continue
				}
				outPoint := wire.OutPoint{Hash: txHash, Index: uint32(index)}
				output, _, err := dbTx.KnownOutput(outPoint)
				if err != nil {
					return err
				}
				if output == nil {
					newOutputs[outPoint] = struct{}{}
				}
				if err := dbTx.PutOutput(outPoint, txOut); err != nil {
					return errp.WithMessage(err, "failed to store the transaction output")
				}
			}
			// Existing entries are only rechecked when a newly discovered wallet output
			// reveals an owned input. There is no retroactive validation of cached history.
			if prior == nil {
				txsToCheck[txHash] = info.Tx
			}
		}
		// Resolve ownership after indexing the whole history, since parents and children can
		// arrive in either order. Invalid signatures roll back all changes before notification.
		return transactions.verifyHistorySignatures(dbTx, txsToCheck, newOutputs)
	})
	if err != nil {
		return errp.WithMessage(err, "failed to update address history")
	}
	for _, txHash := range removed {
		if err := transactions.notifier.Delete(txHash[:]); err != nil {
			transactions.log.WithError(err).Error("Failed notifier.Delete")
		}
	}
	for _, report := range txs {
		if err := transactions.notifier.Put(report.TXHash[:]); err != nil {
			transactions.log.WithError(err).Error("Failed notifier.Put")
		}
	}
	if historyChanged {
		transactions.wakeVerifier()
	}
	return nil
}

func (transactions *Transactions) getTransactionCached(
	dbTx DBTxInterface,
	txHash chainhash.Hash,
) (*DBTxInfo, error) {
	txInfo, err := dbTx.TxInfo(txHash)
	if err != nil {
		return nil, errp.WithMessage(err, "failed to retrieve transaction info")
	}

	if txInfo.Tx == nil {
		txInfo.Tx, err = transactions.blockchain.TransactionGet(txHash)
		if err != nil {
			return nil, errp.WithMessage(err, "TransactionGet failed")
		}
	}
	if err := ensureTxHash(txHash, txInfo.Tx); err != nil {
		return nil, err
	}
	if _, err := transactions.outputTotal(txInfo.Tx); err != nil {
		return nil, err
	}
	return txInfo, nil
}

// Balance computes the confirmed and unconfirmed balance of the account.
func (transactions *Transactions) Balance() (*accounts.Balance, error) {
	_, balance, err := transactions.walletOutputs()
	return balance, err
}

func (transactions *Transactions) outputToAddress(pkScript []byte) string {
	extractedAddress, err := util.AddressFromPkScript(pkScript, transactions.net)
	// unknown addresses and multisig scripts ignored.
	if err != nil {
		return "<unknown address>"
	}
	return extractedAddress.String()
}

// txInfo computes additional information to display to the user (type of tx, fee paid, etc.).
func (transactions *Transactions) txInfo(
	dbTx DBTxInterface,
	txInfo *DBTxInfo,
	isChange func(blockchain.ScriptHashHex) bool) (*accounts.TransactionData, error) {
	var sumOurInputs btcutil.Amount
	var result btcutil.Amount
	allInputsOurs := true
	missingFunding := false
	for _, txIn := range txInfo.Tx.TxIn {
		spentOut, removed, err := dbTx.KnownOutput(txIn.PreviousOutPoint)
		if err != nil {
			return nil, err
		}
		// A withdrawn receipt still identifies our input but leaves a gap in the balance history.
		missingFunding = missingFunding || removed
		if spentOut != nil {
			if err := transactions.addAmount(&sumOurInputs, spentOut.Value); err != nil {
				return nil, err
			}
		} else {
			allInputsOurs = false
		}
	}
	sumAllOutputs, err := transactions.outputTotal(txInfo.Tx)
	if err != nil {
		return nil, err
	}
	// Both wallet subtotals are disjoint subsets of the checked output total.
	var sumOurReceive, sumOurChange btcutil.Amount
	receiveAddresses := []accounts.AddressAndAmount{}
	sendAddresses := []accounts.AddressAndAmount{}
	allOutputsOurs := true
	for index, txOut := range txInfo.Tx.TxOut {
		output, err := dbTx.Output(wire.OutPoint{
			Hash:  txInfo.TxHash,
			Index: uint32(index),
		})
		if err != nil {
			return nil, errp.WithMessage(err, "Output() failed")
		}
		addressAndAmount := accounts.AddressAndAmount{
			Address: transactions.outputToAddress(txOut.PkScript),
			Amount:  coin.NewAmountFromInt64(txOut.Value),
			Ours:    output != nil,
		}
		if output != nil {
			receiveAddresses = append(receiveAddresses, addressAndAmount)
			if isChange(getScriptHashHex(output)) {
				sumOurChange += btcutil.Amount(txOut.Value)
			} else {
				sumOurReceive += btcutil.Amount(txOut.Value)
				sendAddresses = append(sendAddresses, addressAndAmount)
			}
		} else {
			allOutputsOurs = false
			sendAddresses = append(sendAddresses, addressAndAmount)
		}
	}

	btcutilTx := btcutil.NewTx(txInfo.Tx)
	vsize := mempool.GetTxVirtualSize(btcutilTx)

	var addresses []accounts.AddressAndAmount
	var txType accounts.TxType
	var feeP *coin.Amount
	var feeRatePerKbP *btcutil.Amount
	if allInputsOurs {
		if sumAllOutputs > sumOurInputs {
			return nil, errp.New("transaction outputs exceed wallet inputs")
		}
		feeValue := sumOurInputs - sumAllOutputs
		fee := coin.NewAmountFromInt64(int64(feeValue))
		feeP = &fee
		// Even the Litecoin monetary limit times 1000 fits in int64.
		feeRatePerKb := feeValue * 1000 / btcutil.Amount(vsize)
		feeRatePerKbP = &feeRatePerKb
		addresses = sendAddresses
		if allOutputsOurs {
			txType = accounts.TxTypeSendSelf
			// Money sent from our wallet to our wallet
			result = sumOurReceive
		} else {
			// Money sent from our wallet to external address.
			txType = accounts.TxTypeSend
			result = sumAllOutputs - sumOurReceive - sumOurChange
		}
	} else {
		// If none of the inputs are ours, money was sent from external to our wallet.
		// If some input are ours, we determine the direction by whether the tx increases or
		// decreases our balance.
		result = sumOurReceive + sumOurChange - sumOurInputs
		if result >= 0 {
			txType = accounts.TxTypeReceive
			addresses = receiveAddresses
		} else {
			txType = accounts.TxTypeSend
			addresses = sendAddresses
			result = -result
		}

	}
	confirmation, err := txInfo.Confirmation(transactions.headers)
	if err != nil {
		return nil, err
	}
	numConfirmations := confirmation.Count

	status := accounts.TxStatusPending
	if numConfirmations >= NumConfirmationsComplete {
		status = accounts.TxStatusComplete
	}
	return &accounts.TransactionData{
		Fee:                      feeP,
		Timestamp:                confirmation.Timestamp,
		TxID:                     txInfo.TxHash.String(),
		InternalID:               txInfo.TxHash.String(),
		NumConfirmations:         numConfirmations,
		NumConfirmationsComplete: NumConfirmationsComplete,
		Height:                   confirmation.Height,
		SPVStatus:                confirmation.Status,
		MissingFunding:           missingFunding,
		Status:                   status,
		Type:                     txType,
		Amount:                   coin.NewAmountFromInt64(int64(result)),
		Addresses:                addresses,

		FeeRatePerKb:     feeRatePerKbP,
		VSize:            vsize,
		Size:             int64(txInfo.Tx.SerializeSize()),
		Weight:           btcdBlockchain.GetTransactionWeight(btcutilTx),
		CreatedTimestamp: txInfo.CreatedTimestamp,
		IsErc20:          false,
	}, nil
}

// Transactions returns an ordered list of transactions.
func (transactions *Transactions) Transactions(
	isChange func(blockchain.ScriptHashHex) bool) (accounts.OrderedTransactions, error) {
	return DBView(transactions.db, func(dbTx DBTxInterface) (accounts.OrderedTransactions, error) {
		view, err := transactions.spendView(dbTx)
		if err != nil {
			return nil, err
		}
		txs := []*accounts.TransactionData{}
		confirmedInputs := map[chainhash.Hash]bool{}
		txHashes, err := dbTx.Transactions()
		if err != nil {
			return nil, err
		}
		for _, txHash := range txHashes {
			txInfo, err := dbTx.TxInfo(txHash)
			if err != nil {
				return nil, err
			}
			txData, err := transactions.txInfo(dbTx, txInfo, isChange)
			if err != nil {
				return nil, err
			}
			if view.conflicted[txHash] {
				txData.Status = accounts.TxStatusFailed
				txData.Fee = nil
				txData.FeeRatePerKb = nil
			}
			// Settled legacy spends contribute to the confirmed balance even
			// though they have no SPV status.
			if txData.Height > 0 && txData.Status != accounts.TxStatusFailed {
				for _, input := range txInfo.Tx.TxIn {
					confirmedInputs[input.PreviousOutPoint.Hash] = true
				}
			}
			txs = append(txs, txData)
		}
		// An included spend proves its funding cannot be a mempool-only
		// payment, even if the server withdraws the parent's height.
		for i, hash := range txHashes {
			if txs[i].SPVStatus == accounts.SPVUnconfirmed && confirmedInputs[hash] {
				txs[i].SPVStatus = accounts.SPVAwaiting
			}
		}
		return accounts.NewOrderedTransactions(txs), nil
	})
}
