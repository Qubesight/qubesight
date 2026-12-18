// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// One run of a server flow: trigger, per-step outputs (masked by the server), the branch that matched and the result of each step
// (done / preview: what it would have done / sent for approval / failed), model, tokens, time. An executed step the server can undo shows
// "Undo" (administrator, with a confirmation); an undone step shows who and when. "Send to the Decision Center" steps can be marked reviewed.

import React, { useEffect, useState } from 'react';
import Link from 'next/link';
import { useI18n } from '@/i18n';
import { useAuth } from '@/lib/auth';
import { canonicalRole } from '@/lib/nav';
import { useToast } from '@/components/ui/Toast';
import { useConfirm } from '@/components/ui/ConfirmModal';
import StatusBadge from '@/components/ui/StatusBadge';
import MetaList from '@/components/ui/MetaList';
import { SkeletonRows } from '@/components/ui/Skeleton';
import EmptyState from '@/components/ui/EmptyState';
import { fmtNum } from '@/lib/format';
import { Btn, Modal, apiCallRaw, fmtTime, useApi } from '@/components/assurance/shared';
import { locError, announceOrchChanged } from '@/components/agents/types';
import { RunResultBadge } from '../RunResultBadge';
import { fmtRunMs } from '../types';
import { FLOWS_URL, isRedacted, pickLoc, statusKey, type ERun, type ERunStep } from './flowsEngine';

const outText = (v: unknown) => (typeof v === 'string' ? v : JSON.stringify(v));

const STATUS_TONE: Record<string, 'success' | 'warn' | 'danger' | 'info' | 'neutral'> = { executed: 'success', previewed: 'info', proposed: 'warn', failed: 'danger', undone: 'neutral', skipped: 'neutral', applying: 'warn', unknown: 'warn' };

export default function FlowRunModal({ runId, onClose, onChanged }: { runId: number; onClose: () => void; onChanged?: () => void }) {
  const { t, locale } = useI18n();
  const loc = locale === 'en' ? 'en' : 'tr';
  const { user } = useAuth();
  const toast = useToast();
  const [ask, confirmEl] = useConfirm();
  const isAdmin = canonicalRole(user?.role) === 'admin';
  const api = useApi<{ run: ERun; steps: ERunStep[]; proposals?: Record<string, string> }>(`${FLOWS_URL}/runs/${runId}`);
  const run = api.data?.run;
  const steps = api.data?.steps ?? [];
  const live = !!run && (run.status === 'queued' || run.status === 'running');
  const { reload } = api;
  const [busy, setBusy] = useState(-1);
  useEffect(() => {
    if (!live) return undefined;
    const id = window.setInterval(() => void reload(), 5000);
    return () => window.clearInterval(id);
  }, [live, reload]);

  const undo = async (s: ERunStep) => {
    if (!(await ask({ title: t('fx.run.undoTitle'), body: t('fx.run.undoBody'), confirmLabel: t('fx.run.undo'), tone: 'danger' }))) return;
    setBusy(s.n);
    const r = await apiCallRaw('POST', `${FLOWS_URL}/runs/${runId}/steps/${s.n}/undo`, {});
    setBusy(-1);
    if (!r.ok) return toast(locError(r.json, locale, r.status), 'error');
    toast(t('fx.run.undone'), 'success');
    announceOrchChanged(); onChanged?.(); void reload();
  };
  const ack = async (s: ERunStep) => {
    setBusy(s.n);
    const r = await apiCallRaw('POST', `${FLOWS_URL}/runs/${runId}/steps/${s.n}/ack`, {});
    setBusy(-1);
    if (!r.ok) return toast(locError(r.json, locale, r.status), 'error');
    toast(t('fx.run.acked'), 'success');
    onChanged?.(); void reload();
  };

  const agentSteps = steps.filter((s) => s.kind === 'agent');
  const results = steps.filter((s) => s.kind === 'result');
  const status = (s: ERunStep) => statusKey(s.status);
  return (
    <Modal open onClose={onClose} title={t('fx.run.title', { n: runId })} size="lg" testId="flow-run-modal">
      {api.loading && !api.data ? <SkeletonRows rows={4} /> : !run ? <EmptyState title={t('fx.run.missing')} description="" /> : (
        <div className="space-y-3" data-testid="flow-run-detail">
          <div className="flex flex-wrap items-center gap-2">
            <RunResultBadge result={run.status} />
            {run.preview && <StatusBadge tone="info" dot={false} label={t('fx.run.preview')} />}
            <span className="text-sm font-medium text-foreground">{pickLoc(loc, run.flow_name ?? '', run.flow_name_en)}</span>
          </div>
          {run.status === 'skipped_paused' && <p className="text-xs text-warning" role="status">{t('fx.run.paused')}</p>}
          {(run.error || run.error_en) && <p role="alert" className="rounded border border-danger p-2 text-xs text-danger" data-testid="flow-run-error">{pickLoc(locale === 'en' ? 'en' : 'tr', run.error, run.error_en) || run.error_en}</p>}
          <MetaList items={[
            { label: t('fx.run.trigger'), value: `${t(`fx.trig.${run.trigger_type}.node`)}${run.trigger_ref ? ` · ${run.trigger_ref}` : ''}` },
            { label: t('fx.run.actor'), value: run.actor || '—' },
            { label: t('fx.run.when'), value: fmtTime(run.started_at ?? run.queued_at) },
            { label: t('fx.run.duration'), value: fmtRunMs(run.started_at && run.finished_at ? Date.parse(run.finished_at) - Date.parse(run.started_at) : undefined, loc) },
            { label: t('fx.run.tokens'), value: fmtNum(run.input_tokens + run.output_tokens) },
            { label: t('fx.run.node'), value: run.node || '—' },
          ]} />
          {run.summary && <p className="text-sm text-foreground" data-testid="flow-run-summary">{run.summary}</p>}
          {agentSteps.length > 0 && (
            <section className="space-y-1.5" data-testid="flow-run-agents">
              <h4 className="text-xs font-medium uppercase tracking-wide text-muted">{t('fx.run.agentSteps')}</h4>
              {agentSteps.map((s) => (
                <div key={s.n} className="space-y-1 rounded border border-border p-2" data-testid="flow-run-agent-step">
                  <div className="flex flex-wrap items-center gap-2 text-xs text-muted">
                    <span className="font-medium text-foreground">{s.step_id}</span>
                    {s.model && <span>{s.model}</span>}
                    <span className="tabular-nums">{fmtNum(s.input_tokens + s.output_tokens)} {t('fx.run.tokensShort')}</span>
                    <span className="tabular-nums">{fmtRunMs(s.ms, loc)}</span>
                    {s.status === 'failed' && <StatusBadge tone="danger" label={t('fx.run.stepFailed')} />}
                  </div>
                  <dl className="grid grid-cols-[auto_1fr] gap-x-3 gap-y-0.5 text-sm">
                    {Object.entries(s.outputs ?? {}).map(([k, v]) => (
                      <React.Fragment key={k}><dt className="text-muted">{k}</dt><dd className="break-words text-foreground" data-testid="flow-run-output">{isRedacted(v) ? <span className="text-muted">{t('fx.run.redacted')}</span> : outText(v)}</dd></React.Fragment>
                    ))}
                  </dl>
                  {s.error && <p role="alert" className="text-xs text-danger">{s.error}</p>}
                </div>
              ))}
            </section>
          )}
          <section className="space-y-1.5" data-testid="flow-run-results">
            <h4 className="text-xs font-medium uppercase tracking-wide text-muted">{t('fx.run.results')}</h4>
            {results.length === 0 && <p className="text-xs text-muted">{t('fx.run.noResult')}</p>}
            {results.map((s) => {
              const st = status(s);
              const pid = s.proposal_id ? String(s.proposal_id) : '';
              return (
                <div key={s.n} className="space-y-1 rounded border border-border p-2" data-testid="flow-run-result">
                  <div className="flex flex-wrap items-center gap-2">
                    <StatusBadge tone={STATUS_TONE[s.status] ?? 'neutral'} label={t(`fx.run.st.${st}`)} />
                    <span className="text-sm text-foreground">{s.branch}</span>
                    <span className="text-xs text-muted">{s.action ? t(`fx.act.${s.action}.node`) : ''}{s.mode ? ` · ${t(`fx.mode.${s.mode}`)}` : ''}</span>
                  </div>
                  <p className="text-xs text-muted" data-testid="flow-run-what">
                    {st === 'preview' ? t('fx.run.wouldDo') : st === 'approval' ? t('fx.run.waiting') : st === 'done' ? t('fx.run.did') : st === 'undone' ? t('fx.run.undoneBy', { by: s.undone_by ?? '—', at: s.undone_at ? fmtTime(s.undone_at) : '—' }) : ''}
                  </p>
                  {s.error && <p role="alert" className="text-xs text-danger" data-testid="flow-run-step-error">{s.error}</p>}
                  <div className="flex flex-wrap items-center gap-2">
                    {pid && <Link href="/decisions?source=agent_proposals" className="text-xs font-medium text-primary hover:underline" data-testid="flow-run-decision-link">{t('fx.run.openDecision')}{api.data?.proposals?.[pid] ? ` · ${api.data.proposals[pid]}` : ''}</Link>}
                    {isAdmin && s.undoable && s.status === 'executed' && <Btn size="sm" variant="secondary" loading={busy === s.n} onClick={() => void undo(s)} testId="flow-run-undo">{t('fx.run.undo')}</Btn>}
                    {isAdmin && s.action === 'send_to_decision_center' && s.status !== 'undone' && <Btn size="sm" variant="ghost" loading={busy === s.n} onClick={() => void ack(s)} testId="flow-run-ack">{t('fx.run.ack')}</Btn>}
                  </div>
                </div>
              );
            })}
          </section>
        </div>
      )}
      {confirmEl}
    </Modal>
  );
}
