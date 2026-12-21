// SPDX-License-Identifier: Apache-2.0

package btc

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"os"
	"path"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/accounts"
	accountsTypes "github.com/BitBoxSwiss/bitbox-wallet-app/backend/accounts/types"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/addresses"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/blockchain"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/db/transactionsdb"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/maketx"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/transactions"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/types"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/coin"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/ltc"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/keystore"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/signing"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/util"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/errp"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/locker"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/observable"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/observable/action"
	"github.com/btcsuite/btcd/btcutil/v2"
	"github.com/btcsuite/btcd/btcutil/v2/hdkeychain"
	"github.com/btcsuite/btcd/chaincfg/v2"
	"github.com/btcsuite/btcd/wire/v2"
	"github.com/sirupsen/logrus"
)

const (
	// receiveAddressesLimit must be <= the receive scan gap limit, otherwise the outputs might not
	// be found.
	receiveAddressesLimit = 20

	// maxGapLimit limits the maximum gap limit that can be used. It is an arbitrary number with the
	// goal that the scanning will stop in a reasonable amount of time.
	maxGapLimit = 2000

	// mempoolSpaceMirror is Shift server that mirrors "https://mempool.space/api/v1/fees/recommended"
	// rest call.
	mempoolSpaceMirror = "https://fees1.shiftcrypto.io"
)

type subaccount struct {
	signingConfiguration *signing.Configuration
	receiveAddresses     *addresses.AddressChain
	changeAddresses      *addresses.AddressChain
}

type subaccounts []subaccount

func (sa subaccounts) signingConfigurations() signing.Configurations {
	result := signing.Configurations{}
	for _, subacc := range sa {
		result = append(result, subacc.signingConfiguration)
	}
	return result
}

// UsedAddressType indicates which chain an address belongs to in a unified account.
type UsedAddressType string

const (
	// UsedAddressTypeReceive identifies addresses from the receive chain.
	UsedAddressTypeReceive UsedAddressType = "receive"
	// UsedAddressTypeChange identifies addresses from the change chain.
	UsedAddressTypeChange UsedAddressType = "change"
)

// Account is a account whose addresses are derived from an xpub.
type Account struct {
	*accounts.BaseAccount

	coin *Coin
	// folder for this specific account. It is a subfolder of dbFolder. Full path.
	dbSubfolder    string
	db             transactions.DBInterface
	forceGapLimits *types.GapLimits
	notifier       accounts.Notifier

	// Once the account is initialized, this variable is only read.
	subaccounts subaccounts
	// How many addresses were synced already during the initial sync. This value is emitted as an
	// event when it changes. This counter can overshoot if an address is updated more than once
	// during initial sync (e.g. if there is a tx touching it). This should be rare and have no bad
	// consequence, as the counter is only used to display absolute progress in the frontend. If you
	// need an accurate count of addresses synced, this should probably be turned into a map (set)
	// instead.
	syncedAddressesCount uint32

	transactions transactions.Interface
	broadcasts   *transactions.BroadcastsAtStartup

	// if not nil, SendTx() will sign and send this transaction. Set by TxProposal().
	activeTxProposal     *maketx.TxProposal
	activeTxProposalLock locker.Locker

	// Access this only via getMinRelayFeeRate(). sat/kB.
	minRelayFeeRate     *btcutil.Amount
	minRelayFeeRateLock locker.Locker

	// true when initialized (Initialize() was called).
	initialized     bool
	initializedLock locker.Locker

	fatalError atomic.Bool

	closed bool

	log *logrus.Entry

	httpClient *http.Client

	// getAddressFromSameKeystore retrieves an address from any account on the same keystore as this one.
	getAddressFromSameKeystore func(coin.Code, addresses.AddressID) (*addresses.AccountAddress, error)
}

// NewAccount creates a new account.
//
// forceGaplimits: if not nil, these limits will be used and persisted for future use.
// getAddressFromSameKeystore: function to retrieve an address by address ID from any account on the
// same keystore.
func NewAccount(
	config *accounts.AccountConfig,
	coin *Coin,
	forceGapLimits *types.GapLimits,
	getAddressFromSameKeystore func(coin.Code, addresses.AddressID) (*addresses.AccountAddress, error),
	log *logrus.Entry,
	httpClient *http.Client,
) *Account {
	log = log.WithField("group", "btc").
		WithFields(logrus.Fields{"coin": coin.String(), "code": config.Code})
	log.Debug("Creating new account")

	account := &Account{
		BaseAccount:                accounts.NewBaseAccount(config, coin, log),
		coin:                       coin,
		dbSubfolder:                "", // set in Initialize()
		forceGapLimits:             forceGapLimits,
		getAddressFromSameKeystore: getAddressFromSameKeystore,
		log:                        log,
		httpClient:                 httpClient,
	}
	return account
}

// String returns a representation of the account for logging.
func (account *Account) String() string {
	return fmt.Sprintf("%s-%s", account.Coin().Code(), account.Config().Code)
}

// defaultGapLimits returns the default gap limits for this account.
func (account *Account) defaultGapLimits(signingConfiguration *signing.Configuration) types.GapLimits {
	limits := types.GapLimits{
		Receive: 20,
		Change:  6,
	}

	if signingConfiguration.ScriptType() == signing.ScriptTypeP2PKH {
		// Usually 6, but BWS uses 20, so for legacy accounts, we have to do that too.
		// We increase it a bit more as some users still had change buried a bit deeper.
		limits.Change = 25

		// Usually 20, but BWS used to not have any limit. We put it fairly high to cover most
		// outliers.
		limits.Receive = 60
		account.log.Warning("increased change gap limit to 20 and gap limit to 60 for BWS compatibility")
	}

	return limits
}

// gapLimits gets the gap limits as stored in the account configuration, and defaults to
// `defaultGapLimits()` if there is no configuration or the configuration limits are smaller than
// the default limits.
//
// The default gap limits can be different for each subaccount (e.g. legacy script type needs a
// higher gap limit), but if the gap limits are forced and stored (user wants higher gap limits),
// one set of gap limits is used for all subaccounts for simplicity.
func (account *Account) gapLimits(
	signingConfiguration *signing.Configuration) (types.GapLimits, error) {
	if account.forceGapLimits != nil {
		account.log.Infof(
			"persisting gap limits: receive=%d, change=%d",
			account.forceGapLimits.Receive,
			account.forceGapLimits.Change,
		)
		err := transactions.DBUpdate(account.db, func(dbTx transactions.DBTxInterface) error {
			return dbTx.PutGapLimits(*account.forceGapLimits)
		})
		if err != nil {
			return types.GapLimits{}, err
		}
	}

	defaultLimits := account.defaultGapLimits(signingConfiguration)

	return transactions.DBView(account.db, func(dbTx transactions.DBTxInterface) (types.GapLimits, error) {
		limits, err := dbTx.GapLimits()
		if err != nil {
			return types.GapLimits{}, err
		}
		if limits.Receive < defaultLimits.Receive {
			if account.forceGapLimits != nil { // log only when it's interesting
				account.log.Infof("receive gap limit increased to minimum of %d", defaultLimits.Receive)
			}
			limits.Receive = defaultLimits.Receive
		}
		if limits.Receive > maxGapLimit {
			if account.forceGapLimits != nil { // log only when it's interesting
				account.log.Infof("receive gap limit decreased to maximum of %d", maxGapLimit)
			}
			limits.Receive = maxGapLimit
		}
		if limits.Change < defaultLimits.Change {
			if account.forceGapLimits != nil { // log only when it's interesting
				account.log.Infof("change gap limit increased to minimum of %d", defaultLimits.Change)
			}
			limits.Change = defaultLimits.Change
		}
		if limits.Change > maxGapLimit {
			if account.forceGapLimits != nil { // log only when it's interesting
				account.log.Infof("change gap limit decreased to maximum of %d", maxGapLimit)
			}
			limits.Change = maxGapLimit
		}
		if receiveAddressesLimit > limits.Receive {
			panic("receive address limit must be smaller")
		}
		return limits, nil
	})
}

// getMinRelayFeeRate fetches the min relay fee from the server and returns it. The value is cached
// so that subsequent calls are instant. This is important as this function can be called many times
// in succession when validating tx proposals.
func (account *Account) getMinRelayFeeRate() (btcutil.Amount, error) {
	defer account.minRelayFeeRateLock.Lock()()
	cached := account.minRelayFeeRate
	if cached != nil {
		return *cached, nil
	}

	feeRate, err := account.coin.Blockchain().RelayFee()
	if err != nil {
		return 0, err
	}
	account.minRelayFeeRate = &feeRate
	account.log.Infof("min relay fee rate: %s", feeRate)
	return feeRate, nil
}

func (account *Account) isInitialized() bool {
	defer account.initializedLock.RLock()()
	return account.initialized
}

// Initialize initializes the account.
func (account *Account) Initialize() error {
	// Early returns that do not require a write-lock.
	if account.isClosed() {
		return errp.New("Initialize: account was closed, init only works once.")
	}
	if account.isInitialized() {
		return nil
	}

	defer account.initializedLock.Lock()()
	if account.closed {
		return errp.New("Initialize: account was closed, init only works once.")
	}
	if account.initialized {
		return nil
	}
	defer func() {
		if account.initialized {
			return
		}
		if account.transactions != nil {
			account.transactions.Close()
			account.transactions = nil
		}
		if account.db != nil {
			if closeErr := account.db.Close(); closeErr != nil {
				account.log.WithError(closeErr).Error("couldn't close db")
			}
			account.db = nil
		}
		account.subaccounts = nil
	}()

	signingConfigurations := account.Config().SigningConfigurations
	if len(signingConfigurations) == 0 {
		return errp.New("There must be a least one signing configuration")
	}
	account.notifier = account.Config().GetNotifier(signingConfigurations)

	accountIdentifier := fmt.Sprintf("account-%s", account.Config().Code)
	account.dbSubfolder = path.Join(account.Config().DBFolder, accountIdentifier)
	if err := os.MkdirAll(account.dbSubfolder, 0700); err != nil {
		return errp.WithStack(err)
	}

	dbName := fmt.Sprintf("%s.db", accountIdentifier)
	account.log.Debugf("Opening the database '%s' to persist the transactions.", dbName)
	db, err := transactionsdb.NewDB(path.Join(account.Config().DBFolder, dbName))
	if err != nil {
		return err
	}
	account.db = db
	account.broadcasts, err = transactions.LoadBroadcasts(db)
	if err != nil {
		return err
	}
	account.log.Debugf("Opened the database '%s' to persist the transactions.", dbName)

	onConnectionStatusChanged := func(err error) {
		if err != nil {
			account.log.WithError(err).Warn("Connection to blockchain backend lost")
			account.SetOffline(err)
		} else {
			// when we have previously been offline, the initial sync status is set back
			// as we need to synchronize with the new backend.
			account.ResetSynced()
			account.SetOffline(nil)
			account.minRelayFeeRate = nil
			account.log.Debug("Connection to blockchain backend established")
		}
	}
	if err := account.coin.Initialize(); err != nil {
		return err
	}
	account.SetOffline(account.coin.Blockchain().ConnectionError())
	theHeaders := account.coin.Headers()
	account.transactions = transactions.NewTransactions(
		account.coin.Net(), account.db, theHeaders, func() {
			if account.Synced() {
				account.Notify(observable.Event{Subject: string(accountsTypes.EventSyncDone), Action: action.Replace})
			} else {
				account.Notify(observable.Event{Subject: string(accountsTypes.EventSPVStatusChanged), Action: action.Reload})
			}
		},
		account.coin.Blockchain(), account.notifier, account.log)

	for _, signingConfiguration := range signingConfigurations {

		var subacc subaccount
		subacc.signingConfiguration = signingConfiguration
		gapLimits, err := account.gapLimits(signingConfiguration)
		if err != nil {
			return err
		}
		account.log.Infof("gap limits: receive=%d, change=%d", gapLimits.Receive, gapLimits.Change)

		subacc.receiveAddresses = addresses.NewAddressChain(
			signingConfiguration, account.coin.Net(), int(gapLimits.Receive), false, account.isAddressUsed, account.log)
		subacc.changeAddresses = addresses.NewAddressChain(
			signingConfiguration, account.coin.Net(), int(gapLimits.Change), true, account.isAddressUsed, account.log)

		account.subaccounts = append(account.subaccounts, subacc)
	}

	if err := account.BaseAccount.Initialize(accountIdentifier); err != nil {
		return err
	}
	account.coin.Blockchain().RegisterOnConnectionErrorChangedEvent(onConnectionStatusChanged)
	account.initialized = true
	go account.ensureAddresses()
	return nil
}

// XPubVersionForScriptType returns the xpub version bytes for the given coin and script type.
func XPubVersionForScriptType(coin *Coin, scriptType signing.ScriptType) [4]byte {
	switch coin.Net().Net {
	case chaincfg.MainNetParams.Net, ltc.MainNetParams.Net:
		versions := map[signing.ScriptType][4]byte{
			signing.ScriptTypeP2PKH:      {0x04, 0x88, 0xb2, 0x1e}, // xpub
			signing.ScriptTypeP2WPKHP2SH: {0x04, 0x9d, 0x7c, 0xb2}, // ypub
			signing.ScriptTypeP2WPKH:     {0x04, 0xb2, 0x47, 0x46}, // zpub
		}
		version, ok := versions[scriptType]
		if !ok {
			return versions[signing.ScriptTypeP2PKH]
		}
		return version
	case chaincfg.TestNet3Params.Net:
		return chaincfg.TestNet3Params.HDPublicKeyID
	case ltc.TestNet4Params.Net:
		return ltc.TestNet4Params.HDPublicKeyID
	default:
		return chaincfg.MainNetParams.HDPublicKeyID
	}
}

// Info returns account info, such as the signing configuration (xpubs). Returns nil if the account
// is not initialized.
func (account *Account) Info() *accounts.Info {
	if !account.isInitialized() {
		return nil
	}
	// The internal extended key representation always uses the same version bytes (prefix xpub). We
	// convert it here to the account-specific version (zpub, ypub, tpub, ...).
	isInsuredAccount := account.IsInsured()
	var signingConfigurations []*signing.Configuration
	for _, subacc := range account.subaccounts {
		scriptType := subacc.signingConfiguration.ScriptType()
		isNativeSegwit := scriptType == signing.ScriptTypeP2WPKH
		isWrappedSegwit := scriptType == signing.ScriptTypeP2WPKHP2SH
		if isWrappedSegwit {
			// We don't support wrapped segwit in receive flows anymore, we hide it in the account
			// info too.
			continue
		}
		// hiding legacy/taproot xpubs as an insured account should only receive on native segwit.
		if isInsuredAccount && !isNativeSegwit {
			continue
		}
		xpub := subacc.signingConfiguration.ExtendedPublicKey()
		if xpub.IsPrivate() {
			panic("xpub can't be private")
		}
		xpubCopy, err := hdkeychain.NewKeyFromString(xpub.String())
		if err != nil {
			panic(err)
		}
		xpubCopy.SetNet(
			&chaincfg.Params{
				HDPublicKeyID: XPubVersionForScriptType(
					account.coin, subacc.signingConfiguration.ScriptType()),
			},
		)
		signingConfiguration := signing.NewBitcoinConfiguration(
			subacc.signingConfiguration.ScriptType(),
			subacc.signingConfiguration.BitcoinSimple.KeyInfo.RootFingerprint,
			subacc.signingConfiguration.AbsoluteKeypath(),
			xpubCopy,
		)
		signingConfigurations = append(signingConfigurations, signingConfiguration)
	}
	return &accounts.Info{
		SigningConfigurations: signingConfigurations,
	}
}

// FatalError returns true if the account had a fatal error.
func (account *Account) FatalError() bool {
	return account.fatalError.Load()
}

// Close stops the account.
func (account *Account) Close() {
	defer account.initializedLock.Lock()()
	if account.closed {
		account.log.Debug("account aleady closed")
		return
	}
	account.BaseAccount.Close()
	account.log.Info("Closed account")
	// TODO: deregister from json RPC client. The client can be closed when no account uses
	// the client any longer.
	account.ResetSynced()
	if account.transactions != nil {
		account.transactions.Close()
	}

	if account.db != nil {
		if err := account.db.Close(); err != nil {
			account.log.WithError(err).Error("couldn't close db")
		}
		account.log.Info("Closed DB")
	}

	account.Notify(observable.Event{
		Subject: string(accountsTypes.EventStatusChanged),
		Action:  action.Reload,
		Object:  nil,
	})
	account.closed = true
}

func (account *Account) isClosed() bool {
	defer account.initializedLock.RLock()()
	return account.closed
}

// Notifier implements accounts.Interface.
func (account *Account) Notifier() accounts.Notifier {
	return account.notifier
}

// feeTargets fetches the available fees. For mainnet BTC it uses mempool.space estimation.
//
// For the other coins or in case mempool.space is not available it fallbacks on Bitcoin Core.
// The minimum relay fee is used as a last resource fallback in case also Bitcoin Core is
// unavailable.
func (account *Account) feeTargets() FeeTargets {
	// for mainnet BTC we fetch mempool.space fees, as they should be more reliable.
	var mempoolFees *accounts.MempoolSpaceFees
	if account.coin.Code() == coin.CodeBTC {
		mempoolFees = &accounts.MempoolSpaceFees{}
		_, err := util.APIGet(account.httpClient, mempoolSpaceMirror, "", 1000, mempoolFees)
		if err != nil {
			mempoolFees = nil
			account.log.WithError(err).Errorf("Fetching fees from %s failed", mempoolSpaceMirror)
		}
	}

	// feeTargets must be sorted by ascending priority.
	var feeTargets FeeTargets
	if mempoolFees != nil {
		feeTargets = FeeTargets{
			{blocks: 3, code: accounts.FeeTargetCodeMempoolHour},
			{blocks: 2, code: accounts.FeeTargetCodeMempoolHalfHour},
			{blocks: 1, code: accounts.FeeTargetCodeMempoolFastest},
		}
	} else {
		feeTargets = FeeTargets{
			{blocks: 24, code: accounts.FeeTargetCodeEconomy},
			{blocks: 12, code: accounts.FeeTargetCodeLow},
			{blocks: 6, code: accounts.FeeTargetCodeNormal},
			{blocks: 2, code: accounts.FeeTargetCodeHigh},
		}
	}

	var minRelayFeeRate *btcutil.Amount
	if minRelayFeeRateVal, err := account.getMinRelayFeeRate(); err == nil {
		minRelayFeeRate = &minRelayFeeRateVal
	}

	wg := sync.WaitGroup{}
	for _, feeTarget := range feeTargets {
		wg.Go(func() {
			var feeRatePerKb btcutil.Amount

			if mempoolFees != nil {
				feeRatePerKb = mempoolFees.GetFeeRate(feeTarget.code)
			} else {
				// If mempool.space fees are not available, we fallback on Bitcoin Core estimation.
				// If even that one is not available, we just offer the min relay fee.
				estimatedFeeRatePerKb, err := account.coin.Blockchain().EstimateFee(feeTarget.blocks)
				if err != nil {
					if account.coin.Code() != coin.CodeTLTC {
						account.log.WithField("fee-target", feeTarget.blocks).
							Warning("Fee could not be estimated. Taking the minimum relay fee instead")
					}
					if minRelayFeeRate == nil {
						account.log.WithField("fee-target", feeTarget.blocks).
							Warning("Minimum relay fee could not be determined")
						return
					}
					feeRatePerKb = *minRelayFeeRate
				} else {
					feeRatePerKb = estimatedFeeRatePerKb
				}
			}
			// If the minrelayfee is available the estimated fee rate is smaller than the minrelayfee,
			// we use the minrelayfee instead. If the minrelayfee is unknown, we leave the fee
			// estimation as is, hoping it will be enough for a transaction to get relayed.
			if minRelayFeeRate != nil && feeRatePerKb < *minRelayFeeRate {
				feeRatePerKb = *minRelayFeeRate
			}
			feeTarget.feeRatePerKb = &feeRatePerKb
			account.log.WithFields(logrus.Fields{"blocks": feeTarget.blocks,
				"fee-rate-per-kb": feeRatePerKb}).Debug("Fee estimate per kb")
		})
	}
	wg.Wait()
	return feeTargets
}

// FeeTargets returns the fee targets and the default fee target.
func (account *Account) FeeTargets() ([]accounts.FeeTarget, accounts.FeeTargetCode) {
	// Return only fee targets with a valid fee rate (drop if fee could not be estimated).
	fetchedFeeTargets := account.feeTargets()
	feeTargets := []accounts.FeeTarget{}
	defaultFee := accounts.FeeTargetCodeCustom

	for _, feeTarget := range fetchedFeeTargets {
		if feeTarget.feeRatePerKb == nil {
			continue
		}

		switch feeTarget.code {
		case accounts.DefaultFeeTarget:
			fallthrough
		case accounts.DefaultMempoolFeeTarget:
			defaultFee = feeTarget.code
		}
		feeTargets = append(feeTargets, feeTarget)
	}
	// If the default fee level was dropped, use the cheapest.
	// If no fee targets are available, use custom (the user can manually enter a fee rate).
	if defaultFee == accounts.FeeTargetCodeCustom {
		if len(feeTargets) != 0 {
			defaultFee = feeTargets[0].Code()
		}
	}
	return feeTargets, defaultFee
}

// Balance implements the interface.
func (account *Account) Balance() (*accounts.Balance, error) {
	if account.fatalError.Load() {
		return nil, errp.New("can't call Balance() after a fatal error")
	}
	if !account.Synced() {
		return nil, accounts.ErrSyncInProgress
	}
	balance, err := account.transactions.Balance()
	if err != nil {
		return nil, err
	}
	return balance, nil
}

func (account *Account) addressSynced(address *addresses.AccountAddress) {
	if err := account.broadcasts.AddressSynced(account.db, address.PubkeyScriptHashHex()); err != nil {
		account.reportFatalSyncError(err, "reconciling broadcast transactions")
		return
	}
	if !account.Synced() {
		synced := atomic.AddUint32(&account.syncedAddressesCount, 1)
		account.Notify(observable.Event{
			Subject: string(accountsTypes.EventSyncedAddressesCount),
			Action:  action.Replace,
			Object:  synced,
		})
	}
}

func (account *Account) getAddressHistory(address *addresses.AccountAddress) (blockchain.TxHistory, error) {
	return transactions.DBView(account.db, func(dbTx transactions.DBTxInterface) (blockchain.TxHistory, error) {
		return dbTx.AddressHistory(address.PubkeyScriptHashHex())
	})
}

func (account *Account) isAddressUsed(address *addresses.AccountAddress) (bool, error) {
	history, err := account.getAddressHistory(address)
	if err != nil {
		return false, err
	}
	return len(history) > 0, nil
}

// reportFatalSyncError marks the account as being in a fatal sync error state, emits a reload
// event for the UI, and logs the error. If the account was already closed, it only logs and
// returns.
func (account *Account) reportFatalSyncError(err error, msg string) {
	if account.isClosed() {
		account.log.WithError(err).Error("stopping sync because account was closed")
		return
	}
	account.log.WithError(err).Error(msg)
	account.fatalError.Store(true)
	account.Notify(observable.Event{
		Subject: string(accountsTypes.EventStatusChanged),
		Action:  action.Reload,
		Object:  nil,
	})
}

// onAddressStatus is called when the status (tx history) of an address might have changed. It is
// called when the address is initialized, and when the backend notifies us of changes to it. If
// there was indeed change, the tx history is downloaded and processed.
func (account *Account) onAddressStatus(address *addresses.AccountAddress, status string) {
	if account.isClosed() {
		account.log.Debug("Ignoring result of ScriptHashSubscribe after the account was closed")
		return
	}
	addressHistory, err := account.getAddressHistory(address)
	if err != nil {
		account.reportFatalSyncError(err, "getAddressHistory failed")
		return
	}
	if status == addressHistory.Status() {
		account.addressSynced(address)
		// Address didn't change.  Note: there is a potential race condition where to concurrent
		// onAddressStatus calls with the same `status` can pass this check and continue below, but
		// that only leads to too much work (downloading the history again), not an invalid state.
		return
	}

	account.log.Debug("Address status changed, fetching history.")

	defer account.Synchronizer.IncRequestsCounter()()
	history, err := account.coin.Blockchain().ScriptHashGetHistory(address.PubkeyScriptHashHex())
	if err != nil {
		// We are not closing client.blockchain here, as it is reused per coin with
		// different accounts.
		account.reportFatalSyncError(err, "ScriptHashGetHistory failed")
		return
	}
	// Safe some work in case account was closed in the meantime.
	if account.isClosed() {
		account.log.Debug("Ignoring result of ScriptHashGetHistory after the account was closed")
		return
	}

	if err := account.transactions.UpdateAddressHistory(address.PubkeyScriptHashHex(), history); err != nil {
		account.reportFatalSyncError(err, "UpdateAddressHistory failed")
		return
	}
	account.addressSynced(address)
	account.ensureAddresses()
}

// ensureAddresses is the entry point of syncing up the account. It extends the receive and change
// address chains to discover all funds, with respect to the gap limit. In the end, there are
// `gapLimit` unused addresses in the tail. It is also called whenever the status (tx history) of
// changes, to keep the gapLimit tail.
func (account *Account) ensureAddresses() {
	defer account.Synchronizer.IncRequestsCounter()()

	syncSequence := func(addressChain *addresses.AddressChain) {
		for {
			newAddresses, err := addressChain.EnsureAddresses()
			if err != nil {
				account.reportFatalSyncError(err, "EnsureAddresses failed")
				return
			}
			if len(newAddresses) == 0 {
				break
			}
			for _, address := range newAddresses {
				account.subscribeAddress(address)
			}
		}
	}
	for _, subacc := range account.subaccounts {
		syncSequence(subacc.receiveAddresses)
		syncSequence(subacc.changeAddresses)
	}
}

func (account *Account) subscribeAddress(address *addresses.AccountAddress) {
	account.coin.Blockchain().ScriptHashSubscribe(
		account.Synchronizer.IncRequestsCounter,
		address.PubkeyScriptHashHex(),
		func(status string) {
			go account.onAddressStatus(address, status)
		},
	)
}

// Transactions implements accounts.Interface.
func (account *Account) Transactions() (accounts.OrderedTransactions, error) {
	if !account.isInitialized() {
		return nil, errp.New("account not initialized")
	}
	if account.fatalError.Load() {
		return nil, errp.New("can't call Transactions() after a fatal error")
	}
	if !account.Synced() {
		return nil, accounts.ErrSyncInProgress
	}
	return account.transactions.Transactions(account.IsChange)
}

// GetUnusedReceiveAddresses returns a number of unused addresses. Returns nil if the account is not initialized.
func (account *Account) GetUnusedReceiveAddresses() ([]accounts.AddressList, error) {
	if !account.isInitialized() {
		return nil, errp.New("uninitialized")
	}
	if !account.Synced() {
		return nil, accounts.ErrSyncInProgress
	}
	account.log.Debug("Get unused receive address")
	var addresses []accounts.AddressList
	for _, subacc := range account.subaccounts {
		scriptType := subacc.signingConfiguration.ScriptType()
		if scriptType == signing.ScriptTypeP2WPKHP2SH {
			// We don't support wrapped segwit in receive flows anymore.
			continue
		}
		if account.IsInsured() && scriptType != signing.ScriptTypeP2WPKH {
			// Insured accounts can only receive on native segwit
			continue
		}

		var addressList accounts.AddressList
		addressList.ScriptType = &scriptType
		unusedAddresses, err := subacc.receiveAddresses.GetUnused()
		if err != nil {
			return nil, err
		}
		for idx, address := range unusedAddresses {
			if idx >= receiveAddressesLimit {
				// Limit to gap limit for receive addresses, even if the actual limit is higher when
				// scanning.
				break
			}
			addressList.Addresses = append(addressList.Addresses, address)
		}
		addresses = append(addresses, addressList)
	}
	return addresses, nil
}

// UsedAddress holds information about a used wallet address.
type UsedAddress struct {
	Address     string
	AddressID   string
	AddressType UsedAddressType
	CanSignMsg  bool
	LastUsed    *time.Time
}

func (account *Account) canSignMessageForUsedAddress(scriptType signing.ScriptType) bool {
	switch account.coin.Code() {
	case coin.CodeBTC, coin.CodeTBTC, coin.CodeRBTC:
		return scriptType == signing.ScriptTypeP2WPKH || scriptType == signing.ScriptTypeP2WPKHP2SH
	default:
		return false
	}
}

func (account *Account) lookupAddressByID(
	addressID addresses.AddressID,
) (*addresses.AccountAddress, UsedAddressType) {
	for _, subacc := range account.subaccounts {
		if addr := subacc.receiveAddresses.LookupByAddressID(addressID); addr != nil {
			return addr, UsedAddressTypeReceive
		}
		if addr := subacc.changeAddresses.LookupByAddressID(addressID); addr != nil {
			return addr, UsedAddressTypeChange
		}
	}
	return nil, ""
}

// HasSPVFailures reports rejected proofs that still refer to the current chain.
func (account *Account) HasSPVFailures() (bool, error) {
	defer account.initializedLock.RLock()()
	if !account.initialized || account.closed {
		return false, nil
	}
	return transactions.DBView(account.db, func(db transactions.DBTxInterface) (bool, error) {
		hashes, err := db.UnverifiedTransactions()
		if err != nil {
			return false, err
		}
		for _, hash := range hashes {
			info, err := db.TxInfo(hash)
			if err != nil {
				return false, err
			}
			if info.Inclusion == nil || !info.Inclusion.Failed {
				continue
			}
			conf, err := info.Confirmation(account.coin.Headers())
			if err != nil {
				return false, err
			}
			if conf.Status == accounts.SPVFailed {
				return true, nil
			}
		}
		return false, nil
	})
}

// GetUsedAddresses returns all used wallet addresses from confirmed transaction history.
// Returns addresses sorted by most recently used first.
func (account *Account) GetUsedAddresses() ([]UsedAddress, error) {
	if !account.isInitialized() {
		return nil, errp.New("uninitialized")
	}
	if account.fatalError.Load() {
		return nil, errp.New("can't call GetUsedAddresses() after a fatal error")
	}
	if !account.Synced() {
		return nil, accounts.ErrSyncInProgress
	}

	type sortableUsedAddress struct {
		addr           UsedAddress
		lastUsedHeight int
	}
	usedAddressesByID := make(map[addresses.AddressID]*sortableUsedAddress)

	_, err := transactions.DBView(account.db, func(dbTx transactions.DBTxInterface) (struct{}, error) {
		txHashes, err := dbTx.Transactions()
		if err != nil {
			return struct{}{}, err
		}

		for _, txHash := range txHashes {
			txInfo, err := dbTx.TxInfo(txHash)
			if err != nil {
				return struct{}{}, err
			}
			if txInfo.Tx == nil {
				continue
			}
			confirmation, err := txInfo.Confirmation(account.coin.Headers())
			if err != nil {
				return struct{}{}, err
			}
			if confirmation.Height <= 0 {
				continue
			}

			scripts, err := txInfo.AddressScripts(dbTx)
			if err != nil {
				return struct{}{}, err
			}
			for scriptHashHex := range scripts {
				addressID := addresses.AddressID(scriptHashHex)
				addr, addressType := account.lookupAddressByID(addressID)
				if addr == nil {
					continue
				}
				if _, exists := usedAddressesByID[addressID]; !exists {
					usedAddressesByID[addressID] = &sortableUsedAddress{
						addr: UsedAddress{
							Address:     addr.EncodeForHumans(),
							AddressID:   addr.ID(),
							AddressType: addressType,
							CanSignMsg:  account.canSignMessageForUsedAddress(addr.AccountConfiguration.ScriptType()),
						},
					}
				}
				info := usedAddressesByID[addressID]

				if confirmation.Timestamp != nil &&
					(info.addr.LastUsed == nil || confirmation.Timestamp.After(*info.addr.LastUsed)) {
					copyTimestamp := *confirmation.Timestamp
					info.addr.LastUsed = &copyTimestamp
				}
				if confirmation.Height > info.lastUsedHeight {
					info.lastUsedHeight = confirmation.Height
				}
			}
		}

		return struct{}{}, nil
	})
	if err != nil {
		return nil, err
	}

	sortableList := make([]sortableUsedAddress, 0, len(usedAddressesByID))
	for _, info := range usedAddressesByID {
		sortableList = append(sortableList, *info)
	}

	// Sort by timestamp first, then by block height as fallback.
	sort.Slice(sortableList, func(i, j int) bool {
		left, right := sortableList[i], sortableList[j]
		switch {
		case left.addr.LastUsed != nil && right.addr.LastUsed != nil:
			if !left.addr.LastUsed.Equal(*right.addr.LastUsed) {
				return left.addr.LastUsed.After(*right.addr.LastUsed)
			}
		case left.addr.LastUsed != nil:
			return true
		case right.addr.LastUsed != nil:
			return false
		}
		if left.lastUsedHeight != right.lastUsedHeight {
			return left.lastUsedHeight > right.lastUsedHeight
		}
		return left.addr.AddressID < right.addr.AddressID
	})

	result := make([]UsedAddress, len(sortableList))
	for i, s := range sortableList {
		result[i] = s.addr
	}

	return result, nil
}

// VerifyAddress verifies a wallet address on a keystore. Returns false, nil if no secure output
// exists.
func (account *Account) VerifyAddress(addressID string) (bool, error) {
	if !account.isInitialized() {
		return false, errp.New("account must be initialized")
	}
	if !account.Synced() {
		return false, accounts.ErrSyncInProgress
	}

	keystore, err := account.Config().ConnectKeystore()
	if err != nil {
		return false, err
	}

	address, addressType := account.lookupAddressByID(addresses.AddressID(addressID))
	if address == nil || addressType != UsedAddressTypeReceive {
		return false, errp.New("unknown address not found")
	}
	canVerifyAddress, _, err := keystore.CanVerifyAddress(account.Coin())
	if err != nil {
		return false, err
	}
	if canVerifyAddress {
		return true, keystore.VerifyAddressBTC(
			address.AccountConfiguration,
			address.Derivation,
			account.Coin())
	}
	return false, nil
}

// CanVerifyAddresses wraps Keystores().CanVerifyAddresses(), see that function for documentation.
func (account *Account) CanVerifyAddresses() (bool, bool, error) {
	keystore, err := account.Config().ConnectKeystore()
	if err != nil {
		return false, false, err
	}
	return keystore.CanVerifyAddress(account.Coin())
}

// addressOutputsSum holds the address and sum of outputs for that address.
type addressOutputsSum struct {
	address string
	sum     int64
}

// sortByAddresses sorts the outputs by grouping them based on their addresses and then sorting each group
// from outputs with the biggest amounts to those with the lowest amounts.
func sortByAddresses(result []*SpendableOutput) []*SpendableOutput {
	// Create a map to store outputs grouped by address
	grouped := make(map[string][]*SpendableOutput)

	// Group outputs by address
	for _, output := range result {
		grouped[output.Address.String()] = append(grouped[output.Address.String()], output)
	}

	// Create a slice to store the sums of outputs and addresses
	sums := make([]addressOutputsSum, 0, len(grouped))

	// Calculate sums of values for each group and store in the sums slice
	for address, outputs := range grouped {
		var sum int64
		for _, output := range outputs {
			sum += output.TxOut.Value
		}
		sums = append(sums, addressOutputsSum{
			address: address,
			sum:     sum,
		})
	}

	// Sort the sums slice by the sum of values in descending order
	sort.Slice(sums, func(i, j int) bool {
		return sums[i].sum > sums[j].sum
	})

	// Create a new result grouped by addresses, sort them by value
	newResult := make([]*SpendableOutput, 0, len(result))
	for _, s := range sums {
		outputs := grouped[s.address]
		sort.Slice(outputs, func(i, j int) bool {
			return outputs[i].TxOut.Value > outputs[j].TxOut.Value
		})
		newResult = append(newResult, outputs...)
	}

	return newResult
}

// SpendableOutput is an unspent coin.
type SpendableOutput struct {
	*transactions.SpendableOutput
	OutPoint wire.OutPoint
	Address  *addresses.AccountAddress
	IsChange bool
}

func (account *Account) makeSpendableOutputs(
	utxos map[wire.OutPoint]*transactions.SpendableOutput,
) []*SpendableOutput {
	result := make([]*SpendableOutput, 0, len(utxos))
	for outPoint, txOut := range utxos {
		addressID := addresses.NewAddressID(txOut.TxOut.PkScript)
		result = append(
			result,
			&SpendableOutput{
				OutPoint:        outPoint,
				SpendableOutput: txOut,
				Address:         account.AddressByID(addressID),
				IsChange:        account.IsChange(addressID),
			})
	}
	return sortByAddresses(result)
}

// SpendableOutputs returns the utxo set, sorted by the value descending.
func (account *Account) SpendableOutputs() ([]*SpendableOutput, error) {
	if !account.Synced() {
		return nil, accounts.ErrSyncInProgress
	}
	utxos, err := account.transactions.SpendableOutputs()
	if err != nil {
		return nil, err
	}
	return account.makeSpendableOutputs(utxos), nil
}

// ReusedAddressesForOutputs returns the subset of the provided outputs whose addresses are reused
// across all indexed wallet outputs.
func (account *Account) ReusedAddressesForOutputs(
	outputs []*SpendableOutput,
) (map[addresses.AddressID]struct{}, error) {
	if !account.Synced() {
		return nil, accounts.ErrSyncInProgress
	}
	candidateAddresses := make(map[addresses.AddressID]struct{}, len(outputs))
	for _, output := range outputs {
		candidateAddresses[addresses.NewAddressID(output.TxOut.PkScript)] = struct{}{}
	}
	if len(candidateAddresses) == 0 {
		return map[addresses.AddressID]struct{}{}, nil
	}
	return transactions.DBView(account.db, func(dbTx transactions.DBTxInterface) (map[addresses.AddressID]struct{}, error) {
		indexedOutputs, err := dbTx.Outputs()
		if err != nil {
			return nil, err
		}
		return reusedAddresses(candidateAddresses, indexedOutputs), nil
	})
}

// reusedAddresses returns the subset of candidateAddresses that appear more than once in
// indexedOutputs. candidateAddresses is the set of addresses we care about, typically derived from
// the current spendable outputs; indexedOutputs is the full set of wallet outputs stored in the DB,
// including already spent siblings.
func reusedAddresses(
	candidateAddresses map[addresses.AddressID]struct{},
	indexedOutputs map[wire.OutPoint]*wire.TxOut,
) map[addresses.AddressID]struct{} {
	addressCounts := make(map[addresses.AddressID]int, len(candidateAddresses))
	for _, txOut := range indexedOutputs {
		addressID := addresses.NewAddressID(txOut.PkScript)
		if _, ok := candidateAddresses[addressID]; !ok {
			continue
		}
		addressCounts[addressID]++
	}
	result := map[addresses.AddressID]struct{}{}
	for addressID, count := range addressCounts {
		if count > 1 {
			result[addressID] = struct{}{}
		}
	}
	return result
}

// VerifyExtendedPublicKey verifies an account's public key. Returns false, nil if no secure output
// exists.
//
// signingConfigIndex refers to the subaccount / signing config.
func (account *Account) VerifyExtendedPublicKey(signingConfigIndex int) (bool, error) {
	if !account.isInitialized() {
		return false, errp.New("account not initialized")
	}

	keystore, err := account.Config().ConnectKeystore()
	if err != nil {
		return false, err
	}

	if keystore.CanVerifyExtendedPublicKey() {
		return true, keystore.VerifyExtendedPublicKey(
			account.Coin(),
			account.subaccounts[signingConfigIndex].signingConfiguration,
		)
	}
	return false, nil
}

// IsChange returns true if there is an address corresponding to the provided address ID in our
// accounts change address chain. It returns false if no address can be found.
func (account *Account) IsChange(addressID addresses.AddressID) bool {
	_, addressType := account.lookupAddressByID(addressID)
	return addressType == UsedAddressTypeChange
}

func getSignMessageKeystore(account accounts.Interface) (keystore.Keystore, error) {
	ks, err := account.Config().ConnectKeystore()
	if err != nil {
		return nil, err
	}
	if !ks.CanSignMessage(account.Coin().Code()) {
		return nil, errp.Newf("The connected device or keystore cannot sign messages for %s",
			account.Coin().Code())
	}
	return ks, nil
}

// classifySigningError normalizes keystore/device signing errors into errp.ErrorCode values so that
// handlers can map them mechanically to response error codes without business logic.
func classifySigningError(err error) error {
	if errp.Cause(err) == keystore.ErrSigningAborted || errp.Cause(err) == errp.ErrUserAbort {
		return errp.ErrUserAbort
	}
	return err
}

func signBTCMessageWithAddress(
	ks keystore.Keystore,
	account accounts.Interface,
	message string,
	address accounts.Address,
	scriptType signing.ScriptType,
) (string, string, error) {
	sig, err := ks.SignBTCMessage(
		[]byte(message),
		address.AbsoluteKeypath(),
		scriptType,
		account.Coin().Code(),
	)
	if err != nil {
		return "", "", classifySigningError(err)
	}
	return address.EncodeForHumans(), base64.StdEncoding.EncodeToString(sig), nil
}

// SignBTCMessageUnusedAddress returns an unused address and makes the user sign a message to prove ownership.
// Input params:
//
//	`account` is the account from which the address is derived.
//	`message` is the message that will be signed by the user with the private key linked to the address.
//	`format` is the script type that should be used in the address derivation.
//		If format is empty, native segwit type is used as a fallback.
//
// Returned values:
//
//	#1: is the first unused address corresponding to the account and the script type identified by the input values.
//	#2: base64 encoding of the message signature, obtained using the private key linked to the address.
//	#3: is an optional error that could be generated during the execution of the function.
func SignBTCMessageUnusedAddress(account *Account, message string, scriptType signing.ScriptType) (string, string, error) {
	ks, err := getSignMessageKeystore(account)
	if err != nil {
		return "", "", err
	}

	// Use the format hint to get a compatible address
	if len(scriptType) == 0 {
		scriptType = signing.ScriptTypeP2WPKH
	}
	signingConfigIdx := account.Config().SigningConfigurations.FindScriptType(scriptType)
	if signingConfigIdx == -1 {
		err := errp.Newf("Unsupported format: %s", scriptType)
		return "", "", err
	}
	unused, err := account.GetUnusedReceiveAddresses()
	if err != nil {
		return "", "", err
	}
	addressList := accounts.FindAddressListByScriptType(unused, scriptType)
	if addressList == nil || len(addressList.Addresses) == 0 {
		return "", "", errp.Newf("Unsupported format: %s", scriptType)
	}
	addr := addressList.Addresses[0]

	return signBTCMessageWithAddress(
		ks,
		account,
		message,
		addr,
		scriptType,
	)
}

// SignBTCMessageForAddress signs a message with a specific address identified by addressID.
// Input params:
//
//	`addressID` identifies the address to sign with.
//	`message` is the message that will be signed by the user with the private key linked to the address.
//
// Returned values:
//
//	#1: is the address that was used for signing.
//	#2: base64 encoding of the message signature, obtained using the private key linked to the address.
//	#3: is an optional error that could be generated during the execution of the function.
func (account *Account) SignBTCMessageForAddress(addressID string, message string) (string, string, error) {
	if !account.isInitialized() {
		return "", "", errp.New("account must be initialized")
	}
	if !account.Synced() {
		return "", "", accounts.ErrSyncInProgress
	}

	if len(addressID) == 0 {
		return "", "", errp.New("addressID cannot be empty")
	}

	if len(message) == 0 {
		return "", "", errp.New("message cannot be empty")
	}

	ks, err := getSignMessageKeystore(account)
	if err != nil {
		return "", "", err
	}

	// Find the address by ID across all subaccounts.
	address, _ := account.lookupAddressByID(blockchain.ScriptHashHex(addressID))

	if address == nil {
		return "", "", errp.New("address not found")
	}
	return signBTCMessageWithAddress(
		ks,
		account,
		message,
		address,
		address.AccountConfiguration.ScriptType(),
	)
}
