// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Report footer source indicator: state mapping (source of the page response + source of the final count response -> what the footer shows) and wiring.
const ts = require('typescript'); const fs = require('fs'); const path = require('path'); const Module = require('module'); const assert = require('assert');
const read = (p) => fs.readFileSync(path.join(__dirname, '..', p), 'utf8');
const file = path.join(__dirname, '..', 'src/components/reports/reportSource.ts');
const m = new Module(file); m.filename = file;
m._compile(ts.transpileModule(fs.readFileSync(file, 'utf8'), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019 } }).outputText, file);
const { reportSourceView: v, readReportSource, emptyNoticeKind: e, archiveUnreachableOf } = m.exports;
let passed = 0;
function test(n, f) { try { f(); passed++; console.log(`PASS ${n}`); } catch (e) { console.log(`FAIL ${n}\n  ${e.stack.split('\n').slice(0, 3).join('\n  ')}`); process.exitCode = 1; } }

test('all live, archive not in scope -> live', () => {
  assert.deepEqual(v({ source: { live_days: 30, archive_days: 0, archive_read: false, archive_pending: false }, countDone: true }), { kind: 'live', live: 30, archive: 0, liveFrom: '' });
});
test('pending, count running -> searching', () => {
  const r = v({ source: { live_days: 5, archive_days: 25, archive_pending: true }, countDone: false });
  assert.equal(r.kind, 'searching');
});
test('pending -> count finishes with archive read -> live N / archive M', () => {
  const r = v({ source: { live_days: 5, archive_days: 25, archive_pending: true }, countSource: { live_days: 5, archive_days: 25, archive_read: true, live_from: '2026-12-01' }, countDone: true });
  assert.deepEqual(r, { kind: 'archive', live: 5, archive: 25, liveFrom: '2026-12-01' });
});
test('pending -> count finishes without archive -> live', () => {
  const r = v({ source: { live_days: 30, archive_days: 0, archive_pending: true }, countSource: { live_days: 30, archive_days: 0, archive_read: false }, countDone: true });
  assert.equal(r.kind, 'live');
});
test('a count source is ignored until the count is done', () => {
  const r = v({ source: { archive_days: 25, archive_pending: true }, countSource: { archive_read: true, archive_days: 25 }, countDone: false });
  assert.equal(r.kind, 'searching');
});
test('count done without a count source (facts-hybrid): days in scope decide', () => {
  assert.equal(v({ source: { live_days: 5, archive_days: 25, archive_pending: true }, countDone: true }).kind, 'archive');
  assert.equal(v({ source: { live_days: 30, archive_days: 0, archive_pending: true }, countDone: true }).kind, 'live');
});
test('archive read immediately -> archive chip', () => {
  const r = v({ source: { live_days: 10, archive_days: 20, archive_read: true }, countDone: false });
  assert.deepEqual(r, { kind: 'archive', live: 10, archive: 20, liveFrom: '' });
});
test('no source -> cold_source fallback or nothing', () => {
  assert.equal(v({ countDone: true, coldSource: true }).kind, 'cold');
  assert.equal(v({ source: null, countDone: false, coldSource: false }).kind, 'none');
  assert.equal(readReportSource(undefined), null);
  assert.equal(readReportSource('x'), null);
});

test('count without source keeps the page source: 1y range, archive days in scope -> never "live"', () => {
  assert.deepEqual(v({ source: { live_days: 2, archive_days: 363, archive_read: true }, countDone: true }), { kind: 'archive', live: 2, archive: 363, liveFrom: '' });
  assert.equal(v({ source: { live_days: 2, archive_days: 363 }, countDone: true }).kind, 'archive');
  assert.equal(v({ source: { live_days: 30, archive_days: 0, archive_read: false }, countDone: true }).kind, 'live');
});
test('count source replaces the page source only when present and not partial', () => {
  const page = { live_days: 2, archive_days: 0, archive_read: false };
  assert.equal(v({ source: page, countSource: { live_days: 41, archive_days: 58, archive_read: true }, countDone: true }).archive, 58);
  assert.deepEqual(v({ source: { live_days: 2, archive_days: 20, archive_read: true }, countSource: { live_days: 1, archive_days: 0, partial: true }, countDone: true }), { kind: 'archive', live: 2, archive: 20, liveFrom: '' });
});
test('live only when archive_days == 0 and archive_read == false', () => {
  assert.equal(v({ source: { live_days: 3, archive_days: 1, archive_read: false }, countSource: { archive_days: 1, archive_read: false }, countDone: true }).kind, 'archive');
  assert.equal(v({ source: { live_days: 3, archive_days: 0, archive_read: true }, countDone: true }).kind, 'archive');
});
test('empty result text: source-aware when the archive was read, else the server notice; no searching/found variant', () => {
  assert.equal(e({ source: { archive_read: true } }), 'none');
  assert.equal(e({ source: { archive_pending: true } }), 'server');
  assert.equal(e({ source: { live_days: 5, archive_days: 0 } }), 'server');
  assert.equal(e({ source: null }), 'server');
});
test('wiring: one text for an empty result, inside the empty-state card, no banner, no unreachable searching/found texts', () => {
  const pg = read('src/app/reports/page.tsx');
  assert.match(pg, /emptyNoticeKind\(\{ source: pageSource/);
  assert.match(pg, /empty: true/);
  assert.match(pg, /guardiumNotice && !\(guardiumNotice\.empty && guardiumColumns\.length > 0\)/);
  assert.match(pg, /emptyMessage=\{guardiumNotice\?\.empty \? guardiumNotice\.text : undefined\}/);
  assert.doesNotMatch(pg, /emptyPendingKeyRef|emptyFallbackRef|noteEmptyCount|emptySearching|emptyFound/);
  const tbl = read('src/components/reports/data-table/ReportDataTable.tsx');
  assert.match(tbl, /emptyMessage \? emptyMessage/);
  assert.match(tbl, /emptyMessage \|\| t\('reportsUi\.table\.noRecordsDesc'\)/);
});

test('wiring: page and count responses feed the chip; empty + pending has its own notice; dictionaries have TR and EN', () => {
  const pg = read('src/app/reports/page.tsx');
  assert.match(pg, /setGuardiumSource\(pageSource\)/);
  assert.match(pg, /readReportSource\(res\.data\.source\)/);
  assert.match(pg, /<ReportSourceChip view=\{reportSourceView\(/);
  for (const lang of ['tr', 'en']) {
    const d = read(`src/i18n/dictionaries/reportsPage.${lang}.ts`);
    for (const k of ['live', 'liveShort', 'searching', 'searchingShort', 'split', 'splitShort', 'hint', 'hintFrom', 'emptyNone']) assert.match(d, new RegExp(`\\n      ${k}: `), `${lang} ${k}`);
  }
  const chip = read('src/components/reports/ReportSourceChip.tsx');
  assert.match(chip, /\[@media\(min-width:1600px\)\]:hidden/); assert.match(chip, /hidden \[@media\(min-width:1600px\)\]:inline/);
});

test('archive unreachable: footer says live (never "archive N days"), the notice comes from the page source or the count source', () => {
  const au = { reason: 'dns', node: 'node-2', endpoint: 'minio:9000', place: 'minio:9000', place_en: 'minio:9000', days_unread: 4 };
  const src = { live_days: 5, archive_days: 4, archive_read: false, partial: true, archive_unreachable: au };
  assert.equal(v({ source: src, countDone: true }).kind, 'live');
  assert.equal(archiveUnreachableOf({ source: src }).days_unread, 4);
  assert.equal(archiveUnreachableOf({ source: { live_days: 5 }, countSource: src }).reason, 'dns');
  assert.equal(archiveUnreachableOf({ source: { live_days: 5, archive_days: 0 } }), null);
  assert.equal(archiveUnreachableOf({}), null);
});
test('wiring: the red notice is rendered on the report from the page/count source; TR and EN texts carry {place} and {n}', () => {
  const page = read('src/app/reports/page.tsx');
  assert.ok(/<ReportArchiveNotice info=\{archiveUnreachableOf\(\{ source: guardiumSource, countSource: guardiumCountSource \}\)\} \/>/.test(page));
  const tr = read('src/i18n/dictionaries/reportsPage.tr.ts'); const en = read('src/i18n/dictionaries/reportsPage.en.ts');
  assert.ok(tr.includes("Arşive ulaşılamıyor ({place}): {n} gün okunamadı. Canlı veriden gelen sonuçlar gösteriliyor."));
  assert.ok(en.includes("The archive is unreachable ({place}): {n} days could not be read. Results from live data are shown."));
  const comp = read('src/components/reports/ReportArchiveNotice.tsx');
  assert.ok(comp.includes('role="alert"') && comp.includes('bg-danger/10') && comp.includes('border-danger/30') && comp.includes('text-danger'));
});
console.log(`${passed} passed`);
