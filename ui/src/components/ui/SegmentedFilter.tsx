// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useRef } from 'react';
import { fmtNum } from '@/lib/format';

export interface SegmentOption {
  id: string;
  label: React.ReactNode;
  /** Count shown after the label (e.g. rows that match). */
  count?: number;
  disabled?: boolean;
  hidden?: boolean;
  testId?: string;
}

export interface SegmentedFilterProps {
  options: SegmentOption[];
  value: string;
  onChange: (id: string) => void;
  /** Accessible name of the group (e.g. "Show"). */
  label: string;
  size?: 'sm' | 'md';
  testId?: string;
  className?: string;
}

/**
 * Second-level choice inside a tab (replaces a nested tab row): one bordered group of options, exactly one selected.
 * Semantics: radiogroup/radio with roving focus; ArrowLeft/ArrowRight/Home/End move and select, as in a native radio group.
 */
export default function SegmentedFilter({ options, value, onChange, label, size = 'sm', testId, className = '' }: SegmentedFilterProps) {
  const shown = options.filter((o) => !o.hidden);
  const refs = useRef<(HTMLButtonElement | null)[]>([]);
  const enabled = shown.map((o, i) => (o.disabled ? -1 : i)).filter((i) => i >= 0);
  const current = Math.max(0, shown.findIndex((o) => o.id === value));
  const focusIdx = shown.some((o) => o.id === value) ? current : 0;

  const move = (from: number, dir: 1 | -1 | 'first' | 'last') => {
    if (enabled.length === 0) return;
    let next: number;
    if (dir === 'first') next = enabled[0];
    else if (dir === 'last') next = enabled[enabled.length - 1];
    else {
      const pos = enabled.indexOf(from);
      next = enabled[(pos + dir + enabled.length) % enabled.length];
    }
    refs.current[next]?.focus();
    onChange(shown[next].id);
  };

  const h = size === 'md' ? 'h-8 px-3 text-sm' : 'h-7 px-2.5 text-sm';
  return (
    <div role="radiogroup" aria-label={label} data-testid={testId} className={`inline-flex shrink-0 items-center gap-0.5 rounded-md border border-border-strong bg-surface p-0.5 ${className}`}>
      {shown.map((o, i) => {
        const on = i === current && o.id === value;
        return (
          <button
            key={o.id}
            ref={(el) => {
              refs.current[i] = el;
            }}
            type="button"
            role="radio"
            aria-checked={on}
            tabIndex={i === focusIdx ? 0 : -1}
            disabled={o.disabled}
            data-testid={o.testId}
            onClick={() => onChange(o.id)}
            onKeyDown={(e) => {
              if (e.key === 'ArrowRight' || e.key === 'ArrowDown') move(i, 1);
              else if (e.key === 'ArrowLeft' || e.key === 'ArrowUp') move(i, -1);
              else if (e.key === 'Home') move(i, 'first');
              else if (e.key === 'End') move(i, 'last');
              else return;
              e.preventDefault();
            }}
            className={`inline-flex cursor-pointer items-center gap-1.5 whitespace-nowrap rounded ${h} transition-colors disabled:cursor-not-allowed disabled:opacity-50 ${on ? 'bg-surface-2 font-medium text-foreground' : 'text-muted hover:text-foreground'}`}
          >
            {o.label}
            {o.count !== undefined && <span className="text-xs tabular-nums text-muted">{fmtNum(o.count)}</span>}
          </button>
        );
      })}
    </div>
  );
}
