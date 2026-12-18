// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Log source status chip on the Activity Overview: how many sources are healthy, silent, or may have auditing turned off; opens Source
// Health. Works for every collector type (Guardium, Filebeat, Event Hub, Kinesis) because it reads the same endpoint as Source Health.
// A role that cannot open Source Health sees nothing (same rule as the sidebar).

import React, { useMemo } from 'react';
import { useI18n } from '@/i18n';
import { useAccess } from '@/components/shell/useAccess';
import { leafVisible, navLeaf } from '@/lib/nav';
import { useApi } from '@/components/assurance/shared';
import { fmtNum } from '@/lib/format';
import { Card } from '@/components/ui/Card';
import StatusBadge from '@/components/ui/StatusBadge';

interface SourcesReport {
  assets: { status: 'ok' | 'silent' | 'sparse_ok' | 'inactive' | 'historical'; audit_off_suspect: boolean }[];
}

const POLL_MS = 120_000;

export default function SourceStatusChip() {
  const { t } = useI18n();
  const access = useAccess();
  const leaf = navLeaf('sources-health');
  const allowed = !!leaf && leafVisible(leaf, access);
  const { data } = useApi<SourcesReport>(allowed ? '/api/v1/assurance/sources/health?mode=auto' : null, POLL_MS);
  const c = useMemo(() => {
    const out = { total: 0, ok: 0, silent: 0, suspect: 0 };
    (data?.assets || []).forEach((a) => {
      out.total += 1;
      if (a.status === 'ok' || a.status === 'sparse_ok') out.ok += 1;
      if (a.status === 'silent') out.silent += 1;
      if (a.audit_off_suspect) out.suspect += 1;
    });
    return out;
  }, [data]);
  if (!allowed || !data) return null;
  const allOk = c.total > 0 && c.ok === c.total && c.suspect === 0;
  return (
    <Card compact href="/sources/health" testId="home-source-status" title={t('homeX.sourcesOpen')}>
      <span className="text-muted">{t('homeX.sourcesTitle')}</span>
      {c.total === 0 ? (
        <StatusBadge tone="neutral" label={t('homeX.sourcesNone')} />
      ) : (
        <>
          <StatusBadge tone={allOk ? 'ok' : 'neutral'} label={t('homeX.sourcesOk', { n: fmtNum(c.ok), total: fmtNum(c.total) })} />
          {c.silent > 0 && <StatusBadge tone="danger" label={t('homeX.sourcesSilent', { n: fmtNum(c.silent) })} />}
          {c.suspect > 0 && <StatusBadge tone="warn" label={t('homeX.sourcesSuspectShort', { n: fmtNum(c.suspect) })} title={t('homeX.sourcesSuspect', { n: fmtNum(c.suspect) })} />}
        </>
      )}
    </Card>
  );
}
