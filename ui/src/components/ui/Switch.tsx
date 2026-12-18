// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';

export interface SwitchProps {
  checked: boolean;
  onChange: (checked: boolean) => void;
  /** Accessible name; required because a switch in a table row usually has no visible label. */
  label: string;
  /** Show `label` next to the switch (default: screen readers only). */
  showLabel?: boolean;
  disabled?: boolean;
  testId?: string;
  className?: string;
}

/** On/off switch (role="switch"). Space and Enter toggle it; the click does not bubble to a clickable row. */
export default function Switch({ checked, onChange, label, showLabel = false, disabled = false, testId, className = '' }: SwitchProps) {
  return (
    <span className={`inline-flex items-center gap-2 ${className}`}>
      <button
        type="button"
        role="switch"
        aria-checked={checked}
        aria-label={showLabel ? undefined : label}
        title={showLabel ? undefined : label}
        disabled={disabled}
        data-testid={testId}
        onClick={(e) => {
          e.stopPropagation();
          onChange(!checked);
        }}
        className={`relative h-[18px] w-8 shrink-0 cursor-pointer rounded-full transition-colors disabled:cursor-not-allowed disabled:opacity-50 ${checked ? 'bg-primary' : 'border border-border-strong bg-surface-2'}`}
      >
        <span className={`absolute top-[2px] h-3.5 w-3.5 rounded-full transition-[left] ${checked ? 'left-[16px] bg-primary-foreground' : 'left-[2px] bg-muted'}`} />
        {showLabel && <span className="sr-only">{label}</span>}
      </button>
      {showLabel && (
        <span className="text-xs text-foreground" aria-hidden="true">
          {label}
        </span>
      )}
    </span>
  );
}
