// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useMemo, useState } from 'react';
import { Pencil, Trash2 } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useToast } from '@/components/ui/Toast';
import InfoHint from '@/components/ui/InfoHint';
import RowActions from '@/components/ui/RowActions';
import StatusBadge, { statusTone } from '@/components/ui/StatusBadge';
import { useConfirm } from '../ConfirmModal';
import { Btn, ErrorBox, Field, Modal, NumInput, Select, Spinner, Table, TextInput, Toggle, apiCallRaw, fmtNum, fmtTime, useApi } from '../shared';

// Source Health -> Login heartbeat. QubeSight makes a deliberately failing login to a monitored database (fixed user name, a random
// password that is never stored); when the failed-login audit record reaches QubeSight, the whole audit path is proven.

export type HeartbeatState = 'off' | 'pending' | 'ok' | 'missing' | 'unreachable' | 'account';

interface HeartbeatTarget {
  id: number;
  asset: string;
  engine: string;
  host: string;
  port: number;
  service: string;
  tls: string;
  enabled: boolean;
  interval_minutes: number;
  last_attempt_at: string | null;
  last_attempt_result: string;
  last_seen_at: string | null;
  last_error: string;
  heartbeat_seen: number;
  consecutive_unreachable: number;
  state: HeartbeatState;
}

interface Prefill {
  asset: string;
  engine: string;
  host: string;
  port: number;
  service: string;
}

const ENGINE_LABEL: Record<string, string> = { postgresql: 'PostgreSQL', mysql: 'MySQL / MariaDB', sqlserver: 'SQL Server', oracle: 'Oracle', mongodb: 'MongoDB', couchbase: 'Couchbase' };

type ApiErr = { status: number; json?: { error?: string; error_en?: string; detail?: string; detail_en?: string } | null };
const errText = (r: ApiErr, locale: string) =>
  (locale === 'en' ? r.json?.error_en || r.json?.detail_en : '') || r.json?.error || r.json?.detail || `HTTP ${r.status}`;

type FormState = { id?: number; asset: string; engine: string; host: string; port: number; service: string; tls: string; enabled: boolean; interval_minutes: number };

function HeartbeatForm({ initial, assets, prefill, engines, onCancel, onSaved }: { initial: FormState; assets: string[]; prefill: Prefill[]; engines: string[]; onCancel: () => void; onSaved: () => void }) {
  const { t, locale } = useI18n();
  const toast = useToast();
  const [f, setF] = useState<FormState>(initial);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const set = (p: Partial<FormState>) => setF((cur) => ({ ...cur, ...p }));
  const known = prefill.filter((p) => p.asset === f.asset || p.host === f.asset);
  const save = async () => {
    setBusy(true);
    setError('');
    const body = { asset: f.asset, engine: f.engine, host: f.host, port: f.port, service: f.service, tls: f.tls, enabled: f.enabled, interval_minutes: f.interval_minutes };
    const r = f.id ? await apiCallRaw('PUT', `/api/v1/assurance/sources/heartbeats/${f.id}`, body) : await apiCallRaw('POST', '/api/v1/assurance/sources/heartbeats', body);
    setBusy(false);
    if (!r.ok) {
      setError(errText(r, locale));
      return;
    }
    toast(t('assurance.sources.heartbeat.saved'), 'success');
    onSaved();
  };
  return (
    <div className="space-y-3" data-testid="hb-form">
      {error && (
        <div role="alert" data-testid="hb-form-error">
          <ErrorBox error={error} />
        </div>
      )}
      <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
        <Field label={t('assurance.sources.heartbeat.asset')} info={t('assurance.sources.heartbeat.assetHint')}>
          <TextInput value={f.asset} onChange={(e) => set({ asset: e.target.value })} list="hb-assets" data-testid="hb-asset" />
          <datalist id="hb-assets">
            {assets.map((a) => (
              <option key={a} value={a} />
            ))}
          </datalist>
        </Field>
        <Field label={t('assurance.sources.heartbeat.engine')} info={t('assurance.sources.heartbeat.noDriver')}>
          <Select value={f.engine} onChange={(v) => set({ engine: v })} options={engines.map((e) => ({ value: e, label: ENGINE_LABEL[e] || e }))} />
        </Field>
        <Field label={t('assurance.sources.heartbeat.host')}>
          <TextInput value={f.host} onChange={(e) => set({ host: e.target.value })} data-testid="hb-host" />
        </Field>
        <Field label={t('assurance.sources.heartbeat.port')}>
          <NumInput value={f.port} onChange={(n) => set({ port: n })} min={0} max={65535} />
        </Field>
        <Field label={t('assurance.sources.heartbeat.service')} info={t('assurance.sources.heartbeat.serviceHint')}>
          <TextInput value={f.service} onChange={(e) => set({ service: e.target.value })} />
        </Field>
        <Field label={t('assurance.sources.heartbeat.tls')}>
          <Select value={f.tls} onChange={(v) => set({ tls: v })} options={['disable', 'prefer', 'require', 'verify'].map((v) => ({ value: v, label: v }))} />
        </Field>
        <Field label={t('assurance.sources.heartbeat.interval')}>
          <NumInput value={f.interval_minutes} onChange={(n) => set({ interval_minutes: n })} min={5} max={120} />
        </Field>
        <div className="flex items-end pb-1">
          <Toggle checked={f.enabled} onChange={(b) => set({ enabled: b })} label={t('assurance.sources.heartbeat.enabled')} />
        </div>
        {known.length > 0 && (
          <div className="flex items-end pb-1">
            <Btn size="sm" variant="ghost" onClick={() => set({ engine: known[0].engine, host: known[0].host, port: known[0].port, service: known[0].service || f.service })} testId="hb-prefill">
              {t('assurance.sources.heartbeat.prefill')}
            </Btn>
          </div>
        )}
      </div>
      <div className="flex justify-end gap-2">
        <Btn onClick={onCancel}>{t('assurance.common.cancel')}</Btn>
        <Btn variant="primary" onClick={() => void save()} disabled={!f.asset.trim() || !f.host.trim()} loading={busy} testId="hb-save">
          {t('assurance.common.save')}
        </Btn>
      </div>
    </div>
  );
}

function HeartbeatSettings() {
  const { t, locale } = useI18n();
  const toast = useToast();
  const { data, reload } = useApi<{ extra_client_ips: string[]; client_ips: string[] }>('/api/v1/assurance/sources/heartbeats/settings');
  const [text, setText] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const value = text ?? (data?.extra_client_ips || []).join(', ');
  const save = async () => {
    setBusy(true);
    const ips = value.split(/[\s,;]+/).map((s) => s.trim()).filter(Boolean);
    const r = await apiCallRaw('PUT', '/api/v1/assurance/sources/heartbeats/settings', { extra_client_ips: ips });
    setBusy(false);
    if (!r.ok) {
      toast(errText(r, locale), 'error');
      return;
    }
    setText(null);
    toast(t('assurance.sources.heartbeat.settings.saved'), 'success');
    void reload();
  };
  return (
    <div className="border-t border-border pt-3 space-y-1" data-testid="hb-settings">
      <div className="flex items-end gap-2">
        <Field label={t('assurance.sources.heartbeat.settings.extra')} info={t('assurance.sources.heartbeat.settings.extraHint')} className="flex-1">
          <TextInput value={value} onChange={(e) => setText(e.target.value)} placeholder="203.0.113.10" data-testid="hb-extra-ips" />
        </Field>
        <Btn onClick={() => void save()} loading={busy} disabled={text === null} testId="hb-settings-save">
          {t('assurance.common.save')}
        </Btn>
      </div>
      {!!data?.client_ips?.length && <p className="text-xs text-muted break-all">{t('assurance.sources.heartbeat.settings.current', { list: data.client_ips.join(', ') })}</p>}
    </div>
  );
}

/** Login heartbeat dialog. assets: the sources listed in Source Health (offered when picking a source). */
export function HeartbeatModal({ assets, isAdmin, onClose, onChanged }: { assets: string[]; isAdmin: boolean; onClose: () => void; onChanged: () => void }) {
  const { t, locale } = useI18n();
  const toast = useToast();
  const { confirm, dialog } = useConfirm();
  const { data, loading, error, reload } = useApi<{ targets: HeartbeatTarget[]; engines: string[]; prefill: Prefill[]; user: string }>('/api/v1/assurance/sources/heartbeats', 30000);
  const [form, setForm] = useState<FormState | null>(null);
  const [trying, setTrying] = useState(0);
  const user = data?.user || 'qubesightheartbeat';
  const engines = useMemo(() => data?.engines || Object.keys(ENGINE_LABEL), [data]);
  const changed = () => {
    void reload();
    onChanged();
  };
  const tryNow = async (h: HeartbeatTarget) => {
    setTrying(h.id);
    const r = await apiCallRaw('POST', `/api/v1/assurance/sources/heartbeats/${h.id}/try`, {}, 30000);
    setTrying(0);
    if (!r.ok) {
      toast(errText(r, locale), 'error');
      return;
    }
    const res = String(r.json?.result || 'other');
    const msg = t(`assurance.sources.heartbeat.results.${res}`);
    toast(r.json?.error && res !== 'auth_failed' ? `${msg} ${r.json.error}` : msg, res === 'auth_failed' ? 'success' : 'error');
    changed();
  };
  const remove = async (h: HeartbeatTarget) => {
    if (!(await confirm({ title: t('assurance.sources.heartbeat.deleteTitle', { asset: h.asset }), body: t('assurance.sources.heartbeat.deleteBody'), confirmLabel: t('assurance.common.delete') }))) return;
    const r = await apiCallRaw('DELETE', `/api/v1/assurance/sources/heartbeats/${h.id}`);
    if (!r.ok) {
      toast(errText(r, locale), 'error');
      return;
    }
    toast(t('assurance.sources.heartbeat.deleted'), 'success');
    changed();
  };
  return (
    <Modal
      open
      wide
      onClose={onClose}
      title={t('assurance.sources.heartbeat.title')}
      footer={
        <>
          {isAdmin && !form && (
            <Btn variant="primary" onClick={() => setForm({ asset: '', engine: engines[0] || 'postgresql', host: '', port: 0, service: '', tls: 'disable', enabled: true, interval_minutes: 20 })} testId="hb-add">
              {t('assurance.sources.heartbeat.add')}
            </Btn>
          )}
          <Btn onClick={onClose}>{t('assurance.common.close')}</Btn>
        </>
      }
    >
      <div className="space-y-1 text-xs text-foreground" data-testid="hb-warnings">
        <p className="inline-flex items-center gap-1">
          {t('assurance.sources.heartbeat.intro', { user })}
          <InfoHint text={t('assurance.sources.heartbeat.introHint', { user })} />
        </p>
        <p className="flex items-center gap-1">
          {t('assurance.sources.heartbeat.auditNeed')}
          <InfoHint text={t('assurance.sources.heartbeat.auditNeedHint')} />
        </p>
        {!isAdmin && <p className="text-muted">{t('assurance.sources.heartbeat.readOnly')}</p>}
      </div>
      {form ? (
        <HeartbeatForm
          initial={form}
          assets={assets}
          prefill={data?.prefill || []}
          engines={engines}
          onCancel={() => setForm(null)}
          onSaved={() => {
            setForm(null);
            changed();
          }}
        />
      ) : loading && !data ? (
        <Spinner />
      ) : error && !data ? (
        <ErrorBox error={error} onRetry={reload} />
      ) : (
        <Table
          rows={data?.targets}
          empty={t('assurance.sources.heartbeat.none')}
          rowKey={(h) => h.id}
          columns={[
            // Product under the source and interval under the address keep the dialog within 1280 px without horizontal scroll.
            {
              key: 'asset',
              header: t('assurance.sources.heartbeat.colAsset'),
              render: (h) => (
                <span className="block min-w-0">
                  <b className="font-medium break-words">{h.asset}</b>
                  <span className="block text-xs text-muted" data-testid={`hb-engine-${h.id}`}>{ENGINE_LABEL[h.engine] || h.engine}</span>
                </span>
              ),
            },
            {
              key: 'addr',
              header: t('assurance.sources.heartbeat.colAddress'),
              render: (h) => (
                <span className="block">
                  <span className="font-mono text-xs break-all">{h.host}:{h.port}</span>
                  <span className="block text-xs text-muted whitespace-nowrap" data-testid={`hb-interval-${h.id}`}>{t('assurance.sources.heartbeat.every', { n: h.interval_minutes })}</span>
                </span>
              ),
            },
            {
              key: 'att',
              header: t('assurance.sources.heartbeat.colLastAttempt'),
              render: (h) => (
                <span className="whitespace-nowrap">
                  {fmtTime(h.last_attempt_at)}
                  {h.last_attempt_result && h.last_attempt_result !== 'auth_failed' && h.last_error && <InfoHint text={h.last_error} className="ml-1" />}
                </span>
              ),
            },
            { key: 'seen', header: t('assurance.sources.heartbeat.colLastSeen'), render: (h) => <span className="whitespace-nowrap">{fmtTime(h.last_seen_at)}</span> },
            { key: 'n', header: t('assurance.sources.heartbeat.colSeen'), className: 'text-right', render: (h) => <span className="tabular-nums">{fmtNum(h.heartbeat_seen)}</span> },
            { key: 'state', header: t('assurance.sources.heartbeat.colState'), render: (h) => <StatusBadge tone={statusTone(h.state)} label={t(`assurance.sources.heartbeat.states.${h.state}`)} /> },
            ...(isAdmin
              ? [
                  {
                    key: 'act',
                    header: '',
                    render: (h: HeartbeatTarget) => (
                      <span className="flex gap-1 justify-end items-center">
                        <Btn size="sm" onClick={() => void tryNow(h)} loading={trying === h.id} disabled={h.state === 'account'} testId={`hb-try-${h.id}`}>
                          {trying === h.id ? t('assurance.sources.heartbeat.trying') : t('assurance.sources.heartbeat.try')}
                        </Btn>
<RowActions
                          testId={`hb-actions-${h.id}`}
                          menuLabel={h.asset}
                          items={[
                            { id: 'edit', label: t('assurance.common.edit'), icon: Pencil, onSelect: () => setForm({ id: h.id, asset: h.asset, engine: h.engine, host: h.host, port: h.port, service: h.service, tls: h.tls, enabled: h.state === 'account' ? false : h.enabled, interval_minutes: h.interval_minutes }) },
                            { id: 'delete', label: t('assurance.common.delete'), icon: Trash2, danger: true, onSelect: () => void remove(h) },
                          ]}
                        />
                      </span>
                    ),
                  },
                ]
              : []),
          ]}
        />
      )}
      {isAdmin && !form && <HeartbeatSettings />}
      {dialog}
    </Modal>
  );
}
