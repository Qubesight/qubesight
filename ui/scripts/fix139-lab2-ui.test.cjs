// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Small defect regressions: server resources label, heartbeat window width,
 * a single primary button in the clusters window, explicit UTC time in the session timeline, preserving the half-open range of "Open report" across a time zone change.
 * Browserless contract tests + behavior tests of pure functions. Usage: node scripts/fix139-lab2-ui.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const ts = require('typescript');

const root = path.resolve(__dirname, '..');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');
let passed = 0;
let failed = 0;
function test(name, fn) {
  try { fn(); passed++; console.log('ok -', name); } catch (e) { failed++; console.log('FAIL -', name, '\n     ', String(e.message).split('\n')[0]); }
}
function load(file, deps = {}) {
  const js = ts.transpileModule(read(file), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019 } }).outputText;
  const m = { exports: {} };
  new Function('module', 'exports', 'require', js)(m, m.exports, (id) => { if (id in deps) return deps[id]; throw new Error(id); });
  return m.exports;
}
const dict = (name, loc) => load(`src/i18n/dictionaries/${name}.${loc}.ts`).default;
const get = (obj, key) => key.split('.').reduce((o, k) => (o == null ? o : o[k]), obj);

// ---- 3. Server resources: gauge label is short, card layout is two columns at 1280 px ----
test('host resources: meter labels are short (window lives in the (i) hint) and the value never shrinks', () => {
  for (const loc of ['en', 'tr']) {
    const d = dict('assurance', loc);
    const cpu = get(d, 'sources.host.cpu') ?? get(d, 'assurance.sources.host.cpu');
    assert.ok(cpu, `${loc} cpu label`);
    assert.ok(!/15/.test(cpu) && cpu.length <= 8, `${loc} cpu label "${cpu}" is short`);
    const hint = get(d, 'sources.host.cpuHint') ?? get(d, 'assurance.sources.host.cpuHint');
    assert.match(hint, /15/, `${loc} hint keeps the 15-minute window`);
  }
  const panel = read('src/components/assurance/sources/HostResourcesPanel.tsx');
  assert.ok(panel.includes('className="shrink-0 tabular-nums font-medium text-foreground"'), 'value does not shrink');
  assert.ok(panel.includes("'md:grid-cols-2 wide:grid-cols-[minmax(0,2fr)_minmax(0,2fr)_minmax(0,1fr)]'"), 'two data nodes + witness: 2 columns below 1400 px, narrow witness column above');
  assert.ok(!panel.includes("'md:grid-cols-3'"), 'no three equal node cards at md (1280 px)');
  assert.ok(/n\.role !== 'witness'.*n\.role === 'witness'/s.test(panel), 'witness card sorted last');
});

// ---- 4. Heartbeat window: no horizontal scroll at 1280 px (7 columns; product and interval on the second row) ----
test('heartbeat dialog: product under the source, interval under the address; no separate columns', () => {
  const hb = read('src/components/assurance/sources/LoginHeartbeat.tsx');
  const table = hb.slice(hb.indexOf('<Table'), hb.indexOf('{isAdmin && !form && <HeartbeatSettings />}'));
  const keys = [...table.matchAll(/key: '([a-z]+)'/g)].map((m) => m[1]);
  assert.deepEqual(keys, ['asset', 'addr', 'att', 'seen', 'n', 'state', 'act']);
  assert.ok(!hb.includes('heartbeat.colEngine') && !hb.includes('heartbeat.colInterval'));
  assert.ok(hb.includes("t('assurance.sources.heartbeat.every', { n: h.interval_minutes })"));
  assert.ok(!/whitespace-nowrap">\{h\.host\}/.test(hb), 'address may wrap');
  for (const loc of ['en', 'tr']) {
    const d = dict('assurance', loc);
    const every = get(d, 'sources.heartbeat.every') ?? get(d, 'assurance.sources.heartbeat.every');
    assert.ok(every && every.includes('{n}'), `${loc} every`);
  }
});

// ---- 5. Clusters window: no filled "Confirm" per row; a single primary action in the footer ----
test('clusters dialog: suggestion rows use the secondary button; the footer keeps the single primary action', () => {
  const sc = read('src/components/assurance/sources/SourceClusters.tsx');
  const row = sc.slice(sc.indexOf('cluster-suggestions'), sc.indexOf('cluster-suggestion-dismiss'));
  assert.ok(row.includes('testId="cluster-suggestion-confirm"'));
  assert.ok(!/variant="primary"[^>]*cluster-suggestion-confirm/.test(row), 'confirm is not filled');
  assert.equal((sc.match(/variant="primary"/g) || []).length, 2, 'primary only in the footer (add) and in the form (save)');
});

// ---- 6. Session timeline: explicit UTC (RFC 3339) time is sent ----
const series = load('src/lib/series.ts');
test('utcIso: zone-less server time is UTC; zoned input keeps its instant; garbage passes through', () => {
  assert.equal(series.utcIso('2026-12-05 10:52:47'), '2026-12-05T10:52:47.000Z');
  assert.equal(series.utcIso('2026-12-05 10:52:47.123'), '2026-12-05T10:52:47.123Z');
  assert.equal(series.utcIso('2026-12-05T13:52:47+03:00'), '2026-12-05T10:52:47.000Z');
  assert.equal(series.utcIso('2026-12-05T10:52:47Z'), '2026-12-05T10:52:47.000Z');
  assert.equal(series.utcIso('not a time'), 'not a time');
});
test('session timeline: the panel and the security dashboard send an explicit UTC time', () => {
  const panel = read('src/components/sessionTimeline/SessionTimelinePanel.tsx');
  assert.ok(panel.includes('const atIso = utcIso(subject.at);'));
  assert.ok(panel.includes('new URLSearchParams({ at: atIso,'));
  assert.ok(panel.includes('Date.parse(atIso)'), 'anchor row uses the same instant');
  const sec = read('src/components/dashboards/SecurityEvents.tsx');
  assert.ok(sec.includes('SessionTimelineSubject = { at: utcIso(e.time),'));
});

// ---- 7. "Open report" (toex=1): the half-open range is preserved when the time zone changes (export uses the last request) ----
const zi = load('src/lib/zonedInput.ts');
test('isZonedInstant: the same instant written in another zone still matches; a different second does not', () => {
  const ms = Date.parse('2026-12-05T10:00:00Z');
  assert.equal(zi.isZonedInstant('2026-12-05T10:00:00', 'UTC', ms), true);
  assert.equal(zi.isZonedInstant('2026-12-05T13:00:00', 'Europe/Istanbul', ms), true);
  assert.equal(zi.isZonedInstant('2026-12-05T13:00:01', 'Europe/Istanbul', ms), false);
  assert.equal(zi.isZonedInstant('2026-12-05T10:00:00', 'Europe/Istanbul', ms), false);
  assert.equal(zi.isZonedInstant('2026-12-05T10:00:00', 'UTC', NaN), false);
  // If the picker went back to minute precision (the user changed the range) the half-open range ends.
  assert.equal(zi.isZonedInstant('2026-12-05T10:00', 'UTC', Date.parse('2026-12-05T10:00:30Z')), false);
});
test('reports page: exclusivity is tied to the instant of the linked end, not to the picker text', () => {
  const page = read('src/app/reports/page.tsx');
  assert.ok(page.includes('const exclusiveToRef = useRef(NaN);'));
  assert.ok(page.includes("exclusiveToRef.current = ov?.toExclusive && preset === 'custom' ? fromZonedInput(toStr, getActiveTimeZone())?.getTime() ?? NaN : NaN;"));
  assert.ok(page.includes('const toExclusive = isZonedInstant(tDate, getActiveTimeZone(), exclusiveToRef.current);'));
  assert.ok(!page.includes('exclusiveToRef.current === tDate'));
  // export uses the request of the last run (including to_exclusive)
  assert.ok(page.includes('...(toExclusive ? { to_exclusive: true } : {}),'));
  assert.ok(/const base = activeCountPayloadRef\.current;[\s\S]{0,800}request: \{ \.\.\.base, index_from: 1 \}/.test(page)); // 800: rc4 FB4 adds the filter-label loop in between
});

console.log(`${passed} passed, ${failed} failed`);
if (failed) process.exit(1);
