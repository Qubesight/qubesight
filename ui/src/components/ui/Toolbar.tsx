// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import { Search } from 'lucide-react';
import { useI18n } from '@/i18n';

export interface ToolbarSearch {
  value: string;
  onChange: (value: string) => void;
  placeholder?: string;
  /** Accessible name; defaults to "Search". */
  label?: string;
  testId?: string;
  /** Width class of the field (default w-56). */
  widthClass?: string;
}

export interface ToolbarProps {
  /** Search field, first on the left. */
  search?: ToolbarSearch;
  /** Segmented filter (SegmentedFilter), after the search. */
  segmented?: React.ReactNode;
  /** Other filters (selects, chips), after the segmented filter. */
  filters?: React.ReactNode;
  /** Short status text on the left after the filters (e.g. "124 rows"). */
  meta?: React.ReactNode;
  /** Actions, right-aligned. At most one primary button. */
  actions?: React.ReactNode;
  className?: string;
  testId?: string;
}

/**
 * One toolbar row above a table or list: search + segmented filter + filters on the left, actions on the right. It stays one row from
 * 1024 px up and wraps only below that.
 */
export default function Toolbar({ search, segmented, filters, meta, actions, className = '', testId }: ToolbarProps) {
  const { t } = useI18n();
  return (
    <div className={`flex shrink-0 flex-wrap items-center gap-2 lg:flex-nowrap ${className}`} data-testid={testId} role="toolbar" aria-orientation="horizontal">
      <div className="flex min-w-0 flex-wrap items-center gap-2 lg:flex-nowrap">
        {search && (
          <label className={`relative inline-flex shrink-0 items-center ${search.widthClass ?? 'w-56'}`}>
            <Search className="pointer-events-none absolute left-2.5 h-3.5 w-3.5 text-muted" aria-hidden="true" />
            <input
              type="search"
              value={search.value}
              onChange={(e) => search.onChange(e.target.value)}
              placeholder={search.placeholder ?? t('miscUi.toolbar.search')}
              aria-label={search.label ?? t('miscUi.toolbar.search')}
              data-testid={search.testId}
              className="h-8 w-full rounded-md border border-border-strong bg-background pl-8 pr-2.5 text-sm text-foreground placeholder:text-muted focus:border-primary focus:outline-none"
            />
          </label>
        )}
        {segmented}
        {filters}
        {meta && <span className="whitespace-nowrap text-xs tabular-nums text-muted">{meta}</span>}
      </div>
      {actions && <div className="ml-auto flex shrink-0 items-center gap-2">{actions}</div>}
    </div>
  );
}
