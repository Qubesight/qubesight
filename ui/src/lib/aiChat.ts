// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Assistant chat: client for the chat endpoint (POST /api/v1/analysis/chat, SSE), the status query and saved sessions (/api/v1/assistant/sessions).
// On the Assistant page the chat is stored on the server (session_id: "new" or a session id; the client sends only the new question). Inspect panels
// do not store the chat; the history is resent on every turn. The stream is read with fetch + ReadableStream (EventSource does not support POST).

import { useEffect, useState } from 'react';
import { apiMessageText } from './apiError';
import { invalidateRelatedCache } from './cache';

export type Loc = { tr: string; en: string };

export interface ChatReportLink {
  ref: string; title: string; name: string; params: { key: string; value: string }[]; from: string; to: string; group_by?: string;
}

export interface ChatAnswer {
  text: string;
  verdict?: '' | 'benign' | 'suspicious' | 'malicious' | 'needs_more_info';
  confidence?: '' | 'low' | 'medium' | 'high';
  reports: ChatReportLink[];
  llm: { source: string; provider?: string; kind?: string; model?: string };
  usage: { steps: number; tool_calls: number; input_tokens: number; output_tokens: number; ms: number };
}

export interface ChatToolStep {
  id: string; tool: string; args?: Record<string, string>; ok?: boolean; ms?: number; error?: string; report?: ChatReportLink;
  preview?: Record<string, unknown>; done: boolean;
}

export interface ChatProposal {
  proposal_id: number; confirmation_token: string; payload_hash: string; tool: string; expires_at: string;
  summary: { title: Loc; action: 'create' | 'update'; object_type: string; fields: { label: string; /** English field name (written by the server; absent in old records). */ label_en?: string; before?: string; after: string; /** English value (written by the server). */ before_en?: string; after_en?: string }[]; notes?: Loc[] };
}

export interface ChatChangeResult { status: 'applied' | 'cancelled'; proposal_id: number; object_type?: string; object_id?: string; link?: string }

/** Applies or discards the proposed change (confirmation card). */
export async function decideProposal(p: ChatProposal, action: 'apply' | 'cancel'): Promise<ChatChangeResult> {
  const r = await fetch('/api/v1/analysis/chat/confirm', {
    method: 'POST', credentials: 'include', headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ token: p.confirmation_token, payload_hash: p.payload_hash, action }),
  });
  let body: unknown = null;
  try { body = await r.json(); } catch { /* empty */ }
  if (!r.ok) throw new Error(apiMessageText(body) || `HTTP ${r.status}`);
  // Drop the client cache so an object created from the link shows up in lists.
  for (const u of ['/api/v1/guardium/reports/list', '/api/v1/system/reports', '/api/v1/assurance/alert-rules', '/api/v1/reports/deliveries']) invalidateRelatedCache(u);
  return body as ChatChangeResult;
}

type ChatStreamEvent =
  | { type: 'session'; data: { id: string; title: string } }
  | { type: 'status'; data: { phase: string; step?: number; position?: number; waiting_for?: string; waited_s?: number; max_wait_s?: number; node?: string; ahead?: number } }
  | { type: 'evidence'; data: unknown }
  | { type: 'tool_start'; data: { id: string; tool: string; args?: Record<string, string> } }
  | { type: 'tool_end'; data: { id: string; tool: string; ok: boolean; ms?: number; error?: string; report?: ChatReportLink; preview?: Record<string, unknown> } }
  | { type: 'proposal'; data: ChatProposal }
  | { type: 'answer'; data: ChatAnswer }
  | { type: 'error'; data: { message: Loc } }
  | { type: 'done'; data: Record<string, never> };

export interface ChatTurnMessage { role: 'user' | 'assistant'; content: string }

export interface ChatStatus {
  available: boolean; enterprise: boolean; provider?: string; kind?: string; model?: string; mask_literals?: boolean; data_policy?: 'open' | 'smart' | 'strict';
  /** Who answers: the active provider ('external') or, with none active and a model loaded, the built-in local model ('local'). */
  engine?: 'external' | 'local';
  /** engine local: speed the fitness check measured on this server (0/absent = not measured) and the context the server reports (absent = unknown). */
  tokens_per_second?: number; context_tokens?: number;
  /** engine local: what the server's context gate will decide before anyone types. context_needed = the minimum for one short question with one tool call
   *  and the answer; context_ok false = every question would be refused (an unknown context counts as ok); context_message = the server's refusal text with
   *  the numbers (the one wording source). The *_investigate trio is the same for the Investigate chat, whose prompt also carries the evidence. */
  context_needed?: number; context_ok?: boolean; context_message?: Loc;
  context_needed_investigate?: number; context_ok_investigate?: boolean; context_message_investigate?: Loc;
  /** engine local: true when the context numbers come from the model's own tokenizer (false = a rough estimate, the wording says so). */
  context_measured?: boolean;
  /** engine local, what to expect before anyone types. warm: "warm" (the instructions are already evaluated), "warming" (being evaluated now), "asleep" (the model
   *  was unloaded, the cache is lost) or "cold". estimate_basis: "turns" (speeds from real answers), "check" (from the fitness check) or "" (nothing measured: no
   *  estimate is shown). first_answer_seconds: expected time to the first answer of a short question; 0/absent = unknown. */
  prefix_tokens?: number; prefix_measured?: boolean; warm?: 'warm' | 'warming' | 'asleep' | 'cold';
  prompt_tokens_per_second?: number; gen_tokens_per_second?: number; estimate_basis?: 'turns' | 'check' | ''; first_answer_seconds?: number;
  reason?: 'enterprise_required' | 'no_provider' | 'provider_invalid'; message?: Loc;
}

/** Splits SSE text into events; returns the incomplete trailing part. */
export function parseSSE(buf: string): { events: { event: string; data: string }[]; rest: string } {
  const events: { event: string; data: string }[] = [];
  const parts = buf.replace(/\r\n/g, '\n').split('\n\n');
  const rest = parts.pop() ?? '';
  for (const p of parts) {
    let event = 'message';
    const data: string[] = [];
    for (const line of p.split('\n')) {
      if (line.startsWith('event:')) event = line.slice(6).trim();
      else if (line.startsWith('data:')) data.push(line.slice(5).replace(/^ /, ''));
    }
    if (data.length) events.push({ event, data: data.join('\n') });
  }
  return { events, rest };
}

/** Runs one chat turn; onEvent is called as events arrive. An HTTP error (409/429/400) is thrown with the error text. */
export async function streamChat(
  body: { messages: ChatTurnMessage[]; lang: 'tr' | 'en'; investigate?: Record<string, unknown>; session_id?: string },
  onEvent: (e: ChatStreamEvent) => void,
  signal?: AbortSignal,
): Promise<void> {
  const r = await fetch('/api/v1/analysis/chat', {
    method: 'POST', credentials: 'include', signal,
    headers: { 'Content-Type': 'application/json', Accept: 'text/event-stream' },
    body: JSON.stringify(body),
  });
  if (!r.ok || !(r.headers.get('content-type') || '').includes('text/event-stream') || !r.body) {
    let payload: unknown = null;
    try { payload = await r.json(); } catch { /* body is not JSON */ }
    throw new Error(apiMessageText(payload) || `HTTP ${r.status}`);
  }
  const reader = r.body.getReader();
  const dec = new TextDecoder();
  let buf = '';
  let lastAlive = 0;
  for (;;) {
    const { value, done } = await reader.read();
    if (done) break;
    // A running answer the user asked for counts as activity for the idle sign-out (IdleGuard reads this key): a local-model answer can take longer than the
    // idle limit, and the guard, which only sees mouse and keyboard, used to sign the waiting user out and kill the answer (lab, 2.0.141). Every chunk (the server
    // sends a keep-alive comment every 15 s) proves the stream is alive; when the turn ends the normal idle clock runs again.
    if (Date.now() - lastAlive > 5000) {
      lastAlive = Date.now();
      try { localStorage.setItem('qubesight_last_activity', String(lastAlive)); } catch { /* without storage the guard only sees input */ }
    }
    buf += dec.decode(value, { stream: true });
    const { events, rest } = parseSSE(buf);
    buf = rest;
    for (const ev of events) {
      try {
        onEvent({ type: ev.event, data: JSON.parse(ev.data) } as ChatStreamEvent);
      } catch { /* a malformed event is skipped */ }
    }
  }
}

let statusCache: { at: number; v: ChatStatus; warm: boolean } | null = null;

/** Whole minutes for a duration in seconds (never 0: "about 0 min" is no estimate). */
export function etaMinutes(sec: number): number { return Math.max(1, Math.round(sec / 60)); }

/** m:ss for a running turn (under a minute: seconds only). */
export function fmtElapsed(sec: number): string {
  if (sec < 60) return String(sec);
  const m = Math.floor(sec / 60);
  const r = sec % 60;
  return `${m}:${r < 10 ? '0' : ''}${r}`;
}

/**
 * Whether Ask AI is available (an enabled large model + Enterprise). Cached for 30 s. warm (the Ask AI page only): the status call also asks the server to
 * evaluate the chat instructions in the background (warm=1) so the first question does not pay for them; the status carries what the page can expect. The
 * pickers and the other panels do not pass it: only a page that is about to chat warms the model.
 */
export function useChatStatus(opts?: { warm?: boolean; lang?: 'tr' | 'en' }): { status: ChatStatus | null; loading: boolean } {
  const warm = !!opts?.warm;
  const lang = opts?.lang === 'en' ? 'en' : 'tr';
  // A status another panel fetched without warm=1 does not count for a page that has to warm: it would never reach the server.
  const fresh = statusCache && Date.now() - statusCache.at < 30000 && (!warm || statusCache.warm) ? statusCache.v : null;
  const [status, setStatus] = useState<ChatStatus | null>(fresh);
  const [loading, setLoading] = useState(!status);
  const [tick, setTick] = useState(0);
  useEffect(() => {
    if (tick === 0 && status) return undefined;
    let live = true;
    void (async () => {
      try {
        // The first call of the page warms (warm=1); the refreshes while it warms only ask how far it is.
        const q = warm && tick === 0 ? `?warm=1&lang=${lang}` : `?lang=${lang}`;
        const r = await fetch(`/api/v1/analysis/chat/status${q}`, { credentials: 'include' });
        const v = r.ok ? ((await r.json()) as ChatStatus) : ({ available: false, enterprise: false } as ChatStatus);
        if (r.ok && v.available) statusCache = { at: Date.now(), v, warm }; // the disabled state is not cached so it shows up as soon as a provider is enabled
        if (live) setStatus(v);
      } catch {
        if (live && tick === 0) setStatus({ available: false, enterprise: false });
      } finally {
        if (live) setLoading(false);
      }
    })();
    return () => { live = false; };
  }, [tick]); // eslint-disable-line react-hooks/exhaustive-deps
  // While the model warms up the page asks again every 15 s (at most 40 times) so "warming" turns into "ready" without a reload.
  useEffect(() => {
    if (!warm || status?.warm !== 'warming' || tick >= 40) return undefined;
    const id = window.setTimeout(() => setTick((n) => n + 1), 15000);
    return () => window.clearTimeout(id);
  }, [warm, status, tick]);
  return { status, loading };
}

/**
 * "Open in report" URL (Reports -> catalog, template + parameters + range). new=1: the report is saved as a new report under My reports and
 * opened; nt = name suggestion (the user's question, else the tool's title). The name suggestion is capped at 200 characters for the URL.
 */
export function chatReportHref(r: ChatReportLink, question?: string): string {
  const p = new URLSearchParams({ tab: 'catalog', open: r.name, from: r.from, to: r.to });
  for (const x of r.params || []) { p.append('rp', x.key); p.append('rv', x.value); }
  if (r.group_by) p.set('group_by', r.group_by);
  p.set('new', '1');
  const hint = (question || r.title || '').replace(/\s+/g, ' ').trim().slice(0, 200);
  if (hint) p.set('nt', hint);
  return `/reports?${p.toString()}`;
}

// ---- saved sessions (Assistant page) ----

export interface AssistantSession { id: string; title: string; created_at: string; updated_at: string; messages: number }

export interface StoredProposal { proposal_id: number; tool: string; summary: ChatProposal['summary']; expires_at?: string }

export interface StoredMessage {
  id: number;
  role: 'user' | 'assistant';
  content: string;
  created_at: string;
  meta: {
    lang?: string;
    answer?: ChatAnswer;
    steps?: { id: string; tool: string; args?: Record<string, string>; ok?: boolean; ms?: number; error?: string; report?: ChatReportLink }[];
    proposals?: StoredProposal[];
    error?: Loc;
  };
}

async function sessionFetch<T>(url: string, init?: RequestInit): Promise<T> {
  const r = await fetch(url, { credentials: 'include', ...init, headers: { Accept: 'application/json', ...(init?.headers || {}) } });
  let body: unknown = null;
  try { body = await r.json(); } catch { /* empty */ }
  if (!r.ok) throw new Error(apiMessageText(body) || `HTTP ${r.status}`);
  return body as T;
}

const SESSIONS_URL = '/api/v1/assistant/sessions';

export async function listSessions(): Promise<AssistantSession[]> {
  return (await sessionFetch<{ sessions: AssistantSession[] }>(SESSIONS_URL)).sessions || [];
}

export async function getSession(id: string): Promise<{ session: AssistantSession; messages: StoredMessage[] }> {
  return sessionFetch(`${SESSIONS_URL}/${encodeURIComponent(id)}`);
}

export async function deleteSession(id: string): Promise<void> {
  await sessionFetch(`${SESSIONS_URL}/${encodeURIComponent(id)}`, { method: 'DELETE' });
}

/** The server's refusal text when the local model's context cannot hold one question (null = fits, unknown or not the local engine). */
export function chatContextBlock(status: ChatStatus | null | undefined, investigate = false): Loc | null {
  if (!status || status.engine !== 'local') return null;
  return (investigate ? status.context_ok_investigate : status.context_ok) === false ? (investigate ? status.context_message_investigate : status.context_message) ?? null : null;
}

/**
 * What the Investigate panel shows for a chat status. External engine: the chat replaces the assessment (as before the local engine existed). Local engine:
 * the assessment stays exactly as local-only installs have it today, and the chat is added below it only where the local model's context can hold a question
 * (otherwise one line says why). No chat available: the assessment alone.
 */
export type InvestigateLayout = 'chat' | 'summary' | 'summary_chat' | 'summary_blocked';
export function investigateLayout(status: ChatStatus): InvestigateLayout {
  if (!status.available) return 'summary';
  if (status.engine !== 'local') return 'chat';
  return chatContextBlock(status, true) ? 'summary_blocked' : 'summary_chat';
}

let localCtxCache: { at: number; v: ChatStatus } | null = null;

/**
 * The local model's context as the agent and flow pickers need it (GET chat/status?local=1: the context_* fields describe the local model even while an
 * external provider answers the chat). null while loading or when the status cannot be read: nothing is blocked then (the run itself is gated too).
 */
export function useLocalChatContext(): ChatStatus | null {
  const [st, setSt] = useState<ChatStatus | null>(localCtxCache && Date.now() - localCtxCache.at < 30000 ? localCtxCache.v : null);
  useEffect(() => {
    if (st) return undefined;
    let live = true;
    void (async () => {
      try {
        const r = await fetch('/api/v1/analysis/chat/status?local=1', { credentials: 'include' });
        if (!r.ok) return;
        const v = (await r.json()) as ChatStatus;
        localCtxCache = { at: Date.now(), v };
        if (live) setSt(v);
      } catch { /* nothing is blocked when the status cannot be read */ }
    })();
    return () => { live = false; };
  }, []); // eslint-disable-line react-hooks/exhaustive-deps
  return st;
}
