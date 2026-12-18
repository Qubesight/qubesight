// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Typed client for the session-authenticated endpoints of built-in two-step verification: used by the account security page.
// The login second step (POST /auth/mfa/verify) needs no session and stays in lib/auth.tsx.
//
// On session-authenticated endpoints the server returns user input errors (wrong password/code) with 400, NOT 401: the shared request layer logs out on every 401 and
// sends the user to the login page. Here errors are carried as { code, message, status }; message localization is done by mfaErrorMessage.

import { apiCallRaw } from '@/components/assurance/shared';

export interface MfaStatus {
  policy_enabled: boolean;
  required_level: 'none' | 'admins' | 'all' | string;
  required_for_you: boolean;
  enrollment_required: boolean;
  exempt: boolean;
  exempt_reason?: string;
  enrolled: boolean;
  enrolled_at?: string;
  recovery_codes_remaining: number;
  methods: string[];
}

export interface MfaEnrollStart {
  secret: string;
  otpauth_uri: string;
  enroll_token: string;
  expires_at: string;
  replacing: boolean;
  issuer: string;
  account: string;
}

type MfaCall<T> = { ok: true; data: T } | { ok: false; code: string; message: string; status: number };

async function call<T>(method: string, url: string, body?: unknown): Promise<MfaCall<T>> {
  const r = await apiCallRaw(method, url, body);
  if (r.ok) return { ok: true, data: r.json as T };
  const code = typeof r.json?.error === 'string' ? r.json.error : '';
  const message = typeof r.json?.message === 'string' ? r.json.message : '';
  return { ok: false, code, message, status: r.status };
}

const BASE = '/api/v1/auth/mfa';

export const mfaApi = {
  status: () => call<MfaStatus>('GET', `${BASE}/status`),
  /** Starts enrollment: password (+ the current code if MFA is already on). Returns the secret key and the otpauth URL; nothing is persisted. */
  begin: (password: string, code?: string) => call<MfaEnrollStart>('POST', `${BASE}/enroll/begin`, code ? { password, code } : { password }),
  /** Verifies the first code and completes enrollment; gives the recovery codes ONLY in this response. */
  confirm: (enrollToken: string, code: string) => call<{ enrolled: boolean; replaced: boolean; recovery_codes: string[] }>('POST', `${BASE}/enroll/confirm`, { enroll_token: enrollToken, code }),
  disable: (password: string, code: string) => call<{ enrolled: boolean }>('POST', `${BASE}/disable`, { password, code }),
  /** Renews the recovery codes; gives the new codes ONLY in this response. */
  regenerate: (password: string, code: string) => call<{ recovery_codes: string[] }>('POST', `${BASE}/recovery-codes`, { password, code }),
};

/** Turns a server error code into a localized message; unknown codes fall back to a generic message (the server message is in English and is not leaked to the user). */
export function mfaErrorMessage(t: (key: string, vars?: Record<string, string | number>) => string, err: { code: string; status: number }): string {
  // The endpoint does not exist at all (404/405 and no JSON error code): the server version does not know this feature yet (needs an update).
  if ((err.status === 404 || err.status === 405) && !/^[a-z_]+$/.test(err.code)) return t('mfa.account.errors.unsupported');
  const key = `mfa.account.errors.${err.code}`;
  const out = err.code ? t(key) : key;
  return out === key ? t('mfa.account.errors.generic') : out;
}
