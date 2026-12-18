// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useEffect, useMemo, useState } from 'react';
import { Database, History, KeyRound, Play, Plus, Settings } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useToast } from '@/components/ui/Toast';
import { SkeletonPanel } from '@/components/ui/Skeleton';
import { Btn, ErrorBox, Panel, apiCallRaw, fmtNum, fmtTime, useApi } from '../shared';
import { Kpi, KpiRow } from '@/components/ui/Kpi';
import DataTable from '@/components/ui/DataTable';
import RowActions from '@/components/ui/RowActions';
import StatusBadge from '@/components/ui/StatusBadge';
import { LevelBadge, errText } from './badges';
import { dbOrder, dbSourceKey, engineLabel, type ScanOverview, type ScanTarget } from './types';
import AddTargetDialog from './AddTargetDialog';
import ScanTargetDialog from './ScanTargetDialog';
import TargetState from './TargetState';
import { useCapabilities } from '@/lib/capabilities';
import EnterpriseLock from '@/components/edition/EnterpriseLock';

/** Order of the list: what needs the user first (account missing, failed), then running scans, then the rest. */
const ATTENTION: Record<string, number> = { needs_credentials: 0, failed: 1, scanning: 2 };
const byAttention = (a: ScanTarget, b: ScanTarget) => (ATTENTION[a.state] ?? 3) - (ATTENTION[b.state] ?? 3);

type Show = '' | 'needs' | 'failed' | 'ok';
const SHOW_STATE: Record<Exclude<Show, ''>, string> = { needs: 'needs_credentials', failed: 'failed', ok: 'ok' };

/** Data sources: database servers found in the logs or added by hand, their accounts and state. Scanning and masking share these connections. */
function Sources({ canEdit }: { canEdit: boolean }) {
  const { t } = useI18n();
  const toast = useToast();
  const [fast, setFast] = useState(false);
  const ov = useApi<ScanOverview>('/api/v1/assurance/sensitive/scan/overview', fast ? 4000 : 30000);
  const tg = useApi<{ targets: ScanTarget[] }>('/api/v1/assurance/sensitive/scan/targets', fast ? 3000 : 30000);
  const targets = useMemo(() => tg.data?.targets || [], [tg.data]);
  // Targets whose "Scan now" was pressed: the scan runs in the background, so the button stays "Scanning" until a new result shows up
  // (otherwise it could be pressed again right after the request returns, looking like a new scan over a finished one).
  const [pending, setPending] = useState<Record<string, { since: string | null; at: number }>>({});
  const markScanPending = (id: string) => {
    const x = targets.find((y) => y.id === id);
    setPending((p) => ({ ...p, [id]: { since: x?.last_scan_at ?? null, at: Date.now() } }));
  };
  useEffect(() => {
    setPending((p) => {
      const next = { ...p };
      let changed = false;
      for (const [id, v] of Object.entries(p)) {
        const x = targets.find((y) => y.id === id);
        const settled = !x || (x.state !== 'scanning' && (x.last_scan_at !== v.since || x.state === 'failed')) || Date.now() - v.at > 120000;
        if (settled) {
          delete next[id];
          changed = true;
        }
      }
      return changed ? next : p;
    });
    setFast(targets.some((x) => x.state === 'scanning'));
  }, [targets]);
  useEffect(() => {
    if (Object.keys(pending).length > 0) setFast(true);
  }, [pending]);
  const [sel, setSel] = useState<string | null>(null);
  const [selTab, setSelTab] = useState<'connection' | 'databases' | 'settings' | 'history'>('connection');
  const [showAdd, setShowAdd] = useState(false);
  const [busy, setBusy] = useState('');
  const [show, setShow] = useState<Show>('');
  const selected = targets.find((x) => x.id === sel) || null;
  const sum = ov.data?.summary;
  const reloadAll = () => {
    void ov.reload();
    void tg.reload();
  };

  const open = (id: string, tab: 'connection' | 'databases' | 'settings' | 'history' = 'connection') => {
    setSelTab(tab);
    setSel(id);
  };
  const scanNow = async (id: string) => {
    setBusy(id);
    const r = await apiCallRaw('POST', `/api/v1/assurance/sensitive/scan/targets/${id}/scan`);
    setBusy('');
    if (r.status === 409) {
      // A scan is already running on this target; a second one was not started.
      markScanPending(id);
      toast(t('assurance.sensitive.scan.scanAlreadyRunning'), 'warning');
      reloadAll();
    } else if (!r.ok) toast(errText(r), 'error');
    else {
      markScanPending(id);
      toast(t('assurance.sensitive.scan.scanStarted'), 'success');
      reloadAll();
    }
  };

  const rows = useMemo(() => [...targets].filter((x) => !show || x.state === SHOW_STATE[show]).sort(byAttention), [targets, show]);
  if ((ov.loading && !ov.data) || (tg.loading && !tg.data)) return <SkeletonPanel cards={2} rows={5} cols={6} testId="sensitive-sources-skeleton" />;
  if (ov.error && !ov.data) return <ErrorBox error={ov.error} onRetry={reloadAll} />;
  if (tg.error && !tg.data) return <ErrorBox error={tg.error} onRetry={reloadAll} />;
  const needs = sum?.targets.needs_credentials || 0;
  const toggle = (v: Show) => setShow((cur) => (cur === v ? '' : v));

  return (
    <div className="space-y-4 fit:flex-1 fit:min-h-0 fit:flex fit:flex-col fit:space-y-0 fit:gap-3" data-testid="sensitive-sources">
      <KpiRow className="shrink-0 grid-cols-2 md:grid-cols-4" testId="sources-kpis">
        <Kpi compact label={t('assurance.sensitive.scan.kpiServers')} value={fmtNum(targets.length)} onClick={() => setShow('')} active={show === ''} />
        <Kpi
          compact
          testId="scan-needs-banner"
          label={t('assurance.sensitive.scan.kpiNeedsCreds')}
          hint={t('assurance.sensitive.scan.needsBannerBody')}
          value={fmtNum(needs)}
          tone={needs > 0 ? 'warning' : 'default'}
          onClick={() => toggle('needs')}
          active={show === 'needs'}
        />
        <Kpi compact label={t('assurance.sensitive.scan.kpiFailed')} value={fmtNum(sum?.targets.failed || 0)} tone={(sum?.targets.failed || 0) > 0 ? 'danger' : 'default'} onClick={() => toggle('failed')} active={show === 'failed'} />
        <Kpi compact label={t('assurance.sensitive.scan.kpiScanned')} value={fmtNum(sum?.targets.ok || 0)} tone="success" onClick={() => toggle('ok')} active={show === 'ok'} />
      </KpiRow>

      <Panel
        rule
        title={t('assurance.sensitive.scan.targetsTitle')}
        info={`${t('assurance.sensitive.scan.targetsHint')} ${t('assurance.sensitive.scan.intro')} ${t('assurance.sensitive.scan.introMore')}`}
        guide="integrations/scan-targets/"
        actions={canEdit ? <Btn variant="primary" onClick={() => setShowAdd(true)}><Plus className="w-3.5 h-3.5" /> {t('assurance.sensitive.scan.addTarget')}</Btn> : undefined}
        className="fit:flex-1 fit:min-h-0 fit:flex fit:flex-col"
        bodyClassName="p-2 fit:flex-1 fit:min-h-0 fit:flex fit:flex-col"
      >
        <div className="fit:flex-1 fit:min-h-0 fit:overflow-auto custom-scrollbar" data-testid="sources-table">
          <DataTable
            dense
            rows={rows}
            emptyTitle={t('assurance.sensitive.scan.noTargets')}
            rowKey={(x) => x.id}
            onRowClick={(x) => open(x.id)}
            rowLabel={(x) => x.display_name || x.identifier || x.host}
            rowTestId="source-row"
            columns={[
              {
                key: 'host',
                header: t('assurance.sensitive.scan.colServer'),
                className: 'max-w-[260px]',
                render: (x) => {
                  const name = x.display_name || x.identifier || x.host;
                  const addr = x.needs_address ? '' : `${x.host}:${x.port}`;
                  return (
                    <div className="min-w-0 max-w-[240px]" data-testid="source-server-cell">
                      <div className="font-medium truncate" title={[name, x.events > 0 ? t('assurance.sensitive.scan.logEvents', { n: fmtNum(x.events) }) : ''].filter(Boolean).join(' - ')}>{name}</div>
                      <div className="mt-0.5 flex items-center gap-1.5 min-w-0">
                        {addr && <span className="font-mono text-xs text-muted truncate" title={addr}>{addr}</span>}
                        <StatusBadge tone={x.source === 'manual' ? 'warn' : 'neutral'} dot={false} label={x.source === 'manual' ? t('assurance.sensitive.scan.srcManual') : t('assurance.sensitive.scan.srcAuto')} />
                        {x.tls_unprotected && <StatusBadge tone="danger" label={t('assurance.sensitive.scan.tlsUnprotected')} title={t('assurance.sensitive.scan.tlsUnprotectedHint', { m: x.tls_mode })} />}
                      </div>
                    </div>
                  );
                },
              },
              { key: 'engine', header: t('assurance.sensitive.scan.colEngine'), className: 'whitespace-nowrap', render: (x) => engineLabel(x.engine) },
              {
                key: 'databases',
                header: t('assurance.sensitive.scan.colDatabases'),
                render: (x) => {
                  const names = [...x.databases].sort((a, b) => dbOrder(a.source) - dbOrder(b.source));
                  return (
                    <span className="whitespace-nowrap tabular-nums" title={names.map((d) => `${d.name} (${t(dbSourceKey(d.source))})`).join('\n')}>
                      {fmtNum(names.length)}
                    </span>
                  );
                },
              },
              {
                key: 'state',
                header: t('assurance.sensitive.scan.colState'),
                className: 'max-w-[220px]',
                render: (x) => (
                  // The common "waiting for a scan account" hint is the tooltip; only the exceptional "address missing" case gets a line.
                  <div className="min-w-0" data-testid="source-state-cell" title={x.state === 'needs_credentials' && x.supported && !x.needs_address ? t('assurance.sensitive.scan.needsHint') : undefined}>
                    <TargetState tg={x} />
                    {x.state === 'failed' && <div className="text-xs text-muted mt-0.5 truncate" title={x.last_error}>{x.last_error}</div>}
                    {x.state === 'needs_credentials' && x.supported && x.needs_address && <div className="text-xs text-muted mt-0.5 truncate" title={t('assurance.sensitive.scan.needsAddress')}>{t('assurance.sensitive.scan.needsAddress')}</div>}
                    {x.state === 'unsupported' && <div className="text-xs text-muted mt-0.5 truncate" title={t('assurance.sensitive.scan.unsupportedHint')}>{t('assurance.sensitive.scan.unsupportedHint')}</div>}
                  </div>
                ),
              },
              {
                key: 'last_scan_at',
                header: t('assurance.sensitive.scan.colLastScan'),
                render: (x) => (
                  <div className="whitespace-nowrap">
                    <div>{x.last_scan_at ? fmtTime(x.last_scan_at) : '—'}</div>
                    {x.next_scan_at && x.state !== 'needs_credentials' && x.enabled && <div className="text-xs text-muted" title={t('assurance.sensitive.scan.nextScan', { t: fmtTime(x.next_scan_at) })}>{t('assurance.sensitive.scan.nextScan', { t: fmtTime(x.next_scan_at) })}</div>}
                  </div>
                ),
              },
              {
                key: 'findings',
                header: t('assurance.sensitive.scan.colFindings'),
                render: (x) =>
                  x.last_scan_at ? (
                    <span className="inline-flex items-center gap-1.5 whitespace-nowrap" title={t('assurance.sensitive.scan.tablesColumns', { t: fmtNum(x.tables), c: fmtNum(x.columns) })}>
                      <span className="font-medium tabular-nums">{fmtNum(x.findings)}</span>
                      {x.top_level && <LevelBadge level={x.top_level} />}
                    </span>
                  ) : (
                    <span className="text-muted">—</span>
                  ),
              },
            ]}
            rowActions={(x) => {
              const scanning = x.state === 'scanning' || !!pending[x.id];
              const canScan = canEdit && (x.has_password || x.no_auth) && x.state !== 'ignored' && !scanning;
              return (
                <span className="inline-flex items-center justify-end gap-1">
                  {canEdit && x.supported && x.state === 'needs_credentials' && (
                    // Icon-only below 2xl so the row fits at 1280; the title stays the accessible name.
                    <Btn size="sm" onClick={() => open(x.id)} title={t('assurance.sensitive.scan.enterCredentials')}><KeyRound className="w-3 h-3" /> <span className="hidden 2xl:inline">{t('assurance.sensitive.scan.enterCredentials')}</span></Btn>
                  )}
                  {canScan && (
                    <Btn size="sm" onClick={() => scanNow(x.id)} loading={busy === x.id} title={t('assurance.sensitive.scan.scanNow')}><Play className="w-3 h-3" /> <span className="hidden 2xl:inline">{t('assurance.sensitive.scan.scanNow')}</span></Btn>
                  )}
                  {canEdit && scanning && <Btn size="sm" disabled loading>{t('assurance.sensitive.scan.scanning')}</Btn>}
                  <RowActions
                    testId={`source-actions-${x.id}`}
                    menuLabel={t('assurance.sensitive.scan.actionsFor', { n: x.display_name || x.identifier || x.host })}
                    items={[
                      { id: 'databases', label: t('assurance.sensitive.scan.details'), icon: Database, onSelect: () => open(x.id, 'databases') },
                      { id: 'settings', label: t('assurance.sensitive.scan.tabSettings'), icon: Settings, onSelect: () => open(x.id, 'settings') },
                      { id: 'history', label: t('assurance.sensitive.scan.tabHistory'), icon: History, onSelect: () => open(x.id, 'history') },
                    ]}
                  />
                </span>
              );
            }}
          />
        </div>
      </Panel>

      <ScanTargetDialog target={selected} initialTab={selTab} canEdit={canEdit} onClose={() => setSel(null)} onChanged={reloadAll} scanPending={!!(selected && pending[selected.id])} onScanStarted={markScanPending} />
      <AddTargetDialog open={showAdd} engines={ov.data?.engines || []} onClose={() => setShowAdd(false)} onCreated={(id) => { setShowAdd(false); reloadAll(); open(id); }} />
    </div>
  );
}

export default function DataSourcesTab({ canEdit }: { canEdit: boolean }) {
  const { t } = useI18n();
  const caps = useCapabilities();
  // The connections serve active scanning (Enterprise) and masking (Enterprise).
  const allowed = caps.hasCapability('active_sensitive_scan') || caps.hasCapability('data_masking');
  return allowed ? <Sources canEdit={canEdit} /> : <EnterpriseLock feature={t('assurance.sensitive.tabSources')} />;
}
