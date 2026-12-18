// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Ticket detail: header (id, state badges, subject, person/account facts, one state strip), then the thread or the evidence, then the
// action bar. Message bodies are drawn as PLAIN TEXT (React text nodes); no body is ever interpreted as HTML because the person writes
// the reply (untrusted input).

import React, { useEffect, useState } from 'react';
import Link from 'next/link';
import { MailWarning } from 'lucide-react';
import { useI18n } from '@/i18n';
import { pickText } from '@/lib/enText';
import { useToast } from '@/components/ui/Toast';
import { SkeletonLine, SkeletonRows } from '@/components/ui/Skeleton';
import { Btn, ErrorBox, Modal, TextInput, Textarea, apiCall, useApi } from '@/components/assurance/shared';
import InvestigatePanel, { type InvestigateSubject } from '@/components/dashboards/InvestigatePanel';
import LocalModelNotice from '@/components/ui/LocalModelNotice';
import StatusBadge, { statusTone } from '@/components/ui/StatusBadge';
import MetaList from '@/components/ui/MetaList';
import RowActions, { type RowAction } from '@/components/ui/RowActions';
import InfoHint from '@/components/ui/InfoHint';
import { apiErrorText } from '@/lib/apiError';
import { useAIJob } from '@/lib/useAIJob';
import { copyText } from '@/lib/clipboard';
import TicketThread, { ReplyClassLine, threadSummary } from './TicketThread';
import TicketEvidence from './TicketEvidence';
import ServiceMarkButton from '@/components/automation/ServiceMarkButton';
import type { AutoListResp } from '@/components/automation/types';
import { deliveryLineKey, parseSys, whyText, type EvidenceRow, type TicketDetailResp } from './types';
import Notice, { worstTone } from '@/components/ui/Notice';

/** Link that opens ALL the evidence: for a report origin the report with the same user and range, for an alert origin the alert list. */
/** "Automation: <rule name>" linking to the rule; a muted tag when the rule is disabled or no longer exists. Only the id is on the ticket: the name
 *  comes from the automations list (no extra call when it is not readable; then the id is shown). */
function AutomationOrigin({ id }: { id: string }) {
  const { t } = useI18n();
  const list = useApi<AutoListResp>('/api/v1/automations');
  const rules = list.data?.rules;
  const rule = rules?.find((r) => String(r.id) === id);
  const gone = !!rules && !rule;
  return (
    <span className="inline-flex items-center gap-1.5" data-testid="ticket-automation-origin">
      <Link href={`/assistant/hub?tab=flows&rule=${encodeURIComponent(id)}`} className="text-xs font-semibold text-primary hover:underline" data-testid="ticket-automation-link">
        {rule ? t('automation.originNamed', { name: rule.name }) : t('automation.origin', { rule: id })}
      </Link>
      {rule && !rule.enabled && <span className="text-xs text-muted" data-testid="ticket-automation-off">{t('automation.originOff')}</span>}
      {gone && <span className="text-xs text-muted" data-testid="ticket-automation-gone">{t('automation.originGone')}</span>}
    </span>
  );
}

export function allRowsHref(origin: string, ref: string, reopen: Record<string, unknown> | null | undefined, evidence: EvidenceRow[]): string | null {
  if (origin === 'alert') return '/assurance/alerts';
  if (origin !== 'report' || !ref) return null;
  // merge=1: the report's own saved filters (the defaults the evidence rows were read through) stay and the ticket's user filter is added on top (a URL filter wins on the same
  // column), exactly like the other "open in report" links (InventoryActions). Without it a user filter would REPLACE the defaults and show rows the ticket never listed.
  const p = new URLSearchParams({ tab: 'catalog', open: ref, merge: '1' });
  const ms = evidence.map((e) => Date.parse(e.time)).filter((n) => Number.isFinite(n) && n > Date.parse('2000-01-01'));
  if (ms.length > 0) {
    p.set('from', new Date(Math.min(...ms) - 60_000).toISOString());
    p.set('to', new Date(Math.max(...ms) + 60_000).toISOString());
    const users = Array.isArray(reopen?.db_users) ? (reopen?.db_users as string[]) : [];
    if (users.length === 1 && users[0]) { p.append('rp', 'db_user'); p.append('rv', `=${users[0]}`); }
  }
  return `/reports?${p.toString()}`;
}

export default function TicketDetail({ id, canAct, onChanged }: { id: string; canAct: boolean; onChanged: () => void }) {
  const { t, locale } = useI18n();
  const toast = useToast();
  const api = useApi<TicketDetailResp>(`/api/v1/person-tickets/${encodeURIComponent(id)}`, 20000);
  const [tab, setTab] = useState<'thread' | 'evidence'>('thread');
  const [dlg, setDlg] = useState<'' | 'close' | 'followup' | 'note' | 'escalate'>('');
  const [text, setText] = useState('');
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  const [inv, setInv] = useState<InvestigateSubject | null>(null);
  // Re-assess can take minutes on a local model: it runs as a server job with polling; it keeps running when the pane closes and is
  // picked up again when the ticket is reopened.
  const aj = useAIJob('ticket_assess', id);
  useEffect(() => {
    void aj.resume({ ref: id }).then((o) => { if (o && !o.cancelled) { void api.reload(); onChanged(); } });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [id, aj.resume]);

  const d = api.data;
  if (api.loading && !d) return <div className="p-4" data-testid="ticket-detail-skeleton"><span className="sr-only">{t('personTickets.detail.loading')}</span><SkeletonLine className="h-4 w-2/3 mb-3" /><SkeletonRows rows={5} cols={2} /></div>;
  if (!d) return <div className="p-4"><ErrorBox error={api.error} onRetry={api.reload} /></div>;
  const tk = d.ticket;
  const closed = tk.status === 'closed';
  const en = locale === 'en';
  // The draft goes to the person: pick it by the TICKET language, not the UI language, so one mail never mixes two languages.
  const ticketEn = tk.lang === 'en' || (tk.lang !== 'tr' && en);
  const draft = ticketEn ? tk.ai_draft_en : tk.ai_draft_tr;
  const firstUnsent = d.messages.find((m) => m.direction === 'out' && (m.send_state === 'not_sent' || m.send_state === 'failed'));

  const act = async (path: string, body?: unknown, okKey = 'personTickets.action.done') => {
    setBusy(true);
    setErr('');
    const url = `/api/v1/person-tickets/${encodeURIComponent(id)}/${path}`;
    let r: { ok: boolean; error: string; cancelled?: boolean };
    if (path === 'assess') {
      const o = await aj.run(url, body ?? {});
      if (!o) return false;
      r = { ok: o.ok, error: apiErrorText(o.error), cancelled: o.cancelled };
    } else r = await apiCall('POST', url, body ?? {});
    setBusy(false);
    if (r.cancelled) return false;
    if (!r.ok) {
      setErr(r.error);
      return false;
    }
    toast(t(okKey), 'success');
    setDlg('');
    setText('');
    await api.reload();
    onChanged();
    return true;
  };

  const open = (k: typeof dlg) => {
    setErr('');
    setText(k === 'followup' ? draft : '');
    setDlg(k);
  };

  const invSubject = (e: EvidenceRow): InvestigateSubject => ({ time: e.time, user: e.db_user, ip: e.client_ip, server: e.server, verb: e.verb, objects: e.object, sql: e.statement });
  const suggested = (k: string) => (tk.ai_next === k && !closed ? 'rounded-md ring-1 ring-primary/50' : '');

  const sum = threadSummary(t, tk, d.messages);
  const hasReply = d.messages.some((m) => m.direction === 'in');
  const decision = closed ? t('personTickets.thread.decision', { who: tk.closed_by, why: whyText(t, tk.closed_why) }) : '';
  const dl = closed ? null : deliveryLineKey(d.delivery);
  const showAttention = tk.attention && !!tk.attention_reason && !closed;
  const mailMissing = !d.mail_configured && !closed;
  const injection = d.messages.some((m) => parseSys(m.body)?.key === 'injection_suspected');
  const noAssessment = !tk.ai_class && hasReply && !closed;
  // The strip takes the tone of its most severe line so the whole state reads at a glance.
  const stripTone = worstTone([sum.tone, showAttention && 'danger', dl && (dl === 'gaveUp' ? 'danger' : 'warn'), (mailMissing || injection) && 'warn']);

  // Action bar: Close is the one primary; one secondary picks the most useful next mail; Add note stays visible; the rest is in the overflow menu.
  const mailOff = !d.mail_configured || tk.status === 'open';
  const escalateOff = mailOff || !tk.manager_mail;
  const secondary: 'resend' | 'escalate' | 'followup' = firstUnsent ? 'resend' : tk.ai_next === 'escalate' && !escalateOff ? 'escalate' : 'followup';
  const copyMail = async () => { if (firstUnsent && (await copyText(firstUnsent.body))) toast(t('personTickets.action.copied'), 'success'); };
  const more: RowAction[] = [
    { id: 'resend', label: t('personTickets.action.resend'), onSelect: () => void act('resend'), disabled: busy, hidden: !firstUnsent || secondary === 'resend' },
    { id: 'copy-mail', label: t('personTickets.action.copyMail'), onSelect: () => void copyMail(), hidden: !firstUnsent },
    { id: 'follow-up', label: t('personTickets.action.followUp'), onSelect: () => open('followup'), disabled: mailOff, hidden: secondary === 'followup' },
    { id: 'remind', label: t('personTickets.action.remind'), onSelect: () => void act('remind'), disabled: mailOff || busy },
    { id: 'escalate', label: t('personTickets.action.escalate'), onSelect: () => open('escalate'), disabled: escalateOff, title: tk.manager_mail ? undefined : t('personTickets.escalate.noManager'), hidden: secondary === 'escalate' },
    { id: 'reassess', label: t('personTickets.action.reassess'), onSelect: () => void act('assess'), disabled: busy, hidden: !hasReply },
  ];

  return (
    <div className="flex flex-col min-h-0 h-full" data-testid="ticket-detail">
      <div className="shrink-0 border-b border-border px-4 pt-3 space-y-2">
        <div className="flex flex-wrap items-center gap-2">
          <span className="font-mono text-sm font-semibold text-foreground">{tk.id}</span>
          <StatusBadge tone={statusTone(tk.severity)} label={t(`personTickets.sev.${tk.severity}`)} />
          <StatusBadge tone={statusTone(tk.status)} label={t(`personTickets.status.${tk.status}`)} />
          {tk.origin === 'automation' && tk.origin_ref && <AutomationOrigin id={tk.origin_ref.split(':')[0]} />}
          {tk.origin === 'alert' && tk.origin_ref && (
            <Link href={`/assurance/alerts?alert=${encodeURIComponent(tk.origin_ref.split(',')[0])}`} className="text-xs font-semibold text-primary hover:underline">{t('personTickets.action.openAlert')}</Link>
          )}
          {tk.db_user && <span className="ml-auto"><ServiceMarkButton key={tk.id} source="ticket" refId={tk.id} onChanged={() => void api.reload()} /></span>}
        </div>
        <h2 className="text-base font-medium text-foreground">{pickText(locale, tk.subject, tk.subject_en)}</h2>
        <MetaList
          testId="ticket-meta"
          items={[
            { label: t('personTickets.detail.person'), value: tk.person_name },
            { label: t('personTickets.detail.mail'), value: tk.person_mail },
            { label: t('personTickets.detail.department'), value: tk.person_department, hidden: !tk.person_department },
            { label: t('personTickets.detail.account'), value: <span className="font-mono">{tk.db_user}</span>, title: tk.db_user },
            { label: t('personTickets.ev.server'), value: tk.db_server, hidden: !tk.db_server },
            { label: t('personTickets.detail.manager'), value: tk.manager_name || tk.manager_mail, title: tk.manager_mail, hidden: !tk.manager_mail },
          ]}
        />
        <Notice variant="strip" tone={stripTone} testId="ticket-state">
          <Notice tone={sum.tone} testId="ticket-summary" role="status">{sum.text}</Notice>
          {showAttention && <Notice tone="danger" role="alert">{t(`personTickets.attention.${tk.attention_reason}`)}</Notice>}
          {dl && (
            <Notice tone={dl === 'gaveUp' ? 'danger' : 'warn'} icon={MailWarning} testId="ticket-delivery" state={dl}>
              {t(`personTickets.deliveryLine.${dl}`, { n: d.delivery?.attempts ?? 0, max: d.delivery?.max_attempts ?? 5 })} <InfoHint text={t('personTickets.deliveryLine.info')} />
            </Notice>
          )}
          {mailMissing && (
            <Notice tone="warn" icon={MailWarning} role="alert">{t('personTickets.mail.missing')} <Link href="/settings?tab=notify" className="font-semibold text-primary hover:underline">{t('personTickets.mail.settingsLink')}</Link></Notice>
          )}
          {noAssessment && <Notice tone="neutral" role="status">{t('personTickets.thread.noAssessment')}</Notice>}
          {injection && <Notice tone="warn" role="alert">{t('personTickets.assess.injection')}</Notice>}
        </Notice>
        {aj.busy && <LocalModelNotice job={aj.job} slow={aj.slow} startedAt={aj.startedAt} onCancel={aj.job ? () => void aj.cancel() : undefined} onRuleNow={aj.job ? () => void aj.ruleNow() : undefined} />}
        <div className="flex gap-4 text-sm" role="tablist">
          {(['thread', 'evidence'] as const).map((k) => (
            <button key={k} type="button" role="tab" aria-selected={tab === k} onClick={() => setTab(k)} data-testid={`ticket-tab-${k}`}
              className={`-mb-px h-8 cursor-pointer border-b-2 font-medium ${tab === k ? 'border-primary text-foreground' : 'border-transparent text-muted hover:text-foreground'}`}>
              {t(`personTickets.tab.${k}`)}{k === 'evidence' ? <span className="ml-1 tabular-nums text-muted">{d.evidence.length}</span> : null}
            </button>
          ))}
        </div>
      </div>

      {tab === 'thread' && <TicketThread tk={tk} messages={d.messages} locale={locale} eventsText={d.events_text} eventsTextNoSql={d.events_text_no_sql} classLine={<ReplyClassLine tk={tk} t={t} en={en} closedLine={decision} />} />}
      {tab === 'evidence' && <TicketEvidence tk={tk} evidence={d.evidence} onInvestigate={(e) => setInv(invSubject(e))} allHref={allRowsHref(tk.origin, tk.origin_ref, tk.reopen, d.evidence)} />}

      {canAct && !closed && (
        <div className="shrink-0 border-t border-border px-3 py-2 flex flex-wrap items-center gap-2" data-testid="ticket-actions">
          <span className={suggested('close')}><Btn size="sm" variant="primary" onClick={() => open('close')} testId="ticket-action-close">{t('personTickets.action.close')}</Btn></span>
          {secondary === 'resend' && <Btn size="sm" loading={busy} onClick={() => void act('resend')} testId="ticket-action-resend">{t('personTickets.action.resend')}</Btn>}
          {secondary === 'escalate' && <span className={suggested('escalate')}><Btn size="sm" onClick={() => open('escalate')} testId="ticket-action-escalate">{t('personTickets.action.escalate')}</Btn></span>}
          {secondary === 'followup' && <span className={suggested('follow_up')}><Btn size="sm" disabled={mailOff} onClick={() => open('followup')} testId="ticket-action-followup">{t('personTickets.action.followUp')}</Btn></span>}
          <Btn size="sm" variant="ghost" onClick={() => open('note')} testId="ticket-action-note">{t('personTickets.action.note')}</Btn>
          <RowActions className="ml-auto" items={more} menuLabel={t('personTickets.action.more')} testId="ticket-more" />
        </div>
      )}
      {err && !dlg && <p role="alert" className="shrink-0 px-3 pb-2 text-xs text-danger">{err}</p>}

      <Modal open={dlg === 'close'} onClose={() => setDlg('')} title={t('personTickets.close.title')}
        footer={<><Btn onClick={() => setDlg('')}>{t('personTickets.plan.cancel')}</Btn><Btn variant="primary" loading={busy} disabled={!text.trim()} onClick={() => void act('close', { reason: text.trim() })}>{t('personTickets.close.confirm')}</Btn></>}>
        <label className="block text-xs font-semibold text-foreground">{t('personTickets.close.reason.label')}
          <TextInput className="mt-1" value={text} maxLength={500} placeholder={t('personTickets.close.reason.ph')} onChange={(e) => setText(e.target.value)} />
        </label>
        {err && <p role="alert" className="text-xs text-danger">{err}</p>}
      </Modal>
      <Modal open={dlg === 'followup'} onClose={() => setDlg('')} title={t('personTickets.followUp.title')}
        footer={<><Btn onClick={() => setDlg('')}>{t('personTickets.plan.cancel')}</Btn><Btn variant="primary" loading={busy} disabled={!text.trim()} onClick={() => void act('follow-up', { body: text })}>{t('personTickets.followUp.send')}</Btn></>}>
        {draft && <p className="text-xs text-muted">{t('personTickets.followUp.draft.note')}</p>}
        <Textarea rows={7} value={text} onChange={setText} />
        {err && <p role="alert" className="text-xs text-danger">{err}</p>}
      </Modal>
      <Modal open={dlg === 'note'} onClose={() => setDlg('')} title={t('personTickets.note.title')}
        footer={<><Btn onClick={() => setDlg('')}>{t('personTickets.plan.cancel')}</Btn><Btn variant="primary" loading={busy} disabled={!text.trim()} onClick={() => void act('note', { text })}>{t('personTickets.note.save')}</Btn></>}>
        <Textarea rows={4} value={text} placeholder={t('personTickets.note.text.ph')} onChange={setText} />
        {err && <p role="alert" className="text-xs text-danger">{err}</p>}
      </Modal>
      <Modal open={dlg === 'escalate'} onClose={() => setDlg('')} title={t('personTickets.escalate.title')}
        footer={<><Btn onClick={() => setDlg('')}>{t('personTickets.plan.cancel')}</Btn><Btn variant="primary" loading={busy} onClick={() => void act('escalate')}>{t('personTickets.action.escalate')}</Btn></>}>
        <p className="text-xs text-foreground">{t('personTickets.escalate.body', { name: tk.manager_name || tk.manager_mail, mail: tk.manager_mail })}</p>
        {err && <p role="alert" className="text-xs text-danger">{err}</p>}
      </Modal>
      {inv && <InvestigatePanel subject={inv} onClose={() => setInv(null)} />}
    </div>
  );
}
