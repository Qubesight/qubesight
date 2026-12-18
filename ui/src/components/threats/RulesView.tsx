// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Threats and marking -> Threat rules: built-in rules (pattern detections of the Security dashboard, audit disabling) and the
// administrator's custom rules (RE2 on the SQL text). Built-in rules can only be switched on and off; custom rules can be added, edited
// and deleted. The server enforces the same permissions.

import React, { useState } from 'react';
import { Pencil, Plus, Trash2 } from 'lucide-react';
import { useI18n } from '@/i18n';
import { fetchWithRetry } from '@/lib/api';
import { apiErrorText } from '@/lib/apiError';
import { fmtNum } from '@/lib/format';
import AdminOnlyNote from '@/components/ui/AdminOnlyNote';
import Button from '@/components/ui/Button';
import DataTable, { type Column } from '@/components/ui/DataTable';
import InfoHint from '@/components/ui/InfoHint';
import Notice from '@/components/ui/Notice';
import RowActions from '@/components/ui/RowActions';
import StatusBadge, { statusTone } from '@/components/ui/StatusBadge';
import Toolbar from '@/components/ui/Toolbar';
import { useConfirm } from '@/components/assurance/ConfirmModal';
import { SkeletonRows } from '@/components/ui/Skeleton';
import { ErrorBox, Field, Modal, Select, TextInput, Textarea, useApi } from '@/components/assurance/shared';

interface Rule {
  id: string;
  builtin: boolean;
  name: string;
  description?: string;
  pattern?: string;
  severity: 'low' | 'medium' | 'high';
  basis: 'pattern' | 'audit' | 'custom';
  enabled: boolean;
  hits: number;
}

type Draft = { id?: string; name: string; pattern: string; severity: string; description: string };
const EMPTY: Draft = { name: '', pattern: '', severity: 'medium', description: '' };

export default function RulesView({ canEdit }: { canEdit: boolean }) {
  const { t } = useI18n();
  // Built-in rule descriptions are stored in Turkish on the server: the dictionary text of the current language wins when it exists.
  const ruleDesc = (r: Rule) => {
    if (!r.builtin) return r.description;
    for (const k of [`dashSec.cat.${r.id}.desc`, `threats.rules.builtinDesc.${r.id}`]) {
      const v = t(k);
      if (v !== k) return v;
    }
    return r.description;
  };
  const api = useApi<{ rules: Rule[] }>('/api/v1/analysis/rules?days=0', 0);
  const { confirm, dialog } = useConfirm();
  const [draft, setDraft] = useState<Draft | null>(null);
  const [busy, setBusy] = useState(false);
  const [notice, setNotice] = useState<{ ok: boolean; text: string } | null>(null);

  const call = async (url: string, method: string, body?: unknown, okText = t('threats.rules.saved')) => {
    setBusy(true);
    setNotice(null);
    try {
      const r = await fetchWithRetry(url, { method, headers: body ? { 'Content-Type': 'application/json' } : undefined, body: body ? JSON.stringify(body) : undefined, maxRetries: 0 });
      if (!r.ok) {
        setNotice({ ok: false, text: apiErrorText(r.error) || `HTTP ${r.status}` });
        return false;
      }
      setNotice({ ok: true, text: okText });
      void api.reload();
      return true;
    } finally {
      setBusy(false);
    }
  };
  const save = async () => {
    if (!draft) return;
    const body = { name: draft.name, pattern: draft.pattern, severity: draft.severity, description: draft.description };
    const ok = draft.id ? await call(`/api/v1/analysis/rules/${encodeURIComponent(draft.id)}`, 'PUT', body) : await call('/api/v1/analysis/rules', 'POST', body);
    if (ok) setDraft(null);
  };
  const remove = async (r: Rule) => {
    if (!(await confirm({ title: t('threats.rules.delete'), body: t('threats.rules.deleteConfirm', { name: r.name }), confirmLabel: t('threats.rules.delete') }))) return;
    await call(`/api/v1/analysis/rules/${encodeURIComponent(r.id)}`, 'DELETE', undefined, t('threats.rules.deleted', { name: r.name }));
  };

  const rules = api.data?.rules || [];
  const cols: Column<Rule>[] = [
    {
      key: 'name',
      header: t('threats.rules.name'),
      render: (r) => (
        <span className="inline-flex min-w-0 items-center gap-1.5">
          <span className="font-medium">{r.name}</span>
          {ruleDesc(r) && <InfoHint text={ruleDesc(r)} label={r.name} />}
        </span>
      ),
    },
    { key: 'severity', header: t('threats.rules.severity'), render: (r) => <StatusBadge tone={statusTone(r.severity)} label={t(`threats.signals.sev.${r.severity}`)} /> },
    { key: 'kind', header: t('threats.rules.kind'), render: (r) => <StatusBadge tone="neutral" dot={false} label={r.builtin ? t('threats.rules.builtin') : t('threats.rules.custom')} /> },
    { key: 'basis', header: t('threats.rules.basisCol'), className: 'text-muted whitespace-nowrap', render: (r) => t(`threats.rules.basis.${r.basis}`) },
    {
      key: 'pattern',
      header: t('threats.rules.patternCol'),
      render: (r) => (r.pattern ? <code className="block max-w-[360px] truncate font-mono text-xs text-muted" title={r.pattern}>{r.pattern}</code> : '—'),
    },
    { key: 'hits', header: t('threats.rules.hitsCol'), className: 'text-right tabular-nums', headerClassName: 'text-right', render: (r) => fmtNum(r.hits) },
  ];

  return (
    <div className="flex min-h-0 flex-col gap-3" data-testid="threats-rules">
      {dialog}
      <Toolbar
        meta={t('threats.rules.count', { n: rules.length })}
        actions={
          canEdit ? (
            <Button variant="primary" size="sm" icon={<Plus className="h-3.5 w-3.5" />} onClick={() => setDraft({ ...EMPTY })} disabled={!!draft} data-testid="threats-rule-add">
              {t('threats.rules.add')}
            </Button>
          ) : (
            <AdminOnlyNote />
          )
        }
      />
      {notice && (
        <Notice tone={notice.ok ? 'ok' : 'danger'} role={notice.ok ? 'status' : 'alert'}>
          {notice.text}
        </Notice>
      )}
      {api.loading && !api.data ? (
        <SkeletonRows rows={6} cols={4} />
      ) : api.error && !api.data ? (
        <ErrorBox error={api.error} onRetry={() => void api.reload()} />
      ) : (
        <div className="rounded-lg border border-border bg-surface">
          <DataTable
            dense
            columns={cols}
            rows={rules}
            rowKey={(r) => r.id}
            rowTestId="threats-rule-row"
            rowActions={(r) => (
              <RowActions
                menuLabel={t('threats.rules.actionsFor', { name: r.name })}
                toggle={{
                  checked: r.enabled,
                  disabled: !canEdit || busy,
                  label: r.enabled ? t('threats.rules.enabled') : t('threats.rules.disabled'),
                  onChange: (b) => void call(`/api/v1/analysis/rules/${encodeURIComponent(r.id)}`, 'PUT', { enabled: b }),
                }}
                items={[
                  {
                    id: 'edit',
                    label: t('threats.rules.edit'),
                    icon: Pencil,
                    hidden: !canEdit || r.builtin,
                    onSelect: () => setDraft({ id: r.id, name: r.name, pattern: r.pattern || '', severity: r.severity, description: r.description || '' }),
                  },
                  { id: 'delete', label: t('threats.rules.delete'), icon: Trash2, danger: true, hidden: !canEdit || r.builtin, onSelect: () => void remove(r) },
                ]}
              />
            )}
          />
        </div>
      )}
      <Modal
        open={!!draft}
        onClose={() => !busy && setDraft(null)}
        title={draft?.id ? t('threats.rules.edit') : t('threats.rules.add')}
        footer={
          draft && (
            <>
              <Button variant="ghost" onClick={() => setDraft(null)} disabled={busy}>{t('threats.rules.cancel')}</Button>
              <Button variant="primary" onClick={() => void save()} loading={busy} disabled={!draft.name.trim() || !draft.pattern.trim()}>{t('threats.rules.save')}</Button>
            </>
          )
        }
      >
        {draft && (
          <div className="space-y-3" data-testid="threats-rule-form">
            <div className="grid grid-cols-1 gap-3 md:grid-cols-3">
              <Field label={t('threats.rules.name')} required className="md:col-span-2">
                <TextInput value={draft.name} onChange={(e) => setDraft({ ...draft, name: e.target.value })} maxLength={120} />
              </Field>
              <Field label={t('threats.rules.severity')}>
                <Select value={draft.severity} onChange={(v) => setDraft({ ...draft, severity: v })} options={(['high', 'medium', 'low'] as const).map((s) => ({ value: s, label: t(`threats.signals.sev.${s}`) }))} />
              </Field>
            </div>
            <Field label={t('threats.rules.pattern')} required hint={t('threats.rules.patternHint')}>
              <TextInput value={draft.pattern} onChange={(e) => setDraft({ ...draft, pattern: e.target.value })} maxLength={2000} className="font-mono" />
            </Field>
            <Field label={t('threats.rules.description')}>
              <Textarea value={draft.description} onChange={(v) => setDraft({ ...draft, description: v })} rows={2} />
            </Field>
          </div>
        )}
      </Modal>
    </div>
  );
}
