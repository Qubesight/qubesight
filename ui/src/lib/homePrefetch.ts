// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// The first three reads of the Activity summary (Dashboards, first tab; also where "/" lands), started BEFORE the screen's own code has
// arrived. On a slow or far link the screen's script takes several round trips to load; the data is then already there (client cache) or on
// its way (lib/api.ts shares the read in flight), so the cards are drawn with the first paint instead of after another round trip.
// The answers go through the normal client cache: same keys, same sign-out clearing, nothing kept anywhere else.

import { fetchWithRetry } from '@/lib/api';
import { readCsrfToken } from '@/lib/csrf';

/** The default window of the Activity summary (24 hours): the three reads its first paint needs. */
export const HOME_FIRST_READS = [
  '/api/v1/analytics/heatmap?hours=24',
  '/api/v1/analytics/overview?hours=24',
  '/api/v1/analytics/home-posture?hours=24',
] as const;

/** A copy this young needs no second read right away (the summary's 15 s refresh takes over). */
export const HOME_PREFETCH_FRESH_MS = 5000;

/**
 * How the first reads are asked, by the prefetch AND by the screen itself: an answer of the last few seconds is used as it is, a read still
 * in flight is joined (same request shape, lib/api.ts), anything older is read from the server. So the screen never repeats a read the
 * prefetch has just made, whichever of the three has arrived and whichever has not.
 */
export const HOME_FIRST_READ = { cacheTtlMs: HOME_PREFETCH_FRESH_MS } as const;

/**
 * Starts the three reads. Nothing is asked when no session can exist (no CSRF cookie: signed out), so the sign-in page never causes a 401
 * here. Errors are ignored: the screen's own read reports them.
 */
export function prefetchHomeSummary(): void {
  if (typeof window === 'undefined') return;
  if (!readCsrfToken()) return;
  for (const u of HOME_FIRST_READS) void fetchWithRetry(u, HOME_FIRST_READ).catch(() => null);
}
