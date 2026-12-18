// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Reports + Dashboards:
 *  1. Assistant / create in natural language -> "Open in report": the report is saved to My reports as a new report named from the question.
 *  2. The report list is pinned by default (does not collapse when a report is selected); can be unpinned with the pin.
 *  3. "Add filter" is at the start of the filter row; the editor opens when a field is selected; numeric fields have at least (>=) / less than (<).
 *  4. Clicking a chart with the mouse does not move focus to the chart (keyboard mode + focus ring of the Recharts accessibility layer).
 * Source contract + the pure logic of src/lib/reportAutoName.ts (via Node's type stripping; that part is skipped if unsupported).
 * Usage: node scripts/reports-2100.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { pathToFileURL } = require('node:url');

const root = path.resolve(__dirname, '..');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');
const emit = process.emitWarning;
process.emitWarning = (w, ...rest) => (String(w).includes('Module type of file') || String(w).includes('stripping') ? undefined : emit.call(process, w, ...rest));

let passed = 0;
async function test(name, fn) {
  try { await fn(); passed++; console.log(`PASS ${name}`); } catch (e) { console.log(`FAIL ${name}\n  ${e && e.message}`); process.exitCode = 1; }
}

(async () => {
  const page = read('src/app/reports/page.tsx');

  await test('1. assistant link asks for a new saved report named after the question', () => {
    const lib = read('src/lib/aiChat.ts');
    assert.match(lib, /export function chatReportHref\(r: ChatReportLink, question\?: string\)/);
    assert.match(lib, /p\.set\('new', '1'\)/);
    assert.match(lib, /p\.set\('nt', hint\)/);
    const chat = read('src/components/assistant/AiChat.tsx');
    assert.match(chat, /openReport\(r, askedBefore\(\)\)/, 'answer report button passes the question');
    assert.match(chat, /openReport\(s\.report!, askedBefore\(\)\)/, 'tool step report link passes the question');
    const ask = read('src/components/reports/AssistantAsk.tsx');
    assert.match(ask, /onOpenReport\(res\.report!, \(res\.query \|\| text\)\.trim\(\)\)/);
    assert.match(page, /const create = sp\.get\('new'\) === '1' \? \(sp\.get\('nt'\) \|\| ''\) : undefined;/);
    assert.match(page, /'win', 'new', 'nt'\]\) rest\.delete\(k\)/, 'new/nt removed from the address after opening');
    assert.match(page, /create: question \|\| ''/, 'semantic dialog creates instead of opening a draft');
    assert.doesNotMatch(page, /group_by: r\.group_by, draft: true/, 'semantic dialog must not open a draft any more');
    assert.match(page, /if \(ov\?\.create !== undefined && canEditTemplates\) setPendingAutoCreate/);
    assert.match(page, /category: undefined \}/, 'saved copy must not inherit the template category (lands in My reports)');
    assert.match(page, /data-testid="report-auto-created"/);
    assert.match(page, /persistViewAsReport\(next, selectedGuardiumReport\?\.description \|\| '', cur\)/, 'rename replaces the old definition');
  });

  await test('2. report list is pinned by default (stored "0" unpins); in the report view it starts as a rail (v3, stored "0" opens it)', () => {
    assert.match(page, /const LIST_PINNED_KEY = 'qs_reports_list_pinned_v2';/);
    assert.match(page, /const LIST_COLLAPSED_KEY = 'qs_reports_list_collapsed_v3';/);
    assert.match(page, /setListCollapsed\(window\.localStorage\.getItem\(LIST_COLLAPSED_KEY\) !== '0'\);/);
    assert.match(page, /const \[listPinned, setListPinned\] = useState\(true\);/);
    assert.match(page, /setListPinned\(window\.localStorage\.getItem\(LIST_PINNED_KEY\) !== '0'\);/);
  });

  await test('3. "Filtre ekle" opens first in the filter row, the editor opens after picking, numeric operators exist', () => {
    const row = page.indexOf('<AddFilterMenu');
    const quick = page.indexOf('<QuickFilterMenu'); // quick filter chip cloud became a single menu
    assert.ok(row > 0 && quick > row, 'Filtre ekle must come before the quick filters');
    assert.equal((page.match(/<AddFilterMenu/g) || []).length, 1, 'one Filtre ekle button (not also in the command bar)');
    assert.match(page, /if \(!target\.isConnected\) return;/, 'outside-click must ignore the option the click just removed');
    assert.match(page, /type FilterOp = [^;]*'gte' \| 'lt'( \| 'notempty')?;/);
    assert.match(page, /case 'gte': return `range:\$\{operand\.trim\(\)\}\.\.`;/);
    assert.match(page, /case 'lt': return `range:\.\.\$\{operand\.trim\(\)\}`;/);
    assert.match(page, /NUMERIC_FILTER_KEYS = new Set\(\['response_time'/);
    for (const lang of ['tr', 'en']) {
      const d = read(`src/i18n/dictionaries/reportsPage.${lang}.ts`);
      for (const k of ['gte:', 'lt:', 'numberPlaceholder:', 'hintNumeric:', 'autoName: {']) assert.ok(d.includes(k), `${lang}: ${k}`);
    }
  });

  await test('4. chart clicks do not move focus into the chart; keyboard focus ring stays', () => {
    const css = read('src/app/globals.css');
    assert.match(css, /\.recharts-wrapper :focus:not\(:focus-visible\)/);
    assert.match(css, /\.recharts-surface:focus-visible \{/);
    const guard = read('src/components/shell/ChartMouseFocusGuard.tsx');
    assert.match(guard, /closest\('\.recharts-wrapper'\)/);
    assert.match(guard, /e\.preventDefault\(\)/);
    assert.match(guard, /addEventListener\('mousedown', onDown, true\)/);
    assert.match(read('src/app/layout.tsx'), /<ChartMouseFocusGuard \/>/);
  });

  let lib = null;
  try {
    lib = await import(pathToFileURL(path.join(root, 'src/lib/reportAutoName.ts')).href);
  } catch (e) {
    console.log(`SKIP reportAutoName logic: this Node cannot load .ts directly (${e.code || e.message})`);
  }
  if (lib) {
    const { autoReportName, relativePresetFor } = lib;
    await test('auto name: question cleaned, capitalised, unique, length-capped, fallback', () => {
      assert.equal(autoReportName('  son 7 günde   DELETE yapanlar? ', new Set(), 'F'), 'Son 7 günde DELETE yapanlar');
      assert.equal(autoReportName('ilk soru', new Set(['ilk soru']), 'F'), 'İlk soru');
      assert.equal(autoReportName('İlk soru', new Set(['i̇lk soru'.normalize(), 'İlk soru'.toLowerCase()]), 'F'), 'İlk soru (2)');
      assert.equal(autoReportName('', new Set(), 'Asistan raporu – SQL'), 'Asistan raporu – SQL');
      const long = autoReportName('a'.repeat(10) + ' ' + 'kelime '.repeat(20), new Set(), 'F');
      assert.ok(long.length <= 61 && long.endsWith('…'), long);
    });
    await test('relative preset: 7-day window ending now → 7d; old or odd windows stay custom', () => {
      const now = Date.parse('2026-11-16T15:00:00Z');
      const iso = (ms) => new Date(ms).toISOString();
      assert.equal(relativePresetFor(iso(now - 7 * 86400e3), iso(now - 1000), now), '7d');
      assert.equal(relativePresetFor(iso(now - 86400e3), iso(now), now), '24h');
      assert.equal(relativePresetFor(iso(now - 365 * 86400e3), iso(now), now), '1y');
      assert.equal(relativePresetFor(iso(now - 5 * 86400e3), iso(now), now), null);
      assert.equal(relativePresetFor(iso(now - 8 * 86400e3), iso(now - 86400e3), now), null, 'window not ending now');
      assert.equal(relativePresetFor('x', iso(now), now), null);
    });
  }
  console.log(`${passed} passed`);
})();
