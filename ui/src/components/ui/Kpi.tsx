// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import Link from 'next/link';
import { ChevronRight } from 'lucide-react';
import InfoHint from '@/components/ui/InfoHint';
import { fmtNum } from '@/lib/format';
import Sparkline from '@/components/charts/Sparkline';

export type KpiTone = 'default' | 'success' | 'warning' | 'danger' | 'info';

const TONE: Record<KpiTone, string> = {
  default: 'text-foreground',
  success: 'text-success',
  warning: 'text-warning',
  danger: 'text-danger',
  info: 'text-info',
};

/**
 * KPI row: one container with hairlines between tiles (no nested boxes). Each tile: label, one big figure, an optional short sub line or
 * delta and an optional sparkline. Colour only says the state (`tone`). A tile with `href` or `onClick` is clickable: it shows an arrow,
 * a hover tint and a focus ring; a tile without them is static and has neither.
 */
export function KpiRow({ children, className = '', testId }: { children: React.ReactNode; className?: string; testId?: string }) {
  return (
    <div className={`grid gap-px overflow-hidden rounded-lg border border-border bg-border-strong ${className}`} data-testid={testId}>
      {children}
    </div>
  );
}

export function Kpi({
  label,
  value,
  sub,
  delta,
  spark,
  sparkColor,
  info,
  hint,
  tone = 'default',
  href,
  onClick,
  disabled,
  active,
  testId,
  title,
  compact = false,
  wrapSub = false,
  className = '',
}: {
  label: string;
  /** A plain number is drawn with the language's thousands separator. */
  value: React.ReactNode;
  /** One muted line under the figure. */
  sub?: React.ReactNode;
  /** Small change next to the figure (e.g. "+12%"); the colour says the state. */
  delta?: { text: string; tone?: KpiTone };
  spark?: number[];
  sparkColor?: string;
  info?: React.ReactNode;
  /** Same as `info`: short explanation behind an (i) next to the label. */
  hint?: React.ReactNode;
  tone?: KpiTone;
  href?: string;
  onClick?: () => void;
  disabled?: boolean;
  /** Tile used as a filter is selected (aria-pressed + a primary inset ring; the tile keeps its opaque surface so values keep contrast). */
  active?: boolean;
  testId?: string;
  /** Native tooltip on the whole tile. Use it instead of `hint` on a clickable tile: an (i) button cannot sit inside the tile's button. */
  title?: string;
  /** For pages that fit one screen: less vertical space, 20px sparkline. */
  compact?: boolean;
  /** The sub line wraps instead of being cut. */
  wrapSub?: boolean;
  className?: string;
}) {
  const explain = info ?? hint;
  const clickable = !!href || (!!onClick && !disabled);
  const body = (
    <>
      <span className="flex min-h-[20px] items-center gap-1 text-xs text-muted">
        <span className="truncate">{label}</span>
        {explain && <InfoHint text={explain} />}
        {clickable && <ChevronRight className="ml-auto h-3.5 w-3.5 shrink-0 text-muted group-hover:text-primary" aria-hidden="true" />}
      </span>
      <span className={`${compact ? 'mt-1' : 'mt-1.5'} flex items-baseline gap-2`}>
        <span className={`text-2xl font-medium leading-none tabular-nums ${TONE[tone]}`}>{typeof value === 'number' ? fmtNum(value) : value}</span>
        {delta && <span className={`text-xs tabular-nums ${TONE[delta.tone ?? 'default'] === TONE.default ? 'text-muted' : TONE[delta.tone ?? 'default']}`}>{delta.text}</span>}
      </span>
      {sub && <span className={`mt-1.5 block text-xs text-muted ${wrapSub ? 'leading-snug' : 'truncate'}`}>{sub}</span>}
      {spark && spark.length >= 4 && (
        <span className={`${compact ? 'mt-1.5' : 'mt-3'} block`}>
          <Sparkline values={spark} color={sparkColor} height={compact ? 20 : 28} />
        </span>
      )}
    </>
  );
  const base = `group flex flex-col items-stretch justify-start min-w-0 bg-surface px-4 ${compact ? 'py-3' : 'py-3.5'} text-left ${className}`;
  if (href) return <Link href={href} title={title} data-testid={testId} data-kpi="clickable" className={`${base} hover:bg-surface-2`}>{body}</Link>;
  if (onClick) return <button type="button" onClick={onClick} title={title} disabled={disabled} aria-pressed={active} data-testid={testId} data-kpi="clickable" className={`${base} ${active ? 'ring-2 ring-inset ring-primary' : ''} enabled:cursor-pointer enabled:hover:bg-surface-2 disabled:cursor-default`}>{body}</button>;
  return <div title={title} data-testid={testId} data-kpi="static" className={base}>{body}</div>;
}
