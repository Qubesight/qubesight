// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Alerts -> Report alerts: alerts created from Reports with "Alert". Each row summarises a report (snapshot), its time window, schedule and
// condition; last run (time, rows, state, error), next run, enable switch, and in the row menu: run now, edit (or try), run history,
// open report, refresh from report, snooze and delete. Server: /api/v1/assurance/report-alerts (Enterprise; administrators write,
// alert-reader roles read).

import React, { useCallback, useState } from 'react';
import Link from 'next/link';
import { BellRing, Eye, FlaskConical, History, Pause, Pencil, Play, RefreshCw, Trash2 } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useToast } from '@/components/ui/Toast';
import { useReportText, type ReportTextFields } from '@/components/reports/reportText';
import ReportAlertDialog from '@/components/reports/ReportAlertDialog';
import { useReportAlertText, type ReportAlert, type ReportAlertMeta, type ReportAlertRun } from '@/components/reports/reportAlert';
import { SkeletonTable } from '@/components/ui/Skeleton';
import StatusBadge from '@/components/ui/StatusBadge';
import DataTable, { type Column } from '@/components/ui/DataTable';
import RowActions from '@/components/ui/RowActions';
import EmptyState from '@/components/ui/EmptyState';
import { Btn, BtnLink, ErrorBox, Modal, apiCall, apiCallRaw, fmtRelative, fmtTime, useApi } from '../shared';
import { FIT_COL, FitPanel } from '../fit';
import { useConfirm } from '../ConfirmModal';

const BASE = '/api/v1/assurance/report-alerts';

const snoozed = (a: ReportAlert) => !!a.snooze_until && new Date(a.snooze_until).getTime() > Date.now();

// canTry: "Try now" and "Backtest" (administrator, analyst, DBA; same as the API's try roles). A tester who cannot edit opens the dialog in try-only mode.
export default function ReportAlertsTab({ canEdit, canTry = canEdit }: { canEdit: boolean; canTry?: boolean }) {
  const { t, locale } = useI18n();
  const toast = useToast();
  const text = useReportAlertText();
  const rt = useReportText();
  const { confirm, dialog: confirmDialog } = useConfirm();
  const { data, loading, error, reload, setData } = useApi<ReportAlertMeta>(BASE, 15000);
  const reports = useApi<{ reports: ReportTextFields[] }>('/api/v1/system/reports/catalog');
  const [editing, setEditing] = useState<ReportAlert | null>(null);
  const [history, setHistory] = useState<ReportAlert | null>(null);
  const label = useCallback(
    (name: string, nameEN?: string) => {
      const r = (reports.data?.reports || []).find((x) => x.report_name === name);
      return r ? rt.name(r) : (locale === 'en' && nameEN) || name;
    },
    [reports.data, rt, locale],
  );

  const post = async (a: ReportAlert, path: string, body?: unknown, okText?: string) => {
    const r = await apiCallRaw('POST', `${BASE}/${a.id}/${path}`, body ?? {});
    if (!r.ok) {
      toast(r.json?.error || r.json?.detail || `HTTP ${r.status}`, 'error');
      return false;
    }
    if (okText) toast(okText, 'success');
    void reload();
    return true;
  };

  const runNow = async (a: ReportAlert) => {
    if (await post(a, 'run', {}, t('reportAlert.action.runStarted'))) {
      // The evaluation runs in the background: reload a few times so the result shows in the row.
      [2500, 7000, 15000].forEach((ms) => setTimeout(() => void reload(), ms));
    }
  };

  const remove = async (a: ReportAlert) => {
    // The dialog stays open with a busy confirm button until the server answers; then the row leaves the list at once (no wait for the next refetch).
    await confirm({
      title: t('reportAlert.confirmDelete.title', { name: a.name }), body: t('reportAlert.confirmDelete.body'), confirmLabel: t('reportAlert.confirmDelete.yes'),
      run: async () => {
        const r = await apiCall('DELETE', `${BASE}/${a.id}`);
        if (!r.ok) return toast(r.error, 'error');
        setData((d) => (d ? { ...d, alerts: d.alerts.filter((x) => x.id !== a.id) } : d));
        toast(t('reportAlert.confirmDelete.done', { name: a.name }), 'success');
        void reload(); // also aborts a poll that started before the delete, so a stale list cannot bring the row back
      },
    });
  };

  const alerts = data?.alerts;
  const mailOK = data?.mail_configured ?? true;
  const zone = data?.time_zone || 'Europe/Istanbul';
  const info = [t('reportAlert.intro'), t('reportAlert.introInfo'), t('reportAlert.snapshot.info'), t('reportAlert.listZoneNote', { zone }), !canEdit ? t(canTry ? 'reportAlert.readOnlyTry' : 'reportAlert.readOnly') : ''].filter(Boolean).join(' ');

  const columns: Column<ReportAlert>[] = [
    {
      key: 'name',
      header: t('reportAlert.col.name'),
      className: 'min-w-[160px]',
      render: (a) => (
        <div className="min-w-0 space-y-1">
          <div className="font-medium">{a.name}</div>
          <div className="truncate text-xs text-muted">{label(a.report_name, a.report_name_en)}</div>
          {((a.snapshot_state && !['same', 'builtin', 'unknown'].includes(a.snapshot_state)) || (a.open_alerts || 0) > 0) && (
            <div className="flex w-0 min-w-full flex-wrap gap-1" /* w-0 min-w-full: badges take the width the name column has and shorten themselves (title shows the whole text); they never widen the table */>
              {a.snapshot_state && !['same', 'builtin', 'unknown'].includes(a.snapshot_state) && (
                <StatusBadge tone="warn" label={t(`reportAlert.snapshot.${a.snapshot_state}`)} title={t(`reportAlert.snapshot.${a.snapshot_state}`)} />
              )}
              {(a.open_alerts || 0) > 0 && (
                <Link href="/assurance/alerts?tab=alerts" title={t('reportAlert.action.alerts')} className="rounded-full hover:opacity-80" data-testid={`report-alert-open-alerts-${a.id}`}>
                  <StatusBadge tone="danger" icon={BellRing} label={t('reportAlert.openAlerts', { n: a.open_alerts || 0 })} />
                </Link>
              )}
            </div>
          )}
        </div>
      ),
    },
    { key: 'severity', header: t('assurance.alerts.colSeverity'), render: (a) => <StatusBadge status={a.severity} label={t(`assurance.severity.${a.severity}`)} /> },
    {
      key: 'condition',
      header: t('reportAlert.col.condition'),
      render: (a) => (
        <div className="min-w-[110px]">
          <div>{text.cond(a.condition)}</div>
          <div className="text-xs text-muted">{text.window(a.window)}</div>
        </div>
      ),
    },
    {
      key: 'schedule',
      header: t('reportAlert.col.schedule'),
      render: (a) => (
        <div className="min-w-[100px]">
          <div>{text.schedule(a.schedule)}</div>
          {a.schedule.kind !== 'interval' && a.time_zone && <div className="text-xs text-muted" data-testid="report-alert-zone-cell">{a.time_zone}</div>}
        </div>
      ),
    },
    {
      key: 'last',
      header: t('reportAlert.col.lastRun'),
      render: (a) => (
        <div className="flex min-w-[120px] flex-col items-start gap-0.5" data-testid="report-alert-last">
          {a.running ? (
            <StatusBadge status="running" label={t('reportAlert.running')} />
          ) : a.last_run_at ? (
            <>
              <span className="flex flex-wrap items-center gap-1.5">
                {a.last_state && <StatusBadge status={a.last_state} label={t(`reportAlert.state.${a.last_state}`)} />}
                <span className="text-xs text-muted" title={fmtTime(a.last_run_at)}>{fmtRelative(a.last_run_at)}</span>
              </span>
              {a.last_status === 'ok' && (
                <span className="text-xs text-muted">
                  {text.rows(a.last_count ?? 0, a.last_count_exact ?? true)}
                  {a.last_value !== undefined && a.last_value !== null && <>, {t('reportAlert.dialog.testValue', { v: text.num(a.last_value) })}</>}
                </span>
              )}
              {a.last_status === 'failed' && a.last_error && (
                <span className="line-clamp-2 max-w-[200px] text-xs text-danger" role="alert" title={a.last_error}>
                  {(a.consecutive_failures || 0) >= (a.fail_threshold || 3) ? `${t('reportAlert.err.failing', { n: a.consecutive_failures || 0 })} ` : ''}
                  {a.last_error}
                </span>
              )}
            </>
          ) : (
            <StatusBadge tone="neutral" dot={false} label={t('reportAlert.never')} />
          )}
        </div>
      ),
    },
    {
      key: 'next',
      header: t('reportAlert.col.nextRun'),
      render: (a) =>
        !a.enabled ? (
          <StatusBadge status="paused" label={t('reportAlert.paused')} />
        ) : (
          <div className="flex min-w-[100px] flex-col items-start gap-0.5">
            <span title={a.time_zone || undefined}>{a.next_run_at ? fmtTime(a.next_run_at) : '—'}</span>
            {snoozed(a) && <StatusBadge status="snoozed" label={t('reportAlert.snoozedUntil', { time: fmtTime(a.snooze_until) })} />}
          </div>
        ),
    },
  ];

  return (
    <div className={FIT_COL} data-testid="report-alerts-tab">
      {data && !mailOK && alerts && alerts.some((a) => (a.mail_recipient_count || 0) > 0) && (
        <p className="shrink-0 text-xs text-warning" role="status">
          {t('reportAlert.mailMissing')} <Link href="/settings?tab=notify" className="underline">{t('reportAlert.mailMissingLink')}</Link>
        </p>
      )}
      <FitPanel
        title={t('reportAlert.tab')}
        info={info}
        actions={alerts && alerts.length > 0 ? <BtnLink href="/reports" title={t('reportAlert.newButton')}>{t('reportAlert.newButton')}</BtnLink> : undefined}
        bodyClassName="p-0"
        testId="report-alerts-table"
      >
        {loading && !data ? (
          <SkeletonTable rows={4} cols={6} className="border-0" />
        ) : error && !data ? (
          <ErrorBox error={error || t('reportAlert.loadError')} onRetry={reload} />
        ) : !alerts || alerts.length === 0 ? (
          <div data-testid="report-alerts-empty">
            <EmptyState icon={BellRing} title={t('reportAlert.empty')} action={<BtnLink href="/reports" variant="primary">{t('reportAlert.emptyAction')}</BtnLink>} />
          </div>
        ) : (
          <DataTable
            stickyHeader
            columns={columns}
            rows={alerts}
            rowKey={(a) => a.id}
            rowTestId="report-alerts-row"
            onRowClick={canEdit || canTry ? (a) => setEditing(a) : undefined}
            rowLabel={(a) => a.name}
            rowActions={(a) => (
              <RowActions
                testId={`report-alert-${a.id}`}
                menuLabel={t('reportAlert.action.more')}
                toggle={{ checked: a.enabled, onChange: (v) => void post(a, 'enabled', { enabled: v }), label: t(a.enabled ? 'reportAlert.action.pause' : 'reportAlert.action.resume'), disabled: !canEdit, testId: `report-alert-enabled-${a.id}` }}
                items={[
                  { id: `report-alert-run-${a.id}`, label: t('reportAlert.action.run'), icon: Play, onSelect: () => void runNow(a), disabled: a.running, hidden: !canEdit },
                  { id: `report-alert-edit-${a.id}`, label: t('reportAlert.action.edit'), icon: Pencil, onSelect: () => setEditing(a), hidden: !canEdit },
                  { id: `report-alert-try-${a.id}`, label: t('reportAlert.action.try'), icon: FlaskConical, onSelect: () => setEditing(a), hidden: !(!canEdit && canTry) },
                  { id: `report-alert-history-${a.id}`, label: t('reportAlert.action.history'), icon: History, onSelect: () => setHistory(a) },
                  { id: `report-alert-report-${a.id}`, label: t('reportAlert.detail.open'), icon: Eye, href: `/reports?${new URLSearchParams({ tab: 'catalog', open: a.report_name }).toString()}` },
                  { id: `report-alert-refresh-${a.id}`, label: t('reportAlert.snapshot.refresh'), icon: RefreshCw, onSelect: () => void post(a, 'refresh-snapshot', {}, t('reportAlert.snapshot.refreshed')), hidden: !canEdit || !a.snapshot_state || a.snapshot_state === 'builtin' },
                  { id: `report-alert-snooze-${a.id}`, label: t(snoozed(a) ? 'reportAlert.action.unsnooze' : 'reportAlert.action.snooze'), icon: Pause, onSelect: () => void post(a, 'snooze', { hours: snoozed(a) ? 0 : 6 }), hidden: !canEdit },
                  { id: `report-alert-delete-${a.id}`, label: t('reportAlert.action.delete'), icon: Trash2, onSelect: () => void remove(a), danger: true, hidden: !canEdit },
                ]}
              />
            )}
          />
        )}
      </FitPanel>
      {confirmDialog}
      <ReportAlertDialog
        open={!!editing}
        onClose={() => setEditing(null)}
        existing={editing}
        tryOnly={!canEdit}
        zone={zone}
        mailOK={mailOK}
        reportLabel={editing ? label(editing.report_name, editing.report_name_en) : undefined}
        onSaved={() => {
          setEditing(null);
          void reload();
        }}
      />
      {history && <HistoryModal alert={history} onClose={() => setHistory(null)} />}
    </div>
  );
}

function HistoryModal({ alert, onClose }: { alert: ReportAlert; onClose: () => void }) {
  const { t } = useI18n();
  const text = useReportAlertText();
  const { data, loading } = useApi<{ runs: ReportAlertRun[] }>(`${BASE}/${alert.id}`);
  const columns: Column<ReportAlertRun>[] = [
    { key: 'time', header: t('reportAlert.history.time'), className: 'whitespace-nowrap', render: (r) => fmtTime(r.started_at) },
    { key: 'window', header: t('reportAlert.history.window'), render: (r) => (r.window_from && r.window_to ? `${fmtTime(r.window_from)} – ${fmtTime(r.window_to)}` : '—') },
    { key: 'rows', header: t('reportAlert.history.rows'), render: (r) => (r.status === 'ok' ? text.rows(r.row_count, r.count_exact) : '—') },
    {
      key: 'value',
      header: t('reportAlert.history.value'),
      render: (r) =>
        r.status !== 'ok' ? '—' : r.value !== undefined && r.value !== null ? text.num(r.value) : r.groups_met ? t('reportAlert.dialog.testGroups', { n: r.groups_met }) : r.note === 'no_baseline' ? t('reportAlert.note.no_baseline') : '—',
    },
    {
      key: 'state',
      header: t('reportAlert.history.result'),
      render: (r) => (
        <div className="flex flex-col items-start gap-0.5">
          <span className="flex items-center gap-1.5">
            <StatusBadge status={r.state || 'clear'} label={t(`reportAlert.state.${r.state || 'clear'}`)} />
            {r.alert_ref ? (
              <Link href={`/assurance/alerts?tab=alerts&alert=${r.alert_ref}`} className="text-xs text-primary hover:underline">#{r.alert_ref}</Link>
            ) : null}
          </span>
          {r.error && <span className="line-clamp-2 text-xs text-danger" title={r.error}>{r.error}</span>}
        </div>
      ),
    },
    { key: 'trigger', header: t('reportAlert.history.trigger'), render: (r) => (r.trigger === 'manual' ? `${t('reportAlert.history.manual')} (${r.triggered_by})` : t('reportAlert.history.schedule')) },
  ];
  return (
    <Modal open onClose={onClose} wide title={t('reportAlert.history.title', { name: alert.name })} footer={<Btn onClick={onClose}>{t('assurance.common.close')}</Btn>}>
      {loading && !data ? (
        <SkeletonTable rows={4} cols={5} className="border-0" />
      ) : (
        <DataTable dense columns={columns} rows={data?.runs ?? []} rowKey={(r) => r.id} emptyTitle={t('reportAlert.history.empty')} />
      )}
    </Modal>
  );
}
