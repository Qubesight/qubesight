// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Ticket settings drawer, three setting cards: reply link and timing, mail content, identity lookup (with the optional account name rule).
// Every role that sees the screen can read the settings; only an administrator can change them.

import React, { useEffect, useState, useRef } from 'react';
import { useModalFocus } from '@/components/ui/useModalFocus';
import Link from 'next/link';
import { X } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useToast } from '@/components/ui/Toast';
import { SkeletonRows } from '@/components/ui/Skeleton';
import { Btn, ErrorBox, Field, NumInput, Select, TextInput, Toggle, apiCall, useApi } from '@/components/assurance/shared';
import { Card } from '@/components/ui/Card';
import InfoHint from '@/components/ui/InfoHint';
import type { MailSqlPolicy, TicketSettings } from './types';

const MAIL_EXAMPLE = 'secops@example.com';

interface Resp { settings: TicketSettings; mail_configured: boolean; public_url: string; public_url_set: boolean; ldap_configured?: boolean }

const csv = (v?: string[]) => (v || []).join(', ');
const fromCsv = (v: string) => v.split(',').map((x) => x.trim()).filter(Boolean);

export default function TicketSettingsDrawer({ open, canEdit, onClose }: { open: boolean; canEdit: boolean; onClose: () => void }) {
  const { t } = useI18n();
  const toast = useToast();
  const api = useApi<Resp>(open ? '/api/v1/person-tickets/settings' : null);
  const [form, setForm] = useState<TicketSettings | null>(null);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  const [tryName, setTryName] = useState('');
  const [tryForms, setTryForms] = useState<string[] | null>(null);
  const [tryErr, setTryErr] = useState('');

  useEffect(() => {
    if (api.data) setForm(api.data.settings);
  }, [api.data]);
  useEffect(() => {
    // "Try it" field: input -> the forms that will be tried (an invalid rule shows its error; nothing is saved).
    if (!open || !form || !tryName.trim()) { setTryForms(null); setTryErr(''); return; }
    const h = setTimeout(async () => {
      const r = await apiCall<{ forms: string[] }>('POST', '/api/v1/person-tickets/settings/try-name', { name: tryName, rule: form.name_rule || {} });
      if (r.ok && r.data) { setTryForms(r.data.forms); setTryErr(''); } else { setTryForms(null); setTryErr(r.error); }
    }, 300);
    return () => clearTimeout(h);
  }, [open, form, tryName]);
const dialogRef = useRef<HTMLDivElement>(null);
useModalFocus(dialogRef, open, onClose);
  if (!open) return null;

  const set = (patch: Partial<TicketSettings>) => setForm((f) => (f ? { ...f, ...patch } : f));
  const save = async () => {
    if (!form) return;
    setBusy(true);
    setErr('');
    const r = await apiCall<{ settings: TicketSettings }>('PUT', '/api/v1/person-tickets/settings', form);
    setBusy(false);
    if (!r.ok) {
      setErr(r.error);
      return;
    }
    toast(t('personTickets.settings.saved'), 'success');
    await api.reload();
  };

  return (
    <div className="fixed inset-0 z-50 flex justify-end bg-black/40" role="dialog" aria-modal="true" aria-label={t('personTickets.settings.title')} data-testid="ticket-settings">
      <div ref={dialogRef} tabIndex={-1} className="h-full w-full max-w-md bg-surface border-l border-border shadow-overlay flex flex-col outline-none">
        <div className="flex items-center justify-between px-4 py-3 border-b border-border">
          <h3 className="text-sm font-semibold text-foreground">{t('personTickets.settings.title')}</h3>
          <button type="button" onClick={onClose} className="text-muted hover:text-foreground cursor-pointer" aria-label={t('personTickets.plan.close')}><X className="w-4 h-4" /></button>
        </div>
        <div className="flex-1 overflow-y-auto p-4 space-y-3">
          {api.loading && !form && <div data-testid="ticket-settings-skeleton"><SkeletonRows rows={6} cols={2} /></div>}
          {!form && api.error && <ErrorBox error={api.error} onRetry={api.reload} />}
          {form && api.data && (
            <>
              {!canEdit && <p role="status" className="text-xs text-muted">{t('personTickets.settings.adminOnly')}</p>}
              {!api.data.mail_configured && (
                <p role="alert" className="text-xs text-warning">{t('personTickets.mail.missing')} <Link href="/settings?tab=notify" className="font-semibold text-primary hover:underline">{t('personTickets.mail.settingsLink')}</Link></p>
              )}
              {!api.data.public_url_set && <p role="alert" className="text-xs text-warning">{t('personTickets.settings.noPublicUrl')}</p>}
              <Card variant="setting" heading={t('personTickets.settings.section.timing')} info={t('personTickets.settings.reminderNote')} testId="ticket-settings-timing">
                <Field label={t('personTickets.settings.replyLink.label')} info={t('personTickets.settings.replyLink.info')}>
                  <Toggle checked={form.reply_link_enabled} disabled={!canEdit} onChange={(b) => set({ reply_link_enabled: b })} ariaLabel={t('personTickets.settings.replyLink.label')} />
                </Field>
                <div className="grid grid-cols-2 gap-3">
                  <Field label={t('personTickets.settings.ttl')}><NumInput value={form.token_ttl_days} min={1} max={90} disabled={!canEdit} onChange={(n) => set({ token_ttl_days: n })} /></Field>
                  <Field label={t('personTickets.settings.maxRem')}><NumInput value={form.max_reminders} min={0} max={10} disabled={!canEdit} onChange={(n) => set({ max_reminders: n })} /></Field>
                  <Field label={t('personTickets.settings.remind')}><NumInput value={form.remind_after_days} min={1} max={30} disabled={!canEdit} onChange={(n) => set({ remind_after_days: n })} /></Field>
                  <Field label={t('personTickets.settings.escalate')}><NumInput value={form.escalate_after_days} min={1} max={60} disabled={!canEdit} onChange={(n) => set({ escalate_after_days: n })} /></Field>
                  <Field label={t('personTickets.settings.unanswered.label')} info={t('personTickets.settings.unanswered.info')}><NumInput value={form.unanswered_after_days ?? 3} min={1} max={60} disabled={!canEdit} onChange={(n) => set({ unanswered_after_days: n })} /></Field>
                </div>
              </Card>
              <Card variant="setting" heading={t('personTickets.settings.section.mail')} testId="ticket-settings-mail">
                <Field label={t('personTickets.settings.signature.label')}>
                  <TextInput value={form.signature} placeholder={t('personTickets.settings.signature.ph')} disabled={!canEdit} onChange={(e) => set({ signature: e.target.value })} />
                </Field>
                <Field label={t('personTickets.settings.contact.label')} info={t('personTickets.settings.contact.info')}>
                  <TextInput value={form.contact_mail} placeholder={MAIL_EXAMPLE} disabled={!canEdit} onChange={(e) => set({ contact_mail: e.target.value })} />
                </Field>
                <Field label={t('personTickets.settings.statement.label')} info={t('personTickets.settings.statement.info')}>
                  <Toggle checked={form.include_statement} disabled={!canEdit} onChange={(b) => set({ include_statement: b })} ariaLabel={t('personTickets.settings.statement.label')} />
                </Field>
                <Field label={t('personTickets.settings.sqlPolicy.label')} info={t('personTickets.settings.sqlPolicy.info')}>
                  <Select value={form.mail_sql_policy || 'smart'} disabled={!canEdit || !form.include_statement} onChange={(v) => set({ mail_sql_policy: v as MailSqlPolicy })}
                    options={(['smart', 'open', 'strict'] as const).map((o) => ({ value: o, label: t(`personTickets.settings.sqlPolicy.${o}`) }))} />
                </Field>
                <p role="status" className="text-xs text-muted" data-testid="ticket-sql-policy-applies">
                  {form.include_statement ? t('personTickets.settings.sqlPolicy.applies', { mode: t(`personTickets.settings.sqlPolicy.${form.mail_sql_policy || 'smart'}`) }) : t('personTickets.settings.sqlPolicy.appliesOff')}
                </p>
              </Card>
              <Card variant="setting" heading={t('personTickets.settings.section.identity')} testId="ticket-settings-identity">
                <Field label={t('personTickets.settings.ldap.label')} info={t('personTickets.settings.ldap.info')}>
                  <Toggle checked={form.ldap_lookup} disabled={!canEdit || !api.data.ldap_configured} onChange={(b) => set({ ldap_lookup: b })} ariaLabel={t('personTickets.settings.ldap.label')} />
                </Field>
                {!api.data.ldap_configured && <p role="status" className="text-xs text-muted">{t('personTickets.settings.ldap.off')}</p>}
                <Field label={t('personTickets.settings.order.label')} info={t('personTickets.settings.order.info')}>
                  <Select value={form.identity_order} disabled={!canEdit} onChange={(v) => set({ identity_order: v as TicketSettings['identity_order'] })}
                    options={['db_first', 'os_first', 'db_only', 'os_only'].map((o) => ({ value: o, label: t(`personTickets.settings.order.${o}`) }))} />
                </Field>
                <details className="rounded-md border border-border p-2.5" data-testid="ticket-name-rule">
                  <summary className="cursor-pointer text-xs font-semibold text-foreground">
                    {t('personTickets.settings.rule.title')} <InfoHint text={t('personTickets.settings.rule.info')} />
                  </summary>
                  <div className="mt-2 space-y-2">
                    <Field label={t('personTickets.settings.rule.prefixes')}>
                      <TextInput value={csv(form.name_rule?.strip_prefixes)} disabled={!canEdit} onChange={(e) => set({ name_rule: { ...form.name_rule, strip_prefixes: fromCsv(e.target.value) } })} />
                    </Field>
                    <Field label={t('personTickets.settings.rule.suffixes')}>
                      <TextInput value={csv(form.name_rule?.strip_suffixes)} disabled={!canEdit} onChange={(e) => set({ name_rule: { ...form.name_rule, strip_suffixes: fromCsv(e.target.value) } })} />
                    </Field>
                    <Field label={t('personTickets.settings.rule.regex')}>
                      <TextInput value={form.name_rule?.regex || ''} disabled={!canEdit} onChange={(e) => set({ name_rule: { ...form.name_rule, regex: e.target.value } })} />
                    </Field>
                    <Field label={t('personTickets.settings.rule.tryLabel')}>
                      <TextInput value={tryName} placeholder={t('personTickets.settings.rule.tryPh')} onChange={(e) => setTryName(e.target.value)} />
                    </Field>
                    {tryForms && <p className="text-xs text-muted font-mono break-all" data-testid="ticket-name-try">{t('personTickets.settings.rule.tryResult', { list: tryForms.join(' → ') })}</p>}
                    {tryErr && <p role="alert" className="text-xs text-danger">{tryErr}</p>}
                  </div>
                </details>
              </Card>
              {err && err !== tryErr && <p role="alert" className="text-xs text-danger">{err}</p>}
            </>
          )}
        </div>
        {canEdit && form && (
          <div className="px-4 py-3 border-t border-border flex justify-end gap-2">
            <Btn onClick={onClose}>{t('personTickets.plan.close')}</Btn>
            <Btn variant="primary" loading={busy} onClick={save}>{t('personTickets.settings.save')}</Btn>
          </div>
        )}
      </div>
    </div>
  );
}
