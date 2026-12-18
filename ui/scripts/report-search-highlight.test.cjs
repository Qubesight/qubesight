// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Search highlighting in report cells: same semantics as the server's report search, markup-free.
const fs = require('fs'); const path = require('path'); const assert = require('assert'); const ts = require('typescript'); const Module = require('module');
const src = path.join(__dirname, '..', 'src');
const read = (f) => fs.readFileSync(path.join(src, f), 'utf8');
const orig = Module._resolveFilename;
Module._resolveFilename = function (req, ...r) { return orig.call(this, req.startsWith('@/') ? path.join(src, req.slice(2)) : req, ...r); };
require.extensions['.ts'] = (m, file) => { m._compile(ts.transpileModule(fs.readFileSync(file, 'utf8'), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019 } }).outputText, file); };
const H = require(path.join(src, 'components/reports/searchHighlight.ts'));
let passed = 0;
function test(n, f) { try { f(); passed++; console.log(`PASS ${n}`); } catch (e) { console.log(`FAIL ${n}\n  ${e.stack.split('\n').slice(0, 3).join('\n  ')}`); process.exitCode = 1; } }
const hits = (segs) => (segs || []).filter((s) => s.hit).map((s) => s.text);
const joined = (segs) => segs.map((s) => s.text).join('');
const clean = (k) => k.toLowerCase().replace(/[\s]/g, '_');

test('case-insensitive, every occurrence, text round-trips', () => {
  const s = H.splitMatches('SELECT * FROM Orders o JOIN orders2', 'orders');
  assert.deepEqual(hits(s), ['Orders', 'orders']);
  assert.equal(joined(s), 'SELECT * FROM Orders o JOIN orders2');
});

test('folding is the server\'s ONE fold (report_fold.go): İ, I, ı -> i; every other letter lower-cased (Turkish letters included)', () => {
  assert.deepEqual(hits(H.splitMatches('İSTANBUL istanbul Istanbul ıstanbul', 'istanbul')), ['İSTANBUL', 'istanbul', 'Istanbul', 'ıstanbul']);
  assert.deepEqual(hits(H.splitMatches('ISTANBUL', 'İstanbul')), ['ISTANBUL']);
  assert.deepEqual(hits(H.splitMatches('ISPARTA', 'ısparta')), ['ISPARTA'], 'I matches dotless ı');
  assert.deepEqual(hits(H.splitMatches('ığdır IĞDIR', 'ığdır')), ['ığdır', 'IĞDIR']);
  assert.deepEqual(hits(H.splitMatches('Şişli ŞİŞLİ çağrı ÇAĞRI Öğrenci ÖĞRENCİ ÜYE üye', 'şişli')), ['Şişli', 'ŞİŞLİ']);
  assert.deepEqual(hits(H.splitMatches('ÇAĞRI çağrı', 'ÇAĞRI')), ['ÇAĞRI', 'çağrı']);
  assert.deepEqual(hits(H.splitMatches('ÜYE üye', 'üye')), ['ÜYE', 'üye']);
  assert.deepEqual(hits(H.splitMatches('Öğrenci ÖĞRENCİ', 'öğrenci')), ['Öğrenci', 'ÖĞRENCİ']);
  assert.equal(H.foldChar('İ'), 'i');
  assert.equal(H.foldChar('ı'), 'i');
  assert.equal(H.foldChar('I'), 'i');
  assert.equal(H.foldChar('A'), 'a');
});

test('regex metacharacters and LIKE wildcards are plain characters', () => {
  assert.deepEqual(hits(H.splitMatches('a.b a+b (x) [y] $1 a_b a%b', '.')), []);
  assert.equal(H.splitMatches('axb', 'a.b'), null);
  assert.deepEqual(hits(H.splitMatches('a.b axb', 'a.b')), ['a.b']);
  assert.deepEqual(hits(H.splitMatches('x(1+1)y', '(1+1)')), ['(1+1)']);
  assert.deepEqual(hits(H.splitMatches('50% off, a_b', '_b')), ['_b']);
  assert.deepEqual(hits(H.splitMatches('50% off', '0%')), ['0%']);
  assert.deepEqual(hits(H.splitMatches('\\d+ \\d+', '\\d+')), ['\\d+', '\\d+']);
});

test('overlapping occurrences are marked once, left to right; a QUOTED phrase is one term, unquoted words are separate terms', () => {
  assert.deepEqual(hits(H.splitMatches('aaaa', 'aa')), ['aa', 'aa']);
  assert.deepEqual(hits(H.splitMatches('aaa', 'aa')), ['aa']);
  assert.deepEqual(hits(H.splitMatches('select name from t', 'name from')), ['name from']);
  assert.equal(H.splitMatches('from name', 'name from'), null, 'a single term is a phrase: order matters');
  // several terms: each is highlighted (the server needs all of them, in any order)
  const two = H.buildHighlight('drop orders', {}, clean);
  assert.deepEqual(two.search.terms, ['drop', 'orders']);
  assert.deepEqual(hits(H.highlightCell(two, 'sql_query', 'DROP TABLE Orders')), ['DROP', 'Orders']);
  const phrase = H.buildHighlight('"drop table" orders', {}, clean);
  assert.deepEqual(phrase.search.terms, ['drop table', 'orders']);
  assert.deepEqual(hits(H.highlightCell(phrase, 'sql_query', 'drop table orders; table drop')), ['drop table', 'orders']);
  assert.deepEqual(hits(H.splitMatchesMulti('abcdef', ['abcd', 'cdef'])), ['abcdef'], 'overlapping hits of two terms merge');
  assert.equal(joined(H.splitMatchesMulti('abcdef xyz', ['abcd', 'cdef'])), 'abcdef xyz');
});

test('terms under 2 characters are never highlighted; astral characters keep their indices', () => {
  assert.equal(H.splitMatches('abc', 'a'), null);
  assert.equal(H.buildHighlight('a', {}, clean), null);
  assert.equal(H.buildHighlight('  ', {}, clean), null);
  assert.deepEqual(hits(H.splitMatches('x😀y😀z', '😀y')), ['😀y']);
  assert.equal(joined(H.splitMatches('x😀y😀z', '😀y')), 'x😀y😀z');
});

test('HTML-like content stays text (segments are plain strings; no dangerouslySetInnerHTML anywhere)', () => {
  const s = H.splitMatches('<script>alert(1)</script> <b>x</b>', 'script');
  assert.deepEqual(hits(s), ['script', 'script']);
  assert.equal(joined(s), '<script>alert(1)</script> <b>x</b>');
  for (const f of ['components/reports/HitText.tsx', 'components/reports/data-table/ReportDataTable.tsx', 'components/reports/data-table/DataTableRowInspector.tsx']) assert.doesNotMatch(read(f), /dangerouslySetInnerHTML/, f);
  assert.match(read('components/reports/HitText.tsx'), /<mark key=\{i\}/);
});

test('which columns and kinds: text in the five searched columns; ids exact in their own columns; prefixes/quotes stripped', () => {
  const t = H.buildHighlight('"Orders"', {}, clean);
  assert.equal(t.search.term, 'Orders');
  assert.deepEqual(hits(H.highlightCell(t, 'sql_query', 'select * from orders')), ['orders']);
  assert.deepEqual(hits(H.highlightCell(t, 'db_name', 'ORDERS_DB')), ['ORDERS']);
  assert.equal(H.highlightCell(t, 'verb', 'orders'), null, 'a column the server does not search is not marked');
  const s = H.buildHighlight('sql:drop table', {}, clean);
  assert.equal(s.search.term, 'drop table');
  const sess = H.buildHighlight('123456789012345678', {}, clean);
  assert.equal(sess.search.kind, 'session');
  assert.deepEqual(hits(H.highlightCell(sess, 'session_id', '123456789012345678')), ['123456789012345678']);
  assert.equal(H.highlightCell(sess, 'session_id', '1234567890123456789'), null, 'exact match only, as on the server');
  assert.equal(H.highlightCell(sess, 'sql_query', '123456789012345678'), null);
  const u = H.buildHighlight('user:SCOTT', {}, clean);
  assert.deepEqual(hits(H.highlightCell(u, 'db_user', 'scott')), ['scott']);
  assert.equal(H.highlightCell(u, 'db_user', 'scott2'), null);
  const ip = H.buildHighlight('203.0.113.1', {}, clean);
  assert.deepEqual(hits(H.highlightCell(ip, 'server_ip', '203.0.113.1')), ['203.0.113.1']);
  assert.equal(H.highlightCell(ip, 'client_ip', '203.0.113.12'), null);
});

test('contains filters are marked lighter in their own column; wildcard / operator filters are not', () => {
  const spec = H.buildHighlight('', { db_user: 'scott', objects: '=emp', sql_query: '~\\S', client_ip: '10.%', verb: 'sel_', search: 'zz' }, clean);
  assert.deepEqual(spec.filters, [{ col: 'db_user', term: 'scott' }]);
  const segs = H.highlightCell(spec, 'db_user', 'SCOTT_X');
  assert.deepEqual(hits(segs), ['SCOTT']);
  assert.equal(segs[0].tone, 'filter');
  assert.equal(H.highlightCell(spec, 'objects', 'emp'), null);
  // a search hit wins in a cell that both would mark
  const both = H.buildHighlight('scott', { db_user: 'scott' }, clean);
  assert.equal(H.highlightCell(both, 'db_user', 'scott')[0].tone, 'search');
});

test('hints: first hit offset and snippet', () => {
  const long = 'x'.repeat(100) + 'NEEDLE' + 'y'.repeat(100);
  const segs = H.splitMatches(long, 'needle');
  assert.equal(H.firstHitOffset(segs), 100);
  const sn = H.snippetAround(segs, 10);
  assert.ok(sn.startsWith('…') && sn.endsWith('…') && sn.includes('NEEDLE'));
});

test('wiring: highlight follows the APPLIED run, export is untouched, copy stays plain, strings in both languages', () => {
  const pg = read('app/reports/page.tsx');
  assert.match(pg, /setAppliedView\(\{ search: String\(appliedPayload\?\.search \?\? ''\)/);
  assert.match(pg, /highlight=\{resultHighlight\}/);
  const tbl = read('components/reports/data-table/ReportDataTable.tsx');
  assert.match(tbl, /data-testid="report-match-hint"/);
  assert.match(tbl, /<DataTableRowInspector[\s\S]*highlight=\{highlight\}/);
  assert.equal((tbl.match(/<HitText /g) || []).length, 5, 'sql x2, ip, compact text, wrapped text');
  // export reads the server payload, not the cells
  assert.match(pg, /body: JSON\.stringify\(\{ request: \{ \.\.\.base, index_from: 1 \}/);
  for (const l of ['tr', 'en']) assert.match(read(`i18n/dictionaries/reportsUi.${l}.ts`), /matchIn:/);
});
console.log(`\n${passed} passed`);
