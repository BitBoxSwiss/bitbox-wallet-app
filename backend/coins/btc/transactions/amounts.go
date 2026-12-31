// SPDX-License-Identifier: Apache-2.0

package transactions

import (
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/ltc"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/errp"
	"github.com/btcsuite/btcd/btcutil/v2"
	"github.com/btcsuite/btcd/wire/v2"
)

// addAmount checks the remaining range before adding untrusted or cached values.
func (transactions *Transactions) addAmount(total *btcutil.Amount, value int64) error {
	limit := int64(btcutil.MaxSatoshi)
	if transactions.net.Net == ltc.MainNet || transactions.net.Net == ltc.TestNet4 {
		limit = 84_000_000 * btcutil.SatoshiPerBitcoin
	}
	if value < 0 || value > limit-int64(*total) {
		return errp.New("amount outside monetary range")
	}
	*total += btcutil.Amount(value)
	return nil
}

func (transactions *Transactions) outputTotal(tx *wire.MsgTx) (btcutil.Amount, error) {
	var total btcutil.Amount
	for _, output := range tx.TxOut {
		if err := transactions.addAmount(&total, output.Value); err != nil {
			return 0, err
		}
	}
	return total, nil
}
