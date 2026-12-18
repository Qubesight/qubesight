// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useState, useEffect, useCallback, useRef } from 'react';
import { useModalFocus } from '@/components/ui/useModalFocus';
import {
  CheckCircle2,
  AlertCircle,
  X,
  PlusCircle,
  MinusCircle,
  FileEdit
} from 'lucide-react';
import { SkeletonRows } from '@/components/ui/Skeleton';
import { useI18n } from '@/i18n';
import { localizeApiBody } from '@/lib/apiError';

interface DiffItem {
  type: 'added' | 'removed' | 'modified' | 'unchanged';
  key: string;
  old_value?: unknown;
  new_value?: unknown;
  details?: string;
}

interface DiffResult {
  target_type: string;
  target_id: string;
  base_revision?: number;
  target_revision?: number;
  has_changes: boolean;
  added_count: number;
  removed_count: number;
  modified_count: number;
  items: DiffItem[];
  summary: string;
}

interface DetailedDiffModalProps {
  isOpen: boolean;
  onClose: () => void;
  targetType: 'group' | 'policy';
  targetID: string;
  title: string;
}

export default function DetailedDiffModal({
  isOpen,
  onClose,
  targetType,
  targetID,
  title,
}: DetailedDiffModalProps) {
  const { t } = useI18n();
  const [diff, setDiff] = useState<DiffResult | null>(null);
  const [loading, setLoading] = useState<boolean>(true);
  const [errorMsg, setErrorMsg] = useState<string | null>(null);

  const loadDiff = useCallback(async () => {
    setLoading(true);
    setErrorMsg(null);
    try {
      const res = await fetch(
        `/api/v1/guardium/diff?target_type=${encodeURIComponent(targetType)}&target_id=${encodeURIComponent(targetID)}`
      );
      if (!res.ok) {
        throw new Error(t('diffModal.errorFetch'));
      }
      const data = localizeApiBody(await res.json());
      setDiff(data);
    } catch (err: unknown) {
      const msg = err instanceof Error ? err.message : t('diffModal.errorLoad');
      setErrorMsg(msg);
    } finally {
      setLoading(false);
    }
  }, [targetType, targetID, t]);

  useEffect(() => {
    if (!isOpen || !targetID) return;
    loadDiff();
  }, [isOpen, targetID, loadDiff]);

const dialogRef = useRef<HTMLDivElement>(null);
useModalFocus(dialogRef, isOpen, onClose);
  if (!isOpen) return null;

  const typeCls = (ty: string) => (ty === 'added' ? 'text-success' : ty === 'removed' ? 'text-danger' : 'text-warning');
  return (
    <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/60 p-4" role="dialog" aria-modal="true" aria-label={t('diffModal.title')}>
      <div ref={dialogRef} tabIndex={-1} className="flex max-h-[85vh] w-full max-w-3xl flex-col rounded-lg border border-border bg-surface shadow-overlay outline-none">
        {/* Header */}
        <div className="flex items-center justify-between gap-3 border-b border-border-strong px-4 py-3">
          <div className="min-w-0">
            <h3 className="text-base font-medium text-foreground">{t('diffModal.title')}</h3>
            <p className="text-xs text-muted">
              {targetType === 'group' ? t('diffModal.entityGroup') : t('diffModal.entityPolicy')}: <span className="text-foreground font-mono">{title}</span>
            </p>
          </div>
          <button onClick={onClose} aria-label={t('diffModal.close')} title={t('diffModal.close')} className="rounded-md p-1.5 text-muted hover:bg-surface-2 hover:text-foreground">
            <X className="h-4 w-4" />
          </button>
        </div>

        {errorMsg && (
          <div className="mx-4 mt-3 flex items-center gap-2 rounded-lg border border-border px-3 py-2 text-sm text-danger" role="alert">
            <AlertCircle className="h-4 w-4 shrink-0" />
            <span>{errorMsg}</span>
          </div>
        )}

        {/* Content */}
        <div className="flex-1 overflow-y-auto p-4">
          {loading ? (
            <div role="status" aria-busy="true"><span className="sr-only">{t('diffModal.loading')}</span><SkeletonRows rows={5} cols={2} /></div>
          ) : !diff ? (
            <div className="text-center py-8 text-muted text-sm">{t('diffModal.noDiff')}</div>
          ) : !diff.has_changes ? (
            <div className="rounded-lg border border-border p-6 text-center">
              <CheckCircle2 className="mx-auto mb-2 h-6 w-6 text-success" />
              <p className="text-sm font-medium text-foreground">{t('diffModal.inSync')}</p>
              <p className="text-sm text-muted mt-1">{t('diffModal.inSyncNote')}</p>
            </div>
          ) : (
            <div className="space-y-3">
              {/* Summary: one container, hairline dividers */}
              <div className="grid grid-cols-3 divide-x divide-border-strong rounded-lg border border-border">
                <div className="px-3 py-2">
                  <span className="text-xs text-muted block">{t('diffModal.toAdd')}</span>
                  <span className="text-xl font-medium tabular-nums text-success">+{diff.added_count}</span>
                </div>
                <div className="px-3 py-2">
                  <span className="text-xs text-muted block">{t('diffModal.toRemove')}</span>
                  <span className="text-xl font-medium tabular-nums text-danger">-{diff.removed_count}</span>
                </div>
                <div className="px-3 py-2">
                  <span className="text-xs text-muted block">{t('diffModal.toModify')}</span>
                  <span className="text-xl font-medium tabular-nums text-warning">~{diff.modified_count}</span>
                </div>
              </div>

              <div>
                <h4 className="text-sm font-medium text-foreground border-b border-border-strong pb-2">
                  {t('diffModal.detailsTitle', { n: diff.items?.length || 0 })}
                </h4>
                <ul className="max-h-[45vh] overflow-y-auto divide-y divide-border">
                  {diff.items?.map((it, idx) => (
                    <li key={idx} className="flex items-start justify-between gap-3 py-2 text-sm">
                      <div className="flex items-start gap-2.5 min-w-0">
                        {it.type === 'added' ? (
                          <PlusCircle className="h-4 w-4 shrink-0 text-success mt-0.5" />
                        ) : it.type === 'removed' ? (
                          <MinusCircle className="h-4 w-4 shrink-0 text-danger mt-0.5" />
                        ) : (
                          <FileEdit className="h-4 w-4 shrink-0 text-warning mt-0.5" />
                        )}
                        <div className="min-w-0">
                          <div className="font-medium font-mono text-foreground break-all">{it.key}</div>
                          {it.details && <div className="text-muted mt-0.5 break-words">{it.details}</div>}
                        </div>
                      </div>
                      <span className={`text-xs font-medium shrink-0 ${typeCls(it.type)}`}>
                        {it.type === 'added' ? t('diffModal.badgeAdded') : it.type === 'removed' ? t('diffModal.badgeRemoved') : t('diffModal.badgeModified')}
                      </span>
                    </li>
                  ))}
                </ul>
              </div>
            </div>
          )}
        </div>

        {/* Footer */}
        <div className="flex justify-end border-t border-border px-4 py-3">
          <button onClick={onClose} className="h-8 rounded-md border border-border-strong px-3 text-sm font-medium text-foreground hover:bg-surface-2">
            {t('diffModal.close')}
          </button>
        </div>
      </div>
    </div>
  );
}
