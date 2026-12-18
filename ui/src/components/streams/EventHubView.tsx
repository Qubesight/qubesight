// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useState, useEffect } from 'react';
import { formatZonedDateTime } from '@/lib/timezone';
import { isUnsetTimestamp } from '@/lib/units';
import { Radio, Plus, Trash2, PlugZap, Pencil } from 'lucide-react';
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
import StatusBadge from '@/components/ui/StatusBadge';
import { Field, Modal } from '@/components/assurance/shared';
import { localizeApiBody } from '@/lib/apiError';

// Event Hub ingest: Azure Event Hubs (Kafka protocol, SASL-SSL on 9093) or any Kafka-compatible bus. The worker consumes the topic and
// writes events with source='eventhub:<name>'.

interface EventHubIntegration {
  id: string;
  name: string;
  bootstrap: string;
  topic: string;
  consumer_group: string;
  use_tls: boolean;
  enabled: boolean;
  status: string;
  status_detail: string;
  status_detail_en?: string;
  has_conn_string: boolean;
  conn_string_mask?: string;
  sasl_mechanism?: string;
  sasl_user?: string;
  event_count: number;
  last_event_at: string;
  created_at: string;
}

/** List and action responses share one envelope; every field is optional because errors carry only error/detail. */
interface ApiBody {
  integrations?: EventHubIntegration[];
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
  bootstrap: string;
  topic: string;
  consumer_group: string;
  connection_string: string;
  sasl_mechanism: string;
  sasl_user: string;
  use_tls: boolean;
};

const initialForm: FormState = {
  name: '',
  bootstrap: '',
  topic: '',
  consumer_group: '$Default',
  connection_string: '',
  sasl_mechanism: 'plain',
  sasl_user: '',
  use_tls: true,
};

export default function EventHubView() {
  const { t, locale } = useI18n();
  // Integrations whose every source was removed in Source Health are hidden by default (Source Health is the single source of truth).
  const rs = useRemovedStreams('eventhub');
  // Adding, editing, testing and deleting need a configuration role (the server answers 403 to analysts and DBAs).
  const { canConfigure } = useConfigAccess();
  // Without a licence (trial or licence ended) the list is read-only: sources show as paused and editing is off.
  const [capOff, setCapOff] = useState(false);
  const canEdit = canConfigure && !capOff;
  const [ask, confirmEl] = useConfirm();
  const [integrations, setIntegrations] = useState<EventHubIntegration[]>([]);
  const [loading, setLoading] = useState(true);
  const [showForm, setShowForm] = useState(false);
  const [form, setForm] = useState<FormState>(initialForm);
  const [editingId, setEditingId] = useState<string | null>(null);
  const [saving, setSaving] = useState(false);
  const [testingId, setTestingId] = useState<string | null>(null);
  const [deletingId, setDeletingId] = useState<string | null>(null);
  const [notice, setNotice] = useAutoNotice<Notice>(6000);

  const showNotice = (type: 'success' | 'error' | 'info', message: string) => setNotice({ type, message });

  // background: the 20 s poll; a failed poll does not raise a notice, so it never overwrites the result of the user's own action.
  const loadIntegrations = async (force = false, background = false) => {
    const key = '/api/v1/eventhub/integrations';
    setLoading(true);
    try {
      if (!force) {
        const cached = getCached<ApiBody>(key);
        if (cached) {
          setIntegrations(cached.integrations || []); setCapOff(!!cached.cap_off);
          setLoading(false);
        }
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
        setCached(key, { ...data, cap_off: off }, 30000);
      } else {
        if (!background) showNotice('error', data.error || t('eventhub.errors.loadFailed'));
      }
    } catch (e) {
      if (!background) showNotice('error', errText(e) || t('eventhub.errors.connection'));
    } finally {
      setLoading(false);
    }
  };

  useEffect(() => {
    loadIntegrations();
    const iv = setInterval(() => loadIntegrations(false, true), 20000);
    return () => clearInterval(iv);
  }, []);

  const openCreate = () => {
    setForm(initialForm);
    setEditingId(null);
    setShowForm(true);
  };

  const openEdit = (it: EventHubIntegration) => {
    setForm({
      name: it.name,
      bootstrap: it.bootstrap,
      topic: it.topic,
      consumer_group: it.consumer_group || '$Default',
      connection_string: '',
      sasl_mechanism: it.sasl_mechanism || 'plain',
      sasl_user: it.sasl_user || '',
      use_tls: it.use_tls,
    });
    setEditingId(it.id);
    setShowForm(true);
  };

  const handleSave = async () => {
    if (!form.name.trim() || !form.bootstrap.trim() || !form.topic.trim()) {
      showNotice('error', t('eventhub.errors.requiredFields'));
      return;
    }
    setSaving(true);
    try {
      const res = await fetch('/api/v1/eventhub/integrations', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          id: editingId || undefined,
          name: form.name.trim(),
          bootstrap: form.bootstrap.trim(),
          topic: form.topic.trim(),
          consumer_group: form.consumer_group.trim(),
          connection_string: form.connection_string.trim() || undefined,
          sasl_mechanism: form.sasl_mechanism,
          sasl_user: form.sasl_user.trim() || undefined,
          use_tls: form.use_tls,
        }),
      });
      const data = localizeApiBody<ApiBody>(await res.json());
      if (!res.ok || data.status === 'error') throw new Error(data.error || data.message || t('eventhub.errors.saveFailed'));
      showNotice('success', data.message || t('eventhub.notices.saved'));
      setShowForm(false);
      invalidateCache('/api/v1/eventhub/integrations');
      await loadIntegrations(true);
    } catch (e) {
      showNotice('error', errText(e));
    } finally {
      setSaving(false);
    }
  };

  const handleTest = async (it: EventHubIntegration) => {
    setTestingId(it.id);
    try {
      const res = await fetch('/api/v1/eventhub/test', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ id: it.id }),
      });
      // 4xx answers carry only error/detail; a non-JSON body is not shown as a parse error.
      const data = localizeApiBody<ApiBody>(await res.json().catch(() => ({})));
      if (data.ok) {
        showNotice('success', data.detail || t('eventhub.notices.testOk'));
      } else {
        showNotice('error', data.message || data.error || data.detail || t('eventhub.notices.testFail'));
      }
      await loadIntegrations(true);
    } catch (e) {
      showNotice('error', errText(e));
    } finally {
      setTestingId(null);
    }
  };

  const handleDelete = async (it: EventHubIntegration) => {
    if (!(await ask({ title: t('eventhub.deleteConfirmTitle'), body: t('eventhub.deleteConfirm', { name: it.name }), confirmLabel: t('common.delete') }))) return;
    setDeletingId(it.id);
    try {
      const res = await fetch(`/api/v1/eventhub/integrations?id=${encodeURIComponent(it.id)}`, { method: 'DELETE' });
      const data = localizeApiBody<ApiBody>(await res.json());
      if (!res.ok || data.status === 'error') throw new Error(data.error || t('eventhub.errors.deleteFailed'));
      showNotice('success', data.message || t('eventhub.notices.deleted'));
      invalidateCache('/api/v1/eventhub/integrations');
      await loadIntegrations(true);
    } catch (e) {
      showNotice('error', errText(e));
    } finally {
      setDeletingId(null);
    }
  };

  const nf = new Intl.NumberFormat(locale === 'en' ? 'en-US' : 'tr-TR');
  const visible = integrations.filter((it) => rs.showRemoved || !rs.isRemoved(it.name));
  const columns: Column<EventHubIntegration>[] = [
    {
      key: 'name',
      header: t('eventhub.col.name'),
      render: (it) => (
        <NameCell name={it.name} detail={(locale === 'en' && it.status_detail_en) ? it.status_detail_en : it.status_detail} failed={it.status === 'failed'}>
          {rs.isRemoved(it.name) && <RemovedStreamNote assets={rs.removedByName.get(it.name)?.removed_assets || []} onRestored={rs.reload} />}
        </NameCell>
      ),
    },
    { key: 'status', header: t('eventhub.col.status'), render: (it) => <ConnectionBadge ns="eventhub" status={it.status} /> },
    { key: 'bootstrap', header: t('eventhub.col.bootstrap'), render: (it) => <span className="block max-w-[16rem] truncate font-mono text-xs" title={it.bootstrap}>{it.bootstrap}</span> },
    { key: 'topic', header: t('eventhub.col.topic'), render: (it) => <span className="font-mono text-xs">{it.topic}</span> },
    { key: 'group', header: t('eventhub.form.consumerGroup'), render: (it) => <span className="font-mono text-xs">{it.consumer_group}</span> },
    {
      key: 'security',
      header: t('eventhub.col.security'),
      render: (it) => (
        <span className="inline-flex items-center gap-2" title={it.conn_string_mask || undefined}>
          <StatusBadge tone={it.use_tls ? 'ok' : 'neutral'} label={it.use_tls ? t('eventhub.card.tlsOn') : t('eventhub.card.tlsOff')} />
          {it.has_conn_string && <span className="font-mono text-xs text-muted">{(it.sasl_mechanism || 'plain').toUpperCase()}</span>}
        </span>
      ),
    },
    { key: 'events', header: t('eventhub.card.eventsReceived'), className: 'text-right tabular-nums', headerClassName: 'text-right', render: (it) => nf.format(it.event_count) },
    {
      key: 'last',
      header: t('eventhub.card.lastEvent'),
      className: 'whitespace-nowrap',
      render: (it) => (it.event_count > 0 && !isUnsetTimestamp(it.last_event_at) ? formatZonedDateTime(it.last_event_at) : <span className="text-muted">{t('eventhub.card.noEvents')}</span>),
    },
    { key: 'worker', header: t('eventhub.card.workerStatus'), render: (it) => <WorkerBadge ns="eventhub" enabled={it.enabled} status={it.status} /> },
  ];

  return (
    <div className="flex h-full min-h-0 w-full min-w-0 flex-col gap-4 overflow-y-auto p-4 custom-scrollbar sm:p-6">
      <StreamToolbar ns="eventhub" guide="integrations/azure-event-hub/" loading={loading} onRefresh={() => loadIntegrations(true)} onNew={openCreate}
        canEdit={canEdit} canConfigure={canConfigure} showNew={integrations.length > 0} />
      <StreamNotice notice={notice} onClose={() => setNotice(null)} />

      {loading && integrations.length === 0 ? (
        <SkeletonPanel cards={0} rows={3} cols={4} />
      ) : integrations.length === 0 && capOff ? (
        <div className="mx-auto w-full max-w-2xl"><EnterpriseLock feature="Azure Event Hubs" /></div>
      ) : integrations.length === 0 ? (
        <StreamEmpty icon={Radio} title={t('eventhub.empty.title')} testId="eventhub-steps" steps={[
          { id: 'azure', title: t('eventhub.empty.step1'), info: t('eventhub.empty.step1Info') },
          { id: 'add', title: t('eventhub.empty.step2'), info: t('eventhub.empty.step2Info') },
          { id: 'test', title: t('eventhub.empty.step3') },
          { id: 'events', title: t('eventhub.empty.step4'), info: t('eventhub.empty.step4Info') },
        ]} action={canEdit ? (
          <Button variant="primary" size="sm" onClick={openCreate} data-testid="eventhub-add-first"><Plus className="h-3.5 w-3.5" aria-hidden="true" />{t('eventhub.empty.addFirst')}</Button>
        ) : undefined} />
      ) : (
        <div className="space-y-3 w-full min-w-0">
          {capOff && <LicensePausedNotice kind="eventhub" names={integrations.map((i) => i.name)} />}
          <RemovedStreamsBar count={integrations.filter((i) => rs.isRemoved(i.name)).length} show={rs.showRemoved} onToggle={() => rs.setShowRemoved(!rs.showRemoved)} />
          <Card className="overflow-hidden">
            <DataTable
              testId="eventhub-table"
              rowTestId="eventhub-row"
              ariaLabel={t('hubs.streams.eventhub')}
              columns={columns}
              rows={visible}
              rowKey={(it) => it.id}
              rowActions={(it) => (
                <RowActions
                  testId={`eventhub-actions-${it.id}`}
                  menuLabel={t('eventhub.col.actionsFor', { name: it.name })}
                  items={[
                    { id: 'test', label: testingId === it.id ? t('eventhub.col.testing') : t('common.test'), icon: PlugZap, onSelect: () => handleTest(it), disabled: testingId === it.id, hidden: !canEdit },
                    { id: 'edit', label: t('common.edit'), icon: Pencil, onSelect: () => openEdit(it), hidden: !canEdit },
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
          testId="eventhub-form-dialog"
          title={(
            <span className="flex items-center gap-2">
              <Radio className="w-4 h-4 text-primary" />
              {editingId ? t('eventhub.form.editTitle') : t('eventhub.form.newTitle')}
            </span>
          )}
          footer={<>
              <button
                onClick={() => setShowForm(false)}
                disabled={saving}
                className="px-3.5 py-1.5 rounded-lg border border-border bg-surface-2 text-xs font-semibold text-foreground cursor-pointer disabled:opacity-50"
              >
                {t('common.cancel')}
              </button>
              <button
                onClick={handleSave}
                disabled={saving || !form.name.trim() || !form.bootstrap.trim() || !form.topic.trim()}
                className="px-4 py-1.5 rounded-lg bg-primary hover:brightness-110 text-primary-foreground text-xs font-bold flex items-center gap-1.5 cursor-pointer disabled:opacity-50 transition"
              >
                {saving && <CubeLoader className="w-3.5 h-3.5 animate-spin" />}
                {saving ? t('eventhub.form.saving') : t('common.save')}
              </button>
            </>}
        >
            <div className="space-y-3">
              <Field label={t('eventhub.form.name')} required note={<>{t('eventhub.form.sourceLabel')} <span className="font-mono">eventhub:{form.name || t('eventhub.form.sourceNamePlaceholder')}</span></>}>
                <input
                  value={form.name}
                  onChange={e => setForm(p => ({ ...p, name: e.target.value }))}
                  placeholder={t('eventhub.form.namePh')}
                  className="w-full bg-surface-2 border border-border rounded-lg px-3 py-2 text-xs text-foreground focus:outline-none focus:border-primary"
                />
              </Field>
              <Field label={t('eventhub.form.bootstrap')} required hint={t('eventhub.form.bootstrapInfo')}>
                <input
                  value={form.bootstrap}
                  onChange={e => setForm(p => ({ ...p, bootstrap: e.target.value }))}
                  placeholder={t('eventhub.form.bootstrapPh')}
                  className="w-full bg-surface-2 border border-border rounded-lg px-3 py-2 text-xs font-mono text-foreground focus:outline-none focus:border-primary"
                />
              </Field>
              <Field label={t('eventhub.form.topic')} required>
                <input
                  value={form.topic}
                  onChange={e => setForm(p => ({ ...p, topic: e.target.value }))}
                  placeholder={t('eventhub.form.topicPh')}
                  className="w-full bg-surface-2 border border-border rounded-lg px-3 py-2 text-xs font-mono text-foreground focus:outline-none focus:border-primary"
                />
              </Field>
              <Field label={t('eventhub.form.consumerGroup')}>
                <input
                  value={form.consumer_group}
                  onChange={e => setForm(p => ({ ...p, consumer_group: e.target.value }))}
                  placeholder="$Default"
                  className="w-full bg-surface-2 border border-border rounded-lg px-3 py-2 text-xs font-mono text-foreground focus:outline-none focus:border-primary"
                />
              </Field>
              <Field label={t('eventhub.form.connString')} hint={t('eventhub.form.connStringHint')} guide="integrations/azure-event-hub/">
                <input
                  type="password"
                  value={form.connection_string}
                  onChange={e => setForm(p => ({ ...p, connection_string: e.target.value }))}
                  placeholder="Endpoint=sb://…;SharedAccessKey=…"
                  className="w-full bg-surface-2 border border-border rounded-lg px-3 py-2 text-xs font-mono text-foreground focus:outline-none focus:border-primary"
                />
              </Field>
              <div className="grid grid-cols-2 gap-3">
                <Field label={t('eventhub.form.saslMechanism')}>
                  <select
                    value={form.sasl_mechanism}
                    onChange={e => setForm(p => ({ ...p, sasl_mechanism: e.target.value }))}
                    className="w-full bg-surface-2 border border-border rounded-lg px-3 py-2 text-xs text-foreground cursor-pointer focus:outline-none focus:border-primary"
                  >
                    <option value="plain">PLAIN — Azure Event Hubs</option>
                    <option value="scram512">SCRAM-SHA-512 — Amazon MSK</option>
                    <option value="scram256">SCRAM-SHA-256 — Amazon MSK</option>
                  </select>
                </Field>
                <Field label={t('eventhub.form.saslUser')}>
                  <input
                    type="text"
                    value={form.sasl_user}
                    onChange={e => setForm(p => ({ ...p, sasl_user: e.target.value }))}
                    placeholder={t('eventhub.form.saslUserPh')}
                    disabled={form.sasl_mechanism === 'plain'}
                    className="w-full bg-surface-2 border border-border rounded-lg px-3 py-2 text-xs font-mono text-foreground focus:outline-none focus:border-primary disabled:opacity-50"
                  />
                </Field>
              </div>
              <label className="flex items-center gap-2 cursor-pointer">
                <input
                  type="checkbox"
                  checked={form.use_tls}
                  onChange={e => setForm(p => ({ ...p, use_tls: e.target.checked }))}
                  className="accent-primary"
                />
                <span className="text-xs text-foreground font-medium">{t('eventhub.form.useTls')}</span>
                <span className="text-xs text-muted">{t('eventhub.form.tlsHint')}</span>
              </label>
            </div>

        </Modal>
      )}
      {confirmEl}
    </div>
  );
}
