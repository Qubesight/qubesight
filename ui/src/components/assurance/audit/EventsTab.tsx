// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useMemo, useState } from 'react';
import { useSearchParams } from 'next/navigation';
import { Download } from 'lucide-react';
import { useCapabilities } from '@/lib/capabilities';
import { useI18n } from '@/i18n';
import { valueLabel } from '@/lib/values';
import { auditActionLabel, auditCategoryLabel, auditTargetLabel, auditTargetText } from '@/lib/auditActions';
import { SkeletonCards, SkeletonTable } from '@/components/ui/Skeleton';
import DataTable from '@/components/ui/DataTable';
import InfoHint from '@/components/ui/InfoHint';
import { Kpi, KpiRow } from '@/components/ui/Kpi';
import MetaList from '@/components/ui/MetaList';
import RowActions from '@/components/ui/RowActions';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import StatusBadge, { statusTone, type BadgeTone } from '@/components/ui/StatusBadge';
import Toolbar from '@/components/ui/Toolbar';
import { useSubTab } from '@/components/shell/SubTabs';
import { Btn, CodeBlock, ErrorBox, Hash, Modal, Select, TextInput, fmtNum, fmtTimeSec, qs, useApi, useDebounced } from '../shared';
import { Disclosure } from '../Disclosure';
import { FIT_COL, FitPanel, Pager } from '../fit';
import { authSourceLabel } from '@/components/assurance/identity/labels';

interface AuditEvent {
  seq: number;
  event_id: string;
  occurred_at: string;
  category: string;
  action: string;
  outcome: string;
  severity: string;
  actor: string;
  actor_role: string;
  auth_method: string;
  source_ip: string;
  user_agent: string;
  target_type: string;
  target_id: string;
  http_method: string;
  http_path: string;
  http_status: number;
  request_id: string;
  details: Record<string, unknown>;
  prev_hash: string;
  row_hash: string;
  signature: string;
  key_id: string;
}

interface Summary {
  summary: { total: number; last_24h: number; first_at: string | null; last_at: string | null; by_category: Record<string, number>; failed_logins_24h: number; denied_24h: number; top_actors: { name: string; count: number }[]; head_hash: string; head_seq: number };
  write_failures: number;
  /** Time of the last failed write; null when there was none (a Go zero time "0001-01-01T00:00:00Z" also means none). */
  last_write_failure: string | null;
}

const CATEGORIES = ['auth', 'account', 'config', 'data', 'export', 'alert', 'notify', 'backup', 'integrity', 'access', 'system', 'license', 'sensitive'];
// One page fits the fit layout without scrolling the table; older records are reached with the pager or the date filter.
const PAGE = 20;
// Records (summary, filters, table) and integrity (chain verification, external copy, public key); kept in ?sub= for deep links.
const SUBS = ['records', 'integrity'];

// Outcome tone: success ok, denied warn, failure/error danger, a started (not yet finished) operation running, anything else by the shared table.
const outcomeTone = (o: string): BadgeTone => (o === 'success' ? 'ok' : o === 'denied' ? 'warn' : o === 'failure' || o === 'error' ? 'danger' : o === 'started' ? 'running' : statusTone(o));
const severityTone = (s: string): BadgeTone => (s === 'critical' ? 'danger' : s === 'warning' ? 'warn' : s === 'notice' ? 'info' : 'neutral');

const isoOrEmpty = (v: string) => {
  if (!v) return '';
  const d = new Date(v);
  return Number.isNaN(d.getTime()) ? '' : d.toISOString();
};

// Links from the compliance report carry UTC instants (2026-11-01T00:00:00Z): converted to the browser's local datetime-local value
// (the same instant, so the filter does not change).
const localInput = (v: string | null) => {
  if (!v) return '';
  if (!/(Z|[+-]\d\d:\d\d)$/.test(v)) return v;
  const d = new Date(v);
  if (Number.isNaN(d.getTime())) return '';
  const p2 = (n: number) => String(n).padStart(2, '0');
  return `${d.getFullYear()}-${p2(d.getMonth() + 1)}-${p2(d.getDate())}T${p2(d.getHours())}:${p2(d.getMinutes())}:${p2(d.getSeconds())}`;
};

/**
 * Audit events. `showSummary`/`canExport`/`integrity` are given to admins and auditors only; an access manager sees the records list alone.
 * `integrity` is the chain verification view shown under the "Chain verification" segment.
 */
export default function EventsTab({ showSummary, canExport, integrity }: { showSummary: boolean; canExport: boolean; integrity?: React.ReactNode }) {
  // Exporting the audit log is Enterprise (audit_export); viewing is Community.
  const exportOn = useCapabilities().hasCapability('audit_export');
  const { t } = useI18n();
  const catLabel = auditCategoryLabel;
  // Role codes are translated; a role without a dictionary entry is shown as sent.
  const roleLabel = (r: string) => {
    for (const k of [`assurance.audit.actorRole.${r}`, `assurance.role.${r}`]) {
      const s = t(k);
      if (s !== k) return s;
    }
    return r;
  };
  // Compliance report links carry filters (?category=access,export&from=...&to=...): the evidence opens with the records the report counted.
  const sp = useSearchParams();
  const [q, setQ] = useState('');
  const [category, setCategory] = useState(() => sp.get('category') || '');
  const [outcome, setOutcome] = useState('');
  const [severity, setSeverity] = useState('');
  const [actor, setActor] = useState('');
  const [from, setFrom] = useState(() => localInput(sp.get('from')));
  const [to, setTo] = useState(() => localInput(sp.get('to')));
  const [page, setPage] = useState(0);
  const dq = useDebounced(q);
  const dactor = useDebounced(actor);
  const filter = useMemo(() => ({ q: dq, category, outcome, severity, actor: dactor, from: isoOrEmpty(from), to: isoOrEmpty(to) }), [dq, category, outcome, severity, dactor, from, to]);
  const { data, loading, error, reload } = useApi<{ total: number; events: AuditEvent[] }>(`/api/v1/assurance/audit/events${qs({ ...filter, limit: PAGE, offset: page * PAGE })}`, 20000);
  const sum = useApi<Summary>(showSummary ? '/api/v1/assurance/audit/summary' : null, 30000);
  const [sel, setSel] = useState<AuditEvent | null>(null);
  const [sub, setSub] = useSubTab(integrity ? SUBS : SUBS.slice(0, 1));
  const total = data?.total || 0;
  const reset = <T,>(set: (v: T) => void) => (v: T) => {
    set(v);
    setPage(0);
  };
  // Category filter: when the summary is readable each option also shows its record count.
  const byCat = sum.data?.summary.by_category || {};
  const categoryOptions = [
    { value: '', label: t('assurance.audit.allCategories') },
    ...Array.from(new Set([...CATEGORIES, ...Object.keys(byCat)])).map((c) => ({ value: c, label: byCat[c] ? `${catLabel(c)} (${fmtNum(byCat[c])})` : catLabel(c) })),
    // A multi-category link ("access,export") shows as one option.
    ...(category.includes(',') ? [{ value: category, label: category.split(',').map(catLabel).join(' + ') }] : []),
  ];
  const s = sum.data;
  const lastFail = s?.last_write_failure && !s.last_write_failure.startsWith('0001-01-01') ? s.last_write_failure : null;
  const failedLoginsOn = category === 'auth' && outcome === 'failure';
  const deniedOn = outcome === 'denied' && !category;

  const exportItems = [
    { id: 'csv', label: t('assurance.audit.exportCsv'), icon: Download, href: `/api/v1/assurance/audit/export${qs({ ...filter, format: 'csv' })}`, download: true, testId: 'audit-export-csv' },
    { id: 'json', label: t('assurance.audit.exportJson'), icon: Download, href: `/api/v1/assurance/audit/export${qs({ ...filter, format: 'json' })}`, download: true, testId: 'audit-export-json' },
  ];

  return (
    <div className={FIT_COL}>
      {integrity && (
        <SegmentedFilter
          className="self-start"
          label={t('assurance.audit.show')}
          value={sub}
          onChange={setSub}
          testId="audit-events-subtabs"
          options={[
            { id: 'records', label: t('assurance.audit.subRecords'), testId: 'subtab-records' },
            { id: 'integrity', label: t('assurance.audit.chainTitle'), testId: 'subtab-integrity' },
          ]}
        />
      )}
      {sub === 'integrity' && integrity}
      {sub === 'records' && (
        <>
          {showSummary && !s && sum.loading && <SkeletonCards count={5} className="md:grid-cols-5 xl:grid-cols-5" />}
          {showSummary && s && (
            <KpiRow className="shrink-0 grid-cols-2 md:grid-cols-5" testId="audit-kpis">
              <Kpi compact label={t('assurance.audit.total')} value={fmtNum(s.summary.total)} sub={t('assurance.audit.headSeq', { n: s.summary.head_seq })} />
              <Kpi compact label={t('assurance.audit.last24')} value={fmtNum(s.summary.last_24h)} />
              <Kpi
                compact
                label={t('assurance.audit.failedLogins')}
                value={fmtNum(s.summary.failed_logins_24h)}
                tone={s.summary.failed_logins_24h > 0 ? 'warning' : 'default'}
                active={failedLoginsOn}
                onClick={() => {
                  const on = !failedLoginsOn;
                  setCategory(on ? 'auth' : '');
                  setOutcome(on ? 'failure' : '');
                  setPage(0);
                }}
                testId="audit-kpi-failed-logins"
              />
              <Kpi
                compact
                label={t('assurance.audit.denied')}
                value={fmtNum(s.summary.denied_24h)}
                tone={s.summary.denied_24h > 0 ? 'warning' : 'default'}
                active={deniedOn}
                onClick={() => {
                  const on = !deniedOn;
                  setCategory('');
                  setOutcome(on ? 'denied' : '');
                  setPage(0);
                }}
                testId="audit-kpi-denied"
              />
              <Kpi
                compact
                label={t('assurance.audit.writeFailures')}
                value={fmtNum(s.write_failures)}
                tone={s.write_failures > 0 ? 'danger' : 'default'}
                sub={lastFail ? t('assurance.audit.lastWriteFailure', { t: fmtTimeSec(lastFail) }) : t('assurance.audit.writeFailureNone')}
                onClick={integrity ? () => setSub('integrity') : undefined}
                testId="audit-kpi-write-failures"
              />
            </KpiRow>
          )}
          <FitPanel
            title={t('assurance.audit.eventsTitle')}
            info={t('assurance.audit.intro')}
            testId="audit-events-table"
            footer={data && !error ? <Pager page={page} size={PAGE} total={total} onPage={setPage} testId="audit-events-pager" /> : undefined}
            actions={
              // The time window sits in the card header, so the filter row keeps a full-width search at 1280.
              <span className="flex items-center gap-2">
                <span className="w-[188px]"><TextInput type="datetime-local" step={1} value={from} onChange={(e) => reset(setFrom)(e.target.value)} aria-label={t('assurance.common.from')} title={t('assurance.common.from')} /></span>
                <span className="text-muted" aria-hidden="true">–</span>
                <span className="w-[188px]"><TextInput type="datetime-local" step={1} value={to} onChange={(e) => reset(setTo)(e.target.value)} aria-label={t('assurance.common.to')} title={t('assurance.common.to')} /></span>
                {canExport && exportOn ? <RowActions buttonLabel={t('assurance.audit.export')} items={exportItems} testId="audit-export" /> : null}
              </span>
            }
            toolbar={
              <Toolbar
                search={{ value: q, onChange: reset(setQ), placeholder: t('assurance.audit.searchPh'), label: t('assurance.common.search'), widthClass: 'w-64' }}
                filters={
                  <>
                    <div className="w-44 shrink-0"><Select value={category} onChange={reset(setCategory)} options={categoryOptions} /></div>
                    <div className="w-36 shrink-0"><Select value={outcome} onChange={reset(setOutcome)} options={[{ value: '', label: t('assurance.audit.allOutcomes') }, ...['success', 'failure', 'denied'].map((c) => ({ value: c, label: valueLabel('outcome', c) }))]} /></div>
                    <div className="w-44 shrink-0"><Select value={severity} onChange={reset(setSeverity)} options={[{ value: '', label: t('assurance.audit.allSeverities') }, ...['info', 'notice', 'warning', 'critical'].map((c) => ({ value: c, label: valueLabel('severity', c) }))]} /></div>
                    <div className="w-28 shrink-0"><TextInput value={actor} onChange={(e) => reset(setActor)(e.target.value)} placeholder={t('assurance.audit.colActor')} aria-label={t('assurance.audit.colActor')} /></div>
                  </>
                }
              />
            }
          >
            {loading && !data ? (
              <SkeletonTable rows={8} cols={7} />
            ) : error ? (
              <ErrorBox error={error} onRetry={reload} />
            ) : (
              <DataTable<AuditEvent>
                rows={data?.events ?? []}
                dense
                stickyHeader
                emptyTitle={t('assurance.common.noData')}
                rowKey={(e) => e.seq}
                onRowClick={setSel}
                rowLabel={(e) => `#${e.seq} ${auditActionLabel(e.action, e.category, e.details)}`}
                groupBy={{ key: (e) => `${e.actor}|${e.action}|${e.outcome}|${e.source_ip}` }}
                columns={[
                  { key: 'seq', header: t('assurance.audit.colSeq'), render: (e) => <span className="font-mono text-muted">{e.seq}</span> },
                  { key: 'occurred_at', header: t('assurance.audit.colTime'), render: (e) => <span className="whitespace-nowrap">{fmtTimeSec(e.occurred_at)}</span> },
                  { key: 'category', header: t('assurance.audit.colCategory'), render: (e) => <StatusBadge tone="neutral" dot={false} label={catLabel(e.category)} /> },
                  { key: 'action', header: t('assurance.audit.colAction'), render: (e) => <span title={e.action}>{auditActionLabel(e.action, e.category, e.details)}</span> },
                  { key: 'outcome', header: t('assurance.audit.colOutcome'), render: (e) => <StatusBadge tone={outcomeTone(e.outcome)} label={valueLabel('outcome', e.outcome)} /> },
                  {
                    key: 'actor',
                    header: t('assurance.audit.colActor'),
                    render: (e) => (
                      <span className="block leading-tight">
                        <span className="font-medium">{e.actor || '—'}</span>
                        {e.actor_role && <span className="block text-xs text-muted">{roleLabel(e.actor_role)}</span>}
                      </span>
                    ),
                  },
                  { key: 'source_ip', header: t('assurance.audit.colIp'), render: (e) => <span className="font-mono text-muted">{e.source_ip}</span> },
                  { key: 'target', header: t('assurance.audit.colTarget'), render: (e) => <span className="text-muted" title={e.target_type || undefined}>{auditTargetText(e.target_type, e.target_id)}</span> },
                  { key: 'row_hash', header: t('assurance.audit.colHash'), render: (e) => <Hash value={e.row_hash} n={10} /> },
                ]}
              />
            )}
          </FitPanel>
        </>
      )}
      <Modal
        open={!!sel}
        onClose={() => setSel(null)}
        wide
        title={
          sel ? (
            <span className="inline-flex flex-wrap items-center gap-2">
              <span className="font-mono">#{sel.seq}</span>
              <span>{auditActionLabel(sel.action, sel.category, sel.details)}</span>
              <StatusBadge tone="neutral" dot={false} label={catLabel(sel.category)} />
            </span>
          ) : (
            ''
          )
        }
        footer={<Btn onClick={() => setSel(null)}>{t('assurance.common.close')}</Btn>}
      >
        {sel && (
          <>
            <MetaList
              layout="grid"
              items={[
                { label: t('assurance.audit.colTime'), value: fmtTimeSec(sel.occurred_at) },
                { label: t('assurance.audit.colAction'), value: <span>{auditActionLabel(sel.action, sel.category, sel.details)} <span className="font-mono text-xs text-muted">{sel.action}</span></span> },
                { label: t('assurance.audit.colOutcome'), value: <StatusBadge tone={outcomeTone(sel.outcome)} label={valueLabel('outcome', sel.outcome)} /> },
                { label: t('assurance.alerts.colSeverity'), value: <StatusBadge tone={severityTone(sel.severity)} label={valueLabel('severity', sel.severity)} /> },
                { label: t('assurance.audit.colActor'), value: sel.actor, hidden: !sel.actor },
                { label: t('assurance.audit.colRole'), value: sel.actor_role ? roleLabel(sel.actor_role) : '', hidden: !sel.actor_role },
                { label: t('assurance.audit.authMethod'), value: <span title={sel.auth_method}>{authSourceLabel(sel.auth_method)}</span>, hidden: !sel.auth_method },
                { label: t('assurance.audit.colIp'), value: <span className="font-mono">{sel.source_ip}</span>, hidden: !sel.source_ip },
                { label: t('assurance.audit.colTarget'), value: <span>{auditTargetLabel(sel.target_type)} <span className="font-mono text-xs">{sel.target_id}</span>{sel.target_type && <span className="font-mono text-xs text-muted"> ({sel.target_type})</span>}</span>, hidden: !sel.target_type && !sel.target_id },
                { label: t('assurance.audit.request'), value: <span className="font-mono">{sel.http_method} {sel.http_path} → {sel.http_status}</span>, hidden: !sel.http_method && !sel.http_path },
                { label: t('assurance.audit.requestId'), value: <span className="font-mono">{sel.request_id}</span>, hidden: !sel.request_id },
                { label: t('assurance.audit.userAgent'), value: <span className="text-muted">{sel.user_agent}</span>, hidden: !sel.user_agent },
              ]}
            />
            <div>
              <h4 className="mb-1 text-xs font-medium text-foreground">{t('assurance.audit.details')}</h4>
              <CodeBlock>{JSON.stringify(sel.details ?? {}, null, 2)}</CodeBlock>
            </div>
            <Disclosure summary={<span className="inline-flex items-center gap-1">{t('assurance.audit.chainProof')}<InfoHint text={t('assurance.audit.chainHint')} /></span>} testId="audit-event-chain-proof">
              <MetaList
                layout="grid"
                className="text-foreground"
                items={[
                  { label: t('assurance.audit.prevHash'), value: <span className="font-mono text-xs break-all">{sel.prev_hash}</span> },
                  { label: t('assurance.audit.rowHash'), value: <span className="font-mono text-xs break-all">{sel.row_hash}</span> },
                  { label: t('assurance.audit.signature'), value: <span className="font-mono text-xs break-all">{sel.signature}</span> },
                  { label: t('assurance.audit.keyId'), value: <span className="font-mono text-xs">{sel.key_id}</span> },
                ]}
              />
            </Disclosure>
          </>
        )}
      </Modal>
    </div>
  );
}
