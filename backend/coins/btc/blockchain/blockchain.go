// SPDX-License-Identifier: Apache-2.0

package blockchain

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"

	"github.com/BitBoxSwiss/bitbox-wallet-app/util/errp"
	"github.com/BitBoxSwiss/block-client-go/electrum/types"
	"github.com/btcsuite/btcd/btcutil/v2"
	"github.com/btcsuite/btcd/chainhash/v2"
	"github.com/btcsuite/btcd/wire/v2"
)

// TXHash wraps chainhash.Hash for json deserialization.
type TXHash chainhash.Hash

// Hash returns the wrapped hash.
func (txHash *TXHash) Hash() chainhash.Hash {
	return chainhash.Hash(*txHash)
}

// MarshalJSON implements the json.Marshaler interface.
func (txHash *TXHash) MarshalJSON() ([]byte, error) {
	return json.Marshal(txHash.Hash().String())
}

// UnmarshalJSON implements the json.Unmarshaler interface.
func (txHash *TXHash) UnmarshalJSON(jsonBytes []byte) error {
	var txHashStr string
	if err := json.Unmarshal(jsonBytes, &txHashStr); err != nil {
		return errp.WithStack(err)
	}
	t, err := chainhash.NewHashFromStr(txHashStr)
	if err != nil {
		return errp.WithStack(err)
	}
	*txHash = TXHash(*t)
	return nil
}

// TxInfo is returned by ScriptHashGetHistory.
type TxInfo struct {
	// >0 for a confirmed transaction. 0 for an unconfirmed transaction. -1 for an unconfirmed
	// transaction with an unconfirmed parent transaction.
	Height int    `json:"height"`
	TXHash TXHash `json:"tx_hash"`
}

// TxHistory is returned by ScriptHashGetHistory.
type TxHistory []*TxInfo

// Status encodes the status of the address history as a hash, according to the Electrum
// specification.
// https://github.com/kyuupichan/electrumx/blob/b01139bb93a7b0cfbd45b64e170223f4871a4a87/docs/PROTOCOL.rst#blockchainaddresssubscribe
func (history TxHistory) Status() string {
	if len(history) == 0 {
		return ""
	}
	status := bytes.Buffer{}
	for _, tx := range history {
		fmt.Fprintf(&status, "%s:%d:", tx.TXHash.Hash().String(), tx.Height)
	}
	return hex.EncodeToString(chainhash.HashB(status.Bytes()))
}

// ScriptHashHex is the hash of a pkScript in reverse hex format. Always 64 chars.
type ScriptHashHex string

// NewScriptHashHex creates the hash of a pubkeyScript.
func NewScriptHashHex(pkScript []byte) ScriptHashHex {
	return ScriptHashHex(chainhash.HashH(pkScript).String())
}

// HeadersResult is returned by Headers().
type HeadersResult struct {
	// Headers are the returned headers.
	Headers []*wire.BlockHeader
	// Max is the maximum number of headers the server will return in a single request.
	Max int
}

// GetMerkleResult is returned by GetMerkle().
type GetMerkleResult struct {
	Merkle []TXHash
	Pos    int
}

// MaxPendingScriptHashSubscriptions bounds outstanding subscriptions per connection.
const MaxPendingScriptHashSubscriptions = 32

// TransactionClient downloads transactions and their header timestamps.
type TransactionClient interface {
	TransactionGet(context.Context, chainhash.Hash) (*wire.MsgTx, error)
	Headers(context.Context, int, int) (*HeadersResult, error)
}

// AddressClient is bound to a single connection. A new connection needs a
// fresh set of address subscriptions and its own initial replies.
type AddressClient interface {
	TransactionClient
	Done() <-chan struct{}
	// ScriptHashSubscribe returns the initial status. The callback receives
	// notifications, which may arrive before the method returns.
	ScriptHashSubscribe(context.Context, ScriptHashHex, func(string)) (string, error)
	ScriptHashGetHistory(context.Context, ScriptHashHex) (TxHistory, error)
}

// ConnectionStatus provides either the current client or the connection error.
type ConnectionStatus struct {
	Client AddressClient
	Err    error
}

// Interface is the interface to a blockchain index backend. Currently geared to Electrum, though
// other backends can implement the same interface.
//
//go:generate mockery --name Interface
type Interface interface {
	TransactionClient
	// WatchConnections delivers the latest connection and subsequent changes.
	// Call the returned function when the account closes.
	WatchConnections() (<-chan ConnectionStatus, func())
	HeadersSubscribe(func(*types.Header))
	TransactionBroadcast(*wire.MsgTx) error
	RelayFee() (btcutil.Amount, error)
	EstimateFee(int) (btcutil.Amount, error)
	GetMerkle(chainhash.Hash, int) (*GetMerkleResult, error)
	Close()
	ManualReconnect()
}
