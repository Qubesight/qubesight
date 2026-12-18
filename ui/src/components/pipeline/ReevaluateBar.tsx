// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// "Re-check queue": POST /api/v1/system/unparsed/reevaluate starts a background run, GET returns progress / the last result.
// The queue is re-evaluated by the server with the current built-in recognisers; nothing is deleted by this component.
// Rendered inside the Unrecognized logs toolbar: the button, a running badge and the last result as a badge whose numbers sit in an (i).

import React, { useEffect, useRef, useState } from 'react';
import { RefreshCw } from 'lucide-react';
import Button from '@/components/ui/Button';
import StatusBadge from '@/components/ui/StatusBadge';
import MetaList from '@/components/ui/MetaList';
import Notice from '@/components/ui/Notice';
import { useI18n } from '@/i18n';
import { useToast } from '@/components/ui/Toast';
import { apiErrorText } from '@/lib/apiError';
import { fmtClockOrDate } from '@/lib/format';
import InfoHint from '@/components/ui/InfoHint';

interface Status {
  state: 'idle' | 'running' | 'done' | 'error';
  scanned: number; parsed: number; dropped: number; skipped: number; unrecognised: number; in_flight: number;
  skipped_by?: Record<string, number>; error?: string;
  sent?: number; finished_at?: string;
}

// A run that handled rows. A later run that found nothing to send must not replace this result on screen (the server keeps only the latest run).
const processed = (s: Status) => s.state === 'done' && ((s.sent ?? 0) > 0 || s.parsed > 0 || s.dropped > 0);
const LAST_KEY = 'qs.reeval.lastProcessed';
function loadLast(): Status | null {
  try {
    const v = window.localStorage.getItem(LAST_KEY);
    return v ? (JSON.parse(v) as Status) : null;
  } catch { return null; }
}

export default function ReevaluateBar({ onChanged }: { onChanged?: () => void }) {
  const { t } = useI18n();
  const toast = useToast();
  const [st, setSt] = useState<Status | null>(null);
  const [busy, setBusy] = useState(false);
  const [last, setLast] = useState<Status | null>(null);
  useEffect(() => { setLast(loadLast()); }, []);
  useEffect(() => {
    if (!st || !processed(st)) return;
    setLast(st);
    try { window.localStorage.setItem(LAST_KEY, JSON.stringify(st)); } catch { /* storage is optional */ }
  }, [st]);

  const load = async () => {
    try {
      const res = await fetch('/api/v1/system/unparsed/reevaluate', { cache: 'no-store' });
      if (res.ok) setSt((await res.json()) as Status);
    } catch { /* the bar is optional */ }
  };
  useEffect(() => { load(); }, []);
  useEffect(() => {
    if (st?.state !== 'running') return;
    const iv = setInterval(async () => {
      await load();
    }, 2000);
    return () => clearInterval(iv);
  }, [st?.state]);
  const prev = useRef<string | undefined>(undefined);
  useEffect(() => {
    if (prev.current === 'running' && st && st.state !== 'running') onChanged?.();
    prev.current = st?.state;
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [st?.state]);

  const start = async () => {
    setBusy(true);
    try {
      const res = await fetch('/api/v1/system/unparsed/reevaluate', { method: 'POST' });
      if (!res.ok) throw new Error(apiErrorText(await res.text().catch(() => '')) || `HTTP ${res.status}`);
      setSt((await res.json()) as Status);
      toast(t('pipeFlow.unparsed.reevalStarted'), 'success');
    } catch (e) {
      toast(t('pipeFlow.unparsed.reevalError', { err: e instanceof Error ? e.message : String(e) }), 'error');
    } finally {
      setBusy(false);
    }
  };

  const running = st?.state === 'running';
  const why = (x: Status) => (x.skipped_by ? Object.entries(x.skipped_by).map(([k, v]) => `${v} x ${k}`).join('; ') : '');
  const at = (x: Status) => (x.finished_at ? fmtClockOrDate(x.finished_at) : '—');
  const latestIsLast = !!st && !!last && st.finished_at === last.finished_at;
  const detail = (x: Status, testId: string) => (
    <MetaList
      layout="grid"
      testId={testId}
      items={[
        { label: t('pipeFlow.unparsed.reevalParsed'), value: x.parsed },
        { label: t('pipeFlow.unparsed.reevalDropped'), value: x.dropped },
        { label: t('pipeFlow.unparsed.reevalSkippedL'), value: x.skipped },
        { label: t('pipeFlow.unparsed.reevalWhy'), value: why(x), hidden: !x.skipped },
        { label: t('pipeFlow.unparsed.reevalUnrec'), value: x.unrecognised },
        { label: t('pipeFlow.unparsed.reevalFlight'), value: x.in_flight, hidden: !x.in_flight },
      ]}
    />
  );
  return (
    <span className="inline-flex items-center gap-2" data-testid="unparsed-reevaluate">
      {running && <StatusBadge tone="running" label={t('pipeFlow.unparsed.reevalRunningShort', { n: st?.scanned ?? 0 })} testId="unparsed-reevaluate-progress" />}
      {last && !running && (
        <span className="inline-flex items-center gap-1">
          <StatusBadge tone="ok" label={t('pipeFlow.unparsed.reevalLast', { at: at(last) })} />
          <InfoHint text={detail(last, 'unparsed-reevaluate-result')} label={t('pipeFlow.unparsed.reevalLast', { at: at(last) })} />
        </span>
      )}
      {st && st.state === 'done' && !latestIsLast && !running && (
        <span className="inline-flex items-center gap-1">
          <StatusBadge tone="neutral" label={t('pipeFlow.unparsed.reevalLatestShort')} />
          <InfoHint text={<span data-testid="unparsed-reevaluate-latest">{t('pipeFlow.unparsed.reevalLatest', { at: at(st), unrec: st.unrecognised })}</span>} label={t('pipeFlow.unparsed.reevalLatestShort')} />
        </span>
      )}
      {st && st.state === 'error' && <Notice tone="danger" role="alert" size="xs">{t('pipeFlow.unparsed.reevalError', { err: st.error || '' })}</Notice>}
      <Button size="sm" variant="secondary" onClick={start} disabled={busy || running} data-testid="unparsed-reevaluate-btn" leftIcon={<RefreshCw className="h-3.5 w-3.5" aria-hidden="true" />}>
        {t('pipeFlow.unparsed.reevalBtn')}
      </Button>
      <InfoHint text={t('pipeFlow.unparsed.reevalHint')} label={t('pipeFlow.unparsed.reevalBtn')} testId="unparsed-reevaluate-hint" />
    </span>
  );
}
