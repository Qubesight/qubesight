// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Server resources: types of the GET /api/v1/assurance/platform/host-resources response (docs/ALARMS_CLUSTER_SILENCE_AND_HOST.md C5).
import type { Loc } from '../shared';

export const HOST_RESOURCES_URL = '/api/v1/assurance/platform/host-resources';

export interface HostDisk {
  name: string;
  also?: string[];
  label?: string;
  total: number;
  free: number;
  used_percent: number;
  inode_percent: number;
  source: 'host' | 'clickhouse';
}

export interface HostForecast {
  state: 'collecting' | 'no_growth' | 'ok';
  days_collected: number;
  days_needed: number;
  growth_per_day: number;
  guard_percent: number;
  days_left?: number;
  retention_days: number;
  fits?: boolean;
  suggest_retention_days?: number;
}

export interface HostNode {
  node: string;
  role: 'single' | 'full' | 'witness';
  self: boolean;
  measured: boolean;
  beat_at?: string;
  reason?: string;
  memory?: { total: number; available: number; used_percent: number; source: 'host' | 'container'; limited?: boolean };
  cpu?: { busy_percent: number; avg15_percent: number; avg15_sec: number; cores: number; source: 'host' | 'container'; limited?: boolean };
  disks: HostDisk[];
  data_disk?: string;
  disk_source: 'host' | 'clickhouse' | 'none';
  host_proc: boolean;
  mem_cpu_evaluated: boolean;
  mounts_missing: boolean;
  path_problems?: string[];
  forecast?: HostForecast;
  forecast_text?: Loc;
  guidance: Loc;
  docs_url?: string;
  witness?: { cpus: number; mem_mb: number; disk_free_gb: number; disk_path?: string; checked_at?: string };
}

export interface HostResources {
  nodes: HostNode[];
  cluster: boolean;
  marketplace?: string;
  guard_percent: number;
  guard_enabled: boolean;
  retention_days: number;
  clickhouse_scope?: string;
  checked_at: string;
}

/** The node's data disk (the first disk if there is none). */
export function dataDisk(n: HostNode): HostDisk | undefined {
  return n.disks.find((d) => d.name === n.data_disk || (d.also || []).includes(n.data_disk || '')) || n.disks[0];
}

/** Fill tone: same as the alert thresholds (warning 80%, critical 90%). */
export function usageTone(p: number | undefined): 'success' | 'warning' | 'danger' {
  if (p === undefined) return 'success';
  if (p >= 90) return 'danger';
  if (p >= 80) return 'warning';
  return 'success';
}

/** Forecast tone: warning if it does not fit or fewer than 14 days remain. */
export function forecastTone(f?: HostForecast): 'muted' | 'success' | 'warning' {
  if (!f || f.state !== 'ok') return 'muted';
  if (f.fits === true) return 'success';
  if (f.fits === false || (f.days_left !== undefined && f.days_left < 14)) return 'warning';
  return 'success';
}
