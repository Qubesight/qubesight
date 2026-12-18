// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// System and Cluster > Capacity. Measures how many events/sec (TPS) one worker replica can process on this host: event decoding, SQL parsing and batched ClickHouse writes
// (including summary-table views) run through the real ingest path in a temporary database, so real data is never touched. The result is compared with the target rate (expected TPS asked at install)
// and the needed environment is recommended (worker replicas, CPU/RAM, ClickHouse, Vector, Redpanda, disk, .env values). Visible to admins only.

import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import Link from 'next/link';
import { AlertTriangle, CheckCircle2, Copy, Play, Square, X } from 'lucide-react';
import { CubeLoader } from '@/components/ui/CubeLoader';
import { useI18n } from '@/i18n';
import { copyText } from '@/lib/clipboard';
import { useTimeZone } from '@/lib/timezone';
import Button from '@/components/ui/Button';
import StatusBadge from '@/components/ui/StatusBadge';
import { Kpi } from '@/components/ui/Kpi';
import Notice from '@/components/ui/Notice';
import InfoHint from '@/components/ui/InfoHint';
import { Modal } from '@/components/assurance/shared';
import { formatBytes } from './patchTypes';
import {
  composeCPUs, composeGiB, estimateSeconds, isRunning, normalizeStatus, parseWarning, pickShown,
  type BenchGap, type BenchProfile, type BenchProfileResult, type BenchRecommendation, type BenchSettings, type BenchStatus, type GapComponent, type IngestPath, type SqlMix,
  type BenchDisk,
} from './benchmarkTypes';

const BASE = '/api/v1/admin/benchmark';
const MAX_SQL = 500;
const STALE_MS = 30 * 24 * 3600 * 1000;
const PROFILES: BenchProfile[] = ['simple', 'heavy', 'custom'];
const STATE_TONE: Record<string, 'success' | 'danger' | 'warning' | 'info' | 'neutral'> = { done: 'success', failed: 'danger', cancelled: 'warning', running: 'info', idle: 'neutral' };

interface ApiResult<T> {
  ok: boolean;
  status: number;
  data: T | null;
  /** Machine-readable error code (benchmark.err.* key); empty on success. */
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
    return { ok: false, status: res.status, data: body as T, code: raw || (res.status === 403 || res.status === 401 ? 'forbidden' : 'internal') };
  } catch {
    return { ok: false, status: 0, data: null, code: 'network' };
  }
}

const jsonInit = (method: string, body?: unknown): RequestInit => ({ method, headers: { 'Content-Type': 'application/json' }, body: body === undefined ? undefined : JSON.stringify(body) });

const WORKER_DOWN = new Set(['worker_unavailable', 'worker_not_configured', 'worker_rejected']);

type TFn = (key: string, params?: Record<string, string | number>) => string;
type Notice = { tone: 'danger' | 'success' | 'warning' | 'info'; text: string };

export default function BenchmarkView() {
  const { t, locale } = useI18n();
  const { formatDateTime } = useTimeZone();
  const loc = locale === 'tr' ? 'tr-TR' : 'en-US';
  const fmt = useCallback(
    (x: number, digits?: number) => new Intl.NumberFormat(loc, { maximumFractionDigits: digits ?? (Math.abs(x) >= 100 ? 0 : 1) }).format(x),
    [loc],
  );

  const [status, setStatus] = useState<BenchStatus | null>(null);
  const [shown, setShown] = useState<BenchStatus | null>(null);
  const [history, setHistory] = useState<BenchStatus[]>([]);
  const [settings, setSettings] = useState<BenchSettings | null>(null);
  const [draft, setDraft] = useState<{ tps: string; path: IngestPath; mix: SqlMix }>({ tps: '', path: 'syslog', mix: 'simple' });
  const [rec, setRec] = useState<BenchRecommendation | null>(null);
  const [notice, setNotice] = useState<Notice | null>(null);
  const [workerDown, setWorkerDown] = useState('');
  const [busy, setBusy] = useState('');
  const [confirm, setConfirm] = useState<'start' | 'cancel' | null>(null);
  const [loaded, setLoaded] = useState(false);

  const [duration, setDuration] = useState('20');
  const [picked, setPicked] = useState<Record<BenchProfile, boolean>>({ simple: true, heavy: true, custom: false });
  const [sql, setSql] = useState('');
  const [live, setLive] = useState<number[]>([]);

  const errText = useCallback(
    (code: string) => {
      const key = `benchmark.err.${code}`;
      const txt = t(key);
      return txt === key ? t('benchmark.err.internal') : txt;
    },
    [t],
  );

  const loadHistory = useCallback(async () => {
    const r = await call<{ runs: BenchStatus[] }>(`${BASE}/history?limit=20`);
    const runs = r.ok && r.data ? (r.data.runs || []).map(normalizeStatus) : [];
    if (r.ok && r.data) setHistory(runs);
    return runs;
  }, []);

  const loadRecommendation = useCallback(
    async (tps: string, path: IngestPath, mix: SqlMix) => {
      const n = Number(tps);
      if (!/^\d{1,7}$/.test(tps.trim()) || n < 1 || n > 1_000_000) {
        setRec(null);
        return;
      }
      const r = await call<BenchRecommendation>(`${BASE}/recommend?eps=${n}&path=${path}&sql_mix=${mix}`);
      if (r.ok && r.data) setRec(r.data);
      else {
        setRec(null);
        setNotice({ tone: 'danger', text: errText(r.code) });
      }
    },
    [errText],
  );

  // Initial load: attach to a running measurement if any, fetch history and target settings.
  useEffect(() => {
    let alive = true;
    void (async () => {
      const [st, se, hi] = await Promise.all([call<BenchStatus>(`${BASE}/status`), call<BenchSettings>(`${BASE}/settings`), call<{ runs: BenchStatus[] }>(`${BASE}/history?limit=20`)]);
      if (!alive) return;
      const runs = hi.ok && hi.data ? (hi.data.runs || []).map(normalizeStatus) : [];
      setHistory(runs);
      if (st.ok && st.data) {
        const current = normalizeStatus(st.data);
        setStatus(current);
        if (current.state === 'running') setNotice({ tone: 'info', text: t('benchmark.run.attached') });
        else setShown(pickShown(current, runs));
      } else {
        if (WORKER_DOWN.has(st.code)) setWorkerDown(st.code);
        setShown(pickShown(null, runs));
      }
      if (se.ok && se.data) {
        setSettings(se.data);
        const d = { tps: se.data.expected_tps > 0 ? String(se.data.expected_tps) : '', path: se.data.ingest_path, mix: se.data.sql_profile };
        setDraft(d);
        if (se.data.expected_tps > 0) void loadRecommendation(d.tps, d.path, d.mix);
      }
      setLoaded(true);
    })();
    return () => {
      alive = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  // While running, status is polled every second; the live rate curve is accumulated in the browser.
  const running = isRunning(status);
  useEffect(() => {
    if (!running) return;
    const id = setInterval(async () => {
      const r = await call<BenchStatus>(`${BASE}/status`);
      if (r.ok && r.data) {
        const next = normalizeStatus(r.data);
        setStatus(next);
        if (next.phase === 'measuring' || next.phase === 'warmup') setLive((prev) => [...prev.slice(-119), next.live_tps]);
      }
    }, 1000);
    return () => clearInterval(id);
  }, [running]);

  // When a running measurement finishes: show the result, refresh history and the recommendation.
  const wasRunning = useRef(false);
  useEffect(() => {
    if (wasRunning.current && status && status.state !== 'running') {
      setShown(status);
      void loadHistory();
      if (status.state === 'done') void loadRecommendation(draft.tps, draft.path, draft.mix);
      if (status.state === 'failed') setNotice({ tone: 'danger', text: errText(status.error_code || 'internal') });
      if (status.state === 'cancelled') setNotice({ tone: 'warning', text: t('benchmark.err.cancelled') });
    }
    wasRunning.current = isRunning(status);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [status]);

  const sqlLines = useMemo(() => sql.split('\n').map((l) => l.trim()).filter((l) => l && !l.startsWith('--')), [sql]);
  const selected = PROFILES.filter((p) => picked[p]);
  const durationNum = Number(duration);

  const startError = useMemo(() => {
    if (!/^\d{1,3}$/.test(duration.trim()) || durationNum < 5 || durationNum > 60) return 'benchmark.run.badDuration';
    if (selected.length === 0) return 'benchmark.run.noProfile';
    if (picked.custom && sqlLines.length === 0) return 'benchmark.run.noSql';
    return '';
  }, [duration, durationNum, selected.length, picked.custom, sqlLines.length]);

  const startRun = useCallback(async () => {
    setConfirm(null);
    setBusy('start');
    setNotice(null);
    const body = { duration_seconds: durationNum, profiles: selected, sql_samples: picked.custom ? sqlLines.slice(0, MAX_SQL) : undefined };
    const r = await call<BenchStatus & { status?: BenchStatus }>(`${BASE}/start`, jsonInit('POST', body));
    setBusy('');
    if (r.ok && r.data) {
      setLive([]);
      setShown(null);
      setStatus(normalizeStatus(r.data));
      return;
    }
    if (r.code === 'already_running' && r.data && (r.data as { status?: BenchStatus }).status) {
      setStatus(normalizeStatus((r.data as { status: BenchStatus }).status));
      setNotice({ tone: 'info', text: t('benchmark.run.attached') });
      return;
    }
    if (WORKER_DOWN.has(r.code)) setWorkerDown(r.code);
    setNotice({ tone: 'danger', text: errText(r.code) });
  }, [durationNum, selected, picked.custom, sqlLines, errText, t]);

  const cancelRun = useCallback(async () => {
    setConfirm(null);
    setBusy('cancel');
    const r = await call<{ cancelled: boolean }>(`${BASE}/cancel`, jsonInit('POST'));
    setBusy('');
    if (!r.ok) setNotice({ tone: 'danger', text: errText(r.code) });
  }, [errText]);

  const tpsValid = /^\d{1,7}$/.test(draft.tps.trim()) && Number(draft.tps) >= 1 && Number(draft.tps) <= 1_000_000;
  const dirty = !!settings && (draft.tps !== (settings.expected_tps > 0 ? String(settings.expected_tps) : '') || draft.path !== settings.ingest_path || draft.mix !== settings.sql_profile);

  const saveTarget = useCallback(async () => {
    setBusy('save');
    setNotice(null);
    const r = await call<BenchSettings>(`${BASE}/settings`, jsonInit('PUT', { expected_tps: Number(draft.tps), ingest_path: draft.path, sql_profile: draft.mix }));
    setBusy('');
    if (r.ok && r.data) {
      setSettings(r.data);
      setNotice({ tone: 'success', text: t('benchmark.target.saved') });
      await loadRecommendation(draft.tps, draft.path, draft.mix);
    } else setNotice({ tone: 'danger', text: errText(r.code) });
  }, [draft, errText, loadRecommendation, t]);

  const profileLabel = useCallback((p: string) => (PROFILES.includes(p as BenchProfile) ? t(`benchmark.profile.${p}`) : p), [t]);

  const warningText = useCallback(
    (raw: string) => {
      const { code, args } = parseWarning(raw);
      const key = `benchmark.warn.${code}`;
      const params: Record<string, string> = {};
      args.forEach((a, i) => {
        params[String(i)] = i === 0 && ['few_batches', 'worker_cpu_bound', 'worker_memory_high'].includes(code) ? profileLabel(a) : a;
      });
      const txt = t(key, params);
      return txt === key ? raw : txt;
    },
    [t, profileLabel],
  );

  const copy = useCallback(
    async (text: string) => {
      const ok = await copyText(text);
      setNotice(ok ? { tone: 'success', text: t('benchmark.plan.copied') } : { tone: 'danger', text: t('i18nExtra.lib.copyFailed') });
    },
    [t],
  );

  const view = shown;
  const eta = running && status ? Math.max(0, Math.round(estimateSeconds(status.request.duration_seconds, status.request.profiles.length) * (1 - status.progress_pct / 100))) : 0;
  const blocked = !!workerDown;

  return (
    <div className="flex-1 p-5 space-y-3" data-testid="benchmark-view" data-loaded={loaded ? 'true' : 'false'}>
      <div className="flex max-w-3xl items-start gap-1">
        <p className="text-sm text-muted">{t('benchmark.subtitle')}</p>
        <InfoHint title={t('benchmark.scope.title')} text={t('benchmark.scope.body')} guide="operations/capacity/" testId="bench-scope-hint" />
      </div>

      {notice && (
        <div role="alert" className="flex items-start justify-between gap-3 rounded-lg border border-border bg-surface px-4 py-2.5" data-testid="bench-notice">
          <Notice tone={notice.tone === 'danger' ? 'danger' : notice.tone === 'warning' ? 'warn' : notice.tone === 'info' ? 'info' : 'ok'}>{notice.text}</Notice>
          <button type="button" aria-label={t('benchmark.run.confirmNo')} onClick={() => setNotice(null)} className="shrink-0 opacity-70 hover:opacity-100">
            <X className="h-4 w-4" />
          </button>
        </div>
      )}

      {workerDown && (
        <div role="alert" className="rounded-lg border border-border bg-surface px-4 py-2.5" data-testid="bench-worker-down">
          <Notice tone="warn">{errText(workerDown)}</Notice>
        </div>
      )}

      {/* Hedef */}
      <section className="rounded-lg border border-border bg-surface p-4 space-y-4" data-testid="bench-target">
        <div className="flex items-center gap-2 text-sm font-medium -mx-4 -mt-4 px-4 pt-3 pb-2.5 border-b border-border-strong">
          {t('benchmark.target.title')}
          <InfoHint text={t('benchmark.target.help')} />
        </div>
        <div className="grid gap-4 md:grid-cols-3">
          <div className="space-y-1">
            <label htmlFor="bench-tps" className="text-sm font-medium">{t('benchmark.target.tps')}</label>
            <input
              id="bench-tps"
              inputMode="numeric"
              value={draft.tps}
              disabled={!loaded}
              onChange={(e) => setDraft((d) => ({ ...d, tps: e.target.value.replace(/[^\d]/g, '').slice(0, 7) }))}
              placeholder={t('benchmark.target.tpsPlaceholder')}
              data-testid="bench-target-tps"
              className="w-full rounded-md border border-border-strong bg-background px-2.5 py-1.5 text-sm text-foreground"
            />
            {settings && settings.sources.expected_tps && <p className="text-xs text-muted">{t(`benchmark.target.source.${settings.sources.expected_tps}`)}</p>}
          </div>
          <div className="space-y-1">
            <label htmlFor="bench-path" className="text-sm font-medium">{t('benchmark.target.path')}</label>
            <select
              id="bench-path"
              value={draft.path}
              disabled={!loaded}
              onChange={(e) => setDraft((d) => ({ ...d, path: e.target.value as IngestPath }))}
              data-testid="bench-target-path"
              className="w-full rounded-md border border-border-strong bg-background px-2.5 py-1.5 text-sm text-foreground"
            >
              <option value="syslog">{t('benchmark.target.pathSyslog')}</option>
              <option value="kafka">{t('benchmark.target.pathKafka')}</option>
            </select>
          </div>
          <div className="space-y-1">
            <label htmlFor="bench-mix" className="text-sm font-medium">{t('benchmark.target.mix')}</label>
            <select
              id="bench-mix"
              value={draft.mix}
              disabled={!loaded}
              onChange={(e) => setDraft((d) => ({ ...d, mix: e.target.value as SqlMix }))}
              data-testid="bench-target-mix"
              className="w-full rounded-md border border-border-strong bg-background px-2.5 py-1.5 text-sm text-foreground"
            >
              <option value="simple">{t('benchmark.target.mixSimple')}</option>
              <option value="heavy">{t('benchmark.target.mixHeavy')}</option>
            </select>
          </div>
        </div>
        <div className="flex flex-wrap gap-2">
          <Button variant="outline" disabled={!loaded || !tpsValid || !!busy} onClick={() => void loadRecommendation(draft.tps, draft.path, draft.mix)} data-testid="bench-calculate">
            {t('benchmark.target.calculate')}
          </Button>
          <Button variant="outline" loading={busy === 'save'} disabled={!loaded || !tpsValid || !dirty || !!busy} onClick={() => void saveTarget()} data-testid="bench-save-target">
            {t('benchmark.target.save')}
          </Button>
        </div>
      </section>

      {/* Measurement form / progress */}
      {running && status ? (
        <section className="rounded-lg border border-info bg-surface p-4 space-y-4" data-testid="bench-running">
          <div className="flex flex-wrap items-center justify-between gap-3 -mx-4 -mt-4 px-4 pt-3 pb-2.5 border-b border-border-strong">
            <div className="flex items-center gap-2 text-sm font-medium">
              <CubeLoader className="h-5 w-5 animate-spin text-info" /> {t('benchmark.run.running')}
              <span className="text-sm font-normal text-muted">· {t('benchmark.run.startedBy', { user: status.requested_by || '—' })}</span>
            </div>
            <Button variant="danger-outline" size="sm" leftIcon={<Square className="h-3.5 w-3.5" />} loading={busy === 'cancel'} disabled={!!busy} onClick={() => setConfirm('cancel')} data-testid="bench-cancel">
              {t('benchmark.run.cancel')}
            </Button>
          </div>
          <div className="grid gap-4 md:grid-cols-[1fr_auto] items-end">
            <div className="space-y-2">
              <div className="flex flex-wrap items-center gap-2 text-sm">
                {status.profile && <span className="font-medium">{t('benchmark.run.profileOf', { index: status.profile_index, count: status.profile_count, profile: profileLabel(status.profile) })}</span>}
                <StatusBadge tone="info" status={t(`benchmark.phase.${['preparing', 'schema', 'warmup', 'measuring', 'cleanup', 'done'].includes(status.phase) ? status.phase : 'preparing'}`)} />
                <span className="text-xs text-muted">{t('benchmark.run.eta', { seconds: eta })}</span>
              </div>
              <div className="h-2 rounded-full bg-surface-2 overflow-hidden" role="progressbar" aria-valuemin={0} aria-valuemax={100} aria-valuenow={Math.round(status.progress_pct)}>
                <div className="h-full bg-primary transition-all" style={{ width: `${Math.min(100, status.progress_pct)}%` }} />
              </div>
              <Sparkline values={live} className="h-12 w-full text-primary" />
            </div>
            <div className="text-right">
              <div className="text-xs text-muted">{t('benchmark.run.liveTps')}</div>
              <div className="text-3xl font-medium tabular-nums" data-testid="bench-live-tps">{fmt(status.live_tps)}</div>
              <div className="text-xs text-muted">{t('benchmark.result.unit')}</div>
            </div>
          </div>
        </section>
      ) : (
        <section className="rounded-lg border border-border bg-surface p-4 space-y-4" data-testid="bench-run">
          <div className="flex items-center gap-2 text-sm font-medium -mx-4 -mt-4 px-4 pt-3 pb-2.5 border-b border-border-strong">
            {t('benchmark.run.title')}
          </div>
          <div className="max-w-[200px]">
            <div className="space-y-1">
              <div className="flex items-center gap-1">
                <label htmlFor="bench-duration" className="text-sm font-medium">{t('benchmark.run.duration')}</label>
                <InfoHint text={t('benchmark.run.durationHelp')} />
              </div>
              <input
                id="bench-duration"
                inputMode="numeric"
                value={duration}
                onChange={(e) => setDuration(e.target.value.replace(/[^\d]/g, '').slice(0, 3))}
                data-testid="bench-duration"
                className="w-full rounded-md border border-border-strong bg-background px-2.5 py-1.5 text-sm text-foreground"
              />
            </div>
          </div>
          <fieldset className="space-y-2">
            <legend className="text-sm font-medium mb-1">{t('benchmark.run.profiles')}</legend>
            {PROFILES.map((p) => (
              <div key={p} className="flex items-center gap-2 text-sm">
                <label className="flex items-center gap-2 cursor-pointer">
                  <input
                    type="checkbox"
                    checked={picked[p]}
                    onChange={(e) => setPicked((s) => ({ ...s, [p]: e.target.checked }))}
                    data-testid={`bench-profile-${p}`}
                  />
                  <span className="font-medium">{t(`benchmark.run.${p}`)}</span>
                </label>
                <InfoHint text={p === 'custom' ? t('benchmark.run.customHelp', { max: MAX_SQL }) : t(`benchmark.run.${p}Help`)} />
              </div>
            ))}
          </fieldset>
          {picked.custom && (
            <div className="space-y-1">
              <label htmlFor="bench-sql" className="text-sm font-medium">{t('benchmark.run.customLabel')}</label>
              <textarea
                id="bench-sql"
                value={sql}
                onChange={(e) => setSql(e.target.value)}
                rows={5}
                spellCheck={false}
                autoComplete="off"
                placeholder={t('benchmark.run.customPlaceholder')}
                data-testid="bench-sql"
                className="w-full rounded-md border border-border-strong bg-background px-2.5 py-1.5 text-sm font-mono text-foreground"
              />
              <p className="text-xs text-muted">{t('benchmark.run.customPrivacy')}</p>
            </div>
          )}
          {startError && loaded && <Notice tone="warn" testId="bench-start-error">{t(startError)}</Notice>}
          <Button variant="primary" leftIcon={<Play className="h-4 w-4" />} loading={busy === 'start'} disabled={!!startError || !!busy || blocked || !loaded} onClick={() => setConfirm('start')} data-testid="bench-start">
            {t('benchmark.run.start')}
          </Button>
        </section>
      )}

      {/* Result */}
      <section className="space-y-4" data-testid="bench-result">
        <div className="flex flex-wrap items-center gap-2 font-medium">
          {t('benchmark.result.title')}
          {view && view.state !== 'idle' && <StatusBadge tone={STATE_TONE[view.state] || 'neutral'} status={t(`benchmark.state.${view.state}`)} />}
          {view && view.finished_at && (
            <span className="text-sm font-normal text-muted">{t('benchmark.result.finished', { when: formatDateTime(view.finished_at), user: view.requested_by || '—' })}</span>
          )}
        </div>
        {!view || (view.results.length === 0 && view.state !== 'failed') ? (
          <p className="rounded-lg border border-border bg-surface p-4 text-sm text-muted" data-testid="bench-none">{t('benchmark.result.none')}</p>
        ) : (
          <>
            {view.state === 'failed' && (
              <div className="rounded-lg border border-border bg-surface p-4 text-sm" role="alert" data-testid="bench-failed">
                <Notice tone="danger">{errText(view.error_code || 'internal')}</Notice>
                {view.error && <div className="mt-1 break-words pl-6 text-xs text-muted">{view.error}</div>}
              </div>
            )}
            {view.results.map((r) => (
              <ResultCard key={r.profile} r={r} view={view} t={t} fmt={fmt} profileLabel={profileLabel} />
            ))}
            {view.warnings.length > 0 && (
              <ul className="space-y-1.5 rounded-lg border border-border bg-surface p-4 text-sm" data-testid="bench-warnings">
                {view.warnings.map((w) => (
                  <li key={w}><Notice tone="warn">{warningText(w)}</Notice></li>
                ))}
              </ul>
            )}
            {view.environment && <EnvCard env={view.environment} t={t} fmt={fmt} />}
          </>
        )}
      </section>

      {/* Assessment and recommendation */}
      {rec ? (
        <Recommendation rec={rec} t={t} fmt={fmt} formatDateTime={formatDateTime} profileLabel={profileLabel} onCopy={(s) => void copy(s)} />
      ) : (
        loaded && !tpsValid && <p className="rounded-lg border border-border bg-surface p-4 text-sm text-muted" data-testid="bench-target-missing">{t('benchmark.target.notSet')}</p>
      )}

      {/* History */}
      <section className="rounded-lg border border-border bg-surface p-4 space-y-3" data-testid="bench-history">
        <div className="flex items-center gap-2 text-sm font-medium -mx-4 -mt-4 px-4 pt-3 pb-2.5 border-b border-border-strong">
          {t('benchmark.history.title')}
        </div>
        {history.length === 0 ? (
          <p className="text-sm text-muted">{t('benchmark.history.empty')}</p>
        ) : (
          <div className="overflow-x-auto">
            <table className="w-full text-sm">
              <thead>
                <tr className="text-left text-xs text-muted border-b border-border">
                  <th className="py-2 pr-4 font-medium">{t('benchmark.history.when')}</th>
                  <th className="py-2 pr-4 font-medium">{t('benchmark.history.by')}</th>
                  <th className="py-2 pr-4 font-medium">{t('benchmark.history.state')}</th>
                  <th className="py-2 pr-4 font-medium">{t('benchmark.history.results')}</th>
                  <th className="py-2 font-medium" />
                </tr>
              </thead>
              <tbody>
                {history.map((h) => (
                  <tr key={h.id} className="border-b border-border align-top">
                    <td className="py-2 pr-4 whitespace-nowrap">{formatDateTime(h.finished_at || h.started_at)}</td>
                    <td className="py-2 pr-4">{h.requested_by || '—'}</td>
                    <td className="py-2 pr-4"><StatusBadge tone={STATE_TONE[h.state] || 'neutral'} status={t(`benchmark.state.${h.state}`)} /></td>
                    <td className="py-2 pr-4 tabular-nums">
                      {h.results.length === 0 ? '—' : h.results.map((r) => `${profileLabel(r.profile)}: ${fmt(r.tps_avg)}`).join(', ')}
                    </td>
                    <td className="py-2 text-right">
                      <Button size="xs" variant="outline" onClick={() => setShown(h)} data-testid={`bench-history-show-${h.id}`}>{t('benchmark.history.show')}</Button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>

      <Modal
        open={!!confirm}
        onClose={() => setConfirm(null)}
        testId="bench-confirm"
        title={confirm === 'start' ? t('benchmark.run.confirmTitle') : t('benchmark.run.cancelTitle')}
        footer={(
          <>
            <Button variant="outline" onClick={() => setConfirm(null)} data-testid="bench-confirm-no">{t('benchmark.run.confirmNo')}</Button>
            <Button variant={confirm === 'start' ? 'primary' : 'danger'} onClick={() => (confirm === 'start' ? void startRun() : void cancelRun())} data-testid="bench-confirm-yes">
              {confirm === 'start' ? t('benchmark.run.confirmYes') : t('benchmark.run.cancelYes')}
            </Button>
          </>
        )}
      >
        <p className="text-sm text-muted">
          {confirm === 'start' ? t('benchmark.run.confirmBody', { seconds: estimateSeconds(durationNum || 20, selected.length || 1) }) : t('benchmark.run.cancelBody')}
        </p>
      </Modal>
    </div>
  );
}

// ---- sub-components ----

function Sparkline({ values, className }: { values: number[]; className?: string }) {
  if (values.length < 2) return <div className={className} aria-hidden="true" />;
  const max = Math.max(...values, 1);
  const pts = values.map((v, i) => `${((i / (values.length - 1)) * 100).toFixed(2)},${(30 - (v / max) * 28 - 1).toFixed(2)}`).join(' ');
  return (
    <svg viewBox="0 0 100 30" preserveAspectRatio="none" className={className} aria-hidden="true">
      <polyline points={pts} fill="none" stroke="currentColor" strokeWidth="1.5" vectorEffect="non-scaling-stroke" />
    </svg>
  );
}

/** One measured figure as a shared Kpi tile; the testid sits on the value so tests read the number only. */
function Stat({ label, value, sub, testId }: { label: string; value: string; sub?: string; testId?: string }) {
  return <Kpi compact label={label} value={<span data-testid={testId}>{value}</span>} sub={sub} className="rounded-lg border border-border" />;
}

function ResultCard({ r, view, t, fmt, profileLabel }: { r: BenchProfileResult; view: BenchStatus; t: TFn; fmt: (x: number, d?: number) => string; profileLabel: (p: string) => string }) {
  const limit = view.environment && view.environment.worker_cpu_limit > 0 ? view.environment.worker_cpu_limit : 0;
  const series = r.series || [];
  const max = Math.max(...series, r.tps_avg, 1);
  return (
    <div className="rounded-lg border border-border bg-surface p-4 space-y-4" data-testid={`bench-result-${r.profile}`}>
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <div className="font-medium">{profileLabel(r.profile)}</div>
          <div className="text-xs text-muted">{t('benchmark.result.events', { count: fmt(r.events, 0), seconds: fmt(r.seconds), batches: r.batches })}</div>
        </div>
        <div className="text-right">
          <div className="text-xs text-muted">{t('benchmark.result.avg')}</div>
          <div className="text-4xl font-medium tabular-nums text-primary" data-testid={`bench-tps-${r.profile}`}>{fmt(r.tps_avg)}</div>
          <div className="text-xs text-muted">{t('benchmark.result.unit')}</div>
        </div>
      </div>
      <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-3">
        <Stat label={t('benchmark.result.median')} value={fmt(r.tps_median)} sub={`${t('benchmark.result.peak')}: ${fmt(r.tps_peak)}`} />
        <Stat label={t('benchmark.result.batch')} value={`${fmt(r.batch_p50_ms, 0)} ms`} sub={t('benchmark.result.batchValue', { p50: fmt(r.batch_p50_ms, 0), p95: fmt(r.batch_p95_ms, 0) })} />
        <Stat
          label={t('benchmark.result.cpu')}
          value={limit ? t('benchmark.result.cpuOf', { cores: fmt(r.worker_cpu_cores, 2), limit: fmt(limit, 2) }) : t('benchmark.result.cpuValue', { cores: fmt(r.worker_cpu_cores, 2) })}
        />
        <Stat label={t('benchmark.result.rss')} value={r.worker_rss_peak_bytes > 0 ? formatBytes(r.worker_rss_peak_bytes) : '—'} />
        <Stat label={t('benchmark.result.ch')} value={t('benchmark.result.chValue', { avg: fmt(r.clickhouse_cpu_busy_avg * 100, 0), max: fmt(r.clickhouse_cpu_busy_max * 100, 0) })} />
        <Stat label={t('benchmark.result.bytes')} value={t('benchmark.result.bytesValue', { bytes: fmt(r.clickhouse_bytes_per_event, 0) })} sub={`${t('benchmark.result.msg')}: ${formatBytes(r.avg_message_bytes)}`} />
      </div>
      {series.length > 0 && (
        <div>
          <div className="text-xs text-muted mb-1">{t('benchmark.result.series')}</div>
          <div className="flex items-end gap-0.5 h-16" role="img" aria-label={t('benchmark.result.series')}>
            {series.map((v, i) => (
              <div key={i} className="flex-1 min-w-[2px] rounded-t-sm bg-primary opacity-70" style={{ height: `${Math.max(2, (v / max) * 100)}%` }} title={`${fmt(v)} ${t('benchmark.result.unit')}`} />
            ))}
          </div>
        </div>
      )}
    </div>
  );
}

function EnvCard({ env, t, fmt }: { env: NonNullable<BenchStatus['environment']>; t: TFn; fmt: (x: number, d?: number) => string }) {
  const rows: [string, string][] = [
    [t('benchmark.env.cpus'), String(env.num_cpu)],
    [t('benchmark.env.cpuLimit'), env.worker_cpu_limit > 0 ? fmt(env.worker_cpu_limit, 2) : t('benchmark.env.unlimited')],
    [t('benchmark.env.memLimit'), env.worker_memory_limit_bytes > 0 ? formatBytes(env.worker_memory_limit_bytes) : t('benchmark.env.unlimited')],
    [t('benchmark.env.baseline'), fmt(env.baseline_cpu_cores, 2)],
    [t('benchmark.env.chVersion'), env.clickhouse_version || '—'],
    [t('benchmark.env.chCpus'), env.clickhouse_cpus > 0 ? String(env.clickhouse_cpus) : '—'],
    [t('benchmark.env.chMem'), env.clickhouse_memory_bytes > 0 ? formatBytes(env.clickhouse_memory_bytes) : '—'],
    [t('benchmark.env.disk'), env.disk_free_bytes > 0 ? formatBytes(env.disk_free_bytes) : '—'],
    [t('benchmark.env.engine'), env.table_engine || '—'],
  ];
  return (
    <details className="rounded-lg border border-border bg-surface p-4 text-sm" data-testid="bench-env">
      <summary className="cursor-pointer select-none flex items-center gap-2 font-medium">
        {t('benchmark.env.title')}
      </summary>
      <dl className="mt-3 grid gap-x-6 gap-y-1 sm:grid-cols-2">
        {rows.map(([k, v]) => (
          <div key={k} className="flex justify-between gap-3 border-b border-border py-1">
            <dt className="text-muted">{k}</dt>
            <dd className="font-mono text-xs text-right">{v}</dd>
          </div>
        ))}
      </dl>
    </details>
  );
}

// Disk and retention (two-line summary): retention, daily disk use, how many days the free disk lasts at this load, and what happens when the disk fills.
// Details and settings live in one place: Data and Backup > Retention.
function DiskRetention({ disk, t, fmt }: { disk: BenchDisk; t: TFn; fmt: (x: number, d?: number) => string }) {
  const unlimited = disk.retention_days === 0;
  const guard = !disk.guard_enabled
    ? t('benchmark.disk.guardOff')
    : t(disk.guard_action === 'free_oldest' ? 'benchmark.disk.guardFree' : disk.guard_action === 'drop_new' ? 'benchmark.disk.guardDrop' : 'benchmark.disk.guardPause', { pct: disk.guard_threshold_percent });
  return (
    <div className="rounded-lg border border-border bg-surface p-4 text-sm space-y-1" data-testid="bench-disk">
      <div className="text-sm font-medium -mx-4 -mt-4 px-4 pt-3 pb-2.5 border-b border-border-strong">{t('benchmark.disk.title')}</div>
      <ul className="space-y-0.5">
        <li data-testid="bench-disk-retention">{unlimited ? t('benchmark.disk.unlimited') : t('benchmark.disk.retention', { days: disk.retention_days, need: formatBytes(disk.need_bytes) })}</li>
        <li>{t('benchmark.disk.perDay', { perDay: formatBytes(disk.per_day_bytes) })}</li>
        {disk.free_bytes > 0 && <li data-testid="bench-disk-fit">{t('benchmark.disk.fit', { free: formatBytes(disk.free_bytes), days: fmt(disk.days_fit, 0) })}</li>}
      </ul>
      <p className="text-muted">
        <span data-testid="bench-disk-guard">{guard}</span>{' '}
        <Link href="/data?tab=retention" className="font-medium text-primary hover:underline">{t('benchmark.disk.settings')}</Link>
      </p>
    </div>
  );
}

const GAP_COMPONENTS: GapComponent[] = ['worker', 'clickhouse', 'vector', 'redpanda', 'host'];
const GAP_TONE: Record<BenchGap['status'], 'success' | 'danger' | 'warning' | 'neutral'> = { ok: 'success', increase: 'danger', tight: 'warning', unknown: 'neutral', unlimited: 'neutral' };

function Recommendation({ rec, t, fmt, formatDateTime, profileLabel, onCopy }: {
  rec: BenchRecommendation;
  t: TFn;
  fmt: (x: number, d?: number) => string;
  formatDateTime: (v: string | Date) => string;
  profileLabel: (p: string) => string;
  onCopy: (s: string) => void;
}) {
  const { plan, measured, verdict, current } = rec;
  const gaps = rec.gaps || [];
  const headroomPct = Math.round(plan.headroom * 100);
  const stale = !!measured?.finished_at && Date.now() - new Date(measured.finished_at).getTime() > STALE_MS;
  const gib = (x: number) => fmt(x, 1);
  const env = plan.env || {};
  const envText = Object.keys(env).sort().map((k) => `${k}=${env[k]}`).join('\n');
  // The numbers in the table must match the .env values below (e.g. for Vector the model ceiling is 2 CPU while the .env example recommends 1.5 per instance).
  const cpuOf = (key: string, fallback: number) => composeCPUs(env[key]) || fallback;
  const ramOf = (key: string, fallback: number) => composeGiB(env[key]) || fallback;
  const rows: [string, string, string?][] = [
    [t('benchmark.plan.worker'), t('benchmark.plan.workerValue', { replicas: plan.worker.replicas, cpu: fmt(cpuOf('WORKER_CPUS', plan.worker.cpu_each), 1), ram: gib(ramOf('WORKER_MEMORY', plan.worker.ram_gib_each)) }), t('benchmark.plan.workerExtra', { partitions: plan.worker.partitions, per: fmt(plan.worker.per_worker_eps, 0) })],
    [
      t('benchmark.plan.clickhouse'),
      t('benchmark.plan.clickhouseValue', { cpu: fmt(cpuOf('CLICKHOUSE_CPUS', plan.clickhouse.cpu_recommended), 1), min: fmt(plan.clickhouse.cpu_min, 1), ram: gib(ramOf('CLICKHOUSE_MEMORY', plan.clickhouse.ram_recommended_gib)), ramMin: gib(plan.clickhouse.ram_min_gib) }),
      rec.disk && rec.disk.retention_days === 0
        ? t('benchmark.plan.clickhouseDiskUnlimited', { perDay: formatBytes(plan.clickhouse.disk_per_day_bytes) })
        : t('benchmark.plan.clickhouseDisk', { perDay: formatBytes(plan.clickhouse.disk_per_day_bytes), retention: plan.clickhouse.retention_days, total: formatBytes(plan.clickhouse.disk_total_bytes) }),
    ],
  ];
  if (plan.vector) rows.push([t('benchmark.plan.vector'), t('benchmark.plan.vectorValue', { instances: plan.vector.instances, cpu: fmt(cpuOf('VECTOR_CPUS', plan.vector.cpu_limit_each), 1), ram: gib(ramOf('VECTOR_MEMORY', plan.vector.ram_gib_each)) })]);
  rows.push([t('benchmark.plan.redpanda'), t('benchmark.plan.redpandaValue', { cpu: fmt(plan.redpanda.cpu, 1), ram: gib(plan.redpanda.ram_gib) }), t('benchmark.plan.redpandaExtra', { hours: fmt(plan.redpanda.buffer_hours, 0), buffer: formatBytes(plan.redpanda.buffer_bytes) })]);
  rows.push([t('benchmark.plan.host'), t('benchmark.plan.hostValue', { cpu: fmt(plan.host_total.cpu, 1), ram: gib(plan.host_total.ram_gib), minCpu: fmt(plan.host_min.cpu, 1), minRam: gib(plan.host_min.ram_gib) })]);

  const verdictText =
    verdict.state === 'meets'
      ? t('benchmark.verdict.meets', { headroom: headroomPct, safe: fmt(verdict.safe_eps, 0), target: fmt(verdict.target_eps, 0) })
      : verdict.state === 'scale_out'
        ? t('benchmark.verdict.scale_out', { safe: fmt(verdict.safe_eps, 0), target: fmt(verdict.target_eps, 0) })
        : t('benchmark.verdict.unknown');
  const Icon = verdict.state === 'meets' ? CheckCircle2 : AlertTriangle;
  const tone = verdict.state === 'meets' ? 'border-success bg-surface' : verdict.state === 'scale_out' ? 'border-warning bg-surface' : 'border-border bg-surface-2';

  // Gap table: value formats, ".env"/command hint and the "what to increase" summary.
  const fmtVal = (g: BenchGap, v: number): string => {
    if (v <= 0) return '—';
    if (g.unit === 'count') return fmt(v, 0);
    if (g.unit === 'cores') return fmt(v, 2);
    if (g.unit === 'gib') return `${fmt(v, v < 10 ? 2 : 1)} GiB`;
    return formatBytes(v);
  };
  const fmtDelta = (g: BenchGap): string => `+${g.unit === 'bytes' ? formatBytes(g.delta) : g.unit === 'gib' ? `${fmt(g.delta, 1)} GiB` : fmt(g.delta, g.unit === 'count' ? 0 : 2)}`;
  const hintOf = (g: BenchGap): string => {
    if (g.status === 'unlimited') return rec.disk ? t('benchmark.gap.hint.diskUnlimited', { days: fmt(rec.disk.days_fit, 0) }) : '';
    if (g.status === 'ok' || g.status === 'unknown') return '';
    if (g.component === 'worker' && g.resource === 'replicas') return t('benchmark.gap.hint.workerReplicas', { n: fmt(g.need, 0), partitions: plan.worker.partitions });
    if (g.component === 'vector' && g.resource === 'replicas') return t('benchmark.gap.hint.vectorReplicas', { n: fmt(g.need, 0) });
    if (g.resource === 'disk') return t('benchmark.gap.hint.disk');
    if (g.component === 'host') return t('benchmark.gap.hint.host', { minCpu: fmt(plan.host_min.cpu, 1), minRam: gib(plan.host_min.ram_gib) });
    const suggested = g.key && env[g.key] ? `${g.key}=${env[g.key]}` : g.key || '';
    if (g.status === 'tight') return `${suggested ? `${suggested}; ` : ''}${t('benchmark.gap.hint.tight', { min: fmtVal(g, g.min || 0) })}`;
    return suggested;
  };
  const increases = gaps.filter((g) => g.status === 'increase');
  const increaseSummary = GAP_COMPONENTS.map((c) => {
    const items = increases.filter((g) => g.component === c).map((g) => `${t(`benchmark.gap.res.${g.resource}`)} ${fmtVal(g, g.now)} → ${fmtVal(g, g.need)} (${fmtDelta(g)})`);
    return items.length ? `${t(`benchmark.gap.comp.${c}`)}: ${items.join(', ')}` : '';
  }).filter(Boolean);
  const coverage = verdict.target_eps > 0 && verdict.safe_eps > 0 ? Math.min(999, Math.round((100 * verdict.safe_eps) / verdict.target_eps)) : 0;
  const bottleneckLabel = current.bottleneck ? t(`benchmark.current.bottleneck${current.bottleneck === 'vector' ? 'Vector' : 'Worker'}`) : '';

  return (
    <section className="rounded-lg border border-border bg-surface p-4 space-y-5" data-testid="bench-recommend">
      <div className="flex flex-wrap items-center gap-2 font-medium">
        {t('benchmark.current.title')}
        <StatusBadge tone={plan.confidence === 'measured_here' ? 'success' : plan.confidence === 'measured' ? 'info' : 'warning'} status={t(`benchmark.verdict.confidence.${plan.confidence}`)} />
      </div>

      {/* Current environment: events/sec as-is, and the target */}
      <div className="space-y-3" data-testid="bench-current">
        <div className="grid gap-3 sm:grid-cols-3">
          <Stat label={t('benchmark.current.now')} value={current.pipeline_eps > 0 ? fmt(current.pipeline_eps, 0) : '—'} sub={bottleneckLabel ? `${t('benchmark.current.bottleneck')}: ${bottleneckLabel}` : undefined} testId="bench-current-eps" />
          <Stat label={t('benchmark.current.safe')} value={verdict.safe_eps > 0 ? fmt(verdict.safe_eps, 0) : '—'} sub={t('benchmark.current.safeHelp', { headroom: headroomPct })} testId="bench-safe-eps" />
          <Stat label={t('benchmark.current.target')} value={fmt(verdict.target_eps, 0)} sub={t('benchmark.result.unit')} testId="bench-target-eps" />
        </div>
        {verdict.safe_eps > 0 ? (
          <div className="space-y-1">
            <div className="h-2 rounded-full bg-surface-2 overflow-hidden" role="progressbar" aria-valuemin={0} aria-valuemax={100} aria-valuenow={Math.min(100, coverage)}>
              <div className={`h-full ${coverage >= 100 ? 'bg-success' : 'bg-warning'}`} style={{ width: `${Math.min(100, coverage)}%` }} />
            </div>
            <div className="text-xs text-muted" data-testid="bench-coverage">{t('benchmark.current.coverage', { pct: coverage })}</div>
          </div>
        ) : (
          <p className="text-sm text-muted" data-testid="bench-current-none">{t('benchmark.current.noMeasurement')}</p>
        )}
        {(current.worker_eps > 0 || current.vector_eps > 0) && (
          <ul className="text-xs text-muted space-y-0.5" data-testid="bench-stages">
            {current.worker_eps > 0 && <li>{t('benchmark.current.workerStage', { replicas: current.worker_replicas, eps: fmt(current.worker_eps, 0) })}</li>}
            {current.vector_eps > 0 && <li>{t('benchmark.current.vectorStage', { instances: Math.max(1, current.vector_instances), eps: fmt(current.vector_eps, 0) })}</li>}
          </ul>
        )}
        <div className={`rounded-lg border px-4 py-3 text-sm flex items-start gap-2 ${tone}`} data-testid="bench-verdict" data-verdict={verdict.state}>
          <Icon className={`h-4 w-4 mt-0.5 shrink-0 ${verdict.state === 'meets' ? 'text-success' : 'text-warning'}`} />
          <div>
            <div>{verdictText}</div>
            {measured && measured.source === 'benchmark' && measured.finished_at && (
              <div className="mt-1 text-xs text-muted" data-testid="bench-measured-from">
                {measured.pipeline_factor < 1
                  ? t('benchmark.verdict.measuredFromDerated', {
                      profile: profileLabel(measured.profile || ''),
                      tps: fmt(measured.worker_eps, 0),
                      cut: Math.round((1 - measured.pipeline_factor) * 100),
                      eff: fmt(measured.effective_worker_eps, 0),
                      when: formatDateTime(measured.finished_at),
                    })
                  : t('benchmark.verdict.measuredFrom', { profile: profileLabel(measured.profile || ''), tps: fmt(measured.worker_eps, 0), when: formatDateTime(measured.finished_at) })}
              </div>
            )}
            {stale && <Notice tone="warn" size="xs" className="mt-1">{t('benchmark.verdict.stale')}</Notice>}
          </div>
        </div>
      </div>

      {rec.disk && <DiskRetention disk={rec.disk} t={t} fmt={fmt} />}

      {/* What must be increased to reach the target? */}
      <div className="space-y-3" data-testid="bench-gaps-section">
        <div className="flex items-center gap-1 font-medium">{t('benchmark.gap.title')} <InfoHint text={t('benchmark.gap.help')} /></div>
        {increaseSummary.length > 0 ? (
          <div className="rounded-lg border border-danger bg-surface px-4 py-3 text-sm" data-testid="bench-increase-list">
            <div className="font-medium mb-1">{t('benchmark.current.needsIncrease')}</div>
            <ul className="list-disc pl-5 space-y-0.5">
              {increaseSummary.map((line) => <li key={line}>{line}</li>)}
            </ul>
          </div>
        ) : (
          <Notice tone={verdict.state === 'meets' ? 'ok' : 'neutral'} testId="bench-increase-none">
            {verdict.state === 'scale_out' ? t('benchmark.current.needsIncreaseNone') : verdict.state === 'meets' ? t('benchmark.current.allGood') : ''}
          </Notice>
        )}
        <div className="overflow-x-auto">
          <table className="w-full text-sm" data-testid="bench-gaps">
            <thead>
              <tr className="text-left text-xs text-muted border-b border-border">
                <th className="py-2 pr-4 font-medium">{t('benchmark.gap.component')}</th>
                <th className="py-2 pr-4 font-medium">{t('benchmark.gap.resource')}</th>
                <th className="py-2 pr-4 font-medium text-right">{t('benchmark.gap.now')}</th>
                <th className="py-2 pr-4 font-medium text-right">{t('benchmark.gap.need')}</th>
                <th className="py-2 pr-4 font-medium">{t('benchmark.gap.status')}</th>
                <th className="py-2 font-medium">{t('benchmark.gap.action')}</th>
              </tr>
            </thead>
            <tbody>
              {GAP_COMPONENTS.flatMap((c) =>
                gaps.filter((g) => g.component === c).map((g, i) => {
                  const hint = hintOf(g);
                  return (
                    <tr key={`${g.component}-${g.resource}`} className="border-b border-border align-top" data-testid={`bench-gap-${g.component}-${g.resource}`} data-status={g.status}>
                      <td className="py-2 pr-4 font-medium whitespace-nowrap">{i === 0 ? t(`benchmark.gap.comp.${g.component}`) : ''}</td>
                      <td className="py-2 pr-4 whitespace-nowrap">{t(`benchmark.gap.res.${g.resource}`)}</td>
                      <td className="py-2 pr-4 text-right tabular-nums whitespace-nowrap" title={g.status === 'unknown' ? t('benchmark.gap.unknownHelp') : t(`benchmark.gap.source.${g.source}`)}>{fmtVal(g, g.now)}</td>
                      <td className="py-2 pr-4 text-right tabular-nums whitespace-nowrap">{fmtVal(g, g.need)}</td>
                      <td className="py-2 pr-4 whitespace-nowrap">
                        <StatusBadge tone={GAP_TONE[g.status]} status={g.status === 'increase' || g.status === 'tight' ? `${t(`benchmark.gap.st.${g.status}`)} ${fmtDelta(g)}` : t(`benchmark.gap.st.${g.status}`)} />
                      </td>
                      <td className="py-2 text-xs text-muted break-words">{hint && <span className="font-mono">{hint}</span>}</td>
                    </tr>
                  );
                }),
              )}
            </tbody>
          </table>
        </div>
      </div>

      {/* Full target environment */}
      <div className="flex items-center gap-1 font-medium">{t('benchmark.plan.title', { eps: fmt(plan.eps, 0) })} <InfoHint text={t('benchmark.plan.headroomNote', { pay: 100 - headroomPct, headroom: headroomPct })} /></div>
      <div className="overflow-x-auto">
        <table className="w-full text-sm" data-testid="bench-plan">
          <thead>
            <tr className="text-left text-xs text-muted border-b border-border">
              <th className="py-2 pr-4 font-medium">{t('benchmark.plan.component')}</th>
              <th className="py-2 font-medium">{t('benchmark.plan.recommendation')}</th>
            </tr>
          </thead>
          <tbody>
            {rows.map(([name, value, extra]) => (
              <tr key={name} className="border-b border-border align-top">
                <td className="py-2 pr-4 font-medium whitespace-nowrap">{name}</td>
                <td className="py-2">
                  <div>{value}</div>
                  {extra && <div className="text-xs text-muted">{extra}</div>}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>

      {envText && (
        <div className="space-y-2">
          <div className="flex items-center justify-between gap-3">
            <div className="flex items-center gap-1 text-sm font-medium">{t('benchmark.plan.env')} <InfoHint text={t('benchmark.plan.envHelp')} /></div>
            <button type="button" className="inline-flex items-center gap-1 text-xs text-primary hover:underline" onClick={() => onCopy(envText)} data-testid="bench-copy-env">
              <Copy className="h-3 w-3" /> {t('benchmark.plan.copy')}
            </button>
          </div>
          <pre className="rounded-lg border border-border bg-background p-3 text-xs font-mono overflow-x-auto" data-testid="bench-env-values">{envText}</pre>
        </div>
      )}
    </section>
  );
}
