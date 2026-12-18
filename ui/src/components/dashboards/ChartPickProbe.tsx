// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Layer 0 of chartPick: placed inside the chart (child of BarChart / ComposedChart), reads the category-axis scale and the plot area
// through recharts' public hooks, and hands ChartPick a locator that turns a click coordinate into a row index. Renders nothing.
import { useEffect } from 'react';
import { useChartLayout, usePlotArea, useXAxisScale, useYAxisScale } from 'recharts';
import { bandIndex, type AxisScale, type ChartPick } from '@/components/dashboards/chartPick';

export function ChartPickProbe({ pick, values, xAxisId, yAxisId }: {
  pick: ChartPick;
  /** Category values of the rows (dataKey of the category axis), in row order. */
  values: readonly unknown[];
  xAxisId?: string | number;
  yAxisId?: string | number;
}) {
  const layout = useChartLayout();
  const plot = usePlotArea();
  const xScale = useXAxisScale(xAxisId);
  const yScale = useYAxisScale(yAxisId);
  useEffect(() => {
    const scale = (layout === 'vertical' ? yScale : xScale) as AxisScale | undefined;
    pick.setLocator((x, y) => bandIndex({ layout, plot, scale, values }, x, y));
    return () => pick.setLocator(null);
  }, [pick, layout, plot, xScale, yScale, values]);
  return null;
}
