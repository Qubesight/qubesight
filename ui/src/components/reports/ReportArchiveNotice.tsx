// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import { AlertCircle } from 'lucide-react';
import { useI18n } from '@/i18n';
import { fmtDateTime, fmtNum } from '@/lib/format';
import InfoHint from '@/components/ui/InfoHint';
import type { ArchiveUnreachable } from './reportSource';

const REASONS = ['timeout', 'refused', 'dns', 'tls', 'http'] as const;

/**
 * Red inline notice on the report when the archive store cannot be reached from the serving node: the result shows live data only.
 * The sentence is the owner-approved one (same wording in exports and scheduled e-mails); reason, node and time are in the (i) hint.
 */
export function ReportArchiveNotice({ info }: { info: ArchiveUnreachable | null }) {
  const { t, locale } = useI18n();
  if (!info) return null;
  const place = (locale === 'en' ? info.place_en || info.place : info.place) || info.endpoint || '?';
  const days = typeof info.days_unread === 'number' ? info.days_unread : 0;
  const reasonKey = REASONS.find(r => r === info.reason) ?? 'other';
  const hint = [
    t('reportsPage.archiveDown.hint', {
      reason: t(`reportsPage.archiveDown.reason.${reasonKey}`),
      node: info.node || '—',
      since: info.since ? fmtDateTime(info.since) : '—',
    }),
  ].join(' ');
  return (
    <div role="alert" data-testid="report-archive-unreachable" className="px-4 py-2 border-b flex items-center gap-2 text-xs shrink-0 bg-danger/10 border-danger/30 text-danger">
      <AlertCircle className="w-4 h-4 shrink-0" aria-hidden="true" />
      <span className="min-w-0 break-words [overflow-wrap:anywhere]">{t('reportsPage.archiveDown.text', { place, n: fmtNum(days) })}</span>
      <InfoHint text={hint} />
    </div>
  );
}
