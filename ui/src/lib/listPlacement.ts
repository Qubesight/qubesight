// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Position of the ComboInput dropdown: a pure function (does not touch the DOM; tested by ui/scripts/combo-placement.test.cjs).
// It opens below the field; if there is no room below and more room above it flips above; the height is clipped to the free space (scrolls inside).

export interface ListPlacement {
  top: number;
  left: number;
  width: number;
  maxHeight: number;
  side: 'top' | 'bottom';
}

const GAP = 4;
const MARGIN = 8;
const LIST_MAX = 280;
const BORDER = 2;

export function computeListPlacement(anchor: { top: number; bottom: number; left: number; width: number }, contentHeight: number, vp: { w: number; h: number }): ListPlacement {
  const want = Math.min(contentHeight + BORDER, LIST_MAX);
  const below = vp.h - MARGIN - (anchor.bottom + GAP);
  const above = anchor.top - GAP - MARGIN;
  const side: 'top' | 'bottom' = below >= want || below >= above ? 'bottom' : 'top';
  const room = side === 'bottom' ? below : above;
  const h = Math.max(Math.min(want, room), Math.min(want, 48));
  const width = Math.min(anchor.width, vp.w - 2 * MARGIN);
  const left = Math.max(MARGIN, Math.min(anchor.left, vp.w - MARGIN - width));
  const top = side === 'bottom' ? anchor.bottom + GAP : anchor.top - GAP - h;
  return { top, left, width, maxHeight: h, side };
}
