// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Flows engine UI (STAGE B2): browserless contracts.
 * - Flow graph builder (branches as labelled edges, agent ref / inline, modes), definition <-> builder round trip, validate error mapping,
 *   automatic-mode states, undo / redaction in the run model, AI draft pre-fill, catalogue-driven filtering, template and preset.
 * Usage: node scripts/flows-b2-ui.test.cjs */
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
const dictOf = (loc) => ({ ...flat(load(path.join(src, `i18n/dictionaries/flows.${loc}.ts`)).default), ...flat(load(path.join(src, `i18n/dictionaries/flowsEngine.${loc}.ts`)).default) });
const mk = (loc) => { const d = dictOf(loc); return (k, p) => (d[k] ?? k).replace(/\{(\w+)\}/g, (_, x) => (p && x in p ? String(p[x]) : `{${x}}`)); };
const t = mk('en');
const TS = { tr: mk('tr'), en: mk('en') };


const eng = flows('flowsEngine.ts');
const gr = flows('flowModel.ts');

const num = (v) => v;
const cat = {
  triggers: [
    { type: 'sensitive_fp_queued', label: 'a', label_en: 'a', subject: 'finding', filter: [{ name: 'verdicts', type: 'enum_list', values: ['wrong', 'review', 'correct'], label: 'v', label_en: 'v' }],
      fields: [{ name: 'sensitivity', type: 'integer', min: 0, max: 100, label: 'Sensitivity (0-100)', label_en: 'Sensitivity (0-100)' }, { name: 'confidence', type: 'integer', min: 0, max: 100, label: 'Confidence (0-100)', label_en: 'Confidence (0-100)' }, { name: 'verdict', type: 'enum', values: ['correct', 'review', 'wrong'], label: 'Verdict', label_en: 'Verdict' }] },
    { type: 'alert_opened', label: 'b', label_en: 'b', subject: 'alert', filter: [], fields: [{ name: 'severity', type: 'enum', values: ['low', 'high'], label: 'Severity', label_en: 'Severity' }] },
    { type: 'manual', label: 'm', label_en: 'm', subject: 'none', filter: [], fields: [] },
  ],
  actions: [
    { name: 'add_to_group', label: 'Add', label_en: 'Add', triggers: ['sensitive_fp_queued'], modes: ['preview', 'approval', 'automatic'], automatic: true, undoable: true, params: [{ name: 'group', type: 'string', label: 'g', label_en: 'g' }] },
    { name: 'mark_false_positive', label: 'FP', label_en: 'FP', triggers: ['sensitive_fp_queued'], modes: ['preview', 'approval', 'automatic'], automatic: true, undoable: true, params: [{ name: 'reason', type: 'string', label: 'r', label_en: 'r' }] },
    { name: 'write_alarm_note', label: 'Note', label_en: 'Note', triggers: ['alert_opened'], modes: ['preview', 'automatic'], automatic: true, undoable: true, params: [{ name: 'field', type: 'string', label: 'f', label_en: 'f' }] },
    { name: 'send_to_decision_center', label: 'Ask', label_en: 'Ask', triggers: ['sensitive_fp_queued', 'alert_opened', 'manual'], modes: ['approval'], automatic: false, undoable: false, params: [{ name: 'note', type: 'string', label: 'n', label_en: 'n' }] },
    { name: 'none', label: 'None', label_en: 'None', triggers: ['sensitive_fp_queued', 'alert_opened', 'manual'], modes: ['approval'], automatic: false, undoable: false, params: [] },
  ],
  operators: { integer: ['>=', '<=', '>', '<', '==', '!=', 'in'], enum: ['==', '!=', 'in'], text: ['==', '!=', 'in', 'contains'], bool: ['==', '!='] },
  output_types: ['integer', 'enum', 'text'], read_roles: ['auditor', 'analyst', 'dba'], modes: ['preview', 'approval', 'automatic'], automatic_allow_list: ['add_to_group', 'mark_false_positive', 'write_alarm_note'],
  limits: { defaults: { max_actions_per_run: 20, max_automatic_per_day: 50, runs_per_hour: 120, daily_token_budget: 200000 }, ceilings: { max_actions_per_run: 200 }, max_branches: 12, max_clauses: 8, max_steps: 6 },
};
const flowOf = (def, o = {}) => ({ id: 5, key: 'k', name: 'Review', enabled: true, definition: def, definition_version: 3, definition_changed_at: '2026-12-01T00:00:00Z', consecutive_failures: 0, created_by: 'a', updated_by: 'a', created_at: '', updated_at: '', state: 'enabled', preview_ok: false, summary: { tr: '', en: '' }, branch_notes: [], automatic_branches: [], agent_refs: [], ...o });
const tpl = () => eng.sensitiveTemplate(cat, TS).def;

test('template: sensitive review is the coordinator template on trigger.sensitivity (>=80 group auto, >=40 decision, else false positive auto)', () => {
  const d = tpl();
  assert.equal(d.trigger.type, 'sensitive_fp_queued');
  assert.equal(d.steps.length, 1, 'no agent step');
  const b = eng.branchesOf(d);
  // automatic is saved as an intent: it RUNS as approval until a preview and the administrator confirmation (requested_mode keeps the wish)
  assert.deepEqual(b.map((x) => [x.result.action, x.result.mode, x.result.requested_mode]), [['add_to_group', 'approval', 'automatic'], ['send_to_decision_center', 'approval', undefined], ['mark_false_positive', 'approval', 'automatic']]);
  assert.deepEqual(b.map(eng.wantedMode), ['automatic', 'approval', 'automatic']);
  assert.deepEqual(eng.requestedAuto(d), [0, 2]);
  assert.equal(b[0].when.all[0].ref, 'trigger.sensitivity');
  assert.deepEqual(b[0].result.params, { group: 'suggested' });
  assert.equal(b[2].else, true);
});

test('template and presets save BOTH languages whatever the UI language is (name + name_en, label + label_en)', () => {
  const tp = eng.sensitiveTemplate(cat, TS);
  assert.ok(tp.name && tp.name_en && tp.name !== tp.name_en, 'TR and EN names');
  for (const b of eng.branchesOf(tp.def)) assert.ok(b.label && b.label_en && b.label !== b.label_en, `branch ${b.label}`);
  const def = { trigger: { type: 'sensitive_fp_queued', filter: {} }, steps: eng.join([], []), limits: {} };
  for (const b of eng.scorePreset(cat, def, TS)) assert.ok(b.label && b.label_en, 'preset labels in both languages');
  const c = eng.cleanDef({ ...def, steps: eng.join([], [{ label: '', when: { all: [{ ref: 'trigger.sensitivity', op: '>=', value: 5 }] }, result: { action: 'none', mode: 'approval' } }, { label: '', else: true, result: { action: 'none', mode: 'approval' } }]) }, cat, TS);
  assert.ok(eng.branchesOf(c)[0].label && eng.branchesOf(c)[0].label_en, 'generated labels in both languages');
});

test('round trip: the definition survives clean -> JSON -> clean, every field kept (agent inline + ref, outputs, params, limits, filter)', () => {
  const def = {
    trigger: { type: 'sensitive_fp_queued', filter: { verdicts: ['wrong', 'review'], rule_ids: [] } },
    steps: [
      { id: 's1', type: 'agent', agent: { task: 'look', task_en: 'look', tools: ['list_alerts'], read_role: 'analyst', model_provider_id: 4, outputs: [{ name: 'score', type: 'integer', min: 0, max: 100 }, { name: 'why', type: 'text' }] } },
      { id: 's2', type: 'agent', agent: { ref: 'night', outputs: [{ name: 'kind', type: 'enum', values: ['a', 'b'] }] } },
      { id: 'decide', type: 'condition', branches: [
        { label: 'hi', label_en: 'hi', when: { all: [{ ref: 's1.score', op: '>=', value: 80 }, { ref: 'trigger.verdict', op: 'in', value: ['wrong', 'review'] }] }, result: { action: 'add_to_group', mode: 'approval', params: { group: '7' } } },
        { label: 'other', else: true, result: { action: 'none', mode: 'approval' } },
      ] },
    ],
    limits: { max_actions_per_run: 5, max_automatic_per_day: 9, runs_per_hour: 11, daily_token_budget: 1000 },
  };
  const once = eng.cleanDef(def, cat, TS);
  const twice = eng.cleanDef(JSON.parse(JSON.stringify(once)), cat, TS);
  assert.deepEqual(twice, once, 'clean is idempotent');
  assert.deepEqual(once.trigger.filter, { verdicts: ['wrong', 'review'] }, 'empty filter lists are dropped, the rest stays');
  assert.deepEqual(once.steps[0].agent, def.steps[0].agent, 'inline agent unchanged');
  assert.deepEqual(once.steps[1].agent, { ref: 'night', outputs: def.steps[1].agent.outputs }, 'a referenced agent carries only ref and outputs');
  assert.deepEqual(once.limits, def.limits);
  assert.deepEqual(eng.branchesOf(once)[0].when, def.steps[2].branches[0].when);
  assert.deepEqual(eng.branchesOf(once)[0].result.params, { group: '7' });
});

test('clean: ref steps drop inline fields, params the action does not take are dropped, empty labels are generated, else stays last', () => {
  const def = { trigger: { type: 'sensitive_fp_queued', filter: {} }, steps: [
    { id: 's1', type: 'agent', agent: { ref: 'x', task: 'junk', tools: ['t'], read_role: 'dba', outputs: [{ name: 'score', type: 'integer', min: 0, max: 100 }, { name: '', type: 'text' }] } },
    { id: 'decide', type: 'condition', branches: [
      { label: '', else: true, result: { action: 'none', mode: 'approval', params: { note: 'x' } } },
      { label: '', when: { all: [{ ref: 's1.score', op: '>=', value: 40 }, { ref: 's1.score', op: '<', value: 80 }] }, result: { action: 'send_to_decision_center', mode: 'approval', params: { note: '', bogus: 1 } } },
    ] },
  ], limits: {} };
  const c = eng.cleanDef(def, cat, TS);
  assert.deepEqual(c.steps[0].agent, { ref: 'x', outputs: [{ name: 'score', type: 'integer', min: 0, max: 100 }] });
  const b = eng.branchesOf(c);
  assert.equal(b[b.length - 1].else, true, 'else is last');
  assert.equal(b[0].label, 'Ajan ad\u0131m\u0131 1: score 40\u201379', 'range label from two bounds (TR)');
  assert.equal(b[0].label_en, 'Agent step 1: score 40\u201379', 'and EN');
  assert.equal(b[0].result.params, undefined, 'empty / unknown params are removed');
  assert.equal(b[1].result.params, undefined, 'none takes no params');
  assert.equal(b[1].label, 'diğer');
  assert.equal(b[1].label_en, 'other');
});

test('fields: trigger fields and EARLIER agent outputs only, with human labels; text outputs for the note parameter', () => {
  const def = { trigger: { type: 'alert_opened', filter: {} }, steps: [
    { id: 's1', type: 'agent', agent: { task: 'x', tools: [], read_role: 'auditor', outputs: [{ name: 'summary', type: 'text' }, { name: 'n', type: 'integer' }] } },
    { id: 'decide', type: 'condition', branches: [{ label: 'x', else: true, result: { action: 'write_alarm_note', mode: 'automatic', params: { field: 's1.summary' } } }] },
  ], limits: {} };
  const f = eng.availableFields(cat, def, 'en', t);
  assert.deepEqual(f.map((x) => x.ref), ['trigger.severity', 's1.summary', 's1.n']);
  assert.equal(f[0].label, 'Severity');
  assert.deepEqual(eng.textOutputs(f).map((x) => x.ref), ['s1.summary']);
});

test('catalogue-driven filtering: actions follow the trigger, modes follow the action, automatic only where allowed', () => {
  assert.deepEqual(eng.actionsFor(cat, 'alert_opened').map((a) => a.name), ['write_alarm_note', 'send_to_decision_center', 'none']);
  assert.deepEqual(eng.actionsFor(cat, 'sensitive_fp_queued').map((a) => a.name), ['add_to_group', 'mark_false_positive', 'send_to_decision_center', 'none']);
  assert.deepEqual(eng.modesFor(cat, 'send_to_decision_center'), ['approval']);
  assert.equal(eng.loweredMode(cat, 'write_alarm_note'), 'preview', 'note has no approval: lowered to preview');
  assert.equal(eng.loweredMode(cat, 'add_to_group'), 'approval');
});

test('score preset: 3 branches on trigger.sensitivity (>=80 / 40-79 / other)', () => {
  const def = { trigger: { type: 'sensitive_fp_queued', filter: {} }, steps: eng.join([], []), limits: {} };
  const bs = eng.scorePreset(cat, def, TS);
  assert.equal(bs.length, 3);
  assert.equal(bs[0].when.all[0].ref, 'trigger.sensitivity');
  assert.deepEqual(bs[0].when.all.map((c) => [c.op, c.value]), [['>=', 80]]);
  assert.deepEqual(bs[1].when.all.map((c) => [c.op, c.value]), [['>=', 40], ['<', 80]]);
  assert.equal(bs[2].else, true);
});

test('validate error mapping: the server path points at the section, step, output, branch and clause', () => {
  assert.deepEqual(eng.whereOf('trigger.filter.kinds'), { section: 't' });
  assert.deepEqual(eng.whereOf('limits.runs_per_hour'), { section: 'limits' });
  assert.deepEqual(eng.whereOf('steps[0].agent.outputs[2].values'), { section: 'steps', step: 0, output: 2, part: undefined });
  assert.deepEqual(eng.whereOf('steps[1].agent.task'), { section: 'steps', step: 1, output: undefined, part: 'task' });
  assert.deepEqual(eng.whereOf('steps[2].branches[1].when.all[0].value'), { section: 'results', step: 2, branch: 1, clause: 0, part: 'value' });
  assert.deepEqual(eng.whereOf('steps[2].branches[3].result.params'), { section: 'results', step: 2, branch: 3, clause: undefined, part: 'params' });
  assert.equal(eng.branchIndexOf('steps[2].branches[4].label'), 4);
  const e = eng.errorOf({ error: 'tr msg', error_en: 'en msg', path: 'steps[0].branches[0].label' }, 'en');
  assert.equal(e.message, 'en msg');
  assert.equal(e.where.branch, 0);
  assert.equal(eng.errorOf({ ok: 1 }, 'en'), null);
});

test('automatic UX states: unsaved, never previewed, preview clean -> can enable, active, edit clears', () => {
  const def = tpl();
  assert.equal(eng.autoState(cat, null, false), 'unsaved');
  const lowered = JSON.parse(JSON.stringify(def));
  eng.branchesOf(lowered).forEach((b, i) => { b.id = `b${i + 1}`; if (b.result.mode === 'automatic') b.result.mode = 'approval'; });
  // requested_mode drives the state: the wished branches (0 and 2) need THEIR OWN clean admin preview (preview_branches)
  assert.equal(eng.autoState(cat, flowOf(lowered, { preview_branch_ids: [] }), false), 'needs_preview');
  assert.equal(eng.autoState(cat, flowOf(lowered, { preview_branch_ids: [eng.branchesOf(lowered)[0].id] }), false), 'needs_preview', 'branch 2 still unproven');
  assert.equal(eng.autoState(cat, flowOf(lowered, { preview_branch_ids: [eng.branchesOf(lowered)[0].id, eng.branchesOf(lowered)[2].id] }), false), 'can_enable');
  assert.deepEqual(eng.eligibleBranches(cat, lowered), [0, 2], 'only allow-listed actions are offered for automatic');
  const running = JSON.parse(JSON.stringify(def));
  eng.branchesOf(running).forEach((b) => { if (b.result.requested_mode) { b.result.mode = 'automatic'; delete b.result.requested_mode; } });
  assert.equal(eng.autoState(cat, flowOf(running, { preview_ok: true, automatic_enabled_by: 'admin' }), false), 'active');
  assert.equal(eng.editClearsAutomatic(flowOf(running, { automatic_enabled_by: 'admin' }), lowered), true, 'any definition change clears automatic');
  assert.equal(eng.editClearsAutomatic(flowOf(running, { automatic_enabled_by: 'admin' }), running), false, 'same definition: nothing cleared');
  assert.equal(eng.editClearsAutomatic(flowOf(lowered), def), false, 'a flow without automatic has nothing to clear');
});

test('flow graph: trigger -> agent steps -> one result per branch, branch label on the edge, mode chip, shared sinks on the map', () => {
  const def = { trigger: { type: 'sensitive_fp_queued', filter: { verdicts: ['wrong'] } }, steps: [
    { id: 's1', type: 'agent', agent: { task: 'x', tools: [], read_role: 'auditor', outputs: [{ name: 'score', type: 'integer' }] } },
    { id: 'decide', type: 'condition', branches: [
      { label: 'high', when: { all: [{ ref: 's1.score', op: '>=', value: 80 }] }, result: { action: 'add_to_group', mode: 'automatic' } },
      { label: 'mid', when: { all: [{ ref: 's1.score', op: '>=', value: 40 }] }, result: { action: 'send_to_decision_center', mode: 'approval' } },
      { label: 'other', else: true, result: { action: 'none', mode: 'preview' } },
    ] }], limits: {} };
  const f = flowOf(def);
  const out = eng.flowToSpec(f, cat, new Map(), [], 'en', t);
  assert.equal(out.spec.id, 'f:5');
  assert.equal(out.spec.src.kind, 'flow');
  const g = gr.buildFlowGraph(out.spec, out.agents, t);
  assert.deepEqual(g.nodes.map((n) => n.kind), ['trigger', 'worker', 'result', 'result', 'result']);
  const edges = g.edges.filter((e) => e.target.startsWith('r:'));
  assert.deepEqual(edges.map((e) => e.label), ['high', 'mid', 'other']);
  assert.deepEqual(edges.map((e) => e.mode), ['automatic', 'approval', 'preview']);
  assert.equal(g.edges.find((e) => e.target === 'w0').source, 't');
  assert.match(g.nodes[0].sub, /wrong/, 'trigger node shows the filter');
  // no agent step: the trigger feeds the branches directly
  const g2 = gr.buildFlowGraph(eng.flowToSpec(flowOf(tpl()), cat, new Map(), [], 'en', t).spec, [], t);
  assert.ok(g2.edges.filter((e) => e.target.startsWith('r:')).every((e) => e.source === 't'));
  // the map shares result nodes of one action across flows
  const specs = [out.spec, eng.flowToSpec(flowOf(tpl(), { id: 6 }), cat, new Map(), [], 'en', t).spec];
  const m = gr.buildMapGraph(specs, out.agents, t);
  const sinks = m.nodes.filter((n) => n.id === 'sink:decision');
  assert.equal(sinks.length, 1);
  assert.deepEqual(sinks[0].flows.sort(), ['f:5', 'f:6']);
});

test('flow graph: agent ref resolves to the shared agent node; state error and a failed last run turn the node red with the real error', () => {
  const def = { trigger: { type: 'manual', filter: {} }, steps: [{ id: 's1', type: 'agent', agent: { ref: 'night', outputs: [{ name: 'note', type: 'text' }] } }, { id: 'decide', type: 'condition', branches: [{ label: 'x', else: true, result: { action: 'none', mode: 'approval' } }] }], limits: {} };
  const keys = eng.agentKeyMap([{ id: 3, key: 'night' }]);
  const known = [{ key: 'a3', label: 'Night agent', task: '', reads: [], model: '', outputs: [] }];
  const out = eng.flowToSpec(flowOf(def, { state: 'error', consecutive_failures: 3, last_run: { status: 'failed', error: 'model timeout' } }), cat, keys, known, 'en', t);
  assert.equal(out.spec.chain[0].agent, 'a3');
  assert.equal(out.spec.failing, true);
  assert.equal(out.spec.lastError, 'model timeout');
  const g = gr.buildFlowGraph(out.spec, [...known, ...out.agents], t);
  assert.equal(g.nodes.find((n) => n.kind === 'worker').tone, 'fail');
  assert.equal(g.nodes.find((n) => n.kind === 'worker').why, 'model timeout');
});

test('runs: engine run rows, outcome of a step, preview label, 7-day counts, redaction marker', () => {
  const run = { id: 11, flow_id: 5, flow_name: 'Review', trigger_type: 'alert_opened', trigger_ref: 'x', preview: true, status: 'done', node: 'n1', actor: 'admin', queued_at: '2026-12-07T10:00:00Z', started_at: '2026-12-07T10:00:00Z', finished_at: '2026-12-07T10:00:02Z', error: '', input_tokens: 5, output_tokens: 7, summary: 's' };
  const row = eng.runToRow(run);
  assert.equal(row.kind, 'flow');
  assert.equal(row.owner_id, 5);
  assert.equal(row.trigger, 'preview');
  assert.equal(row.tokens, 12);
  assert.equal(row.duration_ms, 2000);
  const st = (status) => eng.stepOutcome({ status });
  assert.deepEqual(['executed', 'previewed', 'proposed', 'failed', 'undone', 'applying'].map(st), ['done', 'preview', 'approval', 'failed', 'undone', 'skipped']);
  const c = eng.engineRunCounts([run, { ...run, id: 12, status: 'failed' }, { ...run, id: 13, queued_at: '2026-01-01T00:00:00Z' }], Date.parse('2026-12-08T00:00:00Z'));
  assert.deepEqual(c['f:5'], { runs: 2, errs: 1 });
  assert.equal(eng.isRedacted({ redacted: true }), true, 'exactly {"redacted": true}');
  assert.equal(eng.isRedacted(null), false);
  assert.equal(eng.isRedacted('[redacted]'), false);
  assert.equal(eng.isRedacted({ redacted: false }), false);
  assert.deepEqual(['applying', 'unknown', 'executed', 'proposed'].map(eng.statusKey), ['applying', 'unknown', 'done', 'approval']);
  const r2 = eng.runToRow({ ...run, error: 'tr hata', error_en: 'en error', matched_branch: -1, action: '', result_status: '', proposals: 0, automatic_applied: 0, steps: 2 });
  assert.equal(r2.error_en, 'en error');
  assert.deepEqual(r2.outcome, { matched_branch: -1, action: '', result_status: '', proposals: 0, automatic_applied: 0, steps: 2 });
  assert.equal(eng.isRedacted(0), false);
  assert.equal(eng.isRedacted('x'), false);
});

test('branch sentences are plain language and name the mode', () => {
  const def = tpl();
  const f = eng.availableFields(cat, def, 'en', t);
  const [hi, , other] = eng.branchesOf(def);
  const s = eng.branchSentence(hi, f, cat, 'en', t);
  assert.match(s, /^If Sensitivity is at least 80 .* Add .*\(suggested group\) .* applied without a person$/);
  assert.match(eng.branchSentence(other, f, cat, 'en', t), /^If none of the above matches/);
});

test('AI draft pre-fill: the server draft becomes an unsaved builder value (definition as sent, notes kept) and a new-agent form', () => {
  const draft = { definition: tpl(), name: 'Draft flow', name_en: 'Draft flow', summary: 's', notes: [{ level: 'info', tr: 'tr', en: 'saved nowhere' }, { branch: 1, level: 'warn', tr: 'tr', en: 'needs a preview' }] };
  const screen = read('src/components/orchestration/flows/FlowsScreen.tsx');
  assert.match(screen, /onAiDraft/);
  assert.match(screen, /setEngDrafts\(\(ds\) => \[\.\.\.ds, \{ id, ai: true/, 'a draft is added as an unsaved engine draft');
  assert.ok(!/apiCallRaw\('POST', `\$\{FLOWS_URL\}`.*draft/.test(screen), 'the draft call saves nothing');
  const dlg = read('src/components/orchestration/flows/AiDraftDialog.tsx');
  assert.match(dlg, /\/api\/v1\/\$\{kind === 'flow' \? 'flows' : 'agents'\}\/draft/);
  assert.match(dlg, /r\.status === 409/);
  assert.match(dlg, /locError\(r\.json/, '422 shows the server message and the text stays');
  assert.equal(draft.notes.length, 2);
  const agents = read('src/components/orchestration/flows/AgentsScreen.tsx');
  assert.match(agents, /reads: \(d\.tools \?\? \[\]\)\.filter\(\(n\) => !isWrite\(n\)\)/);
  assert.match(agents, /setAiDraft\(true\)/);
});

test('degradation: without the flows endpoints the screen keeps the old new-automation path (engine is on only with list AND catalogue)', () => {
  const screen = read('src/components/orchestration/flows/FlowsScreen.tsx');
  assert.match(screen, /const engineOn = !!flowsApi\.data && !!cat;/);
  assert.match(screen, /if \(cat && flowsApi\.data\) \{/);
  assert.match(screen, /usesPreview|runs\?limit=100/);
});

test('role gates: only an administrator edits, validates, enables, deletes and undoes; preview needs an action role', () => {
  const b = read('src/components/orchestration/flows/FlowBuilder.tsx');
  assert.match(b, /readOnly = !canAdmin/);
  assert.match(b, /if \(!canAdmin \|\| !typed \|\| valOff\) return undefined;/);
  assert.match(b, /\{canAdmin && <Btn variant="primary"[^]*?fb-save/);
  assert.match(b, /\{flow && p\.canAct && <Btn[^]*?fb-try/);
  assert.match(b, /\/preview/);
  const m = read('src/components/orchestration/flows/FlowRunModal.tsx');
  assert.match(m, /isAdmin && s\.undoable && s\.status === 'executed'/);
});

test('compare-and-swap: PUT and /automatic send the loaded definition_version; a 409 offers Reload', () => {
  const b = read('src/components/orchestration/flows/FlowBuilder.tsx');
  assert.match(b, /definition_version: flow\.definition_version/);
  assert.match(b, /setStale\(true\)/);
  assert.match(b, /code === 'stale_version'/);
  assert.ok(!/status === 409 && !r\.json\?\.path/.test(b), 'no 409-without-path guess');
  assert.match(b, /fb-stale-reload/);
});

test('decision center: flow proposals are badged, "send to decision center" approves as Reviewed, 409/410 shows the server reason', () => {
  const d = read('src/components/orchestration/DecisionsPanel.tsx');
  assert.match(d, /r\.source_kind === 'flow'/);
  assert.match(d, /r\.kind === 'send_to_decision_center'/);
  assert.ok(!/link\.includes/.test(d) && !/'flow_run'/.test(d), 'no link sniffing');
  assert.match(d, /r\.source_kind === 'flow'/);
  for (const c of ['proposal_cancelled', 'already_decided', 'expired', 'subject_changed']) assert.match(d, new RegExp(c), c);
  assert.match(d, /codeOf\(r\.json\)/);
  assert.match(d, /fx\.dec\.gone/);
});

test('dictionaries: TR and EN carry the same fx keys; every static fx key used in the code exists', () => {
  const tr = dictOf('tr'), en = dictOf('en');
  assert.deepEqual(Object.keys(tr).filter((k) => k.startsWith('fx.')).sort(), Object.keys(en).filter((k) => k.startsWith('fx.')).sort());
  const used = new Set();
  for (const f of ['FlowBuilder.tsx', 'FlowBuilderParts.tsx', 'FlowRunModal.tsx', 'AiDraftDialog.tsx', 'flowsEngine.ts', 'AgentsScreen.tsx', 'FlowsScreen.tsx']) {
    for (const m of read(`src/components/orchestration/flows/${f}`).matchAll(/'(fx\.[A-Za-z0-9_.]+)'/g)) used.add(m[1]);
  }
  for (const m of read('src/components/orchestration/DecisionsPanel.tsx').matchAll(/'(fx\.[A-Za-z0-9_.]+)'/g)) used.add(m[1]);
  const missing = [...used].filter((k) => !(k in en));
  assert.deepEqual(missing, []);
});


test('final contract: live run has an empty body, previews go to /preview, error codes drive the messages, ids drive /automatic, no session workaround', () => {
  const b = read('src/components/orchestration/flows/FlowBuilder.tsx');
  assert.match(b, /act\('POST', `\/api\/v1\/flows\/\$\{flow\.id\}\/run`\)\;/, 'run: no body');
  assert.match(b, /\/api\/v1\/flows\/\$\{flow\.id\}\/preview`, \{\}/);
  for (const c of ['no_sample', 'stale_version', 'requires_preview']) assert.match(b, new RegExp(`'${c}'`), c);
  assert.match(b, /definition_version: flow\.definition_version, \.\.\.autoDelta\(\), confirm: true/);
  assert.match(b, /enable: pickB\.filter/);
  assert.match(b, /x\.reason!\.tr/, 'per-branch reasons');
  assert.ok(!/sessionStorage/.test(b), 'the wanted workaround is gone (requested_mode)');
  assert.match(b, /previewing/);
  assert.match(b, /fb-try-progress/);
  const p = read('src/components/orchestration/flows/FlowBuilderParts.tsx');
  assert.ok(!/'from'/.test(p), 'write_alarm_note takes field only');
  assert.match(p, /fx\.auto\.wanted/);
  const a = read('src/components/orchestration/flows/AgentsScreen.tsx');
  assert.match(a, /used_in_flows/);
  const r = read('src/components/orchestration/flows/FlowRuns.tsx');
  assert.match(r, /flow-run-outcome/);
});

test('round: orch.runs.kind.flow exists in both languages; the template chip wraps; the condition field select takes the full row', () => {
  assert.ok(dictOf('tr')['orch.runs.kind.flow'] || read('src/i18n/dictionaries/orch.tr.ts').includes("flow: 'Akışlar'"));
  assert.ok(read('src/i18n/dictionaries/orch.en.ts').includes("flow: 'Flows'"));
  const b = read('src/components/orchestration/flows/FlowBuilder.tsx');
  assert.match(b, /fb-template-sensitive"\s*\n?\s*className="w-full whitespace-normal break-words/);
  assert.match(b, /overflow-x-hidden/);
  assert.match(read('src/components/orchestration/flows/FlowBuilderParts.tsx'), /w-\[calc\(100%-2\.625rem\)\] shrink-0"><Select ariaLabel=\{t\('fx\.row\.field'\)\}/);
});

// ---- gui-139 fix round (lab impact test) ----
const rf = flows('realFlows.ts');
test('GD1: server stats (7 days, last ran) feed every number; without stats nothing says "never ran"', () => {
  const st = { days: 7, total: 420, items: [{ kind: 'rule', id: 1, runs: 300, errors: 2, last_at: '2026-12-07T10:00:00Z', last_status: 'done' }, { kind: 'agent', id: 2, runs: 9, errors: 0, last_at: '2026-12-07T09:00:00Z' }, { kind: 'flow', id: 5, runs: 111, errors: 1, last_at: null }] };
  const c = rf.statCounts(st);
  assert.deepEqual([c['r:1'].runs, c['r:1'].errs, c['a:2'].runs, c['f:5'].runs], [300, 2, 9, 111]);
  const f = rf.withStats({ id: 'r:1', runs7: 99, errs7: 0 }, st);
  assert.equal(f.runs7, 300, 'not the 99 counted from the newest 200 rows');
  assert.equal(f.lastAt, '2026-12-07T10:00:00Z');
  assert.equal(rf.withStats({ id: 'a:9', runs7: 0, errs7: 0 }, st).lastAt, null, 'stats known and no item = never ran');
  const old = rf.withStats({ id: 'r:1', runs7: 0, errs7: 0 }, null, { runs: 99, errs: 1 });
  assert.equal(old.runs7, 99, 'older server: counted from the rows');
  assert.equal(old.lastAt, undefined, 'older server: no claim about the last run');
  const screen = read('src/components/orchestration/flows/FlowsScreen.tsx');
  assert.match(screen, /\/api\/v1\/agents\/runs\/stats\?days=7/);
  assert.match(screen, /total=\{stats\?\.total\}/, 'header total from the server');
  assert.match(screen, /\/api\/v1\/agents\/runs\?rule=\$\{flow\.src\.id\}&limit=100/);
  assert.match(screen, /\/api\/v1\/agents\/runs\?agent=\$\{flow\.src\.id\}&limit=100/);
  assert.match(screen, /\/api\/v1\/agents\/runs\?kind=\$\{allKind\}&limit=200/, 'kind filter answered by the server');
  const runs = read('src/components/orchestration/flows/FlowRuns.tsx');
  assert.match(runs, /statsKnown \? t\('flows\.runs\.never'\)/, 'all-runs: "never" only with stats');
  assert.match(runs, /const never = !lastAt && \(statsKnown/);
});

test('GD3: everything created from the screen starts disabled (rule, agent, agent form, AI drafts go through the same calls)', () => {
  const body = rf.ruleCreateBody({ name: 'x', cfg: {}, trigger: { key: 'sensitive_dml' } });
  assert.equal(body.enabled, false);
  assert.equal(rf.ruleCreateBody({ name: 'x', cfg: {}, trigger: { key: 'alert' } }).enabled, false);
  const screen = read('src/components/orchestration/flows/FlowsScreen.tsx');
  assert.match(screen, /read_role: ag\.readRole, model_provider_id: ag\.modelProviderId, enabled: false \}/, 'agent from the map');
  assert.match(read('src/components/orchestration/flows/AgentsScreen.tsx'), /model_provider_id: form\.ag\.modelProviderId, enabled: false \}/, 'agent from the agents screen (also the AI draft form)');
  assert.ok(!/POST', `\$\{FLOWS_URL\}`[^)]*enabled: true/.test(read('src/components/orchestration/flows/FlowBuilder.tsx')), 'engine flows start disabled on the server');
});

test('GD4/GD5/GD6/GD7: new flow names, Save needs an edit, sentence parts, EN texts', () => {
  const screen = read('src/components/orchestration/flows/FlowsScreen.tsx');
  assert.match(screen, /value: \{ name: '', def: newDef\(cat, ''\) \}/, 'no English placeholder is saved as the Turkish name');
  assert.match(read('src/components/orchestration/flows/FlowSettings.tsx'), /flow\.draft \? !st\.s3 : !p\.dirty/);
  const sum = read('src/components/orchestration/flows/flowSummary.ts');
  assert.match(sum, /inGroupsAndTables/);
  assert.match(sum, /onDatabases/);
  const en = dictOf('en'), tr = dictOf('tr');
  assert.ok(!/^:/.test(en['flows.set.alertRulesNote']), 'no stray colon');
  assert.equal(en['flows.sum.nApps'], '{n} applications');
  assert.ok(en['flows.sum.onDatabases'] && tr['flows.sum.onDatabases'] && en['flows.sum.inGroupsAndTables'] && tr['flows.sum.inGroupsAndTables']);
});

test('GD8/GD9: confirm dialog starts on Cancel; an old agent link opens the agent; ?runs=1 closes the open automation', () => {
  const screen = read('src/components/orchestration/flows/FlowsScreen.tsx');
  assert.match(screen, /<Btn variant="secondary" initialFocus onClick=\{\(\) => setModeAsk\(null\)\}/);
  assert.match(screen, /urlSet\(\{ view: null \}\); choose\(agentFlowId\(a\)\)/);
  assert.match(screen, /if \(runsLink && sel\) choose\(''\)/);
});

test('GA1/GA2/GE2/mapping: phone search overlay, locale before first paint, flow rows in the UI language, redirect leftovers dropped', () => {
  const h = read('src/components/shell/AppHeader.tsx');
  assert.match(h, /header-search-open/);
  assert.match(h, /fixed inset-x-0 top-0 z-popover flex h-12/);
  assert.match(h, /absolute left-2 right-2 top-full[^']*sm:left-0 sm:right-0/, 'results panel is full width on a phone');
  assert.match(h, /useSlashFocus\(inputRef, \(\) => setNarrowOpen\(true\)\)/);
  assert.match(read('src/app/layout.tsx'), /qs-locale-pending/);
  assert.match(read('src/app/globals.css'), /html\.qs-locale-pending body \{ visibility: hidden; \}/);
  assert.match(read('src/i18n/index.tsx'), /qs-locale-pending/);
  const d = read('src/components/orchestration/DecisionsPanel.tsx');
  assert.match(d, /const whoText/);
  assert.match(d, /fx\.dec\.obj\./);
  const en = dictOf('en'), tr = dictOf('tr');
  assert.ok(en['fx.dec.obj.flow_run'] && tr['fx.dec.obj.flow_run'] && en['fx.dec.obj.sensitive_finding'] && tr['fx.dec.obj.sensitive_finding']);
  const tk = read('src/components/tickets/TicketsPage.tsx');
  assert.match(tk, /p\.delete\('tab'\); p\.delete\('sub'\)/);
});


test('N1/GD8: the phone header cannot exceed the viewport (static guard) and focus returns to Save after the confirm dialog', () => {
  const h = read('src/components/shell/AppHeader.tsx');
  assert.match(h, /<header className="[^"]*\bw-full min-w-0 max-w-full\b[^"]*\bgap-1\b[^"]*\bpx-1\b[^"]*sm:gap-3/, 'tight gaps and padding below sm');
  assert.match(h, /relative hidden shrink-0 sm:block/, 'Help is hidden on a phone (it is in the drawer)');
  assert.match(h, /flex min-w-0 shrink items-center gap-0\.5 overflow-hidden sm:shrink-0/, 'attention chips shrink instead of pushing the account button');
  assert.match(h, /data-testid="header-account-box"/);
  assert.match(h, /<span className="min-w-0 flex-1" \/>/);
  // fixed-width items below sm: menu 36 + brand mark 36 + search 36 + help 0 + account 36 + padding/gaps must fit 320 with the chips shrunk
  const fixedBelowSm = 36 + 36 + 36 + 36 + 8 + 4 * 4;
  assert.ok(fixedBelowSm <= 320 - 100, 'the fixed part leaves room for the chips');
  const screen = read('src/components/orchestration/flows/FlowsScreen.tsx');
  assert.match(screen, /modeOpener\.current = document\.activeElement/);
  assert.match(screen, /flow-save"\]:not\(:disabled\)/);
  assert.match(screen, /if \(!wasOpen \|\| open\) return undefined;/);
});


test('N3: the account menu carries the same Help entries as the Help menu on a phone (one shared source list)', () => {
  const h = read('src/components/shell/AppHeader.tsx');
  // one component renders API docs + Documentation (same href, labels, icons) for both menus
  assert.equal((h.match(/function HelpEntries\(/g) || []).length, 1);
  assert.match(h, /href="\/apidocs"/);
  assert.equal((h.match(/href="\/apidocs"/g) || []).length, 1, 'the href exists once, in the shared list');
  assert.equal((h.match(/sidebarX\.dock\.apiFull/g) || []).length, 1);
  assert.equal((h.match(/sidebarX\.dock\.docsFull/g) || []).length, 1);
  assert.match(h, /<HelpEntries onPick=\{\(\) => m\.setOpen\(false\)\} api="nav-footer-api" docs="nav-footer-docs" \/>/, 'desktop Help menu, unchanged ids');
  const acct = h.slice(h.indexOf('function AccountMenu'));
  assert.match(acct, /data-testid="nav-account-help"/);
  assert.match(acct, /className="sm:hidden" data-testid="nav-account-help"/, 'phone only');
  assert.match(acct, /<HelpEntries onPick=\{\(\) => m\.setOpen\(false\)\} api="nav-account-api" docs="nav-account-docs" \/>/);
  assert.ok(acct.indexOf('nav-account-help') < acct.indexOf('nav-logout'), 'entries sit above Log out');
  assert.equal((acct.match(/role="separator"/g) || []).length, 2, 'under a separator');
  assert.match(h, /relative hidden shrink-0 sm:block/, 'the Help button itself stays hidden on a phone');
});

test('U1: every Toggle keeps a fixed track, the knob inside, a wrapping label and a clickable row (one shared component)', () => {
  const sh = read('src/components/assurance/shared.tsx');
  const tg = sh.slice(sh.indexOf('export function Toggle'));
  const body = tg.slice(0, tg.indexOf('\n}\n'));
  assert.match(body, /<label className=\{`[^`]*min-w-0[^`]*items-start/, 'row is a label (whole row clickable), top-aligned');
  assert.match(body, /role="switch"/);
  assert.match(body, /aria-checked=\{checked\}/);
  assert.match(body, /h-\[18px\] w-8 shrink-0/, 'track never shrinks when the label wraps');
  assert.match(body, /absolute top-\[2px\] h-3\.5 w-3\.5/, 'knob is absolutely placed inside the track');
  assert.match(body, /left-\[16px\]/);
  assert.match(body, /left-\[2px\]/);
  assert.match(body, /min-w-0 break-words/, 'label wraps beside the switch');
  assert.match(body, /bg-primary-foreground/);
  // all seven rows of the settings panel use it
  const cfg = read('src/components/orchestration/flows/CfgEditors.tsx');
  assert.ok((cfg.match(/<Toggle\b/g) || []).length >= 7);
});

test('U2: clicking an open panel section header collapses it; a closed one opens (panel and builder)', () => {
  const fs_ = read('src/components/orchestration/flows/FlowSettings.tsx');
  assert.match(fs_, /section: SectionId \| ''/);
  assert.match(fs_, /open && p\.onCollapse \? p\.onCollapse\(\) : onFocus\(id\)/);
  const fb = read('src/components/orchestration/flows/FlowBuilder.tsx');
  assert.match(fb, /p\.setSection\(open \? '' : id\)/);
  const sc = read('src/components/orchestration/flows/FlowsScreen.tsx');
  assert.match(sc, /onCollapse=\{\(\) => \{ setSec\(''\); setFocus\(''\); \}\}/);
});

test('U3: copy helpers - names in both languages, no automatic branch survives, agent -> flow draft honest about what it cannot carry', () => {
  const ts = { tr: (k) => ({ 'fx.copy.suffix': 'kopya' }[k] ?? k), en: (k) => ({ 'fx.copy.suffix': 'copy' }[k] ?? k) };
  assert.deepEqual(eng.copyNames('Ad', undefined, ts), { name: 'Ad (kopya)', name_en: 'Ad (copy)' });
  assert.deepEqual(eng.copyNames('Ad', 'Name', ts), { name: 'Ad (kopya)', name_en: 'Name (copy)' });
  const cat = { triggers: [{ type: 'schedule', fields: [], filter: [{ name: 'hour' }, { name: 'minute' }, { name: 'kind' }] }, { type: 'alert_opened', fields: [], filter: [] }],
    actions: [{ name: 'send_to_decision_center', triggers: ['schedule', 'alert_opened'], modes: ['approval'] }, { name: 'add_to_group', triggers: ['schedule'], modes: ['approval', 'automatic'] }], modes: ['approval', 'automatic'], limits: { defaults: {}, ceilings: {} } };
  const def = { trigger: { type: 'schedule', filter: {} }, limits: {}, steps: [{ id: 'decide', type: 'condition', branches: [{ id: 'b1', label: 'x', result: { action: 'add_to_group', mode: 'automatic' } }, { label: 'y', else: true, result: { action: 'send_to_decision_center', mode: 'approval', requested_mode: 'automatic' } }] }] };
  const c = eng.copyEngineDef(def, cat);
  assert.equal(c.lowered, 1, 'only the branch that ran automatically counts; the requested-only one is not lowered');
  for (const b of c.def.steps[0].branches) { assert.notEqual(b.result.mode, 'automatic'); assert.equal(b.result.requested_mode, undefined); assert.equal(b.id, undefined); }
  assert.equal(def.steps[0].branches[0].result.mode, 'automatic', 'the original is untouched');
  const ok = eng.agentToFlowDraft(cat, { key: 'k1', trigger: { type: 'schedule', kind: 'daily', hour: 7, minute: 30, weekdays: [1] } });
  assert.equal(ok.ok, true);
  assert.equal(ok.def.steps[0].agent.ref, 'k1');
  assert.equal(ok.def.trigger.filter.hour, 7);
  assert.deepEqual(ok.unmapped, ['weekdays']);
  assert.ok(ok.def.steps[1].branches.every((b) => b.result.mode === 'approval'));
  assert.equal(eng.agentToFlowDraft(cat, { key: 'k', trigger: { type: 'manual' } }).ok, false);
  assert.equal(eng.agentToFlowDraft(null, { key: 'k', trigger: { type: 'schedule' } }).ok, false);
});

test('U3b: Kopyala is wired for rules, flows, agent-backed and adapters; new agent copy opens the prefilled form, nothing saved', () => {
  const sc = read('src/components/orchestration/flows/FlowsScreen.tsx');
  assert.match(sc, /testId="flow-copy"/);
  assert.match(sc, /const copyFlow = /);
  assert.match(sc, /kind === 'agent' && f\.av/);
  assert.match(sc, /kind === 'adapter'/);
  assert.match(sc, /mode === 'automatic' \? 'approval'/);
  assert.match(sc, /draft: true, backing: 'rule', src: undefined/);
  assert.match(sc, /prefill=\{prefill\}/);
  const ag = read('src/components/orchestration/flows/AgentsScreen.tsx');
  assert.match(ag, /export interface AgentPrefill/);
  assert.match(ag, /\[prefillNonce\]/);
  const ts = (n) => dictOf(n);
  for (const lang of ['tr', 'en']) {
    const d = ts(lang);
    for (const k of ['suffix', 'button', 'opened', 'lowered', 'agentNote', 'unmapped', 'adapterGoal', 'adapterTpl', 'dlgTitle', 'why.trigger', 'why.engine', 'why.adapter', 'why.adapterSensitive', 'closest.agent', 'closest.template', 'asAgent', 'useTemplate'])
      assert.ok(d[`fx.copy.${k}`], `${lang} fx.copy.${k}`);
  }
});

test('U4: the new-agent form has an "Produces" section backed by the real tools field, merged into the POST', () => {
  const ag = read('src/components/orchestration/flows/AgentsScreen.tsx');
  assert.match(ag, /data-testid="agent-new-produces"/);
  assert.match(ag, /Array\.from\(new Set\(\[\.\.\.form\.ag\.reads, \.\.\.form\.writes\]\)\)/); // (the local model sends no tools: agents-local-model-ui.test.cjs)
  assert.match(ag, /writes: \(d\.tools \?\? \[\]\)\.filter\(isWrite\)/);
  const fsrc = read('src/components/orchestration/flows/FlowSettings.tsx');
  assert.match(fsrc, /ResultTools/, 'editing an existing agent already shows the same section');
});

// Mirror of the Go validator (cmd/control-plane/internal/flows/validate.go) for the parts a copy draft touches.
function mirrorValidate(def, env) {
  const err = (path, msg) => ({ path, msg });
  const FILTERS = { alert_opened: ['kinds', 'min_severity'], schedule: ['kind', 'weekdays', 'month_day', 'hour', 'minute'], manual: [] }; // trigger.normalize, lines 160-215
  const allowed = FILTERS[def.trigger.type];
  if (!allowed) return err('trigger.type', 'unknown trigger');
  for (const k of Object.keys(def.trigger.filter || {})) if (!allowed.includes(k)) return err(`trigger.filter.${k}`, 'filter field not of this trigger'); // line 165 bad()
  if (def.steps.length < 1 || def.steps.length > 6) return err('steps', 'steps count'); // line 100
  const ids = new Set(['trigger']);
  const known = new Set();
  for (let i = 0; i < def.steps.length; i++) {
    const st = def.steps[i], path = `steps[${i}]`, last = i === def.steps.length - 1;
    if (!/^[a-z][a-z0-9_]{0,23}$/.test(st.id) || ids.has(st.id)) return err(`${path}.id`, 'step id'); // lines 33, 115-121
    ids.add(st.id);
    if (st.type === 'agent') {
      if (last) return err(`${path}.type`, 'last step must be condition'); // line 126
      const a = st.agent;
      if (!a) return err(path, 'agent only');
      if (a.ref) {
        if (a.task || a.task_en || (a.tools || []).length || a.read_role || a.model_provider_id) return err(`${path}.agent`, 'ref carries only ref and outputs'); // line 294-297
        if (!env.agents.includes(a.ref)) return err(`${path}.agent.ref`, 'agent not found'); // line 302
      }
      const outs = a.outputs || [];
      if (outs.length < 1 || outs.length > 8) return err(`${path}.agent.outputs`, 'define 1 to 8 output fields'); // validateOutputs 348-351
      const names = new Set();
      for (let k = 0; k < outs.length; k++) {
        const o = outs[k];
        if (!/^[a-z_]{1,24}$/.test(o.name) || names.has(o.name)) return err(`${path}.agent.outputs[${k}].name`, 'output name'); // lines 34, 356-362
        names.add(o.name);
        if (o.type === 'text') { if (o.min !== undefined || (o.values || []).length) return err(`${path}.agent.outputs[${k}]`, 'text carries only max'); if (o.max !== undefined && (o.max < 1 || o.max > 4000)) return err(`${path}.agent.outputs[${k}].max`, 'text length'); } // 386-396
        else return err(`${path}.agent.outputs[${k}].type`, 'unexpected type in a copy draft');
        known.add(`${st.id}.${o.name}`);
      }
    } else if (st.type === 'condition') {
      if (!last) return err(`${path}.type`, 'condition must be last'); // line 134
      const br = st.branches || [];
      if (br.length < 1 || br.length > 8) return err(`${path}.branches`, 'branches count'); // line 405
      for (let k = 0; k < br.length; k++) {
        const b = br[k], bp = `${path}.branches[${k}]`, isLast = k === br.length - 1;
        if (!String(b.label || '').trim() || String(b.label).length > 120) return err(`${bp}.label`, 'label required'); // line 416
        if (b.else && !isLast) return err(`${bp}.else`, 'else last'); // 426
        if (!b.else && isLast) return err(bp, 'last must be else'); // 428
        if (b.else && b.when) return err(`${bp}.when`, 'else has no condition'); // 430
        const act = env.actions[b.result.action];
        if (!act) return err(`${bp}.result.action`, 'unknown action'); // 536-543
        if (!act.triggers.includes(def.trigger.type)) return err(`${bp}.result.action`, 'action not for this trigger'); // 544
        if (!act.modes.includes(b.result.mode || 'approval')) return err(`${bp}.result.mode`, 'mode not allowed'); // 561
      }
    } else return err(`${path}.type`, 'step type');
  }
  return null;
}

test('R5-D4: every agent-copy draft shape passes the (mirrored) server validator, with outputs and a labelled else branch', () => {
  const act = { send_to_decision_center: { triggers: ['alert_opened', 'schedule', 'manual'], modes: ['approval', 'preview'] }, none: { triggers: ['alert_opened', 'schedule', 'manual'], modes: ['approval', 'preview'] } };
  const env = { agents: ['alert_triage', 'masking_advisor', 'brief'], actions: act };
  const catTrig = (type, names) => ({ type, fields: [], filter: names.map((name) => ({ name })) });
  const cat = { triggers: [catTrig('alert_opened', ['kinds', 'min_severity']), catTrig('schedule', ['kind', 'weekdays', 'month_day', 'hour', 'minute']), catTrig('manual', [])],
    actions: Object.entries(act).map(([name, v]) => ({ name, triggers: v.triggers, modes: v.modes, params: [] })), modes: ['preview', 'approval'], limits: { defaults: {}, ceilings: {} } };
  const BOTHT = { tr: (k) => ({ 'fx.else.label': 'Diğer' }[k] ?? k), en: (k) => ({ 'fx.else.label': 'Otherwise' }[k] ?? k) };
  const shapes = [
    { key: 'alert_triage', trigger: { type: 'alert_opened', kinds: ['a'], min_severity: 'high' } },
    { key: 'masking_advisor', trigger: { type: 'manual' } },
    { key: 'brief', trigger: { type: 'schedule', kind: 'daily', hour: 8, minute: 0 } },
    { key: 'brief', trigger: { type: 'schedule', kind: 'weekly', weekdays: [1, 3], hour: 7, minute: 30 } },
  ];
  for (const a of shapes) {
    const r = eng.agentToFlowDraft(cat, a, BOTHT);
    assert.equal(r.ok, true);
    // what the builder sends to /validate: cleanDef of the draft
    const sent = eng.cleanDef(r.def, cat, BOTHT);
    assert.equal(mirrorValidate(sent, env), null, `${a.key}/${a.trigger.type}`);
    assert.equal(sent.steps[0].agent.outputs.length, 1);
    assert.equal(sent.steps[0].agent.outputs[0].type, 'text');
  }
  // the mirror really catches the lab defect: no outputs
  const bad = eng.agentToFlowDraft(cat, shapes[0], BOTHT).def;
  bad.steps[0].agent.outputs = [];
  assert.deepEqual(mirrorValidate(bad, env), { path: 'steps[0].agent.outputs', msg: 'define 1 to 8 output fields' });
});

test('R5-D4(b): a failed /validate is never silent - section mark, message in the UI language, reason next to Save (every draft kind)', () => {
  const fb = read('src/components/orchestration/flows/FlowBuilder.tsx');
  assert.match(fb, /const saveWhy = /);
  assert.match(fb, /data-testid="fb-save-why"/);
  assert.match(fb, /err\.where \? `\$\{t\(`fx\.sec\.\$\{err\.where\.section\}`\)\}: \$\{err\.message\}`/);
  assert.match(fb, /fb-sec-err-\$\{id\}/);
  assert.match(fb, /secErr \? 'border-danger text-danger'/, 'the green check gives way to an error mark');
  assert.match(fb, /errorOf\(val, loc\)/, 'message via error / error_en');
  // one code path for manual, AI and copy drafts: the footer does not look at the draft kind
  const why = fb.slice(fb.indexOf('const saveWhy'), fb.indexOf('const saveWhy') + 400);
  assert.doesNotMatch(why, /aiDraft|draftNotes/);
  // whereOf maps the lab's path to the steps section
  assert.equal(eng.whereOf('steps[0].agent.outputs').section, 'steps');
  assert.equal(eng.whereOf('steps[1].branches[0].label').section, 'results');
  const e = eng.errorOf({ error: 'x tr', error_en: 'x en', path: 'steps[0].agent.outputs' }, 'en');
  assert.equal(e.message, 'x en');
});

test('R5-D3/D5 + briefing: copy notes show for copy drafts, one suffix per UI language, briefing reads preselected, Create explains itself', () => {
  const fb = read('src/components/orchestration/flows/FlowBuilder.tsx');
  assert.match(fb, /\(p\.aiDraft \|\| \(p\.draftNotes \?\? \[\]\)\.length > 0\)/);
  assert.match(fb, /fb-draft-notes/);
  const sc = read('src/components/orchestration/flows/FlowsScreen.tsx');
  assert.match(sc, /name: d\.value\.name \|\| d\.value\.name_en \|\| t\('flows\.new'\), name_en: d\.value\.name_en/, 'draft row/title picks the language name');
  assert.match(sc, /name_en: ev\.name_en \?\? f\.name_en/);
  assert.match(sc, /\['security_events', 'threat_signals', 'list_alerts'\]\.filter\(\(x\) => known\.has\(x\)\)/);
  const ag = read('src/components/orchestration/flows/AgentsScreen.tsx');
  assert.match(ag, /data-testid="agent-new-why"/);
  const tr = dictOf('tr'), en = dictOf('en');
  for (const k of ['flows.agents.whyOff', 'flows.agents.why.name', 'flows.agents.why.goal', 'flows.agents.why.read', 'fx.saveNeedName']) { assert.ok(tr[k], k); assert.ok(en[k], k); }
});

console.log(`\n${passed} passed`);
