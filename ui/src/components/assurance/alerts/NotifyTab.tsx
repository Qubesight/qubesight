// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Alerts & Notifications -> Delivery queue: pending, sent and failed alert deliveries. Connection settings (mail server, syslog/webhook/Slack
// channels, notification language) live in Settings -> Notifications; this tab links there. The queue endpoint is open to administrators
// and auditors only (the server enforces the same), so other roles get an empty state with the settings link.

import React from 'react';
import { Send } from 'lucide-react';
import { useI18n } from '@/i18n';
import EmptyState from '@/components/ui/EmptyState';
import { BtnLink } from '../shared';
import OutboxTab from './OutboxTab';

export default function NotifyTab({ isAdmin, channelReader }: { isAdmin: boolean; channelReader: boolean }) {
  const { t } = useI18n();
  const settingsLink = (
    <BtnLink href="/settings?tab=notify" testId="notify-settings-link">
      {t('assurance.alerts.notifySettingsLink')}
    </BtnLink>
  );
  if (!channelReader) {
    return <EmptyState icon={Send} title={t('assurance.alerts.outboxTitle')} description={t('assurance.alerts.notifySettingsMoved')} action={settingsLink} />;
  }
  return (
    <div className="contents" data-testid="notify-outbox">
      <OutboxTab canRetry={isAdmin} settingsLink={settingsLink} />
    </div>
  );
}
