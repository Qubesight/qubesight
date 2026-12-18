// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useState } from 'react';
import Link from 'next/link';
import { DatabaseBackup, FlaskConical, LoaderCircle, ShieldCheck } from 'lucide-react';
import { hubTabVisible } from '@/lib/nav';
import { useAccess } from '@/components/shell/useAccess';
import { useI18n } from '@/i18n';
import { useToast } from '@/components/ui/Toast';
import { Btn, CodeBlock, ErrorBox, Modal, Panel, apiCallRaw, fmtBytes, fmtNum, fmtRelative, fmtTime, useApi, useLoc } from '../shared';
import { SkeletonCards, SkeletonPanel, SkeletonText } from '@/components/ui/Skeleton';
import InfoHint from '@/components/ui/InfoHint';
import { Card, CardHeader } from '@/components/ui/Card';
import DataTable from '@/components/ui/DataTable';
import { Kpi, KpiRow } from '@/components/ui/Kpi';
import MetaList from '@/components/ui/MetaList';
import Notice, { worstTone } from '@/components/ui/Notice';
import RowActions from '@/components/ui/RowActions';
import StatusBadge, { statusTone, type BadgeTone } from '@/components/ui/StatusBadge';
import { fmtDuration } from '@/lib/format';
import { valueLabel } from '@/lib/values';
import { failureLines, progressLine, readProgress } from './backupProgress';
import type { BackupColdView, BackupOffsiteLogs, BackupOverview, BackupRun, KindView } from './types';
import { BackupNowButton, BackupNowLine, useBackupNow } from './BackupNow';
import ChecksPanel, { type ChecksView } from './ChecksPanel';

type T = (k: string, v?: Record<string, string | number>) => string;

/** Result of a restore drill (POST /backup/drill). */
interface DrillResult {
  ok: boolean;
  tables?: number;
  rows?: number;
  duration_seconds?: number;
  measured_rpo_minutes?: number;
  problems?: string[];
}

/** Table count of a run: older whole-database ClickHouse runs did not record it (0), so they read "whole database" instead of "0 tables". */
function tablesText(r: BackupRun, t: T): string {
  if (r.kind === 'clickhouse' && r.detail?.scope === 'database' && !r.tables) return t('assurance.continuity.tablesAll');
  return fmtNum(r.tables);
}

/** YYYYMMDD -> YYYY-MM-DD. */
const dayLabel = (d?: string) => (d && d.length === 8 ? `${d.slice(0, 4)}-${d.slice(4, 6)}-${d.slice(6)}` : d || '—');

const STATUS_TONE: Record<BackupOverview['status'], BadgeTone> = { healthy: 'ok', attention: 'warn', failing: 'danger' };

/** Activity logs: a continuous copy written to the locked store every 10 minutes (a separate tier from the nightly backup). The details
 *  live on the immutable archive tab; here only its state and a link, so the same numbers are not shown twice. */
function ColdCard({ v }: { v: BackupColdView | null | undefined }) {
  const { t } = useI18n();
  const access = useAccess();
  const canConfigure = hubTabVisible('data', 'retention', access);
  const off = !v || !v.enabled;
  const bad = !off && (v.violations > 0 || !v.reachable || !!v.last_error || v.lag_seconds > 3600 || v.tampered > 0);
  const state = off ? 'Off' : bad ? 'Bad' : 'Ok';
  return (
    <Card testId="backup-cold-line" className="flex min-w-0 flex-col">
      <CardHeader title={t('assurance.continuity.coldTitle')} />
      <div className="flex flex-1 flex-col gap-2 px-4 py-3">
        <StatusBadge tone={off || bad ? 'warn' : 'ok'} label={t(`assurance.continuity.coldState${state}`)} className="self-start" />
        <p className="text-xs text-muted">{t(`assurance.continuity.cold${state}`)}</p>
        <div className="mt-auto">
          {off ? (
            canConfigure && <Link href="/data?tab=retention&sub=cold" className="text-sm font-medium text-primary hover:underline">{t('assurance.continuity.coldOffLink')} →</Link>
          ) : (
            <Link href="/assurance/audit?tab=archive" className="text-sm font-medium text-primary hover:underline">{t('assurance.continuity.coldOpen')}</Link>
          )}
        </div>
      </div>
    </Card>
  );
}

/** Backup location is SFTP: encrypted daily copies of the activity logs (from the locked store or from ClickHouse). */
function OffsiteCard({ v, canAct, onRun, busy, locked }: { v: BackupOffsiteLogs; canAct: boolean; onRun: () => void; busy: boolean; locked: boolean }) {
  const { t, locale } = useI18n();
  const bad = !!v.error;
  const state = bad
    ? <StatusBadge tone="danger" label={t('assurance.continuity.offsiteFailing')} />
    : v.pending > 0
      ? <StatusBadge tone="warn" label={t('assurance.continuity.offsitePending', { n: fmtNum(v.pending) })} />
      : v.last_run_at
        ? <StatusBadge tone="ok" label={t('assurance.continuity.offsiteCurrent')} />
        : <StatusBadge tone="info" label={t('assurance.continuity.offsiteWaiting')} />;
  return (
    <Card testId="offsite-logs-card" className="flex min-w-0 flex-col">
      <CardHeader
        title={t('assurance.continuity.offsiteTitle')}
        info={v.source === 'clickhouse' ? t('assurance.continuity.offsiteHintCH') : t('assurance.continuity.offsiteHintCold')}
        actions={canAct ? <Btn size="sm" onClick={onRun} loading={busy} disabled={locked} title={locked ? t('assurance.continuity.backupNow.busyDisabled') : undefined} testId="offsite-logs-run">{t('assurance.continuity.offsiteRun')}</Btn> : undefined}
      />
      <div className="space-y-2.5 px-4 py-3">
        <div className="flex flex-wrap gap-1.5">
          {state}
          <StatusBadge tone="warn" label={t('assurance.continuity.offsiteNoLock')} />
        </div>
        <MetaList
          items={[
            { label: t('assurance.continuity.offsiteDays'), value: <span className="tabular-nums">{fmtNum(v.days)}</span> },
            { label: t('assurance.continuity.offsiteSize'), value: <span className="tabular-nums">{fmtBytes(v.bytes)}</span> },
            { label: t('assurance.continuity.offsiteFilesLabel'), value: <span className="tabular-nums">{fmtNum(v.files)}</span> },
            { label: t('assurance.continuity.offsiteRowsLabel'), value: <span className="tabular-nums">{fmtNum(v.rows)}</span> },
            { label: t('assurance.continuity.offsiteRange'), value: v.days > 0 ? `${dayLabel(v.first_day)} – ${dayLabel(v.last_day)}` : t('assurance.continuity.offsiteNone') },
            { label: t('assurance.continuity.offsiteLastRunLabel'), value: v.last_run_at ? fmtTime(v.last_run_at) : '—' },
          ]}
        />
        <MetaList items={[{ label: t('assurance.continuity.offsiteWhereLabel'), value: <span className="break-all whitespace-normal">{v.dest}</span> }]} />
        {bad && <Notice tone="danger" size="xs" role="alert" className="break-words">{locale === 'en' && v.error_en ? v.error_en : v.error}</Notice>}
      </div>
    </Card>
  );
}

function KindCard({ title, hint, v, testId }: { title: string; hint: string; v: KindView; testId: string }) {
  const { t, locale } = useI18n();
  const last = v.last_success;
  return (
    <Card testId={testId} className="flex min-w-0 flex-col">
      <CardHeader title={title} info={hint} />
      <div className="space-y-2.5 px-4 py-3">
        <MetaList
          items={[
            { label: t('assurance.continuity.lastSuccess'), value: last ? fmtRelative(last.finished_at) : t('assurance.continuity.neverBackedUp'), title: last ? fmtTime(last.finished_at) : undefined },
            { label: t('assurance.continuity.lastRun'), value: v.last ? <StatusBadge status={v.last.status} label={t(`assurance.continuity.runStatus.${v.last.status}`)} /> : '—' },
          ]}
        />
        <div className="flex flex-wrap gap-1.5">
          <StatusBadge tone={v.rpo_ok ? 'ok' : 'danger'} label={v.rpo_ok ? t('assurance.continuity.rpoOk') : t('assurance.continuity.rpoBreach')} />
          <StatusBadge tone={v.verified ? 'ok' : 'warn'} label={v.verified ? t('assurance.continuity.verifiedYes') : t('assurance.continuity.verifiedNo')} />
          <StatusBadge tone={v.offsite ? 'ok' : 'warn'} label={v.offsite ? t('assurance.continuity.offsiteYes') : t('assurance.continuity.offsiteNo')} />
        </div>
        {v.last?.status === 'failed' && v.last.error && <Notice tone="danger" size="xs" className="break-words">{locale === 'en' && v.last.error_en ? v.last.error_en : v.last.error}</Notice>}
      </div>
    </Card>
  );
}

/** The verification summary in the UI language: the server adds "<key>_en" next to its Turkish "problem" and "method" texts. */
export function verifySummaryText(sum: Record<string, unknown>, locale: string): Record<string, unknown> {
  const out: Record<string, unknown> = {};
  for (const [k, v] of Object.entries(sum)) {
    if (k.endsWith('_en') && typeof sum[k.slice(0, -3)] === 'string') continue;
    const en = sum[`${k}_en`];
    out[k] = locale === 'en' && typeof en === 'string' && en ? en : v;
  }
  return out;
}

export default function BackupTab({ canAct }: { canAct: boolean }) {
  const { t, locale } = useI18n();
  const loc = useLoc();
  const toast = useToast();
  const { data, error, reload } = useApi<BackupOverview>('/api/v1/assurance/backup/overview', 30000);
  const [busy, setBusy] = useState('');
  const [sel, setSel] = useState<BackupRun | null>(null);
  const [drillRes, setDrillRes] = useState<DrillResult | null>(null);
  const [confirmNow, setConfirmNow] = useState(false);
  const [failedOnly, setFailedOnly] = useState(false);
  const [checksView, setChecksView] = useState<ChecksView | null>(null);
  // "Back up now" runs on the server; when its stage or result changes the history and the cards are refreshed.
  const now = useBackupNow(() => void reload());

  const runBackup = async (kind: 'postgres' | 'clickhouse') => {
    setBusy(`run-${kind}`);
    const r = await apiCallRaw('POST', '/api/v1/assurance/backup/run', { kind });
    setBusy('');
    if (!r.ok && !r.json?.id) toast(r.json?.detail || r.json?.error || `HTTP ${r.status}`, 'error');
    else toast(r.ok ? t('assurance.continuity.backupDone') : t('assurance.continuity.backupFailed', { e: (locale === 'en' && r.json?.error_en) || r.json?.error || '' }), r.ok ? 'success' : 'error');
    void reload();
  };
  const verify = async (id: number) => {
    setBusy(`verify-${id}`);
    const r = await apiCallRaw('POST', `/api/v1/assurance/backup/runs/${id}/verify`);
    setBusy('');
    if (!r.ok) toast(r.json?.detail || r.json?.error || `HTTP ${r.status}`, 'error');
    else if (r.status === 202) toast(t('assurance.continuity.fullVerifyStarted', { n: String(r.json?.tables ?? '') }), 'success');
    else toast(r.json?.ok ? t('assurance.continuity.verifyOk') : t('assurance.continuity.verifyFailed', { e: (r.json?.report?.problems || [r.json?.error]).filter(Boolean).join('; ') }), r.json?.ok ? 'success' : 'error');
    void reload();
  };
  const runOffsite = async () => {
    setBusy('offsite');
    const r = await apiCallRaw('POST', '/api/v1/assurance/backup/offsite-logs/run');
    setBusy('');
    if (!r.ok) toast(r.json?.error || r.json?.detail || `HTTP ${r.status}`, 'error');
    else toast(r.json?.pending > 0 ? t('assurance.continuity.offsiteRunPartial', { n: String(r.json.pending) }) : t('assurance.continuity.offsiteRunDone'), 'success');
    void reload();
  };
  const drill = async (id?: number) => {
    setBusy('drill');
    const r = await apiCallRaw('POST', '/api/v1/assurance/backup/drill', { run_id: id || 0 });
    setBusy('');
    if (!r.ok) toast(r.json?.detail || r.json?.error || `HTTP ${r.status}`, 'error');
    else {
      setDrillRes(r.json as DrillResult);
      toast(r.json?.ok ? t('assurance.continuity.drillOk') : t('assurance.continuity.drillFailed'), r.json?.ok ? 'success' : 'error');
    }
    void reload();
  };

  if (error && !data) return <ErrorBox error={error} onRetry={reload} />;
  if (!data) {
    // First load: the shape of the status header, the cards and the history table.
    return (
      <div className="space-y-4" data-testid="backup-skeleton">
        <div className="p-4 rounded-lg border border-border"><SkeletonText lines={2} /></div>
        <SkeletonCards count={3} className="xl:grid-cols-3" />
        <SkeletonPanel cards={0} rows={6} cols={7} />
      </div>
    );
  }
  const issues = (data.checks || []).filter((c) => c.status === 'fail' || c.status === 'warn');
  const runs = failedOnly ? data.runs.filter((r) => r.status === 'failed') : data.runs;
  // The open run is looked up again in the refreshed overview, so that a running backup's progress moves while its details are open.
  const live = sel ? data.runs.find((r) => r.id === sel.id) ?? sel : null;
  const fmt = { bytes: fmtBytes, num: fmtNum, dur: (n: number) => fmtDuration(n, locale) };
  const livePg = live && live.status === 'running' ? readProgress(live.detail) : null;
  const runProgress = livePg ? progressLine(livePg, t, fmt) : '';
  const runOutcome = live && live.status !== 'running' && live.status !== 'success' ? failureLines(live.detail, t, fmt) : [];
  const kindLabel = (k: string) => (k === 'postgres' || k === 'clickhouse' ? t(`assurance.continuity.runKind.${k}`) : k);
  // Wide and tall screens (fit:) do not scroll the page: header and cards on top, checks and history side by side fill the rest and
  // scroll inside their own cards.
  return (
    <div className="space-y-4 fit:flex-1 fit:min-h-0 fit:flex fit:flex-col fit:space-y-0 fit:gap-4" data-testid="backup-tab">
      <Card className="shrink-0 px-4 py-3" data-keep-visible>
        <div className="flex flex-wrap items-start justify-between gap-3">
          <div className="flex min-w-0 flex-1 flex-wrap items-center gap-x-6 gap-y-2">
            <span className="inline-flex items-center gap-2" data-testid="backup-status" data-state={data.status}>
              <DatabaseBackup className="h-4 w-4 text-muted" aria-hidden="true" />
              <StatusBadge size="md" tone={STATUS_TONE[data.status]} label={data.status === 'healthy' ? t('assurance.continuity.status.healthy') : t(`assurance.continuity.status.${data.status}`, { n: issues.length })} />
            </span>
            <MetaList
              items={[
                { label: t('assurance.continuity.scheduleLabel'), value: loc(data.schedule) },
                { label: t('assurance.continuity.nextDueLabel'), value: data.next_due ? <span className="tabular-nums">{fmtTime(data.next_due)}</span> : '—' },
                { label: t('assurance.continuity.settingsLabel'), value: <StatusBadge tone="warn" label={t('assurance.continuity.defaultsShort')} />, hint: t('assurance.continuity.defaultsInUse'), hidden: data.configured },
              ]}
            />
          </div>
          {canAct && (
            <div className="flex items-center gap-2">
              <Btn onClick={() => drill()} loading={busy === 'drill'} testId="backup-drill"><FlaskConical className="w-3.5 h-3.5" /> {t('assurance.continuity.runDrill')}</Btn>
              <BackupNowButton running={now.running} starting={now.starting} onStart={() => setConfirmNow(true)} />
              {(busy === 'run-postgres' || busy === 'run-clickhouse') && <LoaderCircle className="h-4 w-4 animate-spin text-muted" aria-label={t('assurance.continuity.backupNow.buttonRunning')} />}
              <RowActions
                testId="backup-advanced"
                menuLabel={t('assurance.continuity.backupNow.advanced')}
                items={(['postgres', 'clickhouse'] as const).map((kind) => ({
                  id: `run-${kind}`,
                  testId: `backup-run-${kind}`,
                  label: t(kind === 'postgres' ? 'assurance.continuity.runPg' : 'assurance.continuity.runCh'),
                  disabled: now.running || busy === `run-${kind}`,
                  title: now.running ? t('assurance.continuity.backupNow.busyDisabled') : t('assurance.continuity.backupNow.advancedHint'),
                  onSelect: () => void runBackup(kind),
                }))}
              />
            </div>
          )}
        </div>
        <div className="mt-3 border-t border-border pt-3">
          <BackupNowLine job={now.job} skew={now.skew} />
        </div>
      </Card>
      <div className={`grid shrink-0 grid-cols-1 gap-4 md:grid-cols-3 ${data.offsite_logs ? 'md:grid-cols-2 xl:grid-cols-4' : ''}`}>
        <KindCard testId="backup-kind-postgres" title={t('assurance.continuity.pgTitle')} hint={t('assurance.continuity.pgHint')} v={data.postgres} />
        <KindCard testId="backup-kind-clickhouse" title={t('assurance.continuity.chTitle')} hint={t('assurance.continuity.chHint')} v={data.clickhouse} />
        <ColdCard v={data.cold_tier} />
        {data.offsite_logs && <OffsiteCard v={data.offsite_logs} canAct={canAct} onRun={runOffsite} busy={busy === 'offsite'} locked={now.running} />}
      </div>
      {drillRes && (
        <Notice variant="strip" tone={worstTone([drillRes.ok ? 'ok' : 'danger'])} role="status" testId="backup-drill-result" className="shrink-0 max-h-48 overflow-y-auto custom-scrollbar" state={drillRes.ok ? 'ok' : 'failed'}>
          <div data-keep-visible className="space-y-2">
            <Notice tone={drillRes.ok ? 'ok' : 'danger'}>{drillRes.ok ? t('assurance.continuity.drillOk') : t('assurance.continuity.drillFailed')}</Notice>
            <MetaList
              items={[
                { label: t('assurance.continuity.statTables'), value: fmtNum(Number(drillRes.tables || 0)) },
                { label: t('assurance.continuity.statRows'), value: fmtNum(Number(drillRes.rows || 0)) },
                { label: t('assurance.continuity.chProgress.label'), value: <span className="tabular-nums" data-testid="backup-run-progress">{runProgress}</span>, hidden: !runProgress },
                { label: t('assurance.continuity.statDuration'), value: t('assurance.continuity.secs', { n: fmtNum(Math.round(Number(drillRes.duration_seconds || 0) * 10) / 10) }) },
                { label: t('assurance.continuity.statRpo'), value: t('assurance.continuity.minutes', { n: fmtNum(Math.round(Number(drillRes.measured_rpo_minutes || 0))) }) },
              ]}
            />
            {(drillRes.problems || []).length > 0 && <CodeBlock>{(drillRes.problems || []).join('\n')}</CodeBlock>}
          </div>
        </Notice>
      )}
      <div className="grid grid-cols-1 gap-4 xl:grid-cols-[minmax(0,1fr)_minmax(0,2fr)] fit:flex-1 fit:min-h-[320px]">
        <ChecksPanel
          items={data.checks}
          view={checksView ?? (issues.length > 0 ? 'attention' : 'all')}
          onView={setChecksView}
          testId="backup-checks"
          className="fit:flex fit:flex-col fit:min-h-0"
          bodyClassName="fit:flex-1 fit:min-h-0 fit:overflow-y-auto custom-scrollbar"
        />
        <Panel rule title={t('assurance.continuity.runsTitle')} className="fit:flex fit:flex-col fit:min-h-0" bodyClassName="p-0 fit:flex-1 fit:min-h-0 fit:flex fit:flex-col">
          <KpiRow className="m-3 shrink-0 grid-cols-3" testId="backup-runs-kpis">
            <Kpi compact label={t('assurance.continuity.success30')} value={fmtNum(data.success_30d)} />
            <Kpi compact label={t('assurance.continuity.failed30')} value={fmtNum(data.failed_30d)} tone={data.failed_30d > 0 ? 'danger' : 'default'} onClick={() => setFailedOnly((x) => !x)} active={failedOnly} testId="backup-runs-failed" hint={t('assurance.continuity.failedFilterHint')} />
            <Kpi compact label={t('assurance.continuity.localFiles')} value={fmtNum(data.local_files)} sub={fmtBytes(data.local_bytes)} />
          </KpiRow>
          <div className="fit:flex-1 fit:min-h-0 fit:overflow-y-auto custom-scrollbar">
            <DataTable<BackupRun>
              dense
              testId="backup-runs"
              rows={runs}
              rowKey={(r) => r.id}
              emptyTitle={t('assurance.common.noData')}
              onRowClick={setSel}
              rowLabel={(r) => t('assurance.continuity.runTitle', { n: r.id })}
              // Manual and scheduled runs never share a group: the group row shows the first row's trigger.
              groupBy={{ key: (r) => `${r.kind}:${r.trigger}:${r.status}` }}
              columns={[
                {
                  key: 'started_at',
                  header: t('assurance.audit.colTime'),
                  render: (r) => (
                    <span className="whitespace-nowrap tabular-nums" title={t('assurance.continuity.runTitle', { n: r.id })}>{fmtTime(r.started_at)}</span>
                  ),
                },
                {
                  key: 'kind',
                  header: t('assurance.alerts.colKind'),
                  render: (r) => (
                    <span className="block min-w-0">
                      <span className="block whitespace-nowrap">{kindLabel(r.kind)}</span>
                      <span className="block whitespace-nowrap text-xs text-muted">{valueLabel('trigger', r.trigger)}</span>
                    </span>
                  ),
                },
                { key: 'status', header: t('assurance.alerts.colStatus'), render: (r) => <StatusBadge status={r.status} label={t(`assurance.continuity.runStatus.${r.status}`)} /> },
                { key: 'size', header: t('assurance.continuity.size'), className: 'text-right tabular-nums whitespace-nowrap', headerClassName: 'text-right', render: (r) => fmtBytes(r.size_bytes) },
                {
                  key: 'verify',
                  header: <span className="inline-flex items-center gap-1">{t('assurance.continuity.verification')} <InfoHint text={t('assurance.continuity.fullVerifyHint')} /></span>,
                  render: (r) =>
                    r.verify_summary?.status === 'running' ? (
                      <span className="flex flex-col gap-0.5">
                        <StatusBadge tone="running" label={t('assurance.continuity.verifyRunning')} />
                        {(() => {
                          const vp = readProgress(r.verify_summary);
                          return vp ? <span className="text-xs text-muted tabular-nums break-words" data-testid="backup-verify-progress">{progressLine(vp, t, { bytes: fmtBytes, num: fmtNum, dur: (n: number) => fmtDuration(n, locale) })}</span> : null;
                        })()}
                      </span>
                    ) : r.verify_ok === null ? (
                      <span className="text-muted">—</span>
                    ) : (
                      <StatusBadge tone={r.verify_ok ? 'ok' : 'danger'} label={r.verify_ok ? t('assurance.common.ok') : t('assurance.common.failed')} />
                    ),
                },
              ]}
              rowActions={(r) => {
                const pgOk = canAct && r.kind === 'postgres' && r.status === 'success';
                // The local file is gone (removed by retention or taken on another node): verify and drill read that file.
                const gone = pgOk && r.local_present === false;
                const rowBusy = busy === `verify-${r.id}` || (busy === 'drill' && pgOk);
                return (
                  <span className="inline-flex items-center gap-1.5">
                    {gone && (
                      <span className="inline-flex items-center gap-1">
                        <StatusBadge tone="neutral" label={t('assurance.continuity.localMissingShort')} />
                        <InfoHint text={t('assurance.continuity.localMissing')} />
                      </span>
                    )}
                    {rowBusy && <LoaderCircle className="h-3.5 w-3.5 animate-spin text-muted" aria-hidden="true" />}
                    <RowActions
                      testId={`backup-run-${r.id}`}
                      menuLabel={t('assurance.continuity.runActions', { n: r.id })}
                      items={[
                        // Full verify loads the ClickHouse backup from S3 into a temporary database; an SFTP stream backup is read back when taken.
                        { id: 'full-verify', icon: ShieldCheck, label: t('assurance.continuity.fullVerify'), hidden: !(canAct && r.kind === 'clickhouse' && r.status === 'success' && r.destinations?.[0]?.type !== 'sftp'), disabled: r.verify_summary?.status === 'running' || rowBusy, onSelect: () => void verify(r.id) },
                        { id: 'verify', icon: ShieldCheck, label: t('assurance.continuity.verify'), hidden: !pgOk || gone, disabled: rowBusy, onSelect: () => void verify(r.id) },
                        { id: 'drill', icon: FlaskConical, label: t('assurance.continuity.drill'), hidden: !pgOk || gone, disabled: busy === 'drill', onSelect: () => void drill(r.id) },
                      ]}
                    />
                  </span>
                );
              }}
            />
          </div>
        </Panel>
      </div>
      <Modal open={!!sel} onClose={() => setSel(null)} wide title={sel ? t('assurance.continuity.runTitle', { n: sel.id }) : ''} footer={<Btn onClick={() => setSel(null)}>{t('assurance.common.close')}</Btn>}>
        {sel && (
          <>
            <MetaList
              layout="grid"
              testId="backup-run-facts"
              items={[
                { label: t('assurance.alerts.colStatus'), value: <StatusBadge tone={statusTone(sel.status)} label={t(`assurance.continuity.runStatus.${sel.status}`)} /> },
                { label: t('assurance.common.performedBy'), value: sel.performed_by },
                { label: t('assurance.common.trigger'), value: valueLabel('trigger', sel.trigger) },
                { label: t('assurance.continuity.startedLabel'), value: fmtTime(sel.started_at) },
                { label: t('assurance.continuity.finishedLabel'), value: fmtTime(sel.finished_at) },
                { label: t('assurance.continuity.statDuration'), value: t('assurance.continuity.secs', { n: fmtNum(Math.round(Number(sel.duration_seconds || 0) * 10) / 10) }) },
                {
                  label: t('assurance.continuity.file'),
                  value: (
                    <span className="block space-y-1">
                      <span className="block font-mono text-xs break-all">{sel.file_name || '—'}</span>
                      {sel.local_present === false && <Notice tone="warn" size="xs">{t('assurance.continuity.localMissing')}</Notice>}
                    </span>
                  ),
                },
                { label: t('assurance.continuity.backupKind'), value: sel.detail?.kind === 'incremental' ? t('assurance.continuity.kindIncremental', { base: String(sel.detail?.base || '') }) : t('assurance.continuity.kindFull'), hidden: !sel.detail?.kind },
                { label: t('assurance.continuity.size'), value: fmtBytes(sel.size_bytes) },
                { label: t('assurance.continuity.statTables'), value: tablesText(sel, t) },
                // A ClickHouse backup is a folder in object storage (BACKUP ... TO S3): no row count or single-file digest is recorded,
                // so the object count is shown and the digest reads "not applicable" (integrity is checked by the verification restore).
                { label: t('assurance.continuity.statObjects'), value: fmtNum(Number(sel.detail?.objects || 0)), hidden: !(sel.kind === 'clickhouse' && sel.detail?.objects) },
                { label: t('assurance.continuity.statRows'), value: fmtNum(sel.rows), hidden: sel.kind === 'clickhouse' && !sel.rows },
                { label: t('assurance.continuity.sha256'), value: sel.sha256?.trim() ? <span className="font-mono text-xs break-all">{sel.sha256.trim()}</span> : sel.kind === 'clickhouse' ? <span className="text-muted">{t('assurance.continuity.chNoSha')}</span> : '—' },
                // Key source from the run's own record: the backup passphrase or the server's own key.
                { label: t('assurance.continuity.encryption'), hidden: sel.kind !== 'postgres', value: sel.detail?.default_passphrase ? t('assurance.continuity.encKeyDefault', { id: String(sel.detail?.key_id || '') }) : sel.detail?.passphrase ? t('assurance.continuity.encKeyPass', { id: String(sel.detail?.key_id || '') }) : sel.detail?.key_id ? t('assurance.continuity.encKeyServer') : '—' },
                { label: t('assurance.continuity.verification'), value: sel.verified_at ? <StatusBadge tone={sel.verify_ok ? 'ok' : 'danger'} label={sel.verify_ok ? t('assurance.common.ok') : t('assurance.common.failed')} /> : '—' },
                { label: t('assurance.continuity.verifiedAtLabel'), value: fmtTime(sel.verified_at), hidden: !sel.verified_at },
              ]}
            />
            {sel.error && <ErrorBox error={locale === 'en' && sel.error_en ? sel.error_en : sel.error} />}
            {runOutcome.length > 0 && (
              <Notice tone="warn" size="xs" className="break-words" testId="backup-run-outcome">
                <span className="font-medium">{t('assurance.continuity.chFail.label')}: </span>
                {runOutcome.join(' ')}
              </Notice>
            )}
            {((sel.destinations && sel.destinations.length > 0) || sel.verify_summary) && (
              <details className="rounded-lg border border-border p-3 [&_summary]:cursor-pointer" data-testid="backup-run-advanced">
                <summary className="text-sm font-medium">{t('assurance.continuity.runAdvanced')}</summary>
                <div className="mt-2 space-y-3">
                  {sel.destinations && sel.destinations.length > 0 && (
                    <div>
                      <h4 className="text-xs font-semibold mb-1">{t('assurance.continuity.destinations')}</h4>
                      <CodeBlock>{JSON.stringify(sel.destinations, null, 2)}</CodeBlock>
                    </div>
                  )}
                  {sel.verify_summary && (
                    <div>
                      <h4 className="text-xs font-semibold mb-1">{t('assurance.continuity.verifyReport')}</h4>
                      <CodeBlock>{JSON.stringify(verifySummaryText(sel.verify_summary, locale), null, 2)}</CodeBlock>
                    </div>
                  )}
                </div>
              </details>
            )}
          </>
        )}
      </Modal>
      <Modal
        open={confirmNow}
        onClose={() => setConfirmNow(false)}
        title={t('assurance.continuity.backupNow.confirmTitle')}
        footer={
          <>
            <Btn onClick={() => setConfirmNow(false)}>{t('assurance.common.cancel')}</Btn>
            <Btn variant="primary" testId="backup-now-confirm" onClick={() => { setConfirmNow(false); void now.start(); }}>
              <DatabaseBackup className="w-3.5 h-3.5" /> {t('assurance.continuity.backupNow.button')}
            </Btn>
          </>
        }
      >
        <p className="text-xs text-muted">{t(data.config?.method === 'sftp' ? 'assurance.continuity.backupNow.hintSftp' : 'assurance.continuity.backupNow.hint')}</p>
      </Modal>
    </div>
  );
}
