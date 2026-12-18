// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useEffect, useRef, useState } from 'react';
import { QRCodeSVG } from 'qrcode.react';
import Button from '@/components/ui/Button';
import { useI18n } from '@/i18n';
import { ErrorBox, Field, TextInput } from '@/components/assurance/shared';
import { mfaApi, mfaErrorMessage, type MfaEnrollStart } from '@/lib/mfaApi';
import { isTotpShape } from '@/lib/mfaCode';
import InfoHint from '@/components/ui/InfoHint';
import CopyField from '@/components/ui/CopyField';
import ReauthForm from './ReauthForm';
import RecoveryCodes from './RecoveryCodes';

type Step = 'password' | 'scan' | 'codes';

/** Splits the secret into readable groups (ABCD EFGH ...); copy uses it without spaces. */
const groupKey = (secret: string) => secret.replace(/\s+/g, '').replace(/(.{4})/g, '$1 ').trim();

/**
 * Three-step enrolment: (1) password [+ current code when replacing] -> (2) QR / key + first code -> (3) one-time recovery codes.
 *
 * The secret lives in memory only during (2) and is dropped on finish or cancel. The server stores nothing until the first code of (2) is
 * verified, so a half-done setup never locks the account. Step (3) cannot finish before the user confirms the codes are saved; onFinished
 * refreshes the session state.
 */
export default function MfaEnroll({
  replacing,
  account,
  canCancel,
  onCancel,
  onFinished,
}: {
  replacing: boolean;
  /** Account name written into the recovery codes file. */
  account?: string;
  canCancel: boolean;
  onCancel: () => void;
  onFinished: (result: { replaced: boolean }) => void | Promise<void>;
}) {
  const { t } = useI18n();
  const [step, setStep] = useState<Step>('password');
  const [start, setStart] = useState<MfaEnrollStart | null>(null);
  const [codes, setCodes] = useState<string[]>([]);
  const [replaced, setReplaced] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [code, setCode] = useState('');
  const codeRef = useRef<HTMLInputElement>(null);

  useEffect(() => {
    if (step === 'scan') codeRef.current?.focus();
  }, [step]);

  const begin = async (password: string, current: string) => {
    setBusy(true);
    setError('');
    const r = await mfaApi.begin(password, replacing ? current : undefined);
    setBusy(false);
    if (!r.ok) {
      setError(mfaErrorMessage(t, r));
      return;
    }
    setStart(r.data);
    setCode('');
    setStep('scan');
  };

  const confirm = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!start || !isTotpShape(code) || busy) return;
    setBusy(true);
    setError('');
    const r = await mfaApi.confirm(start.enroll_token, code.trim());
    setBusy(false);
    if (!r.ok) {
      if (r.code === 'mfa_enrollment_invalid') {
        // The enrolment session expired or changed elsewhere: the secret is void, start again.
        setStart(null);
        setStep('password');
      }
      setError(mfaErrorMessage(t, r));
      setCode('');
      codeRef.current?.focus();
      return;
    }
    setStart(null); // the secret is no longer needed
    setCodes(r.data.recovery_codes);
    setReplaced(!!r.data.replaced);
    setError('');
    setStep('codes');
  };

  const steps: { id: Step; label: string }[] = [
    { id: 'password', label: t('mfa.account.enroll.stepPassword') },
    { id: 'scan', label: t('mfa.account.enroll.stepScan') },
    { id: 'codes', label: t('mfa.account.enroll.stepCodes') },
  ];
  const at = steps.findIndex((s) => s.id === step);

  return (
    <div className="space-y-4" data-testid="mfa-enroll" data-step={step} data-replacing={replacing ? 'true' : 'false'}>
      {/* Step changes are announced to screen readers, not only shown. */}
      <p className="sr-only" role="status" aria-live="polite" data-testid="mfa-step-status">{at >= 0 ? steps[at].label : ''}</p>
      <ol className="flex flex-wrap gap-x-4 gap-y-1 text-sm font-medium" aria-label="steps">
        {steps.map((s, i) => (
          <li key={s.id} aria-current={i === at ? 'step' : undefined} className={i === at ? 'text-primary' : i < at ? 'text-success' : 'text-muted'}>
            {s.label}
          </li>
        ))}
      </ol>

      {step === 'password' && (
        <div className="space-y-3">
          <p className="text-sm text-muted leading-relaxed">{replacing ? t('mfa.account.enroll.passwordHintReplace') : t('mfa.account.enroll.passwordHint')}</p>
          <ReauthForm
            needCode={replacing}
            submitLabel={t('mfa.account.enroll.continue')}
            busy={busy}
            error={error}
            onSubmit={(password, current) => void begin(password, current)}
            onCancel={canCancel ? onCancel : undefined}
            testId="mfa-begin"
          />
        </div>
      )}

      {step === 'scan' && start && (
        <form onSubmit={confirm} className="space-y-4">
          <p className="text-sm text-muted leading-relaxed">
            {t('mfa.account.enroll.scanIntro')}
            <InfoHint text={t('mfa.account.enroll.scanInfo')} guide="using/account/" className="ml-1" />
          </p>
          <div className="flex flex-col sm:flex-row gap-4 items-start">
            {/* The QR stays dark-on-light in every theme: scanners do not read an inverted code reliably. */}
            <div className="rounded-md bg-white p-2 border border-border shrink-0" data-testid="mfa-qr">
              <QRCodeSVG value={start.otpauth_uri} size={184} level="M" marginSize={2} bgColor="white" fgColor="black" title={t('mfa.account.enroll.qrAlt')} />
            </div>
            <div className="min-w-0 flex-1 space-y-3 text-sm">
              <dl className="grid grid-cols-[auto_1fr] gap-x-3 gap-y-1">
                <dt className="text-muted">{t('mfa.account.enroll.accountLabel')}</dt>
                <dd className="text-foreground break-all" data-testid="mfa-account">{start.account}</dd>
                <dt className="text-muted">{t('mfa.account.enroll.issuerLabel')}</dt>
                <dd className="text-foreground break-all">{start.issuer}</dd>
              </dl>
              <div className="space-y-1">
                <p className="text-muted">{t('mfa.account.enroll.manualKey')}</p>
                <CopyField value={groupKey(start.secret)} label={t('mfa.account.enroll.copyKey')} testId="mfa-secret" />
              </div>
            </div>
          </div>

          {error && (
            <div data-testid="mfa-confirm-error" role="alert">
              <ErrorBox error={error} />
            </div>
          )}
          <Field label={t('mfa.account.enroll.confirmLabel')} required>
            <TextInput
              ref={codeRef}
              type="text"
              inputMode="numeric"
              autoComplete="one-time-code"
              autoCorrect="off"
              spellCheck={false}
              maxLength={8}
              placeholder={t('mfa.login.codePlaceholder')}
              value={code}
              onChange={(e) => setCode(e.target.value.replace(/[^\d ]/g, ''))}
              disabled={busy}
              className="font-mono text-base tracking-[0.25em] text-center max-w-[220px]"
              data-testid="mfa-confirm-code"
            />
          </Field>
          <div className="flex items-center gap-2">
            <Button type="submit" variant="primary" disabled={!isTotpShape(code) || busy} loading={busy} data-testid="mfa-confirm">
              {busy ? t('mfa.account.enroll.confirming') : t('mfa.account.enroll.confirm')}
            </Button>
            {canCancel && (
              <Button type="button" variant="ghost" onClick={onCancel} disabled={busy} data-testid="mfa-enroll-cancel">
                {t('mfa.account.enroll.cancel')}
              </Button>
            )}
          </div>
        </form>
      )}

      {step === 'codes' && (
        <RecoveryCodes
          codes={codes}
          account={account}
          title={replaced ? t('mfa.account.enroll.replacedTitle') : t('mfa.account.enroll.enabledTitle')}
          finishLabel={t('mfa.account.enroll.finish')}
          onFinish={() => onFinished({ replaced })}
        />
      )}
    </div>
  );
}
