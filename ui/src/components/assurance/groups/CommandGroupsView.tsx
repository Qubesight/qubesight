// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Groups > Command groups: which commands (verbs) the DML/DDL/DCL... classes picked in reports really contain. An administrator can move a
// command to another class or add a command the product does not know; reports use the change at once, dashboard hourly summaries are
// rebuilt in the background. "Reset to defaults" removes every change.

import React, { useMemo, useState } from 'react';
import { ArrowRightLeft, Plus, RotateCcw, X } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useToast } from '@/components/ui/Toast';
import { SkeletonTable } from '@/components/ui/Skeleton';
import InfoHint from '@/components/ui/InfoHint';
import { Card } from '@/components/ui/Card';
import DataTable, { type Column } from '@/components/ui/DataTable';
import StatusBadge from '@/components/ui/StatusBadge';
import { Btn, ErrorBox, Field, Modal, Select, TextInput, apiCallRaw, fmtNum, fmtTime, useApi } from '../shared';
import { FIT_COL, FitPanel } from '../fit';
import { useConfirm } from '../ConfirmModal';

interface CmdWord {
  word: string;
  op_class: string;
  kind: 'word' | 'prefix' | 'pattern' | 'custom';
  moved_to?: string;
  by?: string;
  at?: string;
}
interface CmdGroup {
  class: string;
  op_classes: string[];
  words: CmdWord[];
  custom: number;
  moved_away: number;
}
interface CmdResp {
  groups: CmdGroup[];
  op_classes: string[];
}

/** Commands shown in a list row before "+N"; the class dialog lists all of them. */
const ROW_SAMPLE = 10;

/** A command keyword as data: monospace chip (never a sentence). */
function VerbChip({ children, title }: { children: React.ReactNode; title?: string }) {
  return (
    <span title={title} className="inline-flex items-center rounded border border-border bg-surface-2 px-1.5 py-0.5 font-mono text-xs leading-none text-foreground">
      {children}
    </span>
  );
}

export default function CommandGroupsView({ canEdit }: { canEdit: boolean }) {
  const { t } = useI18n();
  const toast = useToast();
  const { confirm, dialog } = useConfirm();
  const { data, loading, error, reload } = useApi<CmdResp>('/api/v1/assurance/command-groups');
  const [open, setOpen] = useState<string | null>(null);
  const [verb, setVerb] = useState('');
  const [target, setTarget] = useState('');
  const [busy, setBusy] = useState('');
  const groups = useMemo(() => data?.groups || [], [data]);
  const sel = groups.find((g) => g.class === open) || null;
  const totalCustom = groups.reduce((n, g) => n + g.custom, 0);

  const call = async (key: string, method: string, path: string, body?: unknown, ok?: string) => {
    setBusy(key);
    const r = await apiCallRaw(method, `/api/v1/assurance/command-groups${path}`, body);
    setBusy('');
    if (!r.ok) {
      const j = r.json as { detail?: string; error?: string } | null;
      toast(j?.detail || j?.error || t('assurance.groups.requestFailed', { s: r.status }), 'error');
      return false;
    }
    if (ok) toast(ok, 'success');
    void reload();
    return true;
  };
  const opLabel = (c: string) => t(`assurance.cmdGroups.op.${c}`);
  const assign = async (v: string, cls: string) => {
    if (await call('set', 'PUT', '/overrides', { verb: v, class: cls }, t('assurance.cmdGroups.saved', { v: v.toUpperCase(), g: opLabel(cls) }))) setVerb('');
  };
  const reset = async () => {
    if (!(await confirm({ title: t('assurance.cmdGroups.resetTitle'), body: t('assurance.cmdGroups.resetBody', { n: totalCustom }), confirmLabel: t('assurance.cmdGroups.reset') }))) return;
    await call('reset', 'POST', '/reset', undefined, t('assurance.cmdGroups.resetDone'));
  };
  // Commands still in the class (moved-away and pattern entries excluded), added ones first so a change is visible in the row.
  const activeOf = (g: CmdGroup) =>
    g.words.filter((w) => !w.moved_to && w.kind !== 'pattern').sort((a, b) => Number(b.kind === 'custom') - Number(a.kind === 'custom'));

  if (error && !data) return <ErrorBox error={error} onRetry={reload} />;
  if (loading && !data) return <SkeletonTable rows={9} cols={3} />;

  const cols: Column<CmdGroup>[] = [
    {
      key: 'class',
      header: t('assurance.cmdGroups.colGroup'),
      className: 'w-56',
      render: (g) => (
        <span className="block">
          <span className="block font-mono text-sm font-medium text-foreground">{g.class}</span>
          <span className="block text-xs text-muted">{t(`assurance.cmdGroups.cls.${g.class}`)}</span>
        </span>
      ),
    },
    {
      key: 'count',
      header: t('assurance.cmdGroups.colCount'),
      className: 'w-24 text-right tabular-nums',
      headerClassName: 'text-right',
      render: (g) => fmtNum(activeOf(g).length),
    },
    {
      key: 'changed',
      header: t('assurance.cmdGroups.colChanged'),
      className: 'w-32',
      render: (g) =>
        g.custom + g.moved_away > 0 ? (
          <StatusBadge tone="warn" label={t('assurance.cmdGroups.changed', { n: g.custom + g.moved_away })} testId={`cmd-group-changed-${g.class}`} />
        ) : (
          <span className="text-muted">—</span>
        ),
    },
    {
      key: 'verbs',
      header: t('assurance.cmdGroups.colCommands'),
      render: (g) => {
        const active = activeOf(g);
        return (
          <span className="block space-y-1">
            {g.op_classes.length > 1 && (
              <span className="flex flex-wrap items-center gap-1 text-xs text-muted">
                {t('assurance.cmdGroups.includesLabel')}
                {g.op_classes.map((oc) => <StatusBadge key={oc} tone="neutral" dot={false} label={opLabel(oc)} />)}
              </span>
            )}
            <ul className="flex flex-wrap gap-1" data-code-block>
              {active.slice(0, ROW_SAMPLE).map((w) => (
                <li key={`${w.kind}-${w.word}`} className="flex">
                  {w.kind === 'custom' ? <StatusBadge tone="info" icon={Plus} label={w.word} className="font-mono" /> : <VerbChip>{w.word}</VerbChip>}
                </li>
              ))}
              {active.length > ROW_SAMPLE && (
                <li className="flex"><span className="inline-flex items-center px-1 text-xs text-muted">{t('assurance.groups.moreCount', { n: active.length - ROW_SAMPLE })}</span></li>
              )}
            </ul>
          </span>
        );
      },
    },
  ];

  return (
    <div className={FIT_COL} data-testid="command-groups">
      <FitPanel
        title={t('assurance.cmdGroups.title')}
        info={t('assurance.cmdGroups.subtitle')}
        bodyClassName="p-0"
        actions={canEdit && totalCustom > 0 ? (
          <Btn onClick={reset} loading={busy === 'reset'} testId="cmd-group-reset"><RotateCcw className="w-3.5 h-3.5" /> {t('assurance.cmdGroups.reset')}</Btn>
        ) : undefined}
      >
        <DataTable
          columns={cols}
          rows={groups}
          rowKey={(g) => g.class}
          onRowClick={(g) => { setOpen(g.class); setTarget(g.op_classes[0] || g.class); }}
          rowLabel={(g) => `${g.class} ${t(`assurance.cmdGroups.cls.${g.class}`)}`}
          rowTestId="cmd-group-row"
          testId="cmd-group-table"
          ariaLabel={t('assurance.cmdGroups.title')}
          stickyHeader
          dense
        />
      </FitPanel>

      <Modal
        open={!!sel}
        onClose={() => setOpen(null)}
        wide
        title={sel ? (
          <span className="inline-flex items-center gap-2">
            <span className="font-mono">{sel.class}</span>
            <span className="font-normal text-muted">{t(`assurance.cmdGroups.cls.${sel.class}`)}</span>
            <InfoHint text={t('assurance.cmdGroups.dialogHint')} />
          </span>
        ) : ''}
        footer={<Btn onClick={() => setOpen(null)}>{t('assurance.common.close')}</Btn>}
      >
        {sel && (
          <div className="space-y-4" data-testid="cmd-group-dialog">
            {sel.op_classes.map((oc) => {
              const ws = sel.words.filter((w) => w.op_class === oc);
              return (
                <section key={oc}>
                  <h3 className="mb-1.5 flex items-center gap-2 text-sm font-medium text-foreground">
                    {opLabel(oc)}
                    <span className="text-xs font-normal tabular-nums text-muted">{fmtNum(ws.filter((w) => !w.moved_to).length)}</span>
                  </h3>
                  <ul className="flex flex-wrap gap-1.5" data-code-block>
                    {ws.map((w) => {
                      const title = w.kind === 'custom' ? t('assurance.cmdGroups.customBy', { by: w.by || '—', at: w.at ? fmtTime(w.at) : '—' }) : w.kind === 'prefix' ? t('assurance.cmdGroups.prefixHint') : w.kind === 'pattern' ? t('assurance.cmdGroups.patternHint') : undefined;
                      return (
                        <li key={`${w.kind}-${w.word}`} className="inline-flex items-center gap-0.5">
                          {w.moved_to ? (
                            <StatusBadge tone="neutral" icon={ArrowRightLeft} label={t('assurance.cmdGroups.movedTo', { v: w.word, g: opLabel(w.moved_to) })} title={title} className="font-mono" />
                          ) : w.kind === 'custom' ? (
                            <StatusBadge tone="info" icon={Plus} label={w.word} title={title} className="font-mono" />
                          ) : (
                            <VerbChip title={title}>{w.word}</VerbChip>
                          )}
                          {canEdit && (w.kind === 'custom' || w.moved_to) && (
                            <button
                              type="button"
                              aria-label={t('assurance.cmdGroups.undo', { v: w.word })}
                              title={t('assurance.cmdGroups.undo', { v: w.word })}
                              className="cursor-pointer rounded p-0.5 text-muted hover:bg-surface-2 hover:text-danger"
                              onClick={() => call('del', 'DELETE', `/overrides?verb=${encodeURIComponent(w.word)}`, undefined, t('assurance.cmdGroups.undone', { v: w.word }))}
                            >
                              <X className="h-3 w-3" />
                            </button>
                          )}
                        </li>
                      );
                    })}
                    {ws.length === 0 && <li className="text-xs text-muted">—</li>}
                  </ul>
                </section>
              );
            })}
            {canEdit && (
              <Card
                variant="setting"
                heading={t('assurance.cmdGroups.addTitle')}
                info={t('assurance.cmdGroups.addHint')}
                testId="cmd-group-add"
                footer={
                  <>
                    <span className="mr-auto inline-flex items-center gap-1 text-xs text-muted">
                      {t('assurance.cmdGroups.effectTitle')}
                      <InfoHint text={t('assurance.cmdGroups.effect')} />
                    </span>
                    <Btn variant="primary" disabled={!verb.trim()} loading={busy === 'set'} onClick={() => assign(verb, target)} testId="cmd-group-apply">
                      {sel.words.some((w) => w.word === verb.trim().toUpperCase() && w.kind !== 'custom') ? <ArrowRightLeft className="w-3.5 h-3.5" /> : <Plus className="w-3.5 h-3.5" />} {t('assurance.cmdGroups.apply')}
                    </Btn>
                  </>
                }
              >
                <div className="grid grid-cols-1 gap-3 md:grid-cols-2">
                  <Field label={t('assurance.cmdGroups.verb')} required>
                    <TextInput value={verb} onChange={(e) => setVerb(e.target.value.replace(/\s+/g, ''))} placeholder={t('assurance.cmdGroups.verbPh')} onKeyDown={(e) => { if (e.key === 'Enter' && verb.trim()) void assign(verb, target); }} />
                  </Field>
                  <Field label={t('assurance.cmdGroups.target')}>
                    <Select value={target} onChange={setTarget} options={(data?.op_classes || []).map((c) => ({ value: c, label: opLabel(c) }))} />
                  </Field>
                </div>
              </Card>
            )}
          </div>
        )}
      </Modal>
      {dialog}
    </div>
  );
}
