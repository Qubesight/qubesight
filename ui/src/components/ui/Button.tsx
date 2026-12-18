// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import { CubeLoader } from '@/components/ui/CubeLoader';

export type ButtonVariant =
  | 'primary'
  | 'secondary'
  | 'outline'
  | 'ghost'
  | 'danger'
  | 'danger-outline'
  | 'success';

export type ButtonSize =
  | 'xs'
  | 'sm'
  | 'md'
  | 'lg'
  | 'icon-xs'
  | 'icon-sm'
  | 'icon-md'
  | 'icon-lg';

const VARIANTS: Record<ButtonVariant, string> = {
  primary:
    'bg-primary text-primary-foreground hover:bg-primary-hover',
  secondary:
    'bg-transparent text-foreground border border-border-strong hover:bg-surface-2',
  outline:
    'bg-transparent text-foreground border border-border-strong hover:bg-surface-2',
  ghost:
    'bg-transparent text-muted hover:text-foreground hover:bg-surface-2',
  danger:
    'bg-danger text-danger-foreground hover:brightness-110',
  'danger-outline':
    'bg-transparent text-danger border border-border-strong hover:bg-danger/10',
  success:
    'bg-success text-success-foreground hover:brightness-110',
};

const SIZES: Record<ButtonSize, string> = {
  xs: 'h-control-xs px-2 text-xs rounded-md gap-1',
  sm: 'h-control-sm px-3 text-xs rounded-md gap-1.5',
  md: 'h-control-md px-3 text-sm rounded-md gap-2',
  lg: 'h-control-lg px-4 text-sm rounded-md gap-2',
  'icon-xs': 'h-control-xs w-control-xs p-0 rounded-md justify-center',
  'icon-sm': 'h-control-sm w-control-sm p-0 rounded-md justify-center',
  'icon-md': 'h-control-md w-control-md p-0 rounded-md justify-center',
  'icon-lg': 'h-control-lg w-control-lg p-0 rounded-md justify-center',
};

export interface ButtonProps extends React.ButtonHTMLAttributes<HTMLButtonElement> {
  variant?: ButtonVariant;
  size?: ButtonSize;
  loading?: boolean;
  leftIcon?: React.ReactNode;
  rightIcon?: React.ReactNode;
  /** Alias for leftIcon if passed as single icon */
  icon?: React.ReactNode;
  fullWidth?: boolean;
}

export default function Button({
  variant = 'secondary',
  size = 'md',
  loading = false,
  disabled,
  leftIcon,
  rightIcon,
  icon,
  fullWidth = false,
  className = '',
  children,
  ...props
}: ButtonProps) {
  const leading = leftIcon || icon;
  const isIconOnly = size.startsWith('icon-');

  return (
    <button
      disabled={disabled || loading}
      className={`inline-flex items-center justify-center font-medium transition-colors select-none
        disabled:opacity-50 disabled:pointer-events-none disabled:cursor-not-allowed
        ${VARIANTS[variant]} ${SIZES[size]} ${fullWidth ? 'w-full' : ''} ${className}`}
      {...props}
    >
      {loading ? (
        <CubeLoader className={`animate-spin shrink-0 ${size === 'xs' || size === 'icon-xs' ? 'h-3 w-3' : 'h-3.5 w-3.5'}`} />
      ) : (
        leading && <span className="shrink-0 flex items-center">{leading}</span>
      )}
      {/* An icon-only button may get its icon as `icon` or as children. */}
      {(!isIconOnly || !leading) && children}
      {!loading && rightIcon && <span className="shrink-0 flex items-center">{rightIcon}</span>}
    </button>
  );
}
