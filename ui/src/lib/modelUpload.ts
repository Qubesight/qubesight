// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Model upload engine (Settings -> Assistant). The same protocol and the same client behaviour as the signed-patch upload (lib/patchUpload.tsx):
// 8 MiB chunks written to disk on the server, a failed chunk is retried with backoff, an interrupted upload is resumed from the server's offset
// (the same file = same name + size + SHA-256 of its first head_bytes), and after the last chunk the server verifies the whole file (a multi-GB
// SHA-256 takes a while: the phase is "verifying" and is polled to its end, the verification runs on even if this page is gone).
// This file is pure logic: every network, timer and hashing call goes through `UploadDeps`, so scripts/model-upload.test.cjs drives it with fakes.
// `browserDeps()` builds the real ones (fetch for JSON, XMLHttpRequest for chunks because only it reports upload progress).

import { CSRF_HEADER, readCsrfToken } from '@/lib/csrf';
import { hasNativeSha256, sha256Hex } from '@/lib/sha256';
import { MODEL_API, modelErrorCode, type ModelErrBody, type ModelUploadLimits, type ServerModelUpload } from '@/lib/localModel';

export const CHUNK_BYTES = 8 << 20;
/** If the connection cannot be made for this long the upload counts as paused (the server keeps the partial file; see limits.expire_seconds). */
export const RETRY_FOR_MS = 15 * 60 * 1000;
export const BACKOFF_MS = [1000, 2000, 4000, 8000, 15000, 30000];
export const POLL_MS = 2000;

export interface Res {
  status: number;
  body: (ModelErrBody & { upload?: ServerModelUpload; limits?: ModelUploadLimits; resumed?: boolean; model?: unknown }) | null;
  code: string;
}

export interface BlobLike { size?: number; arrayBuffer(): Promise<ArrayBuffer> }
export interface UploadFile { name: string; size: number; slice(start: number, end: number): BlobLike }

/** Stop switch of one run. `pause` keeps the server's partial file, `cancel` deletes it. */
export interface UploadCtl {
  stop: null | 'pause' | 'cancel';
  /** Aborts the chunk in flight (set by the transport). */
  abort?: () => void;
  /** Wakes a sleeping backoff / poll early. */
  wake?: () => void;
}

export interface UploadDeps {
  json(method: string, path: string, body?: unknown): Promise<Res>;
  putChunk(id: string, offset: number, blob: BlobLike, sha: string, onProgress: (n: number) => void, ctl: UploadCtl): Promise<Res>;
  sha256(buf: ArrayBuffer): Promise<string>;
  /** Chunk hashes (X-Chunk-SHA256) need crypto.subtle; without it the header is left out. */
  chunkHash: boolean;
  sleep(ms: number, ctl: UploadCtl): Promise<void>;
  now?: () => number;
  chunkBytes?: number;
  retryForMs?: number;
  backoff?: number[];
  pollMs?: number;
}

export type UploadPhase = 'preparing' | 'uploading' | 'retrying' | 'verifying';

export interface UploadEvents {
  phase?: (p: UploadPhase) => void;
  /** `sent` = bytes the server confirmed; `inflight` = part of the current chunk already on the wire. */
  progress?: (sent: number, inflight: number) => void;
  /** The server already had `from` bytes of this file. */
  resumed?: (from: number) => void;
  /** The server's upload id (known right after the upload is created). */
  started?: (id: string) => void;
}

export type UploadOutcome =
  | { kind: 'done'; model?: unknown }
  | { kind: 'failed'; code: string; body?: Res['body']; res?: Res }
  | { kind: 'paused'; uploadId: string }
  | { kind: 'cancelled' };

/** Responses where a retry is pointless (because of the file, the permission or the upload's state). */
export const FATAL_CODES = new Set([
  'upload_busy', 'upload_preempted', 'cancelled', 'not_found', 'bad_id', 'head_mismatch', 'chunk_conflict', 'chunk_too_large', 'forbidden', 'too_large',
  'bad_request', 'length_required', 'disk_full', 'not_gguf', 'no_models_volume', 'assistant_update_required', 'aborted', 'sha_mismatch', 'refused',
]);

export function isGgufName(name: string): boolean {
  return /\.gguf$/i.test(name.trim());
}

/** Percent of the file that has reached the server (inflight included), 0-100. */
export function uploadPercent(size: number, sent: number, inflight = 0): number {
  if (size <= 0) return 0;
  return Math.max(0, Math.min(100, Math.floor(((sent + inflight) / size) * 100)));
}

const fail = (code: string, res?: Res): UploadOutcome => ({ kind: 'failed', code, body: res?.body ?? undefined, res });

/** Runs (or resumes) the upload of `file` to the end. Never throws; the outcome says what happened. */
export async function runModelUpload(deps: UploadDeps, file: UploadFile, ctl: UploadCtl, on: UploadEvents = {}): Promise<UploadOutcome> {
  const now = deps.now ?? Date.now;
  const retryFor = deps.retryForMs ?? RETRY_FOR_MS;
  const backoff = deps.backoff ?? BACKOFF_MS;
  const pollMs = deps.pollMs ?? POLL_MS;
  let uploadId = '';
  const stopped = (): UploadOutcome | null => {
    if (ctl.stop === 'cancel') return { kind: 'cancelled' };
    if (ctl.stop === 'pause') return { kind: 'paused', uploadId };
    return null;
  };

  if (!isGgufName(file.name)) return fail('not_gguf');
  on.phase?.('preparing');

  let failingSince = 0;
  let attempt = 0;
  // Waits before the next try; null = keep going, an outcome = give up (stopped, or unreachable for too long).
  const transient = async (res: Res): Promise<UploadOutcome | null> => {
    if (!failingSince) failingSince = now();
    if (now() - failingSince > retryFor) return fail('upload_network', res);
    on.phase?.('retrying');
    await deps.sleep(backoff[Math.min(attempt++, backoff.length - 1)], ctl);
    return stopped();
  };
  const okAgain = () => { failingSince = 0; attempt = 0; };
  const isTransient = (r: Res) => !FATAL_CODES.has(r.code) && (r.status === 0 || r.status >= 500 || r.status === 408 || r.code === 'upload_idle' || r.code === 'upload_interrupted');

  // ---- limits ----
  let limits: ModelUploadLimits | undefined;
  for (;;) {
    const lim = await deps.json('GET', `${MODEL_API}/uploads`);
    const s = stopped();
    if (s) return s;
    if (lim.status === 200) { limits = lim.body?.limits; break; }
    if (!isTransient(lim)) return fail(lim.code, lim);
    const g = await transient(lim);
    if (g) return g;
  }
  const headBytes = limits?.head_bytes && limits.head_bytes > 0 ? limits.head_bytes : 1 << 20;
  const chunkBytes = Math.max(64 << 10, Math.min(deps.chunkBytes ?? CHUNK_BYTES, limits?.chunk_max_bytes || CHUNK_BYTES));
  if (limits?.max_upload_bytes && file.size > limits.max_upload_bytes) return fail('too_large');
  if (file.size <= 0) return fail('bad_request');

  let head: string;
  try {
    head = await deps.sha256(await file.slice(0, Math.min(file.size, headBytes)).arrayBuffer());
  } catch {
    return fail('internal');
  }
  let s0 = stopped();
  if (s0) return s0;

  // ---- create or resume ----
  let up: ServerModelUpload;
  for (;;) {
    const created = await deps.json('POST', `${MODEL_API}/uploads`, { filename: file.name.slice(0, 200), size: file.size, head_sha256: head });
    s0 = stopped();
    if (s0) return s0;
    if ((created.status === 200 || created.status === 201) && created.body?.upload) {
      up = created.body.upload;
      if (created.body.resumed && up.received > 0) on.resumed?.(up.received);
      okAgain();
      break;
    }
    if (!isTransient(created)) return fail(created.code, created);
    const g = await transient(created);
    if (g) return g;
  }
  uploadId = up.id;
  on.started?.(uploadId);
  let offset = up.received;
  on.progress?.(offset, 0);
  on.phase?.('uploading');

  let resyncs = 0;
  let hashRetries = 0;
  let completeTries = 0;

  // The server's verification is running (or its answer was lost): read the result from the upload record. Returns an outcome, or null when the
  // record says "receiving" again (offset/up updated) and the loop should send more chunks.
  const waitVerified = async (): Promise<UploadOutcome | null> => {
    on.phase?.('verifying');
    on.progress?.(file.size, 0);
    failingSince = now();
    for (;;) {
      await deps.sleep(pollMs, ctl);
      // Pausing during verification only stops watching; the server finishes the check by itself and the page finds the result in the status.
      const st0 = stopped();
      if (st0) return st0;
      const g = await deps.json('GET', `${MODEL_API}/uploads/${encodeURIComponent(up.id)}`);
      const st1 = stopped();
      if (st1) return st1;
      const cur = g.body?.upload;
      if (g.status === 200 && cur) {
        failingSince = now();
        if (cur.state === 'done') return { kind: 'done' };
        if (cur.state === 'failed') {
          const body = { code: cur.error, error: cur.message, error_en: cur.message_en } as Res['body'];
          return { kind: 'failed', code: cur.error || 'internal', body };
        }
        if (cur.state === 'receiving') { up = cur; offset = cur.received; return null; }
        continue;
      }
      if (g.status === 404) return fail('not_found', g);
      if (now() - failingSince > retryFor) return fail('upload_network', g);
    }
  };

  for (;;) {
    const st = stopped();
    if (st) return st;

    // ---- completion: the server checks every byte, the GGUF header and the SHA-256 ----
    if (up.state === 'verifying' || offset >= file.size) {
      on.phase?.('verifying');
      on.progress?.(file.size, 0);
      if (up.state !== 'verifying') {
        const res = await deps.json('POST', `${MODEL_API}/uploads/${encodeURIComponent(up.id)}/complete`);
        const s1 = stopped();
        if (s1) return s1;
        if (res.status === 200) return { kind: 'done', model: res.body?.model };
        if (res.code === 'incomplete') {
          offset = typeof res.body?.received === 'number' ? res.body.received : 0;
          up = { ...up, state: 'receiving', received: offset };
          on.progress?.(offset, 0);
          on.phase?.('uploading');
          continue;
        }
        // 202 verifying, a lost answer, or a server restart: the result is read from the record below. Permanent refusals are shown at once.
        const pending = res.status === 202 || res.code === 'verifying' || res.code === 'upload_verifying' || res.status === 0 || res.status >= 500;
        if (!pending || ++completeTries > 5) return fail(res.code, res);
      }
      const r = await waitVerified();
      if (r) return r;
      on.phase?.('uploading');
      on.progress?.(offset, 0);
      continue;
    }

    // ---- one chunk ----
    const end = Math.min(file.size, offset + chunkBytes);
    const blob = file.slice(offset, end);
    let sha = '';
    if (deps.chunkHash) {
      try { sha = await deps.sha256(await blob.arrayBuffer()); } catch { sha = ''; }
    }
    const s2 = stopped();
    if (s2) return s2;
    const r = await deps.putChunk(up.id, offset, blob, sha, (n) => on.progress?.(offset, n), ctl);
    const s3 = stopped();
    if (s3) return s3;
    if (r.status === 200 && r.body?.upload) {
      up = r.body.upload;
      offset = up.received;
      okAgain();
      on.progress?.(offset, 0);
      on.phase?.('uploading');
      continue;
    }
    if (r.code === 'offset_mismatch') {
      if (++resyncs > 20) return fail('offset_mismatch', r);
      offset = typeof r.body?.received === 'number' ? r.body.received : offset;
      on.progress?.(offset, 0);
      on.phase?.('uploading');
      continue;
    }
    if (r.code === 'upload_verifying' || r.code === 'upload_closed') {
      up = { ...up, state: 'verifying' };
      continue;
    }
    if (r.code === 'chunk_hash' && ++hashRetries <= 3) continue;
    if (FATAL_CODES.has(r.code) || r.code === 'chunk_hash') return fail(r.code, r);
    // Connection dropped, idle cut, service restarting: the same chunk goes again (the server accepts a repeated chunk harmlessly).
    const g = await transient(r);
    if (g) return g;
  }
}

/** After a page reload: watches an upload the server is already verifying (or that finished meanwhile) until it ends. */
export async function watchVerifying(deps: UploadDeps, id: string, ctl: UploadCtl, onPhase?: (p: UploadPhase) => void): Promise<UploadOutcome> {
  const now = deps.now ?? Date.now;
  const pollMs = deps.pollMs ?? POLL_MS;
  const retryFor = deps.retryForMs ?? RETRY_FOR_MS;
  let since = now();
  onPhase?.('verifying');
  for (;;) {
    const g = await deps.json('GET', `${MODEL_API}/uploads/${encodeURIComponent(id)}`);
    if (ctl.stop) return ctl.stop === 'cancel' ? { kind: 'cancelled' } : { kind: 'paused', uploadId: id };
    const cur = g.body?.upload;
    if (g.status === 200 && cur) {
      since = now();
      if (cur.state === 'done') return { kind: 'done' };
      if (cur.state === 'failed') return { kind: 'failed', code: cur.error || 'internal', body: { code: cur.error, error: cur.message, error_en: cur.message_en } as Res['body'] };
      if (cur.state === 'receiving') return { kind: 'paused', uploadId: id };
    } else if (g.status === 404) return fail('not_found', g);
    else if (now() - since > retryFor) return fail('upload_network', g);
    await deps.sleep(pollMs, ctl);
  }
}

// ---------------------------------------------------------------------------------------------------------------------------------------------------
// Real transport (browser)

function unauthorized(status: number) {
  if (status === 401 && typeof window !== 'undefined') window.dispatchEvent(new CustomEvent('qubesight:unauthorized'));
}

function toRes(status: number, data: unknown): Res {
  const body = (data && typeof data === 'object' ? data : null) as Res['body'];
  return { status, body, code: modelErrorCode(status, body) };
}

export function browserDeps(): UploadDeps {
  return {
    chunkHash: hasNativeSha256(),
    sha256: (buf) => sha256Hex(buf),
    sleep: (ms, ctl) => new Promise<void>((resolve) => {
      const id = setTimeout(() => { ctl.wake = undefined; resolve(); }, ms);
      ctl.wake = () => { clearTimeout(id); ctl.wake = undefined; resolve(); };
    }),
    async json(method, path, body) {
      try {
        const res = await fetch(path, {
          method,
          credentials: 'include',
          cache: 'no-store',
          headers: body !== undefined ? { 'Content-Type': 'application/json' } : undefined,
          body: body !== undefined ? JSON.stringify(body) : undefined,
        });
        let data: unknown = null;
        try { data = await res.json(); } catch { /* no body / not JSON */ }
        unauthorized(res.status);
        return toRes(res.status, data);
      } catch {
        return toRes(0, null);
      }
    },
    putChunk(id, offset, blob, sha, onProgress, ctl) {
      return new Promise<Res>((resolve) => {
        const xhr = new XMLHttpRequest();
        xhr.open('PUT', `${MODEL_API}/uploads/${encodeURIComponent(id)}?offset=${offset}`);
        xhr.timeout = 15 * 60 * 1000;
        xhr.withCredentials = true;
        xhr.setRequestHeader('Content-Type', 'application/octet-stream');
        if (sha) xhr.setRequestHeader('X-Chunk-SHA256', sha);
        const token = readCsrfToken();
        if (token) xhr.setRequestHeader(CSRF_HEADER, token);
        ctl.abort = () => xhr.abort();
        xhr.upload.onprogress = (e) => onProgress(e.loaded);
        xhr.onload = () => {
          let data: unknown = null;
          try { data = JSON.parse(xhr.responseText); } catch { /* not JSON */ }
          unauthorized(xhr.status);
          ctl.abort = undefined;
          resolve(toRes(xhr.status, data));
        };
        xhr.onerror = () => { ctl.abort = undefined; resolve(toRes(0, null)); };
        xhr.ontimeout = () => { ctl.abort = undefined; resolve(toRes(0, null)); };
        xhr.onabort = () => { ctl.abort = undefined; resolve({ status: 0, body: null, code: 'aborted' }); };
        xhr.send(blob as Blob);
      });
    },
  };
}
