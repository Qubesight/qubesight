// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useCallback, useEffect, useMemo, useState } from 'react';
import { Braces, Database, Terminal, Wand2, X } from 'lucide-react';
import { formatZonedDateTime } from '@/lib/timezone';
import { useI18n } from '@/i18n';
import ParseRuleWizard from './ParseRuleWizard';
import { useConfigAccess } from '@/components/shell/useConfigAccess';
import Button from '@/components/ui/Button';
import DataTable, { type Column } from '@/components/ui/DataTable';
import MetaList from '@/components/ui/MetaList';
import Notice from '@/components/ui/Notice';
import RowActions from '@/components/ui/RowActions';
import StatusBadge from '@/components/ui/StatusBadge';
import { SkeletonTable } from '@/components/ui/Skeleton';

interface PipelineTrace {
  log_id: string;
  event_time: string;
  log_source: string;
  raw_payload: string;
  query_category: string;
  affected_tables: string[];
  affected_columns: string[];
  sql_hash: string;
  sql_statement: string;
  server_type?: string;
  error?: string;
  severity?: string;
  risk_score?: number;
}

interface TraceGroup {
  trace: PipelineTrace;
  count: number;
}

const PAGE = 10;

/** Format of a raw line, in parse order: LEEF first marker -> built-in Guardium LEEF parser, "{" -> JSON template, neither -> not recognised. */
function splitRaw(raw: string): { fmt: 'leef' | 'json' | 'other'; header: string; body: string } {
  const li = raw.indexOf('LEEF:');
  const braceIdx = raw.indexOf('{');
  const fmt = li >= 0 && (braceIdx < 0 || li < braceIdx) ? 'leef' : braceIdx >= 0 ? 'json' : 'other';
  const cut = fmt === 'leef' ? li : fmt === 'json' ? braceIdx : 0;
  return { fmt, header: raw.substring(0, cut).trim(), body: fmt === 'other' ? '' : raw.substring(cut) };
}

export default function TraceView() {
  const { t } = useI18n();
  // Creating a parse rule from a line (wizard) is for administrators only (the server answers 403 to analysts and DBAs).
  const { canConfigure } = useConfigAccess();
  // Guardium login-failure exceptions without a category (error "LOGIN_FAILED: ...") are labelled as a failed login, not "unknown".
  const categoryLabel = (tr: PipelineTrace) => tr.query_category || (tr.error?.startsWith('LOGIN_FAILED') ? t('pipeX.loginFailed') : t('pipeX.unknown'));
  const [traces, setTraces] = useState<PipelineTrace[]>([]);
  const [loading, setLoading] = useState(true);
  const [openId, setOpenId] = useState<string | null>(null);
  const [wizardLine, setWizardLine] = useState<PipelineTrace | null>(null);
  const [fetchError, setFetchError] = useState<string | null>(null);

  const fetchData = useCallback(async () => {
    try {
      const res = await fetch('/api/v1/pipeline/trace', { signal: AbortSignal.timeout(10000) });
      if (!res.ok) throw new Error(`HTTP ${res.status}`);
      const data: PipelineTrace[] | null = await res.json();
      setTraces(data || []);
      setFetchError(null);
    } catch (err: unknown) {
      setFetchError(err instanceof Error && err.message ? err.message : t('pipeX.fetchError'));
    } finally {
      setLoading(false);
    }
  }, [t]);

  useEffect(() => {
    let disposed = false;
    let pending = false;
    const load = async () => {
      if (disposed || document.hidden || pending) return;
      pending = true;
      try {
        await fetchData();
      } finally {
        pending = false;
      }
    };
    void load();
    const interval = setInterval(() => void load(), 5000);
    const onVisibility = () => {
      if (!document.hidden) void load();
    };
    document.addEventListener('visibilitychange', onVisibility);
    return () => {
      disposed = true;
      clearInterval(interval);
      document.removeEventListener('visibilitychange', onVisibility);
    };
  }, [fetchData]);

  // Identical raw lines collapse into one row (count + latest); newest first.
  const grouped = useMemo(() => {
    const byPayload = new Map<string, TraceGroup>();
    for (const tr of traces) {
      const g = byPayload.get(tr.raw_payload);
      if (!g) byPayload.set(tr.raw_payload, { trace: tr, count: 1 });
      else {
        g.count += 1;
        if (new Date(tr.event_time) > new Date(g.trace.event_time)) g.trace = tr;
      }
    }
    return [...byPayload.values()].sort((a, b) => new Date(b.trace.event_time).getTime() - new Date(a.trace.event_time).getTime());
  }, [traces]);
  const open = grouped.find((g) => g.trace.log_id === openId)?.trace ?? null;

  const cols: Column<TraceGroup>[] = [
    { key: 'time', header: t('pipelineTrace.latestTs'), className: 'whitespace-nowrap tabular-nums', render: ({ trace }) => formatZonedDateTime(trace.event_time) },
    { key: 'source', header: t('pipelineTrace.source'), className: 'max-w-[240px] truncate', render: ({ trace }) => <span title={trace.log_source}>{trace.log_source}</span> },
    {
      key: 'category',
      header: t('pipelineTrace.queryCategory'),
      render: ({ trace }) => (
        <span className="inline-flex items-center gap-2">
          <span className="truncate">{categoryLabel(trace)}</span>
          {trace.severity === 'CRITICAL' && <StatusBadge tone="danger" label={t('pipeX.risk', { n: trace.risk_score ?? '' })} />}
        </span>
      ),
    },
    { key: 'count', header: t('pipeX.colCount'), className: 'text-right tabular-nums', headerClassName: 'text-right', render: ({ count }) => (count > 1 ? t('pipeX.repeated', { n: count }) : '1') },
  ];

  const detail = open ? splitRaw(open.raw_payload || '') : null;
  return (
    <div className="flex flex-col gap-3 px-6 py-3">
      {fetchError && <Notice tone="warn" role="status">{fetchError}</Notice>}
      <div className="rounded-lg border border-border bg-surface" data-testid="trace-list">
        {/* First load: a skeleton in the shape of the list (later 5 s refreshes keep the old list on screen). */}
        {loading && traces.length === 0 ? (
          <div className="p-4"><SkeletonTable rows={8} cols={4} /></div>
        ) : (
          <DataTable
            dense
            columns={cols}
            rows={grouped}
            rowKey={({ trace }) => trace.log_id}
            pageSize={PAGE}
            groupBy={{ key: ({ trace }) => `${trace.log_source}|${categoryLabel(trace)}|${trace.severity ?? ''}` }}
            onRowClick={({ trace }) => setOpenId(openId === trace.log_id ? null : trace.log_id)}
            rowCurrent={({ trace }) => trace.log_id === openId}
            rowLabel={({ trace }) => `${t('pipeX.trace')}: ${formatZonedDateTime(trace.event_time)} ${trace.log_source}`}
            rowTestId="trace-row"
            emptyTitle={t('pipeX.empty')}
            rowActions={
              canConfigure
                ? ({ trace }) => (
                    <RowActions
                      menuLabel={t('pipeX.actions')}
                      items={[{ id: 'parse-rule', label: t('pipeX.createParseRuleShort'), title: t('pipeX.createParseRule'), icon: Wand2, onSelect: () => setWizardLine(trace), testId: 'trace-create-parse-rule' }]}
                    />
                  )
                : undefined
            }
          />
        )}
      </div>

      {open && detail && (
        <section className="rounded-lg border border-border bg-surface" data-testid="trace-detail" aria-label={t('pipeX.trace')}>
          <div className="flex items-center justify-between gap-3 border-b border-border px-4 py-2.5">
            <h3 className="text-sm font-medium text-foreground">{t('pipeX.detailTitle', { at: formatZonedDateTime(open.event_time) })}</h3>
            <Button variant="ghost" size="icon-sm" onClick={() => setOpenId(null)} aria-label={t('pipeX.collapse')} title={t('pipeX.collapse')}>
              <X className="h-4 w-4" aria-hidden="true" />
            </Button>
          </div>
          <div className="grid grid-cols-1 divide-y divide-border md:grid-cols-3 md:divide-x md:divide-y-0">
            <div className="min-w-0 space-y-2 p-4">
              <h4 className="flex items-center gap-2 text-sm font-medium"><Terminal className="h-4 w-4 text-muted" aria-hidden="true" />{t('pipeX.step1')}</h4>
              <MetaList
                layout="grid"
                items={[
                  { label: t('pipelineTrace.rawLog'), value: <code className="block max-h-32 overflow-auto break-all font-mono text-xs">{open.raw_payload}</code> },
                  { label: t('pipeWiz.trace.format'), value: <span data-testid="trace-format" data-format={detail.fmt}>{t(`pipeWiz.trace.fmt.${detail.fmt}`)}</span> },
                  { label: t('pipelineTrace.syslogHeader'), value: detail.header ? <code className="break-all font-mono text-xs">{detail.header}</code> : null, hidden: !detail.header },
                  { label: t('pipelineTrace.vectorExtract'), value: <code className="block max-h-32 overflow-auto break-all font-mono text-xs">{detail.body || t('pipeWiz.trace.noBody')}</code> },
                ]}
              />
            </div>
            <div className="min-w-0 space-y-2 p-4">
              <h4 className="flex items-center gap-2 text-sm font-medium"><Braces className="h-4 w-4 text-muted" aria-hidden="true" />{t('pipeX.step2')}</h4>
              {open.error && open.error.includes('AST PARSE ERROR') && (
                <Notice tone="danger" role="alert">
                  <span className="font-medium">{t('pipelineTrace.parsingError')}: </span>
                  <span className="break-words">{open.error}</span>
                </Notice>
              )}
              <MetaList
                layout="grid"
                items={[
                  { label: t('pipelineTrace.dbType'), value: open.server_type || t('pipeX.unknown') },
                  { label: t('pipelineTrace.astCategory'), value: categoryLabel(open) },
                  { label: t('pipelineTrace.sqlHash'), value: <span className="font-mono text-xs">{open.sql_hash || t('pipeX.na')}</span> },
                  { label: t('pipelineTrace.affectedTables'), value: open.affected_tables?.length ? <Chips items={open.affected_tables} /> : t('pipeX.none') },
                  { label: t('pipelineTrace.affectedColumns'), value: open.affected_columns?.length ? <Chips items={open.affected_columns} /> : t('pipeX.none') },
                  { label: t('pipelineTrace.rawQuery'), value: <code className="break-all font-mono text-xs">{open.sql_statement || t('pipeX.na')}</code> },
                ]}
              />
            </div>
            <div className="min-w-0 space-y-2 p-4">
              <h4 className="flex items-center gap-2 text-sm font-medium"><Database className="h-4 w-4 text-muted" aria-hidden="true" />{t('pipeX.step3')}</h4>
              <MetaList
                layout="grid"
                items={[
                  { label: t('pipeX.state'), value: <StatusBadge tone="ok" label={t('pipelineTrace.committed')} /> },
                  { label: t('pipeX.logIdLabel'), value: <span className="break-all font-mono text-xs">{open.log_id}</span> },
                ]}
              />
            </div>
          </div>
        </section>
      )}

      {/* A line read wrongly: a parse rule from this line (wizard, this line as the sample). */}
      {wizardLine && canConfigure && (
        <ParseRuleWizard
          initialSamples={[wizardLine.raw_payload]}
          onClose={() => setWizardLine(null)}
          onSaved={() => {
            setWizardLine(null);
            void fetchData();
          }}
        />
      )}
    </div>
  );
}

function Chips({ items }: { items: string[] }) {
  return (
    <span className="flex flex-wrap gap-1">
      {items.map((x) => (
        <span key={x} className="rounded-sm bg-surface-2 px-1.5 py-0.5 font-mono text-xs">{x}</span>
      ))}
    </span>
  );
}
