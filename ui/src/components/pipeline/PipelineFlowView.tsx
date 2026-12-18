// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Pipeline -> Flow (first tab): the path of one log line and what happened at each stage in the last N hours, so "what did we store,
// what did we not store, and why" reads on one screen. Numbers come from GET /api/v1/pipeline/summary (one window). A section that could
// not be read shows "unavailable" instead of a zero that would look like a real count.

import { EndWarningsCard } from '@/components/edition/CommunityCards';
import React, { useState } from 'react';
import Link from 'next/link';
import { useRouter } from 'next/navigation';
import { ChevronRight, RefreshCw } from 'lucide-react';
import { useI18n } from '@/i18n';
import { fmtClockOrDate } from '@/lib/format';
import InfoHint from '@/components/ui/InfoHint';
import Button from '@/components/ui/Button';
import DataTable, { type Column } from '@/components/ui/DataTable';
import { Kpi, KpiRow } from '@/components/ui/Kpi';
import Notice from '@/components/ui/Notice';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import StatusBadge, { type BadgeTone } from '@/components/ui/StatusBadge';
import Toolbar from '@/components/ui/Toolbar';
import { Panel, useApi } from '@/components/assurance/shared';
import { SkeletonRows } from '@/components/ui/Skeleton';
import { useAccess } from '@/components/shell/useAccess';
import { leafVisible, navLeaf } from '@/lib/nav';

interface Count { id: string; rows: number; last_seen?: string }
interface Drop { kind: 'builtin' | 'policy' | 'raw'; rule: string; n: number; last?: string }
interface Summary {
  window_hours: number;
  stored: { total: number; by_parser: Count[]; user_rules: Count[] };
  unrecognized: { window: number; queue_total: number; last_seen?: string };
  dropped: { total: number; by_kind: Record<string, number>; rules: Drop[] };
  summarized: { summary_rows: number; folded_events: number };
  // Events Vector could not write to Kafka and discarded: a fault, not a rule (log loss). Zero with the lossless configuration.
  lost?: { total: number; rules: { rule: string; n: number; last?: string }[] };
  errors?: Record<string, string>;
}

type ReasonKind = 'queue' | Drop['kind'];
interface NotStoredRow { key: string; kind: ReasonKind; rule: string; n: number; last?: string; href: string }

const WINDOWS = [1, 24, 168];
const REASON_TONE: Record<ReasonKind, BadgeTone> = { queue: 'warn', policy: 'neutral', builtin: 'neutral', raw: 'neutral' };
const WHERE: [string, string][] = [
  ['q1', '/pipeline?tab=rules&sub=unparsed'],
  ['q2', '/pipeline?tab=rules&sub=parse'],
  ['q3', '/pipeline?tab=ingest'],
  ['q4', '/pipeline?tab=ingest&sub=raw'],
  ['q5', '/pipeline?tab=noise'],
  ['q6', '/pipeline?tab=threat-rules'],
  ['q7', '/pipeline?tab=trace'],
];
const lastSeen = (v?: string) => (v && !v.startsWith('1970') ? fmtClockOrDate(v.includes('T') ? v : v.replace(' ', 'T') + 'Z') : '—');

export default function PipelineFlowView() {
  const { t, locale } = useI18n();
  const router = useRouter();
  const nf = new Intl.NumberFormat(locale === 'en' ? 'en-US' : 'tr-TR');
  const [hours, setHours] = useState(24);
  const sum = useApi<Summary>(`/api/v1/pipeline/summary?hours=${hours}`, 30000);
  const data = sum.data;
  const err = sum.error || null;
  const busy = sum.fetching;

  // The source-health endpoint is called only with the capability (dead_mans_switch) and role: on Community it would answer 501.
  const access = useAccess();
  const srcLeaf = navLeaf('sources-health');
  const srcAllowed = !!srcLeaf && leafVisible(srcLeaf, access);
  const srcApi = useApi<{ assets: { asset: string; status: string; events_24h: number }[] }>(srcAllowed ? '/api/v1/assurance/sources/health?mode=auto' : null, 60000);
  const activeSrc = (srcApi.data?.assets || []).filter((a) => a.events_24h > 0).sort((a, b) => b.events_24h - a.events_24h);
  const e = data?.errors || {};
  // Without data (first load or a read error) a dash, not zero: "0 stored" would mislead.
  const n = (v: number | undefined, section: string) => (!data ? '—' : e[section] ? t('pipeFlow.readFailed') : nf.format(v || 0));
  const parsers = (data?.stored.by_parser || []).filter((p) => p.rows > 0);
  const userRuleRows = (data?.stored.user_rules || []).reduce((a, r) => a + r.rows, 0);
  const notStored: NotStoredRow[] = [];
  if (data && data.unrecognized.window > 0) {
    notStored.push({ key: 'queue', kind: 'queue', rule: '—', n: data.unrecognized.window, last: data.unrecognized.last_seen, href: '/pipeline?tab=rules&sub=unparsed' });
  }
  for (const d of data?.dropped.rules || []) {
    const href = d.kind === 'raw' ? '/pipeline?tab=ingest&sub=raw' : d.kind === 'builtin' ? '/pipeline?tab=ingest&sub=builtin' : '/pipeline?tab=ingest';
    notStored.push({ key: `${d.kind}:${d.rule}`, kind: d.kind, rule: d.kind === 'builtin' ? t(`pipeFlow.builtinRule.${d.rule}`, { id: d.rule }) : d.rule, n: d.n, last: d.last, href });
  }
  const loading = !data && !err;
  const windowLabel = t(`pipeFlow.h${hours}`);
  const unrec = data?.unrecognized.window ?? 0;

  const cols: Column<NotStoredRow>[] = [
    {
      key: 'reason',
      header: t('pipeFlow.notStored.reason'),
      render: (r) => <StatusBadge tone={REASON_TONE[r.kind]} label={t(`pipeFlow.reason.${r.kind}`)} testId={r.kind === 'queue' ? 'flow-queue-cta' : undefined} />,
    },
    { key: 'rule', header: t('pipeFlow.notStored.rule'), className: 'max-w-[360px] break-words', render: (r) => r.rule },
    { key: 'n', header: t('pipeFlow.notStored.rows'), className: 'text-right tabular-nums', headerClassName: 'text-right', render: (r) => nf.format(r.n) },
    { key: 'last', header: t('pipeFlow.notStored.last'), className: 'whitespace-nowrap tabular-nums text-muted', render: (r) => lastSeen(r.last) },
  ];

  return (
    <div className="flex-1 min-h-0 overflow-auto px-6 pt-3 pb-4 flex flex-col gap-3" data-testid="pipeline-flow">
      <Toolbar
        segmented={
          <SegmentedFilter
            label={t('pipeFlow.window')}
            value={String(hours)}
            onChange={(id) => setHours(Number(id))}
            options={WINDOWS.map((h) => ({ id: String(h), label: t(`pipeFlow.h${h}`), testId: `flow-window-${h}` }))}
          />
        }
        actions={
          <Button size="sm" onClick={() => void sum.reload()} disabled={busy} leftIcon={<RefreshCw className={`h-3.5 w-3.5 ${busy ? 'animate-spin' : ''}`} aria-hidden="true" />}>
            {t('common.refresh')}
          </Button>
        }
      />
      {err && <Notice tone="danger" role="alert">{t('pipeFlow.loadFailed')}: {err}</Notice>}
      <EndWarningsCard compact />
      {!!data?.lost?.total && (
        <Notice variant="strip" tone="danger" role="alert" testId="flow-lost">
          <Notice tone="danger">
            <span className="font-medium">{t('pipeFlow.lost.title', { n: nf.format(data.lost.total) })}</span>
          </Notice>
          <p className="text-sm text-foreground">{t('pipeFlow.lost.body')}</p>
          <table className="text-xs">
            <tbody>
              {data.lost.rules.map((r) => (
                <tr key={r.rule}>
                  <td className="pr-4 font-mono">{r.rule}</td>
                  <td className="pr-4 text-right tabular-nums">{nf.format(r.n)}</td>
                  <td className="text-muted">{t('pipeFlow.lost.last', { at: lastSeen(r.last) })}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </Notice>
      )}

      {/* Stages left to right, the path of one line. Each tile opens the screen where that stage is changed. */}
      <KpiRow className="grid-cols-2 md:grid-cols-3 xl:grid-cols-6 shrink-0" testId="flow-stages">
        <Kpi
          label={t('pipeFlow.kpi.sources')}
          value={srcAllowed ? (srcApi.data ? nf.format(activeSrc.length) : '—') : '—'}
          sub={activeSrc[0] ? activeSrc[0].asset : t('pipeFlow.sources.link')}
          href="/stream-sources"
          testId="flow-stage-sources"
        />
        <Kpi label={t('pipeFlow.kpi.read')} value={n(data?.stored.total, 'stored')} sub={t('pipeFlow.parse.link')} href="/pipeline?tab=rules" testId="flow-stage-parse" />
        <Kpi
          label={t('pipeFlow.kpi.unrec')}
          value={n(data?.unrecognized.window, 'unrecognized')}
          tone={unrec > 0 ? 'warning' : 'default'}
          sub={data ? t('pipeFlow.kpi.queue', { q: nf.format(data.unrecognized.queue_total || 0) }) : undefined}
          href="/pipeline?tab=rules&sub=unparsed"
          testId="flow-unrecognized"
        />
        <Kpi
          label={t('pipeFlow.kpi.dropped')}
          value={n(data?.dropped.total, 'dropped')}
          hint={t('pipeFlow.decide.default')}
          sub={t('pipeFlow.decide.link')}
          href="/pipeline?tab=ingest"
          testId="flow-stage-decide"
        />
        <Kpi
          label={t('pipeFlow.kpi.folded')}
          value={n(data?.summarized.folded_events, 'summarized')}
          sub={data ? t('pipeFlow.kpi.rows', { n: nf.format(data.summarized.summary_rows || 0) }) : undefined}
          href="/pipeline?tab=noise"
          testId="flow-stage-noise"
        />
        <Kpi label={t('pipeFlow.kpi.stored')} value={n(data?.stored.total, 'stored')} tone={data && !e.stored ? 'success' : 'default'} sub={t('pipeFlow.stored.link')} href="/reports" testId="flow-stage-stored" />
      </KpiRow>

      <div className="grid grid-cols-1 xl:grid-cols-[minmax(0,1.4fr)_minmax(0,1fr)] gap-3 items-start">
        <div className="flex flex-col gap-3 min-w-0">
          {/* What each stage counted, by source / parser / kind of rule. */}
          <Panel rule title={t('pipeFlow.breakdown.title')} bodyClassName="grid grid-cols-1 md:grid-cols-3 divide-y md:divide-y-0 md:divide-x divide-border" busy={busy && !!data}>
            <Breakdown
              title={t('pipeFlow.sources.title')}
              rows={activeSrc.slice(0, 4).map((a) => ({ key: a.asset, label: a.asset, value: nf.format(a.events_24h) }))}
              loading={srcAllowed && !srcApi.data}
              empty={srcAllowed ? '—' : t('pipeFlow.breakdown.noSources')}
            />
            <Breakdown
              title={t('pipeFlow.breakdown.read')}
              rows={[
                ...parsers.slice(0, 3).map((p) => ({ key: p.id, label: t(`pipeWiz.builtin.names.${p.id}`), value: nf.format(p.rows) })),
                ...(userRuleRows > 0 ? [{ key: '_user', label: t('pipeFlow.parse.yourRules'), value: nf.format(userRuleRows) }] : []),
              ]}
              loading={loading}
            />
            <Breakdown
              title={t('pipeFlow.breakdown.dropped')}
              rows={(['policy', 'builtin', 'raw'] as const).map((k) => ({ key: k, label: t(`pipeFlow.decide.${k}`), value: !data || e.dropped ? '—' : nf.format(data.dropped.by_kind?.[k] || 0) }))}
              loading={loading}
            />
          </Panel>

          <Panel
            rule
            busy={busy && !!data}
            bodyClassName=""
            title={
              <span data-testid="flow-not-stored" className="inline-flex items-center gap-1.5">
                {t('pipeFlow.notStored.title', { h: windowLabel })}
                <InfoHint text={t('pipeFlow.guardiumNote')} label={t('pipeFlow.notStored.title', { h: windowLabel })} testId="flow-not-stored-hint" />
              </span>
            }
          >
            {loading ? (
              <div className="p-4"><SkeletonRows rows={3} cols={4} /></div>
            ) : (
              <DataTable
                dense
                columns={cols}
                rows={notStored}
                rowKey={(r) => r.key}
                pageSize={8}
                onRowClick={(r) => router.push(r.href)}
                rowLabel={(r) => `${t(`pipeFlow.reason.${r.kind}`)} ${r.rule}`}
                rowTestId="flow-not-stored-row"
                emptyTitle={data ? t('pipeFlow.notStored.emptyTitle') : '—'}
                emptyDescription={data ? t('pipeFlow.notStored.empty') : undefined}
              />
            )}
          </Panel>
        </div>

        {/* Where do I change what: from the user's question to the screen. Each row is a link. */}
        <Panel rule bodyClassName="" title={<span data-testid="flow-where">{t('pipeFlow.where.title')}</span>}>
          <ul className="divide-y divide-border text-sm">
            {WHERE.map(([q, href]) => (
              <li key={q}>
                <Link href={href} title={t(`pipeFlow.where.${q}a`)} className="group flex items-center gap-3 px-4 py-2 hover:bg-surface-2">
                  <span className="min-w-0 flex-1 text-foreground">{t(`pipeFlow.where.${q}`)}</span>
                  <span className="hidden 2xl:inline shrink-0 text-xs text-muted group-hover:text-primary">{t(`pipeFlow.where.${q}a`)}</span>
                  <ChevronRight className="h-4 w-4 shrink-0 text-muted group-hover:text-primary" aria-hidden="true" />
                </Link>
              </li>
            ))}
          </ul>
        </Panel>
      </div>
    </div>
  );
}

function Breakdown({ title, rows, loading, empty = '—' }: { title: string; rows: { key: string; label: string; value: string }[]; loading?: boolean; empty?: string }) {
  return (
    <div className="min-w-0 px-4 py-3">
      <h4 className="text-xs text-muted">{title}</h4>
      {loading ? (
        <div className="mt-2"><SkeletonRows rows={3} cols={2} /></div>
      ) : rows.length === 0 ? (
        <p className="mt-2 text-sm text-muted">{empty}</p>
      ) : (
        <ul className="mt-1.5 space-y-1">
          {rows.map((r) => (
            <li key={r.key} className="flex justify-between gap-2 text-sm">
              <span className="min-w-0 break-words">{r.label}</span>
              <span className="tabular-nums text-foreground">{r.value}</span>
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}
