// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Notification language: alert and test notifications (email, Slack, Teams, PagerDuty, webhook, syslog text) and report deliveries
// (email + PDF) are written in this language. It is independent of the interface language because recipients may never open QubeSight.
// Every role that sees the tab reads it; only an administrator changes it (the server enforces the same rule).

import React, { useEffect, useState } from 'react';
import { Save } from 'lucide-react';
import { useI18n } from '@/i18n';
import { fetchWithRetry } from '@/lib/api';
import { apiErrorText } from '@/lib/apiError';
import { fmtDateTime } from '@/lib/format';
import AdminOnlyNote from '@/components/ui/AdminOnlyNote';
import { Card } from '@/components/ui/Card';
import Notice from '@/components/ui/Notice';
import { Btn, Field, Select } from '../shared';

type NotifyLanguage = { language: 'tr' | 'en'; updated_at?: string; updated_by?: string };

const URL = '/api/v1/assurance/notifications/language';

export default function NotifyLanguageCard({ canEdit }: { canEdit: boolean }) {
  const { t } = useI18n();
  const [saved, setSaved] = useState<NotifyLanguage | null>(null);
  const [value, setValue] = useState<'tr' | 'en'>('tr');
  const [saving, setSaving] = useState(false);
  const [notice, setNotice] = useState<{ ok: boolean; text: string } | null>(null);

  useEffect(() => {
    void fetchWithRetry<NotifyLanguage>(URL, { bypassCache: true, maxRetries: 0 }).then((r) => {
      if (r.ok && r.data) {
        setSaved(r.data);
        setValue(r.data.language === 'en' ? 'en' : 'tr');
      } else {
        setNotice({ ok: false, text: apiErrorText(r.error) || t('assurance.notifyLang.fetchFailed') });
      }
    });
  }, []); // eslint-disable-line react-hooks/exhaustive-deps

  const save = async () => {
    setSaving(true);
    setNotice(null);
    try {
      const r = await fetchWithRetry<NotifyLanguage>(URL, {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ language: value }),
        maxRetries: 0,
      });
      if (!r.ok || !r.data) {
        setNotice({ ok: false, text: apiErrorText(r.error) || t('assurance.notifyLang.saveFailed') });
        return;
      }
      setSaved(r.data);
      setNotice({ ok: true, text: t('assurance.notifyLang.saved') });
    } finally {
      setSaving(false);
    }
  };

  const dirty = saved !== null && value !== saved.language;
  // The mail sub-view's one primary action is the mail server's Save; this card saves with a secondary button.
  return (
    <Card
      variant="setting"
      testId="notify-language-card"
      heading={t('assurance.notifyLang.title')}
      info={t('assurance.notifyLang.description')}
      footer={
        canEdit ? (
          <Btn onClick={() => void save()} loading={saving} disabled={!dirty} testId="notify-language-save">
            <Save className="w-3.5 h-3.5" /> {t('common.save')}
          </Btn>
        ) : (
          <AdminOnlyNote />
        )
      }
    >
      <Field label={t('assurance.notifyLang.label')} hint={t('assurance.notifyLang.hint')}>
        <Select
          value={value}
          disabled={!canEdit || saved === null}
          onChange={(v) => setValue(v === 'en' ? 'en' : 'tr')}
          options={[
            { value: 'tr', label: t('assurance.notifyLang.tr') },
            { value: 'en', label: t('assurance.notifyLang.en') },
          ]}
        />
      </Field>
      {saved?.updated_at && <p className="text-xs text-muted">{t('assurance.notifyLang.lastChange', { by: saved.updated_by || '—', at: fmtDateTime(saved.updated_at) })}</p>}
      {notice && (
        <Notice tone={notice.ok ? 'ok' : 'danger'} role="status" size="xs">
          {notice.text}
        </Notice>
      )}
    </Card>
  );
}
