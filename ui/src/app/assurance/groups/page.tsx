// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useState } from 'react';
import { useI18n } from '@/i18n';
import { useAuth } from '@/lib/auth';
import { useCapabilities } from '@/lib/capabilities';
import { HubBlocked } from '@/components/shell/HubShell';
import { PageShell, WithSuspense } from '@/components/assurance/shared';
import GroupsView, { AllHistory, GroupsIcon } from '@/components/assurance/groups/GroupsView';
import CommandGroupsView from '@/components/assurance/groups/CommandGroupsView';
import GeneralGroupsView from '@/components/guardium/GroupsView';
import { useSearchParams } from 'next/navigation';
import { replaceUrl } from '@/lib/urlState';

const TABS = ['groups', 'commands', 'general', 'history'] as const;

// Groups: sensitive-data groups (built-in level/class/regulation groups and custom ones) with members and history, command groups (the
// real members of the DML/DDL/DCL... classes reports use) and user/server/other groups (the same store and editor as Guardium > Groups).
// The selected tab is in the address (?tab=). Read: admin, analyst, DBA, auditor; write: admin; reviewing new members: admin and auditor.
function Inner() {
  const { t } = useI18n();
  const { user } = useAuth();
  const role = user?.role || '';
  const { capabilities, hasCapability } = useCapabilities();
  const initial = useSearchParams().get('tab') || 'groups';
  const [tab, setTab] = useState<string>((TABS as readonly string[]).includes(initial) ? initial : 'groups');
  const tabs = [
    { id: 'groups', label: t('assurance.groups.tabGroups') },
    { id: 'commands', label: t('assurance.groups.tabCommands') },
    { id: 'general', label: t('assurance.groups.tabGeneral') },
    { id: 'history', label: t('assurance.groups.tabHistory') },
  ];
  // The general tab's own explanation joins the page hint while that tab is open, so the tab needs no intro line.
  const info = tab === 'general' ? `${t('assurance.groups.subtitleHint')} ${t('assurance.groups.generalHint')}` : t('assurance.groups.subtitleHint');
  return (
    <PageShell
      fit
      icon={GroupsIcon}
      title={t('assurance.groups.title')}
      subtitle={t('assurance.groups.subtitle')}
      info={info}
      guide="using/assurance/groups/"
      tabs={tabs}
      active={tab}
      onTab={(x) => { setTab(x); replaceUrl(x === 'groups' ? '/assurance/groups' : `/assurance/groups?tab=${x}`); }}
    >
      {tab === 'groups' && <GroupsView canEdit={role === 'admin'} canReview={role === 'admin'} />}
      {tab === 'commands' && <CommandGroupsView canEdit={role === 'admin'} />}
      {tab === 'general' && (
        <div className="flex min-h-0 flex-1 flex-col gap-2" data-testid="general-groups">
          {capabilities && !hasCapability('guardium_management') ? <HubBlocked reason="capability" /> : <GeneralGroupsView />}
        </div>
      )}
      {tab === 'history' && <AllHistory />}
    </PageShell>
  );
}

export default function GroupsPage() {
  return (
    <WithSuspense>
      <Inner />
    </WithSuspense>
  );
}
