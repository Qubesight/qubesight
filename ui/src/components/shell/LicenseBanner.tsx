// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useCallback, useEffect, useState } from 'react';
import Link from 'next/link';
import { fetchWithRetry } from '@/lib/api';
import { useI18n } from '@/i18n';
import { useAuth } from '@/lib/auth';
import { shellReadAllowed } from '@/lib/roleReads';
import Notice, { worstTone, type NoticeTone } from '@/components/ui/Notice';
import StatusBadge from '@/components/ui/StatusBadge';
import { SUPPORT_EMAIL } from '@/lib/vendor';

// Fields of the /api/v1/license answer that the banner uses (control plane: license/types.go, LicenseStatus).
interface LicenseBannerStatus {
  edition?: string;
  message_code?: string;
  trial?: { active: boolean; ends_at: string; days_left: number; source: string } | null;
  paused_ingest?: { source: string; since: string; worker: string }[] | null;
  over_entitlement?: { current: number; max: number; provider: string; plan_id?: string; since?: string; simulated?: boolean } | null;
}

type LicenseBannerKind = 'over' | 'paused' | 'trial';

/**
 * Notices to show, most severe first. Exceeded licence coverage (monitored databases > licence limit) cannot be dismissed and stays until a
 * new licence is installed; ingestion does not stop. Paused Enterprise ingestion and a trial in its last week are separate lines.
 */
function licenseBannerKinds(st: LicenseBannerStatus | null | undefined): LicenseBannerKind[] {
  if (!st) return [];
  const out: LicenseBannerKind[] = [];
  if (st.over_entitlement && st.over_entitlement.current > st.over_entitlement.max) out.push('over');
  if ((st.paused_ingest?.length || 0) > 0) out.push('paused');
  else if (st.trial?.active && st.message_code === 'trial' && st.trial.days_left <= 7) out.push('trial');
  return out;
}

const POLL_MS = 5 * 60_000;
const MAX_SOURCES = 4;
const TONE: Record<LicenseBannerKind, NoticeTone> = { over: 'danger', paused: 'danger', trial: 'warn' };

/**
 * Licence notice above every page (no dismiss button). One strip holds every licence line (coverage exceeded, paused Enterprise ingestion,
 * trial ending) and one "License" action, so two problems never show the same button twice.
 */
export default function LicenseBanner() {
  const { t } = useI18n();
  const [st, setSt] = useState<LicenseBannerStatus | null>(null);
  // The access manager cannot read the licence status (403): the banner never asks for that role (lib/roleReads).
  const { user } = useAuth();
  const canRead = shellReadAllowed(user?.role, '/api/v1/license');
  const load = useCallback(async () => {
    if (!canRead) return;
    if (typeof document !== 'undefined' && document.hidden) return;
    try {
      const res = await fetchWithRetry<LicenseBannerStatus>('/api/v1/license', { maxRetries: 1, useCache: false });
      if (res.ok && res.data) setSt(res.data);
    } catch {
      /* the banner is a helper: when the status cannot be read nothing is shown */
    }
  }, [canRead]);
  useEffect(() => {
    void load();
    const id = setInterval(load, POLL_MS);
    return () => clearInterval(id);
  }, [load]);

  const kinds = licenseBannerKinds(st);
  if (kinds.length === 0 || !st) return null;
  const mail = <a href={`mailto:${SUPPORT_EMAIL}`} className="font-medium text-primary hover:underline">{SUPPORT_EMAIL}</a>;

  const line = (kind: LicenseBannerKind) => {
    if (kind === 'over') {
      const o = st.over_entitlement!;
      return (
        <Notice key={kind} tone="danger" role="alert" testId="license-banner-over">
          <span className="block font-medium">
            {t('licenseX.banner.overTitle', { c: o.current, m: o.max })}
            {o.simulated ? <span className="ml-1.5 text-xs font-normal text-muted">{t('licenseX.banner.overSimulated')}</span> : null}
          </span>
          <span className="block text-muted">
            {t('licenseX.banner.overBody')}{' '}
            {o.provider === 'azure_marketplace' ? <>{t('licenseX.banner.overAzure')}{' '}</> : null}
            {t('licenseX.banner.overUpgrade')} {mail}
          </span>
        </Notice>
      );
    }
    if (kind === 'paused') {
      const sources = st.paused_ingest || [];
      return (
        <Notice key={kind} tone="danger" role="alert" testId="license-banner-paused">
          <span className="block font-medium">{t('licenseX.banner.pausedTitle', { n: sources.length })}</span>
          <span className="block text-muted">{t('licenseX.banner.pausedBody')} {mail}</span>
          <span className="mt-1 flex flex-wrap gap-1.5">
            {sources.slice(0, MAX_SOURCES).map((p) => <StatusBadge key={`${p.source}-${p.worker}`} tone="neutral" dot={false} size="sm" label={p.source} />)}
            {sources.length > MAX_SOURCES && <StatusBadge tone="neutral" dot={false} size="sm" label={t('licenseX.banner.more', { n: sources.length - MAX_SOURCES })} />}
          </span>
        </Notice>
      );
    }
    return (
      <Notice key={kind} tone="warn" role="status" testId="license-banner-trial">
        <span className="block font-medium">{t('licenseX.banner.trialTitle', { n: st.trial?.days_left ?? 0 })}</span>
        <span className="block text-muted">{t('licenseX.banner.trialBody')} {mail}</span>
      </Notice>
    );
  };

  return (
    <Notice variant="strip" tone={worstTone(kinds.map((k) => TONE[k]))} testId="license-banner" className="mx-4 mt-3 lg:mx-6">
      <div className="flex items-start gap-3">
        <div className="min-w-0 flex-1 space-y-2">{kinds.map(line)}</div>
        <Link
          href="/settings?tab=license"
          className="inline-flex h-control-sm shrink-0 items-center rounded-md border border-border-strong px-3 text-xs font-medium text-foreground hover:bg-surface-2"
        >
          {t('licenseX.banner.cta')}
        </Link>
      </div>
    </Notice>
  );
}
