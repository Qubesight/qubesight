// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Settings -> Assistant -> Local assistant: the context size of the local model (2.0.141). An admin picks 4096 / 8192 / 16384 / 32768 tokens; the control plane
// writes the value into the models volume and the assistant's start script restarts the server with it (no compose change). Every choice shows its memory
// estimate (model file + context cache + runtime, from the model's GGUF metadata) against the assistant's memory limit. A value the limit cannot hold is refused
// with the numbers (409 assistant_context_memory) and saved only after the admin confirms; if the server then cannot start, the script falls back to 4096 and
// this control says so. Everyone sees the current value; only admins can change it (the server enforces it too).

import React, { useEffect, useRef, useState } from 'react';
import { Check } from 'lucide-react';
import { useI18n } from '@/i18n';
import { fetchWithRetry } from '@/lib/api';
import { fmtFixed } from '@/lib/format';
import { modelErrorCode, modelErrorText, type AssistantContext, type ModelErrBody } from '@/lib/localModel';
import { useConfirm } from '@/components/ui/ConfirmModal';
import InfoHint from '@/components/ui/InfoHint';
import Notice from '@/components/ui/Notice';
import { Btn } from '@/components/assurance/shared';

export const CONTEXT_API = '/api/v1/analysis/assistant/local-context';

/** How long the control keeps polling the status after a change: a large model takes a minute or two to load, the script's fast-crash window is 3 minutes. */
const WATCH_MS = 4 * 60 * 1000;
const POLL_MS = 2500;

const GIB = 1024 ** 3;
export const gib = (b: number) => `${fmtFixed(b / GIB, 1)} GiB`;

type Msg = { ok: boolean; text: string } | null;

export default function AssistantContextControl({ ctx, canEdit, reload }: { ctx: AssistantContext; canEdit: boolean; reload: () => Promise<void> }) {
  const { t, locale } = useI18n();
  const [ask, confirmEl] = useConfirm();
  const [pick, setPick] = useState<number | null>(null);
  const [busy, setBusy] = useState(false);
  const [msg, setMsg] = useState<Msg>(null);
  // After an apply the status is polled until the server runs with the value (or fell back), for at most WATCH_MS.
  const [watchUntil, setWatchUntil] = useState(0);
  const mounted = useRef(true);
  useEffect(() => () => { mounted.current = false; }, []);

  const value = pick ?? ctx.tokens;
  const phase = ctx.phase;
  const restarting = phase === 'restarting';
  const watching = watchUntil > Date.now();
  useEffect(() => {
    if (!(restarting || watching)) return undefined;
    const id = window.setInterval(() => {
      void reload();
      if (Date.now() > watchUntil) setWatchUntil(0);
    }, POLL_MS);
    return () => window.clearInterval(id);
  }, [restarting, watching, watchUntil, reload]);

  // The change took effect (or ended in the fallback): stop watching.
  useEffect(() => {
    if (watchUntil > 0 && (phase === 'ok' || phase === 'fallback' || phase === 'needs_update' || phase === 'none')) {
      setWatchUntil(0);
      // The "saved" notice gives way to the state line ("runs with N tokens") or the fallback notice.
      setMsg((m) => (m?.ok ? null : m));
    }
  }, [phase, watchUntil]);

  if (phase === 'none') return null;

  const est = (n: number) => ctx.estimates?.find((e) => e.tokens === n);
  const label = (n: number) => {
    const e = est(n);
    if (!e || !e.need_bytes) return t('assistant.model.ctx.opt', { n });
    return t(e.fits === false ? 'assistant.model.ctx.optNoFit' : 'assistant.model.ctx.optNeed', { n, need: gib(e.need_bytes) });
  };

  const sel = est(value);
  const limit = ctx.memory_limit_bytes || 0;
  const needLine = sel && sel.need_bytes
    ? t(limit ? 'assistant.model.ctx.need' : 'assistant.model.ctx.needNoLimit', { need: gib(sel.need_bytes), limit: gib(limit) })
    : '';
  const breakdown = sel && sel.need_bytes
    ? t('assistant.model.ctx.breakdown', {
      model: gib(ctx.model_bytes || 0),
      kv: gib(sel.kv_bytes),
      rt: gib(sel.overhead_bytes ?? ctx.overhead_bytes ?? 0),
      need: gib(sel.need_bytes),
      limit: limit ? gib(limit) : '—',
      source: limit ? t(ctx.memory_limit_source === 'env' ? 'assistant.model.ctx.sourceEnv' : 'assistant.model.ctx.sourceContainer') : '—',
    })
    : '';

  const apply = async () => {
    setBusy(true);
    setMsg(null);
    try {
      let confirm = false;
      for (;;) {
        const r = await fetchWithRetry<ModelErrBody>(CONTEXT_API, { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ tokens: value, confirm }), maxRetries: 0 });
        if (r.ok) {
          if (!mounted.current) return;
          setPick(null);
          setMsg({ ok: true, text: t('assistant.model.ctx.saved', { n: value }) });
          setWatchUntil(Date.now() + WATCH_MS);
          await reload();
          return;
        }
        const body = (r.data ?? r.errorBody) as ModelErrBody; // a refusal carries its code in errorBody (data is null)
        const code = modelErrorCode(r.status, body);
        // The server names the numbers and how to raise the memory; the admin decides whether to save anyway (the start script then falls back instead of looping).
        if (code === 'assistant_context_memory' && !confirm) {
          const ok = await ask({
            title: t('assistant.model.ctx.confirmTitle', { n: value }),
            body: t('assistant.model.ctx.confirmBody', { msg: modelErrorText(t, locale, code, body) }),
            confirmLabel: t('assistant.model.ctx.confirmSave'),
            tone: 'danger',
          });
          if (!ok) return;
          confirm = true;
          continue;
        }
        setMsg({ ok: false, text: modelErrorText(t, locale, code, body) });
        return;
      }
    } finally { if (mounted.current) setBusy(false); }
  };

  const changed = value !== ctx.tokens;
  const serverN = ctx.server_tokens || 4096;

  return (
    <div className="space-y-2" data-testid="assistant-context">
      {confirmEl}
      <div className="flex flex-wrap items-center gap-2">
        <span className="inline-flex items-center gap-1 text-sm font-medium text-foreground">
          {t('assistant.model.ctx.label')}
          <InfoHint text={t('assistant.model.ctx.info')} />
        </span>
        {canEdit ? (
          <>
            <select
              value={value}
              onChange={(e) => setPick(Number(e.target.value))}
              disabled={busy}
              data-testid="assistant-context-select"
              aria-label={t('assistant.model.ctx.label')}
              className="h-8 rounded-md border border-border-strong bg-background px-2 text-sm text-foreground focus:outline-none focus:ring-2 focus:ring-primary/40"
            >
              {ctx.choices.map((n) => <option key={n} value={n}>{label(n)}</option>)}
            </select>
            <Btn size="sm" variant="primary" disabled={busy || !changed} loading={busy} onClick={() => void apply()} testId="assistant-context-apply">
              <Check className="h-3.5 w-3.5" /> {t('assistant.model.ctx.apply')}
            </Btn>
          </>
        ) : (
          <span className="text-sm tabular-nums text-foreground" data-testid="assistant-context-current">{t('assistant.model.ctx.opt', { n: ctx.tokens })}</span>
        )}
        {needLine && (
          <span className={`inline-flex items-center gap-1 text-xs tabular-nums ${sel?.fits === false ? 'text-warning' : 'text-muted'}`} data-testid="assistant-context-need">
            {needLine}
            <InfoHint text={breakdown} />
          </span>
        )}
        {sel?.fits === false && limit > 0 && (
          <span className="inline-flex items-center gap-1 text-xs text-muted" data-testid="assistant-context-raise">
            {t('assistant.model.ctx.raiseShort')}
            <InfoHint text={t('assistant.model.ctx.nodeRaise', { g: Math.max(Math.ceil((sel.need_bytes || 0) / 1024 ** 3) + 1, Math.ceil(limit / 1024 ** 3) + 2) })} guide="integrations/llm-providers/" />
          </span>
        )}
      </div>

      {phase === 'needs_update' && (
        <Notice tone="warn" role="status" testId="assistant-context-needs-update">{t('assistant.model.ctx.needsUpdate')}</Notice>
      )}
      {phase === 'fallback' && (
        <Notice tone="warn" role="status" testId="assistant-context-fallback">
          <span className="inline-flex flex-wrap items-center gap-1">
            {t(ctx.reason === 'oom' ? 'assistant.model.ctx.fallbackOom' : 'assistant.model.ctx.fallback', { want: ctx.wanted_tokens || ctx.tokens, n: serverN })}
            {ctx.reason === 'oom' && <InfoHint text={t('assistant.model.ctx.nodeRaise', { g: Math.max(est(ctx.wanted_tokens || ctx.tokens)?.need_bytes ? Math.ceil((est(ctx.wanted_tokens || ctx.tokens)?.need_bytes || 0) / 1024 ** 3) : 0, Math.ceil(limit / 1024 ** 3) + 2) })} />}
          </span>
        </Notice>
      )}
      {restarting && (ctx.waiting_requests ?? 0) > 0 && (
        <Notice tone="info" role="status" testId="assistant-context-waiting">{t('assistant.model.ctx.waiting', { tokens: ctx.tokens, n: ctx.waiting_requests ?? 0 })}</Notice>
      )}
      {restarting && !((ctx.waiting_requests ?? 0) > 0) && (
        <Notice tone="info" role="status" testId="assistant-context-restarting">{t('assistant.model.ctx.restarting', { n: ctx.tokens })}</Notice>
      )}
      {!msg && phase === 'ok' && !watching && ctx.tokens !== 4096 && (
        <p className="text-xs text-muted" data-testid="assistant-context-applied">{t('assistant.model.ctx.applied', { n: serverN })}</p>
      )}
      {msg && <Notice tone={msg.ok ? 'ok' : 'danger'} role={msg.ok ? 'status' : 'alert'} testId="assistant-context-msg">{msg.text}</Notice>}
    </div>
  );
}
