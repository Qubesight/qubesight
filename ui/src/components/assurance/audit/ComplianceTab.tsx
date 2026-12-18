// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Audit -> Compliance (Enterprise, audit_export). Pick frameworks and a period and prepare the report: in the background every control's
// evidence report is counted (the same number as the reports screen), exceptions are found and the PDF is laid out. The result shows the
// framework percentages, the control table (linked to the evidence report with the same filter) and an on-screen preview of the PDF pages
// (same result, same numbers). Past reports are a second view.

import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { Check, ChevronDown, ChevronUp, FileCheck2, Loader2, Settings2 } from 'lucide-react';
import { useI18n } from '@/i18n';
import { fmtDay } from '@/lib/format';
import { useAuth } from '@/lib/auth';
import { useToast } from '@/components/ui/Toast';
import { Card, CardHeader } from '@/components/ui/Card';
import EmptyState from '@/components/ui/EmptyState';
import InfoHint from '@/components/ui/InfoHint';
import MetaList from '@/components/ui/MetaList';
import Notice from '@/components/ui/Notice';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import StatusBadge from '@/components/ui/StatusBadge';
import { useSubTab } from '@/components/shell/SubTabs';
import { Btn, BtnLink, ErrorBox, Field, Modal, Select, TextInput, Toggle, apiCall, apiGet, fmtNum, useApi } from '../shared';
import { FIT_COL, FitPanel } from '../fit';
import LocalModelNotice from '@/components/ui/LocalModelNotice';
import History from './compliance/History';
import Preview from './compliance/Preview';
import BundleButton from './compliance/BundleButton';
import Customize from './compliance/Customize';
import NoteModal from './compliance/NoteModal';
import { ControlTable, SummaryBlock } from './compliance/Results';
import { BASE, periodFirstDay, periodFromParams, periodLastDay, type Catalog, type CatalogControl, type ControlResult, type PagesDoc, type ResultDoc, type Run, type RunNote, type StepId } from './compliance/types';

const STEPS: StepId[] = ['sources', 'evidence', 'bundle', 'summary', 'pdf', 'save'];
const SUBS = ['report', 'history'];
type Preset = '30' | '90' | '365' | 'custom';

export default function ComplianceTab() {
  const { t, locale } = useI18n();
  const { user } = useAuth();
  const toast = useToast();
  const isAdmin = user?.role === 'admin';
  const [sub, setSub] = useSubTab(SUBS);
  const cat = useApi<Catalog>(`${BASE}/frameworks`);
  const runs = useApi<{ items: Run[]; keep_runs: number }>(`${BASE}/runs`, 15000);

  const [sel, setSel] = useState<string[] | null>(null);
  const [preset, setPreset] = useState<Preset>('30');
  const [from, setFrom] = useState('');
  const [to, setTo] = useState('');
  const [org, setOrg] = useState<string | null>(null);
  const [servers, setServers] = useState<string[]>([]);
  const [ai, setAi] = useState(true);
  const [withEvents, setWithEvents] = useState(false);
  // Report language: the interface language unless picked explicitly (never an older run's language).
  const [langSel, setLangSel] = useState<'tr' | 'en' | null>(null);
  const uiLang: 'tr' | 'en' = locale === 'en' ? 'en' : 'tr';
  const reportLang = langSel ?? uiLang;
  const [custom, setCustom] = useState<{ fw: string; control: CatalogControl } | null>(null);
  const [noteFor, setNoteFor] = useState<{ fw: string; c: ControlResult } | null>(null);
  const [notes, setNotes] = useState<RunNote[]>([]);
  const [scopeOpen, setScopeOpen] = useState(false);
  const [starting, setStarting] = useState(false);
  // While a result is shown the setup collapses to one summary line so the table gets the screen; "Show settings" opens it. null = automatic.
  const [setupOpen, setSetupOpen] = useState<boolean | null>(null);
  const [err, setErr] = useState('');
  const [keep, setKeep] = useState<number | null>(null);

  const [run, setRun] = useState<Run | null>(null);
  const [doc, setDoc] = useState<ResultDoc | null>(null);
  const [pages, setPages] = useState<PagesDoc | null>(null);
  const [loadErr, setLoadErr] = useState('');
  const [cancelling, setCancelling] = useState(false);
  const autoOpened = useRef(false);
  const reloadRuns = useRef(runs.reload);
  reloadRuns.current = runs.reload;

  const frameworks = cat.data?.frameworks ?? [];
  const chosen = sel ?? frameworks.map((f) => f.id);
  const orgValue = org ?? cat.data?.organization ?? '';
  // Running run: the one followed here or one someone else started (from the list); a stale row of a finished run does not count.
  const activeRun = run?.status === 'running' ? run : (runs.data?.items.find((r) => r.status === 'running' && r.id !== run?.id) ?? null);

  const syncForm = useCallback((p: Run['params']) => {
    if (p.frameworks?.length) setSel(p.frameworks);
    const per = periodFromParams(p);
    setPreset(per.preset);
    setFrom(per.from);
    setTo(per.to);
    setServers(p.servers ?? []);
    setOrg(p.organization || null);
    setAi(!!p.ai);
    setWithEvents(!!p.include_events);
  }, []);

  // Loads the result (table + preview).
  const openRun = useCallback(
    async (r: Run) => {
      setRun(r);
      setDoc(null);
      setPages(null);
      setLoadErr('');
      if (r.status !== 'done') return;
      const [res, pg] = await Promise.all([apiGet<ResultDoc>(`${BASE}/runs/${r.id}/result`), apiGet<PagesDoc>(`${BASE}/runs/${r.id}/pages`)]);
      if (!res.ok || !pg.ok) {
        setLoadErr(res.ok ? pg.error : res.error);
        return;
      }
      setDoc(res.data);
      setPages(pg.data);
      // The form mirrors the shown report's selection (framework chips, period, scope): "Prepare again" runs what is in the form, so the two cannot drift apart.
      syncForm(r.params);
      const nt = await apiGet<{ items: RunNote[] }>(`${BASE}/runs/${r.id}/notes`);
      setNotes(nt.ok && nt.data ? nt.data.items : []);
    },
    [syncForm],
  );

  // On open: show the running run if there is one, else the latest finished report.
  useEffect(() => {
    if (autoOpened.current || !runs.data) return;
    autoOpened.current = true;
    const items = runs.data.items;
    const r = items.find((x) => x.status === 'running') || items.find((x) => x.status === 'done');
    if (r) void openRun(r);
  }, [runs.data, openRun]);

  // Follow the progress of a run someone else started.
  useEffect(() => {
    if (activeRun && run?.id !== activeRun.id) void openRun(activeRun);
  }, [activeRun, run?.id, openRun]);

  // Poll the running run (progress is stored centrally, so a run on another node is visible too).
  const runId = run?.id;
  const runStatus = run?.status;
  useEffect(() => {
    if (!runId || runStatus !== 'running') return;
    const id = window.setInterval(async () => {
      const r = await apiGet<Run>(`${BASE}/runs/${runId}`);
      if (!r.ok || !r.data) return;
      if (r.data.status === 'running') {
        setRun(r.data);
        return;
      }
      void reloadRuns.current();
      setCancelling(false);
      await openRun(r.data);
    }, 1500);
    return () => window.clearInterval(id);
  }, [runId, runStatus, openRun]);

  const shown = run && run.status !== 'running' ? run : null;
  const shownLang = shown?.params?.lang === 'en' || shown?.params?.lang === 'tr' ? shown.params.lang : reportLang;
  const showResult = !!(doc && pages && shown?.status === 'done');
  const periodBody = () => {
    if (preset === 'custom') return { from, to };
    return { days: Number(preset) };
  };
  const customOk = preset !== 'custom' || (!!from && !!to && from <= to);
  const canStart = chosen.length > 0 && customOk && !starting && !activeRun;

  // Both "Prepare" and "Prepare again" run the form's selection. Opening a report loads its selection into the form (syncForm), so an unchanged
  // "Prepare again" repeats the same frameworks and scope, and changed chips apply. Language: the interface language unless another is picked.
  const start = async () => {
    setStarting(true);
    setErr('');
    const body = { frameworks: chosen, ...periodBody(), servers, lang: reportLang, organization: orgValue.trim(), ai, include_events: withEvents };
    const r = await apiCall<Run>('POST', `${BASE}/runs`, body);
    setStarting(false);
    if (!r.ok || !r.data) {
      setErr(r.error || t('compliance.err.start'));
      return;
    }
    toast(t('compliance.toast.started'), 'info');
    setDoc(null);
    setPages(null);
    setRun(r.data);
    void runs.reload();
  };

  const cancel = async () => {
    if (!run) return;
    setCancelling(true);
    const r = await apiCall('POST', `${BASE}/runs/${run.id}/cancel`);
    if (!r.ok) {
      setCancelling(false);
      setErr(r.error);
      return;
    }
    toast(t('compliance.toast.cancelRequested'), 'info');
  };

  const toggle = (id: string) => setSel(chosen.includes(id) ? chosen.filter((x) => x !== id) : frameworks.map((f) => f.id).filter((x) => x === id || chosen.includes(x)));

  const history = runs.data?.items ?? [];
  const prepareVariant = showResult ? 'secondary' : 'primary';

  const collapsed = showResult && setupOpen !== true;
  const fwName = (id: string) => {
    const f = frameworks.find((x) => x.id === id);
    return f ? (locale === 'en' ? f.name_en : f.name_tr) : id;
  };
  const orgField = (
    <Field label={t('compliance.org.label')} info={t('compliance.org.info')}>
      <TextInput value={orgValue} maxLength={120} placeholder={t('compliance.org.ph')} onChange={(e) => setOrg(e.target.value)} data-testid="compliance-org" />
    </Field>
  );
  const setup = (
    <Card
      variant="setting"
      heading={t('compliance.title')}
      description={t('compliance.sub')}
      info={t('compliance.info')}
      guide="using/assurance/audit-integrity/"
      className="shrink-0"
      actions={
        <Btn variant={prepareVariant} onClick={start} loading={starting} disabled={!canStart} testId="compliance-prepare" title={showResult ? t('compliance.prepareAgainTitle') : undefined}>
          <FileCheck2 className="h-3.5 w-3.5" />
          {showResult ? t('compliance.prepareAgain') : t('compliance.prepare')}
        </Btn>
      }
    >
      {collapsed ? (
        <div className="flex flex-wrap items-center gap-x-4 gap-y-1" data-testid="compliance-setup-summary">
          <MetaList
            items={[
              { label: t('compliance.fw.label'), value: chosen.map(fwName).join(', ') },
              { label: t('compliance.period.label'), value: shown?.params ? <span className="tabular-nums">{`${fmtDay(periodFirstDay(shown.params))} – ${fmtDay(periodLastDay(shown.params))}`}</span> : '' },
              // The summary describes the report on screen; the setting for the next preparation shows only when it differs.
              { label: t('compliance.lang.label'), value: t(`compliance.setup.lang.${shownLang}`) },
              ...(shownLang !== reportLang ? [{ label: t('compliance.lang.nextLabel'), value: t(`compliance.setup.lang.${reportLang}`) }] : []),
            ]}
          />
          <Btn size="sm" variant="ghost" onClick={() => setSetupOpen(true)} testId="compliance-setup-show">
            <ChevronDown className="h-3.5 w-3.5" />
            {t('compliance.setup.show')}
          </Btn>
        </div>
      ) : (
        <div className="space-y-3">
          <div className="flex flex-wrap items-center gap-2" role="group" aria-label={t('compliance.fw.label')}>
            {frameworks.map((f) => {
              const on = chosen.includes(f.id);
              return (
                <button
                  key={f.id}
                  type="button"
                  aria-pressed={on}
                  onClick={() => toggle(f.id)}
                  data-testid={`compliance-chip-${f.id}`}
                  className={`inline-flex h-8 items-center gap-2 rounded-md border px-2.5 text-sm transition ${on ? 'border-border-strong font-medium text-foreground' : 'border-border text-muted hover:text-foreground'}`}
                >
                  <span className={`inline-flex h-4 w-4 items-center justify-center rounded-sm border ${on ? 'border-primary bg-primary text-primary-foreground' : 'border-border-strong'}`} aria-hidden>
                    {on && <Check className="h-3 w-3" />}
                  </span>
                  {locale === 'en' ? f.name_en : f.name_tr}
                  <span className="font-normal text-muted">{t('compliance.fw.controls', { n: f.controls.length })}</span>
                </button>
              );
            })}
          </div>
          <div className="grid grid-cols-1 items-end gap-3 sm:grid-cols-2 lg:grid-cols-4 2xl:grid-cols-[170px_minmax(0,1fr)_140px_auto_auto_auto]">
            <Field label={t('compliance.period.label')} info={t('compliance.period.info')}>
              <Select
                value={preset}
                onChange={(v) => setPreset(v as Preset)}
                options={[
                  { value: '30', label: t('compliance.period.30') },
                  { value: '90', label: t('compliance.period.90') },
                  { value: '365', label: t('compliance.period.365') },
                  { value: 'custom', label: t('compliance.period.custom') },
                ]}
              />
            </Field>
            {orgField}
            <Field label={t('compliance.lang.label')} info={t('compliance.lang.info')}>
              <Select
                value={reportLang}
                onChange={(v) => setLangSel(v === 'en' ? 'en' : 'tr')}
                options={[
                  { value: 'tr', label: 'Türkçe' },
                  { value: 'en', label: 'English' },
                ]}
              />
            </Field>
            <Field label={t('compliance.scope.label')} info={t('compliance.scope.info')}>
              <Btn onClick={() => setScopeOpen(true)} testId="compliance-scope">
                <Settings2 className="h-3.5 w-3.5" />
                {servers.length === 0 ? t('compliance.scope.all') : t('compliance.scope.n', { n: servers.length })}
              </Btn>
            </Field>
            <Field label={t('compliance.ai.label')} info={t('compliance.ai.info')}>
              <Toggle checked={ai} onChange={setAi} ariaLabel={t('compliance.ai.label')} />
            </Field>
            <Field label={t('compliance.bundle.events')} info={`${t('compliance.bundle.eventsInfo')} ${t('compliance.bundle.eventsWarn', { n: fmtNum(cat.data?.bundle_max_rows ?? 100000) })}`}>
              <Toggle checked={withEvents} onChange={setWithEvents} ariaLabel={t('compliance.bundle.events')} />
            </Field>
          </div>
          {preset === 'custom' && (
            <div className="grid max-w-md grid-cols-2 gap-2">
              <Field label={t('compliance.period.from')} required>
                <TextInput type="date" value={from} max={to || undefined} onChange={(e) => setFrom(e.target.value)} data-testid="compliance-from" />
              </Field>
              <Field label={t('compliance.period.to')} required>
                <TextInput type="date" value={to} min={from || undefined} onChange={(e) => setTo(e.target.value)} data-testid="compliance-to" />
              </Field>
            </div>
          )}
          <div className="flex flex-wrap items-center justify-between gap-2">
            <p className="text-xs text-muted" data-testid="compliance-legal">
              {t('compliance.legal.note')}
            </p>
            {showResult && (
              <Btn size="sm" variant="ghost" onClick={() => setSetupOpen(false)} testId="compliance-setup-hide">
                <ChevronUp className="h-3.5 w-3.5" />
                {t('compliance.setup.hide')}
              </Btn>
            )}
          </div>
        </div>
      )}
      {err && <ErrorBox error={err} />}
    </Card>
  );

  const progress = activeRun;
  const stepIdx = progress ? Math.max(0, STEPS.indexOf(progress.step)) : 0;
  const progressPanel = progress && (
    <Card className="shrink-0" testId="compliance-progress">
      <CardHeader
        title={
          <span className="inline-flex items-center gap-2">
            {t('compliance.progress.title')}
            <StatusBadge tone="running" label={t('compliance.run.running')} />
          </span>
        }
        description={t('compliance.progress.by', { name: progress.created_by })}
        actions={
          (isAdmin || progress.created_by === user?.username) && (
            <Btn onClick={cancel} disabled={cancelling || progress.cancel_requested} testId="compliance-cancel">
              {cancelling || progress.cancel_requested ? t('compliance.progress.cancelling') : t('compliance.progress.cancel')}
            </Btn>
          )
        }
      />
      <div className="space-y-2 p-4">
        <ol className="space-y-1.5 text-xs" data-testid="compliance-steps">
          {STEPS.map((s, i) => {
            const state = i < stepIdx ? 'done' : i === stepIdx ? 'active' : 'todo';
            return (
              <li key={s} className={`flex items-center gap-2 ${state === 'todo' ? 'text-muted' : 'text-foreground'}`} data-step={s} data-state={state}>
                {state === 'done' ? <Check className="h-3.5 w-3.5 text-success" aria-hidden /> : state === 'active' ? <Loader2 className="h-3.5 w-3.5 animate-spin text-primary" aria-hidden /> : <span className="h-3.5 w-3.5 rounded-full border border-border" aria-hidden />}
                <span>{s === 'evidence' ? t('compliance.step.evidence', { done: fmtNum(progress.progress_done), total: fmtNum(progress.progress_total) }) : t(`compliance.step.${s}`)}</span>
              </li>
            );
          })}
        </ol>
        {progress.step === 'summary' && progress.params?.ai && (
          <SummaryWait
            mine={isAdmin || progress.created_by === user?.username}
            onRule={async () => {
              const r = await apiCall('POST', `${BASE}/runs/${progress.id}/rule-summary`);
              if (!r.ok) setErr(r.error);
              else toast(t('compliance.progress.ruleRequested'), 'info');
            }}
          />
        )}
        <div className="h-1.5 overflow-hidden rounded-full bg-surface-2" aria-hidden>
          <div className="h-full bg-primary transition-all" style={{ width: `${Math.min(100, Math.round(((stepIdx + (progress.progress_total ? progress.progress_done / progress.progress_total : 0)) / STEPS.length) * 100))}%` }} />
        </div>
      </div>
    </Card>
  );

  const failed = shown && (shown.status === 'failed' || shown.status === 'cancelled') && (
    <Notice tone={shown.status === 'failed' ? 'danger' : 'neutral'} variant="strip" role="alert" testId="compliance-failed" className="shrink-0">
      <p className="text-sm">
        <b className="font-medium">{shown.status === 'cancelled' ? t('compliance.cancelled') : t('compliance.failed')}</b>
        {shown.status === 'failed' && <span className="block text-xs text-muted">{locale === 'en' ? shown.error_en || shown.error : shown.error}</span>}
      </p>
    </Notice>
  );

  const generateBundle = async (r: Run) => {
    const res = await apiCall('POST', `${BASE}/runs/${r.id}/bundle`, {});
    if (!res.ok) {
      setErr(res.error);
      return;
    }
    toast(t('compliance.bundle.started'), 'info');
    const fresh = await apiGet<Run>(`${BASE}/runs/${r.id}`);
    if (fresh.ok && fresh.data) setRun(fresh.data);
    void runs.reload();
  };
  // Poll until a (live) bundle being generated is finished.
  const bundleState = run?.bundle?.state;
  useEffect(() => {
    if (!runId || bundleState !== 'generating') return;
    const id = window.setInterval(async () => {
      const r = await apiGet<Run>(`${BASE}/runs/${runId}`);
      if (r.ok && r.data && r.data.bundle?.state !== 'generating') {
        setRun(r.data);
        void reloadRuns.current();
      }
    }, 2000);
    return () => window.clearInterval(id);
  }, [runId, bundleState]);

  const notesMap = useMemo(() => Object.fromEntries(notes.map((n) => [`${n.framework}|${n.control}`, n])), [notes]);
  const rowActions = {
    runId: shown?.id ?? 0,
    bundleReady: shown?.bundle?.state === 'ready',
    isAdmin,
    notes: notesMap,
    onCustomize: (fw: string, c: ControlResult) => {
      const control = frameworks.find((f) => f.id === fw)?.controls.find((x) => x.key === (c.key || c.id));
      if (control) setCustom({ fw, control });
    },
    onNote: (fw: string, c: ControlResult) => setNoteFor({ fw, c }),
    isCustomized: (fw: string, c: ControlResult) => !!frameworks.find((f) => f.id === fw)?.controls.find((x) => x.key === (c.key || c.id))?.override,
    onReset: async (fw: string, c: ControlResult) => {
      const r = await apiCall('DELETE', `${BASE}/overrides?framework=${encodeURIComponent(fw)}&control=${encodeURIComponent(c.key || c.id)}`);
      if (!r.ok) {
        setErr(r.error);
        return;
      }
      toast(t('compliance.custom.resetDone'), 'success');
      reloadAll();
    },
  };
  const reloadAll = () => {
    void cat.reload();
    void runs.reload();
  };

  const result = showResult && doc && pages && shown && (
    <div className="grid grid-cols-1 gap-3 fit:min-h-0 fit:flex-1 xl:grid-cols-[minmax(0,1fr)_20rem] 2xl:grid-cols-[minmax(0,2.3fr)_minmax(0,1fr)]">
      <FitPanel
        title={t('compliance.result.title')}
        subtitle={t('compliance.result.sub', { count: doc.totals.controls, from: fmtDay(periodFirstDay(doc.params)), to: fmtDay(periodLastDay(doc.params)) })}
        toolbar={
          <div className="space-y-2">
            <SummaryBlock doc={doc} />
            {doc.params.lang && doc.params.lang !== reportLang && (
              <div data-testid="compliance-lang-note">
                <Notice tone="warn" size="xs" role="status">
                  {t('compliance.langNote', { lang: t(doc.params.lang === 'en' ? 'compliance.setup.lang.en' : 'compliance.setup.lang.tr') })}
                </Notice>
              </div>
            )}
            <p className="flex items-center gap-1 text-xs text-muted" data-testid="compliance-review-hint">
              {t('compliance.reviewHint')}
              <InfoHint text={t('compliance.reviewInfo')} />
            </p>
          </div>
        }
        bodyClassName="p-0"
        testId="compliance-results"
      >
        <ControlTable doc={doc} act={rowActions} />
      </FitPanel>
      <FitPanel
        title={t('compliance.preview.title')}
        subtitle={t('compliance.preview.note')}
        actions={
          <div className="flex flex-wrap items-center justify-end gap-1.5">
            <BtnLink variant="primary" href={`${BASE}/runs/${shown.id}/pdf`} download testId="compliance-download">
              {t('compliance.download')}
            </BtnLink>
            <BundleButton run={shown} onGenerate={generateBundle} />
          </div>
        }
        bodyClassName="p-2"
      >
        <div className="h-[560px] fit:h-full">
          <Preview pages={pages} runId={shown.id} />
        </div>
      </FitPanel>
    </div>
  );

  const empty = !progress && !shown && !loadErr && runs.data && <EmptyState size="sm" title={t('compliance.empty')} />;

  return (
    <div className={FIT_COL} data-testid="compliance-tab">
      <SegmentedFilter
        className="self-start"
        label={t('assurance.audit.show')}
        value={sub}
        onChange={setSub}
        testId="compliance-subtabs"
        options={[
          { id: 'report', label: t('compliance.tabs.report'), testId: 'compliance-view-report' },
          { id: 'history', label: t('compliance.tabs.history'), count: history.length > 0 ? history.length : undefined, testId: 'compliance-view-history' },
        ]}
      />
      {(cat.error || runs.error) && <ErrorBox error={cat.error || runs.error || t('compliance.err.load')} onRetry={() => { void cat.reload(); void runs.reload(); }} />}
      {sub === 'report' && (
        <>
          {setup}
          {progressPanel}
          {failed}
          {loadErr && <ErrorBox error={`${t('compliance.err.result')} ${loadErr}`} />}
          {result}
          {empty}
        </>
      )}
      {sub === 'history' && (
        <History
          runs={history}
          catalog={cat.data}
          isAdmin={isAdmin}
          keep={keep ?? runs.data?.keep_runs ?? cat.data?.keep_runs ?? 20}
          onKeep={setKeep}
          onOpen={(r) => {
            setSub('report');
            void openRun(r);
          }}
          onGenerate={generateBundle}
          onChanged={() => {
            void runs.reload();
            if (run && !runs.data?.items.some((x) => x.id === run.id)) setRun(null);
          }}
        />
      )}
      <Customize
        open={!!custom}
        onClose={() => setCustom(null)}
        framework={custom?.fw ?? ''}
        frameworkName={(() => {
          const f = frameworks.find((x) => x.id === custom?.fw);
          return f ? (locale === 'en' ? f.name_en : f.name_tr) : '';
        })()}
        control={custom?.control ?? null}
        onChanged={reloadAll}
      />
      {noteFor && shown && (
        <NoteModal
          open
          onClose={() => setNoteFor(null)}
          runId={shown.id}
          framework={noteFor.fw}
          control={noteFor.c.key || noteFor.c.id}
          label={noteFor.c.id}
          current={notesMap[`${noteFor.fw}|${noteFor.c.key || noteFor.c.id}`]}
          onSaved={async () => {
            const nt = await apiGet<{ items: RunNote[] }>(`${BASE}/runs/${shown.id}/notes`);
            if (nt.ok && nt.data) setNotes(nt.data.items);
          }}
        />
      )}
      <ScopeModal open={scopeOpen} onClose={() => setScopeOpen(false)} value={servers} onChange={setServers} />
    </div>
  );
}

function ScopeModal({ open, onClose, value, onChange }: { open: boolean; onClose: () => void; value: string[]; onChange: (v: string[]) => void }) {
  const { t } = useI18n();
  const src = useApi<{ items: { name: string; engine?: string; events: number }[] }>(open ? `${BASE}/sources` : null);
  const [q, setQ] = useState('');
  const items = useMemo(() => (src.data?.items ?? []).filter((x) => x.name.toLowerCase().includes(q.trim().toLowerCase())), [src.data, q]);
  const flip = (n: string) => onChange(value.includes(n) ? value.filter((x) => x !== n) : [...value, n].slice(0, 200));
  return (
    <Modal
      open={open}
      onClose={onClose}
      title={
        <span className="inline-flex items-center gap-1">
          {t('compliance.scope.title')}
          <InfoHint text={t('compliance.scope.info')} />
        </span>
      }
      footer={
        <>
          <Btn onClick={() => onChange([])} disabled={value.length === 0}>
            {t('compliance.scope.clear')}
          </Btn>
          <Btn variant="primary" onClick={onClose} testId="compliance-scope-done">
            {t('compliance.scope.done')}
          </Btn>
        </>
      }
    >
      <div className="space-y-2">
        <TextInput value={q} onChange={(e) => setQ(e.target.value)} placeholder={t('compliance.scope.ph')} aria-label={t('compliance.scope.ph')} />
        {src.error && <ErrorBox error={src.error} />}
        {src.data && items.length === 0 && <p className="text-xs text-muted">{t('compliance.scope.none')}</p>}
        <ul className="max-h-72 space-y-1 overflow-auto custom-scrollbar">
          {items.map((x) => (
            <li key={x.name}>
              <label className="flex cursor-pointer items-center gap-2 rounded-md px-2 py-1 text-xs hover:bg-surface-2">
                <input type="checkbox" checked={value.includes(x.name)} onChange={() => flip(x.name)} />
                <span className="font-mono">{x.name}</span>
                {x.engine && <span className="text-muted">{x.engine}</span>}
                <span className="ml-auto tabular-nums text-muted">{fmtNum(x.events)}</span>
              </label>
            </li>
          ))}
        </ul>
      </div>
    </Modal>
  );
}

/** The summary waits for the local model: a calm notice + "finish with the rule-based summary". Mounted only in the summary step; the timer starts here. */
function SummaryWait({ mine, onRule }: { mine: boolean; onRule: () => void }) {
  const [t0] = useState(() => Date.now());
  return <LocalModelNotice job={null} slow startedAt={t0} onRuleNow={mine ? onRule : undefined} />;
}
