// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Regulation labels (e.g. the Turkish KVKK Art. 6 label): kept with Turkish wording in the server rule catalog; the user can also write
// their own rule the same way. When the UI is in English, known Turkish parts are shown with their English equivalent; the raw value stays
// in the edit field. Pure module (no '@/' imports).

const RULES: [RegExp, string][] = [
  [/\bMd\.\s?/g, 'Art. '],
  [/\(özel nitelikli\)/g, '(special category)'],
  [/BDDK Bilgi Sistemleri Yönetmeliği/g, 'BDDK Information Systems Regulation'],
];

/** Returns a single regulation label by language (unchanged if locale is not 'en'). */
export function regulationLabel(reg: string, locale: string): string {
  if (locale !== 'en' || !reg) return reg;
  let out = reg;
  for (const [re, rep] of RULES) out = out.replace(re, rep);
  return out;
}

/** Joins the regulation list with a middle dot and returns it by language. */
export function regulationsText(regs: string[] | null | undefined, locale: string, sep = ' · '): string {
  return (regs || []).map((r) => regulationLabel(r, locale)).join(sep);
}
