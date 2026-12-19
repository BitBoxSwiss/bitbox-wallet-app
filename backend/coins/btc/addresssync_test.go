// SPDX-License-Identifier: Apache-2.0

package btc

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/accounts"
	accountsmock "github.com/BitBoxSwiss/bitbox-wallet-app/backend/accounts/mocks"
	accountstypes "github.com/BitBoxSwiss/bitbox-wallet-app/backend/accounts/types"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/addresses"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/blockchain"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/blockchain/mocks"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/types"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/signing"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/observable"
	electrum "github.com/BitBoxSwiss/block-client-go/electrum/types"
	jsonrpctypes "github.com/BitBoxSwiss/block-client-go/jsonrpc/types"
	"github.com/btcsuite/btcd/chainhash/v2"
	"github.com/btcsuite/btcd/wire/v2"
	"github.com/stretchr/testify/require"
)

func receiveAddress(account *Account, index uint32) *addresses.AccountAddress {
	return addresses.NewAccountAddress(account.Config().SigningConfigurations[0],
		types.Derivation{AddressIndex: index}, account.coin.Net(), account.log)
}

func countSyncEvents(account *Account) *atomic.Int32 {
	var count atomic.Int32
	account.Observe(func(event observable.Event) {
		if event.Subject == string(accountstypes.EventSyncDone) {
			count.Add(1)
		}
	})
	return &count
}

// A header and an early notification must not complete sync. A used receive
// address requires both its history and the new address extending the gap.
// An unrelated background verification must not delay initial completion.
func TestAddressSyncDiscovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		account := mockAccount(t, nil)
		events := countSyncEvents(account)
		chain := &mocks.BlockchainMock{}
		account.coin.TstSetMakeBlockchain(func() blockchain.Interface { return chain })
		connections := make(chan blockchain.ConnectionStatus, 1)
		chain.MockWatchConnections = func() (<-chan blockchain.ConnectionStatus, func()) {
			return connections, func() {}
		}
		var header func(*electrum.Header)
		chain.MockHeadersSubscribe = func(notify func(*electrum.Header)) { header = notify }
		first := receiveAddress(account, 0)
		extra := receiveAddress(account, 20)
		tx := txWithOutputs(&wire.TxOut{Value: 2100, PkScript: first.PubkeyScript()})
		hash := tx.TxHash()
		history := blockchain.TxHistory{{TXHash: blockchain.TXHash(hash)}}
		notifier := &accountsmock.Notifier{}
		notifier.On("Put", hash[:]).Return(nil).Once()
		account.Config().GetNotifier = func(signing.Configurations) accounts.Notifier { return notifier }
		reply := make(chan struct{})
		fetch := make(chan struct{})
		extend := make(chan struct{})
		var subscriptions, histories atomic.Int32
		var notifyFirst func(string)
		chain.MockScriptHashSubscribe = func(_ context.Context, address blockchain.ScriptHashHex, notify func(string)) (string, error) {
			subscriptions.Add(1)
			switch address {
			case first.PubkeyScriptHashHex():
				notifyFirst = notify
				<-reply
				return history.Status(), nil
			case extra.PubkeyScriptHashHex():
				<-extend
			}
			return "", nil
		}
		chain.MockScriptHashGetHistory = func(context.Context, blockchain.ScriptHashHex) (blockchain.TxHistory, error) {
			histories.Add(1)
			<-fetch
			return history, nil
		}
		chain.MockTransactionGet = func(chainhash.Hash) (*wire.MsgTx, error) { return tx, nil }
		require.NoError(t, account.Initialize())
		synctest.Wait()
		header(&electrum.Header{Height: 1})
		synctest.Wait()
		require.False(t, account.Synced())
		require.Zero(t, events.Load())

		connections <- blockchain.ConnectionStatus{Client: chain}
		synctest.Wait()
		require.EqualValues(t, 26, subscriptions.Load())
		go notifyFirst(history.Status())
		synctest.Wait()
		require.False(t, account.Synced())
		close(reply)
		synctest.Wait()
		require.EqualValues(t, 1, histories.Load())
		require.False(t, account.Synced())
		close(fetch)
		synctest.Wait()
		require.EqualValues(t, 27, subscriptions.Load())
		require.False(t, account.Synced())
		require.Zero(t, events.Load())
		verificationDone := account.Synchronizer.IncRequestsCounter()
		close(extend)
		synctest.Wait()
		require.True(t, account.Synced())
		require.EqualValues(t, 1, events.Load())
		verificationDone()
		require.EqualValues(t, 2, events.Load())
		notifier.AssertExpectations(t)
		unused, err := account.subaccounts[0].receiveAddresses.GetUnused()
		require.NoError(t, err)
		require.Len(t, unused, 20)
		require.Equal(t, extra.PubkeyScriptHashHex(), unused[19].PubkeyScriptHashHex())
		notifyFirst(history.Status())
		synctest.Wait()
		require.True(t, account.Synced())
		require.EqualValues(t, 3, events.Load())
		require.EqualValues(t, 1, histories.Load())
	})
}

// Accounts sharing a connection finish independently. An interrupted replay
// cannot complete either account, even if a canceled request returns success.
func TestAddressSyncReconnect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := mockAccount(t, nil)
		cfg := *a.Config()
		cfg.Code = "other"
		cfg.SigningConfigurations = signing.Configurations{
			makeSigningConfiguration(t, a.coin.Net(), signing.ScriptTypeP2WPKH, "m/84'/1'/0'", "other"),
		}
		b := NewAccount(&cfg, a.coin, nil, nil, a.log, nil)
		eventsA, eventsB := countSyncEvents(a), countSyncEvents(b)
		var watchers []chan blockchain.ConnectionStatus
		chain := &mocks.BlockchainMock{}
		chain.MockWatchConnections = func() (<-chan blockchain.ConnectionStatus, func()) {
			ch := make(chan blockchain.ConnectionStatus, 1)
			watchers = append(watchers, ch)
			return ch, func() {}
		}
		a.coin.TstSetMakeBlockchain(func() blockchain.Interface { return chain })
		require.NoError(t, a.Initialize())
		require.NoError(t, b.Initialize())
		defer b.Close()
		blocked := receiveAddress(a, 0).PubkeyScriptHashHex()
		connect := func(hold func(blockchain.ScriptHashHex) bool) chan struct{} {
			closed := make(chan struct{})
			client := &mocks.BlockchainMock{Disconnected: closed}
			var calls atomic.Int32
			client.MockScriptHashSubscribe = func(ctx context.Context, hash blockchain.ScriptHashHex, _ func(string)) (string, error) {
				calls.Add(1)
				if hold(hash) {
					<-ctx.Done()
				}
				return "", nil
			}
			for _, ch := range watchers {
				ch <- blockchain.ConnectionStatus{Client: client}
			}
			synctest.Wait()
			require.EqualValues(t, 52, calls.Load())
			return closed
		}

		first := connect(func(hash blockchain.ScriptHashHex) bool { return hash == blocked })
		require.False(t, a.Synced())
		require.True(t, b.Synced())
		close(first)
		require.False(t, b.Synced())
		for range 2 {
			closed := connect(func(blockchain.ScriptHashHex) bool { return true })
			a.Synchronizer.IncRequestsCounter()()
			b.Synchronizer.IncRequestsCounter()()
			require.False(t, a.Synced())
			require.False(t, b.Synced())
			close(closed)
		}
		synctest.Wait()
		require.Zero(t, eventsA.Load())
		require.EqualValues(t, 1, eventsB.Load())
		connect(func(blockchain.ScriptHashHex) bool { return false })
		require.True(t, a.Synced())
		require.True(t, b.Synced())
		require.EqualValues(t, 1, eventsA.Load())
		require.EqualValues(t, 2, eventsB.Load())
	})
}

// A subscription timeout or a transaction download that exhausts its retries
// before failover closes the client leaves the account unsynced. A new
// connection can complete the pass from the already derived addresses.
// Invalid history data must still trigger a fatal error.
func TestAddressSyncFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		account := mockAccount(t, nil)
		events := countSyncEvents(account)
		connections := make(chan blockchain.ConnectionStatus, 1)
		chain := &mocks.BlockchainMock{}
		chain.MockWatchConnections = func() (<-chan blockchain.ConnectionStatus, func()) {
			return connections, func() {}
		}
		chain.MockScriptHashSubscribe = func(context.Context, blockchain.ScriptHashHex, func(string)) (string, error) {
			return "", context.DeadlineExceeded
		}
		account.coin.TstSetMakeBlockchain(func() blockchain.Interface { return chain })
		require.NoError(t, account.Initialize())
		connections <- blockchain.ConnectionStatus{Client: chain}
		synctest.Wait()
		account.Synchronizer.IncRequestsCounter()()
		require.False(t, account.Synced())
		require.Zero(t, events.Load())
		require.ErrorIs(t, account.Offline(), context.DeadlineExceeded)

		first := receiveAddress(account, 0).PubkeyScriptHashHex()
		history := blockchain.TxHistory{{TXHash: blockchain.TXHash(chainhash.HashH([]byte("tx")))}}
		chain.MockScriptHashSubscribe = func(_ context.Context, hash blockchain.ScriptHashHex, _ func(string)) (string, error) {
			if hash == first {
				return history.Status(), nil
			}
			return "", nil
		}
		chain.MockScriptHashGetHistory = func(context.Context, blockchain.ScriptHashHex) (blockchain.TxHistory, error) {
			return history, nil
		}
		for _, err := range []error{
			&jsonrpctypes.RPCError{Code: -102, Message: "busy"},
			&jsonrpctypes.RPCError{Code: -101, Message: "excessive resource usage"},
			context.DeadlineExceeded,
			context.Canceled,
		} {
			chain.MockTransactionGet = func(chainhash.Hash) (*wire.MsgTx, error) { return nil, err }
			connections <- blockchain.ConnectionStatus{Client: chain}
			synctest.Wait()
			require.False(t, account.FatalError())
			require.ErrorIs(t, account.Offline(), err)
			require.False(t, account.Synced())
			require.Zero(t, events.Load())
		}

		closed := make(chan struct{})
		connections <- blockchain.ConnectionStatus{Client: &mocks.BlockchainMock{Disconnected: closed}}
		synctest.Wait()
		require.True(t, account.Synced())
		require.NoError(t, account.Offline())

		close(closed)
		history = append(history, history[0])
		connections <- blockchain.ConnectionStatus{Client: chain}
		synctest.Wait()
		require.True(t, account.FatalError())
		require.False(t, account.Synced())
	})
}

// Closing an account removes its connection watcher and cancels all in-flight
// subscriptions. Late replies and notifications cannot complete the pass.
func TestAddressSyncClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		account := mockAccount(t, nil)
		events := countSyncEvents(account)
		chain := &mocks.BlockchainMock{}
		account.coin.TstSetMakeBlockchain(func() blockchain.Interface { return chain })
		connections := make(chan blockchain.ConnectionStatus, 1)
		connections <- blockchain.ConnectionStatus{Client: chain}
		unwatched := false
		chain.MockWatchConnections = func() (<-chan blockchain.ConnectionStatus, func()) {
			return connections, func() { unwatched = true }
		}
		var started, canceled atomic.Int32
		chain.MockScriptHashSubscribe = func(ctx context.Context, _ blockchain.ScriptHashHex, notify func(string)) (string, error) {
			started.Add(1)
			<-ctx.Done()
			canceled.Add(1)
			notify("late")
			return "", nil
		}
		require.NoError(t, account.Initialize())
		synctest.Wait()
		require.EqualValues(t, 26, started.Load())
		account.Close()
		synctest.Wait()
		require.True(t, unwatched)
		require.Equal(t, started.Load(), canceled.Load())
		require.False(t, account.Synced())
		require.Zero(t, events.Load())
	})
}
