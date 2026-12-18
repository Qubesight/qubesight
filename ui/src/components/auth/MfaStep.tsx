// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import { loginErrorText } from '@/lib/loginErrors';
import React, { useEffect, useRef, useState } from 'react';
import { ArrowLeft, ArrowRight } from 'lucide-react';
import { CubeLoader } from '@/components/ui/CubeLoader';
import { useAuth, type LoginResult, type MfaChallenge } from '@/lib/auth';
import { useI18n } from '@/i18n';
import { isRecoveryCodeShape, isTotpShape } from '@/lib/mfaCode';
import InfoHint from '@/components/ui/InfoHint';
import Notice from '@/components/ui/Notice';

/**
 * Second sign-in step: asks an account with a correct password for the authenticator code (or a recovery code).
 *
 * The server allows 5 attempts per token; so a malformed code does not burn an attempt, submit opens only for a 6-digit code (or a recovery
 * code shape). When the token expires (or the server says so) the user goes back to the password step.
 */
export default function MfaStep({
  challenge,
  onBack,
  onExpired,
  onDone,
}: {
  challenge: MfaChallenge;
  onBack: () => void;
  /** The token is no longer usable: back to the password step, with the message if any. */
  onExpired: (message?: string) => void;
  onDone: (result: LoginResult) => void;
}) {
  const { t } = useI18n();
  const { verifyMfa } = useAuth();
  const [recovery, setRecovery] = useState(false);
  const [code, setCode] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const inputRef = useRef<HTMLInputElement>(null);
  const expiredRef = useRef(onExpired);
  expiredRef.current = onExpired;

  useEffect(() => {
    inputRef.current?.focus();
  }, [recovery]);

  // When the time is up, go back to the password step without a pointless server call.
  useEffect(() => {
    const id = setTimeout(() => expiredRef.current(t('mfa.login.errors.expired')), Math.max(1, challenge.expiresIn) * 1000);
    return () => clearTimeout(id);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [challenge.token, challenge.expiresIn]);

  const valid = recovery ? isRecoveryCodeShape(code) : isTotpShape(code);

  const submit = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!valid || busy) return;
    setBusy(true);
    setError(null);
    const res = await verifyMfa(challenge.token, code.trim());
    if (res.ok) {
      // The button stays in "verifying" until the redirect finishes.
      onDone(res);
      return;
    }
    setBusy(false);
    if (res.code === 'mfa_challenge_expired') {
      onExpired(loginErrorText(res, t, 'mfa.login.errors.generic'));
      return;
    }
    setError(loginErrorText(res, t, 'mfa.login.errors.generic'));
    setCode('');
    inputRef.current?.focus();
  };

  const toggleRecovery = () => {
    setRecovery((v) => !v);
    setCode('');
    setError(null);
  };

  return (
    <form onSubmit={submit} className="space-y-4" data-testid="mfa-step" data-mode={recovery ? 'recovery' : 'totp'}>
      <div className="space-y-0.5">
        <h3 className="text-sm font-medium text-foreground">{t('mfa.login.title')}</h3>
        <p className="text-sm text-muted leading-relaxed">{recovery ? t('mfa.login.recoveryPrompt') : t('mfa.login.prompt')}</p>
      </div>

      {error && (
        <Notice variant="strip" tone="danger">
          <Notice tone="danger" role="alert" testId="mfa-error">{error}</Notice>
        </Notice>
      )}

      <div className="space-y-1.5">
        <div className="flex items-center gap-1.5">
          <label htmlFor="mfa-code" className="text-xs text-muted flex items-center gap-1.5">
            {recovery ? t('mfa.login.recoveryLabel') : t('mfa.login.codeLabel')}
            <span aria-hidden className="text-danger">*</span>
          </label>
          {recovery && <InfoHint text={t('mfa.login.recoveryInfo')} side="top" />}
        </div>
        <input
          id="mfa-code"
          ref={inputRef}
          data-testid="mfa-code"
          type="text"
          value={code}
          onChange={(e) => setCode(recovery ? e.target.value.toUpperCase().slice(0, 16) : e.target.value.replace(/[^\d ]/g, '').slice(0, 8))}
          placeholder={recovery ? t('mfa.login.recoveryPlaceholder') : t('mfa.login.codePlaceholder')}
          inputMode={recovery ? 'text' : 'numeric'}
          autoComplete={recovery ? 'off' : 'one-time-code'}
          autoCapitalize={recovery ? 'characters' : 'off'}
          autoCorrect="off"
          spellCheck={false}
          disabled={busy}
          required
          maxLength={recovery ? 16 : 8}
          className="w-full h-control-lg px-3 bg-background border border-border-strong rounded-md text-base tracking-[0.25em] font-mono text-center text-foreground focus:outline-none focus:border-primary"
        />
        {!recovery && <p className="text-xs text-muted">{t('mfa.login.expiresHint')}</p>}
      </div>

      <button
        type="submit"
        disabled={!valid || busy}
        data-testid="mfa-submit"
        className="w-full h-control-lg px-4 bg-primary hover:bg-primary-hover text-primary-foreground font-medium text-sm rounded-md flex items-center justify-center gap-2 disabled:opacity-50 cursor-pointer disabled:cursor-not-allowed"
      >
        {busy ? (
          <>
            <CubeLoader className="w-4 h-4 animate-spin" />
            {t('mfa.login.verifying')}
          </>
        ) : (
          <>
            {t('mfa.login.submit')}
            <ArrowRight className="w-4 h-4" />
          </>
        )}
      </button>

      <div className="flex items-center justify-between gap-3 text-sm">
        <button type="button" onClick={onBack} disabled={busy} data-testid="mfa-back" className="inline-flex items-center gap-1 text-muted hover:text-foreground cursor-pointer disabled:opacity-50">
          <ArrowLeft className="w-3.5 h-3.5" />
          {t('mfa.login.back')}
        </button>
        <button type="button" onClick={toggleRecovery} disabled={busy} data-testid="mfa-use-recovery" className="text-primary hover:underline cursor-pointer disabled:opacity-50 text-right">
          {recovery ? t('mfa.login.useApp') : t('mfa.login.useRecovery')}
        </button>
      </div>
    </form>
  );
}
