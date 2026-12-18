// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

import React from 'react';
import StatusBadge from '@/components/ui/StatusBadge';
import type { IgnoreEvidence, IgnoreSettings, IgnoreTuple } from './types';

/** "APP_BATCH @ 192.0.2.10 (java)" */
export function tupleLabel(tp: IgnoreTuple): string {
  let s = tp.db_user || '—';
  if (tp.client_ip) s += ` @ ${tp.client_ip}`;
  if (tp.source_program) s += ` (${tp.source_program})`;
  return s;
}

/** Values Guardium writes instead of an empty field: the server treats them as empty (cleanTupleField), so the preview does the same. */
const PLACEHOLDERS = new Set(['', 'n/a', 'na', 'null', 'none', '?', 'unknown']);

function cleanTupleField(v?: string): string {
  const t = (v || '').trim();
  return PLACEHOLDERS.has(t.toLowerCase()) ? '' : t;
}

/** Guardium tuple member: Client IP, Src App., DB User, Server IP, Svc. Name joined by the separator (an empty field or placeholder becomes the % wildcard). The server builds the same format. */
function tupleMember(tp: IgnoreTuple, sep = '+'): string {
  const w = (v?: string) => cleanTupleField(v) || '%';
  return [w(tp.client_ip), w(tp.source_program), w(tp.db_user), w(tp.server_ip), w(tp.service_name)].join(sep || '+');
}

export function settingsMember(tp: IgnoreTuple, s?: Pick<IgnoreSettings, 'member_separator'>): string {
  return tupleMember(tp, s?.member_separator || '+');
}

/** Activity summary of a proposal (hourly volume, factor, share) as parts for a short text. */
export function activityParts(ev?: IgnoreEvidence) {
  if (!ev || ev.recent_per_hour === undefined) return null;
  return { perHour: ev.recent_per_hour, ratio: ev.ratio, share: ev.share_percent, isNew: !!ev.new_tuple, hours: ev.window_hours ?? 0 };
}

export const HARD_REASONS = ['db_user_missing', 'too_broad', 'bad_chars', 'bad_client_ip'];

/** A tuple without client IP or without source program widens to all clients / programs of that user (the server flags it "incomplete_tuple": review required). */
export function isIncompleteTuple(tp: IgnoreTuple): boolean {
  const noIP = !cleanTupleField(tp.client_ip);
  const noProg = !cleanTupleField(tp.source_program);
  return noIP !== noProg;
}

/** Review reasons as badges. `short` gives the badge text (tables); the full `label` text is the tooltip. */
export function ReasonPills({ reasons, label, short }: { reasons: string[]; label: (code: string) => string; short?: (code: string) => string }) {
  if (!reasons || reasons.length === 0) return null;
  return (
    <span className="inline-flex flex-wrap gap-1">
      {reasons.map((r) => (
        <StatusBadge key={r} tone={HARD_REASONS.includes(r) ? 'danger' : 'warn'} label={short ? short(r) : label(r)} title={label(r)} />
      ))}
    </span>
  );
}
