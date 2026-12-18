// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

import { useEffect, useRef, useState } from 'react';

/** Observes an element's content box (width, height) with ResizeObserver; recomputed when the window/panel size changes. */
export function useBox<T extends HTMLElement = HTMLDivElement>() {
  const ref = useRef<T>(null);
  const [box, setBox] = useState({ w: 0, h: 0 });
  useEffect(() => {
    const el = ref.current;
    if (!el || typeof ResizeObserver === 'undefined') return undefined;
    const read = () => setBox((b) => (b.w === el.clientWidth && b.h === el.clientHeight ? b : { w: el.clientWidth, h: el.clientHeight }));
    read();
    const ro = new ResizeObserver(read);
    ro.observe(el);
    return () => ro.disconnect();
  }, []);
  return [ref, box] as const;
}

/** Number of WHOLE rows that fit the height (no cut-off row); `min` before a measurement arrives. */
export function fitRows(height: number, rowHeight: number, min = 1, max = 50): number {
  if (!height) return min;
  return Math.max(min, Math.min(max, Math.floor(height / rowHeight)));
}
