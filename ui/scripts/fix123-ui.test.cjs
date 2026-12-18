// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Small UI fixes: UI contracts (browserless).
 * Usage: node scripts/fix123-ui.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const root = path.resolve(__dirname, '..');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');
let passed = 0;
function test(name, fn) { try { fn(); passed++; console.log(`PASS ${name}`); } catch (e) { console.log(`FAIL ${name}\n  ${e && e.message}`); process.exitCode = 1; } }

const dir = () => read('src/components/assurance/identity/AccountDirectoryTab.tsx');
const dictTR = () => read('src/i18n/dictionaries/directory.tr.ts');
const dictEN = () => read('src/i18n/dictionaries/directory.en.ts');

test('D1: LDAP yenileme bildirimi durumun kendi metnini gösterir (no_mail / ambiguous / not_found ayrı)', () => {
  const s = dir();
  assert.ok(!/state !== 'ok'\) toast\(t\('directory.refresh.gone'/.test(s), 'her ok-dışı durum hâlâ "gone" diyor');
  assert.ok(s.includes("j.state === 'no_mail' || j.state === 'ambiguous'"));
  assert.ok(s.includes("t(`directory.state.${j.state}`)"), 'directory.state.* metni kullanılmıyor');
  for (const d of [dictTR(), dictEN()]) {
    assert.ok(/flagged:/.test(d), 'refresh.flagged yok');
    for (const k of ['no_mail', 'ambiguous', 'not_found']) assert.ok(d.includes(k + ':'), k);
  }
});

test('D2: "LDAP\'tan öner" tek istek (5xx\'te otomatik yeniden deneme yok)', () => {
  const s = dir();
  assert.ok(/ldap-suggest[^\n]*maxRetries: 0/.test(s), 'ldap-suggest maxRetries: 0 değil');
  assert.ok(read('src/components/assurance/shared.tsx').includes('maxRetries: opts?.maxRetries'));
});

test('D3: toplu arama kapsamı yazar ve "Sonraki 25" ile pencere kapanmadan devam eder', () => {
  const s = dir();
  for (const id of ['ldap-bulk-scope', 'ldap-bulk-next']) assert.ok(s.includes(id), id);
  assert.ok(s.includes('c + pageN - n'), 'kaydedilenler kadar geri çekilen imleç yok');
  for (const d of [dictTR(), dictEN()]) for (const k of ['scope:', 'scopeLast:', 'next:', 'none:']) assert.ok(d.includes(k), k);
  assert.ok(!s.includes('setBulk(un.data!.items.map'), 'yalnız görünen sayfa gönderiliyor');
});

test('ticket: oluşturulunca liste yenilendikten sonra yeni ticket seçilir', () => {
  const s = read('src/components/tickets/TicketsPage.tsx');
  assert.ok(/onCreated=\{async \(ids\) => \{[\s\S]*await list\.reload\(\);[\s\S]*pick\(ids\[0\]\)/.test(s));
  assert.ok(!s.includes('void list.reload(); if (ids[0]) pick(ids[0]);'));
});

test('plan penceresi: dil seçicisinin altında varsayılanın kaynağı (arayüz dili farklıysa)', () => {
  const s = read('src/components/tickets/PersonTicketPlanDialog.tsx');
  assert.ok(s.includes('ticket-plan-lang-hint') && s.includes('locale !== plan.lang') && s.includes('!langPicked'));
  for (const l of ['tr', 'en']) assert.ok(/hint:/.test(read(`src/i18n/dictionaries/personTickets.${l}.ts`)));
});

console.log(`${passed} passed`);
