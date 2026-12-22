// SPDX-License-Identifier: Apache-2.0

package transactions

import (
	"time"

	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/blockchain"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/types"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/errp"
	"github.com/btcsuite/btcd/chainhash/v2"
	"github.com/btcsuite/btcd/wire/v2"
)

// Inclusion is absent only for settled historical transactions.
// BlockHash binds either outcome to the header used to check the proof.
type Inclusion struct {
	Height    int             `json:"height,omitempty"`
	BlockHash *chainhash.Hash `json:"blockHash,omitempty"`
	Failed    bool            `json:"failed,omitempty"`
}

// HasProof reports a successful proof for the stored block. Confirmation
// separately checks that the block is still on the active chain.
func (proof *Inclusion) HasProof() bool {
	return proof != nil && proof.BlockHash != nil && !proof.Failed
}

// DBTxInfo contains data stored for a wallet transaction.
type DBTxInfo struct {
	Tx               *wire.MsgTx     `json:"Tx"`
	Height           int             `json:"Height"`
	Addresses        map[string]bool `json:"addresses"`
	Verified         *bool           `json:"Verified,omitempty"`     // Historical verification result.
	LegacyHeight     int             `json:"legacyHeight,omitempty"` // Previously verified height until a proof binds it to a block.
	Inclusion        *Inclusion      `json:"inclusion,omitempty"`
	LocalChange      *int            `json:"localChange,omitempty"` // Change output index from a successful local broadcast.
	HeaderTimestamp  *time.Time      `json:"ts"`
	CreatedTimestamp *time.Time      `json:"created"`

	// TxHash is the same as Tx.TxHash(), but since we already have this value in the database, it
	// is faster to access it this way than to recompute it.  It is not serialized and stored in the
	// database.
	TxHash chainhash.Hash `json:"-"`
}

// ProofHeight falls back to the historical height if Electrum withdraws
// a confirmation before we have bound it to a block on the active chain.
func (info *DBTxInfo) ProofHeight() int {
	if info.Height > 0 {
		return info.Height
	}
	return info.LegacyHeight
}

// Withdrawn reports whether every address history omits the transaction,
// including the server's mempool reports.
func (info *DBTxInfo) Withdrawn() bool {
	return info.Height == 0 && len(info.Addresses) == 0
}

// AddressScripts derives the script hashes touched by a proved transaction from its bytes
// and known wallet prevouts. Address history associations alone are supplied by the server.
func (info *DBTxInfo) AddressScripts(db DBTxInterface) (map[string]bool, error) {
	if info.Inclusion == nil {
		return info.Addresses, nil
	}
	scripts, err := info.inputScripts(db)
	if err != nil {
		return nil, err
	}
	for _, out := range info.Tx.TxOut {
		scripts[string(getScriptHashHex(out))] = true
	}
	return scripts, nil
}

func (info *DBTxInfo) inputScripts(db DBTxInterface) (map[string]bool, error) {
	scripts := make(map[string]bool)
	for _, in := range info.Tx.TxIn {
		out, _, err := db.KnownOutput(in.PreviousOutPoint)
		if err != nil {
			return nil, err
		}
		if out != nil {
			scripts[string(getScriptHashHex(out))] = true
		}
	}
	return scripts, nil
}

// DBTxInterface needs to be implemented to persist all wallet/transaction related data.
type DBTxInterface interface {
	// Commit closes the transaction, writing the changes.
	Commit() error

	// Rollback closes the transaction without writing anything and can be called safely after
	// Commit().
	Rollback()

	// PutTx indexes transaction inputs and stores the reported height (according to
	// https://github.com/kyuupichan/electrumx/blob/46f245891cb62845f9eec0f9549526a7e569eb03/docs/protocol-basics.rst#status).
	PutTx(txHash chainhash.Hash, tx *wire.MsgTx, height int) error

	// DeleteTx removes a withdrawn transaction and its indexes, retaining a
	// local payment and its reservations while another payment spends its change.
	DeleteTx(txHash chainhash.Hash) error

	// AddAddressToTx adds an address associated with a transaction. Retrieve them with `TxInfo()`.
	AddAddressToTx(chainhash.Hash, blockchain.ScriptHashHex) error
	// RemoveAddressFromTx returns the remaining record, or nil for an unknown transaction.
	RemoveAddressFromTx(chainhash.Hash, blockchain.ScriptHashHex) (*DBTxInfo, error)

	// TxInfo returns a record with a nil Tx when the transaction is unknown.
	TxInfo(chainhash.Hash) (*DBTxInfo, error)

	// Transactions retrieves all stored transaction hashes.
	Transactions() ([]chainhash.Hash, error)

	// UnverifiedTransactions retrieves all stored transaction hashes of unverified transactions.
	UnverifiedTransactions() ([]chainhash.Hash, error)

	// CheckedTransactions lists SPV records bound to a block for reorg reconciliation.
	CheckedTransactions() ([]chainhash.Hash, error)
	// SPVWarningCandidates lists rejected proofs and possible withdrawals.
	SPVWarningCandidates() ([]chainhash.Hash, error)
	SetInclusion(chainhash.Hash, Inclusion) error

	// PutBroadcast reserves inputs and records designated change after a successful send.
	PutBroadcast(*wire.MsgTx, int) error
	UnreportedBroadcasts() ([]chainhash.Hash, error)
	DeleteIfUnreported(chainhash.Hash) error

	Conflicts() ([][]chainhash.Hash, error)
	Spenders(wire.OutPoint) ([]chainhash.Hash, error)

	// PutOutput stores an Output.
	PutOutput(wire.OutPoint, *wire.TxOut) error

	// Output retrieves an output. `nil, nil` is returned if not found.
	Output(wire.OutPoint) (*wire.TxOut, error)
	Outputs() (map[wire.OutPoint]*wire.TxOut, error)

	// KnownOutput returns a wallet output and whether it was removed from the current
	// history. Use for signature checks and historical ownership only.
	KnownOutput(wire.OutPoint) (*wire.TxOut, bool, error)

	// PutAddressHistory stores an address history.
	PutAddressHistory(blockchain.ScriptHashHex, blockchain.TxHistory) error

	// AddressHistory retrieves an address history. If not found, returns an empty history.
	AddressHistory(blockchain.ScriptHashHex) (blockchain.TxHistory, error)

	// PutGapLimits stores the gap limits for receive and change addresses.
	PutGapLimits(types.GapLimits) error

	// GapLimits returns the gap limit for receive and change addresses.
	// If none have been stored before, the default zero value is returned.
	GapLimits() (types.GapLimits, error)
}

// DBInterface can be implemented by database backends to open database transactions.
type DBInterface interface {
	// Begin starts a DB transaction. Apply `defer tx.Rollback()` in any case after. Use
	// `tx.Commit()` to commit the write operations.  If `writable` is true, write-operations are
	// permitted, and concurrent write- or read-transactions are serialized by blocking. If
	// `writable` is false, concurrent read-transactions are performed without blocking, unless
	// there is an ongoing write-transaction.
	Begin(writable bool) (DBTxInterface, error)
	Close() error
}

// DBUpdate updates the database. All changes are rolled back on error. The transaction is committed
// if the callback does not return an error.
func DBUpdate(db DBInterface, f func(DBTxInterface) error) error {
	dbTx, err := db.Begin(true)
	if err != nil {
		return err
	}
	defer dbTx.Rollback()
	if err := f(dbTx); err != nil {
		return err
	}
	return dbTx.Commit()
}

// DBView reads from the database. Any write-operations on the database transaction will result in
// an error. The return value of the callback is passed as the return value of the whole function
// for ease of use.
func DBView[R any](db DBInterface, f func(DBTxInterface) (R, error)) (R, error) {
	dbTx, err := db.Begin(false)
	if err != nil {
		var empty R
		return empty, errp.WithStack(err)
	}
	defer dbTx.Rollback()
	return f(dbTx)
}
