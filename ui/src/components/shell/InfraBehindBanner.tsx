// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useCallback, useEffect, useState } from 'react';
import Link from 'next/link';
import { fetchWithRetry } from '@/lib/api';
import { useI18n } from '@/i18n';
import { useAuth } from '@/lib/auth';
import { roleMayRead } from '@/lib/roleReads';
import Notice from '@/components/ui/Notice';

// GET /api/v1/admin/infra-update/summary (control plane: infra_notice.go, infraSummaryBody). The text is built by the server in both languages
// from the services that are behind the release; the banner only shows it.
interface InfraSummary {
  known?: boolean;
  active?: boolean;
  names?: string[];
  tr?: string;
  en?: string;
  actionable?: boolean;
}

const POLL_MS = 5 * 60_000;

/**
 * Standing notice for administrators while an infrastructure service (log database, Redpanda, Vector, assistant, ...) runs behind the version
 * this release ships (docs/plans/INFRA_UPGRADE_MECHANISM.md). It has no dismiss button: it disappears only when the last service is current.
 * Community and Enterprise show it alike; the server decides what is behind. Other roles never ask (the endpoint is administrator only).
 */
export default function InfraBehindBanner() {
  const { t, locale } = useI18n();
  const { user } = useAuth();
  const canRead = roleMayRead(user?.role, ['admin']);
  const [st, setSt] = useState<InfraSummary | null>(null);
  const load = useCallback(async () => {
    if (!canRead) return;
    if (typeof document !== 'undefined' && document.hidden) return;
    try {
      const res = await fetchWithRetry<InfraSummary>('/api/v1/admin/infra-update/summary', { maxRetries: 1, useCache: false });
      if (res.ok && res.data) setSt(res.data);
    } catch {
      /* the banner is a helper: when the state cannot be read nothing is shown */
    }
  }, [canRead]);
  useEffect(() => {
    void load();
    const id = setInterval(load, POLL_MS);
    return () => clearInterval(id);
  }, [load]);

  if (!canRead || !st || !st.known || !st.active) return null;
  const text = (locale === 'en' ? st.en : st.tr) || st.en || st.tr || '';
  return (
    <Notice variant="strip" tone="warn" role="status" testId="infra-behind-banner" className="mx-4 mt-3 lg:mx-6">
      <div className="flex items-start gap-3">
        <div className="min-w-0 flex-1">
          <span className="block font-medium">{t('infraUpdate.banner.title')}</span>
          <span className="block text-muted">{text}</span>
        </div>
        <Link
          href="/system?tab=patch"
          className="inline-flex h-control-sm shrink-0 items-center rounded-md border border-border-strong px-3 text-xs font-medium text-foreground hover:bg-surface-2"
        >
          {t('infraUpdate.banner.cta')}
        </Link>
      </div>
    </Notice>
  );
}
