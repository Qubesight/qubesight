// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Defect regressions found in impact testing. Browserless: pure functions are really executed
 * (agent note view, Markdown rendering via react-dom/server), components are checked with a source contract.
 * Usage: node scripts/fix139-lab-defects-ui.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { createRequire } = require('node:module');
const ts = require('typescript');

const UI = path.resolve(__dirname, '..');
const read = (rel) => fs.readFileSync(path.join(UI, rel), 'utf8');
const uiRequire = createRequire(path.join(UI, 'package.json'));
let passed = 0;
function test(name, fn) { fn(); passed++; console.log('ok -', name); }

// Compiles the TS/TSX module to CommonJS and runs it by requiring from ui/node_modules.
const load = (rel) => {
  const out = ts.transpileModule(read(rel), {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019, jsx: ts.JsxEmit.React, esModuleInterop: true },
  }).outputText;
  const mod = { exports: {} };
  const req = (id) => {
    if (!id.startsWith('@/')) return uiRequire(id);
    const base = 'src/' + id.slice(2);
    return load(['.ts', '.tsx'].map((x) => base + x).find((f) => fs.existsSync(path.join(UI, f))));
  };
  new Function('require', 'module', 'exports', out)(req, mod, mod.exports);
  return mod.exports;
};

// --- agent note and run summary are rendered as (safe) Markdown ---
const ChatMarkdown = load('src/components/assistant/ChatMarkdown.tsx').default;
const React = uiRequire('react');
const { renderToStaticMarkup } = uiRequire('react-dom/server');

test('D2: ChatMarkdown kalın ve listeyi çizer, ** ve - işaretleri görünmez, HTML yorumlanmaz', () => {
  const html = renderToStaticMarkup(React.createElement(ChatMarkdown, { text: '**Triage note**\n- **What:** sa ran 5 statements\n- <script>alert(1)</script>' }));
  assert.match(html, /<strong[^>]*>Triage note<\/strong>/);
  assert.match(html, /<li><strong[^>]*>What:<\/strong> sa ran 5 statements<\/li>/);
  assert.ok(!html.includes('**'), html);
  assert.ok(!html.includes('<script>'), 'ham HTML çizilmemeli');
  assert.match(html, /&lt;script&gt;/);
});

test('D2: alarm notu ve çalıştırma özeti ChatMarkdown ile çizilir (whitespace-pre-wrap ham metin değil)', () => {
  const note = read('src/components/agents/AgentNote.tsx');
  assert.match(note, /import ChatMarkdown from '@\/components\/assistant\/ChatMarkdown'/);
  assert.match(note, /<ChatMarkdown text=\{v\.text\} \/>/);
  assert.ok(!/whitespace-pre-wrap[^>]*>\{(text|v\.text)\}/.test(note));
  const modal = read('src/components/agents/AgentRunModal.tsx');
  assert.match(modal, /<ChatMarkdown text=\{run\.summary\} \/>/);
  assert.ok(!/whitespace-pre-wrap[^>]*>\{run\.summary\}/.test(modal));
});

// --- note language and agent name ---
const { agentNoteView } = load('src/components/agents/types.ts');
const base = { id: 1, alert_id: 9, run_id: 1, agent_key: 'alert_triage', agent_name: 'Alarm ön değerlendirmesi', agent_name_en: 'Alert triage', created_at: '2026-12-05T09:00:00Z' };

test('D3: İngilizce not TR arayüzde çevrilmeden ve "en" etiketiyle; başlık Türkçe ad', () => {
  const v = agentNoteView({ ...base, text_tr: '', text_en: 'Triage note' }, 'tr');
  assert.deepEqual(v, { text: 'Triage note', name: 'Alarm ön değerlendirmesi', lang: 'en' });
});

test('D3: EN arayüzde başlık name_en; aynı dildeki not etiketsiz', () => {
  assert.deepEqual(agentNoteView({ ...base, text_tr: '', text_en: 'Triage note' }, 'en'), { text: 'Triage note', name: 'Alert triage', lang: null });
  assert.deepEqual(agentNoteView({ ...base, text_tr: 'Not', text_en: '' }, 'en'), { text: 'Not', name: 'Alert triage', lang: 'tr' });
  assert.equal(agentNoteView({ ...base, agent_name_en: '', text_tr: 'Not', text_en: '' }, 'en').name, 'Alarm ön değerlendirmesi');
});

test('D3: alarm notu görünümü agentNoteView ile; farklı dildeki not küçük dil etiketiyle', () => {
  const note = read('src/components/agents/AgentNote.tsx');
  assert.match(note, /const v = agentNoteView\(note, locale\);/);
  assert.match(note, /\{v\.lang && \(/);
  assert.match(note, /data-testid="alert-agent-note-lang"/);
  assert.match(note, /\{v\.name\} · /);
});

// --- the pause-all / resume label comes from the call's own response ---
test('D4: PauseAll, başarılı çağrıdan sonra durumu yanıttan hemen yazar (önbellekli genel bakışı beklemez)', () => {
  const src = read('src/components/orchestration/PauseAll.tsx');
  assert.match(src, /const \{ reload, setData \} = api;/);
  assert.match(src, /apiCall<\{ paused\?: boolean \}>\('POST', '\/api\/v1\/agents\/pause'/);
  assert.match(src, /setData\(\(prev\) => \(prev \? \{ \.\.\.prev, paused: now \} : prev\)\);/);
  const i = src.indexOf('setData((prev)');
  assert.ok(i > src.indexOf("if (!r.ok) return toast(r.error, 'error');"), 'yalnız başarılı çağrıdan sonra');
});

// --- the run detail shows the same warning as the list ---
test('D5: çalıştırma penceresi "araçlar başarısız" durumunu listeyle aynı işlevle (toolsFailed) gösterir', () => {
  const modal = read('src/components/agents/AgentRunModal.tsx');
  // ui-85: the list and the dialog share one badge, so they cannot disagree.
  assert.match(modal, /import \{ RunResultBadge \} from '@\/components\/orchestration\/RunResultBadge'/);
  assert.match(modal, /<RunResultBadge result=\{run\.result\} failedTools=\{run\.failed_tools\}/);
  const badge = read('src/components/orchestration/RunResultBadge.tsx');
  assert.ok(badge.includes('toolsFailed({ result, failed_tools: failedTools })') && badge.includes("t('orch.runs.result.tools_failed')"));
  const { toolsFailed } = load('src/components/orchestration/types.ts');
  assert.equal(toolsFailed({ result: 'done', failed_tools: 1 }), true);
  assert.equal(toolsFailed({ result: 'done', failed_tools: 0 }), false);
});

// --- license status text: "Valid" / "Invalid" ---
test('Lisans: TR durum metinleri Geçerli / Geçersiz', () => {
  const tr = read('src/i18n/dictionaries/core.tr.ts');
  const block = tr.slice(tr.indexOf('  license: {'));
  assert.match(block, /^\s+active: 'Geçerli',$/m);
  assert.match(block, /^\s+inactive: 'Geçersiz',$/m);
  assert.ok(!block.slice(0, 400).includes('etkin değil'));
});

console.log(`\n${passed} tests passed`);
