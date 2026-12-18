// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Load and save of a Dashboards tab layout: browser copy (cache) plus the server's per-user preference store. No React; the HTTP and
// storage parts are passed in, so the rules can be tested on their own (scripts/activity-layout.test.cjs).
//
// Load: the cache paints at once; the server value then wins. The server is the truth: a cache copy it acknowledged (synced) that the
// server no longer has was reset elsewhere and is dropped; an unsynced one (first release, or saved while the server was unreachable) is uploaded once. A server without the endpoint (a route that answers a plain
// 404, a 5xx, no connection) is not an error: the tab keeps working from the browser copy.
// Save: PUT, then the cache. Reset: DELETE, then the cache. A failed save is reported to the caller (the edit mode stays open).

import { defaultLayout, layoutPrefKey, parseLayout, sameLayout, type Layout, type TabId } from './activityLayout';

/** `json` tells an answer of the preference handler (a JSON body) from the router's plain "404 page not found" of an older server. */
export interface PrefReply { status: number; json: boolean; value?: unknown }
export interface PrefApi {
  get(key: string): Promise<PrefReply>;
  put(key: string, value: unknown): Promise<PrefReply>;
  del(key: string): Promise<PrefReply>;
}
export interface Store {
  getItem(key: string): string | null;
  setItem(key: string, value: string): void;
  removeItem(key: string): void;
}

/** The browser copy, or null when there is none. `synced` = the server has acknowledged this copy (it came from the server or was uploaded). */
export function readCacheEntry(store: Store, cacheKey: string, tab: TabId): { layout: Layout; synced: boolean } | null {
  try {
    const raw = store.getItem(cacheKey);
    if (raw === null) return null;
    let synced = false;
    try { synced = (JSON.parse(raw) as { synced?: unknown } | null)?.synced === true; } catch { /* parseLayout copes with it */ }
    return { layout: parseLayout(raw, tab), synced };
  } catch { return null; }
}
export const readCache = (store: Store, cacheKey: string, tab: TabId): Layout | null => readCacheEntry(store, cacheKey, tab)?.layout ?? null;

/** The default layout is not stored (no key = default). Copies the server never acknowledged (offline save, first release) carry no `synced` mark. */
export function writeCache(store: Store, cacheKey: string, layout: Layout, tab: TabId, synced = false): void {
  try {
    if (sameLayout(layout, defaultLayout(tab))) store.removeItem(cacheKey);
    else store.setItem(cacheKey, JSON.stringify(synced ? { ...layout, synced: true } : layout));
  } catch { /* storage not available: the layout stays for this session */ }
}

/** A missing key answers 404 with a JSON body; an older server answers the unknown route with a plain 404. */
/** The server refused or failed a layout write (the status is the HTTP status). */
export class LayoutHttpError extends Error {
  constructor(readonly status: number) { super(String(status)); }
}

// Nothing stored: the handler's JSON 404 (current server) or 200 with `value: null` (newer server).
const keyMissing = (r: PrefReply) => (r.status === 404 && r.json) || (r.status === 200 && (r.value === null || r.value === undefined));
// No preference endpoint at all: an older server answers the unknown route with a plain 404. ONLY then the browser copy carries the layout (and the caller
// must say so). A 403 is NOT "no endpoint": the endpoint is open to every role, so a 403 is a refusal (CSRF token, password/MFA gate) and the save failed.
const routeMissing = (r: PrefReply) => r.status === 404 && !r.json;

export type SyncOrigin = 'server' | 'migrated' | 'cache' | 'reset' | 'none';

/** The server's answer to a save did not carry the layout that was sent (a proxy or an older handler that answered 200 without storing it). */
export class LayoutNotStoredError extends Error { constructor() { super('layout not stored'); } }

/**
 * The SERVER is the truth. 200 with a value: use it, cache it as synced. Nothing stored on the server: a synced cache copy was reset
 * elsewhere (dropped, the default shows); an unsynced one (offline save, first release's key) is uploaded once and then marked synced.
 * `layout` is null when the default stands.
 */
export async function syncFromServer(a: { api: PrefApi; store: Store; cacheKey: string; tab: TabId }): Promise<{ layout: Layout | null; origin: SyncOrigin; /** The shown layout exists in this browser only (the server has not acknowledged it). */ localOnly: boolean }> {
  const entry = readCacheEntry(a.store, a.cacheKey, a.tab);
  const cached = entry?.layout ?? null;
  let r: PrefReply;
  const unsynced = !!cached && !entry?.synced && !sameLayout(cached as Layout, defaultLayout(a.tab));
  try { r = await a.api.get(layoutPrefKey(a.tab)); } catch { return { layout: cached, origin: cached ? 'cache' : 'none', localOnly: unsynced }; }
  if (keyMissing(r)) {
    if (entry && entry.synced) {
      try { a.store.removeItem(a.cacheKey); } catch { /* ignore */ }
      return { layout: null, origin: 'reset', localOnly: false };
    }
    if (cached && !sameLayout(cached, defaultLayout(a.tab))) {
      try {
        const up = await a.api.put(layoutPrefKey(a.tab), cached);
        if (up.status === 200) { writeCache(a.store, a.cacheKey, cached, a.tab, true); return { layout: cached, origin: 'migrated', localOnly: false }; }
      } catch { /* kept in the cache; tried again at the next load */ }
      return { layout: cached, origin: 'cache', localOnly: true };
    }
    return { layout: null, origin: 'none', localOnly: false };
  }
  if (r.status === 200) {
    const layout = parseLayout(r.value, a.tab);
    writeCache(a.store, a.cacheKey, layout, a.tab, true);
    return { layout, origin: 'server', localOnly: false };
  }
  return { layout: cached, origin: cached ? 'cache' : 'none', localOnly: unsynced }; // route missing, 5xx, 401/403: work from the browser copy
}

/** Saves the layout; 'local' = the server has no preference endpoint (older server), the browser copy holds it. Throws when the server refuses. */
export async function saveLayout(a: { api: PrefApi; store: Store; cacheKey: string; tab: TabId; layout: Layout }): Promise<'server' | 'local'> {
  const layout = parseLayout(a.layout, a.tab);
  if (sameLayout(layout, defaultLayout(a.tab))) return resetLayout(a);
  const r = await a.api.put(layoutPrefKey(a.tab), layout);
  if (r.status === 200) {
    // The answer carries the stored value: a 200 that does not hold what was sent is a failed save, not a saved one.
    if (r.json && r.value !== undefined && !sameLayout(parseLayout(r.value, a.tab), layout)) throw new LayoutNotStoredError();
    writeCache(a.store, a.cacheKey, layout, a.tab, true);
    return 'server';
  }
  if (routeMissing(r)) { writeCache(a.store, a.cacheKey, layout, a.tab); return 'local'; }
  throw new LayoutHttpError(r.status);
}

/** Back to the default: DELETE on the server, then the cache. */
export async function resetLayout(a: { api: PrefApi; store: Store; cacheKey: string; tab: TabId }): Promise<'server' | 'local'> {
  const r = await a.api.del(layoutPrefKey(a.tab));
  if (r.status === 204 || r.status === 200 || keyMissing(r)) { writeCache(a.store, a.cacheKey, defaultLayout(a.tab), a.tab); return 'server'; }
  if (routeMissing(r)) { writeCache(a.store, a.cacheKey, defaultLayout(a.tab), a.tab); return 'local'; }
  throw new LayoutHttpError(r.status);
}
