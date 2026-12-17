// SPDX-License-Identifier: Apache-2.0

package transactions_test

import (
	"os"
	"testing"
	"time"

	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/accounts"
	accountsMock "github.com/BitBoxSwiss/bitbox-wallet-app/backend/accounts/mocks"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/addresses"
	addressesTest "github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/addresses/test"
	blockchainpkg "github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/blockchain"
	blockchainMock "github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/blockchain/mocks"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/db/transactionsdb"
	headersMock "github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/headers/mocks"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/transactions"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/coin"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/logging"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/test"
	"github.com/btcsuite/btcd/btcutil/v2"
	"github.com/btcsuite/btcd/chaincfg/v2"
	"github.com/btcsuite/btcd/chainhash/v2"
	"github.com/btcsuite/btcd/wire/v2"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/suite"
)

func TestMain(m *testing.M) {
	test.TstSetupLogging()
	os.Exit(m.Run())
}

type BlockchainMock struct {
	blockchainMock.Interface
	transactions   map[chainhash.Hash]*wire.MsgTx
	transactionGet func(chainhash.Hash) (*wire.MsgTx, error)
}

func NewBlockchainMock() *BlockchainMock {
	blockchainMock := &BlockchainMock{
		transactions: map[chainhash.Hash]*wire.MsgTx{},
	}
	return blockchainMock
}

func (blockchain *BlockchainMock) RegisterTxs(txs ...*wire.MsgTx) {
	for _, tx := range txs {
		blockchain.transactions[tx.TxHash()] = tx
	}
}

// TransactionGet returns a registered transaction, unless transactionGet overrides it.
func (blockchain *BlockchainMock) TransactionGet(txHash chainhash.Hash) (*wire.MsgTx, error) {
	if blockchain.transactionGet != nil {
		return blockchain.transactionGet(txHash)
	}
	tx, ok := blockchain.transactions[txHash]
	if !ok {
		panic("you need to first register the transaction with the mock backend")
	}
	return tx, nil
}

func (blockchain *BlockchainMock) Headers(startHeight int, count int) (*blockchainpkg.HeadersResult, error) {
	headers := make([]*wire.BlockHeader, 0, count)
	for i := 0; i < count; i++ {
		headers = append(headers, &wire.BlockHeader{
			Timestamp: time.Unix(int64(startHeight+i), 0),
		})
	}
	return &blockchainpkg.HeadersResult{
		Headers: headers,
		Max:     count,
	}, nil
}

func (blockchain *BlockchainMock) ConnectionError() error {
	return nil
}

type transactionsSuite struct {
	suite.Suite

	net            *chaincfg.Params
	addressChain   *addresses.AddressChain
	blockchainMock *BlockchainMock
	headersMock    *headersMock.Interface
	notifierMock   *accountsMock.Notifier
	transactions   *transactions.Transactions
	db             *transactionsdb.DB

	log *logrus.Entry
}

func (s *transactionsSuite) SetupTest() {
	s.net = &chaincfg.TestNet3Params
	s.log = logging.Get().WithGroup("transactions_test")

	_, s.addressChain = addressesTest.NewAddressChain(
		func(address *addresses.AccountAddress) (bool, error) {
			return false, nil
		},
	)
	s.blockchainMock = NewBlockchainMock()
	db, err := transactionsdb.NewDB(test.TstTempFile("bitbox-wallet-db-"))
	if err != nil {
		panic(err)
	}
	s.db = db
	s.T().Cleanup(func() { s.Require().NoError(db.Close()) })
	s.headersMock = &headersMock.Interface{}
	s.headersMock.On("SubscribeEvent", mock.AnythingOfType("func(headers.Event)")).Return(func() {})
	s.headersMock.On("TipHeight").Return(1500)
	s.headersMock.On("HeaderByHeight", mock.Anything).Return((*wire.BlockHeader)(nil), nil)
	s.notifierMock = &accountsMock.Notifier{}
	s.transactions = transactions.NewTransactions(
		s.net,
		db,
		s.headersMock,
		func() {},
		s.blockchainMock,
		s.notifierMock,
		s.log,
	)
}

func TestTransactionsSuite(t *testing.T) {
	suite.Run(t, &transactionsSuite{})
}

// blockAt builds inclusion branches for all fixture transactions in one local block.
func (s *transactionsSuite) blockAt(height int, txs ...*wire.MsgTx) {
	level := []chainhash.Hash{chainhash.HashH([]byte("coinbase"))}
	for _, tx := range txs {
		level = append(level, tx.TxHash())
	}
	branches := make([][]blockchainpkg.TXHash, len(txs))
	for depth := 0; len(level) > 1; depth++ {
		if len(level)%2 != 0 {
			level = append(level, level[len(level)-1])
		}
		for i := range txs {
			sibling := ((i + 1) >> depth) ^ 1
			branches[i] = append(branches[i], blockchainpkg.TXHash(level[sibling]))
		}
		next := make([]chainhash.Hash, 0, len(level)/2)
		for i := 0; i < len(level); i += 2 {
			next = append(next, chainhash.DoubleHashH(append(level[i][:], level[i+1][:]...)))
		}
		level = next
	}
	header := &wire.BlockHeader{Timestamp: time.Unix(int64(height), 0), MerkleRoot: level[0]}
	s.headersMock.On("VerifiedHeaderByHeight", height).Return(header, 15, nil)
	for i, tx := range txs {
		s.blockchainMock.On("GetMerkle", tx.TxHash(), height).Return(&blockchainpkg.GetMerkleResult{BlockHeight: height, Pos: i + 1, Merkle: branches[i]}, nil)
	}
}

func (s *transactionsSuite) updateAddressHistory(
	address *addresses.AccountAddress, txs []*blockchainpkg.TxInfo) {
	for _, tx := range txs {
		s.notifierMock.On("Put", tx.TXHash[:]).Return(nil).Once()
	}

	s.Require().NoError(s.transactions.UpdateAddressHistory(address.PubkeyScriptHashHex(), txs))
	for _, entry := range txs {
		if entry.Height <= 0 {
			continue
		}
		s.Require().Eventually(func() bool {
			info, err := transactions.DBView(s.db, func(db transactions.DBTxInterface) (*transactions.DBTxInfo, error) {
				return db.TxInfo(entry.TXHash.Hash())
			})
			return err == nil && info.Inclusion.BlockHash != nil && !info.Inclusion.Failed
		}, time.Second, time.Millisecond)
	}
}

func newTx(
	fromTxHash chainhash.Hash,
	fromTxIndex uint32,
	toAddress *addresses.AccountAddress,
	amount btcutil.Amount) *wire.MsgTx {
	return &wire.MsgTx{
		Version: wire.TxVersion,
		TxIn: []*wire.TxIn{
			wire.NewTxIn(&wire.OutPoint{Hash: fromTxHash, Index: fromTxIndex}, nil, nil),
		},
		TxOut:    []*wire.TxOut{wire.NewTxOut(int64(amount), toAddress.PubkeyScript())},
		LockTime: 0,
	}
}

func newBalance(available, incoming btcutil.Amount) *accounts.Balance {
	return accounts.NewBalance(
		coin.NewAmountFromInt64(int64(available)),
		coin.NewAmountFromInt64(int64(incoming)),
	)
}

// TestUpdateAddressHistorySingleTxReceive receives a single confirmed tx for a single address.
func (s *transactionsSuite) TestUpdateAddressHistorySingleTxReceive() {
	addresses, err := s.addressChain.EnsureAddresses()
	s.Require().NoError(err)
	address := addresses[0]
	expectedAmount := btcutil.Amount(123)
	tx1 := newTx(chainhash.HashH(nil), 0, address, expectedAmount)
	s.blockchainMock.RegisterTxs(tx1)
	const expectedHeight = 11
	expectedTimestamp := time.Unix(expectedHeight, 0)
	s.blockAt(expectedHeight, tx1)
	s.updateAddressHistory(address, []*blockchainpkg.TxInfo{
		{TXHash: blockchainpkg.TXHash(tx1.TxHash()), Height: expectedHeight},
	})
	balance, err := s.transactions.Balance()
	s.Require().NoError(err)
	s.Require().Equal(newBalance(expectedAmount, 0), balance)
	utxo := &transactions.SpendableOutput{
		TxOut: wire.NewTxOut(int64(expectedAmount), address.PubkeyScript()),
	}
	spendableOutputs, err := s.transactions.SpendableOutputs()
	s.Require().NoError(err)
	expected := map[wire.OutPoint]*wire.TxOut{
		{Hash: tx1.TxHash(), Index: 0}: utxo.TxOut,
	}
	actual := make(map[wire.OutPoint]*wire.TxOut)
	for outpoint, spendable := range spendableOutputs {
		actual[outpoint] = spendable.TxOut
	}
	s.Require().Equal(expected, actual)
	outPoint := wire.OutPoint{Hash: tx1.TxHash(), Index: 0}
	s.Require().Contains(spendableOutputs, outPoint)
	s.Require().NotNil(spendableOutputs[outPoint].HeaderTimestamp)
	s.Require().Equal(expectedTimestamp.UnixNano(), spendableOutputs[outPoint].HeaderTimestamp.UnixNano())
	transactions, err := s.transactions.Transactions(func(blockchainpkg.ScriptHashHex) bool { return false })
	s.Require().NoError(err)
	s.Require().Len(transactions, 1)
	s.Require().Equal(expectedHeight, transactions[0].Height)
	s.Require().NotNil(transactions[0].Timestamp)
	s.Require().Equal(expectedTimestamp.UnixNano(), transactions[0].Timestamp.UnixNano())
}

func (s *transactionsSuite) TestUpdateAddressHistoryRejectsMismatchingTxHash() {
	addresses, err := s.addressChain.EnsureAddresses()
	s.Require().NoError(err)
	address := addresses[0]
	tx1 := newTx(chainhash.HashH(nil), 0, address, 123)
	claimedTxHash := chainhash.HashH([]byte("claimed transaction"))
	s.blockchainMock.transactions[claimedTxHash] = tx1

	err = s.transactions.UpdateAddressHistory(address.PubkeyScriptHashHex(), []*blockchainpkg.TxInfo{
		{TXHash: blockchainpkg.TXHash(claimedTxHash), Height: 0},
	})
	s.Require().ErrorContains(err, "transaction hash mismatch")
}

// TestSpendableOutputs checks the utxo set with signed wallet spends. Only confirmed outputs or
// unconfirmed outputs from our own spends can be spent.
func (s *transactionsSuite) TestSpendableOutputs() {
	// Starts out empty.
	spendableOutputs, err := s.transactions.SpendableOutputs()
	s.Require().NoError(err)
	s.Require().Empty(spendableOutputs)
	addresses, err := s.addressChain.EnsureAddresses()
	s.Require().NoError(err)
	address1 := addresses[0]
	address2 := addresses[1]
	// address not belonging to the wallet.
	otherAddress := addresses[2]
	// Index a set of two funding tx (confirmed, unconfirmed) for two addresses.
	tx11 := newTx(chainhash.HashH(nil), 0, address1, 1000)
	tx12 := newTx(chainhash.HashH(nil), 1, address1, 2000)
	tx21 := newTx(chainhash.HashH(nil), 2, address2, 3000)
	tx22 := newTx(chainhash.HashH(nil), 3, address2, 4000)
	s.blockchainMock.RegisterTxs(tx11, tx12, tx21, tx22)
	s.blockAt(10, tx12, tx22)

	s.updateAddressHistory(address1, []*blockchainpkg.TxInfo{
		{TXHash: blockchainpkg.TXHash(tx11.TxHash()), Height: 0},
		{TXHash: blockchainpkg.TXHash(tx12.TxHash()), Height: 10},
	})

	s.updateAddressHistory(address2, []*blockchainpkg.TxInfo{
		{TXHash: blockchainpkg.TXHash(tx21.TxHash()), Height: 0},
		{TXHash: blockchainpkg.TXHash(tx22.TxHash()), Height: 10},
	})

	spendableOutputs, err = s.transactions.SpendableOutputs()
	s.Require().NoError(err)
	// Two confirmed txs.
	s.Require().Len(spendableOutputs, 2)
	s.Require().Contains(spendableOutputs, wire.OutPoint{Hash: tx12.TxHash(), Index: 0})
	s.Require().Contains(spendableOutputs, wire.OutPoint{Hash: tx22.TxHash(), Index: 0})
	// Spend output generated from tx12 to an external address, the spend being unconfirmed => the
	// output can't be spent anymore.
	tx12Spend := newTx(tx12.TxHash(), 0, otherAddress, 1000)
	signTestInput(s.T(), tx12Spend, 0, address1, tx12)
	s.blockchainMock.RegisterTxs(tx12Spend)
	s.updateAddressHistory(address1, []*blockchainpkg.TxInfo{
		{TXHash: blockchainpkg.TXHash(tx11.TxHash()), Height: 0},
		{TXHash: blockchainpkg.TXHash(tx12.TxHash()), Height: 10},
		{TXHash: blockchainpkg.TXHash(tx12Spend.TxHash()), Height: 0},
	})
	spendableOutputs, err = s.transactions.SpendableOutputs()
	s.Require().NoError(err)
	s.Require().Len(spendableOutputs, 1)
	s.Require().NotContains(spendableOutputs, wire.OutPoint{Hash: tx12.TxHash(), Index: 0})
	s.Require().Contains(spendableOutputs, wire.OutPoint{Hash: tx22.TxHash(), Index: 0})
	// Send output generated from tx22 to an internal address, unconfirmed. The new output needs to
	// be spendable, as it is our own.
	tx22Spend := newTx(tx22.TxHash(), 0, address2, 4000)
	signTestInput(s.T(), tx22Spend, 0, address2, tx22)
	s.blockchainMock.RegisterTxs(tx22Spend)
	s.blockchainMock.On("TransactionBroadcast", tx22Spend).Return(nil).Once()
	s.Require().NoError(s.transactions.SubmitSigned(tx22Spend, 0, []uint32{0}))
	s.updateAddressHistory(address2, []*blockchainpkg.TxInfo{
		{TXHash: blockchainpkg.TXHash(tx21.TxHash()), Height: 0},
		{TXHash: blockchainpkg.TXHash(tx22.TxHash()), Height: 10},
		{TXHash: blockchainpkg.TXHash(tx22Spend.TxHash()), Height: 0},
	})
	spendableOutputs, err = s.transactions.SpendableOutputs()
	s.Require().NoError(err)
	s.Require().Len(spendableOutputs, 1)
	// tx22 spent, not available anymore
	s.Require().NotContains(spendableOutputs, wire.OutPoint{Hash: tx22.TxHash(), Index: 0})
	// Output from the spend tx address available.
	s.Require().Contains(spendableOutputs, wire.OutPoint{Hash: tx22Spend.TxHash(), Index: 0})
}

// Incoming and signed outgoing transactions update confirmed and unconfirmed balances.
func (s *transactionsSuite) TestBalance() {
	balance, err := s.transactions.Balance()
	s.Require().NoError(err)
	s.Require().Equal(newBalance(0, 0), balance)
	addresses, err := s.addressChain.EnsureAddresses()
	s.Require().NoError(err)
	address1 := addresses[0]
	otherAddress := addresses[2]
	expectedAmount := btcutil.Amount(123)
	tx1 := newTx(chainhash.HashH(nil), 0, address1, expectedAmount)
	tx1Spend := newTx(tx1.TxHash(), 0, otherAddress, expectedAmount)
	expectedAmount2 := btcutil.Amount(456)
	tx2 := newTx(chainhash.HashH(nil), 1, address1, expectedAmount2)
	tx2Spend := newTx(tx2.TxHash(), 0, address1, expectedAmount2)
	signTestInput(s.T(), tx1Spend, 0, address1, tx1)
	signTestInput(s.T(), tx2Spend, 0, address1, tx2)
	s.blockchainMock.RegisterTxs(tx1, tx1Spend, tx2, tx2Spend)
	s.blockAt(10, tx1, tx1Spend)
	// Incoming.
	s.updateAddressHistory(address1, []*blockchainpkg.TxInfo{
		{TXHash: blockchainpkg.TXHash(tx1.TxHash()), Height: 0},
	})
	balance, err = s.transactions.Balance()
	s.Require().NoError(err)
	s.Require().Equal(newBalance(0, expectedAmount), balance)
	// Confirm it, plus another one incoming.

	s.updateAddressHistory(address1, []*blockchainpkg.TxInfo{
		{TXHash: blockchainpkg.TXHash(tx1.TxHash()), Height: 10},
		{TXHash: blockchainpkg.TXHash(tx2.TxHash()), Height: 0},
	})
	balance, err = s.transactions.Balance()
	s.Require().NoError(err)
	s.Require().Equal(newBalance(expectedAmount, expectedAmount2), balance)
	// Spend funds that came from tx1, first unconfirmed. Available balance decreases.
	s.updateAddressHistory(address1, []*blockchainpkg.TxInfo{
		{TXHash: blockchainpkg.TXHash(tx1.TxHash()), Height: 10},
		{TXHash: blockchainpkg.TXHash(tx2.TxHash()), Height: 0},
		{TXHash: blockchainpkg.TXHash(tx1Spend.TxHash()), Height: 0},
	})
	balance, err = s.transactions.Balance()
	s.Require().NoError(err)
	s.Require().Equal(newBalance(0, expectedAmount2), balance)
	// Confirm it.

	s.updateAddressHistory(address1, []*blockchainpkg.TxInfo{
		{TXHash: blockchainpkg.TXHash(tx1.TxHash()), Height: 10},
		{TXHash: blockchainpkg.TXHash(tx2.TxHash()), Height: 0},
		{TXHash: blockchainpkg.TXHash(tx1Spend.TxHash()), Height: 10},
	})
	balance, err = s.transactions.Balance()
	s.Require().NoError(err)
	s.Require().Equal(newBalance(0, expectedAmount2), balance)
	// Spend the unconfirmed incoming tx to an internal address, unconfirmed (can't confirm until
	// the first one is). A history-only spend of unverified funds stays incoming.
	s.updateAddressHistory(address1, []*blockchainpkg.TxInfo{
		{TXHash: blockchainpkg.TXHash(tx1.TxHash()), Height: 10},
		{TXHash: blockchainpkg.TXHash(tx2.TxHash()), Height: 0},
		{TXHash: blockchainpkg.TXHash(tx1Spend.TxHash()), Height: 10},
		{TXHash: blockchainpkg.TXHash(tx2Spend.TxHash()), Height: 0},
	})
	balance, err = s.transactions.Balance()
	s.Require().NoError(err)
	s.Require().Equal(newBalance(0, expectedAmount2), balance)
}

// An active proof keeps a spend indexed when the server omits it from every address history.
func (s *transactionsSuite) TestOmittedVerifiedSpend() {
	addresses, err := s.addressChain.EnsureAddresses()
	s.Require().NoError(err)
	address1 := addresses[0]
	address2 := addresses[1]
	tx1 := newTx(chainhash.HashH(nil), 0, address1, 12)
	tx2 := newTx(chainhash.HashH(nil), 1, address2, 34)
	// tx3 touches both address1 and address2. It also spends the output of tx1.
	tx3 := newTx(tx1.TxHash(), 0, address1, 2)
	tx3.TxOut = append(tx3.TxOut, wire.NewTxOut(10, address2.PubkeyScript()))
	signTestInput(s.T(), tx3, 0, address1, tx1)
	s.blockchainMock.RegisterTxs(tx1, tx2, tx3)
	s.blockAt(10, tx1, tx2, tx3)

	s.updateAddressHistory(address1, []*blockchainpkg.TxInfo{
		{TXHash: blockchainpkg.TXHash(tx1.TxHash()), Height: 10},
		{TXHash: blockchainpkg.TXHash(tx3.TxHash()), Height: 10},
	})

	s.updateAddressHistory(address2, []*blockchainpkg.TxInfo{
		{TXHash: blockchainpkg.TXHash(tx2.TxHash()), Height: 10},
		{TXHash: blockchainpkg.TXHash(tx3.TxHash()), Height: 10},
	})
	balance, err := s.transactions.Balance()
	s.Require().NoError(err)
	s.Require().Equal(newBalance(2+10+34, 0), balance)
	// Remove tx3 from the history of address1. It is still referenced by address2, so the index
	// does not change.
	s.updateAddressHistory(address1, []*blockchainpkg.TxInfo{
		{TXHash: blockchainpkg.TXHash(tx1.TxHash()), Height: 10},
	})
	balance, err = s.transactions.Balance()
	s.Require().NoError(err)
	s.Require().Equal(newBalance(2+10+34, 0), balance)
	transactions, err := s.transactions.Transactions(func(blockchainpkg.ScriptHashHex) bool { return false })
	s.Require().NoError(err)
	s.Require().Len(transactions, 3)
	// Dropping the last association cannot resurrect the already spent output.
	s.updateAddressHistory(address2, []*blockchainpkg.TxInfo{
		{TXHash: blockchainpkg.TXHash(tx2.TxHash()), Height: 10},
	})
	balance, err = s.transactions.Balance()
	s.Require().NoError(err)
	s.Require().Equal(newBalance(2+10+34, 0), balance)
	transactions, err = s.transactions.Transactions(func(blockchainpkg.ScriptHashHex) bool { return false })
	s.Require().NoError(err)
	s.Require().Len(transactions, 3)
}
