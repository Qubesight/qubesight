// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useState } from 'react';
import { useI18n } from '@/i18n';
import { fmtDateTime } from '@/lib/format';
import { useToast } from '@/components/ui/Toast';
import { Card } from '@/components/ui/Card';
import MetaList from '@/components/ui/MetaList';
import Notice from '@/components/ui/Notice';
import StatusBadge from '@/components/ui/StatusBadge';
import { Btn, ErrorBox, Field, TextInput, apiCallRaw } from '../shared';
import type { BackupKeyStatus } from './types';

interface VerifyResult {
  ok: boolean;
  reason?: string;
  detail?: string;
  backup?: string;
  escrow_matches_server?: boolean;
}

/** Backup passphrase: backups are encrypted with a key derived from it; after a disaster the backup location plus the passphrase bring
 *  everything back. */
export default function BackupKeyPanel({ status, canEdit, onChanged }: { status: BackupKeyStatus | null; canEdit: boolean; onChanged: () => void }) {
  const { t } = useI18n();
  const toast = useToast();
  const [open, setOpen] = useState(false);
  const [pass, setPass] = useState('');
  const [confirm, setConfirm] = useState('');
  const [hint, setHint] = useState('');
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  const [verifyOpen, setVerifyOpen] = useState(false);
  const [vpass, setVpass] = useState('');
  const [vbusy, setVbusy] = useState(false);
  const [vres, setVres] = useState<VerifyResult | null>(null);
  // The default passphrase does not count as set: the administrator must choose their own.
  const isDefault = !!status?.default;
  const set = !!status?.set && !isDefault;
  // Test passphrase: does it open the key header of the newest backup at the backup location (what a disaster restore does). Not stored.
  const verify = async () => {
    setVbusy(true);
    setVres(null);
    const r = await apiCallRaw('POST', '/api/v1/assurance/backup/key/verify', { passphrase: vpass });
    setVbusy(false);
    setVpass('');
    if (!r.ok) {
      setVres({ ok: false, reason: 'error', detail: r.json?.detail || r.json?.error || `HTTP ${r.status}` });
      return;
    }
    setVres(r.json as VerifyResult);
  };
  const showForm = canEdit && (!set || open);
  const tooShort = pass.length > 0 && [...pass].length < 12;
  const mismatch = confirm.length > 0 && confirm !== pass;
  const save = async () => {
    setBusy(true);
    setErr('');
    const r = await apiCallRaw('PUT', '/api/v1/assurance/backup/key', { passphrase: pass, confirm, hint });
    setBusy(false);
    if (!r.ok) {
      setErr(r.json?.detail || r.json?.error || `HTTP ${r.status}`);
      return;
    }
    setPass('');
    setConfirm('');
    setHint('');
    setOpen(false);
    toast(t('assurance.continuity.keySaved'), 'success');
    onChanged();
  };
  const vtone = vres ? (vres.ok ? (vres.escrow_matches_server ? 'ok' : 'warn') : 'danger') : 'neutral';
  return (
    <Card variant="setting" heading={t('assurance.continuity.keyTitle')} info={t('assurance.continuity.keyHint')} testId="backup-key-panel">
      <div className="flex flex-wrap items-start gap-x-6 gap-y-2" data-keep-visible data-testid="backup-key-state" data-state={set ? 'set' : isDefault ? 'default' : 'missing'}>
        {set ? (
          <>
            <StatusBadge tone="ok" label={t('assurance.continuity.keySet')} className="mt-1" />
            <MetaList
              items={[
                { label: t('assurance.continuity.keyIdLabel'), value: <span className="font-mono text-xs">{status?.key_id || '—'}</span> },
                { label: t('assurance.continuity.keyCreatedLabel'), value: status?.created_at ? fmtDateTime(status.created_at) : '—' },
                { label: t('assurance.continuity.keyByLabel'), value: status?.created_by || '—' },
                { label: t('assurance.continuity.keyReminder'), value: status?.hint, hidden: !status?.hint },
                { label: t('assurance.continuity.keyRetiredLabel'), value: status?.retired_keys, hint: t('assurance.continuity.keyRetiredHint'), hidden: !status?.retired_keys },
              ]}
            />
            {canEdit && !open && (
              <span className="ml-auto flex gap-2">
                <Btn size="sm" onClick={() => { setVerifyOpen((v) => !v); setVres(null); }} testId="backup-key-verify-open">{t('assurance.continuity.keyVerify')}</Btn>
                <Btn size="sm" onClick={() => setOpen(true)}>{t('assurance.continuity.keyChange')}</Btn>
              </span>
            )}
          </>
        ) : isDefault ? (
          <div className="space-y-2">
            <StatusBadge tone="warn" label={t('assurance.continuity.keyDefault')} />
            <Notice tone="warn" size="xs" role="alert">{t('assurance.continuity.keyDefaultInfo')}</Notice>
          </div>
        ) : (
          <Notice tone="warn" role="alert">{t('assurance.continuity.keyMissing')}</Notice>
        )}
      </div>
      {set && canEdit && verifyOpen && !open && (
        <div className="space-y-2 border-t border-border pt-3" data-testid="backup-key-verify">
          <div className="flex flex-wrap items-end gap-2">
            <div className="min-w-[16rem] flex-1">
              <Field label={t('assurance.continuity.keyPass')} hint={t('assurance.continuity.keyVerifyHint')} required>
                <TextInput type="password" autoComplete="off" value={vpass} onChange={(e) => setVpass(e.target.value)} data-testid="backup-key-verify-pass" />
              </Field>
            </div>
            <Btn loading={vbusy} disabled={!vpass} onClick={verify} testId="backup-key-verify-run">{t('assurance.continuity.keyVerifyRun')}</Btn>
          </div>
          {vres && (
            <div role="status" data-testid="backup-key-verify-result" data-ok={vres.ok ? 'true' : 'false'}>
              <Notice variant="strip" tone={vtone}>
                <Notice tone={vtone}>
                  {vres.ok
                    ? `${t('assurance.continuity.keyVerifyOk', { backup: vres.backup || '' })}${vres.escrow_matches_server ? '' : ` ${t('assurance.continuity.keyVerifyEscrowOld')}`}`
                    : vres.reason === 'wrong_passphrase'
                      ? t('assurance.continuity.keyVerifyWrong')
                      : `${t(`assurance.continuity.keyVerifyFail.${vres.reason === 'no_destination' || vres.reason === 'no_backup' || vres.reason === 'default_key_backup' ? vres.reason : 'unreadable'}`)}${vres.detail ? ` (${vres.detail})` : ''}`}
                </Notice>
              </Notice>
            </div>
          )}
        </div>
      )}
      {showForm && (
        <div className="space-y-3 border-t border-border pt-3">
          {err && <ErrorBox error={err} />}
          <Notice variant="strip" tone="warn" role="alert" testId="backup-key-warn">
            <Notice tone="warn">
              <span className="font-medium">{t('assurance.continuity.keyWarnTitle')}</span> {set ? t('assurance.continuity.keyChangeWarn') : t('assurance.continuity.keyFirstWarn')}
            </Notice>
          </Notice>
          <div className="grid grid-cols-1 gap-3 md:grid-cols-3">
            <Field label={t('assurance.continuity.keyPass')} required hint={tooShort ? t('assurance.continuity.keyTooShort') : t('assurance.continuity.keyPassHint')} hintVisible={tooShort}>
              <TextInput type="password" autoComplete="new-password" value={pass} onChange={(e) => setPass(e.target.value)} data-testid="backup-key-pass" />
            </Field>
            <Field label={t('assurance.continuity.keyConfirm')} required hint={mismatch ? t('assurance.continuity.keyMismatch') : undefined} hintVisible>
              <TextInput type="password" autoComplete="new-password" value={confirm} onChange={(e) => setConfirm(e.target.value)} data-testid="backup-key-confirm" />
            </Field>
            <Field label={t('assurance.continuity.keyHintLabel')} hint={t('assurance.continuity.keyHintHelp')}>
              <TextInput value={hint} maxLength={120} onChange={(e) => setHint(e.target.value)} />
            </Field>
          </div>
          <div className="flex justify-end gap-2">
            {set && <Btn variant="ghost" onClick={() => { setOpen(false); setErr(''); }}>{t('assurance.common.cancel')}</Btn>}
            <Btn variant="primary" loading={busy} disabled={!pass || tooShort || confirm !== pass} onClick={save} testId="backup-key-save">
              {t('assurance.continuity.keySave')}
            </Btn>
          </div>
        </div>
      )}
    </Card>
  );
}
