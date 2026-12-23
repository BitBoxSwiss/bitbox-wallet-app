// SPDX-License-Identifier: Apache-2.0

package transactionsdb

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"maps"
	"slices"
	"time"

	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/blockchain"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/transactions"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/types"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/util"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/errp"
	btcd "github.com/btcsuite/btcd/blockchain"
	"github.com/btcsuite/btcd/chainhash/v2"
	"github.com/btcsuite/btcd/wire/v2"
	"go.etcd.io/bbolt"
)

const (
	bucketTransactionsKey           = "transactions"
	bucketUnreported                = "unreportedBroadcasts"
	bucketDroppedChange             = "droppedChange"
	bucketUnverifiedTransactionsKey = "spvPending"
	bucketChecked                   = "spvChecked"
	bucketSPVWarnings               = "spvWarnings"
	bucketInputsKey                 = "inputs"
	bucketOutputsKey                = "outputs"
	bucketRemovedOutputsKey         = "removedOutputs"
	bucketAddressHistoriesKey       = "addressHistories"
	bucketConfigKey                 = "config"
)

// DB is a bbolt key/value database.
type DB struct {
	db *bbolt.DB
}

// NewDB creates/opens a new db.
func NewDB(filename string) (*DB, error) {
	db, err := bbolt.Open(filename, 0600, nil)
	if err != nil {
		return nil, errp.WithStack(err)
	}
	if err := db.Update(migrateSPV); err != nil {
		_ = db.Close()
		return nil, errp.WithMessage(err, "migrating transaction verification")
	}
	return &DB{db: db}, nil
}

// Rebuild the spender and warning indexes and select legacy transactions for
// verification in the same write transaction as the migration marker.
func migrateSPV(db *bbolt.Tx) error {
	config, err := db.CreateBucketIfNotExists([]byte(bucketConfigKey))
	if err != nil {
		return err
	}
	const version = 4
	key := []byte("spvMigrated")
	if v := config.Get(key); len(v) > 0 && v[0] >= version {
		return nil
	}
	// A replacement could have left a missing or stale spender.
	if db.Bucket([]byte(bucketInputsKey)) != nil {
		if err := db.DeleteBucket([]byte(bucketInputsKey)); err != nil {
			return err
		}
	}
	tx := &Tx{tx: db}
	hashes, err := tx.Transactions()
	if err != nil {
		return err
	}
	// Decide from the original records before changing any of them. A pending
	// or unverified spend reserves its inputs but cannot settle its parents.
	unresolved := make(map[chainhash.Hash]bool)
	checkHistories := make(map[string]bool)
	for _, hash := range hashes {
		info, err := tx.TxInfo(hash)
		if err != nil {
			return err
		}
		if info.Tx == nil {
			continue
		}
		if err := tx.indexInputs(hash, info.Tx); err != nil {
			return err
		}
		// Older wallets cached the last address's report. A mempool entry
		// could mask another address's confirmation for the same payment.
		if info.Height <= 0 && len(info.Addresses) > 1 {
			maps.Copy(checkHistories, info.Addresses)
		}
		verified := info.LegacyHeight > 0
		if proof := info.Inclusion; proof != nil {
			if err := tx.indexSPVWarning(info); err != nil {
				return err
			}
			verified = proof.HasProof()
		}
		if !verified {
			unresolved[hash] = true
			for _, in := range info.Tx.TxIn {
				unresolved[in.PreviousOutPoint.Hash] = true
			}
		}
	}
	// Read each affected history once, even when several payments share it.
	heights := make(map[chainhash.Hash]int)
	for address := range checkHistories {
		history, err := tx.AddressHistory(blockchain.ScriptHashHex(address))
		if err != nil {
			return err
		}
		for _, entry := range history {
			hash := entry.TXHash.Hash()
			heights[hash] = max(heights[hash], entry.Height)
		}
	}
	for _, hash := range hashes {
		info, err := tx.TxInfo(hash)
		if err != nil {
			return err
		}
		if info.Tx == nil {
			continue
		}
		if info.Height <= 0 && heights[hash] > 0 {
			if err := tx.putTx(info, info.Tx, heights[hash]); err != nil {
				return err
			}
		} else if info.Inclusion == nil && (unresolved[hash] || tx.hasUnspentOutput(info)) {
			if err := tx.requireProof(info); err != nil {
				return err
			}
		}
	}
	return config.Put(key, []byte{version})
}

func (tx *Tx) hasUnspentOutput(info *transactions.DBTxInfo) bool {
	outputs := tx.tx.Bucket([]byte(bucketOutputsKey))
	if outputs == nil {
		return false
	}
	inputs := tx.tx.Bucket([]byte(bucketInputsKey))
	for index := range info.Tx.TxOut {
		op := wire.OutPoint{Hash: info.TxHash, Index: uint32(index)}
		key := []byte(op.String())
		if outputs.Get(key) != nil && (inputs == nil || inputs.Get(key) == nil) {
			return true
		}
	}
	return false
}

// A history update can expose an output that was spent or unknown at upgrade.
func (tx *Tx) checkFunding(hash chainhash.Hash) error {
	info, err := tx.TxInfo(hash)
	if err != nil || info.Tx == nil {
		return err
	}
	if info.Inclusion != nil {
		// Once the last dependent spend disappears, a withdrawn send can
		// release its inputs. A new broadcast still awaits address sync.
		if info.LocalChange != nil && info.Withdrawn() &&
			info.Inclusion.BlockHash == nil && !tx.unreported(hash) {
			return tx.deleteTx(info)
		}
		return nil
	}
	if tx.hasUnspentOutput(info) {
		return tx.requireProof(info)
	}
	return nil
}

// A settled spend can lose its confirmation after migration. Its wallet
// inputs then need their own proofs even while the spend still reserves them.
func (tx *Tx) checkParents(msg *wire.MsgTx) error {
	for _, in := range msg.TxIn {
		parent, err := tx.TxInfo(in.PreviousOutPoint.Hash)
		if err != nil {
			return err
		}
		if parent.Tx != nil && parent.Inclusion == nil {
			if err := tx.requireProof(parent); err != nil {
				return err
			}
		}
	}
	return nil
}

func (tx *Tx) requireProof(info *transactions.DBTxInfo) error {
	info.Inclusion = &transactions.Inclusion{}
	info.HeaderTimestamp = nil
	return tx.save(info)
}

// Begin implements transactions.Begin.
func (db *DB) Begin(writable bool) (transactions.DBTxInterface, error) {
	tx, err := db.db.Begin(writable)
	if err != nil {
		return nil, errp.WithStack(err)
	}
	return &Tx{
		tx: tx,
	}, nil
}

// Close implements transactions.Close.
func (db *DB) Close() error {
	return errp.WithStack(db.db.Close())
}

// Tx implements transactions.DBTxInterface.
type Tx struct {
	tx *bbolt.Tx
}

// Rollback implements transactions.DBTxInterface.
func (tx *Tx) Rollback() {
	// Only possible error is ErrTxClosed.
	_ = tx.tx.Rollback()
}

// Commit implements transactions.DBTxInterface.
func (tx *Tx) Commit() error {
	return tx.tx.Commit()
}

func newWalletTransaction() *transactions.DBTxInfo {
	return &transactions.DBTxInfo{Addresses: map[string]bool{}}
}

func readJSON(bucket *bbolt.Bucket, key []byte, value interface{}) (bool, error) {
	if bucket == nil {
		return false, nil
	}
	if jsonBytes := bucket.Get(key); jsonBytes != nil {
		return true, errp.WithStack(json.Unmarshal(jsonBytes, value))
	}
	return false, nil
}

func writeJSON(bucket *bbolt.Bucket, key []byte, value interface{}) error {
	jsonBytes, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return bucket.Put(key, jsonBytes)
}

func (tx *Tx) modifyTx(key []byte, f func(value *transactions.DBTxInfo)) error {
	walletTx := newWalletTransaction()
	bucketTransactions, err := tx.tx.CreateBucketIfNotExists([]byte(bucketTransactionsKey))
	if err != nil {
		return errp.WithStack(err)
	}

	found, err := readJSON(bucketTransactions, key, walletTx)
	if err != nil {
		return err
	}
	if !found {
		now := time.Now()
		walletTx.CreatedTimestamp = &now
		walletTx.Inclusion = &transactions.Inclusion{}
	}
	f(walletTx)
	return writeJSON(bucketTransactions, key, walletTx)
}

// TxInfo implements transactions.DBTxInterface.
func (tx *Tx) TxInfo(txHash chainhash.Hash) (
	*transactions.DBTxInfo, error) {
	bucketTransactions := tx.tx.Bucket([]byte(bucketTransactionsKey))
	walletTx := newWalletTransaction()
	if _, err := readJSON(bucketTransactions, txHash[:], walletTx); err != nil {
		return nil, err
	}
	if walletTx.Verified != nil && *walletTx.Verified && walletTx.Height > 0 {
		walletTx.LegacyHeight = walletTx.Height
	}
	walletTx.Verified = nil
	walletTx.TxHash = txHash
	return walletTx, nil
}

// PutTx updates the reported height. A server cannot withdraw a valid local proof.
func (tx *Tx) PutTx(hash chainhash.Hash, msgTx *wire.MsgTx, height int) error {
	info, err := tx.TxInfo(hash)
	if err != nil {
		return err
	}
	return tx.putTx(info, msgTx, height)
}

func (tx *Tx) putTx(info *transactions.DBTxInfo, msg *wire.MsgTx, height int) error {
	if info.Tx == nil {
		info.Tx, info.Height = msg, height
		var saved *transactions.DBTxInfo
		if _, err := readJSON(tx.tx.Bucket([]byte(bucketDroppedChange)), info.TxHash[:], &saved); err != nil {
			return err
		}
		return tx.insert(info, saved)
	}
	changed := info.Height != height
	info.Tx, info.Height = msg, height
	if changed && !info.Inclusion.HasProof() {
		if err := tx.checkParents(msg); err != nil {
			return err
		}
		return tx.requireProof(info)
	}
	return tx.save(info)
}

// A payment can return in an address history or through a spend of its change.
// Restore ownership and reservations in either case, never the old proof.
func (tx *Tx) insert(info, saved *transactions.DBTxInfo) error {
	if err := tx.indexInputs(info.TxHash, info.Tx); err != nil {
		return err
	}
	dropped := tx.tx.Bucket([]byte(bucketDroppedChange))
	if saved == nil {
		now := time.Now()
		info.CreatedTimestamp = &now
	} else {
		if err := dropped.Delete(info.TxHash[:]); err != nil {
			return err
		}
		info.CreatedTimestamp, info.LocalChange = saved.CreatedTimestamp, saved.LocalChange
		for i, out := range info.Tx.TxOut {
			op := wire.OutPoint{Hash: info.TxHash, Index: uint32(i)}
			known, _, err := tx.KnownOutput(op)
			if err != nil {
				return err
			}
			if known == nil {
				continue
			}
			if err := tx.PutOutput(op, out); err != nil {
				return err
			}
		}
	}
	if dropped == nil {
		return tx.requireProof(info)
	}
	for _, in := range info.Tx.TxIn {
		op := in.PreviousOutPoint
		var parent transactions.DBTxInfo
		found, err := readJSON(dropped, op.Hash[:], &parent)
		if err != nil {
			return err
		}
		if !found || *parent.LocalChange != int(op.Index) {
			continue
		}
		payment := newWalletTransaction()
		payment.TxHash, payment.Tx = op.Hash, parent.Tx
		if err := tx.insert(payment, &parent); err != nil {
			return err
		}
	}
	return tx.requireProof(info)
}

// save keeps the transaction and its proof indexes in the same write transaction.
func (tx *Tx) save(info *transactions.DBTxInfo) error {
	bucket, err := tx.tx.CreateBucketIfNotExists([]byte(bucketTransactionsKey))
	if err != nil {
		return err
	}
	hash := info.TxHash
	if err := writeJSON(bucket, hash[:], info); err != nil {
		return err
	}
	proof := info.Inclusion
	checked := proof != nil && proof.BlockHash != nil
	pending := proof != nil && info.ProofHeight() > 0 && !proof.HasProof()
	if err := tx.index(bucketUnverifiedTransactionsKey, hash, pending); err != nil {
		return err
	}
	if err := tx.index(bucketChecked, hash, checked); err != nil {
		return err
	}
	return tx.indexSPVWarning(info)
}

func (tx *Tx) indexSPVWarning(info *transactions.DBTxInfo) error {
	// A zero height can also mean a mempool report. Address associations
	// distinguish it from a full withdrawal when evaluating the warning.
	proof := info.Inclusion
	rejected := proof != nil && proof.BlockHash != nil && proof.Failed
	missing := info.Height == 0 && (info.LocalChange != nil || proof != nil && proof.BlockHash != nil)
	return tx.index(bucketSPVWarnings, info.TxHash, rejected || missing)
}

func (tx *Tx) index(name string, hash chainhash.Hash, present bool) error {
	bucket := tx.tx.Bucket([]byte(name))
	if !present {
		if bucket == nil {
			return nil
		}
		return bucket.Delete(hash[:])
	}
	bucket, err := tx.tx.CreateBucketIfNotExists([]byte(name))
	if err != nil {
		return err
	}
	return bucket.Put(hash[:], []byte{1})
}

// DeleteTx implements transactions.DBTxInterface.
func (tx *Tx) DeleteTx(hash chainhash.Hash) error {
	info, err := tx.TxInfo(hash)
	if err != nil {
		return err
	}
	return tx.deleteTx(info)
}

func (tx *Tx) deleteTx(info *transactions.DBTxInfo) error {
	hash := info.TxHash
	// A spend of our change depends on this payment even if the server
	// omits it. Keep the reservation while the child's proof is pending.
	if info.LocalChange != nil {
		spenders, err := tx.Spenders(wire.OutPoint{Hash: hash, Index: uint32(*info.LocalChange)})
		if err != nil {
			return err
		}
		if len(spenders) > 0 {
			if err := tx.index(bucketUnreported, hash, false); err != nil {
				return err
			}
			info.Height = 0
			return tx.requireProof(info)
		}
		// Release the inputs now, keeping the local origin of the change
		// outside the active history in case a spend is discovered later.
		dropped, err := tx.tx.CreateBucketIfNotExists([]byte(bucketDroppedChange))
		if err != nil {
			return err
		}
		if err := writeJSON(dropped, hash[:], info); err != nil {
			return err
		}
	}
	if info.Tx != nil {
		for _, in := range info.Tx.TxIn {
			if err := tx.deleteInput(in.PreviousOutPoint, hash); err != nil {
				return err
			}
		}
		for i := range info.Tx.TxOut {
			if err := tx.deleteOutput(wire.OutPoint{Hash: hash, Index: uint32(i)}); err != nil {
				return err
			}
		}
	}
	for _, name := range []string{bucketUnverifiedTransactionsKey, bucketChecked, bucketSPVWarnings, bucketUnreported, bucketTransactionsKey} {
		if err := tx.index(name, hash, false); err != nil {
			return err
		}
	}
	return nil
}

// AddAddressToTx implements transactions.DBTxInterface.
func (tx *Tx) AddAddressToTx(txHash chainhash.Hash, scriptHashHex blockchain.ScriptHashHex) error {
	if err := tx.index(bucketUnreported, txHash, false); err != nil {
		return err
	}
	return tx.modifyTx(txHash[:], func(walletTx *transactions.DBTxInfo) {
		walletTx.Addresses[string(scriptHashHex)] = true
	})
}

// RemoveAddressFromTx implements transactions.DBTxInterface.
func (tx *Tx) RemoveAddressFromTx(hash chainhash.Hash, address blockchain.ScriptHashHex) (*transactions.DBTxInfo, error) {
	info, err := tx.TxInfo(hash)
	if err != nil || info.Tx == nil {
		return nil, err
	}
	delete(info.Addresses, string(address))
	return info, writeJSON(tx.tx.Bucket([]byte(bucketTransactionsKey)), hash[:], info)
}

func getTransactions(bucket *bbolt.Bucket) ([]chainhash.Hash, error) {
	result := []chainhash.Hash{}
	if bucket == nil {
		return result, nil
	}
	cursor := bucket.Cursor()
	for txHashBytes, _ := cursor.First(); txHashBytes != nil; txHashBytes, _ = cursor.Next() {
		var txHash chainhash.Hash
		if err := txHash.SetBytes(txHashBytes); err != nil {
			return nil, errp.WithStack(err)
		}
		result = append(result, txHash)
	}
	return result, nil
}

// Transactions implements transactions.DBTxInterface.
func (tx *Tx) Transactions() ([]chainhash.Hash, error) {
	bucketTransactions := tx.tx.Bucket([]byte(bucketTransactionsKey))
	return getTransactions(bucketTransactions)
}

// UnverifiedTransactions implements transactions.DBTxInterface.
func (tx *Tx) UnverifiedTransactions() ([]chainhash.Hash, error) {
	return getTransactions(tx.tx.Bucket([]byte(bucketUnverifiedTransactionsKey)))
}

// CheckedTransactions implements transactions.DBTxInterface.
func (tx *Tx) CheckedTransactions() ([]chainhash.Hash, error) {
	return getTransactions(tx.tx.Bucket([]byte(bucketChecked)))
}

// SPVWarningCandidates implements transactions.DBTxInterface.
func (tx *Tx) SPVWarningCandidates() ([]chainhash.Hash, error) {
	return getTransactions(tx.tx.Bucket([]byte(bucketSPVWarnings)))
}

// SetInclusion updates an existing transaction and its verification indexes.
func (tx *Tx) SetInclusion(hash chainhash.Hash, result transactions.Inclusion) error {
	info, err := tx.TxInfo(hash)
	if err != nil || info.Inclusion == nil || info.Tx == nil {
		return err
	}
	if result.BlockHash != nil {
		result.Height = info.ProofHeight()
		if result.Height <= 0 {
			return nil
		}
	}
	if !result.HasProof() {
		if err := tx.checkParents(info.Tx); err != nil {
			return err
		}
	} else {
		info.LegacyHeight = 0
	}
	info.Inclusion = &result
	return tx.save(info)
}

// PutBroadcast preserves any history and proof that arrived during the broadcast.
func (tx *Tx) PutBroadcast(msg *wire.MsgTx, change int) error {
	hash := msg.TxHash()
	info, err := tx.TxInfo(hash)
	if err != nil {
		return err
	}
	if change >= 0 {
		info.LocalChange = &change
	}
	if info.Tx != nil {
		if change < 0 {
			return nil
		}
		return tx.save(info)
	}
	if err := tx.putTx(info, msg, 0); err != nil {
		return err
	}
	return tx.index(bucketUnreported, hash, true)
}

// UnreportedBroadcasts lists cached sends absent from every address history so far.
func (tx *Tx) UnreportedBroadcasts() ([]chainhash.Hash, error) {
	return getTransactions(tx.tx.Bucket([]byte(bucketUnreported)))
}

func (tx *Tx) unreported(hash chainhash.Hash) bool {
	bucket := tx.tx.Bucket([]byte(bucketUnreported))
	return bucket != nil && bucket.Get(hash[:]) != nil
}

// DeleteIfUnreported releases a cached payment only if no address has reported
// it since startup. Once reported, normal history and proof rules take over.
func (tx *Tx) DeleteIfUnreported(hash chainhash.Hash) error {
	if !tx.unreported(hash) {
		return nil
	}
	return tx.DeleteTx(hash)
}

// Spenders reads packed transaction IDs. A single ID is also the historical input format.
func (tx *Tx) Spenders(outPoint wire.OutPoint) ([]chainhash.Hash, error) {
	bucket := tx.tx.Bucket([]byte(bucketInputsKey))
	if bucket == nil {
		return nil, nil
	}
	data := bucket.Get([]byte(outPoint.String()))
	return decodeSpenders(data)
}

// Conflicts returns only outpoints with competing spends. The input index stores
// the transaction IDs contiguously, so single spenders need no decoding.
func (tx *Tx) Conflicts() ([][]chainhash.Hash, error) {
	inputs := tx.tx.Bucket([]byte(bucketInputsKey))
	if inputs == nil {
		return nil, nil
	}
	var conflicts [][]chainhash.Hash
	err := inputs.ForEach(func(_, data []byte) error {
		if len(data) <= chainhash.HashSize {
			return nil
		}
		spenders, err := decodeSpenders(data)
		if err != nil {
			return err
		}
		conflicts = append(conflicts, spenders)
		return nil
	})
	return conflicts, err
}

func decodeSpenders(data []byte) ([]chainhash.Hash, error) {
	if len(data)%chainhash.HashSize != 0 {
		return nil, errp.New("invalid spender index")
	}
	var result []chainhash.Hash
	for len(data) > 0 {
		result = append(result, chainhash.Hash(data[:chainhash.HashSize]))
		data = data[chainhash.HashSize:]
	}
	return result, nil
}

func (tx *Tx) writeSpenders(op wire.OutPoint, spenders []chainhash.Hash) error {
	b, err := tx.tx.CreateBucketIfNotExists([]byte(bucketInputsKey))
	if err != nil {
		return err
	}
	key := []byte(op.String())
	if len(spenders) == 0 {
		if err := b.Delete(key); err != nil {
			return err
		}
		return tx.checkFunding(op.Hash)
	}
	var data []byte
	for _, hash := range spenders {
		data = append(data, hash[:]...)
	}
	return b.Put(key, data)
}

// A parent can arrive after its spend. Index every input except the
// shared null outpoint of coinbase transactions.
func (tx *Tx) indexInputs(hash chainhash.Hash, msg *wire.MsgTx) error {
	if btcd.IsCoinBaseTx(msg) {
		return nil
	}
	for _, in := range msg.TxIn {
		if err := tx.putInput(in.PreviousOutPoint, hash); err != nil {
			return err
		}
	}
	return nil
}

func (tx *Tx) putInput(op wire.OutPoint, hash chainhash.Hash) error {
	spenders, err := tx.Spenders(op)
	if err != nil || slices.Contains(spenders, hash) {
		return err
	}
	return tx.writeSpenders(op, append(spenders, hash))
}

// deleteInput releases only the named spender's reservation.
func (tx *Tx) deleteInput(op wire.OutPoint, hash chainhash.Hash) error {
	spenders, err := tx.Spenders(op)
	if err != nil {
		return err
	}
	return tx.writeSpenders(op, slices.DeleteFunc(spenders, func(h chainhash.Hash) bool { return h == hash }))
}

// PutOutput implements transactions.DBTxInterface.
func (tx *Tx) PutOutput(outPoint wire.OutPoint, txOut *wire.TxOut) error {
	bucketOutputs, err := tx.tx.CreateBucketIfNotExists([]byte(bucketOutputsKey))
	if err != nil {
		return errp.WithStack(err)
	}
	if err := writeJSON(bucketOutputs, []byte(outPoint.String()), txOut); err != nil {
		return err
	}
	return tx.checkFunding(outPoint.Hash)
}

// Output implements transactions.DBTxInterface.
func (tx *Tx) Output(outPoint wire.OutPoint) (*wire.TxOut, error) {
	bucketOutputs := tx.tx.Bucket([]byte(bucketOutputsKey))
	if bucketOutputs == nil {
		return nil, nil
	}
	txOut := &wire.TxOut{}
	found, err := readJSON(bucketOutputs, []byte(outPoint.String()), txOut)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, nil
	}
	return txOut, nil
}

// KnownOutput implements transactions.DBTxInterface.
func (tx *Tx) KnownOutput(outPoint wire.OutPoint) (*wire.TxOut, bool, error) {
	output, err := tx.Output(outPoint)
	if err != nil || output != nil {
		return output, false, err
	}
	output = &wire.TxOut{}
	found, err := readJSON(tx.tx.Bucket([]byte(bucketRemovedOutputsKey)), []byte(outPoint.String()), output)
	if err != nil || !found {
		return nil, false, err
	}
	return output, true, nil
}

// Outputs implements transactions.DBTxInterface.
func (tx *Tx) Outputs() (map[wire.OutPoint]*wire.TxOut, error) {
	outputs := map[wire.OutPoint]*wire.TxOut{}
	bucketOutputs := tx.tx.Bucket([]byte(bucketOutputsKey))
	if bucketOutputs == nil {
		return outputs, nil
	}
	cursor := bucketOutputs.Cursor()
	for outPointBytes, txOutJSONBytes := cursor.First(); outPointBytes != nil; outPointBytes, txOutJSONBytes = cursor.Next() {
		txOut := &wire.TxOut{}
		if err := json.Unmarshal(txOutJSONBytes, txOut); err != nil {
			return nil, errp.WithStack(err)
		}
		outPoint, err := util.ParseOutPoint(outPointBytes)
		if err != nil {
			return nil, err
		}
		outputs[*outPoint] = txOut
	}
	return outputs, nil
}

func (tx *Tx) deleteOutput(outPoint wire.OutPoint) error {
	bucketOutputs, err := tx.tx.CreateBucketIfNotExists([]byte(bucketOutputsKey))
	if err != nil {
		return errp.WithStack(err)
	}
	key := []byte(outPoint.String())
	if value := bucketOutputs.Get(key); value != nil {
		// Keep ownership and the authenticated script/amount even if the server removes the
		// funding transaction. A later history update may still contain a spend of this output.
		removedOutputs, err := tx.tx.CreateBucketIfNotExists([]byte(bucketRemovedOutputsKey))
		if err != nil {
			return errp.WithStack(err)
		}
		if err := removedOutputs.Put(key, value); err != nil {
			return errp.WithStack(err)
		}
	}
	if err := bucketOutputs.Delete(key); err != nil {
		return errp.WithStack(err)
	}
	return nil
}

// PutAddressHistory implements transactions.DBTxInterface.
func (tx *Tx) PutAddressHistory(scriptHashHex blockchain.ScriptHashHex, history blockchain.TxHistory) error {
	bucketAddressHistories, err := tx.tx.CreateBucketIfNotExists([]byte(bucketAddressHistoriesKey))
	if err != nil {
		return errp.WithStack(err)
	}
	return writeJSON(bucketAddressHistories, []byte(string(scriptHashHex)), history)
}

// AddressHistory implements transactions.DBTxInterface.
func (tx *Tx) AddressHistory(scriptHashHex blockchain.ScriptHashHex) (blockchain.TxHistory, error) {
	history := blockchain.TxHistory{}
	bucketAddressHistories := tx.tx.Bucket([]byte(bucketAddressHistoriesKey))
	_, err := readJSON(bucketAddressHistories, []byte(string(scriptHashHex)), &history)
	return history, err
}

// PutGapLimits implements transactions.DBTxInterface.
func (tx *Tx) PutGapLimits(limits types.GapLimits) error {
	bucketConfig, err := tx.tx.CreateBucketIfNotExists([]byte(bucketConfigKey))
	if err != nil {
		return errp.WithStack(err)
	}

	buf := new(bytes.Buffer)
	if err := binary.Write(buf, binary.LittleEndian, limits.Receive); err != nil {
		return errp.WithStack(err)
	}
	if err := binary.Write(buf, binary.LittleEndian, limits.Change); err != nil {
		return errp.WithStack(err)
	}
	return bucketConfig.Put([]byte("gapLimits"), buf.Bytes())
}

// GapLimits implements transactions.DBTxInterface.
func (tx *Tx) GapLimits() (types.GapLimits, error) {
	bucketConfig := tx.tx.Bucket([]byte(bucketConfigKey))
	if bucketConfig == nil {
		return types.GapLimits{}, nil
	}
	if value := bucketConfig.Get([]byte(`gapLimits`)); value != nil {
		limits := types.GapLimits{}
		reader := bytes.NewReader(value)
		if err := binary.Read(reader, binary.LittleEndian, &limits.Receive); err != nil {
			return types.GapLimits{}, errp.WithStack(err)
		}
		if err := binary.Read(reader, binary.LittleEndian, &limits.Change); err != nil {
			return types.GapLimits{}, errp.WithStack(err)
		}
		return limits, nil
	}
	return types.GapLimits{}, nil
}
