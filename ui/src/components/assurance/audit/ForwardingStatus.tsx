// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import Link from 'next/link';
import { useI18n } from '@/i18n';
import { Card, CardHeader } from '@/components/ui/Card';
import InfoHint from '@/components/ui/InfoHint';
import MetaList from '@/components/ui/MetaList';
import StatusBadge from '@/components/ui/StatusBadge';
import { Skeleton } from '@/components/ui/Skeleton';
import { ErrorBox, fmtNum, fmtTime, useApi } from '../shared';
import type { Channel } from '../alerts/ChannelsTab';

interface ChStats {
  channel_id: string;
  forward?: { enabled: boolean; backlog: number; last_seq: number; head_seq: number; sent_count: number; failed_count: number; last_sent_at: string | null; last_error: string };
}

const CHANNELS_HREF = '/settings?tab=notify&sub=channels';

/**
 * Answers "is there an external copy of the audit records?": channels forwarding the audit stream, forwarded and pending records, last
 * send and errors. Details and settings live on the notification channel cards. The channel endpoints are open to admins and auditors.
 */
export function ForwardingLine() {
  const { t } = useI18n();
  const ch = useApi<{ channels: Channel[] }>('/api/v1/assurance/notifications/channels');
  const st = useApi<{ channels: ChStats[] }>('/api/v1/assurance/notifications/stats', 15000);
  const link = (
    <Link href={CHANNELS_HREF} className="whitespace-nowrap text-xs font-medium text-primary hover:underline">
      {t('assurance.audit.forwardingLink')}
    </Link>
  );
  const body = () => {
    if ((ch.loading && !ch.data) || (st.loading && !st.data)) return <Skeleton className="h-10 w-2/3" />;
    if (ch.error && !ch.data) return <ErrorBox error={ch.error} onRetry={ch.reload} />;
    const fwd = (ch.data?.channels || []).filter((c) => c.audit_forward);
    if (fwd.length === 0) {
      return (
        <div className="flex flex-wrap items-center gap-2" data-testid="audit-forwarding" data-forwarding="0">
          <StatusBadge tone="warn" label={t('assurance.audit.fwdNone')} />
          <InfoHint text={t('assurance.audit.noForwarding')} />
        </div>
      );
    }
    const stats = fwd.map((c) => st.data?.channels?.find((s) => s.channel_id === c.id)?.forward);
    const sent = stats.reduce((n, f) => n + (f?.sent_count || 0), 0);
    const backlog = stats.reduce((n, f) => n + (f?.backlog || 0), 0);
    const last = stats.map((f) => f?.last_sent_at || '').filter(Boolean).sort().pop() || null;
    const failing = stats.filter((f) => f?.last_error).length;
    return (
      <div className="space-y-3" data-testid="audit-forwarding" data-forwarding={fwd.length}>
        {failing > 0 ? <StatusBadge tone="danger" label={t('assurance.audit.externalCopyErr', { n: failing })} /> : <StatusBadge tone="ok" label={t('assurance.audit.fwdOk')} />}
        <MetaList
          items={[
            { label: t('assurance.audit.fwdChannels'), value: fmtNum(fwd.length) },
            { label: t('assurance.audit.fwdSent'), value: fmtNum(sent) },
            { label: t('assurance.audit.fwdPending'), value: fmtNum(backlog) },
            { label: t('assurance.audit.fwdLast'), value: last ? fmtTime(last) : '' },
          ]}
        />
      </div>
    );
  };
  return (
    <Card>
      <CardHeader title={t('assurance.audit.fwdTitle')} actions={link} />
      <div className="p-4">{body()}</div>
    </Card>
  );
}
