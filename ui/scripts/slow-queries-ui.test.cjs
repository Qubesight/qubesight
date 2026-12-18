// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Dashboards -> Slow queries contract test: source level, needs no browser.
 * Usage: node scripts/slow-queries-ui.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const monorepo = require('./lib/monorepo.cjs');
const src = path.resolve(__dirname, '..', 'src');
const read = (f) => fs.readFileSync(path.join(src, f), 'utf8');
let failed = 0;
const test = (name, fn) => {
  try { fn(); console.log(`PASS ${name}`); } catch (e) { failed++; console.log(`FAIL ${name}\n     ${String(e.message).split('\n')[0]}`); }
};
const serverTest = monorepo.gate(test); // server-source contract checks run only inside the monorepo
const comp = read('components/dashboards/SlowQueries.tsx');

test('every table column is sortable (aria-sort) and sorting is client-side over all groups', () => {
  for (const k of ['pattern', 'kind', 'count', 'avg_ms', 'p95_ms', 'max_ms', 'rows_examined_avg', 'db_name', 'db_user', 'last_seen']) assert.ok(comp.includes(`th('${k}'`), k);
  assert.match(comp, /aria-sort=/);
  assert.match(comp, /limit', '100'/, 'all groups are fetched so filters/sort see every row');
});
test('database, user and duration-threshold filters exist', () => {
  for (const id of ['slow-filter-db', 'slow-filter-user', 'slow-filter-min', 'slow-no-match']) assert.ok(comp.includes(id), id);
});
serverTest('database and user filters are sent to the API (server-side, on the measurement rows) and options come from the response', () => {
  assert.match(comp, /q\.set\('db_name', dbName\)/);
  assert.match(comp, /q\.set\('db_user', dbUser\)/);
  assert.match(comp, /body\.databases/);
  assert.match(comp, /body\.users/);
  assert.doesNotMatch(comp, /g\.db_name === dbName/, 'a per-pattern sample must not decide the filter');
  assert.match(comp, /groups\.length === 0 && !dbName && !dbUser/, 'an empty filtered result shows the no-match message, not the "nothing ingested" one');
  const go = fs.readFileSync(path.resolve(__dirname, '..', '..', 'cmd/control-plane/internal/api/slowlog_settings.go'), 'utf8');
  assert.match(go, /slowDimFilter\(q\.Get\("db_name"\), q\.Get\("db_user"\)\)/);
  assert.match(go, /anyIf\(db_user, db_user != ''\)/);
});
test('the shared dashboard window (hours or from/to) is forwarded to the API', () => {
  assert.match(comp, /range\.query/);
  assert.doesNotMatch(comp, /hoursOf\(/, 'custom range end must not be dropped');
});
test('table scrolls inside its card with a sticky header (rows are never clipped)', () => {
  assert.match(comp, /overflow-auto custom-scrollbar min-h-0 flex-1/);
  assert.match(comp, /sticky top-0/);
  assert.match(comp, /fit:flex-1/);
});
test('statement detail dialog shows the pattern and closes with Escape', () => {
  assert.match(comp, /role="dialog"/);
  assert.match(comp, /slow-detail-pattern/);
  // Escape, initial focus, focus trap and focus return come from the shared dialog hook.
  assert.match(comp, /useModalFocus\(dialogRef, !!detail, \(\) => setDetail\(null\)\)/);
});
test('numeric cells never wrap', () => {
  assert.ok((comp.match(/tabular-nums whitespace-nowrap/g) || []).length >= 5);
});
test('EN and TR dictionaries carry the new keys', () => {
  for (const lang of ['en', 'tr']) {
    const d = read(`i18n/dictionaries/slowlogs.${lang}.ts`);
    for (const k of ['colDb', 'colUser', 'colServer', 'filterDb', 'filterUser', 'filterMin', 'any', 'shown', 'noMatch', 'detailTitle', 'close', 'detailNote']) assert.ok(d.includes(`${k}:`), `${lang}.${k}`);
  }
});
process.exit(failed ? 1 : 0);
