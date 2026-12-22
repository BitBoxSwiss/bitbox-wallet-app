// SPDX-License-Identifier: Apache-2.0

package electrum

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"strings"

	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/blockchain"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/errp"
	"github.com/BitBoxSwiss/block-client-go/electrum"
	"github.com/BitBoxSwiss/block-client-go/electrum/types"
	jsonrpctypes "github.com/BitBoxSwiss/block-client-go/jsonrpc/types"
	"github.com/btcsuite/btcd/btcutil/v2"
	"github.com/btcsuite/btcd/chainhash/v2"
	"github.com/btcsuite/btcd/wire/v2"
)

const maxPendingMerkleRequests = 32

// client wraps electrum.Client to convert some method inputs and outputs to btcd/btcutil types. It
// also implements blockchain.AddressClient.
type client struct {
	client          *electrum.Client
	scriptHashSlots chan struct{}
	merkleSlots     chan struct{}
	closed          chan struct{}
}

func newClient(c *electrum.Client) *client {
	return &client{
		client:          c,
		scriptHashSlots: make(chan struct{}, blockchain.MaxPendingScriptHashSubscriptions),
		merkleSlots:     make(chan struct{}, maxPendingMerkleRequests),
		closed:          make(chan struct{}),
	}
}

// IsConnectionError identifies interrupted downloads that can be retried on
// the next connection.
func IsConnectionError(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || errors.Is(err, net.ErrClosed) {
		return true
	}
	if _, ok := errors.AsType[*net.OpError](err); ok {
		return true
	}
	// aiorpcX disconnects on excessive resource usage (-101). The client
	// switches servers after exhausting retries on server busy (-102).
	rpcErr, ok := errors.AsType[*jsonrpctypes.RPCError](err)
	return ok && (rpcErr.Code == -101 || rpcErr.Code == -102)
}

func (c *client) EstimateFee(number int) (btcutil.Amount, error) {
	fee, err := c.client.EstimateFee(context.Background(), number)
	if err != nil {
		return 0, err
	}
	return btcutil.NewAmount(fee)
}

// All accounts on this connection share each limit. Waiting for a slot must
// not consume the RPC timeout.
func (c *client) acquireSlot(ctx context.Context, slots chan struct{}) (func(), error) {
	select {
	case slots <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-c.closed:
		return nil, net.ErrClosed
	}
	release := func() { <-slots }
	// A slot may become available at the same time as cancellation.
	select {
	case <-ctx.Done():
		release()
		return nil, ctx.Err()
	case <-c.closed:
		release()
		return nil, net.ErrClosed
	default:
		return release, nil
	}
}

func (c *client) GetMerkle(txHash chainhash.Hash, height int) (*blockchain.GetMerkleResult, error) {
	// Header sync can trigger proof requests for every unverified transaction.
	// Keep subscription slots available while those requests drain.
	ctx := context.Background()
	release, err := c.acquireSlot(ctx, c.merkleSlots)
	if err != nil {
		return nil, err
	}
	defer release()
	result, err := c.client.GetMerkle(ctx, txHash.String(), height)
	if err != nil {
		return nil, err
	}
	merkle := make([]blockchain.TXHash, len(result.Merkle))
	for i, s := range result.Merkle {
		t, err := chainhash.NewHashFromStr(s)
		if err != nil {
			return nil, err
		}
		merkle[i] = blockchain.TXHash(*t)
	}
	return &blockchain.GetMerkleResult{Merkle: merkle, Pos: result.Pos}, nil
}

func (c *client) Headers(ctx context.Context, startHeight int, count int) (*blockchain.HeadersResult, error) {
	headersResult, err := c.client.Headers(ctx, startHeight, count)
	if err != nil {
		return nil, err
	}
	headers := make([]*wire.BlockHeader, len(headersResult.Headers))
	for i, h := range headersResult.Headers {
		header := &wire.BlockHeader{}
		err := header.Deserialize(bytes.NewReader(h))
		if err != nil {
			return nil, err
		}
		headers[i] = header
	}
	return &blockchain.HeadersResult{Headers: headers, Max: headersResult.Max}, nil
}

func (c *client) HeadersSubscribe(result func(*types.Header, error)) {
	c.client.HeadersSubscribe(context.Background(), result)
}

func (c *client) RelayFee() (btcutil.Amount, error) {
	fee, err := c.client.RelayFee(context.Background())
	if err != nil {
		return 0, err
	}
	return btcutil.NewAmount(fee)
}

func (c *client) ScriptHashGetHistory(ctx context.Context, scriptHashHex blockchain.ScriptHashHex) (
	blockchain.TxHistory, error) {
	historyA, err := c.client.ScriptHashGetHistory(ctx, string(scriptHashHex))
	if err != nil {
		return nil, err
	}
	history := blockchain.TxHistory{}
	for _, t := range historyA {
		txHash, err := chainhash.NewHashFromStr(t.TxHash)
		if err != nil {
			return nil, err
		}
		history = append(history, &blockchain.TxInfo{
			Height: t.Height,
			TXHash: blockchain.TXHash(*txHash),
		})
	}
	return history, nil
}

func (c *client) Done() <-chan struct{} {
	return c.closed
}

func (c *client) ScriptHashSubscribe(
	ctx context.Context,
	scriptHashHex blockchain.ScriptHashHex,
	notify func(string),
) (string, error) {
	release, err := c.acquireSlot(ctx, c.scriptHashSlots)
	if err != nil {
		return "", err
	}
	defer release()

	type reply struct {
		status string
		err    error
	}
	initial := make(chan reply, 1)
	c.client.ScriptHashSubscribeWithReply(ctx, string(scriptHashHex), func(status string, err error) {
		initial <- reply{status, err}
	}, notify)
	response := <-initial
	return response.status, response.err
}

func (c *client) TransactionBroadcast(transaction *wire.MsgTx) error {
	rawTx := &bytes.Buffer{}
	_ = transaction.BtcEncode(rawTx, 0, wire.WitnessEncoding)
	rawTxHex := hex.EncodeToString(rawTx.Bytes())
	txID, err := c.client.TransactionBroadcast(context.Background(), rawTxHex)
	if err != nil {
		// Return a new error, stripping the rawTxHex from it, if it is there.
		return errors.New(strings.ReplaceAll(err.Error(), fmt.Sprintf("[%s]", rawTxHex), ""))
	}
	if txID != transaction.TxHash().String() {
		return errp.New("Response is unexpected (transaction hash mismatch)")
	}
	return nil
}

func (c *client) TransactionGet(ctx context.Context, txHash chainhash.Hash) (*wire.MsgTx, error) {
	rawTx, err := c.client.TransactionGet(ctx, txHash.String())
	if err != nil {
		return nil, err
	}

	tx := &wire.MsgTx{}
	if err := tx.BtcDecode(bytes.NewReader(rawTx), 0, wire.WitnessEncoding); err != nil {
		return nil, err
	}
	if txHash != tx.TxHash() {
		return nil, errp.New("Response is unexpected (transaction hash mismatch)")
	}
	return tx, nil
}

func (c *client) SetOnError(f func(error)) {
	c.client.SetOnError(f)
}

func (c *client) Close() {
	close(c.closed)
	c.client.Close()
}
