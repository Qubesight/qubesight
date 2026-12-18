// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// useAIJob: manages the job state of an AI flow (running job, slow or not, cancel, rule-based now, resume on return to the page).
// The component only handles run()'s result and shows <LocalModelNotice job slow ... />.

import { useCallback, useEffect, useRef, useState } from 'react';
import { useAuth } from '@/lib/auth';
import { cancelAIJob, resumeAIJob, ruleNowAIJob, startAIJob, type AIJob, type JobOutcome } from '@/lib/aiJob';

const SLOW_AFTER_MS = 5000;

export function useAIJob<T = any>(kind: string, ref?: string) {
  const { user } = useAuth();
  const username = user?.username || '';
  const [job, setJob] = useState<AIJob | null>(null);
  const [busy, setBusy] = useState(false);
  const [slow, setSlow] = useState(false);
  const [startedAt, setStartedAt] = useState(0);
  const ac = useRef<AbortController | null>(null);
  const jobRef = useRef<AIJob | null>(null);
  const timer = useRef<ReturnType<typeof setTimeout> | null>(null);
  const seq = useRef(0);

  const begin = useCallback(() => {
    ac.current?.abort();
    const c = new AbortController();
    ac.current = c;
    const my = ++seq.current;
    setBusy(true); setSlow(false); setJob(null); jobRef.current = null; setStartedAt(Date.now());
    if (timer.current) clearTimeout(timer.current);
    timer.current = setTimeout(() => { if (seq.current === my) setSlow(true); }, SLOW_AFTER_MS);
    return { c, my };
  }, []);

  const end = useCallback((my: number) => {
    if (seq.current !== my) return false; // a newer run exists
    if (timer.current) clearTimeout(timer.current);
    setBusy(false); setSlow(false); setJob(null); jobRef.current = null;
    return true;
  }, []);

  const onJob = useCallback((j: AIJob | null) => { jobRef.current = j; setJob(j); }, []);

  /** Runs the request. If the returned result is null a newer run invalidated this one (ignore it). */
  const run = useCallback(async (url: string, body: unknown, o?: { method?: string; ref?: string }): Promise<JobOutcome<T> | null> => {
    const { c, my } = begin();
    const out = await startAIJob<T>({ method: o?.method, url, body, kind, ref: o?.ref ?? ref, user: username, signal: c.signal, onJob });
    return end(my) ? out : null;
  }, [begin, end, kind, ref, username, onJob]);

  /** On return to the page resumes a stored job if any; null if no result. */
  const resume = useCallback(async (o?: { ref?: string }): Promise<JobOutcome<T> | null> => {
    if (!username) return null;
    const { c, my } = begin();
    const out = await resumeAIJob<T>({ kind, ref: o?.ref ?? ref, user: username, signal: c.signal, onJob });
    if (!out) { end(my); return null; }
    return end(my) ? out : null;
  }, [begin, end, kind, ref, username, onJob]);

  const cancel = useCallback(async () => { const j = jobRef.current; if (j) await cancelAIJob(j.id); }, []);
  const ruleNow = useCallback(async () => {
    const j = jobRef.current;
    if (!j) return;
    const nj = await ruleNowAIJob(j.id);
    // The answer already carries the new state: show it without waiting for the next poll (a poll that is already in flight may still bring the old one).
    if (nj && jobRef.current?.id === nj.id && nj.state === 'rule') onJob(nj);
  }, [onJob]);

  // When leaving the page polling stops; the job keeps running on the server (resume finds it on return).
  useEffect(() => () => { ac.current?.abort(); if (timer.current) clearTimeout(timer.current); seq.current++; }, []);

  return { job, busy, slow, startedAt, run, resume, cancel, ruleNow, hasJob: !!job };
}
