// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';

interface Entry {
  name?: string | number;
  value?: number | string;
  color?: string;
  dataKey?: string | number;
  payload?: Record<string, unknown>;
}

/**
 * Shared chart tooltip: flat surface, hairline border, no shadow. Row = small square + name + right-aligned tabular value.
 * Usage: <Tooltip content={<ChartTooltip format={fmtNum} />} cursor={LINE_CURSOR} />
 */
export default function ChartTooltip({
  active,
  payload,
  label,
  format,
  labelFormat,
  names,
  hideZero = false,
}: {
  active?: boolean;
  payload?: Entry[];
  label?: string | number;
  format?: (v: number) => string;
  labelFormat?: (label: string | number | undefined, payload: Entry[]) => React.ReactNode;
  /** Series key -> display name. */
  names?: Record<string, string>;
  /** Hides rows whose value is 0. */
  hideZero?: boolean;
}) {
  if (!active || !payload || payload.length === 0) return null;
  const rows = payload.filter((p) => !(hideZero && !Number(p.value)));
  const head = labelFormat ? labelFormat(label, payload) : (payload[0]?.payload?.fullDate as string | undefined) ?? label;
  return (
    <div className="min-w-[160px] rounded-md border border-border-strong bg-surface px-2.5 py-2 text-xs text-foreground" data-testid="chart-tooltip">
      {head !== undefined && head !== '' && <div className="mb-1.5 text-muted">{head}</div>}
      <div className="space-y-1">
        {rows.map((p, i) => (
          <div key={`${p.dataKey ?? i}`} className="flex items-center justify-between gap-4">
            <span className="flex min-w-0 items-center gap-1.5">
              <span className="h-2 w-2 shrink-0 rounded-[2px]" style={{ background: p.color }} aria-hidden="true" />
              <span className="truncate text-muted">{names?.[String(p.dataKey)] ?? p.name}</span>
            </span>
            <span className="tabular-nums">{format ? format(Number(p.value)) : String(p.value)}</span>
          </div>
        ))}
      </div>
    </div>
  );
}
