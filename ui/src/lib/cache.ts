// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/**
 * Universal Client-Side Caching System for Qubesight UI
 * 
 * Features:
 * - High-speed In-Memory Cache (0ms latency, zero flicker)
 * - SessionStorage Persistence (preserves warm cache across page reloads/tab navigation)
 * - Stale-While-Revalidate (SWR) support
 * - Automatic cache invalidation on mutations (POST/PUT/DELETE)
 * - Prefix-based cache invalidation
 * - SSR-safe (graceful fallback in server environments)
 */

interface CacheEntry<T = any> {
  data: T;
  eTag?: string;
  timestamp: number;
  ttl: number; // in milliseconds
}

// In-Memory Storage
const memoryStore = new Map<string, CacheEntry>();

const STORAGE_PREFIX = 'qs_cache_v2:';
const DEFAULT_TTL_MS = 60 * 1000; // 60 seconds default TTL

/**
 * Check if browser storage is available
 */
function isBrowser(): boolean {
  return typeof window !== 'undefined' && typeof window.sessionStorage !== 'undefined';
}

/**
 * Read from sessionStorage fallback if not found in memory
 */
function readFromSessionStorage<T>(key: string): CacheEntry<T> | null {
  if (!isBrowser()) return null;
  try {
    const raw = window.sessionStorage.getItem(STORAGE_PREFIX + key);
    if (!raw) return null;
    const parsed = JSON.parse(raw) as CacheEntry<T>;
    if (parsed && typeof parsed.timestamp === 'number') {
      // Re-populate in-memory store
      memoryStore.set(key, parsed);
      return parsed;
    }
  } catch {
    // Ignore JSON/sessionStorage errors
  }
  return null;
}

/**
 * Write to sessionStorage safely
 */
function writeToSessionStorage<T>(key: string, entry: CacheEntry<T>): void {
  if (!isBrowser()) return;
  try {
    window.sessionStorage.setItem(STORAGE_PREFIX + key, JSON.stringify(entry));
  } catch {
    // Quota exceeded or private browsing - silently degrade to in-memory only
  }
}

/**
 * Remove from sessionStorage safely
 */
function removeFromSessionStorage(key: string): void {
  if (!isBrowser()) return;
  try {
    window.sessionStorage.removeItem(STORAGE_PREFIX + key);
  } catch {
    // Ignore
  }
}

/**
 * Get cached data by key.
 * Returns data if valid and within maxAge/TTL, otherwise returns null.
 */
export function getCached<T>(key: string, maxAgeMs?: number): T | null {
  let entry = memoryStore.get(key) as CacheEntry<T> | undefined;

  if (!entry) {
    entry = readFromSessionStorage<T>(key) || undefined;
  }

  if (!entry) return null;

  const now = Date.now();
  const allowedAge = maxAgeMs !== undefined ? maxAgeMs : entry.ttl;

  if (now - entry.timestamp > allowedAge) {
    // Stale/expired
    return null;
  }

  return entry.data;
}

/**
 * Get cached data even if stale, along with staleness flag
 */
export function getCachedWithMeta<T>(
  key: string,
  maxAgeMs?: number
): { data: T | null; isStale: boolean; ageMs: number } {
  let entry = memoryStore.get(key) as CacheEntry<T> | undefined;
  if (!entry) {
    entry = readFromSessionStorage<T>(key) || undefined;
  }

  if (!entry) {
    return { data: null, isStale: true, ageMs: Infinity };
  }

  const ageMs = Date.now() - entry.timestamp;
  const allowedAge = maxAgeMs !== undefined ? maxAgeMs : entry.ttl;

  return {
    data: entry.data,
    isStale: ageMs > allowedAge,
    ageMs,
  };
}

/**
 * Set cached data with optional TTL (default: 60s) and optional ETag
 */
export function setCached<T>(key: string, data: T, ttlMs = DEFAULT_TTL_MS, eTag?: string): void {
  if (data === null || data === undefined) return;

  const entry: CacheEntry<T> = {
    data,
    eTag,
    timestamp: Date.now(),
    ttl: ttlMs,
  };

  memoryStore.set(key, entry);
  writeToSessionStorage(key, entry);
}

/**
 * Get cached ETag for a given key if exists
 */
export function getCacheETag(key: string): string | null {
  let entry = memoryStore.get(key);
  if (!entry) {
    entry = readFromSessionStorage(key) || undefined;
  }
  return entry?.eTag || null;
}

/**
 * Invalidate specific key or keys matching prefix/regex
 */
export function invalidateCache(pattern?: string | RegExp): void {
  if (!pattern) {
    clearAllCache();
    return;
  }

  const isRegex = pattern instanceof RegExp;

  // In-Memory removal
  memoryStore.forEach((_, key) => {
    const match = isRegex ? pattern.test(key) : key.startsWith(pattern);
    if (match) {
      memoryStore.delete(key);
      removeFromSessionStorage(key);
    }
  });

  // SessionStorage removal
  if (isBrowser()) {
    try {
      const keysToRemove: string[] = [];
      for (let i = 0; i < window.sessionStorage.length; i++) {
        const fullKey = window.sessionStorage.key(i);
        if (fullKey && fullKey.startsWith(STORAGE_PREFIX)) {
          const stripped = fullKey.slice(STORAGE_PREFIX.length);
          const match = isRegex ? pattern.test(stripped) : stripped.startsWith(pattern);
          if (match) {
            keysToRemove.push(fullKey);
          }
        }
      }
      keysToRemove.forEach((k) => window.sessionStorage.removeItem(k));
    } catch {
      // Ignore
    }
  }
}

/**
 * Clear all cache entries
 */
function clearAllCache(): void {
  memoryStore.clear();
  if (isBrowser()) {
    try {
      const keysToRemove: string[] = [];
      for (let i = 0; i < window.sessionStorage.length; i++) {
        const fullKey = window.sessionStorage.key(i);
        if (fullKey && fullKey.startsWith(STORAGE_PREFIX)) {
          keysToRemove.push(fullKey);
        }
      }
      keysToRemove.forEach((k) => window.sessionStorage.removeItem(k));
    } catch {
      // Ignore
    }
  }
}

/**
 * Automatically invalidate related cache keys when a mutation happens (POST/PUT/DELETE)
 */
export function invalidateRelatedCache(url: string): void {
  // Strip query parameters
  const path = url.split('?')[0];

  if (path.includes('/api/v1/guardium/policies')) {
    invalidateCache('/api/v1/guardium/policies');
  } else if (path.includes('/api/v1/guardium/restore')) {
    invalidateCache('/api/v1/guardium/restore');
    invalidateCache('/api/v1/system/capabilities');
  } else if (path.includes('/api/v1/guardium/settings')) {
    invalidateCache('/api/v1/guardium/settings');
    invalidateCache('/api/v1/guardium/devices');
    invalidateCache('/api/v1/guardium/policies');
    invalidateCache('/api/v1/guardium/groups');
    invalidateCache('/api/v1/ingest/policies/guardium');
    invalidateCache('/api/v1/system/capabilities');
  } else if (path.includes('/api/v1/filebeat')) {
    invalidateCache('/api/v1/filebeat');
    invalidateCache('/api/v1/system/capabilities');
  } else if (path.includes('/api/v1/eventhub') || path.includes('/api/v1/kinesis')) {
    invalidateCache('/api/v1/system/capabilities');
  } else if (path.includes('/api/v1/system/reports') || path.includes('/api/v1/guardium/reports')) {
    invalidateCache('/api/v1/system/reports');
    invalidateCache('/api/v1/guardium/reports');
  } else if (path.includes('/api/v1/system/policies')) {
    invalidateCache('/api/v1/system/policies');
  } else if (path.includes('/api/v1/guardium/ingest')) {
    invalidateCache('/api/v1/guardium/ingest');
  } else {
    // Invalidate the exact path and its query permutations
    invalidateCache(path);
  }
}
