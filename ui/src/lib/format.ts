// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Shared UI formatters: number, bytes, duration, date. Pages use these instead of their own copies.
// Number and date formats follow the app's selected language, not the browser's (TR: 1.440, EN: 1,440).

import { getStaticLocale, translate } from '@/i18n';
import { formatShape, parseServerDate } from '@/lib/timezone';
import { agoDuration, agoPhrase, compactCount, compactNumber, isUnsetTimestamp } from '@/lib/units';

const EMPTY = '—';

/** Intl locale name for the selected app language. */
export const intlLocale = (): string => (getStaticLocale() === 'en' ? 'en-US' : 'tr-TR');

/** Number with thousands separators; a dash if the value is missing. */
export function fmtNum(n?: number | null): string {
  if (n === undefined || n === null || Number.isNaN(n)) return EMPTY;
  return new Intl.NumberFormat(intlLocale()).format(n);
}

/** Byte amount: B (0 decimals), KB/MB (1), GB/TB (2); a dash if missing. */
export function fmtBytes(n?: number | null): string {
  if (n === undefined || n === null || Number.isNaN(n)) return EMPTY;
  if (n < 1024) return `${n} B`;
  const units = ['KB', 'MB', 'GB', 'TB'];
  let v = n / 1024;
  let i = 0;
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024;
    i++;
  }
  return `${fmtFixed(v, i < 2 ? 1 : 2)} ${units[i]}`;
}

/** Bytes per second: "1.5 MB/sn" (TR), "1.5 MB/s" (EN); a dash if missing. */
export function fmtRate(bytesPerSec?: number | null): string {
  if (bytesPerSec === undefined || bytesPerSec === null || Number.isNaN(bytesPerSec)) return EMPTY;
  return `${fmtBytes(Math.round(bytesPerSec))}${translate('i18nExtra.lib.perSecond')}`;
}

/** Fixed-decimal number (exactly `digits` places) with the selected language's separator (TR 12,5 / EN 12.5); replaces toFixed, which ignores locale. */
export function fmtFixed(n: number, digits = 1): string {
  return new Intl.NumberFormat(intlLocale(), { minimumFractionDigits: digits, maximumFractionDigits: digits }).format(n);
}

/** Decimal number with the selected language's separator (TR 12,5 / EN 12.5); at most `digits` decimals. A dash if missing. */
export function fmtDecimal(n?: number | null, digits = 1): string {
  if (n === undefined || n === null || Number.isNaN(n)) return EMPTY;
  return new Intl.NumberFormat(intlLocale(), { maximumFractionDigits: digits }).format(n);
}

/** Duration in seconds: "1 sa 5 dk", "42 sn". 0/missing -> a dash. */
export function fmtDuration(sec?: number | null, locale?: string): string {
  if (!sec || sec <= 0) return EMPTY;
  const en = (locale || getStaticLocale()) === 'en';
  const [s, m, h] = en ? ['s', 'm', 'h'] : ['sn', 'dk', 'sa'];
  if (sec < 60) return `${sec} ${s}`;
  const mins = Math.floor(sec / 60);
  const rest = Math.round(sec % 60);
  if (mins < 60) return rest > 0 ? `${mins} ${m} ${rest} ${s}` : `${mins} ${m}`;
  const hours = Math.floor(mins / 60);
  const remM = mins % 60;
  return remM > 0 ? `${hours} ${h} ${remM} ${m}` : `${hours} ${h}`;
}

/** Duration in milliseconds; day/hour/minute/second units are resolved by language. */
export function fmtMs(ms?: number | null, units?: { d: string; h: string; m: string }): string {
  if (ms === undefined || ms === null) return EMPTY;
  const u = { d: translate('i18nExtra.lib.unitDay'), h: translate('i18nExtra.lib.unitHour'), m: translate('i18nExtra.lib.unitMinute'), ...units };
  if (ms >= 86400000) return `${fmtFixed(ms / 86400000, 1)} ${u.d}`;
  if (ms >= 3600000) return `${fmtFixed(ms / 3600000, 1)} ${u.h}`;
  if (ms >= 60000) return `${fmtFixed(ms / 60000, 1)} ${u.m}`;
  if (ms >= 1000) return `${fmtFixed(ms / 1000, 2)} ${translate('i18nExtra.lib.unitSecond')}`;
  return `${fmtNum(Math.round(ms))} ms`;
}

// Every date of the UI has one shape (lib/timezone.tsx formatShape): "5 Dec 2026 14:05" / "5 Ara 2026 14:05"; seconds only where a list
// of events needs them (fmtTimeSec), the day alone as "5 Dec 2026" (fmtDate, fmtDay). Go's zero time ("0001-01-01T00:00:00Z") and
// ClickHouse's empty max() (1970-01-01) mean "never happened"; they are shown as a dash.

/** Date + time in the Settings time zone: "5 Dec 2026 14:05". */
export function fmtTime(v?: string | null): string {
  if (isUnsetTimestamp(v)) return EMPTY;
  return formatShape(v as string);
}

/** Date + time with seconds, for event and audit lists: "5 Dec 2026 14:05:09". */
export function fmtTimeSec(v?: string | null): string {
  if (isUnsetTimestamp(v)) return EMPTY;
  return formatShape(v as string, { time: 'second' });
}

const ageSeconds = (v?: string | null): number | null => {
  if (!v) return null;
  const d = new Date(v).getTime();
  if (Number.isNaN(d)) return null;
  return Math.max(0, (Date.now() - d) / 1000);
};

/** Elapsed time, one unit, in the selected language: TR "42 sn", "5 dk", "3 sa", "2 g"; EN "42s", "5m", "3h", "2d". A dash if missing.
 * Use this when the text itself carries the "ago" suffix ("last scan {t} ago"); otherwise fmtRelative. */
export function fmtAgo(v?: string | null): string {
  const s = ageSeconds(v);
  return s === null ? EMPTY : agoDuration(s, getStaticLocale());
}

/** Relative time with suffix: "3h ago" in EN (the Turkish equivalent in TR); within a few seconds "just now". A dash if missing. */
export function fmtRelative(v?: string | null): string {
  const s = ageSeconds(v);
  return s === null ? EMPTY : agoPhrase(s, getStaticLocale());
}

/** Count on a dashboard card: exact below 10.000, otherwise compact (TR "1,2 Mn", EN "1.2M"). Pair it with `fmtCountExact` for the hover text. */
export function fmtCount(n?: number | null): string {
  if (n === undefined || n === null || Number.isNaN(Number(n))) return EMPTY;
  return compactCount(Number(n), getStaticLocale());
}

/** The exact number behind a compact `fmtCount`, or undefined when both read the same (nothing to add on hover). */
export function fmtCountExact(n?: number | null): string | undefined {
  if (n === undefined || n === null || Number.isNaN(Number(n))) return undefined;
  const exact = fmtNum(Number(n));
  return exact === fmtCount(n) ? undefined : exact;
}

/** Short number for chart axes (750, 1.5K, 2.25K, 1.2M); neighbouring axis ticks never get the same label. */
export function fmtCompact(n?: number | null): string {
  if (n === undefined || n === null || Number.isNaN(Number(n))) return EMPTY;
  return compactNumber(Number(n), getStaticLocale());
}

/** Stream row time: only the time ("14:05:09") if today, otherwise "5 Dec 14:05:09"; the time zone is the one in Settings. */
export function fmtClockOrDate(v?: string | null): string {
  if (!v) return EMPTY;
  const d = parseServerDate(v);
  if (Number.isNaN(d.getTime())) return EMPTY;
  const day = (x: Date) => formatShape(x, { time: 'none' });
  return formatShape(d, { time: 'second', date: day(d) !== day(new Date()), year: false });
}

/** Date+time in the time zone, same shape as fmtDateTime; 1970 and earlier (empty date) give a dash. */
export function fmtShortTime(v?: string | null): string {
  if (!v) return EMPTY;
  const d = new Date(v);
  if (Number.isNaN(d.getTime()) || d.getFullYear() <= 1970) return EMPTY;
  return formatShape(d);
}

/** Calendar day ("2026-11-30" or "20261130") as "30 Kas 2026" / "30 Nov 2026"; the day is not shifted by the time zone. */
export function fmtDay(v?: string | null): string {
  if (!v) return EMPTY;
  const m = /^(\d{4})-?(\d{2})-?(\d{2})/.exec(v);
  if (!m) return v;
  const d = new Date(Date.UTC(Number(m[1]), Number(m[2]) - 1, Number(m[3])));
  if (Number.isNaN(d.getTime())) return v;
  return formatShape(d, { time: 'none' }, intlLocale(), 'UTC');
}

/** A wall-clock date-time that is already in the right zone ("2026-11-30T14:05", "2026-11-30 14:05:09": a picker value, a source's own
 * timestamp text) in the UI shape "30 Nov 2026 14:05", without moving it to another zone. Text that is not such a value is returned as is. */
export function fmtWallClock(v?: string | null): string {
  if (!v) return EMPTY;
  const m = /^(\d{4})-(\d{2})-(\d{2})[T ](\d{2}):(\d{2})/.exec(v);
  if (!m) return v;
  const d = new Date(Date.UTC(Number(m[1]), Number(m[2]) - 1, Number(m[3]), Number(m[4]), Number(m[5])));
  return Number.isNaN(d.getTime()) ? v : formatShape(d, {}, intlLocale(), 'UTC');
}

/** "12 Oct 2026" in the time zone; a zero date ("0001-01-01", "1970-01-01") or an empty value gives a dash. */
export function fmtDate(v?: string | null, locale: string = intlLocale()): string {
  if (!v || isUnsetTimestamp(v)) return EMPTY;
  return formatShape(v, { time: 'none' }, locale);
}

/** "12 Oct 2026 14:05" in the time zone; an empty or zero-date value gives a dash. */
export function fmtDateTime(v?: string | null, locale: string = intlLocale()): string {
  if (!v || isUnsetTimestamp(v)) return EMPTY;
  return formatShape(v, {}, locale);
}

/** Percentage: TR "%73,2", EN "73.2%"; the value is given in the 0-100 range; a dash if missing. */
export function fmtPct(n?: number | null, digits = 1): string {
  if (n === undefined || n === null || Number.isNaN(n)) return EMPTY;
  return new Intl.NumberFormat(intlLocale(), { style: 'percent', minimumFractionDigits: 0, maximumFractionDigits: digits }).format(n / 100);
}

/** Writes consecutive ports as ranges: [9092, 19090, 19091, 19092] -> "9092, 19090-19092". */
export function portRanges(ports: number[]): string {
  const ps = [...new Set(ports)].sort((a, b) => a - b);
  const out: string[] = [];
  for (let i = 0; i < ps.length; i++) {
    let j = i;
    while (j + 1 < ps.length && ps[j + 1] === ps[j] + 1) j++;
    out.push(j - i >= 2 ? `${ps[i]}–${ps[j]}` : j > i ? `${ps[i]}, ${ps[j]}` : String(ps[i]));
    i = j;
  }
  return out.join(', ');
}
