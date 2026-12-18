// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Recent runs under the canvas, from the real unified runs list (/api/v1/agents/runs). Consecutive identical results of one automation collapse
// into one row with a count; a row shows the real counts, duration, node and (agent runs) tokens, tool calls; clicking opens the run detail.
// Collapsed by default, the open/closed choice is remembered in localStorage.

import React, { useEffect, useMemo, useState } from 'react';
import { ChevronDown, X } from 'lucide-react';
import { useI18n } from '@/i18n';
import { fmtCompact, fmtNum } from '@/lib/format';
import StatusBadge from '@/components/ui/StatusBadge';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import { Btn, Select, apiCall, fmtRelative, fmtTime } from '@/components/assurance/shared';
import { useToast } from '@/components/ui/Toast';
import AgentRunModal from '@/components/agents/AgentRunModal';
import { RunResultBadge } from '../RunResultBadge';
import RuleItemsModal from '../RuleItemsModal';
import { RUN_RESULTS, fmtRunMs, toolsFailed, type RunRow } from '../types';
import type { FlowSpec } from './catalog';
import { agentFlowId, ruleFlowId } from './realFlows';
import { flowSpecId, statusKey } from './flowsEngine';
import FlowRunModal from './FlowRunModal';

const flowIdOf = (r: RunRow) => (r.kind === 'rule' ? ruleFlowId(r.owner_id) : r.kind === 'flow' ? flowSpecId(r.owner_id) : agentFlowId(r.owner_id));

/** Open/closed choice of a runs panel, remembered in localStorage (collapsed by default). */
function useStoredOpen(key: string, initial = false): [boolean, () => void] {
  const [open, setOpen] = useState(initial);
  useEffect(() => {
    try { if (!initial) setOpen(window.localStorage.getItem(key) === '1'); } catch { /* storage unavailable */ }
  }, [key, initial]);
  const flip = () => setOpen((v) => {
    try { window.localStorage.setItem(key, v ? '0' : '1'); } catch { /* ignore */ }
    return !v;
  });
  return [open, flip];
}

interface Filt { result: string; kind: string; q: string }
const NO_FILT: Filt = { result: '', kind: '', q: '' };
const ATTENTION = new Set(['failed', 'running', 'queued', 'skipped_budget', 'skipped_paused']);

/** Applies the result, kind and free-text filters; without a result filter, rows that need attention come first (failed, running, skipped, tools failed), then newest first. */
function applyFilt(rows: RunRow[], f: Filt, attentionFirst: boolean): RunRow[] {
  const q = f.q.trim().toLowerCase();
  let out = rows.filter((r) => (!f.result || r.result === f.result) && (!f.kind || r.kind === f.kind)
    && (!q || `${r.name} ${r.name_en ?? ''} ${r.summary ?? ''} ${r.error ?? ''} ${r.node ?? ''} ${r.trigger}`.toLowerCase().includes(q)));
  if (attentionFirst && !f.result) {
    const rank = (r: RunRow) => (ATTENTION.has(r.result) || toolsFailed(r) ? 0 : 1);
    out = [...out].sort((a, b) => rank(a) - rank(b) || (b.started_at || '').localeCompare(a.started_at || ''));
  }
  return out;
}

function RunFilters({ f, set, withKind, withText }: { f: Filt; set: (f: Filt) => void; withKind?: boolean; withText?: boolean }) {
  const { t } = useI18n();
  return (
    <div className="flex flex-nowrap items-center gap-2 overflow-x-auto border-b border-border px-3 py-1.5" data-testid="flow-runs-filters">
      <div className="w-44 shrink-0">
        <Select ariaLabel={t('orch.runs.col.result')} testId="flow-runs-result" value={f.result} onChange={(v) => set({ ...f, result: v })}
          options={[{ value: '', label: t('orch.runs.allResults') }, ...RUN_RESULTS.map((r) => ({ value: r, label: t(`orch.runs.result.${r}`) }))]} />
      </div>
      {withKind && (
        <SegmentedFilter label={t('orch.runs.col.kind')} testId="flow-runs-kind" value={f.kind} onChange={(v) => set({ ...f, kind: v })}
          options={['', 'agent', 'rule', 'flow'].map((k) => ({ id: k, label: k ? t(`orch.runs.kind.${k}`) : t('orch.show.all'), testId: `flow-runs-kind-${k || 'all'}` }))} />
      )}
      {withText && (
        <input type="search" value={f.q} onChange={(e) => set({ ...f, q: e.target.value })} placeholder={t('orch.runs.search.ph')} aria-label={t('orch.runs.col.name')} data-testid="flow-runs-q"
          className="h-8 w-48 rounded-md border border-border-strong bg-background px-2 text-xs text-foreground" />
      )}
    </div>
  );
}

interface Group { key: string; first: RunRow; n: number }

/** Newest-first rows; neighbours of the same automation with the same result and the same counts become one group. */
export function groupRuns(rows: RunRow[]): Group[] {
  const out: Group[] = [];
  for (const r of rows) {
    const sig = `${flowIdOf(r)}|${r.result}|${r.failed_tools ?? 0}|${JSON.stringify(r.counts ?? {})}|${r.proposals}`;
    const last = out[out.length - 1];
    if (last && last.key === sig) { last.n++; continue; }
    out.push({ key: sig, first: r, n: 1 });
  }
  return out;
}

const COUNT_KEYS: [keyof NonNullable<RunRow['counts']> | string, string][] = [
  ['activities', 'automation.col.activities'], ['excluded', 'flows.run.excluded'], ['covered', 'automation.col.covered'], ['unresolved', 'automation.col.unresolved'],
  ['people', 'flows.run.people'], ['opened', 'flows.run.opened'], ['proposed', 'flows.run.proposed'], ['appended', 'flows.run.appended'], ['capped', 'automation.col.capped'], ['errors', 'flows.run.errors'],
];

function RunRows({ groups, withName, onOpen, canAct, onChanged }: { groups: Group[]; withName?: boolean; onOpen: (r: RunRow) => void; canAct?: boolean; onChanged?: () => void }) {
  const { t, locale } = useI18n();
  const toast = useToast();
  const cancel = async (r: RunRow) => {
    const res = await apiCall('POST', `/api/v1/agents/runs/${r.run_id}/cancel`, {});
    if (!res.ok) return toast(res.error, 'error');
    toast(t('orch.agents.detail.cancelAsked'), 'success');
    onChanged?.();
  };
  const loc = locale === 'en' ? 'en' : 'tr';
  if (groups.length === 0) return <p className="px-3 py-2 text-xs text-muted">{t('flows.runs.none')}</p>;
  return (
    <>
      {groups.map(({ first: r, n }) => {
        const counts = COUNT_KEYS.filter(([k]) => (r.counts?.[k] ?? 0) > 0);
        return (
          <div key={`${r.kind}-${r.run_id}`} className="flex items-start border-b border-border last:border-b-0 hover:bg-surface-2">
          <button type="button" onClick={() => onOpen(r)} data-testid="flow-run-row"
            className="flex min-w-0 flex-1 flex-wrap items-center gap-x-3 gap-y-0.5 px-3 py-1.5 text-left text-xs">
            <span className="tabular-nums text-foreground" title={fmtTime(r.started_at)}>{n > 1 ? `×${n} · ` : ''}{fmtRelative(r.started_at)}</span>
            <RunResultBadge result={r.result} failedTools={r.failed_tools} />
            {withName && <span className="font-medium text-foreground">{locale === 'en' && r.name_en ? r.name_en : r.name}</span>}
            <span className="text-muted">{r.kind === 'flow' ? (r.trigger === 'preview' ? t('fx.run.preview') : t(`fx.trig.${r.trigger}.node`)) : t(`orch.runs.trigger.${r.trigger}`)}</span>
            {counts.length > 0 && (
              <span className="text-muted" data-testid="flow-run-counts">
                {counts.map(([k, lbl]) => <span key={k} className="mr-2">{t(lbl)}: <span className={`tabular-nums ${k === 'errors' ? 'text-danger' : 'text-foreground'}`}>{fmtNum(r.counts![k] ?? 0)}</span></span>)}
              </span>
            )}
            {r.kind === 'flow' && r.outcome && <FlowOutcome o={r.outcome} />}
            {r.kind === 'flow' && (r.error || r.error_en) && <span className="max-w-[28ch] truncate text-danger" title={locale === 'en' && r.error_en ? r.error_en : r.error} data-testid="flow-run-error">{locale === 'en' && r.error_en ? r.error_en : r.error}</span>}
            {r.kind === 'agent' && (
              <span className="text-muted" data-testid="flow-run-tokens">{t('flows.run.tokens')}: <span className="tabular-nums text-foreground">{fmtCompact(r.tokens)}</span> · {t('flows.run.calls')}: <span className="tabular-nums text-foreground">{r.tool_calls}</span></span>
            )}
            <span className="ml-auto flex gap-3 tabular-nums text-muted">
              {r.node && <span>{r.node}</span>}
              <span>{fmtRunMs(r.duration_ms, loc)}</span>
            </span>
          </button>
          {r.kind === 'agent' && canAct && (r.result === 'queued' || r.result === 'running') && (
            <Btn size="sm" variant="ghost" onClick={() => void cancel(r)} testId="flow-run-cancel"><X className="h-3.5 w-3.5" />{t('orch.agents.detail.cancel')}</Btn>
          )}
          </div>
        );
      })}
    </>
  );
}

/** Outcome column of a flow run: which branch matched (or that the condition was not reached), the action, what happened to it. */
function FlowOutcome({ o }: { o: NonNullable<RunRow['outcome']> }) {
  const { t } = useI18n();
  if (o.matched_branch === undefined && !o.action) return null;
  const reached = (o.matched_branch ?? -1) >= 0;
  return (
    <span className="text-muted" data-testid="flow-run-outcome">
      {reached ? t('fx.run.out.branch', { n: (o.matched_branch ?? 0) + 1 }) : t('fx.run.out.notReached')}
      {reached && o.action && <> · {t(`fx.act.${o.action}.node`)}</>}
      {reached && o.result_status && <> · {t(`fx.run.st.${statusKey(o.result_status)}`)}</>}
      {(o.proposals ?? 0) > 0 && <> · {t('fx.run.out.proposals', { n: o.proposals ?? 0 })}</>}
      {(o.automatic_applied ?? 0) > 0 && <> · {t('fx.run.out.applied', { n: o.automatic_applied ?? 0 })}</>}
    </span>
  );
}

function RunModals({ open, onClose }: { open: RunRow | null; onClose: () => void }) {
  if (!open) return null;
  if (open.kind === 'flow') return <FlowRunModal runId={open.run_id} onClose={onClose} />;
  return open.kind === 'rule' ? <RuleItemsModal run={open} onClose={onClose} /> : <AgentRunModal runId={open.run_id} onClose={onClose} />;
}

/** One automation: its own runs. */
export default function FlowRuns({ flow, rows, statsKnown, canAct, onChanged }: { flow: FlowSpec; rows: RunRow[]; statsKnown?: boolean; canAct?: boolean; onChanged?: () => void }) {
  const { t } = useI18n();
  const [open, toggle] = useStoredOpen('qs.flows.runs.one.open');
  const [detail, setDetail] = useState<RunRow | null>(null);
  const [filt, setFilt] = useState<Filt>(NO_FILT);
  const mine = useMemo(() => rows.filter((r) => flowIdOf(r) === flow.id), [rows, flow.id]);
  const groups = useMemo(() => groupRuns(applyFilt(mine, filt, false)), [mine, filt]);
  // "Last ran" comes from the server stats (latest run ever); "has not run yet" is said only when the stats are known and say so.
  const lastAt = statsKnown ? flow.lastAt ?? null : mine[0]?.started_at ?? null;
  const lastStatus = statsKnown ? flow.lastStatus ?? mine[0]?.result : mine[0]?.result;
  const never = !lastAt && (statsKnown ? mine.length === 0 : false);
  const last = lastAt ? { started_at: lastAt, result: lastStatus ?? '', failed_tools: mine[0]?.failed_tools } : null;
  return (
    <section className="shrink-0 rounded-md border border-border bg-surface" data-testid="flow-runs">
      <button type="button" onClick={toggle} aria-expanded={open} className="flex w-full flex-wrap items-center gap-x-3 gap-y-1 px-3 py-1.5 text-left hover:bg-surface-2" data-testid="flow-runs-head">
        <ChevronDown className={`h-4 w-4 shrink-0 text-muted transition-transform ${open ? '' : '-rotate-90'}`} aria-hidden="true" />
        <span className="text-sm font-medium text-foreground">{t('flows.runs.title')}</span>
        <span className="text-xs text-muted" data-testid="flow-runs-summary">{last ? t('flows.runs.last', { when: fmtRelative(last.started_at) }) : never ? t('flows.runs.never') : ''}</span>
        {last && last.result && <RunResultBadge result={last.result} failedTools={last.failed_tools} />}
        <span className="ml-auto text-xs tabular-nums text-muted">{t('flows.runs.week', { n: flow.runs7 })}</span>
      </button>
      {open && (
        <div className="border-t border-border" data-testid="flow-runs-body">
          {mine.length > 0 && <RunFilters f={filt} set={setFilt} />}
          <div className="max-h-[26vh] overflow-auto"><RunRows groups={groups} onOpen={setDetail} canAct={canAct} onChanged={onChanged} /></div>
        </div>
      )}
      <RunModals open={detail} onClose={() => setDetail(null)} />
    </section>
  );
}

/** Map view: every run, newest first, with the automation's name. */
export function FlowRunsAll({ flows, rows, total, statsKnown, onKind, initialOpen, canAct, onChanged }: { flows: FlowSpec[]; rows: RunRow[]; total?: number; statsKnown?: boolean; onKind?: (k: string) => void; initialOpen?: boolean; canAct?: boolean; onChanged?: () => void }) {
  const { t } = useI18n();
  const [open, toggle] = useStoredOpen('qs.flows.runs.all.open', !!initialOpen);
  const [detail, setDetail] = useState<RunRow | null>(null);
  const [filt, setFilt] = useState<Filt>(NO_FILT);
  const groups = useMemo(() => groupRuns(applyFilt(rows, filt, true)), [rows, filt]);
  useEffect(() => { onKind?.(filt.kind); }, [filt.kind, onKind]);
  const week = total ?? flows.reduce((n, f) => n + f.runs7, 0);
  const lastAt = statsKnown ? flows.map((f) => f.lastAt ?? '').sort().pop() || null : rows[0]?.started_at ?? null;
  const last = lastAt ? { started_at: lastAt } : null;
  const failing = flows.some((f) => f.failing);
  return (
    <section className="shrink-0 rounded-md border border-border bg-surface" data-testid="flow-runs-all">
      <button type="button" onClick={toggle} aria-expanded={open} className="flex w-full items-center gap-3 px-3 py-1.5 text-left hover:bg-surface-2" data-testid="flow-runs-all-head">
        <ChevronDown className={`h-4 w-4 shrink-0 text-muted transition-transform ${open ? '' : '-rotate-90'}`} aria-hidden="true" />
        <span className="text-sm font-medium text-foreground">{t('flows.runs.titleAll')}</span>
        <span className="text-xs text-muted" data-testid="flow-runs-all-summary">{last ? t('flows.runs.last', { when: fmtRelative(last.started_at) }) : statsKnown ? t('flows.runs.never') : ''}</span>
        {failing && <StatusBadge tone="danger" label={t('flows.runs.hasErrors')} />}
        <span className="ml-auto text-xs tabular-nums text-muted">{t('flows.runs.week', { n: week })}</span>
      </button>
      {open && (
        <div className="border-t border-border" data-testid="flow-runs-all-body">
          <RunFilters f={filt} set={setFilt} withKind withText />
          <div className="max-h-[26vh] overflow-auto"><RunRows groups={groups} withName onOpen={setDetail} canAct={canAct} onChanged={onChanged} /></div>
        </div>
      )}
      <RunModals open={detail} onClose={() => setDetail(null)} />
    </section>
  );
}
