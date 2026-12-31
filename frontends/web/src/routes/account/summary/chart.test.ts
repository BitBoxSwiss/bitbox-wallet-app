// SPDX-License-Identifier: Apache-2.0

import type { UTCTimestamp } from 'lightweight-charts';
import { TickMarkType } from 'lightweight-charts';
import { afterEach, describe, expect, it, vi } from 'vitest';
import type { TChartLineData, TChartTransactionMarker } from '@/api/account';
import type { TMarkerSource } from './chart-markers';
import { buildChartMarkers } from './chart-markers';
import { formatChartDate, formatChartTick, getChartDisplayDate } from './chart-date';

const chartPoint = (time: number): TChartLineData[number] => ({
  time: time as UTCTimestamp,
  value: 1,
  formattedValue: '1.00',
});

const marker = (
  time: number,
  receiveCount: number,
  sendCount: number,
): TChartTransactionMarker => ({
  time,
  receive: {
    amount: '0.01',
    count: receiveCount,
    estimated: true,
  },
  send: {
    amount: '0.02',
    count: sendCount,
    estimated: false,
  },
});

describe('chart transaction markers', () => {
  it('aligns aggregate buckets to the active series and filters absent buckets', () => {
    const activeHour = 1_700_010_000;
    const livePointTime = activeHour + 30 * 60;
    const result = buildChartMarkers(
      [
        marker(activeHour - 8 * 24 * 60 * 60, 1, 0),
        marker(activeHour, 2, 1),
      ],
      'hourly',
      [chartPoint(livePointTime)],
      {
        mixed: 'gray',
        outline: 'white',
        receive: 'blue',
        send: 'red',
      },
    );

    expect(result.markers).toHaveLength(2);
    expect(result.markers.every(point => point.time === livePointTime)).toBe(true);
    expect(result.markers.every(point => point.id === `hourly:${activeHour}`)).toBe(true);
    expect(result.markerIDByTime[livePointTime]).toBe(`hourly:${activeHour}`);
    expect(result.markerDataByID[`hourly:${activeHour}`]).toMatchObject({
      receive: { amount: '0.01', count: 2, estimated: true },
      send: { amount: '0.02', count: 1, estimated: false },
      transactionCount: 3,
    });
  });

  // A lagging-rate close retains both preceding-period transactions while the current dot follows live updates.
  it.each([
    { source: 'daily' as TMarkerSource, periodStart: '2026-03-28T00:00:00Z', interval: 24 * 60 * 60 },
    { source: 'hourly' as TMarkerSource, periodStart: '2026-03-29T13:00:00Z', interval: 60 * 60 },
  ])('keeps $source dots in separate buckets across live updates after delayed rates', ({ source, periodStart: periodStartISO, interval }) => {
    const periodStart = Date.parse(periodStartISO) / 1000;
    const closingTime = periodStart + interval - 1;
    const currentPeriodStart = periodStart + interval;
    // The preceding bucket contains transactions at :30 and :55 although rate history ends at :50.
    const transactionMarkers = [marker(periodStart, 1, 1), marker(currentPeriodStart, 1, 0)];

    for (const minute of [10, 15]) {
      const liveTime = currentPeriodStart + minute * 60;
      const result = buildChartMarkers(
        transactionMarkers,
        source,
        [chartPoint(closingTime), chartPoint(liveTime)],
        { mixed: 'gray', outline: 'white', receive: 'blue', send: 'red' },
      );

      expect(result.markerData.map(point => point.markerTime)).toEqual([closingTime, liveTime]);
      expect(result.markerIDByTime[closingTime]).toBe(`${source}:${periodStart}`);
      expect(result.markerIDByTime[liveTime]).toBe(`${source}:${currentPeriodStart}`);
      expect(result.markerData.map(point => point.transactionCount)).toEqual([2, 1]);
      expect(result.markerDataByID[`${source}:${periodStart}`]).toMatchObject({
        receive: { count: 1 },
        send: { count: 1 },
      });
      expect(result.markers).toHaveLength(4);
    }
  });

  // A stale-rate endpoint keeps its period's dots, including unpriced transactions, without showing later periods.
  it.each([
    { source: 'daily' as TMarkerSource, periodStart: '2026-03-28T00:00:00Z', interval: 24 * 60 * 60 },
    { source: 'hourly' as TMarkerSource, periodStart: '2026-03-29T13:00:00Z', interval: 60 * 60 },
  ])('keeps $source dots at the final available rate time', ({ source, periodStart: periodStartISO, interval }) => {
    const periodStart = Date.parse(periodStartISO) / 1000;
    const precedingClose = periodStart - 1;
    const rateCutoff = periodStart + interval / 2;
    // The bucket contains a priced receipt before the cutoff and an unpriced send after it.
    const cutoffMarker = marker(periodStart, 1, 1);
    cutoffMarker.receive.estimated = false;
    cutoffMarker.send.amount = '';
    const result = buildChartMarkers(
      [marker(periodStart - interval, 1, 0), cutoffMarker, marker(periodStart + interval, 1, 0)],
      source,
      [chartPoint(precedingClose), chartPoint(rateCutoff)],
      { mixed: 'gray', outline: 'white', receive: 'blue', send: 'red' },
    );

    expect(result.markerData.map(point => point.markerTime)).toEqual([precedingClose, rateCutoff]);
    expect(result.markerIDByTime[rateCutoff]).toBe(`${source}:${periodStart}`);
    expect(result.markerDataByID[`${source}:${periodStart}`]).toMatchObject({
      receive: { count: 1, estimated: false },
      send: { count: 1, amount: '', estimated: false },
      transactionCount: 2,
    });
    expect(result.markerDataByID[`${source}:${periodStart + interval}`]).toBeUndefined();
    expect(result.markers).toHaveLength(4);
  });
});

describe('chart dates', () => {
  afterEach(() => {
    vi.unstubAllEnvs();
  });

  // Hourly closes advance across midnight; daily and final points keep their exact instant.
  it('prepares display dates from second timestamps using the final point time', () => {
    vi.stubEnv('TZ', 'UTC');
    const timestamp = Date.parse('2026-03-28T10:59:59Z') / 1000;

    for (const lastPointTime of [timestamp + 1, undefined]) {
      expect(getChartDisplayDate(timestamp, 'hourly', lastPointTime).toISOString()).toBe('2026-03-28T11:00:00.000Z');
    }
    expect(getChartDisplayDate(timestamp, 'hourly', timestamp).toISOString()).toBe('2026-03-28T10:59:59.000Z');
    expect(getChartDisplayDate(timestamp, 'daily', timestamp + 1).toISOString()).toBe('2026-03-28T10:59:59.000Z');
    const midnightClose = getChartDisplayDate(Date.parse('2026-03-28T23:59:59Z') / 1000, 'hourly', undefined);
    expect(formatChartDate(midnightClose, 'en-GB', 'hourly')).toBe('29/03/2026, 00:00');
  });

  // Daily closes keep their UTC date and axis defaults in timezones on either side of UTC.
  it.each(['Europe/Prague', 'America/Los_Angeles'])('keeps closing dates in UTC with local timezone %s', timezone => {
    vi.stubEnv('TZ', timezone);

    const marchClose = getChartDisplayDate(Date.parse('2026-03-29T23:59:59Z') / 1000, 'daily', undefined);
    const octoberClose = getChartDisplayDate(Date.parse('2026-10-25T23:59:59Z') / 1000, 'daily', undefined);
    expect(formatChartDate(marchClose, 'en-GB', 'daily')).toBe('29/03/2026');
    expect(formatChartDate(octoberClose, 'en-GB', 'daily')).toBe('25/10/2026');
    for (const tickMarkType of [TickMarkType.Year, TickMarkType.Month, TickMarkType.DayOfMonth, TickMarkType.Time, TickMarkType.TimeWithSeconds]) {
      expect(formatChartTick(marchClose, 'en-GB', 'daily', tickMarkType)).toBeNull();
    }
  });

  // Hourly axis and tooltip times agree across DST, advancing closes while keeping live/stale snapshot times exact.
  it.each([
    { timezone: 'Europe/Prague', date: '2026-03-29', closing: '29/03/2026, 03:00', live: '29/03/2026, 03:30' },
    { timezone: 'Europe/Prague', date: '2026-10-25', closing: '25/10/2026, 02:00', live: '25/10/2026, 02:30' },
    { timezone: 'America/Los_Angeles', date: '2026-03-29', closing: '28/03/2026, 18:00', live: '28/03/2026, 18:30' },
    { timezone: 'America/Los_Angeles', date: '2026-10-25', closing: '24/10/2026, 18:00', live: '24/10/2026, 18:30' },
  ])('shows hourly closing and live times in $timezone on $date', ({ timezone, date, closing, live }) => {
    vi.stubEnv('TZ', timezone);

    const liveTimestamp = Date.parse(`${date}T01:30:00Z`) / 1000;
    const closingDate = getChartDisplayDate(Date.parse(`${date}T00:59:59Z`) / 1000, 'hourly', liveTimestamp);
    const liveDate = getChartDisplayDate(liveTimestamp, 'hourly', liveTimestamp);
    expect(formatChartDate(closingDate, 'en-GB', 'hourly')).toBe(closing);
    expect(formatChartDate(liveDate, 'en-GB', 'hourly')).toBe(live);
    expect(formatChartTick(closingDate, 'en-GB', 'hourly', TickMarkType.Time)).toBe(closing.slice(-5));
    expect(formatChartTick(liveDate, 'en-GB', 'hourly', TickMarkType.Time)).toBe(live.slice(-5));
  });

  // Hourly date ticks use the local calendar even when the UTC date, month and year differ.
  it.each([
    { timezone: 'Europe/Prague', at: '2025-12-31T23:30:00Z', year: '2026', month: 'Jan', day: '1' },
    { timezone: 'America/Los_Angeles', at: '2026-01-01T00:30:00Z', year: '2025', month: 'Dec', day: '31' },
  ])('uses the local date for hourly ticks in $timezone', ({ timezone, at, year, month, day }) => {
    vi.stubEnv('TZ', timezone);

    const date = new Date(at);
    expect(formatChartTick(date, 'en-GB', 'hourly', TickMarkType.Year)).toBe(year);
    expect(formatChartTick(date, 'en-GB', 'hourly', TickMarkType.Month)).toBe(month);
    expect(formatChartTick(date, 'en-GB', 'hourly', TickMarkType.DayOfMonth)).toBe(day);
  });

  // Tooltips and local axis ticks retain final endpoint times; only completed closes advance to the boundary.
  it('keeps live and stale endpoint seconds unchanged on the local axis', () => {
    vi.stubEnv('TZ', 'Europe/Prague');
    const timestamp = Date.parse('2026-03-28T10:59:59Z') / 1000;
    const endpointDate = getChartDisplayDate(timestamp, 'hourly', timestamp);
    const closingDate = getChartDisplayDate(timestamp, 'hourly', timestamp + 1);

    expect(formatChartTick(endpointDate, 'en-GB', 'hourly', TickMarkType.Time)).toBe('11:59');
    expect(formatChartTick(endpointDate, 'en-GB', 'hourly', TickMarkType.TimeWithSeconds)).toBe('11:59:59');
    expect(formatChartTick(closingDate, 'en-GB', 'hourly', TickMarkType.TimeWithSeconds)).toBe('12:00:00');
    expect(formatChartDate(endpointDate, 'en-GB', 'hourly')).toBe('28/03/2026, 11:59');
  });
});
