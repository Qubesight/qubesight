// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Items of one automation run (who was asked, what was skipped and why), opened from a run row.

import React, { useEffect, useState } from 'react';
import Link from 'next/link';
import { useI18n } from '@/i18n';
import { fmtNum } from '@/lib/format';
import EmptyState from '@/components/ui/EmptyState';
import StatusBadge from '@/components/ui/StatusBadge';
import { SkeletonRows } from '@/components/ui/Skeleton';
import { Btn, ErrorBox, Modal, Select, fmtRelative, fmtTime, qs, useApi, useDebounced } from '@/components/assurance/shared';
import { decisionTone, replyRecord, type AutoItem } from '@/components/automation/types';
import { reasonText } from '@/components/automation/format';
import type { RunRow } from './types';

const DECISIONS = ['covered', 'covered_reply', 'excluded', 'unresolved', 'would_ticket', 'would_append', 'proposed', 'ticketed', 'appended', 'capped', 'rejected', 'error'];
const PAGE = 100;

export default function RuleItemsModal({ run, onClose }: { run: RunRow; onClose: () => void }) {
  const { t } = useI18n();
  const [dec, setDec] = useState('');
  const [q, setQ] = useState('');
  const dq = useDebounced(q.trim(), 250);
  const [page, setPage] = useState(0);
  useEffect(() => setPage(0), [dec, dq]);
  const api = useApi<{ items: AutoItem[]; total: number }>(`/api/v1/automations/${run.owner_id}/items${qs({ run: run.run_id, decision: dec || undefined, q: dq || undefined, limit: PAGE, offset: page * PAGE })}`);
  const items = api.data?.items ?? [];
  const total = api.data?.total ?? items.length;
  return (
    <Modal open wide onClose={onClose} title={`${run.name} — ${t('orch.runs.items', { n: run.run_id })}`}
      footer={total > PAGE ? (
        <div className="flex items-center justify-end gap-2 text-xs">
          <Btn size="sm" variant="ghost" disabled={page === 0} onClick={() => setPage((p) => p - 1)} testId="run-items-prev">‹</Btn>
          <span className="text-muted">{page * PAGE + 1}–{Math.min(total, (page + 1) * PAGE)} / {total}</span>
          <Btn size="sm" variant="ghost" disabled={(page + 1) * PAGE >= total} onClick={() => setPage((p) => p + 1)} testId="run-items-next">›</Btn>
        </div>
      ) : undefined}>
      <div className="mb-2 flex flex-wrap items-center gap-2" data-testid="run-items-filters">
        <div className="w-44 shrink-0"><Select ariaLabel={t('automation.col.decision')} testId="run-items-dec" value={dec} onChange={setDec} options={[{ value: '', label: t('automation.items.allDecisions') }, ...DECISIONS.map((d) => ({ value: d, label: t(`automation.dec.${d}`) }))]} /></div>
        <input type="search" value={q} onChange={(e) => setQ(e.target.value)} placeholder={t('automation.items.search.ph')} aria-label={t('automation.items.search.ph')} data-testid="run-items-q"
          className="h-8 w-56 rounded-md border border-border-strong bg-background px-2 text-sm text-foreground" />
        <span className="ml-auto text-xs text-muted" data-testid="run-items-total">{t('automation.items.total', { n: total })}</span>
      </div>
      {api.error && !api.data ? (
        <ErrorBox error={api.error} onRetry={api.reload} />
      ) : !api.data ? (
        <SkeletonRows rows={5} cols={5} />
      ) : items.length === 0 ? (
        <EmptyState size="sm" title={t('automation.items.empty')} />
      ) : (
        <table className="w-full text-left text-sm" data-testid="run-items">
          <thead className="border-b border-border-strong text-xs text-muted">
            <tr className="h-9">
              <th className="px-2 font-normal">{t('automation.col.decision')}</th>
              <th className="px-2 font-normal">{t('automation.col.person')}</th>
              <th className="px-2 font-normal">{t('automation.col.account')}</th>
              <th className="px-2 font-normal">{t('automation.col.where')}</th>
              <th className="px-2 font-normal">{t('automation.col.ops')}</th>
              <th className="px-2 font-normal">{t('automation.col.when')}</th>
              <th className="px-2 font-normal">{t('automation.col.record')}</th>
              <th className="px-2 font-normal">{t('automation.col.ticket')}</th>
            </tr>
          </thead>
          <tbody>
            {items.map((it) => {
              const rr = replyRecord(it.ticket_change_note);
              return (
                <tr key={it.id} className="border-t border-border align-top" data-testid="auto-item-row" data-decision={it.decision}>
                  <td className="px-2 py-1.5"><StatusBadge tone={decisionTone(it.decision)} label={t(`automation.dec.${it.decision}`)} />{it.reason ? <div className="mt-0.5 text-xs text-muted">{reasonText(t, it.reason)}</div> : null}</td>
                  <td className="px-2 py-1.5">{it.person_name || it.person_mail ? <>{it.person_name || '—'}<div className="text-xs text-muted">{it.person_mail}</div></> : <span className="text-muted">—</span>}</td>
                  <td className="px-2 py-1.5 font-mono text-xs">{it.db_user || '—'}{it.os_user ? <div className="text-muted">{it.os_user}</div> : null}</td>
                  <td className="px-2 py-1.5">
                    {it.server || '—'}
                    {it.sample_log_id?.startsWith('alert:') ? (
                      <div className="text-xs"><Link href={`/assurance/alerts?tab=alerts&alert=${encodeURIComponent(it.sample_log_id.slice(6))}`} className="text-primary hover:underline" data-testid="auto-item-alert">{it.object}</Link></div>
                    ) : (
                      <div className="text-xs text-muted">{[it.database, it.object].filter(Boolean).join(' / ')}</div>
                    )}
                  </td>
                  <td className="px-2 py-1.5">{it.class}<div className="flex gap-2 text-xs text-muted"><span>{it.ops}</span><span className="tabular-nums">×{fmtNum(it.count)}</span></div></td>
                  <td className="px-2 py-1.5 whitespace-nowrap text-muted" title={`${fmtTime(it.first_at)} – ${fmtTime(it.last_at)}`}>{fmtRelative(it.last_at)}</td>
                  <td className="px-2 py-1.5 font-mono text-xs">{it.change_key || '—'}</td>
                  <td className="px-2 py-1.5 text-xs">
                    {it.ticket_id ? (
                      <>
                        <Link href={`/assurance/tickets?id=${encodeURIComponent(it.ticket_id)}`} className="font-mono font-medium text-primary hover:underline">{it.ticket_id}</Link>
                        {rr ? <div className={rr.found ? 'text-success' : 'text-warning'} data-testid="auto-item-reply">{t(rr.found ? 'automation.reply.found' : 'automation.reply.notFound', { key: rr.key })}</div> : null}
                      </>
                    ) : <span className="text-muted">—</span>}
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      )}
    </Modal>
  );
}
