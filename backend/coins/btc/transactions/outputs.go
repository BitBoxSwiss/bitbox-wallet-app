// SPDX-License-Identifier: Apache-2.0

package transactions

import (
	"slices"

	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/accounts"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/errp"
	btcd "github.com/btcsuite/btcd/blockchain"
	"github.com/btcsuite/btcd/chainhash/v2"
	"github.com/btcsuite/btcd/wire/v2"
)

// eligibleFunding checks the funding transaction independently of whether op has been spent.
// For local change, each ancestor input must still be reserved exclusively by its signed spender.
func (transactions *Transactions) eligibleFunding(db DBTxInterface, op wire.OutPoint, visiting map[wire.OutPoint]bool) (bool, Confirmation, error) {
	info, err := db.TxInfo(op.Hash)
	if err != nil || info.Tx == nil || uint64(op.Index) >= uint64(len(info.Tx.TxOut)) {
		return false, Confirmation{}, err
	}
	conf, err := info.Confirmation(transactions.headers)
	if err != nil {
		return false, conf, err
	}
	if info.Inclusion == nil {
		if info.Height > 0 {
			return true, conf, nil
		}
		own, err := transactions.allInputsOurs(db, info.Tx)
		return own, conf, err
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

func (transactions *Transactions) walletOutputs() (map[wire.OutPoint]*SpendableOutput, int64, error) {
	var incoming int64
	available, err := DBView(transactions.db, func(db DBTxInterface) (map[wire.OutPoint]*SpendableOutput, error) {
		outputs, err := db.Outputs()
		if err != nil {
			return nil, err
		}
		result := map[wire.OutPoint]*SpendableOutput{}
		for op, output := range outputs {
			spent, err := transactions.isInputSpent(db, op)
			if err != nil {
				return nil, err
			}
			if spent {
				continue
			}
			eligible, conf, err := transactions.eligibleFunding(db, op, map[wire.OutPoint]bool{})
			if err != nil {
				return nil, err
			}
			if eligible {
				result[op] = &SpendableOutput{TxOut: output, HeaderTimestamp: conf.Timestamp}
			} else {
				incoming += output.Value
			}
		}
		return result, nil
	})
	return available, incoming, err
}

// checkSignedInputs accepts a reservation already held by this exact transaction.
func (transactions *Transactions) checkSignedInputs(db DBTxInterface, tx *wire.MsgTx) error {
	hash := tx.TxHash()
	for _, in := range tx.TxIn {
		parent := in.PreviousOutPoint
		output, err := db.Output(parent)
		if err != nil {
			return err
		}
		spenders, err := db.Spenders(parent)
		if err != nil {
			return err
		}
		eligible, _, err := transactions.eligibleFunding(db, parent, map[wire.OutPoint]bool{})
		if err != nil {
			return err
		}
		if output == nil || !eligible || len(spenders) > 1 || len(spenders) == 1 && spenders[0] != hash {
			return errp.Newf("input %s is no longer spendable", parent)
		}
	}
	return nil
}

// SubmitSigned reserves inputs and indexes the finalized wallet outputs before broadcasting.
func (transactions *Transactions) SubmitSigned(tx *wire.MsgTx, change int, owned []uint32) error {
	if change < -1 || change >= len(tx.TxOut) || change >= 0 && !slices.Contains(owned, uint32(change)) {
		return errp.New("invalid signed change output")
	}
	for _, i := range owned {
		if uint64(i) >= uint64(len(tx.TxOut)) {
			return errp.New("invalid signed wallet output")
		}
	}
	transactions.broadcastMu.Lock()
	defer transactions.broadcastMu.Unlock()
	hash := tx.TxHash()
	err := DBUpdate(transactions.db, func(db DBTxInterface) error {
		if err := transactions.checkSignedInputs(db, tx); err != nil {
			return err
		}
		info, err := db.TxInfo(hash)
		if err != nil {
			return err
		}
		if err := db.PutTx(hash, tx, info.Height, nil); err != nil {
			return err
		}
		if err := db.SetLocalChange(hash, change); err != nil {
			return err
		}
		for _, in := range tx.TxIn {
			if err := db.PutInput(in.PreviousOutPoint, hash); err != nil {
				return err
			}
		}
		for _, index := range owned {
			if err := db.PutOutput(wire.OutPoint{Hash: hash, Index: index}, tx.TxOut[index]); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	transactions.onChange()
	return transactions.broadcast(tx)
}

func (transactions *Transactions) broadcast(tx *wire.MsgTx) error {
	if err := transactions.blockchain.TransactionBroadcast(tx); err != nil {
		return errp.WithMessage(err, "signed transaction saved for broadcast retry")
	}
	return DBUpdate(transactions.db, func(db DBTxInterface) error { return db.MarkBroadcast(tx.TxHash()) })
}

// Retry only the original signed bytes, while the funding remains eligible. A concurrent
// acknowledgement or proof may already have cleared the marker.
func (transactions *Transactions) retryBroadcasts(hashes []chainhash.Hash) {
	if !transactions.broadcastMu.TryLock() {
		return
	}
	defer transactions.broadcastMu.Unlock()
	for _, hash := range hashes {
		if transactions.isClosed() {
			return
		}
		tx, err := DBView(transactions.db, func(db DBTxInterface) (*wire.MsgTx, error) {
			info, err := db.TxInfo(hash)
			if err != nil || !info.AwaitingBroadcast || info.Tx == nil || info.LocalChange == nil {
				return nil, err
			}
			return info.Tx, transactions.checkSignedInputs(db, info.Tx)
		})
		if err == nil && tx != nil {
			err = transactions.broadcast(tx)
		}
		if err != nil {
			transactions.log.WithError(err).Warn("retrying signed transaction broadcast")
		}
	}
}
