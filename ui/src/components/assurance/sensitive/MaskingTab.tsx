// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Sensitive Data > Masking. No proxy: the database's own masking feature (SQL Server DDM, Oracle Data Redaction, PostgreSQL Anonymizer;
// a masked view for MySQL/MongoDB) is managed from QubeSight. Suggestions are readable in Community; rules, preview, apply, rollback,
// exemptions/drift and the evidence report are Enterprise (data_masking). Layout: one toolbar (data source, mode, credential), the views
// (suggestions, rules, active maskings, exemptions and drift, history) scroll inside the panel. Preview changes nothing; apply and rollback
// ask for the user's password.

import React, { useMemo, useState } from 'react';
import Mark from '@/components/ui/Mark';
import { Copy, Download, Eye, KeyRound, Pencil, Play, RefreshCw, RotateCcw, ShieldCheck, Trash2, Wand2 } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useToast } from '@/components/ui/Toast';
import { SkeletonTable } from '@/components/ui/Skeleton';
import { useCapabilities } from '@/lib/capabilities';
import { fmtPct } from '@/lib/format';
import InfoHint from '@/components/ui/InfoHint';
import StatusBadge, { statusTone } from '@/components/ui/StatusBadge';
import DataTable from '@/components/ui/DataTable';
import EmptyState from '@/components/ui/EmptyState';
import RowActions from '@/components/ui/RowActions';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import Toolbar from '@/components/ui/Toolbar';
import MetaList from '@/components/ui/MetaList';
import { maskColumnName } from '@/lib/dbObject';
import { eventDetail, needsSetupCaps, unreachableCaps, type Cap, type EventRow } from '@/lib/maskingView';
import { maskingPlaceholdersEN, pickText } from '@/lib/enText';
import { Btn, ErrorBox, Field, Modal, Panel, Select, TextInput, apiCallRaw, fmtTime, qs, useApi } from '../shared';
import { Notice } from '../identity/Compact';
import { errText } from './badges';
import { engineLabel } from './types';
import { Disclosure } from '@/components/assurance/Disclosure';

type Func = 'full' | 'partial' | 'email' | 'random' | 'year' | 'null';
interface Params { prefix?: number; suffix?: number; pad?: string; min?: number; max?: number; masked_roles?: string[]; label_only?: boolean }
interface Suggestion {
  target_id: string; target_name: string; engine: string; supported: boolean; method: string; db: string; schema: string; table: string; column: string;
  data_type: string; label: string; rule_id: string; rule_name: string; level: string; confidence: number; ai_verdict: string; func: Func; params: Params; why: string; why_en?: string;
  existing_rule: number; rule_status?: string;
}
interface Rule {
  id: number; target_id: string; target_name: string; engine: string; db: string; schema: string; table: string; column: string; data_type: string; label: string;
  method: string; func: Func; params: Params; status: string; apply_ddl: string[]; rollback_ddl: string[]; last_error: string; last_error_en?: string; applied_by: string; applied_at?: string; updated_at: string;
}
interface Target { target_id: string; name: string; engine: string; supported: boolean; method: string; direct_apply: boolean; masking_user: string; reuse_scan_user?: boolean; rules: number; applied: number; drift: number; last_checked_at?: string; last_check_error?: string }
interface AccessStmt { text: string; undo: string; kind: 'grant_view' | 'revoke_base'; role: string }
// Active maskings: every mask QubeSight applied; `live` is read from the live catalog only by "Verify".
interface ActiveRow {
  rule_id: number; target_id: string; target_name: string; engine: string; db: string; schema: string; table: string; column: string; method: string; driver: string;
  func: Func; params: Params; status: string; applied_by: string; applied_at?: string; checked_at?: string; access: number; live?: 'present' | 'missing' | 'unreachable'; live_error?: string; live_error_en?: string; live_error_detail?: string;
}
interface Exemption { principal: string; kind: string; scope: string; object?: string }
interface Preview {
  rule: Rule; plan: { grants: string[]; grants_en?: string[]; warnings: string[]; warnings_en?: string[]; lock: string; lock_en?: string; method: string; blocked?: string; blocked_en?: string }; role_warnings?: string[]; apply: string[]; rollback: string[]; direct_apply: boolean;
  preflight: string[]; preflight_en?: string[]; preflight_ok: boolean; exemptions: Exemption[]; catalog_note?: string; catalog_note_en?: string;
  access?: AccessStmt[]; access_notes?: string[]; access_undo?: string[];
}
// In "DDL export only" mode the apply/rollback commands are downloaded as a .sql file for the DBA (a toast alone could lose them).
function downloadSQL(name: string, lines: string[]) {
  try {
    const blob = new Blob([lines.join('\n') + '\n'], { type: 'application/sql;charset=utf-8' });
    const url = URL.createObjectURL(blob);
    const a = document.createElement('a');
    a.href = url; a.download = name; document.body.appendChild(a); a.click(); a.remove();
    setTimeout(() => URL.revokeObjectURL(url), 2000);
  } catch { /* download blocked: the commands can still be copied from the preview dialog */ }
}
interface DriftRow { target_id: string; target_name: string; db: string; checked_at: string; ok: boolean; error: string; error_en?: string; exemptions: Exemption[]; findings: { kind: string; column?: string; principal?: string; detail?: string; detail_en?: string }[] }

const API = '/api/v1/assurance/masking';
const DOWN_ROWS = 3;
type Sub = 'suggestions' | 'rules' | 'active' | 'exposure' | 'history';
type T = (key: string, params?: Record<string, string | number>) => string;
const LIVE_TONE: Record<string, 'ok' | 'danger' | 'warn' | 'neutral'> = { present: 'ok', missing: 'danger', unreachable: 'warn' };
// Rule states: rolled back is neutral, a draft waits for an action.
const ruleTone = (s: string) => (s === 'rolled_back' ? 'neutral' : s === 'draft' || !s ? 'warn' : statusTone(s));

/** Column display name: on Oracle the database equals the schema and is not repeated (lib/dbObject). */
const colName = (x: { db?: string; schema: string; table: string; column: string }) => maskColumnName(x);
/** MySQL masking (masked view) covers MariaDB too. */
const maskEngine = (e: string) => (e === 'mysql' ? 'MySQL / MariaDB' : engineLabel(e));

function CmdList({ title, lines }: { title: string; lines: string[] }) {
  const { t } = useI18n();
  const toast = useToast();
  if (!lines?.length) return null;
  return (
    <div>
      <div className="flex items-center justify-between mb-1">
        <span className="text-sm font-medium text-foreground">{title}</span>
        <button type="button" className="text-xs text-primary inline-flex items-center gap-1 cursor-pointer" onClick={() => { void navigator.clipboard?.writeText(lines.join('\n')); toast(t('masking.copied'), 'success'); }}>
          <Copy className="w-3 h-3" /> {t('masking.copy')}
        </button>
      </div>
      <pre className="text-xs leading-snug bg-surface-2 border border-border rounded-md p-2 whitespace-pre-wrap break-all max-h-40 overflow-auto font-mono">{lines.join('\n')}</pre>
    </div>
  );
}

function maskText(t: T, f: Func, p: Params) {
  const base = t(`masking.func.${f}`);
  if (f === 'partial') return `${base} (${p.prefix || 0}+${p.suffix || 0}, ${p.pad || '****'})`;
  if (f === 'random') return `${base} (${p.min ?? 0}–${p.max ?? 0})`;
  return base;
}

/** Two-line cell: a main value and a muted second line. */
function Two({ main, sub, mono = false }: { main: React.ReactNode; sub?: React.ReactNode; mono?: boolean }) {
  return (
    <span className="block min-w-0">
      <span className={`block ${mono ? 'font-mono break-all' : ''}`}>{main}</span>
      {sub ? <span className="block text-xs text-muted">{sub}</span> : null}
    </span>
  );
}

export default function MaskingTab({ canEdit }: { canEdit: boolean }) {
  const { t, locale } = useI18n();
  const toast = useToast();
  const { hasCapability } = useCapabilities();
  const ee = hasCapability('data_masking');
  const [target, setTarget] = useState('');
  const [sub, setSub] = useState<Sub>('suggestions');
  const [sel, setSel] = useState<Record<string, boolean>>({});
  const [selRules, setSelRules] = useState<Record<number, boolean>>({});
  const [preview, setPreview] = useState<Preview | null>(null);
  const [previewBusy, setPreviewBusy] = useState(0);
  const [pwFor, setPwFor] = useState<{ kind: 'apply' | 'rollback' | 'bulk'; ids: number[]; access?: string[]; undo?: string[] } | null>(null);
  const [accSel, setAccSel] = useState<Record<string, boolean>>({});
  const [verified, setVerified] = useState<ActiveRow[] | null>(null);
  const [verifying, setVerifying] = useState(false);
  const [pw, setPw] = useState('');
  const [busy, setBusy] = useState(false);
  const [cred, setCred] = useState<Target | null>(null);
  const [edit, setEdit] = useState<Rule | null>(null);
  const [delFor, setDelFor] = useState<Rule | null>(null);

  const sugg = useApi<{ items: Suggestion[]; availability?: { engines: string[]; hidden: number; log_only_columns: number; scan_findings: number; capabilities?: Cap[] } }>(`${API}/suggestions${qs({ target })}`);
  const rules = useApi<{ items: Rule[] }>(ee ? `${API}/rules${qs({ target })}` : null);
  const targets = useApi<{ items: Target[] }>(ee ? `${API}/targets` : null);
  const drift = useApi<{ items: DriftRow[] }>(ee && sub === 'exposure' ? `${API}/drift${qs({ target })}` : null);
  const events = useApi<{ events: EventRow[] }>(ee && sub === 'history' && preview === null ? `${API}/evidence${qs({ target, days: 30 })}` : null);
  const active = useApi<{ items: ActiveRow[] }>(ee ? `${API}/active${qs({ target })}` : null);
  const activeRows = verified || active.data?.items || [];

  const suggestions = useMemo(() => sugg.data?.items || [], [sugg.data]);
  // Hundreds of suggestions: filter by column/table/class/data source name.
  const [q, setQ] = useState('');
  const shownSugg = useMemo(() => {
    const n = q.trim().toLocaleLowerCase(locale);
    if (!n) return suggestions;
    return suggestions.filter((s) => `${s.db} ${s.schema}.${s.table}.${s.column} ${s.label} ${s.target_name} ${s.rule_name}`.toLocaleLowerCase(locale).includes(n));
  }, [suggestions, q, locale]);
  const ruleList = useMemo(() => rules.data?.items || [], [rules.data]);
  const targetList = targets.data?.items || [];
  const current = targetList.find((x) => x.target_id === target);
  // Without a masking credential "Apply" really exports the commands; the button and the dialog say so.
  const exportOnly = (targetId: string) => { const x = targetList.find((y) => y.target_id === targetId); return x ? !x.direct_apply : false; };
  const pwExportAll = !!pwFor && pwFor.ids.length > 0 && pwFor.ids.every((id) => { const r = ruleList.find((y) => y.id === id); return r ? exportOnly(r.target_id) : false; });
  const pwExport = pwExportAll && pwFor?.kind !== 'rollback';
  const counts = useMemo(() => ({
    rules: ruleList.length,
    applied: ruleList.filter((r) => r.status === 'applied' || r.status === 'exported').length,
    drift: ruleList.filter((r) => r.status === 'drift').length,
  }), [ruleList]);
  const reloadAll = async () => { setVerified(null); await Promise.all([sugg.reload(), ee ? rules.reload() : Promise.resolve(), ee ? targets.reload() : Promise.resolve(), ee ? active.reload() : Promise.resolve()]); };
  // "Verify": reads every active mask from the live catalog (read-only).
  const verifyNow = async () => {
    setVerifying(true);
    const r = await apiCallRaw('GET', `${API}/active${qs({ target, verify: 1 })}`);
    setVerifying(false);
    if (!r.ok) { toast(errText(r), 'error'); return; }
    setVerified((r.json?.items || []) as ActiveRow[]);
  };
  // Rollback confirmation: for a masked view the privilege commands that run first are read from the preview and shown in the dialog.
  const startRollback = async (id: number, method: string) => {
    let undo: string[] | undefined;
    if (method === 'view') {
      const r = await apiCallRaw('POST', `${API}/rules/${id}/preview`, {});
      if (r.ok) undo = (r.json as Preview).access_undo || [];
    }
    setPwFor({ kind: 'rollback', ids: [id], undo });
  };

  const isApplied = (r: Rule) => r.status === 'applied' || r.status === 'exported' || r.status === 'drift';
  const skey = (s: Suggestion) => `${s.target_id}|${s.db}|${s.schema}|${s.table}|${s.column}`;
  const selected = suggestions.filter((s) => sel[skey(s)] && s.supported && !s.existing_rule);

  const makeRules = async () => {
    setBusy(true);
    const body = selected.map((s) => ({ target_id: s.target_id, db: s.db, schema: s.schema, table: s.table, column: s.column, data_type: s.data_type, label: s.label, rule_id: s.rule_id, func: s.func, params: s.params }));
    const r = await apiCallRaw('POST', `${API}/rules`, body);
    setBusy(false);
    if (!r.ok) { toast(errText(r), 'error'); return; }
    toast(t('masking.madeRules', { n: r.json.items.length }), r.json.errors?.length ? 'error' : 'success');
    setSel({});
    await reloadAll();
    setSub('rules');
  };

  const doPreview = async (id: number) => {
    setPreviewBusy(id);
    const r = await apiCallRaw('POST', `${API}/rules/${id}/preview`, {});
    setPreviewBusy(0);
    if (!r.ok) { toast(errText(r), 'error'); return; }
    setAccSel({});
    setPreview(r.json as Preview);
  };

  const confirmPw = async () => {
    if (!pwFor) return;
    setBusy(true);
    let r;
    if (pwFor.kind === 'bulk') r = await apiCallRaw('POST', `${API}/apply`, { password: pw, ids: pwFor.ids });
    else r = await apiCallRaw('POST', `${API}/rules/${pwFor.ids[0]}/${pwFor.kind}`, pwFor.kind === 'apply' && pwFor.access?.length ? { password: pw, access: pwFor.access } : { password: pw });
    setBusy(false);
    setPw('');
    if (!r.ok) { toast(errText(r), 'error'); return; }
    setPwFor(null);
    setPreview(null);
    if (pwFor.kind === 'bulk') {
      const exp: string[] = [];
      for (const it of (r.json.items || []) as { id?: number; exported?: string[] }[]) if (it.exported?.length) exp.push(`-- QubeSight masking rule ${it.id ?? ''}`, ...it.exported, '');
      if (exp.length) downloadSQL(`qubesight-masking-${new Date().toISOString().slice(0, 10)}.sql`, exp);
      toast(t('masking.bulkResult', { ok: r.json.ok, failed: r.json.failed }) + (exp.length ? ' ' + t('masking.sqlDownloaded') : ''), r.json.failed ? 'error' : 'success');
    } else {
      const res = r.json;
      const id = pwFor.ids[0];
      if (!res.error && Array.isArray(res.exported) && res.exported.length) {
        downloadSQL(pwFor.kind === 'rollback' ? `qubesight-masking-rule-${id}-rollback.sql` : `qubesight-masking-rule-${id}.sql`, res.exported);
      }
      if (res.error) toast(`${t('masking.resultFailed')}: ${res.error}${res.rolled_back ? ' ' + t('masking.resultRolledBackNote') : ''}`, 'error');
      else if (res.status === 'exported') toast(t('masking.resultExported'), 'success');
      else if (res.status === 'rolled_back') toast(t('masking.rolledBack'), 'success');
      else if (res.access_error) toast(`${t('masking.v139.access.failed')}: ${pickText(locale, res.access_error, res.access_error_en)}`, 'error');
      else toast(t('masking.resultApplied') + (res.access?.length ? '. ' + t('masking.v139.access.ran', { n: res.access.length }) : ''), 'success');
    }
    setSelRules({});
    await reloadAll();
  };

  // Called from the delete confirmation dialog (no irreversible one-click delete).
  const del = async (id: number) => {
    setBusy(true);
    const r = await apiCallRaw('DELETE', `${API}/rules/${id}`);
    setBusy(false);
    setDelFor(null);
    if (!r.ok) toast(errText(r), 'error');
    else toast(t('masking.ruleDeleted'), 'success');
    await rules.reload();
  };

  const checkNow = async () => {
    const ts = target ? [target] : Array.from(new Set(ruleList.map((r) => r.target_id)));
    setBusy(true);
    try {
      for (const tid of ts) {
        for (const db of Array.from(new Set(ruleList.filter((r) => r.target_id === tid).map((r) => r.db)))) {
          const r = await apiCallRaw('POST', `${API}/drift/check`, { target_id: tid, db });
          if (!r.ok) toast(errText(r), 'error');
        }
      }
    } finally {
      setBusy(false);
    }
    await Promise.all([drift.reload(), rules.reload()]);
  };

  const subs: { id: Sub; n?: number; ee?: boolean }[] = [
    { id: 'suggestions', n: suggestions.length },
    { id: 'rules', n: counts.rules, ee: true },
    { id: 'active', n: active.data ? active.data.items.length : undefined, ee: true },
    { id: 'exposure', n: counts.drift || undefined, ee: true },
    { id: 'history', ee: true },
  ];
  const findingLabel = (k: string) => { const key = `masking.finding.${k}`; const v = t(key); return v === key ? k : v; };
  const actionLabel = (a: string) => { const key = `masking.action.${a}`; const v = t(key); return v === key ? a : v; };
  const outcomeLabel = (o: string) => { const key = `masking.outcome.${o}`; const v = t(key); return v === key ? o : v; };
  const setupCaps = useMemo(() => needsSetupCaps(sugg.data?.availability?.capabilities), [sugg.data]);
  const downCaps = useMemo(() => unreachableCaps(sugg.data?.availability?.capabilities), [sugg.data]);
  // The unreachable list shows whole rows: the first DOWN_ROWS, the rest behind a toggle (a fixed-height scroll box cut rows mid-line).
  const [allDown, setAllDown] = useState(false);
  // Sources exist but none of them answers: the empty list says so instead of asking for a data source.
  const onlyDown = downCaps.length > 0 && !(sugg.data?.availability?.capabilities || []).some((c) => c.available);
  const selRuleIds = Object.keys(selRules).filter((k) => selRules[+k]).map(Number);

  const subOptions = subs.map((x) => ({
    id: x.id,
    testId: `masking-sub-${x.id}`,
    count: x.n,
    disabled: x.ee && !ee,
    label: x.ee && !ee ? <span className="inline-flex items-center gap-1">{t(`masking.sub.${x.id}`)} <Mark kind="lock" /></span> : t(`masking.sub.${x.id}`),
  }));
  const targetOptions = [
    { value: '', label: t('masking.allTargets') },
    ...(ee
      ? targetList.filter((x) => x.supported).map((x) => ({ value: x.target_id, label: `${x.name} (${maskEngine(x.engine)})` }))
      : Array.from(new Map(suggestions.map((s) => [s.target_id, s])).values()).map((s) => ({ value: s.target_id, label: `${s.target_name} (${maskEngine(s.engine)})` }))),
  ];
  const availability = !sugg.data ? t('masking.availableLoading') : sugg.data.availability?.engines?.length ? t('masking.availableFor', { list: sugg.data.availability.engines.map(maskEngine).join(', ') }) : t('masking.availableNone');
  const capWhere = (c: Cap) => (
    <span className="inline-flex shrink-0 items-center gap-1.5">
      <span className="font-medium">{c.target_name}</span>
      {c.db && <span className="text-muted">{c.db}</span>}
      <StatusBadge tone="neutral" dot={false} label={maskEngine(c.engine)} />
    </span>
  );

  // One action per view; one of them at most is primary.
  const viewActions = (
    <>
      {sub === 'suggestions' && ee && canEdit && (
        <Btn size="sm" variant="primary" disabled={!selected.length} loading={busy} onClick={makeRules} testId="masking-make-rules">
          <Wand2 className="w-3.5 h-3.5" /> {t('masking.makeRules', { n: selected.length })}
        </Btn>
      )}
      {sub === 'rules' && canEdit && (
        <Btn size="sm" variant="primary" disabled={!selRuleIds.length} onClick={() => setPwFor({ kind: 'bulk', ids: selRuleIds })} testId="masking-apply-selected">
          <Play className="w-3.5 h-3.5" /> {t('masking.applySelected', { n: selRuleIds.length })}
        </Btn>
      )}
      {(sub === 'exposure' || sub === 'rules') && ee && canEdit && (
        <Btn size="sm" loading={busy} onClick={checkNow} testId="masking-check-now">
          <RefreshCw className="w-3.5 h-3.5" /> {t('masking.checkNow')}
        </Btn>
      )}
      {sub === 'active' && ee && (
        <span className="inline-flex items-center gap-1">
          <Btn size="sm" loading={verifying} disabled={!activeRows.length} onClick={() => void verifyNow()} testId="masking-active-verify">
            <ShieldCheck className="w-3.5 h-3.5" /> {t('masking.v139.active.verify')}
          </Btn>
          <InfoHint text={t('masking.v139.active.verifyInfo')} />
        </span>
      )}
    </>
  );

  const emptySugg = sub === 'suggestions' && !sugg.loading && !sugg.error && !suggestions.length;
  return (
    <div className="flex flex-col gap-3 min-h-0 h-full" data-testid="masking-tab">
      <Toolbar
        testId="masking-toolbar"
        filters={
          <>
            <div className="w-64 shrink-0">
              <Select ariaLabel={t('masking.target')} testId="masking-target" value={target} onChange={(v) => { setTarget(v); setVerified(null); }} options={targetOptions} />
            </div>
            {ee && current && (
              <span className="inline-flex items-center gap-1">
                <StatusBadge tone={current.direct_apply ? 'ok' : 'info'} label={current.direct_apply ? t('masking.modeDirect') : t('masking.modeExport')} testId="masking-mode" />
                <InfoHint text={current.direct_apply ? t('masking.modeDirectHint') : t('masking.modeExportHint')} />
              </span>
            )}
            {ee && current && canEdit && (
              <Btn size="sm" onClick={() => setCred(current)} testId="masking-cred">
                <KeyRound className="w-3.5 h-3.5" /> {t('masking.credentials')}
              </Btn>
            )}
          </>
        }
        meta={
          <span className="inline-flex items-center gap-1 text-sm text-muted" data-testid="masking-available">
            <span className="truncate">{availability}</span>
            <InfoHint text={t('masking.availableInfo')} guide="using/assurance/sensitive-data/" />
          </span>
        }
        actions={
          ee ? (
            <span className="inline-flex items-center gap-3">
              <MetaList
                testId="masking-stats"
                items={[
                  { label: t('masking.stats.applied'), value: <span className="tabular-nums">{counts.applied}</span> },
                  { label: t('masking.stats.drift'), value: counts.drift ? <StatusBadge tone="danger" label={String(counts.drift)} /> : <span className="tabular-nums">0</span> },
                ]}
              />
              <RowActions
                testId="masking-more"
                items={[{ id: 'evidence', label: t('masking.evidenceCsv'), icon: Download, href: `${API}/evidence${qs({ target, format: 'csv' })}`, download: true, testId: 'masking-evidence-csv' }]}
              />
            </span>
          ) : undefined
        }
      />
      {!ee && (
        <div data-keep-visible>
          <Notice testId="masking-ce-locked">
            <span className="inline-flex flex-wrap items-center gap-2">
              <StatusBadge tone="info" dot={false} label={t('masking.enterprise')} />
              {t('masking.ceLocked')}
            </span>
          </Notice>
        </div>
      )}

      <Toolbar
        segmented={<SegmentedFilter label={t('masking.subsLabel')} value={sub} onChange={(v) => setSub(v as Sub)} options={subOptions} testId="masking-subs" />}
        search={sub === 'suggestions' && suggestions.length > 0 ? { value: q, onChange: setQ, placeholder: t('masking.searchPh'), label: t('masking.searchPh'), testId: 'masking-search', widthClass: 'w-60' } : undefined}
        meta={sub === 'suggestions' && q ? t('masking.searchCount', { n: shownSugg.length, total: suggestions.length }) : undefined}
        actions={viewActions}
      />

      {/* An empty suggestions list keeps the card as tall as its message, so the setup lists below stay next to it. */}
      <div className={`${emptySugg ? 'shrink-0' : 'flex-1 min-h-0'} overflow-auto rounded-lg border border-border bg-surface custom-scrollbar`} data-testid={`masking-panel-${sub}`}>
        {sub === 'suggestions' &&
          (sugg.loading ? (
            <SkeletonTable rows={6} />
          ) : sugg.error ? (
            <ErrorBox error={sugg.error} onRetry={sugg.reload} />
          ) : !suggestions.length ? (
            <div role="status" data-testid={setupCaps.length > 0 ? 'masking-empty-why' : 'masking-empty'} data-reason={setupCaps.length > 0 ? 'setup' : onlyDown ? 'unreachable' : 'none'}>
              <EmptyState
                title={
                  setupCaps.length > 0
                    ? t('masking.noSuggestionsNeedsSetup', { list: Array.from(new Set(setupCaps.map((c) => c.target_name))).join(', ') })
                    : onlyDown
                    ? t('masking.noSuggestionsUnreachable', { list: Array.from(new Set(downCaps.map((c) => c.target_name))).join(', ') })
                    : t(sugg.data?.availability && sugg.data.availability.scan_findings === 0 && sugg.data.availability.log_only_columns > 0 ? 'masking.noSuggestionsLogOnly' : 'masking.noSuggestions')
                }
                action={
                  <a className="text-sm text-primary hover:underline" href="/assurance/sensitive?tab=sources" data-testid="masking-go-sources">
                    {t('masking.goSources')}
                  </a>
                }
              />
            </div>
          ) : (
            <DataTable
              dense
              stickyHeader
              rows={shownSugg}
              rowKey={skey}
              rowTestId="masking-suggestion-row"
              // Several columns of one table collapse behind the first; the count opens them.
              groupBy={{ key: (x) => `${x.target_id}|${x.db}|${x.schema}|${x.table}`, minSize: 3 }}
              selectable={
                ee && canEdit
                  ? {
                      isSelected: (x) => !!sel[skey(x)],
                      onToggleRow: (x) => setSel({ ...sel, [skey(x)]: !sel[skey(x)] }),
                      isDisabled: (x) => !x.supported || !!x.existing_rule,
                      allSelected: shownSugg.some((x) => x.supported && !x.existing_rule) && shownSugg.every((x) => !x.supported || !!x.existing_rule || sel[skey(x)]),
                      onToggleAll: () => {
                        const pick = shownSugg.filter((x) => x.supported && !x.existing_rule);
                        const all = pick.every((x) => sel[skey(x)]);
                        const next = { ...sel };
                        pick.forEach((x) => (next[skey(x)] = !all));
                        setSel(next);
                      },
                    }
                  : undefined
              }
              columns={[
                { key: 'column', header: t('masking.col.column'), render: (x) => <Two mono main={colName(x)} sub={x.data_type} /> },
                { key: 'target', header: t('masking.col.target'), render: (x) => <Two main={x.target_name} sub={maskEngine(x.engine)} /> },
                { key: 'label', header: t('masking.col.label'), render: (x) => <StatusBadge tone={statusTone(x.level)} label={x.label} title={t(`assurance.severity.${x.level}`)} /> },
                { key: 'confidence', header: t('masking.col.confidence'), className: 'tabular-nums', render: (x) => (x.confidence >= 0 ? fmtPct(x.confidence, 0) : '—') },
                {
                  key: 'mask',
                  header: t('masking.col.mask'),
                  render: (x) => (
                    <span className="flex flex-col items-start gap-1">
                      {x.supported ? maskText(t, x.func, x.params) : <StatusBadge status="unsupported" label={t('masking.unsupported')} />}
                      {x.existing_rule ? (
                        <StatusBadge tone={ruleTone(x.rule_status || '')} label={t(`masking.status.${x.rule_status || 'draft'}`)} />
                      ) : x.method === 'view' ? (
                        <StatusBadge tone="warn" dot={false} label={t('masking.methodShort.view')} title={t('masking.method.view')} />
                      ) : null}
                    </span>
                  ),
                },
                { key: 'why', header: t('masking.col.why'), className: 'hidden xl:table-cell text-muted', headerClassName: 'hidden xl:table-cell', render: (x) => <span className="block max-w-[360px] truncate" title={(locale === 'en' && x.why_en) || x.why}>{(locale === 'en' && x.why_en) || x.why}</span> },
              ]}
            />
          ))}

        {sub === 'rules' &&
          ee &&
          (rules.loading ? (
            <SkeletonTable rows={6} />
          ) : rules.error ? (
            <ErrorBox error={rules.error} onRetry={rules.reload} />
          ) : (
            <DataTable
              dense
              stickyHeader
              rows={ruleList}
              rowKey={(r) => r.id}
              rowTestId="masking-rule"
              emptyTitle={t('masking.noRules')}
              selectable={
                canEdit
                  ? {
                      isSelected: (r) => !!selRules[r.id],
                      onToggleRow: (r) => setSelRules({ ...selRules, [r.id]: !selRules[r.id] }),
                      isDisabled: (r) => isApplied(r),
                      allSelected: ruleList.some((r) => !isApplied(r)) && ruleList.every((r) => isApplied(r) || selRules[r.id]),
                      onToggleAll: () => {
                        const pick = ruleList.filter((r) => !isApplied(r));
                        const all = pick.every((r) => selRules[r.id]);
                        const next = { ...selRules };
                        pick.forEach((r) => (next[r.id] = !all));
                        setSelRules(next);
                      },
                    }
                  : undefined
              }
              rowActions={(r) => {
                const applied = isApplied(r);
                return (
                  <span className="inline-flex items-center gap-1">
                    <Btn size="sm" loading={previewBusy === r.id} onClick={() => doPreview(r.id)} testId={`masking-preview-${r.id}`}>
                      <Eye className="w-3.5 h-3.5" /> {t('masking.preview')}
                    </Btn>
                    {canEdit && (
                      <RowActions
                        testId={`masking-rule-more-${r.id}`}
                        items={[
                          { id: 'apply', label: exportOnly(r.target_id) ? t('masking.exportDDL') : t('masking.apply'), icon: Play, hidden: applied, onSelect: () => setPwFor({ kind: 'apply', ids: [r.id] }), testId: `masking-apply-${r.id}` },
                          { id: 'rollback', label: t('masking.rollback'), icon: RotateCcw, hidden: !applied, danger: true, onSelect: () => void startRollback(r.id, r.method), testId: `masking-rollback-${r.id}` },
                          { id: 'edit', label: t('masking.edit'), icon: Pencil, hidden: applied, onSelect: () => setEdit(r), testId: `masking-edit-${r.id}` },
                          { id: 'delete', label: t('masking.delete'), icon: Trash2, danger: true, hidden: applied && r.status !== 'drift', onSelect: () => setDelFor(r), testId: `masking-delete-${r.id}` },
                        ]}
                      />
                    )}
                  </span>
                );
              }}
              columns={[
                { key: 'column', header: t('masking.col.column'), render: (r) => <Two mono main={colName(r)} sub={t(`masking.methodShort.${r.method}`)} /> },
                { key: 'target', header: t('masking.col.target'), render: (r) => <Two main={r.target_name} sub={maskEngine(r.engine)} /> },
                { key: 'mask', header: t('masking.col.mask'), render: (r) => maskText(t, r.func, r.params) },
                {
                  key: 'status',
                  header: t('masking.col.status'),
                  render: (r) => (
                    <span className="flex flex-col items-start gap-0.5">
                      <StatusBadge tone={ruleTone(r.status)} label={t(`masking.status.${r.status}`)} title={r.last_error ? pickText(locale, r.last_error, r.last_error_en) : undefined} />
                      {r.last_error && <span className="block max-w-[280px] truncate text-xs text-muted" title={pickText(locale, r.last_error, r.last_error_en)}>{pickText(locale, r.last_error, r.last_error_en)}</span>}
                    </span>
                  ),
                },
                { key: 'applied', header: t('masking.v139.active.col.applied'), render: (r) => (r.applied_at ? <Two main={r.applied_by || '—'} sub={fmtTime(r.applied_at)} /> : <span className="text-muted">—</span>) },
              ]}
            />
          ))}

        {sub === 'active' &&
          ee &&
          (active.loading && !verified ? (
            <SkeletonTable rows={6} />
          ) : active.error ? (
            <ErrorBox error={active.error} onRetry={active.reload} />
          ) : !activeRows.length ? (
            <p className="p-4 text-sm text-muted" role="status" data-testid="masking-active-empty">{t('masking.v139.active.empty')}</p>
          ) : (
            <DataTable
              dense
              stickyHeader
              testId="masking-active-table"
              rows={activeRows}
              rowKey={(a) => a.rule_id}
              rowTestId="masking-active-row"
              rowActions={
                canEdit
                  ? (a) => (
                      <Btn size="sm" variant="danger" onClick={() => void startRollback(a.rule_id, a.method)} testId={`masking-active-undo-${a.rule_id}`}>
                        <RotateCcw className="w-3.5 h-3.5" /> {t('masking.rollback')}
                      </Btn>
                    )
                  : undefined
              }
              columns={[
                { key: 'source', header: t('masking.v139.active.col.source'), render: (a) => <Two main={a.target_name} sub={a.db ? `${maskEngine(a.engine)}, ${a.db}` : maskEngine(a.engine)} /> },
                { key: 'object', header: t('masking.v139.active.col.object'), className: 'font-mono break-all', render: (a) => colName(a) },
                {
                  key: 'driver',
                  header: t('masking.v139.active.col.driver'),
                  render: (a) => <Two main={<StatusBadge tone="neutral" dot={false} label={t(`masking.v139.driver.${a.driver}`)} />} sub={a.access > 0 ? t('masking.v139.active.access', { n: a.access }) : undefined} />,
                },
                { key: 'mask', header: t('masking.col.mask'), render: (a) => maskText(t, a.func, a.params) },
                { key: 'applied', header: t('masking.v139.active.col.applied'), render: (a) => <Two main={a.applied_by || '—'} sub={a.applied_at ? fmtTime(a.applied_at) : undefined} /> },
                { key: 'state', header: t('masking.v139.active.col.state'), render: (a) => <Two main={<StatusBadge tone={ruleTone(a.status)} label={t(`masking.status.${a.status}`)} />} sub={a.checked_at ? t('masking.lastCheck', { at: fmtTime(a.checked_at) }) : undefined} /> },
                {
                  key: 'live',
                  header: t('masking.v139.active.col.live'),
                  render: (a) => (
                    <Two
                      main={<StatusBadge tone={LIVE_TONE[a.live || ''] || 'neutral'} label={t(`masking.v139.active.live.${a.live || 'unchecked'}`)} title={a.live_error ? pickText(locale, a.live_error, a.live_error_en) : undefined} />}
                      sub={a.live_error ? (
                        <span className="block max-w-[240px]">
                          <span className="block truncate">{pickText(locale, a.live_error, a.live_error_en)}</span>
                          {a.live_error_detail && (
                            <Disclosure summary={t('masking.col.detail')} testId="masking-live-detail">
                              <span className="block break-words font-mono">{a.live_error_detail}</span>
                            </Disclosure>
                          )}
                        </span>
                      ) : undefined}
                    />
                  ),
                },
              ]}
            />
          ))}

        {sub === 'exposure' && ee && (
          <div className="p-3 grid gap-3 lg:grid-cols-2">
            {drift.loading ? (
              <SkeletonTable rows={4} />
            ) : !drift.data?.items?.length ? (
              <p className="text-sm text-muted">{t('masking.neverChecked')}</p>
            ) : (
              drift.data.items.map((d) => (
                <Panel
                  key={d.target_id + d.db}
                  title={
                    <span className="inline-flex items-center gap-2">
                      {d.target_name}
                      {d.db && <StatusBadge tone="neutral" dot={false} label={d.db} />}
                    </span>
                  }
                  subtitle={t('masking.lastCheck', { at: fmtTime(d.checked_at) })}
                  bodyClassName="p-3 space-y-3"
                >
                  {!d.ok && (
                    <div className="flex items-start gap-2 text-sm">
                      <StatusBadge tone="danger" label={t('masking.catalogUnread')} />
                      <span className="min-w-0 break-words">{pickText(locale, d.error, d.error_en)}</span>
                    </div>
                  )}
                  <div>
                    <div className="text-sm font-medium mb-1">{t('masking.driftFindings')}</div>
                    {!d.findings.length ? (
                      <StatusBadge tone="ok" label={t('masking.noDrift')} />
                    ) : (
                      <ul className="text-sm space-y-1">
                        {d.findings.map((f, i) => (
                          <li key={i} className="flex flex-wrap items-center gap-2">
                            <StatusBadge tone={f.kind === 'adopted' ? 'ok' : 'danger'} label={findingLabel(f.kind)} />
                            <span className="font-mono">{f.column || f.principal}</span>
                            <span className="text-muted">{pickText(locale, f.detail, f.detail_en)}</span>
                          </li>
                        ))}
                      </ul>
                    )}
                  </div>
                  <div>
                    <div className="text-sm font-medium mb-1">
                      {t('masking.exemptionsNow')} ({d.exemptions.length})
                    </div>
                    <div className="max-h-48 overflow-auto">
                      <DataTable
                        dense
                        rows={d.exemptions}
                        rowKey={(e, i) => `${e.principal}|${e.kind}|${i}`}
                        emptyTitle={t('masking.none')}
                        columns={[
                          { key: 'principal', header: t('masking.col.principal'), className: 'font-mono break-all' },
                          { key: 'kind', header: t('masking.col.kind'), render: (e) => t(`masking.exKind.${e.kind}`) },
                          { key: 'scope', header: t('masking.col.scope'), className: 'text-muted', render: (e) => <Two main={e.scope} sub={e.object} /> },
                        ]}
                      />
                    </div>
                  </div>
                </Panel>
              ))
            )}
            <p className="text-xs text-muted lg:col-span-2">
              {t('masking.limitsTitle')}
              <InfoHint text={t('masking.limits')} className="ml-1" />
            </p>
          </div>
        )}

        {sub === 'history' &&
          ee &&
          (events.loading ? (
            <SkeletonTable rows={6} />
          ) : (
            <DataTable
              dense
              stickyHeader
              rows={(events.data?.events || []).slice(0, 200)}
              rowKey={(e) => e.id}
              rowTestId="masking-history-row"
              // The same action by the same person with the same outcome collapses into its latest entry.
              groupBy={{ key: (e) => `${e.action}|${e.actor}|${e.outcome}` }}
              columns={[
                { key: 'at', header: t('masking.col.at'), className: 'whitespace-nowrap', render: (e) => fmtTime(e.at) },
                { key: 'action', header: t('masking.col.action'), render: (e) => actionLabel(e.action) },
                { key: 'actor', header: t('masking.col.actor') },
                { key: 'outcome', header: t('masking.col.status'), render: (e) => <StatusBadge tone={e.outcome === 'success' ? 'ok' : 'danger'} label={outcomeLabel(e.outcome)} /> },
                {
                  key: 'detail',
                  header: t('masking.col.detail'),
                  render: (e) => (
                    <span className="block max-w-[420px] truncate font-mono text-xs" title={eventDetail(e, locale, findingLabel, t('masking.history.noDetail'))}>
                      {eventDetail(e, locale, findingLabel, e.outcome === 'success' ? '—' : t('masking.history.noDetail'))}
                    </span>
                  ),
                },
              ]}
            />
          ))}
      </div>

      {setupCaps.length > 0 && (
        <details className="shrink-0 border-t border-border pt-2 group" data-testid="masking-needs-setup">
          <summary className="flex cursor-pointer list-none items-center gap-2 text-sm font-medium text-foreground">
            <StatusBadge tone="warn" label={String(setupCaps.length)} />
            {t('masking.needsSetup.title')}
            <InfoHint text={t('masking.needsSetup.info')} />
          </summary>
          <ul className="mt-1 max-h-24 space-y-1 overflow-auto text-sm">
            {setupCaps.map((c) => {
              const reason = (locale === 'en' && c.reason_en) || c.reason || '';
              const fix = (locale === 'en' && c.fix_en) || c.fix || '';
              const known = targetList.find((x) => x.target_id === c.target_id);
              return (
                <li key={`${c.target_id}|${c.db}`} className="flex items-center gap-2" data-testid="masking-needs-setup-row">
                  {capWhere(c)}
                  <span className="min-w-0 flex-1 truncate" title={[reason, fix].filter(Boolean).join('\n')}>
                    {reason}
                    {fix ? <span className="text-muted"> {fix}</span> : null}
                  </span>
                  {c.needs_restart && <StatusBadge tone="warn" label={t('masking.needsSetup.restart')} />}
                  {ee && canEdit && (
                    <Btn size="sm" onClick={() => setCred(known || { target_id: c.target_id, name: c.target_name, engine: c.engine, supported: true, method: c.method, direct_apply: false, masking_user: '', rules: 0, applied: 0, drift: 0 })} testId="masking-needs-setup-cred">
                      <KeyRound className="w-3.5 h-3.5" /> {t('masking.credentials')}
                    </Btn>
                  )}
                </li>
              );
            })}
          </ul>
        </details>
      )}

      {downCaps.length > 0 && (
        <details className="shrink-0 border-t border-border pt-2" data-testid="masking-unreachable">
          <summary className="flex cursor-pointer list-none items-center gap-2 text-sm font-medium text-foreground">
            <StatusBadge tone="danger" label={String(downCaps.length)} />
            {t('masking.unreachable.title')}
            <InfoHint text={t('masking.unreachable.info')} />
          </summary>
          <ul className={`mt-1 space-y-1 text-sm ${allDown ? 'max-h-[40vh] overflow-auto' : ''}`}>
            {(allDown ? downCaps : downCaps.slice(0, DOWN_ROWS)).map((c) => {
              const reason = (locale === 'en' && c.reason_en) || c.reason || '';
              const fix = (locale === 'en' && c.fix_en) || c.fix || '';
              return (
                <li key={`${c.target_id}|${c.db}`} className="flex flex-wrap items-center gap-2" data-testid="masking-unreachable-row">
                  {capWhere(c)}
                  <span className="min-w-0 flex-1 truncate" title={[reason, fix].filter(Boolean).join('\n')}>{reason}</span>
                  {c.detail && (
                    <Disclosure summary={t('masking.col.detail')} className="basis-full" testId="masking-unreachable-detail">
                      <span className="block break-words font-mono">{c.detail}</span>
                    </Disclosure>
                  )}
                </li>
              );
            })}
          </ul>
          {downCaps.length > DOWN_ROWS && (
            <button type="button" className="mt-1 text-xs text-primary hover:underline" onClick={() => setAllDown((v) => !v)} data-testid="masking-unreachable-more">
              {allDown ? t('masking.unreachable.less') : t('masking.unreachable.more', { n: downCaps.length - DOWN_ROWS })}
            </button>
          )}
        </details>
      )}

      {preview && (
        <Modal
          open
          wide
          onClose={() => setPreview(null)}
          title={`${t('masking.previewTitle')}: ${colName(preview.rule)}`}
          footer={
            <>
              <Btn onClick={() => setPreview(null)}>{t('masking.close')}</Btn>
              {canEdit && preview.rule.status !== 'applied' && preview.rule.status !== 'exported' && (
                <Btn
                  variant="primary"
                  disabled={!!preview.plan.blocked}
                  onClick={() => setPwFor({ kind: 'apply', ids: [preview.rule.id], access: (preview.access || []).filter((a) => accSel[a.text]).map((a) => a.text) })}
                  testId="masking-preview-apply"
                >
                  <Play className="w-3.5 h-3.5" /> {preview.direct_apply ? t('masking.apply') : t('masking.exportDDL')}
                </Btn>
              )}
            </>
          }
        >
          <div className="flex flex-wrap items-center gap-2 text-sm">
            <StatusBadge tone={preview.direct_apply ? 'ok' : 'info'} label={preview.direct_apply ? t('masking.modeDirect') : t('masking.modeExport')} />
            <StatusBadge tone="neutral" dot={false} label={t(`masking.methodShort.${preview.plan.method}`)} title={t(`masking.method.${preview.plan.method}`)} />
          </div>
          {!preview.direct_apply && <p className="text-xs text-muted" data-keep-visible>{t('masking.applyExportNote')}</p>}
          <CmdList title={t('masking.applyCmds')} lines={preview.apply} />
          <CmdList title={t('masking.rollbackCmds')} lines={preview.rollback} />
          <div className="grid gap-3 md:grid-cols-2">
            <div>
              <div className="text-sm font-medium mb-1">{t('masking.warnings')}</div>
              {preview.plan.blocked ? (
                <div className="mb-1" data-testid="masking-blocked">
                  <Notice>{(locale === 'en' && preview.plan.blocked_en) || preview.plan.blocked}</Notice>
                </div>
              ) : null}
              <ul className="text-sm list-disc pl-4 space-y-0.5">
                {[
                  ...(locale === 'en' && preview.plan.warnings_en?.length ? preview.plan.warnings_en : preview.plan.warnings),
                  ...(preview.role_warnings || []).map((w) => w.split('\x1f')[locale === 'en' ? 1 : 0] || w),
                  ...(locale === 'en' && preview.preflight_en?.length ? preview.preflight_en : preview.preflight),
                ].map((w, i) => (
                  <li key={i}>{locale === 'en' ? maskingPlaceholdersEN(w) : w}</li>
                ))}
              </ul>
              <MetaList className="mt-2" layout="grid" items={[{ label: t('masking.lock'), value: pickText(locale, preview.plan.lock, preview.plan.lock_en) }]} />
            </div>
            <div>
              <div className="text-sm font-medium mb-1">{t('masking.exemptionsNow')}</div>
              {preview.catalog_note ? (
                <Notice>{pickText(locale, preview.catalog_note, preview.catalog_note_en)}</Notice>
              ) : !preview.exemptions.length ? (
                <div className="text-xs text-muted">{t('masking.none')}</div>
              ) : (
                <div className="max-h-32 overflow-auto">
                  <DataTable
                    dense
                    rows={preview.exemptions}
                    rowKey={(e, i) => `${e.principal}|${e.kind}|${i}`}
                    columns={[
                      { key: 'principal', header: t('masking.col.principal'), className: 'font-mono break-all' },
                      { key: 'kind', header: t('masking.col.kind'), render: (e) => t(`masking.exKind.${e.kind}`) },
                      { key: 'scope', header: t('masking.col.scope'), className: 'text-muted' },
                    ]}
                  />
                </div>
              )}
            </div>
          </div>
          {preview.plan.method === 'view' && preview.rule.engine === 'postgresql' && preview.rule.status !== 'applied' && (
            <div data-testid="masking-access">
              <div className="flex items-center gap-1 text-sm font-medium mb-1">
                {t('masking.v139.access.title')}
                <InfoHint text={t('masking.v139.access.info')} />
              </div>
              {!preview.access?.length ? (
                <div className="text-xs text-muted" role="status">{t('masking.v139.access.none')}</div>
              ) : (
                <ul className="space-y-1">
                  {preview.access.map((a) => (
                    <li key={a.text}>
                      <label className="flex items-start gap-2 text-xs font-mono break-all">
                        <input type="checkbox" className="mt-0.5" checked={!!accSel[a.text]} onChange={(e) => setAccSel({ ...accSel, [a.text]: e.target.checked })} data-testid={`masking-access-${a.kind}`} /> {a.text}
                      </label>
                    </li>
                  ))}
                </ul>
              )}
              {(preview.access_notes || []).map((n, i) => (
                <Notice key={i}>{n.split('\x1f')[locale === 'en' ? 1 : 0] || n}</Notice>
              ))}
            </div>
          )}
          {!!preview.access_undo?.length && <CmdList title={t('masking.v139.access.undoTitle')} lines={preview.access_undo} />}
          <CmdList title={t('masking.grants')} lines={(locale === 'en' && preview.plan.grants_en?.length ? preview.plan.grants_en : preview.plan.grants).map((g) => (locale === 'en' ? maskingPlaceholdersEN(g) : g))} />
        </Modal>
      )}

      {pwFor && (
        <Modal
          open
          onClose={() => { setPwFor(null); setPw(''); }}
          title={pwFor.kind === 'rollback' ? t('masking.rollback') : pwFor.kind === 'bulk' ? t('masking.applySelected', { n: pwFor.ids.length }) : pwExport ? t('masking.exportDDL') : t('masking.apply')}
          footer={
            <>
              <Btn onClick={() => { setPwFor(null); setPw(''); }}>{t('masking.cancel')}</Btn>
              <Btn variant={pwFor.kind === 'rollback' ? 'danger' : 'primary'} loading={busy} disabled={!pw} onClick={confirmPw} testId="masking-confirm">
                {pwFor.kind === 'rollback' ? t('masking.rollback') : pwExport ? t('masking.exportDDL') : t('masking.apply')}
              </Btn>
            </>
          }
        >
          {pwExport && <p className="text-xs text-muted mb-2" data-keep-visible>{t('masking.exportConfirmNote')}</p>}
          {pwExportAll && pwFor.kind === 'rollback' && <p className="text-xs text-muted mb-2" data-keep-visible>{t('masking.exportRollbackNote')}</p>}
          {!!pwFor.access?.length && <CmdList title={t('masking.v139.access.title')} lines={pwFor.access} />}
          {!!pwFor.undo?.length && <CmdList title={t('masking.v139.access.undoTitle')} lines={pwFor.undo} />}
          <Field label={t('masking.password')} required hint={t('masking.passwordHint')}>
            <TextInput type="password" autoComplete="current-password" value={pw} onChange={(e) => setPw(e.target.value)} onKeyDown={(e) => { if (e.key === 'Enter' && pw) void confirmPw(); }} autoFocus />
          </Field>
        </Modal>
      )}

      {delFor && (
        <Modal
          open
          onClose={() => setDelFor(null)}
          title={t('masking.deleteTitle')}
          footer={
            <>
              <Btn onClick={() => setDelFor(null)}>{t('masking.cancel')}</Btn>
              <Btn variant="danger" loading={busy} onClick={() => void del(delFor.id)} testId="masking-delete-confirm">
                <Trash2 className="w-3.5 h-3.5" /> {t('masking.delete')}
              </Btn>
            </>
          }
        >
          <p className="text-sm">{t('masking.deleteConfirm', { col: colName(delFor), target: delFor.target_name || delFor.target_id })}</p>
          <p className="text-xs text-muted mt-2" data-keep-visible>{t('masking.deleteNote')}</p>
        </Modal>
      )}

      {cred && <CredModal target={cred} onClose={() => setCred(null)} onSaved={async () => { setCred(null); await Promise.all([targets.reload(), sugg.reload()]); }} />}
      {edit && <EditModal rule={edit} onClose={() => setEdit(null)} onSaved={async () => { setEdit(null); await rules.reload(); }} />}
    </div>
  );
}

function CredModal({ target, onClose, onSaved }: { target: Target; onClose: () => void; onSaved: () => void }) {
  const { t, locale } = useI18n();
  const toast = useToast();
  const [missing, setMissing] = useState<{ message: string; message_en: string }[]>([]);
  const [u, setU] = useState(target.masking_user || '');
  const [p, setP] = useState('');
  const [own, setOwn] = useState('');
  const [busy, setBusy] = useState(false);
  const grants = useApi<{ lines: string[]; lines_en?: string[] }>(`${API}/targets/${encodeURIComponent(target.target_id)}/grant-script`);
  const [reuse, setReuse] = useState(!!target.reuse_scan_user);
  const setReuseScan = async (on: boolean) => {
    if (!own) { toast(t('masking.v139.reuse.needPw'), 'error'); return; }
    setBusy(true);
    const r = await apiCallRaw('PUT', `${API}/targets/${encodeURIComponent(target.target_id)}/reuse-scan-user`, { enabled: on, current_password: own });
    setBusy(false);
    if (!r.ok) { toast(errText(r), 'error'); return; }
    setReuse(on);
    if (r.json?.missing?.length) { setMissing(r.json.missing); toast(t('masking.credMissing'), 'error'); return; }
    toast(t('masking.v139.reuse.saved'), 'success');
  };
  const save = async () => {
    setBusy(true);
    const r = await apiCallRaw('PUT', `${API}/targets/${encodeURIComponent(target.target_id)}/credentials`, { username: u, password: p, current_password: own });
    setBusy(false);
    if (!r.ok) { toast(errText(r), 'error'); return; }
    if (r.json?.missing?.length) { setMissing(r.json.missing); toast(t('masking.credMissing'), 'error'); return; }
    toast(t('masking.credSaved'), 'success');
    onSaved();
  };
  const clear = async () => {
    const r = await apiCallRaw('DELETE', `${API}/targets/${encodeURIComponent(target.target_id)}/credentials`);
    if (!r.ok) { toast(errText(r), 'error'); return; }
    toast(t('masking.credCleared'), 'success');
    onSaved();
  };
  return (
    <Modal open onClose={onClose} title={`${t('masking.credTitle')}: ${target.name}`}
      footer={<>{target.direct_apply && <Btn variant="danger" onClick={clear}>{t('masking.clear')}</Btn>}<Btn onClick={onClose}>{t('masking.cancel')}</Btn><Btn variant="primary" loading={busy} disabled={!u || !p || !own} onClick={save}>{t('masking.save')}</Btn></>}>
      <label className="flex items-center gap-2 text-sm">
        <input type="checkbox" checked={reuse} disabled={busy} onChange={(e) => void setReuseScan(e.target.checked)} data-testid="masking-reuse-scan" /> {t('masking.v139.reuse.label')}
        <InfoHint text={t('masking.v139.reuse.info')} />
      </label>
      <Field label={t('masking.username')} required hint={t('masking.credBody')}><TextInput value={u} onChange={(e) => setU(e.target.value)} autoComplete="off" disabled={reuse} /></Field>
      <Field label={t('masking.dbPassword')} required><TextInput type="password" value={p} onChange={(e) => setP(e.target.value)} autoComplete="new-password" /></Field>
      <Field label={t('masking.password')} required hint={t('masking.passwordHint')}><TextInput type="password" value={own} onChange={(e) => setOwn(e.target.value)} autoComplete="current-password" /></Field>
      {missing.length > 0 && (
        <div className="space-y-1 text-sm" data-testid="masking-cred-missing">
          <StatusBadge tone="danger" label={t('masking.credMissing')} />
          <ul className="list-disc pl-4 text-xs">{missing.map((m, i) => <li key={i}>{locale === 'en' ? m.message_en : m.message}</li>)}</ul>
          <Btn size="sm" onClick={onSaved}>{t('masking.close')}</Btn>
        </div>
      )}
      <CmdList title={t('masking.grantScript')} lines={((locale === 'en' && grants.data?.lines_en?.length) ? grants.data.lines_en : grants.data?.lines || []).map((g) => (locale === 'en' ? maskingPlaceholdersEN(g) : g))} />
    </Modal>
  );
}

function EditModal({ rule, onClose, onSaved }: { rule: Rule; onClose: () => void; onSaved: () => void }) {
  const { t } = useI18n();
  const toast = useToast();
  const [f, setF] = useState<Func>(rule.func);
  const [p, setP] = useState<Params>(rule.params || {});
  const [roles, setRoles] = useState((rule.params?.masked_roles || []).join(', '));
  const [labelOnly, setLabelOnly] = useState(!!rule.params?.label_only);
  const save = async () => {
    const params = { ...p, masked_roles: roles.split(',').map((x) => x.trim()).filter(Boolean), label_only: labelOnly };
    const r = await apiCallRaw('PUT', `${API}/rules/${rule.id}`, { func: f, params });
    if (!r.ok) { toast(errText(r), 'error'); return; }
    onSaved();
  };
  const num = (k: keyof Params) => (e: React.ChangeEvent<HTMLInputElement>) => setP({ ...p, [k]: Number(e.target.value) || 0 });
  return (
    <Modal open onClose={onClose} title={`${t('masking.editTitle')}: ${colName(rule)}`}
      footer={<><Btn onClick={onClose}>{t('masking.cancel')}</Btn><Btn variant="primary" onClick={save}>{t('masking.save')}</Btn></>}>
      <Field label={t('masking.col.mask')}>
        <Select value={f} onChange={(v) => setF(v as Func)} options={(['full', 'partial', 'email', 'random', 'year', 'null'] as Func[]).map((x) => ({ value: x, label: t(`masking.func.${x}`) }))} />
      </Field>
      {f === 'partial' && (
        <div className="grid grid-cols-3 gap-2">
          <Field label={t('masking.prefix')}><TextInput type="number" min={0} max={64} value={p.prefix ?? 0} onChange={num('prefix')} /></Field>
          <Field label={t('masking.suffix')}><TextInput type="number" min={0} max={64} value={p.suffix ?? 0} onChange={num('suffix')} /></Field>
          <Field label={t('masking.pad')}><TextInput value={p.pad ?? '****'} onChange={(e) => setP({ ...p, pad: e.target.value })} /></Field>
        </div>
      )}
      {f === 'random' && (
        <div className="grid grid-cols-2 gap-2">
          <Field label={t('masking.min')}><TextInput type="number" value={p.min ?? 0} onChange={num('min')} /></Field>
          <Field label={t('masking.max')}><TextInput type="number" value={p.max ?? 0} onChange={num('max')} /></Field>
        </div>
      )}
      {rule.engine === 'postgresql' && (
        <>
          <Field label={t('masking.maskedRoles')} hint={t(rule.method === 'view' ? 'masking.v139.maskedRolesHintView' : rule.method === 'columnmask' ? 'masking.v139.maskedRolesHintColumnmask' : 'masking.maskedRolesHint')}><TextInput value={roles} onChange={(e) => setRoles(e.target.value)} /></Field>
          {rule.method === 'native' && <label className="flex items-center gap-2 text-xs"><input type="checkbox" checked={labelOnly} onChange={(e) => setLabelOnly(e.target.checked)} data-testid="masking-label-only" /> {t('masking.labelOnly')}</label>}
        </>
      )}
    </Modal>
  );
}
