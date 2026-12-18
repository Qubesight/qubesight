// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Settings -> Assistant -> MCP access (Enterprise): personal API keys that open QubeSight as an MCP server to external assistants (Claude,
// ChatGPT, Copilot, IDE agents). A key works with its owner's account and read tools only; it is shown once, when it is created.

import React, { useEffect, useMemo, useRef, useState } from 'react';
import Link from 'next/link';
import { Check, Copy, KeyRound, Plus, Trash2 } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useToast } from '@/components/ui/Toast';
import { fetchWithRetry } from '@/lib/api';
import { apiErrorText } from '@/lib/apiError';
import { fmtDateTime } from '@/lib/format';
import { SkeletonRows } from '@/components/ui/Skeleton';
import InfoHint from '@/components/ui/InfoHint';
import InfoBox from '@/components/ui/InfoBox';
import CopyField from '@/components/ui/CopyField';
import { useConfirm } from '@/components/ui/ConfirmModal';
import { Card, CardHeader } from '@/components/ui/Card';
import DataTable, { type Column } from '@/components/ui/DataTable';
import MetaList from '@/components/ui/MetaList';
import Notice from '@/components/ui/Notice';
import RowActions from '@/components/ui/RowActions';
import { Disclosure } from '@/components/assurance/Disclosure';
import StatusBadge from '@/components/ui/StatusBadge';
import Switch from '@/components/ui/Switch';
import { useCopyText } from '@/lib/useCopyText';
import { Btn, Field, Modal, NumInput, TextInput, useApi } from '@/components/assurance/shared';
import { DATA_POLICIES, DataPolicyChoice, DataPolicyLabel, type DataPolicy } from '@/components/assistant/DataPolicyChoice';

interface MCPKey {
  id: number;
  username: string;
  name: string;
  prefix: string;
  created_at: string;
  expires_at: string;
  last_used_at?: string;
  last_used_ip?: string;
  use_count: number;
  scopes?: string[];
  data_policy?: DataPolicy;
  revoked_at?: string;
  revoked_by?: string;
  active: boolean;
}

interface ListResp {
  keys: MCPKey[];
  enterprise: boolean;
  endpoint: string;
  all: boolean;
}

const URL_ = '/api/v1/mcp/keys';
// MCP tool names (data, not translated). A write key only adds the proposal tools.
const READ_TOOLS = ['ask_activity', 'list_reports', 'run_report', 'security_overview', 'security_events', 'investigate_activity', 'session_timeline', 'threat_signals', 'list_alerts', 'sensitive_data', 'list_alert_rules', 'list_notification_channels', 'preview_alert_rule', 'test_alert_rule'];
const WRITE_TOOLS = ['create_alert_rule', 'update_alert_rule', 'create_saved_report', 'create_report_delivery'];
const PENDING_URL = '/api/v1/analysis/mcp/proposals';

interface PendingProposal {
  proposal_id: number;
  tool: string;
  api_key: string;
  payload_hash: string;
  summary: { title?: { tr: string; en: string }; action?: 'create' | 'update'; fields?: { label: string; label_en?: string; before?: string; before_en?: string; after: string; after_en?: string }[]; notes?: { tr: string; en: string }[] };
  created_at: string;
  expires_at: string;
}

/** Changes proposed through an MCP write key: they can only be approved in the key owner's browser session, never by the assistant. */
function PendingChanges({ refresh = 0 }: { refresh?: number }) {
  const { t, locale } = useI18n();
  // 15 s: an MCP client tells its user to come here; new proposals appear (and expired ones disappear) without a page reload.
  const api = useApi<{ proposals: PendingProposal[] }>(PENDING_URL, 15000);
  // When a key is revoked its pending proposals disappear at once instead of on the next 15 s reload.
  const apiRef = useRef(api);
  apiRef.current = api;
  useEffect(() => {
    if (refresh > 0) void apiRef.current.reload();
  }, [refresh]);
  const [busy, setBusy] = useState(0);
  const [done, setDone] = useState<Record<number, { status: string; link?: string }>>({});
  const [err, setErr] = useState('');
  const L = (l?: { tr: string; en: string }) => (l ? (locale === 'en' ? l.en : l.tr) : '');
  const list = (api.data?.proposals ?? []).filter((p) => !done[p.proposal_id]);
  const finished = Object.entries(done);
  const decide = async (p: PendingProposal, action: 'apply' | 'cancel') => {
    setBusy(p.proposal_id);
    setErr('');
    const r = await call<{ status: string; link?: string }>('POST', `${PENDING_URL}/${p.proposal_id}/decision`, { action, payload_hash: p.payload_hash });
    setBusy(0);
    if (!r.ok || !r.data) {
      setErr(r.err);
      void api.reload();
      return;
    }
    setDone((d) => ({ ...d, [p.proposal_id]: { status: r.data!.status, link: r.data!.link } }));
    void api.reload();
  };
  if (!api.data && !api.error) return null;
  return (
    <div className="space-y-2 border-t border-border pt-3" data-testid="mcp-pending">
      <p className="flex items-center gap-1 text-sm font-medium text-foreground">
        {t('assistant.mcp.pending.title')}
        <InfoHint text={t('assistant.mcp.pending.intro')} />
        {list.length > 0 && <StatusBadge tone="warn" label={String(list.length)} className="ml-1" />}
      </p>
      {list.length === 0 && finished.length === 0 && <p className="text-sm text-muted" data-testid="mcp-pending-empty">{t('assistant.mcp.pending.empty')}</p>}
      {list.map((p) => (
        <div key={p.proposal_id} className="space-y-2 rounded-md border border-border-strong px-3 py-2" data-testid={`mcp-pending-${p.proposal_id}`}>
          <div className="flex flex-wrap items-center gap-2">
            <StatusBadge tone="warn" label={p.summary.action === 'update' ? t('assistant.mcp.pending.update') : t('assistant.mcp.pending.create')} />
            <span className="font-medium text-foreground">{L(p.summary.title) || p.tool}</span>
          </div>
          <MetaList
            items={[
              { label: t('assistant.mcp.pending.byKey'), value: <span className="font-mono text-xs">qsk_{p.api_key}_…</span> },
              { label: t('assistant.mcp.pending.expires'), value: fmtDateTime(p.expires_at) },
            ]}
          />
          <table className="w-full text-left text-sm">
            <thead className="text-xs text-muted"><tr><th className="py-0.5 pr-2 font-medium">{t('assistant.mcp.pending.field')}</th>{p.summary.action === 'update' && <th className="py-0.5 pr-2 font-medium">{t('assistant.mcp.pending.before')}</th>}<th className="py-0.5 font-medium">{p.summary.action === 'update' ? t('assistant.mcp.pending.after') : t('assistant.mcp.pending.value')}</th></tr></thead>
            <tbody>{(p.summary.fields ?? []).map((f, i) => (
              <tr key={i} className="border-t border-border align-top">
                <td className="whitespace-nowrap py-0.5 pr-2 text-muted">{locale === 'en' ? f.label_en || f.label : f.label}</td>
                {p.summary.action === 'update' && <td className="break-all py-0.5 pr-2 font-mono text-muted line-through">{locale === 'en' && f.before_en ? f.before_en : f.before}</td>}
                <td className="break-all py-0.5 font-mono text-foreground">{locale === 'en' && f.after_en ? f.after_en : f.after}</td>
              </tr>
            ))}</tbody>
          </table>
          {(p.summary.notes ?? []).map((n, i) => <p key={i} className="text-xs text-muted">{L(n)}</p>)}
          <div className="flex items-center justify-end gap-2">
            <Btn size="sm" variant="ghost" disabled={busy === p.proposal_id} onClick={() => void decide(p, 'cancel')} testId={`mcp-pending-cancel-${p.proposal_id}`}>{t('assistant.mcp.pending.cancel')}</Btn>
            <Btn size="sm" loading={busy === p.proposal_id} onClick={() => void decide(p, 'apply')} testId={`mcp-pending-apply-${p.proposal_id}`}>
              <Check className="h-3.5 w-3.5" /> {t('assistant.mcp.pending.apply')}
            </Btn>
          </div>
        </div>
      ))}
      {finished.map(([id, r]) => (
        <p key={id} className="flex flex-wrap items-center gap-2 text-sm" data-testid={`mcp-pending-done-${id}`}>
          <StatusBadge tone={r.status === 'applied' ? 'ok' : 'neutral'} label={r.status === 'applied' ? t('assistant.mcp.pending.applied') : t('assistant.mcp.pending.cancelled')} />
          {r.status === 'applied' && r.link && <Link href={r.link} className="font-medium text-primary hover:underline">{t('assistant.mcp.pending.open')} →</Link>}
        </p>
      ))}
      {err && <Notice tone="danger" role="alert"><span className="break-words">{err}</span></Notice>}
    </div>
  );
}

async function call<T>(method: string, url: string, body?: unknown): Promise<{ ok: boolean; data: T | null; err: string }> {
  const r = await fetchWithRetry<T>(url, {
    method, maxRetries: 0, useCache: false, bypassCache: true,
    headers: body !== undefined ? { 'Content-Type': 'application/json' } : undefined,
    body: body !== undefined ? JSON.stringify(body) : undefined,
  });
  return { ok: r.ok, data: (r.data as T) ?? null, err: r.ok ? '' : apiErrorText(r.error) || `HTTP ${r.status}` };
}

// Copy button for multi-line values (CopyField shows one line); same clipboard path and feedback as CopyField.
function CopyBtn({ text, label }: { text: string; label: string }) {
  const { t } = useI18n();
  const copy = useCopyText();
  const [done, setDone] = useState(false);
  return (
    <Btn size="sm" variant="ghost" onClick={async () => { if (await copy(text)) { setDone(true); window.setTimeout(() => setDone(false), 1500); } }}>
      {done ? <Check className="h-3.5 w-3.5 text-success" /> : <Copy className="h-3.5 w-3.5" />} <span aria-live="polite">{done ? t('info.copied') : label}</span>
    </Btn>
  );
}

export default function MCPAccessPanel({ isAdmin }: { isAdmin: boolean }) {
  const { t } = useI18n();
  const toast = useToast();
  const [all, setAll] = useState(false);
  const api = useApi<ListResp>(`${URL_}${all ? '?all=1' : ''}`, 0);
  const [ask, confirmEl] = useConfirm();
  const [creating, setCreating] = useState(false);
  const [name, setName] = useState('');
  const [days, setDays] = useState(90);
  const [write, setWrite] = useState(false);
  const [policy, setPolicy] = useState<DataPolicy>('smart');
  const [created, setCreated] = useState<{ key: string; name: string; expires_at: string } | null>(null);
  const [err, setErr] = useState('');
  const [pendingRefresh, setPendingRefresh] = useState(0);
  const [busy, setBusy] = useState('');
  const d = api.data;
  const ee = d?.enterprise ?? false;
  const endpoint = useMemo(() => (typeof window !== 'undefined' ? `${window.location.origin}${d?.endpoint || '/api/v1/mcp'}` : ''), [d?.endpoint]);
  const keyText = created?.key || '<API_KEY>';
  const cli = `claude mcp add --transport http qubesight ${endpoint} --header "Authorization: Bearer ${keyText}"`;
  const json = JSON.stringify({ mcpServers: { qubesight: { type: 'http', url: endpoint, headers: { Authorization: `Bearer ${keyText}` } } } }, null, 2);

  const create = async () => {
    setBusy('create');
    setErr('');
    const r = await call<{ key: string; name: string; expires_at: string }>('POST', URL_, { name: name.trim(), expires_days: days, write, data_policy: policy });
    setBusy('');
    if (!r.ok || !r.data) {
      setErr(r.err);
      return;
    }
    setCreating(false);
    setCreated(r.data);
    setName('');
    setWrite(false);
    setPolicy('smart');
    void api.reload();
  };

  const revoke = async (k: MCPKey) => {
    if (!(await ask({ title: t('assistant.mcp.revokeTitle', { name: k.name }), body: t('assistant.mcp.revokeBody'), tone: 'danger' }))) return;
    setBusy(`rev-${k.id}`);
    const r = await call('DELETE', `${URL_}/${k.id}`);
    setBusy('');
    if (!r.ok) setErr(r.err);
    else toast(t('assistant.mcp.revokedDone', { name: k.name }), 'success');
    void api.reload();
    setPendingRefresh((n) => n + 1);
  };
  const liveKeys = (d?.keys ?? []).filter((k) => !k.revoked_at).sort((a, b) => Number(b.active) - Number(a.active));
  const revokedKeys = (d?.keys ?? []).filter((k) => !!k.revoked_at);
  const columns: Column<MCPKey>[] = [
    { key: 'name', header: t('assistant.mcp.col.name'), render: (k) => <span className="font-medium" data-testid={`mcp-key-${k.id}`}>{k.name}</span> },
    ...(d?.all ? [{ key: 'user', header: t('assistant.mcp.col.user'), render: (k: MCPKey) => k.username }] : []),
    { key: 'key', header: t('assistant.mcp.col.key'), className: 'whitespace-nowrap', render: (k) => <span className="whitespace-nowrap font-mono text-xs">qsk_{k.prefix}_…</span> },
    {
      key: 'access',
      header: t('assistant.mcp.col.access'),
      render: (k) => ((k.scopes || []).includes('mcp_write') ? <StatusBadge tone="warn" label={t('assistant.mcp.writePill')} /> : <StatusBadge tone="neutral" label={t('assistant.mcp.readPill')} />),
    },
    {
      key: 'policy',
      header: t('dataPolicy.col'),
      render: (k) =>
        k.active ? (
          <select value={k.data_policy || 'smart'} aria-label={t('dataPolicy.label')} data-testid={`mcp-key-policy-${k.id}`} disabled={busy === `pol-${k.id}`}
            className="h-7 rounded-md border border-border-strong bg-background px-1.5 text-xs text-foreground"
            onChange={async (e) => {
              setBusy(`pol-${k.id}`);
              setErr('');
              const r = await call('PATCH', `${URL_}/${k.id}`, { data_policy: e.target.value });
              setBusy('');
              if (!r.ok) setErr(r.err);
              void api.reload();
            }}>
            {DATA_POLICIES.map((p) => <option key={p} value={p} disabled={p === 'open' && !isAdmin && k.data_policy !== 'open'}>{t(`dataPolicy.${p}`)}</option>)}
          </select>
        ) : <DataPolicyLabel value={k.data_policy} />,
    },
    {
      key: 'expires',
      header: t('assistant.mcp.col.expires'),
      className: 'whitespace-nowrap tabular-nums',
      render: (k) => (k.revoked_at ? <StatusBadge tone="neutral" label={t('assistant.mcp.revoked')} /> : k.active ? fmtDateTime(k.expires_at) : <StatusBadge tone="warn" label={t('assistant.mcp.expired')} />),
    },
    { key: 'lastUsed', header: t('assistant.mcp.col.lastUsed'), className: 'whitespace-nowrap tabular-nums', render: (k) => (k.last_used_at ? fmtDateTime(k.last_used_at) : <span className="text-muted">{t('assistant.mcp.never')}</span>) },
    { key: 'ip', header: t('assistant.mcp.col.ip'), className: 'whitespace-nowrap font-mono text-xs', render: (k) => k.last_used_ip || '—' },
    { key: 'calls', header: t('assistant.mcp.col.calls'), className: 'tabular-nums text-right', headerClassName: 'text-right', render: (k) => k.use_count },
  ];

  return (
    <Card testId="mcp-card">
      <CardHeader
        title={t('assistant.mcp.title')}
        info={t('assistant.mcp.intro')}
        guide="integrations/mcp/"
        actions={
          ee ? (
            <Btn variant="primary" onClick={() => { setCreating(true); setErr(''); }} testId="mcp-new-key">
              <Plus className="h-3.5 w-3.5" /> {t('assistant.mcp.newKey')}
            </Btn>
          ) : undefined
        }
      />
      {!d ? (
        <div className="p-4">{api.error ? <Notice tone="danger" role="alert">{api.error}</Notice> : <SkeletonRows rows={4} cols={5} />}</div>
      ) : (
        <div className="space-y-3 p-4" data-testid="mcp-panel">
          {!ee && <Notice tone="warn" role="status">{t('assistant.mcp.enterpriseNote')}</Notice>}
          <div className="flex flex-wrap items-end gap-x-6 gap-y-3">
            <div className="min-w-0 flex-1 basis-80 space-y-1">
              <span className="block text-xs text-muted">{t('assistant.mcp.endpoint')}</span>
              <CopyField value={endpoint} label={t('assistant.mcp.endpoint')} testId="mcp-endpoint" />
            </div>
            <div className="space-y-1" data-testid="mcp-tools">
              <span className="flex items-center gap-1 text-xs text-muted">
                {t('assistant.mcp.toolsLabel')}
                <InfoHint text={`${t('assistant.mcp.toolsNote')} ${READ_TOOLS.join(', ')}; ${WRITE_TOOLS.join(', ')}`} guide="integrations/mcp/" />
              </span>
              <span className="flex h-8 items-center gap-1.5">
                <StatusBadge tone="neutral" label={t('assistant.mcp.toolsRead', { n: READ_TOOLS.length })} title={READ_TOOLS.join(', ')} />
                <StatusBadge tone="warn" label={t('assistant.mcp.toolsWrite', { n: WRITE_TOOLS.length })} title={WRITE_TOOLS.join(', ')} />
              </span>
            </div>
            {isAdmin && <Switch checked={all} onChange={setAll} label={t('assistant.mcp.showAll')} showLabel className="h-8" />}
          </div>
          <DataTable
            columns={columns}
            rows={liveKeys}
            rowKey={(k) => k.id}
            ariaLabel={t('assistant.mcp.title')}
            emptyTitle={revokedKeys.length > 0 ? t('assistant.mcp.noLiveKeys') : t('assistant.mcp.empty')}
            rowClassName={(k) => (k.active ? '' : 'opacity-60')}
            rowActions={(k) =>
              k.active ? (
                <RowActions
                  menuLabel={k.name}
                  items={[{ id: 'revoke', label: t('assistant.mcp.revoke'), icon: Trash2, danger: true, disabled: busy === `rev-${k.id}`, testId: `mcp-revoke-${k.id}`, onSelect: () => void revoke(k) }]}
                />
              ) : null
            }
          />
          {/* Revoked keys are history: collapsed into one expandable group under the live list. */}
          {revokedKeys.length > 0 && (
            <Disclosure summary={t('assistant.mcp.revokedGroup', { n: revokedKeys.length })} testId="mcp-revoked-group">
              <DataTable
                columns={columns}
                rows={revokedKeys}
                rowKey={(k) => k.id}
                ariaLabel={t('assistant.mcp.revokedGroup', { n: revokedKeys.length })}
                rowClassName={() => 'opacity-60'}
              />
            </Disclosure>
          )}
          {ee && <PendingChanges refresh={pendingRefresh} />}
          {err && <Notice tone="danger" role="alert"><span className="break-words">{err}</span></Notice>}
          <InfoBox id="mcp-howto" title={t('assistant.mcp.howTo')} defaultCollapsed testId="mcp-howto">
            <div className="space-y-2">
              <p>{t('assistant.mcp.howClaudeCode')}</p>
              <CopyField value={cli} label={t('assistant.mcp.howClaudeCode')} />
              <p>{t('assistant.mcp.howJson')}</p>
              <div className="flex items-start gap-2">
                <pre className="flex-1 overflow-x-auto rounded-md bg-surface-2 p-2 font-mono text-xs">{json}</pre>
                <CopyBtn text={json} label={t('assistant.mcp.copy')} />
              </div>
              <p>{t('assistant.mcp.howTls')}</p>
            </div>
          </InfoBox>
        </div>
      )}
      {creating && (
        <Modal open onClose={() => setCreating(false)} title={t('assistant.mcp.newKeyTitle')}
          footer={<Btn variant="primary" onClick={() => void create()} loading={busy === 'create'} disabled={!name.trim()} testId="mcp-create">{t('assistant.mcp.create')}</Btn>}>
          <div className="grid gap-3 sm:grid-cols-2 text-xs">
            <Field label={t('assistant.mcp.keyName')} required hint={t('assistant.mcp.keyNameHint')}>
              <TextInput value={name} onChange={(e) => setName(e.target.value)} maxLength={80} data-testid="mcp-key-name" />
            </Field>
            <Field label={t('assistant.mcp.days')}>
              <NumInput value={days} onChange={setDays} min={1} max={365} />
            </Field>
          </div>
          <label className="mt-3 flex items-start gap-2 text-xs text-foreground">
            <input type="checkbox" checked={write} onChange={(e) => setWrite(e.target.checked)} className="mt-0.5" data-testid="mcp-key-write" />
            <span><span className="font-medium">{t('assistant.mcp.write')}</span><br /><span className="text-muted">{t('assistant.mcp.writeHint')}</span></span>
          </label>
          <div className="mt-3"><DataPolicyChoice value={policy} onChange={setPolicy} allowOpen={isAdmin} name="mcp-new-key-policy" /></div>
          <p className="text-xs text-muted">{t('assistant.mcp.keyNote')}</p>
          {err && <Notice tone="danger" size="xs" role="alert"><span className="break-words">{err}</span></Notice>}
        </Modal>
      )}
      {created && (
        <Modal open wide onClose={() => setCreated(null)} title={t('assistant.mcp.createdTitle', { name: created.name })}
          footer={<Btn variant="primary" onClick={() => setCreated(null)}>{t('assistant.mcp.done')}</Btn>}>
          <Notice tone="warn" size="xs" role="alert" icon={KeyRound}>{t('assistant.mcp.onlyOnce')}</Notice>
          <div className="flex items-center gap-2">
            <code className="flex-1 break-all rounded bg-surface-2 px-2 py-1 font-mono text-xs text-foreground" data-testid="mcp-created-key">{created.key}</code>
            <CopyBtn text={created.key} label={t('assistant.mcp.copy')} />
          </div>
          <p className="text-xs text-muted">{t('assistant.mcp.expiresAt', { at: fmtDateTime(created.expires_at) })}</p>
          <p className="text-xs">{t('assistant.mcp.howClaudeCode')}</p>
          <div className="flex items-start gap-2">
            <pre className="flex-1 overflow-x-auto rounded bg-background p-2 font-mono text-xs">{cli}</pre>
            <CopyBtn text={cli} label={t('assistant.mcp.copy')} />
          </div>
          <p className="text-xs">{t('assistant.mcp.howJson')}</p>
          <div className="flex items-start gap-2">
            <pre className="flex-1 overflow-x-auto rounded bg-background p-2 font-mono text-xs">{json}</pre>
            <CopyBtn text={json} label={t('assistant.mcp.copy')} />
          </div>
        </Modal>
      )}
      {confirmEl}
    </Card>
  );
}
