// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Tickets: conversation flow (alignment by direction), evidence tab (all fields, event mapping) and list direction hint. Browserless contract tests.
 * Usage: node scripts/fix135-tickets-ui.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const ts = require('typescript');

const root = path.resolve(__dirname, '..');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');
let passed = 0;
function test(name, fn) { fn(); passed++; console.log('ok -', name); }

const thread = read('src/components/tickets/TicketThread.tsx');
const evidence = read('src/components/tickets/TicketEvidence.tsx');
const detail = read('src/components/tickets/TicketDetail.tsx');
const page = read('src/components/tickets/TicketsPage.tsx');
const dict = (loc) => read(`src/i18n/dictionaries/personTickets.${loc}.ts`);

test('yazışma: giden sağa, gelen sola, sistem ortaya; yön data özniteliğiyle de işaretli', () => {
  assert.match(thread, /className="flex justify-end" data-direction="out"/);
  assert.match(thread, /className="flex justify-start" data-direction="in"/);
  assert.match(thread, /text-center[^"]*"[^>]*data-direction="system"/);
  assert.match(thread, /data-direction="note"/);
  assert.ok(thread.includes('max-w-[70%]'));
  assert.ok(thread.includes('border-dashed') && thread.includes("t('personTickets.thread.internalNote')"), 'iç not kesik çizgili ve etiketli');
  assert.ok(/ticket-msg-\$\{m\.kind\}/.test(thread));
});

test('yazışma: başlık satırı alıcı/zaman/teslim durumu; gelen yanıtın altında sınıflama; gövde katlanır; en yeni altta', () => {
  for (const k of ['thread.sentTo', 'thread.replyFrom', 'thread.viaLink', 'thread.delivery.queued', 'thread.showFull', 'thread.summary.waiting', 'thread.summary.escalated']) {
    assert.ok(thread.includes(`personTickets.${k}`), k);
  }
  assert.ok(thread.includes('ReplyClassLine') && thread.includes('lastReply?.id === m.id && classLine'));
  assert.ok(thread.includes('el.scrollHeight') && thread.includes('[data-newest="1"]'), 'scrolls down on open, keeping the newest message header in view');
  assert.ok(thread.includes('whitespace-pre-wrap') && !thread.includes('dangerouslySetInnerHTML'), 'gövde düz metin');
  assert.ok(detail.includes('testId="ticket-summary"') && detail.includes('threadSummary('), 'durum cümlesi üstte');
});

test('eylem çubuğu panelin altında sabit; sekme içeriği kendi içinde kayar', () => {
  assert.match(detail, /shrink-0 border-t border-border[^"]*"[^>]*data-testid="ticket-actions"/);
  assert.ok(thread.includes('overflow-auto') && evidence.includes('overflow-auto'));
});

test('kanıt: her etkinlik için tüm alanlar, tam ifade, kopyala, aktivite aramasında aç, CSV, "bağlı olay yok"', () => {
  for (const k of ['dbUser', 'osUser', 'program', 'client', 'server', 'database', 'object', 'rowsAffected']) assert.ok(evidence.includes(`personTickets.ev.${k}`), k);
  assert.ok(evidence.includes("personTickets.ev.ok") && evidence.includes('personTickets.ev.failed') && evidence.includes('r.error'));
  assert.ok(evidence.includes('font-mono') && evidence.includes('whitespace-pre-wrap') && evidence.includes('ticket-ev-sql'));
  assert.ok(evidence.includes('personTickets.ev.copySql') && evidence.includes('personTickets.ev.expand'));
  assert.ok(evidence.includes('ticket-ev-open-row') && evidence.includes('ticket-ev-open-all') && evidence.includes('ticket-ev-csv'));
  assert.ok(evidence.includes('ticket-ev-count') && evidence.includes('ticket-ev-window'));
  assert.ok(evidence.includes('ticket-ev-no-linked') && evidence.includes("personTickets.ev.noLinked'"));
  assert.ok(evidence.includes('/api/v1/guardium/reports/execute'), 'gerçek olaylar aktivite aramasıyla aynı uçtan');
  assert.ok(detail.includes('ticket-evidence-all') === false && evidence.includes('ticket-evidence-all'), 'tüm satırlar bağlantısı korunur');
});

test('sözlük: yeni anahtarlar TR ve EN; "bağlı olay yok" iki dilde', () => {
  for (const loc of ['en', 'tr']) {
    const d = dict(loc);
    for (const k of ['sentTo:', 'replyFrom:', 'viaLink:', 'internalNote:', 'noLinked:', 'noLinkedHint:', 'osUser:', 'program:', 'database:', 'rowsAffected:', 'hint: {']) assert.ok(d.includes(k), `${loc} ${k}`);
  }
  assert.ok(/noLinked: "Created manually - no linked events\./.test(dict('en')));
  assert.ok(/noLinked: "Elle oluşturuldu - bağlı olay yok\./.test(dict('tr')));
});

test('liste: yön ipucu (bekleniyor / yanıt geldi / gönderilmedi), yanıt gelen satır birincil mürekkep', () => {
  assert.ok(page.includes('ticket-row-hint') && page.includes('data-direction={h.icon}'));
  for (const k of ['waiting', 'replied', 'notSent', 'escalated']) assert.ok(page.includes(`'${k}'`) && dict('en').includes(`${k}:`));
  assert.ok(page.includes("'font-semibold' : 'font-medium'") && page.includes("h.strong ? 'font-medium text-foreground'"));
});

// ---- event mapping (pure functions) ----
function load(file, deps) {
  const js = ts.transpileModule(read(file), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019 } }).outputText;
  const m = { exports: {} };
  new Function('module', 'exports', 'require', js)(m, m.exports, (id) => { if (id in deps) return deps[id]; throw new Error(id); });
  return m.exports;
}
const zi = load('src/lib/zonedInput.ts', {});
const rr = load('src/components/tickets/reportRows.ts', { '@/lib/zonedInput': zi });
const ev = load('src/components/tickets/evidenceEvents.ts', { './reportRows': rr });

test('olay eşleme: saklı satır + gerçek olay → tam ifade ve tüm alanlar; eşleşmeyen satır saklı kalır', () => {
  const stored = [
    { id: 1, time: '2026-11-30T09:49:05.000Z', server: '', db_user: 'U1', client_ip: '192.0.2.5', verb: 'DROP', object: 'HR.EMP', statement: 'DROP TABLE HR.EMP -- clip', source: 'report:x' },
    { id: 2, time: '2026-11-30T10:00:00.000Z', server: 'srv', db_user: 'U1', client_ip: '', verb: 'SELECT', object: 'A.B', statement: 'SELECT 1', source: 'row' },
  ];
  const results = [{
    'SQL Timestamp': '2026-11-30 12:49:06', 'DB User Name': 'u1', 'Client IP': '192.0.2.5', 'Server Host Name': 'DB01', 'Database Name': 'HRDB', 'SQL Verb': 'DROP',
    'Object Name': 'HR.EMP', 'Succeeded': 'FALSE', 'Full Sql': 'DROP TABLE HR.EMP -- clip and the remaining long statement', 'OS User': 'oracle', 'Source Program': 'sqlplus', 'Records Affected': '0',
  }];
  const rows = ev.matchEvents(stored, results, 'Europe/Istanbul');
  assert.equal(rows[0].kind, 'event');
  assert.equal(rows[0].sql, 'DROP TABLE HR.EMP -- clip and the remaining long statement');
  assert.deepEqual([rows[0].osUser, rows[0].program, rows[0].database, rows[0].server, rows[0].ok, rows[0].rows], ['oracle', 'sqlplus', 'HRDB', 'DB01', false, 0]);
  assert.equal(rows[1].kind, 'snapshot');
  assert.equal(rows[1].sql, 'SELECT 1');
});

test('olay eşleme: elle açılan ticket\'ın tek satırlık özeti "summary" olur (TCK-1010) ve sorgu penceresi üretmez', () => {
  const stored = [{ id: 91, time: '2026-11-30T09:49:05.922Z', server: '', db_user: 'corp/u1042', client_ip: '', verb: 'ACTIVITY', object: '', statement: 'qs122 test: DROP TABLE', source: 'report:admin' }];
  assert.equal(ev.evidenceWindows(stored).length, 0);
  const rows = ev.matchEvents(stored, [], 'UTC');
  assert.equal(rows[0].kind, 'summary');
  assert.equal(rows[0].sql, 'qs122 test: DROP TABLE');
});

test('olay eşleme: pencere hesap başına tek; aktivite bağlantısı raporu hesap ve zamanla açar; CSV formül/tırnak güvenli', () => {
  const stored = [
    { id: 1, time: '2026-11-30T09:00:00.000Z', server: 's', db_user: 'A', client_ip: '1.1.1.1', verb: 'SELECT', object: 'T', statement: 'x' },
    { id: 2, time: '2026-11-30T09:30:00.000Z', server: 's', db_user: 'A', client_ip: '1.1.1.1', verb: 'SELECT', object: 'T', statement: 'y' },
    { id: 3, time: '2026-11-30T09:10:00.000Z', server: 's', db_user: 'B', client_ip: '1.1.1.1', verb: 'SELECT', object: 'T', statement: 'z' },
  ];
  const w = ev.evidenceWindows(stored);
  assert.equal(w.length, 2);
  assert.equal(w[0].from, '2026-11-30T08:59:55.000Z');
  assert.equal(w[0].to, '2026-11-30T09:30:05.000Z');
  const href = ev.activityHref([{ time: '2026-11-30T09:00:00.000Z', dbUser: 'A' }]);
  assert.ok(href.startsWith('/reports?') && href.includes('open=T%C3%BCm+Aktivite') && href.includes('rp=db_user') && href.includes('rv=%3DA'));
  const csv = ev.evidenceCsv([{ ...ev.storedToRow(stored[0], 0), sql: '=cmd|"x"\nSELECT, 1' }]);
  assert.ok(csv.includes("\"'=cmd|\"\"x\"\"\nSELECT, 1\""));
});

test('otomasyonun grup satırı gerçek olaylara açılır (hesap + nesne + fiil + pencere); olay yoksa saklı özet kalır', () => {
  const stored = [{ id: 5, time: '2026-11-27T18:41:30.000Z', server: 'mix', db_user: 'U1', client_ip: '', verb: 'DML', object: 'QS_TEST.T1', statement: '3 × INSERT 2, DELETE 1 · db HXE', source: 'report:automation:3|from=2026-11-27T18:41:00Z' }];
  const mk = (sec, verb, obj, sql) => ({ 'SQL Timestamp': `2026-11-27 21:41:${sec}`, 'DB User Name': 'U1', 'SQL Verb': verb, 'Object Name': obj, 'Full Sql': sql, 'Server Host Name': 'mix', Succeeded: 'TRUE' });
  const results = [mk('05', 'INSERT', 'QS_TEST.T1', 'INSERT 1'), mk('10', 'INSERT', 'QS_TEST.T1', 'INSERT 2'), mk('20', 'DELETE', 'QS_TEST.T1', 'DELETE 3'), mk('25', 'SELECT', 'QS_TEST.T1', 'SELECT 4'), mk('26', 'INSERT', 'OTHER.T', 'INSERT 5'), mk('50', 'INSERT', 'QS_TEST.T1', 'late')];
  const w = ev.evidenceWindows(stored);
  assert.equal(w[0].from, '2026-11-27T18:40:55.000Z');
  const rows = ev.matchEvents(stored, results, 'Europe/Istanbul');
  assert.deepEqual(rows.map((r) => r.sql), ['DELETE 3', 'INSERT 2', 'INSERT 1'], 'en yeni önce, yalnız grubun olayları');
  assert.ok(rows.every((r) => r.kind === 'event' && r.source.includes('automation')));
  assert.equal(ev.matchEvents(stored, [], 'UTC')[0].kind, 'snapshot', 'olay bulunamazsa saklı özet');
  const old = [{ ...stored[0], source: 'report:automation:3' }];
  assert.equal(ev.evidenceWindows(old)[0].from, '2026-11-27T12:41:25.000Z', 'ilk olayı bilinmeyen eski ticket: 6 saat geriye');
});

console.log(`\n${passed} test geçti`);
