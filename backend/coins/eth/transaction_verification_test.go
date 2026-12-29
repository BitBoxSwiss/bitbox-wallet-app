// SPDX-License-Identifier: Apache-2.0

package eth

import (
	"context"
	"math/big"
	"strings"
	"testing"

	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/eth/erc20"
	ethtypes "github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/eth/types"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/keystore"
	keystoremock "github.com/BitBoxSwiss/bitbox-wallet-app/backend/keystore/mocks"
	ethereum "github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/stretchr/testify/require"
)

// Verification must bind both transaction formats to the expected account, chain, and payload.
// Missing or invalid signatures and legacy signatures without replay protection must fail.
func TestVerifySignedTransaction(t *testing.T) {
	const chainID = uint64(10)
	privateKey := testAccountPrivateKey(t)
	expectedSender := crypto.PubkeyToAddress(privateKey.PublicKey)
	signer := types.LatestSignerForChainID(new(big.Int).SetUint64(chainID))
	recipient := common.Address{1}
	for _, test := range []struct {
		name string
		data types.TxData
	}{
		{"legacy", newTestOutgoingTxData()},
		{"dynamic fee", &types.DynamicFeeTx{
			ChainID: new(big.Int).SetUint64(chainID), To: &recipient,
			GasTipCap: big.NewInt(1), GasFeeCap: big.NewInt(2), Gas: 21000, Value: big.NewInt(1),
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			unsigned := types.NewTx(test.data)
			hash := signer.Hash(unsigned)
			signature, err := crypto.Sign(hash[:], privateKey)
			require.NoError(t, err)
			signed, err := unsigned.WithSignature(signer, signature)
			require.NoError(t, err)
			invalid, err := unsigned.WithSignature(signer, make([]byte, 65))
			require.NoError(t, err)
			switch data := test.data.(type) {
			case *types.LegacyTx:
				data.Nonce++
			case *types.DynamicFeeTx:
				data.Nonce++
			}
			modified, err := types.NewTx(test.data).WithSignature(signer, signature)
			require.NoError(t, err)

			require.NoError(t, verifySignedTransaction(signed, chainID, expectedSender))
			require.Error(t, verifySignedTransaction(signed, chainID, common.Address{2}))
			require.ErrorIs(t, verifySignedTransaction(signed, 1, expectedSender), types.ErrInvalidChainId)
			require.Error(t, verifySignedTransaction(unsigned, chainID, expectedSender))
			require.ErrorIs(t, verifySignedTransaction(invalid, chainID, expectedSender), types.ErrInvalidSig)
			require.Error(t, verifySignedTransaction(modified, chainID, expectedSender))
		})
	}
	require.Error(t, verifySignedTransaction(nil, chainID, expectedSender))
	unprotected, err := types.SignTx(newTestOutgoingTx(), types.HomesteadSigner{}, privateKey)
	require.NoError(t, err)
	require.ErrorIs(t, verifySignedTransaction(unprotected, chainID, expectedSender), types.ErrInvalidChainId)
}

func newWrongSignerKeystore(t *testing.T) *keystoremock.KeystoreMock {
	t.Helper()
	privateKey, err := crypto.HexToECDSA(strings.Repeat("1", 64))
	require.NoError(t, err)
	return &keystoremock.KeystoreMock{SignTransactionFunc: func(value interface{}) error {
		proposal := value.(*TxProposal)
		signed, err := types.SignTx(proposal.Tx, proposal.Signer(), privateKey)
		proposal.Tx = signed
		return err
	}}
}

// ETH and ERC20 sends must reject the wrong signing key without broadcasting or reserving funds.
// The same proposal remains available for a successful retry with the correct key.
func TestSendTxVerifiesSignedTransaction(t *testing.T) {
	for _, txType := range []string{"legacy", "dynamic fee"} {
		for _, asset := range []string{"ETH", "ERC20"} {
			t.Run(txType+"/"+asset, func(t *testing.T) {
				updates := make(chan struct{}, 1)
				account := newAccountWithOptions(t, true, updates)
				defer account.Close()
				client := newTransactionRPCClient(0, 21000, big.NewInt(1), nil)
				account.coin.client = client
				data := newTestOutgoingTxData()
				if asset == "ERC20" {
					account.coin.erc20Token = erc20.NewToken("0x0000000000000000000000000000000000000001", 6)
					contract := account.coin.erc20Token.ContractAddress()
					data.To, data.Value = &contract, new(big.Int)
					data.Data = erc20TransferData(t, common.Address{2}, 100)
				}
				proposal := &pendingTxProposal{txData: data}
				if txType == "dynamic fee" {
					proposal.txData = &types.DynamicFeeTx{
						ChainID: new(big.Int).SetUint64(account.coin.ChainID()),
						To:      data.To, Value: data.Value, Data: data.Data, Gas: data.Gas,
						GasTipCap: data.GasPrice, GasFeeCap: data.GasPrice,
					}
				}
				account.activeTxProposal = proposal
				wrongKeystore := newWrongSignerKeystore(t)
				account.Config().ConnectKeystore = func() (keystore.Keystore, error) { return wrongKeystore, nil }

				txID, err := account.SendTx("")
				require.EqualError(t, err, "transaction signer does not match account")
				require.Empty(t, txID)
				require.Empty(t, client.SendTransactionCalls())
				require.Empty(t, outgoingTxs(t, account))
				require.Empty(t, updates)
				require.Same(t, proposal, account.activeTxProposal)
				require.Nil(t, proposal.signedTx)

				setTransactionSigningKeystore(t, account, account.coin.ChainID())
				txID, err = account.SendTx("")
				require.NoError(t, err)
				require.Len(t, client.SendTransactionCalls(), 1)
				require.Equal(t, client.SendTransactionCalls()[0].Tx.Hash().Hex(), txID)
				require.Len(t, outgoingTxs(t, account), 1)
			})
		}
	}
}

// A cached transaction used for retry must pass verification even though signing is skipped.
func TestSendTxVerifiesCachedTransaction(t *testing.T) {
	account := newAccountWithOptions(t, true, make(chan struct{}, 1))
	defer account.Close()
	client := newTransactionRPCClient(0, 21000, big.NewInt(1), nil)
	account.coin.client = client
	proposal := &TxProposal{ChainID: account.coin.ChainID(), Tx: newTestOutgoingTx()}
	require.NoError(t, newWrongSignerKeystore(t).SignTransaction(proposal))
	account.activeTxProposal = &pendingTxProposal{signedTx: proposal.Tx}

	_, err := account.SendTx("")
	require.EqualError(t, err, "transaction signer does not match account")
	require.Empty(t, client.SendTransactionCalls())
	require.Empty(t, outgoingTxs(t, account))
}

// Generic EVM requests must reject the wrong signing key on both native and other chains,
// including sign-only requests whose returned transaction may be broadcast by the caller.
func TestSignTransactionVerifiesSignedTransaction(t *testing.T) {
	for _, test := range []struct {
		name      string
		chainID   uint64
		broadcast bool
	}{
		{"native broadcast", 11155111, true},
		{"native sign only", 11155111, false},
		{"other chain broadcast", 10, true},
		{"other chain sign only", 10, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			updates := make(chan struct{}, 1)
			account := newAccountWithOptions(t, true, updates)
			defer account.Close()
			client := newTransactionRPCClient(0, 21000, big.NewInt(1), nil)
			wrongKeystore := newWrongSignerKeystore(t)
			connect := func() (keystore.Keystore, error) { return wrongKeystore, nil }
			var pending *PendingTransactions
			if test.chainID == account.coin.ChainID() {
				pending = account.PendingTransactions()
			}

			tx, err := SignTransaction(SignTransactionArgs{
				ChainID: test.chainID, Broadcast: test.broadcast, Transaction: validTransactionRequest(account),
			}, client, account.signingConfiguration, connect, pending, account.log)
			require.EqualError(t, err, "transaction signer does not match account")
			require.Nil(t, tx)
			require.Empty(t, client.SendTransactionCalls())
			require.Empty(t, outgoingTxs(t, account))
			require.Empty(t, updates)
		})
	}
}

// Records loaded after restart must be verified before rebroadcast. Invalid records must not
// prevent valid pending transactions from being rebroadcast.
func TestRebroadcastVerifiesStoredTransactions(t *testing.T) {
	account := newAccountWithOptions(t, true, make(chan struct{}, 1))
	defer account.Close()
	client := newTransactionRPCClient(0, 21000, big.NewInt(1), nil)
	client.TransactionByHashFunc = func(context.Context, common.Hash) (*types.Transaction, bool, error) {
		return nil, false, ethereum.NotFound
	}
	proposal := &TxProposal{ChainID: account.coin.ChainID(), Tx: newTestOutgoingTx()}
	valid, err := types.SignTx(proposal.Tx, proposal.Signer(), testAccountPrivateKey(t))
	require.NoError(t, err)
	require.NoError(t, newWrongSignerKeystore(t).SignTransaction(proposal))
	for _, tx := range []*types.Transaction{valid, proposal.Tx, newTestOutgoingTx()} {
		putOutgoingTx(t, account, &ethtypes.TransactionWithMetadata{Transaction: tx})
	}
	require.NoError(t, account.outgoing.Close())
	account.outgoing, err = NewOutgoingTransactions(account.Config().DBFolder)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, account.outgoing.Close()) })
	sender, unlock, err := account.outgoing.lock(account.coin.ChainID(), account.address.Address)
	require.NoError(t, err)
	defer unlock()

	sender.rebroadcast(client, account.log)
	require.Len(t, client.SendTransactionCalls(), 1)
	require.Equal(t, valid.Hash(), client.SendTransactionCalls()[0].Tx.Hash())
	require.Len(t, sender.records, 3)
}
