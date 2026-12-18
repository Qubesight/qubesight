// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Settings -> Assistant -> Large models (Enterprise): OpenAI, Anthropic, Azure OpenAI, Azure AI Foundry, Gemini, Mistral, Bedrock, an
// OpenAI-compatible server and Ollama. An administrator adds providers, tests them and activates one; when the active provider does not
// answer, the assistant falls back to the local model. Secrets stay encrypted on the server and never come back to the browser (only a
// "saved" flag does).

import React, { useMemo, useState } from 'react';
import { ListRestart, Pencil, PlayCircle, Plus, Power, Trash2 } from 'lucide-react';
import { noticeText, type UiNotice } from '@/lib/notice';
import { useI18n } from '@/i18n';
import { fetchWithRetry } from '@/lib/api';
import { apiErrorText } from '@/lib/apiError';
import { fmtDateTime, fmtNum } from '@/lib/format';
import InfoHint from '@/components/ui/InfoHint';
import ComboInput from '@/components/ui/ComboInput';
import { SkeletonRows } from '@/components/ui/Skeleton';
import { useConfirm } from '@/components/ui/ConfirmModal';
import { Card, CardHeader } from '@/components/ui/Card';
import DataTable, { type Column } from '@/components/ui/DataTable';
import MetaList from '@/components/ui/MetaList';
import Notice from '@/components/ui/Notice';
import RowActions from '@/components/ui/RowActions';
import StatusBadge from '@/components/ui/StatusBadge';
import { Btn, Field, Modal, NumInput, Select, Textarea, TextInput, useApi } from '@/components/assurance/shared';
import { DataPolicyChoice, DataPolicyLabel, type DataPolicy } from '@/components/assistant/DataPolicyChoice';

type LLMKind = 'openai' | 'anthropic' | 'azure_openai' | 'azure_foundry' | 'gemini' | 'mistral' | 'bedrock' | 'openai_compatible' | 'ollama';

interface LLMProvider {
  id: number;
  name: string;
  kind: LLMKind;
  base_url: string;
  model: string;
  api_version: string;
  region: string;
  access_key_id: string;
  ca_pem: string;
  mask_literals: boolean;
  effective_data_policy?: DataPolicy;
  timeout_seconds: number;
  active: boolean;
  has_secret: boolean;
  has_session_token: boolean;
  workspace_id?: string;
  organization?: string;
  project?: string;
  azure_auth?: string;
  tenant_id?: string;
  client_id?: string;
  authority_host?: string;
  has_client_secret?: boolean;
  header_names?: string[];
  header_warnings?: string[];
  last_test_at?: string;
  last_test_ok?: boolean;
  last_test_ms?: number;
  last_test_error?: string;
  updated_at: string;
  updated_by: string;
}

interface LLMStatus {
  enterprise: boolean;
  active: boolean;
  provider?: string;
  kind?: string;
  model?: string;
  last_error?: string;
  last_error_msg?: { tr: string; en: string };
  last_error_at?: string;
  last_ok_at?: string;
  last_error_vendor?: string;
  failing?: boolean;
  cooling_down: boolean;
}

/**
 * A passed test only says the provider worked at that moment. While the active provider is failing, a green "Test passed" next to the red
 * "Failing" badge contradicts it, so an older passed test is shown as outdated (warning) instead.
 */
function testIsStale(p: Pick<LLMProvider, 'active' | 'last_test_ok'>, st?: Pick<LLMStatus, 'failing'>): boolean {
  return !!p.active && !!st?.failing && !!p.last_test_ok;
}
function testBadgeTone(p: LLMProvider, st?: LLMStatus): 'ok' | 'warn' | 'danger' {
  if (testIsStale(p, st)) return 'warn';
  return p.last_test_ok ? 'ok' : 'danger';
}
function testBadgeLabel(p: LLMProvider, st?: LLMStatus): 'stale' | 'ok' | 'fail' {
  if (testIsStale(p, st)) return 'stale';
  return p.last_test_ok ? 'ok' : 'fail';
}

interface ListResp {
  providers: LLMProvider[];
  kinds: LLMKind[];
  enterprise: boolean;
  status: LLMStatus;
}

interface TestResult {
  ok: boolean;
  ms: number;
  model?: string;
  plan?: unknown;
  tokens: [number, number];
  error?: string;
  error_en?: string;
  message?: { tr: string; en: string };
}

const URL_ = '/api/v1/analysis/assistant/providers';
const KINDS: LLMKind[] = ['openai', 'anthropic', 'azure_openai', 'azure_foundry', 'gemini', 'mistral', 'bedrock', 'openai_compatible', 'ollama'];

// Which fields each provider kind shows and requires.
type FieldKey = 'base_url' | 'secret' | 'model' | 'api_version' | 'region' | 'access_key_id' | 'session_token' | 'ca_pem';
const FIELDS: Record<LLMKind, { show: FieldKey[]; required: FieldKey[]; baseURLPlaceholder?: string; modelPlaceholder?: string }> = {
  openai: { show: ['secret', 'model', 'base_url'], required: ['secret', 'model'], baseURLPlaceholder: 'https://api.openai.com/v1', modelPlaceholder: 'gpt-4.1' },
  anthropic: { show: ['secret', 'model', 'base_url'], required: ['secret', 'model'], baseURLPlaceholder: 'https://api.anthropic.com', modelPlaceholder: 'claude-sonnet-4-5' },
  azure_openai: { show: ['base_url', 'secret', 'model', 'api_version'], required: ['base_url', 'secret', 'model'], baseURLPlaceholder: 'https://<resource>.openai.azure.com', modelPlaceholder: 'gpt-4o-deployment' },
  azure_foundry: { show: ['base_url', 'secret', 'model', 'api_version'], required: ['base_url', 'secret', 'model'], baseURLPlaceholder: 'https://<resource>.services.ai.azure.com/models', modelPlaceholder: 'Mistral-Large-2411' },
  gemini: { show: ['secret', 'model', 'base_url'], required: ['secret', 'model'], baseURLPlaceholder: 'https://generativelanguage.googleapis.com/v1beta', modelPlaceholder: 'gemini-2.5-flash' },
  mistral: { show: ['secret', 'model', 'base_url'], required: ['secret', 'model'], baseURLPlaceholder: 'https://api.mistral.ai/v1', modelPlaceholder: 'mistral-large-latest' },
  bedrock: { show: ['region', 'model', 'access_key_id', 'secret', 'session_token', 'base_url'], required: ['region', 'model'], baseURLPlaceholder: 'https://bedrock-runtime.<region>.amazonaws.com', modelPlaceholder: 'eu.anthropic.claude-sonnet-4-5-20250929-v1:0' },
  openai_compatible: { show: ['base_url', 'secret', 'model', 'ca_pem'], required: ['base_url', 'model'], baseURLPlaceholder: 'https://llm.example.com/v1', modelPlaceholder: 'qwen3-32b' },
  ollama: { show: ['base_url', 'model', 'secret', 'ca_pem'], required: ['base_url', 'model'], baseURLPlaceholder: 'http://192.0.2.10:11434', modelPlaceholder: 'qwen3:8b' },
};

interface Form {
  id: number;
  name: string;
  kind: LLMKind;
  base_url: string;
  model: string;
  api_version: string;
  region: string;
  access_key_id: string;
  secret: string;
  session_token: string;
  clear_session_token: boolean;
  ca_pem: string;
  data_policy: DataPolicy;
  timeout_seconds: number;
  has_secret: boolean;
  has_session_token: boolean;
  workspace_id: string;
  organization: string;
  project: string;
  azure_auth: 'key' | 'entra' | 'managed_identity';
  tenant_id: string;
  client_id: string;
  authority_host: string;
  client_secret: string;
  has_client_secret: boolean;
  // Extra headers: saved values never come back to the browser (empty keeps the saved value).
  headers: { name: string; value: string; saved: boolean }[];
}

const AUTH_HEADERS = ['authorization', 'api-key', 'x-api-key', 'x-goog-api-key', 'anthropic-version'];

const emptyForm = (kind: LLMKind = 'openai'): Form => ({
  id: 0, name: '', kind, base_url: '', model: '', api_version: '', region: '', access_key_id: '', secret: '', session_token: '',
  clear_session_token: false, ca_pem: '', data_policy: 'smart', timeout_seconds: 30, has_secret: false, has_session_token: false,
  workspace_id: '', organization: '', project: '', azure_auth: 'key', tenant_id: '', client_id: '', authority_host: '', client_secret: '',
  has_client_secret: false, headers: [],
});

const fromProvider = (p: LLMProvider): Form => ({
  ...emptyForm(p.kind), id: p.id, name: p.name, base_url: p.base_url, model: p.model, api_version: p.api_version, region: p.region,
  access_key_id: p.access_key_id, ca_pem: p.ca_pem, data_policy: p.effective_data_policy || (p.mask_literals ? 'smart' : 'open'), timeout_seconds: p.timeout_seconds,
  has_secret: p.has_secret, has_session_token: p.has_session_token, workspace_id: p.workspace_id || '', organization: p.organization || '',
  project: p.project || '', azure_auth: (p.azure_auth as Form['azure_auth']) || 'key', tenant_id: p.tenant_id || '', client_id: p.client_id || '',
  authority_host: p.authority_host || '', has_client_secret: !!p.has_client_secret,
  headers: (p.header_names || []).map((name) => ({ name, value: '', saved: true })),
});

async function call<T>(method: string, url: string, body?: unknown): Promise<{ ok: boolean; data: T | null; err: string }> {
  const r = await fetchWithRetry<T>(url, {
    method, maxRetries: 0, useCache: false, bypassCache: true, timeoutMs: 130000,
    headers: body !== undefined ? { 'Content-Type': 'application/json' } : undefined,
    body: body !== undefined ? JSON.stringify(body) : undefined,
  });
  return { ok: r.ok, data: (r.data as T) ?? null, err: r.ok ? '' : apiErrorText(r.error) || `HTTP ${r.status}` };
}

export default function LLMProvidersPanel({ canEdit }: { canEdit: boolean }) {
  const { t, locale } = useI18n();
  const api = useApi<ListResp>(canEdit ? URL_ : null, 0);
  const [ask, confirmEl] = useConfirm();
  const [form, setForm] = useState<Form | null>(null);
  const [notice, setNotice] = useState<UiNotice | null>(null);
  const [busy, setBusy] = useState('');
  const d = api.data;
  const ee = d?.enterprise ?? false;
  const st = d?.status;

  const act = async (key: string, fn: () => Promise<{ ok: boolean; err: string }>, ok: Pick<UiNotice, 'key' | 'params'>) => {
    setBusy(key);
    setNotice(null);
    try {
      const r = await fn();
      setNotice(r.ok ? { ok: true, ...ok } : { ok: false, text: r.err });
      await api.reload();
    } finally {
      setBusy('');
    }
  };

  if (!canEdit) {
    return (
      <Card testId="llm-panel">
        <CardHeader title={t('assistant.llm.title')} info={t('assistant.llm.intro')} guide="integrations/llm-providers/" />
        <div className="p-4">
          <Notice tone="neutral" role="status">{t('assistant.llm.adminOnly')}</Notice>
        </div>
      </Card>
    );
  }

  const remove = async (p: LLMProvider) => {
    if (!(await ask({ title: t('assistant.llm.deleteTitle', { name: p.name }), body: t('assistant.llm.deleteBody'), tone: 'danger' }))) return;
    void act(`del-${p.id}`, () => call('DELETE', `${URL_}/${p.id}`), { key: 'assistant.llm.deleted' });
  };
  const columns: Column<LLMProvider>[] = [
    {
      key: 'name',
      header: t('assistant.llm.col.name'),
      render: (p) => (
        <span className="inline-flex flex-wrap items-center gap-2">
          <span className="font-medium">{p.name}</span>
          {p.active && <StatusBadge tone="ok" label={t('assistant.llm.active')} />}
          {p.active && st?.failing && <StatusBadge tone="danger" label={t('assistant.llm.failingBadge')} title={st.last_error_vendor || undefined} />}
        </span>
      ),
    },
    { key: 'kind', header: t('assistant.llm.col.kind'), render: (p) => t(`assistant.llm.kinds.${p.kind}`) },
    { key: 'model', header: t('assistant.llm.col.model'), render: (p) => <span className="break-all font-mono text-xs">{p.model || '—'}</span> },
    { key: 'policy', header: t('dataPolicy.col'), render: (p) => <DataPolicyLabel value={p.effective_data_policy || (p.mask_literals ? 'smart' : 'open')} /> },
    {
      key: 'test',
      header: t('assistant.llm.col.test'),
      render: (p) =>
        p.last_test_at ? (
          <StatusBadge
            tone={testBadgeTone(p, st)}
            label={testBadgeLabel(p, st) === 'stale' ? t('assistant.llm.testOKStale', { ms: fmtNum(p.last_test_ms ?? 0) }) : p.last_test_ok ? t('assistant.llm.testOK', { ms: fmtNum(p.last_test_ms ?? 0) }) : t('assistant.llm.testFail')}
            title={p.last_test_error || undefined}
          />
        ) : (
          '—'
        ),
    },
    { key: 'testedAt', header: t('assistant.llm.col.testedAt'), className: 'whitespace-nowrap tabular-nums text-muted', render: (p) => (p.last_test_at ? fmtDateTime(p.last_test_at) : '—') },
  ];

  return (
    <Card testId="llm-panel">
      <CardHeader
        title={t('assistant.llm.title')}
        info={t('assistant.llm.intro')}
        guide="integrations/llm-providers/"
        actions={
          <>
            {st?.active && (
              <Btn loading={busy === 'deact'} testId="llm-deactivate" onClick={() => void act('deact', () => call('POST', `${URL_}/deactivate`), { key: 'assistant.llm.deactivated' })}>
                <ListRestart className="h-3.5 w-3.5" /> {t('assistant.llm.deactivate')}
              </Btn>
            )}
            {ee && (
              <Btn variant="primary" onClick={() => setForm(emptyForm())} testId="llm-add">
                <Plus className="h-3.5 w-3.5" /> {t('assistant.llm.add')}
              </Btn>
            )}
          </>
        }
      />
      {!d ? (
        <div className="p-4">{api.error ? <Notice tone="danger" role="alert">{api.error}</Notice> : <SkeletonRows rows={4} cols={5} />}</div>
      ) : (
        <div className="space-y-3 p-4" data-testid="llm-providers">
          {!ee && <Notice tone="warn" role="status" testId="llm-ee-note">{t('assistant.llm.enterpriseNote')}</Notice>}
          <MetaList
            testId="llm-status"
            items={[
              {
                label: t('assistant.llm.nowUsing'),
                value: st?.active ? <StatusBadge tone="info" label={st.provider || ''} /> : <span className="inline-flex items-center gap-1"><StatusBadge tone="neutral" label={t('assistant.llm.usingLocal')} /> <InfoHint text={t('assistant.llm.localSpeedHint')} /></span>,
              },
              { label: t('assistant.llm.col.model'), value: <span className="font-mono text-xs">{st?.model}</span>, hidden: !st?.active },
              { label: t('assistant.llm.fallback'), value: <StatusBadge tone="warn" label={t('assistant.llm.cooling')} />, hidden: !st?.cooling_down },
            ]}
          />
          {st?.last_error && st.last_error_at && (
            <Notice tone={st.failing ? 'danger' : 'warn'} role={st.failing ? 'alert' : 'status'} testId="llm-last-error">
              <span title={st.last_error}>
                {st.failing
                  ? t('assistant.llm.failingNotice', { at: fmtDateTime(st.last_error_at), vendor: st.last_error_vendor || st.last_error })
                  : t('assistant.llm.lastError', { at: fmtDateTime(st.last_error_at), err: st.last_error_msg ? (locale === 'en' ? st.last_error_msg.en : st.last_error_msg.tr) : st.last_error })}
              </span>
              {st.failing && st.last_error_msg && <span className="ml-1 text-muted">{locale === 'en' ? st.last_error_msg.en : st.last_error_msg.tr}</span>}
            </Notice>
          )}
          <DataTable
            columns={columns}
            rows={d.providers}
            rowKey={(p) => p.id}
            rowTestId="llm-row"
            ariaLabel={t('assistant.llm.title')}
            emptyTitle={t('assistant.llm.empty')}
            rowActions={(p) => (
              <RowActions
                testId={`llm-actions-${p.id}`}
                menuLabel={p.name}
                items={[
                  {
                    id: 'use',
                    label: t('assistant.llm.use'),
                    icon: Power,
                    hidden: !ee || p.active,
                    disabled: busy === `use-${p.id}`,
                    testId: `llm-use-${p.id}`,
                    onSelect: () => void act(`use-${p.id}`, () => call('POST', `${URL_}/${p.id}/activate`), { key: 'assistant.llm.activated', params: { name: p.name } }),
                  },
                  { id: 'edit', label: t('common.edit'), icon: Pencil, hidden: !ee, testId: `llm-edit-${p.id}`, onSelect: () => setForm(fromProvider(p)) },
                  { id: 'delete', label: t('common.delete'), icon: Trash2, danger: true, disabled: busy === `del-${p.id}`, testId: `llm-delete-${p.id}`, onSelect: () => void remove(p) },
                ]}
              />
            )}
          />
          {notice && (
            <Notice tone={notice.ok ? 'ok' : 'danger'} role="status" testId="llm-notice">
              {noticeText(t, notice)}
            </Notice>
          )}
        </div>
      )}
      {form && (
        <ProviderForm
          initial={form}
          onClose={() => setForm(null)}
          onSaved={(name) => {
            setForm(null);
            setNotice({ ok: true, key: 'assistant.llm.saved', params: { name } });
            void api.reload();
          }}
        />
      )}
      {confirmEl}
    </Card>
  );
}

function ProviderForm({ initial, onClose, onSaved }: { initial: Form; onClose: () => void; onSaved: (name: string) => void }) {
  const { t, locale } = useI18n();
  const [f, setF] = useState<Form>(initial);
  const [models, setModels] = useState<string[]>([]);
  const [modelsNote, setModelsNote] = useState('');
  const [test, setTest] = useState<TestResult | null>(null);
  const [err, setErr] = useState('');
  const [busy, setBusy] = useState('');
  const spec = FIELDS[f.kind];
  const show = (k: FieldKey) => spec.show.includes(k);
  const isAzure = f.kind === 'azure_openai' || f.kind === 'azure_foundry';
  const tokenAuth = isAzure && f.azure_auth !== 'key';
  const req = (k: FieldKey) => spec.required.includes(k) && !(k === 'secret' && ((f.has_secret && f.kind === initial.kind) || tokenAuth));
  const set = <K extends keyof Form>(k: K, v: Form[K]) => setF((o) => ({ ...o, [k]: v }));
  const body = useMemo(() => {
    const { has_secret, has_session_token, has_client_secret, headers, ...rest } = f; // eslint-disable-line @typescript-eslint/no-unused-vars
    const map: Record<string, string> = {};
    for (const h of headers) if (h.name.trim()) map[h.name.trim()] = h.value;
    return { ...rest, headers: map };
  }, [f]);
  const authOverride = f.headers.some((h) => AUTH_HEADERS.includes(h.name.trim().toLowerCase()));
  const entraMissing = isAzure && f.azure_auth === 'entra' &&
    (!f.tenant_id.trim() || !f.client_id.trim() || (!f.client_secret.trim() && !(f.has_client_secret && f.kind === initial.kind)));
  const setHeader = (i: number, patch: Partial<Form['headers'][number]>) => setF((o) => ({ ...o, headers: o.headers.map((h, j) => (j === i ? { ...h, ...patch } : h)) }));
  const secretLabel = f.kind === 'bedrock' ? (f.access_key_id ? t('assistant.llm.f.awsSecret') : t('assistant.llm.f.bedrockKey')) : t('assistant.llm.f.apiKey');
  const keptSecret = f.has_secret && f.kind === initial.kind;
  const missing = [...spec.required.filter((k) => req(k) && !String(f[k as keyof Form] ?? '').trim()), ...(entraMissing ? ['entra'] : [])];

  const fetchModels = async () => {
    setBusy('models');
    setModelsNote('');
    const r = await call<{ models: string[]; unsupported?: boolean; error?: { tr: string; en: string }; detail?: string; detail_en?: string }>('POST', `${URL_}/models`, body);
    setBusy('');
    if (!r.ok || !r.data) {
      setModelsNote(r.err);
      return;
    }
    if (r.data.error) {
      setModelsNote(`${locale === 'en' ? r.data.error.en : r.data.error.tr}${r.data.detail ? ` (${locale === 'en' && r.data.detail_en ? r.data.detail_en : r.data.detail})` : ''}`);
      return;
    }
    if (r.data.unsupported) {
      setModelsNote(t('assistant.llm.modelsUnsupported'));
      return;
    }
    setModels(r.data.models);
    setModelsNote(t('assistant.llm.modelsFound', { n: String(r.data.models.length) }));
  };
  const runTest = async () => {
    setBusy('test');
    setTest(null);
    setErr('');
    const r = await call<TestResult>('POST', `${URL_}/test`, body);
    setBusy('');
    if (!r.ok || !r.data) setErr(r.err);
    else setTest(r.data);
  };
  const save = async () => {
    setBusy('save');
    setErr('');
    const r = await call<LLMProvider>(f.id ? 'PUT' : 'POST', f.id ? `${URL_}/${f.id}` : URL_, body);
    setBusy('');
    if (r.ok) onSaved(f.name);
    else setErr(r.err);
  };

  return (
    <Modal
      open
      wide
      onClose={onClose}
      title={f.id ? t('assistant.llm.editTitle', { name: initial.name }) : t('assistant.llm.addTitle')}
      footer={
        <>
          <Btn onClick={() => void runTest()} loading={busy === 'test'} disabled={missing.length > 0} testId="llm-test">
            <PlayCircle className="w-3.5 h-3.5" /> {t('assistant.llm.test')}
          </Btn>
          <Btn variant="primary" onClick={() => void save()} loading={busy === 'save'} disabled={missing.length > 0 || !f.name.trim()} testId="llm-save">
            {t('common.save')}
          </Btn>
        </>
      }
    >
      <div className="grid gap-3 sm:grid-cols-2 text-sm">
        <Field label={t('assistant.llm.f.kind')}>
          <Select value={f.kind} onChange={(v) => { setF((o) => ({ ...o, kind: v as LLMKind })); setModels([]); setModelsNote(''); setTest(null); }}
            options={KINDS.map((k) => ({ value: k, label: t(`assistant.llm.kinds.${k}`) }))} />
        </Field>
        <Field label={t('assistant.llm.f.name')}>
          <TextInput value={f.name} onChange={(e) => set('name', e.target.value)} maxLength={80} placeholder={t(`assistant.llm.kinds.${f.kind}`)} data-testid="llm-name" />
        </Field>
        {show('base_url') && (
          <Field label={t(`assistant.llm.f.baseUrl.${f.kind}`)} required={req('base_url')} hint={req('base_url') ? undefined : t('assistant.llm.f.baseUrlOptional')} className="sm:col-span-2">
            <TextInput value={f.base_url} onChange={(e) => set('base_url', e.target.value)} placeholder={spec.baseURLPlaceholder} maxLength={300} data-testid="llm-base-url" />
          </Field>
        )}
        {show('region') && (
          <Field label={t('assistant.llm.f.region')} required>
            <TextInput value={f.region} onChange={(e) => set('region', e.target.value)} placeholder="eu-central-1" maxLength={40} />
          </Field>
        )}
        {show('access_key_id') && (
          <Field label={t('assistant.llm.f.accessKeyId')} hint={t('assistant.llm.f.bedrockAuthHint')}>
            <TextInput value={f.access_key_id} onChange={(e) => set('access_key_id', e.target.value)} maxLength={128} autoComplete="off" />
          </Field>
        )}
        {isAzure && (
          <Field label={t('assistant.llm.f.azureAuth')} className="sm:col-span-2">
            <Select value={f.azure_auth} onChange={(v) => set('azure_auth', v as Form['azure_auth'])}
              options={(['key', 'entra', 'managed_identity'] as const).map((a) => ({ value: a, label: t(`assistant.llm.f.azureAuthMode.${a}`) }))} />
          </Field>
        )}
        {isAzure && f.azure_auth === 'entra' && (
          <>
            <Field label={t('assistant.llm.f.tenantId')} required hint={t('assistant.llm.f.entraHint')}>
              <TextInput value={f.tenant_id} onChange={(e) => set('tenant_id', e.target.value)} maxLength={128} placeholder="example.onmicrosoft.com" data-testid="llm-tenant" />
            </Field>
            <Field label={t('assistant.llm.f.clientId')} required>
              <TextInput value={f.client_id} onChange={(e) => set('client_id', e.target.value)} maxLength={128} autoComplete="off" data-testid="llm-client-id" />
            </Field>
            <Field label={t('assistant.llm.f.clientSecret')} required hint={f.has_client_secret && f.kind === initial.kind ? t('assistant.llm.f.secretKept') : undefined} hintVisible>
              <TextInput type="password" value={f.client_secret} onChange={(e) => set('client_secret', e.target.value)} autoComplete="new-password" maxLength={4096}
                placeholder={f.has_client_secret && f.kind === initial.kind ? '••••••••' : ''} data-testid="llm-client-secret" />
            </Field>
            <Field label={t('assistant.llm.f.authorityHost')} hint={t('assistant.llm.f.authorityHostHint')}>
              <TextInput value={f.authority_host} onChange={(e) => set('authority_host', e.target.value)} placeholder="https://login.microsoftonline.com" maxLength={300} />
            </Field>
          </>
        )}
        {isAzure && f.azure_auth === 'managed_identity' && (
          <>
            <Field label={t('assistant.llm.f.miClientId')} hint={`${t('assistant.llm.f.miClientIdHint')} ${t('assistant.llm.f.miHint')}`}>
              <TextInput value={f.client_id} onChange={(e) => set('client_id', e.target.value)} maxLength={128} autoComplete="off" />
            </Field>
          </>
        )}
        {f.kind === 'anthropic' && (
          <Field label={t('assistant.llm.f.workspaceId')} hint={t('assistant.llm.f.workspaceIdHint')}>
            <TextInput value={f.workspace_id} onChange={(e) => set('workspace_id', e.target.value)} maxLength={128} placeholder="wrkspc_…" data-testid="llm-workspace" />
          </Field>
        )}
        {(f.kind === 'openai' || f.kind === 'openai_compatible') && (
          <>
            <Field label={t('assistant.llm.f.organization')} hint={t('assistant.llm.f.organizationHint')}>
              <TextInput value={f.organization} onChange={(e) => set('organization', e.target.value)} maxLength={128} placeholder="org-XXXXXXXX" />
            </Field>
            <Field label={t('assistant.llm.f.project')}>
              <TextInput value={f.project} onChange={(e) => set('project', e.target.value)} maxLength={128} placeholder="proj_…" />
            </Field>
          </>
        )}
        {show('secret') && !tokenAuth && (
          <Field label={secretLabel} required={req('secret')} hint={keptSecret ? t('assistant.llm.f.secretKept') : undefined} hintVisible>
            <TextInput type="password" value={f.secret} onChange={(e) => set('secret', e.target.value)} autoComplete="new-password"
              placeholder={keptSecret ? '••••••••' : ''} maxLength={4096} data-testid="llm-secret" />
          </Field>
        )}
        {show('session_token') && f.access_key_id && (
          <Field label={t('assistant.llm.f.sessionToken')} hint={f.has_session_token ? t('assistant.llm.f.secretKept') : undefined} hintVisible>
            <TextInput type="password" value={f.session_token} onChange={(e) => set('session_token', e.target.value)} autoComplete="new-password" maxLength={4096} />
          </Field>
        )}
        {show('model') && (
          <Field label={t(f.kind === 'azure_openai' ? 'assistant.llm.f.deployment' : 'assistant.llm.f.model')} required className="sm:col-span-2">
            <div className="flex gap-2">
              <ComboInput value={f.model} onChange={(v) => set('model', v)} options={models} placeholder={spec.modelPlaceholder} maxLength={200} className="min-w-0 flex-1" testId="llm-model" toggleLabel={t('assistant.llm.modelsShow')} emptyText={t('assistant.llm.modelsNoMatch')} />
              {f.kind !== 'azure_openai' && f.kind !== 'azure_foundry' && (
                <Btn size="sm" onClick={() => void fetchModels()} loading={busy === 'models'} testId="llm-fetch-models">
                  {t('assistant.llm.fetchModels')}
                </Btn>
              )}
            </div>
            {modelsNote && <span className="text-xs text-muted break-words">{modelsNote}</span>}
          </Field>
        )}
        {show('api_version') && (
          <Field label={t('assistant.llm.f.apiVersion')} hint={t('assistant.llm.f.apiVersionHint')}>
            <TextInput value={f.api_version} onChange={(e) => set('api_version', e.target.value)} placeholder={f.kind === 'azure_openai' ? '2024-10-21' : '2024-05-01-preview'} maxLength={40} />
          </Field>
        )}
        <Field label={t('assistant.llm.f.timeout')}>
          <NumInput value={f.timeout_seconds} onChange={(n) => set('timeout_seconds', n)} min={5} max={120} />
        </Field>
        <div className="sm:col-span-2">
          <DataPolicyChoice value={f.data_policy} onChange={(v) => set('data_policy', v)} name={`llm-data-policy-${f.id}`} />
        </div>
        {show('ca_pem') && (
          <Field label={t('assistant.llm.f.caPem')} hint={t('assistant.llm.f.caPemHint')} className="sm:col-span-2">
            <Textarea value={f.ca_pem} onChange={(v) => set('ca_pem', v)} rows={3} mono placeholder={t('assistant.llm.f.caPemPlaceholder')} />
          </Field>
        )}
        <div className="sm:col-span-2 space-y-1" data-testid="llm-headers">
          <div className="flex flex-wrap items-center gap-2">
            <span className="text-xs text-muted">{t('assistant.llm.f.headers')}</span>
            <InfoHint text={t('assistant.llm.f.headersHint')} />
            <Btn size="sm" variant="ghost" onClick={() => setF((o) => ({ ...o, headers: [...o.headers, { name: '', value: '', saved: false }] }))} testId="llm-header-add">
              <Plus className="w-3.5 h-3.5" /> {t('assistant.llm.f.headerAdd')}
            </Btn>
          </div>
          {f.headers.map((h, i) => (
            <div key={i} className="flex items-center gap-2">
              <div className="w-56 shrink-0">
                <TextInput value={h.name} onChange={(e) => setHeader(i, { name: e.target.value, saved: false })} placeholder={t('assistant.llm.f.headerName')} maxLength={100} />
              </div>
              <div className="flex-1 min-w-0">
                <TextInput type="password" value={h.value} onChange={(e) => setHeader(i, { value: e.target.value })} autoComplete="new-password" maxLength={4096}
                  placeholder={h.saved ? t('assistant.llm.f.headerSaved') : t('assistant.llm.f.headerValue')} />
              </div>
              <Btn size="sm" variant="ghost" onClick={() => setF((o) => ({ ...o, headers: o.headers.filter((_, j) => j !== i) }))} title={t('assistant.llm.f.headerRemove')}>
                <Trash2 className="w-3.5 h-3.5" />
              </Btn>
            </div>
          ))}
          {authOverride && <Notice tone="warn" size="xs" role="status" testId="llm-header-auth-warning">{t('assistant.llm.f.headerAuthWarning')}</Notice>}
        </div>
      </div>
      <p className="text-xs text-muted">{t('assistant.llm.dataNoteShort')} <InfoHint text={t('assistant.llm.dataNote')} guide="integrations/llm-providers/" side="top" /></p>
      {test && (
        <div className="space-y-2 border-t border-border pt-2 text-sm" data-testid="llm-test-result">
          <MetaList
            items={[
              { label: t('assistant.llm.col.test'), value: <StatusBadge tone={test.ok ? 'ok' : 'danger'} label={test.ok ? t('assistant.llm.testPassed') : t('assistant.llm.testFail')} /> },
              { label: t('assistant.llm.testMs'), value: <span className="tabular-nums">{test.ms} ms</span> },
              { label: t('assistant.llm.col.model'), value: <span className="font-mono text-xs">{test.model || f.model}</span>, hidden: !test.ok },
              { label: t('assistant.llm.testTokens'), value: <span className="tabular-nums">{test.tokens[0]} / {test.tokens[1]}</span>, hidden: !test.ok },
            ]}
          />
          {test.message && <Notice tone="danger" role="alert" testId="llm-test-message"><span className="break-words">{locale === 'en' ? test.message.en : test.message.tr}</span></Notice>}
          {test.error && <p className="break-words text-xs text-muted">{locale === 'en' && test.error_en ? test.error_en : test.error}</p>}
          {test.plan != null && <pre className="overflow-x-auto text-xs text-muted">{JSON.stringify(test.plan)}</pre>}
        </div>
      )}
      {err && <Notice tone="danger" size="xs" role="alert"><span className="break-words">{err}</span></Notice>}
    </Modal>
  );
}
