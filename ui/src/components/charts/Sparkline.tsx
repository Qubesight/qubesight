// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';

/**
 * Soft line under a KPI box: single series, 1.5px line, very faint area (design language 7). Pure SVG: no axis, tooltip or animation,
 * so it is light and fast. Not drawn if there are fewer than four points.
 */
export default function Sparkline({
  values,
  color = 'var(--chart-1)',
  height = 28,
  className = '',
}: {
  values: number[];
  color?: string;
  height?: number;
  className?: string;
}) {
  if (!values || values.length < 4) return null;
  const w = 100;
  const h = 24;
  const max = Math.max(...values);
  const min = Math.min(...values);
  const span = max - min || 1;
  const step = w / (values.length - 1);
  const pts = values.map((v, i) => [i * step, h - 2 - ((v - min) / span) * (h - 4)] as const);
  const line = pts.map(([x, y], i) => `${i === 0 ? 'M' : 'L'}${Math.round(x * 100) / 100},${Math.round(y * 100) / 100}`).join(' ');
  const area = `${line} L${w},${h} L0,${h} Z`;
  return (
    <svg viewBox={`0 0 ${w} ${h}`} preserveAspectRatio="none" width="100%" height={height} className={className} aria-hidden="true" data-testid="sparkline">
      <path d={area} fill={color} fillOpacity={0.1} stroke="none" />
      <path d={line} fill="none" stroke={color} strokeWidth={1.5} strokeLinejoin="round" strokeLinecap="round" vectorEffect="non-scaling-stroke" />
    </svg>
  );
}
