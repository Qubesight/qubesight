// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Shared time range picker: Activity Summary, Dashboards and Reports use the same button row and the same words
// ("Last 1 hour, Last 24 hours, Last 7 days, Last 30 days, Last 1 year, Custom"). Each page gives only the options it supports and maps its own internal
// value (e.g. Activity Summary '24h', Dashboards '24' hours, Reports '24h') to the shared word; the values sent to the server do not change.

import React, { useEffect, useRef } from 'react';
import { useI18n } from '@/i18n';

/**
 * Shared words. The largest preset range is "Last 1 year": "All" (all time) was removed (product decision; an unbounded scan over
 * terabytes of customer data is dangerous). Older data is requested only with a "Custom" start-end.
 */
export type TimeRangeKey = '1h' | '24h' | '7d' | '30d' | '1y' | 'custom';

/** Page value -> shared word. The order is the on-screen order. */
export type TimeRangeOption<V extends string> = readonly [value: V, key: TimeRangeKey];

/** On-screen name of the shared word (the same name is used in titles, empty states and similar text). */
export function timeRangeLabel(t: (k: string) => string, key: TimeRangeKey): string {
  return t(`timeRange.${key}`);
}

export function TimeRangePicker<V extends string>({
  options,
  value,
  onChange,
  disabled = false,
  busy = false,
  ariaLabel,
  size = 'sm',
  className = '',
  customLabel,
}: {
  options: readonly TimeRangeOption<V>[];
  value: V;
  onChange: (v: V) => void;
  /** All buttons disabled (e.g. while a range change is loading). */
  disabled?: boolean;
  /** A small loading icon spins on the selected button. */
  busy?: boolean;
  ariaLabel?: string;
  /** 'md': same height as the 36px search box and buttons next to it (Reports command bar). */
  size?: 'sm' | 'md';
  className?: string;
  /** Short range shown on the button when "Custom" is selected (e.g. "01.11 00:00 - 08.11 00:00"); otherwise it just says "Custom". */
  customLabel?: string;
}) {
  const { t } = useI18n();
  // On a narrow screen (375 px) the row scrolls within itself; the selected button (e.g. a long "Custom . 01.11 00:00 - 08.11 00:00") is brought into view.
  // Because scrollIntoView could scroll the page too, only the box's scrollLeft changes.
  const boxRef = useRef<HTMLDivElement>(null);
  useEffect(() => {
    const box = boxRef.current;
    const btn = box?.querySelector<HTMLElement>('[aria-pressed="true"]');
    if (!box || !btn || box.scrollWidth <= box.clientWidth) return;
    const left = btn.getBoundingClientRect().left - box.getBoundingClientRect().left + box.scrollLeft;
    const right = left + btn.offsetWidth;
    if (left < box.scrollLeft) box.scrollLeft = left;
    else if (right > box.scrollLeft + box.clientWidth) box.scrollLeft = right - box.clientWidth;
  }, [value, customLabel]);
  return (
    <div
      ref={boxRef}
      role="group"
      aria-label={ariaLabel ?? t('timeRange.label')}
      data-testid="time-range"
      // md: the box is h-9 (36 px, including border and padding) -> button 30 px. With an h-8 (32 px) button it overflowed by 2 px and a scrollbar appeared.
      className={`inline-flex items-center gap-0.5 border border-border-strong rounded-md p-0.5 text-xs max-w-full overflow-x-auto overflow-y-hidden ${size === 'md' ? 'h-8' : ''} ${className}`}
    >
      {options.map(([v, key]) => {
        const active = v === value;
        return (
          <button
            key={v}
            type="button"
            disabled={disabled}
            aria-pressed={active}
            data-testid={`time-range-${key}`}
            onClick={() => onChange(v)}
            className={`flex items-center gap-1.5 px-2 rounded-[4px] ${size === 'md' ? 'h-6' : 'h-6'} font-medium whitespace-nowrap transition-colors ${
              disabled ? 'cursor-not-allowed opacity-75' : 'cursor-pointer'
            } ${active ? 'bg-surface-2 text-foreground' : 'text-muted hover:text-foreground'}`}
          >
            {timeRangeLabel(t, key)}
            {key === 'custom' && active && customLabel && <span className="font-normal tabular-nums">· {customLabel}</span>}
          </button>
        );
      })}
    </div>
  );
}
