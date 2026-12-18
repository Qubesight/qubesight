// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Tune this control (admin only): which record evidences it (evidence/exception report + narrowing filter), not applicable (excluded with a reason),
// manual decision + external evidence note. The setting applies to every later run; the run writes what was applied and the PDF and bundle manifest print each deviation.

import React, { useEffect, useMemo, useState } from 'react';
import { Plus, Trash2 } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useToast } from '@/components/ui/Toast';
import InfoHint from '@/components/ui/InfoHint';
import MetaList from '@/components/ui/MetaList';
import { Btn, ErrorBox, Field, Modal, Select, TextInput, Toggle, apiCall, fmtTime, useApi } from '../../shared';
import { BASE, type CatalogControl, type KV, type Override } from './types';

type ReportOpt = { report_name: string; name_en?: string };

// Report fields often used in the extra filter (suggestions; free text works too). The server rejects the field of the control's own rule (e.g. db_user for privileged accounts).
const FILTER_KEYS = ['db_name', 'server_ip', 'client_ip', 'source_program', 'os_user', 'verb'];

export default function Customize({
  open,
  onClose,
  framework,
  frameworkName,
  control,
  onChanged,
}: {
  open: boolean;
  onClose: () => void;
  framework: string;
  frameworkName: string;
  control: CatalogControl | null;
  onChanged: () => void;
}) {
  const { t, locale } = useI18n();
  const toast = useToast();
  const en = locale === 'en';
  const reports = useApi<{ reports: ReportOpt[] }>(open ? '/api/v1/system/reports/catalog' : null);
  const [ev, setEv] = useState('');
  const [ex, setEx] = useState('');
  const [filters, setFilters] = useState<KV[]>([]);
  const [excluded, setExcluded] = useState(false);
  const [reason, setReason] = useState('');
  const [status, setStatus] = useState('');
  const [note, setNote] = useState('');
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');

  const cur = control?.override;
  useEffect(() => {
    if (!open) return;
    setEv(cur?.evidence_report || '');
    setEx(cur?.exception_report || '');
    setFilters(cur?.extra_filters?.length ? cur.extra_filters.map((f) => ({ ...f })) : []);
    setExcluded(!!cur?.excluded);
    setReason(cur?.exclude_reason || '');
    setStatus(cur?.status_override || '');
    setNote(cur?.status_note || '');
    setErr('');
  }, [open, cur, control?.key]);

  const opts = useMemo(() => {
    const list = reports.data?.reports ?? [];
    return list.map((r) => ({ value: r.report_name, label: en && r.name_en ? r.name_en : r.report_name }));
  }, [reports.data, en]);
  if (!control) return null;
  const canReport = control.evidenced;
  const defName = en ? control.report_en || control.report_tr : control.report_tr;
  const withKeep = (cur?: string) => [{ value: '', label: t('compliance.custom.keep') }, ...opts, ...(cur && !opts.some((o) => o.value === cur) ? [{ value: cur, label: cur }] : [])];

  const copy = async (which: 'ev' | 'ex') => {
    const src = which === 'ev' ? ev || control.report_tr : ex || control.report_tr;
    if (!src) return;
    const r = await apiCall<{ name: string }>('POST', `${BASE}/overrides/copy`, { report: src, framework, control: control.key, kind: which === 'ev' ? 'evidence' : 'exception' });
    if (!r.ok || !r.data) {
      setErr(r.error);
      return;
    }
    (which === 'ev' ? setEv : setEx)(r.data.name);
    void reports.reload();
    toast(t('compliance.custom.copied', { name: r.data.name }), 'success');
    window.open(`/reports?open=${encodeURIComponent(r.data.name)}`, '_blank', 'noopener');
  };

  const body = (): Override => ({
    framework,
    control: control.key,
    evidence_report: ev || undefined,
    exception_report: ex || undefined,
    extra_filters: filters.filter((f) => f.k.trim() || f.v.trim()).map((f) => ({ k: f.k.trim(), v: f.v.trim() })),
    excluded,
    exclude_reason: excluded ? reason.trim() : '',
    status_override: (status || '') as Override['status_override'],
    status_note: status ? note.trim() : '',
  });
  const save = async () => {
    setBusy(true);
    setErr('');
    const r = await apiCall('PUT', `${BASE}/overrides`, body());
    setBusy(false);
    if (!r.ok) {
      setErr(r.error);
      return;
    }
    toast(t('compliance.custom.saved'), 'success');
    onChanged();
    onClose();
  };
  const reset = async () => {
    setBusy(true);
    const r = await apiCall('DELETE', `${BASE}/overrides?framework=${encodeURIComponent(framework)}&control=${encodeURIComponent(control.key)}`);
    setBusy(false);
    if (!r.ok) {
      setErr(r.error);
      return;
    }
    toast(t('compliance.custom.resetDone'), 'success');
    onChanged();
    onClose();
  };
  const needReason = excluded && reason.trim().length < 3;
  const needNote = !!status && note.trim().length < 3;
  const sub = en ? control.sub_en : control.sub_tr;

  return (
    <Modal
      open={open}
      onClose={onClose}
      wide
      title={
        <span className="inline-flex items-center gap-1">
          {t('compliance.custom.title')}
          <InfoHint text={t('compliance.custom.info')} />
        </span>
      }
      footer={
        <>
          {cur && (
            <Btn variant="ghost" onClick={reset} disabled={busy} testId="compliance-custom-reset">
              {t('compliance.custom.reset')}
            </Btn>
          )}
          <Btn onClick={onClose}>{t('compliance.hist.cancel')}</Btn>
          <Btn variant="primary" onClick={save} loading={busy} disabled={needReason || needNote} testId="compliance-custom-save">
            {t('compliance.custom.save')}
          </Btn>
        </>
      }
    >
      <div className="space-y-3 text-xs" data-testid="compliance-custom">
        <div className="space-y-1">
          <div className="font-semibold text-foreground">{en ? control.title_en : control.title_tr}</div>
          <MetaList
            items={[
              { label: t('compliance.custom.metaFramework'), value: frameworkName },
              { label: t('compliance.custom.metaControl'), value: <span className="font-mono">{control.id}{sub ? ` (${sub})` : ''}</span> },
              { label: t('compliance.custom.metaBy'), value: cur?.updated_by ? `${cur.updated_by}${cur.updated_at ? `, ${fmtTime(cur.updated_at)}` : ''}` : '', hidden: !cur?.updated_by },
            ]}
          />
        </div>
        <p className="text-muted" data-testid="compliance-custom-next">{t('compliance.custom.next')}</p>
        {!canReport && <p className="text-muted">{t('compliance.custom.notEvidencable')}</p>}
        {canReport && (
          <section className="space-y-3 border-t border-border pt-3">
            <h3 className="text-xs font-semibold text-foreground">{t('compliance.custom.sec.evidence')}</h3>
            <div className="grid grid-cols-1 gap-3 md:grid-cols-2">
              <Field label={t('compliance.custom.evidence')} info={t('compliance.custom.evidenceInfo')} note={t('compliance.custom.default', { name: defName || '—' })}>
                <div className="flex items-center gap-1.5">
                  <div className="min-w-0 flex-1">
                    <Select value={ev} onChange={setEv} options={withKeep(ev)} />
                  </div>
                  <Btn size="sm" onClick={() => copy('ev')} testId="compliance-custom-copy-ev">
                    {t('compliance.custom.copy')}
                  </Btn>
                </div>
              </Field>
              <Field label={t('compliance.custom.exception')} info={`${t('compliance.custom.exceptionInfo')} ${t('compliance.custom.copyInfo')}`}>
                <div className="flex items-center gap-1.5">
                  <div className="min-w-0 flex-1">
                    <Select value={ex} onChange={setEx} options={withKeep(ex)} />
                  </div>
                  <Btn size="sm" onClick={() => copy('ex')} testId="compliance-custom-copy-ex">
                    {t('compliance.custom.copy')}
                  </Btn>
                </div>
              </Field>
            </div>
            <Field label={t('compliance.custom.filters')} info={t('compliance.custom.filtersInfo')}>
              <div className="space-y-1.5">
                <datalist id="compliance-filter-keys">
                  {FILTER_KEYS.map((k) => (
                    <option key={k} value={k} />
                  ))}
                </datalist>
                {filters.map((f, i) => (
                  <div key={i} className="grid grid-cols-[minmax(0,1fr)_minmax(0,1.5fr)_auto] items-center gap-1.5">
                    <TextInput value={f.k} list="compliance-filter-keys" placeholder={t('compliance.custom.filterKey')} maxLength={64} onChange={(e) => setFilters(filters.map((x, j) => (j === i ? { ...x, k: e.target.value } : x)))} />
                    <TextInput value={f.v} placeholder={t('compliance.custom.filterVal')} maxLength={500} onChange={(e) => setFilters(filters.map((x, j) => (j === i ? { ...x, v: e.target.value } : x)))} />
                    <Btn size="sm" variant="ghost" onClick={() => setFilters(filters.filter((_, j) => j !== i))}>
                      <Trash2 className="h-3.5 w-3.5" />
                    </Btn>
                  </div>
                ))}
                {filters.length < 10 && (
                  <Btn size="sm" onClick={() => setFilters([...filters, { k: '', v: '' }])}>
                    <Plus className="h-3.5 w-3.5" />
                    {t('compliance.custom.addFilter')}
                  </Btn>
                )}
              </div>
            </Field>
          </section>
        )}
        <section className="space-y-1.5 border-t border-border pt-3">
          <h3 className="text-xs font-semibold text-foreground">{t('compliance.custom.sec.na')}</h3>
          <div className="flex items-center gap-1">
            <Toggle checked={excluded} onChange={setExcluded} label={t('compliance.custom.exclude')} />
            <InfoHint text={t('compliance.custom.excludeInfo')} />
          </div>
          {excluded && (
            <Field label={t('compliance.custom.reason')} required>
              <TextInput value={reason} maxLength={500} onChange={(e) => setReason(e.target.value)} data-testid="compliance-custom-reason" />
            </Field>
          )}
        </section>
        <section className="space-y-1.5 border-t border-border pt-3">
          <h3 className="text-xs font-semibold text-foreground">{t('compliance.custom.sec.manual')}</h3>
          <div className="grid grid-cols-1 gap-3 md:grid-cols-2">
            <Field label={t('compliance.custom.status')} info={t('compliance.custom.statusInfo')}>
              <Select
                value={status}
                onChange={setStatus}
                options={[
                  { value: '', label: t('compliance.custom.statusNone') },
                  { value: 'evidenced', label: t('compliance.status.evidenced') },
                  { value: 'no_events', label: t('compliance.status.no_events') },
                  { value: 'review', label: t('compliance.status.review') },
                  { value: 'not_evidenced', label: t('compliance.status.not_evidenced') },
                ]}
              />
            </Field>
            {status && (
              <Field label={t('compliance.custom.note')} info={t('compliance.custom.noteInfo')} required>
                <TextInput value={note} maxLength={500} onChange={(e) => setNote(e.target.value)} data-testid="compliance-custom-note" />
              </Field>
            )}
          </div>
        </section>
        {err && <ErrorBox error={err} />}
      </div>
    </Modal>
  );
}
