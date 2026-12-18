// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

import { pickText } from './enText';

/** Masking capability (availability.capabilities[]): if the capability check fails on an allowed engine it is shown in the "Setup required" group. */
export interface Cap { target_id: string; target_name: string; engine: string; db: string; method: string; state: string; available: boolean; reason?: string; reason_en?: string; fix?: string; fix_en?: string; needs_restart?: boolean;
  /** Technical cause (driver error) behind a short reason; shown only on request. */
  detail?: string }
export interface EventRow { id: number; rule_id?: number; target_id: string; action: string; actor: string; outcome: string; ddl: string[]; details: Record<string, any>; at: string }

/** Detail of a history row: the command, else the error, else the drift type/detail (so a "drift admin failure" row is not left empty). */
export function eventDetail(e: EventRow, locale: string, label: (kind: string) => string, fallback: string): string {
  const d = e.details || {};
  if (e.ddl && e.ddl[0]) return e.ddl[0];
  const err = pickText(locale, d.error, d.error_en);
  if (err) return err;
  const det = pickText(locale, d.detail, d.detail_en);
  if (d.kind) return det ? `${label(String(d.kind))}: ${det}` : label(String(d.kind));
  if (det) return det;
  const note = pickText(locale, d.note, d.note_en);
  return note || fallback;
}

/** Capabilities that need setup: allowed engine + capability missing (state "none" = engine not allowed, never shown) and not available. */
export function needsSetupCaps(caps: Cap[] | undefined): Cap[] {
  return (caps || []).filter((c) => !c.available && c.state !== 'none' && c.state !== 'unreachable');
}

/** Data sources whose server is unreachable: not a setup gap, listed separately. */
export function unreachableCaps(caps: Cap[] | undefined): Cap[] {
  return (caps || []).filter((c) => !c.available && c.state === 'unreachable');
}
