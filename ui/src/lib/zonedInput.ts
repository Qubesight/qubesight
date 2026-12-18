// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Conversion between datetime-local fields and an instant, using the time zone in Settings.
// The browser's own time zone is not used: "14:00" shown in the picker is the same instant as "14:00" in the result table.
// Pure module (no React and no '@/' imports): node scripts/zoned-input.test.cjs loads it directly.

const pad = (n: number) => String(n).padStart(2, '0');

interface WallParts { y: number; mo: number; d: number; h: number; mi: number; s: number }

function wallParts(utcMs: number, timeZone: string): WallParts {
  const parts = new Intl.DateTimeFormat('en-US', {
    timeZone, hourCycle: 'h23', year: 'numeric', month: '2-digit', day: '2-digit',
    hour: '2-digit', minute: '2-digit', second: '2-digit',
  }).formatToParts(new Date(utcMs));
  const get = (type: string) => Number(parts.find((p) => p.type === type)?.value ?? '0');
  return { y: get('year'), mo: get('month'), d: get('day'), h: get('hour') % 24, mi: get('minute'), s: get('second') };
}

/** UTC offset of the time zone at the given instant (ms; for Istanbul +3 h = 10 800 000). */
export function zoneOffsetMs(utcMs: number, timeZone: string): number {
  const w = wallParts(utcMs, timeZone);
  const wallAsUtc = Date.UTC(w.y, w.mo - 1, w.d, w.h, w.mi, w.s);
  return wallAsUtc - (utcMs - (((utcMs % 1000) + 1000) % 1000));
}

/** Instant -> wall clock in the time zone, in datetime-local format ("2026-10-27T14:05" or with seconds "2026-10-27T14:05:09"). */
export function toZonedInput(date: Date | number, timeZone: string, withSeconds = false): string {
  const ms = typeof date === 'number' ? date : date.getTime();
  const w = wallParts(ms, timeZone);
  const base = `${w.y}-${pad(w.mo)}-${pad(w.d)}T${pad(w.h)}:${pad(w.mi)}`;
  return withSeconds ? `${base}:${pad(w.s)}` : base;
}

/** datetime-local value (the time zone's wall clock) -> instant. null for an invalid value. Corrected in two steps across a daylight saving transition. */
export function fromZonedInput(value: string, timeZone: string): Date | null {
  const m = /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2})(?::(\d{2})(?:\.\d+)?)?$/.exec((value || '').trim());
  if (!m) return null;
  const wall = Date.UTC(Number(m[1]), Number(m[2]) - 1, Number(m[3]), Number(m[4]), Number(m[5]), Number(m[6] || 0));
  if (Number.isNaN(wall)) return null;
  let guess = wall - zoneOffsetMs(wall, timeZone);
  guess = wall - zoneOffsetMs(guess, timeZone);
  return new Date(guess);
}

/** Does the picker value (the time zone's wall clock) show the given instant? Comparison is by instant, not by text: when the product time zone setting
 *  arrives later the text in the picker is rewritten to show the same instant ("10:00:00" UTC -> "13:00:00" Istanbul). */
export function isZonedInstant(value: string, timeZone: string, instantMs: number): boolean {
  if (!Number.isFinite(instantMs)) return false;
  const d = fromZonedInput(value, timeZone);
  return !!d && d.getTime() === instantMs;
}

/** The oldest start a dashboard custom range accepts in the picker (the server reads anything older from here): the ClickHouse DateTime floor. */
export const RANGE_FLOOR_INPUT = '1970-01-01T00:00';

/** Is the calendar year of two instants the same in the time zone? (Used to show the year in a range label only when it is not the current year.) */
export function sameYearInZone(a: Date | number, b: Date | number, timeZone: string): boolean {
  const year = (d: Date | number) => new Intl.DateTimeFormat('en-US', { timeZone, year: 'numeric' }).format(d);
  return year(a) === year(b);
}

/**
 * API query suffix of a dashboard range. For a preset window "&hours=N"; for a custom range the picker values are interpreted in the time zone:
 * "&from=..&to=..", if the end is empty only "&from=.." (the server treats an empty end as "now"; so the query does not change on every render).
 * If the start is empty or invalid the custom range is not set up yet: 24 hours.
 */
export function dashRangeQuery(win: string, from: string, to: string, timeZone: string): string {
  if (win !== 'custom') return `&hours=${win}`;
  const f = from ? fromZonedInput(from, timeZone) : null;
  if (!f) return '&hours=24';
  let q = `&from=${encodeURIComponent(f.toISOString())}`;
  if (to) {
    const t = fromZonedInput(to, timeZone);
    if (!t) return '&hours=24';
    q += `&to=${encodeURIComponent(t.toISOString())}`;
  }
  return q;
}

/**
 * The one date-time shape of the UI, in both languages: "5 Dec 2026 14:05" / "5 Ara 2026 14:05" (day, short month, year, 24-hour time).
 * time: 'minute' (default), 'second' (event and audit lists), 'ms' (event timelines), 'none' (day only: "5 Dec 2026").
 * year: false drops the year (axis ticks, rows of a short window); date: false keeps the time only ("14:05:09").
 */
export interface DateShape {
  time?: 'none' | 'minute' | 'second' | 'ms';
  year?: boolean;
  date?: boolean;
  /** Short weekday in front ("Sat 5 Dec 2026 14:05"), for schedules. */
  weekday?: boolean;
}

/** Formats a valid Date in the given zone with the shared shape; TR for a tr* locale, EN otherwise. */
export function shapeDate(date: Date, shape: DateShape, locale: string, timeZone: string): string {
  const time = shape.time ?? 'minute';
  const parts = new Intl.DateTimeFormat(locale.startsWith('tr') ? 'tr-TR' : 'en-US', {
    weekday: 'short', day: 'numeric', month: 'short', year: 'numeric', hour: '2-digit', minute: '2-digit', second: '2-digit', hourCycle: 'h23', timeZone,
    ...(time === 'ms' ? { fractionalSecondDigits: 3 } : {}),
  } as Intl.DateTimeFormatOptions).formatToParts(date);
  const p = (type: Intl.DateTimeFormatPartTypes) => parts.find((x) => x.type === type)?.value ?? '';
  const out: string[] = [];
  if (shape.weekday && shape.date !== false) out.push(p('weekday'));
  if (shape.date !== false) out.push(shape.year === false ? `${p('day')} ${p('month')}` : `${p('day')} ${p('month')} ${p('year')}`);
  if (time !== 'none') {
    let clock = `${p('hour')}:${p('minute')}`;
    if (time === 'second' || time === 'ms') clock += `:${p('second')}`;
    if (time === 'ms') clock += `.${p('fractionalSecond')}`;
    out.push(clock);
  }
  return out.join(' ');
}

/**
 * Formats an instant in the given time zone with seconds and appends the zone name: "24 Nov 2026 10:05:00 (Europe/Istanbul)".
 * Label and value are in the same zone. If the zone name is not recognized the value is shown in UTC and the label becomes "UTC"
 * (a wrong label is never written).
 */
export function formatInZoneLabeled(value: string | number | Date, timeZone: string, locale = 'en-US'): string {
  const date = value instanceof Date ? value : new Date(value);
  if (Number.isNaN(date.getTime())) return String(value);
  let zone = (timeZone || '').trim() || 'UTC';
  try { new Intl.DateTimeFormat('en-US', { timeZone: zone }); } catch { zone = 'UTC'; }
  return `${shapeDate(date, { time: 'second' }, locale, zone)} (${zone})`;
}
