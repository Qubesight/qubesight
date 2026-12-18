// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Session timeline (2.0.139, docs/SESSION_TIMELINE.md): the story of one session in a single window. Header row (duration, counts, who/from where),
// phase strip (time axis; long sessions fold into at most 24 phases at long gaps) and a paged event list (36 px rows, millisecond
// time, elapsed time since the previous event). The page does not scroll: only the list itself does. Explanations are in the (i) hints.

import React, { Suspense, useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { ArrowRightLeft, CircleDot, Download, History, LogIn, LogOut, ShieldAlert, XCircle } from 'lucide-react';
import { useI18n } from '@/i18n';
import { fetchWithRetry } from '@/lib/api';
import { apiErrorText } from '@/lib/apiError';
import { formatShape, type DateShape } from '@/lib/timezone';
import { fmtNum, intlLocale } from '@/lib/format';
import { utcIso } from '@/lib/series';
import { Btn, BtnLink, CodeBlock, Modal } from '@/components/assurance/shared';
import StatusBadge from '@/components/ui/StatusBadge';
import InfoHint from '@/components/ui/InfoHint';
import MetaList from '@/components/ui/MetaList';
import { useConfigAccess } from '@/components/shell/useConfigAccess';
import type { InvestigateSubject } from '@/components/dashboards/InvestigatePanel';
import { clientList } from './clientList';

// The Investigate panel imports this file too: loaded lazily so there is no circular static dependency.
const InvestigatePanel = React.lazy(() => import('@/components/dashboards/InvestigatePanel'));

export interface SessionTimelineSubject {
  /** A moment within the session (event time, RFC 3339). */
  at: string;
  session?: string | null;
  server?: string;
  user?: string;
  client?: string;
  program?: string;
}

/** Can the timeline be opened: session id or (without an id) user + client. */
export function canOpenSessionTimeline(s: SessionTimelineSubject): boolean {
  return !!s.at && (!!(s.session && s.session.trim()) || (!!s.user && s.user !== '?' && !!s.client && s.client !== '?'));
}

type Loc = { tr: string; en: string };
interface Key { session: string; server: string; split_user?: string; user?: string; client?: string; program?: string; from: string; to: string; keyed_by: 'session' | 'derived'; prev_disc_at?: string; next_conn_at?: string }
interface Summary {
  start: string; end: string; duration_ms: number; approx_start: boolean; approx_end: boolean; total: number; statements: number; errors: number;
  failed_logins: number; violations: number; switches: number; sensitive: number; by_class: Record<string, number>; users: string[]; effective_users: string[];
  clients: string[]; client_hosts: string[]; programs: string[]; databases: string[]; servers: string[]; max_gap_ms: number; long_pause_ms: number;
  reused: boolean; alternatives: { server: string; events: number }[];
}
interface Phase {
  index: number; from: string; to: string; duration_ms: number; gap_before_ms: number; count: number; by_class: Record<string, number>; errors: number;
  switches: number; sensitive: number; recon: number; violations: number; kind: string; flags: string[]; top_verbs: string[]; top_objects: string[];
}
export interface TimelineEvent {
  id: string; cursor: string; time: string; gap_ms: number; kind: string; request_type: string; class: string; verb: string; objects: string; sensitive: boolean;
  sql: string; ok: boolean; error: string; user: string; effective_user: string; client: string; client_host: string; program: string; server: string;
  database: string; rows: string; response_ms: string; switch: boolean; masked_at_ingest: boolean; risk: number; rule: string; session_id: string;
}
interface PageInfo { has_older: boolean; has_newer: boolean; older?: string; newer?: string }
interface Resp {
  key: Key; summary?: Summary; phases?: Phase[]; folded?: boolean; events: TimelineEvent[]; page: PageInfo; notes: Loc[];
  sensitive_objects: { db: string; object: string; level: string; labels: string[] }[];
}

const API = '/api/v1/analysis/session-timeline';
const PAGE = 200;
const KEEP = 1500; // maximum rows kept in memory (the far end is dropped and re-read with the cursor)

/** Color of the phase kinds (strip). */
const SEP = ' \u00b7 ';
const KIND_BG: Record<string, string> = {
  connect: 'bg-tertiary', session: 'bg-tertiary', read: 'bg-info', recon: 'bg-primary', change: 'bg-warning', schema: 'bg-danger', privilege: 'bg-danger', exec: 'bg-success',
};

function keyParams(k: Key, extra: Record<string, string> = {}): URLSearchParams {
  const p = new URLSearchParams();
  p.set('session', k.session || '');
  if (k.server) p.set('server', k.server);
  if (k.split_user) p.set('split_user', k.split_user);
  if (k.keyed_by === 'derived') {
    p.set('user', k.user || '');
    p.set('client', k.client || '');
    if (k.program) p.set('program', k.program);
  }
  p.set('from', k.from);
  p.set('to', k.to);
  // A reused session id: the neighbouring sessions' disconnect / connect rows that share this session's first / last millisecond.
  if (k.prev_disc_at) p.set('prev_disc_at', k.prev_disc_at);
  if (k.next_conn_at) p.set('next_conn_at', k.next_conn_at);
  for (const [n, v] of Object.entries(extra)) p.set(n, v);
  return p;
}

async function getJSON(url: string): Promise<{ data: Resp | null; err: string }> {
  const r = await fetchWithRetry<Resp>(url, { maxRetries: 0, useCache: false, bypassCache: true, timeoutMs: 70000 });
  return { data: r.ok ? (r.data as Resp) : null, err: r.ok ? '' : apiErrorText(r.error) || `HTTP ${r.status}` };
}

type TFn = (key: string, params?: Record<string, string | number>) => string;

/** Elapsed time since the previous event: "+47 ms", "+2 s 13 ms", "+2 min 13 s". */
export function fmtGap(ms: number, t: TFn): string {
  if (ms < 0) return '';
  if (ms < 1000) return t('stl.gap.ms', { ms });
  const s = Math.floor(ms / 1000);
  if (s < 60) return t('stl.gap.s', { s, ms: ms % 1000 });
  const m = Math.floor(s / 60);
  if (m < 60) return t('stl.gap.m', { m, s: s % 60 });
  const h = Math.floor(m / 60);
  if (h < 48) return t('stl.gap.h', { h, m: m % 60 });
  return t('stl.gap.d', { d: Math.floor(h / 24), h: h % 24 });
}

export function fmtSpan(ms: number, t: TFn): string {
  if (ms < 1000) return t('stl.dur.ms', { ms: Math.max(0, ms) });
  const s = Math.floor(ms / 1000);
  if (s < 60) return t('stl.dur.s', { s });
  const m = Math.floor(s / 60);
  if (m < 60) return t('stl.dur.m', { m, s: s % 60 });
  const h = Math.floor(m / 60);
  if (h < 48) return t('stl.dur.h', { h, m: m % 60 });
  return t('stl.dur.d', { d: Math.floor(h / 24), h: h % 24 });
}

// Event times in the shared shape: milliseconds in the event rows (statements follow each other closely), seconds in the header.
const TIME_MS: DateShape = { date: false, time: 'ms' };
const DATE_TIME_MS: DateShape = { year: false, time: 'ms' };
const DATE_TIME: DateShape = { time: 'second' };
const TIME_ONLY: DateShape = { date: false, time: 'second' };

function KindIcon({ e }: { e: TimelineEvent }) {
  const c = 'w-3.5 h-3.5 shrink-0';
  switch (e.kind) {
    case 'connect': return <LogIn className={`${c} text-muted`} />;
    case 'disconnect': return <LogOut className={`${c} text-muted`} />;
    case 'login_failed':
    case 'error': return <XCircle className={`${c} text-danger`} />;
    case 'violation': return <ShieldAlert className={`${c} text-danger`} />;
    case 'switch': return <ArrowRightLeft className={`${c} text-warning`} />;
  }
  return e.ok ? <CircleDot className={`${c} text-muted`} /> : <XCircle className={`${c} text-danger`} />;
}

export default function SessionTimelinePanel({ subject, onClose }: { subject: SessionTimelineSubject; onClose: () => void }) {
  const { t, locale } = useI18n();
  const canExport = useConfigAccess().can('reports:export');
  const [first, setFirst] = useState<Resp | null>(null);
  const [events, setEvents] = useState<TimelineEvent[]>([]);
  const [page, setPage] = useState<PageInfo>({ has_older: false, has_newer: false });
  const [phase, setPhase] = useState<number | null>(null);
  const [sel, setSel] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  const [inv, setInv] = useState<InvestigateSubject | null>(null);
  const listRef = useRef<HTMLDivElement>(null);
  const L = (l?: Loc) => (l ? (locale === 'en' ? l.en : l.tr) : '');

  useEffect(() => {
    let live = true;
    // The endpoint wants RFC 3339: server time without a zone suffix (e.g. Security dashboard "2026-12-05 10:52:47") is converted to explicit UTC; the browser's local
    // time is not used (2.0.139 lab round 2).
    const atIso = utcIso(subject.at);
    const p = new URLSearchParams({ at: atIso, session: subject.session || '', around: '1', limit: String(PAGE) });
    for (const [n, v] of [['server', subject.server], ['user', subject.user], ['client', subject.client], ['program', subject.program]] as const) {
      if (v && v !== '?') p.set(n, v);
    }
    setBusy(true);
    void getJSON(`${API}?${p.toString()}`).then((r) => {
      if (!live) return;
      setBusy(false);
      if (!r.data) { setErr(r.err); return; }
      setFirst(r.data);
      setEvents(r.data.events);
      setPage(r.data.page);
      // anchor row: the event nearest in time
      const at = Date.parse(atIso);
      let best: TimelineEvent | null = null;
      for (const e of r.data.events) if (!best || Math.abs(Date.parse(e.time) - at) < Math.abs(Date.parse(best.time) - at)) best = e;
      if (best) setSel(best.id);
    });
    return () => { live = false; };
  }, [subject.at, subject.session, subject.server, subject.user, subject.client, subject.program]);

  // Keep the selected row visible (the anchor on first open, the phase's first row when a phase is clicked).
  useEffect(() => {
    if (!sel || !listRef.current) return;
    const el = listRef.current.querySelector(`[data-ev="${sel}"]`) as HTMLElement | null;
    if (el && typeof el.scrollIntoView === 'function') el.scrollIntoView({ block: 'nearest' });
  }, [sel, events]);

  const key = first?.key;
  const sum = first?.summary;
  const phases = useMemo(() => first?.phases || [], [first]);
  const folded = !!first?.folded;
  const multiDay = !!sum && sum.start.slice(0, 10) !== sum.end.slice(0, 10);
  const fmtRowTime = (iso: string) => formatShape(iso, multiDay ? DATE_TIME_MS : TIME_MS, intlLocale());

  const more = useCallback(async (dir: 'older' | 'newer') => {
    if (!key) return;
    const cursor = dir === 'older' ? page.older : page.newer;
    if (!cursor) return;
    setBusy(true);
    const r = await getJSON(`${API}?${keyParams(key, { include: 'events', limit: String(PAGE), [dir === 'older' ? 'before' : 'after']: cursor }).toString()}`);
    setBusy(false);
    if (!r.data) { setErr(r.err); return; }
    const got = r.data.events;
    if (dir === 'older') {
      let next = [...got, ...events];
      let pg: PageInfo = { ...page, has_older: r.data.page.has_older, older: r.data.page.older };
      if (next.length > KEEP) {
        next = next.slice(0, KEEP);
        pg = { ...pg, has_newer: true, newer: next[next.length - 1].cursor };
      }
      setEvents(next);
      setPage(pg);
    } else {
      let next = [...events, ...got];
      let pg: PageInfo = { ...page, has_newer: r.data.page.has_newer, newer: r.data.page.newer };
      if (next.length > KEEP) {
        next = next.slice(next.length - KEEP);
        pg = { ...pg, has_older: true, older: next[0].cursor };
      }
      setEvents(next);
      setPage(pg);
    }
  }, [key, page, events]);

  const openPhase = useCallback(async (ph: Phase | null) => {
    setPhase(ph ? ph.index : null);
    if (!key) return;
    if (!folded) {
      const at = ph ? Date.parse(ph.from) : 0;
      const firstRow = events.find((e) => Date.parse(e.time) >= at);
      if (firstRow) setSel(firstRow.id);
      return;
    }
    setBusy(true);
    const r = await getJSON(`${API}?${keyParams(key, { include: 'events', limit: String(PAGE), ...(ph ? { start: ph.from } : {}) }).toString()}`);
    setBusy(false);
    if (!r.data) { setErr(r.err); return; }
    setEvents(r.data.events);
    setPage(r.data.page);
    setSel(r.data.events[0]?.id ?? null);
  }, [key, folded, events]);

  const selEv = events.find((e) => e.id === sel) || null;
  const exportHref = key ? (() => {
    const ph = folded && phase !== null ? phases[phase] : null;
    const k2 = ph ? { ...key, from: ph.from, to: ph.to } : key;
    return `${API}/export?${keyParams(k2).toString()}`;
  })() : '';

  const title = !key ? t('stl.button')
    : key.keyed_by === 'derived' ? t('stl.titleDerived', { user: key.user || '—', client: key.client || '—' })
      : t('stl.title', { id: key.session });
  const spanMs = sum ? Math.max(1, Date.parse(sum.end) - Date.parse(sum.start)) : 1;

  return (
    <Modal open wide onClose={onClose} title={<span className="inline-flex items-center gap-2"><History className="w-4 h-4" /> {title}</span>}>
      <div className="flex flex-col gap-2 text-sm" data-testid="stl-panel">
        {err && <p className="text-danger break-words text-xs" data-testid="stl-error">{err}</p>}
        {!first && !err && <p className="text-xs text-muted">{t('stl.loading')}</p>}
        {first && sum && sum.total === 0 && <p className="text-xs text-muted" data-testid="stl-empty">{t('stl.empty')}</p>}
        {first && sum && sum.total > 0 && key && (
          <>
            {/* Header: duration and counts */}
            <div className="flex flex-wrap items-center gap-x-3 gap-y-1" data-testid="stl-header">
              <span className="font-mono text-xs text-foreground">{formatShape(sum.start, DATE_TIME, intlLocale())} – {formatShape(sum.end, multiDay ? DATE_TIME : TIME_ONLY, intlLocale())}</span>
              <span className="text-muted">{t('stl.duration', { d: fmtSpan(sum.duration_ms, t) })}</span>
              <span className="font-medium text-foreground tabular-nums" data-testid="stl-total">{t('stl.stats', { n: fmtNum(sum.total), s: fmtNum(sum.statements) })}</span>
              {sum.errors + sum.failed_logins > 0 && <StatusBadge tone="danger" label={t('stl.errors', { n: fmtNum(sum.errors) })} />}
              {sum.switches > 0 && <StatusBadge tone="warn" label={t('stl.switches', { n: fmtNum(sum.switches) })} />}
              {sum.sensitive > 0 && <StatusBadge tone="warn" label={t('stl.sensitive', { n: fmtNum(sum.sensitive) })} />}
              {sum.max_gap_ms > 0 && <span className="text-muted">{t('stl.longest', { d: fmtSpan(sum.max_gap_ms, t) })}</span>}
              {key.keyed_by === 'derived' && <StatusBadge tone="info" label={t('stl.derived')} />}
              {sum.reused && <StatusBadge tone="info" label={t('stl.reused')} />}
              {sum.approx_start && <span className="text-xs text-muted whitespace-nowrap">{t('stl.approxStart')}</span>}
              {sum.approx_end && <span className="text-xs text-muted whitespace-nowrap">{t('stl.approxEnd')}</span>}
              <InfoHint text={t('stl.keyHint')} label={t('stl.button')} testId="stl-key-hint" />
            </div>
            <div className="flex flex-wrap items-center gap-x-3 gap-y-0.5 text-xs" data-testid="stl-who">
              {([
                ['user', sum.users], ['effective', sum.effective_users], ['client', clientList(sum.clients, sum.client_hosts)],
                ['program', sum.programs], ['server', sum.servers], ['db', sum.databases],
              ] as [string, string[]][]).filter(([, v]) => v.length > 0).map(([k, v]) => (
                <span key={k}><span className="text-muted">{t(`stl.who.${k}`)}</span> <span className="font-medium text-foreground">{v.join(', ')}</span></span>
              ))}
              {first.sensitive_objects.length > 0 && (
                <span className="text-warning">{first.sensitive_objects.slice(0, 4).map((o) => `${o.db ? `${o.db}.` : ''}${o.object} (${o.level})`).join(', ')}</span>
              )}
              {sum.alternatives.length > 0 && <span className="text-muted">{t('stl.alternatives', { list: sum.alternatives.map((a) => `${a.server} (${fmtNum(a.events)})`).join(', ') })}</span>}
            </div>

            {/* Phase strip */}
            <div className="space-y-1" data-testid="stl-phases">
              <div className="flex items-center gap-2 text-xs text-muted">
                <span>{t('stl.phases')} ({phases.length})</span>
                <InfoHint text={t('stl.phasesHint', { d: fmtSpan(sum.long_pause_ms, t) })} label={t('stl.phases')} />
                {phase !== null && <button type="button" onClick={() => void openPhase(null)} className="text-primary hover:underline cursor-pointer" data-testid="stl-phase-all">{t('stl.phaseAll')}</button>}
                {folded && <span>{t('stl.folded')}</span>}
              </div>
              <div className="flex h-7 w-full items-stretch" role="list">
                {phases.map((ph, i) => (
                  <React.Fragment key={ph.index}>
                    {i > 0 && (
                      <span className="flex w-10 shrink-0 items-center justify-center text-2xs text-tertiary whitespace-nowrap overflow-hidden" title={fmtGap(ph.gap_before_ms, t)}>
                        {fmtSpan(ph.gap_before_ms, t).split(' ').slice(0, 2).join(' ')}
                      </span>
                    )}
                    <button type="button" role="listitem" onClick={() => void openPhase(ph)} data-testid="stl-phase"
                      title={[t('stl.phaseTip', { kind: t(`stl.kind.${ph.kind}`), n: fmtNum(ph.count), from: fmtRowTime(ph.from), to: fmtRowTime(ph.to) }), ph.flags.map((f) => t(`stl.flag.${f}`)).join(', '), ph.top_verbs.join(', ')].filter(Boolean).join(SEP)}
                      style={{ flexGrow: Math.max(ph.duration_ms, spanMs / 200), flexBasis: 0 }}
                      className={`relative min-w-[6px] rounded-sm cursor-pointer ${KIND_BG[ph.kind] || 'bg-tertiary'} ${phase === ph.index ? 'ring-2 ring-foreground' : 'hover:opacity-80'}`}>
                      {ph.errors > 0 && <span className="absolute inset-x-0 top-0 h-1 rounded-t-sm bg-danger" />}
                      {ph.sensitive > 0 && <span className="absolute inset-x-0 bottom-0 h-1 rounded-b-sm bg-warning" />}
                    </button>
                  </React.Fragment>
                ))}
              </div>
              {phase !== null && phases[phase] && (() => {
                const ph = phases[phase];
                return (
                  <MetaList
                    className="text-xs"
                    testId="stl-phase-info"
                    items={[
                      { label: t('stl.phaseKind'), value: <span className="font-medium">{t(`stl.kind.${ph.kind}`)}</span> },
                      { label: t('stl.phaseEvents'), value: <span className="tabular-nums">{fmtNum(ph.count)}</span> },
                      { label: t('stl.col.time'), value: <span className="font-mono tabular-nums">{fmtRowTime(ph.from)} – {fmtRowTime(ph.to)}</span> },
                      { label: t('stl.phaseFlags'), value: ph.flags.map((f) => t(`stl.flag.${f}`)).join(', '), hidden: ph.flags.length === 0 },
                      { label: t('stl.col.objects'), value: ph.top_objects.join(', '), hidden: ph.top_objects.length === 0 },
                    ]}
                  />
                );
              })()}
            </div>

            {/* Olay listesi */}
            <div className="rounded-md border border-border">
              <div className="grid grid-cols-[112px_96px_128px_120px_150px_1fr] gap-2 border-b border-border-strong bg-surface-2 px-2 py-1 text-xs text-muted">
                <span>{t('stl.col.time')}</span><span>{t('stl.col.gap')}</span><span>{t('stl.col.kind')}</span><span>{t('stl.col.op')}</span><span>{t('stl.col.objects')}</span>
                <span className="inline-flex items-center gap-1">{t('stl.col.sql')} <InfoHint text={`${t('stl.colHint')} ${t('stl.maskHint')}`} label={t('stl.col.sql')} /></span>
              </div>
              <div ref={listRef} className="h-[38vh] min-h-[200px] overflow-y-auto" data-testid="stl-list">
                {page.has_older && (
                  <button type="button" disabled={busy} onClick={() => void more('older')} className="w-full py-1 text-xs text-primary hover:underline cursor-pointer disabled:opacity-50" data-testid="stl-older">{t('stl.older')}</button>
                )}
                {events.map((e) => {
                  const long = e.gap_ms >= (sum.long_pause_ms || 60000);
                  return (
                    <div key={e.id} data-ev={e.id} onClick={() => setSel(sel === e.id ? null : e.id)} data-testid="stl-row"
                      className={`grid h-9 grid-cols-[112px_96px_128px_120px_150px_1fr] items-center gap-2 border-b border-border px-2 text-xs cursor-pointer hover:bg-surface-2 ${sel === e.id ? 'bg-surface-2' : ''}`}>
                      <span className="font-mono text-foreground tabular-nums">{fmtRowTime(e.time)}</span>
                      <span className={`font-mono tabular-nums ${long ? 'font-medium text-warning' : 'text-muted'}`}>{e.gap_ms < 0 ? t('stl.first') : fmtGap(e.gap_ms, t)}</span>
                      <span className="inline-flex items-center gap-1 truncate"><KindIcon e={e} /> <span className={e.ok ? 'text-muted' : 'text-danger'}>{t(`stl.ev.${e.kind}`)}</span></span>
                      <span className="truncate font-medium text-foreground">{[e.class, e.verb].filter(Boolean).join(' ') || '—'}</span>
                      <span className={`truncate ${e.sensitive ? 'font-medium text-warning' : 'text-muted'}`} title={e.objects}>{e.objects || '—'}</span>
                      <span className="truncate font-mono text-foreground" title={e.sql || e.error}>{e.sql || e.error || '—'}</span>
                    </div>
                  );
                })}
                {page.has_newer && (
                  <button type="button" disabled={busy} onClick={() => void more('newer')} className="w-full py-1 text-xs text-primary hover:underline cursor-pointer disabled:opacity-50" data-testid="stl-newer">{t('stl.newer')}</button>
                )}
              </div>
            </div>

            {/* Details of the selected event */}
            {selEv && (
              <div className="max-h-[20vh] overflow-y-auto rounded-md border border-border p-2 text-xs space-y-1.5" data-testid="stl-detail">
                <div className="flex flex-wrap items-center gap-x-3 gap-y-0.5">
                  <span className="font-mono text-foreground">{formatShape(selEv.time, { time: 'ms' }, intlLocale())}</span>
                  <span className="text-muted">{t('stl.who.user')}</span> <span className="font-medium">{selEv.user || '—'}</span>
                  {selEv.effective_user && <><span className="text-muted">{t('stl.who.effective')}</span> <span className="font-medium text-warning">{selEv.effective_user}</span></>}
                  {selEv.rows && <><span className="text-muted">{t('stl.detail.rows')}</span> <span className="tabular-nums">{selEv.rows}</span></>}
                  {selEv.response_ms && <><span className="text-muted">{t('stl.detail.response')}</span> <span className="tabular-nums">{selEv.response_ms} ms</span></>}
                  {selEv.rule && <><span className="text-muted">{t('stl.detail.rule')}</span> <span>{selEv.rule}</span></>}
                  {selEv.masked_at_ingest && <StatusBadge tone="info" label={t('stl.detail.maskedAtIngest')} />}
                </div>
                {selEv.sql && <CodeBlock>{selEv.sql}</CodeBlock>}
                {selEv.error && <p className="text-danger break-words"><span className="text-muted">{t('stl.detail.error')}:</span> {selEv.error}</p>}
                <div className="flex items-center gap-2">
                  <Btn size="sm" testId="stl-investigate" onClick={() => setInv({ time: selEv.time, user: selEv.user, ip: selEv.client, server: selEv.server, db: selEv.database,
                    session_id: selEv.session_id, program: selEv.program, verb: selEv.verb, objects: selEv.objects, sql: selEv.sql })}>{t('stl.detail.investigate')}</Btn>
                  <Btn size="sm" variant="ghost" onClick={() => setSel(null)}>{t('stl.detail.close')}</Btn>
                </div>
              </div>
            )}

            <div className="flex flex-wrap items-center gap-2 border-t border-border pt-2">
              {first.notes.map((n, i) => <span key={i} className="text-xs text-muted">{L(n)}</span>)}
              {canExport && (
                <span className="ml-auto inline-flex items-center gap-1">
                  <BtnLink href={exportHref} download size="sm" testId="stl-export"><Download className="w-3.5 h-3.5" /> {folded && phase !== null ? t('stl.exportPhase') : t('stl.export')}</BtnLink>
                  <InfoHint text={t('stl.exportHint')} label={t('stl.export')} />
                </span>
              )}
            </div>
          </>
        )}
      </div>
      {inv && <Suspense fallback={null}><InvestigatePanel subject={inv} onClose={() => setInv(null)} /></Suspense>}
    </Modal>
  );
}

/** Button for entry points: opens the timeline on click. Does not propagate to row clicks (open/close). */
export function SessionTimelineButton({ subject, compact = false, testId = 'stl-open' }: { subject: SessionTimelineSubject; compact?: boolean; testId?: string }) {
  const { t } = useI18n();
  const [open, setOpen] = useState(false);
  if (!canOpenSessionTimeline(subject)) return null;
  return (
    <span onClick={(e) => e.stopPropagation()} className="inline-flex">
      {compact ? (
        <button type="button" onClick={() => setOpen(true)} title={t('stl.button')} aria-label={t('stl.button')} data-testid={testId}
          className="inline-flex h-6 w-6 items-center justify-center rounded-md text-muted hover:bg-surface-2 hover:text-foreground cursor-pointer">
          <History className="w-3.5 h-3.5" />
        </button>
      ) : (
        <Btn size="sm" onClick={() => setOpen(true)} title={t('stl.button')} testId={testId}><History className="w-3.5 h-3.5" /> {t('stl.button')}</Btn>
      )}
      {open && <SessionTimelinePanel subject={subject} onClose={() => setOpen(false)} />}
    </span>
  );
}
