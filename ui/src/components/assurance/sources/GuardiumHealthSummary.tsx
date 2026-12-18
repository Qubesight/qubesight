// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// One-glance Guardium summary above Source Health: device count, healthy / with problems, agents, last state change. The detailed view
// (issues, device and agent tables, telemetry, "Check now") lives only in Guardium -> Health and is not repeated here; both read the same
// endpoint. The whole card links there when the role can open that tab; otherwise it is a static card.

import React, { useMemo } from 'react';
import { useI18n } from '@/i18n';
import { useAccess } from '@/components/shell/useAccess';
import { HUB_TABS, visibleTabs } from '@/lib/nav';
import { SkeletonKpi } from '@/components/ui/Skeleton';
import { Card } from '@/components/ui/Card';
import InfoHint from '@/components/ui/InfoHint';
import MetaList from '@/components/ui/MetaList';
import StatusBadge, { type BadgeTone } from '@/components/ui/StatusBadge';
import { ErrorBox, fmtNum, fmtTime, useApi } from '../shared';

type HState = 'up' | 'degraded' | 'down' | 'unknown';
interface Counts { total: number; up: number; degraded: number; down: number; unknown: number }
interface HealthEvent { ts: string; cm_ip: string; name?: string; source: string; from_state?: string; to_state?: string }
interface OverviewLite {
  configured: boolean;
  verdict: 'ok' | 'attention' | 'critical' | 'unknown';
  summary?: Partial<Record<'units' | 'agents', Counts>> | null;
  issues?: { severity?: string }[] | null;
  events?: HealthEvent[] | null;
}

const EMPTY: Counts = { total: 0, up: 0, degraded: 0, down: 0, unknown: 0 };
const DETAILS_HREF = '/guardium?tab=health';
const VERDICT_TONE: Record<OverviewLite['verdict'], BadgeTone> = { ok: 'ok', attention: 'warn', critical: 'danger', unknown: 'neutral' };

export default function GuardiumHealthSummary() {
  const { t } = useI18n();
  const access = useAccess();
  const { data, error, reload } = useApi<OverviewLite>('/api/v1/guardium/health/overview', 60000);
  // The card links only when Guardium -> Health is visible to this role and install (same rule as the sidebar).
  const canOpen = useMemo(() => visibleTabs(HUB_TABS.guardium, access).some((tab) => tab.id === 'health'), [access]);
  const lastChange = useMemo(() => (data?.events || []).find((e) => e.source === 'transition'), [data]);

  if (error && !data) return <ErrorBox error={error} onRetry={reload} />;
  if (!data) return <SkeletonKpi count={4} />;

  const state = (s?: string) => t(`guardHealth.state.${(s || 'unknown') as HState}`);
  const units = data.summary?.units || EMPTY;
  const agents = data.summary?.agents || EMPTY;
  const problems = units.down + units.degraded;
  const issues = data.issues?.length || 0;
  const critical = (data.issues || []).filter((i) => i.severity === 'critical').length;
  const verdictLabel = !data.configured
    ? t('guardHealth.verdict.notConfigured')
    : {
        ok: t('guardHealth.verdict.ok'),
        attention: t('guardHealth.verdict.attention', { n: issues }),
        critical: t('guardHealth.verdict.critical', { n: issues, c: critical }),
        unknown: t('guardHealth.verdict.unknown'),
      }[data.verdict];
  const changeText = lastChange
    ? `${lastChange.name || lastChange.cm_ip}: ${lastChange.from_state ? state(lastChange.from_state) : t('guardHealth.events.firstSeen')} → ${state(lastChange.to_state)}`
    : t('assurance.sources.guardiumSummary.noChange');

  const body = (
    <div className="space-y-2 px-4 py-3 pr-10" data-testid="guardium-summary">
      <div className="flex flex-wrap items-center gap-2">
        <span className="text-sm font-medium text-foreground">{t('assurance.sources.guardiumSummary.title')}</span>
        <StatusBadge tone={data.configured ? VERDICT_TONE[data.verdict] : 'neutral'} label={verdictLabel} testId="guardium-summary-verdict" />
        {canOpen ? (
          <span className="ml-auto whitespace-nowrap text-xs font-medium text-primary">{t('assurance.sources.guardiumSummary.open')}</span>
        ) : (
          <InfoHint text={t('assurance.sources.guardiumSummary.hint')} />
        )}
      </div>
      {data.configured ? (
        <MetaList
          items={[
            { label: t('assurance.sources.guardiumSummary.devices'), value: fmtNum(units.total) },
            { label: t('assurance.sources.guardiumSummary.healthy'), value: fmtNum(units.up) },
            {
              label: t('assurance.sources.guardiumSummary.problems'),
              value: units.unknown ? `${fmtNum(problems)} (${t('guardHealth.stats.nUnknown', { n: units.unknown })})` : fmtNum(problems),
            },
            { label: t('assurance.sources.guardiumSummary.agentsLabel'), value: `${fmtNum(agents.up)}/${fmtNum(agents.total)}` },
            { label: t('assurance.sources.guardiumSummary.lastChange'), value: <span className="block max-w-[26rem] truncate">{changeText}</span>, title: changeText },
            { label: t('assurance.sources.guardiumSummary.changedAt'), value: lastChange ? fmtTime(lastChange.ts) : '', hidden: !lastChange },
          ]}
        />
      ) : (
        <p className="text-xs text-muted">{t('guardHealth.verdict.notConfiguredSub')}</p>
      )}
    </div>
  );

  if (!canOpen) return <Card>{body}</Card>;
  return (
    <Card href={DETAILS_HREF} testId="guardium-summary-open">
      {body}
    </Card>
  );
}
