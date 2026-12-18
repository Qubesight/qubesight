// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useState, useEffect } from 'react';
import { formatZonedDateTime } from '@/lib/timezone';
import { isUnsetTimestamp } from '@/lib/units';
import { ScrollText, Plus, Trash2, PlugZap, Pencil, Layers, Search, AlertCircle } from 'lucide-react';
import { CubeLoader } from '@/components/ui/CubeLoader';
import { SkeletonPanel } from '@/components/ui/Skeleton';
import { getCached, setCached, invalidateCache } from '@/lib/cache';
import { useI18n } from '@/i18n';
import { useAutoNotice } from '@/lib/useAutoNotice';
import { useConfigAccess } from '@/components/shell/useConfigAccess';
import EnterpriseLock from '@/components/edition/EnterpriseLock';
import { RemovedStreamNote, RemovedStreamsBar, useRemovedStreams } from './RemovedStreams';
import LicensePausedNotice, { capabilityOff } from './LicensePausedNotice';
import { ConnectionBadge, StreamEmpty, StreamNotice, StreamToolbar, type Notice } from './StreamParts';
import { useConfirm } from '@/components/ui/ConfirmModal';
import Button from '@/components/ui/Button';
import { Card } from '@/components/ui/Card';
import MetaList from '@/components/ui/MetaList';
import RowActions from '@/components/ui/RowActions';
import StatusBadge from '@/components/ui/StatusBadge';
import CopyField from '@/components/ui/CopyField';
import { Field, Modal } from '@/components/assurance/shared';
import { localizeApiBody } from '@/lib/apiError';
import { HistoryCardLine, HistoryFormRow, historyFromValue, type HistoryMode, type HistoryView } from './CloudWatchHistory';

// AWS CloudWatch Logs read directly (no Kinesis, no subscription filter): the RDS/Aurora audit log groups are chosen and the worker reads
// each group with FilterLogEvents (cursor + overlap, one shared quota per region, one reader per group in a cluster). Per-group read state
// (cursor, lag, events / quarantined / duplicates / throttled, reading node) comes from the table the worker writes.

interface GroupState {
  log_group: string;
  cursor_at: string;
  lag_seconds: number;
  last_poll_at: string;
  last_event_at: string;
  events_total: number;
  quarantined_total: number;
  duplicates_total: number;
  throttled_total: number;
  last_error: string;
  reader: string;
}

interface CwlIntegration {
  id: string;
  name: string;
  region: string;
  log_groups: string[];
  log_group_prefix: string;
  role_arn: string;
  external_id: string;
  start_lookback_minutes: number;
  overlap_seconds: number;
  enabled: boolean;
  status: string;
  status_detail: string;
  status_detail_en?: string;
  has_keys: boolean;
  event_count: number;
  last_event_at: string;
  groups: GroupState[];
  filter_tps_quota: number;
  reader_tps: number;
  history?: HistoryView;
  history_event_count?: number;
}

interface LogGroupItem { name: string; arn: string; stored_bytes: number }

/** List and action responses share one envelope; every field is optional because errors carry only error/detail. */
interface ApiBody {
  integrations?: CwlIntegration[];
  default_region?: string;
  cap_off?: boolean;
  log_groups?: LogGroupItem[];
  truncated?: boolean;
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
  groups: string;
  prefix: string;
  lookback: string;
  overlap: string;
  role_arn: string;
  external_id: string;
  access_key: string;
  secret_key: string;
  clear_keys: boolean;
  history_mode: HistoryMode;
  history_date: string;
};

const initialForm: FormState = {
  name: '', region: '', groups: '', prefix: '', lookback: '0', overlap: '300', role_arn: '', external_id: '', access_key: '', secret_key: '', clear_keys: false,
  history_mode: 'off', history_date: '',
};

const API = '/api/v1/cloudwatch-logs/integrations';

const CWL_ACTIONS = 'logs:FilterLogEvents,logs:DescribeLogStreams,logs:DescribeLogGroups';

export default function CloudWatchLogsView() {
  const { t, locale } = useI18n();
  // Integrations whose every source was removed in Source Health are hidden by default (Source Health is the single source of truth).
  const rs = useRemovedStreams('cloudwatch');
  const { canConfigure } = useConfigAccess();
  // Without a licence (trial or licence ended) the list is read-only: sources show as paused and editing is off.
  const [capOff, setCapOff] = useState(false);
  const canEdit = canConfigure && !capOff;
  const [ask, confirmEl] = useConfirm();
  const [integrations, setIntegrations] = useState<CwlIntegration[]>([]);
  const [loading, setLoading] = useState(true);
  const [showForm, setShowForm] = useState(false);
  const [form, setForm] = useState<FormState>(initialForm);
  // Region the add form suggests: the server returns the installation's own AWS region (IMDS), else the newest integration's region.
  const [defaultRegion, setDefaultRegion] = useState('');
  const [editing, setEditing] = useState<CwlIntegration | null>(null);
  const [saving, setSaving] = useState(false);
  const [testingId, setTestingId] = useState<string | null>(null);
  const [deletingId, setDeletingId] = useState<string | null>(null);
  const [listing, setListing] = useState(false);
  const [found, setFound] = useState<{ items: LogGroupItem[]; truncated: boolean } | null>(null);
  const [expanded, setExpanded] = useState<Record<string, boolean>>({});
  const [notice, setNotice] = useAutoNotice<Notice>(7000);
  const nf = new Intl.NumberFormat(locale === 'en' ? 'en-US' : 'tr-TR');

  const showNotice = (type: 'success' | 'error' | 'info', message: string) => setNotice({ type, message });

  const load = async (force = false, background = false) => {
    setLoading(true);
    try {
      if (!force) {
        const cached = getCached<ApiBody>(API);
        if (cached) { setIntegrations(cached.integrations || []); setCapOff(!!cached.cap_off); if (cached.default_region) setDefaultRegion(cached.default_region); setLoading(false); }
      }
      const res = await fetch(API);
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
        setCached(API, { ...data, cap_off: off }, 30000);
      } else if (!background) {
        showNotice('error', data.error || t('cwl.errors.loadFailed'));
      }
    } catch (e) {
      if (!background) showNotice('error', errText(e) || t('cwl.errors.connection'));
    } finally {
      setLoading(false);
    }
  };

  useEffect(() => {
    load();
    const iv = setInterval(() => load(false, true), 20000);
    return () => clearInterval(iv);
  }, []);

  const groupsOf = (f: FormState) => f.groups.split('\n').map(s => s.trim()).filter(Boolean);
  const formValid = form.name.trim() !== '' && form.region.trim() !== '' && (groupsOf(form).length > 0 || form.prefix.trim() !== '')
    && (form.history_mode !== 'from' || form.history_date !== '');

  const openNew = () => { setForm({ ...initialForm, region: defaultRegion }); setEditing(null); setFound(null); setShowForm(true); };
  const openEdit = (it: CwlIntegration) => {
    setForm({
      name: it.name, region: it.region, groups: (it.log_groups || []).join('\n'), prefix: it.log_group_prefix || '',
      lookback: String(it.start_lookback_minutes ?? 0), overlap: String(it.overlap_seconds ?? 300), role_arn: it.role_arn || '', external_id: it.external_id || '',
      access_key: '', secret_key: '', clear_keys: false, history_mode: 'off', history_date: '',
    });
    setEditing(it);
    setFound(null);
    setShowForm(true);
  };

  const handleSave = async () => {
    if (!formValid) { showNotice('error', t('cwl.errors.requiredFields')); return; }
    setSaving(true);
    try {
      const res = await fetch(API, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          id: editing?.id || undefined,
          name: form.name.trim(),
          region: form.region.trim(),
          log_groups: groupsOf(form),
          log_group_prefix: form.prefix.trim(),
          start_lookback_minutes: Number(form.lookback) || 0,
          overlap_seconds: Number(form.overlap) || 300,
          role_arn: form.role_arn.trim(),
          external_id: form.external_id.trim(),
          access_key: form.access_key.trim() || undefined,
          secret_key: form.secret_key.trim() || undefined,
          clear_keys: form.clear_keys || undefined,
          enabled: editing ? editing.enabled : true,
          // History import: field absent = not started; null = everything the group keeps; "YYYY-MM-DD" = from that day.
          history_from: historyFromValue(form.history_mode, form.history_date),
        }),
      });
      const data = localizeApiBody<ApiBody>(await res.json());
      if (!res.ok || data.status === 'error' || data.status === 'failed') throw new Error(data.error || data.message || t('cwl.errors.saveFailed'));
      showNotice('success', data.message || t('cwl.notices.saved'));
      setShowForm(false);
      invalidateCache(API);
      await load(true);
    } catch (e) {
      showNotice('error', errText(e));
    } finally {
      setSaving(false);
    }
  };

  // Group picker: DescribeLogGroups (by prefix). When editing, the stored keys / role are used (by id).
  const handleList = async () => {
    setListing(true);
    try {
      const res = await fetch('/api/v1/cloudwatch-logs/log-groups', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          id: editing?.id || undefined,
          region: form.region.trim(),
          prefix: form.prefix.trim() || '/aws/rds/',
          role_arn: form.role_arn.trim() || undefined,
          external_id: form.external_id.trim() || undefined,
          access_key: form.access_key.trim() || undefined,
          secret_key: form.secret_key.trim() || undefined,
        }),
      });
      const data = localizeApiBody<ApiBody>(await res.json().catch(() => ({})));
      if (!res.ok) throw new Error(data.error || t('cwl.errors.listFailed'));
      setFound({ items: data.log_groups || [], truncated: !!data.truncated });
    } catch (e) {
      showNotice('error', errText(e));
    } finally {
      setListing(false);
    }
  };

  const togglePick = (name: string) => {
    setForm(p => {
      const cur = groupsOf(p);
      const next = cur.includes(name) ? cur.filter(g => g !== name) : [...cur, name];
      return { ...p, groups: next.join('\n') };
    });
  };

  const handleTest = async (it: CwlIntegration) => {
    setTestingId(it.id);
    try {
      const res = await fetch('/api/v1/cloudwatch-logs/test', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ id: it.id }),
      });
      const data = localizeApiBody<ApiBody>(await res.json().catch(() => ({})));
      if (data.ok) showNotice('success', data.detail || t('cwl.notices.testOk'));
      else showNotice('error', data.message || data.error || data.detail || t('cwl.notices.testFail'));
      invalidateCache(API);
      await load(true);
    } catch (e) {
      showNotice('error', errText(e));
    } finally {
      setTestingId(null);
    }
  };

  const handleDelete = async (it: CwlIntegration) => {
    if (!(await ask({ title: t('cwl.deleteConfirmTitle'), body: t('cwl.deleteConfirm', { name: it.name }), confirmLabel: t('common.delete') }))) return;
    setDeletingId(it.id);
    try {
      const res = await fetch(`${API}?id=${encodeURIComponent(it.id)}`, { method: 'DELETE' });
      const data = localizeApiBody<ApiBody>(await res.json());
      if (!res.ok || data.status === 'error' || data.status === 'failed') throw new Error(data.error || t('cwl.errors.deleteFailed'));
      showNotice('success', data.message || t('cwl.notices.deleted'));
      invalidateCache(API);
      await load(true);
    } catch (e) {
      showNotice('error', errText(e));
    } finally {
      setDeletingId(null);
    }
  };

  const fmtTime = (s: string) => (isUnsetTimestamp(s) ? '—' : formatZonedDateTime(s));
  const inputCls = 'w-full bg-surface-2 border border-border rounded-lg px-3 py-2 text-xs text-foreground focus:outline-none focus:border-primary';
  const picked = new Set(groupsOf(form));

  return (
    <div className="flex h-full min-h-0 w-full min-w-0 flex-col gap-4 overflow-y-auto p-4 custom-scrollbar sm:p-6">
      <StreamToolbar ns="cwl" guide="integrations/aws-cloudwatch/" loading={loading} onRefresh={() => load(true)} onNew={openNew}
        canEdit={canEdit} canConfigure={canConfigure} showNew={integrations.length > 0} />
      <StreamNotice notice={notice} onClose={() => setNotice(null)} />

      {loading && integrations.length === 0 ? (
        <SkeletonPanel cards={0} rows={3} cols={4} />
      ) : integrations.length === 0 && capOff ? (
        <div className="mx-auto w-full max-w-2xl"><EnterpriseLock feature="AWS CloudWatch Logs" /></div>
      ) : integrations.length === 0 ? (
        <StreamEmpty icon={ScrollText} title={t('cwl.empty.title')} testId="cwl-steps" steps={[
          { id: 'aws', title: t('cwl.empty.step1'), info: t('cwl.empty.step1Info') },
          { id: 'iam', title: t('cwl.empty.step2'), info: t('cwl.empty.step2Info'), slot: <CopyField value={CWL_ACTIONS} label={t('cwl.empty.step2')} /> },
          { id: 'add', title: t('cwl.empty.step3'), info: t('cwl.empty.step3Info') },
          { id: 'events', title: t('cwl.empty.step4'), info: t('cwl.empty.step4Info') },
        ]} action={canEdit ? (
          <Button variant="primary" size="sm" onClick={openNew} data-testid="cwl-add-first"><Plus className="h-3.5 w-3.5" aria-hidden="true" />{t('cwl.empty.addFirst')}</Button>
        ) : undefined} />
      ) : (
        <div className="space-y-3 w-full min-w-0">
          {capOff && <LicensePausedNotice kind="cloudwatch" names={integrations.map((i) => i.name)} />}
          <RemovedStreamsBar count={integrations.filter((i) => rs.isRemoved(i.name)).length} show={rs.showRemoved} onToggle={() => rs.setShowRemoved(!rs.showRemoved)} />
          {integrations.filter((it) => rs.showRemoved || !rs.isRemoved(it.name)).map(it => {
            const detail = (locale === 'en' && it.status_detail_en) ? it.status_detail_en : it.status_detail;
            const groups = it.groups || [];
            const shown = expanded[it.id] ? groups : groups.slice(0, 5);
            return (
              <Card key={it.id} className="p-4" testId="cwl-integration">
                {rs.isRemoved(it.name) && <RemovedStreamNote assets={rs.removedByName.get(it.name)?.removed_assets || []} onRestored={rs.reload} />}
                <div className="flex items-start justify-between gap-3">
                  <div className="min-w-0 flex-1">
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="text-sm font-medium text-foreground">{it.name}</span>
                      <ConnectionBadge ns="cwl" status={it.status} />
                      {!it.enabled && <StatusBadge tone="neutral" label={t('cwl.card.disabled')} />}
                    </div>
                    {detail && <p className={`mt-1 line-clamp-2 max-w-3xl text-xs ${it.status === 'failed' ? 'text-danger' : 'text-muted'}`} title={detail}>{detail}</p>}
                  </div>
                  <RowActions
                    testId={`cwl-actions-${it.id}`}
                    menuLabel={t('cwl.col.actionsFor', { name: it.name })}
                    items={[
                      { id: 'test', label: testingId === it.id ? t('cwl.col.testing') : t('common.test'), icon: PlugZap, onSelect: () => handleTest(it), disabled: testingId === it.id, hidden: !canEdit },
                      { id: 'edit', label: t('common.edit'), icon: Pencil, onSelect: () => openEdit(it), hidden: !canEdit },
                      { id: 'delete', label: t('common.delete'), icon: Trash2, onSelect: () => handleDelete(it), danger: true, disabled: deletingId === it.id, hidden: !canEdit },
                    ]}
                  />
                </div>

                <MetaList className="mt-3 border-t border-border pt-3" testId="cwl-facts" items={[
                  { label: t('cwl.form.region'), value: <span className="font-mono">{it.region}</span> },
                  { label: t('cwl.col.groups'), value: <span className="tabular-nums">{(it.log_groups || []).length}</span> },
                  { label: t('cwl.col.prefix'), value: it.log_group_prefix ? <span className="font-mono">{it.log_group_prefix}</span> : '', hidden: !it.log_group_prefix },
                  { label: t('cwl.col.source'), value: <span className="font-mono">cloudwatch:{it.name}</span> },
                  {
                    label: t('cwl.col.credentials'),
                    value: it.role_arn ? t('cwl.col.roleAssumed') : it.has_keys ? t('cwl.card.keysStored') : t('cwl.col.workerIdentity'),
                    title: it.role_arn || undefined,
                  },
                  { label: t('cwl.card.eventsReceived'), value: <span className="tabular-nums">{nf.format(it.event_count)}</span> },
                  { label: t('cwl.card.lastEvent'), value: it.event_count > 0 && !isUnsetTimestamp(it.last_event_at) ? fmtTime(it.last_event_at) : t('cwl.card.noEvents') },
                  { label: t('cwl.card.quota'), hint: t('cwl.card.quotaHint'), value: <span className="font-mono">{t('cwl.card.quotaValue', { reader: String(it.reader_tps), quota: String(it.filter_tps_quota) })}</span> },
                ]} />

                <HistoryCardLine id={it.id} name={it.name} history={it.history} canEdit={canEdit} nf={nf}
                  onChanged={() => { invalidateCache(API); load(true, true); }} onNotice={showNotice} />

                {groups.length === 0 ? (
                  <p className="mt-2 text-xs text-muted">{t('cwl.card.noState')}</p>
                ) : (
                  <div className="mt-3 overflow-x-auto">
                    <table className="w-full text-xs">
                      <thead>
                        <tr className="text-left text-muted border-b border-border/60">
                          <th className="py-1 pr-3 font-medium">{t('cwl.table.group')}</th>
                          <th className="py-1 pr-3 font-medium">{t('cwl.table.cursor')}</th>
                          <th className="py-1 pr-3 font-medium text-right">{t('cwl.table.lag')}</th>
                          <th className="py-1 pr-3 font-medium text-right">{t('cwl.table.events')}</th>
                          <th className="py-1 pr-3 font-medium text-right">{t('cwl.table.quarantined')}</th>
                          <th className="py-1 pr-3 font-medium text-right">{t('cwl.table.duplicates')}</th>
                          <th className="py-1 pr-3 font-medium text-right">{t('cwl.table.throttled')}</th>
                          <th className="py-1 pr-3 font-medium">{t('cwl.table.reader')}</th>
                          <th className="py-1 font-medium">{t('cwl.table.error')}</th>
                        </tr>
                      </thead>
                      <tbody>
                        {shown.map(g => (
                          <tr key={g.log_group} className="border-b border-border/30 last:border-0">
                            <td className="py-1 pr-3 font-mono text-foreground max-w-[22rem] truncate" title={g.log_group}>{g.log_group}</td>
                            <td className="py-1 pr-3 font-mono text-muted whitespace-nowrap">{g.cursor_at ? fmtTime(g.cursor_at) : '—'}</td>
                            <td className={`py-1 pr-3 font-mono text-right whitespace-nowrap ${g.lag_seconds > 600 ? 'text-warning' : 'text-muted'}`}>{g.cursor_at ? t('cwl.table.lagValue', { n: nf.format(g.lag_seconds) }) : '—'}</td>
                            <td className="py-1 pr-3 font-mono text-right text-foreground">{nf.format(g.events_total)}</td>
                            <td className="py-1 pr-3 font-mono text-right text-muted">{nf.format(g.quarantined_total)}</td>
                            <td className="py-1 pr-3 font-mono text-right text-muted">{nf.format(g.duplicates_total)}</td>
                            <td className={`py-1 pr-3 font-mono text-right ${g.throttled_total > 0 ? 'text-warning' : 'text-muted'}`}>{nf.format(g.throttled_total)}</td>
                            <td className="py-1 pr-3 font-mono text-muted truncate max-w-[10rem]" title={g.reader}>{g.reader || '—'}</td>
                            <td className="py-1 text-danger max-w-[18rem]" title={g.last_error}>
                              {g.last_error ? <span className="flex items-center gap-1 min-w-0"><AlertCircle className="w-3 h-3 shrink-0" /><span className="truncate">{g.last_error}</span></span> : <span className="text-muted">—</span>}
                            </td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                    {groups.length > 5 && (
                      <button type="button" onClick={() => setExpanded(p => ({ ...p, [it.id]: !p[it.id] }))} className="mt-1 text-xs text-primary font-medium cursor-pointer" aria-expanded={!!expanded[it.id]}>
                        {expanded[it.id] ? t('cwl.table.less') : t('cwl.table.all', { n: String(groups.length) })}
                      </button>
                    )}
                  </div>
                )}
              </Card>
            );
          })}
        </div>
      )}

      {showForm && canEdit && (
        <Modal
          open
          onClose={() => setShowForm(false)}
          dismissible={!saving}
          size="lg"
          bodyClassName="p-0"
          testId="cwl-form-dialog"
          title={<span className="flex items-center gap-2"><Layers className="w-4 h-4 text-warning" />{editing ? t('cwl.form.editTitle') : t('cwl.form.newTitle')}</span>}
          footer={(
            <>
              <button onClick={() => setShowForm(false)} disabled={saving} className="px-3.5 py-1.5 rounded-lg border border-border bg-surface-2 text-xs font-semibold text-foreground cursor-pointer disabled:opacity-50">{t('common.cancel')}</button>
              <button onClick={handleSave} disabled={saving || !formValid}
                className="px-4 py-1.5 rounded-lg bg-primary hover:brightness-110 text-primary-foreground text-xs font-bold flex items-center gap-1.5 cursor-pointer disabled:opacity-50 transition">
                {saving && <CubeLoader className="w-3.5 h-3.5 animate-spin" />}
                {saving ? t('cwl.form.saving') : t('common.save')}
              </button>
            </>
          )}
        >

            <div className="px-5 py-3.5 overflow-y-auto custom-scrollbar grid grid-cols-1 md:grid-cols-2 gap-3">
              <Field label={t('cwl.form.name')} required note={<>{t('cwl.form.sourceLabel')} <span className="font-mono">cloudwatch:{form.name || t('cwl.form.sourceNamePlaceholder')}</span></>}>
                <input value={form.name} onChange={e => setForm(p => ({ ...p, name: e.target.value }))} placeholder={t('cwl.form.namePh')} className={inputCls} />
              </Field>
              <Field label={t('cwl.form.region')} required>
                <input value={form.region} onChange={e => setForm(p => ({ ...p, region: e.target.value }))} placeholder="us-east-1" className={inputCls + ' font-mono'} />
              </Field>

              <Field className="md:col-span-2" label={t('cwl.form.groups')}>
                <textarea value={form.groups} onChange={e => setForm(p => ({ ...p, groups: e.target.value }))} placeholder={t('cwl.form.groupsPh')} rows={3}
                  className={inputCls + ' font-mono resize-y'} />
              </Field>
              <div className="md:col-span-2">
                <Field label={t('cwl.form.prefix')} hint={t('cwl.form.prefixHint')}>
                  <div className="flex gap-2">
                    <input value={form.prefix} onChange={e => setForm(p => ({ ...p, prefix: e.target.value }))} placeholder={t('cwl.form.prefixPh')} className={inputCls + ' font-mono'} />
                    <button onClick={handleList} disabled={listing || !form.region.trim()}
                      className="px-3 py-1.5 rounded-md bg-surface-2 border border-border text-xs font-semibold text-foreground flex items-center gap-1.5 cursor-pointer disabled:opacity-50 shrink-0">
                      {listing ? <CubeLoader className="w-3.5 h-3.5 animate-spin" /> : <Search className="w-3.5 h-3.5" />}
                      {listing ? t('cwl.form.listing') : t('cwl.form.listGroups')}
                    </button>
                  </div>
                </Field>
                {found && (
                  <div className="mt-2 max-h-36 overflow-y-auto custom-scrollbar rounded-lg border border-border/60 bg-surface-2/40 p-2 space-y-1">
                    {found.items.length === 0 && <p className="text-xs text-muted">{t('cwl.form.noGroups')}</p>}
                    {found.items.map(g => (
                      <label key={g.name} className="flex items-center gap-2 text-xs font-mono text-foreground cursor-pointer">
                        <input type="checkbox" checked={picked.has(g.name)} onChange={() => togglePick(g.name)} />
                        <span className="truncate" title={g.arn}>{g.name}</span>
                      </label>
                    ))}
                    {found.truncated && <p className="text-xs text-warning">{t('cwl.form.truncated')}</p>}
                  </div>
                )}
              </div>

              <HistoryFormRow className="md:col-span-2" mode={form.history_mode} date={form.history_date}
                onMode={(m) => setForm(p => ({ ...p, history_mode: m }))} onDate={(d) => setForm(p => ({ ...p, history_date: d }))} />

              <Field label={t('cwl.form.lookback')} hint={t('cwl.form.lookbackHint')}>
                <input type="number" min={0} max={20160} value={form.lookback} onChange={e => setForm(p => ({ ...p, lookback: e.target.value }))} className={inputCls + ' font-mono'} />
              </Field>
              <Field label={t('cwl.form.overlap')} hint={t('cwl.form.overlapHint')}>
                <input type="number" min={60} max={86400} value={form.overlap} onChange={e => setForm(p => ({ ...p, overlap: e.target.value }))} className={inputCls + ' font-mono'} />
              </Field>

              <Field label={t('cwl.form.roleArn')}>
                <input value={form.role_arn} onChange={e => setForm(p => ({ ...p, role_arn: e.target.value }))} placeholder="arn:aws:iam::123456789012:role/…" className={inputCls + ' font-mono'} />
              </Field>
              <Field label={t('cwl.form.externalId')}>
                <input value={form.external_id} onChange={e => setForm(p => ({ ...p, external_id: e.target.value }))} className={inputCls + ' font-mono'} />
              </Field>
              <Field label="Access Key ID" hint={t('cwl.form.keysHint')} guide="integrations/aws-cloudwatch/">
                <input type="password" autoComplete="off" value={form.access_key} onChange={e => setForm(p => ({ ...p, access_key: e.target.value }))} placeholder="AKIA..." className={inputCls + ' font-mono'} />
              </Field>
              <Field label="Secret Access Key">
                <input type="password" autoComplete="off" value={form.secret_key} onChange={e => setForm(p => ({ ...p, secret_key: e.target.value }))} placeholder="••••••" className={inputCls + ' font-mono'} />
              </Field>
              {editing?.has_keys && (
                <label className="md:col-span-2 flex items-center gap-2 text-xs text-foreground cursor-pointer">
                  <input type="checkbox" checked={form.clear_keys} onChange={e => setForm(p => ({ ...p, clear_keys: e.target.checked }))} />
                  {t('cwl.form.clearKeys')}
                </label>
              )}
            </div>

        </Modal>
      )}
      {confirmEl}
    </div>
  );
}
