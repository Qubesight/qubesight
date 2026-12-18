// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Archive location card (2.0.140): move the product-managed archive to the witness node or to the company S3, watch the steps, cut over, roll back,
// remove the old store. One state machine on the server (docs/IMMUTABLE_ARCHIVE.md "Archive on the witness", "Moving the archive to your own S3").

import React, { useEffect, useState } from 'react';
import { useI18n } from '@/i18n';
import { Card } from '@/components/ui/Card';
import Notice from '@/components/ui/Notice';
import StatusBadge from '@/components/ui/StatusBadge';
import InfoHint from '@/components/ui/InfoHint';
import { Btn, Field, Modal, StatusIcon, TextInput, apiCall, fmtBytes, fmtTime, useApi, type Status } from '../shared';
import { fmtDate } from '@/lib/format';

const BASE = '/api/v1/assurance/cluster/archive/move';

interface Step { key: string; phase: string; tr: string; en: string; state: 'pending' | 'running' | 'done' | 'failed' | 'skipped'; detail?: string; detail_en?: string }
interface Progress { bytes_total: number; bytes_done: number; files_total: number; files_done: number; rate_bps: number; eta_sec: number }
interface Move {
  id: number; target: 'witness' | 's3'; state: string; step: string; steps: Step[]; progress: Progress; started_by: string; started_at: string;
  keep_until?: string; retired_at?: string; retired_by?: string; error?: string; error_en?: string;
}
interface Reco { witness: boolean; witness_node?: string; s3: boolean; node?: string }
interface Line { tr: string; en: string; count: number; bytes?: number }
interface Problem { key: string; severity: 'fail' | 'warn' | 'info'; tr: string; en: string }
interface Plan {
  ok: boolean; problems: Problem[]; moves: Line[]; not_moved: Line[]; estimate_seconds: number; window_seconds: number; single_copy_warning: boolean; text: string; text_en: string;
}
type Dialog = null | { kind: 'plan'; target: 'witness' | 's3' } | { kind: 'retire' } | { kind: 'rollback' } | { kind: 'cutover' } | { kind: 'retry' };

const stepStatus = (s: Step['state']): Status => (s === 'done' ? 'pass' : s === 'failed' ? 'fail' : s === 'running' ? 'warn' : 'info');
const active = (s: string) => ['running', 'ready', 'window', 'switched', 'verifying', 'failed'].includes(s);
const DISMISS_KEY = 'qs-archive-move-dismissed';

export default function ArchiveMoveCard({ isAdmin, mode, clusterName }: { isAdmin: boolean; mode?: string; clusterName?: string }) {
  const { t, locale } = useI18n();
  const { data, reload } = useApi<{ move: Move | null; recommendation: Reco }>(BASE, 4000);
  const [dialog, setDialog] = useState<Dialog>(null);
  const [dismissed, setDismissed] = useState(false);
  useEffect(() => { try { setDismissed(window.localStorage.getItem(DISMISS_KEY) === '1'); } catch { /* storage blocked */ } }, []);
  const loc = (tr?: string, en?: string) => (locale === 'en' && en) || tr || '';
  if (!data) return null;
  const mv = data.move;
  const reco = data.recommendation;
  const live = mv && active(mv.state);
  const show = !!mv || reco.witness || reco.s3 || mode === 'local';
  if (!show) return null;

  const dismiss = () => { setDismissed(true); try { window.localStorage.setItem(DISMISS_KEY, '1'); } catch { /* ignore */ } };
  const pct = mv && mv.progress.bytes_total > 0 ? Math.min(100, Math.round((mv.progress.bytes_done * 100) / mv.progress.bytes_total)) : 0;

  return (
    <Card variant="setting" heading={t('archiveMove.title')} description={t('archiveMove.positioningShort')} info={t('archiveMove.positioning')} testId="archive-move-card"
      footer={isAdmin && !live ? (
        <div className="flex flex-wrap gap-2">
          {reco.witness && <Btn onClick={() => setDialog({ kind: 'plan', target: 'witness' })} testId="archive-move-witness">{t('archiveMove.toWitness')}</Btn>}
          {reco.s3 && <Btn onClick={() => setDialog({ kind: 'plan', target: 's3' })} testId="archive-move-s3">{t('archiveMove.toS3')}</Btn>}
        </div>
      ) : undefined}>
      <div className="space-y-3 text-xs">
        {reco.witness && !live && !dismissed && !mv?.state?.startsWith('kept') && (
          <Notice tone="warn" size="xs" testId="archive-move-reco">
            <span className="flex flex-wrap items-center gap-2">
              <span>{t('archiveMove.recoWitness', { node: reco.node || '—' })}</span>
              <button type="button" className="text-primary hover:underline" onClick={dismiss} data-testid="archive-move-reco-dismiss">{t('archiveMove.recoDismiss')}</button>
            </span>
          </Notice>
        )}
        {mv && (
          <div className="space-y-2 rounded-md border border-border p-3" data-testid="archive-move-job" data-state={mv.state}>
            <div className="flex flex-wrap items-center gap-2">
              <StatusBadge tone={mv.state === 'failed' ? 'danger' : mv.state === 'kept' || mv.state === 'retired' ? 'ok' : mv.state === 'rolled_back' ? 'neutral' : 'running'} label={t(`archiveMove.state_${mv.state}`)} />
              <span className="font-medium">{mv.target === 'witness' ? t('archiveMove.toWitness') : t('archiveMove.toS3')}</span>
              <span className="text-muted">{t('archiveMove.startedBy', { who: mv.started_by })}</span>
              <span className="text-muted tabular-nums">{fmtTime(mv.started_at)}</span>
            </div>
            {mv.state === 'running' && mv.progress.bytes_total > 0 && (
              <div data-testid="archive-move-progress">
                <div className="h-1.5 rounded bg-border overflow-hidden"><div className="h-full bg-primary" style={{ width: `${pct}%` }} /></div>
                <p className="mt-1 text-muted tabular-nums">{t('archiveMove.progress', { done: fmtBytes(mv.progress.bytes_done), total: fmtBytes(mv.progress.bytes_total), rate: fmtBytes(mv.progress.rate_bps), eta: `${Math.ceil(mv.progress.eta_sec / 60)} min` })}</p>
              </div>
            )}
            <ul className="divide-y divide-border">
              {mv.steps.map((s) => (
                <li key={s.key} className="py-1.5 flex gap-2" data-testid={`archive-move-step-${s.key}`} data-state={s.state}>
                  <StatusIcon status={stepStatus(s.state)} className="w-4 h-4 mt-px shrink-0" />
                  <div className="min-w-0">
                    <p className={s.state === 'pending' ? 'text-muted' : ''}>{loc(s.tr, s.en)}</p>
                    {s.detail && <p className={`break-words ${s.state === 'failed' ? 'text-danger' : 'text-muted'}`}>{loc(s.detail, s.detail_en)}</p>}
                  </div>
                </li>
              ))}
            </ul>
            {mv.error && <Notice tone="danger" size="xs" role="alert">{loc(mv.error, mv.error_en)}</Notice>}
            {mv.state === 'retired' && mv.retired_at && (
              <p className="text-muted" data-testid="archive-move-retired-note">{t(mv.retired_by ? 'archiveMove.retiredNoteBy' : 'archiveMove.retiredNote', { date: fmtDate(mv.retired_at), who: mv.retired_by || '' })}</p>
            )}
            {mv.keep_until && mv.state === 'kept' && <p className="text-muted">{t('archiveMove.keepUntil', { date: fmtDate(mv.keep_until) })}</p>}
            {isAdmin && (
              <div className="flex flex-wrap gap-2 pt-1">
                {(mv.state === 'failed' || mv.state === 'rolled_back') && <Btn variant="primary" onClick={() => setDialog({ kind: 'retry' })} testId="archive-move-retry">{t('archiveMove.retryBtn')}</Btn>}
                {mv.state === 'ready' && <Btn variant="primary" onClick={() => setDialog({ kind: 'cutover' })} testId="archive-move-cutover">{t('archiveMove.cutoverBtn')}</Btn>}
                {['running', 'ready', 'failed', 'window', 'switched', 'verifying', 'kept'].includes(mv.state) && <Btn onClick={() => setDialog({ kind: 'rollback' })} testId="archive-move-rollback">{t('archiveMove.rollbackBtn')}</Btn>}
                {mv.state === 'kept' && <Btn variant="danger" onClick={() => setDialog({ kind: 'retire' })} testId="archive-move-retire">{t('archiveMove.retireBtn')}</Btn>}
              </div>
            )}
          </div>
        )}
      </div>
      {dialog && <MoveDialog dialog={dialog} clusterName={clusterName || 'qubesight'} onClose={(changed) => { setDialog(null); if (changed) void reload(); }} />}
    </Card>
  );
}

function MoveDialog({ dialog, clusterName, onClose }: { dialog: NonNullable<Dialog>; clusterName: string; onClose: (changed: boolean) => void }) {
  const { t, locale } = useI18n();
  const [f, setF] = useState({ endpoint: '', bucket: '', region: '', access_key: '', secret: '', secure: true, backups: false, dir: '', password: '', confirm: '' });
  const [plan, setPlan] = useState<Plan | null>(null);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  const set = (k: keyof typeof f) => (e: React.ChangeEvent<HTMLInputElement>) => setF({ ...f, [k]: e.target.type === 'checkbox' ? e.target.checked : e.target.value });
  const loc = (tr?: string, en?: string) => (locale === 'en' && en) || tr || '';
  const target = dialog.kind === 'plan' ? dialog.target : 's3';
  const body = () => ({
    target,
    params: { endpoint: f.endpoint, bucket: f.bucket, region: f.region, access_key: f.access_key, secure: f.secure, include_backups: f.backups, data_dir: f.dir || undefined },
    secret_key: f.secret,
  });
  const doPlan = async () => {
    setBusy(true); setErr('');
    const r = await apiCall<Plan>('POST', `${BASE}/plan`, body(), 180000);
    setBusy(false);
    if (!r.ok || !r.data) return setErr(r.error);
    setPlan(r.data);
  };
  const act = async (action: string, extra: Record<string, unknown> = {}) => {
    setBusy(true); setErr('');
    const r = await apiCall('POST', BASE, { action, admin_password: f.password, ...extra }, 120000);
    setF((x) => ({ ...x, password: '', secret: '' }));
    setBusy(false);
    if (!r.ok) return setErr(r.error);
    onClose(true);
  };
  const pwField = <Field label={t('archiveMove.f_password')}><TextInput type="password" autoComplete="current-password" value={f.password} onChange={set('password')} data-testid="archive-move-password" /></Field>;

  if (dialog.kind === 'plan') {
    const s3 = target === 's3';
    return (
      <Modal open wide onClose={() => onClose(false)} title={t(s3 ? 'archiveMove.toS3' : 'archiveMove.toWitness')}
        footer={<>
          <Btn onClick={() => onClose(false)}>{t('archiveMove.cancel')}</Btn>
          <Btn onClick={doPlan} loading={busy && !plan} testId="archive-move-plan">{t('archiveMove.planBtn')}</Btn>
          {plan?.ok && <Btn variant="primary" onClick={() => act('start', body())} loading={busy} disabled={!f.password} testId="archive-move-start">{t('archiveMove.startBtn')}</Btn>}
        </>}>
        <div className="space-y-3 text-xs">
          {!s3 && <Notice tone="warn" size="xs">{t('archiveMove.witnessBoth')}</Notice>}
          {s3 && (
            <>
              <Notice tone="warn" size="xs">{t('archiveMove.needCap')}</Notice>
              <div className="grid sm:grid-cols-2 gap-3">
                <Field label={t('archiveMove.f_endpoint')}><TextInput value={f.endpoint} onChange={set('endpoint')} data-testid="archive-move-endpoint" placeholder="s3.example.com:443" /></Field>
                <Field label={t('archiveMove.f_bucket')}><TextInput value={f.bucket} onChange={set('bucket')} data-testid="archive-move-bucket" /></Field>
                <Field label={t('archiveMove.f_region')}><TextInput value={f.region} onChange={set('region')} placeholder="us-east-1" /></Field>
                <Field label={t('archiveMove.f_access')}><TextInput value={f.access_key} onChange={set('access_key')} autoComplete="off" /></Field>
                <Field label={t('archiveMove.f_secret')}><TextInput type="password" value={f.secret} onChange={set('secret')} autoComplete="new-password" /></Field>
              </div>
              <label className="flex items-center gap-2"><input type="checkbox" checked={f.secure} onChange={set('secure')} />{t('archiveMove.f_secure')}</label>
              <label className="flex items-center gap-2"><input type="checkbox" checked={f.backups} onChange={set('backups')} />{t('archiveMove.f_backups')}<InfoHint text={t('archiveMove.f_backupsHint')} /></label>
            </>
          )}
          {!s3 && <Field label={t('archiveMove.f_dir')}><TextInput value={f.dir} onChange={set('dir')} placeholder="/srv/qubesight-archive" /></Field>}
          {err && <Notice tone="danger" size="xs" role="alert">{err}</Notice>}
          {plan && (
            <div className="space-y-2" data-testid="archive-move-plan-result">
              <p className="font-medium">{t('archiveMove.planTitle')}</p>
              <p data-keep-visible>{loc(plan.text, plan.text_en)}</p>
              <p className="text-muted" data-keep-visible>{t('archiveMove.planTime', { min: Math.ceil(plan.estimate_seconds / 60), win: Math.ceil(plan.window_seconds / 60) })}</p>
              {plan.problems.map((p) => <Notice key={p.key + p.tr} tone={p.severity === 'fail' ? 'danger' : p.severity === 'warn' ? 'warn' : 'info'} size="xs">{loc(p.tr, p.en)}</Notice>)}
              <p className="font-medium">{t('archiveMove.planMoves')}</p>
              <ul className="list-disc pl-5">{plan.moves.map((l, i) => <li key={i}>{loc(l.tr, l.en)}{l.count ? ` (${l.count})` : ''}</li>)}</ul>
              <p className="font-medium">{t('archiveMove.planNot')}</p>
              <ul className="list-disc pl-5">{plan.not_moved.map((l, i) => <li key={i}>{loc(l.tr, l.en)}{l.count ? ` (${l.count})` : ''}</li>)}</ul>
              {plan.single_copy_warning && <Notice tone="warn" size="xs">{t('archiveMove.singleCopy')}</Notice>}
              {!plan.ok && <Notice tone="danger" size="xs">{t('archiveMove.planBlocked')}</Notice>}
              {pwField}
            </div>
          )}
        </div>
      </Modal>
    );
  }
  const retire = dialog.kind === 'retire';
  return (
    <Modal open onClose={() => onClose(false)} title={t(retire ? 'archiveMove.retireBtn' : dialog.kind === 'rollback' ? 'archiveMove.rollbackBtn' : dialog.kind === 'retry' ? 'archiveMove.retryBtn' : 'archiveMove.cutoverBtn')}
      footer={<>
        <Btn onClick={() => onClose(false)}>{t('archiveMove.cancel')}</Btn>
        <Btn variant={retire ? 'danger' : 'primary'} loading={busy} disabled={!f.password || (retire && f.confirm !== clusterName)} testId="archive-move-confirm"
          onClick={() => act(retire ? 'retire' : dialog.kind, retire ? { confirm_name: f.confirm } : {})}>
          {t(retire ? 'archiveMove.retireBtn' : dialog.kind === 'rollback' ? 'archiveMove.rollbackBtn' : dialog.kind === 'retry' ? 'archiveMove.retryBtn' : 'archiveMove.cutoverBtn')}
        </Btn>
      </>}>
      <div className="space-y-3 text-xs">
        {retire && <Notice tone="danger" size="xs">{t('archiveMove.retireWarn')}</Notice>}
        {dialog.kind === 'rollback' && <p className="text-muted" data-keep-visible>{t('archiveMove.reverseNote')}</p>}
        {retire && <Field label={t('archiveMove.f_confirmName')}><TextInput value={f.confirm} onChange={set('confirm')} placeholder={clusterName} data-testid="archive-move-confirm-name" /></Field>}
        {pwField}
        {err && <Notice tone="danger" size="xs" role="alert">{err}</Notice>}
      </div>
    </Modal>
  );
}
