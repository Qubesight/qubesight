// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useEffect, useState, useRef } from 'react';
import { useModalFocus } from '@/components/ui/useModalFocus';
import { ChevronDown, ChevronLeft, ChevronRight, History, Search, ShieldOff, X } from 'lucide-react';
import { CubeLoader } from '@/components/ui/CubeLoader';
import { DashEmpty, fmtNum, fmtDashTime } from '@/components/dashboards/shared';
import { valueLabel } from '@/lib/values';
import { utcIso } from '@/lib/series';
import { useI18n } from '@/i18n';
import InfoHint from '@/components/ui/InfoHint';
import MetaList from '@/components/ui/MetaList';
import RowActions from '@/components/ui/RowActions';
import StatusBadge from '@/components/ui/StatusBadge';
import Switch from '@/components/ui/Switch';
import { apiMessageText } from '@/lib/apiError';
import { FalsePositiveForm } from '@/components/dashboards/FalsePositiveForm';
import InvestigatePanel, { type InvestigateSubject } from '@/components/dashboards/InvestigatePanel';
import SessionTimelinePanel, { canOpenSessionTimeline, type SessionTimelineSubject } from '@/components/sessionTimeline/SessionTimelinePanel';

// Paged list of the events behind a dashboard number, queried with the same condition the number was counted with.
interface SecurityEventsProps {
  eventKey: string;
  rangeQuery: string; // useDashRange().query (&hours=.. | &from=..&to=..)
  user?: string;
  ip?: string;
  rule?: string;
  includeSystem?: boolean;
  pageSize?: number;
  /** Pattern detections (XSS, SQL injection ...) can be marked as false positive by admins and analysts. */
  canFeedback?: boolean;
  /** Called after a false-positive mark so the dashboard counts reload. */
  onChanged?: () => void;
}

interface EventRow {
  time: string; request_type: string; user: string; ip: string; db: string; verb: string; objects: string;
  sql: string; error: string; rule: string; policy: string; severity: string; session_id: string;
  succeeded: string; source: string; source_file: string; server?: string; program?: string; os_user?: string;
  // Grouped view (group=1): number of events identical except for the time, first/last time, group key and session count.
  count?: number; first_time?: string; last_time?: string; group_key?: string; sessions?: number;
  /** Digest of the SQL with literals replaced by ?; a false-positive mark targets this pattern. */
  query_hash?: string;
}

const FAILED = ['0', 'FALSE', 'false'];
const SUCCEEDED = ['1', 'TRUE', 'true'];

function Pager({ page, pages, busy, onPage }: { page: number; pages: number; busy?: boolean; onPage: (p: number) => void }) {
  const { t } = useI18n();
  return (
    <span className="inline-flex items-center gap-1 text-xs text-muted">
      <button type="button" disabled={page === 0 || busy} onClick={() => onPage(Math.max(0, page - 1))} aria-label={t('miscUi.dataTable.prevPage')}
        className="p-1 rounded border border-border hover:bg-surface-2 disabled:opacity-40 cursor-pointer"><ChevronLeft className="w-3.5 h-3.5" /></button>
      <span className="tabular-nums">{page + 1} / {pages}</span>
      <button type="button" disabled={page + 1 >= pages || busy} onClick={() => onPage(page + 1)} aria-label={t('miscUi.dataTable.nextPage')}
        className="p-1 rounded border border-border hover:bg-surface-2 disabled:opacity-40 cursor-pointer"><ChevronRight className="w-3.5 h-3.5" /></button>
    </span>
  );
}

// Every time of one group (gk=<group key>), paged; times only.
function GroupTimes({ query, groupKey, title, onClose }: { query: string; groupKey: string; title: string; onClose: () => void }) {
  const { t } = useI18n();
  const size = 50;
  const [page, setPage] = useState(0);
  const [data, setData] = useState<{ total: number; times: string[] } | null>(null);
  const [error, setError] = useState<string | null>(null);
  useEffect(() => {
    let cancelled = false;
    const qs = new URLSearchParams(query);
    qs.set('gk', groupKey);
    qs.set('limit', String(size));
    qs.set('offset', String(page * size));
    qs.delete('group');
    fetch(`/api/v1/analytics/dash/events?${qs.toString()}`)
      .then(async r => {
        const d = await r.json().catch(() => ({}));
        if (!r.ok) throw new Error(apiMessageText(d) || t('dashShared.dataError'));
        if (!cancelled) setData(d);
      })
      .catch((e: Error) => { if (!cancelled) setError(e.message); });
    return () => { cancelled = true; };
  }, [query, groupKey, page, t]);
  const dialogRef = useRef<HTMLDivElement>(null);
  useModalFocus(dialogRef, true, onClose);
  const pages = Math.max(1, Math.ceil((data?.total ?? 0) / size));
  return (
    <div className="fixed inset-0 z-[100] flex items-center justify-center bg-black/60 p-4" onClick={(e) => { e.stopPropagation(); onClose(); }} data-testid="sec-group-times">
      <div ref={dialogRef} tabIndex={-1} role="dialog" aria-modal="true" className="w-full max-w-sm rounded-lg border border-border bg-surface shadow-overlay outline-none" onClick={(e) => e.stopPropagation()}>
        <div className="flex items-center justify-between gap-2 border-b border-border px-4 py-2.5">
          <div className="min-w-0">
            <p className="text-sm font-medium text-foreground">{t('dashSec.groupTimesTitle', { n: data ? fmtNum(data.total) : '…' })}</p>
            <p className="truncate text-xs text-muted" title={title}>{title}</p>
          </div>
          <button type="button" onClick={onClose} className="p-1 rounded hover:bg-surface-2 cursor-pointer" aria-label={t('miscUi.confirmModal.cancel')}><X className="w-4 h-4" /></button>
        </div>
        {error && <p className="px-4 py-2 text-xs text-danger">{error}</p>}
        <ol className="max-h-[60vh] overflow-y-auto custom-scrollbar px-4 py-2 font-mono text-xs text-foreground/90">
          {(data?.times || []).map((tm, i) => (
            <li key={i} className="py-0.5 tabular-nums"><span className="text-muted mr-2">{page * size + i + 1}.</span>{fmtDashTime(tm)}</li>
          ))}
          {!data && !error && <li className="py-2"><CubeLoader className="w-3.5 h-3.5 animate-spin" /></li>}
        </ol>
        {pages > 1 && (
          <div className="flex items-center justify-end border-t border-border px-4 py-2">
            <Pager page={page} pages={pages} onPage={setPage} />
          </div>
        )}
      </div>
    </div>
  );
}

export function SecurityEvents({ eventKey, rangeQuery, user, ip, rule, includeSystem, pageSize = 25, canFeedback = false, onChanged }: SecurityEventsProps) {
  const { t } = useI18n();
  const [reload, setReload] = useState(0);
  const [page, setPage] = useState(0);
  const [data, setData] = useState<{ total: number; events: EventRow[]; groupsTotal?: number } | null>(null);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [open, setOpen] = useState<number | null>(null);
  // Merge identical events (default on): events that differ only in time show as one row with xN.
  const [grouped, setGrouped] = useState(true);
  const [rangeOpen, setRangeOpen] = useState<number | null>(null);
  const [investigate, setInvestigate] = useState<InvestigateSubject | null>(null);
  const [timeline, setTimeline] = useState<SessionTimelineSubject | null>(null);
  const [timesOf, setTimesOf] = useState<EventRow | null>(null);

  useEffect(() => { setPage(0); setOpen(null); setRangeOpen(null); }, [eventKey, rangeQuery, user, ip, rule, includeSystem, grouped]);
  const baseQuery = (() => {
    const qs = new URLSearchParams({ key: eventKey });
    new URLSearchParams(rangeQuery.replace(/^&/, '')).forEach((v, k) => qs.set(k, v));
    if (user) qs.set('user', user);
    if (ip) qs.set('ip', ip);
    if (rule) qs.set('rule', rule);
    if (includeSystem) qs.set('include_system', '1');
    return qs.toString();
  })();

  useEffect(() => {
    let cancelled = false;
    setLoading(true);
    setError(null);
    const qs = new URLSearchParams(baseQuery);
    qs.set('limit', String(pageSize));
    qs.set('offset', String(page * pageSize));
    if (grouped) qs.set('group', '1');
    fetch(`/api/v1/analytics/dash/events?${qs.toString()}`)
      .then(async r => {
        const d = await r.json().catch(() => ({}));
        if (!r.ok) throw new Error(apiMessageText(d) || t('dashShared.dataError'));
        if (!cancelled) setData(grouped ? { total: d.total, events: d.groups || [], groupsTotal: d.groups_total } : d);
      })
      .catch((e: Error) => { if (!cancelled) setError(e.message); })
      .finally(() => { if (!cancelled) setLoading(false); });
    return () => { cancelled = true; };
  }, [baseQuery, grouped, page, pageSize, t, reload]);

  // Guardium writes "?" for an empty user; empty values show as "-".
  const shown = (v?: string) => (v && v !== '?' ? v : '—');
  // Event type id (DB_SQL, SESSION_CONNECT ...) in the selected language; unknown ids keep the raw value.
  const reqType = (v: string) => {
    const k = `dashSec.reqType.${v}`;
    const s = t(k);
    return s === k ? v : s;
  };
  const total = data?.total ?? 0;
  const rows = grouped ? (data?.groupsTotal ?? 0) : total;
  const pages = Math.max(1, Math.ceil(rows / pageSize));

  return (
    <div className="space-y-2">
      <div className="flex items-center justify-between gap-2 text-xs text-muted">
        <span className="tabular-nums" data-testid="sec-ev-total">
          {!data
            ? (loading ? t('dashSec.evLoading') : '')
            : grouped && data?.groupsTotal !== undefined && data.groupsTotal !== total
            ? t('dashSec.evTotalGroups', { n: fmtNum(total), g: fmtNum(data.groupsTotal) })
            : t('dashSec.evTotal', { n: fmtNum(total) })}
        </span>
        <div className="flex items-center gap-3">
          <span className="inline-flex items-center gap-1">
            <Switch checked={grouped} onChange={setGrouped} label={t('dashSec.groupToggle')} showLabel testId="sec-group-toggle" />
            <InfoHint text={t('dashSec.groupHint')} label={t('dashSec.groupToggle')} />
          </span>
          {loading && <CubeLoader className="w-3.5 h-3.5 animate-spin" />}
          <Pager page={page} pages={pages} busy={loading} onPage={setPage} />
        </div>
      </div>
      {error && <p className="text-xs text-danger">{error}</p>}
      <ul className="divide-y divide-border rounded-lg border border-border">
        {(data?.events || []).map((e, i) => {
          const isOpen = open === i;
          const failed = FAILED.includes(e.succeeded);
          const tlSubject: SessionTimelineSubject = { at: utcIso(e.time), session: e.session_id, server: e.server, user: e.user, client: e.ip, program: e.program };
          const canInvestigate = !!(e.user || e.ip);
          const canFp = canFeedback && !!e.query_hash && !!e.user && e.user !== '?';
          return (
            <li key={i} className={`group text-xs ${isOpen ? 'bg-surface-2/40' : 'hover:bg-surface-2'}`} data-testid="sec-event-row">
              <div className="flex items-start gap-2 px-3 py-2">
                <button type="button" onClick={() => setOpen(isOpen ? null : i)} aria-expanded={isOpen} aria-label={t('dashSec.evDetails')}
                  className="mt-0.5 inline-flex h-5 w-5 shrink-0 cursor-pointer items-center justify-center rounded text-muted group-hover:text-primary">
                  {isOpen ? <ChevronDown className="h-3.5 w-3.5" /> : <ChevronRight className="h-3.5 w-3.5" />}
                </button>
                <div className="min-w-0 flex-1 cursor-pointer" onClick={() => setOpen(isOpen ? null : i)}>
                  {/* Who, when, from where, on which server and what: labelled on every row, readable without opening it. */}
                  <div className="flex flex-wrap items-center gap-2">
                    <span className="font-mono font-medium tabular-nums text-foreground">{fmtDashTime(e.time)}</span>
                    {(e.count ?? 1) > 1 && (
                      <button type="button" onClick={(ev) => { ev.stopPropagation(); setRangeOpen(rangeOpen === i ? null : i); }} data-testid="sec-group-count"
                        title={t('dashSec.groupCountHint')} className="cursor-pointer rounded-full border border-border-strong px-1.5 text-xs font-medium tabular-nums text-foreground hover:bg-surface-2">×{fmtNum(e.count ?? 1)}</button>
                    )}
                    <StatusBadge tone="info" dot={false} label={reqType(e.request_type)} title={e.request_type} />
                    {failed && <StatusBadge tone="danger" label={valueLabel('outcome', 'failed')} title={e.succeeded} />}
                  </div>
                  <MetaList
                    className="mt-1 !gap-x-4 !gap-y-1"
                    testId="sec-event-who"
                    items={([['user', shown(e.user)], ['ip', shown(e.ip)], ['server', e.server || ''], ['db', e.db], ['verb', e.verb]] as [string, string][])
                      .filter(([, v]) => v)
                      .map(([k, v]) => ({ label: t(`dashSec.ev.${k}`), value: <span className="font-mono">{v}</span> }))}
                  />
                  {rangeOpen === i && (e.count ?? 1) > 1 && (
                    <div className="mt-1 flex flex-wrap items-center gap-3" onClick={(ev) => ev.stopPropagation()} data-testid="sec-group-range">
                      <MetaList items={[
                        { label: t('dashSec.groupRange'), value: <span className="font-mono">{fmtDashTime(e.first_time || e.time)} – {fmtDashTime(e.last_time || e.time)}</span> },
                        { label: t('dashSec.groupSessionsLabel'), value: fmtNum(e.sessions ?? 0), hidden: (e.sessions ?? 0) <= 1 },
                      ]} />
                      <button type="button" onClick={() => setTimesOf(e)} className="font-medium text-primary hover:underline cursor-pointer" data-testid="sec-group-times-open">
                        {t('dashSec.groupShowTimes', { n: fmtNum(e.count ?? 0) })}
                      </button>
                    </div>
                  )}
                  <p className={`mt-1 font-mono text-foreground/90 break-all leading-relaxed ${isOpen ? '' : 'max-h-10 overflow-hidden'}`}>
                    {e.sql || e.error || e.rule || '—'}
                  </p>
                </div>
                <RowActions
                  menuLabel={t('dashAudit.inv.actions')}
                  testId="sec-event"
                  items={[
                    {
                      id: 'sec-investigate', label: t('inv.button'), icon: Search, hidden: !canInvestigate,
                      onSelect: () => setInvestigate({ key: eventKey, time: e.time, user: e.user, ip: e.ip, server: e.server, db: e.db, session_id: e.session_id,
                        program: e.program, verb: e.verb, objects: e.objects, sql: e.sql }),
                    },
                    { id: 'sec-timeline', label: t('stl.button'), icon: History, hidden: !canInvestigate || !canOpenSessionTimeline(tlSubject), onSelect: () => setTimeline(tlSubject) },
                    { id: 'sec-false-positive', label: t('dashSec.sig.fpAction'), icon: ShieldOff, hidden: !canFp, onSelect: () => setOpen(i) },
                  ]}
                />
              </div>
              {isOpen && (
                <div className="px-3 pb-2 pl-10">
                  <MetaList
                    layout="grid"
                    className="!text-xs"
                    items={([
                      ['time', fmtDashTime(e.time)], ['user', shown(e.user)], ['ip', shown(e.ip)], ['os_user', e.os_user || ''], ['program', e.program || ''],
                      ['server', e.server || ''], ['db', e.db], ['verb', e.verb],
                      ['succeeded', e.succeeded ? (FAILED.includes(e.succeeded) ? valueLabel('outcome', 'failed') : SUCCEEDED.includes(e.succeeded) ? valueLabel('outcome', 'success') : e.succeeded) : ''],
                      ['request_type', reqType(e.request_type)], ['session_id', e.session_id], ['objects', e.objects], ['error', e.error],
                      ['rule', e.rule], ['policy', e.policy], ['severity', e.severity], ['source', e.source], ['source_file', e.source_file],
                    ] as [string, string][]).filter(([, v]) => v).map(([k, v]) => ({ label: t(`dashSec.ev.${k}`), value: <span className="font-mono break-all">{v}</span> }))}
                  />
                </div>
              )}
              {isOpen && canFp && (
                <div className="px-3 pb-2 pl-10">
                  <FalsePositiveForm target={{ kind: 'detector', rule_id: eventKey, entity_kind: 'user', entity: e.user, template_hash: e.query_hash || '', template: e.sql }}
                    onDone={() => { setOpen(null); setReload((n) => n + 1); onChanged?.(); }} />
                </div>
              )}
            </li>
          );
        })}
      </ul>
      {!loading && !error && (data?.events || []).length === 0 && <DashEmpty text={t('dashSec.catNoSamples')} />}
      {investigate && <InvestigatePanel subject={investigate} onClose={() => setInvestigate(null)} />}
      {timeline && <SessionTimelinePanel subject={timeline} onClose={() => setTimeline(null)} />}
      {timesOf && timesOf.group_key && (
        <GroupTimes query={baseQuery} groupKey={timesOf.group_key} title={`${shown(timesOf.user)}, ${shown(timesOf.ip)}: ${(timesOf.sql || timesOf.error || timesOf.verb || '').slice(0, 120)}`} onClose={() => setTimesOf(null)} />
      )}
    </div>
  );
}
