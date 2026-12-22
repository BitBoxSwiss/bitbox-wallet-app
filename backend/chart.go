// SPDX-License-Identifier: Apache-2.0

package backend

import (
	"cmp"
	"math/big"
	"slices"
	"sort"
	"time"

	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/accounts"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/accounts/errors"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/coin"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/rates"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/errp"
)

func allCoinCodes(accountViews AccountViews) []string {
	allCoinCodes := []string{}
	for index := range accountViews {
		accountView := &accountViews[index]
		if accountView.Record.Inactive {
			continue
		}
		account := accountView.Account
		if account.FatalError() {
			continue
		}
		allCoinCodes = append(allCoinCodes, string(account.Coin().Code()))
	}
	return allCoinCodes
}

// chartCoinCodes returns the coin codes needed to load chart rate history.
func (backend *Backend) chartCoinCodes(accountViews AccountViews) []string {
	coinCodes := allCoinCodes(accountViews)
	if !backend.hasLightningAccount() || slices.Contains(coinCodes, string(coin.CodeBTC)) {
		return coinCodes
	}
	// Lightning transactions require BTC coin code
	return append(coinCodes, string(coin.CodeBTC))
}

// ChartEntry is one data point in the chart timeseries.
type ChartEntry struct {
	Time           int64   `json:"time"`
	Value          float64 `json:"value"`
	FormattedValue string  `json:"formattedValue"`
}

// RatChartEntry exploits composition to extend ChartEntry and save high precision values.
type RatChartEntry struct {
	ChartEntry
	RatValue *big.Rat
}

// ChartTransactionMarkerAmount summarizes one transaction direction in a chart bucket.
type ChartTransactionMarkerAmount struct {
	Count     int    `json:"count"`
	Amount    string `json:"amount"`
	Estimated bool   `json:"estimated"`
}

// ChartTransactionMarker summarizes transactions in one chart bucket.
type ChartTransactionMarker struct {
	Time    int64                        `json:"time"`
	Receive ChartTransactionMarkerAmount `json:"receive"`
	Send    ChartTransactionMarkerAmount `json:"send"`
}

// ChartTransactionMarkers contains marker buckets for both chart resolutions.
type ChartTransactionMarkers struct {
	Daily  []ChartTransactionMarker `json:"daily"`
	Hourly []ChartTransactionMarker `json:"hourly"`
}

// Chart has all data needed to show a time-based chart of their assets to the user.
type Chart struct {
	// If true, we are missing historical exchange rates or block headers needed to compute the
	// chart.
	DataMissing bool `json:"chartDataMissing"`
	// Only valid if DaataMissing is false. Contains the daily points for the chart.
	DataDaily []ChartEntry `json:"chartDataDaily"`
	// Only valid if DaataMissing is false. Contains the hourly points for the chart.
	DataHourly []ChartEntry `json:"chartDataHourly"`
	// Fiat currency of the value in the chart and in the total.
	Fiat string `json:"chartFiat"`
	// Performance metrics for each chart range.
	Performance ChartPerformanceByDisplay `json:"chartPerformance"`
	// Current total value of all assets in the fiat currency. Nil if missing (this is independent
	// of `DataMissing`).
	Total *float64 `json:"chartTotal"`
	// ChartTotal formatted for frontend visualization
	FormattedTotal string `json:"formattedChartTotal"`
	// Only valid if DataMissing is false
	IsUpToDate bool `json:"chartIsUpToDate"`
	// Latest rate timestamp available among all enabled coins.
	LastTimestamp int64 `json:"lastTimestamp"`
	// Transactions aggregated into markers for the daily and hourly charts. Omitted unless
	// explicitly requested and chart data is available.
	TransactionMarkers *ChartTransactionMarkers `json:"chartTransactionMarkers,omitempty"`
}

func includeChartTransaction(tx *accounts.TransactionData) bool {
	if tx.Timestamp == nil {
		return false
	}
	if tx.Status == accounts.TxStatusFailed {
		return false
	}
	return tx.Type == accounts.TxTypeSend || tx.Type == accounts.TxTypeReceive
}

type chartTransactionAccount struct {
	accountCoin coin.Coin
	rateUpdater *rates.RateUpdater
	txs         accounts.OrderedTransactions
}

type chartTransactionMarkerTotal struct {
	amount        *big.Rat
	amountMissing bool
	count         int
	estimated     bool
}

type chartTransactionMarkerBucket struct {
	receive chartTransactionMarkerTotal
	send    chartTransactionMarkerTotal
}

func (total *chartTransactionMarkerTotal) add(amount *big.Rat, estimated bool) {
	total.count++
	total.estimated = total.estimated || estimated
	if amount == nil {
		total.amountMissing = true
		return
	}
	if total.amount == nil {
		total.amount = new(big.Rat).Set(amount)
		return
	}
	total.amount.Add(total.amount, amount)
}

func (total *chartTransactionMarkerTotal) formatted(fiat string) ChartTransactionMarkerAmount {
	formatted := ChartTransactionMarkerAmount{
		Count:     total.count,
		Estimated: total.estimated,
	}
	if !total.amountMissing && total.amount != nil {
		formatted.Amount = coin.FormatAsCurrency(total.amount, fiat)
	}
	return formatted
}

func addChartTransactionMarker(
	buckets map[int64]*chartTransactionMarkerBucket,
	bucketTime int64,
	txType accounts.TxType,
	amount *big.Rat,
	estimated bool,
) {
	bucket := buckets[bucketTime]
	if bucket == nil {
		bucket = &chartTransactionMarkerBucket{}
		buckets[bucketTime] = bucket
	}
	if txType == accounts.TxTypeReceive {
		bucket.receive.add(amount, estimated)
	} else {
		bucket.send.add(amount, estimated)
	}
}

func formatChartTransactionMarkers(
	buckets map[int64]*chartTransactionMarkerBucket,
	fiat string,
) []ChartTransactionMarker {
	markers := make([]ChartTransactionMarker, 0, len(buckets))
	for bucketTime, bucket := range buckets {
		markers = append(markers, ChartTransactionMarker{
			Time:    bucketTime,
			Receive: bucket.receive.formatted(fiat),
			Send:    bucket.send.formatted(fiat),
		})
	}
	slices.SortFunc(markers, func(a, b ChartTransactionMarker) int {
		return cmp.Compare(a.Time, b.Time)
	})
	return markers
}

func chartTransactionMarkers(
	chartAccounts []chartTransactionAccount,
	fiat string,
	hourlyFrom time.Time,
	now time.Time,
) *ChartTransactionMarkers {
	daily := map[int64]*chartTransactionMarkerBucket{}
	hourly := map[int64]*chartTransactionMarkerBucket{}

	for _, chartAccount := range chartAccounts {
		latestHistoryTime := chartAccount.rateUpdater.HistoryLatestTimestamp(
			string(chartAccount.accountCoin.Code()),
			fiat,
		)
		latestRates := chartAccount.rateUpdater.LatestPrice()
		for _, tx := range chartAccount.txs {
			if !includeChartTransaction(tx) {
				continue
			}

			amount := tx.Amount
			if tx.Type == accounts.TxTypeSend {
				amount = tx.DeductedAmount
			}
			historicalRateMissing := latestHistoryTime.IsZero() || latestHistoryTime.Before(*tx.Timestamp)
			estimated := historicalRateMissing && now.Sub(*tx.Timestamp) < 2*time.Hour

			var rate float64
			var rateAvailable bool
			if estimated {
				if latestRates != nil {
					rate, rateAvailable = latestRates[chartAccount.accountCoin.Unit(false)][fiat]
				}
			} else {
				rate = chartAccount.rateUpdater.HistoricalPriceAt(
					string(chartAccount.accountCoin.Code()),
					fiat,
					*tx.Timestamp,
				)
				rateAvailable = rate != 0
			}

			var fiatAmount *big.Rat
			if rateAvailable {
				fiatAmount = new(big.Rat).Mul(
					coin.ToUnitRat(amount, chartAccount.accountCoin, false),
					new(big.Rat).SetFloat64(rate),
				)
			}

			dailyTime := tx.Timestamp.Truncate(24 * time.Hour).Unix()
			addChartTransactionMarker(daily, dailyTime, tx.Type, fiatAmount, estimated)
			if !tx.Timestamp.Before(hourlyFrom) {
				hourlyTime := tx.Timestamp.Truncate(time.Hour).Unix()
				addChartTransactionMarker(hourly, hourlyTime, tx.Type, fiatAmount, estimated)
			}
		}
	}

	return &ChartTransactionMarkers{
		Daily:  formatChartTransactionMarkers(daily, fiat),
		Hourly: formatChartTransactionMarkers(hourly, fiat),
	}
}

// addChartData reports missing data if a nonzero balance cannot be valued.
func (backend *Backend) addChartData(
	asset coin.Coin,
	fiat string,
	coinDecimals *big.Int,
	timeseries []accounts.TimeseriesEntry,
	chartEntries map[int64]RatChartEntry,
) bool {
	for _, e := range timeseries {
		price, available := backend.historicalOrLatestPriceAt(asset, fiat, e.Time)
		if !available && e.Value.BigInt().Sign() != 0 {
			return true
		}
		timestamp := e.Time.Unix()
		chartEntry := chartEntries[timestamp]

		chartEntry.Time = timestamp
		fiatValue := new(big.Rat).Mul(
			new(big.Rat).SetFrac(
				e.Value.BigInt(),
				coinDecimals,
			),
			new(big.Rat).SetFloat64(price),
		)

		if chartEntry.RatValue == nil {
			chartEntry.RatValue = new(big.Rat).Set(fiatValue)
		} else {
			chartEntry.RatValue.Add(fiatValue, chartEntry.RatValue)
		}
		chartEntries[timestamp] = chartEntry
	}
	return false
}

// chartTimeseries samples completed periods at their closing instant. The preceding
// period's close preserves the initial balance used by performance calculations.
func chartTimeseries(
	txs accounts.OrderedTransactions,
	start, until time.Time,
	interval time.Duration,
) ([]accounts.TimeseriesEntry, error) {
	start = start.Truncate(interval).Add(-time.Nanosecond)
	if start.After(until) {
		return nil, nil
	}
	return txs.Timeseries(start, until, interval)
}

func (backend *Backend) addTxsToChart(
	asset coin.Coin,
	logCoinCode coin.Code,
	fiat string,
	coinDecimals *big.Int,
	txs accounts.OrderedTransactions,
	until time.Time,
	includeUntil bool,
	chartEntriesDaily map[int64]RatChartEntry,
	chartEntriesHourly map[int64]RatChartEntry,
) (bool, error) {
	earliestPriceAvailable := backend.RatesUpdater().HistoryEarliestTimestamp(
		string(asset.Code()),
		fiat)

	earliestTxTime, err := txs.EarliestTime()
	if errp.Cause(err) == errors.ErrNotAvailable {
		backend.log.WithField("coin", logCoinCode).Info("ChartDataMissing/earliestTxtime")
		return true, nil
	}
	if err != nil {
		return false, err
	}

	if earliestTxTime.IsZero() {
		// Ignore the chart for this account, there is no timed transaction.
		return false, nil
	}
	if earliestPriceAvailable.IsZero() || earliestTxTime.Before(earliestPriceAvailable) {
		backend.log.
			WithField("coin", logCoinCode).
			WithField("earliestTxTime", earliestTxTime).
			WithField("earliestPriceAvailable", earliestPriceAvailable).
			Info("ChartDataMissing")
		return true, nil
	}

	timeseriesDaily, err := chartTimeseries(
		txs,
		earliestTxTime,
		until,
		24*time.Hour,
	)
	if errp.Cause(err) == errors.ErrNotAvailable {
		backend.log.WithField("coin", logCoinCode).Info("ChartDataMissing")
		return true, nil
	}
	if err != nil {
		return false, err
	}

	// Time from which the chart turns from daily points to hourly points.
	hourlyFrom := time.Now().AddDate(0, 0, -7).Truncate(24 * time.Hour)
	timeseriesHourly, err := chartTimeseries(
		txs,
		hourlyFrom,
		until,
		time.Hour,
	)
	if errp.Cause(err) == errors.ErrNotAvailable {
		backend.log.WithField("coin", logCoinCode).Info("ChartDataMissing")
		return true, nil
	}
	if err != nil {
		return false, err
	}

	if includeUntil && (len(timeseriesDaily) > 0 || len(timeseriesHourly) > 0) {
		// A snapshot at the shared rate cutoff anchors dots in the last available period.
		cutoff, err := txs.Timeseries(until, until, time.Hour)
		if err != nil {
			return false, err
		}
		if last := len(timeseriesDaily) - 1; last >= 0 && timeseriesDaily[last].Time.Unix() != until.Unix() {
			timeseriesDaily = append(timeseriesDaily, cutoff...)
		}
		if last := len(timeseriesHourly) - 1; last >= 0 && timeseriesHourly[last].Time.Unix() != until.Unix() {
			timeseriesHourly = append(timeseriesHourly, cutoff...)
		}
	}

	if backend.addChartData(asset, fiat, coinDecimals, timeseriesDaily, chartEntriesDaily) {
		return true, nil
	}
	return backend.addChartData(asset, fiat, coinDecimals, timeseriesHourly, chartEntriesHourly), nil
}

func (backend *Backend) chartCurrentPriceMissing(asset coin.Coin, fiat string, available, confirmed coin.Amount) bool {
	if available.BigInt().Sign() == 0 && confirmed.BigInt().Sign() == 0 {
		return false
	}
	price, err := backend.RatesUpdater().LatestPriceForPair(asset.Unit(false), fiat)
	return err == nil && price == 0
}

// ChartData assembles chart data for all active accounts. Lightning is included on a best-effort
// basis so that an unavailable Lightning SDK cannot prevent the on-chain chart from loading.
func (backend *Backend) ChartData(includeTransactionMarkers bool) (*Chart, error) {
	return backend.chartData(includeTransactionMarkers, false)
}

func (backend *Backend) chartData(includeTransactionMarkers, historicalOnly bool) (*Chart, error) {
	// If true, we are missing headers or historical conversion rates necessary to compute the chart
	// data,
	chartDataMissing := false

	// key: unix timestamp.
	chartEntriesDaily := map[int64]RatChartEntry{}
	chartEntriesHourly := map[int64]RatChartEntry{}
	chartAccounts := []chartTransactionAccount{}

	fiat := backend.Config().AppConfig().Backend.MainFiat
	now := time.Now()
	hourlyFrom := now.AddDate(0, 0, -7).Truncate(24 * time.Hour)
	accountViews := backend.Accounts()

	// Chart data until this point in time.
	until := backend.RatesUpdater().HistoryLatestTimestampFiat(backend.chartCoinCodes(accountViews), fiat)
	if until.IsZero() {
		chartDataMissing = true
		backend.log.Info("ChartDataMissing, until is zero")
	}
	isUpToDate := !historicalOnly && now.Sub(until) < 2*time.Hour
	lastTimestamp := until.UnixMilli()
	chartUntil := until
	if isUpToDate {
		// Recent closes use the latest price until their historical rates are available.
		chartUntil = now
	}

	currentTotal := new(big.Rat)
	performanceTotal := new(big.Rat)
	currentTotalMissing := backend.hasLightningAccount()
	currentPriceMissing := false
	chartCashFlows := []chartCashFlow{}
	// Total number of transactions across all active accounts.
	totalNumberOfTransactions := 0
	transactionHistoryMissing := false
	for index := range accountViews {
		accountView := &accountViews[index]
		if accountView.Record.Inactive {
			continue
		}
		account := accountView.Account
		if account.FatalError() {
			continue
		}
		err := account.Initialize()
		if err != nil {
			return nil, err
		}
		txs, err := account.Transactions()
		if err != nil {
			return nil, err
		}
		balance, err := account.Balance()
		if err != nil {
			return nil, err
		}
		confirmedBalance := txs.LatestConfirmedBalance()
		currentPriceMissing = currentPriceMissing || backend.chartCurrentPriceMissing(account.Coin(), fiat, balance.Available(), confirmedBalance)
		if currentPriceMissing && isUpToDate {
			return backend.chartData(includeTransactionMarkers, true)
		}
		totalNumberOfTransactions += len(txs)
		chartCashFlows = backend.appendChartCashFlows(account.Coin(), fiat, txs, chartCashFlows)
		if includeTransactionMarkers {
			chartAccounts = append(chartAccounts, chartTransactionAccount{
				accountCoin: account.Coin(),
				rateUpdater: account.Config().RateUpdater,
				txs:         txs,
			})
		}

		coinDecimals := coin.DecimalsExp(account.Coin(), false)

		// Available balances and latest prices keep the live point aligned with the summary table.
		fiatValue, err := backend.convertToFiat(account.Coin(), balance.Available(), fiat)
		if err != nil {
			return nil, err
		}
		currentTotal.Add(currentTotal, fiatValue)
		currentTotalMissing = false

		performanceFiatValue, err := backend.convertToFiat(account.Coin(), confirmedBalance, fiat)
		if err != nil {
			return nil, err
		}
		performanceTotal.Add(performanceTotal, performanceFiatValue)

		// Below here, only chart data is being computed.
		if chartDataMissing {
			continue
		}

		accountChartDataMissing, err := backend.addTxsToChart(
			account.Coin(),
			account.Coin().Code(),
			fiat,
			coinDecimals,
			txs,
			chartUntil,
			!isUpToDate,
			chartEntriesDaily,
			chartEntriesHourly,
		)
		if err != nil {
			return nil, err
		}
		if accountChartDataMissing {
			if isUpToDate {
				return backend.chartData(includeTransactionMarkers, true)
			}
			chartDataMissing = true
			continue
		}

	}

	if backend.hasLightningAccount() {
		lightningBalance, err := backend.lightning.Balance()
		if err != nil {
			backend.log.WithError(err).Error("Failed to load Lightning balance for chart")
		} else {
			btcCoin, err := backend.Coin(coin.CodeBTC)
			if err != nil {
				return nil, err
			}
			lightningTxs, err := backend.lightning.Transactions()
			if err != nil {
				backend.log.WithError(err).WithField("coin", coinCodeLightning).Info("ChartDataMissing/list-payments")
				chartDataMissing = true
				transactionHistoryMissing = true
				lightningTxs = nil
			}
			confirmedBalance := lightningTxs.LatestConfirmedBalance()
			currentPriceMissing = currentPriceMissing || backend.chartCurrentPriceMissing(btcCoin, fiat, lightningBalance.Available(), confirmedBalance)
			if currentPriceMissing && isUpToDate {
				return backend.chartData(includeTransactionMarkers, true)
			}
			lightningBalanceAmount, err := backend.convertToFiat(btcCoin, lightningBalance.Available(), fiat)
			if err != nil {
				return nil, err
			}
			currentTotal.Add(currentTotal, lightningBalanceAmount)
			currentTotalMissing = false
			totalNumberOfTransactions += len(lightningTxs)
			chartCashFlows = backend.appendChartCashFlows(btcCoin, fiat, lightningTxs, chartCashFlows)
			if includeTransactionMarkers {
				chartAccounts = append(chartAccounts, chartTransactionAccount{
					accountCoin: btcCoin,
					rateUpdater: backend.RatesUpdater(),
					txs:         lightningTxs,
				})
			}

			performanceFiatValue, err := backend.convertToFiat(
				btcCoin,
				confirmedBalance,
				fiat,
			)
			if err != nil {
				return nil, err
			}
			performanceTotal.Add(performanceTotal, performanceFiatValue)

			if !chartDataMissing {
				lightningChartDataMissing, err := backend.addTxsToChart(
					btcCoin,
					coinCodeLightning,
					fiat,
					coin.DecimalsExp(btcCoin, false),
					lightningTxs,
					chartUntil,
					!isUpToDate,
					chartEntriesDaily,
					chartEntriesHourly,
				)
				if err != nil {
					return nil, err
				}
				if lightningChartDataMissing {
					if isUpToDate {
						return backend.chartData(includeTransactionMarkers, true)
					}
					chartDataMissing = true
				}
			}
		}
	}

	toSortedSlice := func(s map[int64]RatChartEntry, fiat string) []ChartEntry {
		result := make([]ChartEntry, len(s))
		i := 0
		// Discard the RatValue, which is not used anymore
		for _, entry := range s {
			floatValue, _ := entry.RatValue.Float64()
			result[i] = ChartEntry{
				Time:           entry.Time,
				Value:          floatValue,
				FormattedValue: coin.FormatAsCurrency(entry.RatValue, fiat),
			}
			i++
		}
		sort.Slice(result, func(i, j int) bool { return result[i].Time < result[j].Time })

		// Manually add the last point with the current total, to make the last point match.
		// The last point might not match the account total otherwise because:
		// 1) unconfirmed tx are not in the timeseries
		// 2) coingecko might not have rates yet up until after all transactions, so they'd also be
		// missing from the timeseries (`until` is up to 2h in the past).
		if isUpToDate && !currentTotalMissing {
			total, _ := currentTotal.Float64()
			result = append(result, ChartEntry{
				Time:           now.Unix(),
				Value:          total,
				FormattedValue: coin.FormatAsCurrency(currentTotal, fiat),
			})
		}
		return result
	}

	trimLeadingZeroes := func(result []ChartEntry, hasHistoricalEntries bool) []ChartEntry {
		// Truncate leading zeroes, if there are any keep the first one to start the chart with 0.
		for i, e := range result {
			if e.Value > 0 {
				if i == 0 {
					return result
				}
				return result[i-1:]
			}
		}
		// Everything was zeroes.
		// Keep historical zero-only series so wallets with transactions
		// still render a chart instead of looking empty.
		if hasHistoricalEntries {
			return result
		}
		return []ChartEntry{}
	}

	// Even if we are still gathering data (exchange rates, block headers), we know the result
	// already if there are no transactions. This avoids showing the user a message that we are
	// gathering data, only to show nothing in the end.
	if chartDataMissing && totalNumberOfTransactions == 0 && !transactionHistoryMissing {
		backend.log.Info("ChartDataMissing forced to false")
		chartDataMissing = false
	}
	if currentPriceMissing || historicalOnly && !chartDataMissing {
		// Omit current totals and returns when they cannot be fully valued.
		currentTotalMissing = true
	}

	var transactionMarkers *ChartTransactionMarkers
	if includeTransactionMarkers && !chartDataMissing {
		transactionMarkers = chartTransactionMarkers(chartAccounts, fiat, hourlyFrom, now)
	}

	var chartTotal *float64
	var chartPerformanceTotal *float64
	var formattedChartTotal string
	if !currentTotalMissing {
		tot, _ := currentTotal.Float64()
		chartTotal = &tot
		formattedChartTotal = coin.FormatAsCurrency(currentTotal, fiat)
		performanceTot, _ := performanceTotal.Float64()
		chartPerformanceTotal = &performanceTot
	}

	chartDataDailyForPerformance := toSortedSlice(chartEntriesDaily, fiat)
	chartDataHourlyForPerformance := toSortedSlice(chartEntriesHourly, fiat)
	chartDataDaily := trimLeadingZeroes(chartDataDailyForPerformance, len(chartEntriesDaily) > 0)
	chartDataHourly := trimLeadingZeroes(chartDataHourlyForPerformance, len(chartEntriesHourly) > 0)
	slices.SortFunc(chartCashFlows, func(a, b chartCashFlow) int {
		return a.Time.Compare(b.Time)
	})

	chartPerformance := ChartPerformanceByDisplay{}
	if !chartDataMissing {
		chartPerformance = computeChartPerformance(
			now,
			chartDataDailyForPerformance,
			chartDataHourlyForPerformance,
			chartCashFlows,
			chartPerformanceTotal,
		)
	}

	return &Chart{
		DataMissing:        chartDataMissing,
		DataDaily:          chartDataDaily,
		DataHourly:         chartDataHourly,
		Fiat:               fiat,
		Performance:        chartPerformance,
		Total:              chartTotal,
		FormattedTotal:     formattedChartTotal,
		IsUpToDate:         isUpToDate,
		LastTimestamp:      lastTimestamp,
		TransactionMarkers: transactionMarkers,
	}, nil
}
