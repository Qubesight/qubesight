// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import { loginErrorText } from '@/lib/loginErrors';
import React, { useEffect, useState } from 'react';
import { useRouter } from 'next/navigation';
import Link from 'next/link';
import { ShieldCheck, ArrowRight, Fingerprint } from 'lucide-react';
import { CubeLoader } from '@/components/ui/CubeLoader';
import { useAuth, type LoginResult, type MfaChallenge } from '@/lib/auth';
import { useI18n, translateIn } from '@/i18n';
import { safeRedirect } from '@/lib/safeRedirect';
import MfaStep from '@/components/auth/MfaStep';
import LoginShowcase from '@/components/auth/LoginShowcase';
import InfoHint from '@/components/ui/InfoHint';
import Stepper from '@/components/ui/Stepper';
import Notice from '@/components/ui/Notice';
import StatusBadge from '@/components/ui/StatusBadge';

// SSO state: the sign-in page reads only the narrow public status endpoint (enabled, name on the button). 401/404/405: the server version
// does not know the SSO flow.
type SsoStatus = 'loading' | 'enabled' | 'disabled' | 'unsupported';

const SSO_ERROR_CODES = new Set([
  'not_configured', 'provider_unreachable', 'state_mismatch', 'provider_error', 'access_denied', 'token_exchange_failed', 'invalid_id_token',
  'no_role', 'account_disabled', 'username_conflict', 'rate_limited', 'probe_forbidden', 'internal_error',
]);

const NO_PARAMS = new URLSearchParams();

function LoginForm() {
  const { t, locale } = useI18n();
  // The brand tagline uses the form's language (chosen language, else the installation's), never the browser language.
  // It is ready at the first paint (not filled by an effect), so the brand panel does not grow and shift after rendering.
  const tagline = translateIn(locale, 'login.brand.tagline');
  const steps = { monitor: translateIn(locale, 'login.brand.stepMonitor'), detect: translateIn(locale, 'login.brand.stepDetect'), respond: translateIn(locale, 'login.brand.stepRespond') };
  const [username, setUsername] = useState('');
  const [password, setPassword] = useState('');
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  // Correct password on an account with MFA: no session yet; the second step (code) is pending.
  const [mfa, setMfa] = useState<MfaChallenge | null>(null);
  const { login } = useAuth();
  const router = useRouter();
  // The query (?redirect, ?reason, ?sso_error) is read after mount: useSearchParams + Suspense would turn the first paint into a centred
  // skeleton that shifts when the form arrives. The page comes from the server with its real layout.
  const [query, setQuery] = useState<URLSearchParams | null>(null);
  // Only in-app paths are accepted: ?redirect=https://evil.example must not send the signed-in user away (open redirect).
  const searchParams = query ?? NO_PARAMS;
  const redirectPath = safeRedirect(searchParams.get('redirect'));

  // Error code from the identity provider (?sso_error=...): taken once and removed from the address bar (no repeat on reload).
  const [ssoErrorCode, setSsoErrorCode] = useState<string | null>(null);
  const [ssoStatus, setSsoStatus] = useState<SsoStatus>('loading');
  const [ssoProvider, setSsoProvider] = useState('');
  const [showSsoHelp, setShowSsoHelp] = useState(false);
  const [ssoBusy, setSsoBusy] = useState(false);

  useEffect(() => {
    const q = new URLSearchParams(window.location.search);
    setQuery(q);
    const code = q.get('sso_error');
    if (code) {
      setSsoErrorCode(code);
      if (code === 'not_configured') setShowSsoHelp(true);
    }
  }, []);

  useEffect(() => {
    if (!ssoErrorCode || typeof window === 'undefined') return;
    const u = new URL(window.location.href);
    u.searchParams.delete('sso_error');
    window.history.replaceState(null, '', u.pathname + u.search + u.hash);
  }, [ssoErrorCode]);

  // Coming back from the provider with the browser's back button restores the page from bfcache: do not stay stuck in "redirecting".
  useEffect(() => {
    const onShow = (e: PageTransitionEvent) => {
      if (e.persisted) {
        setSsoBusy(false);
        setLoading(false);
      }
    };
    window.addEventListener('pageshow', onShow);
    return () => window.removeEventListener('pageshow', onShow);
  }, []);

  useEffect(() => {
    let alive = true;
    const done = (st: SsoStatus, provider = '') => {
      if (!alive) return;
      setSsoStatus(st);
      setSsoProvider(provider);
    };
    fetch('/api/v1/auth/sso/status', { credentials: 'include', headers: { Accept: 'application/json' } })
      .then(async (res) => {
        if ([401, 404, 405].includes(res.status)) return done('unsupported');
        if (!res.ok) return done('disabled');
        const j = await res.json().catch(() => null);
        if (!j || j.supported !== true) return done('unsupported');
        return j.enabled ? done('enabled', typeof j.provider_name === 'string' ? j.provider_name : '') : done('disabled');
      })
      .catch(() => done('disabled'));
    return () => {
      alive = false;
    };
  }, []);

  // Sign-in page info (public, narrow endpoint): the installation's edition (badge; from the licence) and a first sign-in hint saying where
  // the generated passwords are when they live outside the server (AWS Secrets Manager, Azure Key Vault). The hint comes only while the
  // install admin has never changed the password. Without the endpoint (older server) or an unknown edition no badge is shown.
  const [edition, setEdition] = useState('');
  const [firstLoginHint, setFirstLoginHint] = useState('');
  useEffect(() => {
    let alive = true;
    fetch('/api/v1/auth/login-info', { credentials: 'include', headers: { Accept: 'application/json' } })
      .then((res) => (res.ok ? res.json() : null))
      .then((j) => {
        if (!alive || !j) return;
        if (j.edition === 'community' || j.edition === 'enterprise') setEdition(j.edition);
        if (typeof j.first_login_hint === 'string') setFirstLoginHint(j.first_login_hint);
      })
      .catch(() => undefined);
    return () => {
      alive = false;
    };
  }, []);

  const ssoErrorMessage = ssoErrorCode ? t(`sso.login.errors.${SSO_ERROR_CODES.has(ssoErrorCode) ? ssoErrorCode : 'generic'}`) : null;

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!username.trim() || !password) {
      setError(t('login.errors.missingCredentials'));
      return;
    }

    setLoading(true);
    setError(null);

    const res = await login(username.trim(), password);

    if (res.ok) {
      // The spinner turns until the target page opens (this component unmounts); stopping early would look like an unpressed button.
      finishLogin(res);
      return;
    }
    setLoading(false);
    if (res.mfa) {
      setPassword(''); // the password must not stay in memory; the second step uses only the one-time token
      setMfa(res.mfa);
    } else {
      setError(loginErrorText(res, t, 'login.errors.authFailed'));
    }
  };

  // After sign-in: to account security when MFA enrolment is required or a recovery code was used, else to the requested page.
  const finishLogin = (res: LoginResult) => {
    const back = redirectPath && redirectPath !== '/' ? `&redirect=${encodeURIComponent(redirectPath)}` : '';
    if (res.mfaEnrollmentRequired) {
      router.push(`/account/security?required=1${back}`);
    } else if (typeof res.recoveryCodesRemaining === 'number') {
      router.push(`/account/security?notice=recovery&left=${res.recoveryCodesRemaining}${back}`);
    } else {
      router.push(redirectPath);
    }
  };

  const leaveMfaStep = (message?: string) => {
    setMfa(null);
    setError(message || null);
  };

  // With SSO enabled the browser goes to the identity provider; otherwise the button opens the setup steps, not a raw API answer.
  const handleSSOLogin = () => {
    if (ssoStatus === 'enabled') {
      setSsoBusy(true);
      const ret = redirectPath && redirectPath !== '/' ? `?return=${encodeURIComponent(redirectPath)}` : '';
      window.location.href = `/api/v1/auth/oidc/authorize${ret}`;
      return;
    }
    setShowSsoHelp((v) => !v);
  };

  const ssoLabel =
    ssoStatus === 'loading'
      ? t('sso.login.checking')
      : ssoBusy
        ? t('sso.login.redirecting')
        : ssoStatus === 'enabled' && ssoProvider
          ? t('sso.login.button', { name: ssoProvider })
          : t('sso.login.buttonGeneric');

  return (
    <div className="min-h-screen w-full flex bg-background">
      {/* Brand panel (desktop). */}
      <LoginShowcase tagline={tagline} steps={steps} />
      {/* Sign-in column (a single centred column on narrow screens). */}
      <div className="w-full lg:w-[480px] xl:w-[540px] lg:shrink-0 flex items-center justify-center p-4 sm:p-8">
      <div className="w-full max-w-md space-y-6">
        {/* Brand header (narrow screens only; the brand panel shows it on desktop) */}
        <div className="space-y-1 lg:hidden">
          <h1 className="text-2xl font-semibold tracking-tight text-foreground">QubeSight</h1>
          <p className="text-sm text-muted">{tagline}</p>
        </div>

        {/* Sign-in card */}
        <div className="space-y-5">
          <div className="flex items-baseline justify-between pb-3 border-b border-border-strong">
            <h2 className="text-lg font-semibold text-foreground">
              {t('login.card.title')}
            </h2>
            {/* Edition badge from the licence (login-info); hidden when unknown. */}
            {edition && (
              <span data-testid="login-edition" data-edition={edition}>
                <StatusBadge tone={edition === 'enterprise' ? 'info' : 'neutral'} dot={false} size="sm" label={t(edition === 'enterprise' ? 'edition.colEnterprise' : 'edition.colCommunity')} />
              </span>
            )}
          </div>

          {!error && searchParams.get('reason') === 'idle' && (
            <Notice variant="strip" tone="warn" testId="login-idle">
              <Notice tone="warn" role="status">{t('assurance.auth.idleNotice')}</Notice>
            </Notice>
          )}

          {error && (
            <Notice variant="strip" tone="danger" testId="login-error">
              <Notice tone="danger" role="alert">{error}</Notice>
            </Notice>
          )}

          {!error && ssoErrorMessage && (
            <div data-testid="sso-error" data-code={ssoErrorCode ?? ''}>
              <Notice variant="strip" tone="danger">
                <Notice tone="danger" role="alert">
                  <span className="block font-medium">{t('sso.login.errorTitle')}</span>
                  <span className="block text-muted">{ssoErrorMessage}</span>
                </Notice>
              </Notice>
            </div>
          )}

          {!mfa && (firstLoginHint === 'aws-secrets-manager' || firstLoginHint === 'azure-key-vault') && (() => {
            // Where the first passwords are: AWS Secrets Manager (CloudFormation) or Azure Key Vault (Azure Marketplace template).
            const k = firstLoginHint === 'azure-key-vault' ? 'azure' : 'aws';
            return (
              <Notice variant="strip" tone="info" testId="first-login-hint" className="space-y-2">
                <div role="note" className="flex items-center gap-1.5 text-sm font-medium text-foreground">
                  {t(`login.firstLogin.${k}Title`)}
                  <InfoHint text={t(`login.firstLogin.${k}Intro`)} side="top" />
                </div>
                <Stepper
                  testId="first-login-steps"
                  steps={[
                    { id: 's1', title: t(`login.firstLogin.${k}Step1`) },
                    { id: 's2', title: t(`login.firstLogin.${k}Step2`) },
                    { id: 's3', title: t(`login.firstLogin.${k}Step3`) },
                  ]}
                />
                {/* Security note (backup passphrase): stays visible, never moved into a hint. */}
                <Notice tone="warn">{t(`login.firstLogin.${k}Note`)}</Notice>
              </Notice>
            );
          })()}

          {mfa && <MfaStep challenge={mfa} onBack={() => leaveMfaStep()} onExpired={leaveMfaStep} onDone={finishLogin} />}

          {!mfa && (
            <form onSubmit={handleSubmit} className="space-y-4">
              <div className="space-y-1.5">
                <label htmlFor="login-username" className="text-xs text-muted flex items-center gap-1.5">
                  {t('login.form.username')}
                  <span aria-hidden className="text-danger">*</span>
                </label>
                <input
                  id="login-username"
                  type="text"
                  value={username}
                  onChange={(e) => setUsername(e.target.value)}
                  placeholder={t('login.form.usernamePlaceholder')}
                  disabled={loading}
                  autoFocus
                  required
                  className="w-full h-control-lg px-3 bg-background border border-border-strong rounded-md text-sm text-foreground focus:outline-none focus:border-primary"
                />
              </div>

              <div className="space-y-1.5">
                <label htmlFor="login-password" className="text-xs text-muted flex items-center gap-1.5">
                  {t('login.form.password')}
                  <span aria-hidden className="text-danger">*</span>
                </label>
                <input
                  id="login-password"
                  type="password"
                  value={password}
                  onChange={(e) => setPassword(e.target.value)}
                  placeholder="••••••••"
                  disabled={loading}
                  required
                  className="w-full h-control-lg px-3 bg-background border border-border-strong rounded-md text-sm text-foreground focus:outline-none focus:border-primary"
                />
              </div>

              <button
                type="submit"
                disabled={loading}
                aria-busy={loading}
                data-testid="login-submit"
                className={`w-full h-control-lg px-4 bg-primary hover:bg-primary-hover text-primary-foreground font-medium text-sm rounded-md flex items-center justify-center gap-2 cursor-pointer ${loading ? 'cursor-wait opacity-90' : 'disabled:opacity-50'}`}
              >
                {loading ? (
                  <>
                    <CubeLoader className="w-4 h-4 animate-spin" />
                    {t('login.form.verifying')}
                  </>
                ) : (
                  <>
                    {t('login.form.submit')}
                    <ArrowRight className="w-4 h-4" />
                  </>
                )}
              </button>
            </form>
          )}

          {!mfa && (<>
            <div className="relative flex items-center justify-center pt-2">
              <div className="border-t border-border w-full" />
              <span className="bg-background px-2 text-xs text-muted absolute">
                {t('login.divider.or')}
              </span>
            </div>

            <div className="flex items-center gap-2">
            <button
              type="button"
              onClick={handleSSOLogin}
              disabled={ssoStatus === 'loading' || ssoBusy}
              data-testid="sso-button"
              data-sso-status={ssoStatus}
              aria-expanded={ssoStatus === 'enabled' ? undefined : showSsoHelp}
              className="flex-1 h-control-lg px-4 font-medium text-sm rounded-md border border-border-strong text-foreground hover:bg-surface-2 flex items-center justify-center gap-2 cursor-pointer disabled:opacity-60 disabled:cursor-wait"
            >
              {ssoStatus === 'loading' || ssoBusy ? <CubeLoader className="w-4 h-4 animate-spin text-primary" /> : ssoStatus === 'enabled' ? <Fingerprint className="w-4 h-4 text-primary" /> : <ShieldCheck className="w-4 h-4 text-primary" />}
              {ssoLabel}
            </button>
            {ssoStatus === 'enabled' && <InfoHint text={t('sso.login.hint')} side="top" testId="sso-hint" />}
            </div>


            {ssoStatus !== 'enabled' && ssoStatus !== 'loading' && showSsoHelp && (
              <div className="border-y border-border py-3 text-sm space-y-2" role="region" data-testid="sso-help">
                <div className="flex items-center gap-2 font-medium text-foreground">
                  <span>
                    {ssoStatus === 'unsupported' ? t('sso.login.unsupportedTitle') : t('sso.login.notConfiguredTitle')}
                    {ssoStatus !== 'unsupported' && <InfoHint text={t('sso.login.notConfiguredIntro')} side="top" className="ml-1" />}
                  </span>
                </div>
                {ssoStatus === 'unsupported' ? (
                  <p className="text-muted leading-relaxed">{t('sso.login.unsupportedBody')}</p>
                ) : (
                  <Stepper
                    testId="sso-help-steps"
                    steps={[
                      { id: 's1', title: t('sso.login.step1') },
                      { id: 's2', title: t('sso.login.step2') },
                      { id: 's3', title: t('sso.login.step3') },
                      { id: 's4', title: t('sso.login.step4') },
                    ]}
                  />
                )}
              </div>
            )}

          </>)}
        </div>

        {/* Security notice */}
        <p className="text-xs text-muted">{t('login.footer.securityNotice')}</p>
        <Link href="/licenses" className="block text-xs text-muted hover:text-foreground hover:underline" data-testid="login-licenses-link">{t('legal.link')}</Link>
      </div>
      </div>
    </div>
  );
}

export default function LoginPage() {
  return <LoginForm />;
}
