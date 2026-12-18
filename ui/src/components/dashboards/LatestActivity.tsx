// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// "Latest activity": the newest events as a small live feed on the Activity Overview. It reads the same endpoint and handler as the
// activity search (Reports, built-in "all activity" report, POST /api/v1/guardium/reports/execute), so role checks and masking are the
// same as there. The query takes the last 6 hours newest first (cheap; a sparse stream still shows its last events and the lag label says
// how old they are) and is polled every 10 s, except while the tab is hidden, the panel is off screen, the pointer is over the list or a row
// has focus, or the user paused it. It does not follow the page's time range: it is always "now". New rows do not appear at once: until the
// next poll they slide in one by one from the top; with "reduce motion" the list is replaced directly. Repeating rows (same user,
// operation and result) collapse into one row with a count; the row shows the newest time.

import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import Link from 'next/link';
import { useRouter } from 'next/navigation';
import { ChevronRight, Pause, Play } from 'lucide-react';
import { useI18n } from '@/i18n';
import { fetchWithRetry } from '@/lib/api';
import { useAccess } from '@/components/shell/useAccess';
import { leafVisible, navLeaf } from '@/lib/nav';
import { Skeleton } from '@/components/ui/Skeleton';
import Button from '@/components/ui/Button';
import DataTable, { type Column } from '@/components/ui/DataTable';
import StatusBadge from '@/components/ui/StatusBadge';
import { useTimeZone } from '@/lib/timezone';
import { fromZonedInput } from '@/lib/zonedInput';
import { fitRows, useBox } from '@/lib/useFit';

// Catalogue name of the built-in report (server data and report key, not UI text).
const REPORT = 'Tüm Aktivite (Özet)';
const POLL_MS = 20_000;
const WINDOW_MS = 6 * 3_600_000;
const MAX_ROWS = 25; // rows asked from the server (repeats collapse, so more rows than visible groups); as many groups as fit are drawn
const ROW_H = 37; // dense DataTable row (a badge row is the tallest)
const HEAD_H = 33; // DataTable header row

interface Ev {
  key: string;
  time: string;
  user: string;
  verb: string;
  object: string;
  source: string;
  client: string;
  sql: string;
  failed: boolean;
}

const str = (v: unknown) => (v === null || v === undefined ? '' : String(v));
const groupKey = (e: Ev) => `${e.user}|${e.verb}|${e.failed ? 1 : 0}`;

function toEvents(rows: Record<string, unknown>[]): Ev[] {
  const seen = new Map<string, number>();
  return rows.slice(0, MAX_ROWS).map((r) => {
    const ev = {
      time: str(r['SQL Timestamp']),
      user: str(r['DB User Name']),
      verb: str(r['SQL Verb']),
      object: str(r['Object Name']),
      source: str(r['Server Host Name']) || str(r['Database Name']),
      client: str(r['Client IP']),
      sql: str(r['Full Sql']).replace(/\s+/g, ' ').trim(),
      failed: ['0', 'false', 'failed', 'fail'].includes(str(r['Succeeded']).toLowerCase()),
    };
    const base = `${ev.time}|${ev.user}|${ev.verb}|${ev.object}|${ev.sql}`;
    const n = (seen.get(base) ?? 0) + 1;
    seen.set(base, n);
    return { ...ev, key: `${base}#${n}` };
  });
}

/** Leading rows whose distinct group keys fit `groups` table rows (a collapsed group takes one row). */
function rowsForGroups(rows: Ev[], groups: number): Ev[] {
  const keys = new Set<string>();
  const out: Ev[] = [];
  for (const e of rows) {
    const k = groupKey(e);
    if (!keys.has(k)) {
      if (keys.size >= groups) break;
      keys.add(k);
    }
    out.push(e);
  }
  return out;
}

export default function LatestActivity({ className = '' }: { className?: string }) {
  const { t } = useI18n();
  const router = useRouter();
  const access = useAccess();
  const { timeZone } = useTimeZone();
  const leaf = navLeaf('reports');
  const allowed = !!leaf && leafVisible(leaf, access);

  const [shown, setShown] = useState<Ev[] | null>(null); // rows on screen (filled by the waterfall)
  const [latest, setLatest] = useState<Ev | null>(null); // newest event (for the lag label)
  const [error, setError] = useState(false);
  const [userPaused, setUserPaused] = useState(false);
  const [hold, setHold] = useState(false); // pointer over the list or a row has focus
  const [visible, setVisible] = useState(true);
  const [fresh, setFresh] = useState<string | null>(null);
  const [queueLen, setQueueLen] = useState(0);
  const [rowsRef, rowsBox] = useBox<HTMLDivElement>();
  const rowCount = fitRows(Math.max(0, rowsBox.h - HEAD_H), ROW_H, 3, MAX_ROWS);
  const queue = useRef<Ev[]>([]);
  const gap = useRef(1000);
  const known = useRef<Set<string>>(new Set());
  const box = useRef<HTMLElement>(null);
  const inflight = useRef(false);
  const [reduce, setReduce] = useState(false);
  useEffect(() => { setReduce(window.matchMedia?.('(prefers-reduced-motion: reduce)').matches ?? false); }, []);

  const paused = userPaused || hold;

  const load = useCallback(async () => {
    if (inflight.current) return;
    inflight.current = true;
    try {
      const now = new Date();
      const res = await fetchWithRetry<{ data?: Record<string, unknown>[] }>('/api/v1/guardium/reports/execute', {
        method: 'POST',
        bypassCache: true,
        useCache: false,
        maxRetries: 0,
        timeoutMs: 15000,
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          target_ip: 'qubesight', datasource_type: 'qubesight', datasource_name: 'QubeSight Cluster (ClickHouse)', report_name: REPORT,
          from_date: new Date(now.getTime() - WINDOW_MS).toISOString(), to_date: now.toISOString(),
          fetch_size: MAX_ROWS, index_from: 1, sort_column: 'time', sort_order: 'desc',
        }),
      });
      if (!res.ok || !res.data) { setError(true); return; }
      const next = toEvents(Array.isArray(res.data.data) ? res.data.data : []);
      setError(false);
      setLatest(next[0] ?? null);
      const first = known.current.size === 0;
      const added = next.filter((e) => !known.current.has(e.key));
      known.current = new Set(next.map((e) => e.key));
      if (first || reduce || next.length === 0) {
        queue.current = [];
        setQueueLen(0);
        setShown(next);
      } else if (added.length > 0) {
        // Oldest first: each record enters at the top and pushes the previous ones down.
        queue.current = [...queue.current, ...added.reverse()];
        gap.current = Math.min(2500, Math.max(400, Math.floor((POLL_MS - 2000) / queue.current.length)));
        setQueueLen(queue.current.length);
      }
    } catch {
      setError(true);
    } finally {
      inflight.current = false;
    }
  }, [reduce]);

  // Is the panel on screen?
  useEffect(() => {
    const el = box.current;
    if (!el || typeof IntersectionObserver === 'undefined') return undefined;
    const io = new IntersectionObserver(([e]) => setVisible(e.isIntersecting), { threshold: 0.05 });
    io.observe(el);
    return () => io.disconnect();
  }, [allowed]);

  useEffect(() => {
    if (!allowed || paused || !visible) return undefined;
    void load();
    const id = window.setInterval(() => { if (!document.hidden) void load(); }, POLL_MS);
    // Back on the tab: read at once (the timer did not run while it was hidden).
    const onVisible = () => { if (!document.hidden) void load(); };
    document.addEventListener('visibilitychange', onVisible);
    return () => { window.clearInterval(id); document.removeEventListener('visibilitychange', onVisible); };
  }, [allowed, paused, visible, load]);

  // Waterfall: queued records appear one by one (waits while paused).
  useEffect(() => {
    if (paused || queueLen === 0) return undefined;
    const id = window.setTimeout(() => {
      const ev = queue.current.shift();
      setQueueLen(queue.current.length);
      if (!ev) return;
      setFresh(ev.key);
      setShown((prev) => [ev, ...(prev ?? [])].slice(0, MAX_ROWS));
    }, gap.current);
    return () => window.clearTimeout(id);
  }, [paused, queueLen]);

  // Lag: when the newest event is older than 2 minutes the status says how old it is instead of "Live".
  const lagMin = useMemo(() => {
    const first = latest?.time;
    if (!first) return 0;
    const d = fromZonedInput(first.replace(' ', 'T').slice(0, 19), timeZone);
    return d ? Math.max(0, Math.round((Date.now() - d.getTime()) / 60_000)) : 0;
    // eslint-disable-next-line react-hooks/exhaustive-deps -- latest changes on every poll
  }, [latest, timeZone]);

  if (!allowed) return null;

  const behind = lagMin >= 2;
  const openAllHref = '/reports?tab=catalog&open=' + encodeURIComponent(REPORT);
  const openEvent = (e: Ev) => {
    const d = fromZonedInput(e.time.replace(' ', 'T').slice(0, 19), timeZone);
    const p = new URLSearchParams({ tab: 'catalog', open: REPORT });
    if (d) { p.set('from', new Date(d.getTime() - 60_000).toISOString()); p.set('to', new Date(d.getTime() + 60_000).toISOString()); }
    if (e.user) { p.append('rp', 'db_user'); p.append('rv', `=${e.user}`); }
    router.push(`/reports?${p.toString()}`);
  };
  const dur = (m: number) => (m >= 60 ? t('homeX.durHour', { n: Math.floor(m / 60) }) : t('homeX.durMin', { n: m }));
  const tip = (e: Ev) => [e.time && `${e.time} (${timeZone})`, e.user, e.verb, e.object, e.source && `${t('homeX.stream.colSource')}: ${e.source}`, e.client && `${t('homeX.stream.colClient')}: ${e.client}`, e.sql].filter(Boolean).join('\n');

  const rows = rowsForGroups(shown ?? [], rowCount);
  // Two data columns fit the panel: the object (when the event names one) follows the operation in the same cell; a failed event shows
  // its operation as a danger badge. Every field is also in the row tooltip.
  const columns: Column<Ev>[] = [
    { key: 'time', header: t('homeX.stream.colTime'), className: 'w-[72px] whitespace-nowrap tabular-nums !text-muted', render: (e) => <span title={tip(e)}>{e.time.slice(11, 19) || e.time}</span> },
    { key: 'user', header: t('homeX.stream.colUser'), className: 'max-w-0 w-[30%]', render: (e) => <span className="block truncate font-medium" title={e.user}>{e.user || '—'}</span> },
    {
      key: 'verb',
      header: t('homeX.stream.colVerb'),
      className: 'max-w-0',
      render: (e) => (
        <span className="flex min-w-0 items-center gap-1.5" title={[e.failed ? t('homeX.stream.failed') : '', e.verb, e.object].filter(Boolean).join(' ')}>
          {e.failed ? <StatusBadge tone="danger" className={`min-w-0 ${e.object ? 'max-w-[65%] shrink-0' : ''}`} label={e.verb || t('homeX.stream.failed')} /> : <span className={`min-w-0 truncate text-muted ${e.object ? 'max-w-[65%] shrink-0' : ''}`}>{e.verb || '—'}</span>}
          {e.object && <span className="min-w-0 truncate font-medium" data-testid="activity-live-object">{e.object}</span>}
        </span>
      ),
    },
  ];

  const status = paused
    ? <StatusBadge tone="neutral" label={t('homeX.stream.paused')} />
    : behind || error
    ? <StatusBadge tone="warn" label={behind ? t('homeX.stream.behind', { d: dur(lagMin) }) : t('homeX.stream.unavailable')} />
    : <StatusBadge tone="ok" label={t('homeX.stream.live')} />;

  return (
    <section ref={box} aria-labelledby="home-live-title" data-testid="activity-live-stream" className={`flex h-full min-h-0 flex-col overflow-hidden rounded-lg border border-border bg-surface ${className}`}>
      <div className="flex shrink-0 flex-wrap items-center justify-between gap-x-3 gap-y-1 border-b border-border-strong px-4 pb-2.5 pt-3">
        <h3 id="home-live-title" className="text-sm font-medium text-foreground">{t('homeX.stream.title')}</h3>
        <div className="flex items-center gap-2 text-xs">
          <span role="status" data-testid="activity-live-status">{status}</span>
          <Button
            variant="ghost"
            size="icon-xs"
            onClick={() => setUserPaused((v) => !v)}
            aria-pressed={userPaused}
            aria-label={userPaused ? t('homeX.stream.resume') : t('homeX.stream.pause')}
            title={userPaused ? t('homeX.stream.resume') : t('homeX.stream.pause')}
            data-testid="activity-live-pause"
            icon={userPaused ? <Play className="h-3.5 w-3.5" /> : <Pause className="h-3.5 w-3.5" />}
          />
          <Link href={openAllHref} data-testid="activity-live-open" className="inline-flex items-center gap-0.5 text-primary hover:underline">
            {t('homeX.stream.openAll')}
            <ChevronRight className="h-3 w-3" aria-hidden="true" />
          </Link>
        </div>
      </div>

      {/* Takes the remaining height; as many whole rows as fit are drawn, an expanded group scrolls inside the panel. */}
      <div
        ref={rowsRef}
        className="relative min-h-0 flex-1 overflow-y-auto"
        onMouseEnter={() => setHold(true)}
        onMouseLeave={() => setHold(false)}
        onFocus={() => setHold(true)}
        onBlur={(e) => { if (!e.currentTarget.contains(e.relatedTarget as Node | null)) setHold(false); }}
      >
        {shown === null && !error ? (
          <div role="status" aria-busy="true" data-testid="activity-live-skeleton" className="divide-y divide-border">
            {Array.from({ length: rowCount }, (_, i) => (
              <div key={i} style={{ height: ROW_H }} className="grid grid-cols-[64px_1fr_1fr] items-center gap-3 px-4">
                <Skeleton className="h-3 w-10" /><Skeleton className="h-3 w-3/4" /><Skeleton className="h-3 w-2/3" />
              </div>
            ))}
          </div>
        ) : error && !shown ? (
          <div className="flex h-full items-center justify-center gap-3 px-4 text-center text-sm text-muted" role="alert" data-testid="activity-live-error">
            {t('homeX.stream.error')}
            <Button variant="secondary" size="sm" onClick={() => void load()}>{t('homeX.stream.retry')}</Button>
          </div>
        ) : shown && shown.length === 0 ? (
          <p className="flex h-full items-center justify-center px-4 text-center text-sm text-muted" data-empty-state data-testid="activity-live-empty">{t('homeX.stream.empty')}</p>
        ) : (
          <DataTable
            dense
            columns={columns}
            rows={rows}
            rowKey={(e) => e.key}
            onRowClick={openEvent}
            rowLabel={(e) => `${t('homeX.stream.rowOpen')}: ${e.user || '—'} ${e.verb}`}
            rowClassName={(e) => (fresh === e.key ? 'qs-flow-in' : '')}
            groupBy={{ key: groupKey }}
            rowTestId="activity-live-row"
            ariaLabel={t('homeX.stream.title')}
          />
        )}
      </div>
    </section>
  );
}
