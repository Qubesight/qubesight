// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Daily briefing dialog (Decision Center -> "Earlier briefings"): earlier days can be picked; when the server allows it, "Generate now"
// produces it again. Today's briefing itself shows in the Decision Center. The dialog fits the screen height and its
// body scrolls.

import React, { useCallback, useEffect, useState, useRef } from 'react';
import { useModalFocus } from '@/components/ui/useModalFocus';
import { RefreshCw, X } from 'lucide-react';
import { useI18n } from '@/i18n';
import { fetchWithRetry } from '@/lib/api';
import { apiErrorText } from '@/lib/apiError';
import { fmtDateTime, fmtDay } from '@/lib/format';
import { BRIEFING_URL, pickLang, type Briefing } from '@/lib/briefing';
import BriefingView from '@/components/assistant/BriefingView';
import { SkeletonText } from '@/components/ui/Skeleton';
import StatusBadge from '@/components/ui/StatusBadge';

export default function BriefingModal({ initial, onClose }: { initial?: Briefing | null; onClose: () => void }) {
  const { t, locale } = useI18n();
  const [b, setB] = useState<Briefing | null>(initial ?? null);
  const [date, setDate] = useState<string>(initial?.date ?? '');
  const [err, setErr] = useState('');
  const [busy, setBusy] = useState(false);

  const load = useCallback(async (d: string) => {
    const r = await fetchWithRetry<Briefing>(d ? `${BRIEFING_URL}?date=${encodeURIComponent(d)}` : BRIEFING_URL, { maxRetries: 1 });
    if (r.ok && r.data) {
      setB(r.data);
      setErr('');
      if (!d && r.data.date) setDate(r.data.date);
    } else {
      setErr(apiErrorText(r.error) || `HTTP ${r.status}`);
    }
  }, []);

  useEffect(() => {
    if (!initial) void load('');
  }, [initial, load]);

  // Refresh every 5 s while the briefing is being generated.
  const generating = !!b?.generating;
  useEffect(() => {
    if (!generating) return undefined;
    const id = window.setInterval(() => void load(''), 5000);
    return () => window.clearInterval(id);
  }, [generating, load]);

const dialogRef = useRef<HTMLDivElement>(null);
useModalFocus(dialogRef, true, onClose, { capture: true });
  const regenerate = async () => {
    setBusy(true);
    try {
      const r = await fetchWithRetry(`${BRIEFING_URL}/generate`, { method: 'POST', maxRetries: 0 });
      if (!r.ok) {
        setErr(apiErrorText(r.error) || `HTTP ${r.status}`);
        return;
      }
      setB((prev) => (prev ? { ...prev, generating: true } : prev));
      window.setTimeout(() => void load(''), 1500);
    } finally {
      setBusy(false);
    }
  };

  const heading = t('briefing.title');

  return (
    <div
      className="fixed inset-0 z-[9000] flex items-center justify-center qs-scrim p-4"
      role="dialog"
      aria-modal="true"
      aria-labelledby="qs-briefing-title"
      data-testid="briefing-modal"
      onMouseDown={(e) => {
        if (e.target === e.currentTarget) onClose();
      }}
    >
      <div ref={dialogRef} tabIndex={-1} className="flex max-h-[min(88vh,760px)] w-full max-w-2xl flex-col rounded-lg border border-border bg-surface shadow-overlay outline-none">
        <div className="flex items-start gap-3 border-b border-border px-4 py-3">
          <div className="min-w-0 flex-1">
            <h3 id="qs-briefing-title" className="text-sm font-semibold text-foreground" data-testid="briefing-heading">{heading}</h3>
            <p className="text-xs text-muted">
              {b?.date ? t('briefing.subtitle', { date: fmtDay(b.date) }) : t('briefing.subtitleNone')}
              {b && !b.is_today && b.status === 'ready' && <StatusBadge tone="warn" label={t('briefing.notToday')} className="ml-1.5" />}
            </p>
          </div>
          {b && b.history.length > 0 && (
            <select
              value={date}
              onChange={(e) => {
                setDate(e.target.value);
                void load(e.target.value);
              }}
              className="h-control-sm rounded-md border border-border bg-surface px-2 text-xs text-foreground"
              aria-label={t('briefing.pickDay')}
              data-testid="briefing-day"
            >
              {b.history.map((d) => (
                <option key={d} value={d}>{fmtDay(d)}</option>
              ))}
            </select>
          )}
          <button type="button" onClick={onClose} className="rounded-md p-1 text-muted hover:bg-surface-2 hover:text-foreground cursor-pointer" aria-label={t('common.close')} data-testid="briefing-close">
            <X className="h-4 w-4" />
          </button>
        </div>
        <div className="min-h-0 flex-1 overflow-y-auto px-4 py-4">
          {!b ? (
            err ? <p className="text-sm text-danger">{err}</p> : <SkeletonText lines={4} />
          ) : b.status === 'ready' ? (
            <BriefingView b={b} />
          ) : (
            <div className="flex items-center gap-2 text-sm text-muted" data-testid="briefing-empty">
              <span>{b.generating ? t('briefing.generating') : b.settings.enabled ? t('briefing.noneYet', { time: b.settings.time }) : t('briefing.disabled')}</span>
            </div>
          )}
          {b?.generating && b.status === 'ready' && (
            <p className="mt-2 text-xs text-info">{t('briefing.regenerating')}</p>
          )}
          {err && b && <p className="mt-2 text-xs text-danger">{err}</p>}
          {b?.last_error && <p className="mt-2 text-xs text-warning">{t('briefing.lastError', { err: pickLang(locale, b.last_error, b.last_error_en) })}</p>}
        </div>
        <div className="flex flex-wrap items-center gap-2 border-t border-border px-4 py-3">
          {b?.next_at && <span className="text-xs text-muted">{t('briefing.nextAt', { at: fmtDateTime(b.next_at) })}</span>}
          <div className="ml-auto flex items-center gap-2">
            {b?.can_generate && (
              <button
                type="button"
                onClick={() => void regenerate()}
                disabled={busy || generating}
                className="inline-flex h-control-sm items-center gap-1 rounded-md border border-border-strong px-3 text-xs text-foreground hover:bg-surface-2 disabled:opacity-50 cursor-pointer"
                data-testid="briefing-generate"
              >
                <RefreshCw className={`h-3.5 w-3.5 ${generating ? 'animate-spin' : ''}`} /> {t('briefing.generateNow')}
              </button>
            )}
            <button type="button" onClick={onClose} className="h-control-sm rounded-md bg-primary px-3 text-xs font-medium text-primary-foreground hover:bg-primary-hover cursor-pointer" data-testid="briefing-ok">
              {t('common.close')}
            </button>
          </div>
        </div>
      </div>
    </div>
  );
}
