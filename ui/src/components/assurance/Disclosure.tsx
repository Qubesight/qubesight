// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Collapsible section that starts closed: long explanations ("How it works") and developer-facing details ("Advanced").
// The body is rendered only while open, so a closed section adds no text to the page.

import React, { useState } from 'react';
import { ChevronRight } from 'lucide-react';
import { useI18n } from '@/i18n';

export function Disclosure({
  summary,
  children,
  kind = 'how',
  className = '',
  testId,
  defaultOpen = false,
}: {
  /** Summary text; defaults to "How it works" or "Advanced" by kind. */
  summary?: React.ReactNode;
  children: React.ReactNode;
  kind?: 'how' | 'advanced';
  className?: string;
  testId?: string;
  /** Starts open (e.g. a setup guide while nothing is configured yet). */
  defaultOpen?: boolean;
}) {
  const { t } = useI18n();
  const label = summary ?? (kind === 'advanced' ? t('assurance.common.advanced') : t('assurance.common.howItWorks'));
  const [open, setOpen] = useState(defaultOpen);
  return (
    <details className={`group text-xs ${className}`} data-testid={testId} open={defaultOpen || undefined} onToggle={(e) => setOpen(e.currentTarget.open)}>
      <summary className="inline-flex items-center gap-1 cursor-pointer select-none text-muted hover:text-foreground list-none [&::-webkit-details-marker]:hidden">
        <ChevronRight className="w-3.5 h-3.5 transition-transform group-open:rotate-90" />
        {label}
      </summary>
      {open && <div className="mt-2 space-y-2 text-muted leading-relaxed">{children}</div>}
    </details>
  );
}
