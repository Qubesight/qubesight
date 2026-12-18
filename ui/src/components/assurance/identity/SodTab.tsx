// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import Link from 'next/link';
import { Check, ShieldCheck } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useToast } from '@/components/ui/Toast';
import { auditActionLabel } from '@/lib/auditActions';
import { valueLabel } from '@/lib/values';
import DataTable, { type Column } from '@/components/ui/DataTable';
import { Kpi, KpiRow } from '@/components/ui/Kpi';
import MetaList from '@/components/ui/MetaList';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import StatusBadge, { type BadgeTone } from '@/components/ui/StatusBadge';
import Toolbar from '@/components/ui/Toolbar';
import { Btn, ErrorBox, Panel, apiCallRaw, fmtTime, fmtTimeSec, useApi, useLoc } from '../shared';
import type { SoDEvent, SoDReport } from './types';
import { authSourceLabel, roleLabel, targetTypeLabel } from './labels';
import { SodSkeleton } from './Skeletons';
import { useConfirm } from '../ConfirmModal';
import InfoHint from '@/components/ui/InfoHint';
import { useSubTab } from '@/components/shell/SubTabs';
import { ChecksTable, FIT_BODY, FIT_FILL, FIT_PANEL } from './Compact';

const SOD_SUBS = ['summary', 'matrix', 'evidence'];
const VERDICT_TONE: Record<string, BadgeTone> = { compliant: 'ok', partial: 'warn', non_compliant: 'danger' };

export default function SodTab({ canToggle }: { canToggle: boolean }) {
  const { t } = useI18n();
  const loc = useLoc();
  const toast = useToast();
  const { confirm, dialog } = useConfirm();
  const { data, loading, error, reload } = useApi<SoDReport>('/api/v1/assurance/identity/sod');
  const [sub, setSub] = useSubTab(SOD_SUBS);
  if (loading && !data) return <SodSkeleton />;
  if (error && !data) return <ErrorBox error={error} onRetry={reload} />;
  if (!data) return null;

  const toggle = async () => {
    const next = !data.enforced;
    // Enforcement takes effect at once (the administrator can no longer manage accounts), so the confirmation explains the effect.
    const ok = await confirm(
      next
        ? { title: t('assurance.identity.sodConfirmEnableTitle'), body: t('assurance.identity.sodConfirmEnableBody'), confirmLabel: t('assurance.identity.sodEnable') }
        : { title: t('assurance.identity.sodConfirmDisableTitle'), body: t('assurance.identity.sodConfirmDisableBody'), confirmLabel: t('assurance.identity.sodDisable') },
    );
    if (!ok) return;
    const r = await apiCallRaw('PUT', '/api/v1/assurance/identity/sod-policy', { enforce: next });
    if (!r.ok) {
      toast(r.json?.detail || r.json?.message || r.json?.error || `HTTP ${r.status}`, 'error');
      return;
    }
    toast(next ? t('assurance.identity.sodEnabled') : t('assurance.identity.sodDisabled'), 'success');
    void reload();
  };

  const outcomeTone = (o: string): BadgeTone => (o === 'success' ? 'ok' : o === 'denied' ? 'warn' : 'danger');
  const eventCols: Column<SoDEvent>[] = [
    { key: 'occurred_at', header: t('assurance.audit.colTime'), className: 'whitespace-nowrap', render: (e) => fmtTimeSec(e.occurred_at) },
    {
      key: 'actor',
      header: t('assurance.audit.colActor'),
      render: (e) => (
        <span>
          <span className="font-medium">{e.actor}</span>
          {e.actor_role && <span className="block text-xs text-muted">{roleLabel(e.actor_role)}</span>}
        </span>
      ),
    },
    { key: 'action', header: t('assurance.audit.colAction'), render: (e) => <span title={e.action}>{auditActionLabel(e.action, null, e.details)}</span> },
    { key: 'outcome', header: t('assurance.audit.colOutcome'), render: (e) => <StatusBadge tone={outcomeTone(e.outcome)} label={valueLabel('outcome', e.outcome)} /> },
    { key: 'target', header: t('assurance.audit.colTarget'), render: (e) => <span className="text-muted">{targetTypeLabel(e.target_type)} {String(e.details?.username || e.target_id || e.http_path || '')}</span> },
  ];
  // Repeated attempts of one actor on one action collapse into one row with a count (rows arrive newest first).
  const eventGroup = { key: (e: SoDEvent) => `${e.actor}:${e.action}:${e.outcome}` };

  const deniedN = (data.denied_attempts || []).length;
  const checks = data.checks || [];
  const metN = checks.filter((c) => c.status === 'pass').length;
  const conflicts = data.conflicts || [];
  const verdictBadges = (
    <span className="inline-flex items-center gap-1.5">
      <StatusBadge tone={VERDICT_TONE[data.verdict]} label={t(`assurance.identity.verdict.${data.verdict}`)} testId="sod-verdict" />
      <StatusBadge tone={data.enforced ? 'ok' : 'warn'} label={data.enforced ? t('assurance.identity.sodEnforced') : t('assurance.identity.sodNotEnforced')} testId="sod-enforced" />
    </span>
  );

  return (
    <div className={`flex flex-col gap-3 ${FIT_FILL}`} data-testid="identity-sod" data-sub={sub}>
      {dialog}
      <Toolbar
        segmented={
          <SegmentedFilter
            label={t('assurance.identity.tabSod')}
            value={sub}
            onChange={setSub}
            testId="sod-subtabs"
            options={[
              { id: 'summary', label: t('assurance.identity.sodSubSummary') },
              { id: 'matrix', label: t('assurance.identity.sodSubMatrix'), count: data.matrix.areas.length },
              { id: 'evidence', label: t('assurance.identity.sodSubEvidence'), count: deniedN > 0 ? deniedN : undefined },
            ]}
          />
        }
        filters={sub !== 'summary' ? verdictBadges : undefined}
        actions={
          canToggle ? (
            <Btn variant={data.enforced ? 'danger' : 'primary'} onClick={toggle}>
              {data.enforced ? t('assurance.identity.sodDisable') : t('assurance.identity.sodEnable')}
            </Btn>
          ) : undefined
        }
      />

      {sub === 'summary' && (
        <div className={`flex flex-col gap-3 ${FIT_FILL}`}>
          <Panel
            className="shrink-0"
            bodyClassName="px-4 py-3"
            title={
              <span className="inline-flex flex-wrap items-center gap-2">
                <ShieldCheck className="h-4 w-4 text-primary" aria-hidden="true" />
                {t('assurance.identity.sodVerdict')}
                <InfoHint text={!canToggle ? `${t('assurance.identity.sodExplain')} ${t('assurance.identity.sodToggleWho')}` : t('assurance.identity.sodExplain')} guide="using/assurance/identity/" />
                {verdictBadges}
              </span>
            }
          >
            <div className="flex flex-wrap items-end gap-6">
              <KpiRow className="grid-cols-2 md:grid-cols-4 flex-1 min-w-[320px]">
                <Kpi compact label={t('assurance.identity.ui85.checksMet')} value={metN} sub={t('mfa.tab.ofTotal', { n: checks.length })} tone={metN === checks.length ? 'success' : 'warning'} />
                <Kpi compact label={t('assurance.identity.ui85.personConflicts')} value={conflicts.length} tone={conflicts.length > 0 ? 'danger' : 'default'} />
                <Kpi compact label={t('assurance.identity.sodDenied')} value={deniedN} tone={deniedN > 0 ? 'warning' : 'default'} onClick={() => setSub('evidence')} />
                <Kpi compact label={t('assurance.identity.sodSubMatrix')} value={data.matrix.areas.length} onClick={() => setSub('matrix')} />
              </KpiRow>
              {data.enforced_since && (
                <MetaList
                  items={[
                    { label: t('assurance.identity.ui85.enforcedBy'), value: data.enforced_by },
                    { label: t('assurance.identity.ui85.enforcedSince'), value: fmtTime(data.enforced_since) },
                  ]}
                />
              )}
            </div>
          </Panel>
          <div className={`grid grid-cols-1 xl:grid-cols-2 gap-3 xl:fit:grid-rows-[minmax(0,1fr)] ${FIT_FILL}`}>
            <Panel rule title={t('assurance.identity.sodChecks')} info={t('assurance.identity.sodChecksHint')} className={FIT_PANEL} bodyClassName={`p-2 ${FIT_BODY}`}>
              <ChecksTable items={checks} testId="sod-checks" />
            </Panel>
            <Panel rule title={t('assurance.identity.sodRoles')} info={t('assurance.identity.sodRolesHint')} className={FIT_PANEL} bodyClassName={`p-2 space-y-3 ${FIT_BODY}`}>
              {conflicts.length > 0 && (
                <div className="space-y-1 px-2" role="alert">
                  <StatusBadge tone="danger" label={t('assurance.identity.sodConflicts')} />
                  {conflicts.map((c) => (
                    <MetaList
                      key={c.person}
                      items={[
                        { label: t('assurance.identity.ui85.person'), value: c.person },
                        { label: t('assurance.identity.ui85.colAccounts'), value: c.accounts.join(', ') },
                        { label: t('assurance.identity.colRole'), value: c.roles.map((r) => roleLabel(r)).join(', ') },
                      ]}
                    />
                  ))}
                </div>
              )}
              <DataTable
                dense
                testId="sod-roles"
                rows={data.roles || []}
                rowKey={(r) => r.role}
                columns={[
                  { key: 'role', header: t('assurance.identity.colRole'), className: 'whitespace-nowrap', render: (r) => <span className="font-medium">{t(`assurance.role.${r.role}`)}</span> },
                  { key: 'active', header: t('assurance.identity.ui85.activeAccounts'), className: 'text-right tabular-nums', headerClassName: 'text-right', render: (r) => <StatusBadge tone={r.active > 0 ? 'ok' : 'neutral'} label={String(r.active)} /> },
                  {
                    key: 'accounts',
                    header: t('assurance.identity.ui85.colAccounts'),
                    render: (r) =>
                      r.accounts.length === 0 ? (
                        <span className="text-muted">—</span>
                      ) : (
                        <span className="flex flex-wrap gap-1">
                          {r.accounts.map((a) => (
                            <Link
                              key={a.username}
                              href={`/assurance/identity?tab=users&q=${encodeURIComponent(a.username)}`}
                              title={[authSourceLabel(a.source), a.last_login_at ? fmtTime(a.last_login_at) : ''].filter(Boolean).join(', ')}
                              className={`rounded border border-border px-1.5 py-0.5 text-xs hover:border-border-strong hover:bg-surface-2 ${a.disabled ? 'text-muted line-through' : 'text-foreground'}`}
                            >
                              {a.username}
                            </Link>
                          ))}
                        </span>
                      ),
                  },
                ]}
              />
            </Panel>
          </div>
        </div>
      )}

      {sub === 'matrix' && (
        <Panel rule title={t('assurance.identity.sodMatrix')} info={loc(data.matrix.source) || undefined} className={`${FIT_PANEL} ${FIT_FILL}`} bodyClassName={`p-2 ${FIT_BODY}`}>
          <div className="overflow-x-auto">
            <table className="w-full text-xs border-collapse" data-testid="sod-matrix">
              <thead className="sticky top-0 bg-surface z-[1]">
                <tr className="text-left text-muted border-b border-border-strong">
                  <th className="py-2 px-2 font-medium">{t('assurance.identity.sodArea')}</th>
                  {data.matrix.roles.map((r) => (
                    <th key={r} className="py-2 px-2 font-medium text-center whitespace-nowrap">{t(`assurance.role.${r}`)}</th>
                  ))}
                </tr>
              </thead>
              <tbody>
                {data.matrix.areas.map((a) => (
                  <tr key={a.key} className="border-b border-border hover:bg-surface-2">
                    <td className="py-1.5 px-2" title={`${a.method} ${a.path}`}>
                      {loc(a.title)}
                    </td>
                    {data.matrix.roles.map((r) => {
                      const cell = data.matrix.cells[r]?.[a.key];
                      return (
                        <td key={r} className="py-1.5 px-2 text-center" title={loc(cell?.reason_loc ?? cell?.reason)}>
                          {cell?.allowed ? <Check className="inline h-3.5 w-3.5 text-foreground" aria-label={t('assurance.identity.ui85.allowed')} /> : <span className="text-muted">—</span>}
                        </td>
                      );
                    })}
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </Panel>
      )}

      {sub === 'evidence' && (
        <div className={`grid grid-cols-1 xl:grid-cols-2 gap-3 xl:fit:grid-rows-[minmax(0,1fr)_minmax(0,1fr)] ${FIT_FILL}`}>
          <Panel rule title={t('assurance.identity.sodActions')} info={t('assurance.identity.sodActionsHint')} className={FIT_PANEL} bodyClassName={`p-2 ${FIT_BODY}`}>
            <DataTable
              dense
              stickyHeader
              rows={data.actions_90d || []}
              rowKey={(r, i) => `${i}:${r.actor_role}:${r.action}:${r.outcome}`}
              emptyTitle={t('assurance.common.noData')}
              columns={[
                { key: 'actor_role', header: t('assurance.audit.colRole'), render: (r) => roleLabel(r.actor_role || 'system') },
                { key: 'action', header: t('assurance.audit.colAction'), render: (r) => <span title={r.action}>{auditActionLabel(r.action)}</span> },
                { key: 'outcome', header: t('assurance.audit.colOutcome'), render: (r) => <StatusBadge tone={outcomeTone(r.outcome)} label={valueLabel('outcome', r.outcome)} /> },
                { key: 'count', header: t('assurance.common.count'), className: 'text-right tabular-nums', headerClassName: 'text-right' },
                { key: 'last_at', header: t('assurance.common.last'), className: 'whitespace-nowrap', render: (r) => fmtTime(r.last_at) },
              ]}
            />
          </Panel>
          <Panel rule title={t('assurance.identity.sodDenied')} info={t('assurance.identity.sodDeniedHint')} className={FIT_PANEL} bodyClassName={`p-2 ${FIT_BODY}`}>
            <DataTable dense stickyHeader rows={data.denied_attempts || []} columns={eventCols} groupBy={eventGroup} emptyTitle={t('assurance.identity.sodNoDenied')} rowKey={(e) => e.seq} />
          </Panel>
          <Panel rule title={t('assurance.identity.sodChangeLog')} info={t('assurance.identity.sodChangeLogHint')} className={`${FIT_PANEL} xl:col-span-2`} bodyClassName={`p-2 ${FIT_BODY}`}>
            <DataTable dense stickyHeader rows={data.change_log || []} columns={eventCols} groupBy={eventGroup} emptyTitle={t('assurance.common.noData')} rowKey={(e) => e.seq} />
          </Panel>
        </div>
      )}
    </div>
  );
}
