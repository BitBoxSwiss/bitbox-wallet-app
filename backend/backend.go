// SPDX-License-Identifier: Apache-2.0

package backend

import (
	"encoding/hex"
	"fmt"
	"maps"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/accountbuilder"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/accountmanager"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/accounts"
	accountsTypes "github.com/BitBoxSwiss/bitbox-wallet-app/backend/accounts/types"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/arguments"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/banners"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/addresses"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/blockchain"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/electrum"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/types"
	coinpkg "github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/coin"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/eth"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/eth/etherscan"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/ltc"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/config"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/devices/bitbox"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/devices/bitbox02"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/devices/bluetooth"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/devices/device"
	deviceevent "github.com/BitBoxSwiss/bitbox-wallet-app/backend/devices/device/event"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/devices/usb"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/keystore"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/keystore/software"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/lightning"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/rates"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/signing"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/versioninfo"
	utilConfig "github.com/BitBoxSwiss/bitbox-wallet-app/util/config"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/errp"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/locker"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/logging"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/observable"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/observable/action"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/socksproxy"
	"github.com/btcsuite/btcd/chaincfg/v2"
	"github.com/ethereum/go-ethereum/params"
	"github.com/sirupsen/logrus"
	"golang.org/x/time/rate"
)

func init() {
	electrum.SetClientSoftwareVersion(versioninfo.Version)
}

// fixedURLWhitelist is always allowed by SystemOpen, in addition to some
// adhoc URLs. See SystemOpen for details.
var fixedURLWhitelist = []string{
	// Shift Crypto owned domains.
	"https://bitbox.swiss/",
	"https://shop.bitbox.swiss/",
	"https://shiftcrypto.support/",
	"https://support.bitbox.swiss",
	// Exchange rates.
	"https://www.coingecko.com/",
	// Block explorers.
	"https://mempool.space/tx/",
	"https://mempool.space/address/",
	"https://mempool.space/testnet/tx/",
	"https://mempool.space/testnet/address/",
	"https://sochain.com/tx/LTCTEST/",
	"https://sochain.com/address/LTCTEST/",
	"https://blockchair.com/litecoin/transaction/",
	"https://blockchair.com/litecoin/address/",
	"https://etherscan.io/tx/",
	"https://etherscan.io/address/",
	"https://sepolia.etherscan.io/tx/",
	"https://sepolia.etherscan.io/address/",
	// Moonpay onramp
	"https://www.moonpay.com/",
	"https://support.moonpay.com/",
	"https://support.moonpay.io/",
	"https://help.moonpay.io/",
	"https://help.moonpay.com/",
	// PocketBitcoin
	"https://pocketbitcoin.com/",
	// BTCDirect
	"https://btcdirect.eu/",
	"https://start.btcdirect.eu/",
	// Bitrefill
	"https://www.bitrefill.com/",
	"https://embed.bitrefill.com/",
	"https://help.bitrefill.com/",
	// Bitsurance
	"https://www.bitsurance.eu/",
	"https://get.bitsurance.eu/",
	"https://bitsurance.ihr-versicherungsschutz.de/",
	"https://bitsurance.eu/support",
	"https://support.bitsurance.eu",
	// Documentation and other articles.
	"https://bitcoincore.org/en/2016/01/26/segwit-benefits/",
	"https://en.bitcoin.it/wiki/Bech32_adoption",
	"https://github.com/bitcoin/bips/",
	// Lightning
	"https://www.spark.money/",
	"https://breez.technology/sdk/",
	// iOS app settings
	"app-settings:",
	// Swapkit
	"https://swapkit.dev/",
	"https://docs.swapkit.dev/",
	// Others
	"https://cointracking.info/import/bitbox/",
	// Licenses
	"https://github.com/",
	"https://gitlab.com/",
	"https://bitbucket.org/",
}

// event are events emitted by the backend.
type event string

const (
	// eventNewTxs is emitted when the user should be notified of new transactions.
	eventNewTxs event = "new-txs"
)

type deviceEvent struct {
	DeviceID string `json:"deviceID"`
	Type     string `json:"type"`
	Data     string `json:"data"`
	// TODO: rename Data to Event, Meta to Data.
	Meta interface{} `json:"meta"`
}

type authEventType string

// AuthResultType represents the possible results of the authentication flow.
type AuthResultType string

const (
	// authRequired is fired when we need the user to authenticate.
	authRequired authEventType = "auth-required"
	// authForced is fired when we need the user to authenticate even if
	// the authentication flag is not set in the settings. This allows to check
	// that the user is able to authenticate before enabling the screen lock.
	authForced authEventType = "auth-forced"
	// authResult is fired when the authentication flow produced a result.
	authResult authEventType = "auth-result"

	// AuthResultOk means that the authentication succeeded.
	AuthResultOk AuthResultType = "authres-ok"
	// AuthResultErr means that there is an authentication error.
	// E.g. on Android when a biometric is valid, but not recognized.
	AuthResultErr AuthResultType = "authres-err"
	// AuthResultCancel means that the authentication has been aborted
	// by the user.
	AuthResultCancel AuthResultType = "authres-cancel"
	// AuthResultMissing means that there is no authentication method configured
	// on the device.
	AuthResultMissing AuthResultType = "authres-missing"
)

type authEventObject struct {
	Typ    authEventType   `json:"typ"`
	Result *AuthResultType `json:"result,omitempty"`
}

// NumberFormat can contain different decimal and group separators specified by the user to format numbers can be empty in case the user did not overwrite.
type NumberFormat struct {
	DecimalSeparator string `json:"decimal"`
	GroupSeparator   string `json:"group"`
}

// Environment represents functionality where the implementation depends on the environment the app
// runs in, e.g. Qt5/Mobile/webdev.
type Environment interface {
	// NotifyUser notifies the user, via desktop notifcation, mobile notification area, ...
	NotifyUser(string)
	// DeviceInfos returns a list of available recognized devices (BitBox01, BitBox02, ...).
	DeviceInfos() []usb.DeviceInfo
	// SystemOpen opens a web url in the default browser, or a file url in the default application.
	SystemOpen(string) error
	// UsingMobileData returns true if the user is connected to the internet over a mobile data
	// connection, which might be subject to data limits. Returns false if we are on WiFi/LAN.
	// Special case: if there is no internet connection at all, this should also return false. This
	// function can be extended to return an enum if we ever want to deal with lost internet
	// connections at this level (currently handled at the account-level (see `Offline()` in the
	// `Account` interface).
	UsingMobileData() bool
	// NativeLocale reports user preferred UI language from the top native app
	// layer like Android. The returned value can be any BCP 47 tag.
	// It is always validated by the backend and it's ok for the native implementation
	// to return empty string or unsupported value, in which case the app will use
	// English by default.
	NativeLocale() string
	NumberFormat() *NumberFormat
	// Invoke a file picker dialog for the user to select a destination to store a file.
	// `suggestedFilename` is the proposed/default destination.
	// The function should return the empty string if the user aborted the process.
	GetSaveFilename(suggestedFilename string) string
	// SetDarkTheme allows to handle theme setting change at environment level. Can be used e.g. to
	// update status bar color on Mobile.
	SetDarkTheme(bool)
	// DetectDarkTheme returns true if the dark theme is enabled at OS level.
	DetectDarkTheme() bool
	// Auth requests the native environment to trigger authentication.
	Auth()
	// OnAuthSettingChanged is called when the authentication (screen lock) setting is changed.
	// This is also called when the app launches with the current setting.
	OnAuthSettingChanged(enabled bool)
	// CanEncryptLightningMnemonic reports whether Lightning mnemonics should be stored encrypted on
	// this platform.
	CanEncryptLightningMnemonic() bool
	// StoreLightningEncryptionKey persists a backend-generated Lightning seed encryption key.
	StoreLightningEncryptionKey(accountCode string, encryptionKey string) error
	// LoadLightningEncryptionKey retrieves the stored Lightning seed encryption key.
	LoadLightningEncryptionKey(accountCode string) (string, error)
	// DeleteLightningEncryptionKey removes the persisted Lightning seed encryption key.
	DeleteLightningEncryptionKey(accountCode string) error
	// BluetoothConnect tries to connect to the peripheral by the given identifier.
	// Use `backend.bluetooth.State()` to track failure.
	BluetoothConnect(identifier string)
	// UserAgentPlatform returns the platform/device token used in the app's outbound user agent.
	UserAgentPlatform() string
}

// Backend ties everything together and is the main starting point to use the BitBox wallet library.
type Backend struct {
	observable.Implementation

	arguments   *arguments.Arguments
	environment Environment

	config     *config.Config
	accountsDB accountsDB

	events chan interface{}

	notifier *Notifier

	devices     map[string]device.Interface
	devicesLock locker.Locker

	usbManager *usb.Manager
	bluetooth  *bluetooth.Bluetooth

	// accountsAndKeystoreLock protects the connected keystore and live account lifecycle. The
	// accounts database synchronizes storage itself; hold this lock across a database write only
	// when the write must be reconciled with runtime membership.
	accountsAndKeystoreLock locker.Locker
	accounts                *accountmanager.Manager
	accountBuilder          *accountbuilder.Builder
	// Discovery workers are keyed by hex-encoded root fingerprint. Their routing lock is
	// separate so account callbacks can wake workers while the lifecycle lock is held.
	accountDiscovery     map[string]*accountDiscovery
	accountDiscoveryLock locker.Locker
	discoveryWorkers     sync.WaitGroup
	closed               bool
	// keystore is nil if no keystore is connected.
	keystore keystore.Keystore
	// Captured at registration so disconnect can stop discovery without querying the device.
	keystoreRootFingerprint []byte
	// Called to remove the current keystore observer, if any.
	unobserveKeystore func()

	connectKeystore connectKeystore

	aopp AOPP

	// makeBtcAccount creates a BTC account. In production this is `btc.NewAccount`, but can be
	// overridden in unit tests for mocking.
	makeBtcAccount func(*accounts.AccountConfig, *btc.Coin, *types.GapLimits, func(coinpkg.Code, blockchain.ScriptHashHex) (*addresses.AccountAddress, error), *logrus.Entry) accounts.Interface
	// makeEthAccount creates an ETH account. In production this is `eth.NewAccount`, but can be
	// overridden in unit tests for mocking.
	makeEthAccount         func(*accounts.AccountConfig, *eth.Coin, *logrus.Entry) accounts.Interface
	ethChainClientProvider eth.ChainClientProvider
	// enqueueETHUpdateForAllAccountsAsync asks the ETH updater to refresh all ETH accounts without
	// blocking the caller. In production this is `ethupdater.EnqueueUpdateForAllAccounts`, but
	// can be overridden in unit tests.
	enqueueETHUpdateForAllAccountsAsync func()

	onAccountInit   func(accounts.Interface)
	onAccountUninit func(accounts.Interface)
	onDeviceInit    func(device.Interface)
	onDeviceUninit  func(string)

	coins     map[coinpkg.Code]coinpkg.Coin
	coinsLock locker.Locker

	log *logrus.Entry

	socksProxy socksproxy.SocksProxy
	// can be a regular or, if Tor is enabled in the config, a SOCKS5 proxy client.
	httpClient           *http.Client
	etherScanRateLimiter *rate.Limiter
	ratesUpdater         *rates.RateUpdater
	banners              *banners.Banners
	lightning            *lightning.Lightning
	updateChecker        *updateChecker
	started              bool

	// For unit tests that advance discovery explicitly instead of running workers.
	tstDisableAccountDiscovery bool

	// testing tells us whether the app is in testing mode
	testing bool

	// isOnline indicates whether the backend is online, i.e. able to connect to the internet.
	isOnline atomic.Bool

	// ethupdater takes care of updating ETH accounts.
	ethupdater  *eth.Updater
	ethOutgoing *eth.OutgoingTransactions
}

// NewBackend creates a new backend with the given arguments.
func NewBackend(arguments *arguments.Arguments, environment Environment) (*Backend, error) {
	log := logging.Get().WithGroup("backend")
	backendConfig, err := config.NewConfig(arguments.AppConfigFilename(), arguments.AccountsConfigFilename(), arguments.LightningConfigFilename())
	if err != nil {
		return nil, errp.WithStack(err)
	}
	log.Infof("backend config: %+v", backendConfig.AppConfig().Backend)
	log.Infof("frontend config: %+v", backendConfig.AppConfig().Frontend)
	// Disable on iOS as it does not work there.
	useProxy := backendConfig.AppConfig().Backend.Proxy.UseProxy && runtime.GOOS != "ios"
	backendProxy := socksproxy.NewSocksProxy(
		useProxy,
		backendConfig.AppConfig().Backend.Proxy.ProxyAddress,
	)
	hclient, err := backendProxy.GetHTTPClient()
	if err != nil {
		return nil, err
	}

	accountUpdate := make(chan struct{}, 1)
	etherScanRateLimiter := rate.NewLimiter(rate.Limit(etherscan.CallsPerSec), 1)

	var backend *Backend
	backend = &Backend{
		arguments:   arguments,
		environment: environment,
		config:      backendConfig,
		accountsDB:  configAccountsDB{config: backendConfig},
		events:      make(chan interface{}),

		devices:          map[string]device.Interface{},
		coins:            map[coinpkg.Code]coinpkg.Coin{},
		accountDiscovery: map[string]*accountDiscovery{},
		aopp:             AOPP{State: aoppStateInactive},
		makeBtcAccount: func(config *accounts.AccountConfig, coin *btc.Coin, gapLimits *types.GapLimits, getAddress func(coinpkg.Code, blockchain.ScriptHashHex) (*addresses.AccountAddress, error), log *logrus.Entry) accounts.Interface {
			return btc.NewAccount(config, coin, gapLimits, getAddress, log, hclient)
		},
		makeEthAccount: func(config *accounts.AccountConfig, coin *eth.Coin, log *logrus.Entry) accounts.Interface {
			return eth.NewAccount(config, coin, backend.ethOutgoing, log, accountUpdate)
		},
		ethChainClientProvider: eth.NewEtherscanChainClientProvider(hclient, etherScanRateLimiter),

		log: log,

		testing:              backendConfig.AppConfig().Backend.StartInTestnet || arguments.Testing(),
		etherScanRateLimiter: etherScanRateLimiter,
	}
	backend.accountBuilder = accountbuilder.New(backend.Coin, backend.log)
	backend.accounts = accountmanager.New(accountmanager.Options{
		CoinEnabled: func(code coinpkg.Code) bool {
			return backend.coinPolicy().coinEnabled(code)
		},
		Coin:        backend.Coin,
		MakeAccount: backend.makeAccount,
		OnInitialized: func(account accounts.Interface) {
			if backend.onAccountInit != nil {
				backend.onAccountInit(account)
			}
		},
		OnUninitialized: func(account accounts.Interface) {
			if backend.onAccountUninit != nil {
				backend.onAccountUninit(account)
			}
		},
		OnMembershipChanged: backend.wakeAccountDiscovery,
		Log:                 backend.log,
	})
	backend.accounts.Observe(backend.handleAccountRegistryEvent)
	// TODO: remove when connectivity check is present on all platforms
	backend.isOnline.Store(true)

	notifier, err := NewNotifier(filepath.Join(arguments.MainDirectoryPath(), "notifier.db"))
	if err != nil {
		return nil, err
	}
	backend.notifier = notifier
	backend.socksProxy = backendProxy
	backend.updateChecker = newUpdateChecker(&backend.socksProxy, backend.userAgent())
	backend.updateChecker.Observe(backend.Notify)
	backend.httpClient = hclient
	backend.ethupdater = eth.NewUpdater(accountUpdate, backend.httpClient, backend.etherScanRateLimiter, backend.updateETHAccounts)
	backend.enqueueETHUpdateForAllAccountsAsync = backend.ethupdater.EnqueueUpdateForAllAccounts

	backend.ratesUpdater = backend.newRatesUpdater()

	backend.banners = banners.NewBanners(backend.DevServers())
	backend.banners.Observe(backend.Notify)
	btcCoin, err := backend.Coin(coinpkg.CodeBTC)
	if err != nil {
		return nil, err
	}

	backend.lightning = lightning.NewLightning(backend.config,
		backend.arguments.LightningDirectoryPath(),
		backend.arguments.NotesDirectoryPath(),
		backend.environment,
		backend.Keystore,
		backend.GetAccountFromCode,
		func(code accountsTypes.Code) (*signing.ScriptType, error) {
			accountsConfig, err := backend.accountsDB.Snapshot()
			if err != nil {
				return nil, err
			}
			account := accountsConfig.Lookup(code)
			if account == nil {
				return nil, fmt.Errorf("unknown account code %q", code)
			}
			return account.ReceiveScriptType, nil
		},
		backend.httpClient,
		backend.socksProxy,
		backend.ratesUpdater,
		btcCoin)

	backend.lightning.Observe(backend.Notify)
	backend.lightning.Observe(func(event observable.Event) {
		if event.Subject != "lightning/account" {
			return
		}
		defer backend.accountsAndKeystoreLock.Lock()()
		backend.configureHistoryExchangeRates()
	})

	backend.bluetooth = bluetooth.New(log)
	backend.bluetooth.Observe(backend.Notify)
	backend.ethOutgoing, err = eth.NewOutgoingTransactions(arguments.CacheDirectoryPath())
	if err != nil {
		return nil, err
	}

	return backend, nil
}

func (backend *Backend) newRatesUpdater() *rates.RateUpdater {
	ratesCache := filepath.Join(backend.arguments.CacheDirectoryPath(), "exchangerates")
	if err := os.MkdirAll(ratesCache, 0700); err != nil {
		backend.log.Errorf("RateUpdater DB cache dir: %v", err)
	}
	updater := rates.NewRateUpdater(backend.httpClient, ratesCache)
	updater.Observe(func(event observable.Event) {
		backend.Notify(event)
		backend.notifyCoinFiatPrices()
		if backend.hasLightningAccount() {
			backend.Notify(observable.Event{
				Subject: "lightning/list-payments",
				Action:  action.Reload,
			})
			backend.lightning.NotifyBalanceReload()
		}
	})
	return updater
}

func (backend *Backend) closeCoins() error {
	unlock := backend.coinsLock.Lock()
	coins := backend.coins
	backend.coins = map[coinpkg.Code]coinpkg.Coin{}
	unlock()

	errors := []string{}
	for code, coin := range coins {
		if err := coin.Close(); err != nil {
			errors = append(errors, fmt.Sprintf("%s: %v", code, err))
		}
	}
	if len(errors) > 0 {
		return errp.New(strings.Join(errors, "; "))
	}
	return nil
}

// configureHistoryExchangeRates changes backend.ratesUpdater settings.
// It requires both backend.config to be up-to-date and all accounts initialized.
//
// The accountsAndKeystoreLock must be held when calling this function.
func (backend *Backend) configureHistoryExchangeRates() {
	var coins []string
	for _, acct := range backend.accounts.Accounts() {
		coins = append(coins, string(acct.Coin().Code()))
	}
	if backend.hasLightningAccount() {
		coins = append(coins, string(coinpkg.CodeBTC))
	}
	fiats := backend.config.AppConfig().Backend.FiatList
	backend.ratesUpdater.ReconfigureHistory(coins, fiats)
}

func (backend *Backend) handleAccountRegistryEvent(event observable.Event) {
	registryEvent, ok := event.Object.(accountmanager.Event)
	if !ok {
		backend.log.WithField("subject", event.Subject).Error("account registry event missing account")
		return
	}
	backend.Notify(observable.Event{
		Subject: fmt.Sprintf("account/%s/%s", registryEvent.Account.Config().Code, event.Subject),
		Action:  event.Action,
		Object:  registryEvent.Object,
	})
	if event.Subject == string(accountsTypes.EventSyncDone) {
		backend.notifyNewTxs(registryEvent.Account)
		// Wake the discovery loop to check account used status after sync.
		backend.wakeAccountDiscovery(registryEvent.Account)
	}
}

// ReconfigureHistoryExchangeRates updates the historical exchange-rate pairs to match the loaded
// accounts and configured fiat currencies.
func (backend *Backend) ReconfigureHistoryExchangeRates() {
	defer backend.accountsAndKeystoreLock.RLock()()
	backend.configureHistoryExchangeRates()
}

func (backend *Backend) notifyNewTxs(account accounts.Interface) {
	notifier := account.Notifier()
	if notifier == nil {
		return
	}
	// Notify user of new transactions
	unnotifiedCount, err := notifier.UnnotifiedCount()
	if err != nil {
		backend.log.WithError(err).Error("error getting notifier counts")
		return
	}
	if unnotifiedCount != 0 {
		accountName := account.Coin().Name()
		accountsConfig, err := backend.accountsDB.Snapshot()
		if err != nil {
			backend.log.WithError(err).Error("could not load account name")
		} else {
			if accountView := joinAccountView(account, accountsConfig); accountView != nil {
				accountName = accountView.Record.Name
			}
		}
		backend.Notify(observable.Event{
			Subject: string(eventNewTxs),
			Action:  action.Replace,
			Object: map[string]interface{}{
				"count":       unnotifiedCount,
				"accountName": accountName,
			},
		})
		if err := notifier.MarkAllNotified(); err != nil {
			backend.log.WithError(err).Error("error marking notified")
		}
	}
}

// Config returns the app config.
func (backend *Backend) Config() *config.Config {
	return backend.config
}

// Authenticate executes a system authentication if
// the authentication config flag is enabled or if the
// `force` input flag is enabled (as a consequence of an
// 'auth/auth-forced' notification).
// Otherwise, the authentication is automatically assumed as
// successful.
func (backend *Backend) Authenticate(force bool) {
	backend.log.Info("Auth requested")
	if backend.config.AppConfig().Backend.Authentication || force {
		backend.environment.Auth()
	} else {
		backend.AuthResult(AuthResultOk)
	}
}

// TriggerAuth triggers an auth-required notification.
func (backend *Backend) TriggerAuth() {
	backend.Notify(observable.Event{
		Subject: "auth",
		Action:  action.Replace,
		Object: authEventObject{
			Typ: authRequired,
		},
	})
}

// ForceAuth triggers an auth-forced notification
// followed by an auth-required notification.
func (backend *Backend) ForceAuth() {
	backend.Notify(observable.Event{
		Subject: "auth",
		Action:  action.Replace,
		Object: authEventObject{
			Typ: authForced,
		},
	})
	backend.Notify(observable.Event{
		Subject: "auth",
		Action:  action.Replace,
		Object: authEventObject{
			Typ: authRequired,
		},
	})
}

// AuthResult triggers an auth-ok or auth-err notification
// depending on the input value.
func (backend *Backend) AuthResult(result AuthResultType) {
	backend.log.Infof("Auth result: %v", result)
	backend.Notify(observable.Event{
		Subject: "auth",
		Action:  action.Replace,
		Object: authEventObject{
			Typ:    authResult,
			Result: &result,
		},
	})
}

// DefaultAppConfig returns the default app config.
func (backend *Backend) DefaultAppConfig() config.AppConfig {
	return config.NewDefaultAppConfig()
}

func (backend *Backend) defaultProdServers(code coinpkg.Code) []*config.ServerInfo {
	switch code {
	case coinpkg.CodeBTC:
		return backend.config.AppConfig().Backend.BTC.ElectrumServers
	case coinpkg.CodeTBTC:
		return backend.config.AppConfig().Backend.TBTC.ElectrumServers
	case coinpkg.CodeRBTC:
		return backend.config.AppConfig().Backend.RBTC.ElectrumServers
	case coinpkg.CodeLTC:
		return backend.config.AppConfig().Backend.LTC.ElectrumServers
	case coinpkg.CodeTLTC:
		return backend.config.AppConfig().Backend.TLTC.ElectrumServers
	default:
		panic(errp.Newf("The given code %s is unknown.", code))
	}
}

func defaultDevServers(code coinpkg.Code) []*config.ServerInfo {
	// O=Shift Crypto, CN=ShiftCrypto DEV R1
	// Serial: f67ab2bc7470c90ce027ce778a274384
	const devShiftCA = `-----BEGIN CERTIFICATE-----
MIIBmDCCAT2gAwIBAgIRAPZ6srx0cMkM4CfOd4onQ4QwCgYIKoZIzj0EAwIwNDEV
MBMGA1UEChMMU2hpZnQgQ3J5cHRvMRswGQYDVQQDExJTaGlmdENyeXB0byBERVYg
UjEwHhcNMjAxMjAyMTUzODM1WhcNMzAxMjAzMDMzODM1WjA0MRUwEwYDVQQKEwxT
aGlmdCBDcnlwdG8xGzAZBgNVBAMTElNoaWZ0Q3J5cHRvIERFViBSMTBZMBMGByqG
SM49AgEGCCqGSM49AwEHA0IABEC9ECgMAR04mfmcT499pjQFayUom3Tuczg+CPUU
BKAHMosD2hj0E5Oia5/+zYLrxwu5p/IWhuqS76tqVhFdIAmjMDAuMA4GA1UdDwEB
/wQEAwIChDAPBgNVHRMBAf8EBTADAQH/MAsGA1UdEQQEMAKCADAKBggqhkjOPQQD
AgNJADBGAiEAgEXhjnZffIZlnhnjlav3AJaqRcl/2jn+CnwTg7nFDxwCIQDE4UDd
mCMuGBNHsbrs6rI1hbI4Qq6GYazLaDRqdCufTA==
-----END CERTIFICATE-----`

	switch code {
	case coinpkg.CodeBTC:
		return []*config.ServerInfo{{Server: "btc1.shiftcrypto.dev:443", TLS: true, PEMCert: devShiftCA}}
	case coinpkg.CodeTBTC:
		return []*config.ServerInfo{{Server: "tbtc1.shiftcrypto.dev:443", TLS: true, PEMCert: devShiftCA}}
	case coinpkg.CodeRBTC:
		return []*config.ServerInfo{
			{Server: "127.0.0.1:52001", TLS: false, PEMCert: ""},
			{Server: "127.0.0.1:52002", TLS: false, PEMCert: ""},
		}
	case coinpkg.CodeLTC:
		return []*config.ServerInfo{{Server: "ltc1.shiftcrypto.dev:443", TLS: true, PEMCert: devShiftCA}}
	case coinpkg.CodeTLTC:
		return []*config.ServerInfo{{Server: "tltc1.shiftcrypto.dev:443", TLS: true, PEMCert: devShiftCA}}
	default:
		panic(errp.Newf("The given code %s is unknown.", code))
	}
}

func (backend *Backend) defaultElectrumXServers(code coinpkg.Code) []*config.ServerInfo {
	if backend.arguments.DevServers() {
		return defaultDevServers(code)
	}

	return backend.defaultProdServers(code)
}

// DevServers returns the value of the `devservers` flag.
func (backend *Backend) DevServers() bool {
	return backend.arguments.DevServers()
}

// Coin returns the coin with the given code or an error if no such coin exists.
func (backend *Backend) Coin(code coinpkg.Code) (coinpkg.Coin, error) {
	defer backend.coinsLock.Lock()()
	coin, ok := backend.coins[code]
	if ok {
		return coin, nil
	}
	dbFolder := backend.arguments.CacheDirectoryPath()

	erc20Token := erc20TokenByCode(code)
	btcFormatUnit := backend.config.AppConfig().Backend.BtcUnit
	switch {
	case code == coinpkg.CodeRBTC:
		servers := backend.defaultElectrumXServers(code)
		coin = btc.NewCoin(coinpkg.CodeRBTC, "Bitcoin Regtest", "RBTC", coinpkg.BtcUnitDefault, &chaincfg.RegressionNetParams, dbFolder, servers, "", "", backend.socksProxy)
	case code == coinpkg.CodeTBTC:
		servers := backend.defaultElectrumXServers(code)
		coin = btc.NewCoin(coinpkg.CodeTBTC, "Bitcoin Testnet", "TBTC", btcFormatUnit, &chaincfg.TestNet3Params, dbFolder, servers,
			"https://mempool.space/testnet/tx/", "https://mempool.space/testnet/address/", backend.socksProxy)
	case code == coinpkg.CodeBTC:
		servers := backend.defaultElectrumXServers(code)
		coin = btc.NewCoin(coinpkg.CodeBTC, "Bitcoin", "BTC", btcFormatUnit, &chaincfg.MainNetParams, dbFolder, servers,
			"https://mempool.space/tx/", "https://mempool.space/address/", backend.socksProxy)
	case code == coinpkg.CodeTLTC:
		servers := backend.defaultElectrumXServers(code)
		coin = btc.NewCoin(coinpkg.CodeTLTC, "Litecoin Testnet", "TLTC", coinpkg.BtcUnitDefault, &ltc.TestNet4Params, dbFolder, servers,
			"https://sochain.com/tx/LTCTEST/", "https://sochain.com/address/LTCTEST/", backend.socksProxy)
	case code == coinpkg.CodeLTC:
		servers := backend.defaultElectrumXServers(code)
		coin = btc.NewCoin(coinpkg.CodeLTC, "Litecoin", "LTC", coinpkg.BtcUnitDefault, &ltc.MainNetParams, dbFolder, servers,
			"https://blockchair.com/litecoin/transaction/", "https://blockchair.com/litecoin/address/", backend.socksProxy)
	case code == coinpkg.CodeETH:
		etherScan := etherscan.NewEtherScan("1", backend.httpClient, backend.etherScanRateLimiter)
		coin = eth.NewCoin(etherScan, code, "Ethereum", "ETH", "ETH", params.MainnetChainConfig,
			"https://etherscan.io/",
			etherScan,
			nil)
	case code == coinpkg.CodeSEPETH:
		etherScan := etherscan.NewEtherScan("11155111", backend.httpClient, backend.etherScanRateLimiter)
		coin = eth.NewCoin(etherScan, code, "Ethereum Sepolia", "SEPETH", "SEPETH", params.SepoliaChainConfig,
			"https://sepolia.etherscan.io/",
			etherScan,
			nil)
	case erc20Token != nil:
		etherScan := etherscan.NewEtherScan("1", backend.httpClient, backend.etherScanRateLimiter)
		coin = eth.NewCoin(etherScan, erc20Token.code, erc20Token.name, erc20Token.unit, "ETH", params.MainnetChainConfig,
			"https://etherscan.io/",
			etherScan,
			erc20Token.token,
		)
	default:
		return nil, errp.Newf("unknown coin code %s", code)
	}
	backend.coins[code] = coin
	coin.Observe(backend.Notify)
	return coin, nil
}

func (backend *Backend) updateETHAccounts() error {
	backend.log.Debug("Updating ETH accounts balances")

	accountsChainID := map[string][]*eth.Account{}
	accountViews := backend.Accounts()
	for index := range accountViews {
		accountView := &accountViews[index]
		ethAccount, ok := accountView.Account.(*eth.Account)
		if ok {
			chainID := ethAccount.ETHCoin().ChainIDstr()
			accountsChainID[chainID] = append(accountsChainID[chainID], ethAccount)
		}

	}

	var updateErr error
	for chainID, ethAccounts := range accountsChainID {
		etherScanClient := etherscan.NewEtherScan(chainID, backend.httpClient, backend.etherScanRateLimiter)
		if err := backend.ethupdater.UpdateBalancesAndBlockNumber(ethAccounts, etherScanClient); err != nil {
			updateErr = err
		}
	}

	return updateErr
}

// ManualReconnect triggers reconnecting to Electrum servers if their connection is down.
// Only coin connections that were previously established are reconnected.
// Calling this is a no-op for coins that are already connected.
func (backend *Backend) ManualReconnect(reconnectETH bool) {
	var electrumCoinCodes []coinpkg.Code
	if backend.Testing() {
		electrumCoinCodes = []coinpkg.Code{
			coinpkg.CodeTBTC,
			coinpkg.CodeTLTC,
		}
	} else {
		electrumCoinCodes = []coinpkg.Code{
			coinpkg.CodeBTC,
			coinpkg.CodeLTC,
		}
	}
	backend.log.Info("Manually reconnecting")
	for _, code := range electrumCoinCodes {
		c, err := backend.Coin(code)
		if err != nil {
			backend.log.WithError(err).Errorf("could not find coin: %s", code)
			continue
		}
		btcCoin, ok := c.(*btc.Coin)
		if !ok {
			backend.log.Errorf("Expected %s to be a btc coin", code)
			continue
		}
		blockchain := btcCoin.Blockchain()
		if blockchain == nil {
			// Not initialized yet
			continue
		}
		blockchain.ManualReconnect()
	}
	if reconnectETH {
		backend.log.Info("Reconnecting ETH accounts")
		backend.ethupdater.EnqueueUpdateForAllAccounts()
	}
}

// SetAccountActivity marks an account as foreground-active for short-lived background refreshes.
func (backend *Backend) SetAccountActivity(accountCode accountsTypes.Code, active bool) error {
	if accountView := backend.Accounts().lookup(accountCode); accountView != nil {
		ethAccount, ok := accountView.Account.(*eth.Account)
		if !ok {
			backend.log.
				WithField("code", accountCode).
				WithField("coinCode", accountView.Record.CoinCode).
				Warn("account activity request ignored for non-ETH account")
			return nil
		}
		backend.ethupdater.SetAccountActivity(ethAccount, active)
		return nil
	}
	if !active {
		return nil
	}
	return errp.Newf("unknown account code %q", accountCode)
}

// Testing returns whether this backend is for testing only.
func (backend *Backend) Testing() bool {
	return backend.testing
}

// Accounts returns a coherent snapshot of loaded accounts joined with persisted metadata.
func (backend *Backend) Accounts() AccountViews {
	defer backend.accountsAndKeystoreLock.RLock()()
	return backend.accountViewsLocked()
}

// accountViewsLocked requires accountsAndKeystoreLock to be held.
func (backend *Backend) accountViewsLocked() AccountViews {
	accountsConfig, err := backend.accountsDB.Snapshot()
	if err != nil {
		backend.log.WithError(err).Error("could not load account snapshot")
		return AccountViews{}
	}
	return joinAccountViews(backend.accounts.Accounts(), accountsConfig)
}

// OnAccountInit installs a callback to be called when an account is initialized.
func (backend *Backend) OnAccountInit(f func(accounts.Interface)) {
	backend.onAccountInit = f
}

// OnAccountUninit installs a callback to be called when an account is stopped.
func (backend *Backend) OnAccountUninit(f func(accounts.Interface)) {
	backend.onAccountUninit = f
}

// OnDeviceInit installs a callback to be called when a device is initialized.
func (backend *Backend) OnDeviceInit(f func(device.Interface)) {
	backend.onDeviceInit = f
}

// OnDeviceUninit installs a callback to be called when a device is uninitialized.
func (backend *Backend) OnDeviceUninit(f func(string)) {
	backend.onDeviceUninit = f
}

// Start starts the background services. It returns a channel of events to handle by the library
// client.
func (backend *Backend) Start() <-chan interface{} {
	backend.usbManager = usb.NewManager(
		backend.arguments.BitBox02DirectoryPath(),
		backend.environment.DeviceInfos,
		backend.Register,
		backend.Deregister)
	backend.usbManager.Start()

	httpClient, err := backend.socksProxy.GetHTTPClient()
	if err != nil {
		backend.log.Error(err.Error())
	} else {
		go backend.banners.Init(httpClient)
	}
	backend.updateChecker.start()

	defer backend.accountsAndKeystoreLock.Lock()()
	accountsConfig, err := backend.accountsDB.Snapshot()
	if err != nil {
		backend.log.WithError(err).Error("could not load account records")
	} else {
		backend.accounts.Reconcile(accountsConfig, backend.keystore)
	}
	backend.emitAccountsStatusChanged()

	backend.ratesUpdater.StartCurrentRates()
	backend.configureHistoryExchangeRates()
	backend.started = true

	backend.environment.OnAuthSettingChanged(backend.config.AppConfig().Backend.Authentication)
	go backend.lightning.Connect()

	go backend.ethupdater.PollBalances()

	if backend.config.AppConfig().Backend.StartInTestnet {
		if err := backend.config.ModifyAppConfig(func(c *config.AppConfig) error { c.Backend.StartInTestnet = false; return nil }); err != nil {
			backend.log.WithError(err).Error("Can't set StartInTestnet to false")
		}
	}
	return backend.events
}

// UsbUpdate triggers a scan of the USB devices to detect connects/disconnects.
func (backend *Backend) UsbUpdate() {
	if backend.usbManager != nil {
		backend.usbManager.Update()
	}
}

// DevicesRegistered returns a map of device IDs to device of registered devices.
func (backend *Backend) DevicesRegistered() map[string]device.Interface {
	defer backend.devicesLock.RLock()()
	return maps.Clone(backend.devices)
}

// HTTPClient is a getter method for the HTTPClient instance.
func (backend *Backend) HTTPClient() *http.Client {
	return backend.httpClient
}

// Keystore returns the keystore registered at this backend, or nil if no keystore is registered.
func (backend *Backend) Keystore() keystore.Keystore {
	defer backend.accountsAndKeystoreLock.RLock()()
	return backend.keystore
}

// registerKeystore registers the given keystore at this backend.
// if another keystore is already registered, it will be replaced.
func (backend *Backend) registerKeystore(ks keystore.Keystore) {
	defer backend.accountsAndKeystoreLock.Lock()()
	if backend.closed {
		return
	}
	// Resolve the fingerprint before replacing the connected keystore.
	fingerprint, err := ks.RootFingerprint()
	if err != nil {
		backend.log.WithError(err).Error("could not retrieve keystore fingerprint")
		return
	}
	log := backend.log.WithField("rootFingerprint", hex.EncodeToString(fingerprint))
	log.Info("registering keystore")
	backend.stopAccountDiscoveryLocked(backend.keystoreRootFingerprint)
	backend.observeKeystore(ks)
	backend.keystore = ks
	backend.keystoreRootFingerprint = slices.Clone(fingerprint)
	backend.Notify(observable.Event{
		Subject: "keystores",
		Action:  action.Reload,
	})

	belongsToKeystore := func(_ *config.AccountsConfig, account *config.Account) bool {
		return account.SigningConfigurations.ContainsRootFingerprint(fingerprint)
	}

	keystoreName, keystoreNameErr := ks.Name()
	if keystoreNameErr != nil {
		log.WithError(keystoreNameErr).Error("Could not retrieve keystore name")
	}

	accountsConfig, err := backend.accountsDB.Snapshot()
	if err != nil {
		log.WithError(err).Error("Could not load account records")
		return
	}
	accounts := backend.filterAccounts(&accountsConfig, belongsToKeystore)
	var defaultAccounts []config.Account
	var taprootAccountCodes []accountsTypes.Code
	if len(accounts) != 0 {
		taprootAccountCodes, err = backend.accountBuilder.AddTaproot(ks, accounts)
	} else {
		defaultAccounts, err = backend.buildDefaultAccountConfigs(ks)
	}
	if err == nil {
		err = backend.accountsDB.Update(func(persisted *config.AccountsConfig) error {
			if keystoreNameErr == nil {
				keystoreConfig := persisted.GetOrAddKeystore(fingerprint)
				keystoreConfig.Name = keystoreName
				keystoreConfig.LastConnected = time.Now()
			}

			if len(accounts) != 0 {
				for _, prepared := range accounts {
					if !slices.Contains(taprootAccountCodes, prepared.Code) {
						continue
					}
					account := persisted.Lookup(prepared.Code)
					if account != nil {
						account.SigningConfigurations = prepared.SigningConfigurations
					}
				}
				return nil
			}
			for index := range defaultAccounts {
				if err := backend.persistAccount(defaultAccounts[index], persisted); err != nil {
					return err
				}
			}
			return nil
		})
	}
	if err != nil {
		log.WithError(err).Error("Could not update account records")
	} else {
		for _, accountCode := range taprootAccountCodes {
			log.WithField("code", accountCode).
				Info("upgraded account with taproot subaccount")
		}
	}

	// Existing accounts retain their runtime signing configurations until they are reloaded.
	if err := backend.reconcileAccountsAndRefreshLocked(); err != nil {
		log.WithError(err).Error("Could not load account records")
		return
	}

	backend.aoppKeystoreRegistered()

	backend.connectKeystore.onConnect(backend.keystore)

	backend.startAccountDiscoveryLocked(ks)
}

func (backend *Backend) observeKeystore(ks keystore.Keystore) {
	if backend.unobserveKeystore != nil {
		backend.unobserveKeystore()
		backend.unobserveKeystore = nil
	}
	backend.unobserveKeystore = ks.Observe(func(event observable.Event) {
		if event.Subject != string(keystore.EventNameChanged) {
			return
		}
		nameChanged, ok := event.Object.(keystore.NameChangedEvent)
		if !ok {
			backend.log.WithField("subject", event.Subject).Warn("keystore name change event without payload")
			return
		}
		if err := backend.updateKeystoreName(nameChanged.RootFingerprint, nameChanged.Name); err != nil {
			backend.log.WithError(err).Error("could not persist keystore name after name change")
		}
	})
}

// DeregisterKeystore removes the registered keystore.
func (backend *Backend) DeregisterKeystore() {
	defer backend.accountsAndKeystoreLock.Lock()()

	if backend.keystore == nil {
		backend.log.Error("deregistering keystore, but no keystore found")
		return
	}
	fingerprint := backend.keystoreRootFingerprint
	backend.stopAccountDiscoveryLocked(fingerprint)
	backend.log.WithField("rootFingerprint", hex.EncodeToString(fingerprint)).Info("deregistering keystore")
	if backend.unobserveKeystore != nil {
		backend.unobserveKeystore()
		backend.unobserveKeystore = nil
	}
	backend.keystore = nil
	backend.keystoreRootFingerprint = nil
	backend.Notify(observable.Event{
		Subject: "keystores",
		Action:  action.Reload,
	})

	if err := backend.reconcileAccountsAndRefreshLocked(); err != nil {
		backend.log.WithError(err).Error("could not load account records")
		backend.emitAccountsStatusChanged()
	}
	backend.connectKeystore.onDisconnect()
}

// Register registers the given device at this backend.
func (backend *Backend) Register(theDevice device.Interface) error {
	unlock := backend.devicesLock.Lock()
	backend.devices[theDevice.Identifier()] = theDevice
	mainKeystore := len(backend.devices) == 1
	unlock()

	theDevice.SetOnEvent(func(event deviceevent.Event, data interface{}) {
		backend.events <- deviceEvent{
			DeviceID: theDevice.Identifier(),
			Type:     "device",
			Data:     string(event),
			Meta:     data,
		}
	})
	theDevice.Observe(func(event observable.Event) {
		switch deviceevent.Event(event.Subject) {
		case deviceevent.EventKeystoreGone:
			backend.DeregisterKeystore()
		case deviceevent.EventKeystoreAvailable:
			if mainKeystore {
				// HACK: for device based, only one is supported at the moment.
				backend.registerKeystore(theDevice.Keystore())
			}
		}
		backend.Notify(observable.Event{
			Subject: fmt.Sprintf(
				"devices/%s/%s/%s",
				theDevice.PlatformName(),
				theDevice.Identifier(),
				event.Subject),
			Action: event.Action,
			Object: event.Object,
		})
	})

	backend.onDeviceInit(theDevice)
	if err := theDevice.Init(backend.Testing()); err != nil {
		backend.onDeviceUninit(theDevice.Identifier())
		return err
	}

	backend.Notify(observable.Event{
		Subject: "devices/registered",
		Action:  action.Reload,
	})

	switch theDevice.ProductName() {
	case bitbox.ProductName:
		backend.banners.Activate(banners.KeyBitBox01)
	case bitbox02.BitBox02ProductName:
		backend.banners.Activate(banners.KeyBitBox02)
	case bitbox02.BitBox02NovaProductName:
		backend.banners.Activate(banners.KeyBitBox02Nova)
	}
	return nil
}

// Deregister deregisters the device with the given ID from this backend.
func (backend *Backend) Deregister(deviceID string) {
	unlock := backend.devicesLock.Lock()
	device, ok := backend.devices[deviceID]
	if ok {
		delete(backend.devices, deviceID)
	}
	unlock()

	if ok {
		backend.onDeviceUninit(deviceID)
		backend.DeregisterKeystore()

		backend.Notify(observable.Event{
			Subject: "devices/registered",
			Action:  action.Reload,
		})
		switch device.ProductName() {
		case bitbox.ProductName:
			backend.banners.Deactivate(banners.KeyBitBox01)
		case bitbox02.BitBox02ProductName:
			backend.banners.Deactivate(banners.KeyBitBox02)
		case bitbox02.BitBox02NovaProductName:
			backend.banners.Deactivate(banners.KeyBitBox02Nova)
		}

	}
}

// RatesUpdater returns the backend's ratesUpdater instance.
func (backend *Backend) RatesUpdater() *rates.RateUpdater {
	return backend.ratesUpdater
}

// CoinFiatPrices returns the fiat prices of 1 display-unit of the given coin
// in all supported fiat currencies, formatted with thousand separators.
// The successful response matches the frontend TAmountWithConversions shape.
func (backend *Backend) CoinFiatPrices(coin coinpkg.Coin) *coinpkg.FormattedAmountWithConversions {
	const isFee = false
	coinAmount := coin.SetAmount(big.NewRat(1, 1), isFee)
	return &coinpkg.FormattedAmountWithConversions{
		Amount: "1",
		Unit:   coin.Unit(isFee),
		Conversions: coinpkg.Conversions(
			coinAmount,
			coin,
			isFee,
			backend.ratesUpdater),
	}
}

// notifyCoinFiatPrices pushes per-coin fiat price events for all initialized coins.
func (backend *Backend) notifyCoinFiatPrices() {
	defer backend.coinsLock.RLock()()
	for code, coin := range backend.coins {
		backend.Notify(observable.Event{
			Subject: fmt.Sprintf("coins/%s/fiat-prices", code),
			Action:  action.Replace,
			Object:  backend.CoinFiatPrices(coin),
		})
	}
}

// DownloadCert downloads the first element of the remote certificate chain.
func (backend *Backend) DownloadCert(server string) (string, error) {
	return electrum.DownloadCert(server, backend.socksProxy.GetTCPProxyDialer())
}

// CheckElectrumServer checks if a connection can be established with the electrum server, and
// whether the server is an electrum server.
func (backend *Backend) CheckElectrumServer(serverInfo *config.ServerInfo) error {
	return electrum.CheckElectrumServer(
		serverInfo, backend.log, backend.socksProxy.GetTCPProxyDialer())
}

// RegisterTestKeystore adds a keystore derived deterministically from a PIN, for convenience in
// devmode.
func (backend *Backend) RegisterTestKeystore(pin string, edition software.Edition) error {
	switch edition {
	case "":
		edition = software.EditionMulti
	case software.EditionMulti, software.EditionBTCOnly:
	default:
		return errp.Newf("Unsupported test keystore edition: %s", edition)
	}
	softwareBasedKeystore := software.NewKeystoreFromPINWithEdition(pin, edition)
	backend.registerKeystore(softwareBasedKeystore)
	return nil
}

// NotifyUser creates a desktop notification.
func (backend *Backend) NotifyUser(text string) {
	backend.environment.NotifyUser(text)
}

func isWhitelistedSystemOpenURL(rawURL string) bool {
	parsedURL, err := url.Parse(rawURL)
	if err != nil || parsedURL.User != nil {
		return false
	}
	for _, whitelisted := range fixedURLWhitelist {
		parsedWhitelisted, err := url.Parse(whitelisted)
		if err != nil {
			continue
		}
		// Some whitelisted URLs, such as app-settings:, do not have a host.
		if parsedWhitelisted.Host == "" {
			if rawURL == whitelisted {
				return true
			}
			continue
		}
		if !strings.EqualFold(parsedURL.Scheme, parsedWhitelisted.Scheme) {
			continue
		}
		if !strings.EqualFold(parsedURL.Hostname(), parsedWhitelisted.Hostname()) {
			continue
		}
		port := parsedURL.Port()
		if port != "" && port != "443" {
			continue
		}
		requestedPath := parsedURL.Path
		if requestedPath != "" {
			requestedPath = path.Clean(requestedPath)
		}
		whitelistedPath := parsedWhitelisted.Path
		if whitelistedPath != "" {
			whitelistedPath = path.Clean(whitelistedPath)
		}
		whitelistedPath = strings.TrimRight(whitelistedPath, "/")
		if whitelistedPath == "" ||
			requestedPath == whitelistedPath ||
			strings.HasPrefix(requestedPath, whitelistedPath+"/") {
			return true
		}
	}
	return false
}

// SystemOpen opens the given URL using backend.environment.
// It consults fixedURLWhitelist, matching scheme and host exactly. The path must
// match the whitelisted path exactly or be within it.
//
// If none matched, an ad-hoc URL construction failed or opening a URL failed,
// an error is returned.
func (backend *Backend) SystemOpen(url string) error {
	backend.log.Infof("SystemOpen: attempting to open url: %v", url)
	if isWhitelistedSystemOpenURL(url) {
		return backend.environment.SystemOpen(url)
	}

	return errp.Newf("Blocked /open with url: %s", url)
}

// Environment returns the app native environment.
func (backend *Backend) Environment() Environment {
	return backend.environment
}

// ClearCache clears the backend cache directory and reinitializes cache-backed state.
// User data such as configs, account names, wallets and notes is preserved.
func (backend *Backend) ClearCache() error {
	defer backend.accountsAndKeystoreLock.Lock()()
	backend.stopAllAccountDiscoveryLocked()
	defer backend.startAccountDiscoveryLocked(backend.keystore)

	backend.log.Info("Clearing backend cache")

	errors := []string{}

	if backend.ratesUpdater != nil {
		backend.ratesUpdater.Stop()
	}

	backend.accounts.Unload()
	if err := backend.closeCoins(); err != nil {
		backend.log.WithError(err).Error("could not close coins before clearing cache")
		errors = append(errors, err.Error())
	}

	if err := backend.ethOutgoing.Close(); err != nil {
		errors = append(errors, err.Error())
	}
	cacheDir := backend.arguments.CacheDirectoryPath()
	if err := os.RemoveAll(cacheDir); err != nil {
		backend.log.WithError(err).Error("could not remove cache directory")
		errors = append(errors, err.Error())
	}
	if err := os.MkdirAll(cacheDir, 0700); err != nil {
		backend.log.WithError(err).Error("could not recreate cache directory")
		errors = append(errors, err.Error())
	}

	outgoing, err := eth.NewOutgoingTransactions(cacheDir)
	if err != nil {
		return err
	}
	backend.ethOutgoing = outgoing
	backend.ratesUpdater = backend.newRatesUpdater()
	accountsConfig, err := backend.accountsDB.Snapshot()
	if err != nil {
		backend.log.WithError(err).Error("could not load account records after clearing cache")
		errors = append(errors, err.Error())
	} else {
		backend.accounts.Reconcile(accountsConfig, backend.keystore)
		backend.enqueueETHInitialSyncLocked()
		backend.emitAccountsStatusChanged()
	}
	btcCoin, err := backend.Coin(coinpkg.CodeBTC)
	if err != nil {
		backend.log.WithError(err).Error("could not recreate Bitcoin coin after clearing cache")
		errors = append(errors, err.Error())
	} else {
		backend.lightning.SetRuntimeDependencies(backend.ratesUpdater, btcCoin)
	}
	// The new updater needs historical rates even when only Lightning is active.
	backend.configureHistoryExchangeRates()
	if backend.started {
		backend.ratesUpdater.StartCurrentRates()
	}
	backend.notifyCoinFiatPrices()

	if len(errors) > 0 {
		return errp.New(strings.Join(errors, "; "))
	}
	return nil
}

// Close shuts down the backend. After this, no other method should be called.
func (backend *Backend) Close() error {
	backend.started = false
	backend.updateChecker.stop()
	// Close device transports before acquiring the lifecycle lock: discovery may hold it while
	// waiting for a hardware request, which closing the transport interrupts.
	// Call this without `accountsAndKeystoreLock` as it eventually calls `DeregisterKeystore()`,
	// which acquires the same lock.
	if backend.usbManager != nil {
		backend.usbManager.Close()
	}

	backend.ethupdater.Close()
	outgoingErr := backend.ethOutgoing.Close()

	unlock := backend.accountsAndKeystoreLock.Lock()
	backend.closed = true
	backend.stopAllAccountDiscoveryLocked()
	unlock()
	backend.discoveryWorkers.Wait()

	defer backend.accountsAndKeystoreLock.Lock()()

	// Device deregistration can reconfigure historical rates, so stop the updater afterward.
	backend.ratesUpdater.Stop()

	errors := []string{}
	if outgoingErr != nil {
		errors = append(errors, outgoingErr.Error())
	}

	backend.accounts.Unload()
	if backend.unobserveKeystore != nil {
		backend.unobserveKeystore()
		backend.unobserveKeystore = nil
	}

	backend.lightning.Disconnect()

	for _, coin := range backend.coins {
		if err := coin.Close(); err != nil {
			errors = append(errors, err.Error())
		}
	}
	if err := backend.notifier.Close(); err != nil {
		errors = append(errors, err.Error())
	}
	if len(errors) > 0 {
		return errp.New(strings.Join(errors, "; "))
	}

	return nil
}

// Banners returns the banners instance.
func (backend *Backend) Banners() *banners.Banners {
	return backend.banners
}

// Lightning returns the lightning instance.
func (backend *Backend) Lightning() *lightning.Lightning {
	return backend.lightning
}

// HandleURI handles an external URI click for registered protocols, e.g. 'aopp:?...' URIs.  The uri
// param can be any string, as it is potentially passed without any validation from the calling
// platform.
func (backend *Backend) HandleURI(uri string) {
	u, err := url.Parse(uri)
	if err != nil {
		backend.log.WithError(err).Warningf("Handling URI failed: %s", uri)
		return
	}
	switch u.Scheme {
	case "aopp":
		backend.handleAOPP(*u)
	case "lightning":
		backend.lightning.HandleURI(uri)
	default:
		backend.log.Warningf("Unknown URI scheme: %s", uri)
	}
}

// SetOnline sets the backend's online status and notifies the frontend.
func (backend *Backend) SetOnline(online bool) {
	backend.log.Infof("Setting online status to %v", online)
	// If coming back online, trigger a reconnection.
	if online && !backend.isOnline.Load() {
		backend.ManualReconnect(true)
	}
	backend.isOnline.Store(online)
	backend.Notify(observable.Event{
		Subject: "online",
		Action:  action.Reload,
		Object:  online,
	})
}

// IsOnline returns whether the backend is online, i.e. able to connect to the internet.
func (backend *Backend) IsOnline() bool {
	return backend.isOnline.Load()
}

// GetAccountFromCode takes an account code as input and returns the corresponding accounts.Interface object,
// if found. It also initialize the account before returning it.
func (backend *Backend) GetAccountFromCode(acctCode accountsTypes.Code) (accounts.Interface, error) {
	accountView := backend.Accounts().lookup(acctCode)
	if accountView == nil || accountView.Record.Inactive {
		return nil, fmt.Errorf("unknown account code %q", acctCode)
	}

	if err := accountView.Account.Initialize(); err != nil {
		return nil, err
	}

	return accountView.Account, nil
}

// CancelConnectKeystore cancels a pending keystore connection request if one exists.
func (backend *Backend) CancelConnectKeystore() {
	backend.connectKeystore.cancel(errp.ErrUserAbort)
}

// SetWatchonly sets the keystore's watchonly flag to `watchonly`.
func (backend *Backend) SetWatchonly(rootFingerprint []byte, watchonly bool) error {
	defer backend.accountsAndKeystoreLock.Lock()()

	err := backend.accountsDB.Update(func(accountsConfig *config.AccountsConfig) error {
		ks, err := accountsConfig.LookupKeystore(rootFingerprint)
		if err != nil {
			return err
		}
		ks.Watchonly = watchonly
		return nil
	})
	if err != nil {
		return err
	}

	return backend.reconcileAccountsAndRefreshLocked()
}

// KeystoreName returns the persisted name of a keystore.
func (backend *Backend) KeystoreName(rootFingerprint []byte) (string, error) {
	accountsConfig, err := backend.accountsDB.Snapshot()
	if err != nil {
		return "", err
	}
	keystoreConfig, err := accountsConfig.LookupKeystore(rootFingerprint)
	if err != nil {
		return "", err
	}
	return keystoreConfig.Name, nil
}

// KeystoreBackupReminderAllowed returns the persisted backup reminder eligibility.
func (backend *Backend) KeystoreBackupReminderAllowed(
	rootFingerprint []byte,
) (*bool, error) {
	accountsConfig, err := backend.accountsDB.Snapshot()
	if err != nil {
		return nil, err
	}
	keystoreConfig, err := accountsConfig.LookupKeystore(rootFingerprint)
	if err != nil || keystoreConfig.BackupReminderAllowed == nil {
		return nil, err
	}
	return keystoreConfig.BackupReminderAllowed, nil
}

// SetKeystoreBackupReminderAllowed persists the backup reminder eligibility.
func (backend *Backend) SetKeystoreBackupReminderAllowed(
	rootFingerprint []byte,
	allowed bool,
) error {
	return backend.accountsDB.Update(func(accountsConfig *config.AccountsConfig) error {
		keystoreConfig := accountsConfig.GetOrAddKeystore(rootFingerprint)
		keystoreConfig.BackupReminderAllowed = &allowed
		return nil
	})
}

// ExportLogs function copy and save log.txt file to help users provide it to support while troubleshooting.
func (backend *Backend) ExportLogs() error {
	name := fmt.Sprintf("%s-log.txt", time.Now().Format("2006-01-02-at-15-04-05"))
	exportsDir, err := utilConfig.ExportsDir()
	if err != nil {
		backend.log.WithError(err).Error("error exporting logs")
		return err
	}
	suggestedPath := filepath.Join(exportsDir, name)
	path := backend.Environment().GetSaveFilename(suggestedPath)
	if path == "" {
		return nil
	}
	backend.log.Infof("Export logs to %s.", path)

	exportFile, err := os.OpenFile(
		path,
		os.O_WRONLY|os.O_CREATE,
		utilConfig.PrivateFileMode,
	)
	if err != nil {
		backend.log.WithError(err).Error("error creating new log file")
		return err
	}
	if err := utilConfig.EnsurePrivateFile(path); err != nil {
		_ = exportFile.Close()
		backend.log.WithError(err).Error("error restricting log file permissions")
		return err
	}
	if err := exportFile.Truncate(0); err != nil {
		_ = exportFile.Close()
		backend.log.WithError(err).Error("error truncating log file")
		return err
	}
	logFilePath := filepath.Join(utilConfig.AppDir(), "log.txt")

	if err := logging.WriteCombinedLog(exportFile, logFilePath); err != nil {
		backend.log.WithError(err).Error("error copying existing logs to new file")
		_ = exportFile.Close()
		return err
	}
	if err := exportFile.Close(); err != nil {
		backend.log.WithError(err).Error("error closing new log file")
		return err
	}
	backend.log.Infof("Exported logs copied to %s.", path)

	if err := backend.Environment().SystemOpen(path); err != nil {
		if errp.Cause(err) == errp.ErrUserAbort {
			return nil
		}
		backend.log.WithError(err).Error("error opening log file")
		return err
	}
	return nil
}

// Bluetooth returns the backend's bluetooth instance.
func (backend *Backend) Bluetooth() *bluetooth.Bluetooth {
	return backend.bluetooth
}
