// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useState } from 'react';
import { useI18n } from '@/i18n';
import { Card } from '@/components/ui/Card';
import DataTable from '@/components/ui/DataTable';
import Notice from '@/components/ui/Notice';
import StatusBadge from '@/components/ui/StatusBadge';
import { Btn, ErrorBox, Field, Modal, Spinner, TextInput, Textarea, Toggle, apiCall, fmtAgo, useApi, useLoc, type Loc } from '../shared';

interface EgressTarget { address: string; from: string[]; manual?: boolean; dns?: boolean; resolved?: string[] }
interface EgressSkip { host: string; reason: Loc; from?: string[] }
interface EgressNode { name: string; address: string; active: boolean; role?: 'holder' | 'backup' | 'direct' | 'off'; targets: string[]; skipped?: string[]; at?: string; error?: string }
interface EgressView { available: boolean; vip?: string; enabled: boolean; extra: string[]; applied: string[]; targets: EgressTarget[]; skipped: EgressSkip[]; nodes: EgressNode[] }

const roleTone = { holder: 'ok', backup: 'info', direct: 'warn', off: 'neutral' } as const;

/** Source IP of outbound connections: when on, the cluster's connections to external systems leave from the virtual IP (one firewall source). */
export default function ClusterEgressPanel({ canEdit }: { canEdit: boolean }) {
  const { t } = useI18n();
  const loc = useLoc();
  // Without a cluster definition the egress endpoint answers 404: it is only called when a definition (spec) exists, otherwise nothing is drawn.
  const nodes = useApi<{ spec?: unknown }>('/api/v1/assurance/cluster/nodes');
  const defined = !!nodes.data?.spec;
  const { data, error, loading, reload } = useApi<EgressView>(defined ? '/api/v1/assurance/cluster/egress' : null);
  const [form, setForm] = useState<{ enabled: boolean; extra: string } | null>(null);
  const [pw, setPw] = useState('');
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  const [done, setDone] = useState<string[] | null>(null);
  if (!defined) return null;
  const title = t('assurance.continuity.egress.title');
  if (error) return <Card variant="setting" heading={title}><ErrorBox error={error} onRetry={() => void reload()} /></Card>;
  if (!data) return loading ? <Card variant="setting" heading={title}><Spinner /></Card> : null;
  if (!data.available) return null;
  const apply = async () => {
    if (!form) return;
    setBusy(true);
    setErr('');
    const extra = form.extra.split(/[\s,]+/).map((s) => s.trim()).filter(Boolean);
    const r = await apiCall<{ results: string[]; results_en?: string[] }>('POST', '/api/v1/assurance/cluster/egress', { enabled: form.enabled, extra, admin_password: pw }, 240000);
    setPw('');
    setBusy(false);
    if (!r.ok || !r.data) {
      setErr(r.error);
      void reload();
      return;
    }
    // Per-node results arrive in both languages.
    setDone(r.data.results.map((tr, i) => loc({ tr, en: r.data?.results_en?.[i] || '' })));
    setForm(null);
    void reload();
  };
  const changed = form && (form.enabled !== data.enabled || form.extra.split(/[\s,]+/).filter(Boolean).join(' ') !== data.extra.join(' '));
  const close = () => { setForm(null); setPw(''); };
  const pending = data.enabled && data.applied.join(' ') !== data.targets.map((x) => x.address).join(' ');
  return (
    <Card
      variant="setting"
      heading={title}
      info={t('assurance.continuity.egress.hint', { vip: data.vip || '' })}
      testId="cluster-egress-card"
      footer={canEdit ? <Btn onClick={() => { setDone(null); setErr(''); setForm({ enabled: data.enabled, extra: data.extra.join('\n') }); }} testId="cluster-egress-edit">{t('assurance.continuity.egress.edit')}</Btn> : undefined}
    >
      <div className="space-y-3 text-xs" data-testid="cluster-egress">
        <div className="flex flex-wrap items-center gap-2">
          {data.enabled
            ? <StatusBadge tone="ok" label={t('assurance.continuity.egress.on', { vip: data.vip || '' })} />
            : <StatusBadge tone="neutral" label={t('assurance.continuity.egress.off')} />}
          {pending && <StatusBadge tone="running" label={t('assurance.continuity.egress.pendingShort')} title={t('assurance.continuity.egress.pending')} />}
        </div>
        {done && <div className="space-y-0.5">{done.map((d, i) => <Notice key={i} tone="ok" size="xs">{d}</Notice>)}</div>}
        {err && !form && <Notice tone="danger" size="xs" role="alert">{err}</Notice>}

        <div>
          <p className="mb-1 font-medium">{data.enabled ? t('assurance.continuity.egress.targets') : t('assurance.continuity.egress.targetsWould')}</p>
          {data.targets.length === 0 ? <p className="text-muted">{t('assurance.continuity.egress.noTargets')}</p> : (
          <DataTable
            dense
            rows={data.targets}
            rowKey={(x) => x.address}
            testId="cluster-egress-targets"
            columns={[
              { key: 'address', header: t('assurance.continuity.egress.colTarget'), render: (x) => <span className="font-mono">{x.address}</span> },
              {
                key: 'resolved',
                header: t('assurance.continuity.egress.colResolved'),
                render: (x) => (x.dns ? <span className="font-mono text-muted" title={t('assurance.continuity.egress.dnsNote')}>{x.resolved?.length ? x.resolved.join(', ') : '?'}</span> : <span className="text-muted">—</span>),
              },
              { key: 'from', header: t('assurance.continuity.egress.colFrom'), render: (x) => <span className="text-muted">{[x.manual ? t('assurance.continuity.egress.manual') : '', ...x.from].filter(Boolean).join(', ')}</span> },
            ]}
          />
          )}
        </div>
        {data.skipped.length > 0 && (
          <details>
            <summary className="cursor-pointer text-muted">{t('assurance.continuity.egress.skipped', { n: data.skipped.length })}</summary>
            <ul className="mt-1 space-y-0.5">
              {data.skipped.map((s) => (
                <li key={s.host + s.reason.tr} className="flex flex-wrap gap-x-2">
                  <span className="font-mono">{s.host}</span>
                  <span className="text-muted">{loc(s.reason)}{s.from?.length ? ` (${s.from.join(', ')})` : ''}</span>
                </li>
              ))}
            </ul>
          </details>
        )}
        {data.enabled && data.nodes.length > 0 && (
          <DataTable
            dense
            rows={data.nodes}
            rowKey={(n) => n.name}
            testId="cluster-egress-nodes"
            columns={[
              { key: 'node', header: t('assurance.continuity.egress.node'), render: (n) => <span>{n.name} <span className="font-mono text-muted">{n.address}</span></span> },
              {
                key: 'state',
                header: t('assurance.continuity.egress.state'),
                render: (n) => (
                  <div className="space-y-0.5">
                    {n.error ? <Notice tone="danger" size="xs">{n.error}</Notice>
                      : !n.active ? <StatusBadge tone="danger" label={t('assurance.continuity.egress.inactive')} />
                        : <StatusBadge tone={roleTone[n.role || 'off']} label={t(`assurance.continuity.egress.role.${n.role || 'off'}`)} />}
                    {n.skipped && n.skipped.length > 0 && <p className="text-muted">{t('assurance.continuity.egress.nodeSkipped', { list: n.skipped.join(', ') })}</p>}
                  </div>
                ),
              },
              { key: 'at', header: t('assurance.continuity.egress.lastTick'), className: 'whitespace-nowrap text-muted', render: (n) => (n.at ? fmtAgo(n.at) : '—') },
            ]}
          />
        )}
      </div>
      <Modal
        open={!!form}
        onClose={close}
        title={t('assurance.continuity.egress.edit')}
        footer={
          <>
            <Btn onClick={close}>{t('assurance.common.cancel')}</Btn>
            <Btn variant="primary" onClick={apply} loading={busy} disabled={!changed || pw === ''} testId="cluster-egress-apply">{t('assurance.continuity.egress.apply')}</Btn>
          </>
        }
      >
        {form && (
          <div className="space-y-3 text-xs">
            <p className="text-muted" data-keep-visible>{t('assurance.continuity.egress.hint', { vip: data.vip || '' })}</p>
            <Toggle checked={form.enabled} onChange={(b) => setForm({ ...form, enabled: b })} label={t('assurance.continuity.egress.toggle', { vip: data.vip || '' })} />
            <Field label={t('assurance.continuity.egress.extra')} hint={t('assurance.continuity.egress.extraHint')}>
              <Textarea mono rows={3} value={form.extra} onChange={(v) => setForm({ ...form, extra: v })} placeholder={'192.0.2.15\n198.51.100.0/24'} />
            </Field>
            {err && <Notice tone="danger" size="xs" role="alert">{err}</Notice>}
            {changed && (
              <>
                <Notice tone="warn" size="xs">{form.enabled ? t('assurance.continuity.egress.applyWarnOn') : t('assurance.continuity.egress.applyWarnOff')}</Notice>
                <Field label={t('assurance.continuity.nodes.adminPassword')} hint={t('assurance.continuity.nodes.adminPasswordHint')}>
                  <TextInput type="password" autoComplete="current-password" value={pw} onChange={(e) => setPw(e.target.value)} />
                </Field>
              </>
            )}
          </div>
        )}
      </Modal>
    </Card>
  );
}
