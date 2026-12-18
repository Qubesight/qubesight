// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Data-source bar of the entitlement inventory: one toolbar row (data source, its state, CSV, Settings, Read now) and, once the source
// has been read, the counts of the last run as KPI tiles. The tabs sit below it.

import React, { useState } from 'react';
import { Download, Play, Settings2 } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useToast } from '@/components/ui/Toast';
import Button from '@/components/ui/Button';
import InfoHint from '@/components/ui/InfoHint';
import { Kpi, KpiRow } from '@/components/ui/Kpi';
import Notice, { worstTone } from '@/components/ui/Notice';
import StatusBadge, { statusTone } from '@/components/ui/StatusBadge';
import Toolbar from '@/components/ui/Toolbar';
import { BtnLink, Field, Modal, NumInput, Select, TextInput, Toggle, apiCall, fmtNum, fmtRelative, fmtTime, qs, useLoc } from '../shared';
import { ENGINE_LABEL, ENT_API, type EntSettings, type EntTarget } from './types';

export function TargetBar({
  targets, target, onTarget, canEdit, exportHref, onChanged,
}: {
  targets: EntTarget[]; target: EntTarget | undefined; onTarget: (id: string) => void; canEdit: boolean; exportHref: string | null; onChanged: () => void;
}) {
  const { t } = useI18n();
  const loc = useLoc();
  const toast = useToast();
  const [busy, setBusy] = useState(false);
  const [edit, setEdit] = useState<EntSettings | null>(null);
  const s = target?.settings;
  const run = target?.last_run;
  const running = !!s?.running || run?.status === 'running';

  const start = async () => {
    if (!target) return;
    setBusy(true);
    const r = await apiCall('POST', `${ENT_API}/targets/${encodeURIComponent(target.id)}/run`);
    setBusy(false);
    if (!r.ok) { toast(r.error, 'error'); return; }
    toast(t('entitlements.started'), 'success');
    onChanged();
  };

  const opts = targets.map((x) => {
    const engine = ENGINE_LABEL[x.engine] || x.engine;
    const state = !x.supported ? t('entitlements.unsupported') : x.settings.enabled ? '' : t('entitlements.disabled');
    return { value: x.id, label: state ? t('entitlements.optState', { name: x.name, engine, state }) : t('entitlements.optLabel', { name: x.name, engine }) };
  });

  const stateBadge = !target ? null : !target.supported ? <StatusBadge tone="neutral" label={t('entitlements.unsupported')} />
    : !target.has_credentials ? <StatusBadge tone="warn" label={t('entitlements.noCreds')} />
      : s?.enabled ? <StatusBadge tone="ok" label={t('entitlements.enabled')} /> : <StatusBadge tone="neutral" label={t('entitlements.disabled')} />;
  const runBadge = running ? <StatusBadge tone="running" label={t('entitlements.running')} />
    : run ? <StatusBadge tone={statusTone(run.status)} label={t(`entitlements.status.${run.status}`)} /> : <StatusBadge tone="neutral" label={t('entitlements.never')} />;

  const failed = !!target && s?.last_state === 'failed' && !!(s.last_error || s.last_error_en);
  const truncated = !!run?.truncated?.length;
  const warnings = run?.warnings?.length ? run.warnings : null;

  return (
    <div className="shrink-0 space-y-3" data-testid="ent-target-bar">
      <Toolbar
        testId="ent-target-toolbar"
        meta={(!run || run.status === 'failed') && s?.enabled && s.next_run_at ? t('entitlements.nextSub', { t: fmtTime(s.next_run_at) }) : undefined}
        filters={
          <>
            <Select value={target?.id || ''} onChange={onTarget} options={opts} ariaLabel={t('entitlements.target')} className="!w-auto max-w-md" testId="ent-target" />
            {target && <InfoHint title={t('entitlements.hint')} text={loc(target.hint)} testId="ent-hint" />}
            <span className="inline-flex items-center gap-1.5" aria-label={t('entitlements.targetState')}>
              {stateBadge}
              {target && runBadge}
              {run?.unchanged && !running && <StatusBadge tone="neutral" dot={false} label={t('entitlements.unchanged')} />}
            </span>
          </>
        }
        actions={
          <>
            {exportHref && (
              <BtnLink href={exportHref} download testId="ent-csv"><Download className="h-3.5 w-3.5" aria-hidden="true" /> {t('entitlements.csv')}</BtnLink>
            )}
            {canEdit && target?.supported && (
              <>
                <Button onClick={() => setEdit({ ...target.settings })} data-testid="ent-settings" icon={<Settings2 className="h-3.5 w-3.5" />}>{t('entitlements.settings')}</Button>
                <Button variant="primary" onClick={() => void start()} loading={busy} disabled={!s?.enabled || running} data-testid="ent-run" icon={<Play className="h-3.5 w-3.5" />}>{t('entitlements.run')}</Button>
              </>
            )}
          </>
        }
      />
      {target && run && run.status !== 'failed' && (
        <KpiRow className="grid-cols-2 md:grid-cols-4" testId="ent-kpis">
          <Kpi compact label={t('entitlements.kpi.principals')} value={fmtNum(run.principals)} />
          <Kpi compact label={t('entitlements.kpi.memberships')} value={fmtNum(run.memberships)} />
          <Kpi compact label={t('entitlements.kpi.grants')} value={fmtNum(run.grants)} />
          <Kpi
            compact
            label={t('entitlements.lastRun')}
            value={fmtRelative(run.finished_at || run.started_at)}
            title={fmtTime(run.finished_at || run.started_at)}
            sub={s?.enabled && s.next_run_at ? t('entitlements.nextSub', { t: fmtTime(s.next_run_at) }) : undefined}
          />
        </KpiRow>
      )}
      {(failed || truncated || warnings) && (
        <Notice variant="strip" tone={worstTone([failed && 'danger', (truncated || !!warnings) && 'warn'])} testId="ent-run-notes">
          {failed && s && <Notice tone="danger" role="alert">{loc({ tr: s.last_error, en: s.last_error_en })}</Notice>}
          {truncated && run && <Notice tone="warn" role="status">{t('entitlements.truncated', { c: run.truncated!.join(', ') })}</Notice>}
          {warnings && (
            <div data-keep-visible>
              <Notice tone="warn">{t('entitlements.warnings', { n: warnings.length })}</Notice>
              <ul className="ml-5 mt-0.5 list-disc space-y-0.5 text-xs text-foreground">
                {warnings.map((w, i) => <li key={i}>{loc(w)}</li>)}
              </ul>
            </div>
          )}
        </Notice>
      )}
      {edit && target && <SettingsModal target={target} value={edit} onClose={() => setEdit(null)} onSaved={() => { setEdit(null); onChanged(); }} />}
    </div>
  );
}

function SettingsModal({ target, value, onClose, onSaved }: { target: EntTarget; value: EntSettings; onClose: () => void; onSaved: () => void }) {
  const { t } = useI18n();
  const toast = useToast();
  const [v, setV] = useState(value);
  const [busy, setBusy] = useState(false);
  const save = async () => {
    setBusy(true);
    const r = await apiCall('PUT', `${ENT_API}/targets/${encodeURIComponent(target.id)}`, { enabled: v.enabled, schedule_time: v.schedule_time, dormant_days: v.dormant_days });
    setBusy(false);
    if (!r.ok) { toast(r.error, 'error'); return; }
    toast(t('entitlements.set.saved'), 'success');
    onSaved();
  };
  return (
    <Modal open onClose={onClose} title={t('entitlements.set.titleFor', { name: target.name })}
      footer={<>
        <Button onClick={onClose}>{t('entitlements.set.cancel')}</Button>
        <Button variant="primary" onClick={() => void save()} loading={busy} data-testid="ent-settings-save">{t('entitlements.set.save')}</Button>
      </>}>
      <Field label={t('entitlements.set.enabled')} info={t('entitlements.set.enabledInfo')}>
        <Toggle checked={v.enabled} onChange={(b) => setV({ ...v, enabled: b })} ariaLabel={t('entitlements.set.enabled')} disabled={!target.has_credentials && !v.enabled} />
      </Field>
      {!target.has_credentials && <Notice tone="warn" role="status">{t('entitlements.noCreds')}</Notice>}
      <div className="grid grid-cols-2 gap-3">
        <Field label={t('entitlements.set.time')}>
          <TextInput type="time" value={v.schedule_time} onChange={(e) => setV({ ...v, schedule_time: e.target.value })} />
        </Field>
        <Field label={t('entitlements.set.dormant')} info={t('entitlements.set.dormantInfo')}>
          <NumInput value={v.dormant_days} min={7} max={3650} onChange={(n) => setV({ ...v, dormant_days: n })} />
        </Field>
      </div>
    </Modal>
  );
}

/** CSV export link; the server decides who may export (auditors never). */
export function exportUrl(target: string, view: string, extra: Record<string, string | number | undefined> = {}): string {
  return `${ENT_API}/export${qs({ target, view, ...extra })}`;
}
