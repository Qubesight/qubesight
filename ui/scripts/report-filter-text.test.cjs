// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// R7-N1 / R7-N4: readable default-report filters (stored values untouched) and the ticket's origin-report link keeping the report's own filters.
const fs = require('fs'); const path = require('path'); const assert = require('assert'); const ts = require('typescript');
const src = path.join(__dirname, '..', 'src');
const read = (f) => fs.readFileSync(path.join(src, f), 'utf8');
require.extensions['.ts'] = (m, file) => { m._compile(ts.transpileModule(fs.readFileSync(file, 'utf8'), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019 } }).outputText, file); };
const F = require(path.join(src, 'components/reports/filterText.ts'));
let passed = 0;
function test(n, f) { try { f(); passed++; console.log(`PASS ${n}`); } catch (e) { console.log(`FAIL ${n}\n  ${e.stack.split('\n').slice(0, 3).join('\n  ')}`); process.exitCode = 1; } }
const flat = (o, p = '', out = {}) => { for (const [k, v] of Object.entries(o)) typeof v === 'object' ? flat(v, p + k + '.', out) : (out[p + k] = v); return out; };
const dict = (l) => flat(require(path.join(src, `i18n/dictionaries/reportsPage.${l}.ts`)).default);
const mk = (l) => { const d = dict(l); return (k, p) => (d[k] ?? k).replace(/\{(\w+)\}/g, (_, x) => String(p?.[x])); };

test('the server\'s stored default filters get human text in TR and EN', () => {
  const tr = mk('tr'), en = mk('en');
  assert.equal(F.specialText(tr, 'outcome', '=failed', 'Sonuç'), 'Sonuç: başarısız veya hatalı');
  assert.equal(F.specialText(en, 'outcome', '=failed', 'Outcome'), 'Outcome: failed or with error');
  assert.equal(F.specialText(tr, 'objects', '~.', 'Nesne'), 'Nesne: boş değil');
  assert.equal(F.specialText(en, 'sql_query', '~\\S', 'Full SQL query'), 'Full SQL query: not empty');
  assert.match(F.specialText(tr, 'request_type', '~^(DB_SQL|DB_ACCESS)$', 'İstek türü'), /yalnız SQL/);
  assert.match(F.specialText(en, 'request_type', '~^(DB_SQL|DB_ACCESS)$', 'x'), /SQL records only/);
  // ordinary filters are untouched
  assert.equal(F.specialText(tr, 'db_user', '=scott', 'Kullanıcı'), null);
  assert.equal(F.specialText(tr, 'objects', '~customers', 'Nesne'), null);
  assert.equal(F.specialText(tr, 'outcome', '=ok', 'Sonuç'), null);
});

test('the stored patterns match the server templates (report_catalog.go) and the editor round-trips them unchanged', () => {
  const go = fs.readFileSync(path.join(__dirname, '..', '..', 'cmd/control-plane/internal/api/report_catalog.go'), 'utf8');
  // 2.0.140: the old SQL detail report was merged into the all-SQL report (its saved text filter is no longer a template); the survivor's description still tells the user to type it.
  const audit = fs.readFileSync(path.join(__dirname, '..', '..', 'cmd/control-plane/internal/api/report_default_audit.go'), 'utf8');
  assert.ok(go.includes('p("objects", "~.")') && go.includes('p("outcome", "=failed")') && audit.includes('SQL filtresine ~\\\\S yazın'));
  assert.ok(fs.readFileSync(path.join(__dirname, '..', '..', 'cmd/control-plane/internal/api/report_default_audit.go'), 'utf8').includes('sqlOnly = "~^(DB_SQL|DB_ACCESS)$"'));
  const pg = read('app/reports/page.tsx');
  assert.match(pg, /NOT_EMPTY_PATTERNS\.includes\(v\.trim\(\)\)\) return \{ op: 'notempty', operand: v\.trim\(\) \}/, 'operand keeps the stored pattern');
  assert.match(pg, /case 'notempty': return NOT_EMPTY_PATTERNS\.includes\(operand\) \? operand : NOT_EMPTY_DEFAULT/, 'rebuilding a stored pattern returns it unchanged');
  assert.deepEqual(F.NOT_EMPTY_PATTERNS, ['~.', '~\\S']);
  assert.match(pg, /value: 'notempty', labelKey: 'reportsPage\.op\.notempty'/, 'the editor offers "not empty" as an operator');
  assert.match(pg, /buildFilterValue\(e\.target\.value as FilterOp, op === 'notempty' \? '' : operand\)/, 'leaving not-empty does not leak the pattern as an operand');
  assert.ok(dict('tr')['reportsPage.op.notempty'] && dict('en')['reportsPage.op.notempty']);
});

test('the same text is used by the chip, the Save-as summary and the delivery filter chips', () => {
  assert.match(read('app/reports/page.tsx'), /report-filter-chip-special/);
  assert.match(read('app/reports/page.tsx'), /specialText\(t, p\.key, p\.value, label\) \?\? /);
  assert.match(read('components/reports/ReportDeliveries.tsx'), /delivery-filter-special/);
  // chips stay editable and removable: the chip button and the remove button are unchanged around the text
  const pg = read('app/reports/page.tsx');
  assert.match(pg, /onClick=\{\(\) => setEditingFilterIdx\(active \? null : idx\)\}/);
  assert.match(pg, /removeGuardiumParam\(idx\)/);
});

test('R7-N4: the ticket origin-report link merges the report\'s own filters', () => {
  const tk = read('components/tickets/TicketDetail.tsx');
  assert.match(tk, /new URLSearchParams\(\{ tab: 'catalog', open: ref, merge: '1' \}\)/);
  // same convention as the other open-in-report links
  assert.match(read('components/dashboards/InventoryActions.tsx'), /merge: '1'/);
  // how the reports page treats merge: saved filters kept, URL params win on the same key
  const pg = read('app/reports/page.tsx');
  assert.match(pg, /merge: sp\.get\('merge'\) === '1'/);
  assert.match(pg, /filter\(\(p\) => !ov!\.params\.some\(\(o\) => o\.key === p\.key\)\)/);
});
console.log(`\n${passed} passed`);
