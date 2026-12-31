// SPDX-License-Identifier: Apache-2.0

package btc

import (
	"context"
	"sync/atomic"

	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/addresses"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/blockchain"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/electrum"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/errp"
	"golang.org/x/sync/errgroup"
)

type addressStatus struct {
	address *addresses.AccountAddress
	status  string
}

// Each account runs one pass per connection. Callbacks retained by the client
// only need the notification channel and cancellation signal for that pass.
type addressSync struct {
	client  blockchain.AddressClient
	done    <-chan struct{}
	changes chan addressStatus
}

func (pass *addressSync) active() bool {
	select {
	case <-pass.client.Done():
		return false
	case <-pass.done:
		return false
	default:
		return true
	}
}

// A header update can drain the request counter before discovery even starts.
// A completed pass is valid only for the lifetime of its account and connection.
func (account *Account) addressesSynced() bool {
	pass := account.syncedPass.Load()
	return pass != nil && pass.active() && !account.fatalError.Load()
}

func (account *Account) watchConnections(ctx context.Context, connections <-chan blockchain.ConnectionStatus) {
	for {
		select {
		case <-ctx.Done():
			return
		case status, ok := <-connections:
			if !ok || ctx.Err() != nil {
				return
			}
			if status.Err != nil {
				account.log.WithError(status.Err).Warn("Connection to blockchain backend lost")
				account.SetOffline(status.Err)
				continue
			}
			account.syncAddresses(ctx, status.Client)
		}
	}
}

func (account *Account) syncAddresses(ctx context.Context, client blockchain.AddressClient) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	pass := &addressSync{client: client, done: ctx.Done(), changes: make(chan addressStatus, 1)}
	if !pass.active() {
		return
	}
	// Cancellation interrupts queued subscriptions, history requests and
	// transaction downloads. Synced also checks the connection directly,
	// so it cannot lag behind this goroutine when failover starts.
	go func() {
		select {
		case <-client.Done():
			cancel()
		case <-ctx.Done():
		}
	}()

	defer account.syncedPass.Store(nil)
	unlock := account.minRelayFeeRateLock.Lock()
	account.minRelayFeeRate = nil
	unlock()
	atomic.StoreUint32(&account.syncedAddressesCount, 0)
	account.SetOffline(nil)
	account.log.Debug("Connection to blockchain backend established")

	// Only successful discovery can complete the initial sync. A background
	// header or verification task may finish before or after this pass.
	var change *addressStatus
	for {
		err := account.discoverAddresses(ctx, pass, change)
		if err != nil || !pass.active() {
			account.syncedPass.Store(nil)
			if err != nil && pass.active() && !account.fatalError.Load() {
				account.log.WithError(err).Error("Address synchronization failed")
				account.SetOffline(err)
			}
			return
		}
		if change == nil {
			account.syncedPass.Store(pass)
			account.NotifyInitialSync()
		} else {
			account.NotifySyncDone()
		}
		select {
		case <-ctx.Done():
			return
		case status := <-pass.changes:
			change = &status
		}
	}
}

// Subscribe to all known addresses on a new connection. Each round can reveal
// more used addresses, so extend the receive and change chains to their gap
// limits again after applying the histories of the previous round.
func (account *Account) discoverAddresses(ctx context.Context, pass *addressSync, change *addressStatus) error {
	var pending []*addresses.AccountAddress
	if change == nil {
		for _, sub := range account.subaccounts {
			pending = append(pending, sub.receiveAddresses.Addresses()...)
			pending = append(pending, sub.changeAddresses.Addresses()...)
		}
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if change != nil {
			if err := account.onAddressStatus(ctx, pass, *change); err != nil {
				return err
			}
			change = nil
		}
		for _, sub := range account.subaccounts {
			for _, chain := range []*addresses.AddressChain{sub.receiveAddresses, sub.changeAddresses} {
				added, err := chain.EnsureAddresses()
				if err != nil {
					account.reportFatalSyncError(err, "EnsureAddresses failed")
					return err
				}
				pending = append(pending, added...)
			}
		}
		if len(pending) > 0 {
			if err := account.subscribeAddresses(ctx, pass, pending); err != nil {
				return err
			}
			pending = nil
			continue
		}
		select {
		case next := <-pass.changes:
			change = &next
		default:
			return nil
		}
	}
}

func (account *Account) subscribeAddresses(ctx context.Context, pass *addressSync, pending []*addresses.AccountAddress) error {
	group, ctx := errgroup.WithContext(ctx)
	// Bound worker goroutines even when a wallet already has thousands of
	// addresses. The connection enforces the shared limit across accounts.
	group.SetLimit(blockchain.MaxPendingScriptHashSubscriptions)
	for _, address := range pending {
		if ctx.Err() != nil {
			break
		}
		group.Go(func() error {
			status, err := pass.client.ScriptHashSubscribe(ctx, address.PubkeyScriptHashHex(), func(status string) {
				select {
				case pass.changes <- addressStatus{address, status}:
				case <-pass.done:
				}
			})
			if err != nil {
				return errp.WithMessage(err, "ScriptHashSubscribe failed")
			}
			return account.onAddressStatus(ctx, pass, addressStatus{address, status})
		})
	}
	return group.Wait()
}

// onAddressStatus is called when the status (tx history) of an address might have changed. It is
// called when the address is initialized, and when the backend notifies us of changes to it. If
// there was indeed change, the tx history is downloaded and processed.
func (account *Account) onAddressStatus(ctx context.Context, pass *addressSync, change addressStatus) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	addressHistory, err := account.getAddressHistory(change.address)
	if err != nil {
		account.reportFatalSyncError(err, "getAddressHistory failed")
		return err
	}
	if change.status != addressHistory.Status() {
		account.log.Debug("Address status changed, fetching history.")
		hash := change.address.PubkeyScriptHashHex()
		history, err := pass.client.ScriptHashGetHistory(ctx, hash)
		if err != nil {
			return errp.WithMessage(err, "ScriptHashGetHistory failed")
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if !pass.active() {
			return context.Canceled
		}
		if err := account.transactions.UpdateAddressHistory(ctx, pass.client, hash, history); err != nil {
			// A transaction download can return an error before the
			// asynchronous failover callback closes this connection.
			if pass.active() && !electrum.IsConnectionError(err) {
				account.reportFatalSyncError(err, "UpdateAddressHistory failed")
			}
			return err
		}
	}
	account.incAndEmitSyncCounter()
	return nil
}
