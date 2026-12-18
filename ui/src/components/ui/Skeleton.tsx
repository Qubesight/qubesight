// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import { useI18n } from '@/i18n';

// Loading skeleton: until data arrives it shows the shape of the page/tab with gray, static lines (no pulse); instead of a blank screen "loading"
// gives the impression of loading and the page does not jump when content arrives. A single "Loading" status is announced to screen readers; the boxes are hidden.
// With "reduce motion" the pulse stops (motion-safe).

export function Skeleton({ className = '' }: { className?: string }) {
  return <span aria-hidden="true" className={`qs-skeleton block ${className}`} />;
}

function Status({ children, className = '', testId }: { children: React.ReactNode; className?: string; testId?: string }) {
  const { t } = useI18n();
  return (
    <div role="status" aria-live="polite" aria-busy="true" className={className} data-testid={testId || 'skeleton'}>
      <span className="sr-only">{t('common.loading')}</span>
      {children}
    </div>
  );
}

/** Text lines (the last line is short). */
export function SkeletonText({ lines = 3, className = '' }: { lines?: number; className?: string }) {
  return (
    <Status className={`space-y-2 ${className}`}>
      {Array.from({ length: lines }, (_, i) => (
        <Skeleton key={i} className={`h-3 ${i === lines - 1 ? 'w-2/3' : 'w-full'}`} />
      ))}
    </Status>
  );
}

/** Card/KPI grid. */
export function SkeletonCards({ count = 4, className = '' }: { count?: number; className?: string }) {
  return (
    <Status className={`grid gap-3 sm:grid-cols-2 xl:grid-cols-4 ${className}`}>
      {Array.from({ length: count }, (_, i) => (
        <div key={i} className="rounded-lg border border-border bg-surface p-4 space-y-3">
          <Skeleton className="h-3 w-1/3" />
          <Skeleton className="h-6 w-1/2" />
          <Skeleton className="h-3 w-3/4" />
        </div>
      ))}
    </Status>
  );
}

/** Table: header row + body rows. */
export function SkeletonTable({ rows = 5, cols = 4, className = '' }: { rows?: number; cols?: number; className?: string }) {
  const row = (key: number, head = false) => (
    <div key={key} className="grid gap-3 px-4 py-3" style={{ gridTemplateColumns: `repeat(${cols}, minmax(0, 1fr))` }}>
      {Array.from({ length: cols }, (_, c) => (
        <Skeleton key={c} className={`${head ? 'h-2.5 w-1/2' : 'h-3'} ${!head && c === cols - 1 ? 'w-2/3' : ''}`} />
      ))}
    </div>
  );
  return (
    <Status className={`rounded-md border border-border bg-surface divide-y divide-border overflow-hidden ${className}`}>
      {row(-1, true)}
      {Array.from({ length: rows }, (_, i) => row(i))}
    </Status>
  );
}

/** Tab/page body: KPI cards + a table. The default skeleton so a tab is not blank while waiting for its first data. */
export function SkeletonPanel({ cards = 4, rows = 6, cols = 4, className = '', testId }: { cards?: number; rows?: number; cols?: number; className?: string; testId?: string }) {
  return (
    <Status className={`space-y-4 ${className}`} testId={testId}>
      {cards > 0 && (
        <div className="grid gap-3 sm:grid-cols-2 xl:grid-cols-4">
          {Array.from({ length: cards }, (_, i) => (
            <div key={i} className="rounded-md border border-border bg-surface p-4 space-y-3">
              <Skeleton className="h-3 w-1/3" />
              <Skeleton className="h-6 w-1/2" />
            </div>
          ))}
        </div>
      )}
      <div className="rounded-md border border-border bg-surface divide-y divide-border overflow-hidden">
        <div className="px-4 py-3"><Skeleton className="h-3.5 w-48" /></div>
        {Array.from({ length: rows }, (_, i) => (
          <div key={i} className="grid gap-3 px-4 py-3" style={{ gridTemplateColumns: `repeat(${cols}, minmax(0, 1fr))` }}>
            {Array.from({ length: cols }, (_, c) => <Skeleton key={c} className={`h-3 ${c === 0 ? 'w-3/4' : 'w-1/2'}`} />)}
          </div>
        ))}
      </div>
    </Status>
  );
}

// ---- Building blocks (design language: "respond first, then load") ----
// All are static (no pulse) and carry the real component's dimensions: the layout does not shift when data arrives. Used without a `Status` wrapper;
// the component that wraps the panel they sit in (e.g. PanelSkeleton) announces a single "Loading" status.

/** A single text line: width via a class (`w-1/3`), height 12px. */
export function SkeletonLine({ className = 'w-full' }: { className?: string }) {
  return <Skeleton className={`h-3 ${className}`} />;
}

/** List/table rows: fixed 36px rows, hairline separators; one line per column. */
export function SkeletonRows({ rows = 6, cols = 3, className = '' }: { rows?: number; cols?: number; className?: string }) {
  return (
    <div aria-hidden="true" className={`divide-y divide-border ${className}`}>
      {Array.from({ length: rows }, (_, i) => (
        <div key={i} className="grid h-9 items-center gap-3 px-3" style={{ gridTemplateColumns: `2fr repeat(${Math.max(0, cols - 1)}, minmax(0, 1fr))` }}>
          {Array.from({ length: cols }, (_, c) => <Skeleton key={c} className={`h-3 ${c === 0 ? 'w-3/4' : 'w-1/2'}`} />)}
        </div>
      ))}
    </div>
  );
}

/** Chart placeholder: horizontal hairline grid lines + a low area; the height is given from outside (`h-40`, `flex-1`). */
export function SkeletonChart({ className = 'h-40' }: { className?: string }) {
  return (
    <div aria-hidden="true" className={`relative flex flex-col justify-between py-1 ${className}`}>
      {[0, 1, 2, 3].map((i) => <div key={i} className="h-px w-full bg-border" />)}
      <Skeleton className="absolute inset-x-0 bottom-1 h-1/3 opacity-60" />
    </div>
  );
}

/** KPI row: a single bordered container, n cells divided by hairlines (same dimensions as KpiRow). */
export function SkeletonKpi({ count = 5, className = '' }: { count?: number; className?: string }) {
  return (
    <div aria-hidden="true" className={`grid overflow-hidden rounded-md border border-border bg-surface ${className}`} style={{ gridTemplateColumns: `repeat(${count}, minmax(0, 1fr))` }}>
      {Array.from({ length: count }, (_, i) => (
        <div key={i} className={`space-y-2 px-4 py-3 ${i > 0 ? 'border-l border-border-strong' : ''}`}>
          <Skeleton className="h-3 w-1/2" />
          <Skeleton className="h-6 w-1/3" />
        </div>
      ))}
    </div>
  );
}

/** Titled panel frame + content area. Until data arrives the same border/header row as the real Panel is visible. */
export function SkeletonPanelFrame({ titleWidth = 'w-32', children, className = '' }: { titleWidth?: string; children?: React.ReactNode; className?: string }) {
  return (
    <div aria-hidden="true" className={`flex min-h-0 flex-col overflow-hidden rounded-md border border-border bg-surface ${className}`}>
      <div className="flex h-10 shrink-0 items-center border-b border-border-strong px-3"><Skeleton className={`h-3.5 ${titleWidth}`} /></div>
      <div className="min-h-0 flex-1">{children}</div>
    </div>
  );
}
