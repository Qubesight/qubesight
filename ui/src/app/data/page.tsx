// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import { DatabaseBackup } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useAuth } from '@/lib/auth';
import { WithSuspense, type TabAliases } from '@/components/shell/PageShell';
import { HubShell, useHub } from '@/components/shell/HubShell';
import { lazyTab } from '@/components/shell/lazyTab';
import { useSubTab } from '@/components/shell/SubTabs';
import SegmentedFilter from '@/components/ui/SegmentedFilter';

const BackupTab = lazyTab<{ canAct: boolean }>(() => import('@/components/assurance/continuity/BackupTab'));
const ConfigTab = lazyTab<{ canEdit: boolean }>(() => import('@/components/assurance/continuity/ConfigTab'));
const DRTab = lazyTab<{ onGoTopology: () => void; canEdit: boolean }>(() => import('@/components/assurance/continuity/DRTab'));
const DrillsTab = lazyTab<{ canEdit: boolean }>(() => import('@/components/assurance/continuity/DrillsTab'));
const TopologyTab = lazyTab<{ canEdit: boolean }>(() => import('@/components/assurance/continuity/TopologyTab'));
const LifecycleView = lazyTab(() => import('@/components/settings/LifecycleView'));

// Older links: drills and topology were tabs of their own and are now sections of the DR tab (?sec=); the former
// Settings -> Data lifecycle page is the Retention tab.
const ALIASES: TabAliases = { drills: 'dr?sec=drills', topology: 'dr?sec=topology', lifecycle: 'retention' };

/** Body padding of a hub tab. `fill`: on wide and tall screens (Tailwind `fit:`) the tab fills the remaining height and long lists
 *  scroll inside their own card instead of the page. */
function Pane({ children, fill = false }: { children: React.ReactNode; fill?: boolean }) {
  return <div className={`p-5 space-y-4 w-full min-w-0 ${fill ? 'fit:flex-1 fit:min-h-0 fit:flex fit:flex-col fit:space-y-0 fit:gap-4' : ''}`}>{children}</div>;
}

const DR_SECTIONS = ['readiness', 'drills', 'topology'];

/** DR tab: readiness, drills and topology are sections chosen with a segmented filter (one tab row per page). The section is kept in
 *  the address as ?sec=, so /data?tab=dr&sec=drills opens that section directly. */
function DrPane({ canEdit }: { canEdit: boolean }) {
  const { t } = useI18n();
  const [sec, setSec] = useSubTab(DR_SECTIONS, 'readiness', 'sec');
  return (
    <Pane>
      <SegmentedFilter
        testId="dr-subtabs"
        label={t('assurance.continuity.sectionLabel')}
        value={sec}
        onChange={setSec}
        options={[
          { id: 'readiness', label: t('assurance.continuity.tabReadiness'), testId: 'subtab-readiness' },
          { id: 'drills', label: t('assurance.continuity.tabDrills'), testId: 'subtab-drills' },
          { id: 'topology', label: t('assurance.continuity.tabTopology'), testId: 'subtab-topology' },
        ]}
      />
      <div data-testid={`dr-section-${sec}`}>
        {sec === 'readiness' && <DRTab onGoTopology={() => setSec('topology')} canEdit={canEdit} />}
        {sec === 'drills' && <DrillsTab canEdit={canEdit} />}
        {sec === 'topology' && <TopologyTab canEdit={canEdit} />}
      </div>
    </Pane>
  );
}

// Data and Backup: backup, backup settings, DR (readiness, drills, topology) and retention (data lifecycle).
// Gates live in lib/nav.ts HUB_TABS.data: backup/settings/DR for admin and auditor (the auditor reads only), retention admin only.
function Inner() {
  const { t } = useI18n();
  const { user } = useAuth();
  const isAdmin = user?.role === 'admin';
  const hub = useHub('data', ALIASES);
  return (
    <HubShell icon={DatabaseBackup} title={t('hubs.data.title')} hub={hub}>
      {hub.active === 'backup' && (
        <Pane fill>
          <BackupTab canAct={isAdmin} />
        </Pane>
      )}
      {hub.active === 'config' && (
        <Pane>
          <ConfigTab canEdit={isAdmin} />
        </Pane>
      )}
      {hub.active === 'dr' && <DrPane canEdit={isAdmin} />}
      {hub.active === 'retention' && (
        <Pane>
          <LifecycleView />
        </Pane>
      )}
    </HubShell>
  );
}

export default function DataPage() {
  return (
    <WithSuspense>
      <Inner />
    </WithSuspense>
  );
}
