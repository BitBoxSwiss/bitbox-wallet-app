// SPDX-License-Identifier: Apache-2.0

package transactions_test

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/accounts"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/blockchain"
	bm "github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/blockchain/mocks"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/headers"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/transactions"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/signing"
	"github.com/btcsuite/btcd/chainhash/v2"
	"github.com/btcsuite/btcd/wire/v2"
	"github.com/stretchr/testify/require"
	"go.etcd.io/bbolt"
)

// Write the legacy JSON records directly so opening the wallet exercises migration.
func putLegacy(t *testing.T, w *bbolt.Tx, bucket string, key []byte, value any) {
	t.Helper()
	b, err := w.CreateBucketIfNotExists([]byte(bucket))
	require.NoError(t, err)
	data, err := json.Marshal(value)
	require.NoError(t, err)
	require.NoError(t, b.Put(key, data))
}

func seedLegacy(t *testing.T, path string, tx *wire.MsgTx, height int) {
	t.Helper()
	db, err := bbolt.Open(path, 0600, nil)
	require.NoError(t, err)
	require.NoError(t, db.Update(func(w *bbolt.Tx) error {
		ts := time.Unix(42, 0)
		op := wire.OutPoint{Hash: tx.TxHash()}
		putLegacy(t, w, "transactions", op.Hash[:], transactions.DBTxInfo{
			Tx: tx, Height: height, Addresses: map[string]bool{}, HeaderTimestamp: &ts,
		})
		putLegacy(t, w, "outputs", []byte(op.String()), tx.TxOut[0])
		return nil
	}))
	require.NoError(t, db.Close())
}

// Seed a previously verified receipt and a spend without change. Neither
// transaction needs a new proof until the reported history changes.
func seedLegacySpend(t *testing.T, path string) (blockchain.ScriptHashHex, blockchain.TxHistory) {
	t.Helper()
	a := signingAddress(t, signing.ScriptTypeP2WPKH, 0)
	recipient := signingAddress(t, signing.ScriptTypeP2WPKH, 1)
	parent := newTx(chainhash.HashH(nil), 0, a, 1000)
	spend := newTx(parent.TxHash(), 0, recipient, 900)
	signTestInput(t, spend, 0, a, parent)
	address := a.PubkeyScriptHashHex()
	history := txHistory(parent, spend)
	history[0].Height, history[1].Height = 5, 10
	db, err := bbolt.Open(path, 0600, nil)
	require.NoError(t, err)
	require.NoError(t, db.Update(func(w *bbolt.Tx) error {
		verified := true
		for i, tx := range []*wire.MsgTx{parent, spend} {
			putLegacy(t, w, "transactions", history[i].TXHash[:], transactions.DBTxInfo{
				Tx: tx, Height: history[i].Height, Verified: &verified, Addresses: map[string]bool{string(address): true},
			})
		}
		putLegacy(t, w, "outputs", []byte(spend.TxIn[0].PreviousOutPoint.String()), parent.TxOut[0])
		putLegacy(t, w, "addressHistories", []byte(address), history)
		return nil
	}))
	require.NoError(t, db.Close())
	return address, history
}

// An unspent legacy payment needs a proof. Its locally signed change survives restart
// while a separate incoming payment recovers from a timeout and an invalid proof.
func TestSPVUpgradeAndRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "wallet.db")
		address := signingAddress(t, signing.ScriptTypeP2WPKH, 0)
		old := newTx(chainhash.HashH(nil), 0, address, 1000)
		payment := newTx(chainhash.HashH(nil), 1, address, 500)
		seedLegacy(t, path, old, 5)
		hash := payment.TxHash()
		funding, fundingProof := paymentBlock(5, old.TxHash())
		block, paymentProof := paymentBlock(10, hash)
		block.Timestamp = time.Unix(600, 0)
		c := &testChain{tip: 12, blocks: map[int]*wire.BlockHeader{10: block}}
		var proof *blockchain.GetMerkleResult
		proofErr := errors.New("timeout")
		var requests []chainhash.Hash
		b := &bm.BlockchainMock{
			MockTransactionGet: func(chainhash.Hash) (*wire.MsgTx, error) { return payment, nil },
			MockGetMerkle: func(h chainhash.Hash, _ int) (*blockchain.GetMerkleResult, error) {
				if h == old.TxHash() {
					return fundingProof, nil
				}
				requests = append(requests, h)
				return proof, proofErr
			},
		}
		wallet, closeFirst := openSPVWallet(t, path, c, b)
		history := txHistory(old, payment)
		history[0].Height, history[1].Height = 5, 10
		require.NoError(t, wallet.UpdateAddressHistory(address.PubkeyScriptHashHex(), history))
		synctest.Wait()
		require.NotEmpty(t, requests)
		assertStatus := func(status accounts.SPVStatus, count int) {
			t.Helper()
			list := walletHistory(t, wallet)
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
		assertStatus(accounts.SPVAwaiting, 0)
		balance, err := wallet.Balance()
		require.NoError(t, err)
		require.Equal(t, newBalance(0, 1500), balance)
		c.blocks[5] = funding
		c.onEvent(headers.EventSynced)
		synctest.Wait()
		outputs, err := wallet.SpendableOutputs()
		require.NoError(t, err)
		require.Contains(t, outputs, wire.OutPoint{Hash: old.TxHash()})
		balance, err = wallet.Balance()
		require.NoError(t, err)
		require.Equal(t, newBalance(1000, 500), balance)
		// Proven funding qualifies for immediate locally signed change, including after restart.
		unverifiedSpend := newTx(hash, 0, address, 300)
		signTestInput(t, unverifiedSpend, 0, address, payment)
		require.ErrorContains(t, wallet.SubmitSigned(unverifiedSpend, 0, []uint32{0}), "no longer spendable")
		signed := newTx(old.TxHash(), 0, address, 900)
		signTestInput(t, signed, 0, address, old)
		require.NoError(t, wallet.SubmitSigned(signed, 0, []uint32{0}))
		balance, err = wallet.Balance()
		require.NoError(t, err)
		require.Equal(t, newBalance(900, 500), balance)
		closeFirst()
		proof = &blockchain.GetMerkleResult{Pos: 1, Merkle: []blockchain.TXHash{{}}}
		proofErr = nil
		wallet, closeSecond := openSPVWallet(t, path, c, b)
		defer closeSecond()
		synctest.Wait()
		assertStatus(accounts.SPVFailed, 0)
		balance, err = wallet.Balance()
		require.NoError(t, err)
		require.Equal(t, newBalance(900, 0), balance)
		outputs, err = wallet.SpendableOutputs()
		require.NoError(t, err)
		require.Contains(t, outputs, wire.OutPoint{Hash: signed.TxHash()})
		require.NotContains(t, outputs, wire.OutPoint{Hash: hash})
		proof = paymentProof
		c.onEvent(headers.EventSynced)
		synctest.Wait()
		outputs, err = wallet.SpendableOutputs()
		require.NoError(t, err)
		require.Contains(t, outputs, wire.OutPoint{Hash: hash})
		assertStatus(accounts.SPVVerified, 3)
		for _, requested := range requests {
			require.Equal(t, hash, requested)
		}
		delete(c.blocks, 10)
		c.onEvent(headers.EventReorg)
		synctest.Wait()
		assertStatus(accounts.SPVAwaiting, 0)
		c.blocks[10] = block
		c.onEvent(headers.EventSyncing)
		synctest.Wait()
		outputs, err = wallet.SpendableOutputs()
		require.NoError(t, err)
		require.Contains(t, outputs, wire.OutPoint{Hash: hash})
		assertStatus(accounts.SPVVerified, 3)
	})
}

// A pending pre-upgrade payment remains unavailable when a server first claims it is mined.
func TestPendingAtUpgrade(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := signingAddress(t, signing.ScriptTypeP2WPKH, 0)
		path := filepath.Join(t.TempDir(), "wallet.db")
		tx := newTx(chainhash.HashH(nil), 0, a, 1000)
		seedLegacy(t, path, tx, 0)
		requested := false
		b := &bm.BlockchainMock{MockGetMerkle: func(chainhash.Hash, int) (*blockchain.GetMerkleResult, error) {
			requested = true
			return nil, errors.New("timeout")
		}}
		c := &testChain{tip: 12, blocks: map[int]*wire.BlockHeader{10: {}}}
		wallet, closeWallet := openSPVWallet(t, path, c, b)
		defer closeWallet()
		h := txHistory(tx)
		require.NoError(t, wallet.UpdateAddressHistory(a.PubkeyScriptHashHex(), h))
		h[0].Height = 10
		require.NoError(t, wallet.UpdateAddressHistory(a.PubkeyScriptHashHex(), h))
		synctest.Wait()
		require.True(t, requested)
		list := walletHistory(t, wallet)
		require.Len(t, list, 1)
		require.Equal(t, accounts.SPVAwaiting, list[0].SPVStatus)
		require.Zero(t, list[0].NumConfirmations)
		outs, err := wallet.SpendableOutputs()
		require.NoError(t, err)
		require.Empty(t, outs)
	})
}

// A withdrawn legacy spend keeps its input reserved across timeouts, restarts
// and invalid proofs. Only a reorg of a successfully proved block releases it.
func TestWithdrawnLegacySpend(t *testing.T) {
	for _, demote := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "wallet.db")
			address, history := seedLegacySpend(t, path)
			funding, fundingProof := paymentBlock(5, history[0].TXHash.Hash())
			block, spendProof := paymentBlock(10, history[1].TXHash.Hash())
			chain := &testChain{tip: 16, blocks: map[int]*wire.BlockHeader{5: funding, 10: block}}
			var requested int
			proofErr := errors.New("timeout")
			server := &bm.BlockchainMock{MockGetMerkle: func(hash chainhash.Hash, height int) (*blockchain.GetMerkleResult, error) {
				if hash == history[0].TXHash.Hash() {
					return fundingProof, nil
				}
				requested = height
				if proofErr != nil {
					return nil, proofErr
				}
				return spendProof, nil
			}}
			wallet, closeFirst := openSPVWallet(t, path, chain, server)
			synctest.Wait()
			require.Zero(t, requested)
			if demote {
				history[1].Height = 0
				require.NoError(t, wallet.UpdateAddressHistory(address, history))
			}
			require.NoError(t, wallet.UpdateAddressHistory(address, history[:1]))
			synctest.Wait()
			outs, err := wallet.SpendableOutputs()
			closeFirst()
			require.NoError(t, err)
			require.Empty(t, outs)
			require.Equal(t, 10, requested)

			proofErr = blockchain.ErrInvalidMerkleProof
			wallet, closeSecond := openSPVWallet(t, path, chain, server)
			defer closeSecond()
			synctest.Wait()

			rows := walletHistory(t, wallet)
			require.Len(t, rows, 2)
			require.Equal(t, accounts.SPVFailed, rows[0].SPVStatus)
			outs, err = wallet.SpendableOutputs()
			require.NoError(t, err)
			require.Empty(t, outs)

			// A rejected proof never established inclusion in the replaced block.
			proofErr = nil
			block.Nonce++
			chain.onEvent(headers.EventReorg)
			synctest.Wait()
			rows = walletHistory(t, wallet)
			require.Len(t, rows, 2)
			require.Equal(t, accounts.SPVVerified, rows[0].SPVStatus)
			require.Equal(t, 10, rows[0].Height)
			require.Zero(t, rows.LatestConfirmedBalance().BigInt().Sign())
			outs, err = wallet.SpendableOutputs()
			require.NoError(t, err)
			require.Empty(t, outs)

			chain.blocks[10] = &wire.BlockHeader{Nonce: 1}
			chain.onEvent(headers.EventReorg)
			synctest.Wait()
			outs, err = wallet.SpendableOutputs()
			require.NoError(t, err)
			require.Contains(t, outs, wire.OutPoint{Hash: history[0].TXHash.Hash()})
		})
	}
}

// A settled legacy spend has no SPV status. If Electrum demotes its receipt
// to the mempool, statements must wait for the receipt's new proof.
func TestLegacySpendNeedsConfirmedFunding(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wallet.db")
	address, history := seedLegacySpend(t, path)
	chain := &testChain{tip: 16, blocks: map[int]*wire.BlockHeader{5: {}, 10: {}}}
	server := &bm.BlockchainMock{MockGetMerkle: func(chainhash.Hash, int) (*blockchain.GetMerkleResult, error) {
		return nil, errors.New("timeout")
	}}
	wallet, closeWallet := openSPVWallet(t, path, chain, server)
	defer closeWallet()

	require.NoError(t, wallet.UpdateAddressHistory(address, history))
	rows := walletHistory(t, wallet)
	require.Len(t, rows, 2)
	require.Equal(t, 10, rows[0].Height)
	require.Empty(t, rows[0].SPVStatus)
	require.False(t, rows.VerificationIncomplete())
	require.Zero(t, rows.LatestConfirmedBalance().BigInt().Sign())

	history[0].Height = 0
	require.NoError(t, wallet.UpdateAddressHistory(address, history))
	rows = walletHistory(t, wallet)
	require.True(t, rows.VerificationIncomplete())
	require.Equal(t, accounts.SPVAwaiting, rows[0].SPVStatus)
}
