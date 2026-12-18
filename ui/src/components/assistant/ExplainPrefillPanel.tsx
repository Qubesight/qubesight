// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Settings -> Assistant -> Alert explanations: prepare alert explanations in the background. Off by default and the local model by default;
// hourly cap, queue threshold, recompute threshold and languages bound the cost. Alert readers can read it; only an administrator can
// change it (the server enforces it too).

import React, { useEffect, useState } from 'react';
import { Save } from 'lucide-react';
import { useI18n } from '@/i18n';
import { apiErrorText } from '@/lib/apiError';
import { fetchWithRetry } from '@/lib/api';
import { Card } from '@/components/ui/Card';
import InfoHint from '@/components/ui/InfoHint';
import MetaList from '@/components/ui/MetaList';
import Notice from '@/components/ui/Notice';
import StatusBadge from '@/components/ui/StatusBadge';
import Switch from '@/components/ui/Switch';
import { SkeletonText } from '@/components/ui/Skeleton';
import { Btn, Field, NumInput, Select, useApi } from '@/components/assurance/shared';
import { ruleKindLabel } from '@/components/assurance/alerts/labels';

const EXPLAIN_PREFILL_URL = '/api/v1/assurance/alerts/explain-prefill';

interface ExplainPrefillSettings {
  enabled: boolean;
  engine: 'local' | 'active';
  kinds: string[];
  min_severity: 'low' | 'medium' | 'high' | 'critical';
  max_per_hour: number;
  max_queue: number;
  regrow_pct: number;
  langs: string[];
}

interface PrefillView {
  settings: ExplainPrefillSettings;
  status: { last_run_at?: string; prepared_last_run: number; skipped?: '' | 'cap' | 'queue' | 'no_assistant' | 'disabled'; error?: string };
  prepared_last_hour: number;
  external_active: boolean;
  kinds: string[];
  default_kinds: string[];
}

export default function ExplainPrefillPanel({ canEdit }: { canEdit: boolean }) {
  const { t } = useI18n();
  const api = useApi<PrefillView>(EXPLAIN_PREFILL_URL, 0);
  const v = api.data;
  const [form, setForm] = useState<ExplainPrefillSettings | null>(null);
  const [saving, setSaving] = useState(false);
  const [msg, setMsg] = useState<{ ok: boolean; text: string } | null>(null);

  useEffect(() => {
    if (v?.settings) setForm({ ...v.settings, kinds: v.settings.kinds ?? [], langs: v.settings.langs ?? [] });
  }, [v?.settings?.enabled, v?.settings?.engine, v?.settings?.max_per_hour, v?.settings?.min_severity]); // eslint-disable-line react-hooks/exhaustive-deps

  if (!v || !form) {
    return (
      <Card className="p-4">
        {api.error ? <Notice tone="danger" role="alert">{api.error}</Notice> : <SkeletonText lines={3} />}
      </Card>
    );
  }
  const set = <K extends keyof ExplainPrefillSettings>(k: K, val: ExplainPrefillSettings[K]) => setForm({ ...form, [k]: val });
  const save = async () => {
    setSaving(true);
    setMsg(null);
    try {
      const r = await fetchWithRetry(EXPLAIN_PREFILL_URL, { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(form), maxRetries: 0 });
      setMsg(r.ok ? { ok: true, text: t('assistant.prefill.saved') } : { ok: false, text: apiErrorText(r.error) || `HTTP ${r.status}` });
      void api.reload();
    } finally {
      setSaving(false);
    }
  };
  const langValue = form.langs.length === 0 ? '' : form.langs.join(',');
  const skipped = v.status.skipped && v.status.skipped !== 'disabled' ? v.status.skipped : '';

  return (
    <Card
      variant="setting"
      testId="explain-prefill"
      heading={
        <span className="inline-flex items-center gap-2">
          {t('assistant.prefill.title')}
          <StatusBadge tone={v.settings.enabled ? 'ok' : 'neutral'} label={v.settings.enabled ? t('assistant.prefill.on') : t('assistant.prefill.off')} />
        </span>
      }
      info={t('assistant.prefill.hint')}
      footer={
        canEdit ? (
          <Btn variant="primary" onClick={() => void save()} loading={saving} testId="explain-prefill-save">
            <Save className="h-3.5 w-3.5" /> {t('common.save')}
          </Btn>
        ) : undefined
      }
    >
      {v.settings.enabled && (
        <MetaList
          testId="explain-prefill-status"
          items={[
            { label: t('assistant.prefill.preparedLastHour'), value: <span className="tabular-nums">{v.prepared_last_hour}</span> },
            {
              label: t('assistant.prefill.lastRound'),
              value: skipped ? <StatusBadge tone={skipped === 'cap' ? 'neutral' : 'warn'} label={t(`assistant.prefill.skipped.${skipped}`)} /> : null,
              hidden: !skipped,
            },
          ]}
        />
      )}
      {canEdit && (
        <>
          <Switch checked={form.enabled} onChange={(b) => set('enabled', b)} label={t('assistant.prefill.enabled')} showLabel />
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2 xl:grid-cols-4">
            <Field label={t('assistant.prefill.engine')} info={t('assistant.prefill.engineHint')} className="sm:col-span-2">
              <Select
                value={form.engine}
                onChange={(e) => set('engine', e as 'local' | 'active')}
                options={[{ value: 'local', label: t('assistant.prefill.engineLocal') }, ...(v.external_active || form.engine === 'active' ? [{ value: 'active', label: t('assistant.prefill.engineActive') }] : [])]}
              />
            </Field>
            <Field label={t('assistant.prefill.minSeverity')}>
              <Select
                value={form.min_severity}
                onChange={(e) => set('min_severity', e as ExplainPrefillSettings['min_severity'])}
                options={['low', 'medium', 'high', 'critical'].map((s) => ({ value: s, label: t(`assurance.severity.${s}`) }))}
              />
            </Field>
            <Field label={t('assistant.prefill.langs')}>
              <Select
                value={langValue}
                onChange={(e) => set('langs', e ? e.split(',') : [])}
                options={[{ value: '', label: t('assistant.prefill.langsDefault') }, { value: 'tr', label: t('assistant.prefill.langTr') }, { value: 'en', label: t('assistant.prefill.langEn') }, { value: 'tr,en', label: t('assistant.prefill.langBoth') }]}
              />
            </Field>
            <Field label={t('assistant.prefill.maxPerHour')}>
              <NumInput value={form.max_per_hour} onChange={(n) => set('max_per_hour', n)} min={1} max={120} />
            </Field>
            <Field label={t('assistant.prefill.maxQueue')} info={t('assistant.prefill.maxQueueHint')}>
              <NumInput value={form.max_queue} onChange={(n) => set('max_queue', n)} min={0} max={24} />
            </Field>
            <Field label={t('assistant.prefill.regrow')} info={t('assistant.prefill.regrowHint')}>
              <NumInput value={form.regrow_pct} onChange={(n) => set('regrow_pct', n)} min={10} max={1000} step={10} />
            </Field>
            <Field label={t('assistant.prefill.kinds')} info={t('assistant.prefill.kindsHint')}>
              <select
                multiple
                size={3}
                value={form.kinds}
                data-testid="explain-prefill-kinds"
                aria-label={t('assistant.prefill.kinds')}
                onChange={(e) => set('kinds', Array.from(e.target.selectedOptions).map((o) => o.value))}
                className="w-full rounded-md border border-border-strong bg-background px-2 text-xs text-foreground focus:outline-none focus:ring-2 focus:ring-primary/40"
              >
                {v.kinds.map((k) => (
                  <option key={k} value={k} title={k}>
                    {ruleKindLabel(k)}
                  </option>
                ))}
              </select>
              {form.kinds.length === 0 && (
                <span className="inline-flex items-center gap-1 text-xs text-muted">
                  {t('assistant.prefill.kindsDefault')}
                  <InfoHint text={v.default_kinds.map((k) => ruleKindLabel(k)).join(', ')} />
                </span>
              )}
            </Field>
          </div>
        </>
      )}
      {msg && (
        <Notice tone={msg.ok ? 'ok' : 'danger'} role="status">
          {msg.text}
        </Notice>
      )}
    </Card>
  );
}
