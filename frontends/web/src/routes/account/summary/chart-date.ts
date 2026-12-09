// SPDX-License-Identifier: Apache-2.0

import { TickMarkType } from 'lightweight-charts';
import type { TMarkerSource } from './chart-markers';

const tickOptions: Record<TickMarkType, Intl.DateTimeFormatOptions> = {
  [TickMarkType.Year]: { year: 'numeric' },
  [TickMarkType.Month]: { month: 'short' },
  [TickMarkType.DayOfMonth]: { day: 'numeric' },
  [TickMarkType.Time]: { hour12: false, hour: '2-digit', minute: '2-digit' },
  [TickMarkType.TimeWithSeconds]: { hour12: false, hour: '2-digit', minute: '2-digit', second: '2-digit' },
};

export const formatChartTick = (
  date: number,
  lang: string,
  source: TMarkerSource,
  tickMarkType: TickMarkType,
  isClosingPoint = false,
): string | null => source === 'hourly'
  ? new Date(date + (isClosingPoint ? 1000 : 0)).toLocaleString(lang, tickOptions[tickMarkType])
  : null;

export const formatChartDate = (
  date: number,
  lang: string,
  source: TMarkerSource,
  isClosingPoint = false,
): string => new Date(date + (source === 'hourly' && isClosingPoint ? 1000 : 0)).toLocaleString(lang, {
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
