// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Step list of one agent run. The server stores and returns masked text only. Model step: masked prompt summary / decision; tool step:
// tool, masked arguments and result summary; proposal step: link to Decisions.

import React, { useEffect, useState } from 'react';
import Link from 'next/link';
import { X } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useAuth } from '@/lib/auth';
import { canonicalRole } from '@/lib/nav';
import { useToast } from '@/components/ui/Toast';
import EmptyState from '@/components/ui/EmptyState';
import { SkeletonRows } from '@/components/ui/Skeleton';
import { Btn, Modal, apiCall, fmtTime, useApi } from '@/components/assurance/shared';
import MetaList from '@/components/ui/MetaList';
import { fmtNum } from '@/lib/format';
import { fmtRunMs, type RunRow, type RunStep } from '@/components/orchestration/types';
import { RunResultBadge } from '@/components/orchestration/RunResultBadge';
import ChatMarkdown from '@/components/assistant/ChatMarkdown';
import { announceOrchChanged } from './types';

const PRE = 'max-h-48 overflow-auto whitespace-pre-wrap break-words rounded-md border border-border bg-background p-2 font-mono text-xs text-foreground';

function argsText(a: unknown): string {
  if (a === undefined || a === null) return '';
  if (typeof a === 'string') return a;
  try {
    return JSON.stringify(a, null, 2);
  } catch {
    return String(a);
  }
}

export default function AgentRunModal({ runId, onClose }: { runId: number; onClose: () => void }) {
  const { t, locale } = useI18n();
  const { user } = useAuth();
  const toast = useToast();
  const role = canonicalRole(user?.role);
  const canAct = role === 'admin' || role === 'analyst' || role === 'dba';
  const api = useApi<{ run: RunRow; steps: RunStep[] }>(`/api/v1/agents/runs/${runId}`);
  const [cancelling, setCancelling] = useState(false);
  const run = api.data?.run;
  const steps = api.data?.steps ?? [];
  const live = !!run && (run.result === 'queued' || run.result === 'running');
  const { reload } = api;
  // Live run: refresh every 5 s while steps arrive.
  useEffect(() => {
    if (!live) return undefined;
    const id = window.setInterval(() => void reload(), 5000);
    return () => window.clearInterval(id);
  }, [live, reload]);
  const cancel = async () => {
    setCancelling(true);
    const r = await apiCall('POST', `/api/v1/agents/runs/${runId}/cancel`, {});
    setCancelling(false);
    if (!r.ok) return toast(r.error, 'error');
    toast(t('orch.agents.detail.cancelAsked'), 'success');
    announceOrchChanged();
    void reload();
  };
  return (
    <Modal
      open
      wide
      onClose={onClose}
      title={t('orch.run.title', { n: runId })}
      footer={
        live && canAct ? (
          <Btn variant="ghost" loading={cancelling} onClick={() => void cancel()} testId="agent-run-modal-cancel">
            <X className="h-3.5 w-3.5" />
            {t('orch.agents.detail.cancel')}
          </Btn>
        ) : undefined
      }
    >
      {api.error && !api.data ? (
        <EmptyState size="sm" title={t('orch.run.unavailable')} />
      ) : !api.data || !run ? (
        <SkeletonRows rows={5} cols={3} />
      ) : (
        <div className="space-y-3" data-testid="agent-run">
          {run.summary && (
            <div className="text-foreground" data-testid="agent-run-summary">
              <ChatMarkdown text={run.summary} />
            </div>
          )}
          <MetaList
            layout="grid"
            testId="agent-run-facts"
            items={[
              { label: t('orch.runs.col.name'), value: locale === 'en' && run.name_en ? run.name_en : run.name },
              { label: t('orch.runs.col.time'), value: fmtTime(run.started_at) },
              { label: t('orch.runs.col.trigger'), value: t(`orch.runs.trigger.${run.trigger}`) },
              { label: t('orch.runs.col.result'), value: <RunResultBadge result={run.result} failedTools={run.failed_tools} testId="agent-run-tools-failed" /> },
              { label: t('orch.runs.col.tokens'), value: fmtNum(run.tokens) },
              { label: t('orch.runs.col.duration'), value: fmtRunMs(run.duration_ms, locale === 'tr' ? 'tr' : 'en') },
              { label: t('orch.runs.col.node'), value: run.node || '—' },
              { label: t('orch.run.error'), value: <span className="text-danger">{run.error}</span>, hidden: !run.error },
            ]}
          />
          <h4 className="border-b border-border-strong pb-1.5 text-sm font-medium text-foreground">{t('orch.run.steps')}</h4>
          {steps.length === 0 ? (
            <EmptyState size="sm" title={t('orch.run.noSteps')} />
          ) : (
            <ol className="space-y-2" data-testid="agent-run-steps">
              {steps.map((s) => (
                <li key={s.n} className="border-b border-border pb-2 last:border-b-0" data-testid={`agent-run-step-${s.kind}`}>
                  <div className="flex h-7 items-center gap-2 text-sm">
                    <span className="w-6 text-right tabular-nums text-muted">{s.n}</span>
                    <span className="font-medium text-foreground">{t(`orch.run.step.${s.kind}`)}</span>
                    {s.tool && <span className="font-mono text-xs text-muted">{s.tool}</span>}
                    <span className="ml-auto flex gap-3 text-xs tabular-nums text-muted">
                      <span>{t('orch.run.tokens', { n: fmtNum(s.tokens) })}</span>
                      <span>{t('orch.run.ms', { n: fmtNum(s.ms) })}</span>
                    </span>
                  </div>
                  <div className="space-y-1.5 pl-8">
                    {s.kind === 'tool' && s.args !== undefined && s.args !== null && (
                      <div>
                        <p className="text-xs text-muted">{t('orch.run.args')}</p>
                        <pre className={PRE}>{argsText(s.args)}</pre>
                      </div>
                    )}
                    {s.result && (
                      <div>
                        {s.kind === 'tool' && <p className="text-xs text-muted">{t('orch.run.result')}</p>}
                        <pre className={PRE}>{s.result}</pre>
                      </div>
                    )}
                    {s.kind === 'proposal' && (
                      <Link href="/decisions?source=agent_proposals" className="text-xs font-medium text-primary hover:underline" data-testid="agent-run-decision">
                        {t('orch.run.openDecision')}
                      </Link>
                    )}
                  </div>
                </li>
              ))}
            </ol>
          )}
        </div>
      )}
    </Modal>
  );
}
