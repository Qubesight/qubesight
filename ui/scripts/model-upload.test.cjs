// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Model upload engine (2.0.141, src/lib/modelUpload.ts) and the model error / label helpers (src/lib/localModel.ts), driven with a fake server:
 * chunk offsets, resume after offset_mismatch (uses `received`), retry with backoff on a network error, pause, cancel, verifying phase,
 * resume after a page reload, error-code mapping. Browserless. Usage: node scripts/model-upload.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const ts = require('typescript');
const root = path.resolve(__dirname, '..');
const src = path.join(root, 'src');
let passed = 0;
const pending = [];
function test(name, fn) {
  pending.push(Promise.resolve().then(fn).then(() => { passed++; console.log(`PASS ${name}`); }, (e) => { console.log(`FAIL ${name}\n  ${e && e.stack ? e.stack.split('\n').slice(0, 5).join('\n  ') : e}`); process.exitCode = 1; }));
}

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
const up = load(path.join(src, 'lib/modelUpload.ts'));
const lm = load(path.join(src, 'lib/localModel.ts'));
const API = '/api/v1/analysis/assistant/model';

const MIB = 1 << 20;
const fakeFile = (name, size) => ({ name, size, slice: (a, b) => ({ size: b - a, a, b, arrayBuffer: async () => new ArrayBuffer(8) }) });
const R = (status, body) => ({ status, body, code: lm.modelErrorCode(status, body) });
const ID = 'mu-' + 'a'.repeat(32);
const view = (o = {}) => ({ id: ID, filename: 'm.gguf', size: 20 * MIB, received: 0, state: 'receiving', ...o });
const LIMITS = { chunk_max_bytes: 64 * MIB, head_bytes: MIB, max_upload_bytes: 16 * 1024 * MIB, idle_timeout_seconds: 60, expire_seconds: 21600 };

// A scripted server: `chunk(offset, call)` and `complete(call)` / `get(call)` return responses; everything is recorded.
function harness(o = {}) {
  const log = [];
  const sleeps = [];
  const state = { chunkCalls: 0, completeCalls: 0, getCalls: 0, createCalls: 0 };
  const deps = {
    chunkHash: false,
    sha256: async () => 'ff'.repeat(32),
    chunkBytes: 8 * MIB,
    now: o.now,
    pollMs: 10,
    sleep: async (ms, ctl) => { sleeps.push(ms); if (o.onSleep) o.onSleep(ms, ctl); },
    async json(method, p, body) {
      log.push(`${method} ${p}`);
      if (method === 'GET' && p === `${API}/uploads`) return o.limits ? o.limits() : R(200, { limits: LIMITS, uploads: [] });
      if (method === 'POST' && p === `${API}/uploads`) { state.createCalls++; return o.create ? o.create(body, state) : R(201, { upload: view() }); }
      if (method === 'POST' && p.endsWith('/complete')) { state.completeCalls++; return o.complete ? o.complete(state) : R(200, { model: { name: 'm' } }); }
      if (method === 'GET') { state.getCalls++; return o.get ? o.get(state) : R(200, { upload: view({ state: 'done' }) }); }
      if (method === 'DELETE') return R(200, { upload: view() });
      return R(500, null);
    },
    async putChunk(id, offset, blob, sha, onProgress, ctl) {
      state.chunkCalls++;
      log.push(`PUT ${offset}-${blob.b}`);
      return o.chunk ? o.chunk(offset, blob, state, ctl) : R(200, { upload: view({ received: blob.b }) });
    },
  };
  return { deps, log, sleeps, state };
}

test('chunks go at 8 MiB offsets, the last one is short, then complete -> done', async () => {
  const h = harness({});
  const events = { phases: [], progress: [] };
  const out = await up.runModelUpload(h.deps, fakeFile('m.gguf', 20 * MIB), { stop: null }, { phase: (p) => events.phases.push(p), progress: (s) => events.progress.push(s) });
  assert.equal(out.kind, 'done');
  assert.deepEqual(h.log.filter((l) => l.startsWith('PUT')), [`PUT 0-${8 * MIB}`, `PUT ${8 * MIB}-${16 * MIB}`, `PUT ${16 * MIB}-${20 * MIB}`]);
  assert.equal(h.state.completeCalls, 1);
  assert.ok(events.phases.includes('verifying'));
  assert.equal(events.progress.at(-1), 20 * MIB);
});

test('POST uploads carries filename, size and the SHA-256 of the head', async () => {
  let sent;
  const h = harness({ create: (b) => { sent = b; return R(201, { upload: view() }); } });
  await up.runModelUpload(h.deps, fakeFile('m.gguf', 20 * MIB), { stop: null });
  assert.deepEqual(sent, { filename: 'm.gguf', size: 20 * MIB, head_sha256: 'ff'.repeat(32) });
});

test('resume: a partial upload returned with resumed:true continues at received and reports it', async () => {
  const h = harness({ create: () => R(200, { resumed: true, upload: view({ received: 16 * MIB }) }) });
  let from = -1;
  const out = await up.runModelUpload(h.deps, fakeFile('m.gguf', 20 * MIB), { stop: null }, { resumed: (n) => { from = n; } });
  assert.equal(out.kind, 'done');
  assert.equal(from, 16 * MIB);
  assert.deepEqual(h.log.filter((l) => l.startsWith('PUT')), [`PUT ${16 * MIB}-${20 * MIB}`]);
});

test('offset_mismatch: the client moves to the server\'s `received` and carries on from there', async () => {
  const h = harness({
    chunk: (offset, blob, st) => (st.chunkCalls === 2
      ? R(409, { code: 'offset_mismatch', received: 4 * MIB, error: 'ofset', upload: view({ received: 4 * MIB }) })
      : R(200, { upload: view({ received: blob.b }) })),
  });
  const out = await up.runModelUpload(h.deps, fakeFile('m.gguf', 20 * MIB), { stop: null });
  assert.equal(out.kind, 'done');
  const puts = h.log.filter((l) => l.startsWith('PUT'));
  assert.equal(puts[0], `PUT 0-${8 * MIB}`);
  assert.equal(puts[1], `PUT ${8 * MIB}-${16 * MIB}`); // refused
  assert.equal(puts[2], `PUT ${4 * MIB}-${12 * MIB}`); // resumed at received
});

test('a network error on a chunk is retried with growing backoff, then the upload goes on', async () => {
  const h = harness({ chunk: (offset, blob, st) => (st.chunkCalls <= 3 ? R(0, null) : R(200, { upload: view({ received: blob.b }) })) });
  const phases = [];
  const out = await up.runModelUpload(h.deps, fakeFile('m.gguf', 8 * MIB), { stop: null }, { phase: (p) => phases.push(p) });
  assert.equal(out.kind, 'done');
  assert.deepEqual(h.sleeps, [1000, 2000, 4000]);
  assert.ok(phases.includes('retrying'));
  // the same offset was resent each time
  assert.deepEqual(h.log.filter((l) => l.startsWith('PUT')), Array(4).fill(`PUT 0-${8 * MIB}`));
});

test('backoff resets after a chunk gets through', async () => {
  const h = harness({ chunk: (offset, blob, st) => ([1, 3].includes(st.chunkCalls) ? R(0, null) : R(200, { upload: view({ received: blob.b }) })) });
  await up.runModelUpload(h.deps, fakeFile('m.gguf', 20 * MIB), { stop: null });
  assert.deepEqual(h.sleeps, [1000, 1000]);
});

test('the network staying down past the retry window ends as upload_network (the partial file stays on the server)', async () => {
  let t = 0;
  const h = harness({ now: () => t, onSleep: (ms) => { t += 10 * 60 * 1000; }, chunk: () => R(0, null) });
  const out = await up.runModelUpload(h.deps, fakeFile('m.gguf', 8 * MIB), { stop: null });
  assert.equal(out.kind, 'failed');
  assert.equal(out.code, 'upload_network');
});

test('cancel during a backoff stops the run; cancel is reported, nothing more is sent', async () => {
  const ctl = { stop: null };
  const h = harness({ onSleep: (ms, c) => { c.stop = 'cancel'; }, chunk: () => R(0, null) });
  const out = await up.runModelUpload(h.deps, fakeFile('m.gguf', 8 * MIB), ctl);
  assert.equal(out.kind, 'cancelled');
  assert.equal(h.state.chunkCalls, 1);
});

test('pause keeps the upload id (the server keeps the partial file); resuming is a new run of the same file', async () => {
  const ctl = { stop: null };
  const h = harness({ chunk: (offset, blob, st, c) => { c.stop = 'pause'; return R(0, null); } });
  const out = await up.runModelUpload(h.deps, fakeFile('m.gguf', 20 * MIB), ctl);
  assert.deepEqual(out, { kind: 'paused', uploadId: ID });
  assert.ok(!h.log.some((l) => l.startsWith('DELETE')));
});

test('verifying: complete answers 202, the record is polled until it is done', async () => {
  const h = harness({
    complete: () => R(202, { code: 'verifying', error: 'doğrulama' }),
    get: (st) => R(200, { upload: view({ received: 8 * MIB, state: st.getCalls < 3 ? 'verifying' : 'done' }) }),
  });
  const phases = [];
  const out = await up.runModelUpload(h.deps, fakeFile('m.gguf', 8 * MIB), { stop: null }, { phase: (p) => phases.push(p) });
  assert.equal(out.kind, 'done');
  assert.equal(h.state.getCalls, 3);
  assert.equal(phases.filter((p) => p === 'verifying').length >= 1, true);
  assert.equal(h.state.completeCalls, 1); // the call is not repeated while verification runs
});

test('verifying: a failed record gives its code and message (sha_mismatch)', async () => {
  const h = harness({
    complete: () => R(202, { code: 'verifying' }),
    get: () => R(200, { upload: view({ state: 'failed', error: 'sha_mismatch', message: 'SHA-256 farklı', message_en: 'SHA-256 differs' }) }),
  });
  const out = await up.runModelUpload(h.deps, fakeFile('m.gguf', 8 * MIB), { stop: null });
  assert.equal(out.kind, 'failed');
  assert.equal(out.code, 'sha_mismatch');
  assert.equal(out.body.error_en, 'SHA-256 differs');
});

test('complete lost (network): the result is read from the record instead of failing', async () => {
  const h = harness({ complete: () => R(0, null), get: () => R(200, { upload: view({ state: 'done' }) }) });
  const out = await up.runModelUpload(h.deps, fakeFile('m.gguf', 8 * MIB), { stop: null });
  assert.equal(out.kind, 'done');
});

test('complete says incomplete: the client resumes at the received offset', async () => {
  const h = harness({ complete: (st) => (st.completeCalls === 1 ? R(409, { code: 'incomplete', received: 8 * MIB, size: 16 * MIB }) : R(200, { model: {} })) });
  const out = await up.runModelUpload(h.deps, fakeFile('m.gguf', 16 * MIB), { stop: null });
  assert.equal(out.kind, 'done');
  assert.equal(h.state.completeCalls, 2);
});

test('resume after a page reload: a record that is verifying is watched to the end; one that is receiving is reported paused', async () => {
  let n = 0;
  const h = harness({ get: () => R(200, { upload: view({ state: ++n < 3 ? 'verifying' : 'done' }) }) });
  const out = await up.watchVerifying(h.deps, ID, { stop: null });
  assert.equal(out.kind, 'done');
  assert.equal(n, 3);
  const h2 = harness({ get: () => R(200, { upload: view({ state: 'receiving', received: 4 * MIB }) }) });
  assert.deepEqual(await up.watchVerifying(h2.deps, ID, { stop: null }), { kind: 'paused', uploadId: ID });
});

test('fatal server codes end the run without retries and keep their code', async () => {
  for (const [status, code] of [[409, 'upload_busy'], [413, 'too_large'], [422, 'not_gguf'], [507, 'disk_full'], [409, 'head_mismatch'], [409, 'assistant_update_required']]) {
    const h = harness({ create: () => R(status, { code, error: 'x', upload: view() }) });
    const out = await up.runModelUpload(h.deps, fakeFile('m.gguf', 8 * MIB), { stop: null });
    assert.equal(out.kind, 'failed', code);
    assert.equal(out.code, code);
    assert.equal(h.sleeps.length, 0, code);
  }
  const h = harness({ chunk: () => R(422, { code: 'not_gguf', error: 'GGUF değil' }) });
  const out = await up.runModelUpload(h.deps, fakeFile('m.gguf', 8 * MIB), { stop: null });
  assert.equal(out.code, 'not_gguf');
  assert.equal(h.state.chunkCalls, 1);
});

test('chunk_hash is resent up to 3 times, then fails', async () => {
  const h = harness({ chunk: () => R(422, { code: 'chunk_hash' }) });
  const out = await up.runModelUpload(h.deps, fakeFile('m.gguf', 8 * MIB), { stop: null });
  assert.equal(out.code, 'chunk_hash');
  assert.equal(h.state.chunkCalls, 4);
});

test('client checks before any upload: not a .gguf name, larger than the limit', async () => {
  const h = harness({});
  assert.equal((await up.runModelUpload(h.deps, fakeFile('m.bin', MIB), { stop: null })).code, 'not_gguf');
  assert.equal(h.log.length, 0);
  const h2 = harness({ limits: () => R(200, { limits: { ...LIMITS, max_upload_bytes: 4 * MIB } }) });
  assert.equal((await up.runModelUpload(h2.deps, fakeFile('m.gguf', 8 * MIB), { stop: null })).code, 'too_large');
  assert.equal(h2.state.createCalls, 0);
  assert.equal(up.isGgufName('Model-Q4.GGUF'), true);
  assert.equal(up.isGgufName('x.gguf.exe'), false);
});

test('GET uploads failing with no_models_volume stops at once', async () => {
  const h = harness({ limits: () => R(409, { code: 'no_models_volume' }) });
  const out = await up.runModelUpload(h.deps, fakeFile('m.gguf', 8 * MIB), { stop: null });
  assert.equal(out.code, 'no_models_volume');
});

test('percent counts bytes in flight and never exceeds 100', () => {
  assert.equal(up.uploadPercent(100, 25, 25), 50);
  assert.equal(up.uploadPercent(100, 100, 10), 100);
  assert.equal(up.uploadPercent(0, 0), 0);
});

// ---- error mapping and labels ----
const dict = (loc) => {
  const flat = (o, pre = '', acc = {}) => { for (const [k, v] of Object.entries(o)) { const key = pre ? `${pre}.${k}` : k; if (v && typeof v === 'object') flat(v, key, acc); else acc[key] = String(v); } return acc; };
  return flat(load(path.join(src, `i18n/dictionaries/assistant.${loc}.ts`)).default);
};
const mk = (loc) => { const d = dict(loc); return (k, p) => (d[k] ?? k).replace(/\{(\w+)\}/g, (_, x) => (p && x in p ? String(p[x]) : `{${x}}`)); };

test('every model error code has a text in both languages', () => {
  for (const loc of ['tr', 'en']) {
    const d = dict(loc);
    for (const c of lm.MODEL_ERROR_CODES) assert.ok(d[`assistant.model.err.${c}`], `${loc} ${c}`);
  }
});

test('error text: the server\'s own sentence in the UI language, the dictionary otherwise', () => {
  const tEn = mk('en'); const tTr = mk('tr');
  const body = { code: 'disk_full', error: 'Disk dolu', error_en: 'Disk full' };
  assert.equal(lm.modelErrorText(tEn, 'en', 'disk_full', body), 'Disk full');
  assert.equal(lm.modelErrorText(tTr, 'tr', 'disk_full', body), 'Disk dolu');
  // English equals Turkish on the server -> error_en is absent: the one text is shown
  assert.equal(lm.modelErrorText(tEn, 'en', 'refused', { error: 'GGUF' }), 'GGUF');
  // no server text: dictionary (client-side codes)
  assert.equal(lm.modelErrorText(tEn, 'en', 'network', null), tEn('assistant.model.err.network'));
  assert.notEqual(tEn('assistant.model.err.network'), 'assistant.model.err.network');
  // unknown code never shows a raw key
  assert.equal(lm.modelErrorText(tEn, 'en', 'weird_code', null), tEn('assistant.model.err.internal'));
});

test('error code of a response: body code first, then the HTTP status', () => {
  assert.equal(lm.modelErrorCode(409, { code: 'upload_busy' }), 'upload_busy');
  assert.equal(lm.modelErrorCode(0, null), 'network');
  assert.equal(lm.modelErrorCode(403, null), 'forbidden');
  assert.equal(lm.modelErrorCode(507, null), 'disk_full');
  assert.equal(lm.modelErrorCode(200, null), '');
  assert.equal(lm.isNoLocalModel(409, { code: 'no_local_model' }), true);
  assert.equal(lm.isNoLocalModel(422, { code: 'no_local_model' }), false);
});

test('local model label: "Local model · name" when loaded, "(none loaded)" when not, plain while unknown', () => {
  const t = mk('en');
  assert.equal(lm.localModelLabel(t, lm.localModelInfo({ model_file: true, model_name: 'qwen2.5-7b' })), 'Local model · qwen2.5-7b');
  assert.equal(lm.localModelLabel(t, lm.localModelInfo({ model_file: false, model_name: '' })), 'Local model (none loaded)');
  assert.equal(lm.localModelLabel(t, lm.localModelInfo(null)), 'Local model');
  assert.equal(lm.localModelLabel(t, lm.localModelInfo({ model_file: true, model_name: '' })), 'Local model');
  assert.equal(lm.localModelLabel(mk('tr'), lm.localModelInfo({ model_file: true, model_name: 'x' })), 'Yerel model · x');
});

test('check tone follows the verdict', () => {
  assert.equal(lm.checkTone({ verdict: 'ok' }), 'ok');
  assert.equal(lm.checkTone({ verdict: 'weak' }), 'warn');
  assert.equal(lm.checkTone({ verdict: 'failed' }), 'danger');
  assert.equal(lm.checkTone({ verdict: 'unknown' }), 'neutral');
  assert.equal(lm.checkTone({ running: true, verdict: 'ok' }), 'running');
});

// 2.0.141: an assistant service created by 2.0.140 or earlier keeps its old start script after a patch and would never load a model: the status says so (definition),
// the card shows the action instead of the form, and the server's refusal reads in both languages.
test('assistantNeedsUpdate: only the outdated state asks for the update (unknown, current, none and a missing field do not)', () => {
  assert.equal(lm.assistantNeedsUpdate({ definition: { state: 'outdated', wrapper: 0, wrapper_required: 2, action: 'update_assistant' } }), true);
  for (const state of ['current', 'unknown', 'none']) assert.equal(lm.assistantNeedsUpdate({ definition: { state } }), false, state);
  assert.equal(lm.assistantNeedsUpdate({}), false);
  assert.equal(lm.assistantNeedsUpdate(null), false);
  assert.equal(lm.assistantNeedsUpdate(undefined), false);
});

test('outdatedNodes: lists the nodes with an old start script; a node of an older version (no field), a stale node and a node without a service are not named', () => {
  const nodes = [
    { node: 'a', service: true, definition: 'outdated' },
    { node: 'b', service: true, definition: 'current' },
    { node: 'c', service: true },
    { node: 'd', service: true, stale: true, definition: 'outdated' },
    { node: 'e', service: false, definition: 'outdated' },
    { node: 'f', service: true, definition: 'outdated' },
  ];
  assert.deepEqual(lm.outdatedNodes(nodes), ['a', 'f']);
  assert.deepEqual(lm.outdatedNodes(undefined), []);
});

test('assistant_update_required: the server\'s sentence wins; the dictionary names the action in both languages; it is a known code', () => {
  assert.ok(lm.MODEL_ERROR_CODES.includes('assistant_update_required'));
  const t = (loc) => (k, p) => { const v = dict(loc)[k] || k; return p ? v.replace(/\{(\w+)\}/g, (_, n) => String(p[n])) : v; };
  const body = { code: 'assistant_update_required', error: 'eski betik', error_en: 'old script' };
  assert.equal(lm.modelErrorText(t('en'), 'en', 'assistant_update_required', body), 'old script');
  assert.equal(lm.modelErrorText(t('tr'), 'tr', 'assistant_update_required', body), 'eski betik');
  assert.match(lm.modelErrorText(t('en'), 'en', 'assistant_update_required'), /Update the assistant service first/);
  assert.match(lm.modelErrorText(t('tr'), 'tr', 'assistant_update_required'), /Önce asistan servisini güncelleyin/);
  assert.equal(lm.modelErrorCode(409, body), 'assistant_update_required');
});

test('the banner texts name the one action in both languages: ./install.sh --update-assistant and Re-render node files', () => {
  for (const [loc, rerender] of [['en', 'Re-render node files'], ['tr', 'Düğüm dosyalarını yeniden üret']]) {
    const d = dict(loc);
    for (const k of ['title', 'body', 'stepsTitle', 'single', 'cluster', 'nodes', 'why', 'readOnly']) assert.ok(d[`assistant.model.outdated.${k}`], `${loc} ${k}`);
    assert.ok(d['assistant.model.outdated.single'].includes('./install.sh --update-assistant'), loc);
    assert.ok(d['assistant.model.outdated.cluster'].includes(rerender), loc);
    assert.ok(d['assistant.model.outdated.nodes'].includes('{names}'), loc);
    assert.ok(d['assistant.card.nodes.oldScript'] && d['assistant.card.nodes.oldScriptHint'].includes(rerender), loc);
  }
});

test('the model card hides the upload form while the start script is outdated and shows the action (static check of the component)', () => {
  const card = fs.readFileSync(path.join(src, 'components/threats/AssistantModelCard.tsx'), 'utf8');
  assert.match(card, /const outdated = assistantNeedsUpdate\(st\)/);
  assert.match(card, /\{canEdit && st\.local_models_dir && !outdated && \(/, 'the action row (upload, incoming, check, remove) must not render while outdated');
  assert.match(card, /testId="assistant-model-outdated"/);
});

// ---- 2.0.141 lab findings: stale ready list (F-stale), per-node context state (F-ctx-cluster), wait for running requests ----

test('the ready list is read fresh and follows the status (the 60 s GET cache kept the deactivated model "Active")', () => {
  const card = fs.readFileSync(path.join(src, 'components/threats/AssistantModelCard.tsx'), 'utf8');
  const load = card.slice(card.indexOf('const loadIncoming = useCallback'), card.indexOf('const toggleIncoming'));
  assert.match(load, /bypassCache: true/, 'the list must bypass the client cache');
  assert.match(load, /useCache: false/);
  // an open list is read again whenever the active model, an activation or an upload changes (activate finished, deactivate, delete, upload done, cluster copy arrived)
  assert.match(card, /const listSig = `\$\{hasModel \? 1 : 0\}\|\$\{active\?\.sha256 \?\? ''\}/);
  assert.match(card, /if \(showIncoming\) void loadIncoming\(\);\s*\n\s*\}, \[listSig, showIncoming, loadIncoming\]\)/);
  // every action that changes the list reads it again
  assert.match(card, /await reload\(\);\s*\n\s*if \(showIncoming\) await loadIncoming\(\);/, 'deactivate');
  assert.match(card, /await loadIncoming\(\);\s*\n\s*\} finally \{ setBusy\(false\); \}/, 'delete');
});

const GIB = 1024 ** 3;
const est = (tokens, needGiB, fits) => ({ tokens, kv_bytes: 0, need_bytes: needGiB * GIB, fits });

test('nodeContextView: a node that fell back to 4096 because its own limit is too small says so with its numbers', () => {
  const v = lm.nodeContextView({ node: 'node-2', service: true, wrapper: 3, context_tokens: 4096, context_asked: 32768, context_phase: 'fallback', memory_limit_bytes: 6 * GIB, context_estimates: [est(16384, 8, false), est(32768, 11.4, false)] });
  assert.equal(v.state, 'fallback');
  assert.equal(v.applied, 4096);
  assert.equal(v.asked, 32768);
  assert.equal(v.limit, 6 * GIB);
  assert.equal(v.need, 11.4 * GIB);
  assert.equal(v.doesNotFit, true);
  assert.equal(lm.raiseToGiB(v.need), 12);
  // fell back, but no estimate for the model (metadata unreadable): the reason is not claimed
  const g = lm.nodeContextView({ node: 'n', service: true, wrapper: 3, context_tokens: 4096, context_asked: 32768, context_phase: 'fallback', memory_limit_bytes: 6 * GIB });
  assert.equal(g.state, 'fallback');
  assert.equal(g.doesNotFit, false);
  // the estimate fits this node's limit: not claimed either
  assert.equal(lm.nodeContextView({ node: 'n', service: true, wrapper: 3, context_tokens: 4096, context_asked: 8192, context_phase: 'fallback', memory_limit_bytes: 12 * GIB, context_estimates: [est(8192, 4, true)] }).doesNotFit, false);
});

test('nodeContextView: a node the start script stepped down after two kills carries the reason oom; the card says so and the raise hint covers the limit', () => {
  const v = lm.nodeContextView({ node: 'node-2', service: true, wrapper: 4, context_tokens: 8192, context_asked: 16384, context_phase: 'fallback', context_reason: 'oom', memory_limit_bytes: 6 * GIB, context_estimates: [{ ...est(16384, 5, false), measured: 'oom' }] });
  assert.equal(v.state, 'fallback');
  assert.equal(v.reason, 'oom');
  assert.equal(v.applied, 8192);
  assert.equal(v.asked, 16384);
  // no reason on a node that is not stepped down, and none claimed for a start failure's old fall-back
  assert.equal(lm.nodeContextView({ node: 'n', service: true, wrapper: 4, context_tokens: 16384, context_asked: 16384, context_phase: 'ok', memory_limit_bytes: 12 * GIB }).reason, undefined);
  const card = fs.readFileSync(path.join(__dirname, '..', 'src/components/threats/AssistantCard.tsx'), 'utf8');
  const ctl = fs.readFileSync(path.join(__dirname, '..', 'src/components/threats/AssistantContextControl.tsx'), 'utf8');
  assert.match(card, /v\.reason === 'oom'\s*\n\s*\? t\('assistant\.model\.ctx\.nodeFallbackOom'/, 'the node note has an oom text');
  assert.match(ctl, /ctx\.reason === 'oom' \? 'assistant\.model\.ctx\.fallbackOom'/, 'the context control has an oom text');
  assert.match(ctl, /ctx\.reason === 'oom' && <InfoHint text=\{t\('assistant\.model\.ctx\.nodeRaise'/, 'with the (i) hint that says how to raise the limit');
  for (const lang of ['en', 'tr']) {
    const d = fs.readFileSync(path.join(__dirname, '..', `src/i18n/dictionaries/assistant.${lang}.ts`), 'utf8');
    assert.match(d, /fallbackOom:/, lang);
    assert.match(d, /nodeFallbackOom:/, lang);
  }
});

test('node notes: the colon belongs to the node name (no stray ":" before the text); the slow-route line and the very-slow badge have TR+EN texts and an (i) hint', () => {
  const card = fs.readFileSync(path.join(__dirname, '..', 'src/components/threats/AssistantCard.tsx'), 'utf8');
  assert.match(card, /<span className="font-mono">\{n\.node\}:<\/span>/, 'the colon is inside the node name span');
  assert.doesNotMatch(card, /<\/span>:\s*\n\s*\{v\.reason/, 'no bare ":" text node in the flex row');
  assert.match(card, /n\.uses_reason === 'slow' && n\.uses_via === 'peer'/);
  assert.match(card, /assistant\.card\.nodes\.usesPeerSlowHint/);
  assert.match(card, /n\.model_slow && /);
  for (const lang of ['en', 'tr']) {
    const d = fs.readFileSync(path.join(__dirname, '..', `src/i18n/dictionaries/assistant.${lang}.ts`), 'utf8');
    for (const k of ['usesPeerSlow:', 'usesPeerSlowHint:', 'slowBadge:', 'slowHint:']) assert.ok(d.includes(k), `${lang} ${k}`);
  }
  const v = lm.nodeContextView({ node: 'n', service: true, wrapper: 4, context_tokens: 16384, context_asked: 16384, context_phase: 'ok', memory_limit_bytes: 6 * GIB, model_slow: true });
  assert.equal(v.state, 'ok');
});

test('nodeContextView: ok, restarting, waiting for running requests, old script, no data', () => {
  const base = { node: 'n', service: true, wrapper: 3, context_tokens: 16384, context_asked: 16384, memory_limit_bytes: 12 * GIB };
  assert.equal(lm.nodeContextView({ ...base, context_phase: 'ok' }).state, 'ok');
  assert.equal(lm.nodeContextView(base).state, 'ok', 'a node of an older version without the new fields is not called anything else');
  assert.equal(lm.nodeContextView({ ...base, context_asked: 8192, context_phase: 'restarting' }).state, 'restarting');
  const w = lm.nodeContextView({ ...base, context_asked: 8192, context_phase: 'restarting', context_waiting_requests: 2 });
  assert.equal(w.state, 'waiting');
  assert.equal(w.waiting, 2);
  assert.equal(w.asked, 8192);
  assert.equal(lm.nodeContextView({ node: 'n', service: true, wrapper: 2 }).state, 'needs_update');
  assert.equal(lm.nodeContextView({ node: 'n', service: true, wrapper: 2 }).applied, 4096);
  for (const n of [{ node: 'n', service: true }, { node: 'n', service: false, wrapper: 3 }, { node: 'n', service: true, wrapper: 3, stale: true }]) assert.equal(lm.nodeContextView(n), null);
});

test('the node table shows applied, asked and limit per node and a line for a node that fell back (static check)', () => {
  const card = fs.readFileSync(path.join(src, 'components/threats/AssistantCard.tsx'), 'utf8');
  assert.match(card, /key: 'ctxAsked'/);
  assert.match(card, /key: 'ctxLimit'/);
  assert.match(card, /assistant-node-ctx-note-\$\{n\.node\}/);
  assert.match(card, /assistant\.model\.ctx\.nodeRaise/, 'the (i) hint says how to raise the limit on that node');
  const control = fs.readFileSync(path.join(src, 'components/threats/AssistantContextControl.tsx'), 'utf8');
  assert.match(control, /testId="assistant-context-waiting"/);
  assert.match(control, /ctx\.waiting_requests/);
});

test('the new context texts exist in both languages with the same placeholders', () => {
  for (const k of ['waiting', 'nodeAsked', 'nodeLimit', 'nodeFallback', 'nodeFallbackFit', 'nodeFallbackGeneric', 'nodeRaise', 'nodeWaiting', 'nodeWaitingHint', 'nodeRestarting']) {
    const en = dict('en')[`assistant.model.ctx.${k}`];
    const tr = dict('tr')[`assistant.model.ctx.${k}`];
    assert.ok(en && tr, k);
    const ph = (x) => [...x.matchAll(/\{(\w+)\}/g)].map((m) => m[1]).sort().join(',');
    assert.equal(ph(en), ph(tr), `${k}: placeholders differ`);
  }
  assert.match(dict('en')['assistant.model.ctx.nodeFallbackFit'], /limit \{limit\}, estimate \{need\}/);
  assert.match(dict('en')['assistant.model.ctx.nodeRaise'], /ASSISTANT_MEMORY=\{g\}G/);
});

Promise.all(pending).then(() => { console.log(`\n${passed}/${pending.length} passed`); });
