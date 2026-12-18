// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { Suspense, useEffect, useMemo, useState } from 'react';
import { useRouter, useSearchParams } from 'next/navigation';
import { CheckCircle2, Circle, Info, LogOut } from 'lucide-react';
import { BrandMark, BrandWordmark } from '@/components/ui/Brand';
import Button from '@/components/ui/Button';
import Notice from '@/components/ui/Notice';
import { useAuth } from '@/lib/auth';
import { safeRedirect } from '@/lib/safeRedirect';
import { useI18n } from '@/i18n';
import { apiCallRaw } from '@/components/assurance/shared';

interface Policy {
  min_length: number;
  min_classes: number;
  history_count: number;
  max_age_days: number;
  min_age_hours: number;
  deny_username: boolean;
  deny_common: boolean;
}
interface Violation {
  code: string;
  message: string;
}

const classes = (s: string) => [/[A-Z]/, /[a-z]/, /[0-9]/, /[^A-Za-z0-9]/].filter((r) => r.test(s)).length;

function ChangePasswordForm() {
  const { t } = useI18n();
  const router = useRouter();
  const search = useSearchParams();
  const { user, logout, checkAuth } = useAuth();
  const forced = !!user?.must_change_password;
  const [policy, setPolicy] = useState<Policy | null>(null);
  const [current, setCurrent] = useState('');
  const [next, setNext] = useState('');
  const [again, setAgain] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [violations, setViolations] = useState<Violation[]>([]);

  useEffect(() => {
    let alive = true;
    void apiCallRaw('GET', '/api/v1/auth/password-policy').then((r) => {
      if (alive && r.ok) setPolicy(r.json as Policy);
    });
    return () => {
      alive = false;
    };
  }, []);

  const localized = (v: Violation): string => {
    const key = `assurance.auth.violation.${v.code}`;
    const out = t(key, { n: v.code === 'min_length' ? policy?.min_length ?? 0 : v.code === 'classes' ? policy?.min_classes ?? 0 : v.code === 'history' ? Math.max(policy?.history_count ?? 1, 1) : v.code === 'min_age' ? policy?.min_age_hours ?? 0 : 0 });
    return out === key ? v.message : out; // unknown code: the server's message
  };

  const checks = useMemo(() => {
    if (!policy) return [];
    return [
      { ok: next.length >= policy.min_length, text: t('assurance.auth.req.length', { n: policy.min_length }) },
      { ok: classes(next) >= policy.min_classes, text: t('assurance.auth.req.classes', { n: policy.min_classes }) },
      ...(policy.deny_username ? [{ ok: !user?.username || user.username.length < 3 || !next.toLowerCase().includes(user.username.toLowerCase()), text: t('assurance.auth.req.username') }] : []),
      ...(policy.history_count > 0 ? [{ ok: next.length > 0 && next !== current, text: t('assurance.auth.req.history', { n: policy.history_count }) }] : []),
    ];
  }, [policy, next, current, user, t]);

  const mismatch = again.length > 0 && next !== again;
  const canSubmit = current.length > 0 && next.length > 0 && next === again && !busy;

  const submit = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!canSubmit) return;
    setBusy(true);
    setError('');
    setViolations([]);
    const r = await apiCallRaw('POST', '/api/v1/auth/change-password', { current_password: current, new_password: next });
    setBusy(false);
    if (!r.ok) {
      if (r.json?.violations?.length) setViolations(r.json.violations as Violation[]);
      else if (r.json?.error === 'account_locked') setError(t('login.errors.codes.account_locked')); // wrong current passwords count toward the sign-in lock
      else setError(r.json?.message || r.json?.error || `HTTP ${r.status}`);
      return;
    }
    await checkAuth(); // clears must_change_password
    // safeRedirect: in-app paths only; forms the browser resolves to another site ("/\evil.example", "//evil.example") are rejected too.
    const back = safeRedirect(search.get('redirect'));
    router.replace(back === '/change-password' ? '/' : back);
  };

  // Cancel returns to the previous page; opened directly (no history) it goes to My account instead of leaving the application.
  const cancel = () => {
    if (typeof window !== 'undefined' && window.history.length > 1) router.back();
    else router.push('/account/security');
  };
  const input = 'w-full h-control-lg px-3 bg-background border rounded-md text-sm text-foreground focus:outline-none focus:border-primary';

  return (
    <div className="min-h-screen w-full flex items-center justify-center bg-background p-4">
      <div className="w-full max-w-md rounded-lg border border-border bg-surface p-6 space-y-5">
        <div className="space-y-1">
          <p className="flex items-center gap-2 text-sm font-medium text-muted">
            <BrandMark className="h-5 w-5" />
            <BrandWordmark />
          </p>
          <h1 className="text-lg font-semibold text-foreground">{t('assurance.auth.changeTitle')}</h1>
          <p className="text-sm text-muted">{forced ? t('assurance.auth.changeForced') : t('assurance.auth.changeVoluntary')}</p>
        </div>
        <form onSubmit={submit} className="space-y-4" data-testid="cpw-form" data-forced={forced ? 'true' : 'false'}>
          {(error || violations.length > 0) && (
            <Notice variant="strip" tone="danger" testId="cpw-error">
              <Notice tone="danger" role="alert">
                {error && <span className="block">{error}</span>}
                {violations.length > 0 && (
                  <>
                    <span className="block font-medium">{t('assurance.auth.violationsTitle')}</span>
                    <ul className="ml-4 list-disc">
                      {violations.map((v) => (
                        <li key={v.code + v.message}>{localized(v)}</li>
                      ))}
                    </ul>
                  </>
                )}
              </Notice>
            </Notice>
          )}
          <label className="block space-y-1">
            <span className="text-xs text-muted">{t('assurance.auth.current')} <span aria-hidden className="text-danger">*</span></span>
            <input type="password" required autoComplete="current-password" value={current} onChange={(e) => setCurrent(e.target.value)} className={`${input} border-border-strong`} data-testid="cpw-current" autoFocus />
          </label>
          <label className="block space-y-1">
            <span className="text-xs text-muted">{t('assurance.auth.new')} <span aria-hidden className="text-danger">*</span></span>
            <input type="password" required autoComplete="new-password" value={next} onChange={(e) => setNext(e.target.value)} className={`${input} border-border-strong`} data-testid="cpw-new" />
          </label>
          <label className="block space-y-1">
            <span className="text-xs text-muted">{t('assurance.auth.again')} <span aria-hidden className="text-danger">*</span></span>
            <input type="password" required autoComplete="new-password" value={again} onChange={(e) => setAgain(e.target.value)} className={`${input} ${mismatch ? 'border-danger' : 'border-border-strong'}`} data-testid="cpw-again" />
            {mismatch && <Notice tone="danger" size="xs">{t('assurance.auth.mismatch')}</Notice>}
          </label>
          {policy && (
            <ul className="space-y-1.5 rounded-md border border-border bg-background px-3 py-2.5 text-xs" data-testid="cpw-rules">
              {checks.map((c) => (
                <li key={c.text} className={`flex items-center gap-2 ${c.ok ? 'text-foreground' : 'text-muted'}`} data-ok={c.ok ? 'true' : 'false'}>
                  {c.ok ? <CheckCircle2 className="h-3.5 w-3.5 shrink-0 text-success" aria-hidden="true" /> : <Circle className="h-3.5 w-3.5 shrink-0 text-tertiary" aria-hidden="true" />}
                  {c.text}
                </li>
              ))}
              {policy.deny_common && <li className="flex items-center gap-2 text-muted"><Info className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />{t('assurance.auth.req.common')}</li>}
              {policy.max_age_days > 0 && <li className="flex items-center gap-2 text-muted"><Info className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />{t('assurance.auth.req.maxAge', { n: policy.max_age_days })}</li>}
            </ul>
          )}
          <Button type="submit" variant="primary" size="lg" fullWidth disabled={!canSubmit} loading={busy} data-testid="cpw-submit">
            {t('assurance.auth.submit')}
          </Button>
          <div className="flex items-center justify-between">
            {!forced ? (
              <Button type="button" variant="ghost" size="sm" onClick={cancel} data-testid="cpw-cancel">
                {t('assurance.common.cancel')}
              </Button>
            ) : (
              <span />
            )}
            <Button type="button" variant="ghost" size="sm" onClick={() => void logout()} icon={<LogOut className="h-3.5 w-3.5" aria-hidden="true" />} data-testid="cpw-logout">
              {t('sidebarX.user.logout')}
            </Button>
          </div>
        </form>
      </div>
    </div>
  );
}

export default function ChangePasswordPage() {
  return (
    <Suspense fallback={null}>
      <ChangePasswordForm />
    </Suspense>
  );
}
