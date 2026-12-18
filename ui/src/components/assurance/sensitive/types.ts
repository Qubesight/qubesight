// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

import { translateIn } from '@/i18n';

export const LEVELS = ['critical', 'high', 'medium', 'low'] as const;
export const LABELS = ['PCI', 'PII', 'PHI', 'FIN', 'CRED'] as const;

export interface Evidence {
  rule_id: string;
  rule: string;
  matched: string;
  weight: number;
  source: string;
}

/** Source of a catalog row: name rule, manual label, active scan or discovery from logs only. */
type CatalogSource = 'auto' | 'manual' | 'scan' | 'log';

export const SOURCES: CatalogSource[] = ['auto', 'scan', 'log', 'manual'];
export const sourceLabelKey = (src: string) => `assurance.sensitive.src${src === 'manual' ? 'Manual' : src === 'scan' ? 'Scan' : src === 'log' ? 'Log' : 'Auto'}`;

export interface CatalogEntry {
  db_name: string;
  object: string;
  level: string;
  score: number;
  labels: string[];
  regulations: string[];
  basis: Evidence[];
  source: CatalogSource;
  object_type: string;
  set_by: string;
  note: string;
  first_seen: string | null;
  last_seen: string | null;
  events: number;
  updated_at: string;
}

export interface AccessEvent {
  day: string;
  user: string;
  db_name: string;
  object: string;
  level: string;
  op: string;
  asset: string;
  events: number;
  failed: number;
}

export interface SensitiveOverview {
  by_level: Record<string, number>;
  by_label: Record<string, number>;
  manual: number;
  total: number;
  monitored_30d: number;
  silent_30d: number;
  ops_breakdown: { name: string; count: number }[];
  top_users: { user: string; events: number; objects: number; ops: Record<string, number>; failed: number; last_ts: string | null }[];
  top_objects: { db_name: string; object: string; level: string; events: number; users: number; ops: Record<string, number>; last_ts: string | null }[];
  recent_critical: AccessEvent[];
  data_horizon: string | null;
  /** Catalog rows by source (auto | manual | scan | log). */
  by_source?: Record<string, number>;
}

// ---- active scan ----

export const ENGINES = ['postgresql', 'mysql', 'sqlserver', 'oracle', 'mongodb', 'couchbase'] as const;
export const TLS_MODES = ['verify', 'prefer', 'require', 'disable'] as const;
export const PEM_PLACEHOLDER = '-----BEGIN CERTIFICATE-----';

export const ENGINE_LABEL: Record<string, string> = {
  postgresql: 'PostgreSQL',
  mysql: 'MySQL',
  sqlserver: 'SQL Server',
  oracle: 'Oracle',
  mongodb: 'MongoDB',
  couchbase: 'Couchbase',
  db2: 'DB2',
  hana: 'SAP HANA',
};

/**
 * Names/descriptions of built-in rules live in the dictionary under `assurance.sensitive.ruleText.<rule-id>.{name,desc}` (in scan evidence the id
 * may carry a `scan:` or `log:` prefix). Custom rules and rules missing from the dictionary show the server's text; the note at the end of a manual
 * label's evidence is kept.
 */
export function ruleText(t: (key: string) => string, ruleId: string, field: 'name' | 'desc', fallback: string): string {
  const id = (ruleId || '').replace(/^(scan|log):/, '');
  const key = `assurance.sensitive.ruleText.${id}.${field}`;
  const v = t(key);
  if (!id || v === key) return fallback;
  return id === 'manual' ? fallback.replace(/^Elle etiketlendi/, v) : v;
}

// The server's "matched" text can contain fixed Turkish phrases written by the scanner: in the English UI the known phrases are translated
// through the dictionary (the Turkish phrase is the dictionary's TR text; no separate Turkish constant lives in the code).
const MATCHED_KEYS = ['unverified', 'personCity', 'imageSignature', 'inText', 'hipaaMrn', 'hipaaMember', 'hipaaDate', 'hipaaGeo', 'hipaaDevice', 'hipaaClinical', 'hipaaPayment', 'hipaaCode', 'hipaaRecord'] as const;
export function matchedText(s: string, locale: string): string {
  if (!s || locale !== 'en') return s;
  let out = s;
  for (const k of MATCHED_KEYS) {
    const key = `assurance.sensitive.matchedText.${k}`;
    const tr = translateIn('tr', key);
    if (tr && out.includes(tr)) out = out.split(tr).join(translateIn('en', key));
  }
  return out;
}

export const engineLabel = (e: string) => ENGINE_LABEL[e] || e.toUpperCase();

interface ScanDatabase {
  name: string;
  source: 'scan' | 'log' | 'system' | 'excluded' | 'missing';
  tables: number;
  columns: number;
  sampled_tables: number;
  findings: number;
  last_scan_at: string | null;
  last_error: string;
}

export interface ScanTarget {
  id: string;
  engine: string;
  host: string;
  port: number;
  display_name: string;
  asset: string;
  source: 'auto' | 'manual';
  seen_dbs: string[];
  seen_ports: number[];
  events: number;
  first_seen: string | null;
  last_seen: string | null;
  service_name: string;
  tls_mode: string;
  /** Any mode but verify: the certificate is not checked, the connection is open to a man in the middle. */
  tls_unprotected: boolean;
  /** In verify mode the CA (PEM) that checks the server certificate; empty means the system trust store. */
  tls_ca_pem: string;
  username: string;
  has_password: boolean;
  /** MongoDB only: a server without authentication is reached without user/password. */
  no_auth?: boolean;
  enabled: boolean;
  include_dbs: string[];
  exclude_dbs: string[];
  content_scan: boolean;
  sample_rows: number;
  interval_hours: number;
  status: string;
  state: string;
  supported: boolean;
  server_version: string;
  last_scan_at: string | null;
  next_scan_at: string | null;
  last_error: string;
  last_error_kind: string;
  consecutive_failures: number;
  default_port: number;
  overrides: string[];
  databases: ScanDatabase[];
  tables: number;
  columns: number;
  findings: number;
  top_level: string;
  /** No address yet (e.g. a data source from a cloud source): the row shows the identifier instead of host:port. */
  needs_address?: boolean;
  identifier?: string;
}

export interface ScanRun {
  id: number;
  target_id: string;
  trigger: string;
  started_by: string;
  started_at: string;
  finished_at: string | null;
  status: 'running' | 'ok' | 'partial' | 'failed' | 'cancelled';
  dbs: number;
  tables: number;
  columns: number;
  sampled_tables: number;
  findings: number;
  error: string;
  details: { warnings?: string[]; sample_errors?: number; db_errors?: number; server_version?: string; sample_rows?: number };
}

export interface ScanSettings {
  enabled: boolean;
  interval_hours: number;
  sample_rows: number;
  content_scan: boolean;
  max_concurrent: number;
  max_tables_content: number;
  discover_hours: number;
}

interface ScanSummary {
  targets: { total: number; needs_credentials: number; ready: number; scanning: number; ok: number; failed: number; unsupported: number; ignored: number; paused: number };
  databases: number;
  tables: number;
  columns: number;
  sampled_tables: number;
  findings: number;
  sensitive_tables: number;
  by_label: Record<string, number>;
  by_level: Record<string, number>;
  last_scan_at: string | null;
  next_scan_at: string | null;
  last_discovery: string | null;
  settings: ScanSettings;
  /** Number of targets with a stored password, and whether the passwords are encrypted with the default key (GUARDIUM_SECRET_KEY unset). */
  credentials_stored: number;
  default_key: boolean;
}

export interface ScanOverview {
  summary: ScanSummary;
  engines: { id: string; default_port: number }[];
  validators: string[];
}

export interface ConnectionTest {
  ok: boolean;
  version: string;
  databases: string[];
  error: string;
  /** Error text for the English UI (when the server sends one). */
  error_en?: string;
  error_kind: string;
  duration_ms: number;
}

/** Dictionary key of the guidance text for a connection error class. */
export const errorHintKey = (kind: string) => `assurance.sensitive.scan.hint.${['auth', 'network', 'tls', 'permission', 'timeout', 'config', 'unsupported'].includes(kind) ? kind : 'other'}`;

/** Field label: what the "service name" field means for the engine. */
export const serviceLabelKey = (engine: string) => `assurance.sensitive.scan.service.${['oracle', 'postgresql', 'sqlserver', 'mongodb'].includes(engine) ? engine : 'none'}`;

export const RULE_TARGETS = ['table', 'column', 'value'] as const;

// ---- discovery from logs ----

export interface LogMineSettings {
  enabled: boolean;
  interval_hours: number;
  window_days: number;
  max_rows: number;
  samples_per_object: number;
  max_objects: number;
}

export interface LogMineRun {
  id: number;
  trigger: 'schedule' | 'manual';
  started_by: string;
  started_at: string;
  finished_at: string | null;
  status: 'running' | 'ok' | 'partial' | 'failed' | 'unchanged';
  window_from: string | null;
  window_to: string | null;
  rows_scanned: number;
  statements: number;
  objects: number;
  findings: number;
  sensitive_objects: number;
  error: string;
  details: { note?: string; warnings?: string[]; stopped_at_slice?: number };
}

interface LogMineSummary {
  settings: LogMineSettings;
  last_run: LogMineRun | null;
  running: boolean;
  next_run_at: string | null;
  /** Counts of objects with log findings, distinct columns and evidence rows. */
  objects: number;
  columns: number;
  findings: number;
  /** Objects added to the catalog by log evidence; of these, the ones that came from logs only (no name rule or scan). */
  catalog_objects: number;
  log_only: number;
  by_label: Record<string, number>;
  by_level: Record<string, number>;
}

export interface LogMineOverview {
  summary: LogMineSummary;
  runs: LogMineRun[];
}

/** Sensitive data: one row of the merged active-scan and log-discovery findings (GET /api/v1/assurance/sensitive/findings). */
export interface SensitiveFinding {
  source: 'scan' | 'log';
  location: string;
  engine: string;
  db_name: string;
  object: string;
  column: string;
  rule_id: string;
  rule: string;
  label: string;
  level: string;
  score: number;
  how: 'name' | 'value' | 'context';
  sampled: number;
  matches: number;
  ratio: number;
  matched: string;
  regulations: string[];
  first_seen: string;
  last_seen: string;
}

/** Dictionary key for a database's source or why it is not scanned: scan | system | excluded | missing | log. */
export function dbSourceKey(source: string): string {
  switch (source) {
    case 'scan':
      return 'assurance.sensitive.scan.dbSeenOnServer';
    case 'system':
      return 'assurance.sensitive.scan.dbSystem';
    case 'excluded':
      return 'assurance.sensitive.scan.dbExcluded';
    case 'missing':
      return 'assurance.sensitive.scan.dbMissing';
    default:
      return 'assurance.sensitive.scan.dbSeenInLogs';
  }
}

/** List chips: databases read from the server first (otherwise the first chips are system/old databases and the target looks unscanned). */
export function dbOrder(source: string): number {
  return source === 'scan' ? 0 : source === 'log' ? 1 : source === 'missing' ? 2 : source === 'excluded' ? 3 : 4;
}
