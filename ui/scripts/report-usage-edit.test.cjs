// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Run view "..." menu (schedule, alert, tickets, divider, edit), "report in use" three-button dialog before editing, copy naming.
const fs = require('fs'); const path = require('path'); const assert = require('assert');
const ts = require('typescript');
const src = path.join(__dirname, '..', 'src');
const read = (f) => fs.readFileSync(path.join(src, f), 'utf8');
require.extensions['.ts'] = (m, file) => {
  m._compile(ts.transpileModule(fs.readFileSync(file, 'utf8'), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019 } }).outputText, file);
};
const U = require(path.join(src, 'components/reports/reportUsage.ts'));
let passed = 0;
function test(n, f) { try { f(); passed++; console.log(`PASS ${n}`); } catch (e) { console.log(`FAIL ${n}\n  ${e.stack.split('\n').slice(0, 3).join('\n  ')}`); process.exitCode = 1; } }

test('run menu order: schedule, alert, tickets, then divider + edit (edit hidden without template rights)', () => {
  const p = read('app/reports/page.tsx');
  const i = p.indexOf("testId=\"report-more\"");
  const seg = p.slice(i, i + 2200);
  const order = ['report-schedule', 'report-alert', 'report-open-tickets', 'report-edit'].map((id) => seg.indexOf(`id: '${id}'`));
  assert.ok(order.every((x) => x > 0), 'all four items present');
  assert.deepEqual([...order].sort((a, b) => a - b), order, 'order');
  assert.match(seg, /id: 'report-edit'[^\n]*hidden: !canEditTemplates, separatorBefore: true/);
  assert.match(seg, /hidden: !\(canSchedule && onSchedule\)/);
  assert.match(seg, /id: 'report-alert'[^\n]*hidden: !onAlert/);
  assert.match(seg, /hidden: !\(ticketsOn && guardiumResults\.length > 0\)/);
});

test('RowActions draws the divider above an item with separatorBefore', () => {
  const r = read('components/ui/RowActions.tsx');
  assert.match(r, /separatorBefore\?: boolean/);
  assert.match(r, /x\.separatorBefore \? 'mt-1 border-t border-border '/);
});

test('every Edit entry point goes through requestEdit; nothing calls handleEditReport directly except the dialog', () => {
  const p = read('app/reports/page.tsx');
  const calls = p.match(/handleEditReport\(/g) || [];
  assert.equal(calls.length, 2, 'definition + the dialog Edit button');
  assert.match(p, /onEdit=\{\(r\) => void requestEdit\(r\)\}/);
  assert.match(p, /onSelect: \(\) => void requestEdit\(gr\)/);
  assert.match(p, /onClick=\{\(\) => void requestEdit\(reportContextMenu\.report\)\}/);
  assert.match(p, /void requestEdit\(selectedGuardiumReport\)/);
});

test('unused report opens the editor at once; used one opens the dialog; Community (no loadUsage) never asks', () => {
  const p = read('app/reports/page.tsx');
  const i = p.indexOf('const requestEdit');
  const seg = p.slice(i, i + 700);
  assert.match(seg, /if \(loadUsage\)/);
  assert.match(seg, /usageCount\(usage\) > 0\) setUsageAsk\(\{ rep, usage \}\);?\s*\n\s*else handleEditReport\(rep\)/);
  assert.match(p, /loadUsage=\{scheduleOn \? loadUsage : undefined\}/);
});

test('dialog: Edit keeps the original (name locked), Copy makes a unique copy and edits it, Cancel closes', () => {
  const p = read('app/reports/page.tsx');
  assert.match(p, /onEdit=\{\(\) => handleEditReport\(usageAsk\.rep, true\)\}/);
  assert.match(p, /onCopy=\{\(\) => handleCopyReport\(usageAsk\.rep, true\)\}/);
  assert.match(p, /onCancel=\{\(\) => setUsageAsk\(null\)\}/);
  assert.match(p, /uniqueCopyName\(rt\.name\(rep\)/);
  assert.match(p, /nameLocked=\{!!inlineReportConfig\.nameLocked\}/);
  const d = read('components/reports/ReportUsageDialog.tsx');
  for (const id of ['report-usage-cancel', 'report-usage-copy', 'report-usage-edit']) assert.ok(d.includes(`data-testid="${id}"`), id);
  assert.match(d, /usageLines\(usage, LIST_CAP\)/);
  const e = read('components/reports/InlineCreateReport.tsx');
  assert.match(e, /readOnly=\{nameLocked\}/);
});

test('after a save from the run view the report runs again with the same range, filters and search', () => {
  const p = read('app/reports/page.tsx');
  assert.match(p, /editRestoreRef\.current = fromRun/);
  assert.match(p, /selectGuardiumReport\(newMeta, restore\)/);
  assert.match(p, /handleCopyReport[^]*editRestoreRef\.current = null/);
});

test('texts exist in TR and EN', () => {
  for (const l of ['tr', 'en']) {
    const d = read(`i18n/dictionaries/reportsPage.${l}.ts`);
    const i = d.indexOf('usage: {');
    const seg = d.slice(i, i + 1200);
    for (const k of ['title', 'alerts', 'deliveries', 'more', 'hint', 'edit', 'copy', 'cancel', 'copyWord', 'nameLocked', 'nameLockedHint']) assert.match(seg, new RegExp(`\\b${k}:`), `${l}.${k}`);
  }
});

test('usageOf matches alerts and deliveries by report name (trimmed, case-insensitive)', () => {
  const u = U.usageOf('Rapor A', [{ name: 'A1', report_name: 'rapor a ' }, { name: 'B1', report_name: 'Rapor B' }], [{ name: 'D1', report_name: 'Rapor A' }]);
  assert.deepEqual(u, { alerts: ['A1'], deliveries: ['D1'] });
  assert.equal(U.usageCount(u), 2);
  assert.equal(U.usageCount(U.usageOf('X', [], [])), 0);
});

test('usage list is capped with +N more', () => {
  const u = { alerts: ['a1', 'a2', 'a3', 'a4'], deliveries: ['d1', 'd2', 'd3'] };
  const l = U.usageLines(u, 5);
  assert.deepEqual(l, { alerts: ['a1', 'a2', 'a3', 'a4'], deliveries: ['d1'], more: 2 });
  assert.equal(U.usageLines({ alerts: ['a'], deliveries: [] }, 5).more, 0);
});

test('copy naming: "<name> (kopya)", then "(kopya 2)" ..., case-insensitive, EN word', () => {
  assert.equal(U.uniqueCopyName('Rapor', ['Rapor'], 'kopya'), 'Rapor (kopya)');
  assert.equal(U.uniqueCopyName('Rapor', ['Rapor', 'rapor (KOPYA)'], 'kopya'), 'Rapor (kopya 2)');
  assert.equal(U.uniqueCopyName('Rapor', ['Rapor (kopya)', 'Rapor (kopya 2)'], 'kopya'), 'Rapor (kopya 3)');
  assert.equal(U.uniqueCopyName('Report', [], 'copy'), 'Report (copy)');
});
console.log(`\n${passed} passed`);
