// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useEffect, useState } from 'react';
import Mark from '@/components/ui/Mark';
import { AlertCircle, AlertTriangle, CheckCircle2, Copy, MinusCircle, RefreshCw, ShieldCheck } from 'lucide-react';
import { useI18n } from '@/i18n';
import { fmtDateTime, fmtNum } from '@/lib/format';
import { fetchWithRetry } from '@/lib/api';
import InfoHint from '@/components/ui/InfoHint';

export interface IgnoredColumnDiff {
  name: string;
  new: string;
  existing: string;
  same: boolean;
  source?: string;
  /** English display of source (with the description suffix translated). */
  source_en?: string;
  /** QubeSight's own record info (e.g. the archive file the record first came from): not counted as a data difference. */
  info?: boolean;
}

// Old records have no info field: a line starting with "(ayna)" is also an info line.
const isInfoRow = (c: IgnoredColumnDiff) => !!c.info || c.name.startsWith('(ayna)');

export interface IgnoredStats {
  ignored: number;
  compared: number;
  identical: number;
  different: number;
  updated?: number;
  diff_columns?: Record<string, number>;
  existing_from?: Record<string, number>;
}

// Old records are a plain array, new ones are a {stats, samples} object.
export function parseIgnoredPayload<T>(raw: string | undefined): { stats: IgnoredStats | null; samples: T[] } {
  if (!raw) return { stats: null, samples: [] };
  try {
    const v = JSON.parse(raw);
    if (Array.isArray(v)) return { stats: null, samples: v as T[] };
    return { stats: (v?.stats as IgnoredStats) || null, samples: (v?.samples as T[]) || [] };
  } catch {
    return { stats: null, samples: [] };
  }
}

export function IgnoredStatsPanel({ stats }: { stats: IgnoredStats }) {
  const { t } = useI18n();
  const diffCols = Object.entries(stats.diff_columns || {}).sort((a, b) => b[1] - a[1]).slice(0, 8);
  const from = Object.entries(stats.existing_from || {}).sort((a, b) => b[1] - a[1]).slice(0, 5);
  const bad = stats.different > 0;
  return (
    <div className={`rounded-md border p-3 text-xs space-y-2 ${bad ? 'border-danger/40' : 'border-border'}`}>
      <div className="font-semibold text-foreground">{t('restoreUi.cmpStatsTitle')}</div>
      <div className="grid grid-cols-2 md:grid-cols-4 gap-3 text-center">
        <div><div className="text-lg font-mono text-foreground">{fmtNum(stats.ignored)}</div><div className="text-muted">{t('restoreUi.cmpIgnored')}</div></div>
        <div><div className="text-lg font-mono text-foreground">{fmtNum(stats.compared)}</div><div className="text-muted">{t('restoreUi.cmpCompared')}</div></div>
        <div><div className="text-lg font-mono text-success">{fmtNum(stats.identical)}</div><div className="text-muted">{t('restoreUi.cmpIdentical')}</div></div>
        <div><div className={`text-lg font-mono ${bad ? 'text-danger' : 'text-foreground'}`}>{fmtNum(stats.different)}</div><div className="text-muted">{t('restoreUi.cmpDifferent')}</div></div>
      </div>
      {(stats.updated || 0) > 0 && (
        <div className="text-xs text-muted">{t('restoreUi.cmpUpdated')}: <b className="text-foreground">{fmtNum(stats.updated || 0)}</b></div>
      )}
      <div className={`flex items-start gap-1.5 ${bad ? 'text-danger' : 'text-success'}`}>
        {bad ? <AlertCircle className="h-3.5 w-3.5 mt-0.5 shrink-0" /> : <CheckCircle2 className="h-3.5 w-3.5 mt-0.5 shrink-0" />}
        <span>{bad ? t('restoreUi.cmpSomeDifferent') : t('restoreUi.cmpAllIdentical')}</span>
      </div>
      {diffCols.length > 0 && (
        <div>
          <div className="text-muted mb-1">{t('restoreUi.cmpDiffColumns')}</div>
          <div className="flex flex-wrap gap-1.5">
            {diffCols.map(([name, n]) => (
              <span key={name} className="font-mono text-xs text-foreground">{name} <b>{fmtNum(n)}</b></span>
            ))}
          </div>
        </div>
      )}
      {from.length > 0 && (
        <div>
          <div className="text-muted mb-1">{t('restoreUi.cmpExistingFrom')}</div>
          <ul className="space-y-0.5">
            {from.map(([name, n]) => (
              <li key={name} className="font-mono text-xs break-all"><b>{fmtNum(n)}</b> × {name}</li>
            ))}
          </ul>
        </div>
      )}
      <div className="text-xs text-muted">{t('restoreUi.cmpComparedNote', { n: '4.000' })} {t('restoreUi.cmpNotCompared')}</div>
    </div>
  );
}

export interface RowKV {
  name: string;
  value: string;
}

export interface CompareSample {
  new_file?: string;
  new_file_date?: string;
  existing_file_date?: string;
  existing_row?: RowKV[];
  archive_row?: RowKV[];
  raw_compare?: IgnoredColumnDiff[];
  access_row?: RowKV[];
  reason?: string;
  reason_en?: string;
  key?: string;
  verdict?: string;
  existing_source?: string;
  existing_source_file?: string;
  existing_received_at?: string;
  columns?: IgnoredColumnDiff[];
}

function FullRow({ title, rows }: { title: string; rows: RowKV[] }) {
  return (
    <div>
      <div className="text-xs font-semibold text-foreground mb-1">{title}</div>
      <div className="max-h-72 overflow-auto border border-border rounded-md">
        <table className="w-full text-xs">
          <tbody>
            {rows.map((r) => (
              <tr key={r.name} className="border-t border-border/30 first:border-t-0 align-top">
                <td className="p-1 font-mono text-muted w-44 whitespace-nowrap">{r.name}</td>
                <td className="p-1 font-mono whitespace-pre-wrap break-all">{r.value === '' ? '—' : r.value}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </div>
  );
}

function CompareTable({ rows, showSource }: { rows: IgnoredColumnDiff[]; showSource?: boolean }) {
  const { t, locale } = useI18n();
  return (
    <div className="overflow-x-auto">
      <table className="w-full text-xs border border-border/60">
        <thead className="bg-surface-2 text-muted">
          <tr>
            <th className="p-1.5 text-left w-44">{t('restoreUi.cmpColumn')}</th>
            <th className="p-1.5 text-left">{t('restoreUi.cmpNew')}</th>
            <th className="p-1.5 text-left">{t('restoreUi.cmpExisting')}</th>
            <th className="p-1.5 text-left w-16">{t('restoreUi.cmpStatus')}</th>
            {showSource && <th className="p-1.5 text-left">{t('restoreUi.rawCmpSource')}</th>}
          </tr>
        </thead>
        <tbody>
          {rows.map((c) => {
            const info = isInfoRow(c);
            return (
              <tr key={c.name} className={`border-t border-border/40 align-top ${info || c.same ? '' : 'bg-danger/5'}`}>
                <td className="p-1.5 font-mono">{c.name}</td>
                <td className="p-1.5 font-mono whitespace-pre-wrap break-all max-w-[300px]">{c.new === '' ? '—' : c.new}</td>
                <td className="p-1.5 font-mono whitespace-pre-wrap break-all max-w-[300px]">{c.existing === '' ? '—' : c.existing}</td>
                <td className={`p-1.5 font-semibold ${info ? 'text-muted' : c.same ? 'text-success' : 'text-danger'}`}>
                  {info ? t('restoreUi.cmpInfo') : c.same ? t('restoreUi.cmpSame') : t('restoreUi.cmpDiff')}
                  {info && <InfoHint text={t('restoreUi.cmpInfoTip')} className="ml-1" />}
                </td>
                {showSource && <td className="p-1.5 font-mono text-muted break-all">{(locale === 'en' && c.source_en) || c.source || ''}</td>}
              </tr>
            );
          })}
        </tbody>
      </table>
    </div>
  );
}

export function IgnoredSideBySide({ sample, index }: { sample: CompareSample; index: number }) {
  const { t, locale } = useI18n();
  const [open, setOpen] = useState(false);
  const [showSame, setShowSame] = useState(true); // show all columns side by side
  const cols = sample.columns || [];
  const diff = cols.filter((c) => !c.same);
  const same = cols.filter((c) => c.same);
  const shown = showSame ? cols : diff;
  const isDiff = sample.verdict === 'different';
  return (
    <div className={`border rounded-lg ${isDiff ? 'border-danger/50' : 'border-border'}`}>
      <button type="button" onClick={() => setOpen((v) => !v)} className="w-full text-left p-3 space-y-1 hover:bg-surface-2/60 rounded-lg" title={open ? t('restoreUi.cmpCollapse') : t('restoreUi.cmpClickToExpand')}>
        <div className="flex items-center justify-between">
          <span className="font-mono text-xs font-semibold">#{index + 1} {open ? '▾' : '▸'}</span>
          <span className={`inline-flex items-center gap-1.5 text-xs font-medium ${isDiff ? 'text-danger' : 'text-success'}`}>
            {isDiff ? t('restoreUi.cmpVerdictDifferent') : t('restoreUi.cmpVerdictIdentical')}
          </span>
        </div>
        {sample.key && <div className="text-xs font-mono text-muted break-all">{sample.key}</div>}
        <div className="text-xs text-muted">
          {t('restoreUi.cmpNewFile')}: <b className="text-foreground">{sample.new_file_date || '—'}</b>
          {', '}
          {t('restoreUi.cmpExistingFile')}: <b className="text-foreground">{sample.existing_file_date || '—'}</b>
          {' ('}{t('restoreUi.cmpDataDate')}{')'}
        </div>
      </button>
      {open && (
        <div className="p-3 pt-0 space-y-3">
          <div className="text-xs">{locale === 'en' && sample.reason_en ? sample.reason_en : sample.reason}</div>
          <div className="text-xs text-muted space-y-0.5">
            <div><span className="font-medium">{t('restoreUi.cmpNewFile')}:</span> <span className="font-mono break-all">{sample.new_file || '—'}</span></div>
            <div><span className="font-medium">{t('restoreUi.cmpExistingMeta')}:</span> <span className="font-mono break-all">{sample.existing_source}{sample.existing_source_file ? ` › ${sample.existing_source_file}` : ''}; {sample.existing_received_at}</span></div>
          </div>
          {sample.raw_compare && sample.raw_compare.length > 0 && (
            <div className="space-y-1">
              <div className="flex items-center gap-1 text-xs font-semibold text-foreground">{t('restoreUi.rawCmpTitle')}<InfoHint text={`${t('restoreUi.rawCmpNote')} ${t('restoreUi.gidNote')}`} side="top" testId="raw-compare-hint" /></div>
              <CompareTable rows={showSame ? sample.raw_compare : sample.raw_compare.filter((c) => !c.same && !isInfoRow(c))} showSource />
            </div>
          )}
          <div className="text-xs font-semibold text-foreground">{t('restoreUi.cmpStatsTitle')} — {t('restoreUi.cmpExistingMeta')}</div>
          <CompareTable rows={shown} showSource />
          {same.length > 0 && (
            <button type="button" onClick={() => setShowSame((v) => !v)} className="text-xs text-primary hover:underline">
              {showSame ? t('restoreUi.cmpHideSame') : t('restoreUi.cmpShowSame', { n: same.length + (sample.raw_compare ? sample.raw_compare.filter((c) => c.same).length : 0) })}
            </button>
          )}
          {sample.access_row && sample.access_row.length > 0 && (
            <FullRow title={t('restoreUi.accessRowTitle')} rows={sample.access_row} />
          )}
          <div className="grid grid-cols-1 lg:grid-cols-2 gap-3">
            {sample.existing_row && sample.existing_row.length > 0 && (
              <FullRow title={t('restoreUi.cmpFullExisting', { n: sample.existing_row.length })} rows={sample.existing_row} />
            )}
            {sample.archive_row && sample.archive_row.length > 0 && (
              <FullRow title={t('restoreUi.cmpFullArchive', { n: sample.archive_row.length })} rows={sample.archive_row} />
            )}
          </div>
        </div>
      )}
    </div>
  );
}

interface MirrorRow {
  table: string;
  read: number;
  inserted: number;
  ignored: number;
  updated: number;
  error?: string;
  archive_digest?: string;
  stored_rows?: number;
  stored_digest?: string;
  different?: number;
  proof_error?: string;
  missing?: number;
  session_updates?: number;
  repaired?: number;
  verified_rows?: number;
  verified_at?: string;
}

export type ProofStatus = 'match' | 'updated' | 'mismatch' | 'partial' | 'none';

// File verification after restore: Guardium counter vs read count, mirror vs report, column coverage.
export interface RestoreFileCheck {
  check: string;
  expected: number;
  found: number;
  missing: number;
  status: 'ok' | 'warning' | 'mismatch' | 'error';
  detail?: string;
  checked_at?: string;
}

function checkLabel(t: (k: string, v?: Record<string, string | number>) => string, check: string): string {
  const [kind, target = ''] = check.split(':');
  if (kind === 'counter') return t('restoreUi.checkCounter', { table: target });
  if (kind === 'report') return t('restoreUi.checkReport', { type: target });
  if (kind === 'columns' && target === 'SQLMETA') return t('restoreUi.checkSqlMeta');
  if (kind === 'columns') return t('restoreUi.checkColumns', { type: target });
  if (kind === 'physical') return t('restoreUi.checkPhysical', { table: target });
  return check;
}

export function ChecksCard({ checks }: { checks: RestoreFileCheck[] }) {
  const { t } = useI18n();
  // Only mismatching and warning rows start expanded; dozens of all-matching rows open via "show all" (keeps the dialog short, keeps problems visible).
  const [showAll, setShowAll] = useState(false);
  if (checks.length === 0) return null;
  // A warning (Guardium's estimated counter in an aggregator archive) does not count as a mismatch; it is shown separately.
  const bad = checks.filter((c) => c.status !== 'ok' && c.status !== 'warning');
  const warn = checks.filter((c) => c.status === 'warning');
  return (
    <div className={`rounded-md border p-3 text-xs space-y-2 ${bad.length ? 'border-danger/50' : 'border-border'}`} data-testid="restore-file-checks">
      <div className="flex items-center gap-2 font-semibold text-foreground">
        {bad.length ? <AlertTriangle className="h-4 w-4 text-danger" /> : <CheckCircle2 className="h-4 w-4 text-success" />}
        {t('restoreUi.checksTitle')}
        <InfoHint text={t('restoreUi.checksNote')} guide="integrations/guardium/archive/" side="top" testId="checks-hint" />
        <span className="font-normal text-muted">
          {bad.length ? t('restoreUi.checksBad', { n: bad.length, total: checks.length }) : t('restoreUi.checksOk', { n: checks.length })}
          {warn.length > 0 && <span className="text-warning">; {t('restoreUi.checksWarn', { n: warn.length })}</span>}
        </span>
      </div>
      {(showAll || checks.some((c) => c.status !== 'ok')) && (
      <div className="max-h-64 overflow-auto rounded border border-border/60">
      <table className="w-full text-xs">
        <thead className="sticky top-0 bg-surface-2 text-muted">
          <tr>
            <th className="p-1 text-left">{t('restoreUi.checkName')}</th>
            <th className="p-1 text-right">{t('restoreUi.checkExpected')}</th>
            <th className="p-1 text-right">{t('restoreUi.checkFound')}</th>
            <th className="p-1 text-right">{t('restoreUi.checkMissing')}</th>
          </tr>
        </thead>
        <tbody>
          {(showAll ? checks : checks.filter((c) => c.status !== 'ok')).map((c) => (
            <tr key={c.check} className="border-t border-border/50" title={c.detail || undefined}>
              <td className="p-1">
                <span className={c.status === 'ok' ? 'text-success' : c.status === 'warning' ? 'text-warning' : 'text-danger'}>
                  {c.status === 'ok' ? <Mark kind="ok" /> : c.status === 'warning' ? '!' : <Mark kind="fail" />}
                </span>{' '}
                <span className="break-all">{checkLabel(t, c.check)}</span>
                {c.status === 'error' && <span className="text-danger">; {t('restoreUi.checkError')}</span>}
                {c.status === 'warning' && <span className="text-warning">; {t('restoreUi.checkWarnNote')}</span>}
              </td>
              <td className="p-1 text-right font-mono">{fmtNum(c.expected)}</td>
              <td className="p-1 text-right font-mono">{fmtNum(c.found)}</td>
              <td className={`p-1 text-right font-mono ${c.missing ? (c.status === 'warning' ? 'text-warning' : 'text-danger') : ''}`}>{fmtNum(c.missing)}</td>
            </tr>
          ))}
        </tbody>
      </table>
      </div>
      )}
      {checks.some((c) => c.status === 'ok') && (
        <button type="button" className="text-xs text-primary hover:underline" onClick={() => setShowAll((v) => !v)} data-testid="restore-file-checks-toggle">
          {showAll ? t('restoreUi.checksHideOk') : t('restoreUi.checksShowAll', { n: checks.length })}
        </button>
      )}
    </div>
  );
}

export interface RestoreFileProof {
  file_sha256?: string;
  file_bytes?: number;
  listed_bytes?: number;
  computed_at?: string;
  archive_rows: number;
  archive_digest?: string;
  stored_rows: number;
  stored_digest?: string;
  different: number;
  missing: number;
  session_updates: number;
  repaired: number;
  verified_at?: string;
  tables: number;
  tables_proven: number;
  tables_match: number;
  tables_updated: number;
  status: ProofStatus;
  version: string;
}

const proofStyle: Record<ProofStatus, string> = {
  match: 'text-success',
  updated: 'text-success',
  mismatch: 'text-danger',
  partial: 'text-warning',
  none: 'text-muted',
};

/** Status badge in the file list and in the evidence card. */
export function ProofBadge({ status, onClick, title }: { status: ProofStatus; onClick?: (e: React.MouseEvent) => void; title?: string }) {
  const { t } = useI18n();
  const Icon = status === 'match' || status === 'updated' ? ShieldCheck : status === 'mismatch' ? AlertTriangle : status === 'partial' ? AlertCircle : MinusCircle;
  const label = t(
    status === 'match'
      ? 'restoreUi.proofMatch'
      : status === 'updated'
        ? 'restoreUi.proofUpdated'
        : status === 'mismatch'
          ? 'restoreUi.proofMismatch'
          : status === 'partial'
            ? 'restoreUi.proofPartial'
            : 'restoreUi.proofNone',
  );
  const cls = `inline-flex items-center gap-1 text-xs font-medium ${proofStyle[status]}`;
  if (onClick) {
    return (
      <button type="button" onClick={onClick} title={title} className={`${cls} hover:underline cursor-pointer`}>
        <Icon className="h-3.5 w-3.5 shrink-0" />
        <span>{label}</span>
      </button>
    );
  }
  return (
    <span className={cls} title={title}>
      <Icon className="h-3.5 w-3.5 shrink-0" />
      <span>{label}</span>
    </span>
  );
}

function HashLine({ label, value, extra }: { label: string; value?: string; extra?: React.ReactNode }) {
  const { t } = useI18n();
  return (
    <div className="space-y-0.5">
      <div className="text-xs text-muted flex items-center gap-2 flex-wrap">
        <span>{label}</span>
        {extra}
      </div>
      <div className="flex items-start gap-1.5">
        <code className="font-mono text-xs text-foreground break-all select-all">{value || '—'}</code>
        {value && (
          <button
            type="button"
            title={t('restoreUi.proofCopy')}
            aria-label={t('restoreUi.proofCopy')}
            onClick={() => { void navigator.clipboard?.writeText(value).catch(() => undefined); }}
            className="shrink-0 text-muted hover:text-foreground"
          >
            <Copy className="h-3 w-3" />
          </button>
        )}
      </div>
    </div>
  );
}

/** Comparison of the archive file's hash and the archive vs ClickHouse data summaries. */
export function ProofCard({ proof, onVerify, onRepair, verifying }: { proof: RestoreFileProof; onVerify?: () => void; onRepair?: () => void; verifying?: boolean }) {
  const { t } = useI18n();
  const text =
    proof.status === 'match'
      ? t('restoreUi.proofMatchText', { n: proof.tables })
      : proof.status === 'updated'
        ? t('restoreUi.proofUpdatedText', { s: fmtNum(proof.session_updates) })
      : proof.status === 'mismatch'
        ? t('restoreUi.proofMismatchText', { n: proof.tables_proven - proof.tables_match, d: fmtNum(proof.different) })
        : proof.status === 'partial'
          ? t('restoreUi.proofPartialText', { p: proof.tables_proven, n: proof.tables })
          : t('restoreUi.proofNoneText');
  const sizeOff = proof.file_bytes && proof.listed_bytes && proof.listed_bytes !== proof.file_bytes;
  return (
    <div className={`rounded-md border p-3 text-xs space-y-2.5 ${proof.status === 'match' || proof.status === 'updated' ? 'border-success/40' : proof.status === 'mismatch' ? 'border-danger/40' : 'border-border'}`}>
      <div className="flex items-center justify-between gap-2 flex-wrap">
        <div className="font-semibold text-foreground flex items-center gap-1.5">
          <ShieldCheck className="h-4 w-4 text-primary shrink-0" />
          {t('restoreUi.proofTitle')}
          <InfoHint text={t('restoreUi.proofNote')} guide="integrations/guardium/archive/" side="top" testId="proof-hint" />
        </div>
        <div className="flex items-center gap-2">
          {onRepair && proof.missing > 0 && (
            <button
              type="button"
              onClick={onRepair}
              disabled={verifying}
              className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-border text-warning hover:bg-surface-2 text-xs disabled:opacity-60"
            >
              {t('restoreUi.proofRepair')}
            </button>
          )}
          {onVerify && (
            <button
              type="button"
              onClick={onVerify}
              disabled={verifying}
              className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-border text-primary hover:bg-surface-2 text-xs disabled:opacity-60"
            >
              <RefreshCw className={`h-3 w-3 ${verifying ? 'animate-spin' : ''}`} />
              {verifying ? t('restoreUi.proofVerifying') : t('restoreUi.proofVerify')}
            </button>
          )}
          {onVerify && <InfoHint text={t('restoreUi.proofVerifyTip')} side="top" testId="proof-verify-hint" />}
          <ProofBadge status={proof.status} />
        </div>
      </div>
      <div className={`text-xs ${proof.status === 'mismatch' ? 'text-danger' : proof.status === 'match' || proof.status === 'updated' ? 'text-success' : 'text-muted'}`}>{text}</div>
      {onRepair && proof.missing > 0 && <div data-keep-visible className="text-xs text-warning">{t('restoreUi.proofRepairTip')}</div>}
      {(proof.missing > 0 || proof.different > 0 || proof.session_updates > 0 || proof.repaired > 0) && (
        <div className="flex gap-3 flex-wrap text-xs">
          {proof.missing > 0 && <span className="text-danger">{t('restoreUi.proofMissing', { n: fmtNum(proof.missing) })}</span>}
          {proof.different > 0 && <span className="text-muted">{t('restoreUi.proofDifferent', { n: fmtNum(proof.different) })}</span>}
          {proof.session_updates > 0 && <span className="text-muted">{t('restoreUi.proofSessionUpdates', { n: fmtNum(proof.session_updates) })}</span>}
          {proof.repaired > 0 && <span className="text-muted">{t('restoreUi.proofRepaired', { n: fmtNum(proof.repaired) })}</span>}
          {(proof.different > 0 || proof.session_updates > 0) && <InfoHint text={t('restoreUi.proofVersionsNote')} side="top" testId="proof-versions-hint" />}
        </div>
      )}
      <HashLine
        label={t('restoreUi.proofFileHash')}
        value={proof.file_sha256}
        extra={
          proof.file_bytes ? (
            <span className={sizeOff ? 'text-danger' : ''}>
              {t('restoreUi.proofFileBytes', { n: fmtNum(proof.file_bytes) })}
              {sizeOff ? `, ${t('restoreUi.proofSizeMismatch', { n: fmtNum(proof.listed_bytes) })}` : ''}
            </span>
          ) : null
        }
      />
      {(proof.archive_digest || proof.stored_digest) && (
        <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
          <HashLine label={t('restoreUi.proofArchiveDigest')} value={proof.archive_digest} extra={<span>{t('restoreUi.proofRows', { n: fmtNum(proof.archive_rows) })}</span>} />
          <HashLine
            label={t('restoreUi.proofStoredDigest')}
            value={proof.stored_digest}
            extra={
              <span className={proof.archive_digest === proof.stored_digest ? 'text-success inline-flex items-center gap-1' : 'text-danger inline-flex items-center gap-1'}>
                {proof.archive_digest === proof.stored_digest ? <CheckCircle2 className="h-3 w-3" /> : <AlertTriangle className="h-3 w-3" />}
                {t('restoreUi.proofRows', { n: fmtNum(proof.stored_rows) })}
              </span>
            }
          />
        </div>
      )}
      <div className="text-xs text-muted flex items-center gap-3 flex-wrap">
        {proof.computed_at && <span>{t('restoreUi.proofComputedAt', { t: fmtDateTime(proof.computed_at) })}</span>}
        {proof.verified_at && <span>{t('restoreUi.proofVerifiedAt', { t: fmtDateTime(proof.verified_at) })}</span>}
        <span>{t('restoreUi.proofHowTo', { v: proof.version })}</span>
      </div>
    </div>
  );
}

const shortHash = (h?: string) => (h ? h.slice(0, 12) : '—');

export function MirrorStatsPanel({ envId, fileName }: { envId: string; fileName: string }) {
  const { t } = useI18n();
  const [rows, setRows] = useState<MirrorRow[] | null>(null);
  const [proof, setProof] = useState<RestoreFileProof | null>(null);
  const [checks, setChecks] = useState<RestoreFileCheck[]>([]);
  const [reload, setReload] = useState(0);
  const [verifying, setVerifying] = useState(false);
  const [verifyErr, setVerifyErr] = useState('');
  const verify = async (repair = false) => {
    setVerifyErr('');
    setVerifying(true);
    const res = await fetchWithRetry<{ status: string; error?: string }>('/api/v1/guardium/restore/verify', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ env_id: envId, files: [fileName], repair }),
      timeoutMs: 30_000,
    });
    if (!res.ok) {
      setVerifying(false);
      setVerifyErr(res.error || '');
      return;
    }
    // Poll the status until it finishes, then re-read the summary.
    for (let i = 0; i < 400; i++) {
      await new Promise((r) => setTimeout(r, 3000));
      const st = await fetchWithRetry<{ running: boolean; last_error?: string }>('/api/v1/guardium/restore/verify', { useCache: false });
      if (st.ok && st.data && !st.data.running) {
        if (st.data.last_error) setVerifyErr(st.data.last_error);
        break;
      }
    }
    setVerifying(false);
    setReload((x) => x + 1);
  };
  useEffect(() => {
    let cancelled = false;
    setRows(null);
    setProof(null);
    void fetchWithRetry<{ tables: MirrorRow[]; proof?: RestoreFileProof; checks?: RestoreFileCheck[] }>(`/api/v1/guardium/restore/mirror-stats?env_id=${encodeURIComponent(envId)}&file_name=${encodeURIComponent(fileName)}`, { useCache: false })
      .then((r) => {
        if (cancelled) return;
        setRows(r.ok && r.data?.tables ? r.data.tables : []);
        setProof(r.ok && r.data?.proof ? r.data.proof : null);
        setChecks(r.ok && r.data?.checks ? r.data.checks : []);
      });
    return () => { cancelled = true; };
  }, [envId, fileName, reload]);
  if (rows === null) return null;
  const hasDigests = rows.some((r) => r.archive_digest);
  return (
    <>
      {proof && <ProofCard proof={proof} onVerify={() => void verify(false)} onRepair={() => void verify(true)} verifying={verifying} />}
      <ChecksCard checks={checks} />
      {verifyErr && <div className="text-xs text-danger">{verifyErr}</div>}
      <div className="rounded border border-border p-3 text-xs space-y-2">
        <div className="flex items-center gap-1 font-semibold text-foreground">{t('restoreUi.mirrorTitle')}<InfoHint text={t('restoreUi.mirrorNote')} side="top" testId="mirror-hint" /></div>
        {rows.length === 0 ? (
          <div className="text-muted">{t('restoreUi.mirrorEmpty')}</div>
        ) : (
          <div className="max-h-64 overflow-auto border border-border rounded-md">
            <table className="w-full text-xs">
              <thead className="bg-surface-2 text-muted sticky top-0">
                <tr>
                  <th className="p-1.5 text-left">{t('restoreUi.mirrorTable')}</th>
                  <th className="p-1.5 text-right">{t('restoreUi.mirrorRead')}</th>
                  <th className="p-1.5 text-right">{t('restoreUi.mirrorInserted')}</th>
                  <th className="p-1.5 text-right">{t('restoreUi.mirrorIgnored')}</th>
                  <th className="p-1.5 text-right">{t('restoreUi.mirrorUpdated')}</th>
                  {hasDigests && <th className="p-1.5 text-left">{t('restoreUi.proofColArchive')}</th>}
                  {hasDigests && <th className="p-1.5 text-left">{t('restoreUi.proofColStored')}</th>}
                  {hasDigests && <th className="p-1.5 text-right">{t('restoreUi.proofColDiff')}</th>}
                </tr>
              </thead>
              <tbody>
                {rows.map((r) => {
                  const proven = !!(r.archive_digest && r.stored_digest);
                  const archiveN = r.verified_rows && r.verified_rows > 0 ? r.verified_rows : r.read;
                  const same = proven && r.archive_digest === r.stored_digest && archiveN === (r.stored_rows ?? -1);
                  const onlyUpdates = proven && !same && !r.missing && !r.different && (r.session_updates || 0) > 0;
                  const versioned = (r.different || 0) + (r.session_updates || 0);
                  const diffText = [
                    r.missing ? t('restoreUi.proofMissing', { n: fmtNum(r.missing) }) : '',
                    r.different ? t('restoreUi.proofDifferent', { n: fmtNum(r.different) }) : '',
                    r.session_updates ? t('restoreUi.proofSessionUpdates', { n: fmtNum(r.session_updates) }) : '',
                    r.repaired ? t('restoreUi.proofRepaired', { n: fmtNum(r.repaired) }) : '',
                  ].filter(Boolean).join(', ');
                  return (
                    <tr key={r.table} className={`border-t border-border/40 ${r.error || (proven && !same && !onlyUpdates) ? 'bg-danger/5' : ''}`} title={r.error || r.proof_error || ''}>
                      <td className="p-1.5 font-mono">{r.table}</td>
                      <td className="p-1.5 text-right font-mono">{fmtNum(r.read)}</td>
                      <td className="p-1.5 text-right font-mono text-success">{fmtNum(r.inserted)}</td>
                      <td className="p-1.5 text-right font-mono text-warning">{fmtNum(r.ignored)}</td>
                      <td className="p-1.5 text-right font-mono">{fmtNum(r.updated)}</td>
                      {hasDigests && (
                        <td className="p-1.5 font-mono" title={r.archive_digest || ''}>{shortHash(r.archive_digest)}</td>
                      )}
                      {hasDigests && (
                        <td className="p-1.5 font-mono" title={r.stored_digest ? `${r.stored_digest} (${fmtNum(r.stored_rows)})` : r.proof_error || ''}>
                          <span className={`inline-flex items-center gap-1 ${proven ? (same ? 'text-success' : onlyUpdates ? 'text-warning' : 'text-danger') : 'text-muted'}`}>
                            {proven && (same ? <CheckCircle2 className="h-3 w-3" /> : <AlertTriangle className="h-3 w-3" />)}
                            {shortHash(r.stored_digest)}
                          </span>
                        </td>
                      )}
                      {hasDigests && (
                        <td className={`p-1.5 text-right ${same || onlyUpdates ? 'text-muted' : 'text-danger'}`} title={diffText}>
                          {diffText ? fmtNum((r.missing || 0) + versioned + (r.repaired || 0)) : ''}
                        </td>
                      )}
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}
      </div>
    </>
  );
}
