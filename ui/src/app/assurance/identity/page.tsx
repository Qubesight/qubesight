// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import { Users } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useAuth } from '@/lib/auth';
import { PageShell, WithSuspense, useApi, type TabAliases } from '@/components/assurance/shared';
import { HubBlocked, useHub } from '@/components/shell/HubShell';
import OverviewTab from '@/components/assurance/identity/OverviewTab';
import UsersTab from '@/components/assurance/identity/UsersTab';
import PolicyTab from '@/components/assurance/identity/PolicyTab';
import MfaTab from '@/components/assurance/identity/MfaTab';
import DirectoryTab from '@/components/assurance/identity/DirectoryTab';
import AccountDirectoryTab from '@/components/assurance/identity/AccountDirectoryTab';
import SodTab from '@/components/assurance/identity/SodTab';
import { ActiveSessions } from '@/components/assurance/identity/AccessPanels';
import type { IdentityOverview } from '@/components/assurance/identity/types';

// Ids of tabs that were merged away keep working (old links, the SSO test sign-in return ?tab=sso&probe=...): LDAP and SSO live on
// "Directory and SSO", sessions on Accounts, sign-in evidence on Overview, and Guardium's own accounts on the Guardium hub.
const ALIASES: TabAliases = {
  ldap: 'directory?src=ldap',
  sso: 'directory?src=sso',
  access: 'users',
  guardium: '/guardium?tab=accounts',
};

function Inner() {
  const { t } = useI18n();
  const { user } = useAuth();
  const role = user?.role || '';
  const { data: ov } = useApi<IdentityOverview>('/api/v1/assurance/identity/overview');
  const sodEnforced = !!ov?.sod?.enforced;
  // Account and session management: the access manager always; the administrator only while separation of duties is not enforced.
  const canWrite = role === 'access_manager' || (role === 'admin' && !sodEnforced);
  const isAdmin = role === 'admin';
  // Identity sources (LDAP/SSO): administrator and access manager write. Under enforced separation of duties the server refuses the
  // administrator privileged mappings and provider changes, and the tab shows the reason. Test sign-ins are administrator only.
  const canEditIdentitySource = isAdmin || role === 'access_manager';
  const canToggleSod = role === 'access_manager' || (role === 'admin' && !sodEnforced);
  // Tabs and their gates are in lib/nav.ts HUB_TABS.identity (menu search and the sidebar read the same list).
  const hub = useHub('identity', ALIASES);
  const tab = hub.active;
  return (
    // fit: on wide screens the page does not scroll; every tab fills the remaining height and long lists scroll inside their card.
    <PageShell icon={Users} title={t('assurance.identity.title')} subtitle={t('assurance.identity.subtitle')} subtitleOnce guide="using/assurance/identity/" tabs={hub.tabs} active={tab} onTab={hub.setTab} fit>
      {(hub.blocked || hub.tabs.length === 0) && <HubBlocked reason={hub.reason} />}
      {tab === 'overview' && <OverviewTab onTab={hub.setTab} />}
      {tab === 'users' && (
        <div className="flex flex-col gap-3 fit:flex-1 fit:min-h-0">
          <UsersTab canWrite={canWrite} sodEnforced={sodEnforced} />
          <ActiveSessions canRevoke={canWrite} className="fit:shrink-0 fit:max-h-[40%]" />
        </div>
      )}
      {tab === 'policy' && <PolicyTab canEdit={isAdmin} />}
      {tab === 'mfa' && <MfaTab canEdit={isAdmin} />}
      {tab === 'directory' && <DirectoryTab canEdit={canEditIdentitySource} canTestLogin={isAdmin} />}
      {tab === 'accounts' && <AccountDirectoryTab />}
      {tab === 'sod' && <SodTab canToggle={canToggleSod} />}
    </PageShell>
  );
}

export default function IdentityPage() {
  return (
    <WithSuspense>
      <Inner />
    </WithSuspense>
  );
}
