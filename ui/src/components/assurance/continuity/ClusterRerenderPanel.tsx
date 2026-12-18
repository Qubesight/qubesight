// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// System and cluster -> Cluster -> Node files: regenerates the compose/node.env files of wizard-built nodes with the current release's
// renderer (docs/CLUSTER_RERENDER.md). The preview shows per node what will be recreated; the job starts with the digest of the confirmed
// preview (plan_hash), runs on the server in the background and reports progress as job steps.

import React, { useState } from 'react';
import { useI18n } from '@/i18n';
import { Card } from '@/components/ui/Card';
import DataTable from '@/components/ui/DataTable';
import Notice from '@/components/ui/Notice';
import StatusBadge from '@/components/ui/StatusBadge';
import { Btn, CodeBlock, Field, Modal, StatusIcon, TextInput, apiCall, fmtTime, useApi, type Status } from '../shared';

interface Block { service: string; reason: string; reason_en?: string }
interface Note { tr: string; en?: string }
type NodeState = 'current' | 'changes' | 'blocked' | 'manual' | 'skipped' | 'unreachable' | 'error';
interface NodePlan {
  name: string; address: string; role: string; managed: boolean; self?: boolean; state: NodeState;
  restart?: string[]; files?: string[]; blocked?: Block[]; notes?: Note[]; message?: string; message_en?: string; commands?: string;
}
interface Plan { configured: boolean; version?: string; ok: boolean; changes: boolean; plan_hash?: string; nodes: NodePlan[] }
interface JobStep { key: string; tr: string; en: string; state: 'pending' | 'running' | 'done' | 'failed' | 'skipped'; detail?: string; detail_en?: string }
interface Job { kind: string; state: 'running' | 'succeeded' | 'failed'; by: string; started_at: string; error?: string; error_en?: string; steps: JobStep[] }

const stepStatus = (s: JobStep['state']): Status => (s === 'done' ? 'pass' : s === 'failed' ? 'fail' : s === 'running' ? 'warn' : 'info');
const stateTone = (s: NodeState): 'ok' | 'warn' | 'danger' | 'info' | 'neutral' =>
  s === 'current' ? 'ok' : s === 'changes' ? 'info' : s === 'manual' ? 'warn' : s === 'skipped' ? 'neutral' : 'danger';

export default function ClusterRerenderPanel({ canEdit }: { canEdit: boolean }) {
  const { t, locale } = useI18n();
  const [plan, setPlan] = useState<Plan | null>(null);
  const [pw, setPw] = useState('');
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  const [showSteps, setShowSteps] = useState(false);
  const { data, reload } = useApi<{ configured: boolean; job?: Job | null }>('/api/v1/assurance/cluster/rerender', 5000);
  const loc = (tr?: string, en?: string) => (locale === 'en' && en) || tr || '';

  if (!data?.configured) return null;
  const job = data.job || null;
  const running = job?.state === 'running';

  const preview = async () => {
    setBusy(true);
    setErr('');
    const r = await apiCall<Plan>('POST', '/api/v1/assurance/cluster/rerender/preview', {}, 120000);
    setBusy(false);
    if (!r.ok || !r.data) return setErr(r.error);
    setPlan(r.data);
  };
  const start = async () => {
    if (!plan?.plan_hash) return;
    setBusy(true);
    setErr('');
    const r = await apiCall('POST', '/api/v1/assurance/cluster/rerender', { admin_password: pw, plan_hash: plan.plan_hash }, 60000);
    setPw('');
    setBusy(false);
    if (!r.ok) return setErr(r.error);
    setPlan(null);
    setShowSteps(false);
    void reload();
  };
  const close = () => { setPlan(null); setPw(''); setErr(''); };
  const canStart = !!plan?.ok && !!plan.changes && !!plan.plan_hash && pw !== '';

  return (
    <Card
      variant="setting"
      heading={t('clusterRerender.title')}
      description={t('clusterRerender.hintShort')}
      info={t('clusterRerender.hint')}
      testId="cluster-rerender-card"
      footer={canEdit && !running ? <Btn onClick={preview} loading={busy && !plan} testId="cluster-rerender-open">{t('clusterRerender.open')}</Btn> : undefined}
    >
      <div className="space-y-3 text-xs" data-testid="cluster-rerender-panel">
        {job && (
          <div className="space-y-2 rounded-md border border-border p-3" data-testid="cluster-rerender-job">
            <div className="flex flex-wrap items-center gap-2">
              <span className="font-medium">{t('clusterRerender.jobTitle')}</span>
              <StatusBadge
                tone={job.state === 'succeeded' ? 'ok' : job.state === 'failed' ? 'danger' : 'running'}
                label={job.state === 'succeeded' ? t('clusterRerender.succeeded') : job.state === 'failed' ? t('clusterRerender.failed') : t('clusterRerender.runningState')}
              />
              <span className="text-muted">{job.by}</span>
              <span className="text-muted tabular-nums">{fmtTime(job.started_at)}</span>
            </div>
            {job.state === 'succeeded' && !showSteps ? (
              <button type="button" className="text-primary hover:underline" onClick={() => setShowSteps(true)} data-testid="cluster-rerender-job-steps">
                {t('clusterRerender.showSteps', { n: job.steps.length })}
              </button>
            ) : (
              <ul className="divide-y divide-border">
                {job.steps.map((s) => (
                  <li key={s.key} className="py-1.5 flex gap-2">
                    <StatusIcon status={stepStatus(s.state)} className="w-4 h-4 mt-px shrink-0" />
                    <div className="min-w-0">
                      <p className={s.state === 'pending' || s.state === 'skipped' ? 'text-muted' : ''}>{loc(s.tr, s.en)}</p>
                      {s.detail && <p className={`text-xs break-words whitespace-pre-wrap ${s.state === 'failed' ? 'text-danger' : 'text-muted'}`}>{loc(s.detail, s.detail_en)}</p>}
                    </div>
                  </li>
                ))}
              </ul>
            )}
            {job.state === 'succeeded' && showSteps && (
              <button type="button" className="text-primary hover:underline" onClick={() => setShowSteps(false)}>{t('clusterRerender.hideSteps')}</button>
            )}
            {job.error && <Notice tone="danger" size="xs">{loc(job.error, job.error_en)}</Notice>}
          </div>
        )}
        {running && <p className="text-muted">{t('clusterRerender.running')}</p>}
        {err && !plan && <Notice tone="danger" size="xs" role="alert" testId="cluster-rerender-error">{err}</Notice>}
      </div>

      {plan && (
        <Modal open wide onClose={close} title={t('clusterRerender.open')}
          footer={
            <>
              <Btn onClick={close}>{t('assurance.common.cancel')}</Btn>
              {plan.ok && plan.changes && <Btn variant="primary" onClick={start} loading={busy} disabled={!canStart} testId="cluster-rerender-apply">{t('clusterRerender.apply')}</Btn>}
            </>
          }
        >
          <div className="space-y-3 text-xs" data-testid="cluster-rerender-preview">
            <DataTable
              rows={plan.nodes}
              rowKey={(n) => n.name}
              rowTestId={(n) => `cluster-rerender-node-${n.name}`}
              columns={[
                {
                  key: 'node',
                  header: t('clusterRerender.nodeCol'),
                  className: 'align-top whitespace-nowrap',
                  render: (n) => (
                    <span className="inline-flex flex-wrap items-center gap-1.5">
                      <span className="font-medium">{n.name}</span>
                      <span className="font-mono text-muted">{n.address}</span>
                      {n.self && <StatusBadge tone="info" dot={false} label={t('clusterRerender.self')} />}
                    </span>
                  ),
                },
                { key: 'state', header: t('clusterRerender.stateCol'), className: 'align-top whitespace-nowrap', render: (n) => <StatusBadge tone={stateTone(n.state)} label={t(`clusterRerender.state.${n.state}`)} /> },
                {
                  key: 'restart',
                  header: t('clusterRerender.restartCol'),
                  className: 'align-top',
                  render: (n) => (
                    <div className="space-y-1 break-words">
                      <p className="font-mono">{n.restart?.length ? n.restart.join(', ') : t('clusterRerender.none')}</p>
                      {!!n.files?.length && <p className="text-muted">{t('clusterRerender.files', { files: n.files.join(', ') })}</p>}
                      {n.self && n.restart?.includes('control-plane') && <p className="text-muted">{t('clusterRerender.selfLater')}</p>}
                      {(n.blocked || []).map((b) => <Notice key={b.service} tone="danger" size="xs"><span className="font-mono">{b.service}</span>: {loc(b.reason, b.reason_en)}</Notice>)}
                      {(n.notes || []).map((x, i) => <p key={i} className="text-muted">{loc(x.tr, x.en)}</p>)}
                      {n.message && (n.state === 'error' || n.state === 'unreachable' ? <Notice tone="danger" size="xs">{loc(n.message, n.message_en)}</Notice> : <p className="text-muted">{loc(n.message, n.message_en)}</p>)}
                      {n.commands && (
                        <div data-keep-visible>
                          <p className="font-medium">{t('clusterRerender.commands')}</p>
                          <CodeBlock>{n.commands}</CodeBlock>
                        </div>
                      )}
                    </div>
                  ),
                },
              ]}
            />
            <Notice tone={!plan.ok ? 'danger' : plan.changes ? 'warn' : 'ok'} size="xs" testId="cluster-rerender-result">
              {!plan.ok ? t('clusterRerender.blocked') : plan.changes ? t('clusterRerender.ready') : t('clusterRerender.allCurrent')}
            </Notice>
            {plan.ok && plan.changes && (
              <Field label={t('assurance.continuity.nodes.adminPassword')} hint={t('assurance.continuity.nodes.adminPasswordHint')}>
                <TextInput type="password" autoComplete="current-password" value={pw} onChange={(e) => setPw(e.target.value)} data-testid="cluster-rerender-password" />
              </Field>
            )}
            {err && <Notice tone="danger" size="xs" role="alert">{err}</Notice>}
          </div>
        </Modal>
      )}
    </Card>
  );
}
