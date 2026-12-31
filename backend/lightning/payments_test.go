// SPDX-License-Identifier: Apache-2.0

package lightning

import (
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/accounts"
	accountErrors "github.com/BitBoxSwiss/bitbox-wallet-app/backend/accounts/errors"
	accountsMocks "github.com/BitBoxSwiss/bitbox-wallet-app/backend/accounts/mocks"
	accountsTypes "github.com/BitBoxSwiss/bitbox-wallet-app/backend/accounts/types"
	btccoin "github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/coin"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/config"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/rates"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/signing"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/errp"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/observable"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/socksproxy"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/test"
	"github.com/breez/breez-sdk-spark-go/breez_sdk_spark"
	"github.com/btcsuite/btcd/chaincfg/v2"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

const testCloseWithdrawDestinationAccountCode accountsTypes.Code = "btc-0"
const testCloseWithdrawIdempotencyKey = "00000000-0000-4000-8000-000000000001"

const (
	testP2PKHAddress  = "1A1zP1eP5QGefi2DMPTfTL5SLmv7DivfNa"
	testP2SHAddress   = "3J98t1WpEZ73CNmQviecrnyiWrnqRhWNLy"
	testP2TRAddress   = "bc1p5d7rjq7g6rdk2yhzks9smlaqtedr4dekq08ge8ztwac72sfr9rusxg3297"
	testP2WPKHAddress = "bc1qw508d6qejxtdg4y5r3zarvary0c5xw7kv8f3t4"
)

type testPaymentAddress string

func (address testPaymentAddress) ID() string {
	return string(address)
}

func (address testPaymentAddress) EncodeForHumans() string {
	return string(address)
}

func (testPaymentAddress) AbsoluteKeypath() signing.AbsoluteKeypath {
	return nil
}

func testCloseWithdrawAccount() accounts.Interface {
	p2wpkh := signing.ScriptTypeP2WPKH
	p2tr := signing.ScriptTypeP2TR
	return &accountsMocks.InterfaceMock{
		CoinFunc: func() coin.Coin {
			return makeTestLightning().btcCoin
		},
		GetUnusedReceiveAddressesFunc: func() ([]accounts.AddressList, error) {
			return []accounts.AddressList{
				{
					ScriptType: &p2wpkh,
					Addresses:  []accounts.Address{testPaymentAddress(testP2WPKHAddress)},
				},
				{
					ScriptType: &p2tr,
					Addresses:  []accounts.Address{testPaymentAddress(testP2TRAddress)},
				},
			}, nil
		},
	}
}

func makeTestLightning() *Lightning {
	return &Lightning{
		btcCoin: btccoin.NewCoin(
			coin.CodeBTC,
			"Bitcoin",
			"BTC",
			coin.BtcUnitDefault,
			&chaincfg.MainNetParams,
			".",
			[]*config.ServerInfo{},
			"",
			"",
			socksproxy.NewSocksProxy(false, ""),
		),
		ratesUpdater: rates.NewRateUpdater(nil, os.DevNull),
	}
}

type receivePaymentTestSDK struct {
	breezSDK
	request breez_sdk_spark.ReceivePaymentRequest
}

func (sdk *receivePaymentTestSDK) ReceivePayment(
	request breez_sdk_spark.ReceivePaymentRequest,
) (breez_sdk_spark.ReceivePaymentResponse, error) {
	sdk.request = request
	return breez_sdk_spark.ReceivePaymentResponse{PaymentRequest: "lnbc1invoice"}, nil
}

func TestToLightningPayment(t *testing.T) {
	lightning := makeTestLightning()
	description := "invoice description"
	details := breez_sdk_spark.PaymentDetailsLightning{
		Description:       &description,
		Invoice:           "lnbc1invoice",
		DestinationPubkey: "destination",
	}
	var paymentDetails breez_sdk_spark.PaymentDetails = details

	payment := lightning.toLightningPayment(breez_sdk_spark.Payment{
		Id:          "payment-id",
		PaymentType: breez_sdk_spark.PaymentTypeReceive,
		Status:      breez_sdk_spark.PaymentStatusCompleted,
		Amount:      big.NewInt(123),
		Fees:        big.NewInt(4),
		Timestamp:   42,
		Details:     &paymentDetails,
	})

	require.Equal(t, lightningPayment{
		ID:          "payment-id",
		Type:        accounts.TxTypeReceive,
		Status:      accounts.TxStatusComplete,
		Time:        stringPointer("1970-01-01T00:00:42Z"),
		Description: "invoice description",
		Amount: coinAmountWithConversions(
			"0.00000123",
		),
		AmountAtTime: coinAmountWithConversions(
			"0.00000123",
		),
		DeductedAmountAtTime: coinAmountWithConversions(
			"0.00000000",
		),
		Fee: coinAmountWithConversions(
			"0.00000004",
		),
		Invoice: "lnbc1invoice",
	}, payment)
}

func TestTransactions(t *testing.T) {
	lightning := newTestLightning(t, nil)
	require.NoError(t, lightning.SetAccount(&config.LightningAccountConfig{
		Seed:            "test mnemonic",
		RootFingerprint: []byte{0xde, 0xad, 0xbe, 0xef},
		Code:            "v0-deadbeef-ln-0",
		Number:          0,
	}))

	lightning.sdkService = &testBreezSDK{
		listPayments: func(request breez_sdk_spark.ListPaymentsRequest) (breez_sdk_spark.ListPaymentsResponse, error) {
			require.NotNil(t, request.AssetFilter)
			_, ok := (*request.AssetFilter).(breez_sdk_spark.AssetFilterBitcoin)
			require.True(t, ok)
			return breez_sdk_spark.ListPaymentsResponse{
				Payments: []breez_sdk_spark.Payment{
					{
						Id:          "receive-complete",
						PaymentType: breez_sdk_spark.PaymentTypeReceive,
						Status:      breez_sdk_spark.PaymentStatusCompleted,
						Amount:      big.NewInt(100),
						Fees:        big.NewInt(1),
						Timestamp:   100,
					},
					{
						Id:          "send-complete",
						PaymentType: breez_sdk_spark.PaymentTypeSend,
						Status:      breez_sdk_spark.PaymentStatusCompleted,
						Amount:      big.NewInt(30),
						Fees:        big.NewInt(2),
						Timestamp:   200,
					},
					{
						Id:          "receive-pending",
						PaymentType: breez_sdk_spark.PaymentTypeReceive,
						Status:      breez_sdk_spark.PaymentStatusPending,
						Amount:      big.NewInt(1000),
						Fees:        big.NewInt(0),
						Timestamp:   300,
					},
					{
						Id:          "send-failed",
						PaymentType: breez_sdk_spark.PaymentTypeSend,
						Status:      breez_sdk_spark.PaymentStatusFailed,
						Amount:      big.NewInt(1000),
						Fees:        big.NewInt(10),
						Timestamp:   400,
					},
					{
						Id:          "receive-no-timestamp",
						PaymentType: breez_sdk_spark.PaymentTypeReceive,
						Status:      breez_sdk_spark.PaymentStatusCompleted,
						Amount:      big.NewInt(1000),
						Fees:        big.NewInt(0),
						Timestamp:   0,
					},
				},
			}, nil
		},
	}
	lightning.setSDKStatus(SDKStatusReady)

	txs, err := lightning.Transactions()
	require.NoError(t, err)
	require.Len(t, txs, 3)

	timeseries, err := txs.Timeseries(time.Unix(0, 0), time.Unix(300, 0), time.Hour)
	require.Nil(t, timeseries)
	require.Equal(t, accountErrors.ErrNotAvailable, errp.Cause(err))

	hasUntimestampedReceive := false
	for _, tx := range txs {
		if tx.Timestamp == nil && tx.Type == accounts.TxTypeReceive && tx.Amount.BigInt().Cmp(big.NewInt(1000)) == 0 {
			hasUntimestampedReceive = true
		}
	}
	require.True(t, hasUntimestampedReceive)
}

func TestToLightningPaymentSparkInvoiceDetails(t *testing.T) {
	lightning := makeTestLightning()
	description := "spark description"
	details := breez_sdk_spark.PaymentDetailsSpark{
		InvoiceDetails: &breez_sdk_spark.SparkInvoicePaymentDetails{
			Invoice:     "lnsb1invoice",
			Description: &description,
		},
	}
	var paymentDetails breez_sdk_spark.PaymentDetails = details

	payment := lightning.toLightningPayment(breez_sdk_spark.Payment{
		Id:          "spark-payment-id",
		PaymentType: breez_sdk_spark.PaymentTypeReceive,
		Status:      breez_sdk_spark.PaymentStatusCompleted,
		Amount:      big.NewInt(123),
		Fees:        big.NewInt(4),
		Timestamp:   42,
		Details:     &paymentDetails,
	})

	require.Equal(t, lightningPayment{
		ID:          "spark-payment-id",
		Type:        accounts.TxTypeReceive,
		Status:      accounts.TxStatusComplete,
		Time:        stringPointer("1970-01-01T00:00:42Z"),
		Description: "spark description",
		Amount: coinAmountWithConversions(
			"0.00000123",
		),
		AmountAtTime: coinAmountWithConversions(
			"0.00000123",
		),
		DeductedAmountAtTime: coinAmountWithConversions(
			"0.00000000",
		),
		Fee: coinAmountWithConversions(
			"0.00000004",
		),
		Invoice: "lnsb1invoice",
	}, payment)
}

func TestToLightningPaymentSparkNilInvoiceDetails(t *testing.T) {
	lightning := makeTestLightning()
	details := breez_sdk_spark.PaymentDetailsSpark{}
	var paymentDetails breez_sdk_spark.PaymentDetails = details

	require.NotPanics(t, func() {
		payment := lightning.toLightningPayment(breez_sdk_spark.Payment{
			Id:          "spark-nil-invoice-details",
			PaymentType: breez_sdk_spark.PaymentTypeReceive,
			Status:      breez_sdk_spark.PaymentStatusCompleted,
			Amount:      big.NewInt(123),
			Fees:        big.NewInt(4),
			Timestamp:   42,
			Details:     &paymentDetails,
		})

		require.Equal(t, "", payment.Invoice)
		require.Equal(t, "", payment.Description)
		require.Equal(t, "spark-nil-invoice-details", payment.ID)
		require.Equal(t, accounts.TxTypeReceive, payment.Type)
		require.Equal(t, accounts.TxStatusComplete, payment.Status)
		require.Equal(t, stringPointer("1970-01-01T00:00:42Z"), payment.Time)
		require.Equal(t, coinAmountWithConversions("0.00000123"), payment.Amount)
		require.Equal(t, coinAmountWithConversions("0.00000004"), payment.Fee)
	})
}

func TestToLightningPaymentWithdraw(t *testing.T) {
	lightning := makeTestLightning()
	details := breez_sdk_spark.PaymentDetails(breez_sdk_spark.PaymentDetailsWithdraw{
		TxId: "withdraw-txid",
	})

	payment := lightning.toLightningPayment(breez_sdk_spark.Payment{
		Id:          "spark-payment-id",
		PaymentType: breez_sdk_spark.PaymentTypeSend,
		Status:      breez_sdk_spark.PaymentStatusCompleted,
		Amount:      big.NewInt(123),
		Fees:        big.NewInt(4),
		Details:     &details,
	})

	require.Equal(t, "spark-payment-id", payment.ID)
	require.Equal(t, "withdraw-txid", payment.TxID)
}

// TestToLightningPaymentBitcoinDeposit keeps pending and completed SDK payments identifiable as
// top-ups, including their explorer transaction ID when available. The SDK determines payment
// status, and no payment status exposes deposit claim or refund actions.
func TestToLightningPaymentBitcoinDeposit(t *testing.T) {
	lightning := makeTestLightning()

	for _, testCase := range []struct {
		name           string
		status         breez_sdk_spark.PaymentStatus
		expectedStatus accounts.TxStatus
		expectedState  bitcoinDepositState
	}{
		{"pending", breez_sdk_spark.PaymentStatusPending, accounts.TxStatusPending, bitcoinDepositStateClaiming},
		{"completed", breez_sdk_spark.PaymentStatusCompleted, accounts.TxStatusComplete, bitcoinDepositStateComplete},
		{"failed", breez_sdk_spark.PaymentStatusFailed, accounts.TxStatusFailed, ""},
	} {
		for _, withDetails := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/details=%t", testCase.name, withDetails), func(t *testing.T) {
				var expectedDeposit *bitcoinDeposit
				if testCase.expectedState != "" {
					expectedDeposit = &bitcoinDeposit{State: testCase.expectedState}
				}
				var details *breez_sdk_spark.PaymentDetails
				if withDetails {
					depositDetails := breez_sdk_spark.PaymentDetails(breez_sdk_spark.PaymentDetailsDeposit{
						TxId: "deposit-txid",
					})
					details = &depositDetails
					if expectedDeposit != nil {
						expectedDeposit.TxID = "deposit-txid"
					}
				}

				payment := lightning.toLightningPayment(breez_sdk_spark.Payment{
					Id:          "deposit-id",
					PaymentType: breez_sdk_spark.PaymentTypeReceive,
					Status:      testCase.status,
					Amount:      big.NewInt(123),
					Fees:        big.NewInt(0),
					Method:      breez_sdk_spark.PaymentMethodDeposit,
					Details:     details,
				})

				require.Equal(t, testCase.expectedStatus, payment.Status)
				require.Equal(t, expectedDeposit, payment.BitcoinDeposit)
			})
		}
	}
}

// TestToBitcoinDepositPayment checks deposit stages and their public payment status. A submitted
// early claim takes precedence over maturity and stale errors, and must not offer another claim.
func TestToBitcoinDepositPayment(t *testing.T) {
	lightning := makeTestLightning()
	claimError := testTopUpClaimError(123)
	claimFee := lightning.formatSats(123, true)
	claimFeeSat := uint64(123)
	submitted := breez_sdk_spark.InstantClaimStatus(breez_sdk_spark.InstantClaimStatusSubmitted{ClaimId: "claim-id"})

	testCases := []struct {
		name           string
		deposit        breez_sdk_spark.DepositInfo
		expected       bitcoinDeposit
		expectedID     string
		expectedAmt    string
		expectedStatus accounts.TxStatus
	}{
		{
			name: "confirming deposit",
			deposit: breez_sdk_spark.DepositInfo{
				Txid:       "txid-confirming",
				Vout:       1,
				AmountSats: 123,
				IsMature:   false,
			},
			expected: bitcoinDeposit{
				TxID:  "txid-confirming",
				State: bitcoinDepositStateConfirming,
			},
			expectedID:     "bitcoin-deposit:txid-confirming:1",
			expectedAmt:    "0.00000123",
			expectedStatus: accounts.TxStatusPending,
		},
		{
			name: "claiming deposit",
			deposit: breez_sdk_spark.DepositInfo{
				Txid:       "txid-claiming",
				Vout:       2,
				AmountSats: 456,
				IsMature:   true,
			},
			expected: bitcoinDeposit{
				TxID:  "txid-claiming",
				State: bitcoinDepositStateClaiming,
			},
			expectedID:     "bitcoin-deposit:txid-claiming:2",
			expectedAmt:    "0.00000456",
			expectedStatus: accounts.TxStatusPending,
		},
		{
			name: "submitted early claim with a stale error",
			deposit: breez_sdk_spark.DepositInfo{
				Txid: "submitted-txid", AmountSats: 456, ClaimError: claimError, InstantClaimStatus: &submitted,
			},
			expected:       bitcoinDeposit{TxID: "submitted-txid", State: bitcoinDepositStateClaiming},
			expectedID:     "bitcoin-deposit:submitted-txid:0",
			expectedAmt:    "0.00000456",
			expectedStatus: accounts.TxStatusPending,
		},
		{
			name: "unclaimed deposit",
			deposit: breez_sdk_spark.DepositInfo{
				Txid:       "txid-unclaimed",
				Vout:       3,
				AmountSats: 789,
				IsMature:   true,
				ClaimError: claimError,
			},
			expected: bitcoinDeposit{
				TxID:        "txid-unclaimed",
				State:       bitcoinDepositStateUnclaimed,
				ClaimFee:    &claimFee,
				ClaimFeeSat: &claimFeeSat,
			},
			expectedID:     "bitcoin-deposit:txid-unclaimed:3",
			expectedAmt:    "0.00000789",
			expectedStatus: accounts.TxStatusFailed,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			payment := lightning.toBitcoinDepositPayment(testCase.deposit)

			require.Equal(t, testCase.expectedID, payment.ID)
			require.Equal(t, accounts.TxTypeReceive, payment.Type)
			require.Equal(t, testCase.expectedStatus, payment.Status)
			require.Equal(t, coinAmountWithConversions(testCase.expectedAmt), payment.Amount)
			require.Equal(t, testCase.expectedAmt, payment.AmountAtTime.Amount)
			require.Equal(t, &testCase.expected, payment.BitcoinDeposit)
		})
	}
}

func TestToLightningPaymentSendWithMissingTimestamp(t *testing.T) {
	lightning := makeTestLightning()

	payment := lightning.toLightningPayment(breez_sdk_spark.Payment{
		Id:          "send-id",
		PaymentType: breez_sdk_spark.PaymentTypeSend,
		Status:      breez_sdk_spark.PaymentStatusPending,
		Amount:      big.NewInt(100),
		Fees:        big.NewInt(5),
	})

	require.Nil(t, payment.Time)
	require.Equal(t, accounts.TxTypeSend, payment.Type)
	require.Equal(t, accounts.TxStatusPending, payment.Status)
	require.Equal(t, "0.00000100", payment.Amount.Amount)
	require.Equal(t, "0.00000105", payment.DeductedAmountAtTime.Amount)
	require.Equal(t, "0.00000005", payment.Fee.Amount)
	require.True(t, payment.AmountAtTime.Estimated)
	require.True(t, payment.DeductedAmountAtTime.Estimated)
}

func makeActiveLightningWithSDK(t *testing.T, sdk breezSDK) *Lightning {
	t.Helper()

	coinLightning := makeTestLightning()
	lightning := newTestLightning(t, nil)
	lightning.btcCoin = coinLightning.btcCoin
	lightning.ratesUpdater = coinLightning.ratesUpdater
	lightning.sdkService = sdk
	require.NoError(t, lightning.SetAccount(&config.LightningAccountConfig{
		Seed:            "test mnemonic",
		RootFingerprint: []byte{0xde, 0xad, 0xbe, 0xef},
		Code:            "v0-deadbeef-ln-0",
		Number:          0,
	}))
	lightning.setSDKStatus(SDKStatusReady)
	return lightning
}

// TestListPayments verifies that ordinary, submitted, and declined deposits
// appear as pending entries alongside completed payments. A refund awaiting broadcast remains
// visible and retryable, while claimed deposits and broadcast refunds are excluded.
// Notes stay separate from invoice descriptions, and invalid notes data does not hide payments.
func TestListPayments(t *testing.T) {
	submitted := breez_sdk_spark.InstantClaimStatus(breez_sdk_spark.InstantClaimStatusSubmitted{ClaimId: "claim-id"})
	declined := breez_sdk_spark.InstantClaimStatus(breez_sdk_spark.InstantClaimStatusDeclined{})
	claimed := breez_sdk_spark.InstantClaimStatus(breez_sdk_spark.InstantClaimStatusClaimed{})
	pendingRefund := breez_sdk_spark.RefundState(breez_sdk_spark.RefundStateBroadcastPending{})
	broadcastRefund := breez_sdk_spark.RefundState(breez_sdk_spark.RefundStateBroadcast{})
	var details breez_sdk_spark.PaymentDetails = breez_sdk_spark.PaymentDetailsLightning{
		Description: stringPointer("invoice description"),
	}
	lightning := makeActiveLightningWithSDK(t, &testBreezSDK{
		listPayments: func(breez_sdk_spark.ListPaymentsRequest) (breez_sdk_spark.ListPaymentsResponse, error) {
			return breez_sdk_spark.ListPaymentsResponse{
				Payments: []breez_sdk_spark.Payment{
					{
						Id:          "payment-id",
						PaymentType: breez_sdk_spark.PaymentTypeReceive,
						Status:      breez_sdk_spark.PaymentStatusCompleted,
						Amount:      big.NewInt(100),
						Fees:        big.NewInt(0),
						Details:     &details,
					},
				},
			}, nil
		},
		listUnclaimedDeposits: func(breez_sdk_spark.ListUnclaimedDepositsRequest) (breez_sdk_spark.ListUnclaimedDepositsResponse, error) {
			return breez_sdk_spark.ListUnclaimedDepositsResponse{
				Deposits: []breez_sdk_spark.DepositInfo{
					{
						Txid:       "deposit-txid",
						Vout:       1,
						AmountSats: 200,
						IsMature:   false,
					},
					{Txid: "submitted-txid", AmountSats: 300, InstantClaimStatus: &submitted},
					{Txid: "declined-txid", AmountSats: 500, InstantClaimStatus: &declined},
					{Txid: "claimed-txid", AmountSats: 100, InstantClaimStatus: &claimed},
					{Txid: "refund-pending-txid", AmountSats: 600, RefundTxId: stringPointer("refund-txid"), RefundState: &pendingRefund, ClaimError: testTopUpClaimError(123)},
					{AmountSats: 700, RefundTxId: stringPointer("broadcast-refund-txid"), RefundState: &broadcastRefund},
					{AmountSats: 400, RefundTxId: stringPointer("refund-txid")},
				},
			}, nil
		},
		recommendedFees: func() (breez_sdk_spark.RecommendedFees, error) {
			return breez_sdk_spark.RecommendedFees{FastestFee: 12}, nil
		},
	})

	_, err := lightning.SetTxNote("payment-id", "custom note")
	require.NoError(t, err)
	payments, err := lightning.ListPayments()

	require.NoError(t, err)
	require.Len(t, payments, 5)
	require.Equal(t, "bitcoin-deposit:deposit-txid:1", payments[0].ID)
	require.Equal(t, "bitcoin-deposit:submitted-txid:0", payments[1].ID)
	require.Equal(t, "bitcoin-deposit:declined-txid:0", payments[2].ID)
	require.Equal(t, "bitcoin-deposit:refund-pending-txid:0", payments[3].ID)
	require.Equal(t, bitcoinDepositStateRefundPending, payments[3].BitcoinDeposit.State)
	require.Nil(t, payments[3].BitcoinDeposit.ClaimFeeSat)
	for _, payment := range payments[:4] {
		require.Equal(t, accounts.TxStatusPending, payment.Status)
		require.NotNil(t, payment.BitcoinDeposit)
		require.NotNil(t, payment.BitcoinDeposit.RefundFeeRateSatPerVbyte)
		require.Equal(t, uint64(12), *payment.BitcoinDeposit.RefundFeeRateSatPerVbyte)
	}
	require.Equal(t, "payment-id", payments[4].ID)
	require.Equal(t, accounts.TxStatusComplete, payments[4].Status)
	require.Nil(t, payments[4].BitcoinDeposit)
	require.Equal(t, "custom note", payments[4].Note)
	require.Equal(t, "invoice description", payments[4].Description)

	t.Run("notes unavailable", func(t *testing.T) {
		lightning.notes = nil
		filename := filepath.Join(lightning.lightningDirectoryPath, fmt.Sprintf("notes-%s.json", lightning.Account().Code))
		require.NoError(t, os.WriteFile(filename, []byte("invalid JSON"), 0600))

		withoutNotes, err := lightning.ListPayments()
		require.NoError(t, err)
		payments[4].Note = ""
		require.Equal(t, payments, withoutNotes)

		_, err = lightning.SetTxNote("payment-id", "updated note")
		require.Error(t, err)
	})
}

// TestListPaymentsExcludesDuplicateDeposits verifies that SDK payments take precedence over matching
// deposits regardless of payment status, preserving payment details and SDK history order. Other
// outputs, transactions, and payments without details stay visible.
func TestListPaymentsExcludesDuplicateDeposits(t *testing.T) {
	submitted := breez_sdk_spark.InstantClaimStatus(breez_sdk_spark.InstantClaimStatusSubmitted{ClaimId: "claim-id"})
	pendingRefund := breez_sdk_spark.RefundState(breez_sdk_spark.RefundStateBroadcastPending{})
	for _, testCase := range []struct {
		name          string
		deposit       breez_sdk_spark.DepositInfo
		paymentStatus breez_sdk_spark.PaymentStatus
	}{
		{
			name:          "submitted early claim",
			deposit:       breez_sdk_spark.DepositInfo{InstantClaimStatus: &submitted},
			paymentStatus: breez_sdk_spark.PaymentStatusPending,
		},
		{
			name:          "mature claim pending",
			deposit:       breez_sdk_spark.DepositInfo{IsMature: true},
			paymentStatus: breez_sdk_spark.PaymentStatusPending,
		},
		{
			name:          "completed credit before deposit status updates",
			deposit:       breez_sdk_spark.DepositInfo{InstantClaimStatus: &submitted},
			paymentStatus: breez_sdk_spark.PaymentStatusCompleted,
		},
		{
			name:          "failed claim",
			deposit:       breez_sdk_spark.DepositInfo{ClaimError: testTopUpClaimError(10)},
			paymentStatus: breez_sdk_spark.PaymentStatusFailed,
		},
		{
			name: "refund awaiting broadcast",
			deposit: breez_sdk_spark.DepositInfo{
				RefundTxId: stringPointer("refund-txid"), RefundState: &pendingRefund,
			},
			paymentStatus: breez_sdk_spark.PaymentStatusFailed,
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			deposit := testCase.deposit
			deposit.Txid = "deposit-txid"
			deposit.Vout = 1
			deposit.AmountSats = 200
			details := breez_sdk_spark.PaymentDetails(breez_sdk_spark.PaymentDetailsDeposit{
				TxId: deposit.Txid, Vout: deposit.Vout,
			})
			credit := breez_sdk_spark.Payment{
				Id: "credit-id", PaymentType: breez_sdk_spark.PaymentTypeReceive,
				Status: testCase.paymentStatus, Method: breez_sdk_spark.PaymentMethodDeposit,
				Amount: big.NewInt(190), Fees: big.NewInt(10), Timestamp: 42, Details: &details,
			}
			withoutDetails := credit
			withoutDetails.Id = "credit-without-details"
			withoutDetails.Details = nil
			lightning := makeActiveLightningWithSDK(t, &testBreezSDK{
				listPayments: func(breez_sdk_spark.ListPaymentsRequest) (breez_sdk_spark.ListPaymentsResponse, error) {
					return breez_sdk_spark.ListPaymentsResponse{
						Payments: []breez_sdk_spark.Payment{withoutDetails, credit},
					}, nil
				},
				listUnclaimedDeposits: func(breez_sdk_spark.ListUnclaimedDepositsRequest) (breez_sdk_spark.ListUnclaimedDepositsResponse, error) {
					return breez_sdk_spark.ListUnclaimedDepositsResponse{
						Deposits: []breez_sdk_spark.DepositInfo{
							deposit,
							{Txid: deposit.Txid, Vout: 2, AmountSats: 300},
							{Txid: "other-txid", Vout: deposit.Vout, AmountSats: 400},
						},
					}, nil
				},
				recommendedFees: func() (breez_sdk_spark.RecommendedFees, error) {
					return breez_sdk_spark.RecommendedFees{FastestFee: 12}, nil
				},
			})

			payments, err := lightning.ListPayments()

			require.NoError(t, err)
			require.Len(t, payments, 4)
			require.Equal(t, "bitcoin-deposit:deposit-txid:2", payments[0].ID)
			require.Equal(t, "bitcoin-deposit:other-txid:1", payments[1].ID)
			require.Equal(t, lightning.toLightningPayment(withoutDetails), payments[2])
			require.Equal(t, lightning.toLightningPayment(credit), payments[3])
		})
	}
}

// TestBalanceIncludesIncomingBitcoinDeposits verifies that ordinary, submitted, and declined deposits
// contribute to the incoming balance. Signed refunds, including failed broadcasts, cannot become
// Lightning credits and do not contribute to either balance.
func TestBalanceIncludesIncomingBitcoinDeposits(t *testing.T) {
	submitted := breez_sdk_spark.InstantClaimStatus(breez_sdk_spark.InstantClaimStatusSubmitted{ClaimId: "claim-id"})
	declined := breez_sdk_spark.InstantClaimStatus(breez_sdk_spark.InstantClaimStatusDeclined{})
	pendingRefund := breez_sdk_spark.RefundState(breez_sdk_spark.RefundStateBroadcastPending{})
	lightning := makeActiveLightningWithSDK(t, &testBreezSDK{
		getInfo: func(breez_sdk_spark.GetInfoRequest) (breez_sdk_spark.GetInfoResponse, error) {
			return breez_sdk_spark.GetInfoResponse{
				BalanceSats: 100,
			}, nil
		},
		listUnclaimedDeposits: func(breez_sdk_spark.ListUnclaimedDepositsRequest) (breez_sdk_spark.ListUnclaimedDepositsResponse, error) {
			return breez_sdk_spark.ListUnclaimedDepositsResponse{
				Deposits: []breez_sdk_spark.DepositInfo{
					{AmountSats: 200},
					{AmountSats: 300, InstantClaimStatus: &submitted},
					{AmountSats: 500, InstantClaimStatus: &declined},
					{AmountSats: 600, RefundTxId: stringPointer("pending-refund"), RefundState: &pendingRefund},
					{AmountSats: 400, RefundTxId: stringPointer("refund-txid")},
				},
			}, nil
		},
	})

	balance, err := lightning.Balance()

	require.NoError(t, err)
	require.Equal(t, coin.NewAmountFromInt64(100), balance.Available())
	require.Equal(t, coin.NewAmountFromInt64(1000), balance.Incoming())
}

// TestBalanceExcludesClaimedBitcoinDeposits verifies that a claimed deposit still listed by the SDK
// is not counted again as incoming. With 150,000 sats available, the 200,000-sat funding limit must
// leave 50,000 sats for further top-ups.
func TestBalanceExcludesClaimedBitcoinDeposits(t *testing.T) {
	claimed := breez_sdk_spark.InstantClaimStatus(breez_sdk_spark.InstantClaimStatusClaimed{})
	lightning := makeActiveLightningWithSDK(t, &testBreezSDK{
		getInfo: func(breez_sdk_spark.GetInfoRequest) (breez_sdk_spark.GetInfoResponse, error) {
			return breez_sdk_spark.GetInfoResponse{BalanceSats: 150_000}, nil
		},
		listUnclaimedDeposits: func(breez_sdk_spark.ListUnclaimedDepositsRequest) (breez_sdk_spark.ListUnclaimedDepositsResponse, error) {
			return breez_sdk_spark.ListUnclaimedDepositsResponse{
				Deposits: []breez_sdk_spark.DepositInfo{
					{AmountSats: 150_000, InstantClaimStatus: &claimed},
				},
			}, nil
		},
	})

	balance, limit, err := lightning.balanceWithFundingLimit()

	require.NoError(t, err)
	require.Equal(t, coin.NewAmountFromInt64(150_000), balance.Available())
	require.Equal(t, coin.NewAmountFromInt64(0), balance.Incoming())
	require.Equal(t, fundingLimit{LimitSat: 200_000, MarginSat: 50_000}, limit)
}

func TestAvailableBalanceDoesNotLoadBitcoinDeposits(t *testing.T) {
	lightning := makeActiveLightningWithSDK(t, &testBreezSDK{
		getInfo: func(breez_sdk_spark.GetInfoRequest) (breez_sdk_spark.GetInfoResponse, error) {
			return breez_sdk_spark.GetInfoResponse{BalanceSats: 100}, nil
		},
	})

	available, err := lightning.availableBalance()

	require.NoError(t, err)
	require.Equal(t, coin.NewAmountFromInt64(100), available)
}

func TestMsatToSatCeil(t *testing.T) {
	t.Parallel()

	require.Equal(t, uint64(0), msatToSat(0, roundToCeil))
	require.Equal(t, uint64(1), msatToSat(1, roundToCeil))
	require.Equal(t, uint64(1), msatToSat(1000, roundToCeil))
	require.Equal(t, uint64(2), msatToSat(1001, roundToCeil))
	require.Equal(t, uint64(2), msatToSat(2000, roundToCeil))
}

func TestMsatToSatFloor(t *testing.T) {
	t.Parallel()

	require.Equal(t, uint64(0), msatToSat(0, roundToFloor))
	require.Equal(t, uint64(0), msatToSat(999, roundToFloor))
	require.Equal(t, uint64(1), msatToSat(1000, roundToFloor))
	require.Equal(t, uint64(1), msatToSat(1999, roundToFloor))
	require.Equal(t, uint64(2), msatToSat(2000, roundToFloor))
}

func TestMsatToSatInvalidRoundingDefaultsToFloor(t *testing.T) {
	t.Parallel()

	require.NotPanics(t, func() {
		require.Equal(t, uint64(1), msatToSat(1999, msatToSatRounding(99)))
	})
}

func TestValidateLNURLPayAmount(t *testing.T) {
	t.Parallel()

	payRequest := breez_sdk_spark.LnurlPayRequestDetails{
		MinSendable: 1500,
		MaxSendable: 9999,
	}

	testCases := []struct {
		name      string
		amountSat uint64
		wantErr   bool
	}{
		{
			name:      "zero amount",
			amountSat: 0,
			wantErr:   true,
		},
		{
			name:      "below rounded-up minimum",
			amountSat: 1,
			wantErr:   true,
		},
		{
			name:      "at rounded-up minimum",
			amountSat: 2,
		},
		{
			name:      "at rounded-down maximum",
			amountSat: 9,
		},
		{
			name:      "above rounded-down maximum",
			amountSat: 10,
			wantErr:   true,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			err := validateLNURLPayAmount(payRequest, testCase.amountSat)
			if testCase.wantErr {
				require.ErrorIs(t, err, errLightningInvalidAmount)
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestLnurlPayDescription(t *testing.T) {
	t.Parallel()

	description := lnurlPayDescription(`[["text/identifier","alice@example.com"],["text/plain","Coffee"]]`)
	require.NotNil(t, description)
	require.Equal(t, "Coffee", *description)

	require.Nil(t, lnurlPayDescription(`[["text/identifier","alice@example.com"]]`))
	require.Nil(t, lnurlPayDescription(`not-json`))
}

// A standalone LNURL displays the service domain even if its payment request includes an address.
func TestToLightningLNURLPay(t *testing.T) {
	t.Parallel()

	address := "alice@example.com"
	lnurlPay := toLightningLNURLPay("lnurl-input", breez_sdk_spark.LnurlPayRequestDetails{
		MinSendable: 1500,
		MaxSendable: 9999,
		MetadataStr: `[["text/plain","Tip jar"]]`,
		Domain:      "example.com",
		Address:     &address,
	})

	require.Equal(t, "lnurl-input", lnurlPay.Input)
	require.Nil(t, lnurlPay.Address)
	require.Equal(t, "example.com", lnurlPay.Domain)
	require.Equal(t, "Tip jar", *lnurlPay.Description)
	require.Equal(t, uint64(2), lnurlPay.MinAmountSat)
	require.Equal(t, uint64(9), lnurlPay.MaxAmountSat)
}

// Ambiguous addresses must never reach Breez or a contact provider, even on a direct quote or send.
func TestInvalidLightningAddresses(t *testing.T) {
	lightning := newActivePaymentTestLightning(t, &testPaymentSDK{
		parseInput: func(input string) (breez_sdk_spark.InputType, error) {
			t.Errorf("unexpected SDK resolution of %q", input)
			return nil, errLightningInvalidPaymentInput
		},
	})
	lightning.httpClient.Transport = contactAddressTransport(func(*http.Request) (*http.Response, error) {
		t.Error("unexpected contact lookup")
		return nil, errors.New("unexpected contact lookup")
	})
	amount := uint64(100)
	for _, address := range []string{
		"alice@example.com@other.org", "alice@example.com/other.org", "alice@example.com?other.org",
		"alice@example.com#other.org", "alice@example.com:443", "alice@example.com\\other.org",
		"alice@https://example.com", "https://alice@example.com", "lnurlp://alice@example.com", "@example.com", "alice@",
		"lightning:alice@example.com/other.org", "lightning://alice@example.com%3fother.org", "₿alice@exam ple.com",
		"alice/other@example.com", "alice?other@example.com", "alice#other@example.com", "..@example.com",
		"alice%2fother@example.com", "alice@example.com%23other.org", "alice%40example.com",
		"alice@trusted.example" + strings.Repeat("\u00a0", 128) + "@evil.example",
		"alice@exam ple.com", "al\tice@example.com", "alice@exam\nple.com",
		"alice@exam\u200bple.com", "al\u202eice@example.com", "alice@exam\u00a0ple.com",
		"alice@localhost", "alice@.example.com", "alice@example..com", "alice@example.com.",
		"alice@-example.com", "alice@example-.com", "alice@exam_ple.com", "alice@" + strings.Repeat("x", 64) + ".com",
		"alïce@example.com", "alice@bücher.example", "alice@\u212aey.example",
		"$alice@example.com", "$123@cash.app", "$a.b@cash.app",
		"$" + strings.Repeat("a", 21) + "@cash.app",
	} {
		t.Run(address, func(t *testing.T) {
			_, err := lightning.ParsePaymentInput(address)
			require.ErrorIs(t, err, errLightningInvalidPaymentInput)
			_, err = lightning.PreparePayment(preparePaymentRequest{
				Type: paymentInputTypeLNURLPay, PaymentInput: address, AmountSat: &amount,
			})
			require.ErrorIs(t, err, errLightningInvalidPaymentInput)
			err = lightning.SendPayment(sendPaymentRequest{
				Type: paymentInputTypeLNURLPay, PaymentInput: address, AmountSat: &amount, IdempotencyKey: "key",
			})
			require.ErrorIs(t, err, errLightningInvalidPaymentInput)
			_, err = lightning.SaveContact(Contact{Address: address})
			require.ErrorIs(t, err, ErrContactInvalidAddress)
		})
	}
}

// Previously saved invalid addresses remain editable but cannot identify a recipient or be paid.
func TestInvalidStoredLightningContact(t *testing.T) {
	lightning := newActivePaymentTestLightning(t, &testPaymentSDK{})
	contact := Contact{ID: "legacy", Name: "Alice", Address: "alice@example.com/other.org"}
	require.NoError(t, lightning.contacts.file.WriteJSON([]Contact{contact}))
	list, err := lightning.contacts.List(contact.Address)
	require.NoError(t, err)
	require.Nil(t, list.MatchingContactID)
	require.Equal(t, []Contact{contact}, list.Contacts)
	_, err = lightning.ParsePaymentInput(list.Contacts[0].Address)
	require.ErrorIs(t, err, errLightningInvalidPaymentInput)
	_, err = lightning.SaveContact(contact)
	require.ErrorIs(t, err, ErrContactInvalidAddress)
	contact.Address = "alice@example.com"
	updated, err := lightning.Contacts().Save(contact)
	require.NoError(t, err)
	require.Equal(t, contact, *updated)
}

// Pass the original spelling to Breez after trimming and unwrapping Lightning URIs.
// Subsequent lookups use the same address Breez returned for review.
func TestLightningAddressRecipient(t *testing.T) {
	for _, test := range []struct {
		input    string
		sdkInput string
		address  string
	}{
		{" \tAlice.Smith_1@PAY-1.Example.com\u00a0\n", "Alice.Smith_1@PAY-1.Example.com", "alice.smith_1@pay-1.example.com"},
		{"lightning:Alice@example.com", "Alice@example.com", "alice@example.com"},
		{" LIGHTNING://Alice@example.com ", "Alice@example.com", "alice@example.com"},
		{"₿alice@example.com", "₿alice@example.com", "alice@example.com"},
		{"$alice", "$alice", "alice@cash.app"},
		{"$Alice@CASH.APP", "$Alice@CASH.APP", "alice@cash.app"},
		{"alice@cash.app", "alice@cash.app", "alice@cash.app"},
	} {
		t.Run(test.input, func(t *testing.T) {
			var parsed []string
			lightning := newActivePaymentTestLightning(t, &testPaymentSDK{
				parseInput: func(input string) (breez_sdk_spark.InputType, error) {
					parsed = append(parsed, input)
					return breez_sdk_spark.InputTypeLightningAddress{Field0: breez_sdk_spark.LightningAddressDetails{
						Address: test.address,
					}}, nil
				},
			})
			payment, err := lightning.ParsePaymentInput(test.input)
			require.NoError(t, err)
			require.Equal(t, test.address, *payment.LNURLPay.Address)
			require.Equal(t, test.address, payment.LNURLPay.Input)
			_, err = lightning.parseLNURLPayRequest(payment.LNURLPay.Input)
			require.NoError(t, err)
			require.Equal(t, []string{test.sdkInput, test.address}, parsed)
		})
	}
}

// Leave the SDK's classification intact, including when a name resolves to
// a payment URI or an LNURL contains an @ in its path or query.
func TestParsePaymentDestination(t *testing.T) {
	lnurl := breez_sdk_spark.InputTypeLnurlPay{Field0: testLNURLPayDetails()}
	for _, test := range []struct {
		input  string
		parsed breez_sdk_spark.InputType
	}{
		{"lnbc1invoice", breez_sdk_spark.InputTypeBolt11Invoice{}},
		{"lightning:lnbc1invoice", breez_sdk_spark.InputTypeBolt11Invoice{}},
		{"alice@example.com", lnurl},
		{"₿alice@example.com", breez_sdk_spark.InputTypeBip21{}},
		{"lnurl1request", lnurl},
		{"lnurlp://example.com/pay?email=alice@example.com", lnurl},
		{"lnurlp://example.com/pay/@alice", lnurl},
		{"lightning:lnurlp://example.com/pay/@alice", lnurl},
		{"bitcoin:bc1qaddress?message=alice%40example.com", breez_sdk_spark.InputTypeBip21{}},
	} {
		t.Run(test.input, func(t *testing.T) {
			lightning := newActivePaymentTestLightning(t, &testPaymentSDK{
				parseInput: func(input string) (breez_sdk_spark.InputType, error) {
					require.Equal(t, test.input, input)
					return test.parsed, nil
				},
			})
			parsed, err := lightning.parsePaymentDestination(test.input)
			require.NoError(t, err)
			require.Equal(t, test.parsed, parsed)
		})
	}
}

func TestParseBitcoinPaymentInput(t *testing.T) {
	t.Parallel()

	amountSat := uint64(5_000)
	zeroAmountSat := uint64(0)
	description := "BIP21 payment note"
	testCases := []struct {
		name                string
		input               string
		parsed              breez_sdk_spark.InputType
		expectedAddress     string
		expectedAmount      *uint64
		expectedDescription *string
	}{
		{
			name:  "raw address",
			input: "bc1qraw",
			parsed: breez_sdk_spark.InputTypeBitcoinAddress{
				Field0: breez_sdk_spark.BitcoinAddressDetails{Address: "bc1qraw"},
			},
			expectedAddress: "bc1qraw",
		},
		{
			name:  "BIP21 URI without amount",
			input: "bitcoin:bc1qnoamount",
			parsed: breez_sdk_spark.InputTypeBip21{
				Field0: breez_sdk_spark.Bip21Details{
					PaymentMethods: []breez_sdk_spark.InputType{
						breez_sdk_spark.InputTypeBitcoinAddress{
							Field0: breez_sdk_spark.BitcoinAddressDetails{Address: "bc1qnoamount"},
						},
					},
				},
			},
			expectedAddress: "bc1qnoamount",
		},
		{
			name:  "BIP21 URI with amount and note",
			input: "bitcoin:bc1qdestination?amount=0.00005&message=BIP21%20payment%20note",
			parsed: breez_sdk_spark.InputTypeBip21{
				Field0: breez_sdk_spark.Bip21Details{
					AmountSat: &amountSat,
					Message:   &description,
					PaymentMethods: []breez_sdk_spark.InputType{
						breez_sdk_spark.InputTypeBitcoinAddress{
							Field0: breez_sdk_spark.BitcoinAddressDetails{Address: testP2WPKHAddress},
						},
					},
				},
			},
			expectedAddress:     testP2WPKHAddress,
			expectedAmount:      &amountSat,
			expectedDescription: &description,
		},
		{
			name:  "BIP21 URI with zero amount",
			input: "bitcoin:bc1qzeroamount?amount=0",
			parsed: breez_sdk_spark.InputTypeBip21{
				Field0: breez_sdk_spark.Bip21Details{
					AmountSat: &zeroAmountSat,
					PaymentMethods: []breez_sdk_spark.InputType{
						breez_sdk_spark.InputTypeBitcoinAddress{
							Field0: breez_sdk_spark.BitcoinAddressDetails{Address: "bc1qzeroamount"},
						},
					},
				},
			},
			expectedAddress: "bc1qzeroamount",
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			sdk := &testPaymentSDK{}
			sdk.parseInput = func(input string) (breez_sdk_spark.InputType, error) {
				require.Equal(t, testCase.input, input)
				return testCase.parsed, nil
			}
			lightning := newActivePaymentTestLightning(t, sdk)

			input, err := lightning.ParsePaymentInput(testCase.input)

			require.NoError(t, err)
			require.Equal(t, paymentInputTypeBitcoinAddress, input.Type)
			require.NotNil(t, input.BitcoinAddress)
			require.Equal(t, testCase.expectedAddress, input.BitcoinAddress.Address)
			require.Equal(t, testCase.expectedAmount, input.BitcoinAddress.AmountSat)
			require.Equal(t, testCase.expectedDescription, input.BitcoinAddress.Description)
		})
	}
}

func TestParseBip21PrefersBolt11PaymentInput(t *testing.T) {
	t.Parallel()

	amountMsat := uint64(5_000_000)
	amountSat := uint64(5_000)
	invoiceDescription := "invoice description"
	bip21Description := "BIP21 payment note"
	bolt11PaymentMethod := func(description *string) breez_sdk_spark.InputTypeBolt11Invoice {
		return breez_sdk_spark.InputTypeBolt11Invoice{
			Field0: breez_sdk_spark.Bolt11InvoiceDetails{
				AmountMsat:  &amountMsat,
				Description: description,
				Invoice: breez_sdk_spark.Bolt11Invoice{
					Bolt11: "lnbc1invoice",
				},
			},
		}
	}

	testCases := []struct {
		name                string
		input               string
		paymentMethods      []breez_sdk_spark.InputType
		expectedDescription string
	}{
		{
			name:  "BIP21 URI with on-chain fallback and BOLT11 invoice",
			input: "bitcoin:bc1qfallback?lightning=lnbc1invoice",
			paymentMethods: []breez_sdk_spark.InputType{
				breez_sdk_spark.InputTypeBitcoinAddress{
					Field0: breez_sdk_spark.BitcoinAddressDetails{Address: "bc1qfallback"},
				},
				bolt11PaymentMethod(&invoiceDescription),
			},
			expectedDescription: invoiceDescription,
		},
		{
			name:  "BIP21 URI note is fallback for descriptionless BOLT11 invoice",
			input: "bitcoin:?lightning=lnbc1invoice&message=BIP21%20payment%20note",
			paymentMethods: []breez_sdk_spark.InputType{
				bolt11PaymentMethod(nil),
			},
			expectedDescription: bip21Description,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			sdk := &testPaymentSDK{}
			sdk.parseInput = func(input string) (breez_sdk_spark.InputType, error) {
				require.Equal(t, testCase.input, input)
				return breez_sdk_spark.InputTypeBip21{
					Field0: breez_sdk_spark.Bip21Details{
						AmountSat:      &amountSat,
						Message:        &bip21Description,
						PaymentMethods: testCase.paymentMethods,
					},
				}, nil
			}
			lightning := newActivePaymentTestLightning(t, sdk)

			input, err := lightning.ParsePaymentInput(testCase.input)

			require.NoError(t, err)
			require.Equal(t, paymentInputTypeBolt11, input.Type)
			require.Nil(t, input.BitcoinAddress)
			require.NotNil(t, input.Bolt11)
			require.Equal(t, "lnbc1invoice", input.Bolt11.Invoice)
			require.Equal(t, testCase.expectedDescription, *input.Bolt11.Description)
			require.Equal(t, amountSat, *input.Bolt11.AmountSat)
		})
	}
}

func TestParseBip21RequiredPaymentMethods(t *testing.T) {
	t.Parallel()

	bitcoinAddress := breez_sdk_spark.InputTypeBitcoinAddress{
		Field0: breez_sdk_spark.BitcoinAddressDetails{Address: testP2WPKHAddress},
	}
	bolt11Invoice := breez_sdk_spark.InputTypeBolt11Invoice{
		Field0: breez_sdk_spark.Bolt11InvoiceDetails{
			Invoice: breez_sdk_spark.Bolt11Invoice{Bolt11: "lnbc1invoice"},
		},
	}
	bolt12Offer := breez_sdk_spark.InputTypeBolt12Offer{}

	testCases := []struct {
		name                     string
		uri                      string
		paymentMethods           []breez_sdk_spark.InputType
		requiredPaymentInput     string
		requiredPaymentMethod    breez_sdk_spark.InputType
		expectedPaymentInputType string
		expectError              bool
	}{
		{
			name: "required BOLT11 invoice",
			uri:  "bitcoin:" + testP2WPKHAddress + "?req-lightning=lnbc1invoice",
			paymentMethods: []breez_sdk_spark.InputType{
				bitcoinAddress,
				bolt11Invoice,
			},
			requiredPaymentInput:     "lnbc1invoice",
			requiredPaymentMethod:    bolt11Invoice,
			expectedPaymentInputType: paymentInputTypeBolt11,
		},
		{
			name: "required unsupported BOLT12 offer",
			uri:  "bitcoin:" + testP2WPKHAddress + "?req-lno=lno1offer",
			paymentMethods: []breez_sdk_spark.InputType{
				bitcoinAddress,
				bolt12Offer,
			},
			expectError: true,
		},
		{
			name: "required unsupported BOLT12 in lightning parameter",
			uri:  "bitcoin:" + testP2WPKHAddress + "?req-lightning=lno1offer",
			paymentMethods: []breez_sdk_spark.InputType{
				bitcoinAddress,
				bolt12Offer,
			},
			requiredPaymentInput:  "lno1offer",
			requiredPaymentMethod: bolt12Offer,
			expectError:           true,
		},
		{
			name: "optional unsupported method with on-chain fallback",
			uri:  "bitcoin:" + testP2WPKHAddress + "?lno=lno1offer",
			paymentMethods: []breez_sdk_spark.InputType{
				bitcoinAddress,
				bolt12Offer,
			},
			expectedPaymentInputType: paymentInputTypeBitcoinAddress,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			sdk := &testPaymentSDK{}
			sdk.parseInput = func(input string) (breez_sdk_spark.InputType, error) {
				if input == testCase.requiredPaymentInput {
					return testCase.requiredPaymentMethod, nil
				}
				require.Equal(t, testCase.uri, input)
				return breez_sdk_spark.InputTypeBip21{
					Field0: breez_sdk_spark.Bip21Details{
						Uri:            testCase.uri,
						PaymentMethods: testCase.paymentMethods,
					},
				}, nil
			}
			lightning := newActivePaymentTestLightning(t, sdk)

			input, err := lightning.ParsePaymentInput(testCase.uri)
			if testCase.expectError {
				require.ErrorIs(t, err, errLightningInvalidPaymentInput)
				require.Nil(t, input)
				return
			}

			require.NoError(t, err)
			require.Equal(t, testCase.expectedPaymentInputType, input.Type)
		})
	}
}

func TestPrepareBolt11PaymentRequest(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name           string
		amountSat      *uint64
		expectedAmount *big.Int
	}{
		{
			name:           "nil amount",
			amountSat:      nil,
			expectedAmount: nil,
		},
		{
			name:           "non-nil amount",
			amountSat:      func() *uint64 { amount := uint64(123); return &amount }(),
			expectedAmount: big.NewInt(123),
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			request := prepareBolt11PaymentRequest("lnbc1invoice", testCase.amountSat, false)

			require.Equal(t, breez_sdk_spark.PaymentRequestInput{Input: "lnbc1invoice"}, request.PaymentRequest)
			if testCase.expectedAmount == nil {
				require.Nil(t, request.Amount)
				return
			}
			require.NotNil(t, request.Amount)
			require.Equal(t, 0, (*request.Amount).Cmp(testCase.expectedAmount))
		})
	}
}

func TestPrepareLNURLPayRequest(t *testing.T) {
	t.Parallel()

	payRequest := breez_sdk_spark.LnurlPayRequestDetails{
		Callback:    "https://example.com/lnurl-pay",
		MinSendable: 1000,
		MaxSendable: 100000,
		MetadataStr: `[["text/plain","Coffee"]]`,
		Domain:      "example.com",
		Url:         "https://example.com/.well-known/lnurlp/alice",
	}

	request := prepareLNURLPayRequest(payRequest, 123, false)

	require.Equal(t, 0, request.Amount.Cmp(big.NewInt(123)))
	require.Equal(t, payRequest, request.PayRequest)
}

// BOLT11 quotes expose the recipient amount for either SDK fee policy.
func TestPreparedBolt11PaymentFee(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name        string
		response    breez_sdk_spark.PrepareSendPaymentResponse
		expected    *paymentFee
		expectedErr string
	}{
		{
			name: "bolt11 invoice",
			response: breez_sdk_spark.PrepareSendPaymentResponse{
				PaymentMethod: breez_sdk_spark.SendPaymentMethodBolt11Invoice{
					LightningFeeSats: 7,
				},
				Amount: big.NewInt(123),
			},
			expected: &paymentFee{
				AmountSat:     123,
				FeeSat:        7,
				TotalDebitSat: 130,
			},
		},
		{
			name: "bolt11 invoice with fees included",
			response: breez_sdk_spark.PrepareSendPaymentResponse{
				PaymentMethod: breez_sdk_spark.SendPaymentMethodBolt11Invoice{LightningFeeSats: 7},
				Amount:        big.NewInt(123),
				FeePolicy:     breez_sdk_spark.FeePolicyFeesIncluded,
			},
			expected: &paymentFee{AmountSat: 116, FeeSat: 7, TotalDebitSat: 123},
		},
		{
			name: "unsupported payment method",
			response: breez_sdk_spark.PrepareSendPaymentResponse{
				PaymentMethod: breez_sdk_spark.SendPaymentMethodBitcoinAddress{},
				Amount:        big.NewInt(123),
			},
			expectedErr: "Payment method",
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			quote, err := preparedBolt11PaymentFee(testCase.response)

			if testCase.expectedErr != "" {
				require.Error(t, err)
				require.Nil(t, quote)
				require.Contains(t, err.Error(), testCase.expectedErr)
				require.Contains(t, err.Error(), "not supported")
				return
			}

			require.NoError(t, err)
			require.Equal(t, testCase.expected, quote)
		})
	}
}

// LNURL quotes keep recipient amounts separate from the total debit under both fee policies.
func TestPreparedLNURLPayFee(t *testing.T) {
	t.Parallel()

	for _, testCase := range []struct {
		feePolicy breez_sdk_spark.FeePolicy
		expected  paymentFee
	}{
		{breez_sdk_spark.FeePolicyFeesExcluded, paymentFee{AmountSat: 123, FeeSat: 7, TotalDebitSat: 130}},
		{breez_sdk_spark.FeePolicyFeesIncluded, paymentFee{AmountSat: 116, FeeSat: 7, TotalDebitSat: 123}},
	} {
		t.Run(fmt.Sprint(testCase.feePolicy), func(t *testing.T) {
			t.Parallel()
			fee := preparedLNURLPayFee(breez_sdk_spark.PrepareLnurlPayResponse{
				AmountSats: 123,
				FeeSats:    7,
				FeePolicy:  testCase.feePolicy,
			})
			require.Equal(t, &testCase.expected, fee)
		})
	}
}

func TestPrepareBitcoinPaymentRequest(t *testing.T) {
	t.Parallel()

	request := prepareBitcoinPaymentRequest(
		testP2WPKHAddress,
		10_000,
		breez_sdk_spark.FeePolicyFeesIncluded,
	)

	require.Equal(t, breez_sdk_spark.PaymentRequestInput{Input: testP2WPKHAddress}, request.PaymentRequest)
	require.NotNil(t, request.Amount)
	require.Zero(t, (*request.Amount).Cmp(big.NewInt(10_000)))
	require.NotNil(t, request.FeePolicy)
	require.Equal(t, breez_sdk_spark.FeePolicyFeesIncluded, *request.FeePolicy)
}

// Bitcoin quotes deduct the fast fee from included-fee budgets exactly once.
func TestPreparedBitcoinPaymentFee(t *testing.T) {
	t.Parallel()

	feeQuote := breez_sdk_spark.SendOnchainFeeQuote{
		SpeedFast: breez_sdk_spark.SendOnchainSpeedFeeQuote{
			UserFeeSat:        700,
			L1BroadcastFeeSat: 300,
		},
	}

	testCases := []struct {
		name           string
		feePolicy      breez_sdk_spark.FeePolicy
		expectedAmount uint64
		expectedDebit  uint64
	}{
		{
			name:           "fees included",
			feePolicy:      breez_sdk_spark.FeePolicyFeesIncluded,
			expectedAmount: 9_000,
			expectedDebit:  10_000,
		},
		{
			name:           "fees excluded",
			feePolicy:      breez_sdk_spark.FeePolicyFeesExcluded,
			expectedAmount: 10_000,
			expectedDebit:  11_000,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			fee, err := preparedBitcoinPaymentFee(breez_sdk_spark.PrepareSendPaymentResponse{
				PaymentMethod: breez_sdk_spark.SendPaymentMethodBitcoinAddress{FeeQuote: feeQuote},
				Amount:        big.NewInt(10_000),
				FeePolicy:     testCase.feePolicy,
			})

			require.NoError(t, err)
			require.Equal(t, testCase.expectedAmount, fee.AmountSat)
			require.Equal(t, uint64(1_000), fee.FeeSat)
			require.Equal(t, testCase.expectedDebit, fee.TotalDebitSat)
		})
	}
}

type testPaymentSDK struct {
	breezSDK

	balanceSats           uint64
	getPayment            func(breez_sdk_spark.GetPaymentRequest) (breez_sdk_spark.GetPaymentResponse, error)
	parseInput            func(string) (breez_sdk_spark.InputType, error)
	prepareSend           func(breez_sdk_spark.PrepareSendPaymentRequest) (breez_sdk_spark.PrepareSendPaymentResponse, error)
	prepareLNURLPay       func(breez_sdk_spark.PrepareLnurlPayRequest) (breez_sdk_spark.PrepareLnurlPayResponse, error)
	send                  func(breez_sdk_spark.SendPaymentRequest) (breez_sdk_spark.SendPaymentResponse, error)
	lnurlPay              func(breez_sdk_spark.LnurlPayRequest) (breez_sdk_spark.LnurlPayResponse, error)
	listUnclaimedDeposits func(breez_sdk_spark.ListUnclaimedDepositsRequest) (breez_sdk_spark.ListUnclaimedDepositsResponse, error)
	claimDeposit          func(breez_sdk_spark.ClaimDepositRequest) (breez_sdk_spark.ClaimDepositResponse, error)
	refundDeposit         func(breez_sdk_spark.RefundDepositRequest) (breez_sdk_spark.RefundDepositResponse, error)
	recommendedFees       func() (breez_sdk_spark.RecommendedFees, error)
	disconnectCalled      bool
	destroyCalled         bool
}

func (sdk *testPaymentSDK) GetInfo(breez_sdk_spark.GetInfoRequest) (breez_sdk_spark.GetInfoResponse, error) {
	return breez_sdk_spark.GetInfoResponse{BalanceSats: sdk.balanceSats}, nil
}

func (sdk *testPaymentSDK) GetPayment(request breez_sdk_spark.GetPaymentRequest) (breez_sdk_spark.GetPaymentResponse, error) {
	if sdk.getPayment != nil {
		return sdk.getPayment(request)
	}
	return breez_sdk_spark.GetPaymentResponse{}, breez_sdk_spark.NewSdkErrorStorageError("Underlying implementation error: Query returned no rows")
}

func (sdk *testPaymentSDK) Parse(input string) (breez_sdk_spark.InputType, error) {
	return sdk.parseInput(input)
}

func (sdk *testPaymentSDK) PrepareSendPayment(
	request breez_sdk_spark.PrepareSendPaymentRequest,
) (breez_sdk_spark.PrepareSendPaymentResponse, error) {
	return sdk.prepareSend(request)
}

func (sdk *testPaymentSDK) SendPayment(
	request breez_sdk_spark.SendPaymentRequest,
) (breez_sdk_spark.SendPaymentResponse, error) {
	return sdk.send(request)
}

func (sdk *testPaymentSDK) PrepareLnurlPay(
	request breez_sdk_spark.PrepareLnurlPayRequest,
) (breez_sdk_spark.PrepareLnurlPayResponse, error) {
	return sdk.prepareLNURLPay(request)
}

func (sdk *testPaymentSDK) LnurlPay(
	request breez_sdk_spark.LnurlPayRequest,
) (breez_sdk_spark.LnurlPayResponse, error) {
	return sdk.lnurlPay(request)
}

func (sdk *testPaymentSDK) ListUnclaimedDeposits(
	request breez_sdk_spark.ListUnclaimedDepositsRequest,
) (breez_sdk_spark.ListUnclaimedDepositsResponse, error) {
	return sdk.listUnclaimedDeposits(request)
}

func (sdk *testPaymentSDK) ClaimDeposit(
	request breez_sdk_spark.ClaimDepositRequest,
) (breez_sdk_spark.ClaimDepositResponse, error) {
	return sdk.claimDeposit(request)
}

func (sdk *testPaymentSDK) RefundDeposit(
	request breez_sdk_spark.RefundDepositRequest,
) (breez_sdk_spark.RefundDepositResponse, error) {
	return sdk.refundDeposit(request)
}

func (sdk *testPaymentSDK) RecommendedFees() (breez_sdk_spark.RecommendedFees, error) {
	return sdk.recommendedFees()
}

func (sdk *testPaymentSDK) Disconnect() error {
	sdk.disconnectCalled = true
	return nil
}

func (sdk *testPaymentSDK) Destroy() {
	sdk.destroyCalled = true
}

func newActivePaymentTestLightning(t *testing.T, sdk *testPaymentSDK) *Lightning {
	t.Helper()
	return newActivePaymentTestLightningWithConfigFilename(t, sdk, test.TstTempFile("lightningConfig"))
}

func newActivePaymentTestLightningWithConfigFilename(
	t *testing.T,
	sdk *testPaymentSDK,
	lightningConfigFilename string,
) *Lightning {
	t.Helper()

	lightning := newTestLightningWithConfigFilename(t, nil, lightningConfigFilename)
	displayLightning := makeTestLightning()
	lightning.btcCoin = displayLightning.btcCoin
	lightning.ratesUpdater = displayLightning.ratesUpdater
	require.NoError(t, lightning.SetAccount(&config.LightningAccountConfig{
		Seed:            "test mnemonic",
		RootFingerprint: []byte{0xde, 0xad, 0xbe, 0xef},
		Code:            "v0-deadbeef-ln-0",
		Number:          0,
	}))
	lightning.sdkService = sdk
	lightning.setSDKStatus(SDKStatusReady)
	lightning.getAccount = func(accountCode accountsTypes.Code) (accounts.Interface, error) {
		require.Equal(t, testCloseWithdrawDestinationAccountCode, accountCode)
		return testCloseWithdrawAccount(), nil
	}
	lightning.getReceiveScriptType = func(accountCode accountsTypes.Code) (*signing.ScriptType, error) {
		require.Equal(t, testCloseWithdrawDestinationAccountCode, accountCode)
		scriptType := signing.ScriptTypeP2TR
		return &scriptType, nil
	}
	return lightning
}

func TestOnChainDestinationAddressReadsCurrentPreference(t *testing.T) {
	lightning := newActivePaymentTestLightning(t, &testPaymentSDK{})
	var scriptType *signing.ScriptType
	var lookupErr error
	lightning.getReceiveScriptType = func(accountCode accountsTypes.Code) (*signing.ScriptType, error) {
		require.Equal(t, testCloseWithdrawDestinationAccountCode, accountCode)
		return scriptType, lookupErr
	}

	address, err := lightning.onChainDestinationAddress(testCloseWithdrawDestinationAccountCode)
	require.NoError(t, err)
	require.Equal(t, testP2WPKHAddress, address)

	p2tr := signing.ScriptTypeP2TR
	scriptType = &p2tr
	address, err = lightning.onChainDestinationAddress(testCloseWithdrawDestinationAccountCode)
	require.NoError(t, err)
	require.Equal(t, testP2TRAddress, address)

	lookupErr = errors.New("snapshot unavailable")
	_, err = lightning.onChainDestinationAddress(testCloseWithdrawDestinationAccountCode)
	require.ErrorIs(t, err, lookupErr)
}

func testBitcoinPrepareResponse(feeSat uint64) breez_sdk_spark.PrepareSendPaymentResponse {
	return breez_sdk_spark.PrepareSendPaymentResponse{
		PaymentMethod: breez_sdk_spark.SendPaymentMethodBitcoinAddress{
			FeeQuote: breez_sdk_spark.SendOnchainFeeQuote{
				SpeedFast: breez_sdk_spark.SendOnchainSpeedFeeQuote{
					UserFeeSat:        feeSat - 1,
					L1BroadcastFeeSat: 1,
				},
			},
		},
		Amount:    big.NewInt(10_000),
		FeePolicy: breez_sdk_spark.FeePolicyFeesIncluded,
	}
}

func testLNURLPayDetails() breez_sdk_spark.LnurlPayRequestDetails {
	return breez_sdk_spark.LnurlPayRequestDetails{
		Callback:    "https://example.com/lnurl/callback",
		MinSendable: 1_000,
		MaxSendable: 1_000_000,
		Domain:      "example.com",
		Url:         "https://example.com/.well-known/lnurlp/alice",
	}
}

func testLNURLPaymentSDK(
	t *testing.T,
	pay func(breez_sdk_spark.LnurlPayRequest) (breez_sdk_spark.LnurlPayResponse, error),
) *testPaymentSDK {
	t.Helper()
	details := testLNURLPayDetails()
	return &testPaymentSDK{
		balanceSats: 1_000,
		parseInput: func(input string) (breez_sdk_spark.InputType, error) {
			require.Equal(t, "alice@example.com", input)
			return breez_sdk_spark.InputTypeLnurlPay{Field0: details}, nil
		},
		prepareLNURLPay: func(request breez_sdk_spark.PrepareLnurlPayRequest) (breez_sdk_spark.PrepareLnurlPayResponse, error) {
			require.Zero(t, request.Amount.Cmp(big.NewInt(100)))
			return breez_sdk_spark.PrepareLnurlPayResponse{
				AmountSats: 100,
				FeeSats:    2,
				PayRequest: details,
			}, nil
		},
		lnurlPay: pay,
	}
}

// New BOLT11 reviews get distinct UUIDs; fee refreshes retain the original key even after funds moved.
func TestPrepareBolt11PaymentIdempotencyKey(t *testing.T) {
	t.Parallel()
	sdk := &testPaymentSDK{
		balanceSats: 1_000,
		prepareSend: func(breez_sdk_spark.PrepareSendPaymentRequest) (breez_sdk_spark.PrepareSendPaymentResponse, error) {
			return breez_sdk_spark.PrepareSendPaymentResponse{
				Amount: big.NewInt(100), PaymentMethod: breez_sdk_spark.SendPaymentMethodBolt11Invoice{LightningFeeSats: 2},
			}, nil
		},
	}
	lightning := newActivePaymentTestLightning(t, sdk)
	request := preparePaymentRequest{Type: paymentInputTypeBolt11, PaymentInput: "lnbc1invoice"}
	firstFee, err := lightning.PreparePayment(request)
	require.NoError(t, err)
	key, err := uuid.Parse(firstFee.IdempotencyKey)
	require.NoError(t, err)
	require.NotEqual(t, uuid.Nil, key)

	newFee, err := lightning.PreparePayment(request)
	require.NoError(t, err)
	require.NotEqual(t, firstFee.IdempotencyKey, newFee.IdempotencyKey)

	sdk.balanceSats = 0
	fee, err := lightning.PreparePayment(request)
	require.ErrorIs(t, err, errLightningInsufficientFunds)
	require.Empty(t, fee.IdempotencyKey)

	request.IdempotencyKey = firstFee.IdempotencyKey
	repreparedFee, err := lightning.PreparePayment(request)
	require.NoError(t, err)
	require.Equal(t, firstFee, repreparedFee)
}

// Fee reapproval and a lost send response must keep the same BOLT11 transfer identity, including
// when the original attempt consumed the balance. Fixed invoices must still omit the SDK amount.
func TestSendBolt11PaymentReusesIdempotencyKey(t *testing.T) {
	t.Parallel()
	amountSat := uint64(100)
	for _, testCase := range []struct {
		name      string
		amountSat *uint64
		sendAll   bool
	}{
		{name: "fixed amount"},
		{name: "amountless", amountSat: &amountSat},
		{name: "send all", amountSat: &amountSat, sendAll: true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			feeSat := uint64(2)
			responseLost := errors.New("send response lost")
			var sentKeys []string
			sdk := &testPaymentSDK{balanceSats: 1_000}
			sdk.prepareSend = func(request breez_sdk_spark.PrepareSendPaymentRequest) (breez_sdk_spark.PrepareSendPaymentResponse, error) {
				require.Equal(t, prepareBolt11PaymentRequest("lnbc1invoice", testCase.amountSat, testCase.sendAll), request)
				return breez_sdk_spark.PrepareSendPaymentResponse{
					Amount: big.NewInt(100), FeePolicy: *request.FeePolicy,
					PaymentMethod: breez_sdk_spark.SendPaymentMethodBolt11Invoice{LightningFeeSats: feeSat},
				}, nil
			}
			sdk.send = func(request breez_sdk_spark.SendPaymentRequest) (breez_sdk_spark.SendPaymentResponse, error) {
				require.NotNil(t, request.IdempotencyKey)
				sentKeys = append(sentKeys, *request.IdempotencyKey)
				require.NotNil(t, request.Options)
				require.Equal(t, breez_sdk_spark.SendPaymentOptionsBolt11Invoice{PreferSpark: false}, *request.Options)
				sdk.balanceSats = 0
				if len(sentKeys) == 1 {
					return breez_sdk_spark.SendPaymentResponse{}, responseLost
				}
				return breez_sdk_spark.SendPaymentResponse{
					Payment: breez_sdk_spark.Payment{Status: breez_sdk_spark.PaymentStatusPending},
				}, nil
			}
			lightning := newActivePaymentTestLightning(t, sdk)
			prepareRequest := preparePaymentRequest{
				Type: paymentInputTypeBolt11, PaymentInput: "lnbc1invoice",
				AmountSat: testCase.amountSat, SendAll: testCase.sendAll,
			}
			quote, err := lightning.PreparePayment(prepareRequest)
			require.NoError(t, err)
			require.NotEmpty(t, quote.IdempotencyKey)
			request := sendPaymentRequest{
				Type: paymentInputTypeBolt11, PaymentInput: prepareRequest.PaymentInput,
				AmountSat: testCase.amountSat, SendAll: testCase.sendAll,
				ApprovedFeeSat: quote.FeeSat, IdempotencyKey: quote.IdempotencyKey,
			}
			feeSat++
			require.ErrorIs(t, lightning.SendPayment(request), errPaymentApprovalRequired)
			require.Empty(t, sentKeys)

			prepareRequest.IdempotencyKey = quote.IdempotencyKey
			updatedQuote, err := lightning.PreparePayment(prepareRequest)
			require.NoError(t, err)
			require.Equal(t, quote.IdempotencyKey, updatedQuote.IdempotencyKey)
			request.ApprovedFeeSat = updatedQuote.FeeSat
			require.ErrorIs(t, lightning.SendPayment(request), responseLost)
			require.NoError(t, lightning.SendPayment(request))
			require.Equal(t, []string{quote.IdempotencyKey, quote.IdempotencyKey}, sentKeys)
		})
	}
}

// A missing BOLT11 key must fail before any SDK prepare or send can create a fresh transfer.
func TestSendBolt11PaymentRequiresIdempotencyKey(t *testing.T) {
	t.Parallel()
	sdk := &testPaymentSDK{
		prepareSend: func(breez_sdk_spark.PrepareSendPaymentRequest) (breez_sdk_spark.PrepareSendPaymentResponse, error) {
			t.Fatal("payment must not be prepared without an idempotency key")
			return breez_sdk_spark.PrepareSendPaymentResponse{}, nil
		},
		send: func(breez_sdk_spark.SendPaymentRequest) (breez_sdk_spark.SendPaymentResponse, error) {
			t.Fatal("payment must not be sent without an idempotency key")
			return breez_sdk_spark.SendPaymentResponse{}, nil
		},
	}
	lightning := newActivePaymentTestLightning(t, sdk)
	err := lightning.SendPayment(sendPaymentRequest{Type: paymentInputTypeBolt11, PaymentInput: "lnbc1invoice"})
	require.ErrorIs(t, err, errLightningInvalidPaymentInput)
}

// Stored attempts bypass preparation even if the fee service is unavailable. Both stored and
// returned payments must report failures, while pending/completed payments remain accepted.
func TestSendBolt11PaymentStatus(t *testing.T) {
	t.Parallel()
	for _, stored := range []bool{true, false} {
		for _, status := range []breez_sdk_spark.PaymentStatus{
			breez_sdk_spark.PaymentStatusCompleted,
			breez_sdk_spark.PaymentStatusPending,
			breez_sdk_spark.PaymentStatusFailed,
		} {
			t.Run(fmt.Sprintf("stored=%v/status=%d", stored, status), func(t *testing.T) {
				t.Parallel()
				const key = "00000000-0000-4000-8000-000000000001"
				payment := breez_sdk_spark.Payment{Id: key, Status: status}
				prepared, sent := false, false
				sdk := &testPaymentSDK{
					prepareSend: func(breez_sdk_spark.PrepareSendPaymentRequest) (breez_sdk_spark.PrepareSendPaymentResponse, error) {
						prepared = true
						if stored {
							return breez_sdk_spark.PrepareSendPaymentResponse{}, errors.New("fee service unavailable")
						}
						return breez_sdk_spark.PrepareSendPaymentResponse{
							Amount:        big.NewInt(100),
							PaymentMethod: breez_sdk_spark.SendPaymentMethodBolt11Invoice{LightningFeeSats: 1},
						}, nil
					},
					send: func(request breez_sdk_spark.SendPaymentRequest) (breez_sdk_spark.SendPaymentResponse, error) {
						sent = true
						require.Equal(t, key, *request.IdempotencyKey)
						return breez_sdk_spark.SendPaymentResponse{Payment: payment}, nil
					},
				}
				if stored {
					sdk.getPayment = func(request breez_sdk_spark.GetPaymentRequest) (breez_sdk_spark.GetPaymentResponse, error) {
						require.Equal(t, key, request.PaymentId)
						return breez_sdk_spark.GetPaymentResponse{Payment: payment}, nil
					}
				}
				lightning := newActivePaymentTestLightning(t, sdk)
				err := lightning.SendPayment(sendPaymentRequest{
					Type: paymentInputTypeBolt11, PaymentInput: "lnbc1invoice",
					ApprovedFeeSat: 1, IdempotencyKey: key,
				})
				if status == breez_sdk_spark.PaymentStatusFailed {
					require.ErrorIs(t, err, errLightningPaymentFailed)
				} else {
					require.NoError(t, err)
				}
				require.Equal(t, !stored, prepared)
				require.Equal(t, !stored, sent)
			})
		}
	}
}

// An unsuccessful lookup must not be mistaken for an absent payment and start another attempt.
func TestSendBolt11PaymentLookupError(t *testing.T) {
	t.Parallel()
	lookupError := errors.New("storage unavailable")
	sdk := &testPaymentSDK{
		getPayment: func(breez_sdk_spark.GetPaymentRequest) (breez_sdk_spark.GetPaymentResponse, error) {
			return breez_sdk_spark.GetPaymentResponse{}, lookupError
		},
		prepareSend: func(breez_sdk_spark.PrepareSendPaymentRequest) (breez_sdk_spark.PrepareSendPaymentResponse, error) {
			t.Fatal("a failed lookup must not reach preparation")
			return breez_sdk_spark.PrepareSendPaymentResponse{}, nil
		},
	}
	lightning := newActivePaymentTestLightning(t, sdk)
	err := lightning.SendPayment(sendPaymentRequest{
		Type: paymentInputTypeBolt11, PaymentInput: "lnbc1invoice",
		IdempotencyKey: "00000000-0000-4000-8000-000000000001",
	})
	require.ErrorIs(t, err, lookupError)
}

func TestPrepareLNURLPaymentIdempotencyKey(t *testing.T) {
	t.Parallel()

	sdk := testLNURLPaymentSDK(t, func(breez_sdk_spark.LnurlPayRequest) (breez_sdk_spark.LnurlPayResponse, error) {
		t.Fatal("prepare must not send payment")
		return breez_sdk_spark.LnurlPayResponse{}, nil
	})
	lightning := newActivePaymentTestLightning(t, sdk)
	amountSat := uint64(100)

	firstFee, err := lightning.PreparePayment(preparePaymentRequest{
		Type: paymentInputTypeLNURLPay, PaymentInput: "alice@example.com", AmountSat: &amountSat,
	})
	require.NoError(t, err)
	firstKey, err := uuid.Parse(firstFee.IdempotencyKey)
	require.NoError(t, err)
	require.NotEqual(t, uuid.Nil, firstKey)

	sdk.balanceSats = 0
	repreparedFee, err := lightning.PreparePayment(preparePaymentRequest{
		Type:           paymentInputTypeLNURLPay,
		PaymentInput:   "alice@example.com",
		AmountSat:      &amountSat,
		IdempotencyKey: firstFee.IdempotencyKey,
	})
	require.NoError(t, err)
	require.Equal(t, firstFee.IdempotencyKey, repreparedFee.IdempotencyKey)

	sdk.balanceSats = 1_000
	newFee, err := lightning.PreparePayment(preparePaymentRequest{
		Type: paymentInputTypeLNURLPay, PaymentInput: "alice@example.com", AmountSat: &amountSat,
	})
	require.NoError(t, err)
	require.NotEqual(t, firstFee.IdempotencyKey, newFee.IdempotencyKey)
}

func TestSendLNURLPaymentReusesIdempotencyKey(t *testing.T) {
	t.Parallel()

	const idempotencyKey = "client-selected-retry-key"
	responseLost := errors.New("response lost")
	payCalls := 0
	sdk := testLNURLPaymentSDK(t, func(request breez_sdk_spark.LnurlPayRequest) (breez_sdk_spark.LnurlPayResponse, error) {
		payCalls++
		require.NotNil(t, request.IdempotencyKey)
		require.Equal(t, idempotencyKey, *request.IdempotencyKey)
		if payCalls == 1 {
			return breez_sdk_spark.LnurlPayResponse{}, responseLost
		}
		return breez_sdk_spark.LnurlPayResponse{}, nil
	})
	sdk.balanceSats = 0
	lightning := newActivePaymentTestLightning(t, sdk)
	amountSat := uint64(100)
	request := sendPaymentRequest{
		Type:           paymentInputTypeLNURLPay,
		PaymentInput:   "alice@example.com",
		AmountSat:      &amountSat,
		ApprovedFeeSat: 2,
		IdempotencyKey: idempotencyKey,
	}

	require.ErrorIs(t, lightning.SendPayment(request), responseLost)
	require.NoError(t, lightning.SendPayment(request))
	require.Equal(t, 2, payCalls)
}

func TestSendLNURLPaymentRequiresIdempotencyKey(t *testing.T) {
	t.Parallel()

	sdk := testLNURLPaymentSDK(t, func(breez_sdk_spark.LnurlPayRequest) (breez_sdk_spark.LnurlPayResponse, error) {
		t.Fatal("payment must not be sent without an idempotency key")
		return breez_sdk_spark.LnurlPayResponse{}, nil
	})
	lightning := newActivePaymentTestLightning(t, sdk)
	amountSat := uint64(100)

	err := lightning.SendPayment(sendPaymentRequest{
		Type:           paymentInputTypeLNURLPay,
		PaymentInput:   "alice@example.com",
		AmountSat:      &amountSat,
		ApprovedFeeSat: 2,
	})

	require.ErrorIs(t, err, errLightningInvalidPaymentInput)
}

func testTopUpClaimError(requiredFeeSat uint64) *breez_sdk_spark.DepositClaimError {
	claimError := breez_sdk_spark.DepositClaimError(breez_sdk_spark.DepositClaimErrorMaxDepositClaimFeeExceeded{
		Tx:              "deposit-txid",
		Vout:            1,
		RequiredFeeSats: requiredFeeSat,
	})
	return &claimError
}

func testUnclaimedDeposit(requiredFeeSat uint64) breez_sdk_spark.DepositInfo {
	return breez_sdk_spark.DepositInfo{
		Txid:       "deposit-txid",
		Vout:       1,
		AmountSats: 10_000,
		IsMature:   true,
		ClaimError: testTopUpClaimError(requiredFeeSat),
	}
}

// TestClaimTopUp checks the approved fee ceiling without a proportional allowance and uses the
// returned payment status to determine the outcome. The SDK's Settled variant can contain a pending
// or failed payment, so the variant alone must not cause the app to report that funds are available.
func TestClaimTopUp(t *testing.T) {
	t.Parallel()

	for _, testCase := range []struct {
		name            string
		status          breez_sdk_spark.PaymentStatus
		expectedOutcome string
		expectedError   error
	}{
		{
			name:            "completed",
			status:          breez_sdk_spark.PaymentStatusCompleted,
			expectedOutcome: "settled",
		},
		{
			name:            "pending",
			status:          breez_sdk_spark.PaymentStatusPending,
			expectedOutcome: "submitted",
		},
		{
			name:          "failed",
			status:        breez_sdk_spark.PaymentStatusFailed,
			expectedError: errLightningTopUpClaimFailed,
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			sdk := &testPaymentSDK{}
			sdk.listUnclaimedDeposits = func(breez_sdk_spark.ListUnclaimedDepositsRequest) (breez_sdk_spark.ListUnclaimedDepositsResponse, error) {
				return breez_sdk_spark.ListUnclaimedDepositsResponse{
					Deposits: []breez_sdk_spark.DepositInfo{
						testUnclaimedDeposit(123),
					},
				}, nil
			}
			sdk.claimDeposit = func(request breez_sdk_spark.ClaimDepositRequest) (breez_sdk_spark.ClaimDepositResponse, error) {
				require.Equal(t, "deposit-txid", request.Txid)
				require.Equal(t, uint32(1), request.Vout)
				require.NotNil(t, request.MaxFee)
				require.Nil(t, request.MaxFee.ProportionalPpm)
				maxFee, ok := request.MaxFee.Onchain.(breez_sdk_spark.MaxOnchainFeeFixed)
				require.True(t, ok)
				require.Equal(t, uint64(123), maxFee.Amount)
				details := breez_sdk_spark.PaymentDetails(breez_sdk_spark.PaymentDetailsDeposit{TxId: "claim-txid"})
				return breez_sdk_spark.ClaimDepositResponse{
					Outcome: breez_sdk_spark.ClaimDepositOutcomeSettled{
						Payment: breez_sdk_spark.Payment{Status: testCase.status, Details: &details},
					},
				}, nil
			}
			lightning := newActivePaymentTestLightning(t, sdk)

			result, err := lightning.ClaimTopUp("bitcoin-deposit:deposit-txid:1", 123)

			if testCase.expectedError != nil {
				require.ErrorIs(t, err, testCase.expectedError)
				require.Nil(t, result)
				return
			}
			require.NoError(t, err)
			require.Equal(t, "claim-txid", result.TxID)
			require.Equal(t, testCase.expectedOutcome, result.ClaimOutcome)
		})
	}
}

// TestClaimTopUpPending keeps submitted and deferred outcomes distinct so neither is reported as
// a settled claim, even though both SDK calls succeed without a payment yet.
func TestClaimTopUpPending(t *testing.T) {
	t.Parallel()

	for _, testCase := range []struct {
		name    string
		outcome breez_sdk_spark.ClaimDepositOutcome
	}{
		{
			name:    "submitted",
			outcome: breez_sdk_spark.ClaimDepositOutcomeSubmitted{},
		},
		{
			name: "deferred",
			outcome: breez_sdk_spark.ClaimDepositOutcomeDeferred{
				Reason: breez_sdk_spark.ClaimDeferredReasonNoEarlyClaimAvailable{},
			},
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			sdk := &testPaymentSDK{}
			sdk.listUnclaimedDeposits = func(breez_sdk_spark.ListUnclaimedDepositsRequest) (breez_sdk_spark.ListUnclaimedDepositsResponse, error) {
				return breez_sdk_spark.ListUnclaimedDepositsResponse{
					Deposits: []breez_sdk_spark.DepositInfo{
						testUnclaimedDeposit(123),
					},
				}, nil
			}
			sdk.claimDeposit = func(breez_sdk_spark.ClaimDepositRequest) (breez_sdk_spark.ClaimDepositResponse, error) {
				return breez_sdk_spark.ClaimDepositResponse{Outcome: testCase.outcome}, nil
			}
			lightning := newActivePaymentTestLightning(t, sdk)

			result, err := lightning.ClaimTopUp("bitcoin-deposit:deposit-txid:1", 123)

			require.NoError(t, err)
			require.Empty(t, result.TxID)
			require.Equal(t, testCase.name, result.ClaimOutcome)
		})
	}
}

func TestClaimTopUpRejectsIncreasedFee(t *testing.T) {
	t.Parallel()

	sdk := &testPaymentSDK{}
	sdk.listUnclaimedDeposits = func(breez_sdk_spark.ListUnclaimedDepositsRequest) (breez_sdk_spark.ListUnclaimedDepositsResponse, error) {
		return breez_sdk_spark.ListUnclaimedDepositsResponse{
			Deposits: []breez_sdk_spark.DepositInfo{
				testUnclaimedDeposit(124),
			},
		}, nil
	}
	sdk.claimDeposit = func(breez_sdk_spark.ClaimDepositRequest) (breez_sdk_spark.ClaimDepositResponse, error) {
		t.Fatal("unapproved fee must not claim deposit")
		return breez_sdk_spark.ClaimDepositResponse{}, nil
	}
	lightning := newActivePaymentTestLightning(t, sdk)

	result, err := lightning.ClaimTopUp("bitcoin-deposit:deposit-txid:1", 123)

	require.Nil(t, result)
	require.Equal(t, errPaymentApprovalRequired, errp.Cause(err))
}

// TestTopUpTooSmallToClaim keeps undersized deposits unclaimable without blocking a refund.
// The payment must omit a claim fee so the UI disables claiming, and direct claim requests must
// also be rejected before reaching the SDK.
func TestTopUpTooSmallToClaim(t *testing.T) {
	t.Parallel()

	claimError := breez_sdk_spark.DepositClaimError(breez_sdk_spark.DepositClaimErrorDepositTooSmall{
		Tx:   "deposit-txid",
		Vout: 1,
	})
	deposit := testUnclaimedDeposit(0)
	deposit.ClaimError = &claimError
	deposit.AmountSats = 1000
	sdk := &testPaymentSDK{}
	sdk.listUnclaimedDeposits = func(breez_sdk_spark.ListUnclaimedDepositsRequest) (breez_sdk_spark.ListUnclaimedDepositsResponse, error) {
		return breez_sdk_spark.ListUnclaimedDepositsResponse{
			Deposits: []breez_sdk_spark.DepositInfo{deposit},
		}, nil
	}
	sdk.claimDeposit = func(breez_sdk_spark.ClaimDepositRequest) (breez_sdk_spark.ClaimDepositResponse, error) {
		t.Fatal("undersized deposit must not be claimed")
		return breez_sdk_spark.ClaimDepositResponse{}, nil
	}
	sdk.recommendedFees = func() (breez_sdk_spark.RecommendedFees, error) {
		return breez_sdk_spark.RecommendedFees{FastestFee: 2}, nil
	}
	sdk.refundDeposit = func(request breez_sdk_spark.RefundDepositRequest) (breez_sdk_spark.RefundDepositResponse, error) {
		require.Equal(t, deposit.Txid, request.Txid)
		require.Equal(t, deposit.Vout, request.Vout)
		require.Equal(t, testP2TRAddress, request.DestinationAddress)
		return breez_sdk_spark.RefundDepositResponse{TxId: "refund-txid"}, nil
	}
	lightning := newActivePaymentTestLightning(t, sdk)

	payment := lightning.toBitcoinDepositPayment(deposit)
	require.Equal(t, accounts.TxStatusFailed, payment.Status)
	require.Equal(t, bitcoinDepositStateUnclaimed, payment.BitcoinDeposit.State)
	require.Nil(t, payment.BitcoinDeposit.ClaimFee)
	require.Nil(t, payment.BitcoinDeposit.ClaimFeeSat)

	result, err := lightning.ClaimTopUp(payment.ID, 0)
	require.Nil(t, result)
	require.ErrorContains(t, err, "Deposit too small to claim")

	result, err = lightning.RefundTopUp(payment.ID, testCloseWithdrawDestinationAccountCode, 2)
	require.NoError(t, err)
	require.Equal(t, "refund-txid", result.TxID)
}

func TestClaimTopUpRejectsMissingDeposit(t *testing.T) {
	t.Parallel()

	sdk := &testPaymentSDK{}
	sdk.listUnclaimedDeposits = func(breez_sdk_spark.ListUnclaimedDepositsRequest) (breez_sdk_spark.ListUnclaimedDepositsResponse, error) {
		return breez_sdk_spark.ListUnclaimedDepositsResponse{}, nil
	}
	sdk.claimDeposit = func(breez_sdk_spark.ClaimDepositRequest) (breez_sdk_spark.ClaimDepositResponse, error) {
		t.Fatal("missing deposit must not be claimed")
		return breez_sdk_spark.ClaimDepositResponse{}, nil
	}
	lightning := newActivePaymentTestLightning(t, sdk)

	result, err := lightning.ClaimTopUp("bitcoin-deposit:deposit-txid:1", 123)

	require.Nil(t, result)
	require.ErrorContains(t, err, "unclaimed deposit not found")
}

// TestRefundTopUp verifies the deposit, destination, and fastest recommended fee sent to the SDK,
// and returns the refund transaction ID. A lower minimum fee must not override the fastest fee.
func TestRefundTopUp(t *testing.T) {
	t.Parallel()

	sdk := &testPaymentSDK{}
	sdk.listUnclaimedDeposits = func(breez_sdk_spark.ListUnclaimedDepositsRequest) (breez_sdk_spark.ListUnclaimedDepositsResponse, error) {
		return breez_sdk_spark.ListUnclaimedDepositsResponse{
			Deposits: []breez_sdk_spark.DepositInfo{
				testUnclaimedDeposit(123),
			},
		}, nil
	}
	sdk.recommendedFees = func() (breez_sdk_spark.RecommendedFees, error) {
		return breez_sdk_spark.RecommendedFees{FastestFee: 12, MinimumFee: 2}, nil
	}
	sdk.refundDeposit = func(request breez_sdk_spark.RefundDepositRequest) (breez_sdk_spark.RefundDepositResponse, error) {
		require.Equal(t, "deposit-txid", request.Txid)
		require.Equal(t, uint32(1), request.Vout)
		require.Equal(t, testP2TRAddress, request.DestinationAddress)
		fee, ok := request.Fee.(breez_sdk_spark.FeeRate)
		require.True(t, ok)
		require.Equal(t, uint64(12), fee.SatPerVbyte)
		return breez_sdk_spark.RefundDepositResponse{TxId: "refund-txid"}, nil
	}
	lightning := newActivePaymentTestLightning(t, sdk)

	result, err := lightning.RefundTopUp("bitcoin-deposit:deposit-txid:1", testCloseWithdrawDestinationAccountCode, 12)

	require.NoError(t, err)
	require.Equal(t, "refund-txid", result.TxID)
}

func TestRefundTopUpRejectsDepositBeingClaimed(t *testing.T) {
	t.Parallel()

	sdk := &testPaymentSDK{}
	sdk.listUnclaimedDeposits = func(breez_sdk_spark.ListUnclaimedDepositsRequest) (breez_sdk_spark.ListUnclaimedDepositsResponse, error) {
		return breez_sdk_spark.ListUnclaimedDepositsResponse{
			Deposits: []breez_sdk_spark.DepositInfo{
				{
					Txid:       "deposit-txid",
					Vout:       1,
					AmountSats: 10_000,
					IsMature:   true,
				},
			},
		}, nil
	}
	sdk.refundDeposit = func(breez_sdk_spark.RefundDepositRequest) (breez_sdk_spark.RefundDepositResponse, error) {
		t.Fatal("deposit being claimed must not be refunded")
		return breez_sdk_spark.RefundDepositResponse{}, nil
	}
	lightning := newActivePaymentTestLightning(t, sdk)

	result, err := lightning.RefundTopUp(
		"bitcoin-deposit:deposit-txid:1",
		testCloseWithdrawDestinationAccountCode,
		123,
	)

	require.Nil(t, result)
	require.ErrorContains(t, err, "deposit is no longer unclaimed")
}

// TestTopUpRecoveryRejectsTakenDeposits prevents stale recovery screens from claiming or refunding
// a deposit whose early claim is submitted or settled, even when an old claim error remains.
func TestTopUpRecoveryRejectsTakenDeposits(t *testing.T) {
	for _, status := range []breez_sdk_spark.InstantClaimStatus{
		breez_sdk_spark.InstantClaimStatusSubmitted{ClaimId: "claim-id"},
		breez_sdk_spark.InstantClaimStatusClaimed{},
	} {
		t.Run(fmt.Sprintf("%T", status), func(t *testing.T) {
			deposit := testUnclaimedDeposit(123)
			deposit.IsMature = false
			deposit.InstantClaimStatus = &status
			sdk := &testPaymentSDK{
				listUnclaimedDeposits: func(breez_sdk_spark.ListUnclaimedDepositsRequest) (breez_sdk_spark.ListUnclaimedDepositsResponse, error) {
					return breez_sdk_spark.ListUnclaimedDepositsResponse{Deposits: []breez_sdk_spark.DepositInfo{deposit}}, nil
				},
			}
			lightning := newActivePaymentTestLightning(t, sdk)

			result, err := lightning.ClaimTopUp(bitcoinDepositPaymentID(deposit), 123)
			require.Error(t, err)
			require.Nil(t, result)
			result, err = lightning.RefundTopUp(bitcoinDepositPaymentID(deposit), testCloseWithdrawDestinationAccountCode, 12)
			require.Error(t, err)
			require.Nil(t, result)
		})
	}
}

// TestRefundTopUpRetriesBroadcastFailure simulates the SDK storing a refund before broadcast fails.
// The backend reports the signed refund as accepted. It blocks claims but permits
// an approved refund retry, and both attempts refresh history.
func TestRefundTopUpRetriesBroadcastFailure(t *testing.T) {
	deposit := testUnclaimedDeposit(123)
	feeRate := uint64(12)
	sdk := &testPaymentSDK{
		listUnclaimedDeposits: func(breez_sdk_spark.ListUnclaimedDepositsRequest) (breez_sdk_spark.ListUnclaimedDepositsResponse, error) {
			return breez_sdk_spark.ListUnclaimedDepositsResponse{Deposits: []breez_sdk_spark.DepositInfo{deposit}}, nil
		},
		recommendedFees: func() (breez_sdk_spark.RecommendedFees, error) {
			return breez_sdk_spark.RecommendedFees{FastestFee: feeRate}, nil
		},
		refundDeposit: func(request breez_sdk_spark.RefundDepositRequest) (breez_sdk_spark.RefundDepositResponse, error) {
			require.Equal(t, breez_sdk_spark.FeeRate{SatPerVbyte: feeRate}, request.Fee)
			if deposit.RefundTxId == nil {
				deposit.RefundTxId = stringPointer("refund-txid")
				state := breez_sdk_spark.RefundState(breez_sdk_spark.RefundStateBroadcastPending{LastError: stringPointer("broadcast failed")})
				deposit.RefundState = &state
				return breez_sdk_spark.RefundDepositResponse{}, errors.New("broadcast failed")
			}
			return breez_sdk_spark.RefundDepositResponse{TxId: "retry-txid"}, nil
		},
	}
	lightning := newActivePaymentTestLightning(t, sdk)
	reloads := 0
	lightning.Observe(func(event observable.Event) {
		if event.Subject == "lightning/list-payments" {
			reloads++
		}
	})
	result, err := lightning.RefundTopUp(bitcoinDepositPaymentID(deposit), testCloseWithdrawDestinationAccountCode, feeRate)
	require.NoError(t, err)
	require.Equal(t, &topUpRecoveryResult{TxID: "refund-txid"}, result)
	require.Equal(t, 1, reloads)

	result, err = lightning.ClaimTopUp(bitcoinDepositPaymentID(deposit), 123)
	require.ErrorContains(t, err, "deposit already has a refund")
	require.Nil(t, result)

	feeRate = 20
	result, err = lightning.RefundTopUp(bitcoinDepositPaymentID(deposit), testCloseWithdrawDestinationAccountCode, feeRate)
	require.NoError(t, err)
	require.Equal(t, &topUpRecoveryResult{TxID: "retry-txid"}, result)
	require.Equal(t, 2, reloads)
}

// TestRefundTopUpChecksStoredRefundAfterError accepts a newly stored refund even if it has already
// been broadcast. A failed replacement must remain an error when the old refund is unchanged,
// or when no signed refund for this deposit can be verified.
func TestRefundTopUpChecksStoredRefundAfterError(t *testing.T) {
	pendingRefund := testUnclaimedDeposit(123)
	pendingRefund.Txid = "another-deposit"
	pendingRefund.RefundTxId = stringPointer("another-refund")
	pendingState := breez_sdk_spark.RefundState(breez_sdk_spark.RefundStateBroadcastPending{})
	pendingRefund.RefundState = &pendingState
	broadcastRefund := testUnclaimedDeposit(123)
	broadcastRefund.RefundTxId = stringPointer("refund-txid")
	broadcastState := breez_sdk_spark.RefundState(breez_sdk_spark.RefundStateBroadcast{})
	broadcastRefund.RefundState = &broadcastState
	replacementRefund := broadcastRefund
	replacementRefund.RefundState = &pendingState
	for _, testCase := range []struct {
		name              string
		initialRefundTxID string
		deposits          []breez_sdk_spark.DepositInfo
		lookupErr         error
		expectedTxID      string
	}{
		{name: "refund already broadcast", deposits: []breez_sdk_spark.DepositInfo{broadcastRefund}, expectedTxID: "refund-txid"},
		{
			name: "replacement stored before broadcast failure", initialRefundTxID: "old-refund-txid",
			deposits: []breez_sdk_spark.DepositInfo{replacementRefund}, expectedTxID: "refund-txid",
		},
		{
			name: "failed replacement leaves old refund unchanged", initialRefundTxID: "refund-txid",
			deposits: []breez_sdk_spark.DepositInfo{replacementRefund},
		},
		{name: "unsigned refund", deposits: []breez_sdk_spark.DepositInfo{testUnclaimedDeposit(123)}},
		{name: "another deposit's pending refund", deposits: []breez_sdk_spark.DepositInfo{pendingRefund}},
		{name: "reload failed", lookupErr: errors.New("storage unavailable")},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			initialDeposit := testUnclaimedDeposit(123)
			if testCase.initialRefundTxID != "" {
				initialDeposit.RefundTxId = stringPointer(testCase.initialRefundTxID)
				initialDeposit.RefundState = &pendingState
			}
			refundAttempted := false
			sdk := &testPaymentSDK{
				listUnclaimedDeposits: func(breez_sdk_spark.ListUnclaimedDepositsRequest) (breez_sdk_spark.ListUnclaimedDepositsResponse, error) {
					if refundAttempted {
						return breez_sdk_spark.ListUnclaimedDepositsResponse{Deposits: testCase.deposits}, testCase.lookupErr
					}
					return breez_sdk_spark.ListUnclaimedDepositsResponse{
						Deposits: []breez_sdk_spark.DepositInfo{initialDeposit},
					}, nil
				},
				recommendedFees: func() (breez_sdk_spark.RecommendedFees, error) {
					return breez_sdk_spark.RecommendedFees{FastestFee: 12}, nil
				},
				refundDeposit: func(breez_sdk_spark.RefundDepositRequest) (breez_sdk_spark.RefundDepositResponse, error) {
					refundAttempted = true
					return breez_sdk_spark.RefundDepositResponse{}, errors.New("refund failed")
				},
			}
			lightning := newActivePaymentTestLightning(t, sdk)

			result, err := lightning.RefundTopUp("bitcoin-deposit:deposit-txid:1", testCloseWithdrawDestinationAccountCode, 12)

			if testCase.expectedTxID != "" {
				require.NoError(t, err)
				require.Equal(t, &topUpRecoveryResult{TxID: testCase.expectedTxID}, result)
				return
			}
			require.Nil(t, result)
			require.ErrorContains(t, err, "refund failed")
			require.Equal(t, errLightningTopUpRefundFailed, errp.Cause(err))
		})
	}
}

func TestRefundTopUpUsesMinimumFeeRate(t *testing.T) {
	t.Parallel()

	sdk := &testPaymentSDK{}
	sdk.listUnclaimedDeposits = func(breez_sdk_spark.ListUnclaimedDepositsRequest) (breez_sdk_spark.ListUnclaimedDepositsResponse, error) {
		return breez_sdk_spark.ListUnclaimedDepositsResponse{
			Deposits: []breez_sdk_spark.DepositInfo{
				testUnclaimedDeposit(123),
			},
		}, nil
	}
	sdk.recommendedFees = func() (breez_sdk_spark.RecommendedFees, error) {
		return breez_sdk_spark.RecommendedFees{FastestFee: 1}, nil
	}
	sdk.refundDeposit = func(request breez_sdk_spark.RefundDepositRequest) (breez_sdk_spark.RefundDepositResponse, error) {
		fee, ok := request.Fee.(breez_sdk_spark.FeeRate)
		require.True(t, ok)
		require.Equal(t, uint64(2), fee.SatPerVbyte)
		return breez_sdk_spark.RefundDepositResponse{TxId: "refund-txid"}, nil
	}
	lightning := newActivePaymentTestLightning(t, sdk)

	result, err := lightning.RefundTopUp("bitcoin-deposit:deposit-txid:1", testCloseWithdrawDestinationAccountCode, 2)

	require.NoError(t, err)
	require.Equal(t, "refund-txid", result.TxID)
}

func TestRefundTopUpRejectsIncreasedFeeRate(t *testing.T) {
	t.Parallel()

	sdk := &testPaymentSDK{}
	sdk.listUnclaimedDeposits = func(breez_sdk_spark.ListUnclaimedDepositsRequest) (breez_sdk_spark.ListUnclaimedDepositsResponse, error) {
		return breez_sdk_spark.ListUnclaimedDepositsResponse{
			Deposits: []breez_sdk_spark.DepositInfo{
				testUnclaimedDeposit(123),
			},
		}, nil
	}
	sdk.recommendedFees = func() (breez_sdk_spark.RecommendedFees, error) {
		return breez_sdk_spark.RecommendedFees{FastestFee: 13}, nil
	}
	sdk.refundDeposit = func(breez_sdk_spark.RefundDepositRequest) (breez_sdk_spark.RefundDepositResponse, error) {
		t.Fatal("unapproved fee rate must not refund deposit")
		return breez_sdk_spark.RefundDepositResponse{}, nil
	}
	lightning := newActivePaymentTestLightning(t, sdk)

	result, err := lightning.RefundTopUp("bitcoin-deposit:deposit-txid:1", testCloseWithdrawDestinationAccountCode, 12)

	require.Nil(t, result)
	require.Equal(t, errPaymentApprovalRequired, errp.Cause(err))
}

func testStandardBitcoinPrepareResponse(amountSat uint64, feeSat uint64) breez_sdk_spark.PrepareSendPaymentResponse {
	return breez_sdk_spark.PrepareSendPaymentResponse{
		PaymentMethod: breez_sdk_spark.SendPaymentMethodBitcoinAddress{
			FeeQuote: breez_sdk_spark.SendOnchainFeeQuote{
				SpeedFast: breez_sdk_spark.SendOnchainSpeedFeeQuote{
					UserFeeSat:        feeSat - 1,
					L1BroadcastFeeSat: 1,
				},
			},
		},
		Amount:    new(big.Int).SetUint64(amountSat),
		FeePolicy: breez_sdk_spark.FeePolicyFeesExcluded,
	}
}

func TestPrepareBitcoinPayment(t *testing.T) {
	t.Parallel()

	sdk := &testPaymentSDK{balanceSats: 10_000}
	sdk.prepareSend = func(request breez_sdk_spark.PrepareSendPaymentRequest) (breez_sdk_spark.PrepareSendPaymentResponse, error) {
		require.Equal(t, breez_sdk_spark.PaymentRequestInput{Input: testP2WPKHAddress}, request.PaymentRequest)
		require.NotNil(t, request.Amount)
		require.Zero(t, (*request.Amount).Cmp(big.NewInt(5_000)))
		require.NotNil(t, request.FeePolicy)
		require.Equal(t, breez_sdk_spark.FeePolicyFeesExcluded, *request.FeePolicy)
		return testStandardBitcoinPrepareResponse(5_000, 1_000), nil
	}
	sdk.send = func(breez_sdk_spark.SendPaymentRequest) (breez_sdk_spark.SendPaymentResponse, error) {
		t.Fatal("prepare must not send payment")
		return breez_sdk_spark.SendPaymentResponse{}, nil
	}
	lightning := newActivePaymentTestLightning(t, sdk)
	amountSat := uint64(5_000)

	fee, err := lightning.PreparePayment(preparePaymentRequest{
		Type:         paymentInputTypeBitcoinAddress,
		PaymentInput: testP2WPKHAddress,
		AmountSat:    &amountSat,
	})

	require.NoError(t, err)
	require.NotEmpty(t, fee.IdempotencyKey)
	idempotencyKey, err := uuid.Parse(fee.IdempotencyKey)
	require.NoError(t, err)
	require.NotEqual(t, uuid.Nil, idempotencyKey)
	fee.IdempotencyKey = ""
	require.Equal(t, &paymentFee{
		AmountSat:     5_000,
		FeeSat:        1_000,
		TotalDebitSat: 6_000,
	}, fee)

	const existingIdempotencyKey = "00000000-0000-4000-8000-000000000001"
	fee, err = lightning.PreparePayment(preparePaymentRequest{
		Type:           paymentInputTypeBitcoinAddress,
		PaymentInput:   testP2WPKHAddress,
		AmountSat:      &amountSat,
		IdempotencyKey: existingIdempotencyKey,
	})

	require.NoError(t, err)
	require.Equal(t, existingIdempotencyKey, fee.IdempotencyKey)
}

func TestPrepareBitcoinPaymentRejectsBelowMinimum(t *testing.T) {
	t.Parallel()

	sdk := &testPaymentSDK{balanceSats: 10_000}
	sdk.prepareSend = func(breez_sdk_spark.PrepareSendPaymentRequest) (breez_sdk_spark.PrepareSendPaymentResponse, error) {
		t.Fatal("amount below minimum must not be passed to the SDK")
		return breez_sdk_spark.PrepareSendPaymentResponse{}, nil
	}
	lightning := newActivePaymentTestLightning(t, sdk)
	amountSat := uint64(293)

	fee, err := lightning.PreparePayment(preparePaymentRequest{
		Type:         paymentInputTypeBitcoinAddress,
		PaymentInput: testP2WPKHAddress,
		AmountSat:    &amountSat,
	})

	require.Nil(t, fee)
	var amountBelowMinimum *lightningAmountBelowMinimumError
	require.ErrorAs(t, err, &amountBelowMinimum)
	require.Equal(t, uint64(294), amountBelowMinimum.minAmountSat)
}

func TestPrepareBitcoinPaymentRejectsAmountAboveAvailableBalance(t *testing.T) {
	t.Parallel()

	sdk := &testPaymentSDK{balanceSats: 10_000}
	sdk.prepareSend = func(breez_sdk_spark.PrepareSendPaymentRequest) (breez_sdk_spark.PrepareSendPaymentResponse, error) {
		t.Fatal("amount above available balance must not be passed to the SDK")
		return breez_sdk_spark.PrepareSendPaymentResponse{}, nil
	}
	lightning := newActivePaymentTestLightning(t, sdk)
	amountSat := uint64(10_001)

	fee, err := lightning.PreparePayment(preparePaymentRequest{
		Type:         paymentInputTypeBitcoinAddress,
		PaymentInput: testP2WPKHAddress,
		AmountSat:    &amountSat,
	})

	require.Nil(t, fee)
	require.ErrorIs(t, err, errLightningInsufficientFunds)
	require.Equal(t, string(errLightningInsufficientFunds), errorResponse(err).ErrorCode)
}

func TestPrepareBitcoinPaymentReturnsFeeWhenTotalExceedsAvailableBalance(t *testing.T) {
	t.Parallel()

	sdk := &testPaymentSDK{balanceSats: 10_000}
	sdk.prepareSend = func(breez_sdk_spark.PrepareSendPaymentRequest) (breez_sdk_spark.PrepareSendPaymentResponse, error) {
		return testStandardBitcoinPrepareResponse(9_500, 1_000), nil
	}
	lightning := newActivePaymentTestLightning(t, sdk)
	amountSat := uint64(9_500)

	fee, err := lightning.PreparePayment(preparePaymentRequest{
		Type:         paymentInputTypeBitcoinAddress,
		PaymentInput: testP2WPKHAddress,
		AmountSat:    &amountSat,
	})

	require.ErrorIs(t, err, errLightningInsufficientFunds)
	require.Equal(t, &paymentFee{
		AmountSat:     9_500,
		FeeSat:        1_000,
		TotalDebitSat: 10_500,
	}, fee)
	require.Equal(t, map[string]interface{}{
		"amountSat":     uint64(9_500),
		"feeSat":        uint64(1_000),
		"totalDebitSat": uint64(10_500),
	}, preparePaymentErrorResponse(err, fee).ErrorData)
}

func TestSendBitcoinPayment(t *testing.T) {
	t.Parallel()

	prepareResponse := testStandardBitcoinPrepareResponse(5_000, 1_000)
	idempotencyKey := "00000000-0000-4000-8000-000000000001"
	sdk := &testPaymentSDK{balanceSats: 10_000}
	sdk.prepareSend = func(request breez_sdk_spark.PrepareSendPaymentRequest) (breez_sdk_spark.PrepareSendPaymentResponse, error) {
		return prepareResponse, nil
	}
	sdk.send = func(request breez_sdk_spark.SendPaymentRequest) (breez_sdk_spark.SendPaymentResponse, error) {
		require.Equal(t, prepareResponse, request.PrepareResponse)
		require.NotNil(t, request.Options)
		options, ok := (*request.Options).(breez_sdk_spark.SendPaymentOptionsBitcoinAddress)
		require.True(t, ok)
		require.Equal(t, breez_sdk_spark.OnchainConfirmationSpeedFast, options.ConfirmationSpeed)
		require.NotNil(t, request.IdempotencyKey)
		require.Equal(t, idempotencyKey, *request.IdempotencyKey)
		return breez_sdk_spark.SendPaymentResponse{}, nil
	}
	lightning := newActivePaymentTestLightning(t, sdk)
	amountSat := uint64(5_000)

	err := lightning.SendPayment(sendPaymentRequest{
		Type:           paymentInputTypeBitcoinAddress,
		PaymentInput:   testP2WPKHAddress,
		AmountSat:      &amountSat,
		ApprovedFeeSat: 1_000,
		IdempotencyKey: idempotencyKey,
	})

	require.NoError(t, err)
}

// A lost send response must be reconciled by the original key even when the payment
// spent the balance. Retrying either amount mode must not prepare or send again.
func TestSendBitcoinPaymentReconcilesRetryAfterBalanceSpent(t *testing.T) {
	t.Parallel()
	for _, sendAll := range []bool{false, true} {
		for _, status := range []breez_sdk_spark.PaymentStatus{breez_sdk_spark.PaymentStatusPending, breez_sdk_spark.PaymentStatusCompleted} {
			t.Run(fmt.Sprintf("sendAll=%t/status=%d", sendAll, status), func(t *testing.T) {
				t.Parallel()
				const idempotencyKey = "00000000-0000-4000-8000-000000000001"
				amountSat := uint64(9_000)
				if sendAll {
					amountSat = 10_000
				}
				var sent bool
				responseLost := errors.New("response lost")
				details := breez_sdk_spark.PaymentDetails(breez_sdk_spark.PaymentDetailsWithdraw{TxId: "tx-id"})
				payment := breez_sdk_spark.Payment{Id: idempotencyKey, Status: status, Details: &details}
				sdk := &testPaymentSDK{balanceSats: 10_000}
				sdk.getPayment = func(request breez_sdk_spark.GetPaymentRequest) (breez_sdk_spark.GetPaymentResponse, error) {
					require.Equal(t, idempotencyKey, request.PaymentId)
					if !sent {
						return breez_sdk_spark.GetPaymentResponse{}, breez_sdk_spark.NewSdkErrorInvalidInput("Not found")
					}
					return breez_sdk_spark.GetPaymentResponse{Payment: payment}, nil
				}
				sdk.prepareSend = func(request breez_sdk_spark.PrepareSendPaymentRequest) (breez_sdk_spark.PrepareSendPaymentResponse, error) {
					require.False(t, sent, "retry must not prepare another withdrawal")
					response := testStandardBitcoinPrepareResponse(amountSat, 1_000)
					response.FeePolicy = *request.FeePolicy
					return response, nil
				}
				sdk.send = func(request breez_sdk_spark.SendPaymentRequest) (breez_sdk_spark.SendPaymentResponse, error) {
					require.False(t, sent, "retry must not send another withdrawal")
					require.Equal(t, idempotencyKey, *request.IdempotencyKey)
					sent = true
					sdk.balanceSats = 0
					return breez_sdk_spark.SendPaymentResponse{}, responseLost
				}
				lightning := newActivePaymentTestLightning(t, sdk)
				request := sendPaymentRequest{
					Type:           paymentInputTypeBitcoinAddress,
					PaymentInput:   testP2WPKHAddress,
					AmountSat:      &amountSat,
					SendAll:        sendAll,
					ApprovedFeeSat: 1_000,
					IdempotencyKey: idempotencyKey,
				}

				require.ErrorIs(t, lightning.SendPayment(request), responseLost)
				require.NoError(t, lightning.SendPayment(request))
				require.NotNil(t, lightning.Account())
				require.False(t, sdk.disconnectCalled)
				require.False(t, sdk.destroyCalled)
			})
		}
	}
}

// Existing failed or unknown payment states must not be reported as a successful
// retry or trigger a new withdrawal with the same key.
func TestSendBitcoinPaymentRejectsUnsuccessfulExistingPayment(t *testing.T) {
	t.Parallel()
	for _, status := range []breez_sdk_spark.PaymentStatus{breez_sdk_spark.PaymentStatusFailed, 0} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			t.Parallel()
			sdk := &testPaymentSDK{
				balanceSats: 10_000,
				getPayment: func(breez_sdk_spark.GetPaymentRequest) (breez_sdk_spark.GetPaymentResponse, error) {
					return breez_sdk_spark.GetPaymentResponse{Payment: breez_sdk_spark.Payment{Status: status}}, nil
				},
				prepareSend: func(breez_sdk_spark.PrepareSendPaymentRequest) (breez_sdk_spark.PrepareSendPaymentResponse, error) {
					t.Fatal("an existing payment must not prepare another withdrawal")
					return breez_sdk_spark.PrepareSendPaymentResponse{}, nil
				},
			}
			lightning := newActivePaymentTestLightning(t, sdk)
			amountSat := uint64(5_000)
			err := lightning.SendPayment(sendPaymentRequest{
				Type:           paymentInputTypeBitcoinAddress,
				PaymentInput:   testP2WPKHAddress,
				AmountSat:      &amountSat,
				ApprovedFeeSat: 1_000,
				IdempotencyKey: "00000000-0000-4000-8000-000000000001",
			})

			require.Error(t, err)
			if status == breez_sdk_spark.PaymentStatusFailed {
				require.ErrorIs(t, err, errLightningWithdrawalFailed)
			}
		})
	}
}

// Only the SDK's two explicit not-found errors allow a new send. Other lookup
// failures, including similar error messages, must stop before preparation.
func TestSendBitcoinPaymentHandlesLookupErrors(t *testing.T) {
	t.Parallel()
	for _, testCase := range []struct {
		name      string
		lookupErr error
		notFound  bool
	}{
		{"sdk not found", breez_sdk_spark.NewSdkErrorInvalidInput("Not found"), true},
		{"sqlite not found", breez_sdk_spark.NewSdkErrorStorageError("Underlying implementation error: Query returned no rows"), true},
		{"storage unavailable", breez_sdk_spark.NewSdkErrorStorageError("unavailable"), false},
		{"unexpected invalid input", breez_sdk_spark.NewSdkErrorInvalidInput("unexpected error"), false},
		{"wrong error type", breez_sdk_spark.NewSdkErrorInvalidInput("Underlying implementation error: Query returned no rows"), false},
		{"untyped error", errors.New("Underlying implementation error: Query returned no rows"), false},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			sendCalls := 0
			sdk := &testPaymentSDK{
				balanceSats: 10_000,
				getPayment: func(breez_sdk_spark.GetPaymentRequest) (breez_sdk_spark.GetPaymentResponse, error) {
					return breez_sdk_spark.GetPaymentResponse{}, testCase.lookupErr
				},
				prepareSend: func(breez_sdk_spark.PrepareSendPaymentRequest) (breez_sdk_spark.PrepareSendPaymentResponse, error) {
					require.True(t, testCase.notFound, "lookup errors must not prepare another withdrawal")
					return testStandardBitcoinPrepareResponse(5_000, 1_000), nil
				},
				send: func(breez_sdk_spark.SendPaymentRequest) (breez_sdk_spark.SendPaymentResponse, error) {
					sendCalls++
					return breez_sdk_spark.SendPaymentResponse{}, nil
				},
			}
			lightning := newActivePaymentTestLightning(t, sdk)
			amountSat := uint64(5_000)
			err := lightning.SendPayment(sendPaymentRequest{
				Type:           paymentInputTypeBitcoinAddress,
				PaymentInput:   testP2WPKHAddress,
				AmountSat:      &amountSat,
				ApprovedFeeSat: 1_000,
				IdempotencyKey: "00000000-0000-4000-8000-000000000001",
			})

			if testCase.notFound {
				require.NoError(t, err)
				require.Equal(t, 1, sendCalls)
			} else {
				require.ErrorIs(t, err, testCase.lookupErr)
				require.Zero(t, sendCalls)
			}
		})
	}
}

// Reconciliation must not access the SDK before it is ready.
func TestSendBitcoinPaymentRequiresActiveSDK(t *testing.T) {
	t.Parallel()
	sdk := &testPaymentSDK{
		getPayment: func(breez_sdk_spark.GetPaymentRequest) (breez_sdk_spark.GetPaymentResponse, error) {
			t.Fatal("an inactive SDK must not be queried")
			return breez_sdk_spark.GetPaymentResponse{}, nil
		},
	}
	lightning := newActivePaymentTestLightning(t, sdk)
	lightning.setSDKStatus(SDKStatusInactive)
	amountSat := uint64(5_000)
	err := lightning.SendPayment(sendPaymentRequest{
		Type:           paymentInputTypeBitcoinAddress,
		PaymentInput:   testP2WPKHAddress,
		AmountSat:      &amountSat,
		ApprovedFeeSat: 1_000,
		IdempotencyKey: "00000000-0000-4000-8000-000000000001",
	})

	require.ErrorContains(t, err, "Lightning not initialized")
}

func TestSendBitcoinPaymentRejectsBelowMinimum(t *testing.T) {
	t.Parallel()

	const feeSat = uint64(1)
	sdk := &testPaymentSDK{balanceSats: 10_000}
	sdk.prepareSend = func(breez_sdk_spark.PrepareSendPaymentRequest) (breez_sdk_spark.PrepareSendPaymentResponse, error) {
		return testStandardBitcoinPrepareResponse(293, feeSat), nil
	}
	sdk.send = func(breez_sdk_spark.SendPaymentRequest) (breez_sdk_spark.SendPaymentResponse, error) {
		t.Fatal("amount below minimum must not be sent")
		return breez_sdk_spark.SendPaymentResponse{}, nil
	}
	lightning := newActivePaymentTestLightning(t, sdk)
	amountSat := uint64(293)

	err := lightning.SendPayment(sendPaymentRequest{
		Type:           paymentInputTypeBitcoinAddress,
		PaymentInput:   testP2WPKHAddress,
		AmountSat:      &amountSat,
		ApprovedFeeSat: feeSat,
		IdempotencyKey: "00000000-0000-4000-8000-000000000001",
	})

	var amountBelowMinimum *lightningAmountBelowMinimumError
	require.ErrorAs(t, err, &amountBelowMinimum)
	require.Equal(t, uint64(294), amountBelowMinimum.minAmountSat)
}

func TestSendBitcoinPaymentRequiresIdempotencyKey(t *testing.T) {
	t.Parallel()

	sdk := &testPaymentSDK{balanceSats: 10_000}
	sdk.prepareSend = func(breez_sdk_spark.PrepareSendPaymentRequest) (breez_sdk_spark.PrepareSendPaymentResponse, error) {
		t.Fatal("payment must not be prepared without an idempotency key")
		return breez_sdk_spark.PrepareSendPaymentResponse{}, nil
	}
	sdk.send = func(breez_sdk_spark.SendPaymentRequest) (breez_sdk_spark.SendPaymentResponse, error) {
		t.Fatal("payment must not be sent without an idempotency key")
		return breez_sdk_spark.SendPaymentResponse{}, nil
	}
	lightning := newActivePaymentTestLightning(t, sdk)
	amountSat := uint64(5_000)

	err := lightning.SendPayment(sendPaymentRequest{
		Type:           paymentInputTypeBitcoinAddress,
		PaymentInput:   testP2WPKHAddress,
		AmountSat:      &amountSat,
		ApprovedFeeSat: 1_000,
	})

	require.ErrorIs(t, err, errLightningInvalidPaymentInput)
}

func TestPrepareCloseWithdraw(t *testing.T) {
	t.Parallel()

	sdk := &testPaymentSDK{balanceSats: 10_000}
	sdk.prepareSend = func(request breez_sdk_spark.PrepareSendPaymentRequest) (breez_sdk_spark.PrepareSendPaymentResponse, error) {
		require.Equal(t, breez_sdk_spark.PaymentRequestInput{Input: testP2TRAddress}, request.PaymentRequest)
		require.NotNil(t, request.Amount)
		require.Zero(t, (*request.Amount).Cmp(big.NewInt(10_000)))
		require.NotNil(t, request.FeePolicy)
		require.Equal(t, breez_sdk_spark.FeePolicyFeesIncluded, *request.FeePolicy)
		return testBitcoinPrepareResponse(1_000), nil
	}
	sdk.send = func(breez_sdk_spark.SendPaymentRequest) (breez_sdk_spark.SendPaymentResponse, error) {
		t.Fatal("prepare must not send payment")
		return breez_sdk_spark.SendPaymentResponse{}, nil
	}
	lightning := newActivePaymentTestLightning(t, sdk)

	quote, err := lightning.PrepareCloseWithdraw(testCloseWithdrawDestinationAccountCode, "")

	require.NoError(t, err)
	require.Equal(t, uint64(1_000), quote.FeeSat)
	require.Equal(t, uint64(10_000), quote.BalanceSat)
	require.Equal(t, "0.00010000", quote.Balance.Amount)
	require.Equal(t, "0.00001000", quote.Fee.Amount)
	_, err = uuid.Parse(quote.IdempotencyKey)
	require.NoError(t, err)
	require.NotNil(t, lightning.Account())
	retryQuote, err := lightning.PrepareCloseWithdraw(testCloseWithdrawDestinationAccountCode, quote.IdempotencyKey)
	require.NoError(t, err)
	require.Equal(t, quote.IdempotencyKey, retryQuote.IdempotencyKey)
}

// Closing must report dust plus the fast fee as the minimum balance, including
// fees that consume or exceed the balance.
func TestPrepareCloseWithdrawValidatesOutputAfterFastFee(t *testing.T) {
	t.Parallel()

	for _, testCase := range []struct {
		balanceSat uint64
		fastFeeSat uint64
	}{
		{balanceSat: 500, fastFeeSat: 200},
		{balanceSat: 529, fastFeeSat: 200},
		{balanceSat: 530, fastFeeSat: 200},
		{balanceSat: 500, fastFeeSat: 500},
		{balanceSat: 500, fastFeeSat: 600},
	} {
		t.Run(fmt.Sprintf("balance=%d fee=%d", testCase.balanceSat, testCase.fastFeeSat), func(t *testing.T) {
			t.Parallel()
			sdk := &testPaymentSDK{balanceSats: testCase.balanceSat}
			sdk.prepareSend = func(breez_sdk_spark.PrepareSendPaymentRequest) (breez_sdk_spark.PrepareSendPaymentResponse, error) {
				response := testBitcoinPrepareResponse(testCase.fastFeeSat)
				response.Amount = new(big.Int).SetUint64(testCase.balanceSat)
				method := response.PaymentMethod.(breez_sdk_spark.SendPaymentMethodBitcoinAddress)
				method.FeeQuote.SpeedSlow = breez_sdk_spark.SendOnchainSpeedFeeQuote{UserFeeSat: 99, L1BroadcastFeeSat: 1}
				response.PaymentMethod = method
				return response, nil
			}
			lightning := newActivePaymentTestLightning(t, sdk)

			quote, err := lightning.PrepareCloseWithdraw(testCloseWithdrawDestinationAccountCode, "")
			minimumBalanceSat := testCase.fastFeeSat + 330
			if testCase.balanceSat < minimumBalanceSat {
				require.Nil(t, quote)
				var amountBelowMinimum *lightningAmountBelowMinimumError
				require.ErrorAs(t, err, &amountBelowMinimum)
				require.Equal(t, minimumBalanceSat, amountBelowMinimum.minAmountSat)
			} else {
				require.NoError(t, err)
				require.Equal(t, testCase.fastFeeSat, quote.FeeSat)
			}
			require.NotNil(t, lightning.Account())
			require.False(t, sdk.destroyCalled)
		})
	}
}

func TestPrepareCloseWithdrawPreservesSDKValidationReason(t *testing.T) {
	t.Parallel()

	const reason = "Amount is below the minimum of 330 sats required for this address after lowest fees of 100 sats"
	sdk := &testPaymentSDK{
		balanceSats: 400,
		prepareSend: func(breez_sdk_spark.PrepareSendPaymentRequest) (breez_sdk_spark.PrepareSendPaymentResponse, error) {
			return breez_sdk_spark.PrepareSendPaymentResponse{}, breez_sdk_spark.NewSdkErrorInvalidInput(reason)
		},
	}
	lightning := newActivePaymentTestLightning(t, sdk)

	quote, err := lightning.PrepareCloseWithdraw(testCloseWithdrawDestinationAccountCode, "")
	require.Nil(t, quote)
	require.EqualError(t, err, reason)
	require.Equal(t, reason, errorResponse(err).ErrorMessage)
	require.NotNil(t, lightning.Account())
	require.False(t, sdk.destroyCalled)
}

func TestCloseWithdraw(t *testing.T) {
	t.Parallel()

	for _, testCase := range []struct {
		name      string
		lookupErr error
	}{
		{
			name:      "sqlite missing payment",
			lookupErr: breez_sdk_spark.NewSdkErrorStorageError("Underlying implementation error: Query returned no rows"),
		},
		{
			name:      "explicit not found",
			lookupErr: breez_sdk_spark.NewSdkErrorInvalidInput("Not found"),
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			sdk := &testPaymentSDK{balanceSats: 10_000}
			sdk.getPayment = func(request breez_sdk_spark.GetPaymentRequest) (breez_sdk_spark.GetPaymentResponse, error) {
				require.Equal(t, testCloseWithdrawIdempotencyKey, request.PaymentId)
				return breez_sdk_spark.GetPaymentResponse{}, testCase.lookupErr
			}
			sdk.prepareSend = func(request breez_sdk_spark.PrepareSendPaymentRequest) (breez_sdk_spark.PrepareSendPaymentResponse, error) {
				return testBitcoinPrepareResponse(1_000), nil
			}
			sendCalls := 0
			sdk.send = func(request breez_sdk_spark.SendPaymentRequest) (breez_sdk_spark.SendPaymentResponse, error) {
				sendCalls++
				require.Equal(t, testCloseWithdrawIdempotencyKey, *request.IdempotencyKey)
				require.NotNil(t, request.Options)
				options, ok := (*request.Options).(breez_sdk_spark.SendPaymentOptionsBitcoinAddress)
				require.True(t, ok)
				require.Equal(t, breez_sdk_spark.OnchainConfirmationSpeedFast, options.ConfirmationSpeed)
				details := breez_sdk_spark.PaymentDetails(breez_sdk_spark.PaymentDetailsWithdraw{TxId: "tx-id"})
				return breez_sdk_spark.SendPaymentResponse{
					Payment: breez_sdk_spark.Payment{Status: breez_sdk_spark.PaymentStatusCompleted, Details: &details},
				}, nil
			}
			lightning := newActivePaymentTestLightning(t, sdk)

			result, err := lightning.CloseWithdraw(testCloseWithdrawDestinationAccountCode, 10_000, 1_000, testCloseWithdrawIdempotencyKey)

			require.NoError(t, err)
			require.Equal(t, 1, sendCalls)
			require.Equal(t, "tx-id", result.TxID)
			require.True(t, result.WalletClosed)
			require.Nil(t, lightning.Account())
			require.True(t, sdk.disconnectCalled)
			require.True(t, sdk.destroyCalled)
		})
	}
}

func TestCloseWithdrawRejectsBelowMinimumAfterFees(t *testing.T) {
	t.Parallel()

	const (
		amountSat = uint64(336)
		feeSat    = uint64(7)
	)
	sdk := &testPaymentSDK{balanceSats: amountSat}
	sdk.prepareSend = func(breez_sdk_spark.PrepareSendPaymentRequest) (breez_sdk_spark.PrepareSendPaymentResponse, error) {
		response := testBitcoinPrepareResponse(feeSat)
		response.Amount = new(big.Int).SetUint64(amountSat)
		return response, nil
	}
	sdk.send = func(breez_sdk_spark.SendPaymentRequest) (breez_sdk_spark.SendPaymentResponse, error) {
		t.Fatal("amount below minimum after fees must not be sent")
		return breez_sdk_spark.SendPaymentResponse{}, nil
	}
	lightning := newActivePaymentTestLightning(t, sdk)

	result, err := lightning.CloseWithdraw(
		testCloseWithdrawDestinationAccountCode,
		amountSat,
		feeSat,
		testCloseWithdrawIdempotencyKey,
	)

	require.Nil(t, result)
	var amountBelowMinimum *lightningAmountBelowMinimumError
	require.ErrorAs(t, err, &amountBelowMinimum)
	require.Equal(t, uint64(330), amountBelowMinimum.minAmountSat)
}

func TestCloseWithdrawReturnsResultWhenSetAccountFails(t *testing.T) {
	t.Parallel()

	sdk := &testPaymentSDK{balanceSats: 10_000}
	sdk.prepareSend = func(request breez_sdk_spark.PrepareSendPaymentRequest) (breez_sdk_spark.PrepareSendPaymentResponse, error) {
		return testBitcoinPrepareResponse(1_000), nil
	}
	sdk.send = func(request breez_sdk_spark.SendPaymentRequest) (breez_sdk_spark.SendPaymentResponse, error) {
		details := breez_sdk_spark.PaymentDetails(breez_sdk_spark.PaymentDetailsWithdraw{TxId: "tx-id"})
		return breez_sdk_spark.SendPaymentResponse{
			Payment: breez_sdk_spark.Payment{Status: breez_sdk_spark.PaymentStatusCompleted, Details: &details},
		}, nil
	}
	lightningConfigFilename := test.TstTempFile("lightningConfig")
	lightning := newActivePaymentTestLightningWithConfigFilename(t, sdk, lightningConfigFilename)
	require.NoError(t, os.Remove(lightningConfigFilename))
	require.NoError(t, os.Mkdir(lightningConfigFilename, 0o700))
	t.Cleanup(func() {
		require.NoError(t, os.Remove(lightningConfigFilename))
	})

	result, err := lightning.CloseWithdraw(testCloseWithdrawDestinationAccountCode, 10_000, 1_000, testCloseWithdrawIdempotencyKey)

	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, "tx-id", result.TxID)
	require.False(t, result.WalletClosed)
}

func TestCloseWithdrawRejectsChangedBalance(t *testing.T) {
	t.Parallel()

	sdk := &testPaymentSDK{balanceSats: 10_001}
	sdk.prepareSend = func(request breez_sdk_spark.PrepareSendPaymentRequest) (breez_sdk_spark.PrepareSendPaymentResponse, error) {
		t.Fatal("stale quote must not prepare payment")
		return breez_sdk_spark.PrepareSendPaymentResponse{}, nil
	}
	lightning := newActivePaymentTestLightning(t, sdk)

	result, err := lightning.CloseWithdraw(testCloseWithdrawDestinationAccountCode, 10_000, 1_000, testCloseWithdrawIdempotencyKey)

	require.Nil(t, result)
	require.Equal(t, errPaymentApprovalRequired, errp.Cause(err))
}

func TestCloseWithdrawRejectsIncreasedFee(t *testing.T) {
	t.Parallel()

	sdk := &testPaymentSDK{balanceSats: 10_000}
	sdk.prepareSend = func(request breez_sdk_spark.PrepareSendPaymentRequest) (breez_sdk_spark.PrepareSendPaymentResponse, error) {
		return testBitcoinPrepareResponse(1_001), nil
	}
	sdk.send = func(breez_sdk_spark.SendPaymentRequest) (breez_sdk_spark.SendPaymentResponse, error) {
		t.Fatal("unapproved fee must not be sent")
		return breez_sdk_spark.SendPaymentResponse{}, nil
	}
	lightning := newActivePaymentTestLightning(t, sdk)

	result, err := lightning.CloseWithdraw(testCloseWithdrawDestinationAccountCode, 10_000, 1_000, testCloseWithdrawIdempotencyKey)

	require.Nil(t, result)
	require.Error(t, err)
	require.Equal(t, errPaymentApprovalRequired, errp.Cause(err))
	require.NotNil(t, lightning.Account())
	require.False(t, sdk.disconnectCalled)
	require.False(t, sdk.destroyCalled)
}

func TestCloseWithdrawKeepsWalletActiveWhenSendFails(t *testing.T) {
	t.Parallel()

	sendErr := errors.New("send failed")
	sdk := &testPaymentSDK{balanceSats: 10_000}
	sdk.prepareSend = func(request breez_sdk_spark.PrepareSendPaymentRequest) (breez_sdk_spark.PrepareSendPaymentResponse, error) {
		return testBitcoinPrepareResponse(1_000), nil
	}
	sdk.send = func(breez_sdk_spark.SendPaymentRequest) (breez_sdk_spark.SendPaymentResponse, error) {
		return breez_sdk_spark.SendPaymentResponse{}, sendErr
	}
	lightning := newActivePaymentTestLightning(t, sdk)

	result, err := lightning.CloseWithdraw(testCloseWithdrawDestinationAccountCode, 10_000, 1_000, testCloseWithdrawIdempotencyKey)

	require.Nil(t, result)
	require.ErrorIs(t, err, sendErr)
	require.NotNil(t, lightning.Account())
	require.False(t, sdk.disconnectCalled)
	require.False(t, sdk.destroyCalled)
}

func TestCloseWithdrawClosesOnSuccessfulSDKResponse(t *testing.T) {
	t.Parallel()
	for _, status := range []breez_sdk_spark.PaymentStatus{
		breez_sdk_spark.PaymentStatusPending,
		breez_sdk_spark.PaymentStatusCompleted,
		breez_sdk_spark.PaymentStatusFailed,
		0,
	} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			t.Parallel()
			details := breez_sdk_spark.PaymentDetails(breez_sdk_spark.PaymentDetailsWithdraw{TxId: "tx-id"})
			sdk := &testPaymentSDK{
				balanceSats: 10_000,
				prepareSend: func(breez_sdk_spark.PrepareSendPaymentRequest) (breez_sdk_spark.PrepareSendPaymentResponse, error) {
					return testBitcoinPrepareResponse(1_000), nil
				},
				send: func(breez_sdk_spark.SendPaymentRequest) (breez_sdk_spark.SendPaymentResponse, error) {
					return breez_sdk_spark.SendPaymentResponse{
						Payment: breez_sdk_spark.Payment{Status: status, Details: &details},
					}, nil
				},
			}
			lightning := newActivePaymentTestLightning(t, sdk)
			result, err := lightning.CloseWithdraw(testCloseWithdrawDestinationAccountCode, 10_000, 1_000, testCloseWithdrawIdempotencyKey)
			if status == breez_sdk_spark.PaymentStatusPending || status == breez_sdk_spark.PaymentStatusCompleted {
				require.NoError(t, err)
				require.True(t, result.WalletClosed)
				require.Equal(t, "tx-id", result.TxID)
				require.Nil(t, lightning.Account())
				require.True(t, sdk.disconnectCalled)
				require.True(t, sdk.destroyCalled)
			} else {
				require.Error(t, err)
				if status == breez_sdk_spark.PaymentStatusFailed {
					require.ErrorIs(t, err, errLightningWithdrawalFailed)
				} else {
					require.NotErrorIs(t, err, errLightningWithdrawalFailed)
				}
				require.Nil(t, result)
				require.NotNil(t, lightning.Account())
				require.False(t, sdk.disconnectCalled)
				require.False(t, sdk.destroyCalled)
			}
		})
	}
}

func TestCloseWithdrawRetriesFailedPaymentWithNewKey(t *testing.T) {
	t.Parallel()

	prepareCalls, sendCalls := 0, 0
	var retryKey string
	sdk := &testPaymentSDK{
		balanceSats: 10_000,
		getPayment: func(request breez_sdk_spark.GetPaymentRequest) (breez_sdk_spark.GetPaymentResponse, error) {
			if request.PaymentId == testCloseWithdrawIdempotencyKey {
				return breez_sdk_spark.GetPaymentResponse{
					Payment: breez_sdk_spark.Payment{Status: breez_sdk_spark.PaymentStatusFailed},
				}, nil
			}
			require.Equal(t, retryKey, request.PaymentId)
			return breez_sdk_spark.GetPaymentResponse{}, breez_sdk_spark.NewSdkErrorStorageError("Underlying implementation error: Query returned no rows")
		},
		prepareSend: func(breez_sdk_spark.PrepareSendPaymentRequest) (breez_sdk_spark.PrepareSendPaymentResponse, error) {
			prepareCalls++
			return testBitcoinPrepareResponse(1_000), nil
		},
		send: func(request breez_sdk_spark.SendPaymentRequest) (breez_sdk_spark.SendPaymentResponse, error) {
			sendCalls++
			require.Equal(t, retryKey, *request.IdempotencyKey)
			details := breez_sdk_spark.PaymentDetails(breez_sdk_spark.PaymentDetailsWithdraw{TxId: "retry-tx-id"})
			return breez_sdk_spark.SendPaymentResponse{
				Payment: breez_sdk_spark.Payment{Status: breez_sdk_spark.PaymentStatusPending, Details: &details},
			}, nil
		},
	}
	lightning := newActivePaymentTestLightning(t, sdk)

	result, err := lightning.CloseWithdraw(testCloseWithdrawDestinationAccountCode, 10_000, 1_000, testCloseWithdrawIdempotencyKey)
	require.ErrorIs(t, err, errLightningWithdrawalFailed)
	require.Nil(t, result)
	require.NotNil(t, lightning.Account())
	require.False(t, sdk.disconnectCalled)
	require.False(t, sdk.destroyCalled)
	require.Zero(t, prepareCalls)
	require.Zero(t, sendCalls)

	quote, err := lightning.PrepareCloseWithdraw(testCloseWithdrawDestinationAccountCode, "")
	require.NoError(t, err)
	retryKey = quote.IdempotencyKey
	require.NotEqual(t, testCloseWithdrawIdempotencyKey, retryKey)
	_, err = uuid.Parse(retryKey)
	require.NoError(t, err)

	result, err = lightning.CloseWithdraw(testCloseWithdrawDestinationAccountCode, quote.BalanceSat, quote.FeeSat, retryKey)
	require.NoError(t, err)
	require.True(t, result.WalletClosed)
	require.Equal(t, "retry-tx-id", result.TxID)
	require.Equal(t, 1, sendCalls)
}

func TestCloseWithdrawReconcilesRetryAfterBalanceSpent(t *testing.T) {
	t.Parallel()
	for _, status := range []breez_sdk_spark.PaymentStatus{breez_sdk_spark.PaymentStatusPending, breez_sdk_spark.PaymentStatusCompleted} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			t.Parallel()
			var sent bool
			details := breez_sdk_spark.PaymentDetails(breez_sdk_spark.PaymentDetailsWithdraw{TxId: "tx-id"})
			payment := breez_sdk_spark.Payment{Status: status, Details: &details}
			sdk := &testPaymentSDK{balanceSats: 10_000}
			sdk.getPayment = func(request breez_sdk_spark.GetPaymentRequest) (breez_sdk_spark.GetPaymentResponse, error) {
				require.Equal(t, testCloseWithdrawIdempotencyKey, request.PaymentId)
				if !sent {
					return breez_sdk_spark.GetPaymentResponse{}, breez_sdk_spark.NewSdkErrorStorageError("Underlying implementation error: Query returned no rows")
				}
				return breez_sdk_spark.GetPaymentResponse{Payment: payment}, nil
			}
			sdk.prepareSend = func(breez_sdk_spark.PrepareSendPaymentRequest) (breez_sdk_spark.PrepareSendPaymentResponse, error) {
				require.False(t, sent, "retry must not prepare another withdrawal")
				return testBitcoinPrepareResponse(1_000), nil
			}
			sdk.send = func(request breez_sdk_spark.SendPaymentRequest) (breez_sdk_spark.SendPaymentResponse, error) {
				require.False(t, sent, "retry must not send another withdrawal")
				require.Equal(t, testCloseWithdrawIdempotencyKey, *request.IdempotencyKey)
				sent = true
				sdk.balanceSats = 0
				return breez_sdk_spark.SendPaymentResponse{}, errors.New("response lost")
			}
			lightning := newActivePaymentTestLightning(t, sdk)
			_, err := lightning.CloseWithdraw(testCloseWithdrawDestinationAccountCode, 10_000, 1_000, testCloseWithdrawIdempotencyKey)
			require.Error(t, err)
			result, err := lightning.CloseWithdraw(testCloseWithdrawDestinationAccountCode, 10_000, 1_000, testCloseWithdrawIdempotencyKey)
			require.NoError(t, err)
			require.True(t, result.WalletClosed)
			require.Equal(t, "tx-id", result.TxID)
			require.True(t, sdk.destroyCalled)
		})
	}
}

func TestCloseWithdrawKeepsWalletActiveWithoutTransactionID(t *testing.T) {
	t.Parallel()
	emptyDetails := breez_sdk_spark.PaymentDetails(breez_sdk_spark.PaymentDetailsWithdraw{})
	for _, details := range []*breez_sdk_spark.PaymentDetails{nil, &emptyDetails} {
		sdk := &testPaymentSDK{
			getPayment: func(breez_sdk_spark.GetPaymentRequest) (breez_sdk_spark.GetPaymentResponse, error) {
				return breez_sdk_spark.GetPaymentResponse{
					Payment: breez_sdk_spark.Payment{Status: breez_sdk_spark.PaymentStatusPending, Details: details},
				}, nil
			},
		}
		lightning := newActivePaymentTestLightning(t, sdk)
		result, err := lightning.CloseWithdraw(testCloseWithdrawDestinationAccountCode, 10_000, 1_000, testCloseWithdrawIdempotencyKey)
		require.Error(t, err)
		require.Nil(t, result)
		require.NotNil(t, lightning.Account())
		require.False(t, sdk.disconnectCalled)
		require.False(t, sdk.destroyCalled)
	}
}

func TestCloseWithdrawRejectsLookupErrors(t *testing.T) {
	t.Parallel()
	for _, lookupErr := range []error{
		breez_sdk_spark.NewSdkErrorStorageError("unavailable"),
		breez_sdk_spark.NewSdkErrorInvalidInput("unexpected error"),
		breez_sdk_spark.NewSdkErrorInvalidInput("Underlying implementation error: Query returned no rows"),
		errors.New("Underlying implementation error: Query returned no rows"),
	} {
		sdk := &testPaymentSDK{
			balanceSats: 10_000,
			getPayment: func(breez_sdk_spark.GetPaymentRequest) (breez_sdk_spark.GetPaymentResponse, error) {
				return breez_sdk_spark.GetPaymentResponse{}, lookupErr
			},
			prepareSend: func(breez_sdk_spark.PrepareSendPaymentRequest) (breez_sdk_spark.PrepareSendPaymentResponse, error) {
				t.Fatal("lookup errors must not prepare another withdrawal")
				return breez_sdk_spark.PrepareSendPaymentResponse{}, nil
			},
			send: func(breez_sdk_spark.SendPaymentRequest) (breez_sdk_spark.SendPaymentResponse, error) {
				t.Fatal("lookup errors must not send another withdrawal")
				return breez_sdk_spark.SendPaymentResponse{}, nil
			},
		}
		lightning := newActivePaymentTestLightning(t, sdk)
		result, err := lightning.CloseWithdraw(testCloseWithdrawDestinationAccountCode, 10_000, 1_000, testCloseWithdrawIdempotencyKey)
		require.ErrorIs(t, err, lookupErr)
		require.Nil(t, result)
		require.NotNil(t, lightning.Account())
		require.False(t, sdk.disconnectCalled)
		require.False(t, sdk.destroyCalled)
	}
}

func TestCloseWithdrawRequiresIdempotencyKey(t *testing.T) {
	t.Parallel()
	lightning := newActivePaymentTestLightning(t, &testPaymentSDK{})
	for _, key := range []string{"", "invalid"} {
		result, err := lightning.CloseWithdraw(testCloseWithdrawDestinationAccountCode, 10_000, 1_000, key)
		require.ErrorIs(t, err, errLightningInvalidPaymentInput)
		require.Nil(t, result)
	}
}

func TestValidateApprovedLightningFee(t *testing.T) {
	require.NoError(t, checkApprovedPaymentFee(9, 9))
	require.NoError(t, checkApprovedPaymentFee(8, 9))

	err := checkApprovedPaymentFee(10, 9)
	require.Error(t, err)
	require.Equal(t, errPaymentApprovalRequired, errp.Cause(err))
}

func coinAmountWithConversions(amount string) coin.FormattedAmountWithConversions {
	return coin.FormattedAmountWithConversions{
		Amount:      amount,
		Unit:        "BTC",
		Conversions: coin.ConversionsMap{},
		Estimated:   false,
	}
}

func stringPointer(value string) *string {
	return &value
}

func TestCheckPaymentBalance(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name          string
		totalDebitSat uint64
		availableSat  int64
		expectedErr   error
	}{
		{
			name:          "total debit below available balance",
			totalDebitSat: 99,
			availableSat:  100,
		},
		{
			name:          "total debit equals available balance",
			totalDebitSat: 100,
			availableSat:  100,
		},
		{
			name:          "total debit exceeds available balance",
			totalDebitSat: 101,
			availableSat:  100,
			expectedErr:   errLightningInsufficientFunds,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			availableBalance := coin.NewAmountFromInt64(testCase.availableSat)
			err := checkPaymentBalance(&paymentFee{TotalDebitSat: testCase.totalDebitSat}, availableBalance)
			require.Equal(t, testCase.expectedErr, errp.Cause(err))
		})
	}
}

func TestValidateBitcoinPaymentAmountAgainstDustLimit(t *testing.T) {
	t.Parallel()

	lightning := makeTestLightning()
	testCases := []struct {
		name         string
		address      string
		minAmountSat uint64
	}{
		{
			name:         "P2PKH",
			address:      testP2PKHAddress,
			minAmountSat: 546,
		},
		{
			name:         "P2SH",
			address:      testP2SHAddress,
			minAmountSat: 540,
		},
		{
			name:         "P2TR",
			address:      testP2TRAddress,
			minAmountSat: 330,
		},
		{
			name:         "P2WPKH",
			address:      testP2WPKHAddress,
			minAmountSat: 294,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			err := lightning.validateBitcoinPaymentAmountAgainstDustLimit(
				testCase.address,
				testCase.minAmountSat-1,
			)
			var amountBelowMinimum *lightningAmountBelowMinimumError
			require.ErrorAs(t, err, &amountBelowMinimum)
			require.Equal(t, testCase.minAmountSat, amountBelowMinimum.minAmountSat)

			require.NoError(t, lightning.validateBitcoinPaymentAmountAgainstDustLimit(
				testCase.address,
				testCase.minAmountSat,
			))
		})
	}
}

func TestFundingLimitForBalance(t *testing.T) {
	t.Parallel()

	for _, testCase := range []struct {
		name              string
		availableSat      int64
		incomingSat       int64
		expectedMarginSat int64
	}{
		{
			name:              "empty balance",
			expectedMarginSat: lightningBalanceLimitSat,
		},
		{
			name:              "available and incoming below limit",
			availableSat:      lightningBalanceLimitSat / 2,
			incomingSat:       lightningBalanceLimitSat/2 - 1,
			expectedMarginSat: 1,
		},
		{
			name:         "available and incoming equal limit",
			availableSat: lightningBalanceLimitSat / 2,
			incomingSat:  lightningBalanceLimitSat / 2,
		},
		{
			name:              "available and incoming exceed limit",
			availableSat:      lightningBalanceLimitSat / 2,
			incomingSat:       lightningBalanceLimitSat/2 + 1,
			expectedMarginSat: -1,
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			balance := accounts.NewBalance(
				coin.NewAmountFromInt64(testCase.availableSat),
				coin.NewAmountFromInt64(testCase.incomingSat),
			)
			limit, err := fundingLimitForBalance(balance)
			require.NoError(t, err)
			require.Equal(t, fundingLimit{
				LimitSat:  lightningBalanceLimitSat,
				MarginSat: testCase.expectedMarginSat,
			}, limit)
		})
	}
}

func TestReceivePaymentAllowsAmountAboveBalanceLimit(t *testing.T) {
	lightning := newTestLightning(t, nil)
	require.NoError(t, lightning.SetAccount(&config.LightningAccountConfig{Code: "v0-test-ln-0"}))
	sdk := &receivePaymentTestSDK{}
	lightning.sdkService = sdk
	lightning.setSDKStatus(SDKStatusReady)
	amountSat := uint64(lightningBalanceLimitSat + 1)

	response, err := lightning.ReceivePayment(amountSat, "Over-limit invoice")
	require.NoError(t, err)
	require.Equal(t, &receivePaymentResponse{Invoice: "lnbc1invoice"}, response)
	require.Equal(t, breez_sdk_spark.ReceivePaymentRequest{
		PaymentMethod: breez_sdk_spark.ReceivePaymentMethodBolt11Invoice{
			Description: "Over-limit invoice",
			AmountSats:  &amountSat,
		},
	}, sdk.request)
}

func TestLightningPaymentError(t *testing.T) {
	t.Parallel()

	unrelatedErr := errors.New("network unavailable")
	unrelatedInvalidInputErr := breez_sdk_spark.NewSdkErrorInvalidInput("Malformed payment request")
	testCases := []struct {
		name                  string
		err                   error
		expectedErr           error
		expectedErrorContains []string
	}{
		{
			name:                  "typed SDK insufficient funds",
			err:                   breez_sdk_spark.NewSdkErrorInsufficientFunds(nil),
			expectedErr:           errLightningInsufficientFunds,
			expectedErrorContains: []string{"SdkError: InsufficientFunds", "lightningInsufficientFunds"},
		},
		{
			name:                  "Spark already used invoice",
			err:                   breez_sdk_spark.NewSdkErrorSparkError("Service error: status: AlreadyExists, message: preimage request already exists for paymentHash abc, details: DUPLICATE_OPERATION"),
			expectedErr:           errLightningInvoiceAlreadyUsed,
			expectedErrorContains: []string{"preimage request already exists", "lightningInvoiceAlreadyUsed"},
		},
		{
			name:        "unrelated SDK invalid input",
			err:         unrelatedInvalidInputErr,
			expectedErr: unrelatedInvalidInputErr,
		},
		{
			name:        "unrelated error",
			err:         unrelatedErr,
			expectedErr: unrelatedErr,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			err := lightningPaymentError(testCase.err)
			require.Equal(t, testCase.expectedErr, errp.Cause(err))
			for _, expectedText := range testCase.expectedErrorContains {
				require.Contains(t, err.Error(), expectedText)
			}
		})
	}
}

func TestErrorResponseAmountBelowMinimum(t *testing.T) {
	t.Parallel()

	response := errorResponse(&lightningAmountBelowMinimumError{minAmountSat: 294})

	require.False(t, response.Success)
	require.Equal(t, string(errLightningAmountBelowMinimum), response.ErrorCode)
	require.Equal(t, map[string]interface{}{"minAmountSat": uint64(294)}, response.ErrorData)
	require.Empty(t, response.ErrorMessage)
}

// Send all preserves the explicitly reviewed debit through fee approval while
// keeping the SDK's gross amount separate from the quote's recipient amount.
func TestSendAllPayment(t *testing.T) {
	t.Parallel()
	for _, paymentType := range []string{paymentInputTypeBitcoinAddress, paymentInputTypeBolt11, paymentInputTypeLNURLPay} {
		t.Run(paymentType, func(t *testing.T) {
			t.Parallel()
			const balanceSat = uint64(1_000)
			feeSat := uint64(100)
			sent := 0
			details := testLNURLPayDetails()
			sdk := &testPaymentSDK{balanceSats: balanceSat}
			sdk.parseInput = func(string) (breez_sdk_spark.InputType, error) {
				return breez_sdk_spark.InputTypeLnurlPay{Field0: details}, nil
			}
			sdk.prepareSend = func(request breez_sdk_spark.PrepareSendPaymentRequest) (breez_sdk_spark.PrepareSendPaymentResponse, error) {
				require.Equal(t, breez_sdk_spark.FeePolicyFeesIncluded, *request.FeePolicy)
				require.Equal(t, balanceSat, (*request.Amount).Uint64())
				response := testStandardBitcoinPrepareResponse(balanceSat, feeSat)
				response.FeePolicy = *request.FeePolicy
				if paymentType == paymentInputTypeBolt11 {
					response.PaymentMethod = breez_sdk_spark.SendPaymentMethodBolt11Invoice{LightningFeeSats: feeSat}
				}
				return response, nil
			}
			sdk.prepareLNURLPay = func(request breez_sdk_spark.PrepareLnurlPayRequest) (breez_sdk_spark.PrepareLnurlPayResponse, error) {
				require.Equal(t, breez_sdk_spark.FeePolicyFeesIncluded, *request.FeePolicy)
				require.Equal(t, balanceSat, request.Amount.Uint64())
				return breez_sdk_spark.PrepareLnurlPayResponse{
					AmountSats: balanceSat, FeeSats: feeSat, FeePolicy: *request.FeePolicy,
				}, nil
			}
			sdk.send = func(request breez_sdk_spark.SendPaymentRequest) (breez_sdk_spark.SendPaymentResponse, error) {
				require.Equal(t, balanceSat, request.PrepareResponse.Amount.Uint64())
				require.Equal(t, breez_sdk_spark.FeePolicyFeesIncluded, request.PrepareResponse.FeePolicy)
				sent++
				return breez_sdk_spark.SendPaymentResponse{
					Payment: breez_sdk_spark.Payment{Status: breez_sdk_spark.PaymentStatusPending},
				}, nil
			}
			sdk.lnurlPay = func(request breez_sdk_spark.LnurlPayRequest) (breez_sdk_spark.LnurlPayResponse, error) {
				require.Equal(t, balanceSat, request.PrepareResponse.AmountSats)
				require.Equal(t, breez_sdk_spark.FeePolicyFeesIncluded, request.PrepareResponse.FeePolicy)
				require.NotEmpty(t, *request.IdempotencyKey)
				sent++
				return breez_sdk_spark.LnurlPayResponse{}, nil
			}
			lightning := newActivePaymentTestLightning(t, sdk)
			prepareRequest := preparePaymentRequest{Type: paymentType, PaymentInput: testP2WPKHAddress, SendAll: true}
			quote, err := lightning.PreparePayment(prepareRequest)
			require.NoError(t, err)
			require.Equal(t, balanceSat-feeSat, quote.AmountSat)
			require.Equal(t, balanceSat, quote.TotalDebitSat)
			require.Equal(t, feeSat, quote.FeeSat)
			require.Zero(t, sent)

			// A larger balance must not increase the reviewed debit. Higher fees need fresh approval.
			sdk.balanceSats = 2_000
			request := sendPaymentRequest{
				Type: paymentType, PaymentInput: testP2WPKHAddress, SendAll: true,
				AmountSat: &quote.TotalDebitSat, ApprovedFeeSat: quote.FeeSat, IdempotencyKey: quote.IdempotencyKey,
			}
			feeSat++
			require.ErrorIs(t, lightning.SendPayment(request), errPaymentApprovalRequired)
			require.Zero(t, sent)

			prepareRequest.AmountSat = &quote.TotalDebitSat
			prepareRequest.IdempotencyKey = quote.IdempotencyKey
			updatedQuote, err := lightning.PreparePayment(prepareRequest)
			require.NoError(t, err)
			require.Equal(t, quote.IdempotencyKey, updatedQuote.IdempotencyKey)
			require.Equal(t, balanceSat, updatedQuote.TotalDebitSat)
			require.Equal(t, balanceSat-feeSat, updatedQuote.AmountSat)
			request.ApprovedFeeSat = updatedQuote.FeeSat
			require.NoError(t, lightning.SendPayment(request))
			require.Equal(t, 1, sent)
		})
	}
}

// Fees consuming the whole budget must not underflow into a large recipient amount
// or produce a usable quote for either Lightning payment method.
func TestSendAllPaymentRejectsFeesConsumingBudget(t *testing.T) {
	t.Parallel()
	for _, paymentType := range []string{paymentInputTypeBolt11, paymentInputTypeLNURLPay} {
		for _, feeSat := range []uint64{1_000, 1_001} {
			t.Run(fmt.Sprintf("%s/fee=%d", paymentType, feeSat), func(t *testing.T) {
				t.Parallel()
				sdk := &testPaymentSDK{
					balanceSats: 1_000,
					parseInput: func(string) (breez_sdk_spark.InputType, error) {
						return breez_sdk_spark.InputTypeLnurlPay{Field0: testLNURLPayDetails()}, nil
					},
					prepareSend: func(breez_sdk_spark.PrepareSendPaymentRequest) (breez_sdk_spark.PrepareSendPaymentResponse, error) {
						return breez_sdk_spark.PrepareSendPaymentResponse{
							Amount: big.NewInt(1_000), FeePolicy: breez_sdk_spark.FeePolicyFeesIncluded,
							PaymentMethod: breez_sdk_spark.SendPaymentMethodBolt11Invoice{LightningFeeSats: feeSat},
						}, nil
					},
					prepareLNURLPay: func(breez_sdk_spark.PrepareLnurlPayRequest) (breez_sdk_spark.PrepareLnurlPayResponse, error) {
						return breez_sdk_spark.PrepareLnurlPayResponse{
							AmountSats: 1_000, FeeSats: feeSat, FeePolicy: breez_sdk_spark.FeePolicyFeesIncluded,
						}, nil
					},
				}
				lightning := newActivePaymentTestLightning(t, sdk)
				quote, err := lightning.PreparePayment(preparePaymentRequest{Type: paymentType, SendAll: true})
				require.ErrorIs(t, err, errLightningInvalidAmount)
				require.Nil(t, quote)
			})
		}
	}
}

func TestSendAllPaymentRejectsInvalidAmounts(t *testing.T) {
	t.Parallel()
	t.Run("empty balance", func(t *testing.T) {
		t.Parallel()
		lightning := newActivePaymentTestLightning(t, &testPaymentSDK{})
		quote, err := lightning.PreparePayment(preparePaymentRequest{Type: paymentInputTypeBolt11, SendAll: true})
		require.ErrorIs(t, err, errLightningInvalidAmount)
		require.Nil(t, quote)
		require.ErrorIs(t, lightning.SendPayment(sendPaymentRequest{Type: paymentInputTypeBolt11, SendAll: true}), errLightningInvalidAmount)
	})
	// Post-fee dust, including zero outputs, must keep the typed minimum error
	// during both review and send and must never reach the SDK's send method.
	for _, feeSat := range []uint64{9_707, 9_999, 10_000, 10_001} {
		t.Run(fmt.Sprintf("bitcoin dust after fees=%d", feeSat), func(t *testing.T) {
			t.Parallel()
			amountSat := uint64(10_000)
			sdk := &testPaymentSDK{balanceSats: amountSat}
			sdk.prepareSend = func(breez_sdk_spark.PrepareSendPaymentRequest) (breez_sdk_spark.PrepareSendPaymentResponse, error) {
				return testBitcoinPrepareResponse(feeSat), nil
			}
			sdk.send = func(breez_sdk_spark.SendPaymentRequest) (breez_sdk_spark.SendPaymentResponse, error) {
				t.Fatal("amount below minimum after fees must not be sent")
				return breez_sdk_spark.SendPaymentResponse{}, nil
			}
			lightning := newActivePaymentTestLightning(t, sdk)
			quote, err := lightning.PreparePayment(preparePaymentRequest{
				Type: paymentInputTypeBitcoinAddress, PaymentInput: testP2WPKHAddress, SendAll: true,
			})
			var belowMinimum *lightningAmountBelowMinimumError
			require.ErrorAs(t, err, &belowMinimum)
			require.Equal(t, uint64(294), belowMinimum.minAmountSat)
			require.Nil(t, quote)

			err = lightning.SendPayment(sendPaymentRequest{
				Type: paymentInputTypeBitcoinAddress, PaymentInput: testP2WPKHAddress, SendAll: true,
				AmountSat: &amountSat, ApprovedFeeSat: feeSat, IdempotencyKey: testCloseWithdrawIdempotencyKey,
			})
			require.ErrorAs(t, err, &belowMinimum)
			require.Equal(t, uint64(294), belowMinimum.minAmountSat)
		})
	}
	t.Run("lnurl maximum", func(t *testing.T) {
		t.Parallel()
		sdk := &testPaymentSDK{balanceSats: 1_001, parseInput: func(string) (breez_sdk_spark.InputType, error) {
			return breez_sdk_spark.InputTypeLnurlPay{Field0: testLNURLPayDetails()}, nil
		}}
		lightning := newActivePaymentTestLightning(t, sdk)
		quote, err := lightning.PreparePayment(preparePaymentRequest{Type: paymentInputTypeLNURLPay, SendAll: true})
		require.Error(t, err)
		require.Nil(t, quote)
	})
}
