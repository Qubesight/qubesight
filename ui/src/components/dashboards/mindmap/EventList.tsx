// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useEffect, useState } from 'react';
import { CheckCircle2, ChevronLeft, ChevronRight, Copy, XCircle } from 'lucide-react';
import { CubeLoader } from '@/components/ui/CubeLoader';
import { useI18n } from '@/i18n';
import { useTimeZone } from '@/lib/timezone';
import { useCopyText } from '@/lib/useCopyText';
import { fmtNum } from '@/components/dashboards/shared';
import type { MmEvent, MmEventsPage } from './types';
import { classStyle } from './format';
import { localizeApiBody } from '@/lib/apiError';
import { SessionTimelineButton } from '@/components/sessionTimeline/SessionTimelinePanel';

// Lists a user's events (with session / verb / violation filters) in pages; clicking a row opens the full SQL and details.

export interface EventListProps {
  user: string;
  rangeQuery: string; // useDashRange().query
  params: Record<string, string>; // session, verb, kind, rule, source, db, q, order
  pageSize?: number;
}

export function CopyButton({ text }: { text: string }) {
  const { t } = useI18n();
  const [done, setDone] = useState(false);
  const copyText = useCopyText();
  return (
    <button
      type="button"
      onClick={(e) => {
        e.stopPropagation();
        void copyText(text).then((ok) => { if (ok) { setDone(true); window.setTimeout(() => setDone(false), 1500); } });
      }}
      className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded border border-border text-xs text-muted hover:text-foreground hover:bg-surface-2 cursor-pointer"
    >
      <Copy className="w-3 h-3" />{done ? t('mindmap.copied') : t('mindmap.copy')}
    </button>
  );
}

export function EventMeta({ e }: { e: MmEvent }) {
  const { t } = useI18n();
  const rows: [string, string][] = ([
    ['kind', e.kind], ['verb', e.verb], ['class', e.class], ['database', e.database], ['objects', e.objects], ['rows', e.rows],
    ['response', e.response_ms ? `${e.response_ms} ms` : ''], ['execs', e.execs > 1 ? String(e.execs) : ''], ['risk', e.risk ? String(e.risk) : ''],
    ['rule', e.rule], ['policy', e.policy], ['severity', e.severity], ['error', e.error], ['source', [e.client_ip, e.program].filter(Boolean).join(', ')],
  ] as [string, string][]).filter(([, v]) => v);
  return (
    <dl className="grid grid-cols-[96px_1fr] gap-x-3 gap-y-0.5 text-xs">
      {rows.map(([k, v]) => (
        <React.Fragment key={k}>
          <dt className="text-muted">{t(`mindmap.event.${k}`)}</dt>
          <dd className={`font-mono break-all ${k === 'error' ? 'text-danger' : 'text-foreground/90'}`}>{v}</dd>
        </React.Fragment>
      ))}
    </dl>
  );
}

export function EventList({ user, rangeQuery, params, pageSize = 15 }: EventListProps) {
  const { t } = useI18n();
  const tz = useTimeZone();
  const [page, setPage] = useState(0);
  const [data, setData] = useState<MmEventsPage | null>(null);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [open, setOpen] = useState<string | null>(null);
  const key = JSON.stringify([user, rangeQuery, params]);

  useEffect(() => { setPage(0); setOpen(null); }, [key]);

  useEffect(() => {
    let cancelled = false;
    setLoading(true);
    setError(null);
    const qs = new URLSearchParams({ user, limit: String(pageSize), offset: String(page * pageSize) });
    new URLSearchParams(rangeQuery.replace(/^&/, '')).forEach((v, k) => qs.set(k, v));
    // `session` can be empty: the bucket of records without session info (an empty value is not a filter, it is that bucket).
    for (const [k, v] of Object.entries(params)) if (v !== '' || k === 'session') qs.set(k, v);
    fetch(`/api/v1/analytics/mindmap/events?${qs.toString()}`)
      .then(async (r) => {
        const d = localizeApiBody(await r.json());
        if (!r.ok) throw new Error(d.error || 'error');
        if (!cancelled) setData(d as MmEventsPage);
      })
      .catch((e: Error) => { if (!cancelled) setError(e.message); })
      .finally(() => { if (!cancelled) setLoading(false); });
    return () => { cancelled = true; };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key, page, pageSize]);

  const total = data?.total ?? 0;
  const pages = Math.max(1, Math.ceil(total / pageSize));
  return (
    <div className="space-y-2" data-testid="mm-events">
      <div className="flex items-center justify-between gap-2 text-xs text-muted">
        <span>{t('mindmap.events.total', { n: fmtNum(total) })}</span>
        <div className="flex items-center gap-1">
          {loading && <CubeLoader className="w-3.5 h-3.5 animate-spin" />}
          <button type="button" disabled={page === 0 || loading} onClick={() => setPage((p) => Math.max(0, p - 1))} aria-label={t('mindmap.events.prev')}
            className="p-1 rounded-md hover:bg-surface-2 disabled:opacity-40 cursor-pointer"><ChevronLeft className="w-3.5 h-3.5" /></button>
          <span className="font-mono">{page + 1} / {pages}</span>
          <button type="button" disabled={page + 1 >= pages || loading} onClick={() => setPage((p) => p + 1)} aria-label={t('mindmap.events.next')}
            className="p-1 rounded-md hover:bg-surface-2 disabled:opacity-40 cursor-pointer"><ChevronRight className="w-3.5 h-3.5" /></button>
        </div>
      </div>
      {error && <p className="text-xs text-danger">{error}</p>}
      <div className="border-t border-border">
        {(data?.events || []).map((e) => (
          <div key={e.id} onClick={() => setOpen(open === e.id ? null : e.id)} className="px-1 py-2 border-b border-border text-xs cursor-pointer hover:bg-surface-2">
            <div className="flex items-center gap-2 flex-wrap">
              {e.ok ? <CheckCircle2 className="w-3 h-3 text-success" /> : <XCircle className="w-3 h-3 text-danger" />}
              <span className="font-mono text-xs text-foreground">{tz.formatDateTime(e.time, { year: false, time: 'second' })}</span>
              <span className={`text-xs font-medium px-1.5 rounded-md border ${classStyle(e.class).chip}`}>{e.verb || e.kind}</span>
              {e.database && <span className="font-mono text-xs text-muted">{e.database}</span>}
              {e.risk > 0 && <span className="text-xs font-medium text-warning">{t('mindmap.event.riskShort', { n: e.risk })}</span>}
            </div>
            <p className={`font-mono text-xs text-foreground break-all leading-relaxed mt-1 ${open === e.id ? 'whitespace-pre-wrap' : 'max-h-8 overflow-hidden'}`}>
              {e.sql || e.error || e.rule || '—'}
            </p>
            {open === e.id && (
              <div className="mt-2 space-y-2">
                <div className="flex flex-wrap items-center gap-2">
                  {e.sql && <CopyButton text={e.sql} />}
                  <SessionTimelineButton testId="mindmap-event-timeline" subject={{ at: e.time, session: e.session_id, user: user || undefined, client: e.client_ip, program: e.program }} />
                </div>
                <EventMeta e={e} />
              </div>
            )}
          </div>
        ))}
        {!loading && !error && (data?.events || []).length === 0 && <p className="text-xs text-muted">{t('mindmap.events.empty')}</p>}
      </div>
    </div>
  );
}
