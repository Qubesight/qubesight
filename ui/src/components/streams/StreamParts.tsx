// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Pieces shared by the cloud connector tabs (Event Hub, Kinesis, CloudWatch Logs): the tab toolbar, the result notice, the guided empty
// state and the connection / worker status badges. Each tab keeps its own list, form and API calls; only the frame is common so the three
// tabs look and behave the same.

import React from 'react';
import { Plus, RefreshCw, X } from 'lucide-react';
import { useI18n } from '@/i18n';
import Button from '@/components/ui/Button';
import Toolbar from '@/components/ui/Toolbar';
import InfoHint from '@/components/ui/InfoHint';
import AdminOnlyNote from '@/components/ui/AdminOnlyNote';
import StatusBadge, { statusTone } from '@/components/ui/StatusBadge';
import Stepper, { type StepDef } from '@/components/ui/Stepper';

export type StreamNs = 'eventhub' | 'kinesis' | 'cwl';
export type Notice = { type: 'success' | 'error' | 'info'; message: string };

/** Status code from the API -> key under `<ns>.status` (Event Hub alone reports connected_no_metadata). */
const STATUS_KEYS: Record<string, string> = {
  connected: 'connected',
  connected_no_metadata: 'connectedNoMetadata',
  failed: 'failed',
  paused_license: 'pausedLicense',
  paused: 'paused',
};

/** Connection status of an integration as a badge. */
export function ConnectionBadge({ ns, status }: { ns: StreamNs; status: string }) {
  const { t } = useI18n();
  const key = STATUS_KEYS[status] ?? 'unknown';
  return <StatusBadge tone={key === 'unknown' ? 'neutral' : statusTone(status)} label={t(`${ns}.status.${key}`)} />;
}

/** What the worker does with the integration right now (reading, held after an access error, paused without a licence, disabled). */
export function WorkerBadge({ ns, enabled, status }: { ns: 'eventhub' | 'kinesis'; enabled: boolean; status: string }) {
  const { t } = useI18n();
  if (!enabled) return <StatusBadge tone="neutral" label={t(`${ns}.card.disabledStatus`)} />;
  if (status === 'paused_license') return <StatusBadge tone="warn" label={t(`${ns}.status.pausedLicense`)} />;
  // Kinesis holds reading after an access error instead of retrying in a tight loop.
  if (ns === 'kinesis' && status === 'failed') return <StatusBadge tone="danger" label={t('kinesis.card.onHold')} />;
  return <StatusBadge tone="ok" label={t(`${ns}.card.listening`)} />;
}

/**
 * Tab toolbar: one-line purpose with its explanation behind (i), Refresh, and the single primary "New integration". The primary is left out
 * while the list is empty because the empty state carries the same action.
 */
export function StreamToolbar({
  ns,
  guide,
  loading,
  onRefresh,
  onNew,
  canEdit,
  canConfigure,
  showNew,
}: {
  ns: StreamNs;
  guide: string;
  loading: boolean;
  onRefresh: () => void;
  onNew: () => void;
  canEdit: boolean;
  canConfigure: boolean;
  showNew: boolean;
}) {
  const { t } = useI18n();
  return (
    <Toolbar
      testId={`${ns}-toolbar`}
      meta={
        <span className="inline-flex items-center gap-1 whitespace-normal text-sm text-muted">
          {t(`${ns}.subtitle`)}
          <InfoHint text={t(`${ns}.info`)} guide={guide} />
        </span>
      }
      actions={
        <>
          <Button variant="secondary" size="sm" onClick={onRefresh} disabled={loading}>
            <RefreshCw className={`h-3.5 w-3.5 ${loading ? 'animate-spin' : ''}`} aria-hidden="true" />
            {t('common.refresh')}
          </Button>
          {canEdit && showNew ? (
            <Button variant="primary" size="sm" onClick={onNew} data-testid={`${ns}-new`}>
              <Plus className="h-3.5 w-3.5" aria-hidden="true" />
              {t(`${ns}.actions.newIntegration`)}
            </Button>
          ) : !canConfigure ? (
            <AdminOnlyNote />
          ) : null}
        </>
      }
    />
  );
}

/** Result of the last action (save, test, delete). Errors are alerts, the rest status lines. */
export function StreamNotice({ notice, onClose }: { notice: Notice | null; onClose: () => void }) {
  const { t } = useI18n();
  if (!notice) return null;
  const tone = notice.type === 'success' ? 'border-success/40 text-success' : notice.type === 'error' ? 'border-danger/40 text-danger' : 'border-info/40 text-info';
  return (
    <div role={notice.type === 'error' ? 'alert' : 'status'} className={`flex items-center justify-between gap-2 rounded-md border px-3 py-2 text-xs font-medium ${tone}`}>
      <span className="min-w-0 break-words">{notice.message}</span>
      <button type="button" onClick={onClose} className="shrink-0 cursor-pointer" aria-label={t('common.close')}>
        <X className="h-3.5 w-3.5" aria-hidden="true" />
      </button>
    </div>
  );
}

/** Guided empty state: what to prepare on the cloud side, then the one primary action. */
export function StreamEmpty({
  icon: Icon,
  title,
  steps,
  testId,
  action,
}: {
  icon: React.ElementType;
  title: string;
  steps: StepDef[];
  testId: string;
  action?: React.ReactNode;
}) {
  return (
    <div className="mx-auto w-full max-w-2xl rounded-lg border border-dashed border-border-strong bg-surface p-6" data-empty-state="">
      <div className="mb-4 flex items-center gap-2">
        <Icon className="h-5 w-5 text-muted" aria-hidden="true" />
        <h3 className="text-sm font-medium text-foreground">{title}</h3>
      </div>
      <Stepper steps={steps} testId={testId} />
      {action && <div className="mt-5 flex justify-center">{action}</div>}
    </div>
  );
}

/** Two-line name cell: the integration name and, below it, the last test / licence detail line. */
export function NameCell({ name, detail, failed, children }: { name: string; detail?: string; failed?: boolean; children?: React.ReactNode }) {
  return (
    <div className="min-w-0 max-w-[22rem]">
      {children}
      <p className="truncate text-sm font-medium text-foreground" title={name}>
        {name}
      </p>
      {detail && (
        <p className={`truncate text-xs ${failed ? 'text-danger' : 'text-muted'}`} title={detail}>
          {detail}
        </p>
      )}
    </div>
  );
}
