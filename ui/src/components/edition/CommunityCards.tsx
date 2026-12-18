// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Licence screen cards for installs without an Enterprise licence (2.0.140):
//  - EnterpriseGainCard: "With Enterprise you also get" (grouped from the edition matrix) and the licence request link;
//  - SourceBuildCard: source build -> "Switch to the official build" (confirm, progress, offline upload);
//  - EndWarningsCard: Enterprise ingest sources that pause when the licence / timed period ends (retention and loss moment).
// All data comes from the server (/system/build, /license/end-warnings, /admin/patches/channel); texts are in edition.{en,tr}.ts.

import React, { useCallback, useEffect, useRef, useState } from 'react';
import { ExternalLink, PackageCheck, TimerReset } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useAuth } from '@/lib/auth';
import { fmtDateTime } from '@/lib/format';
import { Btn } from '@/components/assurance/shared';
import { Card, CardHeader } from '@/components/ui/Card';
import Notice from '@/components/ui/Notice';
import StatusBadge from '@/components/ui/StatusBadge';
import InfoHint from '@/components/ui/InfoHint';
import { useConfirm } from '@/components/ui/ConfirmModal';
import { usePatchUpload, isUploading, uploadPct } from '@/lib/patchUpload';
import { EDITION_MATRIX } from './matrix';

export const LICENCE_REQUEST_URL = {
  en: 'https://qubesight.io/contact/?topic=enterprise-licence',
  tr: 'https://qubesight.io/tr/iletisim/?topic=enterprise-licence',
} as const;

export interface BuildInfo {
  type: 'official' | 'source';
  version?: string;
  official: boolean;
  switch?: { available: boolean; reason?: string };
}

/** GET /api/v1/system/build (any signed-in user). null until loaded or when an older server has no such endpoint (treated as official). */
export function useBuildInfo(): BuildInfo | null {
  const [info, setInfo] = useState<BuildInfo | null>(null);
  useEffect(() => {
    let live = true;
    fetch('/api/v1/system/build', { cache: 'no-store', credentials: 'include' })
      .then((r) => (r.ok ? r.json() : null))
      .then((b) => { if (live && b && (b.type === 'official' || b.type === 'source')) setInfo(b as BuildInfo); })
      .catch(() => undefined);
    return () => { live = false; };
  }, []);
  return info;
}

/** Small "Official build" / "Source build" badge next to a version. */
export function BuildBadge({ info }: { info: BuildInfo | null }) {
  const { t } = useI18n();
  if (!info) return null;
  return <StatusBadge tone={info.official ? 'ok' : 'info'} label={t(info.official ? 'edition.build.official' : 'edition.build.source')} testId="build-type-badge" />;
}

// ---- "With Enterprise you also get" ----

export function EnterpriseGainCard({ showRequest, onCompare }: { showRequest: boolean; onCompare?: () => void }) {
  const { t, locale } = useI18n();
  const groups = EDITION_MATRIX
    .map((g) => ({ key: g.key, rows: g.rows.filter((r) => r.ce === false && r.ee === true) }))
    .filter((g) => g.rows.length > 0);
  const url = locale === 'tr' ? LICENCE_REQUEST_URL.tr : LICENCE_REQUEST_URL.en;
  return (
    <Card testId="edition-gain" data-testid="edition-gain">
      <CardHeader
        title={t('edition.gain.title')}
        info={t('edition.gain.hint')}
        actions={
          <span className="flex items-center gap-2">
            {onCompare && <Btn size="sm" onClick={onCompare} testId="edition-gain-compare">{t('edition.gain.compare')}</Btn>}
            {showRequest && (
              <a href={url} target="_blank" rel="noopener noreferrer" data-testid="licence-request-link"
                className="inline-flex items-center gap-1.5 rounded-lg bg-primary px-3 py-1.5 text-sm font-medium text-primary-foreground hover:opacity-90">
                {t('edition.gain.request')}
                <ExternalLink className="h-3.5 w-3.5" aria-hidden="true" />
              </a>
            )}
            {showRequest && <InfoHint text={t('edition.gain.requestNote')} testId="licence-request-note" />}
          </span>
        }
      />
      <div className="grid grid-cols-1 gap-x-6 gap-y-3 p-4 md:grid-cols-2 xl:grid-cols-4">
        {groups.map((g) => (
          <div key={g.key} className="min-w-0" data-testid={`gain-group-${g.key}`}>
            <h4 className="text-xs font-medium text-muted">{t(`edition.g.${g.key}`)}</h4>
            <ul className="mt-1 space-y-1">
              {g.rows.map((r) => (
                <li key={r.key} className="flex items-start gap-1.5 text-sm text-foreground" data-testid={`gain-row-${r.key}`}>
                  <span className="min-w-0 break-words">{t(`edition.gainShort.${r.key}`)}</span>
                  <InfoHint text={t(`edition.f.${r.key}`)} side="auto" />
                </li>
              ))}
            </ul>
          </div>
        ))}
      </div>
    </Card>
  );
}

// ---- source build -> official build ----

interface SwitchState { requested_at?: string; state?: string; version?: string; error_code?: string; error?: string; error_en?: string }

const SWITCH_ACTIVE = new Set(['checking', 'downloading', 'staged', 'applying']);

async function postJson(path: string, body: unknown): Promise<{ ok: boolean; status: number; data: Record<string, unknown> }> {
  try {
    const res = await fetch(path, { method: 'POST', credentials: 'include', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) });
    let data: Record<string, unknown> = {};
    try { data = await res.json(); } catch { /* no body */ }
    return { ok: res.ok, status: res.status, data };
  } catch {
    return { ok: false, status: 0, data: {} };
  }
}

export function SourceBuildCard({ info }: { info: BuildInfo | null }) {
  const { t, locale } = useI18n();
  const { user } = useAuth();
  const [ask, confirmEl] = useConfirm();
  const [sw, setSw] = useState<SwitchState | null>(null);
  const [err, setErr] = useState('');
  const [busy, setBusy] = useState(false);
  const fileRef = useRef<HTMLInputElement | null>(null);
  const uploads = usePatchUpload();
  const isAdmin = user?.role === 'admin';
  const source = !!info && !info.official;

  const load = useCallback(async () => {
    try {
      const r = await fetch('/api/v1/admin/patches/channel', { cache: 'no-store', credentials: 'include' });
      if (r.ok) setSw(((await r.json())?.state?.switch as SwitchState) || null);
    } catch { /* keep the last state */ }
  }, []);
  useEffect(() => {
    if (!source || !isAdmin) return;
    void load();
    const iv = setInterval(() => void load(), 4000);
    return () => clearInterval(iv);
  }, [source, isAdmin, load]);

  if (!source) return null;
  const active = !!sw?.state && SWITCH_ACTIVE.has(sw.state);
  const available = info?.switch?.available !== false;

  const start = async () => {
    const ok = await ask({ title: t('edition.build.confirmTitle'), body: t('edition.build.confirmBody'), confirmLabel: t('edition.build.confirmOk'), tone: 'primary', startOnCancel: true, testIds: { dialog: 'switch-confirm', ok: 'switch-confirm-ok', cancel: 'switch-confirm-cancel' } });
    if (!ok) return;
    setBusy(true); setErr('');
    const r = await postJson('/api/v1/admin/patches/channel/official', { confirm: true });
    setBusy(false);
    if (!r.ok) {
      const code = typeof r.data.error === 'string' ? r.data.error : '';
      const msg = (locale === 'en' ? (r.data.message_en as string) : '') || (r.data.message as string) || '';
      setErr(msg || (code ? t(`edition.build.err.${code}`) : t('edition.build.err.generic')));
      return;
    }
    void load();
  };

  const pickFile = async (f: File | null) => {
    if (!f) return;
    uploads.start(f, '', { sourceSwitch: true }); // the update service verifies the signature and every file digest itself
  };
  const job = uploads.job;
  const stateLabel = sw?.state ? t(`edition.build.state.${sw.state}`, { version: sw.version || '' }) : '';
  const swErr = sw?.state === 'failed' ? ((locale === 'en' ? sw.error_en : '') || sw.error || t('edition.build.err.generic')) : '';

  return (
    <Card testId="source-build-card" data-testid="source-build-card">
      <CardHeader title={t('edition.build.cardTitle')} actions={<BuildBadge info={info} />} />
      <div className="space-y-3 p-4">
        <p className="text-sm text-foreground" data-testid="source-build-text">{t('edition.build.body')}</p>
        {isAdmin && (
          <div className="flex flex-wrap items-center gap-3">
            <Btn variant="primary" onClick={() => void start()} loading={busy} disabled={active || busy || !available} testId="switch-official">
              <PackageCheck className="h-4 w-4" aria-hidden="true" />
              {t('edition.build.button')}
            </Btn>
            <InfoHint text={t('edition.build.buttonHint')} />
            {!available && info?.switch?.reason && <span className="text-xs text-muted">{info.switch.reason}</span>}
          </div>
        )}
        {(active || sw?.state === 'done') && sw?.state && (
          <Notice tone={sw.state === 'done' ? 'ok' : 'info'} role="status" size="xs" testId="switch-progress">{stateLabel}</Notice>
        )}
        {swErr && <Notice tone="danger" role="alert" size="xs" testId="switch-error">{swErr}</Notice>}
        {err && <Notice tone="danger" role="alert" size="xs" testId="switch-start-error">{err}</Notice>}
        {isAdmin && (
          <div className="border-t border-border pt-3 text-sm" data-testid="switch-offline">
            <div className="flex items-center gap-1.5">
              <span className="font-medium">{t('edition.build.offlineTitle')}</span>
              <InfoHint text={`${t('edition.build.offlineHint')} ${t('edition.build.licenceNote')}`} />
            </div>
            <div className="mt-2 flex flex-wrap items-center gap-3">
              <input ref={fileRef} type="file" accept=".qspatch" className="hidden" data-testid="switch-offline-file" onChange={(e) => { void pickFile(e.target.files?.[0] || null); e.target.value = ''; }} />
              <Btn onClick={() => fileRef.current?.click()} disabled={isUploading(job) || active} testId="switch-offline-pick">{t('edition.build.offlinePick')}</Btn>
              {job && isUploading(job) && <span className="text-xs tabular-nums text-muted" data-testid="switch-offline-pct">{uploadPct(job)}%</span>}
              {job && job.phase === 'done' && <Notice tone="ok" role="status" size="xs" testId="switch-offline-done">{t('edition.build.offlineDone')}</Notice>}
              {job && job.phase === 'failed' && <Notice tone="danger" role="alert" size="xs">{t('edition.build.err.generic')}</Notice>}
            </div>
          </div>
        )}
      </div>
      {confirmEl}
    </Card>
  );
}

// ---- licence end: sources that pause ----

export interface EndSource {
  kind: 'kinesis' | 'cloudwatch' | 'eventhub';
  label: string;
  retention_hours?: number | null;
  retention_source?: 'read' | 'assumed';
  missing_permission?: string;
  paused_since?: string | null;
  loss_starts_at?: string | null;
}
export interface EndWarnings {
  ends_at?: string | null;
  kind: 'licence' | 'period' | 'none';
  phase: 'none' | 'before_7d' | 'before_1d' | 'paused';
  sources: EndSource[];
  alert_active?: boolean;
}

export function useEndWarnings(): EndWarnings | null {
  const [w, setW] = useState<EndWarnings | null>(null);
  useEffect(() => {
    let live = true;
    const load = () => fetch('/api/v1/license/end-warnings', { cache: 'no-store', credentials: 'include' })
      .then((r) => (r.ok ? r.json() : null))
      .then((b) => { if (live && b && typeof b.phase === 'string') setW(b as EndWarnings); })
      .catch(() => undefined);
    void load();
    const iv = setInterval(load, 60000);
    return () => { live = false; clearInterval(iv); };
  }, []);
  return w;
}

function retentionText(t: (k: string, p?: Record<string, string | number>) => string, h?: number | null): string {
  if (h == null) return t('edition.endw.noExpiry');
  if (h >= 48 && h % 24 === 0) return t('edition.endw.days', { n: h / 24 });
  return t('edition.endw.hours', { n: h });
}

export function EndWarningsCard({ data, compact = false }: { data?: EndWarnings | null; compact?: boolean }) {
  const { t } = useI18n();
  const own = useEndWarnings();
  const w = data === undefined ? own : data;
  if (!w || w.phase === 'none' || !w.sources?.length) return null;
  const paused = w.phase === 'paused';
  const head = paused
    ? t('edition.endw.pausedBody')
    : t(w.kind === 'period' ? 'edition.endw.beforePeriod' : 'edition.endw.beforeLicence', { d: w.ends_at ? fmtDateTime(w.ends_at) : '—' });
  const body = (
    <div className="space-y-2" data-testid="end-warnings-body">
      <Notice tone={paused || w.phase === 'before_1d' ? 'danger' : 'warn'} role="alert" size="sm">{head}</Notice>
      <ul className="space-y-1.5" data-testid="end-warnings-sources">
        {w.sources.map((s) => (
          <li key={`${s.kind}:${s.label}`} className="text-sm" data-testid={`end-source-${s.kind}`}>
            <span className="font-medium">{t(`edition.endw.kind.${s.kind}`)}</span> <span className="break-words text-foreground">{s.label}</span>
            <span className="text-muted"> — {s.retention_hours == null ? t('edition.endw.keepsNone') : t('edition.endw.keeps', { r: retentionText(t, s.retention_hours) })}</span>
            {s.retention_source === 'assumed' && (
              <span className="ml-1 inline-flex items-center gap-0.5">
                <StatusBadge tone="neutral" label={t('edition.endw.assumed')} />
                {s.missing_permission && <InfoHint text={t('edition.endw.missingPermission', { p: s.missing_permission })} />}
              </span>
            )}
            {s.loss_starts_at && <div className="text-xs text-muted" data-testid="end-loss-at">{t('edition.endw.lossFrom', { d: fmtDateTime(s.loss_starts_at) })}</div>}
          </li>
        ))}
      </ul>
    </div>
  );
  if (compact) return <div className="rounded-lg border border-border bg-surface p-3" data-testid="end-warnings">{body}</div>;
  return (
    <Card testId="end-warnings" data-testid="end-warnings">
      <CardHeader title={<span className="inline-flex items-center gap-1.5"><TimerReset className="h-4 w-4" aria-hidden="true" />{t('edition.endw.title')}</span>} info={t('edition.endw.hint')} />
      <div className="p-4">{body}</div>
    </Card>
  );
}
