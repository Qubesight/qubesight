// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* UI fixes. Browserless contract tests:
 *  1. The data sources table has a fixed layout (table-fixed), a sticky action column and explicit column widths
 *  2. The language label of the text sent by email in a person ticket (dictionary keys in both languages)
 *  5. An unreachable data source is in its own group, not under "Setup required"
 * Usage: node scripts/fix131-ui.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const ts = require('typescript');

const root = path.resolve(__dirname, '..');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');
let passed = 0;
function test(name, fn) {
  try { fn(); passed++; console.log(`PASS ${name}`); } catch (e) { console.log(`FAIL ${name}\n  ${e && e.message}`); process.exitCode = 1; }
}
const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-fix131-'));
function load(rel) {
  const out = path.join(tmp, rel.replace(/[\\/]/g, '_').replace(/\.tsx?$/, '.js'));
  if (!fs.existsSync(out)) {
    const js = ts.transpileModule(read(rel), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019 } }).outputText.replace(/require\(["']\.\/(\w+)["']\)/g, (_m, n) => `require(${JSON.stringify(path.join(tmp, 'src_lib_' + n + '.js'))})`);
    fs.writeFileSync(out, js);
  }
  return require(out);
}
load('src/lib/enText.ts');
const maskingView = load('src/lib/maskingView.ts');
const dict = (name, lang) => load(`src/i18n/dictionaries/${name}.${lang}.ts`).default;

test('1. Data sources table stays compact: shared DataTable, truncating server cell, trailing actions, no forced min width', () => {
  const s = read('src/components/assurance/sensitive/DataSourcesTab.tsx');
  // The UI 85 redesign moved the table to the shared DataTable: actions sit in its trailing cell (one visible action + the row menu)
  // and the server cell truncates with a tooltip, so the table fits 1280 px without a horizontal page scroll.
  assert.match(s, /<DataTable/);
  assert.match(s, /rowActions=/);
  assert.ok(s.includes('data-testid="source-server-cell"') && s.includes('truncate'), 'server cell truncates');
  assert.ok(!/minWidth=\{\d+\}/.test(s), 'no forced minimum table width');
  assert.ok(!s.includes('max-w-[230px]'), 'old fixed max widths are gone');
  const sh = read('src/components/assurance/shared.tsx');
  assert.match(sh, /table-fixed/);
});

test('2. Ticket thread tags the language of the mailed text; dictionaries have both languages', () => {
  const s = read('src/components/tickets/TicketThread.tsx'); // the conversation flow moved to TicketThread.tsx
  assert.match(s, /data-testid="ticket-msg-lang"/);
  for (const l of ['en', 'tr']) {
    const t = dict('personTickets', l).personTickets.thread;
    assert.ok(t.sentIn.includes('{lang}') && t.langTr && t.langEn, l);
  }
});

test('5. Unreachable sources are split from "Needs setup"', () => {
  const caps = [
    { available: false, state: 'unreachable', target_id: 'a' },
    { available: false, state: 'unsupported_method', target_id: 'b' },
    { available: false, state: 'none', target_id: 'c' },
    { available: true, state: 'ready', target_id: 'd' },
  ];
  assert.deepEqual(maskingView.needsSetupCaps(caps).map((c) => c.target_id), ['b']);
  assert.deepEqual(maskingView.unreachableCaps(caps).map((c) => c.target_id), ['a']);
  for (const l of ['en', 'tr']) assert.ok(dict('masking', l).masking.unreachable.title, l);
  assert.match(read('src/components/assurance/sensitive/MaskingTab.tsx'), /data-testid="masking-unreachable"/);
});

test('6. The pre-login spinner text waits for the language choice (no Turkish flash in the English UI)', () => {
  const s = read('src/components/AppShell.tsx');
  assert.match(s, /mounted \? t\('miscUi\.appShell\.verifyingSession'\)/);
});

test('7. Community lock texts: Enterprise feature wording, no raw capability ids, badge not uppercased in Turkish', () => {
  for (const l of ['en', 'tr']) {
    const m = dict('miscUi', l).miscUi.capGuard;
    assert.ok(!m.disabledMessage.includes('{cap}'), l + ' disabledMessage shows a raw capability id');
    assert.ok(m.enterpriseMessage.includes('Enterprise'), l);
    assert.ok(dict('hubs', l).hubs.blocked.community.includes('Enterprise'), l);
  }
  assert.match(dict('edition', 'en').edition.lockBody, /is an Enterprise feature/);
  assert.match(dict('edition', 'tr').edition.lockBody, /Enterprise özelliğidir/);
  const bad = /part of the Enterprise edition|require the Enterprise edition|Enterprise sürümündedir/;
  for (const f of ['siem', 'edition', 'aichat']) for (const l of ['en', 'tr']) assert.ok(!bad.test(fs.readFileSync(path.join(root, `src/i18n/dictionaries/${f}.${l}.ts`), 'utf8')), `${f}.${l}`);
  assert.match(read('src/components/edition/EnterpriseLock.tsx'), /<span lang="en"/);
  assert.match(read('src/components/CapabilityRouteGuard.tsx'), /lockKeys\('capability', community, 'page'\)/);
  assert.match(read('src/lib/nav.ts'), /if \(community\) return \{ title: 'edition\.lockTitle'/);
  assert.match(read('src/components/shell/HubShell.tsx'), /lockKeys\(/);
  assert.match(read('src/lib/nav.ts'), /hubs\.blocked\.community/);
});

test('8. Automations lock card is still chosen when the 501 text says Enterprise feature', () => {
  const s = read('src/components/orchestration/flows/FlowsScreen.tsx');
  const m = /const locked = (\/[^\n]*?\/i)\.test\(autoApi\.error\)/.exec(s);
  assert.ok(m, 'locked regex');
  const re = new RegExp(m[1].slice(1, -2), 'i');
  assert.ok(re.test('Enterprise feature: not available in this installation'));
  assert.ok(re.test('Enterprise özelliği: bu kurulumda kullanılamıyor'));
});

console.log(`${passed} passed`);
