// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Bucket filling for time-series charts. The server returns only buckets with events; on a categorical axis the chart skips empty hours
// (a 1.5 hour gap is invisible) or an area line passes over empty hours and shows traffic there as if it existed.
// Here every bucket of the requested window is produced in order, and missing ones are filled with a zero-valued row.
// Pure module (no React/DOM/@ alias): scripts/series-fill.test.cjs loads it directly.

interface FillOptions<T> {
  /** Bucket width (ms): 5 min, 1 h, 1 day... */
  stepMs: number;
  /** Start of the window (ms, inclusive). If absent the first data bucket. */
  from?: number | null;
  /** End of the window (ms, exclusive). If absent the end of the last data bucket. */
  to?: number | null;
  /** Time of the row (ms). */
  time: (row: T) => number;
  /** Row with zero values for an empty bucket. */
  blank: (bucketStart: number) => T;
  /** No more buckets than this are produced (e.g. an "all time" window starts at 1970): the window is first narrowed to the first data, and if it still does not fit the data is returned as is. */
  maxBuckets?: number;
}

/** Floors the time to its bucket (UTC aligned). */
export function floorTo(ts: number, stepMs: number): number {
  return Math.floor(ts / stepMs) * stepMs;
}

/**
 * Places rows into buckets and fills the window's empty buckets with zero rows; the result is sorted oldest to newest.
 * A second row falling into the same bucket is ignored: if summing is needed the caller first sums by bucket.
 * Data buckets outside the window are not lost; the window widens enough to cover them.
 */
export function fillTimeBuckets<T>(rows: readonly T[], o: FillOptions<T>): T[] {
  const step = o.stepMs;
  const max = o.maxBuckets ?? 10000;
  if (!(step > 0)) return [...rows];
  const byBucket = new Map<number, T>();
  for (const r of rows) {
    const ts = o.time(r);
    if (!Number.isFinite(ts)) continue;
    const b = floorTo(ts, step);
    if (!byBucket.has(b)) byBucket.set(b, r);
  }
  const keys = [...byBucket.keys()].sort((a, b) => a - b);
  const first = keys.length ? keys[0] : undefined;
  const last = keys.length ? keys[keys.length - 1] : undefined;

  let start = o.from !== undefined && o.from !== null && Number.isFinite(o.from) ? floorTo(o.from, step) : first;
  let end = o.to !== undefined && o.to !== null && Number.isFinite(o.to) ? o.to : last !== undefined ? last + step : undefined;
  if (start === undefined || end === undefined) return [];
  if (first !== undefined && last !== undefined) {
    start = Math.min(start, first);
    end = Math.max(end, last + step);
  }
  const count = (s: number, e: number) => Math.ceil((e - s) / step);
  if (count(start, end) > max) {
    // Very wide window (e.g. 1970 to today): only the range where data exists is filled.
    if (first === undefined || last === undefined) return [];
    start = first;
    if (count(start, end) > max) end = last + step;
    if (count(start, end) > max) return keys.map((k) => byBucket.get(k) as T);
  }
  const out: T[] = [];
  for (let b = start; b < end; b += step) out.push(byBucket.get(b) ?? o.blank(b));
  return out;
}

/** Converts the UTC time the server gives without a time zone suffix ("2026-10-27 13:00", "2026-10-27") to ms; NaN if it cannot be parsed. */
export function parseUtcStamp(v: string | null | undefined): number {
  if (!v) return NaN;
  const s = v.trim();
  if (/^\d{4}-\d{2}-\d{2}$/.test(s)) return Date.parse(`${s}T00:00:00Z`);
  const hasZone = /(?:Z|[+-]\d{2}:?\d{2})$/i.test(s);
  const iso = s.replace(' ', 'T');
  return Date.parse(hasZone ? iso : /T\d{2}:\d{2}$/.test(iso) ? `${iso}:00Z` : `${iso}Z`);
}

/** Converts a time to an RFC 3339 UTC string with an explicit zone ("2026-12-05 10:52:47" -> "2026-12-05T10:52:47.000Z"). Server time
 *  without a zone suffix is taken as UTC (parseUtcStamp); zoned text denotes the same instant. An unparseable value is returned as is. */
export function utcIso(v: string | null | undefined): string {
  const ms = parseUtcStamp(v);
  return Number.isNaN(ms) ? String(v ?? '') : new Date(ms).toISOString();
}

/** ms -> the server's hourly bucket format ("2026-10-27 13:00", UTC). */
export function utcHourStamp(ts: number): string {
  return new Date(ts).toISOString().slice(0, 16).replace('T', ' ');
}

/** ms -> day bucket ("2026-10-27"; the bucket is kept as UTC midnight). */
export function utcDayStamp(ts: number): string {
  return new Date(ts).toISOString().slice(0, 10);
}

/** Series steps (ms): hour, 6 hours, day, week, 30 days. */
const SERIES_STEPS = [3_600_000, 6 * 3_600_000, 86_400_000, 7 * 86_400_000, 30 * 86_400_000] as const;

/**
 * The finest step that does not exceed the number of points the chart can draw. In the "All" window an hourly series becomes tens of thousands of points
 * (about 25,000 once gaps are filled) and the browser freezes while drawing the chart.
 */
export function pickSeriesStep(spanMs: number, maxPoints = 400): number {
  for (const s of SERIES_STEPS) if (spanMs / s <= maxPoints) return s;
  return SERIES_STEPS[SERIES_STEPS.length - 1];
}

/** Aggregates rows into step buckets (sumKeys fields are summed); the bucket key is written with stamp(bucket start). */
export function sumIntoBuckets<T extends Record<string, unknown>>(rows: readonly T[], stepMs: number, time: (r: T) => number, key: keyof T & string,
  stamp: (ts: number) => string, sumKeys: readonly (keyof T & string)[]): T[] {
  const by = new Map<number, T>();
  for (const r of rows) {
    const ts = time(r);
    if (!Number.isFinite(ts)) continue;
    const b = floorTo(ts, stepMs);
    const acc = by.get(b) ?? ({ ...r, [key]: stamp(b), ...Object.fromEntries(sumKeys.map((k) => [k, 0])) } as T);
    for (const k of sumKeys) (acc as Record<string, unknown>)[k] = (Number(acc[k]) || 0) + (Number(r[k]) || 0);
    by.set(b, acc);
  }
  return [...by.entries()].sort((a, b) => a[0] - b[0]).map((e) => e[1]);
}
