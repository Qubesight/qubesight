// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Assurance Center -> Entitlements. A data-source bar on top (state, Read now, Settings, CSV) and the tabs below: Accounts and roles |
// Privileged | Sensitive access | Changes. One screen: every tab fills the remaining height and its lists scroll inside their card.
// Readers: admin/analyst/dba/auditor; settings and Read now: admin only (the server checks too); CSV: admin or the reports:export permission.

import React, { useEffect, useState } from 'react';
import Link from 'next/link';
import { Database, KeyRound } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useAuth } from '@/lib/auth';
import { canonicalRole } from '@/lib/nav';
import EmptyState from '@/components/ui/EmptyState';
import { SkeletonTable } from '@/components/ui/Skeleton';
import { useConfigAccess } from '@/components/shell/useConfigAccess';
import { ErrorBox, PageShell, WithSuspense, useApi } from '@/components/assurance/shared';
import { HubBlocked, useHub } from '@/components/shell/HubShell';
import { TargetBar, exportUrl } from '@/components/assurance/entitlements/TargetBar';
import PrincipalsTab from '@/components/assurance/entitlements/PrincipalsTab';
import PrivilegedTab from '@/components/assurance/entitlements/PrivilegedTab';
import SensitiveTab from '@/components/assurance/entitlements/SensitiveTab';
import ChangesTab, { type ChangesFilter } from '@/components/assurance/entitlements/ChangesTab';
import { ENT_API, type EntTarget } from '@/components/assurance/entitlements/types';

function Inner() {
  const { t } = useI18n();
  const { user } = useAuth();
  const isAdmin = canonicalRole(user?.role) === 'admin';
  const canExport = useConfigAccess().can('reports:export');
  const hub = useHub('entitlements');
  const tab = hub.active;
  const [sel, setSel] = useState('');
  const [chf, setChf] = useState<ChangesFilter | null>(null);
  const list = useApi<{ items: EntTarget[]; can_edit: boolean }>(hub.blocked ? null : `${ENT_API}/targets`);
  const targets = list.data?.items || [];
  const target = targets.find((x) => x.id === sel) || targets.find((x) => x.supported) || targets[0];
  const running = !!target && (target.settings.running || target.last_run?.status === 'running');
  // The server runs the inventory in the background: poll the target list while a run is going so its state and counts move on.
  const reload = list.reload;
  useEffect(() => {
    if (!running) return;
    const id = window.setInterval(() => { void reload(); }, 4000);
    return () => window.clearInterval(id);
  }, [running, reload]);

  const hasSnap = !!target?.last_run && target.last_run.snapshot_run_id > 0;
  const view = tab === 'principals' ? 'principals' : tab === 'privileged' ? 'privileged' : tab === 'sensitive' ? 'sensitive' : 'changes';
  // Changes are kept across snapshots, so their CSV exists even before the first snapshot; the other views export the latest snapshot.
  const exportHref = canExport && target && (hasSnap || tab === 'changes')
    ? exportUrl(target.id, view, tab === 'changes' && chf ? { days: chf.days, severity: chf.severity, kind: chf.kind } : {})
    : null;
  // A finished run gives a new snapshot id: the open tab remounts and reads from it.
  const snapKey = `${target?.id || ''}:${target?.last_run?.snapshot_run_id || 0}`;

  let body: React.ReactNode = null;
  if (list.error) body = <ErrorBox error={list.error} onRetry={list.reload} />;
  else if (list.loading) body = <SkeletonTable rows={8} />;
  else if (!target) {
    body = (
      <EmptyState
        icon={Database}
        title={t('entitlements.noTargets')}
        action={<Link href="/assurance/sensitive?tab=sources" className="text-sm font-medium text-primary hover:underline">{t('entitlements.openSources')}</Link>}
      />
    );
  } else if (tab === 'changes') body = <ChangesTab key={target.id} target={target.id} onFilter={setChf} />;
  else if (!hasSnap) body = <EmptyState icon={KeyRound} title={t('entitlements.noSnapshot')} description={isAdmin ? t('entitlements.noSnapshotAdmin') : undefined} />;
  else if (tab === 'principals') body = <PrincipalsTab key={snapKey} target={target.id} />;
  else if (tab === 'privileged') body = <PrivilegedTab key={snapKey} target={target.id} />;
  else if (tab === 'sensitive') body = <SensitiveTab key={snapKey} target={target.id} canExport={canExport} />;

  return (
    <PageShell icon={KeyRound} title={t('entitlements.title')} subtitle={t('entitlements.subtitle')} info={t('entitlements.subtitleInfo')} subtitleOnce
      tabs={hub.tabs} active={tab} onTab={hub.setTab} fit>
      {(hub.blocked || hub.tabs.length === 0) && <HubBlocked reason={hub.reason} />}
      {!hub.blocked && hub.tabs.length > 0 && (
        <div className="flex flex-col gap-3 fit:flex-1 fit:min-h-0">
          {targets.length > 0 && (
            <TargetBar targets={targets} target={target} onTarget={setSel} canEdit={isAdmin && !!list.data?.can_edit} exportHref={exportHref} onChanged={() => { void list.reload(); }} />
          )}
          {body}
        </div>
      )}
    </PageShell>
  );
}

export default function EntitlementsPage() {
  return (
    <WithSuspense>
      <Inner />
    </WithSuspense>
  );
}
