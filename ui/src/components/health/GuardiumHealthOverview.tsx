// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { useWholeRowFit } from '@/lib/useWholeRowFit';
import Link from 'next/link';
import { BellRing, ExternalLink, Info, RefreshCw, Server, Trash2 } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useAuth } from '@/lib/auth';
import { useConfirm } from '@/components/ui/ConfirmModal';
import { fmtShortTime, fmtTime, fmtPct } from '@/lib/format';
import { Kpi, KpiRow } from '@/components/ui/Kpi';
import { ErrorBox, Modal, Panel, apiCall, apiGet } from '@/components/assurance/shared';
import Button from '@/components/ui/Button';
import DataTable, { type Column } from '@/components/ui/DataTable';
import EmptyState from '@/components/ui/EmptyState';
import MetaList from '@/components/ui/MetaList';
import Notice from '@/components/ui/Notice';
import RowActions from '@/components/ui/RowActions';
import StatusBadge, { type BadgeTone } from '@/components/ui/StatusBadge';
import Toolbar from '@/components/ui/Toolbar';
import { SkeletonKpi, SkeletonPanelFrame, SkeletonRows } from '@/components/ui/Skeleton';
import InfoHint from '@/components/ui/InfoHint';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import { DATA_ACTION_ROLES, roleMayRead } from '@/lib/roleReads';
import { canonicalRole } from '@/lib/nav';

// Guardium instant health summary: a one-glance answer to "is anything wrong?". Data comes from the online reports the server reads every 5 minutes
// (Managed Units, S-TAP Status Monitor, S-TAP Events, GIM reports) and from SNMP / Buff Usage samples; this screen never calls Guardium itself.

type HState = 'up' | 'degraded' | 'down' | 'unknown';
type Series = (number | null)[];

interface Counts { total: number; up: number; degraded: number; down: number; unknown: number }
interface Metrics {
  status: string; sample_at?: string; cpu_percent?: number; memory_percent?: number; root_disk_percent?: number; var_disk_percent?: number;
  uptime_seconds?: number; rx_bytes_per_second?: number; tx_bytes_per_second?: number; spark?: Record<string, Series>;
}
interface BufferInfo { sample_at?: string; free_buffer_percent?: number; analyzer_queue?: number; logger_queue?: number; analyzer_drops?: number; priority_drops?: number; spark?: Record<string, Series> }
interface Finding { metric: string; value: number; threshold: number; severity: string }
interface Device {
  cm_ip: string; key: string; name: string; ip: string; role: string; state: HState; reason: string; detail?: string; version?: string; patch?: string; policy?: string;
  since?: string; first_seen?: string; last_up?: string; last_down?: string; last_seen?: string; availability_24h?: number; strip: string[];
  snmp?: Metrics; buffer?: BufferInfo; agents: Counts; findings?: Finding[];
}
interface GimInfo {
  key: string; name: string; state: HState; reason: string; detail?: string; os?: string; vendor?: string; version?: string; client_ip?: string; reports_to?: string; since?: string;
  modules?: { name: string; state: string; version: string; scheduled?: boolean }[]; outdated?: { name: string; current: string; latest: string }[];
}
interface Engine { db_type?: string; instance?: string; status?: string; state?: string; active?: boolean; port?: string; last_response?: string }

/** Engine state from the server's stable code (up | down | unknown); older servers only send active. */
const engineState = (e: Engine): string => (e.state === 'up' || e.state === 'down' || e.state === 'unknown' ? e.state : e.active ? 'up' : 'down');
interface Agent {
  cm_ip: string; key: string; name: string; type: 'stap' | 'uc' | 'gim'; state: HState; reason: string; detail?: string; version?: string; collector_key?: string; collector_name?: string;
  since?: string; first_seen?: string; last_up?: string; last_down?: string; last_seen?: string; availability_24h?: number; strip: string[]; engines?: Engine[]; ktap?: boolean; tee?: boolean; gim?: GimInfo;
}
interface Issue {
  id: string; severity: 'critical' | 'high' | 'medium'; kind: string; cm_ip: string; key: string; name: string; parent?: string; role?: string; state: HState; reason: string; detail?: string;
  since?: string; last_up?: string; alert_id?: number; alert_status?: string;
}
interface HealthEvent { ts: string; cm_ip: string; kind: string; key?: string; name?: string; source: string; severity: string; from_state?: string; to_state?: string; message?: string }
interface Run { cm_ip: string; name: string; last_run_at?: string; last_ok: boolean; last_error?: string; last_success_at?: string; duration_ms?: number; stale: boolean; interval_minutes: number }
interface PolicyAlarm { rule: string; policy: string; severity: string; count: number; last_at: string }
interface Overview {
  generated_at: string; configured: boolean; verdict: 'ok' | 'attention' | 'critical' | 'unknown'; interval_minutes: number; collected_at?: string;
  summary: Record<'units' | 'agents' | 'gim', Counts>; gim_outdated: number; runs: Run[]; issues: Issue[]; devices: Device[]; agents: Agent[]; events: HealthEvent[];
  alarms: { open_health: number; open_critical: number; open_policy: number; policy_violations_24h: number; policy_top?: PolicyAlarm[] };
}

// Strip cells are a chart, not a state label: one colour per 30-minute slice.
const DOT: Record<string, string> = { up: 'bg-success', degraded: 'bg-warning', down: 'bg-danger', unknown: 'bg-muted/60', none: 'bg-surface-2' };
/** Health state -> badge tone (one mapping for devices, agents, GIM clients and engines). */
const STATE_TONE: Record<string, BadgeTone> = { up: 'ok', degraded: 'warn', down: 'danger', unknown: 'neutral' };
const SEVERITY_TONE: Record<string, BadgeTone> = { critical: 'danger', high: 'warn', medium: 'info', warning: 'warn', info: 'info' };

function shortVersion(v?: string): string {
  if (!v) return '—';
  const m = v.match(/^(?:STAP-)?(\d+(?:\.\d+)+)/);
  return m ? m[1] : v.length > 18 ? `${v.slice(0, 18)}…` : v;
}

function secondsSince(iso?: string, now = Date.now()): number | null {
  if (!iso) return null;
  const t = new Date(iso).getTime();
  if (Number.isNaN(t) || new Date(iso).getFullYear() <= 1970) return null;
  return Math.max(0, Math.round((now - t) / 1000));
}

/** If the status has not changed since monitoring began, "since" is only the monitoring duration (not a true uninterrupted duration). */
function watching(since?: string, firstSeen?: string): boolean {
  if (!since || !firstSeen) return false;
  return Math.abs(new Date(since).getTime() - new Date(firstSeen).getTime()) < 5000;
}

/** 30-minute status strip for the last 24 hours: each cell shows the worst status in that slice. */
function Strip({ cells, title }: { cells: string[]; title: string }) {
  return (
    <span className="inline-flex items-center gap-px h-3" title={title}>
      {cells.map((c, i) => <span key={i} className={`block w-[2px] h-3 rounded-[1px] ${DOT[c] || DOT.none}`} />)}
    </span>
  );
}

function Spark({ points, className = 'text-primary' }: { points?: Series; className?: string }) {
  if (!points || points.every((p) => p === null || p === undefined)) return null;
  const w = 64;
  const h = 16;
  const step = w / Math.max(1, points.length - 1);
  let d = '';
  let pen = false;
  points.forEach((p, i) => {
    if (p === null || p === undefined) { pen = false; return; }
    const y = h - 1 - (Math.min(Math.max(p, 0), 100) / 100) * (h - 2);
    d += `${pen ? 'L' : 'M'}${(i * step).toFixed(1)},${y.toFixed(1)} `;
    pen = true;
  });
  return (
    <svg width={w} height={h} viewBox={`0 0 ${w} ${h}`} className={className} aria-hidden>
      <path d={d} fill="none" stroke="currentColor" strokeWidth="1.25" strokeLinejoin="round" strokeLinecap="round" />
    </svg>
  );
}

function pct(v?: number): string {
  return v === undefined || v === null || Number.isNaN(v) ? '—' : fmtPct(v, 0);
}

/** "SHA-256 A3BE3D81..." or "A3:BE:3D:81:..." -> first 4 bytes + "..." (full value goes in the tooltip). */
export function shortFingerprint(detail?: string): string {
  const raw = (detail || '').replace(/^SHA-256\s*/i, '').trim();
  if (!raw) return '';
  const hex = raw.replace(/:/g, '').toUpperCase();
  if (!/^[0-9A-F]+$/.test(hex) || hex.length <= 8) return raw;
  return `SHA-256 ${hex.slice(0, 8).replace(/(..)(?!$)/g, '$1:')}…`;
}

type EventFilter = 'all' | 'transition' | 'stap_event' | 'gim_event' | 'user_action';
interface EventRow extends HealthEvent { idx: number; text: string; tone: BadgeTone }

/**
 * Guardium health overview. `lead` is the health sub-view switch: it shares the first toolbar row with the verdict and "Check now",
 * so the tab has one control row instead of a second tab strip.
 */
export default function GuardiumHealthOverview({ lead }: { lead?: React.ReactNode }) {
  const { t, locale } = useI18n();
  const [data, setData] = useState<Overview | null>(null);
  const [error, setError] = useState('');
  const [loading, setLoading] = useState(true);
  const [checking, setChecking] = useState<{ requestedAt: number; startedAt: number } | null>(null);
  const [actionError, setActionError] = useState('');
  const [agentFilter, setAgentFilter] = useState<'all' | 'problems'>('all');
  const [eventFilter, setEventFilter] = useState<EventFilter>('all');
  const [eventsOpen, setEventsOpen] = useState(false);
  const [detail, setDetail] = useState<string | null>(null);
  const [deleting, setDeleting] = useState<string | null>(null);
  const [agentNote, setAgentNote] = useState<{ ok: boolean; text: string } | null>(null);
  const { user } = useAuth();
  const isAdmin = user?.role === 'admin';
  // "Check now" starts a round on the appliances: the server refuses it to the auditor (read-only).
  const canCheck = roleMayRead(canonicalRole(user?.role), DATA_ACTION_ROLES);
  const [ask, confirmEl] = useConfirm();
  const seq = useRef(0);

  const load = useCallback(async (silent = true) => {
    const my = ++seq.current;
    if (!silent) setLoading(true);
    const r = await apiGet<Overview>('/api/v1/guardium/health/overview');
    if (my !== seq.current) return;
    if (r.ok && r.data) {
      // The server may send empty lists as null; the screen always expects arrays.
      const d = r.data;
      setData({ ...d, issues: d.issues || [], devices: d.devices || [], agents: d.agents || [], events: d.events || [], runs: d.runs || [], summary: d.summary || ({} as Overview['summary']) });
      setError('');
    } else if (!r.ok) {
      setError(r.error);
    }
    setLoading(false);
  }, []);

  useEffect(() => { void load(false); }, [load]);
  useEffect(() => {
    const id = window.setInterval(() => { if (!document.hidden) void load(true); }, checking ? 3000 : 30000);
    return () => window.clearInterval(id);
  }, [load, checking]);
  // "Check now": the worker picks up the request within 15 s and runs a round; waiting ends when the new round record appears.
  useEffect(() => {
    if (!checking || !data) return;
    const finished = data.runs.some((r) => r.last_run_at && new Date(r.last_run_at).getTime() >= checking.requestedAt - 2000);
    if (finished || Date.now() - checking.startedAt > 120000) setChecking(null);
  }, [data, checking]);

  const [requesting, setRequesting] = useState(false);
  const checkNow = async () => {
    setActionError('');
    setRequesting(true);
    const r = await apiCall<{ requested_at: string }>('POST', '/api/v1/guardium/health/refresh').finally(() => setRequesting(false));
    if (!r.ok) {
      setActionError(r.error);
      return;
    }
    setChecking({ requestedAt: r.data?.requested_at ? new Date(r.data.requested_at).getTime() : Date.now(), startedAt: Date.now() });
    void load(true);
  };

  // Agent delete: only an inactive S-TAP / Universal Connector (the server enforces this too); once Guardium deletes it, it drops off the list.
  const deleteAgent = async (a: Agent) => {
    const type = t(`guardHealth.agents.type.${a.type}`);
    const ok = await ask({
      title: t('guardHealth.agents.deleteTitle', { name: a.name }),
      body: t('guardHealth.agents.deleteBody', { type, collector: a.collector_name || a.collector_key || '—' }),
      confirmLabel: t('guardHealth.agents.deleteConfirm'),
      tone: 'danger',
      requireText: a.name,
    });
    if (!ok) return;
    setDeleting(a.key);
    setAgentNote(null);
    const r = await apiCall<{ status: string }>('POST', '/api/v1/guardium/health/agents/delete', { cm_ip: a.cm_ip, key: a.key });
    setDeleting(null);
    if (!r.ok) {
      setAgentNote({ ok: false, text: t('guardHealth.agents.deleteFailed', { error: r.error }) });
      return;
    }
    setAgentNote({ ok: true, text: t('guardHealth.agents.deleted', { name: a.name }) });
    setDetail(null);
    void load(true);
  };

  const dur = useCallback((seconds: number | null): string => {
    if (seconds === null) return '—';
    if (seconds < 60) return `${Math.max(1, seconds)} ${t('guardHealth.dur.sec')}`;
    const m = Math.floor(seconds / 60);
    if (m < 60) return `${m} ${t('i18nExtra.lib.unitMinute')}`;
    const h = Math.floor(m / 60);
    if (h < 48) return m % 60 ? `${h} ${t('i18nExtra.lib.unitHour')} ${m % 60} ${t('i18nExtra.lib.unitMinute')}` : `${h} ${t('i18nExtra.lib.unitHour')}`;
    return `${Math.floor(h / 24)} ${t('i18nExtra.lib.unitDay')}`;
  }, [t]);
  const ago = useCallback((seconds: number | null): string => {
    if (seconds === null) return '—';
    return seconds < 90 ? t('guardHealth.dur.moments') : t('guardHealth.dur.agoFmt', { d: dur(seconds) });
  }, [t, dur]);

  const stateLabel = useCallback((s: string) => t(`guardHealth.state.${s}`), [t]);
  const roleLabel = useCallback((r?: string) => (r ? t(`guardHealth.role.${r}`) : ''), [t]);
  const reasonText = useCallback((reason: string, p: { name?: string; detail?: string }) => {
    const key = `guardHealth.reason.${reason}`;
    // The server writes durations as a minute count with its own unit; the English text needs "min".
    const detail = locale === 'en' ? (p.detail || '').replace(/^(\d+) dk$/, '$1 min') : p.detail || '';
    const text = t(key, { name: p.name || '', detail });
    return text === key ? `${p.name || ''} ${reason}`.trim() : text;
  }, [t, locale]);

  const shortText = useCallback((code?: string) => {
    if (!code) return '';
    const key = `guardHealth.short.${code}`;
    const text = t(key);
    return text === key ? code : text;
  }, [t]);

  // State badge: the state word, and the short reason when it is not plain "ok" (the reason is part of the state, not prose).
  const stateBadge = useCallback((state: string, reason?: string) => (
    <span data-state={state} className="inline-flex max-w-full">
      <StatusBadge tone={STATE_TONE[state] ?? 'neutral'} label={reason && reason !== 'ok' ? `${stateLabel(state)}: ${shortText(reason)}` : stateLabel(state)} />
    </span>
  ), [stateLabel, shortText]);
  const forText = useCallback((state: string, since?: string, firstSeen?: string) => {
    const s = secondsSince(since);
    if (state === 'up') return watching(since, firstSeen) ? t('guardHealth.devices.watching', { d: dur(s) }) : t('guardHealth.devices.upFor', { d: dur(s) });
    return t('guardHealth.devices.stateFor', { d: dur(s) });
  }, [t, dur]);

  const problemAgents = useMemo(() => (data?.agents || []).filter((a) => a.state !== 'up' || (a.gim && a.gim.state !== 'up')), [data]);
  const agents = useMemo(() => (agentFilter === 'problems' ? problemAgents : data?.agents || []), [agentFilter, problemAgents, data]);
  const eventCounts = useMemo(() => {
    const c: Record<string, number> = { all: 0 };
    for (const e of data?.events || []) { c.all++; c[e.source] = (c[e.source] || 0) + 1; }
    return c;
  }, [data]);
  const events: EventRow[] = useMemo(() => (data?.events || [])
    .filter((e) => eventFilter === 'all' || e.source === eventFilter)
    .slice(0, eventsOpen ? 60 : 12)
    .map((e, idx) => {
      // An action taken from QubeSight arrives as "agent_deleted|<user>|<collector>" (details in the audit log).
      const action = e.source === 'user_action' ? (e.message || '').split('|') : [];
      const text = e.source === 'transition'
        ? t('guardHealth.events.transition', { from: e.from_state ? stateLabel(e.from_state) : t('guardHealth.events.firstSeen'), to: stateLabel(e.to_state || 'unknown'), reason: e.message && e.message !== 'ok' ? shortText(e.message) : '' })
        : action[0] === 'agent_deleted'
          ? t('guardHealth.events.agentDeleted', { actor: action[1] || '—', collector: action[2] || '—' })
          : e.message || '';
      const tone: BadgeTone = e.severity === 'critical' ? 'danger' : e.severity === 'warning' ? 'warn' : 'ok';
      return { ...e, idx, text, tone };
    }), [data, eventFilter, eventsOpen, t, stateLabel, shortText]);
  const eventTotal = eventFilter === 'all' ? eventCounts.all : eventCounts[eventFilter] || 0;
  // Whole-row fit for the agents and events lists in the no-scroll layout (refs are attached once data has loaded).
  const leftColRef = useRef<HTMLDivElement>(null);
  const rightColRef = useRef<HTMLDivElement>(null);
  const agentsBodyRef = useRef<HTMLDivElement>(null);
  const eventsBodyRef = useRef<HTMLDivElement>(null);
  useWholeRowFit(leftColRef, agentsBodyRef, [data, agents, agentNote]);
  useWholeRowFit(rightColRef, eventsBodyRef, [data, events, eventsOpen]);

  if (loading && !data) {
    // Initial load: skeleton of the toolbar + summary tiles + lists.
    return (
      <div className="space-y-3.5" data-testid="guardium-health-loading">
        {lead}
        <SkeletonKpi count={5} />
        <div className="grid gap-3.5 xl:grid-cols-3">
          <div className="space-y-3.5 xl:col-span-2">
            <SkeletonPanelFrame><SkeletonRows rows={2} cols={3} /></SkeletonPanelFrame>
            <SkeletonPanelFrame><SkeletonRows rows={4} cols={6} /></SkeletonPanelFrame>
          </div>
          <SkeletonPanelFrame><SkeletonRows rows={8} cols={2} /></SkeletonPanelFrame>
        </div>
      </div>
    );
  }
  if (error && !data) return <div className="space-y-3">{lead}<ErrorBox error={error} onRetry={() => void load(false)} /></div>;
  if (!data) return null;

  if (!data.configured) {
    return (
      <div className="space-y-3">
        {lead}
        <Panel>
          <EmptyState
            icon={Server}
            title={t('guardHealth.verdict.notConfigured')}
            description={t('guardHealth.verdict.notConfiguredSub')}
            action={
              <Link href="/stream-sources?tab=guardium" className="inline-flex items-center gap-1 text-sm font-medium text-primary hover:underline">
                {t('guardHealth.verdict.openIntegrations')} <ExternalLink className="w-3 h-3" />
              </Link>
            }
          />
        </Panel>
      </div>
    );
  }

  const critical = data.issues.filter((i) => i.severity === 'critical').length;
  const verdictTone: BadgeTone = { ok: 'ok', attention: 'warn', critical: 'danger', unknown: 'neutral' }[data.verdict] as BadgeTone;
  const lastSuccessAge = secondsSince(data.collected_at);
  const anyRunFailed = data.runs.some((r) => r.last_run_at && !r.last_ok);
  const alertsHref = '/assurance/alerts?tab=alerts';
  const empty: Counts = { total: 0, up: 0, degraded: 0, down: 0, unknown: 0 };
  const counts = { units: data.summary.units || empty, agents: data.summary.agents || empty, gim: data.summary.gim || empty };

  // A certificate-trust issue carries a full SHA-256: show a short fingerprint, the full value is in the tooltip.
  const issueTitle = (i: Issue) => reasonText(i.reason, { name: i.name, detail: i.reason === 'tls_untrusted' ? shortFingerprint(i.detail) : i.detail });
  const tile = (label: string, value: React.ReactNode, sub: React.ReactNode, tone: 'ok' | 'warn' | 'danger' | 'default' = 'default', href?: string, testId?: string) => (
    <Kpi compact label={label} value={value} sub={sub} tone={tone === 'ok' ? 'success' : tone === 'warn' ? 'warning' : tone} href={href} testId={testId} />
  );
  const countTone = (c: Counts): 'ok' | 'warn' | 'danger' | 'default' => (c.total === 0 ? 'default' : c.down > 0 ? 'danger' : c.degraded > 0 || c.unknown > 0 ? 'warn' : 'ok');
  // One fact on the sub line: the worst count, else "all healthy".
  const countSub = (c: Counts) => (c.down ? t('guardHealth.stats.nDown', { n: c.down }) : c.degraded ? t('guardHealth.stats.nDegraded', { n: c.degraded }) : c.unknown ? t('guardHealth.stats.nUnknown', { n: c.unknown }) : t('guardHealth.stats.allHealthy'));

  const issueCols: Column<Issue>[] = [
    { key: 'sev', header: t('guardHealth.issues.colSeverity'), className: 'w-24', render: (i) => <StatusBadge tone={SEVERITY_TONE[i.severity] ?? 'neutral'} label={t(`guardHealth.issues.severity.${i.severity}`)} /> },
    {
      key: 'what',
      header: t('guardHealth.issues.colIssue'),
      render: (i) => (
        <div className="min-w-0">
          <p className="text-sm font-medium leading-snug text-foreground" title={i.reason === 'tls_untrusted' && i.detail ? i.detail : undefined}>{issueTitle(i)}</p>
          {i.role && <p className="mt-0.5 text-xs text-muted">{roleLabel(i.role)}</p>}
        </div>
      ),
    },
    { key: 'parent', header: t('guardHealth.issues.colParent'), className: 'text-muted', render: (i) => <span className="block max-w-[160px] truncate" title={i.parent || undefined}>{i.parent || '—'}</span> },
    { key: 'for', header: t('guardHealth.issues.colFor'), className: 'whitespace-nowrap text-muted', render: (i) => <span title={i.last_up && secondsSince(i.last_up) !== null ? t('guardHealth.issues.lastUp', { t: fmtShortTime(i.last_up) }) : undefined}>{dur(secondsSince(i.since))}</span> },
    {
      key: 'alert',
      header: t('guardHealth.issues.colAlert'),
      className: 'whitespace-nowrap',
      render: (issue) => issue.alert_id ? (
        <Link href={`/assurance/alerts?tab=alerts&alert=${encodeURIComponent(String(issue.alert_id))}`} className="inline-flex items-center gap-1 text-sm text-primary hover:underline">
          <BellRing className="h-3 w-3" aria-hidden="true" />{t('guardHealth.issues.alert', { id: issue.alert_id })}
        </Link>
      ) : <StatusBadge tone="neutral" label={t('guardHealth.issues.noAlertYet')} />,
    },
  ];

  const deviceCols: Column<Device>[] = [
    {
      key: 'name',
      header: t('guardHealth.devices.colDevice'),
      render: (d) => (
        <div className="min-w-0">
          <p className="max-w-[220px] truncate font-medium text-foreground" title={[d.name, d.version].filter(Boolean).join('\n')}>{d.name}</p>
          <p className="whitespace-nowrap text-xs text-muted">{t('guardHealth.devices.roleIp', { role: roleLabel(d.role), ip: d.ip })}</p>
        </div>
      ),
    },
    {
      // Status, how long, and the 24 h availability strip in one cell so the table fits next to the events column.
      key: 'state',
      header: t('guardHealth.devices.colStatus'),
      render: (d) => (
        <div className="min-w-[150px] space-y-1">
          <div className="flex items-center gap-1.5">
            {stateBadge(d.state, d.reason)}
            <span className="whitespace-nowrap text-xs text-muted" title={[d.since ? fmtTime(d.since) : '', d.state !== 'up' && d.last_up ? t('guardHealth.devices.lastUp', { t: fmtShortTime(d.last_up) }) : ''].filter(Boolean).join('\n') || undefined}>{forText(d.state, d.since, d.first_seen)}</span>
          </div>
          <div className="flex items-center gap-1.5" title={d.state !== 'down' && d.last_down && secondsSince(d.last_down) !== null ? t('guardHealth.devices.lastDown', { t: fmtShortTime(d.last_down) }) : undefined}>
            <Strip cells={d.strip} title={t('guardHealth.stripHint')} />
            <span className="whitespace-nowrap text-xs tabular-nums text-muted">{d.availability_24h === undefined ? '—' : t('guardHealth.availability', { v: d.availability_24h })}</span>
          </div>
        </div>
      ),
    },
    {
      // Two short lines: CPU with its trend (and the collector's free buffer), then the disks; uptime is in the tooltip.
      key: 'res',
      header: t('guardHealth.devices.colResources'),
      render: (d) => {
        const up = d.snmp && d.snmp.status === 'up';
        const buffer = d.role === 'collector' && d.buffer?.free_buffer_percent !== undefined ? d.buffer : null;
        if (!up && !buffer) return <span className="text-muted" title={t('guardHealth.devices.noSnmp')}>—</span>;
        return (
          <div className="space-y-0.5 text-xs tabular-nums whitespace-nowrap" title={up && d.snmp?.uptime_seconds !== undefined ? t('guardHealth.devices.uptime', { d: dur(d.snmp.uptime_seconds) }) : undefined}>
            <div className="flex items-center gap-1.5">
              {up && d.snmp && <>
                <span className="text-muted">{t('guardHealth.devices.colCpu')}</span>
                <span>{pct(d.snmp.cpu_percent)}</span>
                <Spark points={d.snmp.spark?.cpu} />
              </>}
              {buffer && <>
                <span className={up ? 'ml-1 text-muted' : 'text-muted'}>{t('guardHealth.devices.colBuffer')}</span>
                <span className={buffer.free_buffer_percent! < 20 ? 'text-danger' : ''}>{pct(buffer.free_buffer_percent)}</span>
                {buffer.free_buffer_percent! < 20 && <StatusBadge tone="danger" label={t('guardHealth.devices.low')} />}
              </>}
            </div>
            {up && d.snmp && (
              <div className="flex items-center gap-1.5">
                <span className="text-muted">{t('guardHealth.devices.colDisk')}</span>
                <span>{t('guardHealth.devices.diskRoot', { v: pct(d.snmp.root_disk_percent) })}, {t('guardHealth.devices.diskVar', { v: pct(d.snmp.var_disk_percent) })}</span>
                {((d.snmp.root_disk_percent ?? 0) >= 90 || (d.snmp.var_disk_percent ?? 0) >= 90) && <StatusBadge tone="danger" label={t('guardHealth.devices.full')} />}
              </div>
            )}
          </div>
        );
      },
    },
    {
      key: 'agents',
      header: t('guardHealth.devices.colAgents'),
      render: (d) => d.agents.total > 0 ? (
        <StatusBadge tone={d.agents.down ? 'danger' : d.agents.degraded ? 'warn' : 'ok'} label={`${d.agents.up}/${d.agents.total}`} />
      ) : <span className="text-muted">—</span>,
    },
    // Below 2xl the version column is dropped so the table fits next to the events column; the device name tooltip carries it.
    { key: 'version', header: t('guardHealth.devices.colVersion'), className: 'hidden 2xl:table-cell whitespace-nowrap text-muted', headerClassName: 'hidden 2xl:table-cell', render: (d) => <span title={d.version}>{shortVersion(d.version)}{d.patch && d.patch !== '0' ? <span className="ml-1 text-xs">p{d.patch}</span> : null}</span> },
  ];

  const agentKey = (a: Agent) => `${a.cm_ip}|${a.type}|${a.key}`;
  const deleteBlock = (a: Agent) => (!isAdmin ? t('guardHealth.agents.deleteAdminOnly') : a.state !== 'down' ? t('guardHealth.agents.deleteOnlyDown') : '');
  const agentCols: Column<Agent>[] = [
    {
      key: 'name',
      header: t('guardHealth.agents.colAgent'),
      render: (a) => (
        <div className="min-w-0">
          <p className="max-w-[200px] truncate font-medium text-foreground" title={a.name}>{a.name}</p>
          <p className="text-xs text-muted">{t(`guardHealth.agents.type.${a.type}`)}</p>
        </div>
      ),
    },
    {
      key: 'state',
      header: t('guardHealth.devices.colStatus'),
      render: (a) => (
        <div className="min-w-[150px] space-y-1">
          <div className="flex items-center gap-1.5">
            {stateBadge(a.state, a.reason)}
            <span className="whitespace-nowrap text-xs text-muted" title={[a.since ? fmtTime(a.since) : '', secondsSince(a.last_seen) !== null && a.state !== 'up' ? t('guardHealth.agents.lastResponse', { t: fmtShortTime(a.last_seen) }) : ''].filter(Boolean).join('\n') || undefined}>{forText(a.state, a.since, a.first_seen)}</span>
          </div>
          <div className="flex items-center gap-1.5">
            <Strip cells={a.strip} title={t('guardHealth.stripHint')} />
            <span className="whitespace-nowrap text-xs tabular-nums text-muted">{a.availability_24h === undefined ? '—' : t('guardHealth.availability', { v: a.availability_24h })}</span>
          </div>
        </div>
      ),
    },
    { key: 'gim', header: t('guardHealth.agents.colGim'), render: (a) => a.gim && a.type !== 'gim' ? <StatusBadge tone={STATE_TONE[a.gim.state] ?? 'neutral'} label={stateLabel(a.gim.state)} /> : <span className="text-muted">—</span> },
    { key: 'collector', header: t('guardHealth.agents.colCollector'), className: 'text-muted', render: (a) => <span className="block max-w-[180px] truncate" title={a.collector_name || undefined}>{a.collector_name || '—'}</span> },
    {
      key: 'engines',
      header: t('guardHealth.agents.colEngines'),
      render: (a) => (a.engines || []).length === 0 ? <span className="text-muted">—</span> : (
        <div className="flex flex-wrap gap-1">
          {(a.engines || []).map((e, i) => <StatusBadge key={i} tone={STATE_TONE[engineState(e)] ?? 'neutral'} label={`${e.db_type || '—'}${e.port ? `:${e.port}` : ''}`} title={`${stateLabel(engineState(e))}${e.status ? ` (${e.status})` : ''}`} />)}
        </div>
      ),
    },
    // Version is also in the agent's detail dialog, so the column is dropped where the table would otherwise clip.
    { key: 'version', header: t('guardHealth.devices.colVersion'), className: 'hidden 2xl:table-cell whitespace-nowrap text-muted', headerClassName: 'hidden 2xl:table-cell', render: (a) => <span title={a.version}>{shortVersion(a.version)}</span> },
  ];

  const eventCols: Column<EventRow>[] = [
    {
      // One cell (name, then time and kind, then text) so the list fits the narrow side column without breaking names.
      key: 'what',
      header: t('guardHealth.events.colEvent'),
      render: (e) => (
        <div className="min-w-0 max-w-[250px] 2xl:max-w-[350px] space-y-0.5">
          <p className="truncate font-medium text-foreground" title={e.name || e.cm_ip}>{e.name || e.cm_ip}</p>
          <div className="flex min-w-0 items-center gap-1.5">
            <span className="shrink-0 whitespace-nowrap text-xs tabular-nums text-muted" title={fmtTime(e.ts)}>{fmtShortTime(e.ts)}</span>
            <StatusBadge tone={e.tone} label={t(`guardHealth.events.source.${e.source}`)} className="shrink-0" />
          </div>
          <p className="min-w-0 break-words text-xs text-muted">{e.text}</p>
        </div>
      ),
    },
  ];

  const policyCols: Column<PolicyAlarm>[] = [
    {
      key: 'rule',
      header: t('guardHealth.policy.colRule'),
      render: (p) => (
        <div className="min-w-0">
          <p className="truncate font-medium text-foreground" title={p.rule}>{p.rule || '—'}</p>
          <p className="truncate text-xs text-muted" title={p.policy}>{p.policy}</p>
        </div>
      ),
    },
    { key: 'count', header: t('guardHealth.policy.colCount'), render: (p) => <StatusBadge tone={Number(p.severity) >= 10 ? 'danger' : 'warn'} label={String(p.count)} /> },
    { key: 'last', header: t('guardHealth.policy.colLast'), className: 'whitespace-nowrap text-xs text-muted', render: (p) => p.last_at },
  ];

  // The GIM column only appears when some S-TAP/UC agent has a GIM client; otherwise it is all dashes.
  const showGimCol = data.agents.some((a) => a.gim && a.type !== 'gim');
  const open = detail ? data.agents.find((a) => agentKey(a) === detail) || null : null;

  return (
    // Toolbar (sub-view switch, verdict, Check now) and the tiles on top; below, issues/devices/agents on the left and events/policy alarms on
    // the right. On wide, tall screens (fit:) the view fits without page scroll and long lists scroll inside their panel.
    <div className="space-y-3.5 min-w-0 fit:flex-1 fit:min-h-0 fit:flex fit:flex-col fit:space-y-0 fit:gap-3" data-testid="guardium-health-overview">
      {confirmEl}
      <Toolbar
        segmented={lead}
        filters={
          <span className="inline-flex items-center gap-2" data-testid="guardium-health-verdict" data-verdict={data.verdict}>
            <StatusBadge size="md" tone={verdictTone} label={t(`guardHealth.verdict.short.${data.verdict}`)} />
            {anyRunFailed && <StatusBadge size="md" tone="danger" label={t('guardHealth.verdict.roundFailed')} />}
          </span>
        }
        meta={data.verdict === 'unknown' ? t('guardHealth.verdict.waitingShort') : t('guardHealth.verdict.lastCheck', { ago: ago(lastSuccessAge) })}
        actions={
          <>
            {checking && <StatusBadge tone="running" label={t('guardHealth.checking')} />}
            <Button variant="secondary" size="sm" onClick={() => void checkNow()} disabled={!!checking || requesting || !canCheck} title={canCheck ? undefined : t('hubs.blocked.roleTitle')} data-testid="guardium-check-now">
              <RefreshCw className={`h-3.5 w-3.5 ${checking || requesting ? 'animate-spin' : ''}`} />
              {t('guardHealth.checkNow')}
            </Button>
            <InfoHint text={t('guardHealth.checkNowHint', { n: data.interval_minutes })} side="bottom" testId="guardium-check-now-hint" />
          </>
        }
      />

      <KpiRow className="shrink-0 grid-cols-2 md:grid-cols-3 xl:grid-cols-5">
        {tile(t('guardHealth.stats.devices'), `${counts.units.up}/${counts.units.total}`, countSub(counts.units), countTone(counts.units))}
        {tile(t('guardHealth.stats.agents'), `${counts.agents.up}/${counts.agents.total}`, countSub(counts.agents), countTone(counts.agents))}
        {tile(t('guardHealth.stats.gim'), `${counts.gim.up}/${counts.gim.total}`, data.gim_outdated ? t('guardHealth.stats.gimOutdated', { n: data.gim_outdated }) : countSub(counts.gim), counts.gim.total ? countTone(counts.gim) : 'default')}
        {tile(t('guardHealth.stats.alerts'), data.alarms.open_health, data.alarms.open_critical ? t('guardHealth.stats.alertsCritical', { n: data.alarms.open_critical }) : t('guardHealth.stats.alertsOpen'), data.alarms.open_critical ? 'danger' : data.alarms.open_health ? 'warn' : 'ok', alertsHref)}
        {tile(t('guardHealth.stats.policy'), data.alarms.policy_violations_24h, data.alarms.open_policy ? t('guardHealth.stats.policyOpen', { n: data.alarms.open_policy }) : t('guardHealth.stats.policy24h'), data.alarms.policy_violations_24h ? 'warn' : 'default', alertsHref)}
      </KpiRow>
      {actionError && <ErrorBox error={actionError} />}
      {error && <ErrorBox error={error} onRetry={() => void load(false)} />}

      <div className="grid gap-3.5 xl:grid-cols-[minmax(0,1fr)_minmax(0,340px)] 2xl:grid-cols-[minmax(0,1fr)_minmax(0,420px)] [&>*]:min-w-0 fit:flex-1 fit:min-h-0 fit:grid-rows-[minmax(0,1fr)]">
        <div ref={leftColRef} className="flex flex-col gap-3.5 min-h-0">
          <Panel
            title={<>{t('guardHealth.issues.title')}{data.issues.length > 0 && <StatusBadge className="ml-2" tone={critical ? 'danger' : 'warn'} label={String(data.issues.length)} />}</>}
            rule
            info={t('guardHealth.issues.subtitle')}
            className={`shrink-0 ${data.issues.length > 3 ? 'fit:flex fit:flex-col fit:min-h-0 fit:max-h-[30%]' : ''}`}
            bodyClassName={`p-0 ${data.issues.length > 3 ? 'fit:min-h-0 fit:overflow-y-auto' : ''}`}
          >
            {data.issues.length === 0 ? (
              <EmptyState size="sm" title={data.verdict === 'unknown' ? t('guardHealth.issues.waiting') : t('guardHealth.issues.none')} />
            ) : (
              <DataTable dense columns={issueCols} rows={data.issues} rowKey={(i) => i.id} testId="guardium-health-issues" />
            )}
          </Panel>

          <Panel
            title={t('guardHealth.devices.title')}
            rule
            info={t('guardHealth.devices.subtitle')}
            className={`shrink-0 ${data.devices.length > 4 ? 'fit:flex fit:flex-col fit:min-h-0 fit:max-h-[40%]' : ''}`}
            bodyClassName={`p-0 ${data.devices.length > 4 ? 'fit:min-h-0 fit:overflow-y-auto' : ''}`}
          >
            <DataTable dense stickyHeader columns={deviceCols} rows={data.devices} rowKey={(d) => `${d.cm_ip}|${d.key}`} testId="guardium-health-devices" emptyTitle={t('guardHealth.devices.none')} />
          </Panel>

          <Panel
            title={<>{t('guardHealth.agents.title')}<span className="ml-2 tabular-nums text-muted">{data.agents.length}</span></>}
            rule
            info={t('guardHealth.agents.subtitle')}
            className="shrink-0"
            bodyClassName="p-0"
            actions={
              <SegmentedFilter
                label={t('guardHealth.agents.title')}
                value={agentFilter}
                onChange={(v) => setAgentFilter(v as 'all' | 'problems')}
                options={[
                  { id: 'all', label: t('guardHealth.agents.filter.all'), count: data.agents.length },
                  { id: 'problems', label: t('guardHealth.agents.filter.problems'), count: problemAgents.length },
                ]}
              />
            }
          >
            {agentNote && (
              <div className="border-b border-border px-4 py-2" data-testid="agent-delete-note">
                <Notice tone={agentNote.ok ? 'ok' : 'danger'} size="xs" role={agentNote.ok ? 'status' : 'alert'}>{agentNote.text}</Notice>
              </div>
            )}
            <div ref={agentsBodyRef} className="overflow-y-auto">
            <DataTable
              dense
              stickyHeader
              columns={showGimCol ? agentCols : agentCols.filter((c) => c.key !== 'gim')}
              rows={agents}
              rowKey={agentKey}
              onRowClick={(a) => setDetail(agentKey(a))}
              rowLabel={(a) => a.name}
              rowTestId="guardium-health-agent-row"
              testId="guardium-health-agents"
              emptyTitle={agentFilter === 'problems' ? t('guardHealth.agents.noProblems') : t('guardHealth.agents.none')}
              rowActions={(a) => (
                <RowActions
                  menuLabel={t('guardHealth.agents.actionsFor', { name: a.name })}
                  items={[
                    { id: 'details', label: t('guardHealth.agents.details'), icon: Info, onSelect: () => setDetail(agentKey(a)) },
                    { id: 'delete', label: deleting === a.key ? t('guardHealth.agents.deleting') : t('guardHealth.agents.delete'), icon: Trash2, danger: true, hidden: a.type === 'gim', disabled: !isAdmin || a.state !== 'down' || deleting === a.key, title: deleteBlock(a) || undefined, onSelect: () => void deleteAgent(a), testId: 'agent-delete' },
                  ]}
                />
              )}
            />
            </div>
          </Panel>
        </div>

        <div ref={rightColRef} className="flex flex-col gap-3.5 min-h-0">
          <Panel
            className="shrink-0"
            title={t('guardHealth.events.title')}
            rule
            info={t('guardHealth.events.subtitle')}
            bodyClassName="p-0"
          >
            <div className="border-b border-border px-4 py-2">
              <SegmentedFilter
                label={t('guardHealth.events.title')}
                value={eventFilter}
                onChange={(v) => setEventFilter(v as EventFilter)}
                options={(['all', 'transition', 'stap_event', 'gim_event', 'user_action'] as const).map((f) => ({ id: f, label: t(`guardHealth.events.filter.${f}`), count: f === 'all' ? undefined : eventCounts[f] || 0, hidden: f !== 'all' && f !== eventFilter && !eventCounts[f] }))}
              />
            </div>
            <div ref={eventsBodyRef} className="overflow-y-auto">
            <DataTable
              dense
              columns={eventCols}
              rows={events}
              rowKey={(e) => `${e.ts}|${e.key}|${e.idx}`}
              groupBy={{ key: (e) => `${e.cm_ip}|${e.name || ''}|${e.source}` }}
              testId="guardium-health-events"
              emptyTitle={t('guardHealth.events.empty')}
            />
            </div>
            {eventTotal > 12 && (
              <div className="border-t border-border px-4 py-1.5">
                <Button variant="ghost" size="sm" onClick={() => setEventsOpen(!eventsOpen)}>
                  {eventsOpen ? t('guardHealth.events.less') : t('guardHealth.events.more', { n: Math.min(eventTotal, 60) - 12 })}
                </Button>
              </div>
            )}
          </Panel>

          <Panel
            title={t('guardHealth.policy.title')}
            rule
            info={t('guardHealth.policy.subtitle')}
            className="shrink-0 fit:flex fit:flex-col fit:min-h-0 fit:max-h-[45%]"
            bodyClassName="p-0 fit:min-h-0 fit:overflow-y-auto"
            actions={<Link href={alertsHref} className="inline-flex items-center gap-1 text-xs font-medium text-primary hover:underline">{t('guardHealth.policy.viewAlerts')}<ExternalLink className="h-3 w-3" /></Link>}
          >
            {(data.alarms.policy_top || []).length === 0 ? (
              <EmptyState size="sm" title={t('guardHealth.policy.none')} />
            ) : (
              <DataTable dense columns={policyCols} rows={data.alarms.policy_top || []} rowKey={(p) => `${p.rule}|${p.policy}`} testId="guardium-health-policy" />
            )}
          </Panel>
          {/* Health round of each Central Manager (in the side column so the lists get the height): last successful read and its duration; a failing round shows its error. */}
          <MetaList
            className="shrink-0 px-1"
            testId="guardium-health-runs"
            items={data.runs.map((r) => ({
              label: r.name,
              title: r.last_error || undefined,
              value: (
                <StatusBadge
                  tone={!r.last_run_at ? 'neutral' : r.last_ok && !r.stale ? 'ok' : 'danger'}
                  label={r.last_success_at ? t('guardHealth.runs.lastShort', { t: fmtShortTime(r.last_success_at), ms: r.duration_ms ?? 0 }) : t('guardHealth.runs.never')}
                  title={r.last_run_at && !r.last_ok && r.last_error ? r.last_error : undefined}
                />
              ),
            }))}
          />
        </div>
      </div>

      <Modal
        open={!!open}
        onClose={() => setDetail(null)}
        size="lg"
        testId="guardium-agent-detail"
        title={open?.name || ''}
        subtitle={open ? t(`guardHealth.agents.type.${open.type}`) : undefined}
        footer={open && open.type !== 'gim' ? (
          <>
            <span className="mr-auto self-center text-xs text-muted" data-keep-visible>{deleteBlock(open) || t('guardHealth.agents.deleteHintShort')}</span>
            <Button variant="secondary" size="sm" onClick={() => setDetail(null)}>{t('common.close')}</Button>
            <Button variant="danger" size="sm" onClick={() => void deleteAgent(open)} disabled={!isAdmin || open.state !== 'down' || deleting === open.key} data-testid="agent-delete-dialog">
              <Trash2 className="h-3.5 w-3.5" />
              {deleting === open.key ? t('guardHealth.agents.deleting') : t('guardHealth.agents.delete')}
            </Button>
          </>
        ) : <Button variant="secondary" size="sm" onClick={() => setDetail(null)}>{t('common.close')}</Button>}
      >
        {open && (
          <div className="space-y-4">
            <MetaList
              items={[
                { label: t('guardHealth.devices.colStatus'), value: stateBadge(open.state, open.reason) },
                { label: t('guardHealth.agents.colCollector'), value: open.collector_name || '—' },
                { label: t('guardHealth.devices.colVersion'), value: open.version || '—' },
                { label: t('guardHealth.agents.lastUpLabel'), value: open.last_up && secondsSince(open.last_up) !== null ? fmtShortTime(open.last_up) : '—' },
                { label: t('guardHealth.agents.lastDownLabel'), value: open.state !== 'down' && open.last_down && secondsSince(open.last_down) !== null ? fmtShortTime(open.last_down) : '—' },
                { label: 'KTAP', value: open.ktap ? t('guardHealth.yes') : t('guardHealth.no'), hidden: open.type !== 'stap' },
                { label: 'TEE', value: open.tee ? t('guardHealth.yes') : t('guardHealth.no'), hidden: open.type !== 'stap' },
              ]}
            />
            <section>
              <h4 className="mb-1.5 text-xs font-medium text-muted">{t('guardHealth.agents.detailEngines')}</h4>
              <DataTable
                dense
                rows={open.engines || []}
                rowKey={(_, i) => i}
                emptyTitle={t('guardHealth.agents.noEngines')}
                columns={[
                  { key: 'state', header: t('guardHealth.devices.colStatus'), render: (e: Engine) => <StatusBadge tone={STATE_TONE[engineState(e)] ?? 'neutral'} label={stateLabel(engineState(e))} title={e.status || undefined} /> },
                  { key: 'db', header: t('guardHealth.agents.colDb'), render: (e: Engine) => `${e.db_type || '—'}${e.instance ? ` (${e.instance})` : ''}${e.port ? `:${e.port}` : ''}` },
                  { key: 'last', header: t('guardHealth.agents.colLastResponse'), className: 'text-xs text-muted whitespace-nowrap', render: (e: Engine) => (e.last_response ? fmtShortTime(e.last_response) : '—') },
                ]}
              />
            </section>
            <section>
              <h4 className="mb-1.5 text-xs font-medium text-muted">{t('guardHealth.agents.detailGim')}</h4>
              {!open.gim ? <p className="text-sm text-muted">{t('guardHealth.agents.noGim')}</p> : (
                <div className="space-y-2">
                  <MetaList
                    items={[
                      { label: t('guardHealth.devices.colStatus'), value: <StatusBadge tone={STATE_TONE[open.gim.state] ?? 'neutral'} label={stateLabel(open.gim.state)} /> },
                      { label: t('guardHealth.agents.os'), value: open.gim.os || '—' },
                      { label: t('guardHealth.agents.clientIp'), value: open.gim.client_ip || '—' },
                      { label: t('guardHealth.agents.reportsToLabel'), value: open.gim.reports_to || '—' },
                    ]}
                  />
                  {(open.gim.modules || []).length > 0 && (
                    <div className="flex flex-wrap gap-1">
                      {(open.gim.modules || []).map((m) => <StatusBadge key={m.name} tone={statusToneOf(m.state)} label={m.name} title={`${m.state} ${m.version}`.trim()} />)}
                    </div>
                  )}
                  {(open.gim.outdated || []).length > 0 && (
                    <Notice tone="info" size="xs">{t('guardHealth.agents.outdated', { list: (open.gim.outdated || []).map((o) => `${o.name} ${shortVersion(o.current)} -> ${shortVersion(o.latest)}`).join(', ') })}</Notice>
                  )}
                </div>
              )}
            </section>
          </div>
        )}
      </Modal>
    </div>
  );
}

/** GIM module states come as free text from Guardium (e.g. "INSTALLED", "FAILED"); map the common ones to a tone. */
function statusToneOf(state: string): BadgeTone {
  const s = state.toLowerCase();
  if (/fail|error/.test(s)) return 'danger';
  if (/pend|progress|sched/.test(s)) return 'running';
  if (/install|ok|active|running/.test(s)) return 'ok';
  return 'neutral';
}
