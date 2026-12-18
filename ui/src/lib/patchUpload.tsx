// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Patch upload manager (System and Cluster -> Update). The upload lives in the app shell (root layout), not in the page component: navigating
// inside the app does not interrupt the upload, a small progress indicator (PatchUploadIndicator) shows on every page, and a notice appears when done.
// The package is sent to the update service in chunks (8 MB) and each chunk is written to disk there. If the connection drops the chunk is retried; if the tab closes
// or the page reloads, selecting the same file again resumes the upload from the server's offset (name + size + SHA-256 of the file's first 1 MB).
// While an upload runs, the browser warns before the tab is closed or reloaded.
// If the update service is too old to support chunked upload (updater_outdated or 404) the package goes via the legacy single-request path (POST /upload);
// progress and background continuation are the same, only a broken upload cannot be resumed (it starts over).

import React, { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState } from 'react';
import { useI18n } from '@/i18n';
import { useToast } from '@/components/ui/Toast';
import { CSRF_HEADER, readCsrfToken } from '@/lib/csrf';
import { hasNativeSha256, sha256Hex } from '@/lib/sha256';
import { errorCode } from '@/components/settings/patchTypes';
import type { PatchRecord } from '@/components/settings/patchTypes';

export const PATCH_API = '/api/v1/admin/patches';
const CHUNK_BYTES = 8 << 20;
/** If a connection cannot be made for this long the upload is considered "paused" (the server keeps a partial file for 1 hour). */
const RETRY_FOR_MS = 15 * 60 * 1000;
const BACKOFF_MS = [1000, 2000, 4000, 8000, 15000, 30000];

/** An upload known to the update service (GET /uploads). */
export interface ServerUpload {
  id: string;
  kind: 'chunked' | 'stream';
  filename: string;
  size: number;
  received: number;
  started_by: string;
  started_at: string;
  last_activity: string;
  state: 'receiving' | 'verifying' | 'done' | 'failed';
  active: boolean;
  expires_at?: string;
  patch_id?: string;
  error?: string;
  message?: string;
}

interface UploadLimits {
  chunk_max_bytes: number;
  head_bytes: number;
  max_upload_bytes: number;
  idle_timeout_seconds: number;
  expire_seconds: number;
}

type UploadPhase = 'preparing' | 'uploading' | 'retrying' | 'verifying' | 'done' | 'failed' | 'cancelled';

interface UploadJob {
  key: number;
  uploadId: string;
  filename: string;
  size: number;
  /** Bytes the server confirmed as written to disk. */
  sent: number;
  /** Part of the chunk being sent that has gone out so far. */
  inflight: number;
  phase: UploadPhase;
  /** Where a resumed partial upload left off. */
  resumedFrom: number;
  /** patch.err.* code (on failure). */
  error: string;
  /** upload_busy: the upload holding the upload slot (another admin's). */
  holder: ServerUpload | null;
  patchId: string;
  /** Old update service: the package is sent in a single request (not resumable). */
  legacy: boolean;
}

interface Res<T> {
  status: number;
  body: T | null;
  code: string;
}

interface UploadResp {
  upload?: ServerUpload;
  resumed?: boolean;
  received?: number;
  patch?: PatchRecord;
  limits?: UploadLimits;
  uploads?: ServerUpload[];
  error?: string;
}

const ACTIVE: UploadPhase[] = ['preparing', 'uploading', 'retrying', 'verifying'];

export function isUploading(job: UploadJob | null): boolean {
  return !!job && ACTIVE.includes(job.phase);
}

export function uploadPct(job: UploadJob): number {
  if (job.size <= 0) return 0;
  return Math.min(100, Math.floor(((job.sent + job.inflight) / job.size) * 100));
}

function codeOf(status: number, data: unknown): string {
  if (status >= 200 && status < 300) return '';
  const raw = data && typeof (data as { error?: unknown }).error === 'string' ? (data as { error: string }).error : '';
  if (raw) return raw;
  if (status === 0) return 'network';
  if (status === 401 || status === 403) return 'forbidden';
  if (status === 413) return 'too_large';
  return 'internal';
}

function unauthorized(status: number) {
  if (status === 401 && typeof window !== 'undefined') window.dispatchEvent(new CustomEvent('qubesight:unauthorized'));
}

/** JSON request (installCsrfFetch adds the CSRF header). */
export async function patchJson<T>(method: string, path: string, body?: unknown): Promise<Res<T>> {
  try {
    const res = await fetch(path, {
      method,
      credentials: 'include',
      cache: 'no-store',
      headers: body !== undefined ? { 'Content-Type': 'application/json' } : undefined,
      body: body !== undefined ? JSON.stringify(body) : undefined,
    });
    let data: unknown = null;
    try {
      data = await res.json();
    } catch {
      /* no body / not JSON */
    }
    unauthorized(res.status);
    return { status: res.status, body: data as T, code: codeOf(res.status, data) };
  } catch {
    return { status: 0, body: null, code: 'network' };
  }
}

interface RunCtl {
  key: number;
  cancelled: boolean;
  xhr: XMLHttpRequest | null;
  wake: (() => void) | null;
  /** 2.0.140: the package is the official build for a source install (same version allowed; the server only honours it on source builds). */
  sourceSwitch?: boolean;
}

/** Sends an opened XHR with a body and returns its result (fetch gives no upload progress). */
function sendXhr<T>(ctl: RunCtl, xhr: XMLHttpRequest, body: Blob, onProgress: (n: number) => void): Promise<Res<T>> {
  return new Promise((resolve) => {
    ctl.xhr = xhr;
    xhr.withCredentials = true;
    xhr.setRequestHeader('Content-Type', 'application/octet-stream');
    const token = readCsrfToken();
    if (token) xhr.setRequestHeader(CSRF_HEADER, token);
    xhr.upload.onprogress = (e) => onProgress(e.loaded);
    xhr.onload = () => {
      let data: unknown = null;
      try {
        data = JSON.parse(xhr.responseText);
      } catch {
        /* not JSON */
      }
      unauthorized(xhr.status);
      resolve({ status: xhr.status, body: data as T, code: codeOf(xhr.status, data) });
    };
    xhr.onerror = () => resolve({ status: 0, body: null, code: 'network' });
    xhr.ontimeout = () => resolve({ status: 0, body: null, code: 'network' });
    xhr.onabort = () => resolve({ status: 0, body: null, code: 'aborted' });
    xhr.send(body);
  });
}

/** Sends one chunk. */
function putChunk(ctl: RunCtl, id: string, offset: number, blob: Blob, sha: string, onProgress: (n: number) => void): Promise<Res<UploadResp>> {
  const xhr = new XMLHttpRequest();
  xhr.open('PUT', `${PATCH_API}/uploads/${encodeURIComponent(id)}?offset=${offset}`);
  xhr.timeout = 15 * 60 * 1000;
  if (sha) xhr.setRequestHeader('X-Chunk-SHA256', sha);
  return sendXhr<UploadResp>(ctl, xhr, blob, onProgress);
}

/** Legacy single-request upload: the whole package goes in one request and the server verifies while reading (update services older than chunked upload). */
function postWhole(ctl: RunCtl, file: File, sha: string, onProgress: (n: number) => void, onSent: () => void): Promise<Res<PatchRecord>> {
  const xhr = new XMLHttpRequest();
  const qs = [sha ? `sha256=${encodeURIComponent(sha)}` : ''].filter(Boolean).join('&');
  xhr.open('POST', `${PATCH_API}/upload${qs ? `?${qs}` : ''}`);
  xhr.setRequestHeader('X-Patch-Filename', file.name.replace(/[^\x20-\x7e]/g, '_').slice(0, 150));
  xhr.upload.onload = onSent;
  return sendXhr<PatchRecord>(ctl, xhr, file, onProgress);
}

function sleep(ctl: RunCtl, ms: number): Promise<void> {
  return new Promise((resolve) => {
    const id = setTimeout(() => {
      ctl.wake = null;
      resolve();
    }, ms);
    ctl.wake = () => {
      clearTimeout(id);
      ctl.wake = null;
      resolve();
    };
  });
}

/** Responses where retrying is pointless (because of the file, permission or upload state). */
const FATAL = new Set([
  'upload_busy', 'upload_preempted', 'upload_cancelled', 'not_found', 'upload_head_mismatch', 'upload_conflict', 'forbidden', 'too_large',
  'bad_request', 'length_required', 'disk_full', 'updater_not_configured', 'updater_outdated', 'aborted',
]);

interface Ctx {
  job: UploadJob | null;
  busy: boolean;
  /** While the Patch Management page is open the progress is shown there; the corner indicator is hidden. */
  inlineVisible: boolean;
  start: (file: File, sha256: string, opts?: { sourceSwitch?: boolean }) => boolean;
  cancel: () => Promise<void>;
  dismiss: () => void;
  registerInline: () => () => void;
}

const UploadContext = createContext<Ctx>({
  job: null,
  busy: false,
  inlineVisible: false,
  start: () => false,
  cancel: async () => {},
  dismiss: () => {},
  registerInline: () => () => {},
});

let keySeq = 0;

export function PatchUploadProvider({ children }: { children: React.ReactNode }) {
  const { t } = useI18n();
  const toast = useToast();
  const [job, setJob] = useState<UploadJob | null>(null);
  const [inlineCount, setInlineCount] = useState(0);
  const jobRef = useRef<UploadJob | null>(null);
  const ctlRef = useRef<RunCtl | null>(null);
  const paintedAt = useRef(0);
  const inlineRef = useRef(0);

  // Progress events arrive often: redrawn immediately only when the phase or confirmed bytes change, at most 4/s for in-chunk progress.
  const update = useCallback((patch: Partial<UploadJob>, force = false) => {
    const cur = jobRef.current;
    if (!cur) return;
    const next = { ...cur, ...patch };
    jobRef.current = next;
    const now = Date.now();
    if (force || next.phase !== cur.phase || next.sent !== cur.sent || now - paintedAt.current > 250) {
      paintedAt.current = now;
      setJob(next);
    }
  }, []);

  const errText = useCallback((code: string) => t(`patch.err.${errorCode(code)}`), [t]);

  const run = useCallback(async (ctl: RunCtl, file: File, sha: string) => {
    const alive = () => ctlRef.current === ctl && !ctl.cancelled;
    const fail = (code: string, holder: ServerUpload | null = null) => {
      if (!alive()) return;
      update({ phase: 'failed', error: code, holder, inflight: 0 }, true);
      if (inlineRef.current === 0) toast(t('patch.upload.failedToast', { reason: errText(code) }), 'error');
    };
    const finish = async (patchId: string) => {
      if (!alive()) return;
      // Source -> official switch (offline path): the staged package is marked by an explicit admin call after the normal upload; the server
      // runs the schema pre-check here and deletes the package when it refuses (422).
      if (ctl.sourceSwitch) {
        const mk = await patchJson<unknown>('POST', `${PATCH_API}/${encodeURIComponent(patchId)}/source-switch`);
        if (!alive()) return;
        if (mk.status !== 200) return fail(mk.code || 'source_switch_refused');
      }
      update({ phase: 'done', patchId, sent: file.size, inflight: 0 }, true);
      toast(t('patch.upload.doneToast', { id: patchId }), 'success');
    };

    const lim = await patchJson<UploadResp>('GET', `${PATCH_API}/uploads`);
    if (!alive()) return;
    // The update service (or control-plane) is too old: no chunked upload, the package goes via the legacy single-request path.
    if (lim.code === 'updater_outdated' || lim.status === 404 || lim.status === 405) {
      update({ phase: 'uploading', legacy: true }, true);
      const res = await postWhole(ctl, file, sha, (n) => update({ inflight: n }), () => update({ phase: 'verifying', sent: file.size, inflight: 0 }, true));
      ctl.xhr = null;
      if (!alive()) return;
      if (res.status === 201 && res.body?.id) return finish(res.body.id);
      return fail(res.code);
    }
    if (lim.status !== 200) return fail(lim.code);
    const limits = lim.body?.limits;
    const headBytes = limits?.head_bytes && limits.head_bytes > 0 ? limits.head_bytes : 1 << 20;
    const chunkBytes = Math.max(64 << 10, Math.min(CHUNK_BYTES, limits?.chunk_max_bytes || CHUNK_BYTES));
    if (limits?.max_upload_bytes && file.size > limits.max_upload_bytes) return fail('too_large');

    let head: string;
    try {
      head = await sha256Hex(await file.slice(0, Math.min(file.size, headBytes)).arrayBuffer());
    } catch {
      return fail('internal');
    }
    if (!alive()) return;
    const created = await patchJson<UploadResp>('POST', `${PATCH_API}/uploads`, {
      filename: file.name.slice(0, 150), size: file.size, head_sha256: head, sha256: sha || undefined, 
    });
    if (!alive()) return;
    if ((created.status !== 200 && created.status !== 201) || !created.body?.upload) {
      return fail(created.code, created.body?.upload || null);
    }
    let up = created.body.upload;
    let offset = up.received;
    update({ uploadId: up.id, sent: offset, resumedFrom: created.body.resumed ? offset : 0, phase: 'uploading' }, true);

    let failingSince = 0;
    let attempt = 0;
    let resyncs = 0;
    let hashRetries = 0;
    let completeTries = 0;
    const transient = async (): Promise<boolean> => {
      if (!failingSince) failingSince = Date.now();
      if (Date.now() - failingSince > RETRY_FOR_MS) {
        fail('upload_network');
        return false;
      }
      update({ phase: 'retrying', inflight: 0 }, true);
      await sleep(ctl, BACKOFF_MS[Math.min(attempt++, BACKOFF_MS.length - 1)]);
      return alive();
    };

    while (alive()) {
      // ---- completion: signature and digests are verified in the update service ----
      if (up.state === 'verifying' || offset >= file.size) {
        update({ phase: 'verifying', sent: file.size, inflight: 0 }, true);
        if (up.state !== 'verifying') {
          const res = await patchJson<UploadResp>('POST', `${PATCH_API}/uploads/${encodeURIComponent(up.id)}/complete`);
          if (!alive()) return;
          if (res.status === 201 && res.body?.patch) return finish(res.body.patch.id);
          if (res.code === 'upload_incomplete') {
            offset = typeof res.body?.received === 'number' ? res.body.received : 0;
            up = { ...up, state: 'receiving' };
            update({ phase: 'uploading', sent: offset }, true);
            continue;
          }
          // If the response was lost or verification is already running, the result is polled below; permanent errors (package rejected, disk full) are shown immediately.
          const pending = res.code === 'upload_verifying' || res.status === 0 || (res.status >= 500 && res.code !== 'disk_full');
          if (!pending || ++completeTries > 5) return fail(res.code);
        }
        // Verification is running or the response was lost: read the result from the upload record (verification runs to the end even if the client leaves).
        failingSince = Date.now();
        for (;;) {
          await sleep(ctl, 2000);
          if (!alive()) return;
          const g = await patchJson<UploadResp>('GET', `${PATCH_API}/uploads/${encodeURIComponent(up.id)}`);
          if (!alive()) return;
          const st = g.body?.upload;
          if (g.status === 200 && st) {
            failingSince = Date.now();
            if (st.state === 'done' && st.patch_id) return finish(st.patch_id);
            if (st.state === 'failed') return fail(st.error || 'internal');
            if (st.state === 'receiving') {
              up = st;
              offset = st.received;
              break;
            }
            continue;
          }
          if (g.status === 404) return fail('not_found');
          if (Date.now() - failingSince > RETRY_FOR_MS) return fail('upload_network');
        }
        continue;
      }

      // ---- one chunk ----
      const end = Math.min(file.size, offset + chunkBytes);
      const blob = file.slice(offset, end);
      let chunkSha = '';
      if (hasNativeSha256()) {
        try {
          chunkSha = await sha256Hex(await blob.arrayBuffer());
        } catch {
          chunkSha = '';
        }
      }
      if (!alive()) return;
      const r = await putChunk(ctl, up.id, offset, blob, chunkSha, (n) => update({ inflight: n }));
      ctl.xhr = null;
      if (!alive()) return;
      if (r.status === 200 && r.body?.upload) {
        up = r.body.upload;
        offset = up.received;
        failingSince = 0;
        attempt = 0;
        update({ sent: offset, inflight: 0, phase: 'uploading' }, true);
        continue;
      }
      if (r.code === 'upload_offset' || r.code === 'upload_incomplete') {
        if (++resyncs > 20) return fail('upload_offset');
        offset = typeof r.body?.received === 'number' ? r.body.received : offset;
        update({ sent: offset, inflight: 0, phase: 'uploading' }, true);
        continue;
      }
      if (r.code === 'upload_verifying' || r.code === 'upload_closed') {
        up = { ...up, state: 'verifying' };
        continue;
      }
      if (r.code === 'upload_chunk_hash' && ++hashRetries <= 3) continue;
      if (FATAL.has(r.code) || r.code === 'upload_chunk_hash') return fail(r.code, r.body?.upload || null);
      // Network drop, idle, service restarting: the same chunk is resent (the server accepts a duplicate chunk harmlessly).
      if (!(await transient())) return;
    }
  }, [update, toast, t, errText]);

  const start = useCallback((file: File, sha256: string, opts?: { sourceSwitch?: boolean }) => {
    if (isUploading(jobRef.current)) return false;
    const ctl: RunCtl = { key: ++keySeq, cancelled: false, xhr: null, wake: null, sourceSwitch: opts?.sourceSwitch };
    ctlRef.current = ctl;
    const j: UploadJob = {
      key: ctl.key, uploadId: '', filename: file.name, size: file.size, sent: 0, inflight: 0, phase: 'preparing', resumedFrom: 0, error: '', holder: null, patchId: '', legacy: false,
    };
    jobRef.current = j;
    setJob(j);
    void run(ctl, file, sha256);
    return true;
  }, [run]);

  const cancel = useCallback(async () => {
    const cur = jobRef.current;
    const ctl = ctlRef.current;
    if (!cur || !isUploading(cur) || cur.phase === 'verifying') return;
    if (ctl) {
      ctl.cancelled = true;
      ctl.xhr?.abort();
      ctl.wake?.();
    }
    update({ phase: 'cancelled', inflight: 0 }, true);
    if (cur.uploadId) await patchJson('DELETE', `${PATCH_API}/uploads/${encodeURIComponent(cur.uploadId)}`);
  }, [update]);

  const dismiss = useCallback(() => {
    if (isUploading(jobRef.current)) return;
    jobRef.current = null;
    setJob(null);
  }, []);

  const registerInline = useCallback(() => {
    inlineRef.current += 1;
    setInlineCount(inlineRef.current);
    return () => {
      inlineRef.current -= 1;
      setInlineCount(inlineRef.current);
    };
  }, []);

  const busy = isUploading(job);

  // If the tab closes or the page reloads the browser asks first (in-app navigation does not interrupt the upload).
  useEffect(() => {
    if (!busy) return;
    const onBeforeUnload = (e: BeforeUnloadEvent) => {
      e.preventDefault();
      e.returnValue = '';
    };
    window.addEventListener('beforeunload', onBeforeUnload);
    return () => window.removeEventListener('beforeunload', onBeforeUnload);
  }, [busy]);

  // A cancelled upload's indicator closes itself shortly after, a completed one after a while.
  const phase = job?.phase;
  const jobKey = job?.key;
  useEffect(() => {
    if (phase !== 'cancelled' && phase !== 'done') return;
    const id = setTimeout(() => {
      if (jobRef.current && jobRef.current.key === jobKey && !isUploading(jobRef.current)) {
        jobRef.current = null;
        setJob(null);
      }
    }, phase === 'cancelled' ? 4000 : 30000);
    return () => clearTimeout(id);
  }, [phase, jobKey]);

  const value = useMemo<Ctx>(() => ({ job, busy, inlineVisible: inlineCount > 0, start, cancel, dismiss, registerInline }),
    [job, busy, inlineCount, start, cancel, dismiss, registerInline]);
  return <UploadContext.Provider value={value}>{children}</UploadContext.Provider>;
}

export function usePatchUpload(): Ctx {
  return useContext(UploadContext);
}
