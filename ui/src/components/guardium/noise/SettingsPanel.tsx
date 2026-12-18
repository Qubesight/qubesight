// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useEffect, useState } from 'react';
import { useI18n } from '@/i18n';
import InfoHint from '@/components/ui/InfoHint';
import Button from '@/components/ui/Button';
import Notice from '@/components/ui/Notice';
import { Card } from '@/components/ui/Card';
import { ErrorBox, Field, NumInput, Select, TextInput, Toggle, apiCall } from '@/components/assurance/shared';
import type { IgnoreOverview, IgnoreSettings } from './types';

// Guardium part of the noise settings dialog: the feature switch, the Guardium policy the ignore rule is written to, ignore levels (action
// names), durations and safety brakes. Only an administrator saves.

export default function SettingsPanel({ overview, canEdit, onSaved }: { overview: IgnoreOverview; canEdit: boolean; onSaved: () => void }) {
  const { t, locale } = useI18n();
  const [s, setS] = useState<IgnoreSettings>(overview.settings);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState('');
  const [saved, setSaved] = useState(false);

  // Re-sync the form when the server sends new settings (after a save).
  useEffect(() => { setS(overview.settings); }, [overview.settings]);

  const set = <K extends keyof IgnoreSettings>(k: K, v: IgnoreSettings[K]) => { setSaved(false); setS((p) => ({ ...p, [k]: v })); };
  const policies = overview.policies || [];
  const policyOptions = [
    { value: '', label: t('noise.settings.policyNone') },
    ...policies.map((p) => ({ value: p.name, label: `${p.name}${p.installed ? ` — ${t('noise.settings.installedOn', { hosts: p.appliances.join(', ') })}` : ''}` })),
  ];
  if (s.policy_name && !policies.some((p) => p.name === s.policy_name)) policyOptions.push({ value: s.policy_name, label: s.policy_name });

  const save = async () => {
    setSaving(true);
    setError('');
    // Send only the Guardium fields: the QubeSight/burst fields are saved by their own card in the same dialog (the server overwrites stored fields).
    const body = Object.fromEntries(Object.entries(s).filter(([k]) => !k.startsWith('qs_') && !k.startsWith('burst_') && k !== 'default_targets'));
    const r = await apiCall<{ settings: IgnoreSettings }>('PUT', '/api/v1/noise/settings', body);
    setSaving(false);
    if (!r.ok) { setError(r.error); return; }
    setSaved(true);
    onSaved();
  };

  return (
    <Card
      variant="setting"
      heading={t('noise.settings.guardiumTitle')}
      testId="noise-settings"
      footer={
        <>
          {saved && <Notice tone="ok" size="xs" role="status" testId="noise-settings-saved">{t('noise.settings.saved')}</Notice>}
          {!canEdit && <span className="text-xs text-muted">{t('noise.settings.adminOnly')}</span>}
          {/* The QubeSight card above holds the dialog's primary save; this one is secondary (one filled button per dialog). */}
          <Button size="sm" onClick={() => void save()} loading={saving} disabled={!canEdit} data-testid="noise-settings-save">{t('noise.settings.save')}</Button>
        </>
      }
    >
      {error && <ErrorBox error={error} />}
      <div className="grid gap-4 md:grid-cols-2">
        <div className="space-y-3">
          <div className="flex items-center gap-1.5">
            <Toggle checked={s.enabled} onChange={(v) => set('enabled', v)} disabled={!canEdit} label={<span className="font-semibold">{t('noise.settings.enabled')}</span>} />
            <InfoHint text={t('noise.settings.enabledHelp')} label={t('noise.settings.enabled')} />
          </div>
          <Field label={t('noise.settings.policy')} hint={t('noise.settings.policyHelp')}>
            <Select value={s.policy_name} onChange={(v) => set('policy_name', v)} options={policyOptions} disabled={!canEdit} />
          </Field>
          <Field label={t('noise.settings.defaultMode')} hint={t('noise.settings.defaultModeHelp')}>
            <Select value={s.default_mode} onChange={(v) => set('default_mode', v)} disabled={!canEdit}
              options={overview.modes.map((m) => ({ value: m.mode, label: locale === 'en' ? m.label.en : m.label.tr }))} />
          </Field>
          {overview.modes.map((m) => (
            <Field key={m.mode} label={t('noise.settings.actionName', { mode: locale === 'en' ? m.label.en : m.label.tr })} hint={t('noise.settings.actionNameHelp')}>
              <TextInput value={s.action_names?.[m.mode] ?? m.default_action} onChange={(e) => set('action_names', { ...s.action_names, [m.mode]: e.target.value })} disabled={!canEdit} />
            </Field>
          ))}
          <Field label={t('noise.settings.groupPrefix')} hint={t('noise.settings.groupPrefixHelp')}>
            <TextInput value={s.group_prefix} onChange={(e) => set('group_prefix', e.target.value)} disabled={!canEdit} />
          </Field>
          <Field label={t('noise.settings.publicUrl')} hint={t('noise.settings.publicUrlHelp')}>
            <TextInput value={s.public_url || ''} onChange={(e) => set('public_url', e.target.value)} disabled={!canEdit} placeholder="https://qubesight.example.com" data-testid="noise-public-url" />
          </Field>
        </div>
        <div className="space-y-3">
          <div className="grid grid-cols-2 gap-3">
            <Field label={t('noise.settings.ttl')} hint={t('noise.settings.ttlHelp')}><NumInput value={s.default_ttl_days} min={0} max={3650} onChange={(v) => set('default_ttl_days', v)} disabled={!canEdit} /></Field>
            <Field label={t('noise.settings.tokenTtl')} hint={t('noise.settings.tokenTtlHelp')}><NumInput value={s.token_ttl_hours} min={1} max={720} onChange={(v) => set('token_ttl_hours', v)} disabled={!canEdit} /></Field>
            <Field label={t('noise.settings.snooze')} hint={t('noise.settings.snoozeHelp')}><NumInput value={s.snooze_days} min={1} max={365} onChange={(v) => set('snooze_days', v)} disabled={!canEdit} /></Field>
            <Field label={t('noise.settings.maxPerHour')} hint={t('noise.settings.maxPerHourHelp')}><NumInput value={s.max_applies_per_hour} min={1} max={120} onChange={(v) => set('max_applies_per_hour', v)} disabled={!canEdit} /></Field>
          </div>
          <Field label={t('noise.settings.protected')} hint={t('noise.settings.protectedHelp')}>
            <TextInput value={s.protected_users_regex} onChange={(e) => set('protected_users_regex', e.target.value)} disabled={!canEdit} className="font-mono text-xs" />
          </Field>
          <div className="space-y-2">
            <Toggle checked={s.block_on_violations} onChange={(v) => set('block_on_violations', v)} disabled={!canEdit} label={t('noise.settings.blockViolations')} />
            <Toggle checked={s.block_on_sensitive} onChange={(v) => set('block_on_sensitive', v)} disabled={!canEdit} label={t('noise.settings.blockSensitive')} />
            {/* The mail link always requires a sign-in (no unauthenticated action): information, not an option. */}
            <p className="flex items-center gap-1 text-xs text-muted">
              {t('noise.settings.requireLogin')}
              <InfoHint text={t('noise.settings.requireLoginHelp')} label={t('noise.settings.requireLogin')} />
            </p>
          </div>
        </div>
      </div>
    </Card>
  );
}

