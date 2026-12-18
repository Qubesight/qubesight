// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Assistant plan check (2.0.140, lab round 7 F5): a refused question shows no count; the local-model speed hint exists in both languages.
 * Usage: node scripts/plan-check-ui.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const root = path.resolve(__dirname, '..');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');
let passed = 0;
function test(name, fn) { try { fn(); passed++; console.log(`PASS ${name}`); } catch (e) { console.log(`FAIL ${name}\n  ${e && e.message}`); process.exitCode = 1; } }

test('Ask tab: no total line for a rejected plan, the answer sentence carries the explanation', () => {
  const s = read('src/components/reports/AssistantAsk.tsx');
  assert.ok(s.includes("plan_check?: { path: 'model' | 'repaired' | 'rejected' | 'rule'"), 'plan_check type');
  assert.ok(s.includes("res.plan_check?.path !== 'rejected' && <span"), 'total is still shown for a refused question');
  assert.ok(s.includes('{L(res.answer)}'), 'the answer sentence is not shown');
});

test('AI report builder: a rejected plan shows the answer instead of "0 events"', () => {
  const s = read('src/components/reports/AIReportBuilder.tsx');
  assert.ok(s.includes("res.plan_check?.path === 'rejected'"), 'no rejected branch');
  assert.ok(s.includes('data-testid="aib-rejected"'), 'no rejected marker');
  assert.ok(s.indexOf("res.plan_check?.path === 'rejected'") < s.indexOf('aiBuilder.ranNone'), 'rejected branch must come before the count text');
});

test('Provider screen: local-model speed hint in TR and EN, next to the local model badge', () => {
  const p = read('src/components/threats/LLMProvidersPanel.tsx');
  assert.ok(/usingLocal'\)\}[^]*localSpeedHint/.test(p), 'hint not next to the badge');
  for (const f of ['assistant.tr.ts', 'assistant.en.ts']) {
    const d = read(`src/i18n/dictionaries/${f}`);
    assert.ok(/localSpeedHint: '/.test(d), `${f}: localSpeedHint missing`);
  }
  assert.ok(/localSpeedHint: .*depends on the model you loaded/.test(read('src/i18n/dictionaries/assistant.en.ts')) && /localSpeedHint: .*yüklediğiniz modele/.test(read('src/i18n/dictionaries/assistant.tr.ts'))) // 2.0.141: the speed is the customer's model's, not a fixed figure;
});

console.log(`\n${passed}/3 passed`);
