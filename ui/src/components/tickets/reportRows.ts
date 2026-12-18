// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Ticket scope from report rows. The report screen's "Timestamp" is wall-clock time in the display time zone from Settings
// ("2026-11-27 21:41:53"); the server gets the REAL instant (UTC, ISO). A time that cannot be parsed is never invented: it is sent empty
// and the server says "time unknown".
import { fromZonedInput } from '@/lib/zonedInput';

export interface ScopeRow { time?: string; server: string; db_user: string; os_user?: string; client_ip: string; verb: string; object: string; statement: string }

const MAX_ROWS = 500;
const TIME_KEYS = ['Timestamp', 'SQL Timestamp', 'sql_timestamp', 'Session Start', 'Time'];

const str = (r: Record<string, unknown>, ...keys: string[]): string => {
  for (const k of keys) if (r[k] != null && String(r[k]).trim() !== '') return String(r[k]);
  return '';
};

/** Report cell -> ISO instant or ''. A value with a zone (Z / +03:00) is taken as is; "yyyy-mm-dd hh:mm:ss" without a zone is read in the display zone. */
export function eventTimeISO(value: string, zone: string): string {
  const v = (value || '').trim();
  if (!v) return '';
  let d: Date | null;
  if (/[zZ]$|[+-]\d\d:?\d\d$/.test(v)) d = new Date(v.includes('T') ? v : v.replace(' ', 'T'));
  else d = fromZonedInput(v.replace(' ', 'T'), zone);
  return d && !Number.isNaN(d.getTime()) ? d.toISOString() : '';
}

export function reportRowsToScope(results: Record<string, unknown>[], zone: string): { rows: ScopeRow[]; timeUnknown: number } {
  let timeUnknown = 0;
  const rows = results.slice(0, MAX_ROWS)
    .map((r) => {
      const time = eventTimeISO(str(r, ...TIME_KEYS), zone);
      if (!time) timeUnknown++;
      return {
        ...(time ? { time } : {}), // an empty time is not sent: the server treats the zero time as "unknown" ("" does not parse in Go)
        server: str(r, 'Server IP', 'Server Host Name', 'server_ip'),
        db_user: str(r, 'DB User Name', 'db_user'),
        ...(str(r, 'OS User', 'OS User Name', 'os_user') ? { os_user: str(r, 'OS User', 'OS User Name', 'os_user') } : {}),
        client_ip: str(r, 'Client IP', 'client_ip'),
        verb: str(r, 'SQL Verb', 'sql_verb') || 'ACTIVITY',
        object: str(r, 'Object Name', 'object_name'),
        statement: str(r, 'Full Sql', 'full_sql'),
      };
    })
    .filter((r) => r.db_user || r.os_user);
  return { rows, timeUnknown };
}
