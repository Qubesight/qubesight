// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Settings -> Notifications -> SIEM forwarding: stored database activity events are forwarded continuously to an external SIEM (Splunk
// HEC or syslog TCP/TLS). The lossless cursor lives on the server (PostgreSQL); the table shows how far behind it is, waiting events and
// the last error. Administrators and auditors read the list; saving, testing and deleting are for administrators (Enterprise).

import React, { useState } from 'react';
import { Plus, Server, Share2 } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useCapabilities } from '@/lib/capabilities';
import { useToast } from '@/components/ui/Toast';
import InfoHint from '@/components/ui/InfoHint';
import { Card } from '@/components/ui/Card';
import DataTable, { type Column } from '@/components/ui/DataTable';
import Notice from '@/components/ui/Notice';
import RowActions from '@/components/ui/RowActions';
import StatusBadge from '@/components/ui/StatusBadge';
import Toolbar from '@/components/ui/Toolbar';
import { Btn, ErrorBox, Field, Modal, NumInput, Select, TextInput, Textarea, Toggle, apiCallRaw, fmtTime, useApi } from '../shared';
import { useConfirm } from '../ConfirmModal';
import type { NotifyHead } from './notifyHead';

interface Scope {
  sources?: string[];
  log_sources?: string[];
  db_users?: string[];
  tags?: string[];
  session_gate_only?: boolean;
  masked_only?: boolean;
  max_age_hours?: number;
  include_restored?: boolean;
}
/** Destination settings; which fields apply depends on the destination kind. */
interface ForwarderConfig {
  url?: string;
  index?: string;
  sourcetype?: string;
  source?: string;
  network?: string;
  address?: string;
  format?: string;
  hostname?: string;
  server_name?: string;
  insecure_skip_verify?: boolean;
  ca_pem?: string;
  timeout_seconds?: number;
}
type Kind = 'splunk_hec' | 'syslog';
interface SIEMForwarder {
  id: string;
  name: string;
  enabled: boolean;
  kind: Kind;
  config: ForwarderConfig;
  token_set: boolean;
  scope: Scope;
  rate_limit_eps: number;
  batch_size: number;
  cursor_at: string;
  sent_total: number;
  last_sent_at?: string | null;
  last_error: string;
  last_error_at?: string | null;
  lag_seconds?: number;
  backlog?: number;
}
/** The destination being edited; `token` is only a newly typed value, `start_from` moves the cursor. */
interface ForwarderDraft {
  name: string;
  kind: Kind;
  enabled: boolean;
  config: ForwarderConfig;
  token: string;
  token_set?: boolean;
  scope: Scope;
  rate_limit_eps: number;
  batch_size: number;
  start_from: string;
}
interface ApiErr { message?: string; detail?: string; error?: string; ok?: boolean }

const PEM_PLACEHOLDER = '-----BEGIN CERTIFICATE-----';
const blank = (): ForwarderDraft => ({
  name: '',
  kind: 'splunk_hec',
  enabled: true,
  config: { url: '', sourcetype: 'qubesight:db_activity', network: 'tls', format: 'cef', timeout_seconds: 15 },
  token: '',
  scope: { max_age_hours: 48 },
  rate_limit_eps: 2000,
  batch_size: 500,
  start_from: 'now',
});
const list = (s: string) => s.split(',').map((x) => x.trim()).filter(Boolean);
const join = (v?: string[]) => (v || []).join(', ');
const errText = (r: { status: number; json: ApiErr | null }, withDetail = false) => r.json?.message || (withDetail ? r.json?.detail : '') || r.json?.error || `HTTP ${r.status}`;

function lagText(t: (k: string, p?: Record<string, string | number>) => string, s?: number): string {
  if (s === undefined || s === null) return '—';
  if (s < 90) return t('siem.lagSec', { n: Math.round(s) });
  if (s < 5400) return t('siem.lagMin', { n: Math.round(s / 60) });
  return t('siem.lagHour', { n: Math.round(s / 3600) });
}

export default function SIEMForwardersTab({ canEdit, head }: { canEdit: boolean; head?: NotifyHead }) {
  const enterprise = useCapabilities().hasCapability('alert_delivery');
  const { t } = useI18n();
  const toast = useToast();
  const { confirm, dialog } = useConfirm();
  const { data, loading, error, reload, setData } = useApi<{ forwarders: SIEMForwarder[]; safety_lag_seconds: number }>('/api/v1/assurance/siem/forwarders?backlog=1', 15000);
  const [edit, setEdit] = useState<ForwarderDraft | null>(null);
  const [editId, setEditId] = useState('');
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  const [testing, setTesting] = useState('');

  const open = (f: SIEMForwarder | null) => {
    setErr('');
    if (f) {
      setEditId(f.id);
      setEdit({ ...f, token: '', start_from: '', config: { ...f.config }, scope: { ...f.scope } });
    } else {
      setEditId('');
      setEdit(blank());
    }
  };
  const patch = (p: Partial<ForwarderDraft>) => setEdit((e) => (e ? { ...e, ...p } : e));
  const setCfg = (p: ForwarderConfig) => setEdit((e) => (e ? { ...e, config: { ...e.config, ...p } } : e));
  const setScope = (p: Partial<Scope>) => setEdit((e) => (e ? { ...e, scope: { ...e.scope, ...p } } : e));

  const save = async () => {
    if (!edit) return;
    setBusy(true);
    setErr('');
    const body = { name: edit.name, enabled: edit.enabled, kind: edit.kind, config: edit.config, token: edit.token || undefined, scope: edit.scope,
      rate_limit_eps: edit.rate_limit_eps, batch_size: edit.batch_size, start_from: edit.start_from || undefined };
    const r = await apiCallRaw(editId ? 'PUT' : 'POST', editId ? `/api/v1/assurance/siem/forwarders/${editId}` : '/api/v1/assurance/siem/forwarders', body);
    setBusy(false);
    if (!r.ok) {
      setErr(errText(r, true));
      return;
    }
    toast(t('siem.saved'), 'success');
    setEdit(null);
    void reload();
  };
  const test = async (f: SIEMForwarder) => {
    setTesting(f.id);
    const r = await apiCallRaw('POST', `/api/v1/assurance/siem/forwarders/${f.id}/test`);
    setTesting('');
    const j = r.json as ApiErr | null;
    if (!r.ok) toast(errText(r), 'error');
    else toast(j?.ok ? t('siem.testOk') : t('siem.testFailed', { e: j?.error || '' }), j?.ok ? 'success' : 'error');
  };
  const del = async (f: SIEMForwarder) => {
    await confirm({
      title: t('siem.deleteTitle'), body: t('siem.deleteBody', { n: f.name }), confirmLabel: t('assurance.common.delete'),
      run: async () => {
        const r = await apiCallRaw('DELETE', `/api/v1/assurance/siem/forwarders/${f.id}`);
        if (!r.ok) return toast(errText(r), 'error');
        setData((d) => (d ? { ...d, forwarders: d.forwarders.filter((x) => x.id !== f.id) } : d));
        toast(t('siem.deleted', { n: f.name }), 'success');
        void reload();
      },
    });
  };
  const toggleEnabled = async (f: SIEMForwarder) => {
    const body = { name: f.name, enabled: !f.enabled, kind: f.kind, config: f.config, scope: f.scope, rate_limit_eps: f.rate_limit_eps, batch_size: f.batch_size };
    const r = await apiCallRaw('PUT', `/api/v1/assurance/siem/forwarders/${f.id}`, body);
    if (!r.ok) toast(errText(r), 'error');
    else void reload();
  };

  const newBtn = canEdit && enterprise ? (
    <Btn variant="primary" onClick={() => open(null)} testId="siem-new">
      <Plus className="w-3.5 h-3.5" /> {t('siem.new')}
    </Btn>
  ) : undefined;
  const intro = { text: `${t('siem.sub')} ${t('siem.intro', { s: data?.safety_lag_seconds ?? 30 })}`, guide: 'integrations/siem-forwarding/', testId: 'siem-intro-hint' };
  const toolbar = head ? head(newBtn, intro) : <Toolbar filters={<InfoHint {...intro} />} actions={newBtn} />;

  if (loading && !data) return <div className="space-y-4">{toolbar}<div className="p-6 text-xs text-muted" role="status">{t('assurance.common.loading')}</div></div>;
  if (error && !data) return <div className="space-y-4">{toolbar}<ErrorBox error={error} onRetry={reload} /></div>;
  const fws = data?.forwarders || [];
  // Scope as separate chips (no joined sentence); no filter at all reads "all events".
  const scopeChips = (s: Scope) => {
    const parts: string[] = [];
    if (s.session_gate_only) parts.push(t('siem.scopeGate'));
    if (s.masked_only) parts.push(t('siem.scopeMasked'));
    if (s.tags?.length) parts.push(t('siem.scopeTags', { v: join(s.tags) }));
    if (s.db_users?.length) parts.push(t('siem.scopeUsers', { v: join(s.db_users) }));
    if (s.sources?.length) parts.push(t('siem.scopeSources', { v: join(s.sources) }));
    if (s.log_sources?.length) parts.push(t('siem.scopeLogSources', { v: join(s.log_sources) }));
    if (!parts.length) return <span className="text-muted">{t('siem.scopeAll')}</span>;
    return (
      <div className="flex flex-wrap gap-1">
        {parts.map((p) => <StatusBadge key={p} tone="neutral" dot={false} label={p} />)}
      </div>
    );
  };
  const kindLabel = (f: SIEMForwarder) => (f.kind === 'syslog' ? `Syslog ${String(f.config.format || 'cef').toUpperCase()}` : t('siem.kindHec'));
  const target = (f: SIEMForwarder) => (f.kind === 'syslog' ? `${f.config.network}://${f.config.address}` : f.config.url || '');

  const columns: Column<SIEMForwarder>[] = [
    {
      key: 'name',
      header: t('siem.fName'),
      className: 'min-w-[200px] max-w-[320px]',
      render: (f) => {
        const Icon = f.kind === 'syslog' ? Server : Share2;
        return (
          <div className="min-w-0">
            <div className="flex items-center gap-2">
              <Icon className="w-3.5 h-3.5 shrink-0 text-muted" aria-hidden="true" />
              <span className="truncate font-medium">{f.name}</span>
            </div>
            <div className="break-words text-xs text-muted">{target(f)}</div>
          </div>
        );
      },
    },
    { key: 'kind', header: t('siem.fKind'), className: 'whitespace-nowrap', render: kindLabel },
    { key: 'scope', header: t('siem.scopeLabel'), render: (f) => scopeChips(f.scope) },
    { key: 'state', header: t('assurance.alerts.colStatus'), render: (f) => <StatusBadge tone={f.enabled ? 'ok' : 'neutral'} label={f.enabled ? t('assurance.common.enabled') : t('assurance.common.disabled')} /> },
    {
      key: 'lag',
      header: t('siem.lag'),
      className: 'whitespace-nowrap text-right',
      headerClassName: 'text-right',
      render: (f) => ((f.lag_seconds ?? 0) > 600 ? <StatusBadge tone="warn" label={lagText(t, f.lag_seconds)} /> : <span className="tabular-nums">{lagText(t, f.lag_seconds)}</span>),
    },
    {
      key: 'backlog',
      header: t('siem.backlog'),
      className: 'text-right',
      headerClassName: 'text-right',
      render: (f) => (f.backlog === undefined ? <span className="text-muted">—</span> : f.backlog > 10000 ? <StatusBadge tone="warn" label={String(f.backlog)} /> : <span className="tabular-nums">{f.backlog}</span>),
    },
    { key: 'sent', header: t('siem.sent'), className: 'text-right tabular-nums', headerClassName: 'text-right', render: (f) => f.sent_total },
    { key: 'last', header: t('siem.lastSent'), className: 'whitespace-nowrap tabular-nums', render: (f) => (f.last_sent_at ? fmtTime(f.last_sent_at) : <span className="text-muted">—</span>) },
  ];
  const failing = fws.filter((f) => f.last_error);

  return (
    <div className="space-y-4" data-testid="siem-forwarders">
      {dialog}
      {toolbar}
      {!enterprise && <Notice tone="info" testId="siem-enterprise">{t('siem.enterprise')}</Notice>}
      {failing.length > 0 && (
        <Notice variant="strip" tone="danger" role="alert" testId="siem-problems">
          {failing.map((f) => (
            <Notice key={f.id} tone="danger" size="xs" className="break-words">
              <b className="font-medium">{f.name}</b> ({t('siem.lastError')}{f.last_error_at ? `, ${fmtTime(f.last_error_at)}` : ''}): {f.last_error}
            </Notice>
          ))}
        </Notice>
      )}
      <Card testId="siem-table">
        <DataTable<SIEMForwarder>
          columns={columns}
          rows={fws}
          rowKey={(f) => f.id}
          rowTestId="siem-row"
          ariaLabel={t('siem.tab')}
          emptyTitle={t('siem.none')}
          onRowClick={canEdit && enterprise ? (f) => open(f) : undefined}
          rowLabel={(f) => f.name}
          rowActions={(f) => (
            <RowActions
              testId="siem-row-actions"
              menuLabel={f.name}
              toggle={{ checked: f.enabled, onChange: () => void toggleEnabled(f), label: `${t('assurance.common.enabled')}: ${f.name}`, disabled: !canEdit || !enterprise, testId: `siem-toggle-${f.id}` }}
              items={[
                { id: 'test', label: testing === f.id ? t('assurance.common.loading') : t('siem.test'), onSelect: () => void test(f), disabled: testing === f.id, hidden: !canEdit || !enterprise },
                { id: 'edit', label: t('assurance.common.edit'), onSelect: () => open(f), hidden: !canEdit || !enterprise },
                { id: 'delete', label: t('assurance.common.delete'), onSelect: () => void del(f), danger: true, hidden: !canEdit },
              ]}
            />
          )}
        />
      </Card>

      <Modal
        open={!!edit}
        onClose={() => setEdit(null)}
        wide
        title={editId ? t('siem.edit') : t('siem.new')}
        footer={<><Btn onClick={() => setEdit(null)}>{t('assurance.common.cancel')}</Btn><Btn variant="primary" onClick={save} loading={busy}>{t('assurance.common.save')}</Btn></>}
      >
        {err && <ErrorBox error={err} />}
        {edit && (
          <div className="grid grid-cols-2 gap-3" data-testid="siem-form">
            <Field label={t('siem.fName')} required><TextInput value={edit.name} onChange={(e) => patch({ name: e.target.value })} /></Field>
            <Field label={t('siem.fKind')}>
              <Select value={edit.kind} disabled={!!editId} onChange={(v) => patch({ kind: v === 'syslog' ? 'syslog' : 'splunk_hec' })} options={[{ value: 'splunk_hec', label: t('siem.kindHec') }, { value: 'syslog', label: 'syslog (TCP/TLS)' }]} />
            </Field>
            {edit.kind === 'splunk_hec' && (
              <>
                <Field label={t('siem.fUrl')} hint={t('siem.fUrlHint')} className="col-span-2"><TextInput value={edit.config.url || ''} onChange={(e) => setCfg({ url: e.target.value })} placeholder="https://splunk.example.com:8088" /></Field>
                <Field label={t('siem.fToken')} hint={editId && edit.token_set ? t('siem.tokenKept') : undefined}><TextInput type="password" autoComplete="new-password" value={edit.token || ''} onChange={(e) => patch({ token: e.target.value })} /></Field>
                <Field label={t('siem.fIndex')}><TextInput value={edit.config.index || ''} onChange={(e) => setCfg({ index: e.target.value })} placeholder="db_audit" /></Field>
                <Field label={t('siem.fSourcetype')}><TextInput value={edit.config.sourcetype || ''} onChange={(e) => setCfg({ sourcetype: e.target.value })} placeholder="qubesight:db_activity" /></Field>
                <Field label={t('siem.fSource')}><TextInput value={edit.config.source || ''} onChange={(e) => setCfg({ source: e.target.value })} placeholder="qubesight" /></Field>
              </>
            )}
            {edit.kind === 'syslog' && (
              <>
                <Field label={t('siem.fNetwork')}><Select value={edit.config.network || 'tls'} onChange={(v) => setCfg({ network: v })} options={[{ value: 'tls', label: 'TLS' }, { value: 'tcp', label: 'TCP' }]} /></Field>
                <Field label={t('siem.fAddress')}><TextInput value={edit.config.address || ''} onChange={(e) => setCfg({ address: e.target.value })} placeholder="siem.example.com:6514" /></Field>
                <Field label={t('siem.fFormat')}><Select value={edit.config.format || 'cef'} onChange={(v) => setCfg({ format: v })} options={[{ value: 'cef', label: 'CEF' }, { value: 'json', label: 'RFC 5424 + JSON' }]} /></Field>
                <Field label={t('siem.fHostname')}><TextInput value={edit.config.hostname || ''} onChange={(e) => setCfg({ hostname: e.target.value })} placeholder="qubesight" /></Field>
              </>
            )}
            {(edit.kind === 'splunk_hec' || edit.config.network === 'tls') && (
              <>
                <Field label={t('siem.fServerName')}><TextInput value={edit.config.server_name || ''} onChange={(e) => setCfg({ server_name: e.target.value })} /></Field>
                <div className="flex items-end pb-1"><Toggle checked={!!edit.config.insecure_skip_verify} onChange={(b) => setCfg({ insecure_skip_verify: b })} label={t('siem.fInsecure')} /></div>
                <Field label={t('siem.fCaPem')} hint={t('siem.fCaPemHint')} className="col-span-2"><Textarea value={edit.config.ca_pem || ''} onChange={(v) => setCfg({ ca_pem: v })} rows={3} mono placeholder={PEM_PLACEHOLDER} /></Field>
              </>
            )}
            <div className="col-span-2 border-t border-border pt-3 text-xs font-semibold text-foreground">{t('siem.scopeLabel')}</div>
            <div className="col-span-2 flex flex-wrap gap-x-6 gap-y-2">
              <Toggle checked={!!edit.scope.session_gate_only} onChange={(b) => setScope({ session_gate_only: b })} label={t('siem.fGateOnly')} />
              <Toggle checked={!!edit.scope.masked_only} onChange={(b) => setScope({ masked_only: b })} label={t('siem.fMaskedOnly')} />
              <Toggle checked={!!edit.scope.include_restored} onChange={(b) => setScope({ include_restored: b })} label={t('siem.fRestored')} />
            </div>
            <Field label={t('siem.fTags')} hint={t('siem.fTagsHint')}><TextInput value={join(edit.scope.tags)} onChange={(e) => setScope({ tags: list(e.target.value) })} placeholder={t('siem.fTagsPh')} /></Field>
            <Field label={t('siem.fUsers')} hint={t('siem.fUsersHint')}><TextInput value={join(edit.scope.db_users)} onChange={(e) => setScope({ db_users: list(e.target.value) })} /></Field>
            <Field label={t('siem.fSources')} hint={t('siem.fSourcesHint')}><TextInput value={join(edit.scope.sources)} onChange={(e) => setScope({ sources: list(e.target.value) })} placeholder="eventhub:azure-db-audit" /></Field>
            <Field label={t('siem.fLogSources')}><TextInput value={join(edit.scope.log_sources)} onChange={(e) => setScope({ log_sources: list(e.target.value) })} placeholder="azure:postgresql" /></Field>
            <Field label={t('siem.fRate')}><NumInput value={edit.rate_limit_eps} min={1} max={100000} onChange={(n) => patch({ rate_limit_eps: n })} /></Field>
            <Field label={t('siem.fBatch')}><NumInput value={edit.batch_size} min={1} max={5000} onChange={(n) => patch({ batch_size: n })} /></Field>
            <Field label={t('siem.fMaxAge')} hint={t('siem.fMaxAgeHint')}><NumInput value={edit.scope.max_age_hours || 48} min={1} max={744} onChange={(n) => setScope({ max_age_hours: n })} /></Field>
            <Field label={t('siem.fStart')} hint={editId ? t('siem.fStartHintEdit') : t('siem.fStartHint')}>
              <TextInput value={edit.start_from || ''} onChange={(e) => patch({ start_from: e.target.value })} placeholder={editId ? '' : 'now'} />
            </Field>
            <div className="col-span-2"><Toggle checked={edit.enabled} onChange={(b) => patch({ enabled: b })} label={t('assurance.alerts.fEnabled')} /></div>
          </div>
        )}
      </Modal>
    </div>
  );
}
