// SPDX-License-Identifier: Apache-2.0

package btc

import (
	"fmt"
	"math/big"
	"net/url"
	"os"
	"path"
	"regexp"
	"strings"
	"sync"

	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/accounts/errors"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/blockchain"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/db/headersdb"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/electrum"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/headers"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/util"
	coinpkg "github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/coin"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/config"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/errp"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/logging"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/observable"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/observable/action"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/socksproxy"
	"github.com/BitBoxSwiss/bitbox02-api-go/api/firmware"
	addresspkg "github.com/btcsuite/btcd/address/v2"
	"github.com/btcsuite/btcd/chaincfg/v2"
	"github.com/sirupsen/logrus"
)

// Coin models a Bitcoin-related coin.
type Coin struct {
	initLock    sync.Mutex
	initialized bool
	code        coinpkg.Code
	name        string
	// unit is the main unit of the coin, e.g. 'BTC'
	unit string
	// formatUnit keeps track of the unit used, e.g. 'BTC' or 'sat' depening on if sat mode is enabled
	formatUnit                 coinpkg.BtcUnit
	net                        *chaincfg.Params
	dbFolder                   string
	makeBlockchain             func() blockchain.Interface
	blockExplorerTxPrefix      string
	blockExplorerAddressPrefix string

	observable.Implementation

	blockchain blockchain.Interface
	headers    headers.Interface

	log *logrus.Entry
}

// NewCoin creates a new coin with the given parameters.
func NewCoin(
	code coinpkg.Code,
	name string,
	unit string,
	formatUnit coinpkg.BtcUnit,
	net *chaincfg.Params,
	dbFolder string,
	servers []*config.ServerInfo,
	blockExplorerTxPrefix string,
	blockExplorerAddressPrefix string,
	socksProxy socksproxy.SocksProxy,
) *Coin {
	log := logging.Get().WithGroup("coin").WithField("code", code)
	coin := &Coin{
		code:                       code,
		name:                       name,
		unit:                       unit,
		formatUnit:                 formatUnit,
		net:                        net,
		dbFolder:                   dbFolder,
		blockExplorerTxPrefix:      blockExplorerTxPrefix,
		blockExplorerAddressPrefix: blockExplorerAddressPrefix,
		makeBlockchain: func() blockchain.Interface {
			return electrum.NewElectrumConnection(
				servers,
				log,
				socksProxy.GetTCPProxyDialer(),
			)
		},
		log: log,
	}
	return coin
}

// TstSetMakeBlockchain must only be used in unit tests to provide a mock instance for the
// blockchain interface.
func (coin *Coin) TstSetMakeBlockchain(f func() blockchain.Interface) {
	coin.makeBlockchain = f
}

// migrateHeaders reuses existing header files after validating their unanchored suffix.
func (coin *Coin) migrateHeaders(filename string, chain blockchain.Interface) error {
	if _, err := os.Stat(filename); !os.IsNotExist(err) {
		return err
	}
	old := path.Join(coin.dbFolder, fmt.Sprintf("headers-%s.bin", coin.code))
	if _, err := os.Stat(old); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	db, err := headersdb.NewDB(old, coin.log)
	if err != nil {
		return err
	}
	verifyErr := headers.NewHeaders(coin.net, db, chain, coin.log).ValidateCache()
	closeErr := db.Close()
	if verifyErr != nil {
		return verifyErr
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(old, filename)
}

// Initialize implements coinpkg.Coin.
func (coin *Coin) Initialize() error {
	coin.initLock.Lock()
	defer coin.initLock.Unlock()
	if coin.initialized {
		return nil
	}

	// Init blockchain
	blockchain := coin.makeBlockchain()

	// Init Headers

	// delete old db version (up to v4.10.0, bbolt was used):
	oldDBFilename := path.Join(coin.dbFolder, fmt.Sprintf("headers-%s.db", coin.code))
	if _, err := os.Stat(oldDBFilename); err == nil {
		_ = os.Remove(oldDBFilename)
	}

	filename := path.Join(coin.dbFolder, fmt.Sprintf("headers-%s.bin", coin.code))
	if coin.net.Net != chaincfg.RegressionNetParams.Net {
		filename = path.Join(coin.dbFolder, fmt.Sprintf("headers-%s-v2.bin", coin.code))
		if err := coin.migrateHeaders(filename, blockchain); err != nil {
			blockchain.Close()
			return err
		}
	}
	db, err := headersdb.NewDB(filename, coin.log)
	if err != nil {
		blockchain.Close()
		return errp.WithMessage(err, "could not open headers DB")
	}
	theHeaders := headers.NewHeaders(
		coin.net,
		db,
		blockchain,
		coin.log)
	if coin.net.Net == chaincfg.RegressionNetParams.Net {
		err = theHeaders.ValidateCache()
	}
	if err == nil {
		err = theHeaders.Initialize()
	}
	if err != nil {
		if closeErr := db.Close(); closeErr != nil {
			coin.log.WithError(closeErr).Error("could not close headers DB")
		}
		blockchain.Close()
		return errp.WithMessage(err, "could not initialize headers")
	}
	coin.blockchain = blockchain
	coin.headers = theHeaders
	theHeaders.SubscribeEvent(func(event headers.Event) {
		if event == headers.EventSyncing || event == headers.EventSynced || event == headers.EventReorg {
			status, err := theHeaders.Status()
			if err != nil {
				coin.log.WithError(err).Error("Could not get headers status")
				coin.Notify(observable.Event{
					Subject: fmt.Sprintf("coins/%s/headers/status", coin.code),
					Action:  action.Replace,
					Object: struct {
						Success      bool   `json:"success"`
						ErrorMessage string `json:"errorMessage,omitempty"`
					}{
						Success:      false,
						ErrorMessage: err.Error(),
					},
				})
				return
			}
			coin.Notify(observable.Event{
				Subject: fmt.Sprintf("coins/%s/headers/status", coin.code),
				Action:  action.Replace,
				Object: struct {
					Success bool            `json:"success"`
					Status  *headers.Status `json:"status"`
				}{
					Success: true,
					Status:  status,
				},
			})
		}
	})
	coin.initialized = true
	return nil
}

// Name implements coinpkg.Coin.
func (coin *Coin) Name() string {
	return coin.name
}

// Code implements coinpkg.Coin.
func (coin *Coin) Code() coinpkg.Code {
	return coin.code
}

// Net returns the coin's network params.
func (coin *Coin) Net() *chaincfg.Params {
	return coin.net
}

// Unit implements coinpkg.Coin.
func (coin *Coin) Unit(bool) string {
	return coin.unit
}

// SetFormatUnit implements coin.Coin.
func (coin *Coin) SetFormatUnit(unit coinpkg.BtcUnit) {
	coin.formatUnit = unit
}

// GetFormatUnit implements coin.Coin.
func (coin *Coin) GetFormatUnit(bool) string {
	if coin.formatUnit == coinpkg.BtcUnitSats {
		switch coin.code {
		case coinpkg.CodeBTC:
			return "sat"
		case coinpkg.CodeTBTC:
			return "tsat"
		}
	}

	return coin.unit
}

// Decimals implements coinpkg.Coin.
func (coin *Coin) Decimals(isFee bool) uint {
	return 8
}

// FormatAmount implements coinpkg.Coin.
func (coin *Coin) FormatAmount(amount coinpkg.Amount, isFee bool) string {
	if coin.formatUnit == coinpkg.BtcUnitSats {
		return amount.BigInt().String()
	}
	return new(big.Rat).SetFrac(amount.BigInt(), big.NewInt(unitSatoshi)).FloatString(8)
}

// ToUnit implements coinpkg.Coin.
func (coin *Coin) ToUnit(amount coinpkg.Amount, isFee bool) float64 {
	result, _ := coinpkg.ToUnitRat(amount, coin, isFee).Float64()
	return result
}

// SetAmount implements coinpkg.Coin.
func (coin *Coin) SetAmount(amount *big.Rat, isFee bool) coinpkg.Amount {
	satsAmount := coinpkg.Btc2Sat(amount)
	intSatsAmount, _ := new(big.Int).SetString(satsAmount.FloatString(0), 0)
	return coinpkg.NewAmount(intSatsAmount)
}

// ParseAmount implements coinpkg.Coin.
func (coin *Coin) ParseAmount(amount string) (coinpkg.Amount, error) {
	amountRat, valid := new(big.Rat).SetString(amount)
	if !valid {
		return coinpkg.Amount{}, errp.New("Invalid amount")
	}

	if coin.formatUnit == coinpkg.BtcUnitSats {
		amountRat = coinpkg.Sat2Btc(amountRat)
	}
	return coin.SetAmount(amountRat, false), nil
}

// ParsePaymentInput implements coin.Coin.
func (coin *Coin) ParsePaymentInput(input string) (*coinpkg.ParsedPaymentInput, error) {
	input = strings.TrimSpace(input)
	parsed, err := url.Parse(input)
	if err != nil {
		return nil, coinpkg.ErrInvalidPaymentInput
	}
	// Without a scheme, the entire input must pass address validation as a bare address.
	parsedInput := &coinpkg.ParsedPaymentInput{Recipient: input}
	if parsed.Scheme != "" {
		scheme := strings.ToLower(parsed.Scheme)
		if scheme != "bitcoin" && scheme != "litecoin" {
			return nil, coinpkg.ErrInvalidPaymentInput
		}
		isLitecoin := coin.code == coinpkg.CodeLTC || coin.code == coinpkg.CodeTLTC
		if (scheme == "litecoin") != isLitecoin {
			return nil, coinpkg.ErrPaymentInputAccountMismatch
		}
		if parsed.Opaque == "" || parsed.Fragment != "" {
			return nil, coinpkg.ErrInvalidPaymentInput
		}
		parsedInput.Recipient = parsed.Opaque
		parameters, err := url.ParseQuery(parsed.RawQuery)
		if err != nil {
			return nil, coinpkg.ErrInvalidPaymentInput
		}
		// Unknown optional parameters can be ignored, but req- extensions must be understood.
		for key := range parameters {
			if strings.HasPrefix(key, "req-") {
				return nil, coinpkg.ErrInvalidPaymentInput
			}
		}
		values := parameters["amount"]
		if len(values) > 0 {
			// A supplied but invalid amount clears an earlier form entry instead of reusing it.
			parsedInput.Amount = new(string)
			// URI amounts use plain decimal notation; SendAmount checks their precision below.
			amountRE := regexp.MustCompile(`^(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)$`)
			if len(values) != 1 || !amountRE.MatchString(values[0]) {
				parsedInput.ValidationError = errors.ErrInvalidAmount
				return parsedInput, nil
			}
			// URI amounts are always in BTC/LTC, independently of the display unit.
			// Preserve an explicit zero for the form; transaction creation checks spendability.
			parsedAmount, err := coinpkg.NewSendAmount(values[0]).Amount(big.NewInt(unitSatoshi), true)
			if err != nil {
				parsedInput.ValidationError = errors.ErrInvalidAmount
				return parsedInput, nil
			}
			if _, err := parsedAmount.Int64(); err != nil {
				parsedInput.ValidationError = errors.ErrInvalidAmount
				return parsedInput, nil
			}
			*parsedInput.Amount = coin.FormatAmount(parsedAmount, false)
		}
	}
	// Reuse the address checks from Account.newTx. Silent payments need a separate validator
	// because their output script depends on the transaction's inputs.
	if err := coin.ValidateSilentPaymentAddress(parsedInput.Recipient); err != nil {
		if _, err := coin.decodeAddress(parsedInput.Recipient); err != nil {
			parsedInput.ValidationError = errors.ErrInvalidAddress
		}
	}
	return parsedInput, nil
}

// Blockchain connects to a blockchain backend.
func (coin *Coin) Blockchain() blockchain.Interface {
	return coin.blockchain
}

// Headers returns the coin headers.
func (coin *Coin) Headers() headers.Interface {
	return coin.headers
}

func (coin *Coin) String() string {
	return string(coin.code)
}

// BlockExplorerTransactionURLPrefix implements coinpkg.Coin.
func (coin *Coin) BlockExplorerTransactionURLPrefix() string {
	return coin.blockExplorerTxPrefix
}

// BlockExplorerAddressURLPrefix returns the URL prefix of the block explorer for addresses.
func (coin *Coin) BlockExplorerAddressURLPrefix() string {
	return coin.blockExplorerAddressPrefix
}

// SmallestUnit implements coinpkg.Coin.
func (coin *Coin) SmallestUnit() string {
	switch coin.code {
	case "ltc", "tltc":
		return "litoshi"
	default:
		return "satoshi"
	}
}

// decodeAddress decodes a btc/ltc address, checking that the format matches the account coin
// type.
func (coin *Coin) decodeAddress(address string) (addresspkg.Address, error) {
	btcAddress, err := addresspkg.DecodeAddress(address, coin.Net())
	if err != nil {
		return nil, errp.WithStack(errors.ErrInvalidAddress)
	}
	if !btcAddress.IsForNet(coin.Net()) {
		return nil, errp.WithStack(errors.ErrInvalidAddress)
	}

	switch btcAddress.(type) {
	// All default address types that are commonly in use.
	case *addresspkg.AddressPubKeyHash,
		*addresspkg.AddressScriptHash,
		*addresspkg.AddressWitnessPubKeyHash,
		*addresspkg.AddressWitnessScriptHash:

		// Let through common types that are supported.

	// Taproot addresses are not activated on other coins.
	case *addresspkg.AddressTaproot:
		switch coin.code {
		case coinpkg.CodeBTC, coinpkg.CodeTBTC, coinpkg.CodeRBTC:
			// Taproot activated on Bitcoin.
		default:
			// Taproot not activated on other coins.
			return nil, errp.WithStack(errors.ErrInvalidAddress)
		}

	// A catch-all for any address type (including potential future ones)
	// that isn't supported. Currently, these are pay to bare public key and
	// pay to anchor addresses (P2PK, P2A).
	default:
		return nil, errp.WithStack(errors.ErrInvalidAddress)
	}

	return btcAddress, nil
}

// AddressToPkScript decodes a btc/ltc address, checking that the format matches the account coin
// type, returning the pubKeyScript the address represents.
//
// For silent payment (BIP-352) addresses, `nil` is returned, as it does not encode a pubKeyScript -
// the pubKeyScript is derived from it later.
func (coin *Coin) AddressToPkScript(address string) ([]byte, error) {
	addr, err := coin.decodeAddress(address)
	if err != nil {
		return nil, err
	}
	return util.PkScriptFromAddress(addr)
}

// ValidateSilentPaymentAddress checks if the address is a valid silent payment (BIP-352) address
// matching the account coin type.
func (coin *Coin) ValidateSilentPaymentAddress(address string) error {
	hrp, _, _, err := firmware.DecodeSilentPaymentAddress(address)
	if err != nil {
		return err
	}
	var expectedHrp string
	switch coin.Net().Net {
	case chaincfg.MainNetParams.Net:
		expectedHrp = "sp"
	case chaincfg.TestNet3Params.Net:
		expectedHrp = "tsp"
	default:
		return errp.WithStack(errors.ErrInvalidAddress)
	}

	if hrp != expectedHrp {
		return errp.WithStack(errors.ErrInvalidAddress)
	}
	return nil
}

// Close implements coinpkg.Coin.
func (coin *Coin) Close() error {
	coin.log.Info("closing coin")
	if coin.blockchain != nil {
		coin.blockchain.Close()
	}
	if coin.headers != nil {
		coin.log.Info("closing headers")
		if err := coin.headers.Close(); err != nil {
			return err
		}
	}
	return nil
}
