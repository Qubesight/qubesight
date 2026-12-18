// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import { useCallback, useEffect, useState } from 'react';
import { fetchWithRetry } from '@/lib/api';
import { BRIEFING_LIVE_URL, type BriefingLive } from '@/lib/briefing';

const POLL_MS = 60000;

export interface BriefingLiveState {
  data: BriefingLive | null;
  /** The server has no live endpoint (404, an older version): the caller falls back to the stored checklist. */
  unavailable: boolean;
  /** First request still running. */
  loading: boolean;
}

/**
 * The checklist computed now (GET /api/v1/analysis/briefing/live), refreshed every minute and when the tab becomes visible again.
 * A 404 means an older server: polling stops and `unavailable` is set. Any other failure keeps the last data (or none, and the caller falls back).
 */
export function useBriefingLive(enabled: boolean): BriefingLiveState {
  const [data, setData] = useState<BriefingLive | null>(null);
  const [unavailable, setUnavailable] = useState(false);
  const [loading, setLoading] = useState(enabled);
  const load = useCallback(async () => {
    const r = await fetchWithRetry<BriefingLive>(BRIEFING_LIVE_URL, { maxRetries: 0 });
    if (r.status === 404) setUnavailable(true);
    else if (r.ok && r.data && Array.isArray(r.data.items)) setData(r.data);
    setLoading(false);
  }, []);
  useEffect(() => {
    if (!enabled || unavailable) return undefined;
    void load();
    const id = window.setInterval(() => void load(), POLL_MS);
    const onBack = () => { if (document.visibilityState === 'visible') void load(); };
    document.addEventListener('visibilitychange', onBack);
    window.addEventListener('focus', onBack);
    return () => {
      window.clearInterval(id);
      document.removeEventListener('visibilitychange', onBack);
      window.removeEventListener('focus', onBack);
    };
  }, [enabled, unavailable, load]);
  return { data, unavailable, loading: enabled && !unavailable && loading };
}
