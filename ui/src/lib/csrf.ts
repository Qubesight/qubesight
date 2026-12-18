// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// CSRF header: state-changing requests made with the session cookie (POST/PUT/PATCH/DELETE) need an X-CSRF-Token header on the server (double-submit cookie).
// Bare fetch() calls in older pages did not add this header and got 403 csrf_invalid (e.g. Filebeat key, Guardium recheck,
// integration/policy saves). The header is now added in one place for same-origin /api/ requests (installCsrfFetch);
// fetchWithRetry and logout also read the token from here.

export const CSRF_HEADER = 'X-CSRF-Token';
const CSRF_COOKIE = 'qubesight_csrf';
const SAFE_METHODS = new Set(['GET', 'HEAD', 'OPTIONS']);

/** CSRF token from the readable cookie (else the one stored at login); null outside the browser. */
export function readCsrfToken(): string | null {
  if (typeof document !== 'undefined') {
    const match = document.cookie.match(new RegExp(`(?:^|;\\s*)${CSRF_COOKIE}=([^;]+)`));
    if (match && match[1]) return decodeURIComponent(match[1]);
  }
  if (typeof localStorage !== 'undefined') {
    try {
      return localStorage.getItem('qubesight_csrf') || localStorage.getItem('csrf_token');
    } catch {
      /* storage unavailable */
    }
  }
  return null;
}

function requestMethod(input: RequestInfo | URL, init?: RequestInit): string {
  if (init?.method) return init.method.toUpperCase();
  if (typeof Request !== 'undefined' && input instanceof Request) return input.method.toUpperCase();
  return 'GET';
}

function requestUrl(input: RequestInfo | URL): string {
  if (typeof input === 'string') return input;
  if (typeof URL !== 'undefined' && input instanceof URL) return input.href;
  return (input as Request).url;
}

/** Is this a state-changing request to a same-origin /api/ path? */
function needsCsrf(input: RequestInfo | URL, init: RequestInit | undefined, origin: string): boolean {
  if (SAFE_METHODS.has(requestMethod(input, init))) return false;
  try {
    const url = new URL(requestUrl(input), origin);
    return url.origin === origin && url.pathname.startsWith('/api/');
  } catch {
    return false;
  }
}

/** Adds the CSRF header if missing; a header supplied by the caller is always kept. */
function withCsrf(input: RequestInfo | URL, init: RequestInit | undefined, token: string): [RequestInfo | URL, RequestInit | undefined] {
  const isRequest = typeof Request !== 'undefined' && input instanceof Request;
  const headers = new Headers(init?.headers ?? (isRequest ? (input as Request).headers : undefined));
  if (headers.has(CSRF_HEADER)) return [input, init];
  headers.set(CSRF_HEADER, token);
  if (isRequest && !init) return [new Request(input as Request, { headers }), undefined];
  return [input, { ...init, headers }];
}

// Told after every state-changing /api/ request made with fetch (whatever helper sent it): lib/api.ts stops sharing reads that began before it.
const changeListeners = new Set<(url: string) => void>();
export function onApiChange(fn: (url: string) => void): () => void {
  changeListeners.add(fn);
  return () => { changeListeners.delete(fn); };
}
function tellChange(url: string): void {
  changeListeners.forEach((fn) => { try { fn(url); } catch { /* a listener must not break the request */ } });
}

interface FetchHost {
  fetch: typeof fetch;
  location?: { origin: string };
  __qsCsrfFetch?: boolean;
}

/** Wraps window.fetch once: adds the CSRF header to same-origin /api/ state-changing requests. */
export function installCsrfFetch(host: FetchHost | undefined = typeof window !== 'undefined' ? (window as unknown as FetchHost) : undefined): void {
  if (!host || host.__qsCsrfFetch || typeof host.fetch !== 'function') return;
  host.__qsCsrfFetch = true;
  const original = host.fetch.bind(host);
  host.fetch = (input: RequestInfo | URL, init?: RequestInit) => {
    const origin = host.location?.origin || '';
    if (!origin || !needsCsrf(input, init, origin)) return original(input, init);
    const url = requestUrl(input);
    const told = (p: Promise<Response>) => { p.then(() => tellChange(url), () => tellChange(url)); return p; };
    const token = readCsrfToken();
    if (!token) return told(original(input, init));
    const [nextInput, nextInit] = withCsrf(input, init, token);
    return told(original(nextInput, nextInit));
  };
}
