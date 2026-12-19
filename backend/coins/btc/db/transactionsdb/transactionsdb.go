// SPDX-License-Identifier: Apache-2.0

package transactionsdb

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"slices"
	"time"

	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/blockchain"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/transactions"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/types"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/util"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/errp"
	"github.com/btcsuite/btcd/chainhash/v2"
	"github.com/btcsuite/btcd/wire/v2"
	"go.etcd.io/bbolt"
)

const (
	bucketTransactionsKey           = "transactions"
	bucketUnverifiedTransactionsKey = "spvPending"
	bucketChecked                   = "spvChecked"
	bucketLegacy                    = "removedLegacyTransactions"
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
	return &DB{db: db}, nil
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
	return &transactions.DBTxInfo{
		Tx:        nil,
		Height:    0,
		Addresses: map[string]bool{},
	}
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
		legacy := tx.tx.Bucket([]byte(bucketLegacy))
		if legacy == nil || legacy.Get(key) == nil {
			walletTx.Inclusion = &transactions.Inclusion{}
		}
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
	walletTx.TxHash = txHash
	return walletTx, nil
}

// PutTx implements transactions.DBTxInterface.
func (tx *Tx) PutTx(txHash chainhash.Hash, msgTx *wire.MsgTx, height int, headerTimestamp *time.Time) error {
	var managed, pending, checked bool
	err := tx.modifyTx(txHash[:], func(info *transactions.DBTxInfo) {
		managed = info.Inclusion != nil
		if managed && height != info.Height && info.Inclusion.Failed {
			info.Inclusion = &transactions.Inclusion{}
		}
		checked = managed && info.Inclusion.BlockHash != nil
		pending = info.AwaitingBroadcast || managed && height > 0 && (info.Inclusion.BlockHash == nil || info.Inclusion.Failed)
		info.Tx, info.Height = msgTx, height
		if !managed && headerTimestamp != nil {
			info.HeaderTimestamp = headerTimestamp
		}
	})
	if err != nil || !managed && !pending {
		return err
	}
	if err := tx.index(bucketUnverifiedTransactionsKey, txHash, pending); err != nil {
		return err
	}
	return tx.index(bucketChecked, txHash, checked)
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

// DeleteTx removes the transaction and its proof indexes atomically.
func (tx *Tx) DeleteTx(hash chainhash.Hash) error {
	info, err := tx.TxInfo(hash)
	if err != nil || info.Tx == nil {
		return err
	}
	if info.Inclusion == nil {
		if err := tx.index(bucketLegacy, hash, true); err != nil {
			return err
		}
	}
	for _, name := range []string{bucketUnverifiedTransactionsKey, bucketChecked, bucketTransactionsKey} {
		if err := tx.index(name, hash, false); err != nil {
			return err
		}
	}
	return nil
}

// AddAddressToTx implements transactions.DBTxInterface.
func (tx *Tx) AddAddressToTx(txHash chainhash.Hash, scriptHashHex blockchain.ScriptHashHex) error {
	return tx.modifyTx(txHash[:], func(walletTx *transactions.DBTxInfo) {
		walletTx.Addresses[string(scriptHashHex)] = true
	})
}

// RemoveAddressFromTx implements transactions.DBTxInterface.
func (tx *Tx) RemoveAddressFromTx(txHash chainhash.Hash, scriptHashHex blockchain.ScriptHashHex) (bool, error) {
	var empty bool
	err := tx.modifyTx(txHash[:], func(walletTx *transactions.DBTxInfo) {
		delete(walletTx.Addresses, string(scriptHashHex))
		empty = len(walletTx.Addresses) == 0
	})
	return empty, err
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

// SetInclusion updates an existing transaction and its verification indexes.
func (tx *Tx) SetInclusion(hash chainhash.Hash, result transactions.Inclusion) error {
	info, err := tx.TxInfo(hash)
	if err != nil || info.Inclusion == nil || info.Tx == nil || result.BlockHash != nil && info.Height <= 0 {
		return err
	}
	if result.BlockHash != nil {
		result.Height = info.Height
	}
	info.Inclusion = &result
	if result.BlockHash != nil && !result.Failed {
		info.AwaitingBroadcast = false
	}
	if err := writeJSON(tx.tx.Bucket([]byte(bucketTransactionsKey)), hash[:], info); err != nil {
		return err
	}
	if err := tx.index(bucketChecked, hash, result.BlockHash != nil); err != nil {
		return err
	}
	return tx.index(bucketUnverifiedTransactionsKey, hash, info.AwaitingBroadcast || info.Height > 0 && (result.BlockHash == nil || result.Failed))
}

// SetLocalChange records the finalized wallet proposal's change index.
func (tx *Tx) SetLocalChange(hash chainhash.Hash, index int) error {
	if err := tx.modifyTx(hash[:], func(info *transactions.DBTxInfo) {
		info.LocalChange = &index
		info.AwaitingBroadcast = true
	}); err != nil {
		return err
	}
	return tx.index(bucketUnverifiedTransactionsKey, hash, true)
}

// MarkBroadcast clears the submission marker while preserving any outstanding proof request.
func (tx *Tx) MarkBroadcast(hash chainhash.Hash) error {
	info, err := tx.TxInfo(hash)
	if err != nil || !info.AwaitingBroadcast {
		return err
	}
	info.AwaitingBroadcast = false
	if err := writeJSON(tx.tx.Bucket([]byte(bucketTransactionsKey)), hash[:], info); err != nil {
		return err
	}
	pending := info.Height > 0 && info.Inclusion != nil && (info.Inclusion.BlockHash == nil || info.Inclusion.Failed)
	return tx.index(bucketUnverifiedTransactionsKey, hash, pending)
}

// Spenders reads packed transaction IDs. A single ID is also the historical input format.
func (tx *Tx) Spenders(outPoint wire.OutPoint) ([]chainhash.Hash, error) {
	bucket := tx.tx.Bucket([]byte(bucketInputsKey))
	if bucket == nil {
		return nil, nil
	}
	data := bucket.Get([]byte(outPoint.String()))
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
		return b.Delete(key)
	}
	var data []byte
	for _, hash := range spenders {
		data = append(data, hash[:]...)
	}
	return b.Put(key, data)
}

// PutInput reserves an output for each observed spender.
func (tx *Tx) PutInput(op wire.OutPoint, hash chainhash.Hash) error {
	spenders, err := tx.Spenders(op)
	if err != nil || slices.Contains(spenders, hash) {
		return err
	}
	return tx.writeSpenders(op, append(spenders, hash))
}

// DeleteInput releases only the named spender's reservation.
func (tx *Tx) DeleteInput(op wire.OutPoint, hash chainhash.Hash) error {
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
	return writeJSON(bucketOutputs, []byte(outPoint.String()), txOut)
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
func (tx *Tx) KnownOutput(outPoint wire.OutPoint) (*wire.TxOut, error) {
	output, err := tx.Output(outPoint)
	if err != nil || output != nil {
		return output, err
	}
	output = &wire.TxOut{}
	found, err := readJSON(tx.tx.Bucket([]byte(bucketRemovedOutputsKey)), []byte(outPoint.String()), output)
	if err != nil || !found {
		return nil, err
	}
	return output, nil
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

// DeleteOutput implements transactions.DBTxInterface.
func (tx *Tx) DeleteOutput(outPoint wire.OutPoint) error {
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
