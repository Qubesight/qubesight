// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Reports -> Ask: a local language model turns a question such as "when did user X run DROP DATABASE?" into a query plan; the server builds the
// filters, SQL and one-sentence answer (the model never sees the data). Each understood filter is shown as a removable tag; a name that is not in
// the data is reported as not found together with the closest names.

import React, { useCallback, useEffect, useState } from 'react';
import { Bot, Download, ExternalLink, FileText, MessageSquareText, RotateCcw, Search, X } from 'lucide-react';
import Link from 'next/link';
import InfoHint from '@/components/ui/InfoHint';
import StatusBadge from '@/components/ui/StatusBadge';
import { useChatStatus } from '@/lib/aiChat';
import { useI18n } from '@/i18n';
import { fetchWithRetry } from '@/lib/api';
import LocalModelNotice from '@/components/ui/LocalModelNotice';
import ProviderFallbackNotice from '@/components/assistant/ProviderFallbackNotice';
import { useAIJob } from '@/lib/useAIJob';
import { apiErrorText } from '@/lib/apiError';
import { fmtDateTime, fmtMs, fmtNum } from '@/lib/format';

type Loc = { tr: string; en: string };
type Filter = { key: string; kind: string; label: Loc; value: string };
type Unknown = { kind: 'user' | 'database' | 'time'; text: string; suggestions: string[] };
type Bucket = { key: string; count: number };
type Ev = { time: string; user: string; client_ip: string; asset: string; engine: string; database: string; verb: string; request_type: string; sql: string };
/** group_by: for a "most ..." answer the report opens in count mode over the same dimension (the numbers in the answer). */
export type AskReport = { name: string; name_en?: string; params: { key: string; value: string }[]; from: string; to: string; dropped?: string[]; group_by?: string; columns?: string[] };

type AskResult = {
  query: string;
  answer: Loc;
  intent: string;
  llm_plan?: Record<string, unknown>;
  llm_ms: number;
  /** No model planned this answer: the plan was read from keywords (rule_requested: the person asked for it, otherwise the model failed). */
  rule_based?: boolean;
  rule_requested?: boolean;
  llm?: { source: 'external' | 'local'; provider?: string; kind?: string; model?: string; fallback?: Loc; requested?: { provider?: string; kind?: string; model?: string }; fallback_reason?: Loc; fallback_at?: string };
  plan: { filters: Filter[]; unknown: Unknown[] };
  ignored: string[];
  total: number;
  by_verb: Bucket[];
  by_user: Bucket[];
  by_period: Bucket[];
  period: 'day' | 'month';
  events: Ev[];
  time_zone: string;
  took_ms: number;
  archive: boolean;
  warning?: Loc;
  report?: AskReport;
  group_by?: 'user' | 'database' | 'object' | 'server' | 'client' | 'program' | 'operation';
  by_group?: Bucket[];
  summary?: boolean;
  /** No results in the last year but older data exists: offers a "look further back?" prompt and the suggested range (UTC). */
  older_available?: boolean;
  /** Plan check (2.0.140): model | repaired | rejected | rule. `rejected`: no reliable query could be built; total is not a count. */
  plan_check?: { path: 'model' | 'repaired' | 'rejected' | 'rule'; repairs?: { kind: string; action: string; value: string }[]; reasked?: boolean; problems?: string[] };
  older_from?: string;
  older_to?: string;
};

// Only a short preview is shown here; the full events (server pagination, exact count, CSV/PDF) live in the answer's report.
const ASK_EVENT_LIMIT = 25;

const EXAMPLES = ['topUser', 'drop', 'dbadmin', 'dml', 'failed', 'grant', 'table', 'topTable'] as const;

function csvCell(v: string) {
  const s = /^[=+\-@\t\r]/.test(v) ? `'${v}` : v;
  return `"${s.replace(/"/g, '""')}"`;
}

// The second argument of onOpenReport is the question itself: the report is saved under that name in My reports.
export default function AssistantAsk({ onOpenReport }: { onOpenReport?: (r: AskReport, question: string) => void }) {
  const { t, locale } = useI18n();
  const [text, setText] = useState('');
  const [res, setRes] = useState<AskResult | null>(null);
  const [ignored, setIgnored] = useState<string[]>([]);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [cancelled, setCancelled] = useState(false);
  const [open, setOpen] = useState<number | null>(null);
  // "Look further back": the user sees and can edit the range; on confirm the same question is asked with an explicit range (UTC day boundaries).
  const [older, setOlder] = useState<{ from: string; to: string } | null>(null);
  const [olderErr, setOlderErr] = useState<string | null>(null);

  const L = useCallback((l?: Loc) => (l ? (locale === 'en' ? l.en : l.tr) : ''), [locale]);
  const { status: chat } = useChatStatus();
  useEffect(() => {
    void fetchWithRetry('/api/v1/analysis/ask/warm', { bypassCache: true, maxRetries: 0 }); // warm the name dictionary in the background
  }, []);
  // An in-flight question is cancelled when the user leaves the page (or the Ask tab) or asks a new one: the browser aborts the request and the server
  // cancels the model call and the ClickHouse query via the request context.
  // A local model can take minutes: the work runs as a job that is polled, and it continues on the server even if the window closes.
  const aj = useAIJob<AskResult>('ask', 'ask');
  useEffect(() => {
    void aj.resume({ ref: 'ask' }).then((o) => {
      if (!o || o.cancelled || !o.ok || !o.data) return;
      setRes(o.data);
      setText(o.data.query || '');
    });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [aj.resume]);

  const run = useCallback(async (q: string, ign: string[], win?: { from: string; to: string }) => {
    q = q.trim();
    if (!q) return;
    setLoading(true);
    setError(null);
    setCancelled(false);
    const o = await aj.run('/api/v1/analysis/ask', { question: q, ignore: ign, limit: ASK_EVENT_LIMIT, ...(win ? { from: win.from, to: win.to } : {}) });
    if (!o) return; // left the page or a newer question was asked
    setLoading(false);
    if (o.cancelled) { setRes(null); setCancelled(true); return; } // a stale result must not remain under the new input
    if (!o.ok || !o.data) {
      setError(o.status === 503 ? `${t('assistant.ask.unavailable')} (${apiErrorText(o.error) || 'HTTP 503'})` : apiErrorText(o.error) || `HTTP ${o.status}`);
      setRes(null);
      return;
    }
    setRes(o.data);
    setOpen(null);
    setOlder(null);
    setOlderErr(null);
  }, [t, aj]);

  const submit = (q: string) => {
    setText(q);
    setIgnored([]);
    void run(q, []);
  };
  const toggle = (key: string) => {
    const next = ignored.includes(key) ? ignored.filter((k) => k !== key) : [...ignored, key];
    setIgnored(next);
    void run(res?.query || text, next);
  };
  const applySuggestion = (u: Unknown, s: string) => {
    const re = new RegExp(u.text.replace(/[.*+?^${}()|[\]\\]/g, '\\$&'), 'i');
    submit((res?.query || text).replace(re, s));
  };

  const openOlder = () => {
    if (!res?.older_from || !res?.older_to) return;
    setOlderErr(null);
    setOlder({ from: res.older_from.slice(0, 10), to: res.older_to.slice(0, 10) });
  };
  const runOlder = () => {
    if (!older || !res) return;
    if (!older.from || !older.to || older.from > older.to) {
      setOlderErr(t('assistant.ask.older.invalid'));
      return;
    }
    void run(res.query || text, ignored, { from: `${older.from}T00:00:00Z`, to: `${older.to}T23:59:59Z` });
  };

  const exportCsv = () => {
    if (!res?.events.length) return;
    const head = ['time', 'user', 'client_ip', 'asset', 'engine', 'database', 'verb', 'request_type', 'sql'];
    const lines = [head.join(',')].concat(res.events.map((e) => [e.time, e.user, e.client_ip, e.asset, e.engine, e.database, e.verb, e.request_type, e.sql].map(csvCell).join(',')));
    const blob = new Blob(['﻿' + lines.join('\n')], { type: 'text/csv;charset=utf-8' });
    const a = document.createElement('a');
    a.href = URL.createObjectURL(blob);
    a.download = 'qubesight-assistant.csv';
    a.click();
    URL.revokeObjectURL(a.href);
  };

  const kindLabel = (k: string) => t(`assistant.ask.kinds.${k}`);
  const maxPeriod = Math.max(1, ...(res?.by_period || []).map((b) => b.count));
  const allFilters = res?.plan.filters || [];

  return (
    <div className="space-y-3" data-testid="assistant-ask">
      {chat?.available && (
        <p className="flex flex-wrap items-center gap-2 text-sm text-foreground border-b border-border pb-2" data-testid="assistant-ask-aichat">
          {t('aichat.askBanner')}
          <Link href="/assistant" className="font-medium text-primary hover:underline">{t('aichat.title')} →</Link>
        </p>
      )}
      <form className="flex flex-col gap-2 sm:flex-row" onSubmit={(e) => { e.preventDefault(); submit(text); }}>
        <div className="relative flex-1">
          <MessageSquareText className="absolute left-3 top-1/2 -translate-y-1/2 w-4 h-4 text-muted" />
          <input
            value={text}
            onChange={(e) => setText(e.target.value)}
            maxLength={500}
            placeholder={t('assistant.ask.placeholder')}
            className="h-8 w-full rounded-md border border-border bg-background pl-9 pr-3 text-sm focus:outline-none focus:border-primary"
            data-testid="assistant-ask-input"
          />
        </div>
        <button type="submit" disabled={loading || !text.trim()} className="inline-flex h-8 items-center justify-center gap-1.5 rounded-md bg-primary hover:bg-primary-hover px-3 text-sm font-medium text-primary-foreground disabled:opacity-50 cursor-pointer">
          <Search className="w-4 h-4" /> {loading ? t('assistant.ask.running') : t('assistant.ask.run')}
        </button>
        <span className="inline-flex items-center justify-center"><InfoHint text={t('assistant.ask.intro')} guide="using/assistant/" label={t('assistant.ask.title')} testId="assistant-ask-info" /></span>
      </form>
      <div className="grid sm:grid-cols-2 border-t border-border">
        {EXAMPLES.map((k) => (
          <button key={k} type="button" onClick={() => submit(t(`assistant.ask.examples.${k}`))}
            className="text-left border-b border-border px-1 py-2 text-sm text-muted hover:text-foreground hover:bg-surface-2 cursor-pointer">
            {t(`assistant.ask.examples.${k}`)}
          </button>
        ))}
      </div>

      {cancelled && !aj.busy && !res && <p role="status" className="text-xs text-muted" data-testid="ask-cancelled">{t('aiJob.cancelled')}</p>}
      {aj.busy && <LocalModelNotice job={aj.job} slow={aj.slow} startedAt={aj.startedAt} onCancel={aj.job ? () => void aj.cancel() : undefined} onRuleNow={aj.job ? () => void aj.ruleNow() : undefined} />}

      {error && <p role="alert" className="text-sm text-danger">{error}</p>}

      {res && (
        <div className="space-y-3">
          <div className="border-t border-border pt-3" data-testid="assistant-ask-answer">
            <div className="mb-1 inline-flex items-center gap-1.5 text-xs font-medium text-muted">
              <Bot className="w-3.5 h-3.5" /> {t('assistant.ask.answer')}
            </div>
            <p className="text-sm text-foreground break-words">{L(res.answer)}</p>
            {res.warning && <p className="mt-1 text-xs text-muted">{L(res.warning)}</p>}
            {res.older_available && !older && (
              <button type="button" onClick={openOlder} className="mt-2 inline-flex items-center gap-1 rounded-md border border-border-strong px-3 py-1.5 text-xs font-medium text-primary hover:bg-surface-2 cursor-pointer" data-testid="assistant-ask-older">
                <RotateCcw className="w-3.5 h-3.5" /> {t('assistant.ask.older.button')}
              </button>
            )}
            {res.older_available && older && (
              <div className="mt-2 border-t border-border pt-3 text-xs space-y-2" data-testid="assistant-ask-older-range">
                <div className="inline-flex items-center gap-1.5 font-medium text-foreground">{t('assistant.ask.older.title')} <InfoHint text={t('assistant.ask.older.hint')} /></div>
                <div className="flex flex-wrap items-end gap-2">
                  <label className="flex flex-col gap-1 min-w-0">
                    <span className="text-muted">{t('assistant.ask.older.from')}</span>
                    <input type="date" value={older.from} onChange={(e) => { setOlderErr(null); setOlder({ ...older, from: e.target.value }); }} className="rounded-md border border-border bg-background px-2 py-1 text-foreground" data-testid="assistant-ask-older-from" />
                  </label>
                  <label className="flex flex-col gap-1 min-w-0">
                    <span className="text-muted">{t('assistant.ask.older.to')}</span>
                    <input type="date" value={older.to} onChange={(e) => { setOlderErr(null); setOlder({ ...older, to: e.target.value }); }} className="rounded-md border border-border bg-background px-2 py-1 text-foreground" data-testid="assistant-ask-older-to" />
                  </label>
                  <button type="button" onClick={runOlder} disabled={loading} className="shrink-0 rounded-md bg-primary px-3 py-1.5 font-medium text-primary-foreground hover:bg-primary-hover cursor-pointer" data-testid="assistant-ask-older-run">
                    {t('assistant.ask.older.run')}
                  </button>
                  <button type="button" onClick={() => setOlder(null)} className="shrink-0 rounded-md border border-border px-3 py-1.5 text-muted hover:bg-surface-2 cursor-pointer">
                    {t('assistant.ask.older.cancel')}
                  </button>
                </div>
                {olderErr && <p role="alert" className="text-danger">{olderErr}</p>}
              </div>
            )}
            {res.report && onOpenReport && (
              <div className="mt-2 flex flex-wrap items-center gap-2 border-t border-border pt-2 text-xs" data-testid="assistant-ask-report">
                <FileText className="w-4 h-4 text-muted shrink-0" />
                <span className="min-w-0 flex-1">
                  <span className="text-muted">{t('assistant.ask.report.label')}</span> <span className="font-medium text-foreground">{(locale === 'en' && res.report.name_en) || res.report.name}</span>
                  <span className="block text-xs text-muted">{t('assistant.ask.report.hint', { from: fmtDateTime(res.report.from), to: fmtDateTime(res.report.to) })}</span>
                </span>
                <button type="button" onClick={() => onOpenReport(res.report!, (res.query || text).trim())} className="inline-flex items-center gap-1 rounded-md bg-primary px-3 py-1.5 font-medium text-primary-foreground hover:bg-primary-hover">
                  {t('assistant.ask.report.open')} <ExternalLink className="w-3.5 h-3.5" />
                </button>
              </div>
            )}
          </div>
          {res.rule_based && (
            <p role="status" className="flex items-start gap-2 text-sm text-warning" data-testid="ask-rulebased">
              <StatusBadge tone="warn" label={t('aiBuilder.ruleBadge')} />
              <span><b>{t(res.rule_requested ? 'aiBuilder.ruleRequested' : 'aiBuilder.ruleBased')}.</b> {t(res.rule_requested ? 'aiBuilder.ruleRequestedNote' : 'aiBuilder.ruleBasedNote')}</span>
            </p>
          )}
          <div className="border-t border-border pt-3 space-y-2" data-testid="assistant-ask-plan">
            <div className="text-xs font-medium text-muted">{t('assistant.ask.understood')}</div>
            <div className="flex flex-wrap gap-1.5">
              {allFilters.length === 0 && <span className="text-xs text-muted">—</span>}
              {allFilters.map((f) => {
                const off = res.ignored.includes(f.key);
                return (
                  <span key={f.key + f.value} className={`inline-flex items-center gap-1 rounded-md border px-2.5 py-1 text-xs ${off ? 'border-border text-muted line-through' : 'border-border-strong bg-surface-2 text-foreground'}`}>
                    {!['offhours', 'sensitive', 'rows', 'accounts', 'dormant', 'sequence', 'loginfailed'].includes(f.key) && <span className="text-muted">{kindLabel(f.kind)}:</span>} {L(f.label)}
                    <button type="button" onClick={() => toggle(f.key)} className="ml-0.5 text-muted hover:text-foreground" aria-label={off ? t('assistant.ask.restore') : t('assistant.ask.remove')} title={off ? t('assistant.ask.restore') : t('assistant.ask.remove')}>
                      {off ? <RotateCcw className="w-3 h-3" /> : <X className="w-3 h-3" />}
                    </button>
                  </span>
                );
              })}
            </div>
            {res.plan.unknown.map((u, i) => (
              <div key={i} className="text-xs text-warning">
                {u.kind === 'time'
                  ? t('assistant.ask.unknownTime', { text: u.text, range: u.suggestions[0] || '' })
                  : t(u.kind === 'database' ? 'assistant.ask.unknownDatabase' : 'assistant.ask.unknownUser', { name: u.text })}
                {u.kind !== 'time' && (u.suggestions.length > 0 ? (
                  <span className="ml-1">
                    {t('assistant.ask.closest')}{' '}
                    {u.suggestions.map((s) => (
                      <button key={s} type="button" onClick={() => applySuggestion(u, s)} className="mx-0.5 rounded-md border border-warning px-1.5 py-0.5 font-mono underline-offset-2 hover:underline">{s}</button>
                    ))}
                  </span>
                ) : <span className="ml-1">{t('assistant.ask.noClosest')}</span>)}
              </div>
            ))}
            {res.llm_plan && (
              <details className="text-xs text-muted">
                <summary className="cursor-pointer">{t(res.rule_based ? 'assistant.ask.planRule' : 'assistant.ask.plan')}</summary>
                <pre className="mt-1 overflow-x-auto rounded bg-background p-2 font-mono text-xs">{JSON.stringify(res.llm_plan, null, 1)}</pre>
              </details>
            )}
          </div>

          <div className="flex flex-wrap items-center gap-3 text-xs">
            {res.plan_check?.path !== 'rejected' && <span className="text-sm font-medium text-foreground">{t('assistant.ask.total', { n: fmtNum(res.total) })}</span>}
            <span className="text-muted">{t(res.rule_based ? 'assistant.ask.tookRule' : 'assistant.ask.took', { llm: fmtMs(res.llm_ms), ms: fmtMs(Math.max(0, res.took_ms - res.llm_ms)), tz: res.time_zone })}</span>
            {res.llm && (
              <span className={`rounded-md px-2 py-0.5 text-xs ${res.llm.source === 'external' ? 'bg-surface-2 text-primary' : 'bg-surface-2 text-muted'}`} data-testid="ask-planned-by">
                {res.llm.source === 'external' ? t('assistant.ask.plannedBy', { model: `${res.llm.provider || ''} · ${res.llm.model || ''}` }) : t('assistant.ask.plannedLocal')}
              </span>
            )}
            {res.llm?.fallback && <ProviderFallbackNotice fallback={res.llm.fallback} testId="ask-llm-fallback" />}
            {res.archive && <span className="rounded-md bg-surface-2 px-2 py-0.5 text-xs text-primary">{t('assistant.ask.archive')}</span>}
            {res.events.length > 0 && (
              <button type="button" onClick={exportCsv} className="ml-auto inline-flex items-center gap-1 text-muted hover:text-foreground">
                <Download className="w-3.5 h-3.5" /> CSV ({fmtNum(res.events.length)})
              </button>
            )}
          </div>

          {res.group_by && res.by_group && res.by_group.length > 0 && (
            <div className="border-t border-border pt-3 space-y-1.5" data-testid="assistant-ask-top">
              <div className="text-xs font-medium text-muted">{t(`assistant.ask.byGroup.${res.group_by}`)}</div>
              {res.by_group.map((b) => (
                <div key={b.key} className="space-y-0.5">
                  <div className="flex justify-between gap-2 text-xs"><span className="truncate font-mono">{b.key}</span><span className="tabular-nums text-muted">{fmtNum(b.count)}</span></div>
                  <div className="h-1.5 rounded bg-surface-2"><div className="h-1.5 rounded bg-primary" style={{ width: `${Math.max(2, (b.count / res.by_group![0].count) * 100)}%` }} /></div>
                </div>
              ))}
            </div>
          )}

          {res.total > 0 && (
            <div className="grid grid-cols-1 gap-3 lg:grid-cols-3">
              <div className="border-t border-border pt-3 space-y-1.5">
                <div className="text-xs font-medium text-muted">{t('assistant.ask.byVerb')}</div>
                {res.by_verb.map((b) => (
                  <div key={b.key} className="flex justify-between gap-2 text-xs"><span className="truncate font-mono">{b.key || '—'}</span><span className="tabular-nums text-muted">{fmtNum(b.count)}</span></div>
                ))}
              </div>
              <div className="border-t border-border pt-3 space-y-1.5">
                <div className="text-xs font-medium text-muted">{t('assistant.ask.byUser')}</div>
                {res.by_user.map((b) => (
                  <div key={b.key} className="flex justify-between gap-2 text-xs"><span className="truncate font-mono">{b.key || '—'}</span><span className="tabular-nums text-muted">{fmtNum(b.count)}</span></div>
                ))}
              </div>
              {res.by_period.length > 0 && <div className="border-t border-border pt-3">
                <div className="mb-2 text-xs font-medium text-muted">{res.period === 'month' ? t('assistant.ask.byMonth') : t('assistant.ask.byDay')}</div>
                <div className="flex h-24 items-end gap-px" role="img" aria-label={t('assistant.ask.byDay')}>
                  {res.by_period.map((b) => (
                    <div key={b.key} className="flex-1 min-w-[2px] rounded-t bg-primary" style={{ height: `${Math.max(3, (b.count / maxPeriod) * 100)}%` }} title={`${b.key}: ${fmtNum(b.count)}`} />
                  ))}
                </div>
                <div className="mt-1 flex justify-between text-xs text-muted"><span>{res.by_period[0].key}</span><span>{res.by_period[res.by_period.length - 1].key}</span></div>
              </div>}
            </div>
          )}

          {res.events.length > 0 && (
            <div className="overflow-x-auto border-t border-border" data-testid="assistant-ask-events">
              <table className="w-full text-xs">
                <thead className="bg-surface text-left text-xs text-muted">
                  <tr>
                    <th className="px-3 py-2 font-medium">{t('assistant.ask.col.time')}</th>
                    <th className="px-3 py-2 font-medium">{t('assistant.ask.col.user')}</th>
                    <th className="px-3 py-2 font-medium">{t('assistant.ask.col.asset')}</th>
                    <th className="px-3 py-2 font-medium">{t('assistant.ask.col.client')}</th>
                    <th className="px-3 py-2 font-medium">{t('assistant.ask.col.verb')}</th>
                    <th className="px-3 py-2 font-medium">SQL</th>
                  </tr>
                </thead>
                <tbody>
                  {res.events.map((e, i) => (
                    <tr key={i} className="border-t border-border align-top hover:bg-surface-hover cursor-pointer" onClick={() => setOpen(open === i ? null : i)}>
                      <td className="px-3 py-1.5 whitespace-nowrap tabular-nums">{fmtDateTime(e.time)}</td>
                      <td className="px-3 py-1.5 whitespace-nowrap font-mono">{e.user}</td>
                      <td className="px-3 py-1.5 whitespace-nowrap">{e.asset}{e.engine && e.engine !== 'UNKNOWN' ? <span className="text-muted"> · {e.engine}</span> : null}{e.database ? <span className="text-muted"> · {e.database}</span> : null}</td>
                      <td className="px-3 py-1.5 whitespace-nowrap">{e.client_ip}</td>
                      <td className="px-3 py-1.5 whitespace-nowrap font-mono">{e.verb || e.request_type}</td>
                      <td className="px-3 py-1.5 font-mono">
                        <span className={open === i ? 'whitespace-pre-wrap break-all' : 'line-clamp-1 break-all'}>{e.sql}</span>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
              {res.total > res.events.length && <p className="border-t border-border px-3 py-2 text-xs text-muted">{t('assistant.ask.more', { shown: fmtNum(res.events.length), total: fmtNum(res.total) })}</p>}
            </div>
          )}
        </div>
      )}
    </div>
  );
}
