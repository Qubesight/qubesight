// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Do not move focus to the chart on a mouse click (user: clicking DELETE in the Command Distribution chart shows an outer frame
// of some kind). Recharts 3's accessibility layer gives the chart's <svg> tabindex="0" and enables keyboard mode on focus: the first row
// (index 0) is highlighted as if selected, and depending on the browser a focus ring is drawn around the chart. On mouse down the default focus
// behavior is prevented; click, context menu and tooltip work as before. For keyboard (Tab) users the layer stays as is
// (focus ring visible via :focus-visible, arrow keys move between rows). Contract: scripts/chart-focus-outline.test.cjs
import { useEffect } from 'react';

export function isChartPointerTarget(target: EventTarget | null): boolean {
  return typeof Element !== 'undefined' && target instanceof Element && !!target.closest('.recharts-wrapper');
}

export default function ChartMouseFocusGuard() {
  useEffect(() => {
    const onDown = (e: MouseEvent) => {
      if (e.button !== 0 && e.button !== 2) return;
      if (isChartPointerTarget(e.target)) e.preventDefault();
    };
    document.addEventListener('mousedown', onDown, true);
    return () => document.removeEventListener('mousedown', onDown, true);
  }, []);
  return null;
}
