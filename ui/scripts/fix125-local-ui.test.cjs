// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Local model test UI contracts (browserless).
 * Usage: node scripts/fix125-local-ui.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const ts = require('typescript');
const root = path.resolve(__dirname, '..');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');
let passed = 0;
function test(name, fn) { try { fn(); passed++; console.log(`PASS ${name}`); } catch (e) { console.log(`FAIL ${name}\n  ${e && e.message}`); process.exitCode = 1; } }
function load(p) {
  const out = ts.transpileModule(read(p), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019 } }).outputText;
  const m = { exports: {} };
  new Function('module', 'exports', 'require', out)(m, m.exports, () => ({}));
  return m.exports;
}
const flat = (o, pre = '', out = {}) => { for (const [k, v] of Object.entries(o)) { const key = pre ? `${pre}.${k}` : k; if (v && typeof v === 'object') flat(v, key, out); else out[key] = String(v); } return out; };
const dict = (n) => [flat(load(`src/i18n/dictionaries/${n}.tr.ts`).default), flat(load(`src/i18n/dictionaries/${n}.en.ts`).default)];

test('L5: Vazgeçildikten sonra eski sonuç temizlenir ve "Vazgeçildi." satırı gösterilir (builder ve Soru sor)', () => {
  const b = read('src/components/reports/AIReportBuilder.tsx');
  assert.ok(b.includes('if (o.cancelled) { setRes(null); setCancelled(true); return; }'), 'builder clears result');
  assert.ok(b.includes('data-testid="aib-cancelled"') && b.includes("t('aiBuilder.cancelledLine')"));
  const a = read('src/components/reports/AssistantAsk.tsx');
  assert.ok(a.includes('if (o.cancelled) { setRes(null); setCancelled(true); return; }') && a.includes('data-testid="ask-cancelled"'));
  const [tr, en] = dict('aiBuilder');
  assert.equal(tr['aiBuilder.cancelledLine'], 'Vazgeçildi.');
  assert.equal(en['aiBuilder.cancelledLine'], 'Cancelled.');
});

test('L6: Vazgeç basılınca bildirim "vazgeçiliyor…" der ve düğmeleri gizler', () => {
  const n = read('src/components/ui/LocalModelNotice.tsx');
  assert.ok(n.includes('setCancelling(true)') && n.includes("t('aiJob.cancelling')") && n.includes('!cancelling'));
  const [tr, en] = dict('aiJob');
  assert.ok(tr['aiJob.cancelling'].includes('vazgeçiliyor') && en['aiJob.cancelling'].includes('cancelling'));
});

test('L7: yenileme sürerken eski "asistan meşgul" notu alarm kutusunda görünmez', () => {
  const s = read('src/components/assurance/alerts/AlertExplainBox.tsx');
  assert.ok(s.includes("{!busy && (note || res.mode === 'rule_based') && <p"));
});

test('L8: kullanıcı "kural tabanlı şimdi" dediyse metin isteğe bağlıdır ("Hiçbir model yanıt vermedi" değil)', () => {
  const b = read('src/components/reports/AIReportBuilder.tsx');
  assert.ok(b.includes("res.rule_requested ? 'aiBuilder.ruleRequested' : 'aiBuilder.ruleBased'") && b.includes('rule_requested?: boolean'));
  const [tr, en] = dict('aiBuilder');
  assert.equal(tr['aiBuilder.ruleRequested'], 'Kural tabanlı sonuç (isteğiniz üzerine)');
  assert.ok(!tr['aiBuilder.ruleRequestedNote'].includes('Hiçbir model yanıt vermedi'));
  assert.equal(en['aiBuilder.ruleRequested'], 'Rule-based result (as you asked)');
});

test('L1/L9: sıra ve uyandırma metinleri TR + EN var', () => {
  const [tr, en] = dict('aiJob');
  for (const k of ['aiJob.queued', 'aiJob.waking']) assert.ok(tr[k] && en[k], k);
  assert.ok(tr['aiJob.waking'].startsWith('Model uyandırılıyor'));
  const n = read('src/components/ui/LocalModelNotice.tsx');
  assert.ok(n.includes("job?.state === 'waking'"));
  // R10-2: the warm-up state has its own text in both languages
  assert.ok(tr['aiJob.warming'] && en['aiJob.warming'] && tr['aiJob.warming'].startsWith('Model ısınıyor') && en['aiJob.warming'].includes('warming up'));
  assert.ok(n.includes("job?.state === 'warming'"));
});

// 2.0.140 R11-1 / R11-2
test('R11-2: the warm-up text promises no number, TR + EN; the provider hint says the same', () => {
  const [tr, en] = dict('aiJob');
  for (const k of ['aiJob.warming', 'aiJob.ruleBased']) assert.ok(tr[k] && en[k], k);
  assert.ok(!/bir dakika|1 dakika/.test(tr['aiJob.warming']) && !/a minute/.test(en['aiJob.warming']), 'no minute promise');
  assert.ok(tr['aiJob.warming'].includes('birkaç dakika') && en['aiJob.warming'].includes('a couple of minutes'));
  const [atr, aen] = dict('assistant');
  assert.ok(!/yaklaşık 1 dakika/.test(atr['assistant.llm.localSpeedHint']) && !/about a minute/.test(aen['assistant.llm.localSpeedHint']));
  assert.ok(atr['assistant.llm.localSpeedHint'].includes('birkaç dakika') && aen['assistant.llm.localSpeedHint'].includes('a couple of minutes'));
  assert.ok(tr['aiJob.ruleBased'].startsWith('Kural tabanlı sonuç hazırlanıyor') && en['aiJob.ruleBased'].startsWith('Preparing the rule-based result'));
});

test('R11-1: the click switches the notice text at once; every place with a rule-based result wires the button, the others do not offer it', () => {
  const n = read('src/components/ui/LocalModelNotice.tsx');
  assert.ok(n.includes('setRuleAsked(true)') && n.includes("job?.state === 'rule'") && n.includes("phase !== 'rule'"));
  const u = read('src/lib/useAIJob.ts');
  assert.ok(u.includes("nj.state === 'rule'") && u.includes('onJob(nj)'));
  // places with a rule-based result (Ask, report builder, alert explanation, ticket assessment) pass the job's ruleNow; the compliance summary has its own endpoint
  for (const f of ['reports/AssistantAsk', 'reports/AIReportBuilder', 'assurance/alerts/AlertExplainBox', 'tickets/TicketDetail']) {
    assert.ok(read(`src/components/${f}.tsx`).includes('onRuleNow={aj.job ? () => void aj.ruleNow() : undefined}'), f);
  }
  assert.ok(read('src/components/assurance/audit/ComplianceTab.tsx').includes('rule-summary') && read('src/components/assurance/audit/ComplianceTab.tsx').includes('onRuleNow={mine ? onRule : undefined}'));
  // places without a rule-based result never show the button
  for (const f of ['dashboards/InvestigatePanel', 'assurance/sensitive/AIReviewTab', 'assistant/OrgInstructionsPanel']) {
    const src = read(`src/components/${f}.tsx`);
    assert.ok(src.includes('<LocalModelNotice') && !src.includes('onRuleNow'), f);
  }
});

test('L2: Investigate kural tabanlı değerlendirme kaynağı gösterilir', () => {
  const p = read('src/components/dashboards/InvestigatePanel.tsx');
  assert.ok(p.includes("ai.llm.source === 'rule' ? t('inv.ruleBased')"));
  const [tr, en] = dict('investigate');
  assert.equal(tr['inv.ruleBased'], 'kural tabanlı');
  assert.equal(en['inv.ruleBased'], 'rule-based');
});

console.log(`${passed} passed`);
