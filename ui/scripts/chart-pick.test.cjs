#!/usr/bin/env node
// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Unit test for components/dashboards/chartPick.ts: clicking a bar in a chart -> menu. Recharts 3 defers onMouseMove to the next animation frame;
// when the mouse arrives and clicks immediately (automation, touch) the menu did not open (performance dashboard
// response time distribution / command distribution). It also checks that the dashboards use this helper and that the old
// "mouse move only" pattern is gone.
const ts = require('typescript');
const fs = require('fs');
const path = require('path');
const Module = require('module');
const assert = require('assert');

const src = path.resolve(__dirname, '..', 'src');
function load(file) {
  const out = ts.transpileModule(fs.readFileSync(file, 'utf8'), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019 } }).outputText;
  const m = new Module(file);
  m.filename = file;
  m.paths = Module._nodeModulePaths(path.dirname(file));
  m._compile(out, file);
  return m.exports;
}
const { createChartPick, PICK_TTL_MS } = load(path.join(src, 'components/dashboards/chartPick.ts'));

// Manually driven animation frames and clock.
function harness() {
  let frames = [];
  let clock = 1000;
  const raf = (cb) => { frames.push(cb); };
  const flush = () => { const f = frames; frames = []; f.forEach((cb) => cb()); };
  const pick = createChartPick(raf, () => clock);
  const ev = (type = 'click') => { const e = { type, prevented: false, preventDefault() { e.prevented = true; } }; return e; };
  return { pick, flush, ev, tick: (ms) => { clock += ms; }, pending: () => frames.length };
}

// 1. Press on a bar and click (automation: no move notification yet): the index comes from the bar's onMouseDown, immediately.
{
  const h = harness();
  const got = [];
  h.pick.barProps.onMouseDown({}, 3);
  h.pick.resolve(h.ev(), (i) => got.push(i));
  assert.deepStrictEqual(got, [3]);
  assert.strictEqual(h.pending(), 0);
}

// 2. Right click: the browser menu is blocked synchronously; the index comes from the bar.
{
  const h = harness();
  const got = [];
  const e = h.ev('contextmenu');
  h.pick.barProps.onMouseDown({}, 1);
  h.pick.resolve(e, (i) => got.push(i));
  assert.ok(e.prevented);
  assert.deepStrictEqual(got, [1]);
}

// 3. Click outside a bar (bucket band) with a delayed move notification: opens after two frames with the index under the mouse.
{
  const h = harness();
  const got = [];
  const e = h.ev('contextmenu');
  h.pick.resolve(e, (i) => got.push(i));
  assert.ok(e.prevented, 'sağ tıkta tarayıcı menüsü beklemeden engellenir');
  assert.deepStrictEqual(got, []);
  h.pick.chartProps.onMouseMove({ activeTooltipIndex: '2' }); // recharts may also give the index as a string
  h.flush();
  assert.deepStrictEqual(got, []);
  h.flush();
  assert.deepStrictEqual(got, [2]);
}

// 4. Click while the mouse is already over: immediately, without waiting for a frame.
{
  const h = harness();
  const got = [];
  h.pick.chartProps.onMouseMove({ activeTooltipIndex: 0 });
  h.pick.resolve(h.ev(), (i) => got.push(i));
  assert.deepStrictEqual(got, [0]);
  assert.strictEqual(h.pending(), 0);
}

// 5. The bar's index comes before the mouse move (the mouse moved quickly from bar A to bar B and pressed; the move notification is still A).
{
  const h = harness();
  const got = [];
  h.pick.chartProps.onMouseMove({ activeTooltipIndex: 0 });
  h.pick.barProps.onMouseDown({}, 4);
  h.pick.resolve(h.ev(), (i) => got.push(i));
  assert.deepStrictEqual(got, [4]);
}

// 6. A stale press (drag-and-drop, no click arrived) is not used for the next click; a press is consumed by a single click.
{
  const h = harness();
  const got = [];
  h.pick.barProps.onMouseDown({}, 5);
  h.tick(PICK_TTL_MS + 1);
  h.pick.chartProps.onMouseMove({ activeTooltipIndex: 1 });
  h.pick.resolve(h.ev(), (i) => got.push(i));
  assert.deepStrictEqual(got, [1]);
  h.pick.barProps.onMouseDown({}, 2);
  h.pick.resolve(h.ev(), (i) => got.push(i));
  h.pick.chartProps.onMouseLeave();
  h.pick.resolve(h.ev(), (i) => got.push(i));
  h.flush(); h.flush();
  assert.deepStrictEqual(got, [1, 2], 'tüketilmiş basış ve grafikten çıkmış fare menü açmaz');
}

// 7. Invalid indexes are ignored.
{
  const h = harness();
  const got = [];
  h.pick.chartProps.onMouseMove({ activeTooltipIndex: null });
  h.pick.chartProps.onMouseMove({ activeTooltipIndex: '' });
  h.pick.barProps.onMouseDown({}, -1);
  h.pick.resolve(h.ev(), (i) => got.push(i));
  h.flush(); h.flush();
  assert.deepStrictEqual(got, []);
}

// 9. Locator (layer 0): click / right click on the empty band of a short bar with no mouse move processed before it -
//    no hover, bar not pressed; the index comes from the click's own coordinates, without waiting. The row nearest to the band center (recharts'
//    inverted scale sticks to the band start, so the lower half of a band would give the next row).
{
  const { bandIndex, chartPoint } = load(path.join(src, 'components/dashboards/chartPick.ts'));
  // Vertical chart (command distribution): 4 rows, band 26 px, plot area y 5..109; the scale gives band start + 13 = center.
  const values = ['SELECT', 'INSERT', 'GRANT', 'UPDATE'];
  const scale = (v, o) => { const i = values.indexOf(v); if (i < 0) return undefined; const start = 5 + i * 26; return o && o.position === 'middle' ? start + 13 : start; };
  const plot = { x: 144, y: 5, width: 120, height: 104 };
  const vert = { layout: 'vertical', plot, scale, values };
  assert.strictEqual(bandIndex(vert, 250, 5 + 2 * 26 + 13), 2, 'GRANT bandının ortası');
  assert.strictEqual(bandIndex(vert, 250, 5 + 2 * 26 + 24), 2, 'GRANT bandının alt kenarı bir sonraki satır değil');
  assert.strictEqual(bandIndex(vert, 20, 5 + 3 * 26 + 2), 3, 'satır etiketi (çizim alanının solu) da o satır');
  assert.strictEqual(bandIndex(vert, 250, 2), null, 'çizim alanının üstü');
  assert.strictEqual(bandIndex(vert, 250, 200), null, 'çizim alanının altı');
  assert.strictEqual(bandIndex({ ...vert, scale: undefined }, 250, 40), null, 'ölçek yoksa');
  // Horizontal chart (response time buckets): X axis.
  const hz = { layout: 'horizontal', plot: { x: 60, y: 5, width: 300, height: 200 }, scale: (v, o) => { const i = values.indexOf(v); return i < 0 ? undefined : 60 + i * 75 + (o && o.position === 'middle' ? 37 : 0); }, values };
  assert.strictEqual(bandIndex(hz, 60 + 3 * 75 + 70, 30), 3, 'yatay: kısa çubuğun üstündeki boşluk');
  assert.strictEqual(bandIndex(hz, 30, 30), null, 'yatay: Y ekseni alanı');

  // chartPoint: relative to the recharts-wrapper, CSS scale corrected; null if there is no chart or coordinate.
  const wrapper = { getBoundingClientRect: () => ({ left: 100, top: 200, width: 400, height: 300 }), offsetWidth: 200, offsetHeight: 150 };
  const host = { querySelector: (sel) => (sel === '.recharts-wrapper' ? wrapper : null) };
  assert.deepStrictEqual(chartPoint({ type: 'click', preventDefault() {}, clientX: 300, clientY: 260, currentTarget: host }), { x: 100, y: 30 });
  assert.strictEqual(chartPoint({ type: 'click', preventDefault() {}, clientX: 300, clientY: 260, currentTarget: { querySelector: () => null } }), null);
  assert.strictEqual(chartPoint({ type: 'click', preventDefault() {} }), null);

  // resolve: no hover -> locator immediately; also on right click; outside the band the old path (hover / two frames).
  const h = harness();
  const got = [];
  const seen = [];
  h.pick.setLocator((x, y) => { seen.push([x, y]); return bandIndex(vert, x, y); });
  const at = (type, x, y) => { const e = h.ev(type); e.clientX = 100 + x * 2; e.clientY = 200 + y * 2; e.currentTarget = host; return e; };
  h.pick.resolve(at('click', 250, 5 + 2 * 26 + 13), (i) => got.push(i));
  const rc = at('contextmenu', 250, 5 + 3 * 26 + 13);
  h.pick.resolve(rc, (i) => got.push(i));
  assert.ok(rc.prevented);
  assert.deepStrictEqual(got, [2, 3], 'boş banda doğrudan tık ve sağ tık menüyü hemen açar');
  assert.strictEqual(h.pending(), 0, 'kare beklenmez');
  h.pick.resolve(at('click', 250, 300), (i) => got.push(i));
  h.pick.chartProps.onMouseMove({ activeTooltipIndex: 1 });
  h.flush(); h.flush();
  assert.deepStrictEqual(got, [2, 3, 1], 'bant dışı: fare hareketi yolu');
  // A press on a bar takes precedence over the locator.
  h.pick.barProps.onMouseDown({}, 0);
  h.pick.resolve(at('click', 250, 5 + 2 * 26 + 13), (i) => got.push(i));
  assert.deepStrictEqual(got, [2, 3, 1, 0]);
  // Without the locator the old behavior applies.
  h.pick.setLocator(null);
  h.pick.chartProps.onMouseLeave();
  h.pick.resolve(at('click', 250, 5 + 2 * 26 + 13), (i) => got.push(i));
  h.flush(); h.flush();
  assert.deepStrictEqual(got, [2, 3, 1, 0]);
}

// 8. Dashboards use the helper: chart + bar props are wired, and the old pattern (onMouseMove reading activeTooltipIndex directly) is absent.
const opt = fs.readFileSync(path.join(src, 'components/dashboards/OptWidgets.tsx'), 'utf8');
const audit = fs.readFileSync(path.join(src, 'components/dashboards/AuditWidgets.tsx'), 'utf8');
for (const [name, text, charts, bars] of [['OptWidgets (Performance cards)', opt, 2, 1]]) {
  assert.ok(!/activeTooltipIndex/.test(text), `${name}: activeTooltipIndex doğrudan okunmamalı (chartPick)`);
  assert.strictEqual((text.match(/\{\.\.\.\w+\.chartProps\}/g) || []).length, charts, `${name}: chartProps`);
  assert.strictEqual((text.match(/<Bar [^>]*\{\.\.\.\w+\.barProps\}/g) || []).length, bars, `${name}: barProps`);
  assert.ok(/\.resolve\(e,/.test(text), `${name}: resolve`);
  // Every selectable chart contains the locator (layer 0).
  assert.strictEqual((text.match(/<ChartPickProbe pick=\{\w+\}/g) || []).length, charts, `${name}: ChartPickProbe`);
}
assert.ok(/data-testid="opt-buckets"/.test(opt) && /onContextMenu=\{fireBucket\}/.test(opt), 'yanıt süresi dağılımı tık + sağ tık');

// Ranked lists (access and activity top-N panels, performance command distribution and vocabulary) are HTML rows, not charts, so no
// tick labels are cut: each row still opens the drill menu on click, right-click and Enter.
const sharedSrc = fs.readFileSync(path.join(src, 'components/dashboards/shared.tsx'), 'utf8');
assert.ok(!/activeTooltipIndex/.test(audit), 'AuditDashboard: activeTooltipIndex is not read directly');
assert.ok(/export function RankList/.test(sharedSrc) && /data-testid="inv-row"/.test(sharedSrc), 'ranked list rows');
assert.ok(/onClick=\{\(e\) => onMenu\(e, r\.name, i\)\}/.test(sharedSrc) && /onContextMenu=\{\(e\) => onMenu\(e, r\.name, i\)\}/.test(sharedSrc), 'ranked list click + right click');
assert.ok(/e\.key !== 'Enter'/.test(sharedSrc), 'ranked list keyboard');
assert.ok(/<RankList testId=\{`inv-list-\$\{kind\}`\}/.test(audit), 'audit panels use the ranked list');
assert.ok(/<RankList rows=\{data\.verbs \|\| \[\]\} testId="opt-verbs"/.test(opt), 'command distribution is a ranked list (click + right click via RankList)');
console.log('chart-pick: ok');
