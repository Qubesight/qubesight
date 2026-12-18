// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Format checks for two-step verification codes (same rules as NormalizeTOTPCode / NormalizeRecoveryCode on the server).
// The purpose is protecting the attempt budget, not security: the server allows a limited number of attempts per token; a malformed code must not burn one for nothing.

/** Recovery code alphabet: confusable characters (0/O, 1/I/L, U) are absent; must match recoveryAlphabet on the server. */
export const RECOVERY_ALPHABET = 'ABCDEFGHJKMNPQRSTVWXYZ23456789';
const RECOVERY_CODE_LENGTH = 10;

/** Authenticator code: exactly 6 digits, apart from spaces/dashes. */
export function isTotpShape(input: string): boolean {
  return /^\d{6}$/.test(input.replace(/[\s-]/g, ''));
}

/** Recovery code: spaces/dashes/lowercase are allowed; the remaining 10 characters must be from the alphabet. */
export function isRecoveryCodeShape(input: string): boolean {
  const s = input.toUpperCase().replace(/[\s-]/g, '');
  if (s.length !== RECOVERY_CODE_LENGTH) return false;
  for (const ch of s) if (!RECOVERY_ALPHABET.includes(ch)) return false;
  return true;
}

/** Either a 6-digit code or a recovery code: for "current code" fields (changing device, disabling, renewing codes). */
export function isSecondFactorShape(input: string): boolean {
  return isTotpShape(input) || isRecoveryCodeShape(input);
}
