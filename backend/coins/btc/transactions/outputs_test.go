// SPDX-License-Identifier: Apache-2.0

package transactions_test

import (
	"errors"
	"path/filepath"
	"testing"
	"testing/synctest"

	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/blockchain"
	bm "github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/blockchain/mocks"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/db/transactionsdb"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/headers"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/transactions"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/signing"
	"github.com/btcsuite/btcd/btcutil/v2"
	"github.com/btcsuite/btcd/chainhash/v2"
	"github.com/btcsuite/btcd/wire/v2"
	"github.com/stretchr/testify/require"
)

// Closing before the first history report must not lock a dropped send forever.
// Wait for every wallet address, including change, and keep a send reported by any of them.
func TestUnreportedBroadcastAtStartup(t *testing.T) {
	for _, scenario := range []string{"send all", "dropped change", "reported change"} {
		t.Run(scenario, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "wallet.db")
				a := signingAddress(t, signing.ScriptTypeP2WPKH, 0)
				change := signingAddress(t, signing.ScriptTypeP2WPKH, 1)
				recipient := signingAddress(t, signing.ScriptTypeP2WPKH, 2)
				parent := newTx(chainhash.HashH(nil), 0, a, 100000)
				seedLegacy(t, path, parent, 5)
				block, proof := paymentBlock(5, parent.TxHash())
				c := &testChain{tip: 12, blocks: map[int]*wire.BlockHeader{5: block}}
				b := &bm.BlockchainMock{MockGetMerkle: func(chainhash.Hash, int) (*blockchain.GetMerkleResult, error) {
					return proof, nil
				}}
				w, closeWallet := openSPVWallet(t, path, c, b)
				synctest.Wait()
				signed := newTx(parent.TxHash(), 0, recipient, 99000)
				index := -1
				var owned []uint32
				if scenario != "send all" {
					signed.TxOut[0].Value -= 10000
					signed.AddTxOut(wire.NewTxOut(10000, change.PubkeyScript()))
					index, owned = 1, []uint32{1}
				}
				signTestInput(t, signed, 0, a, parent)
				require.NoError(t, w.SubmitSigned(signed, index, owned))
				closeWallet()

				db, err := transactionsdb.NewDB(path)
				require.NoError(t, err)
				defer func() { require.NoError(t, db.Close()) }()
				pending, err := transactions.LoadBroadcasts(db)
				require.NoError(t, err)
				w = newSPVWallet(db, c, b)
				defer w.Close()
				check := func(want wire.OutPoint) {
					t.Helper()
					outputs, err := w.SpendableOutputs()
					require.NoError(t, err)
					require.Len(t, outputs, 1)
					require.Contains(t, outputs, want)
				}
				require.NoError(t, pending.AddressSynced(db, a.PubkeyScriptHashHex()))
				if index >= 0 {
					check(wire.OutPoint{Hash: signed.TxHash(), Index: 1})
					if scenario == "reported change" {
						require.NoError(t, w.UpdateAddressHistory(change.PubkeyScriptHashHex(), txHistory(signed)))
					}
					require.NoError(t, pending.AddressSynced(db, change.PubkeyScriptHashHex()))
				}
				if scenario == "reported change" {
					check(wire.OutPoint{Hash: signed.TxHash(), Index: 1})
				} else {
					check(wire.OutPoint{Hash: parent.TxHash()})
					require.Len(t, walletHistory(t, w), 1)
				}
			})
		})
	}
}

// A broadcast error leaves the input available and schedules no retry. If the
// wallet closes during a successful broadcast, the send still succeeds and
// change discovered through history must wait for verification.
func TestSubmitSignedErrors(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "wallet.db")
		address := signingAddress(t, signing.ScriptTypeP2WPKH, 0)
		parent := newTx(chainhash.HashH(nil), 0, address, 1000)
		signed := newTx(parent.TxHash(), 0, address, 900)
		signTestInput(t, signed, 0, address, parent)
		seedLegacy(t, path, parent, 5)
		hash := parent.TxHash()
		funding, proof := paymentBlock(5, hash)
		c := &testChain{tip: 12, blocks: map[int]*wire.BlockHeader{5: funding}}
		timeout := errors.New("broadcast timed out")
		attempts := 0
		b := &bm.BlockchainMock{
			MockTransactionGet: func(chainhash.Hash) (*wire.MsgTx, error) { return signed, nil },
			MockGetMerkle: func(chainhash.Hash, int) (*blockchain.GetMerkleResult, error) {
				return proof, nil
			},
			MockTransactionBroadcast: func(*wire.MsgTx) error {
				attempts++
				return timeout
			},
		}
		w, closeFirst := openSPVWallet(t, path, c, b)
		synctest.Wait()
		err := w.SubmitSigned(signed, 0, []uint32{0})
		c.onEvent(headers.EventNewTip)
		synctest.Wait()
		closeFirst()
		require.ErrorIs(t, err, timeout)

		w, closeSecond := openSPVWallet(t, path, c, b)
		synctest.Wait()
		require.Equal(t, 1, attempts)
		outs, err := w.SpendableOutputs()
		require.NoError(t, err)
		require.Len(t, outs, 1)
		require.Contains(t, outs, wire.OutPoint{Hash: hash})

		b.MockTransactionBroadcast = func(*wire.MsgTx) error {
			closeSecond()
			return nil
		}
		require.NoError(t, w.SubmitSigned(signed, 0, []uint32{0}))
		w, closeThird := openSPVWallet(t, path, c, b)
		defer closeThird()
		h := txHistory(parent, signed)
		h[0].Height = 5
		require.NoError(t, w.UpdateAddressHistory(address.PubkeyScriptHashHex(), h))
		synctest.Wait()
		balance, err := w.Balance()
		require.NoError(t, err)
		require.Equal(t, newBalance(0, 900), balance)
	})
}

// A proved replacement releases the other reserved input and disables the
// losing spend and its descendants. A fork restores their reservations.
func TestSignedConflictRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		walletAddress := signingAddress(t, signing.ScriptTypeP2WPKH, 0)
		recipient := signingAddress(t, signing.ScriptTypeP2WPKH, 1)
		parent := newTx(chainhash.HashH(nil), 0, walletAddress, 1000)
		parent.AddTxOut(wire.NewTxOut(1000, walletAddress.PubkeyScript()))
		local := newTx(parent.TxHash(), 0, walletAddress, 1800)
		local.AddTxIn(wire.NewTxIn(&wire.OutPoint{Hash: parent.TxHash(), Index: 1}, nil, nil))
		signTestInput(t, local, 0, walletAddress, parent)
		signTestInput(t, local, 1, walletAddress, parent)
		child := newTx(local.TxHash(), 0, walletAddress, 1500)
		signTestInput(t, child, 0, walletAddress, local)
		replacement := newTx(parent.TxHash(), 0, recipient, 900)
		signTestInput(t, replacement, 0, walletAddress, parent)
		funding, fundingProof := paymentBlock(5, parent.TxHash())
		block, replacementProof := paymentBlock(10, replacement.TxHash())
		c := &testChain{tip: 12, blocks: map[int]*wire.BlockHeader{5: funding, 10: block}}
		b := &bm.BlockchainMock{
			MockTransactionGet: func(hash chainhash.Hash) (*wire.MsgTx, error) {
				if hash == parent.TxHash() {
					return parent, nil
				}
				return replacement, nil
			},
			MockGetMerkle: func(hash chainhash.Hash, _ int) (*blockchain.GetMerkleResult, error) {
				if hash == parent.TxHash() {
					return fundingProof, nil
				}
				return replacementProof, nil
			},
		}
		w, closeWallet := openSPVWallet(t, filepath.Join(t.TempDir(), "wallet.db"), c, b)
		defer closeWallet()
		h := txHistory(parent, replacement)
		h[0].Height = 5
		h[1].Height = 10
		update := func(history blockchain.TxHistory) {
			require.NoError(t, w.UpdateAddressHistory(walletAddress.PubkeyScriptHashHex(), history))
			synctest.Wait()
		}
		balance := func(available, incoming btcutil.Amount) {
			got, err := w.Balance()
			require.NoError(t, err)
			require.Equal(t, newBalance(available, incoming), got)
		}
		update(h[:1])
		for _, signed := range []*wire.MsgTx{local, child} {
			require.NoError(t, w.SubmitSigned(signed, 0, []uint32{0}))
		}
		balance(1500, 0)
		update(h)
		balance(1000, 0)
		update(h[:1])
		balance(1000, 0)
		c.blocks[10] = &wire.BlockHeader{Nonce: 1}
		c.onEvent(headers.EventReorg)
		synctest.Wait()
		balance(1500, 0)
	})
}

// A change spend can be cached locally or first reported by Electrum when
// the parent disappears or later. Only dropping both releases the original input.
func TestWithdrawnChangeParent(t *testing.T) {
	for _, scenario := range []string{"unreported", "reported", "same update", "later update"} {
		t.Run(scenario, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "wallet.db")
				a := signingAddress(t, signing.ScriptTypeP2WPKH, 0)
				change := signingAddress(t, signing.ScriptTypeP2WPKH, 1)
				recipient := signingAddress(t, signing.ScriptTypeP2WPKH, 2)
				funding := newTx(chainhash.HashH(nil), 0, a, 100000)
				seedLegacy(t, path, funding, 5)
				first := newTx(funding.TxHash(), 0, recipient, 60000)
				first.AddTxOut(wire.NewTxOut(39000, change.PubkeyScript()))
				second := newTx(first.TxHash(), 1, recipient, 38000)
				signTestInput(t, first, 0, a, funding)
				signTestInput(t, second, 0, change, first)
				block, proof := paymentBlock(5, funding.TxHash())
				c := &testChain{tip: 12, blocks: map[int]*wire.BlockHeader{5: block}}
				peer := &bm.BlockchainMock{MockGetMerkle: func(chainhash.Hash, int) (*blockchain.GetMerkleResult, error) {
					return proof, nil
				}}
				w, closeWallet := openSPVWallet(t, path, c, peer)
				synctest.Wait()
				require.NoError(t, w.SubmitSigned(first, 1, []uint32{1}))
				if scenario != "unreported" {
					require.NoError(t, w.UpdateAddressHistory(change.PubkeyScriptHashHex(), txHistory(first)))
				}
				switch scenario {
				case "reported", "unreported":
					require.NoError(t, w.SubmitSigned(second, -1, nil))
				case "later update":
					require.NoError(t, w.UpdateAddressHistory(change.PubkeyScriptHashHex(), nil))
				}
				peer.MockTransactionGet = func(chainhash.Hash) (*wire.MsgTx, error) { return second, nil }
				closeWallet()

				db, err := transactionsdb.NewDB(path)
				require.NoError(t, err)
				defer func() { require.NoError(t, db.Close()) }()
				pending, err := transactions.LoadBroadcasts(db)
				require.NoError(t, err)
				w = newSPVWallet(db, c, peer)
				defer w.Close()
				require.NoError(t, pending.AddressSynced(db, a.PubkeyScriptHashHex()))
				require.NoError(t, w.UpdateAddressHistory(change.PubkeyScriptHashHex(), txHistory(second)))
				require.NoError(t, pending.AddressSynced(db, change.PubkeyScriptHashHex()))
				outputs, err := w.SpendableOutputs()
				require.NoError(t, err)
				require.Empty(t, outputs)

				require.NoError(t, w.UpdateAddressHistory(change.PubkeyScriptHashHex(), nil))
				outputs, err = w.SpendableOutputs()
				require.NoError(t, err)
				require.Len(t, outputs, 1)
				require.Contains(t, outputs, wire.OutPoint{Hash: funding.TxHash()})
			})
		})
	}
}
