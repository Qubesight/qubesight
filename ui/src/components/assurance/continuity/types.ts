// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

import type { Check, Loc } from '../shared';

export interface BackupRun {
  id: number;
  kind: 'postgres' | 'clickhouse' | string;
  trigger: string;
  started_at: string;
  finished_at: string | null;
  status: string;
  error: string;
  /** English of the error (derived by the server; absent when unknown). */
  error_en?: string;
  file_name: string;
  size_bytes: number;
  sha256: string;
  tables: number;
  rows: number;
  destinations: Record<string, unknown>[] | null;
  detail: Record<string, unknown> | null;
  verified_at: string | null;
  verify_ok: boolean | null;
  verify_summary: Record<string, unknown> | null;
  performed_by: string;
  duration_seconds: number;
  /** Whether the PostgreSQL run's file is still in the local backup directory (without it no verify/drill is possible). Absent for ClickHouse runs. */
  local_present?: boolean;
}

export interface Drill {
  id: number;
  drill_type: string;
  source: string;
  performed_at: string;
  performed_by: string;
  scope: string;
  /** Both languages of an automatic drill's scope (absent for manual entries). */
  scope_loc?: Loc;
  result: string;
  measured_rto_minutes: number | null;
  measured_rpo_minutes: number | null;
  backup_run_id: number | null;
  notes: string;
  detail: Record<string, unknown> | null;
}

export interface KindView {
  last: BackupRun | null;
  last_success: BackupRun | null;
  age_minutes: number;
  rpo_ok: boolean;
  verified: boolean;
  offsite: boolean;
}

export interface BackupOverview {
  generated_at: string;
  configured: boolean;
  config: BackupConfig & { s3_secret_key_set: boolean };
  status: 'healthy' | 'attention' | 'failing';
  schedule: Loc;
  next_due: string | null;
  postgres: KindView;
  clickhouse: KindView;
  runs: BackupRun[];
  success_30d: number;
  failed_30d: number;
  local_files: number;
  local_bytes: number;
  encryption: Record<string, unknown>;
  drills: Drill[];
  checks: Check[];
  /** The continuous, locked copy of the activity logs (immutable archive). */
  cold_tier?: BackupColdView | null;
  /** Encrypted daily copies of the activity logs when the backup location is SFTP. */
  offsite_logs?: BackupOffsiteLogs | null;
  passphrase?: BackupKeyStatus;
}

export interface BackupOffsiteLogs {
  dest: string;
  source: 'cold' | 'clickhouse' | '';
  last_run_at?: string | null;
  last_copy_at?: string | null;
  first_day?: string;
  last_day?: string;
  days: number;
  files: number;
  bytes: number;
  rows: number;
  pending: number;
  error?: string;
  /** English of the error (the server derives it from known patterns; absent when unknown: the Turkish text is shown). */
  error_en?: string;
}

/** A stage of the "Back up now" job (in order: settings, ClickHouse, log copies on SFTP). */
export interface BackupNowStage {
  name: 'postgres' | 'clickhouse' | 'offsite_logs' | string;
  status: 'pending' | 'running' | 'success' | 'failed' | 'skipped' | string;
  started_at?: string | null;
  finished_at?: string | null;
  duration_seconds: number;
  run_id?: number;
  error?: string;
  /** Why the stage was skipped (e.g. ClickHouse backup is off). */
  reason?: string;
  /** English error / reason (derived by the server from known patterns; otherwise the Turkish text is shown). */
  error_en?: string;
  reason_en?: string;
  detail?: Record<string, unknown> | null;
}

/** The "Back up now" job: runs on the server, its state lives in PostgreSQL (the same from every cluster node). */
export interface BackupNowJob {
  id: string;
  status: 'running' | 'success' | 'failed' | 'interrupted' | 'restored' | string;
  stage?: string;
  stages: BackupNowStage[];
  started_by: string;
  started_at: string;
  finished_at?: string | null;
  duration_seconds: number;
  node?: string;
  error?: string;
  error_en?: string;
  heartbeat_at?: string | null;
}

export interface BackupNowStatus {
  job: BackupNowJob | null;
  running: boolean;
  server_time?: string;
}

export interface BackupColdView {
  enabled: boolean;
  mode: string;
  endpoint: string;
  bucket: string;
  cold_years: number;
  block_lock_days: number;
  hot_days: number;
  reachable: boolean;
  exported_through: string;
  lag_seconds: number;
  last_error?: string;
  daily_files: number;
  merged_through: string;
  violations: number;
  tampered: number;
}

export interface BackupConfig {
  enabled: boolean;
  schedule_mode: 'daily' | 'interval';
  daily_at: string;
  interval_hours: number;
  timezone: string;
  retention_count: number;
  retention_days: number;
  local_dir: string;
  s3: { enabled: boolean; endpoint: string; clickhouse_endpoint: string; region: string; bucket: string; prefix: string; access_key: string; secret_key?: string; path_style: boolean };
  clickhouse: { enabled: boolean; scope: 'config' | 'tables' | 'database'; tables: string[]; incremental?: boolean; full_every_days?: number };
  rpo_hours: number;
  rto_minutes: number;
  verify_after_backup: boolean;
  drill_interval_days: number;
  /** Where the configuration backup goes: minio (the locked store of the activity data) or sftp (any Linux server). */
  method: '' | 'minio' | 'sftp';
  /** minio: lock period of the backup file in days (nobody can delete it before it ends). */
  pg_lock_days: number;
  sftp: SFTPTarget;
}

export interface SFTPTarget {
  host: string;
  port: number;
  user: string;
  password?: string;
  private_key?: string;
  path: string;
  /** SHA256 fingerprint of the server host key (confirmed by the administrator). */
  host_key: string;
}

/** State of the backup passphrase (the passphrase itself is never returned). */
export interface BackupKeyStatus {
  set: boolean;
  key_id?: string;
  created_at?: string;
  created_by?: string;
  hint?: string;
  /** No passphrase set by the administrator: backups are encrypted with the default passphrase. */
  default?: boolean;
  retired_keys: number;
}

export interface SFTPTestResult {
  ok: boolean;
  fingerprint?: string;
  host_key_unknown?: boolean;
  host_key_changed?: boolean;
  error?: string;
  describe?: string;
}

export interface InstanceView {
  id: string;
  name: string;
  /** Both languages of the name (absent in older responses). */
  name_loc?: Loc;
  kind: string;
  zone: string;
  role: string;
  replica_of?: string;
  endpoint: string;
  up: boolean;
  verified: boolean;
  replication?: string;
  detail: string;
  /** Both languages of a product-generated detail (absent for raw error text). */
  detail_loc?: Loc;
  critical: boolean;
  replication_verified?: boolean;
  replication_detail?: string;
  replication_detail_loc?: Loc;
}

export interface ZoneFailure {
  zone: string;
  zone_name: string;
  zone_name_loc?: Loc;
  lost: string[];
  /** Both languages of lost (absent in older responses). */
  lost_loc?: Loc[];
  functions: { key: string; title: Loc; critical: boolean; survives: boolean; via?: string; via_loc?: Loc; missing?: string }[];
  verdict: 'continues' | 'degraded' | 'outage';
}

export interface Topology {
  /** *_loc: both languages of names/notes generated from the cluster definition (shown only when source is 'cluster'; may be stale after a manual edit). */
  zones: { id: string; name: string; name_loc?: Loc; kind: string; location: string }[];
  placements: Record<string, { zone: string; role: string; notes: string; notes_loc?: Loc }>;
  replicas: { id: string; name: string; replica_of: string; zone: string; endpoint: string; replication: string; notes: string; notes_loc?: Loc }[];
  targets: { rpo_minutes: number; rto_minutes: number; site: string; runbook: string; contact: string };
  /** 'cluster': zones/placements/replicas are filled from the cluster definition; only the targets are edited. */
  source?: string;
}

export interface Readiness {
  generated_at: string;
  topology_configured: boolean;
  topology: Topology;
  instances: InstanceView[];
  zone_failures: ZoneFailure[];
  zone_tolerance: 'full' | 'partial' | 'none';
  dr_mode: 'active' | 'standby' | 'backup' | 'none';
  answer_zone_failover: Loc;
  answer_dr: Loc;
  checks: Check[];
  drills: Drill[];
  last_restore_drill: Drill | null;
  last_failover_drill: Drill | null;
  backup: { last_success_at: string | null; age_minutes: number; offsite: boolean; verified: boolean; clickhouse_last_success_at: string | null; rpo_target_minutes: number; rto_target_minutes: number; measured_rto_minutes: number | null; measured_rto_scope?: 'full' | 'log_restore' | 'metadata' } | null;
}

/** Node reachability derived from the component state in the live cluster map. */
export interface NodeReach {
  state: 'ok' | 'partial' | 'unreachable' | 'unknown';
  /** Components that are down (map component ids: keeper, etcd, redpanda...). */
  down: string[];
  /** Why an SSH connection to the server failed. */
  error?: string;
  /** English error (the English UI shows it; otherwise error). */
  error_en?: string;
  /** When the node was last seen reachable (persisted in PostgreSQL). */
  last_seen?: string;
}

/** Reason for the reachability state: components not running and the SSH error ("" when there is none). */
export const reachReason = (r: NodeReach, t: (k: string, p?: Record<string, string | number>) => string, locale?: string): string =>
  [
    r.down.length ? t('assurance.continuity.nodes.reachDown', { list: r.down.map((id) => t(`assurance.continuity.map.comp.${id}`)).join(', ') }) : '',
    r.error ? t('assurance.continuity.nodes.reachSsh', { err: (locale === 'en' && r.error_en) || r.error }) : '',
  ].filter(Boolean).join('; ');
