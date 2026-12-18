// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useState } from 'react';
import { ChevronDown } from 'lucide-react';
import { useI18n } from '@/i18n';
import Button from '@/components/ui/Button';
import { AssuranceSegment, AttentionList, useAssuranceCard } from './HomeSummary';
import HomeAICard, { AIJobList, useAIPending } from './HomeAICard';
import SourceStatusChip from '@/components/health/SourceStatusChip';
import LiveFeedBanner from '@/components/health/LiveFeedBanner';

/**
 * Status strip of the Activity Overview: one chip per subject (live stream silence, Assurance Center, AI suggestions, log sources), each
 * opening its own page; facts are badges, not a dotted sentence. A chip whose subject is not readable by the role is not drawn. The
 * details button opens the items that need attention and the waiting AI queues (closed by default).
 */
export default function HomeStatusLine() {
  const { t } = useI18n();
  const card = useAssuranceCard();
  const jobs = useAIPending();
  const [open, setOpen] = useState(false);
  const attention = card?.attention ?? [];
  const hasDetails = attention.length > 0 || jobs.length > 0;
  return (
    <div data-testid="home-status-line" className="min-w-0">
      <div className="flex min-w-0 flex-wrap items-center gap-2">
        <LiveFeedBanner inline />
        {card && <AssuranceSegment card={card} />}
        <HomeAICard items={jobs} />
        <SourceStatusChip />
        {hasDetails && (
          <Button
            variant="ghost"
            size="icon-sm"
            className="shrink-0"
            icon={<ChevronDown className={`h-4 w-4 ${open ? 'rotate-180' : ''}`} aria-hidden="true" />}
            onClick={() => setOpen((v) => !v)}
            aria-expanded={open}
            aria-label={open ? t('homeX.status.hideDetails') : t('homeX.status.showDetails')}
            title={open ? t('homeX.status.hideDetails') : t('homeX.status.showDetails')}
            data-testid="home-attention-toggle"
          />
        )}
      </div>
      {open && hasDetails && (
        <div className="mt-2 grid gap-x-6 gap-y-2 rounded-lg border border-border bg-surface px-4 py-2 md:grid-cols-2" data-testid="home-status-details">
          {attention.length > 0 && card && (
            <section aria-label={t('homeX.status.attentionTitle')}>
              <h3 className="text-xs text-muted">{t('homeX.status.attentionTitle')}</h3>
              <AttentionList card={card} />
            </section>
          )}
          {jobs.length > 0 && (
            <section aria-label={t('aiHub.homeTitle')}>
              <h3 className="text-xs text-muted">{t('aiHub.homeTitle')}</h3>
              <AIJobList items={jobs} />
            </section>
          )}
        </div>
      )}
    </div>
  );
}
