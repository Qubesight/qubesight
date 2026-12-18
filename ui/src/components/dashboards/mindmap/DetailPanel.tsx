// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import StatusBadge from '@/components/ui/StatusBadge';
import { Filter } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useTimeZone } from '@/lib/timezone';
import { fmtNum } from '@/components/dashboards/shared';
import { sessionEventParams, type MmSubject, type MmUserData } from './types';
import { mmUserLabel, type Payload } from './tree';
import { classStyle, fmtDuration } from './format';
import { CopyButton, EventList, EventMeta } from './EventList';
import { SessionTimelineButton } from '@/components/sessionTimeline/SessionTimelinePanel';

export interface Filters {
  source: string;
  db: string;
  /** Person filter (only on the database map). */
  user: string;
}

interface Props {
  /** The map's center: the person name or (subject = db) the database name. */
  user: string;
  subject: MmSubject;
  onOpenPerson: (user: string) => void;
  payload: Payload | undefined;
  data: MmUserData;
  rangeQuery: string;
  filters: Filters;
  q: string;
  onFilter: (f: Partial<Filters>) => void;
  onPickOp: (sessionId: string, verb: string) => void;
}

function Row({ k, children }: { k: string; children: React.ReactNode }) {
  return (
    <>
      <dt className="text-muted">{k}</dt>
      <dd className="text-foreground break-words">{children}</dd>
    </>
  );
}

function Stat({ label, value, tone = '' }: { label: string; value: React.ReactNode; tone?: string }) {
  return (
    <div className="border-t border-border pt-2">
      <p className="text-xs font-medium text-muted">{label}</p>
      <p className={`text-base font-medium leading-tight tabular-nums ${tone || 'text-foreground'}`}>{value}</p>
    </div>
  );
}

export function DetailPanel({ user: subjectName, subject, payload, data, rangeQuery, filters, q, onFilter, onPickOp, onOpenPerson }: Props) {
  const isDb = subject === 'db';
  // Event lists: user on the person map, subject=db&database on the database map (the person filter goes in base.user).
  const user = isDb ? '' : subjectName;
  const { t } = useI18n();
  const tz = useTimeZone();
  const dt = (iso?: string | null) => (iso ? tz.formatDateTime(iso) : '—');
  const p = data.profile;
  const kind = payload?.t || 'user';

  const title =
    payload?.t === 'session' ? t('mindmap.detail.session') :
    payload?.t === 'op' ? t('mindmap.detail.op') :
    payload?.t === 'query' ? t('mindmap.detail.query') :
    payload?.t === 'source' ? t('mindmap.detail.source') :
    payload?.t === 'database' ? t('mindmap.detail.database') :
    payload?.t === 'object' ? t('mindmap.detail.object') :
    payload?.t === 'violation' ? t('mindmap.detail.violation') :
    payload?.t === 'person' ? t('mindmap.detail.person') :
    payload?.t === 'sessviol' ? t('mindmap.session.violationsNode') :
    payload?.t === 'branch' ? t(`mindmap.branch.${payload.branch}`) : isDb ? t('mindmap.detail.dbRoot') : t('mindmap.detail.user');

  const base: Record<string, string> = isDb ? { subject: 'db', database: subjectName } : {};
  if (filters.user) base.user = filters.user;
  if (filters.source) base.source = filters.source;
  if (filters.db) base.db = filters.db;
  if (q) base.q = q;

  return (
    <aside className="rounded-lg border border-border bg-surface p-4 space-y-3 overflow-y-auto max-h-[700px] fit:max-h-none fit:min-h-0 custom-scrollbar" data-testid="mm-detail" data-detail-kind={kind}>
      <h3 className="text-sm font-medium text-foreground pb-2 border-b border-border">{title}</h3>

      {kind === 'user' && (
        <>
          <p className="text-sm font-medium font-mono break-all">{isDb ? subjectName : mmUserLabel(subjectName, t)}</p>
          <div className="grid grid-cols-3 gap-2">
            <Stat label={t('mindmap.stat.sessions')} value={fmtNum(p.sessions)} />
            <Stat label={t('mindmap.stat.queries')} value={fmtNum(p.queries)} />
            <Stat label={t('mindmap.stat.failed')} value={fmtNum(p.failed)} tone={p.failed ? 'text-warning' : ''} />
            <Stat label={t('mindmap.stat.violations')} value={fmtNum(p.violations)} tone={p.violations ? 'text-danger' : ''} />
            <Stat label={t('mindmap.stat.failedLogins')} value={fmtNum(p.failed_logins)} tone={p.failed_logins ? 'text-danger' : ''} />
            <Stat label={t('mindmap.stat.maxRisk')} value={p.max_risk || '—'} tone={p.max_risk >= 70 ? 'text-danger' : ''} />
          </div>
          <dl className="grid grid-cols-[110px_1fr] gap-x-3 gap-y-1 text-xs">
            <Row k={t('mindmap.stat.firstSeen')}>{dt(p.first_seen)}</Row>
            <Row k={t('mindmap.stat.lastSeen')}>{dt(p.last_seen)}</Row>
            <Row k={t('mindmap.stat.window')}>{dt(data.from)} → {dt(data.to)}</Row>
          </dl>
          {data.sessions_truncated && <p className="text-xs text-warning">{t('mindmap.truncated', { shown: data.sessions.length, total: fmtNum(data.sessions_total) })}</p>}
          {data.detail_since && <p className="text-xs text-info" data-testid="mm-detail-since">{t('mindmap.detailSince', { t: dt(data.detail_since) })}</p>}
          <ClassBars data={data} />
        </>
      )}

      {payload?.t === 'branch' && <p className="text-xs text-muted leading-relaxed">{t(`mindmap.branchHelp.${payload.branch}`)}</p>}

      {payload?.t === 'person' && (
        <>
          <p className="text-sm font-medium font-mono break-all">{mmUserLabel(payload.p.user, t)}</p>
          <div className="grid grid-cols-2 gap-2">
            <Stat label={t('mindmap.stat.sessions')} value={fmtNum(payload.p.sessions)} />
            <Stat label={t('mindmap.stat.queries')} value={fmtNum(payload.p.queries)} />
            <Stat label={t('mindmap.stat.failed')} value={fmtNum(payload.p.failed)} tone={payload.p.failed ? 'text-warning' : ''} />
            <Stat label={t('mindmap.stat.violations')} value={fmtNum(payload.p.violations)} tone={payload.p.violations ? 'text-danger' : ''} />
          </div>
          <dl className="grid grid-cols-[110px_1fr] gap-x-3 gap-y-1 text-xs">
            <Row k={t('mindmap.stat.lastSeen')}>{dt(payload.p.last_seen)}</Row>
          </dl>
          <div className="flex flex-wrap gap-2">
            <button type="button" data-testid="mm-filter-person" onClick={() => onFilter({ user: filters.user === payload.p.user ? '' : payload.p.user })}
              className="inline-flex items-center gap-1 text-xs px-2 h-7 rounded-md border border-border-strong text-foreground hover:bg-surface-2 cursor-pointer">
              <Filter className="w-3 h-3" /> {filters.user === payload.p.user ? t('mindmap.filter.clear') : t('mindmap.person.filter')}
            </button>
            <button type="button" data-testid="mm-open-person" onClick={() => onOpenPerson(payload.p.user)}
              className="inline-flex items-center gap-1 text-xs px-2 h-7 rounded-md border border-border-strong text-foreground hover:bg-surface-2 cursor-pointer">
              {t('mindmap.person.open')}
            </button>
          </div>
        </>
      )}

      {payload?.t === 'session' && (() => {
        const s = payload.s;
        return (
          <>
            <dl className="grid grid-cols-[110px_1fr] gap-x-3 gap-y-1 text-xs">
              <Row k={t('mindmap.session.opened')}>
                {dt(s.opened_at)} <span className="text-xs text-muted">({s.login_seen ? t('mindmap.session.fromLogin') : t('mindmap.session.fromFirstRecord')})</span>
              </Row>
              <Row k={t('mindmap.session.closed')}>
                {s.closed_at ? (
                  <>{dt(s.closed_at)}{s.closed_approx && <span className="text-xs text-info"> ~ {t('mindmap.session.approx')}</span>}</>
                ) : (
                  <span className="text-warning">{t('mindmap.session.noEnd')}</span>
                )}
              </Row>
              <Row k={t('mindmap.session.lastActivity')}>{dt(s.last_activity)}</Row>
              <Row k={t('mindmap.session.duration')}>{s.closed_at ? fmtDuration(s.duration_s, t) : t('mindmap.session.activeFor', { d: fmtDuration(s.duration_s, t) })}</Row>
              <Row k={t('mindmap.session.login')}>
                {s.login_failed ? <span className="text-danger">{t('mindmap.session.loginFailed')}</span> : s.login_seen ? t('mindmap.session.loginSeen') : <span className="text-muted">{t('mindmap.session.noLogin')}</span>}
              </Row>
              <Row k={t('mindmap.session.source')}><span className="font-mono">{[s.client_ip, s.client_host && `(${s.client_host})`].filter(Boolean).join(' ') || '—'}</span></Row>
              <Row k={t('mindmap.session.program')}>{s.program || '—'}</Row>
              <Row k={t('mindmap.session.database')}>{[s.database, s.server_ip && `@ ${s.server_ip}`].filter(Boolean).join(' ') || '—'}</Row>
              <Row k={t('mindmap.stat.queries')}>
                {fmtNum(s.queries)}{s.execs > s.queries ? ` (${t('mindmap.session.execs', { n: fmtNum(s.execs) })})` : ''}
                {s.failed > 0 && <StatusBadge tone="warn" className="ml-2" label={t('mindmap.session.failedN', { n: s.failed })} />}
                {s.violations > 0 && <StatusBadge tone="danger" className="ml-2" label={t('mindmap.session.violationsN', { n: s.violations })} />}
              </Row>
              {s.max_risk > 0 && <Row k={t('mindmap.stat.maxRisk')}>{s.max_risk}</Row>}
              {(s.reported_start || s.reported_end) && (
                <Row k={t('mindmap.session.reported')}>
                  <span className="font-mono">{s.reported_start || '—'} → {s.reported_end || '—'}</span>
                  <span className="block text-xs text-muted">{t('mindmap.session.reportedNote')}</span>
                </Row>
              )}
            </dl>
            <SessionTimelineButton testId="mindmap-session-timeline"
              subject={{ at: s.events_from || s.opened_at, session: s.id, server: s.events_server || s.server_ip, user: s.user || user, client: s.client_ip, program: s.program }} />
            {s.ops.length > 0 && (
              <div className="flex flex-wrap gap-1.5">
                {s.ops.map((op) => (
                  <button key={op.verb} type="button" onClick={() => onPickOp(s.key, op.verb)}
                    className={`px-1.5 py-0.5 rounded-md border text-xs font-medium cursor-pointer ${classStyle(op.class).chip}`}>
                    {op.verb || t('mindmap.noVerb')} ×{fmtNum(op.n)}
                  </button>
                ))}
              </div>
            )}
            {s.queries > 0 && (
              <>
                <h4 className="text-xs font-medium text-foreground pt-1">{t('mindmap.detail.sessionQueries')}</h4>
                <EventList user={user} rangeQuery={rangeQuery} params={{ ...base, ...sessionEventParams(s), kind: 'query' }} />
              </>
            )}
            {s.violations > 0 && (
              <>
                <h4 className="text-xs font-medium text-danger pt-1">{t('mindmap.session.violationsNode')} ({fmtNum(s.violations)})</h4>
                <EventList user={user} rangeQuery={rangeQuery} params={{ ...base, ...sessionEventParams(s), kind: 'violation', order: 'asc' }} />
              </>
            )}
          </>
        );
      })()}

      {payload?.t === 'sessviol' && (
        <EventList user={user} rangeQuery={rangeQuery} params={{ ...base, ...sessionEventParams(payload.s), kind: 'violation', order: 'asc' }} />
      )}

      {payload?.t === 'op' && (
        <>
          <p className="text-xs"><span className={`px-1.5 rounded border text-xs font-medium ${classStyle(payload.op.class).chip}`}>{payload.op.verb}</span> <span className="text-muted">{payload.op.class}</span> <span className="tabular-nums text-muted">×{fmtNum(payload.op.n)}</span></p>
          <EventList user={user} rangeQuery={rangeQuery} params={{ ...base, ...sessionEventParams(payload.s), verb: payload.op.verb, kind: 'query' }} />
        </>
      )}

      {payload?.t === 'query' && (
        <>
          <pre className="font-mono text-xs whitespace-pre-wrap break-all rounded-lg bg-surface-2/60 border border-border p-2.5 max-h-72 overflow-y-auto">{payload.e.sql || payload.e.error || '—'}</pre>
          {payload.e.sql && <CopyButton text={payload.e.sql} />}
          <p className="text-xs text-muted">{tz.formatDateTime(payload.e.time)}</p>
          <EventMeta e={payload.e} />
        </>
      )}

      {payload?.t === 'source' && (
        <>
          <dl className="grid grid-cols-[110px_1fr] gap-x-3 gap-y-1 text-xs">
            <Row k={t('mindmap.session.source')}><span className="font-mono">{payload.src.ip}</span></Row>
            <Row k={t('mindmap.source.host')}>{payload.src.host || '—'}</Row>
            <Row k={t('mindmap.session.program')}>{payload.src.program || '—'}</Row>
            <Row k={t('mindmap.stat.sessions')}>{fmtNum(payload.src.sessions)}</Row>
            <Row k={t('mindmap.stat.queries')}>{fmtNum(payload.src.queries)}</Row>
          </dl>
          <FilterButton active={filters.source === payload.src.ip} label={t('mindmap.filter.bySource')} clearLabel={t('mindmap.filter.clear')}
            onClick={() => onFilter({ source: filters.source === payload.src.ip ? '' : payload.src.ip })} />
        </>
      )}

      {payload?.t === 'database' && (
        <>
          <dl className="grid grid-cols-[110px_1fr] gap-x-3 gap-y-1 text-xs">
            <Row k={t('mindmap.session.database')}><span className="font-mono">{payload.db.name}</span></Row>
            <Row k={t('mindmap.stat.queries')}>{fmtNum(payload.db.queries)}</Row>
          </dl>
          {payload.db.objects.length > 0 && (
            <ul className="text-xs space-y-0.5">
              {payload.db.objects.map((o) => <li key={o.name} className="flex justify-between gap-2"><span className="font-mono truncate">{o.name}</span><span className="text-muted">{fmtNum(o.n)}</span></li>)}
            </ul>
          )}
          <FilterButton active={filters.db === payload.db.name} label={t('mindmap.filter.byDb')} clearLabel={t('mindmap.filter.clear')}
            onClick={() => onFilter({ db: filters.db === payload.db.name ? '' : payload.db.name })} />
        </>
      )}

      {payload?.t === 'object' && (
        <dl className="grid grid-cols-[110px_1fr] gap-x-3 gap-y-1 text-xs">
          <Row k={t('mindmap.detail.object')}><span className="font-mono">{payload.obj.name}</span></Row>
          <Row k={t('mindmap.session.database')}>{payload.db.name}</Row>
          <Row k={t('mindmap.stat.queries')}>{fmtNum(payload.obj.n)}</Row>
        </dl>
      )}

      {payload?.t === 'violation' && (
        <>
          <dl className="grid grid-cols-[110px_1fr] gap-x-3 gap-y-1 text-xs">
            <Row k={t('mindmap.violation.rule')}>{payload.v.label}</Row>
            <Row k={t('mindmap.violation.kind')}>{payload.v.kind === 'POLICY_VIOLATION' ? t('mindmap.violation.policy') : t('mindmap.violation.exception')}</Row>
            {payload.v.policy && <Row k={t('mindmap.event.policy')}>{payload.v.policy}</Row>}
            <Row k={t('mindmap.stat.count')}>{fmtNum(payload.v.n)}</Row>
            <Row k={t('mindmap.violation.lastAt')}>{dt(payload.v.last_at)}</Row>
          </dl>
          <EventList user={user} rangeQuery={rangeQuery} params={{ ...base, kind: 'violation', rule: payload.v.label, order: 'desc' }} />
        </>
      )}
    </aside>
  );
}

function FilterButton({ active, label, clearLabel, onClick }: { active: boolean; label: string; clearLabel: string; onClick: () => void }) {
  return (
    <button type="button" onClick={onClick} data-testid="mm-filter-btn"
      className={`inline-flex items-center gap-1.5 px-2.5 h-7 rounded-md border text-xs font-medium cursor-pointer ${active ? 'border-primary text-foreground bg-surface-2' : 'border-border-strong text-foreground hover:bg-surface-2'}`}>
      <Filter className="w-3 h-3" />{active ? clearLabel : label}
    </button>
  );
}

// Distribution of operation classes in the shown sessions: shows what kind of work the person did at a glance.
function ClassBars({ data }: { data: MmUserData }) {
  const { t } = useI18n();
  const totals = new Map<string, number>();
  for (const s of data.sessions) for (const op of s.ops) totals.set(op.class, (totals.get(op.class) || 0) + op.n);
  const rows = Array.from(totals.entries()).sort((a, b) => b[1] - a[1]);
  const sum = rows.reduce((n, [, v]) => n + v, 0);
  if (sum === 0) return null;
  return (
    <div className="space-y-1.5" data-testid="mm-class-bars">
      <h4 className="text-xs font-medium text-foreground">{t('mindmap.classBars')}</h4>
      {rows.map(([cls, n]) => (
        <div key={cls} className="flex items-center gap-2 text-xs">
          <span className="w-16 text-muted font-medium">{cls}</span>
          <div className="flex-1 h-2 rounded-sm bg-surface-2 overflow-hidden"><div className={`h-full ${classStyle(cls).bar}`} style={{ width: `${Math.max(2, (n / sum) * 100)}%` }} /></div>
          <span className="w-12 text-right font-mono tabular-nums text-foreground">{fmtNum(n)}</span>
        </div>
      ))}
    </div>
  );
}
