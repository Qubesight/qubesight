// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Agents: pure helpers behind the flow strip (when it runs / what it reads / what it produces / who applies it), the plain-language mode
// sentences, the automatic-mode intersection and the provider tags. No React; i18n keys are resolved by the caller through `t`.

import type { AgentRun, AgentTool, AgentTrigger, AgentView } from './types';

type T = (k: string, p?: Record<string, string | number>) => string;

/** Read tools with a human name in the dictionary (orch.agents.tool.name.<id>); any other tool is shown by its id. */
const NAMED_TOOLS = new Set([
  'list_alerts',
  'investigate_activity',
  'security_events',
  'threat_signals',
  'ask_activity',
  'sensitive_data',
  'open_person_tickets',
  'propose_masking_rules',
  'create_saved_report',
]);

export function toolLabel(t: T, id: string): string {
  return NAMED_TOOLS.has(id) ? t(`orch.agents.tool.name.${id}`) : id;
}

/** Tools the agent has that may run without a person in automatic mode (agent tools intersected with the server's allow-list). */
export function automaticTools(agentTools: string[], allowList: string[] | undefined): string[] {
  const allow = new Set(allowList ?? []);
  return agentTools.filter((x) => allow.has(x));
}

/** Names of the tools that read (not write) according to the server's tool catalogue. Unknown tools count as read tools. */
export function splitTools(agentTools: string[], catalogue: AgentTool[]): { read: string[]; write: string[] } {
  const by = new Map(catalogue.map((x) => [x.name, x]));
  const read: string[] = [];
  const write: string[] = [];
  for (const n of agentTools) (by.get(n)?.write ? write : read).push(n);
  return { read, write };
}

const BUILTIN_OUTPUTS: Record<string, string[]> = {
  alert_triage: ['orch.agents.flow.out.alert_triage.note', 'orch.agents.flow.out.alert_triage.ticket'],
  masking_advisor: ['orch.agents.flow.out.masking_advisor.rules'],
};

/** What the agent produces, as plain sentences. Built-ins have hand-written sentences; custom agents get the run note plus one line per write tool. */
export function agentOutputs(t: T, a: AgentView, write: string[]): string[] {
  const own = a.builtin ? BUILTIN_OUTPUTS[a.key] : undefined;
  if (own) return own.map((k) => t(k));
  return [t('orch.agents.flow.out.note'), ...write.map((w) => t('orch.agents.flow.out.write', { what: toolLabel(t, w) }))];
}

/** The one concrete sentence under a mode choice, written for this agent's tools. */
export function modeSentence(t: T, mode: 'preview' | 'approval' | 'automatic', autoTools: string[]): string {
  if (mode === 'preview') return t('orch.agents.mode.sentence.preview');
  if (mode === 'approval') return t('orch.agents.mode.sentence.approval');
  if (autoTools.length === 0) return t('orch.agents.mode.sentence.autoNone');
  if (autoTools.includes('open_person_tickets')) return t('orch.agents.mode.sentence.autoTickets');
  return t('orch.agents.mode.sentence.autoGeneric', { what: autoTools.map((x) => toolLabel(t, x)).join(', ') });
}

/** One-line outcome of a finished preview run: what the agent would have done. Null when the run is not known. */
export function previewOutcome(t: T, run: Pick<AgentRun, 'proposals'> | undefined, autoTools: string[]): string | null {
  if (!run) return null;
  const n = run.proposals ?? 0;
  if (autoTools.includes('open_person_tickets')) return n > 0 ? t('orch.agents.confirm.outcome.tickets', { n }) : t('orch.agents.confirm.outcome.noTickets');
  return n > 0 ? t('orch.agents.confirm.outcome.proposals', { n }) : t('orch.agents.confirm.outcome.noProposals');
}

/** Provider fields the model choice needs (GET /api/v1/analysis/assistant/providers; no secret is ever in it). */
export interface ProviderOpt {
  id: number;
  name: string;
  kind: string;
  base_url: string;
  model: string;
  active: boolean;
}

export function providerText(p: Pick<ProviderOpt, 'name' | 'model'>): string {
  return p.model ? `${p.name} · ${p.model}` : p.name;
}

/** Private or loopback host: localhost, 127.x, ::1, 10.x, 192.168.x, 172.16-31.x, *.local, *.internal, or a single-label name. */
export function isPrivateHost(baseURL: string): boolean {
  let host = '';
  try {
    host = new URL(baseURL.includes('://') ? baseURL : `http://${baseURL}`).hostname.toLowerCase();
  } catch {
    return false;
  }
  host = host.replace(/^\[|\]$/g, '');
  if (host === 'localhost' || host === '::1' || host.endsWith('.localhost') || host.endsWith('.local') || host.endsWith('.internal')) return true;
  const m = host.match(/^(\d+)\.(\d+)\.\d+\.\d+$/);
  if (m) {
    const a = Number(m[1]);
    const b = Number(m[2]);
    return a === 10 || a === 127 || (a === 192 && b === 168) || (a === 172 && b >= 16 && b <= 31);
  }
  return !host.includes('.') && !host.includes(':');
}

/** A model that runs on the customer's own network: Ollama or an OpenAI-compatible server at a private address. Everything else is cloud. */
export function isLocalProvider(p: Pick<ProviderOpt, 'kind' | 'base_url'>): boolean {
  return (p.kind === 'ollama' || p.kind === 'openai_compatible') && isPrivateHost(p.base_url);
}

const pad2 = (n?: number) => String(n ?? 0).padStart(2, '0');

/** "When it runs" as one plain sentence: "When a new alert of medium severity or higher is opened", "Every week on Mon 07:00". */
export function triggerSentence(t: T, tr: AgentTrigger): string {
  if (tr.type === 'alert_opened') {
    const sev = t(`assurance.severity.${tr.min_severity || 'medium'}`).toLowerCase();
    const kinds = tr.kinds && tr.kinds.length ? t('orch.agents.flow.trig.alertKinds', { n: tr.kinds.length }) : '';
    return t('orch.agents.flow.trig.alert', { sev }) + kinds;
  }
  if (tr.type === 'schedule') {
    const at = `${pad2(tr.hour)}:${pad2(tr.minute)}`;
    if (tr.kind === 'weekly') return t('orch.agents.flow.trig.weekly', { days: (tr.weekdays ?? []).map((d) => t(`orch.agents.day.d${d}`)).join(', '), at });
    if (tr.kind === 'monthly') return t('orch.agents.flow.trig.monthly', { day: tr.month_day ? t('orch.agents.flow.trig.day', { n: tr.month_day }) : t('orch.agents.flow.trig.lastDay'), at });
    return t('orch.agents.flow.trig.daily', { at });
  }
  return t('orch.agents.flow.trig.manual');
}
