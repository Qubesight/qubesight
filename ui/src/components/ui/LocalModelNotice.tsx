// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Local model notice: the local model can be slow on a CPU. When a job does not return quickly, one calm line says what is happening, the
// elapsed time, the queue position and offers "Cancel" / "Show the rule-based result now". Every AI flow uses this component.
// `slow`: the request has had no answer for about 5 s (the job may not exist yet, so it is not yet known to be local). No notice is shown
// while a large model is answering.

import React, { useEffect, useRef, useState } from 'react';
import { Cpu } from 'lucide-react';
import { useI18n } from '@/i18n';
import InfoHint from '@/components/ui/InfoHint';
import { mmss, type AIJob } from '@/lib/aiJob';

export interface LocalModelNoticeProps {
  /** The running job (without one the notice shows only when `slow`). */
  job: AIJob | null;
  /** The request has been waiting for a while and there is no job yet. */
  slow?: boolean;
  /** Start time (ms), for the elapsed time while there is no job. */
  startedAt?: number;
  onCancel?: () => void;
  /** Shown when a rule-based result exists. */
  onRuleNow?: () => void;
  /** An external model answers: do not show the notice. */
  external?: boolean;
}

export function noticeVisible(p: Pick<LocalModelNoticeProps, 'job' | 'slow' | 'external'>): boolean {
  if (p.external) return false;
  if (p.job) return p.job.local || p.job.state !== 'running' || (p.job.elapsed_seconds ?? 0) >= 5;
  return !!p.slow;
}

export function noticePhase(job: AIJob | null): 'queued' | 'waking' | 'warming' | 'rule' | 'running' {
  // The user asked for the rule-based result: the model wait is over, whatever the queue or the warm-up behind it still does (R11-1).
  if (job?.state === 'rule') return 'rule';
  if (job?.state === 'queued') return 'queued';
  if (job?.state === 'waking') return 'waking';
  // The local model is processing its prompt warm-up (after a provider switch or a restart) and this question waits for it: not a queue position.
  if (job?.state === 'warming') return 'warming';
  return 'running';
}

export default function LocalModelNotice({ job, slow, startedAt, onCancel, onRuleNow, external }: LocalModelNoticeProps) {
  const { t } = useI18n();
  const [now, setNow] = useState(() => Date.now());
  const [cancelling, setCancelling] = useState(false);
  // Set by the click itself, so the text changes at once (the server's job state follows with the next poll); also for flows without a job object.
  const [ruleAsked, setRuleAsked] = useState(false);
  const seen = useRef(Date.now());
  const last = useRef<AIJob | null>(job);
  if (last.current !== job) { last.current = job; seen.current = Date.now(); }
  useEffect(() => {
    const id = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(id);
  }, []);
  if (!noticeVisible({ job, slow, external })) return null;
  const phase = ruleAsked ? 'rule' : noticePhase(job);
  // Elapsed time: the server's total (stays right across page reloads); a local counter while there is no job.
  const base = job ? job.elapsed_seconds : startedAt ? (now - startedAt) / 1000 : 0;
  const elapsed = job ? base + Math.max(0, (now - seen.current) / 1000) : base;
  const status = cancelling
    ? t('aiJob.cancelling')
    : phase === 'rule'
      ? t('aiJob.ruleBased', { time: mmss(elapsed) })
      : phase === 'queued'
        ? t('aiJob.queued', { pos: job?.queue_position || 1 })
        : phase === 'warming'
          ? t('aiJob.warming', { time: mmss(elapsed) })
          : phase === 'waking'
            ? t('aiJob.waking')
            : t('aiJob.running', { time: mmss(elapsed) });
  return (
    <div className="flex flex-wrap items-center gap-x-2 gap-y-1 rounded-md border border-border bg-background/60 px-2.5 py-1.5 text-xs text-muted" role="status" data-testid="local-model-notice">
      <Cpu className="w-3.5 h-3.5 text-primary shrink-0" aria-hidden />
      <span className="min-w-0">{t('aiJob.notice')}</span>
      <InfoHint text={t('aiJob.hint')} side="bottom" />
      <span className="font-medium text-foreground tabular-nums" data-testid="local-model-status">{status}</span>
      <span className="ml-auto flex gap-2">
        {onRuleNow && !cancelling && phase !== 'rule' && <button type="button" className="text-primary hover:underline" onClick={() => { setRuleAsked(true); onRuleNow(); }} data-testid="local-model-rule-now">{t('aiJob.ruleNow')}</button>}
        {onCancel && !cancelling && <button type="button" className="text-danger hover:underline" onClick={() => { setCancelling(true); onCancel(); }} data-testid="local-model-cancel">{t('aiJob.cancel')}</button>}
      </span>
    </div>
  );
}
