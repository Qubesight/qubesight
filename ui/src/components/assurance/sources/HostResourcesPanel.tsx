// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// System and cluster -> Status: "Server resources" (docs/ALARMS_CLUSTER_SILENCE_AND_HOST.md C5). One card per node: disk, memory and CPU
// meters plus a one-line fill forecast; in a cluster the nodes sit side by side. Explanations live in (i) hints; missing mounts get one line.
import React from 'react';
import { fmtNum, fmtPct } from '@/lib/format';
import InfoHint from '@/components/ui/InfoHint';
import { useI18n } from '@/i18n';
import { Card, CardHeader } from '@/components/ui/Card';
import MetaList from '@/components/ui/MetaList';
import Notice from '@/components/ui/Notice';
import StatusBadge from '@/components/ui/StatusBadge';
import { fmtBytes, useApi, useLoc } from '../shared';
import { HOST_RESOURCES_URL, dataDisk, forecastTone, usageTone, type HostNode, type HostResources } from './hostResources';

/** Guide path for the growth steps (the AWS/Azure docs page when given, otherwise data lifecycle). */
function guideFor(url?: string): string {
  const base = 'https://qubesight.io/docs/';
  return url && url.startsWith(base) ? url.slice(base.length) : 'operations/data-lifecycle/';
}

const BAR_TONE = { success: 'bg-success', warning: 'bg-warning', danger: 'bg-danger' } as const;

function Meter({ label, pct, detail, hint, testId }: { label: string; pct?: number; detail: React.ReactNode; hint?: string; testId: string }) {
  const tone = usageTone(pct);
  const v = pct === undefined ? undefined : Math.max(0, Math.min(100, pct));
  return (
    <div className="min-w-0" data-testid={testId} data-tone={pct === undefined ? 'none' : tone}>
      <div className="flex items-baseline justify-between gap-2 text-xs">
        <span className="text-muted truncate min-w-0">
          {label}
          {hint && <InfoHint text={hint} className="ml-1" />}
        </span>
        <span className="shrink-0 tabular-nums font-medium text-foreground">{fmtPct(v, 0)}</span>
      </div>
      <div className="mt-1 h-1.5 rounded-full bg-surface-2 overflow-hidden" role="progressbar" aria-label={label} aria-valuemin={0} aria-valuemax={100} aria-valuenow={v === undefined ? undefined : Math.round(v)}>
        {v !== undefined && <div className={`h-full ${BAR_TONE[tone]}`} style={{ width: `${v}%` }} />}
      </div>
      <div className="mt-0.5 text-xs text-muted truncate tabular-nums">{detail}</div>
    </div>
  );
}

function NodeCard({ n, cluster }: { n: HostNode; cluster: boolean }) {
  const { t } = useI18n();
  const loc = useLoc();
  const name = n.node || t('assurance.sources.host.thisServer');
  if (n.role === 'witness') {
    const w = n.witness;
    return (
      <div className="rounded-md border border-border p-3 text-xs space-y-1" data-testid="host-node-card" data-node={n.node} data-role="witness">
        <div className="flex items-center justify-between gap-2">
          <span className="text-sm font-medium text-foreground truncate">{name}</span>
          <span className="text-muted">
            {t('assurance.sources.host.witness')}
            <InfoHint text={t('assurance.sources.host.witnessHint')} className="ml-1" />
          </span>
        </div>
        {w && (w.cpus || w.mem_mb || w.disk_free_gb) ? (
          <MetaList
            className="tabular-nums"
            testId="host-witness-facts"
            items={[
              { label: t('assurance.sources.host.witnessCpus'), value: w.cpus },
              { label: t('assurance.sources.host.memory'), value: `${fmtNum(Math.round(w.mem_mb / 102.4) / 10)} GB` },
              { label: t('assurance.sources.host.witnessDisk'), value: `${w.disk_free_gb} GB` },
            ]}
          />
        ) : (
          <div className="text-muted">{t('assurance.sources.host.witnessNoFacts')}</div>
        )}
      </div>
    );
  }
  const d = dataDisk(n);
  const mem = n.memory;
  const cpu = n.cpu;
  const container = (mem && mem.source === 'container') || (cpu && cpu.source === 'container');
  const fTone = forecastTone(n.forecast);
  return (
    <div className="rounded-md border border-border p-3 space-y-2" data-testid="host-node-card" data-node={n.node} data-role={n.role}>
      <div className="flex items-center justify-between gap-2">
        <span className="text-sm font-medium text-foreground truncate">{cluster ? name : t('assurance.sources.host.thisServer')}</span>
        {!n.measured ? (
          <StatusBadge tone="neutral" label={t('assurance.sources.host.notMeasured')} />
        ) : container ? (
          <span className="text-xs text-muted" data-testid="host-container-view">
            {t('assurance.sources.host.containerView')}
            <InfoHint text={t('assurance.sources.host.containerHint')} className="ml-1" />
          </span>
        ) : null}
      </div>
      <div className="grid grid-cols-3 gap-3">
        <Meter
          testId="host-meter-disk"
          label={t('assurance.sources.host.disk')}
          pct={d?.used_percent}
          hint={n.disk_source === 'clickhouse' ? t('assurance.sources.host.diskCHHint') : undefined}
          detail={d ? t('assurance.sources.host.free', { v: fmtBytes(d.free) }) : '—'}
        />
        <Meter
          testId="host-meter-mem"
          label={t('assurance.sources.host.memory')}
          pct={mem?.used_percent}
          detail={mem ? t('assurance.sources.host.ofTotal', { v: fmtBytes(mem.total) }) : '—'}
        />
        <Meter
          testId="host-meter-cpu"
          label={t('assurance.sources.host.cpu')}
          pct={cpu?.avg15_percent}
          hint={t('assurance.sources.host.cpuHint')}
          detail={cpu ? t('assurance.sources.host.cores', { n: Math.round(cpu.cores * 10) / 10 }) : '—'}
        />
      </div>
      <div data-testid="host-forecast" data-tone={fTone}>
        <Notice tone={fTone === 'warning' ? 'warn' : fTone === 'success' ? 'ok' : 'neutral'} size="xs">
          {n.forecast_text ? loc(n.forecast_text) : n.measured || d ? t('assurance.sources.host.noForecast') : n.reason || t('assurance.sources.host.noBeat')}
          {n.forecast_text && <InfoHint text={t('assurance.sources.host.forecastHint', { what: loc(n.guidance) })} guide={guideFor(n.docs_url)} className="ml-1" />}
        </Notice>
      </div>
      {n.mounts_missing && (
        <div data-testid="host-mounts-missing" data-keep-visible>
          <Notice tone="warn" size="xs">
            {t('assurance.sources.host.mountsMissing')}
            <InfoHint text={t(cluster ? 'assurance.sources.host.mountsMissingHintCluster' : 'assurance.sources.host.mountsMissingHint')} guide={cluster ? 'installation/cluster-nodes/' : 'operations/data-lifecycle/'} className="ml-1" />
          </Notice>
        </div>
      )}
    </div>
  );
}

/** Server resources card (System and cluster -> Status). */
export default function HostResourcesPanel() {
  const { t } = useI18n();
  const { data } = useApi<HostResources>(HOST_RESOURCES_URL, 60000);
  if (!data || !data.nodes?.length) return null;
  // The witness goes last in a narrow column (one line of facts). A node card with three meters needs room: at most two side by side at
  // 1280 px, three only on "wide" (1400 px+) screens, otherwise the meter labels get cut.
  const nodes = [...data.nodes.filter((n) => n.role !== 'witness'), ...data.nodes.filter((n) => n.role === 'witness')];
  const witnesses = nodes.length - nodes.filter((n) => n.role !== 'witness').length;
  const cols = nodes.length === 3 && witnesses === 1
    ? 'md:grid-cols-2 wide:grid-cols-[minmax(0,2fr)_minmax(0,2fr)_minmax(0,1fr)]'
    : nodes.length >= 3 ? 'md:grid-cols-2 wide:grid-cols-3' : nodes.length === 2 ? 'md:grid-cols-2' : '';
  return (
    <Card>
      <CardHeader title={t('assurance.sources.host.title')} info={t('assurance.sources.host.titleHint')} />
      <div className={`grid grid-cols-1 ${cols} gap-3 p-3`} data-testid="host-resources">
        {nodes.map((n) => (
          <NodeCard key={n.node || 'self'} n={n} cluster={data.cluster} />
        ))}
      </div>
    </Card>
  );
}
