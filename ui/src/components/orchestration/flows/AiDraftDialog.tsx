// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// "Create with AI" dialog (both the automations and the agents screen): one textarea and three example sentences. The server returns a DRAFT
// (nothing is saved); the caller opens its builder / form pre-filled. Failures keep the text: 422 shows the model's problem, 409 says there is
// no usable model (link to the model settings), 429 asks to retry, Community shows the locked note.

import React, { useState } from 'react';
import Link from 'next/link';
import { PenLine } from 'lucide-react';
import { useI18n } from '@/i18n';
import { Btn, Modal, apiCallRaw } from '@/components/assurance/shared';
import { locError } from '@/components/agents/types';

export const DRAFT_MAX = 2000;

export default function AiDraftDialog<T>({ kind, examples, onClose, onDraft, locked }: { kind: 'flow' | 'agent'; examples: string[]; onClose: () => void; onDraft: (d: T) => void; locked?: boolean }) {
  const { t, locale } = useI18n();
  const [text, setText] = useState('');
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  const [noModel, setNoModel] = useState(false);
  const go = async () => {
    setBusy(true); setErr(''); setNoModel(false);
    const r = await apiCallRaw('POST', `/api/v1/${kind === 'flow' ? 'flows' : 'agents'}/draft`, { prompt: text.trim(), lang: locale === 'en' ? 'en' : 'tr' }, 100000);
    setBusy(false);
    if (r.ok) { onDraft(r.json as T); return; }
    if (r.status === 409) setNoModel(true);
    if (r.status === 404 || r.status === 501) setErr(t('fx.ai.unavailable'));
    else setErr(r.status === 429 ? t('fx.ai.rate') : locError(r.json, locale, r.status));
  };
  return (
    <Modal open onClose={onClose} title={t(`fx.ai.title.${kind}`)} testId="ai-draft-dialog"
      footer={<><Btn variant="secondary" onClick={onClose}>{t('fx.cancel')}</Btn><Btn variant="primary" loading={busy} disabled={locked || !text.trim() || text.length > DRAFT_MAX} onClick={() => void go()} testId="ai-draft-go"><PenLine className="h-3.5 w-3.5" aria-hidden="true" />{t('fx.ai.go')}</Btn></>}>
      <div className="space-y-2">
        {locked ? <p className="text-sm text-muted" data-testid="ai-draft-locked">{t('automation.locked.desc')}</p> : (
          <>
            <label className="block space-y-1">
              <span className="text-xs font-medium text-foreground">{t(`fx.ai.label.${kind}`)}</span>
              <textarea rows={5} maxLength={DRAFT_MAX} className="w-full rounded-md border border-border-strong bg-background px-2.5 py-1.5 text-sm text-foreground focus:border-primary focus:outline-none" value={text} onChange={(e) => setText(e.target.value)} data-testid="ai-draft-text" />
            </label>
            <div className="space-y-1" data-testid="ai-draft-examples">
              <p className="text-xs text-muted">{t('fx.ai.examples')}</p>
              <div className="flex flex-col items-start gap-1">
                {examples.map((x) => <button key={x} type="button" onClick={() => setText(x)} className="rounded border border-border px-2 py-1 text-left text-xs text-foreground hover:bg-surface-2" data-testid="ai-draft-example">{x}</button>)}
              </div>
            </div>
            <p className="text-xs text-muted" data-keep-visible>{t('fx.ai.note')}</p>
          </>
        )}
        {err && <p role="alert" className="text-sm text-danger" data-testid="ai-draft-err">{err}</p>}
        {noModel && <Link href="/settings?tab=assistant" className="text-xs font-medium text-primary hover:underline" data-testid="ai-draft-models">{t('fx.ai.models')}</Link>}
      </div>
    </Modal>
  );
}
