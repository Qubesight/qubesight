// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import InfoHint from '@/components/ui/InfoHint';
import { Fragment, createContext, useCallback, useContext, useEffect, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore, type ReactNode } from 'react';
import {
  Background,
  BaseEdge,
  Controls,
  EdgeLabelRenderer,
  Handle,
  MarkerType,
  Position,
  ReactFlow,
  getSmoothStepPath,
  useNodesInitialized,
  useNodesState,
  useReactFlow,
  useStore,
  type Edge,
  type EdgeProps,
  type Node,
  type NodeChange,
  type NodeProps,
  type XYPosition,
} from '@xyflow/react';
import { Activity, Archive, Bell, Boxes, Cloud, Cpu, Database, FileText, GitBranch, Globe, HardDrive, Inbox, KeyRound, Layers, Mail, Network, RadioTower, RefreshCw, Server, ShieldCheck, Users, Waypoints, X, Lock, DatabaseBackup } from 'lucide-react';
import { SkeletonChart } from '@/components/ui/Skeleton';
import { Card, CardHeader } from '@/components/ui/Card';
import DataTable from '@/components/ui/DataTable';
import { Kpi, KpiRow } from '@/components/ui/Kpi';
import Notice from '@/components/ui/Notice';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import StatusBadge from '@/components/ui/StatusBadge';
import Toolbar from '@/components/ui/Toolbar';
import Switch from '@/components/ui/Switch';
import Button from '@/components/ui/Button';
import { useSubTab } from '@/components/shell/SubTabs';
import { useI18n } from '@/i18n';
import { fmtBytes, fmtDecimal, portRanges } from '@/lib/format';
import { useFlowAriaLabels } from '@/components/ui/flowLabels';
import { formatZonedDateTime } from '@/lib/timezone';
import Link from 'next/link';
import { Modal, fmtAgo, useLoc, type Loc } from '../shared';
import { reachReason, type NodeReach } from './types';
import { localizeApiBody } from '@/lib/apiError';

// Cluster map: GET /api/v1/assurance/cluster/map (backend: assurance_cluster_map.go). Servers are boxes, components are cards inside them;
// the same component sits on the same row in every server, so replication arrows run horizontally and the log flow runs vertically. Refreshes every 10 s.

type State = 'up' | 'down' | 'missing' | 'unknown';

/** enc: mtls (TLS + mutual certificate) | tls | encrypted (non-TLS encryption) | plain; exposure: network | local (127.0.0.1) | internal (container network); bind: published address. */
type Enc = 'mtls' | 'tls' | 'encrypted' | 'plain' | '';
interface MapPort { port: number; proto: string; purpose: Loc; tls: boolean; host?: string; key?: string; enc?: Enc; auth?: Loc; exposure?: string; bind?: string }
interface MapComponent { id: string; container?: string; state: State; status?: string; role?: string; /** Product-supplied role in both languages (falls back to role). */ role_loc?: Loc; ports: MapPort[]; /** Reason when red (container state, health check, cluster probe). */ reason?: Loc }
interface MapSender { address: string; connections: number; tls_connections?: number }
interface MapCH { window_sec: number; inserted_rows: number; fetched_rows: number; queue_size: number; delay_sec: number; error?: string }
interface MapArchiveInfo { node: string; endpoint: string; reach: { node: string; reachable: boolean; confirmed: boolean; reason?: string; since?: string }[]; firewall: { from: string; port: number; rule: string }[] }
interface MapNode {
  name: string; address: string; role: string; archive?: boolean; managed: boolean; ssh: boolean; error?: string; /** English text of error */ error_en?: string; vip_holder: boolean; outdated?: string[]; egress_ip?: string;
  components: MapComponent[]; senders: MapSender[]; ch?: MapCH;
  /** Image tag of the running application services (control-plane, worker, ui, gateway). */
  versions?: Record<string, string>;
  /** Reachability and last-seen time derived from component state. */
  reach?: NodeReach;
  /** Product containers that have no row on the map. */
  others?: { name: string; state: string; status?: string; ports?: string }[];
}

/** Version line: control-plane tag first; other services by name only when they differ. */
export function versionLine(v: Record<string, string> | undefined, t: (k: string) => string): string {
  if (!v) return '';
  const cp = v['control-plane'];
  const parts: string[] = cp ? [`v${cp}`] : [];
  for (const k of ['worker', 'ui', 'gateway']) {
    if (v[k] && v[k] !== cp) parts.push(`${t(`assurance.continuity.map.ver.${k}`)} ${v[k]}`);
  }
  return parts.join(', ');
}
export { runningDiffers } from './versionCompare';
interface MapConsumer { node?: string; client_id: string; host: string; partitions: string[]; lag: number }
interface MapLink { dir: 'in' | 'out'; proto: string; port: number; component: string; target?: string; purpose: Loc; nodes: string[]; once?: boolean; targets?: string[]; source_ips?: string[]; via_vip?: boolean; enc?: Enc; auth?: Loc }
interface MapIntegration {
  id: string; kind: string; name: string; remote?: string; enabled: boolean; configured?: boolean; status?: string; links: MapLink[];
  events_hour: number; senders?: string[]; warnings: Loc[];
  members?: MapIntegration[]; // individual sources in a merged card (Guardium archives)
}
interface AccessRule { category: string; from: string; to: string; /** Both languages of from/to (absent in old responses). */ from_loc?: Loc; to_loc?: Loc; port: number; proto: string; purpose: Loc; configured: boolean; enc?: Enc }

// Guardium archive servers are grouped into one card (separate cards scattered the map); their connections merge.
function groupIntegrations(list: MapIntegration[]): MapIntegration[] {
  const restores = list.filter((x) => x.kind === 'restore');
  if (restores.length <= 1) return list;
  const merged: MapIntegration = {
    id: 'restore:*', kind: 'restore', name: String(restores.length), remote: restores.map((r) => r.remote).filter(Boolean).join(', '),
    enabled: restores.some((r) => r.enabled), configured: true, events_hour: -1, warnings: restores.flatMap((r) => r.warnings),
    links: restores.flatMap((r) => r.links), members: restores,
  };
  const out: MapIntegration[] = [];
  let placed = false;
  for (const x of list) {
    if (x.kind !== 'restore') out.push(x);
    else if (!placed) { out.push(merged); placed = true; }
  }
  return out;
}
interface ClusterMapResp {
  access?: AccessRule[];
  checked_at: string;
  node?: string;
  tls: boolean;
  vip?: { address: string; prefix: number; port: number; holder?: string; up: boolean; error?: string; error_en?: string; /** aws-nlb: address is the internal NLB's name (no carrying node) */ provider?: string; targets?: string };
  nodes: MapNode[];
  archive?: MapArchiveInfo;
  queue: { error?: string; error_en?: string; topics: { name: string; partitions: number; end_offset: number; rate: number; /** leader broker per partition, in partition order (-1 = none) */ leaders?: number[] }[]; consumers: MapConsumer[]; brokers: { id: number; node?: string; address: string; up: boolean; leaders: number }[]; rate_window_sec: number };
  status: { problems: Loc[]; postgres: { members: { name: string; role: string; state: string; host: string; port: number; lag_bytes: number }[] }; redpanda?: { min_replication?: number } };
  integrations?: MapIntegration[];
  vector_hour?: number;
  /** Target version from the cluster definition. */
  version?: string;
}

// Row order = log flow (top to bottom); keepalived is at the bottom (the virtual-IP arrow descends past the header to Vector).
const MAP_VIEWS = ['servers', 'graph', 'access'];
const ROWS = ['vector', 'redpanda', 'worker', 'clickhouse', 'keeper', 'postgres', 'etcd', 'archive', 'control-plane', 'gateway', 'keepalived'];
const CARD_W = 250;
const CARD_H = 64;
const BOX_W = CARD_W + 28;
const COL_GAP = 170;
const HEADER_H = 64;
const ROW_H = 112;
// Top band: the virtual IP and the external cards attached to it (inbound on the left, outbound from the VIP on the right) sit ABOVE the cluster frame in a separate
// band; arrows never touch the frame or server boxes. The virtual IP is in the middle of the band, cards are lined up on both sides.
const BAND_TOP = 60;
const BAND_STEP = 100;
// Gap between the band and the server boxes: the horizontal segments and labels of the arrows descending from the virtual IP to Vector turn in this space.
const BAND_GAP = 170;
const FRAME_PAD = 40; // padding between the cluster frame and the server boxes
const FRAME_TOP = 50;
const SIDE_GAP = 230; // gap between the side columns and the frame (room for labels)
const SIDE_STEP = 150;

const icons: Record<string, typeof Server> = {
  guardium: RadioTower, eventhub: Cloud, kinesis: Cloud, filebeat: FileText, restore: Archive,
  vector: Inbox, redpanda: Layers, worker: Cpu, clickhouse: Database, keeper: ShieldCheck, postgres: Database, etcd: GitBranch,
  'control-plane': Boxes, gateway: Globe, keepalived: Network, cold_store: Lock, backup_store: DatabaseBackup,
  mail: Mail, notify: Bell, ldap: Users, sso: KeyRound, sftp: HardDrive,
};

const stateStyle: Record<State | 'warn', string> = {
  warn: 'border-warning bg-surface text-warning',
  up: 'border-success bg-surface text-success',
  down: 'border-danger bg-surface text-danger',
  missing: 'border-danger bg-surface text-danger',
  unknown: 'border-border bg-surface text-muted',
};

type Sel = { kind: 'component'; node: string; id: string } | { kind: 'server'; node: string } | { kind: 'vip' } | { kind: 'sources' } | { kind: 'integration'; id: string } | { kind: 'edge'; id: string };

/** Arrow details (on click): title, rows, encryption and authentication. */
type EdgeInfo = { title: string; rows: [string, string][]; enc?: Enc | 'mixed'; auth?: Loc[]; purpose?: Loc[]; /** Several ports/targets: each one's encryption and identity on its own row. */ sec?: { what: string; enc?: Enc; auth?: Loc }[] };

// lPorts/rPorts: separate handles for arrows entering the card from the left / leaving from the right (l0..., r0...; virtual-IP card): arrows do not stack at one point.
type CardData = { title: string; subtitle: string; state: State | 'warn'; icon: string; badge?: string; selected: boolean; onSelect: () => void; lPorts?: number; rPorts?: number; /** Reason for a red card: shown on the bottom line in place of ports (ports are in the detail panel). */ reason?: string };
type ServerData = { name: string; address: string; role: string; archive?: boolean; ssh: boolean; error?: string; vipHolder: boolean; outdated: number; selected: boolean; onSelect: () => void; height: number; versions: string };

const hidden = '!pointer-events-none !h-px !w-px !min-w-0 !min-h-0 !border-0 !bg-transparent !opacity-0';

function CardNode({ data }: NodeProps<Node<CardData, 'card'>>) {
  const Icon = icons[data.icon] || (data.icon === 'vip' ? Waypoints : data.icon === 'sources' ? Activity : Server);
  return (
    <div
      onClick={(e) => { e.stopPropagation(); data.onSelect(); }}
      className={`rounded-lg border px-3 py-2 cursor-pointer select-none ${stateStyle[data.state]} ${data.selected ? 'ring-2 ring-primary' : ''}`}
      style={{ width: CARD_W, minHeight: CARD_H }}
      data-testid={`map-card-${data.icon}`}
    >
      <Handle id="t" type="target" position={Position.Top} isConnectable={false} className={hidden} />
      <Handle id="b" type="source" position={Position.Bottom} isConnectable={false} className={hidden} />
      {/* Arrows from a server to an external system enter the card from the bottom (needs a target handle; arrows are not attached to the source handle). */}
      <Handle id="bt" type="target" position={Position.Bottom} isConnectable={false} className={hidden} />
      <Handle id="r" type="source" position={Position.Right} isConnectable={false} className={hidden} />
      <Handle id="l" type="target" position={Position.Left} isConnectable={false} className={hidden} />
      <Handle id="ls" type="source" position={Position.Left} isConnectable={false} className={hidden} />
      {/* The link from the cluster frame to the left external card enters from the bottom so it does not mix with the card's inbound link (r). */}
      <Handle id="rt" type="target" position={Position.Right} isConnectable={false} className={hidden} style={{ top: '78%' }} />
      {/* The arrow descending from the virtual IP to Vector enters at the top right of the card: it does not cross the server box's header text. */}
      <Handle id="tv" type="target" position={Position.Top} isConnectable={false} className={hidden} style={{ left: '90%' }} />
      {Array.from({ length: data.lPorts || 0 }, (_, i) => (
        <Handle key={`l${i}`} id={`l${i}`} type="target" position={Position.Left} isConnectable={false} className={hidden} style={{ top: `${((i + 1) * 100) / ((data.lPorts || 0) + 1)}%` }} />
      ))}
      {Array.from({ length: data.rPorts || 0 }, (_, i) => (
        <Handle key={`r${i}`} id={`r${i}`} type="source" position={Position.Right} isConnectable={false} className={hidden} style={{ top: `${((i + 1) * 100) / ((data.rPorts || 0) + 1)}%` }} />
      ))}
      <div className="flex items-start gap-2">
        <Icon className="mt-0.5 h-3.5 w-3.5 shrink-0" />
        <div className="min-w-0 flex-1">
          <p className="truncate text-xs font-semibold text-foreground">{data.title}</p>
          {/* Show every port: the bottom line is not truncated and wraps to two lines if needed. */}
          {data.reason
            ? <p className="mt-0.5 line-clamp-2 break-words text-2xs leading-snug text-danger" title={data.reason} data-testid={`map-reason-${data.icon}`}>{data.reason}</p>
            : <p className="mt-0.5 break-words font-mono text-2xs leading-snug text-muted">{data.subtitle}</p>}
        </div>
        {data.badge && <span className="shrink-0 text-2xs font-medium">{data.badge}</span>}
        <span className="ml-1 mt-0.5 h-2 w-2 shrink-0 rounded-full bg-current" />
      </div>
    </div>
  );
}

function ServerNode({ data }: NodeProps<Node<ServerData, 'server'>>) {
  const { t } = useI18n();
  return (
    <div
      className={`rounded-lg border-2 bg-surface-2 ${data.selected ? 'border-primary' : data.error ? 'border-danger' : 'border-border'}`}
      style={{ width: BOX_W, height: data.height }}
    >
      {/* External connection arrows enter/leave the box from the edges; the virtual-IP arrow descends from the middle to the Vector card. */}
      <Handle id="t" type="target" position={Position.Top} isConnectable={false} className={hidden} style={{ left: '18%' }} />
      <Handle id="ts" type="source" position={Position.Top} isConnectable={false} className={hidden} style={{ left: '82%' }} />
      {/* No text on the right edge (pr-12): the virtual-IP arrow descends from there to the Vector card. */}
      <div onClick={(e) => { e.stopPropagation(); data.onSelect(); }} className="cursor-pointer pl-3 pr-12 pt-2.5" data-testid={`map-server-${data.name}`}>
        <div className="flex items-center gap-2">
          <Server className="h-4 w-4 shrink-0 text-primary" />
          <p className="truncate text-sm font-medium text-foreground">{data.name}</p>
          {data.vipHolder && <span className="shrink-0 text-xs font-medium text-primary">{t('assurance.continuity.map.vipHere')}</span>}
          {data.outdated > 0 && <span className="shrink-0 text-xs font-medium text-warning" data-testid={`map-outdated-${data.name}`}>{t('assurance.continuity.map.outdated')}</span>}
        </div>
        <p className="mt-0.5 truncate font-mono text-xs text-muted">
          {data.address}, {t(`assurance.continuity.map.role.${data.archive ? 'witness_archive' : data.role}`)}
          {!data.ssh && <span className="text-warning">, {t('assurance.continuity.map.noSsh')}</span>}
        </p>
        {data.versions && <p className="truncate font-mono text-2xs text-muted" title={data.versions} data-testid={`map-version-${data.name}`}>{data.versions}</p>}
      </div>
    </div>
  );
}

// laneY / laneX: where the arrow's turn line sits (horizontal / vertical segment); if omitted, the midpoint between source and target.
type FlowData = { label?: string; tone: 'flow' | 'ok' | 'warn' | 'muted' | 'down'; active: boolean; laneY?: number; laneX?: number; selected?: boolean; onSelect?: () => void };

// ---- Label collision resolver ----
// Each label registers with its measured size; the resolver treats cards and server box headers as obstacles, places labels top to bottom
// and moves a colliding one to the nearest free position (first down/up, then right/left). Positions are in flow coordinates.
type Rect = { x: number; y: number; w: number; h: number }; // merkez + boyut
type Offset = { dx: number; dy: number };
const ZERO: Offset = { dx: 0, dy: 0 };

class LabelCollider {
  private base = new Map<string, Rect>();
  private offsets = new Map<string, Offset>();
  private obstacles: Rect[] = [];
  private listeners = new Set<() => void>();
  private frame = 0;
  subscribe = (f: () => void) => { this.listeners.add(f); return () => { this.listeners.delete(f); }; };
  offset = (id: string) => this.offsets.get(id) || ZERO;
  set(id: string, r: Rect) {
    const p = this.base.get(id);
    if (p && p.x === r.x && p.y === r.y && p.w === r.w && p.h === r.h) return;
    this.base.set(id, r);
    this.schedule();
  }
  remove(id: string) { if (this.base.delete(id)) this.schedule(); }
  setObstacles(o: Rect[]) {
    const key = (rs: Rect[]) => rs.map((r) => `${r.x | 0},${r.y | 0},${r.w | 0},${r.h | 0}`).join(';');
    if (key(o) === key(this.obstacles)) return;
    this.obstacles = o;
    this.schedule();
  }
  private schedule() {
    if (this.frame || typeof window === 'undefined') return;
    this.frame = window.requestAnimationFrame(() => { this.frame = 0; this.resolve(); });
  }
  private resolve() {
    const hit = (a: Rect, b: Rect, pad: number) => Math.abs(a.x - b.x) * 2 < a.w + b.w + pad * 2 && Math.abs(a.y - b.y) * 2 < a.h + b.h + pad * 2;
    const placed: Rect[] = [];
    const next = new Map<string, Offset>();
    const order = [...this.base.entries()].sort((a, b) => a[1].y - b[1].y || a[1].x - b[1].x);
    for (const [id, r] of order) {
      const cands: Offset[] = [ZERO];
      for (let k = 1; k <= 8; k++) {
        const dy = k * (r.h + 6), dx = k * (r.w / 2 + 8);
        cands.push({ dx: 0, dy }, { dx: 0, dy: -dy }, { dx, dy: 0 }, { dx: -dx, dy: 0 });
      }
      let chosen = ZERO;
      for (const c of cands) {
        const q = { ...r, x: r.x + c.dx, y: r.y + c.dy };
        if (!this.obstacles.some((o) => hit(q, o, 4)) && !placed.some((o) => hit(q, o, 3))) { chosen = c; break; }
      }
      placed.push({ ...r, x: r.x + chosen.dx, y: r.y + chosen.dy });
      next.set(id, chosen);
    }
    let changed = next.size !== this.offsets.size;
    for (const [id, o] of next) {
      const p = this.offsets.get(id);
      if (!p || p.dx !== o.dx || p.dy !== o.dy) changed = true;
    }
    this.offsets = next;
    if (changed) this.listeners.forEach((f) => f());
  }
}

const ColliderCtx = createContext<LabelCollider | null>(null);

// ColliderSync feeds the absolute position and size of nodes inside React Flow to the resolver as obstacles (for a server box, only its header).
function ColliderSync({ collider }: { collider: LabelCollider }) {
  const rects = useStore((st) => {
    const out: Rect[] = [];
    st.nodeLookup.forEach((n) => {
      const w = n.measured?.width ?? 0, h = n.measured?.height ?? 0;
      if (!w || !h) return;
      if (n.type === 'cluster') return; // the frame is not an obstacle (labels inside it are free)
      const pos = n.internals.positionAbsolute;
      const hh = n.type === 'server' ? HEADER_H - 8 : h;
      out.push({ x: pos.x + w / 2, y: pos.y + hh / 2, w, h: hh });
    });
    return out;
  }, (a, b) => a.length === b.length && a.every((r, i) => r.x === b[i].x && r.y === b[i].y && r.w === b[i].w && r.h === b[i].h));
  useEffect(() => { collider.setObstacles(rects); }, [collider, rects]);
  return null;
}

// Initial view: the whole map is fitted to the canvas (all nodes visible). The canvas size may change later (page layout stretches the canvas
// to the remaining height, the window is resized): it is re-fitted on every size change until the user pans or zooms by hand; after that the view is theirs ("fit" button).
function InitialView({ userMoved }: { userMoved: { current: boolean } }) {
  const ready = useNodesInitialized();
  const { getNodes, fitView } = useReactFlow();
  const width = useStore((st) => st.width);
  const height = useStore((st) => st.height);
  useEffect(() => {
    if (userMoved.current || !ready || !width || !height || !getNodes().length) return;
    // Size changes arrive back to back (layout settling): fit on the next frame.
    const f = window.requestAnimationFrame(() => { if (!userMoved.current) void fitView({ padding: 0.04, maxZoom: 1, minZoom: 0.1 }); });
    return () => window.cancelAnimationFrame(f);
  }, [ready, width, height, getNodes, fitView, userMoved]);
  return null;
}

const toneColor: Record<FlowData['tone'], string> = {
  flow: 'var(--primary)', ok: 'var(--success)', warn: 'var(--warning)', muted: 'var(--muted-foreground)', down: 'var(--danger)',
};

function FlowEdge(props: EdgeProps<Edge<FlowData>>) {
  const d = props.data;
  const [path, labelX, labelY] = getSmoothStepPath({ ...props, borderRadius: 10, ...(d?.laneY !== undefined ? { centerY: d.laneY } : {}), ...(d?.laneX !== undefined ? { centerX: d.laneX } : {}) });
  const color = toneColor[d?.tone || 'muted'];
  const collider = useContext(ColliderCtx);
  const ref = useRef<HTMLDivElement>(null);
  const off = useSyncExternalStore(collider ? collider.subscribe : () => () => {}, () => (collider ? collider.offset(props.id) : ZERO), () => ZERO);
  useLayoutEffect(() => {
    const el = ref.current;
    if (!collider || !el) return;
    collider.set(props.id, { x: labelX, y: labelY, w: el.offsetWidth, h: el.offsetHeight });
  });
  useEffect(() => () => collider?.remove(props.id), [collider, props.id]);
  return (
    <>
      <BaseEdge id={props.id} path={path} markerEnd={props.markerEnd} interactionWidth={16} style={{ stroke: color, strokeWidth: d?.selected ? 3 : d?.tone === 'flow' ? 2 : 1.5, opacity: d?.selected ? 1 : d?.tone === 'muted' ? 0.55 : 0.85, strokeDasharray: d?.active ? undefined : '5 5' }} />
      {d?.active && <path d={path} fill="none" stroke={color} strokeWidth={1.5} strokeDasharray="4 9" className="health-topology-flow-edge-motion" pointerEvents="none" />}
      {d?.label && (
        <EdgeLabelRenderer>
          <div
            ref={ref}
            onClick={d.onSelect ? (e) => { e.stopPropagation(); d.onSelect?.(); } : undefined}
            className={`nodrag nopan absolute max-w-[170px] rounded border border-border bg-surface px-1.5 py-0.5 text-center text-2xs leading-tight text-foreground ${d.onSelect ? 'pointer-events-auto cursor-pointer hover:bg-surface-2' : 'pointer-events-none'} ${d.selected ? 'ring-2 ring-primary' : ''}`}
            style={{ transform: `translate(-50%, -50%) translate(${labelX + off.dx}px,${labelY + off.dy}px)`, borderColor: color, zIndex: 20 }}
            data-testid={`map-edge-label-${props.id}`}
          >
            {d.label}
          </div>
        </EdgeLabelRenderer>
      )}
    </>
  );
}

/** Connection point on the cluster frame: each external system has its own, level with its card (lines run straight and separate). */
type FramePort = { id: string; side: 'l' | 'r'; kind: 'source' | 'target'; top: number };
type FrameData = { title: string; width: number; height: number; ports: FramePort[] };

const portDot = '!h-2.5 !w-2.5 !min-h-0 !min-w-0 !rounded-full !border-2 !border-primary !bg-background';

// Cluster frame: wraps the server boxes; each external connection attaches to it at its own point (left: inbound, right: outbound).
function ClusterFrame({ data }: NodeProps<Node<FrameData, 'cluster'>>) {
  return (
    <div className="pointer-events-none rounded-lg border-2 border-dashed border-primary/30 bg-primary/[0.03]" style={{ width: data.width, height: data.height }}>
      {data.ports.map((p) => (
        <Handle key={p.id} id={p.id} type={p.kind} position={p.side === 'l' ? Position.Left : Position.Right} isConnectable={false} className={portDot} style={{ top: p.top }} />
      ))}
      <p className="px-4 pt-2 text-xs font-semibold text-primary/80">{data.title}</p>
    </div>
  );
}

const nodeTypes = { card: CardNode, server: ServerNode, cluster: ClusterFrame };
const edgeTypes = { flow: FlowEdge };

function edge(id: string, source: string, target: string, data: FlowData, sh = 'b', th = 't'): Edge<FlowData> {
  const color = toneColor[data.tone];
  return { id, source, target, sourceHandle: sh, targetHandle: th, type: 'flow', data, zIndex: 5, markerEnd: { type: MarkerType.ArrowClosed, color, width: 14, height: 14 } };
}

// Events/s: fewer decimals as it grows; the separator follows the selected language (lib/format).
const fmtRate = (n: number) => fmtDecimal(n, n >= 100 ? 0 : n >= 10 ? 1 : 2);
// Lag bytes: shared formatter including GB/TB; negative (not measurable) renders "?".
const fmtLag = (n: number) => (n < 0 ? '?' : fmtBytes(n));

/** Legend of the encryption labels on the map: [label, translation key]. */
const ENC_LEGEND: [string, string][] = [['mTLS', 'assurance.continuity.map.legendMtls'], ['TLS', 'assurance.continuity.map.legendTls'], ['enc', 'assurance.continuity.map.enc.encrypted'], ['plain', 'assurance.continuity.map.legendPlain']];
/** Encryption label (no emoji): .mTLS mutual TLS, .TLS, .enc non-TLS encryption (SSH, SNMPv3), .plain unencrypted; if unknown (old response), from the tls field only. */
const encIcon = (enc: Enc | 'mixed' | undefined, tls?: boolean) =>
  enc === 'mtls' ? ' mTLS' : enc === 'tls' ? ' TLS' : enc === 'encrypted' ? ' enc' : enc === 'plain' ? ' plain' : enc === 'mixed' ? ' mixed' : tls ? ' TLS' : '';
/** Common encryption of several ports (that value if all are equal, otherwise mixed). */
const encOf = (ps: { enc?: Enc; tls?: boolean }[]): Enc | 'mixed' | undefined => {
  const es = [...new Set(ps.map((p) => p.enc || (p.tls ? 'tls' : '')))];
  return es.length === 1 ? (es[0] as Enc) : es.length > 1 ? 'mixed' : undefined;
};

/** Port exposure: from the network (all addresses / a single address / server network), from the server only (127.0.0.1), or from the container network only. */
const expoText = (p: MapPort, t: (k: string, v?: Record<string, string | number>) => string) => {
  const M = 'assurance.continuity.map.expo';
  if (p.exposure === 'network') return p.bind && p.bind !== '0.0.0.0' && p.bind !== '::' ? t(`${M}.networkBind`, { addr: p.bind }) : p.bind ? t(`${M}.networkAll`) : t(`${M}.network`);
  return p.exposure ? t(`${M}.${p.exposure}`) : '';
};
/** Encryption text (with a lock icon). */
const encText = (enc: Enc | 'mixed' | undefined, t: (k: string) => string, tls?: boolean) => {
  const e = enc || (tls ? 'tls' : '');
  return e ? `${encIcon(e)} ${t(`assurance.continuity.map.enc.${e}`)}` : t('assurance.continuity.map.enc.unknown');
};

/** Port on the card's bottom line: "9002->9000" if published differently on the host, "/udp" for UDP, encryption icon at the end. */
const portText = (p: MapPort) => `${p.host ? `${p.host}→` : ''}${p.port}${p.proto === 'udp' ? '/udp' : ''}${encIcon(p.enc, p.tls)}`;

/** Port by a component's role (from the cluster definition; the UI writes it on arrows). Falls back to a default if not found. */
const keyPort = (n: MapNode | undefined, comp: string, key: string, def: number) =>
  n?.components.find((c) => c.id === comp)?.ports.find((p) => p.key === key)?.port || def;
const keyP = (n: MapNode | undefined, comp: string, key: string) => n?.components.find((c) => c.id === comp)?.ports.find((p) => p.key === key);
/** Port's encryption icon on a label. */
const keyIcon = (n: MapNode | undefined, comp: string, key: string) => { const p = keyP(n, comp, key); return p ? encIcon(p.enc, p.tls) : ''; };

/** Inputs listening on the virtual IP: external connections to the virtual IP (Guardium SNMP trap, Filebeat Kafka) and the ingest ports published on all
 * addresses (0.0.0.0) of the server holding the virtual IP (syslog 5140/6514, Kafka 9092/9093 and 1909x/1919x, UI 3000, API 8085). A port published only to 127.0.0.1
 * or to the server's own address does not listen on the virtual IP (e.g. a node's API on 127.0.0.1:8085). */
const VIP_KEYS = ['syslog', 'syslog_tls', 'snmp_trap', 'kafka_external', 'kafka_external_tls', 'kafka_vip', 'ui', 'api'];
function vipPorts(data: ClusterMapResp): { proto: string; port: number; purpose?: Loc; label?: string; enc?: Enc; tls?: boolean }[] {
  const vip = data.vip;
  if (!vip) return [];
  const out: { proto: string; port: number; purpose?: Loc; label?: string; enc?: Enc; tls?: boolean }[] = [];
  const push = (x: (typeof out)[number]) => { if (!out.some((o) => o.proto === x.proto && o.port === x.port)) out.push(x); };
  for (const it of data.integrations || []) {
    if (it.configured === false) continue;
    for (const l of it.links) {
      if (l.dir !== 'in' || (l.target || '').replace(/:\d+$/, '') !== vip.address) continue;
      push({ proto: l.proto === 'udp' ? 'udp' : 'tcp', port: l.port, purpose: l.purpose, label: it.kind === 'filebeat' ? 'Filebeat' : it.name, enc: l.enc });
    }
  }
  const holder = data.nodes.find((n) => n.vip_holder);
  if (!holder) push({ proto: 'tcp', port: vip.port });
  for (const c of holder?.components || []) {
    for (const p of c.ports) {
      if (!p.key || !VIP_KEYS.includes(p.key) || p.port <= 0) continue;
      // Shown when the bind address is unknown (old response / server network); local-only or single-address bindings are not shown.
      if (p.exposure === 'local' || p.exposure === 'internal' || (p.bind && p.bind !== '0.0.0.0' && p.bind !== '::')) continue;
      push({ proto: p.proto === 'udp' ? 'udp' : 'tcp', port: p.port, purpose: p.purpose, enc: p.enc, tls: p.tls });
    }
  }
  return out.sort((a, b) => a.proto.localeCompare(b.proto) || a.port - b.port);
}

export default function ClusterMap({ canEdit, fallback = null, fill = false }: { canEdit: boolean; /** Shown when there is no cluster definition (API 404). */ fallback?: ReactNode; /** true: on wide screens (fit:) the section fills the container height and the canvas takes the remaining space. */ fill?: boolean }) {
  const { t } = useI18n();
  const flowLabels = useFlowAriaLabels();
  const loc = useLoc();
  const [data, setData] = useState<ClusterMapResp | null>(null);
  const [err, setErr] = useState('');
  const [missing, setMissing] = useState(false);
  const [busy, setBusy] = useState(false);
  const [sel, setSel] = useState<Sel | null>(null);
  // First view: a readable server table; the graph and the firewall list are one click away (?view=graph|access).
  const [view, setViewRaw] = useSubTab(MAP_VIEWS, 'servers', 'view');
  const setView = (v: string) => { setSel(null); setViewRaw(v); };
  const [flowNodes, setFlowNodes, onNodesChange] = useNodesState<Node>([]);
  const dragged = useRef(new Map<string, XYPosition>());
  const [collider] = useState(() => new LabelCollider());
  // The user panned/zoomed the map by hand: the initial fit is no longer repeated on size changes.
  const userMoved = useRef(false);

  // Background polling (10 s) does not lock the "Refresh" button: the map response takes a few seconds (up to 12 s if a server is
  // unreachable), so a busy flag per poll would keep the button disabled most of the time. Polls do not overlap; a "Refresh" pressed while
  // a request is in flight runs once more when it finishes. busy turns on only for manual refresh (button icon).
  const inFlight = useRef(false);
  const pendingManual = useRef(false);
  const load = useCallback(async (manual = false) => {
    if (inFlight.current) {
      if (manual) {
        pendingManual.current = true;
        setBusy(true);
      }
      return;
    }
    inFlight.current = true;
    if (manual) setBusy(true);
    try {
      // When there is no cluster definition (spec) the map endpoint returns 404 (the browser logs an error): check the definition info in the node list first; if unreadable, go straight to the map.
      const nr = await fetch('/api/v1/assurance/cluster/nodes', { credentials: 'same-origin', cache: 'no-store' }).catch(() => null);
      if (nr && nr.ok) {
        const nj: { spec?: unknown } | null = await nr.json().catch(() => null);
        if (nj && !nj.spec) { setMissing(true); return; }
      }
      const r = await fetch('/api/v1/assurance/cluster/map', { credentials: 'same-origin', cache: 'no-store' });
      if (r.status === 404) { setMissing(true); return; }
      const j = localizeApiBody(await r.json().catch(() => null));
      if (!r.ok || !j) { setErr(j?.error || j?.detail || `HTTP ${r.status}`); return; }
      setErr('');
      setMissing(false);
      setData(j as ClusterMapResp);
    } catch (e) {
      setErr(String(e));
    } finally {
      inFlight.current = false;
      if (pendingManual.current) {
        pendingManual.current = false;
        void load(true);
      } else if (manual) {
        setBusy(false);
      }
    }
  }, []);
  useEffect(() => {
    void load();
    const iv = window.setInterval(() => void load(), 10000);
    return () => window.clearInterval(iv);
  }, [load]);

  const compName = useCallback((id: string) => t(`assurance.continuity.map.comp.${id}`), [t]);

  const { nodes, edges, infos } = useMemo(() => {
    const ns: Node[] = [];
    const es: Edge<FlowData>[] = [];
    if (!data) return { nodes: ns, edges: es, infos: new Map<string, EdgeInfo>() };
    const isSel = (s: Sel) => JSON.stringify(s) === JSON.stringify(sel);
    const cols = data.nodes;
    const totalW = cols.length * BOX_W + (cols.length - 1) * COL_GAP;
    const colX = (i: number) => i * (BOX_W + COL_GAP);
    const boxH = HEADER_H + ROWS.length * ROW_H;
    const cardID = (node: string, id: string) => `c:${node}:${id}`;
    const has = new Set<string>();
    const rateTotal = data.queue.topics.reduce((s, x) => s + (x.rate > 0 ? x.rate : 0), 0);
    const measured = data.queue.rate_window_sec > 0;

    // Layout: inbound on the left (log sources, Guardium trap, Filebeat; green arrows enter the left of the virtual IP or the cluster frame), outbound on the
    // right (Guardium REST/SNMP, archives, stores, cloud, e-mail...; yellow arrows leave the right of the virtual IP or the frame). A system with both inbound and
    // outbound connections (Guardium) is shown as two cards. External connections attach to the frame with a single arrow, not per server.
    const integ = groupIntegrations(data.integrations || []);
    const vip = data.vip;
    const hostOf = (l: MapLink) => (l.target || '').replace(/:\d+$/, '');
    const inbound = integ.filter((it) => it.links.some((l) => l.dir === 'in'));
    const outbound = integ.filter((it) => it.links.some((l) => l.dir === 'out'));
    // Top band: those connecting to the virtual IP (log sources first) on the left, those whose connections all leave from the virtual IP on the right. The others sit
    // beside the cluster frame, level with their arrows (entering/leaving the frame straight).
    const inBand = vip ? inbound.filter((it) => it.links.some((l) => l.dir === 'in' && hostOf(l) === vip.address)) : [];
    const outBand = vip ? outbound.filter((it) => { const o = it.links.filter((l) => l.dir === 'out'); return o.length > 0 && o.every((l) => l.via_vip); }) : [];
    const inSide = inbound.filter((it) => !inBand.includes(it));
    const outSide = outbound.filter((it) => !outBand.includes(it));
    const leftN = 1 + inBand.length;
    const bandRows = Math.max(leftN, outBand.length, 1);
    const bandY = (i: number, n: number) => BAND_TOP + ((bandRows - n) / 2 + i) * BAND_STEP;
    const vipX = totalW / 2 - CARD_W / 2, vipY = BAND_TOP + ((bandRows - 1) / 2) * BAND_STEP;
    const topBox = BAND_TOP + (bandRows - 1) * BAND_STEP + CARD_H + BAND_GAP;
    const laneVip = topBox - 110;
    // Handle where the band arrow enters/leaves the virtual IP, and the position of its vertical segment. A card far from the virtual IP draws its vertical nearer the VIP:
    // arrows on the same side do not cross and vertical segments do not overlap.
    const bandLane = (i: number, n: number, side: 'l' | 'r') => {
      const dist = (k: number) => Math.abs(bandY(k, n) + CARD_H / 2 - (vipY + ((k + 1) * CARD_H) / (n + 1)));
      const order = Array.from({ length: n }, (_, k) => k).sort((a, b) => dist(b) - dist(a)).indexOf(i);
      return { handle: `${side}${i}`, laneX: side === 'l' ? vipX - 40 - order * 22 : vipX + CARD_W + 40 + order * 22 };
    };
    const frameX = -FRAME_PAD, frameY = topBox - FRAME_TOP, frameW = totalW + 2 * FRAME_PAD, frameH = boxH + FRAME_TOP + FRAME_PAD;
    const leftX = frameX - SIDE_GAP - CARD_W, rightX = frameX + frameW + SIDE_GAP;
    const fullNames = cols.filter((n) => n.role === 'full').map((n) => n.name);
    // Frame connection points are added while external cards are placed (the same array is the frame's data).
    const framePorts: FramePort[] = [];
    const port = (id: string, side: 'l' | 'r', kind: 'source' | 'target', cardY: number) => {
      const top = Math.min(Math.max(cardY + CARD_H / 2 - frameY, 24), frameH - 24);
      framePorts.push({ id, side, kind, top });
      return id;
    };
    ns.push({
      id: 'cluster', type: 'cluster', position: { x: frameX, y: frameY }, draggable: false, selectable: false, focusable: false, zIndex: -1,
      data: { title: t('assurance.continuity.map.clusterFrame', { n: cols.length }), width: frameW, height: frameH, ports: framePorts } satisfies FrameData,
    });
    const senders = cols.flatMap((n) => n.senders.map((s) => ({ ...s, node: n.name })));
    const srcSel: Sel = { kind: 'sources' };
    ns.push({
      id: 'sources', type: 'card', position: { x: leftX, y: bandY(0, leftN) }, draggable: true,
      data: {
        title: t('assurance.continuity.map.sources'),
        subtitle: `${senders.length ? senders.map((s) => s.address).filter((v, i, a) => a.indexOf(v) === i).join(', ') : t('assurance.continuity.map.noSenders')}${(data.vector_hour ?? -1) >= 0 ? `, ${t('assurance.continuity.map.perHour', { n: data.vector_hour ?? 0 })}` : ''}`,
        state: senders.length ? 'up' : 'unknown', icon: 'sources', badge: senders.length ? String(senders.reduce((s, x) => s + x.connections, 0)) : undefined,
        selected: isSel(srcSel), onSelect: () => setSel(srcSel),
      } satisfies CardData,
    });
    if (vip) {
      const vSel: Sel = { kind: 'vip' };
      const vp = vipPorts(data);
      const byProto = (pr: string) => vp.filter((x) => x.proto === pr).map((x) => x.port);
      const vipList = [['TCP', byProto('tcp')], ['UDP', byProto('udp')]].filter(([, ps]) => (ps as number[]).length).map(([pr, ps]) => `${pr} ${portRanges(ps as number[])}`).join(', ');
      ns.push({
        id: 'vip', type: 'card', position: { x: vipX, y: vipY }, draggable: true,
        data: {
          title: t('assurance.continuity.map.vip'), subtitle: `${vip.address} → ${vip.provider === 'aws-nlb' ? `AWS NLB ${vip.targets || ''}`.trim() : vip.holder || '?'}, ${vipList}`,
          state: vip.up ? 'up' : 'down', icon: 'vip', selected: isSel(vSel), onSelect: () => setSel(vSel), lPorts: leftN, rPorts: outBand.length,
        } satisfies CardData,
      });
    }
    const whoLabel = (nodes: string[]) => (nodes.length && fullNames.every((f) => nodes.includes(f)) ? t('assurance.continuity.map.allServers') : nodes.join(', '));

    cols.forEach((n, ci) => {
      const sSel: Sel = { kind: 'server', node: n.name };
      ns.push({
        id: `s:${n.name}`, type: 'server', position: { x: colX(ci), y: topBox }, draggable: true, zIndex: 0,
        data: { name: n.name, address: n.address, role: n.role, archive: n.archive, ssh: n.ssh, error: n.error, vipHolder: n.vip_holder, outdated: (n.outdated || []).length, selected: isSel(sSel), onSelect: () => setSel(sSel), height: boxH, versions: versionLine(n.versions, t) } satisfies ServerData,
      });
      for (const c of n.components) {
        const row = ROWS.indexOf(c.id);
        if (row < 0) continue;
        has.add(cardID(n.name, c.id));
        const cSel: Sel = { kind: 'component', node: n.name, id: c.id };
        const main = c.ports.filter((p) => p.port > 0).map(portText).join(', ');
        ns.push({
          id: cardID(n.name, c.id), type: 'card', parentId: `s:${n.name}`, extent: 'parent', draggable: false, zIndex: 10,
          position: { x: (BOX_W - CARD_W) / 2, y: HEADER_H + row * ROW_H },
          data: {
            title: compName(c.id), subtitle: main || (c.id === 'keepalived' ? `VRRP${encIcon(c.ports[0]?.enc)}` : '—'), state: c.state, icon: c.id,
            badge: (c.role_loc ? loc(c.role_loc) : c.role) || (c.state === 'missing' ? t('assurance.continuity.map.missing') : undefined), selected: isSel(cSel), onSelect: () => setSel(cSel),
            reason: (c.state === 'down' || c.state === 'missing') && c.reason ? loc(c.reason) : undefined,
          } satisfies CardData,
        });
      }
    });

    // Arrow details (on click): from whom to whom, who opens the connection, port, encryption, authentication.
    const infos = new Map<string, EdgeInfo>();
    const M = 'assurance.continuity.map';
    const uniqLoc = (ls: (Loc | undefined)[]) => ls.filter((x): x is Loc => !!x).filter((x, i, a) => a.findIndex((y) => y.tr === x.tr) === i);
    const portsOf = (ps: { proto: string; port: number }[]) => [...new Set(ps.map((p) => `${p.port}/${p.proto === 'udp' ? 'udp' : 'tcp'}`))].join(', ');
    const nodeOfBroker = (id: number) => data.queue.brokers.find((b) => b.id === id)?.node || `broker ${id}`;
    const leadersOf = (topic: string, parts?: number[]) => {
      const tp = data.queue.topics.find((x) => x.name === topic);
      const ls = (tp?.leaders || []).map((b, i) => ({ b, i })).filter((x) => x.b >= 0 && (!parts || parts.includes(x.i))).map((x) => x.b);
      return [...new Set(ls)].map(nodeOfBroker);
    };
    const linkLabel = (ls: MapLink[]) => {
      const groups = new Map<string, MapLink[]>();
      for (const l of ls) {
        const k = l.proto.toUpperCase();
        groups.set(k, [...(groups.get(k) || []), l]);
      }
      return [...groups.entries()].map(([pr, g]) => `${pr} ${portRanges([...new Set(g.map((l) => l.port))])}${encIcon(encOf(g))}`).join(', ');
    };
    // Encryption rows per connection (same target/port merge); for outbound connections the source IPs seen on the far side are listed too.
    const linkSec = (ls: MapLink[]) => {
      const out: { what: string; enc?: Enc; auth?: Loc }[] = [];
      for (const l of ls) {
        const what = `${l.target || l.port}${l.proto === 'udp' ? '/udp' : '/tcp'}${l.dir === 'out' && l.source_ips?.length ? ` ← ${l.source_ips.join(', ')}` : ''}`;
        if (!out.some((o) => o.what === what)) out.push({ what, enc: l.enc, auth: l.auth });
      }
      return out;
    };
    const portSec = (ps: MapPort[]) => ps.map((p) => ({ what: `${p.port}/${p.proto === 'udp' ? 'udp' : 'tcp'}`, enc: p.enc, auth: p.auth }));
    const intTitle = (it: MapIntegration) => (it.members ? t(`${M}.archives`, { n: it.members.length }) : `${t(`${M}.kind.${it.kind}`)}, ${it.name}`);

    // External system card. The right-hand card of a system with both inbound and outbound connections gets its own id; both open the same detail panel.
    const integCard = (it: MapIntegration, nid: string, pos: XYPosition) => {
      const iSel: Sel = { kind: 'integration', id: it.id };
      const configured = it.configured !== false;
      const st: State | 'warn' = !configured || !it.enabled ? 'unknown' : it.warnings.length ? 'warn' : it.status && !['connected', 'ok', 'active', 'running', ''].includes(it.status) ? 'down' : 'up';
      ns.push({
        id: nid, type: 'card', position: pos, draggable: true,
        data: {
          title: intTitle(it),
          // For Filebeat the remote end is the address to configure in Filebeat (the target, not an external system).
          subtitle: it.kind === 'filebeat' && it.remote ? t(`${M}.sendTo`, { addr: it.remote }) : it.remote || '—', state: st, icon: it.kind,
          badge: !configured ? t(`${M}.notConfigured`) : it.warnings.length ? t(`${M}.warnBadge`)
            : it.events_hour >= 0 ? t(`${M}.perHourShort`, { n: it.events_hour }) : undefined,
          selected: isSel(iSel), onSelect: () => setSel(iSel),
        } satisfies CardData,
      });
    };
    // Inbound (green): those reaching the virtual IP go in one arrow with all their ports (Filebeat: 9093 + 1919x) to the left of the virtual IP; those reaching servers
    // go to the left of the frame.
    const placeInbound = (it: MapIntegration, pos: XYPosition, band?: number) => {
      const nid = `i:${it.id}`;
      integCard(it, nid, pos);
      const toVip = vip ? it.links.filter((l) => l.dir === 'in' && hostOf(l) === vip.address) : [];
      if (vip && toVip.length) {
        const what = toVip[0].component === 'snmp' ? ` → ${t(`${M}.comp.snmp`)}` : it.kind === 'filebeat' ? ` → ${t(`${M}.comp.redpanda`)}` : '';
        const ln = band !== undefined ? bandLane(band, leftN, 'l') : { handle: 'l', laneX: undefined };
        const id = `e:${nid}-vip`;
        es.push(edge(id, nid, 'vip', { tone: 'ok', active: it.enabled, laneX: ln.laneX, label: `${linkLabel(toVip)}${what}` }, 'r', ln.handle));
        infos.set(id, { title: `${intTitle(it)} → ${t(`${M}.vip`)}`, enc: encOf(toVip), auth: uniqLoc(toVip.map((l) => l.auth)), purpose: uniqLoc(toVip.map((l) => l.purpose)), sec: linkSec(toVip),
          rows: [[t(`${M}.edge.fromTo`), `${it.remote || it.name} → ${vip.address} (${vip.holder || '?'})`], [t(`${M}.edge.opener`), t(`${M}.open.external`)], [t(`${M}.edge.port`), portsOf(toVip)]] });
      }
      let inIdx = 0;
      for (const l of it.links) {
        if (l.dir !== 'in') continue;
        const host = hostOf(l);
        if (vip && host === vip.address) continue;
        const direct = cols.find((n) => n.address === host);
        const to = l.targets && l.targets.length ? l.targets.map((x) => x.replace(/:\d+$/, '')).join(', ') : direct ? direct.name : whoLabel(l.nodes);
        const h = port(`pi:${nid}:${l.port}`, 'l', 'target', pos.y + inIdx++ * 14);
        const id = `e:${nid}-in-${l.port}`;
        // With a virtual IP, a connection arriving directly at a server breaks when that server goes down: red.
        es.push(edge(id, nid, 'cluster', { tone: direct && vip ? 'down' : 'ok', active: it.enabled,
          label: `${l.proto.toUpperCase()} ${l.port}${encIcon(l.enc)} → ${to}` }, 'r', h));
        infos.set(id, { title: `${intTitle(it)} → ${to}`, enc: l.enc, auth: uniqLoc([l.auth]), purpose: [l.purpose],
          rows: [[t(`${M}.edge.fromTo`), `${it.remote || it.name} → ${to}`], [t(`${M}.edge.opener`), t(`${M}.open.external`)], [t(`${M}.edge.port`), portsOf([l])]] });
      }
    };
    // Outbound (yellow): if all servers leave to the target via the virtual IP (read from the server's rules, via_vip) the arrow leaves the right of the virtual IP,
    // otherwise the right of the frame; the label shows port, encryption and the source IPs seen on the far side.
    const placeOutbound = (it: MapIntegration, pos: XYPosition, band?: number) => {
      const nid = inbound.includes(it) ? `i:${it.id}:out` : `i:${it.id}`;
      integCard(it, nid, pos);
      const outs = it.links.filter((l) => l.dir === 'out');
      const configured = it.configured !== false;
      const ips = [...new Set(outs.flatMap((l) => l.source_ips || []))];
      const from = ips.length ? t(`${M}.fromIPs`, { ips: ips.join(', ') }) : whoLabel([...new Set(outs.flatMap((l) => l.nodes))]);
      // For an undefined source the label is written first: a trailing "(not defined)" used to read as belonging to the last IP.
      const label = `${configured ? '' : `${t(`${M}.whenConfigured`)}: `}${linkLabel(outs)}, ${from}`;
      const tone = configured ? 'warn' : 'muted';
      const active = configured && it.enabled;
      const id = `e:${nid}-out`;
      if (vip && band !== undefined) {
        const ln = bandLane(band, outBand.length, 'r');
        es.push(edge(id, 'vip', nid, { tone, active, label, laneX: ln.laneX }, ln.handle, 'l'));
      }
      else es.push(edge(id, 'cluster', nid, { tone, active, label }, port(`po:${nid}`, 'r', 'source', pos.y), 'l'));
      const comps = [...new Set(outs.map((l) => `${t(`${M}.comp.${l.component}`)} (${whoLabel(l.nodes)})`))].join(', ');
      const targets = [...new Set(outs.map((l) => l.target || ''))].filter(Boolean).join(', ');
      infos.set(id, { title: `${t(`${M}.clusterFrame`, { n: cols.length })} → ${intTitle(it)}`, enc: encOf(outs), auth: uniqLoc(outs.map((l) => l.auth)), purpose: uniqLoc(outs.map((l) => l.purpose)), sec: linkSec(outs),
        rows: [[t(`${M}.edge.fromTo`), `${ips.join(', ') || whoLabel([...new Set(outs.flatMap((l) => l.nodes))])} → ${targets || it.remote || '—'}`], [t(`${M}.edge.opener`), t(`${M}.open.qubesight`, { who: comps })], [t(`${M}.edge.port`), portsOf(outs)]] });
    };
    inBand.forEach((it, i) => placeInbound(it, { x: leftX, y: bandY(i + 1, leftN) }, i + 1));
    outBand.forEach((it, i) => placeOutbound(it, { x: rightX, y: bandY(i, outBand.length) }, i));
    inSide.forEach((it, i) => placeInbound(it, { x: leftX, y: topBox + i * SIDE_STEP }));
    outSide.forEach((it, i) => placeOutbound(it, { x: rightX, y: topBox + i * SIDE_STEP }));

    // Log input: source -> virtual IP -> Vector (owner); a connection arriving directly at a server not holding the virtual IP is shown separately. Plain syslog (5140)
    // and TLS (6514) inputs share one arrow.
    const holder = cols.find((n) => n.vip_holder);
    const syslogPorts = (n?: MapNode) => (n?.components.find((c) => c.id === 'vector')?.ports || []).filter((p) => p.key === 'syslog' || p.key === 'syslog_tls');
    const syslogLabel = (n?: MapNode) => { const ps = syslogPorts(n); return ps.length ? `TCP ${ps.map((p) => `${p.port}${encIcon(p.enc, p.tls)}`).join(', ')}` : `TCP ${vip?.port ?? 5140}`; };
    const syslogInfo = (title: string, fromTo: string, n?: MapNode): EdgeInfo => {
      const ps = syslogPorts(n);
      return { title, enc: encOf(ps), auth: uniqLoc(ps.map((p) => p.auth)), purpose: uniqLoc(ps.map((p) => p.purpose)), sec: portSec(ps),
        rows: [[t(`${M}.edge.fromTo`), fromTo], [t(`${M}.edge.opener`), t(`${M}.open.sender`)], [t(`${M}.edge.port`), portsOf(ps.length ? ps : [{ proto: 'tcp', port: vip?.port ?? 5140 }])]] };
    };
    if (vip) {
      const holderSenders = holder ? holder.senders.reduce((s, x) => s + x.connections, 0) : 0;
      es.push(edge('e:src-vip', 'sources', 'vip', { tone: 'ok', active: holderSenders > 0,
        laneX: bandLane(0, leftN, 'l').laneX,
        label: `${syslogLabel(holder)}${holderSenders ? `, ${t(`${M}.connections`, { n: holderSenders })}` : ''}` }, 'r', bandLane(0, leftN, 'l').handle));
      infos.set('e:src-vip', syslogInfo(`${t(`${M}.sources`)} → ${t(`${M}.vip`)}`, `${t(`${M}.sources`)} → ${vip.address}`, holder));
      for (const n of cols) {
        if (!has.has(cardID(n.name, 'vector'))) continue;
        const v = n.components.find((c) => c.id === 'vector');
        const id = `e:vip-${n.name}`;
        if (n.vip_holder) es.push(edge(id, 'vip', cardID(n.name, 'vector'), { tone: v?.state === 'up' ? 'flow' : 'down', active: v?.state === 'up', laneY: laneVip, label: syslogLabel(n) }, 'b', 'tv'));
        else es.push(edge(id, 'vip', cardID(n.name, 'vector'), { tone: 'muted', active: false, laneY: laneVip, label: `${t(`${M}.standby`)}, ${syslogLabel(n)}` }, 'b', 'tv'));
        infos.set(id, syslogInfo(`${t(`${M}.vip`)} → ${compName('vector')}, ${n.name}`, `${vip.address} → ${n.name} (${n.address})${n.vip_holder ? '' : `, ${t(`${M}.standby`)}`}`, n));
      }
    }
    for (const n of cols) {
      const direct = n.senders.reduce((s, x) => s + x.connections, 0);
      if (direct > 0 && (!vip || !n.vip_holder) && has.has(cardID(n.name, 'vector'))) {
        // A connection bypassing the virtual IP is drawn straight to that server's Vector card (so it is visible which server it reaches).
        const id = `e:direct-${n.name}`;
        es.push(edge(id, 'sources', cardID(n.name, 'vector'), { tone: 'down', active: true, label: `${syslogLabel(n)}, ${t(`${M}.direct`, { n: direct })} → ${n.name}` }, 'r', 'l'));
        infos.set(id, syslogInfo(`${t(`${M}.sources`)} → ${compName('vector')}, ${n.name}`, `${n.senders.map((s) => s.address).join(', ')} → ${n.name} (${n.address})`, n));
      }
    }

    // Vector -> queue -> worker -> ClickHouse (same server, vertical). Producer and consumer connect to the partition's LEADER broker (not the local broker):
    // the label names the leader server; data is then replicated to all brokers via Raft.
    const consumersBy = new Map<string, MapConsumer[]>();
    for (const c of data.queue.consumers) {
      const k = c.node || '';
      consumersBy.set(k, [...(consumersBy.get(k) || []), c]);
    }
    const qInfo = (n: MapNode, title: string, fromTo: string, opener: string, extra: [string, string][] = []): EdgeInfo => {
      const p = keyP(n, 'redpanda', 'kafka_internal');
      return { title, enc: p?.enc, auth: uniqLoc([p?.auth]), purpose: uniqLoc([p?.purpose]),
        rows: [[t(`${M}.edge.fromTo`), fromTo], [t(`${M}.edge.opener`), opener], [t(`${M}.edge.port`), p ? portsOf([p]) : '—'], ...extra] };
    };
    for (const n of cols) {
      const comp = (id: string) => n.components.find((c) => c.id === id);
      const vec = comp('vector');
      const receives = n.vip_holder || n.senders.length > 0;
      const kport = `TCP ${keyPort(n, 'redpanda', 'kafka_internal', 29092)}${keyIcon(n, 'redpanda', 'kafka_internal')}`;
      if (vec && comp('redpanda')) {
        const lead = leadersOf('raw-db-logs');
        const id = `e:vq-${n.name}`;
        es.push(edge(id, cardID(n.name, 'vector'), cardID(n.name, 'redpanda'), {
          tone: vec.state === 'up' ? (receives ? 'flow' : 'muted') : 'down', active: vec.state === 'up' && receives && rateTotal > 0,
          label: `${kport}${receives ? `, ${measured ? t(`${M}.eps`, { n: fmtRate(rateTotal) }) : t(`${M}.measuring`)}` : ''}${lead.length ? `, ${t(`${M}.leaderTo`, { node: lead.join(', ') })}` : ''}`,
        }));
        infos.set(id, qInfo(n, `${compName('vector')} → ${compName('redpanda')}, ${n.name}`, `${compName('vector')} (${n.name}) → raw-db-logs, ${t(`${M}.leaderTo`, { node: lead.join(', ') || '?' })}`, t(`${M}.open.vector`)));
      }
      const w = comp('worker');
      if (w && comp('redpanda')) {
        const cs = consumersBy.get(n.name) || [];
        const parts = cs.reduce((s, c) => s + c.partitions.length, 0);
        const lag = cs.reduce((s, c) => s + c.lag, 0);
        const lead = [...new Set(cs.flatMap((c) => c.partitions.flatMap((pp) => { const [tp, i] = pp.split('/'); return leadersOf(tp, [Number(i)]); })))];
        const id = `e:qw-${n.name}`;
        es.push(edge(id, cardID(n.name, 'redpanda'), cardID(n.name, 'worker'), {
          tone: w.state !== 'up' || cs.length === 0 ? 'down' : parts === 0 ? 'muted' : lag > 1000 ? 'warn' : 'flow', active: w.state === 'up' && parts > 0 && rateTotal > 0,
          label: `${kport}, ${cs.length === 0 ? t(`${M}.notConsuming`) : parts === 0 ? t(`${M}.standbyConsumer`) : `${t(`${M}.consume`, { parts, lag })}${lead.length ? `, ${t(`${M}.leaderTo`, { node: lead.join(', ') })}` : ''}`}`,
        }));
        infos.set(id, qInfo(n, `${compName('redpanda')} → ${compName('worker')}, ${n.name}`, `${cs.flatMap((c) => c.partitions).join(', ') || '—'} → ${compName('worker')} (${n.name})${lead.length ? `, ${t(`${M}.leaderTo`, { node: lead.join(', ') })}` : ''}`, t(`${M}.open.worker`)));
      }
      if (w && comp('clickhouse')) {
        const rows = n.ch?.inserted_rows ?? -1;
        const p = keyP(n, 'clickhouse', 'ch_native');
        const id = `e:wc-${n.name}`;
        es.push(edge(id, cardID(n.name, 'worker'), cardID(n.name, 'clickhouse'), {
          tone: w.state === 'up' ? 'flow' : 'down', active: rows > 0,
          label: `TCP ${keyPort(n, 'clickhouse', 'ch_native', 9000)}${keyIcon(n, 'clickhouse', 'ch_native')}${rows >= 0 ? `, ${t(`${M}.writtenAll`, { n: rows, s: n.ch?.window_sec ?? 60 })}` : ''}`,
        }));
        infos.set(id, { title: `${compName('worker')} → ${compName('clickhouse')}, ${n.name}`, enc: p?.enc, auth: uniqLoc([p?.auth]), purpose: uniqLoc([p?.purpose]),
          rows: [[t(`${M}.edge.fromTo`), `${compName('worker')} → ${compName('clickhouse')} (${n.name})`], [t(`${M}.edge.opener`), t(`${M}.open.workerCh`)], [t(`${M}.edge.port`), p ? portsOf([p]) : '—'],
            ...(p?.exposure ? [[t(`${M}.expoLabel`), expoText(p, t)] as [string, string]] : [])] });
      }
    }

    // Between servers (horizontal): chain across neighbouring columns.
    const chain = (id: string, key: string, opener: string, mk: (a: MapNode, b: MapNode) => FlowData | null) => {
      const withIt = cols.filter((n) => has.has(cardID(n.name, id)));
      for (let i = 0; i + 1 < withIt.length; i++) {
        const [a, b] = [withIt[i], withIt[i + 1]];
        const fd = mk(a, b);
        if (!fd) continue;
        const eid = `e:${id}-${a.name}-${b.name}`;
        es.push(edge(eid, cardID(a.name, id), cardID(b.name, id), fd, 'r', 'l'));
        const p = keyP(a, id, key);
        infos.set(eid, { title: `${compName(id)}, ${a.name} ⇄ ${b.name}`, enc: p?.enc, auth: uniqLoc([p?.auth]), purpose: uniqLoc([p?.purpose]),
          rows: [[t(`${M}.edge.fromTo`), `${a.name} (${a.address}) ⇄ ${b.name} (${b.address})`], [t(`${M}.edge.opener`), opener], [t(`${M}.edge.port`), p ? portsOf([p]) : '—']] });
      }
    };
    chain('clickhouse', 'ch_interserver', t(`${M}.open.replica`), (a, b) => ({
      tone: (a.ch?.queue_size || 0) + (b.ch?.queue_size || 0) > 100 ? 'warn' : 'ok',
      active: (a.ch?.fetched_rows || 0) + (b.ch?.fetched_rows || 0) > 0,
      label: `TCP ${keyPort(a, 'clickhouse', 'ch_interserver', 9010)}${keyIcon(a, 'clickhouse', 'ch_interserver')}, ${t(`${M}.replicated`, { a: b.ch?.fetched_rows ?? '?', b: a.ch?.fetched_rows ?? '?', q: (a.ch?.queue_size || 0) + (b.ch?.queue_size || 0) })}`,
    }));
    // Brokers connect to each other only via RPC (33145); 29093 is the applications' port (Vector, worker, control-plane), not inter-broker.
    const rf = data.status.redpanda?.min_replication;
    chain('redpanda', 'kafka_rpc', t(`${M}.open.both`), (a) => ({ tone: 'muted', active: false,
      label: `TCP ${keyPort(a, 'redpanda', 'kafka_rpc', 33145)}${keyIcon(a, 'redpanda', 'kafka_rpc')}, ${t(`${M}.rpc`)}${rf ? `, ${t(`${M}.brokers`, { n: rf })}` : ''}` }));
    chain('keeper', 'keeper_raft', t(`${M}.open.both`), (a, b) => {
      const up = [a, b].every((n) => n.components.find((c) => c.id === 'keeper')?.state === 'up');
      return { tone: up ? 'muted' : 'down', active: false, label: `TCP ${keyPort(a, 'keeper', 'keeper_raft', 9234)}${keyIcon(a, 'keeper', 'keeper_raft')}, ${t(`${M}.raft`)}` };
    });
    chain('etcd', 'etcd_peer', t(`${M}.open.both`), (a) => ({ tone: 'muted', active: false, label: `TCP ${keyPort(a, 'etcd', 'etcd_peer', 12384)}${keyIcon(a, 'etcd', 'etcd_peer')}, ${t(`${M}.etcdPeers`)}` }));
    // Archive on the witness (2.0.140): an edge from every full node to the archive store (:9400, https), coloured by that node's own reachability
    // (the core's per-node store probe); firewall rows in the detail.
    const arch = data.archive;
    if (arch) {
      const wn = cols.find((n) => n.name === arch.node);
      const ap = wn ? keyP(wn, 'archive', 'archive_s3') : undefined;
      for (const fn of cols.filter((n) => n.role === 'full')) {
        if (!wn || !has.has(cardID(fn.name, 'clickhouse')) || !has.has(cardID(wn.name, 'archive'))) continue;
        const rr = arch.reach.find((x) => x.node === fn.name);
        const ok = !rr || rr.reachable;
        const id = `e:archive-${fn.name}`;
        const right = cols.indexOf(wn) > cols.indexOf(fn);
        es.push(edge(id, cardID(fn.name, 'clickhouse'), cardID(wn.name, 'archive'), { tone: !rr ? 'muted' : ok ? 'ok' : 'down', active: ok && !!rr,
          label: `TCP ${ap?.port ?? 9400} TLS${rr && !ok ? `, ${t(`${M}.archiveUnreachable`)}` : ''}` }, right ? 'r' : 'ls', right ? 'l' : 'rt'));
        infos.set(id, { title: `${compName('archive')}, ${fn.name} → ${wn.name}`, enc: ap?.enc, auth: uniqLoc([ap?.auth]), purpose: uniqLoc([ap?.purpose]),
          rows: [[t(`${M}.edge.fromTo`), `${fn.name} (${fn.address}) → ${wn.name} (${arch.endpoint})`], [t(`${M}.edge.opener`), t(`${M}.open.archive`)], [t(`${M}.edge.port`), ap ? portsOf([ap]) : '—'],
            [t(`${M}.archiveReach`), !rr ? '—' : ok ? t(`${M}.archiveOk`) : `${t(`${M}.archiveUnreachable`)}${rr.reason ? ` (${rr.reason})` : ''}`],
            ...arch.firewall.filter((f) => f.from === fn.address).map((f): [string, string] => [t(`${M}.archiveFirewall`), t(`${M}.archiveFirewallRule`, { from: f.from, port: f.port })])] });
      }
    }
    // VRRP: the advert is sent by the one holding the virtual IP (MASTER), backups listen: arrow from the owner to the backups.
    const kaNodes = cols.filter((n) => has.has(cardID(n.name, 'keepalived')));
    const kaHolder = kaNodes.find((n) => n.vip_holder);
    for (const n of kaNodes) {
      if (!kaHolder || n === kaHolder) continue;
      const id = `e:keepalived-${kaHolder.name}-${n.name}`;
      const right = cols.indexOf(n) > cols.indexOf(kaHolder);
      es.push(edge(id, cardID(kaHolder.name, 'keepalived'), cardID(n.name, 'keepalived'), { tone: 'muted', active: false, label: `${t(`${M}.vrrp`)}${keyIcon(kaHolder, 'keepalived', 'vrrp')}` }, right ? 'r' : 'ls', right ? 'l' : 'rt'));
      const p = keyP(kaHolder, 'keepalived', 'vrrp');
      infos.set(id, { title: `${compName('keepalived')}, ${kaHolder.name} → ${n.name}`, enc: p?.enc, auth: uniqLoc([p?.auth]), purpose: uniqLoc([p?.purpose]),
        rows: [[t(`${M}.edge.fromTo`), `${kaHolder.name} (${kaHolder.address}) → ${n.name} (${n.address})`], [t(`${M}.edge.opener`), t(`${M}.open.holder`)], [t(`${M}.edge.port`), t(`${M}.vrrp`)]] });
    }
    // PostgreSQL: leader -> replica (data flow; the replica opens the connection).
    const pgMembers = data.status.postgres?.members || [];
    const leader = pgMembers.find((m) => m.role === 'leader');
    if (leader) {
      const li = cols.findIndex((n) => n.address === leader.host || n.name === leader.name);
      for (const m of pgMembers) {
        if (m === leader) continue;
        const ri = cols.findIndex((n) => n.address === m.host || n.name === m.name);
        if (li < 0 || ri < 0) continue;
        const right = ri > li;
        const ok = m.state === 'streaming' || m.state === 'running';
        const id = `e:pg-${m.name}`;
        es.push(edge(id, cardID(cols[li].name, 'postgres'), cardID(cols[ri].name, 'postgres'), {
          tone: ok ? (m.lag_bytes > 16 << 20 ? 'warn' : 'ok') : 'down', active: ok,
          label: `TCP ${keyPort(cols[li], 'postgres', 'pg', 5432)}${keyIcon(cols[li], 'postgres', 'pg')}, ${t(`${M}.pgRepl`, { mode: m.role === 'sync_standby' ? 'sync' : 'async', lag: fmtLag(m.lag_bytes) })}`,
        }, right ? 'r' : 'ls', right ? 'l' : 'rt'));
        const p = keyP(cols[li], 'postgres', 'pg');
        infos.set(id, { title: `${compName('postgres')}, ${cols[li].name} → ${cols[ri].name}`, enc: p?.enc, auth: uniqLoc([p?.auth]), purpose: uniqLoc([p?.purpose]),
          rows: [[t(`${M}.edge.fromTo`), `${cols[li].name} (${leader.role}) → ${cols[ri].name} (${m.role})`], [t(`${M}.edge.opener`), t(`${M}.open.pgReplica`)], [t(`${M}.edge.port`), p ? portsOf([p]) : '—']] });
      }
    }
    // Arrows with details are clickable (the arrow and its label).
    for (const e of es) {
      if (!infos.has(e.id) || !e.data) continue;
      const eSel: Sel = { kind: 'edge', id: e.id };
      e.data = { ...e.data, selected: isSel(eSel), onSelect: () => setSel(eSel) };
    }
    return { nodes: ns, edges: es, infos };
  }, [data, sel, t, loc, compName]);

  useEffect(() => {
    setFlowNodes(nodes.map((n) => {
      const p = dragged.current.get(n.id);
      return p ? { ...n, position: p } : n;
    }));
  }, [nodes, setFlowNodes]);
  const handleNodesChange = useCallback((changes: NodeChange<Node>[]) => {
    for (const c of changes) if (c.type === 'position' && c.position) dragged.current.set(c.id, c.position);
    onNodesChange(changes);
  }, [onNodesChange]);

  if (missing) return <>{fallback}</>;
  const problems = data?.status.problems || [];
  const comps = data ? data.nodes.flatMap((n) => n.components) : [];
  const up = comps.filter((c) => c.state === 'up').length;
  const bad = comps.filter((c) => c.state === 'down' || c.state === 'missing').length;
  const M = 'assurance.continuity.map';
  const externals = groupIntegrations(data?.integrations || []);
  const senderCount = data ? data.nodes.reduce((s, n) => s + n.senders.length, 0) : 0;
  // Rows of the "External systems" table: the virtual IP, the log sources and every integration; a click opens the same detail as on the map.
  type ExtRow = { key: string; sel: Sel; name: string; dirs: ('in' | 'out')[]; remote: string; state: ReactNode; warnings: number };
  const extRows: ExtRow[] = !data ? [] : [
    ...(data.vip ? [{
      key: 'vip', sel: { kind: 'vip' } as Sel, name: t(`${M}.vip`), dirs: ['in' as const], remote: `${data.vip.address}/${data.vip.prefix}`,
      state: <StatusBadge tone={data.vip.up ? 'ok' : 'danger'} label={data.vip.up ? (data.vip.holder || t(`${M}.st.up`)) : t(`${M}.st.down`)} />, warnings: 0,
    }] : []),
    {
      key: 'sources', sel: { kind: 'sources' } as Sel, name: t(`${M}.sources`), dirs: ['in' as const], remote: '',
      state: senderCount ? <StatusBadge tone="ok" label={t(`${M}.connections`, { n: senderCount })} /> : <StatusBadge tone="neutral" label={t(`${M}.noSenders`)} />, warnings: 0,
    },
    ...externals.map((it) => ({
      key: it.id, sel: { kind: 'integration', id: it.id } as Sel,
      name: it.members ? t(`${M}.archives`, { n: it.members.length }) : `${t(`${M}.kind.${it.kind}`)}: ${it.name}`,
      dirs: (['in', 'out'] as const).filter((d) => it.links.some((l) => l.dir === d)),
      remote: it.remote || '',
      state: it.configured === false ? <StatusBadge tone="neutral" label={t(`${M}.notConfigured`)} />
        : <StatusBadge tone={it.enabled ? (it.warnings.length ? 'warn' : 'ok') : 'neutral'} label={it.enabled ? t(`${M}.enabled`) : t(`${M}.disabled`)} />,
      warnings: it.warnings.length,
    })),
  ];
  const nodeState = (n: MapNode) => {
    const down = n.components.filter((c) => c.state === 'down' || c.state === 'missing').length;
    if (n.reach?.state === 'unreachable') return <StatusBadge tone="danger" label={t('assurance.continuity.nodes.unreachable')} />;
    if (down) return <StatusBadge tone="danger" label={t(`${M}.badCount`, { n: down })} />;
    if (n.reach?.state === 'partial') return <StatusBadge tone="warn" label={t('assurance.continuity.nodes.reach_partial')} />;
    return <StatusBadge tone="ok" label={t(`${M}.upCount`, { n: n.components.filter((c) => c.state === 'up').length })} />;
  };
  const refresh = (
    <button type="button" onClick={() => void load(true)} disabled={busy} className="inline-flex h-8 items-center gap-1.5 rounded-md border border-border-strong px-2.5 text-sm text-foreground hover:bg-surface-2 disabled:opacity-60" data-testid="cluster-map-refresh">
      <RefreshCw className={`h-3.5 w-3.5 ${busy ? 'animate-spin' : ''}`} />{t(`${M}.refresh`)}
    </button>
  );

  return (
    <div className={`space-y-4${fill && view === 'graph' ? ' fit:flex fit:flex-col fit:min-h-0 fit:flex-1 fit:space-y-0 fit:gap-4' : ''}`}>
      <div className="flex flex-wrap items-center justify-between gap-3">
        <SegmentedFilter
          label={t(`${M}.viewLabel`)}
          value={view}
          onChange={setView}
          testId="map-view"
          options={[
            { id: 'servers', label: t(`${M}.viewServers`), testId: 'map-view-servers' },
            { id: 'graph', label: t(`${M}.viewGraph`), testId: 'map-view-graph' },
            { id: 'access', label: t(`${M}.viewAccess`), testId: 'map-view-access', hidden: !data?.access?.length },
          ]}
        />
        <div className="flex flex-wrap items-center gap-3 text-xs text-muted">
          {data && <span className="tabular-nums" title={t(`${M}.answeredBy`, { node: data.node || '?' })}>{t(`${M}.checked`, { at: formatZonedDateTime(data.checked_at) })}</span>}
          {refresh}
        </div>
      </div>
      {(err || problems.length > 0 || data?.queue.error) && (
        <Notice variant="strip" tone={err ? 'danger' : 'warn'} testId="cluster-map-problems">
          {err && <Notice tone="danger" size="xs" role="alert">{err}</Notice>}
          {data?.queue.error && <Notice tone="warn" size="xs">{loc({ tr: data.queue.error, en: data.queue.error_en || '' })}</Notice>}
          {problems.map((p, i) => <Notice key={i} tone="warn" size="xs">{loc(p)}</Notice>)}
        </Notice>
      )}

      {view === 'servers' && (
        !data ? <SkeletonChart className="h-[320px]" /> : (
          <div className="space-y-4" data-testid="cluster-map-servers">
            <KpiRow className="grid-cols-2 md:grid-cols-4">
              <Kpi compact label={t(`${M}.kpiServers`)} value={data.nodes.length} sub={data.vip?.holder ? t(`${M}.kpiVipOn`, { node: data.vip.holder }) : undefined} />
              <Kpi compact label={t(`${M}.kpiUp`)} value={up} tone="success" />
              <Kpi compact label={t(`${M}.kpiBad`)} value={bad} tone={bad ? 'danger' : 'default'} />
              <Kpi compact label={t(`${M}.kpiExternal`)} value={externals.length} sub={data.vector_hour !== undefined && data.vector_hour >= 0 ? t(`${M}.perHour`, { n: data.vector_hour }) : undefined} />
            </KpiRow>
            <Card>
              <CardHeader title={t(`${M}.serversTitle`)} info={t(`${M}.hint`)} />
              <DataTable
                rows={data.nodes}
                rowKey={(n) => n.name}
                onRowClick={(n) => setSel({ kind: 'server', node: n.name })}
                rowLabel={(n) => n.name}
                rowTestId={(n) => `map-row-${n.name}`}
                testId="cluster-map-server-table"
                columns={[
                  {
                    key: 'name',
                    header: t(`${M}.colServer`),
                    className: 'whitespace-nowrap',
                    render: (n) => (
                      <span className="inline-flex items-center gap-1.5">
                        <span className="font-medium">{n.name}</span>
                        {n.vip_holder && <StatusBadge tone="info" dot={false} label={t(`${M}.vipHere`)} />}
                      </span>
                    ),
                  },
                  { key: 'address', header: t(`${M}.address`), className: 'whitespace-nowrap', render: (n) => <span className="font-mono text-xs">{n.address}</span> },
                  { key: 'role', header: t(`${M}.roleLabel`), className: 'whitespace-nowrap', render: (n) => <StatusBadge tone="neutral" dot={false} label={t(`${M}.role.${n.archive ? 'witness_archive' : n.role}`)} /> },
                  { key: 'state', header: t(`${M}.state`), className: 'whitespace-nowrap', render: nodeState },
                  {
                    key: 'version',
                    header: t('assurance.continuity.nodes.colVersion'),
                    render: (n) => (
                      <span className="inline-flex flex-wrap items-center gap-1.5">
                        <span className="font-mono text-xs">{versionLine(n.versions, t) || '—'}</span>
                        {(n.outdated || []).length > 0 && <StatusBadge tone="warn" label={t(`${M}.outdated`)} testId={`map-outdated-${n.name}`} />}
                      </span>
                    ),
                  },
                  { key: 'ssh', header: 'SSH', className: 'whitespace-nowrap', render: (n) => (n.ssh ? <StatusBadge tone="ok" label="SSH" /> : <StatusBadge tone="warn" label={t(`${M}.noSsh`)} />) },
                  { key: 'egress', header: t(`${M}.egress`), className: 'whitespace-nowrap', render: (n) => <span className="font-mono text-xs">{n.egress_ip || n.address}</span> },
                ]}
              />
            </Card>
            <Card>
              <CardHeader title={t(`${M}.externalTitle`)} info={t(`${M}.legendArrow`)} />
              <DataTable
                rows={extRows}
                rowKey={(r) => r.key}
                pageSize={6}
                onRowClick={(r) => setSel(r.sel)}
                rowLabel={(r) => r.name}
                testId="cluster-map-external"
                columns={[
                  { key: 'name', header: t(`${M}.colSystem`), render: (r) => <span className="font-medium">{r.name}</span> },
                  {
                    key: 'dir',
                    header: t(`${M}.colDirection`),
                    className: 'whitespace-nowrap',
                    render: (r) => <span className="inline-flex gap-1">{r.dirs.map((d) => <StatusBadge key={d} tone={d === 'in' ? 'ok' : 'warn'} dot={false} label={t(`${M}.legend${d === 'in' ? 'In' : 'Out'}`)} />)}</span>,
                  },
                  { key: 'remote', header: t(`${M}.remote`), render: (r) => <span className="block max-w-[24rem] truncate font-mono text-xs" title={r.remote}>{r.remote || '—'}</span> },
                  {
                    key: 'state',
                    header: t(`${M}.state`),
                    className: 'whitespace-nowrap',
                    render: (r) => <span className="inline-flex items-center gap-1.5">{r.state}{r.warnings > 0 && <StatusBadge tone="warn" label={String(r.warnings)} title={t(`${M}.warnings`)} />}</span>,
                  },
                ]}
              />
            </Card>
          </div>
        )
      )}

      {view === 'graph' && (
        <section className={`overflow-hidden rounded-lg border border-border bg-surface${fill ? ' fit:flex fit:flex-col fit:min-h-0 fit:flex-1' : ''}`} data-testid="cluster-map">
          <div className="flex flex-wrap items-center justify-between gap-3 border-b border-border px-4 py-2.5">
            <h2 className="flex items-center gap-1.5 text-sm font-medium text-foreground">{t(`${M}.title`)}<InfoHint text={`${t(`${M}.hint`)} ${t(`${M}.legendArrow`)}`} /></h2>
            {/* Arrow colours of external connections: inbound green (left), outbound amber (right); lock tags as on the ports. */}
            <span className="inline-flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-muted" data-testid="map-legend">
              <span className="inline-flex items-center gap-1.5"><span className="h-0.5 w-4 rounded bg-success" />{t(`${M}.legendIn`)}</span>
              <span className="inline-flex items-center gap-1.5"><span className="h-0.5 w-4 rounded bg-warning" />{t(`${M}.legendOut`)}</span>
              <span className="inline-flex flex-wrap gap-x-3" data-testid="map-legend-enc" title={t(`${M}.legendArrow`)}>
                {ENC_LEGEND.map(([tag, key]) => <span key={tag}><span className="font-mono text-foreground">{tag}</span> {t(key)}</span>)}
              </span>
            </span>
          </div>
          <div className={`relative h-[820px] min-h-[560px] bg-background${fill ? ' fit:h-auto fit:flex-1 fit:min-h-[420px]' : ''}`}>
            {!data ? (
              <div className="h-full p-4" role="status" aria-busy="true"><span className="sr-only">{t('assurance.common.loading')}</span><SkeletonChart className="h-full" /></div>
            ) : (
              <ColliderCtx.Provider value={collider}>
                <ReactFlow
                  className="health-topology-flow" nodes={flowNodes} edges={edges} onNodesChange={handleNodesChange} nodeTypes={nodeTypes} edgeTypes={edgeTypes}
                  onMoveStart={(ev) => { if (ev) userMoved.current = true; }} onPaneClick={() => setSel(null)} onEdgeClick={(_, e) => { if (infos.has(e.id)) setSel({ kind: 'edge', id: e.id }); }} ariaLabelConfig={flowLabels} minZoom={0.1} maxZoom={1.6} nodesConnectable={false} proOptions={{ hideAttribution: true }}
                >
                  <Background gap={18} size={1} color="var(--border)" />
                  <Controls className="health-topology-controls" showInteractive={false} />
                  <ColliderSync collider={collider} />
                  <InitialView userMoved={userMoved} />
                </ReactFlow>
              </ColliderCtx.Provider>
            )}
            {data && sel && (
              <DetailPanel data={data} sel={sel} canEdit={canEdit} onClose={() => setSel(null)} compName={compName} edgeInfo={sel.kind === 'edge' ? infos.get(sel.id) : undefined} />
            )}
          </div>
        </section>
      )}

      {view === 'access' && data?.access && data.access.length > 0 && <AccessTable rules={data.access} />}
      {view === 'servers' && data && sel && (
        <DetailPanel modal data={data} sel={sel} canEdit={canEdit} onClose={() => setSel(null)} compName={compName} edgeInfo={sel.kind === 'edge' ? infos.get(sel.id) : undefined} />
      )}
    </div>
  );
}

/** Detail of the selected item: a drawer over the graph, a dialog over the server table (modal). */
function DetailPanel({ data, sel, canEdit, onClose, compName, edgeInfo, modal = false }: { data: ClusterMapResp; sel: Sel; canEdit: boolean; onClose: () => void; compName: (id: string) => string; edgeInfo?: EdgeInfo; modal?: boolean }) {
  const { t } = useI18n();
  const loc = useLoc();
  const node = 'node' in sel ? data.nodes.find((n) => n.name === sel.node) : undefined;
  const row = (k: string, v: ReactNode) => (
    <div className="flex gap-2 text-xs"><span className="w-28 shrink-0 text-muted">{k}</span><span className="min-w-0 break-words font-mono">{v}</span></div>
  );
  // Encryption and authentication rows (same format in port, connection and arrow details); unencrypted ones use the warning color.
  const secRows = (enc: Enc | 'mixed' | undefined, auths: Loc[], tls?: boolean) => (
    <>
      {row(t('assurance.continuity.map.encLabel'), <span className={enc === 'plain' ? 'text-warning' : enc === 'mixed' ? 'text-warning' : ''} data-testid="map-enc">{encText(enc, t, tls)}</span>)}
      {auths.length > 0 && row(t('assurance.continuity.map.authLabel'), auths.map((a) => loc(a)).join(', '))}
    </>
  );
  let title = '';
  let body: ReactNode = null;
  if (sel.kind === 'edge') {
    title = edgeInfo?.title || '';
    body = edgeInfo ? (
      <div className="space-y-2 text-xs" data-testid="map-edge-detail">
        <div className="space-y-1">
          {edgeInfo.rows.map(([k, v]) => <Fragment key={k}>{row(k, v)}</Fragment>)}
          {(edgeInfo.sec || []).length > 1 ? (
            <div className="pt-1" data-testid="map-enc-list">
              <p className="mb-0.5 text-muted">{t('assurance.continuity.map.encLabel')} / {t('assurance.continuity.map.authLabel')}</p>
              {(edgeInfo.sec || []).map((x) => (
                <p key={x.what} className="font-mono text-xs">
                  <span className="text-foreground">{x.what}</span>{' '}
                  <span className={x.enc === 'plain' ? 'text-warning' : ''}>{encText(x.enc, t)}</span>
                  {x.auth && <span className="block pl-3 font-sans text-muted">{loc(x.auth)}</span>}
                </p>
              ))}
            </div>
          ) : secRows(edgeInfo.enc, edgeInfo.auth || [])}
        </div>
        {(edgeInfo.purpose || []).map((p, i) => <p key={i} className="text-muted">{loc(p)}</p>)}
        <p className="text-xs text-muted">{t('assurance.continuity.map.edge.note')}</p>
      </div>
    ) : null;
  } else if (sel.kind === 'vip') {
    const v = data.vip;
    title = t('assurance.continuity.map.vip');
    body = (
      <div className="space-y-3">
        {v && <div className="space-y-1">{row(t('assurance.continuity.map.address'), `${v.address}/${v.prefix}`)}{row(t('assurance.continuity.map.port'), `${v.port}/tcp`)}{row(t('assurance.continuity.map.holder'), v.holder || '?')}{row(t('assurance.continuity.map.state'), v.up ? t('assurance.continuity.map.st.up') : (loc({ tr: v.error || '', en: v.error_en || '' }) || t('assurance.continuity.map.st.down')))}</div>}
        <p className="text-xs text-muted">{t('assurance.continuity.map.vipHint')}</p>
        <div data-testid="map-vip-ports">
          <p className="mb-1 text-xs font-semibold">{t('assurance.continuity.map.vipPorts')} <InfoHint text={t('assurance.continuity.map.vipPortsHint')} /></p>
          <table className="w-full text-xs">
            <tbody>
              {vipPorts(data).map((p) => (
                <tr key={`${p.proto}${p.port}`} className="border-t border-border align-top">
                  <td className="py-1 pr-2 font-mono whitespace-nowrap">{p.port}/{p.proto}{encIcon(p.enc, p.tls)}</td>
                  <td className="py-1 text-muted">{p.label ? `${p.label}: ` : ''}{p.purpose ? loc(p.purpose) : t('assurance.continuity.map.vipPortSyslog')}{p.enc ? `, ${encText(p.enc, t)}` : ''}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
        {/* The virtual IP is edited only in the Cluster tab; the map just shows status. */}
        <Link href="/system?tab=cluster" className="inline-block text-xs font-semibold text-primary hover:underline" data-testid="map-vip-edit-link">
          {t(canEdit ? 'assurance.continuity.map.vipEdit' : 'assurance.continuity.map.vipOpen')}
        </Link>
      </div>
    );
  } else if (sel.kind === 'integration') {
    const it = groupIntegrations(data.integrations || []).find((x) => x.id === sel.id);
    title = it ? (it.members ? t('assurance.continuity.map.archives', { n: it.members.length }) : `${t(`assurance.continuity.map.kind.${it.kind}`)}, ${it.name}`) : '';
    body = it ? (
      <div className="space-y-3 text-xs">
        <div className="space-y-1">
          {it.configured === false && <Notice tone="warn" size="xs">{t('assurance.continuity.map.notConfiguredHint')}</Notice>}
          {it.members && it.members.map((m) => row(m.name, m.remote || '—'))}
          {!it.members && it.remote && row(t('assurance.continuity.map.remote'), it.remote)}
          {row(t('assurance.continuity.map.state'), `${it.enabled ? t('assurance.continuity.map.enabled') : t('assurance.continuity.map.disabled')}${it.status ? `, ${it.status}` : ''}`)}
          {it.events_hour >= 0 && row(t('assurance.continuity.map.lastHour'), String(it.events_hour))}
          {it.senders && it.senders.length > 0 && row(t('assurance.continuity.map.senders'), it.senders.join(', '))}
        </div>
        {it.warnings.map((w, i) => <Notice key={i} tone="warn" size="xs">{loc(w)}</Notice>)}
        <div>
          <p className="mb-1 font-semibold">{t('assurance.continuity.map.links')}</p>
          <div className="space-y-2">
            {it.links.map((l, i) => (
              <div key={i} className="rounded border border-border/70 p-2">
                <p className="font-mono font-semibold">{l.proto.toUpperCase()} {l.port}{encIcon(l.enc)}, {t(`assurance.continuity.map.dir.${l.dir}`)}</p>
                <p className="mt-0.5 text-muted">{loc(l.purpose)}</p>
                <div className="mt-1.5 space-y-0.5">
                  {row(t('assurance.continuity.map.initiator'), l.dir === 'in'
                    ? `${it.members ? t('assurance.continuity.map.kind.restore') : t(`assurance.continuity.map.kind.${it.kind}`)} (${t('assurance.continuity.map.external')})`
                    : `${t(`assurance.continuity.map.comp.${l.component}`)}, ${l.nodes.length ? l.nodes.join(', ') : t('assurance.continuity.map.noNodes')}`)}
                  {row(t('assurance.continuity.map.sourceIP'), l.dir === 'in' ? t('assurance.continuity.map.senderIP') : (l.source_ips && l.source_ips.length ? l.source_ips.join(', ') : '—'))}
                  {row(t('assurance.continuity.map.destination'), (l.targets && l.targets.length ? l.targets : l.target ? [l.target] : ['—']).join(', '))}
                  {row(t('assurance.continuity.map.portProto'), `${l.port}/${l.proto === 'udp' ? 'udp' : 'tcp'}${l.proto === 'kafka' ? ' (Kafka)' : l.proto === 'https' ? ' (HTTPS)' : ''}`)}
                  {l.enc !== undefined && secRows(l.enc, l.auth ? [l.auth] : [])}
                  {l.once && <p className="text-muted">{t('assurance.continuity.map.once')}</p>}
                </div>
              </div>
            ))}
          </div>
        </div>
      </div>
    ) : null;
  } else if (sel.kind === 'sources') {
    title = t('assurance.continuity.map.sources');
    const all = data.nodes.flatMap((n) => n.senders.map((s) => ({ ...s, node: n })));
    body = (
      <div className="space-y-2 text-xs">
        <p className="text-muted" data-keep-visible>{t('assurance.continuity.map.sourcesHint')}</p>
        {all.length === 0 && <p>{t('assurance.continuity.map.noSenders')}</p>}
        {all.map((s, i) => (
          <p key={i} className="flex flex-wrap items-center gap-1.5 font-mono">{s.address} → {s.node.name} ({s.connections}{s.tls_connections ? `, ${s.tls_connections} TLS` : ''}){!s.node.vip_holder && <StatusBadge tone="warn" label={t('assurance.continuity.map.directShort')} />}</p>
        ))}
      </div>
    );
  } else if (sel.kind === 'server' && node) {
    title = `${node.name}, ${node.address}`;
    body = (
      <div className="space-y-2 text-xs">
        {row(t('assurance.continuity.map.roleLabel'), t(`assurance.continuity.map.role.${node.archive ? 'witness_archive' : node.role}`))}
        {row(t('assurance.continuity.map.install'), node.managed ? t('assurance.continuity.map.managed') : t('assurance.continuity.map.manual'))}
        {row('SSH', node.ssh ? 'OK' : loc({ tr: node.error || '', en: node.error_en || '' }) || t('assurance.continuity.map.noSsh'))}
        {(node.reach?.state === 'unreachable' || node.reach?.state === 'partial') && row(
          t('assurance.continuity.map.reach'),
          <span className={node.reach.state === 'unreachable' ? 'text-danger' : 'text-warning'} data-testid={`map-reach-${node.name}`}>
            {node.reach.state === 'unreachable' ? t('assurance.continuity.nodes.unreachable') : t('assurance.continuity.nodes.reach_partial')}
            {node.reach.state === 'unreachable' && `, ${node.reach.last_seen ? t('assurance.continuity.nodes.lastSeen', { at: formatZonedDateTime(node.reach.last_seen), ago: fmtAgo(node.reach.last_seen) }) : t('assurance.continuity.nodes.lastSeenNone')}`}
            {node.reach.down.length > 0 && <span className="block text-muted">{reachReason({ ...node.reach, error: undefined }, t)}</span>}
          </span>,
        )}
        {row(t('assurance.continuity.map.egress'), node.egress_ip || node.address)}
        {node.versions && ['control-plane', 'worker', 'ui', 'gateway'].filter((k) => node.versions?.[k]).map((k) => (
          <Fragment key={k}>{row(`${t(`assurance.continuity.map.ver.${k}`)} ${t('assurance.continuity.map.ver.label')}`, `${node.versions?.[k]}${data.version && k !== 'gateway' && node.versions?.[k] !== data.version ? ` (${t('assurance.continuity.map.ver.target', { v: data.version })})` : ''}`)}</Fragment>
        ))}
        {(node.outdated || []).length > 0 && (
          <div className="border-t border-border pt-2" data-keep-visible>
            <Notice tone="warn" size="xs">{t('assurance.continuity.map.outdatedTitle')}</Notice>
            {(node.outdated || []).map((o) => <p key={o} className="font-mono text-xs">{o}</p>)}
            <p className="mt-1 text-muted">{t('assurance.continuity.map.outdatedHint')}</p>
          </div>
        )}
        {(node.others || []).length > 0 && (
          <div className="pt-1" data-testid={`map-others-${node.name}`}>
            <p className="mb-1 font-semibold">{t('assurance.continuity.map.othersTitle')}</p>
            {(node.others || []).map((o) => (
              <p key={o.name} className="flex flex-wrap items-center gap-1.5 font-mono text-xs"><StatusBadge tone={o.state === 'running' ? 'ok' : 'danger'} label={o.name} />{o.ports ? <span className="text-muted">{o.ports}</span> : null}</p>
            ))}
          </div>
        )}
        <div className="space-y-1 pt-1">
          {node.components.map((c) => (
            <div key={c.id} className="flex flex-wrap items-center gap-1.5">
              <span className="min-w-[10rem]">{compName(c.id)}</span>
              <StatusBadge tone={c.state === 'up' ? 'ok' : c.state === 'unknown' ? 'neutral' : 'danger'} label={t(`assurance.continuity.map.st.${c.state}`)} />
              {c.role && <span className="text-muted">{c.role_loc ? loc(c.role_loc) : c.role}</span>}
              {c.reason && c.state !== 'up' ? <Notice tone="danger" size="xs">{loc(c.reason)}</Notice> : null}
            </div>
          ))}
        </div>
      </div>
    );
  } else if (sel.kind === 'component' && node) {
    const c = node.components.find((x) => x.id === sel.id);
    title = `${compName(sel.id)}, ${node.name}`;
    const cons = data.queue.consumers.filter((x) => x.node === node.name);
    body = c ? (
      <div className="space-y-3 text-xs">
        <div className="space-y-1">
          {row(t('assurance.continuity.map.state'), `${t(`assurance.continuity.map.st.${c.state}`)}${c.status ? ` (${c.status})` : ''}`)}
          {c.reason && c.state !== 'up' && <div data-testid="map-comp-reason">{row(t('assurance.continuity.map.reason'), loc(c.reason))}</div>}
          {c.role && row(t('assurance.continuity.map.roleLabel'), c.role_loc ? loc(c.role_loc) : c.role)}
          {c.container && row(t('assurance.continuity.map.container'), c.container)}
        </div>
        <div>
          <p className="mb-1 font-semibold">{t('assurance.continuity.map.ports')}</p>
          <table className="w-full text-xs">
            <tbody>
              {c.ports.map((p, i) => (
                <tr key={i} className="border-t border-border align-top" data-testid={`map-port-${p.key || p.port}`}>
                  <td className="py-1 pr-2 font-mono whitespace-nowrap">{p.proto === 'vrrp' ? `${t('assurance.continuity.map.vrrp')}${encIcon(p.enc)}` : portText(p)}</td>
                  <td className="py-1 text-muted">
                    <span className="text-foreground">{loc(p.purpose)}</span>
                    <span className={`block ${p.enc === 'plain' ? 'text-warning' : ''}`}>{encText(p.enc, t, p.tls)}</span>
                    {p.auth && <span className="block">{t('assurance.continuity.map.authLabel')}: {loc(p.auth)}</span>}
                    {p.exposure && <span className="block">{t('assurance.continuity.map.expoLabel')}: {expoText(p, t)}</span>}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
          <p className="mt-1.5 text-xs text-muted">{t('assurance.continuity.map.portsNote')}</p>
        </div>
        {c.id === 'vector' && <div>{row(t('assurance.continuity.map.sources'), node.senders.length ? node.senders.map((s) => `${s.address} (${s.connections})`).join(', ') : t('assurance.continuity.map.noSenders'))}</div>}
        {c.id === 'redpanda' && (
          <div className="space-y-1">
            {data.queue.topics.map((tp) => row(tp.name, `${tp.partitions} ${t('assurance.continuity.map.partitions')}, ${tp.rate >= 0 ? t('assurance.continuity.map.eps', { n: fmtRate(tp.rate) }) : t('assurance.continuity.map.measuring')}`))}
            {data.queue.brokers.map((b) => row(`broker ${b.id}`, `${b.address}, ${b.leaders} ${t('assurance.continuity.map.leaders')}`))}
          </div>
        )}
        {c.id === 'worker' && (
          <div className="space-y-1">
            {cons.length === 0 && <Notice tone="danger" size="xs">{t('assurance.continuity.map.notConsuming')}</Notice>}
            {cons.map((x, i) => <div key={i}>{row(t('assurance.continuity.map.partitions'), x.partitions.join(', '))}{row(t('assurance.continuity.map.lag'), String(x.lag))}</div>)}
          </div>
        )}
        {c.id === 'clickhouse' && node.ch && (
          <div className="space-y-1">
            {row(t('assurance.continuity.map.writtenLabel'), `${node.ch.inserted_rows} / ${t('assurance.continuity.map.secs', { n: node.ch.window_sec })}`)}
            {row(t('assurance.continuity.map.fetchedLabel'), `${node.ch.fetched_rows} / ${t('assurance.continuity.map.secs', { n: node.ch.window_sec })}`)}
            {row(t('assurance.continuity.map.replQueue'), `${node.ch.queue_size}, ${t('assurance.continuity.map.secs', { n: node.ch.delay_sec })}`)}
            {node.ch.error && <Notice tone="danger" size="xs">{node.ch.error}</Notice>}
          </div>
        )}
      </div>
    ) : null;
  }
  if (modal) {
    return (
      <Modal open onClose={onClose} title={title} wide>
        <div data-testid="cluster-map-detail">{body}</div>
      </Modal>
    );
  }
  return (
    <aside className="absolute right-0 top-0 z-20 h-full w-[360px] max-w-full overflow-y-auto border-l border-border bg-surface p-4 shadow-overlay" data-testid="cluster-map-detail">
      <div className="mb-3 flex items-start justify-between gap-2">
        <h3 className="text-sm font-semibold">{title}</h3>
        <button type="button" onClick={onClose} className="rounded p-1 text-muted hover:bg-surface-2" aria-label={t('common.close')}><X className="h-4 w-4" /></button>
      </div>
      {body}
    </aside>
  );
}

// Network access requirements: who -> whom, which port/protocol and why (firewall rules). Downloadable as CSV.
function AccessTable({ rules }: { rules: AccessRule[] }) {
  const { t } = useI18n();
  const loc = useLoc();
  const cats = ['user', 'ingest', 'integration', 'cluster', 'management'].filter((c) => rules.some((r) => r.category === c));
  const [cat, setCat] = useState<string>('all');
  const [hideUnconf, setHideUnconf] = useState(false);
  const shown = rules.filter((r) => (cat === 'all' || r.category === cat) && (!hideUnconf || r.configured));
  const portText = (r: AccessRule) => (r.proto === 'vrrp' ? 'VRRP (IP 112)' : `${r.port}/${r.proto}`);
  const accFrom = (r: AccessRule) => (r.from_loc ? loc(r.from_loc) : r.from);
  const accTo = (r: AccessRule) => (r.to_loc ? loc(r.to_loc) : r.to);
  const download = () => {
    const esc = (v: string) => `"${v.replace(/"/g, '""')}"`;
    const head = [t('assurance.continuity.map.acc.category'), t('assurance.continuity.map.acc.from'), t('assurance.continuity.map.acc.to'),
      t('assurance.continuity.map.acc.port'), t('assurance.continuity.map.encLabel'), t('assurance.continuity.map.acc.purpose'), t('assurance.continuity.map.acc.state')];
    const lines = [head.map(esc).join(','), ...shown.map((r) => [t(`assurance.continuity.map.cat.${r.category}`), accFrom(r), accTo(r), portText(r),
      r.enc ? t(`assurance.continuity.map.enc.${r.enc}`) : '', loc(r.purpose),
      r.configured ? t('assurance.continuity.map.acc.active') : t('assurance.continuity.map.notConfigured')].map(esc).join(','))];
    const url = URL.createObjectURL(new Blob(['﻿' + lines.join('\r\n')], { type: 'text/csv;charset=utf-8' }));
    const a = document.createElement('a');
    a.href = url;
    a.download = 'qubesight-ag-erisimleri.csv';
    a.click();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
  };
  return (
    <Card testId="cluster-access">
      <CardHeader title={t('assurance.continuity.map.acc.title')} info={t('assurance.continuity.map.acc.hint')} />
      <Toolbar
        className="px-3 pt-3"
        filters={
          <>
            <SegmentedFilter
              label={t('assurance.continuity.map.acc.category')}
              value={cat}
              onChange={setCat}
              testId="cluster-access-cat"
              options={['all', ...cats].map((c) => ({
                id: c,
                label: c === 'all' ? t('assurance.continuity.map.acc.all') : t(`assurance.continuity.map.cat.${c}`),
                count: c === 'all' ? rules.length : rules.filter((r) => r.category === c).length,
                testId: `cluster-access-cat-${c}`,
              }))}
            />
            <Switch checked={hideUnconf} onChange={setHideUnconf} label={t('assurance.continuity.map.acc.hideUnconf')} showLabel testId="cluster-access-hide-unconf" />
          </>
        }
        actions={<Button size="sm" onClick={download} data-testid="cluster-access-csv">{t('assurance.continuity.map.acc.csv')}</Button>}
      />
      <DataTable
        rows={shown}
        rowKey={(r) => `${r.category}|${r.from}|${r.to}|${r.proto}|${r.port}`}
        stickyHeader
        pageSize={12}
        testId="cluster-access-table"
        rowClassName={(r) => (r.configured ? '' : 'text-muted')}
        columns={[
          { key: 'from', header: t('assurance.continuity.map.acc.from'), className: 'break-words', render: accFrom },
          { key: 'to', header: t('assurance.continuity.map.acc.to'), className: 'break-words', render: accTo },
          { key: 'port', header: t('assurance.continuity.map.acc.port'), className: 'whitespace-nowrap', render: (r) => <span className="font-mono" title={r.enc ? encText(r.enc, t) : undefined}>{portText(r)}{encIcon(r.enc)}</span> },
          {
            key: 'purpose',
            header: t('assurance.continuity.map.acc.purpose'),
            render: (r) => (
              <span className="inline-flex flex-wrap items-center gap-1.5">
                <span>{loc(r.purpose)}</span>
                {!r.configured && <StatusBadge tone="neutral" label={t('assurance.continuity.map.notConfigured')} />}
              </span>
            ),
          },
        ]}
      />
    </Card>
  );
}
