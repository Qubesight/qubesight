// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import Link from 'next/link';
import { useAuth } from '@/lib/auth';
import React, { useState, useEffect, useCallback, useRef } from 'react';
import { ShieldCheck, CheckCircle2, FileUp, RefreshCw, Copy, Check, Cloud, Send } from 'lucide-react';
import { Btn, Field, TextInput } from '@/components/assurance/shared';
import { Card, CardHeader } from '@/components/ui/Card';
import { Kpi, KpiRow } from '@/components/ui/Kpi';
import MetaList from '@/components/ui/MetaList';
import Notice, { type NoticeTone } from '@/components/ui/Notice';
import StatusBadge, { type BadgeTone } from '@/components/ui/StatusBadge';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import Toolbar from '@/components/ui/Toolbar';
import DataTable, { type Column } from '@/components/ui/DataTable';
import { SkeletonLine } from '@/components/ui/Skeleton';
import { useI18n } from '@/i18n';
import { fetchWithRetry } from '@/lib/api';
import { fmtDate, fmtDateTime, fmtFixed } from '@/lib/format';
import { isUnsetTimestamp } from '@/lib/units';
import { useCopyText } from '@/lib/useCopyText';
import { localizeApiBody, apiErrorText, apiMessageText } from '@/lib/apiError';
import EditionComparison from '@/components/edition/EditionComparison';
import { BuildBadge, EndWarningsCard, EnterpriseGainCard, SourceBuildCard, useBuildInfo } from '@/components/edition/CommunityCards';
import { useCapabilities } from '@/lib/capabilities';
import { useSubTab } from '@/components/shell/SubTabs';
import InfoHint from '@/components/ui/InfoHint';

/** Sentence to show for a server error body (JSON text): the localized message first, then error/detail; raw JSON is never shown. */
function licenseErrText(raw: string | null | undefined): string {
  const text = (raw || '').trim();
  if (!text) return '';
  try {
    const parsed: unknown = JSON.parse(text);
    return apiMessageText(parsed) || apiErrorText(text);
  } catch {
    return text;
  }
}

const errMessage = (err: unknown): string => (err instanceof Error ? err.message : '');

interface LicenseStatus {
  valid: boolean;
  active: boolean;
  license_id?: string;
  customer_id?: string;
  edition?: string;
  provider?: string;
  offer_type?: string;
  subscription_id?: string;
  plan_id?: string;
  issued_at?: string;
  not_before?: string;
  expires_at?: string;
  days_remaining?: number;
  is_expired?: boolean;
  in_grace_period?: boolean;
  deployment_id?: string;
  node_bindings?: string[];
  max_monitored_databases: number;
  current_monitored_databases: number;
  entitlements?: string[];
  undelivered_metering_records?: number;
  message?: string;
  /** Machine-readable form of the server message (community | active | grace | expired | ...); older servers send only `message`. */
  message_code?: string;
  over_entitlement?: { current: number; max: number; provider: string; plan_id?: string; since?: string; simulated?: boolean } | null;
  grace_period_days?: number;
  /** Window (days) in which current_monitored_databases is counted. */
  monitored_window_days?: number;
  /** Last successful cloud marketplace entitlement check. */
  verified_at?: string;
  /** Marketplace entitlement check (marketplace installs only). */
  marketplace?: MarketplaceCheck;
  /** Marketplace trial; active=false once it has ended. */
  trial?: { active: boolean; started_at?: string; ends_at: string; days_left: number; source: string } | null;
}

interface MarketplaceCheck {
  provider: string;
  product_sku?: string;
  entitlement?: string;
  last_attempt_at?: string;
  last_success_at?: string;
  last_error?: string;
  definitive_denial: boolean;
  entitled_databases: number;
  checked_out: number;
  over_entitlement: boolean;
  enterprise_until?: string;
}

interface LicenseAuditEntry {
  id: string;
  license_id: string;
  action: string;
  actor: string;
  details: string;
  created_at: string;
}

type MarketProvider = 'aws_marketplace' | 'azure_marketplace' | 'gcp_marketplace';
const MARKET_PROVIDERS: MarketProvider[] = ['aws_marketplace', 'azure_marketplace', 'gcp_marketplace'];

export default function LicenseView() {
  const { t, locale } = useI18n();
  const copyText = useCopyText();
  const [status, setStatus] = useState<LicenseStatus | null>(null);
  const [auditLogs, setAuditLogs] = useState<LicenseAuditEntry[]>([]);
  const [loading, setLoading] = useState(true);
  const [uploading, setUploading] = useState(false);
  const [flushingMetering, setFlushingMetering] = useState(false);
  // Only the offline .lic mode is offered: the server has no production marketplace activation adapter, so the marketplace form below
  // stays unreachable until one exists (its handler is kept so the activation endpoint keeps a client).
  const [activeTab] = useState<'offline' | 'marketplace'>('offline');
  const [sub, setSub] = useSubTab(['overview', 'editions', 'audit'], 'overview');

  const [tokenInput, setTokenInput] = useState('');
  const [selectedFile, setSelectedFile] = useState<File | null>(null);

  const [marketProvider, setMarketProvider] = useState<MarketProvider>('aws_marketplace');
  const [marketSubId, setMarketSubId] = useState('');
  const [marketPlanId, setMarketPlanId] = useState('');

  const { user: currentUser } = useAuth();
  const buildInfo = useBuildInfo();
  const { capabilities: caps } = useCapabilities();
  const [errorMsg, setErrorMsg] = useState<string | null>(null);
  const [successMsg, setSuccessMsg] = useState<string | null>(null);
  // A licence smaller than the current usage is accepted with a warning: the result line then says so in the warning tone.
  const [successWarn, setSuccessWarn] = useState(false);
  const [copiedId, setCopiedId] = useState(false);
  const fileInputRef = useRef<HTMLInputElement | null>(null);

  const fetchData = useCallback(async () => {
    try {
      const [licRes, auditRes] = await Promise.all([
        fetch('/api/v1/license', { signal: AbortSignal.timeout(10000) }),
        fetch('/api/v1/license/audit', { signal: AbortSignal.timeout(10000) }),
      ]);
      if (licRes.ok) setStatus(localizeApiBody(await licRes.json()));
      if (auditRes.ok) {
        const auditData = localizeApiBody(await auditRes.json());
        setAuditLogs(Array.isArray(auditData) ? auditData : []);
      }
    } catch {
      // The status area shows its own "could not load" state; nothing else to do here.
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    fetchData();
  }, [fetchData]);

  const handleFileChange = (e: React.ChangeEvent<HTMLInputElement>) => {
    if (e.target.files && e.target.files[0]) {
      setSelectedFile(e.target.files[0]);
      setErrorMsg(null);
    }
  };

  const handleDrop = (e: React.DragEvent<HTMLElement>) => {
    e.preventDefault();
    if (e.dataTransfer.files && e.dataTransfer.files[0]) {
      setSelectedFile(e.dataTransfer.files[0]);
      setErrorMsg(null);
    }
  };

  const announceActivated = (data: LicenseStatus) => {
    const o = data.over_entitlement;
    if (o && o.current > o.max) {
      setSuccessWarn(true);
      setSuccessMsg(t('licenseX.uploadAcceptedOver', { c: o.current, m: o.max }));
    } else {
      setSuccessWarn(false);
      setSuccessMsg(t('license.uploadSuccess'));
    }
  };

  const handleOfflineUpload = async (e?: { preventDefault: () => void }) => {
    e?.preventDefault();
    setErrorMsg(null);
    setSuccessMsg(null);

    if (!selectedFile && !tokenInput.trim()) {
      setErrorMsg(t('licenseX.offlineRequired'));
      return;
    }

    setUploading(true);
    try {
      let result;
      if (selectedFile) {
        const formData = new FormData();
        formData.append('license', selectedFile);
        result = await fetchWithRetry('/api/v1/license', {
          method: 'POST',
          body: formData,
        });
      } else {
        result = await fetchWithRetry('/api/v1/license', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ token: tokenInput.trim() }),
        });
      }

      const data = result.data as LicenseStatus & { message?: string; error?: string } | null;
      if (!result.ok || !data) {
        throw new Error(licenseErrText(result.error) || data?.message || data?.error || t('licenseX.offlineValidateFail'));
      }

      setStatus(data);
      announceActivated(data);
      setTokenInput('');
      setSelectedFile(null);
      if (fileInputRef.current) fileInputRef.current.value = '';
      fetchData();
    } catch (err: unknown) {
      setErrorMsg(errMessage(err) || t('licenseX.offlineUnexpectedError'));
    } finally {
      setUploading(false);
    }
  };

  const handleMarketplaceSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    setErrorMsg(null);
    setSuccessMsg(null);

    if (!marketSubId.trim() || !marketPlanId.trim()) {
      setErrorMsg(t('licenseX.marketRequired'));
      return;
    }

    setUploading(true);
    try {
      const result = await fetchWithRetry('/api/v1/license/marketplace', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          provider: marketProvider,
          subscription_id: marketSubId.trim(),
          plan_id: marketPlanId.trim(),
        }),
      });

      const data = result.data as LicenseStatus & { message?: string; error?: string } | null;
      if (!result.ok || !data) {
        throw new Error(licenseErrText(result.error) || data?.message || data?.error || t('licenseX.marketValidateFail'));
      }

      setStatus(data);
      announceActivated(data);
      setMarketSubId('');
      setMarketPlanId('');
      fetchData();
    } catch (err: unknown) {
      setErrorMsg(errMessage(err) || t('licenseX.marketUnexpectedError'));
    } finally {
      setUploading(false);
    }
  };

  const [checkingMarket, setCheckingMarket] = useState(false);
  // Re-checks the marketplace entitlement now. Whatever the result, log ingestion is not affected; the screen only shows the state.
  const handleMarketCheck = async () => {
    setCheckingMarket(true);
    setErrorMsg(null);
    setSuccessMsg(null);
    try {
      const result = await fetchWithRetry('/api/v1/license/marketplace/refresh', { method: 'POST' });
      if (!result.ok) {
        const data = result.data as { message?: string; error?: string } | null;
        throw new Error(licenseErrText(result.error) || data?.message || data?.error || t('licenseX.mp.checkFail'));
      }
      fetchData();
    } catch (err: unknown) {
      setErrorMsg(errMessage(err) || t('licenseX.mp.checkFail'));
    } finally {
      setCheckingMarket(false);
    }
  };

  const handleFlushMetering = async () => {
    setFlushingMetering(true);
    setErrorMsg(null);
    setSuccessMsg(null);
    try {
      const result = await fetchWithRetry('/api/v1/license/metering/flush', { method: 'POST' });
      const data = result.data as { message?: string; error?: string } | null;
      if (!result.ok) {
        throw new Error(licenseErrText(result.error) || data?.message || data?.error || t('licenseX.meteringFlushFail'));
      }
      setSuccessWarn(false);
      setSuccessMsg(t('license.flushSuccess'));
      fetchData();
    } catch (err: unknown) {
      setErrorMsg(errMessage(err) || t('licenseX.meteringFlushUnexpected'));
    } finally {
      setFlushingMetering(false);
    }
  };

  const copyLicenseId = async () => {
    if (status?.license_id) {
      if (!(await copyText(status.license_id))) return;
      setCopiedId(true);
      setTimeout(() => setCopiedId(false), 2000);
    }
  };

  const getProviderLabel = (prov?: string) => {
    switch (prov) {
      case 'aws_marketplace':
        return t('license.awsMarketplace');
      case 'azure_marketplace':
        return t('license.azureMarketplace');
      case 'gcp_marketplace':
        return t('license.gcpMarketplace');
      case 'offline_file':
      default:
        return t('license.offlineFile');
    }
  };

  const getOfferLabel = (offer?: string) => {
    switch (offer) {
      case 'byol':
        return t('license.byolOffer');
      case 'metered':
        return t('license.meteredOffer');
      case 'trial':
        return t('licenseX.trialOffer');
      case 'contract':
      default:
        return t('license.contractOffer');
    }
  };

  // Translated name when the dictionary has one, else the raw value (an unknown entitlement or action id must not break the screen).
  const tOr = (key: string, raw: string, params?: Record<string, string | number>) => {
    const s = t(key, params);
    return s === key ? raw : s;
  };
  // Readable provider name for messages ({p}): the marketplace check's provider when present, else the licence's.
  const providerName = (p?: string) =>
    p?.startsWith('azure') ? t('license.azureMarketplace') : p?.startsWith('aws') ? t('license.awsMarketplace') : p?.startsWith('gcp') ? t('license.gcpMarketplace') : t('licenseX.mp.cloudGeneric');
  const statusMessage = status?.message_code
    ? tOr(`licenseX.msg.${status.message_code}`, status.message || '', {
        n: status.grace_period_days ?? 0,
        d: status.days_remaining ?? 0,
        c: status.over_entitlement?.current ?? status.current_monitored_databases ?? 0,
        m: status.over_entitlement?.max ?? status.max_monitored_databases ?? 0,
        p: providerName(status.marketplace?.provider || status.provider),
        e: status.trial?.ends_at ? fmtDate(status.trial.ends_at) : '—',
      })
    : status?.message;
  const mpAzure = !!status?.marketplace?.provider?.startsWith('azure');

  // Audit details are written in English by the server: known patterns are translated, unknown text stays raw.
  const DETAIL_PATTERNS: [RegExp, string, string[]][] = [
    [/^Activated via REST API$/, 'restActivated', []],
    [/^Validation failed: ([\s\S]*)$/, 'validationFailed', ['error']],
    [/^Active database count \((\d+)\) exceeds license limit \((\d+)\)$/, 'overLimit', ['count', 'limit']],
    [/^Activated edition=(\S+) for customer=(.*) \(limit: (-?\d+) DBs\)$/, 'activatedEdition', ['edition', 'customer', 'limit']],
    [/^Marketplace subscription validation failed \(([^)]+)\): ([\s\S]*)$/, 'marketplaceFailed', ['provider', 'error']],
    [/^Active database count \((\d+)\) exceeds marketplace plan limit \((\d+)\)$/, 'overPlanLimit', ['count', 'limit']],
    [/^Activated (\S+) subscription (\S+) \(plan: (.*), offer: (.*)\)$/, 'activatedSubscription', ['provider', 'id', 'plan', 'offer']],
  ];
  const licenseDetail = (raw: string) => {
    for (const [re, key, names] of DETAIL_PATTERNS) {
      const m = re.exec(raw || '');
      if (m) return tOr(`licenseX.detail.${key}`, raw, Object.fromEntries(names.map((n, i) => [n, m[i + 1]])));
    }
    return raw;
  };

  // Effective limit: with an over-entitlement the server's limit (possibly lowered by a test setting); count, usage and warning share it.
  const over = status?.over_entitlement && status.over_entitlement.current > status.over_entitlement.max ? status.over_entitlement : null;
  const effectiveMax = over ? over.max : status?.max_monitored_databases ?? 0;
  const isUnconstrained = !status || effectiveMax <= 0;
  // Real ratio (above 100 % when over the limit).
  const usagePercent = !isUnconstrained && status ? Math.round((status.current_monitored_databases / effectiveMax) * 100) : 0;
  const usageTone = over || usagePercent >= 90 ? 'danger' : usagePercent >= 70 ? 'warning' : 'default';

  const isCloudMarketplace = status?.provider && status.provider !== 'offline_file' && status.provider !== 'offline';
  // Provider shown: without a licence file (Community, trial) on a marketplace install the marketplace's name; "Offline licence file /
  // BYOL" only with a real file or without a marketplace. Metering looks at the licence's own provider (isCloudMarketplace).
  const trialMarket = status?.trial?.source === 'azure-marketplace' ? 'azure_marketplace' : status?.trial?.source === 'aws-marketplace' ? 'aws_marketplace' : undefined;
  const noLicenseFile = !status?.license_id || status?.provider === 'trial';
  // Without a marketplace check (e.g. no License Manager product on AWS) the trial's source is the fallback hint: the install comes
  // from a marketplace image even when the trial has ended.
  const marketHint = status?.marketplace?.provider || trialMarket;
  const shownProvider =
    status?.provider === 'trial'
      ? marketHint || status?.provider
      : noLicenseFile && marketHint
        ? marketHint
        : status?.provider;
  // Offer: no "BYOL" on a marketplace install without a licence file (a trial shows as "Trial").
  const shownOffer = status?.provider === 'trial' ? 'trial' : noLicenseFile && marketHint ? undefined : status?.offer_type;

  const isReadOnly = currentUser !== null && currentUser.role !== 'admin';
  const pct = (n: number) => (locale === 'tr' ? `%${n}` : `${n}%`);

  const licenceBadge = (() => {
    if (!status) return null;
    if (status.active) return <StatusBadge tone="ok" label={t('license.active')} testId="license-state" />;
    // No commercial licence: the product runs as Community Edition; that is not an error or an "invalid licence".
    if (status.edition === 'community') return <StatusBadge tone="info" label={t('licenseX.badgeCommunity')} testId="license-state" />;
    const code = status.message_code;
    if (code === 'expired' || code === 'marketplace_ended') return <StatusBadge tone="danger" label={t('license.expired')} testId="license-state" />;
    if (code === 'grace') return <StatusBadge tone="warn" label={t('license.inGrace')} testId="license-state" />;
    return <StatusBadge tone="warn" label={t('license.inactive')} testId="license-state" />;
  })();

  const editionLabel = (e?: string) => {
    const v = (e || 'community').toLowerCase();
    if (v === 'community') return t('edition.colCommunity');
    if (v === 'enterprise') return t('edition.colEnterprise');
    return e;
  };

  const messageTone: NoticeTone = over
    ? 'danger'
    : status?.message_code === 'active'
      ? 'ok'
      : status?.message_code === 'community' || !status?.message_code
        ? 'info'
        : 'warn';

  const marketBadge = (() => {
    const mp = status?.marketplace;
    if (!mp) return null;
    let tone: BadgeTone = 'neutral';
    let label = t('licenseX.mp.pending');
    if (mp.last_error) {
      tone = mp.definitive_denial ? 'danger' : 'warn';
      label = mp.definitive_denial ? (mpAzure ? t('licenseX.mp.azDenied') : t('licenseX.mp.denied')) : t('licenseX.mp.unreachable');
    } else if (mp.last_success_at) {
      tone = 'ok';
      label = t('licenseX.mp.verified');
    }
    return <StatusBadge tone={tone} label={label} testId="license-marketplace-state" />;
  })();

  const bindings = status?.node_bindings && status.node_bindings.length > 0 && status.node_bindings[0] !== '*' ? status.node_bindings : null;
  const queued = status?.undelivered_metering_records ?? 0;

  const auditColumns: Column<LicenseAuditEntry>[] = [
    { key: 'date', header: t('license.date'), className: 'whitespace-nowrap tabular-nums', render: (l) => fmtDateTime(l.created_at) },
    {
      key: 'action',
      header: t('license.action'),
      render: (l) => <StatusBadge tone={l.action === 'activate' ? 'ok' : l.action === 'reject' ? 'danger' : 'info'} label={tOr(`licenseX.action.${l.action}`, l.action)} />,
    },
    { key: 'actor', header: t('license.actor'), className: 'whitespace-nowrap', render: (l) => l.actor || t('licenseX.systemActor') },
    { key: 'license', header: t('license.licenseId'), className: 'whitespace-nowrap', render: (l) => <span className="font-mono text-xs text-muted">{l.license_id || '—'}</span> },
    { key: 'details', header: t('license.details'), render: (l) => <span className="break-words" title={l.details}>{licenseDetail(l.details)}</span> },
  ];

  return (
    <div className="p-5 space-y-4 w-full min-w-0" data-testid="license-view">
      <Toolbar
        segmented={
          <SegmentedFilter
            label={t('license.status')}
            value={sub}
            onChange={setSub}
            testId="license-subtabs"
            options={[
              { id: 'overview', label: t('licenseX.sub.overview'), testId: 'subtab-overview' },
              { id: 'editions', label: t('edition.compareTitle'), testId: 'subtab-editions' },
              { id: 'audit', label: t('license.auditHistory'), testId: 'subtab-audit', count: auditLogs.length || undefined },
            ]}
          />
        }
        meta={sub === 'audit' ? t('licenseX.auditCount', { n: auditLogs.length }) : undefined}
        actions={
          <>
          <Link href="/licenses" className="text-xs text-muted hover:text-foreground hover:underline" data-testid="license-third-party-link">{t('legal.link')}</Link>
          <Btn onClick={() => { setLoading(true); fetchData(); }} disabled={loading} testId="license-refresh">
            <RefreshCw className={`h-4 w-4 ${loading ? 'animate-spin' : ''}`} />
            {t('common.refresh')}
          </Btn>
          </>
        }
      />

      {sub === 'overview' && (
        <>
          {status?.in_grace_period && (
            <Notice variant="strip" tone="warn" role="alert" testId="license-grace-banner">
              <Notice tone="warn"><span className="font-medium">{t('license.inGrace')}</span> {t('licenseX.graceBannerBody', { n: status.days_remaining ?? 0 })}</Notice>
            </Notice>
          )}
          {status?.is_expired && !status?.in_grace_period && (
            <Notice variant="strip" tone="danger" role="alert" testId="license-expired-banner">
              <Notice tone="danger"><span className="font-medium">{t('license.expired')}</span> {t('licenseX.expiredBannerBody')}</Notice>
            </Notice>
          )}

          {!status ? (
            // Before the first load no default values ("Invalid, Community, 0, Unlimited") are shown: a skeleton or the load error.
            <Card className="p-4" data-testid="license-status-pending" aria-busy={loading}>
              {loading ? (
                <div className="grid grid-cols-1 md:grid-cols-4 gap-4" role="status" aria-label={t('licenseX.statusLoading')}>
                  {[0, 1, 2, 3].map((k) => (
                    <div key={k} className="space-y-2">
                      <SkeletonLine className="h-3 w-2/5" />
                      <SkeletonLine className="h-6 w-3/5" />
                    </div>
                  ))}
                </div>
              ) : (
                <Notice tone="warn" role="alert">{t('licenseX.statusLoadFailed')}</Notice>
              )}
            </Card>
          ) : (
            <KpiRow className="grid-cols-2 lg:grid-cols-4" testId="license-kpis">
              <Kpi
                label={t('license.assetLimits')}
                tone={over ? 'danger' : 'default'}
                value={<span data-testid="license-monitored-count">{status.current_monitored_databases ?? 0}</span>}
                sub={
                  <span className="inline-flex items-center gap-1">
                    <span data-testid="license-monitored-limit">
                      {isUnconstrained ? t('license.unconstrained') : t('licenseX.limitOf', { n: effectiveMax })}
                      {over?.simulated ? ` ${t('licenseX.banner.overSimulated')}` : ''}
                    </span>
                    <InfoHint text={t('licenseX.monitoredHint', { n: status.monitored_window_days ?? 30 })} guide="administration/licensing/" testId="license-monitored-hint" />
                  </span>
                }
              />
              <Kpi
                label={t('licenseX.usagePercentLabel')}
                tone={isUnconstrained ? 'default' : usageTone}
                hint={isUnconstrained ? t('licenseX.unconstrainedDesc') : undefined}
                value={<span data-testid="license-usage-percent">{isUnconstrained ? t('license.unconstrained') : pct(usagePercent)}</span>}
                sub={isUnconstrained ? undefined : <span className="tabular-nums">{status.current_monitored_databases ?? 0} / {effectiveMax}</span>}
              />
              <Kpi
                label={t('license.daysRemaining')}
                tone={status.is_expired ? 'danger' : status.in_grace_period ? 'warning' : 'default'}
                value={status.days_remaining !== undefined && status.days_remaining > 0 ? status.days_remaining : '—'}
                sub={status.expires_at && !isUnsetTimestamp(status.expires_at) ? t('licenseX.endsOn', { d: fmtDate(status.expires_at) }) : undefined}
              />
              <Kpi
                label={t('license.entitlements')}
                value={status.entitlements?.length ?? 0}
                sub={status.entitlements && status.entitlements.length > 0 ? tOr(`licenseX.ent.${status.entitlements[0]}`, status.entitlements[0]) : t('licenseX.noEntitlements')}
              />
            </KpiRow>
          )}

          {/* No Enterprise licence (Community): what Enterprise adds, the licence request, the source -> official switch. The request link is
              hidden while a timed period (Azure marketplace) or a marketplace entitlement runs, so it never contradicts the period banner. */}
          {status && caps?.edition === 'community' && (
            <>
              <EnterpriseGainCard showRequest={!status.trial?.active && !(status.marketplace?.enterprise_until && new Date(status.marketplace.enterprise_until).getTime() > Date.now())} onCompare={() => setSub('editions')} />
              <SourceBuildCard info={buildInfo} />
            </>
          )}
          <EndWarningsCard />

          <div className="grid grid-cols-1 lg:grid-cols-2 gap-4 items-start">
            {status && (
              <Card data-testid="license-status-card">
                <CardHeader title={t('license.status')} actions={<span className="flex items-center gap-2">{licenceBadge}<BuildBadge info={buildInfo} /></span>} />
                <div className="space-y-3 p-4">
                  <MetaList
                    layout="grid"
                    items={[
                      { label: t('license.edition'), value: editionLabel(status.edition) },
                      { label: t('license.provider'), value: <span data-testid="license-provider">{getProviderLabel(shownProvider)}</span> },
                      { label: t('licenseX.offerLabel'), value: <span data-testid="license-offer">{getOfferLabel(shownOffer)}</span>, hidden: !shownOffer },
                      { label: t('license.customerId'), value: status.customer_id },
                      { label: t('license.planId'), value: <span className="font-mono text-xs">{status.plan_id}</span>, hidden: !status.plan_id },
                      { label: t('license.subscriptionId'), value: <span className="font-mono text-xs">{status.subscription_id}</span>, hidden: !status.subscription_id },
                      {
                        label: t('license.licenseId'),
                        hidden: !status.license_id,
                        value: (
                          <span className="inline-flex max-w-full items-center gap-1.5">
                            <span className="truncate font-mono text-xs" title={status.license_id}>{status.license_id}</span>
                            <button type="button" onClick={copyLicenseId} className="shrink-0 cursor-pointer rounded p-0.5 text-muted hover:text-foreground" title={t('common.copy')} aria-label={t('common.copy')} data-testid="license-id-copy">
                              {copiedId ? <Check className="h-3.5 w-3.5" /> : <Copy className="h-3.5 w-3.5" />}
                            </button>
                          </span>
                        ),
                      },
                      {
                        label: t('license.validity'),
                        // A trial has no not_before on older servers: its start is read from the trial.
                        value: <span className="tabular-nums">{fmtDate(status?.not_before && !isUnsetTimestamp(status.not_before) ? status.not_before : status?.trial?.started_at)} – {fmtDate(status?.expires_at)}</span>,
                      },
                      { label: t('license.deploymentId'), value: <span className="font-mono text-xs">{status.deployment_id}</span>, hidden: !status.deployment_id },
                      {
                        label: t('license.nodeBindings'),
                        value: bindings ? <span className="font-mono text-xs">{bindings.join(', ')}</span> : t('licenseX.nodeBindingsFree'),
                        testId: 'license-node-bindings',
                      },
                      {
                        label: t('license.entitlements'),
                        value: status.entitlements && status.entitlements.length > 0 ? (
                          <span className="flex flex-wrap gap-1.5" data-testid="license-entitlements">
                            {status.entitlements.map((ent) => <StatusBadge key={ent} tone="ok" icon={CheckCircle2} label={tOr(`licenseX.ent.${ent}`, ent)} />)}
                          </span>
                        ) : t('licenseX.noEntitlements'),
                      },
                      {
                        // Marketplace usage queue: only while records wait to be sent (otherwise there is nothing to do).
                        label: t('license.meteringOutbox'),
                        hint: t('license.meteringPending').replace('{count}', String(queued)),
                        hidden: !(isCloudMarketplace && queued > 0),
                        value: (
                          <span className="inline-flex flex-wrap items-center gap-2" data-testid="license-metering">
                            <StatusBadge tone="warn" label={t('licenseX.meteringQueued', { n: queued })} />
                            <Btn size="sm" onClick={handleFlushMetering} disabled={flushingMetering} testId="license-metering-flush">
                              <Send className="h-3.5 w-3.5" />
                              {flushingMetering ? t('license.flushing') : t('license.flushMetering')}
                            </Btn>
                          </span>
                        ),
                      },
                    ]}
                  />
                  <Notice tone={messageTone} role="status" size="xs" testId="license-status-message">
                    {statusMessage || t('licenseX.defaultMessage')}
                    {over?.simulated ? ` ${t('licenseX.banner.overSimulated')}` : ''}
                  </Notice>
                </div>
              </Card>
            )}

            <Card
              variant="setting"
              heading={t('license.offlineTab')}
              info={t('licenseX.licFormatHint')}
              testId="license-upload"
              footer={
                <Btn
                  variant="primary"
                  loading={uploading}
                  disabled={isReadOnly || (!selectedFile && !tokenInput.trim())}
                  testId="license-activate"
                  onClick={() => void handleOfflineUpload()}
                >
                  {uploading ? <span>{t('license.activating')}</span> : (<><ShieldCheck className="h-4 w-4" /><span>{t('license.activate')}</span></>)}
                </Btn>
              }
            >
              {errorMsg && <Notice tone="danger" role="alert" testId="license-error">{errorMsg}</Notice>}
              {successMsg && (
                <div data-testid="license-upload-result" data-over={successWarn ? '1' : '0'}>
                  <Notice tone={successWarn ? 'warn' : 'ok'} role="status">{successMsg}</Notice>
                </div>
              )}
              {isReadOnly && currentUser && (
                <Notice tone="warn" size="xs" testId="license-readonly">{t('licenseX.readonlyRoleNotice', { role: tOr(`assurance.role.${currentUser.role}`, currentUser.role) })}</Notice>
              )}

              {activeTab === 'offline' && (
                <form onSubmit={handleOfflineUpload} className="space-y-3">
                  <input type="file" ref={fileInputRef} onChange={handleFileChange} accept=".lic,.txt" className="hidden" data-testid="license-file-input" />
                  <button
                    type="button"
                    onDragOver={(e) => e.preventDefault()}
                    onDrop={handleDrop}
                    onClick={() => fileInputRef.current?.click()}
                    data-testid="license-dropzone"
                    className={`block w-full cursor-pointer rounded-lg border border-dashed px-4 py-4 text-center transition-colors focus:border-primary focus:outline-none ${selectedFile ? 'border-primary bg-surface-2' : 'border-border-strong hover:bg-surface-2'}`}
                  >
                    <FileUp className="mx-auto mb-1.5 h-5 w-5 text-muted" aria-hidden="true" />
                    {selectedFile ? (
                      <span className="block space-y-0.5">
                        <span className="block text-sm font-medium text-foreground">{t('licenseX.selectedFile')} {selectedFile.name}</span>
                        <span className="flex justify-center gap-3 text-xs text-muted">
                          <span className="tabular-nums">{fmtFixed(selectedFile.size / 1024, 1)} KB</span>
                          <span>{t('licenseX.clickToChange')}</span>
                        </span>
                      </span>
                    ) : (
                      <span className="block text-sm text-foreground">{t('license.uploadHint')}</span>
                    )}
                  </button>
                  <div className="space-y-1">
                    <label className="block text-xs text-muted" htmlFor="license-token">{t('license.pasteToken')}</label>
                    <textarea
                      id="license-token"
                      rows={2}
                      value={tokenInput}
                      onChange={(e) => { setTokenInput(e.target.value); setErrorMsg(null); }}
                      placeholder="eyJhbGciOiJFUzI1NiIsImtpZCI6Li4ufQ.eyJsaWNlbnNlX2lkIjoiLi4uIn0..."
                      className="w-full text-xs font-mono bg-background border border-border-strong rounded-md p-2.5 text-foreground placeholder:text-muted focus:outline-none focus:border-primary custom-scrollbar"
                    />
                  </div>
                </form>
              )}

              {activeTab === 'marketplace' && (
                <form onSubmit={handleMarketplaceSubmit} className="space-y-3">
                  <p className="text-xs text-muted">{t('license.marketplaceSubHint')}</p>
                  <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
                    <Field label={t('license.provider')}>
                      <select value={marketProvider} onChange={(e: React.ChangeEvent<HTMLSelectElement>) => setMarketProvider(e.target.value as MarketProvider)} className="w-full h-8 text-sm bg-background border border-border-strong rounded-md px-2.5 text-foreground focus:outline-none focus:border-primary">
                        {MARKET_PROVIDERS.map((p) => <option key={p} value={p}>{getProviderLabel(p)}</option>)}
                      </select>
                    </Field>
                    <Field label={t('license.subscriptionId')}>
                      <TextInput value={marketSubId} onChange={(e) => setMarketSubId(e.target.value)} placeholder="sub-0123456789" className="font-mono" />
                    </Field>
                    <Field label={t('license.planId')}>
                      <TextInput value={marketPlanId} onChange={(e) => setMarketPlanId(e.target.value)} placeholder="enterprise-plan" className="font-mono" />
                    </Field>
                  </div>
                  <Btn type="submit" variant="primary" loading={uploading} disabled={isReadOnly || !marketSubId.trim() || !marketPlanId.trim()}>
                    {uploading ? <span>{t('license.activating')}</span> : (<><Cloud className="h-4 w-4" /><span>{t('license.marketplaceActivate')}</span></>)}
                  </Btn>
                </form>
              )}
            </Card>
          </div>

          {/* Marketplace entitlement (AWS entitlement or Azure plan): purchased vs monitored databases, last check, Enterprise end. */}
          {status?.marketplace && (
            <Card>
              <CardHeader
                title={<span data-testid="license-marketplace">{mpAzure ? t('licenseX.mp.azTitle') : t('licenseX.mp.title')}</span>}
                info={mpAzure ? t('licenseX.mp.azFailSafe') : t('licenseX.mp.failSafe')}
                actions={
                  <>
                    {marketBadge}
                    {currentUser?.role === 'admin' && (
                      <Btn size="sm" onClick={handleMarketCheck} disabled={checkingMarket} testId="license-marketplace-check">
                        {checkingMarket ? t('licenseX.mp.checking') : t('licenseX.mp.checkNow')}
                      </Btn>
                    )}
                  </>
                }
              />
              <div className="space-y-3 p-4">
                <KpiRow className="grid-cols-2 lg:grid-cols-4">
                  <Kpi label={t('licenseX.mp.entitled')} value={status.marketplace.entitled_databases > 0 ? status.marketplace.entitled_databases : '—'} />
                  <Kpi label={t('licenseX.mp.monitored')} tone={status.marketplace.over_entitlement ? 'warning' : 'default'} value={status.current_monitored_databases} />
                  <Kpi label={t('licenseX.mp.lastCheck')} value={<span className="text-base">{status.marketplace.last_success_at ? fmtDateTime(status.marketplace.last_success_at) : '—'}</span>} />
                  <Kpi label={t('licenseX.mp.enterpriseUntil')} value={<span className="text-base">{status.marketplace.enterprise_until ? fmtDateTime(status.marketplace.enterprise_until) : '—'}</span>} />
                </KpiRow>
                {status.marketplace.over_entitlement && (
                  <Notice tone="warn" role="status" size="xs">{t(mpAzure ? 'licenseX.mp.azOver' : 'licenseX.mp.over', { n: status.marketplace.entitled_databases, m: status.current_monitored_databases })}</Notice>
                )}
                {status.marketplace.last_error && (
                  <Notice tone="neutral" role="status" size="xs" className="break-words">{t('licenseX.mp.errorPrefix')} {status.marketplace.last_error}</Notice>
                )}
              </div>
            </Card>
          )}
        </>
      )}

      {sub === 'editions' && <EditionComparison />}

      {sub === 'audit' && (
        <Card testId="license-audit">
          <DataTable
            columns={auditColumns}
            rows={auditLogs}
            rowKey={(l) => l.id}
            emptyTitle={t('license.auditEmpty')}
            ariaLabel={t('license.auditHistory')}
            groupBy={{ key: (l) => `${l.action}:${l.details}` }}
            pageSize={25}
            testId="license-audit-table"
          />
        </Card>
      )}
    </div>
  );
}
