// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Chart click target (bar / time bucket) -> menu. Recharts 3 defers the chart's onMouseMove to the next animation frame
// (eventSettings.throttleDelay 'raf'): when the pointer arrives and clicks immediately (automation, touch screens, fast users), the
// "item under the pointer" is not yet known at click time, so only the tooltip appeared and the menu did not open.
//
// Resolution layers (in order):
//  1. The bar's own onMouseDown (Bar/Cell, synchronous; fires before click and right click) gives the exact index.
//  0. For clicks outside a bar (empty band of a short bar, bucket band, line chart), the click's own coordinate is mapped to a band
//     with the inverse of the chart's category-axis scale (ChartPickProbe, recharts' public hooks). This is the same row the tooltip
//     shows and does not depend on pointer movement. Without any mousemove before the click (touch, automation), the notification
//     layer 2 waits for arrives AFTER the click, and recharts' chart onClick reports the hovered index rather than the clicked one,
//     so it cannot be used.
//  2. If there is no locator or the point is outside the band, the index is read from pointer movement; if it is not there yet, wait
//     two frames (recharts' deferred onMouseMove runs in between).
// On right click the browser menu is blocked synchronously (even if our menu opens a frame later).

/** Exposed state: passed to the chart and bar props. */
export type ChartPick = {
  /** For BarChart / ComposedChart: the index under the pointer. */
  chartProps: { onMouseMove: (st: { activeTooltipIndex?: unknown } | null | undefined) => void; onMouseLeave: () => void };
  /** For Bar: the index when the bar is pressed (synchronous). */
  barProps: { onMouseDown: (data: unknown, index: number) => void };
  /** Wrapper's onClick / onContextMenu: cb is called once the index is found (immediately or after two frames at most). */
  resolve: (e: PickEvent, cb: (index: number) => void) => void;
  /** Locator provided by ChartPickProbe: chart coordinate (relative to recharts-wrapper) -> row index. */
  setLocator: (fn: ChartLocator | null) => void;
};

/** Click event: layer 0 is used when clientX/Y and currentTarget (the wrapper) are present. */
type PickEvent = { type: string; preventDefault: () => void; clientX?: number; clientY?: number; currentTarget?: unknown };

/** Chart coordinate -> row index (null outside the band). */
type ChartLocator = (x: number, y: number) => number | null;

type Rect = { left: number; top: number; width: number; height: number };
type El = { getBoundingClientRect: () => Rect; offsetWidth?: number; offsetHeight?: number; querySelector?: (sel: string) => unknown };

type Raf = (cb: () => void) => unknown;

/** A pressed bar's index older than this is ignored (press-drag-release, or a press without a click). */
export const PICK_TTL_MS = 1500;

/**
 * Click position within the chart, computed like recharts' getRelativeCoordinate (top-left of recharts-wrapper, CSS scale corrected).
 * Null when the wrapper has no chart or the event has no coordinates.
 */
export function chartPoint(e: PickEvent): { x: number; y: number } | null {
  const host = e.currentTarget as El | null | undefined;
  if (!host || typeof e.clientX !== 'number' || typeof e.clientY !== 'number') return null;
  const w = (typeof host.querySelector === 'function' ? host.querySelector('.recharts-wrapper') : null) as El | null;
  if (!w || typeof w.getBoundingClientRect !== 'function') return null;
  const r = w.getBoundingClientRect();
  const sx = w.offsetWidth && w.offsetWidth > 0 ? r.width / w.offsetWidth : 1;
  const sy = w.offsetHeight && w.offsetHeight > 0 ? r.height / w.offsetHeight : 1;
  return { x: Math.round((e.clientX - r.left) / sx), y: Math.round((e.clientY - r.top) / sy) };
}

/** recharts' forward scale (useXAxisScale / useYAxisScale): category value -> pixel; start/middle/end of the band on a band scale. */
export type AxisScale = (value: unknown, options?: { position?: 'start' | 'middle' | 'end' }) => number | undefined;

/**
 * Category band: the X axis for horizontal charts (layout 'horizontal', default), the Y axis for vertical ones ('vertical'). Null if
 * the point is outside the plot area's range on that axis (free on the other axis: a click on the row's label or value is that row too).
 * The row is the one whose band MIDDLE is nearest the click (the tooltip's pick; same for point scales in area/line charts).
 * recharts' inverse "snap to data" scale snaps to the band START, so a click in the lower half of a band returned the next row; not used.
 */
export function bandIndex(
  opts: { layout?: string; plot?: { x: number; y: number; width: number; height: number }; scale?: AxisScale; values: readonly unknown[] },
  x: number, y: number,
): number | null {
  const { layout, plot, scale, values } = opts;
  if (!plot || typeof scale !== 'function' || values.length === 0) return null;
  const vertical = layout === 'vertical';
  const p = vertical ? y : x;
  const lo = vertical ? plot.y : plot.x;
  const hi = lo + (vertical ? plot.height : plot.width);
  if (!Number.isFinite(p) || p < lo || p > hi) return null;
  let best = -1;
  let bestD = Infinity;
  values.forEach((c, i) => {
    const m = scale(c, { position: 'middle' });
    if (typeof m !== 'number' || !Number.isFinite(m)) return;
    const d = Math.abs(m - p);
    if (d < bestD) { bestD = d; best = i; }
  });
  return best >= 0 ? best : null;
}

/**
 * Pure core (independent of React; the unit test uses it). raf and now are injected.
 */
export function createChartPick(raf: Raf = (cb) => requestAnimationFrame(cb), now: () => number = () => Date.now()): ChartPick {
  let hover: number | null = null;
  let picked: { i: number; at: number } | null = null;
  let locator: ChartLocator | null = null;
  const valid = (i: unknown): i is number => typeof i === 'number' && Number.isInteger(i) && i >= 0;
  return {
    chartProps: {
      onMouseMove: (st: { activeTooltipIndex?: unknown } | null | undefined) => {
        const i = st?.activeTooltipIndex;
        const n = i == null || i === '' ? NaN : Number(i);
        hover = valid(n) ? n : null;
      },
      onMouseLeave: () => { hover = null; },
    },
    barProps: {
      onMouseDown: (_data: unknown, index: number) => {
        if (valid(index)) picked = { i: index, at: now() };
      },
    },
    resolve: (e, cb) => {
      if (e.type === 'contextmenu') e.preventDefault();
      const p = picked;
      picked = null;
      if (p && now() - p.at <= PICK_TTL_MS) { cb(p.i); return; }
      const at = locator ? chartPoint(e) : null;
      if (at && locator) {
        const i = locator(at.x, at.y);
        if (valid(i)) { cb(i); return; }
      }
      if (hover != null) { cb(hover); return; }
      raf(() => raf(() => { if (hover != null) cb(hover); }));
    },
    setLocator: (fn) => { locator = fn; },
  };
}
