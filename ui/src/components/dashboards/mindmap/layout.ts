// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Mindmap tree layout: root on the left, branches open to the right. Only children of expanded nodes are placed; leaves are
// stacked in order and each parent is centered on its children. Pure function: no React or DOM, so it is easy to test.

import type { MmKind, MmNode, PlacedNode, TreeLayout } from './types';

export const GAP_X = 64;
const GAP_Y = 12;

const SIZE: Record<MmKind, { w: number; h: number }> = {
  user: { w: 230, h: 64 },
  branch: { w: 232, h: 40 },
  session: { w: 300, h: 58 },
  op: { w: 190, h: 38 },
  query: { w: 360, h: 38 },
  source: { w: 270, h: 50 },
  database: { w: 230, h: 42 },
  object: { w: 220, h: 34 },
  violation: { w: 300, h: 46 },
  more: { w: 190, h: 34 },
};

function nodeSize(kind: MmKind): { w: number; h: number } {
  return SIZE[kind];
}

/** Lays out the tree; returned nodes are ordered top to bottom, root to leaves. */
export function layoutTree(root: MmNode): TreeLayout {
  const placed: PlacedNode[] = [];
  let cursor = 0;
  let maxX = 0;

  // Children are placed first (leaves via the cursor), then the parent is centered on them.
  const place = (node: MmNode, depth: number, x: number, parentId: string | null): { y: number; h: number } => {
    const { w, h } = nodeSize(node.kind);
    maxX = Math.max(maxX, x + w);
    const idx = placed.length;
    placed.push({ node, x, y: 0, w, h, depth, parentId });
    const kids = node.expanded ? node.children : [];
    if (kids.length === 0) {
      placed[idx].y = cursor;
      cursor += h + GAP_Y;
      return { y: placed[idx].y, h };
    }
    const childX = x + w + GAP_X;
    const first = place(kids[0], depth + 1, childX, node.id);
    let last = first;
    for (let i = 1; i < kids.length; i++) last = place(kids[i], depth + 1, childX, node.id);
    const mid = (first.y + (last.y + last.h)) / 2;
    placed[idx].y = mid - h / 2;
    return { y: placed[idx].y, h };
  };
  place(root, 0, 0, null);

  // A parent taller than its child block (single leaf) can go negative; shift so the top is 0.
  let minY = Infinity;
  let maxY = -Infinity;
  for (const p of placed) {
    minY = Math.min(minY, p.y);
    maxY = Math.max(maxY, p.y + p.h);
  }
  if (!isFinite(minY)) return { nodes: [], width: 0, height: 0 };
  for (const p of placed) p.y -= minY;
  return { nodes: placed, width: maxX, height: maxY - minY };
}
