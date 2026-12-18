// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Sensitive Data > Assistant review: picks the reason text for the UI language.
// New verdicts store the reason in both languages (reason_tr + reason_en); the field of the UI language is shown. For older single-language
// records (reason_legacy) the model's text is shown as is when it is in the UI language; otherwise a localized, deterministic reason built
// from the score parts (name match / value pattern / checksum / context) is shown, and the model's original text with its language is
// given on hover. Old rows are not re-run through the model.

export interface ReasonVerdict {
  reason?: string;
  reason_tr?: string;
  reason_en?: string;
  reason_legacy?: boolean;
  reason_lang?: string;
}
export interface ReasonFinding {
  how?: string;
  matched?: string;
  ratio?: number;
  rule_id?: string;
  rule?: string;
}
export interface ReasonPart {
  kind: string;
  value: number;
  applicable: boolean;
}
type T = (key: string, params?: Record<string, string | number>) => string;

/** Short localized reason built from the score parts (needs no model). */
export function deterministicReason(t: T, f: ReasonFinding, parts?: ReasonPart[], ruleLabel?: string): string {
  const rule = ruleLabel || f.rule || '';
  const checksum = !!parts?.find((p) => p.kind === 'checksum' && p.applicable);
  switch (f.how) {
    case 'name':
      return t('sensReview.reason.name', { m: (f.matched || '').replace(/^=/, ''), r: rule });
    case 'value': {
      const p = Math.round(f.ratio || 0);
      return t(checksum ? 'sensReview.reason.valueChecksum' : 'sensReview.reason.value', { p, r: rule });
    }
    case 'context':
      return t('sensReview.reason.context', { r: rule });
    default:
      return t('sensReview.reason.generic', { r: rule });
  }
}

/** The reason to show and (if any) the extra text shown on hover. */
export function reasonFor(t: T, locale: string, v: ReasonVerdict | undefined, f: ReasonFinding, parts?: ReasonPart[], ruleLabel?: string): { text: string; hover: string } {
  if (!v) return { text: '', hover: '' };
  const lang = locale === 'en' ? 'en' : 'tr';
  const own = lang === 'en' ? v.reason_en : v.reason_tr;
  if (own) return { text: own, hover: '' };
  const orig = (v.reason || '').trim();
  if (!v.reason_legacy) return { text: orig, hover: '' };
  if (!orig) return { text: '', hover: '' };
  if ((v.reason_lang || 'en') === lang) return { text: orig, hover: '' };
  const langName = t(v.reason_lang === 'tr' ? 'sensReview.reason.langTr' : 'sensReview.reason.langEn');
  return { text: deterministicReason(t, f, parts, ruleLabel), hover: t('sensReview.reason.original', { lang: langName, text: orig }) };
}
