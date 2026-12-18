// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useEffect, useState } from 'react';
import { KeyRound, Play, Square } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useToast } from '@/components/ui/Toast';
import { Btn, ErrorBox, Field, Modal, NumInput, Select, Spinner, TextInput, Textarea, Toggle, apiCallRaw, fmtNum, fmtTime, useApi } from '../shared';
import { Card } from '@/components/ui/Card';
import DataTable from '@/components/ui/DataTable';
import MetaList from '@/components/ui/MetaList';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import StatusBadge, { statusTone } from '@/components/ui/StatusBadge';
import { errText } from './badges';
import TargetState from './TargetState';
import InfoHint from '@/components/ui/InfoHint';
import Stepper from '@/components/ui/Stepper';
import { useConfirm } from '../ConfirmModal';
import { PEM_PLACEHOLDER, TLS_MODES, dbSourceKey, engineLabel, errorHintKey, serviceLabelKey, type ConnectionTest, type ScanRun, type ScanTarget } from './types';

type Tab = 'connection' | 'databases' | 'settings' | 'history';

const csv = (s: string) => s.split(',').map((x) => x.trim()).filter(Boolean);

export default function ScanTargetDialog({
  target,
  initialTab,
  canEdit,
  onClose,
  onChanged,
  scanPending = false,
  onScanStarted,
}: {
  target: ScanTarget | null;
  initialTab: Tab;
  canEdit: boolean;
  onClose: () => void;
  onChanged: () => void;
  /** "Scan now" was pressed and its result is not in the list yet: the button stays "Scanning". */
  scanPending?: boolean;
  onScanStarted?: (id: string) => void;
}) {
  const { t, locale } = useI18n();
  const toast = useToast();
  const { confirm, dialog } = useConfirm();
  const [tab, setTab] = useState<Tab>(initialTab);
  const [editCreds, setEditCreds] = useState(false);
  const [user, setUser] = useState('');
  const [pass, setPass] = useState('');
  const [noAuth, setNoAuth] = useState(false); // MongoDB only: connect without authentication
  const [test, setTest] = useState<ConnectionTest | null>(null);
  const [busy, setBusy] = useState('');
  const [err, setErr] = useState('');
  const [runRows, setRunRows] = useState<number>(NaN); // sample rows for this scan only (empty = target or global setting)
  const id = target?.id || '';

  // settings form
  const [form, setForm] = useState({ host: '', port: 0, service: '', tls: 'verify', ca: '', name: '', include: '', exclude: '', content: true, rows: 0, interval: 0, enabled: true });
  useEffect(() => {
    setTab(initialTab);
    setEditCreds(false);
    setUser('');
    setPass('');
    setNoAuth(false);
    setTest(null);
    setErr('');
    if (target) {
      setForm({
        host: target.host,
        port: target.port,
        service: target.service_name,
        tls: target.tls_mode,
        ca: target.tls_ca_pem || '',
        name: target.display_name,
        include: target.include_dbs.join(', '),
        exclude: target.exclude_dbs.join(', '),
        content: target.content_scan,
        rows: target.sample_rows,
        interval: target.interval_hours,
        enabled: target.enabled,
      });
    }
    // Reset only when the target changes, so polling updates do not overwrite what the user typed.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [id, initialTab]);

  const runs = useApi<{ runs: ScanRun[] }>(tab === 'history' && id ? `/api/v1/assurance/sensitive/scan/targets/${id}/runs?limit=30` : null, tab === 'history' && target?.state === 'scanning' ? 3000 : 0);

  const call = async (key: string, method: string, path: string, body?: unknown, okMsg?: string) => {
    setBusy(key);
    setErr('');
    const r = await apiCallRaw(method, `/api/v1/assurance/sensitive/scan/targets/${id}${path}`, body);
    setBusy('');
    if (!r.ok) {
      setErr(errText(r));
      return null;
    }
    if (okMsg) toast(okMsg, 'success');
    onChanged();
    return r.json;
  };

  const runTest = async () => {
    setBusy('test');
    setErr('');
    setTest(null);
    const body = noAuth ? { no_auth: true } : user || pass ? { username: user, password: pass } : undefined;
    const r = await apiCallRaw('POST', `/api/v1/assurance/sensitive/scan/targets/${id}/test`, body);
    setBusy('');
    if (!r.ok) setErr(errText(r));
    else setTest(r.json);
  };
  const saveCreds = async () => {
    const res = await call('creds', 'PUT', '/credentials', noAuth ? { no_auth: true, scan_now: true } : { username: user, password: pass, scan_now: true });
    if (res) {
      // A scan already running is not started twice; the new account is used by the next scan.
      toast(res.scan_busy ? t('assurance.sensitive.scan.credsSavedBusy') : t('assurance.sensitive.scan.credsSaved'), 'success');
      if (res.scan_started || res.scan_busy) onScanStarted?.(id);
      setPass('');
      setUser('');
      setNoAuth(false);
      setEditCreds(false);
      setTest(null);
    }
  };
  const startScan = async () => {
    setBusy('scan');
    setErr('');
    const r = await apiCallRaw('POST', `/api/v1/assurance/sensitive/scan/targets/${id}/scan`, Number.isFinite(runRows) && runRows > 0 ? { sample_rows: runRows } : undefined);
    setBusy('');
    if (r.status === 409) {
      onScanStarted?.(id);
      toast(t('assurance.sensitive.scan.scanAlreadyRunning'), 'warning');
    } else if (!r.ok) {
      setErr(errText(r));
      return;
    } else {
      onScanStarted?.(id);
      toast(t('assurance.sensitive.scan.scanStarted'), 'success');
    }
    onChanged();
  };
  const saveSettings = async () => {
    const saved = await call(
      'settings',
      'PUT',
      '',
      { host: form.host, port: form.port, service_name: form.service, tls_mode: form.tls, tls_ca_pem: form.ca, display_name: form.name, include_dbs: csv(form.include), exclude_dbs: csv(form.exclude), content_scan: form.content, sample_rows: form.rows || 0, interval_hours: form.interval || 0, enabled: form.enabled },
      t('assurance.sensitive.scan.settingsSaved'),
    );
    // Moving host/port makes the server drop the stored password (it must not be sent to another endpoint); tell the user.
    if (saved && target?.has_password && !saved.has_password) toast(t('assurance.sensitive.scan.pwClearedOnMove'), 'warning');
  };
  const clearCreds = async () => {
    if (!(await confirm({ title: t('assurance.sensitive.scan.clearCreds'), body: t('assurance.sensitive.scan.confirmClearCreds'), confirmLabel: t('assurance.sensitive.scan.clearCreds') }))) return;
    await call('clear', 'DELETE', '/credentials', undefined, t('assurance.sensitive.scan.credsCleared'));
  };
  const del = async () => {
    if (!(await confirm({ title: t('assurance.sensitive.scan.deleteTarget'), body: t('assurance.sensitive.scan.confirmDelete'), confirmLabel: t('assurance.sensitive.scan.deleteTarget') }))) return;
    if (await call('del', 'DELETE', '', undefined, t('assurance.sensitive.scan.deleted'))) onClose();
  };

  const tabs: { id: Tab; label: string; testId: string }[] = (['connection', 'databases', 'settings', 'history'] as const).map((x) => ({
    id: x,
    label: t(`assurance.sensitive.scan.tab${x[0].toUpperCase()}${x.slice(1)}`),
    testId: `scan-target-tab-${x}`,
  }));

  const hint = (kind: string) => t(errorHintKey(kind));
  // Stored connection: a password, or (MongoDB) a connection without authentication.
  const hasCreds = !!target && (target.has_password || !!target.no_auth);
  const isMongo = target?.engine === 'mongodb';
  const canSubmit = noAuth || (!!user && !!pass);
  const showForm = canEdit && !!target && target.supported && (!hasCreds || editCreds);

  const name = target ? target.display_name || target.host : '';
  const seenDbs = (target?.seen_dbs || []).slice(0, 8).join(', ');
  // Only one filled button at a time: while the account form is open its "Save and scan" is the primary action.
  const scanVariant = showForm ? 'secondary' : 'primary';

  return (
    <>
    <Modal
      open={!!target}
      onClose={onClose}
      wide
      title={
        target ? (
          <span className="inline-flex items-center gap-2">
            {name}
            <StatusBadge tone="neutral" dot={false} label={engineLabel(target.engine)} />
          </span>
        ) : (
          ''
        )
      }
      footer={<Btn onClick={onClose}>{t('assurance.common.close')}</Btn>}
    >
      {target && (
        <>
          <SegmentedFilter label={t('assurance.sensitive.scan.targetsTitle')} value={tab} onChange={(v) => setTab(v as Tab)} options={tabs} testId="scan-target-tabs" />
          {err && <ErrorBox error={err} />}

          {tab === 'connection' && (
            <div className="space-y-3">
              <Stepper
                testId="scan-target-stepper"
                steps={[
                  { id: 'server', title: `${t('assurance.sensitive.scan.stepServer')}: ${target.host}:${target.port}`, status: 'done' },
                  { id: 'account', title: t('assurance.sensitive.scan.stepAccount'), info: t('assurance.sensitive.scan.credsHint'), status: hasCreds ? 'done' : 'todo' },
                  { id: 'tls', title: t('assurance.sensitive.scan.stepTls'), info: t('assurance.sensitive.scan.tlsHint'), status: target.tls_unprotected ? 'attention' : 'done' },
                  { id: 'test', title: t('assurance.sensitive.scan.stepTest'), status: target.state === 'failed' ? 'attention' : target.last_scan_at ? 'done' : 'todo' },
                ]}
              />
              <MetaList
                layout="grid"
                testId="scan-target-meta"
                items={[
                  { label: t('assurance.sensitive.scan.colServer'), value: <span className="font-mono">{target.host}:{target.port}</span> },
                  {
                    label: t('assurance.sensitive.scan.fTls'),
                    value: (
                      <span className="inline-flex items-center gap-1.5">
                        <span className="font-mono">{target.tls_mode}</span>
                        {target.tls_unprotected && <StatusBadge tone="danger" label={t('assurance.sensitive.scan.tlsUnprotected')} />}
                        {target.tls_unprotected && <InfoHint text={t('assurance.sensitive.scan.tlsUnprotectedHint', { m: target.tls_mode })} />}
                      </span>
                    ),
                  },
                  { label: t('assurance.sensitive.scan.colState'), value: <TargetState tg={target} /> },
                  { label: t('assurance.sensitive.scan.serverVersion'), value: target.server_version },
                  { label: t('assurance.sensitive.scan.colLastScan'), value: target.last_scan_at ? fmtTime(target.last_scan_at) : '' },
                  { label: t('assurance.sensitive.scan.nextScanLabel'), value: target.next_scan_at && target.enabled && hasCreds ? fmtTime(target.next_scan_at) : '' },
                  { label: t('assurance.sensitive.scan.logEventsLabel'), value: target.events ? fmtNum(target.events) : '' },
                  { label: t('assurance.sensitive.scan.logDbsLabel'), value: seenDbs, hidden: !target.events || !seenDbs },
                ]}
              />
              {target.state === 'failed' && (
                <div className="pt-3 border-t border-border text-sm space-y-1" data-testid="scan-target-failure">
                  <StatusBadge tone="danger" label={t('assurance.sensitive.scan.lastError', { n: target.consecutive_failures })} />
                  <div className="font-mono text-xs break-all text-foreground">{target.last_error}</div>
                  <div className="text-xs text-muted">{hint(target.last_error_kind)}</div>
                </div>
              )}
              {!target.supported && <div className="pt-3 border-t border-border text-sm text-muted">{t('assurance.sensitive.scan.unsupportedLong')}</div>}

              {target.supported && hasCreds && !editCreds && (
                <div className="pt-3 border-t border-border flex flex-wrap items-center gap-2" data-testid="scan-target-account">
                  <StatusBadge
                    tone={target.no_auth ? 'warn' : 'ok'}
                    icon={KeyRound}
                    label={target.no_auth ? t('assurance.sensitive.scan.noAuthStored') : t('assurance.sensitive.scan.credsStored', { u: target.username })}
                  />
                  <InfoHint text={target.no_auth ? t('assurance.sensitive.scan.noAuthStoredHint') : t('assurance.sensitive.scan.credsStoredHint')} />
                  {canEdit && (
                    <span className="ml-auto flex flex-wrap gap-2">
                      <Btn size="sm" onClick={() => setEditCreds(true)}>{t('assurance.sensitive.scan.changeCreds')}</Btn>
                      <Btn size="sm" onClick={runTest} loading={busy === 'test'}>{t('assurance.sensitive.scan.testConnection')}</Btn>
                      <Btn size="sm" variant="danger" onClick={clearCreds} loading={busy === 'clear'}>{t('assurance.sensitive.scan.clearCreds')}</Btn>
                    </span>
                  )}
                </div>
              )}

              {showForm && (
                <Card
                  variant="setting"
                  heading={hasCreds ? t('assurance.sensitive.scan.changeCreds') : t('assurance.sensitive.scan.enterCredentials')}
                  info={t('assurance.sensitive.scan.credsHint')}
                  guide="integrations/scan-targets/"
                  testId="scan-target-creds"
                >
                  <form
                    className="grid grid-cols-2 gap-3"
                    autoComplete="off"
                    onSubmit={(e) => {
                      e.preventDefault();
                      void saveCreds();
                    }}
                  >
                    {isMongo && (
                      <div className="col-span-2 space-y-1" data-testid="scan-no-auth">
                        <Toggle checked={noAuth} onChange={(b) => { setNoAuth(b); setTest(null); }} label={t('assurance.sensitive.scan.noAuthToggle')} />
                        {noAuth && (
                          <div className="flex items-center gap-1.5">
                            <StatusBadge tone="warn" label={t('assurance.sensitive.scan.noAuthWarn')} />
                            <InfoHint text={t('assurance.sensitive.scan.noAuthWarnInfo')} />
                          </div>
                        )}
                      </div>
                    )}
                    <Field label={t('assurance.sensitive.scan.fUser')} required={!noAuth}><TextInput value={user} autoComplete="off" onChange={(e) => setUser(e.target.value)} name="scan-user" disabled={noAuth} /></Field>
                    <Field label={t('assurance.sensitive.scan.fPass')} required={!noAuth}><TextInput type="password" value={pass} autoComplete="new-password" onChange={(e) => setPass(e.target.value)} name="scan-pass" disabled={noAuth} /></Field>
                    <div className="col-span-2 flex flex-wrap justify-end gap-2">
                      {editCreds && <Btn onClick={() => { setEditCreds(false); setPass(''); setUser(''); setNoAuth(false); }}>{t('assurance.common.cancel')}</Btn>}
                      <Btn onClick={runTest} loading={busy === 'test'} disabled={!canSubmit}>{t('assurance.sensitive.scan.testConnection')}</Btn>
                      <Btn type="submit" variant="primary" loading={busy === 'creds'} disabled={!canSubmit}>{t('assurance.sensitive.scan.saveAndScan')}</Btn>
                    </div>
                  </form>
                </Card>
              )}

              {test && (
                <div className="pt-3 border-t border-border text-sm space-y-1" data-testid="scan-test-result">
                  <StatusBadge tone={test.ok ? 'ok' : 'danger'} label={test.ok ? t('assurance.sensitive.scan.testOk', { ms: test.duration_ms }) : t('assurance.sensitive.scan.testFailed')} />
                  {test.ok ? (
                    <>
                      <div className="text-xs text-muted">{test.version}</div>
                      <div className="flex flex-wrap gap-1 pt-1">
                        {test.databases.slice(0, 16).map((d) => <StatusBadge key={d} tone="neutral" dot={false} label={d} />)}
                        {test.databases.length > 16 && <span className="text-xs text-muted">+{test.databases.length - 16}</span>}
                        {test.databases.length === 0 && <span className="text-xs text-muted">{t('assurance.sensitive.scan.noDatabasesVisible')}</span>}
                      </div>
                    </>
                  ) : (
                    <>
                      <div className="font-mono text-xs break-all text-foreground">{locale === 'en' && test.error_en ? test.error_en : test.error}</div>
                      <div className="text-xs text-muted">{hint(test.error_kind)}</div>
                    </>
                  )}
                </div>
              )}

              {canEdit && (
                <div className="flex flex-wrap items-center justify-end gap-2 pt-1">
                  {target.state === 'scanning' && <Btn onClick={() => call('cancel', 'POST', '/cancel', undefined, t('assurance.sensitive.scan.cancelRequested'))} loading={busy === 'cancel'}><Square className="w-3.5 h-3.5" /> {t('assurance.sensitive.scan.cancelScan')}</Btn>}
                  {target.source === 'auto' && (
                    <Btn onClick={() => call('ignore', 'POST', '/ignore', { ignore: target.state !== 'ignored' }, undefined)} loading={busy === 'ignore'}>
                      {target.state === 'ignored' ? t('assurance.sensitive.scan.unignore') : t('assurance.sensitive.scan.ignore')}
                    </Btn>
                  )}
                  {target.source === 'manual' && <Btn variant="danger" onClick={del} loading={busy === 'del'}>{t('assurance.sensitive.scan.deleteTarget')}</Btn>}
                  {hasCreds && target.state !== 'scanning' && target.state !== 'ignored' && !scanPending && (
                    <>
                      <span className="inline-flex items-center gap-1.5 text-xs text-muted">
                        {t('assurance.sensitive.scan.runRows')}
                        <InfoHint text={t('assurance.sensitive.scan.runRowsHint')} />
                        <span className="w-24"><NumInput value={runRows} min={10} max={10000} onChange={setRunRows} /></span>
                      </span>
                      <Btn variant={scanVariant} onClick={startScan} loading={busy === 'scan'}>
                        <Play className="w-3.5 h-3.5" /> {t('assurance.sensitive.scan.scanNow')}
                      </Btn>
                    </>
                  )}
                  {scanPending && target.state !== 'scanning' && (
                    <Btn disabled loading>
                      {t('assurance.sensitive.scan.scanning')}
                    </Btn>
                  )}
                </div>
              )}
            </div>
          )}

          {tab === 'databases' && (
            <div className="space-y-2">
              <p className="text-sm font-medium text-foreground">
                {t('assurance.sensitive.scan.tabDatabases')}
                <InfoHint text={t('assurance.sensitive.scan.databasesHint')} className="ml-1" />
              </p>
              <DataTable
                dense
                rows={target.databases}
                emptyTitle={t('assurance.sensitive.scan.noDatabases')}
                rowKey={(d) => d.name}
                columns={[
                  { key: 'name', header: t('assurance.sensitive.scan.colDatabase'), render: (d) => <span className="font-mono font-medium">{d.name}</span> },
                  { key: 'source', header: t('assurance.sensitive.scan.colSourceDb'), render: (d) => <StatusBadge tone={d.source === 'missing' ? 'warn' : 'neutral'} label={t(dbSourceKey(d.source))} /> },
                  { key: 'tables', header: t('assurance.sensitive.scan.colTables'), className: 'text-right tabular-nums', headerClassName: 'text-right', render: (d) => (d.source === 'scan' ? fmtNum(d.tables) : '—') },
                  { key: 'columns', header: t('assurance.sensitive.scan.colColumns'), className: 'text-right tabular-nums', headerClassName: 'text-right', render: (d) => (d.source === 'scan' ? fmtNum(d.columns) : '—') },
                  { key: 'sampled', header: t('assurance.sensitive.scan.colSampled'), className: 'text-right tabular-nums', headerClassName: 'text-right', render: (d) => (d.source === 'scan' ? fmtNum(d.sampled_tables) : '—') },
                  { key: 'findings', header: t('assurance.sensitive.scan.colFindings'), className: 'text-right tabular-nums', headerClassName: 'text-right', render: (d) => (d.source === 'scan' ? <span className="font-medium">{fmtNum(d.findings)}</span> : '—') },
                  { key: 'last', header: t('assurance.sensitive.scan.colLastScan'), className: 'whitespace-nowrap', render: (d) => (d.last_scan_at ? fmtTime(d.last_scan_at) : '—') },
                  { key: 'err', header: t('assurance.sensitive.scan.colError'), render: (d) => (d.last_error ? <StatusBadge tone="danger" label={t('assurance.sensitive.scan.state.failed')} title={d.last_error} /> : null) },
                ]}
              />
            </div>
          )}

          {tab === 'settings' && (
            <Card
              variant="setting"
              testId="scan-target-settings"
              footer={canEdit ? <Btn variant="primary" onClick={saveSettings} loading={busy === 'settings'}>{t('assurance.common.save')}</Btn> : undefined}
            >
              {!canEdit && <p className="text-xs text-muted">{t('assurance.sensitive.scan.readOnly')}</p>}
              <div className="grid grid-cols-2 gap-3">
                <Field label={t('assurance.sensitive.scan.fName')}><TextInput value={form.name} disabled={!canEdit} onChange={(e) => setForm({ ...form, name: e.target.value })} /></Field>
                <Field label={t('assurance.sensitive.scan.fHost')} required><TextInput value={form.host} disabled={!canEdit} onChange={(e) => setForm({ ...form, host: e.target.value })} /></Field>
                <Field label={t('assurance.sensitive.scan.fPort')} required hint={t('assurance.sensitive.scan.fPortHint', { p: target.default_port, s: (target.seen_ports || []).slice(0, 5).join(', ') || '—' })}>
                  <NumInput value={form.port} min={1} max={65535} disabled={!canEdit} onChange={(n) => setForm({ ...form, port: n })} />
                </Field>
                <Field label={t(serviceLabelKey(target.engine))}><TextInput value={form.service} disabled={!canEdit} onChange={(e) => setForm({ ...form, service: e.target.value })} /></Field>
                <Field label={t('assurance.sensitive.scan.fTls')} hint={t('assurance.sensitive.scan.tlsHint')} guide="integrations/scan-targets/">
                  <Select value={form.tls} disabled={!canEdit} onChange={(v) => setForm({ ...form, tls: v })} options={TLS_MODES.map((m) => ({ value: m, label: t(`assurance.sensitive.scan.tls.${m}`) }))} />
                </Field>
                {form.tls !== 'verify' ? (
                  <div className="flex items-center gap-1.5 self-end pb-1.5" data-testid="scan-tls-unprotected">
                    <StatusBadge tone="danger" label={t('assurance.sensitive.scan.tlsUnprotected')} />
                    <InfoHint text={t('assurance.sensitive.scan.tlsUnprotectedHint', { m: form.tls })} />
                  </div>
                ) : (
                  <div />
                )}
                {form.tls === 'verify' && (
                  <Field label={t('assurance.sensitive.scan.fTlsCa')} hint={t('assurance.sensitive.scan.fTlsCaHint')} className="col-span-2">
                    <Textarea mono rows={3} value={form.ca} disabled={!canEdit} placeholder={PEM_PLACEHOLDER} onChange={(v) => setForm({ ...form, ca: v })} />
                  </Field>
                )}
                <Field label={t('assurance.sensitive.scan.fInclude')} hint={t('assurance.sensitive.scan.fIncludeHint')}><TextInput value={form.include} disabled={!canEdit} onChange={(e) => setForm({ ...form, include: e.target.value })} /></Field>
                <Field label={t('assurance.sensitive.scan.fExclude')} hint={t('assurance.sensitive.scan.fExcludeHint')}><TextInput value={form.exclude} disabled={!canEdit} onChange={(e) => setForm({ ...form, exclude: e.target.value })} /></Field>
                <Field label={t('assurance.sensitive.scan.sSample')} hint={t('assurance.sensitive.scan.zeroGlobal')}><NumInput value={form.rows} min={0} max={1000} disabled={!canEdit} onChange={(n) => setForm({ ...form, rows: n })} /></Field>
                <Field label={t('assurance.sensitive.scan.sInterval')} hint={t('assurance.sensitive.scan.zeroGlobal')}><NumInput value={form.interval} min={0} max={720} disabled={!canEdit} onChange={(n) => setForm({ ...form, interval: n })} /></Field>
                <div className="col-span-2 flex flex-wrap gap-6">
                  <Toggle checked={form.content} disabled={!canEdit} onChange={(b) => setForm({ ...form, content: b })} label={t('assurance.sensitive.scan.sContent')} />
                  <Toggle checked={form.enabled} disabled={!canEdit} onChange={(b) => setForm({ ...form, enabled: b })} label={t('assurance.sensitive.scan.targetEnabled')} />
                </div>
              </div>
              {target.overrides.length > 0 && <p className="text-xs text-muted">{t('assurance.sensitive.scan.overridesNote', { f: target.overrides.join(', ') })}</p>}
            </Card>
          )}

          {tab === 'history' && (
            <div className="space-y-2">
              {runs.loading && !runs.data ? (
                <Spinner label={t('assurance.common.loading')} />
              ) : (
                <DataTable
                  dense
                  rows={runs.data?.runs || []}
                  emptyTitle={t('assurance.sensitive.scan.noRuns')}
                  rowKey={(r) => r.id}
                  // Runs with the same result collapse into the newest one (count + expand).
                  groupBy={{ key: (r) => `${r.status}|${r.trigger}|${r.error ? 'e' : ''}` }}
                  columns={[
                    { key: 'started', header: t('assurance.sensitive.scan.colStarted'), className: 'whitespace-nowrap', render: (r) => fmtTime(r.started_at) },
                    { key: 'duration', header: t('assurance.sensitive.scan.colDuration'), className: 'tabular-nums whitespace-nowrap', render: (r) => (r.finished_at ? t('assurance.sensitive.seconds', { n: Math.max(1, Math.round((new Date(r.finished_at).getTime() - new Date(r.started_at).getTime()) / 1000)) }) : '…') },
                    { key: 'status', header: t('assurance.alerts.colStatus'), render: (r) => <StatusBadge tone={statusTone(r.status)} label={t(`assurance.sensitive.scan.run.${r.status}`)} /> },
                    { key: 'dbs', header: t('assurance.sensitive.scan.colDatabases'), className: 'text-right tabular-nums', headerClassName: 'text-right', render: (r) => fmtNum(r.dbs) },
                    { key: 'tables', header: t('assurance.sensitive.scan.colTables'), className: 'text-right tabular-nums', headerClassName: 'text-right', render: (r) => fmtNum(r.tables) },
                    { key: 'sampled', header: t('assurance.sensitive.scan.colSampled'), className: 'text-right tabular-nums', headerClassName: 'text-right', render: (r) => (r.details?.sample_rows ? `${fmtNum(r.sampled_tables)} × ${fmtNum(r.details.sample_rows)}` : fmtNum(r.sampled_tables)) },
                    { key: 'findings', header: t('assurance.sensitive.scan.colFindings'), className: 'text-right tabular-nums', headerClassName: 'text-right', render: (r) => <b>{fmtNum(r.findings)}</b> },
                    { key: 'trigger', header: t('assurance.sensitive.scan.colTrigger'), render: (r) => (r.trigger === 'schedule' ? t('assurance.sensitive.scan.triggerSchedule') : `${t('assurance.sensitive.scan.triggerManual')} (${r.started_by})`) },
                    {
                      key: 'error',
                      header: t('assurance.sensitive.scan.colNotes'),
                      render: (r) => (
                        <div className="max-w-[300px] space-y-0.5 text-xs">
                          {r.error && <div className="break-words text-foreground">{r.error}</div>}
                          {(r.details?.warnings || []).slice(0, 3).map((w, i) => <div key={i} className="break-words text-muted">{w}</div>)}
                        </div>
                      ),
                    },
                  ]}
                />
              )}
            </div>
          )}
        </>
      )}
    </Modal>
    {/* Rendered after the target dialog so the confirmation opens above it. */}
    {dialog}
    </>
  );
}
