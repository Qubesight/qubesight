// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import { valueLabel } from '@/lib/values';

/**
 * Status badge: every product state (enabled, running, failed, severity, mode) is drawn with this one component, never as coloured
 * plain text. A badge is a small tinted pill with a dot (or an icon) and a short label; the colour says the tone, the label says the state.
 *
 * Tones: ok | warn | danger | info | neutral | running. The older names success | warning | primary are accepted and mapped.
 * Tone comes from `tone`, or from `status` through STATE_TONES (one table for the whole product, see statusTone()).
 */
export type BadgeTone = 'ok' | 'warn' | 'danger' | 'info' | 'neutral' | 'running';
type LegacyTone = 'success' | 'warning' | 'primary';

const LEGACY: Record<LegacyTone, BadgeTone> = { success: 'ok', warning: 'warn', primary: 'info' };

const TONE_CLASS: Record<BadgeTone, string> = {
  ok: 'bg-success/10 text-success border-success/25',
  warn: 'bg-warning/10 text-warning border-warning/30',
  danger: 'bg-danger/10 text-danger border-danger/25',
  info: 'bg-info/10 text-info border-info/25',
  running: 'bg-primary/10 text-primary border-primary/25',
  neutral: 'bg-surface-2 text-muted border-border-strong',
};

/**
 * Product state -> tone. Keys are lower-case state codes as the API sends them. Add a state here, not in a screen.
 */
export const STATE_TONES: Record<string, BadgeTone> = {
  // health / connectivity
  online: 'ok',
  connected: 'ok',
  healthy: 'ok',
  ok: 'ok',
  success: 'ok',
  done: 'ok',
  passed: 'ok',
  enabled: 'ok',
  on: 'ok',
  active: 'ok',
  offline: 'danger',
  error: 'danger',
  failed: 'danger',
  critical: 'danger',
  high: 'danger',
  rejected: 'danger',
  expired: 'danger',
  idle: 'warn',
  warning: 'warn',
  warn: 'warn',
  medium: 'warn',
  paused: 'warn',
  degraded: 'warn',
  skipped_budget: 'warn',
  skipped_paused: 'warn',
  tools_failed: 'warn',
  capped: 'warn',
  unresolved: 'warn',
  approval: 'warn',
  automatic: 'ok',
  // person tickets (a ticket in state "open" has not been mailed yet: neutral by default)
  awaiting_reply: 'warn',
  follow_up_sent: 'warn',
  reminded: 'warn',
  replied: 'info',
  escalated: 'danger',
  closed: 'ok',
  sent: 'ok',
  // alerts (raised alert status, report-alert evaluation state, notification delivery). An open alert is "alert_open": a person
  // ticket in state "open" stays neutral, so the alert code is namespaced.
  alert_open: 'danger',
  acknowledged: 'warn',
  resolved: 'ok',
  fired: 'warn',
  steady: 'warn',
  clear: 'ok',
  snoozed: 'info',
  quiet: 'info',
  notice: 'warn',
  dead: 'danger',
  sending: 'running',
  // stream sources (connector, worker and allow-list states)
  connected_no_metadata: 'warn',
  paused_license: 'warn',
  paused_disk: 'warn',
  not_in_list: 'warn',
  listening: 'ok',
  configured: 'ok',
  verified: 'ok',
  // checks, drills, jobs and zone-loss verdicts (backup / DR); assurance answers and inventory runs
  pass: 'ok',
  fail: 'danger',
  partial: 'warn',
  succeeded: 'ok',
  interrupted: 'danger',
  restored: 'neutral',
  continues: 'ok',
  outage: 'danger',
  // change reconciliation (a change against approved change tickets)
  matched: 'ok',
  confirmed: 'ok',
  candidate: 'warn',
  unapproved: 'danger',
  accepted: 'neutral',
  // in progress
  running: 'running',
  queued: 'running',
  pending: 'running',
  syncing: 'running',
  restoring: 'running',
  // informational / off
  discovered: 'info',
  info: 'info',
  low: 'info',
  preview: 'neutral',
  disabled: 'neutral',
  off: 'neutral',
  cancelled: 'neutral',
  stopped: 'neutral',
  unknown: 'neutral',
  skipped_empty: 'neutral',
  // source health and login heartbeat
  silent: 'danger',
  sparse_ok: 'info',
  attention: 'warn',
  missing: 'danger',
  account: 'danger',
  unreachable: 'warn',
  // sensitive data (scan targets, scan/analysis runs, masking rules)
  unchanged: 'neutral',
  needs_credentials: 'warn',
  ready: 'info',
  scanning: 'running',
  ignored: 'neutral',
  unsupported: 'neutral',
  applied: 'ok',
  exported: 'info',
  drift: 'danger',
  unchecked: 'neutral',
};

/** Tone of a product state code (unknown codes are neutral). */
export function statusTone(state: string | undefined | null): BadgeTone {
  return STATE_TONES[(state ?? '').toLowerCase().trim()] ?? 'neutral';
}

function normTone(t: BadgeTone | LegacyTone): BadgeTone {
  return (LEGACY as Record<string, BadgeTone>)[t] ?? (t as BadgeTone);
}

export interface StatusBadgeProps {
  /** State code (translated through the value dictionary) or already translated text. */
  status?: string;
  /** Explicit label; wins over the translated `status`. */
  label?: React.ReactNode;
  tone?: BadgeTone | LegacyTone;
  /** Icon instead of the dot (lucide icon component). */
  icon?: React.ElementType;
  /** Draw the dot (default true; ignored when `icon` is given). */
  dot?: boolean;
  size?: 'sm' | 'md';
  /** Kept for API compatibility; badges do not animate. */
  pulse?: boolean;
  title?: string;
  className?: string;
  testId?: string;
}

export default function StatusBadge({ status, label, tone, icon: Icon, dot = true, size = 'sm', pulse = false, title, className = '', testId }: StatusBadgeProps) {
  const resolved: BadgeTone = tone ? normTone(tone) : statusTone(status);
  const text = label ?? (status ? valueLabel('status', status) : '—');
  const sizeClasses = size === 'md' ? 'h-6 px-2.5 text-xs' : 'h-5 px-2 text-xs';
  return (
    <span
      title={title}
      data-pulse={pulse ? '1' : undefined}
      data-tone={resolved}
      data-testid={testId}
      className={`inline-flex max-w-full items-center gap-1.5 whitespace-nowrap rounded-full border font-medium leading-none select-none ${sizeClasses} ${TONE_CLASS[resolved]} ${className}`}
    >
      {Icon ? <Icon className="h-3 w-3 shrink-0" aria-hidden="true" /> : dot ? <span className="h-1.5 w-1.5 shrink-0 rounded-full bg-current" aria-hidden="true" /> : null}
      <span className="truncate">{text}</span>
    </span>
  );
}
