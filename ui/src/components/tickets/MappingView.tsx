// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Tickets -> Needs mapping (/assurance/tickets?view=mapping): database accounts whose person could not be found (GET /api/v1/automations/needs-mapping). Same list the old
// Automations tab showed: mark an account as an application account, or open the identity screen to map it to a person.

import React from 'react';
import Link from 'next/link';
import { useI18n } from '@/i18n';
import { fmtNum } from '@/lib/format';
import EmptyState from '@/components/ui/EmptyState';
import StatusBadge from '@/components/ui/StatusBadge';
import DataTable, { type Column } from '@/components/ui/DataTable';
import { SkeletonRows } from '@/components/ui/Skeleton';
import { FitPanel } from '@/components/assurance/fit';
import { ErrorBox, type UseApi } from '@/components/assurance/shared';
import ServiceMarkButton from '@/components/automation/ServiceMarkButton';
import { reasonText } from '@/components/automation/format';
import type { NeedsMapping } from '@/components/automation/types';

const rowId = (a: NeedsMapping) => `${a.rule_id}|${a.db_user}|${a.server}`;

/** The list is owned by the Tickets page (it also feeds the tab badge), so removing a row here lowers the badge in the same render. */
export default function MappingView({ api }: { api: UseApi<{ accounts: NeedsMapping[] }> }) {
  const { t } = useI18n();
  const rows = api.data?.accounts || [];
  // Marked as an application account: the account leaves the list at once (every rule's row of that account and server); the server answer
  // is then read again (api.reload) so the list is the server's truth. A failed mark puts the rows back by the same reload.
  const onMarkStarted = (a: NeedsMapping, undo: boolean) => {
    if (!undo) api.setData((p) => (p ? { ...p, accounts: p.accounts.filter((x) => !(x.db_user.toLowerCase() === a.db_user.toLowerCase() && x.server.toLowerCase() === a.server.toLowerCase())) } : p));
  };
  const columns: Column<NeedsMapping>[] = [
    { key: 'account', header: t('automation.col.account'), className: 'font-mono text-xs', render: (a) => a.db_user || a.os_user || '—' },
    { key: 'where', header: t('automation.col.where'), render: (a) => a.server },
    { key: 'reason', header: t('automation.col.reason'), render: (a) => <StatusBadge tone="warn" label={reasonText(t, a.reason)} /> },
    { key: 'count', header: t('automation.col.count'), headerClassName: 'text-right', className: 'text-right tabular-nums', render: (a) => fmtNum(a.count) },
    { key: 'rule', header: t('automation.col.name'), className: 'max-w-0 w-full truncate text-muted', render: (a) => a.rule },
  ];
  if (api.error && !api.data) return <ErrorBox error={api.error} onRetry={() => void api.reload()} />;
  return (
    <FitPanel fill={false} title={t('automation.mapping.title')} info={t('automation.mapping.info')} bodyClassName="p-0" testId="tickets-mapping">
      {api.loading && !api.data ? <SkeletonRows rows={6} cols={5} /> : rows.length === 0 ? (
        <EmptyState size="sm" title={t('automation.mapping.empty')} />
      ) : (
        <DataTable
          stickyHeader
          columns={columns}
          rows={rows}
          rowKey={rowId}
          rowTestId="tickets-mapping-row"
          rowActions={(a) => (
            <span className="inline-flex items-center gap-2">
              {(a.db_user || '') !== '' && <ServiceMarkButton source="account" dbUser={a.db_user} server={a.server} initialService={!!a.service} onOptimistic={(undo) => onMarkStarted(a, undo)} onChanged={() => void api.reload()} />}
              {!a.service && <Link href={`/assurance/identity?tab=accounts&map=${encodeURIComponent(a.db_user || a.os_user)}&server=${encodeURIComponent(a.server)}`} className="font-medium text-primary hover:underline" data-testid="tickets-map-link">{t('automation.mapping.map')}</Link>}
            </span>
          )}
        />
      )}
    </FitPanel>
  );
}
