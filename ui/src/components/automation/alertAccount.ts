// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Whether the alert evidence has a database account: same keys as the server's alertEvidenceRows (internal/api/person_tickets.go)
// (user, sample_user, users, db_user; the first non-empty in the string). For an alert without an account (report and platform alerts) the button is never queried:
// the server would return 400 for that alert and an error would stay in the console.
export const ALERT_ACCOUNT_KEYS = ['user', 'sample_user', 'users', 'db_user'] as const;

export function alertHasDbAccount(evidence: Record<string, unknown> | null | undefined): boolean {
  if (!evidence) return false;
  for (const k of ALERT_ACCOUNT_KEYS) {
    const v = evidence[k];
    if (typeof v === 'string' && v.trim() !== '') return true;
    if (Array.isArray(v) && v.some((x) => typeof x === 'string' && x.trim() !== '')) return true;
  }
  return false;
}
