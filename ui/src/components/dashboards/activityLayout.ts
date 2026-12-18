// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Dashboards layout: the widget registry of every card tab (ids, default width, minimum width, home tab) and the pure layout logic. No React and
// no imports, so the reducer can be tested on its own (scripts/activity-layout.test.cjs).
//
// A layout is the versioned JSON { v: 1, items: [{ id, w }], hidden?: [id] }. `w` is a width in 60ths of the row (12 = a fifth,
// 15 = a quarter, 20 = a third, 25 = five twelfths, 30 = half, 40 = two thirds, 60 = the full row). `hidden` lists the tab's default widgets
// the user removed, so a later release that ships a new default widget can append it without bringing removed ones back.

export const LAYOUT_VERSION = 1;
export const ROW_UNITS = 60;
/** The widths the width control offers, narrow to wide. */
export const WIDTHS = [12, 15, 20, 25, 30, 40, 60] as const;
export type Width = (typeof WIDTHS)[number];

/** The Dashboards tabs that are made of cards. Each has its own saved layout and a default made of its own widgets. */
export type TabId = 'summary' | 'security' | 'optimization' | 'audit';
export const TAB_IDS: readonly TabId[] = ['summary', 'security', 'optimization', 'audit'];
/** Kept as an alias for the picker's grouping (a chart is grouped under the tab it comes from). */
export type WidgetSource = TabId;

/**
 * How tall the row a widget sits in is on a large screen: `auto` = as tall as its content, the others share the free screen height with
 * the weights of the old fixed layouts (see ROW_CLASS in ActivityGrid.tsx).
 */
export type RowKind = 'auto' | 'fill' | 'hourly' | 'tall' | 'band1' | 'band2' | 'thin' | 'ranked';

export interface WidgetDef {
  id: string;
  /** Dictionary key of the card title (also its name in the picker). */
  titleKey: string;
  /** The tab the chart comes from; the picker groups by it and the tab's default layout is made of its widgets. */
  tab: TabId;
  defaultW: Width;
  /** Narrowest width the control allows. */
  minW: Width;
  row: RowKind;
  /** Least height in px a card needs to stay readable on a large screen (0 = as tall as its content). A row is never shorter than its tallest minimum; when the rows need more than the screen gives, the tab scrolls. */
  minH: number;
}

const W = (id: string, titleKey: string, tab: TabId, defaultW: Width, minW: Width, row: RowKind = 'auto', minH = 0): WidgetDef => ({ id, titleKey, tab, defaultW, minW, row, minH });

// The widgets of a tab, in order, reproduce the layout the tab had before it became customizable (rows follow from the widths: a row is
// full at 60). Widgets of other tabs are offered in the picker only.
export const WIDGETS: readonly WidgetDef[] = [
  // Activity summary: key figures; volume chart, posture and latest activity (this row takes the free height); command breakdown and
  // the four ranked lists.
  W('kpi', 'homeX.layout.w.kpi', 'summary', 60, 30),
  W('volume', 'homeX.eventVolume', 'summary', 20, 20, 'fill', 200),
  W('posture', 'homeX.postureTitle', 'summary', 15, 15, 'fill', 200),
  W('latest', 'homeX.stream.title', 'summary', 25, 20, 'fill', 220),
  W('breakdown', 'homeX.sqlBreakdown', 'summary', 12, 12),
  W('topDbs', 'homeX.top.dbs', 'summary', 12, 12),
  W('topUsers', 'homeX.top.users', 'summary', 12, 12),
  W('topClients', 'homeX.top.clients', 'summary', 12, 12),
  W('topSources', 'homeX.top.sources', 'summary', 12, 12),
  // Security: key figures; categories and actors; alerts and volume.
  W('secKpi', 'homeX.layout.w.secKpi', 'security', 60, 30),
  W('secCats', 'dashSec.catAnalysisTitle', 'security', 30, 20, 'fill', 170),
  W('secActors', 'dashSec.actorsTitle', 'security', 30, 30, 'fill', 170),
  W('secAlerts', 'dashSec.alertsTitle', 'security', 30, 30, 'fill', 170),
  W('secVolume', 'dashSec.volumeTitle', 'security', 30, 20, 'fill', 170),
  // Performance: tiles; hourly flow; response-time distribution and day x hour density; slowest queries, vocabulary, commands.
  W('optKpi', 'homeX.layout.w.optKpi', 'optimization', 60, 30),
  W('optHourly', 'dashOpt.hourlyTitle', 'optimization', 60, 30, 'hourly', 150),
  W('optRt', 'dashOpt.rtDistTitle', 'optimization', 30, 20, 'fill', 170),
  W('optHeat', 'dashOpt.heatTitle', 'optimization', 30, 20, 'fill', 170),
  W('optSlow', 'dashOpt.slowestTitle', 'optimization', 30, 20, 'tall', 190),
  W('optVocab', 'dashOpt.vocabTitle', 'optimization', 15, 15, 'tall', 190),
  W('optVerbs', 'dashOpt.verbsTitle', 'optimization', 15, 15, 'tall', 190),
  // Access and activity: tiles; daily trend and the two distributions; four ranked lists; errors and databases.
  W('auditKpi', 'homeX.layout.w.auditKpi', 'audit', 60, 30),
  W('auditDaily', 'dashAudit.dailyTrendTitle', 'audit', 30, 20, 'band1', 170),
  W('auditClasses', 'dashAudit.classDistTitle', 'audit', 15, 15, 'band1', 170),
  W('auditSources', 'dashAudit.sourceDistTitle', 'audit', 15, 15, 'band1', 170),
  W('auditLogins', 'dashAudit.loginAnalysisTitle', 'audit', 15, 15, 'band2', 170),
  W('auditUsers', 'dashAudit.topDbUsers', 'audit', 15, 15, 'band2', 170),
  W('auditObjects', 'dashAudit.topObjects', 'audit', 15, 15, 'band2', 170),
  W('auditClients', 'dashAudit.topClientIps', 'audit', 15, 15, 'band2', 170),
  W('auditErrors', 'dashAudit.errorMessages', 'audit', 40, 20, 'thin', 100),
  W('auditDbs', 'dashAudit.topDatabases', 'audit', 20, 15, 'thin', 100),
];

/** Ids of the first release's extra charts (they are real widgets of their own tab now); a stored layout is read through this table. */
const ID_ALIASES: Record<string, string> = { heat: 'optHeat', perfHourly: 'optHourly' };

const BY_ID = new Map(WIDGETS.map((w) => [w.id, w]));
export const widgetDef = (id: string): WidgetDef | undefined => BY_ID.get(id);
const isDefaultOf = (id: string, tab: TabId) => BY_ID.get(id)?.tab === tab;

export interface LayoutItem { id: string; w: number }
export interface Layout { v: number; items: LayoutItem[]; hidden?: string[] }

export function defaultLayout(tab: TabId = 'summary'): Layout {
  return { v: LAYOUT_VERSION, items: WIDGETS.filter((w) => w.tab === tab).map((w) => ({ id: w.id, w: w.defaultW })) };
}

/** The allowed width closest to `w` that is not below the widget's minimum. */
export function fitWidth(id: string, w: unknown): number {
  const def = BY_ID.get(id);
  if (!def) return ROW_UNITS;
  const n = typeof w === 'number' && Number.isFinite(w) ? w : def.defaultW;
  const allowed = WIDTHS.filter((x) => x >= def.minW);
  return allowed.reduce((best, x) => (Math.abs(x - n) < Math.abs(best - n) ? x : best), allowed[0]);
}

/**
 * Reads a stored layout of `tab`. Corrupt input (not JSON, wrong version or shape) gives the tab's default layout. Unknown ids and
 * duplicates are dropped, bad widths are fitted, and the tab's default widgets that the stored layout neither lists nor marks as removed
 * are appended at the end. Widgets of other tabs are kept (a chart can be placed on any tab).
 */
export function parseLayout(raw: unknown, tab: TabId = 'summary'): Layout {
  let data: unknown = raw;
  if (typeof raw === 'string') {
    try { data = JSON.parse(raw); } catch { return defaultLayout(tab); }
  }
  if (!data || typeof data !== 'object') return defaultLayout(tab);
  const d = data as { v?: unknown; items?: unknown; hidden?: unknown };
  if (d.v !== LAYOUT_VERSION || !Array.isArray(d.items)) return defaultLayout(tab);
  const seen = new Set<string>();
  const items: LayoutItem[] = [];
  for (const it of d.items) {
    if (!it || typeof it !== 'object') continue;
    const { id: rawId, w } = it as { id?: unknown; w?: unknown };
    if (typeof rawId !== 'string') continue;
    const id = ID_ALIASES[rawId] ?? rawId;
    if (!BY_ID.has(id) || seen.has(id)) continue;
    seen.add(id);
    items.push({ id, w: fitWidth(id, w) });
  }
  const hidden: string[] = [];
  if (Array.isArray(d.hidden)) {
    for (const rawId of d.hidden) {
      const id = typeof rawId === 'string' ? (ID_ALIASES[rawId] ?? rawId) : '';
      if (isDefaultOf(id, tab) && !seen.has(id) && !hidden.includes(id)) hidden.push(id);
    }
  }
  for (const def of WIDGETS) {
    if (def.tab === tab && !seen.has(def.id) && !hidden.includes(def.id)) items.push({ id: def.id, w: def.defaultW });
  }
  return hidden.length ? { v: LAYOUT_VERSION, items, hidden } : { v: LAYOUT_VERSION, items };
}

export type LayoutAction =
  | { type: 'move'; id: string; to: number }
  | { type: 'moveBy'; id: string; delta: number }
  | { type: 'resize'; id: string; w: number }
  | { type: 'remove'; id: string }
  | { type: 'add'; id: string }
  | { type: 'reset' }
  | { type: 'load'; layout: Layout };

const withHidden = (items: LayoutItem[], hidden: string[]): Layout => (hidden.length ? { v: LAYOUT_VERSION, items, hidden } : { v: LAYOUT_VERSION, items });

export function layoutReducer(state: Layout, a: LayoutAction, tab: TabId = 'summary'): Layout {
  const hidden = state.hidden ?? [];
  switch (a.type) {
    case 'move': {
      const from = state.items.findIndex((i) => i.id === a.id);
      if (from < 0) return state;
      const to = Math.max(0, Math.min(state.items.length - 1, a.to));
      if (to === from) return state;
      const items = state.items.slice();
      const [it] = items.splice(from, 1);
      items.splice(to, 0, it);
      return withHidden(items, hidden);
    }
    case 'moveBy': {
      const from = state.items.findIndex((i) => i.id === a.id);
      return from < 0 ? state : layoutReducer(state, { type: 'move', id: a.id, to: from + a.delta }, tab);
    }
    case 'resize': {
      if (!state.items.some((i) => i.id === a.id)) return state;
      const w = fitWidth(a.id, a.w);
      return withHidden(state.items.map((i) => (i.id === a.id ? { ...i, w } : i)), hidden);
    }
    case 'remove': {
      if (!state.items.some((i) => i.id === a.id)) return state;
      const items = state.items.filter((i) => i.id !== a.id);
      return withHidden(items, isDefaultOf(a.id, tab) && !hidden.includes(a.id) ? [...hidden, a.id] : hidden);
    }
    case 'add': {
      const def = BY_ID.get(a.id);
      if (!def || state.items.some((i) => i.id === a.id)) return state;
      return withHidden([...state.items, { id: a.id, w: def.defaultW }], hidden.filter((h) => h !== a.id));
    }
    case 'reset':
      return defaultLayout(tab);
    case 'load':
      return a.layout;
  }
}

export const sameLayout = (a: Layout, b: Layout): boolean => JSON.stringify(normalize(a)) === JSON.stringify(normalize(b));
const normalize = (l: Layout) => ({ items: l.items, hidden: [...(l.hidden ?? [])].sort() });

/** Every registered widget that is not shown on the tab (removed defaults and charts of all tabs), for the "Add chart" picker. */
export const hiddenWidgets = (l: Layout): WidgetDef[] => WIDGETS.filter((w) => !l.items.some((i) => i.id === w.id));

export interface PackedRow { items: LayoutItem[]; kind: RowKind; /** Least row height in px: the tallest minimum of its widgets (0 = content height). */ minH: number }

/**
 * Groups the items into rows the way a wide screen lays them out: items are placed left to right until the row is full (60 units).
 * The row's height kind is the first non-`auto` kind of its widgets.
 */
export function packRows(items: LayoutItem[]): PackedRow[] {
  const rows: PackedRow[] = [];
  let used = 0;
  for (const it of items) {
    if (!rows.length || used + it.w > ROW_UNITS) { rows.push({ items: [], kind: 'auto', minH: 0 }); used = 0; }
    const row = rows[rows.length - 1];
    row.items.push(it);
    const def = BY_ID.get(it.id);
    const k = def?.row ?? 'auto';
    if (row.kind === 'auto' && k !== 'auto') row.kind = k;
    row.minH = Math.max(row.minH, def?.minH ?? 0);
    used += it.w;
  }
  return rows;
}

/** Share of the free screen height a row of this kind takes (the weights of the old fixed layouts); `auto` rows are as tall as their content. */
export const ROW_WEIGHT: Record<RowKind, number> = { auto: 0, fill: 1, hourly: 0.85, tall: 1.4, band1: 1.2, band2: 1.3, thin: 0.55, ranked: 0 };
/** Height assumed for a content-height row in the model below. */
export const AUTO_ROW_PX = 96;

/**
 * Row heights of a customised layout on a large screen: `availablePx` is the height the card area gets (everything else already taken off).
 * Rows share what is left by weight but never go below their minimum; when the minimums and the content rows need more than is available the
 * area is taller than the screen (`scrolls`) and the tab scrolls. Mirrors the CSS (flex weight, min-height) of ActivityGrid.
 */
export function layoutHeightModel(items: LayoutItem[], availablePx: number, gapPx = 12): { heights: number[]; mins: number[]; total: number; scrolls: boolean } {
  const rows = packRows(items);
  const mins = rows.map((r) => (r.kind === 'auto' ? AUTO_ROW_PX : r.minH));
  const gaps = Math.max(0, rows.length - 1) * gapPx;
  const heights = mins.slice();
  const fixed = rows.reduce((a, r, i) => a + (r.kind === 'auto' ? mins[i] : 0), 0);
  let free = availablePx - gaps - fixed;
  let open = rows.map((r, i) => i).filter((i) => rows[i].kind !== 'auto');
  // Standard flex resolution: a row whose share is below its minimum is frozen at the minimum, the rest share what is left.
  for (let guard = 0; guard < rows.length + 1 && open.length; guard++) {
    const wsum = open.reduce((a, i) => a + ROW_WEIGHT[rows[i].kind], 0);
    const frozen = open.filter((i) => (free * ROW_WEIGHT[rows[i].kind]) / wsum < mins[i]);
    if (!frozen.length) { open.forEach((i) => { heights[i] = (free * ROW_WEIGHT[rows[i].kind]) / wsum; }); break; }
    frozen.forEach((i) => { heights[i] = mins[i]; free -= mins[i]; });
    open = open.filter((i) => !frozen.includes(i));
  }
  const total = heights.reduce((a, h) => a + h, 0) + gaps;
  return { heights, mins, total, scrolls: total > availablePx + 0.5 };
}

// ---- The default (uncustomised) view ----
// An uncustomised tab keeps behaving exactly as before the layout became customizable: the old column templates (fractions), and on the
// Security and Performance tabs the cards without data in the window collapse into one "nothing in this window" row and the others reflow.

export interface ShapeItem {
  id: string;
  /** Width in 60ths of the row (same as a layout item). */
  w?: number;
  /** Or a share of the row (an old `fr` column template); `frWide` from 1400 px. */
  fr?: number;
  frWide?: number;
}
export interface ShapeRow { items: ShapeItem[]; kind: RowKind; minH: number; /** Columns between 640 and 1024 px (the old grids stacked or used two). */ smCols: 1 | 2 }

/** Which default widgets have something to show in the window (null = data not there yet: all are shown). */
export type DataFlags = Record<string, boolean> | null;


/** The old layout of a tab, row by row, for the default view. `has` drops the cards without data (Security, Performance). */
export function legacyRows(tab: TabId, has: DataFlags = null): ShapeRow[] {
  const row = (ids: string[], kind: RowKind, fr?: number[], smCols: 1 | 2 = 1): ShapeRow => ({
    items: ids.map((id, i) => (fr ? { id, fr: fr[i] } : { id, w: BY_ID.get(id)?.defaultW ?? 60 })),
    kind, minH: 0, smCols,
  });
  const shown = (ids: string[]) => (has ? ids.filter((id) => has[id]) : ids);
  if (tab === 'summary') {
    return [
      row(['kpi'], 'auto'),
      row(['volume', 'posture', 'latest'], 'fill'),
      { items: [{ id: 'breakdown', fr: 0.95, frWide: 0.75 }, ...['topDbs', 'topUsers', 'topClients', 'topSources'].map((id) => ({ id, fr: 1, frWide: 1 }))], kind: 'ranked', minH: 0, smCols: 2 },
    ];
  }
  if (tab === 'security') {
    const ids = shown(['secCats', 'secActors', 'secAlerts', 'secVolume']);
    const rows: string[][] = ids.length <= 2 ? (ids.length ? [ids] : []) : [ids.slice(0, 2), ids.slice(2)];
    return [row(['secKpi'], 'auto'), ...rows.map((r) => row(r, 'fill', r.map(() => 1)))];
  }
  if (tab === 'optimization') {
    // Column templates by card count (the first card of a row is the wide one).
    const FR: Record<number, number[]> = { 1: [1], 2: [1, 1], 3: [2, 1, 1], 4: [2, 2, 1, 1] };
    const slow = !has || has.optSlow;
    const mid = shown(['optRt', 'optHeat', ...(slow ? [] : ['optVocab', 'optVerbs'])]);
    const bottom = slow ? shown(['optSlow', 'optVocab', 'optVerbs']) : [];
    const out: ShapeRow[] = [];
    if (!has || has.optKpi) out.push(row(['optKpi'], 'auto'));
    if (!has || has.optHourly) out.push(row(['optHourly'], 'hourly'));
    if (mid.length) out.push(row(mid, 'fill', FR[mid.length]));
    if (bottom.length) out.push(row(bottom, 'tall', FR[bottom.length]));
    return out;
  }
  return packRows(defaultLayout(tab).items).map((r) => row(r.items.map((i) => i.id), r.kind));
}

/** Default widgets that the default view leaves out for lack of data (named in the single "nothing in this window" row). */
export function legacyEmptyIds(tab: TabId, has: DataFlags): string[] {
  if (!has) return [];
  const names = tab === 'security' ? ['secCats', 'secActors', 'secAlerts', 'secVolume'] : tab === 'optimization' ? ['optHourly', 'optRt', 'optHeat', 'optSlow', 'optVocab', 'optVerbs'] : [];
  return names.filter((id) => !has[id]);
}

/** Is this the tab's default layout (nothing customised)? */
export const isDefaultLayout = (l: Layout, tab: TabId): boolean => sameLayout(l, defaultLayout(tab));

/** Per-user cache key of the browser copy (the first release stored the Activity summary layout under the key without a tab). */
export const layoutStorageKey = (username: string, tab: TabId = 'summary') =>
  tab === 'summary' ? `qubesight-activity-layout-v${LAYOUT_VERSION}:${username || 'anonymous'}` : `qubesight-dash-layout-v${LAYOUT_VERSION}:${tab}:${username || 'anonymous'}`;

/** Key of the layout in the server's per-user preference store (^[a-z0-9._-]{1,80}$, prefix dashboard.layout.). */
export const layoutPrefKey = (tab: TabId) => `dashboard.layout.${tab}`;
