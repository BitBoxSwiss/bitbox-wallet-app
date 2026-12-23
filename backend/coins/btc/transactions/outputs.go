// SPDX-License-Identifier: Apache-2.0

package transactions

import (
	"slices"
	"sync"

	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/accounts"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/blockchain"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/coin"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/errp"
	btcd "github.com/btcsuite/btcd/blockchain"
	"github.com/btcsuite/btcd/btcutil/v2"
	"github.com/btcsuite/btcd/chainhash/v2"
	"github.com/btcsuite/btcd/wire/v2"
)

// eligibleFunding checks the funding transaction independently of whether op has been spent.
// For local change, each ancestor input must still be reserved exclusively by its signed spender.
func (transactions *Transactions) eligibleFunding(db *spendView, op wire.OutPoint, visiting map[wire.OutPoint]bool) (bool, Confirmation, error) {
	info, err := db.TxInfo(op.Hash)
	if err != nil || db.conflicted[op.Hash] || info.Tx == nil || uint64(op.Index) >= uint64(len(info.Tx.TxOut)) {
		return false, Confirmation{}, err
	}
	conf, err := info.Confirmation(transactions.headers)
	if err != nil {
		return false, conf, err
	}
	if info.Inclusion == nil {
		return false, conf, nil
	}
	if _, err := transactions.outputTotal(info.Tx); err != nil {
		return false, conf, err
	}
	if conf.Status == accounts.SPVVerified {
		mature := !btcd.IsCoinBaseTx(info.Tx) || conf.Count >= int(transactions.net.CoinbaseMaturity)
		return mature, conf, nil
	}
	if info.LocalChange == nil || *info.LocalChange != int(op.Index) || visiting[op] || len(info.Tx.TxIn) == 0 {
		return false, conf, nil
	}
	visiting[op] = true
	defer delete(visiting, op)
	for _, in := range info.Tx.TxIn {
		parent := in.PreviousOutPoint
		output, err := db.Output(parent)
		if err != nil || output == nil {
			return false, conf, err
		}
		spenders, err := db.Spenders(parent)
		if err != nil || len(spenders) != 1 || spenders[0] != op.Hash {
			return false, conf, err
		}
		eligible, _, err := transactions.eligibleFunding(db, parent, visiting)
		if err != nil || !eligible {
			return false, conf, err
		}
	}
	return true, conf, nil
}

func (transactions *Transactions) walletOutputs() (map[wire.OutPoint]*SpendableOutput, *accounts.Balance, error) {
	var available, incoming btcutil.Amount
	outputs, err := DBView(transactions.db, func(db DBTxInterface) (map[wire.OutPoint]*SpendableOutput, error) {
		view, err := transactions.spendView(db)
		if err != nil {
			return nil, err
		}
		indexed, err := db.Outputs()
		if err != nil {
			return nil, err
		}
		result := map[wire.OutPoint]*SpendableOutput{}
		for op, output := range indexed {
			spenders, err := view.Spenders(op)
			if err != nil {
				return nil, err
			}
			if len(spenders) > 0 || view.conflicted[op.Hash] {
				continue
			}
			eligible, conf, err := transactions.eligibleFunding(view, op, map[wire.OutPoint]bool{})
			if err != nil {
				return nil, err
			}
			if eligible {
				if err := transactions.addAmount(&available, output.Value); err != nil {
					return nil, err
				}
				result[op] = &SpendableOutput{TxOut: output, HeaderTimestamp: conf.Timestamp}
			} else if conf.Status != accounts.SPVFailed {
				if err := transactions.addAmount(&incoming, output.Value); err != nil {
					return nil, err
				}
			}
		}
		return result, nil
	})
	if err != nil {
		return nil, nil, err
	}
	return outputs, accounts.NewBalance(coin.NewAmountFromInt64(int64(available)), coin.NewAmountFromInt64(int64(incoming))), nil
}

// Recheck funding after device approval, since the chain or wallet history may have changed.
func (transactions *Transactions) checkSignedInputs(tx *wire.MsgTx) error {
	db, err := transactions.db.Begin(false)
	if err != nil {
		return err
	}
	defer db.Rollback()
	view, err := transactions.spendView(db)
	if err != nil {
		return err
	}
	total, err := transactions.outputTotal(tx)
	if err != nil {
		return err
	}
	var inputs btcutil.Amount
	for _, in := range tx.TxIn {
		parent := in.PreviousOutPoint
		output, err := db.Output(parent)
		if err != nil {
			return err
		}
		spenders, err := view.Spenders(parent)
		if err != nil {
			return err
		}
		eligible, _, err := transactions.eligibleFunding(view, parent, map[wire.OutPoint]bool{})
		if err != nil {
			return err
		}
		if output == nil || !eligible || len(spenders) > 0 {
			return errp.Newf("input %s is no longer spendable", parent)
		}
		if err := transactions.addAmount(&inputs, output.Value); err != nil {
			return err
		}
	}
	if len(tx.TxIn) == 0 || total > inputs {
		return errp.New("invalid signed transaction funding")
	}
	return nil
}

// SubmitSigned broadcasts the signed transaction and caches its wallet outputs on success.
func (transactions *Transactions) SubmitSigned(tx *wire.MsgTx, change int, owned []uint32) error {
	if change < -1 || change >= len(tx.TxOut) || change >= 0 && !slices.Contains(owned, uint32(change)) {
		return errp.New("invalid signed change output")
	}
	for _, i := range owned {
		if uint64(i) >= uint64(len(tx.TxOut)) {
			return errp.New("invalid signed wallet output")
		}
	}
	if err := transactions.checkSignedInputs(tx); err != nil {
		return err
	}
	if err := transactions.blockchain.TransactionBroadcast(tx); err != nil {
		return err
	}

	hash := tx.TxHash()
	err := DBUpdate(transactions.db, func(db DBTxInterface) error {
		if err := db.PutBroadcast(tx, change); err != nil {
			return err
		}
		for _, index := range owned {
			if err := db.PutOutput(wire.OutPoint{Hash: hash, Index: index}, tx.TxOut[index]); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		// The send succeeded. History sync can recover the transaction, but
		// without the local change index its outputs must wait for verification.
		transactions.log.WithError(err).Error("Failed to cache broadcast transaction")
		return nil
	}
	transactions.onChange()
	return nil
}

// BroadcastsAtStartup tracks cached sends that no address history has reported.
// Wait for all wallet scripts before treating an unreported send as withdrawn.
type BroadcastsAtStartup struct {
	mu        sync.Mutex
	remaining map[chainhash.Hash]map[blockchain.ScriptHashHex]bool
}

// LoadBroadcasts snapshots the previous session so a late subscription response
// cannot release an input reserved by a new send.
func LoadBroadcasts(db DBInterface) (*BroadcastsAtStartup, error) {
	return DBView(db, func(tx DBTxInterface) (*BroadcastsAtStartup, error) {
		hashes, err := tx.UnreportedBroadcasts()
		if err != nil || len(hashes) == 0 {
			return nil, err
		}
		pending := &BroadcastsAtStartup{remaining: make(map[chainhash.Hash]map[blockchain.ScriptHashHex]bool)}
		for _, hash := range hashes {
			info, err := tx.TxInfo(hash)
			if err != nil {
				return nil, err
			}
			if info.Tx == nil {
				return nil, errp.Newf("missing cached broadcast %s", hash)
			}
			scripts := make(map[blockchain.ScriptHashHex]bool)
			for _, in := range info.Tx.TxIn {
				output, err := tx.KnownOutput(in.PreviousOutPoint)
				if err != nil {
					return nil, err
				}
				if output != nil {
					scripts[getScriptHashHex(output)] = true
				}
			}
			for i := range info.Tx.TxOut {
				output, err := tx.Output(wire.OutPoint{Hash: hash, Index: uint32(i)})
				if err != nil {
					return nil, err
				}
				if output != nil {
					scripts[getScriptHashHex(output)] = true
				}
			}
			pending.remaining[hash] = scripts
		}
		return pending, nil
	})
}

// AddressSynced also handles unchanged histories, which never call UpdateAddressHistory.
func (pending *BroadcastsAtStartup) AddressSynced(db DBInterface, address blockchain.ScriptHashHex) error {
	if pending == nil {
		return nil
	}
	pending.mu.Lock()
	defer pending.mu.Unlock()
	for hash, scripts := range pending.remaining {
		delete(scripts, address)
		if len(scripts) != 0 {
			continue
		}
		if err := DBUpdate(db, func(tx DBTxInterface) error { return tx.DeleteIfUnreported(hash) }); err != nil {
			return err
		}
		delete(pending.remaining, hash)
	}
	return nil
}
