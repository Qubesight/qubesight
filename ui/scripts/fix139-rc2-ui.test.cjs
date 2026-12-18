// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* 2.0.139 rc2 lab round: source contracts for the smaller items (each class also has its own test where one exists).
 * - N9: the sign-in placeholder is not an account name;
 * - N11: a sentence never gets a raw language code/name as {lang} (always a dictionary text);
 * - N12/N13: TR/EN dictionaries name roles by label (no "(admin)", "access_manager") and the TR word for self-audit is used;
 * - N15: the drill dialog names the missing scope next to the disabled Save;
 * - #20: dates on the named screens go through the shared shape (fmtDay / fmtWallClock / formatShape), never a sliced ISO string.
 * Usage: node scripts/fix139-rc2-ui.test.cjs */
'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const root = path.resolve(__dirname, '..');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');
const dictDir = path.join(root, 'src/i18n/dictionaries');
const dicts = (lc) => fs.readdirSync(dictDir).filter((f) => f.endsWith(`.${lc}.ts`)).map((f) => [f, fs.readFileSync(path.join(dictDir, f), 'utf8')]);
let passed = 0;
let failed = 0;
function test(name, fn) {
  try { fn(); passed++; console.log('ok -', name); } catch (e) { failed++; console.log('FAIL -', name, '\n     ', String(e.message).split('\n').join('\n      ')); }
}
function srcFiles(dir = path.join(root, 'src')) {
  const out = [];
  for (const e of fs.readdirSync(dir, { withFileTypes: true })) {
    const p = path.join(dir, e.name);
    if (e.isDirectory()) out.push(...srcFiles(p));
    else if (/\.tsx?$/.test(e.name)) out.push(p);
  }
  return out;
}

test('N9: sign-in placeholder reads Username / Kullanıcı adı', () => {
  assert.match(read('src/i18n/dictionaries/login.en.ts'), /usernamePlaceholder: 'Username',/);
  assert.match(read('src/i18n/dictionaries/login.tr.ts'), /usernamePlaceholder: 'Kullanıcı adı',/);
});

test('N11: {lang} in a sentence is always a translated language name', () => {
  const bad = [];
  for (const f of srcFiles()) {
    const s = fs.readFileSync(f, 'utf8');
    for (const m of s.matchAll(/\bt\(\s*'[\w.]+',\s*\{[^}]*\blang:\s*([^,}]+)/g)) {
      const v = m[1].trim();
      // A name is fine when the same file assigns it from a dictionary text (const langName = t(...)).
      if (!/^t\(/.test(v) && !(/^\w+$/.test(v) && new RegExp(`const ${v} = t\\(`).test(s))) bad.push(`${path.relative(root, f)}: lang: ${v}`);
    }
  }
  assert.deepEqual(bad, []);
  assert.match(read('src/components/assurance/audit/ComplianceTab.tsx'), /compliance\.langNote', \{ lang: t\(doc\.params\.lang === 'en' \? 'compliance\.setup\.lang\.en' : 'compliance\.setup\.lang\.tr'\) \}/);
});

test('N12/N13: dictionaries use role labels and Turkish for self-audit', () => {
  const bad = [];
  for (const lc of ['tr', 'en']) {
    for (const [f, s] of dicts(lc)) {
      s.split('\n').forEach((l, i) => {
        if (/^\s*\/\//.test(l)) return;
        const m = /:\s*(['"`])(.*)\1,?\s*$/.exec(l);
        if (!m) return;
        if (/\((admin|auditor|analyst|dba|access_manager)\)|(^|[\s(,])access_manager([\s),.;:]|$)/.test(m[2])) bad.push(`${f}:${i + 1} role code`);
        if (lc === 'tr' && /self-audit/i.test(m[2])) bad.push(`${f}:${i + 1} self-audit`);
      });
    }
  }
  assert.deepEqual(bad, []);
});

test('N15: the drill dialog names the missing scope next to Save', () => {
  const src = read('src/components/assurance/continuity/DrillsTab.tsx');
  assert.match(src, /\{problems\.scope && <span role="status" className="self-center text-xs text-muted" data-testid="drill-save-why">\{t\('assurance\.continuity\.drillScopeMissing'\)\}<\/span>\}<Btn onClick=\{\(\) => setOpen\(false\)\}>/);
  assert.match(read('src/i18n/dictionaries/assurance.en.ts'), /drillScopeMissing: 'Enter the scope to save the drill\.'/);
});

test('#20: named screens format dates through the shared shape', () => {
  assert.match(read('src/components/assistant/BriefingModal.tsx'), /fmtDay\(b\.date\)/);
  const modal = read('src/components/assistant/BriefingModal.tsx');
  assert.match(modal, /t\('briefing\.subtitle', \{ date: fmtDay\(b\.date\) \}\)/);
  assert.match(modal, /<option key=\{d\} value=\{d\}>\{fmtDay\(d\)\}<\/option>/);
  const ai = read('src/components/reports/AIReportBuilder.tsx');
  assert.ok(!ai.includes("'sv-SE'"), 'Create with AI window: no sv-SE machine shape on screen');
  assert.match(ai, /return formatShape\(iso, \{\}, undefined, zone \|\| 'UTC'\);/);
  const comp = read('src/components/assurance/audit/ComplianceTab.tsx');
  assert.match(comp, /fmtDay\(periodFirstDay\(shown\.params\)\)\} – \$\{fmtDay\(periodLastDay\(shown\.params\)\)\}/);
  assert.match(comp, /from: fmtDay\(periodFirstDay\(doc\.params\)\), to: fmtDay\(periodLastDay\(doc\.params\)\)/);
  assert.match(read('src/components/assurance/audit/compliance/History.tsx'), /\{fmtDay\(periodFirstDay\(r\.params\)\)\} – \{fmtDay\(periodLastDay\(r\.params\)\)\}/);
  assert.match(read('src/components/tickets/TicketsPage.tsx'), /from: fmtDay\(periodFirstDay\(\{ from: win\.from, to: win\.to \}\)\)/);
  assert.match(read('src/components/assurance/alerts/AlertsTab.tsx'), /from: fmtDay\(periodFirstDay\(\{ from: fromReport\.raisedFrom/);
  assert.match(read('src/app/reports/page.tsx'), /\{fmtWallClock\(guardiumFromDate\)\} – \{fmtWallClock\(guardiumToDate\)\}/);
  assert.match(read('src/components/guardium/NoiseView.tsx'), /\{fmtWallClock\(r\.sql_timestamp\)\}/);
});

test('#20: no sliced ISO date rendered as text in JSX', () => {
  const bad = [];
  for (const f of srcFiles()) {
    fs.readFileSync(f, 'utf8').split('\n').forEach((l, i) => {
      // {x.slice(0, 10)} / {x.replace('T', ' ').slice(0, 16)} directly as a JSX child or a t() date parameter
      if (/>\s*\{[\w.?]+(?:\.replace\('T', ' '\))?\.slice\(0, 1[06]\)\}|\bt\('[\w.]+', \{[^}]*\b(?:from|to|date|day|at): [\w.?]+\.slice\(0, 1[06]\)/.test(l)) bad.push(`${path.relative(root, f)}:${i + 1}`);
    });
  }
  assert.deepEqual(bad, []);
});

console.log(`\n${passed} passed, ${failed} failed`);
if (failed) process.exit(1);
