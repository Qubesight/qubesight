// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* "Check now": the button stays loading until the last check time in the channel status changes (at most 90 s). Browserless contract test
 * (real behavior is verified by a browser test on a test system). Usage: node scripts/fix139-check-now.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const src = fs.readFileSync(path.resolve(__dirname, '..', 'src/components/settings/AutoUpdatePanel.tsx'), 'utf8');
let passed = 0;
function test(name, fn) { fn(); passed++; console.log('ok -', name); }

test('istek kabul edilince bekleme başlar: başlangıç last_check_at ve 90 sn sınırı kaydedilir', () => {
  assert.match(src, /const since = lastCheckAt;/);
  assert.match(src, /if \(r\.ok\) setCheckWait\(\{ since, until: Date\.now\(\) \+ 90_000 \}\)/);
  assert.match(src, /else setNotice\(\{ tone: 'danger'/, 'hata bekleme başlatmaz, bildirim gösterir');
});

test('bekleme last_check_at değişince biter; süre dolunca da biter; arada her saniye durum yenilenir', () => {
  assert.match(src, /if \(lastCheckAt !== checkWait\.since\) \{\s*setCheckWait\(null\);\s*return;\s*\}/);
  assert.match(src, /if \(Date\.now\(\) >= checkWait\.until\) \{\s*\/\/[^\n]*\n\s*setCheckWait\(null\);[\s\S]*?\} else void reload\(\);/);
  assert.match(src, /setInterval\([\s\S]*?, 1000\)/);
  assert.match(src, /return \(\) => clearInterval\(timer\)/, 'zamanlayıcı temizlenir');
});

test('düğme beklerken yükleniyor ve devre dışı; eski 1500 ms setTimeout kalktı', () => {
  assert.match(src, /loading=\{busy === 'check' \|\| !!checkWait \|\| !!st\.check_requested\}/);
  assert.match(src, /disabled=\{[^}]*!!checkWait\}/);
  assert.ok(!/setTimeout\(\(\) => void reload\(\), 1500\)/.test(src));
});

console.log(`${passed} tests passed`);
