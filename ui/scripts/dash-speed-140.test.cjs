// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* 2.0.140 first-paint speed of Dashboards (docs/testing/2.0.140/dash-speed.md). Behaviour tests on the real modules (compiled from source,
 * fetch and browser globals replaced), no browser and no backend:
 *  - identical plain reads in flight are shared, with the rules that keep the figures true (no join across a change, a forced read never
 *    joins a cache-answerable one, a read with an abort signal is never shared, each caller gets its own copy);
 *  - a POST that only reads (report execute) neither drops client caches nor makes the Decision Center counters read again;
 *  - the Activity summary's first reads start before its script arrives, only with a session, once;
 *  - the last answer is painted first WITH THE TIME IT WAS READ (never "now"), on the summary and on the card tabs;
 *  - the English dictionary is a file of its own in the browser, and texts stay Turkish as a whole until it has arrived.
 * Usage: node scripts/dash-speed-140.test.cjs */
'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const Module = require('node:module');
const ts = require('typescript');

const SRC = path.resolve(__dirname, '..', 'src');
const read = (p) => fs.readFileSync(path.join(SRC, p), 'utf8');
for (const ext of ['.ts', '.tsx']) {
  require.extensions[ext] = (m, file) => {
    m._compile(ts.transpileModule(fs.readFileSync(file, 'utf8'), {
      compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020, jsx: ts.JsxEmit.ReactJSX, esModuleInterop: true }, fileName: file,
    }).outputText, file);
  };
}
// "@/x" -> src/x
const resolve = Module._resolveFilename;
Module._resolveFilename = function (request, ...rest) {
  if (request.startsWith('@/')) request = path.join(SRC, request.slice(2));
  return resolve.call(this, request, ...rest);
};
const fresh = (...files) => { for (const k of Object.keys(require.cache)) if (k.startsWith(SRC)) delete require.cache[k]; return files.map((f) => require(path.join(SRC, f))); };

const queue = [];
const test = (name, fn) => queue.push([name, fn]);
const tick = (ms = 0) => new Promise((r) => setTimeout(r, ms));

// A fetch whose answers the test releases by hand.
function fakeFetch() {
  const calls = [];
  const f = (url, init) => new Promise((res) => {
    calls.push({ url: String(url), method: (init && init.method) || 'GET', release: (body = { v: calls.length }, status = 200) => res({ ok: status < 400, status, headers: { get: () => null }, json: async () => JSON.parse(JSON.stringify(body)), text: async () => JSON.stringify(body) }) });
  });
  f.calls = calls;
  return f;
}
function browser({ csrf = true } = {}) {
  const events = [];
  const store = new Map();
  const storage = { getItem: (k) => (store.has(k) ? store.get(k) : null), setItem: (k, v) => store.set(k, String(v)), removeItem: (k) => store.delete(k), key: (i) => [...store.keys()][i] ?? null, get length() { return store.size; } };
  global.window = { sessionStorage: storage, localStorage: storage, dispatchEvent: (e) => { events.push(e.type); return true; }, addEventListener() {}, removeEventListener() {}, setTimeout, clearTimeout };
  global.document = { cookie: csrf ? 'qubesight_csrf=tok' : '', documentElement: { classList: { add() {}, remove() {} }, lang: '' } };
  global.localStorage = storage;
  global.Event = class { constructor(t) { this.type = t; } };
  global.CustomEvent = global.Event;
  return { events, storage };
}
function noBrowser() { delete global.window; delete global.document; delete global.localStorage; }

test('two identical plain reads in flight are one request; each caller gets its own copy', async () => {
  browser(); const f = (global.fetch = fakeFetch());
  const [api] = fresh('lib/api.ts');
  const a = api.fetchWithRetry('/api/v1/x', { bypassCache: true });
  const b = api.fetchWithRetry('/api/v1/x', { bypassCache: true });
  await tick();
  assert.equal(f.calls.length, 1, 'one request');
  assert.equal(api.sharedReadsInFlight(), 1);
  f.calls[0].release({ rows: [1, 2] });
  const [ra, rb] = await Promise.all([a, b]);
  assert.deepEqual(ra.data, { rows: [1, 2] });
  assert.deepEqual(rb.data, { rows: [1, 2] });
  assert.notEqual(ra.data, rb.data, 'not the same object');
  rb.data.rows.push(3);
  assert.deepEqual(ra.data.rows, [1, 2]);
  assert.equal(api.sharedReadsInFlight(), 0, 'nothing kept after the answer');
  // The next read is a new request (nothing is answered from a finished one).
  const c = api.fetchWithRetry('/api/v1/x', { bypassCache: true });
  await tick();
  assert.equal(f.calls.length, 2);
  f.calls[1].release(); await c;
});

test('never shared: a read with an abort signal, a different URL, a forced read with a cache-answerable one', async () => {
  browser(); const f = (global.fetch = fakeFetch());
  const [api] = fresh('lib/api.ts');
  const p = [
    api.fetchWithRetry('/api/v1/x', { bypassCache: true }),
    api.fetchWithRetry('/api/v1/x', { bypassCache: true, signal: new AbortController().signal }),
    api.fetchWithRetry('/api/v1/y', { bypassCache: true }),
    api.fetchWithRetry('/api/v1/x'),
    api.fetchWithRetry('/api/v1/x', { bypassCache: true, useCache: false }),
  ];
  await tick();
  assert.equal(f.calls.length, 5);
  f.calls.forEach((c) => c.release());
  await Promise.all(p);
});

test('a read asked after a change never joins a read that began before it', async () => {
  const { events } = browser(); const f = (global.fetch = fakeFetch());
  const [api] = fresh('lib/api.ts');
  const before = api.fetchWithRetry('/api/v1/list', { bypassCache: true });
  await tick();
  const change = api.fetchWithRetry('/api/v1/list', { method: 'POST', body: '{}' });
  await tick();
  f.calls[1].release({ ok: true });
  await change;
  assert.ok(events.includes('qs:data-changed'), 'a change tells the counters');
  const after = api.fetchWithRetry('/api/v1/list', { bypassCache: true });
  await tick();
  assert.equal(f.calls.filter((c) => c.method === 'GET').length, 2, 'the later read is its own request');
  f.calls[0].release({ n: 'old' }); f.calls[2].release({ n: 'new' });
  assert.equal((await before).data.n, 'old');
  assert.equal((await after).data.n, 'new');
});

test('a change sent with a bare fetch ends the sharing too (the page-wide fetch wrapper tells it)', async () => {
  browser();
  const f = fakeFetch();
  const host = { fetch: f, location: { origin: 'https://qs.test' } };
  const [api, csrf] = fresh('lib/api.ts', 'lib/csrf.ts');
  csrf.installCsrfFetch(host);
  global.fetch = host.fetch;
  const before = api.fetchWithRetry('/api/v1/list', { bypassCache: true });
  await tick();
  const bare = host.fetch('https://qs.test/api/v1/thing', { method: 'DELETE' });
  await tick();
  f.calls[1].release({});
  await bare; await tick();
  assert.equal(api.sharedReadsInFlight(), 0, 'the earlier read is no longer joinable');
  f.calls[0].release({}); await before;
});

test('report execute is a read: no cache drop, no counter refetch, running reads stay shared', async () => {
  const { events } = browser(); const f = (global.fetch = fakeFetch());
  const [api, cache] = fresh('lib/api.ts', 'lib/cache.ts');
  assert.equal(api.isReadOnlyPost('/api/v1/guardium/reports/execute'), true);
  assert.equal(api.isReadOnlyPost('/api/v1/system/reports/execute?x=1'), true);
  assert.equal(api.isReadOnlyPost('/api/v1/guardium/reports'), false);
  assert.equal(api.isReadOnlyPost('/api/v1/guardium/reports/execute/save'), false);
  cache.setCached('/api/v1/guardium/reports', [{ id: 1 }]);
  const running = api.fetchWithRetry('/api/v1/x', { bypassCache: true });
  const run = api.fetchWithRetry('/api/v1/guardium/reports/execute', { method: 'POST', body: '{}' });
  await tick();
  f.calls[1].release({ data: [] });
  assert.equal((await run).ok, true);
  assert.deepEqual(events, [], 'no data-changed event');
  assert.deepEqual(cache.getCached('/api/v1/guardium/reports'), [{ id: 1 }], 'the report list cache stays');
  assert.equal(api.sharedReadsInFlight(), 1);
  f.calls[0].release(); await running;
  // A real change of reports still drops the list and tells the counters.
  const save = api.fetchWithRetry('/api/v1/guardium/reports', { method: 'POST', body: '{}' });
  await tick(); f.calls[2].release({ id: 2 }); await save;
  assert.equal(cache.getCached('/api/v1/guardium/reports'), null);
  assert.deepEqual(events, ['qs:data-changed']);
});

test('the summary\'s first reads start early: only with a session, and the screen never repeats them', async () => {
  browser({ csrf: false }); let f = (global.fetch = fakeFetch());
  let [pre] = fresh('lib/homePrefetch.ts');
  pre.prefetchHomeSummary();
  await tick();
  assert.equal(f.calls.length, 0, 'signed out: nothing is asked');

  browser(); f = global.fetch = fakeFetch();
  let api; [pre, api] = fresh('lib/homePrefetch.ts', 'lib/api.ts');
  pre.prefetchHomeSummary();
  pre.prefetchHomeSummary(); // "/" and then /dashboards both call it
  await tick();
  assert.deepEqual(f.calls.map((c) => c.url).sort(), ['/api/v1/analytics/heatmap?hours=24', '/api/v1/analytics/home-posture?hours=24', '/api/v1/analytics/overview?hours=24']);
  // Two small answers arrive, the large one (heatmap) is still on its way when the screen's script runs its own first read.
  f.calls.filter((c) => !c.url.includes('heatmap')).forEach((c) => c.release({ total_events_window: 7 }));
  await tick();
  const own = pre.HOME_FIRST_READS.map((u) => api.fetchWithRetry(u, pre.HOME_FIRST_READ));
  await tick();
  assert.equal(f.calls.length, 3, 'no fourth request: two answered from the last seconds, one joined in flight');
  f.calls.find((c) => c.url.includes('heatmap')).release([{ h: 1 }]);
  const [h, o, p] = await Promise.all(own);
  assert.deepEqual(h.data, [{ h: 1 }]);
  assert.equal(o.data.total_events_window, 7);
  assert.equal(o.fromCache, true, 'known as a copy: the header keeps the time it was read');
  assert.equal(p.ok, true);
  // Later than a few seconds: read from the server again.
  const [cache] = [require(path.join(SRC, 'lib/cache.ts'))];
  for (const u of pre.HOME_FIRST_READS) {
    const raw = JSON.parse(global.window.sessionStorage.getItem('qs_cache_v2:' + u));
    raw.timestamp -= pre.HOME_PREFETCH_FRESH_MS + 1000;
    cache.setCached(u, raw.data, raw.ttl);
    global.window.sessionStorage.setItem('qs_cache_v2:' + u, JSON.stringify(raw));
  }
  fresh(); [pre, api] = fresh('lib/homePrefetch.ts', 'lib/api.ts');
  pre.prefetchHomeSummary();
  await tick();
  assert.equal(f.calls.length, 6, 'older than a few seconds: asked again');
  f.calls.slice(3).forEach((c) => c.release({}));
  const sum = read('components/dashboards/ActivitySummary.tsx');
  assert.match(sum, /const how = firstRead \? HOME_FIRST_READ : \{ bypassCache \};/);
  assert.match(sum, /fetchWithRetry\(`\/api\/v1\/analytics\/heatmap\?\$\{qs\}`, how\)/);
  assert.match(sum, /fetchData\(timeRange, false, false, false, true\);/, 'the first read of the screen uses the prefetch shape');
  assert.match(sum, /fetchData\(timeRange, false, true, true\);/, 'the 15 s refresh always reads from the server');
  assert.match(read('app/page.tsx'), /useEffect\(\(\) => \{ prefetchHomeSummary\(\); \}, \[\]\)/);
  assert.match(read('app/dashboards/page.tsx'), /if \(summaryOpen\) prefetchHomeSummary\(\)/);
});

test('the last answer is shown with the time it was read, never as "now"', async () => {
  const { storage } = browser(); global.fetch = fakeFetch();
  const [cache] = fresh('lib/cache.ts');
  cache.setCached('/api/v1/analytics/overview?hours=24', { total_events_window: 5 });
  // Ten minutes later, in a reloaded page (memory gone, the tab's storage kept).
  const raw = JSON.parse(storage.getItem('qs_cache_v2:/api/v1/analytics/overview?hours=24'));
  raw.timestamp -= 10 * 60_000;
  storage.setItem('qs_cache_v2:/api/v1/analytics/overview?hours=24', JSON.stringify(raw));
  const [cache2] = fresh('lib/cache.ts');
  assert.equal(cache2.getCached('/api/v1/analytics/overview?hours=24'), null, 'not a current answer');
  const known = cache2.getCachedWithMeta('/api/v1/analytics/overview?hours=24', 24 * 3_600_000);
  assert.equal(known.isStale, false);
  assert.deepEqual(known.data, { total_events_window: 5 });
  assert.ok(Math.abs(known.ageMs - 10 * 60_000) < 2000, 'its age is known');
  assert.equal(cache2.getCachedWithMeta('/api/v1/analytics/overview?hours=24', 5 * 60_000).isStale, true);

  const sum = read('components/dashboards/ActivitySummary.tsx');
  const paint = sum.slice(sum.indexOf('// Paint the last answer of this browser tab'), sum.indexOf('fetchData(timeRange, false, false, false, true);'));
  assert.match(paint, /getCachedWithMeta<DashboardOverview>\(`\/api\/v1\/analytics\/overview\?hours=24`, LAST_KNOWN_MAX_MS\)/);
  assert.match(paint, /setLastUpdated\(new Date\(Date\.now\(\) - ov\.ageMs\)\)/);
  assert.ok(!/setLastUpdated\(new Date\(\)\)/.test(paint), 'a copy from the cache is not stamped with the present time');
  assert.match(sum, /if \(knownOverview\) setLastUpdated\(new Date\(Date\.now\(\) - knownOverview\.ageMs\)\)/, 'window switch: same rule');
  assert.ok(!/\bgetCached\(/.test(sum) && !/\bgetCached</.test(sum), 'no paint path that hides the age');
  // Fresh answers only: the time moves on a server answer.
  assert.match(sum, /const fresh = \[heatmapRes, overviewRes, postureRes\]\.some\(\(r\) => r\?\.ok && !r\.fromCache\);\s*\n\s*if \(fresh\) setLastUpdated\(new Date\(\)\)/);

  const shared = read('components/dashboards/shared.tsx');
  const hook = shared.slice(shared.indexOf('export function useDashData'), shared.indexOf('export function DashWindowPicker'));
  assert.match(hook, /getCachedWithMeta<T>\(key, DASH_LAST_KNOWN_MAX_MS\)/);
  assert.match(hook, /setData\(localizeApiBody\(known\.data\)\);\s*\n\s*setLoading\(false\);\s*\n\s*if \(known\.ageMs <= DASH_FRESH_MS\) return;/, 'an older answer stays on screen AND is read again');
  assert.match(shared, /const asOf = rollup\?\.as_of;/, 'the card tabs show when their figures were computed');
});

test('browser: English is a file of its own; texts are Turkish as a whole until it has arrived', async () => {
  const src = read('i18n/index.tsx');
  assert.ok(!/^import en from '\.\/en';/m.test(src), 'no static import of the English dictionary');
  assert.match(src, /import\('\.\/en'\)/);
  assert.match(src, /if \(typeof window === 'undefined'\) \{[\s\S]{0,300}require\('\.\/en'\)/, 'server render and Node tests have both languages at once');

  noBrowser();
  let [i18n] = fresh('i18n/index.tsx');
  assert.equal(i18n.localeReady('en'), true, 'Node: English there from the start');
  const trText = i18n.translateIn('tr', 'common.close');
  const enText = i18n.translateIn('en', 'common.close');
  assert.notEqual(trText, enText);

  const { storage } = browser(); global.fetch = fakeFetch();
  [i18n] = fresh('i18n/index.tsx');
  assert.equal(i18n.localeReady('en'), false, 'browser: English not loaded with the first script');
  assert.equal(i18n.translateIn('en', 'common.close'), trText, 'Turkish until the dictionary is there');
  assert.equal(i18n.translateIn('en', 'common.close'), i18n.translateIn('tr', 'common.close'));
  await i18n.loadLocale('en');
  assert.equal(i18n.localeReady('en'), true);
  assert.equal(i18n.translateIn('en', 'common.close'), enText);
  // A browser that chose English starts the download when the script loads.
  storage.setItem('qubesight-locale', 'en');
  [i18n] = fresh('i18n/index.tsx');
  await tick(20);
  assert.equal(i18n.localeReady('en'), true);
  assert.equal(i18n.translate('common.close'), enText);
  noBrowser();
});

(async () => {
  let failed = 0;
  for (const [name, fn] of queue) {
    try { await fn(); console.log(`ok - ${name}`); } catch (e) { failed++; console.log(`FAIL ${name}\n  ${(e && e.stack) || e}`); }
    noBrowser();
  }
  console.log(`\n${queue.length - failed}/${queue.length} passed`);
  process.exit(failed ? 1 : 0);
})();
