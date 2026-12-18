// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Body of the daily briefing: item counts per priority (clickable filters), the summary (first sentence, the rest on demand), today's
// checklist (each item links to its screen) and the source facts. Used by the Decision Center's briefing panel and by the
// "Earlier briefings" dialog.

import React, { useMemo, useState } from 'react';
import { ExternalLink } from 'lucide-react';
import { useI18n } from '@/i18n';
import { fmtDateTime } from '@/lib/format';
import { briefingEntities, briefingTone, type Briefing, type BriefingSeverity } from '@/lib/briefing';
import HighlightedSummary from '@/components/decisions/HighlightedSummary';
import { Kpi, KpiRow } from '@/components/ui/Kpi';
import MetaList from '@/components/ui/MetaList';
import StatusBadge, { type BadgeTone } from '@/components/ui/StatusBadge';

const SEVERITIES: BriefingSeverity[] = ['critical', 'high', 'medium', 'info'];
// Same scale as severityTone elsewhere: critical and high are red, medium amber, info neutral.
const SEV_TONE: Record<BriefingSeverity, BadgeTone> = { critical: 'danger', high: 'danger', medium: 'warn', info: 'neutral' };
const KPI_TONE = { critical: 'danger', high: 'danger', medium: 'warning', info: 'default' } as const;

/** First sentence of a generated paragraph; the rest is shown on demand. */
function firstSentence(text: string): string {
  const m = text.match(/^[\s\S]*?[.!?](?=\s|$)/);
  return m ? m[0] : text;
}

// heading / onNavigate / compact are accepted for older callers: items open in a new tab and nothing has to close.
export default function BriefingView({ b }: { b: Briefing }) {
  const { t, locale } = useI18n();
  const lang: 'tr' | 'en' = locale === 'en' ? 'en' : 'tr';
  // '' = what needs attention first (critical and high when there are any), 'all' = every item, or one priority.
  const [sev, setSev] = useState<BriefingSeverity | '' | 'all'>('');
  const [full, setFull] = useState(false);
  const model = b.source === 'template' ? t('briefing.sourceTemplate') : b.llm?.provider ? [b.llm.provider, b.llm.model].filter(Boolean).join(' / ') : t('briefing.sourceLocal');
  const counts = useMemo(() => {
    const c: Record<BriefingSeverity, number> = { critical: 0, high: 0, medium: 0, info: 0 };
    for (const it of b.items) c[it.severity] = (c[it.severity] ?? 0) + 1;
    return c;
  }, [b.items]);
  const summary = b.summary ? b.summary[lang] || b.summary.tr : '';
  const lead = firstSentence(summary);
  const urgent = counts.critical + counts.high;
  const items =
    sev === 'all' || (sev === '' && (urgent === 0 || urgent === b.items.length))
      ? b.items
      : sev === ''
        ? b.items.filter((it) => it.severity === 'critical' || it.severity === 'high')
        : b.items.filter((it) => it.severity === sev);
  const hidden = b.items.length - items.length;
  return (
    <div className="flex min-h-0 flex-col gap-3" data-testid="briefing-view">
      {b.items.length > 0 && (
        <KpiRow className="grid-cols-2 md:grid-cols-4" testId="briefing-counts">
          {SEVERITIES.map((s) => (
            <Kpi
              key={s}
              compact
              label={t(`briefing.sev.${s}`)}
              value={counts[s]}
              tone={counts[s] ? KPI_TONE[s] : 'default'}
              active={sev === s}
              onClick={() => setSev((cur) => (cur === s ? '' : s))}
              disabled={counts[s] === 0}
              testId={`briefing-count-${s}`}
            />
          ))}
        </KpiRow>
      )}
      {summary && (
        <div>
          <HighlightedSummary text={full || lead === summary ? summary : lead} entities={briefingEntities(b)} leadTone={briefingTone(b.items)} />
          {lead !== summary && (
            <button type="button" onClick={() => setFull((f) => !f)} className="mt-1 cursor-pointer text-xs font-medium text-primary hover:underline" data-testid="briefing-summary-toggle" aria-expanded={full}>
              {full ? t('briefing.showLess') : t('briefing.showMore')}
            </button>
          )}
        </div>
      )}
      {b.items.length > 0 ? (
        <div className="min-h-0">
          <h4 className="mb-1 border-b border-border pb-1.5 text-sm font-medium text-foreground">{t('briefing.todo')}</h4>
          <ul data-testid="briefing-items">
            {items.map((it) => {
              const note = it.note ? it.note[lang] || it.note.tr : '';
              return (
                <li key={it.id}>
                  {/* Opens in a new tab so the briefing stays open here and the items can be worked through in order. */}
                  <a
                    href={it.link}
                    target="_blank"
                    rel="noopener noreferrer"
                    title={note ? `${note} (${t('briefing.openNewTab')})` : t('briefing.openNewTab')}
                    className="group flex items-center gap-3 border-b border-border px-1 py-2 text-sm hover:bg-surface-2"
                    data-testid={`briefing-item-${it.id}`}
                  >
                    <StatusBadge tone={SEV_TONE[it.severity] ?? 'neutral'} label={t(`briefing.sev.${it.severity}`)} className="min-w-[4.75rem] shrink-0 justify-center" />
                    <span className="min-w-0 flex-1 truncate font-medium text-foreground">{it.text[lang] || it.text.tr}</span>
                    {note && <span className="sr-only">{note}</span>}
                    <ExternalLink className="h-3.5 w-3.5 shrink-0 text-muted group-hover:text-primary" aria-hidden="true" />
                    <span className="sr-only">{t('briefing.openNewTab')}</span>
                  </a>
                </li>
              );
            })}
          </ul>
          {hidden > 0 && (
            <button type="button" onClick={() => setSev('all')} className="mt-1 cursor-pointer px-1 text-xs font-medium text-primary hover:underline" data-testid="briefing-show-all">
              {t('briefing.showAllItems', { n: b.items.length })}
            </button>
          )}
          {b.more > 0 && <p className="mt-1 px-1 text-xs text-muted">{t('briefing.more', { n: b.more })}</p>}
        </div>
      ) : (
        <p className="text-sm text-muted">{t('briefing.nothingToDo')}</p>
      )}
      <MetaList
        className="border-t border-border pt-2"
        items={[
          { label: t('briefing.asOf'), value: b.generated_at ? fmtDateTime(b.generated_at) : '', hidden: !b.generated_at },
          { label: t('briefing.writtenByLabel'), value: <span data-testid="briefing-source">{model}</span> },
        ]}
      />
    </div>
  );
}
