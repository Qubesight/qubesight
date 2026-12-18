// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Widgets of the Activity summary tab. Each widget is a self-contained card; the tab (ActivitySummary) owns the data and the window and
// hands them over in one context object, so the same widget renders wherever the user's layout puts it (see activityLayout.ts).

import React from 'react';
import Link from 'next/link';
import { ChevronRight } from 'lucide-react';
import InfoHint from '@/components/ui/InfoHint';
import MetaList from '@/components/ui/MetaList';
import EmptyState from '@/components/ui/EmptyState';
import { Panel } from '@/components/assurance/shared';
import { Kpi, KpiRow } from '@/components/ui/Kpi';
import BarList from '@/components/charts/BarList';
import Donut, { ringColor } from '@/components/charts/Donut';
import ChartLegend from '@/components/charts/ChartLegend';
import TimeSeriesChart from '@/components/charts/TimeSeriesChart';
import StatusBadge from '@/components/ui/StatusBadge';
import { Skeleton } from '@/components/ui/Skeleton';
import { useI18n } from '@/i18n';
import { fmtCount, fmtCountExact, fmtPct } from '@/lib/format';
import Num from '@/components/ui/Num';
import LatestActivity from '@/components/dashboards/LatestActivity';
import type { DimensionType } from '@/components/DimensionDetailModal';
import { dashLabel } from '@/components/dashboards/shared';
import { useActivityCtx } from '@/components/dashboards/ActivityFeed';

export interface TopCount {
  name: string;
  kind?: string;
  count: number;
}

export type ChartPoint = { ts: number; live: number; archive: number; timeLabel: string; fullDate: string };

export interface PostureView {
  statusText: string;
  tone: 'danger' | 'warning' | 'success';
  /** null when the posture numbers disagree: the card shows a dash. */
  safeRatio: number | null;
  consistent: boolean;
  normalPct: number;
  watchedPct: number;
  criticalPct: number;
  normal: number;
  watched: number;
  critical: number;
  total: number;
}

export interface OverviewView {
  top_devices: TopCount[];
  top_users: TopCount[];
  top_dbs: TopCount[];
  top_clients: TopCount[];
}

/** Everything the widgets draw from; built once per render by ActivitySummary. */
export interface ActivityCtx {
  isRangeLoading: boolean;
  overview: OverviewView | null;
  posture: { policy_alerts?: number } | null;
  timeZone: string;
  timeRange: string;
  chartData: ChartPoint[];
  chartTotal: number;
  chartMeta: { range: string; last: string };
  archiveInChart: boolean;
  queryCategoryData: { key: string; label: string; count: number; pct: number }[];
  securityPosture: PostureView;
  schemaChangeCount: number;
  eventsWindow: number;
  sqlWindow: number;
  approxHint?: string;
  sparkValues: number[];
  dimensionCounts: { key: DimensionType; label: string; value?: number }[];
  openDimension: (d: DimensionType, search?: string) => void;
  /** Window as a dashboard API suffix ("&hours=24" or "&from=..&to=.."), for the charts that come from the other Dashboards tabs. */
  dashQuery: string;
  /** Counts up on every manual refresh. */
  refreshNonce: number;
}

const stripSourcePrefix = (name: string) => name.replace(/^guardium:/, '').replace(/^filebeat:/, '');

/** Rows of a ranked list: the bottom row is sized to its content, so a short list leaves no empty card. */
const TOP_MAX = 5;
const TOP_ROW_PX = 38;

/**
 * Ranked list panel: up to TOP_MAX rows, name and value with a thin bar; a long name is cut at the end with the full value as tooltip.
 * A row opens the full list filtered on that name; "All" opens the full list.
 */
function TopList({
  title,
  fullTitle,
  items,
  onAll,
  onItem,
  allTitle,
  nameClass = '',
  label = (n) => n,
  approxHint,
}: {
  /** Explanation when the numbers are approximate ("~" prefix + (i)); not given for exact windows. */
  approxHint?: string;
  title: string;
  /** Long title for the tooltip. */
  fullTitle: string;
  items: TopCount[];
  onAll: () => void;
  onItem: (name: string) => void;
  allTitle: string;
  nameClass?: string;
  label?: (name: string) => string;
}) {
  const { t } = useI18n();
  const n = Math.min(items.length, TOP_MAX);
  return (
    <Panel
      fill
      rule
      className="min-w-0"
      title={<span className="inline-flex max-w-full items-center gap-1.5"><span className="block truncate" title={fullTitle}>{title}</span>{approxHint && <InfoHint text={approxHint} />}</span>}
      actions={
        <button type="button" onClick={onAll} className="inline-flex cursor-pointer items-center gap-0.5 text-xs text-primary hover:underline" title={allTitle}>
          <span>{t('common.all')}</span>
          <ChevronRight className="h-3 w-3" />
        </button>
      }
      bodyClassName="px-4 pb-3 pt-3"
    >
      <div>
        {items.length === 0 ? (
          <EmptyState size="sm" title={t('dashShared.noDataWindow')} className="py-3" />
        ) : (
          <BarList
            rowHeight={TOP_ROW_PX}
            items={items.slice(0, n).map((item, idx) => {
              const known = !!item.name && item.name !== '?';
              const name = known ? label(item.name) : t('homeX.unknown');
              return { key: String(idx), label: name, title: name, value: item.count, onClick: known ? () => onItem(item.name) : undefined };
            })}
            valueNode={(n: number) => <Num value={n} approx={!!approxHint} />}
            labelClassName={nameClass}
          />
        )}
      </div>
    </Panel>
  );
}

/** Shown classes of the command breakdown; the card is sized to its content, so a long tail does not stretch the bottom row. */
const BREAKDOWN_MAX = 6;

/** Command breakdown: ring at the top left, legend next to it with full class names (they wrap, never cut), schema line below. */
function BreakdownBody({ data, schemaChangeCount, t }: { data: { key: string; label: string; count: number; pct: number }[]; schemaChangeCount: number; t: (k: string, p?: Record<string, string | number>) => string }) {
  const shown = data.slice(0, BREAKDOWN_MAX);
  return (
    <div className="flex min-h-0 flex-1 flex-col gap-3">
      {/* The ring and legend scroll inside the card when the card is shorter than they are; the footer line stays in the card. */}
      <div className="flex min-h-0 flex-1 items-start gap-4 overflow-y-auto custom-scrollbar">
        <Donut
          size={64}
          thickness={6}
          items={shown.map((c, i) => ({ key: c.key, label: c.label, value: c.count, color: ringColor(i) }))}
          centerValue={fmtCount(data.reduce((a, c) => a + c.count, 0))}
          centerTitle={fmtCountExact(data.reduce((a, c) => a + c.count, 0))}
        />
        <ChartLegend
          className="min-w-0 flex-1 pt-1"
          fullLabels
          items={shown.map((c, i) => ({ key: c.key, label: c.label, color: ringColor(i), value: <><Num value={c.count} /><span className="ml-2 text-muted">{fmtPct(c.pct, 0)}</span></> }))}
        />
      </div>
      <p className="flex shrink-0 flex-wrap items-center gap-2 text-xs text-muted" data-testid="home-schema-changes">
        {t('homeX.schemaChangesLabel')}
        {schemaChangeCount > 0
          ? <StatusBadge tone="danger" label={t('homeX.schemaChangesFound', { n: fmtCount(schemaChangeCount) })} title={fmtCountExact(schemaChangeCount)} />
          : <StatusBadge tone="ok" label={t('homeX.schemaChangesNone')} />}
      </p>
    </div>
  );
}


// ---- Widgets of the tab (the former fixed layout, one card each) ----

function KpiWidget({ c }: { c: ActivityCtx }) {
  const { t } = useI18n();
  if (c.isRangeLoading) {
    return (
      <KpiRow className="grid-cols-2 md:grid-cols-3 xl:grid-cols-5" testId="home-kpi-skeleton">
        {[0, 1, 2, 3, 4].map((i) => (
          <div key={i} className="space-y-2.5 bg-surface px-4 py-3" aria-hidden="true">
            <Skeleton className="h-3 w-1/2" />
            <Skeleton className="h-6 w-1/3" />
            <Skeleton className="h-5 w-full" />
          </div>
        ))}
      </KpiRow>
    );
  }
  return (
    <KpiRow className="grid-cols-2 md:grid-cols-3 xl:grid-cols-5" testId="home-kpi">
      {/* Static tiles: events (with sparkline) and SQL queries. Clickable tiles: databases, users, sources open their full list. */}
      <Kpi compact label={t('homeX.totalEvents')} value={<Num value={c.eventsWindow} approx={!!c.approxHint} />} info={c.approxHint ? <>{t('homeX.eventsHint')} {c.approxHint}</> : t('homeX.eventsHint')} spark={c.sparkValues} testId="home-kpi-events" />
      <Kpi compact label={t('homeX.sqlQueriesLabel').replace(/:\s*$/, '')} value={<Num value={c.sqlWindow} />} testId="home-kpi-sql" />
      {c.dimensionCounts.map(({ key, label, value }) => (
        <Kpi compact key={key} label={label} value={<Num value={value} />} onClick={() => c.openDimension(key)} testId={`home-kpi-${key}`} />
      ))}
    </KpiRow>
  );
}

/** Event volume by event time: live and archive-restored events as two stacked series. */
function VolumeWidget({ c }: { c: ActivityCtx }) {
  const { t } = useI18n();
  return (
    <Panel
      fill
      title={<span className="inline-flex items-center gap-1.5">{t('homeX.eventVolume')}<InfoHint text={t('homeX.eventVolumeHint')} /></span>}
      subtitle={c.isRangeLoading ? t('homeX.updatingData') : undefined}
      actions={
        <ChartLegend
          inline
          items={[
            { key: 'live', label: t('homeX.seriesLive'), color: 'var(--chart-1)' },
            ...(c.archiveInChart ? [{ key: 'archive', label: t('homeX.seriesArchive'), color: 'var(--chart-2)' }] : []),
          ]}
        />
      }
      bodyClassName="flex flex-col px-4 pb-3 pt-1"
    >
      {!c.isRangeLoading && (
        <MetaList
          className="mb-2 shrink-0"
          testId="home-chart-meta"
          items={[
            // A preset window is already named by the range selector; the exact span is shown for Custom and kept as a hover title.
            { label: t('homeX.rangeLabel'), value: c.chartMeta.range, title: `${c.chartMeta.range} (${c.timeZone})`, hidden: c.timeRange !== 'custom' },
            { label: t('homeX.lastEventLabel'), value: c.chartMeta.last, title: `${t('homeX.rangeLabel')}: ${c.chartMeta.range} (${c.timeZone})`, hidden: !c.chartMeta.last },
          ]}
        />
      )}
      <div className="relative min-h-[160px] w-full flex-1"><div className="absolute inset-0">
        {c.isRangeLoading ? (
          <div className="flex h-full flex-col justify-between" aria-hidden="true">
            <Skeleton className="h-3 w-24" />
            <Skeleton className="h-[160px] w-full" />
            <Skeleton className="h-3 w-full" />
          </div>
        ) : c.chartTotal > 0 ? (
          <TimeSeriesChart
            data={c.chartData}
            xKey="timeLabel"
            stacked
            series={[
              { key: 'live', label: t('homeX.seriesLive'), color: 'var(--chart-1)' },
              ...(c.archiveInChart ? [{ key: 'archive', label: t('homeX.seriesArchive'), color: 'var(--chart-2)' }] : []),
            ]}
          />
        ) : (
          <div className="flex h-full items-center justify-center">
            <EmptyState size="sm" title={t('dashShared.noDataWindow')} />
          </div>
        )}
      </div></div>
    </Panel>
  );
}

/** Security posture of the window's SQL events; same detectors as the Security dashboard. */
function PostureWidget({ c }: { c: ActivityCtx }) {
  const { t } = useI18n();
  const { posture, securityPosture, isRangeLoading } = c;
  return (
    <Panel
      fill
      rule
      title={<span className="inline-flex items-center gap-1.5 whitespace-nowrap">{t('homeX.postureTitle')}<InfoHint text={t('homeX.postureHint')} /></span>}
      actions={posture && !isRangeLoading ? <StatusBadge tone={securityPosture.tone} status={securityPosture.statusText} /> : undefined}
      bodyClassName="px-4 pb-3 pt-2"
    >
      {isRangeLoading ? (
        <div className="space-y-3" aria-hidden="true">
          <Skeleton className="h-3 w-1/2" />
          <Skeleton className="h-1 w-full" />
          <Skeleton className="h-3 w-3/4" />
          <Skeleton className="h-3 w-3/4" />
        </div>
      ) : !posture ? (
        <p className="text-sm text-muted">{t('homeX.postureNotReady')}</p>
      ) : (
        <div className="flex h-full min-h-0 flex-col">
          <div className="flex items-baseline justify-between gap-2">
            <span className="min-w-0 text-sm leading-snug text-muted">{t('homeX.safeRatioLabel')}</span>
            <span className="text-2xl font-medium tabular-nums text-foreground">
              {securityPosture.safeRatio !== null && securityPosture.total > 0 ? fmtPct(securityPosture.safeRatio, 1) : '—'}
              {!securityPosture.consistent && <InfoHint text={t('homeX.postureInconsistent')} className="ml-1.5 align-middle" />}
            </span>
          </div>
          <div className="mt-2 flex h-1 w-full overflow-hidden rounded-full bg-border" aria-hidden="true">
            {securityPosture.total > 0 && securityPosture.consistent && (
              <>
                <div style={{ width: `${securityPosture.normalPct}%` }} className="bg-success" />
                <div style={{ width: `${securityPosture.watchedPct}%`, minWidth: securityPosture.watched > 0 ? 3 : 0 }} className="bg-warning" />
                <div style={{ width: `${securityPosture.criticalPct}%`, minWidth: securityPosture.critical > 0 ? 3 : 0 }} className="bg-danger" />
              </>
            )}
          </div>
          <dl className="mt-3 flex min-h-0 flex-1 flex-col overflow-y-auto custom-scrollbar divide-y divide-border text-sm">
            {[
              { k: t('homeX.normalFlow'), v: securityPosture.normal, c: 'bg-success' },
              { k: t('homeX.watched'), v: securityPosture.watched, c: 'bg-warning' },
              { k: t('homeX.criticalViolation'), v: securityPosture.critical, c: 'bg-danger' },
              { k: t('homeX.policyAlertsLabel'), v: posture.policy_alerts ?? 0, c: (posture.policy_alerts ?? 0) > 0 ? 'bg-warning' : 'bg-border-strong' },
            ].map((r) => (
              <div key={r.k} className="flex min-h-[24px] flex-1 items-center justify-between gap-3">
                <dt className="flex min-w-0 items-center gap-2 text-muted"><span className={`h-2 w-2 shrink-0 rounded-[2px] ${r.c}`} aria-hidden="true" /><span className="truncate">{r.k}</span></dt>
                <dd className="font-medium tabular-nums text-foreground"><Num value={r.v} /></dd>
              </div>
            ))}
          </dl>
          <div className="mt-2 flex shrink-0 justify-end">
            <Link href="/dashboards?tab=security" className="inline-flex items-center gap-0.5 text-xs text-primary hover:underline">
              <span>{t('homeX.goToSecurity')}</span>
              <ChevronRight className="h-3 w-3" />
            </Link>
          </div>
        </div>
      )}
    </Panel>
  );
}

/** SQL command breakdown of the window (thin ring + legend). */
function BreakdownWidget({ c }: { c: ActivityCtx }) {
  const { t } = useI18n();
  return (
    <Panel fill rule title={t('homeX.sqlBreakdown')} bodyClassName="flex flex-col px-4 pb-3 pt-3">
      {c.isRangeLoading ? (
        <div className="space-y-3" aria-hidden="true">
          <Skeleton className="h-[96px] w-[96px] rounded-full" />
          <Skeleton className="h-3 w-3/4" />
        </div>
      ) : !c.posture ? (
        <p className="text-sm text-muted">{t('homeX.postureNotReady')}</p>
      ) : c.queryCategoryData.length === 0 ? (
        <EmptyState size="sm" title={t('dashShared.noDataWindow')} className="py-3" />
      ) : (
        <BreakdownBody data={c.queryCategoryData} schemaChangeCount={c.schemaChangeCount} t={t} />
      )}
    </Panel>
  );
}

/** One ranked list; a row or "All" opens the full list in the detail dialog. */
function TopWidget({ c, kind }: { c: ActivityCtx; kind: 'dbs' | 'users' | 'clients' | 'sources' }) {
  const { t } = useI18n();
  const cfg = {
    dbs: { title: t('homeX.top.dbs'), full: t('dashboard.topDBs'), items: c.overview?.top_dbs, all: t('homeX.viewAllDBs'), nameClass: '' },
    users: { title: t('homeX.top.users'), full: t('dashboard.topUsers'), items: c.overview?.top_users, all: t('homeX.viewAllUsers'), nameClass: 'font-mono text-xs' },
    clients: { title: t('homeX.top.clients'), full: t('dashboard.topClients'), items: c.overview?.top_clients, all: t('homeX.viewAllClients'), nameClass: 'font-mono text-xs' },
    sources: { title: t('homeX.top.sources'), full: t('dashboard.topDevices'), items: c.overview?.top_devices, all: t('homeX.viewAllSources'), nameClass: '' },
  }[kind];
  if (c.isRangeLoading) {
    return (
      <Panel fill rule title={<Skeleton className="h-3.5 w-1/2" />} bodyClassName="space-y-3 px-4 pb-3 pt-3">
        {[1, 2, 3].map((j) => <Skeleton key={j} className="h-3 w-full" />)}
      </Panel>
    );
  }
  return (
    <TopList
      title={cfg.title}
      fullTitle={cfg.full}
      items={cfg.items ?? []}
      approxHint={c.approxHint}
      onAll={() => c.openDimension(kind)}
      onItem={(n) => c.openDimension(kind, kind === 'sources' ? stripSourcePrefix(n) : n)}
      allTitle={cfg.all}
      nameClass={cfg.nameClass}
      label={kind === 'clients' ? (n) => dashLabel(n, t) : kind === 'sources' ? stripSourcePrefix : undefined}
    />
  );
}

/** Draws the widget with this id; an unknown id draws nothing (the layout code drops those earlier). */
export function ActivityWidget({ id }: { id: string }) {
  const c = useActivityCtx();
  if (!c) return null;
  switch (id) {
    case 'kpi': return <KpiWidget c={c} />;
    case 'volume': return <VolumeWidget c={c} />;
    case 'posture': return <PostureWidget c={c} />;
    case 'latest': return <LatestActivity className="min-h-[260px] lg:min-h-0" />;
    case 'breakdown': return <BreakdownWidget c={c} />;
    case 'topDbs': return <TopWidget c={c} kind="dbs" />;
    case 'topUsers': return <TopWidget c={c} kind="users" />;
    case 'topClients': return <TopWidget c={c} kind="clients" />;
    case 'topSources': return <TopWidget c={c} kind="sources" />;
    default: return null;
  }
}
