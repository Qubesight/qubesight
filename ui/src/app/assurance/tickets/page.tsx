// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import { Ticket } from 'lucide-react';
import { useI18n } from '@/i18n';
import { PageShell, WithSuspense } from '@/components/shell/PageShell';
import { HubBlocked } from '@/components/shell/HubShell';
import { useAccess } from '@/components/shell/useAccess';
import { leafDenial, leafVisible, navLeaf } from '@/lib/nav';
import TicketsPage from '@/components/tickets/TicketsPage';

// Assurance -> Tickets: one ticket per person and its reply chain. The gate lives in lib/nav.ts ('assurance-tickets'; Enterprise, ai_tickets).
function Inner() {
  const { t } = useI18n();
  const access = useAccess();
  const leaf = navLeaf('assurance-tickets');
  const open = !!leaf && leafVisible(leaf, access);
  return (
    <PageShell fit icon={Ticket} title={t('personTickets.title')} subtitle={t('personTickets.subtitle')}>
      {!open ? <HubBlocked reason={leaf ? leafDenial(leaf, access) ?? 'capability' : 'capability'} /> : <TicketsPage />}
    </PageShell>
  );
}

export default function TicketsRoute() {
  return (
    <WithSuspense>
      <Inner />
    </WithSuspense>
  );
}
