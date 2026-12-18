// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Layout and table helpers shared by the Identity & Access tabs. The page uses the `fit` layout: on wide screens the page itself does not
// scroll; cards share the height and long lists scroll inside their card. On small screens normal document flow applies.

import React from 'react';
import { AlertTriangle, Info } from 'lucide-react';
import { useI18n } from '@/i18n';
import DataTable from '@/components/ui/DataTable';
import InfoHint from '@/components/ui/InfoHint';
import MetaList from '@/components/ui/MetaList';
import StatusBadge, { type BadgeTone } from '@/components/ui/StatusBadge';
import { fmtTime, useLoc, type Check, type Status } from '../shared';
import type { PolicyCheck } from './types';

/** Card class: in the fit layout the card is a vertical flex box that may shrink. */
export const FIT_PANEL = 'fit:flex fit:flex-col fit:min-h-0';
/** Card body class: takes the remaining height; overflow scrolls inside the card. */
export const FIT_BODY = 'fit:flex-1 fit:min-h-0 fit:overflow-auto custom-scrollbar';
/** Tab root class: fills the remaining height in the fit layout. */
export const FIT_FILL = 'fit:flex-1 fit:min-h-0';

/**
 * Warning/info line used by other assurance screens (not by this page any more): no box, icon plus text, colour only on the icon.
 * Kept here because those screens import it from this module.
 */
export function Notice({ tone = 'warning', children, testId }: { tone?: 'warning' | 'info'; children: React.ReactNode; testId?: string }) {
  const Icon = tone === 'warning' ? AlertTriangle : Info;
  const icon = tone === 'warning' ? 'text-warning' : 'text-info';
  return (
    <div role="note" data-testid={testId} className="flex items-start gap-2 py-1.5 border-b border-border text-sm text-foreground leading-snug">
      <Icon className={`w-4 h-4 mt-0.5 shrink-0 ${icon}`} />
      <span className="min-w-0">{children}</span>
    </div>
  );
}

/** Container class and tile of the older compact number strip, still imported by other assurance screens; new code uses KpiRow/Kpi. */
export const KPI_ROW = 'grid gap-px overflow-hidden rounded-lg border border-border bg-border-strong';
export function MiniStat({ label, value, sub, tone = 'default' }: { label: string; value: React.ReactNode; sub?: React.ReactNode; tone?: 'default' | 'ok' | 'warn' | 'danger' | 'info' }) {
  const cls = { default: 'text-foreground', ok: 'text-success', warn: 'text-warning', danger: 'text-danger', info: 'text-info' }[tone];
  return (
    <div className="bg-surface px-3 py-2 min-w-0">
      <p className="text-xs text-muted leading-tight line-clamp-2" title={label}>
        {label}
      </p>
      <p className={`mt-1 text-xl font-medium leading-none tabular-nums ${cls}`}>{value}</p>
      {sub && <p className="mt-1 text-xs text-muted leading-tight truncate">{sub}</p>}
    </div>
  );
}

const CHECK_TONE: Record<Status, BadgeTone> = { pass: 'ok', warn: 'warn', fail: 'danger', info: 'neutral' };

/** Check result as a badge (Met / Attention / Gap / Info). */
export function CheckBadge({ status }: { status: Status }) {
  const { t } = useI18n();
  return <StatusBadge tone={CHECK_TONE[status]} label={t(`assurance.status.${status}`)} />;
}

/**
 * A short note that must stay discoverable but should not take a text line: a badge with the full sentence behind an (i).
 * Used for read-only and rule notices above lists; `testId` sits on the wrapper so tests can still find the notice.
 */
export function NoteBadge({ label, text, tone = 'neutral', testId }: { label: string; text: React.ReactNode; tone?: BadgeTone; testId?: string }) {
  return (
    <span role="note" className="inline-flex items-center gap-1" data-testid={testId}>
      <StatusBadge tone={tone} label={label} />
      <InfoHint text={text} />
    </span>
  );
}

/** Password/session policy against the standards: one row per control with the required and the current value as columns. */
export function PolicyBaselineTable({ checks, testId }: { checks: PolicyCheck[]; testId?: string }) {
  const { t } = useI18n();
  const loc = useLoc();
  return (
    <DataTable
      testId={testId}
      dense
      rows={checks}
      rowKey={(c) => c.key}
      emptyTitle={t('assurance.common.noData')}
      columns={[
        { key: 'met', header: t('assurance.identity.ui85.colState'), render: (c) => <CheckBadge status={c.met ? 'pass' : 'warn'} /> },
        { key: 'title', header: t('assurance.identity.ui85.colControl'), render: (c) => <span className="font-medium">{loc(c.title)}</span> },
        { key: 'standard', header: t('assurance.identity.ui85.colStandard'), className: 'whitespace-nowrap text-xs text-muted', render: (c) => c.standard },
        { key: 'required', header: t('assurance.identity.ui85.colRequired'), className: 'tabular-nums', render: (c) => loc({ tr: c.required, en: c.required_en || c.required }) },
        { key: 'actual', header: t('assurance.identity.ui85.colCurrent'), className: 'tabular-nums', render: (c) => loc({ tr: c.actual, en: c.actual_en || c.actual }) },
      ]}
    />
  );
}

/** Generic check list (separation of duties): result badge and title; the evidence sentence sits behind an (i). */
export function ChecksTable({ items, testId }: { items: Check[]; testId?: string }) {
  const { t } = useI18n();
  const loc = useLoc();
  return (
    <DataTable
      testId={testId}
      dense
      rows={items}
      rowKey={(c) => c.key}
      emptyTitle={t('assurance.common.noData')}
      columns={[
        { key: 'status', header: t('assurance.identity.ui85.colState'), className: 'w-28', render: (c) => <CheckBadge status={c.status} /> },
        {
          key: 'title',
          header: t('assurance.identity.ui85.colCheck'),
          render: (c) => (
            <span className="inline-flex items-center gap-1">
              <span className="font-medium">{loc(c.title)}</span>
              {loc(c.detail) && <InfoHint text={loc(c.detail)} />}
            </span>
          ),
        },
      ]}
    />
  );
}

export interface StepRow {
  key: string;
  label: string;
  ok: boolean;
  /** Failed but only advisory (the connection still works). */
  advisory?: boolean;
  detail: string;
  ms: number;
}

/**
 * Connection test steps: a summary badge ("4 of 5 steps passed") with the per-step list behind a disclosure, open when a step failed.
 * Warnings stay visible under the summary.
 */
export function StepList({ steps, warnings, ok, testId }: { steps: StepRow[]; warnings: string[]; ok: boolean; testId?: string }) {
  const { t } = useI18n();
  const passed = steps.filter((s) => s.ok).length;
  return (
    <div className="space-y-1.5" data-testid={testId} data-ok={ok ? '1' : '0'}>
      <StatusBadge tone={ok ? 'ok' : 'danger'} label={t('assurance.identity.ui85.stepsPassed', { n: passed, total: steps.length })} />
      {warnings.map((w, i) => (
        <p key={i} className="text-xs text-warning">
          {w}
        </p>
      ))}
      <details className="group text-xs" open={!ok || undefined}>
        <summary className="cursor-pointer select-none text-muted hover:text-foreground">{t('assurance.identity.ui85.showSteps')}</summary>
        <ul className="mt-1.5 space-y-1">
          {steps.map((s) => (
            <li key={s.key} className="grid grid-cols-[auto_minmax(0,1fr)_auto] items-start gap-2">
              <StatusBadge tone={s.ok ? 'ok' : s.advisory ? 'warn' : 'danger'} label={s.ok ? t('assurance.common.ok') : s.advisory ? t('sso.tab.advisory') : t('assurance.common.failed')} />
              <span className="min-w-0">
                <span className="font-medium text-foreground">{s.label}</span>
                <span className="block break-words text-muted">{s.detail}</span>
              </span>
              <span className="tabular-nums text-muted">{t('assurance.identity.ui85.tookMs', { n: s.ms })}</span>
            </li>
          ))}
        </ul>
      </details>
    </div>
  );
}

/** Saved last connection test of a source: when, result and who ran it, as label/value pairs. */
export function LastTestMeta({ at, ok, by }: { at: string | null; ok: boolean | null; by: string }) {
  const { t } = useI18n();
  if (!at) return <MetaList items={[{ label: t('assurance.identity.ldapLastTest'), value: '' }]} />;
  return (
    <MetaList
      items={[
        { label: t('assurance.identity.ldapLastTest'), value: fmtTime(at) },
        { label: t('assurance.identity.ui85.result'), value: <StatusBadge tone={ok ? 'ok' : 'danger'} label={ok ? t('assurance.common.ok') : t('assurance.common.failed')} /> },
        { label: t('assurance.common.performedBy'), value: by },
      ]}
    />
  );
}

/** Group (or user) -> role rows of a directory source, read-only; editing happens in the source dialog. */
export function RoleMappingTable({ rows, keyHeader, empty, testId }: { rows: { key: string; role: string }[]; keyHeader: string; empty: string; testId?: string }) {
  const { t } = useI18n();
  if (rows.length === 0) return <p className="text-xs text-muted" data-testid={testId}>{empty}</p>;
  return (
    <DataTable
      dense
      testId={testId}
      rows={rows}
      rowKey={(r, i) => `${i}:${r.key}`}
      columns={[
        { key: 'key', header: keyHeader, render: (r) => <span className="break-all font-mono text-xs">{r.key || '—'}</span> },
        { key: 'role', header: t('assurance.identity.colRole'), className: 'whitespace-nowrap', render: (r) => t(`assurance.role.${r.role}`) },
      ]}
    />
  );
}

/** Small section heading inside a card, with an optional action on the right. */
export function SectionHead({ title, hint, guide, hintTestId, action }: { title: string; hint?: React.ReactNode; guide?: string; hintTestId?: string; action?: React.ReactNode }) {
  return (
    <div className="flex items-center justify-between gap-2">
      <h4 className="inline-flex items-center gap-1 text-xs font-medium text-muted">
        {title}
        {hint && <InfoHint text={hint} guide={guide} testId={hintTestId} />}
      </h4>
      {action}
    </div>
  );
}
