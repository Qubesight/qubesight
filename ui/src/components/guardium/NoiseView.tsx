// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useCallback, useMemo, useState } from 'react';
import Link from 'next/link';
import { AlertTriangle, CheckCircle2, CircleDashed, Copy, ExternalLink, FlaskConical, Link2, Plus, RefreshCw, Settings2, Square, Undo2, XCircle } from 'lucide-react';
import { useI18n } from '@/i18n';
import { SkeletonLine, SkeletonPanel, SkeletonRows } from '@/components/ui/Skeleton';
import InfoHint from '@/components/ui/InfoHint';
import Button from '@/components/ui/Button';
import StatusBadge, { type BadgeTone } from '@/components/ui/StatusBadge';
import { Kpi, KpiRow } from '@/components/ui/Kpi';
import RowActions from '@/components/ui/RowActions';
import DataTable, { type Column } from '@/components/ui/DataTable';
import MetaList from '@/components/ui/MetaList';
import Notice from '@/components/ui/Notice';
import { Card } from '@/components/ui/Card';
import { useAuth } from '@/lib/auth';
import { canonicalRole } from '@/lib/nav';
import { fmtFixed, fmtNum, fmtPct, fmtRelative, fmtTime, fmtWallClock } from '@/lib/format';
import { useCopyText } from '@/lib/useCopyText';
import { useSubTab } from '@/components/shell/SubTabs';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import Toolbar from '@/components/ui/Toolbar';
import { ErrorBox, Field, Modal, NumInput, Select, TextInput, Textarea, Toggle, apiCall, apiCallRaw, useApi } from '@/components/assurance/shared';
import SettingsPanel from './noise/SettingsPanel';
import { HARD_REASONS, ReasonPills, activityParts, isIncompleteTuple, settingsMember, tupleLabel } from './noise/helpers';
import type { DryRunResult, IgnoreOverview, IgnoreProposal, IgnoreRule, IgnoreSettings, IgnoreTuple, NoiseOverview, NoiseTarget, PreflightResult, QSRule, SummaryRow } from './noise/types';

// Noise management: one screen for both targets. A proposal (hourly "excessive activity" detector, per-minute burst detector) or a manual
// rule is applied to Guardium (an IGNORE rule in the policy; only with a Guardium integration), to QubeSight ("summarize": the first N rows of
// every SQL pattern per minute are kept, the rest are counted in one summary row) or to both. State and numbers sit on top, the lists are
// sub-tabs, and the long settings form lives in a dialog so the tab fits one screen.

const TTL_CHOICES = [1, 7, 30, 90, 0];
const QS_TTL_CHOICES = [1, 6, 24, 72, 168, 720, 0];
const NOTE_MAX = 500; // the server truncates notes at the same length
const SUBS = ['proposals', 'rules', 'summaries', 'history'];

/** Readiness item. Stays a direct <span> child of the readiness row (browser smoke tests count them). */
function ReadyItem({ ok, warn, label, hint, title }: { ok: boolean; warn?: boolean; label: string; hint?: string; title?: string }) {
  const tone: BadgeTone = ok ? 'ok' : warn ? 'warn' : 'neutral';
  const Icon = ok ? CheckCircle2 : warn ? AlertTriangle : CircleDashed;
  return (
    <span className="inline-flex items-center gap-1">
      <StatusBadge tone={tone} icon={Icon} label={label} title={title} />
      {/* A ready item needs no explanation: the (i) shows only on missing items. */}
      {hint && !ok && <InfoHint text={hint} label={label} />}
    </span>
  );
}

function TargetBadges({ targets }: { targets: NoiseTarget[] }) {
  const { t } = useI18n();
  if (!targets || targets.length === 0) return <span className="text-muted">—</span>;
  return (
    <span className="inline-flex flex-wrap gap-1">
      {targets.map((x) => <StatusBadge key={x} tone={x === 'guardium' ? 'info' : 'neutral'} dot={false} label={t(`noise.target.${x}`)} />)}
    </span>
  );
}

const ruleTone = (r: IgnoreRule): BadgeTone => {
  if (r.reverting || r.status === 'applying') return 'running';
  if (r.status === 'active') return 'ok';
  if (r.status === 'revert_failed' || r.status === 'failed') return 'danger';
  return 'neutral';
};

const decisionTone = (s: string): BadgeTone => (s === 'applied' ? 'ok' : s === 'failed' ? 'danger' : s === 'pending' || s === 'applying' ? 'running' : 'neutral');

/** Target choice in the apply / manual dialogs: one checkbox per available target. */
function TargetChooser({ available, value, onChange, disabled }: { available: NoiseTarget[]; value: NoiseTarget[]; onChange: (v: NoiseTarget[]) => void; disabled?: boolean }) {
  const { t } = useI18n();
  const toggle = (x: NoiseTarget, on: boolean) => onChange(on ? [...value.filter((v) => v !== x), x].sort() as NoiseTarget[] : value.filter((v) => v !== x));
  return (
    <div className="grid gap-2 sm:grid-cols-2" data-testid="noise-targets">
      {(['guardium', 'qubesight'] as NoiseTarget[]).map((x) => {
        const avail = available.includes(x);
        return (
          <label key={x} className={`flex items-start gap-2 rounded-lg border px-3 py-2 text-xs ${avail ? 'cursor-pointer' : 'opacity-50'} ${value.includes(x) ? 'border-primary bg-primary/5' : 'border-border'}`}>
            <input type="checkbox" className="mt-0.5" checked={value.includes(x)} disabled={!avail || disabled} onChange={(e) => toggle(x, e.target.checked)} data-testid={`noise-target-${x}`} />
            <span>
              <span className="font-semibold text-foreground">{t(`noise.target.${x}`)}</span>
              <span className="block text-xs text-muted">{avail ? t(`noise.target.${x}Help`) : t(`noise.target.${x}Unavailable`)}</span>
            </span>
          </label>
        );
      })}
    </div>
  );
}

function PanelTitle({ title, hint }: { title: string; hint?: string }) {
  return (
    <h3 className="px-4 py-2.5 border-b border-border-strong text-sm font-medium text-foreground flex items-center gap-1.5">
      {title}
      {hint && <InfoHint text={hint} label={title} />}
    </h3>
  );
}

export default function NoiseView() {
  const { t, locale } = useI18n();
  const copyText = useCopyText();
  const { user } = useAuth();
  const role = canonicalRole(user?.role);
  const canAct = role === 'admin' || role === 'analyst' || role === 'dba';
  const isAdmin = role === 'admin';
  const { data, error, loading, reload, fetching } = useApi<NoiseOverview>('/api/v1/noise/overview', 30000);
  const [sub, setSub] = useSubTab(SUBS);

  const [settingsOpen, setSettingsOpen] = useState(false);
  const [applyFor, setApplyFor] = useState<IgnoreProposal | null>(null);
  const [declineFor, setDeclineFor] = useState<IgnoreProposal | null>(null);
  const [revertFor, setRevertFor] = useState<IgnoreRule | null>(null);
  const [endFor, setEndFor] = useState<QSRule | null>(null);
  const [link, setLink] = useState<{ proposal: IgnoreProposal; url: string; expires_at: string } | null>(null);
  const [linkError, setLinkError] = useState('');
  const [preflight, setPreflight] = useState<{ stage: 'options' | 'running' | 'done'; policy: string; result?: PreflightResult; error?: string } | null>(null);
  const [dryRun, setDryRun] = useState<{ running: boolean; result?: DryRunResult; error?: string } | null>(null);
  const [manualOpen, setManualOpen] = useState(false);
  const [flash, setFlash] = useState('');

  const modeLabel = useCallback((m: string) => {
    const o = data?.modes?.find((x) => x.mode === m);
    return o ? (locale === 'en' ? o.label.en : o.label.tr) : m;
  }, [data, locale]);
  const reasonLabel = useCallback((code: string) => t(`noise.reason.${code}`), [t]);
  const reasonShort = useCallback((code: string) => {
    const k = `noise.reasonShort.${code}`;
    const v = t(k);
    return v === k ? t(`noise.reason.${code}`) : v;
  }, [t]);

  const ov = data;
  const pending = ov?.pending || [];
  const rules = ov?.rules || [];
  const activeRules = rules.filter((r) => r.status === 'active' || r.status === 'applying' || r.status === 'revert_failed');
  const qsRules = ov?.qs_rules || [];
  const qsActive = qsRules.filter((r) => r.status === 'active');
  const qsPast = qsRules.filter((r) => r.status !== 'active');
  const history = ov?.recent || [];
  const set = ov?.settings;
  const guardium = !!ov?.guardium_available;
  const folded = qsActive.reduce((n, r) => n + (r.folded_events || 0), 0);

  const runPreflight = async (policy: string) => {
    setPreflight({ stage: 'running', policy });
    const r = await apiCall<PreflightResult>('POST', '/api/v1/guardium/ignore/preflight', policy ? { rule_path_policy: policy } : {}, 200000);
    setPreflight(r.ok && r.data ? { stage: 'done', policy, result: r.data } : { stage: 'done', policy, error: r.error });
  };
  const runDryRun = async () => {
    setDryRun({ running: true });
    const r = await apiCall<DryRunResult>('POST', '/api/v1/guardium/ignore/dry-run', {}, 120000);
    setDryRun(r.ok && r.data ? { running: false, result: r.data } : { running: false, error: r.error });
  };
  const issueLink = async (p: IgnoreProposal) => {
    setLinkError('');
    const r = await apiCall<{ url: string; expires_at: string }>('POST', `/api/v1/guardium/ignore/proposals/${p.id}/link`, { action: 'ignore' });
    if (!r.ok || !r.data) { setLinkError(r.error); setLink({ proposal: p, url: '', expires_at: '' }); return; }
    const u = r.data.url.startsWith('http') ? r.data.url : `${window.location.origin}${r.data.url}`;
    setLink({ proposal: p, url: u, expires_at: r.data.expires_at });
  };

  if (loading && !ov) return <div className="p-6"><SkeletonPanel cards={4} rows={6} cols={5} testId="noise-loading" /></div>;
  if (error && !ov) return <div className="p-6"><ErrorBox error={error} onRetry={() => void reload()} /></div>;
  if (!ov || !set) return null;
  const noTargets = ov.targets_available.length === 0;

  const pendingColumns: Column<IgnoreProposal>[] = [
    {
      key: 'tuple', header: t('noise.col.tuple'),
      render: (p) => (
        <div className="min-w-[180px] space-y-0.5">
          <div className="text-sm font-medium text-foreground">{tupleLabel(p.tuple)}</div>
          {guardium && <div className="text-xs text-muted truncate max-w-[260px]" title={settingsMember(p.tuple, set)}>{settingsMember(p.tuple, set)}</div>}
          {p.source === 'manual' && <StatusBadge tone="info" label={t('noise.manualTag')} />}
          {p.source === 'burst' && <StatusBadge tone="warn" label={t('noise.burstTag')} />}
        </div>
      ),
    },
    {
      key: 'activity', header: t('noise.col.activity'),
      render: (p) => {
        if (p.evidence.kind === 'burst') {
          const pat = p.evidence.patterns?.[0];
          return (
            <div className="text-xs leading-snug max-w-[260px] 2xl:max-w-[360px]">
              <div><span className="font-semibold text-foreground tabular-nums">{fmtNum(Math.round(p.evidence.per_minute || 0))}</span> {t('noise.perMinute')}</div>
              <div className="text-muted">{p.evidence.new_tuple ? t('noise.newTuple') : t('noise.burstRatioLine', { ratio: fmtFixed(p.evidence.ratio ?? 0, 1), avg: fmtNum(Math.round(p.evidence.baseline_per_minute || 0)) })}</div>
              {pat && <div className="text-muted font-mono truncate" title={pat.pattern}>{pat.pattern}</div>}
            </div>
          );
        }
        const a = activityParts(p.evidence);
        if (!a) return <span className="text-muted">—</span>;
        return (
          <div className="text-xs leading-snug">
            <div><span className="font-semibold text-foreground tabular-nums">{fmtNum(Math.round(a.perHour))}</span> {t('noise.perHour')}</div>
            <div className="text-muted">{a.isNew ? t('noise.newTuple') : t('noise.ratioLine', { ratio: fmtFixed(a.ratio ?? 0, 1), avg: fmtNum(Math.round(p.evidence.baseline_avg_per_active_hour || 0)) })}</div>
            {a.share !== undefined && <div className="text-muted">{t('noise.shareLine', { share: a.share ?? 0, hours: a.hours })}</div>}
          </div>
        );
      },
    },
    {
      key: 'signals', header: t('noise.col.signals'),
      render: (p) => (
        <div className="flex max-w-[320px] flex-wrap gap-1">
          {p.review_required ? <ReasonPills reasons={p.review_reasons} label={reasonLabel} short={reasonShort} /> : <StatusBadge tone="ok" label={t('noise.oneClickOk')} />}
          {(p.evidence.violations || 0) > 0 && <StatusBadge tone="warn" label={t('noise.violations', { n: p.evidence.violations ?? 0 })} />}
          {p.last_error && <Notice tone="danger" size="xs" className="break-words max-w-[260px]">{t('noise.lastError')}: {p.last_error}</Notice>}
        </div>
      ),
    },
    { key: 'targets', header: t('noise.col.targets'), render: (p) => <TargetBadges targets={(ov.proposal_targets[p.id]?.targets || ov.default_targets).filter((x) => ov.targets_available.includes(x))} /> },
    { key: 'when', header: t('noise.col.when'), render: (p) => <span className="text-xs text-muted whitespace-nowrap" title={fmtTime(p.created_at)}>{fmtRelative(p.created_at)}</span> },
  ];

  const qsColumns: Column<QSRule>[] = [
    {
      key: 'tuple', header: t('noise.col.tuple'),
      render: (r) => (
        <div className="min-w-[170px]">
          <div className="text-sm font-medium text-foreground">{tupleLabel(r.tuple)}</div>
          <div className="text-xs text-muted font-mono truncate max-w-[320px]" title={r.sql_pattern || ''}>{r.sql_pattern || t('noise.qs.allPatterns')}</div>
        </div>
      ),
    },
    { key: 'keep', header: t('noise.qs.keep'), render: (r) => <span className="whitespace-nowrap">{t('noise.qs.keepLine', { n: r.keep_per_minute })}</span> },
    { key: 'trigger', header: t('noise.qs.trigger'), render: (r) => <StatusBadge tone={r.trigger === 'auto' ? 'warn' : 'neutral'} label={t(`noise.qs.triggerName.${r.trigger}`)} /> },
    {
      key: 'effect', header: t('noise.qs.effect'),
      render: (r) => (
        <div className="text-xs leading-snug" data-testid="noise-qs-effect">
          <div><span className="font-semibold text-foreground tabular-nums">{fmtNum(r.folded_events || 0)}</span> {t('noise.qs.foldedEvents')}</div>
          <div className="text-muted">{t('noise.qs.summaryRows', { n: fmtNum(r.summary_rows || 0) })}</div>
          {r.last_summary && <div className="text-muted" title={fmtTime(r.last_summary)}>{t('noise.qs.lastAt', { when: fmtRelative(r.last_summary) })}</div>}
        </div>
      ),
    },
    {
      key: 'exp', header: t('noise.col.expires'),
      render: (r) => r.status !== 'active'
        ? (
          <div className="space-y-0.5">
            <StatusBadge tone="neutral" label={t(`noise.qs.status.${r.status}`)} />
            {r.end_reason && <div className="text-xs text-muted">{t(`noise.qs.endReason.${r.end_reason}`)}</div>}
          </div>
        )
        : r.expires_at ? <span className="whitespace-nowrap" title={fmtTime(r.expires_at)}>{fmtTime(r.expires_at)}</span> : <StatusBadge tone="neutral" dot={false} label={t('noise.forever')} />,
    },
    {
      key: 'by', header: t('noise.col.by'),
      render: (r) => (
        <div>
          <div className="break-all">{r.created_by}</div>
          <div className="text-xs text-muted">{t(`noise.via.${r.created_via}`)}</div>
        </div>
      ),
    },
    { key: 'when', header: t('noise.col.when'), render: (r) => <span className="text-xs text-muted whitespace-nowrap" title={fmtTime(r.created_at)}>{fmtRelative(r.created_at)}</span> },
  ];

  const ruleColumns: Column<IgnoreRule>[] = [
    {
      key: 'tuple', header: t('noise.col.tuple'),
      render: (r) => (
        <div className="min-w-[170px]">
          <div className="text-sm font-medium text-foreground">{tupleLabel(r.tuple)}</div>
          <div className="text-xs text-muted truncate max-w-[260px]" title={r.member}>{r.member}</div>
        </div>
      ),
    },
    { key: 'mode', header: t('noise.col.level'), render: (r) => <div><div>{modeLabel(r.mode)}</div><div className="text-xs text-muted">{r.action_name}</div></div> },
    {
      key: 'exp', header: t('noise.col.expires'),
      render: (r) => r.expires_at ? <span className="whitespace-nowrap" title={fmtTime(r.expires_at)}>{fmtTime(r.expires_at)}</span> : <StatusBadge tone="neutral" dot={false} label={t('noise.forever')} />,
    },
    {
      key: 'status', header: t('noise.col.status'),
      render: (r) => (
        <div className="space-y-1">
          <StatusBadge tone={ruleTone(r)} label={t(`noise.ruleStatus.${r.reverting && r.status === 'revert_failed' ? 'reverting' : r.status}`)} />
          {r.status === 'revert_failed' && !r.reverting && r.last_error && <Notice tone="danger" size="xs" className="break-words max-w-[240px]">{r.last_error}</Notice>}
        </div>
      ),
    },
  ];

  const historyColumns: Column<IgnoreProposal>[] = [
    { key: 'tuple', header: t('noise.col.tuple'), render: (p) => <span className="font-medium">{tupleLabel(p.tuple)}</span> },
    { key: 'status', header: t('noise.col.decision'), render: (p) => <StatusBadge tone={decisionTone(p.status)} label={t(`noise.status.${p.status}`)} /> },
    { key: 'targets', header: t('noise.col.targets'), render: (p) => p.status === 'applied' ? <TargetBadges targets={ov.proposal_targets[p.id]?.targets || ['guardium']} /> : <span className="text-muted">—</span> },
    { key: 'by', header: t('noise.col.by'), render: (p) => <span>{p.decided_by || '—'}</span> },
    { key: 'via', header: t('noise.col.via'), render: (p) => <span className="text-muted">{p.decided_via ? t(`noise.via.${p.decided_via}`) : '—'}</span> },
    { key: 'at', header: t('noise.col.when'), render: (p) => <span className="whitespace-nowrap" title={fmtTime(p.decided_at || p.updated_at)}>{fmtRelative(p.decided_at || p.updated_at)}</span> },
    { key: 'note', header: t('noise.col.note'), render: (p) => <span className="text-muted break-words">{(locale === 'en' && p.decision_note_en) || p.decision_note || ''}</span> },
  ];

  const guardiumReady = guardium && set.enabled && !!set.policy_name;
  const burstOn = !set.burst_disabled && ov.burst.rule_enabled;
  const refreshLabel = t('assurance.common.refresh');
  return (
    <div className="flex-1 flex flex-col min-h-0 h-full overflow-hidden w-full min-w-0" data-testid="noise-view">
      <div className="shrink-0 px-4 sm:px-6 pt-4 space-y-3">
        {flash && <Notice tone="ok" role="status" testId="noise-flash">{flash}</Notice>}
        <KpiRow className="grid-cols-2 lg:grid-cols-5" testId="noise-stats">
          <Kpi compact wrapSub label={t('noise.stat.pending')} value={pending.length} tone={pending.length > 0 ? 'warning' : 'default'} sub={t('noise.stat.pendingSub')}
            onClick={() => setSub('proposals')} active={sub === 'proposals'} testId="noise-kpi-pending" />
          <Kpi compact wrapSub label={t('noise.stat.qsActive')} value={qsActive.length} sub={t('noise.stat.qsActiveSub', { n: qsActive.filter((r) => r.trigger === 'auto').length })}
            onClick={() => setSub('rules')} active={sub === 'rules'} testId="noise-kpi-qs" />
          <Kpi compact wrapSub label={t('noise.stat.folded')} value={fmtNum(folded)} tone={folded > 0 ? 'info' : 'default'} sub={t('noise.stat.foldedSub')}
            onClick={() => setSub('summaries')} active={sub === 'summaries'} testId="noise-kpi-folded" />
          {guardium
            ? <Kpi compact wrapSub label={t('noise.stat.active')} value={activeRules.length} sub={t('noise.stat.activeSub')} onClick={() => setSub('rules')} testId="noise-kpi-active" />
            : <Kpi compact wrapSub label={t('noise.stat.active')} value="—" sub={t('noise.stat.noGuardium')} testId="noise-kpi-active" />}
          <Kpi compact wrapSub label={t('noise.stat.trigger')} value={t(`noise.qs.triggerMode.${set.qs_trigger}`)} tone={set.qs_trigger === 'auto' ? 'warning' : 'default'}
            sub={set.burst_disabled ? t('noise.stat.burstOff') : t('noise.stat.burstOn', { n: fmtNum(set.burst_min_per_minute) })} testId="noise-kpi-trigger" />
        </KpiRow>
        <div className="flex flex-wrap items-center gap-x-3 gap-y-1.5" data-testid="noise-readiness">
          <ReadyItem ok={!set.qs_disabled} label={set.qs_disabled ? t('noise.ready.qsOff') : t('noise.ready.qsOn', { n: set.qs_keep_per_minute })} hint={t('noise.ready.qsHint')} />
          {guardium
            ? <ReadyItem ok={guardiumReady} warn label={guardiumReady ? t('noise.ready.guardiumOn', { policy: set.policy_name }) : t('noise.ready.guardiumOff')} hint={t('noise.ready.enabledHint')} />
            : <ReadyItem ok={false} label={t('noise.ready.guardiumNone')} hint={t('noise.ready.guardiumNoneHint')} />}
          <ReadyItem ok={burstOn} warn label={burstOn ? t('noise.ready.burstOn') : t('noise.ready.burstOff')} hint={t('noise.ready.burstHint')} />
          {guardium && ov.detector && <ReadyItem ok={!!ov.detector.exists && !!ov.detector.enabled} warn label={t('noise.ready.detector')} title={t('noise.ready.detectorName')} hint={ov.detector.enabled ? undefined : t('noise.ready.detectorHint')} />}
          <ReadyItem ok={ov.email_channels > 0} warn label={ov.email_channels > 0 ? t('noise.ready.emailCount', { n: ov.email_channels }) : t('noise.ready.email')} hint={t('noise.ready.emailHint')} />
          <ReadyItem ok={ov.public_url_configured && !ov.public_url.startsWith('http://')} warn label={t('noise.ready.publicUrl')} hint={!ov.public_url_configured ? t('noise.ready.publicUrlHint') : ov.public_url} />
          <Link href="/assurance/alerts?tab=rules" className="inline-flex items-center gap-1 text-xs text-primary hover:underline">{t('noise.ready.ruleLink')}<ExternalLink className="w-3 h-3" aria-hidden="true" /></Link>
        </div>
        <Toolbar
          segmented={
            <SegmentedFilter
              testId="noise-subtabs"
              label={t('pipeFlow.subView')}
              value={sub}
              onChange={setSub}
              options={[
                { id: 'proposals', testId: 'subtab-proposals', label: t('noise.tabs.proposals'), count: pending.length || undefined },
                { id: 'rules', testId: 'subtab-rules', label: t('noise.tabs.rules'), count: (qsActive.length + activeRules.length) || undefined },
                { id: 'summaries', testId: 'subtab-summaries', label: t('noise.tabs.summaries') },
                { id: 'history', testId: 'subtab-history', label: t('noise.tabs.history') },
              ]}
            />
          }
          actions={
            <>
              <Button size="sm" onClick={() => void reload()} disabled={fetching} data-testid="noise-refresh" leftIcon={<RefreshCw className={`w-3.5 h-3.5 ${fetching ? 'animate-spin' : ''}`} aria-hidden="true" />}>{refreshLabel}</Button>
              <Button size="sm" onClick={() => setSettingsOpen(true)} data-testid="noise-settings-open" leftIcon={<Settings2 className="w-3.5 h-3.5" aria-hidden="true" />}>{t('noise.settings.title')}</Button>
              {guardium && (
                <RowActions
                  menuLabel={t('noise.guardiumTools')}
                  testId="noise-tools"
                  items={[
                    { id: 'dry-run', label: t('noise.dryRun'), icon: FlaskConical, onSelect: () => void runDryRun(), disabled: !canAct, testId: 'noise-dryrun-open' },
                    { id: 'preflight', label: t('noise.preflight'), icon: CheckCircle2, onSelect: () => setPreflight({ stage: 'options', policy: '' }), disabled: !canAct || !set.policy_name, testId: 'noise-preflight-open' },
                  ]}
                />
              )}
              <Button variant="primary" size="sm" onClick={() => setManualOpen(true)} disabled={!canAct || noTargets} title={noTargets ? t('noise.noTargetHint') : undefined} data-testid="noise-manual-open" leftIcon={<Plus className="w-3.5 h-3.5" aria-hidden="true" />}>{t('noise.manual.add')}</Button>
            </>
          }
        />
      </div>
      <div className="flex-1 min-h-0 overflow-auto px-4 sm:px-6 pb-4 pt-3 custom-scrollbar">
        {sub === 'proposals' && (
          <section className="bg-surface border border-border rounded-lg" data-testid="noise-proposals">
            <PanelTitle title={t('noise.pending.title')} hint={t('noise.pending.subtitle')} />
            <DataTable<IgnoreProposal>
              columns={pendingColumns}
              rows={pending}
              rowKey={(p) => p.id}
              emptyTitle={t('noise.pending.empty')}
              rowActions={(p) => (
                <span className="inline-flex items-center gap-1">
                  <Button size="sm" onClick={() => setApplyFor(p)} disabled={!canAct || noTargets} title={noTargets ? t('noise.noTargetHint') : undefined} data-testid="noise-apply">{t('noise.applyBtn')}</Button>
                  <RowActions
                    menuLabel={t('noise.moreFor', { tuple: tupleLabel(p.tuple) })}
                    items={[
                      { id: 'keep-monitoring', label: t('noise.keepMonitoring'), onSelect: () => setDeclineFor(p), disabled: !canAct, testId: 'noise-decline-open' },
                      { id: 'one-time-link', label: t('noise.linkMenu'), icon: Link2, title: t('noise.linkTitle'), onSelect: () => void issueLink(p), disabled: !canAct, hidden: !guardium || p.review_required, testId: 'noise-link-open' },
                    ]}
                  />
                </span>
              )}
            />
          </section>
        )}
        {sub === 'rules' && (
          <div className="grid gap-4 2xl:grid-cols-2" data-testid="noise-rules">
            <section className="bg-surface border border-border rounded-lg min-w-0 self-start">
              <PanelTitle title={t('noise.qs.title')} hint={t('noise.qs.subtitle')} />
              <DataTable<QSRule>
                columns={qsColumns}
                rows={qsActive}
                rowKey={(r) => r.id}
                emptyTitle={t('noise.qs.empty')}
                rowActions={(r) => <Button size="sm" onClick={() => setEndFor(r)} disabled={!canAct} data-testid="noise-qs-end" leftIcon={<Square className="w-3.5 h-3.5" aria-hidden="true" />}>{t('noise.qs.end')}</Button>}
              />
              {qsPast.length > 0 && (
                <details className="text-xs px-4 py-2 border-t border-border">
                  <summary className="cursor-pointer text-muted hover:text-foreground">{t('noise.qs.past', { n: qsPast.length })}</summary>
                  <div className="border-t border-border"><DataTable<QSRule> columns={qsColumns} rows={qsPast.slice(0, 20)} rowKey={(r) => r.id} dense /></div>
                </details>
              )}
            </section>
            <section className="bg-surface border border-border rounded-lg min-w-0 self-start">
              <PanelTitle title={t('noise.active.title')} hint={guardium ? t('noise.active.subtitle') : undefined} />
              {guardium ? (
                <DataTable<IgnoreRule>
                  columns={ruleColumns}
                  rows={activeRules}
                  rowKey={(r) => r.id}
                  emptyTitle={t('noise.active.empty')}
                  rowActions={(r) => <Button size="sm" onClick={() => setRevertFor(r)} disabled={!canAct || r.status === 'applying' || !!r.reverting} leftIcon={<Undo2 className="w-3.5 h-3.5" aria-hidden="true" />}>{t('noise.revert')}</Button>}
                />
              ) : <p className="px-4 py-3 text-sm text-muted">{t('noise.target.guardiumUnavailable')}</p>}
            </section>
          </div>
        )}
        {sub === 'summaries' && <SummariesTab />}
        {sub === 'history' && (
          <div className="bg-surface border border-border rounded-lg" data-testid="noise-history">
            <DataTable<IgnoreProposal> rows={history} columns={historyColumns} rowKey={(p) => p.id} emptyTitle={t('noise.history.empty')} />
          </div>
        )}
      </div>

      {settingsOpen && (
        <Modal open wide onClose={() => setSettingsOpen(false)} title={t('noise.settings.title')} footer={<Button size="sm" onClick={() => setSettingsOpen(false)}>{t('noise.close')}</Button>}>
          <div className="space-y-4">
            <QSSettingsPanel settings={set} canEdit={isAdmin} onSaved={() => { setFlash(t('noise.settings.saved')); void reload(); }} />
            {guardium && ov.modes && (
              <SettingsPanel overview={ov as unknown as IgnoreOverview} canEdit={isAdmin} onSaved={() => { setFlash(t('noise.settings.saved')); void reload(); }} />
            )}
          </div>
        </Modal>
      )}
      {applyFor && (
        <ApplyModal proposal={applyFor} overview={ov} modeLabel={modeLabel} reasonLabel={reasonLabel}
          onClose={() => setApplyFor(null)} onDone={(msg) => { setApplyFor(null); setFlash(msg); void reload(); }} />
      )}
      {declineFor && (
        <DeclineModal proposal={declineFor} defaultDays={set.snooze_days} onClose={() => setDeclineFor(null)} onDone={(msg) => { setDeclineFor(null); setFlash(msg); void reload(); }} />
      )}
      {revertFor && (
        <RevertModal rule={revertFor} onClose={() => setRevertFor(null)} onDone={(msg) => { setRevertFor(null); setFlash(msg); void reload(); }} />
      )}
      {endFor && <EndQSModal rule={endFor} onClose={() => setEndFor(null)} onDone={(msg) => { setEndFor(null); setFlash(msg); void reload(); }} />}
      {manualOpen && <ManualModal overview={ov} onClose={() => setManualOpen(false)} onDone={(msg) => { setManualOpen(false); setFlash(msg); void reload(); }} />}
      {link && (
        <Modal open onClose={() => setLink(null)} title={t('noise.link.title')} footer={<Button size="sm" onClick={() => setLink(null)}>{t('noise.close')}</Button>}>
          {linkError ? <ErrorBox error={linkError} /> : (
            <>
              <p className="text-xs text-muted">{t('noise.link.help', { when: fmtTime(link.expires_at) })}</p>
              <div className="flex items-center gap-2">
                <input readOnly value={link.url} className="min-w-0 flex-1 px-2.5 py-1.5 bg-background border border-border rounded-lg text-xs font-mono" data-testid="noise-link-url" onFocus={(e) => e.currentTarget.select()} />
                <Button size="sm" onClick={() => { void copyText(link.url).then((ok) => { if (ok) setFlash(t('noise.link.copied')); }); }} leftIcon={<Copy className="w-3.5 h-3.5" aria-hidden="true" />}>{t('noise.link.copy')}</Button>
              </div>
              {!ov.public_url_configured && <Notice tone="warn" size="xs" role="alert">{t('noise.link.noPublicUrl')}</Notice>}
            </>
          )}
        </Modal>
      )}
      {preflight && (
        <Modal open onClose={() => (preflight.stage === 'running' ? undefined : setPreflight(null))} title={t('noise.preflight')}
          footer={preflight.stage === 'options'
            ? <><Button size="sm" onClick={() => setPreflight(null)}>{t('actionLink.cancel')}</Button><Button size="sm" variant="primary" onClick={() => void runPreflight(preflight.policy)}>{t('noise.pf.options.run')}</Button></>
            : <Button size="sm" onClick={() => setPreflight(null)} disabled={preflight.stage === 'running'}>{t('noise.close')}</Button>}>
          {preflight.stage === 'options' && (
            <div className="space-y-3" data-testid="noise-preflight-options">
              <Field label={t('noise.pf.options.borrow')} hint={`${t('noise.pf.options.help')} ${t('noise.pf.options.borrowHint')}`}>
                <Select value={preflight.policy} onChange={(v) => setPreflight({ ...preflight, policy: v })}
                  options={[{ value: '', label: t('noise.pf.options.borrowNone') }, ...(ov.policies || []).filter((p) => !p.installed).map((p) => ({ value: p.name, label: p.name }))]} />
              </Field>
            </div>
          )}
          {preflight.stage === 'running' && <div role="status" aria-label={t('noise.pf.running')} className="space-y-2"><SkeletonLine className="w-1/2" /><SkeletonRows rows={3} cols={1} /><p className="text-xs text-muted">{t('noise.pf.running')}</p></div>}
          {preflight.error && <ErrorBox error={preflight.error} />}
          {preflight.result && (
            <div className="space-y-3" data-testid="noise-preflight-result">
              <Notice tone={preflight.result.ok ? 'ok' : 'danger'} role={preflight.result.ok ? 'status' : 'alert'} className="font-medium">{preflight.result.ok ? t('noise.pf.ok') : t('noise.pf.fail')}</Notice>
              <ul className="space-y-1.5">
                {preflight.result.steps.map((s, i) => (
                  <li key={`${s.key}-${i}`} className="flex items-start gap-2 text-xs">
                    {s.skipped ? <CircleDashed className="w-4 h-4 text-muted shrink-0" aria-hidden="true" /> : s.ok ? (s.warning ? <AlertTriangle className="w-4 h-4 text-warning shrink-0" aria-hidden="true" /> : <CheckCircle2 className="w-4 h-4 text-success shrink-0" aria-hidden="true" />) : <XCircle className="w-4 h-4 text-danger shrink-0" aria-hidden="true" />}
                    <span><span className="font-semibold text-foreground">{t(`noise.pf.${s.key}`)}</span><span className="block text-muted break-words">{s.detail}</span></span>
                  </li>
                ))}
              </ul>
              {preflight.result.member_example && <MetaList layout="grid" items={[{ label: t('noise.pf.memberExample'), value: <span className="font-mono text-xs">{preflight.result.member_example}</span> }]} />}
              {preflight.result.leftover && preflight.result.leftover.length > 0 && (
                <Notice variant="strip" tone="warn">
                  <Notice tone="warn" size="xs" className="font-medium">{t('noise.pf.leftover')}</Notice>
                  <ul className="list-disc pl-5 text-xs">{preflight.result.leftover.map((l) => <li key={l} className="break-all">{l}</li>)}</ul>
                </Notice>
              )}
              <p className="text-xs text-muted">{t('noise.pf.note')}</p>
            </div>
          )}
        </Modal>
      )}
      {dryRun && (
        <Modal open wide onClose={() => setDryRun(null)} title={t('noise.dryRun')} footer={<Button size="sm" onClick={() => setDryRun(null)}>{t('noise.close')}</Button>}>
          {dryRun.running && <div role="status" aria-label={t('noise.dry.running')} className="space-y-2"><SkeletonRows rows={5} cols={5} /><p className="text-xs text-muted">{t('noise.dry.running')}</p></div>}
          {dryRun.error && <ErrorBox error={dryRun.error} />}
          {dryRun.result && <DryRunTable result={dryRun.result} />}
        </Modal>
      )}
    </div>
  );
}

type SummaryMeta = { rule?: number; first?: string; last?: string; pattern?: string; keep?: number };

/** Summary rows ("1 row = N events"): diagnostics of the minutes QubeSight folded in the last 7 days. */
function SummariesTab() {
  const { t } = useI18n();
  // The first 22 rows fit one screen; "All" opens the last 200 (only then the list scrolls inside).
  const [limit, setLimit] = useState(22);
  const { data, error, loading, reload, fetching } = useApi<{ summaries: SummaryRow[] }>(`/api/v1/noise/summaries?limit=${limit}`, 60000);
  const rows = data?.summaries || [];
  const meta = (s: SummaryRow): SummaryMeta => {
    try { return JSON.parse(s.summary || '{}') as SummaryMeta; } catch { return {}; }
  };
  const refreshLabel = t('assurance.common.refresh');
  const columns: Column<SummaryRow>[] = [
    { key: 'ts', header: t('noise.sum.minute'), render: (r) => <span className="whitespace-nowrap tabular-nums">{fmtWallClock(r.sql_timestamp)}</span> },
    { key: 'tuple', header: t('noise.col.tuple'), render: (r) => <span className="font-medium">{tupleLabel({ db_user: r.db_user, client_ip: r.client_ip, source_program: r.source_program })}</span> },
    { key: 'n', header: t('noise.sum.rows'), render: (r) => <span className="whitespace-nowrap tabular-nums">{t('noise.sum.oneRow', { n: fmtNum(r.event_count) })}</span> },
    { key: 'span', header: t('noise.sum.span'), render: (r) => { const m = meta(r); return <span className="text-xs text-muted whitespace-nowrap tabular-nums">{(m.first || '').slice(11, 19)} – {(m.last || '').slice(11, 19)}</span>; } },
    { key: 'pattern', header: t('noise.sum.pattern'), render: (r) => { const m = meta(r); return <span className="text-xs font-mono truncate block max-w-[420px]" title={m.pattern || r.sql_query}>{m.pattern || r.sql_query}</span>; } },
    { key: 'rule', header: t('noise.sum.rule'), render: (r) => <span className="text-xs text-muted tabular-nums">#{meta(r).rule ?? '—'}</span> },
    { key: 'keep', header: t('noise.qs.keep'), render: (r) => <span className="text-xs text-muted whitespace-nowrap">{t('noise.qs.keepLine', { n: meta(r).keep ?? 0 })}</span> },
  ];
  return (
    <section className="bg-surface border border-border rounded-lg" data-testid="noise-summaries">
      <div className="flex items-center justify-between gap-3 px-4 py-2 border-b border-border-strong">
        <h3 className="text-sm font-medium text-foreground flex items-center gap-1.5">{t('noise.tabs.summaries')}<InfoHint text={t('noise.sum.help')} label={t('noise.tabs.summaries')} /></h3>
        <div className="flex items-center gap-2">
          {limit < 200 && rows.length >= limit && <Button size="sm" variant="ghost" onClick={() => setLimit(200)} data-testid="noise-sum-all">{t('noise.sum.all')}</Button>}
          <Button variant="ghost" size="icon-sm" onClick={() => void reload()} disabled={fetching} aria-label={refreshLabel} title={refreshLabel} data-testid="noise-sum-refresh">
            <RefreshCw className={`w-3.5 h-3.5 ${fetching ? 'animate-spin' : ''}`} aria-hidden="true" />
          </Button>
        </div>
      </div>
      {error && <ErrorBox error={error} />}
      {loading && !data ? <div className="p-4"><SkeletonRows rows={8} cols={5} /></div> : (
        <DataTable<SummaryRow> rows={rows} columns={columns} rowKey={(r) => r.log_id} emptyTitle={t('noise.sum.empty')} dense />
      )}
    </section>
  );
}

/** QubeSight ("summarize") and burst detector settings. Only an administrator saves (PUT /api/v1/noise/settings overwrites the stored fields). */
function QSSettingsPanel({ settings, canEdit, onSaved }: { settings: IgnoreSettings; canEdit: boolean; onSaved: () => void }) {
  const { t } = useI18n();
  const [s, setS] = useState<IgnoreSettings>(settings);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState('');
  const [saved, setSaved] = useState(false);
  const put = <K extends keyof IgnoreSettings>(k: K, v: IgnoreSettings[K]) => { setSaved(false); setS((p) => ({ ...p, [k]: v })); };
  const save = async () => {
    setSaving(true);
    setError('');
    const body = {
      qs_disabled: s.qs_disabled, qs_trigger: s.qs_trigger, qs_keep_per_minute: s.qs_keep_per_minute, qs_default_ttl_hours: s.qs_default_ttl_hours,
      qs_auto_ttl_minutes: s.qs_auto_ttl_minutes, qs_quiet_minutes: s.qs_quiet_minutes, burst_disabled: s.burst_disabled, burst_min_per_minute: s.burst_min_per_minute,
      burst_ratio: s.burst_ratio, burst_sustain_minutes: s.burst_sustain_minutes,
    };
    const r = await apiCall<{ settings: IgnoreSettings }>('PUT', '/api/v1/noise/settings', body);
    setSaving(false);
    if (!r.ok) { setError(r.error); return; }
    setSaved(true);
    onSaved();
  };
  return (
    <Card
      variant="setting"
      heading={t('noise.qsSet.title')}
      testId="noise-qs-settings"
      footer={
        <>
          {saved && <Notice tone="ok" size="xs" role="status" testId="noise-qs-saved">{t('noise.settings.saved')}</Notice>}
          {!canEdit && <span className="text-xs text-muted">{t('noise.settings.adminOnly')}</span>}
          <Button variant="primary" size="sm" onClick={() => void save()} loading={saving} disabled={!canEdit} data-testid="noise-qs-save">{t('noise.settings.save')}</Button>
        </>
      }
    >
      {error && <ErrorBox error={error} />}
      <div className="grid gap-4 md:grid-cols-2">
        <div className="space-y-3">
          <div className="flex items-center gap-1.5">
            <Toggle checked={!s.qs_disabled} onChange={(v) => put('qs_disabled', !v)} disabled={!canEdit} label={<span className="font-semibold">{t('noise.qsSet.enabled')}</span>} />
            <InfoHint text={t('noise.qsSet.enabledHelp')} label={t('noise.qsSet.enabled')} />
          </div>
          <Field label={t('noise.qsSet.keep')} hint={t('noise.qsSet.keepHelp')}><NumInput value={s.qs_keep_per_minute} min={1} max={10000} onChange={(v) => put('qs_keep_per_minute', v)} disabled={!canEdit} /></Field>
          <Field label={t('noise.qsSet.ttl')} hint={t('noise.qsSet.ttlHelp')}><NumInput value={s.qs_default_ttl_hours} min={0} max={2160} onChange={(v) => put('qs_default_ttl_hours', v)} disabled={!canEdit} /></Field>
          <Field label={t('noise.qsSet.trigger')} hint={t('noise.qsSet.triggerHelp')}>
            <Select value={s.qs_trigger} onChange={(v) => put('qs_trigger', v as IgnoreSettings['qs_trigger'])} disabled={!canEdit}
              options={[{ value: 'approval', label: t('noise.qs.triggerMode.approval') }, { value: 'auto', label: t('noise.qs.triggerMode.auto') }]} />
          </Field>
          {s.qs_trigger === 'auto' && (
            <div className="grid grid-cols-2 gap-3">
              <Field label={t('noise.qsSet.autoTtl')} hint={t('noise.qsSet.autoTtlHelp')}><NumInput value={s.qs_auto_ttl_minutes} min={5} max={1440} onChange={(v) => put('qs_auto_ttl_minutes', v)} disabled={!canEdit} /></Field>
              <Field label={t('noise.qsSet.quiet')} hint={t('noise.qsSet.quietHelp')}><NumInput value={s.qs_quiet_minutes} min={2} max={240} onChange={(v) => put('qs_quiet_minutes', v)} disabled={!canEdit} /></Field>
            </div>
          )}
        </div>
        <div className="space-y-3">
          <h4 className="text-xs font-semibold text-foreground">{t('noise.burstSet.title')}</h4>
          <div className="flex items-center gap-1.5">
            <Toggle checked={!s.burst_disabled} onChange={(v) => put('burst_disabled', !v)} disabled={!canEdit} label={<span className="font-semibold">{t('noise.burstSet.enabled')}</span>} />
            <InfoHint text={<><p>{t('noise.burstSet.help')}</p><p className="mt-1">{t('noise.burstSet.never')}</p></>} label={t('noise.burstSet.enabled')} />
          </div>
          <div className="grid grid-cols-2 gap-3">
            <Field label={t('noise.burstSet.min')} hint={t('noise.burstSet.minHelp')}><NumInput value={s.burst_min_per_minute} min={60} max={50000000} onChange={(v) => put('burst_min_per_minute', v)} disabled={!canEdit} /></Field>
            <Field label={t('noise.burstSet.ratio')} hint={t('noise.burstSet.ratioHelp')}><NumInput value={s.burst_ratio} min={2} max={10000} onChange={(v) => put('burst_ratio', v)} disabled={!canEdit} /></Field>
            <Field label={t('noise.burstSet.sustain')} hint={t('noise.burstSet.sustainHelp')}><NumInput value={s.burst_sustain_minutes} min={1} max={30} onChange={(v) => put('burst_sustain_minutes', v)} disabled={!canEdit} /></Field>
          </div>
        </div>
      </div>
    </Card>
  );
}

function ApplyModal({ proposal, overview, modeLabel, reasonLabel, onClose, onDone }: {
  proposal: IgnoreProposal; overview: NoiseOverview; modeLabel: (m: string) => string; reasonLabel: (c: string) => string; onClose: () => void; onDone: (msg: string) => void;
}) {
  const { t } = useI18n();
  const set = overview.settings;
  const suggested = (overview.proposal_targets[proposal.id]?.targets || overview.default_targets).filter((x) => overview.targets_available.includes(x));
  const [targets, setTargets] = useState<NoiseTarget[]>(suggested.length ? suggested : overview.default_targets);
  const [mode, setMode] = useState(proposal.mode || set.default_mode);
  const [ttl, setTtl] = useState(set.default_ttl_days);
  const [qsTtl, setQsTtl] = useState(set.qs_default_ttl_hours);
  const [keep, setKeep] = useState(set.qs_keep_per_minute);
  const [note, setNote] = useState('');
  const [ack, setAck] = useState(false);
  // The server may ask for an explicit acknowledgement even when the proposal is not flagged for review (settings changed, or the tuple
  // became incomplete/protected later): HTTP 412 with code ack_required.
  const [serverAck, setServerAck] = useState<string>('');
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  const g = targets.includes('guardium');
  const q = targets.includes('qubesight');
  const info = overview.modes?.find((m) => m.mode === mode);
  const member = settingsMember(proposal.tuple, set);
  const review = proposal.review_required || !!serverAck;
  const hard = proposal.review_reasons.some((r) => HARD_REASONS.includes(r));

  const submit = async () => {
    setBusy(true);
    setErr('');
    const r = await apiCallRaw('POST', `/api/v1/noise/proposals/${proposal.id}/apply`, {
      targets, mode, ttl_days: ttl, qs_ttl_hours: qsTtl, keep_per_minute: keep, note: note.slice(0, NOTE_MAX), acknowledge_review: ack,
    });
    setBusy(false);
    if (!r.ok) {
      const msg = String(r.json?.error || r.json?.message || `HTTP ${r.status}`);
      if (r.status === 412 && r.json?.code === 'ack_required') { setServerAck(msg); return; }
      setErr(msg);
      return;
    }
    const warn = r.json?.warning ? ` ${String(r.json.warning)}` : '';
    onDone(t(g && q ? 'noise.apply.doneBoth' : g ? 'noise.apply.done' : 'noise.apply.doneQs', { tuple: tupleLabel(proposal.tuple) }) + warn);
  };

  return (
    <Modal open wide onClose={busy ? () => undefined : onClose} title={t('noise.apply.title')}
      footer={<><Button size="sm" onClick={onClose} disabled={busy}>{t('actionLink.cancel')}</Button><Button size="sm" variant="primary" onClick={() => void submit()} loading={busy} disabled={hard || (review && !ack) || targets.length === 0} data-testid="noise-apply-confirm">{t(g ? 'noise.apply.confirm' : 'noise.apply.confirmQs')}</Button></>}>
      <div data-testid="noise-apply-modal" className="space-y-3">
        <div className="rounded-lg bg-surface-2/50 px-3 py-2">
          <div className="font-semibold text-sm text-foreground">{tupleLabel(proposal.tuple)}</div>
          {overview.guardium_available && <div className="text-xs text-muted break-all">{member}</div>}
        </div>
        <Field label={t('noise.apply.targets')}><TargetChooser available={overview.targets_available} value={targets} onChange={setTargets} disabled={busy} /></Field>
        {review && (
          <div data-keep-visible data-testid="noise-apply-review">
            <Notice variant="strip" tone={hard ? 'danger' : 'warn'} className="text-xs space-y-2">
              <Notice tone="warn" size="xs" className="font-medium">{t('noise.apply.reviewTitle')}</Notice>
              <ReasonPills reasons={proposal.review_reasons} label={reasonLabel} />
              {serverAck && <p className="text-foreground break-words" data-testid="noise-apply-serverack">{t('noise.apply.ackServer')} {serverAck}</p>}
              <p className="text-foreground">{t('noise.apply.reviewHelp')}</p>
              {!hard && (
                <label className="flex items-start gap-2 cursor-pointer"><input type="checkbox" checked={ack} onChange={(e) => setAck(e.target.checked)} className="mt-0.5" data-testid="noise-apply-ack" /><span>{t('noise.apply.ack')}</span></label>
              )}
              {hard && <Notice tone="danger" size="xs" role="alert" className="font-medium">{t('noise.apply.hard')}</Notice>}
            </Notice>
          </div>
        )}
        <div className="grid gap-3 md:grid-cols-2">
          {g && (
            <div className="space-y-3 rounded-lg border border-border p-3">
              <div className="text-xs font-semibold text-foreground">{t('noise.target.guardium')}</div>
              <Field label={t('noise.apply.level')}>
                <Select value={mode} onChange={setMode} options={(overview.modes || []).map((m) => ({ value: m.mode, label: `${modeLabel(m.mode)} — ${m.action}` }))} />
              </Field>
              <Field label={t('noise.apply.duration')}>
                <Select value={String(ttl)} onChange={(v) => setTtl(Number(v))} options={TTL_CHOICES.map((d) => ({ value: String(d), label: d === 0 ? t('actionLink.durForever') : t('actionLink.durDays', { n: d }) }))} />
              </Field>
              <ol className="list-decimal pl-5 space-y-0.5 text-xs text-muted">
                <li>{t('actionLink.step1', { member, group: info?.group || '' })}</li>
                <li>{t('actionLink.step2', { policy: set.policy_name, action: info?.action || '' })}</li>
                <li>{t('actionLink.step3')}</li>
              </ol>
            </div>
          )}
          {q && (
            <div className="space-y-3 rounded-lg border border-border p-3">
              <div className="text-xs font-semibold text-foreground">{t('noise.target.qubesight')}</div>
              <Field label={t('noise.qsSet.keep')} hint={t('noise.qsSet.keepHelp')}><NumInput value={keep} min={1} max={10000} onChange={setKeep} /></Field>
              <Field label={t('noise.apply.qsDuration')}>
                <Select value={String(qsTtl)} onChange={(v) => setQsTtl(Number(v))} options={[...new Set([...QS_TTL_CHOICES, set.qs_default_ttl_hours])].map((h) => ({ value: String(h), label: h === 0 ? t('actionLink.durForever') : t('noise.apply.hours', { n: h }) }))} />
              </Field>
              <p className="text-xs text-muted">{t('noise.apply.qsWill', { n: keep })}</p>
            </div>
          )}
        </div>
        <Field label={t('noise.apply.note')}><Textarea value={note} onChange={(v) => setNote(v.slice(0, NOTE_MAX))} rows={2} /></Field>
        {err && <ErrorBox error={err} />}
      </div>
    </Modal>
  );
}

function EndQSModal({ rule, onClose, onDone }: { rule: QSRule; onClose: () => void; onDone: (msg: string) => void }) {
  const { t } = useI18n();
  const [note, setNote] = useState('');
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  const submit = async () => {
    setBusy(true);
    setErr('');
    const r = await apiCall('POST', `/api/v1/noise/qs-rules/${rule.id}/end`, { note: note.slice(0, NOTE_MAX) });
    setBusy(false);
    if (!r.ok) { setErr(r.error); return; }
    onDone(t('noise.qs.endDone', { tuple: tupleLabel(rule.tuple) }));
  };
  return (
    <Modal open onClose={busy ? () => undefined : onClose} title={t('noise.qs.endTitle')}
      footer={<><Button size="sm" onClick={onClose} disabled={busy}>{t('actionLink.cancel')}</Button><Button size="sm" variant="primary" onClick={() => void submit()} loading={busy} data-testid="noise-qs-end-confirm">{t('noise.qs.end')}</Button></>}>
      <div className="space-y-3" data-testid="noise-qs-end-modal">
        <p className="text-xs text-muted">{t('noise.qs.endHelp', { tuple: tupleLabel(rule.tuple) })}</p>
        <Field label={t('noise.apply.note')}><Textarea value={note} onChange={(v) => setNote(v.slice(0, NOTE_MAX))} rows={2} /></Field>
        {err && <ErrorBox error={err} />}
      </div>
    </Modal>
  );
}

function ManualModal({ overview, onClose, onDone }: { overview: NoiseOverview; onClose: () => void; onDone: (msg: string) => void }) {
  const { t } = useI18n();
  const set = overview.settings;
  const [tp, setTp] = useState<IgnoreTuple>({ db_user: '', source_program: '', client_ip: '', server_ip: '', service_name: '' });
  const [targets, setTargets] = useState<NoiseTarget[]>(overview.targets_available.includes('qubesight') ? ['qubesight'] : overview.default_targets);
  const [sample, setSample] = useState('');
  const [keep, setKeep] = useState(set.qs_keep_per_minute);
  const [qsTtl, setQsTtl] = useState(set.qs_default_ttl_hours);
  const [ack, setAck] = useState(false);
  const [needAck, setNeedAck] = useState('');
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  const member = useMemo(() => settingsMember(tp, set), [tp, set]);
  const g = targets.includes('guardium');
  const f = (k: keyof IgnoreTuple, label: string, hint?: string) => (
    <Field label={label} hint={hint}><TextInput value={tp[k] || ''} onChange={(e) => setTp((p) => ({ ...p, [k]: e.target.value }))} /></Field>
  );
  const submit = async () => {
    setBusy(true);
    setErr('');
    const r = await apiCallRaw('POST', '/api/v1/noise/manual', { tuple: tp, targets, sql_sample: sample, keep_per_minute: keep, qs_ttl_hours: qsTtl, acknowledge_review: ack });
    setBusy(false);
    if (!r.ok) {
      const msg = String(r.json?.error || r.json?.message || `HTTP ${r.status}`);
      if (r.status === 412 && r.json?.code === 'ack_required') { setNeedAck(msg); return; }
      setErr(msg);
      return;
    }
    onDone(t('noise.manual.done', { tuple: tupleLabel(tp) }));
  };
  return (
    <Modal open wide onClose={busy ? () => undefined : onClose} title={t('noise.manual.title')}
      footer={<><Button size="sm" onClick={onClose} disabled={busy}>{t('actionLink.cancel')}</Button><Button size="sm" variant="primary" onClick={() => void submit()} loading={busy} disabled={!tp.db_user.trim() || targets.length === 0 || (!!needAck && !ack)} data-testid="noise-manual-submit">{t('noise.manual.create')}</Button></>}>
      <div className="space-y-3" data-testid="noise-manual-modal">
        <Field label={t('noise.apply.targets')} hint={t('noise.manual.help')}><TargetChooser available={overview.targets_available} value={targets} onChange={setTargets} disabled={busy} /></Field>
        <div className="grid grid-cols-2 lg:grid-cols-3 gap-3">
          {f('db_user', t('actionLink.dbUser'))}
          {f('client_ip', t('actionLink.clientIp'))}
          {f('source_program', t('actionLink.sourceProgram'))}
          {f('server_ip', t('actionLink.serverIp'), t('noise.manual.optional'))}
          {f('service_name', t('actionLink.serviceName'), t('noise.manual.optional'))}
        </div>
        {g && <MetaList layout="grid" items={[{ label: t('noise.manual.member'), value: <span className="font-mono text-xs break-all">{member}</span> }]} />}
        {targets.includes('qubesight') && (
          <div className="grid gap-3 md:grid-cols-3">
            <div className="md:col-span-3"><Field label={t('noise.manual.sqlSample')} hint={t('noise.manual.sqlSampleHelp')}><Textarea value={sample} onChange={setSample} rows={2} /></Field></div>
            <Field label={t('noise.qsSet.keep')}><NumInput value={keep} min={1} max={10000} onChange={setKeep} /></Field>
            <Field label={t('noise.apply.qsDuration')}>
              <Select value={String(qsTtl)} onChange={(v) => setQsTtl(Number(v))} options={[...new Set([...QS_TTL_CHOICES, set.qs_default_ttl_hours])].map((h) => ({ value: String(h), label: h === 0 ? t('actionLink.durForever') : t('noise.apply.hours', { n: h }) }))} />
            </Field>
          </div>
        )}
        {tp.db_user.trim() && isIncompleteTuple(tp) && <Notice tone="warn" size="xs" role="alert" testId="noise-manual-incomplete">{t('noise.manual.incompleteHint')}</Notice>}
        {needAck && (
          <Notice variant="strip" tone="warn" className="text-xs space-y-2">
            <p className="text-foreground break-words">{needAck}</p>
            <label className="flex items-start gap-2 cursor-pointer"><input type="checkbox" checked={ack} onChange={(e) => setAck(e.target.checked)} className="mt-0.5" data-testid="noise-manual-ack" /><span>{t('noise.apply.ack')}</span></label>
          </Notice>
        )}
        {err && <ErrorBox error={err} />}
      </div>
    </Modal>
  );
}

function DryRunTable({ result }: { result: DryRunResult }) {
  const { t } = useI18n();
  const disks = (result.disks || []).filter((d) => d.var_percent !== undefined);
  const columns: Column<DryRunResult['tuples'][number]>[] = [
    { key: 'tuple', header: t('noise.col.tuple'), render: (r) => <span className="font-medium">{tupleLabel(r)}</span> },
    { key: 'rate', header: t('noise.dry.rate'), render: (r) => <span className="tabular-nums">{fmtNum(Math.round(r.recent_per_hour))} <span className="text-muted">/ {r.window_hours} h</span></span> },
    { key: 'base', header: t('noise.dry.base'), render: (r) => r.new_tuple ? <span className="text-muted">{t('noise.newTuple')}</span> : <span className="tabular-nums">{fmtNum(Math.round(r.baseline_avg_per_active_hour))} <span className="text-muted">({t('noise.dry.peak')} {fmtNum(Math.round(r.baseline_peak_per_hour))})</span></span> },
    { key: 'ratio', header: t('noise.dry.ratio'), render: (r) => r.new_tuple ? '∞' : `${fmtFixed(r.ratio, 1)}×` },
    { key: 'share', header: t('noise.dry.share'), render: (r) => fmtPct(r.share_percent, 1) },
    {
      key: 'sec', header: t('noise.col.signals'),
      render: (r) => (
        <span className="inline-flex flex-wrap gap-1">
          {r.violations > 0 && <StatusBadge tone="warn" label={t('noise.violations', { n: r.violations })} />}
          {r.failed_logins > 0 && <StatusBadge tone="warn" label={t('noise.failedLogins', { n: r.failed_logins })} />}
        </span>
      ),
    },
    {
      key: 'verdict', header: t('noise.dry.verdict'),
      render: (r) => r.excessive
        ? <StatusBadge tone={r.review.length || r.hard.length ? 'warn' : 'danger'} label={r.review.length || r.hard.length ? t('noise.dry.excessiveReview') : t('noise.dry.excessive')} />
        : <span className="text-xs text-muted">{r.why_not}</span>,
    },
  ];
  return (
    <div className="space-y-3" data-testid="noise-dryrun-result">
      <p className="text-xs text-muted">{t('noise.dry.help', { n: result.excessive })}</p>
      {result.data_seen === false && (
        <Notice tone="warn" size="xs" role="alert" testId="noise-dryrun-stale">{t('noise.dry.noFreshData', { lag: result.lag_minutes !== undefined && result.lag_minutes >= 0 ? result.lag_minutes : '—' })}</Notice>
      )}
      {disks.length > 0 && (
        <div className="space-y-1">
          <p className="text-xs font-medium text-muted">{t('noise.dry.disks')}</p>
          <MetaList
            items={disks.map((d) => ({
              label: d.host,
              value: <span className="tabular-nums">{fmtPct(Math.round(d.var_percent || 0), 0)}{d.var_growth_points_24h !== undefined ? ` (${d.var_growth_points_24h > 0 ? '+' : ''}${Math.round(d.var_growth_points_24h)})` : ''}</span>,
            }))}
          />
        </div>
      )}
      <DataTable rows={result.tuples} columns={columns} emptyTitle={t('noise.dry.empty')} rowKey={(r, i) => `${r.db_user}|${r.client_ip}|${r.source_program}|${i}`} dense />
    </div>
  );
}

function DeclineModal({ proposal, defaultDays, onClose, onDone }: { proposal: IgnoreProposal; defaultDays: number; onClose: () => void; onDone: (msg: string) => void }) {
  const { t } = useI18n();
  const [days, setDays] = useState(defaultDays);
  const [note, setNote] = useState('');
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  const submit = async () => {
    setBusy(true);
    setErr('');
    const r = await apiCall('POST', `/api/v1/noise/proposals/${proposal.id}/decline`, { snooze_days: days, note: note.slice(0, NOTE_MAX) });
    setBusy(false);
    if (!r.ok) { setErr(r.error); return; }
    onDone(t('noise.decline.done', { tuple: tupleLabel(proposal.tuple), days }));
  };
  return (
    <Modal open onClose={busy ? () => undefined : onClose} title={t('noise.decline.title')}
      footer={<><Button size="sm" onClick={onClose} disabled={busy}>{t('actionLink.cancel')}</Button><Button size="sm" variant="primary" onClick={() => void submit()} loading={busy}>{t('noise.decline.confirm')}</Button></>}>
      <div className="space-y-3" data-testid="noise-decline-modal">
        <p className="text-xs text-muted">{t('noise.decline.help', { tuple: tupleLabel(proposal.tuple) })}</p>
        <Field label={t('noise.decline.snooze')}><Select value={String(days)} onChange={(v) => setDays(Number(v))} options={[1, 3, 7, 14, 30, 90].map((d) => ({ value: String(d), label: t('actionLink.durDays', { n: d }) }))} /></Field>
        <Field label={t('noise.apply.note')}><Textarea value={note} onChange={(v) => setNote(v.slice(0, NOTE_MAX))} rows={2} /></Field>
        {err && <ErrorBox error={err} />}
      </div>
    </Modal>
  );
}

function RevertModal({ rule, onClose, onDone }: { rule: IgnoreRule; onClose: () => void; onDone: (msg: string) => void }) {
  const { t } = useI18n();
  const [note, setNote] = useState('');
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  const submit = async () => {
    setBusy(true);
    setErr('');
    const r = await apiCall('POST', `/api/v1/guardium/ignore/rules/${rule.id}/revert`, { note: note.slice(0, NOTE_MAX) });
    setBusy(false);
    if (!r.ok) { setErr(r.error); return; }
    onDone(t('noise.revertDone', { tuple: tupleLabel(rule.tuple) }));
  };
  return (
    <Modal open onClose={busy ? () => undefined : onClose} title={t('noise.revertTitle')}
      footer={<><Button size="sm" onClick={onClose} disabled={busy}>{t('actionLink.cancel')}</Button><Button size="sm" variant="primary" onClick={() => void submit()} loading={busy}>{t('noise.revert')}</Button></>}>
      <div className="space-y-3" data-testid="noise-revert-modal">
        <p className="text-xs text-muted">{t('noise.revertHelp', { tuple: tupleLabel(rule.tuple), policy: rule.policy_name })}</p>
        <Field label={t('noise.apply.note')}><Textarea value={note} onChange={(v) => setNote(v.slice(0, NOTE_MAX))} rows={2} /></Field>
        {err && <ErrorBox error={err} />}
      </div>
    </Modal>
  );
}
