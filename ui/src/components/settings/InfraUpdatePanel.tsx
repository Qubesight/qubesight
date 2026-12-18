// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// "Update infrastructure" (2.0.141, docs/plans/INFRA_UPGRADE_MECHANISM.md): the one place where an administrator of an installation updated from 2.0.140
// brings every infrastructure service to the state this release ships. Two places show it: Patch Management (a single server, scope "single") and System
// and cluster -> Cluster -> Access (a cluster, scope "cluster"); the API is the same (/api/v1/admin/infra-update) and answers for whichever shape the
// installation has. The list shows every service with what runs, the target, what the step costs (what is down, for how long, whether it can be undone)
// and the position in the order the engine runs them. Every service of this release is moved from here (a cluster: keepalived, Keeper, etcd, Patroni, Vector,
// Redpanda, MinIO, ClickHouse; a single server: Vector, Redpanda, the local MinIO (only when the "minio" profile is installed), ClickHouse, the assistant script); the "manual" and "pending" row kinds stay in the
// type so that a later release can list a service it does not move yet, and no row of this release uses them.
// The preview reads the servers; the run starts with the digest of the confirmed preview (plan_hash), the confirmations the preview asked for (one per
// irreversible step, per service) and the administrator's own password. Each service is its own checklist; the run stops at the first failure and a new
// start continues with what is still behind.

import React, { useState } from 'react';
import { useI18n } from '@/i18n';
import { Card } from '@/components/ui/Card';
import Notice from '@/components/ui/Notice';
import StatusBadge from '@/components/ui/StatusBadge';
import { Btn, Field, Modal, StatusIcon, TextInput, apiCall, fmtTime, useApi, type Status } from '@/components/assurance/shared';

interface Say { tr: string; en: string }
interface BlockV { node?: string; code: string; detail?: string; reason: string; reason_en?: string }
interface NodeV { name: string; running?: string; behind: boolean; state?: string }
interface Row {
  id: string; title: string; title_en: string; summary: string; summary_en: string;
  auto: 'auto' | 'manual' | 'pending'; present: boolean; known: boolean; running?: string; target?: string; behind: boolean; unfinished?: boolean; runnable: boolean; position?: number;
  why?: string; why_en?: string; down?: string; down_en?: string; duration?: string; duration_en?: string;
  reversible?: 'yes' | 'until_open' | 'no'; reverse?: string; reverse_en?: string; manual?: string; manual_en?: string;
  confirm?: string[]; image?: string; blocks?: BlockV[]; nodes?: NodeV[]; notes?: Say[];
  state: 'current' | 'behind' | 'unfinished' | 'blocked' | 'manual' | 'pending' | 'unknown';
}
interface Overview { mode: 'single' | 'cluster'; services: Row[]; order: string[]; behind: string[]; notice: { active: boolean; names: string[]; tr?: string; en?: string; actionable: boolean }; confirm: string[]; plan_hash?: string }
interface Preview extends Overview { selected: string[]; missing_confirm?: string[]; ok: boolean; backup?: Say }
interface Step { key: string; tr: string; en: string; state: 'pending' | 'running' | 'done' | 'failed' | 'skipped'; detail?: string; detail_en?: string }
interface SvcRun { id: string; state: 'pending' | 'running' | 'succeeded' | 'failed' | 'rolled_back' | 'skipped'; error?: string; error_en?: string; started_at?: string; finished_at?: string; outage_seconds?: number; steps: Step[] }
interface Run {
  state: 'running' | 'succeeded' | 'failed' | 'rolled_back' | 'interrupted'; operator?: string; by?: string; started_at: string; error?: string; error_en?: string;
  outage_seconds?: number; steps?: Step[]; services?: SvcRun[];
}
interface State { mode: 'single' | 'cluster'; available: boolean; overview?: Overview; run?: Run | null; job?: Run | null }

const stepStatus = (s: Step['state']): Status => (s === 'done' ? 'pass' : s === 'failed' ? 'fail' : s === 'running' ? 'warn' : 'info');
const rowTone = (s: Row['state']) => (s === 'current' ? 'ok' : (s === 'behind' || s === 'unfinished') ? 'warn' : s === 'blocked' ? 'danger' : 'neutral');
const svcTone = (s: SvcRun['state']) => (s === 'succeeded' ? 'ok' : s === 'running' ? 'running' : s === 'rolled_back' ? 'warn' : s === 'failed' ? 'danger' : 'neutral');
const confirmKey = (c: string) => c.replace(':', '_');

export default function InfraUpdatePanel({ scope, canEdit }: { scope: 'single' | 'cluster'; canEdit: boolean }) {
  const { t, locale } = useI18n();
  const [plan, setPlan] = useState<Preview | null>(null);
  const [picked, setPicked] = useState<string[] | null>(null); // null: every service that can run
  const [confirmed, setConfirmed] = useState<string[]>([]);
  const [pw, setPw] = useState('');
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  const [openRun, setOpenRun] = useState<string | null>(null);
  const { data, reload } = useApi<State>('/api/v1/admin/infra-update', 5000);
  const loc = (tr?: string, en?: string) => (locale === 'en' && en) || tr || '';

  const run = (data?.mode === 'cluster' ? data?.job : data?.run) || null;
  const running = run?.state === 'running';
  const failed = !!run && (run.state === 'failed' || run.state === 'interrupted' || run.state === 'rolled_back');
  const ov = data?.overview;
  if (!data || data.mode !== scope || !ov || ((ov.behind?.length || 0) === 0 && !ov.notice.active && !running && !failed)) return null;

  const rows = ov.services;
  const runnable = rows.filter((r) => r.runnable).map((r) => r.id);
  const selection = picked ?? runnable;
  const rowOf = (id: string) => rows.find((r) => r.id === id);

  const preview = async (services: string[], list: string[]) => {
    setBusy(true);
    setErr('');
    const r = await apiCall<Preview>('POST', '/api/v1/admin/infra-update/preview', { services, confirm: list }, 180000);
    setBusy(false);
    if (!r.ok || !r.data) return setErr(r.error);
    setPlan(r.data);
  };
  const open = async () => {
    setConfirmed([]);
    await preview(selection, []);
  };
  const toggleConfirm = (code: string, on: boolean) => {
    const next = on ? Array.from(new Set([...confirmed, code])) : confirmed.filter((c) => c !== code);
    setConfirmed(next);
    void preview(selection, next);
  };
  const toggleService = (id: string, on: boolean) => setPicked(on ? Array.from(new Set([...selection, id])) : selection.filter((s) => s !== id));
  const close = () => { setPlan(null); setPw(''); setErr(''); setConfirmed([]); };
  const start = async () => {
    if (!plan?.plan_hash) return;
    setBusy(true);
    setErr('');
    const r = await apiCall('POST', '/api/v1/admin/infra-update', { admin_password: pw, plan_hash: plan.plan_hash, services: plan.selected, confirm: confirmed }, 120000);
    setPw('');
    setBusy(false);
    if (!r.ok) return setErr(r.error);
    close();
    setPicked(null);
    void reload();
  };

  // What the selection needs: every confirmation of every selected service. They are the checkboxes of the dialog, so the "confirm" refusals are not errors.
  const needed = plan ? plan.selected.flatMap((id) => rowOf(id)?.confirm || []) : [];
  const allConfirmed = needed.every((c) => confirmed.includes(c));
  const canStart = !!plan?.plan_hash && pw !== '' && plan.ok && allConfirmed;
  const costLines = (r: Row) => (
    <ul className="mt-1 space-y-0.5 text-muted" data-testid={`infra-update-cost-${r.id}`}>
      {r.down && <li>{t('infraUpdate.cost.down')}: {loc(r.down, r.down_en)}</li>}
      {r.duration && <li>{t('infraUpdate.cost.duration')}: {loc(r.duration, r.duration_en)}</li>}
      {r.reversible && <li>{t(`infraUpdate.cost.reversible.${r.reversible}`)}{r.reverse ? ` — ${loc(r.reverse, r.reverse_en)}` : ''}</li>}
    </ul>
  );

  const svcRuns: SvcRun[] = run?.services || [];

  return (
    <Card
      variant="setting"
      heading={t('infraUpdate.title')}
      description={t(`infraUpdate.hintShort.${scope}`)}
      info={t('infraUpdate.hint')}
      testId={`infra-update-card-${scope}`}
      footer={canEdit && !running && runnable.length > 0 ? (
        <Btn onClick={open} loading={busy && !plan} disabled={selection.length === 0} testId={`infra-update-open-${scope}`}>{t('infraUpdate.open')}</Btn>
      ) : undefined}
    >
      <div className="space-y-3 text-xs" data-testid={`infra-update-panel-${scope}`}>
        {ov.notice.active && !running && <Notice tone="warn" size="xs" testId="infra-update-available">{loc(ov.notice.tr, ov.notice.en)}</Notice>}
        <ol className="divide-y divide-border rounded-md border border-border" data-testid="infra-update-services">
          {rows.map((r) => (
            <li key={r.id} className="p-3" data-testid={`infra-update-row-${r.id}`}>
              <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
                {canEdit && r.runnable && !running ? (
                  <input type="checkbox" checked={selection.includes(r.id)} onChange={(e) => toggleService(r.id, e.target.checked)} aria-label={loc(r.title, r.title_en)} data-testid={`infra-update-pick-${r.id}`} />
                ) : <span className="w-3.5" />}
                {r.position ? <StatusBadge tone="neutral" dot={false} size="sm" label={`${r.position}`} /> : null}
                <span className="font-medium">{loc(r.title, r.title_en)}</span>
                <StatusBadge tone={rowTone(r.state)} label={t(`infraUpdate.rowState.${r.state}`)} />
                {r.running && <span className="tabular-nums text-muted">{r.running}{r.target && r.behind ? ` → ${r.target}` : ''}</span>}
              </div>
              <p className="mt-1 text-muted">{loc(r.summary, r.summary_en)}</p>
              {r.behind && r.auto === 'auto' && costLines(r)}
              {r.behind && r.why && <p className="mt-1 text-muted">{t('infraUpdate.whyHere')}: {loc(r.why, r.why_en)}</p>}
              {r.nodes && r.nodes.length > 0 && (
                <ul className="mt-1 flex flex-wrap gap-x-3 text-muted">
                  {r.nodes.map((n) => <li key={n.name}>{n.name}: {n.running || '?'}{n.behind ? ` (${t('infraUpdate.rowState.behind')})` : ''}</li>)}
                </ul>
              )}
              {r.auto === 'manual' && r.behind && <Notice tone="info" size="xs" testId={`infra-update-manual-${r.id}`}>{loc(r.manual, r.manual_en)}</Notice>}
              {r.auto === 'pending' && <p className="mt-1 text-muted">{t('infraUpdate.pending')}</p>}
              {(r.blocks || []).filter((b) => b.code !== 'confirm').map((b, i) => <Notice key={i} tone="danger" size="xs">{loc(b.reason, b.reason_en)}</Notice>)}
              {r.unfinished && <Notice tone="warn" size="xs" testId={`infra-update-unfinished-${r.id}`}>{t('infraUpdate.unfinishedHint')}</Notice>}
              {(r.behind || r.unfinished) && (r.notes || []).map((n, i) => <Notice key={i} tone="info" size="xs">{loc(n.tr, n.en)}</Notice>)}
            </li>
          ))}
        </ol>
        {run && (
          <div className="space-y-2 rounded-md border border-border p-3" data-testid="infra-update-run">
            <div className="flex flex-wrap items-center gap-2">
              <span className="font-medium">{t('infraUpdate.runTitle')}</span>
              <StatusBadge tone={run.state === 'succeeded' ? 'ok' : running ? 'running' : run.state === 'rolled_back' ? 'warn' : 'danger'} label={t(`infraUpdate.state.${run.state}`)} />
              <span className="text-muted">{run.operator || run.by}</span>
              <span className="text-muted tabular-nums">{fmtTime(run.started_at)}</span>
              {run.state === 'succeeded' && !!run.outage_seconds && <span className="text-muted">{t('infraUpdate.outage', { s: run.outage_seconds })}</span>}
            </div>
            {svcRuns.length > 0 ? (
              <ul className="divide-y divide-border">
                {svcRuns.map((s) => {
                  const r = rowOf(s.id);
                  const expanded = openRun === s.id || s.state === 'running' || s.state === 'failed' || s.state === 'rolled_back';
                  return (
                    <li key={s.id} className="py-2" data-testid={`infra-update-run-${s.id}`}>
                      <div className="flex flex-wrap items-center gap-2">
                        <span className="font-medium">{r ? loc(r.title, r.title_en) : s.id}</span>
                        <StatusBadge tone={svcTone(s.state)} label={t(`infraUpdate.svcState.${s.state}`)} />
                        {!!s.outage_seconds && <span className="text-muted">{t('infraUpdate.outage', { s: s.outage_seconds })}</span>}
                        {!expanded && s.steps.length > 0 && (
                          <button type="button" className="text-primary hover:underline" onClick={() => setOpenRun(s.id)}>{t('infraUpdate.showSteps', { n: s.steps.length })}</button>
                        )}
                      </div>
                      {expanded && (
                        <ul className="mt-1 divide-y divide-border">
                          {s.steps.map((st) => (
                            <li key={st.key} className="py-1.5 flex gap-2">
                              <StatusIcon status={stepStatus(st.state)} className="w-4 h-4 mt-px shrink-0" />
                              <div className="min-w-0">
                                <p className={st.state === 'pending' || st.state === 'skipped' ? 'text-muted' : ''}>{loc(st.tr, st.en)}</p>
                                {st.detail && <p className={`text-xs break-words whitespace-pre-wrap ${st.state === 'failed' ? 'text-danger' : 'text-muted'}`}>{loc(st.detail, st.detail_en)}</p>}
                              </div>
                            </li>
                          ))}
                        </ul>
                      )}
                      {s.error && <Notice tone="danger" size="xs">{loc(s.error, s.error_en)}</Notice>}
                    </li>
                  );
                })}
              </ul>
            ) : (
              <ul className="divide-y divide-border">
                {(run.steps || []).map((s) => (
                  <li key={s.key} className="py-1.5 flex gap-2">
                    <StatusIcon status={stepStatus(s.state)} className="w-4 h-4 mt-px shrink-0" />
                    <div className="min-w-0">
                      <p className={s.state === 'pending' || s.state === 'skipped' ? 'text-muted' : ''}>{loc(s.tr, s.en)}</p>
                      {s.detail && <p className={`text-xs break-words whitespace-pre-wrap ${s.state === 'failed' ? 'text-danger' : 'text-muted'}`}>{loc(s.detail, s.detail_en)}</p>}
                    </div>
                  </li>
                ))}
              </ul>
            )}
            {run.error && <Notice tone="danger" size="xs">{loc(run.error, run.error_en)}</Notice>}
          </div>
        )}
        {running && <p className="text-muted">{t('infraUpdate.running')}</p>}
        {err && !plan && <Notice tone="danger" size="xs" role="alert" testId="infra-update-error">{err}</Notice>}
      </div>

      {plan && (
        <Modal open wide onClose={close} title={t('infraUpdate.open')}
          footer={
            <>
              <Btn onClick={close}>{t('assurance.common.cancel')}</Btn>
              {plan.ok && <Btn variant="primary" onClick={start} loading={busy} disabled={!canStart} testId="infra-update-apply">{t('infraUpdate.apply')}</Btn>}
            </>
          }
        >
          <div className="space-y-3 text-xs" data-testid="infra-update-preview">
            <p data-testid="infra-update-order">{t('infraUpdate.order', { order: plan.selected.map((id) => { const r = rowOf(id); return r ? loc(r.title, r.title_en) : id; }).join(' → ') })}</p>
            <ol className="space-y-3">
              {plan.selected.map((id, i) => {
                const r = rowOf(id);
                if (!r) return null;
                return (
                  <li key={id} className="rounded-md border border-border p-3" data-testid={`infra-update-plan-${id}`}>
                    <p className="font-medium">{i + 1}. {loc(r.title, r.title_en)} <span className="font-normal tabular-nums text-muted">{r.running}{r.target ? ` → ${r.target}` : ''}</span></p>
                    {r.image && <p className="text-muted">{t(`infraUpdate.image.${r.image}`)}</p>}
                    {costLines(r)}
                    {(r.notes || []).map((n, k) => <Notice key={k} tone="info" size="xs">{loc(n.tr, n.en)}</Notice>)}
                    {(r.confirm || []).map((c) => (
                      <label key={c} className="mt-1.5 flex items-start gap-2 font-medium">
                        <input type="checkbox" className="mt-0.5" checked={confirmed.includes(c)} onChange={(e) => toggleConfirm(c, e.target.checked)} data-testid={`infra-update-confirm-${confirmKey(c)}`} />
                        {t(`infraUpdate.confirm.${confirmKey(c)}`)}
                      </label>
                    ))}
                  </li>
                );
              })}
            </ol>
            {rows.flatMap((r) => (r.blocks || []).filter((b) => b.code !== 'confirm' && (plan.selected.includes(r.id) || b.code === 'not_behind' || b.code === 'not_automated')).map((b, i) => (
              <Notice key={`${r.id}-${i}`} tone="danger" size="xs">{loc(b.reason, b.reason_en)}</Notice>
            )))}
            {plan.backup && <Notice tone="warn" size="xs" testId="infra-update-backup">{loc(plan.backup.tr, plan.backup.en)}</Notice>}
            <Notice tone={plan.ok ? 'warn' : 'danger'} size="xs" testId="infra-update-result">{plan.ok ? t('infraUpdate.ready') : t('infraUpdate.blocked')}</Notice>
            {plan.ok && (
              <Field label={t('assurance.continuity.nodes.adminPassword')} hint={t('assurance.continuity.nodes.adminPasswordHint')}>
                <TextInput type="password" autoComplete="current-password" value={pw} onChange={(e) => setPw(e.target.value)} data-testid="infra-update-password" />
              </Field>
            )}
            {err && <Notice tone="danger" size="xs" role="alert">{err}</Notice>}
          </div>
        </Modal>
      )}
    </Card>
  );
}
