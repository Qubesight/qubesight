#!/usr/bin/env node
// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Unit test for components/pipeline/ParseRuleWizard.tsx -> AIPanel: the panel does not crash when the server sends empty arrays as null
// ("fields": null - no rule-based suggestion, or the AI said "ignore"); with no large model the AI button is disabled and a hint to
// configure the assistant in Settings is shown; when the server does not answer (503 / upstream_unavailable) the panel shows a readable
// sentence plus a "try again" button instead of a raw code.
// Usage: node scripts/ai-panel.test.cjs
const ts = require('typescript');
const fs = require('fs');
const path = require('path');
const Module = require('module');
const assert = require('assert');

const src = path.resolve(__dirname, '..', 'src');
const compile = (file) => ts.transpileModule(fs.readFileSync(file, 'utf8'), {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019, jsx: ts.JsxEmit.React, esModuleInterop: true },
}).outputText;
for (const ext of ['.ts', '.tsx']) require.extensions[ext] = (m, file) => m._compile(compile(file), file);
// "@/..." -> src/...; translation: a fake that returns the key and parameters (no provider needed).
const origResolve = Module._resolveFilename;
Module._resolveFilename = function (req, parent, ...rest) {
  if (req === '@/i18n') return path.join(__dirname, '__fake_i18n__.js');
  if (req.startsWith('@/')) return origResolve.call(this, path.join(src, req.slice(2)), parent, ...rest);
  return origResolve.call(this, req, parent, ...rest);
};
require.cache[path.join(__dirname, '__fake_i18n__.js')] = {
  id: '__fake_i18n__', filename: '__fake_i18n__', loaded: true,
  exports: { useI18n: () => ({ locale: 'tr', t: (k, p) => (p ? `${k}${JSON.stringify(p)}` : k) }) },
};
const React = require('react');
const { renderToStaticMarkup } = require('react-dom/server');
const { AIPanel } = require(path.join(src, 'components/pipeline/ParseRuleWizard.tsx'));
const html = (props) => renderToStaticMarkup(React.createElement(AIPanel, { busy: false, err: null, onAsk() {}, onRules() {}, ...props }));

let pass = 0;
let fail = 0;
const test = (name, fn) => { try { fn(); pass++; console.log('ok  ', name); } catch (e) { fail++; console.log('FAIL', name, '\n    ', e.message); } };

test('fields: null ve fallback: panel çökmez, geri düşme nedeni görünür', () => {
  const h = html({ ai: { fields: null, pieces: null, fallback: true, fallback_reason: { tr: 'Kurala dayalı öneri', en: 'Rule-based' }, samples: 1, sample_matched: 0, group_total: 0, group_matched: 0 }, info: { provider_active: false } });
  assert(h.includes('Kurala dayalı öneri'), h);
  assert(h.includes('wizard-ai-noprovider'), 'no-provider hint missing');
});

test('AI "yok say" önerisi, alan yok (fields undefined)', () => {
  const h = html({ ai: { kind: 'probe', action: 'ignore', action_reason: 'test traffic', samples: 1, sample_matched: 0, group_total: 0, group_matched: 0, fallback: false }, onSuggestIgnore() {}, info: { provider_active: true, provider: 'p', data_policy: 'smart', samples_allowed: true, sent: 'Template:\n<NUM#1>' } });
  assert(h.includes('wizard-ai-ignore') && h.includes('test traffic'), h);
  assert(h.includes('wizard-ai-sent') && h.includes('&lt;NUM#1&gt;'), 'sent preview missing');
});

test('büyük model yoksa AI düğmesi kapalı', () => {
  const h = html({ ai: null, info: { provider_active: false } });
  assert(/data-testid="wizard-ai-ask"[^>]*disabled=""|disabled=""[^>]*data-testid="wizard-ai-ask"/.test(h), h);
});

test('sunucu yanıt vermiyorsa anlaşılır cümle + tekrar dene, ham kod yalnız küçük ayrıntı', () => {
  const h = html({ ai: null, info: null, err: '__qs_server_down__HTTP 503 · upstream_unavailable' });
  assert(h.includes('pipeWiz.select.serverDown') && h.includes('server-down-retry'), h);
  assert(!h.includes('__qs_server_down__'), 'raw marker leaked');
});

console.log(`\n${pass} geçti, ${fail} başarısız`);
process.exit(fail ? 1 : 0);
