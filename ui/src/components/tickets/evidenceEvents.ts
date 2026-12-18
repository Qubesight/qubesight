// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Ticket evidence: matches the stored rows (a short snapshot) with the REAL events of activity search.
// Events come from the SAME endpoint as activity search (POST /api/v1/guardium/reports/execute, built-in activity summary report), so the
// same role/capability check and statement display apply; there is no new masking rule here. A stored row is matched by time + account;
// a row without a match stays as stored.
import type { EvidenceRow } from './types';
import { eventTimeISO } from './reportRows';

export const ACTIVITY_REPORT = 'Tüm Aktivite (Özet)';
/** Allowed gap between stored time and event time (the report has second resolution, the stored value may carry milliseconds). */
export const MATCH_MS = 2000;
export const WINDOW_PAD_MS = 5000;
export const MAX_USERS = 6;
export const AGG_LOOKBACK_MS = 6 * 3_600_000;

export type EvKind = 'event' | 'snapshot' | 'summary';

export interface EvRow {
  key: string;
  /** event: from activity search; snapshot: stored detail only; summary: one-line summary of a manually opened ticket (no linked events). */
  kind: EvKind;
  time: string; // ISO or ''
  dbUser: string;
  osUser: string;
  program: string;
  clientIp: string;
  clientHost: string;
  server: string;
  database: string;
  object: string;
  verb: string;
  /** true succeeded, false failed, null unknown. */
  ok: boolean | null;
  error: string;
  rows: number | null;
  sql: string;
  source: string;
}

const str = (r: Record<string, unknown>, ...keys: string[]): string => {
  for (const k of keys) if (r[k] != null && String(r[k]).trim() !== '') return String(r[k]).trim();
  return '';
};

export interface Aggregate { count: number; verbs: string[]; from: number | null }

/** Group row of an automation ("9 x INSERT 7, DELETE 1 in db HXE", source "report:automation:<rule>|from=..."): not one event but the summary of an event window. */
export function parseAggregate(e: EvidenceRow): Aggregate | null {
  if (!(e.source || '').includes('automation')) return null; // "report:automation:<rule>[|from=...]" (SanitizeSuppliedRows) or plain "automation"
  const m = /^(\d+) × ([^·]*)/.exec(e.statement || '');
  if (!m) return null;
  const f = /\|from=([^|]+)/.exec(e.source || '');
  const from = f ? Date.parse(f[1]) : NaN;
  const verbs = [...new Set((m[2].match(/[A-Za-z_][A-Za-z_ ]*?(?= \d)/g) || []).map((v) => v.trim().toLowerCase()))];
  return { count: Math.min(Number(m[1]), 500), verbs, from: Number.isFinite(from) ? from : null };
}

/** One-line summary of a ticket opened by hand or from a report row: it carries no detail fields. */
export function isSummaryOnly(e: EvidenceRow): boolean {
  const generic = !e.verb || e.verb === 'ACTIVITY' || e.verb === 'ALERT';
  return generic && !e.object && !e.server && !e.client_ip && !e.os_user;
}

/** Operation code of an event row built from alert evidence without SQL (server: persontickets.VerbLoginFailed). */
export const VERB_LOGIN_FAILED = 'LOGIN_FAILED';

/** Whether the row is an SQL-less event built from alert evidence (its number is an attempt/event count, not affected rows). */
export function isAlertEvidenceOnly(r: { source: string; sql: string; verb: string }): boolean {
  return r.source.startsWith('alert:') && !r.sql.trim() && r.verb !== '' && r.verb !== 'ALERT';
}

export function storedToRow(e: EvidenceRow, i: number): EvRow {
  return {
    key: `s${e.id ?? i}`,
    kind: isSummaryOnly(e) ? 'summary' : 'snapshot',
    time: e.time && Number.isFinite(Date.parse(e.time)) && Date.parse(e.time) > Date.parse('2000-01-01') ? e.time : '',
    dbUser: e.db_user || '', osUser: e.os_user || '', program: '', clientIp: e.client_ip || '', clientHost: '', server: e.server || '', database: '',
    object: e.object || '', verb: e.verb || '', ok: null, error: '', rows: typeof e.rows === 'number' && e.rows > 0 ? e.rows : null, sql: e.statement || '', source: e.source || '',
  };
}

export function resultToRow(r: Record<string, unknown>, zone: string, key: string): EvRow {
  const ok = str(r, 'Succeeded').toLowerCase();
  const rows = Number(str(r, 'Records Affected', 'Rows Affected', 'Row Count', 'Rows', 'Records'));
  return {
    key, kind: 'event',
    time: eventTimeISO(str(r, 'SQL Timestamp', 'Timestamp', 'Time'), zone),
    dbUser: str(r, 'DB User Name', 'db_user'),
    osUser: str(r, 'OS User', 'OS User Name', 'os_user'),
    program: str(r, 'Source Program', 'Program', 'Application', 'source_program'),
    clientIp: str(r, 'Client IP', 'client_ip'),
    clientHost: str(r, 'Client Host Name', 'Client Hostname', 'client_hostname'),
    server: str(r, 'Server Host Name', 'Server IP', 'server_ip'),
    database: str(r, 'Database Name', 'db_name'),
    object: str(r, 'Object Name', 'object_name'),
    verb: str(r, 'SQL Verb', 'sql_verb'),
    ok: ['true', '1', 'success', 'succeeded'].includes(ok) ? true : ['false', '0', 'failed', 'fail'].includes(ok) ? false : null,
    error: str(r, 'Error', 'Error Message', 'Exception Description', 'Error Code'),
    rows: Number.isFinite(rows) && rows >= 0 && str(r, 'Records Affected', 'Rows Affected', 'Row Count', 'Rows', 'Records') !== '' ? rows : null,
    sql: str(r, 'Full Sql', 'full_sql'),
    source: 'activity',
  };
}

const norm = (s: string) => s.replace(/\s+/g, ' ').trim().toLowerCase();

/** Queries needed for the stored rows: one window per account (earliest to latest time, +/-5 s). */
export function evidenceWindows(stored: EvidenceRow[]): Array<{ user: string; from: string; to: string }> {
  const by = new Map<string, number[]>();
  for (const e of stored) {
    const ms = Date.parse(e.time);
    if (!e.db_user || !Number.isFinite(ms) || ms < Date.parse('2000-01-01') || isSummaryOnly(e)) continue;
    const agg = parseAggregate(e);
    // Group row: window = [first event, last event]; when the first event is unknown (older tickets) 6 hours back from the last.
    by.set(e.db_user, [...(by.get(e.db_user) ?? []), ms, ...(agg ? [agg.from ?? ms - AGG_LOOKBACK_MS] : [])]);
  }
  return [...by.entries()].slice(0, MAX_USERS).map(([user, ms]) => ({
    user, from: new Date(Math.min(...ms) - WINDOW_PAD_MS).toISOString(), to: new Date(Math.max(...ms) + WINDOW_PAD_MS).toISOString(),
  }));
}

/** Matches a stored row with one of the results (time +/-2 s, same account; verb, object, client and statement start add score). */
export function matchEvents(stored: EvidenceRow[], results: Record<string, unknown>[], zone: string): EvRow[] {
  const ev = results.map((r, i) => resultToRow(r, zone, `e${i}`));
  const used = new Set<string>();
  return stored.flatMap((s, i): EvRow[] => {
    const base = storedToRow(s, i);
    const ms = Date.parse(base.time);
    if (!base.time || base.kind === 'summary') return [base];
    const agg = parseAggregate(s);
    if (agg) {
      // Summary row -> the real events in the window (same account + object + verb), the newest `count`; without any the stored summary stays.
      const from = (agg.from ?? ms - AGG_LOOKBACK_MS) - MATCH_MS;
      const hit = ev.filter((c) => !used.has(c.key) && c.time && c.dbUser.toLowerCase() === base.dbUser.toLowerCase()
        && Date.parse(c.time) >= from && Date.parse(c.time) <= ms + MATCH_MS
        && (!base.object || !c.object || norm(c.object) === norm(base.object))
        && (agg.verbs.length === 0 || agg.verbs.includes(c.verb.toLowerCase())));
      const pick = hit.slice(-agg.count).reverse();
      if (pick.length === 0) return [base];
      pick.forEach((c) => used.add(c.key));
      return pick.map((c, j) => ({ ...c, key: `${base.key}-${j}`, source: base.source || c.source, server: c.server || base.server, osUser: c.osUser || base.osUser, clientIp: c.clientIp || base.clientIp }));
    }
    let best: EvRow | null = null;
    let bestScore = -1;
    for (const c of ev) {
      if (used.has(c.key) || !c.time || c.dbUser.toLowerCase() !== base.dbUser.toLowerCase()) continue;
      if (Math.abs(Date.parse(c.time) - ms) > MATCH_MS) continue;
      const generic = !base.verb || base.verb === 'ACTIVITY' || base.verb === 'ALERT' || base.verb === 'LOGIN';
      if (!generic && c.verb && c.verb.toLowerCase() !== base.verb.toLowerCase()) continue;
      let score = 0;
      if (c.verb && c.verb.toLowerCase() === base.verb.toLowerCase()) score += 2;
      if (base.object && c.object && norm(c.object) === norm(base.object)) score += 2;
      if (base.clientIp && c.clientIp === base.clientIp) score += 1;
      const prefix = norm(base.sql).slice(0, 40);
      if (prefix.length >= 10 && norm(c.sql).startsWith(prefix)) score += 3;
      if (score > bestScore) { best = c; bestScore = score; }
    }
    if (!best) return [base];
    used.add(best.key);
    // A stored value only fills an empty event field (the event is the truth).
    return [{
      ...best, key: base.key, source: base.source || best.source,
      time: best.time || base.time,
      osUser: best.osUser || base.osUser, clientIp: best.clientIp || base.clientIp, server: best.server || base.server,
      object: best.object || base.object, verb: best.verb || base.verb, rows: best.rows ?? base.rows, sql: best.sql || base.sql,
    }];
  });
}

/** Link into activity search: opens the report with the matching time window and account. */
export function activityHref(rows: Array<Pick<EvRow, 'time' | 'dbUser'>>): string {
  const p = new URLSearchParams({ tab: 'catalog', open: ACTIVITY_REPORT });
  const ms = rows.map((e) => Date.parse(e.time)).filter((n) => Number.isFinite(n) && n > Date.parse('2000-01-01'));
  if (ms.length > 0) {
    p.set('from', new Date(Math.min(...ms) - 60_000).toISOString());
    p.set('to', new Date(Math.max(...ms) + 60_000).toISOString());
  }
  const users = [...new Set(rows.map((e) => e.dbUser).filter(Boolean))];
  if (users.length === 1) { p.append('rp', 'db_user'); p.append('rv', `=${users[0]}`); }
  return `/reports?${p.toString()}`;
}

function csvCell(v: string | number | null): string {
  const s = v === null ? '' : String(v);
  // Keep spreadsheet apps from reading a cell as a formula (text starting with =, +, -, @).
  const safe = /^[=+\-@\t\r]/.test(s) ? `'${s}` : s;
  return /[",\r\n]/.test(safe) ? `"${safe.replace(/"/g, '""')}"` : safe;
}

export function evidenceCsv(rows: EvRow[]): string {
  const head = ['time', 'db_user', 'os_user', 'program', 'client_ip', 'client_host', 'server', 'database', 'object', 'operation', 'result', 'error', 'rows', 'statement'];
  const lines = rows.map((r) => [r.time, r.dbUser, r.osUser, r.program, r.clientIp, r.clientHost, r.server, r.database, r.object, r.verb, r.ok === null ? '' : r.ok ? 'success' : 'failed', r.error, r.rows, r.sql].map(csvCell).join(','));
  return '﻿' + [head.join(','), ...lines].join('\r\n');
}
