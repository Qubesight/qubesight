// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import Link from 'next/link';
import { CheckCircle2, Upload, X, XCircle } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useAuth } from '@/lib/auth';
import { CubeLoader } from '@/components/ui/CubeLoader';
import Notice from '@/components/ui/Notice';
import { isUploading, uploadPct, usePatchUpload } from '@/lib/patchUpload';
import { errorCode, formatBytes } from '@/components/settings/patchTypes';

/**
 * Small indicator of a running patch upload, shown on every page (percent, cancel); when finished it shows the result and a link to the
 * update screen. Hidden while the update screen is open, because the progress is shown there.
 */
export default function PatchUploadIndicator() {
  const { t } = useI18n();
  const { isAuthenticated } = useAuth();
  const { job, cancel, dismiss, inlineVisible } = usePatchUpload();
  if (!job || !isAuthenticated || inlineVisible) return null;

  const busy = isUploading(job);
  const pct = uploadPct(job);
  const title =
    job.phase === 'done'
      ? t('patch.upload.indicator.done')
      : job.phase === 'failed'
        ? t('patch.upload.indicator.failed')
        : job.phase === 'cancelled'
          ? t('patch.upload.indicator.cancelled')
          : job.phase === 'verifying'
            ? t('patch.upload.verifying')
            : job.phase === 'retrying'
              ? t('patch.upload.indicator.retrying')
              : job.phase === 'preparing'
                ? t('patch.upload.preparing')
                : t('patch.upload.uploading', { pct });

  return (
    <div
      role="status"
      aria-live="polite"
      data-testid="patch-upload-indicator"
      data-phase={job.phase}
      className="fixed bottom-4 left-4 right-4 z-[55] rounded-xl border border-border bg-surface px-3.5 py-3 text-xs shadow-overlay space-y-2 sm:left-1/2 sm:right-auto sm:w-80 sm:-translate-x-1/2"
    >
      <div className="flex items-center gap-2">
        {job.phase === 'done' ? (
          <CheckCircle2 className="h-4 w-4 shrink-0 text-success" />
        ) : job.phase === 'failed' ? (
          <XCircle className="h-4 w-4 shrink-0 text-danger" />
        ) : busy ? (
          <CubeLoader className="h-4 w-4 shrink-0 animate-spin text-primary" />
        ) : (
          <Upload className="h-4 w-4 shrink-0 text-muted" />
        )}
        <span className="min-w-0 flex-1 truncate font-semibold text-foreground">{title}</span>
        {busy && job.phase !== 'verifying' && (
          <button type="button" onClick={() => void cancel()} className="shrink-0 rounded px-1.5 py-0.5 text-muted hover:bg-surface-2 hover:text-foreground" data-testid="patch-upload-indicator-cancel">
            {t('patch.upload.cancel')}
          </button>
        )}
        {!busy && (
          <button type="button" onClick={dismiss} aria-label={t('patch.upload.indicator.close')} className="shrink-0 text-muted hover:text-foreground">
            <X className="h-3.5 w-3.5" />
          </button>
        )}
      </div>
      <div className="truncate text-muted" title={job.filename}>{job.filename}</div>
      {busy && (
        <>
          <div className="h-1.5 overflow-hidden rounded-full bg-surface-2" role="progressbar" aria-valuemin={0} aria-valuemax={100} aria-valuenow={job.phase === 'verifying' ? 100 : pct}>
            <div className="h-full bg-primary transition-all" style={{ width: `${job.phase === 'verifying' ? 100 : pct}%` }} />
          </div>
          <div className="flex justify-between gap-2 text-muted">
            <span className="font-mono">{formatBytes(job.sent + job.inflight)} / {formatBytes(job.size)}</span>
            {job.resumedFrom > 0 && <span>{t('patch.upload.indicator.resumed')}</span>}
          </div>
          <div className="text-muted">{t('patch.upload.indicator.keepTab')}</div>
        </>
      )}
      {job.phase === 'done' && <div className="font-mono text-foreground">{job.patchId}</div>}
      {job.phase === 'failed' && <Notice tone="danger" size="xs">{t(`patch.err.${errorCode(job.error)}`)}</Notice>}
      {job.phase !== 'cancelled' && (
        <Link href="/system?tab=patch&sub=upload" className="inline-block font-medium text-primary hover:underline">
          {t('patch.upload.indicator.open')}
        </Link>
      )}
    </div>
  );
}
