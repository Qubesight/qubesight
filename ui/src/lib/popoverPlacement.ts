// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Position of the InfoHint popover: a pure function (does not touch the DOM; tested by ui/scripts/infohint-placement.test.cjs).

export type InfoSide = 'auto' | 'top' | 'bottom' | 'start' | 'end';

const GAP = 6;
const MARGIN = 8;

export interface Placement {
  top: number;
  left: number;
  side: 'top' | 'bottom' | 'start' | 'end';
}

/** Popover position: if the preferred side does not fit it flips to the opposite side, then is shifted into the viewport (does not cover the icon). Pure function: testable. */
export function computePlacement(anchor: { top: number; bottom: number; left: number; right: number }, pop: { w: number; h: number }, vp: { w: number; h: number }, pref: InfoSide): Placement {
  const room = {
    bottom: vp.h - MARGIN - (anchor.bottom + GAP),
    top: anchor.top - GAP - MARGIN,
    end: vp.w - MARGIN - (anchor.right + GAP),
    start: anchor.left - GAP - MARGIN,
  };
  const need = { bottom: pop.h, top: pop.h, end: pop.w, start: pop.w };
  const opposite = { top: 'bottom', bottom: 'top', start: 'end', end: 'start' } as const;
  let side: Placement['side'] = pref === 'auto' ? 'bottom' : pref;
  if (room[side] < need[side] && room[opposite[side]] >= need[opposite[side]]) side = opposite[side];
  else if (room[side] < need[side]) {
    // If neither side fits, the vertical side with the most room is chosen (the icon stays uncovered even in a narrow/short window).
    const best = (['bottom', 'top', 'end', 'start'] as const).reduce((a, b) => (room[b] - need[b] > room[a] - need[a] ? b : a), side);
    side = best;
  }
  const clamp = (v: number, min: number, max: number) => Math.max(min, Math.min(v, Math.max(min, max)));
  let top: number;
  let left: number;
  if (side === 'top' || side === 'bottom') {
    top = side === 'bottom' ? anchor.bottom + GAP : anchor.top - GAP - pop.h;
    left = clamp((anchor.left + anchor.right) / 2 - pop.w / 2, MARGIN, vp.w - MARGIN - pop.w);
  } else {
    left = side === 'end' ? anchor.right + GAP : anchor.left - GAP - pop.w;
    top = clamp((anchor.top + anchor.bottom) / 2 - pop.h / 2, MARGIN, vp.h - MARGIN - pop.h);
  }
  return { top, left, side };
}
