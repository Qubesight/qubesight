// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Automations: API types and small helpers.

export type AutoMode = 'preview' | 'approval' | 'automatic';

export interface AutoConfig {
  group_ids: number[];
  no_groups: boolean;
  tables: string[];
  operations: string[];
  servers: string[];
  databases: string[];
  exclude_service_accounts: boolean;
  exclude_users: string[];
  exclude_apps: string[];
  exclude_hosts: string[];
  hours_mode: 'always' | 'outside';
  hours_start: string;
  hours_end: string;
  weekdays_only: boolean;
  tz: string;
  check_changes: boolean;
  window_before_minutes: number;
  window_after_minutes: number;
  notify_covered: boolean;
  lang: '' | 'tr' | 'en';
  severity: 'info' | 'low' | 'medium' | 'high' | 'critical';
  template_tr: string;
  template_en: string;
  period: 'day' | 'week';
  fallback_mail: string;
  max_per_run: number;
  max_per_day: number;
  max_per_person: number;
  /** Intent mail (kind=alert_intent). */
  alert_kinds?: string[];
  min_severity?: 'info' | 'low' | 'medium' | 'high' | 'critical';
  quiet_hours?: boolean;
  quiet_start?: string;
  quiet_end?: string;
  refire_days?: number;
  /** The ready-made "expected work" answer (no free text) closes the ticket, never the alert. Off by default. */
  auto_close_expected?: boolean;
}

export const KIND_ALERT_INTENT = 'alert_intent';
export type Loc = { tr: string; en: string };

/** The server sends list fields as []; an older or different response may send null, which must not break the UI. */
export function normConfig(c: AutoConfig): AutoConfig {
  return {
    ...c,
    group_ids: c.group_ids ?? [],
    tables: c.tables ?? [],
    operations: c.operations ?? [],
    servers: c.servers ?? [],
    databases: c.databases ?? [],
    exclude_users: c.exclude_users ?? [],
    exclude_apps: c.exclude_apps ?? [],
    exclude_hosts: c.exclude_hosts ?? [],
    alert_kinds: c.alert_kinds ?? [],
  };
}

export interface AutoCounts {
  activities: number;
  excluded: number;
  covered: number;
  unresolved: number;
  people: number;
  opened: number;
  proposed: number;
  appended: number;
  would_send: number;
  would_append: number;
  capped: number;
  errors: number;
  carried: number;
}

export interface AutoRun {
  id: number;
  rule_id: number;
  kind: 'scheduled' | 'preview';
  mode: AutoMode;
  started_at: string;
  finished_at?: string;
  counts: AutoCounts;
  sensitive_version: string;
  sensitive_tables: number;
  notes: string[];
  error?: string;
}

export interface AutoRule {
  id: number;
  name: string;
  kind: string;
  enabled: boolean;
  mode: AutoMode;
  config: AutoConfig;
  state: 'ok' | 'error';
  last_error: string;
  consecutive_failures: number;
  notice: string;
  notice_at?: string;
  last_run_at?: string;
  created_by: string;
  today: { covered: number; tickets: number; unresolved: number; capped: number; proposed: number };
  /** Items held by a cap and retried (counted by the server). */
  waiting?: number;
  last_run?: AutoRun;
}

export interface AutoListResp {
  rules: AutoRule[];
  paused: boolean;
  paused_by: string;
  paused_at?: string;
  mail_configured: boolean;
  changes_available: boolean;
  change_sources: string[];
  proposals: number;
  needs_mapping: number;
}

export interface AutoItem {
  id: number;
  run_id: number;
  rule_id: number;
  person_name: string;
  person_mail: string;
  db_user: string;
  os_user: string;
  server: string;
  database: string;
  object: string;
  class: string;
  ops: string;
  count: number;
  first_at: string;
  last_at: string;
  decision: string;
  reason: string;
  change_key: string;
  ticket_id: string;
  created_at: string;
  ticket_status?: string;
  ticket_ai_class?: string;
  ticket_change_note?: string;
  /** "alert:<id>" on an intent-mail item (link to the alert). */
  sample_log_id?: string;
}

export interface PreviewPerson {
  person_name: string;
  person_mail: string;
  decision: string;
  reason?: string;
  count: number;
  tables: string[];
  subject: string;
  body: string;
}

export interface PreviewResp {
  run: AutoRun;
  items: AutoItem[];
  people: PreviewPerson[];
}

export interface SampleResp {
  sensitive_tables: number;
  activities: number;
  excluded: number;
  covered: number;
  coverage_checked: number;
  people: number;
  unresolved: number;
  changes_available: boolean;
  truncated: boolean;
  sample: { person: string; mail: string; subject: string; body: string; real: boolean } | null;
}

export interface DefaultsResp {
  config: AutoConfig;
  groups: { id: number; name: string; name_en?: string; builtin: boolean; members: number }[];
  template_tr: string;
  template_en: string;
  alert_config?: AutoConfig;
  alert_kinds?: { kind: string; label: Loc }[];
  intent_global_day_cap?: number;
}

export interface Proposal {
  ticket_id: string;
  rule_id: number;
  rule: string;
  person_name: string;
  person_mail: string;
  subject: string;
  body: string;
  count: number;
  first_at: string;
  last_at: string;
  created_at: string;
}

export interface NeedsMapping {
  db_user: string;
  os_user: string;
  server: string;
  reason: string;
  count: number;
  last_at: string;
  rule_id: number;
  rule: string;
  /** The account was marked as an application account after the row was stored (Undo is on the same row). */
  service?: boolean;
}

export const MODES: AutoMode[] = ['preview', 'approval', 'automatic'];

export function decisionTone(d: string): 'success' | 'warning' | 'danger' | 'info' | 'neutral' | 'primary' {
  switch (d) {
    case 'covered':
    case 'covered_reply':
      return 'success';
    case 'ticketed':
    case 'appended':
      return 'primary';
    case 'proposed':
    case 'would_ticket':
    case 'would_append':
      return 'info';
    case 'unresolved':
    case 'capped':
      return 'warning';
    case 'error':
    case 'rejected':
      return 'danger';
    default:
      return 'neutral';
  }
}

/** Record number and state from the ticket reply check's change note ("found:CHG1|..."). */
export function replyRecord(note?: string): { found: boolean; key: string } | null {
  if (!note) return null;
  const [kind, rest = ''] = [note.slice(0, note.indexOf(':') < 0 ? note.length : note.indexOf(':')), note.indexOf(':') < 0 ? '' : note.slice(note.indexOf(':') + 1)];
  const key = rest.split('|')[0];
  if (kind === 'found') return { found: true, key };
  if (kind === 'not_found' || kind === 'unapproved') return { found: false, key };
  return null;
}

export const CSV_LIST = (v: string[]) => v.join(', ');
export const FROM_CSV = (v: string) => v.split(/[,\n]/).map((x) => x.trim()).filter(Boolean);

/** "Asked the person" line in the alert dialog (GET /api/v1/person-tickets/by-alert/{id}). */
export interface AlertTicketLine {
  ticket_id: string;
  person_name: string;
  status: string;
  asked: boolean;
  proposed: boolean;
  ai_class: string;
  replied_at?: string;
  created_at: string;
  origin: string;
}

/** Text key of the line: proposal waiting | answered | asked | not sent | closed. */
export function askedLineKey(l: AlertTicketLine): 'proposed' | 'answered' | 'awaiting' | 'notSent' | 'closed' {
  if (l.replied_at) return 'answered';
  if (l.proposed) return 'proposed';
  if (l.status === 'closed') return 'closed';
  return l.asked ? 'awaiting' : 'notSent';
}
