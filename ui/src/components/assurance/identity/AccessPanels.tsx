// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useMemo } from 'react';
import { useRouter } from 'next/navigation';
import { LogOut } from 'lucide-react';
import { useI18n } from '@/i18n';
import { fmtNum } from '@/lib/format';
import { useToast } from '@/components/ui/Toast';
import { SkeletonPanel } from '@/components/ui/Skeleton';
import DataTable from '@/components/ui/DataTable';
import { Kpi } from '@/components/ui/Kpi';
import RowActions from '@/components/ui/RowActions';
import StatusBadge from '@/components/ui/StatusBadge';
import { ErrorBox, Panel, apiCallRaw, fmtRelative, fmtTime, useApi } from '../shared';
import { FIT_BODY, FIT_PANEL } from './Compact';
import type { SoDEvent } from './types';
import { authSourceLabel, failReasonLabel, roleLabel } from './labels';
import { useConfirm } from '../ConfirmModal';

interface LoginUser {
  actor: string;
  success: number;
  failed: number;
  ips: number;
  last_success: string | null;
  last_failed: string | null;
}
interface AccessSummary {
  days: number;
  users: LoginUser[];
  recent_failures: SoDEvent[];
  totals: { success: number; failed: number; lockouts: number; idle_timeouts: number };
}
interface Session {
  id: string;
  username: string;
  role: string;
  ip: string;
  user_agent: string;
  auth_method: string;
  created_at: string;
  last_seen: string;
  expires_at: string;
  current?: boolean;
}

/** Sign-in evidence of the last 30 days (successful/failed sign-ins, lockouts, per user), shown on Identity & Access -> Overview. */
export function useAccessSummary() {
  return useApi<AccessSummary>('/api/v1/assurance/identity/access?days=30');
}
type AccessApi = ReturnType<typeof useAccessSummary>;

/** Sign-in counts as tiles in the Overview KPI row, next to the identity counts. */
export function LoginStats({ acc }: { acc: AccessApi }) {
  const { t } = useI18n();
  const tt = acc.data?.totals;
  const v = (n: number | undefined) => (n === undefined ? '—' : fmtNum(n));
  // One tile for the last 30 days of sign-ins: failures are the figure, successes the sub line, lockouts and idle timeouts the hint.
  return (
    <Kpi
      compact
      wrapSub
      label={t('assurance.identity.loginsFailed')}
      value={v(tt?.failed)}
      tone={(tt?.failed || 0) > 0 ? 'warning' : 'default'}
      testId="identity-kpi-logins"
      sub={tt ? `${t('assurance.identity.ui85.kpiOkN', { n: fmtNum(tt.success) })} (${t('assurance.identity.last30')})` : undefined}
      hint={tt ? `${t('assurance.identity.ui85.kpiLockoutsN', { n: fmtNum(tt.lockouts) })}, ${t('assurance.identity.ui85.kpiIdleN', { n: fmtNum(tt.idle_timeouts) })}` : undefined}
    />
  );
}

const reasonOf = (e: SoDEvent) => String(e.details?.reason ?? '');
const usersHref = (u: string) => `/assurance/identity?tab=users&q=${encodeURIComponent(u)}`;

/** Sign-ins per user and the recent failed sign-ins (two cards, stacked). Repeated failures of one user for one reason collapse. */
export function LoginActivity({ acc, className = '' }: { acc: AccessApi; className?: string }) {
  const { t } = useI18n();
  const router = useRouter();
  if (acc.loading && !acc.data) return <SkeletonPanel cards={0} rows={5} cols={5} testId="access-skeleton" />;
  return (
    <div className={`flex flex-col gap-3 min-h-0 ${className}`} data-testid="identity-login-activity">
      {acc.error && <ErrorBox error={acc.error} onRetry={acc.reload} />}
      <Panel rule title={t('assurance.identity.loginsByUser')} info={t('assurance.identity.loginsByUserHint')} className={`${FIT_PANEL} fit:flex-1`} bodyClassName={`p-2 ${FIT_BODY}`}>
        <DataTable<LoginUser>
          dense
          stickyHeader
          rows={acc.data?.users ?? []}
          rowKey={(u) => u.actor}
          emptyTitle={t('assurance.common.noData')}
          onRowClick={(u) => u.actor && router.push(usersHref(u.actor))}
          rowLabel={(u) => u.actor}
          columns={[
            { key: 'actor', header: t('assurance.identity.colUser'), render: (u) => <span className="block min-w-[8.5rem] max-w-[12rem] truncate font-medium" title={u.actor || undefined}>{u.actor || '—'}</span> },
            { key: 'success', header: t('assurance.identity.loginsOk'), className: 'text-right tabular-nums', headerClassName: 'text-right', render: (u) => fmtNum(u.success) },
            {
              key: 'failed',
              header: t('assurance.identity.loginsFailed'),
              className: 'text-right tabular-nums',
              headerClassName: 'text-right',
              render: (u) => (u.failed > 0 ? <StatusBadge tone="warn" label={fmtNum(u.failed)} /> : u.failed),
            },
            { key: 'ips', header: t('assurance.identity.distinctIps'), className: 'text-right tabular-nums', headerClassName: 'text-right' },
            { key: 'last_success', header: t('assurance.identity.lastSuccess'), className: 'whitespace-nowrap text-xs text-muted', render: (u) => <span title={fmtTime(u.last_success)}>{u.last_success ? fmtRelative(u.last_success) : '—'}</span> },
          ]}
        />
      </Panel>
      <Panel rule title={t('assurance.identity.recentFailures')} className={`${FIT_PANEL} fit:flex-1`} bodyClassName={`p-2 ${FIT_BODY}`}>
        <DataTable<SoDEvent>
          dense
          stickyHeader
          rows={acc.data?.recent_failures ?? []}
          rowKey={(e) => e.seq}
          emptyTitle={t('assurance.identity.noFailures')}
          groupBy={{ key: (e) => `${e.actor}:${reasonOf(e)}` }}
          columns={[
            { key: 'occurred_at', header: t('assurance.audit.colTime'), className: 'whitespace-nowrap', render: (e) => fmtTime(e.occurred_at) },
            { key: 'actor', header: t('assurance.identity.colUser') },
            { key: 'reason', header: t('assurance.identity.reason'), render: (e) => <span title={reasonOf(e)}>{failReasonLabel(reasonOf(e))}</span> },
          ]}
        />
      </Panel>
    </div>
  );
}

/** Active sessions and ending them: Identity & Access -> Accounts (sessions are managed with the accounts). Polled every 30 s. */
export function ActiveSessions({ canRevoke, className = '' }: { canRevoke: boolean; className?: string }) {
  const { t } = useI18n();
  const toast = useToast();
  const { confirm, dialog } = useConfirm();
  const ses = useApi<{ sessions: Session[]; idle_timeout_minutes: number }>('/api/v1/assurance/sessions', 30000);
  // Own session first, then newest activity first: grouped rows are represented by their first row.
  const rows = useMemo(
    () => [...(ses.data?.sessions ?? [])].sort((a, b) => Number(!!b.current) - Number(!!a.current) || (b.last_seen || '').localeCompare(a.last_seen || '')),
    [ses.data],
  );
  const revoke = async (s: Session) => {
    // Ending your own session signs you out at once: ask first so a stray click does not lock the operator out.
    if (s.current && !(await confirm({ title: t('assurance.identity.revokeOwn'), body: t('assurance.identity.revokeOwnConfirm'), confirmLabel: t('assurance.identity.revoke') }))) return;
    const r = await apiCallRaw('DELETE', `/api/v1/assurance/sessions/${s.id}`);
    if (!r.ok) toast(r.json?.detail || r.json?.error || `HTTP ${r.status}`, 'error');
    else {
      toast(t('assurance.identity.sessionRevoked'), 'success');
      void ses.reload();
    }
  };
  return (
    <>
      {dialog}
      {ses.error && !ses.data && <ErrorBox error={ses.error} onRetry={ses.reload} />}
      <Panel rule title={t('assurance.identity.sessions')} info={t('assurance.identity.sessionsHint', { n: ses.data?.idle_timeout_minutes ?? 0 })} className={`${FIT_PANEL} ${className}`} bodyClassName={`p-2 ${FIT_BODY}`}>
        <DataTable<Session>
          dense
          stickyHeader
          testId="identity-sessions"
          rows={rows}
          rowKey={(s) => s.id}
          emptyTitle={t('assurance.common.noData')}
          groupBy={{ key: (s) => s.username }}
          rowActions={
            canRevoke
              ? (s) => (
                  <RowActions
                    menuLabel={t('assurance.identity.ui85.actionsFor', { name: s.username })}
                    items={[
                      {
                        id: 'revoke',
                        label: s.current ? t('assurance.identity.revokeOwn') : t('assurance.identity.revoke'),
                        icon: LogOut,
                        danger: true,
                        onSelect: () => void revoke(s),
                        testId: s.current ? 'session-revoke-own' : 'session-revoke',
                      },
                    ]}
                  />
                )
              : undefined
          }
          columns={[
            {
              key: 'username',
              header: t('assurance.identity.colUser'),
              render: (s) => (
                <span className="inline-flex items-center gap-1.5">
                  <span className="font-medium">{s.username}</span>
                  {s.current && <StatusBadge tone="info" label={t('assurance.identity.thisSession')} />}
                </span>
              ),
            },
            { key: 'role', header: t('assurance.identity.colRole'), render: (s) => roleLabel(s.role) },
            { key: 'auth_method', header: t('assurance.identity.colSource'), render: (s) => authSourceLabel(s.auth_method) },
            { key: 'ip', header: t('assurance.identity.ui85.colIp'), render: (s) => <span className="font-mono text-xs">{s.ip || '—'}</span> },
            { key: 'user_agent', header: t('assurance.identity.colAgent'), render: (s) => <span className="block max-w-[260px] truncate text-muted" title={s.user_agent}>{s.user_agent}</span> },
            { key: 'created_at', header: t('assurance.identity.colSignedIn'), className: 'whitespace-nowrap', render: (s) => fmtTime(s.created_at) },
            { key: 'last_seen', header: t('assurance.identity.colLastSeen'), className: 'whitespace-nowrap', render: (s) => fmtRelative(s.last_seen) },
          ]}
        />
      </Panel>
    </>
  );
}
