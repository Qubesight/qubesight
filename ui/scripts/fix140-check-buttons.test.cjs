// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* "Check / test / refresh" buttons must stay loading until the server really answered (2.0.140 audit). Browserless contract test on the sources of the
 * buttons that had a gap; the real behaviour is checked with the browser harness (docs/testing/2.0.140/ui-tools/mock-shell.cjs + a slow mock answer).
 * Usage: node scripts/fix140-check-buttons.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const read = (p) => fs.readFileSync(path.resolve(__dirname, '..', p), 'utf8');
let passed = 0;
function test(name, fn) { fn(); passed++; console.log('ok -', name); }

test('Update channel "Check now": when no answer arrives within 90 s the spinner stops WITH a visible message (not silently)', () => {
  const s = read('src/components/settings/AutoUpdatePanel.tsx');
  assert.match(s, /if \(Date\.now\(\) >= checkWait\.until\) \{[\s\S]*?setCheckWait\(null\);[\s\S]*?setNotice\(\{ tone: 'danger', text: t\('patch\.channel\.status\.checkNoAnswer'\) \}\);/);
  for (const lang of ['en', 'tr']) assert.match(read(`src/i18n/dictionaries/patch.${lang}.ts`), /checkNoAnswer:/);
});

test('Briefing "Generate now": loading from the click until the first reload after the request (no fixed 1.5 s timer)', () => {
  const s = read('src/components/assistant/BriefingSettingsPanel.tsx');
  assert.match(s, /const \[starting, setStarting\] = useState\(false\)/);
  assert.match(s, /setStarting\(true\);[\s\S]*?await api\.reload\(\);[\s\S]*?setStarting\(false\)/);
  assert.match(s, /loading=\{starting\} disabled=\{!!b\?\.generating \|\| starting\}/);
  assert.ok(!/window\.setTimeout\(\(\) => void api\.reload\(\), 1500\)/.test(s), 'old fire-and-forget timer is back');
});

test('Guardium health "Check now": the button is loading/disabled while the request itself is in flight (double click cannot queue two rounds)', () => {
  const s = read('src/components/health/GuardiumHealthOverview.tsx');
  assert.match(s, /const \[requesting, setRequesting\] = useState\(false\)/);
  assert.match(s, /\.finally\(\(\) => setRequesting\(false\)\)/);
  assert.match(s, /disabled=\{!!checking \|\| requesting \|\| !canCheck\}/);
});

test('Masking "Check now": busy is released in finally and a failed check is reported', () => {
  const s = read('src/components/assurance/sensitive/MaskingTab.tsx');
  assert.match(s, /const checkNow = async \(\) => \{[\s\S]*?try \{[\s\S]*?if \(!r\.ok\) toast\(errText\(r\), 'error'\);[\s\S]*?\} finally \{\s*setBusy\(false\);/);
});

console.log(`${passed} tests passed`);
