// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Assurance -> Tickets (Enterprise `ai_tickets`). Status tiles on top double as the list filter, one toolbar row below them, then a
// master/detail split: the ticket list on the left, the selected ticket (thread, evidence, actions) on the right. The page fits the
// screen; list and detail scroll inside their own panes.

import React, { useEffect, useMemo, useRef, useState } from 'react';
import { useSearchParams } from 'next/navigation';
import { replaceUrl } from '@/lib/urlState';
import { AlertTriangle, ArrowDownLeft, ArrowUpRight, Plus, RefreshCw, Settings2, X } from 'lucide-react';
import { useI18n } from '@/i18n';
import { fmtDay } from '@/lib/format';
import { pickText } from '@/lib/enText';
import { useAuth } from '@/lib/auth';
import { canonicalRole } from '@/lib/nav';
import { Btn, ErrorBox, qs, useApi, useDebounced, fmtRelative, fmtTime } from '@/components/assurance/shared';
import { FIT_COL } from '@/components/assurance/fit';
import { SkeletonRows } from '@/components/ui/Skeleton';
import { Kpi, KpiRow, type KpiTone } from '@/components/ui/Kpi';
import Toolbar from '@/components/ui/Toolbar';
import DataTable from '@/components/ui/DataTable';
import StatusBadge, { statusTone } from '@/components/ui/StatusBadge';
import Button from '@/components/ui/Button';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import MappingView from './MappingView';
import type { NeedsMapping } from '@/components/automation/types';
import TicketDetail from './TicketDetail';
import TicketSettingsDrawer from './TicketSettings';
import PersonTicketPlanDialog from './PersonTicketPlanDialog';
import type { PersonTicket } from './types';
import { periodFirstDay, periodLastDay } from '@/components/assurance/audit/compliance/types';

type Filter = 'all' | 'open' | 'attention' | 'awaiting' | 'closed';
/** Tile order: what needs work first, "All" last. */
const TILES: { id: Filter; tone: KpiTone }[] = [
  { id: 'open', tone: 'default' },
  { id: 'attention', tone: 'danger' },
  { id: 'awaiting', tone: 'warning' },
  { id: 'closed', tone: 'default' },
  { id: 'all', tone: 'default' },
];
const ACTIVE = 'open,awaiting_reply,replied,follow_up_sent,reminded,escalated';
const AWAITING = 'awaiting_reply,follow_up_sent,reminded';

type Window = { from: string; to: string };
type ListResp = { tickets: PersonTicket[]; total: number };

function listUrl(f: Filter, q: string, win: Window, limit = 200): string {
  const p: Record<string, string | number> = { limit };
  if (win.from) p.created_from = win.from;
  if (win.to) p.created_to = win.to;
  if (f === 'open') p.status = ACTIVE;
  if (f === 'awaiting') p.status = AWAITING;
  if (f === 'closed') p.status = 'closed';
  if (f === 'attention') p.attention = 1;
  if (q.trim()) p.q = q.trim();
  return `/api/v1/person-tickets${qs(p)}`;
}

/** Same predicates as the server's list filters (person-tickets store), applied to a complete "all" result. */
function countRows(rows: PersonTicket[], total: number): Record<Filter, number> {
  const active = new Set(ACTIVE.split(','));
  const awaiting = new Set(AWAITING.split(','));
  const n = (f: (r: PersonTicket) => boolean) => rows.filter(f).length;
  return {
    open: n((r) => active.has(r.status)),
    attention: n((r) => (r.attention || r.status === 'replied') && r.status !== 'closed'),
    awaiting: n((r) => awaiting.has(r.status)),
    closed: n((r) => r.status === 'closed'),
    all: total,
  };
}

/**
 * Tile counts without a new endpoint. One "all" request (the list itself when "All" is selected) is counted on the client when it holds
 * every ticket; only when there are more tickets than one page does each tile ask the same list endpoint with limit=1 for its total.
 */
function useTileCounts(current: Filter, q: string, win: Window, list: ListResp | null): { counts: Record<Filter, number | undefined>; reload: () => void } {
  const allResp = useApi<ListResp>(current === 'all' ? null : listUrl('all', q, win), 30000);
  const all = current === 'all' ? list : allResp.data;
  const complete = !!all && all.tickets.length >= all.total;
  const url = (f: Filter) => (complete || !all || f === current ? null : listUrl(f, q, win, 1));
  const open = useApi<ListResp>(url('open'), 30000);
  const attention = useApi<ListResp>(url('attention'), 30000);
  const awaiting = useApi<ListResp>(url('awaiting'), 30000);
  const closed = useApi<ListResp>(url('closed'), 30000);
  const byId: Record<Exclude<Filter, 'all'>, typeof open> = { open, attention, awaiting, closed };
  const counts: Record<Filter, number | undefined> = complete && all
    ? countRows(all.tickets, all.total)
    : { open: open.data?.total, attention: attention.data?.total, awaiting: awaiting.data?.total, closed: closed.data?.total, all: all?.total };
  if (list && !complete) counts[current] = list.total;
  const reload = () => {
    if (current !== 'all') void allResp.reload();
    if (!complete) (Object.keys(byId) as Exclude<Filter, 'all'>[]).forEach((id) => { if (id !== current) void byId[id].reload(); });
  };
  return { counts, reload };
}

/** Direction hint of a row: waiting (outgoing arrow), reply received (incoming arrow, strong ink), not sent, escalated. */
function dirHint(r: PersonTicket): { icon: 'out' | 'in' | 'none'; key: string; at: string | null; strong: boolean } | null {
  switch (r.status) {
    case 'awaiting_reply': case 'follow_up_sent': case 'reminded': return { icon: 'out', key: 'waiting', at: r.last_out_at || r.awaiting_since, strong: false };
    case 'replied': return { icon: 'in', key: 'replied', at: r.replied_at, strong: true };
    case 'escalated': return { icon: 'out', key: 'escalated', at: r.escalated_at, strong: false };
    case 'open': return { icon: 'none', key: 'notSent', at: null, strong: false };
    default: return null;
  }
}

/** One list row in at most three lines: person + state badges, subject + last activity, ticket id + account + reply direction. */
function TicketRow({ r, locale }: { r: PersonTicket; locale: string }) {
  const { t } = useI18n();
  const unread = r.status === 'replied' || (r.attention && r.status !== 'closed');
  const h = dirHint(r);
  return (
    <span className="block min-w-0 space-y-0.5" data-testid={`ticket-row-${r.id}`}>
      <span className="flex items-center gap-2">
        <span className={`min-w-0 flex-1 truncate text-foreground ${unread ? 'font-semibold' : 'font-medium'}`}>{r.person_name || r.person_mail}</span>
        <StatusBadge tone={statusTone(r.severity)} label={t(`personTickets.sev.${r.severity}`)} />
        <StatusBadge tone={statusTone(r.status)} label={t(`personTickets.status.${r.status}`)} />
      </span>
      <span className="flex items-center gap-2 text-xs text-muted">
        <span className="min-w-0 flex-1 truncate" title={pickText(locale, r.subject, r.subject_en)}>{pickText(locale, r.subject, r.subject_en)}</span>
        <span className="shrink-0 whitespace-nowrap tabular-nums" title={`${t('personTickets.col.activity')}: ${fmtTime(r.last_activity_at)}`}>{fmtRelative(r.last_activity_at)}</span>
      </span>
      <span className="flex items-center gap-2 text-xs text-muted">
        <span className="shrink-0 font-mono text-foreground">{r.id}</span>
        <span className="min-w-0 truncate font-mono" title={r.db_user}>{r.db_user}</span>
        {r.attention && r.status !== 'closed' && <StatusBadge tone="danger" icon={AlertTriangle} label={t('personTickets.filter.attention')} />}
        {h && (
          <span className={`ml-auto flex shrink-0 items-center gap-1 ${h.strong ? 'font-medium text-foreground' : 'text-muted'}`} data-testid="ticket-row-hint" data-direction={h.icon}>
            {h.icon === 'out' && <ArrowUpRight className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />}
            {h.icon === 'in' && <ArrowDownLeft className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />}
            {t(`personTickets.list.hint.${h.key}`)}
            {h.at ? <span className="tabular-nums" title={fmtTime(h.at)}>{fmtRelative(h.at)}</span> : null}
          </span>
        )}
      </span>
    </span>
  );
}

function TicketList() {
  const { t, locale } = useI18n();
  const { user } = useAuth();
  const sp = useSearchParams();
  const role = canonicalRole(user?.role);
  const canAct = role === 'admin' || role === 'analyst' || role === 'dba';
  // Links: from the compliance report (?filter=all&created_from=...&created_to=...) the same set the report counted (opened in the period); from the Decision Center (?filter=attention) the tickets that need attention.
  const [filter, setFilter] = useState<Filter>(() => (sp.get('filter') === 'all' ? 'all' : sp.get('filter') === 'attention' ? 'attention' : 'open'));
  const [win, setWin] = useState<Window>(() => ({ from: sp.get('created_from') || '', to: sp.get('created_to') || '' }));
  const [q, setQ] = useState('');
  const dq = useDebounced(q, 300);
  const [sel, setSel] = useState(sp.get('id') || '');
  const [plan, setPlan] = useState(false);
  const [settings, setSettings] = useState(false);
  const list = useApi<ListResp>(listUrl(filter, dq, win), 30000);
  const rows = useMemo(() => list.data?.tickets || [], [list.data]);
  const tiles = useTileCounts(filter, dq, win, list.data);

  // Only the first load with no selection takes the first row. A selected ticket stays in the detail panel even when it leaves the list (closed, or
  // outside the filter, or a ?id= link to a closed ticket): the panel loads it by id and says that it is not in the list, so an action
  // never lands on a ticket the user did not pick.
  const firstPick = useRef(true);
  useEffect(() => {
    if (!list.data) return;
    if (firstPick.current && !sel && rows.length > 0) setSel(rows[0].id);
    firstPick.current = false;
  }, [list.data, rows, sel]);
  const selOutside = !!sel && !!list.data && !list.loading && !rows.some((r) => r.id === sel);

  const pick = (id: string) => {
    setSel(id);
    replaceUrl(`/assurance/tickets?id=${encodeURIComponent(id)}`);
  };
  const reloadAll = () => {
    void list.reload();
    tiles.reload();
  };

  return (
    <div className={FIT_COL} data-testid="tickets-page">
      <KpiRow className="shrink-0 grid-cols-5" testId="ticket-kpis">
        {TILES.map(({ id, tone }) => (
          <Kpi key={id} compact label={t(`personTickets.filter.${id}`)} value={tiles.counts[id] ?? '—'} tone={(tiles.counts[id] ?? 0) > 0 ? tone : 'default'}
            onClick={() => setFilter(id)} active={filter === id} testId={`ticket-filter-${id}`} />
        ))}
      </KpiRow>

      <div>
        <Toolbar
          search={{ value: q, onChange: setQ, placeholder: t('personTickets.search.ph'), label: t('personTickets.search.ph'), widthClass: 'w-64' }}
          filters={win.from ? (
            <span className="inline-flex items-center gap-1" role="status" data-testid="tickets-from-report">
              <StatusBadge tone="info" label={t('personTickets.fromReport', { from: fmtDay(periodFirstDay({ from: win.from, to: win.to })), to: fmtDay(periodLastDay({ from: win.from, to: win.to })) })} />
              <Button size="icon-xs" variant="ghost" onClick={() => setWin({ from: '', to: '' })} title={t('personTickets.fromReportClear')} aria-label={t('personTickets.fromReportClear')} icon={<X className="h-3.5 w-3.5" />} />
            </span>
          ) : undefined}
          meta={t('personTickets.count', { n: list.data?.total ?? 0 })}
          actions={(
            <>
              <Button size="sm" onClick={reloadAll} icon={<RefreshCw className="h-3.5 w-3.5" aria-hidden="true" />}>{t('personTickets.btn.refresh')}</Button>
              <Btn onClick={() => setSettings(true)} testId="ticket-settings-btn"><Settings2 className="h-3.5 w-3.5" />{t('personTickets.btn.settings')}</Btn>
              {canAct && <Btn variant="primary" onClick={() => setPlan(true)} testId="ticket-new"><Plus className="h-3.5 w-3.5" />{t('personTickets.btn.new')}</Btn>}
            </>
          )}
        />
      </div>

      <div className="grid gap-3 fit:flex-1 fit:min-h-0 lg:grid-cols-[minmax(340px,0.9fr)_minmax(0,1.4fr)]">
        <section className="flex min-h-[320px] flex-col overflow-hidden rounded-lg border border-border bg-surface fit:min-h-0" data-testid="ticket-list">
          <div className="min-h-0 flex-1 overflow-auto custom-scrollbar">
            {list.loading && !list.data ? <div className="p-3"><SkeletonRows rows={8} cols={3} /></div> : list.error && !list.data ? <div className="p-3"><ErrorBox error={list.error} onRetry={list.reload} /></div> : (
              <DataTable
                columns={[{ key: 'ticket', header: t('personTickets.list.title'), render: (r: PersonTicket) => <TicketRow r={r} locale={locale} />, className: 'max-w-0' }]}
                rows={rows}
                rowKey={(r) => r.id}
                onRowClick={(r) => pick(r.id)}
                rowLabel={(r) => `${r.id} ${r.person_name || r.person_mail}`}
                rowCurrent={(r) => r.id === sel}
                stickyHeader
                ariaLabel={t('personTickets.list.title')}
                emptyTitle={t('personTickets.empty.title')}
                emptyDescription={t('personTickets.empty.sub')}
                emptyAction={canAct ? <Btn onClick={() => setPlan(true)}><Plus className="h-3.5 w-3.5" />{t('personTickets.btn.new')}</Btn> : undefined}
              />
            )}
          </div>
        </section>
        <section className="flex min-h-[320px] flex-col overflow-hidden rounded-lg border border-border bg-surface fit:min-h-0">
          {sel && selOutside && (
            <div className="flex shrink-0 items-center gap-2 border-b border-border px-3 py-1.5 text-xs text-muted" role="status" data-testid="ticket-selected-outside">
              <span className="min-w-0 flex-1">{t('personTickets.detail.outsideList', { id: sel })}</span>
              <Button size="icon-xs" variant="ghost" onClick={() => { setSel(''); replaceUrl('/assurance/tickets'); }} title={t('personTickets.detail.clearSel')} aria-label={t('personTickets.detail.clearSel')} icon={<X className="h-3.5 w-3.5" />} />
            </div>
          )}
          {sel ? <TicketDetail key={sel} id={sel} canAct={canAct} onChanged={reloadAll} /> : <p className="p-4 text-sm text-muted">{t('personTickets.detail.pick')}</p>}
        </section>
      </div>

      <PersonTicketPlanDialog open={plan} scope={null} onClose={() => setPlan(false)} onCreated={async (ids) => {
        // Reload the list first, then select the new ticket: otherwise an id missing from the old rows sends the selection back.
        await list.reload();
        tiles.reload();
        if (ids[0]) pick(ids[0]);
      }} />
      <TicketSettingsDrawer open={settings} canEdit={role === 'admin'} onClose={() => setSettings(false)} />
    </div>
  );
}

/** Tickets page: the ticket list, or (?view=mapping) the database accounts whose person could not be found. */
export default function TicketsPage() {
  const { t } = useI18n();
  const sp = useSearchParams();
  const [view, setView] = useState<'list' | 'mapping'>(sp.get('view') === 'mapping' ? 'mapping' : 'list');
  // An old Orchestration link (?tab=automations&sub=mapping) arrives with its own parameters carried along: drop them from the address.
  const stale = sp.get('tab') !== null || sp.get('sub') !== null;
  useEffect(() => {
    if (!stale) return;
    const p = new URLSearchParams(window.location.search);
    p.delete('tab'); p.delete('sub');
    replaceUrl(`/assurance/tickets${p.toString() ? `?${p.toString()}` : ''}`);
  }, [stale]);
  // One shared list: the badge and the Needs-mapping view read the same data, so an optimistic removal updates both at once.
  const need = useApi<{ accounts: NeedsMapping[] }>('/api/v1/automations/needs-mapping', 60000);
  const n = need.data?.accounts?.length ?? 0;
  return (
    <div className={FIT_COL} data-testid="tickets-view">
      <div className="shrink-0">
        <SegmentedFilter label={t('personTickets.view.label')} testId="tickets-view-switch" value={view}
          onChange={(v) => { setView(v === 'mapping' ? 'mapping' : 'list'); replaceUrl(v === 'mapping' ? '/assurance/tickets?view=mapping' : '/assurance/tickets'); }}
          options={[{ id: 'list', label: t('personTickets.view.list'), testId: 'tickets-view-list' }, { id: 'mapping', label: t('personTickets.view.mapping'), count: n || undefined, testId: 'tickets-view-mapping' }]} />
      </div>
      {view === 'mapping' ? <MappingView api={need} /> : <TicketList />}
    </div>
  );
}
