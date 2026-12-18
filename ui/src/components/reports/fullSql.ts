// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// "Only full SQL" view toggle of the report run screen: one server-side condition, never a client-side page filter.
// While on, every run (rows, count, paging, sort, export) carries the stored not-empty filter on sql_query that the default reports use.
import { NOT_EMPTY_DEFAULT, NOT_EMPTY_PATTERNS } from './filterText';

export const FULL_SQL_URL_KEY = 'fsql';

type Param = { key: string; value: string };

/** free: the toggle controls the condition; locked: the report itself already has sql_query not-empty (the toggle shows on, the chip removes it);
 *  hidden: the report has a different sql_query filter, so a second one would contradict it. */
export function fullSqlState(params: Param[]): 'free' | 'locked' | 'hidden' {
  const own = params.find((p) => p.key.trim().toLowerCase() === 'sql_query' && p.value.trim() !== '');
  if (!own) return 'free';
  return NOT_EMPTY_PATTERNS.includes(own.value.trim()) ? 'locked' : 'hidden';
}

/** Whether a run must add the sql_query not-empty filter: toggle on, a non-summary report that has the column, and no sql_query filter of its own. */
export function fullSqlApplies(on: boolean, summary: string | undefined, columns: string[], paramsObj: Record<string, unknown>): boolean {
  if (!on || summary) return false;
  if (!columns.some((c) => c.replace(/[\s_]/g, '').toLowerCase() === 'sqlquery')) return false;
  return !Object.keys(paramsObj).some((k) => k.trim().toLowerCase() === 'sql_query');
}

export const FULL_SQL_FILTER_VALUE = NOT_EMPTY_DEFAULT;

export function readFullSqlUrl(): boolean {
  return typeof window !== 'undefined' && new URLSearchParams(window.location.search).get(FULL_SQL_URL_KEY) === '1';
}

export function writeFullSqlUrl(on: boolean): void {
  if (typeof window === 'undefined') return;
  const u = new URL(window.location.href);
  if (on) u.searchParams.set(FULL_SQL_URL_KEY, '1'); else u.searchParams.delete(FULL_SQL_URL_KEY);
  window.history.replaceState(window.history.state, '', u);
}

/** URL keys of the open report (replaceState, no history entry): a reload reopens the same report with its range (rr, plus rf / rt ISO instants for a custom range)
 *  and, for a deep link, its filters (rp / rv / merge / group_by); with `fsql` it also keeps the toggle. */
export const REPORT_URL_KEY = 'report';
export const RANGE_URL_KEY = 'rr';

export interface ReportUrlState {
  name: string;
  range?: string;
  from?: string;
  to?: string;
  link?: { params: { key: string; value: string }[]; merge: boolean; group_by?: string };
}

const OWNED_KEYS = [REPORT_URL_KEY, RANGE_URL_KEY, 'rf', 'rt', 'rp', 'rv', 'merge', 'group_by'];

export function readReportUrl(): { name: string | null; tab: string | null; open: boolean; range: string | null; from: string | null; to: string | null; link: ReportUrlState['link'] | null } {
  if (typeof window === 'undefined') return { name: null, tab: null, open: false, range: null, from: null, to: null, link: null };
  const q = new URLSearchParams(window.location.search);
  const keys = q.getAll('rp');
  const vals = q.getAll('rv');
  const params = keys.map((k, i) => ({ key: k, value: vals[i] ?? '' })).filter((x) => x.key && x.value);
  const merge = q.get('merge') === '1';
  const group_by = q.get('group_by') || undefined;
  return {
    name: q.get(REPORT_URL_KEY), tab: q.get('tab'), open: q.has('open'),
    range: q.get(RANGE_URL_KEY), from: q.get('rf'), to: q.get('rt'),
    link: params.length > 0 || merge || group_by ? { params, merge, group_by } : null,
  };
}

/** Writes (or, with null, removes) the open report and its range / link filters; other parameters (tab, fsql ...) stay. */
export function writeReportUrl(state: ReportUrlState | null): void {
  if (typeof window === 'undefined') return;
  const u = new URL(window.location.href);
  for (const k of OWNED_KEYS) u.searchParams.delete(k);
  if (state) {
    u.searchParams.set(REPORT_URL_KEY, state.name);
    if (state.range) u.searchParams.set(RANGE_URL_KEY, state.range);
    if (state.range === 'custom' && state.from && state.to) { u.searchParams.set('rf', state.from); u.searchParams.set('rt', state.to); }
    if (state.link) {
      state.link.params.forEach((p) => { u.searchParams.append('rp', p.key); u.searchParams.append('rv', p.value); });
      if (state.link.merge) u.searchParams.set('merge', '1');
      if (state.link.group_by) u.searchParams.set('group_by', state.link.group_by);
    }
  }
  if (u.href !== window.location.href) window.history.replaceState(window.history.state, '', u);
}
