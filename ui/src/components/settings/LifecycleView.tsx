// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Data and Backup -> Retention (administrators only). How long event/log data is kept (unlimited by default) and the disk guard: when the
// ClickHouse data disk reaches the threshold, incoming events are either held/dropped (counted per DB user, old records kept) or the oldest
// months are deleted. The control plane decides once a minute; this page saves the setting (a save runs one cycle at once) and shows the
// status, dropped events and deletion history. The disk percentage is explained in one place only: the limits line of the disk status card.
// Hot / cold storage (locked MinIO store, immutable archive) has its own card: ColdTierCard.

import React, { useCallback, useEffect, useState } from 'react';
import { RefreshCw, Save } from 'lucide-react';
import { SkeletonPanelFrame, SkeletonRows } from '@/components/ui/Skeleton';
import { useI18n } from '@/i18n';
import { fmtNum, fmtPct } from '@/lib/format';
import { localizeApiBody } from '@/lib/apiError';
import { useTimeZone } from '@/lib/timezone';
import Button from '@/components/ui/Button';
import { Card, CardHeader } from '@/components/ui/Card';
import DataTable from '@/components/ui/DataTable';
import InfoHint from '@/components/ui/InfoHint';
import { Kpi, KpiRow } from '@/components/ui/Kpi';
import Notice from '@/components/ui/Notice';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import StatusBadge from '@/components/ui/StatusBadge';
import Switch from '@/components/ui/Switch';
import Toolbar from '@/components/ui/Toolbar';
import { formatBytes } from './patchTypes';
import ColdTierCard from './ColdTierCard';
import { useSubTab } from '@/components/shell/SubTabs';
import StorageSummary from './StorageSummary';
import RetentionForecast from './RetentionForecast';
import type { ColdTierConfigView } from '@/components/assurance/archive/types';

const BASE = '/api/v1/admin/storage-lifecycle';

type Action = 'pause_new' | 'drop_new' | 'free_oldest';

interface LifecycleConfig {
  retention_days: number;
  disk_guard: { enabled: boolean; threshold_percent: number; action: Action };
}

interface LifecycleStatus {
  checked_at: string;
  total_bytes: number;
  free_bytes: number;
  used_percent: number;
  effective_percent: number;
  pending_bytes: number;
  hold: '' | 'pause' | 'drop';
  reason: string;
  error?: string;
  /** English reason / error (derived by the server from known patterns). */
  reason_en?: string;
  error_en?: string;
  managed_bytes: number;
  oldest_month: string;
}

interface Dropped {
  db_user: string;
  source: string;
  events: number;
  first: string;
  last: string;
}

interface HistoryEntry {
  at: string;
  action: string;
  reason: string;
  table: string;
  partition_id: string;
  rows: number;
  bytes: number;
  used_percent: number;
  detail: string;
}

interface LifecycleResponse {
  config: LifecycleConfig;
  status: LifecycleStatus;
  managed_tables: { Name: string; Label: string; LabelEN?: string }[];
  release_margin_percent: number;
  dropped_24h?: Dropped[];
  dropped_24h_total?: number;
  history?: HistoryEntry[];
}

async function call<T>(init: RequestInit = {}): Promise<{ ok: boolean; status: number; data: T | null; error: string }> {
  try {
    const res = await fetch(BASE, { credentials: 'include', cache: 'no-store', ...init });
    let body: unknown = null;
    try {
      // Bilingual body: the English UI reads the "_en" twin of error / message.
      body = localizeApiBody(await res.json());
    } catch {
      /* no body */
    }
    if (res.status === 401 && typeof window !== 'undefined') window.dispatchEvent(new CustomEvent('qubesight:unauthorized'));
    const err = (body as { error?: unknown } | null)?.error;
    return { ok: res.ok, status: res.status, data: body as T, error: typeof err === 'string' ? err : '' };
  } catch {
    return { ok: false, status: 0, data: null, error: '' };
  }
}

/** Sub-sections (one-click rule): status (summary, disk, dropped and deleted data), retention + disk guard setting, hot/cold storage. */
const SUBS = ['status', 'policy', 'cold'];
const ACTIONS: Action[] = ['pause_new', 'free_oldest', 'drop_new'];
const INPUT = 'rounded-md border border-border bg-surface-2 px-2 py-1 font-mono text-xs disabled:opacity-50';

const monthLabel = (id: string) => (id && id.length === 6 ? `${id.slice(0, 4)}-${id.slice(4)}` : id || '—');

export default function LifecycleView() {
  const { t, locale } = useI18n();
  const { formatDateTime } = useTimeZone();
  const [data, setData] = useState<LifecycleResponse | null>(null);
  const [form, setForm] = useState<LifecycleConfig | null>(null);
  const [unlimited, setUnlimited] = useState(true);
  const [loading, setLoading] = useState(true);
  const [saving, setSaving] = useState(false);
  const [confirm, setConfirm] = useState(false);
  const [notice, setNotice] = useState<{ tone: 'success' | 'danger'; text: string } | null>(null);
  // Every form change resets the confirmation: the confirmed value must be the saved value.
  const edit = (next: LifecycleConfig) => {
    setForm(next);
    setConfirm(false);
  };
  const [loadError, setLoadError] = useState('');
  // With hot / cold storage on, ClickHouse keeps only the hot window: the retention card shows a note.
  // undefined: the card has not read it yet; null: it could not be read.
  const [cold, setCold] = useState<ColdTierConfigView | null | undefined>(undefined);
  const [sub, setSub] = useSubTab(SUBS, 'status');

  const load = useCallback(async () => {
    setLoading(true);
    const r = await call<LifecycleResponse>();
    setLoading(false);
    if (!r.ok || !r.data) {
      setLoadError(r.status === 403 ? t('lifecycle.forbidden') : t('lifecycle.loadError'));
      return;
    }
    setLoadError('');
    setData(r.data);
    setForm(r.data.config);
    setUnlimited(r.data.config.retention_days === 0);
  }, [t]);

  useEffect(() => {
    void load();
  }, [load]);

  if (loading && !data) {
    return (
      <div role="status" aria-busy="true" data-testid="lifecycle-loading">
        <span className="sr-only">{t('lifecycle.loading')}</span>
        <SkeletonPanelFrame><SkeletonRows rows={5} cols={4} /></SkeletonPanelFrame>
      </div>
    );
  }
  if (loadError || !data || !form) {
    return <Notice variant="strip" tone="danger" role="alert" testId="lifecycle-load-error"><Notice tone="danger">{loadError || t('lifecycle.loadError')}</Notice></Notice>;
  }

  const st = data.status;
  const next: LifecycleConfig = { ...form, retention_days: unlimited ? 0 : form.retention_days };
  const before = data.config;
  // Every change that may delete data on save needs a confirmation: setting a retention period for the first time or shortening it;
  // switching to "free oldest" while it stays active, re-enabling the guard with it, or lowering its threshold (a save runs one cycle at once).
  const freeNow = next.disk_guard.enabled && next.disk_guard.action === 'free_oldest';
  const freeBefore = before.disk_guard.enabled && before.disk_guard.action === 'free_oldest';
  const destructive =
    (next.retention_days > 0 && (before.retention_days === 0 || next.retention_days < before.retention_days)) ||
    (freeNow && (!freeBefore || next.disk_guard.threshold_percent < before.disk_guard.threshold_percent));
  const changed = JSON.stringify(next) !== JSON.stringify(before);
  const daysInvalid = !unlimited && (!Number.isFinite(form.retention_days) || form.retention_days < 1);

  const save = async () => {
    if (destructive && !confirm) {
      setConfirm(true);
      return;
    }
    setSaving(true);
    setNotice(null);
    const r = await call<{ deleted?: unknown[]; cycle_error?: string }>({
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(next),
    });
    setSaving(false);
    setConfirm(false);
    if (!r.ok) {
      setNotice({ tone: 'danger', text: r.error || t('lifecycle.saveError') });
      return;
    }
    const deleted = r.data?.deleted?.length ?? 0;
    setNotice({ tone: 'success', text: deleted > 0 ? t('lifecycle.savedDeleted', { n: deleted }) : t('lifecycle.saved') });
    await load();
  };

  const holding = st.hold === 'pause' || st.hold === 'drop';
  // The single disk-percentage explanation (from the saved setting): with the locked archive on, the oldest months already exported
  // leave ClickHouse first (at its own limit in disk mode, at the guard threshold in days mode); if that frees no room the guard applies.
  const g = data.config.disk_guard;
  const coldOn = !!cold && cold.mode !== 'off';
  const hotDisk = coldOn && cold?.hot_mode === 'disk' ? cold.hot_disk_percent || 0 : 0;
  const guardAction = t(`lifecycle.status.limits.action.${g.action}`);
  const limits =
    hotDisk > 0
      ? g.enabled
        ? t('lifecycle.status.limits.coldDisk', { hot: hotDisk, pct: g.threshold_percent, action: guardAction })
        : t('lifecycle.status.limits.coldDiskOnly', { hot: hotDisk })
      : !g.enabled
        ? t('lifecycle.status.limits.off')
        : coldOn
          ? t('lifecycle.status.limits.coldSame', { pct: g.threshold_percent, action: guardAction })
          : t('lifecycle.status.limits.guard', { pct: g.threshold_percent, action: guardAction });
  const orderWarn = hotDisk > 0 && g.enabled && hotDisk >= g.threshold_percent;
  const usedTone = holding ? 'danger' : st.used_percent >= form.disk_guard.threshold_percent - data.release_margin_percent ? 'warning' : 'success';
  const guardBadge =
    st.hold === 'pause' ? (
      <StatusBadge tone="warn" label={t('lifecycle.status.pausing')} />
    ) : st.hold === 'drop' ? (
      <StatusBadge tone="danger" label={t('lifecycle.status.dropping')} />
    ) : (
      <StatusBadge tone="ok" label={t('lifecycle.status.writing')} />
    );
  const dropped = data.dropped_24h ?? [];
  const history = data.history ?? [];
  const scope = t('lifecycle.retention.scope', { tables: data.managed_tables.map((x) => (locale === 'en' && x.LabelEN ? x.LabelEN : x.Label)).join(', ') });

  return (
    <div className="space-y-4" data-testid="lifecycle-view">
      <Toolbar
        filters={
          <span className="inline-flex items-center gap-2">
            <SegmentedFilter
              testId="lifecycle-subtabs"
              label={t('lifecycle.sectionLabel')}
              value={sub}
              onChange={setSub}
              options={[
                { id: 'status', label: t('lifecycle.sub.status'), testId: 'subtab-status' },
                { id: 'policy', label: t('lifecycle.sub.policy'), testId: 'subtab-policy' },
                { id: 'cold', label: t('lifecycle.sub.cold'), testId: 'subtab-cold' },
              ]}
            />
            <InfoHint text={t('lifecycle.intro')} guide="operations/data-lifecycle/" />
          </span>
        }
      />

      {sub === 'status' && (
        <div className="grid grid-cols-1 items-start gap-4 xl:grid-cols-[minmax(0,5fr)_minmax(0,6fr)]">
          <div className="min-w-0 space-y-4">
            {/* Storage summary: hot data, locked archive and configuration backups at a glance; each row links to its details. */}
            <StorageSummary retentionDays={data.config.retention_days} cold={cold} onJump={setSub} />
            <Card className={holding ? 'border-danger' : ''} testId="lifecycle-status">
              <CardHeader
                title={t('lifecycle.status.title')}
                actions={
                  <Button variant="ghost" size="sm" leftIcon={<RefreshCw className="h-3.5 w-3.5" />} onClick={() => void load()} data-testid="lifecycle-refresh">
                    {t('lifecycle.refresh')}
                  </Button>
                }
              />
              <div className="space-y-3 p-4">
                {st.total_bytes > 0 ? (
                  <KpiRow className="grid-cols-1 sm:grid-cols-3">
                    <Kpi
                      wrapSub
                      label={t('lifecycle.status.used')}
                      value={fmtPct(st.used_percent, 1)}
                      tone={usedTone}
                      sub={
                        <>
                          <span className="block">{t('lifecycle.status.free', { free: formatBytes(st.free_bytes), total: formatBytes(st.total_bytes) })}</span>
                          {st.pending_bytes > 0 && <span className="block">{t('lifecycle.status.pending_free', { bytes: formatBytes(st.pending_bytes) })}</span>}
                        </>
                      }
                      testId="lifecycle-used"
                    />
                    <Kpi wrapSub label={t('lifecycle.status.managed')} value={formatBytes(st.managed_bytes)} sub={t('lifecycle.status.oldest', { month: monthLabel(st.oldest_month) })} testId="lifecycle-managed" />
                    <Kpi wrapSub label={t('lifecycle.status.guard')} value={guardBadge} sub={st.checked_at ? t('lifecycle.status.checked', { at: formatDateTime(st.checked_at) }) : undefined} testId="lifecycle-guard-state" />
                  </KpiRow>
                ) : (
                  <p className="text-xs text-muted">{t('lifecycle.status.pending')}</p>
                )}
                {st.reason && (
                  <Notice tone={holding ? 'danger' : 'neutral'} size="xs" role={holding ? 'alert' : 'status'} testId="lifecycle-reason">
                    {(locale === 'en' && st.reason_en) || st.reason}
                  </Notice>
                )}
                {st.error && <Notice tone="danger" size="xs" role="alert" testId="lifecycle-error">{(locale === 'en' && st.error_en) || st.error}</Notice>}
                <Notice tone={g.enabled || hotDisk > 0 ? 'neutral' : 'warn'} size="xs" role="status" testId="lifecycle-disk-limits">{limits}</Notice>
                {orderWarn && <Notice tone="warn" size="xs" role="status" testId="lifecycle-disk-order">{t('lifecycle.status.limits.order', { hot: hotDisk, pct: g.threshold_percent })}</Notice>}
              </div>
            </Card>
          </div>
          <div className="min-w-0 space-y-4">
            <Card testId="lifecycle-dropped">
              <CardHeader title={t('lifecycle.dropped.title', { total: fmtNum(data.dropped_24h_total ?? 0) })} />
              <DataTable<Dropped>
                dense
                rows={dropped}
                rowKey={(d) => `${d.db_user}|${d.source}`}
                emptyTitle={t('lifecycle.dropped.none')}
                columns={[
                  { key: 'db_user', header: t('lifecycle.dropped.user'), render: (d) => <span className="font-mono">{d.db_user}</span> },
                  { key: 'source', header: t('lifecycle.dropped.source') },
                  { key: 'events', header: t('lifecycle.dropped.events'), className: 'text-right tabular-nums', headerClassName: 'text-right', render: (d) => fmtNum(d.events) },
                  { key: 'window', header: t('lifecycle.dropped.window'), className: 'whitespace-nowrap tabular-nums', render: (d) => `${formatDateTime(d.first)} – ${formatDateTime(d.last)}` },
                ]}
              />
            </Card>
            <Card testId="lifecycle-history">
              <CardHeader title={t('lifecycle.history.title')} />
              <div className="custom-scrollbar max-h-[70vh] overflow-auto">
                <DataTable<HistoryEntry>
                  dense
                  rows={history}
                  rowKey={(h, i) => `${h.at}|${h.table}|${h.partition_id}|${i}`}
                  emptyTitle={t('lifecycle.history.none')}
                  // Many partitions are often deleted in one cycle: one group per table and reason, the totals on the summary row.
                  groupBy={{
                    key: (h) => `${h.table}|${h.reason}`,
                    summary: (rows) => ({ ...rows[0], partition_id: `${monthLabel(rows[rows.length - 1].partition_id)} –\n${monthLabel(rows[0].partition_id)}`, rows: rows.reduce((s, r) => s + r.rows, 0), bytes: rows.reduce((s, r) => s + r.bytes, 0) }),
                  }}
                  columns={[
                    {
                      key: 'at',
                      header: t('lifecycle.history.at'),
                      render: (h) => (
                        <span className="block space-y-0.5">
                          <span className="block tabular-nums">{formatDateTime(h.at)}</span>
                          <StatusBadge tone={h.reason === 'disk_guard' ? 'warn' : 'neutral'} label={t(h.reason === 'disk_guard' ? 'lifecycle.history.diskGuard' : 'lifecycle.history.retention')} />
                        </span>
                      ),
                    },
                    { key: 'table', header: t('lifecycle.history.table'), render: (h) => <span className="block max-w-[120px] truncate font-mono" title={h.table}>{h.table}</span> },
                    { key: 'month', header: t('lifecycle.history.month'), render: (h, ctx) => <span className="block whitespace-nowrap font-mono">{(ctx.group === 'summary' ? h.partition_id : monthLabel(h.partition_id)).split('\n').map((m) => <span key={m} className="block">{m}</span>)}</span> },
                    {
                      key: 'size',
                      header: t('lifecycle.history.size'),
                      className: 'text-right tabular-nums whitespace-nowrap',
                      headerClassName: 'text-right',
                      render: (h) => (
                        <span className="block">
                          <span className="block">{formatBytes(h.bytes)}</span>
                          <span className="block text-xs text-muted">{t('lifecycle.history.rowsN', { n: fmtNum(h.rows) })}</span>
                        </span>
                      ),
                    },
                  ]}
                />
              </div>
            </Card>
          </div>
        </div>
      )}

      {sub === 'policy' && (
        <>
          <div className="grid grid-cols-1 items-start gap-4 xl:grid-cols-2">
            <Card variant="setting" id="lifecycle-retention" className="scroll-mt-4" heading={t('lifecycle.retention.title')} info={scope} testId="lifecycle-retention">
              <div className="space-y-3 text-sm" role="radiogroup" aria-label={t('lifecycle.retention.title')}>
                <label className="flex items-center gap-2">
                  <input type="radio" name="retention" checked={unlimited} onChange={() => { setUnlimited(true); setConfirm(false); }} data-testid="lifecycle-unlimited" />
                  <span className="font-medium">{t('lifecycle.retention.unlimited')}</span>
                  <InfoHint text={t('lifecycle.retention.unlimitedHelp')} />
                </label>
                <div className="flex flex-wrap items-center gap-2">
                  <label className="flex items-center gap-2">
                    <input type="radio" name="retention" checked={!unlimited} onChange={() => { setUnlimited(false); setConfirm(false); if (form.retention_days <= 0) setForm({ ...form, retention_days: 365 }); }} data-testid="lifecycle-limited" />
                    <span className="font-medium">{t('lifecycle.retention.limited')}</span>
                  </label>
                  <input
                    type="number"
                    min={1}
                    max={36500}
                    disabled={unlimited}
                    aria-label={t('lifecycle.retention.daysInput')}
                    className={`${INPUT} w-28`}
                    value={unlimited || !Number.isFinite(form.retention_days) ? '' : form.retention_days}
                    onChange={(e) => edit({ ...form, retention_days: e.target.value === '' ? NaN : Math.floor(Number(e.target.value)) })}
                    data-testid="lifecycle-days"
                  />
                  <span className="text-xs text-muted">{t('lifecycle.retention.days')}</span>
                  <InfoHint text={t('lifecycle.retention.limitedHelp')} />
                </div>
              </div>
              <RetentionForecast />
              {coldOn && <Notice tone="info" size="xs" role="status" testId="lifecycle-cold-note">{t('lifecycle.retention.coldNote')}</Notice>}
            </Card>

            <Card variant="setting" heading={t('lifecycle.guard.title')} testId="lifecycle-guard">
              <div className="space-y-3 text-sm">
                <Switch
                  showLabel
                  label={t('lifecycle.guard.enabled')}
                  checked={form.disk_guard.enabled}
                  onChange={(v) => edit({ ...form, disk_guard: { ...form.disk_guard, enabled: v } })}
                  testId="lifecycle-guard-enabled"
                />
                <div className="flex flex-wrap items-center gap-2">
                  <label htmlFor="lifecycle-threshold">{t('lifecycle.guard.threshold')}</label>
                  <input
                    id="lifecycle-threshold"
                    type="number"
                    min={50}
                    max={98}
                    className={`${INPUT} w-20`}
                    value={form.disk_guard.threshold_percent}
                    disabled={!form.disk_guard.enabled}
                    onChange={(e) => edit({ ...form, disk_guard: { ...form.disk_guard, threshold_percent: Math.floor(Number(e.target.value) || 0) } })}
                    data-testid="lifecycle-threshold"
                  />
                  <span className="text-xs text-muted">{t('lifecycle.guard.release', { pct: form.disk_guard.threshold_percent - data.release_margin_percent })}</span>
                </div>
                <div className="space-y-2" role="radiogroup" aria-label={t('lifecycle.guard.actionLabel')}>
                  {ACTIONS.map((a) => (
                    <label key={a} className="flex items-center gap-2">
                      <input
                        type="radio"
                        name="guard-action"
                        disabled={!form.disk_guard.enabled}
                        checked={form.disk_guard.action === a}
                        onChange={() => edit({ ...form, disk_guard: { ...form.disk_guard, action: a } })}
                        data-testid={`lifecycle-action-${a}`}
                      />
                      <span className="font-medium">{t(`lifecycle.guard.${a}`)}</span>
                      <InfoHint text={t(`lifecycle.guard.${a}Help`)} />
                    </label>
                  ))}
                </div>
                {!form.disk_guard.enabled && <Notice tone="warn" size="xs" role="status" testId="lifecycle-guard-off">{t('lifecycle.guard.offWarning')}</Notice>}
              </div>
            </Card>
          </div>

          {/* Save: a change that may delete data needs a second, explicit click (two-step confirmation). */}
          <div className="flex flex-wrap items-center gap-3">
            <Button variant={confirm ? 'danger' : 'primary'} leftIcon={<Save className="h-4 w-4" />} loading={saving} disabled={!changed || saving || daysInvalid} onClick={() => void save()} data-testid="lifecycle-save">
              {confirm ? t('lifecycle.confirmSave') : t('lifecycle.save')}
            </Button>
            {confirm && (
              <Button variant="ghost" onClick={() => setConfirm(false)}>
                {t('lifecycle.cancel')}
              </Button>
            )}
            {confirm && <Notice tone="danger" size="xs" role="alert" testId="lifecycle-confirm-text">{t('lifecycle.confirmText')}</Notice>}
            {daysInvalid && <Notice tone="danger" size="xs" role="alert" testId="lifecycle-days-invalid">{t('lifecycle.retention.daysInvalid')}</Notice>}
            {notice && (
              <Notice tone={notice.tone === 'danger' ? 'danger' : 'ok'} size="xs" role={notice.tone === 'danger' ? 'alert' : 'status'} testId="lifecycle-notice">
                {notice.text}
              </Notice>
            )}
          </div>
        </>
      )}

      {/* Hot / cold storage (immutable archive) has its own save / test buttons. It stays mounted (only hidden): the status and retention
          texts are written from the mode it reads, and a half-finished edit survives a sub-section switch. */}
      <div id="lifecycle-cold" className={`scroll-mt-4 ${sub === 'cold' ? '' : 'hidden'}`}>
        <ColdTierCard onConfig={setCold} />
      </div>
    </div>
  );
}
