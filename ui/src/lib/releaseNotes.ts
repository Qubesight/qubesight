// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Release notes (update card, patch report): release notes ship as ONE text, the Turkish part first, then a "---" rule and the English part
// ("# QubeSight X - release notes (EN)"). The UI shows the part in its own language; when only one language exists the whole text is shown.
// Pure module (no '@/' imports).

const EN_SPLIT = /\n[ \t]*-{3,}[ \t]*\n+(?=#[^\n]*\(EN\)[ \t]*(?:\n|$))/;

export function releaseNotesFor(notes: string | undefined | null, locale: string): string {
  const text = (notes ?? '').trim();
  if (!text) return '';
  const m = EN_SPLIT.exec(text);
  if (!m) return text; // single-language notes: show as is
  const tr = text.slice(0, m.index).trim();
  const en = text.slice(m.index + m[0].length).trim();
  if (locale === 'en') return en || tr;
  return tr || en;
}
