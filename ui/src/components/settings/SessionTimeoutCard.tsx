// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import Link from 'next/link';
import { ArrowRight } from 'lucide-react';
import { Card, CardHeader } from '@/components/ui/Card';
import MetaList from '@/components/ui/MetaList';
import Notice from '@/components/ui/Notice';
import StatusBadge from '@/components/ui/StatusBadge';
import { SkeletonText } from '@/components/ui/Skeleton';
import { useApi } from '@/components/assurance/shared';
import type { PasswordPolicy } from '@/components/assurance/identity/types';
import { useAuth } from '@/lib/auth';
import { canonicalRole } from '@/lib/nav';
import { PASSWORD_POLICY_READ_ROLES, roleMayRead } from '@/lib/roleReads';
import { useI18n } from '@/i18n';

// Settings > General: inactivity timeout and longest session, read-only. Both values belong to the password policy and are edited in one
// place only (Identity and Access > Password and session), so two screens can never overwrite each other's change.

const POLICY_HREF = '/assurance/identity?tab=policy';

export default function SessionTimeoutCard() {
  const { t } = useI18n();
  const { user } = useAuth();
  const isAdmin = user?.role === 'admin';
  // Only admin, access manager and auditor read the password policy on the server; other roles never make the call and see the note instead.
  const canRead = roleMayRead(canonicalRole(user?.role), PASSWORD_POLICY_READ_ROLES);
  const { data, loading, error } = useApi<{ policy: PasswordPolicy }>(canRead ? '/api/v1/assurance/identity/password-policy' : null);

  const idleLabel = (m: number) => (m === 0 ? t('settings.session.unlimited') : m < 60 || m % 60 !== 0 ? t('settings.session.minutes', { n: m }) : t('settings.session.hours', { n: m / 60 }));
  const maxLabel = (h: number) => (h === 0 ? t('settings.session.unlimited') : h % 24 === 0 ? t('settings.session.days', { n: h / 24 }) : t('settings.session.hours', { n: h }));
  const idle = data?.policy.idle_timeout_minutes ?? 0;

  const link = data ? (
    <Link href={POLICY_HREF} className="inline-flex items-center gap-1 text-sm font-medium text-primary hover:underline" data-testid="session-edit-link">
      {isAdmin ? t('settings.session.editInPolicy') : t('settings.session.viewInPolicy')} <ArrowRight className="h-4 w-4" />
    </Link>
  ) : undefined;

  return (
    <Card testId="session-timeout-card">
      <CardHeader title={t('settings.session.title')} actions={link} />
      <div className="px-4 py-3">
        {user && !canRead ? (
          <Notice tone="neutral" size="xs" role="status">{t('settings.session.adminOnly')}</Notice>
        ) : loading && !data ? <SkeletonText lines={1} /> : error && !data ? (
          <Notice tone={isAdmin ? 'danger' : 'neutral'} size="xs" role="status">{isAdmin ? error : t('settings.session.adminOnly')}</Notice>
        ) : data ? (
          <MetaList
            items={[
              { label: t('settings.session.idle'), value: idleLabel(idle), testId: 'session-idle' },
              { label: t('settings.session.max'), value: maxLabel(data.policy.session_max_hours), testId: 'session-max' },
              {
                label: 'PCI DSS 8.2.8',
                hint: t('settings.session.pciNote'),
                hidden: !(idle === 0 || idle > 15),
                value: <StatusBadge tone="warn" label={t('settings.session.pciBadge')} title={t('settings.session.pciNote')} testId="session-pci-warning" />,
              },
            ]}
          />
        ) : null}
      </div>
    </Card>
  );
}
