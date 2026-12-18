// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useEffect, useState } from 'react';
import Link from 'next/link';
import { AlertTriangle } from 'lucide-react';
import { useI18n } from '@/i18n';
import { SkeletonPanel } from '@/components/ui/Skeleton';
import { useAuth } from '@/lib/auth';
import { useToast } from '@/components/ui/Toast';
import { Card } from '@/components/ui/Card';
import DataTable, { type Column } from '@/components/ui/DataTable';
import InfoHint from '@/components/ui/InfoHint';
import { Kpi, KpiRow } from '@/components/ui/Kpi';
import MetaList from '@/components/ui/MetaList';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import StatusBadge from '@/components/ui/StatusBadge';
import { FIT_BODY, FIT_FILL, FIT_PANEL, NoteBadge } from './Compact';
import { Btn, ErrorBox, Panel, Toggle, apiCallRaw, fmtTime, useApi } from '../shared';
import type { MfaPendingUser, MfaPolicyView } from './types';
import { authSourceLabel } from './labels';
import { useConfirm } from '../ConfirmModal';
import { fmtPct } from '@/lib/format';

type Level = 'none' | 'admins' | 'all';
const LEVELS: Level[] = ['none', 'admins', 'all'];

/**
 * Built-in two-step verification policy: on/off plus requirement level, coverage and the accounts without MFA.
 * Only the administrator changes it (same rule as the password policy). A policy that would lock out the administrator who saves it is
 * refused by the server and warned about here first: a requirement cannot be saved before MFA is on for your own account (SSO accounts
 * are exempt).
 */
export default function MfaTab({ canEdit }: { canEdit: boolean }) {
  const { t } = useI18n();
  const toast = useToast();
  const { user: me } = useAuth();
  const { confirm, dialog } = useConfirm();
  const { data, loading, error, reload } = useApi<MfaPolicyView>('/api/v1/assurance/identity/mfa-policy');
  const [enabled, setEnabled] = useState(true);
  const [required, setRequired] = useState<Level>('none');
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');

  useEffect(() => {
    if (!data) return;
    setEnabled(data.policy.enabled);
    setRequired((LEVELS as string[]).includes(data.policy.required) ? (data.policy.required as Level) : 'none');
  }, [data]);

  if (loading && !data) return <SkeletonPanel cards={4} rows={5} cols={5} testId="mfa-skeleton" />;
  if (error && !data) return <ErrorBox error={error} onRetry={reload} />;
  if (!data) return null;

  const dirty = enabled !== data.policy.enabled || required !== data.policy.required;
  // Server rule: refused when the policy also applies to the saving administrator (on + level other than none) and they have no MFA;
  // SSO accounts are exempt.
  const selfExempt = me?.auth_method === 'oidc';
  const locksSelf = enabled && required !== 'none' && !data.self_enrolled && !selfExempt;

  const save = async () => {
    // Turning MFA off reduces everyone's sign-in to the password alone, so it asks before saving.
    if (data.policy.enabled && !enabled) {
      const ok = await confirm({ title: t('mfa.tab.offConfirmTitle'), body: t('mfa.tab.offConfirmBody'), confirmLabel: t('mfa.tab.offConfirmOk') });
      if (!ok) return;
    }
    setBusy(true);
    setErr('');
    const r = await apiCallRaw('PUT', '/api/v1/assurance/identity/mfa-policy', { enabled, required });
    setBusy(false);
    if (!r.ok) {
      setErr(r.status === 409 ? t('mfa.tab.selfFirst') : r.json?.detail || r.json?.message || r.json?.error || `HTTP ${r.status}`);
      return;
    }
    toast(t('mfa.tab.saved'), 'success');
    void reload();
  };

  const levelShort: Record<Level, string> = {
    none: t('mfa.tab.reqShortNone'),
    admins: t('mfa.tab.reqShortAdmins'),
    all: t('mfa.tab.reqShortAll'),
  };
  const levelLabel: Record<Level, string> = {
    none: t('mfa.tab.requiredNone'),
    admins: t('mfa.tab.requiredAdmins'),
    all: t('mfa.tab.requiredAll'),
  };

  const columns: Column<MfaPendingUser>[] = [
    { key: 'username', header: t('mfa.tab.colUser'), render: (u) => <span className="font-medium">{u.username}</span> },
    { key: 'role', header: t('mfa.tab.colRole'), render: (u) => t(`assurance.role.${u.role}`) },
    { key: 'auth_source', header: t('mfa.tab.colSource'), render: (u) => authSourceLabel(u.auth_source) },
    {
      key: 'required',
      header: t('mfa.tab.colState'),
      render: (u) => (u.required ? <StatusBadge tone="warn" label={t('mfa.tab.statePrompted')} title={t('mfa.tab.willBePrompted')} /> : <StatusBadge tone="neutral" label={t('mfa.tab.optional')} />),
    },
  ];

  const enrolledPct = data.eligible > 0 ? Math.round((data.enrolled / data.eligible) * 100) : 0;
  const locked = !canEdit || !enabled;

  return (
    <div className={`grid grid-cols-1 xl:grid-cols-2 gap-3 xl:fit:grid-rows-[minmax(0,1fr)] ${FIT_FILL}`} data-testid="mfa-tab">
      {dialog}
      <div className="flex flex-col gap-3">
        <Card
          variant="setting"
          heading={
            <span className="inline-flex flex-wrap items-center gap-2">
              {t('mfa.tab.title')}
              <InfoHint text={t('mfa.tab.intro')} guide="integrations/mfa/" />
              {!canEdit && <NoteBadge tone="neutral" testId="mfa-policy-readonly" label={t('assurance.identity.ui85.readOnly')} text={t('mfa.tab.readOnly')} />}
            </span>
          }
          footer={
            canEdit ? (
              <Btn variant="primary" onClick={save} loading={busy} disabled={!dirty || locksSelf} testId="mfa-policy-save">
                {t('mfa.tab.save')}
              </Btn>
            ) : undefined
          }
        >
          {err && <ErrorBox error={err} />}
          {data.configured ? (
            data.policy.updated_by ? (
              <MetaList
                items={[
                  { label: t('mfa.tab.changedBy'), value: data.policy.updated_by },
                  { label: t('mfa.tab.changedAt'), value: fmtTime(data.policy.updated_at) },
                ]}
              />
            ) : null
          ) : (
            <NoteBadge tone="info" label={t('mfa.tab.defaultBadge')} text={t('mfa.tab.defaultNote')} />
          )}
          <div className="flex items-center gap-1" data-testid="mfa-policy-enabled" data-enabled={String(enabled)}>
            <Toggle checked={enabled} onChange={setEnabled} disabled={!canEdit} label={<span className="font-medium">{t('mfa.tab.enabled')}</span>} />
            <InfoHint text={t('mfa.tab.enabledHint')} />
          </div>
          <div className="space-y-1.5">
            <div className="flex items-center gap-1 text-xs font-medium text-muted">
              {t('mfa.tab.required')}
              <InfoHint
                text={
                  <span className="block space-y-1">
                    <span className="block">{t('mfa.tab.requiredHint')}</span>
                    {LEVELS.map((lv) => (
                      <span key={lv} className="block">
                        {levelLabel[lv]}
                      </span>
                    ))}
                  </span>
                }
              />
            </div>
            <SegmentedFilter
              label={t('mfa.tab.required')}
              value={required}
              onChange={(v) => setRequired(v as Level)}
              options={LEVELS.map((lv) => ({ id: lv, label: levelShort[lv], disabled: locked, testId: `mfa-required-${lv}` }))}
            />
          </div>
          {canEdit && locksSelf && (
            <div className="flex items-start gap-2 border-t border-border pt-2 text-sm text-foreground" role="alert" data-testid="mfa-lockout-hint">
              <AlertTriangle className="w-4 h-4 shrink-0 mt-0.5 text-warning" />
              <div className="space-y-1">
                <p>{t('mfa.tab.selfFirst')}</p>
                <Link href="/account/security" className="font-medium text-primary underline">
                  {t('mfa.tab.selfLink')}
                </Link>
              </div>
            </div>
          )}
        </Card>
        <p className="px-1 text-sm font-medium text-foreground">
          {t('mfa.tab.recoveryTitle')}
          <InfoHint text={t('mfa.tab.recoveryBody')} className="ml-1" />
        </p>
      </div>

      <div className={`flex flex-col gap-3 ${FIT_FILL}`}>
        <KpiRow className="shrink-0 grid-cols-2 md:grid-cols-4" testId="mfa-coverage">
          <Kpi compact label={t('mfa.tab.eligible')} value={data.eligible} />
          <Kpi compact label={t('mfa.tab.enrolled')} value={data.enrolled} sub={data.eligible > 0 ? fmtPct(enrolledPct, 0) : undefined} tone={data.eligible > 0 && data.enrolled === data.eligible ? 'success' : 'default'} />
          <Kpi
            compact
            label={t('mfa.tab.privilegedShort')}
            hint={t('mfa.tab.privileged')}
            value={data.privileged_enrolled}
            sub={t('mfa.tab.ofTotal', { n: data.privileged })}
            tone={data.privileged > 0 && data.privileged_enrolled === data.privileged ? 'success' : data.privileged > 0 ? 'warning' : 'default'}
          />
          <Kpi compact label={t('mfa.tab.exempt')} value={data.exempt_sso} tone="info" />
        </KpiRow>
        <Panel rule title={t('mfa.tab.pendingTitle')} className={FIT_PANEL} bodyClassName={`p-2 ${FIT_BODY}`}>
          <div data-testid="mfa-pending" data-total={data.pending_total}>
            <DataTable<MfaPendingUser> dense stickyHeader columns={columns} rows={data.pending_total === 0 ? [] : data.pending} rowKey={(u) => u.username} emptyTitle={t('mfa.tab.pendingNone')} />
            {data.pending_total > data.pending.length && <p className="px-3 pt-2 text-xs tabular-nums text-muted">{t('mfa.tab.pendingMore', { n: data.pending.length, total: data.pending_total })}</p>}
          </div>
        </Panel>
      </div>
    </div>
  );
}
