// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useState, useEffect, useCallback, useMemo, useRef } from 'react';
import { useModalFocus } from '@/components/ui/useModalFocus';
import { ChevronRight, X } from 'lucide-react';
import { PageRefresh } from '@/components/shell/PageRefresh';
import { TimeRangePicker, type TimeRangeOption } from '@/components/shell/TimeRangePicker';
import EmptyState from '@/components/ui/EmptyState';
import RowActions, { type RowAction } from '@/components/ui/RowActions';
import { getCachedWithMeta, setCached } from '@/lib/cache';
import { apiMessageText, localizeApiBody } from '@/lib/apiError';
import { useI18n } from '@/i18n';
import { fmtNum, fmtDateTime, fmtDay } from '@/lib/format';
import Num from '@/components/ui/Num';
import { formatShape, formatZoned, useTimeZone } from '@/lib/timezone';
import { dashRangeQuery } from '@/lib/zonedInput';
import { loadTabsRange, saveTabsRange, type TabsRange } from '@/lib/dashRangeStore';
import { Skeleton } from '@/components/ui/Skeleton';
import InfoHint from '@/components/ui/InfoHint';
export { KpiRow } from '@/components/ui/Kpi';
import { fillTimeBuckets, parseUtcStamp, pickSeriesStep, sumIntoBuckets, utcDayStamp, utcHourStamp } from '@/lib/series';

// Building blocks shared by the dashboard tabs (security, performance, access and activity, inspection, slow queries).

// Design language: at most three categorical colours per chart in a fixed order, the rest neutral; a single series uses the accent.
export const CHART_COLORS = [
  'var(--chart-1)', 'var(--chart-2)', 'var(--chart-3)',
  'color-mix(in srgb, var(--muted-foreground) 70%, transparent)', 'color-mix(in srgb, var(--muted-foreground) 50%, transparent)',
  'color-mix(in srgb, var(--muted-foreground) 35%, transparent)', 'color-mix(in srgb, var(--muted-foreground) 25%, transparent)',
];

type DashWindow = '24' | '168' | '720' | '8760' | 'custom';

// Window values go to the API as hours and are shown with the shared time-range picker's words. The largest preset is one year:
// an unbounded "all time" scan is too expensive on large archives, so anything older goes through "Custom".
const DASH_WINDOWS: readonly TimeRangeOption<DashWindow>[] = [['24', '24h'], ['168', '7d'], ['720', '30d'], ['8760', '1y'], ['custom', 'custom']];

export { fmtNum, fmtCount, fmtMs } from '@/lib/format';

// The dashboard API returns UTC times without a zone suffix ("2026-10-23 04:27:46"); they are shown in the zone chosen in Settings.
/** Event time: date + time with seconds ("5 Dec 2026 14:05:09"); "-" when empty. */
export const fmtDashTime = (v?: string | null): string => (v ? formatShape(v, { time: 'second' }) : '—');
/** Hourly axis tick: day, month, hour and minute ("5 Dec 14:00"). */
const fmtHourTick = (v?: string | null): string => (v ? formatShape(v, { year: false }) : '');
/** Daily axis tick for a "YYYY-MM-DD" bucket ("5 Dec 2026"); the server already grouped by the display zone, so no shift here. */
export function fmtDayTick(v?: string | null): string {
  if (!v) return '';
  return fmtDay(v.slice(0, 10));
}

const HOUR_MS = 3_600_000;
const DAY_MS = 24 * HOUR_MS;

/** Window bounds from the API response (RFC 3339, `to` exclusive). */
interface DashWindowBounds {
  from?: string;
  to?: string;
}

/**
 * Hourly rows bucketed to the window: long windows (one year, long custom ranges) are summed into 6-hour/day/week/30-day buckets so
 * a chart never draws more than ~400 points. `stepMs` drives the axis format (fmtSeriesTick).
 */
export function fillDashSeries<T extends Record<string, unknown>>(rows: T[] | undefined, win: DashWindowBounds | undefined, key: keyof T & string,
  zeros: Partial<T>, sumKeys: readonly (keyof T & string)[]): { rows: T[]; stepMs: number } {
  const data = rows || [];
  const time = (r: T) => parseUtcStamp(String(r[key] ?? ''));
  let from = parseUtcStamp(win?.from);
  let to = parseUtcStamp(win?.to);
  const times = data.map(time).filter(Number.isFinite);
  if (times.length) {
    const lo = Math.min(...times);
    const hi = Math.max(...times) + HOUR_MS;
    // The bucket size follows the span the data covers, not only the requested window.
    if (!Number.isFinite(from) || from < lo) from = lo;
    if (!Number.isFinite(to) || to < hi) to = hi;
  }
  const stepMs = Number.isFinite(from) && Number.isFinite(to) ? pickSeriesStep(to - from) : HOUR_MS;
  const src = stepMs === HOUR_MS ? data : sumIntoBuckets(data, stepMs, time, key, utcHourStamp, sumKeys);
  const out = fillTimeBuckets(src, {
    stepMs,
    from: Number.isFinite(from) ? from : null,
    to: Number.isFinite(to) ? to : null,
    time,
    blank: (b) => ({ ...zeros, [key]: utcHourStamp(b) }) as T,
  });
  return { rows: out, stepMs };
}

/** Axis tick of a bucketed series: date + time below one day, full date from one day up (same date style as event times). */
export function fmtSeriesTick(v: string | null | undefined, stepMs: number): string {
  if (!v) return '';
  if (stepMs < DAY_MS) return fmtHourTick(v);
  return formatShape(v, { time: 'none' });
}

/** Daily series in display-zone day buckets; empty days of the window are filled with zero rows. */
export function fillDashDaily<T extends Record<string, unknown>>(rows: T[] | undefined, win: DashWindowBounds | undefined, key: keyof T & string, zeros: Partial<T>): T[] {
  const zoneDay = (ms: number) => (Number.isFinite(ms) ? formatZoned(ms, { year: 'numeric', month: '2-digit', day: '2-digit' }, 'en-CA') : '');
  const fromMs = parseUtcStamp(win?.from);
  const toMs = parseUtcStamp(win?.to);
  return fillTimeBuckets(rows || [], {
    stepMs: DAY_MS,
    from: parseUtcStamp(zoneDay(fromMs)),
    to: Number.isFinite(toMs) ? parseUtcStamp(zoneDay(toMs - 1)) + DAY_MS : null,
    time: (r) => parseUtcStamp(String(r[key] ?? '').slice(0, 10)),
    blank: (b) => ({ ...zeros, [key]: utcDayStamp(b) }) as T,
  });
}

/** Empty state in place of a chart: an empty 0..4 axis would read as "zero", which is not the same as "no data". */
export function ChartEmpty({ height, text }: { height: number; text?: string }) {
  const { t } = useI18n();
  return (
    <div style={{ '--fit-h': `${height}px` } as React.CSSProperties} className="h-[var(--fit-h)] fit:h-auto fit:flex-1 fit:min-h-[80px] flex items-center justify-center">
      <EmptyState size="sm" title={text ?? t('dashShared.noDataWindow')} />
    </div>
  );
}

/** Small empty state in place of a list or table; same look as ChartEmpty without a fixed height. */
export function DashEmpty({ text, className = '' }: { text?: string; className?: string }) {
  const { t } = useI18n();
  return <EmptyState size="sm" title={text ?? t('dashShared.noDataWindow')} className={className} />;
}

/**
 * Recharts tooltip style from theme variables. Recharts colours each item with its series colour; bars painted per Cell have no series
 * colour, so the text colour is set explicitly or it stays black in the dark theme. Usage: <RTooltip {...DASH_TOOLTIP} />
 */
export const DASH_TOOLTIP = {
  contentStyle: { background: 'var(--surface)', border: '1px solid var(--border-strong)', borderRadius: 6, fontSize: 13, color: 'var(--foreground)', boxShadow: 'none', padding: '8px 10px' },
  itemStyle: { color: 'var(--foreground)' },
  labelStyle: { color: 'var(--muted-foreground)', fontWeight: 400, marginBottom: 4 },
};
/** Hover band of bar charts (the Recharts default light grey glares in the dark theme). */
export const DASH_BAR_CURSOR = { fill: 'var(--foreground)', fillOpacity: 0.04 };

// Fixed labels the dashboard API writes in Turkish (class names, "other", "none"); they are shown in the selected language and unknown
// values pass through unchanged.
const SERVER_LABEL_KEY: Record<string, string> = {
  'Diğer': 'other', '(yok)': 'none', 'Bilinmeyen': 'unknown', '(bilinmeyen)': 'unknown', 'Unknown': 'unknown', 'Diğer / Native': 'otherNative',
  'DQL (Sorgu/Okuma)': 'dql', 'DML (Veri Yazma)': 'dml', 'DDL (Şema)': 'ddl', 'DCL (Yetki)': 'dcl', 'TCL (İşlem)': 'tcl',
  'EXEC (Yordam)': 'exec', 'SESSION (Oturum/Ortam)': 'session', 'PROC (Akış/Blok)': 'proc', 'ADMIN (Yönetim/İzleme)': 'admin',
  'Erişim (komut metni yok)': 'noStatement', 'Oturum Bağlantısı': 'sessionConnect', 'Hata / İstisna': 'exception', 'Politika İhlali': 'policyViolation',
};
export function dashLabel(name: string | null | undefined, t: (k: string) => string): string {
  if (name === undefined || name === null || name === '') return '—';
  const k = SERVER_LABEL_KEY[name];
  return k ? t(`dashShared.lbl.${k}`) : name;
}

/** Donut legend: long names wrap instead of being cut; with `onItem` each entry opens the slice's menu (click and right-click). */
export function PieLegend({ items, onItem }: { items: { name: string; fill: string }[]; onItem?: (index: number, e: React.MouseEvent) => void }) {
  if (!items.length) return null;
  return (
    <ul className="mt-3 fit:mt-0 flex flex-wrap gap-x-4 gap-y-1 text-xs text-muted">
      {items.map((it, i) => (
        <li key={i} className="flex items-start gap-1.5 min-w-0 max-w-full">
          <span className="mt-1 h-2 w-2 shrink-0 rounded-[2px]" style={{ backgroundColor: it.fill }} />
          {onItem ? (
            <button type="button" className="min-w-0 break-words hover:text-foreground hover:underline cursor-pointer text-left" title={it.name}
              onClick={(e) => onItem(i, e)} onContextMenu={(e) => { e.preventDefault(); onItem(i, e); }}>{it.name}</button>
          ) : (
            <span className="min-w-0 break-words" title={it.name}>{it.name}</span>
          )}
        </li>
      ))}
    </ul>
  );
}

interface DashRollup {
  ready: boolean;
  as_of: string;
}

/** Fields every dashboard API response carries. */
export interface DashBase {
  from?: string;
  to?: string;
  rollup?: DashRollup;
  partial?: boolean;
}

// Shared window state of the page: a preset (24h/7d/30d/1y) or a custom range; default last 24 hours. The header refresh icon and the
// "data as of" note run through it too: refresh() bumps the nonce so the open tab reloads past the cache, and a tab reports its
// pre-aggregation state with setRollup.
export interface DashRangeState {
  win: DashWindow;
  setWin: (w: DashWindow) => void;
  from: string; // datetime-local value
  to: string;
  setFrom: (v: string) => void;
  setTo: (v: string) => void;
  query: string; // API suffix: &hours=.. or &from=..&to=..
  /** Manual refresh counter: every refresh() adds one. */
  nonce: number;
  refresh: () => void;
  /** Pre-aggregation state of the open tab (shown in the header); null when the tab reports none. */
  rollup: DashRollup | null;
  setRollup: (r: DashRollup | null) => void;
}

export function useDashRange(defaultWin: DashWindow = '24'): DashRangeState {
  const [win, setWinState] = useState<DashWindow>(defaultWin);
  const [from, setFromState] = useState('');
  const [to, setToState] = useState('');
  const [nonce, setNonce] = useState(0);
  const [rollup, setRollup] = useState<DashRollup | null>(null);
  const refresh = useCallback(() => setNonce((n) => n + 1), []);
  const { timeZone } = useTimeZone();
  // The chosen range is kept for the browser session (lib/dashRangeStore.ts): it is restored after mount (the first render must match the server) and
  // written by the setters, never by an effect, so the default of a first render cannot overwrite it.
  const cur = useRef<TabsRange>({ win: defaultWin, from: '', to: '' });
  useEffect(() => {
    const saved = loadTabsRange();
    if (!saved) return;
    cur.current = saved;
    setWinState(saved.win);
    setFromState(saved.from);
    setToState(saved.to);
  }, []);
  const setWin = useCallback((w: DashWindow) => { cur.current = { ...cur.current, win: w }; setWinState(w); saveTabsRange(cur.current); }, []);
  const setFrom = useCallback((v: string) => { cur.current = { ...cur.current, from: v }; setFromState(v); saveTabsRange(cur.current); }, []);
  const setTo = useCallback((v: string) => { cur.current = { ...cur.current, to: v }; setToState(v); saveTabsRange(cur.current); }, []);
  // The query changes only with the window, range or zone: an empty end is not turned into "now" on every render (the server treats an
  // empty `to` as now), otherwise each render would build a new query, reload the tabs and close the mind map.
  const query = useMemo(() => dashRangeQuery(win, from, to, timeZone), [win, from, to, timeZone]);
  return { win, setWin, from, to, setFrom, setTo, query, nonce, refresh, rollup, setRollup };
}

/** Reports the tab's pre-aggregation state to the page header; cleared when the tab unmounts. */
export function useDashRollup(range: DashRangeState, rollup?: DashRollup | null) {
  const { setRollup } = range;
  const ready = rollup?.ready;
  const asOf = rollup?.as_of;
  useEffect(() => {
    setRollup(ready === undefined ? null : { ready, as_of: asOf || '' });
  }, [setRollup, ready, asOf]);
  useEffect(() => () => setRollup(null), [setRollup]);
}

/** Runs fn when the manual refresh counter changes (not on the first value). */
export function useOnRefresh(nonce: number, fn: () => void) {
  const seen = useRef(nonce);
  const fnRef = useRef(fn);
  fnRef.current = fn;
  useEffect(() => {
    if (nonce === seen.current) return;
    seen.current = nonce;
    fnRef.current();
  }, [nonce]);
}

// Requests in flight by URL: several cards of one tab (or of a card moved to another tab) ask for the same dashboard answer at the same
// moment; they share one request instead of sending one each.
const dashInFlight = new Map<string, Promise<{ ok: boolean; data: unknown }>>();
function dashFetchJson<T>(url: string): Promise<{ ok: boolean; data: T }> {
  let p = dashInFlight.get(url);
  if (!p) {
    p = fetch(url)
      .then(async (res) => ({ ok: res.ok, data: (await res.json().catch(() => ({}))) as unknown }))
      .finally(() => { dashInFlight.delete(url); });
    dashInFlight.set(url, p);
  }
  return p as Promise<{ ok: boolean; data: T }>;
}

// A complete answer is reused for a minute; after that it is still shown first (for up to a day) while the current one is read.
const DASH_FRESH_MS = 60_000;
const DASH_LAST_KNOWN_MAX_MS = 24 * 3_600_000;

/** Loads one dashboard tab. rangeQuery: useDashRange().query; nonce: useDashRange().nonce (header refresh icon). */
export function useDashData<T extends DashBase>(dashType: 'security' | 'optimization' | 'audit', rangeQuery: string, extraQuery = '', nonce = 0) {
  const { t } = useI18n();
  const [data, setData] = useState<T | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  // Request id: a late answer for an older window never overwrites the newer one.
  const seq = useRef(0);

  const load = useCallback((force = false) => {
    const url = `/api/v1/analytics/dash?type=${dashType}${rangeQuery}${extraQuery}`;
    const key = `qs_dash:${dashType}:${rangeQuery}${extraQuery}`;
    const my = ++seq.current; // a cache hit also invalidates an older request still in flight
    setLoading(true);
    setError(null);
    if (!force) {
      const known = getCachedWithMeta<T>(key, DASH_LAST_KNOWN_MAX_MS);
      if (known.data && !known.isStale) {
        // The last answer of this tab is drawn at once. Up to a minute old it is the answer; older, it stays on screen (the header shows
        // the time its figures were computed, rollup.as_of) while the read below fetches the current one, so the cards are not blanked.
        setData(localizeApiBody(known.data));
        setLoading(false);
        if (known.ageMs <= DASH_FRESH_MS) return;
      }
    }
    dashFetchJson<T>(url)
      .then((res) => {
        const d = res.data;
        // The raw body is cached; the language of messages is picked when reading it.
        if (!res.ok) throw new Error(apiMessageText(d) || t('dashShared.dataError'));
        // Cache briefly only a complete, pre-aggregated answer; a partial or still-building one must be fetched again.
        if (d?.rollup?.ready && !d?.partial) setCached(key, d, DASH_FRESH_MS);
        if (my === seq.current) setData(localizeApiBody(d));
      })
      .catch((e: Error) => { if (my === seq.current) setError(e.message); })
      .finally(() => { if (my === seq.current) setLoading(false); });
  }, [dashType, rangeQuery, extraQuery, t]);

  useEffect(() => {
    load();
    const seqRef = seq;
    return () => { seqRef.current++; };
  }, [load]);

  // While the pre-aggregation is still being built (first start), poll.
  useEffect(() => {
    if (data?.rollup && !data.rollup.ready) {
      const id = setTimeout(() => load(true), 8000);
      return () => clearTimeout(id);
    }
  }, [data, load]);

  useOnRefresh(nonce, () => load(true));

  return { data, loading, error, reload: () => load(true) };
}

export function DashWindowPicker({ range }: { range: DashRangeState }) {
  const { t } = useI18n();
  const { timeZone } = useTimeZone();
  return (
    <div className="flex items-center gap-2 flex-wrap">
      {range.win === 'custom' && (
        <div className="flex items-center gap-1 text-xs text-muted" title={t('dashShared.zoneHint', { zone: timeZone })}>
          <input type="datetime-local" value={range.from} onChange={e => range.setFrom(e.target.value)}
            aria-label={t('dashShared.customFrom')}
            className="h-8 bg-background border border-border-strong rounded-md px-1.5 text-foreground" />
          <span>–</span>
          <input type="datetime-local" value={range.to} onChange={e => range.setTo(e.target.value)}
            aria-label={t('dashShared.customTo')}
            className="h-8 bg-background border border-border-strong rounded-md px-1.5 text-foreground" />
        </div>
      )}
      <TimeRangePicker options={DASH_WINDOWS} value={range.win} onChange={range.setWin} />
    </div>
  );
}

/** Pre-aggregation note: up to which moment the data is processed, or that it is still being built. */
function DashRollupNote({ rollup }: { rollup?: DashRollup | null }) {
  const { t } = useI18n();
  if (!rollup) return null;
  if (!rollup.ready) {
    return (
      <p className="text-xs text-warning flex items-center gap-1.5">
        {t('dashShared.rollupBuilding')}
      </p>
    );
  }
  return <p className="text-xs text-muted tabular-nums">{t('dashShared.rollupAsOf', { t: fmtDateTime(rollup.as_of) })}</p>;
}

/** Page header: pre-aggregation note and the small refresh icon (same layout as the activity overview). */
export function DashRefresh({ range }: { range: DashRangeState }) {
  return <PageRefresh note={<DashRollupNote rollup={range.rollup} />} onRefresh={range.refresh} testId="dash-refresh" />;
}

/**
 * Static dashboard panel (flat card): title with its explanation behind an (i), optional actions on the right and a body.
 * `menu` adds a "..." panel menu (e.g. open the section's report); `drill` marks a chart whose points open a menu on click, so the
 * affordance is visible instead of hidden behind a tooltip.
 */
export function DashSection({
  title,
  subtitle,
  children,
  right,
  menu,
  drill,
  onTitleClick,
  titleHint,
  fill = false,
  className = '',
  bodyClassName = '',
  testId,
}: {
  title: string;
  /** Explanation of the panel; shown behind the (i) next to the title, never as a visible sentence. */
  subtitle?: string;
  children: React.ReactNode;
  right?: React.ReactNode;
  /** Items of the panel's "..." menu. */
  menu?: RowAction[];
  /** The chart's items open a menu on click: short text appended to the (i) explanation. */
  drill?: string;
  /** Accepted for older callers; panel titles carry no icon (design language). */
  icon?: React.ReactNode;
  /** Makes the title a button (e.g. open the full list). */
  onTitleClick?: () => void;
  titleHint?: string;
  /**
   * In the fit-to-screen layout (`fit:`) the panel fills its grid cell; the body takes the remaining height and content that does not
   * fit scrolls INSIDE the panel (the page does not scroll). Normal panel on small screens.
   */
  fill?: boolean;
  className?: string;
  bodyClassName?: string;
  testId?: string;
}) {
  const shownMenu = (menu || []).filter((m) => !m.hidden);
  const explain = [subtitle, drill].filter(Boolean).join(' ');
  return (
    <div className={`overflow-hidden rounded-lg border border-border bg-surface ${fill ? 'fit:flex fit:flex-col fit:min-h-0 fit:h-full' : ''} ${className}`} data-card="static" data-testid={testId}>
      <div className="flex shrink-0 items-center justify-between gap-2 px-4 pb-1 pt-3">
        {/* Title wraps instead of being cut; one (i) carries the explanation and the drill hint, actions live in the "..." menu. */}
        <div className="flex min-w-0 items-start gap-1.5">
          {onTitleClick ? (
            <h3 className="min-w-0 break-words text-sm font-medium leading-snug text-foreground">
              <button type="button" onClick={onTitleClick} title={titleHint} className="cursor-pointer text-left hover:text-primary hover:underline underline-offset-2">{title}</button>
            </h3>
          ) : (
            <h3 className="min-w-0 break-words text-sm font-medium leading-snug text-foreground">{title}</h3>
          )}
          {explain && <InfoHint text={explain} label={title} />}
        </div>
        {(right || shownMenu.length > 0) && (
          <div className="flex shrink-0 items-center gap-2">
            {right}
            {shownMenu.length > 0 && <RowActions items={shownMenu} menuLabel={title} testId={testId ? `${testId}-actions` : undefined} />}
          </div>
        )}
      </div>
      <div className={`p-4 ${fill ? 'fit:p-3 fit:flex-1 fit:min-h-0 fit:overflow-auto fit:flex fit:flex-col custom-scrollbar' : ''} ${bodyClassName}`}>{children}</div>
    </div>
  );
}

/**
 * Chart box: fixed `height` on small screens; in the fit-to-screen layout (`fit:`) the rest of the panel's height (at least `min`).
 * Put `<ResponsiveContainer width="100%" height="100%">` inside.
 */
export function FitChart({ height, min = 120, children, className = '' }: { height: number; min?: number; children: React.ReactNode; className?: string }) {
  return (
    <div
      style={{ '--fit-h': `${height}px`, '--fit-min': `${min}px` } as React.CSSProperties}
      className={`w-full h-[var(--fit-h)] fit:h-auto fit:flex-1 fit:min-h-[var(--fit-min)] ${className}`}
    >
      {children}
    </div>
  );
}

export function DashLoading({ error, onRetry }: { error?: string | null; onRetry?: () => void }) {
  const { t } = useI18n();
  if (error) {
    return (
      <div className="flex items-center justify-between rounded-lg border border-border p-4 text-sm text-danger" role="alert">
        <span>{error}</span>
        {onRetry && (
          <button onClick={onRetry} className="h-8 cursor-pointer rounded-md border border-border-strong px-3 text-foreground hover:bg-surface-2">
            {t('dashShared.retry')}
          </button>
        )}
      </div>
    );
  }
  return <DashSkeleton />;
}

/** Skeleton while a tab waits for its first data: KPI row, two chart panels and a row of list panels. */
function DashSkeleton({ cards = 6 }: { cards?: number }) {
  const { t } = useI18n();
  return (
    <div className="space-y-4" role="status" aria-live="polite" aria-busy="true" data-testid="dash-skeleton">
      <span className="sr-only">{t('dashShared.computing')}</span>
      <div className="grid grid-cols-2 gap-px overflow-hidden rounded-lg border border-border bg-border md:grid-cols-3 xl:grid-cols-6" aria-hidden="true">
        {Array.from({ length: cards }, (_, i) => (
          <div key={i} className="space-y-2.5 bg-surface px-4 py-3.5">
            <Skeleton className="h-2.5 w-2/3" />
            <Skeleton className="h-5 w-1/2" />
          </div>
        ))}
      </div>
      <div className="grid grid-cols-1 xl:grid-cols-3 gap-4" aria-hidden="true">
        {[0, 1].map((i) => (
          <div key={i} className={`bg-surface border border-border rounded-lg p-4 space-y-3 ${i === 1 ? 'xl:col-span-2' : ''}`}>
            <Skeleton className="h-3.5 w-40" />
            <Skeleton className="h-[220px] w-full" />
          </div>
        ))}
      </div>
      <div className="grid grid-cols-1 xl:grid-cols-3 gap-4" aria-hidden="true">
        {[0, 1, 2].map((i) => (
          <div key={i} className="bg-surface border border-border rounded-lg p-4 space-y-2.5">
            <Skeleton className="h-3.5 w-32" />
            {[0, 1, 2, 3, 4].map((j) => <Skeleton key={j} className="h-3 w-full" />)}
          </div>
        ))}
      </div>
    </div>
  );
}

// Day x hour heat grid. With onCell, filled cells open their menu (click, right-click; Enter/Space from the keyboard).
export function HeatGrid({ data, onCell }: {
  data: { dow: number; hour: number; count: number }[];
  onCell?: (cell: { dow: number; hour: number; count: number }, e: { clientX: number; clientY: number; preventDefault?: () => void }) => void;
}) {
  const { t } = useI18n();
  if (!data || data.length === 0) {
    return <DashEmpty />;
  }
  const map = new Map<string, number>();
  let max = 0;
  data.forEach(c => {
    map.set(`${c.dow}_${c.hour}`, c.count);
    if (c.count > max) max = c.count;
  });
  const days = [
    t('dashShared.dowMon'), t('dashShared.dowTue'), t('dashShared.dowWed'),
    t('dashShared.dowThu'), t('dashShared.dowFri'), t('dashShared.dowSat'), t('dashShared.dowSun'),
  ];
  // Sequential scale on the second chart colour (not the accent): even the busiest cell stays a tint, so a single hit is not read as a
  // filled button. Square root so a few busy hours do not wash out the rest.
  const fillFor = (v: number): React.CSSProperties | undefined => {
    if (v === 0) return undefined;
    const ratio = Math.sqrt(v / Math.max(max, 1));
    const pct = ratio > 0.75 ? 70 : ratio > 0.5 ? 52 : ratio > 0.25 ? 36 : ratio > 0.1 ? 22 : 12;
    return { backgroundColor: `color-mix(in srgb, var(--chart-2) ${pct}%, transparent)` };
  };
  // 24 equal columns and 7 equal rows that follow the panel's width and (fit layout) height; at least 480 px wide on narrow screens.
  return (
    <div className="overflow-x-auto fit:overflow-auto fit:flex-1 fit:min-h-0 flex flex-col" data-testid="heat-grid">
      <div className="min-w-[480px] grid grid-cols-[2.5rem_repeat(24,minmax(0,1fr))] grid-rows-[auto_repeat(7,minmax(12px,1fr))] gap-0.5 fit:flex-1 fit:min-h-0">
        <div />
        {Array.from({ length: 24 }).map((_, h) => (
          <div key={h} className="text-center text-xs text-muted leading-3">
            {h % 3 === 0 ? h : ''}
          </div>
        ))}
        {days.map((d, di) => (
          <React.Fragment key={d}>
            <div className="text-xs text-muted font-semibold self-center leading-none truncate">{d}</div>
            {Array.from({ length: 24 }).map((_, h) => {
              const v = map.get(`${di + 1}_${h}`) || 0;
              const act = onCell && v > 0;
              const fire = (e: { clientX: number; clientY: number; preventDefault?: () => void }) => { e.preventDefault?.(); onCell?.({ dow: di + 1, hour: h, count: v }, e); };
              return (
                <div
                  key={h}
                  title={t('dashShared.heatTip', { day: d, hour: h, n: fmtNum(v) })}
                  style={fillFor(v)}
                  className={`min-h-[12px] rounded-[3px] ${v === 0 ? 'bg-surface-2' : ''} ${v > 0 ? 'cursor-pointer hover:ring-1 hover:ring-foreground/40' : ''}`}
                  {...(act ? {
                    role: 'button',
                    tabIndex: 0,
                    'aria-label': t('dashShared.heatTip', { day: d, hour: h, n: fmtNum(v) }),
                    'data-testid': `heat-${di + 1}-${h}`,
                    onClick: fire,
                    onContextMenu: fire,
                    onKeyDown: (e: React.KeyboardEvent<HTMLDivElement>) => {
                      if (e.key !== 'Enter' && e.key !== ' ') return;
                      const r = e.currentTarget.getBoundingClientRect();
                      fire({ clientX: r.left, clientY: r.bottom, preventDefault: () => e.preventDefault() });
                    },
                  } : {})}
                />
              );
            })}
          </React.Fragment>
        ))}
      </div>
    </div>
  );
}

/** Dashboard detail dialog: dimmed backdrop, title block (title + subtitle) and a scrolling body; a click on the backdrop closes it. */
export function DetailModal({
  title,
  subtitle,
  onClose,
  bodyClassName = '',
  children,
}: {
  title: React.ReactNode;
  subtitle?: React.ReactNode;
  onClose: () => void;
  bodyClassName?: string;
  children: React.ReactNode;
}) {
  const { t } = useI18n();
const dialogRef = useRef<HTMLDivElement>(null);
useModalFocus(dialogRef, true, onClose, { bodySelector: '[data-dialog-body]' });
  return (
    <div className="fixed inset-0 bg-black/60 z-[90] flex items-center justify-center p-4" onClick={onClose}>
      <div ref={dialogRef} tabIndex={-1} role="dialog" aria-modal="true" className="bg-surface border border-border rounded-lg shadow-overlay max-w-3xl w-full max-h-[85vh] flex flex-col outline-none" onClick={(e) => e.stopPropagation()}>
        <div className="px-5 py-3.5 border-b border-border flex items-center justify-between gap-3">
          <div className="min-w-0">
            <h3 className="text-sm font-medium text-foreground flex items-center gap-2">{title}</h3>
            {subtitle}
          </div>
          <button type="button" onClick={onClose} aria-label={t('dashShared.close')} title={t('dashShared.close')} className="p-1.5 rounded-md text-muted hover:text-foreground hover:bg-surface-2 cursor-pointer">
            <X className="w-4 h-4" />
          </button>
        </div>
        <div className={`p-5 overflow-y-auto custom-scrollbar ${bodyClassName}`} data-dialog-body>{children}</div>
      </div>
    </div>
  );
}

type MenuPoint = { clientX: number; clientY: number; preventDefault?: () => void };

/**
 * Ranked list: label left, a thin share bar, value right, top-aligned. Every row opens the caller's menu on click, right-click or Enter.
 * The label is cut only when it does not fit (full text in the tooltip); `wrap` allows two lines (long error messages, user + command).
 */
export function RankList({ rows, testId, rowTitle, label, sub, wrap = false, mono = true, emptyText, onMenu }: {
  rows: { name: string; count: number }[];
  testId?: string;
  rowTitle?: string;
  /** Screen text for a raw server value (the raw value is what the menu receives). */
  label?: (name: string) => string;
  /** Optional second muted text after the label (e.g. the command of a user + command pair). */
  sub?: (index: number) => string | undefined;
  wrap?: boolean;
  mono?: boolean;
  emptyText?: string;
  onMenu: (e: MenuPoint, name: string, index: number) => void;
}) {
  const max = Math.max(1, ...rows.map((r) => r.count));
  if (!rows.length) return <DashEmpty text={emptyText} className="py-3" />;
  return (
    <ul className="space-y-0.5" data-testid={testId}>
      {rows.map((r, i) => {
        const shown = label ? label(r.name) : r.name;
        const extra = sub?.(i);
        return (
          <li key={i}>
            <div
              role="button"
              tabIndex={0}
              aria-haspopup="menu"
              title={rowTitle}
              data-testid="inv-row"
              className="group -mx-1 flex cursor-pointer items-center gap-2 rounded px-1 py-1 hover:bg-surface-2"
              onClick={(e) => onMenu(e, r.name, i)}
              onContextMenu={(e) => onMenu(e, r.name, i)}
              onKeyDown={(e) => {
                if (e.key !== 'Enter' && e.key !== ' ') return;
                e.preventDefault();
                const b = e.currentTarget.getBoundingClientRect();
                onMenu({ clientX: b.left, clientY: b.bottom }, r.name, i);
              }}
            >
              <div className="min-w-0 flex-1">
                <div className="flex items-baseline justify-between gap-3 text-sm">
                  <span className="min-w-0" title={extra ? `${shown} ${extra}` : shown}>
                    <span className={`block text-foreground ${mono ? 'font-mono' : ''} ${wrap ? 'line-clamp-2 break-all' : 'truncate'}`}>{shown}</span>
                    {extra ? <span className="block truncate font-mono text-xs text-muted">{extra}</span> : null}
                  </span>
                  <span className="shrink-0 tabular-nums text-muted"><Num value={r.count} /></span>
                </div>
                <div className="mt-1 h-[3px] rounded-full bg-border" aria-hidden="true">
                  <div className="h-full rounded-full bg-primary" style={{ width: `${Math.max(2, (r.count / max) * 100)}%` }} />
                </div>
              </div>
              <ChevronRight className="h-4 w-4 shrink-0 text-muted group-hover:text-primary" aria-hidden="true" />
            </div>
          </li>
        );
      })}
    </ul>
  );
}

/**
 * One compact row for the panels that have nothing in this window, so panels with data take the space. `children` can hold a
 * control that still needs to be reachable (e.g. the list of categories without matches).
 */
export function DashEmptyRow({ names, hint, testId, children }: { names: string[]; hint?: string; testId?: string; children?: React.ReactNode }) {
  const { t } = useI18n();
  if (!names.length) return null;
  return (
    <div className="shrink-0 rounded-lg border border-border bg-surface px-4 py-2.5 text-sm" data-card="static" data-testid={testId}>
      <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
        <span className="font-medium text-foreground">{t('dashShared.nothingInWindow')}</span>
        <span className="text-muted">{names.join(', ')}</span>
        {hint && <InfoHint text={hint} label={t('dashShared.nothingInWindow')} />}
      </div>
      {children}
    </div>
  );
}
