// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useState } from 'react';
import { Plus } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useToast } from '@/components/ui/Toast';
import { Btn, ErrorBox, Field, Modal, NumInput, Panel, Select, TextInput, Textarea, apiCallRaw, fmtNum, fmtTime, useApi, useLoc } from '../shared';
import { SkeletonTable } from '@/components/ui/Skeleton';
import DataTable from '@/components/ui/DataTable';
import MetaList from '@/components/ui/MetaList';
import StatusBadge, { statusTone } from '@/components/ui/StatusBadge';
import { valueLabel } from '@/lib/values';
import type { Drill } from './types';

const EMPTY_FORM = { drill_type: 'failover', scope: '', result: 'pass', rto: '', rpo: '', notes: '', performed_at: '' };
type DrillForm = typeof EMPTY_FORM;
const MAX_MINUTES = 100000;

/** Client-side check of the drill form with the server's rules (drill records are append-only, so a wrong one cannot be removed). */
export function drillFormProblems(f: DrillForm, now = Date.now()): { scope: boolean; rto: boolean; rpo: boolean; performedAt: boolean } {
  const badMinutes = (v: string) => v.trim() !== '' && !(Number(v) >= 0 && Number(v) <= MAX_MINUTES);
  const at = f.performed_at ? new Date(f.performed_at).getTime() : NaN;
  return {
    scope: f.scope.trim() === '',
    rto: badMinutes(f.rto),
    rpo: badMinutes(f.rpo),
    performedAt: f.performed_at !== '' && (!Number.isFinite(at) || at > now + 3600_000),
  };
}

export default function DrillsTab({ canEdit }: { canEdit: boolean }) {
  const { t } = useI18n();
  const loc = useLoc();
  const toast = useToast();
  const { data, loading, error, reload } = useApi<{ drills: Drill[] }>('/api/v1/assurance/dr/drills?limit=100');
  const [open, setOpen] = useState(false);
  const [sel, setSel] = useState<Drill | null>(null);
  const [f, setF] = useState(EMPTY_FORM);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  const num = (s: string) => (s.trim() === '' ? null : Number(s));
  // Raw code from the server (restore, pass ...) -> dictionary name; an unknown value is shown as is.
  const label = (group: 'drillType' | 'drillResult', v: string) => {
    const key = `assurance.continuity.${group}.${v}`;
    const s = t(key);
    return s === key ? v : s;
  };
  const mins = (n: number | null) => (n === null ? '—' : t('assurance.continuity.minutes', { n: fmtNum(Math.round(n * 10) / 10) }));
  const problems = drillFormProblems(f);
  const valid = !problems.scope && !problems.rto && !problems.rpo && !problems.performedAt;
  const save = async () => {
    if (!valid) return;
    setBusy(true);
    setErr('');
    const body: Record<string, unknown> = { drill_type: f.drill_type, scope: f.scope, result: f.result, measured_rto_minutes: num(f.rto), measured_rpo_minutes: num(f.rpo), notes: f.notes };
    if (f.performed_at) body.performed_at = new Date(f.performed_at).toISOString();
    const r = await apiCallRaw('POST', '/api/v1/assurance/dr/drills', body);
    setBusy(false);
    if (!r.ok) setErr(r.json?.detail || r.json?.error || `HTTP ${r.status}`);
    else {
      toast(t('assurance.continuity.drillRecorded'), 'success');
      setOpen(false);
      setF(EMPTY_FORM);
      void reload();
    }
  };
  const drills = data?.drills ?? [];
  const scopeText = (d: Drill) => (d.scope_loc ? loc(d.scope_loc) : d.scope);
  return (
    <>
      <Panel
        rule
        title={t('assurance.continuity.drillsTitle')}
        info={t('assurance.continuity.drillsHint')}
        bodyClassName="p-0"
        actions={
          <>
            {data && <span className="text-xs tabular-nums text-muted" data-testid="drills-count">{t('assurance.continuity.drillsCount', { n: fmtNum(drills.length) })}</span>}
            {canEdit && <Btn variant="primary" onClick={() => setOpen(true)} testId="drills-record"><Plus className="w-3.5 h-3.5" /> {t('assurance.continuity.recordDrill')}</Btn>}
          </>
        }
      >
        {loading && !data ? (
          <div className="p-2"><SkeletonTable rows={5} cols={7} /></div>
        ) : error && !data ? (
          <div className="p-4"><ErrorBox error={error} onRetry={reload} /></div>
        ) : (
          <DataTable<Drill>
            testId="drills-table"
            rows={drills}
            rowKey={(d) => d.id}
            emptyTitle={t('assurance.continuity.noDrills')}
            onRowClick={setSel}
            rowLabel={(d) => `${label('drillType', d.drill_type)} ${fmtTime(d.performed_at)}`}
            columns={[
              { key: 'performed_at', header: t('assurance.audit.colTime'), render: (d) => <span className="whitespace-nowrap tabular-nums">{fmtTime(d.performed_at)}</span> },
              { key: 'drill_type', header: t('assurance.alerts.colKind'), render: (d) => label('drillType', d.drill_type) },
              { key: 'source', header: t('assurance.sensitive.colSource'), render: (d) => valueLabel('trigger', d.source) },
              { key: 'result', header: t('assurance.continuity.result'), render: (d) => <StatusBadge tone={statusTone(d.result)} label={label('drillResult', d.result)} /> },
              { key: 'rto', header: t('assurance.continuity.rtoMeasuredCol'), className: 'text-right tabular-nums whitespace-nowrap', headerClassName: 'text-right', render: (d) => mins(d.measured_rto_minutes) },
              { key: 'rpo', header: t('assurance.continuity.rpoMeasuredCol'), className: 'text-right tabular-nums whitespace-nowrap', headerClassName: 'text-right', render: (d) => mins(d.measured_rpo_minutes) },
              { key: 'scope', header: t('assurance.continuity.scope'), render: (d) => <span className="block max-w-[420px] truncate" title={scopeText(d)}>{scopeText(d)}</span> },
              { key: 'performed_by', header: t('assurance.common.performedBy') },
            ]}
          />
        )}
      </Panel>
      <Modal open={!!sel} onClose={() => setSel(null)} wide title={sel ? label('drillType', sel.drill_type) : ''} footer={<Btn onClick={() => setSel(null)}>{t('assurance.common.close')}</Btn>}>
        {sel && (
          <MetaList
            layout="grid"
            testId="drill-detail"
            items={[
              { label: t('assurance.continuity.result'), value: <StatusBadge tone={statusTone(sel.result)} label={label('drillResult', sel.result)} /> },
              { label: t('assurance.continuity.performedAt'), value: fmtTime(sel.performed_at) },
              { label: t('assurance.common.performedBy'), value: sel.performed_by },
              { label: t('assurance.sensitive.colSource'), value: valueLabel('trigger', sel.source) },
              { label: t('assurance.continuity.rtoMeasuredCol'), value: mins(sel.measured_rto_minutes) },
              { label: t('assurance.continuity.rpoMeasuredCol'), value: mins(sel.measured_rpo_minutes) },
              { label: t('assurance.continuity.scope'), value: <span className="whitespace-pre-wrap">{scopeText(sel)}</span> },
              { label: t('assurance.sensitive.note'), value: sel.notes ? <span className="whitespace-pre-wrap">{sel.notes}</span> : '—' },
            ]}
          />
        )}
      </Modal>
      <Modal open={open} onClose={() => setOpen(false)} title={t('assurance.continuity.recordDrill')} footer={<>{problems.scope && <span role="status" className="self-center text-xs text-muted" data-testid="drill-save-why">{t('assurance.continuity.drillScopeMissing')}</span>}<Btn onClick={() => setOpen(false)}>{t('assurance.common.cancel')}</Btn><Btn variant="primary" onClick={save} loading={busy} disabled={!valid || busy} testId="drill-save">{t('assurance.common.save')}</Btn></>}>
        {err && <ErrorBox error={err} />}
        <div className="grid grid-cols-2 gap-3">
          <Field label={t('assurance.alerts.colKind')} hint={t('assurance.continuity.recordDrillHint')}><Select value={f.drill_type} onChange={(v) => setF({ ...f, drill_type: v })} options={['failover', 'restore', 'tabletop'].map((k) => ({ value: k, label: t(`assurance.continuity.drillType.${k}`) }))} /></Field>
          <Field label={t('assurance.continuity.result')}><Select value={f.result} onChange={(v) => setF({ ...f, result: v })} options={['pass', 'partial', 'fail'].map((k) => ({ value: k, label: t(`assurance.continuity.drillResult.${k}`) }))} /></Field>
          <Field label={t('assurance.continuity.scope')} hint={t('assurance.continuity.scopeDrillHint')} required className="col-span-2"><TextInput value={f.scope} onChange={(e) => setF({ ...f, scope: e.target.value })} data-testid="drill-scope" /></Field>
          <Field label={t('assurance.continuity.rtoMeasured0')}><NumInput value={f.rto === '' ? NaN : Number(f.rto)} min={0} onChange={(n) => setF({ ...f, rto: Number.isNaN(n) ? '' : String(n) })} /></Field>
          <Field label={t('assurance.continuity.rpoMeasured0')}><NumInput value={f.rpo === '' ? NaN : Number(f.rpo)} min={0} onChange={(n) => setF({ ...f, rpo: Number.isNaN(n) ? '' : String(n) })} /></Field>
          <Field label={t('assurance.continuity.performedAt')} className="col-span-2"><TextInput type="datetime-local" value={f.performed_at} onChange={(e) => setF({ ...f, performed_at: e.target.value })} /></Field>
          <Field label={t('assurance.sensitive.note')} className="col-span-2"><Textarea value={f.notes} rows={3} onChange={(v) => setF({ ...f, notes: v })} /></Field>
        </div>
        {(problems.rto || problems.rpo || problems.performedAt) && (
          <p className="text-xs text-danger" role="alert" data-testid="drill-form-problem">
            {problems.performedAt ? t('assurance.continuity.drillFutureTime') : t('assurance.continuity.drillMinutesRange', { max: fmtNum(MAX_MINUTES) })}
          </p>
        )}
      </Modal>
    </>
  );
}
