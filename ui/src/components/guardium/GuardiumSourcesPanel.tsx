// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Stream Sources -> Guardium: the registered Guardium sources (live Central Managers and archive environments) as two tables with the
// facts in columns, state as badges and row actions in the overflow menu, then the two Guardium-wide setting cards (certificate trust, SNMP
// profile). Presentational only: GuardiumWorkspace owns the data, the add wizard and the edit dialog and passes the handlers in.

import React from 'react';
import { Pencil, Plus, RefreshCw, ArchiveRestore, Trash2, Server } from 'lucide-react';
import { useI18n } from '@/i18n';
import Button from '@/components/ui/Button';
import { Card, CardHeader } from '@/components/ui/Card';
import DataTable, { type Column } from '@/components/ui/DataTable';
import EmptyState from '@/components/ui/EmptyState';
import RowActions from '@/components/ui/RowActions';
import StatusBadge from '@/components/ui/StatusBadge';
import AdminOnlyNote from '@/components/ui/AdminOnlyNote';
import { valueLabel } from '@/lib/values';
import GuardiumTLSCard from './GuardiumTLSCard';
import SnmpProfileCard from './SnmpProfileCard';

export interface GuardiumLiveSource {
  name: string;
  cm_ip: string;
  cli_username: string;
  status: string;
  api_status: string;
}

export interface GuardiumArchiveSource {
  env_id: string;
  name: string;
  source_type: string;
  archive_host: string;
  archive_path: string;
  shared_secret_count: number;
}

interface Props {
  live: GuardiumLiveSource[];
  archives: GuardiumArchiveSource[];
  canConfigure: boolean;
  refreshing: boolean;
  onRefresh: () => void;
  onAdd: () => void;
  onEditLive: (item: GuardiumLiveSource) => void;
  onDeleteLive: (cmIP: string) => void;
  onDeleteArchive: (envId: string, name: string) => void;
}

export default function GuardiumSourcesPanel({ live, archives, canConfigure, refreshing, onRefresh, onAdd, onEditLive, onDeleteLive, onDeleteArchive }: Props) {
  const { t } = useI18n();
  const total = live.length + archives.length;

  const liveColumns: Column<GuardiumLiveSource>[] = [
    { key: 'name', header: t('guardWs.col.name'), render: (r) => <span className="font-medium">{r.name || `IBM Guardium (${r.cm_ip})`}</span> },
    // A connected CM is shown as "Online", the same word the Guardium health view uses.
    { key: 'status', header: t('guardWs.col.status'), render: (r) => <StatusBadge status={r.status === 'connected' ? 'online' : r.status} /> },
    { key: 'cm', header: t('guardWs.col.cmAddress'), render: (r) => <span className="font-mono text-xs" data-testid="guardium-cm-line">{r.cm_ip}</span> },
    { key: 'cli', header: t('guardWs.col.cliUser'), render: (r) => <span className="font-mono text-xs">{r.cli_username || '—'}</span> },
    {
      key: 'api',
      header: t('guardWs.col.api'),
      render: (r) => (r.api_status === 'connected' ? <StatusBadge tone="ok" label={t('guardium.verified')} /> : <StatusBadge status={r.api_status || 'unknown'} label={valueLabel('status', r.api_status || 'unknown')} />),
    },
  ];

  const archiveColumns: Column<GuardiumArchiveSource>[] = [
    { key: 'name', header: t('guardWs.col.name'), render: (r) => <span className="font-medium">{r.name || t('guardWs.fallbackArchiveName', { host: r.archive_host })}</span> },
    { key: 'status', header: t('guardWs.col.status'), render: () => <StatusBadge tone="ok" label={t('guardWs.archiveConfigured')} title={t('guardWs.archiveConfiguredHint')} /> },
    { key: 'host', header: t('guardWs.col.server'), render: (r) => <span className="font-mono text-xs" data-testid="guardium-archive-line">{r.archive_host}</span> },
    { key: 'type', header: t('guardWs.col.protocol'), render: (r) => <span className="text-xs">{r.source_type.toUpperCase()}</span> },
    { key: 'path', header: t('guardWs.col.directory'), render: (r) => <span className="block max-w-[18rem] truncate font-mono text-xs" title={r.archive_path}>{r.archive_path}</span> },
    { key: 'secrets', header: t('guardWs.col.secrets'), className: 'text-right tabular-nums', headerClassName: 'text-right', render: (r) => r.shared_secret_count },
  ];

  const header = (
    <CardHeader
      title={t('integrations.catalogTitle')}
      info={t('integrations.subtitle')}
      actions={
        <>
          <Button variant="secondary" size="sm" onClick={onRefresh} disabled={refreshing}>
            <RefreshCw className={`h-3.5 w-3.5 ${refreshing ? 'animate-spin' : ''}`} aria-hidden="true" />
            {t('guardium.refreshNow')}
          </Button>
          {canConfigure ? (
            total > 0 && (
              <Button variant="primary" size="sm" onClick={onAdd} data-testid="guardium-new-integration">
                <Plus className="h-3.5 w-3.5" aria-hidden="true" />
                {t('guardium.newIntegration')}
              </Button>
            )
          ) : (
            <AdminOnlyNote />
          )}
        </>
      }
    />
  );

  const section = (label: string, n: number) => (
    <p className="border-b border-border bg-surface-2/50 px-4 py-1.5 text-xs font-medium text-muted">
      {label} <span className="tabular-nums">{n}</span>
    </p>
  );

  return (
    <div className="flex flex-col gap-4" data-testid="guardium-integrations-grid">
      <Card className="overflow-hidden" testId="guardium-sources">
        {header}
        {total === 0 ? (
          <EmptyState
            icon={Server}
            title={t('integrations.emptyTitle')}
            description={t('integrations.subtitle')}
            action={canConfigure ? (
              <Button variant="primary" size="md" onClick={onAdd}>
                <Plus className="h-4 w-4" aria-hidden="true" />
                {t('guardium.newIntegration')}
              </Button>
            ) : undefined}
          />
        ) : (
          <>
            {live.length > 0 && (
              <section aria-label={t('nav.live')}>
                {section(t('nav.live'), live.length)}
                <DataTable
                  testId="guardium-live-table"
                  rowTestId="guardium-live-row"
                  ariaLabel={t('nav.live')}
                  columns={liveColumns}
                  rows={live}
                  rowKey={(r) => r.cm_ip}
                  rowActions={(r) => (
                    <RowActions
                      testId={`guardium-live-actions-${r.cm_ip}`}
                      menuLabel={t('guardWs.col.actionsFor', { name: r.name || r.cm_ip })}
                      items={[
                        { id: 'edit', label: t('common.edit'), icon: Pencil, onSelect: () => onEditLive(r), hidden: !canConfigure },
                        { id: 'delete', label: t('common.delete'), icon: Trash2, danger: true, onSelect: () => onDeleteLive(r.cm_ip), hidden: !canConfigure },
                      ]}
                    />
                  )}
                />
              </section>
            )}
            {archives.length > 0 && (
              <section aria-label={t('nav.archive')} className={live.length > 0 ? 'border-t border-border' : ''}>
                {section(t('nav.archive'), archives.length)}
                <DataTable
                  testId="guardium-archive-table"
                  rowTestId="guardium-archive-row"
                  ariaLabel={t('nav.archive')}
                  columns={archiveColumns}
                  rows={archives}
                  rowKey={(r) => r.env_id}
                  rowActions={(r) => (
                    <RowActions
                      testId={`guardium-archive-actions-${r.env_id}`}
                      menuLabel={t('guardWs.col.actionsFor', { name: r.name || r.archive_host })}
                      items={[
                        { id: 'edit', label: t('common.edit'), icon: Pencil, href: `/guardium?tab=archive&edit=${encodeURIComponent(r.env_id)}`, hidden: !canConfigure },
                        { id: 'restore', label: t('nav.dataRestore'), icon: ArchiveRestore, href: '/guardium?tab=archive' },
                        { id: 'delete', label: t('common.delete'), icon: Trash2, danger: true, onSelect: () => onDeleteArchive(r.env_id, r.name), hidden: !canConfigure },
                      ]}
                    />
                  )}
                />
              </section>
            )}
          </>
        )}
      </Card>

      <div className="grid items-start gap-4 lg:grid-cols-2">
        {/* Certificate trust only matters once a live CM exists; the SNMP profile is needed before the first device is added too. */}
        {live.length > 0 && <GuardiumTLSCard cmIPs={live.map((i) => i.cm_ip)} canConfigure={canConfigure} />}
        <SnmpProfileCard className="w-full min-w-0" />
      </div>
    </div>
  );
}
