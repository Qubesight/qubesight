// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import { Fingerprint } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useAuth } from '@/lib/auth';
import { PageShell, WithSuspense, type TabAliases } from '@/components/assurance/shared';
import { HubBlocked, useHub } from '@/components/shell/HubShell';
import EventsTab from '@/components/assurance/audit/EventsTab';
import { ChainVerifyPanel } from '@/components/assurance/audit/ChainVerify';
import { ForwardingLine } from '@/components/assurance/audit/ForwardingStatus';
import ArchiveTab from '@/components/assurance/archive/ArchiveTab';
import ComplianceTab from '@/components/assurance/audit/ComplianceTab';

// Audit & Integrity: the self-audit records (events; chain verification, external copy and public key in the same tab), the immutability
// proof of collected logs (locked cold store: state, violations, blocks) and the compliance report. The `chain` and `forwarding` tab names
// in older links lead to Events -> Chain verification.
const ALIASES: TabAliases = { chain: 'events?sub=integrity', forwarding: 'events?sub=integrity' };

function Inner() {
  const { t } = useI18n();
  const { user } = useAuth();
  const role = user?.role || '';
  // An access manager sees account and identity events only; summary, verification, integrity and export are for admins and auditors.
  const reader = role === 'admin' || role === 'auditor';
  // Tabs and their gates are in lib/nav.ts HUB_TABS.audit (the immutable archive is for admins and auditors only).
  const hub = useHub('audit', ALIASES);
  const tab = hub.active;
  return (
    <PageShell fit icon={Fingerprint} title={t('assurance.audit.title')} subtitle={t('assurance.audit.subtitle')} subtitleOnce guide="using/assurance/audit-integrity/" tabs={hub.tabs} active={tab} onTab={hub.setTab}>
      {(hub.blocked || hub.tabs.length === 0) && <HubBlocked reason={hub.reason} />}
      {tab === 'events' && (
        <EventsTab
          showSummary={reader}
          canExport={reader}
          integrity={
            reader ? (
              <ChainVerifyPanel>
                <ForwardingLine />
              </ChainVerifyPanel>
            ) : undefined
          }
        />
      )}
      {tab === 'archive' && <ArchiveTab canVerify={role === 'admin'} isAdmin={role === 'admin'} />}
      {tab === 'compliance' && <ComplianceTab />}
    </PageShell>
  );
}

export default function AuditPage() {
  return (
    <WithSuspense>
      <Inner />
    </WithSuspense>
  );
}
