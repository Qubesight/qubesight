// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import Link from 'next/link';
import { Plus, ShieldCheck } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useCapabilities } from '@/lib/capabilities';
import { PageShell, WithSuspense, type TabAliases } from '@/components/shell/PageShell';
import { HubShell, useHub } from '@/components/shell/HubShell';
import { useAccess } from '@/components/shell/useAccess';
import { lockKeys } from '@/lib/nav';
import { lazyTab } from '@/components/shell/lazyTab';
import { CapabilityState } from '@/components/CapabilityRouteGuard';

const GuardiumWorkspace = lazyTab(() => import('@/components/guardium/GuardiumWorkspace'));
const LiveIngestView = lazyTab(() => import('@/components/guardium/LiveIngestView'));
const ArchiveView = lazyTab(() => import('@/components/guardium/ArchiveView'));
const PoliciesView = lazyTab(() => import('@/components/guardium/PoliciesView'));
const GroupsView = lazyTab(() => import('@/components/guardium/GroupsView'));
// Guardium-side compliance evidence: the same components as the Assurance identity and continuity screens.
const GuardiumAccountsView = lazyTab(() => import('@/components/assurance/identity/GuardiumIdentityTab'));
const GuardiumBackupsView = lazyTab(() => import('@/components/assurance/continuity/GuardiumTab'));

/** Integrations live under Stream Sources and noise management under Pipeline; old tab links are sent there (next.config.mjs too). */
const GUARDIUM_ALIASES: TabAliases = { integrations: '/stream-sources?tab=guardium', noise: '/pipeline?tab=noise' };

/** Without any Guardium integration (the menu hides Guardium; reached by a direct link) the page points to where one is added. */
function NoIntegration() {
  const { t } = useI18n();
  return (
    <CapabilityState
      embedded
      testId="guardium-no-integration"
      title={t('hubs.guardium.noIntegrationTitle')}
      message={t('hubs.guardium.noIntegrationBody')}
      action={
        <Link href="/stream-sources?tab=guardium" className="inline-flex h-8 items-center gap-1.5 rounded-md bg-primary px-3 text-sm font-medium text-primary-foreground hover:bg-primary-hover">
          <Plus className="h-3.5 w-3.5" aria-hidden="true" />
          {t('hubs.guardium.noIntegrationCta')}
        </Link>
      }
    />
  );
}

// Guardium hub: health, live data, archive import, policies, groups, accounts and backups. Tab bodies use the full width.
function Inner() {
  const { t } = useI18n();
  const hub = useHub('guardium', GUARDIUM_ALIASES);
  const access = useAccess();
  const { capabilities, hasCapability } = useCapabilities();
  const none = !!capabilities && !access.hasGuardiumLive && !access.hasGuardiumArchive;
  // A role block wins: a tab this role cannot use shows the role lock (HubShell), not "no integration".
  // Community has no Guardium management, so it gets the edition lock instead of a dead-end "add an integration" link.
  if (none && !hasCapability('guardium_management') && !(hub.blocked && hub.reason === 'role')) {
    const k = lockKeys('capability', capabilities?.edition === 'community', 'page');
    return (
      <PageShell icon={ShieldCheck} title={t('hubs.guardium.title')}>
        <CapabilityState embedded title={t(k.title)} message={t(k.message)} testId="capability-disabled" />
      </PageShell>
    );
  }
  if (none && !(hub.blocked && hub.reason === 'role')) {
    return (
      <PageShell icon={ShieldCheck} title={t('hubs.guardium.title')}>
        <NoIntegration />
      </PageShell>
    );
  }
  return (
    <HubShell icon={ShieldCheck} title={t('hubs.guardium.title')} subtitle={t('hubs.guardium.sub')} guide="integrations/guardium/" hub={hub}>
      {hub.active === 'health' && <GuardiumWorkspace view="health" />}
      {hub.active === 'live' && <LiveIngestView />}
      {hub.active === 'archive' && <ArchiveView />}
      {hub.active === 'policies' && <PoliciesView />}
      {hub.active === 'groups' && <GroupsView />}
      {hub.active === 'accounts' && (
        <div className="p-4 sm:p-6 w-full min-w-0">
          <GuardiumAccountsView />
        </div>
      )}
      {hub.active === 'backups' && (
        <div className="p-4 sm:p-6 w-full min-w-0">
          <GuardiumBackupsView />
        </div>
      )}
    </HubShell>
  );
}

export default function GuardiumPage() {
  return (
    <WithSuspense>
      <Inner />
    </WithSuspense>
  );
}
