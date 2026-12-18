// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import { useI18n } from '@/i18n';
import { useAuth } from '@/lib/auth';
import { useCapabilities } from '@/lib/capabilities';
import { READ_ROLES, canonicalRole } from '@/lib/nav';
import { Card } from '@/components/ui/Card';
import StatusBadge from '@/components/ui/StatusBadge';
import { useApi, useLoc, type Loc, type Status } from './shared';

interface AssuranceSummary {
  score: number;
  pass: number;
  warn: number;
  fail: number;
  info: number;
  items: { id: string; question: Loc; status: Status }[];
}

/** Assurance Center summary for the Activity Overview status strip; null when the role or licence cannot read it. */
export function useAssuranceCard() {
  const { user } = useAuth();
  const { hasCapability } = useCapabilities();
  const allowed = hasCapability('audit_logs') && (READ_ROLES as readonly string[]).includes(canonicalRole(user?.role));
  const { data } = useApi<AssuranceSummary>(allowed ? '/api/v1/assurance/overview' : null, 120000);
  if (!allowed || !data || !Array.isArray(data.items)) return null;
  const attention = data.items.filter((i) => i.status === 'fail' || i.status === 'warn').sort((a, b) => (a.status === b.status ? 0 : a.status === 'fail' ? -1 : 1));
  return { data, attention };
}

type AssuranceCardData = NonNullable<ReturnType<typeof useAssuranceCard>>;

/** Status chip: score and attention count as badges; the whole chip opens the Assurance Center. */
export function AssuranceSegment({ card }: { card: AssuranceCardData }) {
  const { t } = useI18n();
  const { data, attention } = card;
  const tone = data.score >= 80 ? 'ok' : data.score >= 50 ? 'warn' : 'danger';
  return (
    <Card compact href="/assurance" testId="home-assurance-card" title={t('assurance.overview.homeOpen')}>
      <span className="text-muted">{t('assurance.overview.homeTitle')}</span>
      <StatusBadge tone={tone} label={`${data.score}/100`} dot={false} />
      {attention.length === 0 ? (
        <StatusBadge tone="ok" label={t('homeX.status.allGood')} title={t('assurance.overview.homeAllGood')} />
      ) : (
        <StatusBadge tone="warn" label={t('homeX.status.attentionShort', { n: attention.length })} title={t('homeX.status.attention', { n: attention.length })} />
      )}
    </Card>
  );
}

/** First items that need attention (opened from the status strip). */
export function AttentionList({ card }: { card: AssuranceCardData }) {
  const { t } = useI18n();
  const loc = useLoc();
  return (
    <ul className="divide-y divide-border text-sm" data-testid="home-attention-list">
      {card.attention.slice(0, 5).map((i) => (
        <li key={i.id} className="flex items-center gap-3 py-1.5">
          <StatusBadge tone={i.status === 'fail' ? 'danger' : 'warn'} label={t(`assurance.status.${i.status}`)} />
          <span className="truncate text-foreground">{loc(i.question)}</span>
        </li>
      ))}
    </ul>
  );
}
