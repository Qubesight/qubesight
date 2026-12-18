// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Ticket -> Thread tab. Messages we sent (question, reminder, follow-up) sit on the RIGHT, replies from the person on the LEFT, system
// events are one centred line, internal notes are a dashed box (they must not look like a mailed message). Oldest on top, newest at the
// bottom; the stream scrolls inside itself and jumps to the bottom on open and on a new message. Every message is a collapsed row
// (sender, time, first line) and only the newest one is open; repeated system events of the same kind collapse into one line with a count.
// Bodies are PLAIN TEXT (React text nodes): none is ever interpreted as HTML.

import React, { useEffect, useRef, useState } from 'react';
import { ChevronDown, ChevronRight } from 'lucide-react';
import { useI18n } from '@/i18n';
import { fmtTime } from '@/components/assurance/shared';
import StatusBadge, { type BadgeTone } from '@/components/ui/StatusBadge';
import MetaList from '@/components/ui/MetaList';
import InfoHint from '@/components/ui/InfoHint';
import { expandMailVars, parseChangeNote, parseSys, whyText, type PersonTicket, type TicketMessage } from './types';

type T = (k: string, p?: Record<string, string | number>) => string;

// An open message shows at most 4 lines before "Show full message": the state strip above already says what happened.
const FOLD_CHARS = 280;
const FOLD_LINES = 4;

function sysText(t: T, body: string): string {
  const s = parseSys(body);
  if (!s) return body;
  const a = s.args;
  switch (s.key) {
    case 'created': return t('personTickets.sys.created', { n: a[0] || '0', origin: t(`personTickets.origin.${a[1] || 'manual'}`, { ref: '' }).trim() });
    case 'evidence_added': return t('personTickets.sys.evidence_added', { n: a[0] || '0', origin: t(`personTickets.origin.${a[1] || 'manual'}`, { ref: '' }).trim() });
    case 'severity_raised': return t('personTickets.sys.severity_raised', { sev: t(`personTickets.sev.${a[0] || 'critical'}`) });
    case 'closed': return t('personTickets.sys.closed', { why: whyText(t, a.join('|')) });
    case 'reminder_sent': return t('personTickets.sys.reminder_sent', { to: a[0] || '' });
    case 'escalated': return t('personTickets.sys.escalated', { to: a[0] || '' });
    case 'send_failed': return t('personTickets.sys.send_failed', { err: a.join('|') });
    case 'manager_replied': return t('personTickets.sys.manager_replied', { from: a[0] || '' });
    case 'auto_closed': return t('personTickets.sys.auto_closed', { why: a.join('|') });
    case 'cred_misuse': case 'needs_attention_no_manager': case 'injection_suspected': case 'unanswered': return t(`personTickets.sys.${s.key}`);
    default: return body;
  }
}

/** Delivery state of an outgoing mail: sent / failed / queued (or not sent). */
function deliveryLabel(t: T, m: TicketMessage): { tone: BadgeTone; text: string } {
  if (m.send_state === 'sent') return { tone: 'ok', text: t('personTickets.thread.delivery.sent') };
  if (m.send_state === 'failed') return m.attempts >= 5 ? { tone: 'danger', text: t('personTickets.thread.delivery.gaveUp') } : { tone: 'danger', text: t('personTickets.thread.delivery.failed') };
  if (m.send_state === 'pending') return { tone: 'warn', text: t('personTickets.thread.delivery.queued') };
  return { tone: 'neutral', text: t('personTickets.thread.delivery.notSent') };
}

/** Short class of a reply: accepted (explained), rejected (denied), unclear. */
function replyClass(c: string): { word: 'confirmed' | 'denied' | 'unclear'; tone: 'success' | 'danger' | 'warning' } | null {
  if (c === 'explained_consistent' || c === 'explained_no_record') return { word: 'confirmed', tone: 'success' };
  if (c === 'denies') return { word: 'denied', tone: 'danger' };
  if (c === 'vague') return { word: 'unclear', tone: 'warning' };
  return null;
}

/** State summary in words for the detail header: what we wait for / what came in. */
export function threadSummary(t: T, tk: PersonTicket, messages: TicketMessage[]): { tone: 'success' | 'warning' | 'danger' | 'info' | 'neutral'; text: string } {
  const rc = replyClass(tk.ai_class);
  const lastIn = [...messages].reverse().find((m) => m.direction === 'in' && m.kind === 'reply');
  const who = tk.manager_name || tk.manager_mail;
  if (tk.status === 'closed') return { tone: 'success', text: t('personTickets.thread.summary.closed', { t: fmtTime(tk.closed_at), why: whyText(t, tk.closed_why) }) };
  if (tk.status === 'escalated') return { tone: 'danger', text: t('personTickets.thread.summary.escalated', { who: who || '—', t: fmtTime(tk.escalated_at) }) };
  if (tk.status === 'replied') {
    const at = fmtTime(tk.replied_at || lastIn?.created_at);
    return rc
      ? { tone: rc.tone, text: t('personTickets.thread.summary.replied', { t: at, cls: t(`personTickets.thread.cls.${rc.word}`) }) }
      : { tone: 'info', text: t('personTickets.thread.summary.repliedNoClass', { t: at }) };
  }
  if (tk.status === 'open') {
    const failed = messages.some((m) => m.direction === 'out' && m.send_state === 'failed');
    return failed ? { tone: 'danger', text: t('personTickets.thread.summary.sendFailed') } : { tone: 'neutral', text: t('personTickets.thread.summary.notSent') };
  }
  return { tone: 'warning', text: t('personTickets.thread.summary.waiting', { t: fmtTime(tk.awaiting_since || tk.last_out_at || tk.created_at) }) };
}

function Body({ text, testId }: { text: string; testId?: string }) {
  const { t } = useI18n();
  const [open, setOpen] = useState(false);
  const long = text.length > FOLD_CHARS || text.split('\n').length > FOLD_LINES;
  return (
    <div data-testid={testId}>
      <p className={`whitespace-pre-wrap break-words text-sm text-foreground ${long && !open ? 'line-clamp-4' : ''}`}>{text}</p>
      {long && <button type="button" aria-expanded={open} onClick={() => setOpen((v) => !v)} className="mt-1 cursor-pointer text-xs font-medium text-primary hover:underline">{open ? t('personTickets.thread.showLess') : t('personTickets.thread.showFull')}</button>}
    </div>
  );
}

const firstLine = (s: string) => s.split('\n').map((x) => x.trim()).find(Boolean) ?? '';

/**
 * Collapsible message row: the header (who, when, state chips) is a button; collapsed it shows the first line of the message, open the
 * full body. `after` (the assistant assessment under the last reply) stays visible in both states.
 */
function Msg({ open, onToggle, head, preview, children, after, className }: { open: boolean; onToggle: () => void; head: React.ReactNode; preview: string; children: React.ReactNode; after?: React.ReactNode; className: string }) {
  const Chevron = open ? ChevronDown : ChevronRight;
  return (
    <div className={`w-full max-w-[70%] rounded-md border ${className}`}>
      <button type="button" aria-expanded={open} onClick={onToggle} className="flex w-full cursor-pointer items-start gap-1.5 px-3 py-2 text-left">
        <Chevron className="mt-0.5 h-3.5 w-3.5 shrink-0 text-muted" aria-hidden="true" />
        <span className="min-w-0 flex-1">
          <span className="flex flex-wrap items-center gap-x-2 gap-y-1 text-xs text-muted">{head}</span>
          {!open && preview && <span className="mt-0.5 block truncate text-sm text-muted">{preview}</span>}
        </span>
      </button>
      {open && <div className="px-3 pb-2 pl-8">{children}</div>}
      {after && <div className="px-3 pb-2 pl-8">{after}</div>}
    </div>
  );
}

type Unit = { kind: 'msg'; m: TicketMessage } | { kind: 'sys'; key: string; items: TicketMessage[] };

/** Consecutive system events of the same kind (e.g. several reminders) form one unit, so the stream shows them once with a count. */
function units(messages: TicketMessage[]): Unit[] {
  const out: Unit[] = [];
  for (const m of messages) {
    const sys = m.direction === 'system' ? parseSys(m.body) : null;
    if (!sys) { out.push({ kind: 'msg', m }); continue; }
    const last = out[out.length - 1];
    if (last && last.kind === 'sys' && last.key === sys.key) last.items.push(m);
    else out.push({ kind: 'sys', key: sys.key, items: [m] });
  }
  return out;
}

export default function TicketThread({ tk, messages, locale, classLine, eventsText, eventsTextNoSql }: { tk: PersonTicket; messages: TicketMessage[]; locale: string; classLine: React.ReactNode; eventsText?: string; eventsTextNoSql?: string }) {
  const { t } = useI18n();
  const box = useRef<HTMLDivElement>(null);
  const lastId = messages.length > 0 ? messages[messages.length - 1].id : 0;
  // Newest message at the bottom: on open and when a new message arrives scroll down, but never past the newest message's header, so
  // the stream does not start on a half-cut message.
  useEffect(() => {
    const el = box.current;
    if (!el) return;
    const head = el.querySelector<HTMLElement>('[data-newest="1"]');
    const bottom = el.scrollHeight - el.clientHeight;
    el.scrollTop = head ? Math.min(bottom, Math.max(0, head.offsetTop - 12)) : el.scrollHeight;
  }, [lastId, tk.id]);
  const lastReply = [...messages].reverse().find((m) => m.direction === 'in' && m.kind === 'reply');
  const newest = [...messages].reverse().find((m) => !(m.direction === 'system' && parseSys(m.body)));
  // A message is open when it is the newest one XOR the user toggled it.
  const [toggled, setToggled] = useState<Set<number>>(new Set());
  const isOpen = (id: number) => (id === newest?.id) !== toggled.has(id);
  const flip = (id: number) => setToggled((s) => { const n = new Set(s); if (n.has(id)) n.delete(id); else n.add(id); return n; });
  const [groupsOpen, setGroupsOpen] = useState<Set<number>>(new Set());
  const flipGroup = (id: number) => setGroupsOpen((s) => { const n = new Set(s); if (n.has(id)) n.delete(id); else n.add(id); return n; });

  const sysLine = (m: TicketMessage, extra?: React.ReactNode) => (
    <p key={m.id} className="flex flex-wrap items-center justify-center gap-x-2 px-2 text-center text-xs text-muted" data-testid="ticket-sys" data-direction="system">
      <span>{sysText(t, m.body)}</span>
      <span className="tabular-nums">{fmtTime(m.created_at)}</span>
      {extra}
    </p>
  );

  return (
    <div ref={box} className="relative min-h-0 flex-1 overflow-auto custom-scrollbar px-4 py-3" data-testid="ticket-thread">
      {messages.length === 0 && <p className="py-4 text-center text-sm text-muted">{t('personTickets.thread.empty')}</p>}
      <div className="space-y-3">
        {units(messages).map((u) => {
          if (u.kind === 'sys') {
            const last = u.items[u.items.length - 1];
            if (u.items.length === 1) return sysLine(last);
            const expanded = groupsOpen.has(last.id);
            const toggle = (
              <button type="button" aria-expanded={expanded} onClick={() => flipGroup(last.id)} data-testid="ticket-sys-group" className="cursor-pointer rounded px-1 font-medium text-primary hover:underline">
                {expanded ? t('personTickets.thread.showLess') : t('personTickets.thread.groupMore', { n: u.items.length - 1 })}
              </button>
            );
            return (
              <div key={last.id} className="space-y-1">
                {expanded && u.items.slice(0, -1).map((m) => sysLine(m))}
                {sysLine(last, toggle)}
              </div>
            );
          }
          const m = u.m;
          if (m.direction === 'system') {
            // A system row that does not parse is an internal note written by a user: dashed, so it never looks like a mailed message.
            return (
              <div key={m.id} className="flex justify-center" data-testid="ticket-msg-note" data-direction="note" data-newest={m.id === newest?.id ? 1 : undefined}>
                <Msg open={isOpen(m.id)} onToggle={() => flip(m.id)} preview={firstLine(m.body)} className="border-dashed border-border"
                  head={<><span className="font-medium text-foreground">{t('personTickets.thread.internalNote')}</span><span>{m.author}</span><span className="tabular-nums">{fmtTime(m.created_at)}</span></>}>
                  <p className="whitespace-pre-wrap break-words text-sm text-foreground">{m.body}</p>
                </Msg>
              </div>
            );
          }
          if (m.direction === 'in') {
            const name = m.author && m.author === tk.person_mail ? tk.person_name || m.author : m.author;
            return (
              <div key={m.id} className="flex justify-start" data-direction="in" data-testid={`ticket-msg-${m.kind}`} data-newest={m.id === newest?.id ? 1 : undefined}>
                <Msg open={isOpen(m.id)} onToggle={() => flip(m.id)} preview={firstLine(m.body)} className="border-border bg-surface" after={lastReply?.id === m.id && classLine}
                  head={<><span className="font-medium text-foreground">{t('personTickets.thread.replyFrom', { name })}</span><span className="tabular-nums">{fmtTime(m.created_at)}</span><StatusBadge tone="neutral" dot={false} label={t('personTickets.thread.viaLink')} /></>}>
                  <Body text={m.body} />
                </Msg>
              </div>
            );
          }
          const dl = deliveryLabel(t, m);
          const sent = m.sent_at || m.created_at;
          // {{events}} in the body is shown as the mail carried it (same masking); the escalation mail never carries SQL.
          const body = expandMailVars(m.body, m.kind === 'escalation' ? eventsTextNoSql : eventsText, tk.evidence_count);
          return (
            <div key={m.id} className="flex justify-end" data-direction="out" data-testid={`ticket-msg-${m.kind}`} data-newest={m.id === newest?.id ? 1 : undefined}>
              <Msg open={isOpen(m.id)} onToggle={() => flip(m.id)} preview={m.subject || firstLine(body)} className="border-border bg-surface-2"
                head={(
                  <>
                    <span className="font-medium text-foreground">{t('personTickets.thread.sentTo', { to: m.to || '—' })}</span>
                    <span className="tabular-nums">{fmtTime(sent)}</span>
                    <StatusBadge tone={dl.tone} label={dl.text} />
                    <span>{t(`personTickets.kind.${m.kind}`)}</span>
                    {m.kind !== 'note' && tk.lang && tk.lang !== locale && <span className="rounded border border-border px-1.5" data-testid="ticket-msg-lang" title={t('personTickets.thread.sentIn', { lang: t(tk.lang === 'en' ? 'personTickets.thread.langEn' : 'personTickets.thread.langTr') })}>{t(tk.lang === 'en' ? 'personTickets.thread.langEnShort' : 'personTickets.thread.langTrShort')}</span>}
                    {m.attempts > 0 && m.send_state !== 'sent' && <span>{t('personTickets.send.attempts', { n: m.attempts })}</span>}
                  </>
                )}>
                {m.last_error && m.send_state !== 'sent' && <p role="alert" className="mb-1 break-words text-xs text-danger">{m.last_error}</p>}
                {m.subject && <p className="mb-1 break-words text-sm font-medium text-foreground">{m.subject}</p>}
                <Body text={body} />
              </Msg>
            </div>
          );
        })}
      </div>
    </div>
  );
}

/** Line under the last reply: the assistant's class, change-record check, suggested next step, source and decision as label/value pairs. */
export function ReplyClassLine({ tk, t, en, closedLine }: { tk: PersonTicket; t: T; en: boolean; closedLine: string }) {
  const rc = replyClass(tk.ai_class);
  if (!rc) return null;
  const chg = parseChangeNote(tk.ai_change_note);
  const reason = en ? tk.ai_reason_en : tk.ai_reason_tr;
  const change = chg ? t(`personTickets.change.${chg.key}`, chg.vars) : '';
  return (
    <div className="border-t border-border pt-1.5" data-testid="ticket-assessment">
      <MetaList
        items={[
          {
            label: t('personTickets.assess.title'),
            value: <span className="inline-flex items-center gap-1"><StatusBadge tone={rc.tone} label={t(`personTickets.thread.cls.${rc.word}`)} />{reason && <InfoHint text={reason} />}</span>,
          },
          { label: t('personTickets.assess.next'), value: tk.ai_next ? t(`personTickets.next.${tk.ai_next}`) : '', hidden: !tk.ai_next },
          { label: t('personTickets.assess.change'), value: change, title: change, hidden: !change },
          { label: t('personTickets.assess.source'), value: t('personTickets.assess.rules'), title: t('personTickets.assess.rules'), hidden: tk.ai_source !== 'rules', testId: 'ticket-assess-rules' },
          { label: t('personTickets.assess.decision'), value: closedLine, title: closedLine, hidden: !closedLine },
        ]}
      />
    </div>
  );
}
