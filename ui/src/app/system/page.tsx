// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import { Server } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useAuth } from '@/lib/auth';
import { WithSuspense, type TabAliases } from '@/components/shell/PageShell';
import { HubShell, useHub } from '@/components/shell/HubShell';
import { useAccess } from '@/components/shell/useAccess';
import { lazyTab } from '@/components/shell/lazyTab';
import { hubTabVisible } from '@/lib/nav';

const PlatformTab = lazyTab(() => import('@/components/assurance/sources/PlatformTab'));
const ClusterHealthSummary = lazyTab<{ href: string }>(() => import('@/components/system/ClusterHealthSummary'));
const ClusterTab = lazyTab<{ canEdit: boolean }>(() => import('@/components/assurance/continuity/ClusterTab'));
const ClusterMap = lazyTab<{ canEdit: boolean; fallback?: React.ReactNode; fill?: boolean }>(() => import('@/components/assurance/continuity/ClusterMap'));
const PlatformTopologyCard = lazyTab<{ className?: string }>(() => import('@/components/pipeline/OperationsView').then((m) => ({ default: m.PlatformTopologyCard })));
const ServiceLogsCard = lazyTab<{ className?: string }>(() => import('@/components/pipeline/OperationsView').then((m) => ({ default: m.ServiceLogsCard })));
const PatchManagementView = lazyTab(() => import('@/components/settings/PatchManagementView'));
const BenchmarkView = lazyTab(() => import('@/components/settings/BenchmarkView'));
const AiJobsView = lazyTab(() => import('@/components/system/AiJobsView'));

// Older tab ids: bookmarks from Settings and the former Assurance pages are redirected here by next.config.mjs; these are in-page aliases.
const ALIASES: TabAliases = { platform: 'status', topology: 'map', benchmark: 'capacity' };

/** Tab body padding. `fill`: on wide and tall screens (Tailwind `fit:`) the tab fills the remaining height and the page does not scroll. */
function Pane({ children, fill = false }: { children: React.ReactNode; fill?: boolean }) {
  return <div className={`p-5 space-y-4 w-full min-w-0 ${fill ? 'fit:flex-1 fit:min-h-0 fit:flex fit:flex-col fit:space-y-0 fit:gap-4' : ''}`}>{children}</div>;
}

// System and cluster: component status (+ cluster summary), HA cluster (the only place to edit the virtual IP), cluster map and component
// topology, live service logs, signed updates and capacity measurement. Tab gates live in lib/nav.ts HUB_TABS.system.
function Inner() {
  const { t } = useI18n();
  const { user } = useAuth();
  const access = useAccess();
  const isAdmin = user?.role === 'admin';
  const hub = useHub('system', ALIASES);
  // The cluster map and the cluster summary on Status use the Cluster tab's gate (disaster recovery + HA cluster, admin/auditor).
  const clusterOk = hubTabVisible('system', 'cluster', access);
  return (
    <HubShell icon={Server} title={t('hubs.system.title')} hub={hub}>
      {hub.active === 'status' && (
        <Pane>
          {clusterOk && <ClusterHealthSummary href="/system?tab=cluster" />}
          <PlatformTab />
        </Pane>
      )}
      {hub.active === 'cluster' && (
        <Pane>
          <ClusterTab canEdit={isAdmin} />
        </Pane>
      )}
      {hub.active === 'map' && (
        <Pane fill>
          {/* With a cluster the live map shows every server and port; on a single server (no cluster definition) the local topology card. */}
          <div className="flex flex-col fit:flex-1 fit:min-h-0" data-testid="system-map-layout">
            {clusterOk ? <ClusterMap canEdit={isAdmin} fill fallback={<PlatformTopologyCard className="min-h-[420px]" />} /> : <PlatformTopologyCard className="min-h-[420px]" />}
          </div>
        </Pane>
      )}
      {hub.active === 'logs' && (
        <Pane fill>
          <ServiceLogsCard className="h-[calc(100vh-190px)] min-h-[420px] fit:h-auto fit:flex-1 fit:min-h-0" />
        </Pane>
      )}
      {hub.active === 'aijobs' && (
        <Pane fill>
          <AiJobsView />
        </Pane>
      )}
      {hub.active === 'patch' && <PatchManagementView />}
      {hub.active === 'capacity' && <BenchmarkView />}
    </HubShell>
  );
}

export default function SystemPage() {
  return (
    <WithSuspense>
      <Inner />
    </WithSuspense>
  );
}
