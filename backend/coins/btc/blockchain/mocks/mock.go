// SPDX-License-Identifier: Apache-2.0

package mocks

import (
	"context"

	blockchain "github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/blockchain"
	"github.com/BitBoxSwiss/block-client-go/electrum/types"
	btcutil "github.com/btcsuite/btcd/btcutil/v2"
	chainhash "github.com/btcsuite/btcd/chainhash/v2"
	wire "github.com/btcsuite/btcd/wire/v2"
)

// BlockchainMock implements blockchain.Interface for use in tests.
type BlockchainMock struct {
	MockScriptHashGetHistory func(context.Context, blockchain.ScriptHashHex) (blockchain.TxHistory, error)
	MockTransactionGet       func(chainhash.Hash) (*wire.MsgTx, error)
	MockScriptHashSubscribe  func(context.Context, blockchain.ScriptHashHex, func(string)) (string, error)
	MockHeadersSubscribe     func(func(*types.Header))
	MockTransactionBroadcast func(*wire.MsgTx) error
	MockRelayFee             func() (btcutil.Amount, error)
	MockEstimateFee          func(int) (btcutil.Amount, error)
	MockHeaders              func(int, int) (*blockchain.HeadersResult, error)
	MockGetMerkle            func(chainhash.Hash, int) (*blockchain.GetMerkleResult, error)
	MockClose                func()

	MockWatchConnections func() (<-chan blockchain.ConnectionStatus, func())
	Disconnected         <-chan struct{}
	MockManualReconnect  func()
}

// ScriptHashGetHistory implements AddressClient.
func (b *BlockchainMock) ScriptHashGetHistory(ctx context.Context, s blockchain.ScriptHashHex) (blockchain.TxHistory, error) {
	if b.MockScriptHashGetHistory != nil {
		return b.MockScriptHashGetHistory(ctx, s)
	}
	panic("ScriptHashGetHistory not mocked")
}

// TransactionGet implements Interface.
func (b *BlockchainMock) TransactionGet(_ context.Context, h chainhash.Hash) (*wire.MsgTx, error) {
	if b.MockTransactionGet != nil {
		return b.MockTransactionGet(h)
	}
	panic("TransactionGet not mocked")
}

// ScriptHashSubscribe implements AddressClient.
func (b *BlockchainMock) ScriptHashSubscribe(ctx context.Context, s blockchain.ScriptHashHex, notify func(string)) (string, error) {
	if b.MockScriptHashSubscribe != nil {
		return b.MockScriptHashSubscribe(ctx, s, notify)
	}
	return "", nil
}

// Done implements AddressClient.
func (b *BlockchainMock) Done() <-chan struct{} {
	return b.Disconnected
}

// HeadersSubscribe implements Interface.
func (b *BlockchainMock) HeadersSubscribe(success func(*types.Header)) {
	if b.MockHeadersSubscribe != nil {
		b.MockHeadersSubscribe(success)
	}
}

// TransactionBroadcast implements Interface.
func (b *BlockchainMock) TransactionBroadcast(msgTx *wire.MsgTx) error {
	if b.MockTransactionBroadcast != nil {
		return b.MockTransactionBroadcast(msgTx)
	}
	return nil
}

// RelayFee implements Interface.
func (b *BlockchainMock) RelayFee() (btcutil.Amount, error) {
	if b.MockRelayFee != nil {
		return b.MockRelayFee()
	}
	panic("not implemented")
}

// EstimateFee implements Interface.
func (b *BlockchainMock) EstimateFee(i int) (btcutil.Amount, error) {
	if b.MockEstimateFee != nil {
		return b.MockEstimateFee(i)
	}
	panic("not implemented")
}

// Headers implements Interface.
func (b *BlockchainMock) Headers(_ context.Context, i1 int, i2 int) (*blockchain.HeadersResult, error) {
	if b.MockHeaders != nil {
		return b.MockHeaders(i1, i2)
	}
	return &blockchain.HeadersResult{
		Headers: []*wire.BlockHeader{},
		Max:     1,
	}, nil
}

// GetMerkle implements Interface.
func (b *BlockchainMock) GetMerkle(h chainhash.Hash, i int) (*blockchain.GetMerkleResult, error) {
	if b.MockGetMerkle != nil {
		return b.MockGetMerkle(h, i)
	}
	panic("not implemented")
}

// Close implements Interface.
func (b *BlockchainMock) Close() {
	if b.MockClose != nil {
		b.MockClose()
	}
}

// WatchConnections implements Interface.
func (b *BlockchainMock) WatchConnections() (<-chan blockchain.ConnectionStatus, func()) {
	if b.MockWatchConnections != nil {
		return b.MockWatchConnections()
	}
	connections := make(chan blockchain.ConnectionStatus, 1)
	connections <- blockchain.ConnectionStatus{Client: b}
	return connections, func() {}
}

// ManualReconnect implements Interface.
func (b *BlockchainMock) ManualReconnect() {
	if b.MockManualReconnect != nil {
		b.MockManualReconnect()
	}
}
