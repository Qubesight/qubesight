// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useEffect, useState, useRef } from 'react';
import { useModalFocus } from '@/components/ui/useModalFocus';
import { Pencil, Plus, RotateCcw, Trash2, Wand2, X } from 'lucide-react';
import { formatZonedDateTime } from '@/lib/timezone';
import { fmtNum } from '@/lib/format';
import { type BuiltinInfo } from './BuiltinParsersView';
import ParseRuleWizard from './ParseRuleWizard';
import { useI18n } from '@/i18n';
import { useConfigAccess } from '@/components/shell/useConfigAccess';
import AdminOnlyNote from '@/components/ui/AdminOnlyNote';
import Button from '@/components/ui/Button';
import DataTable, { type Column } from '@/components/ui/DataTable';
import InfoHint from '@/components/ui/InfoHint';
import Notice from '@/components/ui/Notice';
import RowActions from '@/components/ui/RowActions';
import StatusBadge, { statusTone, type BadgeTone } from '@/components/ui/StatusBadge';
import Toolbar from '@/components/ui/Toolbar';
import { SkeletonTable } from '@/components/ui/Skeleton';
import { useToast } from '@/components/ui/Toast';
import { useConfirm } from '@/components/ui/ConfirmModal';
import { valueLabel } from '@/lib/values';
import { apiErrorText } from '@/lib/apiError';
import { countQueueMatches, reprocessQueue, reprocessSummary } from './reprocessQueue';
import { policyScope, isKnownPolicyType, isInertPolicyType, SCOPE_TYPES, type PolicyScope } from './systemPolicyTypes';

interface SystemPolicy {
  id: string;
  name: string;
  regex_pattern: string;
  policy_type: string;
  severity: string;
  field_mappings?: string;
  created_at?: string;
  updated_at?: string;
}

// Tone of a rule type: what the rule does to a line. Legacy types do nothing, hence neutral.
const TYPE_TONE: Record<string, BadgeTone> = { PARSER_RULE: 'info', IGNORE: 'danger', DB_ALERT: 'warn' };

const field = 'h-9 rounded-md border border-border-strong bg-background px-2.5 text-sm text-foreground focus:border-primary focus:outline-none';

/**
 * System rule list (system_policies), used in three places with a scope:
 *   - parse: Parsing -> Your rules (PARSER_RULE; the wizard lives here)
 *   - raw:   Storage rules -> Raw-text rules (IGNORE; legacy SYSTEM_ALERT/SYSTEM_INFO/SYSTEM_EVENT rows are listed as "no effect" so they can be deleted)
 *   - alert: Threats and marking -> Critical marking (DB_ALERT; legacy DB_RULE rows are inert)
 */
export default function SystemRulesView({ scope }: { scope: PolicyScope }) {
  const { t } = useI18n();
  // Only an administrator changes system rules (the server answers 403 to analysts and DBAs).
  const { canConfigure } = useConfigAccess();
  const toast = useToast();
  const [ask, confirmEl] = useConfirm();
  const [policies, setPolicies] = useState<SystemPolicy[]>([]);
  const [isLoading, setIsLoading] = useState(true);
  const [builtin, setBuiltin] = useState<BuiltinInfo | null>(null);
  const [wizardOpen, setWizardOpen] = useState(false);
  // Lines each parse rule read in the last 24 hours (rule name = product); only read in the parse scope.
  const loadBuiltin = () => {
    if (scope !== 'parse') return;
    fetch('/api/v1/system/parsers/builtin')
      .then(async (res) => (res.ok ? setBuiltin(await res.json()) : null))
      .catch(() => null);
  };
  const ruleHits = (name: string) => builtin?.user_rules.find((r) => r.name === name)?.rows_24h;

  const [editingPolicy, setEditingPolicy] = useState<SystemPolicy | null>(null);
  const [editForm, setEditForm] = useState<Partial<SystemPolicy>>({});
  const [isSaving, setIsSaving] = useState(false);
  const [deletingIds, setDeletingIds] = useState<Set<string>>(new Set());
  const [query, setQuery] = useState('');
  // A load error must not look like an empty list: the error replaces the empty state.
  const [loadError, setLoadError] = useState<string | null>(null);

  const fetchPolicies = () => {
    setIsLoading(true);
    fetch('/api/v1/system/policies')
      .then(async (res) => {
        if (!res.ok) throw new Error(apiErrorText(await res.text().catch(() => '')) || `HTTP ${res.status}`);
        const data = await res.json();
        if (!Array.isArray(data)) throw new Error(t('sysPol.loadInvalid'));
        setPolicies(data);
        setLoadError(null);
      })
      .catch((err: unknown) => setLoadError(err instanceof Error ? err.message : String(err)))
      .finally(() => setIsLoading(false));
  };

  useEffect(() => {
    fetchPolicies();
    loadBuiltin();
    // Mount-only load; both loaders are re-run explicitly after every change.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  const closeEditor = () => {
    if (!isSaving) setEditingPolicy(null);
  };

const dialogRef = useRef<HTMLDivElement>(null);
useModalFocus(dialogRef, !!editingPolicy && canConfigure, closeEditor);
  // Reprocess the queued lines that match this parse rule (the wizard's option, available later). The server only sends them once
  // Vector has loaded the rule; otherwise the lines stay in the queue and an error is shown.
  const [reprocessing, setReprocessing] = useState<string | null>(null);
  const handleReprocess = async (p: SystemPolicy) => {
    setReprocessing(p.id);
    try {
      const n = await countQueueMatches(p.regex_pattern, p.policy_type);
      if (n === 0) {
        toast(t('sysPol.reprocessNone'), 'info');
        return;
      }
      if (!(await ask({ title: t('sysPol.reprocessTitle'), body: t('sysPol.reprocessBody', { name: p.name, n: n === null ? '?' : fmtNum(n) }), confirmLabel: t('sysPol.reprocessShort'), tone: 'primary', startOnCancel: true }))) return;
      const r = await reprocessQueue(p.regex_pattern, p.policy_type);
      toast(reprocessSummary(t, r), r.pending > 0 ? 'info' : 'success');
      loadBuiltin();
    } catch (e) {
      toast(`${t('sysPol.reprocessFailed')}: ${e instanceof Error ? e.message : String(e)}`, 'error');
    } finally {
      setReprocessing(null);
    }
  };

  const handleDelete = async (p: SystemPolicy) => {
    const id = p.id;
    if (!(await ask({ title: t('sysPol.confirmDeleteTitle'), body: t('sysPol.confirmDelete', { name: p.name }), confirmLabel: t('sysPol.deletePolicy') }))) return;
    setDeletingIds((prev) => new Set(prev).add(id));
    try {
      const res = await fetch(`/api/v1/system/policies?id=${encodeURIComponent(id)}`, { method: 'DELETE' });
      if (res.ok) {
        toast(t('sysPol.deleted', { name: p.name }), 'success');
        fetchPolicies();
      } else {
        const detail = apiErrorText(await res.text().catch(() => ''));
        toast(detail ? `${t('sysPol.deleteFailed')}: ${detail}` : t('sysPol.deleteFailed'), 'error');
      }
    } catch {
      toast(t('sysPol.deleteError'), 'error');
    } finally {
      setDeletingIds((prev) => {
        const next = new Set(prev);
        next.delete(id);
        return next;
      });
    }
  };

  // Display name of a type; a type missing from the dictionary (unknown) is shown raw.
  const typeLabel = (type: string) => {
    if (!isKnownPolicyType(type)) return type || '—';
    const key = `sysPol.types.${type.trim().toUpperCase()}`;
    const s = t(key);
    return s === key ? type : s;
  };

  const handleEditClick = (p: SystemPolicy) => {
    setEditingPolicy(p);
    setEditForm({
      id: p.id,
      name: p.name,
      regex_pattern: p.regex_pattern,
      policy_type: p.policy_type,
      severity: p.severity,
      field_mappings: p.field_mappings || '{}',
    });
  };

  const handleSave = async () => {
    setIsSaving(true);
    const isNew = editForm.id === 'new';
    try {
      const res = await fetch('/api/v1/system/policies', {
        method: isNew ? 'POST' : 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(editForm),
      });
      if (res.ok) {
        setEditingPolicy(null);
        fetchPolicies();
      } else {
        const base = isNew ? t('sysPol.createFailed') : t('sysPol.updateFailed');
        const detail = apiErrorText(await res.text().catch(() => ''));
        toast(detail ? `${base}: ${detail}` : base, 'error');
      }
    } catch {
      toast(isNew ? t('sysPol.createError') : t('sysPol.updateError'), 'error');
    } finally {
      setIsSaving(false);
    }
  };

  // Every type falls into exactly one scope (systemPolicyTypes.ts); an unknown type is listed somewhere too, so it can be deleted.
  const q = query.trim().toLowerCase();
  const inScope = policies.filter((p) => policyScope(p.policy_type) === scope);
  const displayPolicies = inScope.filter((p) => !q || [p.name, p.regex_pattern, p.policy_type, typeLabel(p.policy_type)].some((v) => (v || '').toLowerCase().includes(q)));
  const typeOptions: string[] = [...SCOPE_TYPES[scope]];
  if (editForm.policy_type && !typeOptions.includes(editForm.policy_type)) typeOptions.push(editForm.policy_type);
  const severityOptions = ['INFO', 'WARNING', 'CRITICAL'];
  if (editForm.severity && !severityOptions.includes(editForm.severity)) severityOptions.push(editForm.severity);
  const newType = SCOPE_TYPES[scope][0];
  const openNew = () => {
    const newPol: SystemPolicy = { id: 'new', name: '', regex_pattern: '', policy_type: newType, severity: scope === 'alert' ? 'CRITICAL' : 'INFO', field_mappings: '{}' };
    setEditingPolicy(newPol);
    setEditForm(newPol);
  };

  const cols: Column<SystemPolicy>[] = [
    {
      key: 'name',
      header: t('policies.name'),
      className: 'font-medium',
      render: (p) => (
        <span className="inline-flex items-center gap-2">
          <span>{p.name}</span>
          {reprocessing === p.id && <StatusBadge tone="running" label={t('sysPol.reprocessing')} />}
        </span>
      ),
    },
    {
      key: 'type',
      header: t('policies.type'),
      className: 'whitespace-nowrap',
      render: (p) => (
        <span className="inline-flex items-center gap-1.5" data-policy-type={p.policy_type}>
          <StatusBadge tone={isInertPolicyType(p.policy_type) ? 'neutral' : (TYPE_TONE[p.policy_type] ?? 'neutral')} label={typeLabel(p.policy_type)} />
          {/* Legacy types (system alert/info, "legitimate", DB_RULE) do nothing; they are listed so they can be deleted. */}
          {isInertPolicyType(p.policy_type) && (
            <span className="inline-flex items-center gap-1" data-testid="policy-inert">
              <StatusBadge tone="neutral" dot={false} label={t('sysPol.inert')} />
              <InfoHint text={t('sysPol.inertHint')} label={t('sysPol.inert')} />
            </span>
          )}
        </span>
      ),
    },
    {
      key: 'severity',
      header: t('policies.severity'),
      render: (p) => <StatusBadge tone={statusTone(p.severity)} label={valueLabel('severity', p.severity)} />,
    },
    {
      key: 'regex',
      header: t('policies.regex'),
      render: (p) => <code className="block max-w-[420px] truncate font-mono text-xs text-foreground" title={p.regex_pattern}>{p.regex_pattern}</code>,
    },
    ...(scope === 'parse'
      ? [
          {
            key: 'hits',
            header: t('pipeWiz.builtin.col24h'),
            className: 'text-right tabular-nums',
            headerClassName: 'text-right',
            render: (p: SystemPolicy) =>
              p.policy_type === 'PARSER_RULE' && builtin ? <span data-testid="parser-rule-hits" title={t('pipeWiz.builtin.hits', { n: ruleHits(p.name) ?? 0 })}>{fmtNum(ruleHits(p.name) ?? 0)}</span> : '—',
          },
        ]
      : []),
    { key: 'created', header: t('policies.created'), className: 'whitespace-nowrap text-xs text-muted', render: (p) => formatZonedDateTime(p.created_at || Date.now()) },
  ];

  return (
    <div className="flex-1 min-h-0 flex flex-col gap-3" data-testid={`system-rules-${scope}`}>
      <Toolbar
        search={{ value: query, onChange: setQuery, placeholder: t('sysPol.searchPlaceholder'), label: t('sysPol.searchPlaceholder') }}
        meta={
          <span className="inline-flex items-center gap-1">
            {t('sysPol.count', { n: inScope.length })}
            <InfoHint text={t(`sysPol.scopeHint.${scope}`)} label={t(`sysPol.scopeTitle.${scope}`)} guide={scope === 'alert' ? 'using/assurance/alerts/' : 'using/platform/pipeline/'} testId={`system-rules-${scope}-hint`} />
          </span>
        }
        actions={
          canConfigure ? (
            <>
              <Button variant={scope === 'parse' ? 'secondary' : 'primary'} size="sm" icon={<Plus className="h-3.5 w-3.5" />} onClick={openNew} data-testid={`system-rules-new-${scope}`}>
                {t(`sysPol.newIn.${scope}`)}
              </Button>
              {scope === 'parse' && (
                <Button variant="primary" size="sm" icon={<Wand2 className="h-3.5 w-3.5" />} onClick={() => setWizardOpen(true)} data-testid="open-parse-wizard">
                  {t('pipeWiz.wizard.open')}
                </Button>
              )}
            </>
          ) : (
            <AdminOnlyNote />
          )
        }
      />
      <div className="flex-1 min-h-0 overflow-auto">
        {isLoading && policies.length === 0 ? (
          <SkeletonTable rows={6} cols={6} />
        ) : displayPolicies.length === 0 && loadError ? (
          <Notice variant="strip" tone="danger" role="alert" testId="system-rules-load-error">
            <Notice tone="danger">{t('sysPol.loadFailed')}</Notice>
            <p className="break-words text-xs text-muted">{loadError}</p>
            <Button variant="secondary" size="xs" onClick={fetchPolicies}>{t('common.retry')}</Button>
          </Notice>
        ) : (
          <div className="rounded-lg border border-border bg-surface">
            <DataTable
              dense
              columns={cols}
              rows={displayPolicies}
              rowKey={(p) => p.id}
              rowTestId="system-rule-row"
              emptyTitle={q ? t('sysPol.noMatch') : t(`sysPol.emptyIn.${scope}`)}
              rowActions={
                canConfigure
                  ? (p) => (
                      <RowActions
                        menuLabel={t('sysPol.actionsFor', { name: p.name })}
                        items={[
                          {
                            id: 'reprocess',
                            label: t('sysPol.reprocessShort'),
                            title: t('sysPol.reprocess'),
                            icon: RotateCcw,
                            onSelect: () => void handleReprocess(p),
                            disabled: reprocessing === p.id,
                            hidden: p.policy_type !== 'PARSER_RULE',
                            testId: 'parser-rule-reprocess',
                          },
                          { id: 'edit', label: t('sysPol.editPolicy'), icon: Pencil, onSelect: () => handleEditClick(p) },
                          { id: 'delete', label: t('sysPol.deletePolicy'), icon: Trash2, danger: true, disabled: deletingIds.has(p.id), onSelect: () => void handleDelete(p) },
                        ]}
                      />
                    )
                  : undefined
              }
            />
          </div>
        )}
      </div>

      {editingPolicy && canConfigure && (
        <div
          className="fixed inset-0 z-50 flex items-center justify-center p-4 qs-scrim"
          onClick={(e) => {
            if (e.target === e.currentTarget) closeEditor();
          }}
        >
          <div ref={dialogRef} tabIndex={-1} role="dialog" aria-modal="true" aria-labelledby="system-rule-editor-title" className="outline-none flex max-h-[90vh] w-[600px] max-w-[calc(100vw-2rem)] flex-col rounded-lg border border-border bg-surface shadow-overlay" data-testid="system-rule-editor">
            <div className="flex items-center justify-between border-b border-border px-4 py-3">
              <h2 id="system-rule-editor-title" className="text-sm font-medium text-foreground">
                {editForm.id === 'new' ? t('sysPol.newPolicy') : t('sysPol.editPolicy')}
              </h2>
              <Button variant="ghost" size="icon-sm" onClick={closeEditor} aria-label={t('common.close')} title={t('common.close')}>
                <X className="h-4 w-4" aria-hidden="true" />
              </Button>
            </div>
            <div className="space-y-4 overflow-y-auto p-4">
              <div className="grid grid-cols-2 gap-4">
                <label className="flex flex-col gap-1.5 text-xs text-muted">
                  {t('policies.type')}
                  <select value={editForm.policy_type || 'PARSER_RULE'} onChange={(e) => setEditForm({ ...editForm, policy_type: e.target.value })} className={field}>
                    {typeOptions.map((ty) => <option key={ty} value={ty}>{typeLabel(ty)}</option>)}
                  </select>
                </label>
                <label className="flex flex-col gap-1.5 text-xs text-muted">
                  {t('policies.severity')}
                  <select value={editForm.severity || 'INFO'} onChange={(e) => setEditForm({ ...editForm, severity: e.target.value })} className={field}>
                    {severityOptions.map((sv) => <option key={sv} value={sv}>{valueLabel('severity', sv)}</option>)}
                  </select>
                </label>
              </div>
              <label className="flex flex-col gap-1.5 text-xs text-muted">
                {t('policies.name')}
                <input type="text" value={editForm.name || ''} onChange={(e) => setEditForm({ ...editForm, name: e.target.value })} className={field} />
              </label>
              <label className="flex flex-col gap-1.5 text-xs text-muted">
                {t('policies.regexOrJson')}
                <textarea value={editForm.regex_pattern || ''} onChange={(e) => setEditForm({ ...editForm, regex_pattern: e.target.value })} className={`${field} h-24 py-2 font-mono`} />
              </label>
              {editForm.policy_type === 'PARSER_RULE' && (
                <label className="flex flex-col gap-1.5 text-xs text-muted">
                  {t('policies.mappings')}
                  <textarea value={editForm.field_mappings || ''} onChange={(e) => setEditForm({ ...editForm, field_mappings: e.target.value })} className={`${field} h-32 py-2 font-mono`} />
                  <span>{t('sysPol.example')}: <code className="font-mono">{`{"service_name": "server_type", "client_ip": "client_ip"}`}</code></span>
                </label>
              )}
            </div>
            <div className="flex justify-end gap-2 border-t border-border px-4 py-3">
              <Button variant="ghost" onClick={closeEditor} disabled={isSaving}>{t('sysPol.cancel')}</Button>
              <Button variant="primary" onClick={handleSave} loading={isSaving}>
                {isSaving ? t('sysPol.saving') : t('sysPol.savePolicy')}
              </Button>
            </div>
          </div>
        </div>
      )}
      {wizardOpen && canConfigure && (
        <ParseRuleWizard
          onClose={() => setWizardOpen(false)}
          onSaved={() => {
            setWizardOpen(false);
            fetchPolicies();
            loadBuiltin();
          }}
        />
      )}
      {confirmEl}
    </div>
  );
}
