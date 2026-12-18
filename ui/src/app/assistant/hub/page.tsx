// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import { Waypoints } from 'lucide-react';
import { useI18n } from '@/i18n';
import { PageShell, WithSuspense, useTab, type TabAliases } from '@/components/shell/PageShell';
import { HubBlocked } from '@/components/shell/HubShell';
import { useAccess } from '@/components/shell/useAccess';
import { leafDenial, leafVisible, navLeaf } from '@/lib/nav';
import AIHub from '@/components/assistant/AIHub';
import PauseAll from '@/components/orchestration/PauseAll';
import dynamic from 'next/dynamic';

const FlowsScreen = dynamic(() => import('@/components/orchestration/flows/FlowsScreen'), { ssr: false });

// Old Decisions tab: the proposals live in the Decision Center now (the query, e.g. ?source=, is kept).
// The old Agents / Automations / Runs tabs are Flows now (?agent=, ?rule= are kept; the next.config redirects do the same for external links).
const ALIASES: TabAliases = { decisions: '/decisions', agents: 'flows?view=agents', automations: 'flows', runs: 'flows?runs=1' };

// Assistant -> Orchestration: agents, automations and the agents' runs. The gate is in lib/nav.ts ('ai-hub'; Community, analytics).
function Inner() {
  const { t } = useI18n();
  const access = useAccess();
  const leaf = navLeaf('ai-hub');
  const open = !!leaf && leafVisible(leaf, access);
  // Flows (the real orchestration screen: automations, agents, runs) | Overview. All state is in the URL.
  const tabs = [
    { id: 'flows', label: t('orch.tab.flows') },
    { id: 'overview', label: t('orch.tab.overview') },
  ];
  const [tab, setTab] = useTab(tabs, 'flows', ALIASES);
  const body = tab === 'flows' ? <FlowsScreen /> : <AIHub />;
  return (
    <PageShell icon={Waypoints} title={t('aiHub.title')} subtitle={t('aiHub.subtitle')} tabs={tabs} active={tab} onTab={setTab} actions={open ? <PauseAll /> : undefined} fit>
      {!open ? <HubBlocked reason={leaf ? leafDenial(leaf, access) ?? 'capability' : 'capability'} /> : body}
    </PageShell>
  );
}

export default function AIHubPage() {
  return (
    <WithSuspense>
      <Inner />
    </WithSuspense>
  );
}
