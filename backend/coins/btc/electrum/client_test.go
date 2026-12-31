// SPDX-License-Identifier: Apache-2.0

package electrum

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"testing"
	"testing/synctest"
	"time"

	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/blockchain"
	"github.com/BitBoxSwiss/block-client-go/electrum"
	"github.com/BitBoxSwiss/block-client-go/electrum/types"
	"github.com/BitBoxSwiss/block-client-go/failover"
	rpc "github.com/BitBoxSwiss/block-client-go/jsonrpc/types"
	"github.com/btcsuite/btcd/chainhash/v2"
	"github.com/stretchr/testify/require"
)

const subscribeMethod = "blockchain.scripthash.subscribe"

func testScriptHash(i int) blockchain.ScriptHashHex {
	return blockchain.ScriptHashHex(fmt.Sprintf("%064x", i))
}

type electrumPeer struct {
	t        testing.TB
	conn     net.Conn
	requests *json.Decoder
}

func (p *electrumPeer) read(method string) rpc.Request {
	p.t.Helper()
	var req rpc.Request
	require.NoError(p.t, p.requests.Decode(&req))
	require.Equal(p.t, method, req.Method)
	return req
}

func (p *electrumPeer) sendf(format string, args ...any) {
	p.t.Helper()
	_, err := fmt.Fprintf(p.conn, format+"\n", args...)
	require.NoError(p.t, err)
}

func (p *electrumPeer) reply(id int) {
	p.t.Helper()
	p.sendf(`{"jsonrpc":"2.0","id":%d,"result":null}`, id)
}

func connectTestClient(tb testing.TB, conn, peer net.Conn) (*client, *electrumPeer) {
	tb.Helper()
	p := &electrumPeer{t: tb, conn: peer, requests: json.NewDecoder(peer)}
	var c *electrum.Client
	var err error
	ready := make(chan struct{})
	go func() {
		c, err = electrum.Connect(&electrum.Options{
			SoftwareVersion: "test",
			MethodTimeout:   50 * time.Second,
			PingInterval:    -1,
			Dial:            func() (net.Conn, error) { return conn, nil },
		})
		close(ready)
	}()
	req := p.read("server.version")
	p.sendf(`{"jsonrpc":"2.0","id":%d,"result":["test","1.4"]}`, req.ID)
	<-ready
	require.NoError(tb, err)
	return newClient(c), p
}

func connectTCPTestClient(tb testing.TB) (*client, *electrumPeer) {
	tb.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(tb, err)
	defer listener.Close()
	conn, err := net.Dial("tcp", listener.Addr().String())
	require.NoError(tb, err)
	peer, err := listener.Accept()
	require.NoError(tb, err)
	require.NoError(tb, peer.SetDeadline(time.Now().Add(10*time.Second)))
	return connectTestClient(tb, conn, peer)
}

func subscribe(c *client, hash blockchain.ScriptHashHex, results chan<- error) {
	_, err := c.ScriptHashSubscribe(context.Background(), hash, func(string) {})
	results <- err
}

// The last request waits 45 seconds for a slot, then blocks on a write for 6 seconds.
// It must still succeed because only the write counts toward its 50-second timeout.
func TestScriptHashSubscribeBlockedWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		conn, peer := net.Pipe()
		defer peer.Close()
		c, server := connectTestClient(t, conn, peer)
		defer c.Close()

		const count = blockchain.MaxPendingScriptHashSubscriptions + 1
		results := make(chan error, count)
		ids := make([]int, blockchain.MaxPendingScriptHashSubscriptions)
		for i := range ids {
			go subscribe(c, testScriptHash(i), results)
			ids[i] = server.read(subscribeMethod).ID
		}
		go subscribe(c, testScriptHash(len(ids)), results)
		synctest.Wait()
		time.Sleep(45 * time.Second)
		for _, id := range ids {
			server.reply(id)
		}
		synctest.Wait()
		// The final write blocks on the pipe until the server reads it.
		time.Sleep(6 * time.Second)
		server.reply(server.read(subscribeMethod).ID)
		synctest.Wait()
		require.Len(t, results, count)
		for range count {
			require.NoError(t, <-results)
		}
	})
}

// TCP accepts writes before the server replies. Each initial response or error should
// admit one waiting subscription, while notifications and other RPCs use no slots.
func TestScriptHashSubscribeBufferedTCP(t *testing.T) {
	c, server := connectTCPTestClient(t)
	defer server.conn.Close()
	defer c.Close()

	const count = blockchain.MaxPendingScriptHashSubscriptions + 2
	results := make(chan error, count)
	notifications := make(chan string, 2)
	nextResult := func() error {
		select {
		case err := <-results:
			return err
		case <-time.After(5 * time.Second):
			return fmt.Errorf("timed out waiting for a subscription callback")
		}
	}
	for i := range count {
		go func() {
			_, err := c.ScriptHashSubscribe(t.Context(), testScriptHash(i), func(status string) {
				notifications <- status
			})
			results <- err
		}()
	}
	requests := make([]rpc.Request, blockchain.MaxPendingScriptHashSubscriptions)
	for i := range requests {
		requests[i] = server.read(subscribeMethod)
	}
	c.HeadersSubscribe(func(*types.Header, error) {})
	server.reply(server.read("blockchain.headers.subscribe").ID)

	notify := func() {
		server.sendf(`{"jsonrpc":"2.0","method":%q,"params":[%q,"changed"]}`,
			subscribeMethod, requests[0].Params[0])
		select {
		case status := <-notifications:
			require.Equal(t, "changed", status)
		case <-time.After(5 * time.Second):
			t.Fatal("missing notification")
		}
		require.Empty(t, results)
		require.Len(t, c.scriptHashSlots, blockchain.MaxPendingScriptHashSubscriptions)
	}
	notify()
	server.reply(requests[0].ID)
	requests = append(requests, server.read(subscribeMethod))
	require.NoError(t, nextResult())
	server.sendf(`{"jsonrpc":"2.0","id":%d,"error":{"message":"rejected"}}`, requests[1].ID)
	requests = append(requests, server.read(subscribeMethod))
	require.EqualError(t, nextResult(), "rejected")

	notify()
	for _, req := range requests[2:] {
		server.reply(req.ID)
	}
	for range requests[2:] {
		require.NoError(t, nextResult())
	}
	require.Empty(t, c.scriptHashSlots)
}

// Disconnecting cancels both sent and queued requests. The queued one
// must not attempt a write when a canceled request frees its slot.
func TestScriptHashSubscribeClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		conn, peer := net.Pipe()
		defer peer.Close()
		c, server := connectTestClient(t, conn, peer)
		results := make(chan error, blockchain.MaxPendingScriptHashSubscriptions)
		for i := range blockchain.MaxPendingScriptHashSubscriptions {
			go subscribe(c, testScriptHash(i), results)
			server.read(subscribeMethod)
		}
		queued := make(chan error, 1)
		go subscribe(c, "queued", queued)
		synctest.Wait()
		require.Empty(t, queued)
		c.Close()
		synctest.Wait()
		require.Len(t, queued, 1)
		require.ErrorIs(t, <-queued, net.ErrClosed)
		require.Len(t, results, blockchain.MaxPendingScriptHashSubscriptions)
		for range blockchain.MaxPendingScriptHashSubscriptions {
			require.Error(t, <-results)
		}
		require.Empty(t, c.scriptHashSlots)
	})
}

// Accounts joining before and after the first connection see the same client.
// After failover, delayed events cannot replace a live connection with a stale one.
func TestWatchConnections(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, peerA := net.Pipe()
		defer peerA.Close()
		first, _ := connectTestClient(t, a, peerA)
		b, peerB := net.Pipe()
		defer peerB.Close()
		second, _ := connectTestClient(t, b, peerB)
		f := newFailoverClient(&failover.Options[*client]{
			StartIndex: func() int { return 0 },
			Servers: []*failover.Server[*client]{
				{Connect: func() (*client, error) { return first, nil }},
				{Connect: func() (*client, error) { return second, nil }},
			},
		})
		defer f.Close()
		updates, stop := f.WatchConnections()
		defer stop()
		require.Same(t, first, (<-updates).Client)
		other, unsubscribe := f.WatchConnections()
		require.Same(t, first, (<-other).Client)
		unsubscribe()
		peerA.Close()
		synctest.Wait()
		require.Len(t, updates, 1)
		require.Same(t, second, (<-updates).Client)
		f.publish(blockchain.ConnectionStatus{Client: first})
		f.publish(blockchain.ConnectionStatus{Err: net.ErrClosed})
		require.Empty(t, updates)
		require.Empty(t, other)
	})
}

// A full connection-wide proof queue still allows subscriptions. Each success
// or error admits one more proof, and disconnecting cancels queued requests.
func TestGetMerkleLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		conn, peer := net.Pipe()
		defer peer.Close()
		c, server := connectTestClient(t, conn, peer)
		const method = "blockchain.transaction.get_merkle"
		fetch := func(i int, results chan<- error) {
			_, err := c.GetMerkle(chainhash.Hash{byte(i)}, 1)
			results <- err
		}
		results := make(chan error, maxPendingMerkleRequests)
		ids := make([]int, maxPendingMerkleRequests)
		for i := range ids {
			go fetch(i, results)
			ids[i] = server.read(method).ID
		}
		go fetch(len(ids), results)
		go fetch(len(ids)+1, results)
		synctest.Wait()

		// Any excess proof request would be waiting to write to the pipe
		// ahead of this subscription.
		subscribed := make(chan error, 1)
		go subscribe(c, testScriptHash(0), subscribed)
		server.reply(server.read(subscribeMethod).ID)
		require.NoError(t, <-subscribed)

		server.sendf(`{"jsonrpc":"2.0","id":%d,"result":{"block_height":1,"merkle":[],"pos":0}}`, ids[0])
		require.NoError(t, <-results)
		server.read(method)
		server.sendf(`{"jsonrpc":"2.0","id":%d,"error":{"message":"rejected"}}`, ids[1])
		require.EqualError(t, <-results, "rejected")
		server.read(method)

		queued := make(chan error, 1)
		go fetch(len(ids)+2, queued)
		synctest.Wait()
		require.Empty(t, queued)
		c.Close()
		synctest.Wait()
		require.ErrorIs(t, <-queued, net.ErrClosed)
		require.Len(t, results, maxPendingMerkleRequests)
		for range maxPendingMerkleRequests {
			require.Error(t, <-results)
		}
		require.Empty(t, c.merkleSlots)
	})
}

// Each iteration replays 1000 subscriptions concurrently on a new TCP connection.
// The throttled peer reads up to 1000 requests per second.
func BenchmarkScriptHashSubscribe(b *testing.B) {
	const count = 1000
	hashes := make([]blockchain.ScriptHashHex, count)
	for i := range hashes {
		hashes[i] = testScriptHash(i)
	}
	for _, peer := range []struct {
		name     string
		interval time.Duration
	}{
		{"loopback", 0},
		{"throttled", time.Millisecond},
	} {
		for _, limit := range []int{1, 8, 16, 32, 64, count} {
			b.Run(fmt.Sprintf("%s/limit=%d", peer.name, limit), func(b *testing.B) {
				for b.Loop() {
					c, server := connectTCPTestClient(b)
					c.scriptHashSlots = make(chan struct{}, limit)
					results := make(chan error, count)
					start := time.Now()
					for _, hash := range hashes {
						go subscribe(c, hash, results)
					}
					for i := range count {
						if peer.interval > 0 {
							time.Sleep(time.Until(start.Add(time.Duration(i) * peer.interval)))
						}
						server.reply(server.read(subscribeMethod).ID)
					}
					for range count {
						require.NoError(b, <-results)
					}
					c.Close()
					server.conn.Close()
				}
			})
		}
	}
}
