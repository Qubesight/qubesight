// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import type { DashRangeState } from '@/components/dashboards/shared';
import type { InspectSubject } from '@/components/dashboards/InventoryActions';
import DashCardsHost from '@/components/dashboards/DashCardsHost';
import type { DashLayoutState } from '@/components/dashboards/useDashLayout';

// Performance dashboard. As on the access and activity tab, every item (tiles, hourly flow, response-time buckets, day x hour cells,
// slowest queries, activity vocabulary, command distribution) opens a menu on click or right-click: open the matching report with the
// item's filter and the dashboard window (for an hourly bucket, that bucket's window), inspect the person when there is one, extra
// reports, copy. The cards are widgets in OptWidgets.tsx laid out by the user's layout; the filters live in perfDrill.ts so they match
// the dashboard's own summary.
export default function OptimizationDashboard({ range, onInspect, lay }: { range: DashRangeState; onInspect?: (subject: InspectSubject, name: string) => void; lay: DashLayoutState }) {
  return <DashCardsHost lay={lay} mode="xl" range={range} onInspect={onInspect} testId="dash-optimization" />;
}
