// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Flow step model picker (2.0.141): the built-in local model is selectable per step. Browserless contracts.
 * (loader copied from flows-b2-ui.test.cjs)
 * Usage: node scripts/flows-local-model-ui.test.cjs */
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
const dictOf = (loc) => ({ ...flat(load(path.join(src, `i18n/dictionaries/assistant.${loc}.ts`)).default), ...flat(load(path.join(src, `i18n/dictionaries/flows.${loc}.ts`)).default), ...flat(load(path.join(src, `i18n/dictionaries/flowsEngine.${loc}.ts`)).default) });
const mk = (loc) => { const d = dictOf(loc); return (k, p) => (d[k] ?? k).replace(/\{(\w+)\}/g, (_, x) => (p && x in p ? String(p[x]) : `{${x}}`)); };
const t = mk('en');

const eng = flows('flowsEngine.ts');
const prov = [
  { id: 3, name: 'Big', kind: 'anthropic', base_url: 'https://api.anthropic.com', model: 'claude-x', active: true },
  { id: 5, name: 'Ollama', kind: 'ollama', base_url: 'http://ollama.internal:11434', model: 'qwen', active: false },
];

const LOADED = { known: true, loaded: true, name: 'qwen2.5-7b' };
const NONE = { known: true, loaded: false, name: '' };

test('picker lists default, local model (named) and every provider (local/cloud tagged)', () => {
  const o = eng.stepModelOptions(t, prov);
  assert.deepEqual(o.map((x) => x.value), ['0', '-1', '3', '5']);
  assert.equal(o[1].label, 'Local model');
  assert.equal(eng.stepModelOptions(t, prov, LOADED)[1].label, 'Local model · qwen2.5-7b');
  const none = eng.stepModelOptions(t, prov, NONE)[1];
  assert.equal(none.label, 'Local model (none loaded)');
  assert.equal(none.disabled, true);
  assert.match(o[2].label, /Big · claude-x · .*[Cc]loud/i);
  assert.match(o[3].label, /Ollama · qwen · .*[Ll]ocal/);
  // with no provider configured (Community, or none added) the local model is still offered
  assert.deepEqual(eng.stepModelOptions(t, []).map((x) => x.value), ['0', '-1']);
  assert.equal(eng.LOCAL_MODEL_ID, -1);
});

test('the choice is kept on save and dropped only when it is the default', () => {
  const src = read('src/components/orchestration/flows/flowsEngine.ts');
  assert.match(src, /if \(!a\.model_provider_id\) delete a\.model_provider_id;/); // -1 is truthy: stays in the definition
  assert.ok(!!-1);
});

test('map node shows the chosen model of an own step', () => {
  assert.equal(eng.stepModelLabel(t, -1, prov), 'Local model');
  assert.equal(eng.stepModelLabel(t, 3, prov), 'Big · claude-x');
  assert.equal(eng.stepModelLabel(t, 0, prov), '');
  assert.equal(eng.stepModelLabel(t, 99, prov), '');
  const def = { trigger: { type: 'manual', filter: {} }, steps: [{ id: 's1', type: 'agent', agent: { task: 'x', tools: [], model_provider_id: -1, outputs: [{ name: 'a', type: 'text' }] } }], limits: {} };
  const ags = eng.flowAgents({ id: 7, definition: def }, [], new Map(), 'en', t, prov);
  assert.equal(ags[0].model, 'local');
  assert.equal(ags[0].modelLabel, 'Local model');
});

test('builder: selecting local keeps the tools enabled and shows the local warning; texts exist in both languages', () => {
  const fb = read('src/components/orchestration/flows/FlowBuilderParts.tsx');
  assert.ok(!/tools: \[\] \}/.test(fb), 'choosing the local model must not clear the tools');
  assert.match(fb, /onChange=\{\(v\) => upd\(\(x\) => \(\{ \.\.\.x, model_provider_id: Number\(v\) \}\)\)\}/);
  assert.ok(!/disabled=\{isLocal\}/.test(fb));
  assert.match(fb, /isLocal && <LocalModelWarn local=\{localModel\}/);
  assert.match(fb, /<LocalModelHint local=\{localModel\}/);
  assert.match(fb, /stepModelOptions\(t, p\.providers, localModel, \(a\.tools \?\? \[\]\)\.length > 0\)/);
  for (const loc of ['tr', 'en']) { const d = dictOf(loc); for (const k of ['fx.step.modelLocal', 'fx.step.modelHint', 'fx.step.modelLocalHint']) assert.ok(d[k], `${loc} ${k}`); }
});

console.log(`\n${passed} passed`);
