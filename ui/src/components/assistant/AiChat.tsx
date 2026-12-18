// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Assistant chat with the language model (Assistant page and Dashboards -> Security -> Investigate). The model calls QubeSight's read-only
// tools with the user's own permissions; every step shows as a row (running a report...), the answer is drawn as Markdown and reports
// come with an "Open in report" link. persist (Assistant page): the chat is written to a server session, an opened session's history
// arrives through `initial` and the client sends only the new question. Without persist (Investigate) nothing is stored and the history
// is sent again on every turn. The page does not scroll: the message list scrolls itself.

import React, { useEffect, useRef, useState } from 'react';
import Link from 'next/link';
import { useAuth } from '@/lib/auth';
import { useRouter } from 'next/navigation';
import { AlertTriangle, Bot, CheckCircle2, CircleDashed, FileText, Loader2, Send, ShieldAlert, ShieldCheck, ShieldQuestion, Square, User, XCircle } from 'lucide-react';
import { useI18n } from '@/i18n';
import { fmtFixed, fmtNum } from '@/lib/format';
import StatusBadge, { type BadgeTone } from '@/components/ui/StatusBadge';
import InfoHint from '@/components/ui/InfoHint';
import ChatMarkdown from '@/components/assistant/ChatMarkdown';
import { nodeWord } from '@/lib/nodeWord';
import { chatContextBlock, chatReportHref, decideProposal, etaMinutes, fmtElapsed, streamChat, type ChatAnswer, type ChatChangeResult, type ChatProposal, type ChatReportLink, type ChatStatus, type ChatToolStep, type ChatTurnMessage, type Loc, type StoredMessage, type StoredProposal } from '@/lib/aiChat';

type UIMsg =
  | { role: 'user'; text: string; hidden?: boolean }
  | { role: 'assistant'; steps: ChatToolStep[]; answer?: ChatAnswer; error?: string; pending: boolean; phase?: number; stage?: string; queue?: ChatQueue; proposals?: ChatProposal[]; stored?: StoredProposal[] };

/** Stored session messages to screen messages (proposals are read-only: their confirmation token is not stored). */
function fromStored(list: StoredMessage[], locale: string): UIMsg[] {
  return list.map((m): UIMsg => {
    if (m.role === 'user') return { role: 'user', text: m.content };
    const meta = m.meta || {};
    const err = meta.error ? (locale === 'en' ? meta.error.en : meta.error.tr) : undefined;
    return {
      role: 'assistant', pending: false, answer: meta.answer, error: err, stored: meta.proposals,
      steps: (meta.steps || []).map((x) => ({ ...x, done: true })),
    };
  });
}

const VERDICT: Record<string, { tone: BadgeTone; icon: React.ElementType }> = {
  benign: { tone: 'ok', icon: ShieldCheck }, suspicious: { tone: 'warn', icon: ShieldAlert }, malicious: { tone: 'danger', icon: ShieldAlert },
  needs_more_info: { tone: 'neutral', icon: ShieldQuestion },
};

interface AiChatProps {
  status: ChatStatus | null;
  /** Investigate context: the chat is about this event (the server collects the evidence). */
  investigate?: Record<string, unknown>;
  /** First message sent automatically when the component opens (Investigate: "Investigate this event"); not shown to the user. */
  autoPrompt?: string;
  onEvidence?: (ev: unknown) => void;
  onRef?: (id: string) => void;
  activeRef?: string | null;
  suggestions?: string[];
  className?: string;
  /** The chat is written to a server session (Assistant page). */
  persist?: boolean;
  /** The opened stored session (persist): id and history. */
  sessionId?: string | null;
  initial?: StoredMessage[];
  /** Called when the server opens a new session (first question). */
  onSession?: (s: { id: string; title: string }) => void;
  /** Called when a turn ends (so the session list refreshes). */
  onTurnDone?: () => void;
  /** Content shown while there are no messages (Assistant: the daily briefing); replaces the default intro. */
  empty?: React.ReactNode;
}

export default function AiChat({ status, investigate, autoPrompt, onEvidence, onRef, activeRef, suggestions, className, persist, sessionId, initial, onSession, onTurnDone, empty }: AiChatProps) {
  const { t, locale } = useI18n();
  const router = useRouter();
  const { user } = useAuth();
  const isAdmin = user?.role === 'admin';
  const [msgs, setMsgs] = useState<UIMsg[]>(() => (initial ? fromStored(initial, locale) : []));
  const sessionRef = useRef<string | null>(sessionId ?? null);
  const [input, setInput] = useState('');
  const [busy, setBusy] = useState(false);
  const [secs, setSecs] = useState(0);
  const abortRef = useRef<AbortController | null>(null);
  const listRef = useRef<HTMLDivElement | null>(null);
  const started = useRef(false);
  const L = (l?: Loc) => (l ? (locale === 'en' ? l.en : l.tr) : '');
  // The local model's context cannot hold one question: the server said so in the status, before anyone types (the send box is off, the text is the server's).
  const ctxBlockText = L(chatContextBlock(status, !!investigate) ?? undefined);

  useEffect(() => {
    if (!busy) return undefined;
    setSecs(0);
    const id = window.setInterval(() => setSecs((n) => n + 1), 1000);
    return () => window.clearInterval(id);
  }, [busy]);
  useEffect(() => {
    const el = listRef.current;
    if (el) el.scrollTop = el.scrollHeight;
  }, [msgs]);
  useEffect(() => () => abortRef.current?.abort(), []);

  const history = (list: UIMsg[]): ChatTurnMessage[] => {
    const out: ChatTurnMessage[] = [];
    for (const m of list) {
      if (m.role === 'user') out.push({ role: 'user', content: m.text });
      else if (m.answer?.text) out.push({ role: 'assistant', content: m.answer.text });
      else if (out.length && out[out.length - 1].role === 'user') out.pop(); // unanswered turn: its question leaves the history too
    }
    return out;
  };

  const send = async (text: string, hidden = false) => {
    const q = text.trim();
    if (!q || busy || ctxBlockText) return;
    const withQ: UIMsg[] = [...msgs, { role: 'user', text: q, hidden }];
    const base: UIMsg[] = [...withQ, { role: 'assistant', steps: [], pending: true }];
    setMsgs(base);
    setInput('');
    setBusy(true);
    const ctrl = new AbortController();
    abortRef.current = ctrl;
    const patch = (fn: (m: Extract<UIMsg, { role: 'assistant' }>) => Extract<UIMsg, { role: 'assistant' }>) =>
      setMsgs((cur) => {
        const next = [...cur];
        const last = next[next.length - 1];
        if (last && last.role === 'assistant') next[next.length - 1] = fn(last);
        return next;
      });
    try {
      const lang: 'tr' | 'en' = locale === 'en' ? 'en' : 'tr';
      const body = persist
        ? { messages: [{ role: 'user' as const, content: q }], lang, session_id: sessionRef.current || 'new' }
        : { messages: history(withQ), lang, investigate };
      await streamChat(body, (e) => {
        switch (e.type) {
          case 'session':
            sessionRef.current = e.data.id;
            onSession?.(e.data);
            break;
          case 'status':
            patch((m) => ({
              ...m,
              phase: e.data.step ?? m.phase,
              stage: e.data.phase,
              queue: e.data.phase === 'queued' ? { position: e.data.position || 1, waiting_for: e.data.waiting_for || 'request', waited_s: e.data.waited_s || 0, max_wait_s: e.data.max_wait_s || 0, node: e.data.node || '', ahead: e.data.ahead || e.data.position || 1 } : undefined,
            }));
            break;
          case 'evidence':
            onEvidence?.(e.data);
            break;
          case 'tool_start':
            patch((m) => ({ ...m, steps: [...m.steps, { ...e.data, done: false }] }));
            break;
          case 'tool_end':
            patch((m) => ({ ...m, steps: m.steps.some((s) => s.id === e.data.id) ? m.steps.map((s) => (s.id === e.data.id ? { ...s, ...e.data, done: true } : s)) : [...m.steps, { ...e.data, done: true }] }));
            break;
          case 'proposal':
            patch((m) => ({ ...m, proposals: [...(m.proposals || []), e.data] }));
            break;
          case 'answer':
            patch((m) => ({ ...m, answer: e.data, pending: false }));
            break;
          case 'error':
            patch((m) => ({ ...m, error: L(e.data.message), pending: false }));
            break;
          default:
        }
      }, ctrl.signal);
      patch((m) => (m.pending ? { ...m, pending: false, error: m.answer ? undefined : t('aichat.noAnswer') } : m));
    } catch (err) {
      const aborted = ctrl.signal.aborted;
      patch((m) => ({ ...m, pending: false, error: aborted ? t('aichat.stopped') : (err as Error).message || t('aichat.failed') }));
    } finally {
      setBusy(false);
      abortRef.current = null;
      if (persist) onTurnDone?.();
    }
  };

  useEffect(() => {
    if (autoPrompt && status?.available && !started.current) {
      started.current = true;
      // The local model is slow (minutes per answer): the prepared question waits in the box until the user presses Send.
      if (status.engine === 'local') { if (!ctxBlockText) setInput(autoPrompt); }
      else void send(autoPrompt, true);
    }
  }, [autoPrompt, status?.available]); // eslint-disable-line react-hooks/exhaustive-deps

  // Report name hint: the user question behind this answer (the last visible user message before it).
  const openReport = (r: ChatReportLink, question?: string) => router.push(chatReportHref(r, question));

  if (!status) {
    return <p className="p-4 text-xs text-muted" data-testid="aichat-loading">{t('aichat.checking')}</p>;
  }
  if (!status.available) {
    return (
      <div className={`border-t border-border p-4 text-sm space-y-2 ${className || ''}`} data-testid="aichat-disabled">
        <p className="font-medium text-foreground">{t('aichat.disabledTitle')}</p>
        <p className="text-muted">{L(status.message) || t('aichat.disabledText')}</p>
        {status.reason !== 'enterprise_required' && (
          <Link href="/settings?tab=assistant" className="inline-flex h-control-sm items-center gap-1 rounded-md bg-primary px-3 text-xs text-primary-foreground hover:bg-primary-hover" data-testid="aichat-settings-link">{t('aichat.openSettings')}</Link>
        )}
      </div>
    );
  }

  const toolLabel = (s: ChatToolStep) => {
    const k = `aichat.tool.${s.tool}`;
    const v = t(k);
    return v === k ? s.tool : v;
  };
  const argText = (s: ChatToolStep) => {
    const a = s.args || {};
    return a.question || a.report_name || a.key || a.q || a.user || a.entity || '';
  };

  // Local engine, Ask AI (not Investigate: its prompt also carries the evidence): what the first answer will cost, said before anyone types. No measured speed = no number.
  const eta = status.engine === 'local' && !investigate && !ctxBlockText ? localEta(status, t) : null;
  const liveStep = (() => { const last = msgs[msgs.length - 1]; return last && last.role === 'assistant' ? last.steps.find((x) => !x.done) : undefined; })();
  const visible = msgs.filter((m) => !(m.role === 'user' && m.hidden));
  return (
    <div className={`flex min-h-0 flex-col ${className || ''}`} data-testid="aichat">
      <div ref={listRef} className="min-h-0 flex-1 space-y-3 overflow-y-auto pr-1" data-testid="aichat-messages">
        {visible.length === 0 && empty}
        {visible.length === 0 && !empty && (
          <div className="space-y-3 p-2 text-sm text-muted" data-testid="aichat-empty">
            <p>{t('aichat.intro')}{status.engine === 'local' && autoPrompt && <> <InfoHint text={t('aichat.startManually')} testId="aichat-start-manually" /></>}</p>
            {suggestions && suggestions.length > 0 && (
              <div className="flex flex-col items-start gap-1">
                {suggestions.map((s) => (
                  <button key={s} type="button" onClick={() => void send(s)} className="rounded-md border border-border px-3 py-1.5 text-left text-sm text-foreground hover:bg-surface-2 cursor-pointer" data-testid="aichat-suggestion">{s}</button>
                ))}
              </div>
            )}
          </div>
        )}
        {visible.map((m, i) => { const askedBefore = () => { for (let j = i - 1; j >= 0; j--) { const u = visible[j]; if (u.role === 'user') return u.text; } return ''; }; return m.role === 'user' ? (
          <div key={i} className="flex justify-end">
            <div className="max-w-[80%] rounded-md bg-surface-2 px-3 py-2 text-sm text-foreground whitespace-pre-wrap" data-testid="aichat-user"><User className="mr-1.5 inline h-3.5 w-3.5 text-muted" />{m.text}</div>
          </div>
        ) : (
          <div key={i} className="flex gap-2" data-testid="aichat-assistant">
            <Bot className="mt-1 h-4 w-4 shrink-0 text-muted" />
            <div className="min-w-0 flex-1 space-y-2">
              {m.steps.length > 0 && (
                <div className="flex flex-col gap-0.5" data-testid="aichat-steps">
                  {m.steps.map((s) => (
                    <details key={s.id} className="group border-b border-border py-1 text-xs">
                      <summary className="flex cursor-pointer items-center gap-1.5 list-none" title={JSON.stringify(s.args || {})}>
                        {!s.done ? <Loader2 className="h-3 w-3 animate-spin text-primary" /> : s.ok ? <CheckCircle2 className="h-3 w-3 text-success" /> : <XCircle className="h-3 w-3 text-danger" />}
                        <span className="text-foreground">{toolLabel(s)}</span>
                        {argText(s) && <span className="ml-1 max-w-[320px] truncate text-muted">{argText(s)}</span>}
                        {s.done && typeof s.ms === 'number' && <span className="ml-auto tabular-nums text-muted">{fmtFixed(s.ms / 1000, 1)} {locale === 'en' ? 's' : 'sn'}</span>}
                      </summary>
                      <div className="mt-1 space-y-1 text-muted">
                        {s.error && <p className="text-danger break-words">{s.error}</p>}
                        <StepPreview step={s} locale={locale} />
                        {s.report && <button type="button" onClick={() => openReport(s.report!, askedBefore())} className="inline-flex items-center gap-1 text-primary hover:underline cursor-pointer"><FileText className="h-3 w-3" />{t('aichat.openReport')}</button>}
                      </div>
                    </details>
                  ))}
                </div>
              )}
              {m.pending && m.queue && (
                <p className="flex flex-wrap items-center gap-1.5 text-xs text-warning" role="status" data-testid="aichat-queued">
                  <CircleDashed className="h-3.5 w-3.5 animate-spin" /> {t('aichat.queued.line', { pos: String(m.queue.position), what: t(`aichat.queued.for.${QUEUE_FOR.includes(m.queue.waiting_for) ? m.queue.waiting_for : 'request'}`) })}
                  <span data-testid="aichat-queued-ahead">{m.queue.node ? t('aichat.queued.onNode', { node: m.queue.node, nodeWord: nodeWord(m.queue.node) }) : ''} · {t('aichat.queued.ahead', { n: String(m.queue.ahead) })}</span>
                  {isAdmin && <Link href="/system?tab=aijobs" className="underline underline-offset-2 hover:text-foreground" data-testid="aichat-queued-admin">{t('aichat.queued.adminLink')}</Link>}
                  <span className="tabular-nums">({t('aichat.queued.waited', { s: fmtElapsed(m.queue.waited_s), unit: m.queue.waited_s < 60 ? (locale === 'en' ? 's' : 'sn') : (locale === 'en' ? 'min' : 'dk') })}{m.queue.max_wait_s ? ` · ${t('aichat.queued.upTo', { min: String(Math.max(1, Math.round(m.queue.max_wait_s / 60))) })}` : ''})</span>
                  <InfoHint text={t('aichat.queued.hint')} testId="aichat-queued-hint" />
                </p>
              )}
              {m.pending && !m.queue && (
                <p className="flex flex-wrap items-center gap-1.5 text-xs text-muted" data-testid="aichat-pending">
                  <CircleDashed className="h-3.5 w-3.5 animate-spin" /> {directStage(m.stage) ? t('aichat.thinkingLocal') : m.steps.length ? t('aichat.working') : status.engine === 'local' ? t('aichat.thinkingLocal') : t('aichat.thinking')} {secs > 0 && <span className="tabular-nums">({fmtElapsed(secs)} {secs < 60 ? (locale === 'en' ? 's' : 'sn') : (locale === 'en' ? 'min' : 'dk')})</span>}
                  {status.engine === 'local' && (
                    <>
                      <span data-testid="aichat-live-phase">· {directStage(m.stage) ? t(`aichat.stage.${m.stage}`) : liveStep ? t('aichat.liveRunning', { tool: toolLabel(liveStep) }) : t('aichat.liveReading')}{!m.steps.length && eta?.sec ? ` · ${t('aichat.liveExpected', { min: String(etaMinutes(eta.sec)) })}` : ''}</span>
                      {eta?.sec && !m.steps.length && secs > eta.sec * 1.5 ? <InfoHint text={t('aichat.liveOver')} testId="aichat-live-over" /> : null}
                    </>
                  )}
                </p>
              )}
              {m.answer && (
                <div className="space-y-2" data-testid="aichat-answer">
                  {m.answer.verdict && VERDICT[m.answer.verdict] && (() => {
                    const v = VERDICT[m.answer!.verdict!];
                    const Icon = v.icon;
                    return (
                      <div className="flex flex-wrap items-center gap-2 text-xs" data-testid="aichat-verdict">
                        <StatusBadge tone={v.tone} icon={Icon} label={t(`inv.verdict.${m.answer!.verdict}`)} size="md" />
                        {m.answer!.confidence && <span className="text-muted">{t('inv.confidence', { c: t(`inv.conf.${m.answer!.confidence}`) })}</span>}
                      </div>
                    );
                  })()}
                  <ChatMarkdown text={m.answer.text} onRef={onRef} activeRef={activeRef} />
                  <div className="flex flex-wrap items-center gap-2 border-t border-border pt-2 text-xs text-muted">
                    {(m.answer.reports ?? []).map((r) => (
                      <button key={r.ref} type="button" onClick={() => openReport(r, askedBefore())} className="inline-flex h-control-xs items-center gap-1 rounded-md border border-border-strong px-2 text-xs text-foreground hover:bg-surface-2 cursor-pointer" data-testid="aichat-report">
                        <FileText className="h-3 w-3" /> {t('aichat.openReport')}{(m.answer!.reports ?? []).length > 1 ? ` (${r.ref})` : ''}
                      </button>
                    ))}
                    <span className="ml-auto" data-testid="aichat-answer-engine">{m.answer.llm.source === 'local' ? t('aichat.answerLocal', { name: m.answer.llm.model || '' }) : [m.answer.llm.provider, m.answer.llm.model].filter(Boolean).join(' / ')} · {t('aichat.usage', { s: String(m.answer.usage.tool_calls), sec: (m.answer.usage.ms / 1000).toFixed(0), tok: String(m.answer.usage.input_tokens + m.answer.usage.output_tokens) })}</span>
                  </div>
                </div>
              )}
              {(m.proposals || []).map((p) => <ProposalCard key={p.proposal_id} p={p} />)}
              {(m.stored || []).map((p) => <StoredProposalCard key={p.proposal_id} p={p} />)}
              {m.error && <p className="flex items-start gap-1 text-sm text-warning break-words" data-testid="aichat-error"><AlertTriangle className="mt-0.5 h-3.5 w-3.5 shrink-0" /> {m.error}</p>}
            </div>
          </div>
        ); })}
      </div>
      {ctxBlockText && (
        <p className="mt-2 flex flex-wrap items-center gap-2 border-t border-border pt-2 text-xs text-warning" role="status" data-testid="aichat-context-blocked">
          <AlertTriangle className="h-3.5 w-3.5 shrink-0" /> <span className="min-w-0 break-words">{ctxBlockText}</span>
          <Link href="/settings?tab=assistant" className="font-medium text-primary hover:underline" data-testid="aichat-context-link">{t('aichat.openSettings')}</Link>
        </p>
      )}
      {eta && !busy && (
        <p className="mt-2 flex items-center gap-1.5 border-t border-border pt-2 text-xs text-muted" role="status" data-testid="aichat-eta">
          <span>{eta.line}</span>
          <InfoHint text={eta.hint} testId="aichat-eta-info" side="top" />
        </p>
      )}
      <form className="mt-2 flex items-end gap-2 border-t border-border pt-2" onSubmit={(e) => { e.preventDefault(); void send(input); }}>
        <textarea value={input} onChange={(e) => setInput(e.target.value)} rows={2} maxLength={4000}
          onKeyDown={(e) => { if (e.key === 'Enter' && !e.shiftKey) { e.preventDefault(); void send(input); } }}
          placeholder={investigate ? t('aichat.placeholderInvestigate') : t('aichat.placeholder')}
          disabled={!!ctxBlockText}
          className="min-h-[40px] flex-1 resize-none rounded-md border border-border bg-surface px-3 py-2 text-sm text-foreground focus:border-primary focus:outline-none" data-testid="aichat-input" />
        {busy ? (
          <button type="button" onClick={() => abortRef.current?.abort()} className="inline-flex h-control-md items-center gap-1 rounded-md border border-border-strong px-3 text-sm text-foreground hover:bg-surface-2 cursor-pointer" data-testid="aichat-stop"><Square className="h-3.5 w-3.5" /> {t('aichat.stop')}</button>
        ) : (
          <button type="submit" disabled={!input.trim() || !!ctxBlockText} className="inline-flex h-control-md items-center gap-1 rounded-md bg-primary px-3 text-sm text-primary-foreground hover:bg-primary-hover disabled:opacity-50 cursor-pointer" data-testid="aichat-send"><Send className="h-3.5 w-3.5" /> {t('aichat.send')}</button>
        )}
      </form>
      <p className="mt-1 flex flex-wrap items-center gap-2 text-xs text-muted" data-testid="aichat-footnote">
        {status.engine === 'local' ? (
          <>
            <span data-testid="aichat-engine-local">{t('aichat.localLine', { name: status.model || '' })}{status.tokens_per_second ? ` · ${t('aichat.localSpeed', { tps: fmtFixed(status.tokens_per_second, 1) })}` : ''} · {status.context_tokens ? t('aichat.localCtx', { n: fmtNum(status.context_tokens) }) : t('aichat.localCtxUnknown')}</span>
            <StatusBadge tone="info" label={t('aichat.localStays')} />
            <InfoHint text={[status.tokens_per_second ? t('aichat.localInfo', { tps: fmtFixed(status.tokens_per_second, 1) }) : t('aichat.localInfoNoSpeed'), t('aichat.footnoteInfo')].join(' ')} guide="using/assistant/" side="top" />
          </>
        ) : (
          <>
            <span>{t('aichat.footnote', { p: [status.provider, status.model].filter(Boolean).join(' / ') })}</span>
            {status.data_policy && status.data_policy !== 'open' ? (
              <StatusBadge tone="info" label={t('dataPolicy.badge', { p: t(`dataPolicy.${status.data_policy}`) })} />
            ) : status.mask_literals ? (
              <span>{t('aichat.masked')}</span>
            ) : null}
            <InfoHint text={t('aichat.footnoteInfo')} guide="using/assistant/" side="top" />
          </>
        )}
      </p>
    </div>
  );
}

/** Where a local turn stands while it waits for the model's slot (the server's status event with phase "queued"). */
type ChatQueue = { position: number; waiting_for: string; waited_s: number; max_wait_s: number; node: string; ahead: number };

/** The phases of the local model's direct question path (the server sends them as status events): understanding the question, running the report query, writing the answer. */
const QUEUE_FOR = ['summary', 'question', 'background', 'warmup', 'waking', 'request'];

function directStage(stage?: string): boolean {
  return stage === 'understanding' || stage === 'running_report' || stage === 'writing';
}

/** The one-line expectation of the local model and its (i) text. sec = the server's estimate for the first answer (0 = unknown). */
function localEta(status: ChatStatus, t: (k: string, v?: Record<string, string>) => string): { line: string; hint: string; sec: number } {
  const sec = status.first_answer_seconds || 0;
  if (!sec || !status.estimate_basis) return { line: t('aichat.etaUnknown'), hint: t('aichat.etaInfoNone'), sec: 0 };
  const min = String(etaMinutes(sec));
  const w = status.warm || 'cold';
  const line = w === 'warm' ? t('aichat.etaWarm', { min }) : w === 'warming' ? t('aichat.etaWarming', { min }) : t('aichat.etaCold', { min });
  const state = w === 'warm' ? t('aichat.etaInfoWarm') : w === 'warming' ? t('aichat.etaInfoWarming') : w === 'asleep' ? t('aichat.etaInfoAsleep') : t('aichat.etaInfoCold', { n: fmtNum(status.prefix_tokens || 0) });
  const base = status.prompt_tokens_per_second ? t('aichat.etaInfoBase', { pps: fmtFixed(status.prompt_tokens_per_second, 1), gps: fmtFixed(status.gen_tokens_per_second || 0, 1) }) : t('aichat.etaInfoBaseNoPps');
  return { line, hint: [state, base, status.estimate_basis === 'turns' ? t('aichat.etaInfoTurns') : t('aichat.etaInfoCheck')].join(' '), sec };
}

function StepPreview({ step, locale }: { step: ChatToolStep; locale: string }) {
  const p = step.preview as Record<string, unknown> | undefined;
  if (!p) return null;
  const ans = p.answer as { tr?: string; en?: string } | undefined;
  if (ans && (ans.tr || ans.en)) return <p className="text-foreground">{locale === 'en' ? ans.en || ans.tr : ans.tr || ans.en}</p>;
  const cols = p.columns as string[] | undefined;
  const rows = p.rows as unknown[] | undefined;
  if (cols && rows && rows.length) {
    const show = cols.slice(0, 6);
    const cell = (r: unknown, j: number, c: string) => String((Array.isArray(r) ? r[j] : (r as Record<string, unknown>)?.[c]) ?? '');
    return (
      <div className="max-w-[640px] overflow-x-auto rounded border border-border">
        <table className="w-full text-left text-xs">
          <thead className="border-b border-border-strong text-muted"><tr>{show.map((c) => <th key={c} className="px-1.5 py-1 font-normal">{c}</th>)}</tr></thead>
          <tbody>{rows.slice(0, 5).map((r, i) => <tr key={i} className="border-t border-border">{show.map((c, j) => <td key={j} className="px-1.5 py-0.5 max-w-[180px] truncate">{cell(r, j, c)}</td>)}</tr>)}</tbody>
        </table>
      </div>
    );
  }
  if (typeof p.total_count === 'number') return <p>{String(p.total_count)}</p>;
  if (p.total !== undefined) return <p>{String(p.total)}</p>;
  return null;
}

/** Confirmation card of a proposed change: what will be created / changed, Apply / Discard. The model cannot confirm it; the token lives only here. */
function ProposalCard({ p }: { p: ChatProposal }) {
  const { t, locale } = useI18n();
  const [state, setState] = useState<'pending' | 'busy' | 'applied' | 'cancelled' | 'error'>('pending');
  const [res, setRes] = useState<ChatChangeResult | null>(null);
  const [err, setErr] = useState('');
  const L = (l?: Loc) => (l ? (locale === 'en' ? l.en : l.tr) : '');
  const decide = async (action: 'apply' | 'cancel') => {
    setState('busy');
    setErr('');
    try {
      const r = await decideProposal(p, action);
      setRes(r);
      setState(r.status === 'applied' ? 'applied' : 'cancelled');
    } catch (e) {
      setErr((e as Error).message);
      setState('error');
    }
  };
  const isUpdate = p.summary.action === 'update';
  return (
    <div className="rounded-md border border-border-strong px-3 py-2 text-sm space-y-2" data-testid="aichat-proposal">
      <div className="flex flex-wrap items-center gap-2">
        <StatusBadge tone="warn" label={isUpdate ? t('aichat.proposal.update') : t('aichat.proposal.create')} />
        <span className="font-medium text-foreground">{L(p.summary.title)}</span>
      </div>
      <table className="w-full text-left text-sm">
        <thead className="text-xs text-muted"><tr><th className="py-0.5 pr-2 font-medium">{t('aichat.proposal.field')}</th>{isUpdate && <th className="py-0.5 pr-2 font-medium">{t('aichat.proposal.before')}</th>}<th className="py-0.5 font-medium">{isUpdate ? t('aichat.proposal.after') : t('aichat.proposal.value')}</th></tr></thead>
        <tbody>{p.summary.fields.map((f, i) => (
          <tr key={i} className="border-t border-border align-top">
            <td className="py-0.5 pr-2 text-muted whitespace-nowrap">{locale === 'en' ? f.label_en || f.label : f.label}</td>
            {isUpdate && <td className="py-0.5 pr-2 font-mono break-all text-danger line-through">{locale === 'en' && f.before_en ? f.before_en : f.before}</td>}
            <td className="py-0.5 font-mono break-all text-foreground">{locale === 'en' && f.after_en ? f.after_en : f.after}</td>
          </tr>
        ))}</tbody>
      </table>
      {(p.summary.notes || []).map((n, i) => <p key={i} className="text-xs text-muted">{L(n)}</p>)}
      {(state === 'pending' || state === 'busy' || state === 'error') && (
        <div className="flex items-center gap-2">
          <button type="button" disabled={state === 'busy'} onClick={() => void decide('apply')} className="inline-flex h-control-sm items-center gap-1 rounded-md bg-primary px-3 text-xs text-primary-foreground hover:bg-primary-hover disabled:opacity-50 cursor-pointer" data-testid="aichat-proposal-apply">
            {state === 'busy' ? <Loader2 className="h-3 w-3 animate-spin" /> : <CheckCircle2 className="h-3 w-3" />} {t('aichat.proposal.apply')}
          </button>
          <button type="button" disabled={state === 'busy'} onClick={() => void decide('cancel')} className="h-control-sm rounded-md border border-border-strong px-3 text-xs text-foreground hover:bg-surface-2 disabled:opacity-50 cursor-pointer" data-testid="aichat-proposal-cancel">{t('aichat.proposal.cancel')}</button>
          <InfoHint text={t('aichat.proposal.expires')} side="top" />
        </div>
      )}
      {state === 'applied' && (
        <p className="flex flex-wrap items-center gap-2 text-success" data-testid="aichat-proposal-applied">
          <CheckCircle2 className="h-3.5 w-3.5" /> {t('aichat.proposal.applied')}
          {res?.link && <Link href={res.link} className="font-medium text-primary hover:underline" data-testid="aichat-proposal-link">{t('aichat.proposal.open')} →</Link>}
        </p>
      )}
      {state === 'cancelled' && <p className="text-muted">{t('aichat.proposal.cancelled')}</p>}
      {err && <p className="text-danger break-words">{err}</p>}
    </div>
  );
}

/** Proposal in a stored session: the token is not stored, so the card only shows what was proposed (ask again to apply it). */
function StoredProposalCard({ p }: { p: StoredProposal }) {
  const { t, locale } = useI18n();
  const title = p.summary?.title ? (locale === 'en' ? p.summary.title.en : p.summary.title.tr) : p.tool;
  return (
    <div className="rounded-md border border-border px-3 py-2 text-sm space-y-1" data-testid="aichat-proposal-stored">
      <div className="flex flex-wrap items-center gap-2">
        <StatusBadge tone="neutral" label={p.summary?.action === 'update' ? t('aichat.proposal.update') : t('aichat.proposal.create')} />
        <span className="font-medium text-foreground">{title}</span>
      </div>
      <p className="text-xs text-muted">{t('asstPage.proposalStored')}</p>
    </div>
  );
}
