// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Audit & Integrity -> Immutable archive: state of the locked copy (badge, this installation's windows, how it works), four key figures,
// problem notes, violations (locked copy vs ClickHouse row differences), late rows and tampering with the store. Detailed figures, the
// per-node runners and the block list are under "Advanced" and load only when it is opened.
// Admins and auditors read; "Verify now" and every decision are admin-only.

import ArchiveMoveCard from './ArchiveMoveCard';
import React, { useState } from 'react';
import Link from 'next/link';
import { ChevronRight, LockOpen, Settings2, ShieldCheck } from 'lucide-react';
import { useI18n } from '@/i18n';
import { SkeletonPanel, SkeletonTable } from '@/components/ui/Skeleton';
import { useToast } from '@/components/ui/Toast';
import { fmtDuration } from '@/lib/format';
import { Card, CardHeader } from '@/components/ui/Card';
import DataTable from '@/components/ui/DataTable';
import EmptyState from '@/components/ui/EmptyState';
import InfoHint from '@/components/ui/InfoHint';
import { Kpi, KpiRow } from '@/components/ui/Kpi';
import MetaList from '@/components/ui/MetaList';
import Notice, { worstTone, type NoticeTone } from '@/components/ui/Notice';
import RowActions, { type RowAction } from '@/components/ui/RowActions';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import StatusBadge, { type BadgeTone } from '@/components/ui/StatusBadge';
import Toolbar from '@/components/ui/Toolbar';
import StoreEventsPanel from './StoreEventsPanel';
import ArchiveSummaryPanel from './ArchiveSummaryPanel';
import MissingDaysPanel from './MissingDaysPanel';
import LateRowsPanel, { LateAcceptDialog, LateCompleteDialog, pluralKey } from './LateRowsPanel';
import { StorageSummaryLink } from '@/components/settings/StorageSummary';
import { Btn, ErrorBox, Hash, Modal, RefreshButton, TextInput, apiCall, fmtBytes, fmtNum, fmtTime, qs, useApi } from '../shared';
import {
  COLD_BASE,
  blockTone,
  changeTone,
  dayLabel,
  isZeroTime,
  monthLabel,
  type ColdBlock,
  type ColdDiffSample,
  type ColdRunnerNode,
  type ColdTierStatus,
  type ColdVerifyRun,
  type ColdViolation,
} from './types';

const PAGE = 100;
const BLOCK_FILTERS = ['all', 'violation', 'pending', 'ok', 'cold_only'] as const;

/** A zero or empty time shows as an em dash. */
const REACH_REASONS = ['timeout', 'refused', 'dns', 'tls', 'http'];
const when = (v?: string | null) => (isZeroTime(v) ? '—' : fmtTime(v));

/** datetime-local value -> RFC 3339 (UTC). */
const toRfc3339 = (v: string) => {
  if (!v) return undefined;
  const d = new Date(v);
  return Number.isNaN(d.getTime()) ? undefined : d.toISOString();
};

const kindKey = (k: string) => `assurance.coldtier.kind.${k === 'fin' ? 'fin' : k === 'day' ? 'day' : 'blk'}`;
const violationWhen = (v: ColdViolation) => (v.kind === 'day' ? dayLabel(v.block_start.slice(0, 10).replace(/-/g, '')) : fmtTime(v.block_start));

/** canVerify: "Verify now" and the decision endpoints. isAdmin: STRICT admin (quarantine download and withdrawing a decision; auditors never see them). */
export default function ArchiveTab({ canVerify, isAdmin = false }: { canVerify: boolean; isAdmin?: boolean }) {
  const { t } = useI18n();
  const toast = useToast();
  const status = useApi<ColdTierStatus>(`${COLD_BASE}/status`, 60000);
  const enabled = !!status.data && status.data.enabled && status.data.mode !== 'off';
  const violations = useApi<{ violations: ColdViolation[] | null }>(enabled ? `${COLD_BASE}/violations${qs({ limit: 50 })}` : null);
  const [busy, setBusy] = useState(false);
  const [blocksKey, setBlocksKey] = useState(0);

  const reloadAll = () => {
    void status.reload();
    void violations.reload();
    setBlocksKey((k) => k + 1);
  };

  const verify = async () => {
    setBusy(true);
    const r = await apiCall<ColdVerifyRun>('POST', `${COLD_BASE}/verify`, {}, 600000);
    setBusy(false);
    if (!r.ok || !r.data) {
      toast(t('assurance.coldtier.verifyDone.error', { e: r.error || '—' }), 'error');
    } else if (r.data.error) {
      toast(t('assurance.coldtier.verifyDone.error', { e: r.data.error }), 'error');
    } else if (r.data.violations > 0) {
      toast(t('assurance.coldtier.verifyDone.violation', { v: fmtNum(r.data.violations) }), 'error');
    } else {
      toast(t('assurance.coldtier.verifyDone.ok', { n: fmtNum(r.data.blocks + (r.data.days ?? 0)) }), 'success');
    }
    reloadAll();
  };

  if (status.loading && !status.data) return <SkeletonPanel cards={4} rows={5} cols={4} testId="coldtier-loading" />;
  if (status.error && !status.data) return <ErrorBox error={status.error} onRetry={status.reload} />;
  const st = status.data;
  if (!st) return null;

  return (
    <div className="space-y-4" data-testid="coldtier-tab">
      {!enabled ? (
        <>
          <div className="flex justify-end">
            <StorageSummaryLink />
          </div>
          <OffState canEdit={canVerify} />
        </>
      ) : (
        <>
          <Header
            st={st}
            actions={
              <>
                <RefreshButton onClick={reloadAll} loading={status.loading} />
                {canVerify && (
                  <Btn variant="primary" onClick={verify} loading={busy} testId="coldtier-verify">
                    <ShieldCheck className="h-3.5 w-3.5" aria-hidden="true" /> {t('assurance.coldtier.verifyNow')}
                  </Btn>
                )}
              </>
            }
          />
          <StatusCard st={st} />
          <ArchiveSummaryPanel reloadKey={blocksKey} />
          <MissingDaysPanel canRestore={isAdmin} onChanged={reloadAll} />
          <div id="archive-move-card">
            <ArchiveMoveCard isAdmin={isAdmin} mode={st.mode} />
          </div>
          <ViolationsPanel data={violations.data?.violations ?? null} loading={violations.loading} error={violations.error} onRetry={violations.reload} canComplete={canVerify} onChanged={reloadAll} />
          <LateRowsPanel st={st} isAdmin={isAdmin} onChanged={reloadAll} />
          <StoreEventsPanel canAck={canVerify} onChanged={() => void status.reload()} />
          <Advanced>
            <DetailsPanel st={st} />
            {st.runners && st.runners.length > 0 && <RunnersPanel runners={st.runners} />}
            <BlocksPanel key={blocksKey} />
          </Advanced>
        </>
      )}
    </div>
  );
}

type ArchiveState = 'ok' | 'violation' | 'attention' | 'pending';
const STATE_TONE: Record<ArchiveState, BadgeTone> = { ok: 'ok', violation: 'danger', attention: 'warn', pending: 'neutral' };

function archiveState(st: ColdTierStatus): ArchiveState {
  const v = st.verify;
  let tone: ArchiveState = 'ok';
  if (v.violations > 0) tone = 'violation';
  else if (!st.store.reachable || !!st.last_error || !!st.store.error || !!st.version_gate) tone = 'attention';
  else if (isZeroTime(v.last_run_at)) tone = 'pending';
  return tone;
}

/**
 * Header row: archive state badge (full sentence behind its (i)), this installation's hot window and lock period, how the archive works
 * (the only place it is explained; the Retention settings card links here), the storage summary link and the actions.
 */
function Header({ st, actions }: { st: ColdTierStatus; actions: React.ReactNode }) {
  const { t } = useI18n();
  const h = st.hot;
  const years = st.cold_years || 0;
  const disk = h.hot_mode === 'disk' && (h.hot_disk_percent || 0) > 0;
  const state = archiveState(st);
  const sentence = state === 'violation' ? t('assurance.coldtier.banner.violation', { n: fmtNum(st.verify.violations) }) : t(`assurance.coldtier.banner.${state}`);
  return (
    <div className="flex flex-wrap items-center gap-x-6 gap-y-3" data-testid="coldtier-explanation">
      <span className="inline-flex items-center gap-1.5" data-testid="coldtier-banner" data-state={state}>
        <StatusBadge size="md" tone={STATE_TONE[state]} label={t(`assurance.coldtier.state.${state}`)} />
        <InfoHint text={sentence} />
      </span>
      <MetaList
        testId="coldtier-this-install"
        items={[
          { label: t('assurance.coldtier.hotWindow'), value: disk ? t('assurance.coldtier.hotDisk', { pct: h.hot_disk_percent || 0 }) : h.hot_days > 0 ? t('assurance.coldtier.days', { n: fmtNum(h.hot_days) }) : '' },
          { label: t('assurance.coldtier.lockPeriod'), value: years > 0 ? t('assurance.coldtier.years', { n: fmtNum(years) }) : '' },
        ]}
      />
      <span data-testid="coldtier-how" className="inline-flex items-center gap-1 text-xs text-muted">
        {t('assurance.common.howItWorks')}
        <InfoHint
          text={
            <>
              <p>{t('assurance.coldtier.how.intro')}</p>
              <ol className="mt-1 list-decimal space-y-1 pl-4">
                <li>{disk ? t('assurance.coldtier.how.hotDisk', { pct: h.hot_disk_percent || 0 }) : t('assurance.coldtier.how.hot', { days: h.hot_days || '—' })}</li>
                <li>{t('assurance.coldtier.how.block')}</li>
                <li>{t('assurance.coldtier.how.daily', { years: years || '—' })}</li>
                <li>{t('assurance.coldtier.how.purge')}</li>
              </ol>
              <p className="mt-1">{t('assurance.coldtier.how.verify')}</p>
              <p className="mt-1">{t('assurance.coldtier.how.who')}</p>
              <p className="mt-1">{t('assurance.coldtier.how.live')}</p>
            </>
          }
          guide="concepts/storage-tiers/"
          label={t('assurance.common.howItWorks')}
        />
      </span>
      <div className="ml-auto flex flex-wrap items-center gap-2">
        <StorageSummaryLink />
        {actions}
      </div>
    </div>
  );
}

function OffState({ canEdit }: { canEdit: boolean }) {
  const { t } = useI18n();
  return (
    <Card testId="coldtier-off">
      <EmptyState
        icon={LockOpen}
        title={t('assurance.coldtier.off.title')}
        description={t('assurance.coldtier.off.body')}
        action={
          canEdit ? (
            <Link href="/data?tab=retention&sub=cold" className="inline-flex items-center gap-1.5 text-xs font-medium text-primary hover:underline">
              <Settings2 className="h-3.5 w-3.5" aria-hidden="true" /> {t('assurance.coldtier.off.link')}
            </Link>
          ) : (
            <span className="text-xs text-muted">{t('assurance.coldtier.off.adminOnly')}</span>
          )
        }
      />
    </Card>
  );
}

/** Four key figures (exported through, last verification, open violations, store) and, only when present, the problem notes under them. */
function StatusCard({ st }: { st: ColdTierStatus }) {
  const { t, locale } = useI18n();
  const s = st.store;
  const v = st.verify;
  const lagWarn = st.lag_seconds > 3600 || st.backlog_blocks > 6;
  const never = isZeroTime(v.last_run_at);
  const notes: { tone: NoticeTone; text: React.ReactNode; testId?: string }[] = [];
  if (st.last_error) notes.push({ tone: 'danger', text: <><b className="font-medium">{t('assurance.coldtier.export.lastError')}</b> ({when(st.last_error_at)}): {st.last_error}</> });
  for (const r of st.reach ?? []) {
    if (r.reachable || !r.confirmed) continue;
    notes.push({
      tone: 'danger',
      testId: 'coldtier-node-unreachable',
      text: t('assurance.coldtier.reach.down', { node: r.node || t('assurance.coldtier.export.runnerThisServer'), endpoint: r.endpoint, reason: t(`assurance.coldtier.reach.reason.${REACH_REASONS.includes(r.reason ?? '') ? r.reason : 'other'}`), since: when(r.since) }),
    });
  }
  for (const r of st.reach ?? []) {
    if (r.reachable && r.cert_expiring) notes.push({ tone: 'warn', testId: 'coldtier-cert-expiring', text: t('assurance.coldtier.reach.certExpiring', { endpoint: r.endpoint, n: fmtNum(r.cert_days_left ?? 0), at: when(r.cert_not_after) }) });
  }
  if (s.error && !(st.reach ?? []).some((r) => !r.reachable && r.confirmed)) notes.push({ tone: 'danger', text: s.error });
  if ((s.tampered ?? 0) > 0) notes.push({ tone: 'danger', text: t('assurance.coldtier.store.tampered', { n: fmtNum(s.tampered ?? 0) }), testId: 'coldtier-tampered' });
  if (st.hot.blocked) notes.push({ tone: 'warn', text: <><b className="font-medium">{t('assurance.coldtier.hot.blocked')}:</b> {(locale === 'en' && st.hot.blocked_en) || st.hot.blocked}</> });
  const showNotes = !!st.version_gate || notes.length > 0;
  return (
    <div className="space-y-2" data-testid="coldtier-status">
      <KpiRow className="grid-cols-2 xl:grid-cols-4">
        <Kpi
          compact
          label={t('assurance.coldtier.export.through')}
          value={<span className="text-lg">{when(st.exported_through)}</span>}
          tone={st.last_error ? 'danger' : lagWarn ? 'warning' : 'default'}
          sub={t('assurance.coldtier.status.lag', { d: fmtDuration(st.lag_seconds, locale), n: fmtNum(st.backlog_blocks) })}
        />
        <Kpi
          compact
          label={t('assurance.coldtier.verify.lastRun')}
          value={<span className="text-lg">{never ? t('assurance.coldtier.verify.never') : fmtTime(v.last_run_at)}</span>}
          sub={never ? undefined : t('assurance.coldtier.status.verifiedThrough', { at: when(v.verified_through) })}
        />
        <Kpi
          compact
          label={t('assurance.coldtier.verify.violations')}
          value={fmtNum(v.violations)}
          tone={v.violations > 0 ? 'danger' : 'default'}
          sub={v.pending > 0 ? t('assurance.coldtier.status.pending', { n: fmtNum(v.pending) }) : undefined}
          onClick={() => document.getElementById('coldtier-violations-card')?.scrollIntoView({ behavior: 'smooth', block: 'start' })}
          testId="coldtier-kpi-violations"
        />
        <Kpi
          compact
          label={t('assurance.coldtier.store.title')}
          value={<StatusBadge size="md" tone={s.reachable ? 'ok' : 'danger'} label={s.reachable ? t('assurance.coldtier.store.reachableYes') : t('assurance.coldtier.store.reachableNo')} />}
          sub={t(`assurance.coldtier.mode.${st.mode === 'external' ? 'external' : 'local'}`)}
        />
      </KpiRow>
      {showNotes && (
        <Notice variant="strip" tone={worstTone([st.version_gate && 'danger', ...notes.map((n) => n.tone)])}>
          {st.version_gate && (
            <div role="alert" data-testid="coldtier-version-gate">
              <Notice tone="danger" size="xs">
                <b className="font-medium">{t('assurance.coldtier.gate.title')}:</b> {(locale === 'en' && st.version_gate.reason_en) || st.version_gate.reason}{' '}
                {t('assurance.coldtier.gate.versions', { running: st.version_gate.running || '?', required: st.version_gate.required })}
                {(st.version_gate.waiting_on?.length ?? 0) > 0 && (
                  <>
                    {' '}
                    <span data-testid="coldtier-version-gate-waiting">{t('assurance.coldtier.gate.waiting', { nodes: (st.version_gate.waiting_on ?? []).join(', ') })}</span>
                  </>
                )}
              </Notice>
            </div>
          )}
          {notes.map((n, i) => (
            <Notice key={i} tone={n.tone} size="xs" testId={n.testId}>
              <span className="break-words">{n.text}</span>
            </Notice>
          ))}
        </Notice>
      )}
    </div>
  );
}

/** "Advanced": starts closed; its content (the block list included) is rendered and loaded only when opened. */
function Advanced({ children }: { children: React.ReactNode }) {
  const { t } = useI18n();
  const [open, setOpen] = useState(false);
  return (
    <details className="group rounded-lg border border-border p-3" data-testid="coldtier-advanced" onToggle={(e) => setOpen((e.currentTarget as HTMLDetailsElement).open)}>
      <summary className="inline-flex cursor-pointer select-none list-none items-center gap-1 text-sm font-medium text-muted hover:text-foreground [&::-webkit-details-marker]:hidden">
        <ChevronRight className="h-3.5 w-3.5 transition-transform group-open:rotate-90" aria-hidden="true" />
        {t('assurance.common.advanced')}
      </summary>
      {open && <div className="mt-3 space-y-4">{children}</div>}
    </details>
  );
}

/** Detailed figures of the store, the export, the hot window, the daily files and live rows, one label per value. */
function DetailsPanel({ st }: { st: ColdTierStatus }) {
  const { t } = useI18n();
  const s = st.store;
  const h = st.hot;
  const d = st.daily;
  const group = (title: string, items: { label: string; value: React.ReactNode; testId?: string }[]) => (
    <div className="space-y-1.5">
      <h4 className="text-xs font-medium text-foreground">{title}</h4>
      <MetaList layout="grid" items={items} />
    </div>
  );
  const count = (n: number, tone: BadgeTone) => (n > 0 ? <StatusBadge tone={tone} label={fmtNum(n)} /> : fmtNum(n));
  return (
    <Card>
      <CardHeader title={t('assurance.coldtier.details.title')} />
      <div className="grid gap-5 p-4 md:grid-cols-2" data-testid="coldtier-details">
        <div className="space-y-4">
          {group(t('assurance.coldtier.store.title'), [
            { label: t('assurance.coldtier.store.endpoint'), value: <span className="font-mono">{s.endpoint}</span> },
            { label: t('assurance.coldtier.store.bucket'), value: <span className="font-mono">{s.bucket}</span> },
            { label: t('assurance.coldtier.store.lockMode'), value: s.lock_mode },
            { label: t('assurance.coldtier.store.blockLock'), value: s.lock_mode ? t('assurance.coldtier.days', { n: fmtNum(s.lock_days ?? s.lock_years * 365) }) : '' },
            { label: t('assurance.coldtier.store.objects'), value: fmtNum(s.objects) },
            { label: t('assurance.coldtier.store.size'), value: fmtBytes(s.bytes) },
            { label: t('assurance.coldtier.store.checkedAt'), value: when(s.checked_at) },
            ...((st.reach ?? []).map((r) => ({
              label: t('assurance.coldtier.reach.fromNode', { node: r.node || t('assurance.coldtier.export.runnerThisServer') }),
              value: (
                <span className="inline-flex flex-wrap items-center gap-1" data-testid="coldtier-node-reach" data-ok={r.reachable ? '1' : '0'}>
                  <StatusBadge tone={r.reachable ? 'ok' : r.confirmed ? 'danger' : 'warn'} label={r.reachable ? t('assurance.coldtier.store.reachableYes') : t('assurance.coldtier.store.reachableNo')} />
                  <span className="text-xs text-muted">{r.reachable ? `${fmtNum(r.took_ms)} ms` : t(`assurance.coldtier.reach.reason.${REACH_REASONS.includes(r.reason ?? '') ? r.reason : 'other'}`)}</span>
                  {r.reachable && typeof r.cert_days_left === 'number' && r.cert_days_left >= 0 && <span className="text-xs text-muted">{t('assurance.coldtier.reach.certDays', { n: fmtNum(r.cert_days_left) })}</span>}
                </span>
              ),
            }))),
          ])}
          {group(t('assurance.coldtier.export.title'), [
            { label: t('assurance.coldtier.export.lastExport'), value: when(st.last_export_at) },
            { label: t('assurance.coldtier.export.backlog'), value: count(st.backlog_blocks, 'warn') },
            { label: t('assurance.coldtier.export.blocks'), value: fmtNum(st.blocks) },
            { label: t('assurance.coldtier.export.rows'), value: fmtNum(st.rows) },
            { label: t('assurance.coldtier.export.runner'), value: <RunnerLabel st={st} /> },
            { label: t('assurance.coldtier.live.pending'), value: count(st.pending_live_rows, 'info') },
          ])}
          {group(t('assurance.coldtier.verify.title'), [
            { label: t('assurance.coldtier.verify.checked'), value: fmtNum(st.verify.blocks_checked) },
            { label: t('assurance.coldtier.verify.ok'), value: fmtNum(st.verify.ok) },
          ])}
        </div>
        <div className="space-y-4">
          {group(t('assurance.coldtier.hot.title'), [
            { label: t('assurance.coldtier.hot.cutoff'), value: when(h.cutoff) },
            { label: t('assurance.coldtier.hot.oldest'), value: <span className="font-mono">{monthLabel(h.oldest_month)}</span> },
            { label: t('assurance.coldtier.hot.nextDrop'), value: <span className="font-mono">{h.next_drop ? monthLabel(h.next_drop) : t('assurance.coldtier.hot.none')}</span> },
          ])}
          {d &&
            group(t('assurance.coldtier.daily.title'), [
              { label: t('assurance.coldtier.daily.files'), value: fmtNum(d.files) },
              { label: t('assurance.coldtier.daily.days'), value: fmtNum(d.days) },
              { label: t('assurance.coldtier.daily.rows'), value: fmtNum(d.rows) },
              { label: t('assurance.coldtier.daily.through'), value: <span className="font-mono">{d.merged_through ? dayLabel(d.merged_through) : ''}</span> },
              { label: t('assurance.coldtier.daily.unmerged'), value: fmtNum(d.unmerged_blocks) },
              { label: t('assurance.coldtier.daily.unsealed'), value: count(d.unsealed, 'warn') },
              { label: t('assurance.coldtier.daily.retain'), value: when(d.retain_until_min) },
              { label: t('assurance.coldtier.daily.checked'), value: fmtNum(d.days_checked) },
              { label: t('assurance.coldtier.daily.pending'), value: fmtNum(d.days_pending) },
              { label: t('assurance.coldtier.daily.violations'), value: count(d.day_violations, 'danger') },
            ])}
        </div>
      </div>
    </Card>
  );
}

// The process running the jobs: the node name first ("this server" on a single node), the container id only as small secondary text.
// A server that sends only the plain `runner` text ("worker <dot> <name>") is parsed: a container-id-shaped name is not taken as a node name.
const CONTAINER_ID = /^[0-9a-f]{12}$/;
function RunnerLabel({ st }: { st: ColdTierStatus }) {
  const { t } = useI18n();
  let info = st.runner_info;
  if (!info || !info.kind) {
    const raw = (st.runner || '').trim();
    if (!raw) return <>—</>;
    const [kind, name = ''] = raw.split(' · ');
    info = CONTAINER_ID.test(name) ? { kind, node: '', host: name } : { kind, node: name };
  }
  const kind = info.kind === 'worker' ? t('assurance.coldtier.export.runnerWorker') : t('assurance.coldtier.export.runnerControlPlane');
  return (
    <span className="block leading-tight" data-testid="coldtier-runner">
      <span className="font-medium text-foreground">{info.node || t('assurance.coldtier.export.runnerThisServer')}</span> <span className="text-muted">({kind})</span>
      {info.node && info.node_inferred && <span className="block text-xs text-muted">{t('assurance.coldtier.export.runnerInferred')}</span>}
      {info.host && info.host !== info.node && <span className="block font-mono text-xs text-muted">{t('assurance.coldtier.export.runnerHost', { h: info.host })}</span>}
    </span>
  );
}

// Per-node view: every worker (and the control plane when it ran a round as a fallback), the runner of the latest round, last export and error.
function RunnersPanel({ runners }: { runners: ColdRunnerNode[] }) {
  const { t } = useI18n();
  return (
    <Card>
      <CardHeader title={t('assurance.coldtier.runners.title')} />
      <div className="p-2">
        <DataTable<ColdRunnerNode>
          testId="coldtier-runners"
          dense
          rows={runners}
          rowKey={(r, i) => `${r.kind}|${r.node}|${r.host ?? ''}|${i}`}
          columns={[
            {
              key: 'node',
              header: t('assurance.coldtier.runners.node'),
              render: (r) => (
                <span className="block leading-tight">
                  <span className="font-medium text-foreground">{r.node || t('assurance.coldtier.export.runnerThisServer')}</span>
                  {r.node && r.node_inferred && <span className="block text-xs text-muted">{t('assurance.coldtier.export.runnerInferred')}</span>}
                  {r.host && r.host !== r.node && <span className="block font-mono text-xs text-muted">{t('assurance.coldtier.export.runnerHost', { h: r.host })}</span>}
                </span>
              ),
            },
            { key: 'kind', header: t('assurance.coldtier.runners.process'), render: (r) => (r.kind === 'worker' ? t('assurance.coldtier.runners.kindWorker') : t('assurance.coldtier.runners.kindControlPlane')) },
            { key: 'version', header: t('assurance.coldtier.runners.version'), render: (r) => <span className="font-mono">{r.version || (r.legacy ? t('assurance.coldtier.runners.legacy') : '—')}</span> },
            {
              key: 'state',
              header: t('assurance.coldtier.runners.state'),
              render: (r) => (
                <div className="space-y-1">
                  <div className="flex flex-wrap gap-1">
                    {r.active ? (
                      <StatusBadge tone="running" label={t('assurance.coldtier.runners.active')} />
                    ) : r.fresh ? (
                      <StatusBadge tone="ok" label={t('assurance.coldtier.runners.ready')} />
                    ) : (
                      <StatusBadge tone="warn" label={t('assurance.coldtier.runners.stale')} />
                    )}
                    {r.failing && <StatusBadge tone="danger" label={t('assurance.coldtier.runners.failing')} />}
                    {r.waiting === 'archive_unreachable' && <StatusBadge tone="warn" label={t('assurance.coldtier.runners.waitingArchive')} />}
                  </div>
                  {r.waiting === 'archive_unreachable' && (
                    <p className="max-w-md break-words text-xs text-muted" data-testid="coldtier-runner-waiting">
                      {t('assurance.coldtier.runners.waitingText', { reason: t(`assurance.coldtier.reach.reason.${REACH_REASONS.includes(r.waiting_reason ?? '') ? r.waiting_reason : 'other'}`), since: when(r.waiting_since) })}
                    </p>
                  )}
                  {r.failing && r.last_error && (
                    <p className="max-w-md break-words text-xs text-muted" title={r.last_error}>
                      {t('assurance.coldtier.runners.errorAt', { at: when(r.last_error_at), e: r.last_error.length > 240 ? `${r.last_error.slice(0, 240)}…` : r.last_error })}
                    </p>
                  )}
                </div>
              ),
            },
            { key: 'at', header: t('assurance.coldtier.runners.beat'), render: (r) => <span className="whitespace-nowrap">{when(r.at)}</span> },
            { key: 'last_run_at', header: t('assurance.coldtier.runners.lastRun'), render: (r) => <span className="whitespace-nowrap">{when(r.last_run_at)}</span> },
            { key: 'last_export_at', header: t('assurance.coldtier.runners.lastExport'), render: (r) => <span className="whitespace-nowrap">{when(r.last_export_at)}</span> },
          ]}
        />
      </div>
    </Card>
  );
}

function ViolationsPanel({ data, loading, error, onRetry, canComplete, onChanged }: { data: ColdViolation[] | null; loading: boolean; error: string; onRetry: () => void; canComplete: boolean; onChanged: () => void }) {
  const { t, locale } = useI18n();
  const [open, setOpen] = useState<ColdViolation | null>(null);
  const [dialog, setDialog] = useState<{ kind: 'complete' | 'accept'; v: ColdViolation } | null>(null);
  const list = data ?? [];
  const done = () => {
    setDialog(null);
    onChanged();
  };

  // Decision state of a violation: only violations with late (added) rows can be completed by an administrator.
  const decision = (v: ColdViolation) => {
    if (!v.completable) return '—';
    const pending = v.ack_status === 'requested' || v.ack_status === 'running';
    if (pending) return <StatusBadge tone="running" label={t('assurance.coldtier.late.ack.pending')} />;
    const failText = v.ack_status === 'failed' || v.ack_status === 'expired' ? t(`assurance.coldtier.late.ack.${v.ack_status === 'expired' ? 'expired' : 'failed'}`, { e: (locale === 'en' ? v.ack_error_en || v.ack_error : v.ack_error) || '—' }) : '';
    return (
      <span className="inline-flex max-w-[260px] flex-wrap items-center gap-1">
        {failText ? <StatusBadge tone="danger" label={failText} title={failText} testId="coldtier-ack-error" /> : <StatusBadge tone="warn" label={t('assurance.coldtier.violations.decisionOpen')} />}
        {!canComplete && !pending && <InfoHint text={t('assurance.coldtier.late.adminOnly')} />}
      </span>
    );
  };

  const actions = (v: ColdViolation): RowAction[] => {
    const pending = v.ack_status === 'requested' || v.ack_status === 'running';
    const items: RowAction[] = [];
    if (v.completable && !pending) {
      const n = { n: fmtNum(v.extra) };
      if (canComplete) items.push({ id: 'complete', label: t(pluralKey('assurance.coldtier.late.dialog.confirm', v.extra), n), title: t(pluralKey('assurance.coldtier.late.complete', v.extra), n), onSelect: () => setDialog({ kind: 'complete', v }), testId: 'coldtier-complete-open' });
      if (canComplete && v.acceptable) items.push({ id: 'accept', label: t('assurance.coldtier.late.accept.short'), title: t(pluralKey('assurance.coldtier.late.accept.button', v.extra), n), onSelect: () => setDialog({ kind: 'accept', v }), testId: 'coldtier-accept-open' });
    }
    return items;
  };

  return (
    <Card id="coldtier-violations-card" className="scroll-mt-4">
      <CardHeader title={t('assurance.coldtier.violations.title')} info={t('assurance.coldtier.violations.hint')} />
      <div className="p-2" data-testid="coldtier-violations">
        {error && !data ? (
          <ErrorBox error={error} onRetry={onRetry} />
        ) : loading && !data ? (
          <SkeletonTable rows={2} cols={3} className="border-0" />
        ) : list.length === 0 ? (
          <div data-testid="coldtier-no-violations">
            <EmptyState size="sm" icon={ShieldCheck} title={t('assurance.coldtier.violations.none')} />
          </div>
        ) : (
          <DataTable<ColdViolation>
            dense
            rows={list}
            rowKey={(v) => `${v.block_start}|${v.kind}`}
            rowTestId="coldtier-violation-item"
            onRowClick={setOpen}
            rowLabel={(v) => violationWhen(v)}
            rowActions={(v) => {
              const items = actions(v);
              return items.length > 0 ? <RowActions items={items} menuLabel={t('assurance.coldtier.violations.colDecision')} testId="coldtier-violation-complete" /> : null;
            }}
            columns={[
              { key: 'when', header: t('assurance.coldtier.violations.colStart'), render: (v) => <span className="whitespace-nowrap font-medium">{violationWhen(v)}</span> },
              { key: 'kind', header: t('assurance.coldtier.violations.colKind'), render: (v) => <StatusBadge tone="neutral" dot={false} label={t(kindKey(v.kind))} /> },
              {
                key: 'changes',
                header: t('assurance.coldtier.violations.colChanges'),
                render: (v) => (
                  <span className="flex flex-wrap gap-1">
                    {v.missing > 0 && <StatusBadge tone="danger" label={t('assurance.coldtier.violations.missing', { n: fmtNum(v.missing) })} />}
                    {v.modified > 0 && <StatusBadge tone="warn" label={t('assurance.coldtier.violations.modified', { n: fmtNum(v.modified) })} />}
                    {v.extra > 0 && <StatusBadge tone="info" label={t('assurance.coldtier.violations.extra', { n: fmtNum(v.extra) })} />}
                  </span>
                ),
              },
              { key: 'detected', header: t('assurance.coldtier.violations.colDetected'), render: (v) => <span className="whitespace-nowrap text-muted">{when(v.detected_at)}</span> },
              { key: 'decision', header: t('assurance.coldtier.violations.colDecision'), render: decision },
            ]}
          />
        )}
      </div>
      {open && <ViolationDetail v={open} onClose={() => setOpen(null)} />}
      {dialog?.kind === 'complete' && <LateCompleteDialog v={dialog.v} canClose={canComplete} onClose={() => setDialog(null)} onDone={done} />}
      {dialog?.kind === 'accept' && <LateAcceptDialog v={dialog.v} canClose={canComplete} onClose={() => setDialog(null)} onDone={done} />}
    </Card>
  );
}

/** Violation detail: the facts and up to 20 sample rows, each with the original (locked) and the current value side by side. */
function ViolationDetail({ v, onClose }: { v: ColdViolation; onClose: () => void }) {
  const { t } = useI18n();
  const samples = v.samples ?? [];
  return (
    <Modal open wide onClose={onClose} title={t('assurance.coldtier.violations.detailTitle', { at: violationWhen(v) })} footer={<Btn onClick={onClose}>{t('assurance.common.close')}</Btn>}>
      <div className="space-y-3" data-testid="coldtier-violation-detail">
        <MetaList
          items={[
            { label: t('assurance.coldtier.violations.colKind'), value: t(kindKey(v.kind)) },
            { label: t('assurance.coldtier.violations.colDetected'), value: when(v.detected_at) },
            { label: t('assurance.coldtier.violations.change.missing'), value: fmtNum(v.missing) },
            { label: t('assurance.coldtier.violations.change.modified'), value: fmtNum(v.modified) },
            { label: t('assurance.coldtier.violations.change.extra'), value: fmtNum(v.extra) },
          ]}
        />
        {samples.length === 0 ? (
          <p className="text-xs text-muted">{t('assurance.coldtier.violations.noSamples')}</p>
        ) : (
          <>
            <h4 className="inline-flex items-center gap-1 text-xs font-medium text-foreground">
              {t('assurance.coldtier.violations.samples', { n: samples.length })}
              <InfoHint text={t('assurance.coldtier.violations.sampleLimit')} />
            </h4>
            {samples.map((s, i) => (
              <SampleRow key={`${s.log_id}|${i}`} s={s} />
            ))}
          </>
        )}
      </div>
    </Modal>
  );
}

function SampleRow({ s }: { s: ColdDiffSample }) {
  const { t } = useI18n();
  const [open, setOpen] = useState(false);
  const change = s.change === 'missing' || s.change === 'modified' || s.change === 'extra' ? s.change : 'modified';
  return (
    <div className="rounded-lg border border-border bg-background">
      <div className="flex flex-wrap items-center gap-2 px-2.5 py-1.5">
        <StatusBadge tone={changeTone(change)} label={t(`assurance.coldtier.violations.change.${change}`)} />
        <span className="break-all font-mono text-xs text-foreground">{s.log_id}</span>
        <Btn size="sm" variant="ghost" onClick={() => setOpen(!open)}>
          {open ? t('assurance.coldtier.violations.hideDiff') : t('assurance.coldtier.violations.showDiff')}
        </Btn>
      </div>
      {open && <DiffTable s={s} />}
    </div>
  );
}

/** Original (locked) and current values side by side; rows whose values differ are tinted. */
function DiffTable({ s }: { s: ColdDiffSample }) {
  const { t } = useI18n();
  const orig = s.original ?? null;
  const cur = s.current ?? null;
  const keys: string[] = [];
  for (const k of Object.keys(orig ?? {})) keys.push(k);
  for (const k of Object.keys(cur ?? {})) if (!keys.includes(k)) keys.push(k);
  const absent = (text: string) => <span className="italic text-muted">{text}</span>;
  return (
    <div className="overflow-x-auto border-t border-border">
      <table className="w-full border-collapse text-xs" data-testid="coldtier-diff">
        <thead>
          <tr className="border-b border-border text-left text-muted">
            <th className="whitespace-nowrap px-2 py-1.5 font-medium">{t('assurance.coldtier.violations.field')}</th>
            <th className="whitespace-nowrap px-2 py-1.5 font-medium">{t('assurance.coldtier.violations.original')}</th>
            <th className="whitespace-nowrap px-2 py-1.5 font-medium">{t('assurance.coldtier.violations.current')}</th>
          </tr>
        </thead>
        <tbody>
          {keys.length === 0 && (
            <tr>
              <td colSpan={3} className="px-2 py-2 text-muted">—</td>
            </tr>
          )}
          {keys.map((k) => {
            const o = orig ? orig[k] : undefined;
            const c = cur ? cur[k] : undefined;
            const differs = !!orig && !!cur && o !== c;
            return (
              <tr key={k} className={`border-b border-border/60 ${differs ? 'bg-warning/10' : ''}`} data-differs={differs ? '1' : undefined}>
                <td className={`whitespace-nowrap px-2 py-1 align-top font-mono ${differs ? 'font-medium text-foreground' : 'text-muted'}`}>{k}</td>
                <td className="break-all px-2 py-1 align-top font-mono">{orig ? (o ?? '—') : absent(t('assurance.coldtier.violations.absentOriginal'))}</td>
                <td className={`break-all px-2 py-1 align-top font-mono ${differs ? 'font-medium' : ''}`}>{cur ? (c ?? '—') : absent(t('assurance.coldtier.violations.absentCurrent'))}</td>
              </tr>
            );
          })}
        </tbody>
      </table>
    </div>
  );
}

function BlocksPanel() {
  const { t, locale } = useI18n();
  const [filter, setFilter] = useState<string>('all');
  const [from, setFrom] = useState('');
  const [to, setTo] = useState('');
  const [limit, setLimit] = useState(PAGE);
  const url = `${COLD_BASE}/blocks${qs({ status: filter, from: toRfc3339(from), to: toRfc3339(to), limit })}`;
  const { data, loading, error, reload } = useApi<{ blocks: ColdBlock[] | null }>(url);
  const rows = data?.blocks ?? [];
  const resetLimit = <T,>(set: (v: T) => void) => (v: T) => {
    set(v);
    setLimit(PAGE);
  };
  return (
    <Card>
      <CardHeader title={t('assurance.coldtier.blocks.title')} info={t('assurance.coldtier.blocks.hint')} />
      <div className="space-y-2 p-3">
        <Toolbar
          segmented={<SegmentedFilter label={t('assurance.coldtier.blocks.status')} value={filter} onChange={resetLimit(setFilter)} options={BLOCK_FILTERS.map((f) => ({ id: f, label: t(`assurance.coldtier.blockStatus.${f}`) }))} testId="coldtier-blocks-status" />}
          filters={
            <>
              <div className="w-[188px]">
                <TextInput type="datetime-local" value={from} onChange={(e) => resetLimit(setFrom)(e.target.value)} aria-label={t('assurance.common.from')} title={t('assurance.common.from')} />
              </div>
              <div className="w-[188px]">
                <TextInput type="datetime-local" value={to} onChange={(e) => resetLimit(setTo)(e.target.value)} aria-label={t('assurance.common.to')} title={t('assurance.common.to')} />
              </div>
            </>
          }
          meta={rows.length > 0 ? t('assurance.coldtier.blocks.shown', { n: fmtNum(rows.length) }) : undefined}
        />
        {error && <ErrorBox error={error} onRetry={reload} />}
        {loading && !data ? (
          <SkeletonTable rows={6} cols={6} className="border-0" />
        ) : (
          <DataTable<ColdBlock>
            dense
            rows={rows}
            emptyTitle={t('assurance.coldtier.blocks.none')}
            rowKey={(b, i) => `${b.block_start}|${b.kind}|${i}`}
            columns={[
              { key: 'block_start', header: t('assurance.coldtier.blocks.start'), render: (b) => <span className="whitespace-nowrap">{fmtTime(b.block_start)}</span> },
              { key: 'kind', header: t('assurance.coldtier.blocks.kind'), render: (b) => <StatusBadge tone="neutral" dot={false} label={t(`assurance.coldtier.kind.${b.kind === 'fin' ? 'fin' : 'blk'}`)} /> },
              {
                key: 'status',
                header: t('assurance.coldtier.blocks.status'),
                render: (b) => <StatusBadge tone={blockTone(b.status)} label={['ok', 'violation', 'pending', 'cold_only'].includes(b.status) ? t(`assurance.coldtier.blockStatus.${b.status}`) : t('assurance.coldtier.blockStatus.other')} title={b.status} />,
              },
              { key: 'rows', header: t('assurance.coldtier.blocks.rows'), render: (b) => <span className="tabular-nums">{fmtNum(b.rows)}</span> },
              { key: 'days', header: t('assurance.coldtier.blocks.days'), render: (b) => <span className="font-mono text-xs">{(b.days ?? []).join(', ') || '—'}</span> },
              {
                key: 'file',
                header: t('assurance.coldtier.blocks.file'),
                render: (b) => <span className="whitespace-nowrap text-xs">{b.purged ? t('assurance.coldtier.blocks.filePurged') : b.merged ? t('assurance.coldtier.blocks.fileMerged') : b.rows > 0 ? t('assurance.coldtier.blocks.fileBlock') : '—'}</span>,
              },
              { key: 'exported_at', header: t('assurance.coldtier.blocks.exported'), render: (b) => <span className="whitespace-nowrap">{when(b.exported_at)}</span> },
              { key: 'verified_at', header: t('assurance.coldtier.blocks.verified'), render: (b) => <span className="whitespace-nowrap">{when(b.verified_at)}</span> },
              { key: 'digest', header: t('assurance.coldtier.blocks.digest'), render: (b) => <Hash value={b.digest} n={12} /> },
              {
                key: 'detail',
                header: t('assurance.coldtier.blocks.detail'),
                render: (b) => {
                  const d = (locale === 'en' && b.detail_en) || b.detail || '';
                  return <span className="block max-w-[360px] break-words text-muted">{d || '—'}</span>;
                },
              },
            ]}
          />
        )}
        {rows.length > 0 && rows.length >= limit && (
          <div className="flex justify-end">
            <Btn size="sm" onClick={() => setLimit(limit + PAGE)} loading={loading}>
              {t('assurance.coldtier.blocks.more')}
            </Btn>
          </div>
        )}
      </div>
    </Card>
  );
}
