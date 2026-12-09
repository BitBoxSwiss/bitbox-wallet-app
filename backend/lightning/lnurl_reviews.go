// SPDX-License-Identifier: Apache-2.0

package lightning

import (
	"crypto/rand"
	"sync"

	"github.com/breez/breez-sdk-spark-go/breez_sdk_spark"
)

type lnurlReview struct {
	id      string
	request *breez_sdk_spark.LnurlPayRequestDetails
}

// Keep recent reviews in this wallet session. Separate IDs allow overlapping screens and fee
// retries without resolving the address again or accepting callback details from the frontend.
type lnurlReviews struct {
	mu         sync.Mutex
	generation uint64
	next       int
	entries    [16]lnurlReview
}

func (r *lnurlReviews) session() uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.generation
}

func (r *lnurlReviews) remember(session uint64, request breez_sdk_spark.LnurlPayRequestDetails) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if session != r.generation {
		return "", errLightningInvalidPaymentInput
	}
	review := lnurlReview{id: rand.Text(), request: &request}
	r.entries[r.next] = review
	r.next = (r.next + 1) % len(r.entries)
	return review.id, nil
}

func (r *lnurlReviews) get(id string) (*breez_sdk_spark.LnurlPayRequestDetails, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, review := range r.entries {
		if review.request != nil && review.id == id {
			return review.request, nil
		}
	}
	return nil, errLightningInvalidPaymentInput
}

func (r *lnurlReviews) clear() {
	r.mu.Lock()
	defer r.mu.Unlock()
	clear(r.entries[:])
	r.next = 0
	r.generation++
}
