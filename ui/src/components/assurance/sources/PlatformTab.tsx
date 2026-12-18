// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useState } from 'react';
import { useI18n } from '@/i18n';
import { valueLabel } from '@/lib/values';
import { Kpi, KpiRow } from '@/components/ui/Kpi';
import { Card, CardHeader } from '@/components/ui/Card';
import DataTable from '@/components/ui/DataTable';
import InfoHint from '@/components/ui/InfoHint';
import MetaList from '@/components/ui/MetaList';
import Notice from '@/components/ui/Notice';
import StatusBadge from '@/components/ui/StatusBadge';
import { SkeletonPanel } from '@/components/ui/Skeleton';
import { ErrorBox, Modal, fmtTime, useApi, useLoc, type Loc } from '../shared';
import HostResourcesPanel from './HostResourcesPanel';

interface Comp {
  id: string;
  name: string;
  /** Name in both languages (missing in older responses). */
  name_loc?: Loc;
  kind: string;
  endpoint: string;
  critical: boolean;
  /** Deliberately not deployed on this install: no answer is not a failure. */
  optional?: boolean;
  zone: string;
  role: string;
  up: boolean;
  latency_ms: number;
  detail: string;
  /** Product-generated detail in both languages (absent for raw error text). */
  detail_loc?: Loc;
  checked_at: string;
}

/** Name-resolution check of the control-plane container (internal/dnsfanout): "split DNS" with Podman CNI and an external resolver. */
interface DNSReport {
  status: 'ok' | 'compensated' | 'broken';
  servers: string[];
  split_names?: string[];
  unresolved?: string[];
  missing?: string[];
  summary: string;
  summary_en: string;
}

/** Live probe of every platform component; the same results feed the health alerts. */
export default function PlatformTab() {
  const { t } = useI18n();
  const loc = useLoc();
  const { data, loading, error, reload } = useApi<{ components: Comp[]; dns?: DNSReport }>('/api/v1/assurance/platform/components', 30000);
  const [open, setOpen] = useState<Comp | null>(null);
  if (loading && !data) return <SkeletonPanel cards={4} rows={7} cols={6} />;
  if (error && !data) return <ErrorBox error={error} onRetry={reload} />;
  const comps = data?.components || [];
  // Kind ids (cold_store, restore_mysql ...) get a readable name; unknown ids stay raw.
  const kindLabel = (k: string) => { const key = `assurance.sources.kind.${k}`; const s = t(key); return s === key ? k : s; };
  const down = comps.filter((c) => !c.up && !c.optional);
  const dns = data?.dns;
  const nameOf = (c: Comp) => (c.name_loc ? loc(c.name_loc) : c.name);
  const stateOf = (c: Comp) =>
    c.up ? <StatusBadge tone="ok" label={t('assurance.sources.up')} />
      : c.optional ? <StatusBadge tone="neutral" label={t('assurance.sources.notInstalled')} />
        : <StatusBadge tone="danger" label={t('assurance.sources.down')} />;
  return (
    <div className="space-y-4">
      <KpiRow className="grid-cols-2 md:grid-cols-4">
        <Kpi compact label={t('assurance.sources.components')} value={comps.length} />
        <Kpi compact label={t('assurance.sources.up')} value={comps.filter((c) => c.up).length} tone="success" />
        <Kpi compact label={t('assurance.sources.down')} value={down.length} tone={down.length ? 'danger' : 'default'} />
        <Kpi compact label={t('assurance.sources.criticalDown')} value={down.filter((c) => c.critical).length} tone={down.some((c) => c.critical) ? 'danger' : 'default'} />
      </KpiRow>
      <HostResourcesPanel />
      {dns && dns.status !== 'ok' && (
        <div data-testid="platform-dns-check" data-state={dns.status}>
          <Notice variant="strip" tone={dns.status === 'broken' ? 'danger' : 'info'}>
            <Notice tone={dns.status === 'broken' ? 'danger' : 'info'} role="status">
              {t(dns.status === 'broken' ? 'assurance.sources.dnsBroken' : 'assurance.sources.dnsSplit')}{' '}
              <span className="font-mono text-xs text-muted">{dns.servers.join(', ')}</span>
              <InfoHint text={loc({ tr: dns.summary, en: dns.summary_en })} className="ml-1" testId="platform-dns-summary" />
            </Notice>
          </Notice>
        </div>
      )}
      <Card>
        <CardHeader title={<>{t('assurance.sources.platformTitle')}<InfoHint text={t('assurance.sources.platformIntro')} className="ml-1.5" /></>} />
        <DataTable
          rows={comps}
          rowKey={(c) => c.id}
          emptyTitle={t('assurance.common.noData')}
          onRowClick={setOpen}
          rowLabel={nameOf}
          testId="platform-components"
          columns={[
            {
              key: 'name',
              header: t('assurance.sources.colComponent'),
              render: (c) => (
                <span className="font-medium">
                  {nameOf(c)}
                  {c.critical && <span className="text-muted" title={t('assurance.sources.criticalMark')}> *</span>}
                </span>
              ),
            },
            { key: 'kind', header: t('assurance.alerts.colKind'), render: (c) => <span className="text-muted">{kindLabel(c.kind)}</span> },
            { key: 'up', header: t('assurance.sources.colUp'), className: 'whitespace-nowrap', render: stateOf },
            { key: 'latency', header: t('assurance.sources.latency'), className: 'text-right tabular-nums whitespace-nowrap', headerClassName: 'text-right', render: (c) => `${c.latency_ms} ms` },
            { key: 'detail', header: t('assurance.sources.colDetail'), render: (c) => <span className="block max-w-[28rem] truncate text-muted" title={c.detail_loc ? loc(c.detail_loc) : c.detail}>{c.detail_loc ? loc(c.detail_loc) : c.detail}</span> },
            { key: 'checked_at', header: t('assurance.sources.checkedAt'), className: 'whitespace-nowrap', render: (c) => fmtTime(c.checked_at) },
          ]}
        />
      </Card>
      <Modal open={!!open} onClose={() => setOpen(null)} title={open ? nameOf(open) : ''}>
        {open && (
          <MetaList
            layout="grid"
            testId="platform-component-detail"
            items={[
              { label: t('assurance.sources.colUp'), value: stateOf(open) },
              { label: t('assurance.alerts.colKind'), value: kindLabel(open.kind) },
              { label: t('assurance.continuity.endpoint'), value: <span className="font-mono text-xs break-all">{open.endpoint}</span> },
              { label: t('assurance.continuity.zone'), value: open.zone === 'default' ? t('assurance.sources.zoneDefault') : open.zone },
              { label: t('assurance.continuity.role'), value: valueLabel('role', open.role) },
              { label: t('assurance.sources.latency'), value: `${open.latency_ms} ms` },
              { label: t('assurance.sources.colDetail'), value: open.detail_loc ? loc(open.detail_loc) : open.detail },
              { label: t('assurance.sources.checkedAt'), value: fmtTime(open.checked_at) },
              { label: t('assurance.sources.criticalMark'), value: open.critical ? t('assurance.sources.criticalYes') : t('assurance.sources.criticalNo') },
            ]}
          />
        )}
      </Modal>
    </div>
  );
}
