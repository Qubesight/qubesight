// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useMemo, useState } from 'react';
import { useRouter } from 'next/navigation';
import { History, Inbox, Loader2 } from 'lucide-react';
import { useI18n } from '@/i18n';
import { Panel, fmtTime, useApi } from '@/components/assurance/shared';
import BriefingModal from '@/components/assistant/BriefingModal';
import EmptyState from '@/components/ui/EmptyState';
import Notice from '@/components/ui/Notice';
import StatusBadge from '@/components/ui/StatusBadge';
import DataTable, { type Column } from '@/components/ui/DataTable';
import HighlightedSummary from './HighlightedSummary';
import MetaList from '@/components/ui/MetaList';
import { SkeletonRows, SkeletonText } from '@/components/ui/Skeleton';
import { fmtNum } from '@/lib/format';
import { BRIEFING_URL, briefingEntities, briefingTone, type Briefing, type BriefingSeverity } from '@/lib/briefing';
import { mergeDecisionRows, resolveChecklist, type CheckRow } from '@/lib/decisionRows';
import { useBriefingLive } from '@/lib/useBriefingLive';
import { useDecisionCounts } from '@/lib/useDecisionCounts';

/** Dot colour of a severity (design tokens only). */
const DOT: Record<BriefingSeverity, string> = { critical: 'bg-danger', high: 'bg-danger', medium: 'bg-warning', info: 'bg-muted' };

const BTN = 'inline-flex h-control-sm shrink-0 cursor-pointer items-center justify-center gap-1.5 rounded-md border border-border-strong px-3 text-xs font-medium text-foreground hover:bg-surface-2';

/** Today's summary: the briefing's sentences only, one meta line and the button to earlier briefings (which also holds "Generate now"). */
function SummaryPanel({ b, error, reload }: { b: Briefing | null; error: string; reload: () => Promise<void> }) {
  const { t, locale } = useI18n();
  const [browse, setBrowse] = useState(false);
  const lang: 'tr' | 'en' = locale === 'en' ? 'en' : 'tr';
  let body: React.ReactNode;
  if (!b && error) {
    body = (
      <Notice tone="danger" role="alert" testId="briefing-error">
        <span className="flex items-center gap-3">
          {t('decisions.briefingLoadError')}
          <button type="button" onClick={() => void reload()} className={BTN}>{t('decisions.retry')}</button>
        </span>
      </Notice>
    );
  } else if (!b) {
    body = <SkeletonText lines={2} />;
  } else if (b.status === 'ready') {
    const summary = b.summary ? b.summary[lang] || b.summary.tr : '';
    const model = b.source === 'template' ? t('briefing.sourceTemplate') : b.llm?.provider ? [b.llm.provider, b.llm.model].filter(Boolean).join(' / ') : t('briefing.sourceLocal');
    body = (
      <div className="space-y-2">
        {summary ? <HighlightedSummary text={summary} entities={briefingEntities(b)} leadTone={briefingTone(b.items)} /> : <p className="text-sm text-muted" data-testid="briefing-summary">{t('briefing.nothingToDo')}</p>}
        <MetaList
          items={[
            { label: t('briefing.asOf'), value: b.generated_at ? fmtTime(b.generated_at) : '', hidden: !b.generated_at },
            { label: t('briefing.writtenByLabel'), value: <span data-testid="briefing-source">{model}</span> },
          ]}
        />
      </div>
    );
  } else if (b.status === 'generating' || b.generating) {
    body = <p className="text-sm text-muted" role="status" data-testid="briefing-generating">{t('briefing.generating')}</p>;
  } else {
    body = <p className="text-sm text-muted" role="status" data-testid="briefing-none">{b.settings?.enabled === false ? t('briefing.disabled') : t('briefing.noneYet', { time: b.settings?.time ?? '' })}</p>;
  }
  return (
    <Panel
      rule
      className="shrink-0"
      title={
        <span className="inline-flex flex-wrap items-center gap-2">
          {t('decisions.summary')}
          {b?.status === 'ready' && !b.is_today && <StatusBadge tone="warn" label={t('briefing.notToday')} />}
        </span>
      }
      actions={(
        <button type="button" onClick={() => setBrowse(true)} className={BTN} data-testid="briefing-history">
          <History className="h-3.5 w-3.5" aria-hidden="true" /> {t('decisions.briefingHistory')}
        </button>
      )}
      bodyClassName="max-h-48 overflow-auto p-4"
    >
      <div data-testid="decisions-briefing">{body}</div>
      {browse && <BriefingModal onClose={() => { setBrowse(false); void reload(); }} />}
    </Panel>
  );
}

/**
 * Decision Center, one page: today's summary on top, then ONE list "Things to check": the live waiting items (they vanish when their count is
 * 0) merged with the briefing's checklist (a snapshot from when the briefing was written; items for a screen that is already a waiting row
 * become that row's detail line). The list scrolls inside its panel.
 */
export default function DecisionCenter() {
  const { t, locale } = useI18n();
  const router = useRouter();
  const lang: 'tr' | 'en' = locale === 'en' ? 'en' : 'tr';
  const counts = useDecisionCounts();
  const briefing = useApi<Briefing>(BRIEFING_URL, 300000);
  const live = useBriefingLive(true);
  const b = briefing.data;
  // Live checklist when the server has the endpoint; otherwise the stored briefing's (a snapshot, dated in the Date column).
  // While the live answer is on its way the checklist is NOT drawn from the stored briefing (stale rows would flash and then vanish): a skeleton row stands in.
  const list = useMemo(() => (live.loading ? { items: [], stamp: '', live: false } : resolveChecklist(live, b)), [live, b]);
  const rows = useMemo(() => mergeDecisionRows(counts.items, list.items), [counts.items, list.items]);
  const pick = (x?: { tr: string; en: string }) => (x ? x[lang] || x.tr : '');
  const titleOf = (r: CheckRow) => (r.kind === 'waiting' ? t(`decisions.row.${r.source}.name`) : pick(r.text));
  const lineOf = (r: CheckRow) => (r.kind === 'waiting' ? pick(r.text) || t(`decisions.row.${r.source}.todo`) : pick(r.note));
  const updating = counts.pending.length > 0 || live.loading;
  const columns: Column<CheckRow>[] = [
    {
      key: 'severity',
      header: <span className="sr-only">{t('decisions.col.severity')}</span>,
      className: 'w-6',
      render: (r) => <span role="img" aria-label={t(`briefing.sev.${r.severity}`)} title={t(`briefing.sev.${r.severity}`)} className={`inline-block h-2.5 w-2.5 rounded-full ${DOT[r.severity]}`} />,
    },
    {
      key: 'count',
      header: t('decisions.col.count'),
      headerClassName: 'text-right',
      className: 'w-[72px] text-right text-sm font-semibold tabular-nums text-foreground',
      render: (r) => (r.unknown
        ? <span className="font-normal text-muted" title={t('decisions.unknown')} data-testid={`decisions-count-${r.source}`} data-unknown="1">—</span>
        : r.count > 0 ? <span data-testid={r.kind === 'waiting' ? `decisions-count-${r.source}` : undefined}>{fmtNum(r.count)}</span> : <span className="font-normal text-muted">—</span>),
    },
    {
      key: 'what',
      header: t('decisions.col.what'),
      className: 'w-full min-w-[12rem] whitespace-normal',
      render: (r) => (
        <span className="block min-w-0">
          <span className="line-clamp-2 font-medium text-foreground">{titleOf(r)}</span>
          {lineOf(r) && <span className="block truncate text-xs text-muted" title={lineOf(r)}>{lineOf(r)}</span>}
        </span>
      ),
    },
    {
      key: 'date',
      header: t('decisions.col.date'),
      headerClassName: 'hidden sm:table-cell',
      className: 'hidden w-[140px] whitespace-nowrap text-xs text-muted sm:table-cell',
      render: (r) =>
        r.kind === 'waiting' || !list.stamp ? (
          <span>{r.kind === 'waiting' ? (r.unknown ? t('decisions.unknown') : t('decisions.now')) : '—'}</span>
        ) : (
          <span title={list.live ? undefined : t('decisions.asOf', { time: fmtTime(list.stamp) })} data-testid={list.live ? undefined : 'decisions-snapshot'}>{fmtTime(list.stamp)}</span>
        ),
    },
  ];
  return (
    <div className="flex w-full min-w-0 flex-col gap-3 fit:min-h-0 fit:flex-1" data-testid="decisions-page">
      <SummaryPanel b={b} error={briefing.error} reload={briefing.reload} />
      <Panel
        rule
        className="flex min-h-0 min-w-0 flex-col fit:max-h-full"
        title={
          <span className="inline-flex flex-wrap items-baseline gap-x-2">
            {t('decisions.check')}
            <span className="text-sm font-normal tabular-nums text-muted" data-testid="decisions-total">{fmtNum(rows.length)}</span>
            <span className="text-xs font-normal text-muted" data-testid="decisions-summary">{t('decisions.checkSummary', { topics: fmtNum(rows.length), waiting: `${counts.approx ? '≥ ' : ''}${fmtNum(counts.total)}` })}</span>
            {updating && <span className="inline-flex items-center gap-1 text-xs font-normal text-muted" role="status" data-testid="decisions-updating"><Loader2 className="h-3 w-3 animate-spin" aria-hidden="true" />{t('decisions.updating')}</span>}
          </span>
        }
        bodyClassName="flex min-h-0 flex-1 flex-col overflow-auto"
      >
        {counts.error && !counts.items.length ? (
          <Notice tone="danger" role="alert" testId="decisions-error" className="p-4">
            <span className="flex items-center gap-3">
              {t('decisions.loadError')}
              <button type="button" onClick={() => void counts.reload()} className={BTN}>{t('decisions.retry')}</button>
            </span>
          </Notice>
        ) : counts.loading ? (
          <div data-testid="decisions-loading"><SkeletonRows rows={6} cols={3} /></div>
        ) : rows.length === 0 && !updating ? (
          <EmptyState size="sm" icon={Inbox} title={t('decisions.empty')} />
        ) : (
          <div data-testid="decisions-list">
            <DataTable
              stickyHeader
              columns={columns}
              rows={rows}
              rowKey={(r) => r.id}
              onRowClick={(r) => router.push(r.link)}
              rowLabel={titleOf}
              rowTestId={(r) => (r.kind === 'waiting' ? `decisions-row-${r.source}` : `decisions-row-b-${r.id.slice(2)}`)}
            />
            {updating && (
              // Each source that has not answered yet is a skeleton row (plus one for the checklist while its live answer is awaited); the rows that did answer are already listed above.
              <div data-testid="decisions-pending" data-sources={counts.pending.join(',')}><SkeletonRows rows={counts.pending.length + (live.loading ? 1 : 0)} cols={3} /></div>
            )}
          </div>
        )}
      </Panel>
    </div>
  );
}
