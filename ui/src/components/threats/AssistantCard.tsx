// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Settings -> Assistant. One segmented choice switches between the sub-views (local assistant, morning briefing, alert explanations,
// organisation instructions, large models, MCP access); only the open sub-view is mounted, so its polling stops when another one is shown.
// The local assistant (question answering) is its own service; the product ships no model (2.0.141): an admin uploads a GGUF file into the
// models volume (AssistantModelCard). Changing the address, the wait limit or the model is admin-only (the server enforces it too).

import React, { useEffect, useState } from 'react';
import { Save } from 'lucide-react';
import { noticeText, type UiNotice } from '@/lib/notice';
import { useI18n } from '@/i18n';
import { fetchWithRetry } from '@/lib/api';
import { apiErrorText } from '@/lib/apiError';
import { fmtDateTime, fmtFixed } from '@/lib/format';
import { checkTone, nodeContextView, nodeModelState, raiseToGiB, verdictTone, shortSha, type AssistantContext, type AssistantDefinition, type ModelCheck, type NodeModelFields, type ModelManifest, type ModelUploadLimits, type ServerModelUpload } from '@/lib/localModel';
import AdminOnlyNote from '@/components/ui/AdminOnlyNote';
import InfoHint from '@/components/ui/InfoHint';
import { Card, CardHeader } from '@/components/ui/Card';
import DataTable, { type Column } from '@/components/ui/DataTable';
import MetaList from '@/components/ui/MetaList';
import Notice from '@/components/ui/Notice';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import StatusBadge, { type BadgeTone } from '@/components/ui/StatusBadge';
import Toolbar from '@/components/ui/Toolbar';
import { SkeletonText } from '@/components/ui/Skeleton';
import { useSubTab } from '@/components/shell/SubTabs';
import AssistantModelCard from '@/components/threats/AssistantModelCard';
import { gib } from '@/components/threats/AssistantContextControl';
import LLMProvidersPanel from '@/components/threats/LLMProvidersPanel';
import MCPAccessPanel from '@/components/threats/MCPAccessPanel';
import BriefingSettingsPanel from '@/components/assistant/BriefingSettingsPanel';
import ExplainPrefillPanel from '@/components/assistant/ExplainPrefillPanel';
import OrgInstructionsPanel from '@/components/assistant/OrgInstructionsPanel';
import { Btn, Field, TextInput, useApi } from '@/components/assurance/shared';

interface AssistantStatus {
  url: string;
  url_source: 'settings' | 'env' | 'default';
  reachable: boolean;
  sleeping?: boolean;
  plain_remote?: boolean;
  problem?: string;
  model?: string;
  key_set: boolean;
  local_models_dir: boolean;
  model_file: boolean;
  model_name: string;
  model_size: number;
  // 2.0.141: the active model's manifest, the last fitness check, the upload in flight or paused on this node (admin only) and the upload limits.
  active_model?: ModelManifest | null;
  model_check?: ModelCheck | null;
  model_upload?: ServerModelUpload | null;
  model_limits?: ModelUploadLimits;
  // 2.0.141: the start script of this node's assistant service (outdated = 2.0.140 or earlier: a model change would never be loaded).
  definition?: AssistantDefinition | null;
  context?: AssistantContext | null;
  updated_at?: string;
  updated_by?: string;
  // Cluster: where this node's requests go and the assistant state of every node.
  cluster?: boolean;
  active_via?: 'local' | 'peer' | 'settings' | 'env';
  active_node?: string;
  nodes?: AssistantNode[];
  // How long a request may wait for the local model (minutes; 0 = no limit).
  local_wait_minutes?: number;
  local_wait_choices?: number[];
}

interface AssistantNode extends NodeModelFields {
  node: string;
  self: boolean;
  service: boolean;
  gate?: 'running' | 'waiting_model' | 'disabled_resources';
  mem_gib?: number;
  cpus?: number;
  model_file: boolean;
  healthy: boolean;
  model_sync?: 'running' | 'failed';
  model_sync_error?: string;
  model_sync_error_en?: string;
  uses_node?: string;
  uses_via?: 'local' | 'peer' | 'settings' | 'env';
  stale?: boolean;
}

const URL_ = '/api/v1/analysis/assistant';
const VIEWS = ['local', 'briefing', 'explain', 'instructions', 'models', 'mcp'] as const;

export default function AssistantCard({ canEdit }: { canEdit: boolean }) {
  const { t } = useI18n();
  const [view, setView] = useSubTab([...VIEWS], 'local');
  return (
    <div className="space-y-4" data-testid="assistant-settings" data-view={view}>
      <Toolbar
        segmented={
          <SegmentedFilter
            label={t('assistant.card.views.label')}
            value={view}
            onChange={setView}
            testId="assistant-subtabs"
            options={VIEWS.map((id) => ({ id, label: t(`assistant.card.views.${id}`), testId: `subtab-${id}` }))}
          />
        }
        actions={canEdit ? undefined : <AdminOnlyNote />}
      />
      {view === 'local' && <LocalAssistant canEdit={canEdit} />}
      {view === 'briefing' && <BriefingSettingsPanel canEdit={canEdit} />}
      {view === 'explain' && <ExplainPrefillPanel canEdit={canEdit} />}
      {view === 'instructions' && <OrgInstructionsPanel canEdit={canEdit} />}
      {view === 'models' && <LLMProvidersPanel canEdit={canEdit} />}
      {view === 'mcp' && <MCPAccessPanel isAdmin={canEdit} />}
    </div>
  );
}

function LocalAssistant({ canEdit }: { canEdit: boolean }) {
  const { t } = useI18n();
  const api = useApi<AssistantStatus>(URL_, 0);
  const st = api.data;
  const [addr, setAddr] = useState('');
  const [saving, setSaving] = useState(false);
  const [notice, setNotice] = useState<UiNotice | null>(null);

  useEffect(() => {
    if (st) setAddr(st.url_source === 'settings' ? st.url : '');
  }, [st?.url, st?.url_source]); // eslint-disable-line react-hooks/exhaustive-deps

  const save = async () => {
    setSaving(true);
    setNotice(null);
    try {
      const r = await fetchWithRetry<AssistantStatus>(URL_, { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ url: addr.trim() }), maxRetries: 0 });
      if (r.ok && r.data) {
        api.setData(r.data);
        setNotice({ ok: true, key: 'assistant.card.saved' });
      } else {
        setNotice({ ok: false, text: apiErrorText(r.error) || `HTTP ${r.status}` });
      }
    } finally {
      setSaving(false);
    }
  };
  const setWait = async (minutes: number) => {
    setNotice(null);
    const r = await fetchWithRetry<AssistantStatus>(`${URL_}/local-wait`, { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ minutes }), maxRetries: 0 });
    if (r.ok && r.data) {
      api.setData(r.data);
      setNotice({ ok: true, key: 'aiJob.settings.saved' });
    } else setNotice({ ok: false, text: apiErrorText(r.error) || `HTTP ${r.status}` });
  };

  if (!st) {
    return (
      <Card className="p-4">
        {api.error ? <Notice tone="danger" role="alert">{api.error}</Notice> : <SkeletonText lines={3} />}
      </Card>
    );
  }

  const source =
    st.cluster && st.active_via === 'peer'
      ? t('assistant.card.source.peer', { node: st.active_node || '?' })
      : st.cluster && st.active_via === 'local'
        ? t('assistant.card.source.local')
        : t(`assistant.card.source.${st.url_source}`);
  // A fresh install ships no model: the assistant service does not answer until one is loaded. That is the expected state, not a fault (2.0.141 final clean install).
  const noModel = !st.reachable && st.local_models_dir && !st.model_file;
  return (
    <div className="space-y-4">
      <div className={`grid items-start gap-4 ${canEdit ? 'xl:grid-cols-[minmax(0,3fr)_minmax(0,2fr)]' : ''}`}>
        <Card testId="assistant-status">
          <CardHeader
            title={t('assistant.card.title')}
            info={t('assistant.card.intro')}
            guide="using/assistant/"
            actions={
              <span className="flex flex-wrap items-center justify-end gap-1.5">
                {noModel ? (
                  <StatusBadge tone="neutral" label={t('assistant.card.noModel')} testId="assistant-reachable" />
                ) : (
                  <StatusBadge tone={st.reachable ? 'ok' : 'warn'} label={st.reachable ? t('assistant.card.reachable') : t('assistant.card.unreachable')} testId="assistant-reachable" />
                )}
                {st.reachable && st.sleeping && (
                  <span className="inline-flex items-center gap-1" data-testid="assistant-sleeping">
                    <StatusBadge tone="neutral" label={t('assistant.card.sleeping')} />
                    <InfoHint text={t('assistant.card.sleepingHint')} />
                  </span>
                )}
              </span>
            }
          />
          <div className="space-y-3 p-4" data-testid="assistant-card">
            <MetaList
              layout="grid"
              items={[
                { label: t('assistant.card.meta.model'), value: st.model ? <span className="font-mono text-xs">{st.model}</span> : null },
                { label: t('assistant.card.meta.address'), value: <span className="font-mono text-xs">{st.url}</span> },
                { label: t('assistant.card.meta.source'), value: source },
                {
                  label: t('assistant.card.meta.key'),
                  value: (
                    <span className="inline-flex items-center gap-1">
                      <StatusBadge tone={st.key_set ? 'ok' : 'neutral'} label={st.key_set ? t('assistant.card.keySet') : t('assistant.card.keyMissing')} />
                      {!st.key_set && <InfoHint text={t('assistant.card.keyMissingHint')} />}
                    </span>
                  ),
                },
                { label: t('assistant.card.meta.updated'), value: st.updated_at ? fmtDateTime(st.updated_at) : null, hidden: !st.updated_at },
                { label: t('assistant.card.meta.by'), value: st.updated_by, hidden: !st.updated_at },
              ]}
            />
            {st.plain_remote && (
              <Notice tone="warn" role="alert" testId="assistant-plain-remote">
                <span className="font-medium">{t('assistant.card.plainRemote')}</span>
                <InfoHint text={t('assistant.card.plainRemoteHint')} className="ml-1" />
              </Notice>
            )}
            {noModel && (
              <Notice tone="info" role="status" testId="assistant-no-model">
                {t('assistant.card.noModelHint')}
              </Notice>
            )}
            {!st.reachable && st.problem && !noModel && (
              <Notice tone="warn" role="alert">
                {t('assistant.card.problem', { problem: st.problem })}
              </Notice>
            )}
            {notice && (
              <Notice tone={notice.ok ? 'ok' : 'danger'} role="status">
                {noticeText(t, notice)}
              </Notice>
            )}
          </div>
        </Card>
        {canEdit && (
          <Card
            variant="setting"
            heading={t('assistant.card.connection')}
            testId="assistant-connection"
            footer={
              <Btn variant="primary" onClick={() => void save()} loading={saving}>
                <Save className="h-3.5 w-3.5" /> {t('common.save')}
              </Btn>
            }
          >
            <Field label={t('assistant.card.address')} hint={t('assistant.card.addressHint')}>
              <TextInput value={addr} onChange={(e) => setAddr(e.target.value)} placeholder="http://assistant:8080" maxLength={300} data-testid="assistant-url" />
            </Field>
            <Field label={t('aiJob.settings.title')} hint={t('aiJob.settings.hint')}>
              <select
                value={st.local_wait_minutes ?? 0}
                onChange={(e) => void setWait(Number(e.target.value))}
                data-testid="assistant-local-wait"
                aria-label={t('aiJob.settings.title')}
                className="h-8 w-full rounded-md border border-border-strong bg-background px-2 text-sm text-foreground focus:outline-none focus:ring-2 focus:ring-primary/40"
              >
                {(st.local_wait_choices ?? [0, 10, 30, 60]).map((m) => (
                  <option key={m} value={m}>
                    {m === 0 ? t('aiJob.settings.unlimited') : t('aiJob.settings.minutes', { n: m })}
                  </option>
                ))}
              </select>
            </Field>
          </Card>
        )}
      </div>
      <AssistantModelCard st={st} canEdit={canEdit} reload={api.reload} />
      {st.cluster && <AssistantNodes st={st} />}
    </div>
  );
}

// Assistant per node: every full node's own assistant and where its requests go (each control plane reports every 30 s).
function AssistantNodes({ st }: { st: AssistantStatus }) {
  const { t, locale } = useI18n();
  const nodes = st.nodes ?? [];
  const uses = (via?: string, node?: string) => {
    switch (via) {
      case 'local':
        return t('assistant.card.nodes.usesLocal');
      case 'peer':
        return t('assistant.card.nodes.usesPeer', { node: node || '?' });
      case 'settings':
        return t('assistant.card.nodes.usesSettings');
      case 'env':
        return t('assistant.card.nodes.usesEnv');
      default:
        return t('assistant.card.nodes.usesNone');
    }
  };
  const state = (n: AssistantNode): { tone: BadgeTone; text: string; hint?: string } => {
    if (n.stale) return { tone: 'neutral', text: t('assistant.card.nodes.stale') };
    if (!n.service) return { tone: 'neutral', text: t('assistant.card.nodes.noService') };
    if (n.gate === 'disabled_resources') return { tone: 'warn', text: t('assistant.card.nodes.disabled'), hint: t('assistant.card.nodes.disabledHint') };
    if (n.definition === 'outdated') return n.healthy ? { tone: 'warn', text: t('assistant.card.nodes.oldScript'), hint: t('assistant.card.nodes.oldScriptHint') } : { tone: 'danger', text: t('assistant.card.nodes.runningDown') };
    if (n.gate === 'waiting_model') return { tone: 'warn', text: t('assistant.card.nodes.waiting') };
    return n.healthy ? { tone: 'ok', text: t('assistant.card.nodes.running') } : { tone: 'danger', text: t('assistant.card.nodes.runningDown') };
  };
  const model = (n: AssistantNode) => {
    if (n.stale || !n.service) return '—';
    if (n.model_sync === 'running') return <StatusBadge tone="running" label={t('assistant.card.nodes.syncing')} />;
    if (n.model_sync === 'failed' && !n.model_file) {
      return <StatusBadge tone="danger" label={t('assistant.card.nodes.syncFailed')} title={(locale === 'en' && n.model_sync_error_en) || n.model_sync_error} />;
    }
    const state = nodeModelState(n);
    const has = state === 'different'
      ? <span className="inline-flex items-center gap-1"><StatusBadge tone="warn" label={t('assistant.card.nodes.modelDiff')} /><InfoHint text={t('assistant.card.nodes.modelDiffHint', { name: n.model_name || shortSha(n.model_sha256) })} /></span>
      : <StatusBadge tone={state === 'same' ? 'ok' : 'neutral'} label={state === 'same' ? t('assistant.card.nodes.modelSame') : t('assistant.card.nodes.modelNo')} />;
    // The node's own fitness-check verdict (published with its heartbeat); an older node without it falls back to this node's status.
    const verdict = n.model_check_verdict || (n.self && st.model_check?.verdict ? st.model_check.verdict : '');
    if (n.model_file && verdict) {
      const tone = n.model_check_verdict ? verdictTone(verdict) : checkTone(st.model_check);
      return <span className="inline-flex flex-wrap items-center gap-1">{has}<StatusBadge tone={tone} label={t(`assistant.model.check.v.${verdict}`)} />{n.model_check_at && <span className="text-xs text-muted">{fmtDateTime(n.model_check_at)}</span>}{n.model_check_busy_at && <span className="text-xs text-muted" data-testid="node-model-busy">{t('assistant.model.check.busyShort')}</span>}</span>;
    }
    return has;
  };
  // The context the node's server runs with, what it was asked for and its OWN memory limit (the setting is cluster-wide, the limit is per node);
  // a node whose start script predates wrapper 3 keeps 4096 and says why, a node that fell back to 4096 says why below the table (2.0.141).
  const ctxCell = (n: AssistantNode) => {
    const v = nodeContextView(n);
    if (!v) return '—';
    if (v.state === 'needs_update') return <span className="inline-flex items-center gap-1">4096<InfoHint text={t('assistant.model.ctx.nodeUpdate')} /></span>;
    const badge = v.state === 'fallback' ? <StatusBadge tone="warn" label={t('assistant.model.ctx.nodeFallback', { n: v.applied || 4096 })} testId={`assistant-node-ctx-fallback-${n.node}`} />
      : v.state === 'waiting' ? <span className="inline-flex items-center gap-1"><StatusBadge tone="running" label={t('assistant.model.ctx.nodeWaiting', { n: v.waiting })} /><InfoHint text={t('assistant.model.ctx.nodeWaitingHint', { n: v.waiting, want: v.asked })} /></span>
        : v.state === 'restarting' ? <StatusBadge tone="running" label={t('assistant.model.ctx.nodeRestarting', { want: v.asked })} />
          : null;
    return <span className="inline-flex flex-wrap items-center gap-1">{v.applied ? String(v.applied) : '—'}{badge}</span>;
  };
  const askedCell = (n: AssistantNode) => { const v = nodeContextView(n); return v && v.asked ? String(v.asked) : '—'; };
  const limitCell = (n: AssistantNode) => {
    const v = nodeContextView(n);
    if (!v || !v.limit) return '—';
    return <span className="inline-flex flex-wrap items-center gap-1">{gib(v.limit)}{n.model_slow && <><StatusBadge tone="warn" label={t('assistant.model.ctx.slowBadge')} testId={`assistant-node-slow-${n.node}`} /><InfoHint text={t('assistant.model.ctx.slowHint', { g: raiseToGiB(v.limit * 1.25) })} /></>}</span>;
  };
  // One line per node that fell back: why, with the numbers, and how to raise the limit on THAT node.
  const fellBack = nodes.map((n) => ({ n, v: nodeContextView(n) })).filter((x) => x.v?.state === 'fallback');
  const columns: Column<AssistantNode>[] = [
    {
      key: 'node',
      header: t('assistant.card.nodes.node'),
      render: (n) => (
        <span data-testid={`assistant-node-${n.node}`}>
          <span className="font-mono">{n.node}</span>
          {n.self && <span className="ml-1 text-muted">({t('assistant.card.nodes.self')})</span>}
        </span>
      ),
    },
    {
      key: 'state',
      header: t('assistant.card.nodes.state'),
      render: (n) => {
        const s = state(n);
        return (
          <span className="inline-flex items-center gap-1">
            <StatusBadge tone={s.tone} label={s.text} />
            {s.hint && <InfoHint text={s.hint} />}
          </span>
        );
      },
    },
    { key: 'model', header: t('assistant.card.nodes.model'), render: model },
    { key: 'ctx', header: t('assistant.model.ctx.col'), className: 'tabular-nums', render: ctxCell },
    { key: 'ctxAsked', header: t('assistant.model.ctx.nodeAsked'), className: 'tabular-nums', render: askedCell },
    { key: 'ctxLimit', header: t('assistant.model.ctx.nodeLimit'), className: 'tabular-nums', render: limitCell },
    { key: 'uses', header: t('assistant.card.nodes.uses'), render: (n) => (n.stale ? '—' : n.uses_reason === 'slow' && n.uses_via === 'peer'
      ? <span className="inline-flex flex-wrap items-center gap-1" data-testid={`assistant-node-uses-slow-${n.node}`}>{t('assistant.card.nodes.usesPeerSlow', { node: n.uses_node || '?', tps: fmtFixed(n.gen_tps ?? 0, 2) })}<InfoHint text={t('assistant.card.nodes.usesPeerSlowHint', { floor: 1.5, back: 3 })} /></span>
      : n.uses_reason === 'model_slow' && n.uses_via === 'peer'
        ? <span className="inline-flex flex-wrap items-center gap-1" data-testid={`assistant-node-uses-model-slow-${n.node}`}>{t('assistant.card.nodes.usesPeerModelSlow', { node: n.uses_node || '?' })}<InfoHint text={t('assistant.card.nodes.usesPeerModelSlowHint')} /></span>
        : uses(n.uses_via, n.uses_node)) },
    { key: 'mem', header: t('assistant.card.nodes.memory'), className: 'tabular-nums', render: (n) => (n.mem_gib ? t('assistant.card.nodes.memValue', { mem: n.mem_gib }) : '—') },
    { key: 'cpus', header: t('assistant.card.nodes.cpus'), className: 'tabular-nums', render: (n) => (n.mem_gib ? String(n.cpus ?? '—') : '—') },
  ];
  return (
    <Card testId="assistant-nodes">
      <CardHeader
        title={t('assistant.card.nodes.title')}
        info={st.active_via !== 'settings' ? t('assistant.card.nodes.hint') : undefined}
        actions={<MetaList items={[{ label: t('assistant.card.meta.requests'), value: uses(st.active_via, st.active_node) }]} />}
      />
      <div className="space-y-2 p-4 pt-2">
        {st.active_via === 'settings' && <Notice tone="info" role="status">{t('assistant.card.nodes.manual')}</Notice>}
        <DataTable columns={columns} rows={nodes} rowKey={(n) => n.node} dense ariaLabel={t('assistant.card.nodes.title')} />
        {fellBack.map(({ n, v }) => v && (
          <Notice key={n.node} tone="warn" role="status" testId={`assistant-node-ctx-note-${n.node}`}>
            <span className="inline-flex flex-wrap items-center gap-1">
              <span className="font-mono">{n.node}:</span>
              {v.reason === 'oom'
                ? t('assistant.model.ctx.nodeFallbackOom', { n: v.applied || 4096, want: v.asked })
                : v.doesNotFit
                ? t('assistant.model.ctx.nodeFallbackFit', { n: v.applied || 4096, want: v.asked, limit: gib(v.limit), need: gib(v.need) })
                : t('assistant.model.ctx.nodeFallbackGeneric', { n: v.applied || 4096, want: v.asked })}
              <InfoHint text={t('assistant.model.ctx.nodeRaise', { g: v.reason === 'oom' ? Math.max(v.need ? raiseToGiB(v.need) : 0, raiseToGiB(v.limit) + 2) : (v.need ? raiseToGiB(v.need) : raiseToGiB(v.limit) + 2) })} />
            </span>
          </Notice>
        ))}
      </div>
    </Card>
  );
}
