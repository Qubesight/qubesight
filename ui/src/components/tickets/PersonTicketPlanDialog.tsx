// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// "New tickets" dialog: from a scope (alert, report rows, open rows or one account typed by hand) it proposes one ticket per person,
// shows the mail text and lets the user edit it, lists the accounts it could not resolve with the reason, and on confirmation creates and
// sends. Planning sends nothing. Other screens (alert drawer, report viewer) bind this component with a `scope`.

import React, { useCallback, useEffect, useMemo, useState } from 'react';
import Link from 'next/link';
import InfoHint from '@/components/ui/InfoHint';
import { useRouter } from 'next/navigation';
import { AlertTriangle, Ticket } from 'lucide-react';
import StatusBadge, { statusTone } from '@/components/ui/StatusBadge';
import { Kpi, KpiRow } from '@/components/ui/Kpi';
import Notice from '@/components/ui/Notice';
import { useI18n } from '@/i18n';
import { Btn, Field, Modal, Select, Textarea, TextInput, apiCall, fmtTime } from '@/components/assurance/shared';
import { expandMailVars, looksLikeMail, type CreatedRow, type PlannedTicket, type TicketPlan, type TicketScope } from './types';

const MAIL_EXAMPLE = 'name@example.com';

interface Item { include: boolean; mail: string; name: string; text: string }

export interface PersonTicketPlanDialogProps {
  open: boolean;
  /** Scope: alert ids, rows (report / Investigate) or empty (an account is typed by hand). */
  scope?: TicketScope | null;
  onClose: () => void;
  onCreated?: (ticketIds: string[]) => void;
}

export default function PersonTicketPlanDialog({ open, scope, onClose, onCreated }: PersonTicketPlanDialogProps) {
  const { t, locale } = useI18n();
  const router = useRouter();
  const [used, setUsed] = useState<TicketScope | null>(scope ?? null);
  const [manual, setManual] = useState({ user: '', os: '', server: '', note: '' });
  const [phase, setPhase] = useState<'form' | 'loading' | 'plan' | 'creating' | 'done'>(scope ? 'loading' : 'form');
  const [plan, setPlan] = useState<TicketPlan | null>(null);
  const [items, setItems] = useState<Record<string, Item>>({});
  const [active, setActive] = useState('');
  const [err, setErr] = useState('');
  const [results, setResults] = useState<CreatedRow[]>([]);
  const [langPicked, setLangPicked] = useState(false); // once the language was picked by hand, the default-language hint is not shown
  const [relang, setRelang] = useState(false); // language change: the dialog stays in place, only the preview is rebuilt

  const runPlan = useCallback(async (sc: TicketScope, keep?: Record<string, Item>) => {
    if (keep) setRelang(true);
    else setPhase('loading');
    setErr('');
    const r = await apiCall<TicketPlan>('POST', '/api/v1/person-tickets/plan', sc);
    setRelang(false);
    if (!r.ok || !r.data) {
      if (keep) { // language change failed: the old preview and language stay as they were
        setErr(r.error || t('personTickets.plan.err'));
        setUsed((u) => (u ? { ...u, lang: plan?.lang } : u));
        return;
      }
      setErr(r.error || t('personTickets.plan.err'));
      setPhase(sc === scope ? 'plan' : 'form');
      setPlan(null);
      return;
    }
    const p = r.data;
    const next: Record<string, Item> = {};
    for (const x of p.tickets) {
      const old = keep?.[x.key]; // on a language change recipient, name and selection are kept; the text is rebuilt in the new language
      next[x.key] = { include: old ? old.include : !x.needs_mail, mail: old ? old.mail : x.person.mail, name: old ? old.name : x.person.name, text: x.mail_text };
    }
    setPlan(p);
    setItems(next);
    setActive((a) => (keep && p.tickets.some((x) => x.key === a) ? a : p.tickets[0]?.key || ''));
    setPhase('plan');
  }, [scope, t, plan?.lang]);

  // Every open (or scope change) starts from the beginning.
  useEffect(() => {
    if (!open) return;
    setUsed(scope ?? null);
    setResults([]);
    setErr('');
    setPlan(null);
    setLangPicked(false);
    if (scope) void runPlan(scope);
    else setPhase('form');
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, scope]);

  const changeLang = (l: string) => {
    if (!used || (phase !== 'plan')) return;
    const sc = { ...used, lang: l };
    setLangPicked(true);
    setUsed(sc);
    void runPlan(sc, items);
  };

  const startManual = () => {
    const sc: TicketScope = { origin: 'manual', rows: [{ time: new Date().toISOString(), db_user: manual.user.trim(), ...(manual.os.trim() ? { os_user: manual.os.trim() } : {}), server: manual.server.trim(), verb: 'ACTIVITY', statement: manual.note.trim() }] };
    setUsed(sc);
    void runPlan(sc);
  };

  const set = (key: string, patch: Partial<Item>) => setItems((m) => ({ ...m, [key]: { ...m[key], ...patch } }));
  const chosen = useMemo(() => (plan?.tickets || []).filter((x) => items[x.key]?.include), [plan, items]);
  const invalid = chosen.some((x) => !looksLikeMail(items[x.key]?.mail || ''));
  const cur: PlannedTicket | undefined = plan?.tickets.find((x) => x.key === active);

  const create = async () => {
    if (!plan || !used) return;
    setPhase('creating');
    const body = { scope: used, send: plan.mail_configured, tickets: chosen.map((x) => ({ key: x.key, mail: items[x.key].mail.trim(), name: items[x.key].name.trim(), mail_text: items[x.key].text })) };
    const r = await apiCall<{ results: CreatedRow[] }>('POST', '/api/v1/person-tickets/create', body);
    if (!r.ok || !r.data) {
      setErr(r.error);
      setPhase('plan');
      return;
    }
    setResults(r.data.results);
    setPhase('done');
    onCreated?.(r.data.results.map((x) => x.ticket_id || '').filter(Boolean));
  };

  const made = results.filter((x) => x.ticket_id && !x.existing).length;
  const reused = results.filter((x) => x.existing).length;
  const skipped = results.filter((x) => x.skipped || x.error).length;
  const firstId = results.find((x) => x.ticket_id)?.ticket_id;

  const footer =
    phase === 'form' ? (
      <>
        <Btn onClick={onClose}>{t('personTickets.plan.cancel')}</Btn>
        <Btn variant="primary" disabled={!manual.user.trim() && !manual.os.trim()} onClick={startManual}>{t('personTickets.plan.title')}</Btn>
      </>
    ) : phase === 'done' ? (
      <>
        <Btn onClick={onClose}>{t('personTickets.plan.close')}</Btn>
        <Btn variant="primary" onClick={() => { onClose(); router.push(firstId ? `/assurance/tickets?id=${encodeURIComponent(firstId)}` : '/assurance/tickets'); }}>{t('personTickets.plan.openList')}</Btn>
      </>
    ) : (
      <>
        <Btn onClick={onClose}>{t('personTickets.plan.cancel')}</Btn>
        <Btn variant="primary" loading={phase === 'creating'} disabled={phase !== 'plan' || relang || chosen.length === 0 || invalid} onClick={create} testId="ticket-plan-create">
          {plan?.mail_configured === false ? t('personTickets.plan.createNoMail') : t('personTickets.plan.create')}
        </Btn>
      </>
    );

  return (
    <Modal open={open} onClose={onClose} wide title={<span className="inline-flex items-center gap-2"><Ticket className="w-4 h-4" />{t('personTickets.plan.title')}<InfoHint text={t('personTickets.plan.sub')} side="bottom" /></span>} footer={footer}>
      {phase === 'form' && (
        <div className="space-y-3" data-testid="ticket-plan-form">
          <Field label={t('personTickets.ev.user')} required>
            <TextInput value={manual.user} onChange={(e) => setManual({ ...manual, user: e.target.value })} />
          </Field>
          <Field label={t('personTickets.plan.kind.os')}>
            <TextInput value={manual.os} onChange={(e) => setManual({ ...manual, os: e.target.value })} />
          </Field>
          <Field label={t('personTickets.ev.server')}>
            <TextInput value={manual.server} onChange={(e) => setManual({ ...manual, server: e.target.value })} />
          </Field>
          <Field label={t('personTickets.note.text.label')}>
            <Textarea rows={3} value={manual.note} onChange={(v) => setManual({ ...manual, note: v })} />
          </Field>
          {err && <p role="alert" className="text-xs text-danger">{err}</p>}
        </div>
      )}
      {phase === 'loading' && <p className="text-xs text-muted" data-testid="ticket-plan-loading">{t('personTickets.plan.loading')}</p>}
      {err && phase !== 'form' && <p role="alert" className="text-xs text-danger">{err}</p>}
      {(phase === 'plan' || phase === 'creating') && plan && (
        <div className="space-y-3">
          {!plan.mail_configured && (
            <Notice tone="warn" role="alert" testId="ticket-plan-mail-off">
              {t('personTickets.mail.missing')}{' '}
              <Link href="/settings?tab=notify" className="font-semibold text-primary hover:underline">{t('personTickets.mail.settingsLink')}</Link>
            </Notice>
          )}
          {plan.mail_configured && !plan.reply_link && <Notice tone="warn" size="xs" role="status">{t('personTickets.plan.linkOff')}</Notice>}
          <div className="flex items-center gap-2 text-xs" data-testid="ticket-plan-lang">
            <span className="font-semibold text-foreground inline-flex items-center gap-1">{t('personTickets.plan.lang.label')}<InfoHint text={t('personTickets.plan.lang.info')} side="bottom" /></span>
            <div className="w-32">
              <Select value={plan.lang} onChange={changeLang} disabled={phase !== 'plan' || !used || relang}
                options={[{ value: 'tr', label: t('personTickets.plan.lang.tr') }, { value: 'en', label: t('personTickets.plan.lang.en') }]} />
            </div>
            {relang && <span className="text-muted" role="status" data-testid="ticket-plan-relang">{t('personTickets.plan.loading')}</span>}
          </div>
          {!langPicked && locale !== plan.lang && <p role="status" className="text-xs text-muted -mt-1.5" data-testid="ticket-plan-lang-hint">{t('personTickets.plan.lang.hint', { lang: t(`personTickets.plan.lang.${plan.lang}`) })}</p>}
          {plan.ldap && plan.ldap.capped > 0 && <Notice tone="warn" size="xs" role="status" testId="ticket-plan-ldap-cap">{t('personTickets.plan.ldapCapped', { n: plan.ldap.cap, m: plan.ldap.capped })}</Notice>}
          {plan.ldap && plan.ldap.out_of_budget > 0 && <Notice tone="warn" size="xs" role="status">{t('personTickets.plan.ldapBudget', { m: plan.ldap.out_of_budget })}</Notice>}
          {plan.ldap && plan.ldap.unreachable > 0 && <Notice tone="warn" size="xs" role="status" testId="ticket-plan-ldap-down">{t('personTickets.plan.ldapDown', { n: plan.ldap.unreachable })}</Notice>}
          {plan.unresolved.length > 0 && (
            <div role="status" className="border-b border-border pb-2 text-sm" data-testid="ticket-plan-unresolved">
              <Notice tone="warn" icon={AlertTriangle}><span className="font-semibold">{t('personTickets.plan.unresolved', { n: plan.unresolved.length })}</span></Notice>
              <ul className="mt-1 space-y-0.5 text-muted">
                {plan.unresolved.slice(0, 6).map((u, i) => (
                  <li key={i} className="flex flex-wrap items-center gap-x-3">
                    <span className="font-mono text-foreground">{[u.db_user, u.os_user].filter(Boolean).join(' / ')}</span>
                    {u.server && <span>{u.server}</span>}
                    <span>{t(`personTickets.reason.${u.reason}`)}</span>
                    <span className="tabular-nums">{t('personTickets.plan.rows', { n: u.rows })}</span>
                  </li>
                ))}
                {plan.unresolved.length > 6 && <li>{t('personTickets.plan.moreUnresolved', { n: plan.unresolved.length - 6 })}</li>}
              </ul>
            </div>
          )}
          {plan.tickets.length === 0 && <p className="text-xs text-muted">{t('personTickets.plan.empty')}</p>}
          {plan.tickets.length > 0 && (
            <div className="grid gap-3 md:grid-cols-[220px_1fr]">
              <ul className="divide-y divide-border" data-testid="ticket-plan-people">
                {plan.tickets.map((x) => {
                  const it = items[x.key];
                  return (
                    <li key={x.key}>
                      <label className={`flex items-start gap-2 rounded-md px-2 py-1.5 text-sm cursor-pointer ${active === x.key ? 'bg-surface-2' : 'hover:bg-surface-2'}`} onClick={() => setActive(x.key)}>
                        <input type="checkbox" className="mt-0.5" checked={!!it?.include} disabled={x.needs_mail && !looksLikeMail(it?.mail || '')} onChange={(e) => set(x.key, { include: e.target.checked })} aria-label={t('personTickets.plan.include')} />
                        <span className="min-w-0 flex-1">
                          <span className="block truncate font-medium text-foreground">{it?.name || x.db_users.join(', ')}</span>
                          <span className="block truncate text-xs text-muted">{x.db_users.join(', ')}</span>
                          <span className="block truncate text-xs text-muted tabular-nums">{x.evidence_total > x.evidence.length ? t('personTickets.ev.showing', { n: x.evidence.length, total: x.evidence_total }) : t('personTickets.plan.rows', { n: x.evidence_total })}</span>
                          <span className="mt-0.5 flex flex-wrap gap-1">
                            <StatusBadge tone={statusTone(x.severity)} label={t(`personTickets.sev.${x.severity}`)} />
                            {x.from_ldap && <StatusBadge tone="info" dot={false} label={t('personTickets.plan.fromLdap')} />}
                          </span>
                        </span>
                      </label>
                    </li>
                  );
                })}
              </ul>
              {cur && items[cur.key] && (
                <div className="space-y-2 min-w-0" data-testid="ticket-plan-detail">
                  {cur.existing_ticket && <Notice tone="info" size="xs" role="status">{t('personTickets.plan.existing', { id: cur.existing_ticket })}</Notice>}
                  {cur.needs_mail && <Notice tone="warn" size="xs" role="status">{t('personTickets.plan.needsMail')}</Notice>}
                  {cur.from_ldap && <Notice tone="info" size="xs" role="status" testId="ticket-plan-from-ldap">{t('personTickets.plan.fromLdapNote')}</Notice>}
                  {cur.matched_by === 'os' && <Notice tone="neutral" size="xs" role="status" testId="ticket-plan-matched-os">{t('personTickets.plan.matchedBy', { kind: t('personTickets.plan.kind.os'), account: cur.matched_account || '' })}</Notice>}
                  {cur.conflict && <Notice tone="warn" size="xs" role="alert" testId="ticket-plan-conflict">{t('personTickets.plan.conflict', { kind: t(`personTickets.plan.kind.${cur.conflict.by}`), account: cur.conflict.account, name: cur.conflict.person.name, mail: cur.conflict.person.mail })}</Notice>}
                  <div className="grid gap-2 sm:grid-cols-2">
                    <Field label={t('personTickets.plan.name')}>
                      <TextInput value={items[cur.key].name} onChange={(e) => set(cur.key, { name: e.target.value })} />
                    </Field>
                    <Field label={t('personTickets.plan.recipient')} required>
                      <TextInput value={items[cur.key].mail} placeholder={MAIL_EXAMPLE} onChange={(e) => { const v = e.target.value; set(cur.key, { mail: v, include: cur.needs_mail ? looksLikeMail(v) : items[cur.key].include }); }} />
                    </Field>
                  </div>
                  <div className={relang ? 'opacity-50 pointer-events-none' : ''} aria-busy={relang}>
                    <Field label={t('personTickets.plan.mailText')} note={t('personTickets.plan.footer.note')} info={t('personTickets.plan.vars')}>
                      <Textarea rows={9} value={items[cur.key].text} onChange={(v) => set(cur.key, { text: v })} />
                    </Field>
                  </div>
                  <p role="status" className="text-xs text-muted" data-testid="ticket-plan-sql-policy">{t(`personTickets.plan.sqlPolicy.${cur.mail_sql_policy || 'smart'}`)}</p>
                  <details className="rounded-md border border-border p-2" data-testid="ticket-plan-preview">
                    <summary className="cursor-pointer text-xs font-semibold text-foreground">{t('personTickets.plan.preview')}</summary>
                    <pre className="mt-1 max-h-64 overflow-auto custom-scrollbar whitespace-pre-wrap break-words font-mono text-xs text-foreground">{expandMailVars(items[cur.key].text, cur.events_text, cur.evidence_total)}</pre>
                  </details>
                  <ul className="text-xs text-muted space-y-0.5">
                    {cur.evidence.slice(0, 3).map((e, i) => (
                      <li key={i} className="flex gap-x-3 truncate"><span className="tabular-nums">{fmtTime(e.time)}</span><span>{e.server}</span><span className="truncate">{e.verb} {e.object}</span></li>
                    ))}
                  </ul>
                </div>
              )}
            </div>
          )}
        </div>
      )}
      {phase === 'done' && (
        <div className="space-y-2" data-testid="ticket-plan-done">
          <p className="text-sm font-semibold text-foreground">{t('personTickets.plan.done.title')}</p>
          <KpiRow className="grid-cols-3" testId="ticket-plan-result">
            <Kpi compact label={t('personTickets.plan.done.created')} value={made} tone={made > 0 ? 'success' : 'default'} />
            <Kpi compact label={t('personTickets.plan.done.reused')} value={reused} />
            <Kpi compact label={t('personTickets.plan.done.skipped')} value={skipped} tone={skipped > 0 ? 'warning' : 'default'} />
          </KpiRow>
          <ul className="text-xs space-y-1">
            {results.map((x, i) => (
              <li key={i} className="flex flex-wrap items-center gap-2">
                {x.ticket_id ? <span className="font-mono text-foreground">{x.ticket_id}</span> : <StatusBadge tone="danger" label={x.skipped ? t(`personTickets.plan.skipped.${x.skipped}`) : x.error} />}
                {x.send_state && <StatusBadge tone={x.send_state === 'sent' ? 'ok' : x.send_state === 'failed' ? 'danger' : 'neutral'} label={t(`personTickets.send.${x.send_state}`)} />}
                {x.existing && <StatusBadge tone="info" dot={false} label={t('personTickets.plan.existing', { id: x.ticket_id || '' })} />}
              </li>
            ))}
          </ul>
        </div>
      )}
    </Modal>
  );
}
