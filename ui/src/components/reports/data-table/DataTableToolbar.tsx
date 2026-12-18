// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useState, useRef, useEffect } from 'react';
import { Table } from '@tanstack/react-table';
import {
  SlidersHorizontal,
  Download,
  FileSpreadsheet,
  FileCode,
  FileText,
  Rows,
} from 'lucide-react';
import { useColumnLabel } from '../InlineCreateReport';
import { useI18n } from '@/i18n';

interface DataTableToolbarProps<TData> {
  table: Table<TData>;
  leading?: React.ReactNode;
  onExportCSV?: () => void;
  onExportJSON?: () => void;
  onExportPDF?: () => void;
  hideEmptyColumns: boolean;
  setHideEmptyColumns: (hide: boolean) => void;
  emptyColumnIds: Set<string>;
  density: 'compact' | 'normal';
  setDensity: (d: 'compact' | 'normal') => void;
}

export function DataTableToolbar<TData>({
  table,
  leading,
  onExportCSV,
  onExportJSON,
  onExportPDF,
  density,
  setDensity,
  hideEmptyColumns,
  setHideEmptyColumns,
  emptyColumnIds,
}: DataTableToolbarProps<TData>) {
  const { t } = useI18n();
  // Columns Popover State
  const [columnsOpen, setColumnsOpen] = useState(false);
  const [columnSearch, setColumnSearch] = useState('');
  const columnsRef = useRef<HTMLDivElement>(null);

  // Export Popover State
  const [exportOpen, setExportOpen] = useState(false);
  const exportRef = useRef<HTMLDivElement>(null);

  // Close dropdowns on click outside
  useEffect(() => {
    const handleOutside = (e: MouseEvent) => {
      if (columnsRef.current && !columnsRef.current.contains(e.target as Node)) {
        setColumnsOpen(false);
      }
      if (exportRef.current && !exportRef.current.contains(e.target as Node)) {
        setExportOpen(false);
      }
    };
    document.addEventListener('mousedown', handleOutside);
    return () => document.removeEventListener('mousedown', handleOutside);
  }, []);

  const allColumns = table.getAllLeafColumns().filter(
    col => col.id !== 'actions' && col.id !== 'select' && col.id !== '_actions' && col.id !== '_index'
  );
  const { label: colLabelOf } = useColumnLabel();
  const visibleColumnsCount = allColumns.filter(c => c.getIsVisible()).length;

  const filteredColumnsList = allColumns.filter(col => {
    const label = colLabelOf(col.id);
    return col.id.toLowerCase().includes(columnSearch.toLowerCase()) ||
      label.toLowerCase().includes(columnSearch.toLowerCase());
  });

  return (
    <div className="select-none shrink-0 border-b border-border bg-surface px-4 py-1.5">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-2">{leading}</div>
        <div className="flex items-center gap-2">
          {/* Density button */}
          <button
            type="button"
            onClick={() => setDensity(density === 'compact' ? 'normal' : 'compact')}
            className={`flex items-center gap-1.5 px-2.5 h-7 rounded-md text-xs font-medium transition-colors cursor-pointer ${
              density === 'compact'
                ? 'bg-surface-2 text-foreground'
                : 'text-muted hover:text-foreground hover:bg-surface-2'
            }`}
            title={density === 'compact' ? t('reportsUi.toolbar.toNormalHint') : t('reportsUi.toolbar.toCompactHint')}
          >
            <Rows className="w-3.5 h-3.5" />
            <span className="hidden sm:inline">
              {density === 'compact' ? t('reportsUi.toolbar.compactView') : t('reportsUi.toolbar.normalView')}
            </span>
          </button>

          {/* Column management popover (view options) */}
          <div className="relative" ref={columnsRef}>
            <button
              type="button"
              onClick={() => setColumnsOpen(!columnsOpen)}
              className={`flex items-center gap-1.5 px-2.5 h-7 rounded-md text-xs font-medium transition-colors cursor-pointer ${
                columnsOpen
                  ? 'bg-surface-2 text-foreground'
                  : 'text-muted hover:text-foreground hover:bg-surface-2'
              }`}
            >
              <SlidersHorizontal className="w-3.5 h-3.5" />
              <span>{t('reportsUi.toolbar.columns')}</span>
              <span className="ml-0.5 text-xs font-mono tabular-nums">
                {visibleColumnsCount}/{allColumns.length}
              </span>
            </button>

            {columnsOpen && (
              <div className="absolute right-0 top-full mt-1.5 w-64 bg-surface border border-border rounded-lg shadow-overlay p-2.5 z-30 flex flex-col max-h-80">
                <div className="flex items-center justify-between pb-2 border-b border-border">
                  <span className="text-xs font-medium text-muted">
                    {t('reportsUi.toolbar.visibleColumns')}
                  </span>
                  <div className="flex gap-1.5 text-xs">
                    <button
                      type="button"
                      onClick={() => table.toggleAllColumnsVisible(true)}
                      className="text-primary hover:underline cursor-pointer"
                    >
                      {t('reportsUi.toolbar.all')}
                    </button>
                    <span>·</span>
                    <button
                      type="button"
                      onClick={() => table.toggleAllColumnsVisible(false)}
                      className="text-muted hover:text-foreground cursor-pointer"
                    >
                      {t('reportsUi.toolbar.hideAll')}
                    </button>
                  </div>
                </div>

                <div className="py-2 border-b border-border shrink-0">
                  <label className="flex items-center justify-between gap-2 cursor-pointer text-xs text-foreground">
                    <span>{t('reportsUi.toolbar.hideEmptyColumns')}</span>
                    <input
                      type="checkbox"
                      role="switch"
                      checked={hideEmptyColumns}
                      onChange={(event) => setHideEmptyColumns(event.target.checked)}
                      className="peer sr-only"
                    />
                    <span aria-hidden="true" className="relative h-4 w-7 shrink-0 rounded-full bg-surface-3 border border-border transition peer-checked:bg-primary peer-focus-visible:ring-2 peer-focus-visible:ring-primary after:absolute after:left-0.5 after:top-0.5 after:h-2.5 after:w-2.5 after:rounded-full after:bg-foreground after:transition-transform peer-checked:after:translate-x-3" />
                  </label>
                  <p className="mt-1 text-xs text-muted">
                    {t('reportsUi.toolbar.hideEmptyColumnsHint')}
                  </p>
                </div>

                {allColumns.length > 8 && (
                  <div className="pt-2 pb-1">
                    <input
                      type="text"
                      value={columnSearch}
                      onChange={(e) => setColumnSearch(e.target.value)}
                      placeholder={t('reportsUi.toolbar.searchColumnPlaceholder')}
                      className="w-full bg-background border border-border rounded-md px-2 h-7 text-xs text-foreground font-mono focus:outline-none focus:border-primary"
                    />
                  </div>
                )}

                <div className="overflow-y-auto custom-scrollbar flex-1 py-1 space-y-1 mt-1">
                  {filteredColumnsList.map((col) => (
                    <label
                      key={col.id}
                      className="flex items-center gap-2 px-2 py-1 rounded-md hover:bg-surface-2 cursor-pointer text-sm transition"
                    >
                      <input
                        type="checkbox"
                        checked={col.getIsVisible()}
                        disabled={hideEmptyColumns && emptyColumnIds.has(col.id)}
                        onChange={col.getToggleVisibilityHandler()}
                        className="rounded border-border text-primary focus:ring-primary/40 h-3.5 w-3.5 accent-[var(--primary)]"
                      />
                      <span className="text-sm text-foreground truncate">
                        {colLabelOf(col.id)}
                      </span>
                    </label>
                  ))}
                  {filteredColumnsList.length === 0 && (
                    <p className="text-xs text-muted text-center py-2">{t('reportsUi.toolbar.noMatchingColumns')}</p>
                  )}
                </div>
              </div>
            )}
          </div>

          {/* Export */}
          {(onExportCSV || onExportJSON) && (
            <div className="relative" ref={exportRef}>
              <button
                type="button"
                onClick={() => setExportOpen(!exportOpen)}
                aria-haspopup="menu"
                aria-expanded={exportOpen}
                className={`flex items-center gap-1.5 px-2.5 h-7 rounded-md text-xs font-medium transition-colors cursor-pointer ${
                  exportOpen
                    ? 'bg-surface-2 text-foreground'
                    : 'text-muted hover:text-foreground hover:bg-surface-2'
                }`}
              >
                <Download className="w-3.5 h-3.5" />
                <span className="hidden sm:inline">{t('reportsUi.toolbar.export')}</span>
              </button>

              {exportOpen && (
                <div role="menu" onKeyDown={(e) => { if (e.key === 'Escape') { e.preventDefault(); setExportOpen(false); } }} className="absolute right-0 top-full mt-1.5 w-44 bg-surface border border-border rounded-lg shadow-overlay p-1 z-30 space-y-0.5">
                  {onExportCSV && (
                    <button
                      type="button"
                      role="menuitem"
                      onClick={() => {
                        onExportCSV();
                        setExportOpen(false);
                      }}
                      className="w-full flex items-center gap-2 px-2.5 py-1.5 rounded-md text-sm text-foreground hover:bg-surface-2 text-left cursor-pointer transition"
                    >
                      <FileSpreadsheet className="w-3.5 h-3.5 text-muted" />
                      <span>{t('reportsUi.toolbar.downloadCsv')}</span>
                    </button>
                  )}
                  {onExportPDF && (
                    <button
                      type="button"
                      role="menuitem"
                      onClick={() => {
                        onExportPDF();
                        setExportOpen(false);
                      }}
                      className="w-full flex items-center gap-2 px-2.5 py-1.5 rounded-md text-sm text-foreground hover:bg-surface-2 text-left cursor-pointer transition"
                    >
                      <FileText className="w-3.5 h-3.5 text-muted" />
                      <span>{t('reportsUi.toolbar.downloadPdf')}</span>
                    </button>
                  )}
                  {onExportJSON && (
                    <button
                      type="button"
                      role="menuitem"
                      onClick={() => {
                        onExportJSON();
                        setExportOpen(false);
                      }}
                      className="w-full flex items-center gap-2 px-2.5 py-1.5 rounded-md text-sm text-foreground hover:bg-surface-2 text-left cursor-pointer transition"
                    >
                      <FileCode className="w-3.5 h-3.5 text-muted" />
                      <span>{t('reportsUi.toolbar.downloadJson')}</span>
                    </button>
                  )}
                </div>
              )}
            </div>
          )}
        </div>
      </div>

    </div>
  );
}
