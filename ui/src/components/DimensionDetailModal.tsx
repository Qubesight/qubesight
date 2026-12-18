// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useState, useEffect, useCallback, useRef } from 'react';
import { useModalFocus } from '@/components/ui/useModalFocus';
import { createPortal } from 'react-dom';
import {
  X,
  Search,
  RefreshCw,
  Users,
  Server,
  Terminal,
  Layers,
  ChevronLeft,
  ChevronRight,
  Copy,
  Check,
  AlertCircle,
} from 'lucide-react';
import { fetchWithRetry } from '@/lib/api';
import { useI18n } from '@/i18n';
import { timeRangeLabel as rangeLabel } from '@/components/shell/TimeRangePicker';
import { fmtDateTime, fmtNum, fmtPct } from '@/lib/format';
import { useCopyText } from '@/lib/useCopyText';
import { Skeleton } from '@/components/ui/Skeleton';
import { dashLabel } from '@/components/dashboards/shared';
import MetaList from '@/components/ui/MetaList';
import StatusBadge from '@/components/ui/StatusBadge';

export type DimensionType = 'users' | 'dbs' | 'sources' | 'clients';

interface DimensionItem {
  name: string;
  kind?: string;
  raw_value?: string;
  count: number;
  percentage: number;
  first_seen?: string;
  last_seen?: string;
  related_count: number;
  related_label: string;
}

interface DimensionResult {
  dimension: string;
  dimension_title: string;
  window_hours: number;
  window_total_queries: number;
  total_items: number;
  page: number;
  page_size: number;
  total_pages: number;
  items: DimensionItem[];
  /** A custom range longer than one year: counts come from summary states and no related count is kept. */
  approximate?: boolean;
  related_unavailable?: boolean;
}

interface DimensionDetailModalProps {
  open: boolean;
  onClose: () => void;
  dimension: DimensionType | null;
  timeRange: '24h' | '7d' | '30d' | '1y' | 'custom';
  /** Window length in hours (custom range: start until now). Defaults from timeRange. */
  hours?: number;
  /** Short text of a custom range ("01.11 00:00 - 08.11 00:00"). */
  rangeText?: string;
  /** Start and end of a custom range (ISO). No end means now. */
  from?: string;
  to?: string;
  /** Search text the dialog opens with (e.g. the list item that was clicked). */
  initialSearch?: string;
}

export default function DimensionDetailModal({
  open,
  onClose,
  dimension,
  timeRange,
  hours,
  from,
  rangeText,
  to,
  initialSearch = '',
}: DimensionDetailModalProps) {
  const { t } = useI18n();
  const [mounted, setMounted] = useState<boolean>(false);
  const [page, setPage] = useState<number>(1);
  const [pageSize, setPageSize] = useState<number>(20);
  const [search, setSearch] = useState<string>('');
  const [debouncedSearch, setDebouncedSearch] = useState<string>('');
  const [data, setData] = useState<DimensionResult | null>(null);
  const [loading, setLoading] = useState<boolean>(false);
  const [error, setError] = useState<string | null>(null);
  const [copiedName, setCopiedName] = useState<string | null>(null);
  const copyText = useCopyText();
  // Id of the latest request: a late answer for an older page/search/dimension does not overwrite the current view.
  const reqSeq = useRef(0);

  useEffect(() => setMounted(true), []);

  // Lock body scroll when modal is open
  useEffect(() => {
    if (!open) return;
    const orig = document.body.style.overflow;
    document.body.style.overflow = 'hidden';
    return () => {
      document.body.style.overflow = orig;
    };
  }, [open]);

  // Debounce search input
  useEffect(() => {
    const timer = setTimeout(() => {
      setDebouncedSearch(search);
      setPage(1);
    }, 300);
    return () => clearTimeout(timer);
  }, [search]);

  // Reset page and search when the dialog opens or the dimension / range changes
  useEffect(() => {
    if (open) {
      setPage(1);
      setSearch(initialSearch);
      setDebouncedSearch(initialSearch);
      setError(null);
    }
  }, [open, dimension, timeRange, initialSearch]);

  const hoursParam = hours ?? ({ '24h': 24, '7d': 168, '30d': 720, '1y': 8760 } as Record<string, number>)[timeRange] ?? 24;

  const fetchDimensionData = useCallback(
    async (forceRefresh = false) => {
      if (!dimension || !open) return;
      const my = ++reqSeq.current;
      setLoading(true);
      setError(null);
      try {
        const params = new URLSearchParams({
          dimension,
          hours: String(hoursParam),
          page: String(page),
          page_size: String(pageSize),
          search: debouncedSearch,
        });
        if (from) params.append('from', from);
        if (to) params.append('to', to);
        if (forceRefresh) {
          params.append('refresh', 'true');
        }

        const res = await fetchWithRetry<DimensionResult>(
          `/api/v1/analytics/dimension?${params.toString()}`,
          { bypassCache: forceRefresh }
        );

        if (my !== reqSeq.current) return;
        if (res.ok && res.data) {
          setData(res.data);
        } else {
          setError(res.error || t('dimModal.errorLoadFailed'));
        }
      } catch (err: unknown) {
        if (my !== reqSeq.current) return;
        setError((err instanceof Error && err.message) || t('dimModal.errorConnection'));
      } finally {
        if (my === reqSeq.current) setLoading(false);
      }
    },
    [dimension, open, hoursParam, from, to, page, pageSize, debouncedSearch, t]
  );

  useEffect(() => {
    fetchDimensionData(false);
    // When a dependency changes (page, search, dimension) or the dialog closes, the request in flight goes stale.
    const seqRef = reqSeq;
    return () => { seqRef.current++; };
  }, [fetchDimensionData]);

  const handleCopy = async (name: string) => {
    if (!(await copyText(name))) return;
    setCopiedName(name);
    setTimeout(() => {
      setCopiedName(prev => (prev === name ? null : prev));
    }, 2000);
  };

const dialogRef = useRef<HTMLDivElement>(null);
useModalFocus(dialogRef, !!(mounted && open && dimension), onClose);
  if (!mounted || !open || !dimension) return null;

  // Title and the "related ..." label come from the UI dictionary, not from the server's dimension_title/related_label (locale).
  const relatedLabel = t(dimension === 'dbs' || dimension === 'clients' ? 'dimModal.relatedUser' : 'dimModal.relatedDb');
  const relatedLabelMany = t(dimension === 'dbs' || dimension === 'clients' ? 'dimModal.relatedUserMany' : 'dimModal.relatedDbMany');

  const getDimensionMeta = () => {
    switch (dimension) {
      case 'users':
        return {
          title: t('dimModal.users.title'),
          subtitle: t('dimModal.users.subtitle'),
          icon: <Users className="w-4 h-4 text-muted" />,
                    barColor: 'bg-warning',
          colName: t('dimModal.users.colName'),
        };
      case 'dbs':
        return {
          title: t('dimModal.dbs.title'),
          subtitle: t('dimModal.dbs.subtitle'),
          icon: <Layers className="w-4 h-4 text-muted" />,
                    barColor: 'bg-success',
          colName: t('dimModal.dbs.colName'),
        };
      case 'sources':
        return {
          title: t('dimModal.sources.title'),
          subtitle: t('dimModal.sources.subtitle'),
          icon: <Server className="w-4 h-4 text-muted" />,
                    barColor: 'bg-info',
          colName: t('dimModal.sources.colName'),
        };
      case 'clients':
        return {
          title: t('dimModal.clients.title'),
          subtitle: t('dimModal.clients.subtitle'),
          icon: <Terminal className="w-4 h-4 text-muted" />,
                    barColor: 'bg-primary',
          colName: t('dimModal.clients.colName'),
        };
    }
  };

  const meta = getDimensionMeta();
  // Window name in the shared time picker's words (same as the picker in the Activity Overview header).
  const timeRangeLabel = timeRange === 'custom' && rangeText ? `${rangeLabel(t, timeRange)} ${rangeText}` : rangeLabel(t, timeRange);

  return createPortal(
    <div
      className="fixed inset-0 z-[9999] bg-black/50 flex items-center justify-center p-3 sm:p-6"
      onClick={e => {
        if (e.target === e.currentTarget) onClose();
      }}
    >
      <div ref={dialogRef} tabIndex={-1} role="dialog" aria-modal="true" aria-label={meta.title} className="bg-surface border border-border rounded-lg shadow-overlay w-full max-w-5xl max-h-[90vh] flex flex-col overflow-hidden text-foreground outline-none">
        {/* Header */}
        <div className="px-5 py-3 border-b border-border flex items-center justify-between">
          <div className="flex items-center gap-3">
            <div className="min-w-0">
              <h2 className="text-sm font-medium text-foreground inline-flex items-center gap-1.5">
                {meta.icon}{meta.title}
              </h2>
              <p className="text-xs text-muted mt-0.5">{meta.subtitle}</p>
              <MetaList
                className="mt-2"
                testId="dim-modal-meta"
                items={[
                  { label: t('dimModal.metaRange'), value: timeRangeLabel },
                  { label: t('dimModal.metaRecords'), value: data ? fmtNum(data.total_items) : undefined },
                  { label: t('dimModal.metaVolume'), value: data ? `${fmtNum(data.window_total_queries || 0)} ${t('dimModal.queries')}` : undefined },
                ]}
              />
            </div>
          </div>

          <button
            onClick={onClose}
            className="rounded-sm p-1.5 text-muted hover:text-foreground hover:bg-surface-2 transition cursor-pointer"
            title={t('dimModal.closeTooltip')}
            aria-label={t('dimModal.closeTooltip')}
          >
            <X className="w-[18px] h-[18px]" />
          </button>
        </div>

        {/* Toolbar: Search, Refresh, PageSize */}
        <div className="px-5 py-2 border-b border-border flex flex-col sm:flex-row items-center justify-between gap-3">
          <div className="relative w-full sm:w-80">
            <Search className="w-4 h-4 text-muted absolute left-3 top-1/2 -translate-y-1/2" />
            <input
              type="text"
              value={search}
              onChange={e => setSearch(e.target.value)}
              placeholder={t('dimModal.searchPlaceholder')}
              className="w-full pl-9 pr-8 h-8 bg-background text-foreground text-sm rounded-md border border-border focus:outline-none focus:border-primary placeholder:text-muted"
            />
            {search && (
              <button
                onClick={() => setSearch('')}
                className="absolute right-2.5 top-1/2 -translate-y-1/2 text-muted hover:text-foreground cursor-pointer"
              >
                <X className="w-3.5 h-3.5" />
              </button>
            )}
          </div>

          <div className="flex items-center gap-3 w-full sm:w-auto justify-between sm:justify-end">
            <div className="flex items-center gap-2 text-xs text-muted">
              <span>{t('dimModal.perPage')}</span>
              <select
                value={pageSize}
                onChange={e => {
                  setPageSize(Number(e.target.value));
                  setPage(1);
                }}
                className="bg-background text-foreground text-sm border border-border rounded-md px-2 h-8 focus:outline-none focus:border-primary cursor-pointer"
              >
                <option value={10}>10</option>
                <option value={20}>20</option>
                <option value={50}>50</option>
                <option value={100}>100</option>
              </select>
            </div>

            <button
              onClick={() => fetchDimensionData(true)}
              disabled={loading}
              className="flex items-center gap-1.5 px-3 h-8 hover:bg-surface-2 text-foreground text-sm font-medium rounded-md border border-border-strong transition cursor-pointer disabled:opacity-50"
              title={t('dimModal.refreshTitle')}
            >
              <RefreshCw className={`w-3.5 h-3.5 ${loading ? 'animate-spin' : ''}`} />
              <span className="hidden sm:inline">{t('dimModal.refresh')}</span>
            </button>
          </div>
        </div>

        {/* Content Table Area */}
        <div className="flex-1 overflow-y-auto overflow-x-auto min-h-[320px]">
          {error && (
            <div className="px-5 py-3 border-b border-border text-danger text-sm flex items-center justify-between gap-3">
              <div className="flex items-center gap-2">
                <AlertCircle className="w-4 h-4 shrink-0" />
                <span>{t('dimModal.errorPrefix', { msg: error })}</span>
              </div>
              <button
                onClick={() => fetchDimensionData(true)}
                className="h-8 px-3 border border-border-strong hover:bg-danger/10 text-danger font-medium rounded-md transition cursor-pointer"
              >
                {t('dimModal.retry')}
              </button>
            </div>
          )}

          {loading && !data && (
            <div className="divide-y divide-border" role="status" aria-label={t('dimModal.loading')}>
              {Array.from({ length: 8 }, (_, i) => (
                <div key={i} className="flex h-11 items-center gap-4 px-4">
                  <Skeleton className="h-3 w-6" /><Skeleton className="h-3 w-1/3" /><Skeleton className="ml-auto h-3 w-20" />
                </div>
              ))}
            </div>
          )}

          {!loading && data && (data.items ?? []).length === 0 && (
            <div className="p-16 text-center text-muted">
              <p className="text-sm font-medium text-foreground">
                {search ? t('dimModal.emptySearch') : t('dimModal.emptyRange')}
              </p>
              {search && (
                <button
                  onClick={() => setSearch('')}
                  className="mt-3 text-xs text-primary hover:underline cursor-pointer"
                >
                  {t('dimModal.clearSearch')}
                </button>
              )}
            </div>
          )}

          {data && (data.items ?? []).length > 0 && data.approximate && (
            <p className="px-4 py-2 text-xs text-muted" data-testid="dim-approx-long">{t('dimModal.approxLong')}</p>
          )}

          {data && (data.items ?? []).length > 0 && (
            <table className="w-full text-left text-sm border-collapse">
              <thead className="bg-surface-2 text-muted text-xs font-medium sticky top-0 border-b border-border z-10">
                <tr>
                  <th className="px-4 py-2 w-12 text-center">#</th>
                  <th className="px-4 py-2.5">{meta.colName}</th>
                  {dimension === 'sources' && <th className="px-4 py-2.5 w-28">{t('dimModal.colKind')}</th>}
                  <th className="px-4 py-2.5 text-right w-36">{t('dimModal.colQueryVolume')}</th>
                  <th className="px-4 py-2.5 w-48">{t('dimModal.colShare')}</th>
                  {!data.related_unavailable && (
                    <th className="px-4 py-2.5 text-center w-32">
                      {t('dimModal.colRelated', { label: relatedLabel })}
                    </th>
                  )}
                  <th className="px-4 py-2.5 text-right w-44">{t('dimModal.colLastActivity')}</th>
                  <th className="px-4 py-2.5 text-center w-20">{t('dimModal.colActions')}</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-border">
                {(data.items ?? []).map((item, idx) => {
                  const globalIdx = (data.page - 1) * data.page_size + idx + 1;
                  const pct = Math.max(0.5, Math.min(100, item.percentage));
                  const isCopied = copiedName === item.name;

                  return (
                    <tr
                      key={item.name + idx}
                      className="hover:bg-surface-2/60 transition-colors group"
                    >
                      {/* Row Index */}
                      <td className="px-4 py-2.5 text-center font-mono text-muted text-xs tabular-nums">
                        {globalIdx}
                      </td>

                      {/* Name */}
                      <td className="px-4 py-2.5">
                        <div className="flex items-center gap-2">
                          <span className="font-medium text-foreground font-mono text-sm break-all max-w-[280px]">
                            {dimension === 'clients' ? dashLabel(item.name, t) : item.name || t('dimModal.unknown')}
                          </span>
                          {dimension === 'users' && item.name.includes('@') && (
                            <span className="text-xs text-muted">
                              {t('dimModal.system')}
                            </span>
                          )}
                        </div>
                      </td>

                      {/* Kind (for sources) */}
                      {dimension === 'sources' && (
                        <td className="px-4 py-2.5">
                          <StatusBadge tone={item.kind === 'live' ? 'ok' : item.kind === 'restore' ? 'info' : 'neutral'} label={item.kind || 'custom'} />
                        </td>
                      )}

                      {/* Query Count */}
                      <td className="px-4 py-2.5 text-right">
                        <span className="font-mono font-medium text-foreground text-sm tabular-nums">
                          {fmtNum(item.count)}
                        </span>
                      </td>

                      {/* Percentage Bar */}
                      <td className="px-4 py-2.5">
                        <div className="space-y-1">
                          <div className="flex items-center justify-between text-xs font-mono">
                            <span className="text-muted">{t('dimModal.shareLabel')}</span>
                            <span className="font-medium text-foreground tabular-nums">
                              {fmtPct(item.percentage, 2)}
                            </span>
                          </div>
                          <div className="w-full bg-surface-2 rounded-full h-1.5 overflow-hidden">
                            <div
                              className={`${meta.barColor} h-full rounded-full transition-all duration-300`}
                              style={{ width: `${pct}%` }}
                            />
                          </div>
                        </div>
                      </td>

                      {/* Related Entities */}
                      {!data.related_unavailable && (
                        <td className="px-4 py-2.5 text-center">
                          <span className="inline-flex items-center gap-1 whitespace-nowrap font-mono text-foreground tabular-nums">
                            {item.related_count} {item.related_count === 1 ? relatedLabel : relatedLabelMany}
                          </span>
                        </td>
                      )}

                      {/* Last Seen */}
                      <td className="px-4 py-2.5 text-right font-mono text-xs text-foreground tabular-nums">
                        <div>{fmtDateTime(item.last_seen)}</div>
                      </td>

                      {/* Actions */}
                      <td className="px-4 py-2.5 text-center">
                        <button
                          onClick={() => handleCopy(item.name)}
                          className="p-1 rounded-md text-muted hover:text-foreground hover:bg-surface-2 transition cursor-pointer"
                          title={t('dimModal.copyName')}
                          aria-label={t('dimModal.copyName')}
                        >
                          {isCopied ? (
                            <Check className="w-3.5 h-3.5 text-success" />
                          ) : (
                            <Copy className="w-3.5 h-3.5" />
                          )}
                        </button>
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          )}
        </div>

        {/* Footer & Pagination */}
        {data && data.total_pages > 0 && (
          <div className="px-5 py-2 border-t border-border flex flex-col sm:flex-row items-center justify-between gap-3 text-sm">
            <span className="text-muted">
              {t('dimModal.pageInfoTotal')} <strong className="text-foreground font-mono">{data.total_items}</strong>{' '}
              {t(data.total_items === 1 ? 'dimModal.pageInfoOfOne' : 'dimModal.pageInfoOf')}{' '}
              <strong className="text-foreground font-mono">
                {(data.page - 1) * data.page_size + ((data.items ?? []).length > 0 ? 1 : 0)}
              </strong>{' '}
              -{' '}
              <strong className="text-foreground font-mono">
                {Math.min(data.page * data.page_size, data.total_items)}
              </strong>{' '}
              {t('dimModal.pageInfoRange')}
            </span>

            {/* Pagination Controls */}
            <div className="flex items-center gap-2">
              <button
                onClick={() => setPage(p => Math.max(1, p - 1))}
                disabled={data.page <= 1 || loading}
                className="flex items-center gap-1 px-2.5 h-8 rounded-md border border-border-strong hover:bg-surface-2 disabled:opacity-40 transition cursor-pointer text-foreground"
              >
                <ChevronLeft className="w-4 h-4" />
                <span>{t('dimModal.prev')}</span>
              </button>

              <span className="px-3 font-mono font-medium text-foreground tabular-nums">
                {t('dimModal.pageInfo', { page: data.page, total: data.total_pages })}
              </span>

              <button
                onClick={() => setPage(p => Math.min(data.total_pages, p + 1))}
                disabled={data.page >= data.total_pages || loading}
                className="flex items-center gap-1 px-2.5 h-8 rounded-md border border-border-strong hover:bg-surface-2 disabled:opacity-40 transition cursor-pointer text-foreground"
              >
                <span>{t('dimModal.next')}</span>
                <ChevronRight className="w-4 h-4" />
              </button>
            </div>
          </div>
        )}
      </div>
    </div>,
    document.body
  );
}
