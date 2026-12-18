// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Orchestration -> Flows: the real screen. Automations are the rule-backed ones (/api/v1/automations), every agent (/api/v1/agents) shown as an
// automation with one agent step, and the product's own AI jobs (adapters) read-only. The canvas draws the selected flow (or all of them), the
// right-hand panel edits it through the existing endpoints; recent runs sit under the canvas. Everything refreshes every 30 s (paused while the
// tab is hidden). URL: ?view=agents, ?agent=<id>, ?rule=<id>, ?runs=1.

import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import Link from 'next/link';
import { useRouter, useSearchParams } from 'next/navigation';
import { ArrowLeft, Bot, ChevronDown, Copy, PenLine, Plus, Settings2, Workflow } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useAuth } from '@/lib/auth';
import { useCapabilities } from '@/lib/capabilities';
import { canonicalRole } from '@/lib/nav';
import { replaceUrl } from '@/lib/urlState';
import { useToast } from '@/components/ui/Toast';
import { useConfirm } from '@/components/ui/ConfirmModal';
import EmptyState from '@/components/ui/EmptyState';
import StatusBadge from '@/components/ui/StatusBadge';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import { Btn, BtnLink, ErrorBox, Modal, apiCall, apiCallRaw, fmtTime, useApi } from '@/components/assurance/shared';
import { AGENTS_URL, announceOrchChanged, locError, ORCH_CHANGED, type AgentRun, type AgentView, type AgentsResp } from '@/components/agents/types';
import { automaticTools, previewOutcome, toolLabel as agentToolLabel, type ProviderOpt } from '@/components/agents/agentFlow';
import ChatMarkdown from '@/components/assistant/ChatMarkdown';
import { type AutoListResp, type AutoMode, type DefaultsResp, type PreviewResp, type SampleResp } from '@/components/automation/types';
import type { RunRow } from '@/components/orchestration/types';
import FlowGraph from './FlowGraph';
import AgentsScreen, { type AgentPrefill } from './AgentsScreen';
import { BOTH } from './FlowBuilderParts';
import FlowRuns, { FlowRunsAll } from './FlowRuns';
import PreviewPeopleModal from './PreviewPeopleModal';
import FlowBuilder, { type BSection, type BuilderValue } from './FlowBuilder';
import FlowRunModal from './FlowRunModal';
import AiDraftDialog from './AiDraftDialog';
import { withStats, type RunStats } from './realFlows';
import { FLOWS_URL, agentKeyMap, agentToFlowDraft, copyEngineDef, copyNames, sensitiveTemplate, engineRunCounts, flowSpecId, flowToSpec, newDef, runToRow, type ECatalog, type EFlow, type EFlowsResp, type ERun } from './flowsEngine';
import FlowSettings, { progress, type FlowMeta, type SectionId } from './FlowSettings';
import { buildFlowGraph, buildMapGraph, extentW, mapIds, readySteps } from './flowModel';
import { DEFAULT_CFG, type AgentDef, type FlowSpec, type Mode } from './catalog';
import { agentFlowId, buildFlows, ruleBody, ruleCreateBody, ruleFlowId, toolsOf, triggerOf } from './realFlows';

const clone = <T,>(x: T): T => JSON.parse(JSON.stringify(x)) as T;
let uid = 0;
const nid = () => `n${++uid}`;

type View = 'auto' | 'agents';
interface ModeAsk { flowId: string; mode: Mode; needPreview?: boolean; numbers?: Record<string, number | string>; agentPreview?: { automatic_tools?: string[]; at?: string; run_id?: number; summary?: string } }

export default function FlowsScreen() {
  const { t } = useI18n();
  const { capabilities, hasCapability } = useCapabilities();
  if (capabilities && !hasCapability('orchestration')) {
    return <EmptyState icon={Workflow} title={t('automation.locked.title')} description={t('automation.locked.desc')} />;
  }
  return <FlowsBody />;
}

function FlowsBody() {
  const { t, locale } = useI18n();
  const loc = locale === 'en' ? 'en' : 'tr';
  const { user } = useAuth();
  const role = canonicalRole(user?.role);
  const canAdmin = role === 'admin';
  const canAct = role === 'admin' || role === 'analyst' || role === 'dba';
  const toast = useToast();
  const [ask, confirmEl] = useConfirm();
  const sp = useSearchParams();
  const router = useRouter();
  // The needs-mapping list moved to Tickets: an old link (?view=mapping, or ?sub=mapping carried from the old Automations tab) lands there.
  const toMapping = sp.get('view') === 'mapping' || sp.get('sub') === 'mapping';
  useEffect(() => { if (toMapping) router.replace('/assurance/tickets?view=mapping'); }, [toMapping, router]);

  const autoApi = useApi<AutoListResp>('/api/v1/automations', 30000);
  const agentsApi = useApi<AgentsResp>(AGENTS_URL, 30000);
  const runsApi = useApi<{ runs: RunRow[] }>('/api/v1/agents/runs?limit=200', 30000);
  // Server-side 7-day numbers and "last ran" (an older server answers 404: the screen then counts from the newest rows and claims nothing about "never ran").
  const statsApi = useApi<RunStats>('/api/v1/agents/runs/stats?days=7', 30000);
  const stats = statsApi.data ?? null;
  const defsApi = useApi<DefaultsResp>('/api/v1/automations/defaults');
  const provApi = useApi<{ providers: ProviderOpt[] }>(canAdmin ? '/api/v1/analysis/assistant/providers' : null);
  // Flows engine (server 2.0.139): a server without these endpoints answers 404/501, then the screen is exactly the old one (no new triggers).
  const flowsApi = useApi<EFlowsResp>(FLOWS_URL, 30000);
  const catApi = useApi<ECatalog>(`${FLOWS_URL}/catalog`);
  const eRunsApi = useApi<{ runs: ERun[] }>(flowsApi.data ? `${FLOWS_URL}/runs?limit=100` : null, 30000);
  const { reload: reloadAuto } = autoApi;
  const { reload: reloadAgents } = agentsApi;
  const { reload: reloadRuns } = runsApi;
  const { reload: reloadStats } = statsApi;
  const { reload: reloadFlows } = flowsApi;
  const { reload: reloadERuns } = eRunsApi;
  const { reload: reloadCat } = catApi;
  const cat = catApi.data;
  const reloadAll = useCallback(() => { void reloadAuto(); void reloadAgents(); void reloadRuns(); void reloadStats(); void reloadFlows(); void reloadERuns(); if (!cat) void reloadCat(); }, [reloadAuto, reloadAgents, reloadRuns, reloadStats, reloadFlows, reloadERuns, reloadCat, cat]);
  const engineOn = !!flowsApi.data && !!cat;
  useEffect(() => {
    window.addEventListener(ORCH_CHANGED, reloadAll);
    return () => window.removeEventListener(ORCH_CHANGED, reloadAll);
  }, [reloadAll]);

  // While an agent run is queued or running the runs list refreshes every 5 s (the loop picks a run up within about 15 s).
  const eRows = useMemo(() => (eRunsApi.data?.runs ?? []).map(runToRow), [eRunsApi.data]);
  const runs = useMemo(() => [...(runsApi.data?.runs ?? []), ...eRows].sort((a, b) => (b.started_at || '').localeCompare(a.started_at || '')), [runsApi.data, eRows]);
  const live = runs.some((r) => r.result === 'queued' || r.result === 'running');
  useEffect(() => {
    if (!live) return undefined;
    const id = window.setInterval(() => { if (!document.hidden) { void reloadRuns(); void reloadERuns(); } }, 5000);
    return () => window.clearInterval(id);
  }, [live, reloadRuns, reloadERuns]);

  const view: View = sp.get('view') === 'agents' ? 'agents' : 'auto';
  const [drafts, setDrafts] = useState<FlowSpec[]>([]);
  // Flows engine: unsaved new flows (also AI drafts) and unsaved edits of saved ones, both as the builder's value.
  interface EngDraft { id: string; value: BuilderValue; ai?: boolean; notes?: string[] }
  const [engDrafts, setEngDrafts] = useState<EngDraft[]>([]);
  // "Copy": a new-agent form to open prefilled, and the dialog that explains a copy that cannot become an engine flow.
  const [prefill, setPrefill] = useState<AgentPrefill | null>(null);
  const [copyDlg, setCopyDlg] = useState<{ why: 'trigger' | 'engine' | 'adapter'; sensitive?: boolean } | null>(null);
  const [engEdits, setEngEdits] = useState<Record<string, BuilderValue>>({});
  const [bsec, setBsec] = useState<BSection | ''>('t');
  const [focusB, setFocusB] = useState(-1);
  const [aiOpen, setAiOpen] = useState(false);
  const [runOpen, setRunOpen] = useState(0);
  const [edits, setEdits] = useState<Record<string, FlowSpec>>({});
  const [sel, setSel] = useState('');
  const [panel, setPanel] = useState(false);
  const [sec, setSec] = useState<SectionId | ''>('t');
  const [focus, setFocus] = useState('');
  const [selNode, setSelNode] = useState('');
  const [offOpen, setOffOpen] = useState(false);
  const [msg, setMsg] = useState('');
  const [busy, setBusy] = useState(false);
  const [modeAsk, setModeAsk] = useState<ModeAsk | null>(null);
  // Focus goes back to the button that opened the confirm dialog (Save), after Esc, Cancel or Confirm. The opener is taken at the click: by the time the
  // dialog opens the Save button is busy (disabled) and the browser has already dropped the focus to the page body.
  const modeOpener = useRef<HTMLElement | null>(null);
  const modeWasOpen = useRef(false);
  useEffect(() => {
    const open = !!modeAsk;
    const wasOpen = modeWasOpen.current;
    modeWasOpen.current = open;
    if (!wasOpen || open) return undefined;
    const timer = window.setTimeout(() => {
      const o = modeOpener.current;
      const usable = o && o.isConnected && !(o as HTMLButtonElement).disabled ? o : null;
      (usable ?? document.querySelector<HTMLElement>('[data-testid="flow-save"]:not(:disabled)') ?? document.querySelector<HTMLElement>('[data-testid="flow-row"][aria-current="true"]'))?.focus();
    }, 80);
    return () => window.clearTimeout(timer);
  }, [modeAsk]);
  const [tryRes, setTryRes] = useState<React.ReactNode>(null);
  const [pulses, setPulses] = useState<Record<string, { seq: number; fail: boolean }>>({});
  const seen = useRef<Set<string> | null>(null);
  const seq = useRef(0);

  const base = useMemo(() => buildFlows(autoApi.data?.rules ?? [], agentsApi.data, runsApi.data?.runs ?? [], loc, stats), [autoApi.data, agentsApi.data, runsApi.data, loc, stats]);
  // Server flows (engine) as flow specs; an unsaved edit is drawn live. Unsaved new engine flows follow as drafts.
  const engine = useMemo(() => {
    const out = { flows: [] as FlowSpec[], agents: [] as AgentDef[], drafts: [] as FlowSpec[] };
    if (!flowsApi.data || !cat) return out;
    const keys = agentKeyMap(agentsApi.data?.agents ?? []);
    const counts = engineRunCounts(eRunsApi.data?.runs ?? []);
    for (const f of flowsApi.data.flows) {
      const ev = engEdits[flowSpecId(f.id)];
      const r = flowToSpec(ev ? { ...f, name: ev.name || f.name, name_en: ev.name_en ?? f.name_en, definition: ev.def } : f, cat, keys, base.agents, loc, t, provApi.data?.providers ?? []);
      const c = counts[r.spec.id];
      out.flows.push(withStats(r.spec, stats, c));
      out.agents.push(...r.agents);
    }
    for (const d of engDrafts) {
      const pseudo: EFlow = { id: 0, key: '', name: d.value.name || d.value.name_en || t('flows.new'), name_en: d.value.name_en, enabled: true, definition: d.value.def, definition_version: 0, definition_changed_at: '', consecutive_failures: 0, created_by: '', updated_by: '', created_at: '', updated_at: '', state: 'enabled', preview_ok: false, summary: { tr: '', en: '' }, branch_notes: [], automatic_branches: [], agent_refs: [] };
      const r = flowToSpec(pseudo, cat, keys, base.agents, loc, t, provApi.data?.providers ?? []);
      out.drafts.push({ ...r.spec, id: d.id, draft: true, src: undefined });
      out.agents.push(...r.agents.map((a) => ({ ...a, key: a.key.replace(/^fa0:/, `fa${d.id}:`) })));
      const last = out.drafts[out.drafts.length - 1];
      last.chain = last.chain.map((s) => ({ ...s, agent: s.agent?.replace(/^fa0:/, `fa${d.id}:`) }));
    }
    return out;
  }, [flowsApi.data, cat, agentsApi.data, eRunsApi.data, engEdits, engDrafts, base.agents, loc, t, stats]);
  const built = useMemo(() => ({ flows: [...base.flows, ...engine.flows], agents: [...base.agents, ...engine.agents] }), [base, engine]);
  // Server flows with the user's unsaved edits laid over them, then new drafts.
  const flows = useMemo(() => [...built.flows.map((f) => edits[f.id] ?? f), ...drafts, ...engine.drafts], [built.flows, edits, drafts, engine.drafts]);
  const agentDefs = built.agents;
  const flow = flows.find((f) => f.id === sel) ?? null;
  // The open automation's own runs come from the server filtered by owner (the shared list holds only the newest 200 rows of everything).
  const oneUrl = flow && !flow.draft && flow.src ? (flow.src.kind === 'rule' ? `/api/v1/agents/runs?rule=${flow.src.id}&limit=100` : flow.src.kind === 'agent' ? `/api/v1/agents/runs?agent=${flow.src.id}&limit=100` : flow.src.kind === 'flow' ? `${FLOWS_URL}/runs?flow=${flow.src.id}&limit=100` : null) : null;
  const oneApi = useApi<{ runs: (RunRow | ERun)[] }>(oneUrl, 30000);
  const { reload: reloadOne } = oneApi;
  const oneRows = useMemo<RunRow[] | null>(() => (oneApi.data && flow?.src ? (flow.src.kind === 'flow' ? (oneApi.data.runs as ERun[]).map(runToRow) : (oneApi.data.runs as RunRow[])) : null), [oneApi.data, flow?.src]);
  // All-automations panel: a kind filter is answered by the server (the newest 200 rows would hold no agent run at all).
  const [allKind, setAllKind] = useState('');
  const kindApi = useApi<{ runs: RunRow[] }>(allKind === 'agent' || allKind === 'rule' ? `/api/v1/agents/runs?kind=${allKind}&limit=200` : null, 30000);
  const allRows = allKind && kindApi.data ? kindApi.data.runs : runs;
  // The open flow is drawn left to right when the canvas is wide enough for it at 0.8 zoom, otherwise top to bottom (settings panel open).
  const [canvasW, setCanvasW] = useState(0);
  const canvasEl = useRef<HTMLDivElement | null>(null);
  const canvasRef = useCallback((el: HTMLDivElement | null) => {
    canvasEl.current = el;
    roRef.current?.disconnect();
    if (!el) return;
    roRef.current = new ResizeObserver(() => setCanvasW(el.clientWidth));
    roRef.current.observe(el);
    setCanvasW(el.clientWidth);
  }, []);
  const roRef = useRef<ResizeObserver | null>(null);
  const graph = useMemo(() => {
    if (!flow) return buildMapGraph(built.flows.filter((f) => f.enabled), agentDefs, t);
    const h = buildFlowGraph(flow, agentDefs, t);
    return canvasW > 0 && canvasW < extentW(h) * 0.8 + 40 ? buildFlowGraph(flow, agentDefs, t, true) : h;
  }, [flow, built.flows, agentDefs, t, canvasW]);
  const meta = useMemo<FlowMeta>(() => {
    const am = agentsApi.data;
    const groups = (defsApi.data?.groups ?? []).map((g) => ({ id: g.id, label: loc === 'en' && g.name_en ? g.name_en : g.name }));
    const kinds = (defsApi.data?.alert_kinds ?? []).map((k) => ({ id: k.kind, label: k.label[loc] || k.label.tr }));
    const agentKinds = (am?.alert_kinds ?? []).map((k) => ({ id: k, label: k }));
    return {
      tools: am?.tools ?? [],
      agentMeta: { tools: am?.tools ?? [], readRoles: am?.read_roles ?? ['auditor'], ceilings: am?.limits?.ceilings, providers: provApi.data?.providers ?? [] },
      groups, alertKinds: kinds.length ? kinds : agentKinds,
      notices: { noMail: autoApi.data ? !autoApi.data.mail_configured : false, noChanges: autoApi.data ? !autoApi.data.changes_available : false, needsMapping: autoApi.data?.needs_mapping ?? 0 },
      automaticAllow: am?.automatic_allow_list ?? [],
      available: am?.availability?.available !== false, ceilings: am?.limits?.ceilings, intentDayCap: defsApi.data?.intent_global_day_cap,
    };
  }, [agentsApi.data, defsApi.data, provApi.data, autoApi.data, loc]);

  // Live: a run that is new since the last poll and did something makes its flow pulse (trigger -> steps -> result).
  useEffect(() => {
    if (!runsApi.data) return;
    const ids = new Set(runs.map((r) => `${r.kind}:${r.run_id}`));
    const prev = seen.current;
    seen.current = ids;
    if (!prev) return;
    const timers: number[] = [];
    for (const r of runs) {
      if (prev.has(`${r.kind}:${r.run_id}`)) continue;
      if (!(r.proposals > 0 || (r.counts?.activities ?? 0) > 0 || (r.kind === 'flow' && r.result === 'done'))) continue;
      const f = built.flows.find((x) => x.id === (r.kind === 'rule' ? ruleFlowId(r.owner_id) : r.kind === 'flow' ? flowSpecId(r.owner_id) : agentFlowId(r.owner_id)));
      const res = f?.results[0];
      if (!f || !res) continue;
      const m = mapIds(f, res.id, res.action ?? '');
      const fail = r.result === 'failed';
      const steps = readySteps(f).map((_, i) => `w${i}`);
      const fire = (nodes: string[], at: number) => timers.push(window.setTimeout(() => {
        const s = ++seq.current;
        setPulses((p) => { const n = { ...p }; for (const i of nodes) n[i] = { seq: s, fail }; return n; });
        timers.push(window.setTimeout(() => setPulses((p) => { const n = { ...p }; for (const i of nodes) if (n[i]?.seq === s) delete n[i]; return n; }), 1100));
      }, at));
      fire(['t', m.trig], 0);
      steps.forEach((id, i) => fire([id, ...(m.steps[i] ? [m.steps[i]] : [])], 500 + i * 200));
      fire([`r:${res.id}`, m.sink], 1300);
    }
    return () => timers.forEach((x) => window.clearTimeout(x));
  }, [runs, runsApi.data, built.flows]);

  const urlSet = (kv: Record<string, string | null>) => {
    const p = new URLSearchParams(window.location.search);
    for (const [k, v] of Object.entries(kv)) { if (v) p.set(k, v); else p.delete(k); }
    replaceUrl(`${window.location.pathname}?${p.toString()}`);
  };

  const choose = useCallback((id: string) => {
    setSel(id); setSelNode(''); setMsg(''); setFocus(''); setSec('t'); setTryRes(null); setPanel(!!id);
    urlSet({ rule: id.startsWith('r:') ? id.slice(2) : null, agent: id.startsWith('a:') ? id.slice(2) : null, flow: id.startsWith('f:') ? id.slice(2) : null });
  }, []);
  // Deep links: ?rule=N opens that automation (also a disabled one), ?agent=N that agent's flow.
  const deep = useRef('');
  useEffect(() => {
    if (!autoApi.data || !agentsApi.data) return;
    const key = `${sp.get('rule') || ''}|${sp.get('agent') || ''}|${sp.get('flow') || ''}|${flowsApi.data ? 1 : 0}`;
    if (deep.current === key) return;
    deep.current = key;
    const r = Number(sp.get('rule')) || 0, a = Number(sp.get('agent')) || 0, fl = Number(sp.get('flow')) || 0;
    if (fl && built.flows.some((f) => f.id === flowSpecId(fl))) return choose(flowSpecId(fl));
    if (r && built.flows.some((f) => f.id === ruleFlowId(r))) choose(ruleFlowId(r));
    else if (a && built.flows.some((f) => f.id === agentFlowId(a))) { urlSet({ view: null }); choose(agentFlowId(a)); } // an old ?tab=agents&agent=N link arrives with view=agents: the agent opens on the map
  }, [sp, autoApi.data, agentsApi.data, flowsApi.data, built.flows, choose]);
  // A link to the all-runs panel (?runs=1, also an old ?tab=runs) while an automation is open closes it, so the panel shows.
  const runsLink = sp.get('runs') === '1';
  useEffect(() => { if (runsLink && sel) choose(''); // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [runsLink]);
  // ?run=N (Decision Center link) opens that flow run.
  useEffect(() => { const n = Number(sp.get('run')) || 0; if (n && sp.get('tab') !== 'runs') setRunOpen(n); }, [sp]);

  const patch = (id: string, fn: (f: FlowSpec) => FlowSpec) => {
    const draft = drafts.some((d) => d.id === id);
    if (draft) return setDrafts((ds) => ds.map((d) => (d.id === id ? fn(d) : d)));
    const base = edits[id] ?? built.flows.find((f) => f.id === id);
    if (base) setEdits((e) => ({ ...e, [id]: fn(base) }));
  };
  const dirty = flow ? !!edits[flow.id] : false;

  // Old-source drafts the "When?" list can hand over to (activity rule, alert intent question): same draft the old panel built.
  const oldDraft = (id: string, key: 'sensitive_dml' | 'alert_intent'): FlowSpec => ({
    id, name: t('flows.new'), enabled: true, draft: true, backing: 'rule', cfg: clone(DEFAULT_CFG), runs7: 0, errs7: 0, samples: [],
    trigger: { key: key === 'alert_intent' ? 'alert' : 'sensitive_dml', opts: {} },
    chain: key === 'alert_intent' ? [{ id: 'skip', type: 'rule', rule: 'skip' }, { id: 'limits', type: 'rule', rule: 'limits' }] : [{ id: 'skip', type: 'rule', rule: 'skip' }, { id: 'time', type: 'rule', rule: 'time' }, { id: 'changes', type: 'rule', rule: 'changes' }, { id: 'limits', type: 'rule', rule: 'limits' }],
    results: [{ id: 'a', action: 'open_person_tickets', mode: 'preview' }],
    agentTrigger: key === 'alert_intent' ? { type: 'alert_opened' } : undefined,
  });
  const pickOld = (key: 'sensitive_dml' | 'alert_intent') => {
    const id = sel;
    setEngDrafts((ds) => ds.filter((d) => d.id !== id));
    setDrafts((ds) => [...ds, oldDraft(id, key)]);
    setSec('t');
  };
  const newFlow = () => {
    const id = nid();
    if (cat && flowsApi.data) {
      setEngDrafts((ds) => [...ds, { id, value: { name: '', def: newDef(cat, '') } }]); // empty names: the typed one is saved as the Turkish name too (never an English placeholder)
      choose(id);
      setBsec('t');
      return;
    }
    setDrafts((ds) => [...ds, { id, name: t('flows.new'), enabled: true, draft: true, chain: [], results: [], runs7: 0, errs7: 0, samples: [], cfg: clone(DEFAULT_CFG) }]);
    choose(id);
  };

  // Copy of the open automation as an unsaved draft: nothing is saved until Save, a saved copy starts disabled and never automatic.
  const copyAsAgent = () => {
    const f = flow;
    if (!f) return;
    const names = copyNames(f.name, f.ag?.name_en, BOTH);
    const isAd = f.src?.kind === 'adapter';
    const tr = f.agentTrigger ?? { type: 'schedule' as const, kind: 'daily' as const, hour: 8, minute: 0 };
    // The daily briefing reads the security dashboard, threat signals and open alerts (briefing_facts.go collectFacts): the matching read tools are preselected.
    const known = new Set((agentsApi.data?.tools ?? []).map((x) => x.name));
    const reads = isAd ? ['security_events', 'threat_signals', 'list_alerts'].filter((x) => known.has(x)) : f.ag?.reads ?? [];
    const writes = (f.av?.tools ?? []).filter((x) => !reads.includes(x));
    setPrefill({ nonce: Date.now(), name: names.name, name_en: names.name_en, goal: isAd ? t('fx.copy.adapterGoal') : f.ag?.goal ?? '', goal_en: isAd ? undefined : f.ag?.goal_en, reads, writes, readRole: f.ag?.readRole, trig: tr });
    setCopyDlg(null);
    choose('');
    urlSet({ view: 'agents' });
  };
  const copyFlow = () => {
    const f = flow;
    if (!f) return;
    const id = nid();
    const names = copyNames(f.name, engFlow?.name_en ?? engValue?.name_en, BOTH);
    const kind = f.src?.kind;
    if (engValue && (kind === 'flow' || engDraft)) {
      const c = copyEngineDef(engValue.def, cat);
      setEngDrafts((ds) => [...ds, { id, notes: c.lowered > 0 ? [t('fx.copy.lowered', { n: c.lowered })] : undefined, value: { name: names.name, name_en: names.name_en, def: c.def } }]);
      choose(id); setBsec('t');
      return;
    }
    if (kind === 'agent' && f.av) {
      const r = agentToFlowDraft(cat, f.av as never, BOTH);
      if (!r.ok || !r.def || !flowsApi.data) return setCopyDlg({ why: cat && flowsApi.data ? 'trigger' : 'engine' });
      const notes = [t('fx.copy.agentNote')];
      if (r.unmapped.length) notes.push(t('fx.copy.unmapped', { list: r.unmapped.join(', ') }));
      setEngDrafts((ds) => [...ds, { id, notes, value: { name: names.name, name_en: names.name_en, def: r.def! } }]);
      choose(id); setBsec('t');
      return;
    }
    if (kind === 'adapter') return setCopyDlg({ why: 'adapter', sensitive: /sens|hassas/i.test(`${f.src?.id ?? ''} ${f.name}`) });
    // legacy rule (saved, or an unsaved rule draft): every setting is copied; automatic results are lowered to approval
    const c: FlowSpec = JSON.parse(JSON.stringify(f));
    setDrafts((ds) => [...ds, { ...c, id, name: `${f.name} (${t('fx.copy.suffix')})`, draft: true, backing: 'rule', src: undefined, failing: false, failures: 0, capsWaiting: 0, lastError: undefined, lastAt: undefined, lastStatus: undefined, runs7: 0, errs7: 0, samples: [],
      results: c.results.map((x) => ({ ...x, mode: x.mode === 'automatic' ? 'approval' : x.mode, fail: false })) }]);
    choose(id);
    toast(t('fx.copy.opened'), 'success');
  };
  const copySensitiveTemplate = () => {
    const tpl = sensitiveTemplate(cat, BOTH);
    const id = nid();
    const c = copyEngineDef(tpl.def, cat);
    const names = copyNames(flow?.name ?? tpl.name, undefined, BOTH);
    setEngDrafts((ds) => [...ds, { id, notes: [t('fx.copy.adapterTpl')], value: { name: names.name, name_en: names.name_en, def: c.def } }]);
    setCopyDlg(null);
    choose(id); setBsec('t');
  };

  const aiExamples = [t('fx.ai.ex.flow1'), t('fx.ai.ex.flow2'), t('fx.ai.ex.flow3')];
  const onAiDraft = (d: { definition: BuilderValue['def']; name: string; name_en?: string; notes?: { branch?: number; level: string; tr: string; en: string }[] }) => {
    const id = nid();
    const notes = (d.notes ?? []).map((n) => `${n.branch !== undefined ? `${t('fx.ai.branchN', { n: n.branch + 1 })}: ` : ''}${loc === 'en' ? n.en : n.tr}`);
    setEngDrafts((ds) => [...ds, { id, ai: true, notes, value: { name: d.name || d.name_en || '', name_en: d.name_en, def: d.definition } }]);
    setAiOpen(false);
    choose(id);
    setBsec('results');
  };

  // ---- engine builder wiring ----
  const engFlow: EFlow | null = flow?.src?.kind === 'flow' ? flowsApi.data?.flows.find((x) => x.id === flow.src?.id) ?? null : null;
  const engDraft = engDrafts.find((d) => d.id === sel);
  const engValue: BuilderValue | null = engDraft?.value ?? engEdits[sel] ?? (engFlow ? { name: engFlow.name, name_en: engFlow.name_en, def: engFlow.definition } : null);
  const isEng = !!flow && !!engValue && !!cat;
  const engDirty = !!engDraft || !!engEdits[sel];
  const engChange = (fn: (v: BuilderValue) => BuilderValue) => {
    if (engDraft) setEngDrafts((ds) => ds.map((d) => (d.id === sel ? { ...d, value: fn(d.value) } : d)));
    else if (engFlow) setEngEdits((e) => ({ ...e, [sel]: fn(e[sel] ?? { name: engFlow.name, name_en: engFlow.name_en, def: engFlow.definition }) }));
  };
  const engDiscard = () => {
    if (engDraft) { setEngDrafts((ds) => ds.filter((d) => d.id !== sel)); choose(''); return; }
    setEngEdits((e) => { const n = { ...e }; delete n[sel]; return n; });
  };

  const onFocus = (s: SectionId, row?: string) => {
    if (!flow) return;
    setSec(s); setFocus(row ?? '');
    const done = readySteps(flow);
    if (s === 't') setSelNode(flow.trigger ? 't' : '');
    else if (s === 'steps') { const i = row ? flow.chain.findIndex((x) => x.id === row) : 0; setSelNode(i >= 0 && i < done.length ? `w${i}` : ''); }
    else setSelNode(flow.results.some((r) => r.action) ? `r:${(row ? row.replace(/^r:/, '') : flow.results.find((r) => r.action)?.id) ?? ''}` : '');
  };
  const onNode = (id: string) => {
    if (!flow) { const fid = graph.nodes.find((n) => n.id === id)?.flows[0]; if (fid) choose(fid); return; }
    setPanel(true); setSelNode(id);
    if (isEng) {
      if (id === 't') setBsec('t');
      else if (/^w\d+$/.test(id)) setBsec('steps');
      else if (id.startsWith('r:')) { setBsec('results'); setFocusB(Number(id.replace(/^r:b/, ''))); }
    }
    if (id === 't') { setSec('t'); setFocus(''); return; }
    const w = /^w(\d+)$/.exec(id);
    if (w) { setSec('steps'); setFocus(flow.chain[Number(w[1])]?.id ?? ''); return; }
    if (id.startsWith('r:')) { setSec('results'); setFocus(id); }
  };

  // ---- writes: the existing endpoints, the server's own validation ----
  const isAgent = (f: FlowSpec) => f.backing === 'agent' || f.src?.kind === 'agent';
  const mode0 = (f: FlowSpec): Mode => f.results[0]?.mode ?? 'preview';

  const sendMode = async (f: FlowSpec, mode: Mode, confirm = false): Promise<boolean> => {
    const url = f.src?.kind === 'agent' ? `/api/v1/agents/${f.src.id}` : `/api/v1/automations/${f.src?.id}`;
    const r = await apiCallRaw('PUT', url, { mode, ...(confirm ? { confirm_automatic: true } : {}) });
    if (r.ok) { setModeAsk(null); return true; }
    if (r.status === 409 && r.json?.requires_preview) setModeAsk({ flowId: f.id, mode, needPreview: true });
    else if (r.status === 409 && r.json?.requires_confirm) setModeAsk({ flowId: f.id, mode, numbers: f.src?.kind === 'rule' ? r.json.preview : undefined, agentPreview: f.src?.kind === 'agent' ? r.json.preview : undefined });
    else toast(locError(r.json, locale, r.status), 'error');
    return false;
  };

  const save = async () => {
    if (!flow) return;
    setBusy(true);
    setMsg('');
    const f = flow;
    let ok = true;
    let newId = '';
    if (f.draft) {
      if (isAgent(f)) {
        const ag = f.ag!;
        const body = { name: f.name.trim(), goal: ag.goal.trim(), trigger: triggerOf(f), tools: toolsOf(f, ag.reads), limits: ag.limits, read_role: ag.readRole, model_provider_id: ag.modelProviderId, enabled: false };
        const r = await apiCallRaw('POST', '/api/v1/agents', body);
        if (!r.ok) { ok = false; toast(locError(r.json, locale, r.status), 'error'); } else newId = agentFlowId(r.json.id);
        if (ok && mode0(f) !== 'preview') await sendMode({ ...f, src: { kind: 'agent', id: r.json.id } }, mode0(f));
      } else {
        const r = await apiCall<{ id: number }>('POST', '/api/v1/automations', ruleCreateBody(f));
        if (!r.ok || !r.data) { ok = false; toast(r.error, 'error'); } else newId = ruleFlowId(r.data.id);
        if (ok && mode0(f) !== 'preview') await sendMode({ ...f, src: { kind: 'rule', id: r.data!.id } }, mode0(f));
      }
    } else if (f.src?.kind === 'rule') {
      const r = await apiCall('PUT', `/api/v1/automations/${f.src.id}`, ruleBody(f));
      if (!r.ok) { ok = false; toast(r.error, 'error'); }
    } else if (f.src?.kind === 'agent' && f.ag) {
      const body = { name: f.name, goal: f.ag.goal.trim(), trigger: triggerOf(f), tools: toolsOf(f, f.ag.reads), limits: f.ag.limits, read_role: f.ag.readRole, model_provider_id: f.ag.modelProviderId };
      const r = await apiCallRaw('PUT', `/api/v1/agents/${f.src.id}`, body);
      if (!r.ok) { ok = false; toast(locError(r.json, locale, r.status), 'error'); }
    }
    // The mode of a saved automation changes through its own call (the server asks for a preview and a confirmation before "automatic").
    const orig = built.flows.find((x) => x.id === f.id);
    if (ok && !f.draft && orig && mode0(orig) !== mode0(f)) ok = await sendMode(f, mode0(f));
    setBusy(false);
    if (!ok) return;
    setMsg(f.draft ? t('fx.savedNew') : t('flows.saved'));
    announceOrchChanged();
    setEdits((e) => { const n = { ...e }; delete n[f.id]; return n; });
    if (f.draft) { setDrafts((ds) => ds.filter((d) => d.id !== f.id)); if (newId) { await Promise.all([reloadAuto(), reloadAgents()]); choose(newId); } }
    else reloadAll();
  };

  const cancel = () => {
    if (!flow) return;
    if (flow.draft) { setDrafts((ds) => ds.filter((d) => d.id !== flow.id)); choose(''); return; }
    setEdits((e) => { const n = { ...e }; delete n[flow.id]; return n; });
    setPanel(false); setMsg('');
  };

  const setEnabled = async (b: boolean) => {
    if (!flow?.src || flow.src.kind === 'adapter') return;
    const url = flow.src.kind === 'agent' ? `/api/v1/agents/${flow.src.id}` : `/api/v1/automations/${flow.src.id}`;
    const r = await apiCall('PUT', url, { enabled: b });
    if (!r.ok) toast(r.error, 'error');
    announceOrchChanged();
  };

  const remove = async () => {
    if (!flow?.src || flow.src.kind === 'adapter') return;
    const agent = flow.src.kind === 'agent';
    if (!(await ask({ title: t(agent ? 'orch.agents.detail.deleteTitle' : 'automation.delete.title'), body: t(agent ? 'orch.agents.detail.deleteBody' : 'automation.delete.body'), confirmLabel: t(agent ? 'orch.agents.detail.delete' : 'automation.delete.confirm') }))) return;
    const r = await apiCall('DELETE', agent ? `/api/v1/agents/${flow.src.id}` : `/api/v1/automations/${flow.src.id}`);
    if (!r.ok) return toast(r.error, 'error');
    toast(t(agent ? 'orch.agents.detail.deleted' : 'automation.delete.done', { name: flow.name }), 'success');
    choose('');
    announceOrchChanged();
  };

  const runNow = async () => {
    if (flow?.src?.kind !== 'agent') return;
    setBusy(true);
    const r = await apiCallRaw('POST', `/api/v1/agents/${flow.src.id}/run`, {});
    setBusy(false);
    if (!r.ok) return toast(locError(r.json, locale, r.status), 'error');
    toast(t('orch.agents.detail.queued', { n: r.json?.run_id ?? '' }), 'success');
    reloadAll();
  };

  // "Dene": rules count what the current settings would do (dry run, nothing is sent); agents queue a preview run.
  const [people, setPeople] = useState<{ data: PreviewResp; name: string } | null>(null);
  // "Who would be asked": a preview run of the saved rule (last 24 hours, nothing is sent); the people table opens in a dialog.
  const whoWould = async (f: FlowSpec) => {
    if (f.src?.kind !== 'rule') return;
    setBusy(true);
    const r = await apiCall<PreviewResp>('POST', `/api/v1/automations/${f.src.id}/preview`, {}, 200000);
    setBusy(false);
    if (!r.ok || !r.data) return toast(r.error, 'error');
    setPeople({ data: r.data, name: f.name });
    reloadAll();
  };
  const tryIt = async () => {
    if (!flow) return;
    setBusy(true);
    setTryRes(null);
    if (isAgent(flow)) {
      if (flow.src?.kind !== 'agent') { setBusy(false); return setMsg(t('flows.try.saveFirst')); }
      const r = await apiCallRaw('POST', `/api/v1/agents/${flow.src.id}/preview`, {});
      setMsg(r.ok ? t('orch.agents.detail.queued', { n: r.json?.run_id ?? '' }) : locError(r.json, locale, r.status));
      if (r.ok) reloadAll();
    } else {
      const r = await apiCall<SampleResp>('POST', '/api/v1/automations/preview-config', { config: flow.cfg }, 120000);
      if (!r.ok || !r.data) setMsg(r.error);
      else {
        const d = r.data;
        setTryRes(
          <dl className="grid grid-cols-2 gap-x-3 gap-y-0.5 rounded border border-border bg-surface-2 p-2 text-xs" data-testid="flow-try-result">
            {([['flows.try.activities', d.activities], ['flows.try.excluded', d.excluded], ['flows.try.covered', d.covered], ['flows.try.people', d.people], ['flows.try.unresolved', d.unresolved]] as [string, number][]).map(([k, v]) => (
              <div key={k} className="flex justify-between gap-2"><dt className="text-muted">{t(k)}</dt><dd className="tabular-nums text-foreground">{v}</dd></div>
            ))}
            {flow.src?.kind === 'rule' && !dirty && (
              <div className="col-span-2 mt-1"><Btn size="sm" variant="secondary" onClick={() => void whoWould(flow)} testId="flow-try-who">{t('flows.try.who')}</Btn></div>
            )}
          </dl>,
        );
        setMsg(t('flows.try.note'));
      }
    }
    setBusy(false);
  };

  const confirmMode = async () => {
    if (!modeAsk) return;
    const f = flows.find((x) => x.id === modeAsk.flowId);
    if (!f) return;
    setBusy(true);
    const ok = await sendMode(f, modeAsk.mode, true);
    setBusy(false);
    if (ok) { toast(t('flows.saved'), 'success'); announceOrchChanged(); setEdits((e) => { const n = { ...e }; delete n[f.id]; return n; }); reloadAll(); }
  };
  const previewForMode = async () => {
    if (!modeAsk) return;
    const f = flows.find((x) => x.id === modeAsk.flowId);
    setModeAsk(null);
    if (!f?.src || f.src.kind === 'adapter') return;
    if (f.src.kind === 'rule') {
      const r = await apiCall<PreviewResp>('POST', `/api/v1/automations/${f.src.id}/preview`, {}, 200000);
      toast(r.ok ? t('flows.try.done') : r.error, r.ok ? 'success' : 'error');
      if (r.ok && r.data) setPeople({ data: r.data, name: f.name });
    } else {
      const r = await apiCallRaw('POST', `/api/v1/agents/${f.src.id}/preview`, {});
      toast(r.ok ? t('orch.agents.detail.queued', { n: r.json?.run_id ?? '' }) : locError(r.json, locale, r.status), r.ok ? 'success' : 'error');
    }
    reloadAll();
  };

  const askFlow = modeAsk && !modeAsk.needPreview ? flows.find((x) => x.id === modeAsk.flowId) : undefined;
  const askAgentId = askFlow?.src?.kind === 'agent' ? askFlow.src.id : null;
  const askDetail = useApi<{ agent: AgentView; runs: AgentRun[] }>(askAgentId ? `/api/v1/agents/${askAgentId}` : null);
  const [noteOpen, setNoteOpen] = useState(false);
  const confirmTools = modeAsk?.agentPreview?.automatic_tools ?? automaticTools(askFlow?.results.map((r) => r.action ?? '') ?? [], agentsApi.data?.automatic_allow_list);
  const confirmRun = askDetail.data?.runs.find((r) => r.id === modeAsk?.agentPreview?.run_id);
  const confirmOutcome = previewOutcome(t, confirmRun, confirmTools);

  const on = flows.filter((f) => f.enabled && f.src?.kind !== 'adapter' || f.draft);
  const adapters = flows.filter((f) => f.src?.kind === 'adapter');
  const off = flows.filter((f) => !f.enabled && !f.draft && f.src?.kind !== 'adapter');
  // Below 768 px the map has no room: the list is the screen and the selected flow's settings open as a full-width sheet (close = back to the list).
  const [narrow, setNarrow] = useState(false);
  useEffect(() => {
    const mq = window.matchMedia('(max-width: 767px)');
    const on = () => setNarrow(mq.matches);
    on();
    mq.addEventListener('change', on);
    return () => mq.removeEventListener('change', on);
  }, []);
  const sheet = narrow && !!flow;
  const rail = !!flow && panel && !narrow;
  const paused = flowsApi.data?.paused ? runs.filter((r) => r.kind === 'flow' && r.result === 'queued').length : 0;
  const loading = !autoApi.data && !agentsApi.data && (autoApi.loading || agentsApi.loading);

  const row = (f: FlowSpec) => {
    const dot = f.failing ? 'bg-danger' : f.enabled ? 'bg-success' : 'bg-border-strong';
    if (rail) {
      return (
        <button key={f.id} type="button" onClick={() => choose(f.id)} data-testid="flow-row" aria-current={sel === f.id} title={f.name} aria-label={f.name}
          className={`flex w-full items-center gap-1.5 rounded-md px-1.5 py-1.5 text-left text-xs hover:bg-surface-2 ${sel === f.id ? 'bg-primary/10 font-medium text-foreground ring-1 ring-primary' : 'text-muted'}`}>
          <span className={`h-1.5 w-1.5 shrink-0 rounded-full ${dot}`} aria-hidden="true" />
          <span className="min-w-0 flex-1 truncate">{f.name}</span>
        </button>
      );
    }
    return (
      <button key={f.id} type="button" onClick={() => choose(f.id)} data-testid="flow-row" aria-current={sel === f.id}
        className={`flex w-full items-center gap-2 rounded-md px-2 py-1.5 text-left hover:bg-surface-2 ${sel === f.id ? 'bg-surface-2 ring-1 ring-primary' : ''}`}>
        <Workflow className="h-4 w-4 shrink-0 text-muted" aria-hidden="true" />
        <span className="min-w-0 flex-1">
          <span className="block truncate text-sm font-medium text-foreground" title={f.name}>{f.name}</span>
          <span className="mt-0.5 flex items-center gap-1.5 text-xs text-muted">
            <span className={`inline-block h-2 w-2 rounded-full ${dot}`} aria-hidden="true" />
            {(f.src?.kind === 'agent' || f.src?.kind === 'adapter' || f.backing === 'agent') && <Bot className="h-3.5 w-3.5 text-muted" role="img" aria-label={t('flows.usesAgent')}><title>{t('flows.usesAgent')}</title></Bot>}
            {f.draft ? <StatusBadge tone="info" dot={false} label={t('flows.draft')} /> : <span className="tabular-nums">{f.runs7}</span>}
          </span>
        </span>
      </button>
    );
  };

  // Until capabilities load, a 501 from the endpoint (Community) still draws the locked view.
  if (autoApi.error && !autoApi.data) {
    const locked = /501|capability|enterprise|license|lisans/i.test(autoApi.error);
    return locked ? <EmptyState icon={Workflow} title={t('automation.locked.title')} description={t('automation.locked.desc')} /> : <ErrorBox error={autoApi.error} onRetry={reloadAll} />;
  }

  return (
    <div className="flex min-h-0 flex-1 flex-col gap-2" data-testid="flows">
      <div className="flex shrink-0 flex-wrap items-center gap-3">
        <SegmentedFilter label={t('flows.section')} testId="flows-screen" value={view} onChange={(v) => urlSet({ view: v === 'auto' ? null : v })}
          options={[{ id: 'auto', label: t('flows.automations'), testId: 'flows-screen-auto' }, { id: 'agents', label: t('flows.tabAgents'), testId: 'flows-screen-agents' }]} />
        {autoApi.data?.paused && <StatusBadge tone="warn" label={t('orch.status.paused')} />}
        {(autoApi.data?.proposals ?? 0) > 0 && <BtnLink href="/decisions?source=automation_proposals" variant="ghost" testId="flows-proposals-link">{t('automation.sub.proposals')}<span className="text-xs tabular-nums text-muted">{autoApi.data?.proposals}</span></BtnLink>}
        {agentsApi.data && !agentsApi.data.availability?.available && (
          <p role="status" className="text-xs text-muted" data-testid="flows-unavailable">{agentsApi.data.availability.message?.[loc] || agentsApi.data.availability.message?.tr}{' '}<Link href={agentsApi.data.availability.reason === 'not_licensed' ? '/settings?tab=license' : '/settings?tab=assistant'} className="font-medium text-primary hover:underline" data-testid="flows-setup">{t('orch.inbox.setup')}</Link></p>
        )}
      </div>

      {view === 'agents' ? (
        <AgentsScreen meta={agentsApi.data} flows={built.flows} canAdmin={canAdmin} onOpen={(id) => { urlSet({ view: null }); choose(id); }} onChanged={reloadAll} providers={provApi.data?.providers ?? []} prefill={prefill} />
      ) : loading ? (
        <p className="text-sm text-muted" role="status">{t('flows.loading')}</p>
      ) : (
        <div className="flex min-h-0 flex-1 gap-3">
          {!sheet && <aside className={`flex shrink-0 flex-col gap-2 overflow-hidden ${rail ? 'w-36' : narrow ? 'w-full' : 'w-72'}`} data-testid="flows-list">
            {canAdmin && (
              <div className="flex flex-wrap gap-2">
                <Btn variant="primary" size="sm" onClick={newFlow} testId="flows-new"><Plus className="h-3.5 w-3.5" aria-hidden="true" />{rail ? <span className="sr-only">{t('flows.newFlow')}</span> : t('flows.newFlow')}</Btn>
                <Btn variant="secondary" size="sm" onClick={() => setAiOpen(true)} testId="flows-ai"><PenLine className="h-3.5 w-3.5" aria-hidden="true" />{rail ? <span className="sr-only">{t('fx.ai.button')}</span> : t('fx.ai.button')}</Btn>
              </div>
            )}
            <div className="min-h-0 flex-1 space-y-0.5 overflow-auto rounded-md border border-border bg-surface p-1">
              {on.length === 0 && off.length === 0 && adapters.length === 0 && <p className="p-2 text-xs text-muted">{t('flows.empty')}</p>}
              {on.map(row)}
              {adapters.map(row)}
              {rail && off.filter((f) => f.id === sel).map(row)}
              {off.length > 0 && !rail && (
                <>
                  <button type="button" onClick={() => setOffOpen((v) => !v)} aria-expanded={offOpen} className="flex w-full items-center gap-1.5 px-2 py-1.5 text-left text-xs font-medium text-primary hover:bg-surface-2" data-testid="flows-off-toggle">
                    <ChevronDown className={`h-3.5 w-3.5 transition-transform ${offOpen ? '' : '-rotate-90'}`} aria-hidden="true" /> {t('flows.disabled', { n: off.length })}
                  </button>
                  {(offOpen || off.some((f) => f.id === sel)) && off.map(row)}
                </>
              )}
            </div>
          </aside>}

          {!narrow && <section className="flex min-h-0 min-w-0 flex-1 flex-col gap-2" data-testid="flows-main">
            {flow ? (
              <div className="flex shrink-0 flex-wrap items-center gap-x-3 gap-y-1.5">
                <button type="button" onClick={() => choose('')} className="flex items-center gap-1 text-xs font-medium text-primary hover:underline" data-testid="flows-back"><ArrowLeft className="h-3.5 w-3.5" />{t('flows.backToMap')}</button>
                <h2 className="text-base font-medium text-foreground">{flow.name}</h2>
                {(flow.src?.kind === 'agent' || flow.backing === 'agent') && <Bot className="h-4 w-4 text-muted" role="img" aria-label={t('flows.usesAgent')}><title>{t('flows.usesAgent')}</title></Bot>}
                {flow.draft && <StatusBadge tone="info" label={t('flows.draft')} />}
                {dirty && <StatusBadge tone="warn" dot={false} label={t('flows.unsaved')} />}
                {canAdmin && !flow.draft && <Btn variant="secondary" size="sm" onClick={copyFlow} testId="flow-copy"><Copy className="h-3.5 w-3.5" aria-hidden="true" />{t('fx.copy.button')}</Btn>}
                {!panel && <Btn variant="secondary" size="sm" onClick={() => setPanel(true)} testId="flow-settings-open"><Settings2 className="h-3.5 w-3.5" />{t('flows.settings')}</Btn>}
              </div>
            ) : (
              <p className="shrink-0 text-xs text-muted" data-keep-visible data-testid="flows-map-hint">{t('flows.mapHint')}</p>
            )}
            <div className="flex min-h-[200px] flex-1 gap-3">
              <div ref={canvasRef} className="relative min-w-0 flex-1 overflow-hidden rounded-md border border-border bg-surface" data-testid="flow-canvas">
                <FlowGraph graph={graph} selectedId={selNode} pulses={pulses} layoutKey={`${flow?.id ?? 'map'}${graph.vertical ? ':v' : ''}`} fitKey={`${flow?.id ?? 'map'}:${graph.nodes.length}${graph.vertical ? ':v' : ''}`} onNodeClick={onNode} />
                {flow && graph.nodes.length === 0 && <p className="pointer-events-none absolute inset-0 flex items-center justify-center text-sm text-muted">{t('flows.pickTrigger')}</p>}
              </div>
            </div>
            {flow && !flow.draft && flow.src?.kind !== 'adapter' && <FlowRuns flow={flow} rows={oneRows ?? runs} statsKnown={!!stats} canAct={canAct} onChanged={() => { reloadAll(); void reloadOne(); }} />}
            {!flow && <FlowRunsAll flows={built.flows} rows={allRows} total={stats?.total} statsKnown={!!stats} onKind={setAllKind} initialOpen={sp.get('runs') === '1'} canAct={canAct} onChanged={reloadAll} />}
            {paused > 0 && <p role="status" className="shrink-0 text-xs text-warning" data-testid="flows-paused-queue">{t('fx.pausedQueue', { n: paused })}</p>}
          </section>}
          {flow && isEng && (panel || narrow) && cat && engValue && (
            <FlowBuilder flow={engFlow} value={engValue} onChange={engChange} dirty={engDirty} cat={cat}
              agents={(agentsApi.data?.agents ?? []).map((a) => ({ key: a.key, name: loc === 'en' && a.name_en ? a.name_en : a.name, tools: a.tools }))} providers={provApi.data?.providers ?? []} groups={meta.groups}
              canAdmin={canAdmin} canAct={canAct} draftNotes={engDraft?.notes} aiDraft={!!engDraft?.ai} section={bsec} setSection={(x) => { setBsec(x); setSelNode(x === 't' ? 't' : ''); }}
              focusBranch={focusB} setFocusBranch={(n) => { setFocusB(n); setSelNode(`r:b${n}`); }} busy={busy}
              previewing={engFlow ? (eRunsApi.data?.runs ?? []).find((r) => r.flow_id === engFlow.id && r.preview && (r.status === 'queued' || r.status === 'running')) ?? null : null}
              onClose={() => (narrow ? choose('') : setPanel(false))} onDiscard={engDiscard}
              onSaved={(id) => { setEngEdits((e) => { const n = { ...e }; delete n[sel]; return n; }); setEngDrafts((ds) => ds.filter((d) => d.id !== sel)); announceOrchChanged(); void Promise.all([reloadFlows(), reloadERuns()]).then(() => choose(flowSpecId(id))); }}
              onReload={() => { setEngEdits((e) => { const n = { ...e }; delete n[sel]; return n; }); reloadAll(); }}
              onTried={() => { reloadAll(); }} onDeleted={() => { choose(''); announceOrchChanged(); reloadAll(); }}
              onPickOld={engDraft ? pickOld : undefined} />
          )}
          {flow && !isEng && (panel || narrow) && (
            <FlowSettings flow={flow} dirty={dirty} agents={agentDefs} meta={meta} canEdit={canAdmin} canAct={canAct} onChange={(fn) => patch(flow.id, fn)}
              section={sec} onCollapse={() => { setSec(''); setFocus(''); }} focus={focus} onFocus={onFocus} msg={msg} busy={busy} tryResult={tryRes} onClose={() => (narrow ? choose('') : setPanel(false))} onTry={() => void tryIt()} onRun={() => void runNow()} onSave={() => { modeOpener.current = document.activeElement as HTMLElement | null; void save(); }}
              onCancel={cancel} onEnabled={(b) => void setEnabled(b)} onDelete={canAdmin ? () => void remove() : undefined} />
          )}
        </div>
      )}

      <Modal open={!!copyDlg} onClose={() => setCopyDlg(null)} title={t('fx.copy.dlgTitle')}
        footer={<><Btn variant="secondary" onClick={() => setCopyDlg(null)} testId="flow-copy-cancel">{t('fx.cancel')}</Btn>
          {copyDlg?.why === 'adapter' && copyDlg.sensitive
            ? <Btn variant="primary" onClick={copySensitiveTemplate} testId="flow-copy-template">{t('fx.copy.useTemplate')}</Btn>
            : <Btn variant="primary" onClick={copyAsAgent} testId="flow-copy-agent">{t('fx.copy.asAgent')}</Btn>}</>}>
        <div className="space-y-2 text-sm text-foreground" data-keep-visible data-testid="flow-copy-body">
          <p>{t(`fx.copy.why.${copyDlg?.why ?? 'trigger'}${copyDlg?.why === 'adapter' && copyDlg.sensitive ? 'Sensitive' : ''}`)}</p>
          <p className="text-muted">{t(copyDlg?.why === 'adapter' && copyDlg.sensitive ? 'fx.copy.closest.template' : 'fx.copy.closest.agent')}</p>
        </div>
      </Modal>
      {aiOpen && <AiDraftDialog kind="flow" examples={aiExamples} onClose={() => setAiOpen(false)} onDraft={onAiDraft} />}
      {runOpen > 0 && <FlowRunModal runId={runOpen} onClose={() => { setRunOpen(0); urlSet({ run: null }); }} onChanged={reloadAll} />}
      {people && <PreviewPeopleModal data={people.data} name={people.name} onClose={() => setPeople(null)} />}
      <Modal open={!!modeAsk} onClose={() => setModeAsk(null)} title={t('flows.mode.confirmTitle')}
        footer={
          <>
            <Btn variant="secondary" initialFocus onClick={() => setModeAsk(null)} testId="flow-confirm-cancel">{t('orch.agents.wiz.cancel')}</Btn>
            {modeAsk?.needPreview ? (
              <Btn variant="primary" disabled={!canAct} onClick={() => void previewForMode()} testId="flow-confirm-preview">{t('automation.preview.run')}</Btn>
            ) : (
              <Btn variant="danger" loading={busy} onClick={() => void confirmMode()} testId="flow-confirm-automatic">{t('orch.agents.confirm.go')}</Btn>
            )}
          </>
        }>
        {modeAsk?.needPreview ? (
          <p role="alert" className="text-sm text-warning">{t('orch.agents.confirm.needPreview')}</p>
        ) : (
          <div className="space-y-2 text-sm text-foreground" data-keep-visible data-testid="flow-confirm-body">
            {modeAsk?.numbers ? (
              <>
                <p role="alert" className="font-medium text-warning">{t('automation.confirm.numbers', { n: Number(modeAsk.numbers.would_send ?? 0), m: Number(modeAsk.numbers.people ?? 0), h: Number(modeAsk.numbers.hours ?? 24) })}</p>
                <p className="text-muted">{t('automation.confirm.extra', { acts: Number(modeAsk.numbers.activities ?? 0), covered: Number(modeAsk.numbers.covered ?? 0), unres: Number(modeAsk.numbers.unresolved ?? 0) })}</p>
              </>
            ) : (
              <>
                <ul className="list-disc space-y-1.5 pl-5">
                  <li>
                    {t('orch.agents.confirm.does', { what: confirmTools.map((x) => agentToolLabel(t, x)).join(', ') || '—' })}
                    {confirmTools.includes('open_person_tickets') ? ` ${t('orch.agents.confirm.doesMail')}` : ''}
                  </li>
                  <li>{t('orch.agents.confirm.waits')}</li>
                  <li>{t('orch.agents.confirm.safety')}</li>
                </ul>
                <div className="rounded-md border border-border p-2.5" data-testid="flow-confirm-last">
                  <p className="text-xs font-medium uppercase tracking-wide text-muted">{t('orch.agents.confirm.last.title')}</p>
                  <p className="mt-1 text-sm text-foreground">
                    {confirmOutcome ?? t('orch.agents.confirm.last.none')}
                    {modeAsk?.agentPreview?.at ? <span className="text-muted"> {t('orch.agents.confirm.last.at', { time: fmtTime(modeAsk.agentPreview.at) })}</span> : null}
                  </p>
                  {modeAsk?.agentPreview?.summary ? (
                    <>
                      <button type="button" className="mt-1.5 text-xs font-medium text-primary hover:underline" aria-expanded={noteOpen} onClick={() => setNoteOpen((v) => !v)} data-testid="flow-confirm-note-toggle">
                        {noteOpen ? t('orch.agents.confirm.last.hideNote') : t('orch.agents.confirm.last.showNote')}
                      </button>
                      {noteOpen && <div className="mt-1.5 max-h-48 overflow-auto border-t border-border pt-1.5 text-sm text-foreground" data-testid="flow-confirm-note"><ChatMarkdown text={modeAsk.agentPreview.summary} /></div>}
                    </>
                  ) : null}
                </div>
              </>
            )}
          </div>
        )}
      </Modal>
      {confirmEl}
    </div>
  );
}

export { progress };
export type { AutoMode };
