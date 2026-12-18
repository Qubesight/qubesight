// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useEffect, useMemo, useRef, useState } from 'react';
import { useSearchParams } from 'next/navigation';
import { BellOff, X } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useToast } from '@/components/ui/Toast';
import { SkeletonCards, SkeletonTable } from '@/components/ui/Skeleton';
import { Kpi, KpiRow } from '@/components/ui/Kpi';
import StatusBadge from '@/components/ui/StatusBadge';
import Toolbar from '@/components/ui/Toolbar';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import DataTable, { type Column } from '@/components/ui/DataTable';
import MetaList, { type MetaItem } from '@/components/ui/MetaList';
import Switch from '@/components/ui/Switch';
import InfoHint from '@/components/ui/InfoHint';
import { valueLabel } from '@/lib/values';
import { fmtDay, fmtNum } from '@/lib/format';
import { Btn, CodeBlock, ErrorBox, Field, Modal, Select, Spinner, Textarea, apiCallRaw, apiGet, fmtRelative, fmtTime, qs, useApi, useDebounced, useLoc } from '../shared';
import { FIT_COL, FitPanel, Pager } from '../fit';
import { Disclosure } from '../Disclosure';
import AlertExplainBox from './AlertExplainBox';
import AgentNote from '@/components/agents/AgentNote';
import AlertAskedLine from '@/components/automation/AlertAskedLine';
import ServiceMarkButton from '@/components/automation/ServiceMarkButton';
import { alertHasDbAccount } from '@/components/automation/alertAccount';
import { agoDuration } from '@/lib/units';
import { alertCategoryLabel, notifyKindLabel } from './labels';
import { periodFirstDay, periodLastDay } from '../audit/compliance/types';
import ReportAlertExtras from './ReportAlertExtras';
import { ErrorText } from './OutboxTab';

type Translate = (k: string, p?: Record<string, string | number>) => string;

// Flat evidence fields (text, numbers, booleans, short lists) are shown as label/value pairs; nested structures only in the raw JSON.
// Times are shown as relative + local time, *_minutes fields as a duration, coded values through the evidence value dictionary.
const ISO_TS = /^\d{4}-\d{2}-\d{2}[ T]\d{2}:\d{2}(:\d{2}(\.\d+)?)?(Z|[+-]\d{2}:?\d{2})?$/;
function evidenceValue(key: string, val: unknown, locale: string, t: Translate): React.ReactNode | null {
  if (typeof val === 'string' && /^[a-z_]+$/.test(val)) {
    const vk = `assurance.alerts.evidenceVal.${key}.${val}`;
    const tv = t(vk);
    if (tv && tv !== vk) return tv;
  }
  // Human duration on screen; the exact minute count stays in the tooltip.
  if (typeof val === 'number' && /_minutes$/.test(key)) return <span title={t('assurance.alerts.evidenceMinutes', { n: val })}>{agoDuration(val * 60, locale === 'en' ? 'en' : 'tr')}</span>;
  if (typeof val === 'string' && ISO_TS.test(val.trim())) {
    const raw = val.trim();
    // Values without a zone are written in UTC by the server.
    const iso = /Z$|[+-]\d{2}:?\d{2}$/.test(raw) ? raw.replace(' ', 'T') : `${raw.replace(' ', 'T')}Z`;
    if (!Number.isNaN(Date.parse(iso))) return <TimeValue iso={iso} />;
  }
  if (typeof val === 'boolean') return t(val ? 'assurance.common.yes' : 'assurance.common.no');
  return null;
}
function evidenceItems(ev: Record<string, unknown> | null | undefined, locale: string, t: Translate): MetaItem[] {
  if (!ev || typeof ev !== 'object') return [];
  const out: MetaItem[] = [];
  for (const [key, val] of Object.entries(ev)) {
    let v = evidenceValue(key, val, locale, t);
    if (v === null && (typeof val === 'string' || typeof val === 'number')) v = String(val);
    else if (v === null && Array.isArray(val) && val.length > 0 && val.every((x) => typeof x === 'string' || typeof x === 'number')) v = val.join(', ');
    if (v === null || v === '') continue;
    // Readable name from the dictionary when there is one, else the raw key in sentence case.
    const lk = `assurance.alerts.evidenceKey.${key}`;
    const known = t(lk);
    const raw = key.replace(/_/g, ' ');
    const label = known && known !== lk ? known : raw.charAt(0).toUpperCase() + raw.slice(1);
    out.push({ label, value: <span className="break-all">{v}</span> });
  }
  return out;
}

/** Relative time with the exact local time next to it (no separator dot). */
function TimeValue({ iso }: { iso: string | null | undefined }) {
  if (!iso) return <>—</>;
  return (
    <span>
      {fmtRelative(iso)} <span className="text-muted">({fmtTime(iso)})</span>
    </span>
  );
}

interface Alert {
  id: number;
  rule_id: string;
  rule_name: string;
  /** English name of a built-in rule (empty for custom rules). */
  rule_name_en?: string;
  category: string;
  severity: string;
  title: string;
  /** English title/summary; the Turkish text is shown when empty. */
  title_en?: string;
  summary: string;
  summary_en?: string;
  evidence: Record<string, unknown>;
  event_count: number;
  status: string;
  first_seen: string;
  last_seen: string;
  ack_by: string;
  ack_at: string | null;
  ack_note: string;
  resolved_by: string;
  resolved_at: string | null;
  resolution: string;
  last_notified_at: string | null;
  notify_count: number;
  test: boolean;
}
interface Stats {
  open: number;
  acknowledged: number;
  resolved_24h: number;
  total_24h: number;
  open_by_severity: Record<string, number>;
  rules_total: number;
  rules_enabled: number;
  rules_failing: number;
}
interface Delivery {
  id: number;
  channel: string;
  /** System channels: language-independent code (`rule_mail`) and English name; absent for user channels. */
  channel_code?: string;
  channel_en?: string;
  kind: string;
  status: string;
  attempts: number;
  last_error: string;
  created_at: string;
  sent_at: string | null;
}

const SEVERITIES = ['critical', 'high', 'medium', 'low', 'info'];
const STATUS_RANK: Record<string, number> = { open: 0, acknowledged: 1, resolved: 2 };
const sevRank = (s: string) => (SEVERITIES.indexOf(s) < 0 ? SEVERITIES.length : SEVERITIES.indexOf(s));
/** STATE_TONES code of an alert status: "open" is namespaced so an open person ticket keeps its neutral tone. */
const alertState = (s: string) => (s === 'open' ? 'alert_open' : s);
/** Status filter values sent to the API; "all" sends no status. */
const ACTIVE = 'open,acknowledged';
const STATUS_FILTERS = [ACTIVE, 'open', 'acknowledged', 'resolved', 'all'];
const DELIV_PAGE = 10;
/** Alerts per page: the server pages the filtered set and returns its total (the count a compliance control links to). */
const PAGE = 50;

/** Text after "<prefix>: " when the prefix starts the rule name (e.g. the source of a "source silent" alert), else null. */
function targetOf(title: string, rule: string): string | null {
  const i = title.indexOf(': ');
  if (i <= 0) return null;
  return rule.toLocaleLowerCase().startsWith(title.slice(0, i).toLocaleLowerCase()) ? title.slice(i + 2) : null;
}

/** One row for a group of alerts of the same rule and status: worst severity, summed counts, newest last seen. */
function summarizeAlerts(rows: Alert[]): Alert {
  const worst = rows.reduce((w, r) => (sevRank(r.severity) < sevRank(w.severity) ? r : w), rows[0]);
  const newest = rows.reduce((n, r) => ((r.last_seen || '') > (n.last_seen || '') ? r : n), rows[0]);
  return {
    ...newest,
    severity: worst.severity,
    event_count: rows.reduce((n, r) => n + (r.event_count || 0), 0),
    notify_count: rows.reduce((n, r) => n + (r.notify_count || 0), 0),
    test: rows.every((r) => r.test),
  };
}

export default function AlertsTab({ canAct }: { canAct: boolean }) {
  const { t, locale } = useI18n();
  const loc = useLoc();
  const alertTitle = (x: Alert) => loc({ tr: x.title, en: x.title_en || '' });
  const alertRule = (x: Alert) => loc({ tr: x.rule_name, en: x.rule_name_en || '' });
  const toast = useToast();
  // A compliance-report link (?status=all&category=...&raised_from=...&raised_to=...) opens the same set of alerts the report counted.
  const sp = useSearchParams();
  const [status, setStatus] = useState(() => (sp.has('status') ? (sp.get('status') === 'all' ? 'all' : sp.get('status') || 'all') : ACTIVE));
  const [fromReport, setFromReport] = useState(() => ({ category: sp.get('category') || '', raisedFrom: sp.get('raised_from') || '', raisedTo: sp.get('raised_to') || '' }));
  // The "Resolved (24 h)" tile: resolved alerts whose resolved_at is in the last 24 hours, the same set the tile counts.
  const [resolved24, setResolved24] = useState(false);
  const pickStatus = (v: string) => {
    setStatus(v);
    setResolved24(false);
  };
  const [severity, setSeverity] = useState('');
  const [q, setQ] = useState('');
  const [test, setTest] = useState(false);
  const dq = useDebounced(q);
  // The page belongs to one filter set: any filter change starts again at the first page.
  const filterKey = JSON.stringify([status, severity, dq, test, fromReport, resolved24]);
  const [paging, setPaging] = useState({ key: filterKey, page: 0 });
  const page = paging.key === filterKey ? paging.page : 0;
  const setPage = (p: number) => setPaging({ key: filterKey, page: p });
  const { data, loading, error, reload } = useApi<{ alerts: Alert[]; total: number; stats: Stats }>(
    `/api/v1/assurance/alerts${qs({ status: status === 'all' ? '' : status, severity, q: dq, include_test: test ? '1' : '', category: fromReport.category, raised_from: fromReport.raisedFrom, raised_to: fromReport.raisedTo, resolved_hours: resolved24 ? 24 : '', limit: PAGE, offset: page * PAGE })}`,
    20000,
  );
  const total = data?.total ?? 0;
  const [sel, setSel] = useState<Alert | null>(null);
  const detail = useApi<{ alert: Alert; deliveries: Delivery[] }>(sel ? `/api/v1/assurance/alerts/${sel.id}` : null);
  const [note, setNote] = useState('');
  // Deliveries are paged by 10 (a long-running alert re-notifies many times).
  const [delivPage, setDelivPage] = useState(0);
  useEffect(() => setDelivPage(0), [sel?.id]);

  // A notification link (?alert=<id>) opens the alert detail directly.
  const deepRaw = sp.get('alert');
  const deepId = deepRaw && /^[0-9]{1,18}$/.test(deepRaw) ? deepRaw : null; // alert ids are numeric; nothing else goes into the API path
  const handled = useRef('');
  useEffect(() => {
    if (!deepId || handled.current === deepId) return;
    handled.current = deepId;
    void apiGet<{ alert: Alert }>(`/api/v1/assurance/alerts/${deepId}`).then((r) => {
      if (r.ok && r.data?.alert) {
        setSel(r.data.alert);
        setNote('');
      }
    });
  }, [deepId]);

  const act = async (kind: 'ack' | 'resolve') => {
    if (!sel) return;
    const r = await apiCallRaw('POST', `/api/v1/assurance/alerts/${sel.id}/${kind}`, { note });
    if (!r.ok) {
      toast(r.json?.detail || r.json?.error || `HTTP ${r.status}`, 'error');
      return;
    }
    toast(kind === 'ack' ? t('assurance.alerts.acked') : t('assurance.alerts.resolved'), 'success');
    setSel(null);
    setNote('');
    void reload();
  };
  const open = (x: Alert) => {
    setSel(x);
    setNote('');
  };

  // Attention first: open before acknowledged before resolved, then by severity, newest first. Alerts of one rule and status collapse.
  const rows = useMemo(
    () =>
      [...(data?.alerts ?? [])].sort(
        (a, b) => (STATUS_RANK[a.status] ?? 3) - (STATUS_RANK[b.status] ?? 3) || sevRank(a.severity) - sevRank(b.severity) || (b.last_seen || '').localeCompare(a.last_seen || ''),
      ),
    [data],
  );

  const s = data?.stats;
  const a = detail.data?.alert || sel;
  const bySeverity = SEVERITIES.filter((k) => (s?.open_by_severity?.[k] ?? 0) > 0);
  const fromReportOn = !!(fromReport.category || fromReport.raisedFrom);

  const columns: Column<Alert>[] = [
    { key: 'severity', header: t('assurance.alerts.colSeverity'), render: (x) => <StatusBadge status={x.severity} label={valueLabel('severity', x.severity)} /> },
    {
      key: 'title',
      header: t('assurance.alerts.colTitle'),
      className: 'w-full',
      // A group row is named by its rule; inside a group a member shows only its target. The rule line is left out wherever it would
      // only repeat the title.
      render: (x, ctx) => {
        const rule = alertRule(x);
        const target = targetOf(alertTitle(x), rule);
        const head = ctx.group === 'summary' ? rule : ctx.group === 'member' && target ? target : alertTitle(x);
        const sub = ctx.group || target !== null || head.includes(rule) ? '' : rule;
        return (
          <div className="min-w-0">
            <div className={`flex items-center gap-2 ${ctx.group === 'member' ? '' : 'font-medium'}`}>
              <span>{head}</span>
              {x.test && <StatusBadge tone="info" dot={false} label={t('assurance.alerts.testPill')} />}
            </div>
            {sub && <div className="truncate text-xs text-muted">{sub}</div>}
          </div>
        );
      },
    },
    { key: 'status', header: t('assurance.alerts.colStatus'), render: (x) => <StatusBadge status={alertState(x.status)} label={t(`assurance.alerts.st.${x.status}`)} /> },
    { key: 'event_count', header: t('assurance.alerts.colCount'), headerClassName: 'text-right', className: 'text-right tabular-nums', render: (x) => fmtNum(x.event_count) },
    { key: 'last_seen', header: t('assurance.alerts.colLast'), className: 'whitespace-nowrap text-muted', render: (x) => <span title={fmtTime(x.last_seen)}>{fmtRelative(x.last_seen)}</span> },
    { key: 'notify_count', header: t('assurance.alerts.colNotified'), headerClassName: 'text-right', className: 'text-right tabular-nums', render: (x) => fmtNum(x.notify_count) },
  ];

  const deliveries = detail.data?.deliveries ?? [];
  const deliveryColumns: Column<Delivery>[] = [
    { key: 'channel', header: t('assurance.alerts.colChannel'), render: (d) => loc({ tr: d.channel, en: d.channel_en || '' }) },
    { key: 'kind', header: t('assurance.alerts.colKind'), render: (d) => notifyKindLabel(d.kind) },
    { key: 'status', header: t('assurance.alerts.colStatus'), render: (d) => <StatusBadge status={d.status} label={valueLabel('status', d.status)} /> },
    { key: 'attempts', header: t('assurance.alerts.colAttempts'), headerClassName: 'text-right', className: 'text-right tabular-nums', render: (d) => fmtNum(d.attempts) },
    { key: 'sent_at', header: t('assurance.alerts.colSent'), className: 'whitespace-nowrap', render: (d) => fmtTime(d.sent_at) },
    { key: 'last_error', header: t('assurance.alerts.colError'), render: (d) => <ErrorText text={d.last_error} /> },
  ];

  const facts: MetaItem[] = a
    ? [
        { label: t('assurance.alerts.colSeverity'), value: <StatusBadge status={a.severity} label={valueLabel('severity', a.severity)} /> },
        { label: t('assurance.alerts.colStatus'), value: <StatusBadge status={alertState(a.status)} label={t(`assurance.alerts.st.${a.status}`)} /> },
        { label: t('assurance.alerts.colRule'), value: alertRule(a) },
        { label: t('assurance.alerts.fCategory'), value: alertCategoryLabel(a.category) },
        { label: t('assurance.alerts.testPill'), value: <StatusBadge tone="info" dot={false} label={t('assurance.alerts.testPill')} />, hidden: !a.test },
        { label: t('assurance.alerts.firstSeen'), value: fmtRelative(a.first_seen), title: fmtTime(a.first_seen) },
        { label: t('assurance.alerts.lastSeen'), value: fmtRelative(a.last_seen), title: fmtTime(a.last_seen) },
        { label: t('assurance.alerts.colCount'), value: fmtNum(a.event_count) },
        { label: t('assurance.alerts.colNotified'), value: fmtNum(a.notify_count), title: a.last_notified_at ? fmtTime(a.last_notified_at) : undefined },
      ]
    : [];
  const handling: MetaItem[] = a
    ? [
        { label: t('assurance.alerts.ackedBy'), value: a.ack_by, title: fmtTime(a.ack_at), hidden: !a.ack_by, testId: 'alert-acked-by' },
        { label: t('assurance.alerts.ackedAt'), value: <TimeValue iso={a.ack_at} />, hidden: !a.ack_by },
        { label: t('assurance.alerts.note'), value: a.ack_note, hidden: !a.ack_by || !a.ack_note },
        { label: t('assurance.alerts.resolvedBy'), value: a.resolved_by === 'system' ? valueLabel('role', 'system') : a.resolved_by, hidden: !a.resolved_by, testId: 'alert-resolved-by' },
        { label: t('assurance.alerts.resolvedHow'), value: valueLabel('trigger', a.resolution), hidden: !a.resolved_by },
        { label: t('assurance.alerts.resolvedAt'), value: <TimeValue iso={a.resolved_at} />, hidden: !a.resolved_by },
      ]
    : [];
  const evidence = a ? evidenceItems(a.evidence, locale, t) : [];

  return (
    <div className={FIT_COL}>
      {!s && loading && <SkeletonCards count={6} />}
      {s && (
        <KpiRow className="shrink-0 grid-cols-2 md:grid-cols-3 xl:grid-cols-6" testId="alerts-kpis">
          <Kpi
            compact
            wrapSub
            label={t('assurance.alerts.open')}
            value={fmtNum(s.open)}
            tone={s.open > 0 ? 'danger' : 'success'}
            onClick={() => pickStatus('open')}
            active={status === 'open'}
            testId="alerts-kpi-open"
            sub={
              bySeverity.length > 0 ? (
                <span className="flex flex-wrap gap-1">
                  {bySeverity.map((k) => (
                    <StatusBadge key={k} status={k} label={`${valueLabel('severity', k)} ${fmtNum(s.open_by_severity[k])}`} />
                  ))}
                </span>
              ) : undefined
            }
          />
          <Kpi compact label={t('assurance.alerts.acknowledged')} value={fmtNum(s.acknowledged)} tone={s.acknowledged > 0 ? 'warning' : 'default'} onClick={() => pickStatus('acknowledged')} active={status === 'acknowledged'} testId="alerts-kpi-ack" />
          <Kpi compact label={t('assurance.alerts.resolved24')} value={fmtNum(s.resolved_24h)} onClick={() => { setStatus('resolved'); setResolved24(true); }} active={status === 'resolved' && resolved24} testId="alerts-kpi-resolved" />
          <Kpi compact label={t('assurance.alerts.raised24')} value={fmtNum(s.total_24h)} />
          <Kpi compact label={t('assurance.alerts.rulesEnabled')} value={fmtNum(s.rules_enabled)} sub={t('assurance.alerts.ofRules', { n: fmtNum(s.rules_total) })} href="/assurance/alerts?tab=rules" testId="alerts-kpi-rules" />
          <Kpi compact label={t('assurance.alerts.rulesFailing')} value={fmtNum(s.rules_failing)} tone={s.rules_failing > 0 ? 'danger' : 'success'} href="/assurance/alerts?tab=rules&show=failing" testId="alerts-kpi-failing" />
        </KpiRow>
      )}
      <Toolbar
        testId="alerts-toolbar"
        search={{ value: q, onChange: setQ, placeholder: t('assurance.common.search'), widthClass: 'w-48' }}
        segmented={
          <SegmentedFilter
            label={t('assurance.alerts.colStatus')}
            testId="alerts-status"
            value={status}
            onChange={pickStatus}
            options={STATUS_FILTERS.map((id) => ({
              id,
              label: id === ACTIVE ? t('assurance.alerts.fActive') : id === 'all' ? t('assurance.common.all') : id === 'resolved' ? t('assurance.alerts.resolvedLabel') : t(`assurance.alerts.${id}`),
            }))}
          />
        }
        filters={
          <>
            <Select className="!w-auto" value={severity} onChange={setSeverity} options={[{ value: '', label: t('assurance.alerts.allSeverities') }, ...SEVERITIES.map((x) => ({ value: x, label: t(`assurance.severity.${x}`) }))]} />
            <Switch checked={test} onChange={setTest} label={t('assurance.alerts.includeTest')} showLabel testId="alerts-include-test" />
            {resolved24 && status === 'resolved' && (
              <span className="inline-flex h-7 items-center gap-1 rounded-md border border-border-strong bg-surface-2 pl-2 pr-1 text-xs text-foreground" data-testid="alerts-resolved24">
                {t('assurance.alerts.resolved24')}
                <button type="button" className="inline-flex h-5 w-5 cursor-pointer items-center justify-center rounded text-muted hover:bg-surface hover:text-foreground" aria-label={t('assurance.alerts.resolved24Clear')} title={t('assurance.alerts.resolved24Clear')} onClick={() => setResolved24(false)}>
                  <X className="h-3 w-3" aria-hidden="true" />
                </button>
              </span>
            )}
            {fromReportOn && (
              <span className="inline-flex h-7 items-center gap-1 rounded-md border border-border-strong bg-surface-2 pl-2 pr-1 text-xs text-foreground" data-testid="alerts-from-report" title={t('assurance.alerts.fromReport', { category: fromReport.category.split(',').map((c) => alertCategoryLabel(c)).join(', ') || '—', from: fmtDay(periodFirstDay({ from: fromReport.raisedFrom, to: fromReport.raisedTo })), to: fmtDay(periodLastDay({ from: fromReport.raisedFrom, to: fromReport.raisedTo })) })}>
                {t('assurance.alerts.fromReportChip')}
                <button type="button" className="inline-flex h-5 w-5 cursor-pointer items-center justify-center rounded text-muted hover:bg-surface hover:text-foreground" aria-label={t('assurance.alerts.fromReportClear')} title={t('assurance.alerts.fromReportClear')} onClick={() => setFromReport({ category: '', raisedFrom: '', raisedTo: '' })}>
                  <X className="h-3 w-3" aria-hidden="true" />
                </button>
              </span>
            )}
          </>
        }
        meta={data ? t('assurance.alerts.countN', { n: fmtNum(total) }) : undefined}
      />
      <div className="fit:flex fit:min-h-0 fit:flex-1 fit:flex-col">
        <FitPanel
          title={t('assurance.alerts.listTitle')}
          info={t('assurance.alerts.listHint')}
          bodyClassName="p-0"
          testId="alerts-table"
          footer={data && !error && total > PAGE ? <Pager page={page} size={PAGE} total={total} onPage={setPage} testId="alerts-pager" /> : undefined}
        >
          {loading && !data ? (
            <SkeletonTable rows={6} cols={6} className="border-0" />
          ) : error && !data ? (
            <ErrorBox error={error} onRetry={reload} />
          ) : (
            <DataTable
              stickyHeader
              columns={columns}
              rows={rows}
              rowKey={(x) => x.id}
              onRowClick={open}
              rowLabel={alertTitle}
              rowTestId="alerts-row"
              emptyTitle={t('assurance.alerts.none')}
              emptyIcon={BellOff}
              groupBy={{ key: (x) => `${x.rule_id}:${x.status}`, summary: summarizeAlerts }}
            />
          )}
        </FitPanel>
      </div>

      <Modal
        open={!!sel}
        onClose={() => setSel(null)}
        wide
        title={a ? alertTitle(a) : ''}
        footer={
          canAct && a && a.status !== 'resolved' ? (
            <>
              <InfoHint text={t('assurance.alerts.actionsHelp')} testId="alert-actions-help" className="mr-auto" />
              {a.status === 'open' && <Btn onClick={() => act('ack')} title={t('assurance.alerts.ackTitle')} testId="alert-ack">{t('assurance.alerts.ack')}</Btn>}
              <Btn variant="primary" onClick={() => act('resolve')} title={t('assurance.alerts.resolveTitle')} testId="alert-resolve">{t('assurance.alerts.resolve')}</Btn>
            </>
          ) : (
            <Btn onClick={() => setSel(null)}>{t('assurance.common.close')}</Btn>
          )
        }
      >
        {a && (
          <>
            <div className="flex flex-wrap items-start justify-between gap-3">
              <MetaList items={facts} testId="alert-facts" className="min-w-0 flex-1" />
              {alertHasDbAccount(a.evidence) && <ServiceMarkButton key={a.id} source="alert" refId={String(a.id)} />}
            </div>
            {handling.some((x) => !x.hidden) && <MetaList items={handling} testId="alert-handling" />}
            <p className="text-sm font-medium leading-relaxed text-foreground whitespace-pre-wrap" data-testid="alert-summary">{loc({ tr: a.summary, en: a.summary_en || '' })}</p>
            <ReportAlertExtras evidence={a.evidence} />
            <AlertExplainBox alertId={a.id} />
            <AgentNote alertId={a.id} />
            <AlertAskedLine alertId={a.id} />
            <section className="space-y-1.5">
              <h4 className="text-xs font-medium text-muted">{t('assurance.alerts.evidence')}</h4>
              {evidence.length > 0 && <MetaList layout="grid" items={evidence} testId="alert-evidence" />}
              {/* Raw evidence (JSON) is developer detail: under "Advanced". */}
              <Disclosure kind="advanced">
                <CodeBlock>{JSON.stringify(a.evidence, null, 2)}</CodeBlock>
              </Disclosure>
            </section>
            <section className="space-y-1.5">
              <h4 className="text-xs font-medium text-muted">{t('assurance.alerts.deliveries')}</h4>
              {detail.loading ? (
                <Spinner />
              ) : (
                <>
                  <DataTable dense columns={deliveryColumns} rows={deliveries.slice(delivPage * DELIV_PAGE, (delivPage + 1) * DELIV_PAGE)} rowKey={(d) => d.id} emptyTitle={t('assurance.alerts.noDeliveries')} />
                  {deliveries.length > DELIV_PAGE && <Pager page={delivPage} size={DELIV_PAGE} total={deliveries.length} onPage={setDelivPage} testId="alert-deliveries-pager" />}
                </>
              )}
            </section>
            {canAct && a.status !== 'resolved' && (
              <Field label={t('assurance.alerts.note')}>
                <Textarea value={note} onChange={setNote} rows={2} />
              </Field>
            )}
          </>
        )}
      </Modal>
    </div>
  );
}
