// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Identity & Access -> Account directory: database account -> real person. One primary action ("Add account"); unmapped accounts are
// mapped or marked as service accounts from their row; a CSV import is previewed before it is applied. Fits one screen: the two cards
// share the height and lists scroll inside them.

import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { Database, Download, Link2, Pencil, Plus, RefreshCw, Search, Server, Sparkles, Trash2, Upload } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useAuth } from '@/lib/auth';
import { pickLang } from '@/lib/briefing';
import { useToast } from '@/components/ui/Toast';
import { SkeletonTable } from '@/components/ui/Skeleton';
import InfoHint from '@/components/ui/InfoHint';
import DataTable, { type Column } from '@/components/ui/DataTable';
import RowActions from '@/components/ui/RowActions';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import StatusBadge, { type BadgeTone } from '@/components/ui/StatusBadge';
import Toolbar from '@/components/ui/Toolbar';
import { Btn, BtnLink, ErrorBox, Field, Modal, Panel, Select, TextInput, apiCallRaw, fmtNum, fmtRelative, qs, useApi, useDebounced } from '../shared';
import { useConfirm } from '../ConfirmModal';
import { Disclosure } from '../Disclosure';
import { SourcesDialog } from './DirectorySources';
import { FIT_BODY, FIT_FILL, FIT_PANEL, NoteBadge } from './Compact';

const BASE = '/api/v1/assurance/identity/directory';
const PAGE = 100;

interface DirAccount {
  id: number;
  db_user: string;
  server: string;
  db_type: string;
  client_ip: string;
  name: string;
  mail: string;
  department: string;
  manager_name: string;
  manager_mail: string;
  note: string;
  kind: 'person' | 'service' | 'shared';
  source: 'manual' | 'csv' | 'ldap' | 'db';
  source_state?: '' | 'ok' | 'not_found' | 'no_mail' | 'ambiguous' | 'gone';
  source_checked_at?: string;
  source_id?: number;
}

interface ListResp {
  items: DirAccount[];
  total: number;
  ldap_available: boolean;
  db_sources?: Record<string, string>;
}

const UN_PAGE = 25;

interface UnmappedItem {
  account: string;
  events: number;
  last_seen: string;
  servers: string[];
}

interface UnmappedResp {
  items: UnmappedItem[];
  total: number;
  all?: number;
  days: number;
  activity_available: boolean;
}

interface ImportRow {
  line: number;
  action: 'create' | 'update' | 'unchanged' | 'error';
  account: DirAccount;
  error?: string;
  error_en?: string;
}

interface ImportResp {
  rows: ImportRow[];
  summary: { create: number; update: number; unchanged: number; errors: number };
  applied: boolean;
  result?: { created: number; updated: number; unchanged: number };
}

type ApiErr = { detail?: string; detail_en?: string; error?: string; error_en?: string; message?: string } | null;

type Form = Omit<DirAccount, 'id' | 'source'> & { source: 'manual' | 'ldap' };

const emptyForm: Form = { db_user: '', server: '', db_type: '', client_ip: '', name: '', mail: '', department: '', manager_name: '', manager_mail: '', note: '', kind: 'person', source: 'manual' };

const KINDS = ['person', 'service', 'shared'] as const;
const IMPORT_TONE: Record<string, BadgeTone> = { create: 'ok', update: 'info', unchanged: 'neutral' };

/** Scope facts that are set (server, database type, client IP); none means "all servers". */
function scopeParts(a: Pick<DirAccount, 'server' | 'db_type' | 'client_ip'>): string[] {
  return [a.server, a.db_type, a.client_ip].filter(Boolean);
}

export default function AccountDirectoryTab() {
  const { t, locale } = useI18n();
  const { user } = useAuth();
  const toast = useToast();
  const { confirm, dialog } = useConfirm();
  const role = user?.role || '';
  const canWrite = role === 'admin' || role === 'access_manager';
  const canSeeUnmapped = role === 'admin' || role === 'auditor';

  const [q, setQ] = useState('');
  const [kind, setKind] = useState('');
  const [page, setPage] = useState(0);
  const dq = useDebounced(q);
  const list = useApi<ListResp>(`${BASE}/accounts${qs({ q: dq, kind, limit: PAGE, offset: page * PAGE })}`);
  const [uq, setUq] = useState('');
  const [upage, setUpage] = useState(0);
  const duq = useDebounced(uq);
  const un = useApi<UnmappedResp>(canSeeUnmapped ? `${BASE}/unmapped${qs({ q: duq, limit: UN_PAGE, offset: upage * UN_PAGE })}` : null);
  const ldapOn = !!list.data?.ldap_available;
  const dbSources = list.data?.db_sources;
  const dbNames = useMemo(() => dbSources ?? {}, [dbSources]);

  const [editing, setEditing] = useState<DirAccount | null>(null);
  const [form, setForm] = useState<Form | null>(null);
  const [importing, setImporting] = useState(false);
  const [sourcesOpen, setSourcesOpen] = useState(false);
  const [bulk, setBulk] = useState<{ q: string; start: number } | null>(null);

  const errText = useCallback((j: ApiErr, status: number) => (j ? pickLang(locale, j.detail || j.error || j.message, j.detail_en || j.error_en) : '') || `HTTP ${status}`, [locale]);

  const reloadAll = useCallback(() => {
    void list.reload();
    if (canSeeUnmapped) void un.reload();
  }, [list, un, canSeeUnmapped]);

  const openAdd = (prefill?: Partial<Form>) => {
    setEditing(null);
    setForm({ ...emptyForm, ...prefill });
  };
  const openEdit = (a: DirAccount) => {
    setEditing(a);
    setForm({ db_user: a.db_user, server: a.server, db_type: a.db_type, client_ip: a.client_ip, name: a.name, mail: a.mail, department: a.department, manager_name: a.manager_name, manager_mail: a.manager_mail, note: a.note, kind: a.kind, source: a.source === 'ldap' ? 'ldap' : 'manual' });
  };
  useEffect(() => {
    // Deep link from Automations "needs mapping" (?map=<account>&server=<server>): the add form opens prefilled with the account.
    const p = new URLSearchParams(window.location.search);
    const acc = p.get('map');
    if (acc) openAdd({ db_user: acc, server: p.get('server') || '' });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);
  const closeForm = () => {
    setForm(null);
    setEditing(null);
  };

  const markService = async (account: string) => {
    const r = await apiCallRaw('POST', `${BASE}/accounts`, { db_user: account, kind: 'service' });
    if (!r.ok) {
      toast(errText(r.json, r.status), 'error');
      return;
    }
    toast(t('directory.unmapped.serviceDone', { account }), 'success');
    reloadAll();
  };

  const remove = async (a: DirAccount) => {
    if (!(await confirm({ title: t('directory.deleteTitle'), body: t('directory.deleteBody', { account: a.db_user }), confirmLabel: t('directory.delete') }))) return;
    const r = await apiCallRaw('DELETE', `${BASE}/accounts/${a.id}`);
    if (!r.ok) {
      toast(errText(r.json, r.status), 'error');
      return;
    }
    toast(t('directory.deleted'), 'success');
    reloadAll();
  };

  const refreshFromLdap = async (a: DirAccount) => {
    const r = await apiCallRaw('POST', `${BASE}/accounts/${a.id}/ldap-refresh`, {});
    if (!r.ok) {
      toast(errText(r.json, r.status), 'error');
      return;
    }
    const j = r.json as { state: string; changed: string[] };
    if (j.state === 'not_found') toast(t('directory.refresh.gone'), 'warning');
    else if (j.state === 'no_mail' || j.state === 'ambiguous') toast(`${t(`directory.state.${j.state}`)}: ${t('directory.refresh.flagged')}`, 'warning');
    else toast(j.changed?.length ? t('directory.refresh.done', { changed: j.changed.join(', ') }) : t('directory.refresh.same'), 'success');
    reloadAll();
  };

  const columns: Column<DirAccount>[] = useMemo(
    () => [
      { key: 'db_user', header: t('directory.col.account'), render: (a) => <span className="font-medium">{a.db_user}</span> },
      {
        key: 'name',
        header: t('directory.col.person'),
        render: (a) =>
          a.name || a.mail ? (
            <div className="min-w-0">
              <div>{a.name || a.mail}</div>
              {a.name && a.mail && <div className="text-xs text-muted">{a.mail}</div>}
            </div>
          ) : (
            <span className="text-muted">—</span>
          ),
      },
      { key: 'department', header: t('directory.col.department'), render: (a) => a.department || <span className="text-muted">—</span> },
      {
        key: 'manager',
        header: t('directory.col.manager'),
        render: (a) =>
          a.manager_name || a.manager_mail ? (
            <div>
              <div>{a.manager_name || a.manager_mail}</div>
              {a.manager_name && a.manager_mail && <div className="text-xs text-muted">{a.manager_mail}</div>}
            </div>
          ) : (
            <span className="text-muted">—</span>
          ),
      },
      {
        key: 'scope',
        header: t('directory.col.scope'),
        render: (a) => {
          const p = scopeParts(a);
          return p.length ? (
            <span className="flex flex-wrap gap-1">
              {p.map((x) => (
                <span key={x} className="rounded border border-border px-1.5 py-0.5 font-mono text-xs">
                  {x}
                </span>
              ))}
            </span>
          ) : (
            <span className="text-muted">{t('directory.scopeAny')}</span>
          );
        },
      },
      { key: 'kind', header: t('directory.col.kind'), render: (a) => (a.kind === 'shared' ? <StatusBadge tone="warn" label={t('directory.kind.shared')} /> : t(`directory.kind.${a.kind}`)) },
      {
        key: 'source',
        header: t('directory.col.source'),
        render: (a) => (
          <div className="flex flex-col items-start gap-1">
            <span>{a.source === 'db' && a.source_id ? t('dirsrc.sourceNamed', { name: dbNames[String(a.source_id)] || '?' }) : t(`directory.source.${a.source}`)}</span>
            {a.source_state && a.source_state !== 'ok' && (
              <span title={a.source_checked_at ? t('directory.state.checked', { when: fmtRelative(a.source_checked_at) }) : ''} data-testid={`directory-state-${a.id}`}>
                <StatusBadge tone="warn" label={a.source_state === 'gone' ? t('dirsrc.gone') : t(`directory.state.${a.source_state}`)} />
              </span>
            )}
          </div>
        ),
      },
    ],
    [t, dbNames],
  );

  const total = list.data?.total ?? 0;
  const from = total === 0 ? 0 : page * PAGE + 1;
  const to = Math.min(total, (page + 1) * PAGE);
  const unmappedN = un.data?.total ?? 0;
  const unmappedAll = un.data?.all ?? unmappedN;
  const unFrom = unmappedN === 0 ? 0 : upage * UN_PAGE + 1;
  const unTo = Math.min(unmappedN, (upage + 1) * UN_PAGE);
  // The card stays when a search finds nothing (so the search box does not vanish); it hides only when nothing is unmapped at all.
  const showUnmapped = canSeeUnmapped && !!un.data && un.data.activity_available && unmappedAll > 0;

  return (
    <div className={`flex flex-col gap-3 ${FIT_FILL}`} data-testid="account-directory">
      {dialog}
      {showUnmapped && un.data && (
        <Panel
          rule
          title={
            <span className="inline-flex items-center gap-2">
              {t('directory.unmapped.titlePlain')}
              <StatusBadge tone="warn" label={fmtNum(unmappedAll)} testId="unmapped-count" />
            </span>
          }
          info={t('directory.unmapped.info', { days: un.data.days })}
          className={`${FIT_PANEL} fit:shrink-0 fit:max-h-[40%]`}
          bodyClassName={`p-2 ${FIT_BODY}`}
        >
          <Toolbar
            className="px-1 pb-2"
            search={{
              value: uq,
              onChange: (v) => {
                setUq(v);
                setUpage(0);
              },
              placeholder: t('directory.unmapped.search'),
              testId: 'unmapped-search',
              widthClass: 'w-64',
            }}
            meta={<span data-testid="unmapped-range">{t('directory.paging', { from: unFrom, to: unTo, total: unmappedN })}</span>}
            actions={
              <>
                {canWrite && ldapOn && (
                  <Btn size="sm" variant="secondary" disabled={un.data.items.length === 0} onClick={() => setBulk({ q: duq, start: upage * UN_PAGE })} testId="unmapped-ldap-bulk">
                    <Search className="w-3.5 h-3.5" /> {t('directory.ldapBulk.button')}
                  </Btn>
                )}
                <Btn size="sm" variant="ghost" disabled={upage === 0} onClick={() => setUpage((p) => Math.max(0, p - 1))} testId="unmapped-prev">
                  {t('directory.prev')}
                </Btn>
                <Btn size="sm" variant="ghost" disabled={unTo >= unmappedN} onClick={() => setUpage((p) => p + 1)} testId="unmapped-next">
                  {t('directory.next')}
                </Btn>
              </>
            }
          />
          {un.data.items.length === 0 ? (
            <p className="px-2 py-2 text-xs text-muted" data-testid="unmapped-nomatch">{t('directory.unmapped.noMatch')}</p>
          ) : (
            <DataTable<UnmappedItem>
              dense
              stickyHeader
              testId="directory-unmapped"
              rows={un.data.items}
              rowKey={(u) => u.account}
              onRowClick={canWrite ? (u) => openAdd({ db_user: u.account }) : undefined}
              rowLabel={(u) => u.account}
              rowActions={
                canWrite
                  ? (u) => (
                      <RowActions
                        menuLabel={t('assurance.identity.ui85.actionsFor', { name: u.account })}
                        items={[
                          { id: 'map', label: t('directory.unmapped.map'), icon: Link2, onSelect: () => openAdd({ db_user: u.account }), testId: `unmapped-map-${u.account}` },
                          { id: 'service', label: t('directory.unmapped.service'), icon: Server, onSelect: () => void markService(u.account), testId: `unmapped-service-${u.account}` },
                        ]}
                      />
                    )
                  : undefined
              }
              columns={[
                { key: 'account', header: t('directory.col.account'), render: (u) => <span className="font-medium">{u.account}</span> },
                { key: 'events', header: t('directory.unmapped.colEvents'), className: 'text-right tabular-nums', headerClassName: 'text-right', render: (u) => fmtNum(u.events) },
                { key: 'servers', header: t('directory.unmapped.colServers'), render: (u) => <span className="block max-w-[260px] truncate text-muted" title={(u.servers || []).join(', ')}>{(u.servers || []).slice(0, 2).join(', ') || t('directory.unmapped.noServer')}</span> },
                { key: 'last_seen', header: t('directory.unmapped.colLastSeen'), className: 'whitespace-nowrap text-muted', render: (u) => (u.last_seen ? fmtRelative(u.last_seen) : '—') },
              ]}
            />
          )}
        </Panel>
      )}

      <Panel
        rule
        title={
          <span className="inline-flex items-center gap-2">
            {t('directory.title')}
            {!canWrite && <NoteBadge tone="neutral" label={t('assurance.identity.ui85.readOnly')} text={t('directory.readOnly')} />}
          </span>
        }
        info={`${t('directory.sub')} ${t('directory.info')}`}
        guide="using/assurance/identity/"
        className={`${FIT_PANEL} fit:flex-1`}
        bodyClassName={`p-2 ${FIT_BODY}`}
      >
        <Toolbar
          className="px-1 pb-2"
          search={{
            value: q,
            onChange: (v) => {
              setQ(v);
              setPage(0);
            },
            placeholder: t('directory.search'),
            widthClass: 'w-64',
          }}
          segmented={
            <SegmentedFilter
              label={t('directory.col.kind')}
              value={kind || 'all'}
              onChange={(v) => {
                setKind(v === 'all' ? '' : v);
                setPage(0);
              }}
              testId="directory-kind-filter"
              options={[{ id: 'all', label: t('directory.filterAllKinds') }, ...KINDS.map((k) => ({ id: k, label: t(`directory.kind.${k}`) }))]}
            />
          }
          meta={total > 0 ? t('directory.paging', { from, to, total }) : undefined}
          actions={
            <>
              {canWrite && (
                <Btn variant="primary" onClick={() => openAdd()} testId="directory-add">
                  <Plus className="w-3.5 h-3.5" /> {t('directory.add')}
                </Btn>
              )}
              <RowActions
                menuLabel={t('assurance.identity.ui85.more')}
                testId="directory-more"
                items={[
                  { id: 'import', label: t('directory.importCsv'), icon: Upload, hidden: !canWrite, onSelect: () => setImporting(true), testId: 'directory-import' },
                  { id: 'export', label: t('directory.export'), icon: Download, href: `${BASE}/accounts/export`, download: 'account-directory.csv', testId: 'directory-export' },
                  { id: 'sources', label: t('dirsrc.button'), icon: Database, onSelect: () => setSourcesOpen(true), testId: 'directory-sources' },
                ]}
              />
            </>
          }
        />
        {list.loading && !list.data ? (
          <SkeletonTable rows={8} cols={7} className="border-0" />
        ) : list.error && !list.data ? (
          <ErrorBox error={list.error} onRetry={() => void list.reload()} />
        ) : (
          <>
            <DataTable<DirAccount>
              dense
              stickyHeader
              testId="directory-accounts"
              columns={columns}
              rows={list.data?.items ?? []}
              rowKey={(a) => a.id}
              emptyTitle={dq || kind ? t('directory.emptyFiltered') : t('directory.empty')}
              onRowClick={canWrite ? openEdit : undefined}
              rowLabel={(a) => a.db_user}
              rowActions={
                canWrite
                  ? (a) => (
                      <RowActions
                        menuLabel={t('assurance.identity.ui85.actionsFor', { name: a.db_user })}
                        items={[
                          { id: 'refresh', label: t('directory.refresh.action'), icon: RefreshCw, hidden: !(a.source === 'ldap' && ldapOn), onSelect: () => void refreshFromLdap(a), testId: `directory-refresh-${a.id}` },
                          { id: 'edit', label: t('directory.edit'), icon: Pencil, onSelect: () => openEdit(a) },
                          { id: 'delete', label: t('directory.delete'), icon: Trash2, danger: true, onSelect: () => void remove(a) },
                        ]}
                      />
                    )
                  : undefined
              }
            />
            {total > PAGE && (
              <div className="flex items-center justify-end gap-2 px-2 py-2 text-xs text-muted">
                <span>{t('directory.paging', { from, to, total })}</span>
                <Btn size="sm" variant="ghost" disabled={page === 0} onClick={() => setPage((p) => Math.max(0, p - 1))}>
                  {t('directory.prev')}
                </Btn>
                <Btn size="sm" variant="ghost" disabled={to >= total} onClick={() => setPage((p) => p + 1)}>
                  {t('directory.next')}
                </Btn>
              </div>
            )}
          </>
        )}
      </Panel>

      {form && (
        <AccountDialog
          editing={editing}
          initial={form}
          ldapOn={ldapOn}
          errText={errText}
          onClose={closeForm}
          onSaved={() => {
            closeForm();
            reloadAll();
          }}
        />
      )}
      {sourcesOpen && (
        <SourcesDialog
          ldapOn={ldapOn}
          canWrite={canWrite}
          errText={errText}
          onClose={() => setSourcesOpen(false)}
          onImport={() => {
            setSourcesOpen(false);
            setImporting(true);
          }}
          onChanged={reloadAll}
        />
      )}
      {bulk && (
        <LdapBulkDialog
          q={bulk.q}
          start={bulk.start}
          errText={errText}
          onSaved={(n) => {
            toast(t('directory.ldapBulk.saved', { n }), 'success');
            reloadAll();
          }}
          onClose={() => setBulk(null)}
        />
      )}
      {importing && (
        <ImportDialog
          errText={errText}
          locale={locale}
          onClose={() => setImporting(false)}
          onDone={() => {
            setImporting(false);
            reloadAll();
          }}
        />
      )}
    </div>
  );
}

function AccountDialog({ editing, initial, ldapOn, errText, onClose, onSaved }: { editing: DirAccount | null; initial: Form; ldapOn: boolean; errText: (j: ApiErr, s: number) => string; onClose: () => void; onSaved: () => void }) {
  const { t } = useI18n();
  const toast = useToast();
  const [f, setF] = useState<Form>(initial);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  const set = (k: keyof Form) => (e: React.ChangeEvent<HTMLInputElement>) => setF((p) => ({ ...p, [k]: e.target.value }));

  const suggest = async () => {
    setErr('');
    if (!f.db_user.trim()) {
      setErr(t('directory.form.ldapNeedsAccount'));
      return;
    }
    const r = await apiCallRaw('GET', `${BASE}/ldap-suggest${qs({ account: f.db_user.trim() })}`, undefined, 120000, { maxRetries: 0 }); // one request: a user action, no automatic retry on 5xx
    if (!r.ok) {
      setErr(r.status === 404 ? t('directory.form.ldapNone') : errText(r.json, r.status));
      return;
    }
    const p = r.json || {};
    setF((x) => ({ ...x, name: p.name || x.name, mail: p.mail || x.mail, department: p.department || x.department, manager_name: p.manager_name || x.manager_name, manager_mail: p.manager_mail || x.manager_mail, source: 'ldap' }));
    toast(t('directory.form.ldapFilled'), 'success');
  };

  const save = async () => {
    setBusy(true);
    setErr('');
    const body = { ...f };
    const r = editing ? await apiCallRaw('PUT', `${BASE}/accounts/${editing.id}`, body) : await apiCallRaw('POST', `${BASE}/accounts`, body);
    setBusy(false);
    if (!r.ok) {
      setErr(errText(r.json, r.status));
      return;
    }
    toast(editing ? t('directory.saved') : t('directory.created'), 'success');
    onSaved();
  };

  return (
    <Modal
      open
      onClose={onClose}
      title={editing ? t('directory.form.editTitle') : t('directory.form.addTitle')}
      footer={
        <>
          <Btn variant="ghost" onClick={onClose}>
            {t('directory.form.cancel')}
          </Btn>
          <Btn variant="primary" onClick={() => void save()} loading={busy} disabled={!f.db_user.trim()} testId="directory-save">
            {t('directory.form.save')}
          </Btn>
        </>
      }
    >
      {err && (
        <div role="alert" className="text-xs text-danger" data-testid="directory-form-error">
          {err}
        </div>
      )}
      <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
        <Field label={t('directory.form.account')} info={t('directory.form.accountInfo')} required>
          <TextInput value={f.db_user} onChange={set('db_user')} autoFocus data-testid="directory-field-account" />
        </Field>
        <Field label={t('directory.form.kind')} info={t('directory.form.kindInfo')}>
          <Select value={f.kind} onChange={(v) => setF((p) => ({ ...p, kind: v as Form['kind'] }))} options={KINDS.map((k) => ({ value: k, label: t(`directory.kind.${k}`) }))} />
        </Field>
        <Field label={t('directory.form.name')}>
          <TextInput value={f.name} onChange={set('name')} data-testid="directory-field-name" />
        </Field>
        <Field label={t('directory.form.mail')}>
          <TextInput type="email" value={f.mail} onChange={set('mail')} data-testid="directory-field-mail" />
        </Field>
        <Field label={t('directory.form.department')}>
          <TextInput value={f.department} onChange={set('department')} />
        </Field>
        <span className="hidden sm:block" />
        <Field label={t('directory.form.managerName')}>
          <TextInput value={f.manager_name} onChange={set('manager_name')} />
        </Field>
        <Field label={t('directory.form.managerMail')}>
          <TextInput type="email" value={f.manager_mail} onChange={set('manager_mail')} />
        </Field>
      </div>
      <Disclosure summary={t('directory.form.more')} kind="advanced" defaultOpen={!!(initial.server || initial.db_type || initial.client_ip || initial.note) || f.kind === 'shared'}>
        <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
          <Field label={t('directory.form.server')} info={t('directory.form.serverInfo')}>
            <TextInput value={f.server} onChange={set('server')} />
          </Field>
          <Field label={t('directory.form.dbType')} info={t('directory.form.dbTypeInfo')}>
            <TextInput value={f.db_type} onChange={set('db_type')} />
          </Field>
          <Field label={t('directory.form.clientIp')} info={t('directory.form.clientIpInfo')}>
            <TextInput value={f.client_ip} onChange={set('client_ip')} data-testid="directory-field-ip" />
          </Field>
          <Field label={t('directory.form.note')}>
            <TextInput value={f.note} onChange={set('note')} />
          </Field>
        </div>
      </Disclosure>
      {ldapOn && (
        <div>
          <Btn variant="ghost" size="sm" onClick={() => void suggest()} testId="directory-ldap-suggest">
            <Sparkles className="w-3 h-3" /> {t('directory.form.ldap')}
          </Btn>
        </div>
      )}
    </Modal>
  );
}

function ImportDialog({ errText, locale, onClose, onDone }: { errText: (j: ApiErr, s: number) => string; locale: string; onClose: () => void; onDone: () => void }) {
  const { t } = useI18n();
  const toast = useToast();
  const fileRef = useRef<HTMLInputElement>(null);
  const [csv, setCsv] = useState('');
  const [prev, setPrev] = useState<ImportResp | null>(null);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');

  const preview = async (text: string) => {
    setBusy(true);
    setErr('');
    setPrev(null);
    const r = await apiCallRaw('POST', `${BASE}/accounts/import`, { csv: text, apply: false });
    setBusy(false);
    if (!r.ok) {
      setErr(errText(r.json, r.status));
      return;
    }
    setPrev(r.json as ImportResp);
  };

  const onFile = async (e: React.ChangeEvent<HTMLInputElement>) => {
    const file = e.target.files?.[0];
    if (!file) return;
    const text = await file.text();
    setCsv(text);
    void preview(text);
    e.target.value = '';
  };

  const apply = async () => {
    setBusy(true);
    const r = await apiCallRaw('POST', `${BASE}/accounts/import`, { csv, apply: true });
    setBusy(false);
    if (!r.ok) {
      setErr(errText(r.json, r.status));
      return;
    }
    const res = (r.json as ImportResp).result;
    toast(t('directory.import.done', { created: res?.created ?? 0, updated: res?.updated ?? 0 }), 'success');
    if ((r.json as ImportResp).summary.errors > 0) toast(t('directory.import.skipped', { n: (r.json as ImportResp).summary.errors }), 'warning');
    onDone();
  };

  const s = prev?.summary;
  const valid = s ? s.create + s.update + s.unchanged : 0;
  const changes = s ? s.create + s.update : 0;
  // Rows with errors come first; the list is kept short (at most 100 rows).
  const rows = useMemo(() => {
    if (!prev) return [];
    return [...prev.rows].sort((a, b) => Number(b.action === 'error') - Number(a.action === 'error')).slice(0, 100);
  }, [prev]);

  return (
    <Modal
      open
      wide
      onClose={onClose}
      title={t('directory.import.title')}
      footer={
        <>
          <Btn variant="ghost" onClick={onClose}>
            {t('directory.import.close')}
          </Btn>
          <Btn variant="primary" onClick={() => void apply()} loading={busy} disabled={!prev || changes === 0} testId="directory-import-apply">
            {t('directory.import.apply', { n: changes })}
          </Btn>
        </>
      }
    >
      <div className="flex items-center gap-2">
        <input ref={fileRef} type="file" accept=".csv,text/csv,text/plain" className="sr-only" onChange={(e) => void onFile(e)} data-testid="directory-import-file" aria-label={t('directory.import.pick')} />
        <Btn variant="secondary" onClick={() => fileRef.current?.click()} loading={busy && !prev}>
          <Upload className="w-3.5 h-3.5" /> {t('directory.import.pick')}
        </Btn>
        <InfoHint text={t('directory.import.info')} side="bottom" />
        <BtnLink href={`${BASE}/accounts/template`} download="people-list-template.csv" variant="ghost" testId="directory-template">
          <Download className="w-3.5 h-3.5" /> {t('directory.import.template')}
        </BtnLink>
      </div>
      {err && (
        <div role="alert" className="text-xs text-danger" data-testid="directory-import-error">
          {err}
        </div>
      )}
      {prev && s && (
        <>
          <div className="flex flex-wrap gap-2" data-testid="directory-import-summary">
            <StatusBadge tone="ok" label={t('directory.import.create', { n: s.create })} />
            <StatusBadge tone="info" label={t('directory.import.update', { n: s.update })} />
            <StatusBadge tone="neutral" label={t('directory.import.unchanged', { n: s.unchanged })} />
            {s.errors > 0 && <StatusBadge tone="danger" label={t('directory.import.errors', { n: s.errors })} />}
          </div>
          {valid === 0 && <div role="alert" className="text-xs text-danger">{t('directory.import.noValid')}</div>}
          <div className="max-h-[40vh] overflow-auto border border-border rounded-lg">
            <table className="w-full text-xs border-collapse">
              <thead>
                <tr className="text-left text-muted border-b border-border">
                  <th className="py-1.5 px-2">{t('directory.import.line')}</th>
                  <th className="py-1.5 px-2">{t('directory.col.account')}</th>
                  <th className="py-1.5 px-2">{t('directory.col.person')}</th>
                  <th className="py-1.5 px-2">{t('directory.col.mail')}</th>
                  <th className="py-1.5 px-2">{t('directory.import.action')}</th>
                </tr>
              </thead>
              <tbody>
                {rows.map((r) => (
                  <tr key={r.line} className="border-b border-border/60 align-top">
                    <td className="py-1 px-2 tabular-nums">{r.line}</td>
                    <td className="py-1 px-2 font-semibold">{r.account.db_user}</td>
                    <td className="py-1 px-2">{r.account.name}</td>
                    <td className="py-1 px-2">{r.account.mail}</td>
                    <td className="py-1 px-2">
                      {r.action === 'error' ? (
                        <span className="text-danger">{pickLang(locale, r.error, r.error_en)}</span>
                      ) : (
                        <StatusBadge tone={IMPORT_TONE[r.action] ?? 'neutral'} label={t(`directory.import.act.${r.action}`)} />
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
            {prev.rows.length > rows.length && <div className="px-2 py-1.5 text-xs text-muted">{t('directory.import.more', { n: prev.rows.length - rows.length })}</div>}
          </div>
        </>
      )}
    </Modal>
  );
}

interface BulkItem { account: string; found: boolean; reason?: string; lookup?: string; name?: string; mail?: string; department?: string; manager_name?: string; manager_mail?: string; saved?: boolean }
interface BulkResp { items: BulkItem[]; looked: number; found: number; capped: number; out_of_budget: number; unreachable: number; cap: number; saved?: number }

/** Bulk LDAP lookup of unmapped accounts: preview table -> confirm -> save (source ldap). The server repeats the lookup on save.
 *  At most UN_PAGE accounts per round; "Next 25" walks all pages without closing the dialog. */
function LdapBulkDialog({ q, start, errText, onClose, onSaved }: { q: string; start: number; errText: (j: ApiErr, s: number) => string; onClose: () => void; onSaved: (n: number) => void }) {
  const { t } = useI18n();
  const [cursor, setCursor] = useState(start);
  const [page, setPage] = useState<{ accounts: string[]; total: number } | null>(null);
  const [res, setRes] = useState<BulkResp | null>(null);
  const [err, setErr] = useState('');
  const [busy, setBusy] = useState(false);
  React.useEffect(() => {
    let alive = true;
    setPage(null);
    setRes(null);
    setErr('');
    (async () => {
      const u = await apiCallRaw('GET', `${BASE}/unmapped${qs({ q, limit: UN_PAGE, offset: cursor })}`);
      if (!alive) return;
      if (!u.ok) {
        setErr(errText(u.json, u.status));
        return;
      }
      const accounts = ((u.json?.items || []) as { account: string }[]).map((x) => x.account);
      const total = (u.json?.total ?? accounts.length) as number;
      setPage({ accounts, total });
      if (accounts.length === 0) return;
      const r = await apiCallRaw('POST', `${BASE}/ldap-bulk`, { accounts, apply: false });
      if (!alive) return;
      if (!r.ok) setErr(errText(r.json, r.status));
      else setRes(r.json as BulkResp);
    })();
    return () => { alive = false; };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [cursor]);
  const pageN = page?.accounts.length ?? 0;
  const hasMore = !!page && cursor + pageN < page.total;
  const save = async () => {
    setBusy(true);
    const r = await apiCallRaw('POST', `${BASE}/ldap-bulk`, { accounts: (res?.items || []).filter((x) => x.found).map((x) => x.account), apply: true });
    setBusy(false);
    if (!r.ok) {
      setErr(errText(r.json, r.status));
      return;
    }
    const n = (r.json as BulkResp).saved ?? 0;
    onSaved(n);
    // Saved accounts leave the unmapped list, so the cursor only moves by the ones left: no account is skipped.
    setCursor((c) => c + pageN - n);
  };
  const next = () => setCursor((c) => c + pageN);
  return (
    <Modal
      open
      wide
      onClose={onClose}
      title={<span className="inline-flex items-center gap-2">{t('directory.ldapBulk.title')}<InfoHint text={t('directory.ldapBulk.info')} side="bottom" /></span>}
      footer={
        <>
          <Btn onClick={onClose}>{t('directory.ldapBulk.close')}</Btn>
          <Btn disabled={!res || !hasMore || busy} onClick={next} testId="ldap-bulk-next">
            {t('directory.ldapBulk.next', { n: UN_PAGE })}
          </Btn>
          <Btn variant="primary" loading={busy} disabled={!res || res.found === 0} onClick={() => void save()} testId="ldap-bulk-save">
            {t('directory.ldapBulk.save', { n: res?.found ?? 0 })}
          </Btn>
        </>
      }
    >
      {!res && !err && !(page && pageN === 0) && <p className="text-xs text-muted">{t('directory.ldapBulk.loading')}</p>}
      {page && pageN === 0 && !err && <p role="status" className="text-xs text-muted" data-testid="ldap-bulk-none">{t('directory.ldapBulk.none')}</p>}
      {err && <p role="alert" className="text-xs text-danger">{err}</p>}
      {res && page && (
        <div className="space-y-2" data-testid="ldap-bulk-preview">
          <p role="status" className="text-xs text-muted" data-testid="ldap-bulk-scope">
            {hasMore
              ? t('directory.ldapBulk.scope', { n: res.looked, total: page.total, from: cursor + 1, to: cursor + pageN, step: UN_PAGE })
              : t('directory.ldapBulk.scopeLast', { total: page.total, from: cursor + 1, to: cursor + pageN })}
          </p>
          {res.capped > 0 && <p role="status" className="text-xs text-warning">{t('directory.ldapBulk.capped', { n: res.cap, m: res.capped })}</p>}
          {res.out_of_budget > 0 && <p role="status" className="text-xs text-warning">{t('directory.ldapBulk.budget', { m: res.out_of_budget })}</p>}
          {res.unreachable > 0 && <p role="status" className="text-xs text-warning">{t('directory.ldapBulk.down', { n: res.unreachable })}</p>}
          <div className="max-h-[50vh] overflow-auto rounded-lg border border-border">
            <table className="w-full text-xs">
              <thead className="sticky top-0 bg-surface-2 text-left text-muted">
                <tr>
                  <th className="py-1.5 px-2">{t('directory.ldapBulk.account')}</th>
                  <th className="py-1.5 px-2">{t('directory.ldapBulk.person')}</th>
                  <th className="py-1.5 px-2">{t('directory.ldapBulk.mail')}</th>
                  <th className="py-1.5 px-2">{t('directory.ldapBulk.department')}</th>
                  <th className="py-1.5 px-2">{t('directory.ldapBulk.manager')}</th>
                </tr>
              </thead>
              <tbody>
                {res.items.map((x) => (
                  <tr key={x.account} className="border-t border-border/60" data-testid={`ldap-bulk-row-${x.account}`}>
                    <td className="py-1 px-2 font-semibold">{x.account}</td>
                    {x.found ? (
                      <>
                        <td className="py-1 px-2">{x.name || '—'}</td>
                        <td className="py-1 px-2">{x.mail}</td>
                        <td className="py-1 px-2">{x.department || '—'}</td>
                        <td className="py-1 px-2">{x.manager_name || x.manager_mail || '—'}</td>
                      </>
                    ) : (
                      <td className="py-1 px-2 text-muted" colSpan={4}>{t(`directory.ldapBulk.reason.${x.reason || 'ldap_not_found'}`)}</td>
                    )}
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </div>
      )}
    </Modal>
  );
}
