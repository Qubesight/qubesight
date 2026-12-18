// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// ClickHouse BACKUP / RESTORE report what they have done so far into backup_runs.detail.progress and into the "Back up now" stage detail (internal/chbackup, written by
// assurance_backup_ch_async.go: progressDetail). A failed run records HOW it ended as codes (error_kind, stop_reason, destination, may_still_run), never as an English sentence:
// the screen renders both from the dictionary. Pure functions (no React, no imports) so that a script test can load this file.

export type Detail = Record<string, unknown> | null | undefined;

export interface ChProgress {
  status: string;
  /** BACKUP: files / bytes written so far (0 = the server did not say). */
  files: number;
  bytes: number;
  /** RESTORE: files / bytes read from the backup so far. */
  filesRead: number;
  bytesRead: number;
  elapsedS: number;
  /** The hard cap of the wait (QUBESIGHT_CH_BACKUP_WAIT_SEC); 0 = not recorded (an older run). */
  capS: number;
  updatedAt: string;
  /** RESTORE of several tables (a verification, a disaster restore): the table being restored and its place in the list; '' / 0 = not recorded. */
  table: string;
  tableNo: number;
  tablesTotal: number;
}

const num = (v: unknown): number => (typeof v === 'number' && Number.isFinite(v) && v > 0 ? v : 0);

/** The progress of a running operation, or null when the detail carries none. */
export function readProgress(detail: Detail): ChProgress | null {
  const p = detail && typeof detail === 'object' ? (detail as Record<string, unknown>).progress : null;
  if (!p || typeof p !== 'object') return null;
  const r = p as Record<string, unknown>;
  return {
    status: typeof r.status === 'string' ? r.status : '',
    files: num(r.files),
    bytes: num(r.bytes),
    filesRead: num(r.files_read),
    bytesRead: num(r.bytes_read),
    elapsedS: num(r.elapsed_s),
    capS: num(r.cap_s),
    updatedAt: typeof r.updated_at === 'string' ? r.updated_at : '',
    table: typeof r.table === 'string' ? r.table : '',
    tableNo: num(r.table_no),
    tablesTotal: num(r.tables_total),
  };
}

export type Tr = (key: string, params?: Record<string, string>) => string;
export interface Fmt {
  bytes: (n: number) => string;
  num: (n: number) => string;
  /** seconds -> "1 h 5 m" */
  dur: (sec: number) => string;
}

/** One compact line: the table of a RESTORE, counters when known, elapsed time against the hard cap. */
export function progressLine(p: ChProgress, t: Tr, f: Fmt): string {
  const parts: string[] = [];
  if (p.table) parts.push(p.tablesTotal > 0 && p.tableNo > 0 ? t('assurance.continuity.chProgress.tableOf', { no: f.num(p.tableNo), total: f.num(p.tablesTotal), name: p.table }) : t('assurance.continuity.chProgress.table', { name: p.table }));
  if (p.files > 0) parts.push(t('assurance.continuity.chProgress.files', { n: f.num(p.files) }));
  if (p.bytes > 0) parts.push(t('assurance.continuity.chProgress.bytes', { b: f.bytes(p.bytes) }));
  if (p.filesRead > 0) parts.push(t('assurance.continuity.chProgress.filesRead', { n: f.num(p.filesRead) }));
  if (p.bytesRead > 0) parts.push(t('assurance.continuity.chProgress.bytesRead', { b: f.bytes(p.bytesRead) }));
  if (parts.length === 0) parts.push(t('assurance.continuity.chProgress.noCounters'));
  const elapsed = Math.max(0, Math.round(p.elapsedS));
  if (elapsed > 0) {
    parts.push(p.capS > 0 ? t('assurance.continuity.chProgress.elapsedCap', { e: f.dur(elapsed), cap: f.dur(Math.round(p.capS)) }) : t('assurance.continuity.chProgress.elapsed', { e: f.dur(elapsed) }));
  }
  return parts.join(' · ');
}

const KINDS = new Set(['not_submitted', 'submit', 'failed', 'stopped', 'unconfirmed', 'lost']);
const REASONS = new Set(['deadline', 'cancelled', 'cap', 'other']);
const DESTINATIONS = new Set(['untouched', 'clean', 'partial_removed', 'partial_left', 'complete', 'unknown']);

/**
 * How a ClickHouse backup ended without a result, as dictionary text: what happened (with why this side stopped waiting), the state the destination was left in, and whether the
 * server may still be running it. Empty when the run did not record the codes (a PostgreSQL run, a run of an older version).
 */
export function failureLines(detail: Detail, t: Tr, f: Fmt): string[] {
  if (!detail || typeof detail !== 'object' || detail.failed_kind !== 'clickhouse_backup') return [];
  const kind = typeof detail.error_kind === 'string' && KINDS.has(detail.error_kind) ? detail.error_kind : '';
  const dest = typeof detail.destination === 'string' && DESTINATIONS.has(detail.destination) ? detail.destination : '';
  if (!kind && !dest) return [];
  const out: string[] = [];
  if (kind) {
    const reason = typeof detail.stop_reason === 'string' && REASONS.has(detail.stop_reason) ? t(`assurance.continuity.chFail.reason.${detail.stop_reason}`) : '';
    out.push(t(`assurance.continuity.chFail.kind.${kind}`, { reason, waited: f.dur(Math.round(num(detail.waited_s))) }));
  }
  if (dest) out.push(t(`assurance.continuity.chFail.dest.${dest}`));
  if (detail.may_still_run === true) out.push(t('assurance.continuity.chFail.mayStillRun'));
  return out;
}
