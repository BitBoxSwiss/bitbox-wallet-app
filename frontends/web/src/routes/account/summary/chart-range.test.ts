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
  // Every range forwards the backend's closing baseline unchanged and rounds only the end.
  it.each([
    { display: 'week' as const, start: '2026-01-24T14:59:59Z' },
    { display: 'month' as const, start: '2025-12-31T14:59:59Z' },
    { display: 'year' as const, start: '2025-01-31T14:59:59Z' },
  ])('preserves the backend $display start and rounds the end to the current UTC hour', ({ display, start }) => {
    const now = new Date('2026-01-31T15:30:45.000Z');
    const startTimestamp = Date.parse(start) / 1000;

    expect(getChartVisibleRange(display, startTimestamp, now)).toEqual({
      from: startTimestamp,
      to: Date.parse('2026-01-31T15:00:00.000Z') / 1000,
    });
  });

  it('fits all available content for the all-time display', () => {
    expect(getChartVisibleRange('all', null)).toBeUndefined();
  });
});
