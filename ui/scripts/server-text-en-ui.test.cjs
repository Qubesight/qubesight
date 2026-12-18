// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// 2.0.140 small fixes F8 (lab full pass): English screens showed Turkish server text. The server now derives "*_en" next to the stored Turkish text
// (backup run error and verification problem, the log copy error, the noise decision note); the screens must pick it in English.
const test = require('node:test'); const assert = require('node:assert'); const fs = require('node:fs'); const path = require('node:path'); const vm = require('node:vm');
const ts = require('typescript');
const root = path.join(__dirname, '..');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');

function fnSource(file, name) {
  const s = read(file);
  const i = s.indexOf(`function ${name}(`);
  assert.ok(i >= 0, `${name} missing in ${file}`);
  let depth = 0, j = s.indexOf('{', s.indexOf(')', i));
  for (let k = j; k < s.length; k++) { if (s[k] === '{') depth++; else if (s[k] === '}' && --depth === 0) { j = k; break; } }
  // include the signature line(s) up to the opening brace of the body
  return s.slice(i, j + 1);
}
function loadFn(file, name) {
  const code = `${fnSource(file, name).replace(/^function/, 'function')}\nmodule.exports = ${name};`;
  const out = ts.transpileModule(code, { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 } }).outputText;
  const m = { exports: {} };
  vm.runInNewContext(out, { module: m, exports: m.exports }, { filename: name });
  return m.exports;
}
const plain = (v) => JSON.parse(JSON.stringify(v));

test('backup tab: run error, log copy error, run dialog and toast pick the English text in English', () => {
  const s = read('src/components/assurance/continuity/BackupTab.tsx');
  assert.ok(s.includes("{locale === 'en' && v.error_en ? v.error_en : v.error}"), 'log copy card');
  assert.ok(s.includes("{locale === 'en' && v.last.error_en ? v.last.error_en : v.last.error}"), 'last run card');
  assert.ok(s.includes("<ErrorBox error={locale === 'en' && sel.error_en ? sel.error_en : sel.error} />"), 'run dialog');
  assert.ok(s.includes("(locale === 'en' && r.json?.error_en) || r.json?.error"), 'toast after "Back up now"');
  const types = read('src/components/assurance/continuity/types.ts');
  assert.ok(/error_en\?: string;[\s\S]{0,40}file_name/.test(types), 'BackupRun.error_en');
  assert.ok(/pending: number;\s*error\?: string;[\s\S]{0,160}error_en\?: string;/.test(types), 'BackupOffsiteLogs.error_en');
});

test('verification summary: in English the "problem" and "method" texts are replaced by their English twins; Turkish is untouched', () => {
  const f = loadFn('src/components/assurance/continuity/BackupTab.tsx', 'verifySummaryText');
  const sum = { ok: false, problem: 'kaynak tablo sayılamadı', problem_en: 'the source table could not be counted', method: 'tam geri yükleme', method_en: 'full restore', rows: 3 };
  assert.deepStrictEqual(plain(f(sum, 'en')), { ok: false, problem: 'the source table could not be counted', method: 'full restore', rows: 3 });
  assert.deepStrictEqual(plain(f(sum, 'tr')), { ok: false, problem: 'kaynak tablo sayılamadı', method: 'tam geri yükleme', rows: 3 });
  // no twin: the original stays; a stray "_en" key without its base is kept
  assert.deepStrictEqual(plain(f({ problem: 'x' }, 'en')), { problem: 'x' });
  assert.deepStrictEqual(plain(f({ note_en: 'only' }, 'en')), { note_en: 'only' });
});

test('noise history: the decision note is chosen by language', () => {
  assert.ok(read('src/components/guardium/NoiseView.tsx').includes("(locale === 'en' && p.decision_note_en) || p.decision_note || ''"));
  assert.ok(read('src/components/guardium/noise/types.ts').includes('decision_note_en?: string;'));
});

test('update history: the product\'s own actors are named in the UI language, typed names are shown as they are', () => {
  const f = loadFn('src/components/settings/patchTypes.ts', 'operatorLabel');
  const dict = { en: { 'patch.history.actor.autoUpdate': 'Automatic update', 'patch.history.actor.cli': 'Command line', 'patch.history.actor.unknown': 'Unknown' } };
  const t = (k) => dict.en[k];
  assert.strictEqual(f('auto-update', t), 'Automatic update');
  assert.strictEqual(f('cli', t), 'Command line');
  assert.strictEqual(f('unknown', t), 'Unknown');
  assert.strictEqual(f('claude (sunucu üzerinden)', t), 'claude (sunucu üzerinden)'); // a name somebody typed is data, not a product text
  assert.strictEqual(f('', t), '—');
  const v = read('src/components/settings/PatchManagementView.tsx');
  assert.ok(v.includes('operatorLabel(h.operator, t)') && v.includes('operatorLabel(run.operator, t)'), 'history table and run detail');
  for (const lang of ['tr', 'en']) assert.ok(/actor: \{ autoUpdate: '[^']+', cli: '[^']+', unknown: '[^']+' \}/.test(read(`src/i18n/dictionaries/patch.${lang}.ts`)), `${lang} dictionary`);
});
