// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* External provider refusal (2.0.140, lab round 8 F1): the assistant answers with the local model and says so, with the reason, in both languages;
 * the provider screen shows the active provider as failing with the vendor's message and the time.
 * Usage: node scripts/provider-fallback-ui.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const root = path.resolve(__dirname, '..');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');
let passed = 0;
function test(name, fn) { try { fn(); passed++; console.log(`PASS ${name}`); } catch (e) { console.log(`FAIL ${name}\n  ${e && e.message}`); process.exitCode = 1; } }

test('notice component: server sentence in the UI language plus an (i) hint, no text wall', () => {
  const s = read('src/components/assistant/ProviderFallbackNotice.tsx');
  assert.ok(s.includes("locale === 'en' ? fallback.en : fallback.tr"), 'sentence not chosen by language');
  assert.ok(s.includes("<InfoHint text={t('assistant.fallback.hint')}"), 'hint missing');
  assert.ok(s.includes('size="xs"'), 'one small line expected');
});

test('Ask tab and AI report builder show the notice instead of a bare warning span', () => {
  for (const f of ['src/components/reports/AssistantAsk.tsx', 'src/components/reports/AIReportBuilder.tsx']) {
    const s = read(f);
    assert.ok(s.includes('<ProviderFallbackNotice fallback={res.llm.fallback}'), `${f}: notice not used`);
    assert.ok(s.includes('fallback_reason?: Loc'), `${f}: reason type`);
    assert.ok(!/text-warning">\{L\(res\.llm\.fallback\)\}/.test(s), `${f}: old bare span still there`);
  }
});

test('provider screen: failing badge on the active row, vendor message and time in a danger notice', () => {
  const p = read('src/components/threats/LLMProvidersPanel.tsx');
  assert.ok(p.includes("p.active && st?.failing && <StatusBadge tone=\"danger\" label={t('assistant.llm.failingBadge')}"), 'badge');
  assert.ok(p.includes("assistant.llm.failingNotice', { at: fmtDateTime(st.last_error_at), vendor: st.last_error_vendor"), 'notice text');
  assert.ok(p.includes("tone={st.failing ? 'danger' : 'warn'}"), 'tone');
});

test('provider row: a passed test is not green while the active provider is failing (2.0.140 small fixes, F8)', () => {
  const p = read('src/components/threats/LLMProvidersPanel.tsx');
  assert.ok(p.includes('tone={testBadgeTone(p, st)}'), 'badge tone not decided by the failing state');
  const m = p.match(/function testIsStale[\s\S]*?\n}\n/);
  assert.ok(m, 'helper missing');
  assert.ok(m[0].includes('p.active') && m[0].includes('st?.failing') && m[0].includes('p.last_test_ok'), 'helper must need active + failing + passed test');
  assert.ok(/if \(testIsStale\(p, st\)\) return 'warn'/.test(p), 'stale test must be a warning, not ok');
  for (const f of ['assistant.tr.ts', 'assistant.en.ts']) assert.ok(read(`src/i18n/dictionaries/${f}`).includes('testOKStale:'), `${f}: testOKStale`);
});

test('texts exist in TR and EN and name the local model / the reason', () => {
  for (const f of ['assistant.tr.ts', 'assistant.en.ts']) {
    const d = read(`src/i18n/dictionaries/${f}`);
    for (const k of ['failingBadge', 'failingNotice', 'hint']) assert.ok(new RegExp(`${k}: '`).test(d), `${f}: ${k}`);
  }
  assert.ok(/yerel model yanıtladı/.test(read('src/i18n/dictionaries/assistant.tr.ts')));
  assert.ok(/answered/.test(read('src/i18n/dictionaries/assistant.en.ts')));
});

console.log(`\n${passed}/5 passed`);
