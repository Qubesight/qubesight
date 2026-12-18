// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Network-level failed requests (fetch TypeError: server unreachable or the browser rejected the TLS handshake) are announced from one place.
// When the UI certificate the browser accepted changes, new connections are rejected; pages only see this as generic errors such as "Module info could not be loaded".
// CertTrustBanner listens for this event and shows the cause and the fix.

export const NETWORK_ERROR_EVENT = 'qubesight:network-error';
// A 403 from an API call may mean the account's role was changed by an administrator: the session provider reads the session again
// (at most once a minute, lib/publicPaths.ts). Sign-in endpoints are left out; they answer for the session itself.
export const FORBIDDEN_EVENT = 'qubesight:forbidden';

type FetchHost = {
  fetch: typeof fetch;
  location?: { origin: string };
  dispatchEvent?: (e: Event) => boolean;
  __qsNetWatch?: boolean;
};

function rawUrl(input: RequestInfo | URL): string {
  return typeof input === 'string' ? input : input instanceof URL ? input.href : input.url;
}

function sameOrigin(input: RequestInfo | URL, origin: string): boolean {
  const raw = rawUrl(input);
  if (raw.startsWith('/')) return !raw.startsWith('//');
  try {
    return new URL(raw).origin === origin;
  } catch {
    return false;
  }
}

/** Same-origin API path outside /api/v1/auth/ (where a 403 is worth a session re-read). */
function apiPathForForbidden(input: RequestInfo | URL, origin: string): boolean {
  try {
    const path = new URL(rawUrl(input), origin).pathname;
    return path.startsWith('/api/') && !path.startsWith('/api/v1/auth/');
  } catch {
    return false;
  }
}

/**
 * Wraps fetch: if a same-origin request fails with a network error (not an abort) NETWORK_ERROR_EVENT is dispatched; the error is passed
 * on unchanged. A same-origin API answer 403 dispatches FORBIDDEN_EVENT; the response is passed on unchanged.
 */
export function installNetworkErrorWatch(host: FetchHost | undefined = typeof window !== 'undefined' ? (window as unknown as FetchHost) : undefined): void {
  if (!host || host.__qsNetWatch || typeof host.fetch !== 'function') return;
  host.__qsNetWatch = true;
  const original = host.fetch.bind(host);
  host.fetch = (input: RequestInfo | URL, init?: RequestInit) =>
    original(input, init).then((res) => {
      if (res.status === 403 && host.location && sameOrigin(input, host.location.origin) && apiPathForForbidden(input, host.location.origin)) {
        host.dispatchEvent?.(new Event(FORBIDDEN_EVENT));
      }
      return res;
    }, (err: unknown) => {
      const aborted = (err instanceof DOMException && err.name === 'AbortError') || init?.signal?.aborted;
      if (!aborted && err instanceof TypeError && host.location && sameOrigin(input, host.location.origin)) {
        host.dispatchEvent?.(new Event(NETWORK_ERROR_EVENT));
      }
      throw err;
    });
}
