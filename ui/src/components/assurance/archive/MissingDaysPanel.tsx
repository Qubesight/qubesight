// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Immutable archive -> "Restore missing days": days that exist in the archive but are missing (fully or partly) in the hot ClickHouse table. The admin
// selects days (or all), the dialog shows the disk before/after estimate and the retention rule, and a persistent job loads them from the archive
// (digest checked, duplicate-safe, resumable, cancellable). Auditors read the list and the job; only admins start and stop.

import React, { useEffect, useMemo, useState } from 'react';
import { DatabaseBackup } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useToast } from '@/components/ui/Toast';
import { Card, CardHeader } from '@/components/ui/Card';
import DataTable from '@/components/ui/DataTable';
import InfoHint from '@/components/ui/InfoHint';
import MetaList from '@/components/ui/MetaList';
import Notice from '@/components/ui/Notice';
import StatusBadge, { type BadgeTone } from '@/components/ui/StatusBadge';
import { Btn, ErrorBox, Modal, apiCallRaw, fmtBytes, fmtNum, fmtTime, useApi } from '../shared';
import { fmtPct } from '@/lib/format';
import { COLD_BASE, type ColdMissingDay, type ColdMissingPlan, type ColdRestoreJob, type ColdRestorePreflight } from './types';

const DAY_TONE: Record<string, BadgeTone> = { pending: 'neutral', running: 'running', done: 'ok', unproven: 'warn', failed: 'danger', skipped: 'neutral' };

const pct = (n: number) => fmtPct(n);

export default function MissingDaysPanel({ canRestore, onChanged }: { canRestore: boolean; onChanged: () => void }) {
  const { t, locale } = useI18n();
  const toast = useToast();
  const plan = useApi<ColdMissingPlan>(`${COLD_BASE}/missing-days`, 120000);
  const job = useApi<ColdRestoreJob>(`${COLD_BASE}/restore-missing/job`, 0);
  const [sel, setSel] = useState<Set<string>>(new Set());
  const [dialog, setDialog] = useState(false);
  const [pre, setPre] = useState<ColdRestorePreflight | null>(null);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');

  const running = job.data?.state === 'running';
  // Poll the job while it runs; when it ends, refresh the plan and the page.
  useEffect(() => {
    if (!running) return;
    const id = setInterval(() => void job.reload(), 2000);
    return () => clearInterval(id);
  }, [running]); // eslint-disable-line react-hooks/exhaustive-deps
  const [wasRunning, setWasRunning] = useState(false);
  useEffect(() => {
    if (running) setWasRunning(true);
    else if (wasRunning) {
      setWasRunning(false);
      void plan.reload();
      onChanged();
    }
  }, [running]); // eslint-disable-line react-hooks/exhaustive-deps

  const days = useMemo(() => plan.data?.days ?? [], [plan.data]);
  const offered = useMemo(() => days.filter((d) => d.offer), [days]);
  const archiveOnly = useMemo(() => days.filter((d) => d.state === 'archive_only'), [days]);
  const shown = useMemo(() => days.filter((d) => d.state !== 'archive_only'), [days]);
  const tr = (a?: string, en?: string) => (locale === 'en' && en) || a || '';

  const allSelected = offered.length > 0 && offered.every((d) => sel.has(d.day));
  const toggleAll = () => setSel(allSelected ? new Set() : new Set(offered.map((d) => d.day)));
  const toggleRow = (d: ColdMissingDay) => {
    const n = new Set(sel);
    if (n.has(d.day)) n.delete(d.day);
    else n.add(d.day);
    setSel(n);
  };

  const openDialog = async () => {
    setErr('');
    setPre(null);
    setDialog(true);
    const r = await apiCallRaw('POST', `${COLD_BASE}/restore-missing/preflight`, { days: [...sel] });
    if (!r.ok) {
      setErr(tr(r.json?.error, r.json?.error_en) || `HTTP ${r.status}`);
      return;
    }
    setPre(r.json as ColdRestorePreflight);
  };
  const start = async () => {
    setBusy(true);
    setErr('');
    const r = await apiCallRaw('POST', `${COLD_BASE}/restore-missing`, { days: [...sel] });
    setBusy(false);
    if (!r.ok) {
      setErr(tr(r.json?.error, r.json?.error_en) || `HTTP ${r.status}`);
      return;
    }
    toast(t('assurance.coldtier.restore.started'), 'success');
    setDialog(false);
    setSel(new Set());
    void job.reload();
    void plan.reload();
  };
  const cancel = async () => {
    const r = await apiCallRaw('POST', `${COLD_BASE}/restore-missing/job/cancel`, {});
    if (!r.ok) toast(tr(r.json?.error, r.json?.error_en) || `HTTP ${r.status}`, 'error');
    else toast(t('assurance.coldtier.restore.cancelling'), 'info');
    void job.reload();
  };

  if (plan.loading && !plan.data) return null;
  if (plan.error && !plan.data) return <ErrorBox error={plan.error} onRetry={plan.reload} />;
  const p = plan.data;
  if (!p) return null;
  const j = job.data;
  const showJob = !!j && j.state !== 'idle';
  const archiveOnlyNotice = archiveOnly.length > 0 && (
    <Notice tone="info" size="xs" testId="coldtier-missing-archive-only">
      {t('assurance.coldtier.restore.archiveOnly', { days: archiveOnly.slice(0, 5).map((d) => d.day).join(', ') + (archiveOnly.length > 5 ? ` +${fmtNum(archiveOnly.length - 5)}` : '') })}
      <InfoHint text={tr(archiveOnly[0].why, archiveOnly[0].why_en)} />
    </Notice>
  );
  if (shown.length === 0 && !showJob) {
    return (
      <Card testId="coldtier-missing">
        <CardHeader title={t('assurance.coldtier.restore.title')} info={t('assurance.coldtier.restore.info')} />
        <div className="space-y-3 p-4">
          <Notice tone="ok" testId="coldtier-missing-none">{t('assurance.coldtier.restore.none')}</Notice>
          {archiveOnlyNotice}
        </div>
      </Card>
    );
  }

  const done = j ? j.days.filter((d) => d.state === 'done' || d.state === 'unproven').length : 0;
  return (
    <Card testId="coldtier-missing">
      <CardHeader
        title={t('assurance.coldtier.restore.title')}
        info={t('assurance.coldtier.restore.info')}
        actions={
          canRestore && offered.length > 0 && !running ? (
            <Btn variant="primary" disabled={sel.size === 0 || !p.archive_ready} onClick={() => void openDialog()} testId="coldtier-missing-load">
              <DatabaseBackup className="h-3.5 w-3.5" aria-hidden="true" /> {t('assurance.coldtier.restore.load', { n: fmtNum(sel.size) })}
            </Btn>
          ) : undefined
        }
      />
      <div className="space-y-3 p-4">
        {!p.archive_ready && (
          <Notice tone="warn" testId="coldtier-missing-gate">{t('assurance.coldtier.restore.gateDown')}</Notice>
        )}
        {showJob && j && (
          <div className="space-y-2 rounded-md border border-border p-3" data-testid="coldtier-restore-job" data-state={j.state}>
            <div className="flex flex-wrap items-center gap-2">
              <StatusBadge tone={j.state === 'running' ? 'running' : j.state === 'done' ? 'ok' : j.state === 'cancelled' ? 'neutral' : 'danger'} label={t(`assurance.coldtier.restore.job.${j.state}`)} />
              <span className="text-xs text-muted">{t('assurance.coldtier.restore.job.by', { u: j.started_by, at: fmtTime(j.started_at) })}</span>
              {running && canRestore && (
                <Btn size="sm" variant="secondary" disabled={j.cancel_requested} onClick={() => void cancel()} testId="coldtier-restore-cancel">
                  {t('assurance.coldtier.restore.stop')}
                </Btn>
              )}
            </div>
            <div className="h-1.5 w-full overflow-hidden rounded bg-border" role="progressbar" aria-valuemin={0} aria-valuemax={j.days.length} aria-valuenow={done}>
              <div className="h-full bg-primary transition-all" style={{ width: `${j.days.length ? (100 * done) / j.days.length : 0}%` }} />
            </div>
            <p className="text-xs text-muted">
              {t('assurance.coldtier.restore.job.progress', { done: fmtNum(done), total: fmtNum(j.days.length), rows: fmtNum(j.rows_loaded) })}
            </p>
            {j.error && <Notice tone="danger" size="xs" role="alert" testId="coldtier-restore-error">{tr(j.error, j.error_en)}</Notice>}
            <ul className="space-y-0.5 text-xs">
              {j.days.map((d) => (
                <li key={d.day} className="flex flex-wrap items-center gap-x-2" data-testid="coldtier-restore-day">
                  <span className="font-mono">{d.day}</span>
                  <StatusBadge tone={DAY_TONE[d.state] ?? 'neutral'} label={t(`assurance.coldtier.restore.day.${d.state}`)} />
                  <span className="text-muted">{fmtNum(d.rows_loaded)} / {fmtNum(d.rows_expected)}</span>
                  {d.error && <span className="text-danger">{tr(d.error, d.error_en)}</span>}
                </li>
              ))}
            </ul>
          </div>
        )}
        {shown.length > 0 && (
          <DataTable<ColdMissingDay>
            testId="coldtier-missing-table"
            dense
            rows={shown}
            rowKey={(d) => d.day}
            selectable={canRestore && !running ? { isSelected: (d) => sel.has(d.day), onToggleRow: toggleRow, allSelected, onToggleAll: toggleAll, isDisabled: (d) => !d.offer } : undefined}
            columns={[
              { key: 'day', header: t('assurance.coldtier.restore.colDay'), render: (d) => <span className="font-mono">{d.day}</span> },
              { key: 'state', header: t('assurance.coldtier.restore.colState'), render: (d) => <StatusBadge tone={d.state === 'missing' ? 'danger' : 'warn'} label={t(`assurance.coldtier.restore.state.${d.state}`)} /> },
              { key: 'archive', header: t('assurance.coldtier.restore.colArchive'), className: 'text-right', render: (d) => fmtNum(d.archive_rows) },
              { key: 'table', header: t('assurance.coldtier.restore.colTable'), className: 'text-right', render: (d) => fmtNum(d.table_rows) },
              { key: 'missing', header: t('assurance.coldtier.restore.colMissing'), className: 'text-right', render: (d) => fmtNum(d.missing_rows) },
              { key: 'disk', header: t('assurance.coldtier.restore.colDisk'), className: 'text-right', render: (d) => fmtBytes(d.need_bytes) },
              { key: 'note', header: '', render: (d) => (d.why ? <span className="block max-w-[320px] text-xs text-muted">{tr(d.why, d.why_en)}</span> : null) },
            ]}
          />
        )}
        {archiveOnlyNotice}
        <p className="text-xs text-muted" data-testid="coldtier-missing-rule">{tr(p.rule, p.rule_en)}</p>
      </div>
      <Modal
        open={dialog}
        onClose={() => setDialog(false)}
        title={t('assurance.coldtier.restore.dialog.title', { n: fmtNum(sel.size) })}
        footer={
          <>
            <Btn variant="ghost" onClick={() => setDialog(false)} testId="coldtier-restore-dialog-cancel">{t('assurance.common.cancel')}</Btn>
            <Btn variant="primary" loading={busy} disabled={!pre || !pre.disk || pre.refuse} onClick={() => void start()} testId="coldtier-restore-confirm">
              {t('assurance.coldtier.restore.dialog.confirm')}
            </Btn>
          </>
        }
      >
        <div className="space-y-3 text-sm" data-testid="coldtier-restore-dialog">
          {err && <ErrorBox error={err} />}
          {!pre && !err && <p className="text-muted">{t('assurance.coldtier.restore.dialog.checking')}</p>}
          {pre && (
            <>
              <MetaList
                items={[
                  { label: t('assurance.coldtier.restore.dialog.days'), value: fmtNum(pre.days ?? 0) },
                  { label: t('assurance.coldtier.restore.dialog.rows'), value: fmtNum(pre.rows ?? 0) },
                  { label: t('assurance.coldtier.restore.dialog.need'), value: fmtBytes(pre.need_bytes ?? 0) },
                  {
                    label: t('assurance.coldtier.restore.dialog.disk'),
                    value: pre.disk?.known ? `${pct(pre.disk.before_percent)} → ${pct(pre.disk.after_percent)} (${t('assurance.coldtier.restore.dialog.limit', { p: pre.disk.limit_percent })})` : t('assurance.coldtier.restore.dialog.diskUnknown'),
                  },
                ]}
              />
              {pre.refuse && <Notice tone="danger" role="alert" testId="coldtier-restore-refused">{tr(pre.refuse_why, pre.refuse_why_en)}</Notice>}
              <Notice tone="info" size="xs" testId="coldtier-restore-rule">{tr(pre.rule, pre.rule_en)}</Notice>
            </>
          )}
        </div>
      </Modal>
    </Card>
  );
}
