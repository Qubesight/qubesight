// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Cards of the Security tab as self-contained widgets (key figures, detection categories, threat actors, Guardium alerts, event volume).
// SecProvider owns what the cards share: the "include system accounts" switch, the detail dialogs (actor, category, alert) and the signal
// reload counter. A card placed on another tab uses that tab's window and the default "system accounts left out".

import React, { createContext, useContext, useEffect, useState } from 'react';
import { ChevronDown, ChevronRight } from 'lucide-react';
import { ResponsiveContainer, AreaChart, Area, XAxis, YAxis, CartesianGrid, Tooltip as RTooltip } from 'recharts';
import { SignalEvents, type SignalKind } from '@/components/dashboards/SignalEvents';
import {
  KpiRow, DashSection, DetailModal, useDashData, useDashRollup, fmtNum, fmtCount, fmtDashTime, fillDashSeries, fmtSeriesTick, DASH_TOOLTIP, FitChart, ChartEmpty,
  type DashBase, type DashRangeState,
} from '@/components/dashboards/shared';
import { PendingCard, useWidgetRange } from '@/components/dashboards/dashWidgetKit';
import type { DataFlags } from '@/components/dashboards/activityLayout';
import { useI18n } from '@/i18n';
import InfoHint from '@/components/ui/InfoHint';
import { Kpi } from '@/components/ui/Kpi';
import Num from '@/components/ui/Num';
import DataTable, { type Column } from '@/components/ui/DataTable';
import StatusBadge, { statusTone } from '@/components/ui/StatusBadge';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import MetaList from '@/components/ui/MetaList';
import { useAuth } from '@/lib/auth';
import { AREA_FILL_OPACITY, LINE, LINE_CURSOR, activeDot, gridProps, xAxisProps, yAxisProps } from '@/components/charts/theme';
import { SecurityEvents } from '@/components/dashboards/SecurityEvents';

// Threat-analysis signals are listed as two more detection categories: category id -> signal kind.
const SIGNAL_CATS: Record<string, SignalKind> = { new_behavior: 'new_template', threat_rule: 'rule' };

type Basis = 'pattern' | 'behavior' | 'evidence';

interface SecCategory {
  key: string;
  label: string;
  desc?: string;
  note?: string;
  count: number;
  basis: Basis;
  unit?: string;
}

interface SecActor {
  user: string;
  risky_events: number;
  failed_logins: number;
  categories?: Record<string, number>;
  last_seen: string;
}

interface SecAlert {
  rule: string;
  policy: string;
  severity: string;
  count: number;
  users: number;
  last_seen: string;
}

interface SecData extends DashBase {
  total_events?: number;
  failed_events?: number;
  failed_logins?: number;
  risky_events?: number;
  actor_count?: number;
  system_events_excluded?: { count: number };
  categories?: SecCategory[];
  threat_actors?: SecActor[];
  guardium_alerts?: SecAlert[];
  guardium_info_records?: number;
  hourly_volume?: { h: string; c: number }[];
}

// The server groups events with an empty or "?" user under this literal; queries use the raw name, the screen a translated label.
const SERVER_UNKNOWN_ACTOR = '(bilinmeyen)';

interface SecShared {
  includeSystem: boolean;
  setIncludeSystem: (v: boolean) => void;
  openActor: (a: SecActor, labels: Record<string, string>) => void;
  openCat: (c: SecCategory) => void;
  openAlert: (a: SecAlert) => void;
  /** Counts up when a signal is marked (feedback); the category counts reload. */
  sigReload: number;
  bumpSignals: () => void;
  canFeedback: boolean;
}
const MISSING_PROVIDER = 'sec-provider-missing';
const SecContext = createContext<SecShared | null>(null);
const useSec = () => {
  const c = useContext(SecContext);
  if (!c) throw new Error(MISSING_PROVIDER);
  return c;
};

/** Shared state and dialogs of the Security cards; `rollupRange` makes it report the tab's pre-aggregation state to the page header. */
export function SecProvider({ children, rollupRange }: { children: React.ReactNode; rollupRange?: DashRangeState }) {
  const { t } = useI18n();
  const { user } = useAuth();
  const { query } = useWidgetRange();
  const [includeSystem, setIncludeSystem] = useState(false);
  const [sigReload, setSigReload] = useState(0);
  const [actorModal, setActorModal] = useState<{ actor: SecActor; labels: Record<string, string> } | null>(null);
  const [actorKey, setActorKey] = useState<string>('failed_logins');
  const [catModal, setCatModal] = useState<SecCategory | null>(null);
  const [alertModal, setAlertModal] = useState<SecAlert | null>(null);
  const canFeedback = user?.role === 'admin' || user?.role === 'analyst';
  const actorName = (u: string) => (u === SERVER_UNKNOWN_ACTOR ? t('dashSec.unknownActor') : u);
  const catLabel = (k: string) => actorModal?.labels[k] || k;
  const shared: SecShared = {
    includeSystem, setIncludeSystem, sigReload, canFeedback,
    bumpSignals: () => setSigReload((n) => n + 1),
    openActor: (a, labels) => { setActorModal({ actor: a, labels }); setActorKey(Object.keys(a.categories || {})[0] || 'failed_logins'); },
    openCat: setCatModal,
    openAlert: setAlertModal,
  };
  const actor = actorModal?.actor;
  return (
    <SecContext.Provider value={shared}>
      {children}
      {rollupRange && <SecRollup range={rollupRange} />}
      {actor && (
        <DetailModal
          onClose={() => setActorModal(null)}
          title={t('dashSec.actorModalTitle')}
          subtitle={<p className="text-xs font-mono text-muted mt-0.5">{actorName(actor.user)}</p>}
          bodyClassName="space-y-4"
        >
          <KpiRow className="grid-cols-3">
            <Kpi label={t('dashSec.riskyEvents')} value={<Num value={actor.risky_events} />} tone="danger" />
            <Kpi label={t('dashSec.failedLogins')} value={<Num value={actor.failed_logins} />} tone="warning" />
            <Kpi label={t('dashSec.lastSeen')} value={<span className="text-sm font-mono">{fmtDashTime(actor.last_seen)}</span>} />
          </KpiRow>
          <div>
            <p className="text-xs font-medium text-muted mb-1.5">{t('dashSec.catDist')}</p>
            {Object.keys(actor.categories || {}).length === 0 ? (
              <span className="text-xs text-muted">{t('dashSec.onlyFailed')}</span>
            ) : (
              <MetaList items={Object.entries(actor.categories || {}).map(([k, v]) => ({ label: catLabel(k), value: <span className="tabular-nums font-medium">{fmtNum(Number(v))}</span> }))} />
            )}
          </div>
          <div className="space-y-2">
            <SegmentedFilter
              label={t('dashSec.catDist')}
              value={actorKey}
              onChange={setActorKey}
              testId="sec-actor-cat"
              options={[...(actor.failed_logins > 0 ? ['failed_logins'] : []), ...Object.keys(actor.categories || {})].map((k) => ({
                id: k,
                label: k === 'failed_logins' ? t('dashSec.failedLogins') : catLabel(k),
              }))}
            />
            <SecurityEvents eventKey={actorKey} rangeQuery={query} user={actor.user} includeSystem={includeSystem} />
          </div>
        </DetailModal>
      )}

      {catModal && (
        <DetailModal
          onClose={() => setCatModal(null)}
          title={<>{catModal.label}{catModal.desc && <InfoHint text={catModal.desc} label={catModal.label} />}</>}
          subtitle={<p className="text-xs text-muted mt-0.5 tabular-nums">{t('dashSec.matchCount', { n: fmtNum(catModal.count) })}</p>}
          bodyClassName="space-y-3"
        >
          {catModal.note && <p className="text-xs leading-snug text-muted">{catModal.note}</p>}
          {SIGNAL_CATS[catModal.key]
            ? <SignalEvents kind={SIGNAL_CATS[catModal.key]} rangeQuery={query} canFeedback={canFeedback} onChanged={() => setSigReload((n) => n + 1)} />
            : <SecurityEvents eventKey={catModal.key} rangeQuery={query} includeSystem={includeSystem}
                canFeedback={canFeedback && catModal.basis === 'pattern'} onChanged={() => setSigReload((n) => n + 1)} />}
        </DetailModal>
      )}

      {alertModal && (
        <DetailModal
          onClose={() => setAlertModal(null)}
          title={alertModal.rule}
          subtitle={<MetaList className="mt-1" items={[{ label: t('dashSec.ev.policy'), value: alertModal.policy }, { label: t('dashSec.alertCount'), value: fmtNum(alertModal.count) }]} />}
        >
          <SecurityEvents eventKey="alert" rangeQuery={query} rule={alertModal.rule} />
        </DetailModal>
      )}
    </SecContext.Provider>
  );
}

function SecRollup({ range }: { range: DashRangeState }) {
  const { data } = useSecData();
  useDashRollup(range, data?.rollup);
  return null;
}

/** The Security answer for the hosting tab's window; one request is shared by all the cards. */
export function useSecData() {
  const { query, nonce } = useWidgetRange();
  const { includeSystem } = useSec();
  const { sigReload } = useSec();
  // A marked signal also reloads the figures (the category dialog's feedback changes what counts).
  return useDashData<SecData>('security', query, includeSystem ? '&include_system=1' : '', nonce * 1000 + sigReload);
}

/** The "include system accounts" switch and the scope line (shown on the Security tab above the cards). */
export function useSecScope() {
  const { includeSystem, setIncludeSystem } = useSec();
  const { data } = useSecData();
  return { includeSystem, setIncludeSystem, excluded: data?.system_events_excluded?.count ?? 0 };
}

/** Category name/description in the selected language (the server writes English names and Turkish descriptions); unknown keys keep the server text. */
export type { SecCategory };
function useCategories(data: SecData | null) {
  const { t } = useI18n();
  const catTxt = (c: SecCategory, f: 'label' | 'desc' | 'note') => {
    const k = `dashSec.cat.${c.key}.${f}`;
    const v = t(k);
    return v === k ? c[f] || '' : v;
  };
  return (data?.categories || []).map((c) => ({ ...c, label: catTxt(c, 'label'), desc: catTxt(c, 'desc'), note: catTxt(c, 'note') }));
}

export function SecKpiWidget() {
  const { t } = useI18n();
  const { data, loading, error, reload } = useSecData();
  const sec = useSec();
  if (!data) return <PendingCard title={t('homeX.layout.w.secKpi')} error={loading ? null : error} onRetry={reload} />;
  const failedLogins = Number(data.failed_logins) || 0;
  return (
    // The first figure counts executions of SQL and data-access events (repeats Guardium merges into one record count separately, system
    // accounts included); the activity overview counts records, so the two can differ.
    <KpiRow className="grid-cols-2 md:grid-cols-3 xl:grid-cols-5 shrink-0" testId="dash-sec-kpi">
      <Kpi label={t('dashSec.statSql')} value={<Num value={data.total_events} />} sub={t('dashSec.statSqlSub')} hint={t('dashSec.statSqlHint')} />
      <Kpi label={t('dashSec.statFailed')} value={<Num value={data.failed_events} />} tone="warning" sub={t('dashSec.statFailedSub')} />
      <Kpi
        label={t('dashSec.failedLogins')}
        value={<Num value={data.failed_logins} />}
        tone="danger"
        sub={t('dashSec.failedLoginsSub')}
        testId="sec-kpi-failed-logins"
        disabled={!failedLogins}
        onClick={failedLogins ? () => sec.openCat({ key: 'failed_logins', label: t('dashSec.failedLogins'), desc: t('dashSec.failedLoginsDesc'), count: failedLogins, basis: 'evidence' }) : undefined}
      />
      <Kpi label={t('dashSec.riskyEvents')} value={<Num value={data.risky_events} />} tone="danger" sub={t('dashSec.statRiskySub')} />
      <Kpi label={t('dashSec.statActors')} value={<Num value={data.actor_count} />} tone="danger" sub={t('dashSec.statActorsSub')} />
    </KpiRow>
  );
}

// Signal counts (new behaviour, threat rule hit) in the window; one request is shared by the cards that ask for it at the same moment.
const signalsInFlight = new Map<string, Promise<Record<string, number> | null>>();
function fetchSignalCounts(url: string): Promise<Record<string, number> | null> {
  let p = signalsInFlight.get(url);
  if (!p) {
    p = fetch(url, { credentials: 'same-origin' })
      .then((r) => (r.ok ? r.json() : null))
      .then((body) => (body?.by_kind as Record<string, number> | undefined) || null)
      .catch(() => null)
      .finally(() => { signalsInFlight.delete(url); });
    signalsInFlight.set(url, p);
  }
  return p;
}

/** Detection categories of the window: the server's plus the two signal categories; those with matches first (most first). */
function useSecCategories(data: SecData | null) {
  const { t } = useI18n();
  const sec = useSec();
  const { query, nonce } = useWidgetRange();
  const cats = useCategories(data);
  // Without the analysis capability or read permission the two signal categories are simply absent.
  const [sigCounts, setSigCounts] = useState<Record<string, number> | null>(null);
  useEffect(() => {
    let cancelled = false;
    fetchSignalCounts(`/api/v1/analysis/signals?summary=1${query}`).then((c) => { if (!cancelled) setSigCounts(c); });
    return () => { cancelled = true; };
  }, [query, nonce, sec.sigReload]);
  const signalCats: SecCategory[] = sigCounts ? [
    { key: 'new_behavior', label: t('dashSec.sig.catNew'), desc: t('dashSec.sig.catNewDesc'), note: t('dashSec.sig.catNewNote'), count: Number(sigCounts.new_template) || 0, basis: 'behavior' },
    { key: 'threat_rule', label: t('dashSec.sig.catRule'), desc: t('dashSec.sig.catRuleDesc'), note: t('dashSec.sig.catRuleNote'), count: Number(sigCounts.rule) || 0, basis: 'pattern' },
  ] : [];
  const allCats = [...cats, ...signalCats];
  return { hitCats: allCats.filter((c) => c.count > 0).sort((a, b) => b.count - a.count), zeroCats: allCats.filter((c) => !c.count) };
}

function BasisBadge({ c }: { c: SecCategory }) {
  const { t } = useI18n();
  return <StatusBadge tone={c.basis === 'pattern' ? 'warn' : c.basis === 'behavior' ? 'info' : 'neutral'} dot={false} label={t(`dashSec.basis.${c.basis}`)} testId="sec-cat-basis" />;
}

/** The categories without matches, behind one row (lists default to what needs attention). */
export function SecZeroCats({ zeroCats }: { zeroCats: SecCategory[] }) {
  const { t } = useI18n();
  const [showZero, setShowZero] = useState(false);
  if (zeroCats.length === 0) return null;
  return (
    <div className="mt-2 border-t border-border pt-2">
      <button type="button" onClick={() => setShowZero((v) => !v)} aria-expanded={showZero} data-testid="sec-cat-zero-toggle"
        className="inline-flex h-7 cursor-pointer items-center gap-1 rounded-md px-1.5 text-xs text-muted hover:bg-surface-2 hover:text-foreground">
        {showZero ? <ChevronDown className="h-3.5 w-3.5" aria-hidden="true" /> : <ChevronRight className="h-3.5 w-3.5" aria-hidden="true" />}
        {t('dashSec.zeroCats', { n: fmtNum(zeroCats.length) })}
      </button>
      {showZero && (
        <ul className="mt-1 grid grid-cols-1 gap-x-6 md:grid-cols-2 wide:grid-cols-2" data-testid="sec-cat-zero">
          {zeroCats.map((c) => (
            <li key={c.key} className="flex h-8 min-w-0 items-center gap-2 border-b border-border text-sm text-muted">
              <span className="min-w-0 flex-1 truncate" title={c.label}>{c.label}</span>
              <BasisBadge c={c} />
              {c.desc && <InfoHint text={c.desc} label={c.label} />}
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}

/** Which Security cards have something to show in the window (null until the data is there): the default view collapses the rest. */
export function useSecHas(): { has: DataFlags; zeroCats: SecCategory[] } {
  const { data } = useSecData();
  const { hitCats, zeroCats } = useSecCategories(data);
  if (!data) return { has: null, zeroCats };
  const { rows } = fillDashSeries(data.hourly_volume || [], data, 'h', { c: 0 }, ['c']);
  return {
    has: {
      secCats: hitCats.length > 0, secActors: (data.threat_actors || []).length > 0, secAlerts: (data.guardium_alerts || []).length > 0,
      secVolume: rows.reduce((a, r) => a + (Number(r.c) || 0), 0) > 0,
    },
    zeroCats,
  };
}

export function SecCatsWidget() {
  const { t } = useI18n();
  const { data, loading, error, reload } = useSecData();
  const sec = useSec();
  const { hitCats, zeroCats } = useSecCategories(data);
  if (!data) return <PendingCard title={t('dashSec.catAnalysisTitle')} error={loading ? null : error} onRetry={reload} testId="dash-sec-categories" />;
  const basisBadge = (c: SecCategory) => <BasisBadge c={c} />;
  const catCols: Column<SecCategory>[] = [
    {
      key: 'label', header: t('dashSec.colCategory'),
      render: (c) => (
        <span className="flex min-w-0 items-center gap-1.5" data-testid="sec-cat-label">
          <span className="truncate font-medium" title={c.label}>{c.label}</span>
          {c.desc && <InfoHint text={c.desc} label={c.label} />}
        </span>
      ),
    },
    { key: 'basis', header: t('dashSec.colKind'), render: basisBadge, className: 'w-px whitespace-nowrap' },
    {
      key: 'count', header: t('dashSec.colMatches'), headerClassName: 'text-right', className: 'w-px whitespace-nowrap text-right tabular-nums font-medium',
      render: (c) => <span title={c.unit === 'hour' ? `${fmtNum(c.count)} ${t('dashSec.unitHour')}` : undefined}>{fmtNum(c.count)}{c.unit === 'hour' && <span className="sr-only"> {t('dashSec.unitHour')}</span>}</span>,
    },
  ];
  return (
    <DashSection title={t('dashSec.catAnalysisTitle')} subtitle={t('dashSec.catAnalysisSubtitle')} fill testId="dash-sec-categories">
      <DataTable dense columns={catCols} rows={hitCats} rowKey={(c) => c.key} onRowClick={sec.openCat} rowLabel={(c) => c.label} rowTestId="sec-cat-row" emptyTitle={t('dashShared.noDataWindow')} />
      <SecZeroCats zeroCats={zeroCats} />
    </DashSection>
  );
}

export function SecActorsWidget() {
  const { t } = useI18n();
  const { data, loading, error, reload } = useSecData();
  const sec = useSec();
  const cats = useCategories(data);
  if (!data) return <PendingCard title={t('dashSec.actorsTitle')} error={loading ? null : error} onRetry={reload} testId="dash-sec-actors" />;
  const labels = Object.fromEntries(cats.map((c) => [c.key, c.label]));
  const catLabel = (k: string) => labels[k] || k;
  const actorName = (u: string) => (u === SERVER_UNKNOWN_ACTOR ? t('dashSec.unknownActor') : u);
  const actorCols: Column<SecActor>[] = [
    { key: 'user', header: t('dashSec.colUser'), render: (a) => <span className="block max-w-[160px] truncate font-mono font-medium" title={actorName(a.user)}>{actorName(a.user)}</span> },
    { key: 'risky', header: t('dashSec.riskyEvents'), headerClassName: 'text-right', className: 'text-right tabular-nums', render: (a) => <Num value={a.risky_events} /> },
    { key: 'failed', header: t('dashSec.failedLogins'), headerClassName: 'text-right', className: 'text-right tabular-nums', render: (a) => <Num value={a.failed_logins} /> },
    {
      // Below 1400 px the category names are left to the actor dialog (category distribution) so the row's chevron stays in view.
      key: 'cats', header: t('dashSec.colCategories'), headerClassName: 'hidden wide:table-cell', className: 'hidden wide:table-cell',
      render: (a) => {
        const names = Object.keys(a.categories || {}).map(catLabel);
        return names.length ? <span className="block max-w-[200px] truncate text-xs text-muted" title={names.join(', ')}>{names.slice(0, 4).join(', ')}</span> : <span className="text-muted">—</span>;
      },
    },
    { key: 'last', header: t('dashSec.lastSeen'), className: 'whitespace-nowrap tabular-nums text-muted text-xs', render: (a) => fmtDashTime(a.last_seen) },
  ];
  return (
    <DashSection title={t('dashSec.actorsTitle')} subtitle={t('dashSec.actorsSubtitle')} fill testId="dash-sec-actors">
      <DataTable
        dense
        stickyHeader
        columns={actorCols}
        rows={(data.threat_actors || []).slice(0, 15)}
        rowKey={(a) => a.user}
        onRowClick={(a) => sec.openActor(a, labels)}
        rowLabel={(a) => actorName(a.user)}
        rowTestId="sec-actor-row"
        emptyTitle={t('dashSec.noActors')}
      />
    </DashSection>
  );
}

export function SecAlertsWidget() {
  const { t } = useI18n();
  const { data, loading, error, reload } = useSecData();
  const sec = useSec();
  if (!data) return <PendingCard title={t('dashSec.alertsTitle')} error={loading ? null : error} onRetry={reload} testId="dash-sec-alerts" />;
  const alertCols: Column<SecAlert>[] = [
    { key: 'rule', header: t('dashSec.ev.rule'), render: (a) => <span className="block max-w-[260px] truncate font-medium" title={a.rule}>{a.rule || '—'}</span> },
    { key: 'policy', header: t('dashSec.ev.policy'), render: (a) => <span className="block max-w-[160px] truncate text-muted" title={a.policy}>{a.policy || '—'}</span> },
    { key: 'severity', header: t('dashSec.ev.severity'), render: (a) => (a.severity ? <StatusBadge tone={statusTone(a.severity)} label={a.severity} /> : '—') },
    { key: 'count', header: t('dashSec.alertCount'), headerClassName: 'text-right', className: 'text-right tabular-nums font-medium', render: (a) => <Num value={a.count} /> },
    { key: 'users', header: t('dashSec.alertUsers'), headerClassName: 'text-right', className: 'text-right tabular-nums', render: (a) => <Num value={a.users} /> },
    { key: 'last', header: t('dashSec.lastSeen'), className: 'whitespace-nowrap tabular-nums text-muted text-xs', render: (a) => fmtDashTime(a.last_seen) },
  ];
  return (
    <DashSection title={t('dashSec.alertsTitle')} subtitle={t('dashSec.alertsSubtitle', { n: fmtNum(data.guardium_info_records) })} fill testId="dash-sec-alerts">
      <DataTable
        dense
        stickyHeader
        columns={alertCols}
        rows={data.guardium_alerts || []}
        rowKey={(a, i) => `${a.rule}-${i}`}
        onRowClick={sec.openAlert}
        rowLabel={(a) => a.rule}
        rowTestId="sec-alert-row"
        emptyTitle={t('dashSec.noAlerts')}
      />
    </DashSection>
  );
}

export function SecVolumeWidget() {
  const { t } = useI18n();
  const { data, loading, error, reload } = useSecData();
  if (!data) return <PendingCard title={t('dashSec.volumeTitle')} error={loading ? null : error} onRetry={reload} />;
  // Hourly volume; empty hours of the window are zero (the server returns only hours with events). Long windows are bucketed so the chart
  // never draws tens of thousands of points.
  const { rows: hourly, stepMs: volStep } = fillDashSeries(data.hourly_volume || [], data, 'h', { c: 0 }, ['c']);
  const total = hourly.reduce((a, r) => a + (Number(r.c) || 0), 0);
  return (
    <DashSection title={t('dashSec.volumeTitle')} subtitle={t('dashSec.volumeSubtitle')} fill>
      {total === 0 ? <ChartEmpty height={200} /> : (
      <FitChart height={200}>
        <ResponsiveContainer width="100%" height="100%">
          <AreaChart data={hourly} margin={{ top: 8, right: 8, left: 0, bottom: 0 }}>
            <CartesianGrid {...gridProps} />
            <XAxis dataKey="h" {...xAxisProps} tickFormatter={(v: string) => fmtSeriesTick(v, volStep)} />
            <YAxis {...yAxisProps} width="auto" tickFormatter={(v: number) => fmtCount(Number(v))} />
            <RTooltip
              {...DASH_TOOLTIP}
              cursor={LINE_CURSOR}
              labelFormatter={(v: unknown) => fmtSeriesTick(String(v), volStep)}
              formatter={(v: unknown) => [fmtNum(Number(v)), t('dashShared.events')]}
            />
            <Area type="monotone" dataKey="c" stroke="var(--chart-1)" {...LINE} fill="var(--chart-1)" fillOpacity={AREA_FILL_OPACITY} dot={false} activeDot={activeDot('var(--chart-1)')} isAnimationActive={false} />
          </AreaChart>
        </ResponsiveContainer>
      </FitChart>
      )}
    </DashSection>
  );
}
