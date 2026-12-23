// SPDX-License-Identifier: Apache-2.0

package transactions_test

import (
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	accountsMock "github.com/BitBoxSwiss/bitbox-wallet-app/backend/accounts/mocks"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/blockchain"
	bm "github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/blockchain/mocks"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/db/transactionsdb"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/headers"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/transactions"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/signing"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/logging"
	"github.com/btcsuite/btcd/chaincfg/v2"
	"github.com/btcsuite/btcd/chainhash/v2"
	"github.com/btcsuite/btcd/wire/v2"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// Tests change the active headers only while the verifier is idle at synctest.Wait.
type testChain struct {
	headers.Interface
	blocks  map[int]*wire.BlockHeader
	tip     int
	onEvent func(headers.Event)
}

func (c *testChain) VerifiedHeaderByHeight(height int) (*wire.BlockHeader, int, error) {
	return c.blocks[height], c.tip, nil
}

func (c *testChain) HeaderByHeight(height int) (*wire.BlockHeader, error) {
	return c.blocks[height], nil
}

func (c *testChain) SubscribeEvent(f func(headers.Event)) func() {
	c.onEvent = f
	return func() {}
}

// proofBlock puts the fixture transactions after a coinbase and builds their inclusion proofs.
func proofBlock(height int, hashes ...chainhash.Hash) (*wire.BlockHeader, []*blockchain.GetMerkleResult) {
	level := append([]chainhash.Hash{chainhash.HashH([]byte("coinbase"))}, hashes...)
	proofs := make([]*blockchain.GetMerkleResult, len(hashes))
	for i := range hashes {
		proofs[i] = &blockchain.GetMerkleResult{Pos: i + 1}
	}
	for depth := 0; len(level) > 1; depth++ {
		if len(level)%2 != 0 {
			level = append(level, level[len(level)-1])
		}
		for _, proof := range proofs {
			sibling := (proof.Pos >> depth) ^ 1
			proof.Merkle = append(proof.Merkle, blockchain.TXHash(level[sibling]))
		}
		next := make([]chainhash.Hash, 0, len(level)/2)
		for i := 0; i < len(level); i += 2 {
			next = append(next, chainhash.DoubleHashH(append(level[i][:], level[i+1][:]...)))
		}
		level = next
	}
	return &wire.BlockHeader{Timestamp: time.Unix(int64(height), 0), MerkleRoot: level[0]}, proofs
}

func openSPVWallet(t *testing.T, path string, c headers.Interface, b *bm.BlockchainMock) (*transactions.Transactions, func()) {
	t.Helper()
	db, err := transactionsdb.NewDB(path)
	require.NoError(t, err)
	n := &accountsMock.Notifier{}
	n.On("Put", mock.Anything).Return(nil)
	n.On("Delete", mock.Anything).Return(nil)
	wallet := transactions.NewTransactions(&chaincfg.TestNet3Params, db, c, func() {}, b, n, logging.Get().WithGroup("test"))
	return wallet, func() { wallet.Close(); require.NoError(t, db.Close()) }
}

// Slow servers can occupy at most four requests. Missing proofs and timeouts
// retry with backoff across header notifications until the account closes.
func TestProofRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := signingAddress(t, signing.ScriptTypeP2WPKH, 0)
		txs := map[chainhash.Hash]*wire.MsgTx{}
		history := blockchain.TxHistory{}
		for i := range uint32(6) {
			tx := newTx(chainhash.HashH(nil), i, a, 100)
			txs[tx.TxHash()] = tx
			history = append(history, &blockchain.TxInfo{TXHash: blockchain.TXHash(tx.TxHash()), Height: 10})
		}
		var calls atomic.Int64
		gate := make(chan struct{})
		b := &bm.BlockchainMock{
			MockTransactionGet: func(hash chainhash.Hash) (*wire.MsgTx, error) { return txs[hash], nil },
			MockGetMerkle: func(hash chainhash.Hash, _ int) (*blockchain.GetMerkleResult, error) {
				calls.Add(1)
				<-gate
				if hash == history[0].TXHash.Hash() {
					return nil, nil
				}
				return nil, errors.New("timeout")
			},
		}
		c := &testChain{tip: 12, blocks: map[int]*wire.BlockHeader{10: {}}}
		w, closeWallet := openSPVWallet(t, filepath.Join(t.TempDir(), "wallet.db"), c, b)
		require.NoError(t, w.UpdateAddressHistory(a.PubkeyScriptHashHex(), history))
		synctest.Wait()
		require.EqualValues(t, 4, calls.Load())
		close(gate)
		synctest.Wait()
		c.onEvent(headers.EventNewTip)
		synctest.Wait()
		require.EqualValues(t, 6, calls.Load())
		time.Sleep(5 * time.Second)
		synctest.Wait()
		require.EqualValues(t, 12, calls.Load())
		time.Sleep(9 * time.Second)
		synctest.Wait()
		require.EqualValues(t, 12, calls.Load())
		closeWallet()
		time.Sleep(time.Minute)
		synctest.Wait()
		require.EqualValues(t, 12, calls.Load())
	})
}
