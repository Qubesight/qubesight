// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import { useSearchParams } from 'next/navigation';
import { GitCompareArrows } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useAuth } from '@/lib/auth';
import { PageShell, WithSuspense, useTab, type TabDef } from '@/components/shell/PageShell';
import { HubBlocked } from '@/components/shell/HubShell';
import { useAccess } from '@/components/shell/useAccess';
import { READ_ROLES, canonicalRole, leafDenial, leafVisible, navLeaf } from '@/lib/nav';
import ChangeReconciliation, { type ChangesView } from '@/components/assurance/changes/ChangeReconciliation';

// Assurance Center -> Change reconciliation. Gate: the change_reconciliation capability and every role except the account manager
// (lib/nav.ts). Links of the form /reports?tab=changes (alert e-mails included) are redirected here with ?status= and ?user= kept.
function Inner() {
  const { t } = useI18n();
  const { user } = useAuth();
  const access = useAccess();
  const params = useSearchParams();
  const leaf = navLeaf('assurance-changes');
  const open = !!leaf && leafVisible(leaf, access);
  const role = canonicalRole(user?.role);
  const isAdmin = role === 'admin';
  // Readers decide on changes, except the auditor, who only reads.
  const canDecide = (READ_ROLES as readonly string[]).includes(role) && role !== 'auditor';
  const tabs: TabDef[] = [
    { id: 'changes', label: t('changes.view.changes') },
    { id: 'tickets', label: t('changes.view.tickets') },
    { id: 'sources', label: t('changes.view.sources'), hidden: !isAdmin },
    { id: 'settings', label: t('changes.view.settings'), hidden: !isAdmin },
  ];
  const [tab, setTab] = useTab(tabs, 'changes');
  return (
    <PageShell
      icon={GitCompareArrows}
      title={t('assurance.nav.changes')}
      subtitle={t('changes.pageSubtitle')}
      info={t('changes.pageInfo')}
      guide="using/assurance/change-reconciliation/"
      tabs={open ? tabs : undefined}
      active={tab}
      onTab={setTab}
    >
      {!open ? (
        <HubBlocked reason={leaf ? leafDenial(leaf, access) ?? 'capability' : 'capability'} />
      ) : (
        <ChangeReconciliation
          view={tab as ChangesView}
          onView={setTab}
          isAdmin={isAdmin}
          canDecide={canDecide}
          initialStatus={params?.get('status') || ''}
          initialUser={params?.get('user') || ''}
        />
      )}
    </PageShell>
  );
}

export default function ChangesPage() {
  return (
    <WithSuspense>
      <Inner />
    </WithSuspense>
  );
}
