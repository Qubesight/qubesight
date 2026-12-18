// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Lightweight i18n core. Since the whole app is client components,
// no route-based locale segment is needed; the language preference is kept in localStorage
// (same pattern as the theme preference). TR is the default.

import React, { createContext, useContext, useEffect, useState, useCallback } from 'react';
import tr, { Dict } from './tr';
import { asLocale, resolveLocale } from './resolveLocale';
import { setInstallApiLocale } from '@/lib/apiError';
import { isOne, pluralizeTemplate } from './plural';

export { isOne, singularEn } from './plural';

export type Locale = 'tr' | 'en';

const LOCALE_STORAGE_KEY = 'qubesight-locale';
// Turkish is the source dictionary and the fallback of every lookup, so it is part of the first script. English is as large again (about a
// quarter of a megabyte compressed): a browser that shows Turkish never downloads it, a browser that shows English fetches it as its own file,
// started as early as possible (module load, below). Until it has arrived the provider keeps Turkish and the page stays hidden (qs-locale-pending).
const DICTS: { tr: Dict; en?: Dict } = { tr };
let enLoad: Promise<void> | null = null;

/** Makes the dictionary of a language available; resolves at once when it already is. A failed download resolves too (Turkish stays). */
export function loadLocale(l: Locale): Promise<void> {
  if (l !== 'en' || DICTS.en) return Promise.resolve();
  if (!enLoad) {
    enLoad = import('./en')
      .then((m) => { DICTS.en = m.default; })
      .catch(() => { enLoad = null; });
  }
  return enLoad;
}

/** True when texts of this language can be shown now. */
export function localeReady(l: Locale): boolean {
  return l === 'tr' || !!DICTS.en;
}

if (typeof window === 'undefined') {
  // Server render and the static tests (Node): both languages are there from the start. The browser bundle drops this branch.
  // eslint-disable-next-line @typescript-eslint/no-require-imports
  DICTS.en = (require('./en') as { default: Dict }).default;
}

const dictOf = (l: Locale): Dict => (l === 'en' ? DICTS.en ?? DICTS.tr : DICTS.tr);

function lookup(dict: Dict, key: string): string | undefined {
  let node: unknown = dict;
  for (const part of key.split('.')) {
    if (node && typeof node === 'object' && part in (node as Record<string, unknown>)) {
      node = (node as Record<string, unknown>)[part];
    } else {
      return undefined;
    }
  }
  return typeof node === 'string' ? node : undefined;
}

// Singular form: when {n} is 1 and `<key>One` exists in the dictionary it is used ("Every hour"); otherwise the plural/general text,
// whose "{x} <plural noun>" parts become singular in English when x is 1 (plural.ts: "1 row").
function pick(locale: Locale, key: string, params?: Record<string, string | number>): string {
  if (params && isOne(params.n)) {
    const one = lookup(dictOf(locale), `${key}One`) ?? lookup(DICTS.tr, `${key}One`);
    if (one !== undefined) return one;
  }
  return lookup(dictOf(locale), key) ?? lookup(DICTS.tr, key) ?? key;
}

function format(asked: Locale, key: string, params?: Record<string, string | number>): string {
  // A language whose dictionary has not arrived yet is answered in Turkish as a whole (Turkish text with Turkish plural rules).
  const locale: Locale = localeReady(asked) ? asked : 'tr';
  let s = pluralizeTemplate(locale, pick(locale, key, params), params);
  if (params) {
    for (const [k, v] of Object.entries(params)) s = s.replaceAll(`{${k}}`, String(v));
  }
  return s;
}

// For non-component code (lib/api, lib/auth, lib/capabilities...): translates
// according to the saved language preference. Needs no React context; reads the current language on every call.
// The installation's language (GET /api/v1/auth/login-info -> default_language); used when the user has not chosen a language.
let installDefaultLocale: Locale | null = null;

function storedLocale(): Locale | null {
  try {
    if (typeof window !== 'undefined') return asLocale(window.localStorage.getItem(LOCALE_STORAGE_KEY));
  } catch {
    /* default language if localStorage is inaccessible */
  }
  return null;
}

// A browser that chose English starts the download while the rest of the page is still loading.
if (typeof window !== 'undefined' && storedLocale() === 'en') void loadLocale('en');

export function getStaticLocale(): Locale {
  return resolveLocale(storedLocale(), installDefaultLocale);
}

export function translate(key: string, params?: Record<string, string | number>): string {
  return format(getStaticLocale(), key, params);
}

// The browser's language preference (independent of the saved choice): 'tr' if the first preference is Turkish, 'en' for all other languages.
export function browserLocale(): Locale {
  if (typeof navigator === 'undefined') return 'en';
  const first = (navigator.languages && navigator.languages[0]) || navigator.language || '';
  return first.toLowerCase().startsWith('tr') ? 'tr' : 'en';
}

export function translateIn(locale: Locale, key: string, params?: Record<string, string | number>): string {
  return format(locale, key, params);
}

const I18nContext = createContext<{
  locale: Locale;
  setLocale: (l: Locale) => void;
  t: (key: string, params?: Record<string, string | number>) => string;
}>({
  locale: 'tr',
  setLocale: () => {},
  t: (key) => key,
});

export function I18nProvider({ children }: { children: React.ReactNode }) {
  const [locale, setLocaleState] = useState<Locale>('tr');

  useEffect(() => {
    const stored = storedLocale();
    if (stored) {
      let alive = true;
      let reveal: number | undefined;
      // English texts are a file of their own: the switch (and the reveal of the page) waits for it.
      void loadLocale(stored).then(() => {
        if (!alive) return;
        setLocaleState(localeReady(stored) ? stored : 'tr');
        document.documentElement.lang = localeReady(stored) ? stored : 'tr';
        reveal = window.setTimeout(() => document.documentElement.classList.remove('qs-locale-pending'), 60);
      });
      return () => { alive = false; window.clearTimeout(reveal); };
    }
    // The user has not chosen a language in this browser: the installation's language (read signed out; the login page opens in this language too).
    let alive = true;
    fetch('/api/v1/auth/login-info', { credentials: 'include', headers: { Accept: 'application/json' } })
      .then((r) => (r.ok ? r.json() : null))
      .then((info) => {
        const def = asLocale(info?.default_language);
        if (!alive || !def || storedLocale()) return;
        return loadLocale(def).then(() => {
          if (!alive || storedLocale() || !localeReady(def)) return;
          installDefaultLocale = def;
          setInstallApiLocale(def);
          setLocaleState(def);
          document.documentElement.lang = def;
        });
      })
      .catch(() => { /* old default if the info cannot be fetched */ });
    return () => { alive = false; };
  }, []);

  const setLocale = useCallback((l: Locale) => {
    // The choice is stored at once; the texts switch when the language's dictionary is there (English is fetched on first use).
    window.localStorage.setItem(LOCALE_STORAGE_KEY, l);
    void loadLocale(l).then(() => {
      if (!localeReady(l) || storedLocale() !== l) return;
      setLocaleState(l);
      document.documentElement.lang = l;
    });
  }, []);

  const t = useCallback(
    (key: string, params?: Record<string, string | number>) => format(locale, key, params),
    [locale]
  );

  return <I18nContext.Provider value={{ locale, setLocale, t }}>{children}</I18nContext.Provider>;
}

export function useI18n() {
  return useContext(I18nContext);
}
