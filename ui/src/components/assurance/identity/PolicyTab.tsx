// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useEffect, useState } from 'react';
import { useI18n } from '@/i18n';
import { useToast } from '@/components/ui/Toast';
import { Card } from '@/components/ui/Card';
import InfoHint from '@/components/ui/InfoHint';
import StatusBadge from '@/components/ui/StatusBadge';
import { Btn, ErrorBox, Field, NumInput, Panel, Toggle, apiCallRaw, useApi } from '../shared';
import type { PasswordPolicy, PolicyCheck } from './types';
import { IdentityFormSkeleton } from './Skeletons';
import { FIT_BODY, FIT_FILL, FIT_PANEL, NoteBadge, PolicyBaselineTable } from './Compact';

export default function PolicyTab({ canEdit }: { canEdit: boolean }) {
  const { t } = useI18n();
  const toast = useToast();
  const { data, loading, error, reload } = useApi<{ policy: PasswordPolicy; version?: string; configured: boolean; checks: PolicyCheck[]; defaults: PasswordPolicy }>('/api/v1/assurance/identity/password-policy');
  const [p, setP] = useState<PasswordPolicy | null>(null);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  useEffect(() => {
    if (data) setP(data.policy);
  }, [data]);
  if (loading && !data) return <IdentityFormSkeleton fields={9} testId="policy-skeleton" />;
  if (error && !data) return <ErrorBox error={error} onRetry={reload} />;
  if (!data || !p) return null;
  const set = (patch: Partial<PasswordPolicy>) => setP({ ...p, ...patch });
  const save = async () => {
    // Only the changed fields and the version that was read are sent: if the policy changed elsewhere meanwhile the server answers 409,
    // so nobody's change is silently undone.
    const changed = (Object.keys(p) as (keyof PasswordPolicy)[]).filter((k) => p[k] !== data.policy[k]);
    if (changed.length === 0) {
      toast(t('assurance.identity.policyNoChange'), 'info');
      return;
    }
    const body: Record<string, unknown> = Object.fromEntries(changed.map((k) => [k, p[k]]));
    if (data.version) body.version = data.version;
    setBusy(true);
    setErr('');
    const r = await apiCallRaw('PUT', '/api/v1/assurance/identity/password-policy', body);
    setBusy(false);
    if (r.status === 409) {
      setErr(t('assurance.identity.policyConflict'));
      void reload();
      return;
    }
    if (!r.ok) {
      setErr(r.json?.detail || r.json?.message || r.json?.error || `HTTP ${r.status}`);
      return;
    }
    toast(t('assurance.identity.policySaved'), 'success');
    void reload();
  };
  const num = (k: keyof PasswordPolicy, label: string, hint: string, min = 0, max = 999) => (
    <Field label={label} hint={hint}>
      <NumInput value={p[k] as number} min={min} max={max} disabled={!canEdit} onChange={(n) => set({ [k]: n } as Partial<PasswordPolicy>)} />
    </Field>
  );
  return (
    <div className={`grid grid-cols-1 xl:grid-cols-2 gap-3 xl:fit:grid-rows-[minmax(0,1fr)] ${FIT_FILL}`}>
      <Card
        variant="setting"
        testId="policy-form"
        className="self-start"
        heading={
          <span className="inline-flex flex-wrap items-center gap-2">
            {t('assurance.identity.policyTitle')}
            {data.configured ? (
              <StatusBadge tone="ok" label={t('assurance.identity.ui85.policySaved')} />
            ) : (
              <NoteBadge tone="info" label={t('assurance.identity.ui85.policyDefault')} text={t('assurance.identity.policyDefault')} />
            )}
            {!canEdit && <NoteBadge tone="neutral" label={t('assurance.identity.ui85.readOnly')} text={t('assurance.identity.policyReadOnly')} />}
          </span>
        }
        footer={
          canEdit ? (
            <>
              <Btn onClick={() => setP(data.defaults)}>{t('assurance.identity.policyReset')}</Btn>
              <Btn variant="primary" onClick={save} loading={busy}>
                {t('assurance.common.save')}
              </Btn>
            </>
          ) : undefined
        }
      >
        {err && <ErrorBox error={err} />}
        <h4 className="text-xs font-medium text-muted">{t('assurance.identity.pGroupPassword')}</h4>
        <div className="grid grid-cols-2 md:grid-cols-3 gap-3">
          {num('min_length', t('assurance.identity.pMinLength'), t('assurance.identity.pMinLengthHint'), 8, 128)}
          {num('min_classes', t('assurance.identity.pMinClasses'), t('assurance.identity.pMinClassesHint'), 1, 4)}
          {num('history_count', t('assurance.identity.pHistory'), t('assurance.identity.pHistoryHint'), 0, 24)}
          {num('max_age_days', t('assurance.identity.pMaxAge'), t('assurance.identity.pMaxAgeHint'), 0, 730)}
          {num('min_age_hours', t('assurance.identity.pMinAge'), t('assurance.identity.pMinAgeHint'), 0, 720)}
        </div>
        <div className="flex flex-col gap-2">
          <Toggle checked={p.deny_username} onChange={(b) => set({ deny_username: b })} disabled={!canEdit} label={t('assurance.identity.pDenyUsername')} />
          <Toggle checked={p.deny_common} onChange={(b) => set({ deny_common: b })} disabled={!canEdit} label={t('assurance.identity.pDenyCommon')} />
          <span className="inline-flex items-center gap-1">
            <Toggle checked={p.enforce_on_login} onChange={(b) => set({ enforce_on_login: b })} disabled={!canEdit} label={t('assurance.identity.pEnforceLogin')} />
            <InfoHint text={t('assurance.identity.pEnforceHint')} />
          </span>
        </div>
        <h4 className="border-t border-border pt-3 text-xs font-medium text-muted">{t('assurance.identity.pGroupSession')}</h4>
        <div className="grid grid-cols-2 md:grid-cols-4 gap-3">
          {num('lockout_threshold', t('assurance.identity.pLockoutN'), t('assurance.identity.pLockoutNHint'), 0, 50)}
          {num('lockout_minutes', t('assurance.identity.pLockoutMin'), t('assurance.identity.pLockoutMinHint'), 1, 1440)}
          {num('idle_timeout_minutes', t('assurance.identity.pIdle'), t('assurance.identity.pIdleHint'), 0, 480)}
          {num('session_max_hours', t('assurance.identity.pSessionMax'), t('assurance.identity.pSessionMaxHint'), 0, 168)}
        </div>
      </Card>
      <Panel rule title={t('assurance.identity.policyBaseline')} info={t('assurance.identity.policyBaselineHint')} className={FIT_PANEL} bodyClassName={`p-2 ${FIT_BODY}`}>
        <PolicyBaselineTable checks={data.checks} testId="policy-baseline" />
      </Panel>
    </div>
  );
}
