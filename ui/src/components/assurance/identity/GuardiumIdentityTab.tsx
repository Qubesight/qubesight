// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import { useI18n } from '@/i18n';
import { SkeletonPanel } from '@/components/ui/Skeleton';
import { Empty, ErrorBox, Panel, fmtTime, severityTone, useApi, useLoc, Loc } from '../shared';
import DataTable from '@/components/ui/DataTable';
import EmptyState from '@/components/ui/EmptyState';
import InfoHint from '@/components/ui/InfoHint';
import { Kpi, KpiRow } from '@/components/ui/Kpi';
import MetaList from '@/components/ui/MetaList';
import StatusBadge from '@/components/ui/StatusBadge';
import { authSourceLabel } from './labels';
import { fmtNum } from '@/lib/format';

interface Finding {
  key: string;
  severity: string;
  title: Loc;
  detail: Loc;
  users?: string[];
}
interface Evidence {
  available: boolean;
  accounts: { id: string; login: string; disabled: boolean; directory_user: boolean; password_expiry_disabled: boolean; api_only: boolean; created: string | null; last_login: string | null; password_changed: string | null; password_age_days: number | null }[];
  account_managers: { actor: string; account_changes: number; role_changes: number; ldap_changes: number; last_at: string | null }[];
  logins: { user: string; success: number; failed: number; last_success: string | null; last_failed: string | null }[];
  ldap: { configured: boolean; host: string; port: string; base_dn: string; secure_connection: string; cleartext: boolean; last_changed_by: string; last_changed_at: string | null; changes: number; auth_source: string };
  findings: Finding[];
}

export default function GuardiumIdentityTab() {
  const { t } = useI18n();
  const loc = useLoc();
  const { data, loading, error, reload } = useApi<Evidence>('/api/v1/assurance/identity/guardium');
  if (loading && !data) return <SkeletonPanel cards={0} rows={6} cols={5} testId="guardium-identity-skeleton" />;
  if (error && !data) return <ErrorBox error={error} onRetry={reload} />;
  if (!data) return null;
  if (!data.available) return <Empty text={t('assurance.identity.guardiumNone')} />;
  const failedLogins = data.logins.reduce((n, l) => n + (l.failed || 0), 0);
  const directoryUsers = data.accounts.filter((a) => a.directory_user).length;
  const disabled = data.accounts.filter((a) => a.disabled).length;
  return (
    <div className="space-y-3" data-testid="guardium-accounts">
      <div className="flex items-center gap-1.5 text-sm font-medium text-foreground">
        {t('assurance.identity.guardiumAccountsTitle')}
        <InfoHint text={t('assurance.identity.guardiumIntro')} testId="guardium-accounts-intro" />
      </div>
      <KpiRow className="grid-cols-2 md:grid-cols-4">
        <Kpi compact label={t('assurance.identity.guardiumAccountsTitle')} value={data.accounts.length} sub={disabled ? t('assurance.identity.status.disabled') + `: ${disabled}` : undefined} />
        <Kpi compact label={authSourceLabel('ldap')} value={directoryUsers} />
        <Kpi compact label={t('assurance.identity.loginsFailed')} value={failedLogins} tone={failedLogins ? 'warning' : 'default'} />
        <Kpi compact label={t('assurance.identity.findings')} value={data.findings.length} tone={data.findings.length ? 'warning' : 'success'} />
      </KpiRow>
      {data.findings.length > 0 && (
        <Panel rule title={t('assurance.identity.findings')} bodyClassName="p-0">
          <DataTable
            dense
            rows={data.findings}
            rowKey={(f) => f.key}
            testId="guardium-accounts-findings"
            columns={[
              { key: 'sev', header: t('assurance.identity.colStatus'), className: 'w-28', render: (f) => <StatusBadge tone={severityTone(f.severity)} label={t(`assurance.severity.${f.severity}`)} /> },
              {
                key: 'what',
                header: t('assurance.identity.findings'),
                render: (f) => (
                  <div className="min-w-0 space-y-0.5">
                    <p className="font-medium text-foreground">{loc(f.title)}</p>
                    <p className="text-xs text-muted">{loc(f.detail)}</p>
                    {f.users && <p className="font-mono text-xs text-muted [overflow-wrap:anywhere]">{f.users.join(', ')}</p>}
                  </div>
                ),
              },
            ]}
          />
        </Panel>
      )}
      <div className="grid grid-cols-1 xl:grid-cols-[minmax(0,3fr)_minmax(0,2fr)] gap-3 [&>*]:min-w-0">
        <Panel rule title={t('assurance.identity.guardiumManagers')} info={t('assurance.identity.guardiumManagersHint')} bodyClassName="p-0">
          <DataTable
            dense
            rows={data.account_managers}
            emptyTitle={t('assurance.common.noData')}
            rowKey={(a) => a.actor}
            columns={[
              { key: 'actor', header: t('assurance.audit.colActor'), render: (a) => <span className="font-medium text-foreground">{a.actor}</span> },
              { key: 'account_changes', header: t('assurance.identity.guardiumAccounts'), className: 'tabular-nums', render: (a) => a.account_changes },
              { key: 'role_changes', header: t('assurance.identity.guardiumRoles'), className: 'tabular-nums', render: (a) => a.role_changes },
              { key: 'ldap_changes', header: t('assurance.identity.guardiumLdapChanges'), className: 'tabular-nums', render: (a) => a.ldap_changes },
              { key: 'last_at', header: t('assurance.common.last'), className: 'whitespace-nowrap text-xs text-muted', render: (a) => fmtTime(a.last_at) },
            ]}
          />
        </Panel>
        <Panel rule title={t('assurance.identity.guardiumLdap')}>
          {data.ldap.configured ? (
            <MetaList
              layout="grid"
              items={[
                { label: t('assurance.identity.ldapHost'), value: `${data.ldap.host}:${data.ldap.port}` },
                { label: t('assurance.identity.ldapBaseDn'), value: <span className="font-mono">{data.ldap.base_dn}</span> },
                { label: t('assurance.identity.ldapTransport'), value: <StatusBadge tone={data.ldap.cleartext ? 'warn' : 'ok'} label={data.ldap.secure_connection} /> },
                { label: t('assurance.identity.guardiumAuthSource'), value: data.ldap.auth_source || '—' },
                { label: t('assurance.identity.guardiumChanged'), value: `${data.ldap.last_changed_by}, ${fmtTime(data.ldap.last_changed_at)} (${data.ldap.changes})` },
              ]}
            />
          ) : (
            <EmptyState size="sm" title={t('assurance.identity.guardiumNoLdap')} />
          )}
        </Panel>
      </div>
      <Panel rule title={t('assurance.identity.guardiumAccountsTitle')} bodyClassName="p-0">
        <DataTable
          dense
          rows={data.accounts}
          emptyTitle={t('assurance.common.noData')}
          rowKey={(a) => a.id}
          testId="guardium-accounts-table"
          columns={[
            { key: 'login', header: t('assurance.identity.colUser'), render: (a) => <span className="font-medium text-foreground">{a.login}</span> },
            { key: 'directory_user', header: t('assurance.identity.colSource'), render: (a) => <StatusBadge tone={a.directory_user ? 'info' : 'neutral'} label={authSourceLabel(a.directory_user ? 'ldap' : 'local')} /> },
            { key: 'disabled', header: t('assurance.identity.colStatus'), render: (a) => <StatusBadge tone={a.disabled ? 'neutral' : 'ok'} label={a.disabled ? t('assurance.identity.status.disabled') : t('assurance.identity.status.active')} /> },
            { key: 'last_login', header: t('assurance.identity.colLastLogin'), className: 'whitespace-nowrap text-xs text-muted', render: (a) => fmtTime(a.last_login) },
            { key: 'password_age_days', header: t('assurance.identity.colPassword'), className: 'whitespace-nowrap', render: (a) => (a.password_age_days !== null ? t('assurance.identity.pwAge', { n: fmtNum(a.password_age_days) }) : '—') },
            { key: 'flags', header: t('assurance.identity.guardiumFlags'), render: (a) => <span className="inline-flex flex-wrap gap-1">{a.password_expiry_disabled && <StatusBadge tone="warn" label={t('assurance.identity.guardiumNoExpiry')} />}{a.api_only && <StatusBadge tone="info" label="API" />}</span> },
          ]}
        />
      </Panel>
      <Panel rule title={t('assurance.identity.guardiumLogins')} subtitle={t('assurance.identity.last90')} bodyClassName="p-0">
        <DataTable
          dense
          rows={data.logins}
          emptyTitle={t('assurance.common.noData')}
          rowKey={(l) => l.user}
          columns={[
            { key: 'user', header: t('assurance.identity.colUser'), render: (l) => <span className="font-medium text-foreground">{l.user}</span> },
            { key: 'success', header: t('assurance.identity.loginsOk'), className: 'tabular-nums', render: (l) => l.success },
            { key: 'failed', header: t('assurance.identity.loginsFailed'), className: 'tabular-nums', render: (l) => (l.failed > 0 ? <StatusBadge tone="warn" label={String(l.failed)} /> : l.failed) },
            { key: 'last_success', header: t('assurance.identity.lastSuccess'), className: 'whitespace-nowrap text-xs text-muted', render: (l) => fmtTime(l.last_success) },
            { key: 'last_failed', header: t('assurance.identity.lastFailed'), className: 'whitespace-nowrap text-xs text-muted', render: (l) => fmtTime(l.last_failed) },
          ]}
        />
      </Panel>
    </div>
  );
}
