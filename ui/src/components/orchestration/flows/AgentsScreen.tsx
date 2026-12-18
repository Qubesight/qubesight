// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Flows -> Agents: the real agents (/api/v1/agents). Each card: task, data it reads, model, what it produces, and the automation that uses it.
// "New agent" creates one through POST /api/v1/agents with the same fields the old wizard asked for.

import React, { useEffect, useState } from 'react';
import { Bot, PenLine, Plus } from 'lucide-react';
import { useI18n } from '@/i18n';
import StatusBadge from '@/components/ui/StatusBadge';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import { Btn, Select, apiCallRaw } from '@/components/assurance/shared';
import { AGENTS_URL, announceOrchChanged, locError, type AgentsResp } from '@/components/agents/types';
import type { ProviderOpt } from '@/components/agents/agentFlow';
import { AgentFields, ResultTools, ScheduleEditor, toolText, type AgentMeta } from './AgentEditors';
import { actionOf, ALERT_RULE_TOOLS, type AgentEdit, type AgentTriggerSpec, type FlowSpec } from './catalog';
import AiDraftDialog from './AiDraftDialog';
import { LOCAL_MODEL_ID, flowSpecId, pickLoc } from './flowsEngine';

const IN = 'h-8 w-full rounded-md border border-border-strong bg-background px-2 text-sm text-foreground placeholder:text-muted focus:border-primary focus:outline-none';

function Sect({ title, children }: { title: string; children: React.ReactNode }) {
  return (
    <section>
      <h4 className="mb-1 text-xs font-medium uppercase tracking-wide text-muted">{title}</h4>
      <div className="text-sm text-foreground">{children}</div>
    </section>
  );
}

/** writes: the write tools the agent may propose with = what its card shows under "Produces" (besides the note, which every agent writes). */
interface NewForm { name: string; ag: AgentEdit; trig: AgentTriggerSpec; writes: string[] }
const blank = (ceil?: AgentEdit['limits']): NewForm => ({
  name: '',
  ag: { goal: '', reads: [], readRole: 'auditor', modelProviderId: 0, limits: { runs_per_hour: 6, steps_per_run: Math.min(ceil?.steps_per_run ?? 12, 12), tool_calls_per_run: Math.min(ceil?.tool_calls_per_run ?? 12, 12), daily_token_budget: Math.min(ceil?.daily_token_budget ?? 200000, 200000) } },
  trig: { type: 'manual' },
  writes: [],
});

interface AgentDraftOut { name: string; name_en?: string; goal: string; goal_en?: string; tools: string[]; read_role: string; suggested_outputs?: { name: string }[] }

/** A new-agent form to open prefilled (copy of an automation); nonce changes with every request. Nothing is saved until the form's own Create. */
export interface AgentPrefill { nonce: number; name: string; name_en?: string; goal: string; goal_en?: string; reads: string[]; writes: string[]; readRole?: string; trig: AgentTriggerSpec }

export default function AgentsScreen({ meta, flows, canAdmin, providers, onOpen, onChanged, prefill }: {
  meta: AgentsResp | null; flows: FlowSpec[]; canAdmin: boolean; providers: ProviderOpt[]; onOpen: (flowId: string) => void; onChanged: () => void; prefill?: AgentPrefill | null;
}) {
  const { t, locale } = useI18n();
  const [creating, setCreating] = useState(false);
  const [form, setForm] = useState<NewForm>(() => blank());
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  const [aiOpen, setAiOpen] = useState(false);
  const [aiDraft, setAiDraft] = useState(false);
  const prefillNonce = prefill?.nonce ?? 0;
  useEffect(() => {
    if (!prefill || !canAdmin) return;
    const b = blank(meta?.limits?.ceilings);
    setForm({ ...b, name: locale === 'en' && prefill.name_en ? prefill.name_en : prefill.name, writes: prefill.writes, trig: prefill.trig,
      ag: { ...b.ag, goal: prefill.goal, goal_en: prefill.goal_en, name_en: prefill.name_en, reads: prefill.reads, readRole: prefill.readRole || b.ag.readRole } });
    setAiDraft(false);
    setCreating(true);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [prefillNonce]);
  const allAgents = flows.filter((f) => f.src?.kind === 'agent');
  // On/off/all filter, only while some agent is disabled (the counts count exactly the cards shown).
  const [show, setShow] = useState<'all' | 'on' | 'off'>('all');
  const nOff = allAgents.filter((f) => !f.enabled).length;
  const eff = nOff === 0 ? 'all' : show;
  const agents = allAgents.filter((f) => eff === 'all' || (eff === 'on' ? f.enabled : !f.enabled));
  const am: AgentMeta = { tools: meta?.tools ?? [], readRoles: meta?.read_roles ?? ['auditor'], ceilings: meta?.limits?.ceilings, providers };
  const tools = meta?.tools ?? [];
  const label = (n: string) => toolText(t, tools.find((x) => x.name === n) ?? { name: n });

  const create = async () => {
    setBusy(true);
    setErr('');
    const trigger = form.trig.type === 'schedule'
      ? { type: 'schedule', kind: form.trig.kind ?? 'daily', weekdays: form.trig.kind === 'weekly' ? form.trig.weekdays ?? [] : undefined, month_day: form.trig.kind === 'monthly' ? form.trig.month_day : undefined, hour: form.trig.hour ?? 7, minute: form.trig.minute ?? 0 }
      : form.trig.type === 'alert_opened' ? { type: 'alert_opened', kinds: [], min_severity: 'medium' } : { type: 'manual' };
    const r = await apiCallRaw('POST', '/api/v1/agents', { name: form.name.trim(), goal: form.ag.goal.trim(), trigger, tools: Array.from(new Set([...form.ag.reads, ...form.writes])), limits: form.ag.limits, read_role: form.ag.readRole, model_provider_id: form.ag.modelProviderId, enabled: false });
    setBusy(false);
    if (!r.ok) return setErr(locError(r.json, locale, r.status));
    setCreating(false);
    setAiDraft(false);
    setForm(blank(meta?.limits?.ceilings));
    announceOrchChanged();
    onChanged();
  };
  const valid = form.name.trim() !== '' && form.ag.goal.trim() !== '' && (form.ag.reads.length > 0 || form.ag.modelProviderId === LOCAL_MODEL_ID);
  // Why Create is off, in words (never a silent disabled button).
  const why = [form.name.trim() === '' ? t('flows.agents.why.name') : '', form.ag.goal.trim() === '' ? t('flows.agents.why.goal') : '', form.ag.reads.length === 0 && form.ag.modelProviderId !== LOCAL_MODEL_ID ? t('flows.agents.why.read') : ''].filter(Boolean);

  return (
    <div className="min-h-0 flex-1 space-y-3 overflow-auto" data-testid="agents-screen">
      <div className="flex items-center gap-3">
        <p className="text-sm text-muted">{t('flows.agents.intro')}</p>
        {canAdmin && !creating && <Btn variant="secondary" size="sm" onClick={() => setAiOpen(true)} testId="agent-ai"><PenLine className="h-3.5 w-3.5" aria-hidden="true" />{t('fx.ai.button')}</Btn>}
        {canAdmin && !creating && <Btn variant="primary" size="sm" onClick={() => { setForm(blank(meta?.limits?.ceilings)); setAiDraft(false); setCreating(true); }} testId="agent-new"><Plus className="h-3.5 w-3.5" aria-hidden="true" />{t('flows.agents.new')}</Btn>}
      </div>
      {nOff > 0 && (
        <SegmentedFilter label={t('flows.tabAgents')} testId="agents-show" value={eff} onChange={(v) => setShow(v as 'all' | 'on' | 'off')}
          options={[{ id: 'all', label: t('orch.show.all'), count: allAgents.length, testId: 'agents-show-all' }, { id: 'on', label: t('orch.show.on'), count: allAgents.length - nOff, testId: 'agents-show-on' }, { id: 'off', label: t('orch.show.off'), count: nOff, testId: 'agents-show-off' }]} />
      )}
      {creating && (
        <section className="max-w-2xl space-y-3 rounded-md border border-primary bg-surface p-3" data-testid="agent-new-form">
          {aiDraft && <p role="status" className="rounded-md border border-primary bg-primary/10 p-2 text-xs font-medium text-foreground" data-testid="agent-ai-bar">{t('fx.ai.bar')}</p>}
          <label className="block space-y-0.5"><span className="text-xs text-muted">{t('flows.agents.name')}</span>
            <input className={IN} value={form.name} onChange={(e) => setForm({ ...form, name: e.target.value })} data-testid="agent-new-name" /></label>
          <AgentFields ag={form.ag} set={(p) => setForm({ ...form, ag: { ...form.ag, ...p } })} meta={am} canModel={canAdmin} />
          <div className="space-y-1.5">
            <span className="text-xs text-muted">{t('flows.agents.trigger')}</span>
            <Select ariaLabel={t('flows.agents.trigger')} testId="agent-new-trigger" value={form.trig.type} onChange={(v) => setForm({ ...form, trig: { ...form.trig, type: v as AgentTriggerSpec['type'] } })}
              options={[{ value: 'manual', label: t('flows.trig.manual.label') }, { value: 'schedule', label: t('flows.trig.schedule.label') }, { value: 'alert_opened', label: t('flows.trig.alert.label') }]} />
            {form.trig.type === 'schedule' && <ScheduleEditor trig={form.trig} set={(p) => setForm({ ...form, trig: { ...form.trig, ...p } })} />}
          </div>
          <div className="space-y-1" data-testid="agent-new-produces">
            <span className="text-xs text-muted">{t('flows.agents.produces')}</span>
            <ResultTools chosen={form.writes} keep={[]} tools={tools} trigger={form.trig.type === 'alert_opened' ? 'alert' : ''}
              onToggle={(name) => setForm({ ...form, writes: form.writes.includes(name) ? form.writes.filter((x) => x !== name) : [...form.writes, name] })} />
          </div>
          {err && <p role="alert" className="text-xs text-danger">{err}</p>}
          {!valid && <p role="status" className="w-full text-xs text-danger" data-keep-visible data-testid="agent-new-why">{t('flows.agents.whyOff', { list: why.join(', ') })}</p>}
          <div className="flex gap-2">
            <Btn variant="primary" size="sm" disabled={!valid} loading={busy} onClick={() => void create()} testId="agent-new-save">{t('flows.agents.create')}</Btn>
            <Btn variant="secondary" size="sm" onClick={() => setCreating(false)}>{t('orch.agents.wiz.cancel')}</Btn>
          </div>
          <p className="text-xs text-muted">{t('flows.agents.createNote')}</p>
        </section>
      )}
      {aiOpen && (
        <AiDraftDialog<AgentDraftOut> kind="agent" examples={[t('fx.ai.ex.agent1'), t('fx.ai.ex.agent2'), t('fx.ai.ex.agent3')]} onClose={() => setAiOpen(false)}
          onDraft={(d) => {
            const f = blank(meta?.limits?.ceilings);
            const isWrite = (n: string) => tools.some((x) => x.name === n && x.write && !ALERT_RULE_TOOLS.includes(x.name));
            setForm({ ...f, name: locale === 'en' && d.name_en ? d.name_en : d.name, writes: (d.tools ?? []).filter(isWrite), ag: { ...f.ag, goal: d.goal, goal_en: d.goal_en, name_en: d.name_en, reads: (d.tools ?? []).filter((n) => !isWrite(n)), readRole: d.read_role || f.ag.readRole } });
            setAiOpen(false); setAiDraft(true); setCreating(true);
          }} />
      )}
      {allAgents.length === 0 && !creating && <p className="text-sm text-muted">{t('flows.agents.none')}</p>}
      <div className="grid gap-3 md:grid-cols-2 xl:grid-cols-3">
        {agents.map((f) => {
          const ag = f.ag!;
          const writes = f.results.filter((r) => r.action && r.action !== 'agent_note').map((r) => t(actionOf(r.action).label));
          return (
            <article key={f.id} className="flex flex-col gap-2 rounded-md border border-border bg-surface p-3" data-testid="agent-card">
              <header className="flex items-center gap-2">
                <Bot className="h-4 w-4 text-muted" aria-hidden="true" />
                <h3 className="min-w-0 flex-1 truncate text-sm font-medium text-foreground" title={f.name}>{f.name}</h3>
                {!f.enabled && <StatusBadge tone="neutral" dot={false} label={t('flows.off')} />}
                {f.failing && <StatusBadge tone="danger" label={t('flows.failing')} />}
              </header>
              <Sect title={t('flows.agents.task')}><p className="line-clamp-3 text-xs text-muted" title={locale === 'en' && ag.goal_en ? ag.goal_en : ag.goal}>{locale === 'en' && ag.goal_en ? ag.goal_en : ag.goal}</p></Sect>
              <Sect title={t('flows.agents.reads')}><p className="text-xs text-muted">{ag.reads.length ? ag.reads.map(label).join(', ') : '—'}</p></Sect>
              <Sect title={t('flows.agents.model')}><p className="text-xs text-muted">{(meta?.agents.find((a) => `a:${a.id}` === f.id)?.model_label) || t('flows.agents.modelDefault')}</p></Sect>
              <Sect title={t('flows.agents.produces')}><p className="text-xs text-muted">{[t('flows.agents.note'), ...writes].join(', ')}</p><p className="mt-0.5 text-xs text-muted" data-testid="agent-outputs-note">{t('fx.agent.outputsNote')}</p></Sect>
              <Sect title={t('flows.agents.usedIn')}>
                <div className="flex flex-wrap gap-x-3 gap-y-0.5">
                  <button type="button" onClick={() => onOpen(f.id)} className="text-xs font-medium text-primary hover:underline" data-testid="agent-open-flow">{f.name}</button>
                  {(meta?.agents.find((a) => `a:${a.id}` === f.id)?.used_in_flows ?? []).map((x) => (
                    <button key={x.id} type="button" onClick={() => onOpen(flowSpecId(x.id))} className="text-xs font-medium text-primary hover:underline" data-testid="agent-open-engine-flow">{pickLoc(locale === 'en' ? 'en' : 'tr', x.name, x.name_en)}</button>
                  ))}
                </div>
              </Sect>
            </article>
          );
        })}
      </div>
    </div>
  );
}
