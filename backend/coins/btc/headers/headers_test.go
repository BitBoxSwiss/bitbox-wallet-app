// SPDX-License-Identifier: Apache-2.0

package headers

import (
	"bytes"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/blockchain"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/blockchain/mocks"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/db/headersdb"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/ltc"
	btcd "github.com/btcsuite/btcd/blockchain"
	"github.com/btcsuite/btcd/chaincfg/v2"
	"github.com/btcsuite/btcd/wire/v2"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/require"
)

func TestClose(t *testing.T) {
	headers := NewHeaders(
		&chaincfg.TestNet3Params,
		&dbMock{},
		&mocks.BlockchainMock{},
		(&logrus.Logger{}).WithField("group", "headers_test"),
	)
	didFinish := make(chan struct{})
	headers.testDownloadFinished = func() {
		close(didFinish)
	}
	require.NoError(t, headers.Initialize())

	require.NoError(t, headers.Close())
	select {
	case <-didFinish:
	case <-time.After(5 * time.Second):
		require.Fail(t, "did not shut down")
	}

}

// Before the checkpoint, a single tip update can recover from a conflict
// deeper than the reorg limit. The replacement headers remain unverified.
func TestForkBeforeCheckpoint(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		net := &chaincfg.MainNetParams
		log := logrus.New().WithField("test", t.Name())
		db, err := headersdb.NewDB(filepath.Join(t.TempDir(), "headers.bin"), log)
		require.NoError(t, err)
		chain := func(height int, nonce uint32) []*wire.BlockHeader {
			branch := []*wire.BlockHeader{&net.GenesisBlock.Header}
			for i := range height {
				branch = append(branch, &wire.BlockHeader{
					PrevBlock: branch[i].BlockHash(), Bits: net.GenesisBlock.Header.Bits, Nonce: nonce,
				})
			}
			return branch
		}
		branch := chain(reorgLimit+1, 1)
		server := &mocks.BlockchainMock{MockHeaders: func(start, count int) (*blockchain.HeadersResult, error) {
			return &blockchain.HeadersResult{Headers: branch[start:min(len(branch), start+count)], Max: 2016}, nil
		}}
		headers := NewHeaders(net, db, server, log)
		require.NoError(t, headers.Initialize())
		defer func() { require.NoError(t, headers.Close()) }()
		synctest.Wait()
		status, err := headers.Status()
		require.NoError(t, err)
		require.Equal(t, reorgLimit+1, status.Tip)

		branch = chain(reorgLimit+2, 2)
		headers.update(len(branch) - 1)
		synctest.Wait()
		status, err = headers.Status()
		require.NoError(t, err)
		require.Equal(t, len(branch)-1, status.Tip)
		require.Equal(t, branch[status.Tip].BlockHash(), status.TipHashHex.Hash())
		verified, _, err := headers.VerifiedHeaderByHeight(status.Tip)
		require.NoError(t, err)
		require.Nil(t, verified)
	})
}

// A competing branch can replace the active chain only after its headers pass validation
// and its total work exceeds that of the active branch.
func TestForkRequiresMoreValidatedWork(t *testing.T) {
	net := &chaincfg.RegressionNetParams
	log := logrus.New().WithField("test", t.Name())
	db, err := headersdb.NewDB(filepath.Join(t.TempDir(), "headers.bin"), log)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	genesis := &net.GenesisBlock.Header
	next := func(prev *wire.BlockHeader, version int32) *wire.BlockHeader {
		header := &wire.BlockHeader{
			Version: version, PrevBlock: prev.BlockHash(), Bits: prev.Bits,
			Timestamp: prev.Timestamp.Add(time.Minute),
		}
		for {
			hash := header.BlockHash()
			if btcd.HashToBig(&hash).Cmp(btcd.CompactToBig(header.Bits)) <= 0 {
				return header
			}
			header.Nonce++
		}
	}
	active := next(genesis, 1)
	alternate := next(genesis, 2)
	branch := []*wire.BlockHeader{genesis, alternate}
	server := &mocks.BlockchainMock{MockHeaders: func(start, count int) (*blockchain.HeadersResult, error) {
		return &blockchain.HeadersResult{Headers: branch[start:min(len(branch), start+count)], Max: count}, nil
	}}
	headers := NewHeaders(net, db, server, log)
	require.NoError(t, headers.processBatch(db, -1, []*wire.BlockHeader{genesis, active}, 10))
	require.NoError(t, headers.resolveFork())
	at, tip, err := headers.VerifiedHeaderByHeight(1)
	require.NoError(t, err)
	require.Equal(t, active.BlockHash(), at.BlockHash())
	require.Equal(t, 1, tip)

	extension := next(alternate, 2)
	invalid := *extension
	invalid.Bits--
	branch = append(branch, &invalid)
	require.Error(t, headers.resolveFork())
	at, _, err = headers.VerifiedHeaderByHeight(1)
	require.NoError(t, err)
	require.Equal(t, active.BlockHash(), at.BlockHash())

	branch[2] = extension
	require.NoError(t, headers.resolveFork())
	at, tip, err = headers.VerifiedHeaderByHeight(1)
	require.NoError(t, err)
	require.Equal(t, alternate.BlockHash(), at.BlockHash())
	require.Equal(t, 2, tip)
}

// A window lasting exactly the target timespan keeps the previous difficulty.
// Litecoin starts one block earlier after the first retarget.
func TestRetargetWindow(t *testing.T) {
	for _, tc := range []struct {
		net          *chaincfg.Params
		index, first int
	}{
		{&chaincfg.MainNetParams, 2016, 0},
		{&chaincfg.TestNet3Params, 4032, 2016},
		{&ltc.MainNetParams, 2016, 0},
		{&ltc.TestNet4Params, 4032, 2015},
	} {
		first := time.Unix(1000, 0)
		previous := &wire.BlockHeader{Bits: tc.net.PowLimitBits - 1, Timestamp: first.Add(tc.net.TargetTimespan)}
		db := &dbMock{headerByHeight: func(h int) (*wire.BlockHeader, error) {
			require.Equal(t, tc.first, h)
			return &wire.BlockHeader{Timestamp: first}, nil
		}}
		headers := NewHeaders(tc.net, db, nil, nil)
		target, err := headers.getTarget(db, tc.index, &wire.BlockHeader{}, previous)
		require.NoError(t, err)
		require.Equal(t, previous.Bits, btcd.BigToCompact(target))
	}
}

// Both test networks allow a minimum-difficulty block after a delay and restore the
// preceding difficulty when blocks resume. The genesis fixtures exercise each PoW algorithm.
func TestNetworkDifficulty(t *testing.T) {
	for _, net := range []*chaincfg.Params{&chaincfg.TestNet3Params, &ltc.TestNet4Params} {
		t.Run(net.Name, func(t *testing.T) {
			old := &wire.BlockHeader{Bits: net.PowLimitBits - 1}
			previous := &wire.BlockHeader{Bits: net.PowLimitBits, Timestamp: time.Unix(1000, 0)}
			db := &dbMock{headerByHeight: func(h int) (*wire.BlockHeader, error) {
				require.Equal(t, 1, h)
				return old, nil
			}}
			headers := NewHeaders(net, db, nil, nil)
			delayed := &wire.BlockHeader{Timestamp: previous.Timestamp.Add(net.MinDiffReductionTime + time.Second)}
			target, err := headers.getTarget(db, 3, delayed, previous)
			require.NoError(t, err)
			require.Equal(t, net.PowLimitBits, btcd.BigToCompact(target))
			target, err = headers.getTarget(db, 3, previous, previous)
			require.NoError(t, err)
			require.Equal(t, old.Bits, btcd.BigToCompact(target))
			var raw bytes.Buffer
			require.NoError(t, net.GenesisBlock.Header.Serialize(&raw))
			hash := headers.powHash(raw.Bytes())
			require.LessOrEqual(t, btcd.HashToBig(&hash).Cmp(btcd.CompactToBig(net.GenesisBlock.Header.Bits)), 0)
		})
	}
}
