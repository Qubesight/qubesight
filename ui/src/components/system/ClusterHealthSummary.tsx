// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// System and cluster -> Status: one clickable card with the cluster's health. Details and VIP editing live on the Cluster tab; the data comes
// from the same endpoint (/api/v1/assurance/cluster/status). The caller renders it only for roles and installs that can see the Cluster tab.

import React from 'react';
import { useI18n } from '@/i18n';
import { Card } from '@/components/ui/Card';
import MetaList from '@/components/ui/MetaList';
import StatusBadge from '@/components/ui/StatusBadge';
import Notice from '@/components/ui/Notice';
import { useApi, useLoc, type Loc } from '@/components/assurance/shared';

interface Member { name: string; active: boolean }
interface StatusLite {
  enabled: boolean;
  node?: string;
  keeper: { up: boolean }[];
  postgres: { configured: boolean; members: { role: string }[] };
  redpanda: { brokers: Member[] };
  problems: Loc[];
}

export default function ClusterHealthSummary({ href }: { href: string }) {
  const { t } = useI18n();
  const loc = useLoc();
  const { data } = useApi<StatusLite>('/api/v1/assurance/cluster/status', 30000);
  // Single server (cluster mode off) or an unreadable status: stay silent; the Cluster tab shows the error in detail.
  if (!data || !data.enabled) return null;
  const healthy = data.problems.length === 0;
  const keeperUp = data.keeper.filter((k) => k.up).length;
  const brokersUp = data.redpanda.brokers.filter((b) => b.active).length;
  return (
    <Card href={href} testId="system-cluster-open">
      <div className="flex flex-wrap items-center gap-x-8 gap-y-2 px-4 py-3 pr-10" data-testid="system-cluster-summary">
        <div className="min-w-0">
          <p className="text-xs text-muted">{t('hubs.system.clusterTitle')}</p>
          <StatusBadge
            size="md"
            className="mt-1"
            tone={healthy ? 'ok' : 'danger'}
            label={healthy ? t('hubs.system.clusterHealthy') : t('hubs.system.clusterProblems', { n: data.problems.length })}
          />
        </div>
        <MetaList
          items={[
            { label: t('hubs.system.thisNode'), value: data.node, hidden: !data.node },
            { label: t('assurance.continuity.cluster.keeperStat'), value: `${keeperUp}/${data.keeper.length}`, hidden: data.keeper.length === 0 },
            { label: t('assurance.continuity.cluster.pgStat'), value: data.postgres.members.length, hidden: !data.postgres.configured },
            { label: t('assurance.continuity.cluster.kafkaStat'), value: `${brokersUp}/${data.redpanda.brokers.length}`, hidden: data.redpanda.brokers.length === 0 },
          ]}
        />
      </div>
      {!healthy && (
        <div className="space-y-0.5 border-t border-border px-4 py-2">
          {data.problems.slice(0, 3).map((p, i) => <Notice key={i} tone="danger" size="xs">{loc(p)}</Notice>)}
          {data.problems.length > 3 && <p className="text-xs text-muted">+{data.problems.length - 3}</p>}
        </div>
      )}
    </Card>
  );
}
