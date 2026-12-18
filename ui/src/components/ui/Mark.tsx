// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

import React from 'react';
import { AlertTriangle, Check, Lock, X } from 'lucide-react';

/**
 * Inline state mark: a thin line icon instead of emoji or dingbats inside text. Colour comes from the context (currentColor); the icon
 * is decorative (aria-hidden) and the text next to it carries the meaning.
 */
export default function Mark({ kind, className = '' }: { kind: 'ok' | 'fail' | 'warn' | 'lock'; className?: string }) {
  const cls = `inline-block h-3.5 w-3.5 shrink-0 align-[-2px] ${className}`;
  if (kind === 'ok') return <Check className={cls} aria-hidden="true" />;
  if (kind === 'fail') return <X className={cls} aria-hidden="true" />;
  if (kind === 'lock') return <Lock className={cls} aria-hidden="true" />;
  return <AlertTriangle className={cls} aria-hidden="true" />;
}
