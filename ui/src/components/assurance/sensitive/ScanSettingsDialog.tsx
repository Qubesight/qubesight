// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useEffect, useRef, useState } from 'react';
import InfoHint from '@/components/ui/InfoHint';
import { useI18n } from '@/i18n';
import { useToast } from '@/components/ui/Toast';
import { Btn, ErrorBox, Field, Modal, NumInput, Toggle, apiCallRaw } from '../shared';
import type { ScanSettings } from './types';
import { errText } from './badges';

/** Global settings of active scanning (schedule, sampling, concurrency). */
export default function ScanSettingsDialog({ open, settings, onClose, onSaved }: { open: boolean; settings: ScanSettings | null; onClose: () => void; onSaved: () => void }) {
  const { t } = useI18n();
  const toast = useToast();
  const [s, setS] = useState<ScanSettings | null>(settings);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  // The form is filled only when the dialog opens: background polling (3-30 s) brings a new settings object that must not overwrite typed values.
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
    const r = await apiCallRaw('PUT', '/api/v1/assurance/sensitive/scan/settings', s);
    setBusy(false);
    if (!r.ok) {
      setErr(errText(r));
      return;
    }
    toast(t('assurance.sensitive.scan.settingsSaved'), 'success');
    onSaved();
    onClose();
  };
  return (
    <Modal
      open={open}
      onClose={onClose}
      title={t('assurance.sensitive.scan.settings')}
      footer={<><Btn onClick={onClose}>{t('assurance.common.cancel')}</Btn><Btn variant="primary" onClick={save} loading={busy}>{t('assurance.common.save')}</Btn></>}
    >
      {err && <ErrorBox error={err} />}
      <div className="grid grid-cols-2 gap-3">
        <div className="col-span-2 flex items-center gap-1"><Toggle checked={s.enabled} onChange={(b) => setS({ ...s, enabled: b })} label={t('assurance.sensitive.scan.sEnabled')} /><InfoHint text={t('assurance.sensitive.scan.settingsHint')} /></div>
        <div className="col-span-2"><Toggle checked={s.content_scan} onChange={(b) => setS({ ...s, content_scan: b })} label={t('assurance.sensitive.scan.sContent')} /></div>
        <Field label={t('assurance.sensitive.scan.sInterval')} hint={t('assurance.sensitive.scan.sIntervalHint')}><NumInput value={s.interval_hours} min={1} max={720} onChange={(n) => setS({ ...s, interval_hours: n })} /></Field>
        <Field label={t('assurance.sensitive.scan.sSample')} hint={t('assurance.sensitive.scan.sSampleHint')}><NumInput value={s.sample_rows} min={10} max={1000} onChange={(n) => setS({ ...s, sample_rows: n })} /></Field>
        <Field label={t('assurance.sensitive.scan.sMaxTables')} hint={t('assurance.sensitive.scan.sMaxTablesHint')}><NumInput value={s.max_tables_content} min={0} max={100000} onChange={(n) => setS({ ...s, max_tables_content: n })} /></Field>
        <Field label={t('assurance.sensitive.scan.sConcurrent')} hint={t('assurance.sensitive.scan.sConcurrentHint')}><NumInput value={s.max_concurrent} min={1} max={8} onChange={(n) => setS({ ...s, max_concurrent: n })} /></Field>
        <Field label={t('assurance.sensitive.scan.sDiscover')} hint={t('assurance.sensitive.scan.sDiscoverHint')}><NumInput value={s.discover_hours} min={1} max={168} onChange={(n) => setS({ ...s, discover_hours: n })} /></Field>
      </div>
      <div className="pt-3 border-t border-border text-sm text-muted leading-relaxed">{t('assurance.sensitive.scan.privacyNote')}</div>
    </Modal>
  );
}
