// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Types of the cold tier (immutable archive) API under /api/v1/assurance/coldtier/... . The server's zero time ("0001-01-01T00:00:00Z")
// means "never" and is filtered with isZeroTime. The vault deploy types are used by the Retention settings card.

import { fmtDay } from '@/lib/format';

export const COLD_BASE = '/api/v1/assurance/coldtier';

export type ColdMode = 'off' | 'local' | 'external';

export interface ColdTierConfigView {
  mode: ColdMode | string;
  hot_days: number;
  hot_mode?: 'days' | 'disk';
  hot_disk_percent?: number;
  cold_years: number;
  endpoint: string;
  secure: boolean;
  bucket: string;
  access_key: string;
  secret_set: boolean;
  live_finalize_hours: number;
  configured_at: string;
  configured_by: string;
  external_allowed: boolean;
  from_install: boolean;
}

export interface ColdTierConfigInput {
  mode: ColdMode | string;
  hot_days: number;
  hot_mode?: 'days' | 'disk';
  hot_disk_percent?: number;
  cold_years: number;
  endpoint: string;
  secure: boolean;
  bucket: string;
  access_key: string;
  secret_key: string;
  live_finalize_hours: number;
}

export interface ColdTierTestResult {
  ok: boolean;
  reachable: boolean;
  bucket_ready: boolean;
  lock_mode: string;
  lock_years: number;
  lock_days?: number;
  delete_denied: boolean;
  clickhouse: boolean;
  error?: string;
  error_en?: string;
  /** https stores: the server certificate was verified by name/IP (ClickHouse only checks the chain); fingerprint, days left, warning below 60 days. */
  cert_sha256?: string;
  cert_days_left?: number;
  cert_expiring?: boolean;
  /** Clock difference to the store in seconds (only when 1 s or more). */
  clock_skew_sec?: number;
}

export interface ColdStoreInfo {
  endpoint: string;
  bucket: string;
  lock_mode: string;
  lock_years: number;
  lock_days?: number;
  tampered?: number;
  objects: number;
  bytes: number;
  checked_at: string;
  reachable: boolean;
  error?: string;
}

export interface ColdVerifySummary {
  last_run_at: string;
  blocks_checked: number;
  ok: number;
  violations: number;
  pending: number;
  verified_through: string;
}

export interface ColdHotInfo {
  hot_days: number;
  hot_mode?: 'days' | 'disk';
  hot_disk_percent?: number;
  oldest_month: string;
  cutoff: string;
  next_drop: string;
  blocked?: string;
  blocked_en?: string;
}

export interface ColdDailyInfo {
  days: number;
  files: number;
  rows: number;
  merged_through: string;
  unmerged_blocks: number;
  purged_blocks: number;
  unsealed: number;
  days_checked: number;
  days_ok: number;
  day_violations: number;
  days_pending: number;
  retain_until_min: string;
}

export interface ColdTierStatus {
  enabled: boolean;
  mode: ColdMode | string;
  cold_years?: number;
  exported_through: string;
  lag_seconds: number;
  backlog_blocks: number;
  blocks: number;
  rows: number;
  last_export_at: string;
  last_error?: string;
  last_error_at: string;
  store: ColdStoreInfo;
  verify: ColdVerifySummary;
  hot: ColdHotInfo;
  pending_live_rows: number;
  daily?: ColdDailyInfo;
  runner?: string;
  /** Process running the jobs: node name first, host/container name secondary. */
  runner_info?: { kind: string; node: string; host?: string; node_inferred?: boolean; at?: string };
  /** Per-node view: every worker writes its own heartbeat and round result; the runner of the latest round (active) comes first. */
  runners?: ColdRunnerNode[];
  /** Late rows: lateness window, export hold, errors, waiting confirmations, permanent records. */
  late?: ColdLateInfo;
  /** Set when the cold tier round is skipped by the version gate (an old node or mixed versions); absent otherwise. */
  version_gate?: ColdVersionGate;
  /** Per-node reachability of the store (which node cannot reach it, why, since when). */
  reach?: ColdReachNode[];
}

/** Version gate: reason (Turkish) / reason_en, running and required version, nodes waited on (name@version). */
export interface ColdVersionGate {
  required: string;
  running: string;
  reason: string;
  reason_en: string;
  waiting_on?: string[];
  at: string;
}

/** Why the export waits (writes still in progress or replication lag). */
export interface ColdHold {
  reason: string;
  reason_en: string;
  /** Which nodes' writes were seen (Turkish / English). */
  scope: string;
  scope_en?: string;
  block: string;
  since: string;
}

/** Error or wait reason seen while completing or sealing a day or block. */
export interface ColdLateIssue {
  scope: 'day' | 'block' | string;
  id: string;
  /** Turkish; the English text is message_en (the server stores both). */
  message: string;
  message_en?: string;
  hold: boolean;
  tried_at?: string;
}

/** Permanent late-row record: "N rows locked at T by X". */
export interface ColdLateRecord {
  id: number;
  block_start: string;
  kind: 'blk' | 'fin' | string;
  days: string[];
  mode: 'auto' | 'acknowledged' | 'earlier_build' | string;
  ack_id?: number;
  rows: number;
  locked_at: string;
  locked_by: string;
  note?: string;
  sealed: boolean;
}

export interface ColdLateAck {
  id: number;
  scope: 'block' | 'day' | string;
  block_start?: string;
  kind?: string;
  day?: string;
  expected_rows: number;
  requested_by: string;
  requested_at: string;
  note: string;
  status: 'requested' | 'running' | 'done' | 'failed' | 'expired' | string;
  rows: number;
  finished_at?: string;
  error?: string;
  error_en?: string;
  digest?: string;
}

/** "Seal without these rows" decision: the PERMANENT record of rows not taken into the archive (the violation stays on record). */
export interface ColdLateException {
  id: number;
  scope?: 'day' | 'block';
  day: string;
  block_start?: string;
  kind?: string;
  rows: number;
  digest: string;
  decided_by: string;
  decided_at: string;
  note: string;
  /** legacy | pending | sealed | refused | withdrawn: only a `sealed` decision is VALID (record and quarantine locked). */
  state?: 'legacy' | 'pending' | 'sealed' | 'refused' | 'withdrawn';
  sealed: boolean;
  /** All quarantined rows were later taken into the archive. */
  superseded?: boolean;
  /** Locked quarantine files (download: late/exceptions/{id}/rows?part=N, admin only). */
  files?: { key: string; rows: number; part: number; version?: string; read_version?: string }[];
  manifest_key?: string;
  /** Last (failed) attempt and the next attempt (10-minute back-off). */
  tried_at?: string;
  retry_after?: string;
  /** An administrator can withdraw this decision (pending, legacy or refused). */
  withdrawable?: boolean;
  withdrawn_at?: string;
  withdrawn_by?: string;
  withdrawn_note?: string;
  superseded_note?: string;
  superseded_note_en?: string;
  error?: string;
  error_en?: string;
  violation?: ColdViolation;
}

export interface ColdLateInfo {
  window_minutes: number;
  hold?: ColdHold;
  issues: ColdLateIssue[];
  awaiting_ack: number;
  pending_acks: number;
  records_total: number;
  rows_total: number;
  recent: ColdLateRecord[];
  exceptions?: ColdLateException[];
  exceptions_total?: number;
  /** EXACT count of the rest (the list holds at most 200 decisions). */
  exceptions_more?: number;
  /** Rows of VALID decisions (each row counted once). */
  exception_rows?: number;
  pending_exceptions?: number;
  pending_exception_rows?: number;
  superseded_exceptions?: number;
  superseded_rows?: number;
  withdrawn_exceptions?: number;
  /** The locked store and PostgreSQL hold different decisions under one id (unresolved): an administrator must review it. */
  catalog_conflicts?: { exception_id: number; store_digest: string; pg_digest: string; pg_state: string; detail: string; detected_at: string }[];
}

export interface ColdRunnerNode {
  kind: 'worker' | 'control-plane' | string;
  node: string;
  host?: string;
  node_inferred?: boolean;
  version?: string;
  /** Last heartbeat. */
  at: string;
  /** Heartbeat within the last 3 minutes. */
  fresh: boolean;
  /** This process ran the latest round (it holds the cluster lock). */
  active: boolean;
  last_run_at?: string;
  last_ok_at?: string;
  last_export_at?: string;
  last_error?: string;
  last_error_at?: string;
  /** Its last round ended with an error. */
  failing?: boolean;
  /** Worker of an older version: only the shared heartbeat is known. */
  legacy?: boolean;
  /** This process does not take rounds: `archive_unreachable` = the store cannot be reached from it (reason code in `waiting_reason`, since when in `waiting_since`). */
  waiting?: 'archive_unreachable' | string;
  waiting_reason?: string;
  waiting_since?: string;
}

/** One node's view of the archive store (written by that node's own probe; `reason`: timeout | refused | dns | tls | http | other). */
export interface ColdReachNode {
  node: string;
  host?: string;
  endpoint: string;
  reachable: boolean;
  /** Down for two consecutive probes (a single failure is only suspected). */
  confirmed: boolean;
  since?: string;
  checked_at: string;
  reason?: string;
  detail?: string;
  took_ms: number;
  cert_sha256?: string;
  cert_not_after?: string;
  /** -1 or absent: no certificate (plain http). */
  cert_days_left?: number;
  /** Fewer than 60 days left. */
  cert_expiring?: boolean;
  cert_changed?: boolean;
  clock_skew_sec?: number;
}

export type ColdBlockStatus = 'pending' | 'ok' | 'violation' | 'cold_only';

export interface ColdBlock {
  block_start: string;
  kind: 'blk' | 'fin' | string;
  rows: number;
  days: string[] | null;
  digest: string;
  exported_at: string;
  verified_at: string;
  status: ColdBlockStatus | string;
  detail?: string;
  detail_en?: string;
  merged?: boolean;
  purged?: boolean;
}

export type ColdChange = 'missing' | 'modified' | 'extra';

export interface ColdDiffSample {
  log_id: string;
  change: ColdChange | string;
  original?: Record<string, string> | null;
  current?: Record<string, string> | null;
  /** The archive already holds this log_id with another received_at: a newer version of the same event (a rewritten row). */
  newer_version?: boolean;
}

export interface ColdViolation {
  block_start: string;
  kind: 'blk' | 'fin' | 'day' | string;
  detected_at: string;
  missing: number;
  modified: number;
  extra: number;
  samples: ColdDiffSample[] | null;
  /** Only rows added later: an administrator can "complete the archive with these N rows". */
  completable?: boolean;
  ack_status?: 'requested' | 'running' | 'failed' | 'expired' | string;
  ack_error?: string;
  ack_error_en?: string;
  /** Digest of the unlocked row set: a confirmation pins this SET (not the count). */
  digest?: string;
  /** Event days of the unlocked rows (UTC, YYYYMMDD). */
  days?: string[];
  /** Violation of an unsealed day: a "seal without these rows" decision is possible (admin). */
  acceptable?: boolean;
}

export interface ColdVerifyRun {
  started_at: string;
  finished_at: string;
  blocks: number;
  days?: number;
  ok: number;
  violations: number;
  error?: string;
  /** Permanent record of rows locked as late rows (total and latest records). */
  late_rows?: number;
  late_records?: ColdLateRecord[] | null;
  /** Rows not taken into the archive (accepted exceptions; permanent record). */
  accepted_exceptions?: ColdLateException[] | null;
  accepted_exceptions_total?: number;
  accepted_exceptions_more?: number;
}

export interface ColdVaultDeployInput {
  host: string;
  ssh_user: string;
  ssh_port: number;
  password?: string;
  port: number;
  data_dir: string;
  cold_years: number;
  hot_days: number;
  hot_mode?: 'days' | 'disk';
  hot_disk_percent?: number;
}

export type ColdVaultStepId = 'connect' | 'runtime' | 'image' | 'start' | 'bucket' | 'probe' | 'configure';

export interface ColdVaultStep {
  id: ColdVaultStepId | string;
  status: 'pending' | 'running' | 'done' | 'failed' | string;
  detail?: string;
}

export interface ColdVaultJob {
  id: string;
  state: 'running' | 'succeeded' | 'failed' | string;
  host: string;
  steps: ColdVaultStep[] | null;
  endpoint?: string;
  error?: string;
  started_at: string;
  ended_at: string;
}

export const VAULT_STEPS: ColdVaultStepId[] = ['connect', 'runtime', 'image', 'start', 'bucket', 'probe', 'configure'];

/** The server's zero time or an empty value: "never happened". */
export function isZeroTime(v?: string | null): boolean {
  if (!v) return true;
  const d = new Date(v);
  return Number.isNaN(d.getTime()) || d.getUTCFullYear() <= 1970;
}

/** YYYYMMDD -> YYYY-MM-DD. */
export const dayLabel = (id?: string | null) => (id && id.length === 8 ? fmtDay(id) : id || '—');

/** YYYYMM -> YYYY-MM. */
export const monthLabel = (id?: string | null) => (id && id.length === 6 ? `${id.slice(0, 4)}-${id.slice(4)}` : id || '—');

export const blockTone = (s: string): 'success' | 'warning' | 'danger' | 'info' | 'neutral' =>
  s === 'ok' ? 'success' : s === 'violation' ? 'danger' : s === 'pending' ? 'warning' : s === 'cold_only' ? 'info' : 'neutral';

export const changeTone = (c: string): 'danger' | 'warning' | 'info' | 'neutral' => (c === 'missing' ? 'danger' : c === 'modified' ? 'warning' : c === 'extra' ? 'info' : 'neutral');

// ---- 2.0.140: missing days, restore job, summary, duplicates -------------------------------------------------------------------

export interface ColdMissingDay {
  day: string; // YYYY-MM-DD
  archive_rows: number;
  table_rows: number;
  missing_rows: number;
  state: 'missing' | 'partial' | 'archive_only';
  offer: boolean;
  dup_rows: number;
  unverified?: boolean;
  need_bytes: number;
  why?: string;
  why_en?: string;
}

export interface ColdRestoreDisk {
  total_bytes: number;
  used_bytes: number;
  before_percent: number;
  after_percent: number;
  limit_percent: number;
  known: boolean;
}

export interface ColdMissingPlan {
  days: ColdMissingDay[];
  offered_days: number;
  offered_rows: number;
  need_bytes: number;
  disk: ColdRestoreDisk;
  refuse: boolean;
  refuse_why?: string;
  refuse_why_en?: string;
  rule: string;
  rule_en: string;
  hot_floor: string;
  archive_ready: boolean;
  archive_only_days: number;
  missing_days: number;
  unverified_days: number;
  job_running: boolean;
  job_running_by?: string;
}

export interface ColdRestorePreflight {
  days: number;
  rows: number;
  need_bytes: number;
  disk: ColdRestoreDisk;
  refuse: boolean;
  refuse_why?: string;
  refuse_why_en?: string;
  rule: string;
  rule_en: string;
}

export interface ColdRestoreDayState {
  day: string;
  rows_expected: number;
  rows_loaded: number;
  state: 'pending' | 'running' | 'done' | 'unproven' | 'failed' | 'skipped';
  error?: string;
  error_en?: string;
}

export interface ColdRestoreJob {
  id: number;
  state: 'idle' | 'running' | 'done' | 'failed' | 'cancelled';
  days: ColdRestoreDayState[];
  started_by: string;
  started_at: string;
  heartbeat_at: string;
  finished_at?: string;
  cancel_requested: boolean;
  est_bytes: number;
  disk_before: number;
  disk_after: number;
  rows_loaded: number;
  error?: string;
  error_en?: string;
}

export interface ColdDupDay {
  day: string; // YYYYMMDD
  rows_total: number;
  rows_distinct: number;
  dup_rows: number;
  same_content: number;
  versions: number;
  cause: string;
  cause_en: string;
}

export interface ColdSummaryMonth {
  month: string; // YYYYMM
  eligible: boolean;
  why?: string;
  why_en?: string;
  rows: number;
}

/** A day the table cannot be read for (unproven) with the reason of its last evaluation (Turkish + English), at most 100. */
export interface ColdUnprovenDay {
  day: string; // YYYY-MM-DD
  reason: string;
  reason_en?: string;
  verified_at?: string;
}

export interface ColdArchiveSummary {
  days_total: number;
  days_from_table: number;
  days_from_archive: number;
  missing_in_table: ColdMissingDay[];
  missing_days: number;
  archive_only_by_retention: ColdMissingDay[];
  months: ColdSummaryMonth[];
  months_not_eligible: number;
  single_copy: { days: number; rows: number; first_day?: string; last_day?: string; offsite_configured: boolean; offsite_days: number; warn: boolean; text?: string; text_en?: string };
  position: string;
  position_en: string;
  move_anchor: string;
  duplicates: ColdDupDay[];
  unproven_days?: ColdUnprovenDay[];
  /** True number of unproven days (the list above is capped at 100). Archive-only days (table rows removed by retention / disk guard) are not counted. */
  unproven_total?: number;
}

/** Id of the archive move card (built by the archive-move package); the summary links to it when the element exists. */
export const ARCHIVE_MOVE_ANCHOR = 'archive-move-card';
