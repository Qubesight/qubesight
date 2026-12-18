// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import type { DashRangeState } from '@/components/dashboards/shared';
import type { InspectSubject } from '@/components/dashboards/InventoryActions';
import DashCardsHost from '@/components/dashboards/DashCardsHost';
import type { DashLayoutState } from '@/components/dashboards/useDashLayout';

// Access and activity dashboard. Each list shows what the server sends (10 rows; errors 8), so the page does not grow and lists do not
// scroll; the full list opens paged with "All". A click or right-click on a row opens its menu: inspect (person/database), open the
// section's report with this filter and the dashboard window, copy the name. The cards are widgets in AuditWidgets.tsx laid out by the
// user's layout.
export default function AuditDashboard({ range, onInspect, lay }: { range: DashRangeState; onInspect?: (subject: InspectSubject, name: string) => void; lay: DashLayoutState }) {
  return <DashCardsHost lay={lay} mode="xl" range={range} onInspect={onInspect} testId="dash-audit" />;
}
