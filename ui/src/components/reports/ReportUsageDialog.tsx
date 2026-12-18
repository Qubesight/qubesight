// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// "This report is used": shown before a report that report alerts or scheduled deliveries point at is edited. Three answers: edit it,
// edit a copy (the original and its users stay as they are), or cancel.

import React, { useRef } from 'react';
import { AlertTriangle } from 'lucide-react';
import { useI18n } from '@/i18n';
import Button from '@/components/ui/Button';
import InfoHint from '@/components/ui/InfoHint';
import { useModalFocus } from '@/components/ui/useModalFocus';
import { usageLines, type ReportUsage } from './reportUsage';

const LIST_CAP = 6;

export default function ReportUsageDialog({ reportName, usage, onEdit, onCopy, onCancel }: { reportName: string; usage: ReportUsage; onEdit: () => void; onCopy: () => void; onCancel: () => void }) {
  const { t } = useI18n();
  const box = useRef<HTMLDivElement>(null);
  useModalFocus(box, true, onCancel, { bodySelector: '[data-confirm-body]', capture: true });
  const l = usageLines(usage, LIST_CAP);
  return (
    <div
      className="fixed inset-0 z-[10000] flex items-center justify-center qs-scrim p-4"
      role="dialog"
      aria-modal="true"
      aria-labelledby="qs-report-usage-title"
      data-testid="report-usage-dialog"
      onMouseDown={(e) => {
        if (e.target === e.currentTarget) onCancel();
      }}
    >
      <div ref={box} tabIndex={-1} className="w-full max-w-md rounded-lg border border-border bg-surface shadow-overlay outline-none" data-confirm-body>
        <div className="flex items-start gap-3 px-5 pt-5">
          <span className="mt-0.5 flex h-5 w-5 shrink-0 items-center justify-center text-muted"><AlertTriangle className="h-4 w-4" /></span>
          <div className="min-w-0 flex-1">
            <h3 id="qs-report-usage-title" className="inline-flex items-center gap-1.5 text-sm font-semibold text-foreground">
              {t('reportsPage.usage.title')}
              <InfoHint text={t('reportsPage.usage.hint')} testId="report-usage-info" />
            </h3>
            <p className="mt-1 truncate text-xs text-muted" title={reportName}>{reportName}</p>
            <ul className="mt-2 space-y-1 break-words text-xs text-foreground" data-testid="report-usage-list">
              {l.alerts.length > 0 && <li>{t('reportsPage.usage.alerts', { names: l.alerts.join(', ') })}</li>}
              {l.deliveries.length > 0 && <li>{t('reportsPage.usage.deliveries', { names: l.deliveries.join(', ') })}</li>}
              {l.more > 0 && <li className="text-muted">{t('reportsPage.usage.more', { n: l.more })}</li>}
            </ul>
          </div>
        </div>
        <div className="mt-5 flex justify-end gap-2 border-t border-border px-5 py-3">
          <Button size="sm" variant="secondary" autoFocus onClick={onCancel} data-testid="report-usage-cancel">{t('reportsPage.usage.cancel')}</Button>
          <Button size="sm" variant="secondary" onClick={onCopy} data-testid="report-usage-copy">{t('reportsPage.usage.copy')}</Button>
          <Button size="sm" variant="primary" onClick={onEdit} data-testid="report-usage-edit">{t('reportsPage.usage.edit')}</Button>
        </div>
      </div>
    </div>
  );
}
