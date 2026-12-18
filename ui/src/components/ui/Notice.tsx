// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import { AlertTriangle, CheckCircle2, Clock, Info, type LucideIcon } from 'lucide-react';

/**
 * State notice: a short state sentence with a tone icon. The tone is carried by the icon (and, for a strip, by the strip's tint); the text
 * stays in the foreground colour, so state is never coloured plain text.
 *
 * variant "line": one line (icon + text), e.g. a note inside a dialog.
 * variant "strip": a tinted box holding one or more lines (pass `<Notice variant="line">` children); use one strip per pane for
 * "what is the state of this object" (escalated, delivery failing, mail server missing ...).
 *
 * Tones: ok | warn | danger | info | neutral (legacy success | warning are accepted and mapped).
 */
export type NoticeTone = 'ok' | 'warn' | 'danger' | 'info' | 'neutral';
type LegacyTone = 'success' | 'warning';

const LEGACY: Record<LegacyTone, NoticeTone> = { success: 'ok', warning: 'warn' };
const norm = (t: NoticeTone | LegacyTone): NoticeTone => (LEGACY as Record<string, NoticeTone>)[t] ?? (t as NoticeTone);

const ICON: Record<NoticeTone, { icon: LucideIcon; cls: string }> = {
  ok: { icon: CheckCircle2, cls: 'text-success' },
  warn: { icon: Clock, cls: 'text-warning' },
  danger: { icon: AlertTriangle, cls: 'text-danger' },
  info: { icon: Info, cls: 'text-info' },
  neutral: { icon: Info, cls: 'text-muted' },
};

const BOX: Record<NoticeTone, string> = {
  ok: 'border-success/25 bg-success/5',
  warn: 'border-warning/30 bg-warning/5',
  danger: 'border-danger/25 bg-danger/5',
  info: 'border-info/25 bg-info/5',
  neutral: 'border-border bg-surface-2',
};

const RANK: NoticeTone[] = ['danger', 'warn', 'info', 'ok', 'neutral'];

/** The most severe of a set of tones; a strip takes it so the whole state reads at a glance. */
export function worstTone(tones: Array<NoticeTone | LegacyTone | null | undefined | false>): NoticeTone {
  const set = new Set(tones.filter((x): x is NoticeTone | LegacyTone => !!x).map(norm));
  return RANK.find((x) => set.has(x)) ?? 'neutral';
}

export interface NoticeProps {
  tone: NoticeTone | LegacyTone;
  variant?: 'line' | 'strip';
  /** line: icon instead of the tone's default icon. */
  icon?: LucideIcon;
  /** line: text size (default sm). */
  size?: 'sm' | 'xs';
  /** alert for problems the user must act on, status for plain state. */
  role?: 'alert' | 'status';
  testId?: string;
  /** data-state attribute (for tests and walkers). */
  state?: string;
  className?: string;
  children: React.ReactNode;
}

export default function Notice({ tone, variant = 'line', icon, size = 'sm', role, testId, state, className = '', children }: NoticeProps) {
  const tn = norm(tone);
  if (variant === 'strip') {
    return (
      <div className={`space-y-1 rounded-md border px-3 py-2 ${BOX[tn]} ${className}`} role={role} data-testid={testId} data-state={state} data-notice="strip">
        {children}
      </div>
    );
  }
  const Icon = icon ?? ICON[tn].icon;
  return (
    <p className={`flex items-start gap-2 text-foreground ${size === 'xs' ? 'text-xs' : 'text-sm'} ${className}`} role={role} data-testid={testId} data-state={state} data-notice="line">
      <Icon className={`mt-0.5 h-3.5 w-3.5 shrink-0 ${ICON[tn].cls}`} aria-hidden="true" />
      <span className="min-w-0 flex-1">{children}</span>
    </p>
  );
}
