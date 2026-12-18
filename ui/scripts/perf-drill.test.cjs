#!/usr/bin/env node
// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Unit test of components/dashboards/perfDrill.ts: Performance dashboard item -> ready report + filter + window. Filter definitions must match the dashboard
// summary (dash_rollup.go: response-time buckets b1..b6, measurement 1 ms ... 2e9 ms) and the report's operator prefixes (range:, =).
const ts = require('typescript');
const fs = require('fs');
const path = require('path');
const Module = require('module');
const assert = require('assert');

const src = path.resolve(__dirname, '..', 'src');
// Report names come from the REP constant in InventoryActions.tsx (the component file needs React, so the object text is read).
const inv = fs.readFileSync(path.join(src, 'components/dashboards/InventoryActions.tsx'), 'utf8');
const repText = inv.match(/export const REP = (\{[\s\S]*?\}) as const;/)[1];
const REP = Function(`return (${repText});`)();
function load(file, stubs = {}) {
  const out = ts.transpileModule(fs.readFileSync(file, 'utf8'), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019, esModuleInterop: true } }).outputText;
  const m = new Module(file);
  m.filename = file;
  m.paths = Module._nodeModulePaths(path.dirname(file));
  const origRequire = m.require.bind(m);
  m.require = (id) => (id in stubs ? stubs[id] : origRequire(id));
  m._compile(out, file);
  return m.exports;
}
const vf = load(path.join(src, 'lib/verbFilter.ts'));
const d = load(path.join(src, 'components/dashboards/perfDrill.ts'), { '@/components/dashboards/InventoryActions': { REP }, '@/lib/verbFilter': vf });

const rv = (tgt) => Object.fromEntries(tgt.params.map((p) => [p.key, p.value]));

// Command distribution and activity dictionary: SQL report; the command filter matches the dashboard's upper-case key, a case-insensitive exact
// match (~(?i)^VERB$: a "SELECT" row also finds events written as select, but not "SELECT INTO"); "Other" (empty verb) and an empty user
// build no filter.
assert.deepStrictEqual(d.verbReport('UPDATE'), { name: REP.sql, params: [{ key: 'verb', value: '~(?i)^UPDATE$' }] });
assert.strictEqual(d.verbReport('Diğer'), undefined);
assert.deepStrictEqual(rv(d.userVerbReport('SCOTT', 'SELECT')), { db_user: '=SCOTT', verb: '~(?i)^SELECT$' });
// Regular-expression special characters are escaped; a verb with spaces stays as is.
assert.strictEqual(rv(d.verbReport('ALTER TABLE')).verb, '~(?i)^ALTER TABLE$');
assert.strictEqual(rv(d.verbReport('A.B(C)*')).verb, '~(?i)^A\\.B\\(C\\)\\*$');
{
  const re = new RegExp(rv(d.verbReport('SELECT')).verb.slice(1).replace('(?i)', ''), 'i');
  assert.ok(re.test('select') && re.test('SELECT') && !re.test('SELECT INTO') && !re.test('XSELECT'));
}
// The row of the Access and Activity -> Query Type list uses the same shared filter (InventoryActions.tsx KIND.verbs).
assert.deepStrictEqual(vf.verbParam(' grant '), { key: 'verb', value: '~(?i)^grant$' });
assert.ok(/verbs: \{ report: REP\.all, param: \(n\) => verbParam\(n\) \}/.test(inv), 'Sorgu Tipi satırı verbParam kullanmalı');
assert.strictEqual(d.userVerbReport('?', 'SELECT'), undefined);
assert.strictEqual(REP.sql, 'SQL Aktivitesi (Tümü)');
assert.strictEqual(REP.failedSql, 'Başarısız SQL Komutları');
assert.strictEqual(REP.sessionTimeline, 'Oturum Zaman Çizelgesi (Tek Oturum)');

// Response-time buckets: [1,10) [10,100) [100,1000) [1000,10000) [10000,60000) [60000, 2e9] - the dashboard's b1..b6 definition.
const want = ['1..10', '10..100', '100..1000', '1000..10000', '10000..60000', '60000..2000000001'];
want.forEach((w, i) => assert.deepStrictEqual(d.rtBucketReport(i), { name: REP.sql, params: [{ key: 'response_time', value: `range:${w}` }] }, `bucket ${i}`));
assert.strictEqual(d.rtBucketReport(6), undefined);
assert.strictEqual(rv(d.rtMeasuredReport()).response_time, 'range:1..2000000001');
assert.strictEqual(rv(d.rtAtLeastReport(1234.9)).response_time, 'range:1234..2000000001');
assert.strictEqual(d.rtAtLeastReport(0), undefined);
assert.strictEqual(d.rtAtLeastReport(undefined), undefined);

// Day x hour cell.
assert.deepStrictEqual(rv(d.heatReport(3, 14)), { local_dow_hour: '=3:14' });
assert.strictEqual(d.heatReport(0, 1), undefined);
assert.strictEqual(d.heatReport(1, 24), undefined);

// Hourly flow bucket -> window (UTC), clipped to the dashboard's window.
assert.deepStrictEqual(d.bucketWindow('2026-11-12 13:00', 3600e3), { from: '2026-11-12T13:00:00.000Z', to: '2026-11-12T14:00:00.000Z' });
assert.deepStrictEqual(d.bucketWindow('2026-11-12 12:00', 6 * 3600e3, { from: '2026-11-12T13:00:00Z', to: '2026-11-12T15:00:00Z' }),
  { from: '2026-11-12T13:00:00.000Z', to: '2026-11-12T15:00:00.000Z' });
assert.strictEqual(d.bucketWindow('bozuk', 3600e3), undefined);

// Slowest query: the event's second (UTC) and user/database/session; placeholders do not become filters.
const s = d.slowQueryDrill({ time: '2026-11-12 13:05:07', user: 'SCOTT', db: 'ORCL', session_id: '42' });
assert.strictEqual(s.from, '2026-11-12T13:05:07.000Z');
assert.strictEqual(s.to, '2026-11-12T13:05:08.000Z');
assert.deepStrictEqual(rv(s.report), { db_user: '=SCOTT', db_name: '=ORCL', session_id: '=42' });
assert.deepStrictEqual(d.slowQueryDrill({ time: '2026-11-12 13:05:07', user: '?', db: '' }).report.params, []);
assert.strictEqual(d.slowQueryDrill({ time: '' }), undefined);
assert.deepStrictEqual(d.sessionReport('42'), { name: REP.sessionTimeline, params: [{ key: 'session_id', value: '=42' }] });
assert.strictEqual(d.sessionReport(''), undefined);

console.log('perf-drill: ok');
