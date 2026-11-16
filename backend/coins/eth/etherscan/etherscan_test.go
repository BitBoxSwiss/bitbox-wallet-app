// SPDX-License-Identifier: Apache-2.0

package etherscan

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/eth/erc20"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/eth/rpcclient"
	ethereum "github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/stretchr/testify/require"
	"golang.org/x/time/rate"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func makeTokenTx(hash, blockNumber string, from, to, contract common.Address) map[string]string {
	return map[string]string{
		"blockNumber":     blockNumber,
		"timeStamp":       "1700000000",
		"hash":            hash,
		"nonce":           "1",
		"from":            from.Hex(),
		"to":              to.Hex(),
		"contractAddress": contract.Hex(),
		"value":           "1",
		"gasPrice":        "1",
		"gasUsed":         "1",
		"isError":         "0",
	}
}

func newTestEtherScan(handler func(*http.Request) *http.Response) *EtherScan {
	etherScan := NewEtherScan("1", &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return handler(req), nil
		}),
	}, rate.NewLimiter(rate.Inf, 1))
	etherScan.url = "https://example.test/v2/api"
	etherScan.historicalBalanceLimiter = rate.NewLimiter(rate.Inf, 1)
	return etherScan
}

func jsonRPCResponse(t *testing.T, body string) *http.Response {
	t.Helper()
	return &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(bytes.NewReader([]byte(body))),
		Header:     make(http.Header),
	}
}

func formValues(t *testing.T, req *http.Request) url.Values {
	t.Helper()
	switch req.Method {
	case http.MethodGet:
		return req.URL.Query()
	case http.MethodPost:
		require.NoError(t, req.ParseForm())
		return req.PostForm
	default:
		t.Fatalf("unexpected method: %s", req.Method)
		return nil
	}
}

// TestRequestTimeout checks that a stalled HTTP response reaches the request deadline in fake time.
func TestRequestTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client := NewEtherScan("1", &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				<-req.Context().Done()
				return nil, req.Context().Err()
			}),
		}, rate.NewLimiter(rate.Inf, 1))
		start := time.Now()
		_, err := client.BlockNumber(t.Context())
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.Equal(t, 30*time.Second, time.Since(start))
	})
}

func TestReconciliationRPCResponses(t *testing.T) {
	for _, body := range []string{
		`{"jsonrpc":"2.0","id":1,"result":null}`,
		`{"jsonrpc":"2.0","id":1}`,
		`{"jsonrpc":"2.0","id":1,"error":{"message":"unavailable"}}`,
	} {
		t.Run(body, func(t *testing.T) {
			client := newTestEtherScan(func(*http.Request) *http.Response { return jsonRPCResponse(t, body) })
			receipt, receiptErr := client.TransactionReceiptWithBlockNumber(context.Background(), common.Hash{})
			tx, _, txErr := client.TransactionByHash(context.Background(), common.Hash{})
			require.Nil(t, receipt)
			require.Nil(t, tx)
			if strings.Contains(body, `"result":null`) {
				require.NoError(t, receiptErr)
				require.ErrorIs(t, txErr, ethereum.NotFound)
			} else {
				require.Error(t, receiptErr)
				require.Error(t, txErr)
				require.NotErrorIs(t, txErr, ethereum.NotFound)
			}
		})
	}
	client := newTestEtherScan(func(req *http.Request) *http.Response {
		require.Equal(t, "eth_getTransactionCount", req.URL.Query().Get("action"))
		require.Equal(t, "0x64", req.URL.Query().Get("tag"))
		return jsonRPCResponse(t, `{"jsonrpc":"2.0","id":1,"result":"0x9"}`)
	})
	nonce, err := client.NonceAt(context.Background(), common.Address{}, big.NewInt(100))
	require.NoError(t, err)
	require.Equal(t, uint64(9), nonce)
	receiptJSON, err := json.Marshal(&types.Receipt{
		BlockNumber: big.NewInt(100), Status: types.ReceiptStatusSuccessful,
		GasUsed: 21000, Logs: []*types.Log{},
	})
	require.NoError(t, err)
	client = newTestEtherScan(func(*http.Request) *http.Response {
		return jsonRPCResponse(t, fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"result":%s}`, receiptJSON))
	})
	receipt, err := client.TransactionReceiptWithBlockNumber(context.Background(), common.Hash{})
	require.NoError(t, err)
	require.Equal(t, big.NewInt(100), receipt.BlockNumber)
	require.Equal(t, uint64(21000), receipt.GasUsed)
}

func TestRPCProxyUsesGETForSmallEstimateGasRequest(t *testing.T) {
	to := common.HexToAddress("0x0000000000000000000000000000000000000001")
	etherScan := newTestEtherScan(func(req *http.Request) *http.Response {
		require.Equal(t, http.MethodGet, req.Method)
		params := formValues(t, req)
		require.Equal(t, "1", params.Get("chainId"))
		require.Equal(t, "proxy", params.Get("module"))
		require.Equal(t, "eth_estimateGas", params.Get("action"))
		require.Equal(t, to.Hex(), params.Get("to"))
		return jsonRPCResponse(t, `{"jsonrpc":"2.0","id":1,"result":"0x5208"}`)
	})

	gas, err := etherScan.EstimateGas(context.Background(), ethereum.CallMsg{
		To: &to,
	})
	require.NoError(t, err)
	require.Equal(t, uint64(21000), gas)
}

// Large estimates must keep chain selection in the URL and calldata in the POST body.
func TestRPCProxyUsesPOSTForLargeEstimateGasRequest(t *testing.T) {
	to := common.HexToAddress("0x0000000000000000000000000000000000000001")
	data := bytes.Repeat([]byte{0xab}, 3000)
	for _, chainID := range []string{"1", "11155111"} {
		t.Run(chainID, func(t *testing.T) {
			etherScan := newTestEtherScan(func(req *http.Request) *http.Response {
				require.Equal(t, http.MethodPost, req.Method)
				require.Equal(t, "application/x-www-form-urlencoded", req.Header.Get("Content-Type"))
				require.Equal(t, url.Values{"chainId": {chainID}}, req.URL.Query())
				params := formValues(t, req)
				require.Equal(t, "proxy", params.Get("module"))
				require.Equal(t, "eth_estimateGas", params.Get("action"))
				require.Equal(t, to.Hex(), params.Get("to"))
				require.Equal(t, hexutil.Encode(data), params.Get("data"))
				return jsonRPCResponse(t, `{"jsonrpc":"2.0","id":1,"result":"0x5208"}`)
			})
			etherScan.chainId = chainID

			gas, err := etherScan.EstimateGas(t.Context(), ethereum.CallMsg{
				To:   &to,
				Data: data,
			})
			require.NoError(t, err)
			require.Equal(t, uint64(21000), gas)
		})
	}
}

// Broadcasts must route to the selected chain via the URL, including Sepolia, while
// preserving the exact transaction bytes in the POST body for small and large payloads.
func TestRPCProxyUsesPOSTForSendTransactionRequest(t *testing.T) {
	to := common.HexToAddress("0x0000000000000000000000000000000000000001")
	for _, chainID := range []string{"1", "11155111"} {
		for _, dataSize := range []int{0, 3000} {
			t.Run(fmt.Sprintf("%s/dataSize=%d", chainID, dataSize), func(t *testing.T) {
				tx := types.NewTx(&types.LegacyTx{
					Nonce:    1,
					GasPrice: big.NewInt(1),
					Gas:      100000,
					To:       &to,
					Value:    big.NewInt(0),
					Data:     bytes.Repeat([]byte{0xab}, dataSize),
				})
				encodedTx, err := tx.MarshalBinary()
				require.NoError(t, err)
				etherScan := newTestEtherScan(func(req *http.Request) *http.Response {
					require.Equal(t, http.MethodPost, req.Method)
					require.Equal(t, "application/x-www-form-urlencoded", req.Header.Get("Content-Type"))
					require.Equal(t, url.Values{"chainId": {chainID}}, req.URL.Query())
					params := formValues(t, req)
					require.Equal(t, "proxy", params.Get("module"))
					require.Equal(t, "eth_sendRawTransaction", params.Get("action"))
					require.Equal(t, hexutil.Encode(encodedTx), params.Get("hex"))
					return jsonRPCResponse(t, fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"result":%q}`, tx.Hash().Hex()))
				})
				etherScan.chainId = chainID
				require.NoError(t, etherScan.SendTransaction(t.Context(), tx))
			})
		}
	}
}

func TestTokenTransactionsByContractPaginationDedup(t *testing.T) {
	// Arrange: construct deterministic addresses and a duplicate tx hash.
	address := common.HexToAddress("0x0000000000000000000000000000000000000001")
	to := common.HexToAddress("0x0000000000000000000000000000000000000002")
	contract := common.HexToAddress("0x0000000000000000000000000000000000000003")

	dupHash := fmt.Sprintf("0x%064x", 1)
	// Page 1 mimics a full Etherscan page (maxTokenTransactionsPerQuery entries),
	// including a duplicate hash and a last entry that sets the next page boundary.
	page1 := make([]map[string]string, 0, maxTokenTransactionsPerQuery)
	page1 = append(
		page1,
		makeTokenTx(dupHash, "500", address, to, contract),
		makeTokenTx(dupHash, "500", address, to, contract),
	)
	for i := 0; len(page1) < maxTokenTransactionsPerQuery; i++ {
		hash := fmt.Sprintf("0x%064x", i+2)
		page1 = append(page1, makeTokenTx(hash, "600", address, to, contract))
	}
	page1[len(page1)-1]["blockNumber"] = "500"

	// Page 2 includes the duplicate again and one older tx to ensure pagination
	// continues and deduplication is exercised across pages.
	page2 := []map[string]string{
		makeTokenTx(dupHash, "500", address, to, contract),
		makeTokenTx(dupHash, "500", address, to, contract),
		makeTokenTx(fmt.Sprintf("0x%064x", 999999), "499", address, to, contract),
	}

	// Map endblock query parameter -> mocked response body.
	responses := map[string][]map[string]string{
		"9999": page1,
		"500":  page2,
	}

	// Stub HTTP client so the test runs without real network calls.
	client := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			endBlock := req.URL.Query().Get("endblock")
			result, ok := responses[endBlock]
			if !ok {
				result = []map[string]string{}
			}
			body, err := json.Marshal(struct {
				Result []map[string]string `json:"result"`
			}{
				Result: result,
			})
			require.NoError(t, err)
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(bytes.NewReader(body)),
				Header:     make(http.Header),
			}, nil
		}),
	}

	// Act: call the pagination code starting at endblock 9999.
	etherScan := NewEtherScan("1", client, rate.NewLimiter(rate.Inf, 1))
	result, err := etherScan.TokenTransactionsByContract(
		big.NewInt(10000),
		address,
		big.NewInt(9999),
	)
	require.NoError(t, err)

	// Assert: all unique txs are returned and the duplicate appears only twice.
	transactions := result[contract]
	require.Len(t, transactions, maxTokenTransactionsPerQuery+1)

	dupCount := 0
	for _, tx := range transactions {
		if tx.TxID == dupHash {
			dupCount++
		}
	}
	require.Equal(t, 2, dupCount)
}

func TestBalancesAtBlock(t *testing.T) {
	address := common.Address{19: 2}
	client := newTestEtherScan(func(req *http.Request) *http.Response {
		params := req.URL.Query()
		require.Equal(t, "balancemulti", params.Get("action"))
		require.Equal(t, "0x64", params.Get("tag"))
		require.Equal(t, address.Hex(), params.Get("address"))
		return jsonRPCResponse(t, `{"status":"1","result":[{"account":"`+address.Hex()+`","balance":"20000"}]}`)
	})
	balances, err := client.Balances(context.Background(), []common.Address{address}, big.NewInt(100))
	require.NoError(t, err)
	require.Equal(t, big.NewInt(20000), balances[address])

	client = newTestEtherScan(func(req *http.Request) *http.Response {
		params := req.URL.Query()
		require.Equal(t, "balance", params.Get("action"))
		require.Equal(t, address.Hex(), params.Get("address"))
		require.Equal(t, "0x64", params.Get("tag"))
		return jsonRPCResponse(t, `{"status":"1","result":"20000"}`)
	})
	balance, err := client.Balance(context.Background(), address, big.NewInt(100))
	require.NoError(t, err)
	require.Equal(t, big.NewInt(20000), balance)

	token := erc20.NewToken("0x0000000000000000000000000000000000000001", 6)
	client = newTestEtherScan(func(req *http.Request) *http.Response {
		params := req.URL.Query()
		require.Equal(t, "eth_call", params.Get("action"))
		require.Equal(t, token.ContractAddress().Hex(), params.Get("to"))
		require.Equal(t, "0x70a082310000000000000000000000000000000000000000000000000000000000000002", params.Get("data"))
		require.Equal(t, "0x64", params.Get("tag"))
		return jsonRPCResponse(t, `{"jsonrpc":"2.0","result":"0x0000000000000000000000000000000000000000000000000000000000004e20"}`)
	})
	balance, err = client.ERC20Balance(address, token, big.NewInt(100))
	require.NoError(t, err)
	require.Equal(t, big.NewInt(20000), balance)

	client = newTestEtherScan(func(*http.Request) *http.Response {
		return jsonRPCResponse(t, `{"jsonrpc":"2.0","result":"0x"}`)
	})
	_, err = client.ERC20Balance(address, token, big.NewInt(100))
	require.Error(t, err)
}

func TestTransactionByHashRejectsOtherTransaction(t *testing.T) {
	tx := types.NewTransaction(0, common.Address{1}, big.NewInt(1), 21000, big.NewInt(1), nil)
	txJSON, err := tx.MarshalJSON()
	require.NoError(t, err)
	client := newTestEtherScan(func(*http.Request) *http.Response {
		return jsonRPCResponse(t, fmt.Sprintf(`{"jsonrpc":"2.0","result":%s}`, txJSON))
	})

	found, _, err := client.TransactionByHash(t.Context(), tx.Hash())
	require.NoError(t, err)
	require.Equal(t, tx.Hash(), found.Hash())

	found, _, err = client.TransactionByHash(t.Context(), common.Hash{1})
	require.Error(t, err)
	require.NotErrorIs(t, err, ethereum.NotFound)
	require.Nil(t, found)
}

// BalancesSnapshot reads the block number and all native and ERC20 balances in one Multicall3
// eth_call at latest. Sub-calls that failed, returned no data, or returned anything but a 32-byte
// uint256 are omitted, and the remaining balances stay mapped to their holders.
func TestBalancesSnapshot(t *testing.T) {
	multicall3 := common.HexToAddress("0xcA11bde05977b3631167028862bE2a173976CA11")
	token := common.Address{19: 0xa}
	holder1, holder2, holder3, holder4 := common.Address{19: 1}, common.Address{19: 2}, common.Address{19: 3}, common.Address{19: 4}
	multicallABI, err := abi.JSON(strings.NewReader(balancesSnapshotABI))
	require.NoError(t, err)
	erc20ABI, err := erc20.IERC20MetaData.GetAbi()
	require.NoError(t, err)

	type result struct {
		Success    bool
		ReturnData []byte
	}
	uint256 := func(value int64) result {
		data, err := multicallABI.Methods["getEthBalance"].Outputs.Pack(big.NewInt(value))
		require.NoError(t, err)
		return result{true, data}
	}
	decodeCall := func(contract *abi.ABI, name string, data []byte) common.Address {
		method, err := contract.MethodById(data)
		require.NoError(t, err)
		require.Equal(t, name, method.Name)
		args, err := method.Inputs.Unpack(data[4:])
		require.NoError(t, err)
		return args[0].(common.Address)
	}
	// Sub-calls are keyed by {target, address argument}.
	results := map[[2]common.Address]result{
		{multicall3, holder1}: uint256(1),
		{multicall3, holder2}: {false, uint256(2).ReturnData},
		{multicall3, holder3}: uint256(3),
		{multicall3, holder4}: {true, append(uint256(5).ReturnData, 0)},
		{token, holder1}:      uint256(4),
		{token, holder2}:      {true, nil},
	}

	client := newTestEtherScan(func(req *http.Request) *http.Response {
		params := formValues(t, req)
		require.Equal(t, "eth_call", params.Get("action"))
		require.Equal(t, multicall3.Hex(), params.Get("to"))
		require.Equal(t, "latest", params.Get("tag"))
		data, err := hexutil.Decode(params.Get("data"))
		require.NoError(t, err)
		method, err := multicallABI.MethodById(data)
		require.NoError(t, err)
		require.Equal(t, "tryBlockAndAggregate", method.Name)
		args, err := method.Inputs.Unpack(data[4:])
		require.NoError(t, err)
		var request struct {
			RequireSuccess bool
			Calls          []struct {
				Target   common.Address
				CallData []byte
			}
		}
		require.NoError(t, method.Inputs.Copy(&request, args))
		require.False(t, request.RequireSuccess)

		calls := [][2]common.Address{}
		returnData := []result{}
		for _, call := range request.Calls {
			var key [2]common.Address
			if call.Target == multicall3 {
				key = [2]common.Address{multicall3, decodeCall(&multicallABI, "getEthBalance", call.CallData)}
			} else {
				key = [2]common.Address{call.Target, decodeCall(erc20ABI, "balanceOf", call.CallData)}
			}
			calls = append(calls, key)
			returnData = append(returnData, results[key])
		}
		require.ElementsMatch(t, slices.Collect(maps.Keys(results)), calls)

		response, err := method.Outputs.Pack(big.NewInt(100), [32]byte{}, returnData)
		require.NoError(t, err)
		return jsonRPCResponse(t, fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"result":%q}`, hexutil.Encode(response)))
	})

	blockNumber, balances, tokenBalances, err := client.BalancesSnapshot(
		context.Background(),
		[]common.Address{holder1, holder2, holder3, holder4},
		[][2]common.Address{{token, holder1}, {token, holder2}},
	)
	require.NoError(t, err)
	require.Equal(t, big.NewInt(100), blockNumber)
	require.Equal(t, map[common.Address]*big.Int{holder1: big.NewInt(1), holder3: big.NewInt(3)}, balances)
	require.Equal(t, map[[2]common.Address]*big.Int{{token, holder1}: big.NewInt(4)}, tokenBalances)
}

func TestSendTransactionPreservesRPCError(t *testing.T) {
	client := newTestEtherScan(func(*http.Request) *http.Response {
		return jsonRPCResponse(t, `{"jsonrpc":"2.0","error":{"code":-32000,"message":"insufficient funds"}}`)
	})
	tx := types.NewTransaction(0, common.Address{1}, big.NewInt(1), 21000, big.NewInt(1), nil)
	require.ErrorIs(t, client.SendTransaction(context.Background(), tx), rpcclient.RPCError{Code: -32000, Message: "insufficient funds"})
}

func TestSendTransactionErrors(t *testing.T) {
	tx := types.NewTransaction(0, common.Address{1}, big.NewInt(1), 21000, big.NewInt(1), nil)
	for _, test := range []struct {
		body     string
		rejected bool
	}{
		{`{"status":"0","message":"NOTOK","result":"Max rate limit reached"}`, true},
		{`{"status":"0","message":"NOTOK","result":"Max rate limit reached, please use API Key for higher rate limit"}`, true},
		{`{"status":"0","message":"NOTOK","result":"Invalid API Key"}`, true},
		{`{"status":"0","message":"NOTOK","result":"Unexpected err, timeout occurred or server too busy. Please try again later"}`, false},
		{`{"jsonrpc":"2.0","result":null}`, false},
		{fmt.Sprintf(`{"jsonrpc":"2.0","result":%q}`, (common.Hash{1}).Hex()), false},
	} {
		t.Run(test.body, func(t *testing.T) {
			client := newTestEtherScan(func(*http.Request) *http.Response {
				return jsonRPCResponse(t, test.body)
			})
			err := client.SendTransaction(t.Context(), tx)
			require.Error(t, err)
			require.Equal(t, test.rejected, errors.Is(err, rpcclient.ErrRequestRejected))
		})
	}
}

func TestSendTransactionNotAttempted(t *testing.T) {
	client := newTestEtherScan(func(*http.Request) *http.Response {
		t.Fatal("a canceled request must not be sent")
		return nil
	})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	tx := types.NewTransaction(0, common.Address{1}, big.NewInt(1), 21000, big.NewInt(1), nil)
	require.ErrorIs(t, client.SendTransaction(ctx, tx), rpcclient.ErrRequestRejected)
}
