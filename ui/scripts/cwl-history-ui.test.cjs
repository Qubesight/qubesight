// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* CloudWatch Logs history import screen. Browserless contract test; real behavior is verified by a browser test on a test system.
 * Usage: node scripts/cwl-history-ui.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const root = path.resolve(__dirname, '..', 'src');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');
const hist = read('components/streams/CloudWatchHistory.tsx');
const view = read('components/streams/CloudWatchLogsView.tsx');
const tr = read('i18n/dictionaries/cwl.tr.ts');
const en = read('i18n/dictionaries/cwl.en.ts');
const hint = read('components/ui/InfoHint.tsx');
let passed = 0;
function test(name, fn) { fn(); passed++; console.log('ok -', name); }

test('pencere satırı: varsayılan kapalı; kapalıyken history_from gönderilmez, her şey = null, tarih = YYYY-MM-DD', () => {
  assert.match(view, /history_mode: 'off', history_date: ''/);
  assert.match(view, /history_from: historyFromValue\(form\.history_mode, form\.history_date\)/);
  assert.match(hist, /if \(mode === 'off'\) return undefined;\s*if \(mode === 'all'\) return null;\s*return date \|\| null;/);
  assert.match(view, /form\.history_mode !== 'from' \|\| form\.history_date !== ''/, 'tarih seçilmeden kaydet kapalı');
});

test('ücret notu tek satır görünür, ayrıntı (i) ipucunda (Field info → InfoHint)', () => {
  assert.match(hist, /mode !== 'off' && <span className="text-xs text-muted" data-testid="cwl-history-cost">\{t\('cwl\.history\.costNote'\)\}<\/span>/);
  assert.match(hist, /<Field label=\{t\('cwl\.history\.formLabel'\)\} info=\{t\('cwl\.history\.formHint'\)\}>/);
  assert.match(en, /costNote: 'AWS bills for reading logs\.'/);
  assert.match(tr, /costNote: 'AWS, log okuma için ücret alır\.'/);
});

test('ipucu metinleri 240 karakteri aşmaz ve gereken üç bilgiyi taşır (ücret, %70 durma, saklama)', () => {
  for (const [lang, src] of [['en', en], ['tr', tr]]) {
    const m = src.match(/formHint: '([^']*)'/);
    assert.ok(m && m[1].length <= 240, `${lang} formHint ${m && m[1].length}`);
    assert.match(m[1], /FilterLogEvents/);
    assert.match(m[1], /70/);
    const c = src.match(/cardHint: '([^']*)'/)[1] + ' ' + src.match(/retentionNote: '([^']*)'/)[1];
    assert.ok(c.length <= 260, `${lang} kart ipucu ${c.length}`);
  }
});

test('kart: durum rozetine göre Başlat / Durdur / Sürdür; uçlar doğru', () => {
  assert.match(hist, /\(state === 'none' \|\| state === 'done'\) &&/);
  assert.match(hist, /\['pending', 'running', 'paused_disk', 'paused_license'\]\.includes\(state\) &&/);
  assert.match(hist, /\(state === 'stopped' \|\| state === 'error'\) &&/);
  assert.match(hist, /post\('\/stop'\)/);
  assert.match(hist, /post\('\/resume'\)/);
  assert.match(hist, /`\$\{API\}\/\$\{encodeURIComponent\(id\)\}\/history\$\{path\}`/);
  assert.match(view, /<HistoryCardLine id=\{it\.id\}/);
});

test('geriye okuma alanı 14 gün sınırını korur ve geçmiş içe aktarmayı gösterir', () => {
  assert.match(en, /lookbackHint: '0 = from the moment it is saved; at most 20160 \(14 days\)\. For anything older use Import history\.'/);
  assert.match(tr, /lookbackHint: '.*14 gün.*Geçmişi içe aktar\.'/);
  assert.match(view, /max=\{20160\}/);
});

test('TR terim standardı: Vazgeç, Sürdür; İptal/Aktif/Test/Kolon yeni metinlerde yok', () => {
  const block = tr.slice(tr.indexOf('history: {'));
  assert.match(block, /cancel: 'Vazgeç'/);
  assert.match(block, /resume: 'Sürdür'/);
  for (const bad of ['İptal', 'Aktif', "Test'", 'Test et', 'Kolon']) assert.ok(!block.includes(bad), bad);
  assert.match(hist, /t\('cwl\.history\.cancel'\)/, 'yeni pencere ortak "İptal" yerine Vazgeç kullanır');
});

test('her durum, kırpma nedeni ve duraklama metni iki dilde var', () => {
  for (const key of ['none', 'pending', 'running', 'paused_disk', 'paused_license', 'stopped', 'done', 'error', 'group_created', 'aws_retention', 'product_retention', 'first_event',
    'pauseDisk', 'pauseGuard', 'pauseRestore', 'pauseLicense', 'stageArchive', 'stageLive']) {
    assert.match(en, new RegExp(`\\b${key}: '`), `en ${key}`);
    assert.match(tr, new RegExp(`\\b${key}: '`), `tr ${key}`);
  }
});

test('pencere içindeki ipucu pencerenin üstünde çizilir (InfoHint z-index > pencere z-[100])', () => {
  // The hint uses the z-popover layer token (tailwind.config.ts), which sits above every dialog.
  assert.match(hint, /className="z-popover rounded-md/);
  const cfg = fs.readFileSync(path.join(__dirname, '..', 'tailwind.config.ts'), 'utf8');
  const z = Number((/\bpopover:\s*"(\d+)"/.exec(cfg) || [])[1]);
  assert.ok(z > 100, `InfoHint z=${z}`);
});

console.log(`${passed} tests passed`);
