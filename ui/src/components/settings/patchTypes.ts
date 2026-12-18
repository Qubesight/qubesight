// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

import { fmtFixed } from '@/lib/format';
// JSON contract of the update service (cmd/control-plane/internal/updater) used by the update screen, plus small helpers.

export type StepStatus = 'pending' | 'running' | 'done' | 'failed' | 'skipped' | 'rolled_back';
export type RunState = 'running' | 'rolling_back' | 'succeeded' | 'rolled_back' | 'failed';

export interface PatchStep {
  id: string;
  title_key: string;
  service?: string;
  status: StepStatus;
  started_at?: string;
  finished_at?: string;
  message?: string;
}

export interface PatchEvent {
  seq: number;
  time: string;
  step?: string;
  level: 'info' | 'warn' | 'error';
  key: string;
  args?: Record<string, string>;
  message: string;
}

export interface PlanService {
  name: string;
  strategy: string;
  target: { ref: string; id: string };
  previous: { ref: string; id: string };
}

export interface RunSummary {
  id: string;
  kind: 'patch' | 'rollback';
  patch_id: string;
  operator: string;
  from_version: string;
  to_version: string;
  state: RunState;
  error?: string;
  started_at: string;
  finished_at?: string;
  pct: number;
}

export interface PatchRun extends RunSummary {
  error_step?: string;
  steps: PatchStep[];
  services: PlanService[];
  committed: boolean;
  rollback_safe: boolean;
  schema_before?: number;
  schema_after?: number;
  abort_requested?: boolean;
  aborted?: boolean;
}

export interface FileResult {
  path: string;
  size: number;
  expected_sha256: string;
  actual_sha256: string;
  ok: boolean;
}

export interface PatchManifest {
  id: string;
  version: string;
  title: string;
  notes?: string;
  min_installed_version: string;
  max_installed_version?: string;
  architecture: string;
  schema: { target: number; policy: string };
  services: { name: string; strategy: string; image: { ref: string; id: string; file: string; base_layers?: string[] } }[];
  rollback_safe: boolean;
}

export interface PatchRecord {
  id: string;
  filename: string;
  uploaded_at: string;
  uploaded_by: string;
  verification: {
    manifest: PatchManifest;
    manifest_sha256: string;
    package_sha256: string;
    package_size: number;
    signer_key_id: string;
    signer_name: string;
    files: FileResult[];
  };
  compatible: boolean;
  compat_error?: string;
  installed_version: string;
  plan: PatchStep[];
  warnings?: string[];
  applied: boolean;
}

export interface ReplicaView {
  name: string;
  short_id: string;
  image: string;
  image_id: string;
  state: string;
  health?: string;
  created: string;
  role: 'current' | 'old' | 'new';
}

export interface ServiceView {
  name: string;
  replicas: ReplicaView[];
}

export interface UpdaterState {
  installed_version: string;
  since?: string;
  services: ServiceView[] | null;
  gateway?: { mode: string; generation: number };
  current_run?: RunSummary | null;
  last_run?: RunSummary | null;
  can_rollback: boolean;
  rollback_to?: string;
  /** Why a return to rollback_to is not offered ('images_missing': the previous images are gone from this host) and the services concerned. */
  rollback_blocked?: 'images_missing' | string;
  rollback_missing?: string[] | null;
  docker_ok: boolean;
  docker_error?: string;
  trusted_keys: { id: string; name: string }[] | null;
  max_upload_bytes: number;
}

export interface HistoryEntry {
  run_id: string;
  kind: 'patch' | 'rollback';
  patch_id: string;
  package_sha256?: string;
  signer_key_id?: string;
  from_version: string;
  to_version: string;
  operator: string;
  state: RunState;
  error?: string;
  started_at: string;
  finished_at: string;
}

/** Machine-readable error codes returned by the update service and the control plane (they match the patch.err.* keys). */
export const KNOWN_ERROR_CODES = [
  'digest_mismatch', 'bad_signature', 'untrusted_signer', 'unsigned', 'package_hash_mismatch', 'malformed', 'too_large', 'incompatible',
  'busy', 'not_found', 'too_late', 'updater_unavailable', 'updater_not_configured', 'network', 'internal', 'forbidden', 'disk_full',
  'bad_request', 'length_required', 'upload_busy', 'upload_offset', 'upload_incomplete', 'upload_conflict', 'upload_head_mismatch', 'upload_chunk_hash',
  'upload_preempted', 'upload_cancelled', 'upload_idle', 'upload_interrupted', 'upload_verifying', 'upload_closed', 'upload_network', 'updater_outdated',
  'rollback_images_missing',
] as const;

export function errorCode(code: string): string {
  if (code === 'unauthorized') return 'forbidden';
  return (KNOWN_ERROR_CODES as readonly string[]).includes(code) ? code : 'internal';
}

export function formatBytes(n: number): string {
  if (!Number.isFinite(n) || n <= 0) return '0 B';
  const units = ['B', 'KB', 'MB', 'GB', 'TB'];
  let i = 0;
  let v = n;
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024;
    i++;
  }
  return `${v >= 100 || i === 0 ? Math.round(v) : fmtFixed(v, 1)} ${units[i]}`;
}

export function isActive(state?: string): boolean {
  return state === 'running' || state === 'rolling_back';
}

/**
 * The actor of an update run in the UI language. The product's own actors are ids ("auto-update" from the update channel, "cli" from the
 * command line default, "unknown" when no user was known); anything else is a name a person typed (a user name, a CLI --operator text) and is shown as it is.
 */
export function operatorLabel(op: string | undefined, t: (key: string) => string): string {
  switch ((op || '').trim()) {
    case 'auto-update': return t('patch.history.actor.autoUpdate');
    case 'cli': return t('patch.history.actor.cli');
    case 'unknown': return t('patch.history.actor.unknown');
    default: return op || '—';
  }
}
