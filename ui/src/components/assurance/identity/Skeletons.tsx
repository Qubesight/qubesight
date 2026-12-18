// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import { useI18n } from '@/i18n';
import { Skeleton } from '@/components/ui/Skeleton';

// First-load skeletons of the identity tabs: grey boxes keep the tab's shape (form + side status panel, separation-of-duties
// report) until data arrives, so the layout does not jump. Screen readers hear a single "Loading".

function Busy({ children, className = '', testId }: { children: React.ReactNode; className?: string; testId: string }) {
  const { t } = useI18n();
  return (
    <div role="status" aria-live="polite" aria-busy="true" className={className} data-testid={testId}>
      <span className="sr-only">{t('common.loading')}</span>
      {children}
    </div>
  );
}

function Box({ children, className = '' }: { children: React.ReactNode; className?: string }) {
  return <div className={`bg-surface border border-border rounded-lg p-4 space-y-3 ${className}`}>{children}</div>;
}

function FieldRows({ n }: { n: number }) {
  return (
    <div className="grid grid-cols-2 gap-3">
      {Array.from({ length: n }, (_, i) => (
        <div key={i} className={`space-y-1.5 ${i === 0 ? 'col-span-2' : ''}`}>
          <Skeleton className="h-2.5 w-24" />
          <Skeleton className="h-8 w-full" />
        </div>
      ))}
    </div>
  );
}

/** Settings form (LDAP, SSO): heading + fields on the left, status/guide panel on the right. */
export function IdentityFormSkeleton({ fields = 9, testId = 'identity-form-skeleton' }: { fields?: number; testId?: string }) {
  return (
    <Busy className="grid grid-cols-1 xl:grid-cols-[1fr_380px] gap-4" testId={testId}>
      <Box>
        <div className="flex items-center justify-between gap-3">
          <Skeleton className="h-4 w-48" />
          <div className="flex gap-2">
            <Skeleton className="h-7 w-20" />
            <Skeleton className="h-7 w-20" />
          </div>
        </div>
        <Skeleton className="h-3 w-2/3" />
        <Skeleton className="h-5 w-40" />
        <FieldRows n={fields} />
      </Box>
      <div className="space-y-4">
        <Box>
          <Skeleton className="h-4 w-32" />
          {Array.from({ length: 6 }, (_, i) => (
            <div key={i} className="grid grid-cols-[110px_1fr] gap-3">
              <Skeleton className="h-3" />
              <Skeleton className="h-3 w-2/3" />
            </div>
          ))}
        </Box>
        <Box>
          <Skeleton className="h-4 w-40" />
          <Skeleton className="h-3 w-full" />
          <Skeleton className="h-3 w-5/6" />
        </Box>
      </div>
    </Busy>
  );
}

function TableBox({ rows, cols }: { rows: number; cols: number }) {
  return (
    <div className="bg-surface border border-border rounded-lg divide-y divide-border overflow-hidden">
      <div className="px-4 py-3 space-y-2">
        <Skeleton className="h-3.5 w-48" />
        <Skeleton className="h-2.5 w-2/3" />
      </div>
      {Array.from({ length: rows }, (_, i) => (
        <div key={i} className="grid gap-3 px-4 py-2.5" style={{ gridTemplateColumns: `repeat(${cols}, minmax(0, 1fr))` }}>
          {Array.from({ length: cols }, (_, c) => <Skeleton key={c} className={`h-3 ${c === 0 ? 'w-3/4' : 'w-1/2'}`} />)}
        </div>
      ))}
    </div>
  );
}

/** Separation-of-duties report: verdict panel, check + role panels, permission matrix and event tables. */
export function SodSkeleton() {
  return (
    <Busy className="space-y-4" testId="sod-skeleton">
      <Box>
        <div className="flex items-center gap-2">
          <Skeleton className="h-6 w-6 rounded-full" />
          <Skeleton className="h-4 w-56" />
          <Skeleton className="h-5 w-20" />
        </div>
        <Skeleton className="h-3 w-3/4" />
      </Box>
      <div className="grid grid-cols-1 xl:grid-cols-2 gap-4">
        <TableBox rows={4} cols={2} />
        <TableBox rows={4} cols={3} />
      </div>
      <TableBox rows={6} cols={6} />
      <div className="grid grid-cols-1 xl:grid-cols-2 gap-4">
        <TableBox rows={4} cols={5} />
        <TableBox rows={4} cols={5} />
      </div>
    </Busy>
  );
}
