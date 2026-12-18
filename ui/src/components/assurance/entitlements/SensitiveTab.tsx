// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Sensitive access: the tables found by the sensitive-data discovery and how many accounts can read them (left), and the "Who can read?"
// lookup (right). Clicking a table row fills the lookup with that table and runs it. Both panes scroll inside their card (one-screen rule).

import React, { useState } from 'react';
import Link from 'next/link';
import { Search, ShieldAlert } from 'lucide-react';
import { useI18n } from '@/i18n';
import Button from '@/components/ui/Button';
import DataTable, { type Column } from '@/components/ui/DataTable';
import EmptyState from '@/components/ui/EmptyState';
import MetaList from '@/components/ui/MetaList';
import { SkeletonTable } from '@/components/ui/Skeleton';
import StatusBadge from '@/components/ui/StatusBadge';
import { FitPanel } from '../fit';
import { BtnLink, ErrorBox, Field, TextInput, apiGet, fmtNum, qs, useApi } from '../shared';
import { NameCell } from './PrincipalsTab';
import { exportUrl } from './TargetBar';
import { ENT_API, objName, type EntAccess, type EntSensRow } from './types';

// Long qualified names wrap after a dot instead of mid-word.
const dotted = (name: string) => name.split('.').map((part, i, all) => (
  <React.Fragment key={i}>{part}{i < all.length - 1 && <>.<wbr /></>}</React.Fragment>
));

interface Obj { db: string; schema: string; table: string; column: string; privilege: string }
interface WhoCanResult { items: EntAccess[]; sensitive: boolean; sensitive_column: boolean }

export default function SensitiveTab({ target, canExport }: { target: string; canExport: boolean }) {
  const { t } = useI18n();
  const api = useApi<{ items: EntSensRow[]; total: number; limit: number }>(`${ENT_API}/targets/${encodeURIComponent(target)}/sensitive`);
  const [obj, setObj] = useState<Obj>({ db: '', schema: '', table: '', column: '', privilege: '' });
  const [res, setRes] = useState<WhoCanResult | null>(null);
  const [err, setErr] = useState('');
  const [busy, setBusy] = useState(false);

  const ask = async (o: Obj) => {
    if (!o.table.trim()) return;
    setBusy(true);
    setErr('');
    const r = await apiGet<WhoCanResult>(`${ENT_API}/targets/${encodeURIComponent(target)}/who-can${qs({ ...o })}`);
    setBusy(false);
    if (!r.ok) { setErr(r.error); setRes(null); return; }
    setRes(r.data);
  };
  // A picked table keeps the typed privilege and clears the column: the lookup is for the whole table.
  const pick = (r: EntSensRow) => { const o = { db: r.db, schema: r.schema, table: r.table, column: '', privilege: obj.privilege }; setObj(o); void ask(o); };
  const picked = (r: EntSensRow) => !!res && r.db === obj.db && r.schema === obj.schema && r.table === obj.table && !obj.column;

  const cols: Column<EntSensRow>[] = [
    { key: 'obj', header: t('entitlements.col.object'), render: (r) => <span className="break-words font-medium">{dotted(objName(r.db, r.schema, r.table))}</span> },
    { key: 'readers', header: t('entitlements.col.readers'), className: 'text-right', render: (r) => (r.readers ? <StatusBadge tone="danger" label={fmtNum(r.readers)} /> : '0') },
    { key: 'partial', header: t('entitlements.col.partial'), className: 'text-right tabular-nums', render: (r) => fmtNum(r.partial) },
    { key: 'direct', header: t('entitlements.col.direct'), className: 'text-right tabular-nums', render: (r) => fmtNum(r.direct) },
    { key: 'privs', header: t('entitlements.col.privileges'), render: (r) => <span className="break-words font-mono text-xs">{r.privileges.join(', ') || '—'}</span> },
  ];
  const accCols: Column<EntAccess>[] = [
    { key: 'name', header: t('entitlements.col.principal'), className: 'w-[30%]', render: (r) => <NameCell name={r.name} scope={r.scope} /> },
    {
      key: 'reason',
      header: t('entitlements.col.reason'),
      render: (r) => (
        <span className="inline-flex flex-wrap items-center gap-1.5">
          {r.denied && <StatusBadge tone="danger" label={t('entitlements.sens.denied')} />}
          <span>{t(`entitlements.sens.reason${r.reason === 'superuser' ? 'Superuser' : r.reason === 'owner' ? 'Owner' : 'Grant'}`)}</span>
          {r.grant && <span className="break-all font-mono text-xs text-muted">{r.grant.privilege} {r.grant.level === 'server' ? '*' : objName(r.grant.db, r.grant.schema, r.grant.object, r.grant.column) || r.grant.level}</span>}
          {r.partial && r.columns && <StatusBadge tone="neutral" dot={false} label={t('entitlements.sens.partialCols', { c: r.columns.join(', ') })} />}
          {r.set_role && <StatusBadge tone="neutral" dot={false} label={t('entitlements.detail.setRole')} />}
        </span>
      ),
    },
    { key: 'via', header: t('entitlements.col.via'), className: 'text-muted', render: (r) => <span className="break-words">{r.via_names?.length ? r.via_names.join(' → ') : t('entitlements.detail.direct')}</span> },
  ];
  const set = (k: keyof Obj) => (e: React.ChangeEvent<HTMLInputElement>) => setObj({ ...obj, [k]: e.target.value });

  return (
    <div className="grid gap-3 lg:grid-cols-[minmax(0,5fr)_minmax(0,6fr)] fit:flex-1 fit:min-h-0" data-testid="ent-sensitive">
      <FitPanel title={t('entitlements.tab.sensitive')} info={t('entitlements.sens.info')} className="min-w-0" bodyClassName="p-0">
        {api.error ? <ErrorBox error={api.error} onRetry={api.reload} /> : api.loading ? <SkeletonTable rows={6} /> : (api.data?.items || []).length === 0 ? (
          <EmptyState
            icon={ShieldAlert}
            title={t('entitlements.sens.none')}
            action={<Link href="/assurance/sensitive?tab=discovery" className="text-sm font-medium text-primary hover:underline">{t('entitlements.openDiscovery')}</Link>}
          />
        ) : (
          <DataTable
            columns={cols}
            rows={api.data?.items || []}
            rowKey={(r) => `${r.db}|${r.schema}|${r.table}`}
            onRowClick={pick}
            rowCurrent={picked}
            rowLabel={(r) => objName(r.db, r.schema, r.table)}
            rowTestId="ent-sensitive-row"
            stickyHeader
            dense
            ariaLabel={t('entitlements.tab.sensitive')}
          />
        )}
      </FitPanel>
      <FitPanel title={t('entitlements.sens.whoCan')} info={t('entitlements.sens.whoCanInfo')} className="min-w-0" bodyClassName="p-0"
        actions={canExport && res && obj.table ? (
          <BtnLink size="sm" href={exportUrl(target, 'who-can', { ...obj })} download testId="ent-whocan-csv">{t('entitlements.csv')}</BtnLink>
        ) : undefined}
        toolbar={
          <form className="grid grid-cols-3 items-end gap-2" onSubmit={(e) => { e.preventDefault(); void ask(obj); }}>
            <Field label={t('entitlements.sens.db')}><TextInput value={obj.db} onChange={set('db')} /></Field>
            <Field label={t('entitlements.sens.schema')}><TextInput value={obj.schema} onChange={set('schema')} /></Field>
            <Field label={t('entitlements.sens.table')} required><TextInput value={obj.table} onChange={set('table')} /></Field>
            <Field label={t('entitlements.sens.column')}><TextInput value={obj.column} onChange={set('column')} /></Field>
            {/* An empty privilege means SELECT on the server; any engine privilege name can be typed (e.g. UPDATE, DELETE). */}
            <Field label={t('entitlements.sens.privilege')}><TextInput value={obj.privilege} onChange={set('privilege')} placeholder={t('entitlements.sens.privilegePh')} data-testid="ent-whocan-privilege" /></Field>
            <Button type="submit" loading={busy} disabled={!obj.table.trim()} data-testid="ent-whocan-ask" icon={<Search className="h-3.5 w-3.5" />}>{t('entitlements.sens.ask')}</Button>
          </form>
        }>
        {err ? <div className="p-3"><ErrorBox error={err} /></div> : res && (
          <div data-testid="ent-whocan-result">
            <div className="flex flex-wrap items-center gap-3 border-b border-border px-3 py-2">
              <MetaList
                items={[
                  { label: t('entitlements.sens.canRead'), value: <span className="tabular-nums">{fmtNum(res.items.filter((x) => !x.denied).length)}</span>, testId: 'ent-whocan-count' },
                  {
                    label: t('entitlements.col.object'),
                    value: (
                      <span className="inline-flex items-center gap-1.5">
                        <span className="font-mono text-xs">{objName(obj.db, obj.schema, obj.table, obj.column)}</span>
                        {res.sensitive_column ? <StatusBadge tone="danger" label={t('entitlements.sens.sensitiveCol')} /> : res.sensitive ? <StatusBadge tone="danger" label={t('entitlements.sens.sensitiveTable')} /> : null}
                      </span>
                    ),
                  },
                ]}
              />
            </div>
            <DataTable columns={accCols} rows={res.items} rowKey={(r, i) => `${r.principal}|${i}`} emptyTitle={t('entitlements.sens.noAccess')} dense ariaLabel={t('entitlements.sens.whoCan')} />
          </div>
        )}
      </FitPanel>
    </div>
  );
}
