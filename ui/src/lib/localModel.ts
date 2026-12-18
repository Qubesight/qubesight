// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Local language model (2.0.141): the product ships no model; an admin uploads a GGUF file. Types of the assistant status that carry the model,
// the small helpers every screen uses to name it ("Local model - <name>"), and the mapping from the server's model error codes to text.
// Pure: no React, no fetch (scripts/model-upload.test.cjs loads this file).

export const ASSISTANT_URL = '/api/v1/analysis/assistant';
export const MODEL_API = `${ASSISTANT_URL}/model`;

export interface ModelManifest {
  name: string;
  file_name?: string;
  size: number;
  sha256?: string;
  source?: 'upload' | 'server' | 'install' | 'adopted' | 'peer' | string;
  added_at?: string;
  added_by?: string;
}

export interface ModelCheckReason { tr: string; en: string }
export interface ModelCheckPrompt { name: string; ok: boolean; error?: string; seconds?: number; output_tokens?: number }
export interface ModelCheck {
  running?: boolean;
  verdict?: 'ok' | 'weak' | 'failed' | 'unknown' | 'busy';
  reasons?: ModelCheckReason[];
  model_name?: string;
  model_sha256?: string;
  file_bytes?: number;
  memory_limit_bytes?: number;
  /** Estimated memory the model needs with the server's context (model file + context cache + runtime); 0/absent: metadata unreadable. */
  memory_need_bytes?: number;
  load_seconds?: number;
  context_tokens?: number;
  n_params?: number;
  tokens_per_second?: number;
  prompts?: ModelCheckPrompt[];
  checked_at?: string;
  checked_by?: string;
  /** A newer check could not run at this time because the assistant was busy answering questions; the verdict is the last real one (checked_at says when it was taken). */
  busy_at?: string;
}

export interface ServerModelUpload {
  id: string;
  kind?: string;
  filename: string;
  size: number;
  received: number;
  started_by?: string;
  started_at?: string;
  last_activity?: string;
  state: 'receiving' | 'verifying' | 'done' | 'failed';
  active?: boolean;
  expires_at?: string;
  error?: string;
  message?: string;
  message_en?: string;
}

export interface ModelUploadLimits {
  chunk_max_bytes: number;
  head_bytes: number;
  max_upload_bytes: number;
  idle_timeout_seconds: number;
  expire_seconds: number;
}

/** Background activation of an incoming/ file (status.model_activation): hashing the file takes minutes, so the server answers 202 and the card polls. */
export interface ModelActivation {
  state: 'running' | 'done' | 'failed';
  file: string;
  phase?: 'hashing' | 'installing' | '';
  started_by?: string;
  started_at?: string;
  finished_at?: string;
  hashed_bytes: number;
  total_bytes: number;
  model?: string;
  code?: string;
  error?: string;
  error_en?: string;
}

export interface IncomingFile { name: string; size: number; modified_at?: string }

/** The model library of a node (GET .../model/incoming): the READY files plus the active model. `runtime` tells which `cp` command the operator uses (empty: not known). */
export interface ReadyModels {
  dir: string;
  container?: string;
  runtime?: 'docker' | 'podman' | '';
  active?: ModelManifest | null;
  files: IncomingFile[];
}

/** The part of the model error body (and of any non-model error body) the UI reads. */
export interface ModelErrBody {
  code?: string;
  error?: string;
  error_en?: string;
  detail?: string;
  detail_en?: string;
  received?: number;
  upload?: ServerModelUpload;
  needed_bytes?: number;
  free_bytes?: number;
}

/** One selectable context size with its memory estimate (status.context.estimates). `fits` is absent while the memory limit is unknown. */
export interface ContextEstimate {
  tokens: number; kv_bytes: number; need_bytes: number; fits?: boolean; above_model_context?: boolean;
  /** need - model file - cache: compute buffer, runtime, prompt cache and the safety margin of this size. */
  overhead_bytes?: number;
  /** The model's metadata could not be read: the cache size is assumed. */
  rough?: boolean;
  /** `oom`: this node's server was killed at this size (the start script stepped down from it); `fits` is false whatever the formula says. */
  measured?: 'oom';
}

/** The local model's context size (status.context, 2.0.141): the cluster-wide setting, what this node's server runs with and the memory estimate per value. */
export interface AssistantContext {
  tokens: number;
  choices: number[];
  server_tokens: number;
  wanted_tokens?: number;
  /** False: this node's start script (wrapper < 3) does not read the setting and keeps running at 4096. */
  supported: boolean;
  phase: 'none' | 'needs_update' | 'restarting' | 'fallback' | 'ok';
  /** With phase fallback (start script wrapper 4): `oom` = killed twice at the same context within 30 minutes, the script lowered the context one step and stays there until the setting, the model or the memory limit changes; `start` = it died right after its start and the script went on with 4096. */
  reason?: 'oom' | 'start';
  /** Unix time of the step-down (reason oom). */
  step_at?: number;
  /** While the server has not restarted with the new value: the local requests the restart waits for (they are not stopped). */
  waiting_requests?: number;
  memory_limit_bytes?: number;
  memory_limit_source?: 'container' | 'env';
  model_bytes?: number;
  model_slow?: boolean;
  kv_bytes_per_token?: number;
  model_context_tokens?: number;
  overhead_bytes?: number;
  estimates?: ContextEstimate[];
}

/** The start script of this node's assistant service (status.definition; the script lives in the compose file, which a patch does not change). */
export interface AssistantDefinition {
  state: 'current' | 'outdated' | 'unknown' | 'none';
  wrapper?: number;
  wrapper_required?: number;
  action?: 'update_assistant';
}

/** True while the assistant service runs the start script of 2.0.140 or earlier: it never loads an uploaded model, so the model card offers the update action instead. */
export function assistantNeedsUpdate(st: { definition?: AssistantDefinition | null } | null | undefined): boolean {
  return st?.definition?.state === 'outdated';
}

/** Names of the cluster nodes whose assistant service still runs the old start script (a node of an older version publishes no `definition`). */
export function outdatedNodes(nodes: { node: string; service?: boolean; stale?: boolean; definition?: string }[] | null | undefined): string[] {
  return (nodes ?? []).filter((n) => n.service !== false && !n.stale && n.definition === 'outdated').map((n) => n.node);
}

/** What the pickers and notices need to know about the local model. */
export interface LocalModelInfo {
  /** The status has been read (false while loading: show the plain name). */
  known: boolean;
  /** A model is loaded on this node (or, in a cluster, answers for it). */
  loaded: boolean;
  name: string;
  /** Speed the model fitness check measured on this server (absent = not measured). */
  tokensPerSecond?: number;
  /** The server's refusal text (both languages, numbers filled in) when the model server's context cannot hold one tool-using question; absent = fits or unknown. */
  toolsBlocked?: { tr: string; en: string };
}

export const NO_LOCAL_MODEL: LocalModelInfo = { known: false, loaded: false, name: '' };

type T = (k: string, p?: Record<string, string | number>) => string;

/** Reads the model facts out of the assistant status. A node without its own model that uses a peer's still counts as loaded when it can answer. */
export function localModelInfo(st: { model_file?: boolean; model_name?: string; active_model?: { name?: string } | null; model_check?: { tokens_per_second?: number; running?: boolean } | null } | null | undefined): LocalModelInfo {
  if (!st) return NO_LOCAL_MODEL;
  const name = (st.model_name || st.active_model?.name || '').trim();
  const tps = st.model_check && !st.model_check.running ? st.model_check.tokens_per_second : undefined;
  return { known: true, loaded: !!st.model_file, name, ...(tps && tps > 0 ? { tokensPerSecond: tps } : {}) };
}

/** "Local model - <name>" when a model is loaded, "Local model (none loaded)" when not, plain "Local model" while unknown. */
export function localModelLabel(t: T, info: LocalModelInfo | null | undefined): string {
  if (!info || !info.known) return t('assistant.model.local');
  if (!info.loaded) return t('assistant.model.localNone');
  return info.name ? t('assistant.model.localNamed', { name: info.name }) : t('assistant.model.local');
}

/** The name of the loaded model for running text ("the local model" when unknown). */
export function localModelName(t: T, info: LocalModelInfo | null | undefined): string {
  return info && info.known && info.loaded && info.name ? info.name : t('assistant.model.localShort');
}

/** Error codes the model routes return (and the client adds `network`, `upload_network`, `not_gguf`, `too_large`, `aborted`); each has a dictionary text `assistant.model.err.<code>`. */
export const MODEL_ERROR_CODES = [
  'upload_busy', 'too_large', 'not_gguf', 'disk_full', 'offset_mismatch', 'chunk_hash', 'chunk_conflict', 'chunk_too_large', 'head_mismatch', 'sha_mismatch',
  'upload_verifying', 'activation_running', 'upload_closed', 'upload_preempted', 'upload_idle', 'upload_interrupted', 'cancelled', 'incomplete', 'refused', 'verifying', 'no_model',
  'no_models_volume', 'assistant_update_required', 'assistant_context_memory', 'already_active', 'model_active', 'model_active_delete', 'no_local_model', 'not_found', 'bad_request', 'bad_id', 'length_required', 'forbidden', 'network', 'upload_network', 'internal',
] as const;

const KNOWN = new Set<string>(MODEL_ERROR_CODES);

/** Text for a failed model call. The server's own sentence wins (it names the file or the numbers); the dictionary covers what the server gives no text for. */
export function modelErrorText(t: T, locale: string, code: string, body?: ModelErrBody | null): string {
  const en = locale === 'en';
  const own = en ? body?.error_en || body?.error : body?.error;
  // A server text is trusted for a known model error; the generic internal one is replaced by the dictionary's wording with the technical code appended.
  if (own && code !== 'internal') return own;
  const key = KNOWN.has(code) ? code : 'internal';
  const base = t(`assistant.model.err.${key}`);
  const detail = en ? body?.detail_en || body?.detail : body?.detail;
  return detail && key === 'internal' ? `${base} (${detail})` : base;
}

/** Code of a response: the body's `code`, else one derived from the HTTP status. */
export function modelErrorCode(status: number, body: ModelErrBody | null | undefined): string {
  if (status >= 200 && status < 300) return '';
  if (body?.code) return body.code;
  if (status === 0) return 'network';
  if (status === 401 || status === 403) return 'forbidden';
  if (status === 413) return 'too_large';
  if (status === 404) return 'not_found';
  if (status === 507) return 'disk_full';
  return 'internal';
}

/** True for a refusal of a run/enable/save that names the local model without a loaded one (409 no_local_model). */
export function isNoLocalModel(status: number, body: ModelErrBody | null | undefined): boolean {
  return status === 409 && body?.code === 'no_local_model';
}

/** Text of a `no_local_model` refusal: the server's bilingual message, else the dictionary's. */
export function noLocalModelText(t: T, locale: string, body?: ModelErrBody | null): string {
  return modelErrorText(t, locale, 'no_local_model', body);
}

/** First 8 characters of a SHA-256 for display. */
export function shortSha(sha?: string): string {
  return sha ? sha.slice(0, 12) : '';
}

/** Per-node model fields of GET /api/v1/analysis/assistant -> nodes[] (cluster; published by each node's 30 s tick). */
export interface NodeModelFields {
  model_file?: boolean;
  model_sync?: 'running' | 'failed';
  model_sha256?: string;
  model_name?: string;
  model_current?: boolean;
  model_check_verdict?: 'ok' | 'weak' | 'failed' | 'unknown' | 'busy' | 'running' | '';
  model_check_at?: string;
  /** A newer check could not run (the assistant was busy answering questions); the verdict and model_check_at are the last real ones. */
  model_check_busy_at?: string;
  definition?: 'current' | 'outdated' | 'unknown' | '';
  /** Start script generation (3 reads the context size) and the context the node's server runs with (0/absent: unknown). */
  wrapper?: number;
  context_tokens?: number;
  /** The cluster-wide setting as this node sees it, its state, the requests a pending change waits for, this node's own memory limit and its own estimates. */
  context_asked?: number;
  context_phase?: 'needs_update' | 'restarting' | 'fallback' | 'ok';
  context_reason?: 'oom' | 'start';
  /** `slow`: this node's requests go to a peer because its own model is too slow (gen_tps below the floor). gen_tps / prompt_tps: its measured speeds. */
  uses_reason?: 'slow' | 'model_slow';
  gen_tps?: number;
  prompt_tps?: number;
  /** The model file alone is at least 85 % of this node's memory limit: very slow here even when not killed. */
  model_slow?: boolean;
  context_waiting_requests?: number;
  memory_limit_bytes?: number;
  context_estimates?: ContextEstimate[];
}

export type NodeContextState = 'ok' | 'waiting' | 'restarting' | 'fallback' | 'needs_update';

/** One node's side of the cluster-wide context setting: what its server runs with, what it was asked for, its own memory limit and estimate, and the state. */
export interface NodeContextView {
  state: NodeContextState;
  applied: number;
  asked: number;
  limit: number;
  need: number;
  /** fallback only: the asked value is known not to fit this node's limit (limit and estimate are shown); false: the reason is not known (no estimate). */
  doesNotFit: boolean;
  waiting: number;
  /** fallback only: why (see AssistantContext.reason). */
  reason?: 'oom' | 'start';
}

/**
 * The context line of a cluster node (2.0.141): null when the node published no start-script generation (no service, stale, older version).
 * The setting is cluster-wide but the memory limit is per node, so a node whose limit is too small falls back to 4096 on its own; this says so.
 */
export function nodeContextView(n: NodeModelFields & { stale?: boolean; service?: boolean }): NodeContextView | null {
  if (n.stale || n.service === false || !n.wrapper) return null;
  if (n.wrapper < 3) return { state: 'needs_update', applied: 4096, asked: 0, limit: 0, need: 0, doesNotFit: false, waiting: 0 };
  const applied = n.context_tokens || 0;
  const asked = n.context_asked || 0;
  const est = n.context_estimates?.find((e) => e.tokens === asked);
  const limit = n.memory_limit_bytes || 0;
  const need = est?.need_bytes || 0;
  const waiting = n.context_waiting_requests || 0;
  let state: NodeContextState = 'ok';
  if (n.context_phase === 'fallback') state = 'fallback';
  else if (n.context_phase === 'restarting') state = waiting > 0 ? 'waiting' : 'restarting';
  else if (n.context_phase === 'needs_update') state = 'needs_update';
  return { state, applied, asked, limit, need, doesNotFit: state === 'fallback' && est?.fits === false && limit > 0 && need > 0, waiting, ...(state === 'fallback' && n.context_reason ? { reason: n.context_reason } : {}) };
}

/** GiB to raise a memory limit to so that `needBytes` fits (rounded up), as the server's own hint says it. */
export function raiseToGiB(needBytes: number): number {
  return Math.max(1, Math.ceil(needBytes / 1024 ** 3));
}

export type NodeModelState = 'copying' | 'none' | 'same' | 'different';

/** What a node holds compared with the cluster's current model: copying from a peer, none, the same, or another one. */
export function nodeModelState(n: NodeModelFields): NodeModelState {
  if (n.model_sync === 'running') return 'copying';
  if (!n.model_file) return 'none';
  // A node of an older version publishes no model_current: a present model is not called different.
  return n.model_current === false && n.model_sha256 ? 'different' : 'same';
}

export function verdictTone(v?: string): CheckTone {
  switch (v) {
    case 'ok': return 'ok';
    case 'weak': return 'warn';
    case 'failed': return 'danger';
    case 'running': return 'running';
    default: return 'neutral';
  }
}

export type CheckTone = 'ok' | 'warn' | 'danger' | 'neutral' | 'running';

export function checkTone(c: ModelCheck | null | undefined): CheckTone {
  if (!c) return 'neutral';
  if (c.running) return 'running';
  switch (c.verdict) {
    case 'ok': return 'ok';
    case 'weak': return 'warn';
    case 'failed': return 'danger';
    default: return 'neutral';
  }
}
