// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Sensitive Data > Assistant review (Enterprise; capability sensitive_ai_review). The assistant reviews discovery findings: per finding a
// confidence, a bucket (correct at 90% and above, needs review, likely wrong at 30% and below), a suggested class and a short reason. The header shows the state
// (on/off, model and what is sent to it) and a running review's progress; the review queue is the first view, the full result list (select,
// confirm, false positive, review again) the second. A row opens the detail with "Ask the assistant". Settings (admin): on/off, model,
// sample mode (the effective mode under the model's data policy is shown).

import React, { useEffect, useMemo, useState } from 'react';
import { Bot, Check, Play, RefreshCw, Settings2, ShieldOff, Square, X } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useToast } from '@/components/ui/Toast';
import { SkeletonTable } from '@/components/ui/Skeleton';
import InfoHint from '@/components/ui/InfoHint';
import StatusBadge from '@/components/ui/StatusBadge';
import MetaList from '@/components/ui/MetaList';
import DataTable from '@/components/ui/DataTable';
import RowActions from '@/components/ui/RowActions';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import Toolbar from '@/components/ui/Toolbar';
import AIReviewQueue from './AIReviewQueue';
import { Kpi, KpiRow, type KpiTone } from '@/components/ui/Kpi';
import { Btn, ErrorBox, Field, Modal, Panel, Select, TextInput, Textarea, apiCallRaw, fmtNum, fmtTime, qs, useApi, useDebounced } from '../shared';
import { fmtPct } from '@/lib/format';
import { apiErrorText } from '@/lib/apiError';
import LocalModelNotice from '@/components/ui/LocalModelNotice';
import { useAIJob } from '@/lib/useAIJob';
import { reasonFor } from './aiReviewReason';
import { Notice } from '../identity/Compact';
import { FilterSelect, LevelBadge, errText } from './badges';
import { LABELS, engineLabel, matchedText, ruleText, type SensitiveFinding } from './types';

type Mode = 'none' | 'shape' | 'raw';
type Bucket = 'correct' | 'review' | 'wrong';

export interface SensAIVerdict {
  confidence: number;
  verdict: Bucket;
  suggested_label: string;
  reason: string;
  reason_tr?: string;
  reason_en?: string;
  reason_legacy?: boolean;
  reason_lang?: string;
  engine: 'local' | 'external';
  model: string;
  sample_mode: Mode;
  run_id: number;
  reviewed_at: string;
  decision: '' | 'confirmed' | 'false_positive' | 'dismissed';
  decided_by?: string;
  decided_at?: string;
}

export interface SensAIResult extends SensitiveFinding {
  ai?: SensAIVerdict;
}

interface SensAIRun {
  id: number;
  status: 'queued' | 'running' | 'done' | 'cancelled' | 'failed';
  engine: string;
  sample_mode: Mode;
  provider?: string;
  policy?: string;
  total: number;
  done: number;
  failed: number;
  error?: string;
  cancel_requested?: boolean;
  created_by: string;
  created_at: string;
  finished_at?: string;
}

interface SensAISettings {
  enabled: boolean;
  engine: 'local' | 'active';
  /** Sample mode for the large (external) model. */
  samples: Mode;
  /** Sample mode for the local model (default raw; with raw a few table rows are sent too). */
  local_samples: Mode;
  sample_rows: number;
  batch_size: number;
  per_minute: number;
  /** Background review of new findings (default off). */
  auto_new?: boolean;
  auto_since?: string;
  auto_max_items?: number;
  auto_per_hour?: number;
  auto_max_queue?: number;
}

interface SensAIStatus {
  settings: SensAISettings;
  local_mode: Mode;
  external?: { provider: string; kind: string; model: string; policy: string; mode: Mode };
  active?: SensAIRun;
  last?: SensAIRun;
  summary: { total: number; unreviewed: number; buckets: Record<Bucket, number>; by_label: Record<string, Record<string, number>>; decided: Record<string, number> };
}

const BASE = '/api/v1/assurance/sensitive/ai-review';
const PAGE_SIZES = [25, 50, 100];
const keyOf = (f: SensitiveFinding) => `${f.source}|${f.db_name}|${f.object}|${f.column}|${f.rule_id}`;
const apiKey = (f: SensitiveFinding) => ({ source: f.source, db_name: f.db_name, object: f.object, column: f.column, rule_id: f.rule_id });
const objectOf = (f: SensitiveFinding) => `${f.db_name ? `${f.db_name}.` : ''}${f.object}`;

const BUCKET_BAR: Record<Bucket, string> = { correct: 'bg-success', review: 'bg-warning', wrong: 'bg-danger' };
const BUCKET_KPI: Record<Bucket | 'unreviewed', KpiTone> = { correct: 'success', review: 'warning', wrong: 'danger', unreviewed: 'default' };
const RUN_TONE: Record<SensAIRun['status'], 'ok' | 'running' | 'neutral' | 'danger'> = { done: 'ok', running: 'running', queued: 'running', cancelled: 'neutral', failed: 'danger' };

/** Confidence bar: the bar carries the bucket colour, the percentage stays plain text. */
export function ConfidenceBar({ v }: { v?: SensAIVerdict }) {
  if (!v) return <span className="text-muted">—</span>;
  return (
    <span className="inline-flex items-center gap-2 w-full" data-testid="ai-confidence">
      <span className="h-1.5 flex-1 min-w-[40px] rounded-full bg-surface-2 overflow-hidden">
        <span className={`block h-full ${BUCKET_BAR[v.verdict] || BUCKET_BAR.review}`} style={{ width: `${Math.max(3, v.confidence)}%` }} />
      </span>
      <span className="font-medium tabular-nums text-foreground">{fmtPct(v.confidence, 0)}</span>
    </span>
  );
}

export default function AIReviewTab({ canEdit, canAsk }: { canEdit: boolean; canAsk: boolean }) {
  const { t, locale } = useI18n();
  const reasonTitle = (r: SensAIResult) => {
    const x = reasonFor(t, locale, r.ai, r);
    return x.hover ? `${x.text}\n${x.hover}` : x.text;
  };
  const toast = useToast();
  const lang = locale === 'en' ? 'en' : 'tr';
  const [bucket, setBucket] = useState<'' | Bucket | 'unreviewed' | 'decided'>('');
  const [q, setQ] = useState('');
  const [label, setLabel] = useState('');
  const [source, setSource] = useState('');
  const [size, setSize] = useState(25);
  const [page, setPage] = useState(0);
  const [selected, setSelected] = useState<Record<string, SensAIResult>>({});
  const [detail, setDetail] = useState<SensAIResult | null>(null);
  const [showSettings, setShowSettings] = useState(false);
  const [showStart, setShowStart] = useState(false);
  const [fpOpen, setFpOpen] = useState(false);
  const [busy, setBusy] = useState('');
  const [view, setView] = useState<'queue' | 'all'>('queue');
  const [queueTick, setQueueTick] = useState(0);
  const dq = useDebounced(q);

  const st = useApi<SensAIStatus>(`${BASE}/status`, 5000);
  const s = st.data;
  const running = !!s?.active;
  const filters = { bucket, q: dq, label, source };
  const list = useApi<{ total: number; results: SensAIResult[] }>(view === 'all' ? `${BASE}/results${qs({ ...filters, limit: size, offset: page * size })}` : null, running ? 10000 : 0);
  const rows = list.data?.results || [];
  const total = list.data?.total || 0;
  const pages = Math.max(1, Math.ceil(total / size));
  const nSel = Object.keys(selected).length;
  useEffect(() => setPage(0), [bucket, dq, label, source, size]);
  // Refresh the list when the running review finishes.
  const activeID = s?.active?.id;
  useEffect(() => {
    if (!activeID) void list.reload();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [activeID]);

  const reloadAll = () => {
    void st.reload();
    void list.reload();
    setQueueTick((n) => n + 1);
  };

  const decide = async (decision: 'confirmed' | 'false_positive', items: SensAIResult[], reason = '') => {
    setBusy(decision);
    const r = await apiCallRaw('POST', `${BASE}/decide`, { keys: items.map(apiKey), decision, reason });
    setBusy('');
    if (!r.ok) {
      toast(errText(r), 'error');
      return false;
    }
    const errs = r.json?.errors || [];
    if (errs.length) toast(t('sensReview.bulk.partial', { n: r.json.applied, e: errs.length, msg: errs[0].error }), 'error');
    else toast(t('sensReview.bulk.done', { n: r.json.applied }), 'success');
    setSelected({});
    reloadAll();
    return true;
  };

  const rerun = async (items: SensAIResult[]) => {
    setBusy('rerun');
    const r = await apiCallRaw('POST', `${BASE}/runs`, { kind: 'selected', keys: items.map(apiKey), lang });
    setBusy('');
    if (!r.ok) {
      toast(errText(r), 'error');
      return;
    }
    toast(t('sensReview.run.started', { n: r.json?.total ?? items.length }), 'success');
    setSelected({});
    reloadAll();
  };

  const cancel = async () => {
    if (!s?.active) return;
    setBusy('cancel');
    const r = await apiCallRaw('POST', `${BASE}/runs/${s.active.id}/cancel`);
    setBusy('');
    if (!r.ok) toast(errText(r), 'error');
    // A queued run is cancelled at once; a running one stops when the batch in the model finishes (minutes on the local model).
    else toast(t(r.json?.status === 'cancelled' ? 'sensReview.run.cancelled' : 'sensReview.run.cancelRequested'), 'success');
    reloadAll();
  };

  const modeText = (m?: Mode, local = false) => t(`sensReview.mode.${local && m === 'raw' ? 'rawRows' : m || 'none'}`);
  const polText = (p?: string) => (p ? t(`sensReview.policy.${p}`) : '');
  const external = s?.settings.engine === 'active' && !!s.external;
  const engineName = external && s?.external ? `${s.external.provider} (${polText(s.external.policy)})` : t('sensReview.engineLocalName');
  const sentMode = external ? s?.external?.mode : s?.local_mode;

  const cards: { id: Bucket | 'unreviewed'; n: number; hint: string }[] = s
    ? [
        { id: 'correct', n: s.summary.buckets.correct || 0, hint: t('sensReview.bucket.correctHint') },
        { id: 'review', n: s.summary.buckets.review || 0, hint: t('sensReview.bucket.reviewHint') },
        { id: 'wrong', n: s.summary.buckets.wrong || 0, hint: t('sensReview.bucket.wrongHint') },
        { id: 'unreviewed', n: s.summary.unreviewed || 0, hint: t('sensReview.bucket.unreviewedHint') },
      ]
    : [];
  // Top classes of a bucket, one per line in the tile's hint.
  const labelsOf = (id: string) =>
    Object.entries(s?.summary.by_label || {})
      .map(([l, m]) => [l, m[id] || 0] as const)
      .filter(([, n]) => n > 0)
      .sort((a, b) => b[1] - a[1])
      .slice(0, 4);

  if (st.error && !s) return <ErrorBox error={st.error} onRetry={st.reload} />;

  const toggleRow = (r: SensAIResult) => {
    const k = keyOf(r);
    const next = { ...selected };
    if (next[k]) delete next[k];
    else next[k] = r;
    setSelected(next);
  };
  const allSelected = rows.length > 0 && rows.every((r) => selected[keyOf(r)]);
  const toggleAll = () => {
    const next = { ...selected };
    rows.forEach((r) => (allSelected ? delete next[keyOf(r)] : (next[keyOf(r)] = r)));
    setSelected(next);
  };

  return (
    <>
      <Panel
        rule
        title={
          <span className="inline-flex items-center gap-2">
            {t('sensReview.title')}
            {s && <StatusBadge tone={s.settings.enabled ? 'ok' : 'neutral'} label={s.settings.enabled ? t('sensReview.on') : t('sensReview.off_')} testId="ai-review-state" />}
            {s?.settings.enabled && s.settings.auto_new && <StatusBadge tone="info" label={t('sensReview.settings.autoOn')} />}
          </span>
        }
        info={t('sensReview.subtitle')}
        actions={
          <div className="flex items-center gap-2">
            <SegmentedFilter
              label={t('assurance.sensitive.viewLabel')}
              value={view}
              onChange={(v) => setView(v as 'queue' | 'all')}
              testId="ai-review-view"
              options={(['queue', 'all'] as const).map((v) => ({ id: v, label: t(`sensReview.view.${v}`), testId: `ai-view-${v}` }))}
            />
            {canEdit && s?.settings.enabled && (
              <Btn variant={view === 'queue' ? 'secondary' : 'primary'} onClick={() => setShowStart(true)} disabled={running} testId="ai-review-start">
                <Play className="w-3.5 h-3.5" /> {t('sensReview.run.start')}
              </Btn>
            )}
            {canEdit && (
              <RowActions
                testId="ai-review-more"
                items={[{ id: 'settings', label: t('sensReview.settings.button'), icon: Settings2, onSelect: () => setShowSettings(true), testId: 'ai-review-settings' }]}
              />
            )}
          </div>
        }
        className="fit:flex-1 fit:min-h-0 fit:flex fit:flex-col"
        bodyClassName="p-3 space-y-3 fit:flex-1 fit:min-h-0 fit:flex fit:flex-col"
      >
        {!s ? (
          <SkeletonTable rows={6} cols={5} className="border-0" />
        ) : (
          <>
            {!s.settings.enabled && (
              <div className="shrink-0 flex flex-wrap items-center gap-x-4 gap-y-2 border-b border-border pb-2 text-sm" data-testid="ai-review-off">
                <p className="font-medium text-foreground">
                  {t('sensReview.off.title')}
                  <InfoHint text={t('sensReview.off.body')} guide="using/assurance/sensitive-data/" className="ml-1" />
                </p>
                {canEdit ? (
                  <Btn variant="primary" size="sm" onClick={() => setShowSettings(true)} testId="ai-review-enable">
                    {t('sensReview.off.enable')}
                  </Btn>
                ) : (
                  <p className="text-xs text-muted">{t('sensReview.off.adminOnly')}</p>
                )}
              </div>
            )}
            <MetaList
              className="shrink-0"
              testId="ai-review-engine"
              items={[
                { label: t('sensReview.detail.model'), value: engineName },
                { label: t('sensReview.detail.sent'), value: modeText(sentMode, !external) },
                {
                  label: t('sensReview.run.lastLabel'),
                  hidden: !s.last || !!s.active,
                  value: s.last ? (
                    <span className="inline-flex flex-wrap items-center gap-1.5">
                      {fmtTime(s.last.finished_at || s.last.created_at)}
                      <StatusBadge tone={RUN_TONE[s.last.status] || 'neutral'} label={t(`sensReview.run.status.${s.last.status}`)} />
                      {s.last.failed > 0 && <StatusBadge tone="warn" label={t('sensReview.run.failedPart', { n: fmtNum(s.last.failed) })} />}
                    </span>
                  ) : null,
                },
                { label: t('sensReview.run.reviewedLabel'), hidden: !s.last || !!s.active, value: s.last ? `${fmtNum(s.last.done)} / ${fmtNum(s.last.total)}` : null },
              ]}
            />
            {s.active && <RunProgress run={s.active} canEdit={canEdit} onCancel={cancel} busy={busy === 'cancel'} />}
            {view === 'queue' && <AIReviewQueue key={queueTick} canEdit={canEdit} running={running} onChanged={() => void st.reload()} onOpen={(r) => setDetail(r)} />}
            {view === 'all' && (
              <>
                <KpiRow className="shrink-0 grid-cols-2 lg:grid-cols-4" testId="ai-review-buckets">
                  {cards.map((c) => {
                    const pct = s.summary.total ? Math.round((c.n / s.summary.total) * 100) : 0;
                    const top = labelsOf(c.id);
                    return (
                      <Kpi
                        compact
                        key={c.id}
                        label={t(`sensReview.bucket.${c.id}`)}
                        hint={
                          <span className="block space-y-0.5">
                            <span className="block">{c.hint}</span>
                            {top.map(([l, n]) => (
                              <span key={l} className="flex justify-between gap-4">
                                <span>{l}</span>
                                <b className="tabular-nums">{fmtNum(n)}</b>
                              </span>
                            ))}
                          </span>
                        }
                        value={fmtNum(c.n)}
                        tone={BUCKET_KPI[c.id]}
                        sub={t('sensReview.bucket.share', { p: fmtPct(pct, 0) })}
                        active={bucket === c.id}
                        onClick={() => setBucket(bucket === c.id ? '' : c.id)}
                        testId={`ai-bucket-${c.id}`}
                      />
                    );
                  })}
                </KpiRow>
                <Toolbar
                  testId="ai-review-filters"
                  search={{ value: q, onChange: setQ, placeholder: t('sensReview.searchPh'), widthClass: 'w-72' }}
                  filters={
                    <>
                      <FilterSelect label={t('sensReview.col.label')} value={label} onChange={setLabel} options={LABELS.map((l) => ({ value: l, label: l }))} width="w-36" />
                      <FilterSelect
                        label={t('assurance.sensitive.findings.colSource')}
                        value={source}
                        onChange={setSource}
                        width="w-48"
                        options={[
                          { value: 'scan', label: t('assurance.sensitive.findings.sourceScan') },
                          { value: 'log', label: t('assurance.sensitive.findings.sourceLog') },
                        ]}
                      />
                    </>
                  }
                  meta={canEdit && nSel > 0 ? undefined : t('assurance.common.rangeOf', { a: total === 0 ? 0 : page * size + 1, b: Math.min(total, (page + 1) * size), n: fmtNum(total) })}
                />
                {canEdit && nSel > 0 && (
                  <div className="shrink-0 flex flex-wrap items-center gap-2 border-y border-border py-2 text-sm" data-testid="ai-review-bulk">
                    <span className="font-medium">{t('sensReview.bulk.selected', { n: nSel })}</span>
                    <Btn size="sm" onClick={() => void decide('confirmed', Object.values(selected))} loading={busy === 'confirmed'} testId="ai-bulk-confirm">
                      <Check className="w-3.5 h-3.5" /> {t('sensReview.bulk.confirm')}
                    </Btn>
                    <Btn size="sm" variant="danger" onClick={() => setFpOpen(true)} testId="ai-bulk-fp">
                      <ShieldOff className="w-3.5 h-3.5" /> {t('sensReview.bulk.fp')}
                    </Btn>
                    <Btn size="sm" onClick={() => void rerun(Object.values(selected))} loading={busy === 'rerun'} disabled={running || !s.settings.enabled} testId="ai-bulk-rerun">
                      <RefreshCw className="w-3.5 h-3.5" /> {t('sensReview.bulk.rerun')}
                    </Btn>
                    <Btn size="sm" variant="ghost" onClick={() => setSelected({})}>
                      <X className="w-3.5 h-3.5" /> {t('sensReview.bulk.clear')}
                    </Btn>
                  </div>
                )}
                {list.error && !list.data ? (
                  <ErrorBox error={list.error} onRetry={list.reload} />
                ) : (
                  <>
                    <div className="fit:flex-1 fit:min-h-0 overflow-auto custom-scrollbar" data-testid="ai-review-table">
                      {list.loading && !list.data ? (
                        <SkeletonTable rows={8} cols={5} className="border-0" />
                      ) : (
                        <DataTable
                          dense
                          stickyHeader
                          rows={rows}
                          rowKey={(r) => keyOf(r)}
                          rowTestId="ai-review-row"
                          emptyTitle={t('sensReview.none')}
                          onRowClick={setDetail}
                          rowLabel={(r) => `${objectOf(r)}.${r.column}`}
                          selectable={canEdit ? { isSelected: (r) => !!selected[keyOf(r)], onToggleRow: toggleRow, allSelected, onToggleAll: toggleAll } : undefined}
                          rowActions={canAsk ? (r) => <AskButton f={r} disabled={!s.settings.enabled} lang={lang} compact onDone={reloadAll} /> : undefined}
                          columns={[
                            {
                              key: 'finding',
                              header: t('sensReview.col.finding'),
                              render: (r) => (
                                <span className="block min-w-0 max-w-[320px]" title={`${objectOf(r)}.${r.column}\n${ruleText(t, r.rule_id, 'name', r.rule)}`}>
                                  <span className="block truncate font-mono text-xs">
                                    {objectOf(r)}.<b className="font-medium text-foreground">{r.column}</b>
                                  </span>
                                  <span className="block truncate text-xs text-muted">{ruleText(t, r.rule_id, 'name', r.rule)}</span>
                                  {/* On a phone the confidence and reason columns are off-screen: a short verdict stays under the finding. */}
                                  {r.ai && (
                                    <span className="sm:hidden block truncate text-xs" data-testid="ai-row-mobile-verdict">
                                      <b className="tabular-nums">{fmtPct(r.ai.confidence, 0)}</b> {reasonFor(t, locale, r.ai, r).text}
                                    </span>
                                  )}
                                </span>
                              ),
                            },
                            {
                              key: 'label',
                              header: t('sensReview.col.label'),
                              render: (r) => {
                                const sug = r.ai?.suggested_label && r.ai.suggested_label !== r.label ? r.ai.suggested_label : '';
                                return (
                                  <span className="inline-flex items-center gap-1.5">
                                    <span className="font-medium">{r.label}</span>
                                    {sug && <StatusBadge tone="warn" dot={false} label={`→ ${sug}`} title={t('sensReview.suggested', { l: sug })} />}
                                  </span>
                                );
                              },
                            },
                            { key: 'confidence', header: t('sensReview.col.confidence'), className: 'w-32', render: (r) => <ConfidenceBar v={r.ai} /> },
                            {
                              key: 'reason',
                              header: t('sensReview.col.reason'),
                              render: (r) => (
                                <span className="block max-w-[380px] truncate" title={r.ai ? reasonTitle(r) : ''}>
                                  {r.ai ? reasonFor(t, locale, r.ai, r).text || '—' : <span className="text-muted">{t('sensReview.detail.notReviewed')}</span>}
                                </span>
                              ),
                            },
                            {
                              key: 'decision',
                              header: t('sensReview.col.decision'),
                              render: (r) => (r.ai?.decision ? <StatusBadge tone={r.ai.decision === 'confirmed' ? 'ok' : r.ai.decision === 'false_positive' ? 'danger' : 'neutral'} label={t(`sensReview.decision.${r.ai.decision}`)} /> : <span className="text-muted">—</span>),
                            },
                          ]}
                        />
                      )}
                    </div>
                    <div className="shrink-0 flex flex-wrap items-center justify-end gap-2 text-xs text-muted" data-testid="ai-review-pager">
                      <span>{t('assurance.sensitive.findings.perPage')}</span>
                      <span className="w-20">
                        <Select ariaLabel={t('assurance.sensitive.findings.perPage')} value={String(size)} onChange={(v) => setSize(Number(v))} options={PAGE_SIZES.map((n) => ({ value: String(n), label: String(n) }))} />
                      </span>
                      <Btn size="sm" disabled={page === 0} onClick={() => setPage((p) => Math.max(0, p - 1))}>
                        {t('assurance.common.prev')}
                      </Btn>
                      <span className="whitespace-nowrap">{t('assurance.sensitive.findings.page', { p: page + 1, n: pages })}</span>
                      <Btn size="sm" disabled={page + 1 >= pages} onClick={() => setPage((p) => p + 1)}>
                        {t('assurance.common.next')}
                      </Btn>
                    </div>
                    {!canEdit && <p className="shrink-0 text-xs text-muted">{t('sensReview.adminOnly')}</p>}
                  </>
                )}
              </>
            )}
          </>
        )}
      </Panel>
      {s && showSettings && <SettingsModal status={s} onClose={() => setShowSettings(false)} onSaved={reloadAll} />}
      {s && showStart && (
        <StartModal
          status={s}
          selected={Object.values(selected)}
          filter={{ label, source }}
          lang={lang}
          onClose={() => setShowStart(false)}
          onStarted={() => {
            setShowStart(false);
            setSelected({});
            reloadAll();
          }}
        />
      )}
      {fpOpen && (
        <FPConfirm
          n={nSel}
          busy={busy === 'false_positive'}
          onClose={() => setFpOpen(false)}
          onConfirm={async (reason) => {
            if (await decide('false_positive', Object.values(selected), reason)) setFpOpen(false);
          }}
        />
      )}
      {detail && (
        <DetailModal
          r={detail}
          canEdit={canEdit}
          canAsk={canAsk}
          enabled={!!s?.settings.enabled}
          lang={lang}
          busy={busy}
          onClose={() => setDetail(null)}
          onDecide={async (d, reason) => {
            if (await decide(d, [detail], reason)) setDetail(null);
          }}
          onAsked={(v) => {
            setDetail({ ...detail, ai: v });
            reloadAll();
          }}
        />
      )}
    </>
  );
}

function RunProgress({ run, canEdit, onCancel, busy }: { run: SensAIRun; canEdit: boolean; onCancel: () => void; busy: boolean }) {
  const { t } = useI18n();
  const pct = run.total ? Math.round((run.done / run.total) * 100) : 0;
  return (
    <div className="shrink-0 border-b border-border pb-2 text-sm space-y-2" data-testid="ai-review-progress">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <span className="inline-flex flex-wrap items-center gap-2 font-medium text-foreground">
          <StatusBadge status={run.status} label={t(`sensReview.run.status.${run.status}`)} />
          {run.status === 'queued' ? t('sensReview.run.queued', { n: fmtNum(run.total) }) : t('sensReview.run.running', { d: fmtNum(run.done), n: fmtNum(run.total) })}
          {run.failed > 0 && <StatusBadge tone="warn" label={t('sensReview.run.failedPart', { n: fmtNum(run.failed) })} />}
        </span>
        {run.cancel_requested ? (
          <StatusBadge tone="neutral" label={t('sensReview.run.cancelPending')} testId="ai-review-cancel-requested" />
        ) : (
          canEdit && (
            <Btn size="sm" onClick={onCancel} loading={busy} testId="ai-review-cancel">
              <Square className="w-3.5 h-3.5" /> {t('sensReview.run.cancel')}
            </Btn>
          )
        )}
      </div>
      <div className="h-2 rounded-full bg-surface-2 overflow-hidden" role="progressbar" aria-valuenow={pct} aria-valuemin={0} aria-valuemax={100}>
        <div className="h-full bg-primary transition-all" style={{ width: `${pct}%` }} />
      </div>
      {run.error && <Notice>{t('sensReview.run.paused')}</Notice>}
    </div>
  );
}

/** "Ask the assistant": has one finding assessed now (also used in the finding detail of the Findings tab). */
export function AskButton({ f, disabled, lang, compact = false, onDone }: { f: SensitiveFinding; disabled: boolean; lang: string; compact?: boolean; onDone?: (v: SensAIVerdict) => void }) {
  const { t } = useI18n();
  const toast = useToast();
  const [busy, setBusy] = useState(false);
  const aj = useAIJob<SensAIVerdict>('sens_explain', `${f.source}:${f.db_name}.${f.object}.${f.column}/${f.rule_id}`);
  const ask = async () => {
    setBusy(true);
    // On the local model one prompt with raw values and table rows can take minutes: a job plus polling, no overall time limit; the job keeps
    // running on the server when the dialog closes. An external provider answers at once.
    const o = await aj.run(`${BASE}/explain`, { ...apiKey(f), lang });
    setBusy(false);
    if (!o || o.cancelled) return;
    if (!o.ok) {
      toast(o.status === 409 ? t('sensReview.ask.disabled') : (apiErrorText(o.error) || `HTTP ${o.status}`), 'error');
      return;
    }
    const v = o.data as SensAIVerdict;
    toast(t('sensReview.ask.result', { c: v.confidence, v: t(`sensReview.verdict.${v.verdict}`) }), 'success');
    onDone?.(v);
  };
  if (compact) {
    return (
      <button
        type="button"
        onClick={ask}
        disabled={disabled || busy}
        title={disabled ? t('sensReview.ask.disabled') : busy ? t('sensReview.ask.busy') : t('sensReview.ask.hint')}
        aria-label={busy ? t('sensReview.ask.busy') : t('sensReview.ask.button')}
        data-testid="ai-ask"
        className="inline-flex items-center justify-center w-7 h-7 rounded-md text-primary hover:bg-primary/10 disabled:opacity-40 disabled:cursor-not-allowed"
      >
        <Bot className="w-4 h-4" />
      </button>
    );
  }
  return (
    <>
      <Btn onClick={ask} loading={busy} disabled={disabled} title={disabled ? t('sensReview.ask.disabled') : t('sensReview.ask.hint')} testId="ai-ask">
        <Bot className="w-3.5 h-3.5" /> {busy ? t('sensReview.ask.busy') : t('sensReview.ask.button')}
      </Btn>
      {aj.busy && <LocalModelNotice job={aj.job} slow={aj.slow} startedAt={aj.startedAt} onCancel={aj.job ? () => void aj.cancel() : undefined} />}
    </>
  );
}

function DetailModal({
  r,
  canEdit,
  canAsk,
  enabled,
  lang,
  busy,
  onClose,
  onDecide,
  onAsked,
}: {
  r: SensAIResult;
  canEdit: boolean;
  canAsk: boolean;
  enabled: boolean;
  lang: string;
  busy: string;
  onClose: () => void;
  onDecide: (d: 'confirmed' | 'false_positive', reason: string) => void;
  onAsked: (v: SensAIVerdict) => void;
}) {
  const { t, locale } = useI18n();
  const [reason, setReason] = useState('');
  const v = r.ai;
  const rule = ruleText(t, r.rule_id, 'name', r.rule);
  const why =
    r.how === 'value'
      ? t('assurance.sensitive.fp.whyValue', { r: rule, m: r.matches, n: r.sampled, p: r.ratio, s: matchedText(r.matched, locale) })
      : r.how === 'context'
        ? t('assurance.sensitive.fp.whyContext', { r: rule, c: matchedText(r.matched, locale) })
        : t('assurance.sensitive.fp.whyName', { r: rule, w: matchedText(r.matched, locale).replace(/^=/, ''), c: r.column });
  return (
    <Modal
      open
      onClose={onClose}
      wide
      title={t('sensReview.detail.title', { c: `${objectOf(r)}.${r.column}` })}
      footer={
        <>
          <Btn onClick={onClose}>{t('assurance.common.close')}</Btn>
          {canAsk && <AskButton f={r} disabled={!enabled} lang={lang} onDone={onAsked} />}
          {canEdit && v && (
            <Btn onClick={() => onDecide('confirmed', '')} loading={busy === 'confirmed'} testId="ai-detail-confirm">
              <Check className="w-3.5 h-3.5" /> {t('sensReview.bulk.confirm')}
            </Btn>
          )}
          {canEdit && (
            <Btn variant="danger" onClick={() => onDecide('false_positive', reason)} loading={busy === 'false_positive'} testId="ai-detail-fp">
              <ShieldOff className="w-3.5 h-3.5" /> {t('sensReview.bulk.fp')}
            </Btn>
          )}
        </>
      }
    >
      <div className="grid grid-cols-1 lg:grid-cols-2 gap-4 text-sm">
        <div className="space-y-3">
          <MetaList
            layout="grid"
            testId="ai-detail-meta"
            items={[
              { label: t('assurance.sensitive.scan.colWhere'), value: <span className="font-mono break-all">{objectOf(r)}</span> },
              { label: t('assurance.sensitive.scan.colColumn'), value: <span className="font-mono">{r.column}</span> },
              { label: t('assurance.sensitive.fp.location'), value: r.location || '—' },
              { label: t('assurance.sensitive.scan.colEngine'), value: engineLabel((r.engine || '').toLowerCase()) },
              {
                label: t('assurance.sensitive.colLabels'),
                value: (
                  <span className="inline-flex items-center gap-2">
                    <span className="font-medium">{r.label}</span>
                    <LevelBadge level={r.level} suffix={<span className="tabular-nums">{r.score}</span>} />
                  </span>
                ),
              },
            ]}
          />
          <div className="pt-3 border-t border-border">
            <div className="font-medium mb-1">{t('sensReview.detail.evidence')}</div>
            <p className="leading-relaxed">{why}</p>
          </div>
        </div>
        <div className="space-y-3">
          <div className="space-y-2" data-testid="ai-detail-assessment">
            <div className="font-medium">{t('sensReview.detail.assessment')}</div>
            {v ? (
              <>
                <ConfidenceBar v={v} />
                <p className="text-sm leading-relaxed text-foreground" title={reasonFor(t, locale, v, r).hover || undefined}>{reasonFor(t, locale, v, r).text || '—'}</p>
                {v.suggested_label && v.suggested_label !== r.label && <StatusBadge tone="warn" dot={false} label={t('sensReview.suggested', { l: v.suggested_label })} />}
                <MetaList
                  layout="grid"
                  items={[
                    {
                      label: t('sensReview.detail.model'),
                      value: (
                        <span className="inline-flex flex-wrap items-center gap-1.5">
                          {v.model || '—'}
                          <StatusBadge tone="neutral" dot={false} label={v.engine === 'external' ? t('sensReview.detail.engineExternal') : t('sensReview.detail.engineLocal')} />
                        </span>
                      ),
                    },
                    { label: t('sensReview.detail.sent'), value: t(`sensReview.mode.${v.engine === 'local' && v.sample_mode === 'raw' ? 'rawRows' : v.sample_mode || 'none'}`) },
                    { label: t('sensReview.detail.reviewedAt'), value: fmtTime(v.reviewed_at) },
                    {
                      label: t('sensReview.col.decision'),
                      hidden: !v.decision,
                      value: v.decision ? <StatusBadge tone={v.decision === 'confirmed' ? 'ok' : v.decision === 'false_positive' ? 'danger' : 'neutral'} label={t(`sensReview.decision.${v.decision}`)} /> : null,
                    },
                    { label: t('sensReview.detail.decidedBy'), hidden: !v.decision, value: v.decided_by },
                    { label: t('sensReview.detail.decidedAt'), hidden: !v.decision || !v.decided_at, value: v.decided_at ? fmtTime(v.decided_at) : null },
                  ]}
                />
              </>
            ) : (
              <p className="text-muted">{t('sensReview.detail.notReviewed')}</p>
            )}
          </div>
          {canEdit && (
            <Field label={t('sensReview.detail.reason')}>
              <Textarea value={reason} rows={2} onChange={setReason} placeholder={t('sensReview.detail.reasonPh')} />
            </Field>
          )}
        </div>
      </div>
    </Modal>
  );
}

function FPConfirm({ n, busy, onClose, onConfirm }: { n: number; busy: boolean; onClose: () => void; onConfirm: (reason: string) => void }) {
  const { t } = useI18n();
  const [reason, setReason] = useState('');
  return (
    <Modal
      open
      onClose={onClose}
      title={t('sensReview.bulk.fp')}
      footer={
        <>
          <Btn onClick={onClose}>{t('assurance.common.cancel')}</Btn>
          <Btn variant="danger" onClick={() => onConfirm(reason)} loading={busy} testId="ai-fp-confirm">
            <ShieldOff className="w-3.5 h-3.5" /> {t('sensReview.bulk.fp')}
          </Btn>
        </>
      }
    >
      <div className="space-y-3 text-sm">
        <p className="leading-relaxed">{t('sensReview.bulk.fpConfirm', { n })}</p>
        <Field label={t('sensReview.detail.reason')}>
          <Textarea value={reason} rows={2} onChange={setReason} placeholder={t('sensReview.detail.reasonPh')} />
        </Field>
      </div>
    </Modal>
  );
}

function StartModal({
  status,
  selected,
  filter,
  lang,
  onClose,
  onStarted,
}: {
  status: SensAIStatus;
  selected: SensAIResult[];
  filter: { label: string; source: string };
  lang: string;
  onClose: () => void;
  onStarted: () => void;
}) {
  const { t } = useI18n();
  const toast = useToast();
  const [kind, setKind] = useState<'unreviewed' | 'all' | 'selected'>(selected.length > 0 ? 'selected' : 'unreviewed');
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  const n = kind === 'selected' ? selected.length : kind === 'all' ? status.summary.total : status.summary.unreviewed;
  const filterText = [filter.label, filter.source && t(filter.source === 'scan' ? 'assurance.sensitive.findings.sourceScan' : 'assurance.sensitive.findings.sourceLog')].filter(Boolean).join(', ');
  // Rough estimate for the local model: a prompt of one batch takes about two minutes; a large model is much faster.
  const minutes = Math.max(1, Math.ceil(((n / Math.max(1, status.settings.batch_size)) * 130) / 60));
  const start = async () => {
    setBusy(true);
    setErr('');
    const body: Record<string, unknown> = { kind, lang };
    if (kind === 'selected') body.keys = selected.map(apiKey);
    else Object.assign(body, { label: filter.label, source: filter.source });
    const r = await apiCallRaw('POST', `${BASE}/runs`, body);
    setBusy(false);
    if (!r.ok) {
      setErr(errText(r));
      return;
    }
    toast(t('sensReview.run.started', { n: fmtNum(r.json?.total ?? n) }), 'success');
    onStarted();
  };
  const opt = (id: typeof kind, text: string, disabled = false) => (
    <label className={`flex items-center gap-2 ${disabled ? 'opacity-50' : 'cursor-pointer'}`}>
      <input type="radio" name="ai-run-kind" checked={kind === id} disabled={disabled} onChange={() => setKind(id)} /> {text}
    </label>
  );
  return (
    <Modal
      open
      onClose={onClose}
      title={t('sensReview.run.title')}
      footer={
        <>
          <Btn onClick={onClose}>{t('assurance.common.cancel')}</Btn>
          <Btn variant="primary" onClick={start} loading={busy} disabled={n === 0} testId="ai-run-go">
            <Play className="w-3.5 h-3.5" /> {t('sensReview.run.start')}
          </Btn>
        </>
      }
    >
      <div className="space-y-3 text-sm" data-testid="ai-run-modal">
        {err && <ErrorBox error={err} />}
        <div role="radiogroup" className="space-y-1.5">
          {opt('unreviewed', t('sensReview.run.scopeUnreviewed', { n: fmtNum(status.summary.unreviewed) }), status.summary.unreviewed === 0)}
          {opt('all', t('sensReview.run.scopeAll', { n: fmtNum(status.summary.total) }))}
          {opt('selected', t('sensReview.run.scopeSelected', { n: fmtNum(selected.length) }), selected.length === 0)}
        </div>
        {kind !== 'selected' && filterText && <p className="text-muted">{t('sensReview.run.filterNote', { f: filterText })}</p>}
        <p className="text-muted">{t('sensReview.run.estimate', { m: fmtNum(minutes) })}</p>
      </div>
    </Modal>
  );
}

function SettingsModal({ status, onClose, onSaved }: { status: SensAIStatus; onClose: () => void; onSaved: () => void }) {
  const { t } = useI18n();
  const toast = useToast();
  const [c, setC] = useState<SensAISettings>(status.settings);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  const ext = status.external;
  // What the chosen mode really sends to the local model and (if any) the large model; the same rule as the server's sensAIModeFor.
  const capped = useMemo(() => {
    if (!ext) return null;
    const limit: Mode = ext.policy === 'strict' ? 'none' : ext.policy === 'smart' ? 'shape' : 'raw';
    const rank = { none: 0, shape: 1, raw: 2 } as const;
    return rank[c.samples] < rank[limit] ? c.samples : limit;
  }, [ext, c.samples]);
  const save = async () => {
    setBusy(true);
    setErr('');
    const r = await apiCallRaw('PUT', `${BASE}/settings`, c);
    setBusy(false);
    if (!r.ok) {
      setErr(errText(r));
      return;
    }
    toast(t('sensReview.settings.saved'), 'success');
    onSaved();
    onClose();
  };
  const num = (k: 'sample_rows' | 'batch_size' | 'per_minute' | 'auto_max_items' | 'auto_per_hour' | 'auto_max_queue', min: number, maxV: number, def = min) => (
    <TextInput type="number" min={min} max={maxV} value={c[k] ?? def} onChange={(e) => setC({ ...c, [k]: Math.max(min, Math.min(maxV, Number(e.target.value) || min)) })} />
  );
  const radio = (name: string, checked: boolean, onChange: () => void, title: string, hint: string, testId: string) => (
    <div className="flex items-start gap-1">
      <label className="flex items-start gap-2 cursor-pointer" data-testid={testId}>
        <input type="radio" name={name} className="mt-0.5" checked={checked} onChange={onChange} />
        <span className="font-medium text-foreground">{title}</span>
      </label>
      <InfoHint text={hint} />
    </div>
  );
  return (
    <Modal
      open
      onClose={onClose}
      wide
      title={t('sensReview.settings.title')}
      footer={
        <>
          <Btn onClick={onClose}>{t('assurance.common.cancel')}</Btn>
          <Btn variant="primary" onClick={save} loading={busy} testId="ai-settings-save">
            {t('sensReview.settings.save')}
          </Btn>
        </>
      }
    >
      <div className="grid grid-cols-1 lg:grid-cols-2 gap-4 text-sm" data-testid="ai-settings">
        {err && <div className="lg:col-span-2"><ErrorBox error={err} /></div>}
        <div className="space-y-3">
          <div className="flex items-start gap-1 pb-2 border-b border-border">
            <label className="flex items-start gap-2 cursor-pointer">
              <input type="checkbox" className="mt-0.5" checked={c.enabled} onChange={(e) => setC({ ...c, enabled: e.target.checked })} data-testid="ai-settings-enabled" />
              <span className="font-medium text-foreground">{t('sensReview.settings.enabled')}</span>
            </label>
            <InfoHint text={t('sensReview.settings.enabledHint')} />
          </div>
          <fieldset className="space-y-2">
            <legend className="font-medium mb-1">{t('sensReview.settings.engine')}</legend>
            {radio('ai-engine', c.engine === 'local', () => setC({ ...c, engine: 'local' }), t('sensReview.settings.engineLocal'), t('sensReview.settings.engineLocalHint'), 'ai-engine-local')}
            {radio(
              'ai-engine',
              c.engine === 'active',
              () => setC({ ...c, engine: 'active' }),
              t('sensReview.settings.engineActive'),
              ext ? t('sensReview.settings.engineActiveHint', { p: `${ext.provider} (${ext.model})`, pol: t(`sensReview.policy.${ext.policy}`) }) : t('sensReview.settings.engineActiveNone'),
              'ai-engine-active',
            )}
          </fieldset>
          <div className="grid grid-cols-3 gap-2">
            <Field label={t('sensReview.settings.sampleRows')}>{num('sample_rows', 1, 10)}</Field>
            <Field label={t('sensReview.settings.batchSize')}>{num('batch_size', 1, 20)}</Field>
            <Field label={t('sensReview.settings.perMinute')}>{num('per_minute', 1, 120)}</Field>
          </div>
          <div className="space-y-2 pt-2 border-t border-border" data-testid="ai-settings-auto">
            <div className="flex items-start gap-1">
              <label className="flex items-start gap-2 cursor-pointer">
                <input type="checkbox" className="mt-0.5" checked={!!c.auto_new} onChange={(e) => setC({ ...c, auto_new: e.target.checked })} data-testid="ai-settings-auto-new" />
                <span className="font-medium text-foreground">{t('sensReview.settings.autoNew')}</span>
              </label>
              <InfoHint text={t('sensReview.settings.autoNewHint')} />
            </div>
            {c.auto_new && (
              <div className="grid grid-cols-3 gap-2">
                <Field label={t('sensReview.settings.autoMaxItems')}>{num('auto_max_items', 1, 200, 40)}</Field>
                <Field label={t('sensReview.settings.autoPerHour')}>{num('auto_per_hour', 1, 12, 2)}</Field>
                <Field label={t('sensReview.settings.autoMaxQueue')} info={t('sensReview.settings.autoMaxQueueHint')}>{num('auto_max_queue', 0, 24, 2)}</Field>
              </div>
            )}
          </div>
        </div>
        <div className="space-y-3">
          <fieldset className="space-y-2" data-testid="ai-local-samples">
            <legend className="font-medium mb-1">{t('sensReview.settings.localSamples')}</legend>
            {radio('ai-local-samples', c.local_samples === 'raw', () => setC({ ...c, local_samples: 'raw' }), t('sensReview.settings.localRaw'), t('sensReview.settings.localRawHint'), 'ai-local-raw')}
            {radio('ai-local-samples', c.local_samples === 'shape', () => setC({ ...c, local_samples: 'shape' }), t('sensReview.settings.localShape'), t('sensReview.settings.samplesShapeHint'), 'ai-local-shape')}
            {radio('ai-local-samples', c.local_samples === 'none', () => setC({ ...c, local_samples: 'none' }), t('sensReview.settings.samplesNone'), t('sensReview.settings.samplesNoneHint'), 'ai-local-none')}
          </fieldset>
          {c.engine === 'active' && (
            <fieldset className="space-y-2" data-testid="ai-external-samples">
              <legend className="font-medium mb-1">{t('sensReview.settings.externalSamples')}</legend>
              {radio('ai-samples', c.samples === 'shape', () => setC({ ...c, samples: 'shape' }), t('sensReview.settings.samplesShape'), t('sensReview.settings.samplesShapeHint'), 'ai-samples-shape')}
              {radio('ai-samples', c.samples === 'raw', () => setC({ ...c, samples: 'raw' }), t('sensReview.settings.samplesRaw'), t('sensReview.settings.samplesRawHint'), 'ai-samples-raw')}
              {radio('ai-samples', c.samples === 'none', () => setC({ ...c, samples: 'none' }), t('sensReview.settings.samplesNone'), t('sensReview.settings.samplesNoneHint'), 'ai-samples-none')}
            </fieldset>
          )}
          <div className="pt-3 border-t border-border space-y-1" data-testid="ai-settings-effective">
            <div className="font-medium">{t('sensReview.settings.effective')}</div>
            <div className="flex justify-between gap-2">
              <span className="text-muted">{t(c.engine === 'active' ? 'sensReview.settings.effectiveLocalFallback' : 'sensReview.settings.effectiveLocal')}</span>
              <span className="text-foreground text-right">{t(`sensReview.mode.${c.local_samples === 'raw' ? 'rawRows' : c.local_samples}`)}</span>
            </div>
            {c.engine === 'active' && ext && capped && (
              <div className="flex justify-between gap-2">
                <span className="text-muted">{t('sensReview.settings.effectiveExternal', { p: ext.provider, pol: t(`sensReview.policy.${ext.policy}`) })}</span>
                {capped !== c.samples ? (
                  <StatusBadge tone="warn" label={t(`sensReview.mode.${capped}`)} title={t('sensReview.settings.cappedHint')} testId="ai-settings-capped" />
                ) : (
                  <span className="text-foreground text-right">{t(`sensReview.mode.${capped}`)}</span>
                )}
              </div>
            )}
            <p className="text-xs text-muted leading-relaxed">{t('sensReview.settings.effectiveNote')}</p>
          </div>
        </div>
      </div>
    </Modal>
  );
}
