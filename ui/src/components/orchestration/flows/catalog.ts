// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Flows screen: option catalogues and the flow model shared by the real mappers (realFlows.ts), the graph builder and the settings panel.
// The tool catalogue below is the product's MCP / chat catalogue (cmd/control-plane/internal/api: mcpTools, aiReadHelperTools, aiWriteTools, maskingDraftTool).

import type { AutoConfig } from '@/components/automation/types';
import type { AgentView } from '@/components/agents/types';

export type Mode = 'preview' | 'approval' | 'automatic';
export type FlowType = 'agent' | 'rule';
/** Old sources use alert / sensitive_dml / schedule / manual; the flows engine adds the three typed triggers below. */
export type TriggerKey = 'alert' | 'sensitive_dml' | 'schedule' | 'manual' | 'sensitive_fp_queued' | 'ticket_replied' | 'alert_opened';
/** Result = one real write tool (they only PROPOSE; a person approves). */
export type ActionKey = string;

export interface Choice { id: string; label: string }
export interface TriggerDef { key: TriggerKey; label: string; node: string; opts: { id: string; label: string; choices: Choice[] }[] }
export const TRIGGERS: TriggerDef[] = (['sensitive_dml', 'alert', 'schedule', 'manual'] as TriggerKey[]).map((key) => ({ key, label: `flows.trig.${key}.label`, node: `flows.trig.${key}.node`, opts: [] }));
/** Triggers of the flows engine (server catalogue). `schedule` and `manual` of an engine flow use the same node text as the old ones. */
export const ENGINE_TRIGGERS: TriggerDef[] = (['sensitive_fp_queued', 'ticket_replied', 'alert_opened'] as TriggerKey[]).map((key) => ({ key, label: `fx.trig.${key}.label`, node: `fx.trig.${key}.node`, opts: [] }));
export const trigDef = (key?: string): TriggerDef | undefined => TRIGGERS.find((x) => x.key === key) ?? ENGINE_TRIGGERS.find((x) => x.key === key);

/** Translator the pure helpers (graph, summaries) take; label fields of the catalogues below are dictionary keys. */
export type T = (key: string, v?: Record<string, string | number>) => string;

export const TICK_NOTE = 'flows.tickNote';

/** Tool name in the product's own wording (orch.agents.tool.name.*); an unknown tool shows its id. */
export const toolName = (t: T, id: string) => {
  const k = `orch.agents.tool.name.${id}`;
  const v = t(k);
  return v === k ? id : v;
};

export interface AgentDef { key: string; label: string; task: string; /** read tool ids */ reads: string[]; model: string; /** provider and model text shown on the node */ modelLabel?: string; outputs: { field: string; type: string; example: string }[] }

// ---- Real automation.Config (cmd/control-plane/internal/automation/types.go) ----
export const OPERATIONS = ['DML', 'DDL', 'DCL', 'SELECT'];
export const SEVERITIES: Choice[] = ['info', 'low', 'medium', 'high', 'critical'].map((id) => ({ id, label: `flows.sev.${id}` }));
/** automation.DefaultConfig() plus the intent defaults (alert_types.go). */
export const DEFAULT_CFG: AutoConfig = {
  group_ids: [], no_groups: false, tables: [], operations: ['DML', 'DDL', 'DCL'], servers: [], databases: [],
  exclude_service_accounts: true, exclude_users: [], exclude_apps: [], exclude_hosts: [], hours_mode: 'always', hours_start: '08:00', hours_end: '18:00', weekdays_only: true, tz: '',
  check_changes: true, window_before_minutes: 60, window_after_minutes: 60, notify_covered: false,
  lang: '', severity: 'medium', template_tr: '', template_en: '', period: 'day', fallback_mail: '',
  max_per_run: 20, max_per_day: 100, max_per_person: 1,
  alert_kinds: [], min_severity: 'medium', quiet_hours: false, quiet_start: '22:00', quiet_end: '07:00', refire_days: 7, auto_close_expected: false,
};

export interface RuleDef { key: string; label: string; short: string; desc: string; allow: TriggerKey[] }
export const RULES: RuleDef[] = [
  { key: 'skip', label: 'flows.rule.skip.label', short: 'flows.rule.skip.short', desc: 'flows.rule.skip.desc', allow: ['sensitive_dml', 'alert'] },
  { key: 'time', label: 'flows.rule.time.label', short: 'flows.rule.time.short', desc: 'flows.rule.time.desc', allow: ['sensitive_dml'] },
  { key: 'changes', label: 'flows.rule.changes.label', short: 'flows.rule.changes.short', desc: 'flows.rule.changes.desc', allow: ['sensitive_dml'] },
  { key: 'limits', label: 'flows.rule.limits.label', short: 'flows.rule.limits.short', desc: 'flows.rule.limits.desc', allow: ['sensitive_dml', 'alert'] },
];
export interface ActionDef { key: ActionKey; label: string; node: string; allow: TriggerKey[]; noAuto?: string; changes: string; actor: string; undo: string }
const ALL: TriggerKey[] = ['alert', 'sensitive_dml', 'schedule', 'manual'];
/** Tools that manage alarm rules: never offered as a result; an agent that already has one shows it read-only and keeps it on save. */
export const ALERT_RULE_TOOLS = ['create_alert_rule', 'update_alert_rule'];
export const ACTIONS: ActionDef[] = ['open_person_tickets', 'propose_masking_rules', 'create_saved_report', 'create_report_delivery', 'agent_note'].map((key) => ({
  key, label: `flows.act.${key}.label`, node: `flows.act.${key}.node`, allow: (key === 'open_person_tickets' ? ALL : ['alert', 'schedule', 'manual']) as TriggerKey[],
  noAuto: key === 'open_person_tickets' || key === 'agent_note' ? undefined : key === 'propose_masking_rules' ? 'flows.act.noAuto.masking' : 'flows.act.noAuto.onlyPerson',
  changes: `flows.act.${key}.changes`, actor: `flows.act.${key}.actor`, undo: `flows.act.${key}.undo`,
}));
/** Result actions of the flows engine (server catalogue names); label fields are dictionary keys. */
export const ENGINE_ACTION_KEYS = ['add_to_group', 'mark_false_positive', 'open_person_ticket', 'write_alarm_note', 'send_to_decision_center', 'none'];
export const ENGINE_ACTIONS: ActionDef[] = ENGINE_ACTION_KEYS.map((key) => ({
  key, label: `fx.act.${key}.label`, node: `fx.act.${key}.node`, allow: ['alert', 'sensitive_dml', 'schedule', 'manual'] as TriggerKey[],
  changes: `fx.act.${key}.changes`, actor: `fx.act.${key}.actor`, undo: `fx.act.${key}.undo`,
}));
export const TICKET_CHAIN = ['flows.chain.mail', 'flows.chain.remind', 'flows.chain.escalate', 'flows.chain.waiting'];

export interface ResultSpec { id: string; action?: ActionKey; cond?: string; mode?: Mode; note?: string; n?: number; fail?: boolean }
/** One processing step: an agent (reusable AI worker) or a rule. `opt` is the condition of a "cond" rule. */
export interface StepSpec { id: string; type?: FlowType; agent?: string; rule?: string; opt?: string; label?: string }
export interface FlowSpec {
  /** 'r:<rule id>' | 'a:<agent id>' | 'ad:<adapter key>' | a client id for a draft. */
  id: string; name: string; enabled: boolean; failing?: boolean; draft?: boolean;
  trigger?: { key: TriggerKey; opts: Record<string, string> };
  /** The real rule configuration (automation.Config); every field of it has a place in the builder. */
  cfg?: AutoConfig;
  chain: StepSpec[];
  results: ResultSpec[];
  runs7: number; errs7: number;
  /** From GET /agents/runs/stats: latest run ever (null = never ran) and its status; undefined while the stats are not known (older server: no claim either way). */
  lastAt?: string | null; lastStatus?: string;
  samples: { inp: string; out: string }[];
  /** Where the flow comes from; the panel writes back through that source's endpoints. */
  src?: { kind: 'rule' | 'agent' | 'adapter' | 'flow'; id: number | string };
  /** Agent trigger (schedule fields; kinds / min severity of an alert trigger live in cfg). */
  agentTrigger?: AgentTriggerSpec;
  /** Server's last error (rule state error, consecutive failures, last failed agent run): shown as the tooltip of a red node. */
  lastError?: string;
  /** Adapters (daily briefing, sensitive AI review): shown, never edited here. */
  readOnly?: { link: string };
  /** Rule-backed flows evaluate their condition rows in the engine's fixed order; the order buttons are hidden. */
  fixedOrder?: boolean;
  /** Alert-rule tools an agent already has: shown read-only and kept on save. */
  keepTools?: string[];
  /** Editable agent fields of an agent-backed flow (also a new agent draft). */
  ag?: AgentEdit;
  /** Consecutive failures and items held by a cap (rule notice), from the server. */
  failures?: number;
  capsWaiting?: number;
  /** The raw agent (technical details, model state). */
  av?: AgentView;
  /** A new automation: which engine backs it (an alert trigger lets the user choose). */
  backing?: 'rule' | 'agent';
  /** Flows engine: one-line filter summary of the trigger node. */
  trigSub?: string;
}
export interface AgentLimitsSpec { runs_per_hour: number; steps_per_run: number; tool_calls_per_run: number; daily_token_budget: number }
export interface AgentEdit { goal: string; goal_en?: string; name_en?: string; reads: string[]; limits: AgentLimitsSpec; readRole: string; modelProviderId: number; /** provider label that would be used now, and a chosen provider that no longer exists */ modelLabel?: string; modelMissing?: boolean; builtin?: boolean }
export interface AgentTriggerSpec { type: 'manual' | 'alert_opened' | 'schedule'; kind?: 'daily' | 'weekly' | 'monthly'; weekdays?: number[]; month_day?: number; hour?: number; minute?: number }

export const WEEKDAYS = [1, 2, 3, 4, 5, 6, 7].map((id) => ({ id, label: `flows.day.${id}` }));
const p2 = (n?: number) => String(n ?? 0).padStart(2, '0');
/** "Every day 07:00", "Every week Mon, Thu 07:00", "Every month day 15 07:00" (agent schedule trigger). */
export function scheduleText(t: T, sp?: AgentTriggerSpec): string {
  if (!sp || sp.type !== 'schedule') return '';
  const at = `${p2(sp.hour)}:${p2(sp.minute)}`;
  if (sp.kind === 'weekly') return t('flows.sched.weekly', { days: (sp.weekdays ?? []).map((d) => t(`flows.day.${d}`)).join(', '), at });
  if (sp.kind === 'monthly') return sp.month_day ? t('flows.sched.monthly', { day: sp.month_day, at }) : t('flows.sched.monthlyLast', { at });
  return t('flows.sched.daily', { at });
}

/** Definition of a result tool; a write tool the catalogue does not know yet gets a plain generic entry (never a crash). */
export function actionOf(key?: string): ActionDef {
  return ACTIONS.find((a) => a.key === key) ?? ENGINE_ACTIONS.find((a) => a.key === key) ?? { key: key ?? '', label: key ?? '', node: key ?? '', allow: ['alert', 'sensitive_dml', 'schedule', 'manual'], noAuto: 'flows.act.noAuto.generic', changes: 'flows.act.generic.changes', actor: 'flows.act.generic.actor', undo: 'flows.act.generic.undo' };
}
