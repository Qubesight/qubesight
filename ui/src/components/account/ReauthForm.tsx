// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useEffect, useRef, useState } from 'react';
import Button from '@/components/ui/Button';
import { useI18n } from '@/i18n';
import { Field, TextInput, ErrorBox } from '@/components/assurance/shared';
import { isSecondFactorShape } from '@/lib/mfaCode';

/**
 * Re-authentication for sensitive MFA actions (set up, replace device, regenerate codes, turn off): the password and, when MFA is already on,
 * a current code (the 6-digit app code or a recovery code). The server asks for the same, so a stolen session alone cannot change MFA.
 */
export default function ReauthForm({
  needCode,
  submitLabel,
  busy,
  error,
  onSubmit,
  onCancel,
  tone = 'primary',
  testId = 'mfa-reauth',
}: {
  needCode: boolean;
  submitLabel: string;
  busy: boolean;
  error: string;
  onSubmit: (password: string, code: string) => void;
  onCancel?: () => void;
  tone?: 'primary' | 'danger';
  testId?: string;
}) {
  const { t } = useI18n();
  const [password, setPassword] = useState('');
  const [code, setCode] = useState('');
  const first = useRef<HTMLInputElement>(null);

  useEffect(() => {
    first.current?.focus();
  }, []);

  // After a failed attempt the code field is cleared (the code is spent); the password stays.
  useEffect(() => {
    if (error) setCode('');
  }, [error]);

  const canSubmit = password.length > 0 && (!needCode || isSecondFactorShape(code)) && !busy;

  const submit = (e: React.FormEvent) => {
    e.preventDefault();
    if (canSubmit) onSubmit(password, code.trim());
  };

  return (
    <form onSubmit={submit} className="space-y-3" data-testid={testId}>
      {error && (
        <div data-testid={`${testId}-error`} role="alert">
          <ErrorBox error={error} />
        </div>
      )}
      <Field label={t('mfa.account.manage.confirmPassword')} required>
        <TextInput ref={first} type="password" autoComplete="current-password" value={password} onChange={(e) => setPassword(e.target.value)} disabled={busy} data-testid={`${testId}-password`} />
      </Field>
      {needCode && (
        <Field label={t('mfa.account.manage.confirmCode')} required>
          <TextInput
            type="text"
            autoComplete="one-time-code"
            autoCapitalize="characters"
            autoCorrect="off"
            spellCheck={false}
            maxLength={16}
            value={code}
            onChange={(e) => setCode(e.target.value)}
            disabled={busy}
            className="font-mono tracking-wider"
            data-testid={`${testId}-code`}
          />
        </Field>
      )}
      <div className="flex items-center gap-2">
        <Button type="submit" variant={tone === 'danger' ? 'danger' : 'primary'} disabled={!canSubmit} loading={busy} data-testid={`${testId}-submit`}>
          {submitLabel}
        </Button>
        {onCancel && (
          <Button type="button" variant="ghost" onClick={onCancel} disabled={busy} data-testid={`${testId}-cancel`}>
            {t('mfa.account.enroll.cancel')}
          </Button>
        )}
      </div>
    </form>
  );
}
