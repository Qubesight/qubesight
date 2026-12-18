// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Local model + context (2.0.141): the status says before anyone types whether the model server's context can hold a question.
 *  - Investigate on the local engine keeps the assessment exactly as local-only installs have it today; the chat is added below it only where the context
 *    allows (behavioural test of investigateLayout, source contract of the panel);
 *  - Ask AI / Investigate chat: with context_ok false the server's own message is shown, the send box is off;
 *  - the agent / flow pickers: the local model is not selectable WITH tools when the context is too small, still selectable without tools.
 * Usage: node scripts/local-context-ui.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const Module = require('node:module');
const ts = require('typescript');
const root = path.resolve(__dirname, '..');
const src = path.join(root, 'src');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');
let passed = 0;
function test(name, fn) { try { fn(); passed++; console.log(`PASS ${name}`); } catch (e) { console.log(`FAIL ${name}\n  ${e && e.stack ? e.stack.split('\n').slice(0, 4).join('\n  ') : e}`); process.exitCode = 1; } }

const compile = (file) => ts.transpileModule(fs.readFileSync(file, 'utf8'), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019, jsx: ts.JsxEmit.React, esModuleInterop: true } }).outputText;
for (const ext of ['.ts', '.tsx']) require.extensions[ext] = (m, file) => m._compile(compile(file), file);
const origResolve = Module._resolveFilename;
Module._resolveFilename = function (req, parent, ...rest) {
  if (req.startsWith('@/')) return origResolve.call(this, path.join(src, req.slice(2)), parent, ...rest);
  return origResolve.call(this, req, parent, ...rest);
};
const { investigateLayout, chatContextBlock } = require(path.join(src, 'lib/aiChat.ts'));
const { localModelOption } = require(path.join(src, 'components/orchestration/flows/flowsEngine.ts'));

const msg = { tr: 'Bu sunucudaki yerel model 4096 jetonluk bağlamla çalışıyor; bu soru yaklaşık 15483 jeton gerektiriyor.', en: 'The local model on this server runs with a context of 4096 tokens; this question needs about 15483.' };
const localOk = { available: true, enterprise: true, engine: 'local', model: 'm', context_tokens: 32768, context_needed: 15483, context_ok: true, context_needed_investigate: 22000, context_ok_investigate: true };
const local4k = { available: true, enterprise: true, engine: 'local', model: 'm', context_tokens: 4096, context_needed: 15483, context_ok: false, context_message: msg, context_needed_investigate: 22200, context_ok_investigate: false, context_message_investigate: msg };

test('Investigate, external provider: the chat replaces the assessment exactly as before', () => {
  assert.equal(investigateLayout({ available: true, enterprise: true, engine: 'external', provider: 'P' }), 'chat');
  assert.equal(investigateLayout({ available: true, enterprise: true, provider: 'P' }), 'chat', 'an older server without engine = external');
});

test('Investigate, local engine: the assessment is still rendered; the chat is added only where the context allows', () => {
  assert.equal(investigateLayout(local4k), 'summary_blocked');
  assert.equal(investigateLayout(localOk), 'summary_chat');
  // unknown context (nothing reported) is not a reason to hide the chat
  assert.equal(investigateLayout({ available: true, enterprise: true, engine: 'local', context_ok: true, context_ok_investigate: true }), 'summary_chat');
  assert.equal(investigateLayout({ available: false, enterprise: true, reason: 'no_provider' }), 'summary');
});

test('the Investigate panel keeps the assessment block for every local layout (source contract)', () => {
  const s = read('src/components/dashboards/InvestigatePanel.tsx');
  assert.match(s, /const layout = investigateLayout\(status\);/);
  assert.match(s, /if \(layout === 'chat'\) return <InvestigateChat/); // the chat REPLACES the summary only on the external engine
  assert.match(s, /return <LegacyInvestigate subject=\{subject\} onClose=\{onClose\} localChat=/);
  // the assessment (data-testid investigate-ai, the job + poll flow) is rendered unconditionally, not behind localChat; the local chat sits after it
  const legacy = s.slice(s.indexOf('function LegacyInvestigate'), s.indexOf('function LocalInvestigateChat'));
  assert.match(legacy, /data-testid="investigate-ai"/);
  assert.ok(legacy.indexOf('data-testid="investigate-ai"') < legacy.indexOf('<LocalInvestigateChat'), 'the chat comes after the assessment');
  assert.ok(legacy.indexOf('<LocalInvestigateChat') < legacy.indexOf('<EvidenceView'), 'and before the evidence tables');
  assert.doesNotMatch(legacy.slice(0, legacy.indexOf('data-testid="investigate-ai"')), /\{localChat\s*(&&|\?)/, 'the assessment is not conditional on the chat');
  assert.match(s, /data-testid="investigate-chat-blocked"/);
  assert.match(s, /chatContextBlock\(status, true\)/);
});

test('the chat shows the server message, links to Settings and switches the send box off when the context is too small', () => {
  assert.equal(chatContextBlock(local4k).en, msg.en);
  assert.equal(chatContextBlock(local4k, true).tr, msg.tr);
  assert.equal(chatContextBlock(localOk), null);
  assert.equal(chatContextBlock({ available: true, enterprise: true, engine: 'external' }), null);
  const c = read('src/components/assistant/AiChat.tsx');
  assert.match(c, /const ctxBlockText = L\(chatContextBlock\(status, !!investigate\) \?\? undefined\);/);
  assert.match(c, /data-testid="aichat-context-blocked"/);
  assert.match(c, /disabled=\{!!ctxBlockText\}/);
  assert.match(c, /disabled=\{!input\.trim\(\) \|\| !!ctxBlockText\}/);
  assert.match(c, /if \(!q \|\| busy \|\| ctxBlockText\) return;/);
  assert.match(c, /aichat\.localCtxUnknown/); // an unknown context is said in the info line
});

test('pickers: the local model is not selectable with tools when the context is too small, still selectable without tools', () => {
  const t = (k) => k;
  const blocked = { known: true, loaded: true, name: 'm', toolsBlocked: msg };
  assert.equal(localModelOption(t, blocked, true).disabled, true);
  assert.equal(localModelOption(t, blocked, false).disabled, false);
  assert.equal(localModelOption(t, { known: true, loaded: true, name: 'm' }, true).disabled, false);
  assert.equal(localModelOption(t, { known: true, loaded: false, name: '' }, false).disabled, true, 'no model loaded stays disabled');
  const a = read('src/components/orchestration/flows/AgentEditors.tsx');
  assert.match(a, /agentModelOptions\(t, meta\.providers, localModel, ag\.reads\.length > 0\)/);
  assert.match(a, /<LocalToolsBlocked local=\{localModel\} testId="agent-model-blocked" \/>/);
  const f = read('src/components/orchestration/flows/FlowBuilderParts.tsx');
  assert.match(f, /stepModelOptions\(t, p\.providers, localModel, \(a\.tools \?\? \[\]\)\.length > 0\)/);
  assert.match(f, /<LocalToolsBlocked local=\{localModel\} testId="fb-step-model-blocked" \/>/);
  const h = read('src/lib/useLocalModel.ts');
  assert.match(h, /ctx\.context_ok === false \? ctx\.context_message : undefined/);
  assert.match(read('src/lib/aiChat.ts'), /chat\/status\?local=1/);
});

test('dictionaries: the context info-line texts exist in both languages', () => {
  const dict = (loc) => {
    const out = ts.transpileModule(read(`src/i18n/dictionaries/aichat.${loc}.ts`), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019, esModuleInterop: true } }).outputText;
    const m = { exports: {} };
    new Function('module', 'exports', out)(m, m.exports);
    return m.exports.default.aichat;
  };
  for (const loc of ['tr', 'en']) {
    const d = dict(loc);
    assert.match(d.localCtx, /\{n\}/);
    assert.ok(d.localCtxUnknown);
  }
});

console.log(`${passed} passed`);
