// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Dashboards -> Slow queries: the slowest SQL patterns from slow-operation logs and PostgreSQL duration lines
// (GET /api/v1/analytics/slow-queries). Patterns carry no literal values. Top-N, the page itself does not scroll.

import React, { useEffect, useMemo, useState, useRef } from 'react';
import { useModalFocus } from '@/components/ui/useModalFocus';
import Link from 'next/link';
import { ArrowDown, ArrowUp, ArrowUpDown, ChevronRight, X } from 'lucide-react';
import { Card } from '@/components/ui/Card';
import EmptyState from '@/components/ui/EmptyState';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import StatusBadge from '@/components/ui/StatusBadge';
import Toolbar from '@/components/ui/Toolbar';
import { Skeleton } from '@/components/ui/Skeleton';
import { useI18n } from '@/i18n';
import InfoHint from '@/components/ui/InfoHint';
import { fmtFixed, fmtNum } from '@/lib/format';
import { fmtDashTime, type DashRangeState } from '@/components/dashboards/shared';

interface Group {
  kind: string;
  pattern: string;
  count: number;
  avg_ms: number;
  p95_ms: number;
  max_ms: number;
  rows_examined_avg: number;
  server: string;
  db_user: string;
  db_name: string;
  last_seen: string;
}

const KINDS = ['', 'pg_duration', 'mysql_slow', 'mongo_slow'];

function ms(v: number): string {
  if (!isFinite(v) || v < 0) return '—';
  if (v >= 1000) return `${fmtFixed(v / 1000, v >= 10000 ? 0 : 1)} s`;
  return `${fmtFixed(v, v >= 100 ? 0 : 1)} ms`;
}

type SortKey = 'pattern' | 'kind' | 'count' | 'avg_ms' | 'p95_ms' | 'max_ms' | 'rows_examined_avg' | 'db_name' | 'db_user' | 'last_seen';
const MIN_MS = [0, 100, 500, 1000, 5000];

function cmp(a: Group, b: Group, key: SortKey): number {
  const x = a[key];
  const y = b[key];
  if (typeof x === 'number' && typeof y === 'number') return x - y;
  return String(x ?? '').localeCompare(String(y ?? ''));
}

export default function SlowQueries({ range }: { range: DashRangeState }) {
  const { t } = useI18n();
  const [kind, setKind] = useState('');
  const [dbName, setDbName] = useState('');
  const [dbUser, setDbUser] = useState('');
  const [minMs, setMinMs] = useState(0);
  const [sort, setSort] = useState<{ key: SortKey; dir: 'asc' | 'desc' }>({ key: 'max_ms', dir: 'desc' });
  const [detail, setDetail] = useState<Group | null>(null);
  const [groups, setGroups] = useState<Group[] | null>(null);
  const [dbOpts, setDbOpts] = useState<string[]>([]);
  const [userOpts, setUserOpts] = useState<string[]>([]);
  const [err, setErr] = useState<string | null>(null);
  const rangeQuery = range.query;

  useEffect(() => {
    let alive = true;
    setGroups(null);
    const q = new URLSearchParams(rangeQuery.replace(/^&/, ''));
    q.set('limit', '100');
    if (kind) q.set('kind', kind);
    // Database/user filters run on the server over the measurement rows: one sample value per pattern would hide other users or
    // databases running the same pattern. The duration threshold depends on the pattern's maximum, so it stays client-side.
    if (dbName) q.set('db_name', dbName);
    if (dbUser) q.set('db_user', dbUser);
    fetch(`/api/v1/analytics/slow-queries?${q.toString()}`, { cache: 'no-store' })
      .then(async (res) => {
        const body = await res.json().catch(() => ({}));
        if (!res.ok) throw new Error((body && body.error) || `HTTP ${res.status}`);
        if (alive) {
          setGroups((body.groups as Group[]) ?? []);
          setDbOpts((body.databases as string[]) ?? []);
          setUserOpts((body.users as string[]) ?? []);
          setErr(null);
        }
      })
      .catch((e) => alive && setErr(e instanceof Error ? e.message : String(e)));
    return () => {
      alive = false;
    };
  }, [rangeQuery, kind, dbName, dbUser, range.nonce]);

  // Options come from the server (per window and kind, unfiltered); the selected value stays listed when the window changes.
  const dbs = useMemo(() => Array.from(new Set([...dbOpts, ...(dbName ? [dbName] : [])])).sort(), [dbOpts, dbName]);
  const users = useMemo(() => Array.from(new Set([...userOpts, ...(dbUser ? [dbUser] : [])])).sort(), [userOpts, dbUser]);
  const rows = useMemo(() => {
    const list = (groups ?? []).filter((g) => g.max_ms >= minMs);
    const sign = sort.dir === 'asc' ? 1 : -1;
    return [...list].sort((a, b) => sign * cmp(a, b, sort.key));
  }, [groups, dbName, dbUser, minMs, sort]);

const dialogRef = useRef<HTMLDivElement>(null);
useModalFocus(dialogRef, !!detail, () => setDetail(null));
  const toggleSort = (key: SortKey) =>
    setSort((s) => (s.key === key ? { key, dir: s.dir === 'desc' ? 'asc' : 'desc' } : { key, dir: key === 'pattern' || key === 'kind' || key === 'db_name' || key === 'db_user' ? 'asc' : 'desc' }));

  const th = (key: SortKey, label: string, align: 'left' | 'right', extra = '') => (
    <th
      className={`${align === 'right' ? 'text-right' : 'text-left'} px-2 py-2 font-medium whitespace-nowrap ${extra}`}
      aria-sort={sort.key === key ? (sort.dir === 'asc' ? 'ascending' : 'descending') : 'none'}
    >
      <button
        type="button"
        onClick={() => toggleSort(key)}
        className={`inline-flex items-center gap-1 hover:text-foreground ${sort.key === key ? 'text-foreground' : ''}`}
        data-testid={`slow-sort-${key}`}
      >
        {label}
        {sort.key === key ? sort.dir === 'asc' ? <ArrowUp className="w-3 h-3" /> : <ArrowDown className="w-3 h-3" /> : <ArrowUpDown className="w-3 h-3 opacity-40" />}
      </button>
    </th>
  );

  const selectCls = 'h-8 rounded-md border border-border-strong bg-background px-2 text-sm text-foreground';

  return (
    <div className="flex flex-col gap-3 min-h-0 fit:flex-1" data-testid="slow-queries">
      <Toolbar
        testId="slow-filters"
        segmented={
          <SegmentedFilter
            label={t('slowlogs.dash.title')}
            value={kind || 'all'}
            onChange={(k) => setKind(k === 'all' ? '' : k)}
            testId="slow-kinds"
            options={KINDS.map((k) => ({ id: k || 'all', label: k ? t(`slowlogs.dash.kindShort.${k}`) : t('slowlogs.dash.allKinds'), testId: `slow-kind-${k || 'all'}` }))}
          />
        }
        filters={
          <>
            <label className="flex items-center gap-1.5 text-sm text-muted">
              {t('slowlogs.dash.filterDb')}
              <select value={dbName} onChange={(e) => setDbName(e.target.value)} className={selectCls} data-testid="slow-filter-db">
                <option value="">{t('slowlogs.dash.any')}</option>
                {dbs.map((d) => (
                  <option key={d} value={d}>{d}</option>
                ))}
              </select>
            </label>
            <label className="flex items-center gap-1.5 text-sm text-muted">
              {t('slowlogs.dash.filterUser')}
              <select value={dbUser} onChange={(e) => setDbUser(e.target.value)} className={selectCls} data-testid="slow-filter-user">
                <option value="">{t('slowlogs.dash.any')}</option>
                {users.map((u) => (
                  <option key={u} value={u}>{u}</option>
                ))}
              </select>
            </label>
            <label className="flex items-center gap-1.5 text-sm text-muted">
              {t('slowlogs.dash.filterMin')}
              <select value={minMs} onChange={(e) => setMinMs(Number(e.target.value))} className={selectCls} data-testid="slow-filter-min">
                {MIN_MS.map((m) => (
                  <option key={m} value={m}>{m === 0 ? t('slowlogs.dash.any') : `≥ ${ms(m)}`}</option>
                ))}
              </select>
            </label>
            <InfoHint text={`${t('slowlogs.dash.intro')} ${t('slowlogs.dash.introInfo')}`} label={t('slowlogs.dash.title')} guide="using/dashboards/" />
          </>
        }
        actions={groups !== null ? <span className="text-xs tabular-nums text-muted" data-testid="slow-count">{t('slowlogs.dash.shown', { n: fmtNum(rows.length), total: fmtNum(groups.length) })}</span> : undefined}
      />
      <Card className="p-0 overflow-hidden min-h-0 fit:flex-1 flex flex-col">
        {err ? (
          <div className="p-4 text-xs text-danger">{err}</div>
        ) : groups === null ? (
          <div className="p-4 space-y-2">
            <Skeleton className="h-6 w-full" />
            <Skeleton className="h-6 w-full" />
            <Skeleton className="h-6 w-2/3" />
          </div>
        ) : groups.length === 0 && !dbName && !dbUser ? (
          <EmptyState
            title={t('slowlogs.dash.empty')}
            description={t('slowlogs.dash.emptyHint')}
            action={<Link href="/stream-sources?tab=slowlogs" className="text-sm text-primary hover:underline">{t('slowlogs.dash.openSettings')}</Link>}
          />
        ) : rows.length === 0 ? (
          <div data-testid="slow-no-match"><EmptyState size="sm" title={t('slowlogs.dash.noMatch')} /></div>
        ) : (
          <div className="overflow-auto custom-scrollbar min-h-0 flex-1">
            <table className="w-full text-sm">
              <thead className="border-b border-border text-muted sticky top-0 bg-surface z-10">
                <tr>
                  {th('pattern', t('slowlogs.dash.colPattern'), 'left', 'px-3 min-w-[14rem]')}
                  {th('kind', t('slowlogs.dash.colKind'), 'left')}
                  {th('count', t('slowlogs.dash.colCount'), 'right')}
                  {th('avg_ms', t('slowlogs.dash.colAvg'), 'right')}
                  {th('p95_ms', t('slowlogs.dash.colP95'), 'right')}
                  {th('max_ms', t('slowlogs.dash.colMax'), 'right')}
                  {th('rows_examined_avg', t('slowlogs.dash.colExamined'), 'right')}
                  {th('db_name', t('slowlogs.dash.colDb'), 'left')}
                  {th('db_user', t('slowlogs.dash.colUser'), 'left')}
                  {th('last_seen', t('slowlogs.dash.colLast'), 'left', 'px-3')}
                  <th className="w-8" aria-hidden="true" />
                </tr>
              </thead>
              <tbody>
                {rows.map((g, i) => (
                  <tr
                    key={`${g.kind}-${i}-${g.pattern.slice(0, 40)}`}
                    className="group border-b border-border align-top cursor-pointer hover:bg-surface-2"
                    data-testid="slow-row"
                    tabIndex={0}
                    onClick={() => setDetail(g)}
                    onKeyDown={(e) => (e.key === 'Enter' || e.key === ' ') && setDetail(g)}
                  >
                    <td className="px-3 py-2 font-mono text-foreground min-w-[14rem] max-w-[30rem]">
                      <div className="line-clamp-2 break-all" title={g.pattern}>
                        {g.pattern}
                      </div>
                    </td>
                    <td className="px-2 py-2 max-w-[11rem]"><StatusBadge tone="neutral" dot={false} label={t(`slowlogs.kinds.${g.kind}`)} /></td>
                    <td className="px-2 py-2 text-right tabular-nums whitespace-nowrap">{fmtNum(g.count)}</td>
                    <td className="px-2 py-2 text-right tabular-nums whitespace-nowrap">{ms(g.avg_ms)}</td>
                    <td className="px-2 py-2 text-right tabular-nums whitespace-nowrap">{ms(g.p95_ms)}</td>
                    <td className="px-2 py-2 text-right tabular-nums whitespace-nowrap font-semibold text-foreground">{ms(g.max_ms)}</td>
                    <td className="px-2 py-2 text-right tabular-nums whitespace-nowrap">{g.rows_examined_avg > 0 ? fmtNum(Math.round(g.rows_examined_avg)) : '—'}</td>
                    <td className="px-2 py-2 text-muted whitespace-nowrap">{g.db_name || '—'}</td>
                    <td className="px-2 py-2 text-muted whitespace-nowrap">{g.db_user || '—'}</td>
                    <td className="px-3 py-2 text-muted whitespace-nowrap tabular-nums">{fmtDashTime(g.last_seen)}</td>
                    <td className="w-8 pr-3 py-2 text-right" aria-hidden="true"><ChevronRight className="inline h-4 w-4 text-muted group-hover:text-primary" /></td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </Card>
      {detail && (
        <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/60 p-4" role="dialog" aria-modal="true" aria-label={t('slowlogs.dash.detailTitle')} onClick={() => setDetail(null)} data-testid="slow-detail">
          <div ref={dialogRef} tabIndex={-1} className="bg-surface border border-border rounded-lg w-full max-w-3xl max-h-[85vh] flex flex-col outline-none" onClick={(e) => e.stopPropagation()}>
            <div className="flex items-center justify-between gap-3 px-4 py-3 border-b border-border">
              <h3 className="flex items-center gap-1 text-sm font-medium text-foreground">{t('slowlogs.dash.detailTitle')}<InfoHint text={t('slowlogs.dash.detailNote')} /></h3>
              <button type="button" onClick={() => setDetail(null)} aria-label={t('slowlogs.dash.close')} className="text-muted hover:text-foreground" data-testid="slow-detail-close">
                <X className="w-4 h-4" />
              </button>
            </div>
            <div className="p-4 overflow-y-auto custom-scrollbar space-y-3">
              <pre className="font-mono text-xs text-foreground whitespace-pre-wrap break-all bg-surface-2 rounded-md p-3" data-testid="slow-detail-pattern">{detail.pattern}</pre>
              <dl className="grid grid-cols-2 sm:grid-cols-4 gap-x-4 gap-y-2 text-sm">
                {([
                  ['colKind', t(`slowlogs.kinds.${detail.kind}`)],
                  ['colCount', fmtNum(detail.count)],
                  ['colAvg', ms(detail.avg_ms)],
                  ['colP95', ms(detail.p95_ms)],
                  ['colMax', ms(detail.max_ms)],
                  ['colExamined', detail.rows_examined_avg > 0 ? fmtNum(Math.round(detail.rows_examined_avg)) : '—'],
                  ['colServer', detail.server || '—'],
                  ['colDb', detail.db_name || '—'],
                  ['colUser', detail.db_user || '—'],
                  ['colLast', fmtDashTime(detail.last_seen)],
                ] as [string, string][]).map(([k, v]) => (
                  <div key={k}>
                    <dt className="text-xs text-muted">{t(`slowlogs.dash.${k}`)}</dt>
                    <dd className="text-foreground tabular-nums break-words">{v}</dd>
                  </div>
                ))}
              </dl>
            </div>
          </div>
        </div>
      )}
    </div>
  );
}
