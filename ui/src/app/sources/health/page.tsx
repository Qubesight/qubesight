// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import { Radar } from 'lucide-react';
import { useI18n } from '@/i18n';
import { PageShell, WithSuspense } from '@/components/shell/PageShell';
import { HubBlocked } from '@/components/shell/HubShell';
import { useAccess } from '@/components/shell/useAccess';
import { leafDenial, leafVisible, navLeaf } from '@/lib/nav';
import SourcesTab from '@/components/assurance/sources/SourcesTab';
import GuardiumHealthSummary from '@/components/assurance/sources/GuardiumHealthSummary';

// Source Health: are the log sources still delivering audit records (last record and expected silence per source). With a live Guardium
// integration a one-line Guardium summary sits on top (details in Guardium -> Health). Platform component health is in System & Cluster.
// The gate is the menu leaf's (capability dead_mans_switch + reader roles; lib/nav.ts).
function Inner() {
  const { t } = useI18n();
  const access = useAccess();
  const leaf = navLeaf('sources-health');
  const open = !!leaf && leafVisible(leaf, access);
  const showGuardium = access.hasGuardiumLive && access.hasCapability('ingest_guardium_live');
  return (
    <PageShell icon={Radar} title={t('assurance.sources.pageTitle')} subtitle={t('assurance.sources.pageSubtitle')}>
      {!open ? (
        <HubBlocked reason={leaf ? leafDenial(leaf, access) ?? 'capability' : 'capability'} />
      ) : (
        <>
          {showGuardium && <GuardiumHealthSummary />}
          <SourcesTab />
        </>
      )}
    </PageShell>
  );
}

export default function SourceHealthPage() {
  return (
    <WithSuspense>
      <Inner />
    </WithSuspense>
  );
}
