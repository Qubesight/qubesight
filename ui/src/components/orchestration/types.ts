// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Orchestration: API types and small helpers of the Decisions and Runs tabs.

import { agoDuration, type UnitLocale } from '@/lib/units';

export const DECISION_SOURCES = ['agent_proposals', 'automation_proposals', 'change_proposals', 'sensitive_review', 'masking', 'tickets', 'needs_mapping'] as const;
export const RUN_RESULTS = ['queued', 'running', 'done', 'failed', 'cancelled', 'skipped_budget', 'skipped_paused'] as const;
export const RUN_TRIGGERS = ['alert_opened', 'schedule', 'manual', 'preview'] as const;
export const STEP_KINDS = ['model', 'tool', 'proposal', 'note'] as const;

export type DecisionAction = 'approve' | 'reject' | 'open';

export interface ChangeField {
  label: string;
  label_en?: string;
  before?: string;
  after: string;
  after_en?: string;
}

export interface DecisionRow {
  source: string;
  id: string;
  what: { tr: string; en: string };
  who?: string;
  object?: string;
  count?: number;
  created_at?: string;
  expires_at?: string;
  actions: DecisionAction[];
  bulk: boolean;
  payload_hash?: string;
  summary?: { fields?: ChangeField[] } | null;
  link: string;
  /** agent_proposals rows: "flow" when the proposal came from a flows engine run; kind = the action name. */
  via?: string;
  /** "flow" | "agent" for agent_proposals rows. */
  source_kind?: 'flow' | 'agent';
  flow_id?: number;
  flow_run_id?: number;
  kind?: string;
}

export interface DecisionsResp {
  decisions: DecisionRow[];
  failed_sources: string[];
  can_act: boolean;
}

export interface RunRow {
  kind: 'agent' | 'rule' | 'flow';
  run_id: number;
  owner_id: number;
  name: string;
  name_en?: string;
  trigger: string;
  trigger_ref?: string;
  result: string;
  steps?: number;
  tool_calls: number;
  failed_tools?: number;
  tokens: number;
  proposals: number;
  duration_ms?: number;
  node?: string;
  started_at: string;
  summary?: string;
  error?: string;
  error_en?: string;
  /** Flow runs: what the run decided (matched_branch -1 = the condition was not reached). */
  outcome?: { matched_branch?: number; action?: string; result_status?: string; proposals?: number; automatic_applied?: number; steps?: number };
  counts?: Record<string, number>;
}

export interface RunStep {
  n: number;
  kind: string;
  tool?: string;
  args?: unknown;
  result?: string;
  tokens: number;
  ms: number;
  proposal_id?: number;
}

/** A finished agent run whose tool steps returned errors: the result is shown as "tools failed" (a warning), not as done. */
export function toolsFailed(r: { result?: string; status?: string; failed_tools?: number }): boolean {
  return (r.result ?? r.status) === 'done' && (r.failed_tools ?? 0) > 0;
}

/** Time left: "3 sa" / "3h" (the caller adds "in"); null when already past (the caller says "expired"). */
export function untilDuration(v: string | undefined, locale: UnitLocale): string | null {
  if (!v) return null;
  const s = (new Date(v).getTime() - Date.now()) / 1000;
  if (Number.isNaN(s) || s <= 0) return null;
  return agoDuration(s, locale);
}

/** Short duration: 950 ms, 12 s. */
export function fmtRunMs(ms: number | undefined, locale: UnitLocale): string {
  if (ms === undefined || ms === null) return '—';
  if (ms < 1000) return `${ms} ms`;
  return agoDuration(ms / 1000, locale);
}
