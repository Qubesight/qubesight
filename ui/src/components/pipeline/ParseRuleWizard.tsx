// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// New parse rule wizard: splits an incoming log line into keys and values, maps the fields to event columns and shows EXACTLY what will be
// stored before saving. The saved rule is the existing model (system_policies, PARSER_RULE: regular expression + field mapping) and is compiled
// into Vector the same way as any other rule; there is no separate engine. Split and column previews come from the server
// (POST /api/v1/system/policies/preview, which also scans the latest 500 queued lines).
// Steps: 1 Sample, 2 Format and split, 3 Mapping, 4 Preview, 5 Save. Long content stays inside the dialog; the page does not scroll.

import React, { useCallback, useEffect, useMemo, useState, useRef } from 'react';
import { useModalFocus } from '@/components/ui/useModalFocus';
import { X, Wand2, ChevronLeft, ChevronRight, Check, Inbox, Save, Sparkles, ListChecks, Ban } from 'lucide-react';
import { useI18n } from '@/i18n';
import { apiErrorText } from '@/lib/apiError';
import { fmtNum } from '@/lib/format';
import { countQueueMatches, reprocessQueue, reprocessSummary } from './reprocessQueue';
import { useToast } from '@/components/ui/Toast';
import InfoHint from '@/components/ui/InfoHint';
import Button from '@/components/ui/Button';
import StatusBadge from '@/components/ui/StatusBadge';
import Notice from '@/components/ui/Notice';
import MetaList from '@/components/ui/MetaList';
import {
  buildRule, detect, suggestMapping, suggestName, TARGET_KEYS, HEADER_GROUPS, spansToPieces, piecesToSpans,
  type BodyFormat, type HeaderFormat, type KVField, type KVValue, type Mapping, type WizardSpec, type NamedSpan, type SpanPiece, type BuiltRule, type MarkedRegion,
} from './parseWizardLib';
import SpanSelector from './SpanSelector';
import ErrorLine from './ErrorLine';
import { responseError, errorText } from './friendlyError';

interface PreviewField { key: string; value: string; canon: string; column?: string; extra?: boolean; mapped_to?: string }
interface SamplePreview {
  raw: string; matched: boolean; builtin_first?: string; shadowed_by?: string; fields?: PreviewField[];
  columns?: Record<string, string>; extra_fields?: Record<string, string>; query_type?: string; time_source?: string; time_error?: string;
  warnings?: string[]; source?: string; event_time?: string;
}
interface PreviewResp {
  valid: boolean; error?: string; samples?: SamplePreview[];
  queue?: { scanned: number; matched: number; examples: SamplePreview[] }; queue_error?: string;
}

const STEPS = ['sample', 'format', 'map', 'preview', 'save'] as const;
const BODY_FORMATS: BodyFormat[] = ['select', 'kv', 'json', 'cef', 'delimited', 'raw'];

/** Shape group from Unrecognized logs: the AI request and the "M of N lines in the shape" count use it. */
export interface WizardGroup { typed: string; total: number; samples: string[] }

interface AIField { name: string; value: string; confidence?: number; why?: string; why_loc?: { tr: string; en: string }; problem?: string; rule?: boolean }
interface AIProposal {
  kind?: string; product?: string; action?: 'parse' | 'ignore' | 'keep'; action_reason?: string; fields: AIField[]; pieces: SpanPiece[];
  regex?: string; group_total: number; group_matched: number; sample_matched: number; samples: number; fallback: boolean;
  fallback_reason?: { tr: string; en: string }; model?: { source: string; provider?: string; model?: string }; ai_error?: string;
  provider_active?: boolean; provider?: string; data_policy?: string; samples_allowed?: boolean; sent?: string; called?: boolean;
}
const KV_FIELDS: KVField[] = ['space', 'pipe', 'comma', 'semicolon', 'tab', 'amp'];
const KV_VALUES: KVValue[] = ['eq', 'colon'];
// Columns shown in the preview, in order: identity, network, database, SQL.
const SHOW_COLUMNS = ['sql_timestamp', 'db_user', 'os_user', 'app_user_name', 'client_ip', 'client_port', 'client_hostname', 'server_ip', 'server_port', 'server_hostname', 'server_type', 'service_name', 'db_name', 'source_program', 'session_id', 'sql_query', 'verb', 'objects', 'severity', 'error', 'log_source'];
const COLUMN_DEFAULTS: Record<string, string> = { client_ip: '127.0.0.1', db_user: 'unknown', request_type: 'DB_SQL' };

async function postPreview(body: unknown): Promise<PreviewResp> {
  const res = await fetch('/api/v1/system/policies/preview', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) });
  if (!res.ok) throw await responseError(res, apiErrorText);
  return res.json();
}

export default function ParseRuleWizard({ initialSamples, onClose, onSaved, group, startAI, onSuggestIgnore }: {
  initialSamples?: string[]; onClose: () => void; onSaved: () => void;
  /** Opened from a shape: used for the AI request and the "M of N lines in the shape" count. */
  group?: WizardGroup;
  /** Ask for an AI suggestion right away ("Parse with AI"). */
  startAI?: boolean;
  /** The AI says "noise, ignore it": closes the wizard and opens the ignore dialog. */
  onSuggestIgnore?: () => void;
}) {
  const { t, locale } = useI18n();
  const toast = useToast();
  const [step, setStep] = useState(0);
  const [sampleText, setSampleText] = useState((initialSamples || []).filter(Boolean).slice(0, 5).join('\n'));
  const samples = useMemo(() => sampleText.split(/\r?\n/).map((s) => s.trimEnd()).filter((s) => s.trim() !== '').slice(0, 5), [sampleText]);
  const [queueRows, setQueueRows] = useState<{ raw_payload: string; source: string; event_time: string }[] | null>(null);
  const [spec, setSpec] = useState<WizardSpec | null>(null);
  const [mapping, setMapping] = useState<Mapping>({});
  const [split, setSplit] = useState<SamplePreview | null>(null);
  const [splitErr, setSplitErr] = useState<string | null>(null);
  const [preview, setPreview] = useState<PreviewResp | null>(null);
  const [busy, setBusy] = useState(false);
  const [name, setName] = useState('');
  // Also process the matching queued lines on save (default on). The count covers the whole queue, not only the preview's 500 lines.
  const [reprocess, setReprocess] = useState(true);
  const [queueMatched, setQueueMatched] = useState<number | null>(null);
  const [saving, setSaving] = useState(false);
  const [savePhase, setSavePhase] = useState<'save' | 'reprocess'>('save');
  // Mouse selection (select body): named spans, the expression the server builds and the shape match count; AI suggestion.
  const [spans, setSpans] = useState<NamedSpan[]>([]);
  const [regions, setRegions] = useState<MarkedRegion[]>([]);
  const [sel, setSel] = useState<{ regex?: string; error?: string; group_total?: number; group_matched?: number } | null>(null);
  const [ai, setAI] = useState<AIProposal | null>(null);
  const [aiBusy, setAIBusy] = useState(false);
  const [aiErr, setAIErr] = useState<string | null>(null);
  // Large-model status and the exact text that would be sent (dry_run); sending sample lines is off by default.
  const [aiInfo, setAIInfo] = useState<AIProposal | null>(null);
  const [sendSamples, setSendSamples] = useState(false);
  const [selTick, setSelTick] = useState(0);

  // Sample picker from the unrecognized queue (raw lines no parser recognised).
  useEffect(() => {
    let off = false;
    fetch('/api/v1/system/unparsed?limit=100&scope=unrecognized')
      .then((r) => (r.ok ? r.json() : []))
      .then((d) => {
        if (off || !Array.isArray(d)) return;
        const seen = new Set<string>();
        setQueueRows(d.filter((x: { is_parsed: boolean; raw_payload: string }) => !x.is_parsed && x.raw_payload && !seen.has(x.raw_payload) && seen.add(x.raw_payload)).slice(0, 30));
      })
      .catch(() => !off && setQueueRows([]));
    return () => { off = true; };
  }, []);

const dialogRef = useRef<HTMLDivElement>(null);
useModalFocus(dialogRef, true, onClose, { dismissible: !saving });
  const detection = useMemo(() => (samples[0] ? detect(samples[0]) : null), [samples]);
  const isSelect = spec?.body === 'select';
  const selectRule = useMemo((): BuiltRule => ({
    regex: sel?.regex || '', fieldMappings: '{}', groupFields: spans.map((x) => x.name),
    error: sel?.regex ? undefined : spans.length ? 'select_invalid' : 'select_required',
  }), [sel, spans]);
  const rule = useMemo(() => (spec ? (spec.body === 'select' ? selectRule : buildRule(spec, mapping)) : null), [spec, mapping, selectRule]);
  const bareRule = useMemo(() => (spec ? (spec.body === 'select' ? selectRule : buildRule(spec, {})) : null), [spec, selectRule]);

  // Expression from the selected parts (built by the server, single source of truth) and how many shape lines it matches.
  useEffect(() => {
    if (!isSelect || !samples[0]) return;
    if (!spans.length) { setSel(null); return; }
    let off = false;
    const h = setTimeout(async () => {
      try {
        const res = await fetch('/api/v1/system/unparsed/span-regex', { method: 'POST', headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ pieces: spansToPieces(samples[0], spans).map((p) => ({ text: p.text, name: p.name, stop: p.stop, quote: p.quote })), typed_template: group?.typed || '' }) });
        if (!res.ok) throw await responseError(res, apiErrorText);
        const d = await res.json();
        if (!off) setSel(d);
      } catch (e) {
        if (!off) setSel({ error: errorText(e) });
      }
    }, 300);
    return () => { off = true; clearTimeout(h); };
  }, [isSelect, spans, samples, group?.typed, selTick]);

  const aiSamples = useMemo(() => (samples[0] ? [samples[0], ...(group?.samples || samples).filter((x) => x !== samples[0])].slice(0, 5) : []), [samples, group]);
  // Is a large model configured, what is the data policy, what exactly would be sent (the model is not called).
  useEffect(() => {
    if (!isSelect || !aiSamples.length) return;
    let off = false;
    (async () => {
      try {
        const res = await fetch('/api/v1/system/unparsed/ai-parse', { method: 'POST', headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ typed_template: group?.typed || '', samples: aiSamples, lang: locale === 'en' ? 'en' : 'tr', send_samples: sendSamples, dry_run: true }) });
        if (!res.ok) throw await responseError(res, apiErrorText);
        const d = await res.json();
        if (!off) setAIInfo(d);
      } catch (e) {
        if (!off) setAIErr(errorText(e));
      }
    })();
    return () => { off = true; };
  }, [isSelect, aiSamples, group?.typed, sendSamples, locale]);

  // AI suggestion (or no_ai: rule based). Nothing is saved: the suggestion fills the selection and the user corrects it.
  const askAI = useCallback(async (noAI: boolean) => {
    if (!samples[0]) return;
    setAIBusy(true);
    setAIErr(null);
    try {
      const smp = [samples[0], ...(group?.samples || samples).filter((x) => x !== samples[0])].slice(0, 5);
      const res = await fetch('/api/v1/system/unparsed/ai-parse', { method: 'POST', headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ typed_template: group?.typed || '', samples: smp, lang: locale === 'en' ? 'en' : 'tr', no_ai: noAI, send_samples: sendSamples }) });
      if (!res.ok) throw await responseError(res, apiErrorText);
      const raw = (await res.json()) as Partial<AIProposal>;
      // The server may send empty arrays as null: normalise them.
      const d: AIProposal = { ...raw, fields: raw.fields ?? [], pieces: raw.pieces ?? [], group_total: raw.group_total ?? 0, group_matched: raw.group_matched ?? 0,
        sample_matched: raw.sample_matched ?? 0, samples: raw.samples ?? 0, fallback: !!raw.fallback } as AIProposal;
      setAI(d);
      // Pieces that join back into the sample line become selections (values verified against the sample).
      if (d.pieces.length && d.pieces.map((p) => p.text).join('') === samples[0]) {
        setSpans(piecesToSpans(d.pieces).map((sp) => {
          const p = d.pieces.find((x) => x.name === sp.name);
          return { ...sp, why: p?.why ? (locale === 'en' ? p.why.en : p.why.tr) : undefined };
        }));
      }
    } catch (e) {
      setAIErr(errorText(e));
    } finally {
      setAIBusy(false);
    }
  }, [samples, group, locale, sendSamples]);

  // Opened with "Parse with AI": skip the sample step and ask for a suggestion.
  useEffect(() => {
    if (startAI && step === 0 && detection) {
      setSpec({ ...detection.spec, body: 'select' });
      setName((n) => n || suggestName(detection.spec, t(`pipeWiz.body.${detection.spec.body}`)));
      setStep(1);
      void askAI(false);
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  // Step 2: how the unmapped rule splits the first sample (field table).
  const runSplit = useCallback(async () => {
    if (!bareRule || bareRule.error || !samples[0]) { setSplit(null); return; }
    setBusy(true);
    try {
      const r = await postPreview({ policy: { name: 'wizard', policy_type: 'PARSER_RULE', regex_pattern: bareRule.regex, field_mappings: bareRule.fieldMappings }, samples: [samples[0]], queue: false });
      if (!r.valid) { setSplit(null); setSplitErr(r.error || ''); } else { setSplit(r.samples?.[0] || null); setSplitErr(null); }
    } catch (e) {
      setSplitErr(errorText(e));
    } finally {
      setBusy(false);
    }
  }, [bareRule, samples]);
  useEffect(() => { if (step === 1 || step === 2) void runSplit(); }, [step, runSplit]);

  // Step 4: preview of the final rule on every sample and on the queue.
  const runPreview = useCallback(async () => {
    if (!rule || rule.error) return;
    setBusy(true);
    try {
      setPreview(await postPreview({ policy: { name: name || 'wizard', policy_type: 'PARSER_RULE', regex_pattern: rule.regex, field_mappings: rule.fieldMappings }, samples, queue: true }));
    } catch (e) {
      setPreview({ valid: false, error: errorText(e) });
    } finally {
      setBusy(false);
    }
  }, [rule, samples, name]);
  useEffect(() => { if (step === 3) void runPreview(); }, [step, runPreview]);

  const fields = split?.fields || [];
  const goNext = () => {
    if (step === 0 && detection) {
      // Opened from a shape ("Select fields"): start in mouse selection; another format is one click away.
      const body: BodyFormat = group ? 'select' : detection.spec.body;
      setSpec({ ...detection.spec, body });
      setMapping({});
      setName((n) => n || suggestName(detection.spec, t(`pipeWiz.body.${detection.spec.body}`)));
      if (body === 'select' && !spans.length && !aiBusy) void askAI(!startAI);
    }
    if (step === 1 && fields.length) {
      // Mapping suggestion by synonyms, except keys the server already reads automatically (canonical keys).
      setMapping((m) => (Object.keys(m).length ? m : suggestMapping(fields.map((f) => ({ key: f.key, autoColumn: f.column, value: f.value })))));
    }
    setStep((s) => Math.min(STEPS.length - 1, s + 1));
  };
  const canNext =
    (step === 0 && samples.length > 0) ||
    (step === 1 && !!rule && !rule.error && !!split?.matched && !split?.builtin_first) ||
    step === 2 ||
    (step === 3 && !!preview?.valid && (preview.samples || []).some((s) => s.matched));

  const finalRegex = step === 4 && rule && !rule.error ? rule.regex : '';
  useEffect(() => {
    if (!finalRegex) return;
    let off = false;
    setQueueMatched(null);
    void countQueueMatches(finalRegex).then((n) => { if (!off) setQueueMatched(n ?? preview?.queue?.matched ?? 0); });
    return () => { off = true; };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [finalRegex]);
  const queuedN = queueMatched ?? 0;

  const save = async () => {
    if (!rule || rule.error || !name.trim()) return;
    setSaving(true);
    setSavePhase('save');
    try {
      const res = await fetch('/api/v1/system/policies', {
        method: 'POST', headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ name: name.trim(), regex_pattern: rule.regex, policy_type: 'PARSER_RULE', severity: 'INFO', field_mappings: rule.fieldMappings }),
      });
      if (!res.ok) throw new Error(apiErrorText(await res.text().catch(() => '')) || `HTTP ${res.status}`);
      let warn = '';
      let result = '';
      let pending = false;
      if (reprocess && queuedN > 0) {
        setSavePhase('reprocess');
        try {
          const r = await reprocessQueue(rule.regex);
          result = reprocessSummary(t, r);
          pending = r.pending > 0;
        } catch (e) {
          warn = e instanceof Error ? e.message : String(e);
        }
      }
      if (warn) toast(`${t('pipeWiz.wizard.saved')} ${t('pipeWiz.wizard.reprocessFailed')}: ${warn}`, 'error');
      else toast(result ? `${t('pipeWiz.wizard.saved')} ${result}` : t('pipeWiz.wizard.saved'), pending ? 'info' : 'success');
      onSaved();
    } catch (e) {
      toast(`${t('pipeWiz.wizard.saveFailed')}: ${e instanceof Error ? e.message : String(e)}`, 'error');
    } finally {
      setSaving(false);
    }
  };

  const targetLabel = (k: string) => t(`pipeWiz.targets.${k}`);
  const colLabel = (c: string) => t(`pipeWiz.columns.${c}`);
  const isGroupField = (k: string) => !!rule?.groupFields.includes(k);

  return (
    <div className="fixed inset-0 z-[90] bg-black/70 flex items-center justify-center p-3" role="dialog" aria-modal="true" aria-labelledby="parse-wizard-title" data-testid="parse-rule-wizard"
      onMouseDown={(e) => { if (e.target === e.currentTarget && !saving) onClose(); }}>
      <div ref={dialogRef} tabIndex={-1} className="bg-surface border border-border rounded-lg shadow-overlay w-full max-w-[1400px] h-[min(92vh,900px)] flex flex-col min-h-0 outline-none">
        <div className="px-5 py-3 border-b border-border flex items-center gap-3 shrink-0">
          <Wand2 className="w-4 h-4 text-primary" aria-hidden />
          <h2 id="parse-wizard-title" className="text-sm font-medium">{t('pipeWiz.wizard.title')}</h2>
          <ol className="ml-4 hidden md:flex items-center gap-1 text-xs" aria-label={t('pipeWiz.wizard.steps')}>
            {STEPS.map((s, i) => (
              <li key={s} className={`flex items-center gap-1 px-2 py-1 rounded-md ${i === step ? 'bg-surface-2 text-foreground font-medium' : i < step ? 'text-foreground' : 'text-muted'}`} data-testid={`wizard-step-${s}`} aria-current={i === step ? 'step' : undefined}>
                {i < step ? <Check className="w-3 h-3 text-success" aria-hidden /> : <span className="font-mono">{i + 1}</span>}
                {t(`pipeWiz.wizard.step.${s}`)}
              </li>
            ))}
          </ol>
          <button type="button" onClick={onClose} disabled={saving} className="ml-auto p-1.5 text-muted hover:text-foreground cursor-pointer" aria-label={t('common.close')}><X className="w-4 h-4" /></button>
        </div>

        <div className="flex-1 min-h-0 overflow-hidden p-5">
          {step === 0 && (
            <div className="h-full grid grid-cols-1 lg:grid-cols-2 gap-4 min-h-0">
              <div className="flex flex-col min-h-0 gap-2">
                <h3 className="text-xs font-semibold flex items-center gap-1.5">{t('pipeWiz.wizard.sampleTitle')}<InfoHint text={t('pipeWiz.wizard.sampleHelp')} label={t('pipeWiz.wizard.sampleTitle')} /></h3>
                <textarea value={sampleText} onChange={(e) => setSampleText(e.target.value)} spellCheck={false} data-testid="wizard-sample"
                  placeholder={t('pipeWiz.wizard.samplePlaceholder')}
                  className="flex-1 min-h-[160px] bg-surface-2 border border-border rounded-md p-3 font-mono text-xs text-foreground focus:outline-none focus:border-primary resize-none" />
                {detection && (
                  <p className="text-xs text-muted" data-testid="wizard-detected">
                    {t('pipeWiz.wizard.detected', { header: t(`pipeWiz.header.${detection.spec.header}`), body: t(`pipeWiz.body.${detection.spec.body}`) })}
                  </p>
                )}
                {detection?.spec.body === 'leef' && <Notice tone="warn" role="status" size="xs">{t('pipeWiz.wizard.leefBuiltin')}</Notice>}
              </div>
              <div className="flex flex-col min-h-0 gap-2">
                <h3 className="text-xs font-semibold flex items-center gap-1.5"><Inbox className="w-3.5 h-3.5" aria-hidden />{t('pipeWiz.wizard.fromQueue')}<InfoHint text={t('pipeWiz.wizard.fromQueueHelp')} label={t('pipeWiz.wizard.fromQueue')} /></h3>
                <div className="flex-1 min-h-0 overflow-auto rounded-md border border-border divide-y divide-border" data-testid="wizard-queue-list">
                  {queueRows === null && <p className="p-3 text-xs text-muted">…</p>}
                  {queueRows?.length === 0 && <p className="p-3 text-xs text-muted">{t('pipeWiz.wizard.queueEmpty')}</p>}
                  {queueRows?.map((q, i) => (
                    <button key={i} type="button" onClick={() => setSampleText((cur) => (cur.includes(q.raw_payload) ? cur : [q.raw_payload, ...cur.split(/\r?\n/).filter(Boolean)].slice(0, 5).join('\n')))}
                      className="w-full text-left p-2 hover:bg-surface-2/60 cursor-pointer">
                      <span className="block text-xs text-muted font-mono">{q.source}</span>
                      <span className="block text-xs font-mono truncate">{q.raw_payload}</span>
                    </button>
                  ))}
                </div>
              </div>
            </div>
          )}

          {step === 1 && spec && (
            <div className="h-full grid grid-cols-1 lg:grid-cols-[380px_minmax(0,1fr)] gap-4 min-h-0">
              <div className="space-y-3 overflow-auto min-h-0 pr-1">
                {!isSelect && <div>
                  <label className="block text-xs font-semibold mb-1">{t('pipeWiz.wizard.headerLabel')}</label>
                  <select value={spec.header} onChange={(e) => setSpec({ ...spec, header: e.target.value as HeaderFormat })} className="w-full bg-surface-2 border border-border rounded-md p-1.5 text-xs" data-testid="wizard-header">
                    {(['none', 'rfc3164', 'rfc5424'] as HeaderFormat[]).map((h) => <option key={h} value={h}>{t(`pipeWiz.header.${h}`)}</option>)}
                  </select>
                </div>}
                <div>
                  <span className="block text-xs font-semibold mb-1">{t('pipeWiz.wizard.bodyLabel')}</span>
                  <div className="flex flex-wrap gap-1" role="radiogroup">
                    {BODY_FORMATS.map((b) => (
                      <button key={b} type="button" role="radio" aria-checked={spec.body === b} data-testid={`wizard-body-${b}`}
                        onClick={() => {
                          setSpec({ ...spec, body: b, customRegex: b === 'raw' && !spec.customRegex ? (bareRule?.regex || '') : spec.customRegex });
                          if (b === 'select' && !spans.length && !aiBusy) void askAI(true);
                        }}
                        className={`px-2 py-1 rounded-md border text-xs cursor-pointer ${spec.body === b ? 'border-primary bg-primary/15 text-primary font-semibold' : 'border-border text-muted hover:text-foreground'}`}>
                        {t(`pipeWiz.body.${b}`)}
                      </button>
                    ))}
                  </div>
                </div>
                {spec.body === 'kv' && (
                  <div className="grid grid-cols-2 gap-2">
                    <label className="text-xs font-semibold">{t('pipeWiz.wizard.kvField')}
                      <select value={spec.kvField} onChange={(e) => setSpec({ ...spec, kvField: e.target.value as KVField })} className="mt-1 w-full bg-surface-2 border border-border rounded-md p-1.5 text-xs font-normal" data-testid="wizard-kv-field">
                        {KV_FIELDS.map((f) => <option key={f} value={f}>{t(`pipeWiz.delims.${f}`)}</option>)}
                      </select>
                    </label>
                    <label className="text-xs font-semibold">{t('pipeWiz.wizard.kvValue')}
                      <select value={spec.kvValue} onChange={(e) => setSpec({ ...spec, kvValue: e.target.value as KVValue })} className="mt-1 w-full bg-surface-2 border border-border rounded-md p-1.5 text-xs font-normal">
                        {KV_VALUES.map((f) => <option key={f} value={f}>{t(`pipeWiz.delims.${f}`)}</option>)}
                      </select>
                    </label>
                  </div>
                )}
                {spec.body === 'delimited' && (
                  <div className="grid grid-cols-2 gap-2">
                    <label className="text-xs font-semibold">{t('pipeWiz.wizard.delim')}
                      <select value={spec.delim} onChange={(e) => setSpec({ ...spec, delim: e.target.value as KVField })} className="mt-1 w-full bg-surface-2 border border-border rounded-md p-1.5 text-xs font-normal">
                        {KV_FIELDS.filter((f) => f !== 'space').map((f) => <option key={f} value={f}>{t(`pipeWiz.delims.${f}`)}</option>)}
                      </select>
                    </label>
                    <label className="text-xs font-semibold">{t('pipeWiz.wizard.columns')}
                      <input type="number" min={1} max={60} value={spec.columns} onChange={(e) => setSpec({ ...spec, columns: Math.max(1, Math.min(60, Number(e.target.value) || 1)) })} className="mt-1 w-full bg-surface-2 border border-border rounded-md p-1.5 text-xs font-normal" />
                    </label>
                  </div>
                )}
                {isSelect && (
                  <AIPanel ai={ai} info={aiInfo} busy={aiBusy} err={aiErr} onAsk={() => askAI(false)} onRules={() => askAI(true)} onSuggestIgnore={onSuggestIgnore}
                    sendSamples={sendSamples} onSendSamples={setSendSamples} />
                )}
                {spec.body !== 'raw' && !isSelect && (
                  <div>
                    <div className="flex items-center gap-1.5 mb-1"><label className="text-xs font-semibold" htmlFor="wizard-anchor">{t('pipeWiz.wizard.anchor')}</label><InfoHint text={t('pipeWiz.wizard.anchorHelp')} label={t('pipeWiz.wizard.anchor')} /></div>
                    <input id="wizard-anchor" value={spec.anchor} onChange={(e) => setSpec({ ...spec, anchor: e.target.value })} className="w-full bg-surface-2 border border-border rounded-md p-1.5 text-xs font-mono" data-testid="wizard-anchor" />
                  </div>
                )}
                <div>
                  <div className="flex items-center gap-1.5 mb-1"><label className="text-xs font-semibold" htmlFor="wizard-regex">{t('pipeWiz.wizard.regex')}</label><InfoHint text={spec.body === 'raw' ? t('pipeWiz.wizard.regexRawHelp') : isSelect ? t('pipeWiz.select.regexHelp') : t('pipeWiz.wizard.regexHelp')} label={t('pipeWiz.wizard.regex')} /></div>
                  <textarea id="wizard-regex" readOnly={spec.body !== 'raw'} value={spec.body === 'raw' ? spec.customRegex : (isSelect ? sel?.regex || '' : bareRule?.regex || '')}
                    onChange={(e) => setSpec({ ...spec, customRegex: e.target.value })} spellCheck={false} data-testid="wizard-regex"
                    className={`w-full h-24 bg-surface-2 border border-border rounded-md p-2 text-xs font-mono resize-none ${spec.body === 'raw' ? 'text-foreground' : 'text-muted'}`} />
                </div>
                {isSelect && sel?.error && <ErrorLine className="text-xs" err={sel.error} onRetry={() => setSelTick((n) => n + 1)} />}
                {bareRule?.error && !(isSelect && sel?.error) && <Notice tone="danger" size="xs" role="alert">{t(`pipeWiz.errors.${bareRule.error}`)}</Notice>}
              </div>
              <div className="flex flex-col min-h-0">
                {isSelect && samples[0] && (
                  <div className="mb-3 space-y-1.5" data-testid="wizard-select">
                    <h4 className="text-xs font-semibold flex items-center gap-1.5">{t('pipeFlow.unparsed.teachSelect')}<InfoHint text={t('pipeWiz.select.how')} label={t('pipeFlow.unparsed.teachSelect')} /></h4>
                    <SpanSelector line={samples[0]} spans={spans} onChange={setSpans} samples={group?.samples || samples} regions={regions} onRegions={setRegions} />
                    {sel?.regex && group && sel.group_total != null && (
                      <StatusBadge tone={sel.group_matched === sel.group_total ? 'ok' : 'warn'} testId="wizard-group-count"
                        label={t('pipeWiz.select.groupCount', { m: sel.group_matched ?? 0, n: sel.group_total ?? 0 })} />
                    )}
                  </div>
                )}
                <SplitStatus sp={split} err={splitErr} busy={busy} />
                <div className="flex-1 min-h-0 overflow-auto rounded-md border border-border mt-2" data-testid="wizard-split-table">
                  <table className="w-full text-xs text-left">
                    <thead className="bg-surface-2/60 text-muted sticky top-0">
                      <tr>
                        <th className="py-2 px-3 font-semibold">{t('pipeWiz.wizard.colKey')}</th>
                        <th className="py-2 px-3 font-semibold">{t('pipeWiz.wizard.colValue')}</th>
                        <th className="py-2 px-3 font-semibold">{t('pipeWiz.wizard.colAuto')}</th>
                      </tr>
                    </thead>
                    <tbody className="divide-y divide-border">
                      {fields.map((f) => (
                        <tr key={f.key}>
                          <td className="py-1.5 px-3 font-mono">{f.key}</td>
                          <td className="py-1.5 px-3 font-mono break-all">{f.value}</td>
                          <td className="py-1.5 px-3 text-muted">
                            {f.column ? colLabel(f.column) : f.extra ? t('pipeWiz.select.toExtraNamed', { name: f.key }) : '—'}
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              </div>
            </div>
          )}

          {step === 2 && spec && (
            <div className="h-full flex flex-col min-h-0 gap-2">
              <h3 className="text-xs font-semibold flex items-center gap-1.5">{t('pipeWiz.wizard.step.map')}<InfoHint text={<><p>{isSelect ? t('pipeWiz.select.mapDone') : t('pipeWiz.wizard.mapHelp')}</p>{spec.header !== 'none' && <p className="mt-1">{t('pipeWiz.wizard.headerTimeNote', { fields: HEADER_GROUPS[spec.header].join(', ') })}</p>}</>} label={t('pipeWiz.wizard.step.map')} /></h3>
              {spec.body === 'raw' && <Notice tone="warn" role="status" size="xs">{t('pipeWiz.wizard.rawNoMap')}</Notice>}
              <div className="flex-1 min-h-0 overflow-auto rounded-md border border-border" data-testid="wizard-map-table">
                <table className="w-full text-xs text-left">
                  <thead className="bg-surface-2/60 text-muted sticky top-0">
                    <tr>
                      <th className="py-2 px-3 font-semibold">{t('pipeWiz.wizard.colKey')}</th>
                      <th className="py-2 px-3 font-semibold">{t('pipeWiz.wizard.colValue')}</th>
                      <th className="py-2 px-3 font-semibold w-[280px]">{t('pipeWiz.wizard.colTarget')}</th>
                    </tr>
                  </thead>
                  <tbody className="divide-y divide-border">
                    {fields.map((f) => {
                      const auto = f.column && !mapping[f.key];
                      // A raw expression has no mapping (the group name must be the target); a body key becomes a VRL path, so it must be an identifier.
                      const mappable = spec.body !== 'raw' && !isSelect && (isGroupField(f.key) || /^[A-Za-z_][A-Za-z0-9_]*$/.test(f.key));
                      return (
                        <tr key={f.key}>
                          <td className="py-1.5 px-3 font-mono">{f.key}{isGroupField(f.key) && <span className="ml-1 text-xs text-muted">({t('pipeWiz.wizard.groupField')})</span>}</td>
                          <td className="py-1.5 px-3 font-mono break-all">{f.value}</td>
                          <td className="py-1.5 px-3">
                            {/* Map to a column, or rename in place (written to Additional info under that name). */}
                            {(() => {
                              const cur = mapping[f.key] || '';
                              const custom = !!cur && !(TARGET_KEYS as readonly string[]).includes(cur);
                              return (
                                <div className="flex gap-1">
                                  <select value={custom ? '__custom' : cur} onChange={(e) => setMapping({ ...mapping, [f.key]: e.target.value === '__custom' ? (custom ? cur : f.key.replace(/[^A-Za-z0-9_]/g, '_')) : e.target.value })} data-testid={`wizard-map-${f.key}`} disabled={!mappable}
                                    title={mappable ? undefined : t(spec.body === 'raw' ? 'pipeWiz.wizard.rawNoMap' : 'pipeWiz.wizard.notIdent')}
                                    className="flex-1 min-w-0 bg-surface-2 border border-border rounded-md p-1 text-xs">
                                    <option value="">{auto ? t('pipeWiz.wizard.autoTo', { col: colLabel(f.column!) }) : t('pipeWiz.wizard.noMap')}</option>
                                    {TARGET_KEYS.map((k) => <option key={k} value={k}>{targetLabel(k)}</option>)}
                                    <option value="__custom">{t('pipeWiz.select.custom')}</option>
                                  </select>
                                  {custom && mappable && (
                                    <input value={cur} onChange={(e) => setMapping({ ...mapping, [f.key]: e.target.value.replace(/[^A-Za-z0-9_]/g, '_') })} data-testid={`wizard-map-custom-${f.key}`}
                                      title={t('pipeWiz.select.toExtraNamed', { name: cur })} className="w-28 bg-surface-2 border border-border rounded-md px-1 text-xs font-mono" />
                                  )}
                                </div>
                              );
                            })()}
                          </td>
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              </div>
            </div>
          )}

          {step === 3 && (
            <PreviewStep preview={preview} busy={busy} samples={samples} colLabel={colLabel} />
          )}

          {step === 4 && rule && (
            <div className="h-full grid grid-cols-1 lg:grid-cols-2 gap-4 min-h-0">
              <div className="space-y-3">
                <div className="flex items-center gap-1.5"><label className="text-xs font-semibold" htmlFor="wizard-name">{t('pipeWiz.wizard.name')} <span aria-hidden className="text-danger">*</span></label><InfoHint text={t('pipeWiz.wizard.nameHelp')} label={t('pipeWiz.wizard.name')} /></div>
                <input id="wizard-name" value={name} onChange={(e) => setName(e.target.value)} maxLength={200} aria-required="true" className="w-full bg-surface-2 border border-border rounded-md p-2 text-xs" data-testid="wizard-name" />
                <div className="rounded-md border border-border bg-surface-2/40 p-3 text-xs space-y-1.5">
                  <h3 className="text-xs font-semibold flex items-center gap-1.5">{t('pipeWiz.wizard.effectTitle')}<InfoHint text={t('pipeWiz.wizard.effect2')} label={t('pipeWiz.wizard.effectTitle')} /></h3>
                  <p>{t('pipeWiz.wizard.effect1')}</p>
                  <p>{t('pipeWiz.wizard.effect3')}</p>
                </div>
                {queueMatched === null ? (
                  <p className="text-xs text-muted" data-testid="wizard-reprocess-counting">{t('pipeWiz.wizard.reprocessCounting')}</p>
                ) : queuedN > 0 ? (
                  <div className="flex items-start gap-2 text-xs rounded-md border border-primary/40 p-2.5">
                    <label className="flex items-start gap-2 cursor-pointer">
                      <input type="checkbox" checked={reprocess} onChange={(e) => setReprocess(e.target.checked)} disabled={saving} className="mt-0.5" data-testid="wizard-reprocess" />
                      <span className="font-semibold">{t('pipeWiz.wizard.reprocess', { n: fmtNum(queuedN) })}</span>
                    </label>
                    <InfoHint text={t('pipeWiz.wizard.reprocessHint')} label={t('pipeWiz.wizard.reprocess', { n: fmtNum(queuedN) })} />
                  </div>
                ) : (
                  <p className="text-xs text-muted" data-testid="wizard-reprocess-none">{t('pipeWiz.wizard.reprocessNoneQueued')}</p>
                )}
              </div>
              <div className="min-h-0 overflow-auto space-y-2">
                <h3 className="text-xs font-semibold">{t('pipeWiz.wizard.summary')}</h3>
                <p className="text-xs text-muted">{t('pipeWiz.wizard.storedAs')}</p>
                <pre className="text-xs font-mono bg-surface-2 border border-border rounded-md p-2 whitespace-pre-wrap break-all" data-testid="wizard-final-regex">{rule.regex}</pre>
                {/* In selection mode the mapping lives in named groups (fieldMappings "{}"): show the group names instead of a bare "{}". */}
                {rule.fieldMappings && rule.fieldMappings.trim() !== '{}' ? (
                  <pre className="text-xs font-mono bg-surface-2 border border-border rounded-md p-2 whitespace-pre-wrap break-all">{rule.fieldMappings}</pre>
                ) : rule.groupFields.length > 0 ? (
                  <p className="text-xs text-muted" data-testid="wizard-final-groups">{t('pipeWiz.wizard.storedGroups', { names: rule.groupFields.join(', ') })}</p>
                ) : null}
              </div>
            </div>
          )}
        </div>

        <div className="px-5 py-3 border-t border-border flex items-center gap-2 shrink-0">
          <Button size="sm" variant="secondary" onClick={() => setStep((s) => Math.max(0, s - 1))} disabled={step === 0 || saving} leftIcon={<ChevronLeft className="w-3.5 h-3.5" aria-hidden />}>
            {t('pipeWiz.wizard.back')}
          </Button>
          <span className="text-xs text-muted">{t('pipeWiz.wizard.stepOf', { n: step + 1, total: STEPS.length })}</span>
          {step < STEPS.length - 1 ? (
            <Button size="sm" variant="primary" onClick={goNext} disabled={!canNext || busy} data-testid="wizard-next" className="ml-auto" rightIcon={<ChevronRight className="w-3.5 h-3.5" aria-hidden />}>
              {t('pipeWiz.wizard.next')}
            </Button>
          ) : (
            <Button size="sm" variant="primary" onClick={save} disabled={saving || !name.trim() || queueMatched === null} data-testid="wizard-save" className="ml-auto" leftIcon={<Save className="w-3.5 h-3.5" aria-hidden />}>
              {saving ? (savePhase === 'reprocess' ? t('pipeWiz.wizard.reprocessing', { n: fmtNum(queuedN) }) : t('pipeWiz.wizard.saving')) : t('pipeWiz.wizard.save')}
            </Button>
          )}
        </div>
      </div>
    </div>
  );
}

/** AI (or rule-based) suggestion: what the log is, the suggested action and why, the fields (confidence, reason, problem) and the model used. */
export function AIPanel({ ai, info, busy, err, onAsk, onRules, onSuggestIgnore, sendSamples, onSendSamples }: {
  ai: AIProposal | null; info?: AIProposal | null; busy: boolean; err: string | null; onAsk: () => void; onRules: () => void; onSuggestIgnore?: () => void;
  sendSamples?: boolean; onSendSamples?: (v: boolean) => void;
}) {
  const { t, locale } = useI18n();
  const loc = (l?: { tr: string; en: string }) => (l ? (locale === 'en' ? l.en : l.tr) : '');
  const fields = ai?.fields ?? [];
  const active = !!info?.provider_active;
  return (
    <div className="rounded-md border border-primary/40 p-2.5 space-y-2 text-xs" data-testid="wizard-ai-panel">
      {info && !active && (
        <p className="text-muted" data-testid="wizard-ai-noprovider">{t('pipeWiz.select.noProvider')} <a href="/settings?tab=assistant" target="_blank" rel="noopener noreferrer" className="text-primary underline">{t('pipeWiz.select.openSettings')}</a></p>
      )}
      {info && active && <p className="text-muted" data-testid="wizard-ai-provider">{t('pipeWiz.select.provider', { name: info.provider || '', pol: info.data_policy || '' })}</p>}
      <div className="flex flex-wrap gap-1.5">
        <button type="button" onClick={onAsk} disabled={busy || !active} title={!active ? t('pipeWiz.select.noProvider') : undefined} data-testid="wizard-ai-ask"
          className="px-2 py-1 rounded-md border border-border-strong text-foreground hover:bg-surface-2 font-medium flex items-center gap-1 disabled:opacity-40 cursor-pointer">
          <Sparkles className="w-3.5 h-3.5" aria-hidden /> {t('pipeWiz.select.aiAsk')}
        </button>
        <button type="button" onClick={onRules} disabled={busy} data-testid="wizard-ai-rules"
          className="px-2 py-1 rounded-md border border-border-strong text-foreground hover:bg-surface-2 flex items-center gap-1 disabled:opacity-40 cursor-pointer">
          <ListChecks className="w-3.5 h-3.5" aria-hidden /> {t('pipeWiz.select.rulesAsk')}
        </button>
      </div>
      {active && onSendSamples && (
        info?.samples_allowed
          ? <label className="flex items-center gap-1.5"><input type="checkbox" checked={!!sendSamples} onChange={(e) => onSendSamples(e.target.checked)} data-testid="wizard-ai-send-samples" />{t('pipeWiz.select.sendSamples')}</label>
          : <p className="text-muted">{t('pipeWiz.select.sendSamplesStrict')}</p>
      )}
      {active && info?.sent && (
        <details data-testid="wizard-ai-sent">
          <summary className="cursor-pointer text-muted">{t('pipeWiz.select.sentTitle')}</summary>
          <p className="text-muted mt-1">{t('pipeWiz.select.sentNote')}</p>
          <pre className="mt-1 font-mono text-xs whitespace-pre-wrap break-all max-h-32 overflow-auto bg-surface-2 border border-border rounded p-1.5">{info.sent}</pre>
        </details>
      )}
      {busy && <p className="text-muted" data-testid="wizard-ai-busy">{t('pipeWiz.select.aiBusyLarge')}</p>}
      <ErrorLine err={err} onRetry={active ? onAsk : onRules} />
      {ai && !busy && (
        <div className="space-y-1.5" data-testid="wizard-ai-result">
          <MetaList
            layout="grid"
            items={[
              { label: t('pipeWiz.select.aiKind'), value: <b>{ai.kind}</b>, hidden: !ai.kind },
              { label: t('pipeWiz.select.aiProduct'), value: ai.product, hidden: !ai.product || ai.product === 'unknown' },
              {
                label: t('pipeWiz.select.aiAction'),
                hidden: !ai.action,
                value: ai.action ? (
                  <span className="flex flex-wrap items-center gap-1">
                    <StatusBadge tone={ai.action === 'ignore' ? 'danger' : ai.action === 'parse' ? 'ok' : 'neutral'} label={t(`pipeWiz.select.act.${ai.action}`)} testId="wizard-ai-action" />
                    {ai.action_reason && <span>{ai.action_reason}</span>}
                  </span>
                ) : null,
              },
            ]}
          />
          {ai.action === 'ignore' && onSuggestIgnore && (
            <button type="button" onClick={onSuggestIgnore} data-testid="wizard-ai-ignore" className="px-2 py-1 rounded-md border border-border-strong text-danger hover:bg-danger/10 flex items-center gap-1 cursor-pointer">
              <Ban className="w-3.5 h-3.5" aria-hidden /> {t('pipeWiz.select.ignoreInstead')}
            </button>
          )}
          {ai.fallback && <Notice role="status" tone={ai.model ? 'warn' : 'neutral'} size="xs" testId="wizard-ai-fallback">{loc(ai.fallback_reason)}</Notice>}
          {fields.length > 0 && (
            <ul className="space-y-0.5" data-testid="wizard-ai-fields">
              {fields.map((f, i) => (
                <li key={i} className="flex flex-wrap items-center gap-x-2 gap-y-0.5">
                  <span><span className="font-mono">{f.name}</span> = <span className="font-mono break-all">{(f.value || '').slice(0, 60)}</span></span>
                  {f.confidence ? <StatusBadge tone="neutral" dot={false} label={f.confidence} /> : null}
                  {f.rule ? <StatusBadge tone="info" dot={false} label={t('pipeWiz.select.ruleBased')} /> : null}
                  {f.problem ? <StatusBadge tone="danger" label={t(`pipeWiz.select.problem.${f.problem}`)} /> : (f.why_loc || f.why) ? <span className="text-muted">{loc(f.why_loc) || f.why}</span> : null}
                </li>
              ))}
            </ul>
          )}
          <p className="text-muted flex flex-wrap gap-x-2">
            <span>{t('pipeWiz.select.aiSamples', { m: ai.sample_matched, n: ai.samples })}</span>
            {(ai.group_total ?? 0) > 0 && <span>{t('pipeWiz.select.groupCount', { m: ai.group_matched, n: ai.group_total })}</span>}
            {ai.model?.source && <span>{ai.model.source === 'external' ? t('pipeWiz.select.extModel', { p: ai.model.provider || '', m: ai.model.model || '' }) : t('pipeWiz.select.localModel')}</span>}
          </p>
          <p className="text-muted">{t('pipeWiz.select.review')}</p>
        </div>
      )}
    </div>
  );
}

function SplitStatus({ sp, err, busy }: { sp: SamplePreview | null; err: string | null; busy: boolean }) {
  const { t } = useI18n();
  if (busy && !sp) return <p className="text-xs text-muted">{t('pipeWiz.wizard.splitting')}</p>;
  if (err) return <ErrorLine className="text-xs" err={err} />;
  if (!sp) return null;
  if (sp.builtin_first) return <Notice tone="warn" role="status" size="xs" testId="wizard-builtin-first">{t('pipeWiz.wizard.builtinFirst', { name: t(`pipeWiz.builtin.names.${sp.builtin_first}`) })}</Notice>;
  if (!sp.matched) return <Notice tone="danger" role="alert" size="xs" testId="wizard-no-match">{t('pipeWiz.wizard.noMatch')}</Notice>;
  return <Notice tone="ok" role="status" size="xs" testId="wizard-split-ok">{t('pipeWiz.wizard.splitOk', { n: sp.fields?.length || 0 })}</Notice>;
}

function PreviewStep({ preview, busy, samples, colLabel }: { preview: PreviewResp | null; busy: boolean; samples: string[]; colLabel: (c: string) => string }) {
  const { t } = useI18n();
  if (busy && !preview) return <p className="text-xs text-muted">{t('pipeWiz.wizard.previewing')}</p>;
  if (!preview) return null;
  if (!preview.valid) return <ErrorLine className="text-xs" err={preview.error} />;
  const sps = (preview.samples || []).slice(0, 4);
  const cols = SHOW_COLUMNS.filter((c) => sps.some((s) => s.columns && (s.columns[c] || '') !== '' && s.columns[c] !== COLUMN_DEFAULTS[c]));
  const q = preview.queue;
  return (
    <div className="h-full grid grid-cols-1 fit:grid-cols-[minmax(0,1fr)_420px] gap-4 min-h-0" data-testid="wizard-preview">
      <div className="flex flex-col min-h-0 gap-2">
        <div className="flex flex-wrap gap-2">
          {sps.map((s, i) => (
            <span key={i} className="inline-flex items-center gap-1.5 text-xs">
              {t('pipeWiz.wizard.sampleN', { n: i + 1 })}
              <StatusBadge tone={s.matched && !s.builtin_first && !s.shadowed_by ? 'ok' : 'warn'}
                label={s.builtin_first ? t('pipeWiz.wizard.statusBuiltin') : s.shadowed_by ? t('pipeWiz.wizard.statusShadowed', { name: s.shadowed_by }) : s.matched ? t('pipeWiz.wizard.statusMatched') : t('pipeWiz.wizard.statusNoMatch')} />
            </span>
          ))}
        </div>
        {sps.some((s) => s.time_error) && <Notice tone="warn" role="status" size="xs" testId="wizard-time-error">{t('pipeWiz.wizard.timeError', { v: sps.find((s) => s.time_error)?.time_error || '' })}</Notice>}
        {sps.some((s) => s.matched && s.time_source === 'now') && <p className="text-xs text-muted">{t('pipeWiz.wizard.timeNow')}</p>}
        <div className="flex-1 min-h-0 overflow-auto rounded-md border border-border">
          <table className="w-full text-xs text-left" data-testid="wizard-preview-table">
            <thead className="bg-surface-2/60 text-muted sticky top-0">
              <tr>
                <th className="py-2 px-3 font-semibold">{t('pipeWiz.wizard.colColumn')}</th>
                {sps.map((_, i) => <th key={i} className="py-2 px-3 font-semibold">{t('pipeWiz.wizard.sampleN', { n: i + 1 })}</th>)}
              </tr>
            </thead>
            <tbody className="divide-y divide-border">
              {cols.map((c) => (
                <tr key={c}>
                  <td className="py-1.5 px-3 text-muted whitespace-nowrap">{colLabel(c)} <span className="font-mono text-xs">{c}</span></td>
                  {sps.map((s, i) => <td key={i} className="py-1.5 px-3 font-mono break-all">{s.matched ? s.columns?.[c] || '' : '—'}</td>)}
                </tr>
              ))}
              <tr>
                <td className="py-1.5 px-3 text-muted">{t('pipeWiz.wizard.queryType')}</td>
                {sps.map((s, i) => <td key={i} className="py-1.5 px-3 font-mono">{s.matched ? s.query_type : '—'}</td>)}
              </tr>
              <tr>
                <td className="py-1.5 px-3 text-muted">{t('pipeWiz.wizard.extraFieldsRow')}</td>
                {sps.map((s, i) => <td key={i} className="py-1.5 px-3 font-mono break-all text-xs">{s.extra_fields ? JSON.stringify(s.extra_fields) : '—'}</td>)}
              </tr>
            </tbody>
          </table>
        </div>
        {samples.length > sps.length && <p className="text-xs text-muted">{t('pipeWiz.wizard.moreSamples', { n: samples.length - sps.length })}</p>}
      </div>
      <div className="flex flex-col min-h-0 gap-2">
        <h3 className="text-xs font-semibold flex items-center gap-1.5"><Inbox className="w-3.5 h-3.5" />{t('pipeWiz.wizard.queueTitle')}</h3>
        {preview.queue_error && <Notice tone="warn" role="status" size="xs">{preview.queue_error}</Notice>}
        {q && <p className="text-xs text-muted" data-testid="wizard-queue-matched">{t('pipeWiz.wizard.queueMatched', { m: q.matched, n: q.scanned })}</p>}
        <div className="flex-1 min-h-0 overflow-auto rounded-md border border-border divide-y divide-border">
          {(q?.examples || []).map((e, i) => (
            <div key={i} className="p-2 text-xs space-y-0.5">
              <div className="font-mono text-xs text-muted truncate">{e.source}</div>
              <div className="font-mono text-xs text-muted truncate">{e.raw}</div>
              <div className="font-mono">{['db_user', 'client_ip', 'db_name', 'sql_query'].map((c) => `${c}=${e.columns?.[c] || ''}`).join('  ')}</div>
            </div>
          ))}
          {q && q.examples.length === 0 && <p className="p-3 text-xs text-muted">{t('pipeWiz.wizard.queueNone')}</p>}
        </div>
      </div>
    </div>
  );
}
