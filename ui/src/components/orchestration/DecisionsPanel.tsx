// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Decision Center sub-view (/decisions?source=<source>): the waiting decisions of ONE source in a table. There is no new decision model:
// Approve/Reject call the owning screen's own endpoint (its role rule applies there); sources that need context only open their screen.
// Bulk decisions only for sources that support them (automation proposals). A row opens a detail dialog with
// the facts and, when the source sends them, the before/after fields; a row that can only be opened goes straight to its screen.

import React, { useMemo, useState } from 'react';
import { useRouter } from 'next/navigation';
import { Check, ExternalLink, Inbox, X } from 'lucide-react';
import { useI18n } from '@/i18n';
import { fmtNum } from '@/lib/format';
import { useToast } from '@/components/ui/Toast';
import EmptyState from '@/components/ui/EmptyState';
import StatusBadge from '@/components/ui/StatusBadge';
import DataTable, { type Column } from '@/components/ui/DataTable';
import RowActions from '@/components/ui/RowActions';
import Toolbar from '@/components/ui/Toolbar';
import MetaList from '@/components/ui/MetaList';
import { SkeletonRows } from '@/components/ui/Skeleton';
import { FIT_COL, FitPanel } from '@/components/assurance/fit';
import { codeOf, msgOf } from './flows/flowsEngine';
import { Btn, BtnLink, ErrorBox, Modal, apiCall, apiCallRaw, fmtRelative, fmtTime, useApi } from '@/components/assurance/shared';
import { untilDuration, type DecisionRow, type DecisionsResp } from './types';

const DECISIONS_URL = '/api/v1/agents/decisions';

type Outcome = { ok: number; bad: number; error?: string; gone?: boolean };
/** Refusals after which the proposal is no longer open: the list is refreshed. */
const STALE_CODES = new Set(['proposal_cancelled', 'already_decided', 'expired', 'subject_changed']);
/** A proposal of a flow: Who starts with the flow name; the link goes to the flow run. */
const isFlow = (r: DecisionRow) => r.source_kind === 'flow';
/** The server writes the Turkish prefix, then "<TR name> / <EN name>" in Who; the screen shows the flow label and the name in the UI language. */
const whoText = (r: DecisionRow, loc: 'tr' | 'en', t: (k: string) => string): string => {
  if (r.source_kind !== 'flow' || !r.who) return r.who ?? '';
  const names = r.who.replace(/^[^·]*·\s*/, '').split(' / ');
  return `${t('fx.dec.flow')} · ${loc === 'en' && names[1] ? names[1] : names[0]}`;
};
/** Object codes (sensitive_finding, flow_run) as words; an unknown code is shown as it is. */
const objectText = (r: DecisionRow, t: (k: string) => string): string => {
  if (!r.object) return '';
  const k = `fx.dec.obj.${r.object}`;
  const v = t(k);
  return v === k ? r.object : v;
};
/** "Send to the Decision Center" proposals: approving only records that a person looked. */
const isAck = (r: DecisionRow) => r.source_kind === 'flow' && r.kind === 'send_to_decision_center';

/** The source's own decision endpoint for a group of rows. Only automation proposals take a bulk call. */
async function decide(source: string, action: 'approve' | 'reject', rows: DecisionRow[], loc: 'tr' | 'en'): Promise<Outcome> {
  if (source === 'automation_proposals') {
    const r = await apiCall<{ results: { ticket_id: string; error?: string }[] }>('POST', '/api/v1/automations/proposals/decide', { action, ticket_ids: rows.map((x) => x.id) });
    if (!r.ok || !r.data) return { ok: 0, bad: rows.length, error: r.error || undefined };
    const bad = (r.data.results ?? []).filter((x) => x.error).length;
    return { ok: rows.length - bad, bad };
  }
  const verb = action === 'approve' ? 'apply' : 'cancel';
  let ok = 0;
  let bad = 0;
  let error: string | undefined;
  let gone = false;
  for (const x of rows) {
    const url =
      source === 'agent_proposals'
        ? `/api/v1/agents/proposals/${encodeURIComponent(x.id)}/decision`
        : `/api/v1/analysis/mcp/proposals/${encodeURIComponent(x.id)}/decision`;
    // Agent and flow proposals refuse with {status, code, error, error_en}: the code decides, the message is shown in the UI language.
    const r = await apiCallRaw('POST', url, { payload_hash: x.payload_hash, action: verb });
    if (r.ok) ok++;
    else {
      bad++;
      error = msgOf(r.json, loc, r.status) || error;
      if (STALE_CODES.has(codeOf(r.json))) gone = true;
    }
  }
  return { ok, bad, error, gone };
}

const keyOf = (r: DecisionRow) => `${r.source}:${r.id}`;

/** `source` is the one inbox source shown; `onChanged` runs after an approve or reject so the counts elsewhere refresh. */
export default function DecisionsPanel({ source, onChanged }: { source: string; onChanged: () => void }) {
  const { t, locale } = useI18n();
  const toast = useToast();
  const router = useRouter();
  const api = useApi<DecisionsResp>(DECISIONS_URL, 30000);
  const [sel, setSel] = useState<Set<string>>(new Set());
  const [busy, setBusy] = useState('');
  const [open, setOpen] = useState('');

  const rows = useMemo(() => (api.data?.decisions ?? []).filter((r) => r.source === source), [api.data, source]);
  const canAct = !!api.data?.can_act;
  const bulkOn = canAct && rows.length > 0 && rows.every((r) => r.bulk && r.actions.includes('approve'));
  const run = async (action: 'approve' | 'reject', list: DecisionRow[], key: string) => {
    if (list.length === 0) return;
    setBusy(key);
    let ok = 0;
    let bad = 0;
    let error: string | undefined;
    let gone = false;
    const bySource = new Map<string, DecisionRow[]>();
    for (const r of list) bySource.set(r.source, [...(bySource.get(r.source) ?? []), r]);
    for (const [s, group] of bySource) {
      const o = await decide(s, action, group, locale === 'en' ? 'en' : 'tr');
      ok += o.ok;
      bad += o.bad;
      error = o.error || error;
      gone = gone || !!o.gone;
    }
    setBusy('');
    // A flow proposal the server cancelled meanwhile (flow edited or deleted, finding changed): 409/410 with the server's reason; the list refreshes below.
    if (bad) toast(gone ? t('fx.dec.gone', { msg: error ?? '' }) : error && ok === 0 ? error : t('orch.dec.partial', { n: bad }), 'error');
    else toast(t(action === 'approve' ? 'orch.dec.approved' : 'orch.dec.rejected', { n: ok }), 'success');
    setSel(new Set());
    setOpen('');
    await api.reload();
    onChanged();
  };

  if (api.error && !api.data) return <ErrorBox error={api.error} onRetry={api.reload} />;

  const toggle = (id: string) =>
    setSel((s) => {
      const n = new Set(s);
      if (n.has(id)) n.delete(id);
      else n.add(id);
      return n;
    });
  const picked = rows.filter((r) => sel.has(r.id));
  const failed = (api.data?.failed_sources ?? []).filter((x) => x === source);
  const whatOf = (r: DecisionRow) => (locale === 'tr' ? r.what.tr : r.what.en || r.what.tr);
  const canDecide = (r: DecisionRow) => canAct && (r.actions.includes('approve') || r.actions.includes('reject'));
  const showOpen = (r: DecisionRow) => (r.actions.includes('open') || !canDecide(r)) && !!r.link;
  const expires = (r: DecisionRow) => {
    if (!r.expires_at) return '—';
    const until = untilDuration(r.expires_at, locale === 'tr' ? 'tr' : 'en');
    return until ? t('orch.dec.inT', { t: until }) : <StatusBadge tone="danger" label={t('orch.dec.expired')} />;
  };
  const current = rows.find((r) => keyOf(r) === open);

  const columns: Column<DecisionRow>[] = [
    { key: 'what', header: t('orch.dec.col.what'), className: 'max-w-0 w-full', render: (r) => <span className="flex items-center gap-1.5 truncate font-medium" title={whatOf(r)}>{isFlow(r) && <StatusBadge tone="info" dot={false} label={t('fx.dec.flow')} />}<span className="truncate">{whatOf(r)}</span></span> },
    { key: 'who', header: t('orch.dec.col.person'), className: 'max-w-[12rem] truncate text-muted', render: (r) => whoText(r, locale === 'en' ? 'en' : 'tr', t) || '—' },
    { key: 'object', header: t('orch.dec.col.object'), className: 'max-w-[12rem] truncate text-muted', render: (r) => objectText(r, t) || '—' },
    { key: 'count', header: t('orch.dec.col.count'), headerClassName: 'text-right', className: 'text-right tabular-nums', render: (r) => (r.count ? fmtNum(r.count) : '—') },
    { key: 'age', header: t('orch.dec.col.age'), className: 'whitespace-nowrap text-muted', render: (r) => <span title={r.created_at ? fmtTime(r.created_at) : undefined}>{r.created_at ? fmtRelative(r.created_at) : '—'}</span> },
    { key: 'expires', header: t('orch.dec.col.expires'), className: 'whitespace-nowrap text-muted', render: (r) => <span title={r.expires_at ? fmtTime(r.expires_at) : undefined}>{expires(r)}</span> },
  ];

  return (
    <div className={FIT_COL} data-testid="decisions">
      {bulkOn && (
        <Toolbar
          testId="dec-toolbar"
          actions={
            <>
              <Btn size="sm" variant="secondary" disabled={picked.length === 0} loading={busy === 'bulk-approve'} onClick={() => void run('approve', picked, 'bulk-approve')} testId="dec-bulk-approve">
                <Check className="h-3.5 w-3.5" />
                {t('orch.dec.bulkApprove', { n: picked.length })}
              </Btn>
              <Btn size="sm" variant="ghost" disabled={picked.length === 0} loading={busy === 'bulk-reject'} onClick={() => void run('reject', picked, 'bulk-reject')} testId="dec-bulk-reject">
                <X className="h-3.5 w-3.5" />
                {t('orch.dec.bulkReject', { n: picked.length })}
              </Btn>
            </>
          }
        />
      )}
      {failed.length > 0 && (
        <p role="status" className="flex shrink-0 items-center gap-2 text-sm" data-testid="dec-failed">
          <StatusBadge tone="warn" label={t('orch.dec.failed', { list: failed.map((s) => t(`orch.source.${s}`)).join(', ') })} />
        </p>
      )}
      {api.data && !canAct && rows.length > 0 && <p role="status" className="shrink-0 text-xs text-muted">{t('orch.dec.readOnly')}</p>}
      <FitPanel fill={false} title={t(`orch.source.${source}`)} info={t('orch.dec.info')} bodyClassName="p-0" testId="dec-table">
        {!api.data ? (
          <SkeletonRows rows={6} cols={6} />
        ) : rows.length === 0 ? (
          <EmptyState size="sm" icon={Inbox} title={t('orch.dec.empty')} />
        ) : (
          <DataTable
            stickyHeader
            columns={columns}
            rows={rows}
            rowKey={keyOf}
            rowTestId="dec-row"
            onRowClick={(r) => (!canDecide(r) && !(r.summary?.fields ?? []).length && r.link ? router.push(r.link) : setOpen(keyOf(r)))}
            rowLabel={whatOf}
            selectable={
              bulkOn
                ? {
                    isSelected: (r) => sel.has(r.id),
                    onToggleRow: (r) => toggle(r.id),
                    allSelected: picked.length === rows.length,
                    onToggleAll: () => setSel(picked.length === rows.length ? new Set() : new Set(rows.map((r) => r.id))),
                  }
                : undefined
            }
            rowActions={(r) => {
              const key = keyOf(r);
              return (
                <span className="inline-flex items-center gap-1">
                  {canDecide(r) && r.actions.includes('approve') && (
                    <Btn size="sm" variant="secondary" loading={busy === `a:${key}`} disabled={!!busy} onClick={() => void run('approve', [r], `a:${key}`)} testId="dec-approve">
                      {t(isAck(r) ? 'fx.dec.ack' : 'orch.dec.approve')}
                    </Btn>
                  )}
                  <RowActions
                    testId="dec-row-actions"
                    menuLabel={t('orch.rowMenu', { name: whatOf(r) })}
                    items={[
                      { id: 'reject', label: t('orch.dec.reject'), icon: X, danger: true, onSelect: () => void run('reject', [r], `r:${key}`), hidden: !(canDecide(r) && r.actions.includes('reject')), disabled: !!busy },
                      { id: 'open', label: t('orch.dec.openSource'), icon: ExternalLink, href: r.link, hidden: !showOpen(r) },
                    ]}
                  />
                </span>
              );
            }}
          />
        )}
      </FitPanel>
      {current && (
        <Modal
          open
          wide
          onClose={() => setOpen('')}
          title={whatOf(current)}
          footer={
            <>
              {showOpen(current) && (
                <BtnLink href={current.link} variant="ghost" testId="dec-open">
                  <ExternalLink className="h-3.5 w-3.5" />
                  {t('orch.dec.openSource')}
                </BtnLink>
              )}
              <span className="mr-auto" />
              {canDecide(current) && current.actions.includes('reject') && (
                <Btn variant="secondary" loading={busy === `r:${keyOf(current)}`} disabled={!!busy} onClick={() => void run('reject', [current], `r:${keyOf(current)}`)} testId="dec-reject">
                  {t('orch.dec.reject')}
                </Btn>
              )}
              {canDecide(current) && current.actions.includes('approve') && (
                <Btn variant="primary" loading={busy === `a:${keyOf(current)}`} disabled={!!busy} onClick={() => void run('approve', [current], `a:${keyOf(current)}`)} testId="dec-detail-approve">
                  {t(isAck(current) ? 'fx.dec.ack' : 'orch.dec.approve')}
                </Btn>
              )}
            </>
          }
        >
          <div className="space-y-4" data-testid="dec-detail">
            <MetaList
              layout="grid"
              items={[
                { label: t('orch.dec.col.source'), value: t(`orch.source.${current.source}`) },
                { label: t('orch.dec.col.person'), value: whoText(current, locale === 'en' ? 'en' : 'tr', t), hidden: !current.who },
                { label: t('orch.dec.col.object'), value: objectText(current, t), hidden: !current.object },
                { label: t('orch.dec.col.count'), value: current.count ? fmtNum(current.count) : '', hidden: !current.count },
                { label: t('orch.dec.col.age'), value: current.created_at ? fmtRelative(current.created_at) : '', title: current.created_at ? fmtTime(current.created_at) : undefined },
                { label: t('orch.dec.col.expires'), value: expires(current), hidden: !current.expires_at },
              ]}
            />
            {(current.summary?.fields ?? []).length > 0 && (
              <table className="w-full text-left text-sm">
                <thead className="border-b border-border-strong text-xs text-muted">
                  <tr className="h-8">
                    <th className="pr-3 font-normal" />
                    <th className="px-3 font-normal">{t('orch.dec.before')}</th>
                    <th className="px-3 font-normal">{t('orch.dec.after')}</th>
                  </tr>
                </thead>
                <tbody>
                  {(current.summary?.fields ?? []).map((f, i) => (
                    <tr key={i} className="border-b border-border align-top last:border-0">
                      <td className="py-1.5 pr-3 text-xs text-muted">{locale === 'en' && f.label_en ? f.label_en : f.label}</td>
                      <td className="break-words px-3 py-1.5">{f.before || '—'}</td>
                      <td className="break-words px-3 py-1.5">{locale === 'en' && f.after_en ? f.after_en : f.after}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            )}
            {!canAct && <p role="status" className="text-xs text-muted">{t('orch.dec.readOnly')}</p>}
          </div>
        </Modal>
      )}
    </div>
  );
}
