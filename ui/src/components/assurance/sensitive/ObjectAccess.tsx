// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useMemo } from 'react';
import { useI18n } from '@/i18n';
import { ErrorBox, Spinner, fmtNum, qs, useApi } from '../shared';
import DataTable from '@/components/ui/DataTable';
import { CountBadge, OpBadge } from './badges';
import type { AccessEvent } from './types';
import { fmtDay } from '@/lib/format';

interface UserRow {
  user: string;
  ops: Record<string, number>;
  events: number;
  failed: number;
  lastDay: string;
  assets: string[];
}

/** Who ran which statement on one sensitive object (user x operation): the evidence for "who accessed customer data". */
export default function ObjectAccess({ dbName, object, days = 90 }: { dbName: string; object: string; days?: number }) {
  const { t } = useI18n();
  const { data, loading, error, reload } = useApi<{ access: AccessEvent[] }>(`/api/v1/assurance/sensitive/access${qs({ db_name: dbName, object, days })}`);
  const rows = useMemo<UserRow[]>(() => {
    const m = new Map<string, UserRow>();
    (data?.access || []).forEach((a) => {
      const r = m.get(a.user) || { user: a.user, ops: {}, events: 0, failed: 0, lastDay: '', assets: [] };
      r.ops[a.op] = (r.ops[a.op] || 0) + a.events;
      r.events += a.events;
      r.failed += a.failed;
      if (a.day > r.lastDay) r.lastDay = a.day;
      if (a.asset && !r.assets.includes(a.asset)) r.assets.push(a.asset);
      m.set(a.user, r);
    });
    return Array.from(m.values()).sort((x, y) => y.events - x.events);
  }, [data]);
  if (loading && !data) return <Spinner label={t('assurance.common.loading')} />;
  if (error) return <ErrorBox error={error} onRetry={reload} />;
  return (
    <DataTable
      dense
      rows={rows}
      emptyTitle={t('assurance.sensitive.noAccess')}
      rowKey={(r) => r.user}
      columns={[
        { key: 'user', header: t('assurance.sensitive.colUser'), render: (r) => <span className="font-medium">{r.user || '—'}</span> },
        {
          key: 'ops',
          header: t('assurance.sensitive.colOps'),
          render: (r) => (
            <span className="flex flex-wrap gap-1">
              {Object.entries(r.ops)
                .sort((a, b) => b[1] - a[1])
                .map(([op, n]) => (
                  <OpBadge key={op} op={op} count={n} />
                ))}
            </span>
          ),
        },
        { key: 'events', header: t('assurance.sensitive.colEvents'), className: 'text-right tabular-nums', headerClassName: 'text-right', render: (r) => fmtNum(r.events) },
        { key: 'failed', header: t('assurance.sensitive.colFailed'), className: 'text-right', headerClassName: 'text-right', render: (r) => <CountBadge n={r.failed} /> },
        { key: 'assets', header: t('assurance.sensitive.colAssets'), render: (r) => <span className="text-muted" title={r.assets.join(', ')}>{r.assets.slice(0, 3).join(', ')}{r.assets.length > 3 ? ` +${r.assets.length - 3}` : ''}</span> },
        { key: 'lastDay', header: t('assurance.sensitive.colLastDay'), className: 'whitespace-nowrap', render: (r) => fmtDay(r.lastDay) },
      ]}
    />
  );
}
