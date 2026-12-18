// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Noise management types: excessive activity -> "ignore or summarize?" proposals, rules, settings and the public action-link views.

export interface IgnoreTuple {
  db_user: string;
  source_program: string;
  client_ip: string;
  server_ip?: string;
  service_name?: string;
  collector?: string;
}

export interface IgnoreProposal {
  id: string;
  alert_id?: number;
  fingerprint: string;
  status: 'pending' | 'applying' | 'applied' | 'declined' | 'closed' | 'failed';
  review_required: boolean;
  review_reasons: string[];
  tuple: IgnoreTuple;
  tuple_key: string;
  evidence: IgnoreEvidence;
  mode: string;
  source: 'detector' | 'manual' | 'burst';
  created_at: string;
  updated_at: string;
  attempts: number;
  last_error?: string;
  decided_by?: string;
  decided_via?: string;
  decided_at?: string;
  decision_note?: string;
  /** English of a note the system wrote (absent for people's own notes). */
  decision_note_en?: string;
  snooze_until?: string;
  rule_id?: number;
}

export interface DiskPoint {
  host: string;
  ip?: string;
  var_percent?: number;
  root_percent?: number;
  var_growth_points_24h?: number;
}

export interface IgnoreEvidence {
  manual?: boolean;
  window_hours?: number;
  recent_events?: number;
  recent_per_hour?: number;
  baseline_avg_per_active_hour?: number;
  baseline_peak_per_hour?: number;
  baseline_active_hours?: number;
  ratio?: number;
  share_percent?: number;
  new_tuple?: boolean;
  violations?: number;
  failed_logins?: number;
  sql_bytes?: number;
  sensitive_objects?: number;
  disks?: DiskPoint[] | null;
  /** Burst detector (kind: burst): average of the last complete minutes, the minutes, the baseline and the most frequent SQL patterns. */
  kind?: string;
  per_minute?: number;
  minutes?: number[];
  baseline_per_minute?: number;
  patterns?: BurstPattern[] | null;
}

export interface BurstPattern {
  pattern: string;
  fp: string;
  events: number;
}

export interface IgnoreRule {
  id: number;
  proposal_id?: string;
  tuple: IgnoreTuple;
  tuple_key: string;
  member: string;
  mode: string;
  action_name: string;
  policy_name: string;
  group_desc: string;
  rule_desc: string;
  status: 'applying' | 'active' | 'reverted' | 'expired' | 'revert_failed' | 'failed';
  created_by: string;
  created_via: string;
  created_at: string;
  expires_at?: string;
  reverted_by?: string;
  reverted_at?: string;
  revert_note?: string;
  last_error?: string;
  apply_log?: string[];
  /** A revert is in progress (revert_failed + this flag): not an error. */
  reverting?: boolean;
}

export interface IgnoreSettings {
  enabled: boolean;
  policy_name: string;
  default_mode: string;
  action_names: Record<string, string>;
  group_prefix: string;
  group_type: string;
  group_application: string;
  member_separator: string;
  default_ttl_days: number;
  token_ttl_hours: number;
  snooze_days: number;
  protected_users_regex: string;
  block_on_violations: boolean;
  block_on_sensitive: boolean;
  max_applies_per_hour: number;
  require_login: boolean;
  public_url: string;
  grace_hours: number;
  // QubeSight side ("summarize") and the burst detector.
  qs_disabled: boolean;
  qs_trigger: 'approval' | 'auto';
  qs_keep_per_minute: number;
  qs_default_ttl_hours: number;
  qs_auto_ttl_minutes: number;
  qs_quiet_minutes: number;
  burst_disabled: boolean;
  burst_min_per_minute: number;
  burst_ratio: number;
  burst_sustain_minutes: number;
  default_targets?: NoiseTarget[];
}

export type NoiseTarget = 'guardium' | 'qubesight';

/** QubeSight summarize rule. */
export interface QSRule {
  id: number;
  proposal_id?: string;
  tuple: IgnoreTuple;
  tuple_key: string;
  sql_fp?: string;
  sql_pattern?: string;
  keep_per_minute: number;
  trigger: 'approval' | 'manual' | 'auto';
  status: 'active' | 'ended' | 'expired';
  created_by: string;
  created_via: string;
  created_at: string;
  expires_at?: string;
  ended_at?: string;
  ended_by?: string;
  end_reason?: string;
  note?: string;
  evidence?: IgnoreEvidence;
  last_seen_burst?: string;
  summary_rows: number;
  folded_events: number;
  last_summary?: string;
}

export interface BurstStatus {
  enabled: boolean;
  trigger: 'approval' | 'auto';
  rule_enabled: boolean;
  rule_id?: string;
  mail_recipients?: number;
  channels?: number;
}

/** /api/v1/noise/overview: the shared Guardium + QubeSight noise screen. */
export interface NoiseOverview extends Omit<IgnoreOverview, 'modes' | 'policies' | 'detector'> {
  modes?: ModeOption[];
  policies?: PolicyOption[] | null;
  detector?: DetectorStatus;
  targets_available: NoiseTarget[];
  default_targets: NoiseTarget[];
  guardium_available: boolean;
  proposal_targets: Record<string, { targets: NoiseTarget[]; qs_rule_id?: number }>;
  qs_rules: QSRule[] | null;
  burst: BurstStatus;
}

export interface SummaryRow {
  log_id: string;
  sql_timestamp: string;
  db_user: string;
  client_ip: string;
  source_program: string;
  event_count: number;
  sql_query: string;
  summary: string;
}

export interface ModeOption {
  mode: string;
  label: { tr: string; en: string };
  default_action: string;
  action: string;
  group: string;
  rule: string;
}

export interface PolicyOption {
  name: string;
  installed: boolean;
  appliances: string[];
}

export interface DetectorStatus {
  exists: boolean;
  id?: string;
  enabled?: boolean;
  channel_ids?: string[];
  params?: Record<string, unknown>;
  severity?: string;
}

export interface IgnoreOverview {
  settings: IgnoreSettings;
  counts: Record<string, number>;
  pending: IgnoreProposal[] | null;
  recent: IgnoreProposal[] | null;
  rules: IgnoreRule[] | null;
  modes: ModeOption[];
  public_url_configured: boolean;
  public_url: string;
  policies: PolicyOption[] | null;
  detector: DetectorStatus;
  email_channels: number;
}

export interface PreflightStep {
  key: string;
  ok: boolean;
  skipped?: boolean;
  warning?: boolean;
  detail: string;
}

export interface PreflightResult {
  ok: boolean;
  steps: PreflightStep[];
  leftover?: string[];
  member_example?: string;
  duration_ms: number;
}

export interface DryRunTuple extends IgnoreTuple {
  window_hours: number;
  baseline_days: number;
  recent_events: number;
  recent_per_hour: number;
  baseline_avg_per_active_hour: number;
  baseline_peak_per_hour: number;
  baseline_active_hours: number;
  share_percent: number;
  ratio: number;
  violations: number;
  failed_logins: number;
  new_tuple: boolean;
  excessive: boolean;
  why_not?: string;
  member: string;
  hard: string[];
  review: string[];
}

export interface DryRunResult {
  tuples: DryRunTuple[];
  excessive: number;
  /** The summary table had data in the window and is current (cursor at most 30 min behind). false: the result may be incomplete. */
  data_seen?: boolean;
  /** Lag of the summary cursor in minutes; -1: the summary is not built yet. */
  lag_minutes?: number;
  disks: DiskPoint[] | null;
  params: Record<string, unknown>;
  duration_ms: number;
}

/** Reduced proposal view returned by the public (mail link) endpoints: only the fields the confirmation page shows. */
export interface PublicProposal {
  id: string;
  status: string;
  mode: string;
  tuple: { db_user: string; source_program: string; client_ip: string; server_ip?: string; service_name?: string };
  evidence: IgnoreEvidence;
}

/** Active ignore summary returned by the public endpoints. */
export interface PublicRule {
  status: string;
  mode: string;
  member: string;
  action_name: string;
  policy_name: string;
  expires_at?: string;
}

/** Action link preview (public endpoint). */
export interface ActionPreview {
  state: 'ok' | 'invalid' | 'expired' | 'used' | 'revoked' | 'decided' | 'disabled' | 'review_required' | 'login_required' | 'rate_limited' | 'error' | 'done';
  message?: string;
  action?: 'ignore' | 'dismiss';
  status?: string;
  proposal?: PublicProposal;
  modes?: { mode: string; label: { tr: string; en: string }; action: string; group: string; rule: string }[];
  default_mode?: string;
  default_ttl_days: number;
  ttl_choices?: number[];
  policy?: string;
  expires_at?: string;
  require_login: boolean;
  member_example?: string;
  targets?: NoiseTarget[];
  default_targets?: NoiseTarget[];
  keep_per_minute?: number;
}
