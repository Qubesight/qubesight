// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Derived report fields. When the Guardium archive sends the session record (GDM_SESSION) empty, some fields are derived not from the session's own
// record but from an access record of the same client/server/user (single value only). The server reports these fields via a hidden
// `_qs_field_origin` key in the row ("access:os_user,server_type"); the table and the row inspector show a badge next to these fields.

export const FIELD_ORIGIN_KEY = '_qs_field_origin';

// Report column label (or column name) -> column in the report table.
const LABEL_TO_FIELD: Record<string, string> = {
  'server type': 'server_type',
  'service name': 'service_name',
  'os user': 'os_user',
  'source program': 'source_program',
  'client host name': 'client_hostname',
  'server host name': 'server_hostname',
  'database name': 'db_name',
  'session start': 'session_start',
  'session end': 'session_end',
  'login succeeded': 'login_succeeded',
  'response time': 'response_time',
  'returned data count': 'returned_data_count',
  'records affected': 'records_affected',
};

/** Badge text and explanation key by derivation kind (session events, close estimate, expression measurement). */
export function derivedLabelKeys(kind: string): { label: string; title: string } {
  switch (kind) {
    case 'session':
      return { label: 'reportsUi.table.derived', title: 'reportsUi.table.derivedTitleSession' };
    case 'session_idle':
      return { label: 'reportsUi.table.derivedIdle', title: 'reportsUi.table.derivedTitleSessionIdle' };
    case 'metric':
      return { label: 'reportsUi.table.derived', title: 'reportsUi.table.derivedTitleMetric' };
    default:
      return { label: 'reportsUi.table.derived', title: 'reportsUi.table.derivedTitle' };
  }
}

/** "access:a,b;pull:c" -> { a: 'access', b: 'access', c: 'pull' } */
function parseFieldOrigin(raw: unknown): Record<string, string> {
  const out: Record<string, string> = {};
  if (typeof raw !== 'string' || !raw) return out;
  for (const seg of raw.split(';')) {
    const [kind, list] = seg.split(':');
    if (!kind || !list) continue;
    for (const f of list.split(',')) {
      const k = f.trim();
      if (k) out[k] = kind.trim();
    }
  }
  return out;
}

/** Derivation source of a column label (e.g. "OS User") or column name (os_user); '' if not derived. */
export function derivedKindFor(row: Record<string, unknown> | undefined, column: string): string {
  if (!row) return '';
  const origins = parseFieldOrigin(row[FIELD_ORIGIN_KEY]);
  const lower = column.toLowerCase().trim();
  const field = LABEL_TO_FIELD[lower] ?? lower;
  return origins[field] ?? '';
}
