// SPDX-License-Identifier: Apache-2.0

package headers

import (
	"testing"
	"time"

	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/blockchain/mocks"
	"github.com/btcsuite/btcd/chaincfg/v2"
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

// An early tip can arrive as accounts register or remove listeners. Reading
// the tip and managing listeners must also work during a header download.
func TestConcurrentTipAndSubscriptions(t *testing.T) {
	headers := NewHeaders(&chaincfg.TestNet3Params, &dbMock{}, &mocks.BlockchainMock{}, logrus.New().WithField("group", "headers"))
	defer headers.lock.Lock()()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for height := 1; height <= 50; height++ {
			headers.update(height)
		}
	}()
	for range 50 {
		unsubscribe := headers.SubscribeEvent(func(Event) { headers.TipHeight() })
		unsubscribe()
	}
	<-done
	require.Equal(t, 50, headers.TipHeight())
}
