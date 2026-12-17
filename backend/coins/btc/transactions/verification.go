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
	if info.Inclusion == nil {
		result := Confirmation{Height: info.Height, Timestamp: info.HeaderTimestamp}
		if info.Height > 0 {
			result.Count = max(0, chain.TipHeight()-info.Height+1)
		}
		return result, nil
	}
	pending := Confirmation{Status: accounts.SPVAwaiting}
	if info.Height <= 0 {
		pending.Status = accounts.SPVUnconfirmed
	}
	if info.Inclusion.BlockHash == nil {
		return pending, nil
	}
	header, tip, err := chain.VerifiedHeaderByHeight(info.Inclusion.Height)
	if err != nil {
		return Confirmation{}, err
	}
	if header == nil || header.BlockHash() != *info.Inclusion.BlockHash {
		return pending, nil
	}
	if info.Inclusion.Failed {
		return Confirmation{Status: accounts.SPVFailed}, nil
	}
	return Confirmation{Status: accounts.SPVVerified, Height: info.Inclusion.Height, Count: tip - info.Inclusion.Height + 1, Timestamp: &header.Timestamp}, nil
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
	transactions.onChange()
	transactions.verifyTransactions(event == headers.EventReorg, event == headers.EventNewTip)
}

// On startup or a fork, revisit block-bound proofs as well as pending claims.
func (transactions *Transactions) verifyTransactions(checkBindings, retryBroadcast bool) {
	var stale, broadcasts []chainhash.Hash
	claims, err := DBView(transactions.db, func(db DBTxInterface) (map[chainhash.Hash]int, error) {
		hashes, err := db.UnverifiedTransactions()
		if err != nil {
			return nil, err
		}
		if checkBindings {
			checked, err := db.CheckedTransactions()
			if err != nil {
				return nil, err
			}
			hashes = append(hashes, checked...)
		}
		result := make(map[chainhash.Hash]int)
		for _, hash := range hashes {
			info, err := db.TxInfo(hash)
			if err != nil {
				return nil, err
			}
			if retryBroadcast && info.AwaitingBroadcast {
				broadcasts = append(broadcasts, hash)
			}
			if info.Inclusion == nil || info.Tx == nil {
				continue
			}
			conf, err := info.Confirmation(transactions.headers)
			if err != nil {
				return nil, err
			}
			if info.Inclusion.BlockHash != nil && conf.Status != accounts.SPVVerified && conf.Status != accounts.SPVFailed {
				stale = append(stale, hash)
			}
			if info.Height > 0 && conf.Status != accounts.SPVVerified {
				result[hash] = info.Height
			}
		}
		return result, nil
	})
	if err != nil {
		if !transactions.isClosed() {
			transactions.log.WithError(err).Error("loading pending proofs")
		}
		return
	}
	if len(broadcasts) > 0 {
		go transactions.retryBroadcasts(broadcasts)
	}
	if len(stale) > 0 {
		err := DBUpdate(transactions.db, func(db DBTxInterface) error {
			for _, hash := range stale {
				current, err := db.TxInfo(hash)
				if err != nil {
					return err
				}
				if current.Inclusion == nil || current.Inclusion.BlockHash == nil {
					continue
				}
				conf, err := current.Confirmation(transactions.headers)
				if err != nil {
					return err
				}
				if conf.Status == accounts.SPVAwaiting || conf.Status == accounts.SPVUnconfirmed {
					if err := db.SetInclusion(hash, Inclusion{}); err != nil {
						return err
					}
				}
			}
			return nil
		})
		if err != nil {
			transactions.log.WithError(err).Error("invalidating orphaned proofs")
			return
		}
	}
	for hash, height := range claims {
		transactions.verifyTransaction(hash, height)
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

func checkProof(tx *wire.MsgTx, hash chainhash.Hash, height int, header *wire.BlockHeader, proof *blockchain.GetMerkleResult) accounts.SPVStatus {
	if proof == nil || proof.BlockHeight != height || proof.Pos < 0 || len(proof.Merkle) > 32 || tx.TxHash() != hash {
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

func (transactions *Transactions) verifyTransaction(hash chainhash.Hash, height int) {
	if transactions.isClosed() || height <= 0 {
		return
	}
	header, _, err := transactions.headers.VerifiedHeaderByHeight(height)
	if err != nil || header == nil {
		return
	}
	block := header.BlockHash()
	key := struct{ Tx, Block chainhash.Hash }{hash, block}
	if _, busy := transactions.inFlight.LoadOrStore(key, true); busy {
		return
	}
	defer transactions.inFlight.Delete(key)
	info, err := DBView(transactions.db, func(db DBTxInterface) (*DBTxInfo, error) { return db.TxInfo(hash) })
	if err != nil || info.Tx == nil || info.Inclusion == nil || info.Height != height || info.Tx.TxHash() != hash {
		return
	}
	if info.Inclusion.BlockHash != nil && !info.Inclusion.Failed {
		conf, err := info.Confirmation(transactions.headers)
		if err != nil || conf.Status == accounts.SPVVerified {
			return
		}
	}
	// A 64-byte stripped transaction cannot be distinguished from an internal node by this proof.
	if info.Tx.SerializeSizeStripped() == 64 {
		return
	}
	proof, err := transactions.blockchain.GetMerkle(hash, height)
	if err == nil && proof == nil || err != nil && !errors.Is(err, blockchain.ErrInvalidMerkleProof) {
		return
	}
	status := accounts.SPVFailed
	if err == nil {
		status = checkProof(info.Tx, hash, height, header, proof)
	}
	if status == accounts.SPVAwaiting {
		return
	}
	failed := status == accounts.SPVFailed
	if transactions.isClosed() {
		return
	}
	changed := false
	err = DBUpdate(transactions.db, func(db DBTxInterface) error {
		current, err := db.TxInfo(hash)
		if err != nil || current.Tx == nil || current.Height != height || current.Inclusion == nil {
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
		return
	}
	if changed && !transactions.isClosed() {
		transactions.onChange()
	}
}
