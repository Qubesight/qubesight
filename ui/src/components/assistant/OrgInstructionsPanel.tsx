// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Settings -> Assistant -> Instructions: extra instructions an administrator writes per feature (chat, briefing, Investigate, sensitive-data
// review). The built-in prompts do not change: the text is appended after them as a labelled block and cannot override their rules
// (read-only tools, no deletes, masking, JSON output, instructions inside data are ignored). The server caps the length and the local model
// uses only the first part. Everyone who sees the tab can read them; saving and "Try" are admin-only. Every change is audit-logged.

import React, { useEffect, useState } from 'react';
import { FlaskConical, RotateCcw, Save } from 'lucide-react';
import { noticeText, type UiNotice } from '@/lib/notice';
import { useI18n } from '@/i18n';
import { fetchWithRetry } from '@/lib/api';
import { apiErrorText } from '@/lib/apiError';
import { fmtDateTime } from '@/lib/format';
import { useCapabilities } from '@/lib/capabilities';
import LocalModelNotice from '@/components/ui/LocalModelNotice';
import { useAIJob } from '@/lib/useAIJob';
import { Card } from '@/components/ui/Card';
import InfoHint from '@/components/ui/InfoHint';
import MetaList from '@/components/ui/MetaList';
import Notice from '@/components/ui/Notice';
import StatusBadge from '@/components/ui/StatusBadge';
import { Btn, useApi } from '@/components/assurance/shared';
import ChatMarkdown from '@/components/assistant/ChatMarkdown';

type Feature = 'chat' | 'briefing' | 'investigate' | 'sensitive';
const FEATURES: Feature[] = ['chat', 'briefing', 'investigate', 'sensitive'];
const URL = '/api/v1/assistant/org-instructions';

interface OrgView {
  chat: string; briefing: string; investigate: string; sensitive?: string; updated_at?: string; updated_by?: string;
  limits: { max_chars: number; local_chars: number };
  blocks: Record<Feature, { external: string; local: string }>;
}

type Loc = { tr: string; en: string };
interface Preview {
  blocks: { external: string; local: string };
  briefing?: { summary?: Loc; items?: { id: string; text: Loc; note?: Loc }[]; source?: string; fallback?: string; fallback_en?: string };
  chat?: { question: string; answer?: { text: string } };
}

export default function OrgInstructionsPanel({ canEdit }: { canEdit: boolean }) {
  // The sensitive-data review instruction exists only while that feature is licensed and on.
  const sensOn = useCapabilities().hasCapability('sensitive_ai_review');
  const { t, locale } = useI18n();
  const api = useApi<OrgView>(URL, 0);
  const v = api.data;
  const [draft, setDraft] = useState<Record<Feature, string>>({ chat: '', briefing: '', investigate: '', sensitive: '' });
  const [busy, setBusy] = useState<string>('');
  const aj = useAIJob<Preview>('org_preview', 'preview');
  const [notice, setNotice] = useState<UiNotice | null>(null);
  const [preview, setPreview] = useState<{ f: Feature; p: Preview } | null>(null);
  const max = v?.limits.max_chars ?? 2000;
  const L = (l?: Loc) => (l ? (locale === 'en' ? l.en : l.tr) : '');

  useEffect(() => {
    if (v) setDraft({ chat: v.chat, briefing: v.briefing, investigate: v.investigate, sensitive: v.sensitive || '' });
  }, [v?.chat, v?.briefing, v?.investigate, v?.sensitive]); // eslint-disable-line react-hooks/exhaustive-deps

  const put = async (body: Partial<Record<Feature, string>>, key: string) => {
    setBusy(key);
    setNotice(null);
    try {
      const r = await fetchWithRetry<OrgView>(URL, { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body), maxRetries: 0 });
      setNotice(r.ok ? { ok: true, key: 'orgInstr.saved' } : { ok: false, text: apiErrorText(r.error) || `HTTP ${r.status}` });
      if (r.ok) void api.reload();
    } finally {
      setBusy('');
    }
  };
  const tryIt = async (f: Feature) => {
    setBusy(`try:${f}`);
    setNotice(null);
    setPreview(null);
    try {
      // A briefing preview can take minutes on the local model: it runs as a polled job without an overall time limit.
      const r = await aj.run(`${URL}/preview`, { feature: f, text: draft[f], lang: locale === 'en' ? 'en' : 'tr' });
      if (!r || r.cancelled) return;
      if (r.ok && r.data) setPreview({ f, p: r.data });
      else setNotice({ ok: false, text: apiErrorText(r.error) || `HTTP ${r.status}` });
    } finally {
      setBusy('');
    }
  };

  const shown = FEATURES.filter((f) => f !== 'sensitive' || sensOn);
  const dirtyOf = (f: Feature) => (v ? draft[f] !== (v[f] || '') : false);
  // One primary action per view: only the first block with unsaved text gets the filled Save button.
  const firstDirty = shown.find((f) => dirtyOf(f));

  return (
    <Card
      variant="setting"
      testId="org-instructions"
      heading={t('orgInstr.title')}
      info={t('orgInstr.intro', { max: String(max), local: String(v?.limits.local_chars ?? 400) })}
    >
      {api.error && <Notice tone="danger" role="alert">{api.error}</Notice>}
      {aj.busy && <LocalModelNotice job={aj.job} slow={aj.slow} startedAt={aj.startedAt} onCancel={aj.job ? () => void aj.cancel() : undefined} />}
      <div className="grid grid-cols-1 gap-x-6 gap-y-4 xl:grid-cols-2">
        {shown.map((f) => {
          const len = [...draft[f]].length;
          const dirty = dirtyOf(f);
          return (
            <div key={f} className="min-w-0 space-y-1.5" data-testid={`org-${f}`}>
              <div className="flex items-center gap-1.5">
                <span className="text-sm font-medium text-foreground">{t(`orgInstr.feature.${f}`)}</span>
                <InfoHint text={t(`orgInstr.featureHint.${f}`)} />
                <span className="ml-auto">
                  {len > max ? <StatusBadge tone="danger" label={`${len}/${max}`} /> : <span className="text-xs tabular-nums text-muted">{len}/{max}</span>}
                </span>
              </div>
              <textarea
                value={draft[f]}
                onChange={(e) => setDraft((d) => ({ ...d, [f]: e.target.value }))}
                readOnly={!canEdit}
                rows={3}
                aria-label={t(`orgInstr.feature.${f}`)}
                placeholder={t(`orgInstr.placeholder.${f}`)}
                className="w-full resize-y rounded-md border border-border-strong bg-background px-3 py-2 text-sm text-foreground focus:border-primary focus:outline-none"
                data-testid={`org-text-${f}`}
              />
              {canEdit && (
                <div className="flex flex-wrap items-center justify-end gap-2">
                  {v?.[f] && (
                    <Btn variant="ghost" onClick={() => void put({ [f]: '' }, `reset:${f}`)} loading={busy === `reset:${f}`} testId={`org-reset-${f}`}>
                      <RotateCcw className="h-3.5 w-3.5" /> {t('orgInstr.reset')}
                    </Btn>
                  )}
                  <Btn onClick={() => void tryIt(f)} loading={busy === `try:${f}`} disabled={len > max} testId={`org-try-${f}`}>
                    <FlaskConical className="h-3.5 w-3.5" /> {t('orgInstr.try')}
                  </Btn>
                  <Btn variant={f === firstDirty ? 'primary' : 'secondary'} onClick={() => void put({ [f]: draft[f] }, `save:${f}`)} loading={busy === `save:${f}`} disabled={!dirty || len > max} testId={`org-save-${f}`}>
                    <Save className="h-3.5 w-3.5" /> {t('common.save')}
                  </Btn>
                </div>
              )}
              {preview?.f === f && (
                <div className="space-y-2 border-t border-border pt-2 text-sm" data-testid={`org-preview-${f}`}>
                  {preview.p.chat && (
                    <div>
                      <p className="text-muted">{t('orgInstr.testQuestion', { q: preview.p.chat.question })}</p>
                      <div className="mt-1 border-l border-border-strong pl-3"><ChatMarkdown text={preview.p.chat.answer?.text || '—'} /></div>
                    </div>
                  )}
                  {preview.p.briefing && (
                    <div className="space-y-1">
                      <p className="whitespace-pre-line text-foreground">{L(preview.p.briefing.summary)}</p>
                      <ul className="list-disc pl-4 text-muted">{(preview.p.briefing.items || []).map((it) => <li key={it.id}>{L(it.text)}{it.note ? ` — ${L(it.note)}` : ''}</li>)}</ul>
                      {preview.p.briefing.fallback && (
                        <Notice tone="warn" role="status">
                          {t('briefing.settings.fallback', { why: locale === 'en' && preview.p.briefing.fallback_en ? preview.p.briefing.fallback_en : preview.p.briefing.fallback })}
                        </Notice>
                      )}
                    </div>
                  )}
                  <details>
                    <summary className="cursor-pointer text-muted">{t('orgInstr.block')}</summary>
                    <pre className="mt-1 max-h-40 overflow-auto whitespace-pre-wrap break-words rounded-md bg-surface-2 p-2 font-mono text-xs text-foreground">{preview.p.blocks.external || t('orgInstr.noBlock')}</pre>
                    {preview.p.blocks.local !== preview.p.blocks.external && (
                      <>
                        <p className="mt-1 text-muted">{t('orgInstr.blockLocal')}</p>
                        <pre className="mt-1 max-h-32 overflow-auto whitespace-pre-wrap break-words rounded-md bg-surface-2 p-2 font-mono text-xs text-foreground">{preview.p.blocks.local}</pre>
                      </>
                    )}
                  </details>
                </div>
              )}
            </div>
          );
        })}
      </div>
      {v?.updated_at && (
        <MetaList
          className="border-t border-border pt-3"
          items={[
            { label: t('orgInstr.updated'), value: fmtDateTime(v.updated_at) },
            { label: t('orgInstr.updatedBy'), value: v.updated_by },
          ]}
        />
      )}
      {notice && (
        <Notice tone={notice.ok ? 'ok' : 'danger'} role="status">
          {noticeText(t, notice)}
        </Notice>
      )}
    </Card>
  );
}
