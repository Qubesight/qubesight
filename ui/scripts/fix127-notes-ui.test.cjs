// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Release notes in the UI language (update card / patch report). Usage: node scripts/fix127-notes-ui.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const ts = require('typescript');
const root = path.resolve(__dirname, '..');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');
let passed = 0;
function test(name, fn) { try { fn(); passed++; console.log(`PASS ${name}`); } catch (e) { console.log(`FAIL ${name}\n  ${e && e.message}`); process.exitCode = 1; } }
function load(p) {
  const out = ts.transpileModule(read(p), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019 } }).outputText;
  const m = { exports: {} };
  new Function('module', 'exports', 'require', out)(m, m.exports, () => ({}));
  return m.exports;
}
const { releaseNotesFor } = load('src/lib/releaseNotes.ts');
const both = '# QubeSight 2.0.127 — sürüm notu\n\nTürkçe metin.\n\n## Alt başlık\n- madde\n\n---\n\n# QubeSight 2.0.127 — release notes (EN)\n\nEnglish text.\n\n## Sub\n- item\n';

test('English UI shows the English part only', () => {
  const o = releaseNotesFor(both, 'en');
  assert.ok(o.startsWith('# QubeSight 2.0.127 — release notes (EN)') && o.includes('English text.') && !o.includes('Türkçe'));
});
test('Turkish UI shows the Turkish part only', () => {
  const o = releaseNotesFor(both, 'tr');
  assert.ok(o.startsWith('# QubeSight 2.0.127 — sürüm notu') && o.includes('Türkçe metin.') && !o.includes('English text') && !o.includes('---'));
});
test('a Turkish-only text is shown in both UIs (fallback)', () => {
  const tr = '# QubeSight 2.0.126 — sürüm notu\n\n- madde\n- başka --- ayraç değil\n';
  assert.equal(releaseNotesFor(tr, 'en'), tr.trim());
  assert.equal(releaseNotesFor(tr, 'tr'), tr.trim());
});
test('an English-only text is shown in the Turkish UI (fallback)', () => {
  const en = '# QubeSight 9 — release notes (EN)\n\n- item\n';
  assert.equal(releaseNotesFor(en, 'tr'), en.trim());
});
test('a horizontal rule inside one language does not split', () => {
  const t = '# Başlık\n\nbir\n\n---\n\niki\n';
  assert.equal(releaseNotesFor(t, 'en'), t.trim());
});
test('empty and missing notes', () => {
  assert.equal(releaseNotesFor(undefined, 'en'), '');
  assert.equal(releaseNotesFor('  ', 'tr'), '');
});
test('the update card and the patch report both use the helper with the UI locale', () => {
  const a = read('src/components/settings/AutoUpdatePanel.tsx');
  assert.ok(a.includes('releaseNotesFor(av.notes, locale)') && !a.includes('{av.notes}</div>'));
  const p = read('src/components/settings/PatchManagementView.tsx');
  assert.ok(p.includes('releaseNotesFor(m.notes, locale)') && !p.includes('{m.notes}</pre>'));
});
console.log(`${passed} passed`);
