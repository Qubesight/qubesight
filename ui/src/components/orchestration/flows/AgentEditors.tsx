// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Flows settings: editors for the agent-backed parts of a flow (schedule trigger, goal, read data, read role, model, limits, result tools).
// They write the same fields the agent wizard and the old agent card wrote (POST/PUT /api/v1/agents).

import React, { useMemo, useState } from 'react';
import { useI18n } from '@/i18n';
import { Select } from '@/components/assurance/shared';
import { toolUsableWith, type AgentTool } from '@/components/agents/types';
import { isLocalProvider, providerText, type ProviderOpt } from '@/components/agents/agentFlow';
import InfoHint from '@/components/ui/InfoHint';
import { LOCAL_MODEL_ID, agentModelOptions, withAgentModel } from './flowsEngine';
import LocalModelHint, { LocalModelWarn, LocalToolsBlocked } from './LocalModelHint';
import { useLocalModel } from '@/lib/useLocalModel';
import { ALERT_RULE_TOOLS, WEEKDAYS, actionOf, toolName, type AgentEdit, type AgentTriggerSpec, type AgentLimitsSpec, type T } from './catalog';

const IN = 'h-8 w-full rounded-md border border-border-strong bg-background px-2 text-sm text-foreground placeholder:text-muted focus:border-primary focus:outline-none';
const L = ({ label, children }: { label: string; children: React.ReactNode }) => <label className="block space-y-0.5"><span className="text-xs text-muted">{label}</span>{children}</label>;

export function ScheduleEditor({ trig, set }: { trig: AgentTriggerSpec; set: (p: Partial<AgentTriggerSpec>) => void }) {
  const { t } = useI18n();
  const kind = trig.kind ?? 'daily';
  return (
    <div className="space-y-1.5" data-testid="agent-schedule">
      <L label={t('flows.ag.freq')}>
        <Select ariaLabel={t('flows.ag.freqAria')} testId="agent-sched-kind" value={kind} onChange={(v) => set({ kind: v as AgentTriggerSpec['kind'], weekdays: v === 'weekly' ? trig.weekdays?.length ? trig.weekdays : [1] : undefined, month_day: v === 'monthly' ? trig.month_day ?? 1 : undefined })}
          options={[{ value: 'daily', label: t('flows.ag.daily') }, { value: 'weekly', label: t('flows.ag.weekly') }, { value: 'monthly', label: t('flows.ag.monthly') }]} />
      </L>
      {kind === 'weekly' && (
        <div className="flex flex-wrap gap-x-3 gap-y-1" data-testid="agent-sched-days">
          {WEEKDAYS.map((d) => (
            <label key={d.id} className="flex cursor-pointer items-center gap-1 text-xs text-foreground">
              <input type="checkbox" checked={(trig.weekdays ?? []).includes(d.id)} onChange={() => set({ weekdays: (trig.weekdays ?? []).includes(d.id) ? (trig.weekdays ?? []).filter((x) => x !== d.id) : [...(trig.weekdays ?? []), d.id] })} />{t(d.label)}
            </label>
          ))}
        </div>
      )}
      {kind === 'monthly' && (
        <L label={t('flows.ag.monthDay')}><input type="number" min={0} max={31} className={IN} value={trig.month_day ?? 1} onChange={(e) => set({ month_day: Number(e.target.value) })} data-testid="agent-sched-monthday" /></L>
      )}
      <div className="grid grid-cols-2 gap-2">
        <L label={t('flows.ag.hour')}><input type="number" min={0} max={23} className={IN} value={trig.hour ?? 7} onChange={(e) => set({ hour: Number(e.target.value) })} data-testid="agent-sched-hour" /></L>
        <L label={t('flows.ag.minute')}><input type="number" min={0} max={59} className={IN} value={trig.minute ?? 0} onChange={(e) => set({ minute: Number(e.target.value) })} data-testid="agent-sched-minute" /></L>
      </div>
    </div>
  );
}

const LIMIT_LABELS: [keyof AgentLimitsSpec, string][] = [
  ['runs_per_hour', 'flows.ag.limRuns'], ['steps_per_run', 'flows.ag.limSteps'],
  ['tool_calls_per_run', 'flows.ag.limCalls'], ['daily_token_budget', 'flows.ag.limTokens'],
];

/** The product's own tool wording first, the server's title when the dictionary does not know the tool. */
export const toolText = (t: T, x: { name: string; title?: string }) => { const v = toolName(t, x.name); return v !== x.name ? v : x.title || x.name; };

export interface AgentMeta { tools: AgentTool[]; readRoles: string[]; ceilings?: AgentLimitsSpec; providers: ProviderOpt[] }

/** Step 2 of an agent-backed flow: the agent's task, what it reads, which identity reads it, which model, and its limits. */
export function AgentFields({ ag, set, meta, canModel }: { ag: AgentEdit; set: (p: Partial<AgentEdit>) => void; meta: AgentMeta; canModel: boolean }) {
  const { t } = useI18n();
  const [q, setQ] = useState('');
  const isLocal = ag.modelProviderId === LOCAL_MODEL_ID;
  const localModel = useLocalModel();
  const chosenProv = ag.modelProviderId ? meta.providers.find((p) => p.id === ag.modelProviderId) : undefined;
  const byName = useMemo(() => new Map(meta.tools.map((x) => [x.name, x])), [meta.tools]);
  const reads = useMemo(() => meta.tools.filter((x) => !x.write && toolUsableWith(x, ag.readRole)), [meta.tools, ag.readRole]);
  const shown = reads.filter((x) => !q.trim() || `${x.title ?? ''} ${x.name} ${x.description}`.toLowerCase().includes(q.trim().toLowerCase()));
  return (
    <div className="space-y-2" data-testid="agent-fields">
      <L label={t('flows.ag.task')}><textarea className="min-h-[72px] w-full rounded-md border border-border-strong bg-background p-2 text-xs text-foreground" value={ag.goal} onChange={(e) => set({ goal: e.target.value })} data-testid="agent-goal" /></L>
      <div>
        <span className="text-xs font-medium text-foreground">{t('flows.ag.readsQ')}</span>
        <p className="text-xs text-muted">{t('flows.ag.readsHelp')}</p>
        <input className={`${IN} mt-1`} value={q} onChange={(e) => setQ(e.target.value)} placeholder={t('flows.ag.search')} aria-label={t('flows.ag.searchAria')} data-testid="agent-reads-search" />
        <div className="mt-1 max-h-36 divide-y divide-border overflow-auto rounded-md border border-border" data-testid="agent-reads">
          {shown.map((x) => (
            <label key={x.name} title={`${x.name}: ${x.description}`} className="flex cursor-pointer items-center gap-1.5 px-2 py-1 text-xs hover:bg-surface-2">
              <input type="checkbox" checked={ag.reads.includes(x.name)} disabled={isLocal && !!localModel.toolsBlocked && !ag.reads.includes(x.name)} onChange={() => set({ reads: ag.reads.includes(x.name) ? ag.reads.filter((n) => n !== x.name) : [...ag.reads, x.name] })} data-testid={`agent-read-${x.name}`} />
              <span>{toolText(t, x)}</span>
            </label>
          ))}
          {shown.length === 0 && <p className="px-2 py-1 text-xs text-muted">{t('flows.ag.noMatch')}</p>}
        </div>
        {ag.reads.filter((n) => !byName.has(n)).length > 0 && <p className="mt-1 text-xs text-muted">{t('flows.ag.kept')} {ag.reads.filter((n) => !byName.has(n)).join(', ')}</p>}
      </div>
      <L label={t('flows.ag.readRoleQ')}>
        <Select ariaLabel={t('flows.ag.readRole')} testId="agent-read-role" value={ag.readRole} onChange={(v) => set({ readRole: v, reads: ag.reads.filter((n) => toolUsableWith(byName.get(n), v)) })} options={meta.readRoles.map((r) => ({ value: r, label: r }))} />
      </L>
      <div className="space-y-0.5" data-testid="agent-model-row">
        <span className="flex items-center gap-1 text-xs text-muted">{t('orch.agents.model.label')}<InfoHint text={isLocal ? t('orch.agents.model.builtinHint') : chosenProv && isLocalProvider(chosenProv) ? t('orch.agents.model.localHint') : t('orch.agents.model.info')} testId="agent-model-hint" /></span>
        <Select ariaLabel={t('orch.agents.model.label')} testId="agent-model" disabled={!canModel} value={String(ag.modelProviderId)} onChange={(v) => set(withAgentModel(ag, Number(v)))}
          options={agentModelOptions(t, meta.providers, localModel, ag.reads.length > 0)} />
        <LocalModelHint local={localModel} testId="agent-model-none" />
        {isLocal && <LocalModelWarn local={localModel} testId="agent-model-warn" />}
        {isLocal && ag.reads.length > 0 && <LocalToolsBlocked local={localModel} testId="agent-model-blocked" />}
        {ag.modelMissing && <span className="block text-xs text-warning" role="status" data-testid="agent-model-missing">{t('orch.agents.model.missing')}</span>}
      </div>
      <div className="grid grid-cols-2 gap-2" data-testid="agent-limits">
        {LIMIT_LABELS.map(([k, label]) => (
          <L key={k} label={meta.ceilings ? t('flows.ag.upTo', { label: t(label), max: meta.ceilings[k] }) : t(label)}>
            <input type="number" min={0} max={meta.ceilings?.[k]} className={IN} value={ag.limits[k]} onChange={(e) => set({ limits: { ...ag.limits, [k]: Number(e.target.value) } })} data-testid={`agent-limit-${k}`} />
          </L>
        ))}
      </div>
    </div>
  );
}

/** Step 3 of an agent-backed flow: which write tools the agent may propose with; alarm-rule tools it already has are shown read-only and kept. */
export function ResultTools({ chosen, keep, tools, onToggle, trigger, disabled }: { chosen: string[]; keep: string[]; tools: AgentTool[]; onToggle: (name: string) => void; trigger: string; disabled?: boolean }) {
  const { t } = useI18n();
  const write = tools.filter((x) => x.write && !ALERT_RULE_TOOLS.includes(x.name));
  return (
    <div className="space-y-1.5" data-testid="agent-results">
      <p className="text-xs text-muted">{t('flows.ag.resultsHelp')}</p>
      <p className="flex items-center gap-1.5 text-xs text-foreground"><input type="checkbox" checked disabled aria-label={t('flows.act.agent_note.node')} />{trigger === 'alert' ? t('flows.ag.alertNote') : t('flows.ag.runNote')}</p>
      {write.map((x) => (
        <label key={x.name} title={x.description} className="flex cursor-pointer items-center gap-1.5 text-xs text-foreground">
          <input type="checkbox" disabled={disabled} checked={chosen.includes(x.name)} onChange={() => onToggle(x.name)} data-testid={`agent-write-${x.name}`} />{x.title || t(actionOf(x.name).label)}
        </label>
      ))}
      {keep.map((n) => (
        <p key={n} className="flex items-center gap-1.5 text-xs text-muted" data-testid={`agent-keep-${n}`}><input type="checkbox" checked disabled aria-label={n} />{t(n === 'create_alert_rule' ? 'flows.ag.keepCreate' : 'flows.ag.keepUpdate')}: {t('flows.ag.keepNote')}</p>
      ))}
    </div>
  );
}
