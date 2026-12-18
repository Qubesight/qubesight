#!/usr/bin/env node
// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Customizable Dashboards cards: the pure layout logic (reorder, resize, remove, add, reset, merge, corrupt input) for every card tab,
// the widget registries, the load/save rules against the per-user preference store (server wins, cache, migration, fallback) and static
// guards of the UI (keyboard path, no admin-only call, every widget rendered). No browser, no backend.
'use strict';
const fs = require('fs');
const path = require('path');
const assert = require('assert');
const ts = require('typescript');

const src = path.resolve(__dirname, '..', 'src');
const read = (f) => fs.readFileSync(path.join(src, f), 'utf8');
// Relative imports between the pure .ts modules are resolved too (layoutSync imports activityLayout).
require.extensions['.ts'] = (m, file) => {
  m._compile(ts.transpileModule(fs.readFileSync(file, 'utf8'), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019 } }).outputText, file);
};
const load = (file) => require(path.join(src, file));
const L = load('components/dashboards/activityLayout.ts');
const S = load('components/dashboards/layoutSync.ts');
let n = 0;
const queue = [];
const test = (name, fn) => queue.push([name, fn]);
const ids = (l) => l.items.map((i) => i.id);
const rowsOf = (l) => L.packRows(l.items).map((r) => r.items.map((i) => i.id));

const DEFAULTS = {
  summary: ['kpi', 'volume', 'posture', 'latest', 'breakdown', 'topDbs', 'topUsers', 'topClients', 'topSources'],
  security: ['secKpi', 'secCats', 'secActors', 'secAlerts', 'secVolume'],
  optimization: ['optKpi', 'optHourly', 'optRt', 'optHeat', 'optSlow', 'optVocab', 'optVerbs'],
  audit: ['auditKpi', 'auditDaily', 'auditClasses', 'auditSources', 'auditLogins', 'auditUsers', 'auditObjects', 'auditClients', 'auditErrors', 'auditDbs'],
};
// The rows each tab had before it became customizable.
const ROWS = {
  summary: [['kpi'], ['volume', 'posture', 'latest'], ['breakdown', 'topDbs', 'topUsers', 'topClients', 'topSources']],
  security: [['secKpi'], ['secCats', 'secActors'], ['secAlerts', 'secVolume']],
  optimization: [['optKpi'], ['optHourly'], ['optRt', 'optHeat'], ['optSlow', 'optVocab', 'optVerbs']],
  audit: [['auditKpi'], ['auditDaily', 'auditClasses', 'auditSources'], ['auditLogins', 'auditUsers', 'auditObjects', 'auditClients'], ['auditErrors', 'auditDbs']],
};
const TABS = Object.keys(DEFAULTS);

test('every tab: default layout is the old layout (widgets, rows)', () => {
  for (const tab of TABS) {
    const d = L.defaultLayout(tab);
    assert.strictEqual(d.v, 1);
    assert.deepStrictEqual(ids(d), DEFAULTS[tab], tab);
    assert.deepStrictEqual(rowsOf(d), ROWS[tab], tab);
  }
});
test('summary default widths: 4 + 3 + 5 of 12, five equal lists', () => {
  const w = Object.fromEntries(L.defaultLayout('summary').items.map((i) => [i.id, i.w]));
  assert.deepStrictEqual([w.kpi, w.volume, w.posture, w.latest], [60, 20, 15, 25]);
  assert.deepStrictEqual([w.breakdown, w.topDbs, w.topUsers, w.topClients, w.topSources], [12, 12, 12, 12, 12]);
});
test('row heights: key figures as tall as content, the rest as the old layouts', () => {
  const kinds = (tab) => L.packRows(L.defaultLayout(tab).items).map((r) => r.kind);
  assert.deepStrictEqual(kinds('summary'), ['auto', 'fill', 'auto']);
  assert.deepStrictEqual(kinds('security'), ['auto', 'fill', 'fill']);
  assert.deepStrictEqual(kinds('optimization'), ['auto', 'hourly', 'fill', 'tall']);
  assert.deepStrictEqual(kinds('audit'), ['auto', 'band1', 'band2', 'thin']);
});
test('registry: unique ids, valid widths, titles in both languages, every tab has widgets', () => {
  const flat = (o, p = '', out = {}) => { for (const [k, v] of Object.entries(o)) (typeof v === 'object' ? flat(v, `${p}${k}.`, out) : (out[`${p}${k}`] = v)); return out; };
  const dicts = (lang) => Object.assign({}, ...['homeX', 'dashOpt', 'dashAudit', 'dashSec'].map((f) => flat(load(`i18n/dictionaries/${f}.${lang}.ts`).default)));
  const tr = dicts('tr'); const en = dicts('en');
  const seen = new Set();
  for (const w of L.WIDGETS) {
    assert.ok(!seen.has(w.id), `duplicate id ${w.id}`);
    seen.add(w.id);
    assert.ok(TABS.includes(w.tab), w.id);
    assert.ok(L.WIDTHS.includes(w.defaultW) && L.WIDTHS.includes(w.minW) && w.minW <= w.defaultW, `widths of ${w.id}`);
    assert.ok(tr[w.titleKey] && en[w.titleKey], `title key ${w.titleKey}`);
  }
  for (const tab of TABS) assert.ok(L.WIDGETS.some((w) => w.tab === tab), tab);
  assert.strictEqual(tr['dashOpt.heatTitle'], 'Aktivite yoğunluğu (gün ve saat)');
});
test('registry: every widget id has a renderer', () => {
  const dash = read('components/dashboards/DashWidgets.tsx');
  const act = read('components/dashboards/ActivityWidgets.tsx');
  for (const w of L.WIDGETS) assert.ok(new RegExp(`case '${w.id}':`).test(w.tab === 'summary' ? act : dash), `no renderer for ${w.id}`);
});
test('move reorders and clamps; moveBy is the keyboard step', () => {
  for (const tab of TABS) {
    let s = L.defaultLayout(tab);
    const first = ids(s)[0];
    s = L.layoutReducer(s, { type: 'move', id: first, to: 99 }, tab);
    assert.strictEqual(ids(s).at(-1), first);
    s = L.layoutReducer(s, { type: 'move', id: first, to: -5 }, tab);
    assert.strictEqual(ids(s)[0], first);
    const t = L.defaultLayout(tab);
    assert.strictEqual(L.layoutReducer(t, { type: 'moveBy', id: ids(t)[0], delta: -1 }, tab), t);
    const m = L.layoutReducer(t, { type: 'moveBy', id: ids(t)[1], delta: 1 }, tab);
    assert.deepStrictEqual(ids(m).slice(1, 3), [ids(t)[2], ids(t)[1]]);
    assert.strictEqual(L.layoutReducer(t, { type: 'move', id: 'nope', to: 0 }, tab), t);
  }
});
test('user case: Olay hacmi to the very bottom, full width', () => {
  let s = L.layoutReducer(L.defaultLayout('summary'), { type: 'move', id: 'volume', to: 99 });
  s = L.layoutReducer(s, { type: 'resize', id: 'volume', w: 60 });
  assert.strictEqual(ids(s).at(-1), 'volume');
  assert.deepStrictEqual(rowsOf(s).at(-1), ['volume']);
});
test('resize snaps to an allowed width and respects the minimum', () => {
  let s = L.layoutReducer(L.defaultLayout('summary'), { type: 'resize', id: 'kpi', w: 12 });
  assert.strictEqual(s.items[0].w, 30);
  s = L.layoutReducer(s, { type: 'resize', id: 'topDbs', w: 33 });
  assert.ok(L.WIDTHS.includes(s.items.find((i) => i.id === 'topDbs').w));
});
test('remove hides a default widget of the tab and remembers it; add brings it back at the end', () => {
  for (const tab of TABS) {
    const id = DEFAULTS[tab][1];
    let s = L.layoutReducer(L.defaultLayout(tab), { type: 'remove', id }, tab);
    assert.ok(!ids(s).includes(id));
    assert.deepStrictEqual(s.hidden, [id]);
    s = L.layoutReducer(s, { type: 'add', id }, tab);
    assert.strictEqual(ids(s).at(-1), id);
    assert.strictEqual(s.hidden, undefined);
  }
});
test('every widget of every tab can be added to every tab (picker offers all)', () => {
  for (const tab of TABS) {
    let s = L.defaultLayout(tab);
    const offered = L.hiddenWidgets(s).map((w) => w.id).sort();
    assert.deepStrictEqual(offered, L.WIDGETS.filter((w) => w.tab !== tab).map((w) => w.id).sort(), tab);
    for (const w of L.hiddenWidgets(s)) s = L.layoutReducer(s, { type: 'add', id: w.id }, tab);
    assert.strictEqual(ids(s).length, L.WIDGETS.length);
    assert.strictEqual(L.hiddenWidgets(s).length, 0);
  }
});
test('a foreign widget is removed without being remembered; a default widget of another tab is not "hidden" here', () => {
  let s = L.layoutReducer(L.defaultLayout('security'), { type: 'add', id: 'optHeat' }, 'security');
  s = L.layoutReducer(s, { type: 'remove', id: 'optHeat' }, 'security');
  assert.strictEqual(s.hidden, undefined);
  assert.strictEqual(L.layoutReducer(s, { type: 'add', id: 'unknown-id' }, 'security'), s);
  assert.strictEqual(L.layoutReducer(L.layoutReducer(s, { type: 'add', id: 'auditDaily' }, 'security'), { type: 'add', id: 'auditDaily' }, 'security').items.filter((i) => i.id === 'auditDaily').length, 1);
});
test('reset returns the default of the tab', () => {
  for (const tab of TABS) {
    const s = L.layoutReducer(L.layoutReducer(L.defaultLayout(tab), { type: 'remove', id: DEFAULTS[tab][0] }, tab), { type: 'reset' }, tab);
    assert.deepStrictEqual(s, L.defaultLayout(tab));
  }
});
test('parse: unknown ids, duplicates, bad widths; missing defaults appended; foreign widgets kept', () => {
  const raw = JSON.stringify({ v: 1, items: [{ id: 'secCats', w: 33 }, { id: 'ghost', w: 20 }, { id: 'secCats', w: 60 }, { id: 'optHeat', w: 'x' }, 7, null] });
  const l = L.parseLayout(raw, 'security');
  assert.deepStrictEqual(ids(l).slice(0, 2), ['secCats', 'optHeat']);
  assert.ok(!ids(l).includes('ghost'));
  assert.strictEqual(ids(l).filter((i) => i === 'secCats').length, 1);
  assert.ok(L.WIDTHS.includes(l.items[0].w));
  assert.strictEqual(l.items[1].w, L.widgetDef('optHeat').defaultW);
  for (const d of DEFAULTS.security) assert.ok(ids(l).includes(d), `default widget ${d} must be appended`);
  assert.ok(!ids(l).includes('kpi'), 'defaults of another tab are not appended');
});
test('parse: first release ids are read through the alias table', () => {
  const l = L.parseLayout({ v: 1, items: [{ id: 'heat', w: 60 }, { id: 'perfHourly', w: 40 }] }, 'summary');
  assert.deepStrictEqual(ids(l).slice(0, 2), ['optHeat', 'optHourly']);
});
test('parse: a removed widget stays removed, a newly shipped default is appended', () => {
  const l = L.parseLayout({ v: 1, items: [{ id: 'kpi', w: 60 }, { id: 'volume', w: 60 }], hidden: DEFAULTS.summary.slice(2) }, 'summary');
  assert.deepStrictEqual(ids(l), ['kpi', 'volume']);
  const older = L.parseLayout({ v: 1, items: DEFAULTS.audit.filter((i) => i !== 'auditDbs').map((id) => ({ id, w: 15 })) }, 'audit');
  assert.strictEqual(ids(older).at(-1), 'auditDbs');
});
test('parse: corrupt input falls back to the tab default', () => {
  for (const tab of TABS) for (const bad of [null, undefined, '', '{', 'not json', '[]', '{"v":2,"items":[]}', '{"v":1}', '{"v":1,"items":5}', 42, true]) {
    assert.deepStrictEqual(L.parseLayout(bad, tab), L.defaultLayout(tab), `${tab}: ${String(bad)}`);
  }
});
test('serialize round trip; keys', () => {
  let s = L.layoutReducer(L.defaultLayout('audit'), { type: 'move', id: 'auditDbs', to: 0 }, 'audit');
  s = L.layoutReducer(s, { type: 'add', id: 'secVolume' }, 'audit');
  assert.deepStrictEqual(L.parseLayout(JSON.stringify(s), 'audit'), s);
  assert.notStrictEqual(L.layoutStorageKey('alice', 'audit'), L.layoutStorageKey('bob', 'audit'));
  assert.notStrictEqual(L.layoutStorageKey('alice', 'audit'), L.layoutStorageKey('alice', 'security'));
  assert.ok(/^qubesight-activity-layout-v1:alice$/.test(L.layoutStorageKey('alice', 'summary')), 'the first release key still serves the summary');
  for (const tab of TABS) assert.ok(/^[a-z0-9._-]{1,80}$/.test(L.layoutPrefKey(tab)) && L.layoutPrefKey(tab).startsWith('dashboard.layout.'));
});

// ---- Load and save rules against the per-user preference store ----
function fakeStore(init = {}) {
  const m = new Map(Object.entries(init));
  return { m, getItem: (k) => (m.has(k) ? m.get(k) : null), setItem: (k, v) => void m.set(k, v), removeItem: (k) => void m.delete(k) };
}
function fakeApi(opts = {}) {
  const server = new Map(Object.entries(opts.server || {}));
  const calls = [];
  const dead = (r) => (opts.mode === 'old' ? { status: 404, json: false } : opts.mode === '500' ? { status: 500, json: true } : opts.mode === 'net' ? 'throw' : opts.mode === 'forbidden' ? { status: 403, json: true } : r);
  const reply = (r) => { const d = dead(r); if (d === 'throw') throw new Error('offline'); return d; };
  return {
    server, calls,
    get: async (k) => { calls.push(['GET', k]); return reply(server.has(k) ? { status: 200, json: true, value: server.get(k) } : opts.nullMissing ? { status: 200, json: true, value: null } : { status: 404, json: true }); },
    put: async (k, v) => { calls.push(['PUT', k]); const r = reply(opts.putStatus ? { status: opts.putStatus, json: true } : { status: 200, json: true }); if (r.status === 200) server.set(k, v); return r; },
    del: async (k) => { calls.push(['DELETE', k]); const r = reply({ status: 204, json: false }); if (r.status === 204) server.delete(k); return r; },
  };
}
const custom = (tab) => L.layoutReducer(L.defaultLayout(tab), { type: 'move', id: DEFAULTS[tab][1], to: 99 }, tab);
const KEY = 'cache-key';

test('load: server wins over the browser copy, and the cache is refreshed', async () => {
  const tab = 'security';
  const a = custom(tab); const b = L.layoutReducer(L.defaultLayout(tab), { type: 'remove', id: 'secAlerts' }, tab);
  const store = fakeStore({ [KEY]: JSON.stringify(a) });
  const api = fakeApi({ server: { 'dashboard.layout.security': b } });
  const r = await S.syncFromServer({ api, store, cacheKey: KEY, tab });
  assert.strictEqual(r.origin, 'server');
  assert.deepStrictEqual(r.layout, b);
  assert.deepStrictEqual(JSON.parse(store.getItem(KEY)), { ...b, synced: true });
  assert.deepStrictEqual(api.calls.map((c) => c[0]), ['GET']);
});
test('load: the cache paints first (readCache), no cache = null', () => {
  const store = fakeStore({ [KEY]: JSON.stringify(custom('audit')) });
  assert.deepStrictEqual(S.readCache(store, KEY, 'audit'), custom('audit'));
  assert.strictEqual(S.readCache(fakeStore(), KEY, 'audit'), null);
  assert.deepStrictEqual(S.readCache(fakeStore({ [KEY]: '{broken' }), KEY, 'audit'), L.defaultLayout('audit'));
});
test('load: a browser layout the server does not have is uploaded once (migration)', async () => {
  const tab = 'summary'; const a = custom(tab);
  const store = fakeStore({ [KEY]: JSON.stringify(a) });
  const api = fakeApi();
  const r = await S.syncFromServer({ api, store, cacheKey: KEY, tab });
  assert.strictEqual(r.origin, 'migrated');
  assert.deepStrictEqual(api.server.get('dashboard.layout.summary'), a);
  const again = await S.syncFromServer({ api, store, cacheKey: KEY, tab });
  assert.strictEqual(again.origin, 'server');
  assert.strictEqual(api.calls.filter((c) => c[0] === 'PUT').length, 1, 'uploaded once');
});
test('load: nothing anywhere = default, and nothing is uploaded', async () => {
  const api = fakeApi();
  const r = await S.syncFromServer({ api, store: fakeStore(), cacheKey: KEY, tab: 'audit' });
  assert.deepStrictEqual([r.layout, r.origin], [null, 'none']);
  assert.ok(!api.calls.some((c) => c[0] === 'PUT'));
  const def = fakeStore({ [KEY]: JSON.stringify(L.defaultLayout('audit')) });
  await S.syncFromServer({ api, store: def, cacheKey: KEY, tab: 'audit' });
  assert.ok(!api.calls.some((c) => c[0] === 'PUT'), 'a default layout is not uploaded');
});
test('load: older server (plain 404), 5xx, 403, no connection: keep the browser copy, no error', async () => {
  const a = custom('optimization');
  for (const mode of ['old', '500', 'forbidden', 'net']) {
    const store = fakeStore({ [KEY]: JSON.stringify(a) });
    const r = await S.syncFromServer({ api: fakeApi({ mode }), store, cacheKey: KEY, tab: 'optimization' });
    assert.deepStrictEqual([r.layout, r.origin], [a, 'cache'], mode);
    assert.deepStrictEqual(JSON.parse(store.getItem(KEY)), a, 'cache kept');
    const none = await S.syncFromServer({ api: fakeApi({ mode }), store: fakeStore(), cacheKey: KEY, tab: 'optimization' });
    assert.deepStrictEqual([none.layout, none.origin], [null, 'none'], mode);
  }
});
test('R6-N3 load: server value is cached as synced', async () => {
  const tab = 'audit'; const a = custom(tab); const store = fakeStore();
  await S.syncFromServer({ api: fakeApi({ server: { 'dashboard.layout.audit': a } }), store, cacheKey: KEY, tab });
  assert.strictEqual(S.readCacheEntry(store, KEY, tab).synced, true);
});
for (const nullMissing of [false, true]) {
  const how = nullMissing ? '200 value null' : 'JSON 404';
  test(`R6-N3 load (${how}): synced cache + server has nothing = reset elsewhere: cache dropped, default shown, no upload`, async () => {
    const tab = 'security'; const store = fakeStore({ [KEY]: JSON.stringify({ ...custom(tab), synced: true }) });
    const api = fakeApi({ nullMissing });
    const r = await S.syncFromServer({ api, store, cacheKey: KEY, tab });
    assert.deepStrictEqual([r.layout, r.origin], [null, 'reset']);
    assert.strictEqual(store.getItem(KEY), null);
    assert.ok(!api.calls.some((c) => c[0] === 'PUT'));
  });
  test(`R6-N3 load (${how}): unsynced cache (failed offline save / first release) is uploaded once, then marked synced`, async () => {
    const tab = 'optimization'; const a = custom(tab); const store = fakeStore({ [KEY]: JSON.stringify(a) });
    const api = fakeApi({ nullMissing });
    const r = await S.syncFromServer({ api, store, cacheKey: KEY, tab });
    assert.strictEqual(r.origin, 'migrated');
    assert.deepStrictEqual(api.server.get('dashboard.layout.optimization'), a);
    assert.strictEqual(S.readCacheEntry(store, KEY, tab).synced, true);
    // a failed upload keeps the copy unsynced so the next load tries again
    const s2 = fakeStore({ [KEY]: JSON.stringify(a) });
    const r2 = await S.syncFromServer({ api: fakeApi({ nullMissing, putStatus: 500 }), store: s2, cacheKey: KEY, tab });
    assert.strictEqual(r2.origin, 'cache');
    assert.strictEqual(S.readCacheEntry(s2, KEY, tab).synced, false);
  });
  test(`R6-N3 two browsers (${how}): reset in A is not resurrected by B`, async () => {
    const tab = 'summary'; const a = custom(tab);
    const api = fakeApi({ nullMissing });
    const A = fakeStore(); const B = fakeStore();
    await S.saveLayout({ api, store: A, cacheKey: KEY, tab, layout: a });
    const rb = await S.syncFromServer({ api, store: B, cacheKey: KEY, tab });   // B loads the saved layout (synced)
    assert.strictEqual(rb.origin, 'server');
    await S.resetLayout({ api, store: A, cacheKey: KEY, tab });                  // reset in A
    const rb2 = await S.syncFromServer({ api, store: B, cacheKey: KEY, tab });   // B opens again
    assert.deepStrictEqual([rb2.layout, rb2.origin], [null, 'reset']);
    assert.strictEqual(api.server.has('dashboard.layout.summary'), false, 'nothing was re-uploaded');
    assert.strictEqual(B.getItem(KEY), null);
  });
}
test('R6-N1 older server (plain 404) still works from the browser copy; value null is not an error', async () => {
  const a = custom('audit'); const store = fakeStore({ [KEY]: JSON.stringify(a) });
  const r = await S.syncFromServer({ api: fakeApi({ mode: 'old' }), store, cacheKey: KEY, tab: 'audit' });
  assert.deepStrictEqual([r.layout, r.origin], [a, 'cache']);
  assert.ok(S.readCacheEntry(store, KEY, 'audit').synced === false);
});
test('R6-N3 a save the server could not take is not marked synced (older server, local only)', async () => {
  const tab = 'audit'; const store = fakeStore();
  assert.strictEqual(await S.saveLayout({ api: fakeApi({ mode: 'old' }), store, cacheKey: KEY, tab, layout: custom(tab) }), 'local');
  assert.strictEqual(S.readCacheEntry(store, KEY, tab).synced, false);
});
test('load: a corrupt server value gives the tab default', async () => {
  const api = fakeApi({ server: { 'dashboard.layout.audit': { v: 9, items: 'x' } } });
  const r = await S.syncFromServer({ api, store: fakeStore(), cacheKey: KEY, tab: 'audit' });
  assert.deepStrictEqual(r.layout, L.defaultLayout('audit'));
});
test('save: PUT then cache; the body is the layout under the tab key', async () => {
  const tab = 'optimization'; const a = custom(tab);
  const store = fakeStore(); const api = fakeApi();
  assert.strictEqual(await S.saveLayout({ api, store, cacheKey: KEY, tab, layout: a }), 'server');
  assert.deepStrictEqual(api.server.get('dashboard.layout.optimization'), a);
  assert.deepStrictEqual(JSON.parse(store.getItem(KEY)), { ...a, synced: true });
});
test('save: saving the default deletes the server copy and the cache', async () => {
  const tab = 'security';
  const store = fakeStore({ [KEY]: JSON.stringify(custom(tab)) });
  const api = fakeApi({ server: { 'dashboard.layout.security': custom(tab) } });
  await S.saveLayout({ api, store, cacheKey: KEY, tab, layout: L.defaultLayout(tab) });
  assert.deepStrictEqual(api.calls.map((c) => c[0]), ['DELETE']);
  assert.ok(!api.server.has('dashboard.layout.security') && store.getItem(KEY) === null);
});
test('reset = DELETE, then the cache; a missing key is fine', async () => {
  const store = fakeStore({ [KEY]: JSON.stringify(custom('audit')) });
  const api = fakeApi({ server: { 'dashboard.layout.audit': custom('audit') } });
  assert.strictEqual(await S.resetLayout({ api, store, cacheKey: KEY, tab: 'audit' }), 'server');
  assert.ok(!api.server.has('dashboard.layout.audit') && store.getItem(KEY) === null);
});
test('save: a failing server throws (the edit mode stays open); an older server keeps the layout locally', async () => {
  const a = custom('audit');
  for (const putStatus of [500, 503, 413, 409, 400, 401, 403]) {
    const store = fakeStore();
    await assert.rejects(() => S.saveLayout({ api: fakeApi({ putStatus }), store, cacheKey: KEY, tab: 'audit', layout: a }), (e) => e instanceof S.LayoutHttpError && e.status === putStatus);
    assert.strictEqual(store.getItem(KEY), null, 'a refused save is not cached');
  }
  await assert.rejects(() => S.saveLayout({ api: fakeApi({ mode: 'net' }), store: fakeStore(), cacheKey: KEY, tab: 'audit', layout: a }));
  for (const mode of ['old']) {
    const store = fakeStore();
    assert.strictEqual(await S.saveLayout({ api: fakeApi({ mode }), store, cacheKey: KEY, tab: 'audit', layout: a }), 'local', mode);
    assert.deepStrictEqual(JSON.parse(store.getItem(KEY)), a);
  }
});
// DASHFIX (2.0.140): a 403 used to be read as "no endpoint, keep it in the browser": the save looked done, nothing reached the server, a new sign-in
// in another browser showed the default. The endpoint is open to every role, so 403 (CSRF, password/MFA gate) is a failed save.
test('DASHFIX save/reset: a 403 is a failed save, never a silent browser-only save', async () => {
  const a = custom('audit');
  const store = fakeStore();
  await assert.rejects(() => S.saveLayout({ api: fakeApi({ mode: 'forbidden' }), store, cacheKey: KEY, tab: 'audit', layout: a }), (e) => e instanceof S.LayoutHttpError && e.status === 403);
  assert.strictEqual(store.getItem(KEY), null);
  await assert.rejects(() => S.resetLayout({ api: fakeApi({ mode: 'forbidden' }), store: fakeStore({ [KEY]: JSON.stringify(a) }), cacheKey: KEY, tab: 'audit' }), (e) => e instanceof S.LayoutHttpError && e.status === 403);
});
test('DASHFIX save: a 200 whose stored value is not what was sent is a failed save', async () => {
  const a = custom('audit'); const other = custom('security');
  const api = { ...fakeApi(), put: async () => ({ status: 200, json: true, value: L.defaultLayout('audit') }) };
  await assert.rejects(() => S.saveLayout({ api, store: fakeStore(), cacheKey: KEY, tab: 'audit', layout: a }), (e) => e instanceof S.LayoutNotStoredError);
  const ok = { ...fakeApi(), put: async (k, v) => ({ status: 200, json: true, value: JSON.parse(JSON.stringify(v)) }) };
  assert.strictEqual(await S.saveLayout({ api: ok, store: fakeStore(), cacheKey: KEY, tab: 'audit', layout: a }), 'server');
  void other;
});
test('DASHFIX load: a layout that lives in this browser only is reported (localOnly); a server-acknowledged one is not', async () => {
  const tab = 'audit'; const a = custom(tab);
  for (const mode of ['forbidden', '500', 'net', 'old']) {
    const r = await S.syncFromServer({ api: fakeApi({ mode }), store: fakeStore({ [KEY]: JSON.stringify(a) }), cacheKey: KEY, tab });
    assert.strictEqual(r.origin, 'cache', mode); assert.strictEqual(r.localOnly, true, mode);
  }
  const synced = await S.syncFromServer({ api: fakeApi({ mode: 'forbidden' }), store: fakeStore({ [KEY]: JSON.stringify({ ...a, synced: true }) }), cacheKey: KEY, tab });
  assert.strictEqual(synced.localOnly, false);
  // upload of a browser copy (the owner's case after the fix): the next load puts it on the server and is no longer local
  const api = fakeApi({ nullMissing: true }); const store = fakeStore({ [KEY]: JSON.stringify(a) });
  const up = await S.syncFromServer({ api, store, cacheKey: KEY, tab });
  assert.strictEqual(up.origin, 'migrated'); assert.strictEqual(up.localOnly, false);
  assert.deepStrictEqual(L.parseLayout(api.server.get('dashboard.layout.audit'), tab), a);
});
// Property: every layout reachable through the editor's actions survives save (parse) and the server round trip unchanged, and is saved as a
// PUT unless it really is the default; an edit that changes what is drawn is never folded back into the default.
test('DASHFIX property: parse(serialise(L)) equals L, and PUT unless L is the default (12000 random edit sessions)', async () => {
  let seed = 7; const rnd = () => { seed = (seed * 1103515245 + 12345) & 0x7fffffff; return seed / 0x7fffffff; };
  const pick = (a) => a[Math.floor(rnd() * a.length)];
  const allIds = L.WIDGETS.map((w) => w.id);
  let puts = 0, deletes = 0;
  for (const tab of TABS) for (let r = 0; r < 3000; r++) {
    let s = L.defaultLayout(tab);
    for (let k = 1 + Math.floor(rnd() * 8); k > 0; k--) {
      const t = pick(['move', 'moveBy', 'resize', 'remove', 'add', 'add']); const id = pick(allIds);
      s = L.layoutReducer(s, t === 'move' ? { type: t, id, to: Math.floor(rnd() * 12) } : t === 'moveBy' ? { type: t, id, delta: pick([-1, 1]) } : t === 'resize' ? { type: t, id, w: pick(L.WIDTHS) } : { type: t, id }, tab);
    }
    const p = L.parseLayout(s, tab);
    assert.deepStrictEqual(p.items, s.items, `${tab}: saving changes what is drawn`);
    assert.deepStrictEqual([...(p.hidden || [])].sort(), [...(s.hidden || [])].sort());
    assert.ok(L.sameLayout(L.parseLayout(JSON.parse(JSON.stringify(p)), tab), p), 'server round trip');
    const isDef = L.sameLayout(s, L.defaultLayout(tab));
    const api = fakeApi();
    await S.saveLayout({ api, store: fakeStore(), cacheKey: KEY, tab, layout: s });
    const sent = api.calls.map((c) => c[0]);
    assert.deepStrictEqual(sent, [isDef ? 'DELETE' : 'PUT'], `${tab}: ${JSON.stringify(s)}`);
    isDef ? deletes++ : puts++;
  }
  assert.ok(puts > 5000 && deletes > 0);
});

// ---- Static guards of the UI ----
const grid = read('components/dashboards/ActivityGrid.tsx');
const hook = read('components/dashboards/useDashLayout.ts');
const summary = read('components/dashboards/ActivitySummary.tsx');
const page = read('app/dashboards/page.tsx');
test('keyboard path, labels and focus on the move controls', () => {
  assert.ok(/ArrowLeft/.test(grid) && /ArrowRight/.test(grid) && /ArrowUp/.test(grid) && /ArrowDown/.test(grid));
  assert.ok(/homeX\.layout\.earlier/.test(grid) && /homeX\.layout\.later/.test(grid));
  assert.ok(/aria-label=\{t\('homeX\.layout\.handle'/.test(grid) && /aria-label=\{t\('homeX\.layout\.width'/.test(grid) && /aria-label=\{t\('homeX\.layout\.remove'/.test(grid));
  assert.ok(/focusId/.test(grid) && /\.focus\(\)/.test(grid) && /aria-live="polite"/.test(grid));
});
test('edit mode: toolbar actions, drag and drop, a button on every card tab', () => {
  for (const id of ['home-layout-save', 'home-layout-cancel', 'home-layout-reset', 'home-layout-add']) assert.ok(grid.includes(id), id);
  assert.ok(/draggable=\{editing\}/.test(grid) && /onDrop/.test(grid));
  assert.ok(summary.includes('home-customize') && page.includes('dash-customize'));
  assert.ok(/useDashLayout\(cardTab \?\? 'security', cardTab !== null\)/.test(page), 'the page keeps one layout per open card tab');
  for (const f of ['SecurityDashboard', 'OptimizationDashboard', 'AuditDashboard']) assert.ok(/DashCardsHost/.test(read(`components/dashboards/${f}.tsx`)), f);
});
test('persistence: server preference store with a per-user browser copy; error toast keeps edit mode; no admin endpoint', () => {
  assert.ok(/syncFromServer/.test(hook) && /saveLayout/.test(hook) && /resetLayout/.test(hook));
  assert.ok(/t\('homeX\.layout\.saveFailed'\), 'error'/.test(hook) && /t\('homeX\.layout\.saveRefused'/.test(hook));
  assert.ok(/const where = await saveLayout\([^)]*\);\s*setSaved\(next\);\s*setEditing\(false\);/.test(hook), 'edit mode ends only after the save succeeded');
  assert.ok(/where === 'local'[^;]*localOnly/.test(hook), 'a browser-only save says so');
  assert.ok(/\[tab, cacheKey, enabled, !!user\]/.test(hook) && !/\[tab, cacheKey, enabled, user\]/.test(hook), 'a re-read session object must not end the edit mode');
  assert.ok(/writes\.current !== startedAt/.test(hook), 'a read that started before a save must not paint over it');
  const api = read('components/dashboards/prefApi.ts');
  assert.ok(/\/api\/v1\/me\/preferences\//.test(api) && !/\/admin\//.test(api));
  assert.ok(/layoutStorageKey\(username, tab\)/.test(hook));
  assert.ok(/CSRF_HEADER/.test(api));
});
test('default presentation: first render uses the default layout (storage read after mount)', () => {
  assert.ok(/useState<Layout>\(\(\) => defaultLayout\(tab\)\)/.test(hook) && /readCache\(store, cacheKey, tab\) \?\? defaultLayout\(tab\)/.test(hook));
});
test('the page does not load every card: the hook file imports no widget', () => {
  assert.ok(!/DashWidgets|ActivityGrid|Widgets/.test(hook.replace(/\/\/.*$/gm, '')));
});
test('cards share one request per window (in-flight dedupe)', () => {
  assert.ok(/dashInFlight/.test(read('components/dashboards/shared.tsx')));
});
test('Tailwind tokens only (no hex or rgb colours) in the new files', () => {
  for (const f of ['ActivityGrid', 'ActivityWidgets', 'SecWidgets', 'OptWidgets', 'AuditWidgets', 'DashWidgets', 'DashCardsHost', 'dashWidgetKit']) assert.ok(!/#[0-9a-fA-F]{3,8}\b|rgba?\(/.test(read(`components/dashboards/${f}.tsx`)), f);
});
test('layout dictionary keys: TR and EN are parallel', () => {
  const flat = (o, p = '', out = {}) => { for (const [k, v] of Object.entries(o)) (typeof v === 'object' ? flat(v, `${p}${k}.`, out) : (out[`${p}${k}`] = v)); return out; };
  const a = Object.keys(flat(load('i18n/dictionaries/homeX.tr.ts').default.homeX.layout)).sort();
  const b = Object.keys(flat(load('i18n/dictionaries/homeX.en.ts').default.homeX.layout)).sort();
  assert.deepStrictEqual(a, b);
});

// ---- R5: row minimums, height model, default (legacy) view ----
const SCREENS = [[1280, 800], [1440, 900], [1920, 1080]];
const CHROME = 190; // header, tab bar, status line, padding: what the card area does not get
const addN = (tab, n) => {
  let l = L.defaultLayout(tab);
  const extra = L.hiddenWidgets(l).filter((w) => w.minH > 0);
  for (const w of extra.slice(0, n)) l = L.layoutReducer(l, { type: 'add', id: w.id }, tab);
  return l;
};
test('every non-auto widget has a minimum height, auto widgets none', () => {
  for (const w of L.WIDGETS) assert.ok(w.row === 'auto' ? w.minH === 0 : w.minH >= 100, w.id);
});
test('height model: no row is ever below its minimum (all screens, all tabs, default +1 +2 +5, full-row widgets)', () => {
  for (const tab of TABS) for (const n of [0, 1, 2, 5]) for (const [, h] of SCREENS) {
    const l = addN(tab, n);
    const full = { v: 1, items: l.items.map((i) => ({ ...i, w: 60 })) };
    for (const lay of [l, full]) {
      const m = L.layoutHeightModel(lay.items, h - CHROME);
      m.heights.forEach((x, i) => assert.ok(x >= m.mins[i] - 0.01, `${tab} +${n} ${h}: row ${i} ${x} < ${m.mins[i]}`));
      const need = m.mins.reduce((a, b) => a + b, 0) + Math.max(0, m.mins.length - 1) * 12;
      assert.strictEqual(m.scrolls, need > h - CHROME + 0.5, `${tab} +${n} ${h} scroll flag`);
      assert.ok(m.total >= need - 0.01);
    }
  }
});
test('height model: the default layout of every tab fits 1440x900 and 1920x1080 without scrolling (1280x800: all but Performance, whose three minimum rows plus KPI need ~640 px)', () => {
  for (const tab of TABS) for (const [, h] of SCREENS.slice(1)) assert.strictEqual(L.layoutHeightModel(L.defaultLayout(tab).items, h - CHROME).scrolls, false, `${tab} ${h}`);
  for (const tab of TABS.filter((t) => t !== 'optimization')) assert.strictEqual(L.layoutHeightModel(L.defaultLayout(tab).items, 800 - CHROME).scrolls, false, tab);
});
test('height model: many added widgets scroll instead of squashing (+5 full rows at 1280x800)', () => {
  const l = addN('summary', 5);
  const full = l.items.map((i) => ({ ...i, w: 60 }));
  const m = L.layoutHeightModel(full, 800 - CHROME);
  assert.ok(m.scrolls);
  m.heights.forEach((x, i) => assert.ok(x >= m.mins[i]));
});
test('height model: spare height is shared by weight, not lost', () => {
  const m = L.layoutHeightModel(L.defaultLayout('security').items, 1080 - CHROME);
  assert.ok(Math.abs(m.total - (1080 - CHROME)) < 1);
});
test('legacy summary: bottom row has one narrow card (0.95 / 0.75 wide) and four equal wider ones', () => {
  const r = L.legacyRows('summary');
  assert.strictEqual(r.length, 3);
  const b = r[2];
  assert.deepStrictEqual(b.items.map((i) => i.id), ['breakdown', 'topDbs', 'topUsers', 'topClients', 'topSources']);
  assert.deepStrictEqual(b.items.map((i) => i.fr), [0.95, 1, 1, 1, 1]);
  assert.deepStrictEqual(b.items.map((i) => i.frWide), [0.75, 1, 1, 1, 1]);
  assert.strictEqual(b.smCols, 2);
  assert.deepStrictEqual(r.map((x) => x.items.map((i) => i.id)), ROWS.summary);
});
test('U9: default Activity summary never scrolls the page: top row keeps a floor, the ranked bottom row shrinks and its cards scroll inside', () => {
  const r = L.legacyRows('summary');
  assert.deepStrictEqual(r.map((x) => x.kind), ['auto', 'fill', 'ranked']);
  const g = read('components/dashboards/ActivityGrid.tsx');
  // top row: R6-N2 floor, never 0 px; bottom row: content height, may shrink to its own minimum (not shrink-0)
  assert.ok(/fill: 'lg:flex-1 lg:min-h-\[200px\]'/.test(g));
  const rk = /ranked: 'lg:shrink lg:min-h-\[(\d+)px\]'/.exec(g);
  assert.ok(rk && Number(rk[1]) >= 100, 'ranked row must shrink with a minimum');
  assert.ok(!/ranked: 'lg:shrink-0/.test(g));
  // floors + status line + KPI row + gaps fit the container minimum (620) so the shrinking row never forces a page scroll at 1280x800
  assert.ok(200 + Number(rk[1]) + 32 + 100 + 36 <= 620);
  // cards scroll inside (Panel fill body and the posture list), customised rows keep their own minimums
  assert.ok(/fill \? 'min-h-0 flex-1 overflow-y-auto/.test(read('components/assurance/shared.tsx')));
  assert.ok(/<dl className="[^"]*overflow-y-auto/.test(read('components/dashboards/ActivityWidgets.tsx')));
  // R9-N3: the sr-only exact value of a compact number must stay inside its card (positioned parent), or it stretches the tab scroller
  assert.ok(/relative \$\{className/.test(read('components/ui/Num.tsx')));
  assert.ok(/CUSTOM_ROW/.test(g) && /lg:min-h-\[var\(--row-min\)\]/.test(g));
});
test('legacy security: 2+2 reflow, 1-2 cards one row, none = empty row only', () => {
  const all = { secCats: true, secActors: true, secAlerts: true, secVolume: true };
  assert.deepStrictEqual(L.legacyRows('security', all).map((r) => r.items.map((i) => i.id)), ROWS.security);
  assert.deepStrictEqual(L.legacyRows('security', { ...all, secVolume: false }).map((r) => r.items.map((i) => i.id)), [['secKpi'], ['secCats', 'secActors'], ['secAlerts']]);
  assert.deepStrictEqual(L.legacyRows('security', { ...all, secAlerts: false, secVolume: false }).map((r) => r.items.map((i) => i.id)), [['secKpi'], ['secCats', 'secActors']]);
  const none = { secCats: false, secActors: false, secAlerts: false, secVolume: false };
  assert.deepStrictEqual(L.legacyRows('security', none).map((r) => r.items.map((i) => i.id)), [['secKpi']]);
  assert.deepStrictEqual(L.legacyEmptyIds('security', none), ['secCats', 'secActors', 'secAlerts', 'secVolume']);
  assert.deepStrictEqual(L.legacyEmptyIds('security', null), []);
});
test('legacy performance: tiles drop when unmeasured, vocabulary and commands move up without slow-query data', () => {
  const all = { optKpi: true, optHourly: true, optRt: true, optHeat: true, optSlow: true, optVocab: true, optVerbs: true };
  assert.deepStrictEqual(L.legacyRows('optimization', all).map((r) => r.items.map((i) => i.id)), ROWS.optimization);
  const noSlow = L.legacyRows('optimization', { ...all, optSlow: false });
  assert.deepStrictEqual(noSlow.map((r) => r.items.map((i) => i.id)), [['optKpi'], ['optHourly'], ['optRt', 'optHeat', 'optVocab', 'optVerbs']]);
  assert.deepStrictEqual(noSlow[2].items.map((i) => i.fr), [2, 2, 1, 1]);
  const unm = L.legacyRows('optimization', { ...all, optKpi: false, optSlow: false });
  assert.ok(!unm.some((r) => r.items.some((i) => i.id === 'optKpi')));
  assert.deepStrictEqual(L.legacyEmptyIds('optimization', { ...all, optSlow: false }), ['optSlow']);
});
test('legacy audit equals the packed default rows', () => {
  assert.deepStrictEqual(L.legacyRows('audit').map((r) => r.items.map((i) => i.id)), ROWS.audit);
});
test('isDefaultLayout: default yes, any edit no, reset back to yes', () => {
  for (const tab of TABS) {
    const d = L.defaultLayout(tab);
    assert.ok(L.isDefaultLayout(d, tab));
    const moved = L.layoutReducer(d, { type: 'move', id: d.items[1].id, to: 2 }, tab);
    assert.ok(!L.isDefaultLayout(moved, tab));
    assert.ok(L.isDefaultLayout(L.layoutReducer(moved, { type: 'reset' }, tab), tab));
  }
});
test('static: Customize is icon-only below the wide breakpoint, Security toolbar sits after the first row in the default view, custom view scrolls', () => {
  const c = read('components/dashboards/CustomizeButton.tsx');
  assert.ok(/wide:hidden/.test(c) && /hidden wide:inline-flex/.test(c) && /aria-label/.test(c) && /title=/.test(c));
  assert.ok(/afterFirstRow/.test(read('components/dashboards/DashCardsHost.tsx')));
  assert.ok(/lg:min-h-min/.test(read('components/dashboards/ActivitySummary.tsx')) && /lg:min-h-\[620px\]/.test(read('components/dashboards/ActivitySummary.tsx')) && /fill: 'lg:flex-1 lg:min-h-\[200px\]'/.test(read('components/dashboards/ActivityGrid.tsx')) && /fit:min-h-min/.test(read('components/dashboards/DashCardsHost.tsx')));
  assert.ok(/CustomizeButton/.test(read('app/dashboards/page.tsx')) && /CustomizeButton/.test(read('components/dashboards/ActivitySummary.tsx')));
});
test('cards contain their content (Panel fill body scrolls, breakdown footer pinned) and counts go through the one compact helper with the exact value on hover', () => {
  assert.ok(/fill \? 'min-h-0 flex-1 overflow-y-auto/.test(read('components/assurance/shared.tsx')));
  const w = read('components/dashboards/ActivityWidgets.tsx');
  assert.ok(/data-testid="home-schema-changes"/.test(w) && /shrink-0 flex-wrap/.test(w) && /overflow-y-auto custom-scrollbar/.test(w));
  assert.ok(/fmtCountExact/.test(read('components/ui/Num.tsx')) && /sr-only/.test(read('components/ui/Num.tsx')) && /title=/.test(read('components/ui/Num.tsx')));
  for (const f of ['ActivityWidgets', 'SecWidgets', 'OptWidgets', 'AuditWidgets']) assert.ok(/<Num value=/.test(read(`components/dashboards/${f}.tsx`)), f);
  assert.ok(!/new Intl\.NumberFormat\([^)]*compact/.test(w), 'no second formatter in a widget');
});
test('safePct / postureConsistent: no share above 100 % or below 0 %, inconsistent posture shows no ratio', () => {
  const P = load('components/dashboards/safePct.ts');
  assert.strictEqual(P.safePct(50, 200), 25);
  assert.strictEqual(P.safePct(200, 200), 100);
  assert.strictEqual(P.safePct(0, 10), 0);
  for (const [a, b] of [[201, 200], [-1, 200], [5, 0], [5, -3], [NaN, 5], [5, Infinity]]) assert.strictEqual(P.safePct(a, b), null, `${a}/${b}`);
  const ok = { sql_events: 100, normal: 90, watched: 8, critical: 2 };
  assert.ok(P.postureConsistent(ok));
  assert.ok(!P.postureConsistent({ ...ok, clamped: true }), 'server says it corrected the payload');
  assert.ok(!P.postureConsistent({ ...ok, normal: 101, watched: 0, critical: 0 }), 'a part above the total');
  assert.ok(!P.postureConsistent({ ...ok, normal: 80 }), 'parts do not add up');
  assert.ok(!P.postureConsistent({ ...ok, critical: -2, normal: 94 }), 'negative part');
  assert.ok(!P.postureConsistent(null));
  assert.ok(P.postureConsistent({ sql_events: 0, normal: 0, watched: 0, critical: 0 }));
  const feed = read('components/dashboards/ActivityFeed.tsx'); const w = read('components/dashboards/ActivityWidgets.tsx');
  assert.ok(/postureConsistent\(posture\)/.test(feed) && /safeRatio: consistent/.test(feed) && /homeX\.postureInconsistent/.test(w));
  assert.ok(/postureInconsistent/.test(read('i18n/dictionaries/homeX.tr.ts')) && /postureInconsistent/.test(read('i18n/dictionaries/homeX.en.ts')));
});

(async () => {
  for (const [name, fn] of queue) {
    try { await fn(); n++; } catch (e) { console.error(`FAIL ${name}\n  ${e.message}`); process.exitCode = 1; }
  }
  console.log(`activity-layout: ${n}/${queue.length} checks ${process.exitCode ? 'FAILED' : 'passed'}`);
})();
