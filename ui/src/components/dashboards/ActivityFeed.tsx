// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Data side of the Activity summary widgets: the types of the three analytics answers, the derived figures every card draws from
// (useActivityDerived), the context the cards read, and the feed that lets the cards sit on another Dashboards tab (own requests for the
// window of that tab).

import { postureConsistent, safePct } from '@/components/dashboards/safePct';
import React, { createContext, useContext, useEffect, useMemo, useRef, useState } from 'react';
import { fetchWithRetry } from '@/lib/api';
import { useI18n } from '@/i18n';
import { fmtDecimal } from '@/lib/format';
import { fillTimeBuckets, floorTo } from '@/lib/series';
import { parseServerDate, useTimeZone } from '@/lib/timezone';
import { sameYearInZone } from '@/lib/zonedInput';
import DimensionDetailModal, { type DimensionType } from '@/components/DimensionDetailModal';
import type { ActivityCtx, TopCount } from '@/components/dashboards/ActivityWidgets';

export interface HeatmapData {
  timestamp: string;
  log_source: string;
  kind?: 'live' | 'archive'; // from the source prefix (restore:/backfill: archive, anything else live)
  count: number;
}

// total_queries_* counts DB_SQL events only; the top_* lists count every event type and never exceed total_events_*.
export interface DashboardOverview {
  total_queries_all_time: number;
  total_queries_window: number;
  total_events_all_time?: number;
  total_events_window?: number;
  live_events_window?: number;
  archive_events_window?: number;
  window_hours: number;
  earliest_log_time?: string;
  latest_log_time?: string;
  active_dbs_count: number;
  active_users_count: number;
  active_sources_count: number;
  top_devices: TopCount[];
  top_users: TopCount[];
  top_dbs: TopCount[];
  top_clients: TopCount[];
  // Windows longer than 24 h: event total and list counts come from a HyperLogLog summary (approximate); the server says so.
  approximate?: boolean;
  approx_rel_error?: number;
}

// /api/v1/analytics/home-posture: security posture and SQL command breakdown of the selected window (from pre-aggregated tables).
export interface HomePosture {
  window_hours: number;
  sql_events: number;
  normal: number;
  watched: number;
  critical: number;
  policy_alerts: number;
  status: 'critical' | 'watch' | 'balanced';
  classes: { class: string; count: number }[];
  rollup_ready: boolean;
  /** The server corrected inconsistent parts of the payload. */
  clamped?: boolean;
}

const KNOWN_CLASSES = new Set(['SELECT', 'DML', 'DDL', 'DCL', 'TCL', 'EXEC', 'SESSION', 'PROC', 'ADMIN', 'OTHER', 'NONE']);

/** The largest RELATIVE window (the 1y preset); the server caps relative `hours` requests here. A custom range (from/to) has no limit. */
export const HOME_MAX_HOURS = 8760;
/** Hours from a start until an end (default now), rounded up, at least 1. Not capped: a custom range may be older and longer than one year. */
export const hoursSince = (fromMs: number, nowMs = Date.now()) => Math.max(1, Math.ceil((nowMs - fromMs) / 3_600_000));

export interface DerivedInput {
  heatmap: HeatmapData[];
  overview: DashboardOverview | null;
  posture: HomePosture | null;
  /** Window length in hours. */
  winHours: number;
  isCustom: boolean;
  customFromMs: number | null;
  customToMs: number | null;
  lastUpdated: Date | null;
  openDimension: (d: DimensionType, search?: string) => void;
}

/** The figures the cards draw (everything of ActivityCtx except the loading state, the window and the refresh counter). */
export function useActivityDerived(i: DerivedInput): Omit<ActivityCtx, 'isRangeLoading' | 'timeRange' | 'dashQuery' | 'refreshNonce'> {
  const { formatDateTime, timeZone } = useTimeZone();
  const { t } = useI18n();
  const { heatmap, overview, posture, winHours, isCustom, customFromMs, customToMs, lastUpdated, openDimension } = i;

  // Per bucket, live and archive-restored events are two stacked series, oldest first. The server returns only buckets with events;
  // empty buckets of the window are filled with 0 so the axis is continuous and quiet periods are visible.
  const chartData = useMemo(() => {
    // 24 h: 5-minute buckets, 7/30 days: hourly, 1 year: daily (about 365 points).
    const stepMs = winHours <= 24 ? 5 * 60_000 : winHours > 24 * 60 ? 86_400_000 : 3_600_000;
    const sums = new Map<number, { live: number; archive: number }>();
    heatmap.forEach(d => {
      const ts = parseServerDate(d.timestamp).getTime();
      if (Number.isNaN(ts)) return;
      const b = floorTo(ts, stepMs);
      const cur = sums.get(b) ?? { live: 0, archive: 0 };
      if (d.kind === 'archive') cur.archive += Number(d.count || 0);
      else cur.live += Number(d.count || 0);
      sums.set(b, cur);
    });
    const end = isCustom && customToMs ? customToMs : (lastUpdated ?? new Date()).getTime();
    const windowMs = winHours * 3_600_000;
    const filled = fillTimeBuckets([...sums.entries()], {
      stepMs,
      from: windowMs ? end - windowMs : null,
      to: windowMs ? end : null,
      time: ([b]) => b,
      blank: (b) => [b, { live: 0, archive: 0 }] as [number, { live: number; archive: number }],
    });
    return filled.map(([ts, v]) => ({
      ts,
      live: v.live,
      archive: v.archive,
      // A window longer than one year draws daily points that can repeat the same day of another year: the axis label carries the year, no clock.
      timeLabel: formatDateTime(new Date(ts), winHours > HOME_MAX_HOURS ? { time: 'none' } : { year: false }),
      fullDate: formatDateTime(new Date(ts)),
    }));
  }, [heatmap, winHours, isCustom, formatDateTime, lastUpdated, customToMs]);
  const chartTotal = chartData.reduce((a, d) => a + d.live + d.archive, 0);

  // Chart header facts: the window itself (back from now, in the configured time zone) and, separately, the time of the last event, so
  // a gap between the two is visible when events arrive late (e.g. a Guardium archive the next day). An empty window has no last event
  // (the server sends the zero time).
  const chartMeta = useMemo(() => {
    const real = (v?: string | null): v is string => !!v && new Date(v).getTime() > Date.UTC(2000, 0, 1);
    // The window header shows the year when the window is longer than one year or does not end in the current year.
    const fmt = (v: Date) => formatDateTime(v, { year: winHours > HOME_MAX_HOURS || !sameYearInZone(v, Date.now(), timeZone) });
    const last = overview?.latest_log_time;
    const end = isCustom && customToMs ? new Date(customToMs) : lastUpdated ?? new Date();
    const start = isCustom && customFromMs ? new Date(customFromMs) : new Date(end.getTime() - winHours * 3600_000);
    // The server may round the last event to its bucket end; never show it ahead of the window end.
    const lastEv = real(last) ? new Date(Math.min(parseServerDate(last).getTime(), end.getTime())) : null;
    return { range: `${fmt(start)} – ${fmt(end)}`, last: lastEv ? fmt(lastEv) : '' };
  }, [overview, winHours, isCustom, formatDateTime, lastUpdated, customFromMs, customToMs, timeZone]);

  // SQL command breakdown: DB_SQL events of the window by the server's command classes (pre-aggregated).
  const queryCategoryData = useMemo(() => {
    const classes = posture?.classes ?? [];
    const sum = classes.reduce((a, c) => a + c.count, 0) || 1;
    return classes.map((c) => ({
      key: c.class,
      label: KNOWN_CLASSES.has(c.class) ? t(`homeX.cls.${c.class}`) : c.class,
      count: c.count,
      pct: Math.round(safePct(c.count, sum) ?? 0),
    }));
  }, [posture, t]);

  // Security posture: SQL events of the window; critical/watched = flagged by the Security dashboard's detectors (computed by the server).
  const securityPosture = useMemo(() => {
    const total = posture?.sql_events ?? 0;
    // Inconsistent numbers (server `clamped`, a part above the total, parts not adding up) show no ratio and no bar, never a share outside 0..100 %.
    // No payload yet (loading, no data) is not an inconsistency: the card shows its plain dash without the hint.
    const consistent = posture ? postureConsistent(posture) : true;
    const pct = (n: number) => (consistent ? safePct(n, total) ?? 0 : 0);
    const status = posture?.status ?? 'balanced';
    return {
      statusText: status === 'critical' ? t('homeX.postureCritical') : status === 'watch' ? t('homeX.postureWatch') : t('homeX.postureBalanced'),
      tone: (status === 'critical' ? 'danger' : status === 'watch' ? 'warning' : 'success') as 'danger' | 'warning' | 'success',
      consistent,
      safeRatio: consistent && total > 0 ? pct(posture?.normal ?? 0) : null,
      normalPct: pct(posture?.normal ?? 0),
      watchedPct: pct(posture?.watched ?? 0),
      criticalPct: pct(posture?.critical ?? 0),
      normal: posture?.normal ?? 0,
      watched: posture?.watched ?? 0,
      critical: posture?.critical ?? 0,
      total,
    };
  }, [posture, t]);

  const heatmapTotal = heatmap.reduce((acc, curr) => acc + curr.count, 0);
  const archiveInChart = chartData.some((d) => d.archive > 0);
  // Schema and permission changes (DDL + DCL) get their own line.
  const schemaChangeCount = (posture?.classes ?? []).filter((c) => c.class === 'DDL' || c.class === 'DCL').reduce((a, c) => a + c.count, 0);
  // Event total; older servers without it fall back to the SQL count.
  const eventsWindow = overview?.total_events_window ?? overview?.total_queries_window ?? heatmapTotal;
  const sqlWindow = overview?.total_queries_window ?? 0;
  // Approximate numbers (windows over 24 h): "approx." prefix and an (i) note. SQL queries and distinct counts are exact.
  const approxHint = overview?.approximate
    ? t('homeX.approxHint', { pct: fmtDecimal((overview.approx_rel_error ?? 0.005) * 100, 1) })
    : undefined;
  // Dimension counts of the KPI row; a click opens the full list of that dimension.
  const dimensionCounts: { key: DimensionType; label: string; value?: number }[] = [
    { key: 'dbs', label: t('dashboard.activeDBs'), value: overview?.active_dbs_count },
    { key: 'users', label: t('dashboard.activeUsers'), value: overview?.active_users_count },
    { key: 'sources', label: t('dashboard.activeSources'), value: overview?.active_sources_count },
  ];
  // KPI sparkline: total series of the volume chart, reduced to at most 48 points.
  const sparkValues = useMemo(() => {
    const vals = chartData.map((d) => d.live + d.archive);
    if (vals.length <= 48) return vals;
    const size = Math.ceil(vals.length / 48);
    const out: number[] = [];
    for (let i = 0; i < vals.length; i += size) out.push(vals.slice(i, i + size).reduce((a, b) => a + b, 0));
    return out;
  }, [chartData]);

  return {
    timeZone, overview, posture, chartData, chartTotal, chartMeta, archiveInChart, queryCategoryData, securityPosture,
    schemaChangeCount, eventsWindow, sqlWindow, approxHint, sparkValues, dimensionCounts, openDimension,
  };
}

const ActivityCtxContext = createContext<ActivityCtx | null>(null);
/** Provides the figures the Activity summary cards draw (the tab itself, or the feed below on another tab). */
export const ActivityCtxProvider = ActivityCtxContext.Provider;
export const useActivityCtx = () => useContext(ActivityCtxContext);

/** The window of a dashboard suffix ("&hours=24" or "&from=..&to=..") as hours and, for a custom range, its start and end. */
export function windowFromDashQuery(query: string, now = Date.now()): { winHours: number; isCustom: boolean; fromMs: number | null; toMs: number | null } {
  const p = new URLSearchParams(query.replace(/^&/, ''));
  const from = p.get('from') ? new Date(p.get('from') as string).getTime() : NaN;
  if (!Number.isNaN(from)) {
    const to = p.get('to') ? new Date(p.get('to') as string).getTime() : NaN;
    const toMs = Number.isNaN(to) ? null : to;
    return { winHours: hoursSince(from, toMs ?? now), isCustom: true, fromMs: from, toMs };
  }
  const h = Number(p.get('hours'));
  return { winHours: Number.isFinite(h) && h > 0 ? Math.min(h, HOME_MAX_HOURS) : 24, isCustom: false, fromMs: null, toMs: null };
}

const PRESET: Record<number, '24h' | '7d' | '30d' | '1y'> = { 24: '24h', 168: '7d', 720: '30d', 8760: '1y' };

/**
 * Lets the Activity summary cards run on another Dashboards tab: asks the three analytics endpoints once for that tab's window (reloads when
 * the window changes or the header refresh is pressed) and provides the figures to every card below. Mounted only while such a card is shown.
 */
export function ActivityFeed({ query, nonce, children }: { query: string; nonce: number; children: React.ReactNode }) {
  const w = useMemo(() => windowFromDashQuery(query), [query]);
  const [heatmap, setHeatmap] = useState<HeatmapData[]>([]);
  const [overview, setOverview] = useState<DashboardOverview | null>(null);
  const [posture, setPosture] = useState<HomePosture | null>(null);
  const [loading, setLoading] = useState(true);
  const [lastUpdated, setLastUpdated] = useState<Date | null>(null);
  const [dim, setDim] = useState<{ d: DimensionType; search: string } | null>(null);
  const seq = useRef(0);
  useEffect(() => {
    const my = ++seq.current;
    setLoading(true);
    const qs = w.isCustom && w.fromMs
      ? `hours=${w.winHours}&from=${encodeURIComponent(new Date(w.fromMs).toISOString())}${w.toMs ? `&to=${encodeURIComponent(new Date(w.toMs).toISOString())}` : ''}`
      : `hours=${w.winHours}`;
    Promise.all([
      fetchWithRetry(`/api/v1/analytics/heatmap?${qs}`, { bypassCache: true }).catch(() => null),
      fetchWithRetry<DashboardOverview>(`/api/v1/analytics/overview?${qs}`, { bypassCache: true }).catch(() => null),
      fetchWithRetry<HomePosture>(`/api/v1/analytics/home-posture?${qs}`, { bypassCache: true }).catch(() => null),
    ]).then(([h, o, p]) => {
      if (my !== seq.current) return;
      if (h?.ok && Array.isArray(h.data)) setHeatmap(h.data);
      if (o?.ok && o.data) setOverview(o.data);
      if (p?.ok && p.data) setPosture(p.data);
      setLastUpdated(new Date());
    }).finally(() => { if (my === seq.current) setLoading(false); });
    const ref = seq;
    return () => { ref.current++; };
  }, [w, nonce]);
  const derived = useActivityDerived({
    heatmap, overview, posture, winHours: w.winHours, isCustom: w.isCustom, customFromMs: w.fromMs, customToMs: w.toMs, lastUpdated,
    openDimension: (d, search = '') => setDim({ d, search }),
  });
  const ctx: ActivityCtx = { ...derived, isRangeLoading: loading, timeRange: w.isCustom ? 'custom' : PRESET[w.winHours] ?? 'custom', dashQuery: query, refreshNonce: nonce };
  return (
    <ActivityCtxProvider value={ctx}>
      {children}
      <DimensionDetailModal
        open={dim !== null}
        onClose={() => setDim(null)}
        dimension={dim?.d ?? null}
        timeRange={w.isCustom ? 'custom' : PRESET[w.winHours] ?? 'custom'}
        hours={w.winHours}
        from={w.fromMs ? new Date(w.fromMs).toISOString() : undefined}
        to={w.toMs ? new Date(w.toMs).toISOString() : undefined}
        initialSearch={dim?.search ?? ''}
      />
    </ActivityCtxProvider>
  );
}
