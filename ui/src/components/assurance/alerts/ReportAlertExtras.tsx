// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Report-alert part of the alert detail: "Open report" (with the snapshot's filters and the exact evaluated range) and the first rows the
// alert carries. Draws nothing for other alert kinds; only links into /reports?.

import React from 'react';
import { useI18n } from '@/i18n';
import { useColumnLabel } from '@/components/reports/InlineCreateReport';
import { BtnLink } from '../shared';

export default function ReportAlertExtras({ evidence }: { evidence: Record<string, unknown> | null | undefined }) {
  const { t } = useI18n();
  const { label: columnLabel } = useColumnLabel(); // sample headers in the UI language, like the report table (FB6)
  const href = typeof evidence?.open_href === 'string' ? evidence.open_href : '';
  if (!evidence || evidence.report_alert_id === undefined || !href.startsWith('/reports?')) return null;
  const cols = Array.isArray(evidence.sample_columns) ? (evidence.sample_columns as unknown[]).map(String) : [];
  const rows = Array.isArray(evidence.sample_data) ? (evidence.sample_data as unknown[][]) : [];
  return (
    <div className="space-y-2" data-testid="report-alert-extras">
      <BtnLink href={href} testId="report-alert-open">{t('reportAlert.detail.open')}</BtnLink>
      {rows.length > 0 && (
        <div className="overflow-x-auto rounded-lg border border-border/60">
          <p className="px-2 pt-1.5 text-xs font-medium text-muted">{t('reportAlert.detail.rowsTitle')}</p>
          <table className="w-full text-xs">
            <thead>
              <tr className="text-left text-muted">{cols.map((c) => <th key={c} className="px-2 py-1 font-medium whitespace-nowrap">{columnLabel(c)}</th>)}</tr>
            </thead>
            <tbody>
              {rows.map((r, i) => (
                <tr key={i} className="border-t border-border/50">
                  {r.map((v, j) => <td key={j} className="px-2 py-1 align-top break-all">{String(v ?? '')}</td>)}
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </div>
  );
}
