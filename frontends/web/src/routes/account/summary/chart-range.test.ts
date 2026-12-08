// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest';
import { calculateChartValueDifference, getChartVisibleRange } from './chart-range';

describe('calculateChartValueDifference', () => {
  it('calculates a full withdrawal as a 100% loss', () => {
    expect(calculateChartValueDifference(100, 0)).toBe(-1);
  });

  it('returns undefined when the ending value is unavailable', () => {
    expect(calculateChartValueDifference(100, null)).toBeUndefined();
  });
});

describe('getChartVisibleRange', () => {
  // Month and year ranges forward the backend's one-second start offset without recomputing it.
  it.each([
    { display: 'month' as const, start: '2025-12-31T14:59:59Z' },
    { display: 'year' as const, start: '2025-01-31T14:59:59Z' },
  ])('preserves the backend daytime $display start offset and rounds the end to the current UTC hour', ({ display, start }) => {
    const now = new Date('2026-01-31T15:30:45.000Z');
    const startTimestamp = Date.parse(start) / 1000;

    expect(getChartVisibleRange(display, startTimestamp, now)).toEqual({
      from: startTimestamp,
      to: Date.parse('2026-01-31T15:00:00.000Z') / 1000,
    });
  });

  // Midnight daily ranges include the preceding close so the first day's change stays visible.
  it.each([
    { display: 'month' as const, start: '2026-11-07T23:59:59Z' },
    { display: 'year' as const, start: '2025-12-07T23:59:59Z' },
  ])('includes the backend midnight $display closing baseline without rounding it forward', ({ display, start }) => {
    const startTimestamp = Date.parse(start) / 1000;
    const now = new Date('2026-12-08T00:10:00Z');

    expect(getChartVisibleRange(display, startTimestamp, now)).toEqual({
      from: startTimestamp,
      to: Date.parse('2026-12-08T00:00:00Z') / 1000,
    });
  });

  // The preceding hourly close is the weekly baseline; rounding it up would hide the first hour's change.
  it('includes the backend weekly closing baseline without rounding it to the next hour', () => {
    const now = new Date('2026-12-08T14:10:00Z');
    const startTimestamp = Date.parse('2026-12-01T13:59:59Z') / 1000;

    expect(getChartVisibleRange('week', startTimestamp, now)).toEqual({
      from: startTimestamp,
      to: Date.parse('2026-12-08T14:00:00Z') / 1000,
    });
  });

  // DST changes in the displayed local time must not shift the backend's UTC weekly baseline.
  it.each([
    { now: '2026-03-29T16:30:45+02:00', start: '2026-03-22T13:59:59Z', end: '2026-03-29T14:00:00Z' },
    { now: '2026-10-25T15:30:45+01:00', start: '2026-10-18T13:59:59Z', end: '2026-10-25T14:00:00Z' },
  ])('preserves the UTC weekly closing baseline across DST at $now', ({ now, start, end }) => {
    const startTimestamp = Date.parse(start) / 1000;

    expect(getChartVisibleRange('week', startTimestamp, new Date(now))).toEqual({
      from: startTimestamp,
      to: Date.parse(end) / 1000,
    });
  });

  it('fits all available content for the all-time display', () => {
    expect(getChartVisibleRange('all', null)).toBeUndefined();
  });
});
