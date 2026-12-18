// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useState } from 'react';
import { Table } from '@tanstack/react-table';
import {
  ChevronLeft,
  ChevronRight,
  ChevronsLeft,
  ChevronsRight,
} from 'lucide-react';
import { useI18n } from '@/i18n';
import { fmtNum } from '@/lib/format';

interface DataTablePaginationProps<TData> {
  table: Table<TData>;
  pageSizeOptions?: number[];
  totalServerCount?: number;
  totalServerCountExact?: boolean;
  hasMore?: boolean;
  isLoading?: boolean;
  isCounting?: boolean;
  countError?: string | null;
  onRetryCount?: () => void;
  /** Result facts shown in the footer line: query duration (right after the total), display time zone and the cold-storage badge (at the end). */
  meta?: { duration?: string; zone?: string; cold?: React.ReactNode };
}

/** Text label of a footer control: shown on very wide screens only; below that the control keeps its icon/field and its tooltip, so the footer stays one line at 1280 px. */
const LABEL = 'hidden [@media(min-width:1600px)]:inline';

export function DataTablePagination<TData>({
  table,
  pageSizeOptions = [25, 50, 100, 250, 500, 1000],
  totalServerCount,
  totalServerCountExact = true,
  hasMore = false,
  isLoading = false,
  isCounting = false,
  countError,
  onRetryCount,
  meta,
}: DataTablePaginationProps<TData>) {
  const { t } = useI18n();
  const [jumpPage, setJumpPage] = useState<string>('');

  const pageIndex = table.getState().pagination.pageIndex;
  const pageSize = table.getState().pagination.pageSize;
  const pageCount = table.getPageCount();

  const visibleRows = table.getCoreRowModel().rows.length;
  const totalKnown = totalServerCountExact && typeof totalServerCount === 'number';
  const startRow = visibleRows === 0 ? 0 : pageIndex * pageSize + 1;
  const endRow = visibleRows === 0 ? 0 : pageIndex * pageSize + visibleRows;
  const canNext = totalKnown ? table.getCanNextPage() : hasMore;

  const handleJump = (e: React.FormEvent) => {
    e.preventDefault();
    const p = parseInt(jumpPage, 10);
    if (!isNaN(p) && p >= 1 && p <= pageCount) {
      table.setPageIndex(p - 1);
      setJumpPage('');
    }
  };

  return (
    <div className="flex flex-col sm:flex-row items-center justify-between gap-x-4 gap-y-1 px-4 py-1.5 bg-surface border-t border-border text-sm text-muted select-none shrink-0">
      {/* Left: record info. One line from 1280 px on (the controls on the right drop their text labels below 1600 px, see LABEL); it wraps only when the pane is really narrow. */}
      <div className="flex min-w-0 items-center gap-3 sm:flex-1">
        <div className="flex min-w-0 flex-wrap items-center gap-x-2.5 gap-y-0.5 [&>span]:whitespace-nowrap">
          {totalKnown && <span className="text-foreground">{t('reportsUi.pagination.totalExact', { count: fmtNum(totalServerCount) })}</span>}
          {!totalKnown && typeof totalServerCount === 'number' && <span>{t('reportsUi.pagination.totalApprox', { count: fmtNum(totalServerCount) })}</span>}
          {meta?.duration && <span className="tabular-nums" data-testid="report-duration">{meta.duration}</span>}
          <span>{t('reportsUi.pagination.showing', { from: fmtNum(startRow), to: fmtNum(endRow) })}</span>
          {!totalKnown && canNext && <span>{t('reportsUi.pagination.moreRecords')}</span>}
          {!totalKnown && isCounting && <span className="text-muted">{typeof totalServerCount === 'number' ? t('reportsUi.pagination.updating') : t('reportsUi.pagination.counting')}</span>}
          {!totalKnown && countError && <button type="button" onClick={onRetryCount} title={countError} className="text-danger underline cursor-pointer">{t('reportsUi.pagination.countFailed')}</button>}
          {meta?.zone && <span className="text-xs text-muted" title={t('reportsUi.pagination.zoneTitle', { zone: meta.zone })} data-testid="report-time-zone">{meta.zone}</span>}
          {meta?.cold}
        </div>

        {table.getSelectedRowModel().rows.length > 0 && (
          <span className="text-foreground font-medium text-xs">
            {t('reportsUi.pagination.selectedCount', { count: table.getSelectedRowModel().rows.length })}
          </span>
        )}
      </div>

      {/* Right: pagination controls */}
      <div className="flex flex-wrap items-center justify-center gap-3 sm:shrink-0 sm:flex-nowrap sm:justify-end">
        {/* Per page */}
        <div className="flex items-center gap-2">
          <span className={LABEL}>{t('reportsUi.pagination.perPage')}</span>
          <select
            aria-label={t('reportsUi.pagination.perPage')}
            title={t('reportsUi.pagination.perPage')}
            value={pageSize}
            disabled={isLoading}
            onChange={(e) => {
              table.setPageSize(Number(e.target.value));
            }}
            className="bg-background border border-border rounded-md px-2 h-7 text-xs text-foreground focus:outline-none focus:border-primary cursor-pointer font-mono"
          >
            {pageSizeOptions.map((size) => (
              <option key={size} value={size}>
                {size}
              </option>
            ))}
          </select>
        </div>

        {/* Page navigation buttons */}
        <div className="flex items-center gap-1">
          <button
            type="button"
            onClick={() => table.setPageIndex(0)}
            disabled={isLoading || !table.getCanPreviousPage()}
            className="inline-flex items-center justify-center h-7 w-7 rounded-md hover:bg-surface-2 text-foreground disabled:opacity-40 disabled:cursor-not-allowed transition-colors cursor-pointer"
            title={t('reportsUi.pagination.firstPage')}
          >
            <ChevronsLeft className="w-3.5 h-3.5" />
          </button>
          <button
            type="button"
            onClick={() => table.previousPage()}
            disabled={isLoading || !table.getCanPreviousPage()}
            className="inline-flex items-center gap-1 h-7 px-1.5 rounded-md hover:bg-surface-2 text-foreground text-xs disabled:opacity-40 disabled:cursor-not-allowed transition-colors cursor-pointer"
            title={t('reportsUi.pagination.prevPage')}
          >
            <ChevronLeft className="w-3.5 h-3.5" />
            <span className={LABEL}>{t('reportsUi.pagination.prev')}</span>
          </button>

          <span className="px-1.5 text-xs font-mono text-foreground font-medium tabular-nums whitespace-nowrap">
            {totalKnown
              ? `${pageIndex + 1} / ${pageCount || 1}`
              : t('reportsUi.pagination.pageX', { page: pageIndex + 1 })}
          </span>

          <button
            type="button"
            onClick={() => table.nextPage()}
            disabled={isLoading || !canNext}
            className="inline-flex items-center gap-1 h-7 px-1.5 rounded-md hover:bg-surface-2 text-foreground text-xs disabled:opacity-40 disabled:cursor-not-allowed transition-colors cursor-pointer"
            title={t('reportsUi.pagination.nextPage')}
          >
            <ChevronRight className="w-3.5 h-3.5" />
            <span className={LABEL}>{t('reportsUi.pagination.next')}</span>
          </button>
          {totalKnown && <button
            type="button"
            onClick={() => table.setPageIndex(pageCount - 1)}
            disabled={isLoading || !canNext}
            className="inline-flex items-center justify-center h-7 w-7 rounded-md hover:bg-surface-2 text-foreground disabled:opacity-40 disabled:cursor-not-allowed transition-colors cursor-pointer"
            title={t('reportsUi.pagination.lastPage')}
          >
            <ChevronsRight className="w-3.5 h-3.5" />
          </button>}
        </div>

        {/* Jump to page */}
        {totalKnown && pageCount > 1 && (
          <form onSubmit={handleJump} className="flex items-center gap-1.5">
            <span className={`text-xs ${LABEL}`}>{t('reportsUi.pagination.goTo')}</span>
            <input
              aria-label={t('reportsUi.pagination.goTo')}
              title={t('reportsUi.pagination.goTo')}
              type="number"
              min={1}
              max={pageCount}
              disabled={isLoading}
              value={jumpPage}
              onChange={(e) => setJumpPage(e.target.value)}
              placeholder="#"
              className="w-14 bg-background border border-border rounded-md px-1.5 h-7 text-xs text-foreground font-mono text-center focus:outline-none focus:border-primary"
            />
          </form>
        )}
      </div>
    </div>
  );
}
