// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* R12-1 (2.0.140): a rule-based answer in the Ask dialog carries the rule-based mark (badge + note, same wording as the report builder),
 * the plan is not called "the model's", and the wait is not shown as model time. Usage: node scripts/ask-rule-mark.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const root = path.resolve(__dirname, '..');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');
let passed = 0;
function test(name, fn) { try { fn(); passed++; console.log(`PASS ${name}`); } catch (e) { console.log(`FAIL ${name}\n  ${e && e.message}`); process.exitCode = 1; } }

const ask = read('src/components/reports/AssistantAsk.tsx');

test('Ask reads rule_based / rule_requested and shows badge + the builder note keys', () => {
  assert.ok(/rule_based\?: boolean/.test(ask) && /rule_requested\?: boolean/.test(ask));
  assert.ok(ask.includes('data-testid="ask-rulebased"'));
  for (const k of ['aiBuilder.ruleBadge', 'aiBuilder.ruleRequested', 'aiBuilder.ruleRequestedNote', 'aiBuilder.ruleBased', 'aiBuilder.ruleBasedNote']) assert.ok(ask.includes(k), k);
  assert.ok(ask.includes('<StatusBadge tone="warn"'));
});

test('Ask: plan title and time line are not "model" for a rule-based answer', () => {
  assert.ok(ask.includes("res.rule_based ? 'assistant.ask.planRule' : 'assistant.ask.plan'"));
  assert.ok(ask.includes("res.rule_based ? 'assistant.ask.tookRule' : 'assistant.ask.took'"));
});

test('texts exist in TR and EN and carry no "model" for the rule-based variants', () => {
  for (const l of ['tr', 'en']) {
    const a = read(`src/i18n/dictionaries/assistant.${l}.ts`);
    const planRule = /planRule: ['"](.*)['"],/.exec(a)[1];
    const tookRule = /tookRule: ['"](.*)['"],/.exec(a)[1];
    assert.ok(planRule && tookRule);
    assert.ok(!/model/i.test(planRule) && !/model/i.test(tookRule), `${l}: model word`);
    assert.ok(/ruleBadge: '/.test(read(`src/i18n/dictionaries/aiBuilder.${l}.ts`)), `${l}: ruleBadge`);
  }
  assert.ok(/ruleBadge: 'Kural tabanlı'/.test(read('src/i18n/dictionaries/aiBuilder.tr.ts')));
  assert.ok(/waiting \{llm\}/.test(read('src/i18n/dictionaries/assistant.en.ts')) && /bekleme \{llm\}/.test(read('src/i18n/dictionaries/assistant.tr.ts')));
});

test('every place that shows an assistant answer marks a rule-based one', () => {
  assert.ok(read('src/components/reports/AIReportBuilder.tsx').includes('res.rule_based'));
  assert.ok(read('src/components/assurance/alerts/AlertExplainBox.tsx').includes("res.mode === 'rule_based'"));
  assert.ok(read('src/components/assurance/audit/compliance/Results.tsx').includes("s.source === 'ai'"));
  assert.ok(read('src/components/dashboards/InvestigatePanel.tsx').includes("ai.llm.source === 'rule'"));
  assert.ok(read('src/components/tickets/TicketThread.tsx').includes("tk.ai_source !== 'rules'"));
});

console.log(`\n${passed}/4 passed`);
