// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Shared parts of the Dashboards card widgets (Security, Performance, Access and activity): the window the cards draw for (the window of
// the tab they sit on, whichever tab that is) and the card body shown until a card's data has arrived.

import React, { createContext, useContext } from 'react';
import { DashLoading, DashSection } from '@/components/dashboards/shared';
import { Skeleton } from '@/components/ui/Skeleton';
import { useI18n } from '@/i18n';

/** Window of the hosting tab as a dashboard API suffix ("&hours=24" / "&from=..&to=.."), and its manual refresh counter. */
export interface WidgetRange { query: string; nonce: number }

const RangeContext = createContext<WidgetRange>({ query: '&hours=24', nonce: 0 });
export const WidgetRangeProvider = RangeContext.Provider;
export const useWidgetRange = () => useContext(RangeContext);

/** Body of a card without data yet: a short skeleton, or the error with a retry button. */
export function CardState({ error, onRetry }: { error?: string | null; onRetry?: () => void }) {
  const { t } = useI18n();
  if (error) return <DashLoading error={error} onRetry={onRetry} />;
  return (
    <div className="space-y-3" role="status" aria-live="polite" aria-busy="true" data-testid="card-skeleton">
      <span className="sr-only">{t('dashShared.computing')}</span>
      <Skeleton className="h-3 w-1/2" />
      <Skeleton className="h-3 w-3/4" />
      <Skeleton className="h-3 w-2/3" />
    </div>
  );
}

/** A card that is waiting for its data (or failed to get it). */
export function PendingCard({ title, error, onRetry, testId }: { title: string; error?: string | null; onRetry?: () => void; testId?: string }) {
  return (
    <DashSection title={title} fill testId={testId}>
      <CardState error={error} onRetry={onRetry} />
    </DashSection>
  );
}
