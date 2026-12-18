#!/usr/bin/env node
// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Local model jobs: lib/aiJob.ts (job + polling, resume on return to the page, cancel) and the LocalModelNotice logic.
// Usage: node scripts/ai-job-fix124.test.cjs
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

// Fake fetchWithRetry: scripted response queue.
const calls = [];
let script = [];
const fakeApi = path.join(__dirname, '__fake_api__.js');
require.cache[fakeApi] = { id: fakeApi, filename: fakeApi, loaded: true, exports: { fetchWithRetry: async (url, o) => { calls.push({ url, o }); return script.shift() || { ok: false, status: 500, data: null, error: 'script yok' }; } } };
const fakeI18n = path.join(__dirname, '__fake_i18n__.js');
require.cache[fakeI18n] = { id: fakeI18n, filename: fakeI18n, loaded: true, exports: { useI18n: () => ({ locale: 'tr', t: (k, p) => (p ? `${k}${JSON.stringify(p)}` : k) }), translate: (k) => k, getStaticLocale: () => 'tr', browserLocale: () => 'tr' } };
const origResolve = Module._resolveFilename;
Module._resolveFilename = function (req, parent, ...rest) {
  if (req === '@/lib/api') return fakeApi;
  if (req === '@/i18n') return fakeI18n;
  if (req.startsWith('@/')) return origResolve.call(this, path.join(src, req.slice(2)), parent, ...rest);
  return origResolve.call(this, req, parent, ...rest);
};
const store = {};
global.localStorage = { getItem: (k) => (k in store ? store[k] : null), setItem: (k, v) => { store[k] = v; }, removeItem: (k) => { delete store[k]; } };

const origErr = console.error; console.error = (...a) => { if (!String(a[0]).includes('useLayoutEffect')) origErr(...a); };
const aj = require(path.join(src, 'lib/aiJob.ts'));
const React = require('react');
const { renderToStaticMarkup } = require('react-dom/server');
const Notice = require(path.join(src, 'components/ui/LocalModelNotice.tsx'));

const job = (o) => ({ id: 'aj_1', kind: 'ask', state: 'running', local: true, elapsed_seconds: 7, ...o });

(async () => {
  // 1) fast path: 200 directly; no job; the Prefer header is sent.
  script = [{ ok: true, status: 200, data: { answer: 'x' }, error: null }];
  let out = await aj.startAIJob({ url: '/x', body: {}, kind: 'ask', user: 'u' });
  assert.strictEqual(out.ok, true); assert.deepStrictEqual(out.data, { answer: 'x' });
  assert.strictEqual(calls[0].o.headers.Prefer, 'respond-async');

  // 2) 202 -> polling; queued -> running -> done; there is NO time limit: after a (scaled) 12-minute poll the result still arrives.
  const seen = [];
  script = [{ ok: true, status: 202, data: { job: job({ state: 'queued', queue_position: 2 }) }, error: null }];
  for (let i = 0; i < 360; i++) script.push({ ok: true, status: 200, data: { job: job({ state: 'running', elapsed_seconds: i * 2 }) }, error: null });
  script.push({ ok: true, status: 200, data: { job: job({ state: 'done', http_status: 200, result: { answer: 'late' } }) }, error: null });
  out = await aj.startAIJob({ url: '/x', body: {}, kind: 'ask', user: 'u', pollMs: 0, onJob: (j) => seen.push(j && j.state) });
  assert.strictEqual(out.ok, true); assert.deepStrictEqual(out.data, { answer: 'late' });
  assert.strictEqual(seen[0], 'queued'); assert.ok(seen.includes('running')); assert.strictEqual(store['qs.aijob.u.ask.-'], undefined, 'bitince kayıt silinir');

  // 3) the job id is stored and resumed on return to the page
  script = [{ ok: true, status: 202, data: { job: job({}) }, error: null }, { ok: true, status: 200, data: { job: job({}) }, error: null }];
  const ac = new AbortController();
  const p = aj.startAIJob({ url: '/x', body: {}, kind: 'ask', ref: 'r1', user: 'u', pollMs: 5, signal: ac.signal });
  await new Promise((r) => setTimeout(r, 30)); ac.abort(); await p;
  assert.strictEqual(store['qs.aijob.u.ask.r1'], 'aj_1', 'yoklama bırakılsa da kimlik kalır (iş sunucuda sürer)');
  script = [{ ok: true, status: 200, data: { job: job({ state: 'done', http_status: 200, result: { ok: 1 } }) }, error: null }];
  out = await aj.resumeAIJob({ kind: 'ask', ref: 'r1', user: 'u', pollMs: 0 });
  assert.deepStrictEqual(out.data, { ok: 1 });
  script = [];
  assert.strictEqual(await aj.resumeAIJob({ kind: 'ask', ref: 'r1', user: 'u' }), null, 'kayıt temizlendi');

  // 4) another user's job / missing job -> 404 -> cleared and null
  store['qs.aijob.u.ask.r2'] = 'aj_x';
  script = [{ ok: false, status: 404, data: null, error: 'nf' }];
  assert.strictEqual(await aj.resumeAIJob({ kind: 'ask', ref: 'r2', user: 'u' }), null);
  assert.strictEqual(store['qs.aijob.u.ask.r2'], undefined);

  // 5) cancel and error
  script = [{ ok: true, status: 202, data: { job: job({}) }, error: null }, { ok: true, status: 200, data: { job: job({ state: 'cancelled', error: 'iptal', error_en: 'cancelled' }) }, error: null }];
  out = await aj.startAIJob({ url: '/x', body: {}, kind: 'ask', user: 'u', pollMs: 0 });
  assert.strictEqual(out.cancelled, true);
  script = [{ ok: true, status: 202, data: { job: job({}) }, error: null }, { ok: true, status: 200, data: { job: job({ state: 'failed', http_status: 503, error: 'asistan yok', error_en: 'no assistant', result: { error: 'asistan yok' } }) }, error: null }];
  out = await aj.startAIJob({ url: '/x', body: {}, kind: 'ask', user: 'u', pollMs: 0 });
  assert.strictEqual(out.ok, false); assert.strictEqual(out.status, 503); assert.strictEqual(out.error, 'asistan yok');

  // 5b) the rule-based click returns the job with its new state; a job in state `rule` is still active (polling continues until it ends)
  script = [{ ok: true, status: 200, data: { job: job({ state: 'rule' }) }, error: null }];
  const rj = await aj.ruleNowAIJob('aj_1');
  assert.strictEqual(rj.state, 'rule');
  assert.ok(calls[calls.length - 1].url.endsWith('/aj_1/rule-now'));
  script = [{ ok: false, status: 500, data: null, error: 'x' }];
  assert.strictEqual(await aj.ruleNowAIJob('aj_1'), null);
  const ruleSeen = [];
  script = [{ ok: true, status: 202, data: { job: job({ state: 'warming' }) }, error: null }, { ok: true, status: 200, data: { job: job({ state: 'rule' }) }, error: null },
    { ok: true, status: 200, data: { job: job({ state: 'done', http_status: 200, result: { total: 3 } }) }, error: null }];
  out = await aj.startAIJob({ url: '/x', body: {}, kind: 'ask', user: 'u', pollMs: 0, onJob: (j) => j && ruleSeen.push(j.state) });
  assert.deepStrictEqual(ruleSeen, ['warming', 'rule', 'done']);
  assert.strictEqual(out.ok, true);

  // 6) notice: queued / waking up / running; not shown for an external model or a fast local job; buttons are conditional
  const h = (p) => renderToStaticMarkup(React.createElement(Notice.default, p));
  assert.ok(h({ job: job({ state: 'queued', queue_position: 3 }) }).includes('aiJob.queued{&quot;pos&quot;:3}'));
  assert.ok(h({ job: job({ state: 'waking' }) }).includes('aiJob.waking'));
  // R10-2: a question waiting for the prompt warm-up says so (not "queued"), keeps the rule-based button
  const warm = h({ job: job({ state: 'warming' }), onRuleNow: () => {}, onCancel: () => {} });
  assert.ok(warm.includes('aiJob.warming') && !warm.includes('aiJob.queued') && !warm.includes('aiJob.running'));
  assert.ok(warm.includes('local-model-rule-now') && warm.includes('local-model-cancel'));
  // R11-1: after the click the job says `rule`: the rule-based text, no rule-based button again, cancel stays; the notice shows at once (not "running" under 5 s)
  const rule = h({ job: job({ state: 'rule' }), onRuleNow: () => {}, onCancel: () => {} });
  assert.ok(rule.includes('aiJob.ruleBased') && !rule.includes('aiJob.warming') && !rule.includes('aiJob.queued') && !rule.includes('aiJob.running'));
  assert.ok(!rule.includes('local-model-rule-now') && rule.includes('local-model-cancel'));
  assert.strictEqual(Notice.noticePhase(job({ state: 'rule' })), 'rule');
  assert.ok(h({ job: job({ state: 'rule', elapsed_seconds: 0 }) }).includes('local-model-notice'));
  assert.ok(h({ job: job({}) }).includes('aiJob.running'));
  assert.ok(h({ job: job({}) }).includes('aiJob.notice'));
  assert.strictEqual(h({ job: job({}), external: true }), '');
  assert.strictEqual(h({ job: null, slow: false }), '');
  assert.ok(h({ job: null, slow: true }).includes('local-model-notice'));
  const none = h({ job: job({}) });
  assert.ok(!none.includes('local-model-cancel') && !none.includes('local-model-rule-now'));
  const both = h({ job: job({}), onCancel: () => {}, onRuleNow: () => {} });
  assert.ok(both.includes('local-model-cancel') && both.includes('local-model-rule-now'));
  assert.strictEqual(aj.mmss(125), '02:05');
  console.log('ai-job-fix124: tamam');
})().catch((e) => { console.error(e); process.exit(1); });
