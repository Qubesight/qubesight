// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useState } from 'react';
import { useI18n } from '@/i18n';
import DataTable from '@/components/ui/DataTable';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import StatusBadge from '@/components/ui/StatusBadge';
import { Panel, useLoc, type Check } from '../shared';

export type ChecksView = 'attention' | 'all';

/** Checks of the backup and DR tabs: one row per check with its state as a badge. The list opens on the checks that need attention
 *  (warn / fail) when there are any; "All" shows the passing ones too. */
export default function ChecksPanel({
  items,
  view,
  onView,
  testId,
  className = '',
  bodyClassName = '',
}: {
  items: Check[] | null | undefined;
  /** Controlled view (e.g. a Kpi tile switches it); uncontrolled when omitted. */
  view?: ChecksView;
  onView?: (v: ChecksView) => void;
  testId?: string;
  className?: string;
  bodyClassName?: string;
}) {
  const { t } = useI18n();
  const loc = useLoc();
  const all = items ?? [];
  const attention = all.filter((c) => c.status === 'fail' || c.status === 'warn');
  const [own, setOwn] = useState<ChecksView>(attention.length > 0 ? 'attention' : 'all');
  const cur = view ?? own;
  const setView = (v: ChecksView) => (onView ? onView(v) : setOwn(v));
  const rows = cur === 'attention' ? attention : all;
  return (
    <Panel
      rule
      title={t('assurance.continuity.checksTitle')}
      actions={
        <SegmentedFilter
          label={t('assurance.continuity.checksTitle')}
          value={cur}
          onChange={(v) => setView(v as ChecksView)}
          testId={testId ? `${testId}-view` : undefined}
          options={[
            { id: 'attention', label: t('assurance.continuity.checksAttention'), count: attention.length },
            { id: 'all', label: t('assurance.continuity.checksAll'), count: all.length },
          ]}
        />
      }
      className={className}
      bodyClassName={`p-0 ${bodyClassName}`}
    >
      <div data-testid={testId}>
        <DataTable<Check>
          dense
          rows={rows}
          rowKey={(c) => c.key}
          emptyTitle={cur === 'attention' ? t('assurance.continuity.checksNone') : t('assurance.common.noData')}
          columns={[
            {
              key: 'status',
              header: t('assurance.alerts.colStatus'),
              className: 'w-28 align-top',
              render: (c) => <StatusBadge status={c.status} label={t(`assurance.continuity.checkState.${c.status}`)} />,
            },
            {
              key: 'title',
              header: t('assurance.continuity.colCheck'),
              render: (c) => (
                <div className="min-w-0">
                  <p className="text-sm font-medium text-foreground">{loc(c.title)}</p>
                  {c.detail && <p className="mt-0.5 text-xs leading-relaxed text-muted">{loc(c.detail)}</p>}
                </div>
              ),
            },
          ]}
        />
      </div>
    </Panel>
  );
}
