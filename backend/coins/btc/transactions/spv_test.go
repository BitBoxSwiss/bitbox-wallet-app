// SPDX-License-Identifier: Apache-2.0

package transactions_test

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"sync"
	"testing"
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
	"go.etcd.io/bbolt"
)

type testChain struct {
	headers.Interface
	mu      sync.Mutex
	block   *wire.BlockHeader
	tip     int
	onEvent func(headers.Event)
	read    chan struct{}
}

func (c *testChain) VerifiedHeaderByHeight(h int) (*wire.BlockHeader, int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.read != nil {
		close(c.read)
		c.read = nil
	}
	if h != 10 {
		return nil, c.tip, nil
	}
	return c.block, c.tip, nil
}
func (c *testChain) TipHeight() int { return 1000000 }
func (c *testChain) SubscribeEvent(f func(headers.Event)) func() {
	c.mu.Lock()
	c.onEvent = f
	c.mu.Unlock()
	return func() {}
}

func openSPVWallet(t *testing.T, path string, c *testChain, b *bm.BlockchainMock) (*transactions.Transactions, func()) {
	t.Helper()
	db, err := transactionsdb.NewDB(path)
	require.NoError(t, err)
	n := &accountsMock.Notifier{}
	n.On("Put", mock.Anything).Return(nil)
	n.On("Delete", mock.Anything).Return(nil)
	wallet := transactions.NewTransactions(&chaincfg.TestNet3Params, db, c, func() {}, b, n, logging.Get().WithGroup("test"))
	return wallet, func() { wallet.Close(); require.NoError(t, db.Close()) }
}

func seedLegacy(t *testing.T, path string, tx *wire.MsgTx) {
	t.Helper()
	db, err := bbolt.Open(path, 0600, nil)
	require.NoError(t, err)
	require.NoError(t, db.Update(func(w *bbolt.Tx) error {
		b, err := w.CreateBucket([]byte("transactions"))
		if err != nil {
			return err
		}
		ts := time.Unix(42, 0)
		data, err := json.Marshal(transactions.DBTxInfo{Tx: tx, Height: 5, Addresses: map[string]bool{}, HeaderTimestamp: &ts})
		if err != nil {
			return err
		}
		hash := tx.TxHash()
		if err := b.Put(hash[:], data); err != nil {
			return err
		}
		pending, err := w.CreateBucket([]byte("unverifiedTransactions"))
		if err != nil {
			return err
		}
		return pending.Put(hash[:], nil)
	}))
	require.NoError(t, db.Close())
}

// An upgrade skips historical proof work. A new claim stays incoming during a timeout,
// resumes on restart, and uses only the validated tip after an invalid proof is corrected.
func TestSPVUpgradeAndRecovery(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wallet.db")
	address := signingAddress(t, signing.ScriptTypeP2WPKH, 0)
	old := newTx(chainhash.HashH(nil), 0, address, 1000)
	payment := newTx(chainhash.HashH(nil), 1, address, 500)
	seedLegacy(t, path, old)
	hash := payment.TxHash()
	sibling := chainhash.HashH([]byte("first transaction"))
	block := &wire.BlockHeader{MerkleRoot: chainhash.DoubleHashH(append(sibling[:], hash[:]...)), Timestamp: time.Unix(600, 0)}
	c := &testChain{tip: 12, block: block}
	var proof *blockchain.GetMerkleResult
	proofErr := errors.New("timeout")
	var mu sync.Mutex
	var requests []chainhash.Hash
	b := &bm.BlockchainMock{
		MockTransactionGet: func(h chainhash.Hash) (*wire.MsgTx, error) { return payment, nil },
		MockGetMerkle: func(h chainhash.Hash, _ int) (*blockchain.GetMerkleResult, error) {
			mu.Lock()
			defer mu.Unlock()
			requests = append(requests, h)
			return proof, proofErr
		},
	}
	wallet, closeFirst := openSPVWallet(t, path, c, b)
	history := txHistory(old, payment)
	history[0].Height, history[1].Height = 5, 10
	require.NoError(t, wallet.UpdateAddressHistory(address.PubkeyScriptHashHex(), history))
	require.Eventually(t, func() bool { mu.Lock(); defer mu.Unlock(); return len(requests) > 0 }, time.Second, time.Millisecond)
	assertStatus := func(w *transactions.Transactions, status accounts.SPVStatus, count int) {
		t.Helper()
		list, err := w.Transactions(func(blockchain.ScriptHashHex) bool { return false })
		require.NoError(t, err)
		for _, tx := range list {
			if tx.TxID != hash.String() {
				continue
			}
			require.Equal(t, status, tx.SPVStatus)
			require.Equal(t, count, tx.NumConfirmations)
			if count == 0 {
				require.Zero(t, tx.Height)
				require.Nil(t, tx.Timestamp)
			} else {
				require.Equal(t, 10, tx.Height)
				require.Equal(t, block.Timestamp, *tx.Timestamp)
			}
			return
		}
		t.Fatal("missing payment")
	}
	assertStatus(wallet, accounts.SPVAwaiting, 0)
	balance, err := wallet.Balance()
	require.NoError(t, err)
	require.Equal(t, newBalance(1000, 500), balance)
	// Legacy funding qualifies for immediate locally signed change, including after restart.
	unverifiedSpend := newTx(hash, 0, address, 300)
	signTestInput(t, unverifiedSpend, 0, address, payment)
	require.ErrorContains(t, wallet.SubmitSigned(unverifiedSpend, 0, []uint32{0}), "no longer spendable")
	signed := newTx(old.TxHash(), 0, address, 900)
	signTestInput(t, signed, 0, address, old)
	broadcasts := make(chan *wire.MsgTx, 2)
	b.MockTransactionBroadcast = func(tx *wire.MsgTx) error {
		broadcasts <- tx
		return errors.New("connection lost")
	}
	require.ErrorContains(t, wallet.SubmitSigned(signed, 0, []uint32{0}), "saved for broadcast retry")
	require.Equal(t, signed, <-broadcasts)
	balance, err = wallet.Balance()
	require.NoError(t, err)
	require.Equal(t, newBalance(900, 500), balance)
	closeFirst()
	mu.Lock()
	proof = &blockchain.GetMerkleResult{BlockHeight: 10, Pos: 1, Merkle: []blockchain.TXHash{{}}}
	proofErr = nil
	mu.Unlock()
	b.MockTransactionBroadcast = func(tx *wire.MsgTx) error { broadcasts <- tx; return nil }
	wallet, closeSecond := openSPVWallet(t, path, c, b)
	defer closeSecond()
	select {
	case retry := <-broadcasts:
		require.Equal(t, signed.WitnessHash(), retry.WitnessHash())
	case <-time.After(time.Second):
		t.Fatal("restart did not retry the signed transaction")
	}
	require.Eventually(t, func() bool {
		list, err := wallet.Transactions(func(blockchain.ScriptHashHex) bool { return false })
		if err != nil {
			return false
		}
		for _, tx := range list {
			if tx.SPVStatus == accounts.SPVFailed {
				return true
			}
		}
		return false
	}, time.Second, time.Millisecond)
	assertStatus(wallet, accounts.SPVFailed, 0)
	outputs, err := wallet.SpendableOutputs()
	require.NoError(t, err)
	require.Contains(t, outputs, wire.OutPoint{Hash: signed.TxHash()})
	require.NotContains(t, outputs, wire.OutPoint{Hash: hash})
	mu.Lock()
	proof = &blockchain.GetMerkleResult{BlockHeight: 10, Pos: 1, Merkle: []blockchain.TXHash{blockchain.TXHash(sibling)}}
	mu.Unlock()
	require.Eventually(t, func() bool {
		c.onEvent(headers.EventSynced)
		outputs, err := wallet.SpendableOutputs()
		return err == nil && outputs[wire.OutPoint{Hash: hash}] != nil
	}, time.Second, time.Millisecond)
	assertStatus(wallet, accounts.SPVVerified, 3)
	mu.Lock()
	for _, requested := range requests {
		require.Equal(t, hash, requested)
	}
	mu.Unlock()
	c.mu.Lock()
	c.block = nil
	c.mu.Unlock()
	c.onEvent(headers.EventReorg)
	assertStatus(wallet, accounts.SPVAwaiting, 0)
	c.mu.Lock()
	c.block = block
	c.mu.Unlock()
	c.onEvent(headers.EventSyncing)
	assertStatus(wallet, accounts.SPVVerified, 3)
}

// A returned proof for a replaced block can neither confirm a payment nor raise a warning.
func TestSPVStaleResponse(t *testing.T) {
	address := signingAddress(t, signing.ScriptTypeP2WPKH, 0)
	payment := newTx(chainhash.HashH(nil), 1, address, 500)
	hash := payment.TxHash()
	sibling := chainhash.HashH(nil)
	c := &testChain{tip: 12, block: &wire.BlockHeader{MerkleRoot: chainhash.DoubleHashH(append(sibling[:], hash[:]...))}}
	requested, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	b := &bm.BlockchainMock{
		MockTransactionGet: func(chainhash.Hash) (*wire.MsgTx, error) { return payment, nil },
		MockGetMerkle: func(chainhash.Hash, int) (*blockchain.GetMerkleResult, error) {
			once.Do(func() { close(requested) })
			<-release
			return &blockchain.GetMerkleResult{BlockHeight: 10, Pos: 1, Merkle: []blockchain.TXHash{blockchain.TXHash(sibling)}}, nil
		},
	}
	path := filepath.Join(t.TempDir(), "wallet.db")
	db, err := transactionsdb.NewDB(path)
	require.NoError(t, err)
	require.NoError(t, transactions.DBUpdate(db, func(w transactions.DBTxInterface) error { return w.PutTx(hash, payment, 10, nil) }))
	require.NoError(t, db.Close())
	wallet, closeWallet := openSPVWallet(t, path, c, b)
	defer closeWallet()
	select {
	case <-requested:
	case <-time.After(time.Second):
		t.Fatal("startup did not retry proof")
	}
	c.mu.Lock()
	original := c.block
	c.block = &wire.BlockHeader{Nonce: 1}
	rechecked := make(chan struct{})
	c.read = rechecked
	c.mu.Unlock()
	close(release)
	select {
	case <-rechecked:
	case <-time.After(time.Second):
		t.Fatal("verifier did not recheck the active header after receiving the proof")
	}
	c.mu.Lock()
	c.block = original
	c.mu.Unlock()
	list, err := wallet.Transactions(func(blockchain.ScriptHashHex) bool { return false })
	require.NoError(t, err)
	require.Equal(t, accounts.SPVAwaiting, list[0].SPVStatus)
	require.Zero(t, list[0].NumConfirmations)
}
