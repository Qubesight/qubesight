// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useMemo, useState } from 'react';
import Mark from '@/components/ui/Mark';
import { ListChecks, Pencil, Plus, RotateCcw, Trash2, X } from 'lucide-react';
import { useI18n } from '@/i18n';
import { regulationsText } from '@/lib/regulations';
import { useToast } from '@/components/ui/Toast';
import { SkeletonTable } from '@/components/ui/Skeleton';
import { Btn, ErrorBox, Field, Modal, NumInput, Select, TextInput, Textarea, Toggle, apiCallRaw, fmtNum, useApi } from '../shared';
import DataTable from '@/components/ui/DataTable';
import RowActions from '@/components/ui/RowActions';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import StatusBadge from '@/components/ui/StatusBadge';
import Toolbar from '@/components/ui/Toolbar';
import { errText } from './badges';
import { LABELS, RULE_TARGETS, ruleText } from './types';
import { useConfirm } from '../ConfirmModal';
import { useSubTab } from '@/components/shell/SubTabs';
import { FIT_COL, FitPanel, Pager } from '../fit';
import InfoHint from '@/components/ui/InfoHint';

interface RuleInfo {
  id: string;
  name: string;
  label: string;
  weight: number;
  tokens: string[];
  prefixes: string[];
  regulations: string[];
  description: string;
  enabled: boolean;
  built_in: boolean;
  target: string;
  kind: string;
  pattern: string;
  values: string[];
  validator: string;
  min_ratio: number;
  min_matches: number;
  name_hints: string[];
  match: string;
  overridden?: boolean;
  exceptions?: RuleException[];
}

interface RuleException {
  id: number;
  rule_id: string;
  source: string;
  db_name: string;
  object: string;
  column: string;
  reason: string;
  matched: string;
  created_by: string;
  created_at: string;
}

interface TestResult {
  valid: boolean;
  error: string;
  flags: boolean[];
  matches: number;
  sampled: number;
  result?: { level: string; score: number; evidence: { rule: string; how: string; weight: number; matches: number; sampled: number; ratio: number }[] };
}

const VALIDATORS = ['', 'card', 'luhn', 'tckn', 'vkn', 'iban'];
// Rule-target views (kept in ?sub=) and the table page size: one page fits the screen without scrolling, the rest is paged.
const TARGET_TABS = ['all', ...RULE_TARGETS];
const PAGE = 16;
const csv = (s: string) => s.split(',').map((x) => x.trim()).filter(Boolean);
// Word lists are split on commas or line breaks (long lists are edited in a multi-line box).
const words = (s: string) => s.split(/[,\n]/).map((x) => x.trim()).filter(Boolean);
const lines = (s: string) => s.split('\n').map((x) => x.trim()).filter(Boolean);

const blank = (): RuleInfo => ({ id: '', name: '', label: 'PII', weight: 60, tokens: [], prefixes: [], regulations: [], description: '', enabled: true, built_in: false, target: 'table', kind: 'tokens', pattern: '', values: [], validator: '', min_ratio: 0, min_matches: 0, name_hints: [], match: 'exact' });

// canTest: the sample-value test (POST .../rules/test) is open to the roles the server admits there (admin, analyst).
export default function RulesTab({ canEdit, canTest = canEdit }: { canEdit: boolean; canTest?: boolean }) {
  const { t, locale } = useI18n();
  const toast = useToast();
  const { confirm, dialog } = useConfirm();
  const { data, loading, error, reload } = useApi<{ rules: RuleInfo[] }>('/api/v1/assurance/sensitive/rules');
  const [edit, setEdit] = useState<RuleInfo | null>(null);
  const [valuesText, setValuesText] = useState('');
  const [isNew, setIsNew] = useState(false);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  const [targetTab, setTargetTab] = useSubTab(TARGET_TABS);
  const filter = targetTab === 'all' ? '' : targetTab;
  const [page, setPage] = useState(0);
  const [sampleText, setSampleText] = useState('');
  const [sampleCol, setSampleCol] = useState('');
  const [probe, setProbe] = useState<TestResult | null>(null);
  const [probing, setProbing] = useState(false);

  const rules = useMemo(() => (data?.rules || []).filter((r) => !filter || r.target === filter), [data, filter]);
  const countBy = (x: string) => (data?.rules || []).filter((r) => x === 'all' || (r.target || 'table') === x).length;
  const pages = Math.max(1, Math.ceil(rules.length / PAGE));
  const curPage = Math.min(page, pages - 1);
  const pageRules = rules.slice(curPage * PAGE, (curPage + 1) * PAGE);

  const openNew = () => {
    setErr('');
    setProbe(null);
    setSampleText('');
    setSampleCol('');
    setIsNew(true);
    setValuesText('');
    setEdit(blank());
  };
  const openEdit = (r: RuleInfo) => {
    setErr('');
    setProbe(null);
    setSampleText('');
    setSampleCol('');
    setIsNew(false);
    setValuesText((r.values || []).join('\n'));
    setEdit({ ...r });
  };
  const toggle = async (r: RuleInfo) => {
    const res = await apiCallRaw('PUT', `/api/v1/assurance/sensitive/rules/${r.id}`, { enabled: !r.enabled });
    if (!res.ok) toast(errText(res), 'error');
    else void reload();
  };
  const payload = (e: RuleInfo) => ({
    name: e.name,
    label: e.label,
    weight: e.weight,
    tokens: e.tokens,
    prefixes: e.prefixes,
    regulations: e.regulations,
    description: e.description,
    enabled: e.enabled,
    target: e.target,
    kind: e.kind,
    pattern: e.pattern,
    values: lines(valuesText),
    validator: e.validator,
    min_ratio: e.min_ratio || 0,
    min_matches: e.min_matches || 0,
    name_hints: e.name_hints,
    match: e.kind === 'list' ? e.match || 'exact' : '',
  });
  const save = async () => {
    if (!edit) return;
    setBusy(true);
    setErr('');
    const r = await apiCallRaw(isNew ? 'POST' : 'PUT', isNew ? '/api/v1/assurance/sensitive/rules' : `/api/v1/assurance/sensitive/rules/${edit.id}`, payload(edit));
    setBusy(false);
    if (!r.ok) {
      setErr(errText(r));
      return;
    }
    toast(t('assurance.sensitive.ruleSaved'), 'success');
    setEdit(null);
    void reload();
  };
  const resetBuiltin = async (r: RuleInfo) => {
    if (!(await confirm({ title: t('assurance.sensitive.resetRuleTitle'), body: t('assurance.sensitive.resetRuleBody', { n: ruleText(t, r.id, 'name', r.name) }), confirmLabel: t('assurance.sensitive.resetRule') }))) return;
    const res = await apiCallRaw('DELETE', `/api/v1/assurance/sensitive/rules/${r.id}`);
    if (!res.ok) toast(errText(res), 'error');
    else {
      toast(t('assurance.sensitive.resetRuleDone'), 'success');
      setEdit(null);
      void reload();
    }
  };
  const delException = async (x: RuleException) => {
    if (!(await confirm({ title: t('assurance.sensitive.exceptionDeleteTitle'), body: t('assurance.sensitive.exceptionDeleteBody'), confirmLabel: t('assurance.common.delete') }))) return;
    const res = await apiCallRaw('DELETE', `/api/v1/assurance/sensitive/rules/exceptions/${x.id}`);
    if (!res.ok) toast(errText(res), 'error');
    else {
      toast(t('assurance.sensitive.exceptionDeleted'), 'success');
      if (edit) setEdit({ ...edit, exceptions: (edit.exceptions || []).filter((e) => e.id !== x.id) });
      void reload();
    }
  };
  const del = async (r: RuleInfo) => {
    if (!(await confirm({ title: t('assurance.alerts.deleteRuleTitle'), body: t('assurance.sensitive.confirmDeleteRule', { n: r.name }), confirmLabel: t('assurance.common.delete') }))) return;
    const res = await apiCallRaw('DELETE', `/api/v1/assurance/sensitive/rules/${r.id}`);
    if (!res.ok) toast(errText(res), 'error');
    else {
      toast(t('assurance.sensitive.ruleDeleted', { n: r.name }), 'success');
      void reload();
    }
  };
  const runProbe = async () => {
    if (!edit) return;
    setProbing(true);
    const r = await apiCallRaw('POST', '/api/v1/assurance/sensitive/rules/test', { rule: payload(edit), column_name: sampleCol, values: lines(sampleText) });
    setProbing(false);
    if (!r.ok) setErr(errText(r));
    else setProbe(r.json);
  };

  const setTarget = (target: string) => {
    if (!edit) return;
    setProbe(null);
    setEdit({ ...edit, target, kind: target === 'value' ? (edit.kind === 'list' ? 'list' : 'regex') : 'tokens' });
  };
  const sampleLines = lines(sampleText);
  const definition = (r: RuleInfo) => {
    if (r.kind === 'regex')
      return (
        <span className="flex min-w-0 items-center gap-1.5">
          <span className="font-mono text-xs text-muted truncate" title={r.pattern}>{r.pattern}</span>
          {r.validator && <StatusBadge tone="neutral" dot={false} label={t(`assurance.sensitive.scan.validator.${r.validator}`)} />}
        </span>
      );
    if (r.kind === 'list') {
      const vals = r.values || [];
      return <span className="block truncate text-xs text-muted" title={vals.join(', ')}>{t('assurance.sensitive.scan.listValues', { n: vals.length })}: {vals.slice(0, 6).join(', ')}{vals.length > 6 ? '…' : ''}</span>;
    }
    const prefixes = (r.prefixes || []).map((p) => `${p}*`).join(', ');
    return (
      <span className="block min-w-0 font-mono text-xs text-muted">
        <span className="block truncate" title={(r.tokens || []).join(', ')}>{(r.tokens || []).join(', ')}</span>
        {prefixes && <span className="block truncate" title={prefixes}>{prefixes}</span>}
      </span>
    );
  };
  const ruleName = (r: RuleInfo) => (r.built_in ? ruleText(t, r.id, 'name', r.name) : r.name);

  return (
    <div className={FIT_COL}>
      {dialog}
      <FitPanel
        title={t('assurance.sensitive.rulesTitle')}
        info={t('assurance.sensitive.rulesHint')}
        actions={canEdit ? <Btn variant="primary" onClick={openNew}><Plus className="w-3.5 h-3.5" /> {t('assurance.sensitive.newRule')}</Btn> : undefined}
        toolbar={
          <Toolbar
            segmented={
              <SegmentedFilter
                label={t('assurance.sensitive.scan.colRuleTarget')}
                value={targetTab}
                onChange={(x) => {
                  setTargetTab(x);
                  setPage(0);
                }}
                testId="sensitive-rules-subtabs"
                options={TARGET_TABS.map((x) => ({ id: x, label: x === 'all' ? t('assurance.sensitive.scan.ruleTargetAll') : t(`assurance.sensitive.scan.ruleTarget.${x}`), count: data ? countBy(x) : undefined, testId: `rules-target-${x}` }))}
              />
            }
          />
        }
        footer={data && rules.length > PAGE ? <Pager page={curPage} size={PAGE} total={rules.length} onPage={setPage} testId="sensitive-rules-pager" /> : undefined}
        testId="sensitive-rules-table"
      >
        {loading && !data ? (
          <SkeletonTable rows={8} cols={6} className="border-0" />
        ) : error && !data ? (
          <ErrorBox error={error} onRetry={reload} />
        ) : (
          <DataTable
            dense
            rows={pageRules}
            emptyTitle={t('assurance.common.noData')}
            rowKey={(r) => r.id}
            onRowClick={openEdit}
            rowLabel={ruleName}
            rowTestId="sensitive-rule-row"
            columns={[
              {
                key: 'name',
                header: t('assurance.alerts.colRule'),
                className: 'max-w-[340px]',
                render: (r) => (
                  <div className="min-w-0">
                    <div className="font-medium flex flex-wrap items-center gap-x-1.5 gap-y-0.5">
                      {ruleName(r)}
                      {r.built_in && <StatusBadge tone="neutral" dot={false} label={t('assurance.alerts.builtIn')} />}
                      {r.overridden && <StatusBadge tone="warn" label={t('assurance.sensitive.ruleOverridden')} />}
                      {(r.exceptions || []).length > 0 && <StatusBadge tone="info" label={t('assurance.sensitive.exceptionsN', { n: (r.exceptions || []).length })} />}
                    </div>
                    <div className="text-xs text-muted truncate" title={r.built_in ? ruleText(t, r.id, 'desc', r.description) : r.description}>{r.built_in ? ruleText(t, r.id, 'desc', r.description) : r.description}</div>
                  </div>
                ),
              },
              {
                key: 'target',
                header: t('assurance.sensitive.scan.colRuleTarget'),
                className: 'whitespace-nowrap',
                render: (r) => (
                  <div className="flex flex-col gap-0.5">
                    <span>{t(`assurance.sensitive.scan.ruleTarget.${r.target || 'table'}`)}</span>
                    <span className="text-xs text-muted">{t(`assurance.sensitive.scan.ruleKind.${r.kind || 'tokens'}`)}</span>
                  </div>
                ),
              },
              { key: 'label', header: t('assurance.sensitive.colLabels'), render: (r) => <span className="font-medium">{r.label}</span> },
              { key: 'weight', header: t('assurance.sensitive.basisWeight'), className: 'text-right tabular-nums', headerClassName: 'text-right', render: (r) => fmtNum(r.weight) },
              { key: 'definition', header: t('assurance.sensitive.scan.colDefinition'), className: 'max-w-[260px]', render: definition },
              {
                key: 'thr',
                header: t('assurance.sensitive.scan.colThreshold'),
                render: (r) =>
                  r.target === 'value' ? (
                    <span className="flex flex-wrap gap-1" title={t('assurance.sensitive.scan.thresholdTitle', { r: r.min_ratio || 20, m: r.min_matches || 3 })}>
                      <StatusBadge tone="neutral" dot={false} label={`≥ ${r.min_ratio || 20}%`} />
                      <StatusBadge tone="neutral" dot={false} label={`≥ ${r.min_matches || 3}`} />
                      {(r.name_hints || []).length > 0 && <StatusBadge tone="neutral" dot={false} label={t('assurance.sensitive.scan.hintsShort')} title={(r.name_hints || []).join(', ')} />}
                    </span>
                  ) : null,
              },
              { key: 'regulations', header: t('assurance.sensitive.regulations'), className: 'max-w-[160px]', render: (r) => <span className="block truncate text-xs text-muted" title={regulationsText(r.regulations, locale, ', ')}>{regulationsText(r.regulations, locale, ', ')}</span> },
            ]}
            rowActions={(r) => (
              <RowActions
                testId={`rule-actions-${r.id}`}
                toggle={{ checked: r.enabled, onChange: () => toggle(r), label: `${t('assurance.common.enabled')}: ${ruleName(r)}`, disabled: !canEdit, testId: `rule-enabled-${r.id}` }}
                items={[
                  { id: 'edit', label: t('assurance.common.edit'), icon: Pencil, onSelect: () => openEdit(r), hidden: !canEdit, testId: `rule-edit-${r.id}` },
                  { id: 'exceptions', label: t('assurance.sensitive.exceptionsShow'), icon: ListChecks, onSelect: () => openEdit(r), hidden: canEdit || (r.exceptions || []).length === 0 },
                  { id: 'delete', label: t('assurance.common.delete'), icon: Trash2, danger: true, onSelect: () => del(r), hidden: !canEdit || r.built_in, testId: `rule-delete-${r.id}` },
                ]}
              />
            )}
          />
        )}
      </FitPanel>
      <Modal
        open={!!edit}
        onClose={() => setEdit(null)}
        wide
        title={isNew ? t('assurance.sensitive.newRule') : edit?.built_in ? t('assurance.sensitive.editBuiltinRule', { n: ruleText(t, edit.id, 'name', edit.name) }) : t('assurance.sensitive.editRule')}
        footer={
          <>
            {canEdit && edit?.built_in && edit.overridden && (
              <Btn onClick={() => edit && resetBuiltin(edit)}><RotateCcw className="w-3.5 h-3.5" /> {t('assurance.sensitive.resetRule')}</Btn>
            )}
            <Btn onClick={() => setEdit(null)}>{t('assurance.common.cancel')}</Btn>
            {canEdit && <Btn variant="primary" onClick={save} loading={busy} testId="rule-save">{t('assurance.common.save')}</Btn>}
          </>
        }
      >
        {err && <ErrorBox error={err} />}
        {edit && (
          <div className="grid grid-cols-2 gap-3">
            <Field label={t('assurance.alerts.fName')} required hint={edit.built_in ? t('assurance.sensitive.builtinEditHint') : undefined}><TextInput value={edit.built_in ? ruleText(t, edit.id, 'name', edit.name) : edit.name} disabled={edit.built_in} onChange={(e) => setEdit({ ...edit, name: e.target.value })} /></Field>
            <Field label={t('assurance.sensitive.colLabels')}><Select value={edit.label} disabled={edit.built_in} onChange={(v) => setEdit({ ...edit, label: v })} options={LABELS.map((l) => ({ value: l, label: l }))} /></Field>
            <Field label={t('assurance.sensitive.scan.colRuleTarget')} hint={t(`assurance.sensitive.scan.ruleTargetHint.${edit.target}`)}>
              <Select value={edit.target} disabled={edit.built_in} onChange={setTarget} options={RULE_TARGETS.map((x) => ({ value: x, label: t(`assurance.sensitive.scan.ruleTarget.${x}`) }))} />
            </Field>
            {edit.target === 'value' ? (
              <Field label={t('assurance.sensitive.scan.ruleKindLabel')}>
                <Select value={edit.kind} disabled={edit.built_in} onChange={(v) => { setProbe(null); setEdit({ ...edit, kind: v }); }} options={[{ value: 'regex', label: t('assurance.sensitive.scan.ruleKind.regex') }, { value: 'list', label: t('assurance.sensitive.scan.ruleKind.list') }]} />
              </Field>
            ) : (
              <div />
            )}
            <Field label={t('assurance.sensitive.basisWeight')} hint={t('assurance.sensitive.weightHint')}><NumInput value={edit.weight} min={1} max={100} onChange={(n) => setEdit({ ...edit, weight: n })} /></Field>
            <Field label={t('assurance.sensitive.regulations')} hint={t('assurance.alerts.commaSeparated')}><TextInput value={(edit.regulations || []).join(', ')} disabled={edit.built_in} onChange={(e) => setEdit({ ...edit, regulations: csv(e.target.value) })} /></Field>

            {edit.kind === 'tokens' && (
              <>
                <Field label={t('assurance.sensitive.tokens')} hint={edit.target === 'column' ? t('assurance.sensitive.scan.columnTokensHint') : t('assurance.sensitive.tokensHint')} className="col-span-2">
                  <TokenList value={edit.tokens || []} onChange={(v) => setEdit({ ...edit, tokens: v })} disabled={!canEdit} testId="rule-tokens" />
                </Field>
                <Field label={t('assurance.sensitive.prefixes')} hint={t('assurance.sensitive.prefixesHint')} className="col-span-2">
                  <TokenList value={edit.prefixes || []} onChange={(v) => setEdit({ ...edit, prefixes: v })} disabled={!canEdit} testId="rule-prefixes" />
                </Field>
              </>
            )}
            {edit.kind === 'regex' && (
              <>
                <Field label={t('assurance.sensitive.scan.fPattern')} hint={t('assurance.sensitive.scan.fPatternHint')} className="col-span-2"><TextInput className="font-mono" value={edit.pattern} onChange={(e) => { setProbe(null); setEdit({ ...edit, pattern: e.target.value }); }} placeholder="^[A-Z]{2}\d{6}$" /></Field>
                <Field label={t('assurance.sensitive.scan.fValidator')} hint={t('assurance.sensitive.scan.fValidatorHint')}>
                  <Select value={edit.validator} disabled={edit.built_in} onChange={(v) => setEdit({ ...edit, validator: v })} options={VALIDATORS.map((v) => ({ value: v, label: v ? t(`assurance.sensitive.scan.validator.${v}`) : t('assurance.sensitive.scan.validator.none') }))} />
                </Field>
              </>
            )}
            {edit.kind === 'list' && (
              <>
                <Field label={t('assurance.sensitive.scan.fValues')} hint={t('assurance.sensitive.scan.fValuesHint')} className="col-span-2"><Textarea value={valuesText} rows={5} mono onChange={(v) => { setProbe(null); setValuesText(v); }} /></Field>
                <Field label={t('assurance.sensitive.scan.fMatchMode')} hint={t('assurance.sensitive.scan.fMatchModeHint')}>
                  <Select value={edit.match || 'exact'} onChange={(v) => setEdit({ ...edit, match: v })} options={[{ value: 'exact', label: t('assurance.sensitive.scan.matchExact') }, { value: 'token', label: t('assurance.sensitive.scan.matchToken') }]} />
                </Field>
              </>
            )}
            {edit.target === 'value' && (
              <>
                <Field label={t('assurance.sensitive.scan.fMinRatio')} hint={t('assurance.sensitive.scan.fMinRatioHint')}><NumInput value={edit.min_ratio} min={0} max={100} onChange={(n) => setEdit({ ...edit, min_ratio: n })} /></Field>
                <Field label={t('assurance.sensitive.scan.fMinMatches')} hint={t('assurance.sensitive.scan.fMinMatchesHint')}><NumInput value={edit.min_matches} min={0} max={1000} onChange={(n) => setEdit({ ...edit, min_matches: n })} /></Field>
                <Field label={t('assurance.sensitive.scan.fNameHints')} hint={t('assurance.sensitive.scan.fNameHintsHint')} className="col-span-2"><TextInput value={(edit.name_hints || []).join(', ')} onChange={(e) => setEdit({ ...edit, name_hints: csv(e.target.value) })} /></Field>
              </>
            )}
            <Field label={t('assurance.alerts.fDescription')} className="col-span-2"><TextInput value={edit.built_in ? ruleText(t, edit.id, 'desc', edit.description) : edit.description} disabled={edit.built_in} onChange={(e) => setEdit({ ...edit, description: e.target.value })} /></Field>
            {!isNew && (
              <div className="col-span-2 pt-3 border-t border-border space-y-2" data-testid="rule-exceptions">
                <div className="text-sm font-medium">
                  {t('assurance.sensitive.exceptionsTitle', { n: (edit.exceptions || []).length })}
                  <InfoHint text={t('assurance.sensitive.exceptionsHint')} className="ml-1" />
                </div>
                {(edit.exceptions || []).length > 0 && (
                  <ul className="text-xs space-y-1 max-h-44 overflow-y-auto">
                    {(edit.exceptions || []).map((x) => (
                      <li key={x.id} className="flex items-center gap-2">
                        <span className="font-mono">{x.db_name !== '*' ? `${x.db_name}.` : ''}{x.object}.{x.column === '*' ? t('assurance.sensitive.allColumns') : x.column}</span>
                        {x.matched && <span className="text-muted">({x.matched})</span>}
                        <span className="text-muted truncate flex-1" title={x.reason}>{x.reason}</span>
                        <span className="text-muted whitespace-nowrap">{x.created_by}</span>
                        {canEdit && <button type="button" onClick={() => delException(x)} className="p-0.5 text-danger cursor-pointer" aria-label={t('assurance.common.delete')}><Trash2 className="w-3 h-3" /></button>}
                      </li>
                    ))}
                  </ul>
                )}
              </div>
            )}
            <div className="col-span-2"><Toggle checked={edit.enabled} onChange={(b) => setEdit({ ...edit, enabled: b })} label={t('assurance.alerts.fEnabled')} /></div>

            {edit.target === 'value' && canTest && (
              <div className="col-span-2 pt-3 border-t border-border space-y-2">
                <div className="text-sm font-medium">
                  {t('assurance.sensitive.scan.testTitle')}
                  <InfoHint text={t('assurance.sensitive.scan.testHint')} className="ml-1" />
                </div>
                <div className="grid grid-cols-3 gap-3">
                  <Field label={t('assurance.sensitive.scan.testColumn')} hint={t('assurance.sensitive.scan.testColumnHint')}><TextInput value={sampleCol} onChange={(e) => setSampleCol(e.target.value)} /></Field>
                  <Field label={t('assurance.sensitive.scan.testValues')} className="col-span-2"><Textarea value={sampleText} rows={4} mono onChange={(v) => { setSampleText(v); setProbe(null); }} /></Field>
                </div>
                <div className="flex items-center gap-3">
                  <Btn onClick={runProbe} loading={probing} disabled={sampleLines.length === 0}>{t('assurance.sensitive.scan.testRun')}</Btn>
                  {probe && !probe.valid && <StatusBadge tone="danger" label={t('assurance.sensitive.scan.testInvalid')} title={probe.error} />}
                  {probe && !probe.valid && <span className="text-xs text-foreground break-all">{probe.error}</span>}
                  {probe && probe.valid && (
                    <span className="inline-flex items-center gap-2 text-xs" data-testid="rule-test-result">
                      <span className="tabular-nums">
                        <span className="font-medium">{probe.matches}</span>/{probe.sampled} {t('assurance.sensitive.scan.testMatched')}
                      </span>
                      {probe.result && probe.result.level !== 'none' ? <StatusBadge tone="warn" label={t('assurance.sensitive.scan.testWouldFlag', { l: t(`assurance.severity.${probe.result.level}`) })} /> : <StatusBadge tone="neutral" label={t('assurance.sensitive.scan.testWouldNot')} />}
                    </span>
                  )}
                </div>
                {probe && probe.valid && (
                  <ul className="text-xs font-mono space-y-0.5 max-h-40 overflow-y-auto">
                    {sampleLines.map((l, i) => (
                      <li key={i} className="flex items-center gap-1.5 text-foreground">
                        <Mark kind={probe.flags[i] ? 'ok' : 'fail'} /> <span className={probe.flags[i] ? '' : 'text-muted'}>{l}</span>
                      </li>
                    ))}
                  </ul>
                )}
              </div>
            )}
          </div>
        )}
      </Modal>
    </div>
  );
}

/** Word list editor: every word is a chip that can be removed; Enter or a comma adds a word; pasting a list adds all of it. */
function TokenList({ value, onChange, disabled, testId }: { value: string[]; onChange: (v: string[]) => void; disabled?: boolean; testId?: string }) {
  const { t } = useI18n();
  const [draft, setDraft] = useState('');
  const add = (raw: string) => {
    const next = [...value];
    for (const w of words(raw)) if (!next.includes(w.toLowerCase())) next.push(w.toLowerCase());
    onChange(next);
    setDraft('');
  };
  return (
    <div className="rounded-lg border border-border bg-surface p-2 flex flex-wrap gap-1.5 max-h-48 overflow-y-auto" data-testid={testId}>
      {value.map((w) => (
        <span key={w} className="inline-flex items-center gap-1 rounded-md border border-border bg-surface-2 px-1.5 py-0.5 font-mono text-xs">
          {w}
          {!disabled && (
            <button type="button" className="text-muted hover:text-danger cursor-pointer" aria-label={t('assurance.sensitive.removeWord', { w })} onClick={() => onChange(value.filter((x) => x !== w))}>
              <X className="h-3 w-3" aria-hidden="true" />
            </button>
          )}
        </span>
      ))}
      {!disabled && (
        <input
          value={draft}
          onChange={(e) => {
            if (/[,\n]/.test(e.target.value)) add(e.target.value);
            else setDraft(e.target.value);
          }}
          onKeyDown={(e) => {
            if (e.key === 'Enter') {
              e.preventDefault();
              if (draft.trim()) add(draft);
            } else if (e.key === 'Backspace' && !draft && value.length) onChange(value.slice(0, -1));
          }}
          onBlur={() => draft.trim() && add(draft)}
          placeholder={t('assurance.sensitive.addWordPh')}
          className="flex-1 min-w-[140px] bg-transparent text-xs outline-none px-1"
        />
      )}
    </div>
  );
}
