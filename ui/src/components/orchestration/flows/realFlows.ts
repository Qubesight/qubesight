// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Flows screen: maps the server's real objects (automation rules, agents, adapters, runs) onto the flow model the graph builder and the
// settings panel draw, and builds the write payloads back. Nothing here is invented: a flow offers only what its source supports.

import { KIND_ALERT_INTENT, normConfig, type AutoConfig, type AutoRule } from '@/components/automation/types';
import type { AgentAdapter, AgentTrigger, AgentView, AgentsResp } from '@/components/agents/types';
import type { RunRow } from '@/components/orchestration/types';
import { ALERT_RULE_TOOLS, DEFAULT_CFG, type AgentDef, type FlowSpec, type Mode, type ResultSpec, type TriggerKey } from './catalog';

type Loc = 'tr' | 'en';
const pick = (loc: Loc, tr: string, en?: string) => (loc === 'en' && en ? en : tr);

export const ruleFlowId = (id: number) => `r:${id}`;
export const agentFlowId = (id: number) => `a:${id}`;
export const adapterFlowId = (key: string) => `ad:${key}`;

const DAY_MS = 86400000;

/** One row of GET /api/v1/agents/runs/stats?days=7 (server-side counts; last_at is the latest run ever). */
export interface RunStat { kind: 'agent' | 'rule' | 'flow'; id: number; runs: number; errors: number; last_at: string | null; last_status?: string }
export interface RunStats { days: number; total: number; items: RunStat[] }
const statFlowId = (s: RunStat) => (s.kind === 'rule' ? ruleFlowId(s.id) : s.kind === 'flow' ? `f:${s.id}` : agentFlowId(s.id));
/** Stats -> per flow numbers. With stats known, a flow that has no item has never run. */
export function statCounts(st: RunStats): Record<string, { runs: number; errs: number; lastAt: string | null; lastStatus?: string }> {
  const out: Record<string, { runs: number; errs: number; lastAt: string | null; lastStatus?: string }> = {};
  for (const s of st.items ?? []) out[statFlowId(s)] = { runs: s.runs, errs: s.errors, lastAt: s.last_at, lastStatus: s.last_status };
  return out;
}
/** The stats numbers laid on a spec; without stats (older server) nothing is claimed about "never ran". */
export function withStats<T extends { id: string; runs7: number; errs7: number }>(f: T, st: RunStats | null, fallback?: { runs: number; errs: number }): T & { lastAt?: string | null; lastStatus?: string } {
  if (!st) return { ...f, runs7: fallback?.runs ?? 0, errs7: fallback?.errs ?? 0 };
  const c = statCounts(st)[f.id];
  return { ...f, runs7: c?.runs ?? 0, errs7: c?.errs ?? 0, lastAt: c?.lastAt ?? null, lastStatus: c?.lastStatus };
}

/** Per flow: runs and failures in the last 7 days, from the unified runs list (fallback when the server has no stats endpoint). */
export function runCounts(rows: RunRow[], now = Date.now()): Record<string, { runs: number; errs: number }> {
  const out: Record<string, { runs: number; errs: number }> = {};
  for (const r of rows) {
    if (now - Date.parse(r.started_at) > 7 * DAY_MS) continue;
    const id = r.kind === 'rule' ? ruleFlowId(r.owner_id) : agentFlowId(r.owner_id);
    const c = (out[id] ??= { runs: 0, errs: 0 });
    c.runs++;
    if (r.result === 'failed' || (r.counts?.errors ?? 0) > 0) c.errs++;
  }
  return out;
}

export function ruleToFlow(r: AutoRule): FlowSpec {
  const cfg = normConfig(r.config);
  const intent = r.kind === KIND_ALERT_INTENT;
  const failing = r.state === 'error' || r.consecutive_failures > 0;
  const results: ResultSpec[] = [{ id: 'a', action: 'open_person_tickets', mode: r.mode, n: (r.today?.tickets ?? 0) + (r.today?.proposed ?? 0), fail: failing }];
  return {
    id: ruleFlowId(r.id), name: r.name, enabled: r.enabled, failing, failures: r.consecutive_failures,
    capsWaiting: r.notice === 'caps' ? r.waiting ?? r.last_run?.counts.capped ?? 0 : 0,
    trigger: { key: intent ? 'alert' : 'sensitive_dml', opts: {} },
    cfg,
    // The engine's real order (match.go Exclusion: users, applications, hosts, then hours; engine.go batch: change records, person lookup, caps).
    chain: intent
      ? [{ id: 'skip', type: 'rule', rule: 'skip' }, { id: 'limits', type: 'rule', rule: 'limits' }]
      : [{ id: 'skip', type: 'rule', rule: 'skip' }, { id: 'time', type: 'rule', rule: 'time' }, { id: 'changes', type: 'rule', rule: 'changes' }, { id: 'limits', type: 'rule', rule: 'limits' }],
    results, runs7: 0, errs7: 0, samples: [],
    src: { kind: 'rule', id: r.id }, fixedOrder: true,
    lastError: failing ? r.last_error || undefined : undefined,
  };
}

const TRIG: Record<AgentTrigger['type'], TriggerKey> = { alert_opened: 'alert', schedule: 'schedule', manual: 'manual' };

/** Model text shown on an agent node: the provider and model that would be used now. */
const modelText = (a: AgentView) => a.model_label || '';

export function agentDefOf(a: AgentView, loc: Loc, write: string[], readLabel: (id: string) => string): AgentDef {
  return {
    key: `a${a.id}`, label: pick(loc, a.name, a.name_en), task: pick(loc, a.goal, a.goal_en),
    reads: a.tools.filter((t) => !write.includes(t)), model: modelText(a), modelLabel: modelText(a),
    outputs: [{ field: readLabel('note'), type: '', example: '' }],
  };
}

export function agentToFlow(a: AgentView, meta: AgentsResp, loc: Loc): FlowSpec {
  const by = new Map((meta.tools ?? []).map((t) => [t.name, t]));
  const write = a.tools.filter((t) => by.get(t)?.write);
  const offered = write.filter((t) => !ALERT_RULE_TOOLS.includes(t));
  const keep = write.filter((t) => ALERT_RULE_TOOLS.includes(t));
  const failing = a.consecutive_failures > 0 || a.last_run?.status === 'failed';
  const tr = a.trigger;
  const results: ResultSpec[] = [...offered.map((t) => ({ id: t, action: t, mode: a.mode as Mode })), { id: 'note', action: 'agent_note', mode: a.mode as Mode }]
    .map((x) => ({ ...x, fail: failing }));
  return {
    id: agentFlowId(a.id), name: pick(loc, a.name, a.name_en), enabled: a.enabled, failing,
    trigger: { key: TRIG[tr.type], opts: {} },
    cfg: { ...DEFAULT_CFG, alert_kinds: tr.kinds ?? [], min_severity: (tr.min_severity as AutoConfig['min_severity']) || 'medium' },
    agentTrigger: { type: tr.type, kind: tr.kind, weekdays: tr.weekdays, month_day: tr.month_day, hour: tr.hour, minute: tr.minute },
    chain: [{ id: 'agent', type: 'agent', agent: `a${a.id}` }],
    results, runs7: 0, errs7: 0, samples: [],
    src: { kind: 'agent', id: a.id }, av: a, failures: a.consecutive_failures,
    lastError: failing ? (a.last_run?.error || undefined) : undefined,
    keepTools: keep,
    ag: { goal: a.goal, goal_en: a.goal_en, name_en: a.name_en, reads: a.tools.filter((t) => !write.includes(t)), limits: a.limits, readRole: a.read_role, modelProviderId: a.model_provider_id ?? 0, modelLabel: a.model_label, modelMissing: a.model_missing, builtin: a.builtin },
  };
}

export function adapterToFlow(ad: AgentAdapter, loc: Loc): FlowSpec {
  const failing = ad.state === 'failed';
  return {
    id: adapterFlowId(ad.key), name: pick(loc, ad.name.tr, ad.name.en), enabled: ad.enabled, failing,
    trigger: { key: 'schedule', opts: {} },
    chain: [{ id: 'agent', type: 'agent', agent: `ad:${ad.key}` }],
    results: [{ id: 'note', action: 'agent_note', fail: failing }],
    runs7: 0, errs7: 0, samples: [],
    src: { kind: 'adapter', id: ad.key }, readOnly: { link: ad.link },
  };
}

export function adapterDefOf(ad: AgentAdapter, loc: Loc): AgentDef {
  return { key: `ad:${ad.key}`, label: pick(loc, ad.name.tr, ad.name.en), task: '', reads: [], model: '', modelLabel: '', outputs: [] };
}

/** All flows for the list and the map, with 7-day counts filled from the runs. */
export function buildFlows(rules: AutoRule[], meta: AgentsResp | null, runs: RunRow[], loc: Loc, stats: RunStats | null = null): { flows: FlowSpec[]; agents: AgentDef[] } {
  const counts = runCounts(runs);
  const agents: AgentDef[] = [];
  const flows: FlowSpec[] = rules.map(ruleToFlow);
  if (meta) {
    const by = new Map((meta.tools ?? []).map((t) => [t.name, t]));
    for (const a of meta.agents ?? []) {
      const write = a.tools.filter((t) => by.get(t)?.write);
      agents.push(agentDefOf(a, loc, write, () => (loc === 'en' ? 'note' : 'not')));
      flows.push(agentToFlow(a, meta, loc));
    }
    for (const ad of meta.adapters ?? []) {
      agents.push(adapterDefOf(ad, loc));
      flows.push(adapterToFlow(ad, loc));
    }
  }
  return {
    agents,
    flows: flows.map((f) => {
      return withStats(f, stats, counts[f.id]);
    }),
  };
}

/** Body for PUT /api/v1/automations/{id} (name and the whole Config; mode and enabled go through their own calls). */
export const ruleBody = (f: FlowSpec) => ({ name: f.name, config: f.cfg });

/** Body for POST /api/v1/automations. A new automation always starts DISABLED (and in preview): the person turns it on. */
export const ruleCreateBody = (f: FlowSpec) =>
  f.trigger?.key === 'alert'
    ? { name: f.name, kind: KIND_ALERT_INTENT, template: KIND_ALERT_INTENT, config: f.cfg, enabled: false }
    : { name: f.name, template: 'sensitive_followup', config: f.cfg, enabled: false };

/** Agent trigger as the server expects it, from the flow's trigger fields. */
export function triggerOf(f: FlowSpec): AgentTrigger {
  const t = f.agentTrigger ?? { type: 'manual' as const };
  if (f.trigger?.key === 'alert') return { type: 'alert_opened', kinds: f.cfg?.alert_kinds ?? [], min_severity: f.cfg?.min_severity ?? 'medium' };
  if (f.trigger?.key === 'schedule') return { type: 'schedule', kind: t.kind ?? 'daily', weekdays: t.kind === 'weekly' ? t.weekdays ?? [] : undefined, month_day: t.kind === 'monthly' ? t.month_day : undefined, hour: t.hour ?? 7, minute: t.minute ?? 0 };
  return { type: 'manual' };
}

/** Tools of an agent after an edit: the chosen result tools plus the alarm-rule tools it already had and the read tools (kept as they are). */
export function toolsOf(f: FlowSpec, readTools: string[]): string[] {
  const chosen = f.results.map((r) => r.action).filter((x): x is string => !!x && x !== 'agent_note');
  return Array.from(new Set([...readTools, ...chosen, ...(f.keepTools ?? [])]));
}
