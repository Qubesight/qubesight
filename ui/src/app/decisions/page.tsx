// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useEffect } from 'react';
import Link from 'next/link';
import { ArrowLeft } from 'lucide-react';
import { DecisionIcon } from '@/components/icons/DecisionIcon';
import { usePathname, useRouter, useSearchParams } from 'next/navigation';
import { useI18n } from '@/i18n';
import { PageShell, WithSuspense } from '@/components/shell/PageShell';
import { HubBlocked } from '@/components/shell/HubShell';
import { useAccess } from '@/components/shell/useAccess';
import { leafDenial, leafVisible, navLeaf } from '@/lib/nav';
import { useDecisionCounts } from '@/lib/useDecisionCounts';
import DecisionCenter from '@/components/decisions/DecisionCenter';
import DecisionsPanel from '@/components/orchestration/DecisionsPanel';
import { DECISION_SOURCES } from '@/components/orchestration/types';

// Decision Center: ONE page. Without a query it is today's summary plus the list of things to check. /decisions?source=<source> is the sub-view where
// the proposals of that source are approved or rejected (the summary is hidden, a back link replaces the list). The gate is in lib/nav.ts ('decisions').
function Inner() {
  const { t } = useI18n();
  const access = useAccess();
  const router = useRouter();
  const pathname = usePathname();
  const sp = useSearchParams();
  const counts = useDecisionCounts();
  const leaf = navLeaf('decisions');
  const open = !!leaf && leafVisible(leaf, access);
  const raw = sp.get('source') || '';
  const source = (DECISION_SOURCES as readonly string[]).includes(raw) ? raw : '';
  // Old links carry ?tab= (redirects forward it); there are no tabs any more, so it is dropped.
  const hasTab = sp.has('tab');
  useEffect(() => {
    if (!hasTab) return;
    const p = new URLSearchParams(sp.toString());
    p.delete('tab');
    const q = p.toString();
    router.replace(q ? `${pathname}?${q}` : pathname);
  }, [hasTab, sp, pathname, router]);
  return (
    <PageShell icon={DecisionIcon} title={t('decisions.title')} subtitle={t('decisions.subtitle')} info={t('decisions.info')} fit>
      {!open ? (
        <HubBlocked reason={leaf ? leafDenial(leaf, access) ?? 'capability' : 'capability'} />
      ) : source ? (
        <div className="flex min-h-0 flex-1 flex-col gap-3" data-testid="decisions-source-view">
          <Link href="/decisions" className="inline-flex w-fit items-center gap-1.5 text-sm font-medium text-primary hover:underline" data-testid="decisions-back">
            <ArrowLeft className="h-4 w-4" aria-hidden="true" />
            {t('decisions.back')}
          </Link>
          <DecisionsPanel source={source} onChanged={() => void counts.reload()} />
        </div>
      ) : (
        <DecisionCenter />
      )}
    </PageShell>
  );
}

export default function DecisionsPage() {
  return (
    <WithSuspense>
      <Inner />
    </WithSuspense>
  );
}
