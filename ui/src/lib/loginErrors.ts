// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Login error: instead of the server's English message, the machine-readable code is shown in the UI language (for an unknown code the server's message stays).
const LOGIN_ERROR_CODES = new Set([
  'invalid_credentials', 'account_locked', 'account_disabled', 'directory_unavailable', 'local_login_disabled', 'no_role_mapped',
  'mfa_invalid_code', 'mfa_challenge_expired', 'mfa_unavailable', 'login_unavailable', 'too_many_attempts',
]);

export function loginErrorText(res: { code?: string; error?: string }, t: (key: string) => string, fallbackKey: string): string {
  if (res.code && LOGIN_ERROR_CODES.has(res.code)) return t(`login.errors.codes.${res.code}`);
  return res.error || t(fallbackKey);
}
