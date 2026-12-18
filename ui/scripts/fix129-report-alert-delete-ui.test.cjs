// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Report alerts row: Delete is always reachable from the row menu and confirmed first. Usage: node scripts/fix129-report-alert-delete-ui.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const ts = require('typescript');
const root = path.resolve(__dirname, '..');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');
let passed = 0;
function test(name, fn) { try { fn(); passed++; console.log(`PASS ${name}`); } catch (e) { console.log(`FAIL ${name}\n  ${e && e.message}`); process.exitCode = 1; } }
function dict(p) {
  const out = ts.transpileModule(read(p), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019 } }).outputText;
  const m = { exports: {} };
  new Function('module', 'exports', 'require', out)(m, m.exports, () => ({}));
  const d = m.exports.default || Object.values(m.exports)[0];
  return d.reportAlert || d;
}
const src = read('src/components/assurance/alerts/ReportAlertsTab.tsx');

// UI 85: row actions moved into the shared RowActions overflow menu (portal + fixed position, so a table scroll box cannot clip it).
// What is protected stays the same: delete is always reachable from the row, labelled, destructive, and confirmed before the DELETE call.
test('delete is a labelled, destructive item of the row menu that calls remove(a)', () => {
  const i = src.indexOf('id: `report-alert-delete-${a.id}`');
  assert.ok(i > 0, 'delete item id missing');
  const item = src.slice(i, src.indexOf('}', src.indexOf('danger', i)) + 1);
  assert.ok(item.includes("label: t('reportAlert.action.delete')"), 'delete item has a label');
  assert.ok(item.includes('remove(a)'), 'delete item must call remove(a)');
  assert.ok(item.includes('danger: true'), 'delete item is marked destructive');
  assert.ok(src.includes("import RowActions from '@/components/ui/RowActions'"));
});
test('row menu cannot be clipped: shared RowActions draws it in a portal with fixed position and flips upward', () => {
  const ra = read('src/components/ui/RowActions.tsx');
  assert.ok(ra.includes('createPortal') && ra.includes("position: 'fixed'") && ra.includes('getBoundingClientRect'));
  assert.ok(/r\.top - h - 4/.test(ra), 'menu flips above the button near the bottom edge');
});
test('delete asks for confirmation before the DELETE call', () => {
  const f = src.slice(src.indexOf('const remove = async'), src.indexOf('const alerts = data?.alerts'));
  assert.ok(f.indexOf('await confirm(') > 0 && f.indexOf('await confirm(') < f.indexOf("'DELETE'"));
});
for (const lang of ['tr', 'en']) {
  test(`${lang}: delete/confirm keys exist`, () => {
    const d = dict(`src/i18n/dictionaries/reportAlert.${lang}.ts`);
    for (const k of ['action.delete', 'action.more', 'confirmDelete.title', 'confirmDelete.body', 'confirmDelete.yes']) {
      const v = k.split('.').reduce((o, p) => (o ? o[p] : undefined), d);
      assert.ok(typeof v === 'string' && v.length > 0, `${lang} missing ${k}`);
    }
  });
}
console.log(`${passed} passed`);
