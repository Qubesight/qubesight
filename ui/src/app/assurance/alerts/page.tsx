// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import { BellRing } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useAuth } from '@/lib/auth';
import { PageShell, WithSuspense, type TabAliases } from '@/components/assurance/shared';
import { HubBlocked, useHub } from '@/components/shell/HubShell';
import AlertsTab from '@/components/assurance/alerts/AlertsTab';
import RulesTab from '@/components/assurance/alerts/RulesTab';
import ReportAlertsTab from '@/components/assurance/alerts/ReportAlertsTab';
import CoverageTab from '@/components/assurance/alerts/CoverageTab';
import NotifyTab from '@/components/assurance/alerts/NotifyTab';

// Channels moved to Settings -> Notifications; the delivery queue is the "notify" tab. Old tab ids still land there.
const ALIASES: TabAliases = { channels: 'notify', outbox: 'notify' };

function Inner() {
  const { t } = useI18n();
  const { user } = useAuth();
  const role = user?.role || '';
  const isAdmin = role === 'admin';
  const canAct = role === 'admin' || role === 'analyst' || role === 'dba';
  // Channel and delivery-queue endpoints are open to administrators and auditors only (the server enforces the same). The tab stays
  // visible to every reader role, which gets a link to Settings -> Notifications instead of the queue.
  const channelReader = role === 'admin' || role === 'auditor';
  // Back-test is open to administrators and analysts (the server enforces the same); other roles do not see the action.
  const canBacktest = role === 'admin' || role === 'analyst';
  // Tabs and their gates are defined in lib/nav.ts (HUB_TABS.alerts).
  const hub = useHub('alerts', ALIASES);
  const tab = hub.active;
  return (
    <PageShell icon={BellRing} title={t('assurance.alerts.title')} subtitle={t('assurance.alerts.subtitle')} subtitleOnce fit guide="using/assurance/alerts/" tabs={hub.tabs} active={tab} onTab={hub.setTab}>
      {(hub.blocked || hub.tabs.length === 0) && <HubBlocked reason={hub.reason} />}
      {tab === 'alerts' && <AlertsTab canAct={canAct} />}
      {tab === 'rules' && <RulesTab canEdit={isAdmin} canTest={isAdmin} canBacktest={canBacktest} />}
      {tab === 'report-alerts' && <ReportAlertsTab canEdit={isAdmin} canTry={canAct} />}
      {tab === 'coverage' && <CoverageTab />}
      {tab === 'notify' && <NotifyTab isAdmin={isAdmin} channelReader={channelReader} />}
    </PageShell>
  );
}

export default function AlertsPage() {
  return (
    <WithSuspense>
      <Inner />
    </WithSuspense>
  );
}
