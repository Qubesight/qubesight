// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import { useI18n } from '@/i18n';
import { ErrorBox, Panel, fmtNum, fmtTime, severityTone, useApi, useLoc, type Loc } from '../shared';
import DataTable from '@/components/ui/DataTable';
import EmptyState from '@/components/ui/EmptyState';
import InfoHint from '@/components/ui/InfoHint';
import { Kpi, KpiRow } from '@/components/ui/Kpi';
import MetaList from '@/components/ui/MetaList';
import StatusBadge from '@/components/ui/StatusBadge';
import { SkeletonPanel } from '@/components/ui/Skeleton';
import { fmtPct } from '@/lib/format';

interface Stat {
  key: string;
  title: Loc;
  success: number;
  failed: number;
  first_at: string | null;
  last_success: string | null;
  last_failure: string | null;
  median_interval_hours: number;
  typical_hour_utc: number;
  active_days: number;
  span_days: number;
}
interface Host {
  host: string;
  entries: number;
  first_day: string | null;
  last_day: string | null;
  days_covered: number;
  span_days: number;
  coverage_pct: number;
  last_entry_at: string | null;
}
interface Evidence {
  available: boolean;
  data_horizon: string | null;
  activities: Stat[];
  hosts: Host[];
  config_backups: Host[];
  params: { key: string; value: string; title: Loc; concerning: boolean }[];
  findings: { key: string; severity: string; title: Loc; detail: Loc }[];
}

/** Evidence of Guardium's own backup and archive activity, read from the restored ga_* tables. */
export default function GuardiumTab() {
  const { t } = useI18n();
  const loc = useLoc();
  const { data, error, reload } = useApi<Evidence>('/api/v1/assurance/guardium/backup');
  if (error && !data) return <ErrorBox error={error} onRetry={reload} />;
  if (!data) return <SkeletonPanel cards={0} rows={5} cols={8} testId="guardium-backup-skeleton" />;
  if (!data.available) return <EmptyState title={t('assurance.common.noData')} description={t('assurance.continuity.guardiumNone')} />;
  // Coverage: share of days with entries over the span; the badge carries the percentage, the days sit next to it.
  const coverageCell = (h: Host) => (
    <span className="inline-flex items-center gap-1.5 whitespace-nowrap">
      <StatusBadge tone={h.coverage_pct >= 90 ? 'ok' : h.coverage_pct >= 60 ? 'warn' : 'danger'} label={fmtPct(h.coverage_pct, 0)} />
      <span className="text-xs tabular-nums text-muted">{fmtNum(h.days_covered)}/{fmtNum(h.span_days)}</span>
    </span>
  );
  const hostCols = [
    { key: 'host', header: t('assurance.continuity.host'), render: (h: Host) => <span className="font-medium text-foreground whitespace-nowrap">{h.host}</span> },
    { key: 'entries', header: t('assurance.common.rows'), className: 'tabular-nums', render: (h: Host) => fmtNum(h.entries) },
    { key: 'cov', header: t('assurance.continuity.coverage'), render: coverageCell },
    { key: 'last_entry_at', header: t('assurance.common.last'), className: 'whitespace-nowrap text-xs text-muted', render: (h: Host) => fmtTime(h.last_entry_at) },
  ];
  const failed = data.activities.reduce((n, a) => n + (a.failed || 0), 0);
  const concerning = data.params.filter((p) => p.concerning).length;
  return (
    // Findings and activities full width, then per-host archive coverage, configuration backups and parameters in a grid.
    <div className="space-y-3" data-testid="guardium-backups">
      <div className="flex items-center gap-1.5 text-sm font-medium text-foreground">
        {t('assurance.continuity.guardiumActivities')}
        <InfoHint text={t('assurance.continuity.guardiumIntro')} testId="guardium-backups-intro" />
      </div>
      <KpiRow className="grid-cols-2 md:grid-cols-4">
        <Kpi compact label={t('assurance.continuity.guardiumActivities')} value={data.activities.length} />
        <Kpi compact label={t('assurance.common.failed')} value={fmtNum(failed)} tone={failed ? 'danger' : 'success'} />
        <Kpi compact label={t('assurance.continuity.guardiumHosts')} value={data.hosts.length} />
        <Kpi compact label={t('assurance.continuity.guardiumParams')} value={concerning} sub={t('assurance.continuity.review')} tone={concerning ? 'warning' : 'default'} />
      </KpiRow>
      {data.findings.length > 0 && (
        <Panel rule title={t('assurance.identity.findings')} bodyClassName="p-0">
          <DataTable
            dense
            rows={data.findings}
            rowKey={(f) => f.key}
            columns={[
              {
                key: 'what',
                header: t('assurance.identity.findings'),
                render: (f) => (
                  <div className="min-w-0 space-y-0.5">
                    <div className="flex flex-wrap items-center gap-1.5"><StatusBadge tone={severityTone(f.severity)} label={t(`assurance.severity.${f.severity}`)} /><span className="font-medium text-foreground">{loc(f.title)}</span></div>
                    <p className="text-xs text-muted">{loc(f.detail)}</p>
                  </div>
                ),
              },
            ]}
          />
        </Panel>
      )}
      <Panel rule title={t('assurance.continuity.guardiumActivities')} info={t('assurance.continuity.guardiumActivitiesHint')} bodyClassName="p-0">
        <DataTable
          dense
          rows={data.activities}
          emptyTitle={t('assurance.common.noData')}
          rowKey={(a) => a.key}
          columns={[
            { key: 'title', header: t('assurance.continuity.activity'), render: (a) => <span className="font-medium text-foreground">{loc(a.title)}</span> },
            { key: 'success', header: t('assurance.continuity.succeeded'), className: 'tabular-nums', render: (a) => fmtNum(a.success) },
            { key: 'failed', header: t('assurance.common.failed'), className: 'tabular-nums', render: (a) => (a.failed ? <StatusBadge tone="danger" label={fmtNum(a.failed)} /> : fmtNum(a.failed)) },
            { key: 'last_success', header: t('assurance.identity.lastSuccess'), className: 'whitespace-nowrap text-xs text-muted', render: (a) => fmtTime(a.last_success) },
            { key: 'last_failure', header: t('assurance.identity.lastFailed'), className: 'whitespace-nowrap text-xs text-muted', render: (a) => fmtTime(a.last_failure) },
            { key: 'cadence', header: t('assurance.continuity.cadence'), className: 'whitespace-nowrap', render: (a) => (a.median_interval_hours ? t('assurance.continuity.everyHours', { n: fmtNum(Math.round((a.median_interval_hours) * 10) / 10) }) : '—') },
            { key: 'typical', header: t('assurance.continuity.typicalHour'), className: 'whitespace-nowrap tabular-nums', render: (a) => `${String(a.typical_hour_utc).padStart(2, '0')}:00 UTC` },
            { key: 'active_days', header: t('assurance.continuity.activeDays'), className: 'tabular-nums', render: (a) => (a.span_days ? `${fmtNum(a.active_days)}/${fmtNum(a.span_days)}` : '—') },
          ]}
        />
      </Panel>
      <div className="grid grid-cols-1 xl:grid-cols-2 2xl:grid-cols-3 gap-3 items-start [&>*]:min-w-0">
        <Panel rule title={t('assurance.continuity.guardiumHosts')} info={t('assurance.continuity.guardiumHostsHint')} bodyClassName="p-0">
          <DataTable dense rows={data.hosts} emptyTitle={t('assurance.common.noData')} rowKey={(h) => h.host} columns={hostCols} />
        </Panel>
        <Panel rule title={t('assurance.continuity.guardiumConfig')} info={t('assurance.continuity.guardiumConfigHint')} bodyClassName="p-0">
          <DataTable dense rows={data.config_backups} emptyTitle={t('assurance.common.noData')} rowKey={(h) => h.host} columns={hostCols} />
        </Panel>
        <Panel rule className="xl:col-span-2 2xl:col-span-1" title={t('assurance.continuity.guardiumParams')} info={t('assurance.continuity.guardiumParamsHint')}>
          <MetaList
            layout="grid"
            items={data.params.map((p) => ({
              label: loc(p.title),
              value: (
                <span className="inline-flex items-center gap-1.5 whitespace-nowrap">
                  {/* Guardium writes an undefined value as the text "null" (older servers return it as is). */}
                  {p.value && p.value.trim().toLowerCase() !== 'null' ? p.value : <span className="italic text-muted">{t('assurance.continuity.notDefined')}</span>}
                  {p.concerning && <StatusBadge tone="warn" label={t('assurance.continuity.review')} />}
                </span>
              ),
            }))}
          />
        </Panel>
      </div>
    </div>
  );
}
