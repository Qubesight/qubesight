// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useEffect, useState } from 'react';
import { ArrowRight, Play, Settings as SettingsIcon } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useToast } from '@/components/ui/Toast';
import { SkeletonPanel } from '@/components/ui/Skeleton';
import { Btn, ErrorBox, apiCallRaw, fmtAgo, fmtNum, fmtTime, useApi } from '../shared';
import { LEVELS, type LogMineOverview, type LogMineRun } from './types';
import DataTable from '@/components/ui/DataTable';
import MetaList from '@/components/ui/MetaList';
import RowActions from '@/components/ui/RowActions';
import StatusBadge, { statusTone } from '@/components/ui/StatusBadge';
import { errText } from './badges';
import LogSettingsDialog from './LogSettingsDialog';
import { Kpi, KpiRow } from '@/components/ui/Kpi';
import { Notice } from '../identity/Compact';
import { FIT_COL, FitPanel } from '../fit';

const seconds = (r: LogMineRun) => (r.finished_at ? Math.max(1, Math.round((new Date(r.finished_at).getTime() - new Date(r.started_at).getTime()) / 1000)) : null);

/**
 * Discovery > From logs: the analysis that looks for sensitive columns in the SQL text of the audit logs (column names and the values bound
 * to them): state, runs and settings. It needs no server connection or account and stores no raw SQL or values; found columns are in the
 * findings tab.
 */
export default function LogDiscoveryTab({ canEdit, onGoFindings }: { canEdit: boolean; onGoFindings: () => void }) {
  const { t } = useI18n();
  const toast = useToast();
  const [fast, setFast] = useState(false);
  const ov = useApi<LogMineOverview>('/api/v1/assurance/sensitive/log/overview', fast ? 3000 : 30000);
  const sum = ov.data?.summary;
  const runs = ov.data?.runs || [];
  const running = !!sum?.running || sum?.last_run?.status === 'running';
  useEffect(() => setFast(running), [running]);

  const [showSettings, setShowSettings] = useState(false);
  const [busy, setBusy] = useState('');
  const reloadAll = () => {
    void ov.reload();
  };
  const start = async () => {
    setBusy('run');
    const r = await apiCallRaw('POST', '/api/v1/assurance/sensitive/log/run', { force: false });
    setBusy('');
    if (!r.ok) toast(errText(r), 'error');
    else {
      toast(t('assurance.sensitive.log.started'), 'success');
      void ov.reload();
    }
  };
  if (ov.loading && !ov.data) return <SkeletonPanel cards={4} rows={5} cols={6} testId="sensitive-log-skeleton" />;
  if (ov.error && !ov.data) return <ErrorBox error={ov.error} onRetry={reloadAll} />;
  const last = sum?.last_run || null;
  const days = last?.window_from && last?.window_to ? Math.max(1, Math.round((new Date(last.window_to).getTime() - new Date(last.window_from).getTime()) / 86400000)) : 0;

  const byLevel = sum ? LEVELS.filter((l) => (sum.by_level[l] || 0) > 0).map((l) => `${t(`assurance.severity.${l}`)}: ${fmtNum(sum.by_level[l])}`).join(', ') : '';

  return (
    <div className={FIT_COL}>
      {sum && (
        <KpiRow className="shrink-0 grid-cols-2 xl:grid-cols-4" testId="log-kpis">
          <Kpi compact label={t('assurance.sensitive.log.statWindow')} value={days > 0 ? t('assurance.sensitive.log.days', { n: days }) : '—'} sub={last ? t('assurance.sensitive.log.statWindowSub', { n: fmtNum(last.rows_scanned), s: fmtNum(last.statements) }) : undefined} />
          <Kpi compact label={t('assurance.sensitive.log.statObjects')} hint={t('assurance.sensitive.log.statObjectsHint')} value={fmtNum(sum.objects)} tone={sum.objects > 0 ? 'warning' : 'default'} onClick={onGoFindings} />
          <Kpi compact label={t('assurance.sensitive.log.statColumns')} hint={byLevel || undefined} value={fmtNum(sum.columns)} sub={t('assurance.sensitive.log.statColumnsHint', { n: fmtNum(sum.findings) })} onClick={onGoFindings} />
          <Kpi compact label={t('assurance.sensitive.log.statLogOnly')} hint={t('assurance.sensitive.log.statLogOnlyHint')} value={fmtNum(sum.log_only)} tone={sum.log_only > 0 ? 'danger' : 'default'} onClick={onGoFindings} />
        </KpiRow>
      )}

      {last?.status === 'failed' && (
        <div className="shrink-0">
          <Notice testId="log-failed">
            <span className="font-medium">{t('assurance.sensitive.log.failedTitle')}</span> <span className="text-muted break-words">{last.error}</span>
          </Notice>
        </div>
      )}
      {last?.status === 'partial' && (
        <div className="shrink-0">
          <Notice testId="log-partial">{t(last.details?.note === 'memory_cap' ? 'assurance.sensitive.log.note.memory_cap' : 'assurance.sensitive.log.note.time_budget')}</Notice>
        </div>
      )}

      <FitPanel
        title={t('assurance.sensitive.log.runsTitle')}
        info={`${t('assurance.sensitive.log.intro')} ${t('assurance.sensitive.log.introMore')} ${t('assurance.sensitive.log.runsHint')}`}
        guide="using/assurance/sensitive-data/"
        toolbar={
          sum && (
            <MetaList
              testId="log-state"
              items={[
                {
                  label: t('assurance.sensitive.log.statLast'),
                  value: last ? (
                    <span className="inline-flex items-center gap-2">
                      <StatusBadge tone={statusTone(last.status)} label={t(`assurance.sensitive.log.run.${last.status}`)} />
                      <span className="text-xs text-muted">{t('assurance.sensitive.log.lastAgo', { t: fmtAgo(last.finished_at || last.started_at) })}</span>
                    </span>
                  ) : (
                    <StatusBadge tone="neutral" label={t('assurance.sensitive.log.never')} />
                  ),
                },
                { label: t('assurance.sensitive.log.statNext'), value: sum.settings.enabled && sum.next_run_at ? fmtTime(sum.next_run_at) : <StatusBadge tone="neutral" label={t('assurance.sensitive.log.off')} /> },
              ]}
            />
          )
        }
        actions={
          <div className="flex items-center gap-2">
            <Btn onClick={onGoFindings} testId="log-go-findings">{t('assurance.sensitive.viewFindings')} <ArrowRight className="w-3.5 h-3.5" /></Btn>
            {canEdit && <Btn variant="primary" onClick={() => start()} loading={busy === 'run'} disabled={running}><Play className="w-3.5 h-3.5" /> {running ? t('assurance.sensitive.log.running') : t('assurance.sensitive.log.runNow')}</Btn>}
            {canEdit && (
              <RowActions
                testId="log-more"
                items={[{ id: 'settings', label: t('assurance.sensitive.log.settings'), icon: SettingsIcon, onSelect: () => setShowSettings(true), testId: 'log-settings' }]}
              />
            )}
          </div>
        }
      >
        <DataTable
          dense
          rows={runs}
          emptyTitle={t('assurance.sensitive.log.noRuns')}
          rowKey={(r) => r.id}
          // Runs that found nothing new ("unchanged") collapse into the newest of them; every other run keeps its own row.
          groupBy={{ key: (r) => (r.status === 'unchanged' ? 'unchanged' : `run-${r.id}`) }}
          columns={[
            { key: 'started', header: t('assurance.sensitive.log.colStarted'), className: 'whitespace-nowrap', render: (r) => fmtTime(r.started_at) },
            { key: 'duration', header: t('assurance.sensitive.log.colDuration'), className: 'tabular-nums whitespace-nowrap', render: (r) => (seconds(r) === null ? '…' : t('assurance.sensitive.seconds', { n: seconds(r) ?? 0 })) },
            { key: 'status', header: t('assurance.alerts.colStatus'), render: (r) => <StatusBadge tone={statusTone(r.status)} label={t(`assurance.sensitive.log.run.${r.status}`)} /> },
            { key: 'rows', header: t('assurance.sensitive.log.colRows'), className: 'text-right tabular-nums', headerClassName: 'text-right', render: (r) => fmtNum(r.rows_scanned) },
            { key: 'statements', header: t('assurance.sensitive.log.colStatements'), className: 'text-right tabular-nums', headerClassName: 'text-right', render: (r) => fmtNum(r.statements) },
            { key: 'objects', header: t('assurance.sensitive.log.colObjects'), className: 'text-right tabular-nums', headerClassName: 'text-right', render: (r) => fmtNum(r.objects) },
            { key: 'sensitive', header: t('assurance.sensitive.log.colSensitiveObjects'), className: 'text-right tabular-nums', headerClassName: 'text-right', render: (r) => fmtNum(r.sensitive_objects) },
            { key: 'findings', header: t('assurance.sensitive.log.colFindings'), className: 'text-right tabular-nums', headerClassName: 'text-right', render: (r) => <span className="font-medium">{fmtNum(r.findings)}</span> },
            { key: 'trigger', header: t('assurance.sensitive.log.colTrigger'), render: (r) => (r.trigger === 'schedule' ? t('assurance.sensitive.log.triggerSchedule') : `${t('assurance.sensitive.log.triggerManual')} (${r.started_by})`) },
            {
              key: 'notes',
              header: t('assurance.sensitive.log.colNotes'),
              render: (r) => (
                <div className="max-w-[300px] space-y-0.5 text-xs">
                  {r.error && <div className="break-words text-foreground">{r.error}</div>}
                  {r.status === 'unchanged' && <div className="text-muted">{t('assurance.sensitive.log.note.unchanged')}</div>}
                  {r.details?.note && <div className="text-muted">{t(`assurance.sensitive.log.note.${r.details.note}`)}</div>}
                  {(r.details?.warnings || []).slice(0, 3).map((w, i) => <div key={i} className="break-words text-muted">{w}</div>)}
                </div>
              ),
            },
          ]}
        />
      </FitPanel>

      <LogSettingsDialog
        open={showSettings}
        settings={sum?.settings || null}
        onClose={() => setShowSettings(false)}
        onSaved={(saved) => {
          // Show the saved settings at once, so reopening the dialog before the reload finishes does not show the old values.
          if (ov.data) ov.setData({ ...ov.data, summary: { ...ov.data.summary, settings: saved } });
          reloadAll();
        }}
      />
    </div>
  );
}
