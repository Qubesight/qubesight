// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Flows screen (STAGE B1): browserless contracts.
 * - The graph builder over real server shapes: each rule kind, agent, adapter, every mode, disabled, failing (the real last_error travels to the node and edge), shared map nodes.
 * - The panel <-> Config round trip: a rule's Config survives rule -> flow -> PUT body unchanged; a new rule posts only what the server's template accepts.
 * - Redirects (next.config) and role gates of the screen.
 * Usage: node scripts/flows-b1-ui.test.cjs */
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
const dictOf = (loc) => flat(load(path.join(src, `i18n/dictionaries/flows.${loc}.ts`)).default);
const mk = (loc) => { const d = dictOf(loc); return (k, p) => (d[k] ?? k).replace(/\{(\w+)\}/g, (_, x) => (p && x in p ? String(p[x]) : `{${x}}`)); };
const t = mk('en');

const real = flows('realFlows.ts');
const graph = flows('flowModel.ts');
const catalog = flows('catalog.ts');

const baseRule = { id: 7, name: 'DML watch', kind: 'sensitive_activity', enabled: true, mode: 'preview', state: 'ok', consecutive_failures: 0, last_error: '', config: { group_ids: null, tables: null, operations: ['DML'] }, today: { tickets: 3, proposed: 1 } };
const intentRule = { ...baseRule, id: 8, name: 'Alert intent', kind: 'alert_intent', config: { alert_kinds: ['mass_read'], min_severity: 'high' } };
const agent = (o = {}) => ({ id: 3, name: 'Gece ajani', name_en: 'Night agent', enabled: true, mode: 'preview', goal: 'g', goal_en: 'g', tools: ['list_alerts', 'open_person_tickets'], trigger: { type: 'alert_opened', kinds: ['mass_read'], min_severity: 'medium' }, limits: {}, read_role: 'analyst', consecutive_failures: 0, last_run: null, ...o });
const meta = (agents = [agent()], adapters = []) => ({ agents, adapters, tools: [{ name: 'list_alerts', write: false }, { name: 'open_person_tickets', write: true }], limits: {} });
const adapter = { key: 'embed', name: { tr: 'Gömme', en: 'Embedding' }, enabled: true, state: 'ok', link: '/settings?tab=assistant' };

test('graph builder: a rule of each kind is one flow with the right trigger, real engine order and the rule mode', () => {
  const s = real.ruleToFlow(baseRule);
  assert.equal(s.id, 'r:7');
  assert.equal(s.trigger.key, 'sensitive_dml');
  assert.deepEqual(s.chain.map((x) => x.rule), ['skip', 'time', 'changes', 'limits']);
  assert.deepEqual(s.cfg.group_ids, [], 'null lists are normalized');
  const i = real.ruleToFlow(intentRule);
  assert.equal(i.trigger.key, 'alert');
  assert.deepEqual(i.chain.map((x) => x.rule), ['skip', 'limits']);
  assert.deepEqual(i.cfg.alert_kinds, ['mass_read']);
});

test('graph builder: every mode reaches the result edge; preview is a stop, not a failure', () => {
  for (const mode of ['preview', 'propose', 'automatic']) {
    const g = graph.buildFlowGraph(real.ruleToFlow({ ...baseRule, mode }), [], t);
    const e = g.edges.find((x) => x.id.startsWith('e:a'));
    assert.ok(e, mode);
    assert.equal(e.mode, mode);
    assert.equal(e.tone, mode === 'preview' ? 'off' : 'ok');
  }
});

test('graph builder: disabled flows are muted (nodes and edges, no moving dots)', () => {
  const g = graph.buildFlowGraph(real.ruleToFlow({ ...baseRule, enabled: false }), [], t);
  assert.ok(g.nodes.every((n) => n.tone === 'off'));
  assert.ok(g.edges.every((e) => e.tone === 'off' && e.dots === 0));
});

test('graph builder: a failing rule turns red and carries the real last_error to the node and the edge', () => {
  const g = graph.buildFlowGraph(real.ruleToFlow({ ...baseRule, state: 'error', consecutive_failures: 2, last_error: 'smtp: connection refused' }), [], t);
  const bad = g.nodes.filter((n) => n.tone === 'fail');
  assert.ok(bad.length >= 1);
  assert.ok(bad.every((n) => n.why === 'smtp: connection refused'));
  assert.ok(g.edges.some((e) => e.tone === 'fail' && e.why === 'smtp: connection refused'));
  const healthy = graph.buildFlowGraph(real.ruleToFlow(baseRule), [], t);
  assert.ok(healthy.nodes.every((n) => !n.why));
});

test('graph builder: an agent is one automation with one agent step; alert-rule write tools are not offered as results', () => {
  const m = meta([agent({ tools: ['list_alerts', 'open_person_tickets', 'create_alert_rule'] })]);
  m.tools.push({ name: 'create_alert_rule', write: true });
  const { flows: fl } = real.buildFlows([], m, [], 'en');
  const f = fl.find((x) => x.id === 'a:3');
  assert.equal(f.name, 'Night agent');
  assert.deepEqual(f.chain.map((c) => c.type), ['agent']);
  assert.ok(!f.results.some((r) => r.action === 'create_alert_rule'), 'not offered');
  assert.deepEqual(f.keepTools, ['create_alert_rule'], 'but kept on save');
  assert.ok(f.results.some((r) => r.action === 'open_person_tickets'));
});

test('graph builder: an adapter is read-only with a link to its own settings and has no mode', () => {
  const { flows: fl } = real.buildFlows([], meta([], [adapter]), [], 'en');
  const f = fl.find((x) => x.id === 'ad:embed');
  assert.deepEqual(f.readOnly, { link: '/settings?tab=assistant' });
  assert.ok(f.results.every((r) => r.mode === undefined));
});

test('map: rules are one node each, agents are shared by id, failing marks the shared node', () => {
  const { flows: fl, agents } = real.buildFlows([baseRule, { ...baseRule, id: 9, name: 'Second' }], meta([agent(), agent({ id: 4, name: 'Other', name_en: 'Other', consecutive_failures: 1, last_run: { status: 'failed', error: 'model timeout' } })]), [], 'en');
  const g = graph.buildMapGraph(fl, agents, t);
  assert.ok(g.nodes.some((n) => n.id === 'st:' + 'agent:a3:'), 'agent a3 node');
  const steps = g.nodes.filter((n) => n.kind === 'worker');
  assert.ok(steps.length >= 3);
  assert.ok(g.nodes.some((n) => n.tone === 'fail' && n.why === 'model timeout'));
  assert.equal(new Set(g.nodes.map((n) => n.id)).size, g.nodes.length, 'no duplicate node ids');
});

test('runs: 7-day counts per flow come from the runs list; older runs and other flows are ignored', () => {
  const now = Date.parse('2026-12-07T12:00:00Z');
  const row = (kind, owner, daysAgo, result = 'ok', errors = 0) => ({ kind, owner_id: owner, started_at: new Date(now - daysAgo * 86400000).toISOString(), result, counts: { errors } });
  const c = real.runCounts([row('rule', 7, 1), row('rule', 7, 2, 'failed'), row('rule', 7, 9), row('agent', 3, 1, 'ok', 1)], now);
  assert.deepEqual(c['r:7'], { runs: 2, errs: 1 });
  assert.deepEqual(c['a:3'], { runs: 1, errs: 1 });
});

test('panel <-> Config round trip: the PUT body is the unchanged Config; the create body carries kind and template', () => {
  const stored = { ...baseRule.config, tables: ['HR.SALARY'], group_ids: [1, 2], operations: ['DML', 'DDL'] };
  const f = real.ruleToFlow({ ...baseRule, config: stored });
  const body = real.ruleBody(f);
  assert.equal(body.name, 'DML watch');
  for (const k of ['tables', 'group_ids', 'operations']) assert.deepEqual(body.config[k], stored[k], k);
  const edited = { ...f, cfg: { ...f.cfg, tables: ['HR.PAY'] } };
  assert.deepEqual(real.ruleBody(edited).config.tables, ['HR.PAY']);
  const created = real.ruleCreateBody(real.ruleToFlow(intentRule));
  assert.equal(created.kind, 'alert_intent');
  assert.equal(created.template, 'alert_intent');
});

test('panel round trip: an agent flow turns back into the trigger and tools the endpoint accepts, keeping the alert-rule tools', () => {
  const m = meta([agent({ tools: ['list_alerts', 'open_person_tickets', 'create_alert_rule'], trigger: { type: 'schedule', kind: 'daily', hour: 6, minute: 30 } })]);
  m.tools.push({ name: 'create_alert_rule', write: true });
  const f = real.buildFlows([], m, [], 'en').flows[0];
  assert.deepEqual(real.triggerOf(f), { type: 'schedule', kind: 'daily', weekdays: undefined, month_day: undefined, hour: 6, minute: 30 });
  const tools = real.toolsOf(f, ['list_alerts']);
  assert.ok(tools.includes('create_alert_rule') && tools.includes('list_alerts'));
});

test('i18n: the flows dictionaries have identical keys and the graph builder works in Turkish too', () => {
  const en = Object.keys(dictOf('en')).sort();
  const tr = Object.keys(dictOf('tr')).sort();
  assert.deepEqual(en, tr);
  const g = graph.buildFlowGraph(real.ruleToFlow(baseRule), [], mk('tr'));
  assert.ok(g.nodes.every((n) => !/^flows\./.test(n.label)), 'no raw keys on nodes');
  const ge = graph.buildFlowGraph(real.ruleToFlow(baseRule), [], t);
  assert.ok(ge.nodes.every((n) => !/^flows\./.test(n.label)));
});

test('redirects: old tabs and the carried ids go to the Flows screen; targets set tab=flows (no loop)', () => {
  const cfg = read('next.config.mjs');
  assert.ok(cfg.includes("tab('/assistant/hub', 'agents', '/assistant/hub?tab=flows&view=agents')"));
  assert.ok(cfg.includes("tab('/assistant/hub', 'automations', '/assistant/hub?tab=flows')"));
  assert.ok(cfg.includes("tab('/assistant/hub', 'runs', '/assistant/hub?tab=flows&runs=1')"));
  assert.ok(cfg.includes("destination: '/assurance/tickets?view=mapping'"), 'sub=mapping lands on the Needs mapping view (Tickets)');
  assert.ok(!/destination: '\/assistant\/hub\?tab=(agents|automations|runs)/.test(cfg), 'no redirect back to a removed tab');
  const page = read('src/app/assistant/hub/page.tsx');
  assert.ok(page.includes("agents: 'flows?view=agents'") && page.includes("runs: 'flows?runs=1'"), 'client aliases for the same tabs');
  const screen = read('src/components/orchestration/flows/FlowsScreen.tsx');
  for (const q of ["'rule'", "'agent'", "'runs'", "'view'"]) assert.ok(screen.includes(`sp.get(${q})`), `${q} is read from the URL`);
});

test('role gates: admin edits; admin, analyst and dba act; Community and no-model states are locked views', () => {
  const s = read('src/components/orchestration/flows/FlowsScreen.tsx');
  assert.ok(/const canAdmin = role === 'admin'/.test(s));
  assert.ok(/canAct = [^;]*'admin'[^;]*'analyst'[^;]*'dba'/.test(s) || /canAct = \['admin', 'analyst', 'dba'\]/.test(s), 'who may act');
  assert.ok(s.includes("hasCapability('orchestration')"), 'Enterprise capability gate');
  assert.ok(/501\|capability\|enterprise\|license\|lisans/.test(s) && s.includes('automation.locked.title'), 'Community locked view');
  assert.ok(s.includes('flows-unavailable'), 'no-model notice');
  assert.ok(/canEdit=\{canAdmin\}/.test(s), 'panel is read-only for non-admins');
});


// ---- B1.1 ----
test('vertical layout: trigger on top, conditions in order, results at the bottom, one centred axis, mode chip on the last edge', () => {
  const f = real.ruleToFlow(baseRule);
  const h = graph.buildFlowGraph(f, [], t);
  const v = graph.buildFlowGraph(f, [], t, true);
  assert.equal(v.vertical, true);
  assert.ok(!h.vertical);
  assert.deepEqual(v.nodes.map((n) => n.id), h.nodes.map((n) => n.id), 'same nodes in both layouts');
  const ys = v.nodes.map((n) => n.y);
  assert.deepEqual([...ys].sort((a, b) => a - b), ys, 'top to bottom in flow order');
  const centres = new Set(v.nodes.filter((n) => n.kind !== 'result').map((n) => n.x + n.w / 2));
  assert.equal(centres.size, 1, 'trigger and conditions share one axis');
  const titles = v.nodes.filter((n) => n.kind === 'worker').map((n) => n.label);
  assert.equal(new Set(titles).size, 4, 'each condition has its own title');
  assert.ok(v.nodes.filter((n) => n.kind === 'worker').every((n) => n.sub), 'each condition has a one-line summary');
  assert.equal(v.edges[v.edges.length - 1].mode, 'preview', 'mode chip on the last edge');
  assert.ok(graph.extentW(h) > graph.extentW(v), 'vertical is narrower');
});

test('vertical layout: results wrap two per row, centred', () => {
  const m = meta([agent({ tools: ['list_alerts', 'open_person_tickets', 'create_saved_report'] })]);
  m.tools.push({ name: 'create_saved_report', write: true });
  const f = real.buildFlows([], m, [], 'en').flows[0];
  const v = graph.buildFlowGraph(f, [], t, true);
  const res = v.nodes.filter((n) => n.kind === 'result');
  assert.ok(res.length >= 3);
  assert.equal(res[0].y, res[1].y);
  assert.ok(res[2].y > res[0].y);
});

test('B1.1 wiring: the screen picks the layout from the canvas width, the canvas fits at >= 0.8 zoom and pans vertically', () => {
  const s = read('src/components/orchestration/flows/FlowsScreen.tsx');
  assert.ok(s.includes('canvasW < extentW(h) * 0.8 + 40') && s.includes('buildFlowGraph(flow, agentDefs, t, true)'));
  assert.ok(s.includes("graph.vertical ? ':v' : ''"), 'positions are kept per orientation');
  const g = read('src/components/orchestration/flows/FlowGraph.tsx');
  assert.ok(g.includes('Math.max(0.8,') && g.includes('panOnScroll={!compact && !!graph.vertical}') && g.includes('Position.Top : Position.Left') && g.includes('Position.Bottom : Position.Right'));
  assert.ok(g.includes('flow-reset-layout'), 'reset layout stays');
  assert.ok(/w-36/.test(s) && s.includes('bg-primary/10 font-medium'), 'rail shows names, active highlighted');
});

test('B1.1 restored behaviour: items dialog filters/paging, run filters, preview people, caps, agents filter, setup link', () => {
  const it = read('src/components/orchestration/RuleItemsModal.tsx');
  assert.ok(it.includes('decision: dec || undefined') && it.includes('q: dq || undefined') && it.includes('offset: page * PAGE') && it.includes('run-items-next'));
  const r = read('src/components/orchestration/flows/FlowRuns.tsx');
  assert.ok(r.includes('flow-runs-result') && r.includes('flow-runs-kind') && r.includes('flow-runs-q') && r.includes('withKind withText'));
  assert.ok(/<RunFilters f=\{filt\} set=\{setFilt\} \/>/.test(r), 'per-automation panel: result filter only');
  const p = read('src/components/orchestration/flows/PreviewPeopleModal.tsx');
  assert.ok(p.includes('auto-preview-row') && p.includes('changes_unavailable') && p.includes('auto-preview-body'));
  const s = read('src/components/orchestration/flows/FlowsScreen.tsx');
  assert.ok(s.includes("/api/v1/automations/${f.src.id}/preview") && s.includes('flow-try-who') && s.includes('flows-setup'));
  assert.ok(read('src/components/orchestration/flows/CfgEditors.tsx').includes('cfg-global-cap'));
  assert.ok(read('src/components/orchestration/flows/AgentsScreen.tsx').includes('nOff > 0') && read('src/components/orchestration/flows/AgentsScreen.tsx').includes('agents-show'));
});

console.log(`${passed} geçti`);
