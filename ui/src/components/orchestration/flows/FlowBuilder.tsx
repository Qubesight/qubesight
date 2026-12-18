// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Flows engine builder: the right-hand panel of a server flow (/api/v1/flows) and of a new automation. Ordered accordion:
// 1 When (trigger + typed filter), 2 Who processes it (optional agent steps), 3 Conditions and results (branch table), 4 Limits.
// The definition is owned by the screen (controlled) so the canvas draws it while it is edited. Admin edits (live POST /flows/validate,
// debounced); other roles read the same panel disabled. Saving never enables or switches on automatic mode by itself: the server normalises, the
// panel says so.

import React, { useEffect, useMemo, useRef, useState } from 'react';
import { Check, ChevronDown, Play, X } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useToast } from '@/components/ui/Toast';
import { useConfirm } from '@/components/ui/ConfirmModal';
import Switch from '@/components/ui/Switch';
import InfoHint from '@/components/ui/InfoHint';
import { Btn, Modal, Select, apiCallRaw, fmtTime, useDebounced } from '@/components/assurance/shared';
import type { ProviderOpt } from '@/components/agents/agentFlow';
import { BOTH, BranchesEditor, StepsEditor, type AgentOpt } from './FlowBuilderParts';
import {
  FLOWS_URL, actionOfCat, autoState, availableFields, branchesOf, canonical, cleanDef, codeOf, editClearsAutomatic, eligibleBranches, errorOf, msgOf, newDef, pickLoc, sensitiveTemplate, split,
  type AutoBranchReason, type BranchAuto, type EBranch, type ECatalog, type EDef, type ERun, type EFlow, type EFilterField, type EValidateResp, type FlowErr,
} from './flowsEngine';

const IN = 'h-8 w-full rounded-md border border-border-strong bg-background px-2 text-sm text-foreground placeholder:text-muted focus:border-primary focus:outline-none disabled:opacity-75';
export interface BuilderValue { name: string; name_en?: string; def: EDef }
export type BSection = 't' | 'steps' | 'results' | 'limits';
const ORDER: BSection[] = ['t', 'steps', 'results', 'limits'];
/** Triggers in the order of the "When?" list; the first is the old rule path (unchanged). */
const TRIGGER_ORDER = ['sensitive_dml', 'alert_opened', 'sensitive_fp_queued', 'ticket_replied', 'schedule', 'manual'];

export interface BuilderProps {
  flow: EFlow | null; value: BuilderValue; onChange: (fn: (v: BuilderValue) => BuilderValue) => void; dirty: boolean;
  cat: ECatalog; agents: AgentOpt[]; providers: ProviderOpt[]; groups: { id: number; label: string }[]; canAdmin: boolean; canAct: boolean;
  draftNotes?: string[]; aiDraft?: boolean; section: BSection | ''; setSection: (s: BSection | '') => void; focusBranch: number; setFocusBranch: (n: number) => void;
  onClose: () => void; onDiscard: () => void; onSaved: (id: number) => void; onReload: () => void; onTried: (runId: number) => void; onDeleted: () => void;
  /** New automation only: the trigger belongs to an old source (activity rule / alert intent question). */
  onPickOld?: (key: 'sensitive_dml' | 'alert_intent') => void;
  /** A run of this flow finished clean in preview just now (drives the "automatic can be enabled" banner). */
  busy?: boolean;
  /** A preview of this flow that is queued or running (the server allows 3 queued per flow and 6 per minute per user): "Try" waits for it. */
  previewing?: ERun | null;
}

function FilterEditor({ cat, def, setDef, kinds }: { cat: ECatalog; def: EDef; setDef: (fn: (d: EDef) => EDef) => void; kinds: string[] }) {
  const { t, locale } = useI18n();
  const loc = locale === 'en' ? 'en' : 'tr';
  const trg = cat.triggers.find((x) => x.type === def.trigger.type);
  const f = def.trigger.filter ?? {};
  const set = (k: string, v: unknown) => setDef((d) => ({ ...d, trigger: { ...d.trigger, filter: { ...d.trigger.filter, [k]: v } } }));
  if (!trg || trg.filter.length === 0) return null;
  const one = (ff: EFilterField) => {
    const label = pickLoc(loc, ff.label, ff.label_en);
    const v = f[ff.name];
    let ctl: React.ReactNode;
    if (ff.type === 'enum_list') {
      const cur = Array.isArray(v) ? (v as string[]) : [];
      ctl = (
        <div className="flex flex-wrap gap-x-3 gap-y-0.5" data-testid={`fb-filter-${ff.name}`}>
          {(ff.values ?? []).map((x) => { const k = `fx.enum.${x}`; const r = t(k); return <label key={x} className="flex cursor-pointer items-center gap-1 text-xs text-foreground"><input type="checkbox" checked={cur.includes(x)} onChange={() => set(ff.name, cur.includes(x) ? cur.filter((y) => y !== x) : [...cur, x])} />{r === k ? x : r}</label>; })}
        </div>
      );
    } else if (ff.type === 'enum') {
      ctl = <Select ariaLabel={label} testId={`fb-filter-${ff.name}`} value={typeof v === 'string' ? v : ''} onChange={(x) => set(ff.name, x)} options={[{ value: '', label: t('fx.filter.default') }, ...(ff.values ?? []).map((x) => { const k = `fx.enum.${x}`; const r = t(k); return { value: x, label: r === k ? x : r }; })]} />;
    } else if (ff.type === 'bool') {
      ctl = <Select ariaLabel={label} testId={`fb-filter-${ff.name}`} value={v === true ? 'yes' : v === false ? 'no' : ''} onChange={(x) => set(ff.name, x === '' ? undefined : x === 'yes')} options={[{ value: '', label: t('fx.filter.any') }, { value: 'yes', label: t('fx.filter.fromManager') }, { value: 'no', label: t('fx.filter.fromPerson') }]} />;
    } else if (ff.type === 'integer_list') {
      const cur = Array.isArray(v) ? (v as number[]) : [];
      ctl = (
        <div className="flex flex-wrap gap-x-3 gap-y-0.5" data-testid={`fb-filter-${ff.name}`}>
          {[1, 2, 3, 4, 5, 6, 7].map((d) => <label key={d} className="flex cursor-pointer items-center gap-1 text-xs text-foreground"><input type="checkbox" checked={cur.includes(d)} onChange={() => set(ff.name, cur.includes(d) ? cur.filter((y) => y !== d) : [...cur, d].sort())} />{t(`flows.day.${d}`)}</label>)}
        </div>
      );
    } else if (ff.type === 'integer') {
      ctl = <input type="number" className={IN} aria-label={label} data-testid={`fb-filter-${ff.name}`} value={typeof v === 'number' ? v : ''} onChange={(e) => set(ff.name, e.target.value === '' ? undefined : Number(e.target.value))} />;
    } else {
      const listId = ff.name === 'kinds' ? 'fb-kinds' : undefined;
      ctl = (
        <>
          <input className={IN} aria-label={label} list={listId} data-testid={`fb-filter-${ff.name}`} value={Array.isArray(v) ? (v as string[]).join(', ') : ''} onChange={(e) => set(ff.name, e.target.value.split(',').map((x) => x.trim()).filter(Boolean))} />
          {listId && <datalist id={listId}>{kinds.map((k) => <option key={k} value={k} />)}</datalist>}
        </>
      );
    }
    return <label key={ff.name} className="block space-y-0.5"><span className="text-xs text-muted">{label}</span>{ctl}</label>;
  };
  // Schedule: month day only for monthly, weekdays only for weekly.
  const kind = typeof f.kind === 'string' ? f.kind : 'daily';
  return <div className="space-y-1.5" data-testid="fb-filter">{trg.filter.filter((ff) => trg.type !== 'schedule' || (ff.name === 'weekdays' ? kind === 'weekly' : ff.name === 'month_day' ? kind === 'monthly' : true)).map(one)}</div>;
}

export default function FlowBuilder(p: BuilderProps) {
  const { t, locale } = useI18n();
  const loc = locale === 'en' ? 'en' : 'tr';
  const toast = useToast();
  const [ask, confirmEl] = useConfirm();
  const { flow, value, cat, canAdmin } = p;
  const def = value.def;
  const draft = !flow;
  const root = useRef<HTMLDivElement>(null);
  const setDef = (fn: (d: EDef) => EDef) => p.onChange((v) => ({ ...v, def: fn(v.def) }));
  const fields = useMemo(() => availableFields(cat, def, loc, t), [cat, def, loc, t]);
  const clean = useMemo(() => cleanDef(def, cat, BOTH), [def, cat]);
  const typed = def.trigger.type !== '';
  const readOnly = !canAdmin;

  // ---- live validation (admin) ----
  const [val, setVal] = useState<EValidateResp | null>(null);
  const [valBusy, setValBusy] = useState(false);
  const [valOff, setValOff] = useState(false);
  const key = useDebounced(canonical(clean), 500);
  useEffect(() => {
    if (!canAdmin || !typed || valOff) return undefined;
    let dead = false;
    setValBusy(true);
    void apiCallRaw('POST', `${FLOWS_URL}/validate`, { definition: JSON.parse(key), ...(flow ? { flow_id: flow.id } : {}) }).then((r) => {
      if (dead) return;
      setValBusy(false);
      if (r.status === 404 || r.status === 501) { setValOff(true); return; }
      setVal(r.json as EValidateResp);
    });
    return () => { dead = true; };
  }, [key, canAdmin, typed, flow, valOff]);
  const verr: FlowErr | null = val && val.valid === false ? errorOf(val, loc) : null;
  const [saveErr, setSaveErr] = useState<FlowErr | null>(null);
  const err = saveErr ?? verr;
  const invalid = !typed || !(value.name.trim() || value.name_en?.trim()) || (!!val && val.valid === false) || !!saveErr;
  useEffect(() => { setSaveErr(null); }, [key, value.name]);
  // Why Save is off, in words next to the button (never a silent disabled button): the server's message with the section it belongs to, or the missing name.
  const saveWhy = !typed ? '' : err ? (err.where ? `${t(`fx.sec.${err.where.section}`)}: ${err.message}` : err.message) : !(value.name.trim() || value.name_en?.trim()) ? t('fx.saveNeedName') : '';

  const notes = useMemo(() => {
    const m = new Map<number, { level: 'info' | 'warn'; text: string }[]>();
    const src = val && val.valid ? val.notes : flow?.branch_notes;
    for (const n of src ?? []) m.set(n.branch, [...(m.get(n.branch) ?? []), { level: n.level, text: pickLoc(loc, n.note.tr, n.note.en) }]);
    return m;
  }, [val, flow, loc]);
  // Per branch: did it match in an error-free admin preview since the last edit (server preview_branches)?
  const branchAuto = useMemo(() => new Map<number, BranchAuto>(branchesOf(flow?.definition ?? def).map((b, i) => [i, { branch: i, matched: !!b.id && !!flow?.preview_branch_ids?.includes(b.id) }])), [flow, def]);

  const dirtyDef = flow ? canonical(flow.definition) !== canonical(clean) : true;
  const aState = autoState(cat, flow, p.dirty && dirtyDef);
  const clears = editClearsAutomatic(flow, clean);
  const autoLocal = (b: EBranch) => {
    if (!actionOfCat(cat, b.result.action)?.automatic) return '';
    if (!flow) return t('fx.auto.needsPreview');
    return flow.preview_ok && !dirtyDef ? '' : t('fx.auto.needsPreview');
  };

  const [msg, setMsg] = useState('');
  const [stale, setStale] = useState(false);
  const [busy, setBusy] = useState(false);
  const [lastDown, setLastDown] = useState(0);
  const act = async (method: string, url: string, body?: unknown) => apiCallRaw(method, url, body);

  const save = async () => {
    setBusy(true); setMsg(''); setSaveErr(null);
    const body = { name: value.name.trim() || (value.name_en ?? '').trim(), ...(value.name_en?.trim() ? { name_en: value.name_en.trim() } : {}), definition: clean, ...(flow ? { definition_version: flow.definition_version } : {}) };
    const r = flow ? await act('PUT', `${FLOWS_URL}/${flow.id}`, body) : await act('POST', FLOWS_URL, body);
    setBusy(false);
    if (r.ok) {
      const id = (r.json?.flow?.id as number) ?? flow?.id ?? 0;
      const down = Number(r.json?.downgraded_automatic ?? 0);
      setLastDown(down);
      toast(t(draft ? 'fx.savedNew' : 'fx.savedToast'), 'success');
      setMsg(down > 0 ? t('fx.auto.downgraded', { n: down }) : '');
      p.onSaved(id);
      return;
    }
    const code = codeOf(r.json);
    if (code === 'stale_version') { setStale(true); return; }
    const e = code === 'invalid_definition' || code === 'invalid_branch' ? errorOf(r.json, loc) : null;
    if (e?.where) setSaveErr(e); else toast(msgOf(r.json, loc, r.status), 'error');
    if (e?.where) p.setSection(e.where.section);
  };

  const setEnabled = async (b: boolean) => {
    if (!flow) return;
    const r = await act('POST', `${FLOWS_URL}/${flow.id}/enable`, { enabled: b });
    if (!r.ok) toast(msgOf(r.json, loc, r.status), 'error');
    p.onReload();
  };
  const remove = async () => {
    if (!flow) return;
    if (!(await ask({ title: t('fx.delete.title'), body: t('fx.delete.body', { name: flow.name }), confirmLabel: t('fx.deleteBtn'), tone: 'danger' }))) return;
    const r = await act('DELETE', `${FLOWS_URL}/${flow.id}`);
    if (!r.ok) return toast(msgOf(r.json, loc, r.status), 'error');
    toast(t('fx.deleted'), 'success');
    p.onDeleted();
  };
  const tryIt = async () => {
    if (!flow) return;
    setBusy(true); setMsg('');
    const r = await act('POST', `/api/v1/flows/${flow.id}/preview`, {});
    setBusy(false);
    if (r.ok) { const id = Number(r.json?.run_id ?? r.json?.run_ids?.[0] ?? 0); setMsg(t('fx.try.queued', { n: id })); p.onTried(id); return; }
    const code = codeOf(r.json);
    if (code === 'no_sample') { setMsg(`${t('fx.try.noSample')} ${t(`fx.try.noSampleHow.${def.trigger.type}`)}`); return; }
    setMsg(msgOf(r.json, loc, r.status)); // queue_full, rate_limited, flows_unavailable, forbidden: the server message
  };
  // Live run: admin only, empty body (a body with `preview` is refused with use_preview_route).
  const runNow = async () => {
    if (!flow) return;
    if (!(await ask({ title: t('fx.runNowTitle'), body: t('fx.runNowBody', { name: flow.name }), confirmLabel: t('fx.runNowBtn'), tone: 'danger' }))) return;
    setBusy(true); setMsg('');
    const r = await act('POST', `/api/v1/flows/${flow.id}/run`);
    setBusy(false);
    if (r.ok) { const id = Number(r.json?.run_id ?? r.json?.run_ids?.[0] ?? 0); setMsg(t('fx.runNowQueued', { n: id })); p.onTried(id); return; }
    setMsg(msgOf(r.json, loc, r.status));
  };

  // ---- automatic mode dialog ----
  const [autoOpen, setAutoOpen] = useState(false);
  const [pickB, setPickB] = useState<string[]>([]);
  const [autoErr, setAutoErr] = useState('');
  const idOf = (b: EBranch) => b.id ?? '';
  const eligibleBr = (): EBranch[] => (flow ? eligibleBranches(cat, flow.definition).map((i) => branchesOf(flow.definition)[i]).filter((b) => !!idOf(b)) : []);
  const runningAuto = (): string[] => eligibleBr().filter((b) => b.result.mode === 'automatic').map(idOf);
  const openAuto = () => {
    if (!flow) return;
    setPickB(eligibleBr().filter((b) => b.result.mode === 'automatic' || b.result.requested_mode === 'automatic').map(idOf));
    setAutoErr(''); setAutoOpen(true);
  };
  const autoDelta = (): { enable: string[]; disable: string[] } => { const run = runningAuto(); return { enable: pickB.filter((x) => !run.includes(x)), disable: run.filter((x) => !pickB.includes(x)) }; };
  const confirmAuto = async () => {
    if (!flow) return;
    setBusy(true);
    const r = await act('POST', `${FLOWS_URL}/${flow.id}/automatic`, { definition_version: flow.definition_version, ...autoDelta(), confirm: true });
    setBusy(false);
    if (r.ok) { setAutoOpen(false); toast(t('fx.auto.enabledToast'), 'success'); p.onReload(); return; }
    const code = codeOf(r.json);
    if (code === 'stale_version') { setAutoOpen(false); setStale(true); return; }
    const reasons = code === 'requires_preview' && Array.isArray(r.json?.branches) ? (r.json.branches as AutoBranchReason[]).filter((x) => !x.ok && x.reason).map((x) => `${x.label}: ${pickLoc(loc, x.reason!.tr, x.reason!.en)}`).join(' | ') : '';
    setAutoErr([msgOf(r.json, loc, r.status), reasons].filter(Boolean).join(' - '));
  };

  // ---- sections ----
  const unlocked: Record<BSection, boolean> = { t: true, steps: typed, results: typed, limits: typed };
  const trgSpec = cat.triggers.find((x) => x.type === def.trigger.type);
  const summaries: Record<BSection, string> = {
    t: typed ? (def.trigger.type === 'sensitive_dml' ? t('flows.trig.sensitive_dml.label') : trgSpec ? pickLoc(loc, trgSpec.label, trgSpec.label_en) : def.trigger.type) : t('fx.sec.pickTrigger'),
    steps: split(def).agents.length ? t('fx.sec.stepsN', { n: split(def).agents.length }) : t('fx.sec.stepsNone'),
    results: t('fx.sec.branchesN', { n: branchesOf(def).length }),
    limits: t('fx.sec.limitsSum', { n: clean.limits.max_actions_per_run ?? 0, m: clean.limits.max_automatic_per_day ?? 0 }),
  };
  const wrap = (id: BSection, n: number, body: React.ReactNode) => {
    const open = p.section === id && unlocked[id];
    const secErr = err?.where?.section === id ? err.message : '';
    return (
      <div className={`rounded-md border ${open ? 'border-primary' : 'border-border'} bg-surface`} data-section={id} data-testid={`fb-sec-${id}`}>
        <button type="button" disabled={!unlocked[id]} aria-expanded={open} onClick={() => p.setSection(open ? '' : id)} className="flex w-full items-start gap-2 px-2.5 py-2 text-left disabled:opacity-50" data-testid={`fb-sec-head-${id}`}>
          <span className={`mt-0.5 flex h-5 w-5 shrink-0 items-center justify-center rounded-full border text-xs tabular-nums ${secErr ? 'border-danger text-danger' : unlocked[id] && (id === 't' ? typed : true) && typed ? 'border-success text-success' : 'border-border text-muted'}`} data-testid={secErr ? `fb-sec-err-${id}` : undefined}>{secErr ? <span aria-hidden="true">!</span> : typed ? <Check className="h-3 w-3" /> : n}</span>
          <span className="min-w-0 flex-1">
            <span className="block text-sm font-medium text-foreground">{n}. {t(`fx.sec.${id}`)}</span>
            <span className={`block text-xs text-muted ${open ? '' : 'line-clamp-2'}`}>{unlocked[id] ? summaries[id] : t('fx.sec.finishFirst')}</span>
            {secErr && <span className="block text-xs text-danger" data-keep-visible>{secErr}</span>}
          </span>
          <ChevronDown className={`mt-0.5 h-4 w-4 shrink-0 text-muted transition-transform ${open ? '' : '-rotate-90'}`} aria-hidden="true" />
        </button>
        {open && <div className="space-y-2 border-t border-border p-2.5">{body}{draft && id !== 'limits' && typed && <button type="button" onClick={() => p.setSection(ORDER[n])} className="text-xs font-medium text-primary hover:underline" data-testid={`fb-next-${id}`}>{t('fx.next', { n: n + 1 })}</button>}</div>}
      </div>
    );
  };
  useEffect(() => { root.current?.querySelector(`[data-section="${p.section}"]`)?.scrollIntoView?.({ block: 'nearest', behavior: 'smooth' }); }, [p.section]);

  const trigOptions = [
    ...(draft && p.onPickOld ? [{ value: 'sensitive_dml', label: t('flows.trig.sensitive_dml.label') }] : []),
    ...TRIGGER_ORDER.filter((k) => k !== 'sensitive_dml').map((k) => cat.triggers.find((x) => x.type === k)).filter((x): x is NonNullable<typeof x> => !!x).map((x) => ({ value: x.type, label: pickLoc(loc, x.label, x.label_en) })),
  ];
  const lim = cat.limits;
  const limField = (k: 'max_actions_per_run' | 'max_automatic_per_day' | 'runs_per_hour' | 'daily_token_budget') => (
    <label key={k} className="block space-y-0.5">
      <span className="text-xs text-foreground">{t(`fx.limit.${k}`)}</span>
      <input type="number" min={1} max={lim.ceilings[k]} className={IN} data-testid={`fb-limit-${k}`} value={def.limits[k] ?? ''} placeholder={String(lim.defaults[k] ?? '')}
        onChange={(e) => setDef((d) => ({ ...d, limits: { ...d.limits, [k]: e.target.value === '' ? undefined : Number(e.target.value) } }))} />
    </label>
  );
  const summaryText = val && val.valid && val.summary ? pickLoc(loc, val.summary.tr, val.summary.en) : flow ? pickLoc(loc, flow.summary.tr, flow.summary.en) : '';
  const stateLine = flow?.state === 'invalid' ? pickLoc(loc, flow.invalid_reason?.tr ?? '', flow.invalid_reason?.en) : '';
  
  return (
    <aside ref={root} className="flex min-h-0 w-full shrink-0 flex-col rounded-md border border-border bg-surface md:w-[380px]" data-testid="flow-builder" aria-label={t('fx.panel')}>
      <div className="flex shrink-0 items-center gap-2 border-b border-border px-3 py-2">
        <input className={`${IN} flex-1 font-medium`} aria-label={t('fx.name')} value={loc === 'en' ? value.name_en ?? '' : value.name} placeholder={loc === 'en' ? value.name || t('fx.name') : value.name_en || t('fx.name')} disabled={readOnly} maxLength={120} onChange={(e) => p.onChange((v) => (loc === 'en' ? { ...v, name_en: e.target.value } : { ...v, name: e.target.value }))} data-testid="fb-name" />
        {flow && canAdmin && <Switch checked={flow.enabled} onChange={(b) => void setEnabled(b)} label={t('fx.enabled')} testId="fb-enabled" />}
        <Btn size="sm" variant="ghost" onClick={p.onClose} title={t('fx.close')} testId="fb-close"><X className="h-4 w-4" aria-label={t('fx.close')} /></Btn>
      </div>
      <div className="min-h-0 min-w-0 flex-1 space-y-2 overflow-y-auto overflow-x-hidden p-3">
        {(p.aiDraft || (p.draftNotes ?? []).length > 0) && (
          <div role="status" className="space-y-1 rounded-md border border-primary bg-primary/10 p-2 text-xs text-foreground" data-testid={p.aiDraft ? 'fb-ai-bar' : 'fb-draft-notes'}>
            {p.aiDraft && <p className="font-medium">{t('fx.ai.bar')}</p>}
            {(p.draftNotes ?? []).map((n, i) => <p key={i} className="text-muted">{n}</p>)}
          </div>
        )}
        {stateLine && <p role="alert" className="rounded-md border border-danger p-2 text-xs text-danger" data-keep-visible data-testid="fb-invalid">{t('fx.invalid')} {stateLine}</p>}
        {stale && (
          <div role="alert" className="flex flex-wrap items-center gap-2 rounded-md border border-warning p-2 text-xs text-foreground" data-keep-visible data-testid="fb-stale">
            <span className="flex-1">{t('fx.stale')}</span><Btn size="sm" variant="secondary" onClick={() => { setStale(false); p.onDiscard(); p.onReload(); }} testId="fb-stale-reload">{t('fx.reload')}</Btn>
          </div>
        )}
        {flow && flow.state === 'error' && <p role="alert" className="text-xs text-danger" data-keep-visible data-testid="fb-error-state">{t('fx.errorState', { n: flow.consecutive_failures })}{flow.last_run?.error ? ` ${pickLoc(loc, flow.last_run.error, flow.last_run.error_en)}` : ''}</p>}
        {flow && !draft && aState === 'can_enable' && (
          <div className="flex flex-wrap items-center gap-2 rounded-md border border-success p-2 text-xs text-foreground" role="status" data-keep-visible data-testid="fb-auto-ready">
            <span className="flex-1">{t('fx.auto.ready')}</span>{canAdmin && <Btn size="sm" variant="primary" onClick={openAuto} testId="fb-auto-open">{t('fx.auto.enable')}</Btn>}
          </div>
        )}
        {flow && aState === 'needs_preview' && <p className="text-xs text-muted" data-keep-visible data-testid="fb-auto-needs">{t('fx.auto.needsPreview')}</p>}
        {flow && aState === 'active' && <p className="text-xs text-foreground" data-keep-visible data-testid="fb-auto-active">{t('fx.auto.active', { by: flow.automatic_enabled_by ?? '—', at: flow.automatic_enabled_at ? fmtTime(flow.automatic_enabled_at) : '—' })}{canAdmin && <button type="button" onClick={openAuto} className="ml-2 font-medium text-primary hover:underline">{t('fx.auto.change')}</button>}</p>}
        {clears && p.dirty && <p role="alert" className="text-xs text-warning" data-keep-visible data-testid="fb-clears">{t('fx.auto.clears')}</p>}
        {lastDown > 0 && !p.dirty && <p role="status" className="text-xs text-warning" data-keep-visible data-testid="fb-downgraded">{t('fx.auto.cleared')}</p>}

        {(summaryText || valBusy) && (
          <div className="rounded-md border border-border bg-surface-2 p-2" data-testid="fb-summary">
            <p className="text-xs font-medium text-foreground">{t('fx.summaryTitle')}</p>
            <p className="text-xs text-foreground">{summaryText || t('fx.summaryChecking')}</p>
          </div>
        )}
        {valOff && canAdmin && <p className="text-xs text-muted" data-keep-visible data-testid="fb-val-off">{t('fx.validateOff')}</p>}
        {err && !err.where && <p role="alert" className="text-xs text-danger" data-testid="fb-err">{err.message}</p>}

        <fieldset disabled={readOnly} className="min-w-0 space-y-2">
          {wrap('t', 1, (
            <>
              <label className="block space-y-0.5"><span className="text-xs text-muted">{t('fx.when')}</span>
                <Select ariaLabel={t('fx.when')} testId="fb-trigger" disabled={!draft} value={def.trigger.type}
                  onChange={(v) => {
                    if (v === 'sensitive_dml') { p.onPickOld?.('sensitive_dml'); return; }
                    p.onChange((x) => ({ ...x, def: { ...newDef(cat, v), limits: x.def.limits } }));
                    p.setSection(v === 'alert_opened' || v === 'sensitive_fp_queued' || v === 'ticket_replied' ? 'steps' : 'steps');
                  }}
                  options={[{ value: '', label: t('flows.set.whenPick') }, ...trigOptions]} />
              </label>
              {typed && def.trigger.type === 'alert_opened' && p.onPickOld && (
                <button type="button" onClick={() => p.onPickOld?.('alert_intent')} className="text-xs font-medium text-primary hover:underline" data-testid="fb-pick-intent">{t('fx.intent.use')}</button>
              )}
              {typed && <FilterEditor cat={cat} def={def} setDef={setDef} kinds={cat.alert_kinds ?? []} />}
              {draft && !typed && cat.triggers.some((x) => x.type === 'sensitive_fp_queued') && (
                <button type="button" onClick={() => { const tpl = sensitiveTemplate(cat, BOTH); p.onChange(() => ({ name: tpl.name, name_en: tpl.name_en, def: tpl.def })); p.setSection('results'); }} data-testid="fb-template-sensitive"
                  className="w-full whitespace-normal break-words rounded-md border border-border-strong bg-surface-2 px-2.5 py-1.5 text-left text-xs font-medium text-foreground hover:bg-surface">{t('fx.template.sensitive')}</button>
              )}
              {def.trigger.type === 'sensitive_fp_queued' && <p className="flex items-center gap-1 text-xs text-muted" data-keep-visible>{t('fx.sens.fields')}<InfoHint text={t('fx.sens.fieldsHint')} side="top" /></p>}
            </>
          ))}
          {wrap('steps', 2, (
            <>
              <StepsEditor def={def} cat={cat} setDef={setDef} agents={p.agents} providers={p.providers} groups={p.groups} err={err} notes={notes} branchAuto={branchAuto} focusBranch={p.focusBranch} autoLocal={autoLocal} setFocus={p.setFocusBranch} />
            </>
          ))}
          {wrap('results', 3, <BranchesEditor def={def} cat={cat} setDef={setDef} agents={p.agents} providers={p.providers} groups={p.groups} err={err} notes={notes} branchAuto={branchAuto} focusBranch={p.focusBranch} autoLocal={autoLocal} setFocus={p.setFocusBranch} />)}
          {wrap('limits', 4, (
            <div className="space-y-1.5" data-testid="fb-limits">
              {limField('max_actions_per_run')}{limField('max_automatic_per_day')}{limField('runs_per_hour')}{limField('daily_token_budget')}
              <p className="text-xs text-muted" data-keep-visible>{t('fx.limit.overflow')}</p>
              {err?.where?.section === 'limits' && <p role="alert" className="text-xs text-danger">{err.message}</p>}
            </div>
          ))}
        </fieldset>
        {flow && (
          <p className="text-xs text-muted" data-testid="fb-meta">{t('fx.meta', { by: flow.updated_by || flow.created_by || '—', at: fmtTime(flow.updated_at) })}</p>
        )}
      </div>

      <div className="shrink-0 space-y-1.5 border-t border-border bg-surface px-3 py-2" data-testid="fb-foot">
        {p.previewing && <p role="status" className="text-xs text-muted" data-testid="fb-try-progress">{t('fx.try.progress', { n: p.previewing.id, status: t(`orch.runs.result.${p.previewing.status}`) })}</p>}
        {msg && <p role="status" className="text-xs text-muted" data-testid="fb-msg">{msg}</p>}
        {canAdmin && saveWhy && <p role="alert" className="text-xs text-danger" data-keep-visible data-testid="fb-save-why">{saveWhy}</p>}
        <div className="flex flex-wrap gap-2">
          {canAdmin && <Btn variant="primary" size="sm" loading={busy || p.busy} disabled={invalid || valBusy || (!draft && !p.dirty)} onClick={() => void save()} testId="fb-save">{t('fx.save')}</Btn>}
          {canAdmin && <Btn variant="secondary" size="sm" onClick={p.onDiscard} testId="fb-cancel">{t('fx.cancel')}</Btn>}
          {flow && p.canAct && <Btn variant="secondary" size="sm" disabled={p.dirty || busy || !!p.previewing || flow.state === 'invalid'} title={p.dirty ? t('fx.try.saveFirst') : p.previewing ? t('fx.try.busy') : undefined} onClick={() => void tryIt()} testId="fb-try"><Play className="h-3.5 w-3.5" aria-hidden="true" />{t('fx.tryBtn')}</Btn>}
          {flow && canAdmin && <Btn variant="secondary" size="sm" disabled={p.dirty || busy || flow.state === 'invalid'} title={p.dirty ? t('fx.try.saveFirst') : undefined} onClick={() => void runNow()} testId="fb-run-now">{t('fx.runNowBtn')}</Btn>}
          {flow && canAdmin && <Btn variant="danger" size="sm" onClick={() => void remove()} testId="fb-delete">{t('fx.deleteBtn')}</Btn>}
        </div>
      </div>

      <Modal open={autoOpen} onClose={() => setAutoOpen(false)} title={t('fx.auto.title')}
        footer={<><Btn variant="secondary" onClick={() => setAutoOpen(false)}>{t('fx.cancel')}</Btn><Btn variant="danger" loading={busy} disabled={autoDelta().enable.length + autoDelta().disable.length === 0} onClick={() => void confirmAuto()} testId="fb-auto-confirm">{t('fx.auto.go')}</Btn></>}>
        <div className="space-y-2 text-sm text-foreground" data-keep-visible data-testid="fb-auto-body">
          <ul className="list-disc space-y-1 pl-5">
            <li>{t('fx.auto.b1')}</li>
            <li>{t('fx.auto.b2', { n: clean.limits.max_automatic_per_day ?? lim.defaults.max_automatic_per_day ?? 0 })}</li>
            <li>{t('fx.auto.b3')}</li>
            <li>{t('fx.auto.b4')}</li>
          </ul>
          <fieldset className="space-y-1">
            <legend className="text-xs font-medium text-muted">{t('fx.auto.which')}</legend>
            {eligibleBr().map((b) => {
              const i = branchesOf(flow?.definition ?? def).indexOf(b);
              const ba = branchAuto.get(i);
              return (
                <label key={idOf(b)} className="flex cursor-pointer items-start gap-2 text-sm" data-testid="fb-auto-branch">
                  <input type="checkbox" className="mt-1" checked={pickB.includes(idOf(b))} onChange={() => setPickB((x) => (x.includes(idOf(b)) ? x.filter((y) => y !== idOf(b)) : [...x, idOf(b)]))} />
                  <span>{pickLoc(loc, b.label, b.label_en)}<span className="block text-xs text-muted">{ba ? (ba.matched ? t('fx.auto.matched') : t('fx.auto.notMatched')) : ''}</span></span>
                </label>
              );
            })}
          </fieldset>
          {autoErr && <p role="alert" className="text-sm text-danger" data-testid="fb-auto-err">{autoErr}</p>}
        </div>
      </Modal>
      {confirmEl}
    </aside>
  );
}
