// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';

export interface BarListItem {
  key: string;
  label: React.ReactNode;
  value: number;
  /** Small, faded extra text next to the value (e.g. percent). */
  hint?: React.ReactNode;
  title?: string;
  onClick?: () => void;
}

/**
 * Bar list (design language 7): each row has the name on the left, the value on the right (tabular); a thin 2px track below. Single color (accent), no
 * per-category colors. The track scales to the largest value.
 */
export default function BarList({
  items,
  format = (n) => String(n),
  valueNode,
  max,
  color = 'var(--chart-1)',
  className = '',
  labelClassName = '',
  rowHeight,
}: {
  items: BarListItem[];
  format?: (n: number) => string;
  /** Value cell as a node (e.g. a compact number with the exact value on hover); wins over `format`. */
  valueNode?: (n: number) => React.ReactNode;
  max?: number;
  color?: string;
  className?: string;
  labelClassName?: string;
  /** Fixed height given to each row (px; single-screen layout): rows stack from the top, even a single row does not stretch. */
  rowHeight?: number;
}) {
  const top = max ?? Math.max(1, ...items.map((i) => i.value));
  return (
    <ul className={rowHeight ? `grid grid-cols-1 content-start ${className}` : `space-y-2 ${className}`} style={rowHeight ? { gridAutoRows: `${rowHeight}px` } : undefined}>
      {items.map((it) => {
        const pct = Math.max(it.value > 0 ? 2 : 0, Math.min(100, (it.value / top) * 100));
        const row = (
          <>
            <span className="flex items-baseline justify-between gap-3 text-sm">
              <span className={`min-w-0 truncate font-medium text-foreground ${labelClassName}`} title={it.title}>{it.label}</span>
              <span className="flex shrink-0 items-baseline gap-2 tabular-nums">
                {it.hint != null && <span className="text-xs text-muted">{it.hint}</span>}
                <span className="font-medium text-foreground">{valueNode ? valueNode(it.value) : format(it.value)}</span>
              </span>
            </span>
            <span className="mt-1 block h-[2px] w-full rounded-full bg-border" aria-hidden="true">
              <span className="block h-full rounded-full" style={{ width: `${pct}%`, background: color }} />
            </span>
          </>
        );
        return (
          <li key={it.key} className={rowHeight ? '-mx-2 flex min-h-0 min-w-0 flex-col justify-center rounded-md px-2 hover:bg-surface-2' : ''}>
            {it.onClick ? (
              <button type="button" onClick={it.onClick} className="block w-full cursor-pointer text-left hover:opacity-80">{row}</button>
            ) : (
              <div>{row}</div>
            )}
          </li>
        );
      })}
    </ul>
  );
}
