// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* 2.0.139 rc3 lab round: source contracts for the smaller UI items (the layer order has scripts/z-layers.test.cjs, the radio-group
 * tab stop scripts/focus-return.test.cjs, the confirm start rule scripts/dialogs.test.cjs, the audit labels scripts/audit-actions.test.cjs).
 * - RA2: the assistant asks before deleting a conversation in the shared confirmation dialog (Cancel first, focus rules);
 * - RA3: the dimension list footer has a singular for one record;
 * - RA5: Escape in the inventory row menu gives the focus back to the row's "..." button, which says it opens a menu;
 * - RA7: the report custom-range popover moves the focus to its first field and gives it back when it closes.
 * Usage: node scripts/fix139-rc3-ui.test.cjs */
'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const root = path.resolve(__dirname, '..');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');
let passed = 0;
let failed = 0;
function test(name, fn) {
  try { fn(); passed++; console.log('ok -', name); } catch (e) { failed++; console.log('FAIL -', name, '\n     ', String(e.message).split('\n').join('\n      ')); }
}

test('RA2: assistant conversation delete uses the shared confirmation dialog', () => {
  const s = read('src/components/assistant/AssistantPage.tsx');
  assert.match(s, /useConfirm\(\)/);
  assert.match(s, /\{confirmEl\}/);
  assert.doesNotMatch(s, /setConfirm\(/, 'no inline confirm row');
  assert.match(s, /testIds: \{ dialog: 'assistant-delete-confirm', ok: 'assistant-delete-yes' \}/);
});

test('RA3: "1 record" in the dimension list footer', () => {
  assert.match(read('src/components/DimensionDetailModal.tsx'), /data\.total_items === 1 \? 'dimModal\.pageInfoOfOne' : 'dimModal\.pageInfoOf'/);
  assert.match(read('src/i18n/dictionaries/dimModal.en.ts'), /pageInfoOfOne: 'record, showing',/);
  assert.match(read('src/i18n/dictionaries/dimModal.tr.ts'), /pageInfoOfOne: 'kayıttan',/);
});

test('RA5: inventory row menu returns the focus on Escape; the ⋯ button announces its menu', () => {
  const s = read('src/components/dashboards/InventoryActions.tsx');
  assert.match(s, /opener\.current = active/);
  assert.match(s, /if \(e\.key !== 'Escape'\) return;\s*onClose\(\);\s*const back = opener\.current;\s*if \(back\?\.isConnected\) back\.focus\(\);/);
  assert.match(s, /aria-label=\{t\('dashAudit\.inv\.actions'\)\} aria-haspopup="menu"/);
});

test('RA7: custom range popover takes the focus on open and gives it back on close', () => {
  const s = read('src/app/reports/page.tsx');
  const i = s.indexOf('Opening the custom range moves the focus');
  assert.ok(i > 0, 'effect present');
  const block = s.slice(i, i + 900);
  assert.match(block, /\[data-testid="reports-custom-from"\]'\)\?\.focus\(\)/);
  assert.match(block, /opener\.focus\(\)/);
});

console.log(`\n${passed} passed, ${failed} failed`);
process.exit(failed ? 1 : 0);
