// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useEffect, useState } from 'react';
import { RefreshCw, Save, X } from 'lucide-react';
import { useI18n } from '@/i18n';
import Button from '@/components/ui/Button';
import { Card } from '@/components/ui/Card';
import Notice from '@/components/ui/Notice';
import { useToast } from '@/components/ui/Toast';
import { useConfirm } from '@/components/ui/ConfirmModal';
import { apiErrorText } from '@/lib/apiError';

/** Word the administrator must type before saving: a faulty configuration can stop all log intake. */
const CONFIRM_WORD = 'vector';

/** Raw Vector configuration editor (administrators only; the server accepts a write only from an administrator). */
export default function VectorConfigEditor() {
  const { t } = useI18n();
  const toast = useToast();
  const [ask, confirmEl] = useConfirm();
  const [config, setConfig] = useState<string>('');
  const [loading, setLoading] = useState(false);
  const [saving, setSaving] = useState(false);
  const [open, setOpen] = useState(false);
  // When the file could not be read an empty box must not look like the real configuration; saving stays off so the empty text
  // never overwrites the real file.
  const [loadError, setLoadError] = useState('');

  const fetchConfig = async () => {
    setLoading(true);
    setLoadError('');
    try {
      const res = await fetch('/api/v1/system/vector-config', { signal: AbortSignal.timeout(10000) });
      if (res.ok) {
        const data = await res.json();
        setConfig(data.config || '');
      } else {
        // A JSON body carries the explanation in the selected language (error / error_en ...); plain text is shown as is.
        const detail = apiErrorText(await res.text().catch(() => ''));
        setConfig('');
        setLoadError(`${t('i18nExtra.vector.loadFailed')}${detail ? `: ${String(detail).slice(0, 200)}` : ''}`);
      }
    } catch {
      setConfig('');
      setLoadError(t('i18nExtra.vector.loadFailed'));
    } finally {
      setLoading(false);
    }
  };

  const saveConfig = async () => {
    const ok = await ask({
      title: t('i18nExtra.vector.confirmTitle'),
      body: t('i18nExtra.vector.confirmBody'),
      confirmLabel: t('i18nExtra.vector.save'),
      requireText: CONFIRM_WORD,
    });
    if (!ok) return;
    setSaving(true);
    try {
      const res = await fetch('/api/v1/system/vector-config', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ config }),
        signal: AbortSignal.timeout(15000),
      });
      toast(res.ok ? t('i18nExtra.vector.saved') : t('i18nExtra.vector.saveFailed'), res.ok ? 'success' : 'error');
    } catch {
      toast(t('i18nExtra.vector.saveError'), 'error');
    } finally {
      setSaving(false);
    }
  };

  useEffect(() => {
    if (open) void fetchConfig();
    // Load once each time the editor opens; Reload re-reads on demand.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open]);

  if (!open) {
    return (
      <Button variant="secondary" size="md" onClick={() => setOpen(true)} data-testid="vector-config-open">
        {t('i18nExtra.vector.open')}
      </Button>
    );
  }

  return (
    <Card
      variant="setting"
      heading={t('i18nExtra.vector.title')}
      info={t('i18nExtra.vector.help')}
      testId="vector-config-editor"
      footer={
        <>
          <Button variant="ghost" size="sm" icon={<RefreshCw className={`h-3.5 w-3.5 ${loading ? 'animate-spin' : ''}`} />} onClick={() => void fetchConfig()} disabled={loading}>
            {t('i18nExtra.vector.reload')}
          </Button>
          <Button variant="ghost" size="sm" icon={<X className="h-3.5 w-3.5" />} onClick={() => setOpen(false)}>
            {t('i18nExtra.vector.close')}
          </Button>
          <span className="flex-1" />
          <Button variant="primary" size="sm" icon={<Save className="h-3.5 w-3.5" />} onClick={() => void saveConfig()} disabled={saving || loading || !!loadError}>
            {saving ? t('i18nExtra.vector.saving') : t('i18nExtra.vector.save')}
          </Button>
        </>
      }
    >
      <Notice tone="warn" testId="vector-restart-warning">{t('i18nExtra.vector.restartWarning')}</Notice>
      {loadError && <Notice tone="danger" role="alert">{loadError}</Notice>}
      <textarea
        value={config}
        onChange={(e) => setConfig(e.target.value)}
        aria-label={t('i18nExtra.vector.title')}
        className="h-[400px] w-full rounded-md border border-border-strong bg-background p-3 font-mono text-sm text-foreground focus:border-primary focus:outline-none"
        spellCheck="false"
      />
      {confirmEl}
    </Card>
  );
}
