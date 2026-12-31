// SPDX-License-Identifier: Apache-2.0

package transactions

import (
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/blockchain"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/headers"
	"github.com/btcsuite/btcd/chainhash/v2"
)

func (transactions *Transactions) onHeadersEvent(event headers.Event) {
	switch event {
	case headers.EventSynced:
		transactions.verifyTransactions()
	case headers.EventNewTip:
		// Confirmations depend on the tip. Refresh observers once outstanding
		// work has finished, even when no address status has changed.
		transactions.synchronizer.IncRequestsCounter()()
	}
}

func (transactions *Transactions) unverifiedTransactions() (map[chainhash.Hash]int, error) {
	return DBView(transactions.db, func(dbTx DBTxInterface) (map[chainhash.Hash]int, error) {
		unverifiedTransactions, err := dbTx.UnverifiedTransactions()
		if err != nil {
			return nil, err
		}
		result := map[chainhash.Hash]int{}
		for _, txHash := range unverifiedTransactions {
			txInfo, err := dbTx.TxInfo(txHash)
			if err != nil {
				return nil, err
			}
			if txInfo.Tx == nil {
				transactions.log.Warning("Transaction body missing")
				continue
			}
			if txInfo.Tx.TxHash() != txHash {
				transactions.handleTxInclusionVerificationFailed(txHash, "Transaction hash verification failed")
				continue
			}
			result[txHash] = txInfo.Height
		}
		return result, nil
	})
}

func hashMerkleRoot(merkle []blockchain.TXHash, start chainhash.Hash, pos int) chainhash.Hash {
	for i := 0; i < len(merkle); i++ {
		if (uint32(pos)>>uint32(i))&1 == 0 {
			start = chainhash.DoubleHashH(append(start[:], merkle[i][:]...))
		} else {
			start = chainhash.DoubleHashH(append(merkle[i][:], start[:]...))
		}
	}
	return start
}

func (transactions *Transactions) handleTxInclusionVerificationFailed(txHash chainhash.Hash, reason string) {
	transactions.log.WithField("txHash", txHash.String()).Warning(reason)
}

func (transactions *Transactions) verifyTransactions() {
	unverifiedTransactions, err := transactions.unverifiedTransactions()
	if err != nil {
		transactions.log.WithError(err).Error("unverifiedTransactions")
		return
	}
	transactions.log.Debugf("verifying %d transactions", len(unverifiedTransactions))
	for txHash, height := range unverifiedTransactions {
		go transactions.verifyTransaction(txHash, height)
	}
}

func (transactions *Transactions) verifyTransaction(txHash chainhash.Hash, height int) {
	if height <= 0 {
		return
	}
	header, err := transactions.headers.VerifiedHeaderByHeight(height)
	if err != nil {
		// TODO
		transactions.log.WithError(err).Error("VerifiedHeaderByHeight")
		return
	}
	if header == nil {
		transactions.log.Warningf("Header not yet synced to %d, couldn't verify tx", height)
		return
	}

	done := transactions.synchronizer.IncRequestsCounter()
	defer done()

	merkle, err := transactions.blockchain.GetMerkle(txHash, height)
	if err != nil {
		// TODO
		transactions.log.WithError(err).Error("GetMerkle")
		return
	}
	expectedMerkleRoot := hashMerkleRoot(merkle.Merkle, txHash, merkle.Pos)
	if expectedMerkleRoot != header.MerkleRoot {
		transactions.handleTxInclusionVerificationFailed(txHash, "Merkle root verification failed")
		return
	}
	transactions.log.Debugf("Merkle root verification succeeded")

	err = DBUpdate(transactions.db, func(dbTx DBTxInterface) error {
		return dbTx.MarkTxVerified(txHash, header.Timestamp)
	})
	if err != nil {
		transactions.log.WithError(err).Error("MarkTXVerified")
	}
}
