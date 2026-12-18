// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// System and cluster -> Cluster -> GUI access: changes the web UI port. The move runs on the server in the background (backup nodes first,
// the virtual IP holder last; if a node does not answer, all of them return to the old port). When the gateway restarts this page loses its
// connection too: a page opened through the gateway (old port) moves to the new port by itself (the session cookie is bound to the host, not
// the port).

import React, { useEffect, useRef, useState } from 'react';
import { useI18n } from '@/i18n';
import Stepper from '@/components/ui/Stepper';
import { Card } from '@/components/ui/Card';
import DataTable from '@/components/ui/DataTable';
import MetaList from '@/components/ui/MetaList';
import Notice from '@/components/ui/Notice';
import StatusBadge from '@/components/ui/StatusBadge';
import { Btn, Field, Modal, StatusIcon, TextInput, apiCall, fmtTime, useApi, type Status } from '../shared';

interface PortNode { name: string; address: string; port: number; managed: boolean; holder?: boolean; free?: boolean; firewall?: string; keepalived_pending?: boolean; message?: string; message_en?: string }
interface JobStep { key: string; tr: string; en: string; state: 'pending' | 'running' | 'done' | 'failed' | 'skipped'; detail?: string; detail_en?: string }
interface PortJob { kind: string; state: 'running' | 'succeeded' | 'failed'; by: string; started_at: string; finished_at?: string; error?: string; error_en?: string; steps: JobStep[] }
interface Status_ { configured: boolean; port: number; mixed?: boolean; vip?: string; nodes?: PortNode[]; pending?: string[] | null; job?: PortJob | null }
interface CheckResp {
  port: number; current: number; ok: boolean; nodes: PortNode[]; vip?: string;
  settings?: { key: string; label: string; label_en: string }[];
  cloud?: string; cloud_note?: string; cloud_note_en?: string;
}

const stepStatus = (s: JobStep['state']): Status => (s === 'done' ? 'pass' : s === 'failed' ? 'fail' : s === 'running' ? 'warn' : 'info');

/** Port of the address in the browser (the scheme default when empty). */
function pagePort(): number {
  if (typeof window === 'undefined') return 0;
  const p = window.location.port;
  if (p) return Number(p);
  return window.location.protocol === 'https:' ? 443 : 80;
}

/** Same host name with the new port (no port for 443). */
function urlWithPort(host: string, port: number, path = ''): string {
  return `https://${host}${port === 443 ? '' : `:${port}`}${path}`;
}

export default function GuiPortPanel({ canEdit }: { canEdit: boolean }) {
  const { t, locale } = useI18n();
  const [watch, setWatch] = useState<{ from: number; to: number } | null>(null);
  const { data, error, reload } = useApi<Status_>('/api/v1/assurance/cluster/gui-port', watch ? 2000 : 10000);
  const [port, setPort] = useState<string | null>(null);
  const [check, setCheck] = useState<CheckResp | null>(null);
  const [cloudAck, setCloudAck] = useState(false);
  const [pw, setPw] = useState('');
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  const [moving, setMoving] = useState('');
  const [pendingPw, setPendingPw] = useState<string | null>(null);
  const [pendingMsg, setPendingMsg] = useState('');
  const [showSteps, setShowSteps] = useState(false);
  const redirected = useRef(false);

  const job = data?.job || null;
  const viaGateway = watch ? pagePort() === watch.from : false;

  // While the move is watched: go to the new address once the old port stops answering (the gateway moved) or the job succeeded.
  useEffect(() => {
    if (!watch || redirected.current) return;
    const done = job?.state === 'succeeded' && job.started_at && data?.port === watch.to;
    const lost = !!error;
    if (!(done || lost)) return;
    if (job?.state === 'failed') return;
    const target = urlWithPort(window.location.hostname, watch.to, window.location.pathname + window.location.search);
    if (viaGateway) {
      redirected.current = true;
      setMoving(target);
      window.setTimeout(() => { window.location.href = target; }, 2500);
    } else if (done) {
      setWatch(null);
    }
  }, [watch, job, data?.port, error, viaGateway]);

  if (!data?.configured) return null;
  const vipUrl = data.vip ? urlWithPort(data.vip, data.port) : '';
  const pending = (data.pending || []).filter(Boolean);
  const running = job?.state === 'running';
  const portNum = Number(port);

  const doCheck = async () => {
    setBusy(true);
    setErr('');
    setCheck(null);
    const r = await apiCall<CheckResp>('POST', '/api/v1/assurance/cluster/gui-port/check', { port: portNum }, 90000);
    setBusy(false);
    if (!r.ok || !r.data) return setErr(r.error);
    setCheck(r.data);
  };
  const apply = async () => {
    setBusy(true);
    setErr('');
    const r = await apiCall<{ from: number; to: number }>('POST', '/api/v1/assurance/cluster/gui-port', { port: portNum, admin_password: pw, cloud_ack: cloudAck }, 60000);
    setPw('');
    setBusy(false);
    if (!r.ok || !r.data) return setErr(r.error);
    setWatch({ from: r.data.from, to: r.data.to });
    setPort(null);
    setCheck(null);
    void reload();
  };
  const applyPending = async () => {
    if (pendingPw === null) return;
    setBusy(true);
    setErr('');
    const r = await apiCall<{ results: string[] }>('POST', '/api/v1/assurance/cluster/gui-port/keepalived', { admin_password: pendingPw }, 300000);
    setPendingPw(null);
    setBusy(false);
    if (!r.ok) return setErr(r.error);
    setPendingMsg(t('guiPort.pendingDone'));
    void reload();
  };
  const loc = (tr?: string, en?: string) => (locale === 'en' && en) || tr || '';
  const checkChanges = check && check.port !== check.current;
  const canApply = !!check?.ok && checkChanges && (!check.cloud || cloudAck) && pw !== '';
  const closeForm = () => { setPort(null); setCheck(null); setPw(''); setCloudAck(false); };

  return (
    <Card
      variant="setting"
      heading={t('guiPort.title')}
      description={t('guiPort.hintShort')}
      info={t('guiPort.hint')}
      testId="gui-port-card"
      footer={canEdit && !running ? <Btn onClick={() => { setPort(''); setCheck(null); setErr(''); setPendingMsg(''); }} testId="gui-port-edit">{t('guiPort.change')}</Btn> : undefined}
    >
      <div className="space-y-3 text-xs" data-testid="gui-port-panel">
        <MetaList
          items={[
            { label: t('guiPort.current'), value: <span className="font-mono font-semibold" data-testid="gui-port-current">{data.port}</span> },
            { label: t('guiPort.address'), value: <a className="font-mono text-primary hover:underline break-all" href={vipUrl} target="_blank" rel="noopener noreferrer">{vipUrl}</a>, hidden: !vipUrl },
          ]}
        />
        {data.mixed && <Notice tone="warn" size="xs">{t('guiPort.mixed')}</Notice>}

        {moving && <Notice tone="ok" size="xs" role="status" testId="gui-port-moving">{t('guiPort.moving', { url: moving })}</Notice>}
        {watch && !viaGateway && job?.state === 'succeeded' && (
          <p className="text-muted">{t('guiPort.devNote')} {data.vip && <a className="font-mono text-primary hover:underline" href={urlWithPort(data.vip, watch.to)} target="_blank" rel="noopener noreferrer">{t('guiPort.openNew')}</a>}</p>
        )}

        {job && (
          <div className="space-y-2 rounded-md border border-border p-3" data-testid="gui-port-job">
            <div className="flex flex-wrap items-center gap-2">
              <span className="font-medium">{t('guiPort.jobTitle')}</span>
              <StatusBadge
                tone={job.state === 'succeeded' ? 'ok' : job.state === 'failed' ? 'danger' : 'running'}
                label={job.state === 'succeeded' ? t('guiPort.succeeded') : job.state === 'failed' ? t('guiPort.failed') : t('guiPort.runningState')}
              />
              <span className="text-muted">{job.by}</span>
              <span className="text-muted tabular-nums">{fmtTime(job.started_at)}</span>
            </div>
            {/* A finished (successful) job starts with its steps collapsed so the card stays short; a running or failed job shows them. */}
            {job.state === 'succeeded' && !showSteps ? (
              <button type="button" className="text-primary hover:underline" onClick={() => setShowSteps(true)} data-testid="gui-port-job-steps">
                {t('guiPort.showSteps', { n: job.steps.length })}
              </button>
            ) : (
              <ul className="divide-y divide-border">
                {job.steps.map((s) => (
                  <li key={s.key} className="flex gap-2 py-1.5">
                    <StatusIcon status={stepStatus(s.state)} className="mt-px h-4 w-4 shrink-0" />
                    <div className="min-w-0">
                      <p className={s.state === 'pending' || s.state === 'skipped' ? 'text-muted' : ''}>{loc(s.tr, s.en)}</p>
                      {s.detail && <p className={`break-words text-xs ${s.state === 'failed' ? 'text-danger' : 'text-muted'}`}>{loc(s.detail, s.detail_en)}</p>}
                    </div>
                  </li>
                ))}
              </ul>
            )}
            {job.state === 'succeeded' && showSteps && (
              <button type="button" className="text-primary hover:underline" onClick={() => setShowSteps(false)}>{t('guiPort.hideSteps')}</button>
            )}
            {job.error && <Notice tone="danger" size="xs">{loc(job.error, job.error_en)}</Notice>}
          </div>
        )}

        {pending.length > 0 && !running && (
          <Notice variant="strip" tone="warn" testId="gui-port-pending">
            <Notice tone="warn" size="xs">{t('guiPort.pendingTitle')}</Notice>
            <p className="pl-5" data-keep-visible>{t('guiPort.pendingText', { nodes: pending.join(', ') })}</p>
            {canEdit && <div className="pl-5 pt-1"><Btn onClick={() => { setPendingPw(''); setPendingMsg(''); setErr(''); }} testId="gui-port-pending-open">{t('guiPort.pendingApply')}</Btn></div>}
          </Notice>
        )}
        {pendingMsg && <Notice tone="ok" size="xs">{pendingMsg}</Notice>}
        {err && port === null && pendingPw === null && <Notice tone="danger" size="xs" role="alert" testId="gui-port-error">{err}</Notice>}
        {running && <p className="text-muted">{t('guiPort.running')}</p>}
      </div>

      <Modal
        open={pendingPw !== null}
        onClose={() => setPendingPw(null)}
        title={t('guiPort.pendingTitle')}
        footer={
          <>
            <Btn onClick={() => setPendingPw(null)}>{t('assurance.common.cancel')}</Btn>
            <Btn variant="primary" onClick={applyPending} loading={busy} disabled={!pendingPw} testId="gui-port-pending-apply">{t('guiPort.pendingApply')}</Btn>
          </>
        }
      >
        <div className="space-y-3 text-xs">
          <Notice tone="warn" size="xs">{t('guiPort.pendingWarn')}</Notice>
          {err && <Notice tone="danger" size="xs" role="alert">{err}</Notice>}
          <Field label={t('assurance.continuity.nodes.adminPassword')} hint={t('guiPort.pendingPwHint')}>
            <TextInput type="password" autoComplete="current-password" value={pendingPw || ''} onChange={(e) => setPendingPw(e.target.value)} data-testid="gui-port-pending-password" />
          </Field>
        </div>
      </Modal>

      <Modal
        open={port !== null}
        onClose={closeForm}
        title={t('guiPort.change')}
        wide
        footer={
          <>
            <Btn onClick={closeForm}>{t('assurance.common.cancel')}</Btn>
            {check?.ok && checkChanges
              ? <Btn variant="primary" onClick={apply} loading={busy} disabled={!canApply} testId="gui-port-apply">{t('guiPort.apply')}</Btn>
              : <Btn variant="primary" onClick={doCheck} loading={busy && !check} disabled={!portNum} testId="gui-port-check">{t('guiPort.check')}</Btn>}
          </>
        }
      >
        {port !== null && (
          <div className="space-y-3 text-xs" data-testid="gui-port-form">
            <p className="text-muted" data-keep-visible>{t('guiPort.hintShort')}</p>
            <Field label={t('guiPort.newPort')} hint={t('guiPort.newPortHint')} required className="w-40">
              <TextInput value={port} inputMode="numeric" onChange={(e) => { setCheck(null); setPort(e.target.value.replace(/[^0-9]/g, '').slice(0, 5)); }} data-testid="gui-port-input" />
            </Field>
            {err && <Notice tone="danger" size="xs" role="alert" testId="gui-port-error">{err}</Notice>}

            {check && (
              <>
                <DataTable
                  dense
                  rows={check.nodes}
                  rowKey={(n) => n.name}
                  testId="gui-port-check-nodes"
                  columns={[
                    {
                      key: 'node',
                      header: t('guiPort.nodeCol'),
                      className: 'whitespace-nowrap',
                      render: (n) => (
                        <span className="inline-flex flex-wrap items-center gap-1.5">
                          <span className="font-medium">{n.name}</span>
                          <span className="font-mono text-muted">{n.address}:{n.port}</span>
                          {n.holder && <StatusBadge tone="info" dot={false} label={t('guiPort.vipHolder')} />}
                        </span>
                      ),
                    },
                    { key: 'state', header: t('guiPort.stateCol'), render: (n) => <Notice tone={n.free ? 'ok' : 'danger'} size="xs">{loc(n.message, n.message_en)}</Notice> },
                  ]}
                />
                <Notice tone={check.ok ? (checkChanges ? 'ok' : 'neutral') : 'danger'} size="xs" testId="gui-port-check-result">
                  {!checkChanges ? t('guiPort.already') : check.ok ? t('guiPort.allFree') : t('guiPort.notFree')}
                </Notice>
                {check.ok && checkChanges && (
                  <>
                    <div>
                      <p className="mb-1.5 font-medium">{t('guiPort.stepsTitle')}</p>
                      <Stepper steps={[1, 2, 3, 4].map((n) => ({ id: `s${n}`, title: t(`guiPort.step${n}`) }))} testId="gui-port-steps" />
                      {data.vip && <MetaList className="mt-1" items={[{ label: t('guiPort.newAddress'), value: <span className="font-mono">{urlWithPort(data.vip, check.port)}</span> }]} />}
                    </div>
                    {!!check.settings?.length && (
                      <Notice variant="strip" tone="warn">
                        <Notice tone="warn" size="xs">{t('guiPort.settingsTitle')}</Notice>
                        <ul className="list-disc pl-9">{check.settings.map((s) => <li key={s.key}>{loc(s.label, s.label_en)}</li>)}</ul>
                      </Notice>
                    )}
                    {check.cloud && (
                      <div className="space-y-1.5 rounded-md border border-border p-2" data-keep-visible data-testid="gui-port-cloud">
                        <p className="font-medium">{t('guiPort.cloudTitle')} ({check.cloud})</p>
                        <p>{loc(check.cloud_note, check.cloud_note_en)}</p>
                        <label className="flex cursor-pointer items-center gap-2">
                          <input type="checkbox" checked={cloudAck} onChange={(e) => setCloudAck(e.target.checked)} data-testid="gui-port-cloud-ack" />
                          {t('guiPort.cloudAck')}
                        </label>
                      </div>
                    )}
                    <Field label={t('assurance.continuity.nodes.adminPassword')} hint={t('assurance.continuity.nodes.adminPasswordHint')}>
                      <TextInput type="password" autoComplete="current-password" value={pw} onChange={(e) => setPw(e.target.value)} data-testid="gui-port-password" />
                    </Field>
                  </>
                )}
              </>
            )}
          </div>
        )}
      </Modal>
    </Card>
  );
}
