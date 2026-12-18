// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Agents: API types and small helpers.

export type AgentMode = 'preview' | 'approval' | 'automatic';
export const AGENT_MODES: AgentMode[] = ['preview', 'approval', 'automatic'];
export const TRIGGER_TYPES = ['manual', 'alert_opened', 'schedule'] as const;
export const SCHEDULE_KINDS = ['daily', 'weekly', 'monthly'] as const;
export const SEVERITIES = ['info', 'low', 'medium', 'high', 'critical'] as const;
export const AVAIL_REASONS = ['not_licensed', 'no_llm', 'provider_invalid'] as const;
export const ADAPTER_STATES = ['ok', 'off', 'failed', 'running'] as const;
export const RUN_STATUSES = ['queued', 'running', 'done', 'failed', 'cancelled', 'skipped_budget', 'skipped_paused'] as const;

export interface AgentTrigger {
  type: 'manual' | 'alert_opened' | 'schedule';
  kinds?: string[];
  min_severity?: string;
  kind?: 'daily' | 'weekly' | 'monthly';
  weekdays?: number[];
  month_day?: number;
  hour?: number;
  minute?: number;
}

export interface AgentLimits {
  runs_per_hour: number;
  steps_per_run: number;
  tool_calls_per_run: number;
  daily_token_budget: number;
}

export interface AgentRun {
  id: number;
  agent_id: number;
  agent_key?: string;
  agent_name?: string;
  trigger: string;
  trigger_ref: string;
  attempt: number;
  mode: AgentMode;
  status: string;
  node: string;
  actor: string;
  queued_at: string;
  started_at?: string;
  finished_at?: string;
  steps: number;
  tool_calls: number;
  input_tokens: number;
  output_tokens: number;
  proposals: number;
  summary: string;
  error: string;
  cancel_requested: boolean;
  /** Tool steps that returned an error; when > 0 a finished run is shown as a warning (derived from the steps). */
  failed_tools?: number;
}

export interface AgentView {
  /** Engine flows that use this agent (server computed). */
  used_in_flows?: { id: number; name: string; name_en?: string }[];
  id: number;
  key: string;
  name: string;
  name_en?: string;
  builtin: boolean;
  goal: string;
  goal_en?: string;
  enabled: boolean;
  mode: AgentMode;
  trigger: AgentTrigger;
  tools: string[];
  limits: AgentLimits;
  read_role: string;
  created_by: string;
  updated_by: string;
  automatic_enabled_by?: string;
  created_at: string;
  updated_at: string;
  consecutive_failures: number;
  today: { runs: number; proposals: number; tokens: number };
  running: boolean;
  /** LLM provider chosen for this agent (0 = the active provider) and the provider label (name and model) that would be used now. */
  model_provider_id?: number;
  model_label?: string;
  /** A provider was chosen but no longer exists or is invalid; runs use the default. */
  model_missing?: boolean;
  last_run?: AgentRun;
}

export interface AgentTool {
  name: string;
  title?: string;
  description: string;
  write: boolean;
  automatic_allowed: boolean;
  /** Read roles that may use the tool (derived by the server from its authorisation rules); the agent's read role must be one of them. */
  roles?: string[];
}

/** Can the tool be used with this read role? Without a role list (older server) there is no limit. */
export function toolUsableWith(tool: AgentTool | undefined, role: string): boolean {
  return !tool?.roles || tool.roles.length === 0 || tool.roles.includes(role);
}

export interface AgentAdapter {
  key: string;
  name: { tr: string; en: string };
  enabled: boolean;
  state: string;
  last_run_at?: string;
  link: string;
}

export interface AgentsResp {
  availability: { available: boolean; reason?: string; message?: { tr: string; en: string }; provider?: string; data_policy?: string; enterprise?: boolean; licensed?: boolean };
  agents: AgentView[];
  adapters: AgentAdapter[];
  settings?: { paused: boolean; paused_by: string; paused_at?: string };
  tools: AgentTool[];
  limits: { defaults: AgentLimits; ceilings: AgentLimits; max_concurrent_runs: number };
  read_roles: string[];
  automatic_allow_list: string[];
  alert_kinds: string[];
}

export const AGENTS_URL = '/api/v1/agents';

/** Tells listening panels that agents changed (pause, new agent, run). */
export const ORCH_CHANGED = 'qs:orch:changed';
export function announceOrchChanged(): void {
  if (typeof window !== 'undefined') window.dispatchEvent(new CustomEvent(ORCH_CHANGED));
}

type T = (k: string, p?: Record<string, string | number>) => string;
const pad = (n?: number) => String(n ?? 0).padStart(2, '0');

/** Plain-text trigger summary: "Alert opened, medium+", "Weekly Mon, Thu 07:00", "Manual". */
export function triggerSummary(t: T, tr: AgentTrigger): string {
  if (tr.type === 'alert_opened') {
    const sev = t('orch.agents.trig.sevPlus', { sev: t(`assurance.severity.${tr.min_severity || 'medium'}`).toLowerCase() });
    const kinds = tr.kinds && tr.kinds.length ? `, ${t('orch.agents.trig.kinds', { n: tr.kinds.length })}` : '';
    return `${t('orch.agents.trig.alert_opened')}, ${sev}${kinds}`;
  }
  if (tr.type === 'schedule') {
    const at = `${pad(tr.hour)}:${pad(tr.minute)}`;
    if (tr.kind === 'weekly') return `${t('orch.agents.sched.weekly')} ${(tr.weekdays ?? []).map((d) => t(`orch.agents.day.d${d}`)).join(', ')} ${at}`;
    if (tr.kind === 'monthly') return `${t('orch.agents.sched.monthly')} ${tr.month_day ? t('orch.agents.sched.day', { n: tr.month_day }) : t('orch.agents.sched.lastDay')} ${at}`;
    return `${t('orch.agents.sched.daily')} ${at}`;
  }
  return t('orch.agents.trig.manual');
}

/** Localised text from the server's two-language error body (error / error_en). */
export function locError(json: { error?: string; error_en?: string } | null | undefined, locale: string, status: number): string {
  if (!json) return `HTTP ${status}`;
  return (locale === 'en' ? json.error_en || json.error : json.error || json.error_en) || `HTTP ${status}`;
}

/** Agent note on an alert (GET /api/v1/agents/alert-notes). */
export interface AlertNote {
  id: number;
  alert_id: number;
  run_id: number;
  agent_key: string;
  agent_name: string;
  agent_name_en?: string;
  text_tr: string;
  text_en: string;
  created_at: string;
}

/**
 * How a note is shown: a note is stored in ONE language (the run's) and never translated. The UI-language text if present, else the other;
 * `lang` is set when the note's language differs from the UI (small language tag). The title uses the agent's UI-language name.
 */
export function agentNoteView(note: AlertNote, locale: string): { text: string; name: string; lang: 'tr' | 'en' | null } {
  const want: 'tr' | 'en' = locale === 'en' ? 'en' : 'tr';
  const own = want === 'en' ? note.text_en : note.text_tr;
  const text = own || note.text_en || note.text_tr || '';
  const noteLang: 'tr' | 'en' = own ? want : note.text_en ? 'en' : 'tr';
  const name = want === 'en' && note.agent_name_en ? note.agent_name_en : note.agent_name;
  return { text, name, lang: text && noteLang !== want ? noteLang : null };
}
