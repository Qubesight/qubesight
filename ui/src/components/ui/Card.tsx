// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import Link from 'next/link';
import { ChevronRight } from 'lucide-react';
import InfoHint from '@/components/ui/InfoHint';
import { splitSubtitle } from '@/lib/subtitle';

export type CardVariant = 'static' | 'clickable' | 'setting';

export type CardProps = Omit<React.HTMLAttributes<HTMLDivElement>, 'onClick'> & {
  /**
   * static (default): flat bordered surface, nothing interactive about it.
   * clickable: the whole card opens something (`href` or `onClick`); hover tint, stronger border and an arrow in the top-right corner.
   * setting: a form section with a heading row (`heading`, `description`, `info`) and an optional `footer` row for its save action.
   */
  variant?: CardVariant;
  href?: string;
  onClick?: () => void;
  heading?: React.ReactNode;
  description?: React.ReactNode;
  info?: React.ReactNode;
  footer?: React.ReactNode;
  /** setting: actions on the right of the heading row (e.g. the section's main action when it is not a save). */
  actions?: React.ReactNode;
  /** setting: guide path behind the heading's (i). */
  guide?: string;
  /** clickable only: a one-line chip for status strips (inline row, arrow centred on the right). */
  compact?: boolean;
  testId?: string;
};

const CARD_BASE = 'bg-surface border border-border rounded-lg';

/** Surface for grouped content. One of three visibly different types; see `variant`. */
export function Card({ variant, href, onClick, heading, description, info, footer, actions, guide, compact = false, testId, className = '', children, ...props }: CardProps) {
  const kind: CardVariant = variant ?? (href || onClick ? 'clickable' : 'static');
  if (kind === 'clickable') {
    const shape = compact ? 'inline-flex h-8 max-w-full items-center gap-2 pl-3 pr-7 text-sm' : 'block w-full';
    const cls = `group relative ${shape} text-left ${CARD_BASE} cursor-pointer transition-colors hover:border-border-strong hover:bg-surface-2 ${className}`;
    const arrowPos = compact ? 'right-2 top-1/2 h-3.5 w-3.5 -translate-y-1/2' : 'right-3 top-3 h-4 w-4';
    const arrow = <ChevronRight className={`absolute ${arrowPos} text-muted group-hover:text-primary`} aria-hidden="true" />;
    if (href) {
      return (
        <Link href={href} className={cls} title={props.title} data-card="clickable" data-testid={testId}>
          {children}
          {arrow}
        </Link>
      );
    }
    return (
      <button type="button" onClick={onClick} className={cls} title={props.title} data-card="clickable" data-testid={testId}>
        {children}
        {arrow}
      </button>
    );
  }
  if (kind === 'setting') {
    return (
      <section className={`${CARD_BASE} ${className}`} data-card="setting" data-testid={testId} {...props}>
        {heading && <CardHeader title={heading} description={description} info={info} guide={guide} actions={actions} />}
        <div className="space-y-3 p-4">{children}</div>
        {footer && <div className="flex items-center justify-end gap-2 border-t border-border bg-surface-2/50 px-4 py-2.5">{footer}</div>}
      </section>
    );
  }
  return (
    <div className={`${CARD_BASE} ${className}`} data-card="static" data-testid={testId} {...props}>
      {children}
    </div>
  );
}

export function CardHeader({
  title,
  description,
  info,
  guide,
  actions,
  className = '',
  border = true,
}: {
  title: React.ReactNode;
  /** At most one line (<= 90 characters); longer plain text is cut and the full text moves to the title's InfoHint. */
  description?: React.ReactNode;
  info?: React.ReactNode;
  guide?: string;
  actions?: React.ReactNode;
  className?: string;
  border?: boolean;
}) {
  const sub = splitSubtitle(description, info);
  return (
    <div className={`flex items-start justify-between gap-4 px-4 py-3 ${border ? 'border-b border-border' : ''} ${className}`}>
      <div className="min-w-0">
        <h3 className="text-sm font-medium text-foreground leading-tight">
          {title}
          {sub.hint && <InfoHint text={sub.hint} guide={guide} className="ml-1.5" />}
        </h3>
        {sub.line && <p className={`mt-0.5 text-xs text-muted ${typeof sub.line === 'string' && sub.hint ? 'truncate' : ''}`}>{sub.line}</p>}
      </div>
      {actions && <div className="flex items-center gap-2 shrink-0">{actions}</div>}
    </div>
  );
}

type Accent = 'primary' | 'success' | 'warning' | 'danger' | 'info';

const ACCENT_TEXT: Record<Accent, string> = {
  primary: 'text-foreground',
  success: 'text-success',
  warning: 'text-warning',
  danger: 'text-danger',
  info: 'text-foreground',
};

/**
 * Number card: label, one big figure and an optional small change. `icon` is accepted for older callers and not drawn (icons belong to
 * navigation and actions). Colour is only for state (`accent`). New screens use `Kpi` instead.
 */
export function StatCard({
  title,
  value,
  sub,
  accent = 'primary',
  trend,
  className = '',
}: {
  title: string;
  value: React.ReactNode;
  sub?: React.ReactNode;
  icon?: React.ElementType;
  accent?: Accent;
  trend?: { label: string; positive?: boolean };
  className?: string;
}) {
  return (
    <Card className={`p-4 ${className}`}>
      <p className="text-xs text-muted truncate">{title}</p>
      <div className="flex items-baseline gap-2 mt-1">
        <span className={`text-2xl font-medium leading-tight tabular-nums truncate ${ACCENT_TEXT[accent]}`}>
          {value}
        </span>
        {trend && (
          <span className={`text-xs tabular-nums ${trend.positive ? 'text-success' : 'text-danger'}`}>
            {trend.label}
          </span>
        )}
      </div>
      {sub && <p className="text-xs text-muted mt-1 truncate">{sub}</p>}
    </Card>
  );
}
