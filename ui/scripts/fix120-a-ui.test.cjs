// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Ticket / Account directory / AI center UI contracts (browserless).
 * Usage: node scripts/fix120-a-ui.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const root = path.resolve(__dirname, '..');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');
let passed = 0;
function test(name, fn) { try { fn(); passed++; console.log(`PASS ${name}`); } catch (e) { console.log(`FAIL ${name}\n  ${e && e.message}`); process.exitCode = 1; } }

test('eşlenmemiş hesaplar: arama + sayfalama var, 50 ile kesilmiyor', () => {
  const s = read('src/components/assurance/identity/AccountDirectoryTab.tsx');
  assert.ok(!s.includes('unmapped?limit=50'), 'sabit limit=50 duruyor');
  for (const id of ['unmapped-search', 'unmapped-prev', 'unmapped-next', 'unmapped-range']) assert.ok(s.includes(id), id);
  assert.ok(s.includes('offset: upage * UN_PAGE') && s.includes('q: duq'));
});

test('SMTP yok mesajı: plan penceresi ve ticket aynı sözlük anahtarını ve ayar bağlantısını kullanır', () => {
  const plan = read('src/components/tickets/PersonTicketPlanDialog.tsx');
  const det = read('src/components/tickets/TicketDetail.tsx');
  for (const [n, src] of [['plan', plan], ['detail', det]]) {
    assert.ok(src.includes("t('personTickets.mail.missing')"), `${n}: ortak mesaj yok`);
    assert.ok(src.includes("t('personTickets.mail.settingsLink')"), `${n}: ayar bağlantısı yok`);
  }
  assert.ok(!read('src/i18n/dictionaries/personTickets.en.ts').includes('mailOff'));
});

test('kanıt satırı: kesildiğinde "N / M" ve tüm satırlara bağlantı', () => {
  const det = read('src/components/tickets/TicketDetail.tsx') + read('src/components/tickets/TicketEvidence.tsx'); // the evidence tab lives in TicketEvidence.tsx
  assert.ok(det.includes('personTickets.ev.showing') && det.includes('evidence_total') && det.includes('ticket-evidence-all'));
  for (const loc of ['en', 'tr']) assert.ok(read(`src/i18n/dictionaries/personTickets.${loc}.ts`).includes('showing:'));
});


// ---- scope from report rows: real event time ----
const ts = require('typescript');
function loadReportRows() {
  const src = read('src/components/tickets/reportRows.ts');
  const outJs = ts.transpileModule(src, { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019 } }).outputText;
  const zi = ts.transpileModule(read('src/lib/zonedInput.ts'), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019 } }).outputText;
  const zm = { exports: {} };
  new Function('module', 'exports', 'require', zi)(zm, zm.exports, () => ({}));
  const m = { exports: {} };
  new Function('module', 'exports', 'require', outJs)(m, m.exports, (id) => { if (id === '@/lib/zonedInput') return zm.exports; throw new Error(id); });
  return m.exports;
}
const { reportRowsToScope, eventTimeISO } = loadReportRows();

test('rapor zamanı gösterim dilimindeki duvar saatidir: gerçek UTC anına çevrilir (şimdiye düşmez)', () => {
  assert.equal(eventTimeISO('2026-11-27 21:41:53', 'Europe/Istanbul'), '2026-11-27T18:41:53.000Z');
  assert.equal(eventTimeISO('2026-11-27 18:41:53', 'UTC'), '2026-11-27T18:41:53.000Z');
  assert.equal(eventTimeISO('2026-11-27T18:41:53Z', 'Europe/Istanbul'), '2026-11-27T18:41:53.000Z');
  assert.equal(eventTimeISO('2026-11-27 21:41:53+03:00', 'UTC'), '2026-11-27T18:41:53.000Z');
  assert.equal(eventTimeISO('', 'UTC'), '');
  assert.equal(eventTimeISO('27.11.2026 21:41', 'UTC'), '', 'ayrıştırılamayan zaman uydurulmaz');
});

test('26 rapor satırının 26\'sı gerçek zamanıyla kapsama girer; zamansız satır zamansız gider', () => {
  const rows = [];
  for (let i = 0; i < 26; i++) rows.push({ Timestamp: `2026-11-27 21:41:${String(i).padStart(2, '0')}`, 'DB User Name': 'U1', 'Server IP': '192.0.2.1', 'SQL Verb': 'DROP', 'Object Name': `HR.T_${i % 8}`, 'Full Sql': 'DROP TABLE x' });
  rows.push({ 'DB User Name': 'U1', 'SQL Verb': 'GRANT' }, { Timestamp: '2026-11-27 21:41:00', 'DB User Name': '' });
  const { rows: out, timeUnknown } = reportRowsToScope(rows, 'Europe/Istanbul');
  assert.equal(out.length, 27);
  assert.equal(timeUnknown, 1);
  assert.equal(out[0].time, '2026-11-27T18:41:00.000Z');
  assert.ok(!('time' in out[26]), 'zamansız satırda time alanı olmamalı');
  assert.ok(out.slice(0, 26).every((r) => r.time && !r.time.startsWith(new Date().toISOString().slice(0, 10))));
});

test('reports/page.tsx kapsamı yardımcıdan kurar (yerel zaman ayrıştırma yok)', () => {
  const s = read('src/app/reports/page.tsx');
  assert.ok(s.includes('reportRowsToScope(guardiumResults, getActiveTimeZone())'));
  assert.ok(!s.includes("v.replace(' ', 'T') + 'Z'"));
});

console.log(`${passed} test geçti`);
