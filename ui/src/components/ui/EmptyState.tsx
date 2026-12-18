// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import { Inbox } from 'lucide-react';

/**
 * The application's one empty-state view. size="md" (default): centred icon + title + description for tables and page bodies.
 * size="sm": one line (small icon + text) inside charts, lists and cards. `data-empty-state` lets the rubric audit tell empty states apart.
 */
export default function EmptyState({
  icon: Icon = Inbox,
  title,
  description,
  action,
  className = '',
  size = 'md',
}: {
  icon?: React.ElementType;
  title: string;
  description?: string;
  action?: React.ReactNode;
  className?: string;
  size?: 'sm' | 'md';
}) {
  if (size === 'sm') {
    return (
      <div className={`flex flex-col items-center justify-center gap-1 py-6 px-4 text-center ${className}`} role="status" data-empty-state="">
        <div className="flex items-center gap-1.5 text-xs text-muted">
          <Icon className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
          <span>{title}</span>
        </div>
        {description && <p className="max-w-sm text-xs text-muted">{description}</p>}
        {action && <div className="mt-2">{action}</div>}
      </div>
    );
  }
  return (
    <div className={`flex flex-col items-center justify-center py-10 px-6 text-center ${className}`} data-empty-state="">
      <Icon className="mb-3 h-5 w-5 text-muted" aria-hidden="true" />
      <p className="text-sm font-medium text-foreground">{title}</p>
      {description && <p className="mt-1 max-w-sm text-xs text-muted">{description}</p>}
      {action && <div className="mt-4">{action}</div>}
    </div>
  );
}
