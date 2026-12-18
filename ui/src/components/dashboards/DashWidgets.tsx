// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// The widget registry's components: one place that draws any card of any Dashboards tab, and the provider stack that lets every card work on
// whichever tab the user placed it (its dialogs, menus and data come with it; the window is the hosting tab's).

import React from 'react';
import { ActivityWidget } from '@/components/dashboards/ActivityWidgets';
import { ActivityFeed } from '@/components/dashboards/ActivityFeed';
import { widgetDef, type Layout, type TabId } from '@/components/dashboards/activityLayout';
import { WidgetRangeProvider, useWidgetRange, type WidgetRange } from '@/components/dashboards/dashWidgetKit';
import type { DashRangeState } from '@/components/dashboards/shared';
import type { InspectSubject } from '@/components/dashboards/InventoryActions';
import { SecProvider, SecKpiWidget, SecCatsWidget, SecActorsWidget, SecAlertsWidget, SecVolumeWidget } from '@/components/dashboards/SecWidgets';
import {
  OptProvider, OptKpiWidget, OptHourlyWidget, OptRtWidget, OptHeatWidget, OptSlowWidget, OptVocabWidget, OptVerbsWidget,
} from '@/components/dashboards/OptWidgets';
import {
  AuditProvider, AuditKpiWidget, AuditDailyWidget, AuditClassesWidget, AuditSourcesWidget, AuditLoginsWidget, AuditUsersWidget, AuditObjectsWidget,
  AuditClientsWidget, AuditErrorsWidget, AuditDbsWidget,
} from '@/components/dashboards/AuditWidgets';

/** Draws the widget with this id; an unknown id draws nothing (the layout code drops those earlier). */
export function DashWidget({ id }: { id: string }) {
  switch (id) {
    case 'secKpi': return <SecKpiWidget />;
    case 'secCats': return <SecCatsWidget />;
    case 'secActors': return <SecActorsWidget />;
    case 'secAlerts': return <SecAlertsWidget />;
    case 'secVolume': return <SecVolumeWidget />;
    case 'optKpi': return <OptKpiWidget />;
    case 'optHourly': return <OptHourlyWidget />;
    case 'optRt': return <OptRtWidget />;
    case 'optHeat': return <OptHeatWidget />;
    case 'optSlow': return <OptSlowWidget />;
    case 'optVocab': return <OptVocabWidget />;
    case 'optVerbs': return <OptVerbsWidget />;
    case 'auditKpi': return <AuditKpiWidget />;
    case 'auditDaily': return <AuditDailyWidget />;
    case 'auditClasses': return <AuditClassesWidget />;
    case 'auditSources': return <AuditSourcesWidget />;
    case 'auditLogins': return <AuditLoginsWidget />;
    case 'auditUsers': return <AuditUsersWidget />;
    case 'auditObjects': return <AuditObjectsWidget />;
    case 'auditClients': return <AuditClientsWidget />;
    case 'auditErrors': return <AuditErrorsWidget />;
    case 'auditDbs': return <AuditDbsWidget />;
    default: return widgetDef(id)?.tab === 'summary' ? <ActivityWidget id={id} /> : null;
  }
}

/**
 * Everything the cards of any tab need: the hosting tab's window, and each tab's shared dialogs and menus. `tab` is the hosting tab: only its
 * provider reports the pre-aggregation state to the page header (`rollupRange`). The Activity summary cards run on the tab's own figures
 * (`ownsActivity`: the Activity summary tab provides them) or, on another tab, on a feed started only while such a card is shown.
 */
export function DashWidgetsProvider({ tab, range, layout, rollupRange, onInspect, ownsActivity = false, children }: {
  tab: TabId;
  range: WidgetRange;
  layout: Layout;
  rollupRange?: DashRangeState;
  onInspect?: (subject: InspectSubject, name: string) => void;
  ownsActivity?: boolean;
  children: React.ReactNode;
}) {
  const needsFeed = !ownsActivity && layout.items.some((i) => widgetDef(i.id)?.tab === 'summary');
  const inner = (
    <SecProvider rollupRange={tab === 'security' ? rollupRange : undefined}>
      <OptProvider onInspect={onInspect} rollupRange={tab === 'optimization' ? rollupRange : undefined}>
        <AuditProvider onInspect={onInspect} rollupRange={tab === 'audit' ? rollupRange : undefined}>
          {children}
        </AuditProvider>
      </OptProvider>
    </SecProvider>
  );
  return (
    <WidgetRangeProvider value={range}>
      {needsFeed ? <FeedFromRange>{inner}</FeedFromRange> : inner}
    </WidgetRangeProvider>
  );
}

function FeedFromRange({ children }: { children: React.ReactNode }) {
  const { query, nonce } = useWidgetRange();
  return <ActivityFeed query={query} nonce={nonce}>{children}</ActivityFeed>;
}
