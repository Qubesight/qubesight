// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import { useI18n } from '@/i18n';
import ClusterNodesPanel, { ClusterVipPanel } from './ClusterNodesPanel';
import GuiPortPanel from './GuiPortPanel';
import ClusterRerenderPanel from './ClusterRerenderPanel';
import InfraUpdatePanel from '@/components/settings/InfraUpdatePanel';
import ArchiveMoveCard from '../archive/ArchiveMoveCard';
import ClusterEgressPanel from './ClusterEgressPanel';
import { ErrorBox, RefreshButton, Table, fmtBytes, fmtTime, useApi, useLoc, type Loc } from '../shared';
import { SkeletonPanel } from '@/components/ui/Skeleton';
import { Kpi, KpiRow } from '@/components/ui/Kpi';
import { Card, CardHeader } from '@/components/ui/Card';
import InfoHint from '@/components/ui/InfoHint';
import Notice from '@/components/ui/Notice';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import StatusBadge from '@/components/ui/StatusBadge';
import { useSubTab } from '@/components/shell/SubTabs';
import { valueLabel } from '@/lib/values';

interface Member { name: string; name_en?: string; active: boolean }
interface ClusterStatus {
  enabled: boolean;
  node?: string;
  checked_at: string;
  clickhouse: {
    error?: string;
    error_en?: string;
    replicated_tables: number;
    readonly_tables: number;
    min_active_replicas: number;
    max_replicas: number;
    max_delay_sec: number;
    queue_size: number;
    replicas: Member[] | null;
    keeper_connection?: string;
    under_replicated?: { table: string; active: number; total: number }[];
    under_replicated_count?: number;
  };
  keeper: { address: string; up: boolean; mode?: string; error?: string; error_en?: string; vacant?: boolean }[];
  etcd?: Member[];
  etcd_error?: string;
  etcd_error_en?: string;
  postgres: {
    configured: boolean;
    error?: string;
    error_en?: string;
    source?: string;
    members: { name: string; role: string; state: string; host: string; port: number; timeline?: number; lag_bytes: number }[];
  };
  redpanda: { error?: string; error_en?: string; brokers: Member[]; partitions: number; under_replicated: number; leaderless: number; min_replication: number };
  vip?: { address: string; up: boolean; error?: string; error_en?: string };
  problems: Loc[];
}

const isLeader = (role: string) => role === 'leader' || role === 'master' || role === 'primary';

/** ClickHouse reports its Keeper connection as "[secure://192.0.2.10]:9281"; the panel shows address:port and a TLS badge (raw text in the title). */
function keeperConnLabel(raw: string): { addr: string; tls: boolean } {
  const m = raw.trim().match(/^\[?(secure:\/\/)?([^\]]+?)\]?:(\d+)$/);
  if (!m) return { addr: raw, tls: false };
  return { addr: `${m[2]}:${m[3]}`, tls: !!m[1] };
}

const VIEWS = ['nodes', 'components', 'access'];

/** Live state of the high-availability cluster (Enterprise: ha_cluster). Every refresh probes the components at that moment. */
export default function ClusterTab({ canEdit }: { canEdit: boolean }) {
  const { t } = useI18n();
  const loc = useLoc();
  const { data, loading, error, reload } = useApi<ClusterStatus>('/api/v1/assurance/cluster/status', 15000);
  const [view, setView] = useSubTab(VIEWS, 'nodes', 'view');
  if (loading && !data) return <SkeletonPanel cards={4} rows={4} cols={5} testId="cluster-skeleton" />;
  if (error && !data) return <ErrorBox error={error} onRetry={reload} />;
  if (!data) return null;

  const ch = data.clickhouse;
  const keeperUp = data.keeper.filter((k) => k.up).length;
  const keeperLeader = data.keeper.find((k) => k.mode === 'leader');
  const pgLeader = data.postgres.members.find((m) => isLeader(m.role));
  const brokersUp = data.redpanda.brokers.filter((b) => b.active).length;
  const healthy = data.problems.length === 0;
  const kc = ch.keeper_connection ? keeperConnLabel(ch.keeper_connection) : null;

  // Header (state + four counters) stays on top; below it one segmented choice: nodes (default, where the actions are), component detail,
  // and network/access settings. Each view fits the screen instead of one long stacked page.
  return (
    <div className="space-y-4" data-testid="cluster-tab">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex flex-wrap items-center gap-2">
          <span data-testid="cluster-health-title" data-healthy={healthy ? '1' : '0'}>
            <StatusBadge size="md" tone={healthy ? 'ok' : 'danger'} label={healthy ? t('assurance.continuity.cluster.healthy') : t('assurance.continuity.cluster.problems', { n: data.problems.length })} />
          </span>
          {data.node && <StatusBadge size="md" tone="neutral" dot={false} label={t('assurance.continuity.cluster.thisNode', { node: data.node })} />}
          <StatusBadge size="md" tone={data.enabled ? 'info' : 'warn'} label={data.enabled ? t('assurance.continuity.cluster.modeOn') : t('assurance.continuity.cluster.modeOff')} />
          <InfoHint text={`${t('assurance.continuity.cluster.intro')} ${healthy ? t('assurance.continuity.cluster.healthyHint') : ''}`} guide="operations/cluster/" />
        </div>
        <div className="flex items-center gap-2">
          <span className="text-xs text-muted">{t('assurance.continuity.cluster.checkedAt', { at: fmtTime(data.checked_at) })}</span>
          <RefreshButton onClick={reload} loading={loading} />
        </div>
      </div>

      {!healthy && (
        <Notice variant="strip" tone="danger" testId="cluster-problems">
          {data.problems.map((p, i) => (
            <Notice key={i} tone="danger" role="alert">{loc(p)}</Notice>
          ))}
        </Notice>
      )}

      <KpiRow className="grid-cols-2 lg:grid-cols-4">
        <Kpi
          wrapSub
          label={t('assurance.continuity.cluster.chStat')}
          value={ch.error ? '—' : `${ch.min_active_replicas}/${ch.max_replicas}`}
          sub={
            ch.under_replicated_count
              ? t('assurance.continuity.cluster.chStatUnder', { n: ch.under_replicated_count })
              : t('assurance.continuity.cluster.chStatSub', { n: ch.replicated_tables })
          }
          tone={ch.error || ch.replicated_tables === 0 || ch.min_active_replicas < ch.max_replicas ? 'warning' : 'success'}
        />
        <Kpi
          wrapSub
          label={t('assurance.continuity.cluster.keeperStat')}
          value={data.keeper.length ? `${keeperUp}/${data.keeper.length}` : '—'}
          sub={keeperLeader ? t('assurance.continuity.cluster.leaderIs', { name: keeperLeader.address }) : t('assurance.continuity.cluster.notConfigured')}
          tone={!data.keeper.length ? 'default' : keeperUp * 2 > data.keeper.length ? (keeperUp === data.keeper.length ? 'success' : 'warning') : 'danger'}
        />
        <Kpi
          wrapSub
          label={t('assurance.continuity.cluster.pgStat')}
          value={data.postgres.configured ? `${data.postgres.members.length}` : '—'}
          sub={pgLeader ? t('assurance.continuity.cluster.leaderIs', { name: pgLeader.name }) : t('assurance.continuity.cluster.notConfigured')}
          tone={!data.postgres.configured ? 'default' : pgLeader && data.postgres.members.length > 1 ? 'success' : 'danger'}
        />
        <Kpi
          wrapSub
          label={t('assurance.continuity.cluster.kafkaStat')}
          value={data.redpanda.brokers.length ? `${brokersUp}/${data.redpanda.brokers.length}` : '—'}
          sub={t('assurance.continuity.cluster.kafkaStatSub', { p: data.redpanda.partitions, r: data.redpanda.min_replication })}
          tone={data.redpanda.error || data.redpanda.leaderless ? 'danger' : brokersUp < data.redpanda.brokers.length || data.redpanda.under_replicated ? 'warning' : 'success'}
        />
      </KpiRow>

      <SegmentedFilter
        label={t('assurance.continuity.cluster.viewLabel')}
        value={view}
        onChange={setView}
        testId="cluster-view"
        options={[
          { id: 'nodes', label: t('assurance.continuity.cluster.viewNodes'), testId: 'cluster-view-nodes' },
          { id: 'components', label: t('assurance.continuity.cluster.viewComponents'), testId: 'cluster-view-components' },
          { id: 'access', label: t('assurance.continuity.cluster.viewAccess'), testId: 'cluster-view-access' },
        ]}
      />

      {view === 'nodes' && <ClusterNodesPanel canEdit={canEdit} />}

      {view === 'components' && (
        <div className="grid grid-cols-1 lg:grid-cols-2 gap-4 [&>*]:min-w-0" data-testid="cluster-components">
          <Card>
            <CardHeader title={t('assurance.continuity.cluster.chTitle')} info={t('assurance.continuity.cluster.chHint')} />
            <div className="p-4">
              {ch.error ? (
                <Notice tone="danger" size="xs">{loc({ tr: ch.error, en: ch.error_en || '' })}</Notice>
              ) : (
                <div className="space-y-3">
                  <div className="flex flex-wrap gap-2">
                    {(ch.replicas ?? []).map((r) => (
                      <StatusBadge key={r.name} tone={r.active ? 'ok' : 'danger'} label={r.name} />
                    ))}
                  </div>
                  <dl className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-4 gap-y-1 text-sm">
                    <dt className="text-muted">{t('assurance.continuity.cluster.queue')}</dt><dd>{ch.queue_size}</dd>
                    <dt className="text-muted">{t('assurance.continuity.cluster.delay')}</dt><dd>{t('assurance.continuity.cluster.secs', { n: ch.max_delay_sec })}</dd>
                    <dt className="text-muted">{t('assurance.continuity.cluster.readonly')}</dt><dd>{ch.readonly_tables}</dd>
                    {ch.keeper_connection && kc && (
                      <>
                        <dt className="text-muted">{t('assurance.continuity.cluster.keeperConn')}</dt>
                        <dd className="flex min-w-0 flex-wrap items-center gap-2" title={ch.keeper_connection}>
                          <span className="break-all font-mono">{keeperConnLabel(ch.keeper_connection).addr}</span>
                          {kc.tls && <StatusBadge tone="ok" label="TLS" />}
                        </dd>
                      </>
                    )}
                  </dl>
                  {(ch.under_replicated?.length ?? 0) > 0 && (
                    <div className="text-xs">
                      <div className="text-muted mb-1">{t('assurance.continuity.cluster.chUnderTables')}</div>
                      <ul className="flex flex-wrap gap-1.5 font-mono">
                        {ch.under_replicated!.map((u) => (
                          <li key={u.table}><StatusBadge tone="warn" label={`${u.table} ${u.active}/${u.total}`} /></li>
                        ))}
                        {(ch.under_replicated_count ?? 0) > ch.under_replicated!.length && (
                          <li className="text-muted">+{(ch.under_replicated_count ?? 0) - ch.under_replicated!.length}</li>
                        )}
                      </ul>
                    </div>
                  )}
                </div>
              )}
            </div>
          </Card>

          <Card>
            <CardHeader title={t('assurance.continuity.cluster.keeperTitle')} info={t('assurance.continuity.cluster.keeperHint')} />
            <div className="p-2">
              {data.keeper.length === 0 ? (
                <p className="p-2 text-xs text-muted">{t('assurance.continuity.cluster.unset')}</p>
              ) : (
                <Table
                  rows={data.keeper}
                  rowKey={(k) => k.address}
                  columns={[
                    { key: 'address', header: t('assurance.continuity.cluster.colAddress'), render: (k) => <span className="font-mono text-xs">{k.address}</span> },
                    { key: 'mode', header: t('assurance.continuity.cluster.colRole'), render: (k) => (k.up ? <StatusBadge tone={k.mode === 'leader' ? 'info' : 'neutral'} label={valueLabel('role', k.mode)} /> : k.vacant ? <StatusBadge tone="warn" label={t('assurance.continuity.cluster.vacant')} /> : <StatusBadge tone="danger" label={t('assurance.continuity.cluster.down')} />) },
                  ]}
                />
              )}
            </div>
          </Card>

          <Card>
            <CardHeader title={t('assurance.continuity.cluster.pgTitle')} info={t('assurance.continuity.cluster.pgHint')} />
            <div className="p-4">
              {(data.etcd?.length || data.etcd_error) ? (
                <div className="mb-3 space-y-1">
                  <p className="flex items-center gap-1 text-xs text-muted">{t('assurance.continuity.cluster.etcdLabel')}<InfoHint text={t('assurance.continuity.cluster.etcdTitle')} /></p>
                  <div className="flex flex-wrap gap-2">
                    {(data.etcd ?? []).map((m) => (
                      <StatusBadge key={m.name} tone={m.active ? 'ok' : 'danger'} label={loc({ tr: m.name, en: m.name_en || '' })} />
                    ))}
                  </div>
                  {data.etcd_error && <Notice tone="danger" size="xs">{loc({ tr: data.etcd_error, en: data.etcd_error_en || '' })}</Notice>}
                </div>
              ) : null}
              {!data.postgres.configured ? (
                <p className="text-xs text-muted">{t('assurance.continuity.cluster.unset')}</p>
              ) : data.postgres.members.length === 0 ? (
                <Notice tone="danger" size="xs">{loc({ tr: data.postgres.error || '', en: data.postgres.error_en || '' })}</Notice>
              ) : (
                <Table
                  rows={data.postgres.members}
                  rowKey={(m) => m.name}
                  columns={[
                    { key: 'name', header: t('assurance.continuity.cluster.colName'), render: (m) => <span className="font-medium whitespace-nowrap">{m.name}</span> },
                    { key: 'role', header: t('assurance.continuity.cluster.colRole'), render: (m) => <StatusBadge tone={isLeader(m.role) ? 'info' : 'neutral'} label={valueLabel('role', m.role)} /> },
                    { key: 'state', header: t('assurance.continuity.cluster.colState'), render: (m) => <StatusBadge tone={m.state === 'running' || m.state === 'streaming' ? 'ok' : 'danger'} label={valueLabel('status', m.state)} /> },
                    { key: 'host', header: t('assurance.continuity.cluster.colAddress'), render: (m) => <span className="font-mono text-xs whitespace-nowrap">{m.host}:{m.port}</span> },
                    { key: 'lag', header: t('assurance.continuity.cluster.colLag'), render: (m) => <span className="whitespace-nowrap">{isLeader(m.role) ? '—' : m.lag_bytes < 0 ? '?' : fmtBytes(m.lag_bytes)}</span> },
                  ]}
                />
              )}
            </div>
          </Card>

          <Card>
            <CardHeader title={t('assurance.continuity.cluster.kafkaTitle')} info={t('assurance.continuity.cluster.kafkaHint')} />
            <div className="p-4">
              {data.redpanda.error && data.redpanda.brokers.length === 0 ? (
                <Notice tone="danger" size="xs">{loc({ tr: data.redpanda.error, en: data.redpanda.error_en || '' })}</Notice>
              ) : (
                <div className="space-y-3">
                  <div className="flex flex-wrap gap-2">
                    {data.redpanda.brokers.map((b) => (
                      <StatusBadge key={b.name} tone={b.active ? 'ok' : 'danger'} label={b.name.replace(/^(\d+) · /, '#$1 ')} title={b.name} />
                    ))}
                  </div>
                  <dl className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-4 gap-y-1 text-sm">
                    <dt className="text-muted">{t('assurance.continuity.cluster.underReplicated')}</dt><dd>{data.redpanda.under_replicated}</dd>
                    <dt className="text-muted">{t('assurance.continuity.cluster.leaderless')}</dt><dd>{data.redpanda.leaderless}</dd>
                  </dl>
                </div>
              )}
            </div>
          </Card>
        </div>
      )}

      {view === 'access' && (
        <div className="grid grid-cols-1 xl:grid-cols-2 gap-4 items-start [&>*]:min-w-0" data-testid="cluster-access-settings">
          <ClusterVipPanel canEdit={canEdit} />
          {/* The GUI port endpoint is admin-only: rendered for an auditor it would answer 403 and show a red error. */}
          {canEdit && <GuiPortPanel canEdit={canEdit} />}
          {/* Node file re-rendering endpoints are admin-only too. */}
          {canEdit && <ClusterRerenderPanel canEdit={canEdit} />}
          {/* The virtual IP health-check update endpoints are admin-only as well; the card shows itself only while an update is available. */}
          {/* ClickHouse update of the nodes (admin-only API; shown only while an update is available or a run is active). */}
          {canEdit && <InfraUpdatePanel scope="cluster" canEdit={canEdit} />}
          <ArchiveMoveCard isAdmin={canEdit} />
          <ClusterEgressPanel canEdit={canEdit} />
        </div>
      )}
    </div>
  );
}
