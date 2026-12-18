// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Changes: differences between consecutive snapshots of the selected data source, filtered by range, severity and kind. High-severity
// differences also raise the "entitlement change" alert on the server. Repeated changes of one account and kind collapse into one row.

import React, { useEffect, useState } from 'react';
import { useI18n } from '@/i18n';
import DataTable, { type Column, type RowContext } from '@/components/ui/DataTable';
import { SkeletonTable } from '@/components/ui/Skeleton';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import StatusBadge, { statusTone } from '@/components/ui/StatusBadge';
import Toolbar from '@/components/ui/Toolbar';
import { FitPanel } from '../fit';
import { ErrorBox, Select, fmtTime, qs, useApi } from '../shared';
import { ENT_API, type EntChange } from './types';

const KINDS = ['principal_added', 'principal_removed', 'status_changed', 'membership_added', 'membership_removed', 'grant_added', 'grant_removed', 'dormant', 'diff_skipped'];
const SEVERITIES = ['high', 'medium', 'low'];

/** Filter of the Changes tab; the page reuses it for the CSV link. */
export interface ChangesFilter { target: string; days: number; severity: string; kind: string }

export default function ChangesTab({ target, onFilter }: { target: string; onFilter?: (f: ChangesFilter) => void }) {
  const { t } = useI18n();
  const [days, setDays] = useState(30);
  const [sev, setSev] = useState('');
  const [kind, setKind] = useState('');
  useEffect(() => { onFilter?.({ target, days, severity: sev, kind }); }, [onFilter, target, days, sev, kind]);
  const api = useApi<{ items: EntChange[] }>(`${ENT_API}/changes${qs({ target, days, severity: sev, kind })}`);

  const summary = (rows: EntChange[]): EntChange => {
    const worst = SEVERITIES.find((s) => rows.some((r) => r.severity === s)) ?? rows[0].severity;
    return { ...rows[0], id: -rows[0].id, severity: worst, sensitive: rows.some((r) => r.sensitive), privileged: rows.some((r) => r.privileged) };
  };
  const cols: Column<EntChange>[] = [
    { key: 'at', header: t('entitlements.col.at'), className: 'w-[14%] whitespace-nowrap tabular-nums', render: (r) => fmtTime(r.at) },
    { key: 'sev', header: t('entitlements.col.severity'), className: 'w-px whitespace-nowrap', render: (r) => <StatusBadge tone={statusTone(r.severity)} label={t(`entitlements.sev.${r.severity}`)} /> },
    { key: 'kind', header: t('entitlements.col.change'), className: 'w-[17%]', render: (r) => t(`entitlements.ch.kind.${r.kind}`) },
    { key: 'principal', header: t('entitlements.col.principal'), className: 'w-[18%]', render: (r) => <span className="break-all font-medium">{r.principal_name || '—'}</span> },
    {
      key: 'subject',
      header: t('entitlements.col.subject'),
      render: (r, ctx: RowContext) => (
        <span className="inline-flex flex-wrap items-center gap-1.5 break-all">
          {ctx.group === 'summary' ? <span className="text-muted">{r.subject}</span> : r.subject}
          {r.sensitive && <StatusBadge tone="danger" label={t('entitlements.sens.sensitiveTable')} />}
          {r.privileged && <StatusBadge tone="warn" label={t('entitlements.flag.privileged')} />}
        </span>
      ),
    },
  ];
  return (
    <FitPanel title={t('entitlements.tab.changes')} info={t('entitlements.ch.info')} testId="ent-changes" bodyClassName="p-0"
      toolbar={
        <Toolbar
          segmented={
            <SegmentedFilter
              label={t('entitlements.ch.sevLabel')}
              value={sev}
              onChange={setSev}
              testId="ent-ch-severity"
              options={[{ id: '', label: t('entitlements.ch.sevAll') }, ...SEVERITIES.map((s) => ({ id: s, label: t(`entitlements.sev.${s}`) }))]}
            />
          }
          filters={
            <>
              <Select value={String(days)} onChange={(v) => setDays(Number(v))} ariaLabel={t('entitlements.ch.days', { n: days })} className="!w-36" options={[7, 30, 90, 400].map((n) => ({ value: String(n), label: t('entitlements.ch.days', { n }) }))} />
              <Select value={kind} onChange={setKind} ariaLabel={t('entitlements.col.change')} className="!w-52" options={[{ value: '', label: t('entitlements.ch.kindAll') }, ...KINDS.map((k) => ({ value: k, label: t(`entitlements.ch.kind.${k}`) }))]} />
            </>
          }
        />
      }>
      {api.error ? <ErrorBox error={api.error} onRetry={api.reload} /> : api.loading ? <SkeletonTable rows={6} /> : (
        <DataTable
          columns={cols}
          rows={api.data?.items || []}
          rowKey={(r) => r.id}
          groupBy={{ key: (r) => `${r.principal_key}|${r.kind}`, summary }}
          emptyTitle={t('entitlements.ch.none')}
          stickyHeader
          dense
          ariaLabel={t('entitlements.tab.changes')}
        />
      )}
    </FitPanel>
  );
}
