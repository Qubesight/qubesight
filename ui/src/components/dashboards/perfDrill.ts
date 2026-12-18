// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Dashboards -> Performance: dashboard item -> ready-made report (name + filter + time window). Same path as the right-click menu of the
// Access and Activity dashboard (InventoryActions.tsx): report names are catalog keys, filter values are written with the report's operator prefixes.
//
// All numbers on the dashboard are SQL executions (dash_facts_hourly, request_type DB_SQL | DB_ACCESS): the target report is
// "SQL Activity (All)" (its saved filter uses the same request types). Definitions match the dashboard summary exactly:
//  - response-time buckets: toFloat64OrZero(response_time), lower edge inclusive, upper edge exclusive, measured 1 ms ... 2e9 ms (dash_rollup.go b1..b6);
//  - day x hour: weekday (1 = Monday) and hour in the display time zone (local_dow_hour);
//  - command: upper-cased verb (analytics_dashboards.go perfVerbKey; SELECT and select are one row); the report filter is a
//    case-insensitive exact match (lib/verbFilter.ts). "Other" is the empty verb (no report filter can be built).

import { REP, type ReportTarget } from '@/components/dashboards/InventoryActions';
import { verbParam } from '@/lib/verbFilter';

/** Valid range of a response-time measurement (the dashboard's "ok" condition: 1 <= ms <= 2e9). */
const RT_MIN = 1;
const RT_MAX_EXCL = 2000000001;
/** Bucket edges (ms): < 10, 10-100, 100-1000, 1-10 s, 10-60 s, > 1 min. */
const RT_EDGES = [RT_MIN, 10, 100, 1000, 10000, 60000, RT_MAX_EXCL] as const;

const sql = (params: ReportTarget['params'] = []): ReportTarget => ({ name: REP.sql, params });
const eq = (key: string, v: string) => ({ key, value: `=${v}` });

/** Empty-value placeholders of the dashboard server ("Other" = empty verb): no filter is built for them. */
const PLACEHOLDERS = new Set(['', 'Diğer', '(yok)', 'Bilinmeyen', '(bilinmeyen)', '?']);
export const perfActionable = (v: string | null | undefined) => !!v && !PLACEHOLDERS.has(v.trim());

/** Command distribution row. */
export function verbReport(verb: string): ReportTarget | undefined {
  return perfActionable(verb) ? sql([verbParam(verb)]) : undefined;
}

/** Activity dictionary row (user x command). */
export function userVerbReport(user: string, verb: string): ReportTarget | undefined {
  if (!perfActionable(user) || !perfActionable(verb)) return undefined;
  return sql([eq('db_user', user), verbParam(verb)]);
}

/** Response-time range filter: [lo, hi) ms. */
function rtRange(lo: number, hi: number = RT_MAX_EXCL): ReportTarget {
  return sql([{ key: 'response_time', value: `range:${lo}..${hi}` }]);
}

/** The i-th bucket of the response-time distribution (0..5). */
export function rtBucketReport(i: number): ReportTarget | undefined {
  if (!Number.isInteger(i) || i < 0 || i >= RT_EDGES.length - 1) return undefined;
  return rtRange(RT_EDGES[i], RT_EDGES[i + 1]);
}

/** All queries with a measured response time. */
export const rtMeasuredReport = (): ReportTarget => rtRange(RT_MIN);

/** Queries lasting at least ms (P95 / P99 / slowest card). The value is rounded down so a query exactly at the threshold stays listed. */
export function rtAtLeastReport(ms: number | undefined): ReportTarget | undefined {
  if (ms === undefined || !Number.isFinite(ms) || ms < RT_MIN) return undefined;
  return rtRange(Math.max(RT_MIN, Math.floor(ms)));
}

/** Day x hour cell (day 1 = Monday ... 7, hour 0-23; in the display time zone). */
export function heatReport(dow: number, hour: number): ReportTarget | undefined {
  if (!Number.isInteger(dow) || dow < 1 || dow > 7 || !Number.isInteger(hour) || hour < 0 || hour > 23) return undefined;
  return sql([eq('local_dow_hour', `${dow}:${hour}`)]);
}

/** Failed executions of the hourly stream (the dashboard's error line: succeeded is false). */
export const failedSqlReport = (): ReportTarget => ({ name: REP.failedSql, params: [] });

/** An hour's "YYYY-MM-DD HH:00" (UTC) bucket -> report window [bucket, bucket + step), clipped to the dashboard's window. */
export function bucketWindow(stamp: string, stepMs: number, win?: { from?: string; to?: string }): { from: string; to: string } | undefined {
  const m = /^(\d{4}-\d{2}-\d{2})[ T](\d{2}:\d{2})(:\d{2})?$/.exec(stamp.trim());
  const start = m ? Date.parse(`${m[1]}T${m[2]}${m[3] || ':00'}Z`) : NaN;
  if (!Number.isFinite(start) || !(stepMs > 0)) return undefined;
  let lo = start;
  let hi = start + stepMs;
  const wf = win?.from ? Date.parse(win.from) : NaN;
  const wt = win?.to ? Date.parse(win.to) : NaN;
  if (Number.isFinite(wf) && wf > lo) lo = wf;
  if (Number.isFinite(wt) && wt < hi) hi = wt;
  if (hi <= lo) return undefined;
  return { from: new Date(lo).toISOString(), to: new Date(hi).toISOString() };
}

/** Slowest-query row: the event's second (the report includes both ends and rounds to the second) plus user/database/session filters. */
export function slowQueryDrill(q: { time?: string; user?: string; db?: string; session_id?: string }): { report: ReportTarget; from: string; to: string } | undefined {
  const m = /^(\d{4}-\d{2}-\d{2})[ T](\d{2}:\d{2}:\d{2})/.exec((q.time || '').trim());
  const at = m ? Date.parse(`${m[1]}T${m[2]}Z`) : NaN;
  if (!Number.isFinite(at)) return undefined;
  const params: ReportTarget['params'] = [];
  if (perfActionable(q.user)) params.push(eq('db_user', q.user!));
  if (perfActionable(q.db)) params.push(eq('db_name', q.db!));
  if (perfActionable(q.session_id)) params.push(eq('session_id', q.session_id!));
  const from = new Date(Math.floor(at / 1000) * 1000);
  return { report: sql(params), from: from.toISOString(), to: new Date(from.getTime() + 1000).toISOString() };
}

/** All events of one session (within the dashboard's window). */
export function sessionReport(sessionId?: string): ReportTarget | undefined {
  return perfActionable(sessionId) ? { name: REP.sessionTimeline, params: [eq('session_id', sessionId!)] } : undefined;
}
