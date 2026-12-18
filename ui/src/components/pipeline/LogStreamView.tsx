// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Pipeline -> Parsing -> Unrecognized logs: lines no parser recognised (neither the built-in recognisers nor a user parse rule). They were
// NOT written to the event table; they wait raw in the queue (GET /api/v1/system/unparsed?scope=queue). Every action shows what will match
// and its effect before anything is saved:
//   - Teach this format  -> wizard: parse rule (PARSER_RULE). Similar lines are read and stored from now on; queued ones can be reprocessed.
//   - Delete from queue  -> creates NO rule (POST /api/v1/system/unparsed/discard); the same line lands here again if it arrives again.
//   - Stop taking these  -> raw-text rule (IGNORE): matching lines are not stored and are counted under the rule name (Flow).
// Events whose type could not be determined (UNKNOWN) are not listed here: they ARE stored (visible under Diagnostics).
//
// Default view is Shapes (GET /api/v1/system/unparsed/groups): lines of the same format collapse into one row, changing parts shown as *;
// obvious noise (polls, probes, health checks) carries a "Noise candidate" badge as a suggestion only. "Raw lines" lists the lines one by one.

import React, { useEffect, useMemo, useState, useRef } from 'react';
import { useModalFocus } from '@/components/ui/useModalFocus';
import { fmtClockOrDate, fmtNum, fmtTimeSec } from '@/lib/format';
import { CheckCircle, Trash2, Ban, Wand2, Sparkles, Layers, List } from 'lucide-react';
import { useI18n } from '@/i18n';
import { fetchWithRetry } from '@/lib/api';
import ReevaluateBar from '@/components/pipeline/ReevaluateBar';
import InfoHint from '@/components/ui/InfoHint';
import { useConfigAccess } from '@/components/shell/useConfigAccess';
import AdminOnlyNote from '@/components/ui/AdminOnlyNote';
import { useToast } from '@/components/ui/Toast';
import Toolbar from '@/components/ui/Toolbar';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import DataTable, { type Column } from '@/components/ui/DataTable';
import StatusBadge from '@/components/ui/StatusBadge';
import MetaList from '@/components/ui/MetaList';
import Notice from '@/components/ui/Notice';
import Button from '@/components/ui/Button';
import { apiErrorText } from '@/lib/apiError';
import ParseRuleWizard, { type WizardGroup } from './ParseRuleWizard';
import { detect, escapeRegex } from './parseWizardLib';
import ErrorLine from './ErrorLine';
import { isServerDown } from './friendlyError';

interface QueueLine {
  log_id: string;
  event_time: string;
  source: string;
  raw_payload: string;
  count?: number;
}

type Action = 'discard' | 'ignore';

type Loc = { tr: string; en: string };
interface TemplateGroup {
  source: string; template: string; typed_template: string; parts: { text?: string; var?: string }[]; count: number;
  first_seen: string; last_seen: string; sample: string; sample_log_id: string; samples: string[]; ignore_regex: string; score: number;
  format: { header: string; body: string; app?: string }; noise?: { reason: Loc }; explain?: Loc[];
}
interface GroupsResponse { groups?: TemplateGroup[]; total?: number; groups_total?: number; error?: string; message?: string }

/** A shape with its changing parts highlighted as "*" (hover shows the part's type). */
function TemplateText({ parts, className = '' }: { parts: TemplateGroup['parts']; className?: string }) {
  return (
    <span className={`font-mono ${className}`}>
      {parts.map((p, i) => (p.var
        ? <span key={i} className="px-0.5 mx-px rounded-sm bg-primary/20 text-primary font-bold" title={p.var}>*</span>
        : <span key={i}>{p.text}</span>))}
    </span>
  );
}

/** Explanations of the action buttons, behind one (i) next to them (the buttons themselves carry short labels). */
function ActionsHelp({ items }: { items: [string, string][] }) {
  const { t } = useI18n();
  return (
    <InfoHint
      label={t('pipeFlow.unparsed.actionsHelp')}
      text={<ul className="space-y-1.5">{items.map(([title, body]) => <li key={title}><b>{title}</b>: {body}</li>)}</ul>}
    />
  );
}

export default function LogStreamView({ onChanged }: { onChanged?: () => void }) {
  const { t, locale } = useI18n();
  const loc = (l?: Loc) => (l ? (locale === 'en' ? l.en : l.tr) : '');
  const { canConfigure } = useConfigAccess();
  const rawToast = useToast();
  const toast: typeof rawToast = (msg, kind) => rawToast(isServerDown(String(msg)) ? t('pipeWiz.select.serverDown') : msg, kind);
  const [view, setView] = useState<'groups' | 'raw'>('groups');
  const [groups, setGroups] = useState<TemplateGroup[]>([]);
  const [gTotals, setGTotals] = useState<{ total: number; groups: number }>({ total: 0, groups: 0 });
  const [gLoaded, setGLoaded] = useState(false);
  const [gErr, setGErr] = useState<string | null>(null);
  const [selGroup, setSelGroup] = useState<TemplateGroup | null>(null);
  const [gAction, setGAction] = useState<Action | null>(null);
  const [wizard, setWizard] = useState<{ sample: string; group?: WizardGroup; ai?: boolean; tg?: TemplateGroup } | null>(null);
  const groupKey = (g: TemplateGroup) => `${g.source}\u0000${g.typed_template}`;

  const fetchGroups = async () => {
    const { data: d, ok, status } = await fetchWithRetry<GroupsResponse | string>('/api/v1/system/unparsed/groups?limit=100', { bypassCache: true });
    if (ok && d && typeof d === 'object' && Array.isArray(d.groups)) {
      const list = d.groups;
      setGroups(list);
      setGTotals({ total: d.total || 0, groups: d.groups_total || 0 });
      setGErr(null);
      setSelGroup((cur) => (cur ? list.find((g) => groupKey(g) === groupKey(cur)) || null : cur));
    } else if (!ok) {
      const txt = typeof d === 'string' ? d : (d && (d.error || d.message)) || '';
      const down = !status || status === 502 || status === 503 || status === 504 || /upstream_unavailable/i.test(String(txt));
      setGErr(down ? `__qs_server_down__HTTP ${status || '—'}` : String(txt || `HTTP ${status}`));
    }
    setGLoaded(true);
  };
  useEffect(() => {
    if (view !== 'groups') return;
    fetchGroups();
    const iv = setInterval(fetchGroups, 15000);
    return () => clearInterval(iv);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [view]);
  const gDone = (msg: string) => {
    setSelGroup(null);
    setGAction(null);
    toast(msg, 'success');
    fetchGroups();
    onChanged?.();
  };
  const [lines, setLines] = useState<QueueLine[]>([]);
  const [loaded, setLoaded] = useState(false);
  const [selected, setSelected] = useState<QueueLine | null>(null);
  const [hidden, setHidden] = useState<Set<string>>(new Set());
  const [action, setAction] = useState<Action | null>(null);
  const [wizardSample, setWizardSample] = useState<string | null>(null);

  const fetchLines = async () => {
    // The 5 s poll must not read from the client cache.
    const { data: d, ok } = await fetchWithRetry<QueueLine[]>('/api/v1/system/unparsed?limit=300&scope=queue', { bypassCache: true });
    if (ok && Array.isArray(d)) {
      const grouped: QueueLine[] = [];
      d.forEach((l) => {
        if (hidden.has(l.raw_payload)) return;
        const g = grouped.find((x) => x.raw_payload === l.raw_payload && x.source === l.source);
        if (g) {
          g.count = (g.count || 1) + 1;
          if (new Date(l.event_time) > new Date(g.event_time)) {
            g.event_time = l.event_time;
            g.log_id = l.log_id;
          }
        } else {
          grouped.push({ ...l, count: 1 });
        }
      });
      setLines(grouped.slice(0, 100));
    }
    setLoaded(true);
  };

  useEffect(() => {
    if (view !== 'raw') return;
    fetchLines();
    const interval = setInterval(fetchLines, 5000);
    return () => clearInterval(interval);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [hidden, view]);

  const total = lines.reduce((n, l) => n + (l.count || 1), 0);
  const sel = selected;
  const det = useMemo(() => (sel ? detect(sel.raw_payload) : null), [sel]);
  const done = (msg: string) => {
    if (sel) setHidden((prev) => new Set(prev).add(sel.raw_payload));
    setSelected(null);
    setAction(null);
    toast(msg, 'success');
    onChanged?.();
  };
  const fmtFormat = (header: string, body: string) => `${t(`pipeFlow.header.${header}`)} + ${t(`pipeFlow.body.${body}`)}`;

  const groupCols: Column<TemplateGroup>[] = [
    { key: 'count', header: t('pipeFlow.unparsed.colLines'), className: 'w-px whitespace-nowrap text-right tabular-nums', headerClassName: 'text-right',
      render: (g) => <span data-testid="unparsed-group-count">{fmtNum(g.count)}</span> },
    { key: 'shape', header: t('pipeFlow.unparsed.colShape'), className: 'w-full max-w-0',
      render: (g) => (
        <div className="min-w-0">
          <div className="flex items-center gap-2 min-w-0">
            <span className="truncate text-sm"><TemplateText parts={g.parts} /></span>
            {g.noise && <StatusBadge tone="danger" label={t('pipeFlow.unparsed.noiseBadge')} title={loc(g.noise.reason)} testId="unparsed-noise-badge" className="shrink-0" />}
          </div>
          <div className="truncate text-xs font-mono text-muted">{g.source}</div>
        </div>
      ) },
    { key: 'last', header: t('pipeFlow.unparsed.colLast'), className: 'w-px whitespace-nowrap text-xs text-muted tabular-nums',
      render: (g) => <span title={fmtTimeSec(g.last_seen)}>{fmtClockOrDate(g.last_seen)}</span> },
  ];
  const rawCols: Column<QueueLine>[] = [
    { key: 'count', header: t('pipeFlow.unparsed.colLines'), className: 'w-px whitespace-nowrap text-right tabular-nums', headerClassName: 'text-right',
      render: (l) => fmtNum(l.count || 1) },
    { key: 'line', header: t('pipeFlow.unparsed.colLine'), className: 'w-full max-w-0',
      render: (l) => (
        <div className="min-w-0">
          <div className="truncate font-mono text-sm">{l.raw_payload || t('pipeWiz.unparsed.emptyRaw')}</div>
          <div className="truncate text-xs font-mono text-muted">{l.source}</div>
        </div>
      ) },
    { key: 'last', header: t('pipeFlow.unparsed.colLast'), className: 'w-px whitespace-nowrap text-xs text-muted tabular-nums',
      render: (l) => <span title={fmtTimeSec(l.event_time)}>{fmtClockOrDate(l.event_time)}</span> },
  ];

  const hasDetail = view === 'groups' ? !!selGroup : !!(sel && det);
  const wizGroup = (g: TemplateGroup): WizardGroup => ({ typed: g.typed_template, total: g.count, samples: g.samples });

  return (
    <div className="flex-1 flex flex-col gap-3 overflow-hidden min-h-0">
      <Toolbar
        segmented={
          <SegmentedFilter
            label={t('pipeFlow.unparsed.listTitle')}
            value={view}
            onChange={(id) => setView(id as 'groups' | 'raw')}
            options={[
              { id: 'groups', label: <><Layers className="h-3.5 w-3.5" aria-hidden="true" />{t('pipeFlow.unparsed.viewGroups')}</>, testId: 'unparsed-view-groups' },
              { id: 'raw', label: <><List className="h-3.5 w-3.5" aria-hidden="true" />{t('pipeFlow.unparsed.viewRaw')}</>, testId: 'unparsed-view-raw' },
            ]}
          />
        }
        filters={view === 'groups' ? <InfoHint text={t('pipeFlow.unparsed.groupHelp')} label={t('pipeFlow.unparsed.viewGroups')} /> : undefined}
        meta={view === 'groups'
          ? <span data-testid="unparsed-group-counts">{t('pipeFlow.unparsed.groupCounts', { n: fmtNum(gTotals.total), k: fmtNum(gTotals.groups) })}</span>
          : <span data-testid="unparsed-counts">{t('pipeFlow.unparsed.counts', { n: fmtNum(total), k: fmtNum(lines.length) })}</span>}
        actions={canConfigure ? <ReevaluateBar onChanged={() => { fetchGroups(); onChanged?.(); }} /> : undefined}
      />
      <Notice tone="warn" role="status" testId="unparsed-not-stored" className="shrink-0">
        <span className="inline-flex items-center gap-1">{t('pipeFlow.unparsed.notStoredShort')}<InfoHint text={t('pipeFlow.unparsed.notStored')} label={t('pipeFlow.unparsed.listTitle')} /></span>
      </Notice>
      <div className={`flex-1 min-h-0 grid grid-cols-1 gap-3 ${hasDetail ? 'md:grid-cols-[minmax(0,1fr)_minmax(0,1fr)]' : ''}`}>
        <div className="min-h-0 overflow-auto custom-scrollbar rounded-lg border border-border bg-surface">
          {view === 'groups' ? (
            <>
              <ErrorLine className="text-xs px-3 pt-2" err={gErr} onRetry={fetchGroups} />
              {(groups.length > 0 || (gLoaded && !gErr)) && (
                <DataTable
                  columns={groupCols}
                  rows={groups}
                  rowKey={groupKey}
                  onRowClick={setSelGroup}
                  rowCurrent={(g) => !!selGroup && groupKey(selGroup) === groupKey(g)}
                  rowLabel={(g) => g.template}
                  rowTestId="unparsed-group-row"
                  ariaLabel={t('pipeFlow.unparsed.listTitle')}
                  stickyHeader
                  dense
                  emptyTitle={t('pipeFlow.unparsed.empty')}
                  emptyDescription={t('pipeFlow.unparsed.emptyHint')}
                  emptyIcon={CheckCircle}
                />
              )}
            </>
          ) : (
            (lines.length > 0 || loaded) && (
              <DataTable
                columns={rawCols}
                rows={lines}
                rowKey={(l) => l.log_id}
                onRowClick={setSelected}
                rowCurrent={(l) => selected?.log_id === l.log_id}
                rowLabel={(l) => l.raw_payload.slice(0, 80)}
                rowTestId="unparsed-row-queue"
                ariaLabel={t('pipeFlow.unparsed.listTitle')}
                stickyHeader
                dense
                emptyTitle={t('pipeFlow.unparsed.empty')}
                emptyDescription={t('pipeFlow.unparsed.emptyHint')}
                emptyIcon={CheckCircle}
              />
            )
          )}
        </div>
        {view === 'groups' && selGroup && (
          <section className="min-h-0 overflow-auto custom-scrollbar rounded-lg border border-border bg-surface p-4 flex flex-col gap-3" data-testid="unparsed-group-detail" aria-label={t('pipeFlow.unparsed.template')}>
            <h3 className="text-sm font-medium">{t('pipeFlow.unparsed.template')}</h3>
            <MetaList
              items={[
                { label: t('pipeFlow.unparsed.sender'), value: <span className="font-mono">{selGroup.source}</span> },
                { label: t('pipeFlow.unparsed.colLines'), value: fmtNum(selGroup.count) },
                { label: t('pipeFlow.unparsed.first'), value: fmtClockOrDate(selGroup.first_seen), title: fmtTimeSec(selGroup.first_seen) },
                { label: t('pipeFlow.unparsed.last'), value: fmtClockOrDate(selGroup.last_seen), title: fmtTimeSec(selGroup.last_seen) },
                { label: t('pipeFlow.unparsed.detected'), value: fmtFormat(selGroup.format.header, selGroup.format.body), testId: 'unparsed-detected' },
              ]}
            />
            <div className="text-sm bg-surface-2 p-2.5 rounded-md break-all" data-testid="unparsed-group-template"><TemplateText parts={selGroup.parts} /></div>
            {(selGroup.explain?.length || 0) > 0 && (
              <div className="text-xs"><span className="font-medium">{t('pipeFlow.unparsed.whyGrouped')}</span>
                <ul className="list-disc pl-4 text-muted">{selGroup.explain!.map((e, i) => <li key={i}>{loc(e)}</li>)}</ul>
              </div>
            )}
            {selGroup.noise && <Notice tone="warn" role="status" size="xs">{loc(selGroup.noise.reason)}</Notice>}
            <details className="text-xs">
              <summary className="cursor-pointer text-muted">{t('pipeFlow.unparsed.samples')} ({selGroup.samples.length})</summary>
              <pre className="mt-1 font-mono text-foreground whitespace-pre-wrap break-all max-h-28 overflow-auto custom-scrollbar">{selGroup.samples.join('\n')}</pre>
            </details>
            <div className="border-t border-border pt-3">
              {canConfigure ? (
                <div className="flex flex-wrap items-center gap-2">
                  <Button size="sm" variant="primary" data-testid="unparsed-ai-parse" leftIcon={<Sparkles className="h-3.5 w-3.5" aria-hidden="true" />}
                    onClick={() => setWizard({ sample: selGroup.sample, group: wizGroup(selGroup), ai: true, tg: selGroup })}>{t('pipeFlow.unparsed.aiParse')}</Button>
                  <Button size="sm" variant="secondary" data-testid="unparsed-teach-select" leftIcon={<Wand2 className="h-3.5 w-3.5" aria-hidden="true" />}
                    onClick={() => setWizard({ sample: selGroup.sample, group: wizGroup(selGroup), tg: selGroup })}>{t('pipeFlow.unparsed.teachSelect')}</Button>
                  <Button size="sm" variant="danger-outline" data-testid="unparsed-ignore-shape" leftIcon={<Ban className="h-3.5 w-3.5" aria-hidden="true" />}
                    onClick={() => setGAction('ignore')}>{t('pipeFlow.unparsed.ignoreShape')}</Button>
                  <Button size="sm" variant="secondary" data-testid="unparsed-discard-shape" leftIcon={<Trash2 className="h-3.5 w-3.5" aria-hidden="true" />}
                    onClick={() => setGAction('discard')}>{t('pipeFlow.unparsed.discardShape')}</Button>
                  <ActionsHelp items={[
                    [t('pipeFlow.unparsed.aiParse'), t('pipeFlow.unparsed.aiParseHint')],
                    [t('pipeFlow.unparsed.teachSelect'), t('pipeFlow.unparsed.teachSelectHint')],
                    [t('pipeFlow.unparsed.ignoreShape'), t('pipeFlow.unparsed.ignoreShapeHint')],
                    [t('pipeFlow.unparsed.discardShape'), t('pipeFlow.unparsed.discardShapeHint')],
                  ]} />
                </div>
              ) : (
                <AdminOnlyNote />
              )}
            </div>
          </section>
        )}
        {view === 'raw' && sel && det && (
          <section className="min-h-0 overflow-auto custom-scrollbar rounded-lg border border-border bg-surface p-4 flex flex-col gap-3" aria-label={t('logSources.rawPayload')}>
            <h3 className="text-sm font-medium">{t('logSources.rawPayload')}</h3>
            <MetaList
              items={[
                { label: t('pipeFlow.unparsed.sender'), value: <span className="font-mono">{sel.source}</span> },
                { label: t('pipeFlow.unparsed.colLines'), value: fmtNum(sel.count || 1) },
                { label: t('pipeFlow.unparsed.last'), value: fmtClockOrDate(sel.event_time), title: fmtTimeSec(sel.event_time) },
                { label: t('pipeFlow.unparsed.detected'), value: fmtFormat(det.spec.header, det.spec.body), testId: 'unparsed-detected' },
              ]}
            />
            <pre className="text-xs font-mono text-foreground bg-surface-2 p-3 rounded-md border border-border whitespace-pre-wrap break-words max-h-40 overflow-y-auto custom-scrollbar">{sel.raw_payload || t('pipeWiz.unparsed.emptyRaw')}</pre>
            <p className="text-sm flex items-center gap-1.5" data-testid="unparsed-why-queue">
              {t('pipeWiz.unparsed.whyQueueTitle')}<InfoHint text={t('pipeFlow.unparsed.why')} label={t('pipeWiz.unparsed.whyQueueTitle')} />
            </p>
            <div className="border-t border-border pt-3">
              {canConfigure ? (
                <div className="flex flex-wrap items-center gap-2">
                  <Button size="sm" variant="primary" data-testid="unparsed-create-rule" disabled={!sel.raw_payload.trim()} leftIcon={<Wand2 className="h-3.5 w-3.5" aria-hidden="true" />}
                    onClick={() => setWizardSample(sel.raw_payload)}>{t('pipeFlow.unparsed.teach')}</Button>
                  <Button size="sm" variant="secondary" data-testid="unparsed-discard" leftIcon={<Trash2 className="h-3.5 w-3.5" aria-hidden="true" />}
                    onClick={() => setAction('discard')}>{t('pipeFlow.unparsed.discard')}</Button>
                  <Button size="sm" variant="danger-outline" data-testid="unparsed-ignore" leftIcon={<Ban className="h-3.5 w-3.5" aria-hidden="true" />}
                    onClick={() => setAction('ignore')}>{t('pipeFlow.unparsed.ignore')}</Button>
                  <ActionsHelp items={[
                    [t('pipeFlow.unparsed.teach'), t('pipeFlow.unparsed.teachHint')],
                    [t('pipeFlow.unparsed.discard'), t('pipeFlow.unparsed.discardHint')],
                    [t('pipeFlow.unparsed.ignore'), t('pipeFlow.unparsed.ignoreHint')],
                  ]} />
                </div>
              ) : (
                <AdminOnlyNote />
              )}
            </div>
          </section>
        )}
      </div>
      {gAction === 'discard' && selGroup && <DiscardModal line={{ log_id: selGroup.sample_log_id, event_time: selGroup.last_seen, source: selGroup.source, raw_payload: selGroup.sample }} group={selGroup} onClose={() => setGAction(null)} onDone={gDone} onError={(m) => toast(m, 'error')} />}
      {gAction === 'ignore' && selGroup && <IgnoreModal line={{ log_id: selGroup.sample_log_id, event_time: selGroup.last_seen, source: selGroup.source, raw_payload: selGroup.sample }} group={selGroup} onClose={() => setGAction(null)} onDone={gDone} onError={(m) => toast(m, 'error')} />}
      {wizard && (
        <ParseRuleWizard
          initialSamples={[wizard.sample, ...(wizard.group?.samples || []).filter((x) => x !== wizard.sample)].slice(0, 5)}
          group={wizard.group}
          startAI={wizard.ai}
          onSuggestIgnore={wizard.tg ? () => { setSelGroup(wizard.tg!); setWizard(null); setGAction('ignore'); } : undefined}
          onClose={() => setWizard(null)}
          onSaved={() => { setWizard(null); setSelGroup(null); fetchGroups(); onChanged?.(); }}
        />
      )}
      {action === 'discard' && sel && <DiscardModal line={sel} onClose={() => setAction(null)} onDone={done} onError={(m) => toast(m, 'error')} />}
      {action === 'ignore' && sel && <IgnoreModal line={sel} onClose={() => setAction(null)} onDone={done} onError={(m) => toast(m, 'error')} />}
      {wizardSample !== null && (
        <ParseRuleWizard
          initialSamples={[wizardSample]}
          onClose={() => setWizardSample(null)}
          onSaved={() => {
            setWizardSample(null);
            // A reprocessed line has left the queue: do not keep its stale detail on screen.
            setSelected(null);
            fetchLines();
            onChanged?.();
          }}
        />
      )}
    </div>
  );
}

type MatchMode = 'exact' | 'contains' | 'shape';

/** Match choice: "exactly this shape" (default when opened from a shape), exactly this line, or "lines containing this text".
 *  The "contains" text is never pre-filled: a suggested word such as an app name could match far more lines than intended. */
function useMatchChoice(group?: TemplateGroup) {
  const [mode, setMode] = useState<MatchMode>(group ? 'shape' : 'exact');
  const [literal, setLiteral] = useState('');
  return { mode, setMode, literal, setLiteral };
}

function MatchFields({ line, group, mode, setMode, literal, setLiteral }: {
  line: QueueLine; group?: TemplateGroup; mode: MatchMode; setMode: (m: MatchMode) => void; literal: string; setLiteral: (s: string) => void;
}) {
  const { t } = useI18n();
  return (
    <fieldset className="space-y-1.5">
      <legend className="font-semibold mb-1">{t('pipeWiz.categorize.condition')}</legend>
      {group && (
        <label className="flex items-center gap-2">
          <input type="radio" checked={mode === 'shape'} onChange={() => setMode('shape')} data-testid="categorize-shape" />
          {t('pipeFlow.unparsed.shapeMode')}
        </label>
      )}
      {mode === 'shape' && group && (
        <div className="space-y-1">
          <p className="text-xs break-all bg-surface-2 rounded-sm p-1.5 border border-border/60"><TemplateText parts={group.parts} /></p>
          <p className="text-xs text-muted">{t('pipeFlow.unparsed.regexShown')}: <code className="font-mono break-all">{group.ignore_regex}</code></p>
        </div>
      )}
      <label className="flex items-center gap-2">
        <input type="radio" checked={mode === 'exact'} onChange={() => setMode('exact')} data-testid="categorize-exact" />
        {t('pipeWiz.categorize.exact')}
      </label>
      <label className="flex items-center gap-2">
        <input type="radio" checked={mode === 'contains'} onChange={() => setMode('contains')} data-testid="categorize-contains" />
        {t('pipeWiz.categorize.contains')}
      </label>
      {mode === 'contains' && (
        <input value={literal} onChange={(e) => setLiteral(e.target.value)} className="w-full bg-surface-2 border border-border rounded-md p-1.5 font-mono" data-testid="categorize-literal" aria-label={t('pipeWiz.categorize.contains')} />
      )}
      {mode === 'exact' && <p className="font-mono text-xs text-muted break-all line-clamp-3">{line.raw_payload}</p>}
    </fieldset>
  );
}

function ModalFrame({ title, tone, what, children, footer, onClose, busy }: {
  title: string; tone: 'danger' | 'muted'; what: string; children: React.ReactNode; footer: React.ReactNode; onClose: () => void; busy: boolean;
}) {
const dialogRef = useRef<HTMLDivElement>(null);
useModalFocus(dialogRef, true, onClose, { dismissible: !busy });
  return (
    <div className="fixed inset-0 z-[90] bg-black/60 flex items-center justify-center p-4" role="dialog" aria-modal="true" aria-labelledby="categorize-title" data-testid="categorize-modal"
      onMouseDown={(e) => { if (e.target === e.currentTarget && !busy) onClose(); }}>
      <div ref={dialogRef} tabIndex={-1} className="w-full max-w-2xl rounded-lg border border-border bg-surface shadow-overlay outline-none">
        <div className="px-5 pt-5 pb-3 border-b border-border">
          <h2 id="categorize-title" className={`text-sm font-bold ${tone === 'danger' ? 'text-danger' : 'text-foreground'} qs-heading-keep`}>{title}</h2>
          <p className="mt-1 text-xs text-muted">{what}</p>
        </div>
        <div className="p-5 space-y-3 text-xs">{children}</div>
        <div className="px-5 py-3 border-t border-border flex justify-end gap-2">{footer}</div>
      </div>
    </div>
  );
}

/** Delete from queue: creates no rule; shows first how many queued lines will be deleted. */
function DiscardModal({ line, group, onClose, onDone, onError }: { line: QueueLine; group?: TemplateGroup; onClose: () => void; onDone: (msg: string) => void; onError: (msg: string) => void }) {
  const { t } = useI18n();
  const m = useMatchChoice(group);
  const text = m.mode === 'exact' ? line.raw_payload : m.mode === 'shape' && group ? group.ignore_regex : m.literal;
  const matchKind = m.mode === 'shape' ? 'regex' : m.mode;
  const [n, setN] = useState<number | null>(null);
  const [err, setErr] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const call = async (dry: boolean) => {
    const res = await fetch('/api/v1/system/unparsed/discard', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ match: matchKind, text, dry_run: dry }) });
    if (!res.ok) throw new Error(apiErrorText(await res.text().catch(() => '')) || `HTTP ${res.status}`);
    return (await res.json()) as { queue_rows: number; deleted: boolean };
  };
  useEffect(() => {
    let off = false;
    const h = setTimeout(async () => {
      try {
        const d = await call(true);
        if (!off) { setN(d.queue_rows); setErr(null); }
      } catch (e) {
        if (!off) { setN(null); setErr(e instanceof Error ? e.message : String(e)); }
      }
    }, 300);
    return () => { off = true; clearTimeout(h); };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [m.mode, text]);
  const apply = async () => {
    setBusy(true);
    try {
      const d = await call(false);
      onDone(t('pipeFlow.unparsed.discarded', { n: d.queue_rows }));
    } catch (e) {
      onError(e instanceof Error ? e.message : String(e));
    } finally {
      setBusy(false);
    }
  };
  return (
    <ModalFrame title={group ? t('pipeFlow.unparsed.discardShape') : t('pipeFlow.unparsed.discardTitle')} tone="muted" what={t('pipeFlow.unparsed.discardWhat')} onClose={onClose} busy={busy}
      footer={<>
        <Button size="sm" variant="ghost" onClick={onClose} disabled={busy}>{t('sysPol.cancel')}</Button>
        <Button size="sm" variant="primary" onClick={apply} disabled={busy || !n} data-testid="categorize-apply">
          {t('pipeFlow.unparsed.discardApply', { n: n ?? 0 })}
        </Button>
      </>}>
      <MatchFields line={line} group={group} {...m} />
      {err && <Notice tone="danger" role="alert" size="xs">{err}</Notice>}
      {n != null && <p data-testid="categorize-preview">{t('pipeFlow.unparsed.discardCount', { n })}</p>}
      <Notice tone="info" role="status" size="xs">{t('pipeFlow.unparsed.discardNoRule')}</Notice>
    </ModalFrame>
  );
}

interface PolicyPreview {
  valid: boolean;
  error?: string;
  vector_condition?: string;
  sample_matches?: boolean[];
  retro?: { queue_delete: number; activity_unknown_delete: number };
  queue_matches?: number;
}

/** Stop taking these: raw-text rule (IGNORE). The condition, the queued lines it deletes and its effect are shown before saving.
 *  From a shape the pattern is the shape's ^...$ anchored expression; the preview compares the queue matches with the shape's count
 *  (more means lines of other formats match too). Deleting the queued matches is optional (checkbox). */
function IgnoreModal({ line, group, onClose, onDone, onError }: { line: QueueLine; group?: TemplateGroup; onClose: () => void; onDone: (msg: string) => void; onError: (msg: string) => void }) {
  const { t } = useI18n();
  const m = useMatchChoice(group);
  const [name, setName] = useState(() => {
    // Suggested rule name in the UI language ("Ignore: ...").
    if (group) return t('pipeFlow.unparsed.ignoreNameDefault', { what: group.template }).slice(0, 60);
    const app = detect(line.raw_payload).headerValues.syslog_app;
    return t('pipeFlow.unparsed.ignoreNameDefault', { what: app && app !== '-' ? app : line.source || line.log_id.substring(0, 8) }).slice(0, 60);
  });
  const [pv, setPv] = useState<PolicyPreview | null>(null);
  const [busy, setBusy] = useState(false);
  const [alsoDelete, setAlsoDelete] = useState(true);
  const pattern = m.mode === 'exact' ? `EXACT:${line.raw_payload}` : m.mode === 'shape' && group ? group.ignore_regex : escapeRegex(m.literal);
  const policy = { name: name.trim(), regex_pattern: pattern, policy_type: 'IGNORE', severity: 'LOW' };

  useEffect(() => {
    let off = false;
    const h = setTimeout(async () => {
      try {
        const res = await fetch('/api/v1/system/policies/preview', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ policy, samples: [line.raw_payload] }) });
        if (!res.ok) throw new Error(apiErrorText(await res.text().catch(() => '')) || `HTTP ${res.status}`);
        const d = await res.json();
        if (!off) setPv(d);
      } catch (e) {
        if (!off) setPv({ valid: false, error: e instanceof Error ? e.message : String(e) });
      }
    }, 300);
    return () => { off = true; clearTimeout(h); };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [pattern]);

  const apply = async () => {
    setBusy(true);
    try {
      const q = m.mode !== 'exact' && !alsoDelete ? '?retro_queue=0' : '';
      const res = await fetch(`/api/v1/system/policies${q}`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(policy) });
      if (!res.ok) throw new Error(apiErrorText(await res.text().catch(() => '')) || `HTTP ${res.status}`);
      onDone(t('pipeFlow.unparsed.ignored', { name: policy.name }));
    } catch (e) {
      onError(`${t('i18nExtra.logSources.policyFailed')}: ${e instanceof Error ? e.message : String(e)}`);
    } finally {
      setBusy(false);
    }
  };
  return (
    <ModalFrame title={group ? t('pipeFlow.unparsed.ignoreShape') : t('pipeFlow.unparsed.ignoreTitle')} tone="danger" what={t('pipeFlow.unparsed.ignoreWhat')} onClose={onClose} busy={busy}
      footer={<>
        <Button size="sm" variant="ghost" onClick={onClose} disabled={busy}>{t('sysPol.cancel')}</Button>
        <Button size="sm" variant="danger" onClick={apply} disabled={busy || !pv?.valid || !policy.name || (m.mode === 'contains' && m.literal.trim().length < 3)} data-testid="categorize-apply">
          {t('pipeFlow.unparsed.ignoreApply')}
        </Button>
      </>}>
      <label className="block">
        <span className="font-semibold">{t('pipeFlow.unparsed.ruleName')}</span>
        <input value={name} onChange={(e) => setName(e.target.value)} maxLength={120} className="mt-1 w-full bg-surface-2 border border-border rounded-md p-1.5" data-testid="ignore-rule-name" />
      </label>
      <MatchFields line={line} group={group} {...m} />
      {pv && !pv.valid && m.literal.trim() !== '' && <Notice tone="danger" role="alert" size="xs">{pv.error}</Notice>}
      {pv?.valid && (
        <div className="space-y-1.5" data-testid="categorize-preview">
          <p>{t('pipeWiz.categorize.sampleMatch')}: <StatusBadge tone={pv.sample_matches?.[0] ? 'ok' : 'neutral'} label={pv.sample_matches?.[0] ? t('pipeWiz.categorize.yes') : t('pipeWiz.categorize.no')} /></p>
          {m.mode === 'shape' && group && pv.retro && (pv.retro.queue_delete <= group.count
            ? <Notice tone="ok" role="status" size="xs" testId="shape-only">{t('pipeFlow.unparsed.shapeOnly', { n: pv.retro.queue_delete })}</Notice>
            : <Notice tone="warn" role="status" size="xs" testId="shape-wider">{t('pipeFlow.unparsed.shapeWider', { g: group.count, n: pv.retro.queue_delete, x: pv.retro.queue_delete - group.count })}</Notice>)}
          {m.mode !== 'exact' && pv.retro && pv.retro.queue_delete > 0 && (
            <label className="flex items-start gap-2">
              <input type="checkbox" checked={alsoDelete} onChange={(e) => setAlsoDelete(e.target.checked)} className="mt-0.5" data-testid="ignore-also-delete" />
              <span>{t('pipeFlow.unparsed.alsoDelete', { n: pv.retro.queue_delete })}<span className="block text-muted">{t('pipeFlow.unparsed.keepQueued')}</span></span>
            </label>
          )}
          {m.mode === 'exact' && pv.retro && <p>{t('pipeWiz.categorize.retroQueue', { n: pv.retro.queue_delete })}</p>}
          {pv.retro && pv.retro.activity_unknown_delete > 0 && <Notice tone="danger" role="alert" size="xs">{t('pipeWiz.categorize.retroActivity', { n: pv.retro.activity_unknown_delete })}</Notice>}
          {pv.queue_matches != null && <p>{t('pipeWiz.categorize.queueMatches', { n: pv.queue_matches })}</p>}
          {pv.vector_condition && (
            <p className="text-muted"><span>{t('pipeWiz.categorize.vector')}:</span> <code className="font-mono text-xs break-all">{pv.vector_condition}</code></p>
          )}
        </div>
      )}
      <Notice tone="warn" role="status" size="xs">{t('pipeFlow.unparsed.ignoreFuture')}</Notice>
    </ModalFrame>
  );
}
