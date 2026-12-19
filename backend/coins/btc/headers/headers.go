// SPDX-License-Identifier: Apache-2.0

package headers

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"sync"
	"time"

	_ "embed"

	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/blockchain"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/ltc"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/errp"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/locker"
	"github.com/BitBoxSwiss/block-client-go/electrum/types"
	btcdBlockchain "github.com/btcsuite/btcd/blockchain"
	"github.com/btcsuite/btcd/chaincfg/v2"
	"github.com/btcsuite/btcd/chainhash/v2"
	"github.com/btcsuite/btcd/wire/v2"
	"github.com/sirupsen/logrus"
	"golang.org/x/crypto/scrypt"
)

const reorgLimit = 100

//go:embed checkpoints.json
var checkpointsJSONRaw []byte

var checkpointsByNet = mustLoadCheckpoints(checkpointsJSONRaw)

func mustLoadCheckpoints(jsonRaw []byte) map[wire.BitcoinNet]*chaincfg.Checkpoint {
	var file CheckpointsJSONFile
	if err := json.Unmarshal(jsonRaw, &file); err != nil {
		panic(errp.WithStack(err))
	}

	mustUnhex := func(s string) *chainhash.Hash {
		hash, err := chainhash.NewHashFromStr(s)
		if err != nil {
			panic(err)
		}
		return hash
	}

	mustCheckpoint := func(label string, checkpoint CheckpointJSON) *chaincfg.Checkpoint {
		if checkpoint.Height <= 0 {
			panic(errp.Newf("invalid checkpoint height for %s: %d", label, checkpoint.Height))
		}
		if checkpoint.Hash == "" {
			panic(errp.Newf("missing checkpoint hash for %s", label))
		}
		return &chaincfg.Checkpoint{
			Height: checkpoint.Height,
			Hash:   mustUnhex(checkpoint.Hash),
		}
	}

	return map[wire.BitcoinNet]*chaincfg.Checkpoint{
		chaincfg.MainNetParams.Net:  mustCheckpoint("btc/mainnet", file.BTC.Mainnet),
		chaincfg.TestNet3Params.Net: mustCheckpoint("btc/testnet3", file.BTC.Testnet3),
		ltc.MainNetParams.Net:       mustCheckpoint("ltc/mainnet", file.LTC.Mainnet),
		ltc.TestNet4Params.Net:      mustCheckpoint("ltc/testnet4", file.LTC.Testnet4),
	}
}

// Event instances are sent to the onEvent callback.
type Event string

const (
	// EventSyncing is fired when the headers are syncing (a batch was downloaded but more are
	// coming). At the end, EventSynced is fired.
	EventSyncing Event = "syncing"
	// EventSynced is fired when the headers finished syncing.
	EventSynced Event = "synced"
	// EventNewTip is fired when a new tip is known.
	EventNewTip Event = "newTip"
	// EventReorg is emitted when a competing chain replaces active headers.
	EventReorg Event = "reorg"
)

// Interface represents the public API of this package.
//
//go:generate mockery --name Interface
type Interface interface {
	Close() error
	Initialize() error
	SubscribeEvent(f func(Event)) func()
	VerifiedHeaderByHeight(int) (*wire.BlockHeader, int, error)
	HeaderByHeight(int) (*wire.BlockHeader, error)
	TipHeight() int
	Status() (*Status, error)
}

// Headers manages syncing blockchain headers.
type Headers struct {
	log *logrus.Entry

	net             *chaincfg.Params
	db              DBInterface
	blockchain      blockchain.Interface
	headersPerBatch int
	lock            locker.Locker
	// targetHeight is the potential tip height we are syncing up to.
	targetHeight int
	// tipAtInitTime is the tip at init time, i.e. the last tip known, loaded from the DB. It is
	// used to show the sync progress since the last time (catch up).
	tipAtInitTime int
	kickChan      chan struct{}
	quitChan      chan struct{}

	eventMu        sync.Mutex
	eventCallbacks []func(Event)

	closed bool

	// Only for testing, must be nil in production.
	testDownloadFinished func()
}

// Status represents the syncing status.
type Status struct {
	TipAtInitTime int `json:"tipAtInitTime"`
	Tip           int `json:"tip"`
	// Only well defined if Tip >= 0
	TipHashHex   blockchain.TXHash `json:"tipHashHex"`
	TargetHeight int               `json:"targetHeight"`
}

// NewHeaders creates a new Headers instance.
func NewHeaders(
	net *chaincfg.Params,
	db DBInterface,
	blockchain blockchain.Interface,
	log *logrus.Entry) *Headers {
	return &Headers{
		log: log,

		net:        net,
		db:         db,
		blockchain: blockchain,
		// We start with a small batch size and increase to the maximum allowed one with the first
		// response.
		headersPerBatch: 10,
		targetHeight:    0,
		tipAtInitTime:   0,
		kickChan:        make(chan struct{}, 1),
		quitChan:        make(chan struct{}),

		eventCallbacks: []func(Event){},
	}
}

// checkpoint returns the latest checkpoint for the current chain.
func (headers *Headers) checkpoint() *chaincfg.Checkpoint {
	// We define our own checkpoints over using headers.net.Checkpoints, because they are defined in
	// the vendored btcd dep, and we want to control it. Furthermore, the chaincfg.Params are evil
	// globals registered in the lib's `init()`, so we can't replicate the instances ourselves.

	checkpoint, ok := checkpointsByNet[headers.net.Net]
	if !ok {
		return nil
	}
	return checkpoint
}

// SubscribeEvent subscribes to header events. The provided callback will be notified of events. The
// returned function unsubscribes.
func (headers *Headers) SubscribeEvent(f func(event Event)) func() {
	headers.eventMu.Lock()
	defer headers.eventMu.Unlock()
	headers.eventCallbacks = append(headers.eventCallbacks, f)
	index := len(headers.eventCallbacks) - 1
	return func() {
		headers.eventMu.Lock()
		defer headers.eventMu.Unlock()
		headers.eventCallbacks[index] = nil
	}
}

// TipHeight returns the advertised target for legacy history.
func (headers *Headers) TipHeight() int {
	defer headers.lock.RLock()()
	return headers.targetHeight
}

// ValidateCache checks the portion of a historical header file beyond the trusted checkpoint
// before adopting it under the current validation rules.
func (headers *Headers) ValidateCache() error {
	tip, err := headers.db.Tip()
	if err != nil {
		return err
	}
	start := 0
	if cp := headers.checkpoint(); cp != nil {
		if tip < int(cp.Height) {
			return nil
		}
		checkpoint, err := headers.db.HeaderByHeight(int(cp.Height))
		if err != nil {
			return err
		}
		if checkpoint == nil || checkpoint.BlockHash() != *cp.Hash {
			return headers.db.RevertTo(-1)
		}
		start = int(cp.Height) + 1
	}
	for h := start; h <= tip; h++ {
		header, err := headers.db.HeaderByHeight(h)
		if err != nil {
			return err
		}
		if header == nil || headers.canConnect(headers.db, h, header) != nil {
			return headers.db.RevertTo(h - 1)
		}
	}
	return nil
}

// Initialize starts the syncing process.
func (headers *Headers) Initialize() error {
	tip, err := headers.db.Tip()
	if err != nil {
		return err
	}
	if cp := headers.checkpoint(); cp != nil && tip >= int(cp.Height) {
		stored, err := headers.db.HeaderByHeight(int(cp.Height))
		if err != nil {
			return err
		}
		if stored == nil || stored.BlockHash() != *cp.Hash {
			if err := headers.db.RevertTo(-1); err != nil {
				return err
			}
			tip = -1
		}
	}
	headers.tipAtInitTime = tip
	headers.log.Infof("last tip loaded: %d", headers.tipAtInitTime)
	go headers.download()
	go headers.blockchain.HeadersSubscribe(
		func(header *types.Header) {
			if header != nil && header.Height >= 0 {
				headers.update(header.Height)
			}
		},
	)
	headers.kick()
	return nil
}

func (headers *Headers) download() {
	defer func() {
		// Only for testing.
		if headers.testDownloadFinished != nil {
			headers.testDownloadFinished()
		}
	}()

	defer headers.log.Debug("stopped downloading")

	downloadAndProcessBatch := func() {
		db := headers.db
		tip, err := db.Tip()
		if err != nil {
			return
		}
		headersResult, err := headers.blockchain.Headers(tip+1, headers.headersPerBatch)
		if err != nil {
			headers.log.WithError(err).Error("blockchain.Headers")
			return
		}
		if headersResult == nil || headersResult.Max < 1 || len(headersResult.Headers) > headers.headersPerBatch {
			headers.log.Warn("Invalid header batch")
			return
		}
		// A shorter branch can have more work after a retarget. When the server has no
		// extension, compare its announced tip before considering a replacement.
		target := headers.TipHeight()
		if len(headersResult.Headers) == 0 && target <= tip && tip-target < reorgLimit {
			atTarget, err := headers.blockchain.Headers(target, 1)
			if err != nil || atTarget == nil || len(atTarget.Headers) != 1 || atTarget.Headers[0] == nil {
				return
			}
			active, err := db.HeaderByHeight(target)
			if err != nil || active == nil {
				return
			}
			if active.BlockHash() != atTarget.Headers[0].BlockHash() {
				if err := headers.resolveFork(); err != nil {
					headers.log.WithError(err).Error("checking competing header chain")
				}
				return
			}
		}
		unlock := headers.lock.Lock()
		if headers.closed {
			unlock()
			return
		}
		err = headers.processBatch(db, tip, headersResult.Headers, headersResult.Max)
		unlock()
		if errp.Cause(err) == errPrevHash {
			err = headers.resolveFork()
		}
		if err != nil {
			headers.log.WithError(err).Error("processing headers")
		}
	}

	for {
		select {
		case <-headers.quitChan:
			return
		default:
			select {
			case <-headers.quitChan:
				return
			case <-headers.kickChan:
				downloadAndProcessBatch()
			}
		}
	}
}

var errPrevHash = errors.New("header prevhash does not match")

func (headers *Headers) getTarget(db DBInterface, index int, header, previous *wire.BlockHeader) (*big.Int, error) {
	targetTimespan := int64(headers.net.TargetTimespan / time.Second)
	targetTimePerBlock := int64(headers.net.TargetTimePerBlock / time.Second)
	blocksPerRetarget := int(targetTimespan / targetTimePerBlock)
	if headers.net.PoWNoRetargeting {
		return btcdBlockchain.CompactToBig(previous.Bits), nil
	}
	if index%blocksPerRetarget != 0 {
		if headers.net.ReduceMinDifficulty {
			if header.Timestamp.After(previous.Timestamp.Add(headers.net.MinDiffReductionTime)) {
				return btcdBlockchain.CompactToBig(headers.net.PowLimitBits), nil
			}
			for h := index - 1; h%blocksPerRetarget != 0 && previous.Bits == headers.net.PowLimitBits; h-- {
				var err error
				previous, err = db.HeaderByHeight(h - 1)
				if err != nil {
					return nil, err
				}
				if previous == nil {
					return nil, errp.New("missing difficulty history")
				}
			}
		}
		return btcdBlockchain.CompactToBig(previous.Bits), nil
	}
	chunkIndex := index/blocksPerRetarget - 1
	firstIndex := chunkIndex * blocksPerRetarget
	litecoin := headers.net.Net == ltc.MainNetParams.Net || headers.net.Net == ltc.TestNet4Params.Net
	if litecoin && chunkIndex > 0 {
		// Litecoin includes the last block of the previous window to fix a time warp attack:
		// https://litecoin.info/index.php/Time_warp_attack#cite_note-2
		firstIndex--
	}
	first, err := db.HeaderByHeight(firstIndex)
	if err != nil {
		return nil, err
	}
	if first == nil {
		return nil, errp.Newf("header at %d not found", firstIndex)
	}
	lastIndex := (chunkIndex+1)*blocksPerRetarget - 1
	last, err := db.HeaderByHeight(lastIndex)
	if err != nil {
		return nil, err
	}
	if last == nil {
		return nil, errp.Newf("header at %d not found", lastIndex)
	}
	lastTarget := btcdBlockchain.CompactToBig(last.Bits)
	timespan := last.Timestamp.Unix() - first.Timestamp.Unix()

	minRetargetTimespan := targetTimespan / headers.net.RetargetAdjustmentFactor
	maxRetargetTimespan := targetTimespan * headers.net.RetargetAdjustmentFactor
	if timespan < minRetargetTimespan {
		timespan = minRetargetTimespan
	} else if timespan > maxRetargetTimespan {
		timespan = maxRetargetTimespan
	}
	// Litecoin Core scales large targets before the calculation and restores the bit after division.
	shift := litecoin && lastTarget.BitLen() >= headers.net.PowLimit.BitLen()
	if shift {
		lastTarget.Rsh(lastTarget, 1)
	}
	newTarget := new(big.Int).Mul(lastTarget, big.NewInt(timespan))
	newTarget.Div(newTarget, big.NewInt(targetTimespan))
	if shift {
		newTarget.Lsh(newTarget, 1)
	}
	if newTarget.Cmp(headers.net.PowLimit) > 0 {
		newTarget.Set(headers.net.PowLimit)
	}
	return newTarget, nil
}

func (headers *Headers) powHash(msg []byte) chainhash.Hash {
	switch headers.net.Net {
	case chaincfg.MainNetParams.Net, chaincfg.TestNet3Params.Net, chaincfg.RegressionNetParams.Net:
		return chainhash.DoubleHashH(msg)
	case ltc.MainNetParams.Net, ltc.TestNet4Params.Net:
		const (
			N = 1024
			r = 1
			p = 1
		)
		hashBytes, err := scrypt.Key(msg, msg, N, r, p, 32)
		if err != nil {
			panic(errp.WithStack(err))
		}
		hash := chainhash.Hash{}
		if err := hash.SetBytes(hashBytes); err != nil {
			panic(errp.WithStack(err))
		}
		return hash
	default:
		panic("unsupported coin")
	}
}

func (headers *Headers) canConnect(db DBInterface, tip int, header *wire.BlockHeader) error {
	if tip == 0 {
		if header.BlockHash() != *headers.net.GenesisHash {
			return errp.Newf("wrong genesis hash, got %s, expected %s",
				header.BlockHash(), *headers.net.GenesisHash)
		}
	} else {
		previousHeader, err := db.HeaderByHeight(tip - 1)
		if err != nil {
			return err
		}
		if previousHeader == nil {
			return errp.Newf("header at %d not found", tip-1)
		}
		prevBlock := previousHeader.BlockHash()
		if header.PrevBlock != prevBlock {
			return errp.Wrap(errPrevHash,
				fmt.Sprintf("%s (%d) does not connect to %s (%d)",
					header.PrevBlock, tip, prevBlock, tip-1))
		}

		lastCheckpoint := headers.checkpoint()
		if lastCheckpoint != nil && tip == int(lastCheckpoint.Height) {
			if *lastCheckpoint.Hash != header.BlockHash() {
				return errp.Newf("checkpoint mismatch at %d. Expected %s, got %s",
					tip, lastCheckpoint.Hash, header.BlockHash())
			}
			headers.log.Infof("checkpoint at %d matches", tip)
		}
		// Check Difficulty, PoW.
		if lastCheckpoint == nil || tip > int(lastCheckpoint.Height) {
			if header.Timestamp.After(time.Now().Add(2 * time.Hour)) {
				return errp.New("header timestamp too far in future")
			}
			times := make([]int64, 0, min(tip, 11))
			for h := tip - 1; h >= max(0, tip-11); h-- {
				prev, err := db.HeaderByHeight(h)
				if err != nil {
					return err
				}
				if prev == nil {
					return errp.New("missing median time history")
				}
				times = append(times, prev.Timestamp.Unix())
			}
			slices.Sort(times)
			if header.Timestamp.Unix() <= times[len(times)/2] {
				return errp.New("header timestamp below median")
			}
			newTarget, err := headers.getTarget(db, tip, header, previousHeader)
			if err != nil {
				return err
			}
			if header.Bits != btcdBlockchain.BigToCompact(newTarget) {
				return errp.Newf("header %d has an unexpected difficulty", tip)
			}
			headerSerialized := &bytes.Buffer{}
			if err := header.BtcEncode(headerSerialized, 0, wire.BaseEncoding); err != nil {
				panic(errp.WithStack(err))
			}
			powHash := headers.powHash(headerSerialized.Bytes())
			proofOfWork := btcdBlockchain.HashToBig(&powHash)
			if proofOfWork.Cmp(btcdBlockchain.CompactToBig(header.Bits)) > 0 {
				return errp.Newf("header %d, %s has insufficient proof of work.", tip, powHash)
			}
		}
	}
	return nil
}

func (headers *Headers) notifyEvent(event Event) {
	headers.eventMu.Lock()
	callbacks := slices.Clone(headers.eventCallbacks)
	headers.eventMu.Unlock()
	for _, f := range callbacks {
		if f != nil {
			go f(event)
		}
	}
}

func (headers *Headers) processBatch(
	db DBInterface, tip int, blockHeaders []*wire.BlockHeader, max int) error {
	for _, header := range blockHeaders {
		if header == nil {
			return errp.New("missing block header")
		}
		err := headers.canConnect(db, tip+1, header)
		if err != nil {
			return errp.WithMessage(err, "can't connect header, unexpected blockchain reply")
		}
		tip++
		if err := db.PutHeader(tip, header); err != nil {
			return err
		}
	}
	if err := db.Flush(); err != nil {
		// Ignore error, not critical.
		headers.log.WithError(err).Error("Failed to flush")
	}
	if len(blockHeaders) == min(max, headers.headersPerBatch) {
		// Received max number of headers per batch, so there might be more.
		headers.kick()
		headers.log.Debugf("Syncing headers; tip: %d", tip)
		headers.notifyEvent(EventSyncing)
	} else if len(blockHeaders) != 0 {
		headers.log.Debugf("Synced headers; tip: %d", tip)
		headers.notifyEvent(EventSynced)
	}
	headers.headersPerBatch = min(max, 2016)
	return nil
}

// VerifiedHeaderByHeight returns the header at the given height. Returns nil if the headers are not synced
// up to this height yet OR if the headers are not synced up to the latest checkpoint yet.
func (headers *Headers) VerifiedHeaderByHeight(height int) (*wire.BlockHeader, int, error) {
	defer headers.lock.RLock()()

	tip, err := headers.db.Tip()
	if err != nil {
		return nil, -1, err
	}

	checkpoint := headers.checkpoint()
	if checkpoint != nil && tip < int(checkpoint.Height) {
		return nil, -1, nil
	}

	if height < 0 || height > tip {
		return nil, tip, nil
	}
	header, err := headers.db.HeaderByHeight(height)
	return header, tip, err
}

// HeaderByHeight returns the header at the given height. Returns nil if the headers are not synced
// up to this height yet.
func (headers *Headers) HeaderByHeight(height int) (*wire.BlockHeader, error) {
	defer headers.lock.RLock()()
	return headers.db.HeaderByHeight(height)
}

func (headers *Headers) kick() {
	select {
	case headers.kickChan <- struct{}{}:
	default:
	}
}

// update should be called when there is a new header.
func (headers *Headers) update(blockHeight int) {
	headers.log.Debugf("new target %d", blockHeight)
	unlock := headers.lock.Lock()
	headers.targetHeight = blockHeight
	unlock()
	headers.kick()
	headers.notifyEvent(EventNewTip)
}

// Status returns the current sync status.
func (headers *Headers) Status() (*Status, error) {
	defer headers.lock.RLock()()
	tip, err := headers.db.Tip()
	if err != nil {
		return nil, err
	}
	header, err := headers.db.HeaderByHeight(tip)
	if err != nil {
		return nil, err
	}
	if header == nil && tip >= 0 {
		return nil, errp.Newf("header at %d not found", tip)
	}
	var tipHashHex blockchain.TXHash
	if header != nil {
		tipHashHex = blockchain.TXHash(header.BlockHash())
	}
	return &Status{
		TipAtInitTime: headers.tipAtInitTime,
		Tip:           tip,
		TargetHeight:  headers.targetHeight,
		TipHashHex:    tipHashHex,
	}, nil
}

// Close shuts down the downloading goroutine and closes the database.
func (headers *Headers) Close() error {
	defer headers.lock.Lock()()
	close(headers.quitChan)
	headers.closed = true
	return headers.db.Close()
}
