// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Immutable archive summary: the days read from the archive because they are unproven against the table are listed with their reason (2.0.140 lab6, F3).
 * Browserless contract test: the panel reads summary.unproven_days, shows day / reason / checked-at, the reason follows the language (reason_en), the list sits in
 * its own scroll area (no page scroll), the explanation is an (i) hint, and both dictionaries carry every key.
 * Usage: node scripts/cold-unproven-days.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const ts = require('typescript');

const root = path.resolve(__dirname, '..');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');
let passed = 0;
function test(name, fn) { fn(); passed++; console.log('ok -', name); }

const panel = read('src/components/assurance/archive/ArchiveSummaryPanel.tsx');
const types = read('src/components/assurance/archive/types.ts');
function loadDict(file) {
  const out = ts.transpileModule(read(file), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019, esModuleInterop: true } }).outputText;
  const m = { exports: {} };
  new Function('module', 'exports', 'require', out)(m, m.exports, require);
  return m.exports.default;
}
const get = (o, key) => key.split('.').reduce((n, p) => (n && typeof n === 'object' ? n[p] : undefined), o);
const en = loadDict('src/i18n/dictionaries/assurance.en.ts');
const tr = loadDict('src/i18n/dictionaries/assurance.tr.ts');

test('the API field unproven_days is typed with day, reason, reason_en, verified_at', () => {
  const t = types.slice(types.indexOf('export interface ColdUnprovenDay'), types.indexOf('export interface ColdArchiveSummary'));
  for (const f of ['day: string', 'reason: string', 'reason_en?: string', 'verified_at?: string']) assert.ok(t.includes(f), f);
  assert.ok(types.includes('unproven_days?: ColdUnprovenDay[]'));
});

test('the panel lists the unproven days: day, reason in the active language, checked-at; hidden when there are none', () => {
  assert.ok(panel.includes('s.unproven_days'), 'reads the API data');
  assert.match(panel, /unproven\.length > 0 && \(/, 'shown only when there are days');
  assert.ok(panel.includes('data-testid="coldtier-unproven"'));
  assert.ok(panel.includes('tr(u.reason, u.reason_en)'), 'reason follows the language');
  assert.ok(panel.includes("t('assurance.coldtier.summary.colChecked')") && panel.includes('isZeroTime(u.verified_at)'));
});

test('one-click / no page scroll: the list has its own scroll area; the explanation is an (i) hint, not a text wall', () => {
  assert.match(panel, /max-h-44 overflow-y-auto/);
  assert.match(panel, /unprovenTitle[\s\S]{0,160}<InfoHint text=\{t\('assurance\.coldtier\.summary\.unprovenHint'\)\}/);
});

test('both dictionaries carry the keys; the English text has no Turkish letters; no text wall (hint under 320 characters)', () => {
  for (const k of ['unprovenTitle', 'unprovenHint', 'colChecked']) {
    const key = `assurance.coldtier.summary.${k}`;
    const a = get(tr, key) ?? get(tr, `coldtier.summary.${k}`);
    const b = get(en, key) ?? get(en, `coldtier.summary.${k}`);
    const ta = a || get(tr.assurance, `coldtier.summary.${k}`);
    const tb = b || get(en.assurance, `coldtier.summary.${k}`);
    assert.ok(ta && tb, k);
    assert.ok(!/[ığüşöçİĞÜŞÖÇ]/.test(tb), `${k}: Turkish letters in English text`);
    assert.ok(tb.length < 320 && ta.length < 320, `${k}: too long for a hint`);
  }
  assert.ok(/\{n\}/.test(get(tr.assurance, 'coldtier.summary.unprovenTitle') ?? '') && /\{n\}/.test(get(en.assurance, 'coldtier.summary.unprovenTitle') ?? ''));
});

test('F-26-3: the panel shows the true count when the API list is capped ("N of M shown"), in both languages', () => {
  assert.ok(types.includes('unproven_total'), 'the API count is typed');
  assert.ok(panel.includes('s.unproven_total ?? unproven.length'), 'the true count comes from the API, the list length is only the fallback');
  assert.ok(panel.includes("t('assurance.coldtier.summary.unprovenTitleCapped', { shown: fmtNum(unproven.length), n: fmtNum(unprovenTotal) })"), 'capped title');
  assert.ok(panel.includes("t('assurance.coldtier.summary.unprovenTitle', { n: fmtNum(unprovenTotal) })"), 'plain title uses the true count too');
  const a = get(tr.assurance, 'coldtier.summary.unprovenTitleCapped') ?? '';
  const b = get(en.assurance, 'coldtier.summary.unprovenTitleCapped') ?? '';
  assert.ok(/\{shown\}/.test(a) && /\{n\}/.test(a) && /\{shown\}/.test(b) && /\{n\}/.test(b), 'both texts carry {shown} and {n}');
  assert.ok(!/[ığüşöçİĞÜŞÖÇ]/.test(b), 'no Turkish letters in English');
});

console.log(`${passed} tests passed`);
