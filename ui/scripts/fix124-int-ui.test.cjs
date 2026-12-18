// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Integration UI contracts (browserless).
 * Usage: node scripts/fix124-int-ui.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const monorepo = require('./lib/monorepo.cjs');
const root = path.resolve(__dirname, '..');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');
let passed = 0;
function test(name, fn) { try { fn(); passed++; console.log(`PASS ${name}`); } catch (e) { console.log(`FAIL ${name}\n  ${e && e.message}`); process.exitCode = 1; } }
const serverTest = monorepo.gate(test); // server-source contract checks run only inside the monorepo

test('Rapor süzgeci: "@anahtar" ile bağlı grup, seçicide ve çipte ham anahtar değil grubun adı (TR/EN) olarak görünür', () => {
  const s = read('src/app/reports/page.tsx');
  assert.ok(s.includes("key: g.key, name_en: g.name_en"), 'hassas grup anahtarı/İngilizce adı yüklenmiyor');
  assert.ok(s.includes("const keyBound = operand.startsWith('@')"), 'seçici anahtarla bağlı değeri çözmüyor');
  assert.ok(s.includes('boundGroupName(operand)'), 'çip adı çözmüyor');
  assert.ok(s.includes("locale === 'en' && g.name_en ? g.name_en : g.description"), 'dil seçimi yok');
  // the binding stays on the key: the option's value is the operand itself
  assert.ok(/<option key=\{`bound_\$\{keyBound\.key\}`\} value=\{operand\}>/.test(s));
});

serverTest('Sohbet sağlayıcısız: sunucu mesajı (ekranda gösterilir) iki yolu da (yerel model yükle / sağlayıcı tanımla) TR ve EN söyler; eski "yerel modelle çalışmaz" cümlesi yok', () => {
  const go = fs.readFileSync(path.resolve(root, '../cmd/control-plane/internal/api/assistant_chat.go'), 'utf8');
  assert.ok(go.includes('bir yerel model (GGUF dosyası) yükleyin') && go.includes('load a local model (a GGUF file)'));
  assert.ok(go.includes('harici bir büyük model sağlayıcısı') && go.includes('external large-model provider'));
  assert.ok(!go.includes('yerleşik yerel modelle çalışmaz') && !go.includes('does not run on the built-in local model'), 'old hard-limit sentence is back');
  assert.ok(read('src/components/assistant/AiChat.tsx').includes('L(status.message)'), 'ekran sunucu mesajını göstermiyor');
  for (const loc of ['tr', 'en']) {
    const d = read(`src/i18n/dictionaries/aichat.${loc}.ts`);
    assert.ok(!/works with an active large-model provider|etkin bir büyük model sağlayıcısıyla çalışır/.test(d), `${loc}: UI fallback still says a provider is required`);
  }
});

test('Otomasyonlar: group_ids null gelse de liste ve düzenleyici çökmez (lab: Cannot read properties of null)', () => {
  // The rule config is normalized to [] via normConfig before any flow reads it (covered by a separate test); no component reads group_ids raw.
  const real = read('src/components/orchestration/flows/realFlows.ts');
  assert.ok(real.includes('normConfig(r.config)'), 'realFlows: normConfig');
  for (const f of ['FlowsScreen.tsx', 'FlowSettings.tsx']) {
    const src = read('src/components/orchestration/flows/' + f);
    assert.ok(!/[^|(?]cfg?\.group_ids\.(length|filter)|\bc\.group_ids\.length/.test(src.replace(/\(c(fg)?\.group_ids \|\| \[\]\)/g, '')), f + ': group_ids null-güvenli değil');
  }
});

console.log(`${passed} passed`);
