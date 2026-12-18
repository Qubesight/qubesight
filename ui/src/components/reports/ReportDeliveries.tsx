// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Reports -> Scheduled deliveries: a saved report runs on the server with the filters stored in the delivery and a schedule, and is sent by e-mail as a
// CSV/PDF attachment or a download link. The editor asks four questions in order (which report, which period, when, to whom/how)
// and summarizes the delivery in a plain sentence before saving; the first send time and the period it covers come from the server's calendar calculation.

import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import Link from 'next/link';
import {
  AlertTriangle, CalendarClock, ChevronDown, FileSpreadsheet, FileText, History, Link2, Mail, Pencil, Plus, Send, Trash2, X,
} from 'lucide-react';
import { useI18n } from '@/i18n';
import { useReportText, type ReportTextFields } from '@/components/reports/reportText';
import { useAuth } from '@/lib/auth';
import { fetchWithRetry } from '@/lib/api';
import { apiErrorText } from '@/lib/apiError';
import { formatShape } from '@/lib/timezone';
import { fmtNum } from '@/lib/format';
import { CubeLoader } from '@/components/ui/CubeLoader';
import { SkeletonRows } from '@/components/ui/Skeleton';
import InfoHint from '@/components/ui/InfoHint';
import StatusBadge, { statusTone } from '@/components/ui/StatusBadge';
import Button from '@/components/ui/Button';
import { useConfirm } from '@/components/ui/ConfirmModal';
import { useModalFocus } from '@/components/ui/useModalFocus';
import { Modal } from '@/components/assurance/shared';
import DataTable, { type Column } from '@/components/ui/DataTable';
import RowActions from '@/components/ui/RowActions';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import Toolbar from '@/components/ui/Toolbar';
import { useConfigAccess } from '@/components/shell/useConfigAccess';
import ComplianceDeliveryFields, { COMPLIANCE_DELIVERY, complianceParam } from '@/components/reports/ComplianceDeliveryFields';
import { specialText } from '@/components/reports/filterText';

export type ParamItem = { key: string; value: string };

/** Initial values coming from the report screen's "Schedule" action. */
export type DeliveryPrefill = {
  report_name: string;
  params: ParamItem[];
  search: string;
  columns: string[];
  sort_column?: string;
  sort_order?: string;
};

type Schedule = { kind: 'daily' | 'weekly' | 'monthly'; weekdays?: number[]; month_day?: number; hour: number; minute: number };
type WindowKind = 'previous_day' | 'previous_week' | 'previous_month' | 'last_24h' | 'last_7d' | 'last_30d';
type Format = 'csv' | 'pdf' | 'link';

type Delivery = {
  id: number;
  name: string;
  report_name: string;
  params: ParamItem[];
  search: string;
  columns: string[];
  sort_column: string;
  sort_order: string;
  window: WindowKind;
  schedule: Schedule;
  time_zone: string;
  recipients: string[];
  formats: Format[];
  link_ttl_days: number;
  link_base_url: string;
  skip_empty: boolean;
  message: string;
  enabled: boolean;
  created_by?: string;
  next_run_at?: string;
  last_run_at?: string;
  last_status?: string;
  last_error?: string;
  last_rows?: number;
  running?: boolean;
  upcoming?: string[];
};

type Run = {
  id: number;
  trigger: string;
  triggered_by: string;
  started_at: string;
  finished_at?: string;
  status: string;
  window_from?: string;
  window_to?: string;
  row_count: number;
  truncated: boolean;
  recipients: string[];
  files: { name: string; size: number; delivery: string }[];
  error?: string;
};

type Limits = { max_rows: number; pdf_max_rows: number; pdf_max_columns: number; max_attachment_mb: number; max_recipients: number };

// Catalog row: report_name is the identifier; the English display text of built-in reports is in extra fields.
type ReportOption = ReportTextFields & { builtin?: boolean; saved_params?: ParamItem[] };

const WINDOWS: WindowKind[] = ['previous_day', 'previous_week', 'previous_month', 'last_24h', 'last_7d', 'last_30d'];
const FORMATS: Format[] = ['csv', 'pdf', 'link'];
const EMAIL_RE = /^[^\s@,;<>]+@[^\s@,;<>]+\.[^\s@,;<>]+$/;

function parseFilter(v: string): { op: string; operand: string } {
  if (v.startsWith('range:')) return { op: 'range', operand: v.slice(6) };
  if (v.startsWith('!group:')) return { op: 'notin', operand: v.slice(7) };
  if (v.startsWith('group:')) return { op: 'ingroup', operand: v.slice(6) };
  if (v.startsWith('!=')) return { op: 'neq', operand: v.slice(2) };
  if (v.startsWith('~')) return { op: 'regex', operand: v.slice(1) };
  if (v.startsWith('=')) return { op: 'eq', operand: v.slice(1) };
  return { op: 'contains', operand: v };
}

/** The report's own saved filters and search, as the report screen opens them (the server adds them again on save and on every run). */
export function reportFloor(saved: ParamItem[] | undefined): { params: ParamItem[]; search: string } {
  const list = Array.isArray(saved) ? saved : [];
  return {
    params: list.filter((p) => p.key && p.key !== 'search' && p.key !== '_columns_order' && (p.key === 'group_by' ? !!p.value : parseFilter(p.value).operand.trim() !== '')),
    search: list.find((p) => p.key === 'search')?.value ?? '',
  };
}

const pad = (n: number) => String(n).padStart(2, '0');

function emptyDraft(zone: string): Delivery {
  return {
    id: 0, name: '', report_name: '', params: [], search: '', columns: [], sort_column: 'time', sort_order: 'DESC',
    window: 'previous_week', schedule: { kind: 'weekly', weekdays: [7], hour: 9, minute: 0 }, time_zone: zone,
    recipients: [], formats: ['pdf', 'csv'], link_ttl_days: 7, link_base_url: typeof window !== 'undefined' ? window.location.origin : '',
    skip_empty: false, message: '', enabled: true,
  };
}

export function useScheduleText() {
  const { t } = useI18n();
  return useCallback(
    (s: Schedule) => {
      const time = `${pad(s.hour)}:${pad(s.minute)}`;
      if (s.kind === 'daily') return t('reportDelivery.describe.daily', { time });
      if (s.kind === 'monthly') {
        return s.month_day ? t('reportDelivery.describe.monthly', { day: s.month_day, time }) : t('reportDelivery.describe.monthlyLast', { time });
      }
      const days = [...(s.weekdays || [])].sort((a, b) => a - b);
      if (days.length === 7) return t('reportDelivery.describe.weekdaysAll', { time });
      if (days.join(',') === '1,2,3,4,5') return t('reportDelivery.describe.weekdaysWork', { time });
      const names = days.map((d) => t(`reportDelivery.dayNames.${d - 1}`));
      return t('reportDelivery.describe.weekly', { days: names.join(', '), time });
    },
    [t],
  );
}

function useFormatTime() {
  const { locale } = useI18n();
  const loc = locale === 'en' ? 'en-US' : 'tr-TR';
  return useCallback(
    (v?: string | null, withWeekday = false) =>
      v ? formatShape(v, { weekday: withWeekday }, loc) : '',
    [loc],
  );
}

/** Result of a delivery run (sent, skipped because empty, failed) as the shared badge; the tone comes from the product state table. */
function DeliveryStatus({ status }: { status?: string }) {
  const { t } = useI18n();
  if (!status) return null;
  return <StatusBadge tone={statusTone(status)} label={t(`reportDelivery.status.${status}`)} testId="delivery-status" />;
}

function useNum() {
  const { locale } = useI18n();
  return useCallback((n: number) => fmtNum(n), [locale]);
}

export default function ReportDeliveries({
  prefill,
  onPrefillUsed,
  onOpenReport,
}: {
  prefill?: DeliveryPrefill | null;
  onPrefillUsed?: () => void;
  onOpenReport?: (name: string) => void;
}) {
  const { t } = useI18n();
  const { can } = useConfigAccess();
  const canManage = can('reports:export');
  const describe = useScheduleText();
  const fmt = useFormatTime();
  const num = useNum();

  const [items, setItems] = useState<Delivery[]>([]);
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [mailOK, setMailOK] = useState(true);
  const [zone, setZone] = useState('Europe/Istanbul');
  const [limits, setLimits] = useState<Limits>({ max_rows: 100000, pdf_max_rows: 2000, pdf_max_columns: 12, max_attachment_mb: 10, max_recipients: 50 });
  const [reports, setReports] = useState<ReportOption[]>([]);
  const rt = useReportText();
  // The list shows the report name per language (built-in reports in English); a name not in the catalog stays as is.
  const reportLabel = useMemo(() => {
    const m = new Map(reports.map((r) => [r.report_name, rt.name(r)]));
    return (name: string) => (name === COMPLIANCE_DELIVERY ? t('reportDelivery.compliance.option') : m.get(name) || name);
  }, [reports, rt, t]);
  const [editing, setEditing] = useState<Delivery | null>(null);
  const [historyOf, setHistoryOf] = useState<Delivery | null>(null);
  // Deliveries that need attention (last run failed, then paused) are listed first; the segmented filter narrows to them.
  const [show, setShow] = useState<'all' | 'failed' | 'paused'>('all');
  const [notice, setNotice] = useState<{ type: 'success' | 'error' | 'info'; text: string } | null>(null);
  const [ask, confirmEl] = useConfirm();

  const load = useCallback(async () => {
    const res = await fetchWithRetry<{ deliveries: Delivery[]; mail_configured: boolean; time_zone: string; limits: Limits }>('/api/v1/reports/deliveries', {
      useCache: false,
    });
    if (!res.ok || !res.data) {
      setLoadError(res.error || t('reportDelivery.loadFailed'));
      setLoading(false);
      return;
    }
    setItems(res.data.deliveries || []);
    setMailOK(res.data.mail_configured);
    if (res.data.time_zone) setZone(res.data.time_zone);
    if (res.data.limits) setLimits(res.data.limits);
    setLoadError(null);
    setLoading(false);
  }, [t]);

  useEffect(() => {
    void load();
    void (async () => {
      const res = await fetchWithRetry<{ reports: ReportOption[] }>('/api/v1/system/reports/catalog', { useCache: false, maxRetries: 0 });
      if (res.ok && res.data) setReports(res.data.reports || []);
    })();
  }, [load]);

  // When opened via "Schedule" from the report screen, the editor opens with that report's filters.
  useEffect(() => {
    if (!prefill || !canManage) return;
    const d = emptyDraft(zone);
    d.report_name = prefill.report_name;
    d.params = prefill.params;
    d.search = prefill.search;
    d.columns = prefill.columns;
    d.sort_column = prefill.sort_column || 'time';
    d.sort_order = prefill.sort_order || 'DESC';
    setEditing(d);
    onPrefillUsed?.();
  }, [prefill, canManage, zone, onPrefillUsed]);

  // After "Send now" the delivery is polled until the result arrives (at most 5 min).
  const watchRun = useCallback(
    async (d: Delivery, previousRunAt?: string) => {
      for (let i = 0; i < 150; i++) {
        await new Promise((r) => setTimeout(r, 2000));
        const res = await fetchWithRetry<{ delivery: Delivery; runs: Run[] }>(`/api/v1/reports/deliveries/${d.id}`, { useCache: false, maxRetries: 0 });
        if (!res.ok || !res.data) continue;
        const cur = res.data.delivery;
        setItems((prev) => prev.map((x) => (x.id === cur.id ? cur : x)));
        if (!cur.running && cur.last_run_at && cur.last_run_at !== previousRunAt) {
          if (cur.last_status === 'sent') setNotice({ type: 'success', text: t('reportDelivery.notice.sent', { name: cur.name, rows: t('reportDelivery.rows', { n: num(cur.last_rows ?? 0) }) }) });
          else if (cur.last_status === 'skipped_empty') setNotice({ type: 'info', text: t('reportDelivery.notice.skipped', { name: cur.name }) });
          else setNotice({ type: 'error', text: t('reportDelivery.notice.failed', { name: cur.name, error: cur.last_error || '' }) });
          return;
        }
      }
    },
    [num, t],
  );

  const sendNow = useCallback(
    async (d: Delivery, toMe: boolean) => {
      const res = await fetchWithRetry(`/api/v1/reports/deliveries/${d.id}/send`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ to_me: toMe }),
      });
      if (!res.ok) {
        setNotice({ type: 'error', text: t('reportDelivery.notice.failed', { name: d.name, error: (res.data as { error?: string } | null)?.error || apiErrorText(res.error) || '' }) });
        return;
      }
      setNotice({ type: 'info', text: t('reportDelivery.notice.sending', { name: d.name }) });
      setItems((prev) => prev.map((x) => (x.id === d.id ? { ...x, running: true } : x)));
      void watchRun(d, d.last_run_at);
    },
    [t, watchRun],
  );

  const setEnabled = useCallback(
    async (d: Delivery, enabled: boolean) => {
      const res = await fetchWithRetry<{ delivery: Delivery }>(`/api/v1/reports/deliveries/${d.id}/enabled`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ enabled }),
      });
      if (!res.ok || !res.data) {
        setNotice({ type: 'error', text: (res.data as { error?: string } | null)?.error || apiErrorText(res.error) || '' });
        return;
      }
      const cur = res.data.delivery;
      setItems((prev) => prev.map((x) => (x.id === cur.id ? cur : x)));
      setNotice({
        type: 'success',
        text: enabled ? t('reportDelivery.notice.resumed', { name: cur.name, time: fmt(cur.next_run_at, true) }) : t('reportDelivery.notice.paused', { name: cur.name }),
      });
    },
    [fmt, t],
  );

  const remove = useCallback(
    async (d: Delivery) => {
      const res = await fetchWithRetry(`/api/v1/reports/deliveries/${d.id}`, { method: 'DELETE' });
      if (!res.ok) {
        setNotice({ type: 'error', text: (res.data as { error?: string } | null)?.error || apiErrorText(res.error) || '' });
        return;
      }
      setItems((prev) => prev.filter((x) => x.id !== d.id));
      setNotice({ type: 'success', text: t('reportDelivery.notice.deleted', { name: d.name }) });
    },
    [t],
  );

  const askDelete = useCallback(
    async (d: Delivery) => {
      const ok = await ask({
        title: t('reportDelivery.actions.delete'),
        body: t('reportDelivery.confirmDelete', { name: d.name }),
        confirmLabel: t('reportDelivery.actions.delete'),
        cancelLabel: t('reportDelivery.editor.cancel'),
        testIds: { dialog: 'delivery-delete-dialog', ok: 'delivery-delete-confirm' },
      });
      if (ok) void remove(d);
    },
    [ask, remove, t],
  );

  const onSaved = useCallback(
    (d: Delivery, testSent: boolean, testError: string) => {
      setEditing(null);
      setItems((prev) => {
        const i = prev.findIndex((x) => x.id === d.id);
        if (i < 0) return [...prev, d].sort((a, b) => a.name.localeCompare(b.name));
        const next = [...prev];
        next[i] = d;
        return next;
      });
      setNotice({
        type: 'success',
        text: d.enabled ? t('reportDelivery.notice.saved', { name: d.name, time: fmt(d.next_run_at, true) }) : t('reportDelivery.notice.savedPaused', { name: d.name }),
      });
      if (testSent) {
        setItems((prev) => prev.map((x) => (x.id === d.id ? { ...x, running: true } : x)));
        void watchRun(d, d.last_run_at);
      } else if (testError) {
        setNotice({ type: 'error', text: t('reportDelivery.notice.failed', { name: d.name, error: testError }) });
      }
    },
    [fmt, t, watchRun],
  );

  const rank = (d: Delivery) => (d.last_status === 'failed' ? 0 : !d.enabled ? 1 : 2);
  const sorted = [...items].sort((a, b) => rank(a) - rank(b) || a.name.localeCompare(b.name));
  const failedCount = items.filter((d) => d.last_status === 'failed').length;
  const pausedCount = items.filter((d) => !d.enabled).length;
  const rows = sorted.filter((d) => (show === 'failed' ? d.last_status === 'failed' : show === 'paused' ? !d.enabled : true));
  const openReport = (d: Delivery) => (d.report_name === COMPLIANCE_DELIVERY ? window.open('/assurance/audit?tab=compliance', '_self') : onOpenReport?.(d.report_name));

  const columns: Column<Delivery>[] = [
    {
      key: 'name',
      header: t('reportDelivery.list.name'),
      className: 'max-w-[320px]',
      render: (d) => (
        <span className="block min-w-0">
          <span className="block truncate font-medium text-foreground" title={d.name}>{d.name}</span>
          <span className="mt-0.5 flex min-w-0 items-center gap-1.5 text-xs text-muted">
            <FileText className="h-3 w-3 shrink-0" aria-hidden="true" />
            <span className="truncate" title={reportLabel(d.report_name)}>{reportLabel(d.report_name)}</span>
            {d.params.length > 0 && <span className="shrink-0 rounded-md border border-border px-1.5">{t('reportDelivery.list.filters', { n: d.params.length })}</span>}
          </span>
        </span>
      ),
    },
    {
      key: 'when',
      header: t('reportDelivery.list.when'),
      render: (d) => (
        <span className="block">
          <span className="block text-foreground">{describe(d.schedule)}</span>
          <span className="block text-xs text-muted">{t(`reportDelivery.editor.windows.${d.window}`)}</span>
        </span>
      ),
    },
    {
      key: 'to',
      header: t('reportDelivery.list.to'),
      className: 'max-w-[280px]',
      render: (d) => (
        <span className="block min-w-0">
          <span className="block truncate text-foreground" title={d.recipients.join(', ')}>
            {d.recipients.slice(0, 2).join(', ')}
            {d.recipients.length > 2 && <span className="text-muted"> {t('reportDelivery.list.more', { n: d.recipients.length - 2 })}</span>}
          </span>
          <span className="mt-1 flex gap-1">
            {d.formats.map((f) => (
              <span key={f} className="rounded-md border border-border px-1.5 text-xs font-medium uppercase text-muted">
                {f === 'link' ? t('reportDelivery.editor.formats.link') : f}
              </span>
            ))}
          </span>
        </span>
      ),
    },
    {
      key: 'next',
      header: t('reportDelivery.list.nextRun'),
      className: 'whitespace-nowrap',
      render: (d) =>
        d.running ? (
          <StatusBadge tone="running" label={t('reportDelivery.list.running')} testId="delivery-running" />
        ) : d.enabled ? (
          <span className="text-foreground tabular-nums">{d.next_run_at ? fmt(d.next_run_at, true) : '—'}</span>
        ) : (
          <StatusBadge tone="warn" label={t('reportDelivery.list.paused')} testId="delivery-paused" />
        ),
    },
    {
      key: 'last',
      header: t('reportDelivery.list.lastRun'),
      className: 'max-w-[300px]',
      render: (d) =>
        d.last_run_at ? (
          <span className="block min-w-0">
            <span className="flex flex-wrap items-center gap-2">
              <DeliveryStatus status={d.last_status || undefined} />
              <span className="text-xs tabular-nums text-muted">{t('reportDelivery.rows', { n: num(d.last_rows ?? 0) })}</span>
            </span>
            <span className="mt-0.5 block text-xs tabular-nums text-muted">{fmt(d.last_run_at)}</span>
            {d.last_status === 'failed' && d.last_error && <span className="mt-0.5 block break-words text-xs text-danger">{d.last_error}</span>}
          </span>
        ) : (
          <span className="text-xs text-muted">{t('reportDelivery.list.never')}</span>
        ),
    },
  ];

  return (
    <div className="flex-1 min-h-0 flex flex-col overflow-hidden" data-testid="report-deliveries">
      <div className="shrink-0 px-5 py-3 border-b border-border">
        <Toolbar
          segmented={
            <SegmentedFilter
              label={t('reportDelivery.list.show')}
              value={show}
              onChange={(id) => setShow(id as typeof show)}
              testId="delivery-filter"
              options={[
                { id: 'all', label: t('reportDelivery.list.all'), count: items.length },
                { id: 'failed', label: t('reportDelivery.list.failed'), count: failedCount },
                { id: 'paused', label: t('reportDelivery.list.paused'), count: pausedCount },
              ]}
            />
          }
          meta={<InfoHint text={`${t('reportDelivery.intro')} ${t('reportDelivery.introInfo')}`} guide="using/reports/" testId="delivery-intro" />}
          actions={
            canManage ? (
              <Button variant="primary" size="md" icon={<Plus className="w-4 h-4" />} onClick={() => setEditing(emptyDraft(zone))} data-testid="delivery-new">
                {t('reportDelivery.newButton')}
              </Button>
            ) : undefined
          }
        />
      </div>

      {!mailOK && (
        <div role="alert" className="shrink-0 flex items-center gap-2 px-5 py-2 border-b border-border text-sm text-warning" data-testid="delivery-mail-missing">
          <AlertTriangle className="w-4 h-4 shrink-0" />
          <span>{t('reportDelivery.mailMissing')}</span>
          <Link href="/settings?tab=notify" className="underline font-medium">
            {t('reportDelivery.mailMissingLink')}
          </Link>
        </div>
      )}
      {!canManage && <div role="status" className="shrink-0 px-5 py-2 border-b border-border text-sm text-muted">{t('reportDelivery.readOnly')}</div>}

      {notice && (
        <div
          role={notice.type === 'error' ? 'alert' : 'status'}
          className={`shrink-0 flex items-center justify-between gap-2 px-5 py-2 border-b border-border text-sm ${
            notice.type === 'error' ? 'text-danger' : notice.type === 'success' ? 'text-success' : 'text-info'
          }`}
          data-testid="delivery-notice"
        >
          <span>{notice.text}</span>
          <button type="button" onClick={() => setNotice(null)} className="cursor-pointer" aria-label={t('common.close')}>
            <X className="w-3.5 h-3.5" />
          </button>
        </div>
      )}

      <div className="flex-1 min-h-0 overflow-y-auto custom-scrollbar px-5 py-2">
      {loading ? (
        <SkeletonRows rows={5} cols={4} className="px-2 [&>div]:h-14" />
      ) : loadError ? (
        <div role="alert" className="py-3 text-sm text-danger">{loadError}</div>
      ) : (
        <DataTable
          columns={columns}
          rows={rows}
          rowKey={(d) => d.id}
          rowTestId="delivery-item"
          testId="delivery-table"
          ariaLabel={t('reportDelivery.list.title')}
          stickyHeader
          emptyTitle={t('reportDelivery.empty.title')}
          emptyDescription={items.length === 0 ? t('reportDelivery.empty.body') : undefined}
          onRowClick={(d) => (canManage ? setEditing({ ...d }) : setHistoryOf(d))}
          rowLabel={(d) => d.name}
          rowClassName={(d) => (d.enabled ? '' : 'opacity-80')}
          rowActions={(d) => (
            <RowActions
              testId="delivery-row"
              menuLabel={t('reportDelivery.actions.more')}
              toggle={canManage ? { checked: d.enabled, onChange: (v) => void setEnabled(d, v), label: t(d.enabled ? 'reportDelivery.actions.pause' : 'reportDelivery.actions.resume'), testId: 'delivery-toggle' } : undefined}
              items={[
                { id: 'delivery-send', label: t('reportDelivery.actions.sendNow'), icon: Send, onSelect: () => void sendNow(d, false), disabled: d.running, hidden: !canManage },
                { id: 'delivery-send-me', label: t('reportDelivery.actions.sendMe'), icon: Mail, onSelect: () => void sendNow(d, true), disabled: d.running, hidden: !canManage },
                { id: 'delivery-history', label: t('reportDelivery.actions.history'), icon: History, onSelect: () => setHistoryOf(d) },
                { id: 'delivery-open-report', label: t('reportDelivery.actions.openReport'), icon: FileText, onSelect: () => openReport(d) },
                { id: 'delivery-edit', label: t('reportDelivery.actions.edit'), icon: Pencil, onSelect: () => setEditing({ ...d }), hidden: !canManage },
                { id: 'delivery-delete', label: t('reportDelivery.actions.delete'), icon: Trash2, onSelect: () => void askDelete(d), danger: true, hidden: !canManage },
              ]}
            />
          )}
        />
      )}
      </div>

      {editing && (
        <DeliveryEditor
          initial={editing}
          reports={reports}
          limits={limits}
          zone={zone}
          onCancel={() => setEditing(null)}
          onSaved={onSaved}
        />
      )}
      {historyOf && <DeliveryHistory delivery={historyOf} onClose={() => setHistoryOf(null)} />}
      {confirmEl}
    </div>
  );
}


// ---------------------------------------------------------------- editor

function Section({ n, title, children }: { n: number; title: string; children: React.ReactNode }) {
  return (
    <section className="space-y-2.5">
      <h3 className="text-sm font-medium text-foreground flex items-baseline gap-2 pb-1.5 border-b border-border">
        <span className="text-muted tabular-nums">{n}.</span>
        {title}
      </h3>
      <div className="space-y-2.5">{children}</div>
    </section>
  );
}

function DeliveryEditor({
  initial,
  reports,
  limits,
  zone,
  onCancel,
  onSaved,
}: {
  initial: Delivery;
  reports: ReportOption[];
  limits: Limits;
  zone: string;
  onCancel: () => void;
  onSaved: (d: Delivery, testSent: boolean, testError: string) => void;
}) {
  const { t } = useI18n();
  const rt = useReportText();
  const { user } = useAuth();
  // A compliance report delivery is available to admins and auditors only (the server enforces this too).
  const canCompliance = user?.role === 'admin' || user?.role === 'auditor';
  const describe = useScheduleText();
  const fmt = useFormatTime();
  const num = useNum();
  const [d, setD] = useState<Delivery>(initial);
  const [nameTouched, setNameTouched] = useState(!!initial.id);
  const [rcptText, setRcptText] = useState('');
  const [rcptError, setRcptError] = useState<string | null>(null);
  const [preview, setPreview] = useState<{ upcoming: string[]; window_from?: string; window_to?: string } | null>(null);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [showMore, setShowMore] = useState(!!initial.id);

  const update = (patch: Partial<Delivery>) => setD((prev) => ({ ...prev, ...patch }));
  const updateSchedule = (patch: Partial<Schedule>) => setD((prev) => ({ ...prev, schedule: { ...prev.schedule, ...patch } }));

  // The name is optional: if omitted it is suggested from report name + schedule ("Privileged User Activity - Every Monday 09:00").
  const autoName = (x: Delivery) => {
    const r = reports.find((y) => y.report_name === x.report_name);
    const label = x.report_name === COMPLIANCE_DELIVERY ? t('reportDelivery.compliance.option') : r ? rt.name(r) : x.report_name;
    return `${label} — ${describe(x.schedule)}`;
  };
  useEffect(() => {
    if (nameTouched || !d.report_name) return;
    // The suggested name comes from the displayed report name (the English name for built-ins in English); in the record it is the user's text.
    setD((prev) => {
      return { ...prev, name: autoName(prev) };
    });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [d.report_name, d.window, d.schedule, nameTouched, t, reports, rt, describe]);

  // Schedule preview: next send times and the first send's period come from the server's calculation.
  useEffect(() => {
    const s = d.schedule;
    if (s.kind === 'weekly' && !(s.weekdays || []).length) {
      setPreview(null);
      return;
    }
    const h = setTimeout(async () => {
      const res = await fetchWithRetry<{ upcoming: string[]; window_from?: string; window_to?: string }>('/api/v1/reports/deliveries/preview', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ schedule: s, time_zone: d.time_zone || zone, window: d.window }),
        maxRetries: 0,
      });
      if (res.ok && res.data) setPreview(res.data);
    }, 250);
    return () => clearTimeout(h);
  }, [d.schedule, d.window, d.time_zone, zone]);

  const addRecipients = (raw: string) => {
    const parts = raw.split(/[\s,;]+/).map((x) => x.trim()).filter(Boolean);
    if (parts.length === 0) return true;
    const bad = parts.find((x) => !EMAIL_RE.test(x));
    if (bad) {
      setRcptError(t('reportDelivery.editor.invalidEmail', { v: bad }));
      return false;
    }
    setRcptError(null);
    setD((prev) => {
      const seen = new Set(prev.recipients.map((x) => x.toLowerCase()));
      const next = [...prev.recipients];
      for (const p of parts) {
        if (!seen.has(p.toLowerCase())) {
          seen.add(p.toLowerCase());
          next.push(p);
        }
      }
      return { ...prev, recipients: next.slice(0, limits.max_recipients) };
    });
    return true;
  };

  // Option value is report_name (identifier), label is the localized display name; group heading is the localized category.
  const groupedReports = useMemo(() => {
    const groups = new Map<string, { value: string; label: string }[]>();
    for (const r of reports) {
      const g = r.category && r.category !== 'Özel Raporlar' ? rt.category(r) || r.category : r.builtin ? t('reportsPage.sidebar.groupGeneral') : t('reportsPage.sidebar.groupMine');
      if (!groups.has(g)) groups.set(g, []);
      groups.get(g)!.push({ value: r.report_name, label: rt.name(r) });
    }
    if (canCompliance || d.report_name === COMPLIANCE_DELIVERY) {
      groups.set(t('reportDelivery.compliance.group'), [{ value: COMPLIANCE_DELIVERY, label: t('reportDelivery.compliance.option') }]);
    }
    if (d.report_name && d.report_name !== COMPLIANCE_DELIVERY && !reports.some((r) => r.report_name === d.report_name)) {
      groups.set('—', [{ value: d.report_name, label: d.report_name }]);
    }
    return [...groups.entries()];
  }, [reports, d.report_name, t, rt, canCompliance]);
  const isCompliance = d.report_name === COMPLIANCE_DELIVERY;
  // The report's own filters cannot be removed here: a delivery never runs wider than the report.
  const floorKeys = useMemo(
    () => new Set(reportFloor(reports.find((r) => r.report_name === d.report_name)?.saved_params).params.filter((p) => p.key !== 'group_by').map((p) => p.key)),
    [reports, d.report_name],
  );

  const missing = (): string | null => {
    if (!d.report_name) return t('reportDelivery.editor.missing.report');
    if (isCompliance && !complianceParam(d.params, 'frameworks')) return t('reportDelivery.compliance.missing');
    if (d.schedule.kind === 'weekly' && !(d.schedule.weekdays || []).length) return t('reportDelivery.editor.missing.weekdays');
    if (d.recipients.length === 0 && !rcptText.trim()) return t('reportDelivery.editor.missing.recipients');
    if (d.formats.length === 0) return t('reportDelivery.editor.missing.formats');
    if (d.formats.includes('link') && !d.link_base_url.trim()) return t('reportDelivery.editor.missing.base');
    return null;
  };

  const save = async (sendTest: boolean) => {
    if (rcptText.trim() && !addRecipients(rcptText)) return;
    setRcptText('');
    const m = missing();
    if (m) {
      setError(m);
      return;
    }
    setSaving(true);
    setError(null);
    // addRecipients updates state asynchronously: the body is built from the current recipients.
    const extra = rcptText.split(/[\s,;]+/).map((x) => x.trim()).filter(Boolean);
    const body = { ...d, name: d.name.trim() || autoName(d), recipients: Array.from(new Set([...d.recipients, ...extra])), time_zone: d.time_zone || zone };
    const res = await fetchWithRetry<{ delivery: Delivery }>(d.id ? `/api/v1/reports/deliveries/${d.id}` : '/api/v1/reports/deliveries', {
      method: d.id ? 'PUT' : 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body),
    });
    if (!res.ok || !res.data?.delivery) {
      setSaving(false);
      setError((res.data as { error?: string } | null)?.error || apiErrorText(res.error) || '');
      return;
    }
    const saved = res.data.delivery;
    let testSent = false;
    let testError = '';
    if (sendTest) {
      const s = await fetchWithRetry(`/api/v1/reports/deliveries/${saved.id}/send`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ to_me: true }),
      });
      testSent = s.ok;
      if (!s.ok) testError = (s.data as { error?: string } | null)?.error || apiErrorText(s.error) || '?';
    }
    setSaving(false);
    onSaved(saved, testSent, testError);
  };

  const editorRef = useRef<HTMLDivElement>(null);
  useModalFocus(editorRef, true, onCancel, { dismissible: !saving });

  const s = d.schedule;
  const how = d.formats.map((f) => t(`reportDelivery.editor.how.${f}`)).join(' + ');
  const toText = d.recipients.length === 0 ? '…' : d.recipients.length <= 2 ? d.recipients.join(', ') : t('reportDelivery.editor.recipientsCount', { n: d.recipients.length });
  const firstSend = preview?.upcoming?.[0];
  const hasEmail = !!user?.email;

  return (
    <div className="fixed inset-0 z-[9998] bg-black/50 flex justify-end" onMouseDown={onCancel}>
      <div
        ref={editorRef}
        tabIndex={-1}
        className="h-full w-full max-w-2xl bg-background border-l border-border shadow-overlay flex flex-col outline-none"
        onMouseDown={(e) => e.stopPropagation()}
        role="dialog"
        aria-modal="true"
        data-testid="delivery-editor"
      >
        <div className="px-5 py-4 border-b border-border flex items-center justify-between bg-surface">
          <h2 className="text-base font-medium text-foreground flex items-center gap-2">
            {d.id ? t('reportDelivery.editor.titleEdit') : t('reportDelivery.editor.titleNew')}
          </h2>
          <button type="button" onClick={onCancel} className="p-1 rounded-md text-muted hover:text-foreground hover:bg-surface-2 cursor-pointer" aria-label={t('reportDelivery.editor.cancel')}>
            <X className="w-4 h-4" />
          </button>
        </div>

        <div className="flex-1 overflow-y-auto custom-scrollbar px-5 py-5 space-y-6">
          <Section n={1} title={t('reportDelivery.editor.step1')}>
            <select
              value={d.report_name}
              onChange={(e) => {
                const v = e.target.value;
                // A report picked here carries its own saved filters, exactly as "Schedule" on the report screen does.
                const floor = reportFloor(reports.find((r) => r.report_name === v)?.saved_params);
                update({
                  report_name: v,
                  params: v === initial.report_name ? initial.params : v === COMPLIANCE_DELIVERY ? [{ key: 'lang', value: 'tr' }] : floor.params,
                  search: v === initial.report_name ? initial.search : v === COMPLIANCE_DELIVERY ? '' : floor.search,
                  columns: v === initial.report_name ? initial.columns : [],
                  ...(v === COMPLIANCE_DELIVERY ? { formats: ['pdf' as Format] } : {}),
                });
              }}
              className="w-full h-9 bg-surface border border-border rounded-lg px-2.5 text-sm text-foreground focus:outline-none focus:border-primary"
              data-testid="delivery-report"
            >
              <option value="">{t('reportDelivery.editor.reportPick')}</option>
              {groupedReports.map(([g, opts]) => (
                <optgroup key={g} label={g}>
                  {opts.map((o) => (
                    <option key={o.value} value={o.value}>
                      {o.label}
                    </option>
                  ))}
                </optgroup>
              ))}
            </select>
            {isCompliance ? (
              <ComplianceDeliveryFields params={d.params} onChange={(params) => update({ params })} />
            ) : (
            <div className="rounded-lg border border-border bg-surface p-3 space-y-2">
              <div className="text-xs font-medium text-muted">{t('reportDelivery.editor.filters')}</div>
              {d.params.length === 0 ? (
                <div className="text-xs text-muted">{t('reportDelivery.editor.noFilters')}</div>
              ) : (
                <div className="flex flex-wrap gap-1.5">
                  {d.params.map((p, i) => {
                    // Count mode is not a filter: it is the field the report is grouped by ("Count: Object (table)").
                    if (p.key === 'group_by') {
                      return (
                        <span key={`${p.key}-${i}`} className="inline-flex items-center gap-1.5 h-7 rounded-md border border-border-strong pl-2.5 pr-1 text-sm">
                          <span className="font-medium text-foreground">{t('reportsPage.panel.groupBy')}</span>
                          <span className="text-foreground">{t(`reportsPage.panel.groupDims.${p.value}`)}</span>
                          <button
                            type="button"
                            onClick={() => update({ params: d.params.filter((_, j) => j !== i) })}
                            className="p-0.5 rounded-md text-muted hover:text-danger cursor-pointer"
                            aria-label={t('reportDelivery.editor.removeFilter')}
                          >
                            <X className="w-3 h-3" />
                          </button>
                        </span>
                      );
                    }
                    const { op, operand } = parseFilter(p.value);
                    const dict = t(`reportsUi.inline.col.${p.key}.label`);
                    const label = dict !== `reportsUi.inline.col.${p.key}.label` ? dict : p.key;
                    const opLabel = t(`reportsPage.op.${op}`);
                    const special = specialText(t, p.key, p.value, label);
                    return (
                      <span key={`${p.key}-${i}`} className="inline-flex items-center gap-1.5 h-7 rounded-md border border-border-strong pl-2.5 pr-1 text-sm">
                        {special ? <span className="font-medium text-foreground" data-testid="delivery-filter-special">{special}</span> : (<>
                        <span className="font-medium text-foreground">{label}</span>
                        <span className="text-muted">{opLabel.startsWith('reportsPage.') ? op : opLabel}</span>
                        <span className="font-mono text-foreground">{operand}</span>
                        </>)}
                        {!floorKeys.has(p.key) && (
                          <button
                            type="button"
                            onClick={() => update({ params: d.params.filter((_, j) => j !== i) })}
                            className="p-0.5 rounded-md text-muted hover:text-danger cursor-pointer"
                            aria-label={t('reportDelivery.editor.removeFilter')}
                          >
                            <X className="w-3 h-3" />
                          </button>
                        )}
                      </span>
                    );
                  })}
                </div>
              )}
              <input
                value={d.search}
                onChange={(e) => update({ search: e.target.value })}
                placeholder={t('reportDelivery.editor.searchPlaceholder')}
                aria-label={t('reportDelivery.editor.search')}
                className="w-full h-8 bg-background border border-border rounded-lg px-2.5 text-xs text-foreground focus:outline-none focus:border-primary"
              />
              <div className="text-xs text-muted">
                {d.columns.length > 0 ? t('reportDelivery.editor.columns', { n: d.columns.length }) : t('reportDelivery.editor.allColumns')} <InfoHint text={t('reportDelivery.editor.filtersHint')} />
              </div>
            </div>
            )}
          </Section>

          <Section n={2} title={t('reportDelivery.editor.step2')}>
            <div className="grid grid-cols-2 sm:grid-cols-3 gap-2">
              {WINDOWS.map((w) => (
                <button
                  key={w}
                  type="button"
                  onClick={() => update({ window: w })}
                  aria-pressed={d.window === w}
                  className={`text-left rounded-md border p-2.5 cursor-pointer transition-colors ${d.window === w ? 'border-primary bg-surface-2' : 'border-border hover:bg-surface-2'}`}
                  data-testid={`delivery-window-${w}`}
                >
                  <div className="text-sm font-medium text-foreground">{t(`reportDelivery.editor.windows.${w}`)}</div>
                  <div className="text-xs text-muted">{t(`reportDelivery.editor.windowHints.${w}`)}</div>
                </button>
              ))}
            </div>
            {preview?.window_from && preview?.window_to && (
              <div className="text-xs text-muted">{t('reportDelivery.editor.firstPeriod', { from: fmt(preview.window_from), to: fmt(preview.window_to) })}</div>
            )}
          </Section>

          <Section n={3} title={t('reportDelivery.editor.step3')}>
            <div className="inline-flex rounded-lg border border-border bg-surface p-0.5">
              {(['daily', 'weekly', 'monthly'] as const).map((k) => (
                <button
                  key={k}
                  type="button"
                  onClick={() =>
                    updateSchedule({ kind: k, weekdays: k === 'weekly' ? (s.weekdays?.length ? s.weekdays : [7]) : undefined, month_day: k === 'monthly' ? (s.month_day ?? 1) : undefined })
                  }
                  className={`px-3 h-8 rounded-md text-sm font-medium cursor-pointer ${s.kind === k ? 'bg-surface-2 text-foreground' : 'text-muted hover:text-foreground'}`}
                  data-testid={`delivery-freq-${k}`}
                >
                  {t(`reportDelivery.editor.freq.${k}`)}
                </button>
              ))}
            </div>
            {s.kind === 'weekly' && (
              <div className="flex flex-wrap gap-1.5" aria-label={t('reportDelivery.editor.weekdays')}>
                {[1, 2, 3, 4, 5, 6, 7].map((day) => {
                  const on = (s.weekdays || []).includes(day);
                  return (
                    <button
                      key={day}
                      type="button"
                      aria-pressed={on}
                      onClick={() => updateSchedule({ weekdays: on ? (s.weekdays || []).filter((x) => x !== day) : [...(s.weekdays || []), day].sort((a, b) => a - b) })}
                      className={`w-11 h-8 rounded-md border text-sm font-medium cursor-pointer ${on ? 'border-primary bg-surface-2 text-foreground' : 'border-border text-muted hover:text-foreground'}`}
                      data-testid={`delivery-day-${day}`}
                    >
                      {t(`reportDelivery.dayShort.${day - 1}`)}
                    </button>
                  );
                })}
              </div>
            )}
            <div className="flex flex-wrap items-end gap-3">
              {s.kind === 'monthly' && (
                <label className="text-xs text-muted space-y-1">
                  <span className="block">{t('reportDelivery.editor.monthDay')}</span>
                  <select
                    value={s.month_day ?? 1}
                    onChange={(e) => updateSchedule({ month_day: Number(e.target.value) })}
                    className="h-8 bg-surface border border-border rounded-lg px-2 text-sm text-foreground"
                  >
                    {Array.from({ length: 28 }, (_, i) => i + 1).map((n) => (
                      <option key={n} value={n}>
                        {n}
                      </option>
                    ))}
                    <option value={0}>{t('reportDelivery.editor.lastDay')}</option>
                  </select>
                </label>
              )}
              <label className="text-xs text-muted space-y-1">
                <span className="block">{t('reportDelivery.editor.time')}</span>
                <input
                  type="time"
                  value={`${pad(s.hour)}:${pad(s.minute)}`}
                  onChange={(e) => {
                    const [h, m] = e.target.value.split(':').map(Number);
                    if (!Number.isNaN(h) && !Number.isNaN(m)) updateSchedule({ hour: h, minute: m });
                  }}
                  className="h-8 bg-surface border border-border rounded-lg px-2 text-sm text-foreground"
                  data-testid="delivery-time"
                />
              </label>
              <span className="text-xs text-muted pb-2">{t('reportDelivery.editor.zone', { zone: d.time_zone || zone })}</span>
            </div>
          </Section>

          <Section n={4} title={t('reportDelivery.editor.step4')}>
            <div className="rounded-lg border border-border bg-surface p-2 flex flex-wrap gap-1.5 focus-within:border-primary">
              {d.recipients.map((r) => (
                <span key={r} className="inline-flex items-center gap-1 h-7 rounded-md border border-border-strong pl-2.5 pr-1 text-sm text-foreground">
                  {r}
                  <button type="button" onClick={() => update({ recipients: d.recipients.filter((x) => x !== r) })} className="p-0.5 rounded-md text-muted hover:text-danger cursor-pointer" aria-label="x">
                    <X className="w-3 h-3" />
                  </button>
                </span>
              ))}
              <input
                value={rcptText}
                onChange={(e) => {
                  const v = e.target.value;
                  if (/[,;\s]$/.test(v)) {
                    if (addRecipients(v)) setRcptText('');
                    else setRcptText(v.trimEnd().replace(/[,;]$/, ''));
                  } else setRcptText(v);
                }}
                onKeyDown={(e) => {
                  if (e.key === 'Enter') {
                    e.preventDefault();
                    if (addRecipients(rcptText)) setRcptText('');
                  } else if (e.key === 'Backspace' && !rcptText && d.recipients.length) {
                    update({ recipients: d.recipients.slice(0, -1) });
                  }
                }}
                onBlur={() => {
                  if (rcptText.trim() && addRecipients(rcptText)) setRcptText('');
                }}
                placeholder={d.recipients.length ? '' : t('reportDelivery.editor.recipientsPlaceholder')}
                aria-label={t('reportDelivery.editor.recipients')}
                className="flex-1 min-w-[180px] h-7 bg-transparent text-sm text-foreground focus:outline-none"
                data-testid="delivery-recipients"
              />
            </div>
            <div className={`text-xs ${rcptError ? 'text-danger' : 'text-muted'}`}>{rcptError || t('reportDelivery.editor.recipientsHint', { n: limits.max_recipients })}</div>
            <div className="grid gap-2 sm:grid-cols-3">
              {FORMATS.filter((f) => !isCompliance || f !== 'link').map((f) => {
                const on = d.formats.includes(f);
                const Icon = f === 'csv' ? FileSpreadsheet : f === 'pdf' ? FileText : Link2;
                return (
                  <button
                    key={f}
                    type="button"
                    aria-pressed={on}
                    onClick={() => update({ formats: on ? d.formats.filter((x) => x !== f) : FORMATS.filter((x) => x === f || d.formats.includes(x)) })}
                    className={`text-left rounded-md border p-2.5 cursor-pointer transition-colors ${on ? 'border-primary bg-surface-2' : 'border-border hover:bg-surface-2'}`}
                    data-testid={`delivery-format-${f}`}
                  >
                    <div className="text-sm font-medium text-foreground flex items-center gap-1.5">
                      <Icon className="w-4 h-4 text-primary" />
                      {t(`reportDelivery.editor.formats.${f}`)}
                    </div>
                    <div className="text-xs text-muted mt-0.5">
                      {f === 'pdf'
                        ? t('reportDelivery.editor.formats.pdfHint', { rows: num(limits.pdf_max_rows), cols: limits.pdf_max_columns })
                        : t(`reportDelivery.editor.formats.${f}Hint`)}
                    </div>
                  </button>
                );
              })}
            </div>
            <div className="text-xs text-muted">{t('reportDelivery.editor.attachLimit', { mb: limits.max_attachment_mb })}</div>
            {d.formats.includes('link') && (
              <div className="grid gap-3 sm:grid-cols-[1fr_auto]">
                <label className="text-xs text-muted space-y-1">
                  <span className="block">{t('reportDelivery.editor.linkBase')}</span>
                  <input
                    value={d.link_base_url}
                    onChange={(e) => update({ link_base_url: e.target.value })}
                    className="w-full h-8 bg-surface border border-border rounded-lg px-2.5 text-sm text-foreground font-mono"
                  />
                  <span className="block text-xs">{t('reportDelivery.editor.linkBaseHint')}</span>
                </label>
                <label className="text-xs text-muted space-y-1">
                  <span className="block">{t('reportDelivery.editor.linkTtl')}</span>
                  <select value={d.link_ttl_days} onChange={(e) => update({ link_ttl_days: Number(e.target.value) })} className="h-8 bg-surface border border-border rounded-lg px-2 text-sm text-foreground">
                    {[1, 3, 7, 14, 30, 90].map((n) => (
                      <option key={n} value={n}>
                        {t('reportDelivery.editor.days', { n })}
                      </option>
                    ))}
                  </select>
                </label>
              </div>
            )}
          </Section>

          <Section n={5} title={t('reportDelivery.editor.step5')}>
            <label className="block text-xs text-muted space-y-1">
              <span className="block">{t('reportDelivery.editor.name')}</span>
              <input
                value={d.name}
                onChange={(e) => {
                  setNameTouched(true);
                  update({ name: e.target.value });
                }}
                placeholder={t('reportDelivery.editor.namePlaceholder')}
                className="w-full h-9 bg-surface border border-border rounded-lg px-2.5 text-sm text-foreground focus:outline-none focus:border-primary"
                data-testid="delivery-name"
              />
            </label>
            <button type="button" onClick={() => setShowMore((v) => !v)} className="text-xs text-primary inline-flex items-center gap-1 cursor-pointer">
              <ChevronDown className={`w-3.5 h-3.5 transition ${showMore ? 'rotate-180' : ''}`} />
              {t('reportDelivery.editor.message')}
            </button>
            {showMore && (
              <div className="space-y-3">
                <textarea
                  value={d.message}
                  onChange={(e) => update({ message: e.target.value })}
                  placeholder={t('reportDelivery.editor.messagePlaceholder')}
                  rows={3}
                  className="w-full bg-surface border border-border rounded-lg px-2.5 py-2 text-sm text-foreground focus:outline-none focus:border-primary"
                />
                <div className="flex items-center gap-1.5">
                  <label className="flex items-start gap-2 text-sm text-foreground cursor-pointer">
                    <input type="checkbox" checked={d.skip_empty} onChange={(e) => update({ skip_empty: e.target.checked })} className="mt-1" />
                    <span>{t('reportDelivery.editor.skipEmpty')}</span>
                  </label>
                  <InfoHint text={t('reportDelivery.editor.skipEmptyHint')} />
                </div>
                <label className="flex items-center gap-2 text-sm text-foreground cursor-pointer">
                  <input type="checkbox" checked={d.enabled} onChange={(e) => update({ enabled: e.target.checked })} />
                  {t('reportDelivery.editor.enabled')}
                </label>
              </div>
            )}
          </Section>
        </div>

        <div className="border-t border-border bg-surface px-5 py-4 space-y-3">
          <div className="border-t border-border pt-3 text-sm text-foreground" data-testid="delivery-summary">
            <div className="text-xs font-medium text-muted mb-0.5">{t('reportDelivery.editor.summaryTitle')}</div>
            {t('reportDelivery.editor.summary', {
              when: describe(s),
              zone: d.time_zone || zone,
              period: t(`reportDelivery.editor.periodWord.${d.window}`),
              to: toText,
              how: how || '…',
            })}
            <div className="text-xs text-muted mt-1">
              {d.enabled ? (firstSend ? t('reportDelivery.editor.summaryFirst', { time: fmt(firstSend, true) }) : '') : t('reportDelivery.editor.summaryPaused')}
            </div>
          </div>
          {error && <div className="text-sm text-danger" data-testid="delivery-error">{error}</div>}
          <div className="flex items-center justify-end gap-2 flex-wrap">
            <button type="button" onClick={onCancel} className="h-9 px-3 rounded-lg border border-border text-sm font-medium cursor-pointer">
              {t('reportDelivery.editor.cancel')}
            </button>
            <button
              type="button"
              disabled={saving || !hasEmail}
              onClick={() => void save(true)}
              title={hasEmail ? undefined : t('reportDelivery.editor.noEmailForTest')}
              className="h-8 px-3 rounded-md border border-border-strong hover:bg-surface-2 text-foreground text-sm font-medium flex items-center gap-1.5 cursor-pointer disabled:opacity-50"
              data-testid="delivery-save-test"
            >
              <Mail className="w-4 h-4" />
              {t('reportDelivery.editor.saveAndTest')}
            </button>
            <button
              type="button"
              disabled={saving}
              onClick={() => void save(false)}
              className="h-8 px-3 rounded-md bg-primary hover:bg-primary-hover text-primary-foreground text-sm font-medium flex items-center gap-1.5 cursor-pointer disabled:opacity-50"
              data-testid="delivery-save"
            >
              {saving ? <CubeLoader className="w-4 h-4 animate-spin" /> : <CalendarClock className="w-4 h-4" />}
              {saving ? t('reportDelivery.editor.saving') : t('reportDelivery.editor.save')}
            </button>
          </div>
        </div>
      </div>
    </div>
  );
}

// ---------------------------------------------------------------- history

function DeliveryHistory({ delivery, onClose }: { delivery: Delivery; onClose: () => void }) {
  const { t } = useI18n();
  const fmt = useFormatTime();
  const num = useNum();
  const [runs, setRuns] = useState<Run[] | null>(null);
  const alive = useRef(true);

  useEffect(() => {
    alive.current = true;
    void (async () => {
      const res = await fetchWithRetry<{ runs: Run[] }>(`/api/v1/reports/deliveries/${delivery.id}`, { useCache: false });
      if (alive.current) setRuns(res.ok && res.data ? res.data.runs || [] : []);
    })();
    return () => {
      alive.current = false;
    };
  }, [delivery.id]);

  return (
    <Modal open onClose={onClose} wide testId="delivery-history-dialog" title={t('reportDelivery.history.title', { name: delivery.name })}>
          {runs === null ? (
            <div className="flex justify-center py-10">
              <CubeLoader className="w-5 h-5 animate-spin text-primary" />
            </div>
          ) : runs.length === 0 ? (
            <div className="text-sm text-muted text-center py-10">{t('reportDelivery.history.empty')}</div>
          ) : (
            <table className="w-full text-xs table-fixed">
              <colgroup>
                <col className="w-[15%]" />
                <col className="w-[11%]" />
                <col className="w-[22%]" />
                <col className="w-[8%]" />
                <col className="w-[28%]" />
                <col className="w-[16%]" />
              </colgroup>
              <thead>
                <tr className="text-left text-muted border-b border-border">
                  <th className="py-2 pr-3 font-medium">{t('reportDelivery.history.when')}</th>
                  <th className="py-2 pr-3 font-medium">{t('reportDelivery.history.trigger')}</th>
                  <th className="py-2 pr-3 font-medium">{t('reportDelivery.history.period')}</th>
                  <th className="py-2 pr-3 font-medium text-right">{t('reportDelivery.history.rows')}</th>
                  <th className="py-2 pr-3 font-medium">{t('reportDelivery.history.files')}</th>
                  <th className="py-2 font-medium">{t('reportDelivery.history.status')}</th>
                </tr>
              </thead>
              <tbody>
                {runs.map((r) => (
                  <tr key={r.id} className="border-b border-border/50 align-top">
                    <td className="py-2 pr-3">{fmt(r.started_at)}</td>
                    <td className="py-2 pr-3">{r.trigger === 'manual' ? t('reportDelivery.history.manual', { by: r.triggered_by }) : t('reportDelivery.history.schedule')}</td>
                    <td className="py-2 pr-3">{r.window_from && r.window_to ? `${fmt(r.window_from)} – ${fmt(r.window_to)}` : ''}</td>
                    <td className="py-2 pr-3 text-right tabular-nums">
                      {num(r.row_count)}
                      {r.truncated && <span className="text-warning"> ({t('reportDelivery.history.truncated')})</span>}
                    </td>
                    <td className="py-2 pr-3 min-w-0">
                      {Object.entries(
                        r.files.reduce<Record<string, string[]>>((acc, f) => {
                          (acc[f.name] ||= []).push(t(`reportDelivery.history.${f.delivery === 'link' ? 'link' : 'attachment'}`));
                          return acc;
                        }, {}),
                      ).map(([name, kinds]) => (
                        <div key={name} className="break-all">
                          {name.endsWith('.pdf') ? <FileText className="w-3 h-3 inline mr-1 text-danger" /> : <FileSpreadsheet className="w-3 h-3 inline mr-1 text-success" />}
                          {name} <span className="text-muted">({kinds.join(', ')})</span>
                        </div>
                      ))}
                    </td>
                    <td className="py-2">
                      <DeliveryStatus status={r.status} />
                      {r.error && <div className="text-danger mt-1 break-words max-w-xs">{r.error}</div>}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
    </Modal>
  );
}
