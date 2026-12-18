// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Shared chart theme (design language 7): thin line, very faint area, 3-4 horizontal hairline grid lines, small faded axis text.
// Colors come from CSS tokens (globals.css --chart-*), so dark and light themes render with the same code. At most 3 categorical
// colors in a chart, in fixed order; a single series is always the accent color.

export const SERIES = ['var(--chart-1)', 'var(--chart-2)', 'var(--chart-3)'] as const;
export const NEUTRAL = 'var(--muted-foreground)';
export const seriesColor = (i: number): string => SERIES[i] ?? NEUTRAL;

export const AXIS_TICK = { fill: 'var(--chart-axis)', fontSize: 12 } as const;

/** No vertical grid on the time axis; the axis line is a hairline. */
export const xAxisProps = {
  tickLine: false,
  axisLine: { stroke: 'var(--chart-grid)' },
  tickMargin: 8,
  tick: AXIS_TICK,
  minTickGap: 40,
} as const;

/** Single y axis: no line, 4 ticks (3-4 horizontal grid lines). */
export const yAxisProps = {
  tickLine: false,
  axisLine: false,
  tickMargin: 4,
  tick: AXIS_TICK,
  tickCount: 4,
  allowDecimals: false,
} as const;

export const gridProps = { vertical: false, stroke: 'var(--chart-grid)', strokeWidth: 1 } as const;

export const LINE = { strokeWidth: 2, strokeLinejoin: 'round', strokeLinecap: 'round' } as const;
export const AREA_FILL_OPACITY = 0.1;

/** On hover a single small dot, ring in the surface color. */
export const activeDot = (color: string) => ({ r: 3.5, fill: color, stroke: 'var(--surface)', strokeWidth: 2 });

/** Thin bars: <= 16px, single color, 2-3px rounded at the data end. */
export const BAR = { barSize: 14, radiusH: [0, 3, 3, 0] as [number, number, number, number], radiusV: [3, 3, 0, 0] as [number, number, number, number] };
export const BAR_CURSOR = { fill: 'var(--foreground)', fillOpacity: 0.04 };
export const LINE_CURSOR = { stroke: 'var(--border-strong)', strokeWidth: 1 };

/** Flat surface + hairline for Recharts <Tooltip> (when there is no ChartTooltip). */
export const TOOLTIP_STYLE = {
  contentStyle: { background: 'var(--surface)', border: '1px solid var(--border-strong)', borderRadius: 6, fontSize: 13, color: 'var(--foreground)', boxShadow: 'none', padding: '8px 10px' },
  itemStyle: { color: 'var(--foreground)' },
  labelStyle: { color: 'var(--muted-foreground)', fontWeight: 400, marginBottom: 4 },
};
