// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useState, useEffect, useCallback, useRef } from 'react';
import { useModalFocus } from '@/components/ui/useModalFocus';
import { formatShape } from '@/lib/timezone';
import {
  RotateCcw,
  CheckCircle2,
  AlertCircle,
  X,
} from 'lucide-react';
import { CubeLoader } from '@/components/ui/CubeLoader';
import { SkeletonRows } from '@/components/ui/Skeleton';
import { useI18n } from '@/i18n';
import { useConfigAccess } from '@/components/shell/useConfigAccess';
import { useConfirm } from '@/components/ui/ConfirmModal';
import { localizeApiBody } from '@/lib/apiError';

export interface SnapshotItem {
  id: string;
  target_type: 'group' | 'policy';
  target_id: string;
  revision: number;
  checksum: string;
  content_json: string;
  created_by: string;
  created_at: string;
  description: string;
}

interface RevisionHistoryModalProps {
  isOpen: boolean;
  onClose: () => void;
  targetType: 'group' | 'policy';
  targetID: string;
  title: string;
  onRollbackSuccess?: () => void;
}

export default function RevisionHistoryModal({
  isOpen,
  onClose,
  targetType,
  targetID,
  title,
  onRollbackSuccess,
}: RevisionHistoryModalProps) {
  const { t, locale } = useI18n();
  // Rollback is admin-only (the server returns 403 for analyst/DBA); other roles can view the history.
  const { canConfigure } = useConfigAccess();
  const [ask, confirmEl] = useConfirm();
  const localeTag = locale === 'en' ? 'en-US' : 'tr-TR';
  const [snapshots, setSnapshots] = useState<SnapshotItem[]>([]);
  const [loading, setLoading] = useState<boolean>(true);
  const [rollingBack, setRollingBack] = useState<number | null>(null);
  const [errorMsg, setErrorMsg] = useState<string | null>(null);
  const [successMsg, setSuccessMsg] = useState<string | null>(null);

  const loadSnapshots = useCallback(async () => {
    setLoading(true);
    setErrorMsg(null);
    try {
      const res = await fetch(
        `/api/v1/guardium/snapshots?target_type=${encodeURIComponent(targetType)}&target_id=${encodeURIComponent(targetID)}`
      );
      if (!res.ok) {
        throw new Error(t('revModal.errorFetch'));
      }
      const data = localizeApiBody(await res.json());
      setSnapshots(data.snapshots || []);
    } catch (err: unknown) {
      const msg = err instanceof Error ? err.message : t('revModal.errorLoad');
      setErrorMsg(msg);
    } finally {
      setLoading(false);
    }
  }, [targetType, targetID, t]);

  useEffect(() => {
    if (!isOpen || !targetID) return;
    loadSnapshots();
  }, [isOpen, targetID, loadSnapshots]);

  const handleRollback = async (revision: number) => {
    const confirmMsg = t('revModal.confirmRollback', { title, revision });
    if (!(await ask({ title: t('revModal.confirmRollbackTitle', { revision }), body: confirmMsg, tone: 'primary', startOnCancel: true }))) return;

    setRollingBack(revision);
    setErrorMsg(null);
    setSuccessMsg(null);

    try {
      const res = await fetch('/api/v1/guardium/rollback', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          target_type: targetType,
          target_id: targetID,
          target_revision: revision,
        }),
      });

      const data = localizeApiBody(await res.json());
      if (!res.ok) {
        throw new Error(data.message || data.error || t('revModal.rollbackFailed'));
      }

      setSuccessMsg(data.message || t('revModal.rollbackSuccess', { revision }));
      await loadSnapshots();
      if (onRollbackSuccess) {
        onRollbackSuccess();
      }
    } catch (err: unknown) {
      const msg = err instanceof Error ? err.message : t('revModal.rollbackError');
      setErrorMsg(msg);
    } finally {
      setRollingBack(null);
    }
  };

const dialogRef = useRef<HTMLDivElement>(null);
useModalFocus(dialogRef, isOpen, onClose);
  if (!isOpen) return null;

  return (
    <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/60 p-4" role="dialog" aria-modal="true" aria-label={t('revModal.title')}>
      <div ref={dialogRef} tabIndex={-1} className="flex max-h-[85vh] w-full max-w-3xl flex-col rounded-lg border border-border bg-surface shadow-overlay outline-none">
        {/* Header */}
        <div className="flex items-center justify-between gap-3 border-b border-border-strong px-4 py-3">
          <div className="min-w-0">
            <h3 className="text-base font-medium text-foreground">{t('revModal.title')}</h3>
            <p className="text-xs text-muted">
              {targetType === 'group' ? t('revModal.entityGroup') : t('revModal.entityPolicy')}: <span className="text-foreground font-mono">{title}</span>
            </p>
          </div>
          <button onClick={onClose} aria-label={t('revModal.close')} title={t('revModal.close')} className="rounded-md p-1.5 text-muted hover:bg-surface-2 hover:text-foreground">
            <X className="h-4 w-4" />
          </button>
        </div>

        {/* Alerts */}
        {errorMsg && (
          <div className="mx-4 mt-3 flex items-center gap-2 rounded-lg border border-border px-3 py-2 text-sm text-danger" role="alert">
            <AlertCircle className="h-4 w-4 shrink-0" />
            <span>{errorMsg}</span>
          </div>
        )}
        {successMsg && (
          <div className="mx-4 mt-3 flex items-center gap-2 rounded-lg border border-border px-3 py-2 text-sm text-success" role="status">
            <CheckCircle2 className="h-4 w-4 shrink-0" />
            <span>{successMsg}</span>
          </div>
        )}

        {/* Content */}
        <div className="flex-1 overflow-y-auto px-4 py-2">
          {loading ? (
            <div role="status" aria-busy="true" className="py-2"><span className="sr-only">{t('revModal.loading')}</span><SkeletonRows rows={5} cols={3} /></div>
          ) : snapshots.length === 0 ? (
            <div className="py-10 text-center text-muted">
              <p className="text-sm">{t('revModal.empty')}</p>
              <p className="text-xs text-muted mt-1">{t('revModal.emptyNote')}</p>
            </div>
          ) : (
            <ul className="divide-y divide-border">
              {snapshots.map((snap, idx) => {
                const isLatest = idx === 0;
                const isRolling = rollingBack === snap.revision;

                return (
                  <li key={snap.id || snap.revision} className="flex flex-col sm:flex-row sm:items-center justify-between gap-3 py-3 hover:bg-surface-2">
                    <div className="space-y-1 min-w-0">
                      <div className="flex flex-wrap items-center gap-x-3 gap-y-0.5">
                        <span className="text-sm font-medium text-foreground font-mono">{t('revModal.revisionLabel', { revision: snap.revision })}</span>
                        {isLatest && <span className="text-xs font-medium text-info">{t('revModal.latestBadge')}</span>}
                        <span className="text-sm text-muted">{snap.description || t('revModal.defaultDescription')}</span>
                      </div>
                      <div className="flex flex-wrap items-center gap-x-4 gap-y-1 text-xs text-muted">
                        <span className="tabular-nums">
                          {formatShape(snap.created_at, { time: 'second' }, localeTag)}
                        </span>
                        <span>{snap.created_by || t('revModal.system')}</span>
                        <span className="font-mono">{snap.checksum ? snap.checksum.slice(0, 12) : ''}...</span>
                      </div>
                    </div>

                    {!isLatest && canConfigure && (
                      <button
                        onClick={() => handleRollback(snap.revision)}
                        disabled={isRolling || rollingBack !== null}
                        className="flex items-center justify-center gap-1.5 h-8 rounded-md border border-border-strong px-3 text-sm font-medium text-warning hover:bg-surface-2 disabled:opacity-50 shrink-0"
                      >
                        {isRolling ? <CubeLoader className="h-3.5 w-3.5 animate-spin" /> : <RotateCcw className="h-3.5 w-3.5" />}
                        <span>{isRolling ? t('revModal.rollingBack') : t('revModal.rollbackBtn')}</span>
                      </button>
                    )}
                  </li>
                );
              })}
            </ul>
          )}
        </div>

        {/* Footer */}
        <div className="flex justify-end border-t border-border px-4 py-3">
          <button onClick={onClose} className="h-8 rounded-md border border-border-strong px-3 text-sm font-medium text-foreground hover:bg-surface-2">
            {t('revModal.close')}
          </button>
        </div>
      </div>
      {confirmEl}
    </div>
  );
}
