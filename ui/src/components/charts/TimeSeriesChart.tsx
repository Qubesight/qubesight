// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import { Area, AreaChart, CartesianGrid, ResponsiveContainer, Tooltip, XAxis, YAxis } from 'recharts';
import ChartTooltip from './ChartTooltip';
import { AREA_FILL_OPACITY, LINE, LINE_CURSOR, activeDot, gridProps, seriesColor, xAxisProps, yAxisProps } from './theme';
import { fmtCompact, fmtNum } from '@/lib/format';

export interface TimeSeries {
  key: string;
  label: string;
  color?: string;
}

/**
 * Time series (line + very faint area): 1.75px line, 10% area, a single point on hover, 4 horizontal hairline lines, a single y axis. `stacked` stacks the series
 * (e.g. live + archive). No animation. Height comes from the container (ResponsiveContainer 100%).
 */
export default function TimeSeriesChart({
  data,
  xKey,
  series,
  stacked = false,
  yFormat = fmtCompact,
  tooltipFormat = fmtNum,
  xTickFormatter,
  hideZeroInTooltip = true,
}: {
  data: Record<string, unknown>[];
  xKey: string;
  series: TimeSeries[];
  stacked?: boolean;
  yFormat?: (n: number) => string;
  tooltipFormat?: (n: number) => string;
  xTickFormatter?: (v: string) => string;
  hideZeroInTooltip?: boolean;
}) {
  const names: Record<string, string> = {};
  series.forEach((s) => { names[s.key] = s.label; });
  return (
    <ResponsiveContainer width="100%" height="100%">
      <AreaChart data={data} margin={{ top: 8, right: 8, left: 0, bottom: 0 }}>
        <CartesianGrid {...gridProps} />
        <XAxis dataKey={xKey} {...xAxisProps} tickFormatter={xTickFormatter} />
        <YAxis {...yAxisProps} tickFormatter={(v) => yFormat(Number(v))} width="auto" />
        <Tooltip content={<ChartTooltip format={tooltipFormat} names={names} hideZero={hideZeroInTooltip} />} cursor={LINE_CURSOR} isAnimationActive={false} />
        {series.map((s, i) => {
          const color = s.color ?? seriesColor(i);
          return (
            <Area
              key={s.key}
              type="monotone"
              dataKey={s.key}
              name={s.label}
              stackId={stacked ? 'v' : undefined}
              stroke={color}
              {...LINE}
              fill={color}
              fillOpacity={AREA_FILL_OPACITY}
              dot={false}
              activeDot={activeDot(color)}
              isAnimationActive={false}
            />
          );
        })}
      </AreaChart>
    </ResponsiveContainer>
  );
}
