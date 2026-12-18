// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { Database, Maximize2, RotateCcw, Search, UserRound, X } from 'lucide-react';
import { useSearchParams } from 'next/navigation';
import { useI18n } from '@/i18n';
import { useTimeZone } from '@/lib/timezone';
import { DashLoading, fmtNum, useDashRollup, useOnRefresh, type DashRangeState } from '@/components/dashboards/shared';
import DataTable, { type Column } from '@/components/ui/DataTable';
import InfoHint from '@/components/ui/InfoHint';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import StatusBadge from '@/components/ui/StatusBadge';
import Toolbar from '@/components/ui/Toolbar';
import type { EventCache, Payload, TreeFormat } from './tree';
import { QUERIES_PAGE, SESSIONS_PAGE, buildTree, isExpanded, mmUserLabel, nodeIds } from './tree';
import { sessionEventParams, type MmEventsPage, type MmSubject, type MmUserData, type MmUserRow } from './types';
import { fmtDuration } from './format';
import { MindmapCanvas } from './MindmapCanvas';
import { SessionTimeline } from './SessionTimeline';
import { DetailPanel, type Filters } from './DetailPanel';
import { Skeleton, SkeletonCards } from '@/components/ui/Skeleton';
import { localizeApiBody } from '@/lib/apiError';
import { toZonedInput } from '@/lib/zonedInput';

// Dashboards -> Mindmap: shows a database user's sessions (when opened / closed), the queries run in each session, their sources,
// databases and violations in an interactive mind map. The time window is shared with Dashboards.

function useDebounced<T>(value: T, ms: number): T {
  const [v, setV] = useState(value);
  useEffect(() => {
    const id = window.setTimeout(() => setV(value), ms);
    return () => window.clearTimeout(id);
  }, [value, ms]);
  return v;
}

const enc = encodeURIComponent;

/** Upper limit of the person/database picker list (the server caps query fields at most; the screen says so). */
const MM_PICK_LIMIT = 40;

export default function UserMindmap({ range }: { range: DashRangeState }) {
  const { t } = useI18n();
  const tz = useTimeZone();
  const sp = useSearchParams();

  // ---- subject selection: person (?user=) or database (?database=) ----
  const [subject, setSubject] = useState<MmSubject>(() => (sp.get('database') ? 'db' : 'user'));
  const [user, setUser] = useState<string>(() => sp.get('database') || sp.get('user') || '');
  const [picking, setPicking] = useState(!(sp.get('user') || sp.get('database')));
  const isDb = subject === 'db';
  const [search, setSearch] = useState('');
  const debouncedSearch = useDebounced(search, 300);
  const [users, setUsers] = useState<{ users: MmUserRow[]; rollup?: { ready: boolean; as_of: string } } | null>(null);
  const [usersError, setUsersError] = useState<string | null>(null);
  const [usersSeq, setUsersSeq] = useState(0);
  // The precompute status is shown in the page header (same place as the other dashboard tabs).
  useDashRollup(range, users?.rollup);

  useEffect(() => {
    let cancelled = false;
    setUsersError(null);
    fetch(`/api/v1/analytics/mindmap/users?limit=${MM_PICK_LIMIT}&subject=${subject}${range.query}${debouncedSearch ? `&q=${enc(debouncedSearch)}` : ''}`)
      .then(async (r) => {
        const d = localizeApiBody(await r.json());
        if (!r.ok) throw new Error(d.error || t('dashShared.dataError'));
        if (!cancelled) setUsers(d);
      })
      .catch((e: Error) => { if (!cancelled) setUsersError(e.message); });
    return () => { cancelled = true; };
  }, [range.query, debouncedSearch, usersSeq, subject, t]);

  // ---- selected user's data ----
  const [filters, setFilters] = useState<Filters>({ source: '', db: '', user: '' });
  const [qInput, setQInput] = useState('');
  const q = useDebounced(qInput, 400);
  const [data, setData] = useState<MmUserData | null>(null);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [reloadSeq, setReloadSeq] = useState(0);
  // Header refresh icon: the person list and the selected person's data are refetched.
  useOnRefresh(range.nonce, () => {
    setUsersSeq((n) => n + 1);
    setReloadSeq((n) => n + 1);
  });

  // ---- tree state ----
  const [expanded, setExpanded] = useState<Record<string, boolean>>({});
  const [events, setEvents] = useState<Record<string, EventCache>>({});
  const eventsRef = useRef(events);
  eventsRef.current = events;
  const [sessionsShown, setSessionsShown] = useState(SESSIONS_PAGE);
  const [selected, setSelected] = useState<string>(nodeIds.user);
  const [focus, setFocus] = useState<{ id: string; seq: number } | null>(null);
  const focusSeq = useRef(0);
  const [fitKey, setFitKey] = useState('0');

  // Query page generation: increases when the tree is reset or the search changes; a late response from an old generation is not added back to the tree.
  const evGen = useRef(0);

  const resetTree = useCallback(() => {
    evGen.current += 1;
    setExpanded({});
    setEvents({});
    setSessionsShown(SESSIONS_PAGE);
    setSelected(nodeIds.user);
  }, []);

  useEffect(() => {
    if (!user) { setData(null); return; }
    let cancelled = false;
    setLoading(true);
    setError(null);
    const who = isDb ? `subject=db&database=${enc(user)}${filters.user ? `&user=${enc(filters.user)}` : ''}` : `user=${enc(user)}`;
    const qs = `${who}&limit=60${range.query}${filters.source ? `&source=${enc(filters.source)}` : ''}${filters.db ? `&db=${enc(filters.db)}` : ''}`;
    fetch(`/api/v1/analytics/mindmap/user?${qs}`)
      .then(async (r) => {
        const d = localizeApiBody(await r.json());
        if (!r.ok) throw new Error(d.error || t('dashShared.dataError'));
        if (cancelled) return;
        setData(d as MmUserData);
        resetTree();
        setFitKey(`${subject}|${user}|${range.query}|${filters.source}|${filters.db}|${filters.user}|${reloadSeq}`);
      })
      .catch((e: Error) => { if (!cancelled) { setError(e.message); setData(null); } })
      .finally(() => { if (!cancelled) setLoading(false); });
    return () => { cancelled = true; };
  }, [user, isDb, subject, range.query, filters.source, filters.db, filters.user, reloadSeq, resetTree, t]);

  // When the search text changes, the loaded query pages are invalid.
  const firstQ = useRef(true);
  useEffect(() => {
    if (firstQ.current) { firstQ.current = false; return; }
    evGen.current += 1;
    setEvents({});
    setExpanded((prev) => {
      const next = { ...prev };
      for (const k of Object.keys(next)) if (k.startsWith('o:') || k.startsWith('v:') || k.startsWith('sv:')) next[k] = false;
      return next;
    });
  }, [q]);

  const selectSubject = useCallback((sub: MmSubject, name: string) => {
    // The previous person's/database's map must not stay visible until the new one arrives: data and tree are cleared immediately.
    setData(null);
    setError(null);
    resetTree();
    setSubject(sub);
    setUser(name);
    setPicking(false);
    setFilters({ source: '', db: '', user: '' });
    setQInput('');
    try {
      const url = new URL(window.location.href);
      url.searchParams.delete(sub === 'db' ? 'user' : 'database');
      url.searchParams.set(sub === 'db' ? 'database' : 'user', name);
      window.history.replaceState(null, '', url.toString());
    } catch { /* works even if the address bar cannot be updated */ }
  }, [resetTree]);
  const selectUser = useCallback((u: string) => selectSubject(subject, u), [selectSubject, subject]);

  const clearUser = useCallback(() => {
    setPicking(true);
    try {
      const url = new URL(window.location.href);
      url.searchParams.delete('user');
      url.searchParams.delete('database');
      window.history.replaceState(null, '', url.toString());
    } catch { /* yoksay */ }
  }, []);
  const pickMode = useCallback((sub: MmSubject) => {
    if (sub === subject) return;
    setSubject(sub);
    setUsers(null);
    setSearch('');
  }, [subject]);

  // ---- formatters and tree ----
  const fmt = useMemo<TreeFormat>(() => ({
    t,
    time: (iso) => tz.formatDateTime(iso, { year: false, time: 'second' }),
    clock: (iso) => tz.formatDateTime(iso, { date: false, time: 'second' }),
    duration: (s) => fmtDuration(s, t),
    num: (n) => fmtNum(n),
  }), [t, tz]);

  const built = useMemo(() => (data ? buildTree({ data, expanded, events, sessionsShown, fmt }) : null), [data, expanded, events, sessionsShown, fmt]);

  const askFocus = useCallback((id: string) => {
    focusSeq.current += 1;
    setFocus({ id, seq: focusSeq.current });
  }, []);

  const loadEvents = useCallback((id: string, p: Payload, append: boolean) => {
    if (!user) return;
    let params: Record<string, string>;
    if (p.t === 'op') params = { kind: 'query', ...sessionEventParams(p.s), verb: p.op.verb, order: 'asc' };
    else if (p.t === 'violation') params = { kind: 'violation', rule: p.v.label, order: 'desc' };
    else if (p.t === 'sessviol') params = { kind: 'violation', ...sessionEventParams(p.s), order: 'asc' };
    else return;
    if (filters.source) params.source = filters.source;
    if (filters.db) params.db = filters.db;
    if (filters.user) params.user = filters.user;
    if (q) params.q = q;
    const prev = eventsRef.current[id];
    const offset = append ? prev?.events.length ?? 0 : 0;
    setEvents((cur) => ({ ...cur, [id]: { events: append ? cur[id]?.events ?? [] : [], total: cur[id]?.total ?? 0, loading: true } }));
    const qs = new URLSearchParams({ ...(isDb ? { subject: 'db', database: user } : { user }), limit: String(QUERIES_PAGE), offset: String(offset), ...params });
    new URLSearchParams(range.query.replace(/^&/, '')).forEach((v, k) => qs.set(k, v));
    const gen = evGen.current;
    fetch(`/api/v1/analytics/mindmap/events?${qs.toString()}`)
      .then(async (r) => {
        const d = localizeApiBody(await r.json());
        if (!r.ok) throw new Error(d.error || 'error');
        if (gen !== evGen.current) return;
        const page = d as MmEventsPage;
        setEvents((cur) => ({ ...cur, [id]: { events: append ? [...(cur[id]?.events ?? []), ...page.events] : page.events, total: page.total, loading: false } }));
      })
      .catch((e: Error) => {
        if (gen !== evGen.current) return;
        setEvents((cur) => ({ ...cur, [id]: { events: cur[id]?.events ?? [], total: cur[id]?.total ?? 0, loading: false, error: e.message } }));
      });
  }, [user, isDb, filters.source, filters.db, filters.user, q, range.query]);

  const onNodeClick = useCallback((id: string) => {
    if (!built) return;
    const p = built.index.get(id);
    if (!p) return;
    if (p.t === 'more') {
      if (p.of === 'sessions') setSessionsShown((n) => n + SESSIONS_PAGE);
      else {
        const target = built.index.get(p.of);
        if (target) loadEvents(p.of, target, true);
      }
      return;
    }
    setSelected(id);
    const wasOpen = isExpanded(id, expanded);
    let node = built.root;
    const find = (n: typeof built.root): typeof built.root | undefined => (n.id === id ? n : n.children.map(find).find(Boolean));
    node = find(built.root) || node;
    if (node.expandable) {
      const willOpen = !wasOpen;
      setExpanded((cur) => ({ ...cur, [id]: willOpen }));
      if (willOpen && (p.t === 'op' || p.t === 'violation' || p.t === 'sessviol') && !eventsRef.current[id]) loadEvents(id, p, false);
    }
    askFocus(id);
  }, [built, expanded, loadEvents, askFocus]);

  // Session or verb selection from the timeline / detail panel.
  const focusSession = useCallback((sessionId: string) => {
    if (!data) return;
    const idx = data.sessions.findIndex((s) => s.key === sessionId);
    if (idx < 0) return;
    setSessionsShown((n) => Math.max(n, idx + 1));
    const sid = nodeIds.session(sessionId);
    setExpanded((cur) => ({ ...cur, [nodeIds.branch('sessions')]: true, [sid]: true }));
    setSelected(sid);
    askFocus(sid);
  }, [data, askFocus]);

  const pickOp = useCallback((sessionId: string, verb: string) => {
    if (!data) return;
    const s = data.sessions.find((x) => x.key === sessionId);
    const op = s?.ops.find((o) => o.verb === verb);
    if (!s || !op) return;
    const oid = nodeIds.op(sessionId, verb);
    setExpanded((cur) => ({ ...cur, [nodeIds.branch('sessions')]: true, [nodeIds.session(sessionId)]: true, [oid]: true }));
    setSelected(oid);
    if (!eventsRef.current[oid]) loadEvents(oid, { t: 'op', s, op }, false);
    askFocus(oid);
  }, [data, loadEvents, askFocus]);

  const applyFilter = useCallback((f: Partial<Filters>) => setFilters((cur) => ({ ...cur, ...f })), []);

  const payload = built?.index.get(selected) || built?.index.get(nodeIds.user);
  const selectedSessionId = payload && (payload.t === 'session' || payload.t === 'op' || payload.t === 'sessviol') ? payload.s.key : null;

  // ---- view ----
  if (picking || !user) {
    const pickCols: Column<MmUserRow>[] = [
      {
        key: 'name', header: isDb ? t('mindmap.pick.colDb') : t('mindmap.pick.colUser'),
        render: (u) => <span className={`block max-w-[420px] truncate ${isDb || mmUserLabel(u.user, t) === u.user ? 'font-mono' : 'italic'}`} title={u.user}>{isDb ? u.user : mmUserLabel(u.user, t)}</span>,
      },
      { key: 'sessions', header: t('mindmap.pick.colSessions'), headerClassName: 'text-right', className: 'text-right tabular-nums', render: (u) => fmtNum(u.sessions) },
      { key: 'queries', header: t('mindmap.pick.colQueries'), headerClassName: 'text-right', className: 'text-right tabular-nums', render: (u) => fmtNum(u.queries) },
      {
        key: 'state', header: t('mindmap.pick.colFindings'),
        render: (u) => (u.failed > 0 || u.violations > 0 ? (
          <span className="inline-flex flex-wrap gap-1">
            {u.failed > 0 && <StatusBadge tone="warn" label={t('mindmap.session.failedN', { n: fmtNum(u.failed) })} />}
            {u.violations > 0 && <StatusBadge tone="danger" label={t('mindmap.session.violationsN', { n: fmtNum(u.violations) })} />}
          </span>
        ) : <span className="text-muted">—</span>),
      },
      { key: 'last', header: t('mindmap.pick.colLast'), className: 'whitespace-nowrap tabular-nums text-muted', render: (u) => tz.formatDateTime(u.last_seen) },
    ];
    const capped = !!users && users.users.length >= MM_PICK_LIMIT;
    return (
      <div className="space-y-3 fit:space-y-0 fit:flex fit:flex-col fit:gap-3 fit:flex-1 fit:min-h-0" data-testid="mindmap">
        <Toolbar
          search={{ value: search, onChange: setSearch, placeholder: isDb ? t('mindmap.pick.dbSearch') : t('mindmap.pick.search'), label: isDb ? t('mindmap.pick.dbSearch') : t('mindmap.pick.search'), testId: 'mm-user-search', widthClass: 'w-72' }}
          segmented={
            <SegmentedFilter
              label={t('mindmap.pick.title')}
              value={subject}
              onChange={(m) => pickMode(m as MmSubject)}
              options={(['user', 'db'] as MmSubject[]).map((m) => ({ id: m, testId: `mm-mode-${m}`, label: m === 'db' ? t('mindmap.pick.modeDb') : t('mindmap.pick.modeUser') }))}
            />
          }
          meta={
            <span className="inline-flex items-center gap-1">
              {capped ? <span data-testid="mm-pick-cap">{t('mindmap.pick.capShort', { n: MM_PICK_LIMIT })}</span> : null}
              <InfoHint text={[isDb ? t('mindmap.pick.dbSubtitle') : t('mindmap.pick.subtitle'), capped ? (isDb ? t('mindmap.pick.capNoteDb', { n: MM_PICK_LIMIT }) : t('mindmap.pick.capNote', { n: MM_PICK_LIMIT })) : ''].filter(Boolean).join(' ')} label={t('mindmap.pick.title')} />
            </span>
          }
        />
        <div className="rounded-lg border border-border bg-surface fit:flex-1 fit:min-h-0 fit:overflow-auto custom-scrollbar">
          {usersError && <div className="p-3"><DashLoading error={usersError} /></div>}
          {!usersError && !users && <div className="p-3"><SkeletonCards count={6} /></div>}
          {users && (
            <DataTable
              columns={pickCols}
              rows={users.users}
              rowKey={(u) => u.user}
              onRowClick={(u) => selectUser(u.user)}
              rowLabel={(u) => u.user}
              rowTestId="mm-user-card"
              stickyHeader
              emptyTitle={users.rollup && !users.rollup.ready ? t('dashShared.rollupBuilding') : isDb ? t('mindmap.pick.dbEmpty') : t('mindmap.pick.empty')}
            />
          )}
        </div>
      </div>
    );
  }

  return (
    <div className="space-y-3 fit:space-y-0 fit:flex fit:flex-col fit:gap-3 fit:flex-1 fit:min-h-0" data-testid="mindmap">
      <div className="flex items-center gap-2 flex-wrap rounded-lg border border-border bg-surface px-3 py-2 shrink-0">
        {isDb ? <Database className="w-4 h-4 text-muted shrink-0" /> : <UserRound className="w-4 h-4 text-muted shrink-0" />}
        <span className="text-sm font-medium font-mono text-foreground break-all" data-testid="mm-current-user">{isDb ? user : mmUserLabel(user, t)}</span>
        <button type="button" onClick={clearUser} className="text-xs px-2 h-7 rounded-md border border-border-strong text-muted hover:text-foreground hover:bg-surface-2 cursor-pointer">{isDb ? t('mindmap.pick.dbChange') : t('mindmap.pick.change')}</button>
        <span className="mx-1 h-4 w-px bg-border" />
        {filters.source && <Chip label={`${t('mindmap.filter.source')}: ${filters.source}`} onClear={() => applyFilter({ source: '' })} clear={t('mindmap.filter.clear')} />}
        {filters.db && <Chip label={`${t('mindmap.filter.db')}: ${filters.db}`} onClear={() => applyFilter({ db: '' })} clear={t('mindmap.filter.clear')} />}
        {filters.user && <Chip label={`${t('mindmap.filter.user')}: ${mmUserLabel(filters.user, t)}`} onClear={() => applyFilter({ user: '' })} clear={t('mindmap.filter.clear')} />}
        <div className="relative ml-auto">
          <Search className="w-3.5 h-3.5 absolute left-2 top-1/2 -translate-y-1/2 text-muted" />
          <input value={qInput} onChange={(e) => setQInput(e.target.value)} placeholder={t('mindmap.searchSql')} aria-label={t('mindmap.searchSql')} data-testid="mm-sql-search"
            className="w-56 h-8 bg-background border border-border-strong rounded-md pl-7 pr-2 text-sm text-foreground placeholder:text-muted focus:outline-none focus:border-primary" />
        </div>
        <button type="button" onClick={() => { resetTree(); setFitKey(`${user}|${Date.now()}`); }} title={t('mindmap.collapse')}
          aria-label={t('mindmap.collapse')} className="h-8 w-8 inline-flex items-center justify-center rounded-md text-muted hover:text-foreground hover:bg-surface-2 cursor-pointer"><RotateCcw className="w-3.5 h-3.5" /></button>
        <button type="button" onClick={() => setFitKey(`${user}|fit|${Date.now()}`)} title={t('mindmap.fit')}
          aria-label={t('mindmap.fit')} className="h-8 w-8 inline-flex items-center justify-center rounded-md text-muted hover:text-foreground hover:bg-surface-2 cursor-pointer"><Maximize2 className="w-3.5 h-3.5" /></button>
      </div>

      {loading && !data && !error && (
        <div className="space-y-3" aria-hidden="true">
          <Skeleton className="h-20 w-full rounded-lg" />
          <div className="grid gap-3 xl:grid-cols-[minmax(0,1fr)_400px]">
            <Skeleton className="h-[clamp(540px,76vh,820px)] w-full rounded-lg" />
            <Skeleton className="h-[420px] w-full rounded-lg" />
          </div>
        </div>
      )}
      {error && <DashLoading error={error} onRetry={() => setReloadSeq((n) => n + 1)} />}

      {data && built && (
        <>
          {data.sessions.length === 0 ? (
            <p className="text-sm text-muted rounded-lg border border-border bg-surface p-4" data-testid="mm-empty">{t('mindmap.noSessions')}</p>
          ) : (
            <SessionTimeline
              sessions={data.sessions}
              selectedId={selectedSessionId}
              onSelect={focusSession}
              onApplyRange={(f, to) => {
                // The visible range becomes the shared Dashboards time window: data (including the session boundary) is reloaded only for this range.
                range.setFrom(toZonedInput(f, tz.timeZone));
                range.setTo(toZonedInput(to, tz.timeZone));
                range.setWin('custom');
              }}
            />
          )}
          {/* On a short screen the mind map and detail panel fill the rest of the page (no fixed 820 px cap); the panel scrolls inside itself. */}
          <div className="grid gap-3 xl:grid-cols-[minmax(0,1fr)_400px] fit:flex-1 fit:min-h-[420px] fit:grid-rows-[minmax(0,1fr)]">
            <div className="relative h-[clamp(540px,76vh,820px)] fit:h-auto fit:min-h-0 rounded-lg border border-border bg-background overflow-hidden" data-testid="mm-canvas">
              {loading && <div className="absolute inset-x-0 top-0 z-10 h-0.5 bg-primary" />}
              <MindmapCanvas root={built.root} selectedId={selected} fitKey={fitKey} focus={focus} onNodeClick={onNodeClick} />
            </div>
            <DetailPanel user={user} subject={subject} payload={payload} data={data} rangeQuery={range.query} filters={filters} q={q} onFilter={applyFilter} onPickOp={pickOp} onOpenPerson={(u) => selectSubject('user', u)} />
          </div>
        </>
      )}
    </div>
  );
}

function Chip({ label, onClear, clear }: { label: string; onClear: () => void; clear: string }) {
  return (
    <span data-testid="mm-chip" className="inline-flex items-center gap-1 px-2 h-7 rounded-md border border-border-strong text-sm text-foreground font-medium">
      {label}
      <button type="button" onClick={onClear} aria-label={clear} title={clear} className="cursor-pointer hover:text-foreground"><X className="w-3 h-3" /></button>
    </span>
  );
}
