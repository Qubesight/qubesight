// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useCallback, useEffect, useRef, useState } from 'react';
import Link from 'next/link';
import { useRouter, useSearchParams } from 'next/navigation';
import { AlertTriangle, KeyRound, LifeBuoy, LogOut, ShieldCheck, ShieldOff, Smartphone } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useAuth } from '@/lib/auth';
import { safeRedirect } from '@/lib/safeRedirect';
import { fmtTime } from '@/lib/format';
import { mfaApi, mfaErrorMessage, type MfaStatus } from '@/lib/mfaApi';
import { ErrorBox, PageShell, Panel, WithSuspense } from '@/components/assurance/shared';
import Button from '@/components/ui/Button';
import MetaList from '@/components/ui/MetaList';
import Notice from '@/components/ui/Notice';
import StatusBadge from '@/components/ui/StatusBadge';
import { SkeletonPanelFrame, SkeletonRows } from '@/components/ui/Skeleton';
import InfoHint from '@/components/ui/InfoHint';
import MfaEnroll from '@/components/account/MfaEnroll';
import ReauthForm from '@/components/account/ReauthForm';
import RecoveryCodes from '@/components/account/RecoveryCodes';
import AppearanceSettings from '@/components/ui/AppearanceSettings';

type Mode = 'idle' | 'enroll' | 'replace';
type Action = null | 'regenerate' | 'disable';

const LOW_RECOVERY = 2;

/** One row of the Manage list: label with an (i) explanation, the action button, and the inline re-auth form when open. */
function ManageRow({ label, hint, visibleHint, hintTestId, action, children }: { label: string; hint?: string; visibleHint?: string; hintTestId?: string; action: React.ReactNode; children?: React.ReactNode }) {
  return (
    <li className="space-y-3 py-3 first:pt-0 last:pb-0">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="min-w-[200px] flex-1">
          <p className="flex items-center gap-1 text-sm font-medium text-foreground">
            {label}
            {hint && <InfoHint text={hint} side="top" />}
          </p>
          {visibleHint && <p className="text-xs text-muted" data-testid={hintTestId}>{visibleHint}</p>}
        </div>
        {action}
      </div>
      {children}
    </li>
  );
}

function SecurityInner() {
  const { t } = useI18n();
  const router = useRouter();
  const sp = useSearchParams();
  const { user, checkAuth, logout } = useAuth();
  const gated = !!user?.mfa_enrollment_required;
  const redirectTo = safeRedirect(sp.get('redirect'));

  const [status, setStatus] = useState<MfaStatus | null>(null);
  const [loadError, setLoadError] = useState('');
  const [mode, setMode] = useState<Mode>('idle');
  const [action, setAction] = useState<Action>(null);
  const [busy, setBusy] = useState(false);
  const [actionError, setActionError] = useState('');
  const [newCodes, setNewCodes] = useState<string[] | null>(null);
  const [flash, setFlash] = useState('');
  const autoOpened = useRef(false);

  // After a recovery-code sign-in ("?notice=recovery&left=N") the notice is read once and removed from the URL so a reload does not repeat it.
  const [recoveryLeft] = useState<number | null>(() => {
    if (sp.get('notice') !== 'recovery') return null;
    const n = Number(sp.get('left'));
    return Number.isFinite(n) && n >= 0 ? n : 0;
  });
  useEffect(() => {
    if (recoveryLeft === null || typeof window === 'undefined') return;
    const u = new URL(window.location.href);
    u.searchParams.delete('notice');
    u.searchParams.delete('left');
    window.history.replaceState(null, '', u.pathname + u.search + u.hash);
  }, [recoveryLeft]);

  const load = useCallback(async () => {
    const r = await mfaApi.status();
    if (!r.ok) {
      setLoadError(mfaErrorMessage(t, r));
      return;
    }
    setStatus(r.data);
    setLoadError('');
  }, [t]);

  useEffect(() => {
    void load();
    // load once on mount; actions reload explicitly
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  // When policy requires MFA for this account and none is set up, the wizard opens by itself.
  useEffect(() => {
    if (!status || autoOpened.current) return;
    if (status.policy_enabled && !status.exempt && !status.enrolled && (status.enrollment_required || gated)) {
      autoOpened.current = true;
      setMode('enroll');
    }
  }, [status, gated]);

  const finishEnroll = async ({ replaced }: { replaced: boolean }) => {
    const wasGated = gated;
    // Refreshing the session lifts the enrolment gate, which swaps the shell and remounts this page, so checkAuth runs only after the user
    // confirmed the recovery codes were saved (this call).
    await checkAuth();
    setMode('idle');
    setFlash(replaced ? t('mfa.account.enroll.replacedTitle') : t('mfa.account.enroll.enabledTitle'));
    await load();
    if (wasGated || sp.get('required') === '1' || sp.get('redirect')) {
      router.replace(redirectTo === '/account/security' ? '/' : redirectTo);
    }
  };

  const regenerate = async (password: string, code: string) => {
    setBusy(true);
    setActionError('');
    const r = await mfaApi.regenerate(password, code);
    setBusy(false);
    if (!r.ok) {
      setActionError(mfaErrorMessage(t, r));
      return;
    }
    setAction(null);
    setNewCodes(r.data.recovery_codes);
  };

  const disable = async (password: string, code: string) => {
    setBusy(true);
    setActionError('');
    const r = await mfaApi.disable(password, code);
    setBusy(false);
    if (!r.ok) {
      setActionError(mfaErrorMessage(t, r));
      if (r.code === 'mfa_required_for_account') await load(); // policy may have become mandatory meanwhile
      return;
    }
    setAction(null);
    setFlash(t('mfa.account.manage.disabledDone'));
    await load();
  };

  const openAction = (a: Exclude<Action, null>) => {
    setActionError('');
    setFlash('');
    setAction((cur) => (cur === a ? null : a));
  };

  const canManage = !!status && status.policy_enabled && !status.exempt;
  const needsEnroll = !!status && canManage && !status.enrolled;
  const lowCodes = !!status?.enrolled && status.recovery_codes_remaining <= LOW_RECOVERY;
  // No empty body strip when the status card has nothing to show (MFA off, no notice, wizard open).
  const statusHasBody = !!status && (status.exempt || !status.policy_enabled || (needsEnroll && (status.enrollment_required || gated || mode === 'idle')) || (canManage && status.enrolled));

  const stateBadge = !status ? null : status.exempt ? (
    <StatusBadge tone="info" label="SSO" />
  ) : status.enrolled ? (
    <span data-testid="mfa-state" data-state="on"><StatusBadge tone="ok" icon={ShieldCheck} label={t('mfa.account.status.on')} /></span>
  ) : (
    <span data-testid="mfa-state" data-state="off"><StatusBadge tone="neutral" icon={ShieldOff} label={t('mfa.account.status.off')} /></span>
  );

  return (
    <PageShell
      icon={ShieldCheck}
      title={t('mfa.account.title')}
      subtitle={t('mfa.account.subtitle')}
      info={t('mfa.account.info')}
      guide="using/account/"
      actions={
        gated ? (
          <Button variant="secondary" size="md" icon={<LogOut className="h-3.5 w-3.5" />} onClick={() => void logout()} data-testid="mfa-logout">
            {t('sidebarX.user.logout')}
          </Button>
        ) : undefined
      }
    >
      <div
        className={`grid w-full items-start gap-4 ${gated ? 'mx-auto max-w-2xl' : 'lg:grid-cols-2'}`}
        data-testid="mfa-account-page"
        data-enrolled={status ? String(status.enrolled) : ''}
      >
        <div className="min-w-0 space-y-4">
          {flash && (
            <Notice tone="ok" role="status" testId="mfa-flash">
              <span className="font-medium">{flash}</span>
            </Notice>
          )}

          {recoveryLeft !== null && (
            <Notice variant="strip" tone="warn" testId="mfa-recovery-notice" state="recovery-used">
              <Notice tone="warn" icon={LifeBuoy} role="status">
                <span className="block font-medium">{t('mfa.account.status.recoveryUsedTitle')}</span>
                <span className="block text-muted">{t('mfa.account.status.recoveryUsedBody', { n: recoveryLeft })}</span>
              </Notice>
            </Notice>
          )}

          {loadError && <ErrorBox error={loadError} onRetry={() => void load()} />}
          {!status && !loadError && <SkeletonPanelFrame><SkeletonRows rows={3} cols={2} /></SkeletonPanelFrame>}

          {status && (
            <Panel title={t('mfa.account.status.title')} bodyClassName={statusHasBody ? 'p-4' : 'hidden'} actions={stateBadge}>
              <div className="space-y-3">
                {status.exempt && (
                  <Notice tone="info" role="status" testId="mfa-exempt">
                    {t('mfa.account.status.exemptTitle')}
                    <InfoHint text={t('mfa.account.status.exemptBody')} side="top" className="ml-1" />
                  </Notice>
                )}
                {!status.exempt && !status.policy_enabled && (
                  <Notice tone="info" role="status" testId="mfa-policy-off">
                    {t('mfa.account.status.policyOffTitle')}
                    <InfoHint text={t('mfa.account.status.policyOffBody')} side="top" className="ml-1" />
                  </Notice>
                )}
                {needsEnroll && (status.enrollment_required || gated) && (
                  <Notice tone="warn" icon={AlertTriangle} role="status" testId="mfa-required-banner">
                    {t('mfa.account.status.requiredNeeded')}
                  </Notice>
                )}
                {canManage && status.enrolled && status.required_for_you && (
                  <Notice tone="info" role="status" testId="mfa-required-note">
                    {t('mfa.account.status.required')}
                  </Notice>
                )}
                {canManage && lowCodes && (
                  <Notice tone="warn" icon={AlertTriangle} role="status" testId="mfa-recovery-low">
                    {t('mfa.account.status.recoveryLow')}
                  </Notice>
                )}
                {canManage && status.enrolled && (
                  <MetaList
                    items={[
                      { label: t('mfa.account.status.since'), value: fmtTime(status.enrolled_at) },
                      { label: t('mfa.account.status.recoveryLeft'), value: <span data-testid="mfa-recovery-left">{status.recovery_codes_remaining}</span> },
                    ]}
                  />
                )}
                {needsEnroll && mode === 'idle' && (
                  <Button variant="primary" icon={<Smartphone className="h-3.5 w-3.5" />} onClick={() => { setFlash(''); setMode('enroll'); }} data-testid="mfa-start">
                    {t('mfa.account.enroll.start')}
                  </Button>
                )}
              </div>
            </Panel>
          )}

          {status && canManage && mode !== 'idle' && (
            <Panel title={mode === 'replace' ? t('mfa.account.manage.replace') : t('mfa.account.enroll.start')}>
              <MfaEnroll
                replacing={mode === 'replace'}
                account={user?.username}
                canCancel={!gated}
                onCancel={() => setMode('idle')}
                onFinished={finishEnroll}
              />
            </Panel>
          )}

          {status && canManage && status.enrolled && mode === 'idle' && newCodes && (
            <Panel>
              <RecoveryCodes
                codes={newCodes}
                account={user?.username}
                title={t('mfa.account.manage.regenerated')}
                finishLabel={t('mfa.account.enroll.finish')}
                onFinish={async () => {
                  setNewCodes(null);
                  await load();
                }}
              />
            </Panel>
          )}

          {status && canManage && status.enrolled && mode === 'idle' && !newCodes && (
            <Panel title={t('mfa.account.manage.title')}>
              <ul className="divide-y divide-border" data-testid="mfa-manage">
                <ManageRow
                  label={t('mfa.account.manage.replace')}
                  hint={t('mfa.account.manage.replaceHint')}
                  action={
                    <Button variant="secondary" icon={<Smartphone className="h-3.5 w-3.5" />} onClick={() => { setAction(null); setFlash(''); setMode('replace'); }} data-testid="mfa-replace">
                      {t('mfa.account.manage.replace')}
                    </Button>
                  }
                />
                <ManageRow
                  label={t('mfa.account.manage.regenerate')}
                  hint={t('mfa.account.manage.regenerateHint')}
                  action={
                    <Button variant="secondary" icon={<KeyRound className="h-3.5 w-3.5" />} onClick={() => openAction('regenerate')} data-testid="mfa-regenerate">
                      {t('mfa.account.manage.regenerate')}
                    </Button>
                  }
                >
                  {action === 'regenerate' && (
                    <ReauthForm needCode submitLabel={t('mfa.account.manage.run')} busy={busy} error={actionError} onSubmit={(p, c) => void regenerate(p, c)} onCancel={() => setAction(null)} testId="mfa-regen" />
                  )}
                </ManageRow>
                <ManageRow
                  label={t('mfa.account.manage.disable')}
                  visibleHint={status.required_for_you ? t('mfa.account.manage.disableBlocked') : t('mfa.account.manage.disableHint')}
                  hintTestId="mfa-disable-hint"
                  action={
                    <Button variant="danger" disabled={status.required_for_you} icon={<ShieldOff className="h-3.5 w-3.5" />} onClick={() => openAction('disable')} data-testid="mfa-disable">
                      {t('mfa.account.manage.disable')}
                    </Button>
                  }
                >
                  {action === 'disable' && !status.required_for_you && (
                    <ReauthForm needCode tone="danger" submitLabel={t('mfa.account.manage.disable')} busy={busy} error={actionError} onSubmit={(p, c) => void disable(p, c)} onCancel={() => setAction(null)} testId="mfa-dis" />
                  )}
                </ManageRow>
              </ul>
            </Panel>
          )}
        </div>

        {!gated && (
          <div className="min-w-0 space-y-4">
            {/* An account signed in through the identity provider (SSO) has no local password. */}
            {!status?.exempt && (
              <Panel title={t('mfa.account.password.title')}>
                <div className="flex flex-wrap items-center justify-between gap-3" data-testid="account-password">
                  <p className="min-w-[200px] flex-1 text-sm text-muted">{t('mfa.account.password.hint')}</p>
                  <Link
                    href="/change-password"
                    className="inline-flex h-control-md items-center gap-2 rounded-md border border-border-strong px-3 text-sm font-medium text-foreground transition-colors hover:bg-surface-2"
                    data-testid="account-change-password"
                  >
                    <KeyRound className="h-3.5 w-3.5" />
                    {t('assurance.auth.changeLink')}
                  </Link>
                </div>
              </Panel>
            )}
            <Panel title={t('sidebarX.appearance.title')} info={t('sidebarX.appearance.info')}>
              <AppearanceSettings idPrefix="account" />
            </Panel>
          </div>
        )}
      </div>
    </PageShell>
  );
}

export default function AccountSecurityPage() {
  return (
    <WithSuspense>
      <SecurityInner />
    </WithSuspense>
  );
}
