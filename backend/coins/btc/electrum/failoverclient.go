// SPDX-License-Identifier: Apache-2.0

package electrum

import (
	"context"
	"sync"

	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/blockchain"
	"github.com/BitBoxSwiss/block-client-go/electrum/types"
	"github.com/BitBoxSwiss/block-client-go/failover"
	"github.com/btcsuite/btcd/btcutil/v2"
	"github.com/btcsuite/btcd/chainhash/v2"
	"github.com/btcsuite/btcd/wire/v2"
)

// failoverClient is an Electrum client that is backed by multiple servers. If a server fails, there
// is an automatic failover to another server. If all servers fail, there is a retry timeout and all
// servers are tried again. Accounts subscribe to their addresses on each new connection.
type failoverClient struct {
	failover *failover.Failover[*client]

	// One failover subscription publishes connections to all open accounts.
	watchOnce sync.Once
	mu        sync.Mutex
	current   blockchain.ConnectionStatus
	watchers  map[chan blockchain.ConnectionStatus]struct{}
}

func newFailoverClient(opts *failover.Options[*client]) *failoverClient {
	return &failoverClient{
		failover: failover.New(opts),
		watchers: make(map[chan blockchain.ConnectionStatus]struct{}),
	}
}

func (f *failoverClient) publish(status blockchain.ConnectionStatus) {
	f.mu.Lock()
	defer f.mu.Unlock()
	// Failover dispatches replay and retry callbacks in goroutines. Ignore
	// delayed callbacks for a closed client or a retry that already succeeded.
	if status.Client != nil {
		select {
		case <-status.Client.Done():
			return
		default:
		}
	} else if f.current.Client != nil {
		select {
		case <-f.current.Client.Done():
		default:
			return
		}
	}
	f.current = status
	for ch := range f.watchers {
		// Slow accounts only need the latest connection.
		select {
		case <-ch:
		default:
		}
		ch <- status
	}
}

func (f *failoverClient) WatchConnections() (<-chan blockchain.ConnectionStatus, func()) {
	ch := make(chan blockchain.ConnectionStatus, 1)
	f.mu.Lock()
	f.watchers[ch] = struct{}{}
	if f.current.Client != nil || f.current.Err != nil {
		ch <- f.current
	}
	f.mu.Unlock()
	f.watchOnce.Do(func() {
		go failover.Subscribe(f.failover, func(c *client, result func(*client, error)) {
			result(c, nil)
		}, func(c *client, err error) {
			if err != nil {
				f.publish(blockchain.ConnectionStatus{Err: err})
				return
			}
			f.publish(blockchain.ConnectionStatus{Client: c})
		})
	})
	return ch, func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		delete(f.watchers, ch)
	}
}

func (f *failoverClient) EstimateFee(number int) (btcutil.Amount, error) {
	return failover.Call(f.failover, func(c *client) (btcutil.Amount, error) {
		return c.EstimateFee(number)
	})
}

func (f *failoverClient) GetMerkle(txHash chainhash.Hash, height int) (*blockchain.GetMerkleResult, error) {
	return failover.Call(f.failover, func(c *client) (*blockchain.GetMerkleResult, error) {
		return c.GetMerkle(txHash, height)
	})
}

func (f *failoverClient) Headers(ctx context.Context, startHeight int, count int) (*blockchain.HeadersResult, error) {
	return failover.Call(f.failover, func(c *client) (*blockchain.HeadersResult, error) {
		return c.Headers(ctx, startHeight, count)
	})
}

func (f *failoverClient) HeadersSubscribe(result func(header *types.Header)) {
	failover.Subscribe(
		f.failover,
		func(c *client, result func(*types.Header, error)) {
			c.HeadersSubscribe(func(header *types.Header, err error) {
				result(header, err)
			})
		},
		func(header *types.Header, err error) {
			if err != nil {
				// Can only happen if the failover client is closed.
				return
			}
			result(header)
		})
}

func (f *failoverClient) RelayFee() (btcutil.Amount, error) {
	return failover.Call(f.failover, func(c *client) (btcutil.Amount, error) {
		return c.RelayFee()
	})
}

func (f *failoverClient) TransactionBroadcast(transaction *wire.MsgTx) error {
	_, err := failover.Call(f.failover, func(c *client) (struct{}, error) {
		return struct{}{}, c.TransactionBroadcast(transaction)
	})
	return err
}

func (f *failoverClient) TransactionGet(ctx context.Context, txHash chainhash.Hash) (*wire.MsgTx, error) {
	return failover.Call(f.failover, func(c *client) (*wire.MsgTx, error) {
		return c.TransactionGet(ctx, txHash)
	})
}

func (f *failoverClient) ManualReconnect() {
	f.failover.ManualReconnect()
}

func (f *failoverClient) Close() {
	f.failover.Close()
}
