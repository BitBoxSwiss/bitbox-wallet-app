// SPDX-License-Identifier: Apache-2.0

package transactions

import (
	"errors"
	"time"

	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/accounts"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/blockchain"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/headers"
	btcd "github.com/btcsuite/btcd/blockchain"
	"github.com/btcsuite/btcd/chainhash/v2"
	"github.com/btcsuite/btcd/wire/v2"
)

// Confirmation is the wallet's effective view of the transaction on the active chain.
type Confirmation struct {
	Height, Count int
	Timestamp     *time.Time
	Status        accounts.SPVStatus
}

// Confirmation resolves stored evidence against the current local chain.
func (info *DBTxInfo) Confirmation(chain headers.Interface) (Confirmation, error) {
	proof := info.Inclusion
	result := Confirmation{Height: info.Height, Timestamp: info.HeaderTimestamp}
	if proof != nil {
		if proof.BlockHash == nil {
			if info.ProofHeight() <= 0 {
				return Confirmation{Status: accounts.SPVUnconfirmed}, nil
			}
			return Confirmation{Status: accounts.SPVAwaiting}, nil
		}
		result.Height = proof.Height
	} else if info.Height <= 0 {
		return result, nil
	}
	header, tip, err := chain.VerifiedHeaderByHeight(result.Height)
	if err != nil {
		return Confirmation{}, err
	}
	if proof != nil {
		if header == nil || header.BlockHash() != *proof.BlockHash {
			return Confirmation{Status: accounts.SPVAwaiting}, nil
		}
		if proof.Failed {
			return Confirmation{Status: accounts.SPVFailed}, nil
		}
		result.Status = accounts.SPVVerified
	}
	if header != nil {
		result.Count = tip - result.Height + 1
		result.Timestamp = &header.Timestamp
	}
	return result, nil
}

// HasSPVFailures reports rejected proofs immediately. Only check for omissions
// after address sync, allowing for a lagging server or a shallow reorg.
func HasSPVFailures(db DBTxInterface, chain headers.Interface, synced bool) (bool, error) {
	hashes, err := db.SPVWarningCandidates()
	if err != nil {
		return false, err
	}
	dependent := make(map[chainhash.Hash]bool)
	for i := 0; i < len(hashes); i++ {
		hash := hashes[i]
		info, err := db.TxInfo(hash)
		if err != nil {
			return false, err
		}
		conf, err := info.Confirmation(chain)
		if err != nil {
			return false, err
		}
		if conf.Status == accounts.SPVFailed {
			return true, nil
		}
		if !synced || !info.Withdrawn() && !dependent[hash] {
			continue
		}
		if conf.Status == accounts.SPVVerified && conf.Count >= NumConfirmationsComplete {
			return true, nil
		}
		// A confirmed spend of local change proves that the missing payment
		// was mined at least as early, even across a chain of local sends.
		if info.LocalChange != nil {
			spenders, err := db.Spenders(wire.OutPoint{Hash: hash, Index: uint32(*info.LocalChange)})
			if err != nil {
				return false, err
			}
			for _, spender := range spenders {
				if !dependent[spender] {
					dependent[spender] = true
					hashes = append(hashes, spender)
				}
			}
		}
	}
	return false, nil
}

func (transactions *Transactions) onHeadersEvent(event headers.Event) {
	if transactions.isClosed() {
		return
	}
	if event == headers.EventSyncing {
		_, tip, err := transactions.headers.VerifiedHeaderByHeight(0)
		if err != nil || tip < 0 {
			return
		}
	}
	if event == headers.EventReorg || transactions.deferredReconcile.Swap(false) {
		transactions.reconcileProofs(event == headers.EventReorg)
	}
	transactions.onChange()
	transactions.wakeVerifier()
}

// A withdrawal and a reorg can arrive in either order. Recheck the binding and
// remove a withdrawn spend in the same transaction that releases its inputs.
func (transactions *Transactions) reconcileProofs(reorg bool) {
	var removed []chainhash.Hash
	err := DBUpdate(transactions.db, func(db DBTxInterface) error {
		checked, err := db.CheckedTransactions()
		if err != nil {
			return err
		}
		for _, hash := range checked {
			info, err := db.TxInfo(hash)
			if err != nil {
				return err
			}
			proof := info.Inclusion
			if proof == nil || proof.BlockHash == nil {
				continue
			}
			header, tip, err := transactions.headers.VerifiedHeaderByHeight(proof.Height)
			if err != nil {
				return err
			}
			// The local cache may still be catching up at startup. Only a
			// validated reorg can orphan a block above the current local tip.
			if tip < 0 || header == nil && !reorg {
				transactions.deferredReconcile.Store(true)
				continue
			}
			if header != nil && header.BlockHash() == *proof.BlockHash {
				continue
			}
			// A rejected proof never established that the spend was in the orphaned block.
			if info.Withdrawn() && !proof.Failed {
				if err := db.DeleteTx(hash); err != nil {
					return err
				}
				removed = append(removed, hash)
			} else if err := db.SetInclusion(hash, Inclusion{}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		if !transactions.isClosed() {
			transactions.log.WithError(err).Error("reconciling inclusion proofs")
		}
		return
	}
	for _, hash := range removed {
		if err := transactions.notifier.Delete(hash[:]); err != nil {
			transactions.log.WithError(err).Error("deleting orphan notification")
		}
	}
}

// A 64-byte stripped transaction with nonempty inputs and outputs has exactly one of each.
// Its fixed fields take 60 bytes, leaving four bytes for the two scripts.
func couldBeTransaction(pair [64]byte) bool {
	const inputCount = 4
	const scriptSigLength = inputCount + 1 + 36
	scriptSig := int(pair[scriptSigLength])
	if pair[inputCount] != 1 || scriptSig > 4 {
		return false
	}
	outputCount := scriptSigLength + 1 + scriptSig + 4
	scriptPubKeyLength := outputCount + 1 + 8
	return pair[outputCount] == 1 && int(pair[scriptPubKeyLength]) == 4-scriptSig
}

func checkProof(tx *wire.MsgTx, hash chainhash.Hash, header *wire.BlockHeader, proof *blockchain.GetMerkleResult) accounts.SPVStatus {
	if proof.Pos < 0 || len(proof.Merkle) > 32 {
		return accounts.SPVFailed
	}
	if (proof.Pos == 0) != btcd.IsCoinBaseTx(tx) {
		return accounts.SPVFailed
	}
	pos := proof.Pos
	ambiguous := false
	for _, sibling := range proof.Merkle {
		left, right := hash, chainhash.Hash(sibling)
		if pos&1 == 1 {
			left, right = right, left
		}
		var pair [64]byte
		copy(pair[:32], left[:])
		copy(pair[32:], right[:])
		ambiguous = ambiguous || couldBeTransaction(pair)
		hash = chainhash.DoubleHashH(pair[:])
		pos >>= 1
	}
	if pos != 0 || hash != header.MerkleRoot {
		return accounts.SPVFailed
	}
	if ambiguous {
		return accounts.SPVAwaiting
	}
	return accounts.SPVVerified
}

func (transactions *Transactions) verifyTransaction(hash chainhash.Hash, retry proofRetry) proofRetry {
	info, err := DBView(transactions.db, func(db DBTxInterface) (*DBTxInfo, error) { return db.TxInfo(hash) })
	if err != nil || info.Tx == nil || info.Inclusion == nil {
		return proofRetry{}
	}
	height := info.ProofHeight()
	if height <= 0 || info.Tx.TxHash() != hash {
		return proofRetry{}
	}
	header, _, err := transactions.headers.VerifiedHeaderByHeight(height)
	if err != nil || header == nil {
		return proofRetry{}
	}
	block := header.BlockHash()
	if retry.block != block || retry.height != height {
		retry = proofRetry{block: block, height: height}
	} else if time.Now().Before(retry.next) {
		return retry
	}
	// A 64-byte stripped transaction cannot be distinguished from an internal node by this proof.
	if info.Tx.SerializeSizeStripped() == 64 {
		return proofRetry{}
	}
	proof, err := transactions.blockchain.GetMerkle(hash, height)
	status := accounts.SPVFailed
	if err == nil && proof != nil {
		status = checkProof(info.Tx, hash, header, proof)
	} else if !errors.Is(err, blockchain.ErrInvalidMerkleProof) {
		return retry.later()
	}
	if status == accounts.SPVAwaiting {
		return proofRetry{}
	}
	failed := status == accounts.SPVFailed
	if transactions.isClosed() {
		return proofRetry{}
	}
	changed := false
	err = DBUpdate(transactions.db, func(db DBTxInterface) error {
		current, err := db.TxInfo(hash)
		if err != nil || current.Tx == nil || current.ProofHeight() != height || current.Inclusion == nil {
			return err
		}
		active, _, err := transactions.headers.VerifiedHeaderByHeight(height)
		if err != nil || active == nil || active.BlockHash() != block {
			return err
		}
		if current.Inclusion.BlockHash != nil && *current.Inclusion.BlockHash == block && current.Inclusion.Failed == failed {
			return nil
		}
		changed = true
		return db.SetInclusion(hash, Inclusion{BlockHash: &block, Failed: failed})
	})
	if err != nil {
		transactions.log.WithError(err).Error("saving inclusion proof")
		return retry.later()
	}
	if !changed || transactions.isClosed() {
		return proofRetry{}
	}
	if failed {
		transactions.onChange()
	} else if transactions.proofRefreshPending.CompareAndSwap(false, true) {
		// Each refresh reloads the full history. Group successful proofs in a
		// fixed window so a steady stream cannot postpone the refresh.
		time.AfterFunc(250*time.Millisecond, func() {
			transactions.proofRefreshPending.Store(false)
			if !transactions.isClosed() {
				transactions.onChange()
			}
		})
	}
	return proofRetry{}
}
