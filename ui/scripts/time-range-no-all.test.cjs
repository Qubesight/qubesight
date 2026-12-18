// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Activity Summary, Dashboards and Reports have no "All" (all time) window. The largest preset is
 * "Last 1 year"; older data is requested only with a "Custom" start-end. The list-expansion "All" links (first N -> all) are not the subject of this test.
 * Source contract + the pure logic of src/lib/reportPreset.ts (using Node's type stripping; skipped if unsupported).
 * Usage: node scripts/time-range-no-all.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { pathToFileURL } = require('node:url');

const root = path.resolve(__dirname, '..');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');
const emit = process.emitWarning;
process.emitWarning = (w, ...rest) => (String(w).includes('Module type of file') ? undefined : emit.call(process, w, ...rest));

let passed = 0;
async function test(name, fn) {
  try { await fn(); passed++; console.log(`PASS ${name}`); } catch (e) { console.log(`FAIL ${name}\n  ${e && e.message}`); process.exitCode = 1; }
}

(async () => {
  await test('the shared time-range vocabulary has no all-time key', () => {
    const src = read('src/components/shell/TimeRangePicker.tsx');
    const m = src.match(/export type TimeRangeKey = ([^;]+);/);
    assert.ok(m, 'TimeRangeKey type not found');
    assert.doesNotMatch(m[1], /'all'/);
    assert.match(m[1], /'1y'/);
    for (const f of ['src/i18n/dictionaries/core.tr.ts', 'src/i18n/dictionaries/core.en.ts']) {
      const block = read(f).match(/timeRange: \{([\s\S]*?)\n {2}\},/);
      assert.ok(block, `${f}: timeRange block`);
      assert.doesNotMatch(block[1], /\n\s+all:/, `${f}: timeRange.all must be gone`);
      assert.match(block[1], /'1y':/);
    }
  });

  await test('Aktivite Özeti offers 24h / 7d / 30d / 1y and never asks the server for all time', () => {
    const src = read('src/components/dashboards/ActivitySummary.tsx');
    const ranges = src.match(/const HOME_RANGES[^=]*= (\[[^;]+\]);/);
    assert.ok(ranges, 'HOME_RANGES');
    assert.doesNotMatch(ranges[1], /'all'/, 'HOME_RANGES has all');
    assert.match(ranges[1], /\['1y', '1y'\]/);
    assert.doesNotMatch(src, /9999/, 'page.tsx still sends hours=9999');
    const modal = read('src/components/DimensionDetailModal.tsx');
    assert.doesNotMatch(modal, /hoursParam[^\n]*(9999|'all')/, 'dimension modal still asks for all time');
    assert.doesNotMatch(modal, /timeRange: [^\n]*'all'/, 'dimension modal type still has all');
  });

  await test('Panolar (all tabs incl. Mindmap share useDashRange) have 1y instead of all', () => {
    const src = read('src/components/dashboards/shared.tsx');
    const wins = src.match(/const DASH_WINDOWS[^=]*= (\[[^;]+\]);/);
    assert.ok(wins, 'DASH_WINDOWS');
    assert.doesNotMatch(wins[1], /'all'|\['0'/);
    assert.match(wins[1], /\['8760', '1y'\]/);
    assert.doesNotMatch(read('src/components/dashboards/InventoryActions.tsx'), /isAllTime|win', 'all'/, 'dashboard → report link still opens all time');
  });

  await test('Raporlar: picker, builder default range and empty-result shortcut have no all-time option', () => {
    const page = read('src/app/reports/page.tsx');
    const ranges = page.match(/const REPORT_RANGES[^=]*= \((\[[^\]]+\])/);
    assert.ok(ranges, 'REPORT_RANGES');
    assert.doesNotMatch(ranges[1], /'all'/);
    assert.match(ranges[1], /'1y'/);
    assert.doesNotMatch(page, /'2020-01-01T00:00'/, 'no hidden all-time start');
    const builder = read('src/components/reports/InlineCreateReport.tsx');
    assert.doesNotMatch(builder, /'1y', 'all'/, 'report builder still offers all');
    const table = read('src/components/reports/data-table/ReportDataTable.tsx');
    assert.doesNotMatch(table, /'all'/, 'report table still offers all');
    assert.match(table, /onApplyTimePreset\('1y'\)/);
    for (const f of ['src/i18n/dictionaries/reportsUi.tr.ts', 'src/i18n/dictionaries/reportsUi.en.ts']) {
      const s = read(f);
      assert.doesNotMatch(s, /queryAllTime|'all':/, `${f}: all-time labels remain`);
      assert.match(s, /queryLast1y:/);
    }
  });

  await test('Güvence Merkezi → Gruplar history and Guardium SNMP monitor: 1y is the largest preset, no all', () => {
    const groups = read('src/components/assurance/groups/GroupsView.tsx');
    const hr = groups.match(/const HISTORY_RANGES[^=]*= (\{[^}]+\});/);
    assert.ok(hr, 'HISTORY_RANGES');
    assert.match(hr[1], /'1y': 24 \* 365/, 'groups history needs a 1y preset');
    assert.doesNotMatch(groups, /Object\.keys\(HISTORY_RANGES\), 'all'/, 'groups picker still offers all');
    for (const f of ['src/i18n/dictionaries/assurance.tr.ts', 'src/i18n/dictionaries/assurance.en.ts']) {
      const line = read(f).match(/range: \{ '24h':[^\n]+/);
      assert.ok(line && !/\ball:/.test(line[0]) && /'1y':/.test(line[0]), `${f}: groups range labels`);
    }
    const snmp = read('src/components/health/GuardiumSNMPMonitor.tsx');
    assert.match(snmp, /type TimeRange = '24h' \| '7d' \| '30d' \| '90d' \| '1y' \| 'custom';/, 'snmp ranges must end at 1y');
    assert.doesNotMatch(snmp, /'all'/, 'snmp monitor still uses all');
    for (const f of ['src/i18n/dictionaries/healthC.tr.ts', 'src/i18n/dictionaries/healthC.en.ts']) {
      const h = read(f);
      assert.doesNotMatch(h, /rangeAll:/, `${f}: rangeAll remains`);
      assert.match(h, /range1y:/);
    }
  });

  await test('Raporlar custom-range popup survives an outside click; X cancels, Uygula applies, Esc keeps the draft', () => {
    const page = read('src/app/reports/page.tsx');
    // The outside-click handler does not close the date window.
    const outside = page.match(/const handleClickOutside = \(e: MouseEvent\) => \{([\s\S]*?)\n {4}\};/);
    assert.ok(outside, 'handleClickOutside');
    assert.doesNotMatch(outside[1], /setShowCustomDatePopover\(false\)/, 'outside click still closes the custom-range popup');
    // Inputs are bound to the draft; X discards the draft; Apply applies the draft and runs; Esc closes but does not delete the draft.
    assert.match(page, /value=\{customDraft\.from\}/, 'from input must edit the draft');
    assert.match(page, /value=\{customDraft\.to\}/, 'to input must edit the draft');
    assert.match(page, /data-testid="reports-custom-range-close"[^\n]*setShowCustomDatePopover\(false\); setCustomDraft\(null\);/);
    assert.match(page, /data-testid="reports-custom-apply"[\s\S]{0,200}const \{ from, to \} = customDraft;[\s\S]{0,300}executeGuardiumReport\(1, selectedGuardiumReport, guardiumExtraParams, from, to/);
    const pop = page.slice(page.indexOf('if (!showCustomDatePopover) return;'));
    const esc = pop.match(/if \(e\.key === 'Escape'\) \{([^}]*)\}/);
    assert.ok(esc && /setShowCustomDatePopover\(false\)/.test(esc[1]) && !/setCustomDraft/.test(esc[1]), 'Esc must close without dropping the draft');
    assert.match(page, /setCustomDraft\(\(d\) => d \?\? \{ from, to \}\)/, 'reopening keeps an unapplied draft');
  });

  let lib;
  try {
    lib = await import(pathToFileURL(path.join(root, 'src/lib/reportPreset.ts')).href);
  } catch (e) {
    console.log(`SKIP reportPreset logic: this Node cannot load .ts directly (${e.code || e.message})`);
  }
  if (lib) {
    await test('a saved template or old link with "all" opens as last 1 year', () => {
      const { normalizeReportPreset } = lib;
      assert.equal(normalizeReportPreset('all'), '1y');
      for (const k of ['1h', '24h', '7d', '30d', '1y']) assert.equal(normalizeReportPreset(k), k);
      assert.equal(normalizeReportPreset('custom'), null);
      assert.equal(normalizeReportPreset(undefined), null);
      assert.equal(normalizeReportPreset('bogus'), null);
    });
  }
  console.log(`SUMMARY PASS=${passed} FAIL=${process.exitCode ? 'some' : 0}`);
})();
