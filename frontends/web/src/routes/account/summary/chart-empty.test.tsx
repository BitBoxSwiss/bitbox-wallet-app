// SPDX-License-Identifier: Apache-2.0

import '../../../../__mocks__/i18n';
import { fireEvent, render, screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';
import type { UTCTimestamp } from 'lightweight-charts';
import type { TChartData, TChartLineData } from '@/api/account';
import { AppContext, type TChartDisplay } from '@/contexts/AppContext';
import { RatesContext } from '@/contexts/RatesContext';
import { MemoryRouter } from '@/utils/test-helpers';
import { Chart } from './chart';

const chartMock = vi.hoisted(() => {
  let points: TChartLineData = [];
  const series = {
    data: () => points,
    setData: vi.fn((data: TChartLineData) => {
      points = data;
    }),
    setMarkers: vi.fn(),
  };
  const timeScale = {
    setVisibleRange: vi.fn(() => {
      if (points.length === 0) {
        throw new Error('Value is null');
      }
    }),
    fitContent: vi.fn(),
    getVisibleLogicalRange: () => null,
    subscribeVisibleLogicalRangeChange: vi.fn(),
    unsubscribeVisibleLogicalRangeChange: vi.fn(),
    width: () => 800,
  };
  return {
    series,
    timeScale,
    api: {
      addAreaSeries: () => series,
      timeScale: () => timeScale,
      priceScale: () => ({ width: () => 0 }),
      applyOptions: vi.fn(),
      resize: vi.fn(),
      remove: vi.fn(),
      subscribeCrosshairMove: vi.fn(),
      unsubscribeCrosshairMove: vi.fn(),
      subscribeClick: vi.fn(),
      unsubscribeClick: vi.fn(),
    },
  };
});

vi.mock('lightweight-charts', async importOriginal => ({
  ...await importOriginal<typeof import('lightweight-charts')>(),
  createChart: () => chartMock.api,
}));

const chartData = (): TChartData => {
  const startTimestamp = Date.parse('2026-12-09T11:59:59Z') / 1000;
  const points = [{ time: startTimestamp as UTCTimestamp, value: 1, formattedValue: '1.00' }];
  const performance = { moneyWeightedReturn: null, startTimestamp };
  return {
    chartDataMissing: false,
    chartDataDaily: points,
    chartDataHourly: points,
    chartTransactionMarkers: { daily: [], hourly: [] },
    chartFiat: 'USD',
    chartPerformance: { week: performance, month: performance, year: performance, all: performance },
    chartTotal: null,
    formattedChartTotal: null,
    chartIsUpToDate: false,
    lastTimestamp: startTimestamp * 1000,
  };
};

const chartView = (data: TChartData, display: TChartDisplay = 'week') => (
  <MemoryRouter>
    <AppContext.Provider value={{
      activeSidebar: false,
      chartDisplay: display,
      firmwareUpdateDialogOpen: false,
      guideExists: false,
      guideShown: false,
      hideAmounts: false,
      hideTestnetBanner: false,
      isDevServers: false,
      isTesting: false,
      nativeLocale: 'en-US',
      portfolioPercentageType: 'value',
      sessionConfig: {},
      setActiveSidebar: vi.fn(),
      setChartDisplay: vi.fn(),
      setFirmwareUpdateDialogOpen: vi.fn(),
      setGuideExists: vi.fn(),
      setHideAmounts: vi.fn(),
      setHideTestnetBanner: vi.fn(),
      setVendorIframeActive: vi.fn(),
      toggleGuide: vi.fn(),
      toggleHideAmounts: vi.fn(),
      toggleSidebar: vi.fn(),
      updatePortfolioPercentageType: vi.fn(),
      updateSessionConfig: vi.fn(),
      vendorIframeActive: false,
    }}>
      <RatesContext.Provider value={{
        activeCurrencies: [data.chartFiat],
        addToActiveCurrencies: vi.fn(),
        defaultCurrency: data.chartFiat,
        removeFromActiveCurrencies: vi.fn(),
        rotateBtcUnit: vi.fn(),
        rotateDefaultCurrency: vi.fn(),
        updateDefaultCurrency: vi.fn(),
      }}>
        <Chart data={data} />
      </RatesContext.Provider>
    </AppContext.Provider>
  </MemoryRouter>
);

describe('chart with empty weekly history', () => {
  // Currency changes can leave Week selected with only stale daily data; updates and resizes must not set an empty range.
  it('skips empty weekly ranges and resumes ranges for populated views', () => {
    const data = chartData();
    const { rerender } = render(chartView(data));
    expect(chartMock.timeScale.setVisibleRange).toHaveBeenCalled();
    chartMock.timeScale.setVisibleRange.mockClear();

    const lastTimestamp = Date.parse('2026-12-01T12:30:00Z');
    const staleData: TChartData = {
      ...data,
      chartFiat: 'EUR',
      chartDataDaily: [{ time: lastTimestamp / 1000 as UTCTimestamp, value: 1, formattedValue: '1.00' }],
      chartDataHourly: [],
      lastTimestamp,
    };
    rerender(chartView(staleData));
    expect(chartMock.series.setData).toHaveBeenLastCalledWith([]);
    expect(screen.getByRole('button', { name: 'chart.filter.week' })).toBeDisabled();
    expect(screen.getByText('chart.dataOldTimestamp')).toBeInTheDocument();
    expect(chartMock.timeScale.setVisibleRange).not.toHaveBeenCalled();

    fireEvent(window, new Event('resize'));
    expect(chartMock.api.resize).toHaveBeenCalled();
    expect(chartMock.timeScale.setVisibleRange).not.toHaveBeenCalled();

    rerender(chartView(staleData, 'month'));
    expect(chartMock.series.setData).toHaveBeenLastCalledWith(staleData.chartDataDaily);
    expect(chartMock.timeScale.setVisibleRange).toHaveBeenCalled();
    chartMock.timeScale.setVisibleRange.mockClear();

    rerender(chartView(data));
    expect(chartMock.series.setData).toHaveBeenLastCalledWith(data.chartDataHourly);
    expect(chartMock.timeScale.setVisibleRange).toHaveBeenCalled();
    chartMock.timeScale.setVisibleRange.mockClear();

    fireEvent(window, new Event('resize'));
    expect(chartMock.timeScale.setVisibleRange).toHaveBeenCalled();
  });
});
