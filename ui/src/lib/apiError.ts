// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Reading fetchWithRetry error responses. On a failed response data is always null; the server body (usually a
// {"error": "..."} JSON) arrives as text in res.error. These helpers show the user the server's explanation, not the JSON itself,
// and tell which errors are worth retrying.
//
// Bilingual responses: the server leaves "error" / "message" / "detail" in Turkish (old clients) and adds the English next to them
// in a field with an "_en" suffix ("error_en", "message_en", "detail_en"; for lists "warnings_en", "differences_en"). When the UI is in English
// mode the "_en" field is chosen; if absent, the Turkish field is shown.
// Pure module (no '@/' imports): node scripts/api-error.test.cjs loads it directly.

type ApiLocale = 'tr' | 'en';

// Must match LOCALE_STORAGE_KEY in i18n/index.tsx (read without React context; on the server / in the node test it is 'tr').
const LOCALE_STORAGE_KEY = 'qubesight-locale';

// The installation's language (written by i18n/index.tsx after reading login-info): used when the user has not chosen a language.
let installApiLocale: ApiLocale | null = null;
export function setInstallApiLocale(l: ApiLocale | null): void { installApiLocale = l; }

/** Stored UI language (same source as getStaticLocale); without a choice the installation's language, else 'tr'. */
export function currentApiLocale(): ApiLocale {
  try {
    if (typeof window !== 'undefined' && window.localStorage) {
      const v = window.localStorage.getItem(LOCALE_STORAGE_KEY);
      if (v === 'en' || v === 'tr') return v;
    }
  } catch {
    /* default language when localStorage is unavailable */
  }
  return installApiLocale ?? 'tr';
}

// Response fields whose English counterpart can arrive as "<field>_en" ("problem": the description in status responses such as mail server state).
const TEXT_FIELDS = ['error', 'message', 'detail', 'problem'] as const;
const LIST_FIELDS = ['warnings', 'differences'] as const;

function isRecord(v: unknown): v is Record<string, unknown> {
  return !!v && typeof v === 'object' && !Array.isArray(v);
}

/** Text of a response body in the selected language: in English first "<field>_en", else "<field>". */
function pick(rec: Record<string, unknown>, key: string, locale: ApiLocale): string {
  // "_en" is for the English UI; "_tr" is the Turkish counterpart of API messages written in English (e.g. role denial).
  const alt = rec[`${key}_${locale}`];
  if (typeof alt === 'string' && alt.trim()) return alt.trim();
  const v = rec[key];
  return typeof v === 'string' && v.trim() ? v.trim() : '';
}

/**
 * Translates the (top-level) response body to the selected language: in English, error / message / detail get their "_en" counterpart, warnings /
 * differences lists get an "_en" list of the same length. If nothing changes the SAME object is returned (cache and
 * reference comparisons are unaffected); otherwise a shallow copy is returned and "_en" fields are preserved.
 */
export function localizeApiBody<T>(body: T, locale: ApiLocale = currentApiLocale()): T {
  if (!isRecord(body)) return body;
  let out: Record<string, unknown> | null = null;
  for (const k of TEXT_FIELDS) {
    const en = body[`${k}_${locale}`];
    if (typeof en === 'string' && en.trim() && body[k] !== en) {
      out = out || { ...body };
      out[k] = en;
    }
  }
  for (const k of locale === 'en' ? LIST_FIELDS : []) {
    const tr = body[k];
    const en = body[`${k}_en`];
    if (Array.isArray(tr) && Array.isArray(en) && en.length === tr.length && en.every((x) => typeof x === 'string')) {
      out = out || { ...body };
      out[k] = en;
    }
  }
  return (out || body) as T;
}

/** If the error text is a JSON body returns the JSON text translated to the selected language; if not JSON or nothing changes, the text itself. */
export function localizeApiErrorText(text: string, locale: ApiLocale = currentApiLocale()): string {
  if (!text || !text.includes(`_${locale}"`)) return text;
  try {
    const parsed: unknown = JSON.parse(text);
    const localized = localizeApiBody(parsed, locale);
    return localized === parsed ? text : JSON.stringify(localized);
  } catch {
    return text;
  }
}

/** User-facing text from an error body: for JSON the error / message / detail field ("_en" counterpart first in English),
 *  otherwise the text itself; '' if empty. */
export function apiErrorText(error: string | null | undefined, locale: ApiLocale = currentApiLocale()): string {
  const raw = (error || '').trim();
  if (!raw) return '';
  try {
    const parsed: unknown = JSON.parse(raw);
    if (isRecord(parsed)) {
      for (const k of TEXT_FIELDS) {
        const v = pick(parsed, k, locale);
        if (v) return v;
      }
    }
  } catch {
    /* plain text */
  }
  return raw;
}

/** User text from a success (or error) response object: message / error / detail ("_en" counterpart first in English); else ''. */
export function apiMessageText(body: unknown, locale: ApiLocale = currentApiLocale()): string {
  if (!isRecord(body)) return '';
  for (const k of ['message', 'error', 'detail']) {
    const v = pick(body, k, locale);
    if (v) return v;
  }
  return '';
}

/** True if the server answered and definitively refused the request (4xx except 429). Network errors (0), 429 and 5xx are transient. */
export function isDefiniteFailure(status: number): boolean {
  return status > 0 && status < 500 && status !== 429;
}
