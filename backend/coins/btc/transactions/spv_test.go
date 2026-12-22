// SPDX-License-Identifier: Apache-2.0

package transactions_test

import (
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/accounts"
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

func paymentBlock(height int, hash chainhash.Hash) (*wire.BlockHeader, *blockchain.GetMerkleResult) {
	header, proofs := proofBlock(height, hash)
	return header, proofs[0]
}

func openSPVWallet(t *testing.T, path string, c headers.Interface, b *bm.BlockchainMock) (*transactions.Transactions, func()) {
	t.Helper()
	db, err := transactionsdb.NewDB(path)
	require.NoError(t, err)
	wallet := newSPVWallet(db, c, b)
	return wallet, func() { wallet.Close(); require.NoError(t, db.Close()) }
}

func newSPVWallet(db transactions.DBInterface, c headers.Interface, b *bm.BlockchainMock) *transactions.Transactions {
	n := &accountsMock.Notifier{}
	n.On("Put", mock.Anything).Return(nil)
	n.On("Delete", mock.Anything).Return(nil)
	return transactions.NewTransactions(&chaincfg.TestNet3Params, db, c, func() {}, b, n, logging.Get().WithGroup("test"))
}

func walletHistory(t *testing.T, wallet *transactions.Transactions) accounts.OrderedTransactions {
	t.Helper()
	history, err := wallet.Transactions(func(blockchain.ScriptHashHex) bool { return false })
	require.NoError(t, err)
	return history
}

// A successful or rejected proof for a replaced block must leave the payment pending.
func TestSPVStaleResponse(t *testing.T) {
	for _, proofErr := range []error{nil, blockchain.ErrInvalidMerkleProof} {
		synctest.Test(t, func(t *testing.T) {
			address := signingAddress(t, signing.ScriptTypeP2WPKH, 0)
			payment := newTx(chainhash.HashH(nil), 1, address, 500)
			hash := payment.TxHash()
			block, proof := paymentBlock(10, hash)
			c := &testChain{tip: 12, blocks: map[int]*wire.BlockHeader{10: block}}
			release := make(chan struct{})
			requested := false
			b := &bm.BlockchainMock{
				MockGetMerkle: func(chainhash.Hash, int) (*blockchain.GetMerkleResult, error) {
					requested = true
					<-release
					if proofErr != nil {
						return nil, proofErr
					}
					return proof, nil
				},
			}
			path := filepath.Join(t.TempDir(), "wallet.db")
			db, err := transactionsdb.NewDB(path)
			require.NoError(t, err)
			require.NoError(t, transactions.DBUpdate(db, func(w transactions.DBTxInterface) error { return w.PutTx(hash, payment, 10) }))
			require.NoError(t, db.Close())
			wallet, closeWallet := openSPVWallet(t, path, c, b)
			defer closeWallet()
			synctest.Wait()
			require.True(t, requested)
			c.blocks[10] = &wire.BlockHeader{Nonce: 1}
			close(release)
			synctest.Wait()
			// Restore the original block so a wrongly saved proof would be visible.
			c.blocks[10] = block
			list := walletHistory(t, wallet)
			require.Len(t, list, 1)
			require.Equal(t, accounts.SPVAwaiting, list[0].SPVStatus)
			require.Zero(t, list[0].NumConfirmations)
		})
	}
}

// Successful proofs update spendability immediately and share a refresh window.
// Failures notify immediately, and closing the wallet suppresses a pending refresh.
func TestProofRefreshes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSignatureTest(t)
		s.transactions.Close()
		var changes atomic.Int32
		wallet := transactions.NewTransactions(s.net, s.db, s.headersMock, func() {
			changes.Add(1)
		}, s.blockchainMock, s.notifierMock, s.log)
		defer wallet.Close()
		synctest.Wait()

		address := signingAddress(t, signing.ScriptTypeP2WPKH, 0)
		var payments []*wire.MsgTx
		for i := range uint32(5) {
			payments = append(payments, newTx(chainhash.HashH(nil), i, address, 100))
		}
		s.blockchainMock.RegisterTxs(payments...)
		s.blockAt(10, payments[:4]...)
		s.blockchainMock.On("GetMerkle", payments[4].TxHash(), 10).Return(nil, blockchain.ErrInvalidMerkleProof)
		s.notifierMock.On("Put", mock.Anything).Return(nil)
		history := txHistory(payments...)
		for _, tx := range history {
			tx.Height = 10
		}
		update := func(count int) {
			t.Helper()
			require.NoError(t, wallet.UpdateAddressHistory(address.PubkeyScriptHashHex(), history[:count]))
			synctest.Wait()
		}

		update(1)
		time.Sleep(100 * time.Millisecond)
		update(2)
		outputs, err := wallet.SpendableOutputs()
		require.NoError(t, err)
		require.Len(t, outputs, 2)
		require.Zero(t, changes.Load())
		time.Sleep(150 * time.Millisecond)
		synctest.Wait()
		require.EqualValues(t, 1, changes.Load())

		update(3)
		time.Sleep(250 * time.Millisecond)
		synctest.Wait()
		require.EqualValues(t, 2, changes.Load())
		update(4)
		require.EqualValues(t, 2, changes.Load())
		update(5)
		require.EqualValues(t, 3, changes.Load())
		wallet.Close()
		time.Sleep(250 * time.Millisecond)
		synctest.Wait()
		require.EqualValues(t, 3, changes.Load())
	})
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
