// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import { Snowflake, Layers } from 'lucide-react';
import { useI18n } from '@/i18n';
import { fmtDay, fmtNum } from '@/lib/format';
import InfoHint from '@/components/ui/InfoHint';
import StatusBadge from '@/components/ui/StatusBadge';
import type { ReportSourceView } from './reportSource';

/** Three widths (the footer must stay one line next to the open side menu): full text from 1600 px, short text from 1400 px, below that an icon with the numbers only; the full text is always the tooltip and the accessible name. */
const FULL = 'hidden [@media(min-width:1600px)]:inline';
const SHORT = 'hidden [@media(min-width:1400px)]:inline [@media(min-width:1600px)]:hidden';
const SHORT_ONLY = '[@media(min-width:1400px)]:hidden';

/** Footer chip: which part of the range came from live ClickHouse data and which from the archive. */
export function ReportSourceChip({ view }: { view: ReportSourceView }) {
  const { t } = useI18n();
  if (view.kind === 'none') return null;
  if (view.kind === 'cold') {
    return (
      <span className="inline-flex items-center gap-1" data-testid="report-cold-source">
        <StatusBadge tone="info" icon={Snowflake} label={t('reportsPage.kpi.cold')} title={t('reportsPage.bar.coldSource')} />
        <InfoHint text={t('reportsPage.bar.coldSourceTitle')} />
      </span>
    );
  }
  const params = { live: fmtNum(view.live), archive: fmtNum(view.archive) };
  let full: string;
  let short: string;
  if (view.kind === 'live') { full = t('reportsPage.source.live'); short = t('reportsPage.source.liveShort'); }
  else if (view.kind === 'searching') { full = t('reportsPage.source.searching'); short = t('reportsPage.source.searchingShort'); }
  else { full = t('reportsPage.source.split', params); short = t('reportsPage.source.splitShort', params); }
  const hint = view.kind === 'archive'
    ? `${t('reportsPage.source.hint')}${view.liveFrom ? ` ${t('reportsPage.source.hintFrom', { date: fmtDay(view.liveFrom) })}` : ''}`
    : '';
  return (
    <span className="inline-flex items-center gap-1 text-xs text-muted" data-testid="report-source" data-state={view.kind} title={full}>
      <span className={FULL}>{full}</span>
      {view.kind === 'archive' ? (
        <>
          <span className={SHORT}>{short}</span>
          <span className={`${SHORT_ONLY} inline-flex items-center gap-1 tabular-nums`} aria-label={full}><Layers className="h-3.5 w-3.5" aria-hidden="true" />{params.live} · {params.archive}</span>
        </>
      ) : <span className="[@media(min-width:1600px)]:hidden">{short}</span>}
      {hint && <InfoHint text={hint} />}
    </span>
  );
}
