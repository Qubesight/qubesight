// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useEffect, useId, useState, useRef } from 'react';
import { useModalFocus } from '@/components/ui/useModalFocus';
import { ArrowDown, ArrowUp, Download, Plus, RefreshCw, ScrollText, Trash2, X, Zap } from 'lucide-react';
import { formatZonedDateTime } from '@/lib/timezone';
import { useConfirm } from '@/components/ui/ConfirmModal';
import { SkeletonPanel } from '@/components/ui/Skeleton';
import { getCached, setCached, invalidateCache } from '@/lib/cache';
import { useCapabilities } from '@/lib/capabilities';
import { useI18n } from '@/i18n';
import { useAutoNotice } from '@/lib/useAutoNotice';
import { useConfigAccess } from '@/components/shell/useConfigAccess';
import AdminOnlyNote from '@/components/ui/AdminOnlyNote';
import { localizeApiBody } from '@/lib/apiError';
import InfoHint from '@/components/ui/InfoHint';
import Button from '@/components/ui/Button';
import Toolbar from '@/components/ui/Toolbar';
import StatusBadge, { type BadgeTone } from '@/components/ui/StatusBadge';
import { Kpi, KpiRow } from '@/components/ui/Kpi';
import MetaList from '@/components/ui/MetaList';
import Notice, { type NoticeTone } from '@/components/ui/Notice';
import RowActions from '@/components/ui/RowActions';
import DataTable, { type Column } from '@/components/ui/DataTable';
import EmptyState from '@/components/ui/EmptyState';
import { Card, CardHeader } from '@/components/ui/Card';
import { useSubTab } from '@/components/shell/SubTabs';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import { lazyTab } from '@/components/shell/lazyTab';

const SystemRulesView = lazyTab<{ scope: 'raw' }>(() => import('./SystemRulesView'));
const SUBS = ['policies', 'builtin', 'raw'];

// Pipeline -> Storage rules: the single place that decides what is NOT stored. Three sub-tabs:
//   - Ingest policy: ordered, Guardium-style rule set over the parsed event's fields (store / ignore / write directly / session gate).
//   - Built-in rules: rules shipped with the product (e.g. cloud management users), each with its own default.
//   - Raw-text rules: raw-line matches for lines that cannot be parsed or should never be read (rendered by SystemRulesView).
// Lines ignored by any of them are not written but are counted per rule (Pipeline -> Flow).

interface IngestCriteria {
  field: string;
  operator: string;
  value?: string;
  group?: string;
}
interface IngestRule {
  order: number;
  description: string;
  action: string;
  criteria: IngestCriteria[];
  /** SQL values of matching events are replaced by placeholders before storage. */
  mask?: boolean;
  /** trigger: extra regex that opens a SESSION_GATE session; tag: written to matching events as qs_tag. */
  params?: { trigger?: string; tag?: string };
}
interface IngestPolicy {
  id: string;
  name: string;
  source: string;
  guardium_policy_name?: string;
  description: string;
  enabled: boolean;
  rule_count: number;
  rules: IngestRule[];
  updated_at: string;
}
interface GuardiumPolicyInfo {
  name: string;
  rules: number;
}
interface BuiltinRule {
  id: string;
  enabled: boolean;
  name: string;
  name_en: string;
  description: string;
  description_en: string;
  warning: string;
  warning_en: string;
  ignored_total: number;
  last_ignored_at: string | null;
  changed_at: string | null;
  changed_by: string;
  /** Default that ships with the installation (some rules, e.g. the login heartbeat, start on). */
  default_enabled?: boolean;
}
interface WorkerStats {
  active?: boolean;
  name?: string;
  source?: string;
  rules?: number;
  evaluated?: number;
  ignored?: number;
  direct?: number;
  last_matched?: string;
}
/** Common shape of this screen's API answers (list and write endpoints). */
interface ApiBody {
  status?: string;
  message?: string;
  error?: string;
  detail?: string;
  policies?: IngestPolicy[];
  guardium_policies?: GuardiumPolicyInfo[];
  rules?: BuiltinRule[];
}

const FIELDS = [
  { value: 'db_user', key: 'dbUser' },
  { value: 'db_name', key: 'dbName' },
  { value: 'source_program', key: 'sourceProgram' },
  { value: 'client_ip', key: 'clientIp' },
  { value: 'server_ip', key: 'serverIp' },
  { value: 'client_hostname', key: 'clientHostname' },
  { value: 'server_hostname', key: 'serverHostname' },
  { value: 'os_user', key: 'osUser' },
  { value: 'service_name', key: 'serviceName' },
  { value: 'server_type', key: 'serverType' },
  { value: 'objects', key: 'objects' },
  { value: 'verb', key: 'verb' },
  { value: 'command', key: 'command' },
  { value: 'product', key: 'product' },
  { value: 'vendor', key: 'vendor' },
  { value: 'request_type', key: 'requestType' },
  { value: 'log_source', key: 'logSource' },
];

// Rule actions: Store (LOG), Ignore (IGNORE), Write directly (DIRECT: stored as received, without SQL parsing or DB_ALERT rules),
// Session gate (SESSION_GATE: nothing is stored until the session switches identity, e.g. SET ROLE; the switch and later events are).
const ACTIONS: Record<string, { tone: BadgeTone; labelKey: string }> = {
  LOG: { tone: 'ok', labelKey: 'ingestPol.rules.log' },
  IGNORE: { tone: 'danger', labelKey: 'ingestPol.rules.ignore' },
  DIRECT: { tone: 'info', labelKey: 'ingestPol.rules.direct' },
  SESSION_GATE: { tone: 'warn', labelKey: 'ingestPol.rules.sessionGate' },
};
const actionDef = (a: string) => ACTIONS[a] ?? ACTIONS.LOG;

// Preset "write what comes from Guardium directly": events with product = Guardium skip later rules and analysis (goes to the top).
const directGuardiumRule = (description: string): IngestRule => ({
  order: 1, description, action: 'DIRECT',
  criteria: [{ field: 'product', operator: 'eq', value: 'Guardium' }],
});
const isDirectGuardium = (r: IngestRule) => r.action === 'DIRECT' && r.criteria.some(c => c.field === 'product' && c.operator === 'eq' && (c.value || '').toLowerCase() === 'guardium');
const OPERATORS = [
  { value: 'eq', key: 'eq' },
  { value: 'neq', key: 'neq' },
  { value: 'contains', key: 'contains' },
  { value: 'in_group', key: 'inGroup' },
  { value: 'not_in_group', key: 'notInGroup' },
];
const emptyRule = (order: number): IngestRule => ({
  order, description: '', action: 'LOG',
  criteria: [{ field: 'db_user', operator: 'eq', value: '' }],
});

// The list position is the rule number: the server renumbers rules in array order on save.
const moveRule = (list: IngestRule[], index: number, dir: -1 | 1): IngestRule[] => {
  const to = index + dir;
  if (to < 0 || to >= list.length) return list;
  const next = list.slice();
  [next[index], next[to]] = [next[to], next[index]];
  return next;
};

const errText = (e: unknown) => (e instanceof Error ? e.message : String(e ?? ''));
const readBody = async (res: Response): Promise<ApiBody> => localizeApiBody(await res.json().catch(() => ({} as ApiBody)));

const FIELD_INPUT = 'bg-surface-2 border border-border rounded-md px-2 py-1 text-xs text-foreground focus:outline-none focus:border-primary';

/** Overlay kept for the editor and import dialogs (tests target `.fixed.inset-0`); the shared dialog focus hook adds Escape, initial focus, focus trap and focus return. */
function DialogFrame({ title, icon, hint, onClose, busy, wide, footer, children, testId }: {
  title: string; icon: React.ReactNode; hint?: React.ReactNode; onClose: () => void; busy: boolean; wide?: boolean; footer?: React.ReactNode; children: React.ReactNode; testId?: string;
}) {
  const { t } = useI18n();
  const titleId = useId();
const dialogRef = useRef<HTMLDivElement>(null);
useModalFocus(dialogRef, true, onClose, { dismissible: !busy, bodySelector: '[data-dialog-body]' });
  return (
    <div className="fixed inset-0 bg-black/70 z-[90] flex items-center justify-center p-4" onClick={() => { if (!busy) onClose(); }}>
      <div ref={dialogRef} tabIndex={-1} role="dialog" aria-modal="true" aria-labelledby={titleId} data-testid={testId}
        className={`outline-none bg-surface border border-border rounded-lg shadow-overlay w-full flex flex-col ${wide ? 'max-w-3xl max-h-[90vh]' : 'max-w-xl max-h-[85vh]'}`}
        onClick={e => e.stopPropagation()}>
        <div className="px-5 py-3.5 border-b border-border flex items-center justify-between gap-2">
          <h3 id={titleId} className="text-sm font-medium text-foreground flex items-center gap-2">{icon}{title}{hint}</h3>
          <Button variant="ghost" size="icon-sm" onClick={onClose} disabled={busy} aria-label={t('common.close')} title={t('common.close')}><X className="w-4 h-4" /></Button>
        </div>
        <div className="p-5 space-y-4 overflow-y-auto custom-scrollbar" data-dialog-body>{children}</div>
        {footer && <div className="px-5 py-3 border-t border-border flex items-center justify-end gap-2">{footer}</div>}
      </div>
    </div>
  );
}

export default function IngestPoliciesView() {
  const [sub, setSub] = useSubTab(SUBS);
  const { t, locale } = useI18n();
  const numberFmt = new Intl.NumberFormat(locale === 'en' ? 'en-US' : 'tr-TR');
  const { capabilities } = useCapabilities();
  // Only an administrator adds, edits, activates or deletes policies (the server answers 403 to the other roles).
  const { canConfigure } = useConfigAccess();
  const [ask, confirmEl] = useConfirm();
  const [mounted, setMounted] = useState(false);
  const [policies, setPolicies] = useState<IngestPolicy[]>([]);
  const [gpPolicies, setGpPolicies] = useState<GuardiumPolicyInfo[]>([]);
  const [loading, setLoading] = useState(true);
  const [workerStats, setWorkerStats] = useState<WorkerStats | null>(null);
  const [workerStatsError, setWorkerStatsError] = useState<string | null>(null);
  const [builtinRules, setBuiltinRules] = useState<BuiltinRule[]>([]);
  const [builtinError, setBuiltinError] = useState<string | null>(null);
  const [builtinSaving, setBuiltinSaving] = useState<string | null>(null);

  const [showEditor, setShowEditor] = useState(false);
  const [editingId, setEditingId] = useState<string | null>(null);
  const [polName, setPolName] = useState('');
  const [polDesc, setPolDesc] = useState('');
  const [rules, setRules] = useState<IngestRule[]>([emptyRule(1)]);
  const [saving, setSaving] = useState(false);

  const [showImport, setShowImport] = useState(false);
  const [importing, setImporting] = useState<string | null>(null);

  const [notice, setNotice] = useAutoNotice<{ type: 'success' | 'error' | 'info'; message: string }>(7000);
  const showNotice = (type: 'success' | 'error' | 'info', message: string) => setNotice({ type, message });
  // A load error stays on screen so a failed load does not look like "no policies".
  const [loadError, setLoadError] = useState<string | null>(null);
  const [gpLoadError, setGpLoadError] = useState<string | null>(null);

  // background = the 30 s poll: its errors do not open a notice each time, they only update the persistent error state.
  const load = async (force = false, background = false) => {
    const key = '/api/v1/ingest/policies';
    setLoading(true);
    try {
      if (!force) {
        const c = getCached<ApiBody>(key);
        if (c) { setPolicies(c.policies || []); setLoading(false); }
      }
      void fetch('/api/v1/worker/policy-stats', { signal: AbortSignal.timeout(10000) })
        .then(async res => {
          if (!res.ok) throw new Error(`HTTP ${res.status}`);
          setWorkerStats(localizeApiBody((await res.json()) as WorkerStats));
          setWorkerStatsError(null);
        })
        .catch(() => {
          setWorkerStats(null);
          setWorkerStatsError(t('ingestPol.errors.workerStats'));
        });
      void fetch('/api/v1/ingest/policies/builtin', { signal: AbortSignal.timeout(10000) })
        .then(async res => {
          const d: ApiBody = await res.json().catch(() => ({} as ApiBody));
          if (!res.ok) throw new Error(d?.error || `HTTP ${res.status}`);
          setBuiltinRules(d.rules || []);
          setBuiltinError(null);
        })
        .catch((e: unknown) => setBuiltinError(`${t('ingestPol.builtin.loadFailed')}: ${errText(e)}`));
      const [pRes, gRes] = await Promise.all([
        fetch(key),
        fetch('/api/v1/ingest/policies/guardium'),
      ]);
      const pd = await readBody(pRes);
      if (pRes.ok) {
        setPolicies(pd.policies || []);
        setCached(key, pd, 15000);
        setLoadError(null);
      } else {
        const msg = pd?.error || pd?.detail || `${t('ingestPol.errors.load')} (HTTP ${pRes.status})`;
        setLoadError(msg);
        if (!background) showNotice('error', msg);
      }
      const gd = await readBody(gRes);
      if (gRes.ok) {
        setGpPolicies(gd.guardium_policies || []);
        setGpLoadError(null);
      } else {
        setGpLoadError(gd?.error || gd?.detail || `${t('ingestPol.errors.load')} (HTTP ${gRes.status})`);
      }
    } catch (e: unknown) {
      const msg = errText(e) || t('ingestPol.errors.load');
      setLoadError(msg);
      if (!background) showNotice('error', msg);
    } finally {
      setLoading(false);
    }
  };

  useEffect(() => {
    setMounted(true);
    load();
    const iv = setInterval(() => load(false, true), 30000);
    return () => clearInterval(iv);
    // One load on mount and one 30 s poll for the life of the tab; `load` reads state through setters only.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  const pickLoc = (tr: string, en: string) => (locale === 'en' && en ? en : tr);

  const toggleBuiltin = async (rule: BuiltinRule) => {
    const name = pickLoc(rule.name, rule.name_en);
    const enabling = !rule.enabled;
    const ok = await ask(enabling
      ? { title: t('ingestPol.builtin.confirmOnTitle'), body: `${name}\n\n${pickLoc(rule.warning, rule.warning_en)}`, confirmLabel: t('ingestPol.builtin.turnOn') }
      : { title: t('ingestPol.builtin.confirmOffTitle'), body: t('ingestPol.builtin.confirmOff', { name }), confirmLabel: t('ingestPol.builtin.turnOff'), tone: 'primary', startOnCancel: true });
    if (!ok) return;
    setBuiltinSaving(rule.id);
    try {
      const res = await fetch('/api/v1/ingest/policies/builtin', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ id: rule.id, enabled: enabling }),
      });
      const data = await readBody(res);
      if (!res.ok || data.status === 'error') throw new Error(data.error || data.message || t('ingestPol.builtin.saveFailed'));
      showNotice('success', data.message || t('ingestPol.builtin.saveFailed'));
      await load(true, true);
    } catch (e: unknown) {
      showNotice('error', errText(e) || t('ingestPol.builtin.saveFailed'));
    } finally {
      setBuiltinSaving(null);
    }
  };

  const openCreate = () => {
    setEditingId(null);
    setPolName('');
    setPolDesc('');
    setRules([emptyRule(1)]);
    setShowEditor(true);
  };

  const openEdit = (p: IngestPolicy) => {
    setEditingId(p.id);
    setPolName(p.name);
    setPolDesc(p.description);
    setRules(p.rules.length > 0 ? p.rules.map(r => ({ ...r, criteria: r.criteria.map(c => ({ ...c })) })) : [emptyRule(1)]);
    setShowEditor(true);
  };

  const handleSave = async (activate: boolean) => {
    if (!polName.trim()) { showNotice('error', t('ingestPol.errors.nameRequired')); return; }
    setSaving(true);
    try {
      const res = await fetch('/api/v1/ingest/policies', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          id: editingId || undefined,
          name: polName.trim(),
          description: polDesc.trim(),
          enabled: activate,
          rules,
        }),
      });
      const data = await readBody(res);
      if (!res.ok || data.status === 'error') throw new Error(data.error || data.message || t('ingestPol.errors.save'));
      showNotice('success', data.message || '');
      setShowEditor(false);
      invalidateCache('/api/v1/ingest/policies');
      await load(true);
    } catch (e: unknown) {
      showNotice('error', errText(e));
    } finally {
      setSaving(false);
    }
  };

  const handleActivate = async (p: IngestPolicy, enable: boolean) => {
    try {
      const res = await fetch('/api/v1/ingest/policies/activate', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ id: p.id, enable }),
      });
      const data = await readBody(res);
      if (!res.ok || data.status === 'error') throw new Error(data.error || data.message);
      showNotice('success', data.message || '');
      await load(true);
    } catch (e: unknown) {
      showNotice('error', errText(e));
    }
  };

  const handleDelete = async (p: IngestPolicy) => {
    if (!(await ask({ title: t('ingestPol.confirm.deleteTitle'), body: t('ingestPol.confirm.delete', { name: p.name }), confirmLabel: t('ingestPol.policyActions.deleteTitle') }))) return;
    try {
      const res = await fetch(`/api/v1/ingest/policies?id=${encodeURIComponent(p.id)}`, { method: 'DELETE' });
      const data = await readBody(res);
      if (!res.ok || data.status === 'error') throw new Error(data.error || t('ingestPol.errors.delete'));
      showNotice('success', data.message || '');
      invalidateCache('/api/v1/ingest/policies');
      await load(true);
    } catch (e: unknown) {
      showNotice('error', errText(e));
    }
  };

  const handleImport = async (g: GuardiumPolicyInfo) => {
    if (!(await ask({ title: t('ingestPol.import.title'), body: t('ingestPol.confirm.import', { name: g.name, n: g.rules }), confirmLabel: t('ingestPol.import.apply'), tone: 'primary', startOnCancel: true }))) return;
    setImporting(g.name);
    try {
      const res = await fetch('/api/v1/ingest/policies/guardium/import', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ policy_name: g.name, activate: true }),
      });
      const data = await readBody(res);
      if (!res.ok || data.status === 'error') throw new Error(data.error || data.message || t('ingestPol.errors.import'));
      showNotice('success', data.message || '');
      setShowImport(false);
      invalidateCache('/api/v1/ingest/policies');
      await load(true);
    } catch (e: unknown) {
      showNotice('error', errText(e));
    } finally {
      setImporting(null);
    }
  };

  const critText = (c: IngestCriteria) => {
    const field = FIELDS.find(x => x.value === c.field);
    const f = field ? t(`ingestPol.fields.${field.key}`) : c.field;
    const opDef = OPERATORS.find(x => x.value === c.operator);
    const op = opDef ? t(`ingestPol.operators.${opDef.key}`) : c.operator;
    return `${f} ${op} ${c.group ? `[${c.group}]` : c.value}`;
  };

  const updateRule = (ri: number, patch: (r: IngestRule) => IngestRule) => setRules(prev => prev.map((x, i) => (i === ri ? patch(x) : x)));
  const updateCrit = (ri: number, ci: number, patch: Partial<IngestCriteria>) =>
    updateRule(ri, x => ({ ...x, criteria: x.criteria.map((y, j) => (j === ci ? { ...y, ...patch } : y)) }));

  const policyTitle = (p: IngestPolicy) => (
    <span className="inline-flex flex-wrap items-center gap-2">
      <span>{p.name}</span>
      <StatusBadge tone={p.enabled ? 'ok' : 'neutral'} label={p.enabled ? t('ingestPol.badge.active') : t('ingestPol.badge.inactive')} title={p.enabled ? t('ingestPol.policyActions.deactivateTitle') : undefined} />
      {p.source === 'guardium' && <StatusBadge tone="info" dot={false} label={t('ingestPol.badge.guardium', { name: p.guardium_policy_name ?? '' })} />}
      <span className="text-xs font-normal text-muted">{t('ingestPol.rules.count', { n: p.rule_count })}</span>
    </span>
  );

  const ruleColumns: Column<IngestRule>[] = [
    { key: 'order', header: '#', className: 'w-8 text-right font-mono tabular-nums text-muted', render: r => r.order },
    {
      key: 'action', header: t('ingestPol.cols.action'), className: 'whitespace-nowrap',
      render: r => (
        <span className="inline-flex items-center gap-1.5">
          <span data-testid="ingest-rule-action" data-action={r.action}><StatusBadge tone={actionDef(r.action).tone} label={t(actionDef(r.action).labelKey)} /></span>
          {r.mask && <span data-testid="ingest-rule-masked"><StatusBadge tone="neutral" label={t('ingestPol.rules.masked')} /></span>}
        </span>
      ),
    },
    { key: 'description', header: t('ingestPol.cols.description'), render: r => <span className="font-medium">{r.description || '—'}</span> },
    {
      key: 'criteria', header: t('ingestPol.cols.criteria'),
      render: r => r.criteria.length === 0 ? <span className="text-muted">{t('ingestPol.rules.catchAll')}</span> : (
        <span className="flex flex-wrap gap-1">
          {r.criteria.map((c, i) => <code key={i} className="rounded bg-surface-2 px-1.5 py-0.5 text-xs text-foreground">{critText(c)}</code>)}
        </span>
      ),
    },
    {
      key: 'extra', header: t('ingestPol.cols.extra'),
      render: r => (
        <span className="flex flex-wrap items-center gap-1 text-xs">
          {r.action === 'SESSION_GATE' && r.params?.trigger && <code className="text-muted">{t('ingestPol.rules.triggerShort', { pattern: r.params.trigger })}</code>}
          {r.action !== 'IGNORE' && r.params?.tag && <span data-testid="ingest-rule-tag-pill"><StatusBadge tone="info" dot={false} label={t('ingestPol.rules.tagShort', { tag: r.params.tag })} /></span>}
        </span>
      ),
    },
  ];

  const builtinColumns: Column<BuiltinRule>[] = [
    {
      key: 'name', header: t('ingestPol.cols.rule'),
      render: rule => (
        <span className="flex items-center gap-1.5 min-w-0 max-w-[420px]" data-testid={`ingest-builtin-${rule.id}`}>
          <span className="font-medium break-words" title={rule.id}>{pickLoc(rule.name, rule.name_en)}</span>
          <InfoHint
            label={pickLoc(rule.name, rule.name_en)}
            text={<div className="space-y-1.5"><p>{pickLoc(rule.description, rule.description_en)}</p><p>{pickLoc(rule.warning, rule.warning_en)}</p><p className="font-mono text-xs">{rule.id}</p></div>}
          />
        </span>
      ),
    },
    {
      key: 'state', header: t('ingestPol.cols.state'), className: 'whitespace-nowrap',
      // The shipped default lives in the badge tooltip so the table fits at 1280 without losing it.
      render: rule => (
        <span data-testid={`ingest-builtin-default-${rule.id}`}>
          <StatusBadge
            tone={rule.enabled ? 'ok' : 'neutral'}
            label={rule.enabled ? t('ingestPol.builtin.on') : t('ingestPol.builtin.off')}
            title={t(rule.default_enabled ? 'ingestPol.builtin.defaultOn' : 'ingestPol.builtin.defaultOff')}
          />
        </span>
      ),
    },
    { key: 'ignored', header: t('ingestPol.cols.ignored'), headerClassName: 'text-right', className: 'text-right font-mono tabular-nums', render: rule => numberFmt.format(rule.ignored_total || 0) },
    { key: 'last', header: t('ingestPol.cols.lastIgnored'), className: 'whitespace-nowrap font-mono text-muted', render: rule => (rule.last_ignored_at ? formatZonedDateTime(rule.last_ignored_at) : '—') },
    {
      key: 'changed', header: t('ingestPol.cols.changed'), className: 'whitespace-nowrap',
      render: rule => rule.changed_at ? (
        <span className="flex flex-col leading-tight"><span>{rule.changed_by || '—'}</span><span className="font-mono text-xs text-muted">{formatZonedDateTime(rule.changed_at)}</span></span>
      ) : '—',
    },
  ];

  const noticeTone: NoticeTone = notice?.type === 'success' ? 'ok' : notice?.type === 'error' ? 'danger' : 'info';
  const activeCount = policies.filter((p) => p.enabled).length;

  const toolbarActions = (
    <>
      {!canConfigure && <AdminOnlyNote />}
      {sub === 'policies' && canConfigure && capabilities?.has_guardium_live && (
        <Button variant="secondary" size="sm" leftIcon={<Download className="w-3.5 h-3.5" />} onClick={() => setShowImport(true)}>
          {t('ingestPol.actions.importFromGuardium')}
        </Button>
      )}
      {sub === 'policies' && canConfigure && (
        <Button variant="primary" size="sm" leftIcon={<Plus className="w-3.5 h-3.5" />} onClick={openCreate}>
          {t('ingestPol.actions.newPolicy')}
        </Button>
      )}
      <Button size="sm" onClick={() => load(true)} disabled={loading} leftIcon={<RefreshCw className={`w-3.5 h-3.5 ${loading ? 'animate-spin' : ''}`} aria-hidden="true" />}>
        {t('common.refresh')}
      </Button>
    </>
  );

  return (
    <div className="flex-1 min-h-0 flex flex-col px-6 pt-3 pb-4 gap-3" data-testid="ingest-policies">
      <SegmentedFilter
        testId="store-subtabs"
        className="self-start"
        label={t('pipeFlow.subView')}
        value={sub}
        onChange={setSub}
        options={[
          { id: 'policies', testId: 'subtab-policies', label: <>{t('pipeFlow.storeTabs.policies')}{activeCount > 0 && <StatusBadge tone="ok" label={t('ingestPol.badge.active')} />}</> },
          { id: 'builtin', testId: 'subtab-builtin', label: <>{t('pipeFlow.storeTabs.builtin')}{builtinRules.length > 0 && <span className="text-xs tabular-nums text-muted">{`${builtinRules.filter((r) => r.enabled).length}/${builtinRules.length}`}</span>}</> },
          { id: 'raw', testId: 'subtab-raw', label: t('pipeFlow.storeTabs.raw') },
        ]}
      />

      {sub !== 'raw' && (
        <Toolbar
          testId="ingest-toolbar"
          meta={sub === 'policies' ? (
            <MetaList
              testId="ingest-default-action"
              items={[
                { label: t('pipeWiz.ingest.defaultLabel'), hint: t('pipeWiz.ingest.defaultText'), value: <StatusBadge tone="ok" label={t('ingestPol.rules.log')} /> },
                {
                  label: t('ingestPol.worker.activeLabel'),
                  hint: t('ingestPol.worker.none'),
                  hidden: !mounted || !workerStats,
                  value: workerStats?.active ? <span className="font-medium text-foreground">{workerStats.name}</span> : <StatusBadge tone="neutral" label={t('ingestPol.worker.noneShort')} />,
                },
              ]}
            />
          ) : (
            <span className="inline-flex items-center gap-1 text-sm text-foreground">
              {t('ingestPol.builtin.title')}
              <InfoHint text={t('ingestPol.builtin.subtitle')} label={t('ingestPol.builtin.title')} />
            </span>
          )}
          actions={toolbarActions}
        />
      )}

      {notice && (
        <Notice variant="strip" tone={noticeTone} role={notice.type === 'error' ? 'alert' : 'status'} testId="ingest-notice">
          <div className="flex items-start gap-2">
            <Notice tone={noticeTone} className="flex-1">{notice.message}</Notice>
            <Button variant="ghost" size="icon-xs" onClick={() => setNotice(null)} aria-label={t('common.close')} title={t('common.close')}><X className="w-3.5 h-3.5" /></Button>
          </div>
        </Notice>
      )}

      {sub === 'raw' && (
        <div className="flex-1 min-h-0 flex flex-col [&>div]:!h-auto [&>div]:!min-h-0">
          <SystemRulesView scope="raw" />
        </div>
      )}

      {sub === 'builtin' && mounted && (
        <div className="flex-1 min-h-0 overflow-y-auto custom-scrollbar space-y-3" data-testid="ingest-builtin-rules">
          {builtinError && <Notice tone="warn" role="status">{builtinError}</Notice>}
          {builtinRules.length > 0 && (
            <Card>
              <DataTable
                columns={builtinColumns}
                rows={builtinRules}
                rowKey={(r) => r.id}
                rowTestId="ingest-builtin-row"
                ariaLabel={t('ingestPol.builtin.title')}
                rowActions={canConfigure ? (rule) => (
                  <RowActions toggle={{
                    checked: rule.enabled,
                    onChange: () => void toggleBuiltin(rule),
                    label: pickLoc(rule.name, rule.name_en),
                    disabled: builtinSaving === rule.id,
                    testId: `ingest-builtin-toggle-${rule.id}`,
                  }} />
                ) : undefined}
              />
            </Card>
          )}
        </div>
      )}

      {sub === 'policies' && (
        <div className="flex-1 min-h-0 overflow-y-auto custom-scrollbar space-y-3">
          {mounted && workerStatsError && <Notice tone="warn" role="status">{workerStatsError}</Notice>}
          {mounted && workerStats?.active && (
            <KpiRow className="grid-cols-2 lg:grid-cols-5" testId="ingest-worker-stats">
              <Kpi compact label={t('ingestPol.worker.evaluated')} value={numberFmt.format(workerStats.evaluated || 0)} />
              <Kpi compact label={t('ingestPol.worker.ignored')} value={numberFmt.format(workerStats.ignored || 0)} />
              <Kpi compact label={t('ingestPol.worker.direct')} value={numberFmt.format(workerStats.direct || 0)} />
              <Kpi compact label={t('ingestPol.worker.rules')} value={numberFmt.format(workerStats.rules || 0)} sub={workerStats.source} />
              <Kpi compact label={t('ingestPol.worker.lastMatch')} value={<span className="text-sm">{workerStats.last_matched || '—'}</span>} />
            </KpiRow>
          )}

          {loading && policies.length === 0 ? (
            // First load: a skeleton shaped like the policy cards; the 30 s refreshes keep the list on screen.
            <SkeletonPanel cards={0} rows={4} cols={3} testId="ingest-policies-skeleton" />
          ) : policies.length === 0 && loadError ? (
            <div role="alert" data-testid="ingest-policies-load-error">
              <EmptyState
                title={t('ingestPol.errors.loadTitle')}
                description={loadError}
                action={<Button variant="secondary" size="sm" leftIcon={<RefreshCw className="w-3.5 h-3.5" />} onClick={() => load(true)}>{t('common.retry')}</Button>}
              />
            </div>
          ) : policies.length === 0 ? (
            <EmptyState
              icon={ScrollText}
              title={t('ingestPol.empty.title')}
              description={t('ingestPol.empty.body1')}
              action={canConfigure ? (
                <Button variant="secondary" size="sm" leftIcon={<Plus className="w-3.5 h-3.5" />} onClick={openCreate} data-testid="ingest-empty-add">{t('ingestPol.actions.newPolicy')}</Button>
              ) : undefined}
            />
          ) : (
            policies.map(p => (
              <Card key={p.id} testId={`ingest-policy-${p.id}`}>
                <CardHeader
                  title={policyTitle(p)}
                  description={p.description || undefined}
                  actions={canConfigure ? (
                    <RowActions
                      testId={`ingest-policy-actions-${p.id}`}
                      menuLabel={t('ingestPol.policyActions.menu', { name: p.name })}
                      toggle={{ checked: p.enabled, onChange: (on) => void handleActivate(p, on), label: t('ingestPol.policyActions.toggle', { name: p.name }), testId: `ingest-policy-toggle-${p.id}` }}
                      items={[
                        { id: 'edit', label: t('ingestPol.policyActions.editTitle'), onSelect: () => openEdit(p) },
                        { id: 'delete', label: t('ingestPol.policyActions.deleteTitle'), danger: true, icon: Trash2, onSelect: () => void handleDelete(p) },
                      ]}
                    />
                  ) : undefined}
                />
                <DataTable dense columns={ruleColumns} rows={p.rules} rowKey={(r) => r.order} ariaLabel={p.name} />
              </Card>
            ))
          )}
        </div>
      )}

      {showEditor && canConfigure && (
        <DialogFrame
          wide
          testId="ingest-policy-editor"
          title={editingId ? t('ingestPol.editor.editTitle') : t('ingestPol.editor.newTitle')}
          icon={<ScrollText className="w-4 h-4 text-muted" aria-hidden />}
          onClose={() => setShowEditor(false)}
          busy={saving}
          footer={
            <>
              <Button variant="ghost" size="sm" onClick={() => setShowEditor(false)} disabled={saving}>{t('ingestPol.editor.cancel')}</Button>
              <Button variant="secondary" size="sm" onClick={() => handleSave(false)} disabled={saving || !polName.trim()} loading={saving}>{t('ingestPol.editor.savePassive')}</Button>
              <Button variant="primary" size="sm" onClick={() => handleSave(true)} disabled={saving || !polName.trim()} loading={saving}>{t('ingestPol.editor.saveActivate')}</Button>
            </>
          }
        >
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
            <label className="block">
              <span className="block text-xs font-medium text-foreground mb-1">{t('ingestPol.editor.nameLabel')}</span>
              <input value={polName} onChange={e => setPolName(e.target.value)} placeholder={t('ingestPol.editor.namePlaceholder')}
                className="w-full bg-surface-2 border border-border rounded-lg px-3 py-2 text-xs text-foreground focus:outline-none focus:border-primary" />
            </label>
            <label className="block">
              <span className="block text-xs font-medium text-foreground mb-1">{t('ingestPol.editor.descLabel')}</span>
              <input value={polDesc} onChange={e => setPolDesc(e.target.value)} placeholder={t('ingestPol.editor.descPlaceholder')}
                className="w-full bg-surface-2 border border-border rounded-lg px-3 py-2 text-xs text-foreground focus:outline-none focus:border-primary" />
            </label>
          </div>

          <div className="space-y-2">
            <p className="text-xs font-medium text-muted flex items-center gap-1">
              {t('ingestPol.editor.rulesHeading')}
              <InfoHint text={t('ingestPol.editor.evaluationHint')} label={t('ingestPol.editor.rulesHeading')} />
            </p>
            {rules.map((r, ri) => (
              <div key={ri} className="p-3 rounded-md bg-surface-2/50 border border-border/60 space-y-2">
                <div className="flex items-center gap-2 flex-wrap">
                  <span className="w-6 h-6 rounded-full bg-surface border border-border flex items-center justify-center font-mono text-muted text-xs shrink-0">{ri + 1}</span>
                  <select
                    value={r.action}
                    onChange={e => updateRule(ri, x => ({ ...x, action: e.target.value }))}
                    aria-label={t('ingestPol.cols.action')}
                    className="bg-surface border border-border rounded-md px-2 py-1 text-xs font-medium text-foreground cursor-pointer focus:outline-none focus:border-primary"
                    data-testid="ingest-rule-action-select"
                  >
                    <option value="LOG">{t('ingestPol.rules.log')}</option>
                    <option value="IGNORE">{t('ingestPol.rules.ignore')}</option>
                    <option value="DIRECT">{t('ingestPol.rules.direct')}</option>
                    <option value="SESSION_GATE">{t('ingestPol.rules.sessionGate')}</option>
                  </select>
                  <input
                    value={r.description}
                    onChange={e => updateRule(ri, x => ({ ...x, description: e.target.value }))}
                    placeholder={t('ingestPol.editor.ruleDescPlaceholder')}
                    aria-label={t('ingestPol.editor.ruleDescPlaceholder')}
                    className={`flex-1 min-w-[160px] ${FIELD_INPUT}`}
                  />
                  <Button variant="ghost" size="icon-xs" onClick={() => setRules(prev => moveRule(prev, ri, -1))} disabled={ri === 0}
                    title={t('ingestPol.editor.moveUpTitle')} aria-label={t('ingestPol.editor.moveUpTitle')} data-testid="ingest-rule-up">
                    <ArrowUp className="w-3.5 h-3.5" />
                  </Button>
                  <Button variant="ghost" size="icon-xs" onClick={() => setRules(prev => moveRule(prev, ri, 1))} disabled={ri === rules.length - 1}
                    title={t('ingestPol.editor.moveDownTitle')} aria-label={t('ingestPol.editor.moveDownTitle')} data-testid="ingest-rule-down">
                    <ArrowDown className="w-3.5 h-3.5" />
                  </Button>
                  <Button variant="ghost" size="icon-xs" onClick={() => setRules(prev => prev.filter((_, i) => i !== ri))} disabled={rules.length === 1}
                    title={t('ingestPol.editor.deleteRuleTitle')} aria-label={t('ingestPol.editor.deleteRuleTitle')} className="!text-danger">
                    <Trash2 className="w-3.5 h-3.5" />
                  </Button>
                </div>
                {r.criteria.map((c, ci) => {
                  const grouped = c.operator === 'in_group' || c.operator === 'not_in_group';
                  return (
                    <div key={ci} className="flex items-center gap-1.5 flex-wrap pl-8">
                      <select value={c.field} onChange={e => updateCrit(ri, ci, { field: e.target.value })} aria-label={t('ingestPol.cols.field')} className={`${FIELD_INPUT} cursor-pointer`}>
                        {FIELDS.map(f => <option key={f.value} value={f.value}>{t(`ingestPol.fields.${f.key}`)}</option>)}
                      </select>
                      <select value={c.operator} onChange={e => updateCrit(ri, ci, { operator: e.target.value })} aria-label={t('ingestPol.cols.operator')} className={`${FIELD_INPUT} cursor-pointer`}>
                        {OPERATORS.map(o => <option key={o.value} value={o.value}>{t(`ingestPol.operators.${o.key}`)}</option>)}
                      </select>
                      {grouped ? (
                        <input value={c.group || ''} onChange={e => updateCrit(ri, ci, { group: e.target.value, value: '' })}
                          placeholder={t('ingestPol.editor.groupPlaceholder')} aria-label={t('ingestPol.editor.groupPlaceholder')}
                          className={`flex-1 min-w-[180px] font-mono ${FIELD_INPUT}`} />
                      ) : (
                        <input value={c.value || ''} onChange={e => updateCrit(ri, ci, { value: e.target.value })}
                          placeholder={t('ingestPol.editor.valuePlaceholder')} aria-label={t('ingestPol.editor.valuePlaceholder')}
                          className={`flex-1 min-w-[140px] font-mono ${FIELD_INPUT}`} />
                      )}
                      {grouped && <InfoHint text={t('ingestPol.editor.groupHint')} label={t('ingestPol.editor.groupPlaceholder')} />}
                      <Button variant="ghost" size="icon-xs" onClick={() => updateRule(ri, x => ({ ...x, criteria: x.criteria.filter((_, j) => j !== ci) }))}
                        title={t('ingestPol.editor.removeCriteriaTitle')} aria-label={t('ingestPol.editor.removeCriteriaTitle')}>
                        <X className="w-3 h-3" />
                      </Button>
                    </div>
                  );
                })}
                <div className="pl-8 flex items-center gap-1">
                  <Button variant="ghost" size="xs" leftIcon={<Plus className="w-3 h-3" />}
                    onClick={() => updateRule(ri, x => ({ ...x, criteria: [...x.criteria, { field: 'db_user', operator: 'eq', value: '' }] }))}>
                    {t('ingestPol.editor.addCriteria')}
                  </Button>
                  <InfoHint text={t('ingestPol.editor.criteriaHint')} label={t('ingestPol.editor.addCriteria')} />
                </div>
                {r.action === 'SESSION_GATE' && (
                  <div className="pl-8 space-y-1.5" data-testid="ingest-session-gate">
                    <div className="flex items-center gap-1.5 text-xs font-medium text-foreground">
                      {t('ingestPol.rules.sessionGate')}
                      <InfoHint text={<><p>{t('ingestPol.editor.sessionGateNote')}</p><p className="mt-1">{t('ingestPol.editor.triggerHint')}</p></>} label={t('ingestPol.rules.sessionGate')} testId="ingest-session-gate-hint" />
                    </div>
                    <input
                      value={r.params?.trigger || ''}
                      onChange={e => updateRule(ri, x => ({ ...x, params: { ...x.params, trigger: e.target.value } }))}
                      placeholder={t('ingestPol.editor.triggerPlaceholder')}
                      aria-label={t('ingestPol.editor.triggerPlaceholder')}
                      className={`w-full font-mono ${FIELD_INPUT}`}
                      data-testid="ingest-session-trigger"
                    />
                  </div>
                )}
                {r.action !== 'IGNORE' && (
                  <div className="pl-8 flex items-center gap-4 flex-wrap text-xs text-foreground">
                    <span className="flex items-center gap-2">
                      <span className="whitespace-nowrap">{t('ingestPol.editor.tagLabel')}</span>
                      <input
                        value={r.params?.tag || ''}
                        onChange={e => updateRule(ri, x => ({ ...x, params: { ...x.params, tag: e.target.value } }))}
                        placeholder={t('ingestPol.editor.tagPlaceholder')}
                        aria-label={t('ingestPol.editor.tagLabel')}
                        maxLength={64}
                        className={`w-56 font-mono ${FIELD_INPUT}`}
                        data-testid="ingest-rule-tag"
                      />
                      <InfoHint text={t('ingestPol.editor.tagHint')} label={t('ingestPol.editor.tagLabel')} />
                    </span>
                    <span className="flex items-center gap-1.5">
                      <label className="flex items-center gap-1.5 cursor-pointer">
                        <input type="checkbox" checked={!!r.mask} onChange={e => updateRule(ri, x => ({ ...x, mask: e.target.checked }))} className="cursor-pointer" data-testid="ingest-rule-mask" />
                        <span>{t('ingestPol.editor.maskLabel')}</span>
                      </label>
                      <InfoHint text={t('ingestPol.editor.maskHint')} label={t('ingestPol.editor.maskLabel')} />
                    </span>
                  </div>
                )}
              </div>
            ))}
            <div className="flex items-center gap-2 flex-wrap">
              <Button variant="secondary" size="sm" leftIcon={<Plus className="w-3.5 h-3.5" />} onClick={() => setRules(prev => [...prev, emptyRule(prev.length + 1)])}>
                {t('ingestPol.editor.addRule')}
              </Button>
              <Button
                variant="secondary"
                size="sm"
                leftIcon={<Zap className="w-3.5 h-3.5" />}
                onClick={() => setRules(prev => prev.some(isDirectGuardium) ? prev : [directGuardiumRule(t('ingestPol.preset.directGuardiumDesc')), ...prev])}
                disabled={rules.some(isDirectGuardium)}
                data-testid="ingest-add-direct-guardium"
                aria-label={t('ingestPol.preset.directGuardiumDesc')}
              >
                {t('ingestPol.preset.directGuardium')}
              </Button>
              <InfoHint text={t('ingestPol.preset.directGuardiumHint')} label={t('ingestPol.preset.directGuardium')} />
            </div>
            {rules.some(r => r.action === 'DIRECT') && (
              <div className="text-xs text-muted flex items-center gap-1" data-testid="ingest-direct-note">
                {t('ingestPol.rules.direct')}
                <InfoHint text={t('ingestPol.editor.directNote')} label={t('ingestPol.rules.direct')} />
              </div>
            )}
          </div>
        </DialogFrame>
      )}

      {showImport && canConfigure && (
        <DialogFrame
          testId="ingest-import-dialog"
          title={t('ingestPol.import.title')}
          icon={<Download className="w-4 h-4 text-muted" aria-hidden />}
          hint={<InfoHint text={t('ingestPol.import.subtitle')} label={t('ingestPol.import.title')} />}
          onClose={() => setShowImport(false)}
          busy={!!importing}
        >
          {gpPolicies.length === 0 && gpLoadError ? (
            <Notice tone="danger" role="alert">{gpLoadError}</Notice>
          ) : gpPolicies.length === 0 ? (
            <EmptyState size="sm" title={t('ingestPol.import.emptyTitle')} description={t('ingestPol.import.empty')} />
          ) : (
            <DataTable
              dense
              columns={[
                { key: 'name', header: t('ingestPol.cols.policy'), render: (g: GuardiumPolicyInfo) => <span className="font-medium">{g.name}</span> },
                { key: 'rules', header: t('ingestPol.cols.rules'), className: 'text-muted', render: (g: GuardiumPolicyInfo) => t('ingestPol.rules.count', { n: g.rules }) },
              ]}
              rows={gpPolicies}
              rowKey={(g) => g.name}
              rowActions={(g) => (
                <Button variant="secondary" size="sm" onClick={() => handleImport(g)} disabled={!!importing} loading={importing === g.name} leftIcon={<Download className="w-3.5 h-3.5" />}>
                  {t('ingestPol.import.apply')}
                </Button>
              )}
            />
          )}
        </DialogFrame>
      )}
      {confirmEl}
    </div>
  );
}
