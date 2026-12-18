// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Ticket reply page (/r/<token>): public, no session, no app frame. It uses two endpoints only:
// GET /api/v1/person-tickets/reply/preview (the mailed question) and POST /api/v1/person-tickets/reply (the answer text). No cookie is sent
// (credentials: 'omit'), no Referer is sent, and the answer travels as plain text. The person may pick a ready "expected work" answer (with an
// optional one-line task reference); a manager arriving from an escalation mail sees only that mail, without the ready answer. Every text is a
// React text node (never parsed as HTML). Language: the ticket's language (`lang` in the preview); otherwise the language last chosen in this
// browser; otherwise the browser language (TR/EN).

import React, { useEffect, useMemo, useState } from 'react';
import { useParams } from 'next/navigation';
import { Send } from 'lucide-react';
import Button from '@/components/ui/Button';
import Notice from '@/components/ui/Notice';
import en from '@/i18n/dictionaries/personTickets.en';
import trDict from '@/i18n/dictionaries/personTickets.tr';

type Phase = 'loading' | 'ready' | 'sending' | 'thanks' | 'closed' | 'error' | 'limit';

const MAX = 4000;
const TASK_MAX = 120;

function lookup(d: unknown, key: string): string | undefined {
  let cur: unknown = d;
  for (const p of key.split('.')) {
    if (cur && typeof cur === 'object' && p in (cur as Record<string, unknown>)) cur = (cur as Record<string, unknown>)[p];
    else return undefined;
  }
  return typeof cur === 'string' ? cur : undefined;
}

const FETCH: RequestInit = { credentials: 'omit', cache: 'no-store', referrerPolicy: 'no-referrer' };

/** Language before the ticket says one: the language stored by the app in this browser, then the browser language. */
function fallbackLang(): 'tr' | 'en' {
  if (typeof window === 'undefined') return 'en';
  try {
    const stored = window.localStorage.getItem('qubesight-locale');
    if (stored === 'tr' || stored === 'en') return stored;
  } catch {
    /* storage blocked: use the browser language */
  }
  return /^tr/i.test(navigator.language || '') ? 'tr' : 'en';
}

export default function ReplyLinkPage() {
  const params = useParams<{ token: string }>();
  const token = (() => {
    try { return decodeURIComponent(String(params?.token || '')); } catch { return ''; }
  })();
  const [ticketLang, setTicketLang] = useState('');
  // The browser language is read after mount: the server render has no window, so reading it during the first render would make the
  // server and client text differ (hydration mismatch). Until then the page shows no language-dependent text.
  const [browserLang, setBrowserLang] = useState<'tr' | 'en' | ''>('');
  useEffect(() => { setBrowserLang(fallbackLang()); }, []);
  const dict = useMemo(() => ((ticketLang || browserLang) === 'tr' ? trDict : en), [ticketLang, browserLang]);
  const tr = (key: string, p?: Record<string, string | number>) => {
    let s = lookup(dict, `personTickets.${key}`) ?? lookup(en, `personTickets.${key}`) ?? key;
    if (p) for (const [k, v] of Object.entries(p)) s = s.replaceAll(`{${k}}`, String(v));
    return s;
  };
  const [phase, setPhase] = useState<Phase>('loading');
  const [question, setQuestion] = useState('');
  const [ticketId, setTicketId] = useState('');
  const [text, setText] = useState('');
  const [audience, setAudience] = useState<'person' | 'manager'>('person');
  const [offerExpected, setOfferExpected] = useState(false);
  const [expected, setExpected] = useState(false);
  const [task, setTask] = useState('');

  useEffect(() => {
    let alive = true;
    (async () => {
      try {
        const r = await fetch(`/api/v1/person-tickets/reply/preview?token=${encodeURIComponent(token)}`, { ...FETCH, method: 'GET' });
        if (!alive) return;
        if (r.status === 429) { setPhase('limit'); return; }
        const j = await r.json().catch(() => null);
        if (r.ok && j?.accepted === true) {
          if (j.lang === 'tr' || j.lang === 'en') setTicketLang(j.lang);
          setQuestion(String(j.question || ''));
          setTicketId(String(j.ticket_id || ''));
          setAudience(j.audience === 'manager' ? 'manager' : 'person');
          setOfferExpected(j.expected_choice === true && j.audience !== 'manager');
          setPhase('ready');
        } else {
          setPhase(r.ok ? 'closed' : 'error');
        }
      } catch {
        if (alive) setPhase('error');
      }
    })();
    return () => { alive = false; };
  }, [token]);

  const send = async () => {
    if ((!text.trim() && !expected) || text.length > MAX || task.length > TASK_MAX) return;
    setPhase('sending');
    const payload: Record<string, string> = { token, text };
    if (expected) {
      payload.choice = 'expected';
      if (task.trim()) payload.task = task.trim();
    }
    try {
      const r = await fetch('/api/v1/person-tickets/reply', { ...FETCH, method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(payload) });
      if (r.status === 429) { setPhase('limit'); return; }
      const j = await r.json().catch(() => null);
      setPhase(r.ok && j?.accepted === true ? 'thanks' : r.ok ? 'closed' : 'error');
    } catch {
      setPhase('error');
    }
  };

  return (
    <div className="min-h-screen w-full flex items-start sm:items-center justify-center bg-background p-4" data-testid="reply-page">
      <div className="w-full max-w-xl space-y-5 py-6">
        <div className="flex flex-col items-center text-center space-y-2">
          <h1 className="text-xl font-semibold text-foreground">QubeSight</h1>
        </div>
        <div className="rounded-lg border border-border bg-surface p-5 space-y-4">
          {phase === 'loading' && <p className="text-sm text-muted" data-testid="reply-loading">{browserLang ? tr('reply.loading') : '\u00a0'}</p>}
          {(phase === 'ready' || phase === 'sending') && (
            <>
              <div>
                <h2 className="text-base font-semibold text-foreground">{tr(audience === 'manager' ? 'reply.managerTitle' : 'reply.title')}</h2>
                {ticketId && <p className="text-xs text-muted">{tr('reply.ticket', { id: ticketId })}</p>}
              </div>
              <div>
                <p className="text-sm font-medium text-muted">{tr(audience === 'manager' ? 'reply.managerIntro' : 'reply.intro')}</p>
                <p className="mt-1 rounded-md border border-border bg-background p-3 text-sm text-foreground whitespace-pre-wrap break-words max-h-64 overflow-auto" data-testid="reply-question">{question}</p>
              </div>
              {offerExpected && (
                <div className="space-y-2 rounded-md border border-border p-3" data-testid="reply-expected-box">
                  <label className="flex cursor-pointer items-center gap-2 text-sm font-medium text-foreground">
                    <input type="checkbox" checked={expected} onChange={(e) => setExpected(e.target.checked)} data-testid="reply-expected" />
                    {tr('reply.expected')}
                  </label>
                  {expected && (
                    <label className="block text-xs text-muted">{tr('reply.task')}
                      <input type="text" className="mt-1 w-full rounded-md border border-border bg-background px-3 h-8 text-sm text-foreground" value={task} maxLength={TASK_MAX}
                        placeholder={tr('reply.taskHint')} onChange={(e) => setTask(e.target.value.replace(/[\r\n]/g, ' '))} data-testid="reply-task" />
                    </label>
                  )}
                </div>
              )}
              <label className="block text-sm font-medium text-foreground">{tr(expected ? 'reply.answerOptional' : 'reply.answer')}
                <textarea className="mt-1 w-full rounded-md border border-border bg-background px-3 py-2 text-sm min-h-[140px]" value={text} maxLength={MAX} placeholder={tr('reply.hint')} onChange={(e) => setText(e.target.value)} data-testid="reply-text" />
              </label>
              <div className="flex items-center justify-between gap-3">
                <span className="text-xs text-muted">{tr('reply.count', { n: text.length })}</span>
                <Button variant="primary" icon={<Send className="h-3.5 w-3.5" />} onClick={send} loading={phase === 'sending'} disabled={phase === 'sending' || (!text.trim() && !expected)} data-testid="reply-send">
                  {phase === 'sending' ? tr('reply.sending') : tr('reply.send')}
                </Button>
              </div>
              <p className="text-xs text-muted">{tr('reply.privacy')}</p>
            </>
          )}
          {phase === 'thanks' && <Notice tone="ok" role="status" testId="reply-thanks">{tr('reply.thanks')}</Notice>}
          {phase === 'closed' && <Notice tone="neutral" role="alert" testId="reply-closed">{tr('reply.closed')}</Notice>}
          {phase === 'limit' && <Notice tone="warn" role="alert" testId="reply-limit">{tr('reply.limit')}</Notice>}
          {phase === 'error' && <Notice tone="danger" role="alert" testId="reply-error">{tr('reply.error')}</Notice>}
        </div>
      </div>
    </div>
  );
}
