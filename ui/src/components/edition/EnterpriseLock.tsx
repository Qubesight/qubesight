// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Lock card shown in Community in place of an Enterprise-only section. The server closes the same endpoints with 501 capability_disabled;
// this card tells the user why and the way to the edition comparison (lib/capabilities, Settings -> License).

import Link from 'next/link';
import { Lock } from 'lucide-react';
import { useI18n } from '@/i18n';

export function EnterpriseBadge({ className = '' }: { className?: string }) {
  const { t } = useI18n();
  return (
    <span lang="en" className={`inline-flex items-center gap-1 text-xs font-medium text-primary ${className}`}>
      <Lock className="w-3 h-3" aria-hidden="true" />
      {t('edition.badge')}
    </span>
  );
}

export default function EnterpriseLock({ feature, compact = false }: { feature: string; compact?: boolean }) {
  const { t } = useI18n();
  return (
    <div
      data-testid="enterprise-lock"
      className={`rounded-lg border border-border bg-surface ${compact ? 'px-3 py-2.5' : 'px-4 py-4'} flex items-start gap-3`}
    >
      <Lock className="w-4 h-4 mt-0.5 shrink-0 text-primary" aria-hidden="true" />
      <div className="space-y-1 min-w-0">
        <p className="text-sm font-medium text-foreground flex items-center gap-2">
          {t('edition.lockTitle')} <EnterpriseBadge />
        </p>
        <p className="text-xs text-muted">{t('edition.lockBody', { feature })}</p>
        <Link href="/settings?tab=license" className="inline-block text-xs font-medium text-primary hover:underline">
          {t('edition.lockCta')} →
        </Link>
      </div>
    </div>
  );
}
