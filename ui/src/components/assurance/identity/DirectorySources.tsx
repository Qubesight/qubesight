// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Account directory -> Sources: LDAP state, CSV import and the "people from a database" sync sources. A database source is added with
// a short stepped dialog: connection -> query -> mapping + preview -> schedule. One primary action; explanations behind (i); warnings
// stay visible.

import React, { useCallback, useEffect, useMemo, useState } from 'react';
import Link from 'next/link';
import { Database, Download, History, Pencil, Play, Plus, Trash2, Upload } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useToast } from '@/components/ui/Toast';
import InfoHint from '@/components/ui/InfoHint';
import { Card } from '@/components/ui/Card';
import DataTable from '@/components/ui/DataTable';
import RowActions from '@/components/ui/RowActions';
import StatusBadge, { type BadgeTone } from '@/components/ui/StatusBadge';
import { pickLang } from '@/lib/briefing';
import { Btn, BtnLink, Field, Modal, NumInput, Select, Textarea, TextInput, Toggle, apiCallRaw, fmtNum, fmtRelative, fmtTime, useApi } from '../shared';
import { NoteBadge } from './Compact';
import { useConfirm } from '../ConfirmModal';
import { Disclosure } from '../Disclosure';

const BASE = '/api/v1/assurance/identity/directory';
const SRC = `${BASE}/db-sources`;

type ApiErr = { detail?: string; detail_en?: string; error?: string; error_en?: string; message?: string } | null;
type ErrText = (j: ApiErr, status: number) => string;

interface SyncCounts {
  read: number;
  create: number;
  update: number;
  unchanged: number;
  protected: number;
  errors: number;
  removed: number;
  truncated: boolean;
}

interface DbSource {
  id: number;
  name: string;
  engine: string;
  host: string;
  port: number;
  database: string;
  username: string;
  has_password: boolean;
  tls_mode: string;
  tls_unprotected: boolean;
  tls_ca_pem: string;
  query: string;
  mapping: Record<string, string>;
  source_wins: boolean;
  schedule_mode: 'off' | 'daily';
  schedule_time: string;
  next_run_at?: string | null;
  last_run_at?: string | null;
  last_state: '' | 'ok' | 'failed' | 'running';
  last_error: string;
  last_error_en: string;
  last_counts: SyncCounts;
  directory_rows: number;
  gone_rows: number;
}

interface Run {
  id: number;
  trigger: string;
  started_at: string;
  state: string;
  rows_read: number;
  created: number;
  updated: number;
  removed: number;
  row_errors: number;
  truncated: boolean;
  error: string;
  error_en: string;
}

interface PvRow {
  line: number;
  action: 'create' | 'update' | 'unchanged' | 'protected' | 'error';
  account: { db_user: string; name: string; mail: string; department: string; manager_name: string; manager_mail: string };
  error?: string;
  error_en?: string;
}

interface Preview {
  columns: string[];
  mapping: Record<string, string>;
  counts: SyncCounts;
  rows: PvRow[];
  errors: PvRow[];
  removed: { db_user: string; name: string }[];
  empty: boolean;
}

const ENGINES = ['postgresql', 'mysql', 'sqlserver', 'oracle'] as const;
const DEFAULT_PORT: Record<string, number> = { postgresql: 5432, mysql: 3306, sqlserver: 1433, oracle: 1521 };
const MAP_FIELDS = ['employee_no', 'username', 'db_user', 'name', 'first_name', 'last_name', 'mail', 'department', 'manager_ref', 'manager_name', 'manager_mail'] as const;
const TLS_MODES = ['verify', 'require', 'prefer', 'disable'] as const;

interface Draft {
  name: string;
  engine: string;
  host: string;
  port: number;
  database: string;
  username: string;
  password: string;
  tls_mode: string;
  tls_ca_pem: string;
  query: string;
  mapping: Record<string, string>;
  source_wins: boolean;
  schedule_mode: 'off' | 'daily';
  schedule_time: string;
}

const emptyDraft: Draft = { name: '', engine: 'postgresql', host: '', port: 5432, database: '', username: '', password: '', tls_mode: 'verify', tls_ca_pem: '', query: '', mapping: {}, source_wins: false, schedule_mode: 'off', schedule_time: '03:00' };

function draftOf(s: DbSource): Draft {
  return { name: s.name, engine: s.engine, host: s.host, port: s.port, database: s.database, username: s.username, password: '', tls_mode: s.tls_mode, tls_ca_pem: s.tls_ca_pem, query: s.query, mapping: { ...s.mapping }, source_wins: s.source_wins, schedule_mode: s.schedule_mode, schedule_time: s.schedule_time };
}

/** Sync counts as label/value pairs (read, new, changed, gone, errors) plus a badge when the run was cut at the row cap. */
function Counts({ c }: { c: SyncCounts }) {
  const { t } = useI18n();
  const items: [string, number][] = [
    [t('dirsrc.db.countRead'), c.read],
    [t('dirsrc.db.countNew'), c.create],
    [t('dirsrc.db.countChanged'), c.update],
    [t('dirsrc.db.countGone'), c.removed],
    [t('dirsrc.db.countErrors'), c.errors],
  ];
  return (
    <span className="inline-flex flex-wrap items-center gap-x-3 gap-y-0.5 tabular-nums">
      {items.map(([k, v]) => (
        <span key={k} className="whitespace-nowrap">
          <span className="text-muted">{k}</span> <span className="text-foreground">{fmtNum(v)}</span>
        </span>
      ))}
      {c.truncated && <StatusBadge tone="warn" label={t('dirsrc.db.cut')} />}
    </span>
  );
}

const STATE_TONE: Record<string, BadgeTone> = { ok: 'ok', failed: 'danger', running: 'running' };

/** Sources dialog: LDAP state, CSV import and the database sources. The primary action is "Add database source". */
export function SourcesDialog({ ldapOn, canWrite, errText, onClose, onImport, onChanged }: { ldapOn: boolean; canWrite: boolean; errText: ErrText; onClose: () => void; onImport: () => void; onChanged: () => void }) {
  const { t, locale } = useI18n();
  const toast = useToast();
  const { confirm, dialog } = useConfirm();
  const list = useApi<{ items: DbSource[]; can_edit: boolean }>(SRC);
  const [editing, setEditing] = useState<DbSource | null | 'new'>(null);
  const [busyId, setBusyId] = useState<number | null>(null);
  const [histId, setHistId] = useState<number | null>(null);
  const [runs, setRuns] = useState<Run[] | null>(null);
  const canEdit = canWrite && (list.data?.can_edit ?? false);
  const errOf = (tr: string, en: string) => pickLang(locale, tr, en);

  const loadRuns = useCallback(async (id: number) => {
    const r = await apiCallRaw('GET', `${SRC}/${id}/runs?limit=10`);
    setRuns(r.ok ? (r.json.items as Run[]) : []);
  }, []);
  useEffect(() => {
    if (histId !== null) void loadRuns(histId);
  }, [histId, loadRuns]);

  const syncNow = async (s: DbSource) => {
    setBusyId(s.id);
    const r = await apiCallRaw('POST', `${SRC}/${s.id}/sync`, {}, 15 * 60 * 1000);
    setBusyId(null);
    if (!r.ok) toast(errText(r.json, r.status), 'error');
    else {
      const c = r.json.counts as SyncCounts;
      toast(t('dirsrc.db.synced', { name: s.name, create: c.create, update: c.update, removed: c.removed }), 'success');
    }
    void list.reload();
    if (histId === s.id) void loadRuns(s.id);
    onChanged();
  };

  const remove = async (s: DbSource) => {
    if (!(await confirm({ title: t('dirsrc.db.deleteTitle'), body: t('dirsrc.db.deleteBody', { name: s.name, n: s.directory_rows }), confirmLabel: t('dirsrc.db.deleteConfirm') }))) return;
    const r = await apiCallRaw('DELETE', `${SRC}/${s.id}`);
    if (!r.ok) {
      toast(errText(r.json, r.status), 'error');
      return;
    }
    toast(t('dirsrc.db.deleted'), 'success');
    void list.reload();
    onChanged();
  };

  const items = list.data?.items ?? [];
  const hist = items.find((x) => x.id === histId);
  return (
    <Modal
      open
      wide
      onClose={onClose}
      title={
        <span className="inline-flex items-center gap-2">
          {t('dirsrc.title')}
          <InfoHint text={t('dirsrc.sub')} side="bottom" />
        </span>
      }
      footer={
        <>
          <Btn variant="ghost" onClick={onClose} testId="sources-close">
            {t('dirsrc.close')}
          </Btn>
          {canEdit && (
            <Btn variant="primary" onClick={() => setEditing('new')} testId="sources-add-db">
              <Plus className="w-3.5 h-3.5" /> {t('dirsrc.db.add')}
            </Btn>
          )}
        </>
      }
    >
      {dialog}
      <div className="grid grid-cols-1 sm:grid-cols-2 gap-2">
        <Card className="flex items-center gap-2 px-3 py-2 text-xs" testId="sources-ldap">
          <span className="font-medium">{t('dirsrc.ldap.title')}</span>
          <InfoHint text={t('dirsrc.ldap.info')} side="bottom" />
          <StatusBadge tone={ldapOn ? 'ok' : 'neutral'} label={ldapOn ? t('dirsrc.ldap.on') : t('dirsrc.ldap.off')} />
          <span className="flex-1" />
          <Link href="/assurance/identity?tab=directory" className="text-primary hover:underline">
            {t('dirsrc.ldap.open')}
          </Link>
        </Card>
        <Card className="flex items-center gap-2 px-3 py-2 text-xs" testId="sources-csv">
          <span className="font-medium">{t('dirsrc.csv.title')}</span>
          <InfoHint text={t('dirsrc.csv.info')} side="bottom" />
          <span className="flex-1" />
          <BtnLink href={`${BASE}/accounts/template`} download="people-list-template.csv" variant="ghost" size="sm">
            <Download className="w-3.5 h-3.5" /> {t('dirsrc.csv.template')}
          </BtnLink>
          {canWrite && (
            <Btn size="sm" variant="secondary" onClick={onImport} testId="sources-import">
              <Upload className="w-3.5 h-3.5" /> {t('dirsrc.csv.import')}
            </Btn>
          )}
        </Card>
      </div>

      <div className="flex items-center gap-2 text-xs font-medium pt-1">
        <Database className="w-3.5 h-3.5" /> {t('dirsrc.db.title')}
        <InfoHint text={t('dirsrc.db.info')} side="bottom" />
        {list.data && !canEdit && items.length > 0 && <NoteBadge tone="neutral" label={t('assurance.identity.ui85.readOnly')} text={t('dirsrc.db.readOnly')} />}
      </div>
      {list.error && !list.data && (
        <p role="alert" className="text-xs text-danger">
          {t('dirsrc.db.loadError')}
        </p>
      )}
      {list.data && items.length === 0 && (
        <p className="text-xs text-muted py-2" data-testid="sources-empty">
          {t('dirsrc.db.empty')}
        </p>
      )}
      {items.length > 0 && (
        <div className="max-h-[42vh] overflow-auto rounded-lg border border-border" data-testid="sources-list">
          <DataTable<DbSource>
            dense
            stickyHeader
            rows={items}
            rowKey={(s) => s.id}
            rowTestId="source-row"
            columns={[
              {
                key: 'name',
                header: t('dirsrc.db.colName'),
                render: (s) => (
                  <div className="min-w-0" data-testid={`source-row-${s.id}`}>
                    <div className="font-medium">{s.name}</div>
                    <div className="text-xs text-muted">{t(`dirsrc.engine.${s.engine}`)}</div>
                    {canEdit && (
                      <div className="font-mono text-xs text-muted">
                        {s.host}:{s.port}
                        {s.database ? `/${s.database}` : ''}
                      </div>
                    )}
                  </div>
                ),
              },
              {
                key: 'state',
                header: t('dirsrc.db.colLastRun'),
                render: (s) => (
                  <div className="flex flex-col items-start gap-1">
                    {s.last_state ? <StatusBadge tone={STATE_TONE[s.last_state] ?? 'neutral'} label={t(`dirsrc.db.state.${s.last_state}`)} /> : <StatusBadge tone="neutral" label={t('dirsrc.db.never')} />}
                    {s.last_run_at && <span className="text-xs text-muted" title={fmtTime(s.last_run_at)}>{fmtRelative(s.last_run_at)}</span>}
                    {s.last_state === 'failed' && (s.last_error || s.last_error_en) && (
                      <span role="alert" className="text-xs text-danger break-words" data-testid={`source-error-${s.id}`}>
                        {errOf(s.last_error, s.last_error_en)}
                      </span>
                    )}
                  </div>
                ),
              },
              {
                key: 'entries',
                header: t('dirsrc.db.colEntries'),
                render: (s) => (
                  <div className="flex flex-col items-start gap-1">
                    <span className="tabular-nums">{fmtNum(s.directory_rows)}</span>
                    {s.gone_rows > 0 && <StatusBadge tone="warn" label={t('dirsrc.pv.removed', { n: s.gone_rows })} />}
                  </div>
                ),
              },
              { key: 'counts', header: t('dirsrc.db.colCounts'), render: (s) => (s.last_state && s.last_state !== 'running' ? <Counts c={s.last_counts} /> : <span className="text-muted">—</span>) },
              {
                key: 'schedule',
                header: t('dirsrc.db.colSchedule'),
                className: 'whitespace-nowrap',
                render: (s) => (s.schedule_mode === 'daily' && s.next_run_at ? t('dirsrc.db.nextAt', { when: fmtTime(s.next_run_at) }) : t('dirsrc.db.manualOnly')),
              },
            ]}
            rowActions={(s) => (
              <RowActions
                menuLabel={t('assurance.identity.ui85.actionsFor', { name: s.name })}
                testId={`source-actions-${s.id}`}
                items={[
                  { id: 'sync', label: t('dirsrc.db.syncNow'), icon: Play, hidden: !canEdit, disabled: s.last_state === 'running' || busyId === s.id, onSelect: () => void syncNow(s), testId: `source-sync-${s.id}` },
                  { id: 'history', label: t('dirsrc.db.history'), icon: History, onSelect: () => setHistId(histId === s.id ? null : s.id), testId: `source-history-${s.id}` },
                  { id: 'edit', label: t('dirsrc.db.edit'), icon: Pencil, hidden: !canEdit, onSelect: () => setEditing(s), testId: `source-edit-${s.id}` },
                  { id: 'delete', label: t('dirsrc.db.delete'), icon: Trash2, danger: true, hidden: !canEdit, onSelect: () => void remove(s), testId: `source-delete-${s.id}` },
                ]}
              />
            )}
          />
        </div>
      )}
      {busyId !== null && <StatusBadge tone="running" label={t('dirsrc.db.state.running')} />}
      {hist && (
        <section className="space-y-1.5" data-testid={`source-runs-${hist.id}`}>
          <div className="flex items-center justify-between gap-2">
            <h4 className="text-xs font-medium text-muted">
              {t('dirsrc.db.history')}: {hist.name}
            </h4>
            <Btn size="sm" variant="ghost" onClick={() => setHistId(null)}>
              {t('dirsrc.close')}
            </Btn>
          </div>
          <div className="max-h-48 overflow-auto rounded-lg border border-border">
            <DataTable<Run>
              dense
              stickyHeader
              rows={runs ?? []}
              rowKey={(r) => r.id}
              emptyTitle={t('assurance.common.noData')}
              columns={[
                { key: 'when', header: t('dirsrc.db.histCol.when'), className: 'whitespace-nowrap', render: (r) => <span title={fmtTime(r.started_at)}>{fmtRelative(r.started_at)}</span> },
                { key: 'trigger', header: t('dirsrc.db.histCol.trigger'), render: (r) => t(`dirsrc.db.trigger.${r.trigger === 'schedule' ? 'schedule' : 'manual'}`) },
                {
                  key: 'result',
                  header: t('dirsrc.db.histCol.result'),
                  render: (r) =>
                    r.state === 'failed' ? (
                      <span className="inline-flex flex-wrap items-center gap-1.5">
                        <StatusBadge tone="danger" label={t('dirsrc.db.state.failed')} />
                        <span className="break-words text-xs">{errOf(r.error, r.error_en)}</span>
                      </span>
                    ) : (
                      <Counts c={{ read: r.rows_read, create: r.created, update: r.updated, unchanged: 0, protected: 0, errors: r.row_errors, removed: r.removed, truncated: r.truncated }} />
                    ),
                },
              ]}
            />
          </div>
        </section>
      )}
      {editing && (
        <SourceDialog
          editing={editing === 'new' ? null : editing}
          errText={errText}
          onClose={() => setEditing(null)}
          onSaved={() => {
            setEditing(null);
            void list.reload();
            onChanged();
          }}
        />
      )}
    </Modal>
  );
}

const STEPS = ['connection', 'query', 'mapping', 'schedule'] as const;

/** Short stepped source dialog: connection -> query -> mapping + preview -> schedule. */
function SourceDialog({ editing, errText, onClose, onSaved }: { editing: DbSource | null; errText: ErrText; onClose: () => void; onSaved: () => void }) {
  const { t, locale } = useI18n();
  const toast = useToast();
  const [step, setStep] = useState(0);
  const [d, setD] = useState<Draft>(editing ? draftOf(editing) : emptyDraft);
  const [err, setErr] = useState('');
  const [busy, setBusy] = useState(false);
  const [testing, setTesting] = useState(false);
  const [testMsg, setTestMsg] = useState<{ ok: boolean; text: string } | null>(null);
  const [pv, setPv] = useState<Preview | null>(null);
  const [pvBusy, setPvBusy] = useState(false);
  const set = <K extends keyof Draft>(k: K, v: Draft[K]) => {
    setD((p) => ({ ...p, [k]: v }));
    if (k !== 'name' && k !== 'schedule_mode' && k !== 'schedule_time' && k !== 'source_wins' && k !== 'mapping') {
      setPv(null);
      if (k !== 'query') setTestMsg(null);
    }
  };

  const body = useCallback(() => ({ id: editing?.id ?? 0, ...d, port: Number(d.port) || 0 }), [editing, d]);

  const test = async () => {
    setTesting(true);
    setErr('');
    setTestMsg(null);
    const r = await apiCallRaw('POST', `${SRC}/test`, body());
    setTesting(false);
    setTestMsg(r.ok ? { ok: true, text: t('dirsrc.testOk', { version: r.json.version || '' }) } : { ok: false, text: errText(r.json, r.status) });
  };

  const preview = async () => {
    setPvBusy(true);
    setErr('');
    const r = await apiCallRaw('POST', `${SRC}/preview`, body(), 15 * 60 * 1000);
    setPvBusy(false);
    if (!r.ok) {
      setPv(null);
      setErr(errText(r.json, r.status));
      return;
    }
    setPv(r.json as Preview);
  };

  const save = async () => {
    setBusy(true);
    setErr('');
    const r = editing ? await apiCallRaw('PUT', `${SRC}/${editing.id}`, body()) : await apiCallRaw('POST', SRC, body());
    setBusy(false);
    if (!r.ok) {
      setErr(errText(r.json, r.status));
      return;
    }
    toast(t('dirsrc.saved'), 'success');
    onSaved();
  };

  const connOk = d.name.trim() && d.host.trim() && d.username.trim() && Number(d.port) > 0 && (d.password || editing?.has_password) && (d.engine !== 'oracle' || d.database.trim());
  const canNext = step === 0 ? !!connOk : step === 1 ? !!d.query.trim() : step === 2 ? !!pv && !pv.empty && pv.counts.read > 0 : true;
  const mapValue = (f: string) => (f in d.mapping ? d.mapping[f] : pv?.mapping[f] || '');
  const colOptions = useMemo(() => [{ value: '', label: t('dirsrc.mapNone') }, ...(pv?.columns || []).map((c) => ({ value: c, label: c }))], [pv, t]);
  const rowErr = (r: PvRow) => pickLang(locale, r.error, r.error_en);

  const tlsWarn = d.tls_mode === 'disable' ? t('dirsrc.tls.warnPlain') : d.tls_mode !== 'verify' ? t('dirsrc.tls.warnUnverified') : '';

  return (
    <Modal
      open
      wide
      onClose={onClose}
      title={editing ? t('dirsrc.editTitle') : t('dirsrc.createTitle')}
      footer={
        <>
          <Btn variant="ghost" onClick={onClose}>
            {t('dirsrc.cancel')}
          </Btn>
          {step > 0 && (
            <Btn variant="secondary" onClick={() => setStep((s) => s - 1)} testId="source-back">
              {t('dirsrc.back')}
            </Btn>
          )}
          {step < STEPS.length - 1 ? (
            <Btn variant="primary" disabled={!canNext} onClick={() => setStep((s) => s + 1)} testId="source-next">
              {t('dirsrc.next')}
            </Btn>
          ) : (
            <Btn variant="primary" loading={busy} onClick={() => void save()} testId="source-save">
              {t('dirsrc.save')}
            </Btn>
          )}
        </>
      }
    >
      <ol className="flex items-center gap-2 text-xs" data-testid="source-steps">
        {STEPS.map((s, i) => (
          <li key={s} className={`flex items-center gap-1.5 ${i === step ? 'font-semibold text-foreground' : 'text-muted'}`} aria-current={i === step ? 'step' : undefined}>
            <span className={`w-5 h-5 rounded-full inline-flex items-center justify-center text-xs ${i === step ? 'bg-primary text-primary-foreground' : 'bg-surface-2 border border-border'}`}>{i + 1}</span>
            {t(`dirsrc.step.${s}`)}
            {i < STEPS.length - 1 && <span className="w-6 h-px bg-border" />}
          </li>
        ))}
      </ol>
      {err && (
        <div role="alert" className="text-xs text-danger break-words" data-testid="source-error">
          {err}
        </div>
      )}

      {step === 0 && (
        <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
          <Field label={t('dirsrc.f.name')} info={t('dirsrc.f.nameInfo')} required>
            <TextInput value={d.name} onChange={(e) => set('name', e.target.value)} autoFocus data-testid="source-name" />
          </Field>
          <Field label={t('dirsrc.f.engine')}>
            <Select
              value={d.engine}
              onChange={(v) => {
                setD((p) => ({ ...p, engine: v, port: DEFAULT_PORT[v] ?? p.port }));
                setPv(null);
                setTestMsg(null);
              }}
              options={ENGINES.map((e) => ({ value: e, label: t(`dirsrc.engine.${e}`) }))}
            />
          </Field>
          <Field label={t('dirsrc.f.host')} required>
            <TextInput value={d.host} onChange={(e) => set('host', e.target.value)} data-testid="source-host" />
          </Field>
          <Field label={t('dirsrc.f.port')} required>
            <NumInput value={d.port} onChange={(n) => set('port', n)} min={1} max={65535} />
          </Field>
          <Field label={t('dirsrc.f.database')} info={t('dirsrc.f.databaseInfo')} required={d.engine === 'oracle'}>
            <TextInput value={d.database} onChange={(e) => set('database', e.target.value)} data-testid="source-database" />
          </Field>
          <Field label={t('dirsrc.f.user')} info={t('dirsrc.f.userInfo')} required>
            <TextInput value={d.username} onChange={(e) => set('username', e.target.value)} autoComplete="off" data-testid="source-user" />
          </Field>
          <Field label={t('dirsrc.f.password')} required={!editing?.has_password}>
            <TextInput type="password" value={d.password} onChange={(e) => set('password', e.target.value)} autoComplete="new-password" placeholder={editing?.has_password ? t('dirsrc.f.passwordKeep') : ''} data-testid="source-password" />
          </Field>
          <Field label={t('dirsrc.f.tls')} info={t('dirsrc.f.tlsInfo')}>
            <Select value={d.tls_mode} onChange={(v) => set('tls_mode', v)} options={TLS_MODES.map((m) => ({ value: m, label: t(`dirsrc.tls.${m}`) }))} />
          </Field>
          {tlsWarn && (
            <p role="alert" className="sm:col-span-2 text-xs text-warning" data-testid="source-tls-warning">
              {tlsWarn}
            </p>
          )}
          {d.tls_mode === 'verify' && (
            <div className="sm:col-span-2">
              <Disclosure summary={t('dirsrc.f.ca')} kind="advanced" defaultOpen={!!d.tls_ca_pem}>
                <Field label={t('dirsrc.f.ca')} info={t('dirsrc.f.caInfo')}>
                  <Textarea value={d.tls_ca_pem} onChange={(v) => set('tls_ca_pem', v)} rows={4} mono />
                </Field>
              </Disclosure>
            </div>
          )}
          <div className="sm:col-span-2 flex items-center gap-3">
            <Btn variant="secondary" loading={testing} disabled={!connOk} onClick={() => void test()} testId="source-test">
              {testing ? t('dirsrc.testing') : t('dirsrc.test')}
            </Btn>
            {testMsg && (
              <span role={testMsg.ok ? 'status' : 'alert'} className={`text-xs break-words min-w-0 ${testMsg.ok ? 'text-success' : 'text-danger'}`} data-testid="source-test-result">
                {testMsg.text}
              </span>
            )}
          </div>
        </div>
      )}

      {step === 1 && (
        <div className="space-y-2">
          <Field label={t('dirsrc.f.query')} info={t('dirsrc.f.queryInfo')} required>
            <Textarea value={d.query} onChange={(v) => set('query', v)} rows={9} mono placeholder={t('dirsrc.f.queryPh')} />
          </Field>
          {d.engine === 'sqlserver' && (
            <p role="alert" className="text-xs text-warning" data-testid="source-mssql-warning">
              {t('dirsrc.warnMssql')}
            </p>
          )}
        </div>
      )}

      {step === 2 && (
        <div className="space-y-3">
          <div className="flex items-center gap-2 flex-wrap">
            <Btn variant="secondary" loading={pvBusy} onClick={() => void preview()} testId="source-preview">
              {pvBusy ? t('dirsrc.previewing') : t('dirsrc.preview')}
            </Btn>
            {pv && !pv.empty && (
              <div className="flex flex-wrap gap-1.5" data-testid="source-preview-counts">
                <StatusBadge tone="ok" label={t('dirsrc.pv.create', { n: pv.counts.create })} />
                <StatusBadge tone="info" label={t('dirsrc.pv.update', { n: pv.counts.update })} />
                <StatusBadge tone="neutral" label={t('dirsrc.pv.unchanged', { n: pv.counts.unchanged })} />
                {pv.counts.protected > 0 && <StatusBadge tone="neutral" label={t('dirsrc.pv.protected', { n: pv.counts.protected })} />}
                {pv.counts.removed > 0 && <StatusBadge tone="warn" label={t('dirsrc.pv.removed', { n: pv.counts.removed })} />}
                {pv.counts.errors > 0 && <StatusBadge tone="danger" label={t('dirsrc.pv.errors', { n: pv.counts.errors })} />}
              </div>
            )}
          </div>
          {!pv && !pvBusy && !err && <p className="text-xs text-muted">{t('dirsrc.previewHint')}</p>}
          {pv?.empty && (
            <p role="alert" className="text-xs text-warning">
              {t('dirsrc.previewEmpty')}
            </p>
          )}
          {pv && pv.counts.truncated && (
            <p role="alert" className="text-xs text-warning">
              {t('dirsrc.previewCut', { n: fmtNum(pv.counts.read) })}
            </p>
          )}
          {pv && !pv.empty && (
            <>
              <div>
                <div className="flex items-center gap-1 text-xs font-semibold mb-1">
                  {t('dirsrc.mapTitle')}
                  <InfoHint text={t('dirsrc.mapInfo')} side="bottom" />
                </div>
                <div className="grid grid-cols-2 lg:grid-cols-3 gap-x-3 gap-y-1.5" data-testid="source-mapping">
                  {MAP_FIELDS.map((f) => (
                    <label key={f} className="text-xs text-muted space-y-0.5 block">
                      <span>{t(`dirsrc.field.${f}`)}</span>
                      <Select value={mapValue(f)} onChange={(v) => set('mapping', { ...d.mapping, [f]: v })} options={colOptions} />
                    </label>
                  ))}
                </div>
              </div>
              <div className="max-h-[32vh] overflow-auto border border-border rounded-lg" data-testid="source-preview-rows">
                <table className="w-full text-xs border-collapse">
                  <thead className="sticky top-0 bg-surface-2 text-left text-muted">
                    <tr>
                      <th className="py-1.5 px-2">{t('dirsrc.pv.line')}</th>
                      <th className="py-1.5 px-2">{t('directory.col.account')}</th>
                      <th className="py-1.5 px-2">{t('dirsrc.pv.person')}</th>
                      <th className="py-1.5 px-2">{t('directory.col.mail')}</th>
                      <th className="py-1.5 px-2">{t('directory.col.department')}</th>
                      <th className="py-1.5 px-2">{t('directory.col.manager')}</th>
                      <th className="py-1.5 px-2">{t('dirsrc.pv.action')}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {pv.rows.map((r, i) => (
                      <tr key={`${r.line}-${i}`} className="border-t border-border/60 align-top">
                        <td className="py-1 px-2 tabular-nums">{r.line}</td>
                        <td className="py-1 px-2 font-semibold">{r.account.db_user}</td>
                        <td className="py-1 px-2">{r.account.name || '—'}</td>
                        <td className="py-1 px-2">{r.account.mail || '—'}</td>
                        <td className="py-1 px-2">{r.account.department || '—'}</td>
                        <td className="py-1 px-2">{r.account.manager_name || r.account.manager_mail || '—'}</td>
                        <td className="py-1 px-2">
                          {r.action === 'error' ? <span className="text-danger">{rowErr(r)}</span> : <StatusBadge tone={r.action === 'create' ? 'ok' : r.action === 'update' ? 'info' : 'neutral'} label={t(`dirsrc.pv.act.${r.action}`)} />}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
              {pv.errors.some((e) => !pv.rows.some((r) => r.line === e.line && r.account.db_user === e.account.db_user)) && (
                <div className="text-xs" data-testid="source-preview-errors">
                  <p className="font-semibold text-danger mb-0.5">{t('dirsrc.pv.problems')}</p>
                  <ul className="list-disc pl-4 space-y-0.5 text-danger">
                    {pv.errors.map((r, i) => (
                      <li key={`${r.line}-${i}`}>
                        {t('dirsrc.pv.line')} {r.line}: {r.account.db_user || '—'} — {rowErr(r)}
                      </li>
                    ))}
                  </ul>
                </div>
              )}
              {pv.removed.length > 0 && (
                <p className="text-xs text-warning" data-testid="source-preview-gone">
                  {t('dirsrc.pv.goneList')}: {pv.removed.map((p) => p.db_user).join(', ')}
                </p>
              )}
            </>
          )}
        </div>
      )}

      {step === 3 && (
        <div className="space-y-3 max-w-md">
          <Field label={t('dirsrc.f.schedule')} info={t('dirsrc.f.scheduleInfo')}>
            <Select
              value={d.schedule_mode}
              onChange={(v) => set('schedule_mode', v as 'off' | 'daily')}
              options={[
                { value: 'off', label: t('dirsrc.db.manualOnly') },
                { value: 'daily', label: t('dirsrc.f.daily') },
              ]}
            />
          </Field>
          {d.schedule_mode === 'daily' && (
            <Field label={t('dirsrc.f.time')}>
              <TextInput type="time" value={d.schedule_time} onChange={(e) => set('schedule_time', e.target.value)} data-testid="source-time" />
            </Field>
          )}
          <div className="flex items-center gap-1">
            <Toggle checked={d.source_wins} onChange={(b) => set('source_wins', b)} label={t('dirsrc.f.wins')} />
            <InfoHint text={t('dirsrc.f.winsInfo')} side="top" />
          </div>
          {d.source_wins && (
            <p role="alert" className="text-xs text-warning" data-testid="source-wins-warning">
              {t('dirsrc.warnWins')}
            </p>
          )}
        </div>
      )}
    </Modal>
  );
}
