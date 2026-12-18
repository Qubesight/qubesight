// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// System and Cluster > Update. Uploads a signed patch package, shows the signature and SHA-256 verification result, and applies it to the live system with START: the new version is started NEXT TO the old one, traffic is switched through the gateway, and the old replica is retired after it drains.
// Progress is tracked step by step, replica by replica and through an event log. Even if the connection briefly drops while the API/UI replica is swapped,
// the page recovers by itself (the update runs in the background, backed by the updater service's persistent log).

import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  AlertTriangle, CheckCircle2, ChevronDown, ChevronUp, Copy, KeyRound, Minus, Play, RefreshCw, RotateCcw,
  Trash2, Upload, X, XCircle,
} from 'lucide-react';
import { CubeLoader } from '@/components/ui/CubeLoader';
import { useI18n } from '@/i18n';
import { releaseNotesFor } from '@/lib/releaseNotes';
import { copyText } from '@/lib/clipboard';
import { updaterDetail } from '@/lib/updaterText';
import { useTimeZone } from '@/lib/timezone';
import { BuildBadge, useBuildInfo } from '@/components/edition/CommunityCards';
import { isUploading, PATCH_API, patchJson, uploadPct, usePatchUpload, type ServerUpload } from '@/lib/patchUpload';
import Button from '@/components/ui/Button';
import Link from 'next/link';
import { useCapabilities } from '@/lib/capabilities';
import { Modal, useApi } from '@/components/assurance/shared';
import StatusBadge from '@/components/ui/StatusBadge';
import InfoHint from '@/components/ui/InfoHint';
import { Card, CardHeader } from '@/components/ui/Card';
import { SkeletonText } from '@/components/ui/Skeleton';
import DataTable from '@/components/ui/DataTable';
import MetaList from '@/components/ui/MetaList';
import Notice from '@/components/ui/Notice';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import { useConfirm } from '@/components/ui/ConfirmModal';
import { useSubTab } from '@/components/shell/SubTabs';
import InfraUpdatePanel from './InfraUpdatePanel';
import AutoUpdatePanel, { ChannelSummaryLine, useChannelStatus } from './AutoUpdatePanel';
import {
  errorCode, formatBytes, isActive, operatorLabel,
  type HistoryEntry, type PatchEvent, type PatchRecord, type PatchRun, type PatchStep, type ServiceView, type UpdaterState,
} from './patchTypes';

/** This UI bundle's own version (embedded at build time; ui/Dockerfile). If empty, the first /version.json read is used as the baseline. */
const BUNDLE_VERSION = process.env.NEXT_PUBLIC_QUBESIGHT_VERSION && process.env.NEXT_PUBLIC_QUBESIGHT_VERSION !== 'dev' ? process.env.NEXT_PUBLIC_QUBESIGHT_VERSION : '';
const AUTO_RELOAD_SECONDS = 8;

const BASE = '/api/v1/admin/patches';
const SHA256_RE = /^[0-9a-fA-F]{64}$/;
/** After these errors the received part stays on the server: re-selecting the same file resumes the upload where it left off. */
const RESUMABLE = new Set(['upload_network', 'upload_idle', 'upload_interrupted', 'network', 'updater_unavailable', 'internal', 'package_hash_mismatch', 'upload_preempted']);

interface ApiResult<T> {
  ok: boolean;
  status: number;
  data: T | null;
  /** Machine-readable error code (patch.err.* key); empty on success. */
  code: string;
}

async function call<T>(path: string, init: RequestInit = {}): Promise<ApiResult<T>> {
  try {
    const res = await fetch(path, { credentials: 'include', cache: 'no-store', ...init });
    let body: unknown = null;
    try {
      body = await res.json();
    } catch {
      /* no body / not JSON */
    }
    if (res.ok) return { ok: true, status: res.status, data: body as T, code: '' };
    if (res.status === 401 && typeof window !== 'undefined') window.dispatchEvent(new CustomEvent('qubesight:unauthorized'));
    const raw = body && typeof (body as { error?: unknown }).error === 'string' ? (body as { error: string }).error : '';
    const code = raw || (res.status === 403 ? 'forbidden' : res.status === 401 ? 'forbidden' : res.status >= 500 ? 'internal' : 'internal');
    return { ok: false, status: res.status, data: body as T, code };
  } catch {
    return { ok: false, status: 0, data: null, code: 'network' };
  }
}

function useNow(intervalMs: number, enabled: boolean): number {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    if (!enabled) return;
    const id = setInterval(() => setNow(Date.now()), intervalMs);
    return () => clearInterval(id);
  }, [intervalMs, enabled]);
  return now;
}

function formatDuration(ms: number): string {
  const s = Math.max(0, Math.floor(ms / 1000));
  const m = Math.floor(s / 60);
  return m > 0 ? `${m}:${String(s % 60).padStart(2, '0')}` : `0:${String(s).padStart(2, '0')}`;
}

const STATE_TONE: Record<string, 'success' | 'danger' | 'warning' | 'info' | 'neutral'> = {
  succeeded: 'success', rolled_back: 'warning', failed: 'danger', running: 'info', rolling_back: 'warning', idle: 'neutral',
};

export default function PatchManagementView() {
  const { t, locale } = useI18n();
  const { formatDateTime } = useTimeZone();

  const [st, setSt] = useState<UpdaterState | null>(null);
  const [stCode, setStCode] = useState('');
  const [fails, setFails] = useState(0);
  const [coarse, setCoarse] = useState<{ state: string; pct?: number } | null>(null);
  const [patches, setPatches] = useState<PatchRecord[]>([]);
  const [history, setHistory] = useState<HistoryEntry[]>([]);
  const [selected, setSelected] = useState('');
  const [run, setRun] = useState<PatchRun | null>(null);
  const [events, setEvents] = useState<PatchEvent[]>([]);
  const [showLog, setShowLog] = useState(true);
  const [trackedId, setTrackedId] = useState('');
  const [notice, setNotice] = useState<{ tone: 'danger' | 'success' | 'warning'; text: string } | null>(null);
  const [confirm, setConfirm] = useState<'start' | 'rollback' | 'abort' | null>(null);
  const [busy, setBusy] = useState('');
  const [newBuild, setNewBuild] = useState(false);

  const [file, setFile] = useState<File | null>(null);
  const [sha, setSha] = useState('');
  // The upload continues in the shell's upload manager, not in this component (leaving the page does not interrupt it); here it is only displayed.
  const uploads = usePatchUpload();
  const buildInfo = useBuildInfo();
  const job = uploads.job;
  const uploading = isUploading(job);
  const [serverUploads, setServerUploads] = useState<ServerUpload[]>([]);
  const [cancelTarget, setCancelTarget] = useState<ServerUpload | null>(null);
  const handledJob = useRef(0);
  // Sub-tabs (one-click principle): installed version and patch | auto-update (Enterprise) | history.
  const [sub, setSub] = useSubTab(['update', 'upload', 'run', 'auto', 'history'], 'update');
  const channel = useChannelStatus(sub === 'update');
  const fileInput = useRef<HTMLInputElement>(null);
  const { registerInline } = uploads;
  useEffect(() => registerInline(), [registerInline]);

  const cursor = useRef(0);
  const trackedRef = useRef('');
  const [runBuild, setRunBuild] = useState('');
  const bootVersion = useRef<string | null>(null);
  const activeNow = isActive(run?.state) || isActive(st?.current_run?.state);
  const now = useNow(1000, activeNow);

  const errText = useCallback((code: string) => t(`patch.err.${errorCode(code)}`), [t]);

  useEffect(() => {
    trackedRef.current = trackedId;
  }, [trackedId]);

  // ---- polling loop ----
  const loadLists = useCallback(async (selectId?: string) => {
    const [p, h] = await Promise.all([call<PatchRecord[]>(BASE), call<HistoryEntry[]>(`${BASE}/history`)]);
    const list = p.ok && Array.isArray(p.data) ? p.data : null;
    if (list) {
      setPatches(list);
      // Selecting the freshly uploaded package must land together with the refreshed list, otherwise the "pick a default"
      // effect would see an id it does not know yet and fall back to an older package.
      if (selectId && list.some((x) => x.id === selectId)) setSelected(selectId);
    }
    if (h.ok && Array.isArray(h.data)) setHistory(h.data);
  }, []);

  // Uploads in progress or left incomplete on this node (including ones started by another admin): who, when, how much arrived.
  const loadUploads = useCallback(async () => {
    const r = await patchJson<{ uploads?: ServerUpload[] }>('GET', `${PATCH_API}/uploads`);
    if (r.status === 200 && r.body && Array.isArray(r.body.uploads)) {
      setServerUploads(r.body.uploads.filter((u) => u.state === 'receiving' || u.state === 'verifying'));
    }
  }, []);

  const tick = useCallback(async (): Promise<boolean> => {
    const status = await call<UpdaterState>(`${BASE}/status`);
    if (status.ok && status.data) {
      setFails(0);
      setStCode('');
      setCoarse(null);
      setSt(status.data);
      const current = status.data.current_run?.id || '';
      const last = status.data.last_run;
      if (current && trackedRef.current !== current) {
        trackedRef.current = current;
        cursor.current = 0;
        setEvents([]);
        setTrackedId(current);
      } else if (!trackedRef.current && last && Date.now() - Date.parse(last.finished_at || last.started_at) < 24 * 3600 * 1000) {
        trackedRef.current = last.id;
        cursor.current = 0;
        setEvents([]);
        setTrackedId(last.id);
      }
      const id = trackedRef.current;
      if (id) {
        const r = await call<{ run: PatchRun; events?: PatchEvent[] }>(`${BASE}/runs/${encodeURIComponent(id)}?after=${cursor.current}`);
        if (r.ok && r.data) {
          setRun(r.data.run);
          if (r.data.events && r.data.events.length > 0) {
            const fresh = r.data.events;
            cursor.current = Math.max(cursor.current, fresh[fresh.length - 1].seq);
            // Two polls can run at once (in dev mode the effect runs twice; on a slow response one poll asks for the same events without waiting for the other to advance the cursor):
            // events are de-duplicated by sequence number, otherwise every log line would appear twice and React would warn about duplicate keys.
            setEvents((prev) => {
              const have = new Set(prev.map((e) => e.seq));
              const added = fresh.filter((e) => !have.has(e.seq));
              return added.length ? [...prev, ...added] : prev;
            });
          }
        }
      }
      return isActive(status.data.current_run?.state);
    }
    // Updater service missing/unreachable (CP is responding): not a network drop, show a descriptive state.
    if (status.status === 503 && (status.code === 'updater_unavailable' || status.code === 'updater_not_configured')) {
      setStCode(status.code);
      setFails(0);
      return false;
    }
    // Transition between CP and gateway, or a network drop: try to show progress from the gateway's coarse status.
    setFails((n) => n + 1);
    const c = await call<{ state: string; pct?: number }>('/_qs/status');
    setCoarse(c.ok && c.data ? c.data : null);
    return true;
  }, []);

  useEffect(() => {
    let stop = false;
    let timer: ReturnType<typeof setTimeout> | undefined;
    let n = 0;
    const loop = async () => {
      const active = await tick();
      if (n % 5 === 0 || active === false) void loadLists();
      void loadUploads();
      n++;
      if (!stop) timer = setTimeout(loop, active ? 1500 : 4000);
    };
    void loop();
    return () => {
      stop = true;
      if (timer) clearTimeout(timer);
    };
  }, [tick, loadLists, loadUploads]);

  // When the job in the upload manager finishes (while this page is open or opened later): the verified package is selected, errors are reported.
  // The result is shown here, so the job is dismissed (so the corner indicator does not reappear on another page).
  const { dismiss: dismissJob } = uploads;
  useEffect(() => {
    if (!job || handledJob.current === job.key || isUploading(job)) return;
    handledJob.current = job.key;
    if (fileInput.current) fileInput.current.value = '';
    if (job.phase === 'done') {
      setFile(null);
      void loadLists(job.patchId);
    } else if (job.phase === 'failed') {
      const text =
        job.error === 'upload_busy' && job.holder
          ? t('patch.upload.busyBy', { file: job.holder.filename, user: job.holder.started_by, time: formatDateTime(job.holder.started_at) })
          : `${errText(job.error)}${job.uploadId && RESUMABLE.has(job.error) ? ` ${t('patch.upload.resumeHint')}` : ''}`;
      setNotice({ tone: 'danger', text });
    } else {
      setFile(null);
    }
    void loadUploads();
    dismissJob();
  }, [job, loadLists, loadUploads, errText, t, formatDateTime, dismissJob]);

  // If a new UI is being served (the patch changed the UI), the page refreshes itself after a short countdown: old JS must not keep
  // running against the new control-plane. Waits while a browser upload is in progress; a refresh would interrupt it.
  const [reloadIn, setReloadIn] = useState<number | null>(null);
  useEffect(() => {
    if (!newBuild || uploading) {
      setReloadIn(null);
      return;
    }
    let left = AUTO_RELOAD_SECONDS;
    setReloadIn(left);
    const id = setInterval(() => {
      left -= 1;
      if (left <= 0) {
        clearInterval(id);
        window.location.reload();
        return;
      }
      setReloadIn(left);
    }, 1000);
    return () => clearInterval(id);
  }, [newBuild, uploading]);

  // When a run finishes, refresh the lists (history, installed packages) immediately.
  const finishedKey = run && !isActive(run.state) ? `${run.id}:${run.state}` : '';
  useEffect(() => {
    if (finishedKey) void loadLists();
  }, [finishedKey, loadLists]);

  // If the UI image was refreshed (version changed), invite the user to reload the page.
  useEffect(() => {
    let stop = false;
    const check = async () => {
      try {
        const res = await fetch('/version.json', { cache: 'no-store' });
        if (!res.ok) return;
        const v = (await res.json()) as { version?: string; build?: string };
        if (!stop) setRunBuild(v.build || '');
        if (!v.version || stop) return;
        if (bootVersion.current === null) bootVersion.current = BUNDLE_VERSION || v.version;
        if (bootVersion.current !== v.version) setNewBuild(true);
      } catch {
        /* transient drop */
      }
    };
    void check();
    const id = setInterval(check, 15000);
    return () => {
      stop = true;
      clearInterval(id);
    };
  }, []);

  // ---- selected package ----
  const selectedPatch = useMemo(() => patches.find((p) => p.id === selected) || null, [patches, selected]);
  useEffect(() => {
    if (!patches.length) {
      if (selected) setSelected('');
      return;
    }
    if (!patches.some((p) => p.id === selected)) {
      const pick = patches.find((p) => p.compatible && !p.applied) || patches[0];
      setSelected(pick.id);
    }
  }, [patches, selected]);

  // ---- eylemler ----
  const onUpload = useCallback((f: File) => {
    setNotice(null);
    if (sha && !SHA256_RE.test(sha.trim())) {
      setNotice({ tone: 'danger', text: t('patch.upload.sha256Invalid') });
      return;
    }
    uploads.start(f, sha.trim().toLowerCase());
  }, [sha, t, uploads]);

  // Cancels an upload on this node (including another admin's); received data is deleted and the upload slot is freed.
  const cancelServerUpload = useCallback(async (u: ServerUpload) => {
    setCancelTarget(null);
    setBusy('cancelUpload');
    const res = await patchJson<unknown>('DELETE', `${PATCH_API}/uploads/${encodeURIComponent(u.id)}`);
    setBusy('');
    if (res.status === 200) setNotice({ tone: 'success', text: t('patch.uploads.cancelled') });
    else if (res.status !== 404) setNotice({ tone: 'danger', text: errText(res.code) });
    await loadUploads();
  }, [t, errText, loadUploads]);

  const [askConfirm, confirmEl] = useConfirm();

  const startRun = useCallback(async () => {
    if (!selectedPatch) return;
    setConfirm(null);
    setBusy('start');
    setNotice(null);
    const startPath = `${BASE}/${encodeURIComponent(selectedPatch.id)}/start`;
    let res = await call<PatchRun>(startPath, { method: 'POST' });
    if (!res.ok && res.code === 'confirm_required') {
      // An infrastructure service is not healthy and its "Update infrastructure" run is failed or unfinished: the administrator accepts it by name, with the risk written out.
      const blocks = ((res.data as unknown as { blocks?: { detail?: string; reason?: string; reason_en?: string }[] })?.blocks) || [];
      const services = blocks.map((b) => (b.detail || '').replace('infra_unhealthy:', '')).filter(Boolean);
      const ok = await askConfirm({
        title: t('patch.err.infraConfirmTitle', { services: services.join(', ') }),
        body: blocks.map((b) => (locale === 'en' && b.reason_en) || b.reason || '').join('\n\n'),
        confirmLabel: t('patch.err.infraConfirmLabel'),
        tone: 'danger',
      });
      if (!ok) { setBusy(''); return; }
      res = await call<PatchRun>(startPath, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ accept_unhealthy: services }) });
    }
    setBusy('');
    if (res.ok && res.data) {
      trackedRef.current = res.data.id;
      cursor.current = 0;
      setEvents([]);
      setRun(res.data);
      setTrackedId(res.data.id);
      setSub('run');
      void tick();
      return;
    }
    setNotice({ tone: 'danger', text: errText(res.code) });
  }, [selectedPatch, errText, tick, setSub, askConfirm, t, locale]);

  const startRollback = useCallback(async () => {
    setConfirm(null);
    setBusy('rollback');
    setNotice(null);
    const res = await call<PatchRun>(`${BASE}/rollback`, { method: 'POST' });
    setBusy('');
    if (res.ok && res.data) {
      trackedRef.current = res.data.id;
      cursor.current = 0;
      setEvents([]);
      setRun(res.data);
      setTrackedId(res.data.id);
      setSub('run');
      void tick();
      return;
    }
    setNotice({ tone: 'danger', text: errText(res.code) });
  }, [errText, tick, setSub]);

  const abortRun = useCallback(async () => {
    if (!run) return;
    setConfirm(null);
    setBusy('abort');
    const res = await call<unknown>(`${BASE}/runs/${encodeURIComponent(run.id)}/abort`, { method: 'POST' });
    setBusy('');
    if (!res.ok) setNotice({ tone: 'danger', text: errText(res.code) });
  }, [run, errText]);

  // Deleting a staged package cannot be undone (it has to be uploaded again): ask first.
  const discard = useCallback(async (id: string) => {
    const ok = await askConfirm({ title: t('patch.report.discardTitle'), body: t('patch.report.discardBody', { id }), confirmLabel: t('patch.report.discard'), tone: 'danger' });
    if (!ok) return;
    setBusy('discard');
    const res = await call<unknown>(`${BASE}/${encodeURIComponent(id)}`, { method: 'DELETE' });
    setBusy('');
    if (!res.ok) setNotice({ tone: 'danger', text: errText(res.code) });
    else setNotice({ tone: 'success', text: t('patch.report.discarded', { id }) });
    await loadLists();
  }, [errText, loadLists, askConfirm, t]);

  const copy = useCallback(async (text: string) => {
    const ok = await copyText(text);
    setNotice(ok ? { tone: 'success', text: t('patch.report.copied') } : { tone: 'danger', text: t('i18nExtra.lib.copyFailed') });
  }, [t]);

  // ---- derived values ----
  const updaterDown = stCode !== '';
  const reconnecting = fails >= 2;
  const runActive = isActive(run?.state) || isActive(st?.current_run?.state);
  const canStart = !!selectedPatch && selectedPatch.compatible && !runActive && !!st?.docker_ok && !busy && !uploading;
  const pct = job ? uploadPct(job) : 0;
  // This window's own upload is shown above; the list shows only others (other admin, other tab, API) and incomplete ones.
  const otherUploads = serverUploads.filter((u) => !(uploading && job && u.id === job.uploadId));

  const stepLabel = useCallback((s: PatchStep) => {
    const txt = t(s.title_key, { service: s.service || '' });
    return txt === s.title_key ? s.id : txt;
  }, [t]);
  const eventText = useCallback((e: PatchEvent) => {
    // The updater service's error/reason arguments are English: in Turkish they are translated or given in quotes as detail (updaterText.ts).
    const args: Record<string, string> = { ...(e.args || {}) };
    for (const k of ['error', 'reason']) if (args[k]) args[k] = updaterDetail(t, locale, args[k]);
    const txt = t(e.key, args);
    return txt === e.key ? updaterDetail(t, locale, e.message) : txt;
  }, [t, locale]);

  // A dot on a view marks something waiting there (a compatible package, a running update, an available release).
  const dot = (on: boolean) => (on ? <span className="ml-1.5 inline-block h-1.5 w-1.5 rounded-full bg-primary align-middle" aria-hidden="true" /> : null);
  const sectionHead = (title: string, info?: string, guide?: string) => <CardHeader title={title} info={info} guide={guide} />;

  return (
    <div className="flex-1 p-5 space-y-3" data-testid="patch-management">
      <div className="flex flex-wrap items-center gap-3">
        <SegmentedFilter
          label={t('patch.subLabel')}
          value={sub}
          onChange={setSub}
          testId="patch-subtabs"
          options={[
            { id: 'update', label: t('patch.sub.update'), testId: 'subtab-update' },
            { id: 'upload', label: <>{t('patch.sub.upload')}{dot(patches.some((p) => p.compatible && !p.applied))}</>, testId: 'subtab-upload' },
            { id: 'run', label: <>{t('patch.sub.run')}{dot(runActive)}</>, testId: 'subtab-run' },
            { id: 'auto', label: <>{t('patch.sub.auto')}{dot(!!channel.status?.state?.available)}</>, testId: 'subtab-auto' },
            { id: 'history', label: t('patch.sub.history'), testId: 'subtab-history' },
          ]}
        />
        <InfoHint text={t('patch.subtitle')} guide="operations/upgrades/" />
      </div>
      {sub === 'update' && <ChannelSummaryLine status={channel.status} onOpen={() => setSub('auto')} installedVersion={st?.installed_version} />}
      {sub === 'update' && <ClusterPatchLine />}

      {newBuild && (
        <Notice variant="strip" tone="info" role="status" testId="patch-new-build">
          <span className="flex flex-wrap items-center justify-between gap-3">
            <span>
              {t('patch.current.newVersion')}
              {reloadIn !== null ? ` ${t('patch.current.autoReload', { seconds: reloadIn })}` : ''}
            </span>
            <Button size="sm" variant="primary" leftIcon={<RefreshCw className="h-3.5 w-3.5" />} onClick={() => window.location.reload()}>
              {t('patch.current.reload')}
            </Button>
          </span>
        </Notice>
      )}

      {reconnecting && (
        <div role="status" aria-live="polite" className="flex items-start gap-3 rounded-lg border border-border bg-surface px-4 py-3 text-sm" data-testid="patch-reconnecting">
          <CubeLoader className="mt-0.5 h-4 w-4 shrink-0 animate-spin text-warning" />
          <div>
            <div className="font-medium">{t('patch.run.reconnecting')}</div>
            <div className="text-muted">{t('patch.run.reconnectingHelp')}</div>
            {coarse && coarse.state === 'running' && <div className="mt-1 font-mono text-xs">{t('patch.run.coarse', { pct: coarse.pct ?? 0 })}</div>}
          </div>
        </div>
      )}

      {notice && (
        <div role="alert" className="flex items-start justify-between gap-3 rounded-lg border border-border bg-surface px-4 py-2.5" data-testid="patch-notice">
          <Notice tone={notice.tone === 'danger' ? 'danger' : notice.tone === 'warning' ? 'warn' : 'ok'}>{notice.text}</Notice>
          <button type="button" aria-label={t('common.close')} onClick={() => setNotice(null)} className="shrink-0 text-muted hover:text-foreground">
            <X className="h-4 w-4" />
          </button>
        </div>
      )}

      {sub === 'update' && updaterDown && !st && (
        <Card testId="patch-unavailable">
          <CardHeader title={stCode === 'updater_not_configured' ? t('patch.unavailable.notConfigured') : t('patch.unavailable.notReachable')} />
          <div className="p-4">
            <Notice tone="warn">{stCode === 'updater_not_configured' ? t('patch.unavailable.notConfiguredHelp') : t('patch.unavailable.notReachableHelp')}</Notice>
          </div>
        </Card>
      )}

      {sub === 'update' && !st && !updaterDown && !reconnecting && (
        <Card testId="patch-current-loading">
          <CardHeader title={t('patch.current.title')} />
          <div className="p-4">
            <SkeletonText lines={4} />
          </div>
        </Card>
      )}

      {sub === 'update' && st && (
        <Card testId="patch-current">
          <CardHeader
            title={t('patch.current.title')}
            actions={
              <span className="flex flex-wrap items-center gap-3 text-sm">
                <span className="font-mono text-base font-medium" data-testid="patch-installed-version">{st.installed_version || '—'}</span>
                {runBuild && runBuild !== st.installed_version && (
                  <span className="inline-flex items-center gap-1 text-xs text-muted" data-testid="patch-running-build">
                    {t('patch.current.runningBuild', { build: runBuild })}
                    <InfoHint text={t('patch.current.runningBuildHint')} />
                  </span>
                )}
                <BuildBadge info={buildInfo} />
                {st.gateway && <StatusBadge tone={st.gateway.mode === 'pinned' ? 'info' : 'neutral'} status={st.gateway.mode === 'pinned' ? t('patch.current.gatewayPinned') : t('patch.current.gatewayDns')} />}
              </span>
            }
          />
          <div className="space-y-4 p-4">
            {st.since && <MetaList items={[{ label: t('patch.current.since'), value: formatDateTime(st.since) }]} />}
            {!st.docker_ok && <Notice tone="danger" role="alert">{t('patch.unavailable.docker', { error: updaterDetail(t, locale, st.docker_error) })}</Notice>}
            <ServicesTable services={st.services || []} t={t} />
            {updaterDown && <Notice tone="warn" size="xs">{stCode === 'updater_not_configured' ? t('patch.unavailable.notConfigured') : t('patch.unavailable.notReachable')}</Notice>}
            {st.trusted_keys && st.trusted_keys.length > 0 && (
              <details className="text-sm">
                <summary className="flex cursor-pointer select-none items-center gap-2 text-muted">
                  <KeyRound className="h-4 w-4" /> {t('patch.current.trustedKeys')} ({st.trusted_keys.length})
                  <InfoHint text={t('patch.current.trustedKeysHelp')} />
                </summary>
                <MetaList className="mt-2" items={st.trusted_keys.map((k) => ({ label: k.name, value: <span className="font-mono text-xs">{k.id}</span> }))} layout="grid" />
              </details>
            )}
          </div>
        </Card>
      )}

      {sub === 'upload' && st && (
        <Card testId="patch-upload">
          {sectionHead(t('patch.upload.title'), `${t('patch.upload.hint')} ${t('patch.upload.resumeHint')}`, 'operations/upgrades/')}
          <div className="space-y-4 p-4">
            <div className="grid gap-4 md:grid-cols-[1fr_1fr]">
              <div className="space-y-2">
                <input
                  ref={fileInput}
                  id="patch-file"
                  type="file"
                  accept=".qspatch,application/x-tar,application/octet-stream"
                  className="sr-only"
                  data-testid="patch-file-input"
                  disabled={uploading || runActive}
                  onChange={(e) => {
                    const f = e.target.files && e.target.files[0] ? e.target.files[0] : null;
                    setFile(f);
                    if (f) onUpload(f);
                  }}
                />
                <label
                  htmlFor="patch-file"
                  className={`inline-flex h-control-md cursor-pointer items-center gap-2 rounded-sm border border-border bg-surface-2 px-3.5 text-sm font-medium hover:bg-surface ${uploading || runActive ? 'pointer-events-none opacity-50' : ''}`}
                >
                  <Upload className="h-4 w-4" /> {t('patch.upload.choose')}
                </label>
                <div className="text-sm text-muted" data-testid="patch-file-name">{file ? `${file.name} (${formatBytes(file.size)})` : t('patch.upload.noFile')}</div>
                {st.max_upload_bytes > 0 && <div className="text-xs text-muted">{t('patch.upload.maxSize', { size: formatBytes(st.max_upload_bytes) })}</div>}
                {runActive && <Notice tone="warn" size="xs">{t('patch.upload.busy')}</Notice>}
              </div>
              <div className="space-y-1">
                <div className="flex items-center gap-1">
                  <label htmlFor="patch-sha" className="text-sm font-medium">{t('patch.upload.sha256Label')}</label>
                  <InfoHint text={t('patch.upload.sha256Help')} />
                </div>
                <input
                  id="patch-sha"
                  value={sha}
                  onChange={(e) => setSha(e.target.value)}
                  placeholder={t('patch.upload.sha256Placeholder')}
                  spellCheck={false}
                  autoComplete="off"
                  data-testid="patch-sha-input"
                  className="w-full rounded-md border border-border-strong bg-background px-2.5 py-1.5 font-mono text-sm text-foreground"
                  disabled={uploading}
                />
              </div>
            </div>
            {uploading && job && (
              <div className="space-y-2" data-testid="patch-upload-progress" data-phase={job.phase}>
                <div className="flex items-center justify-between gap-3 text-sm">
                  <span className="flex min-w-0 items-center gap-2">
                    <CubeLoader className="h-4 w-4 shrink-0 animate-spin" />
                    <span className="truncate">
                      {job.phase === 'verifying'
                        ? t('patch.upload.verifying')
                        : job.phase === 'preparing'
                          ? t('patch.upload.preparing')
                          : job.phase === 'retrying'
                            ? t('patch.upload.retrying')
                            : t('patch.upload.uploading', { pct })}
                    </span>
                  </span>
                  {job.phase !== 'verifying' && (
                    <Button size="xs" variant="outline" onClick={() => void uploads.cancel()} data-testid="patch-upload-cancel">{t('patch.upload.cancel')}</Button>
                  )}
                </div>
                <div className="h-2 overflow-hidden rounded-full bg-surface-2" role="progressbar" aria-valuemin={0} aria-valuemax={100} aria-valuenow={job.phase === 'verifying' ? 100 : pct}>
                  <div className="h-full bg-primary transition-all" style={{ width: `${job.phase === 'verifying' ? 100 : pct}%` }} />
                </div>
                <div className="flex flex-wrap justify-between gap-2 text-xs text-muted">
                  <span className="flex flex-wrap gap-x-3 font-mono"><span>{job.filename}</span><span>{formatBytes(job.sent + job.inflight)} / {formatBytes(job.size)}</span></span>
                  {job.resumedFrom > 0 && <span>{t('patch.upload.resumedFrom', { size: formatBytes(job.resumedFrom) })}</span>}
                </div>
                <p className="text-xs text-muted">{t('patch.upload.background')}</p>
                {job.legacy && <Notice tone="warn" size="xs" testId="patch-upload-legacy">{t('patch.upload.legacy')}</Notice>}
              </div>
            )}
          </div>
        </Card>
      )}

      {sub === 'upload' && st && otherUploads.length > 0 && (
        <Card testId="patch-uploads">
          {sectionHead(t('patch.uploads.title'), t('patch.uploads.help'))}
          <DataTable
            rows={otherUploads}
            rowKey={(u) => u.id}
            columns={[
              {
                key: 'file',
                header: t('patch.uploads.colFile'),
                render: (u) => {
                  const status = u.state === 'verifying' ? 'verifying' : u.active ? 'running' : 'paused';
                  return (
                    <span className="inline-flex min-w-0 flex-wrap items-center gap-2" data-upload-id={u.id} data-upload-status={status}>
                      <span className="truncate font-mono">{u.filename || '—'}</span>
                      <StatusBadge tone={status === 'paused' ? 'warning' : 'info'} status={t(`patch.uploads.status.${status}`)} pulse={status !== 'paused'} />
                      {u.kind === 'stream' && <span className="text-xs text-muted">{t('patch.uploads.stream')}</span>}
                    </span>
                  );
                },
              },
              { key: 'by', header: t('patch.uploads.colBy'), render: (u) => <span className="text-xs">{t('patch.uploads.by', { user: u.started_by, time: formatDateTime(u.started_at) })}</span> },
              {
                key: 'progress',
                header: t('patch.uploads.colProgress'),
                render: (u) => {
                  const upct = u.size > 0 ? Math.min(100, Math.floor((u.received / u.size) * 100)) : 0;
                  return (
                    <span className="space-y-0.5 text-xs">
                      <span className="block">{u.size > 0 ? t('patch.uploads.progress', { received: formatBytes(u.received), size: formatBytes(u.size), pct: upct }) : formatBytes(u.received)}</span>
                      <span className="block text-muted">{t('patch.uploads.lastActivity', { time: formatDateTime(u.last_activity) })}</span>
                      {!u.active && u.state !== 'verifying' && u.expires_at && <Notice tone="warn" size="xs">{t('patch.uploads.paused', { time: formatDateTime(u.expires_at) })}</Notice>}
                    </span>
                  );
                },
              },
              {
                key: 'action',
                header: '',
                className: 'text-right',
                render: (u) => (u.state !== 'verifying' ? (
                  <Button size="xs" variant="danger-outline" disabled={busy === 'cancelUpload'} onClick={() => setCancelTarget(u)} data-testid="patch-uploads-cancel">
                    {t('patch.uploads.cancel')}
                  </Button>
                ) : null),
              },
            ]}
          />
        </Card>
      )}

      {sub === 'upload' && st && patches.length > 0 && (
        <Card testId="patch-report">
          <div className="space-y-4 p-4">
            {patches.length > 1 && (
              <div className="flex flex-wrap items-center gap-2 text-sm">
                <label htmlFor="patch-selector" className="text-muted">{t('patch.report.staged')}</label>
                <select
                  id="patch-selector"
                  value={selected ?? ''}
                  onChange={(e) => setSelected(e.target.value)}
                  data-testid="patch-selector"
                  className="h-8 max-w-full rounded-md border border-border-strong bg-background px-2 font-mono text-sm text-foreground"
                >
                  {patches.map((p) => (
                    <option key={p.id} value={p.id}>
                      {p.id}{p.applied ? ` (${t('patch.report.appliedShort')})` : ''}
                    </option>
                  ))}
                </select>
              </div>
            )}
            {selectedPatch && (
              <PatchReport
                rec={selectedPatch}
                t={t}
                canStart={canStart}
                starting={busy === 'start'}
                onStart={() => setConfirm('start')}
                onDiscard={() => void discard(selectedPatch.id)}
                onCopy={(s) => void copy(s)}
                pinned={sha.trim().length === 64 && SHA256_RE.test(sha.trim())}
                stepLabel={stepLabel}
                discardDisabled={runActive || !!busy}
              />
            )}
          </div>
        </Card>
      )}

      {sub === 'run' && (run || (st && !run)) && st && (
        <RunCard
          run={run}
          events={events}
          services={st.services || []}
          t={t}
          now={now}
          formatDateTime={formatDateTime}
          stepLabel={stepLabel}
          eventText={eventText}
          showLog={showLog}
          onToggleLog={() => setShowLog((v) => !v)}
          onAbort={() => setConfirm('abort')}
          aborting={busy === 'abort' || !!run?.abort_requested}
        />
      )}

      {sub === 'update' && st && st.can_rollback && !runActive && (
        <Card
          variant="setting"
          testId="patch-rollback"
          heading={t('patch.rollback.title')}
          description={t('patch.rollback.short', { from: st.rollback_to || '—', to: st.installed_version })}
          info={t('patch.rollback.body', { from: st.rollback_to || '', to: st.installed_version })}
          footer={
            <Button variant="danger-outline" leftIcon={<RotateCcw className="h-4 w-4" />} loading={busy === 'rollback'} disabled={!!busy} onClick={() => setConfirm('rollback')}>
              {t('patch.rollback.button')}
            </Button>
          }
        />
      )}

      {sub === 'update' && st && !st.can_rollback && st.rollback_blocked === 'images_missing' && !runActive && (
        <Card
          variant="setting"
          testId="patch-rollback-blocked"
          heading={t('patch.rollback.blockedShort', { from: st.rollback_to || '—' })}
          info={t('patch.rollback.blockedInfo', { from: st.rollback_to || '', services: (st.rollback_missing || []).join(', ') })}
        />
      )}

      {sub === 'update' && st && !runActive && <InfraUpdatePanel scope="single" canEdit />}

      {sub === 'auto' && <AutoUpdatePanel onWatchRun={() => setSub('run')} installedVersion={st?.installed_version} />}

      {sub === 'history' && st && (
        <Card testId="patch-history">
          {sectionHead(t('patch.history.title'))}
          <DataTable
            rows={history.slice(0, 200)}
            rowKey={(h) => h.run_id}
            emptyTitle={t('patch.history.empty')}
            stickyHeader
            pageSize={12}
            columns={[
              { key: 'when', header: t('patch.history.when'), className: 'whitespace-nowrap', render: (h) => formatDateTime(h.finished_at || h.started_at) },
              { key: 'change', header: t('patch.history.change'), className: 'whitespace-nowrap font-mono', render: (h) => `${h.from_version} → ${h.to_version}` },
              {
                key: 'kind',
                header: t('patch.history.colKind'),
                render: (h) => (
                  <span className="inline-flex flex-wrap items-center gap-1.5">
                    <StatusBadge tone={h.kind === 'rollback' ? 'warn' : 'neutral'} dot={false} label={t(`patch.history.kind.${h.kind === 'rollback' ? 'rollback' : 'patch'}`)} />
                    <span className="font-mono text-xs text-muted">{h.patch_id}</span>
                  </span>
                ),
              },
              { key: 'operator', header: t('patch.history.operator'), render: (h) => operatorLabel(h.operator, t) },
              {
                key: 'result',
                header: t('patch.history.result'),
                render: (h) => (
                  <span className="space-y-1">
                    <StatusBadge tone={STATE_TONE[h.state] || 'neutral'} status={t(`patch.state.${h.state}`)} />
                    {h.error && <span className="block max-w-xs break-words text-xs text-muted">{updaterDetail(t, locale, h.error)}</span>}
                  </span>
                ),
              },
              { key: 'signer', header: t('patch.history.signer'), render: (h) => <span className="font-mono text-xs text-muted">{h.signer_key_id || '—'}</span> },
            ]}
          />
        </Card>
      )}

      <Modal
        open={!!confirm}
        onClose={() => setConfirm(null)}
        title={confirm === 'start' ? t('patch.report.confirmTitle') : confirm === 'rollback' ? t('patch.rollback.title') : t('patch.run.abort')}
        footer={
          <>
            <Button variant="outline" onClick={() => setConfirm(null)} data-testid="patch-confirm-no">{t('patch.report.confirmNo')}</Button>
            <Button
              variant={confirm === 'start' ? 'primary' : 'danger'}
              onClick={() => (confirm === 'start' ? void startRun() : confirm === 'rollback' ? void startRollback() : void abortRun())}
              data-testid="patch-confirm-yes"
            >
              {confirm === 'rollback' ? t('patch.rollback.confirmYes') : confirm === 'abort' ? t('patch.run.abort') : t('patch.report.confirmYes')}
            </Button>
          </>
        }
      >
        <p className="text-sm text-muted" data-testid="patch-confirm">
          {confirm === 'start' && selectedPatch
            ? t('patch.report.confirmBody', { from: st?.installed_version || '', to: selectedPatch.verification.manifest.version, id: selectedPatch.id })
            : confirm === 'rollback'
              ? t('patch.rollback.confirm', { to: st?.rollback_to || '' })
              : t('patch.run.abortConfirm')}
        </p>
      </Modal>

      <Modal
        open={!!cancelTarget}
        onClose={() => setCancelTarget(null)}
        title={t('patch.uploads.cancelTitle')}
        footer={
          <>
            <Button variant="outline" onClick={() => setCancelTarget(null)}>{t('patch.report.confirmNo')}</Button>
            {cancelTarget && (
              <Button variant="danger" onClick={() => void cancelServerUpload(cancelTarget)} data-testid="patch-uploads-confirm-yes">
                {t('patch.uploads.cancel')}
              </Button>
            )}
          </>
        }
      >
        {cancelTarget && <p className="text-sm text-muted" data-testid="patch-uploads-confirm">{t('patch.uploads.cancelConfirm', { file: cancelTarget.filename, user: cancelTarget.started_by })}</p>}
      </Modal>
      {confirmEl}
    </div>
  );
}

// ---- sub-components ----

type TFn = (key: string, params?: Record<string, string | number>) => string;

function HealthChip({ health, state, t }: { health?: string; state: string; t: TFn }) {
  const label = health ? t(`patch.health.${health === 'healthy' || health === 'unhealthy' || health === 'starting' ? health : 'none'}`) : state === 'running' ? t('patch.health.none') : state;
  const tone = health === 'healthy' ? 'success' : health === 'unhealthy' ? 'danger' : health === 'starting' ? 'warning' : state === 'running' ? 'success' : 'neutral';
  return <StatusBadge tone={tone} status={label} />;
}

function ServicesTable({ services, t }: { services: ServiceView[]; t: TFn }) {
  if (!services.length) return <p className="text-sm text-muted">{t('patch.current.noServices')}</p>;
  return (
    <div className="overflow-x-auto">
      <table className="w-full text-sm" data-testid="patch-services">
        <thead>
          <tr className="text-left text-xs text-muted border-b border-border">
            <th className="py-2 pr-4 font-medium">{t('patch.current.services')}</th>
            <th className="py-2 font-medium" />
          </tr>
        </thead>
        <tbody>
          {services.map((s) => (
            <tr key={s.name} className="border-b border-border/60 align-top">
              <td className="py-2 pr-4 font-mono whitespace-nowrap">{s.name}</td>
              <td className="py-2">
                <div className="flex flex-col gap-1">
                  {s.replicas.map((r) => (
                    <div key={r.short_id} className="flex flex-wrap items-center gap-2" data-testid={`patch-replica-${s.name}`}>
                      <span className="font-mono text-xs">{r.image}</span>
                      <span className="font-mono text-xs text-muted">{r.image_id}</span>
                      <StatusBadge tone={r.role === 'new' ? 'info' : r.role === 'old' ? 'warning' : 'neutral'} status={t(`patch.role.${r.role}`)} />
                      <HealthChip health={r.health} state={r.state} t={t} />
                    </div>
                  ))}
                </div>
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

function PatchReport(props: {
  rec: PatchRecord;
  t: TFn;
  canStart: boolean;
  starting: boolean;
  onStart: () => void;
  onDiscard: () => void;
  onCopy: (s: string) => void;
  pinned: boolean;
  stepLabel: (s: PatchStep) => string;
  discardDisabled: boolean;
}) {
  const { rec, t } = props;
  const { locale } = useI18n();
  const m = rec.verification.manifest;
  const okFiles = rec.verification.files.filter((f) => f.ok).length;
  // A record that looks "not applicable" because it is older than or equal to the installed version but was ALREADY applied (e.g. the installed version's own package) is informational, not an error.
  const alreadyApplied = !rec.compatible && rec.applied;
  return (
    <div className="space-y-4" data-patch-id={rec.id}>
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div>
          <div className="flex items-center gap-2 text-sm font-medium">
            {t('patch.report.title')}
          </div>
          <div className="mt-1 text-base font-medium">{m.title}</div>
          <div className="flex flex-wrap gap-x-3 font-mono text-sm text-muted"><span>{rec.id}</span><span>{rec.filename}</span></div>
        </div>
        <div className="flex items-center gap-3 text-sm">
          <span className="text-muted">{t('patch.report.from')}</span>
          <span className="font-mono font-medium">{rec.installed_version}</span>
          <span aria-hidden="true">→</span>
          <span className="text-muted">{t('patch.report.to')}</span>
          <span className="font-mono font-medium text-primary" data-testid="patch-target-version">{m.version}</span>
        </div>
      </div>

      <ul className="space-y-1.5 text-sm" data-testid="patch-checks">
        <li className="flex items-start gap-2"><CheckCircle2 className="h-4 w-4 mt-0.5 text-success shrink-0" />{t('patch.report.signedBy', { name: rec.verification.signer_name, key: rec.verification.signer_key_id })}</li>
        <li className="flex items-start gap-2"><CheckCircle2 className="h-4 w-4 mt-0.5 text-success shrink-0" />{t(okFiles === 1 ? 'patch.report.filesOkOne' : 'patch.report.filesOk', { count: okFiles })}</li>
        <li className="flex items-start gap-2">
          <CheckCircle2 className="h-4 w-4 mt-0.5 text-success shrink-0" />
          <span>
            {t('patch.report.packageHash')}: <span className="font-mono text-xs break-all" data-testid="patch-package-sha256">{rec.verification.package_sha256}</span>
            <button type="button" className="ml-2 inline-flex items-center gap-1 text-xs text-primary hover:underline" onClick={() => props.onCopy(rec.verification.package_sha256)}>
              <Copy className="h-3 w-3" /> {t('patch.report.copy')}
            </button>
            <span className="block text-xs text-muted">{props.pinned ? t('patch.report.packageHashPinned') : t('patch.report.packageHashUnpinned')}</span>
          </span>
        </li>
        <li className="flex items-start gap-2">
          {alreadyApplied ? <CheckCircle2 className="h-4 w-4 mt-0.5 text-muted shrink-0" /> : rec.compatible ? <CheckCircle2 className="h-4 w-4 mt-0.5 text-success shrink-0" /> : <XCircle className="h-4 w-4 mt-0.5 text-danger shrink-0" />}
          <span data-testid="patch-compat">
            {alreadyApplied
              ? t('patch.report.alreadyApplied', { version: rec.installed_version })
              : rec.compatible
                ? t('patch.report.compatible', { version: rec.installed_version })
                : t('patch.report.incompatible', { reason: updaterDetail(t, locale, rec.compat_error) })}
          </span>
        </li>
        {m.schema.target > 0 && <li className="flex items-start gap-2"><CheckCircle2 className="h-4 w-4 mt-0.5 text-success shrink-0" />{t('patch.report.schema', { target: m.schema.target })}</li>}
        {m.services.some((s) => (s.image.base_layers?.length ?? 0) > 0) && (
          <li className="flex items-start gap-2" data-testid="patch-delta">
            <CheckCircle2 className="h-4 w-4 mt-0.5 text-success shrink-0" />
            {t('patch.report.delta', { layers: m.services.reduce((n, s) => n + (s.image.base_layers?.length ?? 0), 0) })}
            <InfoHint text={t('patch.report.deltaInfo')} className="ml-1" />
          </li>
        )}
        <li className="flex items-start gap-2">
          {m.rollback_safe ? <CheckCircle2 className="h-4 w-4 mt-0.5 text-success shrink-0" /> : <AlertTriangle className="h-4 w-4 mt-0.5 text-warning shrink-0" />}
          {m.rollback_safe ? t('patch.report.rollbackSafe') : t('patch.report.notRollbackSafe')}
        </li>
      </ul>

      {rec.applied && <div className="text-sm text-muted">{t('patch.report.applied')}</div>}

      <div>
        <div className="text-sm font-medium mb-1">{t('patch.report.services')}</div>
        <DataTable
          dense
          rows={m.services}
          rowKey={(s) => s.name}
          testId="patch-report-services"
          columns={[
            { key: 'name', header: t('patch.current.services'), className: 'whitespace-nowrap font-mono', render: (s) => s.name },
            { key: 'strategy', header: t('patch.report.colStrategy'), className: 'whitespace-nowrap', render: (s) => <StatusBadge tone="neutral" dot={false} label={t(`patch.report.strategy.${s.strategy === 'recreate' || s.strategy === 'self' ? s.strategy : 'blue_green'}`)} /> },
            { key: 'image', header: t('patch.report.colImage'), render: (s) => <span className="break-all font-mono text-xs text-muted">{s.image.ref}</span> },
          ]}
        />
      </div>

      {m.notes && (
        <div>
          <div className="text-sm font-medium mb-1">{t('patch.report.notes')}</div>
          <pre className="whitespace-pre-wrap rounded-lg border border-border px-4 py-3 text-sm font-sans">{releaseNotesFor(m.notes, locale)}</pre>
        </div>
      )}

      {rec.warnings && rec.warnings.length > 0 && (
        <Notice variant="strip" tone="warn" testId="patch-warnings">
          <Notice tone="warn">{t('patch.report.warnings')}</Notice>
          <ul className="list-disc space-y-0.5 pl-10 text-sm">
            {rec.warnings.map((w) => {
              const [kind, svc] = w.split(':');
              return <li key={w}>{t(`patch.warn.${kind}`, { service: svc || '' })}</li>;
            })}
          </ul>
        </Notice>
      )}

      <details>
        <summary className="cursor-pointer text-sm font-medium select-none">{t('patch.report.plan')} ({rec.plan.length})</summary>
        <ol className="mt-2 space-y-1 text-sm list-decimal pl-6">
          {rec.plan.map((s) => (
            <li key={s.id}>{props.stepLabel(s)}</li>
          ))}
        </ol>
      </details>

      <div className="flex flex-wrap gap-2 pt-1">
        <Button variant="primary" size="lg" leftIcon={<Play className="h-4 w-4" />} disabled={!props.canStart} loading={props.starting} onClick={props.onStart} data-testid="patch-start">
          {props.starting ? t('patch.report.starting') : t('patch.report.start')}
        </Button>
        <Button variant="outline" leftIcon={<Trash2 className="h-4 w-4" />} disabled={props.discardDisabled} onClick={props.onDiscard} data-testid="patch-discard">
          {t('patch.report.discard')}
        </Button>
      </div>
    </div>
  );
}

function StepIcon({ status }: { status: string }) {
  switch (status) {
    case 'done':
      return <CheckCircle2 className="h-4 w-4 text-success" aria-hidden="true" />;
    case 'running':
      return <CubeLoader className="h-4 w-4 animate-spin text-primary" aria-hidden="true" />;
    case 'failed':
      return <XCircle className="h-4 w-4 text-danger" aria-hidden="true" />;
    case 'rolled_back':
      return <RotateCcw className="h-4 w-4 text-warning" aria-hidden="true" />;
    case 'skipped':
      return <Minus className="h-4 w-4 text-muted" aria-hidden="true" />;
    default:
      return <span className="inline-block h-3 w-3 rounded-full border border-border" aria-hidden="true" />;
  }
}

function RunCard(props: {
  run: PatchRun | null;
  events: PatchEvent[];
  services: ServiceView[];
  t: TFn;
  now: number;
  formatDateTime: (v: string | Date) => string;
  stepLabel: (s: PatchStep) => string;
  eventText: (e: PatchEvent) => string;
  showLog: boolean;
  onToggleLog: () => void;
  onAbort: () => void;
  aborting: boolean;
}) {
  const { run, t } = props;
  const { locale } = useI18n();
  const logRef = useRef<HTMLDivElement>(null);
  const stick = useRef(true);
  useEffect(() => {
    const el = logRef.current;
    if (el && stick.current) el.scrollTop = el.scrollHeight;
  }, [props.events.length, props.showLog]);

  if (!run) {
    return (
      <Card testId="patch-run">
        <CardHeader title={t('patch.run.title')} />
        <p className="p-4 text-sm text-muted" data-empty-state>{t('patch.run.noRun')}</p>
      </Card>
    );
  }
  const active = isActive(run.state);
  const end = run.finished_at ? Date.parse(run.finished_at) : props.now;
  const elapsed = formatDuration(end - Date.parse(run.started_at));
  const tone = STATE_TONE[run.state] || 'neutral';
  const failedStep = run.error_step ? run.steps.find((s) => s.id === run.error_step) : undefined;
  const involved = new Set(run.services.map((s) => s.name));
  const relevantServices = props.services.filter((s) => involved.has(s.name));

  return (
    <Card testId="patch-run">
      <div className="space-y-4 p-4" data-run-state={run.state} data-run-id={run.id}>
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex items-center gap-3">
          <span className="font-medium">{t('patch.run.title')}</span>
          <StatusBadge tone={tone} status={t(`patch.state.${run.state}`)} pulse={active} />
          <span className="font-mono text-sm" data-testid="patch-run-versions">{run.from_version} → {run.to_version}</span>
        </div>
        {active && !run.committed && (
          <Button size="xs" variant="danger-outline" disabled={props.aborting} onClick={props.onAbort} data-testid="patch-abort">
            {props.aborting ? t('patch.run.aborting') : t('patch.run.abort')}
          </Button>
        )}
      </div>
      <MetaList
        items={[
          { label: t('patch.run.by'), value: operatorLabel(run.operator, t) },
          { label: t('patch.run.started'), value: props.formatDateTime(run.started_at) },
          { label: t('patch.run.elapsed'), value: <span className="font-mono">{elapsed}</span> },
        ]}
      />

      <div>
        <div className="flex items-center justify-between text-xs text-muted mb-1">
          <span>{t('patch.run.steps')}</span>
          <span className="font-mono" data-testid="patch-run-pct">{run.pct}%</span>
        </div>
        <div className="h-2 rounded-full bg-surface-2 overflow-hidden" role="progressbar" aria-valuemin={0} aria-valuemax={100} aria-valuenow={run.pct}>
          <div className={`h-full transition-all ${run.state === 'failed' ? 'bg-danger' : run.state === 'rolled_back' || run.state === 'rolling_back' ? 'bg-warning' : 'bg-primary'}`} style={{ width: `${run.pct}%` }} />
        </div>
      </div>

      {run.state === 'succeeded' && (
        <Notice variant="strip" tone="ok" role="status" testId="patch-run-success">
          <Notice tone="ok">{t('patch.run.successTitle')}</Notice>
          <p className="pl-6 text-sm">{t('patch.run.successBody')}</p>
          {run.schema_after ? <p className="pl-6 text-xs text-muted">{t('patch.run.schema', { before: run.schema_before ?? 0, after: run.schema_after })}</p> : null}
        </Notice>
      )}
      {(run.state === 'rolled_back' || run.state === 'failed') && (
        <Notice variant="strip" tone={run.state === 'failed' ? 'danger' : 'warn'} role="alert" testId="patch-run-failure">
          <Notice tone={run.state === 'failed' ? 'danger' : 'warn'}>
            {run.state === 'failed' ? t('patch.run.failedTitle') : run.aborted ? t('patch.run.abortedTitle') : t('patch.run.rolledBackTitle')}
          </Notice>
          <p className="pl-6 text-sm">{run.state === 'failed' ? t('patch.run.failedBody') : run.aborted ? t('patch.run.abortedBody') : t('patch.run.rolledBackBody')}</p>
          {!run.aborted && failedStep && <p className="pl-6 text-xs">{t('patch.run.failedAt', { step: props.stepLabel(failedStep) })}</p>}
          {!run.aborted && run.error && <p className="break-words pl-6 font-mono text-xs">{t('patch.run.reason')}: {updaterDetail(t, locale, run.error)}</p>}
        </Notice>
      )}

      <div className="grid gap-4 lg:grid-cols-2">
        <ol className="space-y-1.5" data-testid="patch-steps">
          {run.steps.map((s) => (
            <li key={s.id} className="flex items-start gap-2 text-sm" data-step={s.id} data-status={s.status}>
              <span className="mt-0.5 shrink-0"><StepIcon status={s.status} /></span>
              <span className={s.status === 'pending' ? 'text-muted' : s.status === 'skipped' ? 'text-muted line-through' : ''}>
                {props.stepLabel(s)}
                <span className="sr-only"> — {t(`patch.stepState.${s.status}`)}</span>
              </span>
            </li>
          ))}
        </ol>
        <div className="space-y-3">
          {relevantServices.length > 0 && <ServicesTable services={relevantServices} t={t} />}
        </div>
      </div>

      <div>
        <button type="button" className="inline-flex items-center gap-1 text-sm font-medium text-primary" onClick={props.onToggleLog} aria-expanded={props.showLog}>
          {props.showLog ? <ChevronUp className="h-4 w-4" /> : <ChevronDown className="h-4 w-4" />}
          {props.showLog ? t('patch.run.hideLog') : t('patch.run.showLog')} ({props.events.length})
        </button>
        {props.showLog && (
          <div
            ref={logRef}
            onScroll={(e) => {
              const el = e.currentTarget;
              stick.current = el.scrollHeight - el.scrollTop - el.clientHeight < 24;
            }}
            className="mt-2 max-h-72 overflow-y-auto rounded-lg bg-surface-2 px-3 py-2 font-mono text-xs space-y-0.5"
            role="log"
            aria-live="off"
            data-testid="patch-log"
          >
            {props.events.map((e) => (
              <div key={e.seq} className="flex flex-wrap items-center gap-x-2">
                <span className="text-muted">{props.formatDateTime(e.time)}</span>
                {(e.level === 'error' || e.level === 'warn') && <StatusBadge tone={e.level === 'error' ? 'danger' : 'warn'} label={t(`patch.run.level.${e.level}`)} />}
                <span>{props.eventText(e)}</span>
              </div>
            ))}
          </div>
        )}
      </div>
      </div>
    </Card>
  );
}

/** When a cluster is configured: the patch is installed on this server, other nodes are updated from the Cluster tab; shows in one line how many nodes are up to date. */
function ClusterPatchLine() {
  const { hasCapability } = useCapabilities();
  return hasCapability('ha_cluster') ? <ClusterPatchLineInner /> : null;
}

function ClusterPatchLineInner() {
  const { t } = useI18n();
  // Without a cluster definition the map endpoint returns 404 (single server): only requested when a spec exists.
  const def = useApi<{ spec?: unknown }>('/api/v1/assurance/cluster/nodes');
  const map = useApi<{ nodes?: { name: string; outdated?: string[] }[] }>(def.data?.spec ? '/api/v1/assurance/cluster/map' : null);
  const nodes = map.data?.nodes || [];
  if (nodes.length === 0) return null;
  const current = nodes.filter((n) => (n.outdated || []).length === 0).length;
  return (
    <Notice tone={current < nodes.length ? 'warn' : 'neutral'} testId="patch-cluster-line">
      {t('patch.cluster.line', { current, total: nodes.length })}{' '}
      <Link href="/system?tab=cluster" className="font-medium text-primary hover:underline">{t('patch.cluster.link')}</Link>
    </Notice>
  );
}
