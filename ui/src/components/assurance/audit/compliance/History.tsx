// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Past reports: open, download the PDF and the bundle again, delete (admin) and the retention settings (admin).

import React, { useState } from 'react';
import { FileText, FolderOpen, Settings2, Trash2 } from 'lucide-react';
import { useI18n } from '@/i18n';
import { fmtDay } from '@/lib/format';
import { useToast } from '@/components/ui/Toast';
import DataTable from '@/components/ui/DataTable';
import Notice from '@/components/ui/Notice';
import RowActions, { type RowAction } from '@/components/ui/RowActions';
import StatusBadge, { type BadgeTone } from '@/components/ui/StatusBadge';
import { Btn, ErrorBox, Field, Modal, NumInput, apiCall, fmtNum, fmtTime } from '../../shared';
import { FitPanel } from '../../fit';
import { BundleState, bundleItems } from './BundleButton';
import { BASE, periodFirstDay, periodLastDay, type Catalog, type Run } from './types';

const TONE: Record<Run['status'], BadgeTone> = { done: 'ok', failed: 'danger', running: 'running', cancelled: 'neutral' };

export default function History({
  runs,
  catalog,
  isAdmin,
  keep,
  onKeep,
  onOpen,
  onChanged,
  onGenerate,
}: {
  runs: Run[];
  catalog: Catalog | null;
  isAdmin: boolean;
  keep: number;
  onKeep: (n: number) => void;
  onOpen: (r: Run) => void;
  onChanged: () => void;
  onGenerate: (r: Run) => void;
}) {
  const { t, locale } = useI18n();
  const toast = useToast();
  const [del, setDel] = useState<Run | null>(null);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  const [settingsOpen, setSettingsOpen] = useState(false);
  const [keepDraft, setKeepDraft] = useState<number | null>(null);
  const [rowsDraft, setRowsDraft] = useState<number | null>(null);
  const rows = catalog?.bundle_max_rows ?? 100000;
  const names = (r: Run) =>
    r.params.frameworks
      .map((id) => {
        const f = catalog?.frameworks.find((x) => x.id === id);
        return f ? (locale === 'en' ? f.name_en : f.name_tr) : id;
      })
      .join(', ');
  const remove = async () => {
    if (!del) return;
    setBusy(true);
    const r = await apiCall('DELETE', `${BASE}/runs/${del.id}`);
    setBusy(false);
    if (!r.ok) {
      setErr(r.error);
      return;
    }
    setDel(null);
    setErr('');
    toast(t('compliance.hist.deleted'), 'success');
    onChanged();
  };
  const saveKeep = async () => {
    const n = keepDraft ?? keep;
    const r = await apiCall('PUT', `${BASE}/settings`, { keep_runs: n, bundle_max_rows: rowsDraft ?? rows });
    if (!r.ok) {
      setErr(r.error);
      return;
    }
    setErr('');
    setKeepDraft(null);
    setRowsDraft(null);
    setSettingsOpen(false);
    onKeep(n);
    toast(t('compliance.hist.keepSaved'), 'success');
    onChanged();
  };
  const items = (r: Run): RowAction[] => {
    const out: RowAction[] = [];
    if (r.status === 'done') {
      out.push({ id: 'open', label: t('compliance.hist.open'), icon: FolderOpen, onSelect: () => onOpen(r), testId: `compliance-open-${r.id}` });
      out.push({ id: 'pdf', label: t('compliance.hist.pdf'), icon: FileText, href: `${BASE}/runs/${r.id}/pdf`, download: true, testId: `compliance-pdf-${r.id}` });
      out.push(...bundleItems(r, onGenerate, t, false));
    }
    if (isAdmin && r.status !== 'running') out.push({ id: 'delete', label: t('compliance.hist.del'), icon: Trash2, danger: true, onSelect: () => setDel(r), testId: `compliance-delete-${r.id}` });
    return out;
  };
  const resultCell = (r: Run) => {
    if (r.totals) {
      const counts: [string, number, BadgeTone][] = [
        ['evidenced', r.totals.evidenced, 'ok'],
        ['no_events', r.totals.no_events ?? 0, 'info'],
        ['review', r.totals.review, 'warn'],
        ['not_evidenced', r.totals.not_evidenced, 'neutral'],
      ];
      return (
        <span className="inline-flex flex-wrap gap-1" title={t('compliance.hist.result', { ok: r.totals.evidenced, none: r.totals.no_events ?? 0, review: r.totals.review, no: r.totals.not_evidenced })}>
          {counts
            .filter(([, n]) => n > 0)
            .map(([s, n, tone]) => (
              <StatusBadge key={s} tone={tone} label={`${t(`compliance.statusShort.${s}`)}: ${fmtNum(n)}`} />
            ))}
        </span>
      );
    }
    if (r.status === 'failed') return <span className="block max-w-[280px] break-words">{locale === 'en' ? r.error_en || r.error : r.error}</span>;
    return <span className="text-muted">—</span>;
  };
  return (
    <>
      <FitPanel
        title={t('compliance.hist.title')}
        subtitle={t('compliance.hist.sub')}
        actions={
          isAdmin ? (
            <Btn size="sm" onClick={() => setSettingsOpen(true)} testId="compliance-hist-settings">
              <Settings2 className="h-3.5 w-3.5" aria-hidden />
              {t('compliance.hist.settings')}
            </Btn>
          ) : undefined
        }
        testId="compliance-history"
      >
        {err && <ErrorBox error={err} />}
        <DataTable<Run>
          dense
          stickyHeader
          rows={runs}
          rowKey={(r) => r.id}
          rowTestId={(r) => `compliance-run-${r.id}`}
          groupBy={{ key: (r) => `${r.params.frameworks.join(',')}|${periodFirstDay(r.params)}|${periodLastDay(r.params)}|${r.status}` }}
          onRowClick={(r) => r.status === 'done' && onOpen(r)}
          rowLabel={(r) => `${t('compliance.hist.open')} ${r.id}`}
          emptyTitle={t('compliance.hist.empty')}
          rowActions={(r) => {
            const it = items(r);
            return it.length ? <RowActions items={it} /> : null;
          }}
          columns={[
            { key: 'id', header: t('compliance.hist.col.id'), render: (r) => <span className="font-mono">{r.id}</span> },
            { key: 'created', header: t('compliance.hist.col.created'), render: (r) => <span className="whitespace-nowrap">{fmtTime(r.created_at)}</span> },
            { key: 'by', header: t('compliance.hist.col.by'), render: (r) => r.created_by },
            { key: 'fw', header: t('compliance.hist.col.fw'), render: (r) => names(r) },
            {
              key: 'period',
              header: t('compliance.hist.col.period'),
              render: (r) => (
                <span className="whitespace-nowrap tabular-nums">
                  {fmtDay(periodFirstDay(r.params))} – {fmtDay(periodLastDay(r.params))}
                </span>
              ),
            },
            { key: 'result', header: t('compliance.hist.col.result'), render: resultCell },
            { key: 'status', header: t('compliance.hist.col.status'), render: (r) => <StatusBadge tone={TONE[r.status]} label={t(`compliance.run.${r.status}`)} /> },
            { key: 'pages', header: t('compliance.hist.col.pages'), className: 'text-right tabular-nums', headerClassName: 'text-right', render: (r) => (r.pdf_pages ? fmtNum(r.pdf_pages) : '—') },
            { key: 'bundle', header: t('compliance.hist.col.bundle'), render: (r) => (r.status === 'done' ? <BundleState run={r} /> : null) },
          ]}
        />
      </FitPanel>
      <Modal
        open={settingsOpen}
        onClose={() => setSettingsOpen(false)}
        title={t('compliance.hist.settings')}
        footer={
          <>
            <Btn onClick={() => setSettingsOpen(false)}>{t('compliance.hist.cancel')}</Btn>
            <Btn variant="primary" onClick={saveKeep} disabled={(keepDraft === null || keepDraft === keep) && (rowsDraft === null || rowsDraft === rows)} testId="compliance-hist-settings-save">
              {t('compliance.hist.keepSave')}
            </Btn>
          </>
        }
      >
        <div className="grid grid-cols-2 gap-3">
          <Field label={t('compliance.hist.keepLabel')}>
            <NumInput value={keepDraft ?? keep} onChange={setKeepDraft} min={1} max={200} />
          </Field>
          <Field label={t('compliance.hist.rowsLabel')}>
            <NumInput value={rowsDraft ?? rows} onChange={setRowsDraft} min={1} max={1000000} step={1000} />
          </Field>
        </div>
        {err && <ErrorBox error={err} />}
      </Modal>
      <Modal
        open={!!del}
        onClose={() => setDel(null)}
        title={t('compliance.hist.delTitle')}
        footer={
          <>
            <Btn onClick={() => setDel(null)}>{t('compliance.hist.cancel')}</Btn>
            <Btn variant="danger" onClick={remove} loading={busy} testId="compliance-delete-confirm">
              {t('compliance.hist.delConfirm')}
            </Btn>
          </>
        }
      >
        <Notice tone="danger" role="alert">
          {t('compliance.hist.delBody')}
        </Notice>
      </Modal>
    </>
  );
}
