// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Ask AI on the local model (2.0.141), browserless contract: the status carries the engine, the chat shows which engine answers BEFORE the user sends
 * (model, measured speed, "stays on this server"), the answer footer names the local model, a prepared Investigate question is not auto-sent on the slow
 * local model, and the old "does not work with the built-in local model" wording is gone from the dictionaries.
 * Usage: node scripts/aichat-local-ui.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const ts = require('typescript');
const root = path.resolve(__dirname, '..');
const src = path.join(root, 'src');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');
let passed = 0;
function test(name, fn) { try { fn(); passed++; console.log(`PASS ${name}`); } catch (e) { console.log(`FAIL ${name}\n  ${e && e.stack ? e.stack.split('\n').slice(0, 4).join('\n  ') : e}`); process.exitCode = 1; } }
function dict(loc) {
  const out = ts.transpileModule(read(`src/i18n/dictionaries/aichat.${loc}.ts`), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019, esModuleInterop: true } }).outputText;
  const m = { exports: {} };
  new Function('module', 'exports', out)(m, m.exports);
  const flat = (o, pre = '', acc = {}) => { for (const [k, v] of Object.entries(o)) { const key = pre ? `${pre}.${k}` : k; if (v && typeof v === 'object') flat(v, key, acc); else acc[key] = String(v); } return acc; };
  return flat(m.exports.default);
}

test('the chat status type carries the engine, the measured speed and the context', () => {
  const s = read('src/lib/aiChat.ts');
  assert.match(s, /engine\?: 'external' \| 'local'/);
  assert.match(s, /tokens_per_second\?: number; context_tokens\?: number/);
});

test('before sending: the local engine line (model, speed, stays on this server) + hint; the external line is unchanged', () => {
  const c = read('src/components/assistant/AiChat.tsx');
  assert.match(c, /status\.engine === 'local' \? \(/);
  assert.match(c, /t\('aichat\.localLine', \{ name: status\.model \|\| '' \}\)/);
  assert.match(c, /t\('aichat\.localSpeed'/);
  assert.match(c, /t\('aichat\.localStays'\)/);
  assert.match(c, /aichat\.localInfoNoSpeed/);
  assert.match(c, /t\('aichat\.footnote', \{ p: \[status\.provider, status\.model\]/); // external footnote kept
});

test('the answer footer of a local answer reads "local model · name" instead of provider / model', () => {
  const c = read('src/components/assistant/AiChat.tsx');
  assert.match(c, /m\.answer\.llm\.source === 'local' \? t\('aichat\.answerLocal', \{ name: m\.answer\.llm\.model \|\| '' \}\)/);
});

test('a prepared Investigate question waits for Send on the local model; the pending line says it can take minutes', () => {
  const c = read('src/components/assistant/AiChat.tsx');
  assert.match(c, /if \(status\.engine === 'local'\) \{ if \(!ctxBlockText\) setInput\(autoPrompt\); \}\s*else void send\(autoPrompt, true\);/);
  assert.match(c, /status\.engine === 'local' \? t\('aichat\.thinkingLocal'\)/);
});

test('texts in both languages; the old hard-limit wording is gone; the speed is a placeholder', () => {
  for (const loc of ['tr', 'en']) {
    const d = dict(loc);
    for (const k of ['localLine', 'localSpeed', 'localStays', 'localInfo', 'localInfoNoSpeed', 'answerLocal', 'startManually', 'thinkingLocal', 'localWarn', 'localRunInfo', 'localRunInfoNoSpeed', 'disabledText']) assert.ok(d[`aichat.${k}`], `${loc} aichat.${k}`);
    assert.match(d['aichat.localInfo'], /\{tps\}/);
    assert.match(d['aichat.localSpeed'], /\{tps\}/);
    assert.ok(!/(does not|Doesn.t) (work|run)|çalışmaz|only with a large|yalnız büyük/i.test(d['aichat.disabledText']), `${loc}: disabledText`);
  }
  assert.match(dict('en')['aichat.localInfo'], /several minutes/);
  assert.match(dict('en')['aichat.localInfo'], /stay on this server/);
  assert.match(dict('tr')['aichat.localInfo'], /bu sunucuda kalır/);
});

test('honest progress (141): the status type carries the estimate, only the Ask AI page warms, the pickers never do', () => {
  const s = read('src/lib/aiChat.ts');
  for (const f of ['context_measured', 'prefix_tokens', 'warm?:', 'prompt_tokens_per_second', 'gen_tokens_per_second', 'estimate_basis', 'first_answer_seconds']) assert.ok(s.includes(f), f);
  assert.match(s, /warm=1&lang=/);
  assert.match(s, /\(!warm \|\| statusCache\.warm\)/); // a status another panel fetched without warm=1 must not stand in for the warming call
  assert.match(read('src/components/assistant/AssistantPage.tsx'), /useChatStatus\(\{ warm: true, lang:/);
  for (const f of ['src/components/dashboards/InvestigatePanel.tsx', 'src/components/reports/AssistantAsk.tsx']) assert.match(read(f), /useChatStatus\(\)/, f);
  assert.ok(!/warm=1/.test(s.slice(s.indexOf('useLocalChatContext'))), 'the agent/flow pickers must not warm');
});

test('honest progress (141): one expectation line + (i) before sending, a live phase line while it runs, no number without a measured speed', () => {
  const c = read('src/components/assistant/AiChat.tsx');
  assert.match(c, /data-testid="aichat-eta"/);
  assert.match(c, /<InfoHint text=\{eta\.hint\}/);
  assert.match(c, /status\.engine === 'local' && !investigate && !ctxBlockText \? localEta\(status, t\) : null/);
  assert.match(c, /if \(!sec \|\| !status\.estimate_basis\) return \{ line: t\('aichat\.etaUnknown'\)/);
  assert.match(c, /data-testid="aichat-live-phase"/);
  assert.match(c, /aichat\.liveRunning/);
  assert.match(c, /secs > eta\.sec \* 1\.5/); // a turn that overruns its estimate says so and says it is still working
  // the line is a single short <p>, nothing that grows the page: it sits in the flex column under the scrolling list
  assert.match(c, /\{eta && !busy && \(\s*<p className="mt-2 flex items-center/);
});

test('honest progress (141): minutes/elapsed helpers', () => {
  const s = read('src/lib/aiChat.ts');
  const grab = (name) => { const i = s.indexOf(`export function ${name}`); let d = 0, j = s.indexOf('{', i); const st = j; for (; j < s.length; j++) { if (s[j] === '{') d++; else if (s[j] === '}' && --d === 0) break; } return ts.transpileModule(s.slice(i, j + 1).replace('export ', ''), { compilerOptions: { target: ts.ScriptTarget.ES2019 } }).outputText + `;return ${name};`; };
  const etaMinutes = new Function(grab('etaMinutes'))();
  const fmtElapsed = new Function(grab('fmtElapsed'))();
  assert.equal(etaMinutes(593), 10);
  assert.equal(etaMinutes(281), 5);
  assert.equal(etaMinutes(10), 1);
  assert.equal(fmtElapsed(42), '42');
  assert.equal(fmtElapsed(605), '10:05');
});

test('honest progress (141): texts in both languages with the same placeholders', () => {
  const keys = ['etaWarm', 'etaCold', 'etaWarming', 'etaUnknown', 'etaInfoBase', 'etaInfoBaseNoPps', 'etaInfoTurns', 'etaInfoCheck', 'etaInfoCold', 'etaInfoAsleep', 'etaInfoWarming', 'etaInfoWarm', 'etaInfoNone', 'liveRunning', 'liveReading', 'liveExpected', 'liveOver'];
  const en = dict('en'); const tr = dict('tr');
  const ph = (x) => (x.match(/\{\w+\}/g) || []).sort().join(',');
  for (const k of keys) { assert.ok(en[`aichat.${k}`] && tr[`aichat.${k}`], k); assert.equal(ph(en[`aichat.${k}`]), ph(tr[`aichat.${k}`]), `${k} placeholders`); }
  // the visible line stays short (the explanation is in the hint)
  for (const k of ['etaWarm', 'etaCold', 'etaWarming', 'etaUnknown']) assert.ok(en[`aichat.${k}`].length <= 70 && tr[`aichat.${k}`].length <= 70, k);
  assert.match(en['aichat.etaWarm'], /\{min\}/);
});

test('direct question path (141): the pending line shows the real phases of the server (understanding, running the report, writing), the tool loop keeps its own line', () => {
  const c = read('src/components/assistant/AiChat.tsx');
  assert.match(c, /stage: e\.data\.phase/); // the status event's phase name is kept
  assert.match(c, /function directStage\(stage\?: string\): boolean \{\s*return stage === 'understanding' \|\| stage === 'running_report' \|\| stage === 'writing';/);
  assert.match(c, /directStage\(m\.stage\) \? t\(`aichat\.stage\.\$\{m\.stage\}`\) : liveStep \? t\('aichat\.liveRunning'/);
  assert.match(c, /t\('aichat\.liveReading'\)/); // the loop's wording is still there for a question that falls back to it
  // one line, no new block: the stage text sits in the same <p data-testid="aichat-pending"> as before
  assert.equal((c.match(/data-testid="aichat-pending"/g) || []).length, 1);
  for (const loc of ['tr', 'en']) {
    const d = dict(loc);
    for (const k of ['understanding', 'running_report', 'writing']) assert.ok(d[`aichat.stage.${k}`] && d[`aichat.stage.${k}`].length <= 40, `${loc} aichat.stage.${k}`);
  }
  assert.equal(dict('en')['aichat.stage.understanding'], 'Understanding the question');
  assert.equal(dict('tr')['aichat.stage.running_report'], 'Rapor çalıştırılıyor');
});

test('direct question path (141): the hints say the truth (report path for activity questions, multi-step needs an external model, no speed promise)', () => {
  for (const loc of ['tr', 'en']) {
    const d = dict(loc);
    for (const k of ['localInfo', 'localInfoNoSpeed']) assert.match(d[`aichat.${k}`], loc === 'en' ? /report path.*external large model/ : /rapor yolundan.*harici bir büyük model/, `${loc} ${k}`);
    assert.match(d['aichat.etaInfoBase'], loc === 'en' ? /report path/ : /rapor yolu/);
    assert.match(d['aichat.etaInfoWarm'], loc === 'en' ? /report query/ : /rapor sorgusu/);
  }
});

console.log(`\n${passed} passed`);
