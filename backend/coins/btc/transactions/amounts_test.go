// SPDX-License-Identifier: Apache-2.0

package transactions

import (
	"math"
	"testing"

	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/ltc"
	"github.com/btcsuite/btcd/btcutil/v2"
	"github.com/btcsuite/btcd/chaincfg/v2"
	"github.com/btcsuite/btcd/wire/v2"
	"github.com/stretchr/testify/require"
)

// Both networks accept the exact monetary limit and reject out-of-range totals before addition.
func TestOutputTotal(t *testing.T) {
	for _, tc := range []struct {
		params *chaincfg.Params
		limit  int64
	}{
		{&chaincfg.MainNetParams, btcutil.MaxSatoshi},
		{&chaincfg.TestNet3Params, btcutil.MaxSatoshi},
		{&ltc.MainNetParams, 4 * btcutil.MaxSatoshi},
		{&ltc.TestNet4Params, 4 * btcutil.MaxSatoshi},
	} {
		wallet := &Transactions{net: tc.params}
		tx := wire.NewMsgTx(wire.TxVersion)
		tx.AddTxOut(wire.NewTxOut(tc.limit, nil))
		total, err := wallet.outputTotal(tx)
		require.NoError(t, err)
		require.EqualValues(t, tc.limit, total)
		for _, value := range []int64{-1, 1, math.MaxInt64} {
			candidate := tx.Copy()
			candidate.AddTxOut(wire.NewTxOut(value, nil))
			_, err = wallet.outputTotal(candidate)
			require.Error(t, err)
		}
	}
}
