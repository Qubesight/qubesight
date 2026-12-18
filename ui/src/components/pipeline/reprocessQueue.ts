// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Reprocess the unrecognized queue with a parse rule (POST /api/v1/system/policies/reprocess). Used by the wizard's save step and the
// reprocess action in Your rules. The server does not delete the queued line itself: the worker deletes it after writing it as an event
// (with its first arrival time); the response waits for the worker's result for up to ~90 s.
import { apiErrorText } from '@/lib/apiError';

export type ReprocessResult = { reprocessed: number; written: number; remaining: number; pending: number };

const num = (v: unknown) => (typeof v === 'number' && Number.isFinite(v) ? v : Number(v) || 0);

/** Queued lines matching the pattern (whole queue); null when they cannot be counted. */
export async function countQueueMatches(pattern: string, policyType = 'PARSER_RULE'): Promise<number | null> {
  try {
    const res = await fetch('/api/v1/system/policies/reprocess', {
      method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ pattern, policy_type: policyType, count_only: true }),
    });
    if (!res.ok) return null;
    return num((await res.json())?.matched);
  } catch {
    return null;
  }
}

/** Reprocesses the matching queued lines; throws an Error carrying the error text. */
export async function reprocessQueue(pattern: string, policyType = 'PARSER_RULE'): Promise<ReprocessResult> {
  const res = await fetch('/api/v1/system/policies/reprocess', {
    method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ pattern, policy_type: policyType }),
  });
  const body = await res.text().catch(() => '');
  if (!res.ok) throw new Error(apiErrorText(body) || `HTTP ${res.status}`);
  let j: Record<string, unknown> = {};
  try { j = JSON.parse(body); } catch { /* empty body */ }
  return { reprocessed: num(j.reprocessed), written: num(j.written), remaining: num(j.remaining), pending: num(j.pending) };
}

/** One-sentence summary of the result (written / left in the queue / not processed yet). */
export function reprocessSummary(t: (k: string, v?: Record<string, string | number>) => string, r: ReprocessResult): string {
  if (r.reprocessed === 0) return t('sysPol.reprocessNone');
  const parts = [t('sysPol.reprocessResult', { written: r.written, remaining: r.remaining })];
  if (r.pending > 0) parts.push(t('sysPol.reprocessPending', { n: r.pending }));
  return parts.join(' ');
}
