// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useEffect, useRef, useState } from 'react';
import InfoHint from '@/components/ui/InfoHint';
import { useI18n } from '@/i18n';
import { useToast } from '@/components/ui/Toast';
import { Btn, ErrorBox, Field, Modal, NumInput, Toggle, apiCallRaw } from '../shared';
import type { LogMineSettings } from './types';
import { errText } from './badges';

/** Settings of sensitive-data discovery from logs (schedule, window, budgets). */
export default function LogSettingsDialog({ open, settings, onClose, onSaved }: { open: boolean; settings: LogMineSettings | null; onClose: () => void; onSaved: (saved: LogMineSettings) => void }) {
  const { t } = useI18n();
  const toast = useToast();
  const [s, setS] = useState<LogMineSettings | null>(settings);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  // The form is filled only when the dialog opens: background polling brings a new settings object that must not overwrite typed values.
  const latest = useRef(settings);
  latest.current = settings;
  useEffect(() => {
    if (open) {
      setS(latest.current);
      setErr('');
    }
  }, [open]);
  if (!s) return null;
  const save = async () => {
    setBusy(true);
    setErr('');
    const r = await apiCallRaw('PUT', '/api/v1/assurance/sensitive/log/settings', s);
    setBusy(false);
    if (!r.ok) {
      setErr(errText(r));
      return;
    }
    toast(t('assurance.sensitive.log.settingsSaved'), 'success');
    onSaved(r.json as LogMineSettings);
    onClose();
  };
  return (
    <Modal
      open={open}
      onClose={onClose}
      title={t('assurance.sensitive.log.settings')}
      footer={<><Btn onClick={onClose}>{t('assurance.common.cancel')}</Btn><Btn variant="primary" onClick={save} loading={busy}>{t('assurance.common.save')}</Btn></>}
    >
      {err && <ErrorBox error={err} />}
      <div className="grid grid-cols-2 gap-3">
        <div className="col-span-2 flex items-center gap-1"><Toggle checked={s.enabled} onChange={(b) => setS({ ...s, enabled: b })} label={t('assurance.sensitive.log.sEnabled')} /><InfoHint text={t('assurance.sensitive.log.settingsHint')} /></div>
        <Field label={t('assurance.sensitive.log.sInterval')} hint={t('assurance.sensitive.log.sIntervalHint')}><NumInput value={s.interval_hours} min={1} max={168} onChange={(n) => setS({ ...s, interval_hours: n })} /></Field>
        <Field label={t('assurance.sensitive.log.sWindow')} hint={t('assurance.sensitive.log.sWindowHint')}><NumInput value={s.window_days} min={1} max={3650} onChange={(n) => setS({ ...s, window_days: n })} /></Field>
        <Field label={t('assurance.sensitive.log.sMaxRows')} hint={t('assurance.sensitive.log.sMaxRowsHint')}><NumInput value={s.max_rows} min={100000} max={500000000} step={100000} onChange={(n) => setS({ ...s, max_rows: n })} /></Field>
        <Field label={t('assurance.sensitive.log.sSamples')} hint={t('assurance.sensitive.log.sSamplesHint')}><NumInput value={s.samples_per_object} min={8} max={256} onChange={(n) => setS({ ...s, samples_per_object: n })} /></Field>
        <Field label={t('assurance.sensitive.log.sMaxObjects')} hint={t('assurance.sensitive.log.sMaxObjectsHint')}><NumInput value={s.max_objects} min={100} max={100000} step={100} onChange={(n) => setS({ ...s, max_objects: n })} /></Field>
      </div>
      <div className="pt-3 border-t border-border text-sm text-muted leading-relaxed">{t('assurance.sensitive.log.privacyNote')}</div>
    </Modal>
  );
}
