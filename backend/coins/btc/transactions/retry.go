// SPDX-License-Identifier: Apache-2.0

package transactions

import (
	"time"

	"github.com/btcsuite/btcd/chainhash/v2"
	"golang.org/x/sync/errgroup"
)

type proofRetry struct {
	block  chainhash.Hash
	height int
	delay  time.Duration
	next   time.Time
}

func (r proofRetry) later() proofRetry {
	r.delay = min(5*time.Minute, max(5*time.Second, 2*r.delay))
	r.next = time.Now().Add(r.delay)
	return r
}

// Changes coalesce because the pending index is authoritative.
func (transactions *Transactions) wakeVerifier() {
	select {
	case transactions.verifyWake <- struct{}{}:
	default:
	}
}

// One pass at a time prevents duplicate requests. A changed block or claim
// bypasses backoff. Missing headers wait for the next header event.
func (transactions *Transactions) runVerifier() {
	transactions.reconcileProofs(false)
	retries := map[chainhash.Hash]proofRetry{}
	for !transactions.isClosed() {
		hashes, err := DBView(transactions.db, DBTxInterface.UnverifiedTransactions)
		if err != nil {
			if !transactions.isClosed() {
				transactions.log.WithError(err).Error("loading pending proofs")
			}
			return
		}
		results := make([]proofRetry, len(hashes))
		var group errgroup.Group
		group.SetLimit(4)
		for i, hash := range hashes {
			if transactions.isClosed() {
				break
			}
			group.Go(func() error {
				if !transactions.isClosed() {
					results[i] = transactions.verifyTransaction(hash, retries[hash])
				}
				return nil
			})
		}
		_ = group.Wait()
		clear(retries)
		var earliest time.Time
		for i, retry := range results {
			if retry.next.IsZero() {
				continue
			}
			retries[hashes[i]] = retry
			if earliest.IsZero() || retry.next.Before(earliest) {
				earliest = retry.next
			}
		}
		var timer <-chan time.Time
		if !earliest.IsZero() {
			timer = time.After(time.Until(earliest))
		}
		select {
		case <-transactions.quit:
			return
		case <-transactions.verifyWake:
		case <-timer:
		}
	}
}
