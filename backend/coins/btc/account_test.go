// SPDX-License-Identifier: Apache-2.0

package btc

import (
	"crypto/sha256"
	"encoding/base64"
	"math/big"
	"os"
	"testing"
	"testing/synctest"
	"time"

	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/accounts"
	accountsMock "github.com/BitBoxSwiss/bitbox-wallet-app/backend/accounts/mocks"
	accountsTypes "github.com/BitBoxSwiss/bitbox-wallet-app/backend/accounts/types"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/addresses"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/blockchain"
	blockchainMock "github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/blockchain/mocks"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/headers"
	headersMock "github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/headers/mocks"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/transactions"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/coin"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/config"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/keystore"
	keystoremock "github.com/BitBoxSwiss/bitbox-wallet-app/backend/keystore/mocks"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/signing"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/logging"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/observable"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/socksproxy"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/test"
	"github.com/btcsuite/btcd/btcutil/v2/hdkeychain"
	"github.com/btcsuite/btcd/chaincfg/v2"
	"github.com/btcsuite/btcd/chainhash/v2"
	"github.com/btcsuite/btcd/wire/v2"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func mockKeystore() *keystoremock.KeystoreMock {
	return &keystoremock.KeystoreMock{
		CanSignMessageFunc: func(coin.Code) bool { return true },
		SignBTCMessageFunc: func(_ []byte, _ signing.AbsoluteKeypath, _ signing.ScriptType, _ coin.Code) ([]byte, error) {
			return []byte("signature"), nil
		},
	}
}

func mockAccount(t *testing.T, accountConfig *config.Account) *Account {
	t.Helper()
	code := coin.CodeTBTC
	unit := "TBTC"
	net := &chaincfg.TestNet3Params

	dbFolder := test.TstTempDir("btc-dbfolder")
	defer func() { _ = os.RemoveAll(dbFolder) }()

	coin := NewCoin(
		code, "Bitcoin Testnet", unit, coin.BtcUnitDefault, net, dbFolder, nil, explorer, "", socksproxy.NewSocksProxy(false, ""))

	blockchainMock := &blockchainMock.BlockchainMock{}
	blockchainMock.MockRegisterOnConnectionErrorChangedEvent = func(f func(error)) {}

	coin.TstSetMakeBlockchain(func() blockchain.Interface { return blockchainMock })

	keypath, err := signing.NewAbsoluteKeypath("m/84'/1'/0'")
	require.NoError(t, err)
	xpub, err := hdkeychain.NewMaster(make([]byte, 32), net)
	require.NoError(t, err)
	xpub, err = xpub.Neuter()
	require.NoError(t, err)

	signingConfigurations := &signing.Configurations{signing.NewBitcoinConfiguration(
		signing.ScriptTypeP2WPKH,
		[]byte{1, 2, 3, 4},
		keypath,
		xpub)}

	defaultConfig := &config.Account{
		Code:                  "accountcode",
		Name:                  "accountname",
		SigningConfigurations: *signingConfigurations,
	}

	if accountConfig == nil {
		accountConfig = defaultConfig
	}

	return NewAccount(
		&accounts.AccountConfig{
			Code:                  accountConfig.Code,
			SigningConfigurations: accountConfig.SigningConfigurations,
			DBFolder:              dbFolder,
			RateUpdater:           nil,
			GetNotifier:           func(signing.Configurations) accounts.Notifier { return nil },
			GetSaveFilename:       func(suggestedFilename string) string { return suggestedFilename },
			ConnectKeystore: func() (keystore.Keystore, error) {
				return mockKeystore(), nil
			},
		},
		coin, nil, nil,
		logging.Get().WithGroup("account_test"),
		nil,
	)
}

func TestAccount(t *testing.T) {
	account := mockAccount(t, nil)
	require.False(t, account.Synced())
	require.NoError(t, account.Initialize())
	require.Eventually(t, account.Synced, time.Second, time.Millisecond*200)

	balance, err := account.Balance()
	require.NoError(t, err)
	require.Equal(t, big.NewInt(0), balance.Available().BigInt())
	require.Equal(t, big.NewInt(0), balance.Incoming().BigInt())

	transactions, err := account.Transactions()
	require.NoError(t, err)
	require.Equal(t, accounts.OrderedTransactions{}, transactions)

	spendableOutputs, err := account.SpendableOutputs()
	require.NoError(t, err)
	require.Equal(t, []*SpendableOutput{}, spendableOutputs)
}

func TestReusedAddresses(t *testing.T) {
	script1 := []byte{0x01}
	script2 := []byte{0x02}
	address1 := addresses.NewAddressID(script1)
	address2 := addresses.NewAddressID(script2)
	makeOutput := func(index uint32, pkScript []byte) map[wire.OutPoint]*wire.TxOut {
		return map[wire.OutPoint]*wire.TxOut{
			{Index: index}: wire.NewTxOut(0, pkScript),
		}
	}
	testCases := []struct {
		name               string
		candidateAddresses map[addresses.AddressID]struct{}
		indexedOutputs     map[wire.OutPoint]*wire.TxOut
		want               map[addresses.AddressID]struct{}
	}{
		{
			name: "two indexed outputs on same address",
			candidateAddresses: map[addresses.AddressID]struct{}{
				address1: {},
			},
			indexedOutputs: map[wire.OutPoint]*wire.TxOut{
				{Index: 0}: wire.NewTxOut(0, script1),
				{Index: 1}: wire.NewTxOut(0, script1),
			},
			want: map[addresses.AddressID]struct{}{
				address1: {},
			},
		},
		{
			name: "spent sibling regression",
			candidateAddresses: map[addresses.AddressID]struct{}{
				address1: {},
			},
			indexedOutputs: map[wire.OutPoint]*wire.TxOut{
				{Index: 0}: wire.NewTxOut(0, script1),
				{Index: 1}: wire.NewTxOut(0, script1),
				{Index: 2}: wire.NewTxOut(0, script2),
			},
			want: map[addresses.AddressID]struct{}{
				address1: {},
			},
		},
		{
			name: "single indexed output does not count as reuse",
			candidateAddresses: map[addresses.AddressID]struct{}{
				address1: {},
			},
			indexedOutputs: map[wire.OutPoint]*wire.TxOut{
				{Index: 0}: wire.NewTxOut(0, script1),
				{Index: 1}: wire.NewTxOut(0, script2),
			},
			want: map[addresses.AddressID]struct{}{},
		},
		{
			name: "subset request ignores reuse on other addresses",
			candidateAddresses: map[addresses.AddressID]struct{}{
				address2: {},
			},
			indexedOutputs: map[wire.OutPoint]*wire.TxOut{
				{Index: 0}: wire.NewTxOut(0, script1),
				{Index: 1}: wire.NewTxOut(0, script1),
				{Index: 2}: wire.NewTxOut(0, script2),
			},
			want: map[addresses.AddressID]struct{}{},
		},
		{
			name:               "empty candidate set",
			candidateAddresses: map[addresses.AddressID]struct{}{},
			indexedOutputs:     makeOutput(0, script1),
			want:               map[addresses.AddressID]struct{}{},
		},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			require.Equal(t, testCase.want, reusedAddresses(testCase.candidateAddresses, testCase.indexedOutputs))
		})
	}
}

func TestInsuredAccountAddresses(t *testing.T) {
	net := &chaincfg.TestNet3Params

	wrapSegKeypath, err := signing.NewAbsoluteKeypath("m/49'/1'/0'")
	require.NoError(t, err)
	wrappedSeed := sha256.Sum256([]byte("wrapped"))
	wrapSegXpub, err := hdkeychain.NewMaster(wrappedSeed[:], net)
	require.NoError(t, err)
	wrapSegXpub, err = wrapSegXpub.Neuter()
	require.NoError(t, err)

	natSegKeypath, err := signing.NewAbsoluteKeypath("m/84'/1'/0'")
	require.NoError(t, err)
	natSegSeed := sha256.Sum256([]byte("native"))
	natSegXpub, err := hdkeychain.NewMaster(natSegSeed[:], net)
	require.NoError(t, err)
	natSegXpub, err = natSegXpub.Neuter()
	require.NoError(t, err)

	signingConfigurations := signing.Configurations{
		signing.NewBitcoinConfiguration(
			signing.ScriptTypeP2WPKHP2SH,
			[]byte{1, 2, 3, 4},
			wrapSegKeypath,
			wrapSegXpub),
		signing.NewBitcoinConfiguration(
			signing.ScriptTypeP2WPKH,
			[]byte{1, 2, 3, 4},
			natSegKeypath,
			natSegXpub),
	}
	account := mockAccount(t, &config.Account{
		Code:                  "accountcode",
		Name:                  "accountname",
		SigningConfigurations: signingConfigurations,
	})
	require.NoError(t, account.Initialize())
	require.Eventually(t, account.Synced, time.Second, time.Millisecond*200)

	// Wrapped segwit stays scanned, but it is no longer exposed in generic receive flows.
	addressList, err := account.GetUnusedReceiveAddresses()
	require.NoError(t, err)
	require.Len(t, addressList, 1)
	require.Len(t, addressList[0].Addresses, 20)
	require.Equal(t, signing.ScriptTypeP2WPKH, *addressList[0].ScriptType)

	// Create a new insured account.
	account2 := mockAccount(t, &config.Account{
		Code:                  "accountcode2",
		Name:                  "accountname2",
		SigningConfigurations: signingConfigurations,
		InsuranceStatus:       "active",
	})

	require.NoError(t, account2.Initialize())
	require.Eventually(t, account2.Synced, time.Second, time.Millisecond*200)

	// native segwit is the only address type available.
	addressList, err = account2.GetUnusedReceiveAddresses()
	require.NoError(t, err)
	require.Len(t, addressList, 1)
	require.Len(t, addressList[0].Addresses, 20)
	require.Equal(t, signing.ScriptTypeP2WPKH, *addressList[0].ScriptType)

}

func TestSignAddress(t *testing.T) {
	account := mockAccount(t, nil)
	require.NoError(t, account.Initialize())
	require.Eventually(t, account.Synced, time.Second, time.Millisecond*200)
	// pt2r is not an available script type in the mocked account.
	_, _, err := SignBTCMessageUnusedAddress(account, "Hello there", signing.ScriptTypeP2TR)
	require.Error(t, err)
	address, signature, err := SignBTCMessageUnusedAddress(account, "Hello there", signing.ScriptTypeP2WPKH)
	require.NoError(t, err)
	require.NotEmpty(t, address)
	require.Equal(t, base64.StdEncoding.EncodeToString([]byte("signature")), signature)
	address, signature, err = SignBTCMessageUnusedAddress(account, "", signing.ScriptTypeP2WPKH)
	require.NoError(t, err)
	require.NotEmpty(t, address)
	require.Equal(t, base64.StdEncoding.EncodeToString([]byte("signature")), signature)

}

func TestIsChange(t *testing.T) {
	account := mockAccount(t, nil)
	require.NoError(t, account.Initialize())
	require.Eventually(t, account.Synced, time.Second, time.Millisecond*200)
	account.ensureAddresses()
	for _, subaccunt := range account.subaccounts {
		unusedReceiveAddresses, err := subaccunt.receiveAddresses.GetUnused()
		require.NoError(t, err)
		unusedChangeAddresses, err := subaccunt.changeAddresses.GetUnused()
		require.NoError(t, err)
		// check IsChange returns true for all change addresses
		for _, changeAddress := range unusedChangeAddresses {
			require.True(t, account.IsChange(changeAddress.PubkeyScriptHashHex()))
		}
		// ensure no false positives
		for _, address := range unusedReceiveAddresses {
			require.False(t, account.IsChange(address.PubkeyScriptHashHex()))
		}
	}
}

func makeSigningConfiguration(
	t *testing.T,
	net *chaincfg.Params,
	scriptType signing.ScriptType,
	keypath string,
	seedLabel string,
) *signing.Configuration {
	t.Helper()
	absoluteKeypath, err := signing.NewAbsoluteKeypath(keypath)
	require.NoError(t, err)
	seed := sha256.Sum256([]byte(seedLabel))
	xpub, err := hdkeychain.NewMaster(seed[:], net)
	require.NoError(t, err)
	xpub, err = xpub.Neuter()
	require.NoError(t, err)
	return signing.NewBitcoinConfiguration(scriptType, []byte{1, 2, 3, 4}, absoluteKeypath, xpub)
}

func mockUnifiedAccount(t *testing.T) *Account {
	t.Helper()
	net := &chaincfg.TestNet3Params
	signingConfigurations := signing.Configurations{
		makeSigningConfiguration(t, net, signing.ScriptTypeP2WPKH, "m/84'/1'/0'", "native"),
		makeSigningConfiguration(t, net, signing.ScriptTypeP2WPKHP2SH, "m/49'/1'/0'", "wrapped"),
	}
	account := mockAccount(t, &config.Account{
		Code:                  "accountcode-unified",
		Name:                  "accountname-unified",
		SigningConfigurations: signingConfigurations,
	})
	require.NoError(t, account.Initialize())
	require.Eventually(t, account.Synced, time.Second, time.Millisecond*200)
	account.ensureAddresses()
	account.coin.headers = &headersMock.Interface{}
	return account
}

func txWithOutputs(outputs ...*wire.TxOut) *wire.MsgTx {
	tx := wire.NewMsgTx(2)
	tx.AddTxIn(&wire.TxIn{
		PreviousOutPoint: wire.OutPoint{},
		Sequence:         wire.MaxTxInSequenceNum,
	})
	for _, txOut := range outputs {
		tx.AddTxOut(txOut)
	}
	return tx
}

func putWalletTransaction(
	t *testing.T,
	account *Account,
	tx *wire.MsgTx,
	height int,
	timestamp *time.Time,
	scriptHashes ...blockchain.ScriptHashHex,
) {
	t.Helper()
	err := transactions.DBUpdate(account.db, func(dbTx transactions.DBTxInterface) error {
		txHash := tx.TxHash()
		if err := dbTx.PutTx(txHash, tx, height); err != nil {
			return err
		}
		for _, scriptHash := range scriptHashes {
			if err := dbTx.AddAddressToTx(txHash, scriptHash); err != nil {
				return err
			}
		}
		if height > 0 {
			header := &wire.BlockHeader{MerkleRoot: txHash}
			if timestamp != nil {
				header.Timestamp = *timestamp
			}
			block := header.BlockHash()
			account.coin.headers.(*headersMock.Interface).On("VerifiedHeaderByHeight", height).Return(header, 120, nil)
			return dbTx.SetInclusion(txHash, transactions.Inclusion{BlockHash: &block})
		}
		return nil
	})
	require.NoError(t, err)
}

// A rejected proof warns immediately, even at one confirmation. The warning
// survives correction of one rejected proof while another rejection is active.
// Withdrawing the remaining claim removes the last failure.
func TestHasSPVFailures(t *testing.T) {
	account := mockUnifiedAccount(t)
	a := txWithOutputs(wire.NewTxOut(1, []byte{1}))
	b := txWithOutputs(wire.NewTxOut(2, []byte{2}))
	putWalletTransaction(t, account, a, 120, nil)
	putWalletTransaction(t, account, b, 99, nil)
	assertWarning := func(want bool) {
		t.Helper()
		got, err := account.HasSPVFailures()
		require.NoError(t, err)
		require.Equal(t, want, got)
	}
	setFailed := func(tx *wire.MsgTx, failed bool) {
		t.Helper()
		require.NoError(t, transactions.DBUpdate(account.db, func(db transactions.DBTxInterface) error {
			info, err := db.TxInfo(tx.TxHash())
			if err != nil {
				return err
			}
			return db.SetInclusion(tx.TxHash(), transactions.Inclusion{BlockHash: info.Inclusion.BlockHash, Failed: failed})
		}))
	}
	assertWarning(false)
	setFailed(a, true)
	assertWarning(true)
	setFailed(b, true)
	assertWarning(true)
	setFailed(a, false)
	assertWarning(true)
	require.NoError(t, transactions.DBUpdate(account.db, func(db transactions.DBTxInterface) error {
		return db.PutTx(b.TxHash(), b, 0)
	}))
	assertWarning(false)
}

// A payment omitted from every history warns at six local confirmations.
// A restored report or a reorg clears it, and resync must not flash a stale warning.
func TestWithdrawnTransactionWarning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		account := mockAccount(t, nil)
		notifier := &accountsMock.Notifier{}
		notifier.On("Put", mock.Anything).Return(nil)
		notifier.On("Delete", mock.Anything).Return(nil)
		account.Config().GetNotifier = func(signing.Configurations) accounts.Notifier { return notifier }
		chain := &headersMock.Interface{}
		var onHeader func(headers.Event)
		chain.On("SubscribeEvent", mock.Anything).Return(func(f func(headers.Event)) func() {
			onHeader = f
			return func() {}
		})
		peer := &blockchainMock.BlockchainMock{}
		account.coin.initialized = true
		account.coin.headers = chain
		account.coin.blockchain = peer
		require.NoError(t, account.Initialize())
		defer account.Close()
		synctest.Wait()
		unused, err := account.subaccounts[0].receiveAddresses.GetUnused()
		require.NoError(t, err)
		a, b := unused[0], unused[1]
		tx := txWithOutputs(wire.NewTxOut(100, a.PubkeyScript()), wire.NewTxOut(200, b.PubkeyScript()))
		hash := tx.TxHash()
		sibling := chainhash.HashH([]byte("coinbase"))
		header := &wire.BlockHeader{MerkleRoot: chainhash.DoubleHashH(append(sibling[:], hash[:]...))}
		tip := 104
		chain.On("VerifiedHeaderByHeight", 100).Return(func(int) (*wire.BlockHeader, int, error) {
			return header, tip, nil
		})
		peer.MockTransactionGet = func(chainhash.Hash) (*wire.MsgTx, error) { return tx, nil }
		peer.MockGetMerkle = func(chainhash.Hash, int) (*blockchain.GetMerkleResult, error) {
			return &blockchain.GetMerkleResult{Pos: 1, Merkle: []blockchain.TXHash{blockchain.TXHash(sibling)}}, nil
		}
		report := blockchain.TxHistory{{TXHash: blockchain.TXHash(hash), Height: 100}}
		update := func(addr *addresses.AccountAddress, history blockchain.TxHistory) {
			t.Helper()
			require.NoError(t, account.transactions.UpdateAddressHistory(addr.PubkeyScriptHashHex(), history))
			synctest.Wait()
		}
		assertWarning := func(want bool) {
			t.Helper()
			got, err := account.HasSPVFailures()
			require.NoError(t, err)
			require.Equal(t, want, got)
		}
		update(a, report)
		update(b, report)
		update(a, nil)
		update(b, nil)
		assertWarning(false)
		tip++
		onHeader(headers.EventSynced)
		synctest.Wait()
		assertWarning(true)
		update(a, blockchain.TxHistory{{TXHash: blockchain.TXHash(hash), Height: 0}})
		assertWarning(false)
		update(a, nil)
		assertWarning(true)

		// During reconnect the subscription can finish before the history request.
		account.ResetSynced()
		resume := make(chan struct{})
		peer.MockScriptHashSubscribe = func(start func() func(), id blockchain.ScriptHashHex, notify func(string)) {
			defer start()()
			if id == a.PubkeyScriptHashHex() {
				notify(report.Status())
			}
		}
		peer.MockScriptHashGetHistory = func(blockchain.ScriptHashHex) (blockchain.TxHistory, error) {
			<-resume
			return report, nil
		}
		account.subscribeAddress(a)
		synctest.Wait()
		require.False(t, account.Synced())
		assertWarning(false)
		close(resume)
		synctest.Wait()
		require.True(t, account.Synced())
		assertWarning(false)
		update(b, report)
		update(a, nil)
		assertWarning(false)
		update(b, nil)
		assertWarning(true)
		header = &wire.BlockHeader{Nonce: 1}
		onHeader(headers.EventReorg)
		synctest.Wait()
		assertWarning(false)
	})
}

// A confirmed transaction only attributes use to scripts it actually touches. Pending
// payments and an unrelated address listed by the server do not become used addresses.
func TestGetUsedAddressesIgnoresUnconfirmedTransactions(t *testing.T) {
	account := mockUnifiedAccount(t)

	firstScriptUnusedReceive, err := account.subaccounts[0].receiveAddresses.GetUnused()
	require.NoError(t, err)
	secondScriptUnusedReceive, err := account.subaccounts[1].receiveAddresses.GetUnused()
	require.NoError(t, err)

	firstScriptAddress := firstScriptUnusedReceive[0]
	secondScriptAddress := secondScriptUnusedReceive[0]

	confirmedAt := time.Date(2025, 1, 15, 11, 0, 0, 0, time.UTC)
	putWalletTransaction(
		t,
		account,
		txWithOutputs(&wire.TxOut{
			Value:    2100,
			PkScript: firstScriptAddress.PubkeyScript(),
		}),
		100,
		&confirmedAt,
		firstScriptAddress.PubkeyScriptHashHex(),
		secondScriptAddress.PubkeyScriptHashHex(),
	)

	putWalletTransaction(
		t,
		account,
		txWithOutputs(&wire.TxOut{
			Value:    4200,
			PkScript: secondScriptAddress.PubkeyScript(),
		}),
		0,
		nil,
		secondScriptAddress.PubkeyScriptHashHex(),
	)

	usedAddresses, err := account.GetUsedAddresses()
	require.NoError(t, err)
	require.Len(t, usedAddresses, 1)
	require.Equal(t, firstScriptAddress.ID(), usedAddresses[0].AddressID)
	require.Equal(t, UsedAddressTypeReceive, usedAddresses[0].AddressType)
	require.NotNil(t, usedAddresses[0].LastUsed)
	require.Equal(t, confirmedAt, *usedAddresses[0].LastUsed)
}

func TestGetUsedAddressesMixedScriptTypes(t *testing.T) {
	account := mockUnifiedAccount(t)

	firstScriptUnusedReceive, err := account.subaccounts[0].receiveAddresses.GetUnused()
	require.NoError(t, err)
	secondScriptUnusedChange, err := account.subaccounts[1].changeAddresses.GetUnused()
	require.NoError(t, err)

	firstScriptAddress := firstScriptUnusedReceive[0]
	secondScriptAddress := secondScriptUnusedChange[0]

	firstTimestamp := time.Date(2025, 1, 12, 9, 0, 0, 0, time.UTC)
	secondTimestamp := time.Date(2025, 1, 21, 10, 30, 0, 0, time.UTC)

	putWalletTransaction(
		t,
		account,
		txWithOutputs(
			&wire.TxOut{
				Value:    1000,
				PkScript: firstScriptAddress.PubkeyScript(),
			},
			&wire.TxOut{
				Value:    700,
				PkScript: secondScriptAddress.PubkeyScript(),
			},
		),
		100,
		&firstTimestamp,
		firstScriptAddress.PubkeyScriptHashHex(),
		secondScriptAddress.PubkeyScriptHashHex(),
	)
	putWalletTransaction(
		t,
		account,
		txWithOutputs(&wire.TxOut{
			Value:    900,
			PkScript: secondScriptAddress.PubkeyScript(),
		}),
		120,
		&secondTimestamp,
		secondScriptAddress.PubkeyScriptHashHex(),
	)

	usedAddresses, err := account.GetUsedAddresses()
	require.NoError(t, err)
	require.Len(t, usedAddresses, 2)
	require.Equal(t, secondScriptAddress.ID(), usedAddresses[0].AddressID)
	require.Equal(t, firstScriptAddress.ID(), usedAddresses[1].AddressID)

	usedAddressesByID := map[string]UsedAddress{}
	for _, addr := range usedAddresses {
		usedAddressesByID[addr.AddressID] = addr
	}

	firstResult, ok := usedAddressesByID[firstScriptAddress.ID()]
	require.True(t, ok)
	require.Equal(t, UsedAddressTypeReceive, firstResult.AddressType)

	secondResult, ok := usedAddressesByID[secondScriptAddress.ID()]
	require.True(t, ok)
	require.Equal(t, UsedAddressTypeChange, secondResult.AddressType)
	require.NotNil(t, secondResult.LastUsed)
	require.Equal(t, secondTimestamp, *secondResult.LastUsed)
}

func TestGetUsedAddressesSortsByHeightWhenTimestampsMatch(t *testing.T) {
	account := mockUnifiedAccount(t)

	firstUnusedReceive, err := account.subaccounts[0].receiveAddresses.GetUnused()
	require.NoError(t, err)
	secondUnusedReceive, err := account.subaccounts[1].receiveAddresses.GetUnused()
	require.NoError(t, err)

	firstAddress := firstUnusedReceive[0]
	secondAddress := secondUnusedReceive[0]

	putWalletTransaction(
		t,
		account,
		txWithOutputs(&wire.TxOut{
			Value:    1000,
			PkScript: firstAddress.PubkeyScript(),
		}),
		90,
		nil,
		firstAddress.PubkeyScriptHashHex(),
	)
	putWalletTransaction(
		t,
		account,
		txWithOutputs(&wire.TxOut{
			Value:    2000,
			PkScript: secondAddress.PubkeyScript(),
		}),
		120,
		nil,
		secondAddress.PubkeyScriptHashHex(),
	)

	usedAddresses, err := account.GetUsedAddresses()
	require.NoError(t, err)
	require.Len(t, usedAddresses, 2)
	require.Equal(t, secondAddress.ID(), usedAddresses[0].AddressID)
	require.Equal(t, firstAddress.ID(), usedAddresses[1].AddressID)
	require.Equal(t, usedAddresses[0].LastUsed, usedAddresses[1].LastUsed)
}

func TestGetUsedAddressesFatalError(t *testing.T) {
	account := mockUnifiedAccount(t)
	account.fatalError.Store(true)

	usedAddresses, err := account.GetUsedAddresses()
	require.Nil(t, usedAddresses)
	require.EqualError(t, err, "can't call GetUsedAddresses() after a fatal error")
}

func TestSignBTCMessageSupportsChangeAddress(t *testing.T) {
	account := mockAccount(t, nil)
	require.NoError(t, account.Initialize())
	require.Eventually(t, account.Synced, time.Second, time.Millisecond*200)
	account.ensureAddresses()

	unusedChangeAddresses, err := account.subaccounts[0].changeAddresses.GetUnused()
	require.NoError(t, err)
	changeAddress := unusedChangeAddresses[0]

	keystoreMock := mockKeystore()
	account.Config().ConnectKeystore = func() (keystore.Keystore, error) {
		return keystoreMock, nil
	}

	address, signature, err := account.SignBTCMessageForAddress(changeAddress.ID(), "Hello")
	require.NoError(t, err)
	require.Equal(t, changeAddress.EncodeForHumans(), address)
	require.Equal(t, base64.StdEncoding.EncodeToString([]byte("signature")), signature)
	signCalls := keystoreMock.SignBTCMessageCalls()
	require.Len(t, signCalls, 1)
	require.Equal(t, changeAddress.AbsoluteKeypath(), signCalls[0].Keypath)
	require.Equal(t, changeAddress.AccountConfiguration.ScriptType(), signCalls[0].ScriptType)
}

func TestSignBTCMessageForAddressEdgeCases(t *testing.T) {
	account := mockAccount(t, nil)
	require.NoError(t, account.Initialize())
	require.Eventually(t, account.Synced, time.Second, time.Millisecond*200)

	account.ensureAddresses()
	unusedReceiveAddresses, err := account.subaccounts[0].receiveAddresses.GetUnused()
	require.NoError(t, err)
	validID := unusedReceiveAddresses[0].ID()

	t.Run("empty addressID", func(t *testing.T) {
		_, _, err := account.SignBTCMessageForAddress("", "Hello")
		require.Error(t, err)
	})

	t.Run("empty message", func(t *testing.T) {
		_, _, err := account.SignBTCMessageForAddress(validID, "")
		require.Error(t, err)
	})

	t.Run("address not found", func(t *testing.T) {
		_, _, err := account.SignBTCMessageForAddress("nonexistent-hash", "Hello")
		require.Error(t, err)
		require.Contains(t, err.Error(), "not found")
	})
}

// A rejected proof must refresh the banner before an unrelated subscription
// finishes, without announcing that the whole account is synced.
func TestRejectedProofDuringSync(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		account := mockAccount(t, nil)
		notifier := &accountsMock.Notifier{}
		notifier.On("Put", mock.Anything).Return(nil)
		account.Config().GetNotifier = func(signing.Configurations) accounts.Notifier { return notifier }
		chain := &headersMock.Interface{}
		chain.On("SubscribeEvent", mock.Anything).Return(func() {})
		chain.On("VerifiedHeaderByHeight", 10).Return(&wire.BlockHeader{}, 20, nil)
		peer := &blockchainMock.BlockchainMock{}
		account.coin.initialized = true
		account.coin.headers = chain
		account.coin.blockchain = peer
		var finish func()
		peer.MockScriptHashSubscribe = func(begin func() func(), _ blockchain.ScriptHashHex, _ func(string)) {
			if finish == nil {
				finish = begin()
			}
		}
		require.NoError(t, account.Initialize())
		defer account.Close()
		synctest.Wait()
		var refresh, synced bool
		account.Observe(func(event observable.Event) {
			switch accountsTypes.Event(event.Subject) {
			case accountsTypes.EventSPVStatusChanged:
				refresh = true
			case accountsTypes.EventSyncDone:
				synced = true
			}
		})
		unused, err := account.subaccounts[0].receiveAddresses.GetUnused()
		require.NoError(t, err)
		tx := txWithOutputs(wire.NewTxOut(100, unused[0].PubkeyScript()))
		peer.MockTransactionGet = func(chainhash.Hash) (*wire.MsgTx, error) { return tx, nil }
		peer.MockGetMerkle = func(chainhash.Hash, int) (*blockchain.GetMerkleResult, error) {
			return nil, blockchain.ErrInvalidMerkleProof
		}
		history := blockchain.TxHistory{{TXHash: blockchain.TXHash(tx.TxHash()), Height: 10}}
		require.NoError(t, account.transactions.UpdateAddressHistory(unused[0].PubkeyScriptHashHex(), history))
		synctest.Wait()
		failed, err := account.HasSPVFailures()
		require.NoError(t, err)
		require.True(t, failed)
		require.True(t, refresh)
		require.False(t, synced)
		finish()
		synctest.Wait()
		require.True(t, synced)
	})
}

// A missing local payment has at least as many confirmations as a verified
// spend of its change. Restoring its history or losing the proof clears the warning.
func TestMissingChangeParentWarning(t *testing.T) {
	account := mockUnifiedAccount(t)
	defer account.Close()
	parent := txWithOutputs(wire.NewTxOut(100, []byte{1}))
	child := txWithOutputs(wire.NewTxOut(90, []byte{2}))
	child.TxIn[0].PreviousOutPoint.Hash = parent.TxHash()
	require.NoError(t, transactions.DBUpdate(account.db, func(db transactions.DBTxInterface) error {
		if err := db.PutBroadcast(parent, 0); err != nil {
			return err
		}
		if err := db.PutTx(child.TxHash(), child, 116); err != nil {
			return err
		}
		return db.DeleteIfUnreported(parent.TxHash())
	}))
	check := func(want bool) {
		t.Helper()
		warning, err := account.HasSPVFailures()
		require.NoError(t, err)
		require.Equal(t, want, warning)
	}
	check(false)
	putWalletTransaction(t, account, child, 116, nil, "change")
	check(false)
	putWalletTransaction(t, account, child, 115, nil, "change")
	check(true)
	require.NoError(t, transactions.DBUpdate(account.db, func(db transactions.DBTxInterface) error {
		return db.SetInclusion(child.TxHash(), transactions.Inclusion{})
	}))
	check(false)
	putWalletTransaction(t, account, child, 115, nil, "change")
	check(true)
	putWalletTransaction(t, account, parent, 0, nil, "change")
	check(false)
}
