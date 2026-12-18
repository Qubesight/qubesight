// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Read-only value/command + "Copy" button and "Copied" feedback. A long value scrolls horizontally inside the box and does not widen the page.
// Writing to the clipboard goes through lib/useCopyText (fallback path on HTTP + error notice).

import React, { useEffect, useRef, useState } from 'react';
import { Check, Copy } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useCopyText } from '@/lib/useCopyText';

export default function CopyField({ value, label, mono = true, className = '', testId }: { value: string; label?: string; mono?: boolean; className?: string; testId?: string }) {
  const { t } = useI18n();
  const copy = useCopyText();
  const [done, setDone] = useState(false);
  const timer = useRef<number>();
  useEffect(() => () => window.clearTimeout(timer.current), []);
  const onCopy = async () => {
    if (!(await copy(value))) return;
    setDone(true);
    window.clearTimeout(timer.current);
    timer.current = window.setTimeout(() => setDone(false), 1800);
  };
  return (
    <div className={`flex min-w-0 max-w-full items-center gap-1 rounded-lg border border-border bg-background pl-2.5 ${className}`} data-testid={testId}>
      <code tabIndex={0} aria-label={label} className={`min-w-0 flex-1 overflow-x-auto whitespace-nowrap py-1.5 text-xs text-foreground custom-scrollbar ${mono ? 'font-mono' : 'font-sans'}`}>
        {value}
      </code>
      <button type="button" onClick={onCopy} aria-label={label ? `${t('info.copy')}: ${label}` : t('info.copy')} data-testid={testId ? `${testId}-copy` : undefined} className="m-0.5 inline-flex shrink-0 items-center gap-1 rounded-md px-2 py-1 text-xs font-semibold text-muted hover:bg-surface-2 hover:text-foreground focus:outline-none focus-visible:ring-2 focus-visible:ring-primary/50">
        {done ? <Check className="h-3.5 w-3.5 text-success" aria-hidden /> : <Copy className="h-3.5 w-3.5" aria-hidden />}
        <span aria-live="polite">{done ? t('info.copied') : t('info.copy')}</span>
      </button>
    </div>
  );
}
