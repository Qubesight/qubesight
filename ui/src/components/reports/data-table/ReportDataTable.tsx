// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useState, useEffect, useMemo, useCallback, useRef } from 'react';
import { derivedKindFor, derivedLabelKeys } from '@/lib/fieldOrigin';
import { createPortal } from 'react-dom';
import {
  ColumnDef,
  flexRender,
  getCoreRowModel,
  getSortedRowModel,
  getPaginationRowModel,
  useReactTable,
  SortingState,
  VisibilityState,
} from '@tanstack/react-table';
import {
  Eye,
  Clock,
  Calendar,
  RefreshCw,
  X,
  Copy,
  Check,
  Search as SearchIcon,
} from 'lucide-react';
import { CubeLoader } from '@/components/ui/CubeLoader';
import { DataTableColumnHeader } from './DataTableColumnHeader';
import { DataTablePagination } from './DataTablePagination';
import { DataTableToolbar } from './DataTableToolbar';
import { DataTableRowInspector } from './DataTableRowInspector';
import { HitText } from '../HitText';
import { firstHitOffset, highlightCell, searchColumns, snippetAround, type HighlightSpec } from '../searchHighlight';
import { toCleanColumnKey, KEY_TO_LABEL_MAP, useColumnLabel } from '../InlineCreateReport';
import { parseServerDate, useTimeZone } from '@/lib/timezone';
import StatusBadge, { statusTone } from '@/components/ui/StatusBadge';
import { useI18n } from '@/i18n';
import InfoHint from '@/components/ui/InfoHint';
import { Modal } from '@/components/assurance/shared';
import { useToast } from '@/components/ui/Toast';
import { fmtBytes, fmtNum } from '@/lib/format';
import { useCopyText } from '@/lib/useCopyText';

const TIME_PRESET_KEYS = ['1h', '24h', '7d', '30d', '1y', 'custom'] as const;

export interface ReportDataTableProps {
  data: Record<string, unknown>[];
  columns?: string[];
  reportName?: string;
  /** Display (localized) report name for downloaded file names; falls back to reportName. */
  exportName?: string;
  isLoading?: boolean;
  /** The one text of an empty result (source-aware or the server's notice): replaces the card's generic description. */
  emptyMessage?: string;
  /** The whole query is limited to records with full SQL (server-side filter): the empty state says so. */
  fullSqlOnly?: boolean;
  /** Search term and contains-filters to mark in the cells (the ones of the run that produced `data`). */
  highlight?: HighlightSpec | null;
  loadingElapsedSeconds?: number;
  totalServerCount?: number;
  totalServerCountExact?: boolean;
  hasMore?: boolean;
  isCounting?: boolean;
  countError?: string | null;
  onRetryCount?: () => void;
  /** Duration, time zone and cold-storage badge for the footer line. */
  footerMeta?: { duration?: string; zone?: string; cold?: React.ReactNode };
  timePreset?: string;
  fromDate?: string;
  toDate?: string;
  // Export is produced on the server and streamed straight as a download (it is not loaded into the browser).
  onServerExport?: (format: 'csv' | 'json' | 'pdf', columns: string[], filename: string) => Promise<void>;
  pageIndex?: number;
  pageSize?: number;
  sorting?: SortingState;
  onPageChange?: (pageIndex: number) => void;
  onPageSizeChange?: (pageSize: number) => void;
  onSortingChange?: (sorting: SortingState) => void;
  onRefresh?: () => void;
  onApplyTimePreset?: (preset: '1h' | '24h' | '7d' | '30d' | '1y' | 'custom') => void;
  onColumnOrderChange?: (newOrder: string[]) => void;
  className?: string;
  /** Left side of the toolbar (view buttons: full SQL only, grouping). */
  toolbarLeading?: React.ReactNode;
}

// For file names: transliterates Turkish characters to ASCII and turns anything other than letters/digits into '_'.
function asciiSlug(input: string): string {
  const map: Record<string, string> = { ç: 'c', Ç: 'C', ğ: 'g', Ğ: 'G', ı: 'i', İ: 'I', ö: 'o', Ö: 'O', ş: 's', Ş: 'S', ü: 'u', Ü: 'U' };
  return input
    .replace(/[çÇğĞıİöÖşŞüÜ]/g, (ch) => map[ch] || ch)
    .normalize('NFD').replace(/[\u0300-\u036f]/g, '')
    .replace(/[^A-Za-z0-9]+/g, '_')
    .replace(/^_+|_+$/g, '');
}

// '2025-01-31T14:30' / '2025-01-31 14:30:00' -> '2025-01-31_1430'
function dateStamp(v?: string): string {
  const m = (v || '').match(/(\d{4}-\d{2}-\d{2})[T ]?(\d{2}):?(\d{2})?/);
  return m ? `${m[1]}_${m[2]}${m[3] || '00'}` : '';
}

// Session report State codes (report_sessions.go) -> badge tone.
const SESSION_STATE_TONE: Record<string, 'ok' | 'info' | 'danger' | 'neutral' | 'warn'> = {
  closed: 'neutral', open: 'info', failed: 'danger', close_not_recorded: 'warn', open_not_recorded: 'warn',
};

export function ReportDataTable({
  data,
  columns: propColumns,
  reportName = 'qubesight_report',
  exportName,
  isLoading = false,
  fullSqlOnly = false,
  emptyMessage,
  highlight = null,
  loadingElapsedSeconds = 0,
  totalServerCount,
  totalServerCountExact = true,
  hasMore = false,
  isCounting = false,
  countError,
  footerMeta,
  onRetryCount,
  timePreset,
  fromDate,
  toDate,
  onServerExport,
  pageIndex = 0,
  pageSize = 250,
  sorting: propSorting,
  onPageChange,
  onPageSizeChange,
  onSortingChange: propOnSortingChange,
  onRefresh,
  onApplyTimePreset,
  onColumnOrderChange,
  className = '',
  toolbarLeading,
}: ReportDataTableProps) {
  const { t } = useI18n();
  const toast = useToast();
  const copyText = useCopyText();
  const { formatDateTime, timeZone } = useTimeZone();
  const { label: colLabelOf } = useColumnLabel();

  // Resolve time preset labels from the dictionary; for an unknown key show the raw value.
  const timePresetLabel = (preset: string): string => {
    const key = `reportsUi.table.timePresets.${preset}`;
    const translated = t(key);
    return translated === key ? preset : translated;
  };
  // Table states
  const [sorting, setSorting] = useState<SortingState>([]);
  const [columnVisibility, setColumnVisibility] = useState<VisibilityState>({});
  const [hideEmptyColumns, setHideEmptyColumns] = useState(false);
  
  // Density state with localStorage persistence (defaults to 'compact' to avoid tall row spacing)
  const [density, setDensity] = useState<'compact' | 'normal'>(() => {
    if (typeof window !== 'undefined') {
      const saved = localStorage.getItem('qubesight_table_density');
      if (saved === 'normal' || saved === 'compact') return saved;
    }
    return 'compact';
  });

  const handleSetDensity = useCallback((newDensity: 'compact' | 'normal') => {
    setDensity(newDensity);
    if (typeof window !== 'undefined') {
      try {
        localStorage.setItem('qubesight_table_density', newDensity);
      } catch {}
    }
  }, []);

  // Hover Cell Popup State (in compact view, hovering reveals full data)
  const [hoveredCell, setHoveredCell] = useState<{
    colName: string;
    displayTitle: string;
    rawValue: string;
    rect: DOMRect;
  } | null>(null);
  const [copiedHover, setCopiedHover] = useState(false);
  const hoverTimerRef = useRef<NodeJS.Timeout | null>(null);
  const leaveTimerRef = useRef<NodeJS.Timeout | null>(null);

  const handleCellMouseEnter = useCallback((tdElement: HTMLElement, colId: string, rawVal: unknown) => {
    if (leaveTimerRef.current) {
      clearTimeout(leaveTimerRef.current);
      leaveTimerRef.current = null;
    }
    if (hoverTimerRef.current) {
      clearTimeout(hoverTimerRef.current);
      hoverTimerRef.current = null;
    }

    if (rawVal === null || rawVal === undefined || rawVal === '') {
      setHoveredCell(null);
      return;
    }

    const str = String(rawVal).trim();
    if (!str || str === '—') {
      setHoveredCell(null);
      return;
    }

    // Check if cell content is overflowing or sufficiently long to warrant full preview
    const child = tdElement.firstElementChild as HTMLElement | null;
    const isOverflowing = 
      (tdElement.scrollWidth > tdElement.clientWidth + 2) ||
      (child && child.scrollWidth > child.clientWidth + 2);

    if (!isOverflowing && str.length <= 15) {
      setHoveredCell(null);
      return;
    }

    hoverTimerRef.current = setTimeout(() => {
      const rect = tdElement.getBoundingClientRect();
      const displayTitle = colLabelOf(colId);
      setCopiedHover(false);
      setHoveredCell({
        colName: colId,
        displayTitle,
        rawValue: str,
        rect,
      });
    }, 250);
  }, [colLabelOf]);

  const handleCellMouseLeave = useCallback(() => {
    if (hoverTimerRef.current) {
      clearTimeout(hoverTimerRef.current);
      hoverTimerRef.current = null;
    }
    leaveTimerRef.current = setTimeout(() => {
      setHoveredCell(null);
    }, 200);
  }, []);

  // When the report or data changes (another report selected, re-run, page changed) the open cell detail closes: its popup belonged to the previous
  // report's cell and would otherwise stay on top of the new table. Esc also closes it.
  useEffect(() => {
    if (hoverTimerRef.current) { clearTimeout(hoverTimerRef.current); hoverTimerRef.current = null; }
    if (leaveTimerRef.current) { clearTimeout(leaveTimerRef.current); leaveTimerRef.current = null; }
    setHoveredCell(null);
  }, [data, reportName, isLoading, pageIndex]);
  useEffect(() => {
    if (!hoveredCell) return;
    const onKey = (e: KeyboardEvent) => { if (e.key === 'Escape') setHoveredCell(null); };
    document.addEventListener('keydown', onKey);
    return () => document.removeEventListener('keydown', onKey);
  }, [hoveredCell]);

  const handleCopyHover = useCallback(async (text: string) => {
    if (!(await copyText(text))) return;
    setCopiedHover(true);
    setTimeout(() => setCopiedHover(false), 2000);
  }, [copyText]);

  // Show table headers toggle when data is empty
  const [showEmptyHeaders, setShowEmptyHeaders] = useState(false);

  useEffect(() => {
    setShowEmptyHeaders(false);
  }, [reportName, timePreset]);

  // Row Inspection Modal
  const [inspectedRow, setInspectedRow] = useState<Record<string, unknown> | null>(null);

  // Determine all column keys
  const columnKeys = useMemo(() => {
    const raw = (propColumns && propColumns.length > 0) ? propColumns : (data.length > 0 ? Object.keys(data[0]) : []);
    const seen = new Set<string>();
    const unique: string[] = [];
    for (const c of raw) {
      if (c && !seen.has(c)) {
        seen.add(c);
        unique.push(c);
      }
    }
    return unique;
  }, [propColumns, data]);

  // Helper to load or initialize column order with localStorage persistence
  const getInitialColumnOrder = useCallback((reportKey: string, baseKeys: string[]) => {
    const fullKeys = ['_index', ...baseKeys, '_actions'];
    if (typeof window === 'undefined') return fullKeys;
    try {
      const saved = localStorage.getItem(`qubesight_col_order_${reportKey}`);
      if (saved) {
        const parsed: string[] = JSON.parse(saved);
        if (Array.isArray(parsed) && parsed.length > 0) {
          const validSaved = parsed.filter(k => baseKeys.includes(k));
          const missing = baseKeys.filter(k => !validSaved.includes(k));
          return ['_index', ...validSaved, ...missing, '_actions'];
        }
      }
    } catch {}
    return fullKeys;
  }, []);

  const [columnOrder, setColumnOrder] = useState<string[]>(() =>
    getInitialColumnOrder(reportName, columnKeys)
  );

  // Sync columnOrder when reportName or columnKeys change
  useEffect(() => {
    setColumnOrder(getInitialColumnOrder(reportName, columnKeys));
  }, [reportName, columnKeys, getInitialColumnOrder]);

  // Column drag and drop states
  const [draggedColumnId, setDraggedColumnId] = useState<string | null>(null);
  const [dragOverColumnId, setDragOverColumnId] = useState<string | null>(null);

  // Auto horizontal scroll during column drag
  const tableContainerRef = useRef<HTMLDivElement>(null);
  const scrollVelocityRef = useRef<number>(0);
  const animFrameRef = useRef<number | null>(null);

  const startAutoScroll = useCallback(() => {
    if (animFrameRef.current !== null) return;
    const step = () => {
      if (tableContainerRef.current && scrollVelocityRef.current !== 0) {
        tableContainerRef.current.scrollLeft += scrollVelocityRef.current;
      }
      animFrameRef.current = requestAnimationFrame(step);
    };
    animFrameRef.current = requestAnimationFrame(step);
  }, []);

  const stopAutoScroll = useCallback(() => {
    if (animFrameRef.current !== null) {
      cancelAnimationFrame(animFrameRef.current);
      animFrameRef.current = null;
    }
    scrollVelocityRef.current = 0;
  }, []);

  const handleContainerDragOver = useCallback((e: React.DragEvent) => {
    if (!draggedColumnId || !tableContainerRef.current) return;
    e.preventDefault();
    e.dataTransfer.dropEffect = 'move';

    const container = tableContainerRef.current;
    const rect = container.getBoundingClientRect();
    const mouseX = e.clientX;

    const edgeThreshold = 100; // px distance from edges to trigger auto-scroll
    const maxSpeed = 24; // max scroll step per frame

    const distFromRight = rect.right - mouseX;
    const distFromLeft = mouseX - rect.left;

    if (distFromRight < edgeThreshold && distFromRight >= -60) {
      // Near or past right edge -> scroll right
      const ratio = Math.max(0.2, 1 - Math.max(0, distFromRight) / edgeThreshold);
      scrollVelocityRef.current = Math.round(ratio * maxSpeed);
      startAutoScroll();
    } else if (distFromLeft < edgeThreshold && distFromLeft >= -60) {
      // Near or past left edge -> scroll left
      const ratio = Math.max(0.2, 1 - Math.max(0, distFromLeft) / edgeThreshold);
      scrollVelocityRef.current = -Math.round(ratio * maxSpeed);
      startAutoScroll();
    } else {
      scrollVelocityRef.current = 0;
    }
  }, [draggedColumnId, startAutoScroll]);

  // Clean up auto scroll on drag end or when draggedColumnId becomes null
  useEffect(() => {
    if (!draggedColumnId) {
      stopAutoScroll();
    }
  }, [draggedColumnId, stopAutoScroll]);

  useEffect(() => {
    if (!draggedColumnId) return;
    const handleGlobalDragEnd = () => {
      setDraggedColumnId(null);
      setDragOverColumnId(null);
      stopAutoScroll();
    };
    window.addEventListener('dragend', handleGlobalDragEnd);
    window.addEventListener('drop', handleGlobalDragEnd);
    return () => {
      window.removeEventListener('dragend', handleGlobalDragEnd);
      window.removeEventListener('drop', handleGlobalDragEnd);
      stopAutoScroll();
    };
  }, [draggedColumnId, stopAutoScroll]);

  // Dismiss hover popup on table scroll or window Escape
  useEffect(() => {
    const handleDismiss = () => {
      if (hoverTimerRef.current) {
        clearTimeout(hoverTimerRef.current);
        hoverTimerRef.current = null;
      }
      setHoveredCell(null);
    };

    const container = tableContainerRef.current;
    if (container) {
      container.addEventListener('scroll', handleDismiss, { passive: true });
    }
    const handleKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') handleDismiss();
    };
    window.addEventListener('keydown', handleKeyDown);

    return () => {
      if (container) {
        container.removeEventListener('scroll', handleDismiss);
      }
      window.removeEventListener('keydown', handleKeyDown);
    };
  }, []);

  const reorderColumn = useCallback((sourceColId: string, targetColId: string) => {
    setColumnOrder((currentOrder) => {
      const order = currentOrder.length > 0
        ? [...currentOrder]
        : ['_index', ...columnKeys, '_actions'];

      const sourceIdx = order.indexOf(sourceColId);
      if (sourceIdx !== -1) {
        order.splice(sourceIdx, 1);
        const targetIdx = order.indexOf(targetColId);
        if (targetIdx !== -1) {
          order.splice(targetIdx, 0, sourceColId);
        }

        // Persist to localStorage
        try {
          localStorage.setItem(`qubesight_col_order_${reportName}`, JSON.stringify(order));
        } catch {}

        if (onColumnOrderChange) {
          const cleanOrder = order.filter(id => id !== '_index' && id !== '_actions');
          onColumnOrderChange(cleanOrder);
        }
        return [...order];
      }
      return currentOrder;
    });
  }, [columnKeys, reportName, onColumnOrderChange]);

  // Formatters
  const formatCellValue = (val: unknown, colName: string) => {
    if (val === null || val === undefined || val === '') return '—';
    const str = String(val);

    const lower = colName.toLowerCase();

    // Succeeded / Status badges
    if (lower === 'succeeded' || lower === 'login succeeded' || lower === 'login_succeeded') {
      const isSuccess = str === '1' || str.toLowerCase() === 'true' || str.toLowerCase() === 'success';
      const isFail = str === '0' || str.toLowerCase() === 'false' || str.toLowerCase() === 'failed';
      if (isSuccess) {
        return <StatusBadge tone={statusTone('success')} label={t('reportsUi.table.statusSuccess')} />;
      }
      if (isFail) {
        return <StatusBadge tone={statusTone('failed')} label={t('reportsUi.table.statusFail')} />;
      }
    }

    // Session report (one row per session): State column. Codes come from the server; text in the interface language.
    if (lower === 'state' && SESSION_STATE_TONE[str]) {
      return <StatusBadge tone={SESSION_STATE_TONE[str]} label={t(`reportsUi.table.sessionState.${str}`)} testId={`session-state-${str}`} />;
    }

    // SQL formatting (single line preview in compact, multiline in normal)
    if (lower.includes('sql') && !lower.includes('verb') && !lower.includes('hash') && !lower.includes('protocol')) {
      if (density === 'compact') {
        return (
          <span className="font-mono text-xs text-foreground truncate max-w-[280px] xl:max-w-[420px] block select-text">
            <HitText text={str} col={toCleanColumnKey(colName)} spec={highlight} />
          </span>
        );
      }
      return (
        <span className="font-mono text-xs text-foreground block select-text whitespace-pre-wrap break-words max-h-48 overflow-y-auto custom-scrollbar">
          <HitText text={str} col={toCleanColumnKey(colName)} spec={highlight} />
        </span>
      );
    }

    // IP addresses
    const isIpCol = /\bip\b|_ip|client_ip|server_ip|sender_ip/.test(lower) && !lower.includes('desc') && !lower.includes('receipt');
    if (isIpCol) {
      return (
        <span className="font-mono text-xs text-foreground whitespace-nowrap">
          <HitText text={str} col={toCleanColumnKey(colName)} spec={highlight} />
        </span>
      );
    }

    // Timestamps
    if (!lower.includes('ms') && !lower.includes('mills') && !lower.includes('count') && !lower.includes('length') &&
        (lower.includes('time') || lower.includes('date') || lower.includes('start') || lower.includes('end'))) {
      try {
        const d = parseServerDate(str);
        if (!isNaN(d.getTime()) && str.length >= 10) {
          // Values carrying a time zone (Z / +03:00) are converted to the zone in Settings. Values without a zone
          // are shown as is: the backend already produces event time in the Settings zone;
          // zoneless local times such as session start/end are not converted.
          const hasZone = /(?:Z|[+-]\d{2}:?\d{2})$/i.test(str.trim());
          const isEventTime = lower.includes('timestamp');
          return (
            <span className="font-mono text-xs text-foreground whitespace-nowrap" title={isEventTime || hasZone ? timeZone : undefined}>
              {hasZone ? formatDateTime(str) : str}
            </span>
          );
        }
      } catch {
        // fallback to str
      }
    }

    // Numbers / Counts
    if (typeof val === 'number') {
      return <span className="font-mono text-xs text-foreground font-medium whitespace-nowrap">{fmtNum(val)}</span>;
    }

    if (density === 'compact') {
      return (
        <span className="text-sm text-foreground select-text truncate block max-w-[260px] xl:max-w-[380px]">
          <HitText text={str} col={toCleanColumnKey(colName)} spec={highlight} />
        </span>
      );
    }

    return <span className="text-sm text-foreground select-text whitespace-pre-wrap break-words"><HitText text={str} col={toCleanColumnKey(colName)} spec={highlight} /></span>;
  };

  // Resilient Row Value Lookup: matches raw key, canonical key, label, or normalized key
  const getRowValue = useCallback((row: Record<string, unknown>, colKey: string): unknown => {
    if (!row) return undefined;
    if (row[colKey] !== undefined) return row[colKey];

    // Try clean key (e.g. "Session ID" -> "session_id")
    const clean = toCleanColumnKey(colKey);
    if (row[clean] !== undefined) return row[clean];

    // Try label (e.g. "session_id" -> "Session ID")
    const label = KEY_TO_LABEL_MAP[clean] || KEY_TO_LABEL_MAP[colKey];
    if (label && row[label] !== undefined) return row[label];

    // Case-insensitive / normalized match across all keys in row
    const targetNorm = colKey.toLowerCase().replace(/[\s\-_()]+/g, '');
    for (const [k, v] of Object.entries(row)) {
      const kNorm = k.toLowerCase().replace(/[\s\-_()]+/g, '');
      if (kNorm === targetNorm) return v;
    }

    return undefined;
  }, []);

  // Where the search matched when the table does not show it: a searched column that is hidden, or a hit far inside a long cell that the single-line
  // view cuts off. Only what is already in the row payload can be named; a column the report does not return at all is invisible to the client.
  const matchHint = (row: Record<string, unknown>, tbl: { getAllLeafColumns: () => { id: string; getIsVisible: () => boolean }[] }): string | null => {
    if (!highlight?.search) return null;
    const visible = new Set(tbl.getAllLeafColumns().filter((c) => c.getIsVisible()).map((c) => toCleanColumnKey(c.id)));
    const notes: string[] = [];
    for (const col of searchColumns(highlight.search.kind)) {
      const raw = columnKeys.map((k) => ({ k, c: toCleanColumnKey(k) })).find((x) => x.c === col);
      if (!raw) continue;
      const v = getRowValue(row, raw.k);
      const segs = v == null ? null : highlightCell(highlight, col, String(v));
      if (!segs) continue;
      const hidden = !visible.has(col);
      const cut = density === 'compact' && firstHitOffset(segs) > 60;
      if (hidden || cut) notes.push(`${colLabelOf(raw.k)}: ${snippetAround(segs)}`);
    }
    return notes.length ? t('reportsUi.table.matchIn', { list: notes.join(' | ') }) : null;
  };

  const emptyColumnIds = useMemo(() => {
    if (data.length === 0) return new Set<string>();
    return new Set(columnKeys.filter((key) => data.every((row) => {
      const value = getRowValue(row, key);
      return value == null || (typeof value === 'string' && value.trim() === '');
    })));
  }, [data, columnKeys, getRowValue]);

  // Keep automatic hiding separate so disabling it restores manual choices.
  const effectiveColumnVisibility = useMemo(() => {
    if (!hideEmptyColumns) return columnVisibility;
    const visibility = { ...columnVisibility };
    emptyColumnIds.forEach((id) => { visibility[id] = false; });
    return visibility;
  }, [columnVisibility, hideEmptyColumns, emptyColumnIds]);

  // Build TanStack Column Definitions
  const columns = useMemo<ColumnDef<Record<string, unknown>>[]>(() => {
    const list: ColumnDef<Record<string, unknown>>[] = [];

    // 1. Index / Row Number Column
    list.push({
      id: '_index',
      header: () => <span className="text-center block w-8 text-muted">#</span>,
      cell: ({ row, table }) => {
        const { pageIndex, pageSize } = table.getState().pagination;
        const index = pageIndex * pageSize + row.index + 1;
        return (
          <span className="text-center block w-8 font-mono text-xs text-muted select-none">
            {index}
          </span>
        );
      },
      enableSorting: false,
      enableHiding: false,
      size: 48,
    });

    // 2. Data Columns
    columnKeys.forEach((colKey) => {
      // The display time zone is stated once for the report (Last run tile) and as each time cell's tooltip, not in every header.
      const displayTitle = colLabelOf(colKey);
      list.push({
        id: colKey,
        accessorFn: (row: Record<string, unknown>) => getRowValue(row, colKey),
        header: ({ column }) => <DataTableColumnHeader column={column} title={displayTitle} />,
        cell: ({ getValue, row }) => {
          const cell = formatCellValue(getValue(), colKey);
          const dKind = derivedKindFor(row.original as Record<string, unknown>, colLabelOf(colKey));
          if (!dKind) return cell;
          const dKeys = derivedLabelKeys(dKind);
          return (
            <span className="inline-flex items-center gap-1.5" data-testid="derived-cell">
              {cell}
              <span
                className="text-xs font-medium text-warning whitespace-nowrap"
                title={t(dKeys.title)}
              >
                {t(dKeys.label)}
              </span>
            </span>
          );
        },
        enableSorting: true,
        enableHiding: true,
      });
    });

    // 3. Actions / Inspect Column
    list.push({
      id: '_actions',
      header: () => <span className="text-center block w-14 text-muted">{t('reportsUi.table.inspectColumnHeader')}</span>,
      cell: ({ row, table }) => (
        <div className="flex items-center justify-center gap-0.5 w-14">
          {matchHint(row.original as Record<string, unknown>, table) && (
            <span className="text-warning" title={matchHint(row.original as Record<string, unknown>, table) ?? undefined} data-testid="report-match-hint">
              <SearchIcon className="w-3 h-3" aria-hidden="true" />
            </span>
          )}
          <button
            type="button"
            onClick={(e) => {
              e.stopPropagation();
              setInspectedRow(row.original);
            }}
            className="p-1.5 rounded-md text-muted hover:text-foreground hover:bg-surface-3 transition cursor-pointer"
            title={t('reportsUi.table.inspectRowTitle')}
            aria-label={t('reportsUi.table.inspectRowTitle')}
          >
            <Eye className="w-3.5 h-3.5" />
          </button>
        </div>
      ),
      enableSorting: false,
      enableHiding: false,
      size: 60,
    });

    return list;
    // formatCellValue is a new function on every render; its inputs (density, language, time zone formatter, column label) are listed as dependencies.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [columnKeys, density, t, formatDateTime, timeZone, colLabelOf, highlight]);

  // Initialize TanStack Table instance
  const isServerPagination = typeof onPageChange === 'function';
  const effectivePageIndex = isServerPagination ? pageIndex : undefined;
  const effectivePageSize = isServerPagination ? pageSize : undefined;
  const totalPages = isServerPagination
    ? (totalServerCountExact && typeof totalServerCount === 'number'
        ? Math.max(1, Math.ceil(totalServerCount / (effectivePageSize || 250)))
        : -1)
    : undefined;

  const isServerSorting = typeof propOnSortingChange === 'function';
  const effectiveSorting = isServerSorting ? (propSorting ?? []) : sorting;

  const table = useReactTable({
    data,
    columns,
    state: {
      sorting: effectiveSorting,
      columnVisibility: effectiveColumnVisibility,
      columnOrder,
      ...(isServerPagination
        ? {
            pagination: {
              pageIndex: effectivePageIndex!,
              pageSize: effectivePageSize!,
            },
          }
        : {}),
    },
    manualPagination: isServerPagination,
    manualSorting: isServerSorting,
    pageCount: totalPages,
    onPaginationChange: (updater) => {
      if (isServerPagination) {
        const currentPagination = {
          pageIndex: effectivePageIndex!,
          pageSize: effectivePageSize!,
        };
        const nextPagination =
          typeof updater === 'function' ? updater(currentPagination) : updater;

        if (nextPagination.pageSize !== effectivePageSize && onPageSizeChange) {
          onPageSizeChange(nextPagination.pageSize);
        } else if (nextPagination.pageIndex !== effectivePageIndex && onPageChange) {
          onPageChange(nextPagination.pageIndex);
        }
      }
    },
    onSortingChange: (updater) => {
      const nextSorting = typeof updater === 'function' ? updater(effectiveSorting) : updater;
      if (isServerSorting) {
        propOnSortingChange(nextSorting);
      } else {
        setSorting(nextSorting);
      }
    },
    onColumnVisibilityChange: setColumnVisibility,
    onColumnOrderChange: setColumnOrder,
    getCoreRowModel: getCoreRowModel(),
    getSortedRowModel: isServerSorting ? undefined : getSortedRowModel(),
    getPaginationRowModel: getPaginationRowModel(),
    initialState: {
      pagination: {
        pageSize: 250,
      },
    },
  });

  // Export: the confirmation dialog shows the estimated rows and size; on confirm the server streams the file.
  const [pendingExport, setPendingExport] = useState<{
    format: 'csv' | 'json' | 'pdf'; filename: string; rows: number; cols: number; estBytes: number; columns: string[];
  } | null>(null);
  const [exportStarting, setExportStarting] = useState(false);

  const prepareExport = useCallback((format: 'csv' | 'json' | 'pdf') => {
    const visibleCols = table
      .getVisibleLeafColumns()
      .filter((c) => c.id !== '_index' && c.id !== '_actions');
    const from = dateStamp(fromDate);
    const to = dateStamp(toDate);
    const range = from && to ? `${from}__${to}` : from || to || (timePreset ? asciiSlug(timePreset) : '');
    const base = [asciiSlug(exportName || reportName || 'rapor') || 'rapor', range].filter(Boolean).join('_');

    // Estimated size: average row size of the loaded page x total rows.
    const loadedRows = table.getPrePaginationRowModel().rows;
    const sample = loadedRows.slice(0, 500);
    let sampleBytes = 0;
    sample.forEach((r) => {
      visibleCols.forEach((c) => {
        const v = r.getValue(c.id);
        sampleBytes += (v === null || v === undefined ? 0 : String(v).length) + 3;
      });
    });
    const avg = sample.length > 0 ? sampleBytes / sample.length : 0;
    // A PDF is a readable table: at most 2,000 rows and 12 columns (server limit); use CSV for everything.
    const totalRows = format === 'pdf' ? Math.min(Math.max(totalServerCount ?? 0, loadedRows.length), 2000) : Math.max(totalServerCount ?? 0, loadedRows.length);
    const overhead = format === 'json' ? 1.6 : format === 'pdf' ? 0.5 : 1;
    setPendingExport({
      format, filename: `${base}.${format}`, rows: totalRows, cols: format === 'pdf' ? Math.min(visibleCols.length, 12) : visibleCols.length,
      estBytes: Math.round(avg * totalRows * overhead), columns: visibleCols.map((c) => c.id),
    });
  }, [table, reportName, exportName, fromDate, toDate, timePreset, totalServerCount]);

  const handleExportCSV = useCallback(() => prepareExport('csv'), [prepareExport]);
  const handleExportJSON = useCallback(() => prepareExport('json'), [prepareExport]);
  const handleExportPDF = useCallback(() => prepareExport('pdf'), [prepareExport]);

  const confirmExport = async () => {
    if (!pendingExport || !onServerExport) return;
    setExportStarting(true);
    try {
      await onServerExport(pendingExport.format, pendingExport.columns, pendingExport.filename.replace(/\.(csv|json|pdf)$/, ''));
      setPendingExport(null);
    } catch (e) {
      toast(String((e as Error)?.message || e), 'error');
    } finally {
      setExportStarting(false);
    }
  };

  const cellPadding = density === 'compact' ? 'px-3 py-1.5' : 'px-3 py-2.5';

  return (
    <div className={`flex flex-col min-h-0 flex-1 h-full ${className}`}>
      <Modal
        open={!!pendingExport}
        onClose={() => setPendingExport(null)}
        dismissible={!exportStarting}
        testId="report-export-confirm"
        title={t('reportsUi.toolbar.exportConfirmTitle')}
        footer={(
          <>
            <button type="button" disabled={exportStarting} onClick={() => setPendingExport(null)} className="h-8 rounded-md border border-border-strong px-3 text-sm text-foreground hover:bg-surface-2 cursor-pointer disabled:opacity-50">{t('reportsUi.toolbar.exportCancelBtn')}</button>
            <button type="button" data-autofocus disabled={exportStarting || !onServerExport} onClick={confirmExport} className="h-8 rounded-md bg-primary px-3 text-sm font-medium text-primary-foreground hover:bg-primary-hover cursor-pointer disabled:opacity-50">{t('reportsUi.toolbar.exportConfirmBtn')}</button>
          </>
        )}
      >
        {pendingExport && (
          <>
            <p className="text-sm text-muted">
              {t('reportsUi.toolbar.exportConfirmBody', { rows: fmtNum(pendingExport.rows), cols: pendingExport.cols, format: pendingExport.format.toUpperCase() })}
            </p>
            <div className="border-t border-border pt-3 text-xs">
              <span className="text-muted">{t('reportsUi.toolbar.exportFileSize')}: </span>
              <span className="font-medium text-foreground">~{fmtBytes(pendingExport.estBytes)}</span>
              <div className="mt-0.5 truncate font-mono text-xs text-muted">{pendingExport.filename}</div>
            </div>
            {pendingExport.format === 'pdf'
              ? <p className="text-xs text-muted">{t('reportsUi.toolbar.exportPdfNote')}</p>
              : <p className="inline-flex items-center gap-1 text-xs text-muted">{t('reportsUi.toolbar.exportStreamTitle')} <InfoHint text={t('reportsUi.toolbar.exportStreamNote')} /></p>}
          </>
        )}
      </Modal>
      {/* 1. Toolbar: column view and export. Export only streams server-side; if the page did not pass onServerExport
          (e.g. no 'reports:export' permission) the button is hidden. */}
      <DataTableToolbar
        leading={toolbarLeading}
        table={table}
        onExportCSV={onServerExport ? handleExportCSV : undefined}
        onExportJSON={onServerExport ? handleExportJSON : undefined}
        onExportPDF={onServerExport ? handleExportPDF : undefined}
        density={density}
        setDensity={handleSetDensity}
        hideEmptyColumns={hideEmptyColumns}
        setHideEmptyColumns={setHideEmptyColumns}
        emptyColumnIds={emptyColumnIds}
      />

      {/* 2. Main table container */}
      <div
        ref={tableContainerRef}
        onDragOver={handleContainerDragOver}
        onDragLeave={() => {
          scrollVelocityRef.current = 0;
        }}
        className="flex-1 overflow-auto bg-surface custom-scrollbar relative min-h-0 flex flex-col"
      >
        {isLoading && (
          <div className="absolute inset-0 bg-background/60 z-20 flex items-center justify-center">
            <div className="flex items-center gap-2 px-4 py-2 rounded-md bg-surface border border-border shadow-overlay">
              <CubeLoader className="w-4 h-4 animate-spin text-primary" />
              <span className="text-sm font-medium text-foreground">{t('reportsUi.table.loading', { seconds: loadingElapsedSeconds })}</span>
            </div>
          </div>
        )}

        {fullSqlOnly && data.length === 0 && !isLoading ? (
          <div className="flex flex-1 flex-col items-center justify-center gap-2 px-6 text-center text-muted">
            <p className="text-sm font-medium text-foreground">{t('reportsUi.table.pageFilterEmptyTitle')}</p>
            <p className="max-w-md text-sm">{t('reportsUi.table.pageFilterEmptyDesc')}</p>
          </div>
        ) : data.length === 0 && !isLoading && !showEmptyHeaders ? (
          <div className="flex-1 flex flex-col items-center justify-center py-16 px-6 text-center select-none animate-in fade-in duration-200">
            <p className="text-sm font-medium text-warning mb-1">{t('reportsUi.table.noResultsBadge')}</p>

            <h3 className="text-base font-medium text-foreground mb-1.5">
              {timePreset && TIME_PRESET_KEYS.includes(timePreset as (typeof TIME_PRESET_KEYS)[number])
                ? t('reportsUi.table.noRecordsInPreset', { preset: timePresetLabel(timePreset) })
                : t('reportsUi.table.noRecordsInTimeRange')}
            </h3>

            <p className="text-sm text-muted max-w-lg mb-5 leading-relaxed">
              {emptyMessage ? emptyMessage : (<>
                <strong className="text-foreground font-medium">{reportName}</strong>
                {t('reportsUi.table.emptyDescBefore')}
                {t('reportsUi.table.emptyDescAfter')}
              </>)}
            </p>

            {/* Quick Action Buttons */}
            <div className="flex items-center gap-2.5 flex-wrap justify-center mb-3">
              {onApplyTimePreset && timePreset === '1h' && (
                <button
                  type="button"
                  onClick={() => onApplyTimePreset('24h')}
                  className="h-8 px-3 border border-border-strong hover:bg-surface-2 text-foreground font-medium text-sm rounded-md flex items-center gap-1.5 cursor-pointer transition-colors"
                >
                  <Clock className="w-3.5 h-3.5" />
                  <span>{t('reportsUi.table.queryLast24h')}</span>
                </button>
              )}
              {onApplyTimePreset && (timePreset === '1h' || timePreset === '24h') && (
                <button
                  type="button"
                  onClick={() => onApplyTimePreset('7d')}
                  className="h-8 px-3 border border-border-strong hover:bg-surface-2 text-foreground font-medium text-sm rounded-md flex items-center gap-1.5 cursor-pointer transition-colors"
                >
                  <Calendar className="w-3.5 h-3.5 text-muted" />
                  <span>{t('reportsUi.table.queryLast7d')}</span>
                </button>
              )}
              {/* For an empty result the widest preset range is the last year; older data is reached through a "Custom" range. */}
              {onApplyTimePreset && timePreset !== '1y' && timePreset !== 'custom' && (
                <button
                  type="button"
                  onClick={() => onApplyTimePreset('1y')}
                  className="h-8 px-3 border border-border-strong hover:bg-surface-2 text-foreground text-sm rounded-md flex items-center gap-1.5 cursor-pointer transition-colors"
                >
                  <span>{t('reportsUi.table.queryLast1y')}</span>
                </button>
              )}
              {onRefresh && (
                <button
                  type="button"
                  onClick={onRefresh}
                  className="h-8 px-3 border border-border-strong hover:bg-surface-2 text-foreground text-sm rounded-md flex items-center gap-1.5 cursor-pointer transition-colors"
                >
                  <RefreshCw className="w-3.5 h-3.5 text-muted" />
                  <span>{t('reportsUi.table.retry')}</span>
                </button>
              )}
            </div>

            {/* Toggle show headers */}
            {columnKeys.length > 0 && (
              <button
                type="button"
                onClick={() => setShowEmptyHeaders(true)}
                className="text-xs text-muted hover:text-foreground underline transition-colors cursor-pointer mt-1"
              >
                {t('reportsUi.table.showEmptyHeaders')}
              </button>
            )}
          </div>
        ) : (
          <table className="w-full text-left text-sm border-collapse">
            {/* Table Header */}
            <thead className="bg-surface-2 text-muted text-xs sticky top-0 z-10 border-b border-border">
              {table.getHeaderGroups().map((headerGroup) => (
                <tr key={headerGroup.id}>
                  {headerGroup.headers.map((header) => {
                    const colId = header.column.id;
                    const isDataCol = colId !== '_index' && colId !== '_actions';
                    const isDroppableTarget = colId !== '_index' && Boolean(draggedColumnId) && draggedColumnId !== colId;
                    const isDraggingThis = draggedColumnId === colId;
                    const isOverThis = dragOverColumnId === colId && draggedColumnId !== colId;

                    return (
                      <th
                        key={header.id}
                        draggable={isDataCol}
                        onDragStart={(e) => {
                          if (!isDataCol) return;
                          e.dataTransfer.setData('text/plain', colId);
                          e.dataTransfer.effectAllowed = 'move';
                          setDraggedColumnId(colId);
                        }}
                        onDragOver={(e) => {
                          handleContainerDragOver(e);
                          if (!isDroppableTarget) return;
                          e.preventDefault();
                          e.dataTransfer.dropEffect = 'move';
                          if (dragOverColumnId !== colId) {
                            setDragOverColumnId(colId);
                          }
                        }}
                        onDragLeave={() => {
                          if (dragOverColumnId === colId) {
                            setDragOverColumnId(null);
                          }
                        }}
                        onDrop={(e) => {
                          if (!isDroppableTarget) return;
                          e.preventDefault();
                          const sourceId = draggedColumnId || e.dataTransfer.getData('text/plain');
                          if (sourceId && sourceId !== colId) {
                            reorderColumn(sourceId, colId);
                          }
                          setDraggedColumnId(null);
                          setDragOverColumnId(null);
                          stopAutoScroll();
                        }}
                        onDragEnd={() => {
                          setDraggedColumnId(null);
                          setDragOverColumnId(null);
                          stopAutoScroll();
                        }}
                        style={{ width: header.getSize() !== 150 ? header.getSize() : undefined }}
                        className={`px-3 py-2 whitespace-nowrap select-none transition-colors ${
                          isDataCol ? 'cursor-grab active:cursor-grabbing hover:bg-surface-3' : ''
                        } ${
                          isDraggingThis ? 'table-col-dragging' : ''
                        } ${
                          isOverThis ? 'table-col-dragover' : ''
                        }`}
                        title={isDataCol ? t('reportsUi.table.dragToReorder') : undefined}
                      >
                        {header.isPlaceholder
                          ? null
                          : flexRender(header.column.columnDef.header, header.getContext())}
                      </th>
                    );
                  })}
                </tr>
              ))}
            </thead>

            {/* Table Body */}
            <tbody>
              {table.getRowModel().rows.length > 0 ? (
                table.getRowModel().rows.map((row, index) => (
                  <tr
                    key={row.id}
                    onClick={() => setInspectedRow(row.original)}
                    className={`transition-colors cursor-pointer group ${
                      index % 2 === 1 ? 'table-row-odd' : 'table-row-even'
                    }`}
                  >
                    {row.getVisibleCells().map((cell) => {
                      const colId = cell.column.id;
                      const isDraggingCol = draggedColumnId === colId;
                      const isOverCol = dragOverColumnId === colId && draggedColumnId !== colId;
                      const isSpecialCol = colId === '_index' || colId === '_actions';

                      return (
                        <td
                          key={cell.id}
                          onMouseEnter={(e) => {
                            if (density === 'compact' && !isSpecialCol) {
                              handleCellMouseEnter(e.currentTarget, colId, cell.getValue());
                            }
                          }}
                          onMouseLeave={() => {
                            if (density === 'compact') {
                              handleCellMouseLeave();
                            }
                          }}
                          className={`${cellPadding} align-top transition-colors ${
                            density === 'compact' ? 'whitespace-nowrap overflow-hidden max-w-[320px] xl:max-w-[480px]' : ''
                          } ${
                            isDraggingCol ? 'table-col-dragging' : ''
                          } ${
                            isOverCol ? 'table-col-dragover' : ''
                          }`}
                        >
                          {flexRender(cell.column.columnDef.cell, cell.getContext())}
                        </td>
                      );
                    })}
                  </tr>
                ))
              ) : (
                <tr>
                  <td
                    colSpan={table.getVisibleLeafColumns().length || columns.length}
                    className="p-0 border-0"
                  >
                    <div className="sticky left-0 w-full min-w-[280px] max-w-full flex flex-col items-center justify-center py-16 px-4 text-center select-none">
                      <p className="text-sm font-medium text-foreground">
                        {t('reportsUi.table.noRecordsTitle')}
                      </p>
                      <p className="text-sm text-muted max-w-sm mt-0.5 mb-3">
                        {emptyMessage || t('reportsUi.table.noRecordsDesc')}
                      </p>
                      {showEmptyHeaders && (
                          <button
                            type="button"
                            onClick={() => setShowEmptyHeaders(false)}
                            className="h-8 px-3 border border-border-strong hover:bg-surface-2 text-sm rounded-md text-foreground cursor-pointer"
                          >
                            {t('reportsUi.table.backToSummary')}
                          </button>
                      )}
                    </div>
                  </td>
                </tr>
              )}
            </tbody>
          </table>
        )}
      </div>

      {/* 3. Pagination bar */}
      <DataTablePagination table={table} totalServerCount={totalServerCount} totalServerCountExact={totalServerCountExact} hasMore={hasMore} isLoading={isLoading} isCounting={isCounting} countError={countError} onRetryCount={onRetryCount} meta={footerMeta} />

      {/* 4. Row detail inspector (modal) */}
      <DataTableRowInspector
        row={inspectedRow}
        onClose={() => setInspectedRow(null)}
        highlight={highlight}
        title={t('reportsUi.table.rowDetailTitle', { report: reportName })}
      />

      {/* 5. Cell detail popover in compact view (floating portal) */}
      {hoveredCell && typeof document !== 'undefined' && createPortal(
        (() => {
          const { rect, displayTitle, rawValue } = hoveredCell;
          const isBelow = rect.bottom + 260 < window.innerHeight;
          const top = isBelow ? rect.bottom + 6 : Math.max(12, rect.top - 240);
          const left = Math.max(12, Math.min(rect.left, window.innerWidth - 440));
          const isCode = hoveredCell.colName.toLowerCase().includes('sql') || 
                         hoveredCell.colName.toLowerCase().includes('payload') ||
                         rawValue.includes('{') || rawValue.includes('SELECT') || rawValue.includes('INSERT');

          return (
            <div
              style={{
                position: 'fixed',
                top: `${top}px`,
                left: `${left}px`,
              }}
              onMouseEnter={() => {
                if (leaveTimerRef.current) {
                  clearTimeout(leaveTimerRef.current);
                  leaveTimerRef.current = null;
                }
              }}
              onMouseLeave={() => {
                setHoveredCell(null);
              }}
              className="z-popover w-[420px] max-w-[calc(100vw-24px)] bg-surface border border-border rounded-lg shadow-overlay p-3 flex flex-col gap-2 pointer-events-auto"
            >
              {/* Title and buttons */}
              <div className="flex items-center justify-between pb-2 border-b border-border">
                <div className="flex items-center gap-2 min-w-0">
                  <span className="text-sm font-medium text-foreground truncate">
                    {displayTitle}
                  </span>
                  <span className="text-xs font-mono text-muted tabular-nums">
                    {t('reportsUi.table.charCount', { count: rawValue.length })}
                  </span>
                </div>
                <div className="flex items-center gap-1">
                  <button
                    type="button"
                    onClick={(e) => {
                      e.stopPropagation();
                      handleCopyHover(rawValue);
                    }}
                    className="flex items-center gap-1 px-2 h-7 rounded-md text-xs font-medium hover:bg-surface-2 text-foreground transition cursor-pointer"
                    title={t('reportsUi.table.copy')}
                  >
                    {copiedHover ? (
                      <>
                        <Check className="w-3 h-3 text-success" />
                        <span className="text-success text-xs">{t('reportsUi.table.copied')}</span>
                      </>
                    ) : (
                      <>
                        <Copy className="w-3 h-3 text-muted" />
                        <span className="text-muted text-xs">{t('reportsUi.table.copy')}</span>
                      </>
                    )}
                  </button>
                  <button
                    type="button"
                    onClick={(e) => {
                      e.stopPropagation();
                      setHoveredCell(null);
                    }}
                    className="p-1 rounded-md text-muted hover:text-foreground hover:bg-surface-2 transition cursor-pointer"
                    title={t('reportsUi.table.close')}
                    aria-label={t('reportsUi.table.close')}
                  >
                    <X className="w-3 h-3" />
                  </button>
                </div>
              </div>

              {/* Full data view */}
              <div className="max-h-[280px] overflow-y-auto custom-scrollbar select-text pr-1">
                <p
                  className={`text-sm text-foreground leading-relaxed break-words whitespace-pre-wrap ${
                    isCode ? 'font-mono text-xs bg-surface-2 p-2 rounded-md' : ''
                  }`}
                >
                  {rawValue}
                </p>
              </div>
            </div>
          );
        })(),
        document.body
      )}
    </div>
  );
}
