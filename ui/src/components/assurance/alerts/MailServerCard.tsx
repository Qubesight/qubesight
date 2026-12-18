// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Outgoing mail server (SMTP): alert rule email recipients and email channels without their own server are sent through it.
// The setting is part of the product settings record (GET/POST /api/v1/guardium/smtp): the whole record is read and written back with
// only the mail_* fields changed, so the other fields (SNMP profile, live ingest) stay as they are. Only an administrator changes it.

import React, { useEffect, useState } from 'react';
import InfoHint from '@/components/ui/InfoHint';
import { Save, Send } from 'lucide-react';
import { useI18n } from '@/i18n';
import { fetchWithRetry } from '@/lib/api';
import { apiErrorText } from '@/lib/apiError';
import { Skeleton } from '@/components/ui/Skeleton';
import AdminOnlyNote from '@/components/ui/AdminOnlyNote';
import { Card } from '@/components/ui/Card';
import StatusBadge, { type BadgeTone } from '@/components/ui/StatusBadge';
import Notice from '@/components/ui/Notice';
import { Btn, Field, Select, TextInput, Textarea } from '../shared';

const PEM_PLACEHOLDER = '-----BEGIN CERTIFICATE-----';

type ProductSettings = Record<string, unknown> & {
  mail_host?: string;
  mail_port?: number;
  mail_username?: string;
  mail_password?: string;
  mail_password_set?: boolean;
  mail_from?: string;
  mail_starttls?: string;
  mail_ca_pem?: string;
};

/** State of the outgoing mail server (GET /api/v1/assurance/notifications/mail-server); the password is never returned. */
export type MailServerStatus = {
  configured: boolean;
  ready: boolean;
  problem?: string;
  host?: string;
  port?: number;
  security?: string;
  rules_with_recipients: number;
};

export default function MailServerCard({ canEdit }: { canEdit: boolean }) {
  const { t } = useI18n();
  const [settings, setSettings] = useState<ProductSettings | null>(null);
  const [loading, setLoading] = useState(true);
  const [saving, setSaving] = useState(false);
  const [notice, setNotice] = useState<string | null>(null);
  const [mailStatus, setMailStatus] = useState<MailServerStatus | null>(null);
  const [testTo, setTestTo] = useState('');
  const [testing, setTesting] = useState(false);
  const [testResult, setTestResult] = useState<{ ok: boolean; text: string } | null>(null);

  // Without alert delivery in the licence (402/403) no state badge is shown.
  const loadMailStatus = () => {
    void fetchWithRetry<MailServerStatus>('/api/v1/assurance/notifications/mail-server', { bypassCache: true, maxRetries: 0 }).then((r) => setMailStatus(r.ok ? r.data : null));
  };
  useEffect(() => {
    loadMailStatus();
    void fetchWithRetry<{ settings?: ProductSettings }>('/api/v1/guardium/smtp', { bypassCache: true, maxRetries: 0 })
      .then((r) => {
        if (!r.ok) throw new Error(t('settings.errors.fetchFailed'));
        setSettings(r.data?.settings || {});
      })
      .catch((error: unknown) => setNotice(error instanceof Error ? error.message : t('settings.errors.fetchFailed')))
      .finally(() => setLoading(false));
  }, []); // eslint-disable-line react-hooks/exhaustive-deps

  const setField = (key: keyof ProductSettings, value: string | number) => setSettings((current) => ({ ...(current || {}), [key]: value }));

  const save = async () => {
    if (!settings) return;
    setSaving(true);
    setNotice(null);
    try {
      const result = await fetchWithRetry<{ status?: string; settings?: ProductSettings; error?: string }>('/api/v1/guardium/smtp', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(settings),
        maxRetries: 0,
      });
      if (!result.ok || result.data?.status !== 'ok') throw new Error((result.ok ? result.data?.error : apiErrorText(result.error)) || t('settings.errors.saveFailed'));
      // The saved password does not stay in the field: the server only reports that one is stored.
      setSettings({ ...(result.data?.settings || settings), mail_password: '' });
      setNotice(t('settings.notices.mailSaved'));
      loadMailStatus();
    } catch (error) {
      setNotice(error instanceof Error ? error.message : t('settings.errors.saveError'));
    } finally {
      setSaving(false);
    }
  };

  // The test mail uses the values on screen (possibly unsaved); the server's error text is shown as is.
  const sendTestMail = async () => {
    if (!settings) return;
    const to = testTo.trim();
    if (!to) {
      setTestResult({ ok: false, text: t('settings.mail.testNeedTo') });
      return;
    }
    setTesting(true);
    setTestResult(null);
    try {
      const body = {
        to,
        settings: {
          mail_host: settings.mail_host || '',
          mail_port: settings.mail_port || 0,
          mail_username: settings.mail_username || '',
          mail_password: settings.mail_password || '',
          mail_from: settings.mail_from || '',
          mail_starttls: settings.mail_starttls || 'TLS',
          mail_ca_pem: settings.mail_ca_pem || '',
        },
      };
      const result = await fetchWithRetry<{ ok: boolean; error?: string; to: string; server?: string; duration_ms: number }>('/api/v1/assurance/notifications/mail-server/test', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(body),
        maxRetries: 0,
        timeoutMs: 45000,
      });
      if (!result.ok || !result.data) setTestResult({ ok: false, text: t('settings.mail.testFailed', { e: apiErrorText(result.error) || `HTTP ${result.status}` }) });
      else if (result.data.ok) setTestResult({ ok: true, text: t('settings.mail.testOk', { to: result.data.to, server: result.data.server || '', ms: result.data.duration_ms }) });
      else setTestResult({ ok: false, text: t('settings.mail.testFailed', { e: result.data.error || '' }) });
    } finally {
      setTesting(false);
    }
  };

  // Readiness: a badge in the card header; a problem is one alert line in the body (rules with recipients but no server is the worst case).
  const state: { tone: BadgeTone; label: string; title?: string } | null = !mailStatus
    ? null
    : mailStatus.ready
      ? { tone: 'ok', label: t('settings.mail.statusReady'), title: t('settings.mail.ready', { server: `${mailStatus.host}:${mailStatus.port}`, security: mailStatus.security || '', n: mailStatus.rules_with_recipients }) }
      : mailStatus.rules_with_recipients > 0
        ? { tone: 'danger', label: t('settings.mail.statusNotReady') }
        : mailStatus.configured
          ? { tone: 'warn', label: t('settings.mail.statusIncomplete') }
          : { tone: 'warn', label: t('settings.mail.statusNotConfigured') };
  const problem = mailStatus && !mailStatus.ready
    ? mailStatus.rules_with_recipients > 0
      ? t('settings.mail.notConfiguredRules', { n: mailStatus.rules_with_recipients, problem: mailStatus.problem || '' })
      : mailStatus.configured
        ? t('settings.mail.notReady', { problem: mailStatus.problem || '' })
        : t('settings.mail.notConfigured')
    : '';

  const security = settings?.mail_starttls || 'TLS';
  return (
    <Card
      variant="setting"
      testId="mail-server-card"
      heading={
        <span className="inline-flex flex-wrap items-center gap-2">
          {t('settings.mail.title')}
          <InfoHint text={t('settings.mail.description')} />
          {state && <StatusBadge tone={state.tone} label={state.label} title={state.title} testId="mail-server-state" />}
        </span>
      }
      footer={
        canEdit ? (
          <div className="flex w-full flex-wrap items-end gap-2">
            {settings && (
              <>
                <label className="flex min-w-0 flex-1 items-center gap-2 text-xs text-muted">
                  <span className="shrink-0">{t('settings.mail.testTo')}</span>
                  <InfoHint text={t('settings.mail.testHint')} />
                  <span className="min-w-[180px] flex-1">
                    <TextInput type="email" value={testTo} onChange={(e) => setTestTo(e.target.value)} placeholder={t('settings.mail.testToPlaceholder')} aria-label={t('settings.mail.testTo')} />
                  </span>
                </label>
                <Btn onClick={() => void sendTestMail()} loading={testing} testId="mail-test-send">
                  <Send className="w-3.5 h-3.5" /> {t('settings.mail.testSend')}
                </Btn>
              </>
            )}
            <span className="ml-auto">
              <Btn variant="primary" onClick={() => void save()} loading={saving} disabled={!settings} testId="mail-server-save">
                <Save className="w-3.5 h-3.5" /> {t('common.save')}
              </Btn>
            </span>
          </div>
        ) : (
          <AdminOnlyNote />
        )
      }
    >
      {problem && <Notice tone={mailStatus && mailStatus.rules_with_recipients > 0 ? 'danger' : 'warn'} role="alert" testId="mail-server-problem">{problem}</Notice>}
      {notice && <Notice tone={notice === t('settings.notices.mailSaved') ? 'ok' : 'danger'} role="status" size="xs">{notice}</Notice>}
      {testResult && (
        <Notice tone={testResult.ok ? 'ok' : 'danger'} role="status" size="xs" testId="mail-test-result" className="break-words">
          {testResult.text}
        </Notice>
      )}
      {loading || !settings ? (
        <div className="grid grid-cols-1 md:grid-cols-2 gap-3">{[0, 1, 2, 3, 4, 5].map((i) => <Skeleton key={i} className="h-10" />)}</div>
      ) : (
        <fieldset disabled={!canEdit} className="m-0 min-w-0 border-0 p-0">
          <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
            <Field label={t('settings.mail.host')}>
              <TextInput value={settings.mail_host || ''} onChange={(e) => setField('mail_host', e.target.value)} placeholder={t('settings.mail.hostPlaceholder')} />
            </Field>
            <Field label={t('settings.mail.port')}>
              <TextInput type="number" value={settings.mail_port || 587} onChange={(e) => setField('mail_port', Number(e.target.value) || 587)} />
            </Field>
            <Field label={t('settings.mail.username')}>
              <TextInput value={settings.mail_username || ''} onChange={(e) => setField('mail_username', e.target.value)} />
            </Field>
            <Field label={t('settings.mail.password')}>
              <TextInput
                type="password"
                autoComplete="new-password"
                value={settings.mail_password || ''}
                onChange={(e) => setField('mail_password', e.target.value)}
                placeholder={settings.mail_password_set ? t('settings.mail.passwordSaved') : t('settings.mail.passwordPlaceholder')}
              />
            </Field>
            <Field label={t('settings.mail.from')}>
              <TextInput type="email" value={settings.mail_from || ''} onChange={(e) => setField('mail_from', e.target.value)} placeholder={t('settings.mail.fromPlaceholder')} />
            </Field>
            <Field label={t('settings.mail.tls')} hint={t('settings.mail.tlsHint')}>
              <Select
                value={security}
                disabled={!canEdit}
                onChange={(v) => setField('mail_starttls', v)}
                options={[
                  { value: 'NONE', label: t('settings.mail.tlsNone') },
                  { value: 'TLS', label: t('settings.mail.tlsStarttls') },
                  { value: 'SSL', label: t('settings.mail.tlsImplicit') },
                ]}
              />
            </Field>
            {security !== 'NONE' && (
              <Field label={t('settings.mail.caPem')} hint={t('settings.mail.caPemHint')} className="md:col-span-2">
                <Textarea value={settings.mail_ca_pem || ''} onChange={(v) => setField('mail_ca_pem', v)} rows={3} mono placeholder={PEM_PLACEHOLDER} disabled={!canEdit} />
              </Field>
            )}
          </div>
        </fieldset>
      )}
    </Card>
  );
}
