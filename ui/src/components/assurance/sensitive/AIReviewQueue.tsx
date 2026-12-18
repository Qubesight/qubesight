// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Sensitive Data > Assistant review > review queue. The assistant's verdicts as a short list of decisions: KPI tiles that switch between
// the two sections (suggested group additions / likely false positives), one row per column with the score bar and its breakdown, the
// reason, a MASKED sample computed on request (never stored), the suggested group and one visible action per row. Every action is checked
// on the server; the last action can be undone from the strip that follows it.

import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { Check, ShieldOff, Undo2, X } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useToast } from '@/components/ui/Toast';
import InfoHint from '@/components/ui/InfoHint';
import { SkeletonRows } from '@/components/ui/Skeleton';
import { useConfirm } from '@/components/ui/ConfirmModal';
import DataTable from '@/components/ui/DataTable';
import RowActions from '@/components/ui/RowActions';
import MetaList from '@/components/ui/MetaList';
import StatusBadge from '@/components/ui/StatusBadge';
import { Kpi, KpiRow } from '@/components/ui/Kpi';
import { Btn, ErrorBox, Field, Modal, Select, apiCallRaw, fmtNum, useApi } from '../shared';
import { fmtDate, fmtPct } from '@/lib/format';
import { engineLabel, ruleText } from './types';
import type { SensAIResult } from './AIReviewTab';
import { reasonFor } from './aiReviewReason';
import { SourceBadge, errText } from './badges';

const BASE = '/api/v1/assurance/sensitive/ai-review';

interface Group {
  id: number;
  key: string;
  name: string;
  name_en: string;
}
interface Part {
  kind: 'name' | 'pattern' | 'checksum' | 'context';
  value: number;
  applicable: boolean;
}
// A row is one COLUMN. Top-level fields belong to its highest-level finding; "findings" lists every rule that hit the column, "keys" all
// pending finding keys of the row (dismiss / false positive / undo apply to them), "add_keys" the keys "Add to group" applies to, and
// "groups" the distinct suggested groups. Older servers do not send these fields: the row then counts as one finding.
interface FindingKey {
  source: string;
  db_name: string;
  object: string;
  column: string;
  rule_id: string;
}
interface RowFinding extends FindingKey {
  rule: string;
  label: string;
  level: string;
  score: number;
  ai?: SensAIResult['ai'];
  group?: Group;
}
export interface QueueRow extends SensAIResult {
  group?: Group;
  parts: Part[];
  keys?: FindingKey[];
  add_keys?: FindingKey[];
  findings?: RowFinding[];
  groups?: Group[];
}
interface Queue {
  pending_suggestions: number;
  pending_false_positives: number;
  unreviewed: number;
  candidates: number;
  candidate_columns?: number;
  pending_suggestion_columns?: number;
  pending_false_positive_columns?: number;
  scan?: { statements: number; objects: number; from?: string; to?: string };
  groups: Group[];
  suggestions: QueueRow[];
  false_positives: QueueRow[];
}
interface Sample {
  source: string;
  db_name: string;
  object: string;
  column: string;
  rule_id: string;
  sample: string;
  count: number;
  reason?: string;
}
interface UndoEntry {
  source: string;
  db_name: string;
  object: string;
  column: string;
  rule_id: string;
  kind: string;
  [k: string]: unknown;
}
type Action = 'add' | 'add_anyway' | 'dismiss' | 'confirm_fp';
type Section = 'sug' | 'fp';

const keyOf = (r: { source: string; db_name: string; object: string; column: string; rule_id: string }) => `${r.source}|${r.db_name}|${r.object}|${r.column}|${r.rule_id}`;
const apiKey = (r: { source: string; db_name: string; object: string; column: string; rule_id: string }) => ({ source: r.source, db_name: r.db_name, object: r.object, column: r.column, rule_id: r.rule_id });
const rowKeys = (r: QueueRow): FindingKey[] => (r.keys?.length ? r.keys : [apiKey(r)]);
const rowAddKeys = (r: QueueRow): FindingKey[] => (r.add_keys?.length ? r.add_keys : rowKeys(r));
const rowFindings = (r: QueueRow): RowFinding[] =>
  r.findings?.length ? r.findings : [{ ...apiKey(r), rule: r.rule, label: r.label, level: r.level, score: r.score, ai: r.ai, group: r.group }];
const rowGroups = (r: QueueRow): Group[] => (r.groups?.length ? r.groups : r.group ? [r.group] : []);
const tableOf = (r: QueueRow) => `${r.db_name ? `${r.db_name}.` : ''}${r.object}`;
const SAMPLE_CHUNK = 40;
const SAMPLE_MAX = 160;

function barTone(conf: number): string {
  return conf >= 90 ? 'bg-success' : conf <= 30 ? 'bg-danger' : 'bg-warning';
}

export default function AIReviewQueue({ canEdit, running, onChanged, onOpen }: { canEdit: boolean; running: boolean; onChanged: () => void; onOpen: (r: QueueRow) => void }) {
  const { t, locale } = useI18n();
  const toast = useToast();
  const [ask, confirmEl] = useConfirm();
  const q = useApi<Queue>(`${BASE}/queue`, running ? 10000 : 0);
  const [samples, setSamples] = useState<Record<string, Sample>>({});
  const [busy, setBusy] = useState('');
  const [section, setSection] = useState<Section | ''>('');
  // "Other group": choosing a group does not add yet; an explicit "Add" click in the dialog does (no accidental add to the wrong group).
  const [other, setOther] = useState<{ row: QueueRow; group: string } | null>(null);
  const [undo, setUndo] = useState<{ text: string; entries: UndoEntry[] } | null>(null);
  const asked = useRef<Set<string>>(new Set());
  const data = q.data;
  const gname = (g?: Group) => (g ? (locale === 'en' && g.name_en ? g.name_en : g.name) : '');

  // Masked samples: only for log-sourced rows, in chunks (the server reads the statements from ClickHouse); active-scan rows have none.
  const wanted = useMemo(() => {
    const rows = [...(data?.suggestions || []), ...(data?.false_positives || [])].filter((r) => r.source === 'log');
    return rows.slice(0, SAMPLE_MAX);
  }, [data]);
  useEffect(() => {
    const todo = wanted.filter((r) => !asked.current.has(keyOf(r)));
    if (!todo.length) return;
    todo.forEach((r) => asked.current.add(keyOf(r)));
    (async () => {
      for (let i = 0; i < todo.length; i += SAMPLE_CHUNK) {
        const chunk = todo.slice(i, i + SAMPLE_CHUNK);
        const r = await apiCallRaw('POST', `${BASE}/samples`, { keys: chunk.map(apiKey) }, 120000);
        const list: Sample[] = r.ok ? r.json?.samples || [] : chunk.map((c) => ({ ...apiKey(c), sample: '', count: 0, reason: 'unavailable' }));
        setSamples((prev) => {
          const next = { ...prev };
          list.forEach((s) => (next[keyOf(s)] = s));
          return next;
        });
      }
    })();
  }, [wanted]);

  const run = useCallback(
    async (action: Action, rows: QueueRow[], groupId = 0) => {
      setBusy(action);
      // All findings of a row: "add" applies to the findings that look right, dismiss / false positive to every finding of the row.
      const perRow = rows.map((row) => (action === 'add' || action === 'add_anyway' ? rowAddKeys(row) : rowKeys(row)));
      const r = await apiCallRaw('POST', `${BASE}/apply`, { keys: perRow.flat(), action, group_id: groupId || undefined });
      setBusy('');
      if (!r.ok) {
        toast(errText(r), 'error');
        return;
      }
      const j = r.json || {};
      const errs: (FindingKey & { error: string; error_en?: string })[] = j.errors || [];
      const failed = new Set(errs.map((e) => keyOf(e)));
      // Counts are COLUMNS: a column counts as done when all of its findings were applied.
      const done = perRow.filter((ks) => ks.length > 0 && !ks.some((k) => failed.has(keyOf(k)))).length;
      const failedRows = perRow.length - done;
      const gn = j.group ? gname(j.group) : '';
      const text =
        action === 'dismiss'
          ? t('sensReview.q.doneDismiss', { n: done })
          : action === 'confirm_fp'
            ? t('sensReview.q.doneFP', { n: done })
            : gn
              ? t('sensReview.q.doneAdd', { n: done, g: gn })
              : t('sensReview.q.doneAddMany', { n: done });
      if (errs.length) toast(t('sensReview.q.partial', { n: done, e: failedRows || errs.length, msg: (locale === 'en' && errs[0].error_en) || errs[0].error }), 'error');
      else toast(text, 'success');
      setUndo(j.undo?.length ? { text, entries: j.undo } : null);
      await q.reload();
      onChanged();
    },
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [q.reload, onChanged, locale],
  );

  const doUndo = async () => {
    if (!undo) return;
    setBusy('undo');
    const r = await apiCallRaw('POST', `${BASE}/undo`, { entries: undo.entries });
    setBusy('');
    if (!r.ok) {
      toast(errText(r), 'error');
      return;
    }
    // Undone, but when a finding could not be restored (its data source was deleted meanwhile) the server's bilingual note is appended.
    const note: { error: string; error_en?: string } | undefined = r.json?.notes?.[0];
    const done = t('sensReview.q.undone', { n: r.json?.applied ?? 0 });
    toast(note ? `${done} ${(locale === 'en' && note.error_en) || note.error}` : done, 'success');
    setUndo(null);
    await q.reload();
    onChanged();
  };

  const confirmFP = async (rows: QueueRow[]) => {
    const ok = await ask({ title: t('sensReview.q.fpConfirmTitle'), body: t('sensReview.q.fpConfirmBody', { n: rows.length }), confirmLabel: t('sensReview.q.confirmFP'), tone: 'danger' });
    if (ok) await run('confirm_fp', rows);
  };

  if (q.error && !data) return <ErrorBox error={q.error} onRetry={q.reload} />;
  if (!data) return <SkeletonRows rows={6} cols={5} />;

  // Counts are columns (several rules hitting one column count once); an older server falls back to finding counts.
  const good = data.pending_suggestion_columns ?? data.pending_suggestions;
  const bad = data.pending_false_positive_columns ?? data.pending_false_positives;
  const cand = data.candidate_columns ?? data.candidates;
  const sc = data.scan;
  const sec: Section = section || (good === 0 && bad > 0 ? 'fp' : 'sug');
  const isFP = sec === 'fp';
  const rows = isFP ? data.false_positives : data.suggestions;

  const sampleCell = (r: QueueRow) => {
    if (r.source !== 'log') return <span className="text-muted" title={t('sensReview.q.noSampleScan')}>{t('sensReview.q.noSample')}</span>;
    const s = samples[keyOf(r)];
    if (!s) return <span className="text-muted">…</span>;
    if (!s.sample) return <span className="text-muted" title={t(`sensReview.q.noSampleWhy.${s.reason || 'no_value'}`)}>{t('sensReview.q.noSample')}</span>;
    return (
      <span className="block max-w-[140px]" title={t('sensReview.q.sampleTitle', { n: s.count })}>
        <span className="block truncate font-mono text-xs text-foreground">{s.sample}</span>
        <span className="block text-xs text-muted">{t('sensReview.q.sampleCount', { n: s.count })}</span>
      </span>
    );
  };

  const scoreCell = (r: QueueRow) => {
    const v = r.ai;
    if (!v) return <span className="text-muted">—</span>;
    const names: Record<Part['kind'], string> = { name: t('sensReview.q.part.name'), pattern: t('sensReview.q.part.pattern'), checksum: t('sensReview.q.part.checksum'), context: t('sensReview.q.part.context') };
    return (
      <span className="flex w-28 items-center gap-1.5" data-testid="ai-queue-score">
        <span className="h-1.5 flex-1 min-w-[36px] rounded-full bg-surface-2 overflow-hidden">
          <span className={`block h-full ${barTone(v.confidence)}`} style={{ width: `${Math.max(3, v.confidence)}%` }} />
        </span>
        <span className="font-medium tabular-nums">{fmtPct(v.confidence, 0)}</span>
        <InfoHint
          label={t('sensReview.q.partsLabel')}
          text={
            <span className="block space-y-0.5">
              {r.parts.map((p) => (
                <span key={p.kind} className="flex justify-between gap-4">
                  <span>{names[p.kind]}</span>
                  <b className="tabular-nums">{p.applicable ? fmtPct(p.value, 0) : '—'}</b>
                </span>
              ))}
              <span className="flex justify-between gap-4 border-t border-border pt-0.5">
                <span>{t('sensReview.q.part.ai')}</span>
                <b className="tabular-nums">{fmtPct(v.confidence, 0)}</b>
              </span>
            </span>
          }
        />
      </span>
    );
  };

  const identity = (r: QueueRow) => (
    <span className="block min-w-0 max-w-[220px]">
      <span className="block truncate font-mono text-xs" title={`${tableOf(r)}.${r.column}\n${ruleText(t, r.rule_id, 'name', r.rule)}`}>
        {tableOf(r)}.<b className="font-medium text-foreground">{r.column}</b>
      </span>
      <span className="mt-0.5 flex min-w-0 items-center gap-1.5 text-xs text-muted" title={engineLabel((r.engine || '').toLowerCase())} data-testid="ai-queue-source">
        {r.location ? <span className="truncate font-medium text-foreground">{r.location}</span> : null}
        <SourceBadge source={r.source} />
      </span>
    </span>
  );

  const reasonCell = (r: QueueRow) => {
    const x = reasonFor(t, locale, r.ai, r, r.parts, ruleText(t, r.rule_id, 'name', r.rule));
    const fs = rowFindings(r);
    const rules = fs.map((f) => `${ruleText(t, f.rule_id, 'name', f.rule)} (${[f.label, f.ai ? fmtPct(f.ai.confidence, 0) : '', f.ai?.verdict === 'wrong' ? t('sensReview.verdict.wrong') : ''].filter(Boolean).join(', ')})`);
    // Below 1536 px the sample column is hidden: the masked sample is added to the reason's tooltip.
    const smp = samples[keyOf(r)]?.sample;
    const title = [x.text, x.hover, fs.length > 1 ? `${t('sensReview.q.rulesMatched', { n: fs.length })}\n${rules.join('\n')}` : '', smp ? `${t('sensReview.q.col.sample')}: ${smp}` : ''].filter(Boolean).join('\n');
    return (
      <span className="block min-w-0 max-w-[260px] text-foreground" title={title} data-testid="ai-queue-reason">
        <span className="block truncate">{x.text || '—'}</span>
        {fs.length > 1 && (
          <span className="block truncate text-xs text-muted" data-testid="ai-queue-rules">
            {t('sensReview.q.rulesMatched', { n: fs.length })}: {rules.join('; ')}
          </span>
        )}
      </span>
    );
  };

  const categoryCell = (r: QueueRow) => {
    // The class of every rule that hit the column (highest level / confidence first), each class once; at most 3 per row, the rest in the tooltip.
    const seen = new Set<string>();
    const lines: { label: string; group?: Group }[] = [];
    rowFindings(r).forEach((f) => {
      const label = f.ai?.suggested_label && f.ai.suggested_label !== 'NONE' ? f.ai.suggested_label : f.label;
      if (seen.has(label)) return;
      seen.add(label);
      lines.push({ label, group: f.group });
    });
    if (!lines.length) lines.push({ label: r.label, group: r.group });
    const shown = lines.slice(0, 3);
    return (
      <span className="block min-w-0 max-w-[180px]" data-testid="ai-queue-category" title={lines.map((l) => `${l.label}${l.group ? ` → ${gname(l.group)}` : ''}`).join('\n')}>
        {shown.map((l) => (
          <span key={l.label} className="flex min-w-0 items-baseline gap-1">
            <span className="shrink-0 font-medium">{l.label}</span>
            {l.group && <span className="min-w-0 flex-1 truncate text-xs text-muted">→ {gname(l.group)}</span>}
          </span>
        ))}
        {lines.length > shown.length && <span className="block text-xs text-muted">{t('sensReview.q.moreClasses', { n: lines.length - shown.length })}</span>}
      </span>
    );
  };

  const addTitle = (r: QueueRow) => (rowGroups(r).length > 1 ? t('sensReview.q.addToMany', { g: rowGroups(r).map(gname).join(', ') }) : r.group ? t('sensReview.q.addTo', { g: gname(r.group) }) : undefined);

  // One visible action per row; the rest in the row menu.
  const actions = (r: QueueRow) =>
    isFP ? (
      <span className="inline-flex items-center gap-1">
        <Btn size="sm" variant="danger" onClick={() => void confirmFP([r])} disabled={!!busy} testId="ai-queue-confirm-fp">
          <ShieldOff className="w-3.5 h-3.5" /> {t('sensReview.q.confirmFP')}
        </Btn>
        <RowActions
          testId="ai-queue-fp-more"
          items={[
            { id: 'add-anyway', label: t('sensReview.q.addAnyway'), onSelect: () => void run('add_anyway', [r]), disabled: !!busy || !r.group, testId: 'ai-queue-add-anyway' },
            { id: 'dismiss', label: t('sensReview.q.dismiss'), onSelect: () => void run('dismiss', [r]), disabled: !!busy, testId: 'ai-queue-fp-dismiss' },
          ]}
        />
      </span>
    ) : (
      <span className="inline-flex items-center gap-1">
        <span title={addTitle(r)}>
          <Btn size="sm" onClick={() => void run('add', [r])} disabled={!!busy || !r.group} testId="ai-queue-add">
            {t('sensReview.q.add')}
          </Btn>
        </span>
        <RowActions
          testId="ai-queue-row-more"
          items={[
            { id: 'other', label: t('sensReview.q.otherGroup'), onSelect: () => setOther({ row: r, group: '' }), disabled: !!busy || data.groups.length === 0, testId: 'ai-queue-other' },
            { id: 'dismiss', label: t('sensReview.q.dismiss'), onSelect: () => void run('dismiss', [r]), disabled: !!busy, testId: 'ai-queue-dismiss' },
          ]}
        />
      </span>
    );

  return (
    <div className="fit:flex-1 fit:min-h-0 flex flex-col gap-3" data-testid="ai-review-queue">
      <KpiRow className="shrink-0 grid-cols-2 lg:grid-cols-4" testId="ai-queue-head">
        <Kpi compact label={t('sensReview.q.kpiCandidates')} hint={t('sensReview.q.kpiCandidatesHint')} value={fmtNum(cand)} />
        <Kpi compact label={t('sensReview.q.kpiSuggested')} hint={t('sensReview.q.sugInfo')} value={fmtNum(good)} tone="success" active={sec === 'sug'} onClick={() => setSection('sug')} testId="ai-queue-kpi-sug" />
        <Kpi compact label={t('sensReview.q.kpiFalsePositives')} hint={t('sensReview.q.fpInfo')} value={fmtNum(bad)} tone={bad > 0 ? 'warning' : 'default'} active={sec === 'fp'} onClick={() => setSection('fp')} testId="ai-queue-kpi-fp" />
        <Kpi compact label={t('sensReview.bucket.unreviewed')} hint={t('sensReview.bucket.unreviewedHint')} value={fmtNum(data.unreviewed)} />
      </KpiRow>
      {undo && (
        <div className="shrink-0 flex flex-wrap items-center gap-2 border-y border-border py-1.5 text-sm" role="status" data-testid="ai-queue-undo">
          <span className="flex-1 min-w-0">
            <StatusBadge tone="ok" icon={Check} label={undo.text} />
          </span>
          <Btn size="sm" onClick={() => void doUndo()} loading={busy === 'undo'} testId="ai-queue-undo-btn">
            <Undo2 className="w-3.5 h-3.5" /> {t('sensReview.q.undo')}
          </Btn>
          <button type="button" onClick={() => setUndo(null)} aria-label={t('assurance.common.close')} className="text-muted hover:text-foreground">
            <X className="w-3.5 h-3.5" />
          </button>
        </div>
      )}
      {good === 0 && bad === 0 ? (
        <div className="border-t border-border-strong p-6 text-center text-sm text-muted" data-testid="ai-queue-empty">
          {data.unreviewed > 0 ? t('sensReview.q.emptyUnreviewed', { n: fmtNum(data.unreviewed) }) : t('sensReview.q.empty')}
        </div>
      ) : (
        <section className="fit:flex-1 fit:min-h-0 flex flex-col border-t border-border-strong" data-testid={isFP ? 'ai-queue-fp' : 'ai-queue-suggestions'}>
          <header className="shrink-0 flex flex-wrap items-center justify-between gap-2 px-1 py-2">
            <h4 className="flex items-center gap-1 text-sm font-medium text-foreground">
              {isFP ? t('sensReview.q.kpiFalsePositives') : t('sensReview.q.kpiSuggested')}
              <InfoHint text={isFP ? t('sensReview.q.fpInfo') : t('sensReview.q.sugInfo')} />
            </h4>
            {sc && (
              <MetaList
                className="mr-auto ml-4"
                testId="ai-queue-scan"
                items={[
                  { label: t('sensReview.q.scanStatements'), value: fmtNum(sc.statements) },
                  { label: t('sensReview.q.scanObjects'), value: fmtNum(sc.objects) },
                  { label: t('sensReview.q.scanWindow'), value: `${fmtDate(sc.from)} – ${fmtDate(sc.to)}` },
                ]}
              />
            )}
            {canEdit && !isFP && data.suggestions.length > 0 && (
              <span className="flex items-center gap-1">
                <Btn variant="primary" size="sm" onClick={() => void run('add', data.suggestions)} loading={busy === 'add'} disabled={!!busy && busy !== 'add'} testId="ai-queue-add-all">
                  <Check className="w-3.5 h-3.5" /> {t('sensReview.q.addAll', { n: fmtNum(data.suggestions.length) })}
                </Btn>
                <RowActions testId="ai-queue-more" items={[{ id: 'dismiss-all', label: t('sensReview.q.dismissAll'), onSelect: () => void run('dismiss', data.suggestions), disabled: !!busy, testId: 'ai-queue-dismiss-all' }]} />
              </span>
            )}
          </header>
          <div className="fit:flex-1 fit:min-h-0 overflow-auto custom-scrollbar max-h-[60vh] fit:max-h-none">
            <DataTable
              dense
              stickyHeader
              rows={rows}
              rowKey={(r) => keyOf(r)}
              rowTestId={isFP ? 'ai-queue-fp-row' : 'ai-queue-row'}
              emptyTitle={isFP ? t('sensReview.q.fpNone') : t('sensReview.q.sugNone')}
              onRowClick={onOpen}
              rowLabel={(r) => `${tableOf(r)}.${r.column}`}
              // Several columns of one table collapse behind the first; the count opens them.
              groupBy={{ key: tableOf, minSize: 3 }}
              rowActions={canEdit ? actions : undefined}
              columns={[
                { key: 'finding', header: t('sensReview.col.finding'), render: identity },
                { key: 'category', header: t('sensReview.q.col.category'), render: categoryCell },
                { key: 'score', header: t('sensReview.col.confidence'), render: scoreCell },
                { key: 'reason', header: t('sensReview.q.col.reason'), render: reasonCell },
                { key: 'sample', header: t('sensReview.q.col.sample'), className: 'hidden 2xl:table-cell', headerClassName: 'hidden 2xl:table-cell', render: sampleCell },
              ]}
            />
          </div>
        </section>
      )}
      {!canEdit && <p className="shrink-0 text-xs text-muted">{t('sensReview.adminOnly')}</p>}
      {other && (
        <Modal
          open
          onClose={() => setOther(null)}
          title={t('sensReview.q.otherGroupTitle', { c: `${tableOf(other.row)}.${other.row.column}` })}
          footer={
            <>
              <Btn onClick={() => setOther(null)}>{t('assurance.common.cancel')}</Btn>
              <Btn
                variant="primary"
                disabled={!other.group || !!busy}
                onClick={() => {
                  const { row, group } = other;
                  setOther(null);
                  void run('add', [row], Number(group));
                }}
                testId="ai-queue-other-group-add"
              >
                {t('sensReview.q.addOther')}
              </Btn>
            </>
          }
        >
          <Field label={t('sensReview.q.otherGroup')}>
            <Select
              testId="ai-queue-other-group"
              value={other.group}
              onChange={(v) => setOther({ ...other, group: v })}
              options={[{ value: '', label: '—' }, ...data.groups.map((g) => ({ value: String(g.id), label: gname(g) }))]}
            />
          </Field>
        </Modal>
      )}
      {confirmEl}
    </div>
  );
}
