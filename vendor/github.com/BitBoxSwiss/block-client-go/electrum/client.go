// Copyright 2022 Shift Crypto AG
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//      http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package electrum

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/BitBoxSwiss/block-client-go/electrum/types"
	"github.com/BitBoxSwiss/block-client-go/jsonrpc"
	jsonrpctypes "github.com/BitBoxSwiss/block-client-go/jsonrpc/types"
)

// supportedProtocolVersion reports to the servers the minimal supported electrum
// protocol version during the initial connection phase.
const supportedProtocolVersion = "1.4"

const defaultPingInterval = time.Minute

// ServerVersion is returned by the `server.version` RPC call.
type ServerVersion struct {
	software string
	protocol string
}

func (v ServerVersion) String() string {
	return fmt.Sprintf("%s;%s", v.software, v.protocol)
}

// Options to initialize the Electrum client.
type Options struct {
	// SoftwareVersion reports to an electrum protocol compatible server
	// its name and a version so that server owners can identify what kind of
	// clients are connected.
	SoftwareVersion string
	// MethodTimeout applies to each RPC attempt. If 0, no timeout is applied.
	MethodTimeout time.Duration
	// RetryDelay is the initial delay after a server busy response or method timeout.
	// Reads and subscriptions retry twice with exponential backoff and jitter.
	// The default is 2s. A negative delay disables retries.
	RetryDelay time.Duration
	// PingInterval is the time between periodic ping requests to the Electrum server. 1m is the
	// default if not specified. If negative, pinging is disabled. This should be longer than
	// `MethodTimeout`.
	PingInterval time.Duration
	// Dial connects to the server and returns a connection object.
	Dial func() (net.Conn, error)
}

type scriptHashSubscription struct {
	callbacks []func(string)
	// A null Electrum status is the empty string. Nil means the status is unknown.
	status  *string
	pending *scriptHashRequest
}

// Callers share the initial RPC but can cancel their waits independently.
type scriptHashRequest struct {
	cancel  context.CancelFunc
	waiters map[*scriptHashWaiter]struct{}
}

type scriptHashWaiter struct {
	onReply        func(string, error)
	onNotification func(string)
	retry          func()
	stopCancel     func() bool
}

// Client is a high level API access to an Electrum protocol compatible server.  See
// https://electrum-protocol.readthedocs.io/en/latest/protocol-methods.html selecting the
// `supportedProtocolVersion` currently in use.
type Client struct {
	opts            *Options
	rpc             *jsonrpc.Client
	serverVersion   ServerVersion
	subscriptions   map[string][]func(params json.RawMessage)
	subscriptionsMu sync.RWMutex

	scriptHashSubscriptions   map[string]*scriptHashSubscription
	scriptHashSubscriptionsMu sync.Mutex

	onError   func(error)
	onErrorMu sync.RWMutex

	retryMu    sync.Mutex
	retryAfter time.Time
}

// ServerVersion returns the version as reported by the server.
func (c *Client) ServerVersion() ServerVersion {
	return c.serverVersion
}

// Connect connets to an Electrum server and negotiates the protocol in a blocking fashion
// immediately. If the connection could not be established or the server didn't respond with a valid
// server version response, an error is returned.
func Connect(opts *Options) (*Client, error) {
	rpc, err := jsonrpc.Connect(&jsonrpc.Options{
		Dial: opts.Dial,
	})
	if err != nil {
		return nil, err
	}
	c := &Client{
		opts:                    opts,
		rpc:                     rpc,
		subscriptions:           map[string][]func(params json.RawMessage){},
		scriptHashSubscriptions: map[string]*scriptHashSubscription{},
	}

	serverVersion, err := c.negotiateProtocol()
	if err != nil {
		rpc.Close()
		return nil, err
	}
	// A valid reply can arrive before the handshake write fails.
	if err := rpc.Err(); err != nil {
		return nil, err
	}
	c.serverVersion = serverVersion
	rpc.OnNotificationSync(c.onNotification)

	c.registerNotification("blockchain.scripthash.subscribe", func(params json.RawMessage) {
		do := func() error {
			response := []string{}
			if err := json.Unmarshal(params, &response); err != nil {
				return err
			}
			if len(response) != 2 {
				return errors.New("unexpected response (expected 2")
			}
			scriptHash := response[0]
			status := response[1]
			c.scriptHashSubscriptionsMu.Lock()
			defer c.scriptHashSubscriptionsMu.Unlock()
			sub := c.scriptHashSubscriptions[scriptHash]
			if sub == nil {
				return nil
			}
			sub.status = &status
			for _, callback := range sub.callbacks {
				go callback(status)
			}
			if sub.pending != nil {
				for waiter := range sub.pending.waiters {
					if waiter.onNotification != nil {
						// This caller now has the latest notification to go with the reply.
						waiter.retry = nil
						go waiter.onNotification(status)
					}
				}
			}
			return nil
		}
		if err := do(); err != nil {
			c.fireOnError(err)
		}
	})

	go c.pingLoop()

	return c, nil
}

func (c *Client) pingLoop() {
	pingInterval := defaultPingInterval
	if c.opts.PingInterval != 0 {
		pingInterval = c.opts.PingInterval
	}
	if pingInterval < 0 {
		return
	}
	for {
		select {
		case <-c.rpc.Done():
			return
		case <-time.After(pingInterval):
			go func() {
				if err := c.ping(); err != nil {
					c.fireOnError(err)
				}
			}()
		}
	}
}

func (c *Client) fireOnError(err error) {
	c.onErrorMu.RLock()
	onError := c.onError
	defer c.onErrorMu.RUnlock()
	if onError != nil {
		go onError(err)
	}
}

// SetOnError registers a callback for connection failures, invalid notifications
// and exhausted retries. See `jsonrpc.SetOnError`.
func (c *Client) SetOnError(f func(error)) {
	c.onErrorMu.Lock()
	defer c.onErrorMu.Unlock()
	c.onError = f
	c.rpc.SetOnError(f)
}

func (c *Client) onNotification(method string, params json.RawMessage) {
	// Update cached statuses in wire order. Only user callbacks run asynchronously.
	c.subscriptionsMu.RLock()
	defer c.subscriptionsMu.RUnlock()
	for _, cb := range c.subscriptions[method] {
		cb(params)
	}
}

func (c *Client) registerNotification(method string, callback func(params json.RawMessage)) {
	c.subscriptionsMu.Lock()
	c.subscriptions[method] = append(c.subscriptions[method], callback)
	c.subscriptionsMu.Unlock()
}

func (c *Client) timeoutCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	timeout := c.opts.MethodTimeout
	if timeout == 0 {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, timeout)
}

func serverBusy(err error) bool {
	rpcErr, ok := errors.AsType[*jsonrpctypes.RPCError](err)
	return ok && rpcErr.Code == -102 // aiorpcX SERVER_BUSY
}

// Pause new reads on this connection, including requests from other accounts.
func (c *Client) backoff(attempt int) {
	delay := c.opts.RetryDelay
	if delay == 0 {
		delay = 2 * time.Second
	}
	until := time.Now().Add(delay << attempt)
	c.retryMu.Lock()
	if until.After(c.retryAfter) {
		c.retryAfter = until
	}
	c.retryMu.Unlock()
}

func (c *Client) waitForServer(ctx context.Context) error {
	// Take one snapshot per attempt so other callers cannot postpone it forever.
	c.retryMu.Lock()
	delay := time.Until(c.retryAfter)
	c.retryMu.Unlock()
	if delay > 0 {
		select {
		case <-time.After(delay + rand.N(delay)/4):
		case <-ctx.Done():
			return ctx.Err()
		case <-c.rpc.Done():
			return net.ErrClosed
		}
	}
	return ctx.Err()
}

// read retries only the RPC, so a subscription registers its notification
// callback once. The caller's context bounds all attempts and waits.
func (c *Client) read(ctx context.Context, result any, method string, params ...any) error {
	for attempt := 0; ; attempt++ {
		if err := c.waitForServer(ctx); err != nil {
			return err
		}
		attemptCtx, cancel := c.timeoutCtx(ctx)
		err := c.rpc.MethodBlocking(attemptCtx, result, method, params...)
		cancel()
		if err == nil || c.opts.RetryDelay < 0 || ctx.Err() != nil {
			return err
		}
		if !serverBusy(err) && !errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		if attempt == 2 {
			c.fireOnError(err)
			return err
		}
		c.backoff(attempt)
	}
}

// negotiateProtocol performs client/server protocol negotiation using the server.version RPC call.
// ElectrumX will reply with a success only once. Subsequent calls return a "server.version already
// sent" error. Electrs doesn't enforce the "only once" condition.
func (c *Client) negotiateProtocol() (ServerVersion, error) {
	var resp [2]string // [software version, protocol version]
	if c.opts.SoftwareVersion == "" {
		return ServerVersion{}, errors.New("SoftwareVersion not specified")
	}
	ctx, cancel := c.timeoutCtx(context.Background())
	defer cancel()
	err := c.rpc.MethodBlocking(
		ctx,
		&resp,
		"server.version", c.opts.SoftwareVersion, supportedProtocolVersion)
	if err != nil {
		return ServerVersion{}, err
	}
	return ServerVersion{software: resp[0], protocol: resp[1]}, nil
}

// ScriptHashGetHistory does the blockchain.scripthash.get_history RPC call.
func (c *Client) ScriptHashGetHistory(ctx context.Context, scriptHashHex string) (types.TxHistory, error) {
	txs := types.TxHistory{}
	err := c.read(ctx, &txs, "blockchain.scripthash.get_history", scriptHashHex)
	if err != nil {
		return nil, err
	}
	return txs, nil
}

// TransactionGet downloads a transaction using the blockchain.transaction.get RPC method.
// The response is the raw transaction.
func (c *Client) TransactionGet(ctx context.Context, txHash string) ([]byte, error) {
	var rawTxHex string
	err := c.read(ctx, &rawTxHex, "blockchain.transaction.get", txHash)
	if err != nil {
		return nil, err
	}
	rawTx, err := hex.DecodeString(rawTxHex)
	if err != nil {
		return nil, fmt.Errorf("failed to decode transaction hex: %w", err)
	}
	return rawTx, nil
}

func (c *Client) ping() error {
	var response interface{}
	ctx, cancel := c.timeoutCtx(context.Background())
	defer cancel()
	err := c.rpc.MethodBlocking(ctx, &response, "server.ping")
	if serverBusy(err) {
		// A busy reply still confirms the connection is alive.
		c.backoff(0)
		return nil
	}
	if err != nil {
		return err
	}
	if response != nil {
		return errors.New("unexpected response")
	}
	return nil
}

func (c *Client) ScriptHashSubscribe(
	ctx context.Context,
	scriptHashHex string,
	result func(status string, err error)) {
	c.ScriptHashSubscribeWithReply(ctx, scriptHashHex, result, func(status string) {
		result(status, nil)
	})
}

// ScriptHashSubscribeWithReply calls onReply once with the initial status or an error.
// Notifications are delivered to onNotification and can run before or concurrently
// with onReply, even when the server sends the reply first.
//
// Callers on the same connection share the initial RPC for a script hash.
// Later callers get the latest known status or a fresh reply if an early
// notification made that status ambiguous. The context bounds the wait for
// the initial reply. Successful registrations last until disconnect.
func (c *Client) ScriptHashSubscribeWithReply(
	ctx context.Context,
	scriptHashHex string,
	onReply func(status string, err error),
	onNotification func(status string)) {
	c.scriptHashSubscriptionsMu.Lock()
	defer c.scriptHashSubscriptionsMu.Unlock()
	if err := ctx.Err(); err != nil {
		go onReply("", err)
		return
	}
	select {
	case <-c.rpc.Done():
		go onReply("", net.ErrClosed)
		return
	default:
	}

	sub := c.scriptHashSubscriptions[scriptHashHex]
	if sub == nil {
		sub = &scriptHashSubscription{}
		c.scriptHashSubscriptions[scriptHashHex] = sub
	}
	if sub.pending == nil && sub.status != nil {
		if onNotification != nil {
			sub.callbacks = append(sub.callbacks, onNotification)
		}
		go onReply(*sub.status, nil)
		return
	}
	if sub.pending == nil {
		requestCtx, cancel := context.WithCancel(context.Background())
		sub.pending = &scriptHashRequest{cancel: cancel, waiters: make(map[*scriptHashWaiter]struct{})}
		go c.subscribeScriptHash(requestCtx, scriptHashHex, sub, sub.pending)
	}

	request := sub.pending
	waiter := &scriptHashWaiter{onReply: onReply, onNotification: onNotification}
	if sub.status != nil {
		// This caller missed the latest notification. If it still hasn't
		// received one when a conflicting reply arrives, get a fresh status.
		waiter.retry = func() {
			c.ScriptHashSubscribeWithReply(ctx, scriptHashHex, onReply, onNotification)
		}
	}
	request.waiters[waiter] = struct{}{}
	waiter.stopCancel = context.AfterFunc(ctx, func() {
		c.scriptHashSubscriptionsMu.Lock()
		defer c.scriptHashSubscriptionsMu.Unlock()
		if sub.pending != request {
			// A successful registration survives its request context.
			return
		}
		delete(request.waiters, waiter)
		if len(request.waiters) == 0 {
			request.cancel()
			c.discardScriptHashRequest(scriptHashHex, sub)
		}
		go onReply("", ctx.Err())
	})
}

// Keep callbacks from previous subscriptions if a refresh fails.
func (c *Client) discardScriptHashRequest(hash string, sub *scriptHashSubscription) {
	sub.pending = nil
	sub.status = nil
	if len(sub.callbacks) == 0 {
		delete(c.scriptHashSubscriptions, hash)
	}
}

func (c *Client) subscribeScriptHash(
	ctx context.Context, hash string, sub *scriptHashSubscription, request *scriptHashRequest,
) {
	defer request.cancel()
	var status string
	err := c.read(ctx, &status, "blockchain.scripthash.subscribe", hash)
	c.scriptHashSubscriptionsMu.Lock()
	defer c.scriptHashSubscriptionsMu.Unlock()
	if sub.pending != request {
		// All callers canceled. A new request may already own this hash.
		return
	}
	if err != nil {
		c.discardScriptHashRequest(hash, sub)
	} else {
		sub.pending = nil
		// A notification can come from an earlier, timed-out subscribe or
		// reflect a change since this reply. We cannot tell which is newer.
		if sub.status != nil && *sub.status != status {
			sub.status = nil
		} else {
			sub.status = &status
		}
	}
	for waiter := range request.waiters {
		waiter.stopCancel()
		if err == nil && sub.status == nil && waiter.retry != nil {
			go waiter.retry()
			continue
		}
		if err == nil && waiter.onNotification != nil {
			sub.callbacks = append(sub.callbacks, waiter.onNotification)
		}
		go waiter.onReply(status, err)
	}
}

// HeadersSubscribe does the blockchain.headers.subscribe RPC call. The callback is called once with
// the latest header and subsequently on each new header.
//
// This function is non-blocking, the result is delivered asynchronously to the callback.
// The callback is called with an error if:
// - writing to the socket fails
// - there was a timeout in invoking the RPC call
// - the server responds with invalid data to the RPC call
// - the server sends invalid data in the `blockchain.headers.subscribe` notification.
func (c *Client) HeadersSubscribe(ctx context.Context, result func(header *types.Header, err error)) {
	c.registerNotification("blockchain.headers.subscribe", func(params json.RawMessage) {
		var h [1]types.Header
		if err := json.Unmarshal(params, &h); err != nil {
			go result(nil, err)
			return
		}
		go result(&h[0], nil)
	})
	go func() {
		var h types.Header
		if err := c.read(ctx, &h, "blockchain.headers.subscribe"); err != nil {
			result(nil, err)
			return
		}
		result(&h, nil)
	}()
}

// EstimateFee estimates the fee rate needed to be confirmed within the given number of
// blocks using the blockchain.estimatefee RPC method.
// The value returned is the fee rate in BTC/kB.
// If the fee rate could not be estimated, an error is returned.
func (c *Client) EstimateFee(ctx context.Context, number int) (float64, error) {
	var fee float64
	err := c.read(ctx, &fee, "blockchain.estimatefee", number)
	if err != nil {
		return 0, err
	}
	if fee == -1 {
		return 0, fmt.Errorf("node could not estimate fee for target %d", number)
	}
	return fee, nil
}

// RelayFee does the blockchain.relayfee RPC call.
// The value returned is the fee rate in BTC/kB.
func (c *Client) RelayFee(ctx context.Context) (float64, error) {
	var fee float64
	err := c.read(ctx, &fee, "blockchain.relayfee")
	if err != nil {
		return 0, err
	}
	return fee, nil
}

// TransactionBroadcast does the blockchain.transaction.broadcast RPC call.
func (c *Client) TransactionBroadcast(ctx context.Context, rawTxHex string) (string, error) {
	var txID string
	ctx, cancel := c.timeoutCtx(ctx)
	defer cancel()
	err := c.rpc.MethodBlocking(ctx, &txID, "blockchain.transaction.broadcast", rawTxHex)
	if serverBusy(err) {
		c.backoff(0)
	}
	if err != nil {
		return "", err
	}
	return txID, nil
}

// HeadersResult is returned by `Headers()`.
type HeadersResult struct {
	// Headers is a slice of 80-byte headers.
	Headers [][]byte
	// Max is the maximum number of headers the server will return in a single request.
	Max int
}

// Headers does the blockchain.block.headers RPC call. It returns a slice of 80-byte headers, and
// the maximum number of headers the server will return in a single request.
func (c *Client) Headers(ctx context.Context, startHeight int, count int) (*HeadersResult, error) {
	var response struct {
		Hex   string `json:"hex"`
		Count int    `json:"count"`
		Max   int    `json:"max"`
	}
	err := c.read(ctx, &response, "blockchain.block.headers", startHeight, count)
	if err != nil {
		return nil, err
	}
	headers := [][]byte{}
	reader := hex.NewDecoder(strings.NewReader(response.Hex))
	for {
		header := make([]byte, 80)
		_, err := io.ReadFull(reader, header)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		headers = append(headers, header)
	}
	if len(headers) != response.Count {
		return nil, fmt.Errorf(
			"unexpected electrumx reply: should have gotten %d headers, but got %d",
			response.Count,
			len(headers))
	}
	return &HeadersResult{Headers: headers, Max: response.Max}, nil
}

// GetMerkleResult is returned by `GetMerkle()`.
type GetMerkleResult struct {
	Merkle      []string `json:"merkle"`
	Pos         int      `json:"pos"`
	BlockHeight int      `json:"block_height"`
}

// GetMerkle does the blockchain.transaction.get_merkle RPC call.
func (c *Client) GetMerkle(ctx context.Context, txHashHex string, height int) (*GetMerkleResult, error) {
	var response GetMerkleResult
	err := c.read(ctx, &response, "blockchain.transaction.get_merkle", txHashHex, height)
	if err != nil {
		return nil, err
	}
	if response.BlockHeight != height {
		return nil, fmt.Errorf("height should be %d, but got %d", height, response.BlockHeight)
	}
	return &response, nil
}

// Close closes the connection and shuts down all pending requests. All pending requests will be
// resolved with an error.
func (c *Client) Close() {
	c.rpc.Close()
}
