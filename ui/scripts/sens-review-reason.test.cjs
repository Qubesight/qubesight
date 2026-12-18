// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Sensitive data review: reason language. New records are bilingual (reason_tr/en); for old single-language records a localized reason is built
 * from the score parts + the model's original text on hover. Usage: node scripts/sens-review-reason.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const ts = require('typescript');
const root = path.resolve(__dirname, '..');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');
function load(rel) {
  const out = ts.transpileModule(read(rel), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019 } }).outputText;
  const m = { exports: {} };
  new Function('module', 'exports', out)(m, m.exports);
  return m.exports;
}
const { reasonFor, deterministicReason } = load('src/components/assurance/sensitive/aiReviewReason.ts');
// dictionary: sensReview.reason.* is read from the real TR/EN files
function dict(lang) {
  const src = read(`src/i18n/dictionaries/sensReview.${lang}.ts`);
  const block = src.slice(src.lastIndexOf('    reason: {'), src.lastIndexOf('    adminOnly'));
  const d = {};
  for (const m of block.matchAll(/^\s{6}(\w+): ('(?:[^'\\]|\\.)*'|"(?:[^"\\]|\\.)*"),$/gm)) d[`sensReview.reason.${m[1]}`] = eval(m[2]);
  return d;
}
const mk = (lang) => {
  const d = dict(lang);
  return (k, p) => (d[k] || k).replace(/\{(\w+)\}/g, (_, n) => String(p?.[n] ?? ''));
};
let passed = 0;
function test(name, fn) { try { fn(); passed++; console.log(`PASS ${name}`); } catch (e) { console.log(`FAIL ${name}\n  ${e && e.message}`); process.exitCode = 1; } }

const finding = { how: 'name', matched: 'iban', ratio: 0, rule: 'IBAN' };
test('1. new bilingual verdict shows the UI language', () => {
  const v = { reason: 'The column holds IBANs.', reason_tr: 'Kolon IBAN içeriyor.', reason_en: 'The column holds IBANs.' };
  assert.equal(reasonFor(mk('tr'), 'tr', v, finding).text, 'Kolon IBAN içeriyor.');
  assert.equal(reasonFor(mk('en'), 'en', v, finding).text, 'The column holds IBANs.');
});
test('2. legacy English reason in the Turkish UI: deterministic Turkish text, model text on hover marked with its language', () => {
  const v = { reason: "The column name matches 'iban' and values pass.", reason_legacy: true, reason_lang: 'en' };
  const r = reasonFor(mk('tr'), 'tr', v, finding);
  assert.match(r.text, /Sütun adı «iban» ile eşleşiyor/);
  assert.doesNotMatch(r.text, /column name/i);
  assert.match(r.hover, /Modelin özgün metni \(İngilizce\): The column name matches/);
});
test('3. legacy reason already in the UI language is shown as written', () => {
  const v = { reason: 'Kolon adı iban ile eşleşiyor.', reason_legacy: true, reason_lang: 'tr' };
  assert.deepEqual(reasonFor(mk('tr'), 'tr', v, finding), { text: 'Kolon adı iban ile eşleşiyor.', hover: '' });
});
test('4. deterministic text follows the evidence parts (value pattern, checksum, context)', () => {
  const t = mk('tr');
  assert.match(deterministicReason(t, { how: 'value', ratio: 97.6, rule: 'IBAN' }, [{ kind: 'checksum', value: 98, applicable: true }]), /%98.*sağlama/);
  assert.match(deterministicReason(t, { how: 'value', ratio: 60, rule: 'X' }, []), /%60/);
  assert.match(deterministicReason(t, { how: 'context', rule: 'Y' }), /Tablo bağlamı/);
  assert.match(deterministicReason(mk('en'), { how: 'name', matched: '=tckn', rule: 'TCKN' }), /matches “tckn”/);
});
test('5. TR and EN reason dictionaries have the same keys', () => {
  assert.deepEqual(Object.keys(dict('tr')).sort(), Object.keys(dict('en')).sort());
  assert.ok(Object.keys(dict('tr')).length >= 8);
});
test('6. queue shows the source name on every row and uses reasonFor', () => {
  const q = read('src/components/assurance/sensitive/AIReviewQueue.tsx');
  assert.match(q, /data-testid="ai-queue-source"/);
  assert.match(q, /r\.location/);
  assert.match(q, /reasonFor\(t, locale, r\.ai, r, r\.parts/);
  assert.doesNotMatch(q, /\{r\.ai\?\.reason \|\| '—'\}/);
});
console.log(`SUMMARY ${passed} passed`);
