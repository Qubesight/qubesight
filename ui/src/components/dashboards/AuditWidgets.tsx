// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Cards of the Access and activity tab as self-contained widgets (tiles, daily trend, SQL class and source distributions, logins, ranked
// lists of users, objects, clients, errors and databases). A click or right-click on a row opens its menu: inspect (person/database), open
// the section's report with this filter and the window, copy the name; "All" opens the full list paged. AuditProvider owns the shared menu
// and the list dialog; the window is the hosting tab's.

import React, { createContext, useContext, useState } from 'react';
import { List } from 'lucide-react';
import type { RowAction } from '@/components/ui/RowActions';
import { ResponsiveContainer, AreaChart, Area, XAxis, YAxis, CartesianGrid, Tooltip as RTooltip, PieChart, Pie, Cell } from 'recharts';
import {
  KpiRow, DashSection, useDashData, fmtNum, fmtCount, CHART_COLORS, useDashRollup, PieLegend, fmtDayTick, dashLabel, fillDashDaily, ChartEmpty, DASH_TOOLTIP,
  FitChart, RankList, type DashBase, type DashRangeState,
} from '@/components/dashboards/shared';
import { PendingCard, useWidgetRange } from '@/components/dashboards/dashWidgetKit';
import { AREA_FILL_OPACITY, LINE, LINE_CURSOR, activeDot, gridProps, xAxisProps, yAxisProps } from '@/components/charts/theme';
import { useI18n } from '@/i18n';
import { Kpi } from '@/components/ui/Kpi';
import Num from '@/components/ui/Num';
import {
  InvContextMenu, InventoryModal, REP, classReport, invMenu, reportMenuItem, type InspectSubject, type InvKind, type InvMenuState,
} from '@/components/dashboards/InventoryActions';

type Row = { name: string; count: number };
interface ClassSlice { key: string; class: string; count: number }
interface AuditData extends DashBase {
  summary?: { sessions?: number; query_types?: number };
  sql_classes?: ClassSlice[];
  by_source?: Row[];
  daily?: { day: string; count: number }[];
  logins_ok?: number;
  logins_failed?: number;
  logins_by_user?: Row[];
  failed_logins_by_user?: Row[];
  by_device?: Row[];
  top_errors?: Row[];
  day_lists?: boolean;
  top_dbs?: Row[];
  top_users?: Row[];
  top_objects?: Row[];
  top_clients?: Row[];
}

/** Recharts passes either the slice or { payload: slice } to Pie handlers. */
const pieItem = <T,>(d: unknown): T | undefined => ((d as { payload?: T } | undefined)?.payload ?? (d as T | undefined));

type MenuEvent = { clientX: number; clientY: number; preventDefault?: () => void };
interface AuditShared {
  setListKind: (k: InvKind) => void;
  setMenu: (m: InvMenuState, win: { from?: string; to?: string }) => void;
}
const MISSING_PROVIDER = 'audit-provider-missing';
const AuditContext = createContext<AuditShared | null>(null);
const useAudit = () => {
  const c = useContext(AuditContext);
  if (!c) throw new Error(MISSING_PROVIDER);
  return c;
};

const labelled = new Set<InvKind>(['dbs', 'clients', 'log_sources', 'devices', 'logins', 'logins_ok', 'failed_logins', 'sessions', 'verbs']);

/** The shared menu and the full-list dialog; `rollupRange` makes it report the tab's pre-aggregation state to the page header. */
export function AuditProvider({ children, onInspect, rollupRange }: {
  children: React.ReactNode;
  onInspect?: (subject: InspectSubject, name: string) => void;
  rollupRange?: DashRangeState;
}) {
  const { t } = useI18n();
  const { query } = useWidgetRange();
  const [listKind, setListKind] = useState<InvKind | null>(null);
  const [menu, setMenuState] = useState<InvMenuState | null>(null);
  const [win, setWin] = useState<{ from?: string; to?: string }>({});
  const listTitle: Record<InvKind, string> = {
    dbs: t('dashAudit.topDatabases'), users: t('dashAudit.topDbUsers'), objects: t('dashAudit.topObjects'), clients: t('dashAudit.topClientIps'),
    errors: t('dashAudit.errorMessages'), log_sources: t('dashAudit.sourceDistTitle'), devices: t('dashAudit.watchedDevices'),
    logins: t('dashAudit.topLoginUsers'), logins_ok: t('dashAudit.loginOkTile'), failed_logins: t('dashAudit.topFailedLoginUsers'), sessions: t('dashAudit.statSessions'), verbs: t('dashAudit.statQueryTypes'),
  };
  const shared: AuditShared = { setListKind, setMenu: (m, w) => { setWin(w); setMenuState(m); } };
  return (
    <AuditContext.Provider value={shared}>
      {children}
      {rollupRange && <AuditRollup range={rollupRange} />}
      <InvContextMenu menu={menu} onClose={() => setMenuState(null)} onInspect={onInspect} from={win.from} to={win.to} />
      <InventoryModal
        kind={listKind}
        title={listKind ? listTitle[listKind] : ''}
        rangeQuery={query}
        label={listKind && labelled.has(listKind) ? (n: string) => dashLabel(n, t) : undefined}
        countLabel={listKind === 'sessions' ? t('dashAudit.inv.colSessions') : undefined}
        onClose={() => setListKind(null)}
        onInspect={onInspect}
      />
    </AuditContext.Provider>
  );
}

function AuditRollup({ range }: { range: DashRangeState }) {
  const { data } = useAuditData();
  useDashRollup(range, data?.rollup);
  return null;
}

/** The Access and activity answer for the hosting tab's window; one request is shared by all the cards. */
export function useAuditData() {
  const { query, nonce } = useWidgetRange();
  return useDashData<AuditData>('audit', query, '', nonce);
}

/** Helpers shared by the list-like cards. */
function useAuditHelpers(data: AuditData | null) {
  const { t } = useI18n();
  const a = useAudit();
  const label = (name: string) => dashLabel(name, t);
  const listTitle = (kind: InvKind): string => ({
    dbs: t('dashAudit.topDatabases'), users: t('dashAudit.topDbUsers'), objects: t('dashAudit.topObjects'), clients: t('dashAudit.topClientIps'),
    errors: t('dashAudit.errorMessages'), log_sources: t('dashAudit.sourceDistTitle'), devices: t('dashAudit.watchedDevices'),
    logins: t('dashAudit.topLoginUsers'), logins_ok: t('dashAudit.loginOkTile'), failed_logins: t('dashAudit.topFailedLoginUsers'), sessions: t('dashAudit.statSessions'), verbs: t('dashAudit.statQueryTypes'),
  }[kind]);
  const openMenu = (e: MenuEvent, kind: InvKind, name: string) => {
    e.preventDefault?.();
    a.setMenu(invMenu(e, kind, name), { from: data?.from, to: data?.to });
  };
  // "Open the full list" lives in the panel's "..." menu (one menu per header); the title click opens the same list.
  const listItem = (kind: InvKind): RowAction => ({ id: `all-${kind}`, label: t('dashAudit.inv.openList'), icon: List, onSelect: () => a.setListKind(kind), testId: `inv-all-${kind}` });
  const list = (kind: InvKind, rows: Row[] | undefined, opts: { emptyText?: string; wrap?: boolean } = {}) => (
    <RankList testId={`inv-list-${kind}`} rows={rows || []} rowTitle={t('dashAudit.inv.listHint')} label={labelled.has(kind) ? label : undefined}
      emptyText={opts.emptyText} wrap={opts.wrap} onMenu={(e, name) => openMenu(e, kind, name)} />
  );
  // Sub-list inside a panel (devices under sources, failed logins under logins): small heading that opens the full list.
  const subList = (kind: InvKind, rows: Row[] | undefined, emptyText?: string) => (
    <div className="mt-3 first:mt-0" data-testid={`mini-${kind}`}>
      <button type="button" onClick={() => a.setListKind(kind)} title={t('dashAudit.inv.openList')} data-testid={`inv-all-${kind}`}
        className="mb-1 block max-w-full cursor-pointer text-left text-xs font-medium text-muted hover:text-primary hover:underline underline-offset-2">
        {listTitle(kind)}
      </button>
      {list(kind, rows, { emptyText })}
    </div>
  );
  const invPanel = (kind: InvKind, rows: Row[] | undefined, opts: { subtitle?: string; wrap?: boolean; emptyText?: string; report?: Parameters<typeof reportMenuItem>[1] } = {}) => (
    <DashSection title={listTitle(kind)} subtitle={opts.subtitle} onTitleClick={() => a.setListKind(kind)} titleHint={t('dashAudit.inv.openList')}
      menu={[listItem(kind), ...(opts.report ? [reportMenuItem(t, opts.report, data?.from, data?.to)] : [])]} fill testId={`inv-panel-${kind}`}>
      {list(kind, rows, { wrap: opts.wrap, emptyText: opts.emptyText })}
    </DashSection>
  );
  return { a, label, listTitle, openMenu, listItem, list, subList, invPanel };
}

export function AuditKpiWidget() {
  const { t } = useI18n();
  const { data, loading, error, reload } = useAuditData();
  const { a } = useAuditHelpers(data);
  if (!data) return <PendingCard title={t('homeX.layout.w.auditKpi')} error={loading ? null : error} onRetry={reload} />;
  const s = data.summary || {};
  return (
    // Only numbers the activity overview does not show; sessions and query types open their breakdown (by user, by command).
    <KpiRow className="grid-cols-2 lg:grid-cols-4 shrink-0" testId="dash-audit-kpi">
      <Kpi label={t('dashAudit.statSessions')} value={<Num value={s.sessions} />} sub={t('dashAudit.statSessionsSub')} title={t('dashAudit.inv.clickHint')}
        onClick={() => a.setListKind('sessions')} testId="audit-stat-sessions" />
      <Kpi label={t('dashAudit.statQueryTypes')} value={<Num value={s.query_types} />} sub={t('dashAudit.statQueryTypesSub')} title={t('dashAudit.inv.clickHint')}
        onClick={() => a.setListKind('verbs')} testId="audit-stat-verbs" />
      <Kpi label={t('dashAudit.loginOkTile')} value={<Num value={data.logins_ok} />} tone="success" onClick={() => a.setListKind('logins_ok')} testId="audit-stat-logins" />
      <Kpi label={t('dashAudit.loginFailTile')} value={<Num value={data.logins_failed} />} tone={(Number(data.logins_failed) || 0) > 0 ? 'danger' : 'default'}
        onClick={() => a.setListKind('failed_logins')} testId="audit-stat-failed-logins" />
    </KpiRow>
  );
}

export function AuditDailyWidget() {
  const { t } = useI18n();
  const { data, loading, error, reload } = useAuditData();
  if (!data) return <PendingCard title={t('dashAudit.dailyTrendTitle')} error={loading ? null : error} onRetry={reload} />;
  // Daily trend; empty days of the window are zero (the server returns only days with events).
  const daily = fillDashDaily(data.daily || [], data, 'day', { count: 0 });
  const dailyTotal = daily.reduce((s, r) => s + (Number(r.count) || 0), 0);
  return (
    <DashSection title={t('dashAudit.dailyTrendTitle')} subtitle={t('dashAudit.dailyTrendSubtitle')} fill>
      {dailyTotal === 0 ? <ChartEmpty height={240} /> : (
        <FitChart height={240}>
          <ResponsiveContainer width="100%" height="100%">
            <AreaChart data={daily} margin={{ top: 8, right: 8, left: 0, bottom: 0 }}>
              <CartesianGrid {...gridProps} />
              <XAxis dataKey="day" {...xAxisProps} tickFormatter={(v: string) => fmtDayTick(v)} />
              <YAxis {...yAxisProps} width="auto" tickFormatter={(v: number) => fmtCount(Number(v))} />
              <RTooltip {...DASH_TOOLTIP} cursor={LINE_CURSOR} labelFormatter={(v: unknown) => fmtDayTick(String(v))} formatter={(v: unknown) => [fmtNum(Number(v)), t('dashShared.events')]} />
              <Area type="monotone" dataKey="count" stroke="var(--chart-1)" {...LINE} fill="var(--chart-1)" fillOpacity={AREA_FILL_OPACITY} dot={false} activeDot={activeDot('var(--chart-1)')} isAnimationActive={false} />
            </AreaChart>
          </ResponsiveContainer>
        </FitChart>
      )}
    </DashSection>
  );
}

export function AuditClassesWidget() {
  const { t } = useI18n();
  const { data, loading, error, reload } = useAuditData();
  const { a } = useAuditHelpers(data);
  if (!data) return <PendingCard title={t('dashAudit.classDistTitle')} error={loading ? null : error} onRetry={reload} testId="audit-classes" />;
  const classData = (data.sql_classes || []).map((c, i) => ({ ...c, class: dashLabel(c.class, t), fill: CHART_COLORS[i % CHART_COLORS.length] }));
  const classMenu = (c: (typeof classData)[number] | undefined, e: { clientX: number; clientY: number }) => {
    if (c?.key) a.setMenu({ x: e.clientX, y: e.clientY, title: c.class, report: classReport(c.key) }, { from: data.from, to: data.to });
  };
  return (
    <DashSection title={t('dashAudit.classDistTitle')} subtitle={t('dashAudit.classDistSubtitle')} drill={t('dashAudit.inv.listHint')}
      menu={[reportMenuItem(t, { name: REP.all, params: [] }, data.from, data.to)]} fill testId="audit-classes">
      {/* Donut and legend side by side in the fit layout so neither is squeezed. */}
      <div className="fit:flex fit:flex-1 fit:min-h-0 fit:items-center fit:gap-3">
        <div className="fit:flex fit:h-full fit:w-[45%] fit:shrink-0 fit:flex-col">
          <FitChart height={200} min={72}>
            <ResponsiveContainer width="100%" height="100%">
              <PieChart>
                <Pie
                  data={classData} dataKey="count" nameKey="class" cx="50%" cy="50%"
                  innerRadius="78%" outerRadius="94%" paddingAngle={2} className="cursor-pointer"
                  onClick={(d: unknown, _i: number, e: React.MouseEvent) => classMenu(pieItem<(typeof classData)[number]>(d), e)}
                >
                  {classData.map((c, i) => <Cell key={i} fill={c.fill} stroke="transparent" />)}
                </Pie>
                <RTooltip {...DASH_TOOLTIP} formatter={(v: unknown, n: unknown) => [fmtNum(Number(v)), String(n)]} />
              </PieChart>
            </ResponsiveContainer>
          </FitChart>
        </div>
        <div className="fit:min-w-0 fit:flex-1 fit:max-h-full fit:overflow-auto custom-scrollbar">
          <PieLegend items={classData.map((c) => ({ name: c.class, fill: c.fill }))} onItem={(i, e) => classMenu(classData[i], e)} />
        </div>
      </div>
    </DashSection>
  );
}

export function AuditSourcesWidget() {
  const { t } = useI18n();
  const { data, loading, error, reload } = useAuditData();
  const { listItem, openMenu, subList } = useAuditHelpers(data);
  if (!data) return <PendingCard title={t('dashAudit.sourceDistTitle')} error={loading ? null : error} onRetry={reload} testId="audit-sources" />;
  const sourceData = (data.by_source || []).map((c, i) => ({ ...c, raw: c.name, name: dashLabel(c.name, t), fill: CHART_COLORS[i % CHART_COLORS.length] }));
  return (
    <DashSection title={t('dashAudit.sourceDistTitle')} subtitle={t('dashAudit.sourceDistSubtitle')} drill={t('dashAudit.inv.listHint')} menu={[listItem('log_sources')]} fill testId="audit-sources">
      {/* Donut and legend side by side in the fit layout so neither is squeezed. */}
      <div className="fit:flex fit:flex-1 fit:min-h-0 fit:items-center fit:gap-3">
        <div className="fit:flex fit:h-full fit:w-[38%] fit:shrink-0 fit:flex-col">
          <FitChart height={160} min={72}>
            <ResponsiveContainer width="100%" height="100%">
              <PieChart>
                <Pie data={sourceData} dataKey="count" nameKey="name" cx="50%" cy="50%" innerRadius="78%" outerRadius="94%" paddingAngle={2} className="cursor-pointer"
                  onClick={(d: unknown, _i: number, e: React.MouseEvent) => { const c = pieItem<(typeof sourceData)[number]>(d); if (c?.raw) openMenu(e, 'log_sources', c.raw); }}>
                  {sourceData.map((c, i) => <Cell key={i} fill={c.fill} stroke="transparent" />)}
                </Pie>
                <RTooltip {...DASH_TOOLTIP} formatter={(v: unknown, n: unknown) => [fmtNum(Number(v)), String(n)]} />
              </PieChart>
            </ResponsiveContainer>
          </FitChart>
        </div>
        <div className="fit:min-w-0 fit:flex-1 fit:max-h-full fit:overflow-auto custom-scrollbar">
          <PieLegend items={sourceData.map((c) => ({ name: c.name, fill: c.fill }))} onItem={(i, e) => { const c = sourceData[i]; if (c) openMenu(e, 'log_sources', c.raw); }} />
        </div>
      </div>
      {subList('devices', data.by_device)}
    </DashSection>
  );
}

export function AuditLoginsWidget() {
  const { t } = useI18n();
  const { data, loading, error, reload } = useAuditData();
  const { listItem, subList } = useAuditHelpers(data);
  if (!data) return <PendingCard title={t('dashAudit.loginAnalysisTitle')} error={loading ? null : error} onRetry={reload} testId="audit-logins" />;
  return (
    <DashSection title={t('dashAudit.loginAnalysisTitle')} menu={[listItem('logins'), listItem('failed_logins'), reportMenuItem(t, { name: REP.sessions, params: [] }, data.from, data.to)]}
      fill testId="audit-logins">
      {/* Success / failure totals are the two login tiles; this panel lists who logs in and who fails. */}
      {subList('logins', data.logins_by_user)}
      {/* Failed logins per user; an empty or "?" user is counted under the server's "unknown" row. */}
      {subList('failed_logins', data.failed_logins_by_user, t('dashAudit.noFailedLogins'))}
    </DashSection>
  );
}

function AuditList({ kind, rowsOf, subtitle, wrap, errors }: { kind: InvKind; rowsOf: (d: AuditData) => Row[] | undefined; subtitle?: boolean; wrap?: boolean; errors?: boolean }) {
  const { t } = useI18n();
  const { data, loading, error, reload } = useAuditData();
  const { invPanel, listTitle } = useAuditHelpers(data);
  if (!data) return <PendingCard title={listTitle(kind)} error={loading ? null : error} onRetry={reload} testId={`inv-panel-${kind}`} />;
  return invPanel(kind, rowsOf(data), {
    subtitle: subtitle && data.day_lists ? t('dashAudit.wholeDaysHint') : undefined,
    wrap,
    emptyText: errors ? t('dashAudit.noErrorsWindow') : undefined,
    report: errors ? { name: REP.errors, params: [] } : undefined,
  });
}

export const AuditUsersWidget = () => <AuditList kind="users" rowsOf={(d) => d.top_users} />;
export const AuditObjectsWidget = () => <AuditList kind="objects" rowsOf={(d) => d.top_objects} subtitle />;
export const AuditClientsWidget = () => <AuditList kind="clients" rowsOf={(d) => d.top_clients} />;
export const AuditErrorsWidget = () => <AuditList kind="errors" rowsOf={(d) => d.top_errors} subtitle wrap errors />;
export const AuditDbsWidget = () => <AuditList kind="dbs" rowsOf={(d) => d.top_dbs} />;
