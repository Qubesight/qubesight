// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import InfoHint from './InfoHint';

export interface MetaItem {
  label: React.ReactNode;
  value: React.ReactNode;
  /** Short explanation behind an (i) next to the label. */
  hint?: React.ReactNode;
  /** Tooltip on the value (e.g. the exact time behind "3 min ago"). */
  title?: string;
  hidden?: boolean;
  testId?: string;
}

export interface MetaListProps {
  items: MetaItem[];
  /**
   * inline (default): one row of label-over-value pairs for headers and strips, wrapping when narrow.
   * grid: two columns (label | value) for detail panes and dialogs.
   */
  layout?: 'inline' | 'grid';
  className?: string;
  testId?: string;
}

/** Label/value pairs. Replaces "a - b - c" metadata sentences: every fact gets its own label. Empty values show "-". */
export default function MetaList({ items, layout = 'inline', className = '', testId }: MetaListProps) {
  const shown = items.filter((x) => !x.hidden);
  const val = (v: React.ReactNode) => (v === null || v === undefined || v === '' ? '—' : v);
  if (layout === 'grid') {
    return (
      <dl className={`grid grid-cols-[minmax(120px,max-content)_1fr] gap-x-4 gap-y-1.5 text-sm ${className}`} data-testid={testId}>
        {shown.map((x, i) => (
          <React.Fragment key={i}>
            <dt className="flex items-center gap-1 text-xs text-muted">
              {x.label}
              {x.hint && <InfoHint text={x.hint} />}
            </dt>
            <dd className="min-w-0 break-words text-foreground" title={x.title} data-testid={x.testId}>
              {val(x.value)}
            </dd>
          </React.Fragment>
        ))}
      </dl>
    );
  }
  return (
    <dl className={`flex flex-wrap items-start gap-x-6 gap-y-2 ${className}`} data-testid={testId}>
      {shown.map((x, i) => (
        <div key={i} className="min-w-0">
          <dt className="flex items-center gap-1 text-xs text-muted">
            {x.label}
            {x.hint && <InfoHint text={x.hint} />}
          </dt>
          <dd className="mt-0.5 truncate text-sm text-foreground" title={x.title} data-testid={x.testId}>
            {val(x.value)}
          </dd>
        </div>
      ))}
    </dl>
  );
}
