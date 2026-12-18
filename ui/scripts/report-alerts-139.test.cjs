// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Report alerts: new conditions, per-group alerts, backtesting and the half-open range of the "Open report" link
   (toex=1 -> to_exclusive). Source contract and dictionary check. Usage: node scripts/report-alerts-139.test.cjs */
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
  return d;
}
const dialog = read('src/components/reports/ReportAlertDialog.tsx');
const lib = read('src/components/reports/reportAlert.ts');
const page = read('src/app/reports/page.tsx');

test('all seven condition kinds are offered', () => {
  for (const k of ['not_empty', 'empty', 'more_than', 'less_than', 'value_above', 'value_below', 'change_pct']) assert.ok(lib.includes(`'${k}'`), k);
  assert.ok(dialog.includes('COND_KINDS.map'));
});
test('value / change / per-group inputs and backtest are in the dialog', () => {
  for (const id of ['report-alert-value-row', 'report-alert-change-row', 'report-alert-group-row', 'report-alert-per-group', 'report-alert-backtest', 'report-alert-backtest-result'])
    assert.ok(dialog.includes(id), id);
  assert.ok(dialog.includes('`${BASE}/backtest`') && dialog.includes('windows: 6'));
});
test('per-group off sends no group_column', () => {
  const f = dialog.slice(dialog.indexOf('const body = ()'), dialog.indexOf('const runBacktest'));
  assert.ok(f.includes('delete c.group_column') && f.includes('delete c.group_cap'));
});
test('change % is limited to equal-length ranges in the form too', () => {
  assert.ok(dialog.includes("t('reportAlert.dialog.changeWindow')") && lib.includes("CHANGE_WINDOWS = ['last', 'previous_day', 'previous_week']"));
});
test('report page: toex=1 makes the request half-open only while the linked end is kept', () => {
  assert.ok(page.includes("toExclusive: sp.get('toex') === '1'"));
  assert.ok(page.includes("'toex'"), 'toex removed from the URL after use');
  assert.ok(page.includes('const toExclusive = isZonedInstant(tDate, getActiveTimeZone(), exclusiveToRef.current);'));
  assert.ok(page.includes('to_exclusive: true'));
  assert.ok(page.includes("toExclusive ? '|x' : ''"), 'count cache key separates half-open counts');
});
for (const lang of ['tr', 'en']) {
  test(`${lang}: new keys exist and are non-empty`, () => {
    const d = dict(`src/i18n/dictionaries/reportAlert.${lang}.ts`).reportAlert;
    for (const k of ['value_aboveText', 'value_belowText', 'change_any', 'change_up', 'change_down', 'perGroup']) assert.ok(d.cond[k], `cond.${k}`);
    for (const k of ['value_above', 'value_below', 'change_pct']) assert.ok(d.condOpt[k], `condOpt.${k}`);
    for (const k of ['backtest', 'backtestInfo', 'backtestSummary', 'perGroupInfo', 'groupCapInfo', 'pctInfo', 'columnInfo']) assert.ok(d.dialog[k], `dialog.${k}`);
    assert.ok(d.history.value && d.note.no_baseline);
  });
}
test('tr: terms (Sına, Vazgeç, Sütun)', () => {
  const d = dict('src/i18n/dictionaries/reportAlert.tr.ts').reportAlert;
  assert.equal(d.dialog.backtest, 'Geriye dönük sına');
  assert.equal(d.dialog.cancel, 'Vazgeç');
  assert.equal(d.dialog.column, 'Sütun');
  assert.ok(!/kolon/i.test(JSON.stringify(d.dialog)), 'use "sütun", not "kolon"');
});
test('audit action label for backtest', () => {
  for (const lang of ['tr', 'en']) assert.ok(read(`src/i18n/dictionaries/auditActions.${lang}.ts`).includes('report_alert_backtest'));
});
console.log(`${passed} geçti`);
