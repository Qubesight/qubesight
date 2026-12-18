// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// System and Cluster > Update > Auto-update (Enterprise auto_update). Shows update channel status (last check, result, pending version,
// download/apply progress, next maintenance window), policy and window settings, advanced connection settings (channel URL, proxy, root
// certificate, pin/skip) and channel history. Single-screen layout: two columns; lists scroll inside their card. Details: docs/UPDATES.md.

import React, { useCallback, useEffect, useMemo, useState } from 'react';
import { Info, Play, RefreshCw, SkipForward } from 'lucide-react';
import { useI18n } from '@/i18n';
import { releaseNotesFor } from '@/lib/releaseNotes';
import { useTimeZone } from '@/lib/timezone';
import { formatInZoneLabeled } from '@/lib/zonedInput';
import Button from '@/components/ui/Button';
import StatusBadge from '@/components/ui/StatusBadge';
import { Card, CardHeader } from '@/components/ui/Card';
import DataTable from '@/components/ui/DataTable';
import Notice from '@/components/ui/Notice';
import InfoHint from '@/components/ui/InfoHint';
import { formatBytes } from './patchTypes';

const BASE = '/api/v1/admin/patches/channel';
const DAYS = ['mon', 'tue', 'wed', 'thu', 'fri', 'sat', 'sun'] as const;
const POLICIES = ['off', 'notify', 'download', 'auto'] as const;
type Policy = (typeof POLICIES)[number];

interface ChannelSettings {
  policy: Policy;
  base_url: string;
  channel: string;
  check_interval_minutes: number;
  window_days: string;
  window_start: string;
  window_minutes: number;
  pinned_version: string;
  skipped_versions: string[];
  proxy_url: string;
  proxy_username: string;
  has_proxy_password: boolean;
  ca_pem: string;
  updated_at?: string;
  updated_by?: string;
}

interface ChannelEvent {
  at: string;
  kind: string;
  version?: string;
  outcome: 'success' | 'failure' | 'info';
  message: string;
  message_en: string;
  actor: string;
}

interface ChannelState {
  sequence?: number;
  expires_at?: string;
  signer_key_id?: string;
  last_check_at?: string;
  last_check_ok: boolean;
  last_error_code?: string;
  last_error?: string;
  last_success_at?: string;
  next_check_at?: string;
  check_requested?: boolean;
  installed?: string;
  newest?: string;
  newest_blocked?: string;
  available?: { version: string; title?: string; notes?: string; released_at: string; size: number; kind: string; sha256: string };
  download: { version?: string; state?: string; received?: number; size?: number; patch_id?: string; error_code?: string; error?: string; retry_at?: string };
  apply: { version?: string; run_id?: string; state?: string; error?: string; started_at?: string; finished_at?: string };
  attempts?: Record<string, number>;
  failures?: Record<string, string>;
}

export interface ChannelStatus {
  enterprise: boolean; // legacy alias of `enabled`
  enabled?: boolean;
  /** An Enterprise licence (or marketplace period) is active; false = Community defaults apply. */
  licensed?: boolean;
  active: boolean;
  settings: ChannelSettings;
  state: ChannelState;
  events: ChannelEvent[];
  timezone: string;
  next_window_at?: string | null;
  max_attempts: number;
  environment: { arch: string; deployment: string; edition: string };
  defaults: { base_url: string; channel: string };
}

async function req<T>(method: string, path: string, body?: unknown): Promise<{ ok: boolean; status: number; data: T | null; code: string; message: string }> {
  try {
    const res = await fetch(path, {
      method,
      credentials: 'include',
      cache: 'no-store',
      headers: body ? { 'Content-Type': 'application/json' } : undefined,
      body: body ? JSON.stringify(body) : undefined,
    });
    let data: unknown = null;
    try {
      data = await res.json();
    } catch {
      /* no body */
    }
    if (res.status === 401 && typeof window !== 'undefined') window.dispatchEvent(new CustomEvent('qubesight:unauthorized'));
    const b = (data ?? {}) as { error?: unknown; message?: unknown };
    return { ok: res.ok, status: res.status, data: data as T, code: typeof b.error === 'string' ? b.error : res.ok ? '' : 'internal', message: typeof b.message === 'string' ? b.message : '' };
  } catch {
    return { ok: false, status: 0, data: null, code: 'network', message: '' };
  }
}

/** Reads the channel status every 5 s (also used by the summary row on the Update tab). */
export function useChannelStatus(enabled = true) {
  const [status, setStatus] = useState<ChannelStatus | null>(null);
  const [code, setCode] = useState('');
  const load = useCallback(async () => {
    const r = await req<ChannelStatus>('GET', BASE);
    if (r.ok && r.data) {
      setStatus(r.data);
      setCode('');
    } else setCode(r.code);
  }, []);
  useEffect(() => {
    if (!enabled) return;
    let stop = false;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const loop = async () => {
      await load();
      if (!stop) timer = setTimeout(loop, 5000);
    };
    void loop();
    return () => {
      stop = true;
      if (timer) clearTimeout(timer);
    };
  }, [enabled, load]);
  return { status, code, reload: load, setStatus };
}

type TFn = (key: string, params?: Record<string, string | number>) => string;

/** One-line channel summary (shown above the Update tab). */
export function ChannelSummaryLine({ status, onOpen, installedVersion }: { status: ChannelStatus | null; onOpen: () => void; installedVersion?: string }) {
  const { t, locale } = useI18n();
  const intlLocale = locale === 'en' ? 'en-US' : 'tr-TR';
  const { formatDateTime } = useTimeZone();
  if (!status) return null;
  const s = status.settings;
  const st = status.state;
  let text: string;
  let tone: 'info' | 'warning' | 'neutral' | 'success' = 'neutral';
  if (status.enabled === false) text = t('patch.channel.summary.community');
  else if (s.policy === 'off') text = t('patch.channel.summary.off');
  else if (st.available) {
    tone = 'info';
    text = s.policy === 'auto' && status.next_window_at
      ? t('patch.channel.summary.availableAuto', { version: st.available.version, time: formatInZoneLabeled(status.next_window_at, status.timezone, intlLocale) })
      : t('patch.channel.summary.available', { version: st.available.version });
  } else if (st.last_check_at && !st.last_check_ok) {
    tone = 'warning';
    text = t('patch.channel.summary.error', { time: formatDateTime(st.last_check_at) });
  } else if (st.last_check_at && channelIsStale(installedVersion, st.installed)) {
    tone = 'warning';
    text = t('patch.channel.status.staleHint', { version: installedVersion || '' });
  } else if (st.last_check_at) {
    tone = 'success';
    text = t('patch.channel.summary.upToDate', { time: formatDateTime(st.last_check_at) });
  } else text = t('patch.channel.summary.never');
  return (
    <div className="flex items-center justify-between gap-3 rounded-lg border border-border bg-surface px-4 py-2.5 text-sm" data-testid="channel-summary" data-tone={tone}>
      <Notice tone={tone === 'warning' ? 'warn' : tone === 'success' ? 'ok' : tone === 'info' ? 'info' : 'neutral'}>{text}</Notice>
      <button type="button" className="whitespace-nowrap text-xs font-medium text-primary hover:underline" onClick={onOpen}>{t('patch.channel.summary.open')}</button>
    </div>
  );
}

function errMsg(t: TFn, code: string | undefined, fallback: string | undefined): string {
  if (!code) return fallback || '';
  const k = `patch.channel.err.${code}`;
  const txt = t(k);
  return txt === k ? fallback || code : fallback ? `${txt} (${fallback})` : txt;
}

/** Whether the version on the channel card is stale: if the "installed" version in the channel status differs from the live installed version (as read by Patch management), the last check predates that install. */
function channelIsStale(live: string | undefined, channelInstalled: string | undefined): boolean {
  return !!live && !!channelInstalled && live !== channelInstalled;
}

export default function AutoUpdatePanel({ onWatchRun, installedVersion }: { onWatchRun?: () => void; installedVersion?: string }) {
  const { t, locale } = useI18n();
  // The maintenance window is defined in the server's time zone (status.timezone): times are shown in that zone too, so label and value share a zone.
  const intlLocale = locale === 'en' ? 'en-US' : 'tr-TR';
  const { formatDateTime } = useTimeZone();
  const { status, code, reload, setStatus } = useChannelStatus(true);
  const [draft, setDraft] = useState<ChannelSettings | null>(null);
  const [password, setPassword] = useState('');
  const [clearPw, setClearPw] = useState(false);
  const [busy, setBusy] = useState('');
  const [notice, setNotice] = useState<{ tone: 'danger' | 'success'; text: string } | null>(null);
  const [advanced, setAdvanced] = useState(false);

  // The draft is refreshed when the server-side setting changes (another admin, first load); it is not overwritten while the user is editing.
  const serverKey = status ? JSON.stringify(status.settings) : '';
  const [draftBase, setDraftBase] = useState('');
  useEffect(() => {
    if (!status) return;
    if (!draft || draftBase === JSON.stringify(draft)) {
      setDraft(status.settings);
      setDraftBase(JSON.stringify(status.settings));
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [serverKey]);
  const dirty = !!draft && (draftBase !== JSON.stringify(draft) || password !== '' || clearPw);

  const save = useCallback(async (next?: ChannelSettings) => {
    const body = next || draft;
    if (!body) return;
    setBusy('save');
    setNotice(null);
    const r = await req<ChannelStatus>('PUT', BASE, { ...body, proxy_password: password || undefined, clear_proxy_password: clearPw || undefined });
    setBusy('');
    if (r.ok && r.data) {
      setStatus(r.data);
      setDraft(r.data.settings);
      setDraftBase(JSON.stringify(r.data.settings));
      setPassword('');
      setClearPw(false);
      setNotice({ tone: 'success', text: t('patch.channel.saved') });
    } else setNotice({ tone: 'danger', text: errMsg(t, r.code, r.message) });
  }, [draft, password, clearPw, setStatus, t]);

  // "Check now": once the request is accepted (202) the check runs in the background. The button stays in a loading state until the last-check time in the channel status changes (the response
  // has really arrived); it is released if no response comes within 90 s.
  const lastCheckAt = status?.state.last_check_at || '';
  const [checkWait, setCheckWait] = useState<{ since: string; until: number } | null>(null);
  useEffect(() => {
    if (!checkWait) return;
    if (lastCheckAt !== checkWait.since) {
      setCheckWait(null);
      return;
    }
    const timer = setInterval(() => {
      if (Date.now() >= checkWait.until) {
        // No answer within the limit: the spinner must not just vanish as if the check had finished; say that the result is still pending.
        setCheckWait(null);
        setNotice({ tone: 'danger', text: t('patch.channel.status.checkNoAnswer') });
      } else void reload();
    }, 1000);
    return () => clearInterval(timer);
  }, [checkWait, lastCheckAt, reload, t]);

  const checkNow = useCallback(async () => {
    setBusy('check');
    setNotice(null);
    const since = lastCheckAt;
    const r = await req('POST', `${BASE}/check`);
    if (r.ok) setCheckWait({ since, until: Date.now() + 90_000 });
    else setNotice({ tone: 'danger', text: errMsg(t, r.code, r.message) });
    setBusy('');
  }, [lastCheckAt, t]);

  const applyNow = useCallback(async (patchId: string) => {
    setBusy('apply');
    setNotice(null);
    const r = await req('POST', `/api/v1/admin/patches/${encodeURIComponent(patchId)}/start`);
    setBusy('');
    if (r.ok) onWatchRun?.();
    else setNotice({ tone: 'danger', text: t(`patch.err.${r.code}`) === `patch.err.${r.code}` ? r.message || r.code : t(`patch.err.${r.code}`) });
  }, [onWatchRun, t]);

  const skip = useCallback(async (version: string) => {
    if (!status) return;
    const next = { ...status.settings, skipped_versions: [...status.settings.skipped_versions.filter((v) => v !== version), version] };
    await save(next);
  }, [status, save]);

  const days = useMemo(() => new Set((draft?.window_days || '').split(',').filter(Boolean)), [draft?.window_days]);

  if (!status || !draft) {
    return (
      <Card testId="channel-loading">
        <div className="p-4">{code ? <Notice tone="danger">{errMsg(t, code, '')}</Notice> : <p className="text-sm text-muted">{t('patch.channel.loading')}</p>}</div>
      </Card>
    );
  }
  const st = status.state;
  const stale = channelIsStale(installedVersion, st.installed);
  const s = status.settings;
  const ee = status.enabled ?? status.enterprise;
  const set = (patch: Partial<ChannelSettings>) => setDraft((d) => (d ? { ...d, ...patch } : d));
  const dl = st.download || {};
  const ap = st.apply || {};
  const av = st.available;
  const dlPct = dl.size ? Math.min(100, Math.floor(((dl.received || 0) / dl.size) * 100)) : 0;
  const staged = !!av && dl.version === av.version && dl.state === 'staged';
  const attemptsLeft = av ? Math.max(0, status.max_attempts - (st.attempts?.[av.version] || 0)) : 0;
  // While this version's apply is in progress, "Apply now" and "will be applied in the window" are not shown.
  const applying = !!av && ap.version === av.version && (ap.state === 'running' || ap.state === 'starting');
  const inputCls = 'w-full rounded-lg border border-border bg-background px-2.5 py-1.5 text-sm text-foreground disabled:opacity-60';
  const eventGroups = status.events.reduce<{ at: string; outcome?: string; message: string; n: number }[]>((acc, e) => {
    const message = locale === 'en' && e.message_en ? e.message_en : e.message;
    const last = acc[acc.length - 1];
    if (last && last.message === message && last.outcome === e.outcome) last.n++;
    else acc.push({ at: e.at, outcome: e.outcome, message, n: 1 });
    return acc;
  }, []);

  return (
    <div className="grid grid-cols-1 2xl:grid-cols-[minmax(0,1fr)_minmax(0,1fr)] gap-4 items-start" data-testid="channel-panel" data-policy={s.policy}>
      {ee && status.licensed === false && s.policy === 'notify' && !s.updated_by && (
        <div className="flex items-start gap-3 rounded-lg border border-border bg-surface p-4 text-sm 2xl:col-span-2" data-testid="channel-community-default" data-keep-visible>
          <Info className="h-5 w-5 shrink-0 text-muted" />
          <div>
            <div className="font-medium">{t('patch.channel.ee.title')}</div>
            <div className="text-muted">{t('patch.channel.ee.body')}</div>
          </div>
        </div>
      )}
      {notice && (
        <div role="alert" className="rounded-lg border border-border bg-surface px-4 py-2.5 2xl:col-span-2" data-testid="channel-notice">
          <Notice tone={notice.tone === 'danger' ? 'danger' : 'ok'}>{notice.text}</Notice>
        </div>
      )}

      {/* Left: state and history. */}
      <div className="min-w-0 space-y-4">
        <Card testId="channel-status">
          <CardHeader
            title={t('patch.channel.status.title')}
            actions={
            <Button size="sm" variant="outline" leftIcon={<RefreshCw className="h-3.5 w-3.5" />} loading={busy === 'check' || !!checkWait || !!st.check_requested}
              disabled={!ee || !status.active || s.policy === 'off' || !!busy || !!checkWait} onClick={() => void checkNow()} data-testid="channel-check-now">
              {t('patch.channel.status.checkNow')}
            </Button>
            }
          />
          <div className="space-y-3 p-4">
          <dl className="grid grid-cols-[auto_1fr] gap-x-4 gap-y-1.5 text-sm">
            <dt className="text-muted">{t('patch.channel.status.installed')}</dt>
            <dd className="font-mono" data-testid="channel-installed">{installedVersion || st.installed || '—'}</dd>
            <dt className="text-muted">{t('patch.channel.status.lastCheck')}</dt>
            <dd data-testid="channel-last-check" data-ok={st.last_check_ok ? '1' : '0'}>
              {st.last_check_at ? (
                <span className="inline-flex items-center gap-1.5">
                  <StatusBadge tone={st.last_check_ok ? 'ok' : 'danger'} label={st.last_check_ok ? t('patch.channel.status.checkOk') : t('patch.channel.status.checkFailed')} />
                  {formatDateTime(st.last_check_at)}
                  {stale && <StatusBadge tone="warn" label={t('patch.channel.status.checkedBefore')} testId="channel-check-stale" />}
                </span>
              ) : t('patch.channel.status.never')}
            </dd>
            {!st.last_check_ok && st.last_error && (
              <>
                <dt className="text-muted">{t('patch.channel.status.error')}</dt>
                <dd className="break-words text-xs" data-testid="channel-error" data-code={st.last_error_code}><Notice tone="danger" size="xs">{errMsg(t, st.last_error_code, st.last_error)}</Notice></dd>
              </>
            )}
            <dt className="text-muted">{t('patch.channel.status.nextCheck')}</dt>
            <dd>{s.policy !== 'off' && st.next_check_at ? formatDateTime(st.next_check_at) : '—'}</dd>
            {s.policy === 'auto' && (
              <>
                <dt className="text-muted">{t('patch.channel.status.nextWindow')}</dt>
                <dd data-testid="channel-next-window">{status.next_window_at ? formatInZoneLabeled(status.next_window_at, status.timezone, intlLocale) : '—'}</dd>
              </>
            )}
            {st.expires_at && (
              <>
                <dt className="text-muted">{t('patch.channel.status.manifest')}</dt>
                <dd className="text-xs text-muted">{t('patch.channel.status.manifestInfo', { seq: st.sequence || 0, key: st.signer_key_id || '—', time: formatDateTime(st.expires_at) })}</dd>
              </>
            )}
          </dl>

          {av ? (
            <div className="rounded-lg border border-border bg-surface p-3 space-y-2" data-testid="channel-available" data-version={av.version}>
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="font-medium">{t('patch.channel.avail.title', { version: av.version })}</div>
                <span className="flex gap-2 text-xs text-muted"><StatusBadge tone="neutral" dot={false} label={t(`patch.channel.kind.${av.kind}`)} /><span>{formatBytes(av.size)}</span></span>
              </div>
              {av.title && <div className="text-sm">{av.title}</div>}
              {av.notes && <div className="text-xs text-muted whitespace-pre-wrap max-h-20 overflow-y-auto" data-testid="channel-notes">{releaseNotesFor(av.notes, locale)}</div>}
              {dl.version === av.version && dl.state === 'downloading' && (
                <div className="space-y-1" data-testid="channel-downloading">
                  <div className="text-xs">{t('patch.channel.avail.downloading', { pct: dlPct, received: formatBytes(dl.received || 0), size: formatBytes(dl.size || 0) })}</div>
                  <div className="h-1.5 rounded-full bg-surface-2 overflow-hidden"><div className="h-full bg-primary transition-all" style={{ width: `${dlPct}%` }} /></div>
                </div>
              )}
              {dl.version === av.version && dl.state === 'failed' && (
                <div data-testid="channel-download-failed" data-code={dl.error_code}><Notice tone="danger" size="xs">{errMsg(t, dl.error_code, dl.error)}</Notice></div>
              )}
              {staged && <Notice tone="ok" size="xs" testId="channel-staged">{t('patch.channel.avail.staged')}</Notice>}
              {s.policy === 'auto' && staged && !applying && attemptsLeft > 0 && <div className="text-xs text-muted">{t('patch.channel.avail.willApply', { time: status.next_window_at ? formatInZoneLabeled(status.next_window_at, status.timezone, intlLocale) : '—' })}</div>}
              {st.failures?.[av.version] && (
                <Notice tone="warn" size="xs">{t(attemptsLeft > 0 ? 'patch.channel.avail.failedRetry' : 'patch.channel.avail.failedStop', { error: st.failures[av.version] })}</Notice>
              )}
              <div className="flex flex-wrap gap-2 pt-1">
                {staged && !applying && dl.patch_id && (
                  <Button size="sm" variant="primary" leftIcon={<Play className="h-3.5 w-3.5" />} loading={busy === 'apply'} disabled={!!busy} onClick={() => void applyNow(dl.patch_id!)} data-testid="channel-apply-now">
                    {t('patch.channel.avail.applyNow')}
                  </Button>
                )}
                {!staged && ee && s.policy === 'notify' && (
                  <span className="text-xs text-muted">{t('patch.channel.avail.notifyOnly')}</span>
                )}
                <Button size="sm" variant="outline" leftIcon={<SkipForward className="h-3.5 w-3.5" />} disabled={!ee || !!busy} onClick={() => void skip(av.version)} data-testid="channel-skip">
                  {t('patch.channel.avail.skip')}
                </Button>
              </div>
            </div>
          ) : stale ? (
            <Notice tone="warn" testId="channel-stale">{t('patch.channel.status.staleHint', { version: installedVersion || '' })}</Notice>
          ) : st.last_check_ok && st.last_check_at ? (
            <Notice tone="ok" testId="channel-up-to-date">
              {st.newest && st.newest_blocked ? t(`patch.channel.blocked.${st.newest_blocked}`, { version: st.newest }) : t('patch.channel.status.upToDate')}
            </Notice>
          ) : null}

          {ap.version && ap.state && (
            <div className="text-xs flex items-center gap-2" data-testid="channel-apply-state" data-state={ap.state}>
              <span className="text-muted">{t('patch.channel.status.lastAuto')}</span>
              <span className="font-mono">{ap.version}</span>
              <StatusBadge tone={ap.state === 'succeeded' ? 'success' : ap.state === 'running' || ap.state === 'starting' ? 'info' : 'danger'} status={t(`patch.channel.apply.${ap.state}`)} pulse={ap.state === 'running'} />
              {(ap.state === 'running' || ap.state === 'starting') && onWatchRun && <button type="button" className="text-primary hover:underline" onClick={onWatchRun}>{t('patch.channel.status.watch')}</button>}
            </div>
          )}
          </div>
        </Card>

        <Card testId="channel-events">
          <CardHeader title={t('patch.channel.events.title')} />
          {/* The channel repeats the same event (e.g. a failing check every few hours): identical consecutive messages are grouped. */}
          <DataTable
            dense
            rows={eventGroups}
            rowKey={(g) => `${g.at}-${g.message}`}
            emptyTitle={t('patch.channel.events.empty')}
            pageSize={8}
            columns={[
              { key: 'at', header: t('patch.channel.events.colTime'), className: 'whitespace-nowrap text-muted', render: (g) => formatDateTime(g.at) },
              {
                key: 'outcome',
                header: t('patch.channel.events.colOutcome'),
                className: 'whitespace-nowrap',
                render: (g) => <StatusBadge tone={g.outcome === 'failure' ? 'danger' : g.outcome === 'success' ? 'ok' : 'info'} label={t(`patch.channel.events.outcome.${g.outcome === 'failure' || g.outcome === 'success' ? g.outcome : 'info'}`)} />,
              },
              {
                key: 'message',
                header: t('patch.channel.events.colMessage'),
                render: (g) => (
                  <span className="inline-flex flex-wrap items-center gap-1.5">
                    <span className="break-words">{g.message}</span>
                    {g.n > 1 && <StatusBadge tone="neutral" dot={false} label={`×${g.n}`} title={t('patch.channel.events.repeat', { n: g.n })} />}
                  </span>
                ),
              },
            ]}
          />
        </Card>
      </div>

      {/* Right: settings. */}
      <Card testId="channel-settings" className="min-w-0">
        <CardHeader title={t('patch.channel.settings.title')} />
        <fieldset disabled={!ee || busy === 'save'} className="space-y-4 p-4">
          <div className="space-y-1.5">
            <div className="text-sm font-medium">{t('patch.channel.settings.policy')}</div>
            <div className="grid grid-cols-2 xl:grid-cols-4 gap-2" role="radiogroup">
              {POLICIES.map((p) => (
                <label key={p} className={`rounded-lg border px-3 py-2 text-xs cursor-pointer ${draft.policy === p ? 'border-primary bg-surface-2' : 'border-border hover:bg-surface-2'}`}>
                  <input type="radio" name="channel-policy" value={p} checked={draft.policy === p} onChange={() => set({ policy: p })} className="sr-only" data-testid={`channel-policy-${p}`} />
                  <div className="font-medium text-sm">{t(`patch.channel.policy.${p}`)}</div>
                  <div className="text-muted">{t(`patch.channel.policyHelp.${p}`)}</div>
                </label>
              ))}
            </div>
          </div>
          <div className="space-y-1.5">
            <div className="flex items-center gap-1 text-sm font-medium">{t('patch.channel.settings.window')} <InfoHint text={t('patch.channel.settings.windowHelp', { tz: status.timezone })} /></div>
            <div className="flex flex-wrap gap-1.5">
              {DAYS.map((d) => (
                <button key={d} type="button" disabled={!ee} onClick={() => {
                  const next = new Set(days);
                  if (next.has(d)) next.delete(d);
                  else next.add(d);
                  set({ window_days: DAYS.filter((x) => next.has(x)).join(',') });
                }} className={`rounded-md border px-2.5 py-1 text-sm ${days.has(d) ? 'border-primary bg-surface-2 text-primary' : 'border-border text-muted'}`} data-testid={`channel-day-${d}`}>
                  {t(`patch.channel.day.${d}`)}
                </button>
              ))}
            </div>
            <div className="grid grid-cols-3 gap-2">
              <label className="text-xs text-muted space-y-1">{t('patch.channel.settings.start')}
                <input type="time" value={draft.window_start} onChange={(e) => set({ window_start: e.target.value })} className={inputCls} data-testid="channel-window-start" />
              </label>
              <label className="text-xs text-muted space-y-1">{t('patch.channel.settings.duration')}
                <input type="number" min={30} max={720} step={30} value={draft.window_minutes} onChange={(e) => set({ window_minutes: Number(e.target.value) })} className={inputCls} />
              </label>
              <label className="text-xs text-muted space-y-1">{t('patch.channel.settings.interval')}
                <select value={draft.check_interval_minutes} onChange={(e) => set({ check_interval_minutes: Number(e.target.value) })} className={inputCls}>
                  {[60, 180, 360, 720, 1440].map((m) => <option key={m} value={m}>{t('patch.channel.settings.hours', { n: m / 60 })}</option>)}
                  {![60, 180, 360, 720, 1440].includes(draft.check_interval_minutes) && <option value={draft.check_interval_minutes}>{t('patch.channel.settings.minutes', { n: draft.check_interval_minutes })}</option>}
                </select>
              </label>
            </div>
          </div>

          <button type="button" className="text-xs font-medium text-primary hover:underline" onClick={() => setAdvanced((v) => !v)} data-testid="channel-advanced-toggle">
            {advanced ? t('patch.channel.settings.hideAdvanced') : t('patch.channel.settings.showAdvanced')}
          </button>
          {advanced && (
            <div className="grid grid-cols-1 md:grid-cols-2 gap-3" data-testid="channel-advanced">
              <label className="text-xs text-muted space-y-1 md:col-span-2">{t('patch.channel.settings.baseUrl')}
                <input value={draft.base_url} onChange={(e) => set({ base_url: e.target.value })} className={`${inputCls} font-mono`} spellCheck={false} data-testid="channel-base-url" />
                <span className="block">{t('patch.channel.settings.baseUrlHelp', { url: status.defaults.base_url })}</span>
              </label>
              <label className="text-xs text-muted space-y-1">{t('patch.channel.settings.channel')}
                <input value={draft.channel} onChange={(e) => set({ channel: e.target.value })} className={`${inputCls} font-mono`} />
              </label>
              <label className="text-xs text-muted space-y-1">{t('patch.channel.settings.pinned')}
                <input value={draft.pinned_version} onChange={(e) => set({ pinned_version: e.target.value })} placeholder="2.1.0" className={`${inputCls} font-mono`} />
              </label>
              <label className="text-xs text-muted space-y-1 md:col-span-2">{t('patch.channel.settings.skipped')}
                <input value={draft.skipped_versions.join(', ')} onChange={(e) => set({ skipped_versions: e.target.value.split(',').map((x) => x.trim()).filter(Boolean) })} className={`${inputCls} font-mono`} />
              </label>
              <label className="text-xs text-muted space-y-1 md:col-span-2">{t('patch.channel.settings.proxy')}
                <input value={draft.proxy_url} onChange={(e) => set({ proxy_url: e.target.value })} placeholder="http://proxy.example.com:3128" className={`${inputCls} font-mono`} />
              </label>
              <label className="text-xs text-muted space-y-1">{t('patch.channel.settings.proxyUser')}
                <input value={draft.proxy_username} onChange={(e) => set({ proxy_username: e.target.value })} autoComplete="off" className={inputCls} />
              </label>
              <label className="text-xs text-muted space-y-1">{t('patch.channel.settings.proxyPassword')}
                <input type="password" value={password} onChange={(e) => setPassword(e.target.value)} autoComplete="new-password"
                  placeholder={s.has_proxy_password ? t('patch.channel.settings.passwordKept') : ''} className={inputCls} />
                {s.has_proxy_password && (
                  <span className="flex items-center gap-1.5"><input type="checkbox" checked={clearPw} onChange={(e) => setClearPw(e.target.checked)} /> {t('patch.channel.settings.clearPassword')}</span>
                )}
              </label>
              <label className="text-xs text-muted space-y-1 md:col-span-2">{t('patch.channel.settings.ca')}
                <textarea value={draft.ca_pem} onChange={(e) => set({ ca_pem: e.target.value })} rows={3} placeholder={t('patch.channel.settings.caPlaceholder')} className={`${inputCls} font-mono text-xs`} spellCheck={false} />
                <span className="block">{t('patch.channel.settings.caHelp')}</span>
              </label>
              <p className="md:col-span-2 text-xs text-muted">{t('patch.channel.settings.env', { arch: status.environment.arch, deployment: status.environment.deployment, edition: status.environment.edition })}</p>
            </div>
          )}
          <div className="flex items-center justify-between gap-2 pt-1">
            <span className="text-xs text-muted">{s.updated_by ? t('patch.channel.settings.updated', { user: s.updated_by, time: s.updated_at ? formatDateTime(s.updated_at) : '' }) : ''}</span>
            <div className="flex gap-2">
              {dirty && <Button size="sm" variant="outline" onClick={() => { setDraft(status.settings); setDraftBase(JSON.stringify(status.settings)); setPassword(''); setClearPw(false); }}>{t('patch.channel.settings.reset')}</Button>}
              <Button size="sm" variant="primary" disabled={!ee || !dirty} loading={busy === 'save'} onClick={() => void save()} data-testid="channel-save">{t('patch.channel.settings.save')}</Button>
            </div>
          </div>
        </fieldset>
      </Card>
    </div>
  );
}
