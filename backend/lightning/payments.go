// SPDX-License-Identifier: Apache-2.0

package lightning

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"time"

	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/accounts"
	accountsTypes "github.com/BitBoxSwiss/bitbox-wallet-app/backend/accounts/types"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/coin"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/signing"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/errp"
	"github.com/breez/breez-sdk-spark-go/breez_sdk_spark"
	"github.com/btcsuite/btcd/mempool"
	"github.com/btcsuite/btcd/wire/v2"
	"github.com/google/uuid"
)

const (
	errPaymentApprovalRequired      errp.ErrorCode = "paymentApprovalRequired"
	errLightningAmountBelowMinimum  errp.ErrorCode = "lightningAmountBelowMinimum"
	errLightningInvalidAmount       errp.ErrorCode = "lightningInvalidAmount"
	errLightningInvalidPaymentInput errp.ErrorCode = "lightningInvalidPaymentInput"
	errLightningInsufficientFunds   errp.ErrorCode = "lightningInsufficientFunds"
	errLightningInvoiceAlreadyUsed  errp.ErrorCode = "lightningInvoiceAlreadyUsed"
	errLightningPaymentFailed       errp.ErrorCode = "lightningPaymentFailed"
	errLightningWithdrawalFailed    errp.ErrorCode = "lightningWithdrawalFailed"
)

type lightningAmountBelowMinimumError struct {
	minAmountSat uint64
}

func (err *lightningAmountBelowMinimumError) Error() string {
	return errLightningAmountBelowMinimum.Error()
}

func (err *lightningAmountBelowMinimumError) Cause() error {
	return errLightningAmountBelowMinimum
}

type lightningBolt11Invoice struct {
	Invoice     string  `json:"invoice"`
	Description *string `json:"description,omitempty"`
	AmountSat   *uint64 `json:"amountSat,omitempty"`
}

type lightningLNURLPay struct {
	Input        string  `json:"input"`
	Address      *string `json:"address,omitempty"`
	Domain       string  `json:"domain"`
	Description  *string `json:"description,omitempty"`
	MinAmountSat uint64  `json:"minAmountSat"`
	MaxAmountSat uint64  `json:"maxAmountSat"`
}

type lightningBitcoinPaymentInput struct {
	Address     string  `json:"address"`
	AmountSat   *uint64 `json:"amountSat,omitempty"`
	Description *string `json:"description,omitempty"`
}

type paymentInput struct {
	Type           string                        `json:"type"`
	Bolt11         *lightningBolt11Invoice       `json:"invoice,omitempty"`
	LNURLPay       *lightningLNURLPay            `json:"lnurlPay,omitempty"`
	BitcoinAddress *lightningBitcoinPaymentInput `json:"bitcoinAddress,omitempty"`
}

type bitcoinDepositState string

const (
	bitcoinDepositStateConfirming    bitcoinDepositState = "confirming"
	bitcoinDepositStateClaiming      bitcoinDepositState = "claiming"
	bitcoinDepositStateComplete      bitcoinDepositState = "complete"
	bitcoinDepositStateUnclaimed     bitcoinDepositState = "unclaimed"
	bitcoinDepositStateRefundPending bitcoinDepositState = "refundPending"
)

type bitcoinDeposit struct {
	TxID                     string                               `json:"txid"`
	State                    bitcoinDepositState                  `json:"state"`
	ClaimFee                 *coin.FormattedAmountWithConversions `json:"claimFee,omitempty"`
	ClaimFeeSat              *uint64                              `json:"claimFeeSat,omitempty"`
	RefundFeeRateSatPerVbyte *uint64                              `json:"refundFeeRateSatPerVbyte,omitempty"`
}

type lightningPayment struct {
	ID                   string                              `json:"id"`
	Type                 accounts.TxType                     `json:"type"`
	Status               accounts.TxStatus                   `json:"status"`
	Time                 *string                             `json:"time"`
	Description          string                              `json:"description,omitempty"`
	Note                 string                              `json:"note"`
	Amount               coin.FormattedAmountWithConversions `json:"amount"`
	AmountAtTime         coin.FormattedAmountWithConversions `json:"amountAtTime"`
	DeductedAmountAtTime coin.FormattedAmountWithConversions `json:"deductedAmountAtTime"`
	Fee                  coin.FormattedAmountWithConversions `json:"fee"`
	Invoice              string                              `json:"invoice,omitempty"`
	TxID                 string                              `json:"txId,omitempty"`
	BitcoinDeposit       *bitcoinDeposit                     `json:"bitcoinDeposit,omitempty"`
}

type receivePaymentResponse struct {
	Invoice string `json:"invoice"`
}

type preparePaymentRequest struct {
	Type           string  `json:"type"`
	PaymentInput   string  `json:"paymentInput"`
	AmountSat      *uint64 `json:"amountSat,omitempty"`
	SendAll        bool    `json:"sendAll,omitempty"`
	IdempotencyKey string  `json:"idempotencyKey,omitempty"`
}

type sendPaymentRequest struct {
	Type           string  `json:"type"`
	PaymentInput   string  `json:"paymentInput"`
	AmountSat      *uint64 `json:"amountSat"`
	SendAll        bool    `json:"sendAll,omitempty"`
	ApprovedFeeSat uint64  `json:"approvedFeeSat"`
	IdempotencyKey string  `json:"idempotencyKey,omitempty"`
}

type paymentFee struct {
	// AmountSat is the recipient amount; TotalDebitSat includes the fee.
	AmountSat      uint64 `json:"amountSat"`
	FeeSat         uint64 `json:"feeSat"`
	TotalDebitSat  uint64 `json:"totalDebitSat"`
	IdempotencyKey string `json:"idempotencyKey,omitempty"`
}

type closeWithdrawQuote struct {
	IdempotencyKey string                              `json:"idempotencyKey"`
	Balance        coin.FormattedAmountWithConversions `json:"balance"`
	BalanceSat     uint64                              `json:"balanceSat"`
	Fee            coin.FormattedAmountWithConversions `json:"fee"`
	FeeSat         uint64                              `json:"feeSat"`
}

type closeWithdrawResult struct {
	TxID         string `json:"txId,omitempty"`
	WalletClosed bool   `json:"walletClosed"`
}

const (
	paymentInputTypeBitcoinAddress = "bitcoinAddress"
	paymentInputTypeBolt11         = "bolt11"
	paymentInputTypeLNURLPay       = "lnurlPay"
)

type msatToSatRounding int

const (
	roundToFloor msatToSatRounding = iota
	roundToCeil
)

func msatToSat(msat uint64, rounding msatToSatRounding) uint64 {
	if rounding == roundToCeil {
		return (msat + 999) / 1000
	}
	return msat / 1000
}

func validateLNURLPayAmount(payRequest breez_sdk_spark.LnurlPayRequestDetails, amountSat uint64) error {
	if amountSat == 0 {
		return errLightningInvalidAmount
	}
	if amountSat < msatToSat(payRequest.MinSendable, roundToCeil) ||
		amountSat > msatToSat(payRequest.MaxSendable, roundToFloor) {
		return errLightningInvalidAmount
	}
	return nil
}

func lnurlPayDescription(metadataStr string) *string {
	var metadata [][]string
	if err := json.Unmarshal([]byte(metadataStr), &metadata); err != nil {
		return nil
	}
	for _, entry := range metadata {
		// LUD-06 requires a text/plain entry:
		// https://github.com/lnurl/luds/blob/luds/06.md
		// Use the first valid one as the payment description and ignore malformed entries.
		if len(entry) >= 2 && entry[0] == "text/plain" {
			description := entry[1]
			return &description
		}
	}
	return nil
}

func toLightningLNURLPay(inputStr string, payRequest breez_sdk_spark.LnurlPayRequestDetails) lightningLNURLPay {
	return lightningLNURLPay{
		Input:        inputStr,
		Domain:       payRequest.Domain,
		Description:  lnurlPayDescription(payRequest.MetadataStr),
		MinAmountSat: msatToSat(payRequest.MinSendable, roundToCeil),
		MaxAmountSat: msatToSat(payRequest.MaxSendable, roundToFloor),
	}
}

// An @ in the path or query of a payment URI can be unrelated to the recipient.
func paymentAddressCandidate(input string) (string, bool) {
	scheme, value, _ := strings.Cut(input, ":")
	if strings.EqualFold(scheme, "lightning") {
		input = strings.TrimPrefix(value, "//")
		scheme, value, _ = strings.Cut(input, ":")
	}
	target := input
	if strings.EqualFold(scheme, "bitcoin") || strings.EqualFold(scheme, "lnurlp") {
		target, _, _ = strings.Cut(strings.TrimPrefix(value, "//"), "/")
		target, _, _ = strings.Cut(target, "?")
	}
	return input, strings.Contains(target, "@") || strings.Contains(target, "%40")
}

// Check addresses before Breez resolves them for review, fee quotes or payment.
func (lightning *Lightning) parsePaymentDestination(inputStr string) (breez_sdk_spark.InputType, error) {
	inputStr = strings.TrimSpace(inputStr)
	if address, isAddress := paymentAddressCandidate(inputStr); isAddress {
		if _, _, ok := parseLightningAddress(address); !ok {
			return nil, errLightningInvalidPaymentInput
		}
		inputStr = address
	}
	input, err := lightning.sdkService.Parse(inputStr)
	if err != nil {
		lightning.log.WithError(err).Error("Parse lightning payment input failed")
		return nil, errLightningInvalidPaymentInput
	}
	return input, nil
}

// ParsePaymentInput validates and classifies a lightning input string.
func (lightning *Lightning) ParsePaymentInput(inputStr string) (*paymentInput, error) {
	if err := lightning.CheckActive(); err != nil {
		return nil, err
	}
	input, err := lightning.parsePaymentDestination(inputStr)
	if err != nil {
		return nil, err
	}

	switch inputType := input.(type) {
	case breez_sdk_spark.InputTypeBitcoinAddress:
		lightning.log.Debug("Input is Bitcoin address")
		return &paymentInput{
			Type: paymentInputTypeBitcoinAddress,
			BitcoinAddress: &lightningBitcoinPaymentInput{
				Address: inputType.Field0.Address,
			},
		}, nil

	case breez_sdk_spark.InputTypeBip21:
		// The SDK accepts required parameters for payment methods that BitBoxApp cannot execute.
		// Validate against the app's capabilities before selecting a supported fallback method.
		if err := lightning.validateBIP21RequiredParameters(inputType.Field0); err != nil {
			return nil, err
		}
		for _, paymentMethod := range inputType.Field0.PaymentMethods {
			if bolt11Invoice, ok := paymentMethod.(breez_sdk_spark.InputTypeBolt11Invoice); ok {
				return lightning.bolt11PaymentInput(bolt11Invoice, inputType.Field0.Message), nil
			}
		}
		for _, paymentMethod := range inputType.Field0.PaymentMethods {
			if bitcoinAddress, ok := paymentMethod.(breez_sdk_spark.InputTypeBitcoinAddress); ok {
				lightning.log.Debug("Input is BIP21 Bitcoin address")
				amountSat := inputType.Field0.AmountSat
				if amountSat != nil && *amountSat == 0 {
					amountSat = nil
				}
				return &paymentInput{
					Type: paymentInputTypeBitcoinAddress,
					BitcoinAddress: &lightningBitcoinPaymentInput{
						Address:     bitcoinAddress.Field0.Address,
						AmountSat:   amountSat,
						Description: inputType.Field0.Message,
					},
				}, nil
			}
		}

	case breez_sdk_spark.InputTypeBolt11Invoice:
		return lightning.bolt11PaymentInput(inputType, nil), nil

	case breez_sdk_spark.InputTypeLnurlPay:
		lightning.log.Debug("Input is LNURL-Pay request")
		lnurlPay := toLightningLNURLPay(inputStr, inputType.Field0)
		return &paymentInput{
			Type:     paymentInputTypeLNURLPay,
			LNURLPay: &lnurlPay,
		}, nil

	case breez_sdk_spark.InputTypeLightningAddress:
		lightning.log.Debug("Input is Lightning address")
		lnurlPay := toLightningLNURLPay(inputType.Field0.Address, inputType.Field0.PayRequest)
		lnurlPay.Address = &inputType.Field0.Address
		return &paymentInput{
			Type:     paymentInputTypeLNURLPay,
			LNURLPay: &lnurlPay,
		}, nil

	case breez_sdk_spark.InputTypeLnurlWithdraw:
		lightning.log.Debug("Input is unsupported LNURL-Withdraw request")

	case breez_sdk_spark.InputTypeSparkAddress:
		lightning.log.Debug("Input is unsupported Spark address")

	case breez_sdk_spark.InputTypeSparkInvoice:
		lightning.log.Debug("Input is unsupported Spark invoice")

	default:
		lightning.log.Errorf("Input type not supported %T", input)
	}
	return nil, errp.New("Invoice format not supported")
}

func (lightning *Lightning) validateBIP21RequiredParameters(details breez_sdk_spark.Bip21Details) error {
	// Use the resolved URI because the original input can be a BIP353 address rather than a BIP21 URI.
	_, query, _ := strings.Cut(details.Uri, "?")

	for _, parameter := range strings.Split(query, "&") {
		rawKey, value, _ := strings.Cut(parameter, "=")
		key := strings.ToLower(rawKey)
		if !strings.HasPrefix(key, "req-") || key == "req-amount" || key == "req-message" {
			continue
		}

		if key == "req-lightning" {
			// Bip21Details contains the parsed payment methods, but does not retain which method came
			// from this required parameter. Parse its value again to distinguish supported BOLT11
			// invoices from unsupported methods such as BOLT12.
			paymentMethod, err := lightning.parsePaymentDestination(value)
			_, supported := paymentMethod.(breez_sdk_spark.InputTypeBolt11Invoice)
			if err == nil && supported {
				continue
			}
		}

		return errp.WithMessage(
			errLightningInvalidPaymentInput,
			fmt.Sprintf("required BIP21 parameter %q not supported", rawKey),
		)
	}
	return nil
}

func (lightning *Lightning) bolt11PaymentInput(
	inputType breez_sdk_spark.InputTypeBolt11Invoice,
	fallbackDescription *string,
) *paymentInput {
	var amountSat *uint64
	if inputType.Field0.AmountMsat != nil {
		value := msatToSat(*inputType.Field0.AmountMsat, roundToCeil)
		amountSat = &value
	}
	description := inputType.Field0.Description
	if description == nil {
		description = fallbackDescription
	}
	lightning.log.Debug("Input is BOLT11 invoice")
	return &paymentInput{
		Type: paymentInputTypeBolt11,
		Bolt11: &lightningBolt11Invoice{
			Invoice:     inputType.Field0.Invoice.Bolt11,
			Description: description,
			AmountSat:   amountSat,
		},
	}
}

func toLightningPaymentType(paymentType breez_sdk_spark.PaymentType) accounts.TxType {
	switch paymentType {
	case breez_sdk_spark.PaymentTypeReceive:
		return accounts.TxTypeReceive
	default:
		return accounts.TxTypeSend
	}
}

func toLightningPaymentStatus(status breez_sdk_spark.PaymentStatus) accounts.TxStatus {
	switch status {
	case breez_sdk_spark.PaymentStatusCompleted:
		return accounts.TxStatusComplete
	case breez_sdk_spark.PaymentStatusFailed:
		return accounts.TxStatusFailed
	default:
		return accounts.TxStatusPending
	}
}

func (lightning *Lightning) toLightningPayment(payment breez_sdk_spark.Payment) lightningPayment {
	paymentType := toLightningPaymentType(payment.PaymentType)
	amount := coin.NewAmountFromInt64(int64(parseLightningUint(payment.Amount)))
	fee := coin.NewAmountFromInt64(int64(parseLightningUint(payment.Fees)))
	deductedAmount := coin.NewAmountFromInt64(0)
	if paymentType == accounts.TxTypeSend {
		deductedAmount = coin.SumAmounts(amount, fee)
	}

	var timestamp *time.Time
	var formattedTime *string
	if payment.Timestamp > 0 {
		t := time.Unix(int64(payment.Timestamp), 0).UTC()
		timestamp = &t
		formatted := t.Format(time.RFC3339)
		formattedTime = &formatted
	}
	ratesUpdater, btcCoin := lightning.runtimeDependencies()

	result := lightningPayment{
		ID:                   payment.Id,
		Type:                 paymentType,
		Status:               toLightningPaymentStatus(payment.Status),
		Time:                 formattedTime,
		Amount:               amount.FormatWithConversions(btcCoin, false, ratesUpdater),
		AmountAtTime:         amount.FormatWithConversionsAtTime(btcCoin, timestamp, ratesUpdater),
		DeductedAmountAtTime: deductedAmount.FormatWithConversionsAtTime(btcCoin, timestamp, ratesUpdater),
		Fee:                  fee.FormatWithConversions(btcCoin, true, ratesUpdater),
	}
	// Identify pending and completed top-ups from the SDK payment method, even when transaction
	// details are not yet available. Pending payments settle without deposit recovery actions.
	if payment.Method == breez_sdk_spark.PaymentMethodDeposit {
		switch result.Status {
		case accounts.TxStatusPending:
			result.BitcoinDeposit = &bitcoinDeposit{State: bitcoinDepositStateClaiming}
		case accounts.TxStatusComplete:
			result.BitcoinDeposit = &bitcoinDeposit{State: bitcoinDepositStateComplete}
		}
	}

	if payment.Details == nil {
		return result
	}

	switch details := (*payment.Details).(type) {
	case breez_sdk_spark.PaymentDetailsLightning:
		if details.Description != nil {
			result.Description = *details.Description
		}
		result.Invoice = details.Invoice
	case breez_sdk_spark.PaymentDetailsSpark:
		if details.InvoiceDetails != nil {
			if details.InvoiceDetails.Description != nil {
				result.Description = *details.InvoiceDetails.Description
			}
			result.Invoice = details.InvoiceDetails.Invoice
		}
	case breez_sdk_spark.PaymentDetailsDeposit:
		if result.BitcoinDeposit != nil {
			result.BitcoinDeposit.TxID = details.TxId
		}
	case breez_sdk_spark.PaymentDetailsWithdraw:
		result.TxID = details.TxId
	}

	return result
}

func toLightningTransaction(payment breez_sdk_spark.Payment) *accounts.TransactionData {
	if toLightningPaymentStatus(payment.Status) != accounts.TxStatusComplete {
		return nil
	}

	var timestamp *time.Time
	if payment.Timestamp != 0 {
		t := time.Unix(int64(payment.Timestamp), 0).UTC()
		timestamp = &t
	}
	paymentType := toLightningPaymentType(payment.PaymentType)
	amount := coin.NewAmountFromInt64(int64(parseLightningUint(payment.Amount)))
	fee := coin.NewAmountFromInt64(int64(parseLightningUint(payment.Fees)))

	tx := &accounts.TransactionData{
		Fee:              &fee,
		Timestamp:        timestamp,
		Height:           1,
		Status:           accounts.TxStatusComplete,
		Type:             paymentType,
		Amount:           amount,
		CreatedTimestamp: timestamp,
	}
	if paymentType == accounts.TxTypeReceive {
		tx.Fee = nil
	}
	return tx
}

func bitcoinDepositClaimError(claimError *breez_sdk_spark.DepositClaimError) string {
	if claimError == nil {
		return ""
	}
	switch err := (*claimError).(type) {
	case breez_sdk_spark.DepositClaimErrorMaxDepositClaimFeeExceeded:
		return fmt.Sprintf(
			"Claim fee too high: required %d sats",
			err.RequiredFeeSats,
		)
	case breez_sdk_spark.DepositClaimErrorDepositTooSmall:
		return "Deposit too small to claim"
	case breez_sdk_spark.DepositClaimErrorMissingUtxo:
		return "Deposit output could not be found"
	case breez_sdk_spark.DepositClaimErrorGeneric:
		return err.Message
	default:
		return "Deposit could not be claimed"
	}
}

func bitcoinDepositStateFromSDK(deposit breez_sdk_spark.DepositInfo) bitcoinDepositState {
	if isPendingRefund(deposit) {
		return bitcoinDepositStateRefundPending
	}
	if deposit.InstantClaimStatus != nil {
		switch (*deposit.InstantClaimStatus).(type) {
		case breez_sdk_spark.InstantClaimStatusSubmitted:
			return bitcoinDepositStateClaiming
		case breez_sdk_spark.InstantClaimStatusClaimed:
			return bitcoinDepositStateComplete
		}
	}
	if deposit.ClaimError != nil {
		return bitcoinDepositStateUnclaimed
	}
	if deposit.IsMature {
		return bitcoinDepositStateClaiming
	}
	return bitcoinDepositStateConfirming
}

func bitcoinDepositPaymentID(deposit breez_sdk_spark.DepositInfo) string {
	return fmt.Sprintf("bitcoin-deposit:%s:%d", deposit.Txid, deposit.Vout)
}

func (lightning *Lightning) toBitcoinDepositPayment(deposit breez_sdk_spark.DepositInfo) lightningPayment {
	amount := coin.NewAmountFromInt64(int64(deposit.AmountSats))
	ratesUpdater, btcCoin := lightning.runtimeDependencies()
	depositInfo := &bitcoinDeposit{
		TxID:  deposit.Txid,
		State: bitcoinDepositStateFromSDK(deposit),
	}
	status := accounts.TxStatusPending
	if depositInfo.State == bitcoinDepositStateUnclaimed {
		status = accounts.TxStatusFailed
		if feeSat, err := requiredClaimFeeSat(deposit.ClaimError); err == nil {
			fee := lightning.formatSats(feeSat, true)
			depositInfo.ClaimFee = &fee
			depositInfo.ClaimFeeSat = &feeSat
		}
	}

	return lightningPayment{
		ID:                   bitcoinDepositPaymentID(deposit),
		Type:                 accounts.TxTypeReceive,
		Status:               status,
		Amount:               amount.FormatWithConversions(btcCoin, false, ratesUpdater),
		AmountAtTime:         amount.FormatWithConversionsAtTime(btcCoin, nil, ratesUpdater),
		DeductedAmountAtTime: coin.NewAmountFromInt64(0).FormatWithConversionsAtTime(btcCoin, nil, ratesUpdater),
		Fee:                  coin.NewAmountFromInt64(0).FormatWithConversions(btcCoin, true, ratesUpdater),
		BitcoinDeposit:       depositInfo,
	}
}

func (lightning *Lightning) unclaimedDepositsAmount(deposits []breez_sdk_spark.DepositInfo) coin.Amount {
	amount := coin.NewAmountFromInt64(0)
	for _, deposit := range deposits {
		if !isPendingDeposit(deposit) {
			continue
		}
		amount = coin.SumAmounts(amount, coin.NewAmountFromInt64(int64(deposit.AmountSats)))
	}
	return amount
}

func parseLightningUint(value interface{ String() string }) uint64 {
	parsed, err := strconv.ParseUint(value.String(), 10, 64)
	if err != nil {
		return 0
	}
	return parsed
}

func prepareBolt11PaymentRequest(paymentInvoice string, amount *uint64, sendAll bool) breez_sdk_spark.PrepareSendPaymentRequest {
	feePolicy := paymentFeePolicy(sendAll)
	request := breez_sdk_spark.PrepareSendPaymentRequest{
		PaymentRequest: breez_sdk_spark.PaymentRequestInput{Input: paymentInvoice},
		FeePolicy:      &feePolicy,
	}
	if amount != nil {
		optionalAmount := new(big.Int).SetUint64(*amount)
		request.Amount = &optionalAmount
	}
	return request
}

func prepareLNURLPayRequest(
	payRequest breez_sdk_spark.LnurlPayRequestDetails,
	amount uint64,
	sendAll bool,
) breez_sdk_spark.PrepareLnurlPayRequest {
	feePolicy := paymentFeePolicy(sendAll)
	return breez_sdk_spark.PrepareLnurlPayRequest{
		Amount:     new(big.Int).SetUint64(amount),
		PayRequest: payRequest,
		FeePolicy:  &feePolicy,
	}
}

func preparedBolt11PaymentFee(prepareResponse breez_sdk_spark.PrepareSendPaymentResponse) (*paymentFee, error) {
	if paymentMethod, ok := prepareResponse.PaymentMethod.(breez_sdk_spark.SendPaymentMethodBolt11Invoice); ok {
		amountSat := parseLightningUint(prepareResponse.Amount)
		feeSat := paymentMethod.LightningFeeSats
		return preparedPaymentFee(amountSat, feeSat, prepareResponse.FeePolicy), nil
	}
	return nil, errp.Newf("Payment method %v not supported", prepareResponse.PaymentMethod)
}

func preparedLNURLPayFee(prepareResponse breez_sdk_spark.PrepareLnurlPayResponse) *paymentFee {
	return preparedPaymentFee(prepareResponse.AmountSats, prepareResponse.FeeSats, prepareResponse.FeePolicy)
}

func prepareBitcoinPaymentRequest(
	destinationAddress string,
	amountSat uint64,
	feePolicy breez_sdk_spark.FeePolicy,
) breez_sdk_spark.PrepareSendPaymentRequest {
	amount := new(big.Int).SetUint64(amountSat)
	return breez_sdk_spark.PrepareSendPaymentRequest{
		PaymentRequest: breez_sdk_spark.PaymentRequestInput{Input: destinationAddress},
		Amount:         &amount,
		FeePolicy:      &feePolicy,
	}
}

func preparedBitcoinPaymentFee(
	prepareResponse breez_sdk_spark.PrepareSendPaymentResponse,
) (*paymentFee, error) {
	paymentMethod, ok := prepareResponse.PaymentMethod.(breez_sdk_spark.SendPaymentMethodBitcoinAddress)
	if !ok {
		return nil, errp.Newf("Payment method %v not supported", prepareResponse.PaymentMethod)
	}
	feeQuote := paymentMethod.FeeQuote.SpeedFast
	feeSat := feeQuote.UserFeeSat + feeQuote.L1BroadcastFeeSat
	amountSat := parseLightningUint(prepareResponse.Amount)
	return preparedPaymentFee(amountSat, feeSat, prepareResponse.FeePolicy), nil
}

func paymentFeePolicy(sendAll bool) breez_sdk_spark.FeePolicy {
	if sendAll {
		return breez_sdk_spark.FeePolicyFeesIncluded
	}
	return breez_sdk_spark.FeePolicyFeesExcluded
}

func preparedPaymentFee(amountSat, feeSat uint64, feePolicy breez_sdk_spark.FeePolicy) *paymentFee {
	totalDebitSat := amountSat + feeSat
	if feePolicy == breez_sdk_spark.FeePolicyFeesIncluded {
		totalDebitSat = amountSat
		// Clamp invalid outputs to zero so callers can report the appropriate
		// minimum amount without subtracting unsigned values below zero.
		amountSat = 0
		if totalDebitSat > feeSat {
			amountSat = totalDebitSat - feeSat
		}
	}
	return &paymentFee{
		AmountSat:     amountSat,
		FeeSat:        feeSat,
		TotalDebitSat: totalDebitSat,
	}
}

func checkApprovedPaymentFee(fee uint64, approvedFee uint64) error {
	if fee > approvedFee {
		return errPaymentApprovalRequired
	}
	return nil
}

func checkAvailableBalance(amountSat uint64, availableBalance coin.Amount) error {
	if new(big.Int).SetUint64(amountSat).Cmp(availableBalance.BigInt()) > 0 {
		return errLightningInsufficientFunds
	}
	return nil
}

func checkPaymentBalance(fee *paymentFee, availableBalance coin.Amount) error {
	return checkAvailableBalance(fee.TotalDebitSat, availableBalance)
}

func lightningPaymentError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, breez_sdk_spark.ErrSdkErrorInsufficientFunds) {
		return errp.WithMessage(errLightningInsufficientFunds, err.Error())
	}
	errString := strings.ToLower(err.Error())
	if strings.Contains(errString, "preimage request already exists") ||
		(strings.Contains(errString, "duplicate_operation") && strings.Contains(errString, "paymenthash")) {
		return errp.WithMessage(errLightningInvoiceAlreadyUsed, err.Error())
	}
	return err
}

func (lightning *Lightning) parseLNURLPayRequest(inputStr string) (*breez_sdk_spark.LnurlPayRequestDetails, error) {
	input, err := lightning.parsePaymentDestination(inputStr)
	if err != nil {
		return nil, err
	}

	switch inputType := input.(type) {
	case breez_sdk_spark.InputTypeLnurlPay:
		return &inputType.Field0, nil
	case breez_sdk_spark.InputTypeLightningAddress:
		return &inputType.Field0.PayRequest, nil
	default:
		return nil, errLightningInvalidPaymentInput
	}
}

func generateIdempotencyKey() (string, error) {
	key, err := uuid.NewRandom()
	if err != nil {
		return "", errp.Wrap(err, "generate idempotency key")
	}
	return key.String(), nil
}

// PreparePayment computes the fee quote for the provided payment input.
func (lightning *Lightning) PreparePayment(request preparePaymentRequest) (*paymentFee, error) {
	if request.SendAll && request.AmountSat == nil {
		availableBalance, err := lightning.availableBalance()
		if err != nil {
			return nil, err
		}
		amountSat := availableBalance.BigInt().Uint64()
		if amountSat == 0 {
			return nil, errLightningInvalidAmount
		}
		request.AmountSat = &amountSat
	}
	fee, err := lightning.preparePayment(request)
	if err != nil && !errors.Is(err, errLightningInsufficientFunds) {
		return nil, err
	}
	if request.SendAll && fee != nil && fee.AmountSat == 0 {
		return nil, errLightningInvalidAmount
	}
	return fee, err
}

func (lightning *Lightning) preparePayment(request preparePaymentRequest) (*paymentFee, error) {
	switch request.Type {
	case paymentInputTypeBitcoinAddress:
		if request.AmountSat == nil {
			return nil, errLightningInvalidAmount
		}
		_, fee, err := lightning.prepareBitcoinPayment(
			request.PaymentInput,
			*request.AmountSat,
			request.IdempotencyKey,
			paymentFeePolicy(request.SendAll),
		)
		return fee, err
	case paymentInputTypeBolt11:
		return lightning.prepareBolt11Payment(request.PaymentInput, request.AmountSat, request.IdempotencyKey, request.SendAll)
	case paymentInputTypeLNURLPay:
		return lightning.prepareLNURLPay(request.PaymentInput, request.AmountSat, request.IdempotencyKey, request.SendAll)
	default:
		return nil, errp.New("Payment type not supported")
	}
}

func (lightning *Lightning) prepareBolt11Payment(
	paymentInvoice string,
	amountSat *uint64,
	idempotencyKey string,
	sendAll bool,
) (*paymentFee, error) {
	if err := lightning.CheckActive(); err != nil {
		return nil, err
	}
	prepareResponse, err := lightning.sdkService.PrepareSendPayment(prepareBolt11PaymentRequest(paymentInvoice, amountSat, sendAll))
	if err != nil {
		lightning.log.WithError(err).Error("Prepare lightning payment failed")
		return nil, lightningPaymentError(err)
	}

	fee, err := preparedBolt11PaymentFee(prepareResponse)
	if err != nil {
		return nil, err
	}
	// A retry may follow a payment whose response was lost, so only new attempts check the current balance.
	if idempotencyKey == "" {
		availableBalance, err := lightning.availableBalance()
		if err != nil {
			return nil, err
		}
		if err := checkPaymentBalance(fee, availableBalance); err != nil {
			return fee, err
		}
		idempotencyKey, err = generateIdempotencyKey()
		if err != nil {
			return nil, err
		}
	}
	fee.IdempotencyKey = idempotencyKey
	lightning.log.Debug("Prepared Lightning payment")
	return fee, nil
}

func (lightning *Lightning) prepareLNURLPay(
	inputStr string,
	amountSat *uint64,
	idempotencyKey string,
	sendAll bool,
) (*paymentFee, error) {
	if err := lightning.CheckActive(); err != nil {
		return nil, err
	}
	if amountSat == nil || *amountSat == 0 {
		return nil, errLightningInvalidAmount
	}
	payRequest, err := lightning.parseLNURLPayRequest(inputStr)
	if err != nil {
		return nil, err
	}
	if err := validateLNURLPayAmount(*payRequest, *amountSat); err != nil {
		return nil, err
	}

	prepareResponse, err := lightning.sdkService.PrepareLnurlPay(prepareLNURLPayRequest(*payRequest, *amountSat, sendAll))
	if err != nil {
		lightning.log.WithError(err).Error("Prepare LNURL-Pay failed")
		return nil, lightningPaymentError(err)
	}

	fee := preparedLNURLPayFee(prepareResponse)
	// A retry may follow a payment whose response was lost, so only new attempts check the current balance.
	if idempotencyKey == "" {
		availableBalance, err := lightning.availableBalance()
		if err != nil {
			return nil, err
		}
		if err := checkPaymentBalance(fee, availableBalance); err != nil {
			return fee, err
		}
		idempotencyKey, err = generateIdempotencyKey()
		if err != nil {
			return nil, err
		}
	}
	fee.IdempotencyKey = idempotencyKey
	lightning.log.Debug("Prepared LNURL-Pay payment")
	return fee, nil
}

// SendPayment executes the provided payment input.
func (lightning *Lightning) SendPayment(request sendPaymentRequest) error {
	if request.SendAll && (request.AmountSat == nil || *request.AmountSat == 0) {
		return errLightningInvalidAmount
	}
	switch request.Type {
	case paymentInputTypeBitcoinAddress:
		return lightning.sendBitcoinPayment(request)
	case paymentInputTypeBolt11:
		return lightning.sendBolt11Payment(request)
	case paymentInputTypeLNURLPay:
		return lightning.sendLNURLPay(request)
	default:
		return errp.New("Payment type not supported")
	}
}

// lookupPayment returns nil when the SDK has no payment with this idempotency key.
func (lightning *Lightning) lookupPayment(idempotencyKey string) (*breez_sdk_spark.Payment, error) {
	response, err := lightning.sdkService.GetPayment(breez_sdk_spark.GetPaymentRequest{
		PaymentId: idempotencyKey,
	})
	if err == nil {
		return &response.Payment, nil
	}
	// SQLite reports a missing payment as a StorageError with "Query returned no rows";
	// an explicit SDK NotFound maps to InvalidInput("Not found"). Only accept these
	// exact errors so a failed lookup cannot trigger another withdrawal.
	var invalidInput *breez_sdk_spark.SdkErrorInvalidInput
	var storageError *breez_sdk_spark.SdkErrorStorageError
	notFound := errors.As(err, &invalidInput) && invalidInput.Field0 == "Not found" ||
		errors.As(err, &storageError) && storageError.Field0 == "Underlying implementation error: Query returned no rows"
	if notFound {
		return nil, nil
	}
	return nil, lightningPaymentError(err)
}

func (lightning *Lightning) sendBitcoinPayment(request sendPaymentRequest) error {
	if request.AmountSat == nil || *request.AmountSat == 0 {
		return errLightningInvalidAmount
	}
	if request.IdempotencyKey == "" {
		return errp.WithMessage(errLightningInvalidPaymentInput, "idempotency key missing")
	}
	if err := lightning.CheckActive(); err != nil {
		return err
	}
	// A previous send may have spent the balance despite losing its response.
	// Reconcile that attempt before preparing a payment with the remaining funds.
	payment, err := lightning.lookupPayment(request.IdempotencyKey)
	if err != nil {
		return err
	}
	if payment != nil {
		switch payment.Status {
		case breez_sdk_spark.PaymentStatusPending, breez_sdk_spark.PaymentStatusCompleted:
			return nil
		case breez_sdk_spark.PaymentStatusFailed:
			return errLightningWithdrawalFailed
		default:
			return errp.Newf("unexpected Bitcoin withdrawal status: %d", payment.Status)
		}
	}

	prepareResponse, fee, err := lightning.prepareBitcoinPayment(
		request.PaymentInput,
		*request.AmountSat,
		request.IdempotencyKey,
		paymentFeePolicy(request.SendAll),
	)
	if err != nil {
		return err
	}
	if err := checkApprovedPaymentFee(fee.FeeSat, request.ApprovedFeeSat); err != nil {
		return err
	}

	var options breez_sdk_spark.SendPaymentOptions = breez_sdk_spark.SendPaymentOptionsBitcoinAddress{
		// RBF would require the Spark Entity to co-sign, which the SDK does not support.
		// Use the fastest fee to minimize the risk of the transaction getting stuck in the mempool.
		ConfirmationSpeed: breez_sdk_spark.OnchainConfirmationSpeedFast,
	}
	_, err = lightning.sdkService.SendPayment(breez_sdk_spark.SendPaymentRequest{
		PrepareResponse: prepareResponse,
		Options:         &options,
		IdempotencyKey:  &request.IdempotencyKey,
	})
	if err != nil {
		lightning.log.WithError(err).Error("Send Bitcoin payment failed")
		return lightningPaymentError(err)
	}
	return nil
}

func (lightning *Lightning) sendBolt11Payment(request sendPaymentRequest) error {
	if err := lightning.CheckActive(); err != nil {
		return err
	}
	if request.IdempotencyKey == "" {
		return errp.WithMessage(errLightningInvalidPaymentInput, "idempotency key missing")
	}
	// Reconcile an existing attempt before fee fetching can block its replay.
	payment, err := lightning.lookupPayment(request.IdempotencyKey)
	if err != nil {
		return err
	}
	if payment != nil {
		if payment.Status == breez_sdk_spark.PaymentStatusFailed {
			return errLightningPaymentFailed
		}
		return nil
	}
	lightning.log.Info("Sending Lightning payment")

	prepareResponse, err := lightning.sdkService.PrepareSendPayment(prepareBolt11PaymentRequest(request.PaymentInput, request.AmountSat, request.SendAll))
	if err != nil {
		lightning.log.WithError(err).Error("Prepare send lightning payment failed")
		return lightningPaymentError(err)
	}

	fee, err := preparedBolt11PaymentFee(prepareResponse)
	if err != nil {
		return err
	}
	if err := checkApprovedPaymentFee(fee.FeeSat, request.ApprovedFeeSat); err != nil {
		return err
	}

	var options breez_sdk_spark.SendPaymentOptions = breez_sdk_spark.SendPaymentOptionsBolt11Invoice{
		PreferSpark: false,
	}

	payRequest := breez_sdk_spark.SendPaymentRequest{
		PrepareResponse: prepareResponse,
		Options:         &options,
		IdempotencyKey:  &request.IdempotencyKey,
	}
	// New attempts were balance-checked during prepare. A retry must reach the SDK even if the
	// original payment already reduced the balance.
	response, err := lightning.sdkService.SendPayment(payRequest)

	if err != nil {
		lightning.log.WithError(err).Error("Send lightning payment failed")
		return lightningPaymentError(err)
	}
	if response.Payment.Status == breez_sdk_spark.PaymentStatusFailed {
		return errLightningPaymentFailed
	}
	return nil
}

func (lightning *Lightning) sendLNURLPay(request sendPaymentRequest) error {
	if err := lightning.CheckActive(); err != nil {
		return err
	}
	if request.AmountSat == nil || *request.AmountSat == 0 {
		return errLightningInvalidAmount
	}
	if request.IdempotencyKey == "" {
		return errp.WithMessage(errLightningInvalidPaymentInput, "idempotency key missing")
	}

	lightning.log.Info("Sending LNURL-Pay payment")

	payRequest, err := lightning.parseLNURLPayRequest(request.PaymentInput)
	if err != nil {
		return err
	}
	if err := validateLNURLPayAmount(*payRequest, *request.AmountSat); err != nil {
		return err
	}

	prepareResponse, err := lightning.sdkService.PrepareLnurlPay(prepareLNURLPayRequest(*payRequest, *request.AmountSat, request.SendAll))
	if err != nil {
		lightning.log.WithError(err).Error("Prepare LNURL-Pay failed")
		return lightningPaymentError(err)
	}

	fee := preparedLNURLPayFee(prepareResponse)
	if err := checkApprovedPaymentFee(fee.FeeSat, request.ApprovedFeeSat); err != nil {
		return err
	}

	// New attempts were balance-checked during prepare. A retry must reach the SDK even if the
	// original payment already reduced the balance.
	_, err = lightning.sdkService.LnurlPay(breez_sdk_spark.LnurlPayRequest{
		PrepareResponse: prepareResponse,
		IdempotencyKey:  &request.IdempotencyKey,
	})
	if err != nil {
		lightning.log.WithError(err).Error("Send LNURL-Pay failed")
		return lightningPaymentError(err)
	}
	return nil
}

type bitcoinAddressToPkScripter interface {
	AddressToPkScript(string) ([]byte, error)
}

func (lightning *Lightning) validateBitcoinPaymentAmountAgainstDustLimit(
	destinationAddress string,
	amountSat uint64,
) error {
	_, lightningCoin := lightning.runtimeDependencies()
	btcCoin, ok := lightningCoin.(bitcoinAddressToPkScripter)
	if !ok {
		return errp.New("Bitcoin coin does not support address-to-script conversion")
	}
	pkScript, err := btcCoin.AddressToPkScript(destinationAddress)
	if err != nil {
		return errp.WithMessage(errLightningInvalidPaymentInput, err.Error())
	}

	minAmountSat := uint64(mempool.GetDustThreshold(wire.NewTxOut(0, pkScript)))
	if amountSat < minAmountSat {
		return &lightningAmountBelowMinimumError{minAmountSat: minAmountSat}
	}
	return nil
}

func (lightning *Lightning) prepareBitcoinPayment(
	destinationAddress string,
	amountSat uint64,
	idempotencyKey string,
	feePolicy breez_sdk_spark.FeePolicy,
) (breez_sdk_spark.PrepareSendPaymentResponse, *paymentFee, error) {
	if err := lightning.CheckActive(); err != nil {
		return breez_sdk_spark.PrepareSendPaymentResponse{}, nil, err
	}
	if amountSat == 0 {
		return breez_sdk_spark.PrepareSendPaymentResponse{}, nil, errLightningInvalidAmount
	}
	// The SDK rejects dust outputs during preparation with a generic error. Validate first so
	// callers receive the actionable minimum amount instead. With included fees, the exact output
	// amount depends on the preparation result, so the SDK can still return a generic error first.
	if err := lightning.validateBitcoinPaymentAmountAgainstDustLimit(destinationAddress, amountSat); err != nil {
		return breez_sdk_spark.PrepareSendPaymentResponse{}, nil, err
	}
	availableBalance, err := lightning.availableBalance()
	if err != nil {
		return breez_sdk_spark.PrepareSendPaymentResponse{}, nil, err
	}
	if err := checkAvailableBalance(amountSat, availableBalance); err != nil {
		return breez_sdk_spark.PrepareSendPaymentResponse{}, nil, err
	}

	prepareResponse, err := lightning.sdkService.PrepareSendPayment(
		prepareBitcoinPaymentRequest(destinationAddress, amountSat, feePolicy),
	)
	if err != nil {
		lightning.log.WithError(err).Error("Prepare Bitcoin payment failed")
		return breez_sdk_spark.PrepareSendPaymentResponse{}, nil, lightningPaymentError(err)
	}

	fee, err := preparedBitcoinPaymentFee(prepareResponse)
	if err != nil {
		return breez_sdk_spark.PrepareSendPaymentResponse{}, nil, err
	}
	if err := checkPaymentBalance(fee, availableBalance); err != nil {
		return prepareResponse, fee, err
	}
	// The SDK checks the cheapest fee during preparation, but payments use the fast fee.
	if err := lightning.validateBitcoinPaymentAmountAgainstDustLimit(destinationAddress, fee.AmountSat); err != nil {
		return prepareResponse, fee, err
	}
	if idempotencyKey == "" {
		idempotencyKey, err = generateIdempotencyKey()
		if err != nil {
			return breez_sdk_spark.PrepareSendPaymentResponse{}, nil, err
		}
	}
	fee.IdempotencyKey = idempotencyKey
	return prepareResponse, fee, nil
}

func (lightning *Lightning) onChainDestinationAddress(
	destinationAccountCode accountsTypes.Code,
) (string, error) {
	account, err := lightning.getAccount(destinationAccountCode)
	if err != nil {
		return "", err
	}
	if !coin.IsBitcoinOnly(account.Coin().Code()) {
		return "", errp.Newf("account %q is not a Bitcoin account", destinationAccountCode)
	}
	addressLists, err := account.GetUnusedReceiveAddresses()
	if err != nil {
		return "", err
	}

	receiveScriptType, err := lightning.getReceiveScriptType(destinationAccountCode)
	if err != nil {
		return "", err
	}
	var addressList *accounts.AddressList
	if receiveScriptType != nil {
		addressList = accounts.FindAddressListByScriptType(addressLists, *receiveScriptType)
	}
	if addressList == nil {
		addressList = accounts.FindAddressListByScriptType(addressLists, signing.ScriptTypeP2WPKH)
	}
	if addressList == nil && len(addressLists) > 0 {
		addressList = &addressLists[0]
	}
	if addressList == nil || len(addressList.Addresses) == 0 {
		return "", errp.New("no receive address available")
	}
	return addressList.Addresses[0].EncodeForHumans(), nil
}

func (lightning *Lightning) formatSats(amountSat uint64, isFee bool) coin.FormattedAmountWithConversions {
	amount := coin.NewAmount(new(big.Int).SetUint64(amountSat))
	ratesUpdater, btcCoin := lightning.runtimeDependencies()
	return amount.FormatWithConversions(btcCoin, isFee, ratesUpdater)
}

// isPendingRefund reports whether the SDK has a signed refund awaiting broadcast.
// These refunds stay visible for automatic rebroadcast or a manual retry. A refund
// transaction ID alone does not establish that its broadcast is still pending.
func isPendingRefund(deposit breez_sdk_spark.DepositInfo) bool {
	if deposit.RefundTxId == nil || deposit.RefundState == nil {
		return false
	}
	_, pending := (*deposit.RefundState).(breez_sdk_spark.RefundStateBroadcastPending)
	return pending
}

// isPendingDeposit reports whether a deposit can still credit the Lightning balance.
// Confirming deposits, failed claims, and submitted claims awaiting credit count as
// incoming. Signed refunds do not, nor do claimed deposits that remain listed until
// the provider spends their outputs.
func isPendingDeposit(deposit breez_sdk_spark.DepositInfo) bool {
	if deposit.RefundTxId != nil {
		return false
	}
	if deposit.InstantClaimStatus == nil {
		return true
	}
	_, claimed := (*deposit.InstantClaimStatus).(breez_sdk_spark.InstantClaimStatusClaimed)
	return !claimed
}

// PrepareCloseWithdraw prepares an on-chain payment that spends the full Lightning balance.
func (lightning *Lightning) PrepareCloseWithdraw(
	destinationAccountCode accountsTypes.Code,
	idempotencyKey string,
) (*closeWithdrawQuote, error) {
	availableBalance, err := lightning.availableBalance()
	if err != nil {
		return nil, err
	}
	if availableBalance.BigInt().Sign() <= 0 {
		return nil, errLightningInvalidAmount
	}
	destinationAddress, err := lightning.onChainDestinationAddress(destinationAccountCode)
	if err != nil {
		return nil, err
	}
	amountSat := availableBalance.BigInt().Uint64()
	_, fee, err := lightning.prepareBitcoinPayment(
		destinationAddress,
		amountSat,
		idempotencyKey,
		breez_sdk_spark.FeePolicyFeesIncluded,
	)
	if err != nil {
		var amountBelowMinimum *lightningAmountBelowMinimumError
		if fee != nil && errors.As(err, &amountBelowMinimum) {
			// The user approves the full balance, so include fees in its required minimum.
			return nil, &lightningAmountBelowMinimumError{minAmountSat: amountBelowMinimum.minAmountSat + fee.FeeSat}
		}
		// Preserve the SDK's preparation reason without its binding error wrapper.
		var invalidInput *breez_sdk_spark.SdkErrorInvalidInput
		if errors.As(err, &invalidInput) {
			return nil, errp.New(invalidInput.Field0)
		}
		return nil, err
	}
	feeAmount := coin.NewAmountFromInt64(int64(fee.FeeSat))
	ratesUpdater, btcCoin := lightning.runtimeDependencies()
	return &closeWithdrawQuote{
		IdempotencyKey: fee.IdempotencyKey,
		Balance:        availableBalance.FormatWithConversions(btcCoin, false, ratesUpdater),
		BalanceSat:     amountSat,
		Fee:            feeAmount.FormatWithConversions(btcCoin, true, ratesUpdater),
		FeeSat:         fee.FeeSat,
	}, nil
}

// CloseWithdraw spends the full Lightning balance on-chain and then deactivates the wallet.
func (lightning *Lightning) CloseWithdraw(
	destinationAccountCode accountsTypes.Code,
	approvedBalanceSat uint64,
	approvedFeeSat uint64,
	idempotencyKey string,
) (*closeWithdrawResult, error) {
	if err := lightning.CheckActive(); err != nil {
		return nil, err
	}
	if _, err := uuid.Parse(idempotencyKey); err != nil {
		return nil, errp.WithMessage(errLightningInvalidPaymentInput, "invalid idempotency key")
	}
	// A previous send may have spent the balance already. Reconcile its result before
	// checking the balance or preparing a new withdrawal with spendable leaves.
	payment, err := lightning.lookupPayment(idempotencyKey)
	if err != nil {
		return nil, err
	}
	if payment != nil {
		return lightning.closeWithdrawPaymentResult(*payment)
	}
	availableBalance, err := lightning.availableBalance()
	if err != nil {
		return nil, err
	}
	amountSat := availableBalance.BigInt().Uint64()
	if amountSat != approvedBalanceSat {
		return nil, errPaymentApprovalRequired
	}
	if availableBalance.BigInt().Sign() <= 0 {
		return nil, errLightningInvalidAmount
	}
	destinationAddress, err := lightning.onChainDestinationAddress(destinationAccountCode)
	if err != nil {
		return nil, err
	}
	prepareResponse, fee, err := lightning.prepareBitcoinPayment(
		destinationAddress,
		amountSat,
		idempotencyKey,
		breez_sdk_spark.FeePolicyFeesIncluded,
	)
	if err != nil {
		return nil, err
	}
	if err := checkApprovedPaymentFee(fee.FeeSat, approvedFeeSat); err != nil {
		return nil, err
	}

	var options breez_sdk_spark.SendPaymentOptions = breez_sdk_spark.SendPaymentOptionsBitcoinAddress{
		ConfirmationSpeed: breez_sdk_spark.OnchainConfirmationSpeedFast,
	}
	response, err := lightning.sdkService.SendPayment(breez_sdk_spark.SendPaymentRequest{
		PrepareResponse: prepareResponse,
		Options:         &options,
		IdempotencyKey:  &idempotencyKey,
	})
	if err != nil {
		lightning.log.WithError(err).Error("Send Bitcoin payment failed")
		return nil, lightningPaymentError(err)
	}

	return lightning.closeWithdrawPaymentResult(response.Payment)
}

func (lightning *Lightning) closeWithdrawPaymentResult(payment breez_sdk_spark.Payment) (*closeWithdrawResult, error) {
	switch payment.Status {
	case breez_sdk_spark.PaymentStatusFailed:
		// A terminal failure allows a newly approved withdrawal with a fresh key.
		return nil, errLightningWithdrawalFailed
	case breez_sdk_spark.PaymentStatusPending, breez_sdk_spark.PaymentStatusCompleted:
		// Close optimistically with a txid, without waiting for broadcast or confirmation.
	default:
		return nil, errp.Newf("unexpected Bitcoin withdrawal status: %d", payment.Status)
	}
	if payment.Details == nil {
		return nil, errp.New("Bitcoin withdrawal details missing")
	}
	details, ok := (*payment.Details).(breez_sdk_spark.PaymentDetailsWithdraw)
	if !ok || details.TxId == "" {
		return nil, errp.New("Bitcoin withdrawal details missing")
	}
	result := &closeWithdrawResult{TxID: details.TxId}
	if err := lightning.Deactivate(); err != nil {
		lightning.log.WithError(err).Error("Bitcoin withdrawal succeeded but Lightning wallet deactivation failed")
		return result, nil
	}
	result.WalletClosed = true
	return result, nil
}

// BoardingAddress returns a bitcoin address that can be used to fund lightning.
func (lightning *Lightning) BoardingAddress() (string, error) {
	if err := lightning.CheckActive(); err != nil {
		return "", err
	}
	request := breez_sdk_spark.ReceivePaymentRequest{
		PaymentMethod: breez_sdk_spark.ReceivePaymentMethodBitcoinAddress{},
	}

	response, err := lightning.sdkService.ReceivePayment(request)
	if err != nil {
		return "", err
	}

	paymentRequest := response.PaymentRequest
	lightning.log.Debug("Created Bitcoin funding address")

	return paymentRequest, nil
}

// ReceivePayment creates a BOLT11 invoice and returns an app-facing response.
func (lightning *Lightning) ReceivePayment(amountSat uint64, description string) (*receivePaymentResponse, error) {
	if err := lightning.CheckActive(); err != nil {
		return nil, err
	}
	if len(description) < 1 {
		description = "Send to BitBoxApp"
	}

	request := breez_sdk_spark.ReceivePaymentRequest{
		PaymentMethod: breez_sdk_spark.ReceivePaymentMethodBolt11Invoice{
			Description: description,
			AmountSats:  &amountSat,
		},
	}

	response, err := lightning.sdkService.ReceivePayment(request)
	if err != nil {
		return nil, err
	}

	lightning.log.Debug("Created Lightning invoice")
	return &receivePaymentResponse{Invoice: response.PaymentRequest}, nil
}

func (lightning *Lightning) listPayments() ([]breez_sdk_spark.Payment, error) {
	if err := lightning.CheckActive(); err != nil {
		return nil, err
	}
	assetFilter := breez_sdk_spark.AssetFilter(breez_sdk_spark.AssetFilterBitcoin{})
	response, err := lightning.sdkService.ListPayments(breez_sdk_spark.ListPaymentsRequest{
		AssetFilter: &assetFilter,
	})
	if err != nil {
		return nil, errp.Wrap(err, "breez: list payments")
	}
	return response.Payments, nil
}

// ListPayments fetches lightning payments and converts them to the app-facing contract.
func (lightning *Lightning) ListPayments() ([]lightningPayment, error) {
	rawPayments, err := lightning.listPayments()
	if err != nil {
		return nil, err
	}
	deposits, err := lightning.sdkService.ListUnclaimedDeposits(breez_sdk_spark.ListUnclaimedDepositsRequest{})
	if err != nil {
		return nil, errp.Wrap(err, "breez: list unclaimed deposits")
	}

	lightning.log.Debug("Listed Lightning payments")

	// SDK payments are authoritative for deposits already represented in payment history.
	listedDeposits := make(map[breez_sdk_spark.PaymentDetailsDeposit]bool)
	for _, payment := range rawPayments {
		if payment.Details != nil {
			if details, ok := (*payment.Details).(breez_sdk_spark.PaymentDetailsDeposit); ok {
				listedDeposits[details] = true
			}
		}
	}

	payments := make([]lightningPayment, 0, len(deposits.Deposits)+len(rawPayments))
	for _, deposit := range deposits.Deposits {
		if !isPendingDeposit(deposit) && !isPendingRefund(deposit) {
			continue
		}
		outpoint := breez_sdk_spark.PaymentDetailsDeposit{TxId: deposit.Txid, Vout: deposit.Vout}
		if listedDeposits[outpoint] {
			continue
		}
		payments = append(payments, lightning.toBitcoinDepositPayment(deposit))
	}
	if len(payments) > 0 {
		feeRate, err := lightning.recommendedRefundFeeRate()
		if err != nil {
			lightning.log.WithError(err).Warn("Failed to get Bitcoin deposit refund fee rate")
		} else {
			for i := range payments {
				payments[i].BitcoinDeposit.RefundFeeRateSatPerVbyte = &feeRate
			}
		}
	}
	for _, payment := range rawPayments {
		payments = append(payments, lightning.toLightningPayment(payment))
	}
	accountNotes, err := lightning.Notes()
	if err != nil {
		lightning.log.WithError(err).Warn("Failed to load Lightning payment notes")
		return payments, nil
	}
	for i := range payments {
		payments[i].Note = accountNotes.TxNote(payments[i].ID)
	}
	return payments, nil
}

// Transactions fetches lightning payments and converts them to generic transaction data for charting.
func (lightning *Lightning) Transactions() (accounts.OrderedTransactions, error) {
	rawPayments, err := lightning.listPayments()
	if err != nil {
		return nil, err
	}

	txs := make([]*accounts.TransactionData, 0, len(rawPayments))
	for _, payment := range rawPayments {
		tx := toLightningTransaction(payment)
		if tx != nil {
			txs = append(txs, tx)
		}
	}
	return accounts.NewOrderedTransactions(txs), nil
}
