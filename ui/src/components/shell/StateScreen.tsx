// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import Link from 'next/link';
import type { LucideIcon } from 'lucide-react';
import InfoHint from '@/components/ui/InfoHint';
import StatusBadge, { type BadgeTone } from '@/components/ui/StatusBadge';

/**
 * Full-page (or hub-body) state screen: page not found, render error, role or edition lock, module information missing. One layout for
 * all of them: tone icon, optional state badge, title, one short message, optional (i) detail and at most one primary action.
 */
export default function StateScreen({
  icon: Icon,
  iconTone = 'neutral',
  badge,
  title,
  message,
  detail,
  actions,
  testId,
  embedded = false,
  role = 'alert',
  children,
}: {
  icon: LucideIcon;
  iconTone?: 'neutral' | 'warn' | 'danger' | 'info';
  badge?: { label: string; tone: BadgeTone };
  title: string;
  message?: React.ReactNode;
  /** Longer explanation, shown in an (i) next to the title. */
  detail?: React.ReactNode;
  /** Buttons or links; at most one primary. */
  actions?: React.ReactNode;
  testId: string;
  /** Drawn inside a hub body (under the tab row) instead of the whole page. */
  embedded?: boolean;
  role?: 'alert' | 'status';
  children?: React.ReactNode;
}) {
  const tone = { neutral: 'text-muted bg-surface-2', warn: 'text-warning bg-warning/10', danger: 'text-danger bg-danger/10', info: 'text-info bg-info/10' }[iconTone];
  return (
    <div className={`flex flex-1 items-center justify-center bg-background p-6 ${embedded ? 'min-h-[50vh]' : 'min-h-screen'}`} role={role} data-testid={testId}>
      <section className="w-full max-w-lg rounded-lg border border-border bg-surface p-6">
        <div className="flex items-start gap-4">
          <span className={`flex h-10 w-10 shrink-0 items-center justify-center rounded-full ${tone}`} aria-hidden="true">
            <Icon className="h-5 w-5" />
          </span>
          <div className="min-w-0 flex-1">
            {badge && <StatusBadge tone={badge.tone} label={badge.label} size="sm" className="mb-1.5" />}
            <div className="flex items-center gap-1.5">
              <h1 className="text-lg font-semibold text-foreground">{title}</h1>
              {detail && <InfoHint text={detail} side="bottom" />}
            </div>
            {message && <p className="mt-1 text-sm text-muted">{message}</p>}
            {children}
            {actions && <div className="mt-5 flex flex-wrap items-center gap-2">{actions}</div>}
          </div>
        </div>
      </section>
    </div>
  );
}

const LINK_BASE = 'inline-flex h-control-md items-center rounded-md px-4 text-sm font-medium';
const LINK_VARIANT = {
  primary: 'bg-primary text-primary-foreground hover:bg-primary-hover',
  secondary: 'border border-border-strong text-foreground hover:bg-surface-2',
};

/** A navigation link drawn as a button (same look as `Button` primary / secondary). */
export function StateLink({ href, variant = 'secondary', children }: { href: string; variant?: 'primary' | 'secondary'; children: React.ReactNode }) {
  return <Link href={href} className={`${LINK_BASE} ${LINK_VARIANT[variant]}`}>{children}</Link>;
}
