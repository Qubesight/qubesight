// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Saved agent model picker (2.0.141): the local model (the file the admin loaded) is selectable for an agent (Agents screen / flow settings). Browserless contracts.
 * (loader copied from flows-b2-ui.test.cjs)
 * Usage: node scripts/agents-local-model-ui.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const ts = require('typescript');
const root = path.resolve(__dirname, '..');
const src = path.join(root, 'src');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');
let passed = 0;
function test(name, fn) { try { fn(); passed++; console.log(`PASS ${name}`); } catch (e) { console.log(`FAIL ${name}\n  ${e && e.stack ? e.stack.split('\n').slice(0, 4).join('\n  ') : e}`); process.exitCode = 1; } }

// Tiny TypeScript module loader: "@/x" and relative imports are resolved against src; type-only imports vanish in the transpile.
const cache = new Map();
function resolveTs(from, spec) {
  const base = spec.startsWith('@/') ? path.join(src, spec.slice(2)) : path.resolve(path.dirname(from), spec);
  for (const c of [base + '.ts', base + '.tsx', path.join(base, 'index.ts')]) if (fs.existsSync(c)) return c;
  return null;
}
function load(file) {
  if (cache.has(file)) return cache.get(file).exports;
  const out = ts.transpileModule(fs.readFileSync(file, 'utf8'), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019, jsx: ts.JsxEmit.React, esModuleInterop: true } }).outputText;
  const m = { exports: {} };
  cache.set(file, m);
  const req = (spec) => { const f = resolveTs(file, spec); return f ? load(f) : {}; };
  new Function('module', 'exports', 'require', out)(m, m.exports, req);
  return m.exports;
}
const flows = (n) => load(path.join(src, 'components/orchestration/flows', n));
const flat = (o, pre = '', acc = {}) => { for (const [k, v] of Object.entries(o)) { const key = pre ? `${pre}.${k}` : k; if (v && typeof v === 'object') flat(v, key, acc); else acc[key] = String(v); } return acc; };
const dictOf = (loc) => ({ ...flat(load(path.join(src, `i18n/dictionaries/assistant.${loc}.ts`)).default), ...flat(load(path.join(src, `i18n/dictionaries/flows.${loc}.ts`)).default), ...flat(load(path.join(src, `i18n/dictionaries/flowsEngine.${loc}.ts`)).default), ...flat({ orch: load(path.join(src, `i18n/dictionaries/orch.${loc}.ts`)).default.orch ?? load(path.join(src, `i18n/dictionaries/orch.${loc}.ts`)).default }) });
const mk = (loc) => { const d = dictOf(loc); return (k, p) => (d[k] ?? k).replace(/\{(\w+)\}/g, (_, x) => (p && x in p ? String(p[x]) : `{${x}}`)); };
const t = mk('en');

const eng = flows('flowsEngine.ts');
const prov = [
  { id: 3, name: 'Big', kind: 'anthropic', base_url: 'https://api.anthropic.com', model: 'claude-x', active: true },
  { id: 5, name: 'Ollama', kind: 'ollama', base_url: 'http://ollama.internal:11434', model: 'qwen', active: false },
];
const rd = (f) => read(`src/components/orchestration/flows/${f}`);

const LOADED = { known: true, loaded: true, name: 'qwen2.5-7b' };
const NONE = { known: true, loaded: false, name: '' };

test('agent picker: default, local model (named), then every provider; local is offered with no provider too', () => {
  const o = eng.agentModelOptions(t, prov);
  assert.deepEqual(o.map((x) => x.value), ['0', '-1', '3', '5']);
  assert.match(o[0].label, /Big/);
  assert.equal(o[1].label, 'Local model'); // status not read yet: plain name, selectable
  assert.ok(!o[1].disabled);
  assert.equal(eng.agentModelOptions(t, prov, LOADED)[1].label, 'Local model · qwen2.5-7b');
  assert.ok(!eng.agentModelOptions(t, prov, LOADED)[1].disabled);
  assert.match(o[3].label, /Ollama · qwen · .*[Ll]ocal/);
  const none = eng.agentModelOptions(t, []);
  assert.deepEqual(none.map((x) => x.value), ['0', '-1']);
  assert.equal(none[0].label, 'Default (active provider)');
  // no model loaded: the entry says so and cannot be chosen
  const o2 = eng.agentModelOptions(t, prov, NONE);
  assert.equal(o2[1].label, 'Local model (none loaded)');
  assert.equal(o2[1].disabled, true);
  assert.ok(!/Gemma|[Bb]uilt-in/.test(o2.map((x) => x.label).join(' ')));
  // the value is the same sentinel the flow step uses
  assert.equal(eng.LOCAL_MODEL_ID, -1);
});

test('choosing the local model keeps the read tools (the local model runs the tool loop since 2.0.141); other choices keep them too', () => {
  const ag = { goal: 'g', reads: ['list_alerts', 'ask_activity'], modelProviderId: 0 };
  assert.deepEqual(eng.withAgentModel(ag, -1), { goal: 'g', reads: ['list_alerts', 'ask_activity'], modelProviderId: -1 });
  assert.deepEqual(eng.withAgentModel(ag, 5), { goal: 'g', reads: ['list_alerts', 'ask_activity'], modelProviderId: 5 });
  assert.deepEqual(eng.withAgentModel(ag, 0).reads, ag.reads);
});

test('a local agent is saved WITH its tools; result tools and alarm-rule tools stay; a local agent still needs no read tool to be complete', () => {
  const rf = rd('realFlows.ts');
  assert.ok(!/LOCAL_MODEL_ID/.test(rf), 'toolsOf must not drop tools for the local model');
  const fs_ = rd('FlowSettings.tsx');
  assert.ok(!/patch\.modelProviderId === LOCAL_MODEL_ID \?/.test(fs_), 'choosing the local model must not clear result tools');
  assert.ok(!/disabled=\{flow\.ag\?\.modelProviderId === LOCAL_MODEL_ID\}/.test(fs_));
  assert.match(fs_, /f\.ag\.reads\.length > 0 \|\| f\.ag\.modelProviderId === LOCAL_MODEL_ID/);
  const as = rd('AgentsScreen.tsx');
  assert.ok(!/modelProviderId === LOCAL_MODEL_ID \? \[\] : Array\.from/.test(as), 'the create call must send the tools');
  assert.ok(!/\{ writes: \[\] \}/.test(as));
  assert.match(as, /form\.ag\.reads\.length > 0 \|\| form\.ag\.modelProviderId === LOCAL_MODEL_ID/);
});

test('editor: tool checkboxes stay enabled while local, the picker is always shown, hint switches, the local warning shows', () => {
  const ed = rd('AgentEditors.tsx');
  assert.equal((ed.match(/disabled=\{isLocal\}/g) ?? []).length, 0);
  assert.match(ed, /disabled=\{disabled\} checked=\{chosen\.includes/);
  assert.match(ed, /isLocal \? t\('orch\.agents\.model\.builtinHint'\)/);
  assert.ok(!/meta\.providers\.length > 0 \|\| ag\.modelLabel/.test(ed), 'the picker must not be hidden when no provider is configured');
  // the hint under the picker (none loaded -> link to Settings -> Assistant) is part of the editor
  assert.match(ed, /<LocalModelHint local=\{localModel\}/);
  assert.match(ed, /isLocal && <LocalModelWarn local=\{localModel\}/);
  assert.match(rd('LocalModelHint.tsx'), /href="\/settings\?tab=assistant"/);
  for (const loc of ['tr', 'en']) { const d = dictOf(loc); for (const k of ['assistant.model.localNamed', 'assistant.model.localNone', 'assistant.model.pickerNone', 'assistant.model.pickerLink', 'orch.agents.model.builtinHint']) assert.ok(d[k], `${loc} ${k}`); assert.ok(!/Gemma|yerleşik|[Bb]uilt-in/.test(d['orch.agents.model.builtinHint']), loc); assert.ok(!/cannot read data with tools|araçlarını kaldırır|Araçlarla veri okuyamaz/.test(d['orch.agents.model.builtinHint']), `${loc}: the old no-tools claim is gone`); }
});

test('local warning: names the speed when measured, says the data stays here; texts in both languages', () => {
  const lm = rd('LocalModelHint.tsx');
  assert.match(lm, /export function LocalModelWarn/);
  assert.match(lm, /if \(!local\.known \|\| !local\.loaded\) return null;/);
  assert.match(lm, /aichat\.localRunInfo/);
  const aichat = (loc) => flat(load(path.join(src, `i18n/dictionaries/aichat.${loc}.ts`)).default);
  for (const loc of ['tr', 'en']) { const d = aichat(loc); for (const k of ['aichat.localWarn', 'aichat.localRunInfo', 'aichat.localRunInfoNoSpeed']) assert.ok(d[k], `${loc} ${k}`); assert.match(d['aichat.localRunInfo'], /\{tps\}/); }
  const lib = load(path.join(src, 'lib/localModel.ts'));
  assert.equal(lib.localModelInfo({ model_file: true, model_name: 'm', model_check: { tokens_per_second: 1.1 } }).tokensPerSecond, 1.1);
  assert.equal(lib.localModelInfo({ model_file: true, model_name: 'm', model_check: { tokens_per_second: 5, running: true } }).tokensPerSecond, undefined);
  assert.equal(lib.localModelInfo({ model_file: true, model_name: 'm' }).tokensPerSecond, undefined);
});

test('the 0 and provider choices are untouched', () => {
  assert.match(rd('FlowsScreen.tsx'), /model_provider_id: f\.ag\.modelProviderId/);
  assert.equal(eng.withAgentModel({ reads: ['a'] }, 0).modelProviderId, 0);
});

console.log(`\n${passed} passed`);
