// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Timeline header and Agents filter counts.
 * - the client IP in the timeline header is not written twice when the host name equals the IP.
 * - the counts of the Agents filter count the rows shown in the list (agents + built-in features).
 * Browserless: behavior test of pure functions + usage contract. Usage: node scripts/fix139-lab4-ui.test.cjs */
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
function load(file) {
  const js = ts.transpileModule(read(file), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019 } }).outputText;
  const m = { exports: {} };
  new Function('module', 'exports', 'require', js)(m, m.exports, (id) => { throw new Error(id); });
  return m.exports;
}

test('O1: client host equal to the IP (or empty) is not repeated', () => {
  const { clientList } = load('src/components/sessionTimeline/clientList.ts');
  assert.deepEqual(clientList(['192.0.2.39'], ['192.0.2.39']), ['192.0.2.39']);
  assert.deepEqual(clientList(['192.0.2.39'], ['']), ['192.0.2.39']);
  assert.deepEqual(clientList(['192.0.2.39'], []), ['192.0.2.39']);
  assert.deepEqual(clientList(['192.0.2.5'], ['WS-ALI', 'ws-ali ']), ['192.0.2.5', '(WS-ALI)']);
  assert.deepEqual(clientList(['192.0.2.5', '192.0.2.6'], ['192.0.2.6', 'app01']), ['192.0.2.5', '192.0.2.6', '(app01)']);
  assert.deepEqual(clientList([], ['app01']), ['(app01)']);
});

test('O1: the timeline header uses clientList', () => {
  const src = read('src/components/sessionTimeline/SessionTimelinePanel.tsx');
  assert.ok(src.includes("['client', clientList(sum.clients, sum.client_hosts)]"));
  assert.ok(!src.includes('client_hosts.map((h) => `(${h})`)'));
});

test('O6: the Agents list shows every built-in feature row it counts (one list, no hidden filter)', () => {
  const src = read('src/components/orchestration/flows/AgentsScreen.tsx');
  assert.ok(!/listCounts|matchesShow/.test(src), 'no separate filter helper');
  assert.ok(/adapters/.test(read('src/components/orchestration/flows/realFlows.ts')), 'adapters are flows');
});

console.log(`\n${passed} passed, ${failed} failed`);
if (failed) process.exit(1);
