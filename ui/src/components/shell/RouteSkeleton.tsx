// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

import React from 'react';
import { Skeleton, SkeletonChart, SkeletonKpi, SkeletonPanelFrame, SkeletonRows } from '@/components/ui/Skeleton';

// Route skeleton (loading.tsx): page header + tab strip + panel frames are painted in the SAME frame as the click; data fills in later.
// Dimensions match PageHeader / PageShell (px-6, 24px title, 36px tab strip): the layout does not shift when the real page arrives.
// Server component (no i18n): contains no text; loading.tsx carries the single sr-only status for screen readers.

export type RouteSkeletonVariant = 'overview' | 'hub' | 'table' | 'form' | 'chat';

export function HeaderSkeleton({ tabs = 0 }: { tabs?: number }) {
  return (
    <div className="shrink-0 border-b border-border px-6 pt-4" aria-hidden="true">
      <div className="flex items-center justify-between gap-3 pb-2">
        <Skeleton className="h-5 w-48" />
        <Skeleton className="h-7 w-40" />
      </div>
      {tabs > 0 && (
        <div className="flex h-9 items-end gap-5">
          {Array.from({ length: tabs }, (_, i) => <Skeleton key={i} className="mb-3 h-3 w-20" />)}
        </div>
      )}
    </div>
  );
}

function Body({ variant }: { variant: RouteSkeletonVariant }) {
  if (variant === 'overview') {
    return (
      <div className="flex min-h-0 flex-1 flex-col gap-3 px-6 py-4">
        <SkeletonKpi count={5} />
        <div className="grid min-h-0 flex-1 grid-cols-3 gap-3">
          <SkeletonPanelFrame className="col-span-2"><SkeletonChart className="h-full min-h-[160px] px-3" /></SkeletonPanelFrame>
          <SkeletonPanelFrame><SkeletonRows rows={7} cols={2} /></SkeletonPanelFrame>
        </div>
        <div className="grid h-[220px] shrink-0 grid-cols-4 gap-3">
          {[0, 1, 2, 3].map((i) => <SkeletonPanelFrame key={i}><SkeletonRows rows={5} cols={2} /></SkeletonPanelFrame>)}
        </div>
      </div>
    );
  }
  if (variant === 'chat') {
    return (
      <div className="flex min-h-0 flex-1 flex-col gap-3 px-6 py-4">
        <SkeletonPanelFrame className="flex-1"><div className="space-y-3 p-4"><Skeleton className="h-4 w-1/2" /><Skeleton className="h-4 w-2/3" /><Skeleton className="h-4 w-1/3" /></div></SkeletonPanelFrame>
        <Skeleton className="h-11 w-full" />
      </div>
    );
  }
  if (variant === 'form') {
    return (
      <div className="flex min-h-0 flex-1 flex-col gap-3 px-6 py-4">
        <SkeletonPanelFrame className="max-w-3xl">
          <div className="space-y-4 p-4">
            {[0, 1, 2, 3].map((i) => <div key={i} className="space-y-1.5"><Skeleton className="h-3 w-28" /><Skeleton className="h-8 w-full" /></div>)}
          </div>
        </SkeletonPanelFrame>
      </div>
    );
  }
  if (variant === 'table') {
    return (
      <div className="flex min-h-0 flex-1 flex-col gap-3 px-6 py-4">
        <div className="flex gap-2"><Skeleton className="h-8 w-64" /><Skeleton className="h-8 w-28" /><Skeleton className="h-8 w-28" /></div>
        <SkeletonPanelFrame className="flex-1"><SkeletonRows rows={12} cols={5} /></SkeletonPanelFrame>
      </div>
    );
  }
  return (
    <div className="flex min-h-0 flex-1 flex-col gap-3 px-6 py-4">
      <SkeletonKpi count={4} />
      <SkeletonPanelFrame className="flex-1"><SkeletonRows rows={10} cols={4} /></SkeletonPanelFrame>
    </div>
  );
}

export default function RouteSkeleton({ variant = 'hub', tabs = 0 }: { variant?: RouteSkeletonVariant; tabs?: number }) {
  return (
    <div role="status" aria-busy="true" data-testid="route-skeleton" className="flex h-screen max-h-screen flex-1 flex-col overflow-hidden bg-background">
      <HeaderSkeleton tabs={tabs} />
      <Body variant={variant} />
    </div>
  );
}
