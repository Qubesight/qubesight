// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Settings -> Notifications -> Channels: alert delivery endpoints (email, syslog, webhook, Slack, Teams, PagerDuty) as one table with a
// switch and a "..." menu per row, delivery counters as columns, problems collected in one strip above the table. The rule-mail queue
// (mail to recipients written in alert rules) and the self-audit stream forwarding are summarised below the table.
// Administrators and auditors read the list; only an administrator changes, tests or deletes (the server enforces the same rule).

import React, { useState } from 'react';
import { Mail, Plus, Radio, Server, Webhook } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useCapabilities } from '@/lib/capabilities';
import { useToast } from '@/components/ui/Toast';
import { Skeleton } from '@/components/ui/Skeleton';
import { Card, CardHeader } from '@/components/ui/Card';
import DataTable, { type Column } from '@/components/ui/DataTable';
import InfoHint from '@/components/ui/InfoHint';
import { Kpi, KpiRow } from '@/components/ui/Kpi';
import Notice, { worstTone } from '@/components/ui/Notice';
import RowActions from '@/components/ui/RowActions';
import StatusBadge from '@/components/ui/StatusBadge';
import Toolbar from '@/components/ui/Toolbar';
import { Btn, ErrorBox, Field, Modal, NumInput, Select, TextInput, Textarea, Toggle, apiCallRaw, fmtTime, useApi } from '../shared';
import { auditCategoryLabel } from '@/lib/auditActions';
import { channelTypeLabel } from './labels';
import { channelSaveBody, toggleClearSecret, type ChannelConfig, type ChannelDraft } from './channelBody';
import { useConfirm } from '../ConfirmModal';
import type { NotifyHead } from './notifyHead';
import { fmtNum } from '@/lib/format';

export interface Channel {
  id: string;
  name: string;
  type: string;
  enabled: boolean;
  config: ChannelConfig;
  secrets_set: Record<string, boolean>;
  min_severity: string;
  categories: string[];
  audit_forward: boolean;
  audit_categories: string[];
  include_sql: boolean;
  rate_limit_per_min: number;
  last_test_at: string | null;
  last_test_ok: boolean | null;
  last_test_error: string;
  /** English text of the stored Turkish error (translated by the server on read). */
  last_test_error_en?: string;
}
interface ChStats {
  channel_id: string;
  pending: number;
  sent_24h: number;
  dead_24h: number;
  sent_total: number;
  last_success_at: string | null;
  last_error: string;
  forward?: { enabled: boolean; backlog: number; last_seq: number; head_seq: number; sent_count: number; failed_count: number; last_sent_at: string | null; last_error: string };
}
/** Error body shape of the channel endpoints. */
interface ApiErr { detail?: string; error?: string; ok?: boolean }

const SMTP_FROM_EXAMPLE = 'QubeSight <qs@example.com>';
/** Queue channel of mail to alert-rule recipients (shared SMTP server); not a listed channel, only its delivery summary is shown. */
const RULE_MAIL_CHANNEL_ID = 'ch-rule-mail';
const PEM_PLACEHOLDER = '-----BEGIN CERTIFICATE-----';
const TYPES = ['smtp', 'syslog', 'webhook', 'slack', 'teams', 'pagerduty'];
/** Enterprise channel types (alert_delivery); Community has email and webhook. The server answers 403 enterprise_required by the same rule. */
const ENTERPRISE_TYPES = new Set(['syslog', 'slack', 'teams', 'pagerduty']);
const ICONS: Record<string, React.ElementType> = { smtp: Mail, syslog: Server, webhook: Webhook, slack: Radio, teams: Radio, pagerduty: Radio };
const AUDIT_CATS = ['auth', 'account', 'config', 'data', 'export', 'alert', 'notify', 'backup', 'integrity', 'access', 'system', 'license', 'sensitive'];

const blank = (type = 'smtp'): ChannelDraft => ({
  name: '',
  type,
  enabled: true,
  min_severity: 'info',
  audit_forward: false,
  audit_categories: [],
  include_sql: false,
  rate_limit_per_min: 60,
  config: type === 'smtp' ? { port: 25, security: 'none', to: [], timeout_seconds: 10 } : type === 'syslog' ? { network: 'udp', facility: 'authpriv', format: 'rfc5424', timeout_seconds: 5 } : { timeout_seconds: 10 },
  secrets: {},
});

/** Column header that may wrap onto two lines (numeric columns stay narrow at 1280 px). */
const wrapHead = (s: string) => <span className="inline-block max-w-[5rem] whitespace-normal leading-tight">{s}</span>;

const errText = (r: { status: number; json: ApiErr | null }) => r.json?.detail || r.json?.error || `HTTP ${r.status}`;

export default function ChannelsTab({ canEdit, head }: { canEdit: boolean; head?: NotifyHead }) {
  const advancedOn = useCapabilities().hasCapability('alert_delivery');
  const { t, locale } = useI18n();
  const toast = useToast();
  const { confirm, dialog } = useConfirm();
  const { data, loading, error, reload, setData } = useApi<{ channels: Channel[] }>('/api/v1/assurance/notifications/channels');
  const stats = useApi<{ channels: ChStats[] }>('/api/v1/assurance/notifications/stats', 20000);
  const [edit, setEdit] = useState<ChannelDraft | null>(null);
  const [editId, setEditId] = useState('');
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  const [testing, setTesting] = useState('');
  const st = (id: string) => stats.data?.channels?.find((c) => c.channel_id === id);

  const open = (c: Channel | null) => {
    setErr('');
    if (c) {
      setEditId(c.id);
      setEdit({ ...c, secrets: {} });
    } else {
      setEditId('');
      setEdit(blank());
    }
  };
  const patch = (p: Partial<ChannelDraft>) => setEdit((e) => (e ? { ...e, ...p } : e));
  const setCfg = (p: ChannelConfig) => setEdit((e) => (e ? { ...e, config: { ...e.config, ...p } } : e));
  const setSec = (k: string, v: string) => setEdit((e) => (e ? { ...e, secrets: { ...e.secrets, [k]: v } } : e));
  // Stored-secret delete request (clear_secrets): when the endpoint changes the server does not send the stored value to the new target.
  const toggleClear = (k: string) => setEdit((e) => (e ? { ...e, clear_secrets: toggleClearSecret(e.clear_secrets, k) } : e));
  // Hint of an optional secret field: with a stored value and no new one, says "stored" and offers delete / undo.
  const secretHint = (k: string, base?: string): React.ReactNode => {
    if (!edit || !editId || !edit.secrets_set?.[k] || edit.secrets[k]) return base;
    const clearing = (edit.clear_secrets || []).includes(k);
    return (
      <span className="flex flex-wrap items-center gap-x-2 gap-y-0.5">
        {base && <span>{base}</span>}
        {clearing ? <StatusBadge tone="warn" label={t('assurance.alerts.secretWillClear')} /> : <span>{t('assurance.alerts.secretKept')}</span>}
        <button type="button" data-testid={`secret-clear-${k}`} className="text-primary hover:underline cursor-pointer" onClick={(e) => { e.preventDefault(); toggleClear(k); }}>
          {clearing ? t('assurance.alerts.secretUndoClear') : t('assurance.alerts.secretClear')}
        </button>
      </span>
    );
  };

  const save = async () => {
    if (!edit) return;
    setBusy(true);
    setErr('');
    const body = channelSaveBody(edit, editId);
    const r = await apiCallRaw(editId ? 'PUT' : 'POST', editId ? `/api/v1/assurance/notifications/channels/${editId}` : '/api/v1/assurance/notifications/channels', body);
    setBusy(false);
    if (!r.ok) {
      setErr(errText(r));
      return;
    }
    toast(t('assurance.alerts.channelSaved'), 'success');
    setEdit(null);
    void reload();
  };
  const test = async (c: Channel) => {
    setTesting(c.id);
    const r = await apiCallRaw('POST', `/api/v1/assurance/notifications/channels/${c.id}/test`);
    setTesting('');
    const j = r.json as ApiErr | null;
    if (!r.ok) toast(errText(r), 'error');
    else toast(j?.ok ? t('assurance.alerts.testOk') : t('assurance.alerts.testFailed', { e: j?.error || '' }), j?.ok ? 'success' : 'error');
    void reload();
  };
  const del = async (c: Channel) => {
    await confirm({
      title: t('assurance.alerts.deleteChannelTitle'), body: t('assurance.alerts.confirmDeleteChannel', { n: c.name }), confirmLabel: t('assurance.common.delete'),
      run: async () => {
        const r = await apiCallRaw('DELETE', `/api/v1/assurance/notifications/channels/${c.id}`);
        if (!r.ok) return toast(errText(r), 'error');
        setData((d) => (d ? { ...d, channels: d.channels.filter((x) => x.id !== c.id) } : d));
        toast(t('assurance.alerts.channelDeleted', { n: c.name }), 'success');
        void reload();
      },
    });
  };
  const toggleEnabled = async (c: Channel) => {
    const r = await apiCallRaw('PUT', `/api/v1/assurance/notifications/channels/${c.id}`, { enabled: !c.enabled });
    if (!r.ok) toast(errText(r), 'error');
    else void reload();
  };

  const newBtn = canEdit ? (
    <Btn variant="primary" onClick={() => open(null)} testId="channel-new">
      <Plus className="w-3.5 h-3.5" /> {t('assurance.alerts.newChannel')}
    </Btn>
  ) : undefined;
  const intro = { text: t('assurance.alerts.channelsIntro'), guide: 'integrations/notifications/', testId: 'channels-intro-hint' };
  const toolbar = head ? head(newBtn, intro) : <Toolbar filters={<InfoHint {...intro} />} actions={newBtn} />;

  if (loading && !data) {
    // First load: a skeleton in the shape of the table.
    return (
      <div className="space-y-4">
        {toolbar}
        <div role="status" aria-busy="true" className="bg-surface border border-border rounded-lg p-4 space-y-3" data-testid="channels-skeleton">
          <span className="sr-only">{t('assurance.common.loading')}</span>
          {[0, 1, 2].map((i) => <Skeleton key={i} className="h-6 w-full" />)}
        </div>
      </div>
    );
  }
  if (error && !data) return <div className="space-y-4">{toolbar}<ErrorBox error={error} onRetry={reload} /></div>;
  const chans = data?.channels || [];
  const ruleMail = st(RULE_MAIL_CHANNEL_ID);
  const forwards = chans.map((c) => ({ c, f: st(c.id)?.forward })).filter((x) => !!x.f);

  // Problems that need attention, one line each: failed last test, failing self-audit forwarding, failing rule mail.
  const problems: { key: string; tone: 'danger' | 'warn'; text: React.ReactNode }[] = [];
  for (const c of chans) {
    if (c.last_test_ok === false && c.last_test_error) problems.push({ key: `t-${c.id}`, tone: 'danger', text: <><b className="font-medium">{c.name}</b>: {(locale === 'en' && c.last_test_error_en) || c.last_test_error}</> });
    const f = st(c.id)?.forward;
    if (f?.last_error) problems.push({ key: `f-${c.id}`, tone: 'warn', text: <><b className="font-medium">{c.name}</b> ({t('assurance.alerts.forwardTitle')}): {f.last_error}</> });
  }
  if (ruleMail?.last_error) problems.push({ key: 'rule-mail', tone: 'danger', text: <><b className="font-medium">{t('assurance.alerts.ruleMailTitle')}</b>: {ruleMail.last_error}</> });

  const target = (c: Channel) => {
    // An email channel without its own server goes through the shared outgoing mail server (mail sub-view).
    if (c.type === 'smtp') return `${c.config.host ? `${c.config.host}:${c.config.port}` : t('assurance.alerts.generalSmtp')} → ${(c.config.to || []).join(', ')}`;
    if (c.type === 'syslog') return `${c.config.network}://${c.config.address} (${(c.config.format || 'rfc5424').toUpperCase()})`;
    return c.config.url || '';
  };
  const num = (n: number | undefined, warnAt?: number, dangerAt?: number) => {
    if (n === undefined) return <span className="text-muted">—</span>;
    if (dangerAt !== undefined && n > dangerAt) return <StatusBadge tone="danger" label={fmtNum(n)} />;
    if (warnAt !== undefined && n > warnAt) return <StatusBadge tone="warn" label={fmtNum(n)} />;
    return <span className="tabular-nums">{fmtNum(n)}</span>;
  };

  const columns: Column<Channel>[] = [
    {
      key: 'name',
      header: t('assurance.alerts.fName'),
      className: 'min-w-[140px] max-w-[190px]',
      render: (c) => {
        const Icon = ICONS[c.type] || Radio;
        return (
          <div className="min-w-0">
            <div className="flex items-center gap-2">
              <Icon className="w-3.5 h-3.5 shrink-0 text-muted" aria-hidden="true" />
              <span className="truncate font-medium">{c.name}</span>
            </div>
            <div className="break-words text-xs text-muted">{target(c)}</div>
          </div>
        );
      },
    },
    {
      key: 'type',
      header: t('assurance.alerts.colKind'),
      // May wrap (no nowrap): in Turkish at 1280 px the "Minimum severity: ..." line alone made the table wider than its card.
      className: 'min-w-[110px]',
      render: (c) => (
        <div>
          {channelTypeLabel(c.type)}
          <div className="text-xs text-muted">{t('assurance.alerts.minSeverity')}: {t(`assurance.severity.${c.min_severity}`)}</div>
        </div>
      ),
    },
    {
      key: 'state',
      header: t('assurance.alerts.colStatus'),
      render: (c) => (
        <div className="flex flex-wrap gap-1">
          <StatusBadge tone={c.enabled ? 'ok' : 'neutral'} label={c.enabled ? t('assurance.common.enabled') : t('assurance.common.disabled')} />
          {c.audit_forward && <StatusBadge tone="info" label={t('assurance.alerts.auditStream')} />}
          {c.include_sql && <StatusBadge tone="warn" label={t('assurance.alerts.includesSql')} />}
        </div>
      ),
    },
    {
      key: 'test',
      header: t('assurance.alerts.lastTest'),
      className: 'min-w-[96px]',
      render: (c) =>
        c.last_test_at ? (
          <div>
            <StatusBadge tone={c.last_test_ok ? 'ok' : 'danger'} label={c.last_test_ok ? t('assurance.common.ok') : t('assurance.common.failed')} />
            <div className="mt-0.5 text-xs text-muted tabular-nums">{fmtTime(c.last_test_at)}</div>
          </div>
        ) : (
          <span className="text-muted">—</span>
        ),
    },
    { key: 'pending', header: wrapHead(t('assurance.alerts.pending')), className: 'text-right !px-1.5', headerClassName: 'text-right !px-1.5', render: (c) => num(st(c.id)?.pending, 20) },
    { key: 'sent', header: wrapHead(t('assurance.alerts.sent24')), className: 'text-right !px-1.5', headerClassName: 'text-right !px-1.5', render: (c) => num(st(c.id)?.sent_24h) },
    { key: 'dead', header: wrapHead(t('assurance.alerts.dead24')), className: 'text-right !px-1.5', headerClassName: 'text-right !px-1.5', render: (c) => num(st(c.id)?.dead_24h, undefined, 0) },
    { key: 'total', header: wrapHead(t('assurance.alerts.sentTotal')), className: 'text-right !px-1.5', headerClassName: 'text-right !px-1.5', render: (c) => num(st(c.id)?.sent_total) },
  ];

  return (
    <div className="space-y-4">
      {dialog}
      {toolbar}
      {problems.length > 0 && (
        <Notice variant="strip" tone={worstTone(problems.map((p) => p.tone))} role="alert" testId="channels-problems">
          {problems.map((p) => (
            <Notice key={p.key} tone={p.tone} size="xs" className="break-words">{p.text}</Notice>
          ))}
        </Notice>
      )}
      <Card testId="channels-table">
        <DataTable<Channel>
          columns={columns}
          rows={chans}
          rowKey={(c) => c.id}
          rowTestId="channel-row"
          ariaLabel={t('assurance.alerts.tabChannels')}
          emptyTitle={t('assurance.alerts.noChannelsYet')}
          onRowClick={canEdit ? (c) => open(c) : undefined}
          rowLabel={(c) => c.name}
          rowActions={(c) => (
            <RowActions
              testId="channel-row-actions"
              menuLabel={c.name}
              toggle={{ checked: c.enabled, onChange: () => void toggleEnabled(c), label: `${t('assurance.common.enabled')}: ${c.name}`, disabled: !canEdit, testId: `channel-toggle-${c.id}` }}
              items={[
                { id: 'test', label: testing === c.id ? t('assurance.common.loading') : t('assurance.alerts.test'), onSelect: () => void test(c), disabled: testing === c.id, hidden: !canEdit },
                { id: 'edit', label: t('assurance.common.edit'), onSelect: () => open(c), hidden: !canEdit },
                { id: 'delete', label: t('assurance.common.delete'), onSelect: () => void del(c), danger: true, hidden: !canEdit },
              ]}
            />
          )}
        />
      </Card>
      {(ruleMail || forwards.length > 0) && (
        <div className="grid grid-cols-1 2xl:grid-cols-2 gap-4">
          {ruleMail && (
            <Card testId="channels-rule-mail">
              <CardHeader
                title={t('assurance.alerts.ruleMailTitle')}
                info={t('assurance.alerts.ruleMailHint')}
                actions={<StatusBadge tone="neutral" dot={false} label={t('assurance.alerts.generalSmtp')} />}
              />
              <KpiRow className="grid-cols-4 m-4">
                <Kpi compact label={t('assurance.alerts.pending')} value={ruleMail.pending} tone={ruleMail.pending > 20 ? 'warning' : 'default'} />
                <Kpi compact label={t('assurance.alerts.sent24')} value={ruleMail.sent_24h} />
                <Kpi compact label={t('assurance.alerts.dead24')} value={ruleMail.dead_24h} tone={ruleMail.dead_24h > 0 ? 'danger' : 'default'} />
                <Kpi compact label={t('assurance.alerts.sentTotal')} value={ruleMail.sent_total} />
              </KpiRow>
            </Card>
          )}
          {forwards.map(({ c, f }) =>
            f ? (
              <Card key={c.id} testId={`channels-forward-${c.id}`}>
                <CardHeader title={t('assurance.alerts.forwardTitle')} actions={<StatusBadge tone="info" dot={false} label={c.name} />} />
                <KpiRow className="grid-cols-3 m-4">
                  <Kpi compact label={t('assurance.alerts.sentTotal')} value={f.sent_count} />
                  <Kpi compact label={t('assurance.alerts.pending')} value={f.backlog} tone={f.backlog > 0 ? 'warning' : 'default'} />
                  <Kpi compact label={t('siem.lastSent')} value={<span className="whitespace-nowrap text-base">{f.last_sent_at ? fmtTime(f.last_sent_at) : '—'}</span>} />
                </KpiRow>
              </Card>
            ) : null,
          )}
        </div>
      )}

      <Modal
        open={!!edit}
        onClose={() => setEdit(null)}
        wide
        title={editId ? t('assurance.alerts.editChannel') : t('assurance.alerts.newChannel')}
        footer={<><Btn onClick={() => setEdit(null)}>{t('assurance.common.cancel')}</Btn><Btn variant="primary" onClick={save} loading={busy}>{t('assurance.common.save')}</Btn></>}
      >
        {err && <ErrorBox error={err} />}
        {edit && (
          <div className="grid grid-cols-2 gap-3">
            <Field label={t('assurance.alerts.fName')}><TextInput value={edit.name} onChange={(e) => patch({ name: e.target.value })} /></Field>
            <Field label={t('assurance.alerts.colKind')}>
              <Select value={edit.type} disabled={!!editId} onChange={(v) => setEdit({ ...blank(v), name: edit.name })} options={TYPES.filter((x) => advancedOn || !!editId || !ENTERPRISE_TYPES.has(x)).map((x) => ({ value: x, label: t(`assurance.alerts.chType.${x}`) }))} />
              {!advancedOn && !editId && <p className="mt-1 text-xs text-muted">{t('edition.channelsHint')}</p>}
            </Field>
            {edit.type === 'smtp' && (
              <>
                <Field label={t('assurance.alerts.smtpHost')} hint={t('assurance.alerts.smtpHostHint')}><TextInput value={edit.config.host || ''} onChange={(e) => setCfg({ host: e.target.value })} placeholder="smtp.example.com" /></Field>
                <Field label={t('assurance.alerts.smtpPort')}><NumInput value={edit.config.port || 25} min={1} max={65535} onChange={(n) => setCfg({ port: n })} /></Field>
                <Field label={t('assurance.alerts.smtpSecurity')}><Select value={edit.config.security || 'none'} onChange={(v) => setCfg(v === 'none' ? { security: v, ca_pem: '', insecure_skip_verify: false } : { security: v })} options={[{ value: 'none', label: t('assurance.alerts.secNone') }, { value: 'starttls', label: 'STARTTLS' }, { value: 'tls', label: 'TLS (SMTPS)' }]} /></Field>
                <Field label={t('assurance.alerts.smtpFrom')}><TextInput value={edit.config.from || ''} onChange={(e) => setCfg({ from: e.target.value })} placeholder={SMTP_FROM_EXAMPLE} /></Field>
                <Field label={t('assurance.alerts.smtpTo')} hint={t('assurance.alerts.commaSeparated')} className="col-span-2"><TextInput value={(edit.config.to || []).join(', ')} onChange={(e) => setCfg({ to: e.target.value.split(',').map((x: string) => x.trim()).filter(Boolean) })} /></Field>
                <Field label={t('assurance.alerts.smtpUser')}><TextInput value={edit.config.username || ''} onChange={(e) => setCfg({ username: e.target.value })} autoComplete="off" /></Field>
                <Field label={t('assurance.alerts.smtpPassword')} hint={secretHint('password')}><TextInput type="password" autoComplete="new-password" value={edit.secrets.password || ''} onChange={(e) => setSec('password', e.target.value)} /></Field>
                <Field label={t('assurance.alerts.subjectPrefix')}><TextInput value={edit.config.subject_prefix || ''} onChange={(e) => setCfg({ subject_prefix: e.target.value })} placeholder="[QubeSight]" /></Field>
                {/* Certificate options of the channel's OWN server: only with STARTTLS / TLS and only when a server is entered (otherwise the shared mail server's settings apply). */}
                {edit.config.host && edit.config.security && edit.config.security !== 'none' && (
                  <>
                    <Field label={t('assurance.alerts.smtpCaPem')} hint={t('assurance.alerts.smtpCaPemHint')} className="col-span-2">
                      <Textarea value={edit.config.ca_pem || ''} onChange={(v) => setCfg({ ca_pem: v })} rows={4} mono placeholder={PEM_PLACEHOLDER} />
                    </Field>
                    <div className="col-span-2 space-y-1.5" data-testid="smtp-skip-verify">
                      <Toggle checked={!!edit.config.insecure_skip_verify} onChange={(b) => setCfg({ insecure_skip_verify: b })} label={t('assurance.alerts.smtpSkipVerify')} />
                      {edit.config.insecure_skip_verify && <Notice tone="warn" size="xs" testId="smtp-skip-verify-warn">{t('assurance.alerts.smtpSkipVerifyWarn')}</Notice>}
                    </div>
                  </>
                )}
              </>
            )}
            {edit.type === 'syslog' && (
              <>
                <Field label={t('assurance.alerts.sysNetwork')}><Select value={edit.config.network || 'udp'} onChange={(v) => setCfg({ network: v })} options={['udp', 'tcp', 'tls'].map((x) => ({ value: x, label: x.toUpperCase() }))} /></Field>
                <Field label={t('assurance.alerts.sysAddress')}><TextInput value={edit.config.address || ''} onChange={(e) => setCfg({ address: e.target.value })} placeholder="siem.example.com:514" /></Field>
                <Field label={t('assurance.alerts.sysFormat')}><Select value={edit.config.format || 'rfc5424'} onChange={(v) => setCfg({ format: v })} options={[{ value: 'rfc5424', label: 'RFC 5424' }, { value: 'cef', label: 'CEF' }]} /></Field>
                <Field label={t('assurance.alerts.sysFacility')}><Select value={edit.config.facility || 'authpriv'} onChange={(v) => setCfg({ facility: v })} options={['authpriv', 'auth', 'user', 'daemon', 'local0', 'local1', 'local2', 'local3', 'local4', 'local5', 'local6', 'local7'].map((x) => ({ value: x, label: x }))} /></Field>
                <Field label={t('assurance.alerts.sysHostname')} hint={t('assurance.alerts.sysHostnameHint')}><TextInput value={edit.config.hostname || ''} onChange={(e) => setCfg({ hostname: e.target.value })} placeholder={t('assurance.alerts.sysHostnamePlaceholder')} /></Field>
                <Field label={t('assurance.alerts.sysAppName')}><TextInput value={edit.config.app_name || ''} onChange={(e) => setCfg({ app_name: e.target.value })} placeholder="qubesight" /></Field>
                {edit.config.network === 'tls' && (
                  <>
                    <Field label={t('assurance.alerts.sysServerName')} hint={t('assurance.alerts.sysServerNameHint')}><TextInput value={edit.config.server_name || ''} onChange={(e) => setCfg({ server_name: e.target.value })} placeholder="siem.example.com" /></Field>
                    <Field label={t('assurance.alerts.sysCaPem')} hint={t('assurance.alerts.sysCaPemHint')} className="col-span-2">
                      <Textarea value={edit.config.ca_pem || ''} onChange={(v) => setCfg({ ca_pem: v })} rows={4} mono placeholder={PEM_PLACEHOLDER} />
                    </Field>
                  </>
                )}
              </>
            )}
            {edit.type === 'webhook' && (
              <>
                <Field label={t('assurance.alerts.webhookUrl')} className="col-span-2"><TextInput value={edit.config.url || ''} onChange={(e) => setCfg({ url: e.target.value })} placeholder="https://siem.example.com/hook" /></Field>
                <Field label={t('assurance.alerts.hmacSecret')} hint={secretHint('secret', t('assurance.alerts.hmacHint'))}><TextInput type="password" autoComplete="new-password" value={edit.secrets.secret || ''} onChange={(e) => setSec('secret', e.target.value)} /></Field>
                <Field label={t('assurance.alerts.authHeader')} hint={secretHint('auth_header', t('assurance.alerts.authHeaderHint'))}><TextInput type="password" autoComplete="new-password" value={edit.secrets.auth_header || ''} onChange={(e) => setSec('auth_header', e.target.value)} /></Field>
              </>
            )}
            {(edit.type === 'slack' || edit.type === 'teams') && (
              <Field label={t('assurance.alerts.incomingWebhook')} hint={editId && edit.secrets_set?.url ? t('assurance.alerts.secretKept') : undefined} className="col-span-2"><TextInput type="password" autoComplete="new-password" value={edit.secrets.url || ''} onChange={(e) => setSec('url', e.target.value)} /></Field>
            )}
            {edit.type === 'pagerduty' && (
              <Field label={t('assurance.alerts.routingKey')} hint={editId && edit.secrets_set?.routing_key ? t('assurance.alerts.secretKept') : undefined} className="col-span-2"><TextInput type="password" autoComplete="new-password" value={edit.secrets.routing_key || ''} onChange={(e) => setSec('routing_key', e.target.value)} /></Field>
            )}
            <Field label={t('assurance.alerts.minSeverity')}><Select value={edit.min_severity} onChange={(v) => patch({ min_severity: v })} options={['info', 'low', 'medium', 'high', 'critical'].map((x) => ({ value: x, label: t(`assurance.severity.${x}`) }))} /></Field>
            <Field label={t('assurance.alerts.rateLimit')}><NumInput value={edit.rate_limit_per_min} min={1} max={6000} onChange={(n) => patch({ rate_limit_per_min: n })} /></Field>
            <div className="col-span-2 flex flex-wrap gap-x-6 gap-y-2">
              <Toggle checked={edit.enabled} onChange={(b) => patch({ enabled: b })} label={t('assurance.alerts.fEnabled')} />
              <Toggle checked={edit.include_sql} onChange={(b) => patch({ include_sql: b })} label={t('assurance.alerts.includeSqlToggle')} />
              {(edit.type === 'syslog' || edit.type === 'webhook') && <Toggle checked={edit.audit_forward} onChange={(b) => patch({ audit_forward: b })} label={t('assurance.alerts.auditForwardToggle')} />}
            </div>
            {edit.audit_forward && (
              <Field label={t('assurance.alerts.auditCategories')} hint={t('assurance.alerts.auditCategoriesHint')} className="col-span-2">
                <div className="flex flex-wrap gap-3 py-1">
                  {AUDIT_CATS.map((c) => (
                    <label key={c} className="inline-flex items-center gap-1.5 text-xs cursor-pointer">
                      <input type="checkbox" checked={(edit.audit_categories || []).includes(c)} onChange={(e) => patch({ audit_categories: e.target.checked ? [...(edit.audit_categories || []), c] : (edit.audit_categories || []).filter((x: string) => x !== c) })} />
                      {auditCategoryLabel(c)}
                    </label>
                  ))}
                </div>
              </Field>
            )}
          </div>
        )}
      </Modal>
    </div>
  );
}
