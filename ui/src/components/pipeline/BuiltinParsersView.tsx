// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Parsing -> Built-in parsers: the parsers shipped with the product (read-only) and how many events each read in the last 24 hours.
// It explains why Guardium live data is read even with an empty rule list: the built-in LEEF/JSON parser is part of the Vector template,
// not a stored rule. The user's own parse rules are listed in the same table so one list answers "who read this line".

import React, { useState } from 'react';
import { Lock } from 'lucide-react';
import { useI18n } from '@/i18n';
import { fmtClockOrDate } from '@/lib/format';
import DataTable, { type Column } from '@/components/ui/DataTable';
import InfoHint from '@/components/ui/InfoHint';
import { Kpi, KpiRow } from '@/components/ui/Kpi';
import Notice from '@/components/ui/Notice';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import StatusBadge from '@/components/ui/StatusBadge';
import Toolbar from '@/components/ui/Toolbar';
import { SkeletonRows } from '@/components/ui/Skeleton';

export interface BuiltinInfo {
  window_hours: number;
  parsers: { id: string; layer: 'vector' | 'worker'; rows_24h: number; last_seen?: string }[];
  user_rules: { name: string; rows_24h: number; last_seen?: string }[];
  legacy_unrecognized: number;
  unparsed_queue: { rows: number; last_seen?: string };
  default_ingest_action: string;
  targets?: { key: string; column: string }[];
  stats_error?: string;
}

interface ParserRow {
  key: string;
  builtin: boolean;
  name: string;
  covers: string;
  layer: string;
  rows: number;
  last?: string;
}

const lastSeen = (v?: string) => (v && !v.startsWith('1970') ? fmtClockOrDate(v.replace(' ', 'T') + 'Z') : '—');

export default function BuiltinParsersView({
  info,
  error,
  onOpenUnparsed,
  onOpenRules,
}: {
  info: BuiltinInfo | null;
  error?: string | null;
  onOpenUnparsed: () => void;
  onOpenRules?: () => void;
}) {
  const { t, locale } = useI18n();
  const nf = new Intl.NumberFormat(locale === 'en' ? 'en-US' : 'tr-TR');
  const [show, setShow] = useState<'active' | 'all' | null>(null);
  if (error && !info) {
    return (
      <Notice tone="danger" role="alert" testId="builtin-parsers-error">
        {t('pipeWiz.builtin.loadFailed')}: {error}
      </Notice>
    );
  }
  if (!info) return <SkeletonRows rows={6} cols={5} />;

  const rows: ParserRow[] = [
    ...info.parsers.map((p) => ({
      key: p.id,
      builtin: true,
      name: t(`pipeWiz.builtin.names.${p.id}`),
      covers: t(`pipeWiz.builtin.covers.${p.id}`),
      layer: t(`pipeWiz.builtin.layer.${p.layer}`),
      rows: p.rows_24h || 0,
      last: p.last_seen,
    })),
    ...info.user_rules.map((r) => ({
      key: `user:${r.name}`,
      builtin: false,
      name: r.name,
      covers: t('pipeWiz.builtin.userRuleCovers'),
      layer: t('pipeWiz.builtin.layer.vector'),
      rows: r.rows_24h || 0,
      last: r.last_seen,
    })),
  ];
  const active = rows.filter((r) => r.rows > 0);
  // Default to what is reading data; fall back to the full list when nothing read in the window.
  const mode = show ?? (active.length > 0 ? 'active' : 'all');
  const shown = mode === 'active' ? active : rows;
  const activeParsers = info.parsers.filter((p) => p.rows_24h > 0).length;

  const cols: Column<ParserRow>[] = [
    {
      key: 'name',
      header: t('pipeWiz.builtin.colParser'),
      render: (r) => (
        <span className="inline-flex min-w-0 items-center gap-1.5" data-testid={r.builtin ? `builtin-parser-${r.key}` : undefined}>
          <span className="truncate font-medium" title={r.name}>{r.name}</span>
          <InfoHint text={r.covers} label={r.name} />
        </span>
      ),
    },
    {
      key: 'type',
      header: t('pipeWiz.builtin.colType'),
      render: (r) => (r.builtin ? <StatusBadge tone="neutral" icon={Lock} label={t('pipeWiz.builtin.badge')} /> : <StatusBadge tone="info" label={t('pipeWiz.builtin.userBadge')} />),
    },
    {
      key: 'state',
      header: t('pipeWiz.builtin.colState'),
      render: (r) => (r.rows > 0 ? <StatusBadge tone="ok" label={t('pipeWiz.builtin.active')} /> : <StatusBadge tone="neutral" label={t('pipeWiz.builtin.idle')} />),
    },
    { key: 'layer', header: t('pipeWiz.builtin.colLayer'), className: 'whitespace-nowrap text-muted', render: (r) => r.layer },
    { key: 'rows', header: t('pipeWiz.builtin.col24h'), className: 'text-right tabular-nums', headerClassName: 'text-right', render: (r) => nf.format(r.rows) },
    { key: 'last', header: t('pipeWiz.builtin.colLast'), className: 'whitespace-nowrap tabular-nums text-muted', render: (r) => lastSeen(r.last) },
  ];

  return (
    <div className="flex min-h-0 flex-col gap-3" data-testid="builtin-parsers">
      <KpiRow className="grid-cols-1 md:grid-cols-3 shrink-0">
        <Kpi
          label={t('pipeWiz.builtin.queueTitle')}
          value={nf.format(info.unparsed_queue.rows || 0)}
          tone={info.unparsed_queue.rows > 0 ? 'warning' : 'default'}
          sub={t('pipeWiz.builtin.queueLast', { last: lastSeen(info.unparsed_queue.last_seen) })}
          onClick={onOpenUnparsed}
          testId="builtin-unparsed-queue"
        />
        <Kpi label={t('pipeWiz.builtin.kpiParsers')} value={`${nf.format(activeParsers)} / ${nf.format(info.parsers.length)}`} sub={t('pipeWiz.builtin.kpiParsersSub')} />
        <Kpi
          label={t('pipeFlow.parseTabs.rules')}
          value={nf.format(info.user_rules.length)}
          hint={info.user_rules.length === 0 ? t('pipeWiz.builtin.noUserRules') : undefined}
          sub={t('pipeWiz.builtin.userRules')}
          onClick={onOpenRules}
        />
      </KpiRow>
      {info.legacy_unrecognized > 0 && (
        <Notice tone="warn" testId="builtin-legacy">
          {t('pipeWiz.builtin.legacy', { n: nf.format(info.legacy_unrecognized) })}
        </Notice>
      )}
      {info.stats_error && <Notice tone="warn">{t('pipeWiz.builtin.statsError')}</Notice>}
      <Toolbar
        segmented={
          <SegmentedFilter
            label={t('pipeWiz.builtin.show')}
            value={mode}
            onChange={(id) => setShow(id as 'active' | 'all')}
            options={[
              { id: 'active', label: t('pipeWiz.builtin.showActive'), count: active.length, testId: 'builtin-show-active' },
              { id: 'all', label: t('pipeWiz.builtin.showAll'), count: rows.length, testId: 'builtin-show-all' },
            ]}
          />
        }
        meta={
          <span className="inline-flex items-center gap-1">
            {t('pipeWiz.builtin.orderTitle')}
            <InfoHint
              label={t('pipeWiz.builtin.orderTitle')}
              text={
                <ol className="list-decimal space-y-1 pl-4">
                  <li>{t('pipeWiz.builtin.order1')}</li>
                  <li>{t('pipeWiz.builtin.order2')}</li>
                  <li>{t('pipeWiz.builtin.order3')}</li>
                  <li>{t('pipeWiz.builtin.order4')}</li>
                </ol>
              }
            />
          </span>
        }
      />
      <div className="min-h-0 overflow-auto rounded-lg border border-border bg-surface">
        <DataTable dense columns={cols} rows={shown} rowKey={(r) => r.key} emptyTitle={t('pipeWiz.builtin.noneActive')} />
      </div>
    </div>
  );
}
