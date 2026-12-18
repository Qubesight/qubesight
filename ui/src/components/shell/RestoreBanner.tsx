// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useCallback, useEffect, useState } from 'react';
import { DatabaseBackup, RotateCcw } from 'lucide-react';
import { fetchWithRetry } from '@/lib/api';
import { fmtBytes, fmtDateTime, fmtDuration, fmtNum } from '@/lib/format';
import { progressLine, readProgress } from '@/components/assurance/continuity/backupProgress';
import { useI18n } from '@/i18n';
import { useAccess } from '@/components/shell/useAccess';
import { shellReadAllowed } from '@/lib/roleReads';
import Button from '@/components/ui/Button';
import Notice from '@/components/ui/Notice';
import StatusBadge from '@/components/ui/StatusBadge';

// Answer of /api/v1/assurance/restore/status (control plane: api/disaster_restore_job.go, disasterRestoreView).
interface RestoreStatus {
  active: boolean;
  status: 'none' | 'pending' | 'running' | 'done' | 'failed';
  phase?: 'clickhouse' | 'catalog' | 'rehydrate' | 'sftp_logs';
  tables_done: number;
  tables_total: number;
  current_table?: string;
  /** The RESTORE of the current table: what it has read from the backup so far (control plane: progressDetail + table, table_no, tables_total). */
  progress?: Record<string, unknown>;
  attempts: number;
  next_attempt_at?: string;
  error?: string;
  failed?: string[];
  can_retry: boolean;
  source?: 'minio' | 'sftp' | '';
  log_files?: number;
  log_days?: number;
  finished_at?: string;
}

/** The banner shows only while a restore runs or after it failed. */
function restoreBannerVisible(st: RestoreStatus | null | undefined): boolean {
  // A finished SFTP restore with log copies that could not be opened is shown too, so the admin sees what did not come back.
  return !!st && (st.active || st.status === 'failed' || (st.status === 'done' && (st.failed?.length || 0) > 0));
}

/** Failure text by where it stopped: tables, the days after the backup, or a backup that could not be read ("0 tables missing" would mislead). */
function failedBody(st: RestoreStatus, t: (key: string, vars?: Record<string, string | number>) => string): string {
  if (st.failed && st.failed.length > 0) return t('homeX.restoreFailedBody', { n: st.failed.length });
  if (st.phase === 'catalog' || st.phase === 'rehydrate' || st.phase === 'sftp_logs') {
    return t('homeX.restoreFailedLateBody', { d: st.tables_done, n: st.tables_total });
  }
  return t('homeX.restoreFailedStartBody', { d: st.tables_done, n: st.tables_total });
}

const POLL_ACTIVE_MS = 10_000;
const POLL_IDLE_MS = 120_000;
const MAX_FILES = 5;
const FRAME = 'mx-4 mt-3 lg:mx-6';

/**
 * Disaster-recovery notice above every page. Setup restores the configuration and finishes; the log database comes back in the background
 * in the control plane. Meanwhile dashboards and reports may be incomplete, incoming logs wait in Kafka, alerts and notifications pause: the
 * notice says so and shows the progress. When it fails the admin sees the detail and can retry only the tables that did not come back.
 */
export default function RestoreBanner() {
  const { t, locale } = useI18n();
  const access = useAccess();
  const [st, setSt] = useState<RestoreStatus | null>(null);
  const [busy, setBusy] = useState(false);
  const [retryErr, setRetryErr] = useState('');

  // The access manager cannot read the restore status (403): the banner never asks for that role (lib/roleReads).
  const canRead = shellReadAllowed(access.role, '/api/v1/assurance/restore/status');
  const load = useCallback(async () => {
    if (!canRead) return;
    if (typeof document !== 'undefined' && document.hidden) return;
    try {
      const res = await fetchWithRetry<RestoreStatus>(
        '/api/v1/assurance/restore/status',
        // Polled progress and the state after a retry bypass the cache (a 60 s cached answer would still say "failed").
        { maxRetries: 1, useCache: false },
      );
      if (res.ok && res.data) setSt(res.data);
    } catch {
      /* the banner is a helper: when the status cannot be read nothing is shown */
    }
  }, [canRead]);

  const active = !!st?.active;
  useEffect(() => {
    void load();
    const id = setInterval(load, active ? POLL_ACTIVE_MS : POLL_IDLE_MS);
    return () => clearInterval(id);
  }, [load, active]);

  if (!st || !restoreBannerVisible(st)) return null;

  const retry = async () => {
    setBusy(true);
    setRetryErr('');
    try {
      const res = await fetchWithRetry('/api/v1/assurance/restore/retry', { method: 'POST', maxRetries: 0 });
      if (!res.ok) setRetryErr(res.error || t('homeX.restoreRetryFailed'));
      await load();
    } finally {
      setBusy(false);
    }
  };

  if (st.status === 'done') {
    const failed = st.failed || [];
    return (
      <Notice variant="strip" tone="warn" className={FRAME}>
        <Notice tone="warn" role="status" testId="restore-banner-partial">
          <span className="block font-medium">{t('homeX.restorePartialTitle', { n: failed.length })}</span>
          <span className="block text-muted">{t('homeX.restorePartialBody')}</span>
          <span className="mt-1 flex flex-wrap gap-1.5">
            {failed.slice(0, MAX_FILES).map((f) => <StatusBadge key={f} tone="neutral" dot={false} size="sm" label={f} />)}
            {failed.length > MAX_FILES && <StatusBadge tone="neutral" dot={false} size="sm" label={t('licenseX.banner.more', { n: failed.length - MAX_FILES })} />}
          </span>
        </Notice>
      </Notice>
    );
  }

  if (st.status === 'failed') {
    return (
      <Notice variant="strip" tone="danger" className={FRAME}>
        <div className="flex items-start gap-3">
          <Notice tone="danger" role="alert" testId="restore-banner" className="flex-1">
            <span className="block font-medium">{t('homeX.restoreFailedTitle')}</span>
            <span className="block text-muted">{failedBody(st, t)}</span>
            {st.error && <span className="mt-1 block break-words text-muted" data-testid="restore-banner-error">{st.error}</span>}
          </Notice>
          {st.can_retry && access.hasCapability('disaster_recovery') && (
            <Button size="sm" variant="secondary" onClick={retry} loading={busy} icon={<RotateCcw className="h-3.5 w-3.5" aria-hidden="true" />}>
              {t('homeX.restoreRetry')}
            </Button>
          )}
        </div>
        {retryErr && <Notice tone="danger" role="alert" size="xs">{retryErr}</Notice>}
      </Notice>
    );
  }

  let step = t('homeX.restoreStepStart');
  if (st.phase === 'clickhouse' && st.source === 'sftp') {
    // An SFTP stream backup tells the table count only when the stream ends.
    step = t('homeX.restoreStepTablesSftp', { d: st.tables_done });
  } else if (st.phase === 'clickhouse' && st.tables_total > 0) {
    step = t('homeX.restoreStepTables', { d: st.tables_done, n: st.tables_total });
  } else if (st.phase === 'sftp_logs') {
    step = t('homeX.restoreStepSftpLogs', { files: st.log_files || 0, days: st.log_days || 0 });
  } else if (st.phase === 'catalog') {
    step = t('homeX.restoreStepCatalog');
  } else if (st.phase === 'rehydrate') {
    step = t('homeX.restoreStepRehydrate');
  }
  const rp = st.phase === 'clickhouse' ? readProgress({ progress: st.progress }) : null;
  const restoreLine = rp ? progressLine(rp, t, { bytes: fmtBytes, num: fmtNum, dur: (n: number) => fmtDuration(n, locale) }) : '';
  const pct = st.phase === 'clickhouse' && st.source !== 'sftp' && st.tables_total > 0 ? Math.min(100, Math.round((st.tables_done / st.tables_total) * 100)) : null;

  return (
    <Notice variant="strip" tone="warn" className={FRAME}>
      <Notice tone="warn" icon={DatabaseBackup} role="status" testId="restore-banner">
        <span className="flex flex-wrap items-center gap-2 font-medium">
          {t('homeX.restoreTitle')}
          <StatusBadge tone="running" size="sm" label={pct !== null ? `${pct}%` : t('homeX.restoreRunning')} />
        </span>
        <span className="block text-muted">{step} {t('homeX.restoreBody')}</span>
        {restoreLine && (
          <span className="mt-1 block text-xs text-muted tabular-nums break-words" data-testid="restore-banner-progress">{restoreLine}</span>
        )}
        {st.status === 'pending' && st.attempts > 0 && st.next_attempt_at && (
          <span className="mt-1 block text-muted">{t('homeX.restoreNextAttempt', { n: st.attempts, t: fmtDateTime(st.next_attempt_at) })}</span>
        )}
        {pct !== null && (
          <span className="mt-2 block h-1.5 w-full max-w-md rounded bg-surface-2" aria-hidden="true">
            <span className="block h-1.5 rounded bg-primary" style={{ width: `${pct}%` }} />
          </span>
        )}
      </Notice>
    </Notice>
  );
}
