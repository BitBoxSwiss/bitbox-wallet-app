// SPDX-License-Identifier: Apache-2.0

package transactions

import (
	"slices"

	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/accounts"
	"github.com/btcsuite/btcd/chainhash/v2"
	"github.com/btcsuite/btcd/wire/v2"
)

// A verified competing spend invalidates the entire losing branch. Keep the
// original transactions and reservations on disk so a reorg can restore them.
type spendView struct {
	DBTxInterface
	conflicted map[chainhash.Hash]bool
}

func (transactions *Transactions) spendView(db DBTxInterface) (*spendView, error) {
	groups, err := db.Conflicts()
	if err != nil {
		return nil, err
	}
	view := &spendView{DBTxInterface: db, conflicted: make(map[chainhash.Hash]bool)}
	var losing []chainhash.Hash
	for _, group := range groups {
		for _, hash := range group {
			info, err := db.TxInfo(hash)
			if err != nil {
				return nil, err
			}
			conf, err := info.Confirmation(transactions.headers)
			if err != nil {
				return nil, err
			}
			if conf.Status == accounts.SPVVerified {
				for _, other := range group {
					if other != hash {
						losing = append(losing, other)
					}
				}
				break
			}
		}
	}
	for len(losing) > 0 {
		hash := losing[0]
		losing = losing[1:]
		if view.conflicted[hash] {
			continue
		}
		view.conflicted[hash] = true
		info, err := db.TxInfo(hash)
		if err != nil {
			return nil, err
		}
		if info.Tx == nil {
			continue
		}
		for index := range info.Tx.TxOut {
			children, err := db.Spenders(wire.OutPoint{Hash: hash, Index: uint32(index)})
			if err != nil {
				return nil, err
			}
			losing = append(losing, children...)
		}
	}
	return view, nil
}

// Spenders excludes reservations that cannot take effect on the active chain.
func (v *spendView) Spenders(op wire.OutPoint) ([]chainhash.Hash, error) {
	hashes, err := v.DBTxInterface.Spenders(op)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(hashes, func(h chainhash.Hash) bool { return v.conflicted[h] }), nil
}
