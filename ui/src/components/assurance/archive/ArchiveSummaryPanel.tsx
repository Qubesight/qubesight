// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Immutable archive -> summary: how many days are read from the table and how many from the archive, which days are missing in the table, which months the
// disk guard may not drop and why, the days that exist only in the archive (single-copy exposure), the duplicate keys found in locked files, and the
// positioning line (company S3 first, product-managed archive for all-in-one installs, can be moved later: link to the move card when it exists).

import React from 'react';
import { useI18n } from '@/i18n';
import { Card, CardHeader } from '@/components/ui/Card';
import DataTable from '@/components/ui/DataTable';
import InfoHint from '@/components/ui/InfoHint';
import { Kpi, KpiRow } from '@/components/ui/Kpi';
import Notice from '@/components/ui/Notice';
import StatusBadge from '@/components/ui/StatusBadge';
import { ErrorBox, fmtNum, fmtTime, useApi } from '../shared';
import { ARCHIVE_MOVE_ANCHOR, COLD_BASE, dayLabel, monthLabel, type ColdArchiveSummary, type ColdDupDay, type ColdSummaryMonth, type ColdUnprovenDay, isZeroTime } from './types';

export default function ArchiveSummaryPanel({ reloadKey = 0, moveCardAnchor = ARCHIVE_MOVE_ANCHOR }: { reloadKey?: number; moveCardAnchor?: string }) {
  const { t, locale } = useI18n();
  const sum = useApi<ColdArchiveSummary>(`${COLD_BASE}/summary?k=${reloadKey}`, 120000);
  const tr = (a?: string, en?: string) => (locale === 'en' && en) || a || '';
  if (sum.loading && !sum.data) return null;
  if (sum.error && !sum.data) return <ErrorBox error={sum.error} onRetry={sum.reload} />;
  const s = sum.data;
  if (!s) return null;
  const missing = s.missing_days;
  const blocked = s.months.filter((m) => !m.eligible);
  const unproven = s.unproven_days ?? [];
  // The API caps the list (100); unproven_total is the true count (absent on an older server: the list length).
  const unprovenTotal = Math.max(s.unproven_total ?? unproven.length, unproven.length);
  const moveExists = typeof document !== 'undefined' && !!document.getElementById(moveCardAnchor);
  return (
    <Card testId="coldtier-summary">
      <CardHeader title={t('assurance.coldtier.summary.title')} info={t('assurance.coldtier.summary.info')} />
      <div className="space-y-3 p-4">
        <KpiRow className="grid-cols-2 lg:grid-cols-4" testId="coldtier-summary-kpis">
          <Kpi label={t('assurance.coldtier.summary.fromTable')} value={s.days_from_table} sub={t('assurance.coldtier.summary.ofDays', { n: fmtNum(s.days_total) })} hint={t('assurance.coldtier.summary.fromTableHint')} testId="coldtier-summary-table" />
          <Kpi label={t('assurance.coldtier.summary.fromArchive')} value={s.days_from_archive} hint={t('assurance.coldtier.summary.fromArchiveHint')} testId="coldtier-summary-archive" />
          <Kpi label={t('assurance.coldtier.summary.missing')} value={missing} tone={missing > 0 ? 'warning' : 'default'} hint={t('assurance.coldtier.summary.missingHint')} testId="coldtier-summary-missing" />
          <Kpi label={t('assurance.coldtier.summary.notEligible')} value={s.months_not_eligible} tone={s.months_not_eligible > 0 ? 'warning' : 'default'} hint={t('assurance.coldtier.summary.notEligibleHint')} testId="coldtier-summary-months" />
        </KpiRow>
        {s.single_copy.warn && (
          <Notice tone="danger" role="alert" testId="coldtier-single-copy">
            <b className="font-medium">{t('assurance.coldtier.summary.onlyInArchive', { n: fmtNum(s.single_copy.days) })}</b> {tr(s.single_copy.text, s.single_copy.text_en)}
          </Notice>
        )}
        {!s.single_copy.warn && s.single_copy.days > 0 && (
          <Notice tone="info" size="xs" testId="coldtier-single-copy-info">
            {t(s.single_copy.offsite_configured ? 'assurance.coldtier.summary.onlyInArchiveOffsite' : 'assurance.coldtier.summary.onlyInArchiveManaged', { n: fmtNum(s.single_copy.days) })}
          </Notice>
        )}
        <p className="text-xs text-muted" data-testid="coldtier-position" data-move-anchor={moveCardAnchor}>
          {tr(s.position, s.position_en)}{' '}
          {moveExists && (
            <a className="text-primary underline" href={`#${moveCardAnchor}`} data-testid="coldtier-position-move">
              {t('assurance.coldtier.summary.moveLink')}
            </a>
          )}
        </p>
        {blocked.length > 0 && (
          <div data-testid="coldtier-summary-blocked">
            <p className="mb-1 flex items-center gap-1 text-xs font-medium text-foreground">
              {t('assurance.coldtier.summary.blockedTitle')} <InfoHint text={t('assurance.coldtier.summary.blockedHint')} />
            </p>
            <DataTable<ColdSummaryMonth>
              dense
              rows={blocked}
              rowKey={(m) => m.month}
              columns={[
                { key: 'month', header: t('assurance.coldtier.summary.colMonth'), render: (m) => <span className="font-mono">{monthLabel(m.month)}</span> },
                { key: 'rows', header: t('assurance.coldtier.summary.colRows'), className: 'text-right', render: (m) => fmtNum(m.rows) },
                { key: 'why', header: t('assurance.coldtier.summary.colWhy'), render: (m) => <span className="block max-w-[520px] break-words text-xs">{tr(m.why, m.why_en)}</span> },
              ]}
            />
          </div>
        )}
        {unproven.length > 0 && (
          <div data-testid="coldtier-unproven">
            <p className="mb-1 flex items-center gap-1 text-xs font-medium text-foreground">
              {unprovenTotal > unproven.length
                ? t('assurance.coldtier.summary.unprovenTitleCapped', { shown: fmtNum(unproven.length), n: fmtNum(unprovenTotal) })
                : t('assurance.coldtier.summary.unprovenTitle', { n: fmtNum(unprovenTotal) })}{' '}
              <InfoHint text={t('assurance.coldtier.summary.unprovenHint')} />
            </p>
            <div className="max-h-44 overflow-y-auto">
              <DataTable<ColdUnprovenDay>
                dense
                rows={unproven}
                rowKey={(u) => u.day}
                columns={[
                  { key: 'day', header: t('assurance.coldtier.restore.colDay'), render: (u) => <span className="font-mono">{dayLabel(u.day)}</span> },
                  { key: 'why', header: t('assurance.coldtier.summary.colWhy'), render: (u) => <span className="block max-w-[520px] break-words text-xs">{tr(u.reason, u.reason_en)}</span> },
                  { key: 'at', header: t('assurance.coldtier.summary.colChecked'), render: (u) => (isZeroTime(u.verified_at) ? '—' : fmtTime(u.verified_at as string)) },
                ]}
              />
            </div>
          </div>
        )}
        {s.duplicates.length > 0 && (
          <div data-testid="coldtier-duplicates">
            <p className="mb-1 flex items-center gap-1 text-xs font-medium text-foreground">
              {t('assurance.coldtier.summary.dupTitle')} <InfoHint text={t('assurance.coldtier.summary.dupHint')} />
            </p>
            <DataTable<ColdDupDay>
              dense
              rows={s.duplicates}
              rowKey={(d) => d.day}
              columns={[
                { key: 'day', header: t('assurance.coldtier.restore.colDay'), render: (d) => <span className="font-mono">{dayLabel(d.day)}</span> },
                { key: 'n', header: t('assurance.coldtier.summary.dupRows'), className: 'text-right', render: (d) => <StatusBadge tone="warn" label={fmtNum(d.dup_rows)} /> },
                { key: 'kind', header: t('assurance.coldtier.summary.dupKind'), render: (d) => t('assurance.coldtier.summary.dupKindText', { same: fmtNum(d.same_content), versions: fmtNum(d.versions) }) },
                { key: 'cause', header: t('assurance.coldtier.summary.dupCause'), render: (d) => <span className="block max-w-[520px] break-words text-xs">{tr(d.cause, d.cause_en)}</span> },
              ]}
            />
          </div>
        )}
      </div>
    </Card>
  );
}
