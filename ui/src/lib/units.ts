// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Language-independent pure formatting logic (no React/DOM/@ alias): lib/format wraps these with the selected language;
// scripts/ui-format.test.cjs loads it directly.

export type UnitLocale = 'tr' | 'en';

/**
 * Short number for chart axes: 750, 1.5K, 2.25K, 3K, 1.2M. At most two decimals: on an axis starting from zero Recharts' "nice"
 * steps (1/2/2.5/5 x 10^k) are at least a quarter of the smallest value, and two decimals always tell two neighbouring ticks apart (otherwise
 * 1500 and 2250 both became "2K").
 */
export function compactNumber(n: number, locale: UnitLocale): string {
  if (!Number.isFinite(n)) return '—';
  const intl = locale === 'en' ? 'en-US' : 'tr-TR';
  const nf = (v: number, digits: number) => new Intl.NumberFormat(intl, { maximumFractionDigits: digits }).format(v);
  const abs = Math.abs(n);
  if (abs >= 1e9) return `${nf(n / 1e9, 2)}B`;
  if (abs >= 1e6) return `${nf(n / 1e6, 2)}M`;
  if (abs >= 1e3) return `${nf(n / 1e3, 2)}K`;
  return nf(n, 2);
}

/**
 * Count for dashboard cards: values below 10.000 stay exact (4.079); from there Intl compact notation with one decimal in the app language
 * (TR "526 B", "1,2 Mn", "3,4 Mr"; EN "526K", "1.2M", "3.4B"). A non-zero value never shows as 0 (below 10.000 nothing is rounded to a whole).
 */
export function compactCount(n: number, locale: UnitLocale): string {
  if (!Number.isFinite(n)) return '—';
  const intl = locale === 'en' ? 'en-US' : 'tr-TR';
  if (Math.abs(n) < 10000) return new Intl.NumberFormat(intl).format(n);
  return new Intl.NumberFormat(intl, { notation: 'compact', maximumFractionDigits: 1 }).format(n);
}

const AGO_UNITS: Record<UnitLocale, { s: string; m: string; h: string; d: string; sep: string; ago: string; now: string }> = {
  tr: { s: 'sn', m: 'dk', h: 'sa', d: 'g', sep: ' ', ago: '{t} önce', now: 'az önce' },
  en: { s: 's', m: 'm', h: 'h', d: 'd', sep: '', ago: '{t} ago', now: 'just now' },
};

/** Elapsed time in one unit: TR "42 sn", "5 dk", "3 sa", "2 g"; EN "42s", "5m", "3h", "2d". Hours up to 48 hours, then days. */
export function agoDuration(seconds: number, locale: UnitLocale): string {
  const u = AGO_UNITS[locale];
  const s = Math.max(0, Math.round(seconds));
  if (s < 60) return `${s}${u.sep}${u.s}`;
  if (s < 3600) return `${Math.floor(s / 60)}${u.sep}${u.m}`;
  if (s < 172800) return `${Math.floor(s / 3600)}${u.sep}${u.h}`;
  return `${Math.floor(s / 86400)}${u.sep}${u.d}`;
}

/** Elapsed time with an "ago" suffix ("3h ago" in EN, the Turkish equivalent in TR); under 5 seconds "just now". */
export function agoPhrase(seconds: number, locale: UnitLocale): string {
  const u = AGO_UNITS[locale];
  if (Math.round(seconds) < 5) return u.now;
  return u.ago.replace('{t}', agoDuration(seconds, locale));
}

/**
 * Server time values meaning "never happened": empty, Go's zero time ("0001-01-01T00:00:00Z") and the Unix epoch ("1970-01-01 00:00:00")
 * that ClickHouse returns from max() on an empty set. These are not shown as dates.
 */
export function isUnsetTimestamp(v?: string | null): boolean {
  const s = (v || '').trim();
  return !s || s.startsWith('0001-01-01') || s.startsWith('1970-01-01');
}
