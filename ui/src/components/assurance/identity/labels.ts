// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Display names for raw codes the server sends to the identity tabs (role, auth source, target kind, sign-in failure reason).
// A code missing from the dictionary is shown as is, so new server codes never render blank.

import { translate } from '@/i18n';
import { valueLabel } from '@/lib/values';
import { auditTargetLabel } from '@/lib/auditActions';

function dictLabel(prefix: string, raw?: string | null): string | undefined {
  if (!raw) return undefined;
  const key = `${prefix}.${String(raw).trim()}`;
  const s = translate(key);
  return s === key ? undefined : s;
}

/** User role (admin, analyst...); non-role actors such as "system" come from values.role. */
export const roleLabel = (role?: string | null) => (role ? dictLabel('assurance.role', role) || valueLabel('role', role) : '—');
export const authSourceLabel = (src?: string | null) => (src ? dictLabel('assurance.identity.authSource', src) || src : '—');
export const targetTypeLabel = (tt?: string | null) => (tt ? dictLabel('assurance.identity.targetType', tt) || auditTargetLabel(tt) : '');
export const failReasonLabel = (r?: string | null) => (r ? dictLabel('assurance.identity.failReason', r) || r : '');
export const ldapStepLabel = (s?: string | null) => (s ? dictLabel('assurance.identity.ldapStep', s) || s : '');
export const ldapTransportLabel = (s?: string | null) => (s ? dictLabel('assurance.identity.ldapTransportName', s) || s : '—');
