// SPDX-License-Identifier: Apache-2.0

package transactionsdb

import (
	"encoding/hex"
	"encoding/json"
	"path"
	"reflect"
	"testing"
	"testing/quick"
	"time"

	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/blockchain"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/transactions"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/types"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/test"
	"github.com/btcsuite/btcd/btcutil/v2"
	"github.com/btcsuite/btcd/chainhash/v2"
	"github.com/btcsuite/btcd/wire/v2"
	"github.com/stretchr/testify/require"
)

func getDB() *DB {
	db, err := NewDB(path.Join(test.TstTempDir("transactionsdb_test"), "testdb"))
	if err != nil {
		panic(err)
	}
	return db
}

func TestCommit(t *testing.T) {
	db := getDB()
	defer func() {
		require.NoError(t, db.Close())
	}()

	expectedGapLimits := types.GapLimits{Receive: 123, Change: 456}
	store := func() {
		tx, err := db.Begin(true)
		require.NoError(t, err)
		defer tx.Rollback()
		require.NoError(t, tx.PutGapLimits(expectedGapLimits))
		require.NoError(t, tx.Commit())
	}
	retrieve := func() {
		tx, err := db.Begin(false)
		require.NoError(t, err)
		defer tx.Rollback()
		gapLimits, err := tx.GapLimits()
		require.NoError(t, err)
		require.Equal(t, expectedGapLimits, gapLimits)
	}
	store()
	retrieve()
}

func testTx(f func(tx *Tx)) {
	db := getDB()
	defer func() {
		if err := db.Close(); err != nil {
			panic(err)
		}
	}()
	tx, err := db.Begin(true)
	if err != nil {
		panic(err)
	}
	defer tx.Rollback()
	f(tx.(*Tx))
}

func getRawValue(tx *Tx, bucketKey string, key []byte) []byte {
	return tx.tx.Bucket([]byte(bucketKey)).Get(key)
}

// TestTxSerialization checks that Tx marshaling/unmarshaling work with both current and legacy
// chainhash.Hash marshaling methods.
// see https://github.com/btcsuite/btcd/pull/2025.
func TestTxSerialization(t *testing.T) {
	db := getDB()
	defer func() {
		if err := db.Close(); err != nil {
			panic(err)
		}
	}()
	dbTx, err := db.Begin(true)
	require.NoError(t, err)
	defer dbTx.Rollback()

	// create a new Tx
	amount := btcutil.Amount(123)
	tx := &wire.MsgTx{
		Version: wire.TxVersion,
		TxIn: []*wire.TxIn{
			wire.NewTxIn(&wire.OutPoint{Hash: chainhash.HashH(nil), Index: 0}, nil, nil),
		},
		TxOut:    []*wire.TxOut{wire.NewTxOut(int64(amount), []byte("dummyPubKeyScript"))},
		LockTime: 0,
	}
	txHash := tx.TxHash()

	dbTx.PutTx(txHash, tx, 999)

	retrievedTx, err := dbTx.TxInfo(txHash)
	require.NoError(t, err)
	require.Equal(t, txHash, retrievedTx.Tx.TxHash())

	// Override tx bytes marshaling the prevout hash with legacy method.
	transactionsBucket, err := dbTx.(*Tx).tx.CreateBucketIfNotExists([]byte(bucketTransactionsKey))
	require.NoError(t, err)

	hashBytes := [32]byte(tx.TxIn[0].PreviousOutPoint.Hash.CloneBytes())
	legacyMarshalledHash, err := json.Marshal(hashBytes)
	require.NoError(t, err)
	legacySerializedTx := `{
    "Tx": {
      "Version": 1,
      "TxIn": [
        {
          "PreviousOutPoint": {
            "Hash": ` + string(legacyMarshalledHash) + `,
            "Index": 0
          },
          "SignatureScript": null,
          "Witness": null,
          "Sequence": 4294967295
        }
      ],
      "TxOut": [
        {
          "Value": 123,
          "PkScript": "ZHVtbXlQdWJLZXlTY3JpcHQ="
        }
      ],
      "LockTime": 0
    },
    "Height": 999,
    "addresses": {},
    "Verified": null,
    "ts": null,
    "created": "2024-05-08T17:26:36.224472769+02:00"
  }`

	err = transactionsBucket.Put(txHash[:], []byte(legacySerializedTx))
	require.NoError(t, err)

	retrievedTx2, err := dbTx.TxInfo(txHash)
	require.NoError(t, err)
	require.NotNil(t, retrievedTx2)
	require.Equal(t, retrievedTx.Tx.TxHash(), retrievedTx2.Tx.TxHash())
}

// TestTxQuick tests the tx related db functions on random data.
func TestTxQuick(t *testing.T) {
	testTx(func(tx *Tx) {
		allUnverifiedTxHashes := map[chainhash.Hash]struct{}{}
		allTxHashes := map[chainhash.Hash]struct{}{}
		checkTxHashes := func() bool {
			txHashes, err := tx.Transactions()
			if err != nil {
				return false
			}
			txHashesMap := map[chainhash.Hash]struct{}{}
			for _, txHash := range txHashes {
				txHashesMap[txHash] = struct{}{}
			}
			if !reflect.DeepEqual(allTxHashes, txHashesMap) {
				return false
			}

			txHashes, err = tx.UnverifiedTransactions()
			if err != nil {
				return false
			}
			txHashesMap = map[chainhash.Hash]struct{}{}
			for _, txHash := range txHashes {
				txHashesMap[txHash] = struct{}{}
			}
			return reflect.DeepEqual(allUnverifiedTxHashes, txHashesMap)
		}
		require.True(t, checkTxHashes())

		f := func(
			txVersion int32,
			txIns []wire.TxIn,
			txOuts []wire.TxOut,
			txLocktime uint32,
			expectedHeight int,
		) bool {
			txInRefs := make([]*wire.TxIn, len(txIns))
			for k, v := range txIns {
				txInRefs[k] = &v
			}
			txOutRefs := make([]*wire.TxOut, len(txOuts))
			for k, v := range txOuts {
				txOutRefs[k] = &v
			}
			expectedTx := &wire.MsgTx{
				Version:  txVersion,
				TxIn:     txInRefs,
				TxOut:    txOutRefs,
				LockTime: txLocktime,
			}
			expectedTxHash := expectedTx.TxHash()
			if err := tx.PutTx(expectedTxHash, expectedTx, expectedHeight); err != nil {
				return false
			}
			txInfo, err := tx.TxInfo(expectedTxHash)
			if err != nil {
				return false
			}
			if !reflect.DeepEqual(expectedTx, txInfo.Tx) {
				return false
			}
			if len(txInfo.Addresses) != 0 {
				return false
			}
			if txInfo.Height != expectedHeight {
				return false
			}
			if txInfo.Inclusion == nil || txInfo.HeaderTimestamp != nil {
				return false
			}
			if txInfo.CreatedTimestamp == nil {
				return false
			}
			if txInfo.TxHash.String() != expectedTxHash.String() {
				return false
			}
			allTxHashes[expectedTxHash] = struct{}{}
			if expectedHeight > 0 {
				allUnverifiedTxHashes[expectedTxHash] = struct{}{}
			}
			return checkTxHashes()
		}
		require.NoError(t, quick.Check(f, nil))

		for txHash := range allUnverifiedTxHashes {
			t.Run("", func(t *testing.T) {
				block := chainhash.HashH([]byte("block"))
				require.NoError(t, tx.SetInclusion(txHash, transactions.Inclusion{BlockHash: &block}))
				delete(allUnverifiedTxHashes, txHash)
				require.True(t, checkTxHashes())
				txInfo, err := tx.TxInfo(txHash)
				require.NoError(t, err)
				require.Equal(t, &block, txInfo.Inclusion.BlockHash)
				now := time.Now()
				require.NotNil(t, txInfo.CreatedTimestamp)
				require.True(t,
					!txInfo.CreatedTimestamp.After(now) || *txInfo.CreatedTimestamp == now)

				require.NoError(t, tx.DeleteTx(txHash))
				delete(allTxHashes, txHash)
				require.True(t, checkTxHashes())
			})
		}
	})
}

// Upgrading an existing SPV wallet indexes only rejected proofs and possible
// omissions. Resolution and deletion must also remove them from the index.
func TestMigrateSPVWarnings(t *testing.T) {
	testTx(func(tx *Tx) {
		block := chainhash.HashH([]byte("block"))
		add := func(value int64, failed bool) *wire.MsgTx {
			t.Helper()
			msg := wire.NewMsgTx(wire.TxVersion)
			msg.AddTxOut(wire.NewTxOut(value, nil))
			hash := msg.TxHash()
			require.NoError(t, tx.PutTx(hash, msg, 100))
			require.NoError(t, tx.SetInclusion(hash, transactions.Inclusion{BlockHash: &block, Failed: failed}))
			return msg
		}
		add(10, false)
		missing := add(20, false)
		rejected := add(30, true)
		require.NoError(t, tx.PutTx(missing.TxHash(), missing, 0))
		require.NoError(t, tx.tx.DeleteBucket([]byte(bucketSPVWarnings)))
		config := tx.tx.Bucket([]byte(bucketConfigKey))
		require.NoError(t, config.Put([]byte("spvMigrated"), []byte{2}))
		require.NoError(t, migrateSPV(tx.tx))
		candidates, err := tx.SPVWarningCandidates()
		require.NoError(t, err)
		require.ElementsMatch(t, []chainhash.Hash{missing.TxHash(), rejected.TxHash()}, candidates)
		pending, err := tx.UnverifiedTransactions()
		require.NoError(t, err)
		require.Equal(t, []chainhash.Hash{rejected.TxHash()}, pending)

		require.NoError(t, tx.PutTx(missing.TxHash(), missing, 100))
		require.NoError(t, tx.DeleteTx(rejected.TxHash()))
		candidates, err = tx.SPVWarningCandidates()
		require.NoError(t, err)
		require.Empty(t, candidates)
	})
}

// A changed height clears a rejection so the new claim can be verified independently.
func TestPutTxHeightInvalidatesRejection(t *testing.T) {
	testTx(func(tx *Tx) {
		msgTx := &wire.MsgTx{
			Version: wire.TxVersion,
			TxIn: []*wire.TxIn{
				wire.NewTxIn(&wire.OutPoint{Hash: chainhash.HashH(nil), Index: 0}, nil, nil),
			},
			TxOut:    []*wire.TxOut{wire.NewTxOut(123, []byte("dummyPubKeyScript"))},
			LockTime: 0,
		}
		txHash := msgTx.TxHash()

		require.NoError(t, tx.PutTx(txHash, msgTx, 100))

		block := chainhash.HashH(nil)
		require.NoError(t, tx.SetInclusion(txHash, transactions.Inclusion{BlockHash: &block, Failed: true}))
		require.NoError(t, tx.PutTx(txHash, msgTx, 101))

		txInfo, err := tx.TxInfo(txHash)
		require.NoError(t, err)
		require.Nil(t, txInfo.Inclusion.BlockHash)
		pending, err := tx.UnverifiedTransactions()
		require.NoError(t, err)
		require.Equal(t, []chainhash.Hash{txHash}, pending)
		require.Equal(t, 101, txInfo.Height)
	})
}

func TestInput(t *testing.T) {
	testTx(func(tx *Tx) {
		outpoint1 := wire.OutPoint{
			Hash: [32]byte{
				0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55,
				0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55,
			},
			Index: 2,
		}
		txhash1 := chainhash.Hash([32]byte{
			0x77, 0x77, 0x77, 0x77, 0x77, 0x77, 0x77, 0x77, 0x77, 0x77, 0x77, 0x77, 0x77, 0x77, 0x77, 0x77,
			0x77, 0x77, 0x77, 0x77, 0x77, 0x77, 0x77, 0x77, 0x77, 0x77, 0x77, 0x77, 0x77, 0x77, 0x77, 0x77,
		})
		outpoint2 := wire.OutPoint{
			Hash: [32]byte{
				0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66,
				0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66,
			},
			Index: 32,
		}
		txhash2 := chainhash.Hash([32]byte{
			0x88, 0x88, 0x88, 0x88, 0x88, 0x88, 0x88, 0x88, 0x88, 0x88, 0x88, 0x88, 0x88, 0x88, 0x88, 0x88,
			0x88, 0x88, 0x88, 0x88, 0x88, 0x88, 0x88, 0x88, 0x88, 0x88, 0x88, 0x88, 0x88, 0x88, 0x88, 0x88,
		})

		// does not exist yet
		input, err := tx.Spenders(outpoint1)
		require.NoError(t, err)
		require.Nil(t, input)

		// no-op, does not exist yet
		require.NoError(t, tx.deleteInput(outpoint1, txhash1))

		require.NoError(t, tx.putInput(outpoint1, txhash1))
		require.NoError(t, tx.putInput(outpoint2, txhash2))

		// Test actual db store against fixtures to ensure compatibility does not break
		require.Equal(t,
			"7777777777777777777777777777777777777777777777777777777777777777",
			hex.EncodeToString(getRawValue(tx, "inputs", []byte("5555555555555555555555555555555555555555555555555555555555555555:2"))),
		)
		require.Equal(t,
			"8888888888888888888888888888888888888888888888888888888888888888",
			hex.EncodeToString(getRawValue(tx, "inputs", []byte("6666666666666666666666666666666666666666666666666666666666666666:32"))),
		)

		input, err = tx.Spenders(outpoint1)
		require.NoError(t, err)
		require.Equal(t, []chainhash.Hash{txhash1}, input)

		input, err = tx.Spenders(outpoint2)
		require.NoError(t, err)
		require.Equal(t, []chainhash.Hash{txhash2}, input)

		require.NoError(t, tx.deleteInput(outpoint1, txhash1))
		input, err = tx.Spenders(outpoint1)
		require.NoError(t, err)
		require.Nil(t, input)
	})
}

func TestInputQuick(t *testing.T) {
	testTx(func(tx *Tx) {
		allOutpoints := map[wire.OutPoint]chainhash.Hash{}
		f := func(outPoint wire.OutPoint, expectedTxHash chainhash.Hash) bool {
			if err := tx.putInput(outPoint, expectedTxHash); err != nil {
				return false
			}
			allOutpoints[outPoint] = expectedTxHash
			txHash, err := tx.Spenders(outPoint)
			if err != nil {
				return false
			}
			return reflect.DeepEqual([]chainhash.Hash{expectedTxHash}, txHash)
		}
		require.NoError(t, quick.Check(f, nil))

		for outPoint, spender := range allOutpoints {
			t.Run("", func(t *testing.T) {
				require.NoError(t, tx.deleteInput(outPoint, spender))
				txHash, err := tx.Spenders(outPoint)
				require.NoError(t, err)
				require.Nil(t, txHash)
			})
		}
	})
}

func TestOutput(t *testing.T) {
	testTx(func(tx *Tx) {
		outpoint1 := wire.OutPoint{
			Hash: [32]byte{
				0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55,
				0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55,
			},
			Index: 2,
		}

		outpoint2 := wire.OutPoint{
			Hash: [32]byte{
				0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66,
				0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66,
			},
			Index: 32,
		}

		output1 := &wire.TxOut{
			Value:    12345,
			PkScript: []byte("script1"),
		}

		output2 := &wire.TxOut{
			Value:    67890,
			PkScript: []byte("script2"),
		}

		// Does not exist yet.
		output, err := tx.Output(outpoint1)
		require.NoError(t, err)
		require.Nil(t, output)

		require.NoError(t, tx.PutOutput(outpoint1, output1))
		require.NoError(t, tx.PutOutput(outpoint2, output2))

		// Test actual db store against fixtures to ensure compatibility does not break
		require.JSONEq(t,
			`{"Value":12345,"PkScript":"c2NyaXB0MQ=="}`,
			string(getRawValue(tx, "outputs", []byte("5555555555555555555555555555555555555555555555555555555555555555:2"))),
		)
		require.JSONEq(t,
			`{"Value":67890,"PkScript":"c2NyaXB0Mg=="}`,
			string(getRawValue(tx, "outputs", []byte("6666666666666666666666666666666666666666666666666666666666666666:32"))),
		)

		output, err = tx.Output(outpoint1)
		require.NoError(t, err)
		require.Equal(t, output1, output)

		output, err = tx.Output(outpoint2)
		require.NoError(t, err)
		require.Equal(t, output2, output)
	})
}

func TestOutputsQuick(t *testing.T) {
	testTx(func(tx *Tx) {
		allOutputs := map[wire.OutPoint]*wire.TxOut{}
		checkOutputs := func() bool {
			outputs, err := tx.Outputs()
			if err != nil {
				return false
			}
			return reflect.DeepEqual(allOutputs, outputs)
		}

		require.True(t, checkOutputs())

		f := func(outPoint wire.OutPoint, txOut wire.TxOut) bool {
			if err := tx.PutOutput(outPoint, &txOut); err != nil {
				return false
			}
			output, err := tx.Output(outPoint)
			if err != nil {
				return false
			}
			allOutputs[outPoint] = &txOut
			if !checkOutputs() {
				return false
			}
			return reflect.DeepEqual(output, &txOut)

		}
		require.NoError(t, quick.Check(f, nil))

		// Test deletion
		for outPoint := range allOutputs {
			t.Run("", func(t *testing.T) {
				delete(allOutputs, outPoint)
				require.NoError(t, tx.deleteOutput(outPoint))
				require.True(t, checkOutputs())
				output, err := tx.Output(outPoint)
				require.NoError(t, err)
				require.Nil(t, output)
			})
		}
	})
}

// Deleting a transaction preserves a competing spender's reservation and retains
// the removed output's script and amount across restart until it is restored.
func TestKnownOutputAfterRemoval(t *testing.T) {
	filename := path.Join(t.TempDir(), "transactions.db")
	db, err := NewDB(filename)
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	input := wire.OutPoint{Hash: chainhash.Hash{1}, Index: 2}
	output := wire.NewTxOut(1234, []byte("script"))
	spend := wire.NewMsgTx(wire.TxVersion)
	spend.AddTxIn(wire.NewTxIn(&input, nil, nil))
	spend.AddTxOut(output)
	outPoint := wire.OutPoint{Hash: spend.TxHash()}
	replacement := spend.Copy()
	replacement.TxOut[0].Value--
	tx, err := db.Begin(true)
	require.NoError(t, err)
	defer tx.Rollback()
	known, removed, err := tx.KnownOutput(outPoint)
	require.NoError(t, err)
	require.Nil(t, known)
	require.False(t, removed)
	require.NoError(t, tx.PutTx(spend.TxHash(), spend, 0))
	require.NoError(t, tx.PutTx(replacement.TxHash(), replacement, 0))
	require.NoError(t, tx.PutOutput(outPoint, output))
	known, removed, err = tx.KnownOutput(outPoint)
	require.NoError(t, err)
	require.Equal(t, output, known)
	require.False(t, removed)
	require.NoError(t, tx.DeleteTx(spend.TxHash()))
	require.NoError(t, tx.DeleteTx(spend.TxHash()))
	require.NoError(t, tx.Commit())
	require.NoError(t, db.Close())
	db, err = NewDB(filename)
	require.NoError(t, err)
	tx, err = db.Begin(true)
	require.NoError(t, err)
	defer tx.Rollback()
	spenders, err := tx.Spenders(input)
	require.NoError(t, err)
	require.Equal(t, []chainhash.Hash{replacement.TxHash()}, spenders)
	known, removed, err = tx.KnownOutput(outPoint)
	require.NoError(t, err)
	require.Equal(t, output, known)
	require.True(t, removed)
	active, err := tx.Output(outPoint)
	require.NoError(t, err)
	require.Nil(t, active)
	outputs, err := tx.Outputs()
	require.NoError(t, err)
	require.Empty(t, outputs)
	require.NoError(t, tx.PutTx(spend.TxHash(), spend, 0))
	require.NoError(t, tx.PutOutput(outPoint, output))
	known, removed, err = tx.KnownOutput(outPoint)
	require.NoError(t, err)
	require.Equal(t, output, known)
	require.False(t, removed)
}

func TestAddressHistory(t *testing.T) {
	testTx(func(tx *Tx) {
		const key1 = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		hash1_1 := [32]byte{
			0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55,
			0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55,
		}
		hash1_2 := [32]byte{
			0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66,
			0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66, 0x66,
		}
		txHistory1 := blockchain.TxHistory{
			{Height: 10, TXHash: blockchain.TXHash(hash1_1)},
			{Height: 20, TXHash: blockchain.TXHash(hash1_2)},
		}
		const key2 = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		hash2 := [32]byte{
			0x88, 0x88, 0x88, 0x88, 0x88, 0x88, 0x88, 0x88, 0x88, 0x88, 0x88, 0x88, 0x88, 0x88, 0x88, 0x88,
			0x88, 0x88, 0x88, 0x88, 0x88, 0x88, 0x88, 0x88, 0x88, 0x88, 0x88, 0x88, 0x88, 0x88, 0x88, 0x88,
		}
		txHistory2 := blockchain.TxHistory{
			{Height: 15, TXHash: blockchain.TXHash(hash2)},
		}

		// Does not exist yet.
		history, err := tx.AddressHistory(key1)
		require.NoError(t, err)
		require.Equal(t, blockchain.TxHistory{}, history)

		require.NoError(t, tx.PutAddressHistory(key1, txHistory1))
		require.NoError(t, tx.PutAddressHistory(key2, txHistory2))

		// Test actual db store against fixtures to ensure compatibility does not break
		require.JSONEq(t,
			`[{"height":10,"tx_hash":"5555555555555555555555555555555555555555555555555555555555555555"},{"height":20,"tx_hash":"6666666666666666666666666666666666666666666666666666666666666666"}]`,
			string(getRawValue(tx, "addressHistories", []byte(key1))),
		)
		require.JSONEq(t,
			`[{"height":15,"tx_hash":"8888888888888888888888888888888888888888888888888888888888888888"}]`,
			string(getRawValue(tx, "addressHistories", []byte(key2))),
		)

		history, err = tx.AddressHistory(key1)
		require.NoError(t, err)
		require.Equal(t, txHistory1, history)

		history, err = tx.AddressHistory(key2)
		require.NoError(t, err)
		require.Equal(t, txHistory2, history)

	})
}

// TestAddressHistoryQuick tests storing and retrieving random address histories.
func TestAddressHistoryQuick(t *testing.T) {
	testTx(func(tx *Tx) {
		f := func(scriptHash chainhash.Hash, expectedHistory blockchain.TxHistory) bool {
			scriptHashHex := blockchain.ScriptHashHex(hex.EncodeToString(scriptHash[:]))
			if err := tx.PutAddressHistory(scriptHashHex, expectedHistory); err != nil {
				return false
			}
			history, err := tx.AddressHistory(scriptHashHex)
			if err != nil {
				return false
			}
			return reflect.DeepEqual(expectedHistory, history)

		}
		require.NoError(t, quick.Check(f, nil))
	})
}

func TestGapLimits(t *testing.T) {
	testTx(func(tx *Tx) {
		limits, err := tx.GapLimits()
		require.NoError(t, err)
		require.Equal(t, uint16(0), limits.Receive)
		require.Equal(t, uint16(0), limits.Change)

		require.NoError(t, tx.PutGapLimits(types.GapLimits{Receive: 321, Change: 123}))

		// Test actual db store against fixtures to ensure compatibility does not break
		require.Equal(t,
			"41017b00",
			hex.EncodeToString(getRawValue(tx, "config", []byte("gapLimits"))),
		)

		limits, err = tx.GapLimits()
		require.NoError(t, err)
		require.Equal(t, uint16(321), limits.Receive)
		require.Equal(t, uint16(123), limits.Change)
	})
}

func putLegacy(t *testing.T, tx *Tx, msg *wire.MsgTx, height int, verified bool) {
	t.Helper()
	hash := msg.TxHash()
	require.NoError(t, tx.modifyTx(hash[:], func(row *transactions.DBTxInfo) {
		row.Tx, row.Height, row.Inclusion = msg, height, nil
		if verified {
			row.Verified = &verified
		}
	}))
}

// Successful historical proofs for both sides of a spend avoid a rescan.
// An unsettled spend at upgrade or a later change to either side of the
// spend brings the funding transaction under active-chain verification.
// A demoted legacy spend also needs a proof at its recorded height.
func TestLegacyFundingTransitions(t *testing.T) {
	for _, action := range []string{"remove spend", "height change", "rediscover", "pending spend", "pending at upgrade"} {
		t.Run(action, func(t *testing.T) {
			testTx(func(tx *Tx) {
				config := tx.tx.Bucket([]byte(bucketConfigKey))
				require.NoError(t, config.Delete([]byte("spvMigrated")))
				parent := wire.NewMsgTx(wire.TxVersion)
				parent.AddTxOut(wire.NewTxOut(100, nil))
				op := wire.OutPoint{Hash: parent.TxHash()}
				spend := wire.NewMsgTx(wire.TxVersion)
				spend.AddTxIn(wire.NewTxIn(&op, nil, nil))
				spend.AddTxOut(wire.NewTxOut(90, nil))
				require.NoError(t, tx.PutOutput(op, parent.TxOut[0]))
				putLegacy(t, tx, parent, 5, true)
				height := 6
				if action == "pending at upgrade" {
					height = 0
				}
				putLegacy(t, tx, spend, height, true)
				require.NoError(t, migrateSPV(tx.tx))
				pending, err := tx.UnverifiedTransactions()
				require.NoError(t, err)
				if action == "pending at upgrade" {
					require.Equal(t, []chainhash.Hash{op.Hash}, pending)
					return
				}
				require.Empty(t, pending)
				spenders, err := tx.Spenders(op)
				require.NoError(t, err)
				require.Equal(t, []chainhash.Hash{spend.TxHash()}, spenders)

				switch action {
				case "remove spend":
					require.NoError(t, tx.DeleteTx(spend.TxHash()))
				case "height change":
					require.NoError(t, tx.PutTx(op.Hash, parent, 6))
				case "rediscover":
					require.NoError(t, tx.DeleteTx(op.Hash))
					require.NoError(t, tx.PutTx(op.Hash, parent, 5))
				case "pending spend":
					require.NoError(t, tx.PutTx(spend.TxHash(), spend, 0))
				}
				pending, err = tx.UnverifiedTransactions()
				require.NoError(t, err)
				if action == "pending spend" {
					require.ElementsMatch(t, []chainhash.Hash{op.Hash, spend.TxHash()}, pending)
				} else {
					require.Equal(t, []chainhash.Hash{op.Hash}, pending)
				}
			})
		})
	}
}

// Repair a wallet opened with an older migration. Rebuild all competing
// spenders, drop stale reservations and skip the shared coinbase input.
func TestMigrateSpenders(t *testing.T) {
	testTx(func(tx *Tx) {
		config := tx.tx.Bucket([]byte(bucketConfigKey))
		require.NoError(t, config.Put([]byte("spvMigrated"), []byte{1}))
		coinbase := wire.NewMsgTx(wire.TxVersion)
		null := wire.OutPoint{Index: wire.MaxPrevOutIndex}
		coinbase.AddTxIn(wire.NewTxIn(&null, nil, nil))
		coinbase.AddTxOut(wire.NewTxOut(100, nil))
		putLegacy(t, tx, coinbase, 5, true)
		op := wire.OutPoint{Hash: coinbase.TxHash()}
		require.NoError(t, tx.PutOutput(op, coinbase.TxOut[0]))
		require.NoError(t, tx.putInput(op, chainhash.HashH(nil)))
		var want []chainhash.Hash
		for _, value := range []int64{90, 80} {
			spend := wire.NewMsgTx(wire.TxVersion)
			spend.AddTxIn(wire.NewTxIn(&op, nil, nil))
			spend.AddTxOut(wire.NewTxOut(value, nil))
			putLegacy(t, tx, spend, 110, false)
			want = append(want, spend.TxHash())
		}
		require.NoError(t, migrateSPV(tx.tx))
		got, err := tx.Spenders(op)
		require.NoError(t, err)
		require.ElementsMatch(t, want, got)
		got, err = tx.Spenders(null)
		require.NoError(t, err)
		require.Empty(t, got)
		// A positive height without a successful proof cannot settle funding.
		pending, err := tx.UnverifiedTransactions()
		require.NoError(t, err)
		require.ElementsMatch(t, append(want, op.Hash), pending)
	})
}

// A cached mempool report must not mask a confirmation from another address.
// Recover the highest claim both on first upgrade and for a previously migrated wallet.
func TestMigrateConflictingHistories(t *testing.T) {
	for _, version := range []byte{0, 3} {
		testTx(func(tx *Tx) {
			msg := wire.NewMsgTx(wire.TxVersion)
			msg.AddTxOut(wire.NewTxOut(100, nil))
			hash := msg.TxHash()
			if version == 0 {
				putLegacy(t, tx, msg, 0, false)
			} else {
				require.NoError(t, tx.PutTx(hash, msg, 0))
			}
			for address, height := range map[blockchain.ScriptHashHex]int{"a": 10, "b": 5, "c": 0} {
				require.NoError(t, tx.AddAddressToTx(hash, address))
				history := blockchain.TxHistory{{TXHash: blockchain.TXHash(hash), Height: height}}
				require.NoError(t, tx.PutAddressHistory(address, history))
			}
			config := tx.tx.Bucket([]byte(bucketConfigKey))
			require.NoError(t, config.Put([]byte("spvMigrated"), []byte{version}))
			require.NoError(t, migrateSPV(tx.tx))
			info, err := tx.TxInfo(hash)
			require.NoError(t, err)
			require.Equal(t, 10, info.ProofHeight())
			pending, err := tx.UnverifiedTransactions()
			require.NoError(t, err)
			require.Equal(t, []chainhash.Hash{hash}, pending)
		})
	}
}
