// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Percentages on dashboard cards that the client computes from two numbers. A share is never drawn above 100 % or below 0 %: when the two
// numbers do not agree (a part larger than the whole, a negative part, no whole) the answer is null and the card shows a dash.

/** part / whole as a percentage in 0..100, or null when the numbers do not make a valid share. */
export function safePct(part: number, whole: number): number | null {
  if (!Number.isFinite(part) || !Number.isFinite(whole) || whole <= 0 || part < 0 || part > whole) return null;
  return (part / whole) * 100;
}

export interface PostureLike { sql_events?: number; normal?: number; watched?: number; critical?: number; clamped?: boolean }

/** Do the posture numbers of the window agree? False when the server says it corrected them (`clamped`), a part exceeds the SQL events, or the parts do not add up to them. */
export function postureConsistent(p: PostureLike | null | undefined): boolean {
  if (!p) return false;
  const total = Number(p.sql_events ?? 0);
  const parts = [Number(p.normal ?? 0), Number(p.watched ?? 0), Number(p.critical ?? 0)];
  if (p.clamped === true) return false;
  if (!Number.isFinite(total) || parts.some((x) => !Number.isFinite(x) || x < 0 || x > total)) return false;
  return parts[0] + parts[1] + parts[2] === total;
}
