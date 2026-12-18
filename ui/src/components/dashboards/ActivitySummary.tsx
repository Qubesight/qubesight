// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useState, useEffect, useRef } from 'react';
import Link from 'next/link';
import { ChevronRight, X } from 'lucide-react';
import Button from '@/components/ui/Button';
import Notice from '@/components/ui/Notice';

import { fetchWithRetry } from '@/lib/api';
import { apiErrorText } from '@/lib/apiError';
import { getCachedWithMeta } from '@/lib/cache';
import { HOME_FIRST_READ } from '@/lib/homePrefetch';
import { PageShell, type TabDef } from '@/components/shell/PageShell';
import { LayoutDashboard } from 'lucide-react';
import { PageRefresh } from '@/components/shell/PageRefresh';
import { TimeRangePicker, type TimeRangeOption } from '@/components/shell/TimeRangePicker';
import { useI18n } from '@/i18n';
import HomeStatusLine from '@/components/assurance/HomeStatusLine';
import DimensionDetailModal, { DimensionType } from '@/components/DimensionDetailModal';
import { formatShape, useTimeZone, formatZonedTime } from '@/lib/timezone';
import { fromZonedInput, RANGE_FLOOR_INPUT, sameYearInZone, toZonedInput } from '@/lib/zonedInput';
import { ActivityEditBar, ActivityLayoutGrid } from '@/components/dashboards/ActivityGrid';
import { useDashLayout } from '@/components/dashboards/useDashLayout';
import CustomizeButton from '@/components/dashboards/CustomizeButton';
import { isDefaultLayout } from '@/components/dashboards/activityLayout';
import { DashWidgetsProvider } from '@/components/dashboards/DashWidgets';
import { ActivityCtxProvider, hoursSince, useActivityDerived, type DashboardOverview, type HeatmapData, type HomePosture } from '@/components/dashboards/ActivityFeed';
import type { ActivityCtx } from '@/components/dashboards/ActivityWidgets';
import type { InspectSubject } from '@/components/dashboards/InventoryActions';
import { loadSummaryRange, saveSummaryRange } from '@/lib/dashRangeStore';

type HomeRange = '24h' | '7d' | '30d' | '1y' | 'custom';
// Options of the shared time picker on this page (hours sent to the server are in HOME_HOURS). The largest PRESET is one year (there is no all-time preset: it would
// scan terabytes on large installs, and the server caps a relative hours request at 8760 h). "Custom" runs from a chosen start to now or to a chosen end with no age or
// length limit (the server answers a window longer than one year from its summary tables only); the start stays fixed and the hour count is recomputed on every poll.
// How old the last answer of this tab may be to be painted first (with its own time) while the fresh read runs.
const LAST_KNOWN_MAX_MS = 24 * 3_600_000;
const HOME_RANGES: readonly TimeRangeOption<HomeRange>[] = [['24h', '24h'], ['7d', '7d'], ['30d', '30d'], ['1y', '1y'], ['custom', 'custom']];
const HOME_HOURS: Record<Exclude<HomeRange, 'custom'>, number> = { '24h': 24, '7d': 168, '30d': 720, '1y': 8760 };

// Activity summary: the first tab of Dashboards (it used to be the page at "/"). It keeps its own time picker (24h / 7d / 30d / 1y / custom) and 15 s refresh,
// so it draws the Dashboards page shell itself with the hub's tabs.
export default function ActivitySummary({ tabs, active, onTab, onInspect }: { tabs: TabDef[]; active: string; onTab: (id: string) => void; onInspect?: (subject: InspectSubject, name: string) => void }) {
  const { timeZone } = useTimeZone();
  const { t } = useI18n();

  // Start of the custom range (ms). The window runs from here until now or until customToMs.
  const [customFromMs, setCustomFromMs] = useState<number | null>(null);
  const customFromRef = useRef<number | null>(null);
  // End of the custom range: null = now (open window); a past moment makes a closed range and sends from/to to the server.
  const [customToMs, setCustomToMs] = useState<number | null>(null);
  const customToRef = useRef<number | null>(null);
  const getHoursParam = (range: HomeRange) =>
    range === 'custom' ? (customFromRef.current ? hoursSince(customFromRef.current, customToRef.current ?? Date.now()) : 24) : HOME_HOURS[range] ?? 24;
  // Request parameters: preset ranges send hours only; Custom also sends the start and, when chosen, the end.
  const rangeQs = (range: HomeRange) => {
    const h = getHoursParam(range);
    if (range !== 'custom' || !customFromRef.current) return `hours=${h}`;
    const to = customToRef.current ? `&to=${encodeURIComponent(new Date(customToRef.current).toISOString())}` : '';
    return `hours=${h}&from=${encodeURIComponent(new Date(customFromRef.current).toISOString())}${to}`;
  };
  // Custom range popover: only X (or Esc) closes it; an outside click does not, so a half-typed date is not lost.
  const [customOpen, setCustomOpen] = useState(false);
  const [customDraft, setCustomDraft] = useState('');
  const [customDraftTo, setCustomDraftTo] = useState('');
  const [customError, setCustomError] = useState('');
  // Why the Custom range could not be read (e.g. a range over one year is answered from summaries only and that read failed); empty when it was read.
  const [rangeError, setRangeError] = useState('');

  const [timeRange, setTimeRange] = useState<HomeRange>('24h');
  const [dimensionModal, setDimensionModal] = useState<DimensionType | null>(null);
  const [dimensionSearch, setDimensionSearch] = useState('');
  const openDimension = (d: DimensionType, search = '') => { setDimensionSearch(search); setDimensionModal(d); };

  // Hydration safety: the first render must match the server, so no sessionStorage/Date based values here; the warm cache is applied
  // after mount (effect below).
  const [heatmap, setHeatmap] = useState<HeatmapData[]>([]);
  const [overview, setOverview] = useState<DashboardOverview | null>(null);
  const [posture, setPosture] = useState<HomePosture | null>(null);

  const lay = useDashLayout('summary');
  // Counts up on every manual refresh; charts that come from other Dashboards tabs reload on it.
  const [refreshNonce, setRefreshNonce] = useState(0);
  const [loading, setLoading] = useState(true);
  const [loadingTimeRange, setLoadingTimeRange] = useState(false);
  const [lastUpdated, setLastUpdated] = useState<Date | null>(null);

  const isRangeLoading = loading || loadingTimeRange;

  // Late answer guard: only the answer of the latest request for the current range is drawn, so a slow answer for the previous range
  // cannot overwrite the new one.
  const reqSeq = useRef(0);
  const rangeRef = useRef(timeRange);
  // Requests in flight: on a slow server the 15 s poll must not keep invalidating a running request (the loading state would never
  // end), so polls and visibility refreshes are skipped while one runs; only a range change goes ahead.
  const inFlight = useRef(0);

  const fetchData = async (
    targetRange: HomeRange = timeRange,
    isTimeRangeChange = false,
    bypassCache = false,
    background = false,
    // The first read of the default window: shares the reads started while this script was loading (lib/homePrefetch.ts).
    firstRead = false
  ) => {
    if (background && inFlight.current > 0) return;
    const my = ++reqSeq.current;
    inFlight.current++;
    if (isTimeRangeChange) {
      setLoadingTimeRange(true);
    }
    try {
      const qs = rangeQs(targetRange);
      const how = firstRead ? HOME_FIRST_READ : { bypassCache };
      const [heatmapRes, overviewRes, postureRes] = await Promise.all([
        fetchWithRetry(`/api/v1/analytics/heatmap?${qs}`, how),
        fetchWithRetry(`/api/v1/analytics/overview?${qs}`, how).catch(() => null),
        fetchWithRetry<HomePosture>(`/api/v1/analytics/home-posture?${qs}`, how).catch(() => null),
      ]);

      if (my !== reqSeq.current || targetRange !== rangeRef.current) return;
      // A Custom range that could not be read says why and, on a range change, does not keep the previous window's figures under the new label.
      const failedRead = [heatmapRes, overviewRes, postureRes].find((r) => r && !r.ok && !r.fromCache);
      setRangeError(targetRange === 'custom' && failedRead ? (apiErrorText(failedRead.error) || t('homeX.rangeReadFailed')) : '');
      if (targetRange === 'custom' && isTimeRangeChange) {
        if (!heatmapRes.ok) setHeatmap([]);
        if (!overviewRes?.ok) setOverview(null);
        if (!postureRes?.ok) setPosture(null);
      }
      if (heatmapRes.ok && Array.isArray(heatmapRes.data)) setHeatmap(heatmapRes.data);
      if (overviewRes?.ok && overviewRes.data) setOverview(overviewRes.data);
      if (postureRes?.ok && postureRes.data) setPosture(postureRes.data);
      // "Last updated" moves only on a fresh server answer (data read from the cache keeps the old time).
      const fresh = [heatmapRes, overviewRes, postureRes].some((r) => r?.ok && !r.fromCache);
      if (fresh) setLastUpdated(new Date());
    } catch (err) {
      console.error('Failed to fetch home page data', err);
    } finally {
      inFlight.current--;
      // Only the latest request ends the loading state, so an older request cannot remove the new range's skeleton early.
      if (my === reqSeq.current) {
        setLoading(false);
        setLoadingTimeRange(false);
      }
    }
  };

  const openCustom = () => {
    const base = customFromRef.current ?? Date.now() - 30 * 86_400_000;
    setCustomDraft(toZonedInput(base, timeZone));
    setCustomDraftTo(customToRef.current ? toZonedInput(customToRef.current, timeZone) : '');
    setCustomError('');
    setCustomOpen(true);
  };

  const applyCustom = () => {
    const from = fromZonedInput(customDraft, timeZone);
    const now = Date.now();
    if (!from) { setCustomError(t('homeX.customErrInvalid')); return; }
    if (from.getTime() >= now) { setCustomError(t('homeX.customErrFuture')); return; }
    // An empty end (or one within a minute of now) means now: an open window that stays current on every refresh.
    let toMs: number | null = null;
    if (customDraftTo.trim()) {
      const to = fromZonedInput(customDraftTo, timeZone);
      if (!to) { setCustomError(t('homeX.customErrInvalidTo')); return; }
      if (to.getTime() <= from.getTime()) { setCustomError(t('homeX.customErrOrder')); return; }
      if (to.getTime() < now - 60_000) toMs = to.getTime();
    }
    customFromRef.current = from.getTime();
    setCustomFromMs(from.getTime());
    customToRef.current = toMs;
    setCustomToMs(toMs);
    setCustomOpen(false);
    setCustomError('');
    rangeRef.current = 'custom';
    setTimeRange('custom');
    saveSummaryRange({ range: 'custom', from: from.getTime(), to: toMs });
    fetchData('custom', true);
  };

  useEffect(() => {
    if (!customOpen) return;
    const onKey = (e: KeyboardEvent) => { if (e.key === 'Escape') setCustomOpen(false); };
    document.addEventListener('keydown', onKey);
    return () => document.removeEventListener('keydown', onKey);
  }, [customOpen]);

  const handleTimeRangeChange = (newRange: HomeRange) => {
    if (newRange === 'custom') { if (!loadingTimeRange) openCustom(); return; }
    setCustomOpen(false);
    if (loadingTimeRange || newRange === timeRange) return;
    const hoursParam = getHoursParam(newRange);
    const known = <T,>(u: string) => { const c = getCachedWithMeta<T>(u, LAST_KNOWN_MAX_MS); return c.data !== null && !c.isStale ? c : null; };
    const knownOverview = known<DashboardOverview>(`/api/v1/analytics/overview?hours=${hoursParam}`);
    const cachedOverview = knownOverview?.data ?? null;
    const cachedHeatmap = known<HeatmapData[]>(`/api/v1/analytics/heatmap?hours=${hoursParam}`)?.data ?? null;
    const cachedPosture = known<HomePosture>(`/api/v1/analytics/home-posture?hours=${hoursParam}`)?.data ?? null;

    rangeRef.current = newRange;
    setTimeRange(newRange);
    saveSummaryRange({ range: newRange, from: null, to: null });

    if (cachedOverview && cachedHeatmap) {
      // Instant switch to the last answer for this window, shown with the time it was read; the fresh read below replaces it.
      setOverview(cachedOverview);
      setHeatmap(cachedHeatmap);
      if (cachedPosture) setPosture(cachedPosture);
      if (knownOverview) setLastUpdated(new Date(Date.now() - knownOverview.ageMs));
      // Revalidate in the background (the cache is already on screen; this reads fresh from the server)
      fetchData(newRange, false, true);
    } else {
      // First time viewing this range - show skeleton while fetching
      fetchData(newRange, true);
    }
  };

  // Paint the last answer of this browser tab at once after mount (does not break hydration), whatever its age up to a day: the cards are
  // never empty while a newer answer is on its way. The header shows the time that answer was READ (not "now"), and the read below replaces
  // it. An old figure is therefore never shown as a current one.
  useEffect(() => {
    const kept = loadSummaryRange();
    if (kept && kept.range !== '24h') return; // another range is restored below: the 24 h answer would be shown under it
    const ov = getCachedWithMeta<DashboardOverview>(`/api/v1/analytics/overview?hours=24`, LAST_KNOWN_MAX_MS);
    if (ov.data && !ov.isStale) {
      setOverview(ov.data);
      setLoading(false);
      setLastUpdated(new Date(Date.now() - ov.ageMs));
    }
    const heat = getCachedWithMeta<HeatmapData[]>(`/api/v1/analytics/heatmap?hours=24`, LAST_KNOWN_MAX_MS);
    if (!heat.isStale && Array.isArray(heat.data) && heat.data.length) setHeatmap(heat.data);
    const post = getCachedWithMeta<HomePosture>('/api/v1/analytics/home-posture?hours=24', LAST_KNOWN_MAX_MS);
    if (post.data && !post.isStale) setPosture(post.data);
  }, []);

  useEffect(() => {
    // The last answer is painted above. An answer of the last few seconds (the reads started while this script was loading,
    // lib/homePrefetch.ts) is current and used as it is; a read still in flight is joined; anything older is read from the server.
    // The range chosen earlier in this browser session (preset or custom from/to) comes back after a visit to another tab; a stored custom range that is no longer valid is ignored (default window).
    const kept = loadSummaryRange();
    if (kept && kept.range !== '24h') {
      if (kept.range === 'custom') {
        customFromRef.current = kept.from;
        setCustomFromMs(kept.from);
        customToRef.current = kept.to;
        setCustomToMs(kept.to);
      }
      rangeRef.current = kept.range;
      setTimeRange(kept.range);
      fetchData(kept.range, true);
      return;
    }
    fetchData(timeRange, false, false, false, true);
  }, []);

  useEffect(() => {
    const interval = setInterval(() => {
      if (typeof document !== 'undefined' && document.hidden) return;
      // The 15 s poll skips the 60 s client cache (bypassCache still refreshes the cache).
      fetchData(timeRange, false, true, true);
    }, 15000);
    const onVisibility = () => {
      if (typeof document !== 'undefined' && !document.hidden) {
        fetchData(timeRange, false, true, true);
      }
    };
    if (typeof document !== 'undefined') {
      document.addEventListener('visibilitychange', onVisibility);
    }
    return () => {
      clearInterval(interval);
      if (typeof document !== 'undefined') {
        document.removeEventListener('visibilitychange', onVisibility);
      }
    };
  }, [timeRange]);

  // The Custom button shows the chosen range in the shared shape; the year is left out only for a moment in the current year: "24 Nov 00:00" / "24 Kas 00:00",
  // otherwise "24 Nov 2024 00:00".
  // The year is shown on both ends as soon as the range leaves the current year or crosses a year boundary.
  const customSpansYears = !!customFromMs && !sameYearInZone(customFromMs, customToMs ?? Date.now(), timeZone);
  const shortZoned = (ms: number) => formatShape(ms, { year: customSpansYears || !sameYearInZone(ms, Date.now(), timeZone) }, undefined, timeZone);
  const customRangeLabel =
    timeRange === 'custom' && customFromMs ? `${shortZoned(customFromMs)} – ${customToMs ? shortZoned(customToMs) : t('homeX.customNow')}` : undefined;

  // The window as a dashboard API suffix for the charts of the other Dashboards tabs: a preset sends hours, Custom its start (and end).
  const dashQuery = timeRange === 'custom' && customFromMs
    ? `&from=${encodeURIComponent(new Date(customFromMs).toISOString())}${customToMs ? `&to=${encodeURIComponent(new Date(customToMs).toISOString())}` : ''}`
    : `&hours=${HOME_HOURS[timeRange === 'custom' ? '24h' : timeRange]}`;
  const derived = useActivityDerived({
    heatmap, overview, posture, winHours: getHoursParam(timeRange), isCustom: timeRange === 'custom', customFromMs, customToMs, lastUpdated, openDimension,
  });
  const ctx: ActivityCtx = { ...derived, isRangeLoading, timeRange, dashQuery, refreshNonce };

  return (
    <PageShell
      fill
      icon={LayoutDashboard}
      title={t('hubs.dashboards.title')}
      tabs={tabs}
      active={active}
      onTab={onTab}
      info={t('homeX.pageInfo')}
      guide="using/activity-overview/"
      actions={
        // The page refreshes itself every 15 s; the header carries the last update time, the refresh icon, the Reports link and the
        // shared time picker (same layout as Dashboards).
        <>
          <PageRefresh
            note={lastUpdated && <span className="text-xs text-tertiary">{t('dashboard.lastUpdated', { time: formatZonedTime(lastUpdated) })}</span>}
            onRefresh={() => { setRefreshNonce((n) => n + 1); fetchData(timeRange, false, true); }}
            loading={loading}
            testId="home-refresh"
          />
          <Link href="/reports" data-testid="home-open-reports" className="inline-flex items-center gap-0.5 whitespace-nowrap text-xs text-primary hover:underline">
            {t('homeX.openInReports')}
            <ChevronRight className="h-3 w-3" aria-hidden="true" />
          </Link>
          {!lay.editing && (
            <CustomizeButton onClick={lay.start} testId="home-customize" />
          )}
          {/* min-w-0 max-w-full: on a 375 px phone the picker scrolls inside itself instead of pushing the header wider. */}
          <div className="relative min-w-0 max-w-full">
            <TimeRangePicker
              options={HOME_RANGES}
              value={timeRange}
              onChange={handleTimeRangeChange}
              disabled={isRangeLoading}
              busy={isRangeLoading}
              customLabel={customRangeLabel}
            />
            {customOpen && (
              <div
                role="dialog"
                aria-label={t('homeX.customTitle')}
                data-testid="home-custom-range"
                className="absolute right-0 top-10 z-50 w-72 max-w-[calc(100vw-2rem)] space-y-2 rounded-lg border border-border-strong bg-surface p-3 shadow-overlay"
              >
                <div className="flex items-center justify-between border-b border-border pb-1.5 text-sm font-medium text-foreground">
                  <span>{t('homeX.customTitle')}</span>
                  <button type="button" data-testid="home-custom-close" aria-label={t('common.close')} onClick={() => setCustomOpen(false)} className="cursor-pointer text-muted hover:text-foreground">
                    <X className="h-3.5 w-3.5" />
                  </button>
                </div>
                <label className="block text-xs text-muted">
                  {t('homeX.customFrom')}
                  <input
                    type="datetime-local"
                    value={customDraft}
                    max={toZonedInput(Date.now(), timeZone)}
                    min={RANGE_FLOOR_INPUT}
                    onChange={(e) => { setCustomDraft(e.target.value); setCustomError(''); }}
                    data-testid="home-custom-from"
                    className="mt-0.5 w-full rounded-md border border-border-strong bg-background px-2 py-1 font-mono text-xs text-foreground focus:border-primary focus:outline-none"
                  />
                </label>
                <label className="block text-xs text-muted">
                  {t('homeX.customTo')}
                  <input
                    type="datetime-local"
                    value={customDraftTo}
                    max={toZonedInput(Date.now(), timeZone)}
                    onChange={(e) => { setCustomDraftTo(e.target.value); setCustomError(''); }}
                    data-testid="home-custom-to"
                    className="mt-0.5 w-full rounded-md border border-border-strong bg-background px-2 py-1 font-mono text-xs text-foreground focus:border-primary focus:outline-none"
                  />
                </label>
                <p className="text-xs text-muted">{customDraftTo ? t('homeX.customToFixed') : t('homeX.customToNow')}</p>
                <p className="text-xs text-muted">{t('homeX.customHint', { zone: timeZone })}</p>
                {customError && <p className="text-xs text-danger" role="alert" data-testid="home-custom-error">{customError}</p>}
                <Button variant="primary" size="sm" fullWidth data-testid="home-custom-apply" onClick={applyCustom}>
                  {t('homeX.customApply')}
                </Button>
              </div>
            )}
          </div>
        </>
      }
    >
    <DashWidgetsProvider tab="summary" range={{ query: dashQuery, nonce: refreshNonce }} layout={lay.layout} onInspect={onInspect} ownsActivity>
    <ActivityCtxProvider value={ctx}>
    <div className={`flex w-full min-w-0 flex-col gap-3 lg:flex-1 ${isDefaultLayout(lay.layout, 'summary') ? 'lg:min-h-[620px]' : 'lg:min-h-min'}`} data-testid="home-fill">

      {/* Status strip: live stream silence (if any), Assurance score, AI suggestions, log source health; each chip opens its page. */}
      <HomeStatusLine />

      {rangeError && <Notice variant="strip" tone="warn" role="alert" testId="home-range-error"><Notice tone="warn" size="xs">{rangeError}</Notice></Notice>}

      {lay.editing && <ActivityEditBar lay={lay} />}

      {/* One screen (1440x900, 1280x800) by default: status strip, KPI row, [volume chart | posture | latest activity], [command breakdown |
          four ranked lists]. The cards, their order and widths are the user's layout (ActivityGrid); single event records live in Reports. */}
      <section aria-label={t('home.activitySummary')} className="contents">
        <ActivityLayoutGrid lay={lay} mode="lg" />
      </section>

      {/* Detail dialog (databases, users, sources, clients; paged) */}
      <DimensionDetailModal
        open={dimensionModal !== null}
        onClose={() => setDimensionModal(null)}
        dimension={dimensionModal}
        timeRange={timeRange}
        hours={getHoursParam(timeRange)}
        from={timeRange === 'custom' && customFromMs ? new Date(customFromMs).toISOString() : undefined}
        rangeText={customRangeLabel}
        to={timeRange === 'custom' && customToMs ? new Date(customToMs).toISOString() : undefined}
        initialSearch={dimensionSearch}
      />
    </div>
    </ActivityCtxProvider>
    </DashWidgetsProvider>
    </PageShell>
  );
}
