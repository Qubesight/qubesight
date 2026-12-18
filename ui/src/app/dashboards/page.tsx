// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import { replaceUrl } from '@/lib/urlState';
import React, { useCallback, useEffect } from 'react';
import { usePathname, useSearchParams } from 'next/navigation';
import { LayoutDashboard } from 'lucide-react';
import CustomizeButton from '@/components/dashboards/CustomizeButton';
import { useDashLayout, type DashLayoutState } from '@/components/dashboards/useDashLayout';
import type { TabId } from '@/components/dashboards/activityLayout';
import { useI18n } from '@/i18n';
import { PageShell, WithSuspense, type TabDef } from '@/components/shell/PageShell';
import { HubBlocked, useHub } from '@/components/shell/HubShell';
import { DashRefresh, DashWindowPicker, useDashRange, type DashRangeState } from '@/components/dashboards/shared';
import { lazyTab } from '@/components/shell/lazyTab';
import LiveFeedBanner from '@/components/health/LiveFeedBanner';
import type { InspectSubject } from '@/components/dashboards/InventoryActions';
import { prefetchHomeSummary } from '@/lib/homePrefetch';

const ActivitySummary = lazyTab<{ tabs: TabDef[]; active: string; onTab: (id: string) => void; onInspect?: (subject: InspectSubject, name: string) => void }>(() => import('@/components/dashboards/ActivitySummary'));
const SecurityDashboard = lazyTab<{ range: DashRangeState; lay: DashLayoutState }>(() => import('@/components/dashboards/SecurityDashboard'));
const OptimizationDashboard = lazyTab<{ range: DashRangeState; onInspect?: (subject: InspectSubject, name: string) => void; lay: DashLayoutState }>(() => import('@/components/dashboards/OptimizationDashboard'));
const AuditDashboard = lazyTab<{ range: DashRangeState; onInspect?: (subject: InspectSubject, name: string) => void; lay: DashLayoutState }>(() => import('@/components/dashboards/AuditDashboard'));
const UserMindmap = lazyTab<{ range: DashRangeState }>(() => import('@/components/dashboards/mindmap/UserMindmap'));
const SlowQueries = lazyTab<{ range: DashRangeState }>(() => import('@/components/dashboards/SlowQueries'));

// Dashboards: security, performance, access and activity dashboards plus the user investigation on one page; the time window is shared by all of them
// (kept when switching tabs). The refresh icon in the header refetches the open tab's data, bypassing the cache.
function Inner() {
  const { t } = useI18n();
  const hub = useHub('dashboards');
  const range = useDashRange('24');
  const blocked = hub.blocked || hub.tabs.length === 0;
  const pathname = usePathname();
  const sp = useSearchParams();
  // Access and Activity -> right-click "Interactive investigate": opens the Interactive Investigation tab with the selected person/database; the time window
  // stays the same because it is shared across the page. Tab and selection live in a single URL change (the tab reads it from the URL once bound).
  const inspect = useCallback((subject: InspectSubject, name: string) => {
    const p = new URLSearchParams(sp.toString());
    p.delete('user');
    p.delete('database');
    p.set(subject === 'db' ? 'database' : 'user', name);
    p.set('tab', 'mindmap');
    replaceUrl(`${pathname}?${p.toString()}`);
  }, [pathname, sp]);
  // The card tabs (Security, Performance, Access and activity) keep a personal card layout; the hook runs for the open card tab only.
  const cardTab: TabId | null = !blocked && (hub.active === 'security' || hub.active === 'optimization' || hub.active === 'audit') ? hub.active : null;
  const lay = useDashLayout(cardTab ?? 'security', cardTab !== null);
  // The Activity summary is a script of its own: its first reads start while that script is still loading.
  const summaryOpen = !blocked && hub.active === 'summary';
  useEffect(() => { if (summaryOpen) prefetchHomeSummary(); }, [summaryOpen]);
  // Activity summary draws the same shell itself (own time picker and refresh in the header).
  if (!blocked && hub.active === 'summary') return <ActivitySummary tabs={hub.tabs} active={hub.active} onTab={hub.setTab} onInspect={inspect} />;
  return (
    <PageShell
      icon={LayoutDashboard}
      title={t('hubs.dashboards.title')}
      info={t('dashShared.pageInfo')}
      guide="using/dashboards/"
      tabs={hub.tabs}
      active={hub.active}
      onTab={hub.setTab}
      fit
      actions={
        blocked ? undefined : (
          <>
            {cardTab && !lay.editing && (
              <CustomizeButton onClick={lay.start} testId="dash-customize" />
            )}
            <DashRefresh range={range} />
            <DashWindowPicker range={range} />
          </>
        )
      }
    >
      {blocked ? (
        <HubBlocked reason={hub.reason} />
      ) : (
        <>
          {/* Banner shown when the live stream is silent, saying the dashboard data comes from the archive (hidden on installs without a live source). */}
          <LiveFeedBanner className="mb-4 fit:mb-0 shrink-0" />
          {hub.active === 'security' && <SecurityDashboard range={range} lay={lay} />}
          {hub.active === 'optimization' && <OptimizationDashboard range={range} onInspect={inspect} lay={lay} />}
          {hub.active === 'audit' && <AuditDashboard range={range} onInspect={inspect} lay={lay} />}
          {hub.active === 'mindmap' && <UserMindmap range={range} />}
          {hub.active === 'slow' && <SlowQueries range={range} />}
        </>
      )}
    </PageShell>
  );
}

export default function DashboardsPage() {
  return (
    <WithSuspense>
      <Inner />
    </WithSuspense>
  );
}
