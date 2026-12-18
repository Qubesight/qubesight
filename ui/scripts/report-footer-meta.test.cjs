// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Report run view: no stats strip above the table; duration, time zone and cold-storage badge live in the footer line.
const fs = require('fs'); const path = require('path'); const assert = require('assert');
const read = (p) => fs.readFileSync(path.join(__dirname, '..', p), 'utf8');
let passed = 0;
function test(n, f) { try { f(); passed++; console.log(`PASS ${n}`); } catch (e) { console.log(`FAIL ${n}\n  ${e.stack.split('\n').slice(0, 3).join('\n  ')}`); process.exitCode = 1; } }

test('the stats strip is gone from the run view', () => {
  const pg = read('src/app/reports/page.tsx');
  for (const id of ['report-kpis', 'report-kpi-total', 'report-last-run', 'KpiRow', 'guardiumLastRunAt', 'formatClock']) assert.ok(!pg.includes(id), id);
});

test('the footer carries duration, time zone and the cold badge; the total and its states stay there', () => {
  const pg = read('src/app/reports/page.tsx');
  assert.match(pg, /footerMeta=\{\{/);
  assert.match(pg, /duration: guardiumDurationMs !== null \? t\('reportsPage\.kpi\.duration'/);
  assert.match(pg, /zone: timeZone/);
  assert.match(pg, /cold: <ReportSourceChip /);
  assert.match(read('src/components/reports/ReportSourceChip.tsx'), /data-testid="report-cold-source"/);
  const pg2 = read('src/components/reports/data-table/DataTablePagination.tsx');
  assert.match(pg2, /meta\?\.duration && <span className="tabular-nums" data-testid="report-duration">/);
  assert.match(pg2, /data-testid="report-time-zone"/);
  assert.match(pg2, /meta\?\.cold/);
  // states kept in the footer: exact/approximate total, counting, count failed (+ retry), more records
  for (const k of ['totalExact', 'totalApprox', 'pagination.counting', 'pagination.updating', 'pagination.countFailed', 'moreRecords']) assert.ok(pg2.includes(k), k);
  assert.ok(pg2.indexOf('meta?.duration') < pg2.indexOf("'reportsUi.pagination.showing'"), 'duration sits right after the total');
  assert.match(read('src/components/reports/data-table/ReportDataTable.tsx'), /meta=\{footerMeta\}/);
});

test('U1: footer stays one line at 1280 px: controls drop their text labels below 1600 px, right group never wraps from sm up, left group shrinks', () => {
  const f = read('src/components/reports/data-table/DataTablePagination.tsx');
  assert.match(f, /const LABEL = 'hidden \[@media\(min-width:1600px\)\]:inline'/);
  assert.ok(!f.includes('min-[1600px]'), 'the min-[...] variant generates no CSS with this project\'s object screens config');
  // per-page label, previous/next text and the "go to" label use it, and the icon/field keeps a tooltip + accessible name
  assert.ok((f.match(/className=\{LABEL\}|\$\{LABEL\}/g) || []).length >= 4);
  for (const k of ['perPage', 'goTo']) assert.match(f, new RegExp(`aria-label=\\{t\\('reportsUi\\.pagination\\.${k}'\\)\\}`));
  assert.match(f, /sm:shrink-0 sm:flex-nowrap/);
  assert.match(f, /min-w-0 items-center gap-3 sm:flex-1/);
  assert.match(f, /\[&>span\]:whitespace-nowrap/);
});

test('source chip has three widths: full >=1600, short >=1400, icon + numbers below (footer one line at 1280 with the side menu open)', () => {
  const c = read('src/components/reports/ReportSourceChip.tsx');
  assert.match(c, /const SHORT = 'hidden \[@media\(min-width:1400px\)\]:inline \[@media\(min-width:1600px\)\]:hidden'/);
  assert.match(c, /const SHORT_ONLY = '\[@media\(min-width:1400px\)\]:hidden'/);
  assert.match(c, /aria-label=\{full\}/);
  assert.match(c, /title=\{full\}/);
});

test('U6: the open report is kept in the URL (?report=) and reopened by a reload, together with ?fsql=1', () => {
  const pg = read('src/app/reports/page.tsx');
  const fs2 = read('src/components/reports/fullSql.ts');
  assert.match(fs2, /REPORT_URL_KEY = 'report'/);
  assert.match(fs2, /export function writeReportUrl/);
  assert.match(fs2, /replaceState/);
  assert.match(pg, /writeReportUrl\(state\)/);
  assert.match(pg, /range: guardiumTimePreset/);
  assert.match(fs2, /RANGE_URL_KEY = 'rr'/);
  assert.match(fs2, /searchParams\.set\('rf'/);
  assert.match(fs2, /searchParams\.set\('merge', '1'\)/);
  assert.doesNotMatch(pg, /\['open', 'from', 'to', 'toex', 'rp', 'rv', 'merge'/, 'merge / rp / rv survive the deep-link cleanup');
  // restore: once, after the catalogue loaded, not while a deep link (?open=) or another tab is in charge; unknown name is dropped
  assert.match(pg, /reportRestored/);
  assert.match(pg, /want\.name \|\| want\.open \|\| openReportName/);
  assert.match(pg, /want\.tab !== 'catalog'/);
  assert.match(pg, /writeReportUrl\(null\); return/);
  // the count of the full-SQL view is the server's: rows and count carry the same payload (same filter), the toggle is a parameter, not a client filter
  assert.match(pg, /activeCountPayloadRef\.current = payload/);
  assert.match(pg, /void loadReportTotal\(countKey, payload\)/);
  assert.match(pg, /paramsObj\.sql_query = NOT_EMPTY_DEFAULT/);
});

test('dictionaries: footer keys in TR and EN, strip-only keys removed', () => {
  for (const l of ['tr', 'en']) {
    assert.match(read(`src/i18n/dictionaries/reportsUi.${l}.ts`), /zoneTitle:/);
    const rp = read(`src/i18n/dictionaries/reportsPage.${l}.ts`);
    assert.match(rp, /duration:/); assert.match(rp, /cold:/);
    assert.doesNotMatch(rp.slice(rp.indexOf('kpi: {'), rp.indexOf('kpi: {') + 200), /lastRun|total:/);
  }
});
console.log(`\n${passed} passed`);
