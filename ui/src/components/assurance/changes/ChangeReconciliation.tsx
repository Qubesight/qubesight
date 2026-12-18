// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Change reconciliation (Enterprise): matches database changes (DDL + DCL by default) against the customer's approved change tickets
// (ServiceNow, Jira, REST, CSV). An unmatched change is "unapproved"; a person approves, rejects, or accepts it with a justification.
// Sources and matching settings are admin-only. Server: /api/v1/changes/*.

import React, { useEffect, useMemo, useState } from 'react';
import { CheckCircle2, ExternalLink, FileUp, Pencil, PlayCircle, Plus, RefreshCw, RotateCcw, Trash2, X, XCircle } from 'lucide-react';
import { useI18n } from '@/i18n';
import { fetchWithRetry } from '@/lib/api';
import { apiErrorText } from '@/lib/apiError';
import { fmtDateTime, fmtNum, fmtPct } from '@/lib/format';
import { useConfirm } from '@/components/ui/ConfirmModal';
import Button from '@/components/ui/Button';
import { Card } from '@/components/ui/Card';
import DataTable, { type Column, type RowContext } from '@/components/ui/DataTable';
import InfoHint from '@/components/ui/InfoHint';
import { Kpi, KpiRow } from '@/components/ui/Kpi';
import MetaList from '@/components/ui/MetaList';
import Notice from '@/components/ui/Notice';
import RowActions from '@/components/ui/RowActions';
import StatusBadge, { statusTone } from '@/components/ui/StatusBadge';
import Toolbar from '@/components/ui/Toolbar';
import { useToast } from '@/components/ui/Toast';
import { CodeBlock, Field, Modal, NumInput, Panel, Select, Textarea, TextInput, Toggle, useApi, useDebounced, qs } from '@/components/assurance/shared';

export type ChangesView = 'changes' | 'tickets' | 'sources' | 'settings';

type Status = 'matched' | 'candidate' | 'unapproved' | 'confirmed' | 'rejected' | 'accepted';
const STATUSES: Status[] = ['unapproved', 'candidate', 'matched', 'confirmed', 'rejected', 'accepted'];
// A group of repeated changes shows its most urgent member's status.
const URGENCY: Status[] = ['unapproved', 'candidate', 'rejected', 'accepted', 'matched', 'confirmed'];
const CLASSES = ['DDL', 'DCL', 'DML', 'EXEC', 'PROC', 'ADMIN'];

interface Candidate { ticket_id: number; key: string; title: string; url?: string; score: number; reasons: string[] }
interface Match {
  log_id: string; event_time: string; db_user: string; server: string; db_name: string; objects: string; verb: string; cls: string; client: string;
  program: string; sql: string; ticket_id?: number; ticket_key: string; ticket_url?: string; ticket_title?: string; score: number; method: string;
  reasons: string[]; candidates: Candidate[]; status: Status; decided_by?: string; decided_at?: string; note?: string;
  /** Group rows only: how many more distinct objects / databases the group's members touch. */
  more_objects?: number; more_dbs?: number;
}
interface Settings {
  enabled: boolean; classes: string[]; grace_before_minutes: number; grace_after_minutes: number; auto_threshold: number;
  candidate_threshold: number; exclude_users: string[]; max_age_days: number;
}
interface MatchesResp {
  items: Match[]; total: number; counts: Partial<Record<Status, number>>; settings: Settings; sources: number; last_run_at?: string; last_error?: string;
}

interface CallResult<T> { ok: boolean; data: T | null; err: string }

// No retries: every call here either writes or is a user-triggered test whose failure must show at once. CSV upload sends the file text as is.
async function call<T>(method: string, url: string, body?: unknown, raw = false): Promise<CallResult<T>> {
  const r = await fetchWithRetry<T>(url, {
    method, maxRetries: 0, useCache: false, bypassCache: true, timeoutMs: 120000,
    headers: body !== undefined ? { 'Content-Type': raw ? 'text/csv' : 'application/json' } : undefined,
    body: body !== undefined ? (raw ? (body as string) : JSON.stringify(body)) : undefined,
  });
  return { ok: r.ok, data: (r.data as T) ?? null, err: r.ok ? '' : apiErrorText(r.error) || `HTTP ${r.status}` };
}

export default function ChangeReconciliation({ view, onView, isAdmin, canDecide, initialStatus, initialUser }: {
  view: ChangesView; onView: (v: ChangesView) => void; isAdmin: boolean; canDecide: boolean; initialStatus: string; initialUser: string;
}) {
  return (
    <div className="space-y-3" data-testid="change-recon">
      {view === 'changes' && <ChangesList canDecide={canDecide} isAdmin={isAdmin} initialStatus={initialStatus} initialUser={initialUser} onSources={() => onView('sources')} />}
      {view === 'tickets' && <TicketsList />}
      {view === 'sources' && isAdmin && <SourcesView />}
      {view === 'settings' && isAdmin && <SettingsView />}
    </div>
  );
}

function reasonText(t: (k: string, p?: Record<string, string>) => string, r: string) {
  const [k, v] = r.includes(':') ? [r.slice(0, r.indexOf(':')), r.slice(r.indexOf(':') + 1)] : [r, ''];
  return t(`changes.reason.${k}`, { v });
}

const ticketLink = (key: string, href?: string) =>
  href ? (
    <a href={href} target="_blank" rel="noreferrer noopener" className="inline-flex items-center gap-1 font-mono text-primary hover:underline" onClick={(e) => e.stopPropagation()}>
      {key}
      <ExternalLink className="h-3 w-3" aria-hidden="true" />
    </a>
  ) : (
    <span className="font-mono">{key}</span>
  );

function ChangesList({ canDecide, isAdmin, initialStatus, initialUser, onSources }: { canDecide: boolean; isAdmin: boolean; initialStatus: string; initialUser: string; onSources: () => void }) {
  const { t } = useI18n();
  // Without ?status= the list opens on what needs a decision (unapproved); when there is none it falls back to every status.
  const [status, setStatus] = useState<string | null>(initialStatus || null);
  const [days, setDays] = useState(30);
  const [q, setQ] = useState('');
  const dq = useDebounced(q);
  const [userF, setUserF] = useState(initialUser);
  const [open, setOpen] = useState<string | null>(null);
  const [auto, setAuto] = useState<'unapproved' | ''>('unapproved');
  const effective = status ?? auto;
  const from = useMemo(() => new Date(Date.now() - days * 86400000).toISOString().replace(/\.\d+Z$/, 'Z'), [days]);
  const url = `/api/v1/changes/matches${qs({ status: effective, from, q: dq.trim() || undefined, user: userF || undefined, limit: 200 })}`;
  const api = useApi<MatchesResp>(url, 60000);
  const d = api.data;
  useEffect(() => {
    if (status === null && auto === 'unapproved' && d && !(d.counts.unapproved ?? 0)) setAuto('');
  }, [status, auto, d]);
  const total = d ? Object.values(d.counts).reduce((a, b) => a + (b || 0), 0) : 0;
  const pick = (s: string) => setStatus(effective === s ? '' : s);

  // Repeated changes collapse by kind of statement (class + verb), actor and server: a script that creates and drops many objects becomes
  // one row with a count; the group row names the first object and how many more there are.
  const groupKey = (m: Match) => [m.cls, m.verb, m.server, m.db_user].join('\u0000');
  const summary = (rows: Match[]): Match => {
    const worst = URGENCY.find((s) => rows.some((r) => r.status === s)) ?? rows[0].status;
    const oneTicket = rows.every((r) => r.ticket_key === rows[0].ticket_key);
    const distinct = (f: (r: Match) => string) => new Set(rows.map(f)).size - 1;
    return {
      ...rows[0],
      log_id: `group:${groupKey(rows[0])}`,
      status: worst,
      ticket_key: oneTicket ? rows[0].ticket_key : '',
      ticket_url: oneTicket ? rows[0].ticket_url : undefined,
      candidates: [],
      score: 0,
      more_objects: distinct((r) => r.objects),
      more_dbs: distinct((r) => r.db_name),
    };
  };
  const more = (n?: number) => (n ? <StatusBadge tone="neutral" dot={false} label={t('changes.more', { n: fmtNum(n) })} className="shrink-0" /> : null);

  const cols: Column<Match>[] = [
    { key: 'time', header: t('changes.col.time'), className: 'whitespace-nowrap tabular-nums', render: (m) => fmtDateTime(m.event_time) },
    { key: 'user', header: t('changes.col.user'), render: (m) => <span className="block max-w-[120px] truncate font-medium" title={m.db_user}>{m.db_user}</span> },
    { key: 'server', header: t('changes.col.server'), render: (m) => <span className="block max-w-[120px] truncate" title={m.server}>{m.server || '—'}</span> },
    {
      key: 'db',
      header: t('changes.col.database'),
      render: (m) => (
        <span className="flex min-w-0 flex-wrap items-center gap-1.5">
          <span className="block max-w-[100px] truncate" title={m.db_name}>{m.db_name || '—'}</span>
          {more(m.more_dbs)}
        </span>
      ),
    },
    {
      key: 'change',
      header: t('changes.col.change'),
      render: (m) => (
        <span className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
          <span className="shrink-0 font-mono text-xs">{m.cls} {m.verb}</span>
          <span className="block max-w-[160px] truncate text-muted" title={m.objects}>{m.objects}</span>
          {more(m.more_objects)}
        </span>
      ),
    },
    { key: 'status', header: t('changes.col.status'), className: 'w-px whitespace-nowrap', render: (m) => <StatusBadge tone={statusTone(m.status)} label={t(`changes.status.${m.status}`)} /> },
    {
      key: 'ticket',
      header: t('changes.col.ticket'),
      className: 'whitespace-nowrap',
      // The match score rides next to the ticket it belongs to; a manual link has no score.
      render: (m, ctx: RowContext) =>
        m.ticket_key ? (
          <span className="inline-flex items-center gap-1.5">
            {ticketLink(m.ticket_key, m.ticket_url)}
            {ctx.group !== 'summary' && m.method !== 'manual' && m.score > 0 && (
              <span className="text-xs tabular-nums text-muted" title={t('changes.col.score')}>{fmtPct(m.score * 100, 0)}</span>
            )}
          </span>
        ) : m.status === 'candidate' && ctx.group !== 'summary' ? (
          <span className="text-muted">{t('changes.candidates', { n: String(m.candidates.length) })}</span>
        ) : (
          '—'
        ),
    },
  ];

  return (
    <div className="space-y-3">
      {d && d.sources === 0 && (
        <Notice variant="strip" tone="warn" testId="chg-no-sources">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <Notice tone="warn" role="status">{t('changes.noSources')}</Notice>
            {isAdmin && <Button size="sm" icon={<Plus className="h-3.5 w-3.5" />} onClick={onSources}>{t('changes.addSource')}</Button>}
          </div>
        </Notice>
      )}
      <KpiRow className="grid-cols-3 lg:grid-cols-6" testId="chg-kpis">
        {STATUSES.map((s) => {
          const n = d?.counts[s] ?? 0;
          const tone = n > 0 && s === 'unapproved' ? 'danger' : n > 0 && s === 'candidate' ? 'warning' : 'default';
          return <Kpi key={s} compact label={t(`changes.status.${s}`)} value={fmtNum(n)} tone={tone} onClick={() => pick(s)} active={effective === s} testId={`chg-status-${s}`} />;
        })}
      </KpiRow>
      <Toolbar
        search={{ value: q, onChange: setQ, placeholder: t('changes.search'), label: t('changes.search'), testId: 'chg-search', widthClass: 'w-64' }}
        filters={
          <>
            <Select
              value={effective}
              onChange={(v) => setStatus(v)}
              ariaLabel={t('changes.statusFilter')}
              testId="chg-status-filter"
              className="!w-48"
              options={[{ value: '', label: `${t('changes.all')} (${fmtNum(total)})` }, ...STATUSES.map((s) => ({ value: s, label: t(`changes.status.${s}`) }))]}
            />
            <Select
              value={String(days)}
              onChange={(v) => setDays(Number(v))}
              ariaLabel={t('changes.range')}
              className="!w-36"
              options={[1, 7, 30, 90, 365].map((n) => ({ value: String(n), label: t('changes.lastDays', { n: String(n) }) }))}
            />
            {userF && (
              <Button size="sm" variant="secondary" rightIcon={<X className="h-3.5 w-3.5" />} onClick={() => setUserF('')} title={t('changes.clearUser')} aria-label={`${t('changes.clearUser')}: ${userF}`} data-testid="chg-user-filter">
                {userF}
              </Button>
            )}
          </>
        }
        actions={
          <Button size="sm" onClick={() => void api.reload()} icon={<RefreshCw className="h-3.5 w-3.5" aria-hidden="true" />}>{t('changes.refresh')}</Button>
        }
      />
      {!d ? (
        api.error ? <Notice tone="danger" role="alert">{api.error}</Notice> : <p className="py-6 text-center text-xs text-muted">…</p>
      ) : (
        <div className="rounded-lg border border-border bg-surface">
          <DataTable
            columns={cols}
            rows={d.items}
            rowKey={(m) => m.log_id}
            rowTestId={(m) => `chg-row-${m.log_id}`}
            groupBy={{ key: groupKey, summary }}
            onRowClick={(m) => setOpen(open === m.log_id ? null : m.log_id)}
            rowLabel={(m) => `${m.db_user} ${m.cls} ${m.verb} ${m.objects}`}
            rowDetail={{ open: (m) => m.log_id === open, render: (m) => <MatchDetail m={m} canDecide={canDecide} onDone={() => void api.reload()} /> }}
            emptyTitle={t('changes.empty')}
            ariaLabel={t('changes.view.changes')}
          />
          <div className="flex flex-wrap items-center justify-between gap-x-6 gap-y-2 border-t border-border px-3 py-2">
            <span className="inline-flex items-center gap-1 text-xs tabular-nums text-muted" data-testid="chg-shown">
              {t('changes.shownOf', { shown: fmtNum(d.items.length), total: fmtNum(d.total) })}
              {d.total > d.items.length && <InfoHint text={t('changes.moreHint')} />}
            </span>
            {d.last_run_at && (
              <MetaList
                testId="chg-last-run"
                items={[
                  { label: t('changes.meta.lastRun'), value: fmtDateTime(d.last_run_at) },
                  { label: t('changes.meta.classes'), value: (d.settings.classes || []).join(', ') },
                  { label: t('changes.meta.lastError'), value: <StatusBadge tone="danger" label={t('changes.meta.failed')} title={d.last_error} />, hint: d.last_error, hidden: !d.last_error },
                ]}
              />
            )}
          </div>
        </div>
      )}
    </div>
  );
}

function MatchDetail({ m, canDecide, onDone }: { m: Match; canDecide: boolean; onDone: () => void }) {
  const { t } = useI18n();
  const [note, setNote] = useState(m.note || '');
  const [busy, setBusy] = useState('');
  const [err, setErr] = useState('');
  const decide = async (action: string, ticketId?: number) => {
    setBusy(action + (ticketId || ''));
    setErr('');
    const r = await call('POST', `/api/v1/changes/matches/${encodeURIComponent(m.log_id)}/decision`, { action, ticket_id: ticketId, note });
    setBusy('');
    if (!r.ok) setErr(r.err);
    else onDone();
  };
  const candCols: Column<Candidate>[] = [
    { key: 'key', header: t('changes.detail.ccol.ticket'), className: 'whitespace-nowrap', render: (c) => ticketLink(c.key, c.url) },
    { key: 'title', header: t('changes.detail.ccol.title'), render: (c) => c.title },
    { key: 'score', header: t('changes.detail.ccol.score'), className: 'w-px whitespace-nowrap text-right tabular-nums', render: (c) => fmtPct(c.score * 100, 0) },
    { key: 'reasons', header: t('changes.detail.ccol.reasons'), className: 'text-muted', render: (c) => c.reasons.map((r) => reasonText(t, r)).join(', ') },
  ];
  return (
    <div className="space-y-3" data-testid="chg-detail">
      <div className="grid gap-4 lg:grid-cols-[minmax(0,3fr)_minmax(0,2fr)]">
        <section className="min-w-0">
          <h4 className="mb-1 text-xs text-muted">{t('changes.detail.sql')}</h4>
          <CodeBlock>{m.sql}</CodeBlock>
        </section>
        <MetaList
          layout="grid"
          items={[
            { label: t('changes.detail.client'), value: m.client },
            { label: t('changes.detail.program'), value: m.program },
            { label: t('changes.detail.method'), value: t(`changes.method.${m.method || 'none'}`) },
            {
              label: t('changes.detail.why'),
              hidden: m.reasons.length === 0,
              value: (
                <span className="inline-flex flex-wrap gap-1">
                  {m.reasons.map((r) => <StatusBadge key={r} tone="neutral" dot={false} label={reasonText(t, r)} />)}
                </span>
              ),
            },
            { label: t('changes.detail.decidedBy'), value: m.decided_by, hidden: !m.decided_by },
            { label: t('changes.detail.decidedAt'), value: m.decided_at ? fmtDateTime(m.decided_at) : '', hidden: !m.decided_by },
            { label: t('changes.detail.note'), value: m.note, hidden: !m.decided_by || !m.note },
          ]}
        />
      </div>
      {m.candidates.length > 0 && (
        <section>
          <h4 className="mb-1 text-xs text-muted">{t('changes.detail.candidates')}</h4>
          <div className="rounded-md border border-border bg-surface">
            <DataTable
              dense
              columns={candCols}
              rows={m.candidates}
              rowKey={(c) => c.ticket_id}
              rowActions={
                canDecide
                  ? (c) =>
                      m.status === 'confirmed' && m.ticket_id === c.ticket_id ? null : (
                        <Button size="sm" loading={busy === `confirm${c.ticket_id}`} onClick={() => void decide('confirm', c.ticket_id)} data-testid={`chg-confirm-${c.key}`} icon={<CheckCircle2 className="h-3.5 w-3.5" />}>
                          {t('changes.action.confirm')}
                        </Button>
                      )
                  : undefined
              }
            />
          </div>
        </section>
      )}
      {canDecide && (
        <div className="flex flex-wrap items-end gap-2">
          <Field label={t('changes.action.note')} className="min-w-[260px] flex-1">
            <TextInput value={note} onChange={(e) => setNote(e.target.value)} maxLength={1000} placeholder={t('changes.action.notePh')} />
          </Field>
          {m.status !== 'accepted' && (
            <Button variant="primary" size="md" loading={busy === 'accept'} disabled={!note.trim()} onClick={() => void decide('accept')} data-testid="chg-accept">
              {t('changes.action.accept')}
            </Button>
          )}
          {m.status !== 'rejected' && (
            <Button variant="danger-outline" size="md" loading={busy === 'reject'} onClick={() => void decide('reject')} data-testid="chg-reject" icon={<XCircle className="h-3.5 w-3.5" />}>
              {t('changes.action.reject')}
            </Button>
          )}
          {m.decided_by && (
            <Button variant="ghost" size="md" loading={busy === 'reset'} onClick={() => void decide('reset')} data-testid="chg-reset" icon={<RotateCcw className="h-3.5 w-3.5" />}>
              {t('changes.action.reset')}
            </Button>
          )}
        </div>
      )}
      {err && <Notice tone="danger" role="alert">{err}</Notice>}
    </div>
  );
}

interface TicketRow { id: number; source: string; key: string; title: string; state: string; approved: boolean; targets: string; url: string; planned_start?: string; planned_end?: string; matched_events: number }

function TicketsList() {
  const { t } = useI18n();
  const [q, setQ] = useState('');
  const dq = useDebounced(q);
  const api = useApi<{ tickets: TicketRow[] }>(`/api/v1/changes/tickets${qs({ q: dq.trim() || undefined })}`, 0);
  const cols: Column<TicketRow>[] = [
    { key: 'key', header: t('changes.tcol.key'), className: 'whitespace-nowrap', render: (x) => ticketLink(x.key, x.url || undefined) },
    { key: 'title', header: t('changes.tcol.title'), render: (x) => x.title },
    {
      key: 'state',
      header: t('changes.tcol.state'),
      className: 'w-px whitespace-nowrap',
      render: (x) => (x.approved ? <StatusBadge tone="ok" label={t('changes.approved')} /> : <StatusBadge tone="neutral" label={x.state || t('changes.notApproved')} />),
    },
    { key: 'start', header: t('changes.tcol.start'), className: 'whitespace-nowrap tabular-nums', render: (x) => (x.planned_start ? fmtDateTime(x.planned_start) : '—') },
    { key: 'end', header: t('changes.tcol.end'), className: 'whitespace-nowrap tabular-nums', render: (x) => (x.planned_end ? fmtDateTime(x.planned_end) : '—') },
    { key: 'targets', header: t('changes.tcol.targets'), className: 'text-muted', render: (x) => x.targets || '—' },
    { key: 'events', header: t('changes.tcol.events'), className: 'text-right tabular-nums', render: (x) => fmtNum(x.matched_events) },
    { key: 'source', header: t('changes.tcol.source'), className: 'text-muted', render: (x) => x.source },
  ];
  return (
    <div className="space-y-3">
      <Toolbar search={{ value: q, onChange: setQ, placeholder: t('changes.ticketSearch'), label: t('changes.ticketSearch'), widthClass: 'w-72', testId: 'chg-ticket-search' }} />
      {!api.data ? (
        api.error ? <Notice tone="danger" role="alert">{api.error}</Notice> : <p className="py-6 text-center text-xs text-muted">…</p>
      ) : (
        <div className="rounded-lg border border-border bg-surface">
          <DataTable columns={cols} rows={api.data.tickets} rowKey={(x) => x.id} emptyTitle={t('changes.noTickets')} ariaLabel={t('changes.view.tickets')} />
        </div>
      )}
    </div>
  );
}

type Kind = 'servicenow' | 'jira' | 'rest' | 'csv';
interface SourceCfg {
  base_url?: string; auth_mode?: string; username?: string; header_name?: string; ca_pem?: string; table?: string; query?: string; jql?: string;
  deployment?: string; start_field?: string; end_field?: string; items_path?: string; field_map?: Record<string, string>; approved_values?: string[]; initial_days?: number;
}
interface Source {
  id: number; name: string; kind: Kind; enabled: boolean; config: SourceCfg; has_secret: boolean; sync_minutes: number; last_sync_at?: string; last_sync_ok?: boolean;
  last_sync_error?: string; last_sync_count: number; tickets: number; approved: number;
}
type SourceDraft = Partial<Source> & { secret?: string };
const MAP_FIELDS = ['key', 'title', 'description', 'state', 'approved', 'start', 'end', 'targets', 'url'];

// Save body of a source. An empty `secret` keeps the stored one (the server never sends it back to the screen).
const sourceBody = (s: SourceDraft) => ({ id: s.id, name: s.name, kind: s.kind || 'servicenow', enabled: s.enabled, sync_minutes: s.sync_minutes, secret: s.secret || '', config: s.config || {} });

function SourcesView() {
  const { t } = useI18n();
  const toast = useToast();
  const api = useApi<{ sources: Source[] }>('/api/v1/changes/sources', 0);
  const [ask, confirmEl] = useConfirm();
  const [edit, setEdit] = useState<SourceDraft | null>(null);
  const run = async <T,>(fn: () => Promise<CallResult<T>>, ok: (d: T | null) => string) => {
    const r = await fn();
    if (r.ok) toast(ok(r.data), 'success');
    else toast(r.err, 'error');
    void api.reload();
  };
  const upload = (s: Source) => {
    const inp = document.createElement('input');
    inp.type = 'file';
    inp.accept = '.csv,text/csv';
    inp.onchange = async () => {
      const f = inp.files?.[0];
      if (!f) return;
      const text = await f.text();
      void run(() => call<{ tickets: number }>('POST', `/api/v1/changes/sources/${s.id}/upload`, text, true), (d) => t('changes.src.uploaded', { n: String(d?.tickets ?? 0) }));
    };
    inp.click();
  };
  const setEnabled = (s: Source, enabled: boolean) =>
    void run(() => call('PUT', `/api/v1/changes/sources/${s.id}`, sourceBody({ ...s, enabled, secret: '' })), () => t('changes.set.saved'));
  const remove = async (s: Source) => {
    if (!(await ask({ title: t('changes.src.deleteTitle', { name: s.name }), body: t('changes.src.deleteBody'), tone: 'danger' }))) return;
    void run(() => call('DELETE', `/api/v1/changes/sources/${s.id}`), () => t('changes.src.deleted'));
  };

  const cols: Column<Source>[] = [
    { key: 'name', header: t('changes.src.col.name'), render: (s) => <span className="font-medium">{s.name}</span> },
    { key: 'kind', header: t('changes.src.col.kind'), className: 'w-px whitespace-nowrap', render: (s) => <StatusBadge tone="neutral" dot={false} label={t(`changes.kind.${s.kind}`)} /> },
    { key: 'tickets', header: t('changes.src.col.tickets'), className: 'text-right tabular-nums', render: (s) => fmtNum(s.tickets) },
    { key: 'approved', header: t('changes.src.col.approved'), className: 'text-right tabular-nums', render: (s) => fmtNum(s.approved) },
    {
      key: 'sync',
      header: t('changes.src.col.lastSync'),
      className: 'whitespace-nowrap',
      render: (s) =>
        !s.last_sync_at ? (
          '—'
        ) : (
          <span className="inline-flex items-center gap-2">
            <StatusBadge tone={s.last_sync_ok ? 'ok' : 'danger'} label={s.last_sync_ok ? t('changes.src.syncOK') : t('changes.src.syncFail')} title={s.last_sync_error || undefined} />
            <span className="tabular-nums text-muted">{fmtDateTime(s.last_sync_at)}</span>
            {!s.last_sync_ok && s.last_sync_error && <InfoHint text={s.last_sync_error} />}
          </span>
        ),
    },
  ];

  return (
    <Panel
      title={t('changes.src.title')}
      info={t('changes.src.intro')}
      guide="using/assurance/change-reconciliation/"
      rule
      bodyClassName="p-0"
      actions={
        <Button variant="primary" size="sm" icon={<Plus className="h-3.5 w-3.5" />} onClick={() => setEdit({ kind: 'servicenow', enabled: true, sync_minutes: 15, config: { auth_mode: 'basic', initial_days: 90 } })} data-testid="chg-src-add">
          {t('changes.addSource')}
        </Button>
      }
    >
      {!api.data ? (
        api.error ? <Notice tone="danger" role="alert" className="p-3">{api.error}</Notice> : <p className="py-6 text-center text-xs text-muted">…</p>
      ) : (
        <DataTable
          columns={cols}
          rows={api.data.sources}
          rowKey={(s) => s.id}
          rowTestId={(s) => `chg-src-${s.id}`}
          emptyTitle={t('changes.src.empty')}
          ariaLabel={t('changes.src.title')}
          rowActions={(s) => (
            <RowActions
              testId={`chg-src-actions-${s.id}`}
              menuLabel={t('changes.src.menu', { name: s.name })}
              toggle={{ checked: s.enabled, onChange: (b) => setEnabled(s, b), label: t('changes.src.enabled'), testId: `chg-src-enabled-${s.id}` }}
              items={[
                { id: 'upload', label: t('changes.src.upload'), icon: FileUp, onSelect: () => upload(s), hidden: s.kind !== 'csv', testId: `chg-src-upload-${s.id}` },
                {
                  id: 'sync',
                  label: t('changes.src.sync'),
                  icon: RefreshCw,
                  hidden: s.kind === 'csv',
                  onSelect: () => void run(() => call<{ tickets: number }>('POST', `/api/v1/changes/sources/${s.id}/sync`), (d) => t('changes.src.synced', { n: String(d?.tickets ?? 0) })),
                },
                { id: 'edit', label: t('changes.src.edit'), icon: Pencil, onSelect: () => setEdit({ ...s, secret: '' }) },
                { id: 'delete', label: t('changes.src.delete'), icon: Trash2, danger: true, onSelect: () => void remove(s) },
              ]}
            />
          )}
        />
      )}
      {edit && <SourceForm initial={edit} onClose={() => setEdit(null)} onSaved={() => { setEdit(null); void api.reload(); }} />}
      {confirmEl}
    </Panel>
  );
}

type SourceTest = { ok: boolean; count: number; approved: number; ms: number; error?: string; sample?: { key: string; title: string; approved: boolean; state: string }[] };

function SourceForm({ initial, onClose, onSaved }: { initial: SourceDraft; onClose: () => void; onSaved: () => void }) {
  const { t } = useI18n();
  const [s, setS] = useState(initial);
  const [test, setTest] = useState<SourceTest | null>(null);
  const [err, setErr] = useState('');
  const [busy, setBusy] = useState('');
  const kind = (s.kind || 'servicenow') as Kind;
  const cfg = s.config || {};
  const setCfg = <K extends keyof SourceCfg>(k: K, v: SourceCfg[K]) => setS((o) => ({ ...o, config: { ...(o.config || {}), [k]: v } }));
  const setMap = (k: string, v: string) => setCfg('field_map', { ...(cfg.field_map || {}), [k]: v });
  const save = async () => {
    setBusy('save');
    setErr('');
    const r = await call(s.id ? 'PUT' : 'POST', s.id ? `/api/v1/changes/sources/${s.id}` : '/api/v1/changes/sources', sourceBody({ ...s, kind }));
    setBusy('');
    if (r.ok) onSaved();
    else setErr(r.err);
  };
  const runTest = async () => {
    setBusy('test');
    setErr('');
    setTest(null);
    const r = await call<SourceTest>('POST', '/api/v1/changes/sources/test', sourceBody({ ...s, kind }));
    setBusy('');
    if (!r.ok) setErr(r.err);
    else setTest(r.data);
  };
  const auth = cfg.auth_mode || 'basic';
  return (
    <Modal open wide onClose={onClose} title={s.id ? t('changes.src.editTitle', { name: initial.name || '' }) : t('changes.src.addTitle')}
      footer={<>
        {kind !== 'csv' && <Button onClick={() => void runTest()} loading={busy === 'test'} data-testid="chg-src-test" icon={<PlayCircle className="h-3.5 w-3.5" />}>{t('changes.src.test')}</Button>}
        <Button variant="primary" onClick={() => void save()} loading={busy === 'save'} disabled={!s.name?.trim()} data-testid="chg-src-save">{t('common.save')}</Button>
      </>}>
      <div className="grid gap-3 sm:grid-cols-2">
        <Field label={t('changes.src.kind')}>
          <Select value={kind} onChange={(v) => setS((o) => ({ ...o, kind: v as Kind }))} options={(['servicenow', 'jira', 'rest', 'csv'] as Kind[]).map((k) => ({ value: k, label: t(`changes.kind.${k}`) }))} />
        </Field>
        <Field label={t('changes.src.name')}><TextInput value={s.name || ''} onChange={(e) => setS((o) => ({ ...o, name: e.target.value }))} maxLength={80} data-testid="chg-src-name" /></Field>
        {kind !== 'csv' && (
          <>
            <Field label={t(`changes.src.url.${kind}`)} className="sm:col-span-2">
              <TextInput value={cfg.base_url || ''} onChange={(e) => setCfg('base_url', e.target.value)} placeholder={t(`changes.src.urlPh.${kind}`)} maxLength={300} data-testid="chg-src-url" />
            </Field>
            <Field label={t('changes.src.auth')}>
              <Select value={auth} onChange={(v) => setCfg('auth_mode', v)} options={['basic', 'bearer', 'header', 'none'].map((a) => ({ value: a, label: t(`changes.src.authMode.${a}`) }))} />
            </Field>
            {auth === 'basic' && <Field label={t(kind === 'jira' ? 'changes.src.userJira' : 'changes.src.user')}><TextInput value={cfg.username || ''} onChange={(e) => setCfg('username', e.target.value)} autoComplete="off" /></Field>}
            {auth === 'header' && <Field label={t('changes.src.header')}><TextInput value={cfg.header_name || ''} onChange={(e) => setCfg('header_name', e.target.value)} placeholder="X-API-Key" /></Field>}
            {auth !== 'none' && (
              <Field label={t(`changes.src.secret.${auth}`)} hint={initial.has_secret ? t('changes.src.secretKept') : undefined}>
                <TextInput type="password" value={s.secret || ''} onChange={(e) => setS((o) => ({ ...o, secret: e.target.value }))} autoComplete="new-password" placeholder={initial.has_secret ? '••••••••' : ''} />
              </Field>
            )}
          </>
        )}
        {kind === 'servicenow' && (
          <>
            <Field label={t('changes.src.table')}><TextInput value={cfg.table || ''} onChange={(e) => setCfg('table', e.target.value)} placeholder="change_request" /></Field>
            <Field label={t('changes.src.query')} hint={t('changes.src.queryHint')}><TextInput value={cfg.query || ''} onChange={(e) => setCfg('query', e.target.value)} placeholder="assignment_group.name=DBA" /></Field>
          </>
        )}
        {kind === 'jira' && (
          <>
            <Field label={t('changes.src.deployment')}><Select value={cfg.deployment || 'cloud'} onChange={(v) => setCfg('deployment', v)} options={[{ value: 'cloud', label: t('changes.src.deploy.cloud') }, { value: 'datacenter', label: t('changes.src.deploy.datacenter') }]} /></Field>
            <Field label={t('changes.src.jql')} className="sm:col-span-2"><TextInput value={cfg.jql || ''} onChange={(e) => setCfg('jql', e.target.value)} placeholder='project = CHG AND issuetype = "Change"' /></Field>
            <Field label={t('changes.src.startField')} hint={t('changes.src.fieldHint')}><TextInput value={cfg.start_field || ''} onChange={(e) => setCfg('start_field', e.target.value)} placeholder="customfield_10015" /></Field>
            <Field label={t('changes.src.endField')}><TextInput value={cfg.end_field || ''} onChange={(e) => setCfg('end_field', e.target.value)} placeholder="customfield_10016" /></Field>
          </>
        )}
        {kind === 'rest' && <Field label={t('changes.src.itemsPath')} hint={t('changes.src.itemsPathHint')}><TextInput value={cfg.items_path || ''} onChange={(e) => setCfg('items_path', e.target.value)} placeholder="data.items" /></Field>}
        {(kind === 'rest' || kind === 'csv') && (
          <div className="space-y-1 sm:col-span-2">
            <p className="text-xs font-medium text-foreground">{t(kind === 'csv' ? 'changes.src.mapCsv' : 'changes.src.mapRest')}</p>
            <div className="grid gap-2 sm:grid-cols-3">
              {MAP_FIELDS.map((f) => (
                <Field key={f} label={t(`changes.map.${f}`)} required={f === 'key'}>
                  <TextInput value={cfg.field_map?.[f] || ''} onChange={(e) => setMap(f, e.target.value)} />
                </Field>
              ))}
            </div>
          </div>
        )}
        <Field label={t('changes.src.approvedValues')} hint={t(`changes.src.approvedHint.${kind}`)} className="sm:col-span-2">
          <TextInput value={(cfg.approved_values || []).join(', ')} onChange={(e) => setCfg('approved_values', e.target.value.split(',').map((x) => x.trim()).filter(Boolean))} />
        </Field>
        {kind !== 'csv' && (
          <>
            <Field label={t('changes.src.syncMinutes')}><NumInput value={s.sync_minutes || 15} onChange={(n) => setS((o) => ({ ...o, sync_minutes: n }))} min={5} max={1440} /></Field>
            <Field label={t('changes.src.initialDays')}><NumInput value={cfg.initial_days || 90} onChange={(n) => setCfg('initial_days', n)} min={1} max={365} /></Field>
            <Field label={t('changes.src.ca')} className="sm:col-span-2"><Textarea value={cfg.ca_pem || ''} onChange={(v) => setCfg('ca_pem', v)} rows={2} mono /></Field>
          </>
        )}
        <div className="sm:col-span-2"><Toggle checked={s.enabled !== false} onChange={(b) => setS((o) => ({ ...o, enabled: b }))} label={t('changes.src.enabled')} /></div>
      </div>
      {test && (
        <Notice variant="strip" tone={test.ok ? 'ok' : 'danger'} testId="chg-src-test-result">
          <div className="space-y-2">
            <StatusBadge tone={test.ok ? 'ok' : 'danger'} label={test.ok ? t('changes.src.testOK') : t('changes.src.testFail')} />
            {test.ok && (
              <MetaList
                items={[
                  { label: t('changes.src.testTickets'), value: fmtNum(test.count) },
                  { label: t('changes.src.testApproved'), value: fmtNum(test.approved) },
                  { label: t('changes.src.testTime'), value: t('changes.src.testMs', { ms: String(test.ms) }) },
                ]}
              />
            )}
            {test.error && <Notice tone="danger" size="xs">{test.error}</Notice>}
            {(test.sample || []).length > 0 && (
              <div className="rounded-md border border-border bg-surface">
                <DataTable
                  dense
                  columns={[
                    { key: 'key', header: t('changes.tcol.key'), className: 'font-mono whitespace-nowrap', render: (x) => x.key },
                    { key: 'title', header: t('changes.tcol.title'), render: (x) => x.title },
                    { key: 'state', header: t('changes.tcol.state'), className: 'w-px whitespace-nowrap', render: (x) => <StatusBadge tone={x.approved ? 'ok' : 'neutral'} label={x.approved ? t('changes.approved') : x.state || t('changes.notApproved')} /> },
                  ]}
                  rows={test.sample || []}
                  rowKey={(x) => x.key}
                  ariaLabel={t('changes.src.sample')}
                />
              </div>
            )}
          </div>
        </Notice>
      )}
      {err && <Notice tone="danger" role="alert">{err}</Notice>}
    </Modal>
  );
}

function SettingsView() {
  const { t } = useI18n();
  const toast = useToast();
  const api = useApi<Settings>('/api/v1/changes/settings', 0);
  const [s, setS] = useState<Settings | null>(null);
  const [busy, setBusy] = useState(false);
  useEffect(() => { if (api.data) setS(api.data); }, [api.data]);
  if (!s) return api.error ? <Notice tone="danger" role="alert">{api.error}</Notice> : <p className="py-6 text-center text-xs text-muted">…</p>;
  const toggleClass = (c: string) => setS({ ...s, classes: s.classes.includes(c) ? s.classes.filter((x) => x !== c) : [...s.classes, c] });
  const save = async () => {
    setBusy(true);
    const r = await call<Settings>('PUT', '/api/v1/changes/settings', s);
    setBusy(false);
    if (r.ok) toast(t('changes.set.saved'), 'success');
    else toast(r.err, 'error');
  };
  return (
    <Card
      variant="setting"
      heading={t('changes.set.title')}
      info={t('changes.set.intro')}
      className="max-w-5xl"
      footer={<Button variant="primary" onClick={() => void save()} loading={busy} data-testid="chg-set-save">{t('common.save')}</Button>}
    >
      <Toggle checked={s.enabled} onChange={(b) => setS({ ...s, enabled: b })} label={t('changes.set.enabled')} />
      <fieldset className="space-y-1.5">
        <legend className="text-xs font-medium text-foreground">{t('changes.set.classes')}</legend>
        <div className="flex flex-wrap items-center gap-x-4 gap-y-1">
          {CLASSES.map((c) => (
            <label key={c} className="inline-flex cursor-pointer items-center gap-1.5 text-sm text-foreground">
              <input type="checkbox" checked={s.classes.includes(c)} onChange={() => toggleClass(c)} className="h-3.5 w-3.5 accent-[var(--primary)]" />
              <span className="font-mono text-xs">{c}</span>
            </label>
          ))}
        </div>
      </fieldset>
      <div className="grid gap-3 sm:grid-cols-3">
        <Field label={t('changes.set.graceBefore')}><NumInput value={s.grace_before_minutes} onChange={(n) => setS({ ...s, grace_before_minutes: n })} min={0} max={10080} /></Field>
        <Field label={t('changes.set.graceAfter')}><NumInput value={s.grace_after_minutes} onChange={(n) => setS({ ...s, grace_after_minutes: n })} min={0} max={10080} /></Field>
        <Field label={t('changes.set.maxAge')}><NumInput value={s.max_age_days} onChange={(n) => setS({ ...s, max_age_days: n })} min={1} max={365} /></Field>
        <Field label={t('changes.set.auto')} hint={t('changes.set.autoHint')}><NumInput value={s.auto_threshold} onChange={(n) => setS({ ...s, auto_threshold: n })} min={0.05} max={1} step={0.05} /></Field>
        <Field label={t('changes.set.candidate')} hint={t('changes.set.candidateHint')}><NumInput value={s.candidate_threshold} onChange={(n) => setS({ ...s, candidate_threshold: n })} min={0.05} max={1} step={0.05} /></Field>
        <Field label={t('changes.set.exclude')} hint={t('changes.set.excludeHint')}>
          <TextInput value={s.exclude_users.join(', ')} onChange={(e) => setS({ ...s, exclude_users: e.target.value.split(',').map((x) => x.trim()).filter(Boolean) })} />
        </Field>
      </div>
    </Card>
  );
}
