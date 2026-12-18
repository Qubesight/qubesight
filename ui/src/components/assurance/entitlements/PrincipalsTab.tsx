// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Accounts and roles: the principals of the latest snapshot (privileged first), filters, and a detail dialog per row (effective roles with
// their path, members, grants).

import React, { useState } from 'react';
import { useI18n } from '@/i18n';
import DataTable, { type Column } from '@/components/ui/DataTable';
import InfoHint from '@/components/ui/InfoHint';
import MetaList from '@/components/ui/MetaList';
import { SkeletonTable } from '@/components/ui/Skeleton';
import StatusBadge from '@/components/ui/StatusBadge';
import Toolbar from '@/components/ui/Toolbar';
import { FitPanel } from '../fit';
import { ErrorBox, Modal, Select, Toggle, fmtNum, fmtTime, qs, useApi, useDebounced } from '../shared';
import { ENT_API, objName, type EntDetail, type EntGrantView, type EntPrincipal } from './types';
import BreakableName from '@/components/ui/BreakableName';

type FlagSet = { can_login?: boolean; superuser?: boolean; locked?: boolean | null; expired?: boolean | null; privileged?: boolean; dormant?: boolean; system?: boolean };

export function Flags({ p }: { p: FlagSet }) {
  const { t } = useI18n();
  return (
    <span className="inline-flex flex-wrap gap-1">
      {p.superuser && <StatusBadge tone="danger" label={t('entitlements.flag.superuser')} />}
      {p.privileged && !p.superuser && <StatusBadge tone="warn" label={t('entitlements.flag.privileged')} />}
      {p.can_login && <StatusBadge tone="neutral" dot={false} label={t('entitlements.flag.login')} />}
      {p.locked && <StatusBadge tone="neutral" label={t('entitlements.flag.locked')} />}
      {p.expired && <StatusBadge tone="neutral" label={t('entitlements.flag.expired')} />}
      {p.dormant && <StatusBadge tone="info" label={t('entitlements.flag.dormant')} />}
      {p.system && <StatusBadge tone="neutral" dot={false} label={t('entitlements.flag.system')} />}
    </span>
  );
}

/** Name with its scope (database, container or host) on a second, muted line. */
export function NameCell({ name, scope }: { name: string; scope?: string }) {
  return (
    <span className="block min-w-0">
      <span className="block break-words font-medium text-foreground"><BreakableName text={name} /></span>
      {scope ? <span className="block break-all text-xs text-muted">{scope}</span> : null}
    </span>
  );
}

export default function PrincipalsTab({ target }: { target: string }) {
  const { t } = useI18n();
  const [q, setQ] = useState('');
  const [kind, setKind] = useState('');
  const [login, setLogin] = useState(false);
  const [priv, setPriv] = useState(false);
  const [system, setSystem] = useState(false);
  const [open, setOpen] = useState<string | null>(null);
  const dq = useDebounced(q);
  const url = `${ENT_API}/targets/${encodeURIComponent(target)}/principals${qs({ q: dq, kind, login: login ? '1' : '', privileged: priv ? '1' : '', system: system ? '1' : '' })}`;
  const api = useApi<{ items: EntPrincipal[]; total: number }>(url);
  const rows = api.data?.items || [];

  const cols: Column<EntPrincipal>[] = [
    { key: 'name', header: t('entitlements.col.name'), className: 'w-[20%]', render: (r) => <NameCell name={r.name} scope={r.scope} /> },
    { key: 'kind', header: t('entitlements.col.kind'), className: 'whitespace-nowrap', render: (r) => t(`entitlements.kind.${r.kind}`) },
    { key: 'flags', header: t('entitlements.col.flags'), render: (r) => <Flags p={r} /> },
    {
      key: 'roles',
      header: t('entitlements.col.roles'),
      className: 'w-[18%] max-w-0',
      // One line: the first role (cut, full list in the tooltip) and a "+n" chip for the rest, so a role name never breaks mid-word.
      render: (r) => {
        const all = r.roles.join(', ');
        const extra = Math.max(r.effective_roles, r.roles.length) - Math.min(1, r.roles.length);
        return (
          <span className="flex min-w-0 items-center gap-1" title={all || undefined}>
            <span className="min-w-0 truncate">{r.roles[0] || '—'}</span>
            {extra > 0 && <StatusBadge tone="neutral" dot={false} label={`+${fmtNum(extra)}`} title={all || t('entitlements.detail.roles')} />}
          </span>
        );
      },
    },
    { key: 'grants', header: t('entitlements.col.grants'), className: 'text-right tabular-nums', render: (r) => fmtNum(r.grants) },
    { key: 'sens', header: t('entitlements.col.sensitive'), className: 'text-right', render: (r) => (r.sensitive_grants ? <StatusBadge tone="danger" label={fmtNum(r.sensitive_grants)} /> : '—') },
    { key: 'last', header: t('entitlements.col.lastLogin'), className: 'whitespace-nowrap tabular-nums', render: (r) => fmtTime(r.last_login) },
    { key: 'act', header: t('entitlements.col.activity'), className: 'whitespace-nowrap tabular-nums', render: (r) => fmtTime(r.last_activity) },
    { key: 'first', header: t('entitlements.col.firstSeen'), className: 'whitespace-nowrap tabular-nums', render: (r) => fmtTime(r.first_seen) },
  ];

  const kinds = ['user', 'role', 'login', 'group'];
  return (
    <>
      <FitPanel
        toolbar={
          <Toolbar
            search={{ value: q, onChange: setQ, placeholder: t('entitlements.f.search'), label: t('entitlements.f.search'), testId: 'ent-search' }}
            filters={
              <>
                <Select value={kind} onChange={setKind} ariaLabel={t('entitlements.col.kind')} className="!w-40" options={[{ value: '', label: t('entitlements.f.kindAll') }, ...kinds.map((k) => ({ value: k, label: t(`entitlements.kind.${k}`) }))]} />
                <Toggle checked={login} onChange={setLogin} label={t('entitlements.f.loginOnly')} />
                <Toggle checked={priv} onChange={setPriv} label={t('entitlements.f.privOnly')} />
                <Toggle checked={system} onChange={setSystem} label={t('entitlements.f.system')} />
              </>
            }
            meta={
              api.data && api.data.total > rows.length ? (
                <span className="inline-flex items-center gap-1">
                  {t('entitlements.shown', { n: fmtNum(rows.length), total: fmtNum(api.data.total) })}
                  <InfoHint text={t('entitlements.shownHint')} />
                </span>
              ) : undefined
            }
          />
        }
        bodyClassName="p-0"
        testId="ent-principals"
      >
        {api.error ? <ErrorBox error={api.error} onRetry={api.reload} /> : api.loading ? <SkeletonTable rows={8} /> : (
          <DataTable
            columns={cols}
            rows={rows}
            rowKey={(r) => r.key}
            onRowClick={(r) => setOpen(r.key)}
            rowLabel={(r) => r.name}
            rowTestId={(r) => `ent-principal-${r.key}`}
            emptyTitle={t('entitlements.empty')}
            stickyHeader
            dense
            ariaLabel={t('entitlements.tab.principals')}
          />
        )}
      </FitPanel>
      {open && <PrincipalDetail target={target} pkey={open} onClose={() => setOpen(null)} />}
    </>
  );
}

function grantObject(g: EntGrantView): string {
  return g.level === 'server' ? '*' : objName(g.db, g.schema, g.object, g.column) || g.level;
}

function Section({ title, count, info, children }: { title: string; count?: number; info?: string; children: React.ReactNode }) {
  return (
    <section>
      <h4 className="flex items-center gap-1.5 text-xs font-medium text-muted">
        {title}
        {count !== undefined && <StatusBadge tone="neutral" dot={false} label={fmtNum(count)} />}
        {info && <InfoHint text={info} />}
      </h4>
      <div className="mt-1">{children}</div>
    </section>
  );
}

function PrincipalDetail({ target, pkey, onClose }: { target: string; pkey: string; onClose: () => void }) {
  const { t } = useI18n();
  const api = useApi<EntDetail>(`${ENT_API}/targets/${encodeURIComponent(target)}/principal${qs({ key: pkey })}`);
  const d = api.data;
  const none = <p className="text-sm text-muted">{t('entitlements.detail.none')}</p>;
  const grantCols: Column<EntGrantView>[] = [
    {
      key: 'priv',
      header: t('entitlements.detail.gcol.privilege'),
      className: 'whitespace-nowrap',
      render: (g) => (
        <span className="inline-flex items-center gap-1.5">
          {g.deny && <StatusBadge tone="danger" label={t('entitlements.sens.denied')} />}
          <span className="font-mono text-xs">{g.privilege}</span>
        </span>
      ),
    },
    { key: 'obj', header: t('entitlements.detail.gcol.object'), render: (g) => <span className="break-all">{grantObject(g)}</span> },
    { key: 'via', header: t('entitlements.detail.gcol.via'), className: 'text-muted', render: (g) => (g.via.length ? g.via.join(' → ') : t('entitlements.detail.direct')) },
    {
      key: 'flags',
      header: t('entitlements.detail.gcol.flags'),
      render: (g) => (
        <span className="inline-flex flex-wrap gap-1">
          {g.grantable && <StatusBadge tone="neutral" dot={false} label={t('entitlements.detail.withGrant')} />}
          {g.sensitive && <StatusBadge tone="danger" label={t('entitlements.sens.sensitiveTable')} />}
          {g.privileged && <StatusBadge tone="warn" label={t('entitlements.flag.privileged')} />}
        </span>
      ),
    },
  ];
  return (
    <Modal open wide onClose={onClose} title={d ? d.principal.name : '…'}>
      {api.error ? <ErrorBox error={api.error} onRetry={api.reload} /> : !d ? <SkeletonTable rows={6} /> : (
        <div className="space-y-4" data-testid="ent-detail">
          <MetaList
            items={[
              { label: t('entitlements.detail.kind'), value: t(`entitlements.kind.${d.principal.kind}`) },
              { label: t('entitlements.detail.scope'), value: d.principal.scope, hidden: !d.principal.scope },
              { label: t('entitlements.detail.flags'), value: <Flags p={d.principal} /> },
            ]}
          />
          {d.reasons.length > 0 && (
            <Section title={t('entitlements.detail.reasons')}>
              <ul className="space-y-1 text-sm">
                {d.reasons.map((r, i) => (
                  <li key={i} className="flex flex-wrap items-center gap-1.5">
                    <span className="text-muted">{t(`entitlements.reason.${r.kind}`)}</span>
                    <span className="font-medium">{r.detail}</span>
                    {r.via && r.via.length > 0 && <span className="text-muted">← {r.via.join(' ← ')}</span>}
                    {r.set_role && <StatusBadge tone="neutral" dot={false} label={t('entitlements.detail.setRole')} />}
                  </li>
                ))}
              </ul>
            </Section>
          )}
          <Section title={t('entitlements.detail.roles')} count={d.roles.length} info={t('entitlements.detail.rolesInfo')}>
            {d.roles.length === 0 ? none : (
              <ul className="space-y-1 text-sm">
                {d.roles.map((r) => (
                  <li key={r.key} className="flex flex-wrap items-center gap-1.5">
                    <span className="font-medium">{r.name}</span>
                    <span className="text-muted">{r.via.length ? `${r.via.join(' → ')} → ${r.name}` : t('entitlements.detail.direct')}</span>
                    {r.set_role && <StatusBadge tone="neutral" dot={false} label={t('entitlements.detail.setRole')} />}
                    {r.admin_option && <StatusBadge tone="info" label={t('entitlements.detail.admin')} />}
                  </li>
                ))}
              </ul>
            )}
          </Section>
          {d.members.length > 0 && (
            <Section title={t('entitlements.detail.members')} count={d.members.length}>
              <p className="break-all text-sm">{d.members.join(', ')}</p>
            </Section>
          )}
          <Section title={t('entitlements.detail.grants')} count={d.grants.length}>
            {d.grants.length === 0 ? none : (
              <div className="max-h-80 overflow-auto rounded-md border border-border custom-scrollbar">
                <DataTable dense stickyHeader columns={grantCols} rows={d.grants} rowKey={(g, i) => `${g.privilege}|${grantObject(g)}|${i}`} ariaLabel={t('entitlements.detail.grants')} />
              </div>
            )}
          </Section>
        </div>
      )}
    </Modal>
  );
}
