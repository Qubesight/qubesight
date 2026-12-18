// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Guardium topology, policy rule reading, cluster layout and custom range:
 *  1. The Guardium topology shows only Guardium and what is below it (no QubeSight root, no Event Hubs / Kinesis / Filebeat).
 *  2. A Guardium policy rule is readable: IF (conditions) -> THEN (actions) -> AFTER (go to the next rule); Guardium names use the language's words.
 *  3. System and Cluster -> Cluster: panels do not overflow in a narrow column (min-w-0), the Keeper link is shortened.
 *  4. Activity Summary: "Custom" range (start -> now, at most 1 year), the window closes only with X/Esc.
 * Source contract. Usage: node scripts/round2-2100.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const root = path.resolve(__dirname, '..');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');

let passed = 0;
function test(name, fn) {
  try { fn(); passed++; console.log(`PASS ${name}`); } catch (e) { console.log(`FAIL ${name}\n  ${e && e.message}`); process.exitCode = 1; }
}

test('1. Guardium topology has no QubeSight root and no other integrations', () => {
  const src = read('src/components/health/IntegrationHealthTopology.tsx');
  assert.doesNotMatch(src, /\/api\/v1\/eventhub\/integrations|\/api\/v1\/kinesis\/integrations|\/api\/v1\/filebeat\/integrations/);
  assert.doesNotMatch(src, /label: 'QubeSight'/);
  assert.match(src, /label: 'Guardium'/);
  for (const lang of ['tr', 'en']) assert.match(read(`src/i18n/dictionaries/healthC.${lang}.ts`), /title: 'Guardium (Topolojisi|Topology)'/);
});

test('2. policy rule card shows WHEN / THEN / AFTER with readable names in both languages', () => {
  const view = read('src/components/guardium/PoliciesView.tsx');
  for (const k of ['rdWhen', 'rdThen', 'rdAfter', 'rdContinueName', 'rdContinueOnLong', 'rdContinueOffLong']) {
    assert.ok(view.includes(`policiesUi.${k}`), `view uses ${k}`);
  }
  assert.match(view, /fieldLabel\(t, p\.parameter_name\)/);
  assert.match(view, /opLabel\(t, p\.parameter_operator\)/);
  assert.match(view, /actionLabel\(t, a\.action_name\)/);
  assert.match(view, /role="switch"/);
  const helper = read('src/components/guardium/ruleReadable.ts');
  const cap = (s) => s.charAt(0).toUpperCase() + s.slice(1);
  const keys = [];
  for (const m of helper.matchAll(/'[^']+': '([a-zA-Z]+)'/g)) keys.push(m[1]);
  assert.ok(keys.length > 50, 'helper maps');
  for (const lang of ['tr', 'en']) {
    const dict = read(`src/i18n/dictionaries/policiesUi.${lang}.ts`);
    const prefixes = ['rdField', 'rdOp', 'rdAct', 'rd'];
    for (const k of new Set(keys)) {
      assert.ok(prefixes.some((p) => dict.includes(`${p}${cap(k)}:`)), `${lang} has a label for ${k}`);
    }
  }
});

test('3. cluster panels cannot overflow their grid column', () => {
  const src = read('src/components/assurance/continuity/ClusterTab.tsx');
  // Component grid after the no-scroll layout: 2 columns, children min-w-0 (no overflow).
  assert.match(src, /grid grid-cols-1 lg:grid-cols-2 gap-4 \[&>\*\]:min-w-0/);
  assert.match(src, /grid-cols-\[auto_minmax\(0,1fr\)\]/);
  assert.match(src, /keeperConnLabel\(ch\.keeper_connection\)/);
});

test('4. home page offers a custom range (start → now, no age limit since 2.0.141, closes only with X/Esc)', () => {
  const src = read('src/components/dashboards/ActivitySummary.tsx') + read('src/components/dashboards/ActivityFeed.tsx');
  assert.match(src, /\['custom', 'custom'\]/);
  assert.match(src, /HOME_MAX_HOURS = 8760/);
  assert.match(src, /data-testid="home-custom-close"/);
  assert.doesNotMatch(src, /customOpen[\s\S]{0,400}mousedown/, 'no outside-click close');
  for (const lang of ['tr', 'en']) {
    const d = read(`src/i18n/dictionaries/homeX.${lang}.ts`);
    for (const k of ['customTitle', 'customFrom', 'customToNow', 'customHint', 'customApply', 'customErrInvalid', 'customErrFuture']) assert.ok(d.includes(`${k}:`), `${lang}.${k}`);
    assert.ok(!d.includes('customErrYear:'), `${lang}: the one-year error is gone`);
  }
});

console.log(`\n${passed} passed`);
