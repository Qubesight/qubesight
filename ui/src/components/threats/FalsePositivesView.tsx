// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Threats and marking -> False positives: signals marked as "false positive" on Dashboards -> Security. Each row is an exception:
// kind (new behaviour / rule / detection category), rule, scope (one user or application, or everyone), SQL template, note, who and when.
// Undoing counts the signal again at once. Administrators and analysts can undo (the server enforces the same); actions are audited.

import React, { useState } from 'react';
import { Undo2 } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useToast } from '@/components/ui/Toast';
import { apiMessageText } from '@/lib/apiError';
import { fmtDateTime } from '@/lib/format';
import Button from '@/components/ui/Button';
import DataTable, { type Column } from '@/components/ui/DataTable';
import InfoHint from '@/components/ui/InfoHint';
import StatusBadge from '@/components/ui/StatusBadge';
import Toolbar from '@/components/ui/Toolbar';
import { useConfirm } from '@/components/assurance/ConfirmModal';
import { SkeletonRows } from '@/components/ui/Skeleton';
import { ErrorBox, useApi } from '@/components/assurance/shared';

interface Feedback {
  id: number;
  kind: 'new_template' | 'rule' | 'detector';
  rule_id: string;
  rule_name?: string;
  entity_kind: '' | 'user' | 'program';
  entity: string;
  template_hash: string;
  template: string;
  note: string;
  created_at: string;
  created_by: string;
}

export default function FalsePositivesView({ canEdit }: { canEdit: boolean }) {
  const { t } = useI18n();
  const toast = useToast();
  const api = useApi<{ feedback: Feedback[] }>('/api/v1/analysis/feedback', 0);
  const { confirm, dialog } = useConfirm();
  const [error, setError] = useState('');
  const list = api.data?.feedback || [];
  // Display name of a detection category (same as the card on Dashboards -> Security); the server's name when the dictionary lacks it.
  const catLabel = (f: Feedback) => {
    const k = `dashSec.cat.${f.rule_id}.label`;
    const v = t(k);
    return v === k ? f.rule_name || f.rule_id : v;
  };

  const undo = async (f: Feedback) => {
    if (!(await confirm({ title: t('threats.fp.undoTitle'), body: t('threats.fp.undoConfirm'), confirmLabel: t('threats.fp.undo'), danger: false }))) return;
    setError('');
    const r = await fetch(`/api/v1/analysis/feedback/${f.id}`, { method: 'DELETE', credentials: 'same-origin' });
    if (!r.ok) {
      const body = await r.json().catch(() => ({}));
      setError(apiMessageText(body) || `HTTP ${r.status}`);
      return;
    }
    toast(t('threats.fp.undone'), 'success');
    void api.reload();
  };

  const cols: Column<Feedback>[] = [
    {
      key: 'kind',
      header: t('threats.fp.colKind'),
      render: (f) => <StatusBadge tone="neutral" dot={false} label={f.kind === 'rule' ? t('threats.fp.kindRule') : f.kind === 'detector' ? t('threats.fp.kindDetector') : t('threats.fp.kindNew')} />,
    },
    { key: 'rule', header: t('threats.fp.colRule'), render: (f) => (f.kind === 'rule' ? f.rule_name || f.rule_id : f.kind === 'detector' ? catLabel(f) : '—') },
    {
      key: 'scope',
      header: t('threats.fp.colScope'),
      render: (f) =>
        f.entity ? (
          <span className="whitespace-nowrap">
            <span className="text-muted">{f.entity_kind === 'program' ? t('threats.fp.program') : t('threats.fp.user')}: </span>
            {f.entity}
          </span>
        ) : (
          <StatusBadge tone="warn" label={t('threats.fp.everyone')} />
        ),
    },
    {
      key: 'template',
      header: t('threats.fp.colTemplate'),
      render: (f) => <code className="block max-w-[420px] truncate font-mono text-xs" title={f.template || f.template_hash}>{f.template || f.template_hash}</code>,
    },
    { key: 'note', header: t('threats.fp.colNote'), className: 'max-w-[220px] truncate text-muted', render: (f) => <span title={f.note}>{f.note || '—'}</span> },
    { key: 'by', header: t('threats.fp.colBy'), className: 'whitespace-nowrap', render: (f) => f.created_by || '—' },
    { key: 'when', header: t('threats.fp.colWhen'), className: 'whitespace-nowrap tabular-nums text-muted', render: (f) => fmtDateTime(f.created_at) },
  ];

  return (
    <div className="flex min-h-0 flex-col gap-3" data-testid="false-positives">
      {dialog}
      <Toolbar
        meta={
          <span className="inline-flex items-center gap-1">
            {t('threats.fp.count', { n: list.length })}
            <InfoHint text={t('threats.fp.intro')} label={t('threats.fp.title')} />
          </span>
        }
      />
      {error && <ErrorBox error={error} />}
      {api.error && <ErrorBox error={String(api.error)} onRetry={() => void api.reload()} />}
      {api.loading && !api.data ? (
        <SkeletonRows rows={5} cols={3} />
      ) : (
        <div className="rounded-lg border border-border bg-surface">
          <DataTable
            dense
            columns={cols}
            rows={list}
            rowKey={(f) => f.id}
            emptyTitle={t('threats.fp.empty')}
            rowActions={
              canEdit
                ? (f) => (
                    <Button variant="ghost" size="xs" icon={<Undo2 className="h-3.5 w-3.5" />} onClick={() => void undo(f)}>
                      {t('threats.fp.undo')}
                    </Button>
                  )
                : undefined
            }
          />
        </div>
      )}
    </div>
  );
}
