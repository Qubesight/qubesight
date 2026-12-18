// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Data and Backup -> Retention -> Hot / cold storage. The last N days stay in ClickHouse (hot); every 10-minute log block is also written as
// Parquet to a MinIO bucket locked with S3 Object Lock (COMPLIANCE) (cold). This card reads/saves the setting (admin only), tests the
// connection and the lock before saving, and with an Enterprise licence installs a locked store (vault) on a separate server; the install
// steps are polled every 2 seconds.

import React, { useCallback, useEffect, useRef, useState } from 'react';
import Link from 'next/link';
import { ChevronRight, PlugZap, Save, Server } from 'lucide-react';
import { SkeletonPanelFrame, SkeletonRows } from '@/components/ui/Skeleton';
import Button from '@/components/ui/Button';
import { Card } from '@/components/ui/Card';
import InfoHint from '@/components/ui/InfoHint';
import MetaList from '@/components/ui/MetaList';
import Notice from '@/components/ui/Notice';
import StatusBadge, { type BadgeTone } from '@/components/ui/StatusBadge';
import Switch from '@/components/ui/Switch';
import { useI18n } from '@/i18n';
import { useAuth } from '@/lib/auth';
import { useTimeZone } from '@/lib/timezone';
import { Field, apiCall } from '@/components/assurance/shared';
import {
  COLD_BASE,
  VAULT_STEPS,
  isZeroTime,
  type ColdTierConfigInput,
  type ColdTierConfigView,
  type ColdTierTestResult,
  type ColdVaultDeployInput,
  type ColdVaultJob,
  type ColdVaultStep,
} from '@/components/assurance/archive/types';

const INPUT = 'rounded-md border border-border bg-surface-2 px-2 py-1 font-mono text-xs disabled:opacity-50';
const MODES = ['off', 'local', 'external'] as const;

const toInput = (v: ColdTierConfigView): ColdTierConfigInput => ({
  mode: v.mode || 'off',
  hot_days: v.hot_days,
  hot_mode: v.hot_mode || 'days',
  hot_disk_percent: v.hot_disk_percent || 85,
  cold_years: v.cold_years,
  endpoint: v.endpoint || '',
  secure: !!v.secure,
  bucket: v.bucket || '',
  access_key: v.access_key || '',
  secret_key: '',
  live_finalize_hours: v.live_finalize_hours,
});

const intOrNaN = (s: string) => (s === '' ? NaN : Math.floor(Number(s)));
const validInt = (n: number, min = 1) => Number.isFinite(n) && n >= min;

/** A number input with its unit; the field label and help come from the surrounding Field. */
function NumberUnit({ value, onChange, unit, min = 1, max, testId }: { value: number | undefined; onChange: (n: number) => void; unit: string; min?: number; max?: number; testId?: string }) {
  return (
    <span className="flex items-center gap-2">
      <input type="number" min={min} max={max} className={`${INPUT} w-24`} value={Number.isFinite(value) ? value : ''} onChange={(e) => onChange(intOrNaN(e.target.value))} data-testid={testId} />
      <span className="text-xs text-muted">{unit}</span>
    </span>
  );
}

export default function ColdTierCard({ onConfig }: { onConfig?: (cfg: ColdTierConfigView | null) => void }) {
  const { t } = useI18n();
  const { user } = useAuth();
  const { formatDateTime } = useTimeZone();
  const isAdmin = user?.role === 'admin';
  const [view, setView] = useState<ColdTierConfigView | null>(null);
  const [form, setForm] = useState<ColdTierConfigInput | null>(null);
  const [loadError, setLoadError] = useState('');
  const [loading, setLoading] = useState(true);
  const [saving, setSaving] = useState(false);
  const [confirm, setConfirm] = useState(false);
  const [notice, setNotice] = useState<{ tone: 'success' | 'danger'; text: string } | null>(null);
  const [testing, setTesting] = useState(false);
  const [test, setTest] = useState<ColdTierTestResult | null>(null);
  const [testError, setTestError] = useState('');
  const onConfigRef = useRef(onConfig);
  onConfigRef.current = onConfig;

  const load = useCallback(async () => {
    setLoading(true);
    const r = await apiCall<ColdTierConfigView>('GET', `${COLD_BASE}/config`);
    setLoading(false);
    if (!r.ok || !r.data) {
      setLoadError(r.error || t('lifecycle.cold.loadError'));
      onConfigRef.current?.(null);
      return;
    }
    setLoadError('');
    setView(r.data);
    setForm(toInput(r.data));
    setConfirm(false);
    onConfigRef.current?.(r.data);
  }, [t]);

  useEffect(() => {
    void load();
  }, [load]);

  const edit = (patch: Partial<ColdTierConfigInput>) => {
    setForm((f) => (f ? { ...f, ...patch } : f));
    setConfirm(false);
    setTest(null);
    setTestError('');
  };

  if (loading && !view) {
    return (
      <div role="status" aria-busy="true" data-testid="coldtier-config-loading">
        <span className="sr-only">{t('lifecycle.loading')}</span>
        <SkeletonPanelFrame><SkeletonRows rows={4} cols={3} /></SkeletonPanelFrame>
      </div>
    );
  }
  if (loadError || !view || !form) {
    return (
      <Notice variant="strip" tone="danger" role="alert" testId="coldtier-config-error">
        <Notice tone="danger">{t('lifecycle.cold.loadError')} {loadError && <span className="text-xs">({loadError})</span>}</Notice>
      </Notice>
    );
  }

  const on = form.mode !== 'off';
  const before = toInput(view);
  const changed = JSON.stringify(form) !== JSON.stringify(before);
  const invalid =
    on &&
    (!validInt(form.hot_days) ||
      (form.hot_mode === 'disk' && !(validInt(form.hot_disk_percent ?? NaN, 50) && (form.hot_disk_percent ?? 0) <= 95)) ||
      !validInt(form.cold_years) ||
      !validInt(form.live_finalize_hours) ||
      !form.endpoint.trim() ||
      !form.bucket.trim() ||
      !form.access_key.trim() ||
      (!view.secret_set && !form.secret_key));
  // The lock period cannot be undone: turning the mode on for the first time, or changing the years or the bucket, needs a confirmation.
  const lockChange = on && (before.mode === 'off' || form.cold_years !== before.cold_years || form.bucket !== before.bucket);
  const shortening = on && before.mode !== 'off' && validInt(form.cold_years) && form.cold_years < before.cold_years;
  const externalBlocked = form.mode === 'external' && !view.external_allowed;

  const save = async () => {
    if (lockChange && !confirm) {
      setConfirm(true);
      return;
    }
    setSaving(true);
    setNotice(null);
    const r = await apiCall<ColdTierConfigView>('PUT', `${COLD_BASE}/config`, form);
    setSaving(false);
    setConfirm(false);
    if (!r.ok) {
      setNotice({ tone: 'danger', text: r.error || t('lifecycle.cold.saveError') });
      return;
    }
    setNotice({ tone: 'success', text: t('lifecycle.cold.saved') });
    await load();
  };

  const runTest = async () => {
    setTesting(true);
    setTest(null);
    setTestError('');
    const r = await apiCall<ColdTierTestResult>('POST', `${COLD_BASE}/test`, form, 120000);
    setTesting(false);
    if (!r.ok || !r.data) {
      setTestError(r.error || t('lifecycle.cold.testFail'));
      return;
    }
    setTest(r.data);
  };

  return (
    <div className="grid grid-cols-1 items-start gap-4 xl:grid-cols-2">
      <Card
        variant="setting"
        heading={t('lifecycle.cold.title')}
        info={t('lifecycle.cold.intro')}
        guide="concepts/storage-tiers/"
        testId="coldtier-config"
        footer={
          <>
            <Link href="/assurance/audit?tab=archive" className="mr-auto text-xs font-medium text-primary hover:underline" data-testid="coldtier-view-status">
              {t('lifecycle.cold.viewStatus')} →
            </Link>
            {isAdmin && on && (
              <Button variant="secondary" size="sm" leftIcon={<PlugZap className="h-4 w-4" />} loading={testing} disabled={testing || invalid || externalBlocked} onClick={() => void runTest()} data-testid="coldtier-test">
                {t('lifecycle.cold.test')}
              </Button>
            )}
            {isAdmin && confirm && (
              <Button variant="ghost" size="sm" onClick={() => setConfirm(false)}>
                {t('lifecycle.cancel')}
              </Button>
            )}
            {isAdmin && (
              <Button variant={confirm ? 'danger' : 'primary'} size="sm" leftIcon={<Save className="h-4 w-4" />} loading={saving} disabled={!changed || saving || invalid || externalBlocked} onClick={() => void save()} data-testid="coldtier-save">
                {confirm ? t('lifecycle.cold.confirmSave') : t('lifecycle.cold.save')}
              </Button>
            )}
          </>
        }
      >
        {view.from_install ? (
          <Notice tone="info" size="xs" role="status" testId="coldtier-from-install">{t('lifecycle.cold.fromInstall')}</Notice>
        ) : (
          !isZeroTime(view.configured_at) && (
            <MetaList
              testId="coldtier-configured"
              items={[
                { label: t('lifecycle.cold.lastChangeLabel'), value: formatDateTime(view.configured_at) },
                { label: t('lifecycle.cold.changedByLabel'), value: view.configured_by || '—' },
              ]}
            />
          )
        )}
        {!isAdmin && <Notice tone="warn" size="xs" role="status" testId="coldtier-admin-only">{t('lifecycle.cold.adminOnly')}</Notice>}

        {/* Mode and the hot-data limit side by side, so the card footer fits the first view at 1280x800. */}
        <div className="grid gap-3 sm:grid-cols-2">
          <fieldset className="space-y-2 text-sm" disabled={!isAdmin}>
            <legend className="mb-1 text-xs font-medium text-muted">{t('lifecycle.cold.mode')}</legend>
            {MODES.map((m) => {
              const locked = m === 'external' && !view.external_allowed;
              return (
                <label key={m} className={`flex items-center gap-2 ${locked ? 'opacity-70' : ''}`}>
                  <input type="radio" name="cold-mode" checked={form.mode === m} disabled={locked} onChange={() => edit({ mode: m })} data-testid={`coldtier-mode-${m}`} />
                  <span className="font-medium">{t(`lifecycle.cold.modes.${m}`)}</span>
                  <InfoHint text={t(`lifecycle.cold.modes.${m}Help`)} />
                  {locked && (
                    <span className="inline-flex items-center gap-1" data-testid="coldtier-external-locked">
                      <StatusBadge tone="neutral" dot={false} label={t('lifecycle.cold.enterpriseBadge')} />
                      <InfoHint text={t('lifecycle.cold.externalLocked')} />
                    </span>
                  )}
                </label>
              );
            })}
          </fieldset>
          {on && (
            <fieldset className="text-sm" disabled={!isAdmin}>
              <div className="space-y-1.5" data-testid="coldtier-hot-mode" role="radiogroup" aria-label={t('lifecycle.cold.hotMode')}>
                <div className="text-xs font-medium text-muted">{t('lifecycle.cold.hotMode')}</div>
                {(['days', 'disk'] as const).map((m) => (
                  <label key={m} className="flex items-center gap-2">
                    <input type="radio" name="cold-hot-mode" checked={(form.hot_mode || 'days') === m} onChange={() => edit({ hot_mode: m })} data-testid={`coldtier-hot-mode-${m}`} />
                    <span className="font-medium">{t(`lifecycle.cold.hotModes.${m}`)}</span>
                    <InfoHint text={t(`lifecycle.cold.hotModes.${m}Help`)} />
                  </label>
                ))}
              </div>
            </fieldset>
          )}
        </div>

        {on && (
          <fieldset className="space-y-3 text-sm" disabled={!isAdmin}>
            <div className="grid gap-3 sm:grid-cols-2">
              {form.hot_mode === 'disk' ? (
                <Field label={t('lifecycle.cold.hotDiskPercent')} hint={t('lifecycle.cold.hotDiskPercentHelp')}>
                  <NumberUnit value={form.hot_disk_percent} min={50} max={95} unit="%" onChange={(n) => edit({ hot_disk_percent: n })} testId="coldtier-hot-disk" />
                </Field>
              ) : (
                <Field label={t('lifecycle.cold.hotDays')} hint={t('lifecycle.cold.hotDaysHelp')}>
                  <NumberUnit value={form.hot_days} unit={t('lifecycle.retention.days')} onChange={(n) => edit({ hot_days: n })} testId="coldtier-hot-days" />
                </Field>
              )}
              <Field label={t('lifecycle.cold.coldYears')}>
                <NumberUnit value={form.cold_years} unit={t('lifecycle.cold.years')} onChange={(n) => edit({ cold_years: n })} testId="coldtier-cold-years" />
              </Field>
            </div>
            {/* Irreversible: stays visible, not behind an info hint. */}
            <Notice tone="warn" size="xs" role="status" testId="coldtier-lock-warning">{t('lifecycle.cold.coldYearsWarn')}</Notice>
            {shortening && <Notice tone="danger" size="xs" role="alert" testId="coldtier-shortening">{t('lifecycle.cold.shortening', { n: before.cold_years })}</Notice>}

            <div className="grid gap-3 sm:grid-cols-2">
              <Field label={t('lifecycle.cold.endpoint')} hint={t('lifecycle.cold.endpointHelp')}>
                <input className={`${INPUT} w-full`} value={form.endpoint} placeholder="minio:9000" onChange={(e) => edit({ endpoint: e.target.value })} data-testid="coldtier-endpoint" />
              </Field>
              <Field label={t('lifecycle.cold.bucket')}>
                <input className={`${INPUT} w-full`} value={form.bucket} onChange={(e) => edit({ bucket: e.target.value })} data-testid="coldtier-bucket" />
              </Field>
              <Field label={t('lifecycle.cold.accessKey')}>
                <input className={`${INPUT} w-full`} value={form.access_key} autoComplete="off" onChange={(e) => edit({ access_key: e.target.value })} data-testid="coldtier-access-key" />
              </Field>
              <Field label={t('lifecycle.cold.secretKey')} hint={view.secret_set ? t('lifecycle.cold.secretSetHelp') : t('lifecycle.cold.secretHelp')}>
                <input
                  type="password"
                  className={`${INPUT} w-full`}
                  value={form.secret_key}
                  autoComplete="new-password"
                  placeholder={view.secret_set ? t('lifecycle.cold.secretSet') : ''}
                  onChange={(e) => edit({ secret_key: e.target.value })}
                  data-testid="coldtier-secret-key"
                />
              </Field>
              <Switch showLabel label={t('lifecycle.cold.secure')} checked={form.secure} disabled={!isAdmin} onChange={(v) => edit({ secure: v })} testId="coldtier-secure" />
            </div>

            <details className="group" data-testid="coldtier-advanced">
              <summary className="cursor-pointer text-xs font-medium text-primary hover:underline">{t('lifecycle.cold.advanced')}</summary>
              <div className="mt-2">
                <Field label={t('lifecycle.cold.liveFinalize')} hint={t('lifecycle.cold.liveFinalizeHelp')}>
                  <NumberUnit value={form.live_finalize_hours} unit={t('lifecycle.cold.hours')} onChange={(n) => edit({ live_finalize_hours: n })} testId="coldtier-live-finalize" />
                </Field>
              </div>
            </details>
          </fieldset>
        )}

        {(test || testError) && <TestResult test={test} error={testError} />}
        {confirm && <Notice tone="danger" size="xs" role="alert" testId="coldtier-confirm-text">{t('lifecycle.cold.confirmText', { n: form.cold_years })}</Notice>}
        {isAdmin && invalid && <Notice tone="danger" size="xs" role="alert" testId="coldtier-invalid">{t('lifecycle.cold.invalid')}</Notice>}
        {notice && (
          <Notice tone={notice.tone === 'danger' ? 'danger' : 'ok'} size="xs" role={notice.tone === 'danger' ? 'alert' : 'status'} testId="coldtier-notice">
            {notice.text}
          </Notice>
        )}
      </Card>

      {view.external_allowed && isAdmin && <VaultDeploy defaults={form} inherit={on} onDone={() => void load()} />}
    </div>
  );
}

function TestResult({ test, error }: { test: ColdTierTestResult | null; error: string }) {
  const { t, locale } = useI18n();
  const ok = !!test?.ok && !error;
  const checks = test
    ? [
        { id: 'reachable', ok: test.reachable, label: t('lifecycle.cold.checks.reachable') },
        { id: 'bucket', ok: test.bucket_ready, label: t('lifecycle.cold.checks.bucket'), extra: test.lock_mode ? t('lifecycle.cold.checks.lockValue', { mode: test.lock_mode, d: test.lock_days ?? 30, n: test.lock_years }) : undefined },
        { id: 'deleteDenied', ok: test.delete_denied, label: t('lifecycle.cold.checks.deleteDenied') },
        { id: 'clickhouse', ok: test.clickhouse, label: t('lifecycle.cold.checks.clickhouse') },
        ...(test.cert_sha256
          ? [{ id: 'cert', ok: !test.cert_expiring, label: t('lifecycle.cold.checks.cert'), extra: t('lifecycle.cold.checks.certDays', { n: test.cert_days_left ?? 0 }) }]
          : []),
      ]
    : [];
  return (
    <Notice variant="strip" tone={ok ? 'ok' : 'danger'} role={ok ? 'status' : 'alert'} testId="coldtier-test-result">
      <Notice tone={ok ? 'ok' : 'danger'}><span className="font-medium">{ok ? t('lifecycle.cold.testOk') : t('lifecycle.cold.testFail')}</span></Notice>
      {checks.length > 0 && (
        <ul className="space-y-1 text-xs">
          {checks.map((c) => (
            <li key={c.id} className="flex flex-wrap items-center gap-2" data-testid={`coldtier-check-${c.id}`} data-ok={c.ok ? '1' : '0'}>
              <StatusBadge tone={c.ok ? 'ok' : 'danger'} label={c.ok ? t('lifecycle.cold.checkOk') : t('lifecycle.cold.checkFail')} />
              <span className="text-foreground">{c.label}</span>
              {c.extra && <span className="font-mono text-muted">{c.extra}</span>}
            </li>
          ))}
        </ul>
      )}
      {(error || test?.error) && <p className="break-words text-xs text-danger">{error || (locale === 'en' && test?.error_en) || test?.error}</p>}
    </Notice>
  );
}

const STEP_TONE: Record<string, BadgeTone> = { done: 'ok', failed: 'danger', running: 'running', pending: 'neutral' };
const JOB_TONE: Record<string, BadgeTone> = { succeeded: 'ok', failed: 'danger', running: 'running' };

/** Enterprise: install a locked MinIO on a separate server; the job is polled every 2 seconds. Collapsed by default (open while a job
 *  runs; the last job's state shows on the summary line) and its start button is secondary, so the tab keeps a single primary action. */
// inherit: with the mode on, the card above already shows the hot window and lock period; the install form does not ask for them a second
// time (two fields with the same label and two warnings), it takes the values from the setting. With the mode off they are asked here.
function VaultDeploy({ defaults, inherit, onDone }: { defaults: ColdTierConfigInput; inherit: boolean; onDone: () => void }) {
  const { t } = useI18n();
  const [input, setInput] = useState<ColdVaultDeployInput>({
    host: '',
    ssh_user: 'root',
    ssh_port: 22,
    password: '',
    port: 9400,
    data_dir: '/srv/qubesight-vault',
    hot_days: validInt(defaults.hot_days) ? defaults.hot_days : 365,
    cold_years: validInt(defaults.cold_years) ? defaults.cold_years : 7,
  });
  const [job, setJob] = useState<ColdVaultJob | null>(null);
  const [starting, setStarting] = useState(false);
  const [error, setError] = useState('');
  const doneRef = useRef(onDone);
  doneRef.current = onDone;
  const lastState = useRef('');

  const fetchJob = useCallback(async () => {
    const r = await apiCall<ColdVaultJob>('GET', `${COLD_BASE}/vault`);
    if (r.ok && r.data && r.data.id) {
      setJob(r.data);
      // A job that finished during this session: re-read the setting (mode external, new endpoint).
      if (lastState.current === 'running' && r.data.state === 'succeeded') doneRef.current();
      lastState.current = r.data.state;
    }
  }, []);

  useEffect(() => {
    void fetchJob();
  }, [fetchJob]);

  const running = job?.state === 'running';
  useEffect(() => {
    if (!running) return;
    const id = window.setInterval(() => void fetchJob(), 2000);
    return () => window.clearInterval(id);
  }, [running, fetchJob]);

  const set = (patch: Partial<ColdVaultDeployInput>) => setInput((v) => ({ ...v, ...patch }));
  const hotDays = inherit ? defaults.hot_days : input.hot_days;
  const coldYears = inherit ? defaults.cold_years : input.cold_years;
  const invalid = !input.host.trim() || !input.ssh_user.trim() || !validInt(input.ssh_port) || !validInt(input.port) || !input.data_dir.trim() || !validInt(hotDays) || !validInt(coldYears);

  const start = async () => {
    setStarting(true);
    setError('');
    const body: ColdVaultDeployInput = { ...input, hot_days: hotDays, cold_years: coldYears, host: input.host.trim(), ssh_user: input.ssh_user.trim(), data_dir: input.data_dir.trim() };
    if (!body.password) delete body.password;
    const r = await apiCall<ColdVaultJob>('POST', `${COLD_BASE}/vault`, body, 120000);
    setStarting(false);
    set({ password: '' });
    if (!r.ok || !r.data) {
      setError(r.error || t('lifecycle.cold.vault.startError'));
      return;
    }
    lastState.current = 'running';
    setJob(r.data);
    if (r.data.state === 'succeeded') onDone();
  };

  const stepMap = new Map((job?.steps ?? []).map((s) => [s.id, s]));
  const extraSteps = (job?.steps ?? []).filter((s) => !(VAULT_STEPS as string[]).includes(s.id));
  const jobState = job ? (job.state === 'succeeded' || job.state === 'failed' ? job.state : 'running') : '';

  return (
    <details className="group rounded-lg border border-border bg-surface" open={running} data-card="setting" data-testid="coldtier-vault">
      <summary className="flex cursor-pointer list-none items-center gap-2 px-4 py-3 text-sm font-medium [&::-webkit-details-marker]:hidden">
        <ChevronRight className="h-4 w-4 text-muted transition-transform group-open:rotate-90" aria-hidden="true" />
        {t('lifecycle.cold.vault.title')}
        <InfoHint text={t('lifecycle.cold.vault.intro')} />
        {job && <StatusBadge tone={JOB_TONE[jobState]} label={t(`lifecycle.cold.vault.state.${jobState}`)} className="ml-auto" />}
      </summary>
      <div className="space-y-3 border-t border-border p-4 text-sm">
        <fieldset className="grid gap-3 sm:grid-cols-2 lg:grid-cols-4" disabled={running || starting}>
          <Field label={t('lifecycle.cold.vault.host')} className="sm:col-span-2">
            <input className={`${INPUT} w-full`} value={input.host} placeholder="192.0.2.10" onChange={(e) => set({ host: e.target.value })} data-testid="coldtier-vault-host" />
          </Field>
          <Field label={t('lifecycle.cold.vault.sshUser')}>
            <input className={`${INPUT} w-full`} value={input.ssh_user} autoComplete="off" onChange={(e) => set({ ssh_user: e.target.value })} />
          </Field>
          <Field label={t('lifecycle.cold.vault.sshPort')}>
            <input type="number" min={1} max={65535} className={`${INPUT} w-full`} value={Number.isFinite(input.ssh_port) ? input.ssh_port : ''} onChange={(e) => set({ ssh_port: intOrNaN(e.target.value) })} />
          </Field>
          <Field label={t('lifecycle.cold.vault.password')} hint={t('lifecycle.cold.vault.passwordHelp')} className="sm:col-span-2">
            <input type="password" className={`${INPUT} w-full`} value={input.password ?? ''} autoComplete="new-password" onChange={(e) => set({ password: e.target.value })} data-testid="coldtier-vault-password" />
          </Field>
          <Field label={t('lifecycle.cold.vault.port')}>
            <input type="number" min={1} max={65535} className={`${INPUT} w-full`} value={Number.isFinite(input.port) ? input.port : ''} onChange={(e) => set({ port: intOrNaN(e.target.value) })} />
          </Field>
          <Field label={t('lifecycle.cold.vault.dataDir')}>
            <input className={`${INPUT} w-full`} value={input.data_dir} onChange={(e) => set({ data_dir: e.target.value })} />
          </Field>
          {!inherit && (
            <>
              <Field label={t('lifecycle.cold.hotDays')}>
                <input type="number" min={1} className={`${INPUT} w-full`} value={Number.isFinite(input.hot_days) ? input.hot_days : ''} onChange={(e) => set({ hot_days: intOrNaN(e.target.value) })} data-testid="coldtier-vault-hot-days" />
              </Field>
              <Field label={t('lifecycle.cold.coldYears')}>
                <input type="number" min={1} className={`${INPUT} w-full`} value={Number.isFinite(input.cold_years) ? input.cold_years : ''} onChange={(e) => set({ cold_years: intOrNaN(e.target.value) })} data-testid="coldtier-vault-cold-years" />
              </Field>
            </>
          )}
        </fieldset>
        {inherit ? (
          <MetaList
            testId="coldtier-vault-inherit"
            items={[
              { label: t('lifecycle.cold.hotDays'), value: t('lifecycle.cold.vault.daysN', { n: Number.isFinite(hotDays) ? hotDays : '—' }), hint: t('lifecycle.cold.vault.inheritNote') },
              { label: t('lifecycle.cold.coldYears'), value: t('lifecycle.cold.vault.yearsN', { n: Number.isFinite(coldYears) ? coldYears : '—' }) },
            ]}
          />
        ) : (
          <Notice tone="warn" size="xs" role="status" testId="coldtier-vault-lock-warning">{t('lifecycle.cold.coldYearsWarn')}</Notice>
        )}
        <div className="flex flex-wrap items-center gap-3">
          <Button variant="secondary" size="sm" leftIcon={<Server className="h-4 w-4" />} loading={starting || running} disabled={invalid || starting || running} onClick={() => void start()} data-testid="coldtier-vault-start">
            {running ? t('lifecycle.cold.vault.running') : t('lifecycle.cold.vault.start')}
          </Button>
          {!input.host.trim() && <span className="text-xs text-muted">{t('lifecycle.cold.vault.hostRequired')}</span>}
          {error && <Notice tone="danger" size="xs" role="alert">{error}</Notice>}
        </div>

        {job && (
          <div className="space-y-2 rounded-md border border-border bg-surface-2 p-3 text-xs" data-testid="coldtier-vault-job">
            <MetaList items={[{ label: t('lifecycle.cold.vault.lastJobLabel'), value: job.host || '—' }]} />
            <ul className="space-y-1">
              {[...VAULT_STEPS.map((id) => stepMap.get(id) ?? ({ id, status: 'pending' } as ColdVaultStep)), ...extraSteps].map((s) => (
                <li key={s.id} className="flex flex-wrap items-center gap-2" data-testid="coldtier-vault-step" data-status={s.status}>
                  <StatusBadge tone={STEP_TONE[s.status] ?? 'neutral'} label={['pending', 'running', 'done', 'failed'].includes(s.status) ? t(`lifecycle.cold.vault.stepStatus.${s.status}`) : s.status} />
                  <span className={s.status === 'failed' ? 'font-medium text-danger' : 'text-foreground'}>{(VAULT_STEPS as string[]).includes(s.id) ? t(`lifecycle.cold.vault.steps.${s.id}`) : s.id}</span>
                  {s.detail && <span className="block w-full break-words text-muted">{s.detail}</span>}
                </li>
              ))}
            </ul>
            {job.state === 'succeeded' && job.endpoint && <Notice tone="ok" size="xs" role="status">{t('lifecycle.cold.vault.succeeded', { endpoint: job.endpoint })}</Notice>}
            {job.error && <Notice tone="danger" size="xs" role="alert">{job.error}</Notice>}
          </div>
        )}
      </div>
    </details>
  );
}
