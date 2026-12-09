// SPDX-License-Identifier: Apache-2.0

package backend

import (
	"fmt"
	"io"
	"math"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/accounts"
	accountsMocks "github.com/BitBoxSwiss/bitbox-wallet-app/backend/accounts/mocks"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/coin"
	coinMock "github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/coin/mocks"
	configpkg "github.com/BitBoxSwiss/bitbox-wallet-app/backend/config"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/rates"
	"github.com/stretchr/testify/require"
)

func TestChartCoinCodesIncludesBitcoinForLightning(t *testing.T) {
	b := newBackend(t, testnetDisabled, regtestDisabled)
	defer b.Close()

	require.NoError(t, b.lightning.SetAccount(&configpkg.LightningAccountConfig{
		Seed:            "test mnemonic",
		RootFingerprint: []byte{0xde, 0xad, 0xbe, 0xef},
		Code:            "v0-deadbeef-ln-0",
		Number:          0,
	}))

	require.Equal(t, []string{string(coin.CodeBTC)}, b.chartCoinCodes(b.Accounts()))
}

func TestCalculateMoneyWeightedReturnNoCashFlows(t *testing.T) {
	startTime := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	endTime := startTime.Add(24 * time.Hour)
	// One of the bracket search's doubled step sizes, to exercise roots found
	// exactly at a sampled point.
	const exactSearchLogReturn = 0.16

	for _, test := range []struct {
		name        string
		endingValue float64
		expected    float64
	}{
		{name: "zero return", endingValue: 100, expected: 0},
		{name: "positive return", endingValue: 110, expected: 0.1},
		{name: "negative return", endingValue: 75, expected: -0.25},
		{
			name:        "exact positive search point",
			endingValue: 100 * math.Exp(exactSearchLogReturn),
			expected:    math.Expm1(exactSearchLogReturn),
		},
		{
			name:        "exact negative search point",
			endingValue: 100 * math.Exp(-exactSearchLogReturn),
			expected:    math.Expm1(-exactSearchLogReturn),
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			result := calculateMoneyWeightedReturn(100, test.endingValue, startTime, endTime, nil)

			require.NotNil(t, result)
			require.InDelta(t, test.expected, *result, 1e-12)
		})
	}
}

func TestSolveChartMoneyWeightedReturnExpandsSearchInBothDirections(t *testing.T) {
	// In terms of y = exp(logReturn/3), this equation has roots at 0.9, 1.5,
	// and 2. The negative-return root at y=0.9 is bracketed before either
	// positive-return root when the search expands in both directions.
	result := solveChartMoneyWeightedReturn(
		1,
		2.7,
		[]chartWeightedCashFlow{
			{Value: -4.4, RemainingWeight: 2.0 / 3.0},
			{Value: 6.15, RemainingWeight: 1.0 / 3.0},
		},
	)

	require.NotNil(t, result)
	require.InDelta(t, -0.271, *result, 1e-12)
}

func TestCalculateMoneyWeightedReturnWithCashFlows(t *testing.T) {
	startTime := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	endTime := startTime.Add(24 * time.Hour)
	cashFlows := []chartCashFlow{
		{
			Time:           startTime.Add(12 * time.Hour),
			Value:          50,
			ValueAvailable: true,
		},
	}

	result := calculateMoneyWeightedReturn(100, 300, startTime, endTime, cashFlows)

	require.NotNil(t, result)
	require.InDelta(t, 1.25, *result, 1e-12)
}

func TestCalculateMoneyWeightedReturnClampsFutureCashFlowsToEndTime(t *testing.T) {
	startTime := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	endTime := startTime.Add(24 * time.Hour)

	for _, test := range []struct {
		name           string
		beginningValue float64
		endingValue    float64
		cashFlowValue  float64
	}{
		{name: "deposit", beginningValue: 100, endingValue: 200, cashFlowValue: 100},
		{name: "withdrawal", beginningValue: 200, endingValue: 100, cashFlowValue: -100},
	} {
		t.Run(test.name, func(t *testing.T) {
			result := calculateMoneyWeightedReturn(
				test.beginningValue,
				test.endingValue,
				startTime,
				endTime,
				[]chartCashFlow{
					{
						Time:           endTime.Add(time.Hour),
						Value:          test.cashFlowValue,
						ValueAvailable: true,
					},
				},
			)

			require.NotNil(t, result)
			require.InDelta(t, 0, *result, 1e-12)
		})
	}
}

// Current daily and hourly periods contain only the latest available balance, including pending sends.
func TestChartDataUsesAvailableBalanceForCurrentPeriod(t *testing.T) {
	backend := newBackend(t, testnetDisabled, regtestDisabled)
	backend.ratesUpdater.Stop()
	backend.ratesUpdater = rates.MockRateUpdater()
	defer backend.Close()

	timeAt := func(t time.Time) *time.Time { return &t }
	confirmedAt := time.Unix(1598918700, 0)
	unconfirmedAt := confirmedAt.Add(time.Hour)
	txs := accounts.NewOrderedTransactions([]*accounts.TransactionData{
		{
			Timestamp: timeAt(confirmedAt),
			Height:    10,
			Type:      accounts.TxTypeReceive,
			Amount:    coin.NewAmountFromInt64(100000000),
		},
		{
			CreatedTimestamp: timeAt(unconfirmedAt),
			Height:           0,
			Type:             accounts.TxTypeSend,
			Amount:           coin.NewAmountFromInt64(25000000),
			Status:           accounts.TxStatusPending,
		},
	})

	availableBalance := int64(75000000)
	setChartTestAccount(t, backend, txs, &availableBalance)

	chart, err := backend.ChartData(false)

	require.NoError(t, err)
	require.NotNil(t, chart.Total)
	require.InDelta(t, 15.75, *chart.Total, 1e-12)

	// Satoshi history is fresh, so both series can include a live endpoint.
	appConfig := backend.Config().AppConfig()
	appConfig.Backend.MainFiat = rates.SAT.String()
	require.NoError(t, backend.Config().SetAppConfig(appConfig))
	backend.ratesUpdater.LatestPrice()["BTC"][rates.SAT.String()] = 100000000
	confirmedAt = time.Now().Add(-90 * time.Minute)
	txs[1].Timestamp = &confirmedAt

	for _, balance := range []int64{75000000, 50000000} {
		availableBalance = balance
		chart, err = backend.ChartData(true)
		require.NoError(t, err)
		require.False(t, chart.DataMissing)
		require.True(t, chart.IsUpToDate)
		require.InDelta(t, float64(balance), *chart.Total, 1e-12)
		for _, series := range []struct {
			entries  []ChartEntry
			interval time.Duration
		}{
			{entries: chart.DataDaily, interval: 24 * time.Hour},
			{entries: chart.DataHourly, interval: time.Hour},
		} {
			require.NotEmpty(t, series.entries)
			latest := series.entries[len(series.entries)-1]
			currentPeriod := time.Unix(latest.Time, 0).Truncate(series.interval).Unix()
			currentCount := 0
			for _, entry := range series.entries {
				if entry.Time >= currentPeriod {
					currentCount++
				} else {
					require.Equal(t, int64(series.interval/time.Second)-1, entry.Time%int64(series.interval/time.Second))
				}
			}
			require.Equal(t, 1, currentCount)
			require.InDelta(t, float64(balance), latest.Value, 1e-12)
		}
		require.Len(t, chart.TransactionMarkers.Daily, 1)
		require.Len(t, chart.TransactionMarkers.Hourly, 1)
	}
}

func setChartTestAccount(t *testing.T, backend *Backend, txs accounts.OrderedTransactions, availableBalance *int64) {
	t.Helper()
	accountConfig := &accounts.AccountConfig{
		Code:        "chart-test-btc",
		RateUpdater: backend.ratesUpdater,
	}
	require.NoError(t, backend.accountsDB.Update(func(cfg *configpkg.AccountsConfig) error {
		cfg.Accounts = append(cfg.Accounts, &configpkg.Account{
			Code:                accountConfig.Code,
			CoinCode:            coin.CodeBTC,
			HiddenBecauseUnused: true,
		})
		return nil
	}))
	account := &accountsMocks.InterfaceMock{
		BalanceFunc: func() (*accounts.Balance, error) {
			return accounts.NewBalance(coin.NewAmountFromInt64(*availableBalance), coin.NewAmountFromInt64(0)), nil
		},
		CloseFunc: func() {},
		CoinFunc: func() coin.Coin {
			return backend.coins[coin.CodeBTC]
		},
		ConfigFunc: func() *accounts.AccountConfig {
			return accountConfig
		},
		FatalErrorFunc: func() bool {
			return false
		},
		InitializeFunc: func() error {
			return nil
		},
		TransactionsFunc: func() (accounts.OrderedTransactions, error) {
			return txs, nil
		},
	}
	backend.accounts = accountRegistry{accounts: AccountsList{account}}
}

// Delayed and stale quotes preserve closes, live points, and dot anchors without counting an account twice at the cutoff.
func TestChartDataUsesLatestRatesForRecentCloses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		time.Sleep(10 * time.Minute)
		backend := newBackend(t, testnetDisabled, regtestDisabled)
		defer backend.Close()
		backend.ratesUpdater.Stop()
		now := time.Now()
		latestQuote := now.Add(-20 * time.Minute)
		earliestQuote := latestQuote.AddDate(0, 0, -8)
		backend.ratesUpdater = rates.NewRateUpdater(&http.Client{Transport: swapQuoteTransport(func(request *http.Request) (*http.Response, error) {
			from, _ := strconv.ParseInt(request.URL.Query().Get("from"), 10, 64)
			to, _ := strconv.ParseInt(request.URL.Query().Get("to"), 10, 64)
			body := `{"prices":[]}`
			if from <= latestQuote.Unix() && to >= earliestQuote.Unix() {
				body = fmt.Sprintf(`{"prices":[[%d,20],[%d,20]]}`, earliestQuote.UnixMilli(), latestQuote.UnixMilli())
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
		})}, t.TempDir())
		backend.ratesUpdater.LatestPrice()["BTC"] = map[string]float64{"USD": 21}
		backend.ratesUpdater.ReconfigureHistory([]string{"btc"}, []string{"USD"})
		require.Eventually(t, func() bool {
			return backend.ratesUpdater.HistoryLatestTimestamp("btc", "USD").Equal(latestQuote)
		}, time.Second, time.Millisecond)

		firstDeposit := latestQuote.Add(-10 * time.Minute)
		lateDeposit := latestQuote.Add(5 * time.Minute)
		currentDeposit := now.Add(-5 * time.Minute)
		txs := accounts.NewOrderedTransactions([]*accounts.TransactionData{
			{Timestamp: &firstDeposit, Height: 1, Type: accounts.TxTypeReceive, Amount: coin.NewAmountFromInt64(100000000)},
			{Timestamp: &lateDeposit, Height: 2, Type: accounts.TxTypeReceive, Amount: coin.NewAmountFromInt64(100000000)},
			{Timestamp: &currentDeposit, Height: 3, Type: accounts.TxTypeReceive, Amount: coin.NewAmountFromInt64(100000000)},
		})
		availableBalance := int64(300000000)
		setChartTestAccount(t, backend, txs, &availableBalance)

		chart, err := backend.ChartData(true)
		require.NoError(t, err)
		require.False(t, chart.DataMissing)
		require.True(t, chart.IsUpToDate)
		require.Equal(t, latestQuote.UnixMilli(), chart.LastTimestamp)
		for _, series := range []struct {
			entries  []ChartEntry
			markers  []ChartTransactionMarker
			interval time.Duration
		}{
			{entries: chart.DataDaily, markers: chart.TransactionMarkers.Daily, interval: 24 * time.Hour},
			{entries: chart.DataHourly, markers: chart.TransactionMarkers.Hourly, interval: time.Hour},
		} {
			boundary := now.Truncate(series.interval)
			require.GreaterOrEqual(t, len(series.entries), 2)
			closing := series.entries[len(series.entries)-2]
			require.Equal(t, boundary.Add(-time.Nanosecond).Unix(), closing.Time)
			require.Equal(t, 42.0, closing.Value)
			currentCount := 0
			for _, entry := range series.entries {
				if entry.Time >= boundary.Unix() {
					currentCount++
				}
			}
			require.Equal(t, 1, currentCount)
			require.Equal(t, 63.0, series.entries[len(series.entries)-1].Value)
			markers := map[int64]ChartTransactionMarker{}
			for _, marker := range series.markers {
				markers[marker.Time] = marker
			}
			closingMarker, ok := markers[boundary.Add(-series.interval).Unix()]
			require.True(t, ok)
			require.Greater(t, closingMarker.Receive.Count, 0)
			currentMarker, ok := markers[boundary.Unix()]
			require.True(t, ok)
			require.Equal(t, 1, currentMarker.Receive.Count)
		}
		require.NotNil(t, chart.Performance.All.MoneyWeightedReturn)
		require.NotNil(t, chart.Performance.Week.MoneyWeightedReturn)
		require.Greater(t, *chart.Performance.All.MoneyWeightedReturn, 0.0)
		require.Greater(t, *chart.Performance.Week.MoneyWeightedReturn, 0.0)

		// A stale cutoff uses its historical balance and rate, including dots for transactions on either side within the same period.
		time.Sleep(3 * time.Hour)
		chart, err = backend.ChartData(true)
		require.NoError(t, err)
		require.False(t, chart.DataMissing)
		require.False(t, chart.IsUpToDate)
		require.Equal(t, latestQuote.UnixMilli(), chart.LastTimestamp)
		require.NotNil(t, chart.TransactionMarkers)
		for _, series := range []struct {
			entries  []ChartEntry
			markers  []ChartTransactionMarker
			interval time.Duration
		}{
			{entries: chart.DataDaily, markers: chart.TransactionMarkers.Daily, interval: 24 * time.Hour},
			{entries: chart.DataHourly, markers: chart.TransactionMarkers.Hourly, interval: time.Hour},
		} {
			require.Len(t, series.entries, 2)
			require.Equal(t, latestQuote.Truncate(series.interval).Add(-time.Nanosecond).Unix(), series.entries[0].Time)
			require.Zero(t, series.entries[0].Value)
			latest := series.entries[len(series.entries)-1]
			require.Equal(t, latestQuote.Unix(), latest.Time)
			require.Equal(t, 20.0, latest.Value)
			for _, entry := range series.entries {
				require.LessOrEqual(t, entry.Time, latestQuote.Unix())
			}
			require.Contains(t, series.markers, ChartTransactionMarker{
				Time:    latestQuote.Truncate(series.interval).Unix(),
				Receive: ChartTransactionMarkerAmount{Count: 2},
			})
		}
		require.Nil(t, chart.Performance.All.MoneyWeightedReturn)
		require.Nil(t, chart.Performance.Week.MoneyWeightedReturn)

		// Each account contributes once at a shared cutoff, including a cutoff already sampled as a daily and hourly close.
		for _, cutoff := range []time.Time{latestQuote, latestQuote.Truncate(24 * time.Hour).Add(-time.Nanosecond)} {
			daily := map[int64]RatChartEntry{}
			hourly := map[int64]RatChartEntry{}
			for _, amount := range []int64{100000000, 200000000} {
				depositAt := cutoff.Add(-time.Hour)
				accountTxs := accounts.NewOrderedTransactions([]*accounts.TransactionData{
					{Timestamp: &depositAt, Height: 1, Type: accounts.TxTypeReceive, Amount: coin.NewAmountFromInt64(amount)},
				})
				asset := backend.coins[coin.CodeBTC]
				missing, err := backend.addTxsToChart(asset, coin.CodeBTC, "USD", coin.DecimalsExp(asset, false), accountTxs, cutoff, true, daily, hourly)
				require.NoError(t, err)
				require.False(t, missing)
			}
			require.Equal(t, big.NewRat(60, 1), daily[cutoff.Unix()].RatValue)
			require.Equal(t, big.NewRat(60, 1), hourly[cutoff.Unix()].RatValue)
		}
	})
}

// Unpriced holdings must report missing data without adding a false zero, while a genuine zero stays valid.
func TestAddChartDataHandlesUnavailableRates(t *testing.T) {
	backend := newBackend(t, testnetDisabled, regtestDisabled)
	defer backend.Close()
	backend.ratesUpdater.Stop()
	backend.ratesUpdater = rates.MockRateUpdater()
	for _, test := range []struct {
		name          string
		age           time.Duration
		latestMissing bool
		amount        int64
		wantMissing   bool
		wantValue     int64
	}{
		{name: "recent fallback", age: time.Minute, amount: 100000000, wantValue: 30},
		{name: "too old", age: 3 * time.Hour, amount: 100000000, wantMissing: true, wantValue: 9},
		{name: "latest absent", age: time.Minute, latestMissing: true, amount: 100000000, wantMissing: true, wantValue: 9},
		{name: "zero without rate", age: 3 * time.Hour, latestMissing: true, wantValue: 9},
	} {
		t.Run(test.name, func(t *testing.T) {
			backend.ratesUpdater.LatestPrice()["BTC"]["USD"] = 21
			if test.latestMissing {
				delete(backend.ratesUpdater.LatestPrice()["BTC"], "USD")
			}
			at := time.Now().Add(-test.age)
			entries := map[int64]RatChartEntry{at.Unix(): {RatValue: big.NewRat(9, 1)}}
			missing := backend.addChartData(backend.coins[coin.CodeBTC], "USD", coin.DecimalsExp(backend.coins[coin.CodeBTC], false), []accounts.TimeseriesEntry{
				{Time: at, Value: coin.NewAmountFromInt64(test.amount)},
			}, entries)
			require.Equal(t, test.wantMissing, missing)
			require.Equal(t, big.NewRat(test.wantValue, 1), entries[at.Unix()].RatValue)
		})
	}
}

// Closing samples include late transactions, exclude the next boundary, and retain a zero before the first deposit.
func TestChartTimeseriesUsesClosingBalances(t *testing.T) {
	timeAt := func(at time.Time) *time.Time { return &at }
	for _, interval := range []time.Duration{24 * time.Hour, time.Hour} {
		t.Run(interval.String(), func(t *testing.T) {
			start := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
			txs := accounts.NewOrderedTransactions([]*accounts.TransactionData{
				{Timestamp: &start, Height: 1, Type: accounts.TxTypeReceive, Amount: coin.NewAmountFromInt64(100)},
				{Timestamp: timeAt(start.Add(interval - time.Nanosecond)), Height: 2, Type: accounts.TxTypeReceive, Amount: coin.NewAmountFromInt64(50)},
				{Timestamp: timeAt(start.Add(interval)), Height: 3, Type: accounts.TxTypeReceive, Amount: coin.NewAmountFromInt64(25)},
				{Timestamp: timeAt(start.Add(interval + interval/2)), Height: 4, Type: accounts.TxTypeSend, Amount: coin.NewAmountFromInt64(20)},
				{Height: 0, Type: accounts.TxTypeReceive, Amount: coin.NewAmountFromInt64(1000)},
			})

			entries, err := chartTimeseries(txs, start, start.Add(2*interval+interval/2), interval)

			require.NoError(t, err)
			require.Equal(t, []accounts.TimeseriesEntry{
				{Time: start.Add(-time.Nanosecond), Value: coin.NewAmountFromInt64(0)},
				{Time: start.Add(interval - time.Nanosecond), Value: coin.NewAmountFromInt64(150)},
				{Time: start.Add(2*interval - time.Nanosecond), Value: coin.NewAmountFromInt64(155)},
			}, entries)

			// Missing older history must not create a closing sample beyond the available cutoff.
			entries, err = chartTimeseries(txs, start, start.Add(-interval), interval)
			require.NoError(t, err)
			require.Empty(t, entries)
		})
	}
}

// Closing valuations use the sampled closing exchange rate instead of the rate at the period's opening.
func TestChartClosingBalancesUseClosingPrices(t *testing.T) {
	backend := newBackend(t, testnetDisabled, regtestDisabled)
	backend.ratesUpdater.Stop()
	backend.ratesUpdater = rates.MockRateUpdater()
	defer backend.Close()
	start := time.Date(2020, time.September, 1, 12, 0, 0, 0, time.UTC)
	txs := accounts.NewOrderedTransactions([]*accounts.TransactionData{
		{Timestamp: &start, Height: 1, Type: accounts.TxTypeReceive, Amount: coin.NewAmountFromInt64(100000000)},
	})
	for _, interval := range []time.Duration{24 * time.Hour, time.Hour} {
		t.Run(interval.String(), func(t *testing.T) {
			closeAt := start.Truncate(interval).Add(interval - time.Nanosecond)
			entries, err := chartTimeseries(txs, start, closeAt.Add(time.Minute), interval)
			require.NoError(t, err)
			chartEntries := map[int64]RatChartEntry{}
			require.False(t, backend.addChartData(backend.coins[coin.CodeBTC], rates.USD.String(), coin.DecimalsExp(backend.coins[coin.CodeBTC], false), entries, chartEntries))

			closeEntry, ok := chartEntries[closeAt.Unix()]
			require.True(t, ok)
			value, _ := closeEntry.RatValue.Float64()
			// These mock quotes rise from 3 to 4 between the two known historical timestamps.
			expectedPrice := 3 + float64(closeAt.Unix()-1598922501)/float64(1599091262-1598922501)
			require.InDelta(t, expectedPrice, value, 1e-12)
		})
	}
}

// The zero closing baseline keeps the first deposit in performance and uses the real closing timestamp for its weight.
func TestChartClosingBalancesPreserveFirstDepositPerformance(t *testing.T) {
	for _, interval := range []time.Duration{24 * time.Hour, time.Hour} {
		t.Run(interval.String(), func(t *testing.T) {
			start := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
			depositAt := start.Add(interval / 2)
			end := start.Add(interval + interval/2)
			txs := accounts.NewOrderedTransactions([]*accounts.TransactionData{
				{Timestamp: &depositAt, Height: 1, Type: accounts.TxTypeReceive, Amount: coin.NewAmountFromInt64(100)},
			})
			series, err := chartTimeseries(txs, start, end, interval)
			require.NoError(t, err)
			entries := make([]ChartEntry, len(series))
			for i, entry := range series {
				amount, err := entry.Value.Int64()
				require.NoError(t, err)
				entries[i] = ChartEntry{Time: entry.Time.Unix(), Value: float64(amount)}
			}
			endingValue := 110.0
			performance := chartPerformanceForRange(entries, []chartCashFlow{
				{Time: depositAt, Value: 100, ValueAvailable: true},
			}, time.Time{}, end, &endingValue)

			expected := math.Pow(1.1, end.Sub(time.Unix(entries[0].Time, 0)).Seconds()/end.Sub(depositAt).Seconds()) - 1
			require.NotNil(t, performance.MoneyWeightedReturn)
			require.InDelta(t, expected, *performance.MoneyWeightedReturn, 1e-12)
		})
	}
}

// Weekly performance must include the first full hour's price changes and cash flows for an already funded wallet.
func TestComputeChartPerformanceWeekIncludesFirstHour(t *testing.T) {
	now := time.Date(2026, time.January, 8, 15, 30, 0, 0, time.UTC)
	weekStart := now.Truncate(time.Hour).AddDate(0, 0, -7)
	fundedAt := weekStart.Add(-time.Hour)
	series, err := chartTimeseries(accounts.NewOrderedTransactions([]*accounts.TransactionData{
		{Timestamp: &fundedAt, Height: 1, Type: accounts.TxTypeReceive, Amount: coin.NewAmountFromInt64(100)},
	}), weekStart, weekStart.Add(time.Hour), time.Hour)
	require.NoError(t, err)
	require.Len(t, series, 2)
	baseline := series[0].Time.Unix()
	require.Equal(t, weekStart.Add(-time.Second).Unix(), baseline)

	for _, test := range []struct {
		name           string
		cashFlow       float64
		cashFlowOffset time.Duration
		wantReturn     float64
	}{
		{name: "first hour gain", wantReturn: 0.1},
		{name: "first hour loss", wantReturn: -0.1},
		{name: "first hour deposit", cashFlow: 50, cashFlowOffset: 30 * time.Minute, wantReturn: 0.1},
		{name: "first hour withdrawal", cashFlow: -50, cashFlowOffset: 30 * time.Minute, wantReturn: -0.1},
		{name: "deposit at boundary", cashFlow: 50, wantReturn: 0.1},
		{name: "withdrawal at boundary", cashFlow: -50, wantReturn: 0.1},
	} {
		t.Run(test.name, func(t *testing.T) {
			endingValue := 100 * (1 + test.wantReturn)
			var cashFlows []chartCashFlow
			if test.cashFlow != 0 {
				at := weekStart.Add(test.cashFlowOffset)
				cashFlows = []chartCashFlow{{Time: at, Value: test.cashFlow, ValueAvailable: true}}
				remainingWeight := now.Sub(at).Seconds() / now.Sub(time.Unix(baseline, 0)).Seconds()
				endingValue += test.cashFlow * math.Pow(1+test.wantReturn, remainingWeight)
			}
			// All price movement occurs before the first close; later values stay flat.
			entries := []ChartEntry{
				{Time: baseline, Value: 100},
				{Time: series[1].Time.Unix(), Value: endingValue},
				{Time: now.Unix(), Value: endingValue},
			}

			performance := computeChartPerformance(now, nil, entries, cashFlows, &endingValue)

			require.NotNil(t, performance.Week.MoneyWeightedReturn)
			require.InDelta(t, test.wantReturn, *performance.Week.MoneyWeightedReturn, 1e-12)
			require.NotNil(t, performance.Week.StartTimestamp)
			require.Equal(t, baseline, *performance.Week.StartTimestamp)
		})
	}
}

// Initial funding in the first hour remains a cash flow from the preceding zero close, including at the boundary.
func TestComputeChartPerformanceWeekIncludesFirstHourInitialFunding(t *testing.T) {
	now := time.Date(2026, time.January, 8, 15, 30, 0, 0, time.UTC)
	weekStart := now.Truncate(time.Hour).AddDate(0, 0, -7)
	baseline := weekStart.Add(-time.Second)
	for _, offset := range []time.Duration{0, 30 * time.Minute} {
		t.Run(offset.String(), func(t *testing.T) {
			depositAt := weekStart.Add(offset)
			endingValue := 110.0
			entries := []ChartEntry{
				{Time: baseline.Unix(), Value: 0},
				{Time: weekStart.Add(time.Hour - time.Second).Unix(), Value: endingValue},
				{Time: now.Unix(), Value: endingValue},
			}
			cashFlows := []chartCashFlow{{Time: depositAt, Value: 100, ValueAvailable: true}}

			performance := computeChartPerformance(now, nil, entries, cashFlows, &endingValue)

			expected := math.Pow(1.1, now.Sub(baseline).Seconds()/now.Sub(depositAt).Seconds()) - 1
			require.NotNil(t, performance.Week.MoneyWeightedReturn)
			require.InDelta(t, expected, *performance.Week.MoneyWeightedReturn, 1e-12)
			require.NotNil(t, performance.Week.StartTimestamp)
			require.Equal(t, baseline.Unix(), *performance.Week.StartTimestamp)
		})
	}
}

// At UTC midnight, month/year ranges include the first day's price moves and cash flows from the preceding close.
func TestComputeChartPerformanceDailyRangesIncludeFirstDayAtMidnight(t *testing.T) {
	now := time.Date(2026, time.February, 15, 0, 30, 0, 0, time.UTC)
	for _, period := range []struct {
		name          string
		years, months int
	}{
		{name: "month", months: -1},
		{name: "year", years: -1},
	} {
		for _, test := range []struct {
			name           string
			beginningValue float64
			cashFlow       float64
			cashFlowOffset time.Duration
			wantReturn     float64
		}{
			{name: "first day gain", beginningValue: 100, wantReturn: 0.1},
			{name: "first day loss", beginningValue: 100, wantReturn: -0.1},
			{name: "first day deposit", beginningValue: 100, cashFlow: 50, cashFlowOffset: 12 * time.Hour, wantReturn: 0.1},
			{name: "first day withdrawal", beginningValue: 100, cashFlow: -50, cashFlowOffset: 12 * time.Hour, wantReturn: -0.1},
			{name: "deposit at boundary", beginningValue: 100, cashFlow: 50, wantReturn: 0.1},
			{name: "initial funding", cashFlow: 100, cashFlowOffset: 12 * time.Hour, wantReturn: 0.1},
		} {
			t.Run(period.name+"/"+test.name, func(t *testing.T) {
				start := now.Truncate(time.Hour).AddDate(period.years, period.months, 0)
				baseline := start.Add(-time.Second)
				endingValue := test.beginningValue * (1 + test.wantReturn)
				var cashFlows []chartCashFlow
				if test.cashFlow != 0 {
					at := start.Add(test.cashFlowOffset)
					cashFlows = []chartCashFlow{{Time: at, Value: test.cashFlow, ValueAvailable: true}}
					remainingWeight := now.Sub(at).Seconds() / now.Sub(baseline).Seconds()
					endingValue += test.cashFlow * math.Pow(1+test.wantReturn, remainingWeight)
				}
				entries := []ChartEntry{
					{Time: baseline.Unix(), Value: test.beginningValue},
					{Time: start.Add(24*time.Hour - time.Second).Unix(), Value: endingValue},
					{Time: now.Unix(), Value: endingValue},
				}

				performances := computeChartPerformance(now, entries, nil, cashFlows, &endingValue)
				performance := performances.Month
				if period.name == "year" {
					performance = performances.Year
				}

				require.NotNil(t, performance.MoneyWeightedReturn)
				require.InDelta(t, test.wantReturn, *performance.MoneyWeightedReturn, 1e-12)
				require.NotNil(t, performance.StartTimestamp)
				require.Equal(t, baseline.Unix(), *performance.StartTimestamp)
			})
		}
	}
}

// Moving a daytime range start back one second keeps the same daily closing sample and return.
func TestComputeChartPerformanceDailyRangesKeepDaytimeClosingSamples(t *testing.T) {
	for _, hour := range []int{1, 14, 23} {
		for _, period := range []struct {
			name          string
			years, months int
		}{
			{name: "month", months: -1},
			{name: "year", years: -1},
		} {
			t.Run(fmt.Sprintf("%s/%02d", period.name, hour), func(t *testing.T) {
				now := time.Date(2026, time.February, 15, hour, 30, 0, 0, time.UTC)
				start := now.Truncate(time.Hour).AddDate(period.years, period.months, 0)
				dayStart := start.Truncate(24 * time.Hour)
				endingValue := 110.0
				entries := []ChartEntry{
					{Time: dayStart.Add(-time.Second).Unix(), Value: 100},
					{Time: dayStart.Add(24*time.Hour - time.Second).Unix(), Value: 200},
					{Time: now.Unix(), Value: endingValue},
				}

				performances := computeChartPerformance(now, entries, nil, nil, &endingValue)
				performance := performances.Month
				if period.name == "year" {
					performance = performances.Year
				}

				require.NotNil(t, performance.MoneyWeightedReturn)
				require.InDelta(t, -0.45, *performance.MoneyWeightedReturn, 1e-12)
				require.NotNil(t, performance.StartTimestamp)
				require.Equal(t, start.Add(-time.Second).Unix(), *performance.StartTimestamp)
			})
		}
	}
}

// Month/year starts use the preceding second without changing the selected data points or their returns.
func TestComputeChartPerformanceDailyRangesUsePrecedingSecond(t *testing.T) {
	now := time.Date(2026, time.January, 31, 15, 30, 0, 0, time.UTC)
	chartTotal := 110.0
	chartDataDaily := []ChartEntry{
		{
			Time:  time.Date(2025, time.January, 31, 0, 0, 0, 0, time.UTC).Unix(),
			Value: 50,
		},
		{
			Time:  time.Date(2025, time.February, 1, 0, 0, 0, 0, time.UTC).Unix(),
			Value: 75,
		},
		{
			Time:  time.Date(2025, time.December, 31, 0, 0, 0, 0, time.UTC).Unix(),
			Value: 100,
		},
		{
			Time:  time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC).Unix(),
			Value: 200,
		},
	}

	performance := computeChartPerformance(now, chartDataDaily, nil, nil, &chartTotal)

	require.NotNil(t, performance.Month.StartTimestamp)
	require.Equal(t, time.Date(2025, time.December, 31, 15, 0, 0, 0, time.UTC).Add(-time.Second).Unix(), *performance.Month.StartTimestamp)
	require.NotNil(t, performance.Month.MoneyWeightedReturn)
	require.InDelta(t, -0.45, *performance.Month.MoneyWeightedReturn, 1e-12)
	require.NotNil(t, performance.Year.StartTimestamp)
	require.Equal(t, time.Date(2025, time.January, 31, 15, 0, 0, 0, time.UTC).Add(-time.Second).Unix(), *performance.Year.StartTimestamp)
	require.NotNil(t, performance.Year.MoneyWeightedReturn)
	require.InDelta(t, 110.0/75.0-1, *performance.Year.MoneyWeightedReturn, 1e-12)
}

// Calendar subtraction precedes the one-second offset at month ends and leap days; all-time returns remain unchanged.
func TestComputeChartPerformanceCalendarBoundaries(t *testing.T) {
	for _, test := range []struct {
		now, monthStart, yearStart string
	}{
		{
			now:        "2025-03-01T00:30:00Z",
			monthStart: "2025-01-31T23:59:59Z",
			yearStart:  "2024-02-29T23:59:59Z",
		},
		{
			now:        "2024-02-29T00:30:00Z",
			monthStart: "2024-01-28T23:59:59Z",
			yearStart:  "2023-02-28T23:59:59Z",
		},
	} {
		t.Run(test.now, func(t *testing.T) {
			now, err := time.Parse(time.RFC3339, test.now)
			require.NoError(t, err)
			monthStart, err := time.Parse(time.RFC3339, test.monthStart)
			require.NoError(t, err)
			yearStart, err := time.Parse(time.RFC3339, test.yearStart)
			require.NoError(t, err)
			endingValue := 110.0
			entries := []ChartEntry{
				{Time: yearStart.Unix(), Value: 100},
				{Time: monthStart.Unix(), Value: 100},
				{Time: now.Unix(), Value: endingValue},
			}

			performance := computeChartPerformance(now, entries, nil, nil, &endingValue)

			require.NotNil(t, performance.Month.StartTimestamp)
			require.Equal(t, monthStart.Unix(), *performance.Month.StartTimestamp)
			require.NotNil(t, performance.Year.StartTimestamp)
			require.Equal(t, yearStart.Unix(), *performance.Year.StartTimestamp)
			require.Nil(t, performance.All.StartTimestamp)
			require.NotNil(t, performance.All.MoneyWeightedReturn)
			require.InDelta(t, 0.1, *performance.All.MoneyWeightedReturn, 1e-12)
		})
	}
}

func TestChartPerformanceForRangeUsesFirstPositiveEntry(t *testing.T) {
	now := time.Date(2026, time.January, 4, 12, 0, 0, 0, time.UTC)
	entries := []ChartEntry{
		{Time: time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC).Unix(), Value: 0},
		{Time: time.Date(2026, time.January, 2, 0, 0, 0, 0, time.UTC).Unix(), Value: 0},
		{Time: time.Date(2026, time.January, 3, 0, 0, 0, 0, time.UTC).Unix(), Value: 100},
	}

	endingValue := 110.0
	performance := chartPerformanceForRange(entries, nil, time.Time{}, now, &endingValue)

	require.NotNil(t, performance.MoneyWeightedReturn)
	require.InDelta(t, 0.1, *performance.MoneyWeightedReturn, 1e-12)
}

func TestChartPerformanceForRangeIncludesInitialCashFlowBeforeFirstPositiveEntry(t *testing.T) {
	startTime := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	endTime := startTime.Add(24 * time.Hour)
	entries := []ChartEntry{
		{Time: startTime.Unix(), Value: 0},
		{Time: endTime.Unix(), Value: 110},
	}
	cashFlows := []chartCashFlow{
		{
			Time:           startTime.Add(12 * time.Hour),
			Value:          100,
			ValueAvailable: true,
		},
	}

	endingValue := 110.0
	performance := chartPerformanceForRange(entries, cashFlows, time.Time{}, endTime, &endingValue)

	require.NotNil(t, performance.MoneyWeightedReturn)
	require.InDelta(t, 0.21, *performance.MoneyWeightedReturn, 1e-12)
}

func TestChartPerformanceForRangeIncludesCashFlowOnlyInvestmentPeriod(t *testing.T) {
	startTime := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	endTime := startTime.Add(24 * time.Hour)
	entries := []ChartEntry{
		{Time: startTime.Unix(), Value: 0},
		{Time: endTime.Unix(), Value: 0},
	}
	cashFlows := []chartCashFlow{
		{
			Time:           startTime.Add(6 * time.Hour),
			Value:          100,
			ValueAvailable: true,
		},
		{
			Time:           startTime.Add(18 * time.Hour),
			Value:          -110,
			ValueAvailable: true,
		},
	}
	endingValue := 0.0

	performance := chartPerformanceForRange(entries, cashFlows, time.Time{}, endTime, &endingValue)

	require.NotNil(t, performance.MoneyWeightedReturn)
	require.InDelta(t, 0.21, *performance.MoneyWeightedReturn, 1e-12)
}

func TestChartPerformanceForRangeIncludesEarlierClosedInvestmentPeriod(t *testing.T) {
	startTime := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	endTime := startTime.Add(4 * 24 * time.Hour)
	entries := []ChartEntry{
		{Time: startTime.Unix(), Value: 0},
		{Time: startTime.Add(24 * time.Hour).Unix(), Value: 0},
		{Time: startTime.Add(2 * 24 * time.Hour).Unix(), Value: 0},
		{Time: startTime.Add(3 * 24 * time.Hour).Unix(), Value: 100},
	}
	const expectedReturn = 0.1
	growthFactor := 1 + expectedReturn
	cashFlows := []chartCashFlow{
		{
			Time:           startTime.Add(6 * time.Hour),
			Value:          100,
			ValueAvailable: true,
		},
		{
			Time:           startTime.Add(18 * time.Hour),
			Value:          -100 * math.Pow(growthFactor, 0.125),
			ValueAvailable: true,
		},
		{
			Time:           startTime.Add(60 * time.Hour),
			Value:          100,
			ValueAvailable: true,
		},
	}
	endingValue := 100 * math.Pow(growthFactor, 0.375)

	performance := chartPerformanceForRange(entries, cashFlows, time.Time{}, endTime, &endingValue)

	require.NotNil(t, performance.MoneyWeightedReturn)
	require.InDelta(t, expectedReturn, *performance.MoneyWeightedReturn, 1e-12)
}

func TestChartPerformanceForRangeReturnsNilWhenCashFlowValueUnavailable(t *testing.T) {
	startTime := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	endTime := startTime.Add(24 * time.Hour)
	entries := []ChartEntry{
		{Time: startTime.Unix(), Value: 100},
	}
	cashFlows := []chartCashFlow{
		{
			Time:           startTime.Add(12 * time.Hour),
			ValueAvailable: false,
		},
	}

	endingValue := 110.0
	performance := chartPerformanceForRange(entries, cashFlows, time.Time{}, endTime, &endingValue)

	require.Nil(t, performance.MoneyWeightedReturn)
}

func TestChartTransactionMarkers(t *testing.T) {
	rateUpdater := rates.MockRateUpdater()
	defer rateUpdater.Stop()

	accountCoin := coinMock.CoinMock{
		CodeFunc: func() coin.Code {
			return coin.CodeBTC
		},
		DecimalsFunc: func(isFee bool) uint {
			return 8
		},
		UnitFunc: func(isFee bool) string {
			return "BTC"
		},
	}
	now := time.Now()
	hourlyFrom := now.AddDate(0, 0, -7).Truncate(24 * time.Hour)

	t.Run("sums before formatting and preserves estimates", func(t *testing.T) {
		historicalTime := time.Unix(1598832062, 0)
		recentTime := now.Add(-time.Hour)
		markers := chartTransactionMarkers([]chartTransactionAccount{{
			accountCoin: &accountCoin,
			rateUpdater: rateUpdater,
			txs: accounts.OrderedTransactions{
				{
					Timestamp: &historicalTime,
					Status:    accounts.TxStatusComplete,
					Type:      accounts.TxTypeReceive,
					Amount:    coin.NewAmountFromInt64(600_000),
				},
				{
					Timestamp: &historicalTime,
					Status:    accounts.TxStatusComplete,
					Type:      accounts.TxTypeReceive,
					Amount:    coin.NewAmountFromInt64(600_000),
				},
				{
					Timestamp:      &recentTime,
					Status:         accounts.TxStatusComplete,
					Type:           accounts.TxTypeSend,
					DeductedAmount: coin.NewAmountFromInt64(100_000_000),
				},
			},
		}}, "USD", hourlyFrom, now)

		require.Len(t, markers.Daily, 2)
		require.Equal(t, ChartTransactionMarkerAmount{
			Count:  2,
			Amount: "0.01",
		}, markers.Daily[0].Receive)
		require.Equal(t, ChartTransactionMarkerAmount{
			Count:     1,
			Amount:    "21.00",
			Estimated: true,
		}, markers.Daily[1].Send)
		require.Len(t, markers.Hourly, 1)
		require.Equal(t, recentTime.Truncate(time.Hour).Unix(), markers.Hourly[0].Time)
	})

	t.Run("uses the requested fiat history", func(t *testing.T) {
		timestamp := now.Add(-time.Hour)
		markers := chartTransactionMarkers([]chartTransactionAccount{{
			accountCoin: &accountCoin,
			rateUpdater: rateUpdater,
			txs: accounts.OrderedTransactions{{
				Timestamp: &timestamp,
				Status:    accounts.TxStatusComplete,
				Type:      accounts.TxTypeReceive,
				Amount:    coin.NewAmountFromInt64(12_345_678),
			}},
		}}, "sat", hourlyFrom, now)

		require.Len(t, markers.Hourly, 1)
		require.Equal(t, ChartTransactionMarkerAmount{
			Count:  1,
			Amount: "12345678",
		}, markers.Hourly[0].Receive)
	})
}
