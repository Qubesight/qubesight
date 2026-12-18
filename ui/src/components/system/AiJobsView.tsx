// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// System and cluster -> Running AI jobs (2.0.141, administrator only): every call that holds or waits for the local model's single slot, per node,
// with a stop for each. The data is GET /api/v1/admin/assistant/jobs?cluster=1 (refreshed every 3 s while the tab is visible; useApi pauses on a hidden tab);
// a stop is POST /api/v1/admin/assistant/jobs/{id}/stop {node}. The list carries no question text of its own except the masked beginning the audit log
// also keeps; it is shown as a hint on the job, never as a column of prose.

import React, { useState } from 'react';
import { Cpu, Square, Trash2 } from 'lucide-react';
import { useI18n } from '@/i18n';
import { Card } from '@/components/ui/Card';
import Button from '@/components/ui/Button';
import DataTable, { type Column } from '@/components/ui/DataTable';
import InfoHint from '@/components/ui/InfoHint';
import Notice from '@/components/ui/Notice';
import StatusBadge from '@/components/ui/StatusBadge';
import EmptyState from '@/components/ui/EmptyState';
import { useToast } from '@/components/ui/Toast';
import { useConfirm } from '@/components/ui/ConfirmModal';
import { apiCall, useApi } from '@/components/assurance/shared';
import { apiErrorText } from '@/lib/apiError';
import { fmtDuration, fmtNum, fmtTimeSec } from '@/lib/format';
import { nodeWord } from '@/lib/nodeWord';

interface Job {
  id: string;
  node?: string;
  kind: string;
  via?: string;
  state: 'running' | 'waiting';
  phase?: string;
  position?: number;
  ahead?: number;
  user?: string;
  from_node?: string;
  label?: string;
  text?: string;
  background: boolean;
  routed_to?: string;
  queued_at: string;
  started_at?: string;
  waited_seconds: number;
  running_seconds?: number;
  stoppable: boolean;
  no_stop_reason?: string;
}
interface NodeJobs { node: string; self: boolean; reachable: boolean; error?: string; error_en?: string; jobs: Job[] }
interface Answer { engine: 'local' | 'external'; local_model: boolean; cluster: boolean; queue_max: number; nodes: NodeJobs[] }

const KINDS = [
  'question', 'investigate_chat', 'ask', 'investigate', 'alert_explain', 'ticket_assess', 'sens_explain', 'org_preview', 'alert_prefill', 'briefing', 'compliance',
  'sensitive_review', 'warmup', 'chat_prefix_warm', 'model_check', 'speed_probe', 'peer', 'background', 'other',
];

export default function AiJobsView() {
  const { t } = useI18n();
  const toast = useToast();
  const [ask, confirmEl] = useConfirm();
  const { data, error, reload } = useApi<Answer>('/api/v1/admin/assistant/jobs?cluster=1', 3000);
  const [busy, setBusy] = useState('');

  const kindName = (k: string) => t(`aiJobs.kind.${KINDS.includes(k) ? k : 'other'}`);
  const who = (j: Job): string => {
    if (j.kind === 'peer') {
      if (j.user && j.from_node) return t('aiJobs.viaNode', { user: j.user, node: j.from_node });
      return j.user || (j.from_node ? t('aiJobs.fromNode', { node: j.from_node, nodeWord: nodeWord(j.from_node) }) : t('aiJobs.fromOtherNode'));
    }
    return j.user || t('aiJobs.system');
  };
  // The job as the administrator reads it: its kind, and for a request from another node the kind the asking node reported.
  const jobName = (j: Job): string => (j.kind === 'peer' && j.via ? `${kindName('peer')}: ${kindName(j.via)}` : kindName(j.kind));

  const stop = async (n: NodeJobs, j: Job) => {
    const waiting = j.state === 'waiting';
    const nodeName = n.node || t('aiJobs.thisServer');
    const nodeWordText = n.node ? nodeWord(n.node) : nodeName;
    const ok = await ask({
      title: t(waiting ? 'aiJobs.confirm.removeTitle' : 'aiJobs.confirm.stopTitle'),
      body: j.background && !j.user ? t('aiJobs.confirm.bodyUnnamed', { job: jobName(j), node: nodeName, nodeWord: nodeWordText }) : t('aiJobs.confirm.body', { job: jobName(j), who: who(j), node: nodeName, nodeWord: nodeWordText }),
      confirmLabel: t(waiting ? 'aiJobs.confirm.removeNow' : 'aiJobs.confirm.stopNow'),
      tone: 'danger',
    });
    if (!ok) return;
    setBusy(j.id);
    const r = await apiCall<{ result: string }>('POST', `/api/v1/admin/assistant/jobs/${encodeURIComponent(j.id)}/stop`, { node: n.self ? '' : n.node });
    setBusy('');
    if (r.ok) toast(t(r.data?.result === 'waiting' ? 'aiJobs.done.waiting' : 'aiJobs.done.running'), 'success');
    else if (r.status === 404) toast(t('aiJobs.gone'), 'info');
    else toast(t('aiJobs.failed', { err: apiErrorText(r.error) || `HTTP ${r.status}` }), 'error');
    reload();
  };

  const columnsFor = (n: NodeJobs): Column<Job>[] => [
    {
      key: 'place',
      header: t('aiJobs.cols.place'),
      className: 'whitespace-nowrap',
      render: (j) =>
        j.state === 'running' ? (
          <StatusBadge tone="running" label={t('aiJobs.place.running')} />
        ) : (
          <span className="tabular-nums text-sm text-foreground">
            #{fmtNum(j.position)} <span className="text-xs text-muted">({t('aiJobs.place.ahead', { n: fmtNum(j.ahead ?? 0) })})</span>
          </span>
        ),
    },
    {
      key: 'job',
      header: t('aiJobs.cols.job'),
      render: (j) => (
        <div className="min-w-0">
          <p className="truncate text-sm text-foreground" title={j.text || undefined}>
            {jobName(j)}
            {j.label ? <span className="text-muted"> · {j.label}</span> : null}
          </p>
          {j.text ? <p className="truncate text-xs text-muted" data-testid="aijobs-text">“{j.text}”</p> : null}
          {j.phase === 'waking' ? <p className="text-xs text-muted">{t('aiJobs.waking')}</p> : null}
          {j.routed_to ? <p className="text-xs text-muted">{t('aiJobs.routedTo', { node: j.routed_to, nodeWord: nodeWord(j.routed_to) })}</p> : null}
        </div>
      ),
    },
    { key: 'who', header: t('aiJobs.cols.who'), render: (j) => <span className="text-sm text-foreground">{who(j)}</span> },
    {
      key: 'since',
      header: t('aiJobs.cols.since'),
      className: 'whitespace-nowrap',
      render: (j) => (
        <div className="tabular-nums">
          <p className="text-sm text-foreground">{t(j.state === 'running' ? 'aiJobs.since.running' : 'aiJobs.since.waiting', { d: fmtDuration(Math.max(1, j.state === 'running' ? (j.running_seconds ?? 0) : j.waited_seconds)) })}</p>
          <p className="text-xs text-muted">{t('aiJobs.queuedAt', { t: fmtTimeSec(j.queued_at) })}</p>
        </div>
      ),
    },
    {
      key: 'action',
      header: t('aiJobs.cols.action'),
      className: 'whitespace-nowrap text-right',
      headerClassName: 'text-right',
      render: (j) => {
        if (!j.stoppable) return <InfoHint text={t('aiJobs.noStop')} testId={`aijobs-nostop-${j.id}`} />;
        return (
          <Button
            size="xs"
            variant="danger-outline"
            disabled={busy === j.id}
            loading={busy === j.id}
            leftIcon={j.state === 'waiting' ? <Trash2 className="h-3.5 w-3.5" /> : <Square className="h-3.5 w-3.5" />}
            onClick={() => void stop(n, j)}
            data-testid={`aijobs-stop-${j.id}`}
          >
            {t(j.state === 'waiting' ? 'aiJobs.remove' : 'aiJobs.stop')}
          </Button>
        );
      },
    },
  ];

  const self = data?.nodes.find((n) => n.self);
  const noLocal = !!data && !data.local_model && (self?.jobs.length ?? 0) === 0 && data.nodes.length <= 1;

  return (
    <div className="flex min-h-0 flex-1 flex-col gap-4 overflow-auto" data-testid="aijobs-view">
      <div className="flex items-center gap-2">
        <Cpu className="h-4 w-4 text-muted" aria-hidden="true" />
        <h2 className="text-sm font-semibold text-foreground">{t('aiJobs.title')}</h2>
        <InfoHint text={t('aiJobs.info')} guide="using/assistant/" testId="aijobs-info" />
        {data ? <span className="ml-auto text-xs text-muted">{t('aiJobs.queueMax', { n: fmtNum(data.queue_max) })}</span> : null}
      </div>
      {error && !data ? <Notice tone="danger">{t('aiJobs.loadError')}</Notice> : null}
      {data?.engine === 'external' ? <Notice tone="info" size="xs">{t('aiJobs.external')}. {t('aiJobs.externalDesc')}</Notice> : null}
      {noLocal ? <EmptyState icon={Cpu} title={t('aiJobs.noLocal')} description={t('aiJobs.noLocalDesc')} /> : null}
      {!noLocal &&
        data?.nodes.map((n) => {
          const running = n.jobs.filter((j) => j.state === 'running').length;
          const waiting = n.jobs.length - running;
          const name = n.self ? (n.node ? t('aiJobs.nodeSelf', { node: n.node }) : t('aiJobs.thisServer')) : n.node;
          return (
            <Card key={n.node || 'self'} testId={`aijobs-node-${n.node || 'self'}`}>
              <div className="flex flex-wrap items-center gap-2 border-b border-border px-4 py-2.5">
                <span className="text-sm font-medium text-foreground">{name}</span>
                {n.reachable ? (
                  <span className="text-xs text-muted tabular-nums">{t('aiJobs.counts', { running: fmtNum(running), waiting: fmtNum(waiting) })}</span>
                ) : (
                  <>
                    <StatusBadge tone="danger" label={t('aiJobs.unreachable')} />
                    <InfoHint text={t('aiJobs.unreachableHint')} testId={`aijobs-unreachable-${n.node}`} />
                  </>
                )}
              </div>
              {n.reachable ? (
                <DataTable
                  columns={columnsFor(n)}
                  rows={n.jobs}
                  rowKey={(j) => j.id}
                  dense
                  stickyHeader
                  rowTestId={(j) => `aijobs-row-${j.id}`}
                  emptyTitle={t('aiJobs.empty')}
                  emptyDescription={t('aiJobs.emptyDesc')}
                  emptyIcon={Cpu}
                  testId={`aijobs-table-${n.node || 'self'}`}
                />
              ) : null}
            </Card>
          );
        })}
      {confirmEl}
    </div>
  );
}
