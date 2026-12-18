// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import { useSearchParams } from 'next/navigation';
import { Workflow } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useAuth } from '@/lib/auth';
import { WithSuspense, type TabAliases } from '@/components/shell/PageShell';
import { HubShell, useHub } from '@/components/shell/HubShell';
import { useSubTab } from '@/components/shell/SubTabs';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import { lazyTab } from '@/components/shell/lazyTab';
import { useConfigAccess } from '@/components/shell/useConfigAccess';
import { usePipelineHelp, type PipelineHelpId } from '@/components/pipeline/PipelineHelp';
import Notice from '@/components/ui/Notice';

const PipelineFlowView = lazyTab(() => import('@/components/pipeline/PipelineFlowView'));
const ParseRulesView = lazyTab(() => import('@/components/pipeline/ParseRulesView'));
const IngestPoliciesView = lazyTab(() => import('@/components/pipeline/IngestPoliciesView'));
const TraceView = lazyTab(() => import('@/components/pipeline/TraceView'));
const SystemRulesView = lazyTab<{ scope: 'alert' }>(() => import('@/components/pipeline/SystemRulesView'));
const VectorConfigEditor = lazyTab(() => import('@/components/VectorConfigEditor'));
const ThreatRulesView = lazyTab<{ canEdit: boolean }>(() => import('@/components/threats/RulesView'));
const FalsePositivesView = lazyTab<{ canEdit: boolean }>(() => import('@/components/threats/FalsePositivesView'));
// Noise management: one screen for Guardium (ignore) and QubeSight (summarise).
const NoiseView = lazyTab(() => import('@/components/guardium/NoiseView'));

// Tab ids that moved elsewhere keep working: the log stream is Parsing's Unrecognized logs, operations live under System,
// the intake allow-list is Stream sources -> Access.
const PIPELINE_ALIASES: TabAliases = {
  stream: 'rules?sub=unparsed',
  ops: '/system?tab=status',
  allowlist: '/stream-sources?tab=access',
};

const THREAT_SUBS = ['rules', 'alert', 'fp'];

/** Threats and marking: threat analysis rules (scan stored events), critical marking (DB_ALERT; writes the event as CRITICAL at intake), false positives. */
function ThreatHub() {
  const { t } = useI18n();
  const { user } = useAuth();
  const [sub, setSub] = useSubTab(THREAT_SUBS);
  return (
    <div className="flex-1 min-h-0 flex flex-col px-6 pt-3 pb-4 gap-3 w-full min-w-0">
      <SegmentedFilter
        testId="threat-subtabs"
        className="self-start"
        label={t('pipeFlow.subView')}
        value={sub}
        onChange={setSub}
        options={[
          { id: 'rules', testId: 'subtab-rules', label: t('pipeFlow.threatTabs.rules') },
          { id: 'alert', testId: 'subtab-alert', label: t('pipeFlow.threatTabs.alert') },
          { id: 'fp', testId: 'subtab-fp', label: t('pipeFlow.threatTabs.fp') },
        ]}
      />
      <div className="flex-1 min-h-0 overflow-auto flex flex-col">
        {sub === 'rules' && <ThreatRulesView canEdit={user?.role === 'admin'} />}
        {sub === 'alert' && <SystemRulesView scope="alert" />}
        {/* Signals marked as false positives on Dashboards -> Security; administrators and analysts can undo. */}
        {sub === 'fp' && <FalsePositivesView canEdit={user?.role === 'admin' || user?.role === 'analyst'} />}
      </div>
    </div>
  );
}

const TRACE_SUBS = ['recent', 'advanced'];

/** Diagnostics: the path of recent lines; for administrators also the raw Vector configuration. */
function TraceHub() {
  const { t } = useI18n();
  const { canConfigure } = useConfigAccess();
  const [sub, setSub] = useSubTab(canConfigure ? TRACE_SUBS : ['recent']);
  return (
    <div className="flex-1 min-h-0 flex flex-col">
      {canConfigure && (
        <div className="px-6 pt-3">
          <SegmentedFilter
            testId="trace-subtabs"
            label={t('pipeFlow.subView')}
            value={sub}
            onChange={setSub}
            options={[
              { id: 'recent', testId: 'subtab-recent', label: t('pipeFlow.traceTabs.recent') },
              { id: 'advanced', testId: 'subtab-advanced', label: t('pipeFlow.traceTabs.advanced') },
            ]}
          />
        </div>
      )}
      {sub === 'advanced' && canConfigure ? (
        <div className="flex-1 min-h-0 overflow-auto px-6 py-3">
          <div className="space-y-3" data-testid="system-rules-advanced">
            <Notice tone="warn">{t('i18nExtra.vector.advancedHint')}</Notice>
            <VectorConfigEditor />
          </div>
        </div>
      ) : (
        <div className="flex-1 min-h-0 overflow-auto">
          <TraceView />
        </div>
      )}
    </div>
  );
}

// Tabs follow the path of a line: Flow -> Parsing -> Storage rules -> Noise management -> Threats and marking -> Diagnostics.
const GUIDE: Record<string, string> = {
  flow: 'using/platform/pipeline/',
  rules: 'using/platform/pipeline/',
  ingest: 'using/platform/pipeline/',
  noise: 'integrations/guardium/ignore/',
  'threat-rules': 'using/assurance/alerts/',
  trace: 'troubleshooting/ingest/',
};

/** The active tab's explanation goes into the title (i); the short subtitle shows as a line on the first tab only (HubShell subtitleOnce). */
function useHeaderHelp(active: string, sub: string): { subtitle: React.ReactNode; info: React.ReactNode } {
  const { t } = useI18n();
  const id: PipelineHelpId =
    active === 'rules' ? (sub === 'unparsed' ? 'unparsed' : 'rules') : active === 'ingest' ? 'ingest' : active === 'threat-rules' ? 'threat' : active === 'trace' ? 'trace' : 'flow';
  const help = usePipelineHelp(id);
  if (active === 'noise') return { subtitle: t('noise.sub'), info: t('noise.subtitle') };
  return help;
}

function Inner() {
  const { t } = useI18n();
  const hub = useHub('pipeline', PIPELINE_ALIASES);
  const sp = useSearchParams();
  const help = useHeaderHelp(hub.active, sp.get('sub') || '');
  return (
    <HubShell icon={Workflow} title={t('hubs.pipeline.title')} subtitle={help.subtitle} info={help.info} guide={GUIDE[hub.active] || GUIDE.flow} hub={hub}>
      {hub.active === 'flow' && <PipelineFlowView />}
      {hub.active === 'rules' && <ParseRulesView />}
      {hub.active === 'ingest' && <IngestPoliciesView />}
      {hub.active === 'noise' && <NoiseView />}
      {hub.active === 'threat-rules' && <ThreatHub />}
      {hub.active === 'trace' && <TraceHub />}
    </HubShell>
  );
}

export default function PipelinePage() {
  return (
    <WithSuspense>
      <Inner />
    </WithSuspense>
  );
}
