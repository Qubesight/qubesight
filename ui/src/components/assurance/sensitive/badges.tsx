// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import { useI18n } from '@/i18n';
import StatusBadge, { statusTone, type BadgeTone } from '@/components/ui/StatusBadge';
import { Select, fmtNum } from '../shared';
import { sourceLabelKey } from './types';

/** Sensitivity level (critical/high/medium/low/none) as a status badge; the tone comes from the product-wide state table. */
export function LevelBadge({ level, suffix, testId }: { level: string; suffix?: React.ReactNode; testId?: string }) {
  const { t } = useI18n();
  const name = level === 'none' ? t('assurance.sensitive.levelNone') : t(`assurance.severity.${level}`);
  return <StatusBadge tone={statusTone(level)} label={suffix !== undefined ? <>{name} {suffix}</> : name} testId={testId} />;
}

const SOURCE_TONE: Record<string, BadgeTone> = { manual: 'warn', scan: 'info', log: 'info', auto: 'neutral' };

/** Where a catalog entry or finding came from (automatic, manual, active scan, log discovery). */
export function SourceBadge({ source, count }: { source: string; count?: number }) {
  const { t } = useI18n();
  const name = t(sourceLabelKey(source));
  return <StatusBadge tone={SOURCE_TONE[source] ?? 'neutral'} dot={false} label={count !== undefined ? `${name} ${fmtNum(count)}` : name} />;
}

/** Statements that change or remove data or schema; drawn in the warning tone wherever operations are listed. */
export const WRITE_OPS = ['DELETE', 'DROP', 'TRUNCATE', 'UPDATE', 'INSERT', 'ALTER'];
/** Statements that remove data or objects; the danger tone in the recent-critical list. */
export const DESTRUCTIVE_OPS = ['DELETE', 'DROP', 'TRUNCATE'];

/** SQL operation with an optional count (e.g. "SELECT 2,970"). */
export function OpBadge({ op, count, tone }: { op: string; count?: number; tone?: BadgeTone }) {
  return <StatusBadge tone={tone ?? (WRITE_OPS.includes(op) ? 'warn' : 'neutral')} dot={false} label={count !== undefined ? `${op} ${fmtNum(count)}` : op} />;
}

/** A count that needs attention when non-zero (failed events, failed items): a warning badge, otherwise the plain number. */
export function CountBadge({ n, tone = 'warn' }: { n: number; tone?: BadgeTone }) {
  if (!n) return <span className="tabular-nums">{fmtNum(n)}</span>;
  return <StatusBadge tone={tone} label={fmtNum(n)} />;
}

/** Error text of a failed API call: the server's detail/error message, else the HTTP status. */
export function errText(r: { status: number; json?: { detail?: string; error?: string } | null }): string {
  return r.json?.detail || r.json?.error || `HTTP ${r.status}`;
}

/**
 * Toolbar filter without a separate label: the "all" option names the filter ("Level: all"), the select carries it as its accessible
 * name, so filters fit one toolbar row.
 */
export function FilterSelect({ label, value, onChange, options, width = 'w-40', testId }: { label: string; value: string; onChange: (v: string) => void; options: { value: string; label: string }[]; width?: string; testId?: string }) {
  const { t } = useI18n();
  return (
    <div className={`${width} shrink-0`}>
      <Select ariaLabel={label} testId={testId} value={value} onChange={onChange} options={[{ value: '', label: `${label}: ${t('assurance.common.all').toLocaleLowerCase()}` }, ...options]} />
    </div>
  );
}
