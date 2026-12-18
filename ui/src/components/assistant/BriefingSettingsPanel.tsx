// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Settings -> Assistant -> Morning briefing: on/off, time (display time zone), "Generate now" and the state of the latest briefing.
// Changing it is admin-only (the server enforces it too); every role that sees the tab can read the state and open the briefing.

import React, { useEffect, useState } from 'react';
import { Eye, RefreshCw, Save } from 'lucide-react';
import { noticeText, type UiNotice } from '@/lib/notice';
import { useI18n } from '@/i18n';
import { fetchWithRetry } from '@/lib/api';
import { apiErrorText } from '@/lib/apiError';
import { fmtDateTime } from '@/lib/format';
import { BRIEFING_URL, pickLang, type Briefing, type BriefingSettings } from '@/lib/briefing';
import { Card } from '@/components/ui/Card';
import MetaList from '@/components/ui/MetaList';
import Notice from '@/components/ui/Notice';
import StatusBadge from '@/components/ui/StatusBadge';
import { SkeletonText } from '@/components/ui/Skeleton';
import Switch from '@/components/ui/Switch';
import { Btn, Field, TextInput, useApi } from '@/components/assurance/shared';
import BriefingModal from '@/components/assistant/BriefingModal';

export default function BriefingSettingsPanel({ canEdit }: { canEdit: boolean }) {
  const { t, locale } = useI18n();
  const api = useApi<Briefing>(BRIEFING_URL, 0);
  const b = api.data;
  const [enabled, setEnabled] = useState(true);
  const [time, setTime] = useState('06:00');
  const [saving, setSaving] = useState(false);
  // "Generate now": the button stays loading from the click until the server really reports that generation runs (or failed), not for a fixed time.
  const [starting, setStarting] = useState(false);
  const [notice, setNotice] = useState<UiNotice | null>(null);
  const [show, setShow] = useState(false);

  useEffect(() => {
    if (b?.settings) {
      setEnabled(b.settings.enabled);
      setTime(b.settings.time);
    }
  }, [b?.settings?.enabled, b?.settings?.time]); // eslint-disable-line react-hooks/exhaustive-deps

  useEffect(() => {
    if (!b?.generating) return undefined;
    const id = window.setInterval(() => void api.reload(), 5000);
    return () => window.clearInterval(id);
  }, [b?.generating]); // eslint-disable-line react-hooks/exhaustive-deps

  const save = async () => {
    setSaving(true);
    setNotice(null);
    try {
      const r = await fetchWithRetry<BriefingSettings>(`${BRIEFING_URL}/settings`, {
        method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ enabled, time: time.trim() }), maxRetries: 0,
      });
      setNotice(r.ok ? { ok: true, key: 'briefing.settings.saved' } : { ok: false, text: apiErrorText(r.error) || `HTTP ${r.status}` });
      void api.reload();
    } finally {
      setSaving(false);
    }
  };
  const generate = async () => {
    setNotice(null);
    setStarting(true);
    try {
      const r = await fetchWithRetry(`${BRIEFING_URL}/generate`, { method: 'POST', maxRetries: 0 });
      setNotice(r.ok ? { ok: true, key: 'briefing.settings.started' } : { ok: false, text: apiErrorText(r.error) || `HTTP ${r.status}` });
      await api.reload();
    } finally {
      setStarting(false);
    }
  };

  if (!b) {
    return (
      <Card className="p-4" testId="briefing-settings">
        {api.error ? <Notice tone="danger" role="alert">{api.error}</Notice> : <SkeletonText lines={3} />}
      </Card>
    );
  }
  const ready = b?.status === 'ready';
  const writer = b?.source === 'external' ? b.llm?.provider ?? '' : b?.source === 'local' ? t('briefing.sourceLocal') : t('briefing.sourceTemplate');
  const preview = ready ? (
    <Btn onClick={() => setShow(true)} testId="briefing-preview">
      <Eye className="h-3.5 w-3.5" /> {t('briefing.title')}
    </Btn>
  ) : null;

  return (
    <Card
      variant="setting"
      testId="briefing-settings"
      heading={
        <span className="inline-flex items-center gap-2">
          {t('briefing.settings.title')}
          <StatusBadge tone={b?.settings.enabled ? 'ok' : 'neutral'} label={b?.settings.enabled ? t('briefing.settings.on') : t('briefing.settings.off')} />
          {b?.generating && <StatusBadge tone="running" label={t('briefing.generating')} />}
        </span>
      }
      info={t('briefing.settings.intro')}
      footer={
        canEdit ? (
          <>
            {preview}
            <Btn onClick={() => void generate()} loading={starting} disabled={!!b?.generating || starting} testId="briefing-generate-now">
              <RefreshCw className="h-3.5 w-3.5" /> {t('briefing.generateNow')}
            </Btn>
            <Btn variant="primary" onClick={() => void save()} loading={saving} testId="briefing-save">
              <Save className="h-3.5 w-3.5" /> {t('common.save')}
            </Btn>
          </>
        ) : preview
      }
    >
      <MetaList
        items={[
          { label: t('briefing.settings.time'), value: b?.settings.time, hint: t('briefing.settings.timeHint') },
          { label: t('briefing.settings.last'), value: ready && b?.generated_at ? <span data-testid="briefing-last">{fmtDateTime(b.generated_at)}</span> : null },
          { label: t('briefing.settings.source'), value: ready && b?.generated_at ? writer : null },
          { label: t('briefing.settings.model'), value: b?.llm?.model, hidden: !(ready && b?.source === 'external' && b.llm?.model) },
        ]}
      />
      {b?.fallback && (
        <Notice tone="warn" role="status">
          {t('briefing.settings.fallback', { why: pickLang(locale, b.fallback, b.fallback_en) })}
        </Notice>
      )}
      {b?.last_error && (
        <Notice tone="danger" role="alert">
          {t('briefing.lastError', { err: pickLang(locale, b.last_error, b.last_error_en) })}
        </Notice>
      )}
      {canEdit && (
        <div className="flex flex-wrap items-end gap-x-8 gap-y-3 border-t border-border pt-3">
          <Switch checked={enabled} onChange={setEnabled} label={t('briefing.settings.enabled')} showLabel testId="briefing-enabled" className="pb-2" />
          <Field label={t('briefing.settings.time')} hint={t('briefing.settings.timeHint')} className="w-40">
            <TextInput value={time} onChange={(e) => setTime(e.target.value)} placeholder="06:00" maxLength={5} data-testid="briefing-time" />
          </Field>
        </div>
      )}
      {notice && (
        <Notice tone={notice.ok ? 'ok' : 'danger'} role="status">
          {noticeText(t, notice)}
        </Notice>
      )}
      {show && <BriefingModal onClose={() => { setShow(false); void api.reload(); }} />}
    </Card>
  );
}
