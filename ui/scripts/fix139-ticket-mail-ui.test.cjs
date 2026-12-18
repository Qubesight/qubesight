// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Ticket e-mail: {{events}} / {{event_count}} variables, plan preview, display as sent in the correspondence, SQL policy setting.
 * Browserless contract tests. Usage: node scripts/fix139-ticket-mail-ui.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const ts = require('typescript');

const root = path.resolve(__dirname, '..');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');
let passed = 0;
function test(name, fn) { fn(); passed++; console.log('ok -', name); }

// Compile types.ts and really run the pure helper.
const typesSrc = read('src/components/tickets/types.ts');
const js = ts.transpileModule(typesSrc, { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 } }).outputText;
const mod = { exports: {} };
new Function('module', 'exports', 'require', js)(mod, mod.exports, () => ({}));
const { expandMailVars, VAR_EVENTS, VAR_EVENT_COUNT } = mod.exports;

test('expandMailVars: ilk {{events}} liste olur, sonrakiler atılır; {{event_count}} sayı olur; değişkensiz metin aynen', () => {
  assert.equal(VAR_EVENTS, '{{events}}');
  assert.equal(VAR_EVENT_COUNT, '{{event_count}}');
  assert.equal(expandMailVars('A\n{{events}}\nB ({{event_count}})', 'LIST', 7), 'A\nLIST\nB (7)');
  assert.equal(expandMailVars('{{events}}{{events}}', 'L', 1), 'L');
  assert.equal(expandMailVars('eski metin', 'L', 3), 'eski metin');
  assert.equal(expandMailVars('x {{events}}', undefined, 3), 'x {{events}}', 'liste yoksa değişken olduğu gibi kalır');
});

test('plan: değişken ipucu (i), politika satırı ve önizleme düz metin', () => {
  const d = read('src/components/tickets/PersonTicketPlanDialog.tsx');
  assert.ok(d.includes("info={t('personTickets.plan.vars')}"));
  assert.ok(d.includes('data-testid="ticket-plan-sql-policy"') && d.includes('personTickets.plan.sqlPolicy.'));
  assert.ok(d.includes('data-testid="ticket-plan-preview"') && d.includes('expandMailVars(items[cur.key].text, cur.events_text, cur.evidence_total)'));
  assert.ok(!d.includes('dangerouslySetInnerHTML'));
});

test('yazışma: giden ileti değişkeni postadaki listeyle gösterir; yükseltme SQL\'siz', () => {
  const th = read('src/components/tickets/TicketThread.tsx');
  assert.ok(th.includes("m.kind === 'escalation' ? eventsTextNoSql : eventsText"));
  assert.ok(read('src/components/tickets/TicketDetail.tsx').includes('eventsText={d.events_text} eventsTextNoSql={d.events_text_no_sql}'));
});

test('ayar: SQL politikası seçimi (Akıllı varsayılan), (i) ipucu, şu an geçerli olan yazılır; EN+TR', () => {
  const s = read('src/components/tickets/TicketSettings.tsx');
  assert.ok(s.includes("info={t('personTickets.settings.sqlPolicy.info')}") && s.includes("form.mail_sql_policy || 'smart'") && s.includes('ticket-sql-policy-applies'));
  for (const loc of ['en', 'tr']) {
    const dict = read(`src/i18n/dictionaries/personTickets.${loc}.ts`);
    for (const k of ['vars:', 'preview:', 'previewNote:', 'applies:', 'appliesOff:', 'strict:', 'smart:', 'open:', 'off:']) assert.ok(dict.includes(k), `${loc} ${k}`);
    assert.ok(dict.includes('{{events}}') && dict.includes('{{event_count}}'), `${loc} değişken adları`);
  }
});

console.log(`\n${passed} test geçti`);
