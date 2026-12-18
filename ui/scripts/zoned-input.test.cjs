// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Pure logic for time zone pickers and API error text:
 *  - src/lib/zonedInput.ts: datetime-local value <-> instant, according to the time zone in Settings (does not look at the browser's language/zone);
 *    dashboard custom range query (an empty end is not turned into "now", the query stays the same on every render);
 *  - src/lib/apiError.ts: server text from the fetchWithRetry error body; permanent/transient error distinction.
 * .ts files are loaded directly with Node's built-in type stripping (Node 22.18+/24+); on an unsupported Node the test
 * is skipped, not failed. Usage: node scripts/zoned-input.test.cjs */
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
  let z, a;
  try {
    z = await import(pathToFileURL(path.resolve(__dirname, '../src/lib/zonedInput.ts')).href);
    a = await import(pathToFileURL(path.resolve(__dirname, '../src/lib/apiError.ts')).href);
  } catch (e) {
    console.log(`SKIP bu Node sürümü .ts dosyalarını doğrudan yükleyemiyor (${e.code || e.message})`);
    return;
  }
  const { toZonedInput, fromZonedInput, zoneOffsetMs, dashRangeQuery } = z;
  const { apiErrorText, isDefiniteFailure } = a;

  test('İstanbul (+03:00): an seçicide İstanbul duvar saatiyle görünür', () => {
    const at = Date.parse('2026-10-27T11:05:09Z');
    assert.equal(toZonedInput(at, 'Europe/Istanbul'), '2026-10-27T14:05');
    assert.equal(toZonedInput(new Date(at), 'Europe/Istanbul', true), '2026-10-27T14:05:09');
    assert.equal(zoneOffsetMs(at, 'Europe/Istanbul'), 3 * 3600_000);
  });

  test('seçicideki İstanbul saati doğru ana çevrilir (tarayıcının dilimi ne olursa olsun)', () => {
    assert.equal(fromZonedInput('2026-10-27T14:05', 'Europe/Istanbul').toISOString(), '2026-10-27T11:05:00.000Z');
    assert.equal(fromZonedInput('2026-10-27T14:05:09', 'Europe/Istanbul').toISOString(), '2026-10-27T11:05:09.000Z');
    assert.equal(fromZonedInput('2026-10-27T14:05', 'UTC').toISOString(), '2026-10-27T14:05:00.000Z');
  });

  test('yaz saati: New York yazın −4, kışın −5; gidiş-dönüş aynı değeri verir', () => {
    assert.equal(fromZonedInput('2026-07-01T12:00', 'America/New_York').toISOString(), '2026-07-01T16:00:00.000Z');
    assert.equal(fromZonedInput('2026-12-01T12:00', 'America/New_York').toISOString(), '2026-12-01T17:00:00.000Z');
    for (const v of ['2026-03-07T23:30', '2026-03-08T04:00', '2026-11-01T00:15', '2026-11-02T08:00']) {
      assert.equal(toZonedInput(fromZonedInput(v, 'America/New_York'), 'America/New_York'), v, v);
    }
  });

  test('gece yarısı "24:00" değil "00:00" yazılır', () => {
    assert.equal(toZonedInput(Date.parse('2026-10-27T21:00:00Z'), 'Europe/Istanbul'), '2026-10-28T00:00');
  });

  test('geçersiz ya da boş seçici değeri null', () => {
    assert.equal(fromZonedInput('', 'UTC'), null);
    assert.equal(fromZonedInput('27.10.2026 14:05', 'UTC'), null);
  });

  test('pano aralığı: hazır pencere saat sayısıdır; özel aralık başlangıç yoksa 24 saat', () => {
    assert.equal(dashRangeQuery('168', '', '', 'UTC'), '&hours=168');
    assert.equal(dashRangeQuery('custom', '', '', 'UTC'), '&hours=24');
    assert.equal(dashRangeQuery('custom', 'bozuk', '', 'UTC'), '&hours=24');
  });

  test('pano özel aralığı: bitiş boşsa sorgu "şimdi" içermez ve her çağrıda aynıdır', () => {
    const q1 = dashRangeQuery('custom', '2026-10-27T09:00', '', 'Europe/Istanbul');
    const q2 = dashRangeQuery('custom', '2026-10-27T09:00', '', 'Europe/Istanbul');
    assert.equal(q1, `&from=${encodeURIComponent('2026-10-27T06:00:00.000Z')}`);
    assert.equal(q1, q2);
    assert.ok(!q1.includes('&to='));
  });

  test('pano özel aralığı: iki uç da ürün saat diliminde yorumlanır', () => {
    assert.equal(
      dashRangeQuery('custom', '2026-10-27T09:00', '2026-10-27T18:30', 'Europe/Istanbul'),
      `&from=${encodeURIComponent('2026-10-27T06:00:00.000Z')}&to=${encodeURIComponent('2026-10-27T15:30:00.000Z')}`,
    );
  });

  test('API hata metni: JSON gövdesinden error / message / detail, değilse düz metin', () => {
    assert.equal(apiErrorText('{"error":"rapor bulunamadı"}'), 'rapor bulunamadı');
    assert.equal(apiErrorText('{"message":"geçersiz parametre"}'), 'geçersiz parametre');
    assert.equal(apiErrorText('{"status":"error","detail":"region ve stream zorunludur"}'), 'region ve stream zorunludur');
    assert.equal(apiErrorText('upstream timeout'), 'upstream timeout');
    assert.equal(apiErrorText(''), '');
    assert.equal(apiErrorText(null), '');
    assert.equal(apiErrorText('{"error":""}'), '{"error":""}');
  });

  test('kesin hata yalnız 4xx (429 hariç); ağ hatası, 429 ve 5xx yeniden denenir', () => {
    for (const s of [400, 403, 404, 409, 422]) assert.equal(isDefiniteFailure(s), true, String(s));
    for (const s of [0, 429, 500, 502, 503, 504]) assert.equal(isDefiniteFailure(s), false, String(s));
  });

  test('bakım penceresi: değer ile saat dilimi etiketi aynı dilimde (2.0.108; önce değer ekran diliminde, etiket sunucu diliminde)', () => {
    const { formatInZoneLabeled } = z;
    assert.equal(typeof formatInZoneLabeled, 'function', 'zonedInput.formatInZoneLabeled yok');
    // 07:05Z: server zone is UTC -> "07:05:00 (UTC)"; the Istanbul display zone must not change this value.
    assert.equal(formatInZoneLabeled('2026-11-24T07:05:00Z', 'UTC', 'en-US'), '24 Nov 2026 07:05:00 (UTC)');
    assert.equal(formatInZoneLabeled('2026-11-24T07:05:00Z', 'Europe/Istanbul', 'en-US'), '24 Nov 2026 10:05:00 (Europe/Istanbul)');
    assert.equal(formatInZoneLabeled('2026-11-24T07:05:00Z', 'Local', 'en-US'), '24 Nov 2026 07:05:00 (UTC)', 'tanınmayan ad: UTC değeri, UTC etiketi');
    const src = require('node:fs').readFileSync(path.resolve(__dirname, '../src/components/settings/AutoUpdatePanel.tsx'), 'utf8');
    assert.doesNotMatch(src, /formatDateTime\(status\.next_window_at\)/, 'next_window_at ekran diliminde biçimlenmemeli (etiket sunucu dilimi)');
    assert.match(src, /formatInZoneLabeled\(status\.next_window_at, status\.timezone/);
  });

  test('shared date shape: "5 Dec 2026 14:05" / "5 Ara 2026 14:05", seconds and day-only variants', () => {
    const { shapeDate } = z;
    const d = new Date('2026-12-05T11:05:09.123Z');
    assert.equal(shapeDate(d, {}, 'en-US', 'Europe/Istanbul'), '5 Dec 2026 14:05');
    assert.equal(shapeDate(d, {}, 'tr-TR', 'Europe/Istanbul'), '5 Ara 2026 14:05');
    assert.equal(shapeDate(d, { time: 'second' }, 'en-US', 'UTC'), '5 Dec 2026 11:05:09');
    assert.equal(shapeDate(d, { time: 'none' }, 'en-US', 'UTC'), '5 Dec 2026');
    assert.equal(shapeDate(d, { date: false, time: 'ms' }, 'en-US', 'UTC'), '11:05:09.123');
    assert.equal(shapeDate(d, { year: false }, 'tr-TR', 'UTC'), '5 Ara 11:05');
    assert.equal(shapeDate(new Date('2026-12-05T00:30:00Z'), {}, 'en-US', 'UTC'), '5 Dec 2026 00:30', 'midnight is 00, not 24');
  });

  console.log(`\n${passed} geçti${process.exitCode ? ', hata var' : ''}`);
})();
