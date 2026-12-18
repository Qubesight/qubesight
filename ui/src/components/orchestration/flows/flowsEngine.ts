// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Flows engine (server: cmd/control-plane/internal/flows, /api/v1/flows): types of the catalogue, the definition and the views, and the pure helpers
// the builder, the graph and the run dialog share. Nothing here talks to the network. Text goes through the translator `t` (dictionary fx.*);
// labels that come from the server catalogue are bilingual (label / label_en) and are picked by `loc`.

import { isLocalProvider, providerText, type ProviderOpt } from '@/components/agents/agentFlow';
import { localModelLabel, type LocalModelInfo } from '@/lib/localModel';
import type { AgentDef, FlowSpec, Mode, ResultSpec, StepSpec, T } from './catalog';

type Loc = 'tr' | 'en';
export const FLOWS_URL = '/api/v1/flows';

export type FType = 'integer' | 'enum' | 'text' | 'bool';
export interface EField { name: string; type: FType; values?: string[]; min?: number; max?: number; label: string; label_en: string }
export interface EFilterField { name: string; type: 'string_list' | 'enum' | 'bool' | 'integer' | 'enum_list' | 'integer_list'; values?: string[]; label: string; label_en: string }
export interface ETrigger { type: string; label: string; label_en: string; fields: EField[]; filter: EFilterField[]; subject: string }
export interface EParam { name: string; type: 'string' | 'integer' | 'enum'; label: string; label_en: string; values?: string[] }
export interface EAction { name: string; label: string; label_en: string; triggers: string[]; modes: Mode[]; automatic: boolean; undoable: boolean; params: EParam[] }
export interface ELimits { max_actions_per_run?: number; max_automatic_per_day?: number; runs_per_hour?: number; daily_token_budget?: number }
export interface ECatalog {
  triggers: ETrigger[]; actions: EAction[]; operators: Record<string, string[]>; output_types: string[]; read_roles: string[]; modes: Mode[]; automatic_allow_list: string[];
  limits: { defaults: ELimits; ceilings: ELimits; max_steps?: number; max_outputs?: number; max_enum_values?: number; max_text_chars?: number; max_branches?: number; max_clauses?: number };
  read_tools?: { name: string; title?: string; description: string; roles?: string[] }[];
  alert_kinds?: string[]; definition_version?: number;
}
export interface EOutput { name: string; type: 'integer' | 'enum' | 'text'; min?: number; max?: number; values?: string[] }
/** model_provider_id of a step: 0 = the active provider, a positive id = that provider, LOCAL_MODEL_ID = the local model (it may use tools since 2.0.141). */
export const LOCAL_MODEL_ID = -1;
export interface EAgentStep { ref?: string; task?: string; task_en?: string; tools?: string[]; read_role?: string; model_provider_id?: number; outputs: EOutput[] }
export interface EClause { ref: string; op: string; value: unknown }
/** mode = the mode that RUNS; requested_mode = the user's intent (kept when a save lowered automatic to approval). */
export interface EResult { action: string; mode: Mode; requested_mode?: Mode; params?: Record<string, unknown> }
export interface EBranch { id?: string; label: string; label_en?: string; when?: { all: EClause[] }; else?: boolean; result: EResult }
export interface EStep { id: string; type: 'agent' | 'condition'; agent?: EAgentStep; branches?: EBranch[] }
export interface EDef { trigger: { type: string; filter: Record<string, unknown> }; steps: EStep[]; limits: ELimits }
export interface Loc2 { tr: string; en: string }
export interface ERun {
  id: number; flow_id: number; flow_key?: string; flow_name?: string; flow_name_en?: string; trigger_type: string; trigger_ref: string; trigger_data?: Record<string, unknown>;
  preview: boolean; status: string; node: string; actor: string; queued_at: string; started_at?: string; finished_at?: string; error: string; input_tokens: number; output_tokens: number; summary: string;
  cancel_requested?: boolean; error_en?: string;
  /** list items: outcome columns (matched_branch -1 = the condition was not reached) */
  matched_branch?: number; steps?: number; action?: string; result_status?: string; proposals?: number; automatic_applied?: number;
}
export interface BranchAuto { branch: number; matched?: boolean; reason?: Loc2; eligible?: boolean }
export type TS = { tr: T; en: T };
export interface ERunStep {
  run_id: number; n: number; step_id: string; kind: string; branch?: string; action?: string; mode?: string; status: string; outputs?: Record<string, unknown>; proposal_id?: number;
  undoable: boolean; undone_by?: string; undone_at?: string; error?: string; ms: number; input_tokens: number; output_tokens: number; model?: string;
}
export interface EFlow {
  /** compare-and-swap token: send it back on PUT and /automatic */
  id: number; key: string; name: string; name_en?: string; enabled: boolean; definition: EDef; definition_version: number; automatic_enabled_by?: string; automatic_enabled_at?: string;
  definition_changed_at: string; last_preview_ok_at?: string; consecutive_failures: number; created_by: string; updated_by: string; created_at: string; updated_at: string;
  state: 'disabled' | 'enabled' | 'error' | 'invalid'; invalid_reason?: Loc2; preview_branch_ids?: string[]; preview_ok: boolean; summary: Loc2; branch_notes: { branch: number; level: 'info' | 'warn'; note: Loc2 }[]; last_run?: ERun; automatic_branches: number[]; agent_refs: string[];
}
export interface EFlowsResp {
  availability: { available: boolean; reason?: string; enterprise?: boolean; licensed?: boolean; provider?: string; data_policy?: string };
  flows: EFlow[]; paused: boolean;
}
export interface EValidateResp { valid: boolean; definition?: EDef; summary?: Loc2; notes?: { branch: number; level: 'info' | 'warn'; note: Loc2 }[]; error?: string; error_en?: string; path?: string; status?: string }

export const flowSpecId = (id: number) => `f:${id}`;
export const pickLoc = (loc: Loc, tr: string, en?: string) => (loc === 'en' && en ? en : tr);

// ---- catalogue lookups ----
export const triggerOfCat = (cat: ECatalog, type: string) => cat.triggers.find((x) => x.type === type);
export const actionOfCat = (cat: ECatalog, name: string) => cat.actions.find((x) => x.name === name);
export const actionsFor = (cat: ECatalog, trigger: string) => cat.actions.filter((a) => a.triggers.includes(trigger));
export const modesFor = (cat: ECatalog, action: string): Mode[] => (actionOfCat(cat, action)?.modes ?? ['approval']) as Mode[];
/** Mode a branch falls back to when automatic is not allowed (server LoweredMode): approval, else preview. */
export const loweredMode = (cat: ECatalog, action: string): Mode => { const m = modesFor(cat, action).filter((x) => x !== 'automatic'); return m.includes('approval') ? 'approval' : m[0] ?? 'approval'; };

export const split = (def: EDef): { agents: EStep[]; cond: EStep | undefined } => ({ agents: def.steps.filter((s) => s.type === 'agent'), cond: def.steps.find((s) => s.type === 'condition') });
export const branchesOf = (def: EDef): EBranch[] => split(def).cond?.branches ?? [];
export const join = (agents: EStep[], branches: EBranch[]): EStep[] => [...agents, { id: 'decide', type: 'condition', branches }];
export const hasAutomatic = (def: EDef) => branchesOf(def).some((b) => b.result.mode === 'automatic');
/** The mode the user asked for: requested_mode when a save lowered it, else the running mode. */
export const wantedMode = (b: EBranch): Mode => b.result.requested_mode ?? b.result.mode;
/** Branches waiting for a preview before they can run automatically (intent kept by the server). */
/** Result for a wanted mode: an automatic wish is saved as running mode approval plus requested_mode automatic (the server promotes it after a preview and confirmation). */
export const modeResult = (action: string, wanted: Mode, params?: Record<string, unknown>): EResult => ({ action, mode: wanted === 'automatic' ? 'approval' : wanted, ...(wanted === 'automatic' ? { requested_mode: 'automatic' as Mode } : {}), ...(params ? { params } : {}) });
export const requestedAuto = (def: EDef): number[] => branchesOf(def).map((b, i) => (b.result.requested_mode === 'automatic' && b.result.mode !== 'automatic' ? i : -1)).filter((i) => i >= 0);
export const canonical = (def: EDef) => JSON.stringify(def);

// ---- fields a condition can refer to ----
export interface FieldRef { ref: string; label: string; type: FType; values?: string[]; min?: number; max?: number; group: 'trigger' | 'step' }
const shortLabel = (s: string) => s.replace(/\s*\([^)]*\)\s*$/, '').trim();
export const stepLabel = (t: T, agents: EStep[], id: string) => { const i = agents.findIndex((s) => s.id === id); return t('fx.step.n', { n: i + 1 }); };

/** Fields available to the condition step: the trigger's own fields and the outputs of every agent step (all come before the condition). */
export function availableFields(cat: ECatalog, def: EDef, loc: Loc, t: T): FieldRef[] {
  const trg = triggerOfCat(cat, def.trigger.type);
  const out: FieldRef[] = (trg?.fields ?? []).map((f) => ({ ref: `trigger.${f.name}`, label: shortLabel(pickLoc(loc, f.label, f.label_en)), type: f.type, values: f.values, min: f.min, max: f.max, group: 'trigger' }));
  const { agents } = split(def);
  for (const s of agents) {
    for (const o of s.agent?.outputs ?? []) {
      if (!o.name) continue;
      out.push({ ref: `${s.id}.${o.name}`, label: `${stepLabel(t, agents, s.id)}: ${o.name}`, type: o.type, values: o.values, min: o.min, max: o.max, group: 'step' });
    }
  }
  return out;
}
/** Text outputs of agent steps (for the note field of "write a note on the alert"). */
export const textOutputs = (fields: FieldRef[]) => fields.filter((f) => f.group === 'step' && f.type === 'text');

export const opKey = (op: string) => ({ '>=': 'ge', '<=': 'le', '>': 'gt', '<': 'lt', '==': 'eq', '!=': 'ne', in: 'in', contains: 'contains' } as Record<string, string>)[op] ?? op;
export const opSymbol = (op: string) => ({ '>=': '≥', '<=': '≤', '>': '>', '<': '<', '==': '=', '!=': '≠' } as Record<string, string>)[op];

export function valueText(f: FieldRef | undefined, v: unknown, t: T): string {
  if (Array.isArray(v)) return v.map((x) => valueText(f, x, t)).join(', ');
  if (f?.type === 'bool') return t(v ? 'fx.yes' : 'fx.no');
  if (f?.type === 'enum' && typeof v === 'string') { const k = `fx.enum.${v}`; const r = t(k); return r === k ? v : r; }
  return String(v ?? '');
}

/** "confidence >= 80" / "40-79" style label of a branch, from its clauses (used when the user leaves the label empty and for new rows). */
export function autoLabel(b: EBranch, fields: FieldRef[], t: T): string {
  if (b.else) return t('fx.else.label');
  const cl = b.when?.all ?? [];
  const by = new Map(fields.map((f) => [f.ref, f]));
  // A pair of bounds on one integer field reads as a range: >= 40 and < 80 -> 40-79.
  if (cl.length === 2 && cl[0].ref === cl[1].ref && by.get(cl[0].ref)?.type === 'integer') {
    const lo = cl.find((c) => c.op === '>=' || c.op === '>'), hi = cl.find((c) => c.op === '<' || c.op === '<=');
    if (lo && hi && typeof lo.value === 'number' && typeof hi.value === 'number') {
      const a = lo.op === '>' ? lo.value + 1 : lo.value, z = hi.op === '<' ? hi.value - 1 : hi.value;
      return `${shortLabel(by.get(lo.ref)?.label ?? lo.ref)} ${a}–${z}`;
    }
  }
  const one = (c: EClause) => {
    const f = by.get(c.ref);
    const sym = opSymbol(c.op);
    return `${shortLabel(f?.label ?? c.ref)} ${sym ?? t(`fx.op.${opKey(c.op)}`)} ${valueText(f, c.value, t)}`.trim();
  };
  return cl.map(one).join(` ${t('fx.and')} `);
}

/** Plain sentence of a branch: "If confidence is at least 80 -> add to the suggested group; a person approves." */
export function branchSentence(b: EBranch, fields: FieldRef[], cat: ECatalog, loc: Loc, t: T): string {
  const by = new Map(fields.map((f) => [f.ref, f]));
  const cond = b.else ? t('fx.sent.else') : t('fx.sent.if', { cond: (b.when?.all ?? []).map((c) => {
    const f = by.get(c.ref);
    return `${f?.label ?? c.ref} ${t(`fx.opLong.${opKey(c.op)}`)} ${valueText(f, c.value, t)}`;
  }).join(` ${t('fx.and')} `) });
  const a = actionOfCat(cat, b.result.action);
  const act = a ? pickLoc(loc, a.label, a.label_en) : b.result.action;
  const g = b.result.action === 'add_to_group' ? (b.result.params?.group === 'suggested' || !b.result.params?.group ? t('fx.sent.suggested') : t('fx.sent.groupId', { id: String(b.result.params?.group) })) : '';
  return t('fx.sent.row', { cond, act: g ? `${act} (${g})` : act, mode: t(`fx.sent.mode.${wantedMode(b)}`) });
}

// ---- building blocks ----
export const EMPTY_LIMITS = (cat: ECatalog | null): ELimits => ({ ...(cat?.limits.defaults ?? { max_actions_per_run: 20, max_automatic_per_day: 50, runs_per_hour: 120, daily_token_budget: 200000 }) });
export const newDef = (cat: ECatalog | null, type: string): EDef => ({ trigger: { type, filter: {} }, steps: join([], [{ label: '', result: { action: 'send_to_decision_center', mode: 'approval' }, else: true }]), limits: EMPTY_LIMITS(cat) });

/** Output presets of the "produced fields" editor. */
export const OUTPUT_PRESETS: { key: string; make: () => EOutput }[] = [
  { key: 'score', make: () => ({ name: 'score', type: 'integer', min: 0, max: 100 }) },
  { key: 'verdict', make: () => ({ name: 'verdict', type: 'enum', values: ['yes', 'no', 'unsure'] }) },
  { key: 'reason', make: () => ({ name: 'reason', type: 'text' }) },
];

let stepSeq = 0;
/** A step id the server accepts (lowercase letter first, a-z 0-9 _), unused in the definition. */
export function newStepId(def: EDef): string {
  const used = new Set(def.steps.map((s) => s.id));
  let id = '';
  do { id = `s${++stepSeq}`; } while (used.has(id));
  return id;
}
export const newAgentStep = (def: EDef, ref?: string): EStep => ({ id: newStepId(def), type: 'agent', agent: ref ? { ref, outputs: [] } : { task: '', tools: [], read_role: 'auditor', outputs: [] } });

/** Preset "3 branches by score range" on the first suitable integer field; labels in both languages. For the sensitive trigger it is the ready-made rule set. */
export function scorePreset(cat: ECatalog, def: EDef, ts: TS): EBranch[] | null {
  const ft = availableFields(cat, def, 'tr', ts.tr), fe = availableFields(cat, def, 'en', ts.en);
  const i = Math.max(0, ft.findIndex((x) => x.ref === 'trigger.sensitivity'));
  const pickI = ft.some((x) => x.ref === 'trigger.sensitivity') ? i : ft.findIndex((x) => x.type === 'integer' && (x.min === undefined || x.min === 0) && (x.max === undefined || x.max <= 100));
  const idx = pickI >= 0 ? pickI : ft.findIndex((x) => x.type === 'integer');
  if (idx < 0) return null;
  const f = ft[idx], sensitive = def.trigger.type === 'sensitive_fp_queued' && f.ref === 'trigger.sensitivity';
  const acts = actionsFor(cat, def.trigger.type);
  const main = sensitive ? 'add_to_group' : acts.find((a) => a.name !== 'send_to_decision_center' && a.name !== 'none' && a.modes.includes('approval'))?.name ?? 'send_to_decision_center';
  const mk = (label: string, label_en: string, when: EClause[] | null, action: string, mode: Mode): EBranch => ({ label, label_en, ...(when ? { when: { all: when } } : { else: true }), result: modeResult(action, mode, action === 'add_to_group' ? { group: 'suggested' } : undefined) });
  const mid = acts.some((a) => a.name === 'send_to_decision_center') ? 'send_to_decision_center' : 'none';
  const auto = (action: string): Mode => (sensitive ? 'automatic' : loweredMode(cat, action));
  const L = (hl: string, lo: string) => [`${shortLabel(ft[idx].label)} ${lo}`, `${shortLabel(fe[idx].label)} ${lo}`, hl];
  return [
    mk(L('', '\u2265 80')[0], L('', '\u2265 80')[1], [{ ref: f.ref, op: '>=', value: 80 }], main, auto(main)),
    mk(L('', '40\u201379')[0], L('', '40\u201379')[1], [{ ref: f.ref, op: '>=', value: 40 }, { ref: f.ref, op: '<', value: 80 }], mid, 'approval'),
    mk(ts.tr('fx.else.label'), ts.en('fx.else.label'), null, sensitive ? 'mark_false_positive' : 'none', sensitive ? 'automatic' : 'approval'),
  ];
}

/** Ready-made template: sensitive-data review by the sensitivity probability. Name and branch labels are saved in BOTH languages. */
export function sensitiveTemplate(cat: ECatalog | null, ts: TS): { name: string; name_en: string; def: EDef } {
  const both = (k: string) => [ts.tr(k), ts.en(k)];
  const [hi, hiE] = both('fx.tpl.hi'), [mid, midE] = both('fx.tpl.mid'), [el, elE] = both('fx.else.label');
  const def: EDef = {
    trigger: { type: 'sensitive_fp_queued', filter: {} },
    steps: join([], [
      { label: hi, label_en: hiE, when: { all: [{ ref: 'trigger.sensitivity', op: '>=', value: 80 }] }, result: modeResult('add_to_group', 'automatic', { group: 'suggested' }) },
      { label: mid, label_en: midE, when: { all: [{ ref: 'trigger.sensitivity', op: '>=', value: 40 }] }, result: { action: 'send_to_decision_center', mode: 'approval' } },
      { label: el, label_en: elE, else: true, result: modeResult('mark_false_positive', 'automatic') },
    ]),
    limits: EMPTY_LIMITS(cat),
  };
  return { name: ts.tr('fx.tpl.name'), name_en: ts.en('fx.tpl.name'), def };
}

/** Copy names: "<name> (kopya)" / "<name> (copy)", one per language, so the copy keeps both names. */
export function copyNames(name: string, nameEn: string | undefined, ts: TS): { name: string; name_en: string } {
  return { name: `${name} (${ts.tr('fx.copy.suffix')})`, name_en: `${nameEn || name} (${ts.en('fx.copy.suffix')})` };
}

/** Copy of an engine definition: branch ids dropped (the server assigns new ones), every automatic branch lowered to approval (a copy is never automatic). */
export function copyEngineDef(def: EDef, cat: ECatalog | null): { def: EDef; lowered: number } {
  const c: EDef = JSON.parse(JSON.stringify(def));
  let lowered = 0;
  for (const st of c.steps) for (const b of st.branches ?? []) {
    delete b.id;
    // Only a branch that RUNS automatically is "lowered"; a branch that merely requested automatic keeps its running mode and just loses the wish (a copy never carries it).
    if (b.result.mode === 'automatic') {
      b.result = { ...b.result, mode: cat ? loweredMode(cat, b.result.action) : 'approval' };
      lowered++;
    }
    delete b.result.requested_mode;
  }
  return { def: c, lowered };
}

/** Agent-backed ready automation -> engine flow draft: same trigger, the agent as the step (agent.ref = its key), a single "otherwise" branch to the Decision Center.
 *  ok = the catalogue knows the agent's trigger type; unmapped = trigger settings the engine trigger has no filter field for (listed to the user, never dropped silently). */
export function agentToFlowDraft(cat: ECatalog | null, a: { key: string; trigger: Record<string, unknown> & { type: string } }, ts?: TS): { ok: boolean; def: EDef | null; unmapped: string[] } {
  const trg = cat?.triggers.find((x) => x.type === a.trigger.type);
  if (!cat || !trg) return { ok: false, def: null, unmapped: [] };
  const filter: Record<string, unknown> = {};
  const unmapped: string[] = [];
  for (const k of ['kind', 'weekdays', 'month_day', 'hour', 'minute', 'kinds', 'min_severity']) {
    const v = a.trigger[k];
    if (v === undefined || v === null || (Array.isArray(v) && v.length === 0)) continue;
    if (trg.filter.some((f) => f.name === k)) filter[k] = v; else unmapped.push(k);
  }
  const base = newDef(cat, a.trigger.type);
  const acts = actionsFor(cat, a.trigger.type);
  const act = acts.some((x) => x.name === 'send_to_decision_center') ? 'send_to_decision_center' : 'none';
  // validate.go: a referenced-agent step still needs 1..MaxOutputs output fields (validateOutputs, lines 348-350) and every branch a label (line 416);
  // the agent's own task comes from the agent row, the model fills the outputs, so one text output (name [a-z_]{1,24}, text max 1..MaxTextChars) is the honest default.
  const cond: EStep = { id: 'decide', type: 'condition', branches: [{ label: ts?.tr('fx.else.label') ?? 'else', label_en: ts?.en('fx.else.label'), else: true, result: { action: act, mode: 'approval' } }] };
  const step = newAgentStep(base, a.key);
  if (step.agent) step.agent.outputs = [{ name: 'summary', type: 'text', max: 300 }];
  return { ok: true, def: { trigger: { type: a.trigger.type, filter }, steps: [step, cond], limits: base.limits }, unmapped };
}

/** Removes empty values the server would reject, fills branch labels, keeps the else branch last, and drops params the action does not take. */
export function cleanDef(def: EDef, cat: ECatalog | null, ts: TS): EDef {
  const d: EDef = JSON.parse(JSON.stringify(def));
  const fTr = cat ? availableFields(cat, d, 'tr', ts.tr) : [], fEn = cat ? availableFields(cat, d, 'en', ts.en) : [];
  const filter: Record<string, unknown> = {};
  for (const [k, v] of Object.entries(d.trigger.filter ?? {})) {
    if (v === '' || v === undefined || v === null) continue;
    if (Array.isArray(v) && v.length === 0) continue;
    filter[k] = v;
  }
  d.trigger.filter = filter;
  const { agents, cond } = split(d);
  for (const s of agents) {
    const a = s.agent;
    if (!a) continue;
    a.outputs = a.outputs.filter((o) => o.name.trim()).map((o) => ({ ...o, name: o.name.trim() }));
    if (a.ref) { delete a.task; delete a.task_en; delete a.tools; delete a.read_role; delete a.model_provider_id; } else {
      if (!a.task_en) delete a.task_en;
      if (!a.model_provider_id) delete a.model_provider_id;
    }
  }
  const bs = (cond?.branches ?? []).filter((b) => !b.else);
  const els = (cond?.branches ?? []).find((b) => b.else) ?? { label: '', else: true, result: { action: 'none', mode: 'approval' as Mode } };
  const ordered = [...bs, els];
  for (const b of ordered) {
    const spec = cat ? actionOfCat(cat, b.result.action) : undefined;
    if (spec) {
      const keep = new Set(spec.params.map((p) => p.name));
      const params: Record<string, unknown> = {};
      for (const [k, v] of Object.entries(b.result.params ?? {})) if (keep.has(k) && v !== '' && v !== undefined) params[k] = v;
      if (Object.keys(params).length) b.result.params = params; else delete b.result.params;
    }
    if (!b.label.trim()) { b.label = autoLabel(b, fTr, ts.tr); if (!b.label_en) b.label_en = autoLabel(b, fEn, ts.en); }
    if (!b.label_en) delete b.label_en;
    if (b.result.requested_mode !== 'automatic' || b.result.mode === 'automatic') delete b.result.requested_mode;
    if (b.else) delete b.when;
  }
  d.steps = join(agents, ordered);
  return d;
}

// ---- validate error -> where in the builder ----
export interface ErrWhere { section: 't' | 'steps' | 'results' | 'limits'; step?: number; output?: number; branch?: number; clause?: number; part?: 'label' | 'ref' | 'op' | 'value' | 'action' | 'mode' | 'params' | 'task' | 'tools' | 'role' | 'ref_agent' | 'when' }
export function whereOf(path: string | undefined): ErrWhere {
  const p = path ?? '';
  if (p.startsWith('trigger')) return { section: 't' };
  if (p.startsWith('limits')) return { section: 'limits' };
  const m = /^steps\[(\d+)\]/.exec(p);
  if (!m) return { section: 'results' };
  const step = Number(m[1]);
  const b = /branches\[(\d+)\]/.exec(p);
  if (b) {
    const c = /when\.all\[(\d+)\]/.exec(p);
    const part: ErrWhere['part'] = /\.label/.test(p) ? 'label' : /\.ref$/.test(p) ? 'ref' : /\.op$/.test(p) ? 'op' : /\.value$/.test(p) ? 'value' : /result\.action/.test(p) ? 'action' : /result\.mode/.test(p) ? 'mode' : /result\.params/.test(p) ? 'params' : /\.when/.test(p) ? 'when' : undefined;
    return { section: 'results', step, branch: Number(b[1]), clause: c ? Number(c[1]) : undefined, part };
  }
  const o = /outputs\[(\d+)\]/.exec(p);
  const part: ErrWhere['part'] = /\.task/.test(p) ? 'task' : /\.tools/.test(p) ? 'tools' : /\.read_role/.test(p) ? 'role' : /\.ref$/.test(p) ? 'ref_agent' : undefined;
  return { section: 'steps', step, output: o ? Number(o[1]) : undefined, part };
}

/** Index of the branch (within the condition step) an error path points at, for the inline message; -1 when it is not a branch error. */
export const branchIndexOf = (path: string | undefined) => { const m = /branches\[(\d+)\]/.exec(path ?? ''); return m ? Number(m[1]) : -1; };

// ---- automatic mode UX ----
export type AutoState = 'none' | 'unsaved' | 'needs_preview' | 'can_enable' | 'active';
/** What the automatic-mode banner says: nothing to do, a requested branch still waits for a preview, ready to enable (that branch matched in a clean admin preview), or already active. */
export function autoState(cat: ECatalog | null, flow: EFlow | null, dirty: boolean): AutoState {
  if (!flow || dirty) return flow ? 'none' : 'unsaved';
  if (hasAutomatic(flow.definition)) return 'active';
  const el = eligibleBranches(cat, flow.definition);
  if (el.length === 0) return 'none';
  const wish = requestedAuto(flow.definition).filter((i) => el.includes(i));
  const proven = (i: number) => { const id = branchesOf(flow.definition)[i]?.id; return !!id && !!flow.preview_branch_ids?.includes(id); };
  if (wish.length > 0) return wish.every(proven) ? 'can_enable' : 'needs_preview';
  return el.some(proven) ? 'can_enable' : 'none';
}
/** Branch indexes whose action may run without a person (catalogue "automatic" and in the allow-list). */
export function eligibleBranches(cat: ECatalog | null, def: EDef): number[] {
  if (!cat) return [];
  return branchesOf(def).map((b, i) => ({ b, i })).filter(({ b }) => actionOfCat(cat, b.result.action)?.automatic && cat.automatic_allow_list.includes(b.result.action)).map(({ i }) => i);
}
/** The edit would switch automatic mode off: the saved flow has automatic branches or an admin confirmation, and the definition differs. */
export const editClearsAutomatic = (flow: EFlow | null, def: EDef) => !!flow && (hasAutomatic(flow.definition) || !!flow.automatic_enabled_by) && canonical(flow.definition) !== canonical(def);

// ---- server errors ----
/** Every flows error is {status, code, error, error_en}: branch on the code, never on the shape. */
export const codeOf = (json: unknown): string => (json && typeof (json as { code?: unknown }).code === 'string' ? (json as { code: string }).code : '');
export const msgOf = (json: { error?: string; error_en?: string } | null | undefined, loc: Loc, status: number): string => (json ? pickLoc(loc, json.error ?? '', json.error_en) || json.error_en || '' : '') || `HTTP ${status}`;
/** Per-branch reasons of a 409 requires_preview answer. */
export interface AutoBranchReason { branch: number; id: string; label: string; ok: boolean; reason?: Loc2 }

export interface FlowErr { message: string; where: ErrWhere | null }
export function errorOf(json: { error?: string; error_en?: string; path?: string } | undefined | null, loc: Loc): FlowErr | null {
  if (!json || (!json.error && !json.error_en)) return null;
  return { message: pickLoc(loc, json.error ?? '', json.error_en) || json.error_en || '', where: json.path !== undefined ? whereOf(json.path) : null };
}

// ---- view -> graph model ----
export interface SpecOut { spec: FlowSpec; agents: AgentDef[] }
const trigSummary = (cat: ECatalog | null, def: EDef, loc: Loc, t: T): string | undefined => {
  const f = def.trigger.filter ?? {};
  const bits: string[] = [];
  for (const ff of triggerOfCat(cat ?? ({ triggers: [] } as unknown as ECatalog), def.trigger.type)?.filter ?? []) {
    const v = f[ff.name];
    if (v === undefined || v === null || v === '' || (Array.isArray(v) && v.length === 0)) continue;
    bits.push(`${shortLabel(pickLoc(loc, ff.label, ff.label_en))}: ${Array.isArray(v) ? v.join(', ') : ff.type === 'bool' ? t(v ? 'fx.yes' : 'fx.no') : String(v)}`);
  }
  return bits.length ? bits.join(' · ') : undefined;
};

export type ModelOption = { value: string; label: string; disabled?: boolean };

/** The local model's picker entry: "Local model - <name>" when one is loaded; "Local model (none loaded)" and not selectable when the status says there is none. */
export function localModelOption(t: T, local?: LocalModelInfo | null, withTools = false): ModelOption {
  // With tools it is also not selectable while the model server's context cannot hold one tool-using question (the server's text is shown under the picker).
  return { value: String(LOCAL_MODEL_ID), label: localModelLabel(t, local), disabled: (!!local && local.known && !local.loaded) || (withTools && !!local?.toolsBlocked) };
}

/** Options of a step's model picker: the active model, the local model, then every configured provider (local or cloud). */
export function stepModelOptions(t: T, providers: ProviderOpt[], local?: LocalModelInfo | null, withTools = false): ModelOption[] {
  return [
    { value: '0', label: t('fx.step.modelDefault') },
    localModelOption(t, local, withTools),
    ...providers.map((o) => ({ value: String(o.id), label: `${providerText(o)} · ${isLocalProvider(o) ? t('orch.agents.model.local') : t('orch.agents.model.cloud')}` })),
  ];
}

/** Options of a saved agent's model picker: the active model, the local model, then every configured provider (local or cloud). */
export function agentModelOptions(t: T, providers: ProviderOpt[], local?: LocalModelInfo | null, withTools = false): ModelOption[] {
  const active = providers.find((p) => p.active);
  return [
    { value: '0', label: active ? t('orch.agents.model.default', { name: providerText(active) }) : t('orch.agents.model.defaultPlain') },
    localModelOption(t, local, withTools),
    ...providers.map((p) => ({ value: String(p.id), label: `${providerText(p)} · ${isLocalProvider(p) ? t('orch.agents.model.local') : t('orch.agents.model.cloud')}` })),
  ];
}

/** An agent edit (saved agent) after the model choice changed: the tools stay (the local model runs the tool loop too, since 2.0.141). */
export function withAgentModel<A extends { reads: string[] }>(ag: A, id: number): A & { modelProviderId: number } {
  return { ...ag, modelProviderId: id };
}

/** Model text of an own (inline) step on the map: empty = the active model. */
export function stepModelLabel(t: T, id: number | undefined, providers: ProviderOpt[]): string {
  if (id === LOCAL_MODEL_ID) return t('fx.step.modelLocal');
  const p = id && id > 0 ? providers.find((x) => x.id === id) : undefined;
  return p ? providerText(p) : '';
}

/** Agent definitions of a flow's agent steps (inline ones get their own entry, a referenced one the shared agent's key). */
export function flowAgents(flow: { id: number; definition: EDef }, known: AgentDef[], byKey: Map<string, string>, loc: Loc, t: T, providers: ProviderOpt[] = []): AgentDef[] {
  const out: AgentDef[] = [];
  const { agents } = split(flow.definition);
  agents.forEach((s, i) => {
    const a = s.agent;
    if (!a) return;
    const outputs = a.outputs.map((o) => ({ field: o.name, type: o.type, example: '' }));
    if (a.ref && byKey.get(a.ref)) {
      const k = byKey.get(a.ref)!;
      const base = known.find((x) => x.key === k);
      out.push({ ...(base ?? { key: k, label: a.ref, task: '', reads: [], model: '' }), key: `${k}`, outputs: outputs.length ? outputs : base?.outputs ?? [] });
      return;
    }
    out.push({ key: `fa${flow.id}:${s.id}`, label: a.ref ? a.ref : t('fx.step.own', { n: i + 1 }), task: pickLoc(loc, a.task ?? '', a.task_en), reads: a.tools ?? [], model: a.model_provider_id === LOCAL_MODEL_ID ? 'local' : '', modelLabel: stepModelLabel(t, a.model_provider_id, providers), outputs });
  });
  return out;
}

/** A saved flow as the screen's flow model: list row, graph (trigger -> agent steps -> one result per branch), status. */
export function flowToSpec(f: EFlow, cat: ECatalog | null, agentKeys: Map<string, string>, agentDefs: AgentDef[], loc: Loc, t: T, providers: ProviderOpt[] = []): SpecOut {
  const { agents, cond } = split(f.definition);
  const ags = flowAgents(f, agentDefs, agentKeys, loc, t, providers);
  const chain: StepSpec[] = agents.map((s, i) => ({ id: s.id, type: 'agent' as const, agent: ags[i]?.key ?? `fa${f.id}:${s.id}`, label: ags[i]?.label }));
  const failing = f.state === 'error' || f.last_run?.status === 'failed';
  const fields = cat ? availableFields(cat, f.definition, loc, t) : [];
  const results: ResultSpec[] = (cond?.branches ?? []).map((b, i) => ({
    id: `b${i}`, action: b.result.action, cond: pickLoc(loc, b.label, b.label_en) || (b.else ? t('fx.else.label') : autoLabel(b, fields, t)), mode: b.result.mode,
    fail: f.last_run?.status === 'failed' && i === (cond?.branches?.length ?? 1) - 1,
  }));
  const spec: FlowSpec = {
    id: flowSpecId(f.id), name: pickLoc(loc, f.name, f.name_en), enabled: f.enabled, failing, failures: f.consecutive_failures,
    trigger: f.definition.trigger.type ? { key: f.definition.trigger.type as 'schedule', opts: {} } : undefined,
    trigSub: trigSummary(cat, f.definition, loc, t),
    chain, results, runs7: 0, errs7: 0, samples: [], src: { kind: 'flow', id: f.id },
    lastError: failing ? f.last_run?.error || undefined : undefined,
  };
  return { spec, agents: ags };
}

/** Counts of runs in the last 7 days per flow spec id (engine runs). */
export function engineRunCounts(runs: ERun[], now = Date.now()): Record<string, { runs: number; errs: number }> {
  const out: Record<string, { runs: number; errs: number }> = {};
  for (const r of runs) {
    if (now - Date.parse(r.queued_at) > 7 * 86400000) continue;
    const c = (out[flowSpecId(r.flow_id)] ??= { runs: 0, errs: 0 });
    c.runs++;
    if (r.status === 'failed') c.errs++;
  }
  return out;
}

/** Agent keys (as the definition's ref) -> the screen's agent key `a<id>`, from /api/v1/agents. */
export const agentKeyMap = (agents: { id: number; key: string }[]) => new Map(agents.map((a) => [a.key, `a${a.id}`]));

/** Flows that use an agent (by its key), from the flow list. */

/** One run of the engine as a row of the shared runs list. */
export function runToRow(r: ERun): import('../types').RunRow {
  return {
    kind: 'flow', run_id: r.id, owner_id: r.flow_id, name: r.flow_name ?? '', name_en: r.flow_name_en, trigger: r.preview ? 'preview' : r.trigger_type, trigger_ref: r.trigger_ref,
    result: r.status, tool_calls: 0, tokens: r.input_tokens + r.output_tokens, proposals: 0, node: r.node, started_at: r.started_at ?? r.queued_at, summary: r.summary, error: r.error, error_en: r.error_en,
    outcome: { matched_branch: r.matched_branch, action: r.action, result_status: r.result_status, proposals: r.proposals, automatic_applied: r.automatic_applied, steps: r.steps },
    duration_ms: r.started_at && r.finished_at ? Math.max(0, Date.parse(r.finished_at) - Date.parse(r.started_at)) : undefined,
  };
}

/** Plain result line of a run step: done / preview: what it would do / queued for approval / failed. */
export type StepOutcome = 'done' | 'preview' | 'approval' | 'failed' | 'skipped' | 'undone';
/** Dictionary key (fx.run.st.<key>) of a step status; applying and unknown keep their own words. */
export const statusKey = (status: string): string => (status === 'applying' || status === 'unknown' ? status : stepOutcome({ status } as ERunStep));
export const stepOutcome = (s: ERunStep): StepOutcome => (s.status === 'executed' ? 'done' : s.status === 'previewed' ? 'preview' : s.status === 'proposed' ? 'approval' : s.status === 'failed' ? 'failed' : s.status === 'undone' ? 'undone' : 'skipped');

/** Why the server lowered a branch: the reason text is in the step error / summary; these are the codes the run summary uses (shown verbatim when unknown). */
export const isDowngrade = (s: ERunStep) => s.status === 'proposed' && s.mode === 'automatic';

/** An output the server withheld (the role cannot read that data): exactly `{"redacted": true}`. */
export const isRedacted = (v: unknown) => typeof v === 'object' && v !== null && (v as { redacted?: unknown }).redacted === true;
