// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useEffect, useRef, useState } from 'react';
import { CircleCheck, CircleDashed, CircleMinus, CircleX, DatabaseBackup, LoaderCircle } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useToast } from '@/components/ui/Toast';
import InfoHint from '@/components/ui/InfoHint';
import MetaList from '@/components/ui/MetaList';
import Notice from '@/components/ui/Notice';
import StatusBadge, { type BadgeTone } from '@/components/ui/StatusBadge';
import { fmtBytes, fmtDuration } from '@/lib/format';
import { Btn, apiCallRaw, fmtNum, fmtTime, useApi } from '../shared';
import { progressLine, readProgress } from './backupProgress';
import type { BackupNowJob, BackupNowStage, BackupNowStatus } from './types';

const URL = '/api/v1/assurance/backup/now';

/** Server text in the selected language: the English variant when the server derived one, otherwise the Turkish original. */
const pick = (locale: string, tr?: string, en?: string) => (locale === 'en' && en ? en : tr || '');

/**
 * State of the "Back up now" job. The job runs on the server and its state is kept in PostgreSQL, so a reload or another node shows the
 * same job and progress. Polled every 3 s while it runs, otherwise every 30 s. onChange runs when the stage or the result changes (the
 * backup history and cards refresh); a job seen running on this page raises a toast when it ends.
 */
export function useBackupNow(onChange: () => void) {
  const { t, locale } = useI18n();
  const toast = useToast();
  const [fast, setFast] = useState(false);
  const [starting, setStarting] = useState(false);
  const api = useApi<BackupNowStatus>(URL, fast ? 3000 : 30000);
  const job = api.data?.job ?? null;
  const running = job?.status === 'running';
  useEffect(() => setFast(running), [running]);

  // Elapsed time uses the server clock (the browser clock may be skewed).
  const skew = useRef(0);
  useEffect(() => {
    const st = api.data?.server_time;
    if (st) skew.current = new Date(st).getTime() - Date.now();
  }, [api.data]);

  const changed = useRef(onChange);
  changed.current = onChange;
  const prev = useRef<{ id: string; status: string; stage?: string } | null>(null);
  useEffect(() => {
    if (!job) return;
    const p = prev.current;
    prev.current = { id: job.id, status: job.status, stage: job.stage };
    if (!p || (p.id === job.id && p.status === job.status && p.stage === job.stage)) return;
    changed.current();
    if (p.id === job.id && p.status === 'running' && job.status !== 'running') {
      const failed = job.stages.find((s) => s.status === 'failed');
      const why = failed && job.status !== 'interrupted' ? `${t(`assurance.continuity.backupNow.stage.${failed.name}`)}: ${pick(locale, failed.error, failed.error_en)}` : pick(locale, job.error, job.error_en) || job.status;
      if (job.status === 'success') toast(t('assurance.continuity.backupNow.doneToast'), 'success');
      else toast(t('assurance.continuity.backupNow.failedToast', { e: why }), 'error');
    }
  }, [job, t, locale, toast]);

  const start = async () => {
    setStarting(true);
    const r = await apiCallRaw('POST', URL);
    setStarting(false);
    if (r.json?.job) api.setData({ job: r.json.job, running: r.json.job.status === 'running' });
    if (!r.ok) toast(r.json?.error || r.json?.detail || `HTTP ${r.status}`, 'error');
    else toast(t('assurance.continuity.backupNow.started'), 'success');
  };
  return { job, running, starting, start, skew };
}

const STAGE: Record<string, { icon: React.ElementType; tone: BadgeTone }> = {
  pending: { icon: CircleDashed, tone: 'neutral' },
  running: { icon: LoaderCircle, tone: 'running' },
  success: { icon: CircleCheck, tone: 'ok' },
  failed: { icon: CircleX, tone: 'danger' },
  skipped: { icon: CircleMinus, tone: 'neutral' },
};

function StageChip({ st }: { st: BackupNowStage }) {
  const { t, locale } = useI18n();
  const s = STAGE[st.status] || STAGE.pending;
  const label = t(`assurance.continuity.backupNow.stage.${st.name}`);
  const state = t(`assurance.continuity.backupNow.stageStatus.${st.status}`);
  let extra = '';
  if (st.name === 'offsite_logs' && st.status === 'success' && st.detail) {
    extra = t('assurance.continuity.backupNow.logsDays', { n: fmtNum(Number(st.detail.days || 0)) });
    if (Number(st.detail.pending || 0) > 0) extra += `, ${t('assurance.continuity.backupNow.logsPending', { n: fmtNum(Number(st.detail.pending)) })}`;
  }
  const dur = st.duration_seconds > 0 ? fmtDuration(Math.round(st.duration_seconds)) : '';
  const tip = [`${label}: ${state}`, dur, pick(locale, st.reason, st.reason_en), pick(locale, st.error, st.error_en)].filter(Boolean).join(' — ');
  return (
    <span className="inline-flex max-w-full" data-testid={`backup-now-stage-${st.name}`} data-status={st.status}>
      <StatusBadge tone={s.tone} icon={s.icon} title={tip} className={st.status === 'skipped' ? 'line-through' : ''} label={extra ? `${label} (${extra})` : label} />
    </span>
  );
}

const JOB_TONE: Record<string, BadgeTone> = { running: 'running', success: 'ok', restored: 'neutral' };

/** The running job's stages and elapsed time, or the last job's result. */
export function BackupNowLine({ job, skew }: { job: BackupNowJob | null; skew: React.MutableRefObject<number> }) {
  const { t, locale } = useI18n();
  const running = job?.status === 'running';
  const [, setTick] = useState(0);
  useEffect(() => {
    if (!running) return;
    const id = window.setInterval(() => setTick((x) => x + 1), 1000);
    return () => window.clearInterval(id);
  }, [running]);
  if (!job) {
    return <p className="text-xs text-muted" data-testid="backup-now-line">{t('assurance.continuity.backupNow.never')}</p>;
  }
  const headKey = job.status === 'running' || job.status === 'success' || job.status === 'restored' ? job.status : job.status === 'interrupted' ? 'interrupted' : 'failed';
  const elapsed = running ? Math.max(0, Math.round((Date.now() + skew.current - new Date(job.started_at).getTime()) / 1000)) : Math.round(job.duration_seconds || 0);
  // The running ClickHouse stage reports what the server has done so far (files / bytes, elapsed against the hard cap).
  const progressStage = running ? job.stages.find((s) => s.status === 'running' && readProgress(s.detail)) : undefined;
  const progressData = progressStage ? readProgress(progressStage.detail) : null;
  const progress = progressData ? progressLine(progressData, t, { bytes: fmtBytes, num: fmtNum, dur: (n) => fmtDuration(n, locale) }) : '';
  const failed = job.stages.find((s) => s.status === 'failed');
  const err = job.status === 'interrupted' ? pick(locale, job.error, job.error_en) : failed ? `${t(`assurance.continuity.backupNow.stage.${failed.name}`)}: ${pick(locale, failed.error, failed.error_en)}` : '';
  return (
    <div className="space-y-2" data-testid="backup-now-line" data-status={job.status}>
      <div className="flex flex-wrap items-center gap-x-4 gap-y-2">
        <span className="inline-flex items-center gap-1">
          <StatusBadge size="md" tone={JOB_TONE[job.status] ?? 'danger'} label={t(`assurance.continuity.backupNow.${headKey}`)} />
          {job.status === 'restored' && <InfoHint text={t('assurance.continuity.backupNow.restoredHint')} />}
        </span>
        <span className="inline-flex flex-wrap items-center gap-1.5" aria-label={t('assurance.continuity.backupNow.stages')}>
          {job.stages.map((st) => <StageChip key={st.name} st={st} />)}
        </span>
        <MetaList
          className="ml-auto"
          items={[
            running
              ? { label: t('assurance.continuity.backupNow.metaElapsed'), value: fmtDuration(elapsed) }
              : { label: t('assurance.continuity.backupNow.metaFinished'), value: <span className="tabular-nums">{fmtTime(job.finished_at)}</span> },
            { label: t('assurance.continuity.backupNow.metaTook'), value: fmtDuration(elapsed), hidden: running },
            { label: t('assurance.continuity.backupNow.metaBy'), value: job.started_by },
            { label: t('assurance.continuity.backupNow.metaNode'), value: job.node || '—' },
          ]}
        />
      </div>
      {progress && (
        <p className="text-xs text-muted tabular-nums break-words" data-testid="backup-now-progress">
          <span className="font-medium">{t('assurance.continuity.backupNow.stage.' + progressStage?.name)}</span>
          {': '}
          {progress}
        </p>
      )}
      {err && (
        <Notice tone="danger" size="xs" role="alert" className="break-words">
          {err}
        </Notice>
      )}
    </div>
  );
}

/** "Back up now" button: disabled while a job runs; onStart opens the confirmation. */
export function BackupNowButton({ running, starting, onStart }: { running: boolean; starting: boolean; onStart: () => void }) {
  const { t } = useI18n();
  return (
    <Btn variant="primary" onClick={onStart} loading={starting} disabled={running} testId="backup-now">
      {starting ? null : running ? <LoaderCircle className="w-3.5 h-3.5 animate-spin" /> : <DatabaseBackup className="w-3.5 h-3.5" />}
      {running ? t('assurance.continuity.backupNow.buttonRunning') : t('assurance.continuity.backupNow.button')}
    </Btn>
  );
}
