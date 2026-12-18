// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import { Handle, Position, type Node, type NodeProps } from '@xyflow/react';
import { AlertTriangle, ChevronDown, ChevronRight, Database, Globe, LogIn, MoreHorizontal, ShieldAlert, Table2, User } from 'lucide-react';
import { CubeLoader } from '@/components/ui/CubeLoader';
import type { MmNode } from './types';
import { classStyle } from './format';

interface MindmapNodeData extends Record<string, unknown> {
  node: MmNode;
  selected: boolean;
  w: number;
  h: number;
  /** Keyboard (Enter/Space) activation: does the same as a mouse click. */
  onActivate: (id: string) => void;
}

export type MindmapFlowNode = Node<MindmapNodeData, 'mm'>;

const TONE_BAR: Record<MmNode['tone'], string> = {
  default: 'bg-primary',
  ok: 'bg-success',
  warn: 'bg-warning',
  danger: 'bg-danger',
  info: 'bg-info',
  muted: 'bg-surface-2',
};

const BRANCH_ICON: Record<string, React.ElementType> = {
  sessions: LogIn,
  sources: Globe,
  databases: Database,
  violations: ShieldAlert,
};

function Icon({ node }: { node: MmNode }) {
  const cls = 'w-3.5 h-3.5 shrink-0';
  switch (node.kind) {
    case 'user': return <User className="w-5 h-5 shrink-0 text-muted" />;
    case 'branch': {
      const I = BRANCH_ICON[node.id.replace(/^b:/, '')] || LogIn;
      return <I className={`${cls} text-muted`} />;
    }
    case 'source': return <Globe className={`${cls} text-muted`} />;
    case 'database': return <Database className={`${cls} text-muted`} />;
    case 'object': return <Table2 className={`${cls} text-muted`} />;
    case 'violation': return <AlertTriangle className={`${cls} ${node.tone === 'danger' ? 'text-danger' : 'text-warning'}`} />;
    case 'more': return <MoreHorizontal className={`${cls} text-muted`} />;
    default: return null;
  }
}

/** React Flow node: one component for all kinds; size comes from layout.ts. Clicks are handled on the container (onNodeClick). */
export function MindmapNodeView({ data }: NodeProps<MindmapFlowNode>) {
  const { node, selected, w, h, onActivate } = data;
  const isOp = node.kind === 'op';
  const isQuery = node.kind === 'query';
  const stripe = isOp || isQuery ? classStyle(node.opClass).bar : TONE_BAR[node.tone];
  const base = `relative flex items-center gap-2 rounded-md border text-left select-none cursor-pointer transition-colors overflow-hidden ${
    selected ? 'ring-1 ring-primary border-primary' : 'border-border hover:border-border-strong'
  }`;
  const surface =
    node.kind === 'user' ? 'bg-surface-2 px-3' :
    node.kind === 'branch' ? 'bg-surface-2 px-3' :
    node.kind === 'more' ? 'bg-transparent border-dashed px-3 text-muted' :
    'bg-surface px-3';
  return (
    <div
      role="treeitem"
      aria-selected={selected}
      aria-expanded={node.expandable ? node.expanded : undefined}
      aria-label={`${node.label}${node.sub ? ' — ' + node.sub : ''}`}
      title={`${node.label}${node.sub ? '\n' + node.sub : ''}`}
      data-testid={`mm-node-${node.kind}`}
      data-node-id={node.id}
      tabIndex={0}
      onKeyDown={(e) => {
        if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); onActivate(node.id); }
        else if (e.key === 'ArrowRight' && node.expandable && !node.expanded) { e.preventDefault(); onActivate(node.id); }
        else if (e.key === 'ArrowLeft' && node.expandable && node.expanded) { e.preventDefault(); onActivate(node.id); }
      }}
      className={`${base} ${surface} focus:outline-none focus-visible:ring-2 focus-visible:ring-primary`}
      style={{ width: w, height: h }}
    >
      <Handle type="target" position={Position.Left} isConnectable={false} className="!pointer-events-none !h-px !w-px !min-w-0 !min-h-0 !border-0 !bg-transparent !opacity-0" />
      {node.kind !== 'user' && node.kind !== 'branch' && node.kind !== 'more' && <span className={`absolute left-0 top-0 bottom-0 w-0.5 ${stripe}`} aria-hidden />}
      <Icon node={node} />
      <div className="min-w-0 flex-1 leading-tight">
        <p className={`truncate ${node.kind === 'user' ? 'text-sm font-medium text-foreground' : node.kind === 'query' ? 'text-xs font-mono text-foreground' : 'text-xs font-medium text-foreground'}`}>
          {isOp ? (
            <span className={`inline-block px-1.5 rounded border text-xs font-medium ${classStyle(node.opClass).chip}`}>{node.label}</span>
          ) : node.label}
        </p>
        {node.sub && <p className={`truncate text-xs mt-0.5 ${isQuery ? 'font-mono text-muted' : 'text-muted'}`}>{node.sub}</p>}
      </div>
      {node.badge && <span className="shrink-0 text-xs font-medium tabular-nums text-muted">{node.badge}</span>}
      {node.loading ? (
        <CubeLoader className="w-3.5 h-3.5 shrink-0 animate-spin text-primary" />
      ) : node.expandable ? (
        node.expanded ? <ChevronDown className="w-3.5 h-3.5 shrink-0 text-muted" /> : <ChevronRight className="w-3.5 h-3.5 shrink-0 text-muted" />
      ) : null}
      <Handle type="source" position={Position.Right} isConnectable={false} className="!pointer-events-none !h-px !w-px !min-w-0 !min-h-0 !border-0 !bg-transparent !opacity-0" />
    </div>
  );
}
