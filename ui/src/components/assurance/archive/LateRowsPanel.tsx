// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Late rows of the immutable archive: why the export waits, completion/sealing errors and the PERMANENT records ("N late rows locked at T
// by X"). Rows outside the lateness window or of a sealed day are an open violation; they are locked only after an administrator confirms
// ("complete the archive with these N rows"). The other way is "seal without these rows": the rows are NOT taken into the archive of
// record, they are kept in a locked quarantine, the violation stays on record and only an administrator downloads the quarantine. Both
// dialogs show the row count, the event day and the block; the confirmation pins the row SET (its digest), not just the count.

import React, { useState } from 'react';
import { Download, Undo2 } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useToast } from '@/components/ui/Toast';
import { Card, CardHeader } from '@/components/ui/Card';
import DataTable from '@/components/ui/DataTable';
import InfoHint from '@/components/ui/InfoHint';
import { Kpi, KpiRow } from '@/components/ui/Kpi';
import MetaList from '@/components/ui/MetaList';
import Notice from '@/components/ui/Notice';
import RowActions, { type RowAction } from '@/components/ui/RowActions';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import StatusBadge, { type BadgeTone } from '@/components/ui/StatusBadge';
import { Btn, ErrorBox, Modal, Textarea, apiCallRaw, fmtNum, fmtTime } from '../shared';
import { COLD_BASE, dayLabel, isZeroTime, type ColdDiffSample, type ColdLateException, type ColdLateIssue, type ColdLateRecord, type ColdTierStatus, type ColdViolation } from './types';

/** Confirmation scope of a violation: a day violation is completed as a day, a block violation as a block. */
export function completeScope(v: ColdViolation): { scope: 'day' | 'block'; day: string; blockStart: string; kind: string } {
  if (v.kind === 'day') return { scope: 'day', day: v.block_start.slice(0, 10).replace(/-/g, ''), blockStart: '', kind: '' };
  return { scope: 'block', day: '', blockStart: v.block_start, kind: v.kind };
}

/** Plural pick: `<key>One` for 1, `<key>` otherwise (English "1 row" / "N rows"; Turkish keeps both keys with the same rule). */
export const pluralKey = (key: string, n: number) => (n === 1 ? `${key}One` : key);

/** Record mode label key (translated). */
export const lateModeKey = (m: string) => `assurance.coldtier.late.mode.${m === 'acknowledged' || m === 'earlier_build' ? m : 'auto'}`;

const MODE_TONE: Record<string, BadgeTone> = { acknowledged: 'info', earlier_build: 'warn', auto: 'neutral' };

/** Who locked: the system and an earlier build are translated, an administrator's user name is shown as is. */
function useLockedBy() {
  const { t } = useI18n();
  return (by: string) => (by === 'system' ? t('assurance.coldtier.late.bySystem') : by === 'earlier build' ? t('assurance.coldtier.late.byEarlier') : by);
}

/** Event days of the rows: the violation's `days` (a day violation: its own day); otherwise the day of the block. */
export function eventDays(v: ColdViolation): string[] {
  const sc = completeScope(v);
  if (sc.scope === 'day') return [sc.day];
  if (v.days && v.days.length > 0) return v.days;
  return [v.block_start.slice(0, 10).replace(/-/g, '')];
}

/** Sample rows: a new row or a newer version of an already archived row. */
function SampleRows({ samples }: { samples: ColdDiffSample[] }) {
  const { t } = useI18n();
  const shown = samples.filter((s) => s.change === 'extra').slice(0, 5);
  if (shown.length === 0) return null;
  return (
    <div data-testid="coldtier-late-dialog-samples">
      <p className="mb-1 text-xs text-muted">{t('assurance.coldtier.late.dialog.samples')}</p>
      <ul className="space-y-0.5 text-xs">
        {shown.map((s) => (
          <li key={s.log_id} className="flex flex-wrap items-center gap-x-2" data-testid="coldtier-late-dialog-sample">
            <span className="font-mono text-foreground">{s.log_id.slice(0, 8)}</span>
            <span className="font-mono text-muted">{s.current?.sql_timestamp ?? ''}</span>
            <StatusBadge tone={s.newer_version ? 'warn' : 'info'} label={t(s.newer_version ? 'assurance.coldtier.late.dialog.newerVersion' : 'assurance.coldtier.late.dialog.newRow')} />
          </li>
        ))}
      </ul>
      {shown.some((s) => s.newer_version) && (
        <Notice tone="warn" size="xs" role="status" className="mt-1" testId="coldtier-late-dialog-newer">
          {t('assurance.coldtier.late.dialog.newerWarning')}
        </Notice>
      )}
    </div>
  );
}

/** Shared facts: row count, event day, block, samples. */
function ViolationFacts({ v }: { v: ColdViolation }) {
  const { t } = useI18n();
  const sc = completeScope(v);
  return (
    <>
      <MetaList
        layout="grid"
        items={[
          { label: t('assurance.coldtier.late.dialog.rows'), value: <span className="font-medium">{fmtNum(v.extra)}</span>, testId: 'coldtier-late-dialog-rows' },
          { label: t('assurance.coldtier.late.dialog.day'), value: <span className="font-mono">{eventDays(v).map((d) => dayLabel(d)).join(', ')}</span>, testId: 'coldtier-late-dialog-day' },
          {
            label: t('assurance.coldtier.late.dialog.block'),
            value: <span className="font-mono">{sc.scope === 'block' ? `${fmtTime(v.block_start)} (${t(`assurance.coldtier.kind.${v.kind === 'fin' ? 'fin' : 'blk'}`)})` : t('assurance.coldtier.late.dialog.allBlocks')}</span>,
            testId: 'coldtier-late-dialog-block',
          },
        ]}
      />
      <SampleRows samples={v.samples ?? []} />
    </>
  );
}

/** Confirmation dialog: N rows, event day, block, samples and a mandatory note. Confirming writes the request (with the set's digest); a background round locks the rows. */
export function LateCompleteDialog({ v, canClose, onClose, onDone }: { v: ColdViolation; canClose: boolean; onClose: () => void; onDone: () => void }) {
  const { t } = useI18n();
  const toast = useToast();
  const [note, setNote] = useState('');
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  const sc = completeScope(v);
  const submit = async () => {
    setBusy(true);
    setErr('');
    const r = await apiCallRaw('POST', `${COLD_BASE}/late/complete`, {
      scope: sc.scope,
      day: sc.day,
      block_start: sc.blockStart,
      kind: sc.kind,
      expected_rows: v.extra,
      expected_digest: v.digest ?? '',
      note: note.trim(),
    });
    setBusy(false);
    if (!r.ok) {
      setErr(r.json?.detail || r.json?.error || t('assurance.coldtier.late.httpError', { s: r.status }));
      return;
    }
    toast(t('assurance.coldtier.late.dialog.queued'), 'success');
    onDone();
  };
  return (
    <Modal
      open
      onClose={onClose}
      title={t(pluralKey('assurance.coldtier.late.dialog.title', v.extra), { n: fmtNum(v.extra) })}
      footer={
        <>
          <Btn variant="ghost" onClick={onClose} testId="coldtier-late-cancel">{t('assurance.common.cancel')}</Btn>
          <Btn variant="primary" loading={busy} disabled={!canClose || !note.trim()} onClick={() => void submit()} testId="coldtier-late-confirm">
            {t(pluralKey('assurance.coldtier.late.dialog.confirm', v.extra), { n: fmtNum(v.extra) })}
          </Btn>
        </>
      }
    >
      <div data-testid="coldtier-late-dialog" className="space-y-3 text-sm">
        {err && <ErrorBox error={err} />}
        <ViolationFacts v={v} />
        <Notice tone="danger" size="xs" role="alert" testId="coldtier-late-dialog-warning">{t('assurance.coldtier.late.dialog.warning')}</Notice>
        <label className="block text-xs text-muted">
          {t('assurance.coldtier.late.dialog.note')}
          <Textarea value={note} onChange={setNote} rows={3} placeholder={t('assurance.coldtier.late.dialog.notePh')} />
        </label>
      </div>
    </Modal>
  );
}

/** "Seal without these rows": the rows are NOT taken into the archive of record, they are kept in a locked quarantine (never lost); the violation stays on record. Note and an explicit confirmation (checkbox) are mandatory. */
export function LateAcceptDialog({ v, canClose, onClose, onDone }: { v: ColdViolation; canClose: boolean; onClose: () => void; onDone: () => void }) {
  const { t } = useI18n();
  const toast = useToast();
  const [note, setNote] = useState('');
  const [sure, setSure] = useState(false);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  const sc = completeScope(v);
  const submit = async () => {
    setBusy(true);
    setErr('');
    const r = await apiCallRaw('POST', `${COLD_BASE}/late/accept`, {
      scope: sc.scope,
      day: sc.day,
      block_start: sc.blockStart,
      kind: sc.kind,
      expected_rows: v.extra,
      expected_digest: v.digest ?? '',
      note: note.trim(),
      confirm: true,
    });
    setBusy(false);
    if (!r.ok) {
      setErr(r.json?.detail || r.json?.error || t('assurance.coldtier.late.httpError', { s: r.status }));
      return;
    }
    toast(t('assurance.coldtier.late.accept.queued'), 'success');
    onDone();
  };
  return (
    <Modal
      open
      onClose={onClose}
      title={t(pluralKey('assurance.coldtier.late.accept.title', v.extra), { n: fmtNum(v.extra) })}
      footer={
        <>
          <Btn variant="ghost" onClick={onClose} testId="coldtier-accept-cancel">{t('assurance.common.cancel')}</Btn>
          <Btn variant="danger" loading={busy} disabled={!canClose || !note.trim() || !sure} onClick={() => void submit()} testId="coldtier-accept-confirm">
            {t(pluralKey('assurance.coldtier.late.accept.confirm', v.extra), { n: fmtNum(v.extra) })}
          </Btn>
        </>
      }
    >
      <div data-testid="coldtier-accept-dialog" className="space-y-3 text-sm">
        {err && <ErrorBox error={err} />}
        <ViolationFacts v={v} />
        <Notice tone="danger" size="xs" role="alert" testId="coldtier-accept-warning">{t('assurance.coldtier.late.accept.warning')}</Notice>
        <label className="block text-xs text-muted">
          {t('assurance.coldtier.late.accept.note')}
          <Textarea value={note} onChange={setNote} rows={3} placeholder={t('assurance.coldtier.late.accept.notePh')} />
        </label>
        <label className="flex cursor-pointer items-start gap-2 text-xs text-foreground">
          <input type="checkbox" checked={sure} onChange={(e) => setSure(e.target.checked)} data-testid="coldtier-accept-sure" className="mt-0.5" />
          <span>{t('assurance.coldtier.late.accept.sure')}</span>
        </label>
      </div>
    </Modal>
  );
}

/** State of a decision: only a sealed decision (record and quarantine locked) is VALID; a pending/refused/old decision excludes no row. */
export const exceptionStateKey = (x: ColdLateException) => `assurance.coldtier.late.exceptionState.${x.superseded ? 'superseded' : x.state === 'sealed' || x.state === 'pending' || x.state === 'refused' || x.state === 'withdrawn' ? x.state : 'legacy'}`;

/** Withdraw a pending (or invalid) decision: the note is mandatory; admin only (the server also accepts only an admin). */
function WithdrawDialog({ x, onClose, onDone }: { x: ColdLateException; onClose: () => void; onDone: () => void }) {
  const { t } = useI18n();
  const toast = useToast();
  const [note, setNote] = useState('');
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  const submit = async () => {
    setBusy(true);
    setErr('');
    const r = await apiCallRaw('POST', `${COLD_BASE}/late/exceptions/${x.id}/withdraw`, { note: note.trim(), confirm: true });
    setBusy(false);
    if (!r.ok) {
      setErr(r.json?.detail || r.json?.error || t('assurance.coldtier.late.httpError', { s: r.status }));
      return;
    }
    toast(t('assurance.coldtier.late.withdraw.done'), 'success');
    onDone();
  };
  return (
    <Modal
      open
      onClose={onClose}
      title={t('assurance.coldtier.late.withdraw.title', { id: String(x.id) })}
      footer={
        <>
          <Btn variant="ghost" onClick={onClose} testId="coldtier-withdraw-cancel">{t('assurance.common.cancel')}</Btn>
          <Btn variant="danger" loading={busy} disabled={!note.trim()} onClick={() => void submit()} testId="coldtier-withdraw-confirm">{t('assurance.coldtier.late.withdraw.confirm')}</Btn>
        </>
      }
    >
      <div className="space-y-3" data-testid="coldtier-withdraw-dialog">
        <Notice tone="warn" size="xs" role="alert" testId="coldtier-withdraw-warning">{t('assurance.coldtier.late.withdraw.warning')}</Notice>
        <label className="block text-xs text-muted">
          {t('assurance.coldtier.late.withdraw.note')}
          <Textarea value={note} onChange={setNote} rows={3} placeholder={t('assurance.coldtier.late.withdraw.notePh')} />
        </label>
        {err && <ErrorBox error={err} />}
      </div>
    </Modal>
  );
}

const exceptionTone = (x: ColdLateException): BadgeTone => (x.sealed && !x.superseded ? 'warn' : x.superseded ? 'info' : x.state === 'withdrawn' ? 'neutral' : 'danger');
const scopeKey = (scope: string) => `assurance.coldtier.late.scope.${scope === 'day' ? 'day' : scope === 'decision' ? 'decision' : 'block'}`;
const issueId = (i: ColdLateIssue) => (i.scope === 'day' ? dayLabel(i.id) : i.scope === 'decision' ? i.id : i.id.slice(0, 16));

type Section = 'conflicts' | 'errors' | 'holds' | 'decisions' | 'records';

/** Late rows card: shown only when there is something to report (a hold, errors, waiting decisions, permanent records, kept-out rows). */
export default function LateRowsPanel({ st, isAdmin = false, onChanged }: { st: ColdTierStatus; isAdmin?: boolean; onChanged?: () => void }) {
  const { t, locale } = useI18n();
  const by = useLockedBy();
  const [section, setSection] = useState<Section | null>(null);
  const [withdrawing, setWithdrawing] = useState<ColdLateException | null>(null);
  const late = st.late;
  if (!late) return null;
  const en = locale === 'en';
  const errors = (late.issues || []).filter((i: ColdLateIssue) => !i.hold);
  const holds = (late.issues || []).filter((i: ColdLateIssue) => i.hold);
  const recent = late.recent || [];
  const exceptions = late.exceptions || [];
  const conflicts = late.catalog_conflicts || [];
  if (!late.hold && errors.length === 0 && holds.length === 0 && late.awaiting_ack === 0 && late.pending_acks === 0 && recent.length === 0 && exceptions.length === 0 && conflicts.length === 0) return null;
  const msg = (i: ColdLateIssue) => (en ? i.message_en || i.message : i.message);
  const sizes: Record<Section, number> = { conflicts: conflicts.length, errors: errors.length, holds: holds.length, decisions: exceptions.length, records: recent.length };
  const order: Section[] = ['conflicts', 'errors', 'holds', 'decisions', 'records'];
  const shownSection: Section | undefined = section && sizes[section] > 0 ? section : order.find((s) => sizes[s] > 0);
  const keptRows = late.exception_rows ?? 0;
  const invalidRows = late.pending_exception_rows ?? 0;

  // Record note: an earlier build's automatic lock carries an English migration note, shown translated (admin notes are shown as written).
  const recordNote = (r: ColdLateRecord) => (r.mode === 'earlier_build' && r.locked_by === 'earlier build' ? t('assurance.coldtier.late.earlierNote') : r.note);

  const decisionActions = (x: ColdLateException): RowAction[] => {
    const files = x.files || [];
    const items: RowAction[] = [];
    if (isAdmin && x.withdrawable) items.push({ id: 'withdraw', label: t('assurance.coldtier.late.withdraw.button'), icon: Undo2, onSelect: () => setWithdrawing(x), testId: 'coldtier-late-exception-withdraw' });
    if (isAdmin && x.sealed) {
      for (const f of files) {
        items.push({
          id: `download-${f.part}`,
          label: files.length > 1 ? t('assurance.coldtier.late.downloadPart', { p: String(f.part) }) : t('assurance.coldtier.late.downloadRows'),
          title: t(files.length > 1 ? 'assurance.coldtier.late.exceptionDownloadPart' : 'assurance.coldtier.late.exceptionDownload', { p: String(f.part), n: fmtNum(f.rows) }),
          icon: Download,
          href: `${COLD_BASE}/late/exceptions/${x.id}/rows?part=${f.part}`,
          download: true,
          testId: 'coldtier-late-exception-download',
        });
      }
    }
    return items;
  };

  return (
    <Card testId="coldtier-late">
      <CardHeader title={t('assurance.coldtier.late.title')} info={t('assurance.coldtier.late.info', { h: Math.round((late.window_minutes || 0) / 60) })} />
      <div className="space-y-3 p-3">
        {late.hold && (
          <Notice tone="warn" size="xs" testId="coldtier-late-hold">
            <span className="flex flex-wrap items-center gap-x-3 gap-y-1">
              <StatusBadge tone="warn" label={t('assurance.coldtier.late.hold')} />
              <span>{en ? late.hold.reason_en || late.hold.reason : late.hold.reason}</span>
              <MetaList
                items={[
                  { label: t('assurance.coldtier.late.colScope'), value: en ? late.hold.scope_en || late.hold.scope : late.hold.scope },
                  { label: t('assurance.coldtier.late.colBlock'), value: fmtTime(late.hold.block) },
                ]}
              />
            </span>
          </Notice>
        )}
        <KpiRow className="grid-cols-2 md:grid-cols-5">
          <Kpi
            compact
            label={t('assurance.coldtier.late.kpiAwaiting')}
            value={fmtNum(late.awaiting_ack)}
            tone={late.awaiting_ack > 0 ? 'danger' : 'default'}
            title={late.awaiting_ack > 0 ? t(pluralKey('assurance.coldtier.late.awaiting', late.awaiting_ack), { n: fmtNum(late.awaiting_ack) }) : undefined}
            onClick={late.awaiting_ack > 0 ? () => document.getElementById('coldtier-violations-card')?.scrollIntoView({ behavior: 'smooth', block: 'start' }) : undefined}
            testId="coldtier-late-awaiting"
          />
          <Kpi
            compact
            label={t('assurance.coldtier.late.kpiQueued')}
            value={fmtNum(late.pending_acks)}
            hint={late.pending_acks > 0 ? t(pluralKey('assurance.coldtier.late.pending', late.pending_acks), { n: fmtNum(late.pending_acks) }) : undefined}
            testId="coldtier-late-pending"
          />
          <Kpi
            compact
            label={t('assurance.coldtier.late.kpiKeptOut')}
            value={fmtNum(keptRows)}
            sub={t('assurance.coldtier.late.kpiDecisions', { n: fmtNum(late.exceptions_total ?? exceptions.length) })}
            title={t(pluralKey('assurance.coldtier.late.exceptionsTotal', keptRows), { n: fmtNum(keptRows), files: fmtNum(late.exceptions_total ?? exceptions.length) })}
            onClick={exceptions.length > 0 ? () => setSection('decisions') : undefined}
            active={shownSection === 'decisions'}
            testId="coldtier-late-exceptions-total"
          />
          <Kpi
            compact
            label={t('assurance.coldtier.late.kpiInvalid')}
            value={fmtNum(invalidRows)}
            tone={(late.pending_exceptions ?? 0) > 0 ? 'danger' : 'default'}
            sub={t('assurance.coldtier.late.kpiDecisions', { n: fmtNum(late.pending_exceptions ?? 0) })}
            hint={(late.pending_exceptions ?? 0) > 0 ? t(pluralKey('assurance.coldtier.late.exceptionsPending', invalidRows), { n: fmtNum(invalidRows), d: fmtNum(late.pending_exceptions ?? 0) }) : undefined}
            testId="coldtier-late-exceptions-pending"
          />
          <Kpi
            compact
            label={t('assurance.coldtier.late.kpiLocked')}
            value={fmtNum(late.rows_total)}
            sub={t('assurance.coldtier.late.kpiFiles', { n: fmtNum(late.records_total) })}
            title={t(pluralKey('assurance.coldtier.late.total', late.rows_total), { n: fmtNum(late.rows_total), files: fmtNum(late.records_total) })}
            onClick={recent.length > 0 ? () => setSection('records') : undefined}
            active={shownSection === 'records'}
            testId="coldtier-late-total"
          />
        </KpiRow>
        {shownSection && (
          <SegmentedFilter
            label={t('assurance.coldtier.late.title')}
            value={shownSection}
            onChange={(id) => setSection(id as Section)}
            testId="coldtier-late-sections"
            options={order.map((s) => ({ id: s, label: t(`assurance.coldtier.late.section.${s}`), count: sizes[s], hidden: sizes[s] === 0 }))}
          />
        )}
        {shownSection === 'conflicts' && (
          <DataTable
            testId="coldtier-late-conflicts"
            dense
            rows={conflicts}
            rowKey={(c) => c.exception_id}
            columns={[
              {
                key: 'state',
                header: t('assurance.coldtier.late.colState'),
                render: (c) => (
                  <span className="inline-flex items-center gap-1">
                    <StatusBadge tone="danger" label={t('assurance.coldtier.late.conflictTitle')} />
                    <InfoHint text={t('assurance.coldtier.late.conflict', { id: String(c.exception_id), store: c.store_digest, pg: c.pg_digest })} />
                  </span>
                ),
              },
              { key: 'id', header: t('assurance.coldtier.late.colDecision'), render: (c) => <span className="font-mono">#{c.exception_id}</span> },
              { key: 'store', header: t('assurance.coldtier.late.colStoreDigest'), render: (c) => <span className="font-mono text-xs break-all">{c.store_digest}</span> },
              { key: 'pg', header: t('assurance.coldtier.late.colPgDigest'), render: (c) => <span className="font-mono text-xs break-all">{c.pg_digest}</span> },
              { key: 'at', header: t('assurance.coldtier.late.colAt'), render: (c) => <span className="whitespace-nowrap">{isZeroTime(c.detected_at) ? '—' : fmtTime(c.detected_at)}</span> },
            ]}
          />
        )}
        {shownSection === 'errors' && (
          <DataTable
            testId="coldtier-late-errors"
            dense
            rows={errors}
            rowKey={(i) => `${i.scope}|${i.id}`}
            columns={[
              { key: 'scope', header: t('assurance.coldtier.late.colScope'), render: (i) => <StatusBadge tone="danger" label={t(scopeKey(i.scope))} /> },
              { key: 'id', header: t('assurance.coldtier.late.colId'), render: (i) => <span className="font-mono">{issueId(i)}</span> },
              { key: 'msg', header: t('assurance.coldtier.late.colMessage'), render: (i) => <span className="break-words" data-testid="coldtier-late-error-text">{msg(i)}</span> },
              { key: 'tried', header: t('assurance.coldtier.late.colTried'), render: (i) => <span className="whitespace-nowrap text-muted">{isZeroTime(i.tried_at) ? '—' : fmtTime(i.tried_at)}</span> },
            ]}
          />
        )}
        {shownSection === 'holds' && (
          <DataTable
            testId="coldtier-late-holds"
            dense
            rows={holds}
            rowKey={(i) => `${i.scope}|${i.id}`}
            columns={[
              { key: 'scope', header: t('assurance.coldtier.late.colScope'), render: (i) => <StatusBadge tone="warn" label={t(scopeKey(i.scope === 'day' ? 'day' : 'block'))} /> },
              { key: 'id', header: t('assurance.coldtier.late.colId'), render: (i) => <span className="font-mono">{issueId(i)}</span> },
              { key: 'msg', header: t('assurance.coldtier.late.colMessage'), render: (i) => <span className="break-words text-muted">{msg(i)}</span> },
            ]}
          />
        )}
        {shownSection === 'decisions' && (
          <div className="space-y-1">
            <DataTable<ColdLateException>
              testId="coldtier-late-exceptions"
              rowTestId="coldtier-late-exception"
              dense
              rows={exceptions}
              rowKey={(x) => x.id}
              groupBy={{ key: (x) => `${x.scope ?? 'day'}|${x.scope === 'block' ? x.block_start : x.day}` }}
              rowActions={(x) => {
                const items = decisionActions(x);
                return items.length > 0 ? <RowActions items={items} menuLabel={t('assurance.coldtier.late.colDecision')} /> : null;
              }}
              columns={[
                { key: 'id', header: t('assurance.coldtier.late.colDecision'), render: (x) => <span className="font-mono">#{x.id}</span> },
                {
                  key: 'scope',
                  header: t('assurance.coldtier.late.colScope'),
                  render: (x) => (
                    <span className="block leading-tight">
                      <span className="whitespace-nowrap">{x.scope === 'block' ? fmtTime(x.block_start ?? '') : dayLabel(x.day)}</span>
                      <span className="block text-xs text-muted">{t(scopeKey(x.scope === 'block' ? 'block' : 'day'))}</span>
                    </span>
                  ),
                },
                { key: 'rows', header: t('assurance.coldtier.late.colRows'), render: (x) => <span className="tabular-nums">{fmtNum(x.rows)}</span> },
                {
                  key: 'by',
                  header: t('assurance.coldtier.late.colBy'),
                  render: (x) => (
                    <span className="block leading-tight" title={t(pluralKey(x.scope === 'block' ? 'assurance.coldtier.late.exceptionBlock' : 'assurance.coldtier.late.exception', x.rows), { n: fmtNum(x.rows), day: dayLabel(x.day), block: fmtTime(x.block_start ?? ''), by: x.decided_by, at: fmtTime(x.decided_at) })}>
                      <span>{x.decided_by}</span>
                      <span className="block whitespace-nowrap text-xs text-muted">{fmtTime(x.decided_at)}</span>
                    </span>
                  ),
                },
                {
                  key: 'state',
                  header: t('assurance.coldtier.late.colState'),
                  render: (x) => (
                    <span data-testid="coldtier-late-exception-state" className="inline-flex items-center gap-1 whitespace-nowrap">
                      <StatusBadge tone={exceptionTone(x)} label={t(exceptionStateKey(x).replace('.exceptionState.', '.exceptionStateShort.'))} />
                      <InfoHint text={t(exceptionStateKey(x))} />
                    </span>
                  ),
                },
                {
                  key: 'note',
                  header: t('assurance.coldtier.late.colNote'),
                  render: (x) => {
                    const err = en ? x.error_en || x.error : x.error;
                    return (
                      <span className="block max-w-[360px] space-y-0.5 text-xs">
                        {x.note && <span className="block break-words text-foreground">{x.note}</span>}
                        {err && !x.sealed && (
                          <Notice tone="danger" size="xs" testId="coldtier-late-exception-error">
                            {err}
                          </Notice>
                        )}
                        {x.state === 'pending' && x.retry_after && !isZeroTime(x.retry_after) && (
                          <span className="block text-muted" data-testid="coldtier-late-exception-retry">{t('assurance.coldtier.late.retryAfter', { at: fmtTime(x.retry_after) })}</span>
                        )}
                        {x.state === 'withdrawn' && x.withdrawn_by && (
                          <span className="block break-words text-muted" data-testid="coldtier-late-exception-withdrawn">
                            {t('assurance.coldtier.late.withdrawnBy', { by: x.withdrawn_by, at: fmtTime(x.withdrawn_at ?? '') })}
                            {x.withdrawn_note ? `: ${x.withdrawn_note}` : ''}
                          </span>
                        )}
                      </span>
                    );
                  },
                },
              ]}
            />
            {(late.exceptions_more ?? 0) > 0 && <p className="px-2 text-xs text-muted" data-testid="coldtier-late-exceptions-more">{t('assurance.coldtier.late.exceptionsMore', { n: fmtNum(late.exceptions_more ?? 0) })}</p>}
          </div>
        )}
        {shownSection === 'records' && (
          <DataTable<ColdLateRecord>
            testId="coldtier-late-records"
            rowTestId="coldtier-late-record"
            dense
            rows={recent}
            rowKey={(r) => r.id}
            groupBy={{ key: (r) => `${r.mode}|${r.locked_by}` }}
            columns={[
              { key: 'rows', header: t('assurance.coldtier.late.colRows'), render: (r) => <span className="tabular-nums font-medium" data-testid="coldtier-late-record-text">{fmtNum(r.rows)}</span> },
              {
                key: 'locked',
                header: t('assurance.coldtier.late.colLocked'),
                render: (r) => (
                  <span className="block leading-tight">
                    <span className="whitespace-nowrap">{isZeroTime(r.locked_at) ? '—' : fmtTime(r.locked_at)}</span>
                    <span className="block text-xs text-muted">{by(r.locked_by)}</span>
                  </span>
                ),
              },
              { key: 'mode', header: t('assurance.coldtier.late.colMode'), render: (r) => <StatusBadge tone={MODE_TONE[r.mode] ?? 'neutral'} label={t(lateModeKey(r.mode))} /> },
              { key: 'days', header: t('assurance.coldtier.late.colDays'), render: (r) => <span className="font-mono text-xs">{(r.days || []).map((d) => dayLabel(d)).join(', ')}</span> },
              {
                key: 'block',
                header: t('assurance.coldtier.late.colBlock'),
                render: (r) => (
                  <span className="block leading-tight">
                    <span className="whitespace-nowrap">{fmtTime(r.block_start)}</span>
                    <span className="block text-xs text-muted">{t(`assurance.coldtier.kind.${r.kind === 'fin' ? 'fin' : 'blk'}`)}</span>
                  </span>
                ),
              },
              {
                key: 'note',
                header: t('assurance.coldtier.late.colNote'),
                render: (r) => {
                  const note = recordNote(r);
                  return note ? <span className="block max-w-[360px] break-words text-xs text-muted" data-testid="coldtier-late-record-note">{note}</span> : '—';
                },
              },
            ]}
          />
        )}
      </div>
      {withdrawing && (
        <WithdrawDialog
          x={withdrawing}
          onClose={() => setWithdrawing(null)}
          onDone={() => {
            setWithdrawing(null);
            onChanged?.();
          }}
        />
      )}
    </Card>
  );
}
