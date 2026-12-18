// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import { usePathname } from 'next/navigation';
import { AlertTriangle, Info, Lock, RotateCcw, type LucideIcon } from 'lucide-react';
import { Skeleton, SkeletonPanel } from '@/components/ui/Skeleton';
import { capabilityForPath, capabilityRuleAllows, useCapabilities } from '@/lib/capabilities';
import { useI18n } from '@/i18n';
import { useAccess } from '@/components/shell/useAccess';
import { leafDenial, leafForPath, lockKeys } from '@/lib/nav';
import Button from '@/components/ui/Button';
import Notice from '@/components/ui/Notice';
import type { BadgeTone } from '@/components/ui/StatusBadge';
import StateScreen, { StateLink } from '@/components/shell/StateScreen';

/** Lock / error state of a page or hub tab (kept as the public entry point; drawn by the shared StateScreen). */
export function CapabilityState({
  title,
  message,
  action,
  testId,
  embedded = false,
  icon = Info,
  iconTone = 'neutral',
  badge,
}: {
  title: string;
  message: string;
  action?: React.ReactNode;
  testId: string;
  /** Drawn inside a hub page (not the full screen). */
  embedded?: boolean;
  icon?: LucideIcon;
  iconTone?: 'neutral' | 'warn' | 'danger' | 'info';
  badge?: { label: string; tone: BadgeTone };
}) {
  return <StateScreen icon={icon} iconTone={iconTone} badge={badge} title={title} message={message} actions={action} testId={testId} embedded={embedded} />;
}

export default function CapabilityRouteGuard({ children }: { children: React.ReactNode }) {
  const { t } = useI18n();
  const pathname = usePathname();
  const { capabilities, loading, error, refresh, hasCapability } = useCapabilities();
  const access = useAccess();

  if (loading) {
    // Shape of the page (title + cards + table) until the capabilities arrive, instead of a lone spinner.
    return (
      <div className="flex-1 min-h-screen bg-background p-6 lg:p-8 space-y-6" data-testid="capability-loading">
        <div className="space-y-2">
          <Skeleton className="h-6 w-56" />
          <Skeleton className="h-3 w-96 max-w-full" />
        </div>
        <SkeletonPanel />
      </div>
    );
  }

  const requiredCapability = capabilityForPath(pathname);
  const community = capabilities?.edition === 'community';

  if (!capabilities) {
    const retry = (primary: boolean) => (
      <Button variant={primary ? 'primary' : 'secondary'} size={primary ? 'md' : 'sm'} onClick={() => void refresh()} icon={<RotateCcw className="h-3.5 w-3.5" aria-hidden="true" />}>
        {t('miscUi.capGuard.retry')}
      </Button>
    );
    // Pages that need no capability (System and Cluster: update / capacity / status, Settings / licence, Data and Backup) still open
    // without module information; otherwise the very patch that fixes a version skew could not be applied. Tabs are still filtered by role
    // and capability: while module information is missing, tabs that need a capability stay hidden (fail-closed).
    if (!requiredCapability) {
      return (
        <div className="flex-1 min-w-0 flex flex-col">
          <Notice variant="strip" tone="warn" testId="capability-error-banner" role="alert" className="mx-4 mt-3 lg:mx-6">
            <div className="flex items-start gap-3">
              <Notice tone="warn" className="flex-1">
                <span className="block font-medium">{t('miscUi.capGuard.errorTitle')}</span>
                <span className="block text-muted">{t('miscUi.capGuard.limitedHint')}</span>
                <span className="block break-words text-xs text-muted" data-testid="capability-error-detail">{error || t('miscUi.capGuard.bannerFallback')}</span>
              </Notice>
              {retry(false)}
            </div>
          </Notice>
          {children}
        </div>
      );
    }
    return (
      <CapabilityState
        icon={AlertTriangle}
        iconTone="warn"
        title={t('miscUi.capGuard.errorTitle')}
        message={error || t('miscUi.capGuard.errorFallback')}
        testId="capability-error"
        action={
          <>
            {retry(true)}
            <StateLink href="/system?tab=patch">{t('miscUi.capGuard.patchLink')}</StateLink>
          </>
        }
      />
    );
  }

  // The role reason comes first: a page the role cannot use is never shown as an "Enterprise feature" in any edition.
  const leaf = leafForPath(pathname);
  if (access.role !== '' && leaf && leafDenial(leaf, access) === 'role') {
    const k = lockKeys('role', community, 'page');
    return (
      <CapabilityState
        icon={Lock}
        title={t(k.title)}
        message={t(k.message)}
        testId="capability-disabled"
        action={<StateLink href="/" variant="primary">{t('miscUi.capGuard.homeLink')}</StateLink>}
      />
    );
  }

  if (requiredCapability && !capabilityRuleAllows(requiredCapability, hasCapability)) {
    const k = lockKeys('capability', community, 'page');
    return (
      <CapabilityState
        icon={Lock}
        title={t(k.title)}
        message={t(k.message)}
        testId="capability-disabled"
        action={
          <>
            <StateLink href="/" variant="primary">{t('miscUi.capGuard.homeLink')}</StateLink>
            <StateLink href="/settings?tab=license">{t('miscUi.capGuard.licenseLink')}</StateLink>
          </>
        }
      />
    );
  }

  return <>{children}</>;
}
