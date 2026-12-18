// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Settings -> Notifications: every outgoing notification connection in one place: mail server (SMTP) and notification language, channels
// (email, syslog, webhook, Slack, Teams, PagerDuty), SIEM forwarding and the email/syslog templates. The delivery queue itself stays on
// Alerts & Notifications.
// Channel and SIEM endpoints are open to administrators and auditors only (the server enforces the same rule); every role that sees the
// tab reads the mail server, language and templates, and only an administrator changes them.
// One toolbar row: the second level is a segmented filter (kept in `?sub=`), the view's own primary action sits on the right.

import React from 'react';
import Link from 'next/link';
import { ArrowRight } from 'lucide-react';
import { useI18n } from '@/i18n';
import InfoHint from '@/components/ui/InfoHint';
import Toolbar from '@/components/ui/Toolbar';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import { useSubTab } from '@/components/shell/SubTabs';
import ChannelsTab from '@/components/assurance/alerts/ChannelsTab';
import MailServerCard from '@/components/assurance/alerts/MailServerCard';
import NotifyLanguageCard from '@/components/assurance/alerts/NotifyLanguageCard';
import NotifyTemplatesCard from '@/components/assurance/alerts/NotifyTemplatesCard';
import SIEMForwardersTab from '@/components/assurance/alerts/SIEMForwardersTab';
import type { NotifyHead } from '@/components/assurance/alerts/notifyHead';


export default function NotificationSettingsView({ isAdmin, channelReader }: { isAdmin: boolean; channelReader: boolean }) {
  const { t } = useI18n();
  const ids = channelReader ? ['mail', 'channels', 'siem', 'templates'] : ['mail', 'templates'];
  const [sub, setSub] = useSubTab(ids, 'mail');
  const head: NotifyHead = (actions, hint) => (
    <Toolbar
      testId="notify-toolbar"
      segmented={
        <SegmentedFilter
          label={t('hubs.settings.notify')}
          value={sub}
          onChange={setSub}
          testId="notify-subtabs"
          options={[
            { id: 'mail', label: t('hubs.settings.notifySub.mail'), testId: 'subtab-mail' },
            { id: 'channels', label: t('assurance.alerts.tabChannels'), hidden: !channelReader, testId: 'subtab-channels' },
            { id: 'siem', label: t('siem.tab'), hidden: !channelReader, testId: 'subtab-siem' },
            { id: 'templates', label: t('assurance.notifyTpl.title'), testId: 'subtab-templates' },
          ]}
        />
      }
      filters={
        hint ? (
          <InfoHint text={`${hint.text} ${t('hubs.settings.notifyIntroShort')}`} guide={hint.guide} testId={hint.testId} />
        ) : (
          <InfoHint text={`${t('hubs.settings.notifyIntroShort')} ${t('hubs.settings.notifyIntro')}`} guide="integrations/notifications/" testId="notify-intro-hint" />
        )
      }
      actions={
        <>
          <Link href="/assurance/alerts?tab=notify" className="inline-flex h-8 items-center gap-1.5 rounded-md border border-border-strong px-3 text-sm font-medium text-foreground hover:bg-surface-2" data-testid="notify-queue-link">
            {t('hubs.settings.notifyQueueLink')} <ArrowRight className="h-3.5 w-3.5" aria-hidden="true" />
          </Link>
          {actions}
        </>
      }
    />
  );
  return (
    <div className="space-y-4" data-testid="settings-notify" data-sub={sub}>
      {sub === 'mail' && (
        <>
          {head()}
          <div className="grid grid-cols-1 xl:grid-cols-[minmax(0,3fr)_minmax(0,2fr)] gap-4 items-start">
            <div data-testid="notify-mail-server" className="min-w-0">
              <MailServerCard canEdit={isAdmin} />
            </div>
            <div data-testid="notify-language" className="min-w-0">
              <NotifyLanguageCard canEdit={isAdmin} />
            </div>
          </div>
        </>
      )}
      {sub === 'channels' && channelReader && (
        <div className="space-y-4" data-testid="notify-channels">
          <ChannelsTab canEdit={isAdmin} head={head} />
        </div>
      )}
      {sub === 'siem' && channelReader && <SIEMForwardersTab canEdit={isAdmin} head={head} />}
      {sub === 'templates' && (
        <div className="space-y-4" data-testid="notify-templates">
          {head()}
          <NotifyTemplatesCard canEdit={isAdmin} />
        </div>
      )}
    </div>
  );
}
