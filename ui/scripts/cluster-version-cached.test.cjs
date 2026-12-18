// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// 2.0.140 small9 D (lab F4): the version column of the cluster table stayed empty about 7 s after the tab opened (the live map reads every node over SSH).
// The panel now also asks for the map the server built earlier (?cached=1, answered at once) and shows its versions as last known until the live read arrives.
const test = require('node:test'); const assert = require('node:assert'); const fs = require('node:fs'); const path = require('node:path'); const vm = require('node:vm');
const ts = require('typescript');
const root = path.join(__dirname, '..');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');

function load(file) {
  const out = ts.transpileModule(read(file), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 } }).outputText;
  const m = { exports: {} };
  vm.runInNewContext(out, { module: m, exports: m.exports, require }, { filename: file });
  return m.exports;
}
const raw = load('src/components/assurance/continuity/clusterMapSources.ts');
const pickVersions = (...a) => JSON.parse(JSON.stringify(raw.pickVersions(...a))); // plain objects (the module runs in its own realm)
const n1 = { name: 'lab10', address: '192.0.2.10' };
const mk = (versions, at) => ({ checked_at: at, nodes: [{ name: 'lab10', address: '192.0.2.10', versions }, { name: 'witness', address: '192.0.2.128' }] });

test('before the live map arrives the cached versions are shown as last known with their time', () => {
  const r = pickVersions(null, mk({ 'control-plane': '2.0.139' }, '2026-12-11T10:00:00Z'), n1);
  assert.deepStrictEqual(r, { versions: { 'control-plane': '2.0.139' }, stale: true, at: '2026-12-11T10:00:00Z' });
});
test('the live versions win as soon as they exist, and are not marked stale', () => {
  const r = pickVersions(mk({ 'control-plane': '2.0.140' }), mk({ 'control-plane': '2.0.139' }, 'x'), n1);
  assert.deepStrictEqual(r, { versions: { 'control-plane': '2.0.140' }, stale: false });
});
test('a live node whose read failed (no versions) falls back to the cached ones; a node with none anywhere stays empty (witness)', () => {
  assert.strictEqual(pickVersions(mk(undefined), mk({ 'control-plane': '2.0.139' }, 'x'), n1).stale, true);
  assert.deepStrictEqual(pickVersions(mk(undefined), mk(undefined), n1), { stale: false });
  assert.deepStrictEqual(pickVersions(null, null, n1), { stale: false });
  assert.deepStrictEqual(pickVersions(null, mk({ 'control-plane': '2.0.139' }, 'x'), { name: 'witness', address: '192.0.2.128' }), { stale: false });
  // an empty cached map (the server has built none yet) changes nothing
  assert.deepStrictEqual(pickVersions(null, { nodes: [] }, n1), { stale: false });
});
test('the panel asks for the cached map without polling and uses it before showing a skeleton', () => {
  const p = read('src/components/assurance/continuity/ClusterNodesPanel.tsx');
  assert.ok(p.includes("'/api/v1/assurance/cluster/map?cached=1'"), 'no cached map request');
  assert.ok(p.includes("data?.spec ? '/api/v1/assurance/cluster/map?cached=1' : null);"), 'the cached request must not poll (no interval argument)');
  assert.ok(p.includes('pickVersions(map.data, cachedMap.data, n)'), 'version cell does not use the cached map');
  const i = p.indexOf('pickVersions(map.data'), j = p.indexOf('data-state="loading"');
  assert.ok(i > 0 && j > i, 'the skeleton must come after the cached lookup');
});
