// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import Link from 'next/link';
import { Waypoints } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useAuth } from '@/lib/auth';
import { useCapabilities } from '@/lib/capabilities';
import { READ_ROLES, canonicalRole } from '@/lib/nav';
import { Card } from '@/components/ui/Card';
import StatusBadge from '@/components/ui/StatusBadge';
import { useApi } from './shared';
import { AI_HUB_URL, jobHref, pendingJobs, type AIHubJob, type AIHubOverview } from '@/components/assistant/aiHubShared';

/** Queues with decisions waiting (largest first); empty when the role cannot see them or nothing waits. */
export function useAIPending(): AIHubJob[] {
  const { user } = useAuth();
  const { hasCapability } = useCapabilities();
  const allowed = hasCapability('analytics') && (READ_ROLES as readonly string[]).includes(canonicalRole(user?.role));
  const { data } = useApi<AIHubOverview>(allowed ? AI_HUB_URL : null, 120000);
  if (!allowed || !data || !Array.isArray(data.jobs)) return [];
  return pendingJobs(data.jobs);
}

/**
 * Status chip "AI suggestions" with the total waiting; opens the Decision Center. Renders nothing when nothing waits, so it takes no room.
 * The per-queue links live in the strip's details panel (AIJobList).
 */
export default function HomeAICard({ items }: { items: AIHubJob[] }) {
  const { t } = useI18n();
  if (items.length === 0) return null;
  const total = items.reduce((a, j) => a + (j.pending ?? 0), 0);
  return (
    <span className="inline-flex" data-testid="home-ai-card">
      <Card compact href="/decisions" testId="home-ai-open-decisions" title={t('aiHub.homeOpenHub')}>
        <Waypoints className="h-3.5 w-3.5 text-muted" aria-hidden="true" />
        <span className="text-muted">{t('aiHub.homeTitle')}</span>
        <StatusBadge tone="running" label={t('homeX.status.aiWaiting', { n: total })} />
      </Card>
    </span>
  );
}

/** One link per waiting queue, with its count (details panel of the status strip). */
export function AIJobList({ items }: { items: AIHubJob[] }) {
  const { t } = useI18n();
  return (
    <ul className="divide-y divide-border text-sm" data-testid="home-ai-jobs">
      {items.map((j) => (
        <li key={j.id} className="py-1.5">
          <Link href={jobHref(j)} data-testid={`home-ai-${j.id}`} className="flex items-center justify-between gap-3 text-foreground hover:text-primary">
            <span className="truncate">{t(`aiHub.job_${j.id}`)}</span>
            <StatusBadge tone="running" label={String(j.pending ?? 0)} dot={false} />
          </Link>
        </li>
      ))}
    </ul>
  );
}
