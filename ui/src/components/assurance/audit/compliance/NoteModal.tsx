// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Reviewer note: free text per run + control ("reviewed by X on DATE: TEXT"). It does not change the computed status and is not part of the PDF.

import React, { useEffect, useState } from 'react';
import { useI18n } from '@/i18n';
import { useToast } from '@/components/ui/Toast';
import InfoHint from '@/components/ui/InfoHint';
import { Btn, ErrorBox, Modal, Textarea, apiCall } from '../../shared';
import { BASE, type RunNote } from './types';

export default function NoteModal({
  open,
  onClose,
  runId,
  framework,
  control,
  label,
  current,
  onSaved,
}: {
  open: boolean;
  onClose: () => void;
  runId: number;
  framework: string;
  control: string;
  label: string;
  current?: RunNote;
  onSaved: () => void;
}) {
  const { t } = useI18n();
  const toast = useToast();
  const [text, setText] = useState('');
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  useEffect(() => {
    if (open) {
      setText(current?.note || '');
      setErr('');
    }
  }, [open, current]);
  const save = async (value: string) => {
    setBusy(true);
    const r = await apiCall('POST', `${BASE}/runs/${runId}/notes`, { framework, control, note: value });
    setBusy(false);
    if (!r.ok) {
      setErr(r.error);
      return;
    }
    toast(t('compliance.note.saved'), 'success');
    onSaved();
    onClose();
  };
  return (
    <Modal
      open={open}
      onClose={onClose}
      title={
        <span className="inline-flex items-center gap-1">
          {t('compliance.note.title')}: <span className="font-mono">{label}</span>
          <InfoHint text={t('compliance.note.info')} />
        </span>
      }
      footer={
        <>
          {current && (
            <Btn variant="ghost" onClick={() => save('')} disabled={busy}>
              {t('compliance.note.clear')}
            </Btn>
          )}
          <Btn onClick={onClose}>{t('compliance.hist.cancel')}</Btn>
          <Btn variant="primary" onClick={() => save(text)} loading={busy} disabled={!text.trim()} testId="compliance-note-save">
            {t('compliance.note.save')}
          </Btn>
        </>
      }
    >
      <Textarea value={text} onChange={setText} rows={4} placeholder={t('compliance.note.ph')} />
      {err && <ErrorBox error={err} />}
    </Modal>
  );
}
