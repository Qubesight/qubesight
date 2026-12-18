#!/usr/bin/env node
// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Unit test of lib/reportSearch.ts: how the term in the report search box is interpreted (session id, record id, IP, user:, text).
// The examples are the same as in the server-side Go test; both sides must follow the same rule.
// Usage: node scripts/report-search.test.cjs
const ts = require('typescript');
const fs = require('fs');
const path = require('path');
const assert = require('assert');

const file = path.resolve(__dirname, '..', 'src', 'lib', 'reportSearch.ts');
const out = ts.transpileModule(fs.readFileSync(file, 'utf8'), {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
}).outputText;
const m = { exports: {} };
new Function('module', 'exports', 'require', out)(m, m.exports, require);
const { parseReportSearch, splitSearchTerms } = m.exports;

const cases = [
  ['', '', ''],
  ['   ', '', ''],
  ['741384000000173481', 'session', '741384000000173481'],
  ['  741384000000173481 ', 'session', '741384000000173481'],
  ['12345', 'text', '12345'],
  ['6AFB6EB7-0000-0000-1A49-ECD1EA50658B', 'log_id', '6afb6eb7-0000-0000-1a49-ecd1ea50658b'],
  ['192.0.2.135', 'ip', '192.0.2.135'],
  ['fe80::1', 'ip', 'fe80::1'],
  ['::1', 'ip', '::1'],
  ['customer', 'text', 'customer'],
  ['select * from t', 'text', 'select * from t'],
  ['schema:table', 'text', 'schema:table'],
  ['"741384000000173481"', 'text', '741384000000173481'],
  ['"192.0.2.1"', 'text', '192.0.2.1'],
  ['""', '', ''],
  ['session:55', 'session', '55'],
  ['SID: 741384000000173481', 'session', '741384000000173481'],
  ['id:ABC', 'log_id', 'abc'],
  ['ip:198.51.100.1', 'ip', '198.51.100.1'],
  ['user:SYSTEM', 'user', 'SYSTEM'],
  ['db_user:app_rw', 'user', 'app_rw'],
  ['text:741384000000173481', 'text', '741384000000173481'],
  ['sql: DROP TABLE', 'text', 'DROP TABLE'],
  ['user:', '', ''],
  ['1.2.3', 'text', '1.2.3'],
  ['drop "table orders"', 'text', 'drop table orders'],
  ['login failed', 'text', 'login failed'],
  ['user:"ali"', 'user', '"ali"'],
  ['x"y z', 'text', 'xy z'],
];
// Same examples as TestSplitSearchTerms in report_fold_test.go: quoted = one phrase, unquoted words = separate terms (all must match).
const splits = [
  ['login', ['login']], ['  a   b  ', ['a', 'b']], ['"login failed"', ['login failed']], ['x "a  b" y', ['x', 'a  b', 'y']],
  ['"unterminated foo', ['unterminated', 'foo']], ['""', []], ['a "" b', ['a', 'b']], ['"a" "b"', ['a', 'b']],
  ['1 2 3 4 5 6 7 8 9 10', ['1', '2', '3', '4', '5', '6', '7', '8']], ['"  spaced phrase  "', ['spaced phrase']], ['tab\tsep', ['tab', 'sep']],
  ['SELECT "İstanbul" FROM', ['SELECT', 'İstanbul', 'FROM']],
];
for (const [input, want] of splits) assert.deepStrictEqual(splitSearchTerms(input), want, `splitSearchTerms(${JSON.stringify(input)})`);
assert.deepStrictEqual(parseReportSearch('drop "table orders"').terms, ['drop', 'table orders']);
let n = 0;
for (const [input, kind, term] of cases) {
  const got = parseReportSearch(input);
  assert.deepStrictEqual({ kind: got.kind, term: got.term }, { kind, term }, `parseReportSearch(${JSON.stringify(input)})`);
  n++;
}
console.log(`report-search: ${n}/${cases.length} ok`);
