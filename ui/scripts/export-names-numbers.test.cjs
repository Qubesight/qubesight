// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Report export: the file name comes from the report name in the UI language; the confirmation dialog and page footer write numbers with the app language's separator (browserless).
 * Usage: node scripts/export-names-numbers.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const root = path.resolve(__dirname, '..');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');
let passed = 0;
function test(name, fn) { try { fn(); passed++; console.log(`PASS ${name}`); } catch (e) { console.log(`FAIL ${name}\n  ${e && e.message}`); process.exitCode = 1; } }

const table = read('src/components/reports/data-table/ReportDataTable.tsx');
const pager = read('src/components/reports/data-table/DataTablePagination.tsx');
const page = read('src/app/reports/page.tsx');

test('E1: dosya adı exportName (dile göre rapor adı) üzerinden kurulur, yoksa reportName', () => {
  assert.match(table, /asciiSlug\(exportName \|\| reportName \|\| 'rapor'\)/);
  assert.match(page, /exportName=\{rt\.name\(selectedGuardiumReport\)\}/);
});
test('E2: saklama anahtarları (sütun sırası) hâlâ Türkçe kimlik reportName ile', () => {
  assert.match(table, /qubesight_col_order_\$\{reportName\}/);
});
test('E3: onay penceresi, hücre sayıları ve sayfa altlığı tarayıcı dilini değil uygulama dilini kullanır (fmtNum)', () => {
  assert.doesNotMatch(table, /toLocaleString\(/);
  assert.doesNotMatch(pager, /toLocaleString\(/);
  assert.match(table, /rows: fmtNum\(pendingExport\.rows\)/);
  assert.match(pager, /fmtNum\(totalServerCount\)/);
});
test('E4: fmtNum TR için nokta, EN için virgül ayracı kullanır', () => {
  const fmt = read('src/lib/format.ts');
  assert.match(fmt, /getStaticLocale\(\) === 'en' \? 'en-US' : 'tr-TR'/);
  assert.equal(new Intl.NumberFormat('tr-TR').format(6434), '6.434');
  assert.equal(new Intl.NumberFormat('en-US').format(6434), '6,434');
});
console.log(`${passed} passed`);
