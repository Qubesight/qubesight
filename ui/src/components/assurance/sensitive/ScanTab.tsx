// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useState } from 'react';
import { ArrowRight, HelpCircle, Radar, Settings as SettingsIcon } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useToast } from '@/components/ui/Toast';
import { SkeletonPanel, SkeletonRows } from '@/components/ui/Skeleton';
import { Btn, ErrorBox, apiCallRaw, fmtAgo, fmtNum, fmtTime, useApi } from '../shared';
import DataTable from '@/components/ui/DataTable';
import RowActions from '@/components/ui/RowActions';
import { errText } from './badges';
import { Kpi, KpiRow } from '@/components/ui/Kpi';
import { Notice } from '../identity/Compact';
import InfoHint from '@/components/ui/InfoHint';
import { FIT_COL, FitPanel } from '../fit';
import TargetState from './TargetState';
import { LEVELS, engineLabel, type ScanOverview, type ScanTarget } from './types';
import ScanHelp from './ScanHelp';
import ScanSettingsDialog from './ScanSettingsDialog';

/** Discovery > Active scan: summary, scan settings and rediscovery from logs. Connections are managed in Data sources; found columns are in the findings tab. */
export default function ScanTab({ canEdit, onGoFindings, onGoSources }: { canEdit: boolean; onGoFindings: () => void; onGoSources: () => void }) {
  const { t } = useI18n();
  const toast = useToast();
  const ov = useApi<ScanOverview>('/api/v1/assurance/sensitive/scan/overview', 30000);
  const tg = useApi<{ targets: ScanTarget[] }>('/api/v1/assurance/sensitive/scan/targets', 30000);
  const [showSettings, setShowSettings] = useState(false);
  const [showHelp, setShowHelp] = useState(false);
  const [busy, setBusy] = useState('');
  const sum = ov.data?.summary;
  const reloadAll = () => {
    void ov.reload();
  };

  const discover = async () => {
    setBusy('discover');
    const r = await apiCallRaw('POST', '/api/v1/assurance/sensitive/scan/discover');
    setBusy('');
    if (!r.ok) toast(errText(r), 'error');
    else {
      toast(t('assurance.sensitive.scan.discovered', { n: r.json?.endpoints ?? 0, a: r.json?.added ?? 0 }), 'success');
      reloadAll();
    }
  };
  if (ov.loading && !ov.data) return <SkeletonPanel cards={4} rows={5} cols={6} testId="sensitive-scan-skeleton" />;
  if (ov.error && !ov.data) return <ErrorBox error={ov.error} onRetry={reloadAll} />;
  const needs = sum?.targets.needs_credentials || 0;

  const order: Record<string, number> = { failed: 0, scanning: 1, ok: 2 };
  const targets = [...(tg.data?.targets || [])].sort((a, b) => (order[a.state] ?? 3) - (order[b.state] ?? 3));

  const byLevel = sum ? LEVELS.filter((l) => (sum.by_level[l] || 0) > 0).map((l) => `${t(`assurance.severity.${l}`)}: ${fmtNum(sum.by_level[l])}`).join(', ') : '';

  return (
    <div className={FIT_COL}>
      {sum && (
        <KpiRow className="shrink-0 grid-cols-2 md:grid-cols-4 xl:grid-cols-7" testId="scan-kpis">
          <Kpi compact label={t('assurance.sensitive.scan.statTargets')} hint={t('assurance.sensitive.scan.statTargetsHint')} value={fmtNum(sum.targets.total)} onClick={onGoSources} />
          <Kpi compact label={t('assurance.sensitive.scan.statNeeds')} hint={`${t('assurance.sensitive.scan.statNeedsHint')}. ${t('assurance.sensitive.scan.needsBannerBody')}`} value={fmtNum(needs)} tone={needs > 0 ? 'warning' : 'default'} onClick={onGoSources} />
          <Kpi compact label={t('assurance.sensitive.scan.statFailed')} value={fmtNum(sum.targets.failed)} tone={sum.targets.failed > 0 ? 'danger' : 'default'} onClick={onGoSources} />
          <Kpi compact label={t('assurance.sensitive.scan.statOk')} value={fmtNum(sum.targets.ok)} tone={sum.targets.ok > 0 ? 'success' : 'default'} sub={sum.last_scan_at ? t('assurance.sensitive.scan.lastScanAgo', { t: fmtAgo(sum.last_scan_at) }) : undefined} />
          <Kpi compact label={t('assurance.sensitive.scan.statDbs')} value={fmtNum(sum.databases)} sub={t('assurance.sensitive.scan.statTablesSub', { n: fmtNum(sum.tables), c: fmtNum(sum.columns) })} />
          <Kpi compact label={t('assurance.sensitive.scan.statSampled')} hint={t('assurance.sensitive.scan.statSampledHint')} value={fmtNum(sum.sampled_tables)} />
          <Kpi compact label={t('assurance.sensitive.scan.statFindings')} hint={byLevel || undefined} value={fmtNum(sum.findings)} tone={sum.findings > 0 ? 'warning' : 'default'} onClick={onGoFindings} testId="scan-kpi-findings" />
        </KpiRow>
      )}

      {canEdit && sum?.default_key && sum.credentials_stored > 0 && (
        <div className="shrink-0">
          <Notice testId="scan-default-key">
            <span className="font-medium">{t('assurance.sensitive.scan.defaultKeyTitle')}</span>
            <InfoHint text={t('assurance.sensitive.scan.defaultKeyBody')} className="ml-1" />
          </Notice>
        </div>
      )}

      <FitPanel
        title={t('assurance.sensitive.scan.scanSection')}
        info={`${t('assurance.sensitive.scan.openSourcesHint')} ${t('assurance.sensitive.scan.intro')} ${t('assurance.sensitive.scan.introMore')} ${canEdit ? t('assurance.sensitive.scan.discoverHint') : ''}`.trim()}
        guide="integrations/scan-targets/"
        testId="scan-targets-list"
        actions={
          <div className="flex items-center gap-2">
            <Btn onClick={onGoSources} testId="scan-go-sources">{t('assurance.sensitive.scan.openSources')} <ArrowRight className="w-3.5 h-3.5" /></Btn>
            <Btn variant="primary" onClick={onGoFindings} testId="scan-go-findings">{t('assurance.sensitive.viewFindings')} <ArrowRight className="w-3.5 h-3.5" /></Btn>
            <RowActions
              testId="scan-more"
              items={[
                { id: 'discover', label: t('assurance.sensitive.scan.discover'), icon: Radar, onSelect: discover, hidden: !canEdit, disabled: busy === 'discover', testId: 'scan-discover' },
                { id: 'settings', label: t('assurance.sensitive.scan.settings'), icon: SettingsIcon, onSelect: () => setShowSettings(true), hidden: !canEdit, testId: 'scan-settings' },
                { id: 'help', label: t('assurance.sensitive.scan.helpButton'), icon: HelpCircle, onSelect: () => setShowHelp(true), testId: 'scan-help' },
              ]}
            />
          </div>
        }
      >
        {tg.loading && !tg.data ? (
          <SkeletonRows rows={6} cols={5} />
        ) : (
          <DataTable
            dense
            rows={targets}
            emptyTitle={t('assurance.sensitive.scan.noTargets')}
            rowKey={(x) => x.id}
            // The list is the scan state at a glance; rows open the Data sources tab where each connection is managed.
            onRowClick={onGoSources}
            rowLabel={(x) => x.display_name || x.identifier || x.host}
            columns={[
              { key: 'host', header: t('assurance.sensitive.scan.colServer'), render: (x) => <span className="font-medium">{x.display_name || x.identifier || x.host}</span> },
              { key: 'engine', header: t('assurance.sensitive.scan.colEngine'), render: (x) => engineLabel(x.engine) },
              { key: 'state', header: t('assurance.sensitive.scan.colState'), render: (x) => <TargetState tg={x} /> },
              { key: 'last', header: t('assurance.sensitive.scan.colLastScan'), className: 'whitespace-nowrap', render: (x) => (x.last_scan_at ? fmtTime(x.last_scan_at) : '—') },
              { key: 'findings', header: t('assurance.sensitive.scan.colFindings'), className: 'text-right tabular-nums', headerClassName: 'text-right', render: (x) => (x.last_scan_at ? fmtNum(x.findings) : '—') },
            ]}
          />
        )}
      </FitPanel>

      <ScanSettingsDialog open={showSettings} settings={sum?.settings || null} onClose={() => setShowSettings(false)} onSaved={reloadAll} />
      <ScanHelp open={showHelp} onClose={() => setShowHelp(false)} />
    </div>
  );
}
