// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useState, useEffect } from 'react';
import { formatZonedDateTime } from '@/lib/timezone';
import { isUnsetTimestamp } from '@/lib/units';
import { RadioTower, Plus, Trash2, PlugZap, Pencil, Layers } from 'lucide-react';
import { CubeLoader } from '@/components/ui/CubeLoader';
import { SkeletonPanel } from '@/components/ui/Skeleton';
import { getCached, setCached, invalidateCache } from '@/lib/cache';
import { useI18n } from '@/i18n';
import { useAutoNotice } from '@/lib/useAutoNotice';
import { useConfigAccess } from '@/components/shell/useConfigAccess';
import EnterpriseLock from '@/components/edition/EnterpriseLock';
import { RemovedStreamNote, RemovedStreamsBar, useRemovedStreams } from './RemovedStreams';
import LicensePausedNotice, { capabilityOff } from './LicensePausedNotice';
import { ConnectionBadge, NameCell, StreamEmpty, StreamNotice, StreamToolbar, WorkerBadge, type Notice } from './StreamParts';
import { useConfirm } from '@/components/ui/ConfirmModal';
import Button from '@/components/ui/Button';
import { Card } from '@/components/ui/Card';
import DataTable, { type Column } from '@/components/ui/DataTable';
import RowActions from '@/components/ui/RowActions';
import CopyField from '@/components/ui/CopyField';
import { Field, Modal } from '@/components/assurance/shared';
import { localizeApiBody } from '@/lib/apiError';

// AWS Kinesis Data Streams ingest:
//   - RDS/Aurora Database Activity Streams (aws-rds-das-<resource id>; KMS-encrypted, the worker recognises and decrypts the record type),
//   - RDS/Aurora -> CloudWatch Logs -> subscription filter -> Kinesis -> worker.
// Accepted records: DAS envelope, CloudWatch Logs envelope (logEvents), JSON array, records envelope, single-event JSON.

interface KinesisIntegration {
  id: string;
  name: string;
  region: string;
  stream: string;
  enabled: boolean;
  status: string;
  status_detail: string;
  status_detail_en?: string;
  kind?: 'das' | 'cloudwatch';
  has_keys: boolean;
  event_count: number;
  last_event_at: string;
}

/** List and action responses share one envelope; every field is optional because errors carry only error/detail. */
interface ApiBody {
  integrations?: KinesisIntegration[];
  default_region?: string;
  cap_off?: boolean;
  status?: string;
  ok?: boolean;
  error?: string;
  message?: string;
  detail?: string;
}

const errText = (e: unknown) => (e instanceof Error ? e.message : String(e));

type FormState = {
  name: string;
  region: string;
  stream: string;
  access_key: string;
  secret_key: string;
};

const initialForm: FormState = { name: '', region: '', stream: '', access_key: '', secret_key: '' };

const KINESIS_ACTIONS = 'kinesis:DescribeStreamSummary,kinesis:GetShardIterator,kinesis:GetRecords,kinesis:ListShards';

export default function KinesisView() {
  const { t, locale } = useI18n();
  // Integrations whose every source was removed in Source Health are hidden by default (Source Health is the single source of truth).
  const rs = useRemovedStreams('kinesis');
  // Adding, editing, testing and deleting need a configuration role (the server answers 403 to analysts and DBAs).
  const { canConfigure } = useConfigAccess();
  // Without a licence (trial or licence ended) the list is read-only: sources show as paused and editing is off.
  const [capOff, setCapOff] = useState(false);
  const canEdit = canConfigure && !capOff;
  const [ask, confirmEl] = useConfirm();
  const [integrations, setIntegrations] = useState<KinesisIntegration[]>([]);
  const [loading, setLoading] = useState(true);
  const [showForm, setShowForm] = useState(false);
  const [form, setForm] = useState<FormState>(initialForm);
  // Region the add form suggests: the server returns the installation's own AWS region (IMDS), else the newest integration's region.
  const [defaultRegion, setDefaultRegion] = useState('');
  const [editingId, setEditingId] = useState<string | null>(null);
  const [saving, setSaving] = useState(false);
  const [testingId, setTestingId] = useState<string | null>(null);
  const [deletingId, setDeletingId] = useState<string | null>(null);
  const [notice, setNotice] = useAutoNotice<Notice>(7000);

  const showNotice = (type: 'success' | 'error' | 'info', message: string) => setNotice({ type, message });

  // background: the 20 s poll; a failed poll does not raise a notice, so it never overwrites the result of the user's own action.
  const loadIntegrations = async (force = false, background = false) => {
    const key = '/api/v1/kinesis/integrations';
    setLoading(true);
    try {
      if (!force) {
        const cached = getCached<ApiBody>(key);
        if (cached) { setIntegrations(cached.integrations || []); setCapOff(!!cached.cap_off); if (cached.default_region) setDefaultRegion(cached.default_region); setLoading(false); }
      }
      const res = await fetch(key);
      const data = localizeApiBody<ApiBody>(await res.json());
      const off = capabilityOff(res);
      setCapOff(off);
      if (res.status === 501) {
        // Older server: the list itself is closed (the Enterprise lock is shown, no error notice).
        setIntegrations([]);
        return;
      }
      if (res.ok) {
        setIntegrations(data.integrations || []);
        if (typeof data.default_region === 'string') setDefaultRegion(data.default_region);
        setCached(key, { ...data, cap_off: off }, 30000);
      } else {
        if (!background) showNotice('error', data.error || t('kinesis.errors.loadFailed'));
      }
    } catch (e) {
      if (!background) showNotice('error', errText(e) || t('kinesis.errors.connection'));
    } finally {
      setLoading(false);
    }
  };

  useEffect(() => {
    loadIntegrations();
    const iv = setInterval(() => loadIntegrations(false, true), 20000);
    return () => clearInterval(iv);
  }, []);

  const handleSave = async () => {
    if (!form.name.trim() || !form.region.trim() || !form.stream.trim()) {
      showNotice('error', t('kinesis.errors.requiredFields'));
      return;
    }
    setSaving(true);
    try {
      const res = await fetch('/api/v1/kinesis/integrations', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          id: editingId || undefined,
          name: form.name.trim(),
          region: form.region.trim(),
          stream: form.stream.trim(),
          access_key: form.access_key.trim() || undefined,
          secret_key: form.secret_key.trim() || undefined,
        }),
      });
      const data = localizeApiBody<ApiBody>(await res.json());
      if (!res.ok || data.status === 'error') throw new Error(data.error || data.message || t('kinesis.errors.saveFailed'));
      showNotice('success', data.message || t('kinesis.notices.saved'));
      setShowForm(false);
      invalidateCache('/api/v1/kinesis/integrations');
      await loadIntegrations(true);
    } catch (e) {
      showNotice('error', errText(e));
    } finally {
      setSaving(false);
    }
  };

  const handleTest = async (it: KinesisIntegration) => {
    setTestingId(it.id);
    try {
      const res = await fetch('/api/v1/kinesis/test', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ id: it.id }),
      });
      // 4xx answers carry only error/detail; a non-JSON body is not shown as a parse error.
      const data = localizeApiBody<ApiBody>(await res.json().catch(() => ({})));
      if (data.ok) showNotice('success', data.detail || t('kinesis.notices.testOk'));
      else showNotice('error', data.message || data.error || data.detail || t('kinesis.notices.testFail'));
      await loadIntegrations(true);
    } catch (e) {
      showNotice('error', errText(e));
    } finally {
      setTestingId(null);
    }
  };

  const handleDelete = async (it: KinesisIntegration) => {
    if (!(await ask({ title: t('kinesis.deleteConfirmTitle'), body: t('kinesis.deleteConfirm', { name: it.name }), confirmLabel: t('common.delete') }))) return;
    setDeletingId(it.id);
    try {
      const res = await fetch(`/api/v1/kinesis/integrations?id=${encodeURIComponent(it.id)}`, { method: 'DELETE' });
      const data = localizeApiBody<ApiBody>(await res.json());
      if (!res.ok || data.status === 'error') throw new Error(data.error || t('kinesis.errors.deleteFailed'));
      showNotice('success', data.message || t('kinesis.notices.deleted'));
      invalidateCache('/api/v1/kinesis/integrations');
      await loadIntegrations(true);
    } catch (e) {
      showNotice('error', errText(e));
    } finally {
      setDeletingId(null);
    }
  };

  const inputCls = "w-full bg-surface-2 border border-border rounded-lg px-3 py-2 text-xs text-foreground focus:outline-none focus:border-primary";
  const nf = new Intl.NumberFormat(locale === 'en' ? 'en-US' : 'tr-TR');
  const openNew = () => { setForm({ ...initialForm, region: defaultRegion }); setEditingId(null); setShowForm(true); };
  const visible = integrations.filter((it) => rs.showRemoved || !rs.isRemoved(it.name));
  const columns: Column<KinesisIntegration>[] = [
    {
      key: 'name',
      header: t('kinesis.col.name'),
      render: (it) => (
        <NameCell name={it.name} detail={(locale === 'en' && it.status_detail_en) ? it.status_detail_en : it.status_detail} failed={it.status === 'failed'}>
          {rs.isRemoved(it.name) && <RemovedStreamNote assets={rs.removedByName.get(it.name)?.removed_assets || []} onRestored={rs.reload} />}
        </NameCell>
      ),
    },
    { key: 'status', header: t('kinesis.col.status'), render: (it) => <ConnectionBadge ns="kinesis" status={it.status} /> },
    { key: 'kind', header: t('kinesis.col.kind'), className: 'whitespace-nowrap text-xs', render: (it) => (it.kind ? t(`kinesis.kind.${it.kind}`) : '—') },
    { key: 'region', header: t('kinesis.form.region'), render: (it) => <span className="font-mono text-xs">{it.region}</span> },
    { key: 'stream', header: t('kinesis.col.stream'), render: (it) => <span className="block max-w-[16rem] truncate font-mono text-xs" title={it.stream}>{it.stream}</span> },
    { key: 'keys', header: t('kinesis.col.credentials'), className: 'whitespace-nowrap text-xs', render: (it) => (it.has_keys ? t('kinesis.card.keysStored') : <span className="text-muted">{t('kinesis.col.workerIdentity')}</span>) },
    { key: 'events', header: t('kinesis.card.eventsReceived'), className: 'text-right tabular-nums', headerClassName: 'text-right', render: (it) => nf.format(it.event_count) },
    {
      key: 'last',
      header: t('kinesis.card.lastEvent'),
      className: 'whitespace-nowrap',
      render: (it) => (it.event_count > 0 && !isUnsetTimestamp(it.last_event_at) ? formatZonedDateTime(it.last_event_at) : <span className="text-muted">{t('kinesis.card.noEvents')}</span>),
    },
    { key: 'worker', header: t('kinesis.card.workerStatus'), render: (it) => <WorkerBadge ns="kinesis" enabled={it.enabled} status={it.status} /> },
  ];

  return (
    <div className="flex h-full min-h-0 w-full min-w-0 flex-col gap-4 overflow-y-auto p-4 custom-scrollbar sm:p-6">
      <StreamToolbar ns="kinesis" guide="integrations/aws-kinesis/" loading={loading} onRefresh={() => loadIntegrations(true)} onNew={openNew}
        canEdit={canEdit} canConfigure={canConfigure} showNew={integrations.length > 0} />
      <StreamNotice notice={notice} onClose={() => setNotice(null)} />

      {loading && integrations.length === 0 ? (
        <SkeletonPanel cards={0} rows={3} cols={4} />
      ) : integrations.length === 0 && capOff ? (
        <div className="mx-auto w-full max-w-2xl"><EnterpriseLock feature="AWS Kinesis" /></div>
      ) : integrations.length === 0 ? (
        <StreamEmpty icon={RadioTower} title={t('kinesis.empty.title')} testId="kinesis-steps" steps={[
          { id: 'aws', title: t('kinesis.empty.step1'), info: t('kinesis.empty.step1Info') },
          { id: 'iam', title: t('kinesis.empty.step2'), info: t('kinesis.empty.step2Info'), slot: <CopyField value={KINESIS_ACTIONS} label={t('kinesis.empty.step2')} /> },
          { id: 'add', title: t('kinesis.empty.step3'), info: t('kinesis.empty.step3Info') },
          { id: 'events', title: t('kinesis.empty.step4'), info: t('kinesis.empty.step4Info') },
        ]} action={canEdit ? (
          <Button variant="primary" size="sm" onClick={openNew} data-testid="kinesis-add-first"><Plus className="h-3.5 w-3.5" aria-hidden="true" />{t('kinesis.empty.addFirst')}</Button>
        ) : undefined} />
      ) : (
        <div className="space-y-3 w-full min-w-0">
          {capOff && <LicensePausedNotice kind="kinesis" names={integrations.map((i) => i.name)} />}
          <RemovedStreamsBar count={integrations.filter((i) => rs.isRemoved(i.name)).length} show={rs.showRemoved} onToggle={() => rs.setShowRemoved(!rs.showRemoved)} />
          <Card className="overflow-hidden">
            <DataTable
              testId="kinesis-table"
              rowTestId="kinesis-row"
              ariaLabel={t('hubs.streams.kinesis')}
              columns={columns}
              rows={visible}
              rowKey={(it) => it.id}
              rowActions={(it) => (
                <RowActions
                  testId={`kinesis-actions-${it.id}`}
                  menuLabel={t('kinesis.col.actionsFor', { name: it.name })}
                  items={[
                    { id: 'test', label: testingId === it.id ? t('kinesis.col.testing') : t('common.test'), icon: PlugZap, onSelect: () => handleTest(it), disabled: testingId === it.id, hidden: !canEdit },
                    {
                      id: 'edit', label: t('common.edit'), icon: Pencil, hidden: !canEdit,
                      onSelect: () => { setForm({ name: it.name, region: it.region, stream: it.stream, access_key: '', secret_key: '' }); setEditingId(it.id); setShowForm(true); },
                    },
                    { id: 'delete', label: t('common.delete'), icon: Trash2, onSelect: () => handleDelete(it), danger: true, disabled: deletingId === it.id, hidden: !canEdit },
                  ]}
                />
              )}
            />
          </Card>
        </div>
      )}

      {showForm && canEdit && (
        <Modal
          open
          onClose={() => setShowForm(false)}
          dismissible={!saving}
          testId="kinesis-form-dialog"
          title={<span className="flex items-center gap-2"><Layers className="w-4 h-4 text-warning" />{editingId ? t('kinesis.form.editTitle') : t('kinesis.form.newTitle')}</span>}
          footer={(
            <>
              <button onClick={() => setShowForm(false)} disabled={saving} className="px-3.5 py-1.5 rounded-lg border border-border bg-surface-2 text-xs font-semibold text-foreground cursor-pointer disabled:opacity-50">{t('common.cancel')}</button>
              <button onClick={handleSave} disabled={saving || !form.name.trim() || !form.region.trim() || !form.stream.trim()}
                className="px-4 py-1.5 rounded-lg bg-primary hover:brightness-110 text-primary-foreground text-xs font-bold flex items-center gap-1.5 cursor-pointer disabled:opacity-50 transition">
                {saving && <CubeLoader className="w-3.5 h-3.5 animate-spin" />}
                {saving ? t('kinesis.form.saving') : t('common.save')}
              </button>
            </>
          )}
        >

            <div className="space-y-3">
              <Field label={t('kinesis.form.name')} required note={<>{t('kinesis.form.sourceLabel')} <span className="font-mono">kinesis:{form.name || t('kinesis.form.sourceNamePlaceholder')}</span></>}>
                <input value={form.name} onChange={e => setForm(p => ({ ...p, name: e.target.value }))} placeholder={t('kinesis.form.namePh')}
                  className={inputCls} />
              </Field>
              <Field label={t('kinesis.form.region')} required>
                <input value={form.region} onChange={e => setForm(p => ({ ...p, region: e.target.value }))} placeholder={t('kinesis.form.regionPh')}
                  className={inputCls + " font-mono"} />
              </Field>
              <Field label={t('kinesis.form.stream')} required hint={t('kinesis.form.streamInfo')}>
                <input value={form.stream} onChange={e => setForm(p => ({ ...p, stream: e.target.value }))} placeholder={t('kinesis.form.streamPh')}
                  className={inputCls + " font-mono"} />
              </Field>
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                <Field label="Access Key ID" hint={t('kinesis.form.keysInfo')} guide="integrations/aws-kinesis/">
                  <input type="password" value={form.access_key} onChange={e => setForm(p => ({ ...p, access_key: e.target.value }))}
                    placeholder="AKIA..."
                    className={inputCls + " font-mono"} />
                </Field>
                <Field label="Secret Access Key">
                  <input type="password" value={form.secret_key} onChange={e => setForm(p => ({ ...p, secret_key: e.target.value }))}
                    placeholder="••••••"
                    className={inputCls + " font-mono"} />
                </Field>
              </div>
            </div>

        </Modal>
      )}
      {confirmEl}
    </div>
  );
}
