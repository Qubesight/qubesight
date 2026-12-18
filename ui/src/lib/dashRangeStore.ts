// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/**
 * The time range chosen on the Dashboards page (preset or custom from/to) is kept for the browser session, so switching to another tab and back does not
 * reset it to "last 24 hours". Pure helpers: the storage is injected (sessionStorage in the browser), a stored value that is no longer valid is ignored.
 */

export type SummaryRangeId = '24h' | '7d' | '30d' | '1y' | 'custom';
/** The Activity Overview tab: a preset, or a custom range from `from` (ms) to `to` (ms, null = now). */
export interface SummaryRange { range: SummaryRangeId; from: number | null; to: number | null }

export type TabsWindow = '24' | '168' | '720' | '8760' | 'custom';
/** The other Dashboards tabs share one range; a custom range keeps the two datetime-local strings of its inputs. */
export interface TabsRange { win: TabsWindow; from: string; to: string }

export interface KeyValueStore { getItem(k: string): string | null; setItem(k: string, v: string): void }

const SUMMARY_KEY = 'qs.dash.summaryRange.v1';
const TABS_KEY = 'qs.dash.tabsRange.v1';
const SUMMARY_IDS: readonly string[] = ['24h', '7d', '30d', '1y', 'custom'];
const TABS_WINS: readonly string[] = ['24', '168', '720', '8760', 'custom'];

function browserStore(): KeyValueStore | null {
  try {
    return typeof window !== 'undefined' ? window.sessionStorage : null;
  } catch {
    return null;
  }
}

const isMs = (v: unknown): v is number => typeof v === 'number' && Number.isFinite(v) && v > 0;

/** Parses a stored summary range; null when it is missing, damaged or not valid now (a custom start in the future, an end before the start). */
export function parseSummaryRange(raw: string | null, now: number): SummaryRange | null {
  if (!raw) return null;
  try {
    const o = JSON.parse(raw) as Partial<SummaryRange> | null;
    if (!o || typeof o.range !== 'string' || !SUMMARY_IDS.includes(o.range)) return null;
    if (o.range !== 'custom') return { range: o.range as SummaryRangeId, from: null, to: null };
    if (!isMs(o.from) || o.from >= now) return null;
    if (o.to !== null && o.to !== undefined && (!isMs(o.to) || o.to <= o.from)) return null;
    return { range: 'custom', from: o.from, to: o.to ?? null };
  } catch {
    return null;
  }
}

export function loadSummaryRange(now = Date.now(), store: KeyValueStore | null = browserStore()): SummaryRange | null {
  try {
    return parseSummaryRange(store ? store.getItem(SUMMARY_KEY) : null, now);
  } catch {
    return null;
  }
}

export function saveSummaryRange(r: SummaryRange, store: KeyValueStore | null = browserStore()): void {
  try {
    store?.setItem(SUMMARY_KEY, JSON.stringify(r));
  } catch {
    /* storage blocked or full: the range is simply not kept */
  }
}

const inputMs = (s: unknown): number => (typeof s === 'string' && s ? Date.parse(s) : NaN);

/** Parses the stored range of the other tabs; a custom range needs a valid start and, when an end is given, an end after it. */
export function parseTabsRange(raw: string | null): TabsRange | null {
  if (!raw) return null;
  try {
    const o = JSON.parse(raw) as Partial<TabsRange> | null;
    if (!o || typeof o.win !== 'string' || !TABS_WINS.includes(o.win)) return null;
    if (o.win !== 'custom') return { win: o.win as TabsWindow, from: '', to: '' };
    const from = inputMs(o.from);
    if (Number.isNaN(from)) return null;
    const to = o.to ? inputMs(o.to) : null;
    if (to !== null && (Number.isNaN(to) || to <= from)) return null;
    return { win: 'custom', from: o.from as string, to: o.to ? (o.to as string) : '' };
  } catch {
    return null;
  }
}

export function loadTabsRange(store: KeyValueStore | null = browserStore()): TabsRange | null {
  try {
    return parseTabsRange(store ? store.getItem(TABS_KEY) : null);
  } catch {
    return null;
  }
}

export function saveTabsRange(r: TabsRange, store: KeyValueStore | null = browserStore()): void {
  try {
    store?.setItem(TABS_KEY, JSON.stringify(r));
  } catch {
    /* storage blocked or full: the range is simply not kept */
  }
}
