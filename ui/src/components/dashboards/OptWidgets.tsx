// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Cards of the Performance tab as self-contained widgets (tiles, hourly flow, response-time distribution, day x hour density, slowest
// queries, activity vocabulary, command distribution). Every item opens the same drill menu as before: the matching report with the item's
// filter and the window, inspect the person, extra reports, copy. OptProvider owns the shared menu; the window is the hosting tab's.

import React, { createContext, useContext, useState } from 'react';
import { ChevronDown, ChevronRight, MoreHorizontal } from 'lucide-react';
import { ResponsiveContainer, Area, XAxis, YAxis, CartesianGrid, Tooltip as RTooltip, BarChart, Bar, ComposedChart, Line } from 'recharts';
import {
  KpiRow, DashSection, HeatGrid, useDashData, fmtNum, fmtCount, fmtMs, useDashRollup, fmtDashTime, dashLabel, fillDashSeries, fmtSeriesTick, DASH_TOOLTIP,
  RankList, DASH_BAR_CURSOR, FitChart, ChartEmpty, type DashBase, type DashRangeState,
} from '@/components/dashboards/shared';
import { PendingCard, useWidgetRange } from '@/components/dashboards/dashWidgetKit';
import type { DataFlags } from '@/components/dashboards/activityLayout';
import { useI18n } from '@/i18n';
import { Kpi } from '@/components/ui/Kpi';
import Num from '@/components/ui/Num';
import MetaList from '@/components/ui/MetaList';
import InfoHint from '@/components/ui/InfoHint';
import { InvContextMenu, REP, reportMenuItem, type InspectSubject, type InvMenuState } from '@/components/dashboards/InventoryActions';
import {
  bucketWindow, failedSqlReport, heatReport, perfActionable, rtAtLeastReport, rtBucketReport, rtMeasuredReport, sessionReport, slowQueryDrill,
  userVerbReport, verbReport,
} from '@/components/dashboards/perfDrill';
import { AREA_FILL_OPACITY, BAR, LINE, LINE_CURSOR, activeDot, gridProps, xAxisProps, yAxisProps } from '@/components/charts/theme';
import { createChartPick } from '@/components/dashboards/chartPick';
import { ChartPickProbe } from '@/components/dashboards/ChartPickProbe';

type MenuEvent = { clientX: number; clientY: number; preventDefault?: () => void };

/** Where a keyboard-opened menu appears: the element's bottom-left corner. */
const atEl = (el: Element): MenuEvent => {
  const r = el.getBoundingClientRect();
  return { clientX: r.left, clientY: r.bottom };
};
/** Menu position for a tile opened by click (the Kpi click carries no pointer position). */
const atTestId = (id: string): MenuEvent => {
  const el = typeof document !== 'undefined' ? document.querySelector(`[data-testid="${id}"]`) : null;
  return el ? atEl(el) : { clientX: 0, clientY: 0 };
};

interface RtStats { avg_ms?: number; p95_ms?: number; p99_ms?: number; max_ms?: number; measured?: number }
interface RtBucket { label: string; count: number }
interface SlowQuery {
  rt_ms: number; time: string; user: string; ip: string; server: string; db: string; verb: string; sql: string; os_user: string; program: string;
  succeeded: string; records_affected: string; returned_data_count: string; event_count: number; session_id: string; source: string; source_file: string;
  rt_source?: string;
}
interface UserVerb { user: string; verb: string; count: number }
interface OptData extends DashBase {
  rt?: RtStats;
  rt_buckets?: RtBucket[];
  hourly?: { hour: string; count: number; errors: number }[];
  heat?: { dow: number; hour: number; count: number }[];
  slowest_queries?: SlowQuery[];
  user_activities?: UserVerb[];
  verbs?: { name: string; count: number }[];
}

const DOW_KEYS = ['Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat', 'Sun'];
const sqlReport = { name: REP.sql, params: [] };

type OpenMenu = (e: MenuEvent, m: Omit<InvMenuState, 'x' | 'y'>, win?: { from?: string; to?: string }) => void;
const MISSING_PROVIDER = 'opt-provider-missing';
const OptContext = createContext<OpenMenu | null>(null);
const useOpenMenu = () => {
  const c = useContext(OptContext);
  if (!c) throw new Error(MISSING_PROVIDER);
  return c;
};

/** The shared drill menu of the Performance cards; `rollupRange` makes it report the tab's pre-aggregation state to the page header. */
export function OptProvider({ children, onInspect, rollupRange }: {
  children: React.ReactNode;
  onInspect?: (subject: InspectSubject, name: string) => void;
  rollupRange?: DashRangeState;
}) {
  const [menu, setMenu] = useState<InvMenuState | null>(null);
  const [win, setWin] = useState<{ from?: string; to?: string }>({});
  const open: OpenMenu = (e, m, w) => {
    e.preventDefault?.();
    setWin(w ?? {});
    setMenu({ x: e.clientX, y: e.clientY, ...m });
  };
  return (
    <OptContext.Provider value={open}>
      {children}
      {rollupRange && <OptRollup range={rollupRange} />}
      <InvContextMenu menu={menu} onClose={() => setMenu(null)} onInspect={onInspect} from={win.from} to={win.to} />
    </OptContext.Provider>
  );
}

function OptRollup({ range }: { range: DashRangeState }) {
  const { data } = useOptData();
  useDashRollup(range, data?.rollup);
  return null;
}

/** The Performance answer for the hosting tab's window; one request is shared by all the cards. */
export function useOptData() {
  const { query, nonce } = useWidgetRange();
  return useDashData<OptData>('optimization', query, '', nonce);
}

/** Which Performance cards have something to show in the window (null until the data is there): the default view collapses the rest. */
export function useOptHas(): { has: DataFlags; measured: boolean } {
  const { data } = useOptData();
  if (!data) return { has: null, measured: true };
  const measured = Number(data.rt?.measured) > 0;
  const { rows } = fillDashSeries(data.hourly || [], data, 'hour', { count: 0, errors: 0 }, ['count', 'errors']);
  return {
    measured,
    has: {
      optKpi: measured,
      optHourly: rows.reduce((a, r) => a + (Number(r.count) || 0) + (Number(r.errors) || 0), 0) > 0,
      optRt: measured && (data.rt_buckets || []).reduce((a, b) => a + (Number(b.count) || 0), 0) > 0,
      optHeat: (data.heat || []).some((c) => c.count > 0),
      optSlow: measured && (data.slowest_queries || []).length > 0,
      optVocab: (data.user_activities || []).length > 0,
      optVerbs: (data.verbs || []).length > 0,
    },
  };
}

/** Unit labels of fmtMs are resolved at render time (selected language). */
function useMsUnits() {
  const { t } = useI18n();
  return { d: t('dashShared.uDay'), h: t('dashShared.uHour'), m: t('dashShared.uMin') };
}

export function OptKpiWidget() {
  const { t } = useI18n();
  const { data, loading, error, reload } = useOptData();
  const openMenu = useOpenMenu();
  const msU = useMsUnits();
  if (!data) return <PendingCard title={t('homeX.layout.w.optKpi')} error={loading ? null : error} onRetry={reload} />;
  const rt: RtStats = data.rt || {};
  // Without response-time records a 0 ms average would read as "very fast": the tiles then show a dash.
  const measured = Number(rt.measured) > 0;
  const rtVal = (v: number | undefined) => (measured ? fmtMs(v, msU) : '—');
  const tile = (id: string, label: string, value: string, opts: { node?: React.ReactNode; tone?: 'default' | 'info' | 'warning' | 'danger'; sub?: string; report?: ReturnType<typeof rtAtLeastReport>; title: string }) => {
    const enabled = !!opts.report;
    const fire = (e: MenuEvent) => openMenu(e, { title: opts.title, report: opts.report, copy: { text: value, label: t('dashOpt.drill.copyValue') } }, data);
    return (
      <div key={id} className="contents" onContextMenu={enabled ? (e) => fire(e) : undefined}>
        <Kpi label={label} value={opts.node ?? value} tone={opts.tone} sub={opts.sub} testId={`opt-stat-${id}`} title={enabled ? t('dashOpt.drill.cardHint') : undefined}
          onClick={enabled ? () => fire(atTestId(`opt-stat-${id}`)) : undefined} />
      </div>
    );
  };
  return (
    <KpiRow className="grid-cols-2 md:grid-cols-5 shrink-0" testId="dash-opt-kpi">
      {tile('avg', t('dashOpt.statAvg'), rtVal(rt.avg_ms), { tone: 'info', sub: t('dashOpt.statAvgSub'), report: rtMeasuredReport(), title: t('dashOpt.drill.tileTitle', { label: t('dashOpt.statAvg'), v: rtVal(rt.avg_ms) }) })}
      {([['p95', 'P95', rt.p95_ms, 'warning'], ['p99', 'P99', rt.p99_ms, 'warning'], ['max', t('dashOpt.statSlowest'), rt.max_ms, 'danger']] as const).map(([id, label, v, tone]) =>
        tile(id, label, rtVal(v), { tone, report: rtAtLeastReport(v), title: t('dashOpt.drill.atLeast', { label, v: rtVal(v) }) }))}
      {tile('measured', t('dashOpt.statMeasured'), fmtNum(rt.measured), { node: <Num value={rt.measured} />, sub: t('dashOpt.statMeasuredSub'), report: rtMeasuredReport(), title: t('dashOpt.drill.tileTitle', { label: t('dashOpt.statMeasured'), v: fmtNum(rt.measured) }) })}
    </KpiRow>
  );
}

/** Hourly flow: the hovered bucket (Recharts active tooltip) opens the SQL and failed-SQL reports for that bucket's window. */
export function OptHourlyWidget() {
  const { t } = useI18n();
  const { data, loading, error, reload } = useOptData();
  const openMenu = useOpenMenu();
  const [hourPick] = useState(() => createChartPick());
  if (!data) return <PendingCard title={t('dashOpt.hourlyTitle')} error={loading ? null : error} onRetry={reload} testId="opt-hourly-panel" />;
  const { from, to } = data;
  // Empty hours of the window are zero. Long windows are bucketed (a chart with tens of thousands of points locks the browser).
  const { rows: hourly, stepMs: hourStep } = fillDashSeries(data.hourly || [], data, 'hour', { count: 0, errors: 0 }, ['count', 'errors']);
  const hourlyTotal = hourly.reduce((a, r) => a + (Number(r.count) || 0) + (Number(r.errors) || 0), 0);
  // chartPick resolves the item under the pointer even when the click comes before Recharts reported the hover.
  const fireHour = (e: React.MouseEvent) => hourPick.resolve(e, (i) => {
    const row = hourly[i];
    if (!row) return;
    const w = bucketWindow(String(row.hour), hourStep, { from, to });
    if (!w) return;
    openMenu(e, {
      title: t('dashOpt.drill.hourTitle', { t: fmtSeriesTick(String(row.hour), hourStep), n: fmtNum(row.count), err: fmtNum(row.errors) }),
      report: sqlReport, from: w.from, to: w.to,
      more: [{ label: t('dashOpt.drill.failedReport'), report: failedSqlReport(), from: w.from, to: w.to, testId: 'opt-hour-failed' }],
      copy: { text: fmtSeriesTick(String(row.hour), hourStep), label: t('dashOpt.drill.copyTime') },
    }, data);
  });
  return (
    <DashSection title={t('dashOpt.hourlyTitle')} subtitle={t('dashOpt.hourlySubtitle')} fill drill={t('dashOpt.drill.chartHint')} menu={[reportMenuItem(t, sqlReport, from, to)]} testId="opt-hourly-panel">
      {hourlyTotal === 0 ? <ChartEmpty height={240} /> : (
        <div onClick={fireHour} onContextMenu={fireHour} className="cursor-pointer fit:flex-1 fit:min-h-0 fit:flex fit:flex-col" data-testid="opt-hourly">
          <FitChart height={240}>
            <ResponsiveContainer width="100%" height="100%">
              <ComposedChart data={hourly} margin={{ top: 8, right: 8, left: 0, bottom: 0 }} {...hourPick.chartProps}>
                <ChartPickProbe pick={hourPick} values={hourly.map((h) => h.hour)} />
                <CartesianGrid {...gridProps} />
                <XAxis dataKey="hour" {...xAxisProps} tickFormatter={(v: string) => fmtSeriesTick(v, hourStep)} />
                <YAxis yAxisId="l" {...yAxisProps} width="auto" tickFormatter={(v: number) => fmtCount(Number(v))} />
                <YAxis yAxisId="r" orientation="right" {...yAxisProps} width={32} />
                <RTooltip {...DASH_TOOLTIP} cursor={LINE_CURSOR} labelFormatter={(v: unknown) => fmtSeriesTick(String(v), hourStep)} formatter={(v: unknown, n: unknown) => [fmtNum(Number(v)), n === 'count' ? t('dashShared.events') : t('dashOpt.errors')]} />
                <Area yAxisId="l" type="monotone" dataKey="count" stroke="var(--chart-1)" {...LINE} fill="var(--chart-1)" fillOpacity={AREA_FILL_OPACITY} dot={false} activeDot={activeDot('var(--chart-1)')} isAnimationActive={false} />
                <Line yAxisId="r" type="monotone" dataKey="errors" stroke="var(--danger)" {...LINE} dot={false} activeDot={activeDot('var(--danger)')} isAnimationActive={false} />
              </ComposedChart>
            </ResponsiveContainer>
          </FitChart>
        </div>
      )}
    </DashSection>
  );
}

export function OptRtWidget() {
  const { t } = useI18n();
  const { data, loading, error, reload } = useOptData();
  const openMenu = useOpenMenu();
  const [bucketPick] = useState(() => createChartPick());
  if (!data) return <PendingCard title={t('dashOpt.rtDistTitle')} error={loading ? null : error} onRetry={reload} />;
  const measured = Number(data.rt?.measured) > 0;
  // Bucket labels by position in the selected language (the server writes Turkish units).
  const bucketData = (data.rt_buckets || []).map((b, i) => ({ ...b, label: i < 6 ? t(`dashOpt.bucket${i}`) : b.label }));
  const bucketTotal = bucketData.reduce((a, b) => a + (Number(b.count) || 0), 0);
  const fireBucket = (e: React.MouseEvent) => bucketPick.resolve(e, (i) => {
    const b = bucketData[i];
    if (!b) return;
    openMenu(e, { title: t('dashOpt.drill.bucketTitle', { label: b.label, n: fmtNum(b.count) }), report: rtBucketReport(i), copy: { text: b.label, label: t('dashOpt.drill.copyValue') } }, data);
  });
  return (
    <DashSection title={t('dashOpt.rtDistTitle')} subtitle={t('dashOpt.rtDistSubtitle')} fill drill={t('dashOpt.drill.chartHint')} menu={[reportMenuItem(t, rtMeasuredReport(), data.from, data.to)]}>
      {!measured || bucketTotal === 0 ? <ChartEmpty height={240} text={measured ? undefined : t('dashOpt.noMeasureHint')} /> : (
        <div onClick={fireBucket} onContextMenu={fireBucket} className="cursor-pointer fit:flex-1 fit:min-h-0 fit:flex fit:flex-col" data-testid="opt-buckets">
          <FitChart height={240}>
            <ResponsiveContainer width="100%" height="100%">
              <BarChart data={bucketData} {...bucketPick.chartProps}>
                <ChartPickProbe pick={bucketPick} values={bucketData.map((b) => b.label)} />
                <CartesianGrid {...gridProps} />
                <XAxis dataKey="label" {...xAxisProps} interval={0} />
                <YAxis {...yAxisProps} width="auto" tickFormatter={(v: number) => fmtCount(Number(v))} />
                <RTooltip {...DASH_TOOLTIP} cursor={DASH_BAR_CURSOR} formatter={(v: unknown) => [fmtNum(Number(v)), t('dashOpt.queries')]} />
                <Bar dataKey="count" barSize={BAR.barSize} radius={BAR.radiusV} fill="var(--chart-1)" {...bucketPick.barProps} />
              </BarChart>
            </ResponsiveContainer>
          </FitChart>
        </div>
      )}
    </DashSection>
  );
}

/** Activity density by weekday and hour; a cell opens the matching report. */
export function OptHeatWidget() {
  const { t } = useI18n();
  const { data, loading, error, reload } = useOptData();
  const openMenu = useOpenMenu();
  if (!data) return <PendingCard title={t('dashOpt.heatTitle')} error={loading ? null : error} onRetry={reload} />;
  return (
    <DashSection title={t('dashOpt.heatTitle')} subtitle={t('dashOpt.heatSubtitle')} fill drill={t('dashOpt.drill.chartHint')}>
      <HeatGrid data={data.heat || []} onCell={(c, e) => openMenu(e, {
        title: t('dashOpt.drill.heatTitle', { day: t(`dashShared.dow${DOW_KEYS[c.dow - 1]}`), hour: c.hour, n: fmtNum(c.count) }),
        report: heatReport(c.dow, c.hour),
      }, data)} />
    </DashSection>
  );
}

/** Slowest queries; a row opens its details, its menu has the second, the whole session, inspect the person and copy the SQL. */
export function OptSlowWidget() {
  const { t } = useI18n();
  const { data, loading, error, reload } = useOptData();
  const openMenu = useOpenMenu();
  const msU = useMsUnits();
  const [slowOpen, setSlowOpen] = useState<number | null>(null);
  if (!data) return <PendingCard title={t('dashOpt.slowestTitle')} error={loading ? null : error} onRetry={reload} />;
  const measured = Number(data.rt?.measured) > 0;
  const slowRows = measured ? data.slowest_queries || [] : [];
  const slowMenu = (e: MenuEvent, q: SlowQuery) => {
    const d = slowQueryDrill(q);
    const sess = sessionReport(q.session_id);
    openMenu(e, {
      title: t('dashOpt.drill.slowTitle', { d: fmtMs(q.rt_ms, msU), t: fmtDashTime(q.time) }),
      report: d?.report, from: d?.from, to: d?.to,
      inspect: perfActionable(q.user) ? { subject: 'user', name: q.user } : undefined,
      more: sess ? [{ label: t('dashOpt.drill.sessionReport'), report: sess, testId: 'opt-slow-session' }] : undefined,
      copy: { text: q.sql || '', label: t('dashOpt.drill.copySql') },
    }, data);
  };
  return (
    <DashSection title={t('dashOpt.slowestTitle')} subtitle={t('dashOpt.slowestSubtitle')} fill>
      {slowRows.length === 0 ? <ChartEmpty height={120} text={measured ? undefined : t('dashOpt.noMeasureHint')} /> : (
        <ul className="max-h-[520px] fit:max-h-none overflow-y-auto custom-scrollbar divide-y divide-border">
          {slowRows.map((q, i) => {
            const open = slowOpen === i;
            const ok = (v?: string) => (v && v !== '?' ? v : '—');
            const result = ['0', 'FALSE', 'false'].includes(q.succeeded) ? t('dashOpt.slow.failed') : ['1', 'TRUE', 'true'].includes(q.succeeded) ? t('dashOpt.slow.ok') : q.succeeded;
            return (
              <li key={i} onClick={() => setSlowOpen(open ? null : i)} onContextMenu={(e) => slowMenu(e, q)} data-testid="slow-query"
                className={`group cursor-pointer px-1 py-2 text-xs hover:bg-surface-2 ${open ? 'bg-surface-2/50' : ''}`}>
                <div className="flex items-center gap-2 mb-1">
                  {open ? <ChevronDown className="h-3.5 w-3.5 shrink-0 text-muted" aria-hidden="true" /> : <ChevronRight className="h-3.5 w-3.5 shrink-0 text-muted group-hover:text-primary" aria-hidden="true" />}
                  <span className="font-mono font-medium tabular-nums text-foreground">{fmtMs(q.rt_ms, msU)}</span>
                  <span className="font-mono tabular-nums text-muted">{fmtDashTime(q.time)}</span>
                  <button type="button" className="ml-auto inline-flex h-6 w-6 items-center justify-center rounded text-muted hover:text-foreground hover:bg-surface-2 cursor-pointer" title={t('dashAudit.inv.actions')}
                    aria-label={t('dashAudit.inv.actions')} aria-haspopup="menu" data-testid="slow-query-menu"
                    onClick={(e) => { e.stopPropagation(); slowMenu(e.detail === 0 ? atEl(e.currentTarget) : e, q); }}>
                    <MoreHorizontal className="w-4 h-4" />
                  </button>
                </div>
                <MetaList
                  className="mb-1 pl-5 !gap-x-4 !gap-y-1"
                  items={([['user', ok(q.user)], ['ip', ok(q.ip)], ['server', q.server], ['db', q.db], ['verb', q.verb]] as [string, string][])
                    .filter(([, v]) => v).map(([k, v]) => ({ label: t(`dashOpt.slow.${k}`), value: <span className="font-mono">{v}</span> }))}
                />
                <p className={`pl-5 font-mono text-foreground/90 break-all leading-relaxed ${open ? 'whitespace-pre-wrap' : 'max-h-14 overflow-hidden'}`}>{q.sql}</p>
                {open && (
                  <div className="pl-5">
                    <MetaList
                      layout="grid"
                      className="mt-2 !text-xs"
                      testId="slow-query-detail"
                      items={([
                        ['time', fmtDashTime(q.time)], ['user', ok(q.user)], ['ip', ok(q.ip)], ['os_user', q.os_user], ['program', q.program], ['server', q.server],
                        ['db', q.db], ['verb', q.verb], ['result', result], ['records', q.records_affected], ['returned', q.returned_data_count],
                        ['executions', q.event_count > 1 ? fmtNum(q.event_count) : ''], ['duration', `${fmtMs(q.rt_ms, msU)} (${fmtNum(q.rt_ms)} ms)`],
                        ['session', q.session_id], ['source', q.source], ['file', q.source_file],
                      ] as [string, string][]).filter(([, v]) => v).map(([k, v]) => ({ label: t(`dashOpt.slow.${k}`), value: <span className="font-mono break-all">{v}</span> }))}
                    />
                    <p className="mt-2 inline-flex items-center gap-1 text-xs text-muted" data-testid="slow-query-rt-source">
                      {t('dashOpt.slow.rtSourceTitle')}
                      <InfoHint text={t(`dashOpt.slow.rtSource.${q.rt_source || 'reported'}`, { n: fmtNum(q.event_count || 1) })} />
                    </p>
                  </div>
                )}
              </li>
            );
          })}
        </ul>
      )}
    </DashSection>
  );
}

export function OptVocabWidget() {
  const { t } = useI18n();
  const { data, loading, error, reload } = useOptData();
  const openMenu = useOpenMenu();
  if (!data) return <PendingCard title={t('dashOpt.vocabTitle')} error={loading ? null : error} onRetry={reload} testId="opt-vocab" />;
  const vocab = data.user_activities || [];
  const rows = vocab.map((p) => ({ name: p.user, count: p.count }));
  return (
    <DashSection title={t('dashOpt.vocabTitle')} subtitle={t('dashOpt.vocabSubtitle')} fill testId="opt-vocab">
      {/* User on the first line (two lines if long), the command next to it; a row opens the same drill menu as before. */}
      <RankList rows={rows} testId="opt-vocab-list" rowTitle={t('dashAudit.inv.listHint')} wrap sub={(i) => dashLabel(vocab[i]?.verb, t)}
        onMenu={(e, _name, i) => {
          const p = vocab[i];
          if (!p) return;
          openMenu(e, {
            title: t('dashOpt.drill.vocabTitle', { user: p.user, verb: dashLabel(p.verb, t) }),
            report: userVerbReport(p.user, p.verb),
            inspect: perfActionable(p.user) ? { subject: 'user', name: p.user } : undefined,
            more: verbReport(p.verb) ? [{ label: t('dashOpt.drill.verbAllUsers', { verb: dashLabel(p.verb, t) }), report: verbReport(p.verb)!, testId: 'opt-vocab-verb' }] : undefined,
            copy: { text: p.user, label: t('dashOpt.drill.copyUser') },
          }, data);
        }} />
    </DashSection>
  );
}

export function OptVerbsWidget() {
  const { t } = useI18n();
  const { data, loading, error, reload } = useOptData();
  const openMenu = useOpenMenu();
  if (!data) return <PendingCard title={t('dashOpt.verbsTitle')} error={loading ? null : error} onRetry={reload} testId="opt-verbs-panel" />;
  return (
    <DashSection title={t('dashOpt.verbsTitle')} menu={[reportMenuItem(t, sqlReport, data.from, data.to)]} drill={t('dashOpt.drill.chartHint')} fill testId="opt-verbs-panel">
      <RankList rows={data.verbs || []} testId="opt-verbs" rowTitle={t('dashAudit.inv.listHint')} label={(n) => dashLabel(n, t)}
        onMenu={(e, raw) => openMenu(e, { title: dashLabel(raw, t), report: verbReport(raw), copy: { text: dashLabel(raw, t), label: t('dashAudit.inv.copy') } }, data)} />
    </DashSection>
  );
}
