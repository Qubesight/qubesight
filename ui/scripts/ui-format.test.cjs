// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Pure logic of chart and text formatting:
 *  - time-series bucket filling (src/lib/series.ts): empty buckets are filled with 0, the full window is produced, the "all time" window
 *    is narrowed to the start of the data;
 *  - axis abbreviation, relative time units and telling English words apart in Turkish upper case (src/lib/units.ts).
 * The .ts files are loaded directly with Node's built-in type stripping (Node 22.18+/24+); on an unsupported Node the test
 * is skipped, not failed. Usage: node scripts/ui-format.test.cjs */
const assert = require('node:assert/strict');
const path = require('node:path');
const { pathToFileURL } = require('node:url');

const emit = process.emitWarning;
process.emitWarning = (w, ...rest) => (String(w).includes('Module type of file') ? undefined : emit.call(process, w, ...rest));

let passed = 0;
function test(name, fn) {
  try { fn(); passed++; console.log(`PASS ${name}`); } catch (e) { console.log(`FAIL ${name}\n  ${e && e.message}`); process.exitCode = 1; }
}

const H = 3600_000;
const M5 = 5 * 60_000;
const D = 24 * H;

(async () => {
  let s;
  try {
    s = await import(pathToFileURL(path.resolve(__dirname, '../src/lib/series.ts')).href);
  } catch (e) {
    console.log(`SKIP bu Node sürümü .ts dosyalarını doğrudan yükleyemiyor (${e.code || e.message})`);
    return;
  }
  const { fillTimeBuckets, parseUtcStamp, utcHourStamp, utcDayStamp } = s;
  const seriesTotal = (rows, ...keys) => rows.reduce((n, r) => n + keys.reduce((m, k) => m + (Number(r[k]) || 0), 0), 0);
  const hourly = (rows, from, to) => fillTimeBuckets(rows, {
    stepMs: H, from, to, time: (r) => parseUtcStamp(r.h), blank: (b) => ({ h: utcHourStamp(b), c: 0 }),
  });

  test('saatlik pencerede boş saatler 0 ile dolar (sunucu yalnız 10, 11, 13 UTC saatlerini döndürür)', () => {
    const from = Date.parse('2026-10-27T09:00:00Z');
    const to = Date.parse('2026-10-27T15:00:00Z');
    const out = hourly([{ h: '2026-10-27 10:00', c: 5 }, { h: '2026-10-27 11:00', c: 7 }, { h: '2026-10-27 13:00', c: 2 }], from, to);
    assert.deepEqual(out.map((r) => r.h), ['2026-10-27 09:00', '2026-10-27 10:00', '2026-10-27 11:00', '2026-10-27 12:00', '2026-10-27 13:00', '2026-10-27 14:00']);
    assert.deepEqual(out.map((r) => r.c), [0, 5, 7, 0, 2, 0]);
  });

  test('24 saatlik pencere tam 24 kova üretir; sıra eskiden yeniye', () => {
    const to = Date.parse('2026-10-27T16:00:00Z');
    const out = hourly([{ h: '2026-10-27 15:00', c: 1 }, { h: '2026-10-26 17:00', c: 3 }], to - 24 * H, to);
    assert.equal(out.length, 24);
    assert.equal(out[0].h, '2026-10-26 16:00');
    assert.equal(out[1].c, 3);
    assert.equal(out[23].c, 1);
    assert.equal(seriesTotal(out, 'c'), 4);
  });

  test('5 dakikalık kovalar: 13:30–14:30 ve 16:10 arasındaki 1,5 saatlik boşluk 0 kovalarıyla görünür', () => {
    const rows = [];
    for (let m = 0; m <= 60; m += 5) rows.push({ t: Date.parse('2026-10-27T13:30:00Z') + m * 60_000, n: 10 });
    rows.push({ t: Date.parse('2026-10-27T16:10:00Z'), n: 4 });
    const out = fillTimeBuckets(rows, { stepMs: M5, time: (r) => r.t, blank: (b) => ({ t: b, n: 0 }) });
    assert.equal(out.length, (Date.parse('2026-10-27T16:15:00Z') - Date.parse('2026-10-27T13:30:00Z')) / M5);
    for (let i = 1; i < out.length; i++) assert.equal(out[i].t - out[i - 1].t, M5, 'kovalar ardışık');
    const gap = out.filter((r) => r.t > Date.parse('2026-10-27T14:30:00Z') && r.t < Date.parse('2026-10-27T16:10:00Z'));
    assert.equal(gap.length, 19);
    assert.ok(gap.every((r) => r.n === 0));
  });

  test('pencere dışındaki veri kaybolmaz, pencere genişler', () => {
    const from = Date.parse('2026-10-27T10:00:00Z');
    const out = hourly([{ h: '2026-10-27 08:00', c: 9 }], from, from + 2 * H);
    assert.deepEqual(out.map((r) => [r.h, r.c]), [['2026-10-27 08:00', 9], ['2026-10-27 09:00', 0], ['2026-10-27 10:00', 0], ['2026-10-27 11:00', 0]]);
  });

  test('"tüm zamanlar" (1970 başlangıçlı) pencere ilk veriden başlar; sınırı aşan istek kova patlaması yapmaz', () => {
    const to = Date.parse('2026-10-27T16:00:00Z');
    const out = hourly([{ h: '2026-10-27 10:00', c: 1 }, { h: '2026-10-27 13:00', c: 2 }], 0, to);
    assert.equal(out[0].h, '2026-10-27 10:00');
    assert.equal(out.length, 6);
    assert.deepEqual(out.map((r) => r.c), [1, 0, 0, 2, 0, 0]);
    assert.deepEqual(hourly([], 0, to), [], 'veri yoksa ve pencere çok genişse boş liste');
  });

  test('veri yok ama pencere makul: tamamı 0 olan seri (toplam 0 → boş durum gösterilir)', () => {
    const to = Date.parse('2026-10-27T16:00:00Z');
    const out = hourly([], to - 3 * H, to);
    assert.equal(out.length, 3);
    assert.equal(seriesTotal(out, 'c'), 0);
  });

  test('günlük kovalar (ekran saat dilimindeki gün, UTC gece yarısı olarak) boş günleri doldurur', () => {
    const out = fillTimeBuckets([{ day: '2026-10-20', count: 3 }, { day: '2026-10-23', count: 1 }], {
      stepMs: D, from: parseUtcStamp('2026-10-20'), to: parseUtcStamp('2026-10-24'), time: (r) => parseUtcStamp(r.day), blank: (b) => ({ day: utcDayStamp(b), count: 0 }),
    });
    assert.deepEqual(out.map((r) => `${r.day}:${r.count}`), ['2026-10-20:3', '2026-10-21:0', '2026-10-22:0', '2026-10-23:1']);
  });

  test('zaman damgası çözümleme: saat dilimsiz sunucu biçimleri UTC sayılır', () => {
    assert.equal(parseUtcStamp('2026-10-27 13:00'), Date.parse('2026-10-27T13:00:00Z'));
    assert.equal(parseUtcStamp('2026-10-27 13:00:05'), Date.parse('2026-10-27T13:00:05Z'));
    assert.equal(parseUtcStamp('2026-10-27T13:00:00+03:00'), Date.parse('2026-10-27T10:00:00Z'));
    assert.ok(Number.isNaN(parseUtcStamp('')));
  });

  test('"Tümü" penceresi: saatlik seri ~400 noktaya kümelenir, toplam korunur (on binlerce nokta tarayıcıyı kilitliyordu)', () => {
    const { pickSeriesStep, sumIntoBuckets } = s;
    const H = 3600000;
    assert.equal(pickSeriesStep(24 * H), H);
    assert.equal(pickSeriesStep(30 * D), 6 * H);
    assert.equal(pickSeriesStep(365 * D), D);
    assert.equal(pickSeriesStep(3 * 365 * D), 7 * D);
    const rows = [];
    const t0 = parseUtcStamp('2024-01-01 00:00');
    for (let i = 0; i < 25000; i += 3) rows.push({ h: utcHourStamp(t0 + i * H), c: 2 });
    const step = pickSeriesStep(25000 * H);
    const sum = sumIntoBuckets(rows, step, (r) => parseUtcStamp(r.h), 'h', utcHourStamp, ['c']);
    const out = fillTimeBuckets(sum, { stepMs: step, from: t0, to: t0 + 25000 * H, time: (r) => parseUtcStamp(r.h), blank: (b) => ({ h: utcHourStamp(b), c: 0 }) });
    assert.ok(out.length <= 400, `nokta ${out.length}`);
    assert.equal(seriesTotal(out, 'c'), rows.length * 2);
  });

  const u = await import(pathToFileURL(path.resolve(__dirname, '../src/lib/units.ts')).href);

  test('eksen kısaltması komşu çizgileri ayırır (eskiden 1500 ve 2250 ikisi de "2K")', () => {
    const ticks = [0, 750, 1500, 2250, 3000];
    for (const loc of ['tr', 'en']) {
      const labels = ticks.map((v) => u.compactNumber(v, loc));
      assert.equal(new Set(labels).size, labels.length, `${loc}: ${labels.join(', ')}`);
    }
    assert.deepEqual(ticks.map((v) => u.compactNumber(v, 'en')), ['0', '750', '1.5K', '2.25K', '3K']);
    assert.deepEqual(ticks.map((v) => u.compactNumber(v, 'tr')), ['0', '750', '1,5K', '2,25K', '3K']);
    assert.equal(u.compactNumber(1_250_000, 'en'), '1.25M');
    // In Recharts' nice zero-based steps (1/2/2.5/5 x 10^k) no axis repeats.
    for (const max of [1200, 3400, 9999, 25_000, 480_000, 7_300_000]) {
      for (const stepBase of [1, 2, 2.5, 5]) {
        const mag = 10 ** Math.floor(Math.log10(max / 4));
        const step = stepBase * mag;
        if (max / step > 8 || max / step < 2) continue;
        const tk = [];
        for (let v = 0; v <= max + step; v += step) tk.push(u.compactNumber(v, 'tr'));
        assert.equal(new Set(tk).size, tk.length, `max=${max} step=${step}: ${tk.join(', ')}`);
      }
    }
  });

  test('compactCount (dashboard cards): exact below 10.000, TR Bin/Mn/Mr, EN K/M/B, one decimal, boundaries, negatives, zero, never 0 for non-zero', () => {
    const tr = (n) => u.compactCount(n, 'tr').replace(/\u00a0/g, ' '); // Intl uses a no-break space before Bin/Mn/Mr
    const en = (n) => u.compactCount(n, 'en');
    assert.deepEqual([0, 4079, 9999].map(tr), ['0', '4.079', '9.999']);
    assert.deepEqual([0, 4079, 9999].map(en), ['0', '4,079', '9,999']);
    assert.deepEqual([10_000, 526_087, 999_949, 999_950, 1e6, 1_234_567, 3.4e9].map(tr), ['10 B', '526,1 B', '999,9 B', '1 Mn', '1 Mn', '1,2 Mn', '3,4 Mr']);
    assert.deepEqual([10_000, 526_087, 999_949, 999_950, 1e6, 1_234_567, 3.4e9].map(en), ['10K', '526.1K', '999.9K', '1M', '1M', '1.2M', '3.4B']);
    assert.equal(tr(1e9), '1 Mr');
    assert.equal(en(1e9), '1B');
    assert.equal(tr(-1_234_567), '-1,2 Mn');
    assert.equal(en(-9999), '-9,999');
    assert.equal(en(0.4), '0.4');
    assert.equal(u.compactCount(NaN, 'en'), '—');
    for (const n of [1, 12, 999, 9999, 10_000, 54_321, 1e7, 2e12]) assert.ok(!/^[-0.,\s]*$/.test(en(n)), `non-zero ${n} must not read as 0`);
  });

  test('göreli zaman birimleri: TR sn/dk/sa/g, EN s/m/h/d; "önce/ago" eki tek yerden', () => {
    assert.deepEqual([25, 300, 4 * 3600, 3 * 86400].map((s) => u.agoDuration(s, 'tr')), ['25 sn', '5 dk', '4 sa', '3 g']);
    assert.deepEqual([25, 300, 4 * 3600, 3 * 86400].map((s) => u.agoDuration(s, 'en')), ['25s', '5m', '4h', '3d']);
    assert.equal(u.agoPhrase(4 * 3600, 'tr'), '4 sa önce');
    assert.equal(u.agoPhrase(4 * 3600, 'en'), '4h ago');
    assert.equal(u.agoPhrase(2, 'tr'), 'az önce');
    assert.equal(u.agoDuration(47 * 3600, 'tr'), '47 sa', '48 saate kadar saat');
  });

  test('boş zaman: sıfır zaman ve ClickHouse boş max() (1970) tarih diye gösterilmez (2.0.109, Event Hub "Jan 1, 1970")', () => {
    for (const v of ['', null, undefined, '  ', '0001-01-01T00:00:00Z', '1970-01-01 00:00:00', '1970-01-01T00:00:00Z']) {
      assert.equal(u.isUnsetTimestamp(v), true, String(v));
    }
    for (const v of ['2026-11-24 10:15:00', '2026-11-24T10:15:00Z', '1999-12-31T23:59:59Z']) {
      assert.equal(u.isUnsetTimestamp(v), false, v);
    }
  });

  test('yüzde: TR "%12", EN "12%" (yükleme göstergesi 2.0.106\'da İngilizcede "%12" yazıyordu)', () => {
    const pct = (loc, n) => new Intl.NumberFormat(loc === 'en' ? 'en-US' : 'tr-TR', { style: 'percent', maximumFractionDigits: 1 }).format(n / 100);
    assert.equal(pct('en', 12), '12%');
    assert.equal(pct('tr', 12), '%12');
    // Dictionary templates: EN "{pct}%", TR "%{pct}" (scripts/i18n-keys.cjs checks every key).
    const fill = (tpl, v) => tpl.replace('{pct}', String(v));
    assert.equal(fill('Uploading… {pct}%', 12), 'Uploading… 12%');
    assert.equal(fill('Yükleniyor… %{pct}', 12), 'Yükleniyor… %12');
  });

  console.log(`\nUI biçim testi: PASS=${passed}`);
})();
