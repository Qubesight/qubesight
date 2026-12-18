// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useEffect, useState } from 'react';
import Link from 'next/link';
import { fetchWithRetry } from '@/lib/api';
import { fmtDateTime } from '@/lib/format';
import { useI18n } from '@/i18n';
import { useAccess } from '@/components/shell/useAccess';
import { Card } from '@/components/ui/Card';
import InfoHint from '@/components/ui/InfoHint';
import StatusBadge from '@/components/ui/StatusBadge';

// Response of /api/v1/analytics/live-feed (server type LiveFeedStatus).
interface LiveFeedStatus {
  configured: boolean;
  silent: boolean;
  last_received?: string;
  silent_minutes: number;
  last_archive_event?: string;
}

/** Warn only when every configured live source (one that sent events in the last 30 days) is silent beyond its own rhythm. */
function liveFeedWarning(st: LiveFeedStatus | null | undefined): boolean {
  return !!st && st.configured && st.silent && !!st.last_received;
}

/** The archive sentence is added only when the newest data on screen comes from the archive rather than the live stream. */
function archiveIsNewer(st: LiveFeedStatus): boolean {
  if (!st.last_archive_event || !st.last_received) return false;
  return new Date(st.last_archive_event).getTime() > new Date(st.last_received).getTime();
}

const POLL_MS = 60_000;

/**
 * Live stream silence warning (Activity Overview and Dashboards). When live sources (Kafka/syslog, Filebeat, Event Hub, Kinesis, live
 * Guardium collector) have been silent longer than expected, it says that the newest data is archive-restored. Hidden on installs that
 * have no live source at all. `inline` draws it as a chip of the Activity Overview status strip.
 */
export default function LiveFeedBanner({ className = '', inline = false }: { className?: string; inline?: boolean }) {
  const { t } = useI18n();
  const access = useAccess();
  const [st, setSt] = useState<LiveFeedStatus | null>(null);

  useEffect(() => {
    let alive = true;
    const load = async () => {
      if (typeof document !== 'undefined' && document.hidden) return;
      try {
        const res = await fetchWithRetry<LiveFeedStatus>('/api/v1/analytics/live-feed', { maxRetries: 1 });
        if (alive && res.ok && res.data) setSt(res.data);
      } catch {
        // The warning is a helper: when it cannot be read it is simply not shown.
      }
    };
    void load();
    const id = setInterval(load, POLL_MS);
    return () => {
      alive = false;
      clearInterval(id);
    };
  }, []);

  if (!st || !liveFeedWarning(st)) return null;

  const m = Math.max(0, st.silent_minutes || 0);
  const dur = m >= 2 * 24 * 60
    ? t('homeX.durDay', { n: Math.floor(m / 1440) })
    : m >= 60
    ? t('homeX.durHour', { n: Math.floor(m / 60) })
    : t('homeX.durMin', { n: m });
  const body = (
    <>
      {t('homeX.liveSilentBody', { t: fmtDateTime(st.last_received), d: dur })}
      {archiveIsNewer(st) && <> {t('homeX.liveSilentArchive')}</>}
    </>
  );
  const canOpen = access.hasCapability('dead_mans_switch');

  if (inline) {
    const chip = (
      <>
        <StatusBadge tone="warn" label={t('homeX.liveSilentTitle')} />
        <span className="tabular-nums text-muted">{dur}</span>
      </>
    );
    return (
      <span role="status" data-testid="live-feed-banner" className={`inline-flex items-center gap-1 ${className}`}>
        {canOpen ? (
          <Card compact href="/sources/health" title={t('homeX.liveSilentLink')}>{chip}</Card>
        ) : (
          <Card className="inline-flex h-8 items-center gap-2 px-3 text-sm">{chip}</Card>
        )}
        <InfoHint text={body} />
      </span>
    );
  }

  // One thin line (no box): warning dot, title, muted explanation and link.
  return (
    <div
      role="status"
      data-testid="live-feed-banner"
      className={`flex flex-wrap items-baseline gap-x-2 gap-y-1 border-b border-border pb-2 text-sm ${className}`}
    >
      <span className="h-1.5 w-1.5 shrink-0 translate-y-[-1px] rounded-full bg-warning" aria-hidden="true" />
      <span className="font-medium text-foreground">{t('homeX.liveSilentTitle')}</span>
      <span className="text-muted">{body}</span>
      {canOpen && (
        <Link href="/sources/health" className="text-primary hover:underline">
          {t('homeX.liveSilentLink')}
        </Link>
      )}
    </div>
  );
}
