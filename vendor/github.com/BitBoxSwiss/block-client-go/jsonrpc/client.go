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

package jsonrpc

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/BitBoxSwiss/block-client-go/jsonrpc/types"
)

const writeTimeout = 10 * time.Second

// SocketError is an error writing to or reading from a socket.
type SocketError error

// Options to configure the JSON RPC client.
type Options struct {
	// Dial connects to the server and returns a connection object.
	Dial func() (net.Conn, error)
}

type pendingRequest struct {
	cancel     context.CancelFunc
	onResponse func([]byte, error)
}

// Client is a generic JSON RPC 2.0 client, which is able to invoke remote methods and
// subscribe to remote notifications.
type Client struct {
	opts              *Options
	conn              net.Conn
	writeMu           sync.Mutex
	msgID             int
	msgIDMu           sync.Mutex
	pendingRequests   map[int]pendingRequest
	pendingRequestsMu sync.RWMutex
	onNotification    func(method string, params json.RawMessage)
	onNotificationMu  sync.RWMutex

	// Handler registration can race with the first socket failure.
	stateMu           sync.RWMutex
	done              chan struct{}
	socketErr         error
	socketErrReported bool
	onError           func(error)
}

// Connect creates a new JSON RPC client. It returns an error if the connection fails.
func Connect(opts *Options) (*Client, error) {
	conn, err := opts.Dial()
	if err != nil {
		return nil, err
	}
	client := &Client{
		opts:            opts,
		pendingRequests: map[int]pendingRequest{},
		conn:            conn,
		done:            make(chan struct{}),
	}
	go client.readLoop()
	return client, nil
}

// SetOnError registers an asynchronous callback for socket failures and invalid
// JSON RPC messages. A terminal socket error is delivered once, even if it
// occurred before the handler was installed.
func (c *Client) SetOnError(f func(error)) {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	c.onError = f
	c.reportSocketErrorLocked()
}

func (c *Client) reportSocketErrorLocked() {
	if c.socketErr != nil && c.onError != nil && !c.socketErrReported {
		c.socketErrReported = true
		go c.onError(c.socketErr)
	}
}

func (c *Client) fireOnError(err error) {
	c.stateMu.RLock()
	defer c.stateMu.RUnlock()
	if c.onError != nil {
		go c.onError(err)
	}
}

func (c *Client) readLoop() {
	reader := bufio.NewReader(c.conn)
	for !c.isClosed() {
		line, err := reader.ReadBytes(byte('\n'))
		if err != nil {
			c.closeWithError(SocketError(fmt.Errorf("failed to read from socket: %w", err)))
			return
		}
		// Dispatch in wire order so a sequence of notifications can update
		// connection state before the next message arrives.
		c.handleResponse(line)
	}
}

// A response, a write error and cancellation can race to resolve a request.
// Only the first to remove it may report the result. Unknown IDs are ignored.
func (c *Client) takePendingRequest(id int) (pendingRequest, bool) {
	c.pendingRequestsMu.Lock()
	defer c.pendingRequestsMu.Unlock()
	request, ok := c.pendingRequests[id]
	if ok {
		delete(c.pendingRequests, id)
	}
	return request, ok
}

func (c *Client) handleResponse(responseBytes []byte) {
	handle := func() error {
		var resp types.Response
		if err := json.Unmarshal(responseBytes, &resp); err != nil {
			return err
		}
		if resp.JSONRPC != types.JSONRPC {
			return fmt.Errorf("unexpected JSON-RPC version: expected %s, got %s", types.JSONRPC, resp.JSONRPC)
		}
		// Handle method response.
		if resp.ID != nil {
			if pendingRequest, ok := c.takePendingRequest(*resp.ID); ok {
				// A callback may block or issue another RPC on this connection.
				if err := resp.ParseError(); err != nil {
					go pendingRequest.onResponse(nil, err)
				} else if len(resp.Result) == 0 {
					go pendingRequest.onResponse(nil, fmt.Errorf("unexpected empty result"))
				} else {
					go pendingRequest.onResponse(resp.Result, nil)
				}
			}
		}
		// Handle notification.
		c.onNotificationMu.RLock()
		onNotification := c.onNotification
		c.onNotificationMu.RUnlock()
		if resp.Method != nil && onNotification != nil {
			onNotification(*resp.Method, resp.Params)
		}
		return nil
	}
	if err := handle(); err != nil {
		c.fireOnError(err)
	}
}

func (c *Client) nextMsgID() int {
	c.msgIDMu.Lock()
	defer c.msgIDMu.Unlock()
	c.msgID++
	return c.msgID
}

// Method invokes a JSON RPC method. If it returns an error, onResponse is never called.
// Otherwise onResponse is called once with the response or an error, including on
// cancellation or timeout. The callback may run before Method returns.
func (c *Client) Method(
	ctx context.Context,
	onResponse func([]byte, error),
	method string,
	params ...interface{}) error {
	if params == nil {
		params = []interface{}{}
	}
	msgID := c.nextMsgID()
	request := types.Request{
		ID:     msgID,
		Method: method,
		Params: params,
	}
	msg, err := json.Marshal(&request)
	if err != nil {
		return err
	}
	msg = append(msg, byte('\n'))

	// All callers of a shared request may have canceled while it was queued.
	// Skip the write so a replacement request does not go out twice.
	c.writeMu.Lock()
	if err := ctx.Err(); err != nil {
		c.writeMu.Unlock()
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	c.pendingRequestsMu.Lock()
	c.pendingRequests[msgID] = pendingRequest{
		cancel: cancel,
		onResponse: func(responseBytes []byte, err error) {
			defer cancel()
			onResponse(responseBytes, err)
		},
	}
	c.pendingRequestsMu.Unlock()

	_ = c.conn.SetWriteDeadline(time.Now().Add(writeTimeout))
	_, err = c.conn.Write(msg)
	c.writeMu.Unlock()
	if err != nil {
		_, pending := c.takePendingRequest(msgID)
		cancel()
		writeErr := SocketError(fmt.Errorf("failed to write to socket: %w", err))
		c.closeWithError(writeErr)
		if !pending {
			// The response handler already claimed the request before Write returned.
			// Only the connection error handler should receive the write failure.
			return nil
		}
		return writeErr
	}

	// Resolve request abnormally (timeout or cancelled).
	go func() {
		<-ctx.Done()
		if pendingRequest, ok := c.takePendingRequest(msgID); ok {
			pendingRequest.onResponse(nil, ctx.Err())
		}
	}()
	return nil
}

// OnNotification defines an asynchronous callback for JSON RPC notifications.
// Decode params from JSON into the appropriate type.
func (c *Client) OnNotification(onNotification func(method string, params json.RawMessage)) {
	if onNotification == nil {
		c.OnNotificationSync(nil)
		return
	}
	c.OnNotificationSync(func(method string, params json.RawMessage) {
		go onNotification(method, params)
	})
}

// OnNotificationSync installs a notification handler that runs in wire order
// on the read loop. It must not block or issue RPCs on this connection.
func (c *Client) OnNotificationSync(onNotification func(method string, params json.RawMessage)) {
	c.onNotificationMu.Lock()
	defer c.onNotificationMu.Unlock()
	c.onNotification = onNotification
}

// MethodBlocking is like `Method`, but blocking until there is a response. The json response is
// JSON unmarshalled into `response`.
func (c *Client) MethodBlocking(ctx context.Context, response interface{}, method string, params ...interface{}) error {
	type responseOrError struct {
		responseBytes []byte
		err           error
	}
	responseChan := make(chan responseOrError)
	err := c.Method(
		ctx,
		func(responseBytes []byte, err error) {
			responseChan <- responseOrError{responseBytes, err}
		},
		method, params...)
	if err != nil {
		return err
	}
	resp := <-responseChan
	if resp.err != nil {
		return resp.err
	}
	if err := json.Unmarshal(resp.responseBytes, response); err != nil {
		return fmt.Errorf("failed to unmarshal response %s: %w", resp.responseBytes, err)
	}
	return nil
}

// Done is closed when the client is closed or the socket fails.
func (c *Client) Done() <-chan struct{} { return c.done }

func (c *Client) isClosed() bool {
	select {
	case <-c.done:
		return true
	default:
		return false
	}
}

// Err returns the socket error that closed the connection, or nil if the
// connection is open or was closed explicitly.
func (c *Client) Err() error {
	c.stateMu.RLock()
	defer c.stateMu.RUnlock()
	return c.socketErr
}

// Close closes the connection and shuts down all pending requests. All pending requests will be
// resolved with an error.
func (c *Client) Close() {
	c.closeWithError(nil)
}

func (c *Client) closeWithError(err error) {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	if c.isClosed() {
		return
	}

	_ = c.conn.Close()

	c.pendingRequestsMu.Lock()
	for _, pendingRequest := range c.pendingRequests {
		pendingRequest.cancel()
	}
	c.pendingRequestsMu.Unlock()

	c.socketErr = err
	close(c.done)
	c.reportSocketErrorLocked()
}
