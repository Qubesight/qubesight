// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

import { getCached, setCached, getCacheETag, invalidateRelatedCache } from './cache';
import { translate } from '@/i18n';
import { CSRF_HEADER, onApiChange, readCsrfToken } from './csrf';
import { localizeApiBody, localizeApiErrorText } from './apiError';

interface FetchWithRetryOptions extends RequestInit {
  /**
   * If true, forces a network fetch bypassing cache lookup.
   * The new response will still update the cache.
   */
  bypassCache?: boolean;
  /**
   * If true, returns cached data immediately if valid.
   */
  useCache?: boolean;
  /**
   * Custom TTL in milliseconds (default: 60,000ms for GET)
   */
  cacheTtlMs?: number;
  /**
   * Only retry mutations (POST/PUT/DELETE/PATCH) if idempotency is explicitly declared.
   * Non-idempotent mutations are never retried automatically to prevent duplicate side-effects.
   */
  idempotent?: boolean;
  /**
   * Custom timeout in milliseconds (default: 15,000ms).
   */
  timeoutMs?: number;
  /**
   * Override maximum retries (default: 3 for GET/idempotent, 0 for standard mutations).
   */
  maxRetries?: number;
}

function generateRequestId(): string {
  if (typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function') {
    return crypto.randomUUID();
  }
  return `req-${Date.now()}-${Math.random().toString(36).substring(2, 9)}`;
}

function createRequestSignal(
  parentSignal: AbortSignal | null | undefined,
  timeoutMs: number,
): { signal: AbortSignal; cleanup: () => void } {
  const controller = new AbortController();
  const onParentAbort = () => controller.abort(parentSignal?.reason);

  if (parentSignal?.aborted) {
    controller.abort(parentSignal.reason);
  } else {
    parentSignal?.addEventListener('abort', onParentAbort, { once: true });
  }

  const timeout = setTimeout(() => controller.abort(new Error(translate('i18nExtra.lib.timeout'))), timeoutMs);
  return {
    signal: controller.signal,
    cleanup: () => {
      clearTimeout(timeout);
      parentSignal?.removeEventListener('abort', onParentAbort);
    },
  };
}

interface FetchWithRetryResult<T = any> {
  data: T | null;
  error: string | null;
  status: number;
  ok: boolean;
  fromCache?: boolean;
  stale?: boolean;
  durationMs?: number;
  requestId?: string;
  /** The parsed JSON body of a refused request (non-2xx), when it had one: screens read the server's `code` and detail from it. `data` stays null. */
  errorBody?: any;
}

/** Fired on window after every successful non-GET request; the Decision Center counters listen and refetch the server's numbers. */
export const DATA_CHANGED_EVENT = 'qs:data-changed';

/**
 * Safe fetch utility with automatic cache integration, mutation invalidation,
 * and exponential backoff retry for:
 * - HTTP 429 (Rate Limit)
 * - HTTP 500, 502, 503, 504 (Server Transient Errors, GET or idempotent only)
 * - Network failures / restarts
 */
export async function fetchWithRetry<T = any>(
  url: string,
  options?: FetchWithRetryOptions,
  maxRetries = 3,
  delayMs = 1000
): Promise<FetchWithRetryResult<T>> {
  const key = shareKey(url, options, maxRetries);
  if (key === null) return fetchOnce<T>(url, options, maxRetries, delayMs);
  const running = inFlightGets.get(key);
  if (running) {
    // The same read is already on its way (two components showing the same figure, a prefetch started before the screen's own code arrived):
    // one request serves both. The joiner gets its own copy of the body, so neither can change what the other draws.
    const r = (await running) as FetchWithRetryResult<T>;
    return { ...r, data: cloneBody(r.data) };
  }
  const p = fetchOnce<T>(url, options, maxRetries, delayMs).finally(() => {
    if (inFlightGets.get(key) === p) inFlightGets.delete(key);
  });
  inFlightGets.set(key, p);
  return p;
}

// Reads in flight, by request shape. Only plain GETs are shared: no abort signal (one caller's abort must not end the other's read), no body,
// no caller headers. A forced read (bypassCache) never joins a read that may be answered from the client cache.
const inFlightGets = new Map<string, Promise<FetchWithRetryResult<any>>>();

// Any state-changing request (also the ones sent with a bare fetch) ends the sharing of reads that began before it finished: a caller that
// asks after a change gets a read that started after it.
onApiChange((url) => { if (!isReadOnlyPost(url)) inFlightGets.clear(); });

function shareKey(url: string, o: FetchWithRetryOptions | undefined, maxRetries: number): string | null {
  if ((o?.method || 'GET').toUpperCase() !== 'GET') return null;
  if (o?.signal || o?.body || o?.headers) return null;
  return [o?.bypassCache ? 'f' : 'c', o?.useCache === false ? 'n' : 'u', o?.cacheTtlMs ?? '', o?.timeoutMs ?? '', o?.maxRetries ?? maxRetries, url].join('|');
}

function cloneBody<T>(data: T): T {
  if (data === null || typeof data !== 'object') return data;
  try { return typeof structuredClone === 'function' ? structuredClone(data) : (JSON.parse(JSON.stringify(data)) as T); } catch { return data; }
}

/** Number of reads in flight that a second caller could join (tests). */
export function sharedReadsInFlight(): number { return inFlightGets.size; }

/**
 * POST endpoints that only READ (a report is executed, nothing is stored): they change no list on the server, so they neither drop cached
 * lists nor tell the Decision Center counters to read everything again. Before this the home page's "latest activity" card made every
 * counter in the menu and the header refetch after each of its reads.
 */
export function isReadOnlyPost(url: string): boolean {
  const path = url.split('?')[0];
  return path.endsWith('/reports/execute');
}

async function fetchOnce<T = any>(
  url: string,
  options?: FetchWithRetryOptions,
  maxRetries = 3,
  delayMs = 1000
): Promise<FetchWithRetryResult<T>> {
  const method = (options?.method || 'GET').toUpperCase();
  const isGet = method === 'GET';
  const effectiveMaxRetries = options?.maxRetries ?? (isGet || options?.idempotent ? maxRetries : 0);
  const startTime = typeof performance !== 'undefined' ? performance.now() : Date.now();

  const headers = new Headers(options?.headers || {});
  let reqId = headers.get('X-Request-ID');
  if (!reqId) {
    reqId = generateRequestId();
    headers.set('X-Request-ID', reqId);
  }

  // Attach CSRF token for mutations when running in browser
  if (!isGet && !headers.has(CSRF_HEADER)) {
    const csrfToken = readCsrfToken();
    if (csrfToken) headers.set(CSRF_HEADER, csrfToken);
  }

  // Check cache first for GET requests unless bypassed or explicitly disabled
  if (isGet && options?.useCache !== false && !options?.bypassCache) {
    const cached = getCached<T>(url, options?.cacheTtlMs);
    if (cached !== null) {
      return { data: localizeApiBody(cached), error: null, status: 200, ok: true, fromCache: true, durationMs: 0, requestId: reqId };
    }
  }

  let attempt = 0;

  while (attempt <= effectiveMaxRetries) {
    const requestSignal = createRequestSignal(options?.signal, options?.timeoutMs ?? 15000);
    try {
      const fetchOptions: RequestInit = {
        ...options,
        headers,
        credentials: options?.credentials || 'include',
        signal: requestSignal.signal,
      };
      const res = await fetch(url, fetchOptions);
      const durationMs = Math.round((typeof performance !== 'undefined' ? performance.now() : Date.now()) - startTime);
      const serverReqId = res.headers.get('X-Request-ID') || reqId;

      if (durationMs > 500) {
        console.warn(`[Qubesight Perf] Yavaş API yanıtı: ${method} ${url} ${durationMs}ms (req_id=${serverReqId})`);
      }

      if (res.ok) {
        try {
          const json = await res.json();

          // Automatically cache successful GET responses
          if (isGet && options?.useCache !== false) {
            setCached(url, json, options?.cacheTtlMs);
          } else if (!isGet && !isReadOnlyPost(url)) {
            // A read that started before this change must not answer a caller that asks after it.
            inFlightGets.clear();
            // Mutation succeeded (POST, PUT, DELETE, PATCH) - invalidate related caches
            invalidateRelatedCache(url);
            // A decision, mark or close may change what waits for a person: the Decision Center counters refetch at once.
            if (typeof window !== 'undefined') window.dispatchEvent(new Event(DATA_CHANGED_EVENT));
          }

          // Bilingual response: the raw body is cached; the caller gets the text in the selected language (message_en -> message ...).
          return { data: localizeApiBody(json), error: null, status: res.status, ok: true, durationMs, requestId: serverReqId };
        } catch {
          return { data: null, error: translate('i18nExtra.lib.invalidJson'), status: res.status, ok: true, durationMs, requestId: serverReqId };
        }
      }

      if (res.status === 401) {
        if (typeof window !== 'undefined') {
          window.dispatchEvent(new CustomEvent('qubesight:unauthorized'));
        }
        const text = await res.text().catch(() => '');
        return {
          data: null,
          error: localizeApiErrorText(text) || translate('i18nExtra.lib.unauthorized'),
          status: 401,
          ok: false,
          durationMs,
          requestId: serverReqId,
        };
      }

      // Retry on 429 (Rate Limit) and 5xx (Server Errors) ONLY if GET or explicitly idempotent
      if ([429, 500, 502, 503, 504].includes(res.status) && attempt < effectiveMaxRetries) {
        attempt++;
        const backoff = Math.min(delayMs * Math.pow(1.5, attempt - 1), 5000);
        console.warn(`[Qubesight API] ${url} ${res.status} döndü. ${backoff}ms sonra tekrar deneniyor (deneme ${attempt}/${effectiveMaxRetries})...`);
        await new Promise((r) => setTimeout(r, backoff));
        continue;
      }

      // Bilingual error body: when the UI is English, the "_en" counterparts of error/message/detail are written.
      const rawText = await res.text().catch(() => '');
      const text = localizeApiErrorText(rawText);
      let errorBody: any;
      try { const j = JSON.parse(rawText); if (j && typeof j === 'object') errorBody = localizeApiBody(j); } catch { /* not JSON: only the text is known */ }

      // On server error, if we have a stale cached copy, return it as fallback but mark it stale
      if (isGet) {
        const fallback = getCached<T>(url);
        if (fallback !== null) {
          console.warn(`[Qubesight API] ${url} hata aldı (${res.status}), eski önbellek verisi sunuluyor.`);
          return {
            data: localizeApiBody(fallback),
            error: text || translate('i18nExtra.lib.serverErrorStale', { status: res.status }),
            status: res.status,
            ok: false,
            fromCache: true,
            stale: true,
            durationMs,
            requestId: serverReqId,
          };
        }
      }

      return { data: null, error: text || `HTTP ${res.status}`, status: res.status, ok: false, durationMs, requestId: serverReqId, errorBody };
    } catch (err: any) {
      if (attempt < effectiveMaxRetries) {
        attempt++;
        const backoff = Math.min(delayMs * Math.pow(1.5, attempt - 1), 5000);
        console.warn(`[Qubesight API] ${url} bağlantı hatası: ${err.message}. ${backoff}ms sonra tekrar deneniyor...`);
        await new Promise((r) => setTimeout(r, backoff));
        continue;
      }

      const durationMs = Math.round((typeof performance !== 'undefined' ? performance.now() : Date.now()) - startTime);

      // If network fails completely, check if we have a cached version
      if (isGet) {
        const fallback = getCached<T>(url);
        if (fallback !== null) {
          console.warn(`[Qubesight API] ${url} bağlantı hatası, eski önbellek verisi sunuluyor.`);
          return {
            data: localizeApiBody(fallback),
            error: err.message || translate('i18nExtra.lib.connectionErrorStale'),
            status: 0,
            ok: false,
            fromCache: true,
            stale: true,
            durationMs,
            requestId: reqId,
          };
        }
      }

      return { data: null, error: err.message || translate('i18nExtra.lib.connectionError'), status: 0, ok: false, durationMs, requestId: reqId };
    } finally {
      requestSignal.cleanup();
    }
  }

  const durationMs = Math.round((typeof performance !== 'undefined' ? performance.now() : Date.now()) - startTime);
  return { data: null, error: translate('i18nExtra.lib.maxRetries'), status: 500, ok: false, durationMs, requestId: reqId };
}

interface SWROptions<T = any> extends RequestInit {
  /**
   * Called immediately if valid cached data exists (0ms render).
   */
  onCached?: (data: T) => void;
  /**
   * Called when fresh data arrives from server (if changed or first fetch).
   */
  onFresh?: (data: T) => void;
  /**
   * Called if server error occurs and no cache available.
   */
  onError?: (error: string) => void;
  /**
   * Custom TTL for cache in milliseconds (default: 60,000ms)
   */
  cacheTtlMs?: number;
  /**
   * If true, bypasses local cache check and forces revalidation.
   */
  bypassCache?: boolean;
}

interface SWRResult<T = any> {
  data: T | null;
  error: string | null;
  fromCache: boolean;
  status: number;
  durationMs?: number;
  requestId?: string;
}

/**
 * Best-Practice Stale-While-Revalidate (SWR) fetch helper:
 * 1. Immediately notifies caller with cached data if available (0ms render).
 * 2. Background-revalidates with ETag (If-None-Match).
 * 3. On 304 Not Modified: zero transfer, preserves UI state.
 * 4. On 200 OK: writes to cache and updates caller smoothly if data changed.
 */
export async function fetchWithSWR<T = any>(
  url: string,
  options?: SWROptions<T>
): Promise<SWRResult<T>> {
  const startTime = typeof performance !== 'undefined' ? performance.now() : Date.now();
  const cached = !options?.bypassCache ? getCached<T>(url, options?.cacheTtlMs) : null;
  const existingETag = getCacheETag(url);

  // 1. If we have valid cached data in local memory/storage, immediately deliver it (0ms)
  if (cached !== null) {
    try {
      options?.onCached?.(localizeApiBody(cached));
    } catch (e) {
      console.error('[fetchWithSWR] onCached callback error:', e);
    }
  }

  const headers = new Headers(options?.headers || {});
  let reqId = headers.get('X-Request-ID');
  if (!reqId) {
    reqId = generateRequestId();
    headers.set('X-Request-ID', reqId);
  }

  try {
    // CRITICAL: Only send If-None-Match if we actually have local cached data to fallback to!
    if (existingETag && cached !== null && !options?.bypassCache) {
      headers.set('If-None-Match', existingETag);
    }

    let res = await fetch(url, {
      ...options,
      headers,
      credentials: options?.credentials || 'include',
    });

    const durationMs = Math.round((typeof performance !== 'undefined' ? performance.now() : Date.now()) - startTime);
    const serverReqId = res.headers.get('X-Request-ID') || reqId;

    if (durationMs > 500) {
      console.warn(`[Qubesight Perf] Yavaş SWR API yanıtı: GET ${url} ${durationMs}ms (req_id=${serverReqId})`);
    }

    // 2. If server or browser returns 304 Not Modified:
    if (res.status === 304) {
      if (cached !== null) {
        // Cached data is verified fresh by server
        return { data: localizeApiBody(cached), error: null, fromCache: true, status: 304, durationMs, requestId: serverReqId };
      }
      // If local cache was empty but browser HTTP cache returned 304 without body,
      // force reload to retrieve full JSON payload:
      res = await fetch(url, {
        ...options,
        headers,
        cache: 'reload',
      });
    }

    // 3. Success (200 OK):
    if (res.ok) {
      const freshData = await res.json();
      const newETag = res.headers.get('ETag') || undefined;
      setCached(url, freshData, options?.cacheTtlMs, newETag);

      // Trigger onFresh if this was a first fetch or if server data actually changed
      const hasChanged = cached === null || JSON.stringify(freshData) !== JSON.stringify(cached);
      if (hasChanged) {
        try {
          options?.onFresh?.(localizeApiBody(freshData));
        } catch (e) {
          console.error('[fetchWithSWR] onFresh callback error:', e);
        }
      }

      return { data: localizeApiBody(freshData), error: null, fromCache: false, status: res.status, durationMs, requestId: serverReqId };
    }

    if (res.status === 401) {
      if (typeof window !== 'undefined') {
        window.dispatchEvent(new CustomEvent('qubesight:unauthorized'));
      }
      const errMsg = translate('i18nExtra.lib.unauthorized');
      options?.onError?.(errMsg);
      return { data: null, error: errMsg, fromCache: false, status: 401, durationMs, requestId: serverReqId };
    }

    const errText = localizeApiErrorText(await res.text().catch(() => ''));
    const errMsg = errText || translate('i18nExtra.lib.serverErrorHttp', { status: res.status });
    options?.onError?.(errMsg);
    return { data: localizeApiBody(cached), error: errMsg, fromCache: cached !== null, status: res.status, durationMs, requestId: serverReqId };
  } catch (err: any) {
    const durationMs = Math.round((typeof performance !== 'undefined' ? performance.now() : Date.now()) - startTime);
    const errMsg = err?.message || translate('i18nExtra.lib.backendUnreachable');
    options?.onError?.(errMsg);
    return { data: localizeApiBody(cached), error: errMsg, fromCache: cached !== null, status: 0, durationMs, requestId: reqId };
  }
}

