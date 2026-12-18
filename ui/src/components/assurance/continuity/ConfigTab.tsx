// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useEffect, useState } from 'react';
import { useI18n } from '@/i18n';
import { useToast } from '@/components/ui/Toast';
import { Btn, ErrorBox, Field, NumInput, Select, TextInput, Toggle, apiCallRaw, useApi } from '../shared';
import { SkeletonPanel } from '@/components/ui/Skeleton';
import { Card } from '@/components/ui/Card';
import InfoHint from '@/components/ui/InfoHint';
import Notice from '@/components/ui/Notice';
import type { BackupConfig, BackupKeyStatus, BackupOverview } from './types';
import BackupKeyPanel from './BackupKeyPanel';
import BackupDestinationPanel from './BackupDestinationPanel';

interface Resp {
  config: BackupConfig & { s3_secret_key_set: boolean; sftp_password_set: boolean; sftp_private_key_set: boolean };
  configured: boolean;
  defaults: BackupConfig;
  effective_timezone?: string;
  system_timezone?: string;
}

const SCOPES: BackupConfig['clickhouse']['scope'][] = ['config', 'tables', 'database'];

export default function ConfigTab({ canEdit }: { canEdit: boolean }) {
  const { t } = useI18n();
  const toast = useToast();
  const { data, error, reload } = useApi<Resp>('/api/v1/assurance/backup/config');
  const overview = useApi<BackupOverview>('/api/v1/assurance/backup/overview');
  const key = useApi<BackupKeyStatus>('/api/v1/assurance/backup/key');
  const cold = overview.data?.cold_tier;
  const [cfg, setCfg] = useState<BackupConfig | null>(null);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  useEffect(() => {
    if (data) setCfg({ ...data.config, s3: { ...data.config.s3, secret_key: '' }, sftp: { ...data.config.sftp, password: '', private_key: '' } });
  }, [data]);
  if (error && !data) return <ErrorBox error={error} onRetry={reload} />;
  if (!cfg || !data) return <SkeletonPanel cards={0} rows={6} cols={4} testId="backup-config-skeleton" />;
  const up = (patch: Partial<BackupConfig>) => setCfg({ ...cfg, ...patch });
  const upS3 = (patch: Partial<BackupConfig['s3']>) => setCfg({ ...cfg, s3: { ...cfg.s3, ...patch } });
  const upCH = (patch: Partial<BackupConfig['clickhouse']>) => setCfg({ ...cfg, clickhouse: { ...cfg.clickhouse, ...patch } });
  const save = async () => {
    setBusy(true);
    setErr('');
    const r = await apiCallRaw('PUT', '/api/v1/assurance/backup/config', cfg);
    setBusy(false);
    if (!r.ok) setErr(r.json?.detail || r.json?.error || `HTTP ${r.status}`);
    else {
      toast(t('assurance.continuity.configSaved'), 'success');
      void reload();
    }
  };
  const ro = !canEdit;
  const keySet = !!key.data?.set;
  // The activity table is not in the ClickHouse backup when the location is SFTP (daily copies) or the locked store is on.
  const scopeHint =
    cfg.clickhouse.scope === 'database' && (cfg.method === 'sftp' || (cfg.method === 'minio' && cold?.enabled))
      ? t('assurance.continuity.scopeHint.databaseNoActivity')
      : cfg.clickhouse.scope === 'database' && cold?.enabled
        ? t('assurance.continuity.scopeHint.databaseCold', { days: cold.hot_days })
        : t(`assurance.continuity.scopeHint.${cfg.clickhouse.scope}`);
  const chInfo =
    cfg.method === 'sftp'
      ? t('assurance.continuity.cfgChHintSftp')
      : `${cfg.method === 'minio' && cold?.enabled ? t('assurance.continuity.cfgChHintVault') : t('assurance.continuity.cfgChHint')}${cold?.enabled ? ` ${t('assurance.continuity.cfgChHintCold')}` : ''}`;
  return (
    <div className="space-y-4">
      {err && <ErrorBox error={err} />}
      {/* Two columns from xl up so the long form does not scroll the page: passphrase and location left, schedule and advanced right. */}
      <div className="grid grid-cols-1 items-start gap-4 xl:grid-cols-2">
        <div className="min-w-0 space-y-4">
          <BackupKeyPanel status={key.data} canEdit={canEdit} onChanged={() => { void key.reload(); void overview.reload(); }} />
          <BackupDestinationPanel
            cfg={cfg}
            cold={cold ? { enabled: !!cold.enabled, endpoint: cold.endpoint, bucket: cold.bucket } : undefined}
            passwordSet={{ password: data.config.sftp_password_set, privateKey: data.config.sftp_private_key_set }}
            keySet={keySet}
            ro={ro}
            onChange={up}
          />
        </div>
        <div className="min-w-0 space-y-4">
          <Card variant="setting" heading={t('assurance.continuity.cfgSchedule')} info={t('assurance.continuity.cfgScheduleHint')} testId="backup-schedule">
            {key.data && !keySet && (
              <Notice variant="strip" tone="warn" role="alert" testId="backup-nokey">
                <Notice tone="warn"><span className="font-medium">{t('assurance.continuity.cfgNoKeyTitle')}</span></Notice>
                <p className="pl-5 text-xs text-foreground">{t('assurance.continuity.cfgScheduleHintNoKey')}</p>
              </Notice>
            )}
            <div className="grid grid-cols-2 gap-3">
              <div className="col-span-2"><Toggle checked={cfg.enabled} disabled={ro} onChange={(b) => up({ enabled: b })} label={t('assurance.continuity.cfgEnabled')} /></div>
              <Field label={t('assurance.continuity.cfgMode')}><Select value={cfg.schedule_mode} disabled={ro} onChange={(v) => up({ schedule_mode: v === 'interval' ? 'interval' : 'daily' })} options={[{ value: 'daily', label: t('assurance.continuity.modeDaily') }, { value: 'interval', label: t('assurance.continuity.modeInterval') }]} /></Field>
              {cfg.schedule_mode === 'daily' ? (
                <Field label={t('assurance.continuity.cfgDailyAt')} hint={t('assurance.continuity.cfgDailyAtHint')}><TextInput value={cfg.daily_at} disabled={ro} onChange={(e) => up({ daily_at: e.target.value })} placeholder="02:30" /></Field>
              ) : (
                <Field label={t('assurance.continuity.cfgInterval')}><NumInput value={cfg.interval_hours} min={1} max={168} disabled={ro} onChange={(n) => up({ interval_hours: n })} /></Field>
              )}
              <Field label={t('assurance.continuity.cfgTimezone')} hint={data.system_timezone ? t('assurance.continuity.cfgTimezoneHint', { tz: data.system_timezone }) : undefined}><TextInput value={cfg.timezone} disabled={ro} onChange={(e) => up({ timezone: e.target.value })} placeholder={data.system_timezone || 'UTC'} /></Field>
              <Field label={t('assurance.continuity.cfgDrillDays')} hint={t('assurance.continuity.cfgDrillDaysHint')}><NumInput value={cfg.drill_interval_days} min={0} max={365} disabled={ro} onChange={(n) => up({ drill_interval_days: n })} /></Field>
              <Field label={t('assurance.continuity.cfgRetentionCount')}><NumInput value={cfg.retention_count} min={1} max={1000} disabled={ro} onChange={(n) => up({ retention_count: n })} /></Field>
              <Field label={t('assurance.continuity.cfgRetentionDays')}><NumInput value={cfg.retention_days} min={1} max={3650} disabled={ro} onChange={(n) => up({ retention_days: n })} /></Field>
              <Field label={t('assurance.continuity.cfgRpo')} hint={t('assurance.continuity.cfgRpoHint')}><NumInput value={cfg.rpo_hours} min={1} max={720} disabled={ro} onChange={(n) => up({ rpo_hours: n })} /></Field>
              <Field label={t('assurance.continuity.cfgRto')} hint={t('assurance.continuity.cfgRtoHint')}><NumInput value={cfg.rto_minutes} min={1} max={10080} disabled={ro} onChange={(n) => up({ rto_minutes: n })} /></Field>
              <div className="col-span-2"><Toggle checked={cfg.verify_after_backup} disabled={ro} onChange={(b) => up({ verify_after_backup: b })} label={t('assurance.continuity.cfgVerifyAfter')} /></div>
            </div>
          </Card>
          <details className="group rounded-lg border border-border bg-surface [&_summary]:cursor-pointer" open={cfg.s3.enabled || cfg.clickhouse.enabled} data-testid="backup-advanced-settings" data-card="setting">
            <summary className="flex items-center justify-between gap-3 px-4 py-3 text-sm font-medium">
              <span>{t('assurance.continuity.advancedTitle')}</span>
              <span className="text-xs font-normal text-muted">{t('assurance.continuity.advancedSub')}</span>
            </summary>
            <div className="space-y-4 border-t border-border p-4">
              <Field label={t('assurance.continuity.cfgLocalDir')} info={t('assurance.continuity.advancedHint')} className="max-w-xl"><TextInput value={cfg.local_dir} disabled={ro} onChange={(e) => up({ local_dir: e.target.value })} /></Field>
              <Card variant="setting" heading={t('assurance.continuity.cfgS3')} info={t('assurance.continuity.cfgS3Hint')}>
                <div className="grid grid-cols-2 gap-3 md:grid-cols-3">
                  <div className="col-span-2 md:col-span-3"><Toggle checked={cfg.s3.enabled} disabled={ro} onChange={(b) => upS3({ enabled: b })} label={t('assurance.continuity.cfgS3Enabled')} /></div>
                  <Field label={t('assurance.continuity.cfgS3Endpoint')}><TextInput value={cfg.s3.endpoint} disabled={ro} onChange={(e) => upS3({ endpoint: e.target.value })} placeholder="https://s3.example.com" /></Field>
                  <Field label={t('assurance.continuity.cfgS3ChEndpoint')} hint={t('assurance.continuity.cfgS3ChEndpointHint')}><TextInput value={cfg.s3.clickhouse_endpoint} disabled={ro} onChange={(e) => upS3({ clickhouse_endpoint: e.target.value })} /></Field>
                  <Field label={t('assurance.continuity.cfgS3Region')}><TextInput value={cfg.s3.region} disabled={ro} onChange={(e) => upS3({ region: e.target.value })} placeholder="us-east-1" /></Field>
                  <Field label={t('assurance.continuity.cfgS3Bucket')}><TextInput value={cfg.s3.bucket} disabled={ro} onChange={(e) => upS3({ bucket: e.target.value })} /></Field>
                  <Field label={t('assurance.continuity.cfgS3Prefix')}><TextInput value={cfg.s3.prefix} disabled={ro} onChange={(e) => upS3({ prefix: e.target.value })} placeholder="backups/" /></Field>
                  <Field label={t('assurance.continuity.cfgS3AccessKey')}><TextInput value={cfg.s3.access_key} disabled={ro} autoComplete="off" onChange={(e) => upS3({ access_key: e.target.value })} /></Field>
                  <Field label={t('assurance.continuity.cfgS3Secret')} hint={data.config.s3_secret_key_set ? t('assurance.alerts.secretKept') : undefined}><TextInput type="password" autoComplete="new-password" value={cfg.s3.secret_key || ''} disabled={ro} onChange={(e) => upS3({ secret_key: e.target.value })} /></Field>
                  <div className="flex items-end pb-1"><Toggle checked={cfg.s3.path_style} disabled={ro} onChange={(b) => upS3({ path_style: b })} label={t('assurance.continuity.cfgS3PathStyle')} /></div>
                </div>
              </Card>
              <Card variant="setting" heading={t('assurance.continuity.cfgCh')} info={chInfo}>
                <div className="grid grid-cols-2 gap-3 md:grid-cols-3">
                  <div className="col-span-2 md:col-span-3"><Toggle checked={cfg.clickhouse.enabled} disabled={ro} onChange={(b) => upCH({ enabled: b })} label={t('assurance.continuity.cfgChEnabled')} /></div>
                  <Field label={t('assurance.continuity.cfgChScope')} hint={scopeHint}>
                    <Select value={cfg.clickhouse.scope} disabled={ro} onChange={(v) => upCH({ scope: SCOPES.find((s) => s === v) ?? 'config' })} options={SCOPES.map((s) => ({ value: s, label: t(`assurance.continuity.scopeName.${s}`) }))} />
                  </Field>
                  {cfg.clickhouse.scope === 'tables' && (
                    <Field label={t('assurance.continuity.cfgChTables')} hint={t('assurance.alerts.commaSeparated')} className="md:col-span-2"><TextInput value={(cfg.clickhouse.tables || []).join(', ')} disabled={ro} onChange={(e) => upCH({ tables: e.target.value.split(',').map((x) => x.trim()).filter(Boolean) })} /></Field>
                  )}
                  {/* On SFTP the ClickHouse backup is always full (a stream backup; the incremental mode belongs to ClickHouse's S3 BACKUP). */}
                  {cfg.method !== 'sftp' && (
                    <div className="col-span-2 flex items-center gap-1 md:col-span-3">
                      <Toggle checked={!!cfg.clickhouse.incremental} disabled={ro} onChange={(b) => upCH({ incremental: b })} label={t('assurance.continuity.cfgChIncrementalShort')} />
                      <InfoHint text={t('assurance.continuity.cfgChIncremental')} />
                    </div>
                  )}
                  {cfg.method !== 'sftp' && cfg.clickhouse.incremental && (
                    <Field label={t('assurance.continuity.cfgChFullEvery')} hint={t('assurance.continuity.cfgChFullEveryHint')}><NumInput value={cfg.clickhouse.full_every_days || 7} min={1} max={90} disabled={ro} onChange={(n) => upCH({ full_every_days: n })} /></Field>
                  )}
                </div>
              </Card>
            </div>
          </details>
        </div>
      </div>
      {canEdit && (
        // The save bar sticks to the bottom so Save is always in reach on the long form (the passphrase card saves on its own).
        <div className="sticky bottom-0 z-10 flex items-center justify-end gap-3 rounded-lg border border-border-strong bg-surface px-3 py-2" data-testid="backup-config-savebar">
          {cfg.enabled && !keySet && <Notice tone="danger" size="xs" role="alert">{t('assurance.continuity.saveNeedsKey')}</Notice>}
          <Btn variant="primary" onClick={save} loading={busy} disabled={cfg.enabled && !keySet} testId="backup-config-save">{t('assurance.common.save')}</Btn>
        </div>
      )}
    </div>
  );
}
