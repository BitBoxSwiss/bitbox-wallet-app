// SPDX-License-Identifier: Apache-2.0

package etherscan

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/accounts"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/coin"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/eth/erc20"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/eth/rpcclient"
	ethtypes "github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/eth/types"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/errp"
	ethereum "github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"golang.org/x/time/rate"
)

// CallsPerSec is thenumber of etherscanr equests allowed
// per second.
// Etherscan rate limits to one request per 0.2 seconds.
var CallsPerSec = 3.8

// Limit historical balance requests to two per second across clients using the
// provider's API credentials.
var historicalBalanceRateLimiter = rate.NewLimiter(2, 1)

// Coordinate admission across the shared budgets without reserving one budget
// while a request waits for the other.
var requestRateLimitLock sync.Mutex

const (
	maxAddressesForBalances      = 20
	maxGetRequestTargetLength    = 6000
	maxTokenTransactionsPerQuery = 10000

	// Etherscan indexes mainnet block zero at the Frontier launch on
	// 2015-07-30 15:26:13 UTC. The genesis header itself has a zero timestamp.
	mainnetLaunchTimestamp = 1438269973
)

const (
	multicall3Address = "0xcA11bde05977b3631167028862bE2a173976CA11"

	balancesSnapshotABI = `[
	{"type":"function","name":"tryBlockAndAggregate","stateMutability":"payable",
	 "inputs":[{"name":"requireSuccess","type":"bool"},{"name":"calls","type":"tuple[]","components":[{"name":"target","type":"address"},{"name":"callData","type":"bytes"}]}],
	 "outputs":[{"name":"blockNumber","type":"uint256"},{"name":"blockHash","type":"bytes32"},{"name":"returnData","type":"tuple[]","components":[{"name":"success","type":"bool"},{"name":"returnData","type":"bytes"}]}]},
	{"type":"function","name":"getEthBalance","stateMutability":"view",
	 "inputs":[{"name":"addr","type":"address"}],"outputs":[{"name":"balance","type":"uint256"}]}
]`
)

// ERC20GasErr is the error message returned from etherscan when there is not enough ETH to pay the transaction fee.
const ERC20GasErr = "insufficient funds for gas * price + value"

// EtherScan is a rate-limited etherscan api client. See https://etherscan.io/apis.
type EtherScan struct {
	url                      string
	httpClient               *http.Client
	limiter                  *rate.Limiter
	historicalBalanceLimiter *rate.Limiter
	chainId                  string
}

// NewEtherScan creates a new instance of EtherScan.
func NewEtherScan(chainId string, httpClient *http.Client, limiter *rate.Limiter) *EtherScan {
	return &EtherScan{
		url:                      "https://etherscan-api.shiftcrypto.io/v2/api",
		httpClient:               httpClient,
		limiter:                  limiter,
		historicalBalanceLimiter: historicalBalanceRateLimiter,
		chainId:                  chainId,
	}
}

func (etherScan *EtherScan) call(ctx context.Context, params url.Values, result interface{}) error {
	return etherScan.callWithMethod(ctx, http.MethodGet, params, result)
}

func (etherScan *EtherScan) waitForRequestRateLimit(ctx context.Context, action string) error {
	limiters := []*rate.Limiter{etherScan.limiter}
	if action == "balancehistory" || action == "tokenbalancehistory" {
		limiters = append(limiters, etherScan.historicalBalanceLimiter)
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		requestRateLimitLock.Lock()
		now := time.Now()
		reservations := make([]*rate.Reservation, 0, len(limiters))
		var delay time.Duration
		var reservationError error
		for _, limiter := range limiters {
			reservation := limiter.ReserveN(now, 1)
			reservations = append(reservations, reservation)
			if !reservation.OK() {
				reservationError = errp.New("rate limiter cannot admit a request")
				break
			}
			delay = max(delay, reservation.DelayFrom(now))
		}
		if reservationError == nil && delay == 0 {
			requestRateLimitLock.Unlock()
			return nil
		}
		for _, reservation := range reservations {
			reservation.CancelAt(now)
		}
		requestRateLimitLock.Unlock()
		if reservationError != nil {
			return reservationError
		}
		if deadline, ok := ctx.Deadline(); ok && now.Add(delay).After(deadline) {
			return errp.New("rate limit wait would exceed context deadline")
		}
		timer := time.NewTimer(time.Until(now.Add(delay)))
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func (etherScan *EtherScan) callWithMethod(
	ctx context.Context,
	method string,
	params url.Values,
	result interface{},
) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := etherScan.waitForRequestRateLimit(ctx, params.Get("action")); err != nil {
		return errp.WithMessage(rpcclient.ErrRequestRejected, err.Error())
	}
	encodedParams := params.Encode()
	// The proxy requires chain selection in the URL, including for POST requests.
	chainParams := url.Values{"chainId": {etherScan.chainId}}
	requestURL := etherScan.url + "?" + chainParams.Encode()
	var requestBody io.Reader
	if method == http.MethodGet {
		requestURL += "&" + encodedParams
	} else {
		requestBody = strings.NewReader(encodedParams)
	}
	request, err := http.NewRequestWithContext(ctx, method, requestURL, requestBody)
	if err != nil {
		return errp.WithMessage(rpcclient.ErrRequestRejected, err.Error())
	}
	if method == http.MethodPost {
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	response, err := etherScan.httpClient.Do(request)
	if err != nil {
		return errp.WithStack(err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return errp.Newf("expected 200 OK, got %d", response.StatusCode)
	}
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return errp.WithStack(err)
	}
	if err := json.Unmarshal(body, result); err != nil {
		return errp.Newf("unexpected response from EtherScan: %s", string(body))
	}
	return nil
}

// shouldPostRPC returns true when the encoded request would exceed the GET
// request target length the upstream proxy accepts; the caller falls back to
// POST in that case.
func (etherScan *EtherScan) shouldPostRPC(params url.Values) bool {
	candidate := maps.Clone(params)
	candidate.Set("chainId", etherScan.chainId)
	return len(candidate.Encode()) > maxGetRequestTargetLength
}

type jsonBigInt big.Int

func (jsBigInt *jsonBigInt) BigInt() *big.Int {
	bigInt := big.Int(*jsBigInt)
	return &bigInt
}

// UnmarshalJSON implements json.Unmarshaler.
func (jsBigInt *jsonBigInt) UnmarshalJSON(jsonBytes []byte) error {
	var numberString string
	if err := json.Unmarshal(jsonBytes, &numberString); err != nil {
		return errp.WithStack(err)
	}
	bigInt, ok := new(big.Int).SetString(numberString, 10)
	if !ok {
		return errp.Newf("failed to parse %s", numberString)
	}
	*jsBigInt = jsonBigInt(*bigInt)
	return nil
}

type timestamp time.Time

// UnmarshalJSON implements json.Unmarshaler.
func (t *timestamp) UnmarshalJSON(jsonBytes []byte) error {
	var timestampString string
	if err := json.Unmarshal(jsonBytes, &timestampString); err != nil {
		return errp.WithStack(err)
	}
	timestampInt, err := strconv.ParseInt(timestampString, 10, 64)
	if err != nil {
		return errp.WithStack(err)
	}
	*t = timestamp(time.Unix(timestampInt, 0))
	return nil
}

type jsonTransaction struct {
	// We use this to compute the number of confirmations, not the "confirmations" field, as the
	// latter is not present in the API result of txlistinternal (internal transactions).
	BlockNumber jsonBigInt     `json:"blockNumber"`
	GasUsed     jsonBigInt     `json:"gasUsed"`
	GasPrice    jsonBigInt     `json:"gasPrice"`
	Nonce       jsonBigInt     `json:"nonce"`
	Hash        common.Hash    `json:"hash"`
	Timestamp   timestamp      `json:"timeStamp"`
	From        common.Address `json:"from"`
	Failed      string         `json:"isError"`

	// One of them is an empty string / nil, the other is an address.
	ToAsString              string `json:"to"`
	to                      *common.Address
	ContractAddressAsString string `json:"contractAddress"`
	contractAddress         *common.Address

	Value jsonBigInt `json:"value"`
}

// Transaction implemements accounts.Transaction (TODO).
type Transaction struct {
	jsonTransaction jsonTransaction
	txType          accounts.TxType
	blockTipHeight  *big.Int
	// isInternal: true if tx was fetched via `txlistinternal`, false if via `txlist`.
	isInternal bool
	// internal transactions can send to the same receive address multiple times in the same
	// transaction, and they should all show up as separate transactions. They all have the same
	// transaction hash, so we track duplicate IDs via a counter so the internal ID stays unique.
	idIndex int
}

// TransactionData returns the tx data to be shown to the user.
func (tx *Transaction) TransactionData(isERC20 bool) *accounts.TransactionData {
	timestamp := time.Time(tx.jsonTransaction.Timestamp)
	nonce := tx.jsonTransaction.Nonce.BigInt().Uint64()
	return &accounts.TransactionData{
		Fee:                      tx.fee(),
		FeeIsDifferentUnit:       isERC20,
		Timestamp:                &timestamp,
		TxID:                     tx.TxID(),
		InternalID:               tx.internalID(),
		Height:                   int(tx.jsonTransaction.BlockNumber.BigInt().Uint64()),
		NumConfirmations:         tx.numConfirmations(),
		NumConfirmationsComplete: ethtypes.NumConfirmationsComplete,
		Status:                   tx.status(),
		Type:                     tx.txType,
		Amount:                   tx.amount(),
		Addresses:                tx.addresses(),
		Gas:                      tx.jsonTransaction.GasUsed.BigInt().Uint64(),
		Nonce:                    &nonce,
		IsErc20:                  isERC20,
	}
}

// UnmarshalJSON implements json.Unmarshaler.
func (tx *Transaction) UnmarshalJSON(jsonBytes []byte) error {
	if err := json.Unmarshal(jsonBytes, &tx.jsonTransaction); err != nil {
		return errp.WithStack(err)
	}
	if tx.jsonTransaction.ToAsString != "" {
		if !common.IsHexAddress(tx.jsonTransaction.ToAsString) {
			return errp.Newf("eth address expected, got %s", tx.jsonTransaction.ToAsString)
		}
		addr := common.HexToAddress(tx.jsonTransaction.ToAsString)
		tx.jsonTransaction.to = &addr
	}
	if tx.jsonTransaction.ContractAddressAsString != "" {
		if !common.IsHexAddress(tx.jsonTransaction.ContractAddressAsString) {
			return errp.Newf("eth address expected, got %s", tx.jsonTransaction.ContractAddressAsString)
		}
		addr := common.HexToAddress(tx.jsonTransaction.ContractAddressAsString)
		tx.jsonTransaction.contractAddress = &addr
	}
	if tx.jsonTransaction.to == nil && tx.jsonTransaction.contractAddress == nil {
		return errp.New("Need one of: to, contractAddress")
	}
	return nil
}

func (tx *Transaction) fee() *coin.Amount {
	if tx.isInternal {
		// EtherScan always returns 0 for gasUsed and contains no gasPrice for internal txs.
		return nil
	}
	fee := new(big.Int).Mul(tx.jsonTransaction.GasUsed.BigInt(), tx.jsonTransaction.GasPrice.BigInt())
	amount := coin.NewAmount(fee)
	return &amount
}

// TxID returns the transaction ID.
func (tx *Transaction) TxID() string {
	return tx.jsonTransaction.Hash.Hex()
}

func (tx *Transaction) internalID() string {
	id := tx.TxID()
	if tx.isInternal {
		id += fmt.Sprintf("-internal-%d", tx.idIndex)
	}
	return id
}

func (tx *Transaction) numConfirmations() int {
	confs := 0
	txHeight := tx.jsonTransaction.BlockNumber.BigInt().Uint64()
	tipHeight := tx.blockTipHeight.Uint64()
	if tipHeight > 0 {
		confs = int(tipHeight - txHeight + 1)
	}
	return confs
}

func (tx *Transaction) status() accounts.TxStatus {
	if tx.jsonTransaction.Failed == "1" {
		return accounts.TxStatusFailed
	}
	if tx.numConfirmations() >= ethtypes.NumConfirmationsComplete {
		return accounts.TxStatusComplete
	}
	return accounts.TxStatusPending
}

func (tx *Transaction) amount() coin.Amount {
	return coin.NewAmount(tx.jsonTransaction.Value.BigInt())
}

func (tx *Transaction) addresses() []accounts.AddressAndAmount {
	address := ""
	if tx.jsonTransaction.to != nil {
		address = tx.jsonTransaction.to.Hex()
	} else if tx.jsonTransaction.contractAddress != nil {
		address = tx.jsonTransaction.contractAddress.Hex()
	}
	return []accounts.AddressAndAmount{{
		Address: address,
		Amount:  tx.amount(),
	}}
}

// prepareTransactions casts to []accounts.Transactions and sets the transaction type (send,
// receive, send to self) based on the account address.
func prepareTransactions(
	isERC20 bool,
	blockTipHeight *big.Int,
	isInternal bool,
	transactions []*Transaction, address common.Address) ([]*accounts.TransactionData, error) {
	seen := map[string]int{}
	castTransactions := []*accounts.TransactionData{}
	ours := address.Hex()
	for _, transaction := range transactions {
		seenIdx := seen[transaction.TxID()]
		seen[transaction.TxID()] = seenIdx + 1

		from := transaction.jsonTransaction.From.Hex()
		var to string
		switch {
		case transaction.jsonTransaction.to != nil:
			to = transaction.jsonTransaction.to.Hex()
		case transaction.jsonTransaction.contractAddress != nil:
			to = transaction.jsonTransaction.contractAddress.Hex()
		default:
			return nil, errp.New("must have either to address or contract address")
		}
		if ours != from && ours != to {
			return nil, errp.New("transaction does not belong to our account")
		}
		switch {
		case ours == from && ours == to:
			transaction.txType = accounts.TxTypeSendSelf
		case ours == from:
			transaction.txType = accounts.TxTypeSend
		default:
			transaction.txType = accounts.TxTypeReceive
		}
		transaction.blockTipHeight = blockTipHeight
		transaction.isInternal = isInternal
		transaction.idIndex = seenIdx
		castTransactions = append(castTransactions, transaction.TransactionData(isERC20))
	}
	return castTransactions, nil
}

// Transactions queries EtherScan for transactions for the given account, until endBlock.
// Provide erc20Token to filter for those. If nil, standard etheruem transactions will be fetched.
func (etherScan *EtherScan) Transactions(
	blockTipHeight *big.Int,
	address common.Address, endBlock *big.Int, erc20Token *erc20.Token) (
	[]*accounts.TransactionData, error) {
	params := url.Values{}
	params.Set("module", "account")
	if erc20Token != nil {
		params.Set("action", "tokentx")
		params.Set("contractaddress", erc20Token.ContractAddress().Hex())
	} else {
		params.Set("action", "txlist")
	}
	params.Set("startblock", "0")
	params.Set("tag", "latest")
	params.Set("sort", "desc") // desc by block number

	params.Set("endblock", endBlock.Text(10))
	params.Set("address", address.Hex())

	result := struct {
		Result []*Transaction
	}{}
	if err := etherScan.call(context.TODO(), params, &result); err != nil {
		return nil, err
	}
	isERC20 := erc20Token != nil
	transactionsNormal, err := prepareTransactions(isERC20, blockTipHeight, false, result.Result, address)
	if err != nil {
		return nil, err
	}
	var transactionsInternal []*accounts.TransactionData
	if erc20Token == nil {
		// Also show internal transactions.
		params.Set("action", "txlistinternal")
		resultInternal := struct {
			Result []*Transaction
		}{}
		if err := etherScan.call(context.TODO(), params, &resultInternal); err != nil {
			return nil, err
		}
		var err error
		transactionsInternal, err = prepareTransactions(
			isERC20, blockTipHeight, true, resultInternal.Result, address)
		if err != nil {
			return nil, err
		}
	}
	return append(transactionsNormal, transactionsInternal...), nil
}

func tokenTransactionDedupKey(tx *Transaction) string {
	contractAddress := tx.jsonTransaction.ContractAddressAsString
	if tx.jsonTransaction.contractAddress != nil {
		contractAddress = tx.jsonTransaction.contractAddress.Hex()
	}
	blockNumber := tx.jsonTransaction.BlockNumber.BigInt()
	gasUsed := tx.jsonTransaction.GasUsed.BigInt()
	gasPrice := tx.jsonTransaction.GasPrice.BigInt()
	nonce := tx.jsonTransaction.Nonce.BigInt()
	value := tx.jsonTransaction.Value.BigInt()
	timestamp := time.Time(tx.jsonTransaction.Timestamp).Unix()
	to := ""
	if tx.jsonTransaction.to != nil {
		to = tx.jsonTransaction.to.Hex()
	}
	from := tx.jsonTransaction.From.Hex()
	return fmt.Sprintf(
		"%s-%s-%s-%s-%s-%s-%s-%s-%s-%d-%s",
		tx.TxID(),
		contractAddress,
		from,
		to,
		blockNumber.Text(10),
		nonce.Text(10),
		gasUsed.Text(10),
		gasPrice.Text(10),
		value.Text(10),
		timestamp,
		tx.jsonTransaction.Failed,
	)
}

// TokenTransactionsByContract queries EtherScan for all token transfers for the given account,
// grouped by token contract address. It uses the tokentx endpoint without a contract address
// filter. If the result size hits the 10k limit, it paginates by setting endBlock to the last
// returned transaction's block number while de-duplicating overlapping results.
func (etherScan *EtherScan) TokenTransactionsByContract(
	blockTipHeight *big.Int,
	address common.Address, endBlock *big.Int) (map[common.Address][]*accounts.TransactionData, error) {
	params := url.Values{}
	params.Set("module", "account")
	params.Set("action", "tokentx")
	params.Set("startblock", "0")
	params.Set("tag", "latest")
	params.Set("sort", "desc") // desc by block number
	params.Set("address", address.Hex())

	endBlockCursor := new(big.Int).Set(endBlock)
	// Etherscan pagination can repeat items at page boundaries (same endblock, desc order).
	// We dedup by counting occurrences of a stable key across pages and, on each new page,
	// skipping only as many occurrences as we already emitted. This avoids collapsing
	// multiple identical logs from the same transaction within a single page, which we
	// cannot distinguish further because Etherscan does not return a logIndex.
	seenCounts := map[string]int{}
	grouped := map[common.Address][]*Transaction{}
	for {
		params.Set("endblock", endBlockCursor.Text(10))
		result := struct {
			Result []*Transaction
		}{}
		if err := etherScan.call(context.TODO(), params, &result); err != nil {
			return nil, err
		}
		if len(result.Result) == 0 {
			break
		}

		newCount := 0
		consumed := map[string]int{}   // per page: how many previously-emitted occurrences we've skipped per key
		pageCounts := map[string]int{} // per page: how many new occurrences we accepted per key
		for _, transaction := range result.Result {
			key := tokenTransactionDedupKey(transaction)
			if seenCounts[key] > consumed[key] {
				consumed[key]++
				continue
			}
			pageCounts[key]++
			newCount++
			if transaction.jsonTransaction.contractAddress == nil {
				return nil, errp.New("token tx missing contract address")
			}
			contractAddress := *transaction.jsonTransaction.contractAddress
			grouped[contractAddress] = append(grouped[contractAddress], transaction)
		}
		for key, count := range pageCounts {
			seenCounts[key] += count
		}

		if len(result.Result) < maxTokenTransactionsPerQuery {
			break
		}
		if newCount == 0 {
			// Avoid an infinite loop if we are not making progress.
			break
		}
		lastTx := result.Result[len(result.Result)-1]
		endBlockCursor = lastTx.jsonTransaction.BlockNumber.BigInt()
	}

	byContract := map[common.Address][]*accounts.TransactionData{}
	for contractAddress, transactions := range grouped {
		castTransactions, err := prepareTransactions(true, blockTipHeight, false, transactions, address)
		if err != nil {
			return nil, err
		}
		byContract[contractAddress] = castTransactions
	}
	return byContract, nil
}

// ----- RPC node proxy methods follow

func (etherScan *EtherScan) rpcCall(ctx context.Context, params url.Values, result interface{}) error {
	params.Set("module", "proxy")

	var wrapped struct {
		Status  string              `json:"status"`
		JSONRPC string              `json:"jsonrpc"`
		ID      int                 `json:"id"`
		Error   *rpcclient.RPCError `json:"error"`
		Result  json.RawMessage     `json:"result"`
	}
	method := http.MethodGet
	// A broadcast must not be retried as an idempotent GET after an ambiguous transport failure.
	if params.Get("action") == "eth_sendRawTransaction" || etherScan.shouldPostRPC(params) {
		method = http.MethodPost
	}
	if err := etherScan.callWithMethod(ctx, method, params, &wrapped); err != nil {
		return err
	}
	if wrapped.Status == "0" {
		var message string
		if err := json.Unmarshal(wrapped.Result, &message); err != nil {
			return errp.Newf("unexpected response from EtherScan: %s", string(wrapped.Result))
		}
		// Other status-0 errors include timeouts and do not prove rejection.
		if strings.HasPrefix(message, "Max rate limit reached") || message == "Invalid API Key" {
			return errp.WithMessage(rpcclient.ErrRequestRejected, message)
		}
		return errp.New(message)
	}
	if wrapped.Error != nil {
		return errp.WithStack(*wrapped.Error)
	}
	if wrapped.Result == nil {
		return errp.New("expected result")
	}
	if err := json.Unmarshal(wrapped.Result, result); err != nil {
		return errp.Newf("unexpected response from EtherScan: %s", string(wrapped.Result))
	}
	return nil
}

// TransactionReceiptWithBlockNumber implements rpc.Interface.
func (etherScan *EtherScan) TransactionReceiptWithBlockNumber(
	ctx context.Context, hash common.Hash) (*types.Receipt, error) {
	params := url.Values{}
	params.Set("action", "eth_getTransactionReceipt")
	params.Set("txhash", hash.Hex())
	var result *types.Receipt
	if err := etherScan.rpcCall(ctx, params, &result); err != nil {
		return nil, err
	}
	return result, nil
}

// TransactionByHash implements rpc.Interface.
func (etherScan *EtherScan) TransactionByHash(
	ctx context.Context, hash common.Hash) (*types.Transaction, bool, error) {
	params := url.Values{}
	params.Set("action", "eth_getTransactionByHash")
	params.Set("txhash", hash.Hex())
	var result *rpcclient.RPCTransaction
	if err := etherScan.rpcCall(ctx, params, &result); err != nil {
		return nil, false, err
	}
	if result == nil {
		return nil, false, ethereum.NotFound
	}
	if result.Hash() != hash {
		return nil, false, errp.New("unexpected transaction hash from EtherScan")
	}
	return &result.Transaction, result.BlockNumber == nil, nil
}

// BlockNumber implements rpc.Interface.
func (etherScan *EtherScan) BlockNumber(ctx context.Context) (*big.Int, error) {
	params := url.Values{}
	params.Set("action", "eth_getBlockByNumber")
	params.Set("tag", "latest")
	params.Set("boolean", "false")
	var header *types.Header
	if err := etherScan.rpcCall(ctx, params, &header); err != nil {
		return nil, err
	}
	if header == nil || header.Number == nil {
		return nil, errp.New("expected block header")
	}
	return header.Number, nil
}

// Balance implements rpc.Interface.
func (etherScan *EtherScan) Balance(ctx context.Context, account common.Address, blockNumber *big.Int) (*big.Int, error) {
	var result struct {
		Status  string
		Message string
		Result  string
	}

	params := url.Values{}
	params.Set("module", "account")
	params.Set("action", "balance")
	params.Set("address", account.Hex())
	params.Set("tag", hexutil.EncodeBig(blockNumber))
	if err := etherScan.call(ctx, params, &result); err != nil {
		return nil, err
	}
	if result.Status != "1" {
		return nil, errp.New("unexpected response from EtherScan")
	}
	balance, ok := new(big.Int).SetString(result.Result, 10)
	if !ok {
		return nil, errp.New("unexpected response from EtherScan")
	}
	return balance, nil
}

func (etherScan *EtherScan) callNonNegativeInt(
	ctx context.Context, params url.Values, resultName string,
) (*big.Int, error) {
	var result struct {
		Status string
		Result string
	}
	if err := etherScan.call(ctx, params, &result); err != nil {
		return nil, err
	}
	if result.Status != "1" {
		return nil, errp.Newf("could not get %s: %s", resultName, result.Result)
	}
	value, ok := new(big.Int).SetString(result.Result, 10)
	if !ok || value.Sign() < 0 {
		return nil, errp.Newf("unexpected %s from EtherScan", resultName)
	}
	return value, nil
}

// HistoricalBalanceAt returns the native or ERC20 token balance for the latest
// block whose timestamp does not exceed the requested time.
// A nil erc20Token selects the native balance.
func (etherScan *EtherScan) HistoricalBalanceAt(
	ctx context.Context, account common.Address, at time.Time, erc20Token *erc20.Token,
) (*big.Int, error) {
	if etherScan.chainId == "1" && at.Unix() < mainnetLaunchTimestamp {
		return big.NewInt(0), nil
	}

	params := url.Values{
		"module":    {"block"},
		"action":    {"getblocknobytime"},
		"timestamp": {strconv.FormatInt(at.Unix(), 10)},
		"closest":   {"before"},
	}
	blockNumber, err := etherScan.callNonNegativeInt(ctx, params, "snapshot block")
	if err != nil {
		return nil, err
	}

	params = url.Values{
		"module":  {"account"},
		"action":  {"balancehistory"},
		"address": {account.Hex()},
		"blockno": {blockNumber.String()},
	}
	if erc20Token != nil {
		params.Set("action", "tokenbalancehistory")
		params.Set("contractaddress", erc20Token.ContractAddress().Hex())
	}
	return etherScan.callNonNegativeInt(ctx, params, "snapshot balance")
}

// Balances returns balances at the specified block, or the latest if nil, for multiple addresses.
func (etherScan *EtherScan) Balances(ctx context.Context, accounts []common.Address, blockNumber *big.Int) (map[common.Address]*big.Int, error) {
	if len(accounts) == 0 {
		return nil, nil
	}

	params := url.Values{}
	params.Set("module", "account")
	params.Set("action", "balancemulti")
	if blockNumber == nil {
		params.Set("tag", "latest")
	} else {
		params.Set("tag", hexutil.EncodeBig(blockNumber))
	}

	balances := make(map[common.Address]*big.Int)

	type balancesResult struct {
		Status  string
		Message string
		Result  []struct {
			Account string     `json:"account"`
			Balance jsonBigInt `json:"balance"`
		} `json:"result"`
	}

	for addressesChunk := range slices.Chunk(accounts, maxAddressesForBalances) {

		addresses := make([]string, len(addressesChunk))
		for i, account := range addressesChunk {
			addresses[i] = account.Hex()
		}

		params.Set("address", strings.Join(addresses, ","))

		result := balancesResult{}
		if err := etherScan.call(ctx, params, &result); err != nil {
			return nil, err
		}
		if result.Status != "1" {
			return nil, errp.New("unexpected response from EtherScan")
		}

		for _, item := range result.Result {
			account := common.HexToAddress(item.Account)
			balance := item.Balance.BigInt()
			balances[account] = balance
		}
	}
	return balances, nil
}

// ERC20Balance implements rpc.Interface.
func (etherScan *EtherScan) ERC20Balance(account common.Address, erc20Token *erc20.Token, blockNumber *big.Int) (*big.Int, error) {
	parsed, err := erc20.IERC20MetaData.GetAbi()
	if err != nil {
		return nil, err
	}
	data, err := parsed.Pack("balanceOf", account)
	if err != nil {
		return nil, err
	}
	contract := erc20Token.ContractAddress()
	result, err := etherScan.CallContract(context.TODO(), ethereum.CallMsg{To: &contract, Data: data}, blockNumber)
	if err != nil {
		return nil, err
	}
	values, err := parsed.Unpack("balanceOf", result)
	if err != nil {
		return nil, err
	}
	return values[0].(*big.Int), nil
}

// BalancesSnapshot reads the latest block number, the native balances of addresses and the ERC20
// balances of tokenHolders ({token contract, holder} pairs) in a single Multicall3 call, so all
// balances belong to the returned block. Balances that could not be read are omitted.
func (etherScan *EtherScan) BalancesSnapshot(
	ctx context.Context,
	addresses []common.Address,
	tokenHolders [][2]common.Address,
) (*big.Int, map[common.Address]*big.Int, map[[2]common.Address]*big.Int, error) {
	parsed, err := abi.JSON(strings.NewReader(balancesSnapshotABI))
	if err != nil {
		return nil, nil, nil, errp.WithStack(err)
	}
	erc20ABI, err := erc20.IERC20MetaData.GetAbi()
	if err != nil {
		return nil, nil, nil, errp.WithStack(err)
	}
	type call struct {
		Target   common.Address
		CallData []byte
	}
	multicall3 := common.HexToAddress(multicall3Address)
	calls := make([]call, 0, len(addresses)+len(tokenHolders))
	for _, address := range addresses {
		data, err := parsed.Pack("getEthBalance", address)
		if err != nil {
			return nil, nil, nil, errp.WithStack(err)
		}
		calls = append(calls, call{Target: multicall3, CallData: data})
	}
	for _, tokenHolder := range tokenHolders {
		data, err := erc20ABI.Pack("balanceOf", tokenHolder[1])
		if err != nil {
			return nil, nil, nil, errp.WithStack(err)
		}
		calls = append(calls, call{Target: tokenHolder[0], CallData: data})
	}

	data, err := parsed.Pack("tryBlockAndAggregate", false, calls)
	if err != nil {
		return nil, nil, nil, errp.WithStack(err)
	}
	result, err := etherScan.CallContract(ctx, ethereum.CallMsg{To: &multicall3, Data: data}, nil)
	if err != nil {
		return nil, nil, nil, err
	}
	var snapshot struct {
		BlockNumber *big.Int
		BlockHash   [32]byte
		ReturnData  []struct {
			Success    bool
			ReturnData []byte
		}
	}
	if err := parsed.UnpackIntoInterface(&snapshot, "tryBlockAndAggregate", result); err != nil {
		return nil, nil, nil, errp.WithStack(err)
	}
	if len(snapshot.ReturnData) != len(calls) {
		return nil, nil, nil, errp.New("unexpected multicall result length")
	}
	uint256Result := func(index int) *big.Int {
		returned := snapshot.ReturnData[index]
		if !returned.Success || len(returned.ReturnData) != 32 {
			return nil
		}
		return new(big.Int).SetBytes(returned.ReturnData)
	}

	balances := make(map[common.Address]*big.Int, len(addresses))
	for i, address := range addresses {
		if balance := uint256Result(i); balance != nil {
			balances[address] = balance
		}
	}
	tokenBalances := make(map[[2]common.Address]*big.Int, len(tokenHolders))
	for i, tokenHolder := range tokenHolders {
		if balance := uint256Result(len(addresses) + i); balance != nil {
			tokenBalances[tokenHolder] = balance
		}
	}
	return snapshot.BlockNumber, balances, tokenBalances, nil
}

// CallContract implements rpc.Interface.
func (etherScan *EtherScan) CallContract(ctx context.Context, msg ethereum.CallMsg, blockNumber *big.Int) ([]byte, error) {
	params := url.Values{}
	params.Set("action", "eth_call")
	callMsgParams(&params, msg)
	if blockNumber == nil {
		params.Set("tag", "latest")
	} else {
		params.Set("tag", hexutil.EncodeBig(blockNumber))
	}
	var result hexutil.Bytes
	if err := etherScan.rpcCall(ctx, params, &result); err != nil {
		return nil, err
	}
	return result, nil
}

func callMsgParams(params *url.Values, msg ethereum.CallMsg) {
	params.Set("from", msg.From.Hex())
	params.Set("to", msg.To.Hex())
	if msg.Data != nil {
		params.Set("data", hexutil.Bytes(msg.Data).String())
	}
	if msg.Value != nil {
		params.Set("value", (*hexutil.Big)(msg.Value).String())
	}
	if msg.Gas != 0 {
		panic("not implemented")
	}
	if msg.GasPrice != nil {
		params.Set("gasPrice", (*hexutil.Big)(msg.GasPrice).String())
	}
}

// EstimateGas implements rpc.Interface.
func (etherScan *EtherScan) EstimateGas(ctx context.Context, msg ethereum.CallMsg) (uint64, error) {
	params := url.Values{}
	params.Set("action", "eth_estimateGas")
	callMsgParams(&params, msg)

	var result hexutil.Uint64
	if err := etherScan.rpcCall(ctx, params, &result); err != nil {
		return 0, err
	}
	return uint64(result), nil
}

// PendingNonceAt implements rpc.Interface.
func (etherScan *EtherScan) PendingNonceAt(ctx context.Context, account common.Address) (uint64, error) {
	return etherScan.nonceAt(ctx, account, "pending")
}

// NonceAt returns the confirmed account nonce at the given block.
func (etherScan *EtherScan) NonceAt(ctx context.Context, account common.Address, blockNumber *big.Int) (uint64, error) {
	return etherScan.nonceAt(ctx, account, hexutil.EncodeBig(blockNumber))
}

func (etherScan *EtherScan) nonceAt(ctx context.Context, account common.Address, tag string) (uint64, error) {
	params := url.Values{}
	params.Set("action", "eth_getTransactionCount")
	params.Set("address", account.Hex())
	params.Set("tag", tag)
	var result hexutil.Uint64
	if err := etherScan.rpcCall(ctx, params, &result); err != nil {
		return 0, err
	}
	return uint64(result), nil
}

// SendTransaction implements rpc.Interface.
func (etherScan *EtherScan) SendTransaction(ctx context.Context, tx *types.Transaction) error {
	encodedTx, err := tx.MarshalBinary() // canonical RLP encoding, works for legacy and EIP-1559 txs
	if err != nil {
		return errp.WithStack(err)
	}

	params := url.Values{}
	params.Set("action", "eth_sendRawTransaction")
	params.Set("hex", hexutil.Encode(encodedTx))
	var hash common.Hash
	if err := etherScan.rpcCall(ctx, params, &hash); err != nil {
		return err
	}
	if hash != tx.Hash() {
		return errp.New("unexpected transaction hash from EtherScan")
	}
	return nil
}

// SuggestGasPrice implements rpc.Interface.
func (etherScan *EtherScan) SuggestGasPrice(ctx context.Context) (*big.Int, error) {
	params := url.Values{}
	params.Set("action", "eth_gasPrice")
	var result hexutil.Big
	if err := etherScan.rpcCall(ctx, params, &result); err != nil {
		return nil, err
	}
	return (*big.Int)(&result), nil
}

// SuggestGasTipCap implements rpc.Interface.
func (etherScan *EtherScan) SuggestGasTipCap(ctx context.Context) (*big.Int, error) {
	return nil, errp.New("not implemented")
}

// FeeTargets returns three priorities with fee targets estimated by Etherscan
// https://docs.etherscan.io/api-reference/endpoint/gasoracle
// FeeTargets implements rpc.Interface.
// Note: This is not a true RPC but a custom Etherscan API call which implements their own fee estimation.
func (etherScan *EtherScan) FeeTargets(ctx context.Context) ([]*ethtypes.FeeTarget, error) {
	var result struct {
		// Values are decimal Gwei.
		Result struct {
			High    string `json:"FastGasPrice"`
			Normal  string `json:"ProposeGasPrice"`
			Low     string `json:"SafeGasPrice"`
			BaseFee string `json:"suggestBaseFee"`
		} `json:"result"`
	}
	params := url.Values{}
	params.Set("module", "gastracker")
	params.Set("action", "gasoracle")
	if err := etherScan.call(ctx, params, &result); err != nil {
		return nil, err
	}
	parseGwei := func(value string) (*big.Int, error) {
		amount, err := coin.NewAmountFromString(value, big.NewInt(1e9))
		if err != nil {
			return nil, err
		}
		wei := amount.BigInt()
		if wei.Sign() < 0 {
			return nil, errp.New("gas price must be non-negative")
		}
		return wei, nil
	}
	highFeeCap, err := parseGwei(result.Result.High)
	if err != nil {
		return nil, err
	}

	normalFeeCap, err := parseGwei(result.Result.Normal)
	if err != nil {
		return nil, err
	}

	lowFeeCap, err := parseGwei(result.Result.Low)
	if err != nil {
		return nil, err
	}

	baseFeeWei, err := parseGwei(result.Result.BaseFee)
	if err != nil {
		return nil, err
	}
	for _, feeCap := range []*big.Int{highFeeCap, normalFeeCap, lowFeeCap} {
		if feeCap.Sign() == 0 || feeCap.Cmp(baseFeeWei) < 0 {
			return nil, errp.New("gas fee cap must be positive and cover the base fee")
		}
		if feeCap.Cmp(baseFeeWei) == 0 {
			// Keep a positive tip for account validation and nodes that reject zero-tip transactions.
			feeCap.Add(feeCap, big.NewInt(1))
		}
	}

	return []*ethtypes.FeeTarget{
		{
			TargetCode: accounts.FeeTargetCodeHigh,
			GasFeeCap:  highFeeCap,
			GasTipCap:  new(big.Int).Sub(highFeeCap, baseFeeWei),
		},
		{
			TargetCode: accounts.FeeTargetCodeNormal,
			GasFeeCap:  normalFeeCap,
			GasTipCap:  new(big.Int).Sub(normalFeeCap, baseFeeWei),
		},
		{
			TargetCode: accounts.FeeTargetCodeLow,
			GasFeeCap:  lowFeeCap,
			GasTipCap:  new(big.Int).Sub(lowFeeCap, baseFeeWei),
		},
	}, nil
}
