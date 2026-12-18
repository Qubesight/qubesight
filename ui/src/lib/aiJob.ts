// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// AI jobs: a local model can be slow on CPU, so a request is not tied to the lifetime of one HTTP connection.
// startAIJob sends with `Prefer: respond-async`: if the answer is ready quickly it returns directly; otherwise the server returns 202 + a job and
// this helper polls until the job finishes. If the user leaves the page and returns, resumeAIJob finds the job again (the job id is kept in localStorage
// per user + kind + key). There is no overall time limit: the job is awaited while it is alive; stopping it is up to the user (cancelAIJob).

import { fetchWithRetry } from '@/lib/api';
import { currentApiLocale, localizeApiBody } from '@/lib/apiError';

type AIJobState = 'queued' | 'waking' | 'warming' | 'rule' | 'running' | 'done' | 'failed' | 'cancelled';

export interface AIJob {
  id: string;
  kind: string;
  ref?: string;
  state: AIJobState;
  local: boolean;
  queue_position?: number;
  elapsed_seconds: number;
  running_seconds?: number;
  http_status?: number;
  result?: any;
  error?: string;
  error_en?: string;
}

export interface JobOutcome<T = any> {
  ok: boolean;
  status: number;
  data: T | null;
  /** Error text in the user's language (ok=false). */
  error: string;
  cancelled?: boolean;
  /** The job finished or was deleted elsewhere (404): the caller can ask for the result again. */
  gone?: boolean;
}

const AI_JOB_ACTIVE: AIJobState[] = ['queued', 'waking', 'warming', 'rule', 'running'];
const isActiveJob = (j: AIJob | null | undefined) => !!j && AI_JOB_ACTIVE.includes(j.state);

const keyOf = (user: string, kind: string, ref: string) => `qs.aijob.${user || '-'}.${kind}.${ref || '-'}`;

function store(op: 'get' | 'set' | 'del', key: string, val?: string): string | null {
  try {
    if (typeof localStorage === 'undefined') return null;
    if (op === 'get') return localStorage.getItem(key);
    if (op === 'set') localStorage.setItem(key, val || '');
    else localStorage.removeItem(key);
  } catch {
    /* private window: the page still works */
  }
  return null;
}

const sleep = (ms: number, signal?: AbortSignal) =>
  new Promise<void>((resolve) => {
    const t = setTimeout(resolve, ms);
    signal?.addEventListener('abort', () => { clearTimeout(t); resolve(); }, { once: true });
  });

const pickErr = (j: { error?: string; error_en?: string }) => (currentApiLocale() === 'en' ? j.error_en || j.error : j.error) || '';

/** Polls a job until it finishes; onJob is called on every poll. signal: stops polling (the job keeps running on the server). */
async function followAIJob<T = any>(first: AIJob, o: { user?: string; ref?: string; onJob?: (j: AIJob) => void; signal?: AbortSignal; pollMs?: number }): Promise<JobOutcome<T>> {
  const key = keyOf(o.user || '', first.kind, o.ref ?? first.ref ?? '');
  store('set', key, first.id);
  let job = first;
  let fails = 0;
  for (;;) {
    o.onJob?.(job);
    if (!isActiveJob(job)) break;
    await sleep(o.pollMs ?? 2000, o.signal);
    if (o.signal?.aborted) return { ok: false, status: 0, data: null, error: '', cancelled: true };
    const r = await fetchWithRetry<{ job: AIJob }>(`/api/v1/ai/jobs/${encodeURIComponent(first.id)}`, { method: 'GET', useCache: false, bypassCache: true, timeoutMs: 15000, signal: o.signal, maxRetries: 0 });
    if (o.signal?.aborted) return { ok: false, status: 0, data: null, error: '', cancelled: true };
    if (r.status === 404) {
      store('del', key);
      return { ok: false, status: 404, data: null, error: pickErr({ error: 'iş bulunamadı (süresi dolmuş olabilir)', error_en: 'job not found (it may have expired)' }), gone: true };
    }
    if (!r.ok || !r.data?.job) {
      // transient network/server outage (a node may be restarting): keep polling; give up if it is persistent
      if (++fails >= 15) return { ok: false, status: r.status, data: null, error: r.error || `HTTP ${r.status}` };
      continue;
    }
    fails = 0;
    job = r.data.job;
  }
  store('del', key);
  if (job.state === 'cancelled') return { ok: false, status: 499, data: null, error: pickErr(job), cancelled: true };
  const status = job.http_status || (job.state === 'done' ? 200 : 500);
  if (job.state === 'done' && status < 400) return { ok: true, status, data: localizeApiBody(job.result) as T, error: '' };
  const body = job.result && typeof job.result === 'object' ? (localizeApiBody(job.result) as any) : null;
  return { ok: false, status, data: (body as T) ?? null, error: pickErr(job) || String(body?.error || '') || `HTTP ${status}` };
}

/** Sends the request in job mode: a ready result returns directly, otherwise a job is created and polled until done. */
export async function startAIJob<T = any>(o: {
  method?: string;
  url: string;
  body?: unknown;
  kind: string;
  ref?: string;
  user?: string;
  signal?: AbortSignal;
  onJob?: (j: AIJob | null) => void;
  pollMs?: number;
}): Promise<JobOutcome<T>> {
  const r = await fetchWithRetry<any>(o.url, {
    method: o.method || 'POST',
    headers: { 'Content-Type': 'application/json', Prefer: 'respond-async' },
    body: o.body !== undefined ? JSON.stringify(o.body) : undefined,
    maxRetries: 0,
    timeoutMs: 150000, // the server either answers directly or returns 202 before this (<=100 s)
    signal: o.signal,
  });
  if (o.signal?.aborted) return { ok: false, status: 0, data: null, error: '', cancelled: true };
  if (r.ok && r.status === 202 && r.data?.job) {
    return followAIJob<T>(r.data.job as AIJob, { user: o.user, ref: o.ref, onJob: o.onJob, signal: o.signal, pollMs: o.pollMs });
  }
  if (!r.ok) return { ok: false, status: r.status, data: null, error: r.error || `HTTP ${r.status}` };
  return { ok: true, status: r.status, data: r.data as T, error: '' };
}

/** On return to the page: reconnects if a job is stored for this user + kind + key (else null). */
export async function resumeAIJob<T = any>(o: { kind: string; ref?: string; user?: string; signal?: AbortSignal; onJob?: (j: AIJob) => void; pollMs?: number }): Promise<JobOutcome<T> | null> {
  const key = keyOf(o.user || '', o.kind, o.ref ?? '');
  const id = store('get', key);
  if (!id) return null;
  const r = await fetchWithRetry<{ job: AIJob }>(`/api/v1/ai/jobs/${encodeURIComponent(id)}`, { method: 'GET', useCache: false, bypassCache: true, timeoutMs: 15000, signal: o.signal, maxRetries: 0 });
  if (r.status === 404) { store('del', key); return null; }
  if (!r.ok || !r.data?.job) return null;
  return followAIJob<T>(r.data.job, { user: o.user, ref: o.ref, onJob: o.onJob, signal: o.signal, pollMs: o.pollMs });
}

export async function cancelAIJob(id: string): Promise<void> {
  await fetchWithRetry(`/api/v1/ai/jobs/${encodeURIComponent(id)}/cancel`, { method: 'POST', maxRetries: 0, timeoutMs: 15000 });
}

/** Asks for the rule-based result; returns the job as the server now sees it (state `rule`), or null when the request failed. */
export async function ruleNowAIJob(id: string): Promise<AIJob | null> {
  const r = await fetchWithRetry<{ job: AIJob }>(`/api/v1/ai/jobs/${encodeURIComponent(id)}/rule-now`, { method: 'POST', maxRetries: 0, timeoutMs: 15000 });
  return r.ok && r.data?.job ? r.data.job : null;
}

export function mmss(sec: number): string {
  const s = Math.max(0, Math.floor(sec || 0));
  return `${String(Math.floor(s / 60)).padStart(2, '0')}:${String(s % 60).padStart(2, '0')}`;
}
