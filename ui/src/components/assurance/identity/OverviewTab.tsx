// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Identity & Access -> Overview: one screen without page scroll. Key counts (identity + last 30 days of sign-ins) are tiles that open the
// tab they summarise; findings and the standards baseline on the left, sign-in evidence on the right. Long lists scroll inside their card.

import React from 'react';
import Link from 'next/link';
import { ArrowRight } from 'lucide-react';
import { useI18n } from '@/i18n';
import { SkeletonPanel } from '@/components/ui/Skeleton';
import DataTable from '@/components/ui/DataTable';
import InfoHint from '@/components/ui/InfoHint';
import { Kpi, KpiRow } from '@/components/ui/Kpi';
import StatusBadge from '@/components/ui/StatusBadge';
import { fmtNum } from '@/lib/format';
import { Btn, ErrorBox, Panel, useApi, useLoc } from '../shared';
import type { Finding, IdentityOverview } from './types';
import { LoginActivity, LoginStats, useAccessSummary } from './AccessPanels';
import { FIT_BODY, FIT_FILL, FIT_PANEL, PolicyBaselineTable } from './Compact';

const SEVERITY_TONE: Record<string, 'danger' | 'warn' | 'info' | 'neutral'> = { critical: 'danger', high: 'danger', medium: 'warn', warning: 'warn', notice: 'warn', low: 'info', info: 'info' };
const USERS = '/assurance/identity?tab=users';

export default function OverviewTab({ onTab }: { onTab?: (id: string) => void }) {
  const { t } = useI18n();
  const loc = useLoc();
  const { data, loading, error, reload } = useApi<IdentityOverview>('/api/v1/assurance/identity/overview');
  const acc = useAccessSummary();
  if (loading && !data) return <SkeletonPanel cards={4} rows={4} cols={3} testId="identity-overview-skeleton" />;
  if (error && !data) return <ErrorBox error={error} onRetry={reload} />;
  if (!data) return null;
  const tt = data.totals;
  const failing = data.policy_checks.filter((c) => !c.met).length;
  return (
    <div className={`flex flex-col gap-3 ${FIT_FILL}`} data-testid="identity-overview">
      {/* Six tiles: related counts share a tile; every count stays a link to the filter it opened before. */}
      <KpiRow className="shrink-0 grid-cols-3 md:grid-cols-6" testId="identity-kpis">
        <Kpi
          compact
          wrapSub
          label={t('assurance.identity.statUsers')}
          value={<NumLink n={tt.users} href={USERS} testId="identity-kpi-users" />}
          sub={<SubLinks items={[
            { text: t('assurance.identity.ui85.kpiActiveN', { n: fmtNum(tt.active) }), href: `${USERS}&status=enabled`, testId: 'identity-kpi-active' },
            { text: t('assurance.identity.ui85.kpiDisabledN', { n: fmtNum(tt.disabled) }), href: `${USERS}&status=disabled`, testId: 'identity-kpi-disabled' },
          ]} />}
        />
        <Kpi compact label={t('assurance.identity.statLocked')} value={fmtNum(tt.locked)} tone={tt.locked > 0 ? 'warning' : 'default'} href={`${USERS}&status=locked`} />
        <Kpi compact label={t('assurance.identity.statStale')} value={fmtNum(tt.stale_90d)} tone={tt.stale_90d > 0 ? 'warning' : 'default'} sub={t('assurance.identity.statStaleSub')} href={`${USERS}&status=dormant`} testId="identity-kpi-dormant" />
        <Kpi compact label={t('assurance.identity.ui85.kpiNoncompliant')} value={fmtNum(tt.noncompliant_password)} tone={tt.noncompliant_password > 0 ? 'danger' : 'success'} href="/assurance/identity?tab=policy" title={t('assurance.identity.statNoncompliant')} />
        <Kpi
          compact
          wrapSub
          label={t('assurance.identity.statSessions')}
          value={<NumLink n={tt.active_sessions} href={USERS} testId="identity-kpi-sessions" />}
          sub={<SubLinks items={[
            { text: t('assurance.identity.ui85.kpiMfaN', { n: fmtNum(tt.mfa_enabled) }), href: '/assurance/identity?tab=mfa', testId: 'identity-kpi-mfa' },
            {
              text: t('assurance.identity.ui85.kpiDirectoryN', { n: fmtNum(tt.by_source?.ldap || 0) }),
              href: '/assurance/identity?tab=directory&src=ldap',
              title: data.ldap.enabled ? t('assurance.identity.ldapOn') : t('assurance.identity.ldapOff'),
              testId: 'identity-kpi-directory',
            },
          ]} />}
        />
        <LoginStats acc={acc} />
      </KpiRow>
      <div className={`grid grid-cols-1 xl:grid-cols-2 gap-3 xl:fit:grid-rows-[minmax(0,1fr)] ${FIT_FILL}`}>
        <div className={`flex flex-col gap-3 ${FIT_FILL}`}>
          <Panel rule title={t('assurance.identity.findings')} info={t('assurance.identity.findingsHint')} className={`${FIT_PANEL} fit:max-h-[45%] fit:shrink-0`} bodyClassName={`p-2 ${FIT_BODY}`}>
            <DataTable<Finding>
              dense
              testId="identity-findings"
              rows={data.findings}
              rowKey={(f) => f.key}
              emptyTitle={t('assurance.identity.noFindings')}
              columns={[
                { key: 'severity', header: t('assurance.identity.ui85.colSeverity'), className: 'w-24', render: (f) => <StatusBadge tone={SEVERITY_TONE[f.severity] ?? 'neutral'} label={t(`assurance.severity.${f.severity}`)} /> },
                {
                  key: 'title',
                  header: t('assurance.identity.ui85.colFinding'),
                  render: (f) => (
                    <span className="inline-flex items-center gap-1">
                      <span className="font-medium">{loc(f.title)}</span>
                      {loc(f.detail) && <InfoHint text={loc(f.detail)} />}
                    </span>
                  ),
                },
                { key: 'users', header: t('assurance.identity.ui85.colAccounts'), render: (f) => <AccountChips users={f.users} /> },
              ]}
            />
          </Panel>
          <Panel
            rule
            title={
              <span className="inline-flex items-center gap-2">
                {t('assurance.identity.policyBaseline')}
                {failing > 0 && <StatusBadge tone="warn" label={t('assurance.identity.ui85.failingN', { n: failing })} />}
              </span>
            }
            info={t('assurance.identity.policyBaselineHint')}
            actions={
              onTab ? (
                <Btn size="sm" variant="ghost" onClick={() => onTab('policy')} testId="overview-open-policy">
                  {t('assurance.common.all')} <ArrowRight className="w-3 h-3" />
                </Btn>
              ) : undefined
            }
            className={`${FIT_PANEL} fit:flex-1`}
            bodyClassName={`p-2 ${FIT_BODY}`}
          >
            <PolicyBaselineTable checks={data.policy_checks} testId="overview-baseline" />
          </Panel>
        </div>
        <LoginActivity acc={acc} className="fit:h-full" />
      </div>
    </div>
  );
}

/** The big figure of a tile that also holds other counts: the figure itself is the link (a tile cannot be one link and hold others). */
function NumLink({ n, href, testId }: { n: number; href: string; testId?: string }) {
  return <Link href={href} data-testid={testId} className="hover:text-primary hover:underline underline-offset-4">{fmtNum(n)}</Link>;
}

/** Secondary counts of a tile, each a link to its filter. */
function SubLinks({ items }: { items: { text: string; href: string; title?: string; testId?: string }[] }) {
  return (
    <span className="flex flex-wrap gap-x-3 gap-y-0.5">
      {items.map((x) => (
        <Link key={x.href} href={x.href} title={x.title} data-testid={x.testId} className="tabular-nums text-primary hover:underline">{x.text}</Link>
      ))}
    </span>
  );
}

/** Accounts a finding is about; each opens the Accounts tab filtered to that account. */
function AccountChips({ users }: { users?: string[] }) {
  if (!users || users.length === 0) return <span className="text-muted">—</span>;
  return (
    <span className="flex flex-wrap gap-1">
      {users.map((u) => (
        <Link key={u} href={`${USERS}&q=${encodeURIComponent(u)}`} className="rounded border border-border px-1.5 py-0.5 font-mono text-xs text-foreground hover:border-border-strong hover:bg-surface-2">
          {u}
        </Link>
      ))}
    </span>
  );
}
