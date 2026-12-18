// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Fit-to-screen layout helpers (one-click rule): while PageShell is `fit`, the tab root takes the remaining height (FIT_COL), a long table card
// fills that height and scrolls only inside itself (FitPanel), and paged lists keep their pager visible below (Pager).
// On small screens (outside `fit:`) the normal flow and page scroll stay.

import React from 'react';
import { useI18n } from '@/i18n';
import { Btn, Panel, fmtNum } from './shared';

/** Tab root: on wide/tall screens a vertical flex box that takes the remaining height. */
export const FIT_COL = 'space-y-4 fit:space-y-0 fit:flex-1 fit:min-h-0 fit:flex fit:flex-col fit:gap-3';

/**
 * Card whose body (a table) scrolls inside it; `footer` (e.g. a pager) stays fixed below the body. By default the card fills the remaining
 * height; with `fill={false}` it is only as tall as its rows (no empty block under a short list) and still scrolls once it reaches that height.
 */
export function FitPanel({
  title,
  subtitle,
  info,
  guide,
  actions,
  children,
  toolbar,
  footer,
  className = '',
  bodyClassName = 'p-2',
  fill = true,
  testId,
}: {
  title?: React.ReactNode;
  subtitle?: React.ReactNode;
  info?: React.ReactNode;
  guide?: string;
  actions?: React.ReactNode;
  children: React.ReactNode;
  /** Strip fixed above the body (e.g. filters). */
  toolbar?: React.ReactNode;
  footer?: React.ReactNode;
  className?: string;
  bodyClassName?: string;
  /** false: size to content instead of filling the remaining height. */
  fill?: boolean;
  testId?: string;
}) {
  return (
    <Panel rule
      title={title}
      subtitle={subtitle}
      info={info}
      guide={guide}
      actions={actions}
      className={`${fill ? 'fit:flex-1' : ''} fit:min-h-0 fit:flex fit:flex-col ${className}`}
      bodyClassName="fit:flex-1 fit:min-h-0 fit:flex fit:flex-col"
    >
      {toolbar && <div className="shrink-0 border-b border-border/60 p-3">{toolbar}</div>}
      <div className={`fit:flex-1 fit:min-h-0 fit:overflow-auto custom-scrollbar ${bodyClassName}`} data-testid={testId}>
        {children}
      </div>
      {footer && <div className="shrink-0 border-t border-border/60">{footer}</div>}
    </Panel>
  );
}

/** Pager: "a-b / n" and Previous/Next. */
export function Pager({ page, size, total, onPage, testId }: { page: number; size: number; total: number; onPage: (p: number) => void; testId?: string }) {
  const { t } = useI18n();
  return (
    <div className="flex items-center justify-between px-3 py-2 text-xs text-muted" data-testid={testId}>
      <span>{t('assurance.common.rangeOf', { a: total === 0 ? 0 : page * size + 1, b: Math.min(total, (page + 1) * size), n: fmtNum(total) })}</span>
      <span className="flex gap-2">
        <Btn size="sm" disabled={page === 0} onClick={() => onPage(Math.max(0, page - 1))}>{t('assurance.common.prev')}</Btn>
        <Btn size="sm" disabled={(page + 1) * size >= total} onClick={() => onPage(page + 1)}>{t('assurance.common.next')}</Btn>
      </span>
    </div>
  );
}
