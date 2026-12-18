// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Reports -> "Build with AI": passes one sentence through the REAL question-answer engine (POST /analysis/ask) and shows the assistant's work step by step:
// the understood request, selected filters (tags), range/columns/grouping, the generated query (collapsible), which model answered and the row count.
// The report is then opened in the existing viewer, saved, or scheduled. Nothing is invented: whatever is not in the server response is not shown.
// Concepts the engine cannot build ("business hours", "row count" ...) come back as `unsupported` and become warning tags; without a model the rule-based
// result is shown with a visible note (rule_fallback). The model never blocks.

import React, { useCallback, useEffect, useState } from 'react';
import { AlertTriangle, BellRing, Bot, CalendarClock, Check, ExternalLink, ListChecks, RotateCcw, Save, Sparkles, X } from 'lucide-react';
import InfoHint from '@/components/ui/InfoHint';
import ProviderFallbackNotice from '@/components/assistant/ProviderFallbackNotice';
import { Card } from '@/components/ui/Card';
import EmptyState from '@/components/ui/EmptyState';
import { useConfigAccess } from '@/components/shell/useConfigAccess';
import { formatShape } from '@/lib/timezone';
import { useI18n } from '@/i18n';
import { fetchWithRetry } from '@/lib/api';
import LocalModelNotice from '@/components/ui/LocalModelNotice';
import { useAIJob } from '@/lib/useAIJob';
import { apiErrorText } from '@/lib/apiError';
import { useCapabilities } from '@/lib/capabilities';
import { fmtMs, fmtNum } from '@/lib/format';
import type { AskReport } from '@/components/reports/AssistantAsk';
import { useColumnLabel } from '@/components/reports/InlineCreateReport';

type Loc = { tr: string; en: string };
type Filter = { key: string; kind: string; label: Loc; value: string };
type Unknown = { kind: 'user' | 'database' | 'time'; text: string; suggestions: string[] };

export type BuilderMode = 'open' | 'save' | 'schedule' | 'alert';

type BuilderResult = {
  query: string;
  intent: string;
  llm_plan?: Record<string, unknown>;
  llm_ms: number;
  llm?: { source: 'external' | 'local'; provider?: string; model?: string; fallback?: Loc; requested?: { provider?: string; kind?: string; model?: string }; fallback_reason?: Loc; fallback_at?: string };
  rule_based?: boolean;
  rule_requested?: boolean;
  plan: { filters: Filter[]; unknown: Unknown[] };
  ignored: string[];
  total: number;
  took_ms: number;
  group_by?: string;
  group_count?: number;
  group_count_capped?: boolean;
  /** The single time zone of the answer (the server's display zone): the window line and filter labels use it. */
  time_zone?: string;
  report?: AskReport;
  unsupported?: { key: string; text: Loc }[];
  hints?: { key: string; text: Loc }[];
  where_text?: string;
  warning?: Loc;
  /** The one-sentence answer; for a refused question (plan_check.path = rejected) it says no reliable query could be built. */
  answer?: Loc;
  plan_check?: { path: 'model' | 'repaired' | 'rejected' | 'rule' };
  older_available?: boolean;
  older_from?: string;
  older_to?: string;
};

/** The window bound in the UI's date shape ("30 Nov 2026 00:00"), in the server's time zone (one zone per answer, named next to it). */
function fmtInZone(iso: string, zone?: string): string {
  try {
    return formatShape(iso, {}, undefined, zone || 'UTC');
  } catch {
    return iso;
  }
}

/** Error text starts with a capital letter (server messages are sometimes fragments starting lowercase). */
function capFirst(s: string, locale: string): string {
  const t = s.trim();
  return t ? t.charAt(0).toLocaleUpperCase(locale === 'en' ? 'en' : 'tr') + t.slice(1) : t;
}

/** Example sentences: a Go test (TestAIBuilderExamplesPlan) checks that they pass through the real planner. */
export const BUILDER_EXAMPLES = ['ddl', 'failed', 'sens', 'rows', 'dormant', 'login'] as const;

export default function AIReportBuilder({ onOpen }: { onOpen: (r: AskReport, question: string, mode: BuilderMode) => void }) {
  const { t, locale } = useI18n();
  const { label: columnLabel } = useColumnLabel();
  const { canConfigure, can } = useConfigAccess();
  const caps = useCapabilities();
  const scheduleOn = caps.hasCapability('scheduled_reports');
  const [text, setText] = useState('');
  const [asked, setAsked] = useState('');
  const [res, setRes] = useState<BuilderResult | null>(null);
  const [ignored, setIgnored] = useState<string[]>([]);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [cancelled, setCancelled] = useState(false);
  const L = useCallback((l?: Loc) => (l ? (locale === 'en' ? l.en : l.tr) : ''), [locale]);
  // A local model can take minutes: the work runs as a job that is polled, and it continues on the server even if the window closes.
  const aj = useAIJob<BuilderResult>('ask', 'builder');
  // On returning to the page an in-flight or finished question is found again (the job kept running on the server).
  useEffect(() => {
    void aj.resume({ ref: 'builder' }).then((o) => {
      if (!o || o.cancelled || !o.ok || !o.data) return;
      setRes(o.data);
      setAsked(o.data.query || '');
    });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [aj.resume]);
  useEffect(() => {
    void fetchWithRetry('/api/v1/analysis/ask/warm', { bypassCache: true, maxRetries: 0 }); // warm the name dictionary in the background
  }, []);

  const run = useCallback(async (q: string, ign: string[], win?: { from: string; to: string }) => {
    q = q.trim();
    if (!q) return;
    setLoading(true);
    setError(null);
    setCancelled(false);
    setAsked(q);
    const o = await aj.run('/api/v1/analysis/ask', { question: q, ignore: ign, limit: 1, rule_fallback: true, ...(win ? win : {}) });
    if (!o) return; // a newer question invalidated this run
    setLoading(false);
    if (o.cancelled) { setRes(null); setCancelled(true); return; } // a stale result must not remain under the new input
    if (!o.ok || !o.data) {
      setError(o.status === 503 ? `${t('aiBuilder.unavailable')} (${apiErrorText(o.error) || 'HTTP 503'})` : apiErrorText(o.error) || `HTTP ${o.status}`);
      setRes(null);
      return;
    }
    setRes(o.data);
  }, [t, aj]);

  const submit = (q: string) => {
    setText(q);
    setIgnored([]);
    void run(q, []);
  };
  const toggle = (key: string) => {
    const next = ignored.includes(key) ? ignored.filter((k) => k !== key) : [...ignored, key];
    setIgnored(next);
    void run(asked, next);
  };

  const rep = res?.report;
  const reportName = rep ? ((locale === 'en' && rep.name_en) || rep.name) : '';
  const dimText = (d: string) => (t(`aiBuilder.dim.${d}`) !== `aiBuilder.dim.${d}` ? t(`aiBuilder.dim.${d}`) : d);
  const has = (k: string) => t(k) !== k;
  // Step 1: the full sentence built from what the plan says (answer shape, report, grouping); it is not model text.
  const understoodText = (() => {
    if (!res || !rep) return t('aiBuilder.understoodNoReport');
    const key = `aiBuilder.understoodBy.${res.intent}`;
    const dim = res.group_by || rep.group_by || 'user';
    return t(has(key) ? key : 'aiBuilder.understoodBy.list', { report: reportName, dim: has(`aiBuilder.dimPlural.${dim}`) ? t(`aiBuilder.dimPlural.${dim}`) : dim });
  })();
  // Filter label: concept filters have self-explanatory labels ("Row count >= ..."); for the others the type prefix comes from the dictionary (UI language).
  const selfLabelled = ['offhours', 'sensitive', 'rows', 'accounts', 'dormant', 'sequence', 'loginfailed'];
  const chipPrefix = (f: Filter) => (selfLabelled.includes(f.key) || !has(`aiBuilder.chipPrefix.${f.kind}`) ? '' : t(`aiBuilder.chipPrefix.${f.kind}`));
  const unsupportedName = (k: string) => (has(`aiBuilder.unsupportedKey.${k}`) ? t(`aiBuilder.unsupportedKey.${k}`) : k.replace(/_/g, ' '));
  const canSchedule = scheduleOn && canConfigure && can('reports:export');
  // Report alert: same capability as a scheduled delivery plus alerts; admin only (same as creating an alert rule).
  const canAlert = scheduleOn && canConfigure && caps.hasCapability('alerts');

  const examples = (
    <div className="grid gap-2 sm:grid-cols-2 xl:grid-cols-3" data-testid="aib-examples">
      {BUILDER_EXAMPLES.map((k) => (
        // Each example is a clickable card: choosing one builds that report at once (ignored while a build runs).
        <Card key={k} variant="clickable" onClick={() => { if (!loading) submit(t(`aiBuilder.examples.${k}`)); }} testId={`aib-example-${k}`}
          className={`!py-3 !pl-3 !pr-9 text-left text-sm text-foreground ${loading ? 'pointer-events-none opacity-50' : ''}`}>
          {t(`aiBuilder.examples.${k}`)}
        </Card>
      ))}
    </div>
  );

  const step = (n: number, title: string, body: React.ReactNode) => (
    <li className="flex gap-3" data-testid={`aib-step-${n}`}>
      <span className="mt-0.5 flex h-5 w-5 shrink-0 items-center justify-center text-success"><Check className="h-4 w-4" /></span>
      <div className="min-w-0 flex-1 space-y-1">
        <div className="text-sm font-medium text-foreground">{title}</div>
        <div className="text-sm text-muted">{body}</div>
      </div>
    </li>
  );

  const params = (rep?.params || []).filter((p) => p.key && p.value);

  return (
    <div className="flex-1 min-h-0 flex flex-col overflow-hidden bg-surface" data-testid="ai-report-builder">
      <section className="shrink-0 border-b border-border px-5 py-4 space-y-3">
        <div className="flex items-start justify-between gap-3">
          <div className="min-w-0">
            <h2 className="inline-flex items-center gap-1.5 text-sm font-medium text-foreground"><Sparkles className="h-4 w-4 text-muted" /> {t('aiBuilder.title')}
              <InfoHint text={`${t('aiBuilder.sub')} ${t('aiBuilder.info')}`} guide="using/reports/" testId="aib-info" label={t('aiBuilder.title')} /></h2>
          </div>
        </div>
        <form className="flex flex-col gap-2 sm:flex-row" onSubmit={(e) => { e.preventDefault(); submit(text); }}>
          <input
            value={text}
            onChange={(e) => setText(e.target.value)}
            maxLength={500}
            placeholder={t('aiBuilder.ph')}
            aria-label={t('aiBuilder.inputLabel')}
            className="h-8 min-w-0 flex-1 rounded-md border border-border bg-background px-3 text-sm focus:outline-none focus:border-primary"
            data-testid="aib-input"
          />
          <button type="submit" disabled={loading || !text.trim()} data-testid="aib-build"
            className="inline-flex h-8 shrink-0 items-center justify-center gap-1.5 rounded-md bg-primary hover:bg-primary-hover px-4 text-sm font-medium text-primary-foreground disabled:opacity-50 cursor-pointer">
            <Sparkles className="h-4 w-4" /> {loading ? t('aiBuilder.building') : t('aiBuilder.build')}
          </button>
        </form>
        <div className="space-y-1.5">
          <div className="text-xs font-medium text-muted">{t('aiBuilder.tryOne')}</div>
          {examples}
        </div>
      </section>

      <section className="flex-1 min-h-0 overflow-y-auto px-5 py-4" data-testid="aib-result">
        {!res && !error && !loading && !cancelled && <EmptyState icon={ListChecks} title={t('aiBuilder.empty')} />}
        {cancelled && !res && !loading && <p role="status" className="text-sm text-muted" data-testid="aib-cancelled">{t('aiBuilder.cancelledLine')}</p>}
        {loading && !res && <p className="text-sm text-muted" role="status">{t('aiBuilder.building')}</p>}
        {aj.busy && <LocalModelNotice job={aj.job} slow={aj.slow} startedAt={aj.startedAt} onCancel={aj.job ? () => void aj.cancel() : undefined} onRuleNow={aj.job ? () => void aj.ruleNow() : undefined} />}

        {error && (
          <div className="space-y-3" data-testid="aib-error">
            <p role="alert" className="text-sm text-danger"><b>{t('aiBuilder.failedTitle')}.</b> {capFirst(error, locale)}</p>
            <div className="space-y-1">
              <div className="text-sm font-medium text-foreground">{t('aiBuilder.cannotTitle')}</div>
              <p className="text-sm text-muted" data-keep-visible>{t('aiBuilder.cannot')}</p>
            </div>
            <div className="space-y-1.5"><div className="text-xs font-medium text-muted">{t('aiBuilder.tryOne')}</div>{examples}</div>
          </div>
        )}

        {res && !error && (
          <div className={`space-y-4 ${loading ? 'opacity-60' : ''}`}>
            {res.rule_based && (
              <p role="status" className="flex items-start gap-2 text-sm text-warning" data-testid="aib-rulebased">
                <AlertTriangle className="mt-0.5 h-3.5 w-3.5 shrink-0" /> <span><b>{t(res.rule_requested ? 'aiBuilder.ruleRequested' : 'aiBuilder.ruleBased')}.</b> {t(res.rule_requested ? 'aiBuilder.ruleRequestedNote' : 'aiBuilder.ruleBasedNote')}</span>
              </p>
            )}
            <ol className="space-y-3">
              {step(1, t('aiBuilder.step.understood'), (
                <span role="status" className="text-foreground" data-testid="aib-understood">{understoodText}</span>
              ))}
              {step(2, t('aiBuilder.step.filters'), (
                <div className="space-y-1.5" data-testid="aib-filters">
                  <div className="flex flex-wrap gap-1.5">
                    {res.plan.filters.length === 0 && <span>{t('aiBuilder.noFilters')}</span>}
                    {res.plan.filters.map((f) => {
                      const off = res.ignored.includes(f.key);
                      return (
                        <span key={f.key + f.value} className={`inline-flex items-center gap-1 rounded-md border px-2 py-1 text-sm ${off ? 'border-border text-muted line-through' : 'border-border-strong text-foreground'}`}>
                          {chipPrefix(f) && <span className="text-muted">{chipPrefix(f)}:</span>} {L(f.label)}
                          <button type="button" onClick={() => toggle(f.key)} className="ml-0.5 text-muted hover:text-foreground cursor-pointer"
                            aria-label={off ? t('aiBuilder.restoreFilter') : t('aiBuilder.removeFilter')} title={off ? t('aiBuilder.restoreFilter') : t('aiBuilder.removeFilter')}>
                            {off ? <RotateCcw className="h-3 w-3" /> : <X className="h-3 w-3" />}
                          </button>
                        </span>
                      );
                    })}
                    {(res.unsupported || []).map((n) => (
                      <span key={n.key} title={L(n.text)} data-testid="aib-unsupported" className="inline-flex items-center gap-1 rounded-md border border-warning px-2 py-1 text-sm text-warning">
                        <AlertTriangle className="h-3 w-3" /> {t('aiBuilder.notApplied')}: {unsupportedName(n.key)}
                      </span>
                    ))}
                  </div>
                  {(res.unsupported || []).map((n) => <p key={n.key} role="alert" className="text-sm text-warning">{L(n.text)}</p>)}
                  {(res.hints || []).map((n) => <p key={n.key} data-testid="aib-hint" className="text-sm text-muted">{L(n.text)}</p>)}
                  {res.plan.unknown.map((u, i) => (
                    <p key={i} role="alert" className="text-sm text-warning">
                      {u.kind === 'time'
                        ? t('assistant.ask.unknownTime', { text: u.text, range: u.suggestions[0] || '' })
                        : t(u.kind === 'database' ? 'assistant.ask.unknownDatabase' : 'assistant.ask.unknownUser', { name: u.text })}
                      {u.kind !== 'time' && u.suggestions.length > 0 && <> {t('assistant.ask.closest')} <span className="font-mono">{u.suggestions.slice(0, 4).join(', ')}</span></>}
                    </p>
                  ))}
                </div>
              ))}
              {rep && step(3, t('aiBuilder.step.window'), (
                <div className="space-y-1.5" data-testid="aib-window">
                  <div className="text-foreground">{t('aiBuilder.windowLine', { from: fmtInZone(rep.from, res.time_zone), to: fmtInZone(rep.to, res.time_zone), zone: res.time_zone || 'UTC' })}</div>
                  {rep.columns && rep.columns.length > 0 && (
                    <div className="flex flex-wrap items-center gap-1.5">
                      <span>{t('aiBuilder.columnsLabel')}:</span>
                      {rep.columns.map((c) => <span key={c} title={c} className="rounded-md border border-border px-1.5 py-0.5 text-xs text-foreground">{columnLabel(c)}</span>)}
                    </div>
                  )}
                  <div>{rep.group_by ? t('aiBuilder.groupedBy', { dim: dimText(rep.group_by) }) : t('aiBuilder.oneRowPerEvent')}</div>
                </div>
              ))}
              {step(4, t('aiBuilder.step.query'), (
                <details data-testid="aib-query">
                  <summary className="cursor-pointer text-foreground underline underline-offset-2">{t('aiBuilder.queryShow')}</summary>
                  <div className="mt-1.5 space-y-2">
                    <p>{t('aiBuilder.queryNote')}</p>
                    {res.where_text && (<><div className="font-medium text-foreground">{t('aiBuilder.whereLabel')}</div><pre className="overflow-x-auto rounded-md bg-background p-2 font-mono text-xs text-foreground">{res.where_text}</pre></>)}
                    {params.length > 0 && (<><div className="font-medium text-foreground">{t('aiBuilder.paramsLabel')}</div><pre className="overflow-x-auto rounded-md bg-background p-2 font-mono text-xs text-foreground">{params.map((p) => `${p.key} ${p.value}`).join('\n')}</pre></>)}
                    {res.llm_plan && (<><div className="font-medium text-foreground">{t('aiBuilder.planLabel')}</div><pre className="overflow-x-auto rounded-md bg-background p-2 font-mono text-xs text-foreground">{JSON.stringify(res.llm_plan, null, 1)}</pre></>)}
                  </div>
                </details>
              ))}
              {step(5, t('aiBuilder.step.ran'), (
                <div className="space-y-1" data-testid="aib-ran">
                  <div className="text-foreground">
                    {res.plan_check?.path === 'rejected' ? (
                      <span className="text-warning" data-testid="aib-rejected">{res.answer ? L(res.answer) : ''}</span>
                    ) : res.group_by && res.group_count ? (
                      <b className="tabular-nums" data-testid="aib-total">{t(res.group_count_capped ? 'aiBuilder.groupsLineCapped' : 'aiBuilder.groupsLine', { events: fmtNum(res.total), groups: fmtNum(res.group_count) })}</b>
                    ) : (
                      <>
                        <b className="tabular-nums" data-testid="aib-total">{fmtNum(res.total)}</b>{' '}
                        {res.total === 0 ? t('aiBuilder.ranNone') : res.total === 1 ? t('aiBuilder.ranBodyOne', { ms: fmtMs(res.took_ms) }) : t('aiBuilder.ranBody', { ms: fmtMs(res.took_ms) })}
                      </>
                    )}
                    {res.group_by && res.group_count ? <span className="text-muted"> · {fmtMs(res.took_ms)}</span> : null}
                  </div>
                  <div className="flex flex-wrap items-center gap-2">
                    {!res.rule_based && res.llm && (
                      <span className="inline-flex items-center gap-1 text-xs text-muted" data-testid="aib-model">
                        <Bot className="h-3 w-3" />
                        {res.llm.source === 'external' ? t('aiBuilder.answeredBy', { model: `${res.llm.provider || ''} · ${res.llm.model || ''}` }) : t('aiBuilder.answeredLocal')}
                      </span>
                    )}
                    {res.llm?.fallback && <ProviderFallbackNotice fallback={res.llm.fallback} testId="aib-llm-fallback" />}
                    {res.warning && <span className="text-sm">{L(res.warning)}</span>}
                  </div>
                  {res.total === 0 && res.older_available && res.older_from && res.older_to && (
                    <button type="button" disabled={loading} onClick={() => void run(asked, ignored, { from: res.older_from!, to: res.older_to! })}
                      className="inline-flex h-8 items-center gap-1 rounded-md border border-border-strong px-2.5 text-sm font-medium text-foreground hover:bg-surface-2 cursor-pointer" data-testid="aib-older">
                      <RotateCcw className="h-3 w-3" /> {t('aiBuilder.olderTitle')}
                    </button>
                  )}
                </div>
              ))}
            </ol>

            {rep && (
              <div className="space-y-2 border-t border-border pt-3" data-testid="aib-actions">
                <div className="flex flex-wrap items-center gap-2">
                  <button type="button" onClick={() => onOpen(rep, asked, 'open')} data-testid="aib-open" title={t('aiBuilder.openHint')}
                    className="inline-flex h-8 items-center gap-1.5 rounded-md bg-primary hover:bg-primary-hover px-3 text-sm font-medium text-primary-foreground cursor-pointer">
                    <ExternalLink className="h-4 w-4" /> {t('aiBuilder.openReport')}
                  </button>
                  <button type="button" disabled={!canConfigure} onClick={() => onOpen(rep, asked, 'save')} data-testid="aib-save" title={t('aiBuilder.saveHint')}
                    className="inline-flex h-8 items-center gap-1.5 rounded-md border border-border-strong px-3 text-sm font-medium text-foreground hover:bg-surface-2 disabled:opacity-50 cursor-pointer">
                    <Save className="h-4 w-4 text-muted" /> {t('aiBuilder.saveReport')}
                  </button>
                  {scheduleOn && (
                    <button type="button" disabled={!canSchedule} onClick={() => onOpen(rep, asked, 'schedule')} data-testid="aib-schedule" title={t('aiBuilder.scheduleHint')}
                      className="inline-flex h-8 items-center gap-1.5 rounded-md border border-border-strong px-3 text-sm font-medium text-foreground hover:bg-surface-2 disabled:opacity-50 cursor-pointer">
                      <CalendarClock className="h-4 w-4 text-muted" /> {t('aiBuilder.scheduleReport')}
                    </button>
                  )}
                  {canAlert && (
                    <button type="button" onClick={() => onOpen(rep, asked, 'alert')} data-testid="aib-alert" title={t('aiBuilder.alertHint')}
                      className="inline-flex h-8 items-center gap-1.5 rounded-md border border-border-strong px-3 text-sm font-medium text-foreground hover:bg-surface-2 cursor-pointer">
                      <BellRing className="h-4 w-4 text-muted" /> {t('reportAlert.button')}
                    </button>
                  )}
                </div>
                {!canConfigure && <p className="text-sm text-warning" data-keep-visible>{t('aiBuilder.saveNeedsAdmin')}</p>}
                {canConfigure && scheduleOn && !can('reports:export') && <p className="text-sm text-warning" data-keep-visible>{t('aiBuilder.scheduleNeedsExport')}</p>}
                {!scheduleOn && <p className="text-sm text-muted" data-testid="aib-schedule-ee">{t('aiBuilder.scheduleEnterprise')}</p>}
              </div>
            )}
          </div>
        )}
      </section>
    </div>
  );
}
