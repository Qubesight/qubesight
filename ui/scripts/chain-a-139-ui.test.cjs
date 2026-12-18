// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Browserless contract tests for the ticket loop UI (assurance chain). Real behavior is tested in the Go end-to-end tests and the browser
 * tests. Usage: node scripts/chain-a-139-ui.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const read = (p) => fs.readFileSync(path.resolve(__dirname, '..', p), 'utf8');
let passed = 0;
function test(name, fn) { fn(); passed++; console.log('ok -', name); }

const mark = read('src/components/automation/ServiceMarkButton.tsx');
const reply = read('src/app/r/[token]/page.tsx');
const detail = read('src/components/tickets/TicketDetail.tsx');
const thread = read('src/components/tickets/TicketThread.tsx');
const intent = read('src/components/orchestration/flows/CfgEditors.tsx');
const panel = read('src/components/tickets/MappingView.tsx');
const alerts = read('src/components/assurance/alerts/AlertsTab.tsx');
const settings = read('src/components/tickets/TicketSettings.tsx');

test('uygulama hesabı düğmesi: tek uç, geri alma aynı yerden, roller (DBA ve denetçi yok, erişim yöneticisi yalnız hesap adıyla)', () => {
  assert.match(mark, /'\/api\/v1\/assurance\/identity\/service-mark'/);
  assert.match(mark, /undo/);
  assert.match(mark, /if \(role === 'access_manager'\) return source === 'account';/);
  assert.match(mark, /return role === 'admin' \|\| role === 'analyst';/);
  assert.match(mark, /<InfoHint text=\{t\('serviceMark\.info'\)\} \/>/, 'açıklama (i) altında');
});

test('düğme alarm penceresinde, ticket başlığında ve eşleme satırında', () => {
  assert.match(alerts, /<ServiceMarkButton key=\{a\.id\} source="alert"/);
  assert.match(detail, /<ServiceMarkButton key=\{tk\.id\} source="ticket"/);
  assert.match(panel, /<ServiceMarkButton source="account" dbUser=\{a\.db_user\}/);
});

test('yanıt sayfası: hazır yanıt yalnız kişiye, görev tek satır ve 120 karakter, metinler React metni (HTML yok)', () => {
  assert.match(reply, /setOfferExpected\(j\.expected_choice === true && j\.audience !== 'manager'\)/);
  assert.match(reply, /const TASK_MAX = 120;/);
  assert.match(reply, /replace\(\/\[\\r\\n\]\/g, ' '\)/);
  assert.match(reply, /payload\.choice = 'expected'/);
  assert.ok(!/dangerouslySetInnerHTML/.test(reply), 'yanıt sayfası HTML çizmez');
  assert.match(reply, /credentials: 'omit'/);
  assert.match(reply, /reply\.managerIntro/);
});

test('ticket: teslim satırı (i) ipuçlu, yanıtsız ve yeni sistem notları çevrilir', () => {
  assert.match(detail, /testId="ticket-delivery"/);
  assert.match(detail, /personTickets\.deliveryLine\.info/);
  for (const k of ['manager_replied', 'auto_closed', 'unanswered']) assert.ok(thread.includes(`'${k}'`), k);
});

test('niyet formu: otomatik kapatma anahtarı (i) ipuçlu; ayarlarda yanıtsız süresi', () => {
  assert.match(intent, /automation\.intent\.autoClose\.info/);
  assert.match(intent, /auto_close_expected: b/);
  assert.match(settings, /unanswered_after_days/);
});

test('sözlükler: TR/EN aynı anahtarlar', () => {
  const en = read('src/i18n/dictionaries/personTickets.en.ts');
  const tr = read('src/i18n/dictionaries/personTickets.tr.ts');
  for (const k of ['managerTitle', 'managerIntro', 'expected:', 'taskHint', 'answerOptional', 'deliveryLine', 'manager_replied', 'auto_closed']) {
    assert.ok(en.includes(k) && tr.includes(k), k);
  }
  const aen = read('src/i18n/dictionaries/automation.en.ts');
  const atr = read('src/i18n/dictionaries/automation.tr.ts');
  for (const k of ['serviceMark', 'autoClose']) assert.ok(aen.includes(k) && atr.includes(k), k);
});

console.log(`${passed} tests passed`);
