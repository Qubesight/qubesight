// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useEffect } from 'react';
import Link from 'next/link';
import { useRouter } from 'next/navigation';
import { History, Workflow } from 'lucide-react';
import { useI18n } from '@/i18n';
import { Panel, fmtRelative, fmtTime, useApi } from '@/components/assurance/shared';
import { fmtCompact, fmtNum } from '@/lib/format';
import InfoHint from '@/components/ui/InfoHint';
import EmptyState from '@/components/ui/EmptyState';
import StatusBadge, { statusTone } from '@/components/ui/StatusBadge';
import { Kpi, KpiRow } from '@/components/ui/Kpi';
import DataTable, { type Column } from '@/components/ui/DataTable';
import { SkeletonRows } from '@/components/ui/Skeleton';
import { ORCH_CHANGED } from '@/components/agents/types';
import { RunResultBadge } from '@/components/orchestration/RunResultBadge';
import { fmtRunMs, type RunRow } from '@/components/orchestration/types';
import { AI_HUB_URL, type AIHubOverview, type AIHubWorker } from './aiHubShared';

// Links into the Flows screen (the old Agents / Automations / Runs tabs live there): agents -> the agent list, runs -> the all-runs panel.
const hubTab = (tab: string) => `/assistant/hub?tab=flows${tab === 'agents' ? '&view=agents' : tab === 'runs' ? '&runs=1' : ''}`;

// Orchestration -> Overview. The page answers two questions: what is working by itself (KPIs + "At work": agents and automations) and what it did
// ("Last runs"). What waits for a person is in the Decision Center (/decisions). Rows have a fixed height and are never stretched to fill the panel.

const BTN = 'inline-flex h-control-sm cursor-pointer items-center justify-center gap-1.5 rounded-md border border-border-strong px-3 text-xs font-medium text-foreground hover:bg-surface-2';
const LINK = 'text-xs font-medium text-primary hover:underline';
const RECENT_RUNS = 8;

/** Model and pause state as badges; the page explanation on the right. */
function StatusStrip({ data }: { data: AIHubOverview }) {
  const { t } = useI18n();
  const a = data.assistant;
  const active = a.external_active && a.provider;
  const none = !a.external_active && !a.local_available;
  return (
    <div className="flex shrink-0 flex-wrap items-center gap-2" data-testid="ai-hub-status">
      <StatusBadge
        tone={none ? 'warn' : 'ok'}
        label={active ? t('aiHub.statusActive', { name: a.provider as string }) : none ? t('aiHub.statusNone') : t('aiHub.statusLocal')}
        testId="ai-hub-model"
      />
      {active && a.local_available && <StatusBadge tone="info" label={t('aiHub.statusLocal')} />}
      {a.cooling_down && <StatusBadge tone="warn" label={t('orch.status.cooling')} />}
      {data.paused && <StatusBadge tone="warn" label={t('orch.status.paused')} testId="ai-hub-paused" />}
      {a.last_ok_at && (
        <span className="text-xs text-muted" title={fmtTime(a.last_ok_at)}>
          {t('aiHub.statusLast', { time: fmtRelative(a.last_ok_at) })}
        </span>
      )}
      {none && (
        <Link href="/settings?tab=assistant" className={LINK} data-testid="ai-hub-status-setup">
          {t('aiHub.statusSetup')}
        </Link>
      )}
      <span className="ml-auto inline-flex items-center gap-2">
        <InfoHint text={t('aiHub.infoHint')} />
      </span>
    </div>
  );
}

/** Today's figures. Each clickable tile filters or opens the tab that answers it. */
function Figures({ data }: { data: AIHubOverview }) {
  const { t } = useI18n();
  const running = (data.at_work ?? []).filter((w) => w.running).length;
  const today = data.today;
  return (
    <KpiRow className="shrink-0 grid-cols-3" testId="ai-hub-today">
      <Kpi compact label={t('orch.kpi.running')} value={fmtNum(running)} tone={running > 0 ? 'info' : 'default'} href={hubTab('runs')} testId="ai-hub-kpi-running" />
      <Kpi compact label={t('orch.kpi.runsToday')} value={fmtNum(today?.runs ?? 0)} sub={t('orch.kpi.proposalsToday', { n: fmtNum(today?.proposals ?? 0) })} href={hubTab('runs')} testId="ai-hub-kpi-runs" />
      <Kpi compact label={t('orch.kpi.tokensToday')} value={fmtCompact(today?.tokens ?? 0)} hint={t('orch.kpi.tokensHint')} testId="ai-hub-kpi-tokens" />
    </KpiRow>
  );
}

function sortWorkers(list: AIHubWorker[]): AIHubWorker[] {
  return [...list].sort((a, b) => Number(b.running) - Number(a.running) || (b.last_run_at || '').localeCompare(a.last_run_at || ''));
}

function AtWorkPanel({ items }: { items: AIHubWorker[] }) {
  const { t, locale } = useI18n();
  const router = useRouter();
  const rows = sortWorkers(items);
  const nameOf = (w: AIHubWorker) => (locale === 'en' && w.name_en ? w.name_en : w.name);
  const columns: Column<AIHubWorker>[] = [
    { key: 'name', header: t('orch.work.col.name'), className: 'max-w-0 w-full min-w-[10rem] truncate font-medium', render: (w) => <span title={nameOf(w)}>{nameOf(w)}</span> },
    { key: 'kind', header: t('orch.work.col.kind'), className: 'whitespace-nowrap text-muted', render: (w) => t(`orch.work.kind.${w.kind}`) },
    { key: 'mode', header: t('orch.work.col.mode'), render: (w) => <StatusBadge tone={statusTone(w.mode)} label={t(`automation.mode.${w.mode}`)} /> },
    {
      key: 'state',
      header: t('orch.agents.col.lastRun'),
      className: 'whitespace-nowrap',
      render: (w) =>
        w.running ? (
          <StatusBadge tone="running" label={t('orch.work.running')} />
        ) : (
          <span className="text-muted" title={w.last_run_at ? fmtTime(w.last_run_at) : undefined}>{w.last_run_at ? fmtRelative(w.last_run_at) : '—'}</span>
        ),
    },
    { key: 'runs', header: t('orch.work.col.runs'), headerClassName: 'text-right', className: 'text-right tabular-nums', render: (w) => fmtNum(w.today_runs) },
    { key: 'proposals', header: t('orch.work.col.proposals'), headerClassName: 'text-right', className: 'text-right tabular-nums', render: (w) => fmtNum(w.today_proposals) },
  ];
  return (
    <Panel
      rule
      className="flex min-h-0 min-w-0 flex-col fit:max-h-full"
      title={t('orch.work.title')}
      info={t('orch.work.info')}
      actions={
        <span className="flex items-center gap-3">
          <Link href={hubTab('agents')} className={LINK}>{t('orch.work.allAgents')}</Link>
          <Link href={hubTab('automations')} className={LINK}>{t('orch.work.allAutomations')}</Link>
        </span>
      }
      bodyClassName="flex min-h-0 flex-1 flex-col overflow-auto"
    >
      <div className="min-h-0" data-testid="ai-hub-atwork">
        {rows.length === 0 ? (
          <EmptyState size="sm" icon={Workflow} title={t('orch.work.empty')} />
        ) : (
          <DataTable
            dense
            columns={columns}
            rows={rows}
            rowKey={(w) => `${w.kind}-${w.id}`}
            onRowClick={(w) => router.push(w.link)}
            rowLabel={nameOf}
            rowTestId="ai-hub-atwork-row"
          />
        )}
      </div>
    </Panel>
  );
}

/** The most recent runs of agents and automations: when, which, result and what it did. Opens the Runs tab. */
function LastRunsPanel() {
  const { t, locale } = useI18n();
  const router = useRouter();
  const api = useApi<{ runs: RunRow[] }>(`/api/v1/agents/runs?limit=${RECENT_RUNS}`, 30000);
  const rows = [...(api.data?.runs ?? [])].sort((a, b) => (b.started_at || '').localeCompare(a.started_at || '')).slice(0, RECENT_RUNS);
  const nameOf = (r: RunRow) => (locale === 'en' && r.name_en ? r.name_en : r.name);
  const columns: Column<RunRow>[] = [
    { key: 'time', header: t('orch.runs.col.time'), className: 'whitespace-nowrap text-muted', render: (r) => <span title={fmtTime(r.started_at)}>{fmtRelative(r.started_at)}</span> },
    { key: 'name', header: t('orch.runs.col.name'), className: 'max-w-0 w-full truncate font-medium', render: (r) => <span title={nameOf(r)}>{nameOf(r)}</span> },
    { key: 'result', header: t('orch.runs.col.result'), render: (r) => <RunResultBadge result={r.result} failedTools={r.failed_tools} /> },
    { key: 'duration', header: t('orch.runs.col.duration'), headerClassName: 'text-right', className: 'whitespace-nowrap text-right tabular-nums text-muted', render: (r) => fmtRunMs(r.duration_ms, locale === 'tr' ? 'tr' : 'en') },
    { key: 'proposals', header: t('orch.last.col.proposals'), headerClassName: 'text-right', className: 'text-right tabular-nums', render: (r) => fmtNum(r.proposals) },
  ];
  return (
    <Panel
      rule
      className="flex min-h-0 min-w-0 flex-col fit:max-h-full"
      title={t('orch.last.title')}
      info={t('orch.last.info')}
      actions={<Link href={hubTab('runs')} className={LINK}>{t('orch.last.all')}</Link>}
      bodyClassName="flex min-h-0 flex-1 flex-col overflow-auto"
    >
      <div className="min-h-0" data-testid="ai-hub-lastruns">
        {api.error && !api.data ? (
          <p className="flex items-center gap-3 p-4 text-sm text-danger" role="alert" data-testid="ai-hub-lastruns-error">
            {t('aiHub.loadError')}
            <button type="button" onClick={() => void api.reload()} className={BTN}>{t('aiHub.retry')}</button>
          </p>
        ) : !api.data ? (
          <SkeletonRows rows={5} cols={4} />
        ) : rows.length === 0 ? (
          <EmptyState size="sm" icon={History} title={t('orch.last.empty')} />
        ) : (
          <DataTable dense columns={columns} rows={rows} rowKey={(r) => `${r.kind}-${r.run_id}`} onRowClick={() => router.push(hubTab('runs'))} rowLabel={nameOf} rowTestId="ai-hub-lastruns-row" />
        )}
      </div>
    </Panel>
  );
}

/** Orchestration -> Overview. All numbers come from the server; nothing is estimated in the browser. */
export default function AIHub() {
  const { t } = useI18n();
  const { data, error, reload } = useApi<AIHubOverview>(AI_HUB_URL, 30000);
  useEffect(() => {
    const on = () => void reload();
    window.addEventListener(ORCH_CHANGED, on);
    return () => window.removeEventListener(ORCH_CHANGED, on);
  }, [reload]);
  if (!data && error) {
    return (
      <div className="flex items-center gap-3 text-sm text-danger" role="alert" data-testid="ai-hub-error">
        {t('aiHub.loadError')}
        <button type="button" onClick={() => void reload()} className={BTN}>{t('aiHub.retry')}</button>
      </div>
    );
  }
  if (!data || !Array.isArray(data.jobs)) return <div className="rounded-lg border border-border bg-surface"><SkeletonRows rows={8} /></div>;
  return (
    <div className="flex w-full min-w-0 flex-col gap-3 fit:min-h-0 fit:flex-1" data-testid="ai-hub">
      <StatusStrip data={data} />
      <Figures data={data} />
      <div className="grid min-w-0 items-start gap-3 lg:grid-cols-2 fit:min-h-0 fit:flex-1" data-testid="ai-hub-cards">
        <AtWorkPanel items={data.at_work ?? []} />
        <LastRunsPanel />
      </div>
    </div>
  );
}
