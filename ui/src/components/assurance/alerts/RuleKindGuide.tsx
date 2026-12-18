// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Kind-specific part of the rule editor: what the selected kind watches, its selectable conditions, its parameters and the
// "This rule raises an alert when: ..." preview sentence. Definitions come from the server catalog (GET /api/v1/assurance/alert-rules -> catalog);
// choices are written to the rule's JSON parameters (the JSON can also be edited by hand under "Advanced").

import React, { useMemo, useState } from 'react';
import Link from 'next/link';
import { PlayCircle } from 'lucide-react';
import { useI18n } from '@/i18n';
import { Btn, ErrorBox, Field, NumInput, Select, Spinner, TextInput, Toggle, apiCallRaw, useApi, useLoc, type Loc } from '../shared';
import StatusBadge from '@/components/ui/StatusBadge';
import MetaList from '@/components/ui/MetaList';
import { Disclosure } from '../Disclosure';
import InfoHint from '@/components/ui/InfoHint';
import { useReportText, type ReportTextFields } from '@/components/reports/reportText';

interface KindOption {
  value: string;
  label: Loc;
  desc: Loc;
}

interface KindParam {
  key: string;
  type: 'int' | 'number' | 'bool' | 'enum' | 'text' | 'regex' | 'report';
  optional?: boolean;
  label: Loc;
  hint: Loc;
  default?: unknown;
  min?: number;
  max?: number;
  unit?: string;
  options?: KindOption[];
  for_conditions?: string[];
  advanced?: boolean;
}

export interface KindInfo {
  kind: string;
  label: Loc;
  desc: Loc;
  category: string;
  severity: string;
  mode: 'event' | 'state';
  conditions?: KindOption[];
  conditions_param?: string;
  conditions_multi?: boolean;
  conditions_label: Loc;
  params: KindParam[];
  scoped?: boolean;
  simulate?: boolean;
  example: Loc;
  defaults: Record<string, unknown>;
}

type Params = Record<string, unknown>;

function parseParams(text: string): Params | null {
  try {
    const p = JSON.parse(text || '{}');
    return p && typeof p === 'object' && !Array.isArray(p) ? (p as Params) : null;
  } catch {
    return null;
  }
}

/** Selected conditions: the "checks" array or the older single "check"; the "ops" array; "condition" as a single value. */
function selectedConditions(info: KindInfo, p: Params): string[] {
  const key = info.conditions_param;
  if (!key) return [];
  if (key === 'checks') {
    const arr = Array.isArray(p.checks) ? (p.checks as unknown[]).map(String) : [];
    const one = typeof p.check === 'string' && p.check ? [p.check] : [];
    return Array.from(new Set([...arr, ...one]));
  }
  const v = p[key];
  if (Array.isArray(v)) return (v as unknown[]).map(String);
  if (typeof v === 'string' && v) return key === 'ops' ? v.split(',').map((x) => x.trim()).filter(Boolean) : [v];
  // object_op/off_hours: without ops the evaluator's default applies.
  if (key === 'ops') return info.kind === 'off_hours' ? ['SELECT', 'INSERT', 'UPDATE', 'DELETE', 'TRUNCATE', 'DDL', 'DCL'] : ['DELETE', 'TRUNCATE'];
  return [];
}

/** Fills {param} placeholders with the rule's value (or the catalog default). */
function fill(text: string, info: KindInfo, p: Params, extra: Record<string, string>): string {
  return text.replace(/\{(\w+)\}/g, (m, k: string) => {
    if (k in extra) return extra[k];
    const v = p[k] ?? info.params.find((x) => x.key === k)?.default;
    return v === undefined || v === null || v === '' ? '…' : String(v);
  });
}

interface ReportOption extends ReportTextFields {
  saved_params?: { key: string; value: string }[];
}

interface PreviewField {
  name: string;
  name_en?: string;
  value: string;
  value_en?: string;
}
interface PreviewMatch {
  severity?: string;
  title: string;
  title_en?: string;
  summary: string;
  summary_en?: string;
  fields?: PreviewField[];
}
/** POST /api/v1/assurance/alert-rules/preview */
interface PreviewResult {
  total: number;
  matches?: PreviewMatch[];
}

export default function RuleKindGuide({ info, paramsText, onChange, canPreview, rule }: { info: KindInfo; paramsText: string; onChange: (v: string) => void; canPreview: boolean; rule: { name: string; kind: string; severity: string; category: string } }) {
  const { t } = useI18n();
  const loc = useLoc();
  const params = parseParams(paramsText);
  const isReport = info.kind === 'report';
  const reports = useApi<{ reports: ReportOption[] }>(isReport ? '/api/v1/system/reports/catalog' : null);
  const rt = useReportText();
  const [pv, setPv] = useState<{ loading: boolean; err: string; res: PreviewResult | null } | null>(null);

  const reportList = useMemo(() => reports.data?.reports || [], [reports.data]);
  if (!params) return <p className="col-span-2 text-xs text-danger">{t('assurance.alerts.badJson')}</p>;
  const write = (p: Params) => onChange(JSON.stringify(p, null, 2));
  const set = (k: string, v: unknown) => {
    const p = { ...params };
    if (v === undefined || v === '' || (typeof v === 'number' && !Number.isFinite(v))) delete p[k];
    else p[k] = v;
    write(p);
  };
  const conds = info.conditions || [];
  const sel = selectedConditions(info, params);
  const toggleCond = (v: string) => {
    const key = info.conditions_param!;
    const p = { ...params };
    if (!info.conditions_multi) {
      p[key] = v;
    } else {
      const s = new Set(sel);
      if (s.has(v)) s.delete(v);
      else s.add(v);
      // Catalog order is kept; the older single "check" field moves into the array.
      p[key] = conds.map((c) => c.value).filter((x) => s.has(x));
      if (key === 'checks') delete p.check;
    }
    write(p);
  };
  const visible = (prm: KindParam) => !prm.for_conditions || prm.for_conditions.some((c) => sel.includes(c));
  const reportName = String(params.report_name || '');
  const reportItem = reportList.find((r) => r.report_name === reportName);
  const extra: Record<string, string> = { report_name: reportItem ? rt.name(reportItem) : reportName || '…' };
  if (isReport) {
    // Report window and interval are written as readable durations (1440 -> "24 hours").
    const dur = (v: unknown) => {
      const n = Number(v);
      if (!Number.isFinite(n) || n <= 0) return '…';
      if (n % 1440 === 0) return t('assurance.alerts.kindGuide.dur.days', { n: n / 1440 });
      if (n % 60 === 0) return t('assurance.alerts.kindGuide.dur.hours', { n: n / 60 });
      return t('assurance.alerts.kindGuide.dur.minutes', { n });
    };
    extra.window_minutes = dur(params.window_minutes ?? 60);
    extra.interval_minutes = dur(params.interval_minutes ?? 15);
  }
  const selOpts = conds.filter((c) => sel.includes(c.value));
  extra.conditions = selOpts.map((c) => loc(c.label)).join(' / ') || '…';
  // Condition descriptions complete the sentence as bullets; operation conditions ("ops") are already part of the sentence itself.
  const bullets = info.conditions_param && info.conditions_param !== 'ops' ? selOpts.map((c) => fill(loc(c.desc), info, params, extra)) : [];

  const unit = (u?: string) => (u ? t(`assurance.alerts.kindGuide.unit.${u}`) : '');
  const renderParam = (prm: KindParam) => {
    const raw = params[prm.key];
    const label = (
      <span>
        {loc(prm.label)} {prm.unit && <span className="text-muted font-normal">({unit(prm.unit)})</span>}
      </span>
    );
    const hint = (
      <>
        {loc(prm.hint)}
        {prm.optional && <span className="block">{t('assurance.alerts.kindGuide.optionalHint')}</span>}
      </>
    );
    switch (prm.type) {
      case 'bool':
        return (
          <div key={prm.key} className="flex items-center gap-1">
            <Toggle checked={raw === undefined ? prm.default === true : raw === true || raw === 'true'} onChange={(b) => set(prm.key, b)} label={loc(prm.label)} />
            <InfoHint text={loc(prm.hint)} />
          </div>
        );
      case 'enum':
        return (
          <Field key={prm.key} label={label} hint={hint}>
            <Select value={String(raw ?? prm.default ?? '')} onChange={(v) => set(prm.key, v)} options={(prm.options || []).map((o) => ({ value: o.value, label: loc(o.label) }))} />
          </Field>
        );
      case 'report':
        return (
          <Field key={prm.key} label={label} hint={hint} className="md:col-span-2">
            {reports.loading && !reports.data ? (
              <Spinner label={t('assurance.common.loading')} />
            ) : (
              <Select
                value={reportName}
                onChange={(v) => set(prm.key, v || undefined)}
                options={[{ value: '', label: t('assurance.alerts.kindGuide.pickReport') }, ...reportList.map((r) => ({ value: r.report_name, label: rt.name(r) })), ...(reportName && !reportItem && !reports.loading ? [{ value: reportName, label: reportName }] : [])]}
              />
            )}
            {reports.error && <span className="block text-xs text-danger">{t('assurance.alerts.kindGuide.reportsUnavailable')}</span>}
            {reportItem && (() => {
              const filters = (reportItem.saved_params || []).filter((p) => p.key !== 'group_by' && p.key !== '_columns_order');
              return (
                <span className="block space-y-1 text-xs text-muted">
                  {filters.length > 0 ? <MetaList items={filters.map((p) => ({ label: p.key, value: p.value }))} testId="rule-kind-report-filters" /> : <span className="block">{t('assurance.alerts.kindGuide.reportNoFilters')}</span>}
                  <Link href={`/reports?open=${encodeURIComponent(reportItem.report_name)}`} className="font-medium text-primary hover:underline">{t('assurance.alerts.kindGuide.reportOpen')}</Link>
                </span>
              );
            })()}
          </Field>
        );
      case 'int':
      case 'number':
        if (prm.options?.length) {
          const cur = String(raw ?? prm.default ?? '');
          const opts = prm.options.map((o) => ({ value: o.value, label: loc(o.label) }));
          if (cur && !opts.some((o) => o.value === cur)) opts.push({ value: cur, label: `${cur} ${unit(prm.unit)}` });
          return (
            <Field key={prm.key} label={label} hint={hint}>
              <Select value={cur} onChange={(v) => set(prm.key, Number(v))} options={opts} />
            </Field>
          );
        }
        return (
          <Field key={prm.key} label={label} hint={hint}>
            <NumInput
              value={raw === undefined || raw === '' ? (prm.optional ? NaN : Number(prm.default ?? NaN)) : Number(raw)}
              min={prm.min}
              max={prm.max}
              step={prm.type === 'number' ? 0.1 : 1}
              onChange={(n) => set(prm.key, Number.isFinite(n) ? n : prm.optional ? undefined : n)}
            />
          </Field>
        );
      default:
        return (
          <Field key={prm.key} label={label} hint={hint}>
            <TextInput value={String(raw ?? '')} placeholder={prm.default !== undefined ? String(prm.default) : ''} onChange={(e) => set(prm.key, e.target.value || undefined)} className={prm.type === 'regex' ? 'font-mono' : ''} />
          </Field>
        );
    }
  };
  const basic = info.params.filter((p) => !p.advanced && visible(p));
  const advanced = info.params.filter((p) => p.advanced && visible(p));

  const preview = async () => {
    setPv({ loading: true, err: '', res: null });
    const r = await apiCallRaw('POST', '/api/v1/assurance/alert-rules/preview', { rule: { ...rule, params }, hours: 24 });
    setPv({ loading: false, err: r.ok ? '' : r.json?.detail || r.json?.error || `HTTP ${r.status}`, res: r.ok ? (r.json as PreviewResult) : null });
  };

  return (
    <div className="col-span-2 border-b border-border pb-3 space-y-3" data-testid="rule-kind-guide">
      <div className="space-y-1">
        <div className="flex flex-wrap items-center gap-2">
          <h3 className="text-sm font-medium">{loc(info.label)}</h3>
          <StatusBadge tone={info.mode === 'state' ? 'info' : 'running'} label={t(info.mode === 'state' ? 'assurance.alerts.kindGuide.modeState' : 'assurance.alerts.kindGuide.modeEvent')} />
          <InfoHint text={t(info.mode === 'state' ? 'assurance.alerts.kindGuide.modeStateHint' : 'assurance.alerts.kindGuide.modeEventHint')} guide="using/assurance/alerts/" />
        </div>
        <p className="text-xs text-foreground/85">{loc(info.desc)}</p>
      </div>

      {conds.length > 0 && (
        <fieldset className="space-y-1.5" data-testid="rule-kind-conditions">
          <legend className="text-xs font-medium text-foreground/85 mb-1">{loc(info.conditions_label)}</legend>
          <div className={`grid gap-1.5 ${info.conditions_param === 'ops' ? 'grid-cols-1 md:grid-cols-2' : 'grid-cols-1'}`}>
            {conds.map((c) => (
              <label key={c.value} className="flex items-start gap-2 text-xs cursor-pointer p-1.5 rounded-md hover:bg-surface-2/60">
                <input type={info.conditions_multi ? 'checkbox' : 'radio'} name={`cond-${info.kind}`} className="mt-0.5" checked={sel.includes(c.value)} onChange={() => toggleCond(c.value)} />
                <span>
                  <span className="font-medium">{loc(c.label)}</span>
                  {info.conditions_param !== 'ops' && <span className="block text-muted">{fill(loc(c.desc), info, params, extra)}</span>}
                </span>
              </label>
            ))}
          </div>
          {sel.length === 0 && <p className="text-xs text-warning" role="status">{t('assurance.alerts.kindGuide.pickCondition')}</p>}
        </fieldset>
      )}

      {basic.length > 0 && <div className="grid grid-cols-1 md:grid-cols-2 gap-3">{basic.map(renderParam)}</div>}
      {advanced.length > 0 && (
        <Disclosure kind="advanced" summary={t('assurance.alerts.kindGuide.advancedParams')}>
          <div className="grid grid-cols-1 md:grid-cols-2 gap-3 pt-2">{advanced.map(renderParam)}</div>
        </Disclosure>
      )}

      <div className="p-2.5 rounded-md bg-background border border-border text-xs space-y-1" data-testid="rule-kind-sentence">
        <p className="font-medium">
          {t('assurance.alerts.kindGuide.sentenceTitle')}
          {info.mode === 'state' && <InfoHint text={t('assurance.alerts.kindGuide.stateResolves')} className="ml-1" />}
        </p>
        <p>{fill(loc(info.example), info, params, extra)}</p>
        {bullets.length > 0 && (
          <ul className="list-disc pl-5 space-y-0.5">
            {bullets.map((b, i) => (
              <li key={i}>{b}</li>
            ))}
          </ul>
        )}
      </div>

      {canPreview && (
        <div className="space-y-2">
          <div className="flex flex-wrap items-center gap-2">
            <Btn onClick={preview} loading={pv?.loading}>
              <PlayCircle className="w-3.5 h-3.5" /> {t('assurance.alerts.kindGuide.previewBtn')}
            </Btn>
            <InfoHint text={t(info.mode === 'state' ? 'assurance.alerts.kindGuide.previewHintState' : 'assurance.alerts.kindGuide.previewHintEvent')} />
          </div>
          {pv?.err && <ErrorBox error={pv.err} />}
          {pv?.res && (
            <div className="text-xs space-y-1.5" data-testid="rule-kind-preview">
              <p className="font-medium">{pv.res.total > 0 ? t('assurance.alerts.kindGuide.previewFound', { n: pv.res.total }) : t('assurance.alerts.kindGuide.previewNone')}</p>
              {(pv.res.matches || []).slice(0, 5).map((m, i) => (
                <div key={i} className="p-2 rounded-md border border-border bg-background space-y-0.5">
                  <div className="flex items-center gap-2">
                    {(m.severity || rule.severity) && <StatusBadge status={m.severity || rule.severity} label={t(`assurance.severity.${m.severity || rule.severity}`)} />}
                    <span className="font-medium">{loc({ tr: m.title, en: m.title_en || '' })}</span>
                  </div>
                  <p className="text-muted">{loc({ tr: m.summary, en: m.summary_en || '' })}</p>
                  {isReport && Array.isArray(m.fields) && (
                    <ul className="text-xs space-y-0.5">
                      {m.fields.map((f, j) => (
                        <li key={j} className="break-words">
                          <span className="text-muted">{loc({ tr: f.name, en: f.name_en || '' })}:</span> {loc({ tr: f.value, en: f.value_en || '' })}
                        </li>
                      ))}
                    </ul>
                  )}
                </div>
              ))}
            </div>
          )}
        </div>
      )}
    </div>
  );
}
