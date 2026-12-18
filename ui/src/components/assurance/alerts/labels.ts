// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Display names of raw server codes (rule kind, alert category, notification kind, channel type).
// A code missing from the dictionary is shown as is, so a new server-side kind renders untranslated instead of breaking the screen.

import { translate } from '@/i18n';

function dictLabel(prefix: string, raw?: string | null): string {
  if (!raw) return '—';
  const key = `${prefix}.${String(raw).trim()}`;
  const s = translate(key);
  return s === key ? String(raw) : s;
}

export const ruleKindLabel = (kind?: string | null) => dictLabel('assurance.alerts.ruleKind', kind);
export const alertCategoryLabel = (cat?: string | null) => dictLabel('assurance.alerts.category', cat);
export const notifyKindLabel = (kind?: string | null) => dictLabel('assurance.alerts.notifyKind', kind);
export const channelTypeLabel = (type?: string | null) => dictLabel('assurance.alerts.chType', type);
