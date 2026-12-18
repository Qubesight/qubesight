// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import { Radio } from 'lucide-react';
import { useI18n } from '@/i18n';
import { WithSuspense } from '@/components/shell/PageShell';
import { HubShell, useHub } from '@/components/shell/HubShell';
import { lazyTab } from '@/components/shell/lazyTab';

const GuardiumWorkspace = lazyTab(() => import('@/components/guardium/GuardiumWorkspace'));
const EventHubView = lazyTab(() => import('@/components/streams/EventHubView'));
const KinesisView = lazyTab(() => import('@/components/streams/KinesisView'));
const CloudWatchLogsView = lazyTab(() => import('@/components/streams/CloudWatchLogsView'));
const FilebeatView = lazyTab(() => import('@/components/streams/FilebeatView'));
const IngestAllowlistView = lazyTab(() => import('@/components/pipeline/IngestAllowlistView'));
const SlowLogsView = lazyTab(() => import('@/components/streams/SlowLogsView'));

// Stream Sources: the connection settings of every ingest path on one page - Guardium integrations (live CMs and archive environments),
// Azure Event Hub, AWS Kinesis, AWS CloudWatch Logs (direct), Filebeat, the source IP allowlist of the log intake endpoints and slow-operation logs.
function Inner() {
  const { t } = useI18n();
  const hub = useHub('streams');
  return (
    <HubShell icon={Radio} title={t('hubs.streams.title')} info={t('hubs.streams.info')} hub={hub}>
      {hub.active === 'guardium' && <GuardiumWorkspace view="integrations" />}
      {hub.active === 'eventhub' && <EventHubView />}
      {hub.active === 'kinesis' && <KinesisView />}
      {hub.active === 'cloudwatch' && <CloudWatchLogsView />}
      {hub.active === 'filebeat' && <FilebeatView />}
      {hub.active === 'slowlogs' && <SlowLogsView />}
      {hub.active === 'access' && (
        <div className="p-4 sm:p-6 w-full min-w-0">
          <IngestAllowlistView />
        </div>
      )}
    </HubShell>
  );
}

export default function StreamSourcesPage() {
  return (
    <WithSuspense>
      <Inner />
    </WithSuspense>
  );
}
