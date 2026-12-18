// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useState } from 'react';
import { useI18n } from '@/i18n';
import { SkeletonPanel } from '@/components/ui/Skeleton';
import { ErrorBox, Modal, Panel, fmtNum, fmtTime, useApi, Btn } from '../shared';
import { fmtShortTime, fmtDay } from '@/lib/format';
import { Kpi, KpiRow } from '@/components/ui/Kpi';
import DataTable from '@/components/ui/DataTable';
import MetaList from '@/components/ui/MetaList';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import BarList from '@/components/charts/BarList';
import { Notice } from '../identity/Compact';
import ObjectAccess from './ObjectAccess';
import { useSubTab } from '@/components/shell/SubTabs';
import { FIT_COL, FitPanel } from '../fit';
import { CountBadge, DESTRUCTIVE_OPS, LevelBadge, OpBadge, SourceBadge } from './badges';
import { LEVELS, SOURCES, type SensitiveOverview } from './types';

// Two views selected with ?sub= (shared with deep links): the summary and the recent writes/deletes on critical objects.
const SUBS = ['summary', 'critical'];

export interface CatalogPreset {
  level?: string;
  source?: string;
}

export default function OverviewTab({ onGoCatalog }: { onGoCatalog: (preset: CatalogPreset) => void }) {
  const { t } = useI18n();
  const [sub, setSub] = useSubTab(SUBS);
  const { data, loading, error, reload } = useApi<SensitiveOverview>('/api/v1/assurance/sensitive/overview?days=30');
  const [obj, setObj] = useState<{ db: string; name: string } | null>(null);
  if (loading && !data) return <SkeletonPanel cards={4} rows={6} cols={5} testId="sensitive-overview-skeleton" />;
  if (error && !data) return <ErrorBox error={error} onRetry={reload} />;
  if (!data) return null;
  const sources = SOURCES.filter((x) => (data.by_source?.[x] || 0) > 0);
  const objName = (db: string, o: string) => `${db ? `${db}.` : ''}${o}`;
  return (
    <div className={FIT_COL}>
      <SegmentedFilter
        label={t('assurance.sensitive.viewLabel')}
        value={sub}
        onChange={setSub}
        testId="sensitive-overview-subtabs"
        options={[
          { id: 'summary', label: t('assurance.sensitive.subSummary') },
          { id: 'critical', label: t('assurance.sensitive.recentCritical'), count: data.recent_critical.length },
        ]}
      />
      {sub === 'summary' && (
        <>
          {data.total === 0 && <Notice>{t('assurance.sensitive.emptyCatalog')}</Notice>}
          <KpiRow className="shrink-0 grid-cols-2 md:grid-cols-3 xl:grid-cols-6" testId="sensitive-overview-kpis">
            <Kpi compact label={t('assurance.sensitive.total')} hint={`${t('assurance.sensitive.intro')} ${t('assurance.sensitive.introMore')}`} value={fmtNum(data.total)} onClick={() => onGoCatalog({})} />
            {/* The four levels share one tile; each chip opens the Catalog filtered to that level. */}
            <Kpi
              compact
              className="col-span-2"
              label={t('assurance.sensitive.colLevel')}
              testId="sensitive-kpi-levels"
              value={
                <span className="grid grid-cols-2 2xl:grid-cols-4 gap-x-3 gap-y-1.5 text-sm font-normal">
                  {LEVELS.map((l) => (
                    <button
                      key={l}
                      type="button"
                      onClick={() => onGoCatalog({ level: l })}
                      data-testid={`sensitive-kpi-${l}`}
                      className="inline-flex items-center gap-1.5 rounded px-1 -mx-1 hover:bg-surface-2 focus-visible:outline focus-visible:outline-2 focus-visible:outline-primary"
                    >
                      <LevelBadge level={l} />
                      <span className="font-medium tabular-nums text-foreground">{fmtNum(data.by_level[l] || 0)}</span>
                    </button>
                  ))}
                </span>
              }
            />
            <Kpi compact label={t('assurance.sensitive.manual')} hint={t('assurance.sensitive.manualHint')} value={fmtNum(data.manual)} onClick={() => onGoCatalog({ source: 'manual' })} />
            <Kpi compact label={t('assurance.sensitive.monitored')} hint={t('assurance.sensitive.monitoredHint')} value={fmtNum(data.monitored_30d)} tone="success" />
            <Kpi compact label={t('assurance.sensitive.silent')} hint={t('assurance.sensitive.silentHint')} value={fmtNum(data.silent_30d)} tone={data.silent_30d > 0 ? 'warning' : 'default'} />
          </KpiRow>
          <div className="shrink-0 grid grid-cols-1 xl:grid-cols-3 gap-3">
            <Panel rule title={t('assurance.sensitive.byLabel')} info={t('assurance.sensitive.byLabelHint')} bodyClassName="p-3">
              {Object.keys(data.by_label).length === 0 ? (
                <span className="text-sm text-muted">{t('assurance.common.noData')}</span>
              ) : (
                <BarList
                  rowHeight={26}
                  items={Object.entries(data.by_label)
                    .sort((a, b) => b[1] - a[1])
                    .slice(0, 6)
                    .map(([k, n]) => ({ key: k, label: k, value: n }))}
                  format={fmtNum}
                />
              )}
              {sources.length > 0 && (
                <div className="mt-2 pt-2 border-t border-border flex flex-wrap items-center gap-2" data-testid="sensitive-by-source">
                  <span className="text-xs text-muted">{t('assurance.sensitive.bySource')}</span>
                  {sources.map((x) => (
                    <SourceBadge key={x} source={x} count={data.by_source?.[x] || 0} />
                  ))}
                </div>
              )}
            </Panel>
            <Panel
              rule
              title={t('assurance.sensitive.opsTitle')}
              info={t('assurance.sensitive.opsHint')}
              className="xl:col-span-2"
              bodyClassName="p-3"
              actions={<MetaList items={[{ label: t('assurance.sensitive.horizon'), hint: t('assurance.sensitive.horizonHint'), value: fmtTime(data.data_horizon) }]} />}
            >
              {data.ops_breakdown.length === 0 ? (
                <span className="text-sm text-muted">{t('assurance.common.noData')}</span>
              ) : (
                <BarList rowHeight={26} labelClassName="font-mono" items={data.ops_breakdown.slice(0, 6).map((o) => ({ key: o.name, label: o.name, value: o.count }))} format={fmtNum} />
              )}
            </Panel>
          </div>
          <div className="grid grid-cols-1 xl:grid-cols-[minmax(0,5fr)_minmax(0,6fr)] gap-3 fit:flex-1 fit:min-h-[220px] fit:grid-rows-[minmax(0,1fr)]">
            <FitPanel title={t('assurance.sensitive.topUsers')} info={t('assurance.sensitive.topUsersHint')} testId="sensitive-top-users">
              <DataTable
                dense
                rows={data.top_users}
                emptyTitle={t('assurance.common.noData')}
                rowKey={(u) => u.user}
                columns={[
                  { key: 'user', header: t('assurance.sensitive.colUser'), render: (u) => <span className="font-medium">{u.user || '—'}</span> },
                  { key: 'events', header: t('assurance.sensitive.colEvents'), className: 'text-right tabular-nums', headerClassName: 'text-right', render: (u) => fmtNum(u.events) },
                  { key: 'objects', header: t('assurance.sensitive.colObjects'), className: 'text-right tabular-nums', headerClassName: 'text-right', render: (u) => fmtNum(u.objects) },
                  {
                    key: 'ops',
                    header: t('assurance.sensitive.colOps'),
                    render: (u) => (
                      <span className="flex flex-wrap gap-1">
                        {Object.entries(u.ops)
                          .filter(([, n]) => n > 0)
                          .sort((a, b) => b[1] - a[1])
                          .slice(0, 4)
                          .map(([op, n]) => (
                            <OpBadge key={op} op={op} count={n} />
                          ))}
                      </span>
                    ),
                  },
                  { key: 'failed', header: t('assurance.sensitive.colFailed'), className: 'text-right', headerClassName: 'text-right', render: (u) => <CountBadge n={u.failed} /> },
                ]}
              />
            </FitPanel>
            <FitPanel title={t('assurance.sensitive.topObjects')} info={t('assurance.sensitive.topObjectsHint')} testId="sensitive-top-objects">
              <DataTable
                dense
                rows={data.top_objects}
                emptyTitle={t('assurance.common.noData')}
                rowKey={(o) => `${o.db_name}.${o.object}`}
                onRowClick={(o) => setObj({ db: o.db_name, name: o.object })}
                rowLabel={(o) => objName(o.db_name, o.object)}
                columns={[
                  { key: 'object', header: t('assurance.sensitive.colObject'), render: (o) => <span className="block max-w-[170px] truncate font-mono" title={objName(o.db_name, o.object)}>{objName(o.db_name, o.object)}</span> },
                  { key: 'level', header: t('assurance.sensitive.colLevel'), render: (o) => <LevelBadge level={o.level} /> },
                  { key: 'events', header: t('assurance.sensitive.colEvents'), className: 'text-right tabular-nums', headerClassName: 'text-right', render: (o) => fmtNum(o.events) },
                  { key: 'users', header: t('assurance.sensitive.colUsers'), className: 'text-right tabular-nums', headerClassName: 'text-right', render: (o) => fmtNum(o.users) },
                  { key: 'last_ts', header: t('assurance.sensitive.colLast'), className: 'whitespace-nowrap', render: (o) => <span title={fmtTime(o.last_ts)}>{fmtShortTime(o.last_ts)}</span> },
                ]}
              />
            </FitPanel>
          </div>
        </>
      )}
      {sub === 'critical' && (
        <FitPanel title={t('assurance.sensitive.recentCritical')} info={t('assurance.sensitive.recentCriticalHint')} testId="sensitive-recent-critical">
          <DataTable
            dense
            rows={data.recent_critical}
            emptyTitle={t('assurance.sensitive.noRecentCritical')}
            rowKey={(e, i) => `${e.day}|${e.user}|${e.op}|${e.db_name}.${e.object}|${i}`}
            // The same user repeating the same statement on the same object over several days collapses into its latest day.
            groupBy={{ key: (e) => `${e.user}|${e.op}|${e.db_name}.${e.object}` }}
            columns={[
              { key: 'day', header: t('assurance.sensitive.colLastDay'), className: 'whitespace-nowrap', render: (e) => fmtDay(e.day) },
              { key: 'user', header: t('assurance.sensitive.colUser'), render: (e) => <span className="font-medium">{e.user || '—'}</span> },
              { key: 'op', header: t('assurance.sensitive.colOp'), render: (e) => <OpBadge op={e.op} tone={DESTRUCTIVE_OPS.includes(e.op) ? 'danger' : 'warn'} /> },
              { key: 'object', header: t('assurance.sensitive.colObject'), render: (e) => <span className="font-mono">{objName(e.db_name, e.object)}</span> },
              { key: 'level', header: t('assurance.sensitive.colLevel'), render: (e) => <LevelBadge level={e.level} /> },
              { key: 'asset', header: t('assurance.sensitive.colAssets') },
              { key: 'events', header: t('assurance.sensitive.colEvents'), className: 'text-right tabular-nums', headerClassName: 'text-right', render: (e) => fmtNum(e.events) },
            ]}
          />
        </FitPanel>
      )}
      <Modal open={!!obj} onClose={() => setObj(null)} wide title={t('assurance.sensitive.accessTitle', { n: obj ? objName(obj.db, obj.name) : '' })} footer={<Btn onClick={() => setObj(null)}>{t('assurance.common.close')}</Btn>}>
        {obj && <ObjectAccess dbName={obj.db} object={obj.name} />}
      </Modal>
    </div>
  );
}
