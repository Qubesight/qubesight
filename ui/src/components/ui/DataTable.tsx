// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useRef, useState } from 'react';
import { ChevronDown, ChevronLeft, ChevronRight } from 'lucide-react';
import EmptyState from './EmptyState';
import { useI18n } from '@/i18n';
import { fmtNum } from '@/lib/format';
import { useWholeRowScroller } from '@/lib/useWholeRowFit';

export interface Column<T> {
  key: string;
  header: React.ReactNode;
  /** `ctx` tells a grouped table whether the row is a group summary or a member, so a column can show less inside a group. */
  render?: (row: T, ctx: RowContext) => React.ReactNode;
  className?: string;
  headerClassName?: string;
}

export interface RowContext {
  /** 'summary': the synthetic row standing for a collapsed group; 'member': a row shown inside an expanded group. */
  group?: 'summary' | 'member';
  /** Number of rows in the group (summary rows only). */
  size?: number;
}

export interface GroupBy<T> {
  /** Rows with the same key form one group. The first row of a group (in `rows` order) represents it: sort newest first so it is the latest. */
  key: (row: T) => string;
  /** Smallest group that collapses (default 2). */
  minSize?: number;
  /** Groups start expanded (default false: collapsed, showing the representative row and the count). */
  defaultOpen?: boolean;
  /**
   * Builds the row that stands for the whole group (e.g. worst severity, summed counts). With it the group row is synthetic: it
   * toggles the group instead of opening a row, and expanding shows every member. Without it the first member represents the group.
   */
  summary?: (rows: T[]) => T;
}

export interface DataTableProps<T> {
  columns: Column<T>[];
  rows: T[];
  rowKey: (row: T, index: number) => React.Key;
  emptyTitle?: string;
  emptyDescription?: string;
  emptyIcon?: React.ElementType;
  emptyAction?: React.ReactNode;
  /** Client-side paging; without it the table is one page. With `groupBy` a page counts groups, not rows. */
  pageSize?: number;
  /** Row selection; adds a checkbox column first. */
  selectable?: {
    isSelected: (row: T) => boolean;
    onToggleRow: (row: T) => void;
    allSelected: boolean;
    onToggleAll: () => void;
    /** A row that cannot be selected (its checkbox is disabled). */
    isDisabled?: (row: T) => boolean;
  };
  /** The row opens something: the row gets hover, a trailing chevron, focus and Enter to open. */
  onRowClick?: (row: T) => void;
  /** Accessible name of a clickable row (e.g. the row's name). */
  rowLabel?: (row: T) => string;
  /** Trailing actions cell (usually RowActions); its clicks do not open the row. */
  rowActions?: (row: T) => React.ReactNode;
  /** Right-click on a row (e.g. the same menu as `rowActions` at the pointer); the browser menu is suppressed only when given. */
  onRowContextMenu?: (e: React.MouseEvent, row: T) => void;
  /** Collapse repeating rows (count + expand). */
  groupBy?: GroupBy<T>;
  /**
   * Inline detail under a row (expand in place): `open(row)` says whether it is shown, `render(row)` draws it across the full width.
   * The caller toggles it from `onRowClick`; the row then carries aria-expanded and its chevron points down while open.
   */
  rowDetail?: { open: (row: T) => boolean; render: (row: T) => React.ReactNode };
  rowClassName?: (row: T) => string;
  /** Master/detail lists: the row whose detail is shown (aria-current + selected tint). */
  rowCurrent?: (row: T) => boolean;
  /** DOM id of a body row, so a deep link can scroll that row into view. */
  rowId?: (row: T) => string | undefined;
  /** data-testid of every body row, or a function of the row (keeps per-row test ids such as `item-<id>`). */
  rowTestId?: string | ((row: T) => string);
  testId?: string;
  ariaLabel?: string;
  stickyHeader?: boolean;
  dense?: boolean;
  /** Opt-in alternating row background (odd rows tinted); selected, current and hovered rows keep their own, stronger colours. */
  zebra?: boolean;
  /** Opt-in: cells align to the top of the row (for rows whose cells wrap onto several lines). */
  alignTop?: boolean;
  className?: string;
}

interface Unit<T> {
  key: string;
  rows: T[];
}

export default function DataTable<T>({
  columns,
  rows,
  rowKey,
  emptyTitle,
  emptyDescription,
  emptyIcon,
  emptyAction,
  pageSize,
  selectable,
  onRowClick,
  rowLabel,
  rowActions,
  onRowContextMenu,
  groupBy,
  rowDetail,
  rowClassName,
  rowCurrent,
  rowId,
  rowTestId,
  testId,
  ariaLabel,
  stickyHeader = false,
  dense = false,
  zebra = false,
  alignTop = false,
  className = '',
}: DataTableProps<T>) {
  const { t } = useI18n();
  const [page, setPage] = useState(0);
  const [toggled, setToggled] = useState<Set<string>>(new Set());
  // A card body that scrolls this table ends on a whole row (no half row at the bottom edge in the fit layout).
  const rootRef = useRef<HTMLDivElement>(null);
  useWholeRowScroller(rootRef, [rows, page, toggled]);
  const resolvedEmptyTitle = emptyTitle ?? t('miscUi.dataTable.noRecords');

  if (rows.length === 0) {
    return <EmptyState title={resolvedEmptyTitle} description={emptyDescription} icon={emptyIcon} action={emptyAction} />;
  }

  // Display units: one per row, or one per group (first appearance order).
  let units: Unit<T>[];
  if (groupBy) {
    const byKey = new Map<string, Unit<T>>();
    units = [];
    for (const r of rows) {
      const k = groupBy.key(r);
      let u = byKey.get(k);
      if (!u) {
        u = { key: k, rows: [] };
        byKey.set(k, u);
        units.push(u);
      }
      u.rows.push(r);
    }
  } else {
    units = rows.map((r, i) => ({ key: String(i), rows: [r] }));
  }
  const minSize = groupBy?.minSize ?? 2;
  const isOpen = (k: string) => (groupBy?.defaultOpen ? !toggled.has(k) : toggled.has(k));
  const flip = (k: string) =>
    setToggled((s) => {
      const n = new Set(s);
      if (n.has(k)) n.delete(k);
      else n.add(k);
      return n;
    });

  const totalPages = pageSize ? Math.ceil(units.length / pageSize) : 1;
  const safePage = Math.min(page, totalPages - 1);
  const visible = pageSize ? units.slice(safePage * pageSize, (safePage + 1) * pageSize) : units;
  const cellPad = dense ? 'px-3 py-1.5' : 'px-3 py-2';

  // The group column only takes room when this page has a collapsible group.
  const groupCol = !!groupBy && visible.some((u) => u.rows.length >= minSize);
  const summarize = groupBy?.summary;
  const span = (selectable ? 1 : 0) + (groupCol ? 1 : 0) + columns.length + (rowActions ? 1 : 0) + (onRowClick ? 1 : 0);

  const renderRow = (row: T, idx: number, opts: { group?: Unit<T>; member?: boolean }) => {
    const g = opts.group;
    const synthetic = !!(g && summarize);
    const selected = !synthetic && selectable?.isSelected(row);
    const open = synthetic && g ? () => flip(g.key) : onRowClick ? () => onRowClick(row) : undefined;
    const current = !synthetic && (rowCurrent?.(row) ?? false);
    const expanded = g ? isOpen(g.key) : false;
    const detailOpen = !synthetic && !!rowDetail?.open(row);
    const ctx: RowContext = synthetic && g ? { group: 'summary', size: g.rows.length } : opts.member ? { group: 'member' } : {};
    const key = synthetic && g ? `group:${g.key}` : rowKey(row, idx);
    const tr = (
      <tr
        key={key}
        id={rowId && !synthetic ? rowId(row) : undefined}
        onClick={open}
        onContextMenu={onRowContextMenu && !synthetic ? (e) => onRowContextMenu(e, row) : undefined}
        onKeyDown={
          open
            ? (e) => {
                if (e.target === e.currentTarget && (e.key === 'Enter' || e.key === ' ')) {
                  e.preventDefault();
                  open();
                }
              }
            : undefined
        }
        tabIndex={open ? 0 : undefined}
        aria-label={open && rowLabel && !synthetic ? rowLabel(row) : undefined}
        aria-current={current ? 'true' : undefined}
        aria-expanded={synthetic ? expanded : rowDetail ? detailOpen : undefined}
        data-testid={typeof rowTestId === 'function' ? rowTestId(row) : rowTestId}
        data-group-member={opts.member ? '1' : undefined}
        className={`group border-b border-border last:border-0 ${open ? 'cursor-pointer' : ''} ${selected || current ? 'bg-primary-muted' : opts.member ? 'bg-surface-2/40 hover:bg-surface-2' : zebra && idx % 2 === 1 ? 'bg-surface-2/40 hover:bg-surface-3' : 'hover:bg-surface-2'} ${rowClassName ? rowClassName(row) : ''}`}
      >
        {selectable && (
          <td className={cellPad} onClick={(e) => e.stopPropagation()}>
            {!synthetic && <input
              type="checkbox"
              checked={selected}
              disabled={selectable.isDisabled?.(row)}
              onChange={() => selectable.onToggleRow(row)}
              className="h-3.5 w-3.5 cursor-pointer accent-[var(--primary)] disabled:cursor-not-allowed disabled:opacity-40"
              aria-label={t('miscUi.dataTable.selectRow')}
            />}
          </td>
        )}
        {groupCol && (
          <td className={`${cellPad} w-16 whitespace-nowrap`} onClick={g ? (e) => e.stopPropagation() : undefined}>
            {g && (
              <button
                type="button"
                aria-expanded={expanded}
                aria-label={t(expanded ? 'miscUi.dataTable.collapseGroup' : 'miscUi.dataTable.expandGroup', { n: fmtNum(synthetic ? g.rows.length : g.rows.length - 1) })}
                onClick={() => flip(g.key)}
                data-testid="table-group-toggle"
                className="inline-flex h-6 cursor-pointer items-center gap-1 rounded-md px-1 text-xs tabular-nums text-muted hover:bg-surface-2 hover:text-foreground"
              >
                {expanded ? <ChevronDown className="h-3.5 w-3.5" aria-hidden="true" /> : <ChevronRight className="h-3.5 w-3.5" aria-hidden="true" />}
                {t('miscUi.dataTable.groupCount', { n: fmtNum(g.rows.length) })}
              </button>
            )}
          </td>
        )}
        {columns.map((col) => (
          <td key={col.key} className={`${cellPad} text-sm text-foreground ${alignTop ? 'align-top' : 'align-middle'} ${col.className ?? ''}`}>
            {col.render ? col.render(row, ctx) : String((row as Record<string, unknown>)[col.key] ?? '')}
          </td>
        ))}
        {rowActions && (
          <td className={`${cellPad} w-px whitespace-nowrap text-right ${alignTop ? 'align-top' : ''}`} onClick={(e) => e.stopPropagation()}>
            {!synthetic && rowActions(row)}
          </td>
        )}
        {onRowClick && (
          <td className={`w-8 pr-3 text-right ${alignTop ? 'align-top pt-2' : ''}`} aria-hidden="true">
            {!synthetic && (detailOpen ? <ChevronDown className="inline h-4 w-4 text-primary" /> : <ChevronRight className="inline h-4 w-4 text-muted group-hover:text-primary" />)}
          </td>
        )}
      </tr>
    );
    if (!detailOpen || !rowDetail) return tr;
    return (
      <React.Fragment key={key}>
        {tr}
        <tr className="border-b border-border bg-surface-2/40" data-row-detail="">
          <td colSpan={span} className="px-4 py-3">
            {rowDetail.render(row)}
          </td>
        </tr>
      </React.Fragment>
    );
  };

  let idx = 0;
  return (
    <div ref={rootRef} className={className} data-testid={testId}>
      <div className="relative overflow-x-auto custom-scrollbar">
        <table className="w-full text-left border-collapse" aria-label={ariaLabel}>
          <thead className={stickyHeader ? 'sticky top-0 z-[1] bg-surface' : undefined}>
            <tr className="border-b border-border-strong">
              {selectable && (
                <th className={`${cellPad} w-10`}>
                  <input
                    type="checkbox"
                    checked={selectable.allSelected}
                    onChange={selectable.onToggleAll}
                    className="h-3.5 w-3.5 cursor-pointer accent-[var(--primary)]"
                    aria-label={t('miscUi.dataTable.selectAll')}
                  />
                </th>
              )}
              {groupCol && <th className={`${cellPad} w-16`}><span className="sr-only">{t('miscUi.dataTable.group')}</span></th>}
              {columns.map((col) => (
                <th key={col.key} className={`${cellPad} text-xs font-medium text-muted whitespace-nowrap ${col.headerClassName ?? ''}`}>
                  {col.header}
                </th>
              ))}
              {rowActions && <th className={`${cellPad} w-px`}><span className="sr-only">{t('miscUi.dataTable.actions')}</span></th>}
              {onRowClick && <th className="w-8" aria-hidden="true" />}
            </tr>
          </thead>
          <tbody>
            {visible.map((u) => {
              const grouped = !!groupBy && u.rows.length >= minSize;
              if (!grouped) return u.rows.map((r) => renderRow(r, idx++, {}));
              const out = [renderRow(summarize ? summarize(u.rows) : u.rows[0], idx++, { group: u })];
              if (isOpen(u.key)) for (const r of summarize ? u.rows : u.rows.slice(1)) out.push(renderRow(r, idx++, { member: true }));
              return out;
            })}
          </tbody>
        </table>
      </div>

      {pageSize && totalPages > 1 && (
        <div className="flex items-center justify-between mt-3 px-3 text-xs text-muted">
          <span>
            {safePage * pageSize + 1}–{Math.min((safePage + 1) * pageSize, units.length)} / {units.length}
          </span>
          <div className="flex items-center gap-1.5">
            <button
              type="button"
              onClick={() => setPage((p) => Math.max(0, p - 1))}
              disabled={safePage === 0}
              className="rounded-md border border-border-strong p-1 hover:bg-surface-2 disabled:opacity-40 disabled:cursor-not-allowed"
              aria-label={t('miscUi.dataTable.prevPage')}
            >
              <ChevronLeft className="h-3.5 w-3.5" />
            </button>
            <span className="px-1.5 font-medium text-foreground">
              {safePage + 1} / {totalPages}
            </span>
            <button
              type="button"
              onClick={() => setPage((p) => Math.min(totalPages - 1, p + 1))}
              disabled={safePage >= totalPages - 1}
              className="rounded-md border border-border-strong p-1 hover:bg-surface-2 disabled:opacity-40 disabled:cursor-not-allowed"
              aria-label={t('miscUi.dataTable.nextPage')}
            >
              <ChevronRight className="h-3.5 w-3.5" />
            </button>
          </div>
        </div>
      )}
    </div>
  );
}
