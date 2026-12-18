// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import { Column } from '@tanstack/react-table';
import { ArrowDown, ArrowUp, ArrowUpDown, EyeOff, GripVertical } from 'lucide-react';
import { useI18n } from '@/i18n';

interface DataTableColumnHeaderProps<TData, TValue> {
  column: Column<TData, TValue>;
  title: string;
  className?: string;
}

export function DataTableColumnHeader<TData, TValue>({
  column,
  title,
  className = '',
}: DataTableColumnHeaderProps<TData, TValue>) {
  const { t } = useI18n();
  if (!column.getCanSort()) {
    return (
      <div className={`flex items-center gap-1 text-xs font-medium text-muted select-none ${className}`}>
        <span className="opacity-0 group-hover:opacity-60 transition-opacity cursor-grab text-muted" title={t('reportsUi.column.dragToMove')}>
          <GripVertical className="w-3 h-3" />
        </span>
        <span>{title}</span>
      </div>
    );
  }

  const isSorted = column.getIsSorted();

  return (
    <div className={`flex items-center gap-1 select-none group ${className}`}>
      <span className="opacity-0 group-hover:opacity-60 transition-opacity cursor-grab text-muted" title={t('reportsUi.column.dragToMove')}>
        <GripVertical className="w-3 h-3" />
      </span>
      <button
        type="button"
        onClick={() => column.toggleSorting(isSorted === 'asc')}
        className="flex items-center gap-1 text-xs font-medium text-muted group-hover:text-foreground transition-colors cursor-pointer py-1"
        title={t('reportsUi.column.clickToSort')}
      >
        <span>{title}</span>
        {isSorted === 'desc' ? (
          <ArrowDown className="w-3.5 h-3.5 text-primary" />
        ) : isSorted === 'asc' ? (
          <ArrowUp className="w-3.5 h-3.5 text-primary" />
        ) : (
          <ArrowUpDown className="w-3 h-3 text-tertiary group-hover:text-muted transition-colors" />
        )}
      </button>

      {column.getCanHide() && (
        <button
          type="button"
          onClick={() => column.toggleVisibility(false)}
          className="opacity-0 group-hover:opacity-100 p-0.5 rounded text-muted hover:text-foreground hover:bg-surface-2 transition-opacity cursor-pointer"
          title={t('reportsUi.column.hideColumn')}
        >
          <EyeOff className="w-3 h-3" />
        </button>
      )}
    </div>
  );
}
