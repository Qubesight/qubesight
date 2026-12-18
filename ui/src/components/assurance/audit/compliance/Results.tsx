// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Result: summary + one control table per framework (requirement, evidence report link, events, exceptions, status). The table and the
// preview come from the same result JSON.

import React from 'react';
import { Download, ExternalLink, FileDown, RotateCcw, Settings2, StickyNote } from 'lucide-react';
import { useI18n } from '@/i18n';
import DataTable from '@/components/ui/DataTable';
import InfoHint from '@/components/ui/InfoHint';
import Notice from '@/components/ui/Notice';
import RowActions, { type RowAction } from '@/components/ui/RowActions';
import StatusBadge, { type BadgeTone } from '@/components/ui/StatusBadge';
import { fmtNum } from '../../shared';
import { Disclosure } from '../../Disclosure';
import { bundleFileHref, eventsHref, formatComplianceText, platformHref, reportHref, ticketsHref, type ComplianceStatus, type ControlResult, type FrameworkResult, type ResultDoc, type RunNote } from './types';
import { fmtDay } from '@/lib/format';

const TONE: Record<ComplianceStatus, BadgeTone> = { evidenced: 'ok', no_events: 'info', review: 'warn', not_evidenced: 'neutral', excluded: 'neutral' };

/** Actions on a result row: adjust (admin), reset, reviewer note and the evidence events download. */
export interface RowActionsCtx {
  runId: number;
  /** The run's evidence bundle is ready: the exception count links to its CSV. */
  bundleReady: boolean;
  isAdmin: boolean;
  notes: Record<string, RunNote>;
  onCustomize: (framework: string, c: ControlResult) => void;
  /** Whether the catalog holds an adjustment for this control (applied on the next run). */
  isCustomized: (framework: string, c: ControlResult) => boolean;
  onReset: (framework: string, c: ControlResult) => void;
  onNote: (framework: string, c: ControlResult) => void;
}

export function StatusPill({ status }: { status: ComplianceStatus }) {
  const { t } = useI18n();
  return <StatusBadge tone={TONE[status]} label={t(`compliance.statusShort.${status}`)} title={t(`compliance.status.${status}`)} />;
}

/** Summary of the run (assistant or rule based) behind a disclosure; partial counts and the assistant's note stay visible as notices. */
export function SummaryBlock({ doc }: { doc: ResultDoc }) {
  const { t } = useI18n();
  const s = doc.summary;
  const lang = doc.params?.lang || 'tr';
  return (
    <div className="space-y-1.5 text-xs" data-testid="compliance-summary">
      <Disclosure
        summary={
          <span className="inline-flex items-center gap-2">
            {t('compliance.summary.title')}
            <StatusBadge tone={s.source === 'ai' ? 'info' : 'neutral'} label={s.source === 'ai' ? t('compliance.summary.ai', { model: s.model || '' }) : t('compliance.summary.rule')} />
          </span>
        }
      >
        <p className="text-foreground">{formatComplianceText(s.text, lang)}</p>
        {s.findings && s.findings.length > 0 && (
          <ul className="list-disc space-y-0.5 pl-4 text-foreground">
            {s.findings.map((f, i) => (
              <li key={i}>{formatComplianceText(f, lang)}</li>
            ))}
          </ul>
        )}
      </Disclosure>
      {s.note && (
        <Notice tone="warn" size="xs" role="status" testId="compliance-summary-note">
          {s.note}
        </Notice>
      )}
      {doc.partial && (
        <Notice tone="warn" size="xs" role="status" testId="compliance-partial">
          {t('compliance.partial')}
        </Notice>
      )}
    </div>
  );
}

function appliedText(c: ControlResult, t: (k: string, p?: Record<string, string | number>) => string): string[] {
  const a = c.applied;
  if (!a) return [];
  const out: string[] = [];
  if (a.evidence_to) out.push(`${t('compliance.custom.evidence')}: ${a.evidence_from} → ${a.evidence_to}`);
  if (a.exception_to) out.push(`${t('compliance.custom.exception')}: ${a.exception_from || '—'} → ${a.exception_to}`);
  if (a.extra_filters?.length) out.push(`${t('compliance.custom.filters')}: ${a.extra_filters.map((f) => `${f.k} ${f.v}`).join('; ')}`);
  if (a.excluded) out.push(`${t('compliance.status.excluded')}: ${a.exclude_reason}`);
  if (a.status_set) out.push(`${t(`compliance.status.${a.computed_status || 'not_evidenced'}`)} → ${t(`compliance.status.${a.status_set}`)}: ${a.status_note}`);
  return out;
}

/** Derived per-row facts shared by the cells and the row actions. */
function facts(c: ControlResult) {
  const excluded = c.status === 'excluded';
  const manual = !!c.applied?.status_set;
  // A manual status still shows the computed numbers. An excluded control has none; a not-evidenced control shows events when it has some
  // (e.g. the approval check is not installed but changes are recorded) and never exceptions.
  const notEv = manual ? c.applied?.computed_status === 'not_evidenced' : c.status === 'not_evidenced';
  const none = excluded || (notEv && !c.events);
  return { excluded, notEv, none, key: c.key || c.id };
}

function DescCell({ c, doc, fw, act }: { c: ControlResult; doc: ResultDoc; fw: string; act: RowActionsCtx }) {
  const { t, locale } = useI18n();
  const en = locale === 'en';
  const { key } = facts(c);
  const note = en ? c.note?.en : c.note?.tr;
  const rn = act.notes[`${fw}|${key}`];
  const lines = appliedText(c, t);
  const why = c.err || note || '';
  const from = doc.params.from;
  const to = doc.params.to;
  return (
    <div className="min-w-[160px] space-y-1">
      <div className="flex flex-wrap items-center gap-1.5">
        <span className="text-foreground">{en ? c.title_en : c.title_tr}</span>
        {c.applied && <StatusBadge tone="info" label={t('compliance.badge.customized')} />}
      </div>
      {why &&
        (c.status === 'review' ? (
          <Notice tone="warn" size="xs" testId={`compliance-why-${key}`}>
            {formatComplianceText(why, en ? 'en' : 'tr')}
          </Notice>
        ) : (
          <div className="text-xs text-muted" data-testid={`compliance-why-${key}`}>
            {formatComplianceText(why, en ? 'en' : 'tr')}
          </div>
        ))}
      {c.follow_up && (c.follow_up.alerts > 0 || !!c.follow_up.tickets) && (
        <div className="flex flex-wrap items-center gap-x-3 gap-y-0.5 text-xs text-muted" data-testid={`compliance-followup-${key}`}>
          <span>{t('compliance.followup.line', { handled: fmtNum(c.follow_up.handled), alerts: fmtNum(c.follow_up.alerts) })}</span>
          {!!c.follow_up.tickets && (
            <a className="text-primary hover:underline" href={ticketsHref(from, to)} target="_blank" rel="noreferrer" title={t('compliance.followup.open')} data-testid={`compliance-tickets-${key}`}>
              {t('compliance.followup.tickets', { n: fmtNum(c.follow_up.tickets), replied: fmtNum(c.follow_up.replied || 0), closed: fmtNum(c.follow_up.closed || 0) })}
            </a>
          )}
          {!!c.follow_up.tickets && c.tickets_file && act.bundleReady && (
            <span className="inline-flex items-center gap-1">
              <a className="inline-flex items-center gap-1 text-primary hover:underline" href={bundleFileHref(act.runId, c.tickets_file)} download data-testid={`compliance-conversations-${key}`}>
                <Download className="h-3 w-3 shrink-0" aria-hidden />
                {t('compliance.followup.conv', { n: fmtNum(c.tickets_rows || 0) })}
              </a>
              <InfoHint text={c.tickets_truncated ? t('compliance.followup.convCut') : t('compliance.followup.convHint')} />
            </span>
          )}
        </div>
      )}
      {lines.map((l, i) => (
        <div key={i} className="text-xs text-muted" data-testid="compliance-applied">
          {l}
        </div>
      ))}
      {rn && (
        <div className="text-xs text-muted" data-testid="compliance-note-text">
          {rn.note} <span>({t('compliance.note.by', { name: rn.by, date: fmtDay(rn.at) })})</span>
        </div>
      )}
    </div>
  );
}

function ReportCell({ c, doc }: { c: ControlResult; doc: ResultDoc }) {
  const { t, locale } = useI18n();
  const report = locale === 'en' ? c.report_en || c.report_tr : c.report_tr;
  const from = doc.params.from;
  const to = doc.params.to;
  const cls = 'inline-flex min-w-[140px] max-w-[220px] items-center gap-1 text-primary hover:underline';
  if (c.link || c.platform) {
    return (
      <a className={cls} href={platformHref(c, from, to)} target="_blank" rel="noreferrer" title={t('compliance.report.openPlatform')} data-testid={`compliance-report-${c.id}`}>
        <span>{report}</span>
        <ExternalLink className="h-3 w-3 shrink-0" aria-hidden />
      </a>
    );
  }
  if (c.report_tr) {
    return (
      <a className={cls} href={reportHref(c.report_tr, c.report_params, from, to)} target="_blank" rel="noreferrer" title={t('compliance.report.open')} data-testid={`compliance-report-${c.id}`}>
        <span>{report}</span>
        <ExternalLink className="h-3 w-3 shrink-0" aria-hidden />
      </a>
    );
  }
  return <span className="text-muted">—</span>;
}

function ExceptionsCell({ c, doc, act }: { c: ControlResult; doc: ResultDoc; act: RowActionsCtx }) {
  const { t, locale } = useI18n();
  const { none, notEv, key } = facts(c);
  if (none || notEv) return <span className="text-muted">—</span>;
  if (c.exceptions > 0 && c.exception_file && act.bundleReady) {
    return (
      <a
        className="inline-flex items-center gap-1 font-semibold text-primary hover:underline"
        href={bundleFileHref(act.runId, c.exception_file)}
        download
        title={c.exception_truncated ? t('compliance.rows.cut', { rows: fmtNum(c.exception_rows || 0), total: fmtNum(c.exceptions) }) : t('compliance.rows.csv')}
        data-testid={`compliance-rows-${key}`}
      >
        <Download className="h-3 w-3 shrink-0" aria-hidden />
        {fmtNum(c.exceptions)}
        {c.exception_truncated && <span className="text-xs font-normal">*</span>}
      </a>
    );
  }
  if (c.exceptions > 0 && c.exception_report) {
    return (
      <a className="font-semibold text-primary hover:underline" href={reportHref(c.exception_report, c.exception_params, doc.params.from, doc.params.to)} target="_blank" rel="noreferrer" title={t('compliance.exception.open')}>
        {fmtNum(c.exceptions)}
      </a>
    );
  }
  if (c.exceptions > 0) return <StatusBadge tone="warn" label={fmtNum(c.exceptions)} title={(locale === 'en' ? c.exception_en : c.exception_tr) || undefined} />;
  return <span className="tabular-nums">{fmtNum(c.exceptions)}</span>;
}

function rowItems(c: ControlResult, fw: string, act: RowActionsCtx, t: (k: string) => string): RowAction[] {
  const { excluded, key } = facts(c);
  // Evidence events can be downloaded for a control with a report or record that is not excluded and whose result is not a row-less check (chain verification).
  const canEvents = act.runId > 0 && !excluded && !!c.report_tr && c.platform !== 'audit_integrity';
  const customized = act.isCustomized(fw, c) || !!c.applied;
  const items: Array<RowAction | false> = [
    canEvents && { id: 'events', label: t('compliance.events.one'), icon: FileDown, href: eventsHref(act.runId, fw, key), download: true, testId: `compliance-events-${key}` },
    { id: 'note', label: t('compliance.note.add'), icon: StickyNote, onSelect: () => act.onNote(fw, c), testId: `compliance-note-${key}` },
    act.isAdmin && customized && { id: 'reset', label: t('compliance.custom.resetRow'), icon: RotateCcw, onSelect: () => act.onReset(fw, c), testId: `compliance-reset-${key}` },
    act.isAdmin && { id: 'customize', label: t('compliance.custom.action'), icon: Settings2, onSelect: () => act.onCustomize(fw, c), testId: `compliance-customize-${key}` },
  ];
  return items.filter((x): x is RowAction => !!x);
}

/** Framework header: name, evidenced percent (ok from 80 %) and one count badge per non-empty status. */
function FrameworkHead({ f }: { f: FrameworkResult }) {
  const { t, locale } = useI18n();
  const counts: [ComplianceStatus, number][] = [
    ['evidenced', f.evidenced],
    ['no_events', f.no_events ?? 0],
    ['review', f.review],
    ['not_evidenced', f.not_evidenced],
    ['excluded', f.excluded ?? 0],
  ];
  return (
    <div className="flex flex-wrap items-center gap-2 px-2 py-1.5" data-testid={`compliance-fw-${f.id}`}>
      <span className="text-sm font-semibold text-foreground">{locale === 'en' ? f.name_en : f.name_tr}</span>
      <StatusBadge tone={f.percent >= 80 ? 'ok' : 'warn'} label={t('compliance.fw.percent', { pct: f.percent })} testId={`compliance-percent-${f.id}`} />
      {counts
        .filter(([, n]) => n > 0)
        .map(([s, n]) => (
          <StatusBadge key={s} tone={TONE[s]} label={`${t(`compliance.statusShort.${s}`)}: ${fmtNum(n)}`} />
        ))}
    </div>
  );
}

export function ControlTable({ doc, act }: { doc: ResultDoc; act: RowActionsCtx }) {
  const { t, locale } = useI18n();
  const en = locale === 'en';
  return (
    <div className="space-y-3 p-2" data-testid="compliance-table">
      {doc.frameworks.map((f) => (
        <section key={f.id} className="rounded-md border border-border">
          <FrameworkHead f={f} />
          <DataTable<ControlResult>
            dense
            rows={f.controls}
            rowKey={(c, i) => `${c.key || c.id}-${i}`}
            rowTestId={(c) => `compliance-row-${c.id}`}
            rowActions={(c) => <RowActions items={rowItems(c, f.id, act, t)} />}
            columns={[
              {
                key: 'req',
                header: t('compliance.th.req'),
                render: (c) => {
                  const sub = en ? c.sub_en : c.sub_tr;
                  return (
                    <div className="whitespace-nowrap">
                      <div className="font-mono text-xs font-semibold">{c.id}</div>
                      {sub && (
                        <div className="text-xs text-muted" data-testid={`compliance-sub-${c.key || c.id}`}>
                          ({sub})
                        </div>
                      )}
                    </div>
                  );
                },
              },
              { key: 'desc', header: t('compliance.th.desc'), render: (c) => <DescCell c={c} doc={doc} fw={f.id} act={act} /> },
              { key: 'report', header: t('compliance.th.report'), render: (c) => <ReportCell c={c} doc={doc} /> },
              { key: 'events', header: t('compliance.th.events'), className: 'text-right tabular-nums', headerClassName: 'text-right', render: (c) => (facts(c).none ? <span className="text-muted">—</span> : fmtNum(c.events)) },
              { key: 'exceptions', header: t('compliance.th.exceptions'), className: 'text-right tabular-nums', headerClassName: 'text-right', render: (c) => <ExceptionsCell c={c} doc={doc} act={act} /> },
              { key: 'status', header: t('compliance.th.status'), className: 'whitespace-nowrap', render: (c) => <StatusPill status={c.status} /> },
            ]}
          />
        </section>
      ))}
    </div>
  );
}
