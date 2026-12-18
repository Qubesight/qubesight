// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';

export interface LegendItem {
  key: string;
  label: React.ReactNode;
  color: string;
  /** Right-aligned tabular value (optional). */
  value?: React.ReactNode;
  onClick?: () => void;
}

/** Legend (design language 7): small square + name + value; sits outside the chart. Row layout (vertical) or horizontal flow. */
/** wrap: in a narrow box the value drops below the name line (at least 8 letters of the name stay visible); a row may take two lines. */
/** fullLabels: labels wrap onto more lines instead of being cut (cards where the whole class name must stay readable). */
export default function ChartLegend({ items, inline = false, wrap = false, fullLabels = false, className = '' }: { items: LegendItem[]; inline?: boolean; wrap?: boolean; fullLabels?: boolean; className?: string }) {
  if (items.length === 0) return null;
  return (
    <ul className={`${inline ? 'flex flex-wrap gap-x-4 gap-y-1' : 'space-y-1.5'} text-xs ${className}`} data-testid="chart-legend">
      {items.map((it) => {
        const square = <span className={`h-2 w-2 shrink-0 rounded-[2px] ${fullLabels ? 'mt-[5px]' : ''}`} style={{ background: it.color }} aria-hidden="true" />;
        const inner = fullLabels ? (
          // Full label: the name wraps next to its square, the value goes on its own line under the name.
          <>
            {square}
            <span className="min-w-0 flex-1 leading-snug">
              <span className="block text-muted">{it.label}</span>
              {it.value != null && <span className="block whitespace-nowrap tabular-nums text-foreground">{it.value}</span>}
            </span>
          </>
        ) : (
          <>
            {square}
            <span className={`truncate text-muted ${wrap && !inline ? 'min-w-[8ch] flex-1' : 'min-w-0'}`}>{it.label}</span>
            {it.value != null && <span className={`${inline ? '' : 'ml-auto'} shrink-0 whitespace-nowrap tabular-nums text-foreground`}>{it.value}</span>}
          </>
        );
        return (
          <li key={it.key} className="min-w-0">
            {it.onClick ? (
              <button type="button" onClick={it.onClick} className={`flex w-full min-w-0 cursor-pointer items-center gap-2 text-left hover:text-foreground ${wrap ? 'flex-wrap gap-y-0' : ''}`}>{inner}</button>
            ) : (
              <div className={`flex min-w-0 ${fullLabels ? 'items-start' : 'items-center'} gap-2 ${wrap && !fullLabels ? 'flex-wrap gap-y-0' : ''}`}>{inner}</div>
            )}
          </li>
        );
      })}
    </ul>
  );
}
