// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import { Settings2 } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useAuth } from '@/lib/auth';
import { WithSuspense, type TabAliases } from '@/components/shell/PageShell';
import { HubShell, useHub } from '@/components/shell/HubShell';
import { lazyTab } from '@/components/shell/lazyTab';

const GeneralSettingsView = lazyTab(() => import('@/components/settings/GeneralSettingsView'));
const LicenseView = lazyTab(() => import('@/components/settings/LicenseView'));
const TlsCertificateView = lazyTab(() => import('@/components/settings/TlsCertificateView'));
const NotificationSettingsView = lazyTab<{ isAdmin: boolean; channelReader: boolean }>(() => import('@/components/settings/NotificationSettingsView'));
const AssistantCard = lazyTab<{ canEdit: boolean }>(() => import('@/components/threats/AssistantCard'));

// Old tab ids keep working: patch management and capacity live under System, data lifecycle under Data > Retention.
const SETTINGS_ALIASES: TabAliases = {
  patch: '/system?tab=patch',
  benchmark: '/system?tab=capacity',
  lifecycle: '/data?tab=retention',
  engine: '/settings?tab=assistant',
};

// Settings: display and session, licence, the HTTPS certificate of the web UI, outgoing notifications (mail server, channels, SIEM,
// templates) and the assistant.
function Inner() {
  const { t } = useI18n();
  const { user } = useAuth();
  const role = user?.role || '';
  // Channel and SIEM endpoints are open to administrator and auditor only (the server enforces the same); every role that sees the tab
  // reads the mail server and language cards, only an administrator changes them.
  const channelReader = role === 'admin' || role === 'auditor';
  const hub = useHub('settings', SETTINGS_ALIASES);
  return (
    <HubShell icon={Settings2} title={t('hubs.settings.title')} hub={hub}>
      {hub.active === 'general' && <GeneralSettingsView />}
      {hub.active === 'license' && <LicenseView />}
      {hub.active === 'tls' && <TlsCertificateView />}
      {hub.active === 'notify' && <div className="p-5 w-full min-w-0"><NotificationSettingsView isAdmin={role === 'admin'} channelReader={channelReader} /></div>}
      {hub.active === 'assistant' && <div className="p-5 space-y-4 w-full min-w-0"><AssistantCard canEdit={role === 'admin'} /></div>}
    </HubShell>
  );
}

export default function SettingsPage() {
  return (
    <WithSuspense>
      <Inner />
    </WithSuspense>
  );
}
