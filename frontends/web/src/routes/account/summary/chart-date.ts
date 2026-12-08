// SPDX-License-Identifier: Apache-2.0

import { TickMarkType, type Time } from 'lightweight-charts';
import type { TMarkerSource } from './chart-markers';

const tickOptions: Record<TickMarkType, Intl.DateTimeFormatOptions> = {
  [TickMarkType.Year]: { year: 'numeric' },
  [TickMarkType.Month]: { month: 'short' },
  [TickMarkType.DayOfMonth]: { day: 'numeric' },
  [TickMarkType.Time]: { hour12: false, hour: '2-digit', minute: '2-digit' },
  [TickMarkType.TimeWithSeconds]: { hour12: false, hour: '2-digit', minute: '2-digit', second: '2-digit' },
};

export const getChartDisplayDate = (
  timestamp: number,
  source: TMarkerSource,
  lastPointTime: number | Time | undefined,
): Date => {
  const isHourlyClose = source === 'hourly' && timestamp !== lastPointTime;
  // Hourly closing balances are sampled one second before the end of the period.
  return new Date((timestamp + (isHourlyClose ? 1 : 0)) * 1000);
};

export const formatChartTick = (
  date: Date,
  lang: string,
  source: TMarkerSource,
  tickMarkType: TickMarkType,
): string | null => source === 'hourly'
  ? date.toLocaleString(lang, tickOptions[tickMarkType])
  : null;

export const formatChartDate = (
  date: Date,
  lang: string,
  source: TMarkerSource,
): string => date.toLocaleString(lang, {
  year: 'numeric',
  month: '2-digit',
  day: '2-digit',
  ...(source === 'hourly' ? {
    hour: '2-digit',
    minute: '2-digit',
  } : {
    timeZone: 'UTC',
  }),
});
