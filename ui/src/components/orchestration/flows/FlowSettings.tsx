// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// The right-side settings panel of an automation: the guided builder, vertical and in execution order
// (1 when -> 2 who processes -> 3 what happens -> 4 who applies). One section open at a time; a canvas node opens its section and a section
// highlights its node. Rule-backed flows show the engine's condition rows in their fixed real order; agent-backed flows show the agent's fields.
// Everything here edits the flow model; FlowsScreen writes it through the existing endpoints. A viewer without edit rights sees the same
// panel read-only (the whole body sits in a disabled fieldset).

import React, { useEffect, useRef } from 'react';
import { useI18n } from '@/i18n';
import Link from 'next/link';
import { Check, ChevronDown, Play, X } from 'lucide-react';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import Switch from '@/components/ui/Switch';
import { Btn, Select } from '@/components/assurance/shared';
import type { AgentTool } from '@/components/agents/types';
import { toolUsableWith, triggerSummary } from '@/components/agents/types';
import StatusBadge from '@/components/ui/StatusBadge';
import { fmtNum } from '@/lib/format';
import { fmtTime } from '@/components/assurance/shared';
import { AlertTrigger, ChangesRule, LimitsRule, SensitiveTrigger, SkipRule, TicketResult, TimeRule } from './CfgEditors';
import { AgentFields, ResultTools, ScheduleEditor, type AgentMeta } from './AgentEditors';
import { LOCAL_MODEL_ID } from './flowsEngine';
import { modeText, stepComplete } from './flowModel';
import { summarize } from './flowSummary';
import {
  DEFAULT_CFG, RULES, TICKET_CHAIN, TRIGGERS, actionOf,
  type AgentDef, type AgentLimitsSpec, type Choice, type FlowSpec, type Mode, type TriggerKey,
} from './catalog';

export type SectionId = 't' | 'steps' | 'results' | 'modes';
const ORDER: SectionId[] = ['t', 'steps', 'results', 'modes'];
const TITLES: Record<SectionId, string> = { t: 'flows.set.title.t', steps: 'flows.set.title.steps', results: 'flows.set.title.results', modes: 'flows.set.title.modes' };

const MODE_SENTENCE: Record<Mode, string> = { preview: 'flows.set.sentence.preview', approval: 'flows.set.sentence.approval', automatic: 'flows.set.sentence.automatic' };
const MODES: Mode[] = ['preview', 'approval', 'automatic'];

/** Which sections are complete (each needs the previous one). */
export function progress(f: FlowSpec) {
  const s1 = !!f.trigger && (f.trigger.key !== 'alert' || !f.draft || !!f.backing);
  const agent = f.backing === 'agent' || f.src?.kind === 'agent';
  const s2 = s1 && (agent ? !!f.ag && f.ag.goal.trim() !== '' && (f.ag.reads.length > 0 || f.ag.modelProviderId === LOCAL_MODEL_ID) && (f.trigger?.key !== 'schedule' || f.agentTrigger?.kind !== 'weekly' || (f.agentTrigger?.weekdays ?? []).length > 0) : f.chain.length > 0 && f.chain.every(stepComplete));
  const s3 = s2 && (agent || f.results.some((r) => r.action));
  const s4 = s3 && f.results.filter((r) => r.action).every((r) => !!r.mode);
  return { s1, s2, s3, s4 };
}

export interface FlowMeta {
  tools: AgentTool[]; agentMeta: AgentMeta; groups: { id: number; label: string }[]; alertKinds: Choice[];
  /** rules: units of the numbers shown above the panel */
  notices: { noMail: boolean; noChanges: boolean; needsMapping: number };
  automaticAllow: string[];
  /** agents can run (a model is configured and the licence allows it) */
  available: boolean;
  /** ceilings of the agent limits (technical details) */
  ceilings?: AgentLimitsSpec;
  /** alert-intent rules: questions the whole installation sends per day (server default 200) */
  intentDayCap?: number;
}

export interface SettingsProps {
  /** The saved automation has unsaved edits (Save stays disabled until then). */
  dirty?: boolean;
  flow: FlowSpec;
  agents: AgentDef[];
  meta: FlowMeta;
  canEdit: boolean;
  canAct: boolean;
  onChange: (fn: (f: FlowSpec) => FlowSpec) => void;
  /** The open section; '' = all collapsed. */
  section: SectionId | '';
  /** The header of the open section was clicked: collapse it. */
  onCollapse?: () => void;
  focus: string;
  /** User opened a section or clicked a row: the canvas highlights the matching node. */
  onFocus: (section: SectionId, row?: string) => void;
  msg: string;
  busy: boolean;
  /** Real result of "Dene" (dry run counts) shown above the footer. */
  tryResult?: React.ReactNode;
  onTry: () => void;
  /** Agents: run it now (a real run, not a preview). */
  onRun?: () => void;
  onSave: () => void;
  onCancel: () => void;
  onClose: () => void;
  onEnabled: (b: boolean) => void;
  onDelete?: () => void;
}

function Row({ label, children }: { label: string; children: React.ReactNode }) {
  return <div className="flex gap-2"><dt className="w-32 shrink-0 text-muted">{label}</dt><dd className="min-w-0 flex-1 text-foreground">{children}</dd></div>;
}

function Sect({ title, children }: { title: string; children: React.ReactNode }) {
  return (
    <section>
      <h4 className="mb-1 text-xs font-medium text-muted">{title}</h4>
      {children}
    </section>
  );
}

export default function FlowSettings(p: SettingsProps) {
  const { t } = useI18n();
  const { flow, agents, meta, canEdit, onChange, section, focus, onFocus } = p;
  const root = useRef<HTMLDivElement>(null);
  const st = progress(flow);
  const sum = summarize(flow, agents, t, (id) => meta.groups.find((g) => g.id === id)?.label);
  const c = flow.cfg ?? DEFAULT_CFG;
  const setCfg = (patch: Partial<typeof c>) => onChange((f) => ({ ...f, cfg: { ...(f.cfg ?? DEFAULT_CFG), ...patch } }));
  const tkey = flow.trigger?.key;
  const isAgent = flow.backing === 'agent' || flow.src?.kind === 'agent';
  const isRule = !isAgent && (flow.backing === 'rule' || flow.src?.kind === 'rule' || tkey === 'sensitive_dml');
  const isAdapter = flow.src?.kind === 'adapter';
  const chosen = flow.results.map((r) => r.action).filter((x): x is string => !!x && x !== 'agent_note');
  const autoOk = flow.results.some((r) => meta.automaticAllow.includes(r.action ?? ''));
  const done: Record<SectionId, boolean> = { t: st.s1, steps: st.s2, results: st.s3, modes: st.s4 };
  const unlocked: Record<SectionId, boolean> = { t: true, steps: st.s1, results: st.s2, modes: st.s3 };
  const summary: Record<SectionId, string> = { t: sum.s1, steps: sum.s2, results: sum.s3, modes: sum.s4 };
  const setMode = (m: Mode) => onChange((f) => ({ ...f, results: f.results.map((r) => ({ ...r, mode: m })) }));
  const mode = flow.results[0]?.mode;

  // A new automation walks itself: when a section is completed the next one opens (trigger types with settings wait for the "Sonraki" button).
  const prev = useRef(done);
  useEffect(() => {
    if (flow.draft) {
      if (!prev.current.steps && done.steps && section === 'steps') onFocus('results');
      if (!prev.current.results && done.results && section === 'results') onFocus('modes');
    }
    prev.current = done;
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [done.t, done.steps, done.results]);

  useEffect(() => {
    const el = (focus ? root.current?.querySelector(`[data-row="${focus}"]`) : null) ?? root.current?.querySelector(`[data-section="${section}"]`);
    if (el && 'scrollIntoView' in el) (el as HTMLElement).scrollIntoView({ block: 'nearest', behavior: 'smooth' });
  }, [section, focus]);

  const wrap = (id: SectionId, n: number, children: React.ReactNode) => {
    const open = section === id && unlocked[id];
    return (
      <div className={`rounded-md border ${open ? 'border-primary' : 'border-border'} bg-surface`} data-section={id} data-testid={`flow-sec-${id}`}>
        <button type="button" disabled={!unlocked[id]} aria-expanded={open} onClick={() => (open && p.onCollapse ? p.onCollapse() : onFocus(id))} className="flex w-full items-start gap-2 px-2.5 py-2 text-left disabled:opacity-50" data-testid={`flow-sec-head-${id}`}>
          <span className={`mt-0.5 flex h-5 w-5 shrink-0 items-center justify-center rounded-full border text-xs tabular-nums ${done[id] ? 'border-success text-success' : 'border-border text-muted'}`}>{done[id] ? <Check className="h-3 w-3" /> : n}</span>
          <span className="min-w-0 flex-1">
            <span className="block text-sm font-medium text-foreground">{n}. {t(TITLES[id])}</span>
            <span className={`block text-xs text-muted ${open ? '' : 'line-clamp-2'}`} data-testid={`flow-sec-sum-${id}`}>{unlocked[id] ? summary[id] : t('flows.set.finishFirst', { n: n - 1 })}</span>
          </span>
          <ChevronDown className={`mt-0.5 h-4 w-4 shrink-0 text-muted transition-transform ${open ? '' : '-rotate-90'}`} aria-hidden="true" />
        </button>
        {open && <div className="space-y-2 border-t border-border p-2.5">{children}{flow.draft && id !== 'modes' && done[id] && <button type="button" onClick={() => onFocus(ORDER[n])} className="text-xs font-medium text-primary hover:underline" data-testid={`flow-sec-next-${id}`}>{t('flows.set.next', { n: n + 1, title: t(TITLES[ORDER[n]]) })}</button>}</div>}
      </div>
    );
  };

  const triggerSelect = (
    <Select ariaLabel={t('flows.set.whenRun')} testId="flow-trigger" disabled={!flow.draft && !isAgent} value={tkey ?? ''}
      onChange={(v) => onChange((f) => {
        const def = TRIGGERS.find((x) => x.key === v);
        if (!def) return f;
        // A new automation: the trigger decides the engine (activity -> rule; schedule/manual -> agent; alert asks).
        const backing = def.key === 'sensitive_dml' ? 'rule' : def.key === 'alert' ? undefined : 'agent';
        return {
          ...f, backing, trigger: { key: def.key, opts: {} },
          chain: backing === 'rule' ? [{ id: 'skip', type: 'rule', rule: 'skip' }, { id: 'time', type: 'rule', rule: 'time' }, { id: 'changes', type: 'rule', rule: 'changes' }, { id: 'limits', type: 'rule', rule: 'limits' }] : backing === 'agent' ? [{ id: 'agent', type: 'agent', agent: 'draft' }] : [],
          results: backing === 'rule' ? [{ id: 'a', action: 'open_person_tickets', mode: 'preview' }] : backing === 'agent' ? [{ id: 'note', action: 'agent_note', mode: 'preview' }] : [],
          agentTrigger: def.key === 'schedule' ? { type: 'schedule', kind: 'daily', hour: 7, minute: 0 } : def.key === 'manual' ? { type: 'manual' } : def.key === 'alert' ? { type: 'alert_opened' } : undefined,
          cfg: { ...DEFAULT_CFG, ...(def.key === 'alert' ? { alert_kinds: [], min_severity: 'medium' as const } : {}) },
          ag: backing === 'agent' || def.key === 'alert' ? f.ag ?? { goal: '', reads: [], limits: meta.agentMeta.ceilings ? { ...meta.agentMeta.ceilings, runs_per_hour: 6, steps_per_run: 6, tool_calls_per_run: 10, daily_token_budget: 200000 } : { runs_per_hour: 6, steps_per_run: 6, tool_calls_per_run: 10, daily_token_budget: 200000 }, readRole: meta.agentMeta.readRoles[0] ?? 'auditor', modelProviderId: 0 } : f.ag,
        };
      })}
      options={[{ value: '', label: t('flows.set.whenPick') }, ...TRIGGERS.map((x) => ({ value: x.key, label: t(x.label) }))]} />
  );

  return (
    <aside className="flex h-full w-full md:w-[380px] max-w-full shrink-0 flex-col overflow-hidden rounded-md border border-border bg-surface" data-testid="flow-settings" aria-label={t('flows.set.aria')}>
      <div className="flex shrink-0 flex-wrap items-center gap-2 border-b border-border bg-surface px-3 py-2" data-testid="flow-settings-head">
        {flow.draft ? (
          <input value={flow.name} onChange={(e) => onChange((f) => ({ ...f, name: e.target.value }))} aria-label={t('flows.set.nameAria')} data-testid="flow-name" disabled={!canEdit} className="h-8 min-w-0 flex-1 rounded-md border border-border bg-surface px-2 text-sm text-foreground" />
        ) : <h3 className="min-w-0 flex-1 truncate text-sm font-medium text-foreground" title={flow.name}>{flow.name}</h3>}
        {!flow.draft && !isAdapter && <Switch checked={flow.enabled} disabled={!canEdit} onChange={p.onEnabled} label={t('flows.set.enabled')} showLabel testId="flow-enabled" />}
        {!isAdapter && <Btn variant="secondary" size="sm" disabled={!p.canAct || p.busy || !st.s2 || (isAgent && !meta.available)} onClick={p.onTry} testId="flow-try"><Play className="h-3.5 w-3.5" />{t('flows.set.try')}</Btn>}
        {isAgent && !flow.draft && p.onRun && <Btn variant="primary" size="sm" disabled={!p.canAct || p.busy || !meta.available} onClick={p.onRun} testId="flow-run-now"><Play className="h-3.5 w-3.5" />{t('orch.agents.detail.runNow')}</Btn>}
        <button type="button" onClick={p.onClose} aria-label={t('flows.set.close')} className="rounded p-1 text-muted hover:bg-surface-2" data-testid="flow-settings-close"><X className="h-4 w-4" /></button>
      </div>

      <div ref={root} className="min-h-0 flex-1 space-y-2 overflow-auto p-3" data-testid="flow-settings-body">
        {isAdapter ? (
          <div className="space-y-2 text-sm" data-testid="flow-adapter">
            <p className="text-foreground">{t('flows.set.adapterNote')}</p>
            <Link href={flow.readOnly?.link || '/settings'} className="font-medium text-primary hover:underline" data-testid="flow-adapter-link">{t('flows.set.goSettings')}</Link>
          </div>
        ) : (
          <fieldset disabled={!canEdit} className="min-w-0 space-y-2 border-0 p-0">
            {!canEdit && <p className="text-xs text-muted" data-testid="flow-readonly-note">{t('flows.set.readonly')}</p>}
            {isRule && p.flow.src?.kind === 'rule' && meta.notices.noMail && <p className="text-xs text-warning" data-testid="flow-no-mail">{t('flows.set.noMail')} <Link href="/settings?tab=notify" className="font-medium text-primary hover:underline">{t('flows.set.notifySettings')}</Link></p>}
            {isRule && tkey === 'sensitive_dml' && meta.notices.noChanges && <p className="text-xs text-warning" data-testid="flow-no-changes">{t('flows.set.noChanges')}</p>}
            {isRule && meta.notices.needsMapping > 0 && <p className="text-xs text-muted" data-testid="flow-needs-mapping">{t('flows.set.needsMapping', { n: meta.notices.needsMapping })} <Link href="/assurance/tickets?view=mapping" className="font-medium text-primary hover:underline">{t('flows.set.needsMappingLink')}</Link></p>}
            {isRule && (flow.capsWaiting ?? 0) > 0 && <p role="status" className="text-xs text-warning" data-testid="flow-caps-notice">{t('automation.notice.caps', { n: flow.capsWaiting ?? 0 })}</p>}
            {isAgent && !meta.available && <p role="status" className="text-xs text-warning" data-testid="flow-agents-unavailable">{t('flows.set.unavailable')}</p>}
            <div className="rounded-md border border-border bg-surface-2 p-2" data-testid="flow-what">
              <p className="text-xs font-medium text-muted">{t('flows.set.whatDoes')}</p>
              <p className="mt-0.5 text-sm text-foreground">{sum.full}</p>
              {((flow.failures ?? 0) > 0 || flow.ag?.builtin) && (
                <p className="mt-1 flex flex-wrap gap-1.5">
                  {flow.ag?.builtin && <StatusBadge tone="neutral" dot={false} label={t('orch.agents.builtin')} />}
                  {(flow.failures ?? 0) > 0 && <StatusBadge tone="warn" label={t('orch.agents.state.failures', { n: flow.failures ?? 0 })} />}
                </p>
              )}
              {flow.lastError && <p className="mt-1 text-xs text-danger" data-testid="flow-last-error">{isRule ? t('automation.error.line', { n: flow.failures ?? 0, err: flow.lastError }) : t('flows.set.lastError', { v: flow.lastError })}</p>}
            </div>

            {wrap('t', 1, (
              <>
                {triggerSelect}
                {tkey === 'sensitive_dml' && <SensitiveTrigger c={c} set={setCfg} groups={meta.groups} />}
                {tkey === 'alert' && <AlertTrigger c={c} set={setCfg} kindsList={meta.alertKinds} agent={isAgent || (flow.draft && !flow.backing)} />}
                {tkey === 'schedule' && <ScheduleEditor trig={flow.agentTrigger ?? { type: 'schedule' }} set={(patch) => onChange((f) => ({ ...f, agentTrigger: { ...(f.agentTrigger ?? { type: 'schedule' }), ...patch } as FlowSpec['agentTrigger'] }))} />}
                {tkey === 'manual' && <p className="text-xs text-muted">{t('flows.set.manualNote')}</p>}
                {tkey === 'alert' && <p className="text-xs text-muted" data-testid="flow-alert-rules-note">{t('flows.set.alertRulesNote')} <Link href="/assurance/alerts" className="text-primary hover:underline">{t('flows.set.alertsScreen')}</Link></p>}
              </>
            ))}

            {wrap('steps', 2, (
              <>
                {tkey === 'alert' && flow.draft && (
                  <SegmentedFilter label={t('flows.set.title.steps')} size="sm" testId="flow-backing" value={flow.backing ?? ''} onChange={(b) => onChange((f) => ({
                    ...f, backing: b as 'rule' | 'agent',
                    chain: b === 'rule' ? [{ id: 'skip', type: 'rule', rule: 'skip' }, { id: 'limits', type: 'rule', rule: 'limits' }] : [{ id: 'agent', type: 'agent', agent: 'draft' }],
                    results: b === 'rule' ? [{ id: 'a', action: 'open_person_tickets', mode: 'preview' }] : [{ id: 'note', action: 'agent_note', mode: 'preview' }],
                    cfg: b === 'rule' ? { ...DEFAULT_CFG, alert_kinds: ['object_op', 'priv_change', 'audit_disable', 'mass_read', 'off_hours', 'sensitive_read'], min_severity: 'medium' as const, max_per_run: 20, max_per_day: 100 } : f.cfg,
                    ag: b === 'agent' ? f.ag ?? { goal: '', reads: [], limits: { runs_per_hour: 6, steps_per_run: 6, tool_calls_per_run: 10, daily_token_budget: 200000 }, readRole: meta.agentMeta.readRoles[0] ?? 'auditor', modelProviderId: 0 } : f.ag,
                  }))}
                    options={[{ id: 'rule', label: t('flows.set.backRule'), testId: 'flow-backing-rule' }, { id: 'agent', label: t('flows.g.agent'), testId: 'flow-backing-agent' }]} />
                )}
                {isRule && flow.chain.map((s, i) => {
                  const rule = RULES.find((r) => r.key === s.rule);
                  return (
                    <div key={s.id} data-row={s.id} onClick={() => onFocus('steps', s.id)} className={`space-y-1.5 rounded border p-2 ${focus === s.id ? 'border-primary ring-1 ring-primary' : 'border-border'}`} data-testid="flow-chain-row">
                      <p className="text-sm font-medium text-foreground"><span className="mr-1.5 text-xs tabular-nums text-muted">2.{i + 1}</span>{rule ? t(rule.label) : ''}</p>
                      <p className="text-xs text-muted" data-testid={`flow-rule-desc-${i}`}>{rule ? t(rule.desc) : ''}</p>
                      {s.rule === 'skip' && <SkipRule c={c} set={setCfg} alert={tkey === 'alert'} />}
                      {s.rule === 'time' && <TimeRule c={c} set={setCfg} />}
                      {s.rule === 'changes' && <ChangesRule c={c} set={setCfg} />}
                      {s.rule === 'limits' && <LimitsRule c={c} set={setCfg} period={c.period} globalCap={tkey === 'alert' ? meta.intentDayCap ?? 200 : undefined} />}
                    </div>
                  );
                })}
                {isRule && <p className="text-xs text-muted" data-testid="flow-order-note">{t('flows.set.orderNote')}</p>}
                {isAgent && flow.ag && (
                  <div data-row="agent" onClick={() => onFocus('steps', 'agent')} className={`space-y-1.5 rounded border p-2 ${focus === 'agent' ? 'border-primary ring-1 ring-primary' : 'border-border'}`} data-testid="flow-chain-row">
                    <AgentFields ag={flow.ag} set={(patch) => onChange((f) => ({ ...f, ag: { ...(f.ag as NonNullable<FlowSpec['ag']>), ...patch } }))} meta={meta.agentMeta} canModel={canEdit} />
                  </div>
                )}
              </>
            ))}

            {wrap('results', 3, (
              <>
                {isRule && (
                  <div data-row="r:a" onClick={() => onFocus('results', 'r:a')} className={`space-y-1.5 rounded border p-2 ${focus === 'r:a' ? 'border-primary ring-1 ring-primary' : 'border-border'}`} data-testid="flow-result-row">
                    <p className="text-sm font-medium text-foreground"><span className="mr-1.5 text-xs tabular-nums text-muted">3.1</span>{t('flows.act.open_person_tickets.label')}</p>
                    <TicketResult c={c} set={setCfg} />
                    <dl className="space-y-1 text-xs" data-testid="flow-result-info">
                      <div><dt className="text-muted">{t('flows.set.info.changes')}</dt><dd className="text-foreground">{t(actionOf('open_person_tickets').changes)}</dd></div>
                      <div><dt className="text-muted">{t('flows.set.info.actor')}</dt><dd className="text-foreground">{t(actionOf('open_person_tickets').actor)}</dd></div>
                      <div><dt className="text-muted">{t('flows.set.info.undo')}</dt><dd className="text-foreground">{t(actionOf('open_person_tickets').undo)}</dd></div>
                      <div><dt className="text-muted">{t('flows.set.info.follow')}</dt><dd><ol className="list-decimal pl-4 text-foreground">{TICKET_CHAIN.map((x) => <li key={x}>{t(x)}</li>)}</ol></dd></div>
                    </dl>
                  </div>
                )}
                {isAgent && (
                  <ResultTools chosen={chosen} keep={flow.keepTools ?? []} tools={meta.tools} trigger={tkey ?? ''}
                    onToggle={(name) => onChange((f) => {
                      const has = f.results.some((r) => r.action === name);
                      const m = f.results[0]?.mode ?? 'preview';
                      const next = has ? f.results.filter((r) => r.action !== name) : [{ id: name, action: name, mode: m }, ...f.results];
                      return { ...f, results: next };
                    })} />
                )}
              </>
            ))}

            {wrap('modes', 4, (
              <>
                {flow.results.length > 0 && (
                  <div className="space-y-1 rounded border border-border p-2" data-testid="flow-mode-row">
                    <p className="text-xs font-medium text-foreground">{t('flows.set.whoApplies')}</p>
                    <SegmentedFilter label={t('flows.set.mode')} size="sm" testId="flow-mode-0" value={mode ?? ''} onChange={(m) => setMode(m as Mode)}
                      options={MODES.map((m) => ({ id: m, label: modeText(t, m), disabled: m === 'automatic' && (isAgent ? !autoOk : false), testId: `flow-mode-0-${m}` }))} />
                    <ul className="space-y-0.5 text-xs">
                      {MODES.map((m) => <li key={m} className={mode === m ? 'text-foreground' : 'text-muted'}><b>{modeText(t, m)}:</b> {t(MODE_SENTENCE[m])}</li>)}
                    </ul>
                    {isAgent && !autoOk && <p className="text-xs text-muted">{t('flows.set.autoOnly')}</p>}
                    {flow.draft && <p className="text-xs text-muted">{t('flows.set.draftMode')}</p>}
                  </div>
                )}
                              </>
            ))}
            {!flow.draft && flow.av && (
              <details className="rounded-md border border-border" data-testid="flow-tech">
                <summary className="cursor-pointer select-none px-2.5 py-2 text-sm font-medium text-foreground">{t('orch.agents.tech.title')}</summary>
                <div className="space-y-1.5 border-t border-border p-2.5 text-xs">
                  <Row label={t('orch.agents.col.trigger')}>{triggerSummary(t, flow.av.trigger)}</Row>
                  <Row label={t('orch.agents.detail.tools')}>
                    <span className="flex flex-wrap gap-1" data-testid="flow-tech-tools">
                      {flow.av.tools.map((n) => {
                        const x = meta.tools.find((y) => y.name === n);
                        return (
                          <span key={n} className="inline-flex items-center gap-1 rounded border border-border px-1 py-0.5">
                            <span className="font-mono">{n}</span>
                            {x?.write && <StatusBadge tone="warn" dot={false} label={t('orch.agents.detail.write')} />}
                            {x?.automatic_allowed && <StatusBadge tone="info" dot={false} label={t('orch.agents.detail.autoAllowed')} />}
                            {x && !toolUsableWith(x, flow.av!.read_role) && <StatusBadge tone="warn" label={t('orch.agents.tool.needsRole', { role: t(`assurance.role.${x.roles?.[0] ?? 'analyst'}`) })} />}
                          </span>
                        );
                      })}
                    </span>
                  </Row>
                  {(['runs_per_hour', 'steps_per_run', 'tool_calls_per_run', 'daily_token_budget'] as const).map((k) => (
                    <Row key={k} label={t(`orch.agents.limit.${k}`)}><span className="tabular-nums">{fmtNum(flow.av!.limits[k])}{meta.ceilings ? <span className="text-muted"> / {fmtNum(meta.ceilings[k])}</span> : null}</span></Row>
                  ))}
                  <Row label={t('orch.agents.detail.readRole')}>{t(`assurance.role.${flow.av.read_role}`)}</Row>
                  {flow.av.automatic_enabled_by && <Row label={t('orch.agents.detail.automaticBy')}>{flow.av.automatic_enabled_by}</Row>}
                  <Row label={t('orch.agents.detail.createdBy')}>{flow.av.created_by || '—'}</Row>
                  <Row label={t('orch.agents.detail.createdAt')}>{fmtTime(flow.av.created_at)}</Row>
                </div>
              </details>
            )}
          </fieldset>
        )}
      </div>

      {!isAdapter && (
        <div className="shrink-0 space-y-1.5 border-t border-border bg-surface px-3 py-2" data-testid="flow-settings-foot">
          {p.tryResult}
          {p.msg && <p role="status" className="text-xs text-muted" data-testid="flow-msg">{p.msg}</p>}
          <div className="flex flex-wrap gap-2">
            <Btn variant="primary" size="sm" loading={p.busy} disabled={!canEdit || (flow.draft ? !st.s3 : !p.dirty)} onClick={p.onSave} testId="flow-save">{t('flows.set.save')}</Btn>
            <Btn variant="secondary" size="sm" onClick={p.onCancel} testId="flow-cancel">{t('flows.set.cancel')}</Btn>
            {canEdit && !flow.draft && p.onDelete && !flow.ag?.builtin && <Btn variant="danger" size="sm" onClick={p.onDelete} testId="flow-delete">{t('flows.set.delete')}</Btn>}
          </div>
        </div>
      )}
    </aside>
  );
}
