// SPDX-License-Identifier: Apache-2.0

package accounts

import (
	"encoding/csv"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/accounts/notes"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/accounts/types"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/synchronizer"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/coin"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/keystore"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/rates"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/signing"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/config"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/errp"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/observable"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/observable/action"
	"github.com/sirupsen/logrus"
)

const (
	// ErrSyncInProgress is returned when the initial account sync is still in progress.
	ErrSyncInProgress errp.ErrorCode = "syncInProgress"
	// ErrTransactionVerificationIncomplete prevents exporting a partial transaction history.
	ErrTransactionVerificationIncomplete errp.ErrorCode = "transactionVerificationIncomplete"
)

// AccountConfig holds account configuration.
type AccountConfig struct {
	// Code and SigningConfigurations are immutable construction data.
	Code                  types.Code
	SigningConfigurations signing.Configurations

	DBFolder string
	// SkipInitialSync suppresses the ETH init-time per-account update when a batch sync will
	// refresh the account right after loading.
	SkipInitialSync bool
	// NotesFolder is the folder where the transaction notes are stored. Full path.
	NotesFolder     string
	ConnectKeystore func() (keystore.Keystore, error)
	RateUpdater     *rates.RateUpdater
	// Returns the currency selected by the user in app settings.
	GetMainCurrency func() string
	GetNotifier     func(signing.Configurations) Notifier
	GetSaveFilename func(suggestedFilename string) string
	// IsInsured resolves mutable insurance metadata from persisted account data.
	IsInsured func() bool
	// Opens a file in a default application. The filename is not checked.
	UnsafeSystemOpen func(filename string) error
}

// BaseAccount is an account struct with common functionality to all coin accounts.
type BaseAccount struct {
	observable.Implementation
	Synchronizer *synchronizer.Synchronizer

	config *AccountConfig

	coin coin.Coin

	// synced indicates whether the account has loaded and finished the initial sync of the
	// addresses.
	synced  atomic.Bool
	offline atomic.Pointer[error]

	// notes handles transaction notes.
	notes *notes.Notes

	log *logrus.Entry
}

// NewBaseAccount creates a new Account instance.
func NewBaseAccount(config *AccountConfig, coin coin.Coin, log *logrus.Entry) *BaseAccount {
	account := &BaseAccount{
		config: config,
		coin:   coin,
		log:    log,
	}
	account.Synchronizer = synchronizer.NewSynchronizer(
		func() {
			if account.synced.CompareAndSwap(false, true) {
				account.Notify(observable.Event{
					Subject: string(types.EventStatusChanged),
					Action:  action.Reload,
					Object:  nil,
				})
			}
			account.notifySyncDone()
		},
		log,
	)
	return account
}

// Config implements Interface.
func (account *BaseAccount) Config() *AccountConfig {
	return account.config
}

// IsInsured returns the current persisted insurance state.
func (account *BaseAccount) IsInsured() bool {
	return account.config.IsInsured != nil && account.config.IsInsured()
}

// Coin implements accounts.Interface.
func (account *BaseAccount) Coin() coin.Coin {
	return account.coin
}

// Synced implements Interface.
func (account *BaseAccount) Synced() bool {
	return account.synced.Load()
}

// Close stops the account.
func (account *BaseAccount) Close() {
	account.synced.Store(false)
}

// ResetSynced sets synced to false.
func (account *BaseAccount) ResetSynced() {
	account.synced.Store(false)
}

// Offline implements Interface.
func (account *BaseAccount) Offline() error {
	errorPtr := account.offline.Load()
	if errorPtr == nil {
		return nil
	}
	return *errorPtr
}

// SetOffline sets the account offline status and emits the EventStatusChanged() if the status
// changed.
func (account *BaseAccount) SetOffline(offline error) {
	account.offline.Store(&offline)
	account.Notify(observable.Event{
		Subject: string(types.EventStatusChanged),
		Action:  action.Reload,
		Object:  nil,
	})
}

// Initialize initializes the account. `accountIdentifier` is used as part of the filename of
// account databases.
func (account *BaseAccount) Initialize(accountIdentifier string) error {
	txNotes, err := notes.LoadNotes(path.Join(
		account.config.NotesFolder,
		fmt.Sprintf("%s.json", accountIdentifier),
	))
	if err != nil {
		return err
	}
	account.notes = txNotes

	if err := account.migrateLegacyNotes(); err != nil {
		return err
	}

	// An account syncdone event is generated when new rates are available. This allows the frontend
	// to reload the relevant data.
	if account.config.RateUpdater != nil {
		account.config.RateUpdater.Observe(func(e observable.Event) {
			if e.Subject == rates.RatesEventSubject {
				account.notifySyncDone()
			}
		})
	}

	return nil
}

// Notes returns the notes instance of this account.
func (account *BaseAccount) Notes() *notes.Notes {
	return account.notes
}

// Migrate legacy notes (notes stored in files based on obsolete account identifiers). Account
// identifiers changed from v4.27.0 to v4.28.0.
func (account *BaseAccount) migrateLegacyNotes() error {
	signingConfigurations := account.Config().SigningConfigurations
	if len(signingConfigurations) == 0 {
		return nil
	}
	accountNumber, err := signingConfigurations[0].AccountNumber()
	if err != nil {
		return nil
	}
	if accountNumber != 0 {
		// Up to v4.27.0, we only had one account per coin.
		return nil
	}

	legacyConfigurations := signing.ConvertToLegacyConfigurations(signingConfigurations)
	var legacyAccountIdentifiers []string
	switch account.coin.Code() {
	case coin.CodeBTC, coin.CodeTBTC, coin.CodeLTC, coin.CodeTLTC:
		legacyAccountIdentifiers = []string{fmt.Sprintf("account-%s-%s", legacyConfigurations.Hash(), account.coin.Code())}
		// Also consider split accounts:
		for _, cfg := range signingConfigurations {
			legacyConfigurations := signing.ConvertToLegacyConfigurations(signing.Configurations{cfg})
			legacyAccountIdentifier := fmt.Sprintf("account-%s-%s-%s", legacyConfigurations.Hash(), account.coin.Code(), cfg.ScriptType())
			legacyAccountIdentifiers = append(
				legacyAccountIdentifiers,
				legacyAccountIdentifier,
			)
		}
	default:
		legacyAccountIdentifiers = []string{
			fmt.Sprintf("account-%s-%s", legacyConfigurations[0].Hash(), account.coin.Code()),
		}
	}
	for _, identifier := range legacyAccountIdentifiers {
		notesFile := path.Join(account.config.NotesFolder, fmt.Sprintf("%s.json", identifier))
		if _, err := os.Stat(notesFile); os.IsNotExist(err) {
			continue // skip nonexistent legacy notes file
		}

		legacyNotes, err := notes.LoadNotes(path.Join(
			account.config.NotesFolder,
			fmt.Sprintf("%s.json", identifier),
		))
		if err != nil {
			return err
		}
		if err := account.notes.MergeLegacy(legacyNotes); err != nil {
			return err
		}
		_ = os.Remove(notesFile)
	}
	return nil
}

// SetTxNote implements accounts.Account.
func (account *BaseAccount) SetTxNote(txID string, note string) error {
	changed, err := account.notes.SetTxNote(txID, note)
	if err != nil {
		return err
	}
	if changed {
		account.Notify(observable.Event{
			Subject: string(types.EventTransactionsChanged),
			Action:  action.Reload,
			Object:  nil,
		})
	}
	return nil
}

// TxNote fetches a note for a transaction. Returns the empty string if no note was found.
func (account *BaseAccount) TxNote(txID string) string {
	return account.notes.TxNote(txID)
}

// ExportCSV checks the history before asking for a destination or modifying a file.
func (account *BaseAccount) ExportCSV(transactions OrderedTransactions) error {
	if transactions.VerificationIncomplete() {
		return errp.WithStack(ErrTransactionVerificationIncomplete)
	}
	exportsDir, err := config.ExportsDir()
	if err != nil {
		return err
	}
	name := fmt.Sprintf("%s-%s-export.csv", time.Now().Format("2006-01-02-at-15-04-05"), account.config.Code)
	filename := account.config.GetSaveFilename(filepath.Join(exportsDir, name))
	if filename == "" {
		return errp.ErrUserAbort
	}
	account.log.Infof("Export transactions to %s.", filename)
	file, err := os.OpenFile(filename, os.O_WRONLY|os.O_CREATE, config.PrivateFileMode)
	if err != nil {
		return err
	}
	if err := config.EnsurePrivateFile(filename); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Truncate(0); err != nil {
		_ = file.Close()
		return err
	}
	if err := account.writeCSV(file, transactions); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return account.config.UnsafeSystemOpen(filename)
}

func (account *BaseAccount) writeCSV(w io.Writer, transactions OrderedTransactions) error {
	writer := csv.NewWriter(w)
	err := writer.Write([]string{
		"Time",
		"Type",
		"Amount",
		"Unit",
		"Fee",
		"Fee Unit",
		"Address",
		"Transaction ID",
		"Historical value",
		"Historical value currency",
		"Note",
	})
	if err != nil {
		return errp.WithStack(err)
	}

	for _, transaction := range transactions {
		// CSV rows describe payments as received or sent and carry no pending status.
		if transaction.SPVStatus != "" && transaction.SPVStatus != SPVVerified {
			continue
		}
		transactionType := map[TxType]string{
			TxTypeReceive:  "received",
			TxTypeSend:     "sent",
			TxTypeSendSelf: "sent_to_yourself",
		}[transaction.Type]
		feeString := ""
		feeUnit := ""
		fee := transaction.Fee
		if fee != nil {
			feeString = fee.BigInt().String()
			feeUnit = account.Coin().SmallestUnit()
		}
		unit := account.Coin().SmallestUnit()
		if transaction.IsErc20 {
			unit = account.Coin().Unit(false)
		}

		timeString := ""
		if transaction.Timestamp != nil {
			timeString = transaction.Timestamp.Format(time.RFC3339)
		}
		historicalValue, historicalValueCurrency := account.historicalValueAndCurrency(transaction)
		for _, addressAndAmount := range transaction.Addresses {
			if transactionType == "sent" && addressAndAmount.Ours {
				transactionType = "sent_to_yourself"
			}

			amount := addressAndAmount.Amount.BigInt().String()

			// When dealing with ERC20 tokens, we need to format the amount
			// based on the number of decimals for that token.
			if transaction.IsErc20 {
				amount = account.Coin().FormatAmount(addressAndAmount.Amount, false)
			}
			err := writer.Write([]string{
				timeString,
				transactionType,
				amount,
				unit,
				feeString,
				feeUnit,
				addressAndAmount.Address,
				transaction.TxID,
				historicalValue,
				historicalValueCurrency,
				account.TxNote(transaction.InternalID),
			})
			if err != nil {
				return errp.WithStack(err)
			}
			// a multitx is output in one row per receive address. Show the tx fee only in the
			// first row. Historical value is also a tx-level detail shown in the first row.
			feeString = ""
			feeUnit = ""
			historicalValue = ""
			historicalValueCurrency = ""
		}
	}
	writer.Flush()
	return writer.Error()
}

func (account *BaseAccount) historicalValueAndCurrency(transaction *TransactionData) (string, string) {
	if account.config.RateUpdater == nil || account.config.GetMainCurrency == nil {
		return "", ""
	}

	mainCurrency := account.config.GetMainCurrency()
	if mainCurrency == "" {
		return "", ""
	}

	amountAtTime := transaction.Amount.FormatWithConversionsAtTime(
		account.Coin(),
		transaction.Timestamp,
		account.config.RateUpdater,
	)
	if amountAtTime.Estimated {
		return "", ""
	}
	conversion, ok := amountAtTime.Conversions[mainCurrency]
	if !ok || conversion == "" {
		return "", ""
	}
	return conversion, mainCurrency
}

func (account *BaseAccount) notifySyncDone() {
	account.Notify(observable.Event{
		Subject: string(types.EventSyncDone),
		Action:  action.Replace,
		Object:  nil,
	})
}
