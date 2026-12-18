// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Flows engine builder, the two big sections: 2 "Who processes it" (agent steps and the fields they produce) and 3 "Conditions and results"
// (branch table, first match wins). Controlled: the parent owns the definition; every edit returns a new definition.

import React from 'react';
import { ArrowDown, ArrowUp, Check, Plus, X } from 'lucide-react';
import { translateIn, useI18n } from '@/i18n';
import { Btn, Select } from '@/components/assurance/shared';
import InfoHint from '@/components/ui/InfoHint';
import type { ProviderOpt } from '@/components/agents/agentFlow';
import { toolName } from './catalog';
import {
  LOCAL_MODEL_ID, OUTPUT_PRESETS, actionsFor, stepModelOptions, actionOfCat, autoLabel, availableFields, branchSentence, branchesOf, join, loweredMode, modesFor, newAgentStep, modeResult, pickLoc, wantedMode, scorePreset, split, stepLabel, textOutputs,
  type BranchAuto, type TS, type EBranch, type EClause, type ECatalog, type EDef, type EOutput, type EStep, type ErrWhere, type FieldRef,
} from './flowsEngine';
import type { Mode } from './catalog';
import LocalModelHint, { LocalModelWarn, LocalToolsBlocked } from './LocalModelHint';
import { useLocalModel } from '@/lib/useLocalModel';

/** Both-language translator: presets and templates always save both languages whatever the UI language is. */
export const BOTH: TS = { tr: (k, p) => translateIn('tr', k, p), en: (k, p) => translateIn('en', k, p) };
const IN = 'h-8 w-full rounded-md border border-border-strong bg-background px-2 text-sm text-foreground placeholder:text-muted focus:border-primary focus:outline-none disabled:opacity-75';
const W = ({ w = 'w-full', children }: { w?: string; children: React.ReactNode }) => <div className={`${w} min-w-0`}>{children}</div>;
const L = ({ label, children, hint }: { label: string; children: React.ReactNode; hint?: string }) => (
  <label className="block space-y-0.5"><span className="flex items-center gap-1 text-xs text-muted">{label}{hint && <InfoHint text={hint} side="top" />}</span>{children}</label>
);
const Err = ({ text, testId }: { text?: string; testId?: string }) => (text ? <p role="alert" className="text-xs text-danger" data-testid={testId ?? 'flow-err'}>{text}</p> : null);

export interface AgentOpt { key: string; name: string; tools: string[] }
export interface PartsProps {
  def: EDef; cat: ECatalog; setDef: (fn: (d: EDef) => EDef) => void; agents: AgentOpt[]; providers: ProviderOpt[]; groups: { id: number; label: string }[];
  err: { message: string; where: ErrWhere | null } | null; notes: Map<number, { level: 'info' | 'warn'; text: string }[]>; branchAuto: Map<number, BranchAuto>; focusBranch: number;
  autoLocal: (b: EBranch) => string; setFocus: (n: number) => void;
}

const setStep = (d: EDef, i: number, fn: (s: EStep) => EStep): EDef => ({ ...d, steps: d.steps.map((s, k) => (k === i ? fn(s) : s)) });

/** Step 2: optional agent steps; each declares the fields it produces. */
export function StepsEditor(p: PartsProps) {
  const { t, locale } = useI18n();
  const loc = locale === 'en' ? 'en' : 'tr';
  const localModel = useLocalModel();
  const { def, cat, setDef, err } = p;
  const { agents } = split(def);
  const max = cat.limits.max_steps ? cat.limits.max_steps - 1 : 5;
  const up = (i: number, dir: -1 | 1) => setDef((d) => { const a = split(d).agents.slice(); const j = i + dir; if (j < 0 || j >= a.length) return d; [a[i], a[j]] = [a[j], a[i]]; return { ...d, steps: join(a, branchesOf(d)) }; });
  const del = (i: number) => setDef((d) => ({ ...d, steps: join(split(d).agents.filter((_, k) => k !== i), branchesOf(d)) }));
  const add = (ref?: string) => setDef((d) => ({ ...d, steps: join([...split(d).agents, newAgentStep(d, ref)], branchesOf(d)) }));
  const [pick, setPick] = React.useState('');
  return (
    <div className="space-y-2" data-testid="fb-steps">
      {agents.length === 0 && <p className="text-xs text-muted" data-keep-visible data-testid="fb-steps-ready">{t('fx.steps.ready')}</p>}
      {agents.map((s, i) => {
        const a = s.agent!;
        const errHere = err?.where?.section === 'steps' && err.where.step === i ? err.message : undefined;
        const upd = (fn: (a: NonNullable<EStep['agent']>) => NonNullable<EStep['agent']>) => setDef((d) => setStep(d, i, (x) => ({ ...x, agent: fn(x.agent!) })));
        const role = a.read_role ?? 'auditor';
        const isLocal = a.model_provider_id === LOCAL_MODEL_ID;
        const tools = (cat.read_tools ?? []).filter((x) => !x.roles || x.roles.length === 0 || x.roles.includes(role));
        const outs = a.outputs;
        const setOut = (k: number, fn: (o: EOutput) => EOutput) => upd((x) => ({ ...x, outputs: x.outputs.map((o, n) => (n === k ? fn(o) : o)) }));
        return (
          <div key={s.id} className="space-y-2 rounded border border-border p-2" data-testid="fb-step" data-row={`w${i}`}>
            <div className="flex items-center gap-1.5">
              <span className="text-sm font-medium text-foreground">{stepLabel(t, agents, s.id)}</span>
              <span className="text-xs text-muted">{a.ref ? t('fx.step.existing') : t('fx.step.own0')}</span>
              <span className="ml-auto flex">
                <Btn size="sm" variant="ghost" disabled={i === 0} onClick={() => up(i, -1)} title={t('fx.up')} testId="fb-step-up"><ArrowUp className="h-3.5 w-3.5" aria-label={t('fx.up')} /></Btn>
                <Btn size="sm" variant="ghost" disabled={i === agents.length - 1} onClick={() => up(i, 1)} title={t('fx.down')} testId="fb-step-down"><ArrowDown className="h-3.5 w-3.5" aria-label={t('fx.down')} /></Btn>
                <Btn size="sm" variant="ghost" onClick={() => del(i)} title={t('fx.remove')} testId="fb-step-del"><X className="h-3.5 w-3.5" aria-label={t('fx.remove')} /></Btn>
              </span>
            </div>
            {a.ref ? (
              <L label={t('fx.step.agent')}>
                <Select ariaLabel={t('fx.step.agent')} testId="fb-step-ref" value={a.ref} onChange={(v) => upd((x) => ({ ...x, ref: v }))}
                  options={[...(p.agents.some((o) => o.key === a.ref) ? [] : [{ value: a.ref, label: a.ref }]), ...p.agents.map((o) => ({ value: o.key, label: o.name }))]} />
              </L>
            ) : (
              <>
                <L label={t('fx.step.task')} hint={t('fx.step.taskHint')}>
                  <textarea rows={3} className={`${IN} h-auto py-1.5`} value={pickLoc(loc, a.task ?? '', undefined)} onChange={(e) => upd((x) => ({ ...x, task: e.target.value }))} data-testid="fb-step-task" />
                </L>
                <fieldset className="space-y-1">
                  <legend className="text-xs text-muted">{t('fx.step.tools')}</legend>
                  <div className="flex flex-wrap gap-x-3 gap-y-1" data-testid="fb-step-tools">
                    {tools.map((x) => (
                      <label key={x.name} className="flex cursor-pointer items-center gap-1 text-xs text-foreground" title={x.description}>
                        <input type="checkbox" checked={(a.tools ?? []).includes(x.name)} disabled={isLocal && !!localModel.toolsBlocked && !(a.tools ?? []).includes(x.name)} onChange={() => upd((y) => ({ ...y, tools: (y.tools ?? []).includes(x.name) ? (y.tools ?? []).filter((n) => n !== x.name) : [...(y.tools ?? []), x.name] }))} />
                        {x.title || toolName(t, x.name)}
                      </label>
                    ))}
                  </div>
                </fieldset>
                <div className="grid grid-cols-2 gap-2">
                  <L label={t('fx.step.role')} hint={t('fx.step.roleHint')}>
                    <Select ariaLabel={t('fx.step.role')} testId="fb-step-role" value={role} onChange={(v) => upd((x) => ({ ...x, read_role: v }))} options={cat.read_roles.map((r) => ({ value: r, label: t(`assurance.role.${r}`) }))} />
                  </L>
                  <L label={t('fx.step.model')} hint={isLocal ? t('fx.step.modelLocalHint') : t('fx.step.modelHint')}>
                    <Select ariaLabel={t('fx.step.model')} testId="fb-step-model" value={String(a.model_provider_id ?? 0)}
                      onChange={(v) => upd((x) => ({ ...x, model_provider_id: Number(v) }))}
                      options={stepModelOptions(t, p.providers, localModel, (a.tools ?? []).length > 0)} />
                    <LocalModelHint local={localModel} testId="fb-step-model-none" />
                    {isLocal && <LocalModelWarn local={localModel} testId="fb-step-model-warn" />}
                    {isLocal && (a.tools ?? []).length > 0 && <LocalToolsBlocked local={localModel} testId="fb-step-model-blocked" />}
                  </L>
                </div>
              </>
            )}
            <div className="space-y-1" data-testid="fb-outputs">
              <p className="flex items-center gap-1 text-xs font-medium text-foreground">{t('fx.out.title')}<InfoHint text={t('fx.out.hint')} side="top" /></p>
              {outs.map((o, k) => {
                const errOut = err?.where?.section === 'steps' && err.where.step === i && err.where.output === k ? err.message : undefined;
                return (
                  <div key={k} className="space-y-1 rounded border border-border p-1.5" data-testid="fb-output">
                    <div className="grid grid-cols-[1fr_6.5rem_auto] items-end gap-1.5">
                      <L label={t('fx.out.name')}><input className={IN} value={o.name} maxLength={40} onChange={(e) => setOut(k, (x) => ({ ...x, name: e.target.value.toLowerCase().replace(/[^a-z0-9_]/g, '_') }))} data-testid="fb-output-name" /></L>
                      <L label={t('fx.out.typeLabel')}>
                        <Select ariaLabel={t('fx.out.typeLabel')} testId="fb-output-type" value={o.type} onChange={(v) => setOut(k, (x) => (v === 'integer' ? { name: x.name, type: 'integer', min: 0, max: 100 } : v === 'enum' ? { name: x.name, type: 'enum', values: x.values ?? [] } : { name: x.name, type: 'text' }))}
                          options={cat.output_types.map((x) => ({ value: x, label: t(`fx.out.type.${x}`) }))} />
                      </L>
                      <Btn size="sm" variant="ghost" onClick={() => upd((x) => ({ ...x, outputs: x.outputs.filter((_, n) => n !== k) }))} title={t('fx.remove')} testId="fb-output-del"><X className="h-3.5 w-3.5" aria-label={t('fx.remove')} /></Btn>
                    </div>
                    {o.type === 'integer' && (
                      <div className="grid grid-cols-2 gap-1.5">
                        <L label={t('fx.out.min')}><input type="number" className={IN} value={o.min ?? ''} onChange={(e) => setOut(k, (x) => ({ ...x, min: e.target.value === '' ? undefined : Number(e.target.value) }))} data-testid="fb-output-min" /></L>
                        <L label={t('fx.out.max')}><input type="number" className={IN} value={o.max ?? ''} onChange={(e) => setOut(k, (x) => ({ ...x, max: e.target.value === '' ? undefined : Number(e.target.value) }))} data-testid="fb-output-max" /></L>
                      </div>
                    )}
                    {o.type === 'enum' && (
                      <L label={t('fx.out.values')} hint={t('fx.out.valuesHint')}>
                        <input className={IN} value={(o.values ?? []).join(', ')} onChange={(e) => setOut(k, (x) => ({ ...x, values: e.target.value.split(',').map((v) => v.trim()).filter(Boolean) }))} data-testid="fb-output-values" />
                      </L>
                    )}
                    <Err text={errOut} />
                  </div>
                );
              })}
              <div className="flex flex-wrap items-center gap-1.5">
                {OUTPUT_PRESETS.map((pr) => (
                  <Btn key={pr.key} size="sm" variant="secondary" disabled={outs.some((o) => o.name === pr.make().name) || outs.length >= (cat.limits.max_outputs ?? 8)} onClick={() => upd((x) => ({ ...x, outputs: [...x.outputs, pr.make()] }))} testId={`fb-output-preset-${pr.key}`}>
                    <Plus className="h-3 w-3" aria-hidden="true" />{t(`fx.out.preset.${pr.key}`)}
                  </Btn>
                ))}
                <Btn size="sm" variant="ghost" disabled={outs.length >= (cat.limits.max_outputs ?? 8)} onClick={() => upd((x) => ({ ...x, outputs: [...x.outputs, { name: '', type: 'text' }] }))} testId="fb-output-add"><Plus className="h-3 w-3" aria-hidden="true" />{t('fx.out.add')}</Btn>
              </div>
            </div>
            <Err text={errHere && err?.where?.output === undefined ? errHere : undefined} />
          </div>
        );
      })}
      {agents.length < max && (
        <div className="flex flex-wrap items-end gap-2">
          <Btn size="sm" variant="secondary" onClick={() => add()} testId="fb-step-add-own"><Plus className="h-3.5 w-3.5" aria-hidden="true" />{t('fx.step.addOwn')}</Btn>
          {p.agents.length > 0 && (
            <>
              <W w="w-44"><Select ariaLabel={t('fx.step.pickAgent')} testId="fb-step-pick" value={pick} onChange={setPick} options={[{ value: '', label: t('fx.step.pickAgent') }, ...p.agents.map((o) => ({ value: o.key, label: o.name }))]} /></W>
              <Btn size="sm" variant="secondary" disabled={!pick} onClick={() => { add(pick); setPick(''); }} testId="fb-step-add-ref"><Plus className="h-3.5 w-3.5" aria-hidden="true" />{t('fx.step.addRef')}</Btn>
            </>
          )}
        </div>
      )}
      {agents.length > 0 && <Err text={err?.where?.section === 'steps' && err.where.step === undefined ? err.message : undefined} />}
    </div>
  );
}

// ---- value editor of one clause ----
function ValueEditor({ f, c, set, loc }: { f: FieldRef | undefined; c: EClause; set: (v: unknown) => void; loc: string }) {
  const { t } = useI18n();
  void loc;
  const label = t('fx.row.value');
  if (!f) return <input className={IN} disabled aria-label={label} />;
  const many = c.op === 'in';
  if (f.type === 'bool') return <Select ariaLabel={label} testId="fb-clause-value" value={c.value === false ? 'no' : 'yes'} onChange={(v) => set(v === 'yes')} options={[{ value: 'yes', label: t('fx.yes') }, { value: 'no', label: t('fx.no') }]} />;
  if (f.type === 'enum') {
    const vals = f.values ?? [];
    const name = (v: string) => { const k = `fx.enum.${v}`; const r = t(k); return r === k ? v : r; };
    if (many) {
      const cur = Array.isArray(c.value) ? (c.value as string[]) : [];
      return (
        <div className="flex flex-wrap gap-x-2 gap-y-0.5" data-testid="fb-clause-value">
          {vals.map((v) => <label key={v} className="flex cursor-pointer items-center gap-1 text-xs text-foreground"><input type="checkbox" checked={cur.includes(v)} onChange={() => set(cur.includes(v) ? cur.filter((x) => x !== v) : [...cur, v])} />{name(v)}</label>)}
        </div>
      );
    }
    return <Select ariaLabel={label} testId="fb-clause-value" value={typeof c.value === 'string' ? c.value : ''} onChange={set} options={[{ value: '', label: '—' }, ...vals.map((v) => ({ value: v, label: name(v) }))]} />;
  }
  if (f.type === 'integer') {
    if (many) return <input className={IN} aria-label={label} placeholder="1, 2, 3" data-testid="fb-clause-value" value={Array.isArray(c.value) ? (c.value as number[]).join(', ') : ''} onChange={(e) => set(e.target.value.split(',').map((x) => x.trim()).filter(Boolean).map(Number))} />;
    return <input type="number" className={IN} aria-label={label} min={f.min} max={f.max} data-testid="fb-clause-value" value={typeof c.value === 'number' && Number.isFinite(c.value) ? c.value : ''} onChange={(e) => set(e.target.value === '' ? '' : Number(e.target.value))} />;
  }
  if (many) return <input className={IN} aria-label={label} data-testid="fb-clause-value" value={Array.isArray(c.value) ? (c.value as string[]).join(', ') : ''} onChange={(e) => set(e.target.value.split(',').map((x) => x.trim()).filter(Boolean))} />;
  return <input className={IN} aria-label={label} data-testid="fb-clause-value" value={typeof c.value === 'string' ? c.value : ''} onChange={(e) => set(e.target.value)} />;
}

/** Default value for a field and operator, so a new row is valid on its own. */
export function defaultValue(f: FieldRef | undefined, op: string): unknown {
  if (!f) return '';
  const one = f.type === 'integer' ? (f.min !== undefined && f.max !== undefined ? Math.round((f.min + f.max) / 2) : 0) : f.type === 'enum' ? f.values?.[0] ?? '' : f.type === 'bool' ? true : '';
  return op === 'in' ? [one] : one;
}

/** Step 3: the branch table (top to bottom, first match wins; the last row is "otherwise"). */
export function BranchesEditor(p: PartsProps) {
  const { t, locale } = useI18n();
  const loc = locale === 'en' ? 'en' : 'tr';
  const { def, cat, setDef, err } = p;
  const fields = React.useMemo(() => availableFields(cat, def, loc, t), [cat, def, loc, t]);
  const bs = branchesOf(def);
  const acts = actionsFor(cat, def.trigger.type);
  const maxB = cat.limits.max_branches ?? 12, maxC = cat.limits.max_clauses ?? 8;
  const setBs = (fn: (b: EBranch[]) => EBranch[]) => setDef((d) => ({ ...d, steps: join(split(d).agents, fn(branchesOf(d))) }));
  const setB = (i: number, fn: (b: EBranch) => EBranch) => setBs((b) => b.map((x, k) => (k === i ? fn(x) : x)));
  const move = (i: number, dir: -1 | 1) => setBs((b) => { const j = i + dir; if (j < 0 || j >= b.length - 1) return b; const c = b.slice(); [c[i], c[j]] = [c[j], c[i]]; return c; });
  const addBranch = () => setBs((b) => {
    const f = fields[0];
    const op = f ? (cat.operators[f.type] ?? ['=='])[0] : '==';
    const first = acts.find((a) => a.name !== 'none') ?? acts[0];
    const nb: EBranch = { label: '', when: { all: [{ ref: f?.ref ?? '', op, value: defaultValue(f, op) }] }, result: { action: first?.name ?? 'none', mode: loweredMode(cat, first?.name ?? 'none') } };
    return [...b.slice(0, -1), nb, b[b.length - 1]];
  });
  const preset = () => { const r = scorePreset(cat, def, BOTH); if (r) setBs(() => r); };
  const textOut = textOutputs(fields);
  return (
    <div className="space-y-2" data-testid="fb-branches">
      <p className="text-xs text-muted" data-keep-visible data-testid="fb-first-match">{t('fx.branches.firstMatch')}</p>
      {bs.map((b, i) => {
        const here = err?.where?.section === 'results' && err.where.branch === i ? err : null;
        const spec = actionOfCat(cat, b.result.action);
        const modes = modesFor(cat, b.result.action).filter((m) => cat.modes.includes(m));
        const clauses = b.when?.all ?? [];
        const setClause = (j: number, fn: (c: EClause) => EClause) => setB(i, (x) => ({ ...x, when: { all: (x.when?.all ?? []).map((c, k) => (k === j ? fn(c) : c)) } }));
        const notes = p.notes.get(i) ?? [];
        const ba = p.branchAuto.get(i);
        const local = wantedMode(b) === 'automatic' ? p.autoLocal(b) : '';
        return (
          <div key={i} className={`space-y-1.5 rounded border p-2 ${p.focusBranch === i ? 'border-primary ring-1 ring-primary' : 'border-border'}`} data-testid="fb-branch" data-row={`r:b${i}`} onClick={() => p.setFocus(i)}>
            <div className="flex items-center gap-1.5">
              <span className="text-xs tabular-nums text-muted">3.{i + 1}</span>
              <input className={`${IN} flex-1`} aria-label={t('fx.row.label')} placeholder={autoLabel(b, fields, t)} value={loc === 'en' ? b.label_en ?? '' : b.label} maxLength={120} onChange={(e) => setB(i, (x) => (loc === 'en' ? { ...x, label_en: e.target.value } : { ...x, label: e.target.value }))} data-testid="fb-branch-label" />
              {!b.else && (
                <span className="flex">
                  <Btn size="sm" variant="ghost" disabled={i === 0} onClick={() => move(i, -1)} title={t('fx.up')} testId="fb-branch-up"><ArrowUp className="h-3.5 w-3.5" aria-label={t('fx.up')} /></Btn>
                  <Btn size="sm" variant="ghost" disabled={i >= bs.length - 2} onClick={() => move(i, 1)} title={t('fx.down')} testId="fb-branch-down"><ArrowDown className="h-3.5 w-3.5" aria-label={t('fx.down')} /></Btn>
                  <Btn size="sm" variant="ghost" disabled={bs.length <= 1} onClick={() => setBs((x) => x.filter((_, k) => k !== i))} title={t('fx.remove')} testId="fb-branch-del"><X className="h-3.5 w-3.5" aria-label={t('fx.remove')} /></Btn>
                </span>
              )}
            </div>
            {b.else ? <p className="text-xs font-medium text-foreground" data-testid="fb-else">{t('fx.else.title')}</p> : (
              <div className="space-y-1">
                {clauses.map((c, j) => {
                  const f = fields.find((x) => x.ref === c.ref);
                  const ops = f ? cat.operators[f.type] ?? [] : [];
                  const e2 = here?.where?.clause === j ? here : null;
                  return (
                    <div key={j} className="space-y-0.5" data-testid="fb-clause">
                      <div className="flex flex-wrap items-center gap-1.5">
                        <span className="w-9 shrink-0 text-xs text-muted">{j === 0 ? t('fx.row.if') : t('fx.row.and')}</span>
                        <W w="w-[calc(100%-2.625rem)] shrink-0"><Select ariaLabel={t('fx.row.field')} testId="fb-clause-field" value={c.ref} onChange={(v) => { const nf = fields.find((x) => x.ref === v); const nop = nf && (cat.operators[nf.type] ?? []).includes(c.op) ? c.op : (nf ? cat.operators[nf.type] ?? [] : [])[0] ?? '=='; setClause(j, () => ({ ref: v, op: nop, value: defaultValue(nf, nop) })); }}
                          options={[...(f ? [] : [{ value: c.ref, label: c.ref || '—' }]), ...fields.map((x) => ({ value: x.ref, label: x.label }))]} /></W>
                        <W w="w-32 shrink-0"><Select ariaLabel={t('fx.row.op')} testId="fb-clause-op" value={c.op} onChange={(v) => setClause(j, (x) => ({ ...x, op: v, value: v === 'in' ? [Array.isArray(x.value) ? x.value[0] ?? defaultValue(f, '==') : x.value] : Array.isArray(x.value) ? x.value[0] ?? defaultValue(f, '==') : x.value }))}
                          options={ops.map((o) => ({ value: o, label: t(`fx.op.${o === '>=' ? 'ge' : o === '<=' ? 'le' : o === '>' ? 'gt' : o === '<' ? 'lt' : o === '==' ? 'eq' : o === '!=' ? 'ne' : o}`) }))} /></W>
                        <div className="min-w-[6rem] flex-1"><ValueEditor f={f} c={c} loc={loc} set={(v) => setClause(j, (x) => ({ ...x, value: v }))} /></div>
                        {clauses.length > 1 && <Btn size="sm" variant="ghost" onClick={() => setB(i, (x) => ({ ...x, when: { all: (x.when?.all ?? []).filter((_, k) => k !== j) } }))} title={t('fx.remove')} testId="fb-clause-del"><X className="h-3.5 w-3.5" aria-label={t('fx.remove')} /></Btn>}
                      </div>
                      {e2 && <Err text={e2.message} />}
                    </div>
                  );
                })}
                {clauses.length < maxC && fields.length > 0 && (
                  <Btn size="sm" variant="ghost" onClick={() => { const f = fields[0]; const op = (cat.operators[f.type] ?? ['=='])[0]; setB(i, (x) => ({ ...x, when: { all: [...(x.when?.all ?? []), { ref: f.ref, op, value: defaultValue(f, op) }] } })); }} testId="fb-clause-add"><Plus className="h-3 w-3" aria-hidden="true" />{t('fx.row.addAnd')}</Btn>
                )}
              </div>
            )}
            <div className="flex flex-wrap items-center gap-1.5">
              <span className="w-9 shrink-0 text-xs text-muted">{t('fx.row.then')}</span>
              <W w="w-56 shrink-0"><Select ariaLabel={t('fx.row.action')} testId="fb-result-action" value={b.result.action}
                onChange={(v) => setB(i, (x) => ({ ...x, result: modeResult(v, modesFor(cat, v).includes(wantedMode(x)) && !(wantedMode(x) === 'automatic' && !actionOfCat(cat, v)?.automatic) ? wantedMode(x) : loweredMode(cat, v), v === 'add_to_group' ? { group: 'suggested' } : undefined) }))}
                options={(acts.some((a) => a.name === b.result.action) ? acts : [...acts, ...(spec ? [spec] : [])]).map((a) => ({ value: a.name, label: pickLoc(loc, a.label, a.label_en) }))} /></W>
            </div>
            {spec && spec.params.length > 0 && (
              <div className="space-y-1 pl-10" data-testid="fb-params">
                {spec.params.map((pr) => {
                  const val = b.result.params?.[pr.name];
                  const setP = (v: unknown) => setB(i, (x) => ({ ...x, result: { ...x.result, params: { ...(x.result.params ?? {}), [pr.name]: v } } }));
                  const label = pickLoc(loc, pr.label, pr.label_en);
                  const ep = here?.where?.part === 'params' ? here.message : undefined;
                  let ctl: React.ReactNode;
                  if (pr.name === 'group') {
                    const specific = val !== undefined && val !== 'suggested' && val !== '';
                    ctl = (
                      <div className="flex flex-wrap gap-1.5">
                        <W w="w-40"><Select ariaLabel={label} testId="fb-param-group-kind" value={specific ? 'id' : 'suggested'} onChange={(v) => setP(v === 'suggested' ? 'suggested' : String(p.groups[0]?.id ?? ''))} options={[{ value: 'suggested', label: t('fx.param.groupSuggested') }, { value: 'id', label: t('fx.param.groupSpecific') }]} /></W>
                        {specific && <W w="w-44"><Select ariaLabel={t('fx.param.groupPick')} testId="fb-param-group" value={String(val)} onChange={setP} options={p.groups.map((g) => ({ value: String(g.id), label: g.label }))} /></W>}
                      </div>
                    );
                  } else if (pr.name === 'field') {
                    ctl = <Select ariaLabel={label} testId="fb-param-field" value={typeof val === 'string' ? val : ''} onChange={setP} options={[{ value: '', label: textOut.length ? t('fx.param.pickText') : t('fx.param.noText') }, ...textOut.map((x) => ({ value: x.ref, label: x.label }))]} />;
                  } else if (pr.type === 'enum') {
                    ctl = <Select ariaLabel={label} testId={`fb-param-${pr.name}`} value={typeof val === 'string' ? val : pr.values?.[0] ?? ''} onChange={setP} options={(pr.values ?? []).map((v) => ({ value: v, label: v.toUpperCase() }))} />;
                  } else if (pr.type === 'integer') {
                    ctl = <input type="number" className={IN} aria-label={label} data-testid={`fb-param-${pr.name}`} value={typeof val === 'number' ? val : ''} onChange={(e) => setP(e.target.value === '' ? undefined : Number(e.target.value))} />;
                  } else {
                    ctl = <input className={IN} aria-label={label} maxLength={300} data-testid={`fb-param-${pr.name}`} value={typeof val === 'string' ? val : ''} onChange={(e) => setP(e.target.value)} />;
                  }
                  return <div key={pr.name}><L label={pr.name === 'group' || pr.name === 'field' ? t(`fx.param.${pr.name}`) : label}>{ctl}</L>{ep && <Err text={ep} />}</div>;
                })}
              </div>
            )}
            <div className="flex flex-wrap items-center gap-1.5">
              <span className="w-9 shrink-0 text-xs text-muted">{t('fx.row.by')}</span>
              <div className="flex flex-wrap gap-1" role="radiogroup" aria-label={t('fx.row.mode')} data-testid="fb-mode">
                {(['preview', 'approval', 'automatic'] as Mode[]).filter((m) => modes.includes(m)).map((m) => (
                  <button key={m} type="button" role="radio" aria-checked={wantedMode(b) === m} onClick={() => setB(i, (x) => { const { requested_mode: _r, ...rest } = x.result; return { ...x, result: { ...rest, ...modeResult(rest.action, m) } }; })} data-testid={`fb-mode-${m}`}
                    className={`rounded-md border px-2 py-1 text-xs ${wantedMode(b) === m ? 'border-primary bg-primary/10 font-medium text-foreground' : 'border-border text-muted hover:bg-surface-2'}`}>{t(`fx.mode.${m}`)}</button>
                ))}
              </div>
              {spec && !spec.modes.includes('automatic') && <InfoHint text={t('fx.mode.noAuto')} side="top" />}
              {spec && spec.modes.includes('automatic') && <InfoHint text={t(`fx.guard.${b.result.action}`)} side="top" />}
            </div>
            {wantedMode(b) === 'automatic' && b.result.mode !== 'automatic' && <p className="text-xs text-muted" data-testid="fb-auto-wanted">{t('fx.auto.wanted')}</p>}
            {ba && wantedMode(b) !== 'preview' && spec?.automatic && (
              <p className={`text-xs ${ba.matched ? 'text-success' : 'text-muted'}`} data-testid="fb-branch-matched">{ba.matched ? <Check className="mr-0.5 inline h-3 w-3" aria-hidden="true" /> : null}{ba.matched ? t('fx.auto.matched') : t('fx.auto.notMatched')}{ba.reason ? ` · ${pickLoc(loc, ba.reason.tr, ba.reason.en)}` : ''}</p>
            )}
            <p className="text-xs text-muted" data-testid="fb-sentence">{branchSentence(b, fields, cat, loc, t)}</p>
            {local && <p className="text-xs text-warning" data-testid="fb-auto-local">{local}</p>}
            {notes.map((n, k) => <p key={k} className={`text-xs ${n.level === 'warn' ? 'text-warning' : 'text-muted'}`} data-testid="fb-note">{n.text}</p>)}
            {here && !here.where?.clause && here.where?.part !== 'params' && <Err text={here.message} />}
          </div>
        );
      })}
      <div className="flex flex-wrap gap-2">
        <Btn size="sm" variant="secondary" disabled={bs.length >= maxB || fields.length === 0} onClick={addBranch} testId="fb-branch-add"><Plus className="h-3.5 w-3.5" aria-hidden="true" />{t('fx.branches.add')}</Btn>
        <Btn size="sm" variant="ghost" disabled={!fields.some((f) => f.type === 'integer')} onClick={preset} testId="fb-branch-preset">{t('fx.branches.preset')}</Btn>
      </div>
      <Err text={err?.where?.section === 'results' && err.where.branch === undefined ? err.message : undefined} />
    </div>
  );
}
