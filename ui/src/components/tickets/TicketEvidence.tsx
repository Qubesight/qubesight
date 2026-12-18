// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Ticket -> Evidence tab: ONE record per activity the ticket is about: time (with zone), database / OS user, program, client, server,
// database, schema.object, operation, result, row count and the FULL statement. The ticket stores only a short snapshot; the real events are
// read from the SAME endpoint as activity search (POST /api/v1/guardium/reports/execute), so the same role/capability check and the same
// statement display apply (no new masking rule). When no event is found or the user may not search, the stored detail is shown; the
// one-line summary of a manually opened ticket says "no linked events".

import React, { useEffect, useMemo, useState } from 'react';
import Link from 'next/link';
import { Copy, Download, ExternalLink, Search, Sparkles } from 'lucide-react';
import { useI18n } from '@/i18n';
import { fetchWithRetry } from '@/lib/api';
import { copyText } from '@/lib/clipboard';
import { useTimeZone } from '@/lib/timezone';
import { useToast } from '@/components/ui/Toast';
import { SkeletonLine } from '@/components/ui/Skeleton';
import { Btn, fmtTime } from '@/components/assurance/shared';
import StatusBadge from '@/components/ui/StatusBadge';
import MetaList from '@/components/ui/MetaList';
import RowActions from '@/components/ui/RowActions';
import { ACTIVITY_REPORT, VERB_LOGIN_FAILED, activityHref, evidenceCsv, evidenceWindows, isAlertEvidenceOnly, matchEvents, storedToRow, type EvRow } from './evidenceEvents';
import InfoHint from '@/components/ui/InfoHint';
import type { EvidenceRow, PersonTicket } from './types';

type Load = 'idle' | 'loading' | 'done' | 'unavailable';

const LONG_SQL = 280;

/** Enriches the server's stored rows with the real activity-search events; the first paint uses the stored rows right away. */
function useEvents(stored: EvidenceRow[], zone: string): { rows: EvRow[]; load: Load } {
  const base = useMemo(() => stored.map(storedToRow), [stored]);
  const [state, setState] = useState<{ sig: string; rows: EvRow[]; load: Load }>({ sig: '', rows: [], load: 'idle' });
  const sig = useMemo(() => `${zone}|${stored.map((e) => `${e.id}:${e.time}`).join(',')}`, [stored, zone]);
  useEffect(() => {
    const wins = evidenceWindows(stored);
    if (wins.length === 0) { setState({ sig, rows: base, load: 'done' }); return undefined; }
    const ctl = new AbortController();
    setState({ sig, rows: base, load: 'loading' });
    void Promise.all(wins.map((w) => fetchWithRetry<{ data?: Record<string, unknown>[] }>('/api/v1/guardium/reports/execute', {
      method: 'POST', bypassCache: true, useCache: false, maxRetries: 0, timeoutMs: 20000, signal: ctl.signal,
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        target_ip: 'qubesight', datasource_type: 'qubesight', datasource_name: 'QubeSight Cluster (ClickHouse)', report_name: ACTIVITY_REPORT,
        from_date: w.from, to_date: w.to, fetch_size: 500, index_from: 1, sort_column: 'time', sort_order: 'asc', parameters: { db_user: `=${w.user}` },
      }),
    }))).then((res) => {
      if (ctl.signal.aborted) return;
      if (res.every((r) => !r.ok)) { setState({ sig, rows: base, load: 'unavailable' }); return; }
      const results = res.flatMap((r) => (r.ok && r.data && Array.isArray(r.data.data) ? r.data.data : []));
      setState({ sig, rows: matchEvents(stored, results, zone), load: 'done' });
    }).catch(() => { if (!ctl.signal.aborted) setState({ sig, rows: base, load: 'unavailable' }); });
    return () => ctl.abort();
    // eslint-disable-next-line react-hooks/exhaustive-deps -- sig stands for the stored rows and the zone
  }, [sig]);
  return state.sig === sig ? { rows: state.rows, load: state.load } : { rows: base, load: 'loading' };
}

function Field({ label, value, mono }: { label: string; value: string; mono?: boolean }) {
  return (
    <div className="min-w-0">
      <dt className="text-xs text-muted">{label}</dt>
      <dd className={`break-words text-sm text-foreground ${mono ? 'font-mono' : ''} ${value ? '' : 'text-muted'}`}>{value || '—'}</dd>
    </div>
  );
}

function Statement({ sql, onCopy }: { sql: string; onCopy: () => void }) {
  const { t } = useI18n();
  const [open, setOpen] = useState(false);
  const long = sql.length > LONG_SQL || sql.split('\n').length > 6;
  if (!sql) return <p className="text-xs text-muted">{t('personTickets.ev.noStatement')}</p>;
  return (
    <div className="relative rounded-md border border-border bg-surface-2">
      <button type="button" className="absolute right-1 top-1 inline-flex h-6 cursor-pointer items-center gap-1 rounded px-1.5 text-xs text-muted hover:bg-surface hover:text-foreground" onClick={onCopy} aria-label={t('personTickets.ev.copySql')}><Copy className="h-3.5 w-3.5" />{t('personTickets.ev.copy')}</button>
      <pre data-testid="ticket-ev-sql" className={`whitespace-pre-wrap break-words py-2 pl-2 pr-20 font-mono text-xs text-foreground ${long && !open ? 'max-h-24 overflow-hidden' : ''}`}>{sql}</pre>
      {long && <div className="border-t border-border px-2 py-1"><button type="button" className="cursor-pointer text-xs font-medium text-primary hover:underline" aria-expanded={open} onClick={() => setOpen((v) => !v)}>{open ? t('personTickets.ev.collapse') : t('personTickets.ev.expand')}</button></div>}
    </div>
  );
}

export default function TicketEvidence({ tk, evidence, onInvestigate, allHref }: { tk: PersonTicket; evidence: EvidenceRow[]; onInvestigate: (e: EvidenceRow) => void; allHref: string | null }) {
  const { t } = useI18n();
  const { timeZone } = useTimeZone();
  const toast = useToast();
  const { rows, load } = useEvents(evidence, timeZone);
  const total = typeof tk.reopen?.evidence_total === 'number' ? (tk.reopen.evidence_total as number) : evidence.length;
  const allSummary = rows.length > 0 && rows.every((r) => r.kind === 'summary');
  const times = rows.map((r) => Date.parse(r.time)).filter((n) => Number.isFinite(n));
  const t0 = times.length > 0 ? fmtTime(new Date(Math.min(...times)).toISOString()) : '';
  const t1 = times.length > 0 ? fmtTime(new Date(Math.max(...times)).toISOString()) : '';
  const win = t0 && t0 !== t1 ? `${t0} – ${t1}` : t0;
  const searchHref = activityHref(rows.filter((r) => r.kind !== 'summary'));
  const subjectOf = (r: EvRow): EvidenceRow => ({ time: r.time, server: r.server, db_user: r.dbUser, os_user: r.osUser, client_ip: r.clientIp, verb: r.verb, object: r.object, statement: r.sql });
  const copy = async (s: string) => { if (await copyText(s)) toast(t('personTickets.action.copied'), 'success'); };
  const exportCsv = () => {
    const url = URL.createObjectURL(new Blob([evidenceCsv(rows)], { type: 'text/csv;charset=utf-8' }));
    const a = document.createElement('a');
    a.href = url; a.download = `${tk.id}-evidence.csv`; a.click();
    URL.revokeObjectURL(url);
  };

  return (
    <div className="flex h-full min-h-0 flex-col" data-testid="ticket-evidence">
      <div className="flex shrink-0 flex-wrap items-center gap-x-4 gap-y-1 border-b border-border px-4 py-2">
        <MetaList
          items={[
            { label: t('personTickets.ev.countLabel'), value: <span className="tabular-nums">{rows.length}</span>, testId: 'ticket-ev-count' },
            { label: t('personTickets.ev.windowLabel'), value: win ? <span className="tabular-nums">{t('personTickets.ev.window', { w: win, tz: timeZone })}</span> : '', hidden: !win, testId: 'ticket-ev-window' },
          ]}
        />
        {load === 'loading' && <span className="text-xs text-muted" role="status">{t('personTickets.ev.loadingEvents')}</span>}
        <span className="ml-auto flex items-center gap-2">
          {!allSummary && rows.length > 0 && <Link href={searchHref} className="inline-flex items-center gap-1 text-sm font-medium text-primary hover:underline" data-testid="ticket-ev-open-all"><Search className="h-3.5 w-3.5" />{t('personTickets.ev.openSearch')}</Link>}
          {rows.length > 0 && <Btn size="sm" onClick={exportCsv} testId="ticket-ev-csv"><Download className="h-3.5 w-3.5" />{t('personTickets.ev.csv')}</Btn>}
        </span>
      </div>

      <div className="min-h-0 flex-1 overflow-auto custom-scrollbar px-4">
        {rows.length === 0 && <p className="py-4 text-sm text-muted">{t('personTickets.ev.empty')}</p>}
        {allSummary && (
          <p className="flex items-center gap-1 border-b border-border py-3 text-sm font-medium text-foreground" data-testid="ticket-ev-no-linked">
            {t('personTickets.ev.noLinked')}<InfoHint text={t('personTickets.ev.noLinkedHint')} />
          </p>
        )}
        {load === 'unavailable' && !allSummary && <p className="border-b border-border py-2 text-xs text-muted" role="status" data-testid="ticket-ev-unavailable">{t('personTickets.ev.unavailable')}</p>}
        <ul className="divide-y divide-border">
          {rows.map((r) => (
            <li key={r.key} className="py-3" data-testid="ticket-ev-row" data-kind={r.kind}>
              {r.kind === 'summary' ? (
                <>
                  <p className="flex flex-wrap items-center gap-x-3 text-xs text-muted"><span className="font-medium text-foreground">{t('personTickets.ev.summaryLine')}</span>{r.time && <span className="tabular-nums">{fmtTime(r.time)} ({timeZone})</span>}<span className="font-mono">{r.dbUser}</span></p>
                  <p className="mt-0.5 whitespace-pre-wrap break-words text-sm text-foreground">{r.sql}</p>
                </>
              ) : (
                <>
                  <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
                    <span className="text-sm font-medium tabular-nums text-foreground">{r.time ? `${fmtTime(r.time)} (${timeZone})` : t('personTickets.ev.timeUnknown')}</span>
                    <span className="text-sm font-medium text-foreground">{r.verb === VERB_LOGIN_FAILED ? t('personTickets.ev.loginFailed') : r.verb || '—'}</span>
                    {r.ok !== null && <StatusBadge tone={r.ok ? 'ok' : 'danger'} label={r.ok ? t('personTickets.ev.ok') : t('personTickets.ev.failed')} />}
                    {r.kind === 'snapshot' && <StatusBadge tone="neutral" dot={false} label={t('personTickets.ev.snapshot')} />}
                    <RowActions
                      className="ml-auto"
                      testId="ticket-ev-row-actions"
                      menuLabel={t('personTickets.action.more')}
                      items={[
                        { id: 'ticket-ev-open-row', label: t('personTickets.ev.openSearchRow'), icon: ExternalLink, href: activityHref([r]) },
                        { id: 'ticket-ev-investigate', label: t('personTickets.action.openInvestigate'), icon: Sparkles, onSelect: () => onInvestigate(subjectOf(r)) },
                        { id: 'ticket-ev-copy-sql', label: t('personTickets.ev.copySql'), icon: Copy, onSelect: () => void copy(r.sql), hidden: !r.sql },
                      ]}
                    />
                  </div>
                  {r.error && <p role="alert" className="mt-1 break-words text-xs text-danger">{r.error}</p>}
                  <dl className="mt-2 grid grid-cols-2 gap-x-4 gap-y-2 md:grid-cols-3 2xl:grid-cols-4">
                    <Field label={t('personTickets.ev.dbUser')} value={r.dbUser} mono />
                    <Field label={t('personTickets.ev.osUser')} value={r.osUser} mono />
                    <Field label={t('personTickets.ev.program')} value={r.program} />
                    <Field label={t('personTickets.ev.client')} value={r.clientIp && r.clientHost ? `${r.clientIp} (${r.clientHost})` : r.clientIp || r.clientHost} mono />
                    <Field label={t('personTickets.ev.server')} value={r.server} />
                    <Field label={t('personTickets.ev.database')} value={r.database} />
                    <Field label={t('personTickets.ev.object')} value={r.object} mono />
                    <Field label={t(r.verb === VERB_LOGIN_FAILED ? 'personTickets.ev.attempts' : isAlertEvidenceOnly(r) ? 'personTickets.ev.alertCount' : 'personTickets.ev.rowsAffected')} value={r.rows === null ? '' : String(r.rows)} />
                  </dl>
                  <div className="mt-2"><Statement sql={r.sql} onCopy={() => void copy(r.sql)} /></div>
                </>
              )}
            </li>
          ))}
        </ul>
        {!allSummary && <p className="py-2 text-xs text-muted" data-testid="ticket-evidence-note">
          {total > evidence.length ? t('personTickets.ev.showing', { n: evidence.length, total }) : t('personTickets.ev.cap', { n: 50 })}
          {total > evidence.length && allHref && <> <Link href={allHref} className="font-semibold text-primary hover:underline" data-testid="ticket-evidence-all">{t('personTickets.ev.openAll')}</Link></>}
        </p>}
        {load === 'loading' && rows.length === 0 && <SkeletonLine className="h-4 w-1/2" />}
      </div>
    </div>
  );
}
