// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Privileged: accounts that are superusers, hold a privileged built-in role or a privileged grant, with the reasons (nested role path included).

import React, { useState } from 'react';
import { useI18n } from '@/i18n';
import DataTable, { type Column } from '@/components/ui/DataTable';
import { SkeletonTable } from '@/components/ui/Skeleton';
import StatusBadge from '@/components/ui/StatusBadge';
import { FitPanel } from '../fit';
import { ErrorBox, Toggle, qs, useApi } from '../shared';
import { Flags, NameCell } from './PrincipalsTab';
import { ENT_API, type EntPrivRow } from './types';

export default function PrivilegedTab({ target }: { target: string }) {
  const { t } = useI18n();
  const [system, setSystem] = useState(false);
  const api = useApi<{ items: EntPrivRow[] }>(`${ENT_API}/targets/${encodeURIComponent(target)}/privileged${qs({ system: system ? '1' : '' })}`);
  const cols: Column<EntPrivRow>[] = [
    { key: 'name', header: t('entitlements.col.name'), className: 'w-[22%]', render: (r) => <NameCell name={r.name} scope={r.scope} /> },
    { key: 'kind', header: t('entitlements.col.kind'), className: 'w-[10%] whitespace-nowrap', render: (r) => t(`entitlements.kind.${r.kind}`) },
    { key: 'flags', header: t('entitlements.col.flags'), className: 'w-[18%]', render: (r) => <Flags p={{ can_login: r.can_login, locked: r.locked, dormant: r.dormant, system: r.system }} /> },
    {
      key: 'reasons',
      header: t('entitlements.col.reasons'),
      render: (r) => (
        <ul className="space-y-0.5">
          {r.reasons.map((x, i) => (
            <li key={i} className="flex flex-wrap items-center gap-1.5 break-all">
              <span className="text-muted">{t(`entitlements.reason.${x.kind}`)}</span>
              <span className="font-medium">{x.detail}</span>
              {x.via && x.via.length > 0 && <span className="text-muted">← {x.via.join(' ← ')}</span>}
              {x.set_role && <StatusBadge tone="neutral" dot={false} label={t('entitlements.detail.setRole')} />}
            </li>
          ))}
        </ul>
      ),
    },
  ];
  return (
    <FitPanel title={t('entitlements.tab.privileged')} info={t('entitlements.priv.info')} bodyClassName="p-0"
      actions={<Toggle checked={system} onChange={setSystem} label={t('entitlements.f.system')} />} testId="ent-privileged">
      {api.error ? <ErrorBox error={api.error} onRetry={api.reload} /> : api.loading ? <SkeletonTable rows={6} /> : (
        <DataTable columns={cols} rows={api.data?.items || []} rowKey={(r) => r.key} emptyTitle={t('entitlements.empty')} stickyHeader dense ariaLabel={t('entitlements.tab.privileged')} />
      )}
    </FitPanel>
  );
}
