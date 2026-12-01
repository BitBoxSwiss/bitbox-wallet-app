// SPDX-License-Identifier: Apache-2.0

package backend

import (
	"context"
	"errors"
	"slices"
	"sort"
	"strings"

	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/accounts"
	accountErrors "github.com/BitBoxSwiss/bitbox-wallet-app/backend/accounts/errors"
	accountsTypes "github.com/BitBoxSwiss/bitbox-wallet-app/backend/accounts/types"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc"
	btcaddresses "github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/addresses"
	coinpkg "github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/coin"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/eth"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/config"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/keystore"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/market/swapkit"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/paymentrequest"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/errp"
	addresspkg "github.com/btcsuite/btcd/address/v2"
	"github.com/ethereum/go-ethereum/common"
)

// SwapAccount contains the backend-native data needed to serialize swap accounts.
type SwapAccount struct {
	Keystore          config.Keystore
	KeystoreConnected bool
	AccountConfig     *config.Account
	AccountCoin       coinpkg.Coin
	ParentAccountCode *accountsTypes.Code
}

// SwapSignTxInput mirrors the existing frontend tx proposal input shape.
type SwapSignTxInput struct {
	Address        string                 `json:"address"`
	Amount         string                 `json:"amount"`
	UseHighestFee  bool                   `json:"useHighestFee"`
	SendAll        string                 `json:"sendAll"`
	SelectedUTXOS  []string               `json:"selectedUTXOS"`
	PaymentRequest *paymentrequest.Slip24 `json:"paymentRequest"`
}

// SwapPreparation contains everything the frontend needs to reuse the regular account tx flow.
type SwapPreparation struct {
	ExpectedOutput coinpkg.FormattedAmountWithConversions `json:"expectedOutput"`
	SwapID         string                                 `json:"swapId"`
	TxInput        SwapSignTxInput                        `json:"txInput"`
}

// SwapAccounts contains the sell and buy accounts needed by the swap screen.
type SwapAccounts struct {
	SellAccounts           []SwapAccount
	BuyAccounts            []SwapAccount
	DefaultSellAccountCode *accountsTypes.Code
	DefaultBuyAccountCode  *accountsTypes.Code
}

// SwapConnectedKeystore describes whether the currently connected keystore is absent, multi, or btc-only.
type SwapConnectedKeystore string

const (
	swapConnectedKeystoreNone    SwapConnectedKeystore = "none"
	swapConnectedKeystoreMulti   SwapConnectedKeystore = "multi"
	swapConnectedKeystoreBTCOnly SwapConnectedKeystore = "btc-only"
)

// SwapStatus summarizes swap availability, the connected keystore, and its firmware requirement.
type SwapStatus struct {
	Available               bool                  `json:"available"`
	ConnectedKeystore       SwapConnectedKeystore `json:"connectedKeystore"`
	FirmwareUpgradeRequired bool                  `json:"firmwareUpgradeRequired"`
}

// SwapQuoteResult can include routes even when the sell amount exceeds the balance.
type SwapQuoteResult struct {
	Quote *swapkit.QuoteResponse
	// ValidationErrorCode reports a balance error independently of quote retrieval.
	ValidationErrorCode errp.ErrorCode
}

// SwapQuote validates the sell amount, fetches routes, and checks the parent account's gas funds.
// Amount validation is reported independently of quote retrieval errors.
func (backend *Backend) SwapQuote(
	sellAccountCode accountsTypes.Code,
	buyCoinCode, sellAmount string,
) (SwapQuoteResult, *swapkit.APIError) {
	errorResult := func(code errp.ErrorCode, message string) (SwapQuoteResult, *swapkit.APIError) {
		return SwapQuoteResult{}, &swapkit.APIError{ErrorCode: code, Message: message}
	}
	sellAccount, err := backend.GetAccountFromCode(sellAccountCode)
	if err != nil {
		return errorResult(swapkit.ErrInvalidRequest, err.Error())
	}
	buyCoin, err := backend.Coin(coinpkg.Code(buyCoinCode))
	if err != nil {
		return errorResult(swapkit.ErrInvalidRequest, err.Error())
	}
	var validationErrorCode errp.ErrorCode
	sellCoin := sellAccount.Coin()
	parsedAmount, err := sellCoin.ParseAmount(sellAmount)
	if err != nil {
		return errorResult(swapkit.ErrInvalidRequest, err.Error())
	}
	if err := swapkit.ValidateSwapSellAmount(sellAccount, parsedAmount); err != nil {
		if errp.Cause(err) != accountErrors.ErrInsufficientFunds {
			return errorResult(swapkit.ErrInvalidRequest, err.Error())
		}
		validationErrorCode = errp.ErrorCode(accountErrors.ErrInsufficientFunds)
	}
	sellAmount, err = swapkit.FormatAmount(sellCoin, sellAmount)
	if err != nil {
		return errorResult(swapkit.ErrInvalidRequest, err.Error())
	}
	quote, quoteError := swapkit.NewQuoteFromCoinCode(
		context.Background(), backend.httpClient, sellCoin, buyCoin, sellAmount,
	)
	result := SwapQuoteResult{ValidationErrorCode: validationErrorCode}
	if quoteError != nil {
		result.Quote = quote
		return result, quoteError
	}
	if err := backend.checkSwapQuoteGasFunds(sellAccountCode, quote); err != nil {
		return result, &swapkit.APIError{ErrorCode: errp.ErrorCode("unexpectedError"), Message: err.Error()}
	}
	result.Quote = quote
	return result, nil
}

// checkSwapQuoteGasFunds checks ERC20 quote fees against the token's parent ETH account.
func (backend *Backend) checkSwapQuoteGasFunds(sellAccountCode accountsTypes.Code, quote *swapkit.QuoteResponse) error {
	sellAccount := backend.Accounts().lookup(sellAccountCode)
	if sellAccount == nil {
		return errp.Newf("Unknown swap sell account %s", sellAccountCode)
	}
	if sellAccount.ParentCode == nil {
		return nil
	}
	parentAccount, err := backend.GetAccountFromCode(*sellAccount.ParentCode)
	if err != nil {
		return err
	}
	balance, err := parentAccount.Balance()
	if err != nil {
		return err
	}
	return quote.CheckGasBalance(balance.Available())
}

// SwapAccounts returns the accounts that can be selected in the swap screen.
func (backend *Backend) SwapAccounts() (SwapAccounts, error) {
	sellAccounts, buyAccounts, err := backend.swapAccounts()
	if err != nil {
		return SwapAccounts{}, err
	}
	defaultSellAccount, defaultSellAccountCode := backend.swapDefaultSellAccount(sellAccounts)
	defaultBuyAccountCode := swapDefaultBuyAccount(buyAccounts, defaultSellAccount)
	return SwapAccounts{
		SellAccounts:           sellAccounts,
		BuyAccounts:            buyAccounts,
		DefaultSellAccountCode: defaultSellAccountCode,
		DefaultBuyAccountCode:  defaultBuyAccountCode,
	}, nil
}

// swapAvailable reports whether swap can be shown. It is available when there is at least one
// non-Bitcoin account currently available, including watch-only and inactive accounts.
func (backend *Backend) swapAvailable() bool {
	accountViews := backend.Accounts()
	for index := range accountViews {
		accountView := &accountViews[index]
		if accountView.Record.HiddenBecauseUnused {
			continue
		}
		if _, isTestnet := coinpkg.TestnetCoins[accountView.Record.CoinCode]; isTestnet != backend.Testing() {
			continue
		}
		if accountView.Account.Coin().Code() == coinpkg.CodeBTC {
			continue
		}
		return true
	}
	return false
}

// swapConnectedKeystore reports whether the currently connected keystore is absent, multi, or btc-only.
func (backend *Backend) swapConnectedKeystore() SwapConnectedKeystore {
	connectedKeystore := backend.Keystore()
	if connectedKeystore == nil {
		return swapConnectedKeystoreNone
	}
	for _, coinCode := range []coinpkg.Code{coinpkg.CodeLTC, coinpkg.CodeETH} {
		coin, err := backend.Coin(coinCode)
		if err != nil {
			continue
		}
		if connectedKeystore.SupportsCoin(coin) {
			return swapConnectedKeystoreMulti
		}
	}
	return swapConnectedKeystoreBTCOnly
}

// SwapStatus combines the broad swap availability signal with the current connected keystore state.
// This lets callers distinguish between "swap exists", "a multi device is connected", and "only a btc-only device is connected".
func (backend *Backend) SwapStatus() SwapStatus {
	status := SwapStatus{
		Available:         backend.swapAvailable(),
		ConnectedKeystore: backend.swapConnectedKeystore(),
	}
	if connectedKeystore := backend.Keystore(); connectedKeystore != nil {
		status.FirmwareUpgradeRequired = errors.Is(
			connectedKeystore.SupportsFeature(keystore.FeatureSwapPaymentRequests),
			keystore.ErrFirmwareUpgradeRequired,
		)
	}
	return status
}

func (backend *Backend) connectedKeystoreConfig(
	persistedAccounts config.AccountsConfig,
) (*config.Keystore, error) {
	connectedKeystore := backend.Keystore()
	if connectedKeystore == nil {
		return nil, nil
	}
	connectedRootFingerprint, err := connectedKeystore.RootFingerprint()
	if err != nil {
		return nil, errp.Wrap(err, "could not retrieve rootFingerprint")
	}
	keystore, err := persistedAccounts.LookupKeystore(connectedRootFingerprint)
	if err != nil {
		return nil, errp.Wrap(err, "could not find connected keystore in config")
	}
	return keystore, nil
}

// swapAccounts collects swap sell and buy accounts in one pass over persisted accounts.
// The buy side includes inactive accounts/tokens so they can be activated on demand,
// while the sell side includes only currently active accounts/tokens.
func (backend *Backend) swapAccounts() ([]SwapAccount, []SwapAccount, error) {
	persistedAccounts, err := backend.accountsDB.Snapshot()
	if err != nil {
		return nil, nil, err
	}
	connectedKeystore, err := backend.connectedKeystoreConfig(persistedAccounts)
	if err != nil {
		return nil, nil, err
	}
	if connectedKeystore == nil {
		return []SwapAccount{}, []SwapAccount{}, nil
	}

	sellAccounts := []SwapAccount{}
	buyAccounts := []SwapAccount{}
	for _, persistedAccount := range persistedAccounts.Accounts {
		if persistedAccount.HiddenBecauseUnused {
			continue
		}
		if _, isTestnet := coinpkg.TestnetCoins[persistedAccount.CoinCode]; isTestnet != backend.Testing() {
			continue
		}

		rootFingerprint, err := persistedAccount.SigningConfigurations.RootFingerprint()
		if err != nil {
			backend.log.WithField("code", persistedAccount.Code).Error("could not identify root fingerprint")
			continue
		}
		if !slices.Equal(rootFingerprint, connectedKeystore.RootFingerprint) {
			continue
		}

		accountCoin, err := backend.Coin(persistedAccount.CoinCode)
		if err != nil {
			backend.log.WithField("code", persistedAccount.Code).WithError(err).Error("could not find coin")
			continue
		}

		swapAccount := SwapAccount{
			Keystore:          *connectedKeystore,
			KeystoreConnected: true,
			AccountConfig:     persistedAccount,
			AccountCoin:       accountCoin,
		}
		buyAccounts = append(buyAccounts, swapAccount)
		if !persistedAccount.Inactive {
			sellAccounts = append(sellAccounts, swapAccount)
		}

		if persistedAccount.CoinCode != coinpkg.CodeETH {
			continue
		}
		sellAccounts, buyAccounts = backend.appendERC20SwapAccounts(
			sellAccounts,
			buyAccounts,
			*connectedKeystore,
			persistedAccount,
		)
	}

	sortAccounts := func(accounts []SwapAccount) {
		sort.Slice(accounts, func(i, j int) bool {
			return lessAccountSortOrder(
				accounts[i].AccountCoin,
				accounts[i].AccountConfig,
				accounts[j].AccountCoin,
				accounts[j].AccountConfig,
			)
		})
	}
	sortAccounts(sellAccounts)
	sortAccounts(buyAccounts)

	return sellAccounts, buyAccounts, nil
}

// swapDefaultSellAccount prefers ETH with balance first, then any non-BTC account with balance,
// then BTC with balance, and finally falls back to the first available sell account.
func (backend *Backend) swapDefaultSellAccount(sellAccounts []SwapAccount) (*SwapAccount, *accountsTypes.Code) {
	if len(sellAccounts) == 0 {
		return nil, nil
	}
	accountViews := backend.Accounts()
	var firstBTCAccount *SwapAccount
	var firstNonBTCAccount *SwapAccount
	for _, account := range sellAccounts {
		// Skip accounts with no balance as they can't be used to sell.
		if !backend.accountHasNonZeroBalance(accountViews, account.AccountConfig.Code) {
			continue
		}
		switch account.AccountCoin.Code() {
		case coinpkg.CodeETH:
			// Prefer the first ETH account with balance immediately.
			return &account, &account.AccountConfig.Code
		case coinpkg.CodeBTC:
			if firstBTCAccount == nil {
				// Keep the first BTC candidate as a final fallback.
				firstBTCAccount = &account
			}
		default:
			if firstNonBTCAccount == nil {
				// Keep the first non-BTC candidate in case no ETH account is available.
				firstNonBTCAccount = &account
			}
		}
	}
	if firstNonBTCAccount != nil {
		return firstNonBTCAccount, &firstNonBTCAccount.AccountConfig.Code
	}
	if firstBTCAccount != nil {
		return firstBTCAccount, &firstBTCAccount.AccountConfig.Code
	}
	return &sellAccounts[0], &sellAccounts[0].AccountConfig.Code
}

// swapDefaultBuyAccount prefers BTC as the buy side, except when selling BTC, where it prefers
// ETH instead. If that preferred coin is unavailable, it falls back to the first account that is
// different from the default sell account.
func swapDefaultBuyAccount(
	buyAccounts []SwapAccount,
	defaultSellAccount *SwapAccount,
) *accountsTypes.Code {
	if defaultSellAccount == nil {
		return nil
	}
	preferredBuyCoinCode := coinpkg.CodeBTC
	if defaultSellAccount.AccountCoin.Code() == coinpkg.CodeBTC {
		preferredBuyCoinCode = coinpkg.CodeETH
	}
	for _, account := range buyAccounts {
		if account.AccountCoin.Code() == preferredBuyCoinCode {
			return &account.AccountConfig.Code
		}
	}
	for _, account := range buyAccounts {
		if account.AccountConfig.Code == defaultSellAccount.AccountConfig.Code {
			continue
		}
		return &account.AccountConfig.Code
	}
	return nil
}

func (backend *Backend) accountHasNonZeroBalance(
	accountViews AccountViews,
	accountCode accountsTypes.Code,
) bool {
	accountView := accountViews.lookup(accountCode)
	if accountView == nil {
		return false
	}
	balance, err := accountView.Account.Balance()
	if err != nil {
		backend.log.WithField("code", accountCode).WithError(err).Error("could not get account balance")
		return false
	}
	if balance == nil {
		return false
	}
	return balance.Available().BigInt().Sign() > 0
}

// PrepareSwap prepares a real SwapKit swap and returns a tx input that can be proposed and sent
// through the existing account tx flow.
func (backend *Backend) PrepareSwap(
	buyAccountCode, sellAccountCode accountsTypes.Code,
	routeID, sellAmount string,
) (*SwapPreparation, error) {
	if err := backend.activateSwapBuyAccount(buyAccountCode); err != nil {
		return nil, err
	}

	sellAccount, err := backend.GetAccountFromCode(sellAccountCode)
	if err != nil {
		return nil, err
	}
	buyAccount, err := backend.GetAccountFromCode(buyAccountCode)
	if err != nil {
		return nil, err
	}
	if err := validateSwapAccountSupported(sellAccount); err != nil {
		return nil, err
	}
	if err := validateSwapAccountSupported(buyAccount); err != nil {
		return nil, err
	}

	// The source address receives refunds; retain its derivation for device ownership verification.
	sourceAddress, refundDerivation, err := swapReceiveAddress(sellAccount)
	if err != nil {
		return nil, err
	}

	destinationAddress, destinationDerivation, err := swapReceiveAddress(buyAccount)
	if err != nil {
		return nil, err
	}

	swapSellAmount, err := swapkit.FormatAmount(sellAccount.Coin(), sellAmount)
	if err != nil {
		return nil, err
	}

	swapResponse, swapError := swapkit.NewSwap(
		context.Background(),
		backend.httpClient,
		string(sellAccount.Coin().Code()),
		string(buyAccount.Coin().Code()),
		swapSellAmount,
		routeID,
		sourceAddress,
		destinationAddress,
	)
	if swapError != nil {
		return nil, errp.New(swapError.Message)
	}
	if strings.TrimSpace(swapResponse.Memo) != "" {
		return nil, errp.New("Swap transaction memo is currently unsupported")
	}
	paymentRequest := swapResponse.PaymentRequest()
	if paymentRequest == nil {
		return nil, errp.New("Missing payment request")
	}
	if len(paymentRequest.Outputs) != 1 {
		return nil, errp.New("Missing or multiple payment request output unsupported")
	}
	expectedBuyAmount, err := swapReceiveAmount(paymentRequest, buyAccount.Coin())
	if err != nil {
		return nil, err
	}
	txInput, err := swapSignTxInput(
		paymentRequest, sellAccount.Coin(), destinationDerivation, sourceAddress, refundDerivation,
	)
	if err != nil {
		return nil, err
	}
	return &SwapPreparation{
		ExpectedOutput: expectedBuyAmount.FormatWithConversions(buyAccount.Coin(), false, backend.ratesUpdater),
		SwapID:         swapResponse.SwapID,
		TxInput:        txInput,
	}, nil
}

func validateSwapAccountSupported(account accounts.Interface) error {
	coinCode := account.Coin().Code()
	switch coinCode {
	case coinpkg.CodeBTC, coinpkg.CodeLTC, coinpkg.CodeETH:
		return nil
	}
	for _, token := range ERC20Tokens() {
		if coinCode == token.Code {
			return nil
		}
	}
	return errp.New("Only supported mainnet BTC/LTC/ETH/ERC20 accounts are currently supported")
}

func (backend *Backend) activateSwapBuyAccount(buyAccountCode accountsTypes.Code) error {
	_, buyAccounts, err := backend.swapAccounts()
	if err != nil {
		return err
	}
	for _, account := range buyAccounts {
		if account.AccountConfig.Code != buyAccountCode {
			continue
		}
		if account.ParentAccountCode != nil {
			accountsConfig, err := backend.accountsDB.Snapshot()
			if err != nil {
				return err
			}
			if parentAccount := accountsConfig.Lookup(*account.ParentAccountCode); parentAccount != nil && parentAccount.Inactive {
				if err := backend.SetAccountActive(*account.ParentAccountCode, true); err != nil {
					return err
				}
			}
			if account.AccountConfig.Inactive {
				if err := backend.SetTokenActive(*account.ParentAccountCode, string(account.AccountCoin.Code()), true); err != nil {
					return err
				}
			}
			return nil
		}
		if account.AccountConfig.Inactive {
			return backend.SetAccountActive(account.AccountConfig.Code, true)
		}
		return nil
	}
	return errp.Newf("Could not find swap buy account %s", buyAccountCode)
}

func (backend *Backend) appendERC20SwapAccounts(
	sellAccounts, buyAccounts []SwapAccount,
	keystore config.Keystore,
	persistedAccount *config.Account,
) ([]SwapAccount, []SwapAccount) {
	for _, token := range ERC20Tokens() {
		tokenCoin, err := backend.Coin(token.Code)
		if err != nil {
			backend.log.WithField("tokenCode", token.Code).WithError(err).Error("could not find ERC20 coin")
			continue
		}

		tokenAccountCode := Erc20AccountCode(persistedAccount.Code, string(token.Code))
		tokenName, err := configuredAccountName(tokenCoin, persistedAccount)
		if err != nil {
			backend.log.WithField("code", persistedAccount.Code).WithError(err).Error("could not get account number")
		}

		tokenConfig := &config.Account{
			Inactive:              !slices.Contains(persistedAccount.ActiveTokens, string(token.Code)),
			HiddenBecauseUnused:   persistedAccount.HiddenBecauseUnused,
			CoinCode:              token.Code,
			Name:                  tokenName,
			Code:                  tokenAccountCode,
			SigningConfigurations: persistedAccount.SigningConfigurations,
		}
		parentCode := persistedAccount.Code
		swapAccount := SwapAccount{
			Keystore:          keystore,
			KeystoreConnected: true,
			AccountConfig:     tokenConfig,
			AccountCoin:       tokenCoin,
			ParentAccountCode: &parentCode,
		}
		buyAccounts = append(buyAccounts, swapAccount)
		if !persistedAccount.Inactive && !tokenConfig.Inactive {
			sellAccounts = append(sellAccounts, swapAccount)
		}
	}
	return sellAccounts, buyAccounts
}

// swapReceiveAmount parses the signed purchase amount into the buy asset's smallest unit.
func swapReceiveAmount(paymentRequest *paymentrequest.Slip24, buyCoin coinpkg.Coin) (coinpkg.Amount, error) {
	var purchase *paymentrequest.Slip24CoinPurchase
	for _, memo := range paymentRequest.Memos {
		if memo.Type != "coinPurchase" {
			continue
		}
		if memo.CoinPurchase == nil || purchase != nil {
			return coinpkg.Amount{}, errp.New("Missing or multiple coinPurchase payment request memos")
		}
		purchase = memo.CoinPurchase
	}
	if purchase == nil {
		return coinpkg.Amount{}, errp.New("Missing coinPurchase payment request memo")
	}
	parts := strings.Fields(purchase.Amount)
	if len(parts) != 2 || parts[1] != buyCoin.Unit(false) {
		return coinpkg.Amount{}, errp.New("Invalid coinPurchase amount or unit")
	}
	amount, err := coinpkg.NewSendAmount(parts[0]).Amount(coinpkg.DecimalsExp(buyCoin, false), false)
	if err != nil {
		return coinpkg.Amount{}, errp.New("Invalid coinPurchase amount")
	}
	return amount, nil
}

func frontendPaymentRequest(
	paymentRequest *paymentrequest.Slip24,
	destinationDerivation *paymentrequest.Slip24AddressDerivation,
	sellCoin coinpkg.Coin,
	refundAddress string,
	refundDerivation *paymentrequest.Slip24AddressDerivation,
) (*paymentrequest.Slip24, error) {
	purchaseCount, refundCount := 0, 0
	memos := make([]paymentrequest.Slip24Memo, 0, len(paymentRequest.Memos))
	for _, memo := range paymentRequest.Memos {
		switch memo.Type {
		case "text":
			memos = append(memos, paymentrequest.Slip24Memo{
				Type: "text",
				Text: memo.Text,
			})
		case "coinPurchase":
			if memo.CoinPurchase == nil {
				return nil, errp.New("Payment request coinPurchase memo missing payload")
			}
			purchaseCount++
			mappedMemo := paymentrequest.Slip24Memo{
				Type: "coinPurchase",
				CoinPurchase: &paymentrequest.Slip24CoinPurchase{
					CoinType: memo.CoinPurchase.CoinType,
					Amount:   memo.CoinPurchase.Amount,
					Address:  memo.CoinPurchase.Address,
				},
			}
			if destinationDerivation != nil {
				mappedMemo.CoinPurchase.AddressDerivation = destinationDerivation
			}
			memos = append(memos, mappedMemo)
		case "refund":
			if memo.Refund == nil {
				return nil, errp.New("Payment request refund memo missing payload")
			}
			if refundDerivation == nil || (refundDerivation.Eth == nil) == (refundDerivation.Btc == nil) {
				return nil, errp.New("Missing or ambiguous swap refund derivation")
			}
			refundCount++
			if !swapRefundAddressMatches(sellCoin, refundAddress, memo.Refund.Address) {
				return nil, errp.New("Swap refund address does not match sell account")
			}
			memos = append(memos, paymentrequest.Slip24Memo{
				Type: "refund",
				Refund: &paymentrequest.Slip24Refund{
					Address:           memo.Refund.Address,
					AddressDerivation: refundDerivation,
				},
			})
		default:
			return nil, errp.New("Payment request memo unsupported")
		}
	}
	if purchaseCount != 1 || refundCount != 1 {
		return nil, errp.New("Swap requires exactly one coinPurchase and one refund memo")
	}
	return &paymentrequest.Slip24{
		RecipientName: paymentRequest.RecipientName,
		Nonce:         paymentRequest.Nonce,
		Memos:         memos,
		Outputs:       paymentRequest.Outputs,
		Signature:     paymentRequest.Signature,
	}, nil
}

func swapSignTxInput(
	paymentRequest *paymentrequest.Slip24,
	sellCoin coinpkg.Coin,
	destinationDerivation *paymentrequest.Slip24AddressDerivation,
	refundAddress string,
	refundDerivation *paymentrequest.Slip24AddressDerivation,
) (SwapSignTxInput, error) {
	if paymentRequest == nil {
		return SwapSignTxInput{}, errp.New("Missing payment request")
	}
	if len(paymentRequest.Outputs) != 1 {
		return SwapSignTxInput{}, errp.New("Missing or multiple payment request output unsupported")
	}
	output := paymentRequest.Outputs[0]
	if strings.TrimSpace(output.Address) == "" {
		return SwapSignTxInput{}, errp.New("Missing target address")
	}
	outputAmount, err := output.AmountBigInt()
	if err != nil {
		return SwapSignTxInput{}, err
	}
	amount := sellCoin.FormatAmount(coinpkg.NewAmount(outputAmount), false)
	frontendRequest, err := frontendPaymentRequest(
		paymentRequest, destinationDerivation, sellCoin, refundAddress, refundDerivation,
	)
	if err != nil {
		return SwapSignTxInput{}, err
	}
	return SwapSignTxInput{
		Address:        output.Address,
		Amount:         amount,
		UseHighestFee:  true,
		SendAll:        "no",
		SelectedUTXOS:  []string{},
		PaymentRequest: frontendRequest,
	}, nil
}

func firstUnusedAddress(account accounts.Interface) (accounts.Address, error) {
	addressLists, err := account.GetUnusedReceiveAddresses()
	if err != nil {
		return nil, err
	}
	for _, addressList := range addressLists {
		if len(addressList.Addresses) == 0 {
			continue
		}
		return addressList.Addresses[0], nil
	}
	return nil, errp.New("Could not find an unused receive address")
}

func swapReceiveAddress(account accounts.Interface) (string, *paymentrequest.Slip24AddressDerivation, error) {
	address, err := firstUnusedAddress(account)
	if err != nil {
		return "", nil, err
	}
	switch typedAddress := address.(type) {
	case eth.Address:
		return typedAddress.EncodeForHumans(), &paymentrequest.Slip24AddressDerivation{
			Eth: &paymentrequest.Slip24EthAddressDerivation{
				Keypath: typedAddress.AbsoluteKeypath().ToUInt32(),
			},
		}, nil
	case *btcaddresses.AccountAddress:
		return typedAddress.EncodeForHumans(), &paymentrequest.Slip24AddressDerivation{
			Btc: &paymentrequest.Slip24BtcAddressDerivation{
				Keypath:    typedAddress.AbsoluteKeypath().ToUInt32(),
				ScriptType: string(typedAddress.AccountConfiguration.ScriptType()),
			},
		}, nil
	default:
		return "", nil, errp.New("Unsupported swap receive address type")
	}
}

// Compare decoded addresses without changing the provider's signed address representation.
func swapRefundAddressMatches(sellCoin coinpkg.Coin, expected, actual string) bool {
	switch coin := sellCoin.(type) {
	case *eth.Coin:
		return common.IsHexAddress(expected) && common.IsHexAddress(actual) &&
			common.HexToAddress(expected) == common.HexToAddress(actual)
	case *btc.Coin:
		expectedAddress, err := addresspkg.DecodeAddress(expected, coin.Net())
		if err != nil || !expectedAddress.IsForNet(coin.Net()) {
			return false
		}
		actualAddress, err := addresspkg.DecodeAddress(actual, coin.Net())
		return err == nil && actualAddress.IsForNet(coin.Net()) &&
			expectedAddress.EncodeAddress() == actualAddress.EncodeAddress()
	default:
		return false
	}
}
