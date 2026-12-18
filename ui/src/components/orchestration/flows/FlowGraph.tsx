// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// The flow canvas. Same React Flow setup as the product Mindmap (Background, Controls, node box with a coloured left stripe, hairline edges),
// plus live motion: dashes running along active edges, travelling dots by real 7-day volume, a soft pulse on a node when a new run passes it,
// and an enter animation for nodes that appear while building. A failing node or edge carries the server's real last error as its tooltip.

import React, { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState } from 'react';
import {
  BaseEdge, Background, Panel, Controls, applyNodeChanges, EdgeLabelRenderer, Handle, Position, ReactFlow, ReactFlowProvider, getBezierPath, useReactFlow,
  type Edge, type EdgeProps, type Node, type NodeChange, type NodeProps,
} from '@xyflow/react';
import { Bot, ClipboardCheck, Clock, Database, FileText, Flag, RotateCcw, Send, ShieldOff, Ticket, Users, Workflow, Zap, type LucideIcon } from 'lucide-react';
import { useFlowAriaLabels } from '@/components/ui/flowLabels';
import { useI18n } from '@/i18n';
import { modeText, type GEdge, type GNode, type Graph, type IconKey, type Tone } from './flowModel';
import type { Mode } from './catalog';

const ICONS: Record<IconKey, LucideIcon> = {
  data: Database, trigger: Zap, agent: Bot, rule: Workflow, ticket: Ticket, decision: ClipboardCheck, group: Users, note: FileText, fp: Flag, mask: ShieldOff, siem: Send, stop: Clock,
};

const STRIPE: Record<Tone, string> = { ok: 'bg-success', fail: 'bg-danger', off: 'bg-surface-2', stop: 'bg-border-strong', draft: 'bg-info' };
const EDGE_COLOR = { ok: 'var(--success)', fail: 'var(--danger)', off: 'var(--border-strong)' } as const;
const MODE_CLS: Record<Mode, string> = { preview: 'border-border text-muted', approval: 'border-info text-info', automatic: 'border-warning text-warning' };


interface NodeData extends Record<string, unknown> { g: GNode; v?: boolean }
/** Selection, dimming and pulses reach the nodes through context, so they never replace a node object (identity, position and measured size stay put while dragging). */
interface NodeUi { selectedId?: string | null; highlight?: string | null; pulses: Record<string, { seq: number; fail: boolean }> }
const UiCtx = createContext<NodeUi>({ pulses: {} });
type FlowNode = Node<NodeData, 'fl'>;
interface EdgeData extends Record<string, unknown> { g: GEdge; dim: boolean; animate: boolean }
type FlowEdge = Edge<EdgeData, 'fe'>;

function FlowNodeView({ data }: NodeProps<FlowNode>) {
  const { g, v } = data;
  const ui = useContext(UiCtx);
  const { t } = useI18n();
  const why = g.tone === 'fail' ? `${t('flows.g.failing')}${g.why ? `: ${g.why}` : ''}` : undefined;
  const selected = ui.selectedId === g.id;
  const dim = !!ui.highlight && !g.flows.includes(ui.highlight);
  const pulse = ui.pulses[g.id];
  const I = ICONS[g.icon];
  const surface = 'bg-surface-2';
  return (
    <div
      role="button"
      tabIndex={0}
      aria-label={`${g.label}${g.sub ? ' — ' + g.sub : ''}`}
      title={why}
      aria-description={why}
      data-testid={`flow-node-${g.kind}`}
      data-node-id={g.id}
      className={`group flow-node-enter relative flex items-center gap-2 rounded-md border px-3 text-left select-none cursor-grab active:cursor-grabbing overflow-hidden transition-[opacity,colors] focus:outline-none focus-visible:ring-2 focus-visible:ring-primary ${surface} ${
        selected ? 'ring-1 ring-primary border-primary' : g.tone === 'fail' ? 'border-danger' : 'border-border-strong hover:border-primary'
      } ${dim ? 'opacity-40' : ''} ${g.tone === 'off' ? 'opacity-70' : ''}`}
      style={{ width: g.w, height: g.h }}
    >
      <Handle type="target" position={v ? Position.Top : Position.Left} isConnectable={false} className="!pointer-events-none !h-px !w-px !min-w-0 !min-h-0 !border-0 !bg-transparent !opacity-0" />
      <span className={`absolute left-0 top-0 bottom-0 w-0.5 ${STRIPE[g.tone]}`} aria-hidden />
      <I className={`w-3.5 h-3.5 shrink-0 ${g.tone === 'fail' ? 'text-danger' : 'text-muted'}`} />
      <div className="min-w-0 flex-1 leading-tight">
        <p className="truncate text-xs font-medium text-foreground">{g.label}</p>
        {g.sub && <p className={`truncate text-xs mt-0.5 text-muted ${why ? 'group-focus-visible:hidden' : ''}`}>{g.sub}</p>}
        {why && <p className="mt-0.5 hidden truncate text-xs text-danger group-focus-visible:block" data-testid="flow-node-why">{why}</p>}
      </div>
      {g.chip && <span className="shrink-0 rounded border border-border px-1.5 text-xs text-muted">{g.chip}</span>}
      {pulse && <span key={pulse.seq} aria-hidden className="flow-pulse pointer-events-none absolute inset-0 rounded-md" style={{ ['--flow-pulse' as string]: pulse.fail ? 'var(--danger)' : 'var(--success)' }} />}
      <Handle type="source" position={v ? Position.Bottom : Position.Right} isConnectable={false} className="!pointer-events-none !h-px !w-px !min-w-0 !min-h-0 !border-0 !bg-transparent !opacity-0" />
    </div>
  );
}

/** Point on the same cubic curve getBezierPath draws (horizontal control points at half the distance). */
function bezierAt(sx: number, sy: number, tx: number, ty: number, t: number, vertical = false) {
  const u = 1 - t;
  if (vertical) {
    const c = Math.abs(ty - sy) * 0.5;
    return {
      x: u * u * u * sx + 3 * u * u * t * sx + 3 * u * t * t * tx + t * t * t * tx,
      y: u * u * u * sy + 3 * u * u * t * (sy + c) + 3 * u * t * t * (ty - c) + t * t * t * ty,
    };
  }
  const c = Math.abs(tx - sx) * 0.5;
  const x = u * u * u * sx + 3 * u * u * t * (sx + c) + 3 * u * t * t * (tx - c) + t * t * t * tx;
  const y = u * u * u * sy + 3 * u * u * t * sy + 3 * u * t * t * ty + t * t * t * ty;
  return { x, y };
}

function FlowEdgeView({ id, sourceX, sourceY, targetX, targetY, sourcePosition, targetPosition, data }: EdgeProps<FlowEdge>) {
  const g = data!.g;
  const { t } = useI18n();
  const [d] = getBezierPath({ sourceX, sourceY, targetX, targetY, sourcePosition, targetPosition });
  const color = EDGE_COLOR[g.tone];
  const p = bezierAt(sourceX, sourceY, targetX, targetY, sourcePosition === Position.Bottom ? 0.5 : 0.62, sourcePosition === Position.Bottom);
  const live = data!.animate && g.tone !== 'off';
  const chip = g.label || g.mode || g.n !== undefined;
  const dur = g.dots >= 3 ? 2.2 : g.dots === 2 ? 3 : 4.2;
  return (
    <g className={data!.dim ? 'opacity-25' : ''}>
      {g.tone === 'fail' && (
        <path d={d} fill="none" stroke="transparent" strokeWidth={14} style={{ pointerEvents: 'stroke' }}><title>{`${t('flows.g.failing')}${g.why ? `: ${g.why}` : ''}`}</title></path>
      )}
      <BaseEdge id={id} path={d} style={{ stroke: g.tone === 'off' ? 'var(--border-strong)' : 'var(--border-strong)', strokeWidth: 1.5, strokeDasharray: g.dashed ? '4 4' : undefined }} />
      {live && <path d={d} fill="none" stroke={color} strokeWidth={1.75} strokeDasharray="7 6" strokeLinecap="round" opacity={0.85} className="health-topology-flow-edge-motion" />}
      {live && Array.from({ length: g.dots }).map((_, i) => (
        <circle key={i} r={3} fill={color}>
          <animateMotion dur={`${dur}s`} begin={`${(i * dur) / g.dots}s`} repeatCount="indefinite" path={d} />
        </circle>
      ))}
      {chip && (
        <EdgeLabelRenderer>
          <div
            className="nodrag nopan pointer-events-none absolute z-10 flex max-w-[230px] items-center gap-1 rounded-md border border-border bg-surface px-1.5 py-0.5 text-xs text-foreground"
            style={{ transform: `translate(-50%, -50%) translate(${p.x}px, ${p.y}px)` }}
          >
            {g.label && <span className="truncate">{g.label}</span>}
            {g.mode && <span className={`shrink-0 rounded border px-1 ${MODE_CLS[g.mode]}`}>{modeText(t, g.mode)}</span>}
            {g.n !== undefined && !g.label && !g.mode && <span className="tabular-nums text-muted">{g.n}</span>}
          </div>
        </EdgeLabelRenderer>
      )}
    </g>
  );
}

/** Bottom-right legend: one short line (where the minimap used to be); colour is never the only signal (failing nodes and edges also carry a tooltip). */
function Legend() {
  const { t } = useI18n();
  return (
    <div className="flex shrink-0 justify-end border-t border-border bg-surface px-2 py-1">
      <p data-testid="flow-legend" className="flex items-center gap-3 text-xs text-muted">
        <span className="flex items-center gap-1"><span aria-hidden className="h-2 w-2 rounded-full bg-success" />{t('flows.legend.ok')}</span>
        <span className="flex items-center gap-1"><span aria-hidden className="h-2 w-2 rounded-full bg-danger" />{t('flows.legend.err')}</span>
        <span className="flex items-center gap-1">
          <svg width="16" height="6" aria-hidden><line x1="0" y1="3" x2="16" y2="3" stroke="var(--border-strong)" strokeWidth="1.5" strokeDasharray="3 3" /></svg>
          {t('flows.legend.off')}
        </span>
      </p>
    </div>
  );
}

const nodeTypes = { fl: FlowNodeView };
const edgeTypes = { fe: FlowEdgeView };

export interface FlowGraphProps {
  graph: Graph;
  selectedId?: string | null;
  /** Dim everything not belonging to this flow id (map view). */
  highlightFlow?: string | null;
  pulses?: Record<string, { seq: number; fail: boolean }>;
  fitKey: string;
  /** Dragged positions are kept per layout key (the flow id, or the map) while the screen stays mounted. */
  layoutKey?: string;
  onNodeClick?: (id: string) => void;
  /** Read-only small variant for embedding in detail screens: no controls, page scroll is not captured. */
  compact?: boolean;
}

function usePrefersReduced() {
  const [r, setR] = useState(false);
  useEffect(() => {
    const m = window.matchMedia('(prefers-reduced-motion: reduce)');
    setR(m.matches);
    const h = () => setR(m.matches);
    m.addEventListener('change', h);
    return () => m.removeEventListener('change', h);
  }, []);
  return r;
}

type Pos = { x: number; y: number };

/** Keeps the existing node objects (measured size, dragging flag) and refreshes their content; positions follow the layout unless dragged. */
function reconcile(prev: FlowNode[], graph: Graph, saved: Record<string, Pos> | undefined, fresh: boolean, drag: boolean): FlowNode[] {
  const old = new Map(prev.map((n) => [n.id, n]));
  return graph.nodes.map((g) => {
    const o = fresh ? undefined : old.get(g.id);
    // Existing nodes keep their measured size, but the position follows the layout (the graph grows while data loads) unless the user moved the node.
    if (o) return { ...o, data: { g, v: graph.vertical }, draggable: drag, position: saved?.[g.id] ?? (o.dragging ? o.position : { x: g.x, y: g.y }) };
    return { id: g.id, type: 'fl', position: (fresh ? undefined : saved?.[g.id]) ?? { x: g.x, y: g.y }, width: g.w, height: g.h, draggable: drag, selectable: false, data: { g, v: graph.vertical } } as FlowNode;
  });
}

function Inner({ graph, selectedId, highlightFlow, pulses, fitKey, layoutKey = 'x', onNodeClick, compact }: FlowGraphProps) {
  const { t } = useI18n();
  const rf = useReactFlow();
  const flowLabels = useFlowAriaLabels();
  const reduced = usePrefersReduced();
  const saved = useRef<Record<string, Record<string, Pos>>>({});
  const keyRef = useRef(layoutKey);
  const [moved, setMoved] = useState(false);
  const [nodes, setNodes] = useState<FlowNode[]>(() => reconcile([], graph, undefined, true, !compact));

  // The graph is rebuilt on every counter tick; only a changed layout key (other automation) or a reset re-seeds positions.
  useEffect(() => {
    const keyChanged = keyRef.current !== layoutKey;
    keyRef.current = layoutKey;
    if (keyChanged) setMoved(!!saved.current[layoutKey]);
    setNodes((prev) => reconcile(prev, graph, saved.current[layoutKey], keyChanged, !compact));
  }, [graph, layoutKey, compact]);

  const onNodesChange = useCallback((chs: NodeChange<FlowNode>[]) => {
    setNodes((ns) => applyNodeChanges(chs, ns));
    for (const c of chs) {
      if (c.type === 'position' && c.position) {
        (saved.current[keyRef.current] ??= {})[c.id] = c.position;
        setMoved(true);
      }
    }
  }, []);

  const edges = useMemo<FlowEdge[]>(() => graph.edges.map((g) => ({
    id: g.id, source: g.source, target: g.target, type: 'fe', data: { g, dim: !!highlightFlow && !g.flows.includes(highlightFlow), animate: !reduced },
  })), [graph, highlightFlow, reduced]);
  const ui = useMemo<NodeUi>(() => ({ selectedId, highlight: highlightFlow, pulses: pulses ?? {} }), [selectedId, highlightFlow, pulses]);

  // Fit when the picture changes shape (other flow, step added) and when the canvas is resized (builder grows), after nodes are measured.
  const wrap = useRef<HTMLDivElement>(null);
  const timer = useRef(0);
  const vert = useRef(!!graph.vertical);
  vert.current = !!graph.vertical;
  const refit = () => {
    window.clearTimeout(timer.current);
    timer.current = window.setTimeout(() => {
      if (vert.current && wrap.current) {
        // Top-to-bottom flow: never below 0.8 zoom, centred on the axis, starting at the top; taller flows scroll vertically.
        const b = rf.getNodesBounds(rf.getNodes());
        const cw = wrap.current.clientWidth;
        const z = Math.min(1, Math.max(0.8, (cw - 32) / Math.max(1, b.width)));
        void rf.setViewport({ x: (cw - b.width * z) / 2 - b.x * z, y: 16 - b.y * z, zoom: z }, { duration: 250 });
        return;
      }
      void rf.fitView({ padding: compact ? 0.08 : 0.15, duration: 250, maxZoom: 1 });
    }, 80);
  };
  // eslint-disable-next-line react-hooks/exhaustive-deps
  useEffect(() => { refit(); return () => window.clearTimeout(timer.current); }, [fitKey]);
  useEffect(() => {
    if (!wrap.current) return;
    const ro = new ResizeObserver(refit);
    ro.observe(wrap.current);
    return () => ro.disconnect();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  return (
    <UiCtx.Provider value={ui}>
      <div className="flex h-full w-full flex-col">
      <div ref={wrap} className="health-topology-flow min-h-0 w-full flex-1">
        <ReactFlow
          className="mindmap-flow"
          ariaLabelConfig={flowLabels}
          nodes={nodes}
          edges={edges}
          nodeTypes={nodeTypes}
          edgeTypes={edgeTypes}
          onNodesChange={onNodesChange}
          onNodeClick={onNodeClick ? (_, n) => onNodeClick(n.id) : undefined}
          nodesDraggable={!compact}
          nodesConnectable={false}
          nodesFocusable={false}
          elementsSelectable={false}
          minZoom={0.1}
          maxZoom={1.6}
          zoomOnDoubleClick={false}
          zoomOnScroll={!compact && !graph.vertical}
          panOnScroll={!compact && !!graph.vertical}
          preventScrolling={!compact}
          panOnDrag={!compact}
          proOptions={{ hideAttribution: true }}
        >
          <Background gap={20} size={1} color="var(--border)" />
          {!compact && moved && (
            <Panel position="top-left">
              <button
                type="button"
                onClick={() => { delete saved.current[layoutKey]; setMoved(false); setNodes((p) => reconcile(p, graph, undefined, true, !compact)); refit(); }}
                data-testid="flow-reset-layout"
                className="flex items-center gap-1 rounded-md border border-border bg-surface px-2 py-1 text-xs text-foreground hover:bg-surface-2"
              ><RotateCcw className="h-3.5 w-3.5" />{t('flows.resetLayout')}</button>
            </Panel>
          )}
          {!compact && <Controls showInteractive={false} className="health-topology-controls" />}
        </ReactFlow>
      </div>
      {!compact && <Legend />}
      </div>
    </UiCtx.Provider>
  );
}

export default function FlowGraph(props: FlowGraphProps) {
  return (
    <ReactFlowProvider>
      <Inner {...props} />
    </ReactFlowProvider>
  );
}
