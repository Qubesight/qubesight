// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useCallback, useEffect, useMemo, useRef } from 'react';
import {
  Background, Controls, MiniMap, ReactFlow, ReactFlowProvider, useReactFlow,
  type Edge, type NodeMouseHandler,
} from '@xyflow/react';
import type { MmNode } from './types';
import { layoutTree } from './layout';
import { MindmapNodeView, type MindmapFlowNode } from './MindmapNode';
import { useFlowAriaLabels } from '@/components/ui/flowLabels';

const nodeTypes = { mm: MindmapNodeView };

interface CanvasProps {
  root: MmNode;
  selectedId: string;
  /** When it changes, the view is fitted to the whole tree (new user / new data). */
  fitKey: string;
  /** Brings the given node (and its newly opened subtree) into view; comes with a counter that increases per request. */
  focus: { id: string; seq: number } | null;
  onNodeClick: (id: string) => void;
}

function Inner({ root, selectedId, fitKey, focus, onNodeClick }: CanvasProps) {
  const rf = useReactFlow();
  const flowLabels = useFlowAriaLabels();
  const wrap = useRef<HTMLDivElement>(null);
  const layout = useMemo(() => layoutTree(root), [root]);

  const nodes = useMemo<MindmapFlowNode[]>(() => layout.nodes.map((p) => ({
    id: p.node.id,
    type: 'mm',
    position: { x: p.x, y: p.y },
    data: { node: p.node, selected: p.node.id === selectedId, w: p.w, h: p.h, onActivate: onNodeClick },
    draggable: false,
    selectable: false,
    width: p.w,
    height: p.h,
  })), [layout, selectedId]);

  const edges = useMemo<Edge[]>(() => layout.nodes.filter((p) => p.parentId).map((p) => ({
    id: `${p.parentId}->${p.node.id}`,
    source: p.parentId as string,
    target: p.node.id,
    type: 'default',
    style: { stroke: 'var(--border)', strokeWidth: 1.5 },
  })), [layout]);

  // New user/data: show the whole tree (wait one tick until the nodes are measured).
  useEffect(() => {
    const id = window.setTimeout(() => { void rf.fitView({ padding: 0.15, duration: 250, maxZoom: 1 }); }, 60);
    return () => window.clearTimeout(id);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [fitKey]);

  // Focus: center the node in the left-middle area so its opened children stay on the right.
  useEffect(() => {
    if (!focus) return;
    const p = layout.nodes.find((n) => n.node.id === focus.id);
    if (!p) return;
    const zoom = Math.max(rf.getZoom(), 0.75);
    const width = wrap.current?.clientWidth || 800;
    void rf.setCenter(p.x + p.w / 2 + (0.18 * width) / zoom, p.y + p.h / 2, { zoom, duration: 350 });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [focus?.seq]);

  const click = useCallback<NodeMouseHandler>((_, n) => onNodeClick(n.id), [onNodeClick]);

  return (
    <div ref={wrap} className="h-full w-full" role="tree" aria-label="mindmap">
      <ReactFlow
        className="mindmap-flow"
        ariaLabelConfig={flowLabels}
        nodes={nodes}
        edges={edges}
        nodeTypes={nodeTypes}
        onNodeClick={click}
        nodesDraggable={false}
        nodesConnectable={false}
        nodesFocusable={false}
        elementsSelectable={false}
        minZoom={0.1}
        maxZoom={1.6}
        zoomOnDoubleClick={false}
        onlyRenderVisibleElements={nodes.length > 250}
        proOptions={{ hideAttribution: true }}
      >
        <Background gap={20} size={1} color="var(--border)" />
        <Controls showInteractive={false} />
        <MiniMap
          style={{ width: 180, height: 120 }}
          bgColor="var(--surface)"
          maskColor="color-mix(in srgb, var(--background) 32%, transparent)"
          maskStrokeColor="var(--primary)"
          pannable
          zoomable
          nodeStrokeWidth={2}
          nodeColor="var(--surface-2)"
        />
      </ReactFlow>
    </div>
  );
}

export function MindmapCanvas(props: CanvasProps) {
  return (
    <ReactFlowProvider>
      <Inner {...props} />
    </ReactFlowProvider>
  );
}
