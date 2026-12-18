// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Dashboards > Activity summary: the Custom range has no age and no length limit (2.0.141). Presets stay 24h / 7d / 30d / 1y (no all-time preset).
 * Source contract of ActivitySummary / ActivityFeed / DimensionDetailModal + the pure logic of src/lib/zonedInput.ts (Node type stripping; skipped if unsupported).
 * Usage: node scripts/dash-custom-range-no-limit.test.cjs */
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
  const summary = read('src/components/dashboards/ActivitySummary.tsx');
  const feed = read('src/components/dashboards/ActivityFeed.tsx');

  await test('the start input has no one-year min and the apply step has no one-year check', () => {
    assert.doesNotMatch(summary, /HOME_MAX_HOURS/, 'ActivitySummary must not use the one-year constant');
    assert.doesNotMatch(summary, /customErrYear/);
    const start = summary.match(/data-testid="home-custom-from"/);
    assert.ok(start, 'start input');
    const block = summary.slice(summary.lastIndexOf('<input', start.index), start.index);
    assert.match(block, /min=\{RANGE_FLOOR_INPUT\}/, 'min is the 1970 floor');
  });

  await test('hoursSince is not capped; relative windows stay capped at one year', () => {
    const f = feed.match(/export const hoursSince = [^\n]+/);
    assert.ok(f, 'hoursSince');
    assert.doesNotMatch(f[0], /HOME_MAX_HOURS|8760/, 'a custom range hour count must not be capped');
    assert.match(feed, /Math\.min\(h, HOME_MAX_HOURS\)/, 'relative hours query stays capped');
    assert.match(summary, /HOME_HOURS[^\n]*'1y': 8760/);
    assert.doesNotMatch(summary.match(/const HOME_RANGES[^\n]+/)[0], /'all'/, 'no all-time preset');
  });

  await test('both dictionaries: the hint keeps only the time zone, no one-year text', () => {
    for (const lang of ['tr', 'en']) {
      const d = read(`src/i18n/dictionaries/homeX.${lang}.ts`);
      const hint = d.match(/customHint: '([^']*)'/);
      assert.ok(hint && hint[1].includes('{zone}'), `${lang}: customHint keeps the zone`);
      assert.doesNotMatch(hint[1], /1 y[iı]l|1 year/, `${lang}: customHint still limits to a year`);
      assert.ok(d.includes('rangeReadFailed:'), `${lang}.rangeReadFailed`);
    }
  });

  await test('the custom range label shows the year when the range is not in the current year; the dimension modal handles a summary-only answer', () => {
    assert.match(summary, /formatShape\(ms, \{ year: customSpansYears \|\| !sameYearInZone\(ms, Date\.now\(\), timeZone\) \}/);
    assert.match(summary, /apiErrorText\(failedRead\.error\)/); // the notice shows the localized text, not the raw JSON body
    const modal = read('src/components/DimensionDetailModal.tsx');
    assert.match(modal, /related_unavailable/);
    assert.match(modal, /data-testid="dim-approx-long"/);
    assert.match(summary, /testId="home-range-error"/);
  });

  let z;
  try { z = await import(pathToFileURL(path.join(root, 'src/lib/zonedInput.ts')).href); } catch (e) {
    console.log(`SKIP zonedInput logic: this Node cannot load .ts directly (${e.code || e.message})`);
  }
  if (z) {
    await test('sameYearInZone compares the year in the display zone; the picker floor is 1970', () => {
      const tz = 'Europe/Istanbul';
      assert.equal(z.sameYearInZone(Date.UTC(2026, 5, 1), Date.UTC(2026, 11, 17), tz), true);
      assert.equal(z.sameYearInZone(Date.UTC(2024, 5, 1), Date.UTC(2026, 11, 17), tz), false);
      // 31 Dec 22:30 UTC is already 1 Jan in Istanbul (+3): the zone decides, not UTC.
      assert.equal(z.sameYearInZone(Date.UTC(2025, 11, 31, 22, 30), Date.UTC(2026, 0, 1, 12), tz), true);
      assert.equal(z.sameYearInZone(Date.UTC(2025, 11, 31, 22, 30), Date.UTC(2026, 0, 1, 12), 'UTC'), false);
      assert.equal(z.RANGE_FLOOR_INPUT, '1970-01-01T00:00');
    });
    await test('a start older than a year and longer than a year survives the picker conversion', () => {
      const from = z.fromZonedInput('2021-03-05T10:00', 'Europe/Istanbul');
      const to = z.fromZonedInput('2024-09-01T08:30', 'Europe/Istanbul');
      assert.ok(from && to && to.getTime() - from.getTime() > 3 * 365 * 86_400_000);
      assert.equal(z.toZonedInput(from, 'Europe/Istanbul'), '2021-03-05T10:00');
      assert.ok(z.dashRangeQuery('custom', '2021-03-05T10:00', '2024-09-01T08:30', 'Europe/Istanbul').includes('from=2021-03-05T07%3A00'));
    });
  }
  console.log(`SUMMARY PASS=${passed} FAIL=${process.exitCode ? 'some' : 0}`);
})();
