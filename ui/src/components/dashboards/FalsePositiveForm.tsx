// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// False-positive form on a threat signal (new behaviour, rule hit) or a pattern detection (XSS, SQL injection, schema tampering ...), for
// admins and analysts: "only for <user/application>" or "for everyone"; the same SQL pattern (literals as ?) is not counted again.
// Marks are listed and undone under Pipeline -> Threat rules -> False positives.

import React, { useState } from 'react';
import { useI18n } from '@/i18n';
import { apiMessageText } from '@/lib/apiError';
import { useToast } from '@/components/ui/Toast';
import { useAuth } from '@/lib/auth';
import InfoHint from '@/components/ui/InfoHint';

interface FalsePositiveTarget {
  kind: 'new_template' | 'rule' | 'detector';
  rule_id?: string;
  entity_kind: 'user' | 'program';
  entity: string;
  template_hash: string;
  template: string;
}

export function FalsePositiveForm({ target, onDone }: { target: FalsePositiveTarget; onDone: () => void }) {
  const { t } = useI18n();
  const toast = useToast();
  const [note, setNote] = useState('');
  const [busy, setBusy] = useState(false);
  const { user } = useAuth();
  // Silencing a pattern detection for everyone is admin-only (the server enforces it too).
  const canAll = target.kind !== 'detector' || user?.role === 'admin';
  const mark = async (scope: 'entity' | 'all') => {
    setBusy(true);
    try {
      const r = await fetch('/api/v1/analysis/feedback', {
        method: 'POST', credentials: 'same-origin', headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ ...target, rule_id: target.rule_id || '', scope, note }),
      });
      const body = await r.json().catch(() => ({}));
      if (!r.ok) throw new Error(apiMessageText(body) || `HTTP ${r.status}`);
      toast(target.kind === 'detector' ? t('dashSec.sig.fpSavedHits', { n: Number(body.hits_moved) || 0 }) : t('dashSec.sig.fpSaved'), 'success');
      onDone();
    } catch (e: unknown) {
      toast(e instanceof Error ? e.message : String(e), 'error');
    } finally {
      setBusy(false);
    }
  };
  return (
    <div className="mt-2 flex flex-wrap items-center gap-2 rounded-md border border-border/60 bg-surface px-2 py-1.5 text-xs" onClick={(e) => e.stopPropagation()} data-testid="signal-fp">
      <span className="inline-flex items-center gap-1 font-medium text-foreground">{t('dashSec.sig.fpTitle')}<InfoHint text={t('dashSec.sig.fpHint')} label={t('dashSec.sig.fpTitle')} /></span>
      <input value={note} onChange={(e) => setNote(e.target.value)} maxLength={1000} placeholder={t('dashSec.sig.fpNote')}
        className="h-6 min-w-40 flex-1 rounded border border-border bg-background px-1.5 text-xs text-foreground" />
      <button type="button" disabled={busy} onClick={() => void mark('entity')} data-testid="signal-fp-entity"
        className="rounded border border-border px-2 py-0.5 font-medium text-foreground hover:bg-surface-2 disabled:opacity-50">
        {t(target.entity_kind === 'program' ? 'dashSec.sig.fpForProgram' : 'dashSec.sig.fpForUser', { name: target.entity })}
      </button>
      {canAll && (
        <button type="button" disabled={busy} onClick={() => void mark('all')} data-testid="signal-fp-all"
          className="rounded border border-border px-2 py-0.5 font-medium text-foreground hover:bg-surface-2 disabled:opacity-50">
          {t('dashSec.sig.fpForAll')}
        </button>
      )}
    </div>
  );
}
