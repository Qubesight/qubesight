// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Event Summary honest counts: in a window longer than 24 hours the event total and list counts are approximate (HyperLogLog) and the server reports it;
 * the UI shows the "~" prefix and its (i) explanation. The Active Clients window counts all events and says so (it does not say query).
 * Usage: node scripts/overview-approx-138.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const src = path.resolve(__dirname, '..', 'src');
const read = (f) => fs.readFileSync(path.join(src, f), 'utf8');
let failed = 0;
const test = (name, fn) => {
  try { fn(); console.log(`PASS ${name}`); } catch (e) { failed++; console.log(`FAIL ${name}\n     ${String(e.message).split('\n')[0]}`); }
};
const page = ['ActivitySummary', 'ActivityWidgets', 'ActivityFeed'].map((f) => read(`components/dashboards/${f}.tsx`)).join('\n');
const en = read('i18n/dictionaries/homeX.en.ts');
const tr = read('i18n/dictionaries/homeX.tr.ts');
const dimEn = read('i18n/dictionaries/dimModal.en.ts');
const dimTr = read('i18n/dictionaries/dimModal.tr.ts');

test('yanıt tipi approximate ve approx_rel_error taşır; ipucu yalnız sunucu işaretlerse oluşur', () => {
  assert.match(page, /approximate\?: boolean;/);
  assert.match(page, /approx_rel_error\?: number;/);
  assert.match(page, /const approxHint = overview\?\.approximate\s*\?\s*t\('homeX\.approxHint'/);
});
test('olay toplamı yaklaşıkken "≈" önekiyle ve (i) açıklamasıyla gösterilir; SQL sorgusu işaretsiz', () => {
  assert.match(page, /value=\{<Num value=\{c\.eventsWindow\} approx=\{!!c\.approxHint\} \/>\}/);
  assert.match(page, /info=\{c\.approxHint \?/);
  assert.match(page, /value=\{<Num value=\{c\.sqlWindow\} \/>\}/);
});
test('dört liste de yaklaşıkken "≈" ve (i) gösterir', () => {
  assert.equal((page.match(/approxHint=\{c\.approxHint\}/g) || []).length, 1);
  assert.match(page, /valueNode=\{\(n: number\) => <Num value=\{n\} approx=\{!!approxHint\} \/>\}/);
  assert.match(page, /\{approxHint && <InfoHint text=\{approxHint\} \/>\}/);
});
test('açıklama EN ve TR vardır, hata sınırı parametredir, Raporlar kesin sayı için anılır', () => {
  assert.match(en, /approxHint: 'Approximate for windows longer than 24 h \(about ±\{pct\}%\); exact figures: Reports\.'/);
  assert.match(tr, /approxHint: '24 saatten uzun pencerelerde yaklaşıktır \(yaklaşık ±%\{pct\}\); kesin sayılar: Raporlar\.'/);
  assert.ok(en.match(/approxHint: '([^']*)'/)[1].length <= 240);
});
test('Aktif İstemciler penceresi "sorgu" demez: tüm olayları sayar (EN ve TR)', () => {
  assert.match(dimEn, /metaVolume: 'Events in window'/);
  assert.match(dimEn, /queries: 'events \(all types\)'/);
  assert.match(dimEn, /colQueryVolume: 'Events'/);
  assert.match(dimTr, /metaVolume: 'Penceredeki olay'/);
  assert.match(dimTr, /queries: 'olay \(tüm türler\)'/);
  assert.match(dimTr, /colQueryVolume: 'Olay sayısı'/);
  assert.doesNotMatch(dimEn + dimTr, /Window Volume|Query Volume|Sorgu Hacmi|Pencere Hacmi/);
});
if (failed) process.exit(1);
