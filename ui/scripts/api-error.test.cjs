// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Pure logic of API error/message text (src/lib/apiError.ts):
 *  - apiErrorText: error / message / detail from a JSON body; in English the "_en" counterpart wins, otherwise the Turkish field; plain text as is;
 *  - localizeApiBody / localizeApiErrorText: in English the error/message/detail fields and the warnings/differences lists are swapped for their "_en" versions,
 *    in Turkish or when "_en" is missing the SAME object/text is returned;
 *  - apiMessageText: the message of a successful response (message_en);
 *  - currentApiLocale: 'tr' outside the browser.
 * .ts files are loaded directly with Node's built-in type stripping (Node 22.18+/24+); on a Node that does not support it the test
 * is skipped, not failed. Usage: node scripts/api-error.test.cjs */
const assert = require('node:assert/strict');
const path = require('node:path');
const { pathToFileURL } = require('node:url');

const emit = process.emitWarning;
process.emitWarning = (w, ...rest) => (String(w).includes('Module type of file') ? undefined : emit.call(process, w, ...rest));

let passed = 0;
function test(name, fn) {
  try { fn(); passed++; console.log(`PASS ${name}`); } catch (e) { console.log(`FAIL ${name}\n  ${e && e.message}`); process.exitCode = 1; }
}

(async () => {
  let m;
  try {
    m = await import(pathToFileURL(path.resolve(__dirname, '../src/lib/apiError.ts')).href);
  } catch (e) {
    console.log(`SKIP bu Node sürümü .ts dosyalarını doğrudan yükleyemiyor (${e.code || e.message})`);
    return;
  }
  const { apiErrorText, localizeApiBody, localizeApiErrorText, apiMessageText, currentApiLocale, isDefiniteFailure } = m;
  const bilingual = JSON.stringify({ status: 'failed', error: 'ortam bulunamadı: x', detail: 'ortam bulunamadı: x', error_en: 'environment not found: x', detail_en: 'environment not found: x' });

  test('apiErrorText: Türkçede error alanı (eski davranış)', () => {
    assert.equal(apiErrorText(bilingual, 'tr'), 'ortam bulunamadı: x');
    assert.equal(apiErrorText('{"error":"geçersiz istek"}', 'tr'), 'geçersiz istek');
  });
  test('apiErrorText: İngilizcede error_en önce', () => {
    assert.equal(apiErrorText(bilingual, 'en'), 'environment not found: x');
  });
  test('apiErrorText: İngilizcede _en yoksa Türkçe alan', () => {
    assert.equal(apiErrorText('{"error":"geçersiz istek"}', 'en'), 'geçersiz istek');
    assert.equal(apiErrorText('{"message":"çok fazla istek","message_en":"too many requests"}', 'en'), 'too many requests');
    assert.equal(apiErrorText('{"detail":"d","detail_en":"D"}', 'en'), 'D');
  });
  test('apiErrorText: düz metin, boş, boş _en', () => {
    assert.equal(apiErrorText('HTTP 502', 'en'), 'HTTP 502');
    assert.equal(apiErrorText('', 'en'), '');
    assert.equal(apiErrorText(null), '');
    assert.equal(apiErrorText('{"error":"tr","error_en":"  "}', 'en'), 'tr');
  });
  test('apiErrorText: yerel ayar verilmezse tarayıcı dışında Türkçe', () => {
    assert.equal(currentApiLocale(), 'tr');
    assert.equal(apiErrorText(bilingual), 'ortam bulunamadı: x');
  });
  test('localizeApiBody: İngilizcede alanlar ve listeler değişir, _en alanları korunur', () => {
    const body = { message: 'Kural başarıyla güncellendi', message_en: 'Rule updated successfully', differences: ['a', 'b'], differences_en: ['A', 'B'], warnings: ['u'], warnings_en: ['W'], n: 3 };
    const out = localizeApiBody(body, 'en');
    assert.notEqual(out, body);
    assert.equal(out.message, 'Rule updated successfully');
    assert.deepEqual(out.differences, ['A', 'B']);
    assert.deepEqual(out.warnings, ['W']);
    assert.equal(out.message_en, 'Rule updated successfully');
    assert.equal(out.n, 3);
    assert.equal(body.message, 'Kural başarıyla güncellendi', 'girdi değişmemeli');
  });
  test('localizeApiBody: Türkçede, _en yokken ya da nesne değilken aynı değer döner', () => {
    const body = { message: 'x', message_en: 'y' };
    assert.equal(localizeApiBody(body, 'tr'), body);
    const plain = { message: 'x', items: [1] };
    assert.equal(localizeApiBody(plain, 'en'), plain);
    const arr = [{ message_en: 'y' }];
    assert.equal(localizeApiBody(arr, 'en'), arr);
    assert.equal(localizeApiBody(null, 'en'), null);
  });
  test('localizeApiBody: uzunluğu tutmayan liste değişmez', () => {
    const body = { warnings: ['a', 'b'], warnings_en: ['A'] };
    assert.equal(localizeApiBody(body, 'en'), body);
  });
  test('localizeApiErrorText: JSON metin yeniden yazılır; düz metin ve Türkçe aynen', () => {
    assert.equal(JSON.parse(localizeApiErrorText(bilingual, 'en')).error, 'environment not found: x');
    assert.equal(JSON.parse(localizeApiErrorText(bilingual, 'en')).detail, 'environment not found: x');
    assert.equal(localizeApiErrorText(bilingual, 'tr'), bilingual);
    assert.equal(localizeApiErrorText('bozuk {"error_en": json', 'en'), 'bozuk {"error_en": json');
    assert.equal(localizeApiErrorText('{"error":"x"}', 'en'), '{"error":"x"}');
  });
  test('apiMessageText: message_en / message / error', () => {
    assert.equal(apiMessageText({ message: 'tr', message_en: 'en' }, 'en'), 'en');
    assert.equal(apiMessageText({ message: 'tr', message_en: 'en' }, 'tr'), 'tr');
    assert.equal(apiMessageText({ error: 'e' }, 'en'), 'e');
    assert.equal(apiMessageText('metin', 'en'), '');
  });
  test('isDefiniteFailure değişmedi', () => {
    assert.equal(isDefiniteFailure(400), true);
    assert.equal(isDefiniteFailure(429), false);
    assert.equal(isDefiniteFailure(503), false);
    assert.equal(isDefiniteFailure(0), false);
  });

  console.log(`\n${passed} test geçti`);
})();
