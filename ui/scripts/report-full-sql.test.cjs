// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// "Only full SQL" is a server-side view toggle (not a page-only client filter).
const fs = require('fs'); const path = require('path'); const assert = require('assert'); const ts = require('typescript');
const src = path.join(__dirname, '..', 'src');
const read = (f) => fs.readFileSync(path.join(src, f), 'utf8');
require.extensions['.ts'] = (m, file) => { m._compile(ts.transpileModule(fs.readFileSync(file, 'utf8'), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019 } }).outputText, file); };
const F = require(path.join(src, 'components/reports/fullSql.ts'));
let passed = 0;
function test(n, f) { try { f(); passed++; console.log(`PASS ${n}`); } catch (e) { console.log(`FAIL ${n}\n  ${e.stack.split('\n').slice(0, 3).join('\n  ')}`); process.exitCode = 1; } }

test('fullSqlState: free / locked (same stored not-empty filter) / hidden (another sql_query filter)', () => {
  assert.equal(F.fullSqlState([]), 'free');
  assert.equal(F.fullSqlState([{ key: 'db_user', value: '=x' }]), 'free');
  assert.equal(F.fullSqlState([{ key: 'sql_query', value: '~\\S' }]), 'locked');
  assert.equal(F.fullSqlState([{ key: 'SQL_Query', value: '~.' }]), 'locked');
  assert.equal(F.fullSqlState([{ key: 'sql_query', value: 'select' }]), 'hidden');
  assert.equal(F.fullSqlState([{ key: 'sql_query', value: '' }]), 'free', 'an empty row is no filter');
});

test('fullSqlApplies: only non-summary reports with the column and no own sql_query filter', () => {
  const cols = ['time', 'sql_query'];
  assert.equal(F.fullSqlApplies(true, '', cols, {}), true);
  assert.equal(F.fullSqlApplies(false, '', cols, {}), false);
  assert.equal(F.fullSqlApplies(true, 'user', cols, {}), false, 'summary reports have no sql_query');
  assert.equal(F.fullSqlApplies(true, '', ['time', 'verb'], {}), false);
  assert.equal(F.fullSqlApplies(true, '', ['Sql Query'], {}), true);
  assert.equal(F.fullSqlApplies(true, '', cols, { sql_query: '~\\S' }), false, 'no duplicate of an identical filter');
  assert.equal(F.fullSqlApplies(true, '', cols, { SQL_QUERY: 'x' }), false);
  assert.equal(F.FULL_SQL_FILTER_VALUE, '~\\S');
});

test('wiring: the run adds the filter server-side; no client-side page filtering; view state stays out of saved definitions', () => {
  const pg = read('app/reports/page.tsx');
  assert.match(pg, /if \(fullSqlApplies\(fullSQLOnlyRef\.current, rep\.summary, getReportDefaultColumns\(rep\), paramsObj\)\) paramsObj\.sql_query = NOT_EMPTY_DEFAULT;/);
  assert.doesNotMatch(pg, /visibleGuardiumResults/);
  assert.match(pg, /data=\{guardiumResults\}/);
  assert.match(pg, /onClick=\{\(\) => \{ setFullSQLOnly\(!fullSQLOnly\); refreshReport\(\{ page: 1 \}\); \}\}/);
  assert.match(pg, /sqlToggle !== 'hidden'/);
  assert.match(pg, /disabled=\{sqlToggle === 'locked'\}/);
  // payload (rows, count, export) is built from paramsObj; saves read guardiumExtraParams, which never contains the toggle
  assert.match(pg, /parameters: paramsObj/);
  assert.match(pg, /saved_params: guardiumExtraParams,/);
  assert.match(pg, /writeFullSqlUrl\(on\)/);
  const tbl = read('components/reports/data-table/ReportDataTable.tsx');
  assert.doesNotMatch(tbl, /pageFilterActive/);
  assert.match(tbl, /fullSqlOnly && data\.length === 0/);
  for (const l of ['tr', 'en']) {
    const d = read(`i18n/dictionaries/reportsUi.${l}.ts`);
    assert.doesNotMatch(d, /pageFilterInfo|pageFilterTotal/);
    assert.match(d, /pageFilterEmptyTitle: '(Bu aralıkta tam SQL içeren kayıt yok|No records with full SQL in this range)'/);
  }
});
console.log(`\n${passed} passed`);
