// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// On-screen names of constant values coming raw from the server (severity, result, status, trigger, role): translated if in the dictionary, otherwise
// the value is shown as is (adding a new value does not break the screen, it just looks untranslated).

import { translate } from '@/i18n';

type ValueGroup = 'severity' | 'outcome' | 'status' | 'trigger' | 'role';

export function valueLabel(group: ValueGroup, raw?: string | null): string {
  if (raw === undefined || raw === null || raw === '') return '—';
  const key = `values.${group}.${String(raw).trim().toLowerCase()}`;
  const s = translate(key);
  return s === key ? String(raw) : s;
}
