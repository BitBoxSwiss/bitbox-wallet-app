// SPDX-License-Identifier: Apache-2.0

package transactions_test

import (
	"errors"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/accounts"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/addresses"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/blockchain"
	bm "github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/blockchain/mocks"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/db/transactionsdb"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/headers"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/transactions"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/signing"
	"github.com/btcsuite/btcd/chainhash/v2"
	"github.com/btcsuite/btcd/wire/v2"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// One address cannot cancel a pending proof or hide its rejection while another
// still claims that height. Dropping or correcting the last claim allows recovery.
func TestConflictingAddressHeights(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSignatureTest(t)
		a := signingAddress(t, signing.ScriptTypeP2WPKH, 0)
		b := signingAddress(t, signing.ScriptTypeP2WPKH, 1)
		payment := newTx(chainhash.HashH(nil), 0, a, 1000)
		payment.AddTxOut(wire.NewTxOut(2000, b.PubkeyScript()))
		hash := payment.TxHash()
		s.blockchainMock.RegisterTxs(payment)
		s.notifierMock.On("Put", mock.Anything).Return(nil)
		s.blockAt(5, payment)
		s.blockAt(10)
		release := make(chan time.Time)
		s.blockchainMock.On("GetMerkle", hash, 10).WaitUntil(release).Return(nil, blockchain.ErrInvalidMerkleProof)

		update := func(address *addresses.AccountAddress, history blockchain.TxHistory) {
			t.Helper()
			require.NoError(t, s.transactions.UpdateAddressHistory(address.PubkeyScriptHashHex(), history))
			synctest.Wait()
		}
		check := func(status accounts.SPVStatus, balance *accounts.Balance) {
			t.Helper()
			rows := walletHistory(t, s.transactions)
			require.Len(t, rows, 1)
			require.Equal(t, status, rows[0].SPVStatus)
			warnings, err := transactions.DBView(s.db, transactions.DBTxInterface.SPVWarningCandidates)
			require.NoError(t, err)
			require.Equal(t, status == accounts.SPVFailed, len(warnings) > 0)
			got, err := s.transactions.Balance()
			require.NoError(t, err)
			require.Equal(t, balance, got)
		}
		claim := blockchain.TxHistory{{TXHash: blockchain.TXHash(hash), Height: 10}}
		mempool := txHistory(payment)
		update(a, claim)
		update(b, mempool)
		close(release)
		synctest.Wait()
		check(accounts.SPVFailed, newBalance(0, 0))

		update(b, nil)
		check(accounts.SPVFailed, newBalance(0, 0))
		update(b, claim)
		update(b, mempool)
		check(accounts.SPVFailed, newBalance(0, 0))
		update(a, nil)
		check(accounts.SPVUnconfirmed, newBalance(0, 3000))

		update(a, claim)
		update(b, blockchain.TxHistory{{TXHash: blockchain.TXHash(hash), Height: 5}})
		check(accounts.SPVFailed, newBalance(0, 0))
		update(a, mempool)
		check(accounts.SPVVerified, newBalance(3000, 0))
	})
}

// A mempool report from one address cannot mask the other address's confirmation
// across a reorg. Recheck the claim regardless of which notification arrives first.
func TestConflictingAddressHeightsOnReorg(t *testing.T) {
	for _, mempoolFirst := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			a := signingAddress(t, signing.ScriptTypeP2WPKH, 0)
			b := signingAddress(t, signing.ScriptTypeP2WPKH, 1)
			payment := newTx(chainhash.HashH(nil), 0, a, 1000)
			payment.AddTxOut(wire.NewTxOut(2000, b.PubkeyScript()))
			block, proof := paymentBlock(10, payment.TxHash())
			c := &testChain{tip: 12, blocks: map[int]*wire.BlockHeader{10: block}}
			peer := &bm.BlockchainMock{
				MockTransactionGet: func(chainhash.Hash) (*wire.MsgTx, error) { return payment, nil },
				MockGetMerkle:      func(chainhash.Hash, int) (*blockchain.GetMerkleResult, error) { return proof, nil },
			}
			w, closeWallet := openSPVWallet(t, filepath.Join(t.TempDir(), "wallet.db"), c, peer)
			defer closeWallet()
			update := func(address *addresses.AccountAddress, height int) {
				t.Helper()
				history := txHistory(payment)
				history[0].Height = height
				require.NoError(t, w.UpdateAddressHistory(address.PubkeyScriptHashHex(), history))
				synctest.Wait()
			}
			update(a, 10)
			update(b, 10)
			require.Equal(t, accounts.SPVVerified, walletHistory(t, w)[0].SPVStatus)
			if mempoolFirst {
				update(b, 0)
			}
			c.blocks[10] = &wire.BlockHeader{}
			c.onEvent(headers.EventReorg)
			synctest.Wait()
			if !mempoolFirst {
				update(b, 0)
			}
			history := walletHistory(t, w)
			require.Equal(t, accounts.SPVFailed, history[0].SPVStatus)
			require.True(t, history.VerificationIncomplete())

			c.blocks[10] = block
			c.onEvent(headers.EventReorg)
			synctest.Wait()
			require.Equal(t, accounts.SPVVerified, walletHistory(t, w)[0].SPVStatus)
		})
	}
}

// A verified local spend releases its input only after both history removal and
// loss of its active block on reorg, in either order.
func TestReorgAndHistoryRemoval(t *testing.T) {
	for _, removeFirst := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			a := signingAddress(t, signing.ScriptTypeP2WPKH, 0)
			recipient := signingAddress(t, signing.ScriptTypeP2WPKH, 1)
			parent := newTx(chainhash.HashH(nil), 0, a, 1000)
			child := newTx(parent.TxHash(), 0, recipient, 900)
			signTestInput(t, child, 0, a, parent)
			parentBlock, parentProof := paymentBlock(9, parent.TxHash())
			childBlock, childProof := paymentBlock(10, child.TxHash())
			childBlock.PrevBlock = parentBlock.BlockHash()
			c := &testChain{tip: 12, blocks: map[int]*wire.BlockHeader{9: parentBlock, 10: childBlock}}
			path := filepath.Join(t.TempDir(), "wallet.db")
			b := &bm.BlockchainMock{
				MockTransactionGet: func(h chainhash.Hash) (*wire.MsgTx, error) {
					if h == parent.TxHash() {
						return parent, nil
					}
					return child, nil
				},
				MockGetMerkle: func(h chainhash.Hash, _ int) (*blockchain.GetMerkleResult, error) {
					if h == parent.TxHash() {
						return parentProof, nil
					}
					if c.blocks[10] != childBlock {
						return nil, errors.New("no longer in block")
					}
					return childProof, nil
				},
			}
			w, closeWallet := openSPVWallet(t, path, c, b)
			t.Cleanup(closeWallet)
			h := txHistory(parent, child)
			h[0].Height, h[1].Height = 9, 10
			require.NoError(t, w.UpdateAddressHistory(a.PubkeyScriptHashHex(), h[:1]))
			synctest.Wait()
			outs, err := w.SpendableOutputs()
			require.NoError(t, err)
			require.Len(t, outs, 1)
			require.NoError(t, w.SubmitSigned(child, -1, nil))
			require.NoError(t, w.UpdateAddressHistory(a.PubkeyScriptHashHex(), h))
			synctest.Wait()
			list := walletHistory(t, w)
			require.Len(t, list, 2)
			require.Equal(t, accounts.SPVVerified, list[0].SPVStatus)
			require.Equal(t, accounts.SPVVerified, list[1].SPVStatus)
			remove := func() { require.NoError(t, w.UpdateAddressHistory(a.PubkeyScriptHashHex(), h[:1])) }
			reorg := func() {
				synctest.Wait()
				c.blocks[10] = &wire.BlockHeader{PrevBlock: parentBlock.BlockHash(), Timestamp: time.Unix(650, 0)}
				c.tip = 13
				c.onEvent(headers.EventReorg)
			}
			if removeFirst {
				remove()
				outs, err := w.SpendableOutputs()
				require.NoError(t, err)
				require.Empty(t, outs)
				reorg()
			} else {
				reorg()
				remove()
			}
			require.NoError(t, w.UpdateAddressHistory(a.PubkeyScriptHashHex(), h[:1]))
			balance, err := w.Balance()
			require.NoError(t, err)
			require.Equal(t, newBalance(1000, 0), balance, "withdrawal first: %t", removeFirst)
		})
	}
}

// A header cache that is still catching up after restart cannot release a
// withdrawn spend. Reconcile it as soon as the replacement block is available.
func TestWithdrawnSpendAtStartup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := signingAddress(t, signing.ScriptTypeP2WPKH, 0)
		spend := newTx(chainhash.HashH(nil), 0, a, 100)
		hash := spend.TxHash()
		block := chainhash.HashH([]byte("previous block"))
		path := filepath.Join(t.TempDir(), "wallet.db")
		db, err := transactionsdb.NewDB(path)
		require.NoError(t, err)
		require.NoError(t, transactions.DBUpdate(db, func(w transactions.DBTxInterface) error {
			if err := w.PutTx(hash, spend, 10); err != nil {
				return err
			}
			if err := w.SetInclusion(hash, transactions.Inclusion{BlockHash: &block}); err != nil {
				return err
			}
			return w.PutTx(hash, spend, 0)
		}))
		require.NoError(t, db.Close())
		c := &testChain{tip: 9}
		wallet, closeWallet := openSPVWallet(t, path, c, &bm.BlockchainMock{})
		defer closeWallet()
		synctest.Wait()
		list := walletHistory(t, wallet)
		require.Len(t, list, 1)
		require.Equal(t, accounts.SPVAwaiting, list[0].SPVStatus)
		c.tip = 10
		c.blocks = map[int]*wire.BlockHeader{10: {}}
		c.onEvent(headers.EventSynced)
		require.Empty(t, walletHistory(t, wallet))
	})
}

// An outgoing record can verify before its funding receipt when the older proof is still pending.
func TestReceiptProofPending(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := signingAddress(t, signing.ScriptTypeP2WPKH, 0)
		recipient := signingAddress(t, signing.ScriptTypeP2WPKH, 1)
		parent := newTx(chainhash.HashH(nil), 0, a, 1000)
		child := newTx(parent.TxHash(), 0, recipient, 900)
		signTestInput(t, child, 0, a, parent)
		s := newSignatureTest(t)
		s.blockchainMock.RegisterTxs(parent, child)
		s.blockchainMock.On("GetMerkle", parent.TxHash(), 10).Return((*blockchain.GetMerkleResult)(nil), errors.New("timeout"))
		s.blockAt(10, parent, child)
		w := s.transactions
		h := txHistory(parent, child)
		h[0].Height, h[1].Height = 10, 10
		for _, e := range h {
			s.notifierMock.On("Put", e.TXHash[:]).Return(nil)
		}
		require.NoError(t, w.UpdateAddressHistory(a.PubkeyScriptHashHex(), h))
		synctest.Wait()
		list := walletHistory(t, w)
		require.Len(t, list, 2)
		require.Equal(t, accounts.SPVVerified, list[1].SPVStatus)
		require.True(t, list.VerificationIncomplete())
		require.Zero(t, list[1].Balance.BigInt().Sign())
		// Withdrawing the height of a known funding receipt cannot make this
		// incomplete history exportable either.
		h[0].Height = 0
		require.NoError(t, w.UpdateAddressHistory(a.PubkeyScriptHashHex(), h))
		synctest.Wait()
		require.True(t, walletHistory(t, w).VerificationIncomplete())
	})
}

// If Electrum omits a known funding receipt, its verified spend keeps the
// same direction, amount and fee. Only the return of the proven receipt
// restores the historical balance. Its spent output stays unavailable.
func TestWithdrawnFunding(t *testing.T) {
	s := newSignatureTest(t)
	a := signingAddress(t, signing.ScriptTypeP2WPKH, 0)
	recipient := signingAddress(t, signing.ScriptTypeP2WPKH, 1)
	parent := newTx(chainhash.HashH(nil), 0, a, 1000)
	child := newTx(parent.TxHash(), 0, recipient, 600)
	child.AddTxOut(wire.NewTxOut(300, a.PubkeyScript()))
	signTestInput(t, child, 0, a, parent)
	s.blockchainMock.RegisterTxs(parent, child)
	s.blockAt(5, parent)
	s.blockAt(10, child)
	h := txHistory(parent, child)
	h[1].Height = 10
	s.updateAddressHistory(a, h)
	s.notifierMock.On("Delete", h[0].TXHash[:]).Return(nil).Once()
	s.updateAddressHistory(a, h[1:])
	list := walletHistory(t, s.transactions)
	require.Len(t, list, 1)
	require.Equal(t, accounts.TxTypeSend, list[0].Type)
	require.EqualValues(t, 600, list[0].Amount.BigInt().Int64())
	require.NotNil(t, list[0].Fee)
	require.EqualValues(t, 100, list[0].Fee.BigInt().Int64())
	require.Equal(t, accounts.SPVVerified, list[0].SPVStatus)
	require.True(t, list.VerificationIncomplete())
	outputs, err := s.transactions.SpendableOutputs()
	require.NoError(t, err)
	require.Len(t, outputs, 1)
	require.Contains(t, outputs, wire.OutPoint{Hash: child.TxHash(), Index: 1})

	h[0].Height = 5
	s.updateAddressHistory(a, h)
	list = walletHistory(t, s.transactions)
	require.False(t, list.VerificationIncomplete())
	require.EqualValues(t, 300, list.LatestConfirmedBalance().BigInt().Int64())
	balance, err := s.transactions.Balance()
	require.NoError(t, err)
	require.Equal(t, newBalance(300, 0), balance)
}
