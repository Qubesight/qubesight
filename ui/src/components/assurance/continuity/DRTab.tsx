// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import { useI18n } from '@/i18n';
import { Btn, ErrorBox, Panel, fmtNum, fmtRelative, useApi, useLoc } from '../shared';
import { SkeletonCards, SkeletonPanel } from '@/components/ui/Skeleton';
import { Card, CardHeader } from '@/components/ui/Card';
import DataTable from '@/components/ui/DataTable';
import { Kpi, KpiRow } from '@/components/ui/Kpi';
import Notice from '@/components/ui/Notice';
import StatusBadge, { type BadgeTone } from '@/components/ui/StatusBadge';
import { Disclosure } from '@/components/assurance/Disclosure';
import { valueLabel } from '@/lib/values';
import type { InstanceView, Readiness, ZoneFailure } from './types';
import ChecksPanel from './ChecksPanel';

type Fn = ZoneFailure['functions'][number];

/** The auditor-facing answer: the first clause stays visible, the rest is one click away behind "Show details" (the full text is
 *  unchanged in exports and audit records). */
function Answer({ text, testId }: { text: string; testId: string }) {
  const { t } = useI18n();
  const m = text.match(/^([\s\S]+?[.!?:;])\s+([\s\S]+)$/);
  const head = (m ? m[1] : text).replace(/[:;]$/, '');
  const rest = m ? m[2] : '';
  return (
    <div className="space-y-1.5" data-testid={testId}>
      <p className="text-sm font-medium">{head}</p>
      {rest && <Disclosure summary={t('info.expand')} testId={`${testId}-more`}><p>{rest}</p></Disclosure>}
    </div>
  );
}

const TOLERANCE_TONE: Record<Readiness['zone_tolerance'], BadgeTone> = { full: 'ok', partial: 'warn', none: 'danger' };
const MODE_TONE: Record<Readiness['dr_mode'], BadgeTone> = { active: 'ok', standby: 'warn', backup: 'warn', none: 'danger' };
const VERDICT_TONE: Record<ZoneFailure['verdict'], BadgeTone> = { continues: 'ok', degraded: 'warn', outage: 'danger' };

export default function DRTab({ onGoTopology, canEdit }: { onGoTopology: () => void; canEdit: boolean }) {
  const { t } = useI18n();
  const loc = useLoc();
  const { data, error, reload } = useApi<Readiness>('/api/v1/assurance/dr/readiness', 60000);
  if (error && !data) return <ErrorBox error={error} onRetry={reload} />;
  if (!data) {
    return (
      <div className="space-y-4" data-testid="dr-skeleton">
        <SkeletonCards count={4} className="xl:grid-cols-4" />
        <SkeletonPanel cards={0} rows={5} cols={4} />
      </div>
    );
  }
  // Component kind id (cold_store, clickhouse ...) -> readable name; an unknown kind is shown as is.
  const kindName = (k: string) => {
    const key = `assurance.continuity.componentKind.${k}`;
    const s = t(key);
    return s === key ? k : s;
  };
  const replName = (m: string) => {
    const key = `assurance.continuity.replMode.${m}`;
    const s = t(key);
    return s === key ? m : s;
  };
  // Minutes -> "26 h" (whole hours) or "90 min".
  const minText = (n: number) => (n % 60 === 0 ? t('assurance.continuity.hours', { n: fmtNum(n / 60) }) : t('assurance.continuity.minutes', { n: fmtNum(n) }));
  const b = data.backup;
  const fnBadge = (f: Fn) =>
    f.survives ? (
      <StatusBadge tone="ok" label={t('assurance.continuity.fnSurvives')} />
    ) : f.critical ? (
      <StatusBadge tone="danger" label={t('assurance.continuity.fnLostCritical')} />
    ) : (
      <StatusBadge tone="warn" label={t('assurance.continuity.fnLost')} />
    );
  const rtoTone = !b || b.measured_rto_minutes === null || b.measured_rto_scope === 'metadata' || b.measured_rto_scope === 'log_restore' ? 'warning' : b.measured_rto_minutes <= b.rto_target_minutes ? 'success' : 'danger';
  return (
    <div className="space-y-4">
      {!data.topology_configured && (
        <Notice variant="strip" tone="warn" role="status" testId="dr-topology-missing">
          <div className="flex flex-wrap items-center justify-between gap-3">
            <Notice tone="warn">{t('assurance.continuity.topologyNotConfigured')}</Notice>
            <Btn size="sm" onClick={onGoTopology} testId="dr-declare-topology">{t('assurance.continuity.declareTopology')}</Btn>
          </div>
        </Notice>
      )}
      <div className="grid grid-cols-1 gap-4 md:grid-cols-2 xl:grid-cols-4" data-testid="dr-readiness-grid">
        <Card className="min-w-0">
          <CardHeader title={t('assurance.continuity.qZone')} />
          <div className="space-y-2 px-4 py-3">
            <StatusBadge size="md" tone={TOLERANCE_TONE[data.zone_tolerance]} label={t(`assurance.continuity.tolerance.${data.zone_tolerance}`)} testId="dr-tolerance" />
            <Answer text={loc(data.answer_zone_failover)} testId="dr-answer-zone" />
          </div>
        </Card>
        <Card className="min-w-0">
          <CardHeader title={t('assurance.continuity.qDr')} />
          <div className="space-y-2 px-4 py-3">
            <StatusBadge size="md" tone={MODE_TONE[data.dr_mode]} label={t(`assurance.continuity.drMode.${data.dr_mode}`)} testId="dr-mode" />
            <Answer text={loc(data.answer_dr)} testId="dr-answer-dr" />
          </div>
        </Card>
        {b && (
          // The only place to edit RPO/RTO is Backup settings: here the values, and for the administrator the tiles link there.
          <div className="min-w-0 md:col-span-2" data-testid="dr-targets">
            <KpiRow className="h-full grid-cols-1 sm:grid-cols-2">
              <Kpi
                wrapSub
                label={t('assurance.continuity.rpoTarget')}
                value={minText(b.rpo_target_minutes)}
                sub={b.last_success_at ? t('assurance.continuity.lastBackupAgo', { at: fmtRelative(b.last_success_at) }) : t('assurance.continuity.neverBackedUp')}
                tone={b.last_success_at ? 'default' : 'danger'}
                href={canEdit ? '/data?tab=config' : undefined}
                hint={canEdit ? t('assurance.continuity.targetsEdit') : undefined}
                testId={canEdit ? 'dr-targets-edit' : 'dr-rpo'}
              />
              <Kpi
                wrapSub
                label={t('assurance.continuity.rtoTarget')}
                value={minText(b.rto_target_minutes)}
                sub={b.measured_rto_minutes !== null ? t(b.measured_rto_scope === 'metadata' ? 'assurance.continuity.rtoMeasuredMeta' : b.measured_rto_scope === 'log_restore' ? 'assurance.continuity.rtoMeasuredLog' : 'assurance.continuity.rtoMeasured', { n: fmtNum(Math.round(b.measured_rto_minutes * 10) / 10) }) : t('assurance.continuity.rtoNotMeasured')}
                tone={rtoTone}
                href={canEdit ? '/data?tab=config' : undefined}
                testId="dr-rto"
              />
            </KpiRow>
          </div>
        )}
      </div>
      <Panel rule title={t('assurance.continuity.zoneSim')} info={t('assurance.continuity.zoneSimHint')} bodyClassName="p-0">
        {data.zone_failures.length === 0 ? (
          <p className="p-4 text-xs text-muted">{t('assurance.common.noData')}</p>
        ) : (
          <div className="grid grid-cols-1 divide-y divide-border-strong xl:grid-cols-2 xl:divide-x xl:divide-y-0" data-testid="dr-zone-sim">
            {data.zone_failures.map((z) => {
              const lost = z.lost.length ? (z.lost_loc ? z.lost_loc.map((l) => loc(l)) : z.lost) : [];
              return (
                <div key={z.zone} className="min-w-0 space-y-2 py-3" data-testid="dr-zone">
                  <div className="flex items-center justify-between gap-2 px-4">
                    <h4 className="min-w-0 text-sm font-medium">{t('assurance.continuity.ifZoneLost', { n: (z.zone_name_loc ? loc(z.zone_name_loc) : z.zone_name) || z.zone })}</h4>
                    <StatusBadge tone={VERDICT_TONE[z.verdict]} label={t(`assurance.continuity.zoneVerdict.${z.verdict}`)} />
                  </div>
                  <div className="px-4">
                    {lost.length > 0 ? (
                      <Disclosure summary={t('assurance.continuity.lostComponentsN', { n: lost.length })}>
                        <p>{lost.join(', ')}</p>
                      </Disclosure>
                    ) : (
                      <p className="text-xs text-muted">{t('assurance.continuity.lostComponentsN', { n: 0 })}</p>
                    )}
                  </div>
                  <DataTable<Fn>
                    dense
                    rows={z.functions}
                    rowKey={(f) => f.key}
                    columns={[
                      { key: 'title', header: t('assurance.continuity.colFunction'), render: (f) => loc(f.title) },
                      { key: 'result', header: t('assurance.continuity.result'), className: 'whitespace-nowrap', render: (f) => fnBadge(f) },
                      {
                        key: 'note',
                        header: t('assurance.continuity.colNote'),
                        render: (f) => (
                          <span className="text-xs text-muted">
                            {f.survives && f.via ? t('assurance.continuity.via', { n: f.via_loc ? loc(f.via_loc) : f.via }) : !f.survives && f.missing ? t('assurance.continuity.noReplica', { n: kindName(f.missing) }) : '—'}
                          </span>
                        ),
                      },
                    ]}
                  />
                </div>
              );
            })}
          </div>
        )}
      </Panel>
      <ChecksPanel items={data.checks} testId="dr-checks" />
      <Panel rule title={t('assurance.continuity.instances')} info={t('assurance.continuity.instancesHint')} bodyClassName="p-0">
        <DataTable<InstanceView>
          dense
          testId="dr-instances"
          rows={data.instances}
          rowKey={(i) => i.id}
          emptyTitle={t('assurance.common.noData')}
          columns={[
            {
              key: 'name',
              header: t('assurance.sources.colComponent'),
              render: (i) => (
                <span className="inline-flex flex-wrap items-center gap-1.5">
                  <span className="font-medium">{i.name_loc ? loc(i.name_loc) : i.name}</span>
                  {i.critical && <StatusBadge tone="neutral" dot={false} label={t('assurance.continuity.critical')} />}
                </span>
              ),
            },
            { key: 'zone', header: t('assurance.continuity.zone') },
            {
              key: 'role',
              header: t('assurance.continuity.role'),
              render: (i) => (
                <span className="block">
                  <span className="block">{valueLabel('role', i.role)}</span>
                  {i.replication && <span className="block text-xs text-muted">{replName(i.replication)}</span>}
                </span>
              ),
            },
            { key: 'up', header: t('assurance.sources.colUp'), render: (i) => <StatusBadge tone={i.up ? 'ok' : 'danger'} label={i.up ? t('assurance.sources.up') : t('assurance.sources.down')} /> },
            { key: 'verified', header: t('assurance.continuity.probed'), render: (i) => <StatusBadge tone={i.verified ? 'ok' : 'warn'} label={i.verified ? t('assurance.continuity.probedYes') : t('assurance.continuity.probedNo')} /> },
            {
              key: 'replication',
              header: t('assurance.continuity.replication'),
              render: (i) =>
                i.replication_verified === undefined ? (
                  <span className="text-muted">—</span>
                ) : (
                  <span className="block space-y-0.5">
                    <StatusBadge tone={i.replication_verified ? 'ok' : 'danger'} label={t(i.replication_verified ? 'assurance.continuity.replVerified' : 'assurance.continuity.replNotVerified')} />
                    {(i.replication_detail_loc || i.replication_detail) && <span className="block text-xs text-muted">{i.replication_detail_loc ? loc(i.replication_detail_loc) : i.replication_detail}</span>}
                  </span>
                ),
            },
            { key: 'detail', header: t('assurance.sources.colDetail'), render: (i) => <span className="text-xs text-muted">{i.detail_loc ? loc(i.detail_loc) : i.detail}</span> },
          ]}
        />
      </Panel>
    </div>
  );
}
