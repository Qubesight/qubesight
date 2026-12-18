// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* UI language selection.
 * Order: the user's choice -> the install's language (login-info default_language) -> Turkish. Usage: node scripts/i18n-default-locale.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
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
  try { m = await import(pathToFileURL(path.resolve(__dirname, '../src/i18n/resolveLocale.ts')).href); } catch (e) {
    if (e && e.code === 'ERR_MODULE_NOT_FOUND') { console.log('FAIL src/i18n/resolveLocale.ts yok'); process.exitCode = 1; return; }
    console.log(`SKIP bu Node sürümü .ts dosyalarını doğrudan yükleyemiyor (${e.code || e.message})`); return;
  }
  test('seçim yoksa kurulumun dili; o da yoksa Türkçe', () => {
    assert.equal(m.resolveLocale(null, 'en'), 'en');
    assert.equal(m.resolveLocale(null, 'tr'), 'tr');
    assert.equal(m.resolveLocale(null, undefined), 'tr');
    assert.equal(m.resolveLocale(null, 'de'), 'tr');
  });
  test('kullanıcının seçimi kurulumun dilinden önce gelir', () => {
    assert.equal(m.resolveLocale('tr', 'en'), 'tr');
    assert.equal(m.resolveLocale('en', 'tr'), 'en');
    assert.equal(m.resolveLocale('xx', 'en'), 'en');
  });
  test('sağlayıcı ve statik çeviri kurulumun dilini login-info\'dan okur', () => {
    const src = fs.readFileSync(path.resolve(__dirname, '../src/i18n/index.tsx'), 'utf8');
    assert.match(src, /\/api\/v1\/auth\/login-info/);
    assert.match(src, /default_language/);
    assert.match(src, /resolveLocale\(storedLocale\(\), installDefaultLocale\)/);
  });
  console.log(`\n${passed} geçti${process.exitCode ? ', hata var' : ''}`);
})();
