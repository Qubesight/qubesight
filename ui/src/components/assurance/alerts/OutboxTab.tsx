// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import { pickText } from '@/lib/enText';
import React, { useCallback, useEffect, useRef, useState } from 'react';
import InfoHint from '@/components/ui/InfoHint';
import { RotateCw, Send } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useToast } from '@/components/ui/Toast';
import { SkeletonTable } from '@/components/ui/Skeleton';
import StatusBadge from '@/components/ui/StatusBadge';
import Toolbar from '@/components/ui/Toolbar';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import DataTable, { type Column } from '@/components/ui/DataTable';
import RowActions from '@/components/ui/RowActions';
import { valueLabel } from '@/lib/values';
import { Btn, ErrorBox, Select, TextInput, apiCallRaw, apiGet, fmtNum, fmtTime, qs } from '../shared';
import { FIT_COL, FitPanel } from '../fit';
import { notifyKindLabel } from './labels';

interface Item {
  id: number;
  channel: string;
  /** System channels: language-independent code (`rule_mail`) and English name; absent for user channels. */
  channel_code?: string;
  channel_en?: string;
  kind: string;
  ref: string;
  severity: string;
  status: string;
  attempts: number;
  next_attempt_at: string;
  last_error: string;
  title: string;
  /** English title when the server sends one (the title is stored in the installation language). */
  title_en?: string;
  last_error_en?: string;
  created_at: string;
  sent_at: string | null;
  /** Mail recipients of this delivery (the alert rule's recipients). */
  recipients?: string[];
}

/** Long error text: one cut line; the full text shows on hover (title) or after a click. */
export function ErrorText({ text, className = 'max-w-[260px]' }: { text: string; className?: string }) {
  const [open, setOpen] = useState(false);
  if (!text) return <span className="text-muted">—</span>;
  return (
    <button
      type="button"
      onClick={() => setOpen((o) => !o)}
      title={open ? undefined : text}
      aria-expanded={open}
      className={`block text-left text-danger cursor-pointer ${open ? 'whitespace-pre-wrap break-words max-w-[480px]' : `truncate ${className}`}`}
    >
      {text}
    </button>
  );
}

/** Queue page returned by the server (GET /api/v1/assurance/notifications/outbox). */
interface OutboxPage {
  items: Item[];
  total: number;
  next_before_id: number;
  has_more: boolean;
  page_size: number;
  retention_days: number;
  from: string | null;
  to: string | null;
}

/** Preset time ranges (ms); 'custom' is the user's own from-to. */
const RANGES: Record<string, number> = { '1h': 3600e3, '24h': 86400e3, '7d': 7 * 86400e3, '30d': 30 * 86400e3 };
const PAGE_SIZES = [25, 50, 100, 200];
const MAX_PAGE = 200;
const POLL_MS = 15000;

const isoOrEmpty = (v: string) => {
  if (!v) return '';
  const d = new Date(v);
  return Number.isNaN(d.getTime()) ? '' : d.toISOString();
};

/**
 * Delivery queue: the server returns at most 200 rows per request and the last 7 days when no range is given; the list is never fetched
 * unbounded. Pages advance by id (before_id); "Previous" uses a stack of the visited pages' cursors. Auto refresh runs on the first page
 * only, so a later page does not shift under the user. Repeated deliveries of one alert to one channel collapse into one row.
 */
export default function OutboxTab({ canRetry, settingsLink }: { canRetry: boolean; settingsLink?: React.ReactNode }) {
  const { t, locale } = useI18n();
  const toast = useToast();
  const [status, setStatus] = useState('');
  const [range, setRange] = useState('7d');
  const [customFrom, setCustomFrom] = useState('');
  const [customTo, setCustomTo] = useState('');
  const [pageSize, setPageSize] = useState(50);
  // cursors[i] = before_id of page i (0: first page). Later pages keep the first page's time window (pinnedFrom).
  const [cursors, setCursors] = useState<number[]>([0]);
  const [pinnedFrom, setPinnedFrom] = useState('');
  const page = cursors.length - 1;
  const before = cursors[page];

  const [data, setData] = useState<OutboxPage | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');
  const seq = useRef(0);

  const resetPaging = () => {
    setCursors([0]);
    setPinnedFrom('');
  };
  const reset = <T,>(set: (v: T) => void) => (v: T) => {
    set(v);
    resetPaging();
  };

  const load = useCallback(
    async (silent: boolean) => {
      let from = '';
      let to = '';
      if (range === 'custom') {
        from = isoOrEmpty(customFrom);
        to = isoOrEmpty(customTo);
      } else {
        // A preset range slides with "now" on every load; later pages use the first page's start so the total stays consistent.
        from = before > 0 && pinnedFrom ? pinnedFrom : new Date(Date.now() - (RANGES[range] ?? RANGES['7d'])).toISOString();
      }
      const my = ++seq.current;
      if (!silent) setLoading(true);
      const r = await apiGet<OutboxPage>(`/api/v1/assurance/notifications/outbox${qs({ status, from, to, limit: pageSize, before_id: before || undefined })}`);
      if (my !== seq.current) return;
      if (r.ok && r.data) {
        setData(r.data);
        setError('');
      } else {
        setError(r.error);
      }
      setLoading(false);
    },
    [status, range, customFrom, customTo, pageSize, before, pinnedFrom],
  );

  useEffect(() => {
    void load(false);
  }, [load]);

  useEffect(() => {
    if (page !== 0) return;
    const id = window.setInterval(() => {
      if (!document.hidden) void load(true);
    }, POLL_MS);
    return () => window.clearInterval(id);
  }, [load, page]);

  const retry = async (id: number) => {
    const r = await apiCallRaw('POST', `/api/v1/assurance/notifications/outbox/${id}/retry`);
    if (!r.ok) toast(r.json?.detail || r.json?.error || `HTTP ${r.status}`, 'error');
    else {
      toast(t('assurance.alerts.retried'), 'success');
      void load(true);
    }
  };

  const next = () => {
    if (!data?.has_more || !data.next_before_id) return;
    if (page === 0 && data.from) setPinnedFrom(data.from);
    setCursors((c) => [...c, data.next_before_id]);
  };
  const prev = () => {
    setCursors((c) => (c.length > 1 ? c.slice(0, -1) : c));
    if (page === 1) setPinnedFrom('');
  };

  const total = data?.total ?? 0;
  const shown = data?.items.length ?? 0;
  const startN = shown === 0 ? 0 : page * pageSize + 1;
  const endN = page * pageSize + shown;
  const retentionDays = data?.retention_days ?? 90;

  const columns: Column<Item>[] = [
    { key: 'created_at', header: t('assurance.audit.colTime'), className: 'whitespace-nowrap', render: (i) => fmtTime(i.created_at) },
    {
      key: 'channel',
      header: t('assurance.alerts.colChannel'),
      render: (i) => (
        // One line each so a long channel name or recipient list does not make the row four lines tall; the full text is in the tooltip.
        <div className="w-[200px] max-w-[200px]" title={[pickText(locale, i.channel, i.channel_en), ...(i.recipients || [])].join('\n')}>
          <div className="truncate">{pickText(locale, i.channel, i.channel_en)}</div>
          {i.recipients && i.recipients.length > 0 && <div className="truncate text-xs text-muted">{i.recipients.join(', ')}</div>}
        </div>
      ),
    },
    { key: 'kind', header: t('assurance.alerts.colKind'), render: (i) => <StatusBadge tone="neutral" dot={false} label={notifyKindLabel(i.kind)} /> },
    { key: 'severity', header: t('assurance.alerts.colSeverity'), render: (i) => <StatusBadge status={i.severity} label={valueLabel('severity', i.severity)} /> },
    {
      key: 'title',
      header: t('assurance.alerts.colTitle'),
      className: 'w-full max-w-0',
      render: (i) => {
        const ti = pickText(locale, i.title, i.title_en);
        return <span className="block truncate" title={ti}>{ti}</span>;
      },
    },
    { key: 'status', header: t('assurance.alerts.colStatus'), render: (i) => <StatusBadge status={i.status} label={valueLabel('status', i.status)} /> },
    { key: 'attempts', header: t('assurance.alerts.colAttempts'), headerClassName: 'text-right', className: 'text-right tabular-nums', render: (i) => fmtNum(i.attempts) },
    { key: 'last_error', header: t('assurance.alerts.colError'), render: (i) => <ErrorText text={pickText(locale, i.last_error, i.last_error_en)} /> },
  ];

  return (
    <div className={FIT_COL}>
      <Toolbar
        testId="outbox-filters"
        segmented={
          <SegmentedFilter
            label={t('assurance.alerts.outboxRangeLabel')}
            testId="outbox-range"
            value={range}
            onChange={reset(setRange)}
            options={[
              { id: '1h', label: t('assurance.alerts.outboxLast1h') },
              { id: '24h', label: t('assurance.alerts.outboxLast24h') },
              { id: '7d', label: t('assurance.alerts.outboxLast7d') },
              { id: '30d', label: t('assurance.alerts.outboxLast30d') },
              { id: 'custom', label: t('assurance.alerts.outboxCustom') },
            ]}
          />
        }
        filters={
          <>
            {range === 'custom' && (
              <>
                <TextInput type="datetime-local" className="!w-48" aria-label={t('assurance.common.from')} title={t('assurance.common.from')} value={customFrom} onChange={(e) => reset(setCustomFrom)(e.target.value)} />
                <span className="text-xs text-muted">–</span>
                <TextInput type="datetime-local" className="!w-48" aria-label={t('assurance.common.to')} title={t('assurance.common.to')} value={customTo} onChange={(e) => reset(setCustomTo)(e.target.value)} />
              </>
            )}
            <Select
              className="!w-40"
              value={status}
              onChange={reset(setStatus)}
              options={[{ value: '', label: t('assurance.alerts.outboxAllStatuses') }, ...['pending', 'sending', 'sent', 'dead'].map((st) => ({ value: st, label: valueLabel('status', st) }))]}
            />
            <Select
              className="!w-32"
              value={String(pageSize)}
              onChange={(v) => reset(setPageSize)(Math.min(MAX_PAGE, Number(v) || 50))}
              options={PAGE_SIZES.map((n) => ({ value: String(n), label: t('assurance.alerts.outboxPageSize', { n }) }))}
            />
          </>
        }
        actions={settingsLink}
      />
      <FitPanel
        title={t('assurance.alerts.outboxTitle')}
        info={`${t('assurance.alerts.outboxHint')} ${t('assurance.alerts.notifySettingsMoved')}`}
        bodyClassName="p-0"
        testId="outbox-table"
        footer={
          data ? (
            <div className="flex flex-wrap items-center justify-between gap-2 px-3 py-2 text-xs text-muted" data-testid="outbox-pager">
              <span className="inline-flex items-center gap-2">
                <span className="font-medium text-foreground">{t('assurance.alerts.outboxRange', { n: fmtNum(total), a: fmtNum(startN), b: fmtNum(endN) })}</span>
                <InfoHint text={t('assurance.alerts.outboxNote', { days: retentionDays, max: MAX_PAGE })} />
              </span>
              <span className="flex gap-2">
                <Btn size="sm" disabled={page === 0 || loading} onClick={prev}>{t('assurance.common.prev')}</Btn>
                <Btn size="sm" disabled={!data?.has_more || loading} onClick={next}>{t('assurance.common.next')}</Btn>
              </span>
            </div>
          ) : undefined
        }
      >
        {loading && !data ? (
          <SkeletonTable rows={8} cols={8} className="border-0" />
        ) : error && !data ? (
          <ErrorBox error={error} onRetry={() => load(false)} />
        ) : (
          <>
            {error && <ErrorBox error={error} onRetry={() => load(false)} />}
            <DataTable
              stickyHeader
              columns={columns}
              rows={data?.items ?? []}
              rowKey={(i) => i.id}
              rowTestId="outbox-row"
              emptyIcon={Send}
              emptyTitle={t('assurance.common.noData')}
              groupBy={{ key: (i) => `${i.kind}:${i.ref || i.id}:${i.channel}:${i.status}` }}
              rowActions={
                canRetry
                  ? (i) => <RowActions testId={`outbox-${i.id}`} items={[{ id: 'retry', label: t('assurance.alerts.retry'), icon: RotateCw, onSelect: () => void retry(i.id), hidden: i.status !== 'dead' }]} />
                  : undefined
              }
            />
          </>
        )}
      </FitPanel>
    </div>
  );
}
