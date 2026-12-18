// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useMemo, useState } from 'react';
import Link from 'next/link';
import { EyeOff, Heart, HeartCrack, HeartPulse, Info, Network, Trash2 } from 'lucide-react';
import { useAuth } from '@/lib/auth';
import { useI18n } from '@/i18n';
import { SkeletonPanel } from '@/components/ui/Skeleton';
import { Kpi, KpiRow } from '@/components/ui/Kpi';
import DataTable, { type Column } from '@/components/ui/DataTable';
import InfoBox from '@/components/ui/InfoBox';
import InfoHint from '@/components/ui/InfoHint';
import MetaList from '@/components/ui/MetaList';
import RowActions from '@/components/ui/RowActions';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import StatusBadge, { statusTone } from '@/components/ui/StatusBadge';
import Switch from '@/components/ui/Switch';
import Toolbar from '@/components/ui/Toolbar';
import { Btn, ErrorBox, Modal, Panel, fmtNum, fmtTime, useApi } from '../shared';
import { agoDuration } from '@/lib/units';
import { REMOVABLE, RemoveSourcesModal, RemovedSourcesModal } from './SourceRemove';
import { ClustersModal } from './SourceClusters';
import { HeartbeatModal, type HeartbeatState } from './LoginHeartbeat';

type AssetStatus = 'ok' | 'silent' | 'sparse_ok' | 'passive' | 'inactive' | 'historical';

interface Asset {
  asset: string;
  engine: string;
  /** One address can carry several products; `engine` is only one sample of them. */
  engines?: string[];
  status: AssetStatus;
  last_event: string | null;
  last_received: string | null;
  silent_minutes: number;
  expected_max_silence_minutes: number;
  active_hours: number;
  events: number;
  events_24h: number;
  p95_gap_minutes: number;
  sparse: boolean;
  audit_off_suspect: boolean;
  /** Where the records came from (guardium:<collector>, restore:<collector> = archive restore, kafka:<topic> ...). */
  origins?: string[];
  /** Every record of the period came from an archive restore (no live stream is expected). */
  archive_only?: boolean;
  /** Source cluster membership: cluster name, state and active member. */
  cluster?: { id: number; name: string; active_asset: string; state: 'ok' | 'silent' | 'inactive' };
  member_state?: string;
  /** Proof that a passive member is reachable (login heartbeat / Guardium agent); missing means not verified. */
  passive_proof?: 'heartbeat' | 'guardium';
  login_heartbeat?: { target_id: number; state: HeartbeatState; last_seen?: string };
  /** Silent, but the login heartbeat proves the audit path: quiet, no alarm. */
  quiet_proven?: boolean;
}
interface ClusterHealth {
  id: number;
  name: string;
  state: 'ok' | 'silent' | 'inactive';
  active_asset: string;
  quiet_proven?: boolean;
}
interface Report {
  mode: 'live' | 'archive';
  reference: string;
  assets: Asset[];
  /** Source IP allow-list of the log intake endpoints; with "off" the endpoints accept every sender. */
  ingest_allowlist?: { mode: 'off' | 'enforce'; entries: number; uncovered_devices: string[]; rejected_recent: number };
  /** Sources removed from monitoring that have not sent logs since (not in the list). */
  removed_count?: number;
  clusters?: ClusterHealth[];
}

const MODES = ['auto', 'live', 'archive'] as const;
type Mode = (typeof MODES)[number];
type StatusFilter = '' | AssetStatus | 'suspect';

/** Durations use the product's one unit set (TR sn/dk/sa/g, EN s/m/h/d). */
const dur = (min: number, locale: string) => agoDuration(min * 60, locale === 'en' ? 'en' : 'tr');

/** Product name of database engines; for prefixed sources (restore:, kafka: ...) the product is the kind of source. */
const DB_PRODUCT: Record<string, string> = {
  POSTGRESQL: 'PostgreSQL', MYSQL: 'MySQL', MARIADB: 'MariaDB', SQLSERVER: 'SQL Server', ORACLE: 'Oracle', MONGODB: 'MongoDB',
  COUCHBASE: 'Couchbase', DB2: 'DB2', HANA: 'SAP HANA', SYBASE: 'Sybase', TERADATA: 'Teradata', CASSANDRA: 'Cassandra', REDSHIFT: 'Redshift',
};
function assetProduct(asset: string, engine: string): string {
  const e = (engine || '').trim().toUpperCase();
  if (/^(restore|guardium):/.test(asset)) return 'GUARDIUM';
  if (asset.startsWith('kafka:')) return 'KAFKA';
  if (asset.startsWith('eventhub:')) return 'EVENTHUB';
  if (asset.startsWith('kinesis:')) return 'KINESIS';
  if (e && e !== 'UNKNOWN') return e;
  if (asset.startsWith('filebeat:')) return 'FILEBEAT';
  return 'UNKNOWN';
}

const HB_ICON: Record<HeartbeatState, React.ElementType> = { ok: HeartPulse, missing: HeartCrack, account: HeartCrack, unreachable: HeartCrack, pending: Heart, off: Heart };

/** Sources that repeat the same state and silence collapse into one row; cluster members collapse under their cluster. */
const groupKey = (a: Asset, locale: string) =>
  a.cluster ? `cluster:${a.cluster.id}` : REMOVABLE.has(a.status) ? `state:${a.status}:${a.audit_off_suspect ? 1 : 0}:${dur(a.silent_minutes, locale)}` : `asset:${a.asset}|${a.engine}`;

/** Live answer to "would we notice if auditing were switched off on a source": last audit record per source and the expected silence. */
export default function SourcesTab() {
  const { t, locale } = useI18n();
  const [mode, setMode] = useState<Mode>('auto');
  const [q, setQ] = useState('');
  const [status, setStatus] = useState<StatusFilter>('');
  const [details, setDetails] = useState(false);
  const pick = (s: StatusFilter) => setStatus((cur) => (cur === s ? '' : s));
  const { data, loading, error, reload } = useApi<Report>(`/api/v1/assurance/sources/health?mode=${mode}`, 60000);
  // Removing a disconnected source is admin-only (the server checks the role and the password too).
  const isAdmin = useAuth().user?.role === 'admin';
  const [picked, setPicked] = useState<Set<string>>(new Set());
  const [removing, setRemoving] = useState<string[] | null>(null);
  const [showRemoved, setShowRemoved] = useState(false);
  const [showClusters, setShowClusters] = useState(false);
  const [showHeartbeat, setShowHeartbeat] = useState(false);
  const [open, setOpen] = useState<Asset | null>(null);
  const togglePick = (asset: string) =>
    setPicked((cur) => {
      const next = new Set(cur);
      if (next.has(asset)) next.delete(asset);
      else next.add(asset);
      return next;
    });
  const productLabel = (a: Asset) => {
    const p = assetProduct(a.asset, a.engine);
    if (DB_PRODUCT[p]) return DB_PRODUCT[p];
    const k = `assurance.sources.product.${p.toLowerCase()}`;
    const s = t(k);
    return s === k ? p : s;
  };
  const rows = useMemo(() => {
    const list = (data?.assets || []).filter((a) => (!status || (status === 'suspect' ? a.audit_off_suspect : a.status === status)) && (!q || `${a.asset} ${a.engine} ${(a.engines || []).join(' ')} ${productLabel(a)} ${a.cluster?.name || ''}`.toLocaleLowerCase().includes(q.toLocaleLowerCase())));
    // The members of a cluster stay together, at the place of the first visible member (server order kept); the active member leads.
    const out: Asset[] = [];
    const done = new Set<number>();
    for (const a of list) {
      if (!a.cluster) {
        out.push(a);
        continue;
      }
      if (done.has(a.cluster.id)) continue;
      done.add(a.cluster.id);
      const id = a.cluster.id;
      const members = list.filter((x) => x.cluster?.id === id);
      out.push(...members.filter((x) => x.asset === x.cluster?.active_asset), ...members.filter((x) => x.asset !== x.cluster?.active_asset));
    }
    return out;
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [data, q, status, t]);
  const clusterInfo = useMemo(() => new Map((data?.clusters || []).map((c) => [c.id, c])), [data]);
  const removableRows = useMemo(() => rows.filter((a) => REMOVABLE.has(a.status)), [rows]);
  const pickedList = Array.from(picked).filter((x) => (data?.assets || []).some((a) => a.asset === x));
  const counts = useMemo(() => {
    const c = { ok: 0, silent: 0, sparse_ok: 0, passive: 0, inactive: 0, historical: 0, suspect: 0 };
    (data?.assets || []).forEach((a) => {
      c[a.status] += 1;
      if (a.audit_off_suspect) c.suspect += 1;
    });
    return c;
  }, [data]);
  if (loading && !data) return <SkeletonPanel cards={6} rows={8} cols={6} />;
  if (error && !data) return <ErrorBox error={error} onRetry={reload} />;
  if (!data) return null;

  const removedCount = data.removed_count ?? 0;
  const statusLabel = (s: AssetStatus) => t(`assurance.sources.statuses.${s}`);
  const clusterBadge = (a: Asset) => {
    if (!a.cluster) return null;
    const c = clusterInfo.get(a.cluster.id);
    const st = c?.state || a.cluster.state;
    const active = c?.active_asset || a.cluster.active_asset;
    const title = [active && t('assurance.sources.clusterActive', { asset: active }), c?.quiet_proven && t('assurance.sources.clusterQuiet')].filter(Boolean).join('; ');
    return (
      <StatusBadge
        icon={Network}
        tone={statusTone(st)}
        label={`${t('assurance.sources.clusterHead', { name: a.cluster.name })}: ${t(`assurance.sources.clusterStates.${st}`)}`}
        title={title || undefined}
        testId={`cluster-head-${a.cluster.id}`}
      />
    );
  };
  const heartbeatBadge = (a: Asset) => {
    const hb = a.login_heartbeat;
    if (!hb || hb.state === 'off') return null;
    return (
      <StatusBadge
        icon={HB_ICON[hb.state]}
        tone={statusTone(hb.state)}
        label={t(`assurance.sources.heartbeat.states.${hb.state}`)}
        title={t('assurance.sources.heartbeat.title')}
        testId={`hb-icon-${hb.state}`}
      />
    );
  };

  const columns: Column<Asset>[] = [
    ...(isAdmin
      ? [
          {
            key: 'pick',
            header: (
              <input
                type="checkbox"
                className="cursor-pointer accent-primary"
                aria-label={t('assurance.sources.remove.selectAll')}
                title={t('assurance.sources.remove.selectAll')}
                data-testid="source-pick-all"
                checked={removableRows.length > 0 && removableRows.every((a) => picked.has(a.asset))}
                disabled={removableRows.length === 0}
                onChange={(e) => setPicked(e.target.checked ? new Set(removableRows.map((a) => a.asset)) : new Set())}
              />
            ),
            className: 'w-8',
            render: (a: Asset) =>
              REMOVABLE.has(a.status) ? (
                <span onClick={(e) => e.stopPropagation()}>
                  <input
                    type="checkbox"
                    className="cursor-pointer accent-primary"
                    aria-label={`${t('assurance.sources.remove.selectRow')}: ${a.asset}`}
                    title={t('assurance.sources.remove.selectRow')}
                    data-testid={`source-pick-${a.asset}`}
                    checked={picked.has(a.asset)}
                    onChange={() => togglePick(a.asset)}
                  />
                </span>
              ) : null,
          },
        ]
      : []),
    {
      key: 'asset',
      header: t('assurance.sources.colAsset'),
      render: (a) => (
        <span className="flex min-w-0 flex-wrap items-center gap-2">
          <b className="font-medium text-foreground break-all">{a.asset}</b>
          {a.archive_only && <InfoHint text={t('assurance.sources.archiveOnlyHint')} />}
          {clusterBadge(a)}
        </span>
      ),
    },
    { key: 'engine', header: t('assurance.sources.colEngine'), render: (a) => <span className="whitespace-nowrap">{productLabel(a)}</span> },
    {
      key: 'status',
      header: t('assurance.alerts.colStatus'),
      render: (a) => (
        <span className="block min-w-0">
          <span className="inline-flex flex-wrap items-center gap-1">
            <StatusBadge tone={statusTone(a.status)} label={statusLabel(a.status)} />
            {a.status === 'passive' && <InfoHint text={t('assurance.sources.passiveHint')} />}
            {a.audit_off_suspect && <StatusBadge tone="danger" label={t('assurance.sources.auditOffSuspect')} />}
            {heartbeatBadge(a)}
          </span>
          {a.status === 'passive' && (
            <span className="mt-0.5 flex items-center gap-1 text-xs text-muted" data-testid="source-passive-proof">
              {t(`assurance.sources.passiveProof.${a.passive_proof || 'none'}`)}
              {!a.passive_proof && <InfoHint text={t('assurance.sources.passiveNoneHint')} />}
            </span>
          )}
          {a.quiet_proven && a.status === 'ok' && <span className="mt-0.5 block text-xs text-muted">{t('assurance.sources.quietProven')}</span>}
        </span>
      ),
    },
    { key: 'last_received', header: t('assurance.sources.lastReceived'), render: (a) => <span className="whitespace-nowrap tabular-nums">{fmtTime(a.last_received || a.last_event)}</span> },
    { key: 'silent', header: t('assurance.sources.silentFor'), render: (a) => <span className="whitespace-nowrap tabular-nums">{dur(a.silent_minutes, locale)}</span> },
    ...(details
      ? [
          { key: 'expected', header: t('assurance.sources.expectedMax'), render: (a: Asset) => <span className="tabular-nums">{dur(a.expected_max_silence_minutes, locale)}</span> },
          { key: 'p95', header: t('assurance.sources.p95Gap'), render: (a: Asset) => <span className="tabular-nums">{dur(a.p95_gap_minutes, locale)}</span> },
        ]
      : []),
    { key: 'events_24h', header: t('assurance.sources.events24'), className: 'text-right', headerClassName: 'text-right', render: (a) => <span className="tabular-nums">{fmtNum(a.events_24h)}</span> },
    // Total events is a detail (also in the source dialog); without it the row actions stay in view at 1280 px.
    ...(details
      ? [{ key: 'events', header: t('assurance.sources.eventsTotal'), className: 'text-right', headerClassName: 'text-right', render: (a: Asset) => <span className="tabular-nums">{fmtNum(a.events)}</span> }]
      : []),
  ];

  const ingest = data.ingest_allowlist;
  return (
    <div className="space-y-4">
      {ingest && (ingest.mode !== 'enforce' || ingest.uncovered_devices?.length > 0) && (
        <InfoBox
          id="sources-ingest-open"
          tone={ingest.mode !== 'enforce' ? 'danger' : 'warning'}
          testId="sources-ingest-open"
          title={ingest.mode !== 'enforce' ? t('assurance.sources.ingestOpenTitle') : t('assurance.sources.ingestUncovered', { ips: ingest.uncovered_devices.join(', ') })}
        >
          {ingest.mode !== 'enforce' && <p>{t('assurance.sources.ingestOpenBody')}</p>}
          <Link href="/stream-sources?tab=access" className="font-medium text-primary hover:underline">
            {t('assurance.sources.ingestOpenLink')}
          </Link>
        </InfoBox>
      )}
      <KpiRow className="grid-cols-2 md:grid-cols-3 xl:grid-cols-6">
        <Kpi compact active={status === 'ok'} onClick={() => pick('ok')} label={statusLabel('ok')} value={counts.ok} tone={counts.ok ? 'success' : 'default'} />
        <Kpi compact active={status === 'silent'} onClick={() => pick('silent')} label={statusLabel('silent')} value={counts.silent} tone={counts.silent ? 'danger' : 'default'} />
        <Kpi compact active={status === 'sparse_ok'} onClick={() => pick('sparse_ok')} label={statusLabel('sparse_ok')} value={counts.sparse_ok} />
        <Kpi compact active={status === 'inactive'} onClick={() => pick('inactive')} label={statusLabel('inactive')} value={counts.inactive} />
        {/* The (i) sits beside the tile, not inside it: a button inside a button is invalid. */}
        <div className="relative bg-surface">
          <Kpi compact active={status === 'historical'} onClick={() => pick('historical')} label={statusLabel('historical')} value={counts.historical} className="w-full" />
          <span className="absolute right-3 bottom-3"><InfoHint text={t('assurance.sources.historicalHint')} /></span>
        </div>
        <div className="relative bg-surface">
          <Kpi compact active={status === 'suspect'} onClick={() => pick('suspect')} label={t('assurance.sources.auditOffSuspect')} value={counts.suspect} tone={counts.suspect ? 'danger' : 'default'} className="w-full" />
          <span className="absolute right-3 bottom-3"><InfoHint text={t('assurance.sources.auditOffHint')} /></span>
        </div>
      </KpiRow>
      <Panel
        rule
        title={t('assurance.sources.title')}
        actions={
          <MetaList
            testId="sources-reference"
            items={[
              { label: t('assurance.sources.modeTitle'), value: t(`assurance.sources.modes.${data.mode}`) },
              { label: t('assurance.sources.referenceLabel'), value: fmtTime(data.reference) },
            ]}
          />
        }
        bodyClassName="p-2"
      >
        <Toolbar
          className="px-2 pb-2"
          search={{ value: q, onChange: setQ, placeholder: t('assurance.sources.searchPh'), label: t('assurance.common.search'), widthClass: 'w-48' }}
          segmented={
            <SegmentedFilter
              label={t('assurance.sources.modeTitle')}
              value={mode}
              onChange={(m) => setMode(m as Mode)}
              testId="sources-mode-menu"
              options={MODES.map((m) => ({ id: m, label: t(`assurance.sources.modeShort.${m}`), testId: `sources-mode-${m}` }))}
            />
          }
          filters={<Switch checked={details} onChange={setDetails} label={t('assurance.sources.details')} showLabel testId="sources-details" />}
          actions={
            <>
              {isAdmin && removedCount > 0 && (
                <Btn size="sm" variant="ghost" onClick={() => setShowRemoved(true)} testId="source-removed-show">
                  <EyeOff className="w-3.5 h-3.5" aria-hidden="true" />
                  {t('assurance.sources.remove.removedButton', { n: fmtNum(removedCount) })}
                </Btn>
              )}
              <Btn size="sm" onClick={() => setShowClusters(true)} testId="sources-clusters">
                <Network className="w-3.5 h-3.5" aria-hidden="true" />
                {t('assurance.sources.clusters.button')}
              </Btn>
              <Btn size="sm" onClick={() => setShowHeartbeat(true)} testId="sources-heartbeat">
                <Heart className="w-3.5 h-3.5" aria-hidden="true" />
                {t('assurance.sources.heartbeat.button')}
              </Btn>
            </>
          }
        />
        {isAdmin && pickedList.length > 0 && (
          <div className="flex flex-wrap items-center gap-2 px-2 pb-2 text-sm" data-testid="source-remove-bar">
            <Btn variant="danger" size="sm" onClick={() => setRemoving(pickedList)} testId="source-remove-bulk">
              {t('assurance.sources.remove.bulk', { n: pickedList.length })}
            </Btn>
            <Btn variant="ghost" size="sm" onClick={() => setPicked(new Set())}>
              {t('assurance.sources.remove.clear')}
            </Btn>
            <InfoHint text={t('assurance.sources.remove.onlyDisconnected')} />
          </div>
        )}
        <DataTable
          rows={rows}
          columns={columns}
          rowKey={(a) => `${a.asset}|${a.engine}`}
          emptyTitle={t('assurance.common.noData')}
          ariaLabel={t('assurance.sources.title')}
          testId="sources-table"
          rowTestId="source-row"
          dense
          groupBy={{ key: (a) => groupKey(a, locale) }}
          onRowClick={setOpen}
          rowLabel={(a) => a.asset}
          rowActions={(a) => (
            <RowActions
              testId={`source-actions-${a.asset}`}
              menuLabel={t('assurance.sources.rowMenu', { asset: a.asset })}
              items={[
                { id: 'detail', label: t('assurance.sources.detail.open'), icon: Info, onSelect: () => setOpen(a) },
                { id: 'heartbeat', label: t('assurance.sources.heartbeat.title'), icon: Heart, onSelect: () => setShowHeartbeat(true) },
                { id: 'clusters', label: t('assurance.sources.clusters.title'), icon: Network, onSelect: () => setShowClusters(true) },
                { id: 'remove', label: t('assurance.sources.remove.rowAction'), icon: Trash2, danger: true, hidden: !isAdmin || !REMOVABLE.has(a.status), onSelect: () => setRemoving([a.asset]) },
              ]}
            />
          )}
        />
      </Panel>
      {open && (
        <Modal
          open
          wide
          onClose={() => setOpen(null)}
          title={<span className="break-all">{open.asset}</span>}
          footer={
            <>
              {isAdmin && REMOVABLE.has(open.status) && (
                <Btn
                  variant="danger"
                  onClick={() => {
                    const a = open.asset;
                    setOpen(null);
                    setRemoving([a]);
                  }}
                  testId={`source-remove-${open.asset}`}
                >
                  {t('assurance.sources.remove.rowAction')}
                </Btn>
              )}
              <Btn onClick={() => setOpen(null)}>{t('assurance.common.close')}</Btn>
            </>
          }
        >
          <MetaList
            layout="grid"
            testId="source-detail"
            items={[
              { label: t('assurance.sources.colEngine'), value: [productLabel(open), ...(open.engines || []).filter((e) => e && e !== open.engine)].join(', ') },
              { label: t('assurance.alerts.colStatus'), value: <span className="inline-flex flex-wrap gap-1"><StatusBadge tone={statusTone(open.status)} label={statusLabel(open.status)} />{open.audit_off_suspect && <StatusBadge tone="danger" label={t('assurance.sources.auditOffSuspect')} />}</span> },
              { label: t('assurance.sources.detail.passiveProof'), value: t(`assurance.sources.passiveProof.${open.passive_proof || 'none'}`), hidden: open.status !== 'passive' },
              { label: t('assurance.sources.detail.origin'), value: (open.origins || []).map((o) => (o.startsWith('restore:') ? t('assurance.sources.originRestore', { collector: o.slice(8) }) : o.startsWith('guardium:') ? t('assurance.sources.originGuardium', { collector: o.slice(9) }) : o)).join(', '), hint: open.archive_only ? t('assurance.sources.archiveOnlyHint') : undefined, testId: 'source-origin' },
              { label: t('assurance.sources.clusters.colName'), value: clusterBadge(open), hidden: !open.cluster },
              { label: t('assurance.sources.clusters.colActive'), value: open.cluster ? clusterInfo.get(open.cluster.id)?.active_asset || open.cluster.active_asset : '', hidden: !open.cluster },
              { label: t('assurance.sources.heartbeat.title'), value: heartbeatBadge(open) ?? t('assurance.sources.heartbeat.states.off') },
              { label: t('assurance.sources.heartbeat.colLastSeen'), value: fmtTime(open.login_heartbeat?.last_seen || null), hidden: !open.login_heartbeat?.last_seen },
              { label: t('assurance.sources.lastReceived'), value: fmtTime(open.last_received || open.last_event) },
              { label: t('assurance.sources.silentFor'), value: dur(open.silent_minutes, locale) },
              { label: t('assurance.sources.expectedMax'), value: dur(open.expected_max_silence_minutes, locale) },
              { label: t('assurance.sources.p95Gap'), value: dur(open.p95_gap_minutes, locale) },
              { label: t('assurance.sources.events24'), value: fmtNum(open.events_24h) },
              { label: t('assurance.sources.eventsTotal'), value: fmtNum(open.events) },
            ]}
          />
        </Modal>
      )}
      {removing && (
        <RemoveSourcesModal
          assets={removing}
          onClose={() => setRemoving(null)}
          onDone={() => {
            setRemoving(null);
            setPicked(new Set());
            void reload();
          }}
        />
      )}
      {showRemoved && <RemovedSourcesModal onClose={() => setShowRemoved(false)} onChanged={() => void reload()} />}
      {showClusters && <ClustersModal assets={(data.assets || []).filter((a) => a.status !== 'historical' && !/^(kafka|eventhub|kinesis|restore|backfill):/.test(a.asset)).map((a) => a.asset)} isAdmin={isAdmin} onClose={() => setShowClusters(false)} onChanged={() => void reload()} />}
      {showHeartbeat && <HeartbeatModal assets={(data.assets || []).map((a) => a.asset)} isAdmin={isAdmin} onClose={() => setShowHeartbeat(false)} onChanged={() => void reload()} />}
    </div>
  );
}
