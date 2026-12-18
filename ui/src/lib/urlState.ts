// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/**
 * Changing address state on the same page (tab, sub-tab, filter, selected record) with `history.replaceState`, without going to the server.
 * Next 15 syncs this call with the router; `useSearchParams` updates immediately and a click responds in the same frame ("respond first").
 */
export function replaceUrl(href: string): void {
  if (typeof window === 'undefined') return;
  window.history.replaceState(null, '', href);
}
