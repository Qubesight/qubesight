// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// JSON contract and small helpers of the control-plane API (/api/v1/admin/benchmark/*) for System and Cluster -> Capacity (formerly Settings -> Benchmark).
// Server counterparts: cmd/control-plane/internal/worker/benchmark.go (BenchStatus), internal/api/benchmark_admin.go, internal/capacity (Plan).

export type BenchState = 'idle' | 'running' | 'done' | 'failed' | 'cancelled';
export type BenchProfile = 'simple' | 'heavy' | 'custom';
export type IngestPath = 'syslog' | 'kafka';
export type SqlMix = 'simple' | 'heavy';

export interface BenchEnvironment {
  go_version: string;
  num_cpu: number;
  worker_cpu_limit: number;
  worker_memory_limit_bytes: number;
  clickhouse_version: string;
  clickhouse_cpus: number;
  clickhouse_memory_bytes: number;
  disk_free_bytes: number;
  baseline_cpu_cores: number;
  table_engine: string;
}

export interface BenchProfileResult {
  profile: BenchProfile;
  events: number;
  batches: number;
  seconds: number;
  tps_avg: number;
  tps_median: number;
  tps_peak: number;
  batch_p50_ms: number;
  batch_p95_ms: number;
  batch_max_ms: number;
  worker_cpu_cores: number;
  worker_rss_peak_bytes: number;
  avg_message_bytes: number;
  clickhouse_bytes_per_event: number;
  clickhouse_cpu_busy_avg: number;
  clickhouse_cpu_busy_max: number;
  series: number[] | null;
}

export interface BenchRequestView {
  duration_seconds: number;
  profiles: BenchProfile[];
  sql_sample_count?: number;
}

export interface BenchStatus {
  id: string;
  state: BenchState;
  started_at: string;
  finished_at?: string;
  requested_by: string;
  request: BenchRequestView;
  phase: string;
  profile: string;
  profile_index: number;
  profile_count: number;
  progress_pct: number;
  live_tps: number;
  environment?: BenchEnvironment;
  results: BenchProfileResult[];
  warnings: string[];
  error_code?: string;
  error?: string;
}

export interface BenchSettings {
  expected_tps: number;
  ingest_path: IngestPath;
  sql_profile: SqlMix;
  sources: Record<string, string>;
}

export interface Sizing {
  cpu: number;
  ram_gib: number;
}

export interface CapacityPlan {
  eps: number;
  path: IngestPath;
  sql_mix: SqlMix;
  headroom: number;
  capacity_eps: number;
  confidence: 'measured' | 'extrapolated' | 'measured_here';
  worker: { replicas: number; cpu_each: number; ram_gib_each: number; partitions: number; capacity_eps: number; per_worker_eps: number };
  vector?: { instances: number; cpu_limit_each: number; cpu_usage: number; cpu_reserve: number; ram_gib_each: number; raw_intake_cpu: number };
  clickhouse: {
    cpu_min: number;
    cpu_recommended: number;
    ram_min_gib: number;
    ram_recommended_gib: number;
    disk_per_day_bytes: number;
    disk_total_bytes: number;
    bytes_per_event: number;
    retention_days: number;
  };
  redpanda: { cpu: number; smp: number; ram_gib: number; buffer_hours: number; buffer_bytes: number; per_day_bytes: number; compression: string; event_bytes: number };
  host_min: Sizing;
  host_total: Sizing;
  env: Record<string, string>;
}

export interface BenchMeasured {
  source: 'benchmark' | 'manual';
  /** Average events/s measured by the benchmark (or a manually given number). */
  worker_eps: number;
  /** Factor used in the recommendation because the benchmark does not include Kafka consumption (benchmark: 0.9; manual number: 1) and the resulting per-worker ceiling used. */
  pipeline_factor: number;
  effective_worker_eps: number;
  profile?: string;
  run_id?: string;
  finished_at?: string;
  worker_cpu_cores?: number;
  worker_cpu_limit?: number;
}

export interface BenchVerdict {
  state: 'unknown' | 'meets' | 'scale_out';
  target_eps: number;
  /** Per-worker ceiling used in the recommendation (benchmark measurement x pipeline factor). */
  measured_eps: number;
  /** Capacity of the pipeline as is (its narrowest layer) and the safely sustainable rate (capacity margin deducted). */
  current_eps: number;
  safe_eps: number;
  bottleneck: 'worker' | 'vector' | '';
  workers_needed: number;
  headroom: number;
}

/** Capacity as is (current environment). 0 = unknown. */
export interface BenchCurrent {
  worker_replicas: number;
  worker_eps: number;
  vector_instances: number;
  vector_eps: number;
  pipeline_eps: number;
  bottleneck: 'worker' | 'vector' | '';
  host_cpus: number;
  host_memory_gib: number;
  host_source: string;
}

export type GapComponent = 'worker' | 'clickhouse' | 'vector' | 'redpanda' | 'host';
export type GapResource = 'replicas' | 'cpu' | 'ram' | 'disk';

/** Current / required comparison for one resource of a component. */
export interface BenchGap {
  component: GapComponent;
  resource: GapResource;
  unit: 'count' | 'cores' | 'gib' | 'bytes';
  now: number;
  need: number;
  min?: number;
  status: 'ok' | 'tight' | 'increase' | 'unknown' | 'unlimited';
  delta: number;
  key?: string;
  source: string;
}

export interface BenchRecommendation {
  plan: CapacityPlan;
  measured?: BenchMeasured;
  verdict: BenchVerdict;
  current: BenchCurrent;
  gaps: BenchGap[];
  /** Disk need and retention at the target load (Data and Backup -> Retention). retention_days 0: unlimited. */
  disk?: BenchDisk;
}

export interface BenchDisk {
  retention_days: number;
  retention_source: 'lifecycle' | 'request';
  per_day_bytes: number;
  need_bytes: number;
  free_bytes: number;
  total_bytes: number;
  days_fit: number;
  guard_enabled: boolean;
  guard_threshold_percent: number;
  guard_action: 'pause_new' | 'drop_new' | 'free_oldest' | string;
}

/** Warning code (action code -> i18n key) and its arguments used in the safe-capacity calculation. */
export function parseWarning(raw: string): { code: string; args: string[] } {
  const parts = raw.split(':');
  return { code: parts[0] || raw, args: parts.slice(1) };
}

/** Total estimated duration of a run (s): per-profile time + warm-up + schema copy/cleanup allowance. Same rule as benchWarmup on the server. */
export function estimateSeconds(durationSeconds: number, profileCount: number): number {
  let warm = Math.floor(durationSeconds / 3);
  if (warm > 3) warm = 3;
  if (warm < 1) warm = 1;
  return profileCount * (durationSeconds + warm) + 10;
}

export function isRunning(s: BenchStatus | null | undefined): boolean {
  return !!s && s.state === 'running';
}

/** Converts a run coming from the server (or from old history records) to a safe form: empty lists may arrive as null. */
export function normalizeStatus(s: BenchStatus): BenchStatus {
  return { ...s, results: (s.results || []).map((r) => ({ ...r, series: r.series || [] })), warnings: s.warnings || [], request: { ...s.request, profiles: s.request?.profiles || [] } };
}

/** The run to show on open: the latest successful run with results (the running worker's, else the first in history); if none, the latest run. */
export function pickShown(current: BenchStatus | null, runs: BenchStatus[]): BenchStatus | null {
  const good = (r: BenchStatus) => r.state === 'done' && r.results.length > 0;
  if (current && good(current)) return current;
  const fromHistory = runs.find(good);
  if (fromHistory) return fromHistory;
  if (current && current.state !== 'idle') return current;
  return runs[0] || null;
}

/** Compose value ("12G", "512M", "2T") -> GiB; 0 if it cannot be parsed. */
export function composeGiB(v: string | undefined): number {
  const m = /^([1-9][0-9]*)([TGM])$/.exec((v || '').trim());
  if (!m) return 0;
  const n = Number(m[1]);
  return m[2] === 'T' ? n * 1024 : m[2] === 'G' ? n : n / 1024;
}

/** Compose CPU value ("1.5") -> cores; 0 if it cannot be parsed. */
export function composeCPUs(v: string | undefined): number {
  const f = Number.parseFloat((v || '').trim());
  return Number.isFinite(f) && f > 0 ? f : 0;
}
