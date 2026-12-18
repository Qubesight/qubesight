// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useState } from 'react';
import { Lock, Server } from 'lucide-react';
import { useI18n } from '@/i18n';
import { Btn, ErrorBox, Field, NumInput, Textarea, TextInput, apiCallRaw } from '../shared';
import { Card } from '@/components/ui/Card';
import InfoHint from '@/components/ui/InfoHint';
import MetaList from '@/components/ui/MetaList';
import Notice from '@/components/ui/Notice';
import StatusBadge from '@/components/ui/StatusBadge';
import type { BackupConfig, SFTPTarget, SFTPTestResult } from './types';

/** Example for the private key field: the header line of the file format (not translated). */
const KEY_PLACEHOLDER = '-----BEGIN OPENSSH PRIVATE KEY-----';

interface ColdInfo {
  enabled: boolean;
  endpoint: string;
  bucket: string;
}

/** Where the configuration (PostgreSQL) backup goes: the locked store of the activity data (MinIO) or any Linux server over SFTP. */
export default function BackupDestinationPanel({
  cfg,
  cold,
  passwordSet,
  keySet,
  ro,
  onChange,
}: {
  cfg: BackupConfig;
  cold: ColdInfo | undefined;
  passwordSet: { password: boolean; privateKey: boolean };
  keySet: boolean;
  ro: boolean;
  onChange: (patch: Partial<BackupConfig>) => void;
}) {
  const { t } = useI18n();
  const [test, setTest] = useState<SFTPTestResult | null>(null);
  const [testing, setTesting] = useState(false);
  const sftp = cfg.sftp;
  const upSFTP = (patch: Partial<SFTPTarget>) => onChange({ sftp: { ...sftp, ...patch } });
  const runTest = async () => {
    setTesting(true);
    setTest(null);
    const r = await apiCallRaw('POST', '/api/v1/assurance/backup/sftp/test', sftp);
    setTesting(false);
    setTest(r.ok ? (r.json as SFTPTestResult) : { ok: false, error: r.json?.detail || r.json?.error || `HTTP ${r.status}` });
  };
  const methods: { id: BackupConfig['method']; icon: React.ElementType; title: string; body: string; info?: string; disabled?: boolean }[] = [
    { id: 'minio', icon: Lock, title: t('assurance.continuity.destMinio'), body: cold?.enabled ? t('assurance.continuity.destMinioBody') : t('assurance.continuity.destMinioOff'), info: cold?.enabled ? t('assurance.continuity.destMinioInfo') : undefined, disabled: !cold?.enabled },
    { id: 'sftp', icon: Server, title: t('assurance.continuity.destSftp'), body: t('assurance.continuity.destSftpBody'), info: t('assurance.continuity.destSftpInfo') },
  ];
  return (
    <Card variant="setting" heading={t('assurance.continuity.destTitle')} info={<>{t('assurance.continuity.destHint')} {t('assurance.continuity.destHow')}</>} testId="backup-destination-panel">
      {/* The location is a radio choice: each option is a selectable card with a radio mark (not a link). */}
      <div className="grid grid-cols-1 gap-3 md:grid-cols-2" role="radiogroup" aria-label={t('assurance.continuity.destTitle')}>
        {methods.map((m) => {
          const active = cfg.method === m.id;
          const Icon = m.icon;
          return (
            <div key={m.id} className="relative">
              <button
                type="button"
                role="radio"
                aria-checked={active}
                disabled={ro || m.disabled}
                onClick={() => onChange({ method: m.id })}
                data-testid={`backup-method-${m.id}`}
                className={`flex h-full w-full cursor-pointer items-start gap-2.5 rounded-lg border px-3 py-2.5 text-left transition-colors ${active ? 'border-primary bg-primary/5' : 'border-border-strong hover:bg-surface-2'} disabled:cursor-not-allowed disabled:opacity-50`}
              >
                <span className={`mt-0.5 inline-flex h-4 w-4 shrink-0 items-center justify-center rounded-full border ${active ? 'border-primary' : 'border-border-strong'}`} aria-hidden="true">
                  {active && <span className="h-2 w-2 rounded-full bg-primary" />}
                </span>
                <span className="min-w-0 pr-6">
                  <span className="flex flex-wrap items-center gap-2 text-sm font-medium">
                    <Icon className="h-4 w-4 text-muted" aria-hidden="true" /> {m.title}
                    {active && <StatusBadge tone="info" label={t('assurance.continuity.destSelected')} />}
                  </span>
                  <span className="mt-1 block text-xs text-muted">{m.body}</span>
                </span>
              </button>
              {m.info && <span className="absolute right-2 top-2"><InfoHint text={m.info} /></span>}
            </div>
          );
        })}
      </div>
      {/* With the extra S3 copy on, backups are not only on the local disk: say so, and keep the locked store / SFTP suggestion. */}
      {!cfg.method && cfg.s3.enabled && (
        <Notice tone="info" size="xs">
          {t('assurance.continuity.destNoneS3', { bucket: cfg.s3.bucket || '—' })} <InfoHint text={t('assurance.continuity.destNoneS3Info')} />
        </Notice>
      )}
      {!cfg.method && !cfg.s3.enabled && <Notice tone="warn" size="xs" role="alert">{t('assurance.continuity.destNone')}</Notice>}
      {cfg.method === 'minio' && (
        <div className="grid grid-cols-1 gap-3 md:grid-cols-3">
          <Field label={t('assurance.continuity.destLockDays')} hint={t('assurance.continuity.destLockDaysHint')}>
            <NumInput value={cfg.pg_lock_days} min={1} max={3650} disabled={ro} onChange={(n) => onChange({ pg_lock_days: n })} />
          </Field>
        </div>
      )}
      {cfg.method === 'sftp' && (
        <div className="space-y-3">
          <div className="grid grid-cols-2 gap-3 md:grid-cols-4">
            <Field label={t('assurance.continuity.sftpHost')} required className="col-span-2"><TextInput value={sftp.host} disabled={ro} onChange={(e) => upSFTP({ host: e.target.value, host_key: '' })} placeholder="backup01.example.com" /></Field>
            <Field label={t('assurance.continuity.sftpPort')}><NumInput value={sftp.port || 22} min={1} max={65535} disabled={ro} onChange={(n) => upSFTP({ port: n, host_key: '' })} /></Field>
            <Field label={t('assurance.continuity.sftpUser')} required><TextInput value={sftp.user} disabled={ro} autoComplete="off" onChange={(e) => upSFTP({ user: e.target.value })} /></Field>
            <Field label={t('assurance.continuity.sftpPath')} hint={t('assurance.continuity.sftpPathHint')} required className="col-span-2"><TextInput value={sftp.path} disabled={ro} onChange={(e) => upSFTP({ path: e.target.value })} placeholder="/srv/backup" /></Field>
            <Field label={t('assurance.continuity.sftpPassword')} hint={passwordSet.password ? t('assurance.alerts.secretKept') : t('assurance.continuity.sftpAuthHint')} className="col-span-2">
              <TextInput type="password" autoComplete="new-password" value={sftp.password || ''} disabled={ro} onChange={(e) => upSFTP({ password: e.target.value })} />
            </Field>
          </div>
          <Field label={t('assurance.continuity.sftpKey')} hint={passwordSet.privateKey ? t('assurance.alerts.secretKept') : t('assurance.continuity.sftpKeyHint')}>
            {ro ? <TextInput disabled value={passwordSet.privateKey ? '••••' : ''} /> : <Textarea value={sftp.private_key || ''} rows={3} mono onChange={(v) => upSFTP({ private_key: v })} placeholder={KEY_PLACEHOLDER} />}
          </Field>
          <div className="space-y-2 border-t border-border pt-3 text-sm">
            <div className="flex flex-wrap items-center gap-3">
              <MetaList
                items={[
                  {
                    label: t('assurance.continuity.sftpHostKey'),
                    value: sftp.host_key ? <code className="text-xs break-all whitespace-normal">{sftp.host_key}</code> : <StatusBadge tone="warn" label={t('assurance.continuity.sftpHostKeyNoneShort')} />,
                    hint: sftp.host_key ? undefined : t('assurance.continuity.sftpHostKeyNone'),
                  },
                ]}
              />
              {!ro && <span className="ml-auto"><Btn size="sm" loading={testing} disabled={!sftp.host || !sftp.user || !sftp.path} onClick={runTest} testId="backup-sftp-test">{t('assurance.continuity.sftpTest')}</Btn></span>}
            </div>
            {test && test.ok && <Notice tone="ok" role="status">{t('assurance.continuity.sftpOk', { where: test.describe || '' })}</Notice>}
            {test && !test.ok && test.fingerprint && (
              <Notice variant="strip" tone={test.host_key_changed ? 'danger' : 'info'} role={test.host_key_changed ? 'alert' : 'status'}>
                <Notice tone={test.host_key_changed ? 'danger' : 'info'}>{test.host_key_changed ? t('assurance.continuity.sftpKeyChanged') : t('assurance.continuity.sftpKeyConfirmAsk')}</Notice>
                <code className="block text-xs break-all">{test.fingerprint}</code>
                <Btn size="sm" variant={test.host_key_changed ? 'danger' : 'secondary'} onClick={() => { upSFTP({ host_key: test.fingerprint || '' }); setTest(null); }} testId="backup-sftp-accept">
                  {t('assurance.continuity.sftpKeyAccept')}
                </Btn>
              </Notice>
            )}
            {test && !test.ok && !test.fingerprint && test.error && <ErrorBox error={test.error} />}
          </div>
        </div>
      )}
      {!keySet && <Notice tone="danger" size="xs" role="alert">{t('assurance.continuity.destNeedsKey')}</Notice>}
    </Card>
  );
}
