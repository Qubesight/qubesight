// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import { NEUTRAL, SERIES } from './theme';

export interface DonutItem {
  key: string;
  label: string;
  value: number;
  color?: string;
}

/** Slice color: the first three slices use the series colors in fixed order, the rest neutral tones (at most 3 colors in a chart). */
export function ringColor(i: number): string {
  if (i < SERIES.length) return SERIES[i];
  const tints = [0.7, 0.5, 0.35, 0.25];
  return `color-mix(in srgb, ${NEUTRAL} ${Math.round((tints[i - SERIES.length] ?? 0.2) * 100)}%, transparent)`;
}

/** The center number must fit inside the ring: font size from text length and ring diameter (shrinks from 20px; the Large text scale 1.14 is taken into account). */
export function centerFontPx(v: React.ReactNode, size: number, thickness: number): number | null {
  if (typeof v !== 'string' && typeof v !== 'number') return null;
  const len = String(v).length;
  if (len === 0) return null;
  const inner = size - thickness * 2 - 8;
  const px = Math.floor(inner / (len * 0.62 * 1.14));
  return px >= 20 ? null : Math.max(11, px);
}

/**
 * Thin ring (design language 7): ~7px thick at 120px, one large number in the center and a small label. Legend is outside (ChartLegend). Pure SVG.
 * 2px gap between slices; a single faded ring for empty data.
 */
export default function Donut({
  items,
  size = 120,
  thickness = 7,
  centerValue,
  centerTitle,
  centerLabel,
  className = '',
}: {
  items: DonutItem[];
  size?: number;
  thickness?: number;
  centerValue?: React.ReactNode;
  /** Exact figure behind a shortened centre value: hover text and the text a screen reader reads. */
  centerTitle?: string;
  centerLabel?: React.ReactNode;
  className?: string;
}) {
  const r = (size - thickness) / 2;
  const c = 2 * Math.PI * r;
  const total = items.reduce((a, i) => a + Math.max(0, i.value), 0);
  const gap = items.filter((i) => i.value > 0).length > 1 ? 2 : 0;
  let acc = 0;
  return (
    <div className={`relative shrink-0 ${className}`} style={{ width: size, height: size }} data-testid="donut">
      <svg width={size} height={size} viewBox={`0 0 ${size} ${size}`} role="img" aria-hidden="true">
        <circle cx={size / 2} cy={size / 2} r={r} fill="none" stroke="var(--border)" strokeWidth={thickness} />
        {total > 0 &&
          items.map((it, i) => {
            if (it.value <= 0) return null;
            const len = (it.value / total) * c;
            const seg = Math.max(0.5, len - gap);
            const el = (
              <circle
                key={it.key}
                cx={size / 2}
                cy={size / 2}
                r={r}
                fill="none"
                stroke={it.color ?? ringColor(i)}
                strokeWidth={thickness}
                strokeDasharray={`${seg} ${c - seg}`}
                strokeDashoffset={-acc}
                transform={`rotate(-90 ${size / 2} ${size / 2})`}
              />
            );
            acc += len;
            return el;
          })}
      </svg>
      {(centerValue != null || centerLabel != null) && (
        <div className="absolute inset-0 flex flex-col items-center justify-center text-center">
          {centerValue != null && (
            <span
              className="text-xl font-medium leading-tight tabular-nums text-foreground whitespace-nowrap"
              style={centerFontPx(centerValue, size, thickness) ? { fontSize: `calc(${centerFontPx(centerValue, size, thickness)}px * var(--qs-ts, 1))` } : undefined}
              data-testid="donut-center"
              title={centerTitle}
              aria-label={centerTitle}
            >
              {centerValue}
            </span>
          )}
          {centerLabel != null && <span className="max-w-[80%] truncate text-xs text-muted">{centerLabel}</span>}
        </div>
      )}
    </div>
  );
}
