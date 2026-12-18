// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import { dbObject } from '@/lib/dbObject';
import React, { useState } from 'react';
import { RefreshCw } from 'lucide-react';
import { useI18n } from '@/i18n';
import { regulationsText } from '@/lib/regulations';
import { useToast } from '@/components/ui/Toast';
import { SkeletonTable } from '@/components/ui/Skeleton';
import { Btn, ErrorBox, Field, Modal, Select, Textarea, apiCallRaw, fmtNum, fmtTime, qs, useApi, useDebounced } from '../shared';
import DataTable from '@/components/ui/DataTable';
import { Card } from '@/components/ui/Card';
import MetaList from '@/components/ui/MetaList';
import StatusBadge from '@/components/ui/StatusBadge';
import Toolbar from '@/components/ui/Toolbar';
import { FilterSelect, LevelBadge, SourceBadge, errText } from './badges';
import ObjectAccess from './ObjectAccess';
import InfoHint from '@/components/ui/InfoHint';
import { FIT_COL, FitPanel, Pager } from '../fit';
import { LABELS, LEVELS, SOURCES, ruleText, sourceLabelKey, type CatalogEntry } from './types';

// One page fills the fit layout without scrolling; further entries are reached with the pager.
const PAGE = 25;

export default function CatalogTab({ canEdit, canReclassify, initialLevel, initialSource }: { canEdit: boolean; canReclassify: boolean; initialLevel?: string; initialSource?: string }) {
  const { t, locale } = useI18n();
  const toast = useToast();
  const [q, setQ] = useState('');
  const [level, setLevel] = useState(initialLevel || '');
  const [label, setLabel] = useState('');
  const [source, setSource] = useState(initialSource || '');
  const [page, setPage] = useState(0);
  const dq = useDebounced(q);
  const { data, loading, error, reload } = useApi<{ total: number; entries: CatalogEntry[] }>(`/api/v1/assurance/sensitive/catalog${qs({ q: dq, level, label, source, limit: PAGE, offset: page * PAGE })}`);
  const [sel, setSel] = useState<CatalogEntry | null>(null);
  const [form, setForm] = useState<{ level: string; labels: string[]; note: string }>({ level: 'high', labels: [], note: '' });
  const [busy, setBusy] = useState(false);
  const [rec, setRec] = useState(false);

  const open = (e: CatalogEntry) => {
    setSel(e);
    setForm({ level: e.level === 'none' ? 'high' : e.level, labels: e.labels || [], note: e.note || '' });
  };
  const saveManual = async () => {
    if (!sel) return;
    setBusy(true);
    const r = await apiCallRaw('PUT', '/api/v1/assurance/sensitive/catalog', { db_name: sel.db_name, object: sel.object, level: form.level, labels: form.labels, note: form.note });
    setBusy(false);
    if (!r.ok) toast(errText(r), 'error');
    else {
      toast(t('assurance.sensitive.labelSaved'), 'success');
      setSel(null);
      void reload();
    }
  };
  const clearManual = async () => {
    if (!sel) return;
    setBusy(true);
    const r = await apiCallRaw('DELETE', `/api/v1/assurance/sensitive/catalog${qs({ db_name: sel.db_name, object: sel.object })}`);
    setBusy(false);
    if (!r.ok) toast(errText(r), 'error');
    else {
      toast(t('assurance.sensitive.labelCleared'), 'success');
      setSel(null);
      void reload();
    }
  };
  const reclassify = async () => {
    setRec(true);
    const r = await apiCallRaw('POST', '/api/v1/assurance/sensitive/reclassify');
    setRec(false);
    if (!r.ok) toast(errText(r), 'error');
    else {
      toast(t('assurance.sensitive.reclassified', { n: r.json?.classified ?? 0, m: r.json?.inventory ?? 0 }), 'success');
      void reload();
    }
  };

  const total = data?.total || 0;
  return (
    <div className={FIT_COL}>
      <FitPanel
        title={t('assurance.sensitive.catalogTitle')}
        info={t('assurance.sensitive.catalogHint')}
        testId="sensitive-catalog-table"
        footer={data ? <Pager page={page} size={PAGE} total={total} onPage={setPage} testId="sensitive-catalog-pager" /> : undefined}
        toolbar={
          <Toolbar
            testId="sensitive-catalog-filters"
            search={{ value: q, onChange: (v) => { setQ(v); setPage(0); }, placeholder: t('assurance.sensitive.searchPh'), widthClass: 'w-60' }}
            filters={
              <>
                <FilterSelect label={t('assurance.sensitive.colLevel')} value={level} onChange={(v) => { setLevel(v); setPage(0); }} options={LEVELS.map((l) => ({ value: l, label: t(`assurance.severity.${l}`) }))} />
                <FilterSelect label={t('assurance.sensitive.colLabels')} value={label} onChange={(v) => { setLabel(v); setPage(0); }} options={LABELS.map((l) => ({ value: l, label: l }))} />
                <FilterSelect label={t('assurance.sensitive.colSource')} value={source} onChange={(v) => { setSource(v); setPage(0); }} options={SOURCES.map((x) => ({ value: x, label: t(sourceLabelKey(x)) }))} />
              </>
            }
            meta={data ? t('assurance.sensitive.objectsCount', { n: fmtNum(total) }) : undefined}
            actions={canReclassify ? <Btn onClick={reclassify} loading={rec}><RefreshCw className="w-3.5 h-3.5" /> {t('assurance.sensitive.reclassify')}</Btn> : undefined}
          />
        }
      >
        {loading && !data ? (
          <SkeletonTable rows={10} cols={7} className="border-0" />
        ) : error && !data ? (
          <ErrorBox error={error} onRetry={reload} />
        ) : (
          <DataTable
            dense
            rows={data?.entries || []}
            emptyTitle={t('assurance.common.noData')}
            rowKey={(e) => `${e.db_name}.${e.object}`}
            onRowClick={open}
            rowLabel={(e) => dbObject(e.db_name, e.object)}
            columns={[
              { key: 'object', header: t('assurance.sensitive.colObject'), render: (e) => <span className="font-mono">{dbObject(e.db_name, e.object)}</span> },
              { key: 'level', header: t('assurance.sensitive.colLevel'), render: (e) => <LevelBadge level={e.level} /> },
              { key: 'labels', header: t('assurance.sensitive.colLabels'), render: (e) => <span className="flex flex-wrap gap-1">{(e.labels || []).map((l) => <StatusBadge key={l} tone="neutral" dot={false} label={l} />)}</span> },
              { key: 'score', header: t('assurance.sensitive.colScore'), className: 'text-right tabular-nums', headerClassName: 'text-right', render: (e) => fmtNum(e.score) },
              { key: 'source', header: t('assurance.sensitive.colSource'), render: (e) => <SourceBadge source={e.source} /> },
              { key: 'events', header: t('assurance.sensitive.colEvents'), className: 'text-right tabular-nums', headerClassName: 'text-right', render: (e) => fmtNum(e.events) },
              { key: 'last_seen', header: t('assurance.sensitive.colLast'), className: 'whitespace-nowrap', render: (e) => fmtTime(e.last_seen) },
            ]}
          />
        )}
      </FitPanel>

      <Modal
        open={!!sel}
        onClose={() => setSel(null)}
        wide
        title={sel ? dbObject(sel.db_name, sel.object) : ''}
        footer={
          <>
            {canEdit && sel?.source === 'manual' && <Btn variant="danger" onClick={clearManual} loading={busy}>{t('assurance.sensitive.clearManual')}</Btn>}
            {canEdit && <Btn variant="primary" onClick={saveManual} loading={busy}>{t('assurance.sensitive.saveManual')}</Btn>}
            <Btn onClick={() => setSel(null)}>{t('assurance.common.close')}</Btn>
          </>
        }
      >
        {sel && (
          <>
            <MetaList
              layout="grid"
              testId="sensitive-catalog-detail"
              items={[
                { label: t('assurance.sensitive.colLevel'), value: <LevelBadge level={sel.level} /> },
                { label: t('assurance.sensitive.colScore'), value: fmtNum(sel.score) },
                { label: t('assurance.sensitive.colLabels'), value: (sel.labels || []).join(', ') },
                { label: t('assurance.sensitive.regulations'), value: regulationsText(sel.regulations, locale, ', ') },
                { label: t('assurance.sensitive.colSource'), value: <SourceBadge source={sel.source} /> },
                { label: t('assurance.sensitive.setBy'), value: sel.set_by, hidden: sel.source !== 'manual' },
                { label: t('assurance.sensitive.note'), value: sel.note },
                { label: t('assurance.sensitive.firstSeen'), value: fmtTime(sel.first_seen) },
                { label: t('assurance.sensitive.colLast'), value: fmtTime(sel.last_seen) },
              ]}
            />
            <div>
              <h4 className="text-sm font-medium mb-1">
                {t('assurance.sensitive.basisTitle')}
                <InfoHint text={t('assurance.sensitive.basisHint')} className="ml-1" />
              </h4>
              <DataTable
                dense
                rows={sel.basis || []}
                emptyTitle={t('assurance.sensitive.noBasis')}
                rowKey={(b, i) => `${b.rule_id}|${b.matched}|${i}`}
                columns={[
                  { key: 'rule', header: t('assurance.sensitive.basisRule'), render: (b) => ruleText(t, b.rule_id, 'name', b.rule) },
                  { key: 'matched', header: t('assurance.sensitive.basisMatched'), render: (b) => <span className="font-mono">{b.matched}</span> },
                  { key: 'weight', header: t('assurance.sensitive.basisWeight'), className: 'text-right tabular-nums', headerClassName: 'text-right', render: (b) => fmtNum(b.weight) },
                  { key: 'source', header: t('assurance.sensitive.colSource'), render: (b) => <SourceBadge source={b.source} /> },
                ]}
              />
            </div>
            {canEdit && (
              <Card variant="setting" heading={t('assurance.sensitive.manualTitle')} info={t('assurance.sensitive.manualDesc')} testId="sensitive-manual-label">
                <div className="grid grid-cols-2 gap-3">
                  <Field label={t('assurance.sensitive.colLevel')}>
                    <Select value={form.level} onChange={(v) => setForm({ ...form, level: v })} options={[...LEVELS, 'none'].map((l) => ({ value: l, label: l === 'none' ? t('assurance.sensitive.levelNone') : t(`assurance.severity.${l}`) }))} />
                  </Field>
                  <Field label={t('assurance.sensitive.colLabels')}>
                    <div className="flex flex-wrap gap-3 py-1.5">
                      {LABELS.map((l) => (
                        <label key={l} className="inline-flex items-center gap-1.5 text-xs cursor-pointer">
                          <input type="checkbox" checked={form.labels.includes(l)} onChange={(e) => setForm({ ...form, labels: e.target.checked ? [...form.labels, l] : form.labels.filter((x) => x !== l) })} />
                          {l}
                        </label>
                      ))}
                    </div>
                  </Field>
                  <Field label={t('assurance.sensitive.note')} className="col-span-2"><Textarea value={form.note} rows={2} onChange={(v) => setForm({ ...form, note: v })} /></Field>
                </div>
              </Card>
            )}
            <div>
              <h4 className="text-sm font-medium mb-1">{t('assurance.sensitive.whoAccessed')}</h4>
              <ObjectAccess dbName={sel.db_name} object={sel.object} />
            </div>
          </>
        )}
      </Modal>
    </div>
  );
}
