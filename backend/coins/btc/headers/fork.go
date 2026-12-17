// SPDX-License-Identifier: Apache-2.0

package headers

import (
	"math/big"

	"github.com/BitBoxSwiss/bitbox-wallet-app/util/errp"
	btcd "github.com/btcsuite/btcd/blockchain"
	"github.com/btcsuite/btcd/wire/v2"
)

// candidateChain supplies validation history without publishing a competing branch to readers.
type candidateChain struct {
	DBInterface
	start  int
	branch []*wire.BlockHeader
}

func (c *candidateChain) HeaderByHeight(height int) (*wire.BlockHeader, error) {
	if height < c.start {
		return c.DBInterface.HeaderByHeight(height)
	}
	if height-c.start >= len(c.branch) {
		return nil, nil
	}
	return c.branch[height-c.start], nil
}

// resolveFork is called by the single header downloader. A validated chain
// stays active until a replacement passes validation and has more work.
func (headers *Headers) resolveFork() error {
	tip, err := headers.db.Tip()
	if err != nil {
		return err
	}
	start := max(0, tip-reorgLimit+1)
	if cp := headers.checkpoint(); cp != nil {
		if tip < int(cp.Height) {
			// Before the checkpoint the cached headers are unverified.
			// Rewind in batches until the new history connects.
			defer headers.lock.Lock()()
			if headers.closed {
				return nil
			}
			if err := headers.db.RevertTo(start - 1); err != nil {
				return err
			}
			headers.kick()
			return nil
		}
		start = max(start, int(cp.Height)+1)
	}
	oldWork := new(big.Int)
	for h := start; h <= tip; h++ {
		old, err := headers.db.HeaderByHeight(h)
		if err != nil {
			return err
		}
		if old == nil {
			return errp.Newf("missing active header %d", h)
		}
		oldWork.Add(oldWork, btcd.CalcWork(old.Bits))
	}
	candidate := &candidateChain{DBInterface: headers.db, start: start}
	work := new(big.Int)
	common := start - 1
	// Bound the amount staged on behalf of a single server.
	for len(candidate.branch) < 2016+reorgLimit {
		count := min(headers.headersPerBatch, 2016+reorgLimit-len(candidate.branch))
		batch, err := headers.blockchain.Headers(start+len(candidate.branch), count)
		if err != nil {
			return err
		}
		if batch == nil || batch.Max <= 0 || len(batch.Headers) > count {
			return errp.New("invalid fork header batch")
		}
		if len(batch.Headers) == 0 {
			return nil
		}
		for _, header := range batch.Headers {
			height := start + len(candidate.branch)
			if header == nil {
				return errp.New("missing candidate header")
			}
			if err := headers.canConnect(candidate, height, header); err != nil {
				return err
			}
			candidate.branch = append(candidate.branch, header)
			work.Add(work, btcd.CalcWork(header.Bits))
			if height == common+1 && height <= tip {
				active, err := headers.db.HeaderByHeight(height)
				if err != nil {
					return err
				}
				if active != nil && active.BlockHash() == header.BlockHash() {
					common = height
				}
			}
		}
		if work.Cmp(oldWork) > 0 {
			defer headers.lock.Lock()()
			if headers.closed {
				return nil
			}
			if err := headers.db.RevertTo(common); err != nil {
				return err
			}
			defer headers.notifyEvent(EventReorg)
			for i := common + 1 - start; i < len(candidate.branch); i++ {
				if err := headers.db.PutHeader(start+i, candidate.branch[i]); err != nil {
					return err
				}
			}
			headers.kick()
			return headers.db.Flush()
		}
		if len(batch.Headers) < min(count, batch.Max) {
			return nil
		}
	}
	return errp.New("candidate fork exceeds validation window")
}
