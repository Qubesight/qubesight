// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Browserless contract tests: application account -> needs-mapping row leaves at once (optimistic + server truth), the badge shares the list,
 * Decision Center rows arrive one by one and refetch after every change, closing reason is translated. Real behavior: Go tests + browser pass.
 * Usage: node scripts/mapping-settle-139.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const read = (p) => fs.readFileSync(path.resolve(__dirname, '..', p), 'utf8');
let passed = 0;
function test(name, fn) { fn(); passed++; console.log('ok -', name); }

const mapping = read('src/components/tickets/MappingView.tsx');
const page = read('src/components/tickets/TicketsPage.tsx');
const mark = read('src/components/automation/ServiceMarkButton.tsx');
const hook = read('src/lib/useDecisionCounts.ts');
const center = read('src/components/decisions/DecisionCenter.tsx');
const api = read('src/lib/api.ts');
const types = read('src/components/tickets/types.ts');

test('mark removes the row optimistically, then reads the server list; failure reads it again', () => {
  assert.match(mark, /p\.onOptimistic\?\.\(undo\)/);
  assert.match(mark, /rolled back/);
  assert.match(mapping, /onOptimistic=\{\(undo\) => onMarkStarted\(a, undo\)\}/);
  assert.match(mapping, /api\.setData\(/);
  assert.match(mapping, /onChanged=\{\(\) => void api\.reload\(\)\}/);
  assert.ok(/x\.db_user\.toLowerCase\(\) === a\.db_user\.toLowerCase\(\)/.test(mapping), 'all rule rows of the account and server leave');
});

test('the tab badge and the view share one list (badge drops in the same render)', () => {
  assert.match(page, /<MappingView api=\{need\} \/>/);
  assert.match(page, /need\.data\?\.accounts\?\.length/);
  assert.ok(!/useApi/.test(mapping.replace(/UseApi/g, '')), 'the view does not fetch a second copy');
});

test('texts: settled toast and undo hint in TR and EN; closing reason translated', () => {
  for (const l of ['tr', 'en']) {
    const d = read(`src/i18n/dictionaries/automation.${l}.ts`);
    assert.ok(d.includes('settled:') && d.includes('undoHint:'), l);
    assert.ok(read(`src/i18n/dictionaries/personTickets.${l}.ts`).includes('app_account:'), l);
  }
  assert.match(read('src/i18n/dictionaries/personTickets.tr.ts'), /DB kullanıcısı uygulama hesabı olarak belirlendi/);
  assert.match(read('src/i18n/dictionaries/personTickets.en.ts'), /DB user was identified as an application account/);
  assert.match(types, /why === 'app_account' \? t\('personTickets\.why\.app_account'\)/);
  assert.ok(read('src/components/tickets/TicketThread.tsx').includes('whyText(t, tk.closed_why)') && read('src/components/tickets/TicketDetail.tsx').includes('whyText(t, tk.closed_why)'));
  assert.ok(!/ilke/.test(read('src/i18n/dictionaries/automation.tr.ts').split('serviceMark')[1] || ''), 'say politika, not ilke');
});

test('Decision Center: one request per source, rows as they arrive, skeleton per pending row', () => {
  assert.match(hook, /INBOX_URL = '\/api\/v1\/ai\/inbox\?source='/);
  assert.match(hook, /Promise\.all\(sources\.map\(\(s\) => fetchOne\(s, gen\)\)\)/);
  assert.match(hook, /gen !== seq\.current\) return/);
  assert.match(center, /decisions-pending/);
  assert.match(center, /counts\.pending\.length/);
  assert.ok(!/counts\.loading \|\| live\.loading/.test(center), 'the briefing list does not block the counts');
});

test('every successful change refetches the counters (event + debounce), total is the sum of the rows', () => {
  assert.match(api, /DATA_CHANGED_EVENT = 'qs:data-changed'/);
  assert.match(api, /invalidateRelatedCache\(url\);[\s\S]{0,260}dispatchEvent\(new Event\(DATA_CHANGED_EVENT\)\)/);
  assert.match(hook, /addEventListener\(DATA_CHANGED_EVENT, onChange\)/);
  assert.match(hook, /items\.reduce\(\(n, x\) => n \+ \(x\.unknown \? 0 : x\.count\), 0\)/);
});

console.log(`${passed} tests passed`);
