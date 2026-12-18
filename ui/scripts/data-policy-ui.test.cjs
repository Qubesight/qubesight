// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Data policy sent to the model (Open / Smart masking / Strict) UI - source contract.
 * Usage: node scripts/data-policy-ui.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const root = path.resolve(__dirname, '..');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');
let passed = 0;
function test(name, fn) {
  try { fn(); passed++; console.log(`PASS ${name}`); } catch (e) { console.log(`FAIL ${name}\n  ${e.message}`); process.exitCode = 1; }
}

test('shared choice offers smart (default), strict and open; open can be locked to admins', () => {
  const c = read('src/components/assistant/DataPolicyChoice.tsx');
  assert.match(c, /DATA_POLICIES: DataPolicy\[\] = \['smart', 'strict', 'open'\]/);
  assert.match(c, /const disabled = p === 'open' && !allowOpen && value !== 'open'/);
});

test('provider form: 3-way choice replaces the old mask checkbox, new providers default to smart', () => {
  const p = read('src/components/threats/LLMProvidersPanel.tsx');
  assert.match(p, /<DataPolicyChoice value=\{f\.data_policy\}/);
  assert.doesNotMatch(p, /set\('mask_literals'/, 'old mask toggle is still there');
  assert.match(p, /data_policy: 'smart', timeout_seconds: 30/);
  assert.match(p, /data_policy: p\.effective_data_policy \|\| \(p\.mask_literals \? 'smart' : 'open'\)/);
});

test('MCP keys: policy at creation (open only for admins) and per-key change via PATCH', () => {
  const m = read('src/components/threats/MCPAccessPanel.tsx');
  assert.match(m, /data_policy: policy \}/);
  assert.match(m, /<DataPolicyChoice value=\{policy\} onChange=\{setPolicy\} allowOpen=\{isAdmin\}/);
  assert.match(m, /call\('PATCH', `\$\{URL_\}\/\$\{k\.id\}`, \{ data_policy: e\.target\.value \}\)/);
  assert.match(m, /disabled=\{p === 'open' && !isAdmin && k\.data_policy !== 'open'\}/);
});

test('TR/EN texts exist for every policy', () => {
  for (const f of ['src/i18n/dictionaries/dataPolicy.tr.ts', 'src/i18n/dictionaries/dataPolicy.en.ts']) {
    const s = read(f);
    for (const k of ['open', 'smart', 'strict', 'openHint', 'smartHint', 'strictHint', 'openAdminOnly', 'badge', 'col']) assert.match(s, new RegExp(`\\n    ${k}:`), `${f}: ${k}`);
  }
});

console.log(`SUMMARY PASS=${passed} FAIL=${process.exitCode ? 'some' : 0}`);
