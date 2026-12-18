// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Pure builders from a flow spec to graph nodes and edges (single flow and the general map). Text comes through the translator `t`.
// Shape: Trigger -> steps (agents and/or rules, chained) -> result(s). The mode is a chip on the edge into a result; a condition is an edge label.

import type { AutoConfig } from '@/components/automation/types';
import { ACTIONS, actionOf, DEFAULT_CFG, RULES, SEVERITIES, trigDef, scheduleText, type AgentDef, type FlowSpec, type Mode, type StepSpec, type T } from './catalog';

export type IconKey = 'data' | 'trigger' | 'agent' | 'rule' | 'ticket' | 'decision' | 'group' | 'note' | 'fp' | 'mask' | 'siem' | 'stop';
export type Tone = 'ok' | 'fail' | 'off' | 'stop' | 'draft';
export interface GNode { id: string; kind: 'trigger' | 'worker' | 'result' | 'data'; label: string; sub?: string; chip?: string; icon: IconKey; tone: Tone; /** server error shown as the tooltip of a failing node */ why?: string; x: number; y: number; w: number; h: number; flows: string[]; shared?: boolean }
export interface GEdge { id: string; source: string; target: string; label?: string; n?: number; mode?: Mode; tone: 'ok' | 'fail' | 'off'; why?: string; dashed?: boolean; dots: number; flows: string[] }
export interface Graph { nodes: GNode[]; edges: GEdge[]; /** top-to-bottom layout (narrow canvas): handles sit on the top and bottom of the nodes */ vertical?: boolean }

export const SIZE = { trigger: { w: 200, h: 50 }, worker: { w: 230, h: 56 }, result: { w: 220, h: 50 }, data: { w: 220, h: 50 } };
const GAP_X = 60, RES_GAP_X = 260, GAP_Y = 18;

const SHARED: Record<string, { id: string; label: string; icon: IconKey }> = {
  open_person_tickets: { id: 'sink:ticket', label: 'flows.sink.ticket', icon: 'ticket' },
  add_group: { id: 'sink:group', label: 'flows.sink.group', icon: 'group' },
  add_to_group: { id: 'sink:group', label: 'flows.sink.group', icon: 'group' },
  open_person_ticket: { id: 'sink:ticket', label: 'flows.sink.ticket', icon: 'ticket' },
  send_to_decision_center: { id: 'sink:decision', label: 'fx.sink.decision', icon: 'decision' },
  mark_false_positive: { id: 'sink:fp', label: 'fx.sink.fp', icon: 'fp' },
};
const RES_ICON: Record<string, IconKey> = { open_person_tickets: 'ticket', add_group: 'group', mark_fp: 'fp', propose_masking_rules: 'mask', create_saved_report: 'note', create_report_delivery: 'siem', create_alert_rule: 'decision', update_alert_rule: 'decision', close_ticket: 'ticket', add_to_group: 'group', mark_false_positive: 'fp', open_person_ticket: 'ticket', write_alarm_note: 'note', send_to_decision_center: 'decision', none: 'stop' };

export const modeText = (t: T, m: Mode) => t(`flows.mode.${m}`);
const dotsFor = (n?: number) => (!n ? 0 : n >= 100 ? 3 : n >= 20 ? 2 : 1);

export function stepComplete(s: StepSpec): boolean {
  return s.type === 'agent' ? !!s.agent : s.type === 'rule' ? !!s.rule && (s.rule !== 'cond' || !!s.opt) : false;
}
/** The complete steps from the start of the chain up to the first unfinished one. */
export const readySteps = (spec: FlowSpec): StepSpec[] => {
  const out: StepSpec[] = [];
  for (const s of spec.chain) { if (!stepComplete(s)) break; out.push(s); }
  return out;
};
export const stepKey = (s: StepSpec) => `${s.type}:${s.agent ?? s.rule}:${s.opt ?? ''}`;
export const agentFields = (a?: AgentDef) => (a ? a.outputs.map((o) => o.field) : []);

const sevLabel = (t: T, id?: string) => { const l = SEVERITIES.find((x) => x.id === id)?.label; return l ? t(l) : ''; };

export function triggerText(spec: FlowSpec, t: T): { label: string; sub?: string } | null {
  const def = trigDef(spec.trigger?.key);
  if (!def || !spec.trigger) return null;
  const c = spec.cfg ?? DEFAULT_CFG;
  if (def.key === 'schedule') { const at = scheduleText(t, spec.agentTrigger); return { label: at || t(def.node), sub: at ? t('flows.g.scheduled') : undefined }; }
  if (def.key === 'alert') return { label: t(def.node), sub: t('flows.g.alertSub', { sev: sevLabel(t, c.min_severity), n: (c.alert_kinds ?? []).length }) };
  if (def.key === 'sensitive_dml') return { label: t(def.node), sub: `${c.operations.join(', ')} · ${c.no_groups ? t('flows.g.openTables') : c.group_ids.length ? t('flows.g.nGroups', { n: c.group_ids.length }) : t('flows.g.allGroups')}` };
  return { label: t(def.node), sub: spec.trigSub };
}

/** Plain lines of what a rule row does, from the real config (shown in the side panel). */
export function ruleLines(rule: string, c: AutoConfig, t: T): string[] {
  if (rule === 'skip') {
    return [
      c.exclude_service_accounts ? t('flows.rl.svcOut') : t('flows.rl.svcIn'),
      ...(c.exclude_users.length ? [t('flows.rl.users', { v: c.exclude_users.join(', ') })] : []),
      ...(c.exclude_apps.length ? [t('flows.rl.apps', { v: c.exclude_apps.join(', ') })] : []),
      ...(c.exclude_hosts.length ? [t('flows.rl.hosts', { v: c.exclude_hosts.join(', ') })] : []),
    ];
  }
  if (rule === 'time') {
    return [c.hours_mode === 'outside' ? t('flows.rl.outside', { start: c.hours_start, end: c.hours_end, wk: c.weekdays_only ? t('flows.rl.weekend') : '', tz: c.tz ? `; ${c.tz}` : '' }) : t('flows.rl.always')];
  }
  if (rule === 'changes') return [c.check_changes ? t('flows.rl.chkOn', { b: c.window_before_minutes, a: c.window_after_minutes }) : t('flows.rl.chkOff'), c.notify_covered ? t('flows.rl.askCovered') : t('flows.rl.skipCovered')];
  if (rule === 'limits') return [t('flows.rl.perRun', { n: c.max_per_run }), t('flows.rl.perDay', { n: c.max_per_day }), t(c.period === 'week' ? 'flows.rl.perPersonWeek' : 'flows.rl.perPersonDay', { n: c.max_per_person })];
  return [];
}


export function stepText(s: StepSpec, agents: AgentDef[], t: T, c: AutoConfig = DEFAULT_CFG): { label: string; sub: string; icon: IconKey; chip: string } {
  if (s.type === 'agent') {
    const a = agents.find((x) => x.key === s.agent);
    return { label: s.label ?? a?.label ?? t('flows.g.agent'), sub: a?.modelLabel || (a?.model === 'local' ? t('flows.g.localModel') : t('flows.g.bigModel')), icon: 'agent', chip: t('flows.g.agent') };
  }
  const r = RULES.find((x) => x.key === s.rule);
  const chip = t('flows.g.cond');
  if (s.rule === 'cond') return { label: s.opt ?? chip, sub: t('flows.g.condSub'), icon: 'rule', chip };
  const fixed = t('flows.g.fixedCond');
  const sub = s.rule === 'skip' ? [c.exclude_service_accounts ? t('flows.g.svcAccounts') : '', c.exclude_users.length ? t('flows.g.nUsers', { n: c.exclude_users.length }) : ''].filter(Boolean).join(' · ')
    : s.rule === 'time' ? (c.hours_mode === 'outside' ? t('flows.g.offHoursOnly') : t('flows.g.anyTime'))
    : s.rule === 'changes' ? (c.check_changes ? t('flows.g.window', { b: c.window_before_minutes, a: c.window_after_minutes }) : t('flows.g.off'))
    : s.rule === 'limits' ? `${c.max_per_run} / ${c.max_per_day} / ${c.max_per_person}` : fixed;
  return { label: s.label ?? (r ? t(r.short) : chip), sub: s.label ? fixed : sub || fixed, icon: 'rule', chip };
}

const sinkOf = (f: FlowSpec, resId: string, action: string) => SHARED[action]?.id ?? `own:${f.id}:${resId}`;
/** Node ids a run passes through, in the general map (used to pulse them). */
export function mapIds(f: FlowSpec, resId: string, action: string) {
  return { trig: `tr:${f.trigger?.key}`, steps: readySteps(f).map((s) => `st:${stepKey(s)}`), sink: sinkOf(f, resId, action) };
}

/** One automation: nodes appear as choices are made (builder), so every part is optional. */
export function buildFlowGraph(spec: FlowSpec, agents: AgentDef[], t: T, vertical = false): Graph {
  if (vertical) return buildVertical(spec, agents, t);
  const nodes: GNode[] = [], edges: GEdge[] = [];
  const off = !spec.enabled;
  const tone = (t: Tone): Tone => (off ? 'off' : spec.draft && t === 'ok' ? 'draft' : t);
  const trig = triggerText(spec, t);
  const steps = trig ? readySteps(spec) : [];
  const results = spec.results.filter((x) => x.action);
  const total = Math.max(1, results.length) * SIZE.result.h + (Math.max(1, results.length) - 1) * GAP_Y;
  const cy = Math.max(total, SIZE.worker.h) / 2;
  let x = 0;
  if (trig) {
    nodes.push({ id: 't', kind: 'trigger', label: trig.label, sub: trig.sub, icon: 'trigger', tone: tone('ok'), x, y: cy - SIZE.trigger.h / 2, ...SIZE.trigger, flows: [spec.id] });
    x += SIZE.trigger.w + GAP_X;
  }
  steps.forEach((s, i) => {
    const tx = stepText(s, agents, t, spec.cfg);
    nodes.push({ id: `w${i}`, kind: 'worker', label: tx.label, sub: tx.sub, chip: tx.chip, icon: tx.icon, tone: tone(spec.failing && i === steps.length - 1 ? 'fail' : 'ok'), why: spec.failing ? spec.lastError : undefined, x, y: cy - SIZE.worker.h / 2, ...SIZE.worker, flows: [spec.id] });
    x += SIZE.worker.w + (i === steps.length - 1 ? RES_GAP_X : GAP_X + 30);
    if (i === 0) edges.push({ id: 'e:t', source: 't', target: 'w0', n: spec.runs7 || undefined, tone: off ? 'off' : 'ok', dots: off ? 0 : dotsFor(spec.runs7), flows: [spec.id] });
    else {
      const prev = steps[i - 1];
      const f = prev.type === 'agent' ? agentFields(agents.find((a) => a.key === prev.agent)).slice(0, 2).join(' · ') : '';
      edges.push({ id: `e:w${i}`, source: `w${i - 1}`, target: `w${i}`, label: f || undefined, tone: off ? 'off' : 'ok', dots: off ? 0 : dotsFor(spec.runs7), flows: [spec.id] });
    }
  });
  const last = steps.length ? `w${steps.length - 1}` : trig ? 't' : '';
  results.forEach((res, i) => {
    const def = actionOf(res.action);
    const id = `r:${res.id}`;
    const stop = res.mode === 'preview';
    const rt: Tone = res.fail ? 'fail' : stop ? 'stop' : 'ok';
    nodes.push({ id, kind: 'result', label: t(def.node), why: res.fail ? spec.lastError : undefined, icon: RES_ICON[def.key] ?? 'note', tone: tone(rt), x: trig && !steps.length ? SIZE.trigger.w + RES_GAP_X : x, y: i * (SIZE.result.h + GAP_Y), ...SIZE.result, flows: [spec.id], shared: !!SHARED[def.key] });
    if (!last) return;
    edges.push({ id: `e:${res.id}`, source: last, target: id, label: [res.cond, res.note].filter(Boolean).join(' · ') || undefined, n: res.n, mode: res.mode, tone: off ? 'off' : res.fail ? 'fail' : stop ? 'off' : 'ok', why: res.fail ? spec.lastError : undefined, dashed: stop, dots: off || stop || res.fail ? 0 : dotsFor(res.n), flows: [spec.id] });
  });
  return { nodes, edges };
}

const GAP_V = 40;
/** Horizontal extent of a graph, used to decide whether the canvas is wide enough for the left-to-right layout. */
export const extentW = (g: Graph) => (g.nodes.length ? Math.max(...g.nodes.map((n) => n.x + n.w)) - Math.min(...g.nodes.map((n) => n.x)) : 0);

/** The same flow top to bottom: trigger, then every condition/agent in order, then the results (two per row) at the bottom; centred on one axis. */
function buildVertical(spec: FlowSpec, agents: AgentDef[], t: T): Graph {
  const nodes: GNode[] = [], edges: GEdge[] = [];
  const off = !spec.enabled;
  const tone = (x: Tone): Tone => (off ? 'off' : spec.draft && x === 'ok' ? 'draft' : x);
  const trig = triggerText(spec, t);
  const steps = trig ? readySteps(spec) : [];
  const results = spec.results.filter((x) => x.action);
  const cx = SIZE.worker.w / 2;
  let y = 0;
  if (trig) {
    nodes.push({ id: 't', kind: 'trigger', label: trig.label, sub: trig.sub, icon: 'trigger', tone: tone('ok'), x: cx - SIZE.trigger.w / 2, y, ...SIZE.trigger, flows: [spec.id] });
    y += SIZE.trigger.h + GAP_V;
  }
  steps.forEach((s, i) => {
    const tx = stepText(s, agents, t, spec.cfg);
    nodes.push({ id: `w${i}`, kind: 'worker', label: tx.label, sub: tx.sub, chip: tx.chip, icon: tx.icon, tone: tone(spec.failing && i === steps.length - 1 ? 'fail' : 'ok'), why: spec.failing ? spec.lastError : undefined, x: cx - SIZE.worker.w / 2, y, ...SIZE.worker, flows: [spec.id] });
    y += SIZE.worker.h + GAP_V;
    const dots = off ? 0 : dotsFor(spec.runs7);
    if (i === 0) edges.push({ id: 'e:t', source: 't', target: 'w0', n: spec.runs7 || undefined, tone: off ? 'off' : 'ok', dots, flows: [spec.id] });
    else {
      const prev = steps[i - 1];
      const f = prev.type === 'agent' ? agentFields(agents.find((a) => a.key === prev.agent)).slice(0, 2).join(' · ') : '';
      edges.push({ id: `e:w${i}`, source: `w${i - 1}`, target: `w${i}`, label: f || undefined, tone: off ? 'off' : 'ok', dots, flows: [spec.id] });
    }
  });
  const last = steps.length ? `w${steps.length - 1}` : trig ? 't' : '';
  const PER = 2, RG = 14;
  results.forEach((res, i) => {
    const def = actionOf(res.action);
    const id = `r:${res.id}`;
    const stop = res.mode === 'preview';
    const rt: Tone = res.fail ? 'fail' : stop ? 'stop' : 'ok';
    const row = Math.floor(i / PER), inRow = Math.min(PER, results.length - row * PER), col = i % PER;
    const rowW = inRow * SIZE.result.w + (inRow - 1) * RG;
    nodes.push({ id, kind: 'result', label: t(def.node), why: res.fail ? spec.lastError : undefined, icon: RES_ICON[def.key] ?? 'note', tone: tone(rt), x: cx - rowW / 2 + col * (SIZE.result.w + RG), y: y + row * (SIZE.result.h + GAP_Y), ...SIZE.result, flows: [spec.id], shared: !!SHARED[def.key] });
    if (!last) return;
    edges.push({ id: `e:${res.id}`, source: last, target: id, label: [res.cond, res.note].filter(Boolean).join(' · ') || undefined, n: res.n, mode: res.mode, tone: off ? 'off' : res.fail ? 'fail' : stop ? 'off' : 'ok', why: res.fail ? spec.lastError : undefined, dashed: stop, dots: off || stop || res.fail ? 0 : dotsFor(res.n), flows: [spec.id] });
  });
  return { nodes, edges, vertical: true };
}

/** All automations: triggers on the left -> shared agent/rule steps -> shared end nodes on the right. No root node. */
const MAP = { trigger: { w: 170, h: 44 }, worker: { w: 190, h: 48 }, result: { w: 180, h: 44 } };

export function buildMapGraph(specs: FlowSpec[], agents: AgentDef[], t: T): Graph {
  const nodes = new Map<string, GNode & { col: number }>();
  const edges = new Map<string, GEdge>();
  const addNode = (n: GNode, col: number, fid: string) => {
    const e = nodes.get(n.id);
    if (e) { if (!e.flows.includes(fid)) e.flows.push(fid); if (n.tone === 'fail') { e.tone = 'fail'; e.why = e.why ?? n.why; } return; }
    nodes.set(n.id, { ...n, col, flows: [fid] });
  };
  const addEdge = (e: GEdge) => {
    const k = `${e.source}>${e.target}`;
    const o = edges.get(k);
    if (!o) { edges.set(k, { ...e, id: k }); return; }
    o.flows.push(...e.flows);
    o.dots = Math.max(o.dots, e.dots);
    if (e.tone === 'fail') { o.tone = 'fail'; o.why = o.why ?? e.why; } else if (o.tone === 'off' && e.tone === 'ok') o.tone = 'ok';
    if (!e.dashed) o.dashed = false;
  };
  let maxStep = 0;
  for (const f of specs) {
    const tr = triggerText(f, t);
    const def = trigDef(f.trigger?.key);
    if (!tr || !def) continue;
    const tid = `tr:${def.key}`;
    addNode({ id: tid, kind: 'trigger', label: t(def.node), icon: 'trigger', tone: 'ok', x: 0, y: 0, ...MAP.trigger, flows: [] }, 0, f.id);
    const all = readySteps(f);
    // A rule-backed automation is one node on the map (its condition rows are in its own picture); agents are shared by id.
    const rule = f.src?.kind === 'rule';
    const steps = rule && all.length ? all.slice(0, 1) : all;
    maxStep = Math.max(maxStep, steps.length);
    let prev = tid;
    const prevN = f.runs7;
    steps.forEach((s, i) => {
      const id = rule ? `st:${f.id}` : `st:${stepKey(s)}`;
      const tx = rule ? { label: f.name, sub: t('flows.g.nConds', { n: all.length }), icon: 'rule' as IconKey, chip: t('flows.g.cond') } : stepText(s, agents, t, f.cfg);
      addNode({ id, kind: 'worker', label: tx.label, sub: tx.sub, chip: tx.chip, icon: tx.icon, tone: f.failing ? 'fail' : 'ok', why: f.failing ? f.lastError : undefined, x: 0, y: 0, ...MAP.worker, flows: [] }, 1 + i, f.id);
      addEdge({ id: '', source: prev, target: id, tone: f.failing ? 'fail' : 'ok', why: f.failing ? f.lastError : undefined, dots: dotsFor(prevN), flows: [f.id] });
      prev = id;
    });
    for (const res of f.results) {
      if (!res.action) continue;
      const sh = SHARED[res.action];
      const def2 = actionOf(res.action);
      const tid2 = sinkOf(f, res.id, res.action);
      const stop = res.mode === 'preview';
      addNode({ id: tid2, kind: 'result', label: t(sh ? sh.label : def2.node), why: res.fail ? f.lastError : undefined, icon: sh ? sh.icon : RES_ICON[def2.key] ?? 'note', tone: res.fail ? 'fail' : stop && !sh ? 'stop' : 'ok', x: 0, y: 0, ...MAP.result, flows: [], shared: !!sh }, 99, f.id);
      addEdge({ id: '', source: prev, target: tid2, tone: f.failing && res.fail ? 'fail' : stop ? 'off' : 'ok', why: res.fail ? f.lastError : undefined, dashed: stop, dots: stop ? 0 : dotsFor(res.n), flows: [f.id] });
    }
  }
  // Columns: triggers, steps by chain position, ends. Heights by barycenter sweeps so the lines cross little.
  const list = [...nodes.values()];
  const lastCol = maxStep + 1;
  list.forEach((n) => { if (n.col === 99) n.col = lastCol; });
  const widths = [MAP.trigger.w, ...Array.from({ length: maxStep }, () => MAP.worker.w), MAP.result.w];
  const xs: number[] = [];
  widths.reduce((acc, w, i) => { xs[i] = acc; return acc + w + 64; }, 0);
  const byCol: (GNode & { col: number })[][] = Array.from({ length: lastCol + 1 }, () => []);
  list.forEach((n) => byCol[n.col].push(n));
  byCol.forEach((c) => c.forEach((n, i) => { n.y = i * (n.h + 16); n.x = xs[n.col]; }));
  const es = [...edges.values()];
  const settle = (c: (GNode & { col: number })[]) => {
    c.sort((a, b) => a.y - b.y);
    for (let i = 1; i < c.length; i++) if (c[i].y < c[i - 1].y + c[i - 1].h + 14) c[i].y = c[i - 1].y + c[i - 1].h + 14;
  };
  const pull = (c: (GNode & { col: number })[], nb: (id: string) => string[]) => {
    for (const n of c) {
      const ys = nb(n.id).map((id) => nodes.get(id)!.y).filter((v) => v !== undefined);
      if (ys.length) n.y = ys.reduce((a, b) => a + b, 0) / ys.length;
    }
    settle(c);
  };
  const preds = (id: string) => es.filter((e) => e.target === id).map((e) => e.source);
  const succs = (id: string) => es.filter((e) => e.source === id).map((e) => e.target);
  for (let pass = 0; pass < 2; pass++) {
    for (let c = 1; c <= lastCol; c++) pull(byCol[c], preds);
    for (let c = lastCol - 1; c >= 0; c--) pull(byCol[c], succs);
  }
  return { nodes: list.map(({ col: _c, ...n }) => n), edges: es };
}
