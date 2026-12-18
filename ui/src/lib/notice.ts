// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// On-screen notice (saved, enabled ...): the KEY is stored, not the text, and it is translated at display time in the current language.
// Otherwise a translated text would freeze in the language it was created in.
// An error text from the server (apiErrorText) is carried as is in the `text` field.

export type UiNotice = { ok: boolean; key?: string; params?: Record<string, string | number>; text?: string };

export function noticeText(t: (key: string, params?: Record<string, string | number>) => string, n: UiNotice | null): string {
  if (!n) return '';
  return n.key ? t(n.key, n.params) : n.text || '';
}
