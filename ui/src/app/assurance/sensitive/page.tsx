// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useState } from 'react';
import { ShieldAlert } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useAuth } from '@/lib/auth';
import { PageShell, WithSuspense, type TabAliases } from '@/components/assurance/shared';
import { HubBlocked, useHub } from '@/components/shell/HubShell';
import OverviewTab, { type CatalogPreset } from '@/components/assurance/sensitive/OverviewTab';
import CatalogTab from '@/components/assurance/sensitive/CatalogTab';
import RulesTab from '@/components/assurance/sensitive/RulesTab';
import DataSourcesTab from '@/components/assurance/sensitive/DataSourcesTab';
import DiscoveryTab from '@/components/assurance/sensitive/DiscoveryTab';
import FindingsTab from '@/components/assurance/sensitive/FindingsTab';
import AIReviewTab from '@/components/assurance/sensitive/AIReviewTab';
import MaskingTab from '@/components/assurance/sensitive/MaskingTab';

// Old tab ids keep working: ?tab=scan was the connection list (now Data sources), ?tab=log the log discovery (now a method of Discovery).
// ?tab=discovery&sec=scan is redirected inside DiscoveryTab.
const ALIASES: TabAliases = { scan: 'sources', log: 'discovery?sec=log' };

function Inner() {
  const { t } = useI18n();
  const { user } = useAuth();
  const role = user?.role || '';
  const isAdmin = role === 'admin';
  // Tabs and their gates are defined in lib/nav.ts (HUB_TABS.sensitive).
  const hub = useHub('sensitive', ALIASES);
  const tab = hub.active;
  const setTab = hub.setTab;
  const [catalogPreset, setCatalogPreset] = useState<CatalogPreset>({});
  const [findingsSource, setFindingsSource] = useState('');
  return (
    <PageShell fit icon={ShieldAlert} title={t('assurance.sensitive.title')} subtitle={t('assurance.sensitive.subtitle')} subtitleOnce guide="using/assurance/sensitive-data/" tabs={hub.tabs} active={tab} onTab={setTab}>
      {(hub.blocked || hub.tabs.length === 0) && <HubBlocked reason={hub.reason} />}
      {tab === 'overview' && (
        <OverviewTab
          onGoCatalog={(preset) => {
            setCatalogPreset(preset);
            setTab('catalog');
          }}
        />
      )}
      {tab === 'catalog' && (
        <CatalogTab
          key={`${catalogPreset.level || ''}|${catalogPreset.source || ''}`}
          canEdit={isAdmin}
          canReclassify={isAdmin || role === 'analyst'}
          initialLevel={catalogPreset.level}
          initialSource={catalogPreset.source}
        />
      )}
      {tab === 'discovery' && (
        <DiscoveryTab
          canEdit={isAdmin}
          onGoSources={() => setTab('sources')}
          onGoFindings={(src) => {
            setFindingsSource(src);
            setTab('findings');
          }}
        />
      )}
      {tab === 'sources' && <DataSourcesTab canEdit={isAdmin} />}
      {tab === 'findings' && <FindingsTab initialSource={findingsSource} canEdit={isAdmin} />}
      {tab === 'rules' && <RulesTab canEdit={isAdmin} canTest={isAdmin || role === 'analyst'} />}
      {tab === 'ai' && <AIReviewTab canEdit={isAdmin} canAsk={isAdmin || role === 'analyst'} />}
      {tab === 'masking' && <MaskingTab canEdit={isAdmin} />}
    </PageShell>
  );
}

export default function SensitivePage() {
  return (
    <WithSuspense>
      <Inner />
    </WithSuspense>
  );
}
