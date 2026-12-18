// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useState, useEffect, useRef } from 'react';
import { useModalFocus } from '@/components/ui/useModalFocus';
import { createPortal } from 'react-dom';
import {
  X,
  AlertTriangle,
  CheckCircle2,
  ArrowDownLeft,
  } from 'lucide-react';
import { CubeLoader } from '@/components/ui/CubeLoader';
import { SkeletonRows } from '@/components/ui/Skeleton';
import { useI18n } from '@/i18n';
import { useConfigAccess } from '@/components/shell/useConfigAccess';
import AdminOnlyNote from '@/components/ui/AdminOnlyNote';

export interface DriftResolutionModalProps {
  open: boolean;
  onClose: () => void;
  entityName: string;
  entityId?: string | number;
  driftData: any;
  loading?: boolean;
  onResolve: (action: 'USE_GUARDIUM' | 'USE_QUBESIGHT') => Promise<void>;
  /** When given, a "Detailed diff" button is shown at the bottom (one "Compare with CM" button per row; the detailed diff opens from here). */
  onShowDetails?: () => void;
}

export default function DriftResolutionModal({
  open,
  onClose,
  entityName,
  entityId,
  driftData,
  loading = false,
  onResolve,
  onShowDetails,
}: DriftResolutionModalProps) {
  const { t } = useI18n();
  // Resolving drift changes the mirror/Guardium: admin-only (the server returns 403 for analyst/DBA).
  const { canConfigure } = useConfigAccess();
  const [resolvingAction, setResolvingAction] = useState<'USE_GUARDIUM' | 'USE_QUBESIGHT' | null>(null);
  const [resolveError, setResolveError] = useState<string | null>(null);
  const [mounted, setMounted] = useState(false);

  useEffect(() => setMounted(true), []);

  useEffect(() => {
    if (!open) return;
    const orig = document.body.style.overflow;
    document.body.style.overflow = 'hidden';
    return () => {
      document.body.style.overflow = orig;
    };
  }, [open]);

const dialogRef = useRef<HTMLDivElement>(null);
useModalFocus(dialogRef, open && mounted, onClose, { dismissible: !resolvingAction });
  if (!mounted || !open) return null;

  const handleResolve = async (action: 'USE_GUARDIUM' | 'USE_QUBESIGHT') => {
    setResolvingAction(action);
    setResolveError(null);
    try {
      await onResolve(action);
      onClose();
    } catch (err: any) {
      setResolveError(err?.message || t('driftModal.resolveErrorFallback'));
    } finally {
      setResolvingAction(null);
    }
  };

  const hasDrift = driftData?.has_drift === true;
  const policyQubesightRuleCount = driftData?.qubesight_rule_count ?? (Array.isArray(driftData?.qubesight_rules) ? driftData.qubesight_rules.length : 0);
  const policyGuardiumRuleCount = driftData?.guardium_rule_count ?? (Array.isArray(driftData?.guardium_rules) ? driftData.guardium_rules.length : 0);
  const diffDetails: string[] = driftData?.diff_details || driftData?.differences || [];

  return createPortal(
    <div className="fixed inset-0 z-[9999] flex items-center justify-center p-4 bg-black/60">
      <div
        className="absolute inset-0"
        onClick={resolvingAction ? undefined : onClose}
        aria-hidden
      />
      <div
        ref={dialogRef}
        tabIndex={-1}
        role="dialog"
        aria-modal="true"
        aria-label={t('driftModal.titlePolicy')}
        className="relative w-full max-w-3xl bg-surface border border-border rounded-lg shadow-overlay flex flex-col max-h-[90vh] overflow-hidden z-10"
      >
        {/* Header */}
        <div className="flex items-start justify-between gap-4 px-4 py-3 border-b border-border-strong">
          <div className="min-w-0">
            <h2 className="text-base font-medium text-foreground">{t('driftModal.titlePolicy')}</h2>
            <p className="text-xs text-muted mt-0.5">
              {t('driftModal.entityLabel')} <span className="text-foreground font-medium">{entityName}</span>
              {entityId && <span className="font-mono"> · {t('driftModal.idLabel', { id: entityId })}</span>}
            </p>
          </div>
          <button
            onClick={onClose}
            disabled={!!resolvingAction}
            aria-label={t('driftModal.close')}
            title={t('driftModal.close')}
            className="rounded-md p-1.5 text-muted hover:text-foreground hover:bg-surface-2 disabled:opacity-40"
          >
            <X className="w-4 h-4" />
          </button>
        </div>

        {/* Content Body */}
        <div className="px-4 py-4 overflow-y-auto custom-scrollbar flex-1 space-y-4">
          {loading ? (
            <div role="status" aria-busy="true"><span className="sr-only">{t('driftModal.loading')}</span><SkeletonRows rows={5} cols={2} /></div>
          ) : !driftData ? (
            <div className="py-12 text-center text-muted text-sm">
              {t('driftModal.noData')}
            </div>
          ) : (
            <>
              {/* Status */}
              {!hasDrift ? (
                <div className="flex items-start gap-3">
                  <CheckCircle2 className="w-4 h-4 text-success shrink-0 mt-0.5" />
                  <div>
                    <h3 className="text-sm font-medium text-success">{t('driftModal.inSyncTitle')}</h3>
                    <p className="text-sm text-muted mt-0.5">{driftData.message || t('driftModal.inSyncMessage')}</p>
                  </div>
                </div>
              ) : (
                <div className="flex items-start gap-3">
                  <AlertTriangle className="w-4 h-4 text-warning shrink-0 mt-0.5" />
                  <div>
                    <h3 className="text-sm font-medium text-warning">{t('driftModal.driftTitle')}</h3>
                    <p className="text-sm text-muted mt-0.5">{driftData.message || t('driftModal.driftMessage')}</p>
                  </div>
                </div>
              )}

              {/* Policy Drift View */}
              <div className="space-y-3">
                <div className="grid grid-cols-2 divide-x divide-border-strong rounded-lg border border-border">
                  <div className="px-3 py-2">
                    <span className="text-xs text-muted block">{t('driftModal.qsRuleCount')}</span>
                    <span className="text-xl font-medium tabular-nums text-foreground">{policyQubesightRuleCount}</span>
                  </div>
                  <div className="px-3 py-2">
                    <span className="text-xs text-muted block">{t('driftModal.cmRuleCount')}</span>
                    <span className="text-xl font-medium tabular-nums text-foreground">{policyGuardiumRuleCount}</span>
                  </div>
                </div>

                {diffDetails.length > 0 && (
                  <div>
                    <h4 className="text-sm font-medium text-foreground border-b border-border-strong pb-2">
                      {t('driftModal.detailedDiffs', { n: diffDetails.length })}
                    </h4>
                    <ul className="max-h-48 overflow-y-auto custom-scrollbar divide-y divide-border">
                      {diffDetails.map((diff: string, idx: number) => (
                        <li key={idx} className="text-sm py-1.5 text-foreground flex items-start gap-2">
                          <span className="w-1.5 h-1.5 rounded-full bg-warning shrink-0 mt-2" />
                          <span className="break-words min-w-0">{diff}</span>
                        </li>
                      ))}
                    </ul>
                  </div>
                )}
              </div>

              {resolveError && (
                <div className="px-3 py-2 rounded-lg border border-border text-danger text-sm flex items-center gap-2" role="alert">
                  <AlertTriangle className="w-4 h-4 text-danger shrink-0" />
                  <span>{resolveError}</span>
                </div>
              )}

              {/* Resolution: direct sync from Guardium into the DB */}
              <div className="pt-3 border-t border-border-strong">
                <h4 className="text-sm font-medium text-foreground mb-2">{t('driftModal.syncSectionTitle')}</h4>
                <div className="flex flex-col sm:flex-row sm:items-center justify-between gap-4">
                  <div className="space-y-1 max-w-lg">
                    <p className="text-sm text-foreground font-medium">{t('driftModal.syncFromGuardiumTitle')}</p>
                    <p className="text-sm text-foreground">{t('driftModal.syncFromGuardiumDesc')}</p>
                    <p className="text-xs text-muted leading-relaxed">{t('driftModal.syncFromGuardiumNote')}</p>
                  </div>

                  {canConfigure ? <button
                    onClick={() => handleResolve('USE_GUARDIUM')}
                    disabled={!!resolvingAction}
                    className="shrink-0 h-8 px-3 rounded-md text-sm font-medium bg-primary hover:bg-primary-hover text-primary-foreground flex items-center justify-center gap-2 disabled:opacity-50 cursor-pointer"
                  >
                    {resolvingAction === 'USE_GUARDIUM' ? (
                      <>
                        <CubeLoader className="w-4 h-4 animate-spin" />
                        <span>{t('driftModal.syncingFromGuardium')}</span>
                      </>
                    ) : (
                      <>
                        <ArrowDownLeft className="w-4 h-4" />
                        <span>{t('driftModal.syncFromGuardiumBtn')}</span>
                      </>
                    )}
                  </button> : <AdminOnlyNote className="shrink-0" />}
                </div>
              </div>
            </>
          )}
        </div>

        {/* Footer */}
        <div className="flex items-center justify-between px-4 py-3 border-t border-border text-sm">
          {onShowDetails ? (
            <button
              type="button"
              onClick={onShowDetails}
              disabled={!!resolvingAction}
              className="h-8 px-3 rounded-md border border-border-strong hover:bg-surface-2 text-foreground font-medium cursor-pointer disabled:opacity-40"
              data-testid="drift-show-details"
            >
              {t('driftModal.showDetails')}
            </button>
          ) : (
            <span />
          )}
          <button
            onClick={onClose}
            disabled={!!resolvingAction}
            className="h-8 px-3 rounded-md border border-border-strong hover:bg-surface-2 text-foreground font-medium cursor-pointer"
          >
            {t('driftModal.close')}
          </button>
        </div>
      </div>
    </div>,
    document.body
  );
}
