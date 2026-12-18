// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Settings -> Assistant -> Local assistant: the model (2.0.141). The product ships no language model; an admin uploads a GGUF file (chunked, resumable,
// lib/modelUpload.ts), activates a file the operator dropped into the models volume's incoming/ folder, checks the model's fitness and removes it.
// Everyone sees the active model; only admins see the upload state and the actions (the server enforces it too).

import React, { useCallback, useEffect, useRef, useState } from 'react';
import { FolderOpen, Pause, Play, ShieldCheck, Trash2, Upload, X } from 'lucide-react';
import { useI18n } from '@/i18n';
import { fetchWithRetry } from '@/lib/api';
import { fmtBytes, fmtDateTime, fmtFixed } from '@/lib/format';
import {
  MODEL_API, assistantNeedsUpdate, checkTone, modelErrorCode, nodeModelState, modelErrorText, outdatedNodes, shortSha,
  type AssistantContext, type AssistantDefinition, type IncomingFile, type ModelActivation, type NodeModelFields, type ModelCheck, type ModelErrBody, type ModelManifest, type ModelUploadLimits, type ReadyModels, type ServerModelUpload,
} from '@/lib/localModel';
import {
  browserDeps, isGgufName, runModelUpload, uploadPercent, watchVerifying,
  type UploadCtl, type UploadOutcome, type UploadPhase,
} from '@/lib/modelUpload';
import { useConfirm } from '@/components/ui/ConfirmModal';
import InfoHint from '@/components/ui/InfoHint';
import { Card, CardHeader } from '@/components/ui/Card';
import MetaList from '@/components/ui/MetaList';
import Notice from '@/components/ui/Notice';
import StatusBadge from '@/components/ui/StatusBadge';
import { Btn } from '@/components/assurance/shared';
import AssistantContextControl from '@/components/threats/AssistantContextControl';

/** The slice of the assistant status this card reads. */
export interface ModelStatus {
  local_models_dir: boolean;
  model_file: boolean;
  model_name: string;
  model_size: number;
  active_model?: ModelManifest | null;
  model_check?: ModelCheck | null;
  model_upload?: ServerModelUpload | null;
  /** The activation of an incoming/ file that runs (or ended in the last 10 minutes) on this node. */
  model_activation?: ModelActivation | null;
  model_limits?: ModelUploadLimits;
  /** The start script of this node's assistant service: while it is `outdated` (2.0.140 or earlier) a model change would never be loaded. */
  definition?: AssistantDefinition | null;
  /** The local model's context size and its memory estimates (2.0.141). */
  context?: AssistantContext | null;
  cluster?: boolean;
  nodes?: (NodeModelFields & { node: string; service: boolean; stale?: boolean })[];
}

interface Job {
  filename: string;
  size: number;
  sent: number;
  inflight: number;
  phase: UploadPhase | 'paused';
  resumedFrom: number;
}

type Msg = { ok: boolean; text: string } | null;

const SOURCES = ['upload', 'server', 'install', 'adopted', 'peer'];

export default function AssistantModelCard({ st, canEdit, reload }: { st: ModelStatus; canEdit: boolean; reload: () => Promise<void> }) {
  const { t, locale } = useI18n();
  const [ask, confirmEl] = useConfirm();
  const [job, setJob] = useState<Job | null>(null);
  const [msg, setMsg] = useState<Msg>(null);
  const [busy, setBusy] = useState(false);
  const [incoming, setIncoming] = useState<ReadyModels | null>(null);
  const [showIncoming, setShowIncoming] = useState(false);
  const fileInput = useRef<HTMLInputElement>(null);
  const file = useRef<File | null>(null);
  const ctl = useRef<UploadCtl | null>(null);
  const watching = useRef('');
  const uploadId = useRef('');
  const mounted = useRef(true);
  useEffect(() => () => { mounted.current = false; ctl.current && (ctl.current.stop = 'pause'); ctl.current?.abort?.(); ctl.current?.wake?.(); }, []);

  const active = st.active_model;
  const hasModel = st.model_file;
  const running = !!job && job.phase !== 'paused';
  const server = st.model_upload;
  const err = useCallback((code: string, body?: ModelErrBody | null) => modelErrorText(t, locale, code, body), [t, locale]);
  const fail = useCallback((code: string, body?: ModelErrBody | null) => setMsg({ ok: false, text: err(code, body) }), [err]);

  // The browser warns before a tab holding a running upload is closed.
  useEffect(() => {
    if (!running) return undefined;
    const h = (e: BeforeUnloadEvent) => { e.preventDefault(); e.returnValue = ''; };
    window.addEventListener('beforeunload', h);
    return () => window.removeEventListener('beforeunload', h);
  }, [running]);

  // The fitness check runs in the background: refresh the status until it ends.
  const checking = !!st.model_check?.running;
  useEffect(() => {
    if (!checking) return undefined;
    const id = window.setInterval(() => void reload(), 3000);
    return () => window.clearInterval(id);
  }, [checking, reload]);

  // Activating an incoming file runs on the server (hashing a large file takes minutes): the card polls the status while it runs and reports the end.
  const act = st.model_activation;
  const actRunning = act?.state === 'running';
  useEffect(() => {
    if (!actRunning) return undefined;
    const id = window.setInterval(() => void reload(), 2000);
    return () => window.clearInterval(id);
  }, [actRunning, reload]);
  const actSeen = useRef<string>('');
  useEffect(() => {
    if (!act) return;
    const key = `${act.started_at}|${act.state}`;
    const wasRunning = actSeen.current.endsWith('|running') && actSeen.current.startsWith(`${act.started_at}|`);
    actSeen.current = key;
    if (!wasRunning || act.state === 'running') return;
    if (act.state === 'done') { setMsg({ ok: true, text: t('assistant.model.incoming.activated', { name: act.model || act.file.replace(/\.gguf$/i, '') }) }); setShowIncoming(false); }
    else setMsg({ ok: false, text: modelErrorText(t, locale, act.code || 'refused', { error: act.error, error_en: act.error_en }) });
  }, [act, t, locale]);

  const finish = useCallback(async (out: UploadOutcome, name: string) => {
    if (!mounted.current) return;
    if (out.kind === 'done') {
      setJob(null);
      file.current = null;
      setMsg({ ok: true, text: t('assistant.model.upload.done', { name }) });
      await reload();
    } else if (out.kind === 'failed') {
      setJob(null);
      fail(out.code, out.body);
      await reload();
    } else if (out.kind === 'cancelled') {
      setJob(null);
      file.current = null;
      setMsg({ ok: true, text: t('assistant.model.upload.removed') });
      await reload();
    } else {
      setJob((j) => (j ? { ...j, phase: 'paused', inflight: 0 } : j));
    }
  }, [fail, reload, t]);

  const start = useCallback(async (f: File) => {
    const c: UploadCtl = { stop: null };
    ctl.current = c;
    file.current = f;
    uploadId.current = '';
    setMsg(null);
    setJob({ filename: f.name, size: f.size, sent: 0, inflight: 0, phase: 'preparing', resumedFrom: 0 });
    const out = await runModelUpload(browserDeps(), f, c, {
      phase: (p) => setJob((j) => (j ? { ...j, phase: p } : j)),
      progress: (sent, inflight) => setJob((j) => (j ? { ...j, sent, inflight } : j)),
      resumed: (from) => setJob((j) => (j ? { ...j, resumedFrom: from } : j)),
      started: (id) => { uploadId.current = id; },
    });
    if (ctl.current === c) await finish(out, f.name.replace(/\.gguf$/i, ''));
  }, [finish]);

  // After a page reload the server may still be verifying an upload: watch it to its end.
  useEffect(() => {
    if (!canEdit || job || !server || server.state !== 'verifying' || watching.current === server.id) return;
    watching.current = server.id;
    const c: UploadCtl = { stop: null };
    ctl.current = c;
    setJob({ filename: server.filename, size: server.size, sent: server.size, inflight: 0, phase: 'verifying', resumedFrom: 0 });
    void watchVerifying(browserDeps(), server.id, c).then(async (out) => {
      watching.current = '';
      if (ctl.current === c) await finish(out, server.filename.replace(/\.gguf$/i, ''));
    });
  }, [canEdit, job, server, finish]);

  const pick = async (f: File | undefined) => {
    if (!f) return;
    if (!isGgufName(f.name)) { fail('not_gguf'); return; }
    if (st.model_limits?.max_upload_bytes && f.size > st.model_limits.max_upload_bytes) { fail('too_large'); return; }
    // A paused/unfinished upload of this very file is resumed by the server (name + size + head hash); only a replacement of a live model asks first.
    const resuming = !!server && server.filename === f.name && server.size === f.size;
    if (hasModel && !resuming) {
      const ok = await ask({
        title: t('assistant.model.replace.title'),
        body: t('assistant.model.replace.body', { name: st.model_name || t('assistant.model.localShort') }),
        confirmLabel: t('assistant.model.replace.confirm'),
        tone: 'primary',
      });
      if (!ok) return;
    }
    void start(f);
  };

  const pause = () => { const c = ctl.current; if (c) { c.stop = 'pause'; c.abort?.(); c.wake?.(); } };
  const resume = () => { if (file.current) void start(file.current); else fileInput.current?.click(); };
  const cancelUpload = async () => {
    const c = ctl.current;
    const id = uploadId.current || server?.id;
    uploadId.current = '';
    if (c) { c.stop = 'cancel'; c.abort?.(); c.wake?.(); }
    ctl.current = null;
    // The engine's own DELETE is not sent for a paused run, so cancel the server record here (also for a record found after a reload).
    if (id) {
      const r = await fetchWithRetry<ModelErrBody>(`${MODEL_API}/uploads/${encodeURIComponent(id)}`, { method: 'DELETE', maxRetries: 0 });
      if (!r.ok) fail(modelErrorCode(r.status, (r.data ?? r.errorBody) as ModelErrBody), (r.data ?? r.errorBody) as ModelErrBody);
      else setMsg({ ok: true, text: t('assistant.model.upload.removed') });
    }
    setJob(null);
    file.current = null;
    await reload();
  };

  // The ready list is always read fresh: the client's 60 s GET cache is only cleared for the exact path of a change (the deactivate POST does not name /incoming),
  // so a cached read right after Deactivate kept the old model as "Active" (build-12 lab finding F-stale).
  const loadIncoming = useCallback(async () => {
    const r = await fetchWithRetry<ReadyModels & ModelErrBody>(`${MODEL_API}/incoming`, { maxRetries: 0, bypassCache: true, useCache: false });
    if (!mounted.current) return;
    if (r.ok && r.data) setIncoming({ dir: r.data.dir || '', container: r.data.container || '', runtime: r.data.runtime || '', active: r.data.active ?? null, files: r.data.files ?? [] });
    else fail(modelErrorCode(r.status, (r.data ?? r.errorBody) as ModelErrBody), (r.data ?? r.errorBody) as ModelErrBody);
  }, [fail]);
  // An open ready list follows the status: whenever the active model, an activation or an upload changes (an activation ended, a model was deactivated or removed,
  // an upload finished, the cluster's copy arrived) the list is read again, so it can never say "Active" for a model the card above no longer shows.
  const listSig = `${hasModel ? 1 : 0}|${active?.sha256 ?? ''}|${active?.added_at ?? ''}|${act?.started_at ?? ''}|${act?.state ?? ''}|${server?.id ?? ''}|${server?.state ?? ''}`;
  const listSeen = useRef(listSig);
  useEffect(() => {
    if (listSeen.current === listSig) return;
    listSeen.current = listSig;
    if (showIncoming) void loadIncoming();
  }, [listSig, showIncoming, loadIncoming]);
  const toggleIncoming = async () => {
    const next = !showIncoming;
    setShowIncoming(next);
    if (next) await loadIncoming();
  };
  const activate = async (f: IncomingFile) => {
    if (hasModel) {
      const ok = await ask({ title: t('assistant.model.replace.title'), body: t('assistant.model.replace.body', { name: st.model_name || t('assistant.model.localShort') }), confirmLabel: t('assistant.model.replace.confirm'), tone: 'primary' });
      if (!ok) return;
    }
    setBusy(true);
    setMsg(null);
    try {
      const r = await fetchWithRetry<ModelErrBody>(`${MODEL_API}/incoming/activate`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ name: f.name }), maxRetries: 0 });
      // 202: the server verifies and installs the file in the background; the status (model_activation) reports progress and the end.
      if (!r.ok) fail(modelErrorCode(r.status, (r.data ?? r.errorBody) as ModelErrBody), (r.data ?? r.errorBody) as ModelErrBody);
      await reload();
    } finally { setBusy(false); }
  };

  // Delete one file of the incoming folder (the active model is not in this list and is never touched by the server).
  const removeIncoming = async (f: IncomingFile) => {
    const ok = await ask({
      title: t('assistant.model.incoming.deleteTitle', { name: f.name }),
      body: t('assistant.model.incoming.deleteBody', { name: f.name, size: fmtBytes(f.size) }),
      confirmLabel: t('assistant.model.incoming.deleteConfirm'),
      tone: 'danger',
    });
    if (!ok) return;
    setBusy(true);
    setMsg(null);
    try {
      const r = await fetchWithRetry<ModelErrBody>(`${MODEL_API}/incoming?name=${encodeURIComponent(f.name)}`, { method: 'DELETE', maxRetries: 0 });
      if (r.ok) setMsg({ ok: true, text: t('assistant.model.incoming.deleted', { name: f.name }) });
      else if (r.status === 404) setMsg({ ok: false, text: t('assistant.model.incoming.gone', { name: f.name }) });
      else fail(modelErrorCode(r.status, (r.data ?? r.errorBody) as ModelErrBody), (r.data ?? r.errorBody) as ModelErrBody);
      await loadIncoming();
    } finally { setBusy(false); }
  };

  const runCheck = async () => {
    setBusy(true);
    setMsg(null);
    try {
      const r = await fetchWithRetry<ModelErrBody>(`${MODEL_API}/check`, { method: 'POST', maxRetries: 0 });
      if (r.ok) setMsg({ ok: true, text: t('assistant.model.check.started') });
      else fail(modelErrorCode(r.status, (r.data ?? r.errorBody) as ModelErrBody), (r.data ?? r.errorBody) as ModelErrBody);
      await reload();
    } finally { setBusy(false); }
  };

  // Deactivate: the local model is turned off, the file stays in the ready models (it is deleted there like any other). Never a delete of the active model.
  const deactivate = async () => {
    const name = st.model_name || t('assistant.model.localShort');
    const ok = await ask({
      title: t('assistant.model.incoming.deactivateTitle', { name }),
      body: t('assistant.model.incoming.deactivateBody'),
      confirmLabel: t('assistant.model.incoming.deactivateConfirm'),
      tone: 'primary',
    });
    if (!ok) return;
    setBusy(true);
    setMsg(null);
    try {
      const r = await fetchWithRetry<ModelErrBody>(`${MODEL_API}/deactivate`, { method: 'POST', maxRetries: 0 });
      if (r.ok) setMsg({ ok: true, text: t('assistant.model.incoming.deactivated', { name }) });
      else fail(modelErrorCode(r.status, (r.data ?? r.errorBody) as ModelErrBody), (r.data ?? r.errorBody) as ModelErrBody);
      await reload();
      if (showIncoming) await loadIncoming();
    } finally { setBusy(false); }
  };

  const source = active?.source && SOURCES.includes(active.source) ? t(`assistant.model.source.${active.source}`) : active?.source || '';
  const idle = !running && !busy && !actRunning;
  const unfinished = !job && !!server && server.state === 'receiving';
  const chk = st.model_check;
  // An assistant service created by 2.0.140 or earlier keeps its old start script after a patch (it lives in the compose file): it would never load an uploaded model,
  // so the server refuses model changes (409 assistant_update_required) and this card names the action instead of offering the form.
  const outdated = assistantNeedsUpdate(st);
  const staleNodes = outdatedNodes(st.nodes);
  // Cluster: how many full nodes hold the cluster's current model.
  const fullNodes = (st.nodes ?? []).filter((n) => n.service);
  const nodesSummary = st.cluster && fullNodes.length > 1
    ? t('assistant.model.nodesSummary', { n: fullNodes.filter((n) => !n.stale && nodeModelState(n) === 'same').length, m: fullNodes.length })
    : '';

  const activeBody = !st.local_models_dir ? (
    <p className="flex flex-wrap items-center gap-1 text-sm text-muted" data-testid="assistant-model-novolume">
      {t('assistant.card.noModelsVolume')}
      <InfoHint text={t('assistant.card.noLocalDir')} />
    </p>
  ) : hasModel ? (
    <MetaList
      layout="grid"
      items={[
        { label: t('assistant.model.f.name'), value: <span className="font-mono text-xs break-all" data-testid="assistant-model-name">{st.model_name || active?.name}</span> },
        { label: t('assistant.model.f.size'), value: fmtBytes(st.model_size || active?.size) },
        { label: t('assistant.model.f.source'), value: source, hidden: !source },
        { label: t('assistant.model.f.added'), value: active?.added_at ? fmtDateTime(active.added_at) : null, hidden: !active?.added_at },
        { label: t('assistant.model.f.by'), value: active?.added_by, hidden: !active?.added_by },
        { label: t('assistant.model.f.nodes'), value: nodesSummary, hidden: !nodesSummary },
        { label: t('assistant.model.f.sha'), value: active?.sha256 ? <span className="font-mono text-xs" title={active.sha256}>{shortSha(active.sha256)}</span> : null, hidden: !active?.sha256 },
      ]}
    />
  ) : (
    <div className="space-y-1" data-testid="assistant-model-empty">
      <p className="flex flex-wrap items-center gap-1.5 text-sm font-medium text-foreground">
        <StatusBadge tone="warn" label={t('assistant.model.none')} />
        <InfoHint text={t('assistant.model.noneHint')} />
      </p>
      <p className="text-xs text-muted">{t('assistant.model.noneLine')}</p>
    </div>
  );

  const pct = job ? (job.phase === 'verifying' ? 100 : uploadPercent(job.size, job.sent, job.inflight)) : 0;
  const phaseText = job
    ? job.phase === 'verifying' ? t('assistant.model.upload.verifying')
      : job.phase === 'retrying' ? t('assistant.model.upload.retrying')
        : job.phase === 'paused' ? t('assistant.model.upload.paused')
          : job.phase === 'preparing' ? t('assistant.model.upload.preparing')
            : t('assistant.model.upload.uploading')
    : '';

  return (
    <Card testId="assistant-model">
      {confirmEl}
      <CardHeader
        title={t('assistant.model.title')}
        info={t('assistant.model.info')}
        actions={chk?.verdict || chk?.running ? (
          <StatusBadge tone={checkTone(chk)} label={chk?.running ? t('assistant.model.check.running') : t(`assistant.model.check.v.${chk?.verdict}`)} testId="assistant-model-verdict" />
        ) : undefined}
      />
      <div className="space-y-3 p-4">
        <div className="grid items-start gap-4 lg:grid-cols-2">
          <div data-testid="assistant-model-active">{activeBody}</div>
          {hasModel && chk && (chk.verdict || chk.running) && <CheckDetails chk={chk} />}
        </div>

        {hasModel && st.context && <AssistantContextControl ctx={st.context} canEdit={canEdit} reload={reload} />}

        {outdated && canEdit && (
          <Notice tone="warn" role="status" testId="assistant-model-outdated">
            <div className="space-y-1.5">
              <p className="font-medium">{t('assistant.model.outdated.title')}</p>
              <p>{t('assistant.model.outdated.body')} <InfoHint text={t('assistant.model.outdated.why')} /></p>
              <p className="font-medium">{t('assistant.model.outdated.stepsTitle')}</p>
              <ul className="list-disc space-y-0.5 pl-4">
                <li data-testid="assistant-model-outdated-single">{t('assistant.model.outdated.single')}</li>
                {(st.cluster || staleNodes.length > 0) && <li data-testid="assistant-model-outdated-cluster">{t('assistant.model.outdated.cluster')}</li>}
              </ul>
              {staleNodes.length > 0 && <p data-testid="assistant-model-outdated-nodes">{t('assistant.model.outdated.nodes', { names: staleNodes.join(', ') })}</p>}
            </div>
          </Notice>
        )}
        {outdated && !canEdit && (
          <p className="text-xs text-muted" data-testid="assistant-model-outdated-readonly">{t('assistant.model.outdated.readOnly')}</p>
        )}
        {!outdated && canEdit && staleNodes.length > 0 && (
          <Notice tone="warn" role="status" testId="assistant-model-outdated-peers">
            <div className="space-y-1">
              <p>{t('assistant.model.outdated.nodes', { names: staleNodes.join(', ') })}</p>
              <p>{t('assistant.model.outdated.cluster')}</p>
            </div>
          </Notice>
        )}

        {job && (
          <div className="space-y-1.5 rounded-md border border-border bg-background/60 p-3" data-testid="assistant-model-progress" role="status">
            <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
              <span className="min-w-0 break-all font-medium text-foreground">{job.filename}</span>
              <span className="tabular-nums text-muted" data-testid="assistant-model-bytes">{t('assistant.model.upload.progress', { sent: fmtBytes(Math.min(job.size, job.sent + job.inflight)), total: fmtBytes(job.size), pct })}</span>
            </div>
            <div className="h-2 overflow-hidden rounded-full bg-surface-2" role="progressbar" aria-valuemin={0} aria-valuemax={100} aria-valuenow={pct} aria-label={t('assistant.model.upload.aria')}>
              <div className={`h-full ${job.phase === 'verifying' ? 'bg-primary/60' : 'bg-primary'}`} style={{ width: `${pct}%` }} />
            </div>
            <div className="flex flex-wrap items-center gap-2 text-xs text-muted">
              <span data-testid="assistant-model-phase">{phaseText}</span>
              {job.phase === 'verifying' && <InfoHint text={t('assistant.model.upload.verifyHint')} />}
              {job.resumedFrom > 0 && <span>{t('assistant.model.upload.resumedFrom', { from: fmtBytes(job.resumedFrom) })}</span>}
              <span className="ml-auto flex gap-1.5">
                {job.phase === 'paused'
                  ? <Btn size="sm" onClick={resume} testId="assistant-model-resume"><Play className="h-3.5 w-3.5" /> {t('assistant.model.upload.resume')}</Btn>
                  : job.phase !== 'verifying' && <Btn size="sm" onClick={pause} testId="assistant-model-pause"><Pause className="h-3.5 w-3.5" /> {t('assistant.model.upload.pause')}</Btn>}
                {job.phase !== 'verifying' && <Btn size="sm" variant="danger" onClick={() => void cancelUpload()} testId="assistant-model-cancel"><X className="h-3.5 w-3.5" /> {t('assistant.model.upload.cancel')}</Btn>}
              </span>
            </div>
          </div>
        )}

        {canEdit && unfinished && server && (
          <Notice tone="info" role="status" testId="assistant-model-unfinished">
            <span>{t('assistant.model.upload.unfinished', { name: server.filename, done: fmtBytes(server.received), total: fmtBytes(server.size) })}</span>
            <span className="ml-2 inline-flex gap-1.5">
              <Btn size="sm" onClick={() => fileInput.current?.click()} testId="assistant-model-unfinished-pick">{t('assistant.model.upload.pickSame')}</Btn>
              <Btn size="sm" variant="danger" onClick={() => void cancelUpload()} testId="assistant-model-unfinished-cancel">{t('assistant.model.upload.cancel')}</Btn>
            </span>
          </Notice>
        )}

        {canEdit && st.local_models_dir && !outdated && (
          <div className="flex flex-wrap items-center gap-2" data-testid="assistant-model-actions">
            <input ref={fileInput} type="file" accept=".gguf" className="sr-only" tabIndex={-1} aria-hidden data-testid="assistant-model-file"
              onChange={(e) => { const f = e.target.files?.[0]; e.target.value = ''; void pick(f); }} />
            <Btn variant="primary" disabled={!idle || !!job} onClick={() => fileInput.current?.click()} testId="assistant-model-upload">
              <Upload className="h-3.5 w-3.5" /> {hasModel ? t('assistant.model.upload.replace') : t('assistant.model.upload.start')}
            </Btn>
            <Btn disabled={!idle || !!job} onClick={() => void toggleIncoming()} testId="assistant-model-incoming-toggle">
              <FolderOpen className="h-3.5 w-3.5" /> {t('assistant.model.incoming.button')}
            </Btn>
            {hasModel && (
              <Btn disabled={!idle || !!job || checking} onClick={() => void runCheck()} testId="assistant-model-check">
                <ShieldCheck className="h-3.5 w-3.5" /> {t('assistant.model.check.button')}
              </Btn>
            )}
          </div>
        )}

        {canEdit && showIncoming && incoming && (
          <div className="rounded-md border border-border" data-testid="assistant-model-incoming">
            <p className="flex flex-wrap items-center gap-1 border-b border-border px-3 py-1.5 text-xs text-muted">
              <span>{t('assistant.model.incoming.title')}</span>
              <InfoHint text={t(incoming.runtime ? 'assistant.model.incoming.hint' : 'assistant.model.incoming.hintUnknown', { dir: incoming.dir || 'incoming/', container: incoming.container || t('assistant.model.incoming.containerName'), cp: incoming.runtime === 'podman' ? 'podman cp' : 'docker cp' })} />
            </p>
            <ul className="divide-y divide-border">
              {/* The active model is one row of the library, marked Active; it has no actions (it is replaced by activating another model, never deleted). */}
              {incoming.active && (
                <li className="flex flex-wrap items-center gap-2 bg-surface-2/40 px-3 py-1.5 text-xs" data-testid="assistant-model-ready-active">
                  <span className="min-w-0 flex-1 break-all font-mono">{incoming.active.file_name || incoming.active.name}</span>
                  <StatusBadge tone="ok" label={t('assistant.model.incoming.active')} />
                  <span className="tabular-nums text-muted">{fmtBytes(incoming.active.size)}</span>
                  {incoming.active.added_at && <span className="text-muted">{fmtDateTime(incoming.active.added_at)}</span>}
                  <Btn size="sm" disabled={!idle || !!job} onClick={() => void deactivate()} testId="assistant-model-deactivate">{t('assistant.model.incoming.deactivate')}</Btn>
                </li>
              )}
              {incoming.files.length === 0 && (
                <li className="px-3 py-2 text-xs text-muted" data-testid="assistant-model-incoming-empty">{t('assistant.model.incoming.empty', { dir: incoming.dir || 'incoming/' })}</li>
              )}
              {incoming.files.map((f) => (
                <li key={f.name} className="flex flex-wrap items-center gap-2 px-3 py-1.5 text-xs" data-testid="assistant-model-incoming-row">
                  <span className="min-w-0 flex-1 break-all font-mono">{f.name}</span>
                  <span className="tabular-nums text-muted">{fmtBytes(f.size)}</span>
                  {f.modified_at && <span className="text-muted">{fmtDateTime(f.modified_at)}</span>}
                  <Btn size="sm" disabled={busy || actRunning} loading={busy || (actRunning && act?.file === f.name)} onClick={() => void activate(f)} testId="assistant-model-activate">{t('assistant.model.incoming.activate')}</Btn>
                  <Btn size="sm" variant="danger" disabled={busy || actRunning} onClick={() => void removeIncoming(f)} testId="assistant-model-incoming-delete">
                    <Trash2 className="h-3.5 w-3.5" /> {t('assistant.model.incoming.delete')}
                  </Btn>
                </li>
              ))}
            </ul>
          </div>
        )}

        {canEdit && actRunning && act && (
          <Notice tone="info" role="status" testId="assistant-model-activation">
            <span className="inline-flex flex-wrap items-center gap-1">
              {act.phase === 'installing'
                ? t('assistant.model.incoming.installing', { name: act.file })
                : t('assistant.model.incoming.hashing', { name: act.file, done: fmtBytes(act.hashed_bytes), total: fmtBytes(act.total_bytes), pct: act.total_bytes > 0 ? Math.min(100, Math.floor((act.hashed_bytes / act.total_bytes) * 100)) : 0 })}
              <InfoHint text={t('assistant.model.incoming.activationHint')} />
            </span>
          </Notice>
        )}

        {msg && <Notice tone={msg.ok ? 'ok' : 'danger'} role={msg.ok ? 'status' : 'alert'} testId="assistant-model-msg">{msg.text}</Notice>}
      </div>
    </Card>
  );
}

function CheckDetails({ chk }: { chk: ModelCheck }) {
  const { t, locale } = useI18n();
  const reasons = (chk.reasons ?? []).map((r) => (locale === 'en' ? r.en || r.tr : r.tr || r.en)).filter(Boolean);
  const nums: string[] = [];
  if (chk.tokens_per_second) nums.push(t('assistant.model.check.speed', { n: fmtFixed(chk.tokens_per_second, 1) }));
  if (chk.load_seconds) nums.push(t('assistant.model.check.load', { n: fmtFixed(chk.load_seconds, 1) }));
  if (chk.context_tokens) nums.push(t('assistant.model.check.context', { n: chk.context_tokens }));
  if (chk.file_bytes && chk.memory_limit_bytes) nums.push(t('assistant.model.check.memory', { file: fmtBytes(chk.file_bytes), limit: fmtBytes(chk.memory_limit_bytes) }));
  return (
    <div className="space-y-1 text-xs" data-testid="assistant-model-check-details">
      <p className="font-medium text-foreground">{t('assistant.model.check.title')}</p>
      {chk.running ? <StatusBadge tone="running" label={t('assistant.model.check.running')} /> : (
        <>
          {reasons.length > 0 && <ul className="list-disc space-y-0.5 pl-4 text-muted" data-testid="assistant-model-reasons">{reasons.map((r, i) => <li key={i}>{r}</li>)}</ul>}
          {nums.length > 0 && <p className="tabular-nums text-muted" data-testid="assistant-model-numbers">{nums.join(' · ')}</p>}
          {chk.checked_at && <p className="text-muted">{t('assistant.model.check.at', { at: fmtDateTime(chk.checked_at), by: chk.checked_by || '—' })}</p>}
          {chk.busy_at && <p className="flex items-center gap-1 text-muted" data-testid="assistant-model-busy">{t('assistant.model.check.busyShort')}<InfoHint text={t('assistant.model.check.busyKept', { at: fmtDateTime(chk.busy_at) })} /></p>}
        </>
      )}
    </div>
  );
}
