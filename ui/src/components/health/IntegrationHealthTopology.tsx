// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { formatZonedDateTime } from '@/lib/timezone';
import {
  Background,
  BaseEdge,
  Controls,
  EdgeLabelRenderer,
  Handle,
  MarkerType,
  MiniMap,
  Position,
  ReactFlow,
  getSmoothStepPath,
  useNodesState,
  type Edge,
  type EdgeProps,
  type Node,
  type NodeChange,
  type NodeProps,
  type XYPosition,
} from '@xyflow/react';
import { Boxes, Database, Network, RefreshCw, Server, ShieldCheck } from 'lucide-react';
import { useI18n } from '@/i18n';
import { SkeletonChart } from '@/components/ui/Skeleton';
import Button from '@/components/ui/Button';
import EmptyState from '@/components/ui/EmptyState';
import InfoHint from '@/components/ui/InfoHint';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import StatusBadge from '@/components/ui/StatusBadge';
import Toolbar from '@/components/ui/Toolbar';
import { fmtDecimal, fmtRate } from '@/lib/format';
import { useFlowAriaLabels } from '@/components/ui/flowLabels';
import type { GuardiumSNMPDevice } from './GuardiumSNMPMonitor';

// The Guardium topology shows only Guardium and what is below it (CM -> aggregator -> collector -> S-TAP/GIM -> database).
// Other integrations (Event Hubs / Kinesis / Filebeat etc.) are not shown here; their health lives in Stream Sources.

export interface HealthGIM {
  host: string;
  ip: string;
  status: string;
  // Stable code from the server (up | down | unknown); status is the appliance's own word, shown only in tooltips.
  state?: string;
  unit_type: string;
  version: string;
  parent_collector_host?: string;
  last_health_at: string;
}

export interface HealthSTAP {
  host: string;
  collector_host: string;
  status: string;
  // Stable code from the server (up | down | unknown); status is the appliance's own word, shown only in tooltips.
  state?: string;
  version: string;
  os_type: string;
  last_health_at: string;
  // Databases monitored by the S-TAP (from the Guardium health round): drawn under the S-TAP on the map.
  engines?: { db_type: string; instance?: string; port?: string; status?: string; state?: string; active: boolean }[];
}

export interface HealthAggregator {
  host: string;
  ip: string;
  status: string;
  // Stable code from the server (up | down | unknown); status is the appliance's own word, shown only in tooltips.
  state?: string;
  unit_type: string;
  version: string;
  last_health_at: string;
}

export interface HealthCollector {
  host: string;
  ip: string;
  status: string;
  // Stable code from the server (up | down | unknown); status is the appliance's own word, shown only in tooltips.
  state?: string;
  unit_type: string;
  version: string;
  parent_aggregator_host?: string;
  last_health_at: string;
  gims: HealthGIM[];
  staps: HealthSTAP[];
}

export interface HealthCM {
  cm_ip: string;
  name: string;
  status: string;
  // Stable code from the server (up | down | unknown); status is the appliance's own word, shown only in tooltips.
  state?: string;
  aggregators: HealthAggregator[];
  collectors: HealthCollector[];
  gims: HealthGIM[];
  other_units: { host: string; ip: string; status: string; state?: string; unit_type: string; version: string; last_health_at: string }[];
  unassigned_staps: HealthSTAP[];
}

export interface HealthTopologyDevices {
  cms: HealthCM[];
}

type HealthStatus = 'up' | 'down' | 'unknown';

type NodeKind = 'qubesight' | 'integration' | 'central_manager' | 'aggregator' | 'collector' | 'stap' | 'gim' | 'managed_unit' | 'database';

type HealthNodeData = {
  label: string;
  // The appliance's own status word (Active, Online, ...): tooltip only.
  raw?: string;
  detail: string;
  status: HealthStatus;
  kind: NodeKind;
  childCount?: number;
  ip?: string;
  telemetry?: GuardiumSNMPDevice;
};

type TopologyNode = Node<HealthNodeData, 'health'>;

type TFunc = (key: string, params?: Record<string, string | number>) => string;

function childCountText(kind: NodeKind, count: number, t: TFunc): string {
  if (kind === 'qubesight') return t('healthC.topology.childIntegrations', { n: count });
  if (kind === 'integration') return t('healthC.topology.cmsCount', { n: count });
  if (kind === 'aggregator') return t('healthC.topology.childCollectors', { n: count });
  if (kind === 'stap') return t('healthC.topology.childDatabases', { n: count });
  return t('healthC.topology.childNodes', { n: count });
}

const statusStyle: Record<HealthStatus, string> = {
  up: 'border-success/45 bg-surface text-success',
  down: 'border-danger/55 bg-surface text-danger',
  unknown: 'border-border bg-surface text-muted',
};

/** Health of a device: the server's stable state code; the appliance word is only a fallback for older servers. */
function normalizeStatus(value: string | undefined, state?: string): HealthStatus {
  if (state === 'up' || state === 'down' || state === 'unknown') return state;
  const status = (value || '').trim().toLowerCase();
  if (['active', 'online', 'connected', 'healthy', 'up', 'success'].includes(status)) return 'up';
  if (['inactive', 'offline', 'failed', 'error', 'down', 'disabled', 'disconnected'].includes(status)) return 'down';
  return 'unknown';
}

function HealthTopologyNode({ data }: NodeProps<TopologyNode>) {
  const { t } = useI18n();
  const statusLabel: Record<HealthStatus, string> = {
    up: t('healthC.topology.statusUp'),
    down: t('healthC.topology.statusDown'),
    unknown: t('healthC.topology.statusUnknown'),
  };
  const Icon = data.kind === 'central_manager'
    ? Server
    : data.kind === 'aggregator'
      ? Boxes
      : data.kind === 'collector'
      ? Network
      : data.kind === 'stap'
        ? ShieldCheck
        : data.kind === 'gim'
          ? Boxes
          : data.kind === 'managed_unit'
            ? Server
          : Database;

  const telemetry = data.telemetry;
  const telemetryTitle = telemetry ? [
    t('healthC.topology.telemetryHead', { host: telemetry.host, state: telemetry.status === 'up' ? t('healthC.topology.statusUp') : telemetry.status === 'down' ? t('healthC.topology.statusDown') : telemetry.status, at: formatZonedDateTime(telemetry.collected_at) }),
    t('healthC.topology.telemetryResources', {
      cpu: fmtDecimal(telemetry.metrics.cpu_used_percent, 1),
      mem: fmtDecimal(telemetry.metrics.memory_used_percent, 1),
      disk: fmtDecimal(telemetry.metrics.root_disk_used_percent, 1),
    }),
    t('healthC.topology.telemetryNetwork', {
      rx: formatNetworkRate(telemetry.metrics.network_rx_bytes_per_second, t),
      tx: formatNetworkRate(telemetry.metrics.network_tx_bytes_per_second, t),
    }),
    telemetry.error || '',
    telemetry.status !== 'up' ? telemetry.details?.warning || '' : '',
  ].filter(Boolean).join('\n') : `${data.label}: ${statusLabel[data.status]}${data.raw ? ` (${data.raw})` : ''}`;
  return (
    <div className={`health-topology-node w-[240px] rounded-lg border px-3 py-2.5 cursor-grab active:cursor-grabbing select-none ${statusStyle[data.status]}`} title={telemetryTitle}>
      <Handle type="target" position={Position.Top} isConnectable={false} className="!pointer-events-none !h-px !w-px !min-w-0 !min-h-0 !border-0 !bg-transparent !opacity-0" />
      <div className="flex items-start gap-2">
        <Icon className="mt-0.5 h-3.5 w-3.5 shrink-0" />
        <div className="min-w-0">
          <p className="truncate text-xs font-semibold text-foreground">{data.label}</p>
          <p className="mt-0.5 truncate text-xs text-muted">{data.detail}</p>
          {typeof data.childCount === 'number' && data.childCount > 0 && (
            <p className="mt-1 text-xs font-medium">{childCountText(data.kind, data.childCount, t)}</p>
          )}
        </div>
        <StatusBadge className="ml-auto shrink-0" tone={data.status === 'up' ? 'ok' : data.status === 'down' ? 'danger' : 'neutral'} label={statusLabel[data.status]} />
      </div>
      <Handle type="source" position={Position.Bottom} isConnectable={false} className="!pointer-events-none !h-px !w-px !min-w-0 !min-h-0 !border-0 !bg-transparent !opacity-0" />
    </div>
  );
}

const nodeTypes = { health: HealthTopologyNode };

type TrafficEdgeData = {
  sourceName: string;
  targetName: string;
  sourceTelemetry?: GuardiumSNMPDevice;
  targetTelemetry?: GuardiumSNMPDevice;
};
type TrafficEdgeType = Edge<TrafficEdgeData>;

function formatNetworkRate(value: number | undefined, t: TFunc) {
  if (value === undefined || !Number.isFinite(value)) return t('healthC.topology.waitingSecondSample');
  return fmtRate(value);
}

function TrafficFlowEdge(props: EdgeProps<TrafficEdgeType>) {
  const { t } = useI18n();
  const [hovered, setHovered] = useState(false);
  const [path, labelX, labelY] = getSmoothStepPath(props);
  const data = props.data;
  const endpoints: Array<{ role: string; name: string; sample?: GuardiumSNMPDevice }> = data ? [
    { role: t('healthC.topology.roleSource'), name: data.sourceName, sample: data.sourceTelemetry },
    { role: t('healthC.topology.roleTarget'), name: data.targetName, sample: data.targetTelemetry },
  ] : [];
  return (
    <>
      <BaseEdge id={props.id} path={path} markerEnd={props.markerEnd} style={props.style} />
      <path d={path} fill="none" stroke="var(--primary)" strokeWidth={1.5} strokeDasharray="4 9" className="health-topology-flow-edge-motion" pointerEvents="none" />
      <path d={path} fill="none" stroke="transparent" strokeWidth={18} pointerEvents="stroke" onMouseEnter={() => setHovered(true)} onMouseLeave={() => setHovered(false)} />
      {hovered && data && (
        <EdgeLabelRenderer>
          <div className="pointer-events-none absolute z-50 rounded-md border border-border bg-surface px-3 py-2 text-xs text-foreground shadow-overlay" style={{ transform: `translate(-50%, -50%) translate(${labelX}px,${labelY}px)` }}>
            <p className="mb-1 font-semibold">{t('healthC.topology.edgeTitle')}</p>
            {endpoints.map(({ role, name, sample }) => <p key={role} className="whitespace-nowrap">{role}: {name}, RX {formatNetworkRate(sample?.metrics.network_rx_bytes_per_second, t)} / TX {formatNetworkRate(sample?.metrics.network_tx_bytes_per_second, t)}</p>)}
            <p className="mt-1 max-w-64 whitespace-normal text-muted">{t('healthC.topology.edgeNote')}</p>
          </div>
        </EdgeLabelRenderer>
      )}
    </>
  );
}

const edgeTypes = { healthTraffic: TrafficFlowEdge };

function edge(id: string, source: string, target: string, data: TrafficEdgeData): Edge {
  return {
    id,
    source,
    target,
    type: 'healthTraffic',
    data,
    animated: true,
    zIndex: 2,
    markerEnd: { type: MarkerType.ArrowClosed, color: 'var(--primary)', width: 14, height: 14 },
    style: { stroke: 'var(--primary)', strokeWidth: 2, opacity: 0.78, strokeDasharray: '7 5' },
  };
}

function matchesFilter(status: HealthStatus, filter: HealthStatus | 'all') {
  return filter === 'all' || status === filter;
}

interface IntegrationHealthTopologyProps {
  devices: HealthTopologyDevices | null;
  hasGuardiumIntegration: boolean;
  snmpDevices?: GuardiumSNMPDevice[];
  loading?: boolean;
  onRefresh: () => Promise<void> | void;
  /** Health sub-view switch, drawn first in the toolbar row. */
  lead?: React.ReactNode;
}

export default function IntegrationHealthTopology({ devices, hasGuardiumIntegration, snmpDevices = [], loading = false, onRefresh, lead }: IntegrationHealthTopologyProps) {
  const { t } = useI18n();
  const flowLabels = useFlowAriaLabels();
  const [filter, setFilter] = useState<HealthStatus | 'all'>('all');
  const [search, setSearch] = useState('');
  const [showStaps, setShowStaps] = useState(true);
  const [refreshing, setRefreshing] = useState(false);
  const [flowNodes, setFlowNodes, onNodesChange] = useNodesState<Node>([]);
  const snmpByAddress = useMemo(() => {
    const map = new Map<string, GuardiumSNMPDevice>();
    for (const sample of snmpDevices) {
      for (const address of [sample.ip, sample.host]) {
        if (address) map.set(address.trim().toLowerCase(), sample);
      }
    }
    return map;
  }, [snmpDevices]);
  const draggedPositions = useRef(new Map<string, XYPosition>());
  const handleNodesChange = useCallback((changes: NodeChange<Node>[]) => {
    for (const change of changes) {
      if (change.type === 'position' && change.position) {
        draggedPositions.current.set(change.id, change.position);
      }
    }
    onNodesChange(changes);
  }, [onNodesChange]);

  const refreshAll = useCallback(async () => {
    setRefreshing(true);
    try {
      await onRefresh();
    } finally {
      setRefreshing(false);
    }
  }, [onRefresh]);

  const { nodes, edges, counts } = useMemo(() => {
    const graphNodes: Node[] = [];
    const graphEdges: Edge[] = [];
    const visibleNodeIDs = new Set<string>();
    const telemetryByNode = new Map<string, { label: string; telemetry?: GuardiumSNMPDevice }>();
    const query = search.trim().toLocaleLowerCase('tr-TR');
    const include = (label: string, status: HealthStatus) =>
      matchesFilter(status, filter) && (!query || label.toLocaleLowerCase('tr-TR').includes(query));
    const addNode = (node: Node) => {
      const typed = node as TopologyNode;
      const ip = typed.data.ip?.trim().toLowerCase();
      const telemetry = ip ? snmpByAddress.get(ip) : undefined;
      typed.data = { ...typed.data, telemetry };
      telemetryByNode.set(node.id, { label: typed.data.label, telemetry });
      graphNodes.push(typed);
      visibleNodeIDs.add(node.id);
    };
    const addEdge = (id: string, source: string, target: string) => {
      if (visibleNodeIDs.has(source) && visibleNodeIDs.has(target)) {
        const sourceNode = telemetryByNode.get(source);
        const targetNode = telemetryByNode.get(target);
        graphEdges.push(edge(id, source, target, {
          sourceName: sourceNode?.label || source,
          targetName: targetNode?.label || target,
          sourceTelemetry: sourceNode?.telemetry,
          targetTelemetry: targetNode?.telemetry,
        }));
      }
    };
    let up = 0;
    let down = 0;
    let unknown = 0;
    const count = (status: HealthStatus) => {
      if (status === 'up') up += 1;
      else if (status === 'down') down += 1;
      else unknown += 1;
    };
    const CARD_WIDTH = 240;
    const CARD_GAP = 36;
    const LEVEL_GAP = 120;
    const leafWidth = CARD_WIDTH + CARD_GAP;
    const nodePosition = (x: number, y: number) => ({ position: { x, y }, sourcePosition: Position.Bottom, targetPosition: Position.Top });
    const cms = hasGuardiumIntegration ? (devices?.cms || []) : [];
    const cmStates = cms.map((cm) => normalizeStatus(cm.status, cm.state));
    const guardiumStatus: HealthStatus = cmStates.length === 0
      ? 'unknown'
      : cmStates.includes('down') ? 'down' : cmStates.every((status) => status === 'up') ? 'up' : 'unknown';

    // dbs: databases monitored by the S-TAP (one more row under the leaf); the leaf's width covers them.
    type DB = { id: string; label: string; detail: string; status: HealthStatus; raw?: string };
    type Leaf = { id: string; label: string; detail: string; status: HealthStatus; raw?: string; kind: NodeKind; ip?: string; dbs?: DB[] };
    const stapDBs = (leafID: string, stap: HealthSTAP): DB[] => (stap.engines || []).map((e, i) => ({
      id: `${leafID}-db-${i}`,
      label: `${e.db_type || 'DB'}${e.port ? `:${e.port}` : ''}`,
      detail: e.instance || t('healthC.topology.databaseDetail'),
      status: e.state === 'up' || e.state === 'down' || e.state === 'unknown' ? e.state : e.active ? 'up' : 'down',
      raw: e.status,
    }));
    const leafSpan = (leaf: Leaf) => Math.max(CARD_WIDTH, (leaf.dbs?.length || 0) * leafWidth - CARD_GAP);
    type CollectorBranch = { id: string; label: string; detail: string; status: HealthStatus; raw?: string; ip: string; leaves: Leaf[] };
    type AggregatorBranch = { id: string; label: string; detail: string; status: HealthStatus; raw?: string; ip: string; collectors: CollectorBranch[] };
    type CMBranch = { id: string; label: string; detail: string; status: HealthStatus; raw?: string; aggregators: AggregatorBranch[]; collectors: CollectorBranch[]; leaves: Leaf[] };

    const cmBranches: CMBranch[] = cms.map((cm, cmIndex) => {
      const cmID = `cm-${cm.cm_ip}`;
      const collectorBranches: CollectorBranch[] = (cm.collectors || []).map((collector, collectorIndex) => {
        const collectorID = `${cmID}-collector-${collectorIndex}`;
        const leaves: Leaf[] = [
          ...(collector.gims || []).map((gim, index) => ({ id: `${collectorID}-gim-${index}`, label: gim.host, detail: t('healthC.topology.nodeDetail', { role: t('guardHealth.role.gim_client'), v: gim.ip || gim.version || t('healthC.topology.noIp') }), status: normalizeStatus(gim.status, gim.state), raw: gim.status, kind: 'gim' as NodeKind, ip: gim.ip })),
          ...(showStaps ? (collector.staps || []).map((stap, index) => ({ id: `${collectorID}-stap-${index}`, label: stap.host, detail: t('healthC.topology.nodeDetail', { role: t('guardHealth.role.stap'), v: stap.version || stap.os_type || t('healthC.topology.noVersion') }), status: normalizeStatus(stap.status, stap.state), raw: stap.status, kind: 'stap' as NodeKind, dbs: stapDBs(`${collectorID}-stap-${index}`, stap) })) : []),
        ];
        return { id: collectorID, label: collector.host, detail: t('healthC.topology.nodeDetail', { role: t('guardHealth.role.collector'), v: collector.ip || collector.version || t('healthC.topology.noIp') }), status: normalizeStatus(collector.status, collector.state), raw: collector.status, ip: collector.ip, leaves };
      });
      const aggregators = (cm.aggregators || []).map((aggregator, index) => {
        const aggregatorID = `${cmID}-aggregator-${index}`;
        const collectorIndices = (cm.collectors || []).map((collector, collectorIndex) => {
          const parent = (collector.parent_aggregator_host || '').trim().toLowerCase();
          const matches = parent && [aggregator.host, aggregator.ip].some((value) => value.trim().toLowerCase() === parent);
          return matches || ((cm.aggregators || []).length === 1 && !parent) ? collectorIndex : -1;
        }).filter((collectorIndex) => collectorIndex >= 0);
        return { id: aggregatorID, label: aggregator.host, detail: t('healthC.topology.nodeDetail', { role: t('guardHealth.role.aggregator'), v: aggregator.ip || aggregator.version || t('healthC.topology.noIp') }), status: normalizeStatus(aggregator.status, aggregator.state), raw: aggregator.status, ip: aggregator.ip, collectors: collectorIndices.map((collectorIndex) => collectorBranches[collectorIndex]) };
      });
      const assignedCollectorIDs = new Set(aggregators.flatMap((aggregator) => aggregator.collectors.map((collector) => collector.id)));
      const directCollectors = collectorBranches.filter((collector) => !assignedCollectorIDs.has(collector.id));
      const cmLeaves: Leaf[] = [
        ...(cm.other_units || []).map((unit, index) => ({ id: `${cmID}-managed-unit-${index}`, label: unit.host || unit.ip, detail: t('healthC.topology.nodeDetail', { role: unit.unit_type || t('guardHealth.role.unit'), v: unit.ip || unit.version || t('healthC.topology.noIp') }), status: normalizeStatus(unit.status, unit.state), raw: unit.status, kind: 'managed_unit' as NodeKind, ip: unit.ip })),
        ...(cm.gims || []).map((gim, index) => ({ id: `${cmID}-gim-${index}`, label: gim.host, detail: t('healthC.topology.nodeDetail', { role: t('guardHealth.role.gim_client'), v: gim.ip || gim.version || t('healthC.topology.noIp') }), status: normalizeStatus(gim.status, gim.state), raw: gim.status, kind: 'gim' as NodeKind, ip: gim.ip })),
        ...(showStaps ? (cm.unassigned_staps || []).map((stap, index) => ({ id: `${cmID}-unassigned-stap-${index}`, label: stap.host, detail: t('healthC.topology.stapUnassigned', { collector: stap.collector_host }), status: normalizeStatus(stap.status, stap.state), raw: stap.status, kind: 'stap' as NodeKind, dbs: stapDBs(`${cmID}-unassigned-stap-${index}`, stap) })) : []),
      ];
      return { id: cmID, label: cm.name || t('guardHealth.role.central_manager'), detail: cm.cm_ip || `${t('guardHealth.role.central_manager')} ${cmIndex + 1}`, status: normalizeStatus(cm.status, cm.state), raw: cm.status, aggregators, collectors: directCollectors, leaves: cmLeaves };
    });

    const collectorSpan = (collector: CollectorBranch) => Math.max(CARD_WIDTH, collector.leaves.reduce((sum, leaf) => sum + leafSpan(leaf), 0) + Math.max(0, collector.leaves.length - 1) * CARD_GAP);
    const aggregatorSpan = (aggregator: AggregatorBranch) => Math.max(CARD_WIDTH, aggregator.collectors.reduce((sum, collector) => sum + collectorSpan(collector), 0) + Math.max(0, aggregator.collectors.length - 1) * CARD_GAP);
    const cmChildrenWidth = (cm: CMBranch) => {
      const branchWidths = [...cm.aggregators.map(aggregatorSpan), ...cm.collectors.map(collectorSpan), ...cm.leaves.map(leafSpan)];
      return Math.max(CARD_WIDTH, branchWidths.reduce((sum, width) => sum + width, 0) + Math.max(0, branchWidths.length - 1) * CARD_GAP);
    };
    const cmWidths = cmBranches.map(cmChildrenWidth);
    const cmStarts: number[] = [];
    let totalGuardiumWidth = cmWidths.reduce((sum, width) => sum + width, 0) + Math.max(0, cmWidths.length - 1) * 100;
    if (hasGuardiumIntegration && cmBranches.length === 0) totalGuardiumWidth = CARD_WIDTH;
    let cmCursor = 0;
    cmWidths.forEach((width, index) => {
      cmStarts.push(cmCursor);
      cmCursor += width + (index < cmWidths.length - 1 ? 100 : 0);
    });
    const guardiumSpan = Math.max(CARD_WIDTH, totalGuardiumWidth);
    const guardiumX = (guardiumSpan - CARD_WIDTH) / 2;
    const guardiumID = 'integration-guardium';
    const ySource = 24;
    const yCM = ySource + LEVEL_GAP;
    const yAggregator = yCM + LEVEL_GAP;
    const yCollector = yAggregator + LEVEL_GAP;
    const yLeaf = yCollector + LEVEL_GAP;

    if (!hasGuardiumIntegration) return { nodes: graphNodes, edges: graphEdges, counts: { up, down, unknown } };
    count(guardiumStatus);
    addNode({ id: guardiumID, type: 'health', draggable: true, zIndex: 10, ...nodePosition(guardiumX, ySource), data: { label: 'Guardium', detail: cms.length ? t('healthC.topology.cmsCount', { n: cms.length }) : t('healthC.topology.cmPending'), status: guardiumStatus, kind: 'integration' } } as TopologyNode); // CM count is already in the detail (no repeat)

    cmBranches.forEach((cm, cmIndex) => {
      const cmX = cmStarts[cmIndex] + cmWidths[cmIndex] / 2 - CARD_WIDTH / 2;
      count(cm.status);
      if (include(`${cm.label} ${cm.detail}`, cm.status)) {
        addNode({ id: cm.id, type: 'health', draggable: true, zIndex: 10, ...nodePosition(cmX, yCM), data: { label: cm.label, detail: cm.detail, status: cm.status, raw: cm.raw, kind: 'central_manager', ip: cm.detail, childCount: cm.aggregators.length + cm.collectors.length + cm.leaves.length } } as TopologyNode);
        addEdge(`${guardiumID}-${cm.id}`, guardiumID, cm.id);
      }

      const branches: Array<{ id: string; width: number; draw: (x: number) => void }> = [];
      cm.aggregators.forEach((aggregator) => {
        const width = aggregatorSpan(aggregator);
        branches.push({ id: aggregator.id, width, draw: (x) => {
          const center = x + width / 2;
          count(aggregator.status);
          if (include(aggregator.label, aggregator.status)) {
            addNode({ id: aggregator.id, type: 'health', draggable: true, zIndex: 10, ...nodePosition(center - CARD_WIDTH / 2, yAggregator), data: { label: aggregator.label, detail: aggregator.detail, status: aggregator.status, raw: aggregator.raw, kind: 'aggregator', ip: aggregator.ip, childCount: aggregator.collectors.length } } as TopologyNode);
            addEdge(`${cm.id}-${aggregator.id}`, cm.id, aggregator.id);
          }
          let childX = x;
          aggregator.collectors.forEach((collector) => {
            const childWidth = collectorSpan(collector);
            drawCollector(collector, childX, yCollector, yLeaf, aggregator.id);
            childX += childWidth + CARD_GAP;
          });
        } });
      });
      cm.collectors.forEach((collector) => {
        const width = collectorSpan(collector);
        branches.push({ id: collector.id, width, draw: (x) => drawCollector(collector, x, yAggregator, yLeaf, cm.id) });
      });
      cm.leaves.forEach((leaf) => branches.push({ id: leaf.id, width: leafSpan(leaf), draw: (x) => drawLeaf(leaf, x, yAggregator, cm.id) }));
      let branchX = cmStarts[cmIndex];
      branches.forEach((branch) => {
        branch.draw(branchX);
        branchX += branch.width + CARD_GAP;
      });
    });

    function drawCollector(collector: CollectorBranch, x: number, nodeY: number, leavesY: number, parentID: string) {
      const width = collectorSpan(collector);
      const center = x + width / 2;
      count(collector.status);
      if (include(collector.label, collector.status)) {
        addNode({ id: collector.id, type: 'health', draggable: true, zIndex: 10, ...nodePosition(center - CARD_WIDTH / 2, nodeY), data: { label: collector.label, detail: collector.detail, status: collector.status, raw: collector.raw, kind: 'collector', ip: collector.ip, childCount: collector.leaves.length } } as TopologyNode);
        addEdge(`${parentID}-${collector.id}`, parentID, collector.id);
      }
      const childTotalWidth = collector.leaves.reduce((sum, leaf) => sum + leafSpan(leaf), 0) + Math.max(0, collector.leaves.length - 1) * CARD_GAP;
      let leafX = center - Math.max(0, childTotalWidth) / 2;
      collector.leaves.forEach((leaf) => {
        drawLeaf(leaf, leafX, leavesY, collector.id);
        leafX += leafSpan(leaf) + CARD_GAP;
      });
    }

    // A leaf (S-TAP, GIM, unit) is centered in its own width starting at x; the S-TAP's databases sit one row below, centered under the leaf.
    function drawLeaf(leaf: Leaf, x: number, y: number, parentID: string) {
      const span = leafSpan(leaf);
      const leafX = x + (span - CARD_WIDTH) / 2;
      count(leaf.status);
      const shown = include(leaf.label, leaf.status);
      if (shown) {
        addNode({ id: leaf.id, type: 'health', draggable: true, zIndex: 10, ...nodePosition(leafX, y), data: { label: leaf.label, detail: leaf.detail, status: leaf.status, raw: leaf.raw, kind: leaf.kind, childCount: leaf.dbs?.length || undefined } } as TopologyNode);
        addEdge(`${parentID}-${leaf.id}`, parentID, leaf.id);
      }
      let dbX = x + (span - ((leaf.dbs?.length || 0) * leafWidth - CARD_GAP)) / 2;
      (leaf.dbs || []).forEach((db) => {
        count(db.status);
        if (shown && include(db.label, db.status)) {
          addNode({ id: db.id, type: 'health', draggable: true, zIndex: 10, ...nodePosition(dbX, y + LEVEL_GAP), data: { label: db.label, detail: db.detail, status: db.status, raw: db.raw, kind: 'database' } } as TopologyNode);
          addEdge(`${leaf.id}-${db.id}`, leaf.id, db.id);
        }
        dbX += leafWidth;
      });
    }

    return { nodes: graphNodes, edges: graphEdges, counts: { up, down, unknown } };
  }, [devices, filter, hasGuardiumIntegration, search, showStaps, snmpByAddress, t]);

  useEffect(() => {
    setFlowNodes(nodes.map((node) => {
      const position = draggedPositions.current.get(node.id);
      return position ? { ...node, position } : node;
    }));
  }, [nodes, setFlowNodes]);

  return (
    // Full width; on wide, tall screens (fit:) the map fills the remaining height (the page does not scroll).
    <section className="w-full min-w-0 space-y-3 fit:flex-1 fit:min-h-0 fit:flex fit:flex-col fit:space-y-0 fit:gap-3" aria-labelledby="integration-topology-title">
      <Toolbar
        segmented={lead}
        search={{ value: search, onChange: setSearch, placeholder: t('healthC.topology.searchPlaceholder'), label: t('healthC.topology.searchPlaceholder'), widthClass: 'w-44 2xl:w-56' }}
        filters={
          <SegmentedFilter
            label={t('healthC.topology.title')}
            value={filter}
            onChange={(v) => setFilter(v as typeof filter)}
            options={[
              { id: 'all', label: t('healthC.topology.filterAll') },
              { id: 'up', label: t('healthC.topology.statusUp'), count: counts.up },
              { id: 'down', label: t('healthC.topology.statusDown'), count: counts.down },
              { id: 'unknown', label: t('healthC.topology.statusUnknown'), count: counts.unknown },
            ]}
          />
        }
        actions={
          <>
            <Button variant="secondary" size="sm" onClick={() => void refreshAll()} disabled={refreshing}>
              <RefreshCw className={`h-3.5 w-3.5 ${refreshing ? 'animate-spin' : ''}`} />{t('healthC.topology.refresh')}
            </Button>
          </>
        }
      />
      <div className="overflow-hidden rounded-lg border border-border bg-surface fit:flex-1 fit:min-h-0 fit:flex fit:flex-col">
        <div className="flex items-center gap-1.5 border-b border-border-strong px-4 py-2.5">
          <h3 id="integration-topology-title" className="text-sm font-medium text-foreground">{t('healthC.topology.title')}</h3>
          <InfoHint text={t('healthC.topology.description')} />
          {hasGuardiumIntegration && (
            <Button className="ml-auto" variant="ghost" size="sm" onClick={() => setShowStaps((current) => !current)} aria-pressed={!showStaps}>
              {showStaps ? t('healthC.topology.collapseStaps') : t('healthC.topology.showStaps')}
            </Button>
          )}
        </div>
        <div className="h-[680px] min-h-[520px] bg-background fit:h-auto fit:flex-1 fit:min-h-[420px]">
          {loading && !devices ? (
            <div className="h-full p-4" role="status" aria-label={t('healthC.topology.loading')}><SkeletonChart className="h-full min-h-[320px]" /></div>
          ) : nodes.length === 0 ? (
            <div className="flex h-full items-center justify-center"><EmptyState title={t('healthC.topology.empty')} /></div>
          ) : (
            <ReactFlow className="health-topology-flow" ariaLabelConfig={flowLabels} nodes={flowNodes} edges={edges} onNodesChange={handleNodesChange} nodeTypes={nodeTypes} edgeTypes={edgeTypes} fitView minZoom={0.06} maxZoom={1.5} nodesDraggable nodesConnectable={false} elevateNodesOnSelect onlyRenderVisibleElements proOptions={{ hideAttribution: true }}>
              <Background gap={18} size={1} color="var(--border)" />
              <Controls className="health-topology-controls" showInteractive={false} />
              <MiniMap className="health-topology-minimap" style={{ width: 260, height: 190 }} bgColor="var(--surface)" maskColor="color-mix(in srgb, var(--background) 32%, transparent)" maskStrokeColor="var(--primary)" maskStrokeWidth={1.5} pannable zoomable nodeBorderRadius={3} nodeStrokeWidth={2} nodeColor="var(--surface-2)" nodeStrokeColor={(node) => {
                const status = (node.data as HealthNodeData | undefined)?.status;
                return status === 'up' ? 'var(--success)' : status === 'down' ? 'var(--danger)' : 'var(--muted-foreground)';
              }} />
            </ReactFlow>
          )}
        </div>
      </div>
    </section>
  );
}
