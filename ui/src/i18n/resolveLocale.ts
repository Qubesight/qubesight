// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// UI language selection (pure module; node scripts/i18n-default-locale.test.cjs loads it directly).
// Priority: the language the user chose in this browser -> the installation's language (login page info default_language; the web wizard's language or
// install.sh --language) -> the old default, Turkish.

export type UiLocale = 'tr' | 'en';

export function asLocale(v: unknown): UiLocale | null {
  return v === 'tr' || v === 'en' ? v : null;
}

export function resolveLocale(stored: unknown, installDefault: unknown): UiLocale {
  return asLocale(stored) ?? asLocale(installDefault) ?? 'tr';
}
