// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Sensitive Data > findings: every sensitive column found by both discovery methods (active scan, discovery from logs) in one table: source,
// place, class/level, how it was found (rule + evidence) and when it was found and last confirmed. Paged on the server; all rows matching
// the filters export as CSV. Columns are dragged by their header to move, resized from their right edge (double-click restores the default
// width) and shown or hidden in the column chooser; the layout is kept in the browser. A row opens the detail where an administrator can mark
// a false positive (the finding is removed, the rule gets an exception, the action is audited).

import { dbObject } from '@/lib/dbObject';
import React, { useEffect, useMemo, useRef, useState } from 'react';
import { ArrowDown, ArrowUp, ArrowUpDown, ChevronDown, ChevronLeft, ChevronRight, ChevronsLeft, ChevronsRight, Columns3, Download, RotateCcw, ShieldOff } from 'lucide-react';
import { useI18n } from '@/i18n';
import { regulationsText } from '@/lib/regulations';
import { useToast } from '@/components/ui/Toast';
import { useConfigAccess } from '@/components/shell/useConfigAccess';
import { SkeletonTable } from '@/components/ui/Skeleton';
import { Card } from '@/components/ui/Card';
import EmptyState from '@/components/ui/EmptyState';
import MetaList from '@/components/ui/MetaList';
import RowActions from '@/components/ui/RowActions';
import StatusBadge from '@/components/ui/StatusBadge';
import Toolbar from '@/components/ui/Toolbar';
import { Btn, BtnLink, ErrorBox, Field, Modal, Panel, Select, Textarea, apiCallRaw, fmtNum, fmtTime, qs, useApi, useDebounced } from '../shared';
import { LABELS, LEVELS, engineLabel, matchedText, ruleText, type SensitiveFinding } from './types';
import { AskButton, ConfidenceBar, type SensAIVerdict } from './AIReviewTab';
import { reasonFor } from './aiReviewReason';
import { FilterSelect, LevelBadge, errText } from './badges';
import { Notice } from '../identity/Compact';
import { useCapabilities } from '@/lib/capabilities';
import { fmtPct } from '@/lib/format';
import { useAuth } from '@/lib/auth';

const PAGE_SIZES = [25, 50, 100, 200];
const LAYOUT_KEY = 'qs.sensitiveFindings.columns.v1';

type ColKey = 'source' | 'where' | 'location' | 'engine' | 'column' | 'label' | 'level' | 'rule' | 'evidence' | 'regs' | 'first' | 'last';
const DEFAULT_ORDER: ColKey[] = ['source', 'where', 'location', 'engine', 'column', 'label', 'level', 'rule', 'evidence', 'regs', 'first', 'last'];
const DEFAULT_WIDTH: Record<ColKey, number> = { source: 120, where: 250, location: 160, engine: 110, column: 140, label: 70, level: 90, rule: 220, evidence: 260, regs: 150, first: 135, last: 135 };
// Shown by default: what fits 1280 px without horizontal scrolling; the rest is one click away in the column chooser.
const DEFAULT_HIDDEN: ColKey[] = ['location', 'engine', 'evidence', 'regs', 'first'];
const MIN_WIDTH = 60;
// Server-side sort key of a column and its natural direction (score and times descending, text ascending); '' = not sortable.
const SORT_KEY: Record<ColKey, string> = { source: 'source', where: 'object', location: '', engine: '', column: 'column', label: 'label', level: 'level', rule: 'rule', evidence: '', regs: '', first: 'first_seen', last: 'last_seen' };
const NATURAL_DESC = new Set(['score', 'level', 'first_seen', 'last_seen']);
// Layouts saved before "where" and "how" were split keep their order: each old column expands into its parts.
const LEGACY_SPLIT: Record<string, ColKey[]> = { where: ['where', 'location', 'engine'], how: ['rule', 'evidence'] };

interface Layout {
  order: ColKey[];
  widths: Record<ColKey, number>;
  hidden: ColKey[];
}

const isCol = (k: unknown): k is ColKey => typeof k === 'string' && (DEFAULT_ORDER as string[]).includes(k);

function loadLayout(): Layout {
  try {
    const raw = JSON.parse(window.localStorage.getItem(LAYOUT_KEY) || 'null');
    if (raw && Array.isArray(raw.order)) {
      const legacy = !Array.isArray(raw.hidden);
      const order = (raw.order as string[]).flatMap((k) => (legacy && LEGACY_SPLIT[k] ? LEGACY_SPLIT[k] : [k])).filter(isCol);
      if (order.length === DEFAULT_ORDER.length && DEFAULT_ORDER.every((k) => order.includes(k))) {
        const widths = { ...DEFAULT_WIDTH };
        for (const k of DEFAULT_ORDER) if (typeof raw.widths?.[k] === 'number' && !(legacy && LEGACY_SPLIT[k])) widths[k] = raw.widths[k];
        const hidden = legacy ? DEFAULT_HIDDEN : (raw.hidden as unknown[]).filter(isCol);
        return { order, widths, hidden: hidden.length >= DEFAULT_ORDER.length ? DEFAULT_HIDDEN : hidden };
      }
    }
  } catch {
    /* browser storage unavailable: default layout */
  }
  return { order: DEFAULT_ORDER, widths: DEFAULT_WIDTH, hidden: DEFAULT_HIDDEN };
}

const LEVEL_RANK: Record<string, number> = { critical: 4, high: 3, medium: 2, low: 1 };
const objectOf = (f: SensitiveFinding) => dbObject(f.db_name, f.object);
const findingKey = (f: SensitiveFinding) => `${f.source}|${f.location}|${f.db_name}|${f.object}|${f.column}|${f.rule_id}`;

/** Column chooser: a button with a checkbox list of the table's columns; at least one column stays visible. */
function ColumnChooser({ columns, hidden, onToggle }: { columns: { key: ColKey; header: string }[]; hidden: ColKey[]; onToggle: (k: ColKey) => void }) {
  const { t } = useI18n();
  const [open, setOpen] = useState(false);
  const box = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (!open) return undefined;
    const onDown = (e: MouseEvent) => {
      if (!box.current?.contains(e.target as Node)) setOpen(false);
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setOpen(false);
    };
    document.addEventListener('mousedown', onDown);
    document.addEventListener('keydown', onKey);
    return () => {
      document.removeEventListener('mousedown', onDown);
      document.removeEventListener('keydown', onKey);
    };
  }, [open]);
  const visible = columns.length - hidden.length;
  return (
    <div ref={box} className="relative">
      <Btn onClick={() => setOpen((o) => !o)} testId="sensitive-findings-columns" title={t('assurance.sensitive.findings.columnsHint')}>
        <Columns3 className="w-3.5 h-3.5" /> {t('assurance.sensitive.findings.columns')}
      </Btn>
      {open && (
        <div role="group" aria-label={t('assurance.sensitive.findings.columns')} className="absolute right-0 top-full z-30 mt-1 w-56 rounded-md border border-border bg-surface py-1 shadow-overlay" data-testid="sensitive-findings-columns-menu">
          {columns.map((c) => {
            const on = !hidden.includes(c.key);
            return (
              <label key={c.key} className="flex h-8 cursor-pointer items-center gap-2 px-3 text-sm text-foreground hover:bg-surface-2">
                <input type="checkbox" checked={on} disabled={on && visible <= 1} onChange={() => onToggle(c.key)} data-testid={`findings-show-${c.key}`} />
                {c.header}
              </label>
            );
          })}
        </div>
      )}
    </div>
  );
}

export default function FindingsTab({ initialSource = '', canEdit }: { initialSource?: string; canEdit: boolean }) {
  const { t, locale } = useI18n();
  // CSV export needs an administrator or the reports:export permission (same rule as the server).
  const canExport = useConfigAccess().can('reports:export');
  const [q, setQ] = useState('');
  const [source, setSource] = useState(initialSource);
  const [label, setLabel] = useState('');
  const [level, setLevel] = useState('');
  const [how, setHow] = useState('');
  const [sort, setSort] = useState('score');
  const [dir, setDir] = useState<'asc' | 'desc'>('desc');
  const [size, setSize] = useState(25);
  const [page, setPage] = useState(0);
  const [sel, setSel] = useState<SensitiveFinding | null>(null);
  useEffect(() => setSource(initialSource), [initialSource]);
  const dq = useDebounced(q);
  const filters = { q: dq, source, label, level, how, sort, dir };
  const { data, loading, error, reload } = useApi<{ total: number; findings: SensitiveFinding[] }>(
    `/api/v1/assurance/sensitive/findings${qs({ ...filters, limit: size, offset: page * size })}`,
    60000,
  );
  const total = data?.total || 0;
  const pages = Math.max(1, Math.ceil(total / size));
  const reset = <T,>(set: (v: T) => void) => (v: T) => {
    set(v);
    setPage(0);
  };

  // ---- column layout: order (drag and drop), width (drag the right edge), visibility (chooser), sort (click the header) ----
  const [order, setOrder] = useState<ColKey[]>(DEFAULT_ORDER);
  const [widths, setWidths] = useState<Record<ColKey, number>>(DEFAULT_WIDTH);
  const [hidden, setHidden] = useState<ColKey[]>(DEFAULT_HIDDEN);
  useEffect(() => {
    const l = loadLayout();
    setOrder(l.order);
    setWidths(l.widths);
    setHidden(l.hidden);
  }, []);
  const persist = (o: ColKey[], w: Record<ColKey, number>, h: ColKey[]) => {
    try {
      window.localStorage.setItem(LAYOUT_KEY, JSON.stringify({ order: o, widths: w, hidden: h }));
    } catch {
      /* ignored: the layout then lasts for this page only */
    }
  };
  const dragKey = useRef<ColKey | null>(null);
  const [dropKey, setDropKey] = useState<ColKey | null>(null);
  const moveCol = (from: ColKey, to: ColKey) => {
    if (from === to) return;
    const next = order.filter((k) => k !== from);
    next.splice(next.indexOf(to), 0, from);
    setOrder(next);
    persist(next, widths, hidden);
  };
  const toggleCol = (k: ColKey) => {
    const next = hidden.includes(k) ? hidden.filter((x) => x !== k) : [...hidden, k];
    setHidden(next);
    persist(order, widths, next);
  };
  const startResize = (key: ColKey, e: React.MouseEvent) => {
    e.preventDefault();
    e.stopPropagation();
    const x0 = e.clientX;
    const w0 = widths[key];
    let last = widths;
    const onMove = (ev: MouseEvent) => {
      last = { ...last, [key]: Math.max(MIN_WIDTH, Math.round(w0 + ev.clientX - x0)) };
      setWidths(last);
    };
    const onUp = () => {
      window.removeEventListener('mousemove', onMove);
      window.removeEventListener('mouseup', onUp);
      document.body.style.cursor = '';
      persist(order, last, hidden);
    };
    document.body.style.cursor = 'col-resize';
    window.addEventListener('mousemove', onMove);
    window.addEventListener('mouseup', onUp);
  };
  // Header click: the same column reverses the direction, another column sorts in its natural direction.
  const sortBy = (k: ColKey) => {
    const key = SORT_KEY[k];
    if (!key) return;
    if (sort === key || (key === 'level' && sort === 'score')) setDir(dir === 'desc' ? 'asc' : 'desc');
    else {
      setSort(key);
      setDir(NATURAL_DESC.has(key) ? 'desc' : 'asc');
    }
    setPage(0);
  };
  const sortedBy = (k: ColKey) => SORT_KEY[k] !== '' && (sort === SORT_KEY[k] || (SORT_KEY[k] === 'level' && sort === 'score'));
  const resetLayout = () => {
    setOrder(DEFAULT_ORDER);
    setWidths(DEFAULT_WIDTH);
    setHidden(DEFAULT_HIDDEN);
    persist(DEFAULT_ORDER, DEFAULT_WIDTH, DEFAULT_HIDDEN);
  };

  const evidence = (f: SensitiveFinding) =>
    f.how === 'value'
      ? `${t('assurance.sensitive.scan.howValue')} ${fmtPct(f.ratio, 1)} (${f.matches}/${f.sampled}) ${matchedText(f.matched, locale)}`
      : f.how === 'context'
        ? `${t('assurance.sensitive.scan.howContext')}: ${matchedText(f.matched, locale)}`
        : `${t('assurance.sensitive.scan.howName')}: ${matchedText(f.matched, locale)}`;
  const sourceText = (f: SensitiveFinding) => (f.source === 'scan' ? t('assurance.sensitive.findings.sourceScan') : t('assurance.sensitive.findings.sourceLog'));
  const cols = useMemo<Record<ColKey, { header: string; text: (f: SensitiveFinding) => string; cell: (f: SensitiveFinding) => React.ReactNode }>>(
    () => ({
      source: { header: t('assurance.sensitive.findings.colSource'), text: sourceText, cell: (f) => <span className="text-xs text-muted">{sourceText(f)}</span> },
      // While the server column is hidden the server goes under the object, so findings of the same object on two servers do not look like duplicates.
      where: {
        header: t('assurance.sensitive.scan.colWhere'),
        text: objectOf,
        cell: (f) => (
          <span className="block min-w-0">
            <span className="block truncate font-mono text-xs font-medium">{objectOf(f)}</span>
            {hidden.includes('location') && f.location && <span className="block truncate text-xs text-muted" data-testid="finding-where-location">{f.location}</span>}
          </span>
        ),
      },
      location: { header: t('assurance.sensitive.fp.location'), text: (f) => f.location || '—', cell: (f) => <span className="text-xs">{f.location || '—'}</span> },
      engine: { header: t('assurance.sensitive.scan.colEngine'), text: (f) => engineLabel((f.engine || '').toLowerCase()), cell: (f) => <span className="text-xs">{engineLabel((f.engine || '').toLowerCase())}</span> },
      column: {
        header: t('assurance.sensitive.scan.colColumn'),
        text: (f) => (f.column === '*' ? t('assurance.sensitive.findings.unattributed') : f.column),
        cell: (f) => (f.column === '*' ? <span className="text-xs text-muted">{t('assurance.sensitive.findings.unattributedShort')}</span> : <span className="font-mono text-xs">{f.column}</span>),
      },
      label: { header: t('assurance.sensitive.colLabels'), text: (f) => f.label, cell: (f) => <span className="font-medium">{f.label}</span> },
      level: { header: t('assurance.sensitive.colLevel'), text: (f) => t(`assurance.severity.${f.level}`), cell: (f) => <LevelBadge level={f.level} /> },
      rule: { header: t('assurance.sensitive.basisRule'), text: (f) => ruleText(t, f.rule_id, 'name', f.rule), cell: (f) => ruleText(t, f.rule_id, 'name', f.rule) },
      evidence: { header: t('assurance.sensitive.scan.colEvidence'), text: evidence, cell: (f) => <span className="text-xs text-muted">{evidence(f)}</span> },
      regs: { header: t('assurance.sensitive.regulations'), text: (f) => regulationsText(f.regulations, locale, ', '), cell: (f) => <span className="text-xs text-muted">{regulationsText(f.regulations, locale, ', ') || '—'}</span> },
      first: { header: t('assurance.sensitive.findings.colFirst'), text: (f) => fmtTime(f.first_seen), cell: (f) => fmtTime(f.first_seen) },
      last: { header: t('assurance.sensitive.findings.colLastSeen'), text: (f) => fmtTime(f.last_seen), cell: (f) => fmtTime(f.last_seen) },
    }),
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [t, locale, hidden],
  );
  const shown = order.filter((k) => !hidden.includes(k));
  const tableWidth = shown.reduce((a, k) => a + widths[k], 0) + 32;
  const rows = data?.findings || [];
  // Findings of the same object and column (several servers or rules) collapse into one row on the page; it expands to the members.
  const [openGroups, setOpenGroups] = useState<Set<string>>(new Set());
  const groups = useMemo(() => {
    const m = new Map<string, SensitiveFinding[]>();
    for (const f of rows) {
      const k = `${f.db_name}|${f.object}|${f.column}`;
      const list = m.get(k);
      if (list) list.push(f);
      else m.set(k, [f]);
    }
    return [...m.entries()];
  }, [rows]);
  const countCol: ColKey = shown.includes('where') ? 'where' : shown[0];
  const groupCell = (k: ColKey, list: SensitiveFinding[]): React.ReactNode => {
    const head = list[0];
    let body: React.ReactNode;
    if (k === 'level') {
      body = <LevelBadge level={list.reduce((w, f) => ((LEVEL_RANK[f.level] || 0) > (LEVEL_RANK[w] || 0) ? f.level : w), head.level)} />;
    } else if (k === 'last' || k === 'first') {
      const times = list.map((f) => (k === 'last' ? f.last_seen : f.first_seen)).filter(Boolean).sort();
      body = fmtTime(k === 'last' ? times[times.length - 1] : times[0]);
    } else if (k === 'where') {
      const servers = new Set(list.map((f) => f.location || ''));
      body = (
        <span className="block min-w-0">
          <span className="block truncate font-mono text-xs font-medium">{objectOf(head)}</span>
          {hidden.includes('location') && <span className="block truncate text-xs text-muted">{servers.size > 1 ? t('assurance.sensitive.findings.groupServers', { n: servers.size }) : head.location}</span>}
        </span>
      );
    } else {
      const distinct = new Set(list.map((f) => cols[k].text(f)));
      body = distinct.size === 1 ? cols[k].cell(head) : <span className="text-xs text-muted" title={[...distinct].join('\n')}>{t('assurance.sensitive.findings.groupDistinct', { n: distinct.size })}</span>;
    }
    if (k !== countCol) return body;
    return (
      <span className="flex min-w-0 items-center gap-1.5">
        <span className="min-w-0 flex-1">{body}</span>
        <StatusBadge tone="neutral" dot={false} label={`×${list.length}`} testId="sensitive-findings-group-count" />
      </span>
    );
  };
  const renderRow = (f: SensitiveFinding, member: boolean) => (
    <tr
      key={findingKey(f)}
      onClick={() => setSel(f)}
      onKeyDown={(e) => {
        if (e.target === e.currentTarget && (e.key === 'Enter' || e.key === ' ')) {
          e.preventDefault();
          setSel(f);
        }
      }}
      tabIndex={0}
      aria-label={`${objectOf(f)}.${f.column}`}
      data-testid="sensitive-findings-row"
      className={`group border-b border-border hover:bg-surface-2 cursor-pointer ${member ? 'bg-surface-2/40' : ''}`}
    >
      {shown.map((k, i) => (
        <td key={k} className={`px-2 py-1.5 truncate ${member && i === 0 ? 'pl-6' : ''}`} title={cols[k].text(f)}>
          {cols[k].cell(f)}
        </td>
      ))}
      <td className="pr-2 text-right" aria-hidden="true">
        <ChevronRight className="inline h-4 w-4 text-muted group-hover:text-primary" />
      </td>
    </tr>
  );

  return (
    <>
      <Panel
        rule
        title={t('assurance.sensitive.findings.title')}
        info={t('assurance.sensitive.findings.hint')}
        className="fit:flex-1 fit:min-h-0 fit:flex fit:flex-col"
        bodyClassName="p-2 fit:flex-1 fit:min-h-0 fit:flex fit:flex-col"
      >
        <Toolbar
          className="px-1 pb-2 mb-1 border-b border-border"
          testId="sensitive-findings-filters"
          search={{ value: q, onChange: reset(setQ), placeholder: t('assurance.sensitive.findings.searchPh'), widthClass: 'w-52' }}
          filters={
            <>
              <FilterSelect width="w-36" label={t('assurance.sensitive.findings.colSource')} value={source} onChange={reset(setSource)} options={[{ value: 'scan', label: t('assurance.sensitive.findings.sourceScan') }, { value: 'log', label: t('assurance.sensitive.findings.sourceLog') }]} />
              <FilterSelect width="w-32" label={t('assurance.sensitive.colLabels')} value={label} onChange={reset(setLabel)} options={LABELS.map((l) => ({ value: l, label: l }))} />
              <FilterSelect width="w-32" label={t('assurance.sensitive.colLevel')} value={level} onChange={reset(setLevel)} options={LEVELS.map((l) => ({ value: l, label: t(`assurance.severity.${l}`) }))} />
              <FilterSelect
                width="w-36"
                label={t('assurance.sensitive.scan.colEvidence')}
                value={how}
                onChange={reset(setHow)}
                options={[{ value: 'value', label: t('assurance.sensitive.scan.howValue') }, { value: 'name', label: t('assurance.sensitive.scan.howName') }, { value: 'context', label: t('assurance.sensitive.scan.howContext') }]}
              />
            </>
          }
          actions={
            <>
              <ColumnChooser columns={order.map((k) => ({ key: k, header: cols[k].header }))} hidden={hidden} onToggle={toggleCol} />
              {canExport && (
                <BtnLink href={`/api/v1/assurance/sensitive/findings/export${qs(filters)}`} download title={t('assurance.sensitive.findings.exportHint')} testId="sensitive-findings-export">
                  <Download className="w-3.5 h-3.5" /> {t('assurance.sensitive.findings.export')}
                </BtnLink>
              )}
              <RowActions
                testId="sensitive-findings-more"
                items={[{ id: 'reset-columns', label: t('assurance.sensitive.findings.resetColumns'), icon: RotateCcw, onSelect: resetLayout, testId: 'sensitive-findings-reset-columns' }]}
              />
            </>
          }
        />
        {loading && !data ? (
          <SkeletonTable rows={10} cols={8} className="border-0" />
        ) : error && !data ? (
          <ErrorBox error={error} onRetry={reload} />
        ) : (
          <>
            <div className="overflow-x-auto custom-scrollbar fit:flex-1 fit:min-h-0 fit:overflow-auto" data-testid="sensitive-findings-table">
              {rows.length === 0 ? (
                <EmptyState title={t('assurance.sensitive.findings.none')} />
              ) : (
                <table className="text-sm border-collapse" style={{ tableLayout: 'fixed', width: tableWidth, minWidth: '100%' }}>
                  <colgroup>
                    {shown.map((k) => (
                      <col key={k} style={{ width: widths[k] }} />
                    ))}
                    <col style={{ width: 32 }} />
                  </colgroup>
                  <thead className="fit:sticky fit:top-0 fit:z-10 fit:bg-surface">
                    <tr className="border-b border-border">
                      {shown.map((k) => (
                        <th
                          key={k}
                          draggable
                          onDragStart={(e) => {
                            dragKey.current = k;
                            e.dataTransfer.effectAllowed = 'move';
                          }}
                          onDragOver={(e) => {
                            e.preventDefault();
                            setDropKey(k);
                          }}
                          onDragLeave={() => setDropKey((d) => (d === k ? null : d))}
                          onDrop={(e) => {
                            e.preventDefault();
                            if (dragKey.current) moveCol(dragKey.current, k);
                            dragKey.current = null;
                            setDropKey(null);
                          }}
                          onClick={() => sortBy(k)}
                          title={t('assurance.sensitive.findings.columnHint')}
                          aria-sort={sortedBy(k) ? (dir === 'asc' ? 'ascending' : 'descending') : undefined}
                          data-testid={`findings-col-${k}`}
                          className={`relative text-left text-xs font-medium px-2 py-2 pr-3 select-none truncate ${SORT_KEY[k] ? 'cursor-pointer hover:text-foreground' : 'cursor-move'} ${sortedBy(k) ? 'text-foreground' : 'text-muted'} ${dropKey === k ? 'bg-primary/10' : ''}`}
                        >
                          <span className="inline-flex items-center gap-1">
                            {cols[k].header}
                            {SORT_KEY[k] &&
                              (sortedBy(k) ? (
                                dir === 'asc' ? <ArrowUp className="w-3 h-3 text-primary" /> : <ArrowDown className="w-3 h-3 text-primary" />
                              ) : (
                                <ArrowUpDown className="w-3 h-3 opacity-30" />
                              ))}
                          </span>
                          <span
                            role="separator"
                            aria-orientation="vertical"
                            aria-label={t('assurance.sensitive.findings.resizeColumn', { c: cols[k].header })}
                            onMouseDown={(e) => startResize(k, e)}
                            onClick={(e) => e.stopPropagation()}
                            onDoubleClick={() => {
                              const w = { ...widths, [k]: DEFAULT_WIDTH[k] };
                              setWidths(w);
                              persist(order, w, hidden);
                            }}
                            data-testid={`findings-resize-${k}`}
                            className="absolute right-0 top-0 h-full w-2 cursor-col-resize hover:bg-primary/30"
                          />
                        </th>
                      ))}
                      <th aria-hidden="true" />
                    </tr>
                  </thead>
                  <tbody>
                    {groups.map(([gk, list]) => {
                      if (list.length < 2) return renderRow(list[0], false);
                      const isOpen = openGroups.has(gk);
                      const toggle = () => setOpenGroups((o) => {
                        const n = new Set(o);
                        if (n.has(gk)) n.delete(gk);
                        else n.add(gk);
                        return n;
                      });
                      return (
                        <React.Fragment key={`g|${gk}`}>
                          <tr
                            onClick={toggle}
                            onKeyDown={(e) => {
                              if (e.target === e.currentTarget && (e.key === 'Enter' || e.key === ' ')) {
                                e.preventDefault();
                                toggle();
                              }
                            }}
                            tabIndex={0}
                            aria-expanded={isOpen}
                            aria-label={t('assurance.sensitive.findings.groupToggle', { n: list.length, o: `${objectOf(list[0])}.${list[0].column}` })}
                            data-testid="sensitive-findings-group"
                            className="group border-b border-border hover:bg-surface-2 cursor-pointer"
                          >
                            {shown.map((k) => (
                              <td key={k} className="px-2 py-1.5 truncate">
                                {groupCell(k, list)}
                              </td>
                            ))}
                            <td className="pr-2 text-right" aria-hidden="true">
                              <ChevronDown className={`inline h-4 w-4 text-muted group-hover:text-primary transition-transform ${isOpen ? '' : '-rotate-90'}`} />
                            </td>
                          </tr>
                          {isOpen && list.map((f) => renderRow(f, true))}
                        </React.Fragment>
                      );
                    })}
                  </tbody>
                </table>
              )}
            </div>
            <div className="shrink-0 flex flex-wrap items-center justify-between gap-3 px-2 pt-2 text-xs text-muted" data-testid="sensitive-findings-pager">
              <span>{t('assurance.common.rangeOf', { a: total === 0 ? 0 : page * size + 1, b: Math.min(total, (page + 1) * size), n: fmtNum(total) })}</span>
              <span className="flex flex-wrap items-center gap-2">
                <span>{t('assurance.sensitive.findings.perPage')}</span>
                <span className="w-20">
                  <Select ariaLabel={t('assurance.sensitive.findings.perPage')} value={String(size)} onChange={(v) => { setSize(Number(v)); setPage(0); }} options={PAGE_SIZES.map((n) => ({ value: String(n), label: String(n) }))} />
                </span>
                <PagerIcon label={t('assurance.sensitive.findings.firstPage')} disabled={page === 0} onClick={() => setPage(0)} icon={ChevronsLeft} />
                <PagerIcon label={t('assurance.common.prev')} disabled={page === 0} onClick={() => setPage((p) => Math.max(0, p - 1))} icon={ChevronLeft} />
                <span className="whitespace-nowrap">{t('assurance.sensitive.findings.page', { p: page + 1, n: pages })}</span>
                <PagerIcon label={t('assurance.common.next')} disabled={page + 1 >= pages} onClick={() => setPage((p) => p + 1)} icon={ChevronRight} />
                <PagerIcon label={t('assurance.sensitive.findings.lastPage')} disabled={page + 1 >= pages} onClick={() => setPage(pages - 1)} icon={ChevronsRight} />
              </span>
            </div>
          </>
        )}
      </Panel>
      <FindingDetail
        finding={sel}
        canEdit={canEdit}
        onClose={() => setSel(null)}
        onMarked={() => {
          setSel(null);
          void reload();
        }}
      />
    </>
  );
}

function PagerIcon({ label, disabled, onClick, icon: Icon }: { label: string; disabled: boolean; onClick: () => void; icon: React.ElementType }) {
  return (
    <button type="button" aria-label={label} title={label} disabled={disabled} onClick={onClick} className="inline-flex h-7 w-7 cursor-pointer items-center justify-center rounded-md border border-border-strong text-foreground hover:bg-surface-2 disabled:cursor-not-allowed disabled:opacity-40">
      <Icon className="h-3.5 w-3.5" aria-hidden="true" />
    </button>
  );
}

/** Finding detail: where, why (rule + explanation of the evidence) and when; an administrator can mark a false positive. */
function FindingDetail({ finding: f, canEdit, onClose, onMarked }: { finding: SensitiveFinding | null; canEdit: boolean; onClose: () => void; onMarked: () => void }) {
  const { t, locale } = useI18n();
  // Ask the assistant (Enterprise: sensitive_ai_review) is for administrators and analysts; with the feature off the server answers 409 and the button says so.
  const aiOn = useCapabilities().hasCapability('sensitive_ai_review');
  const role = useAuth().user?.role || '';
  const canAsk = aiOn && (role === 'admin' || role === 'analyst');
  const [ai, setAi] = useState<SensAIVerdict | null>(null);
  const toast = useToast();
  const [scope, setScope] = useState<'column' | 'table'>('column');
  const [removeWord, setRemoveWord] = useState(false);
  const [reason, setReason] = useState('');
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  useEffect(() => {
    setScope('column');
    setRemoveWord(false);
    setReason('');
    setErr('');
    setAi(null);
  }, [f]);
  if (!f) return null;
  const rule = ruleText(t, f.rule_id, 'name', f.rule);
  const why =
    f.how === 'value'
      ? t('assurance.sensitive.fp.whyValue', { r: rule, m: f.matches, n: f.sampled, p: f.ratio, s: matchedText(f.matched, locale) })
      : f.how === 'context'
        ? t('assurance.sensitive.fp.whyContext', { r: rule, c: matchedText(f.matched, locale) })
        : t('assurance.sensitive.fp.whyName', { r: rule, w: matchedText(f.matched, locale).replace(/^=/, ''), c: f.column });
  const mark = async () => {
    setBusy(true);
    setErr('');
    const r = await apiCallRaw('POST', '/api/v1/assurance/sensitive/findings/false-positive', {
      source: f.source,
      db_name: f.db_name,
      object: f.object,
      column: f.column,
      rule_id: f.rule_id,
      scope,
      reason,
      remove_word: removeWord,
    });
    setBusy(false);
    if (!r.ok) {
      setErr(errText(r));
      return;
    }
    toast(t('assurance.sensitive.fp.done', { n: r.json?.removed ?? 0 }) + (r.json?.removed_word ? ` ${t('assurance.sensitive.fp.doneWord', { w: r.json.removed_word })}` : ''), 'success');
    onMarked();
  };
  return (
    <Modal
      open
      onClose={onClose}
      wide
      title={t('assurance.sensitive.fp.title', { c: `${objectOf(f)}.${f.column}` })}
      footer={
        <>
          <Btn onClick={onClose}>{t('assurance.common.close')}</Btn>
          {canAsk && <AskButton f={f} disabled={false} lang={locale === 'en' ? 'en' : 'tr'} onDone={setAi} />}
          {canEdit && (
            <Btn variant="danger" onClick={mark} loading={busy} testId="finding-mark-fp">
              <ShieldOff className="w-3.5 h-3.5" /> {t('assurance.sensitive.fp.mark')}
            </Btn>
          )}
        </>
      }
    >
      {err && <ErrorBox error={err} />}
      <div className="grid grid-cols-1 lg:grid-cols-2 gap-4">
        <MetaList
          layout="grid"
          testId="finding-detail-meta"
          items={[
            { label: t('assurance.sensitive.findings.colSource'), value: f.source === 'scan' ? t('assurance.sensitive.findings.sourceScan') : t('assurance.sensitive.findings.sourceLog') },
            { label: t('assurance.sensitive.scan.colWhere'), value: <span className="font-mono break-all">{objectOf(f)}</span> },
            { label: t('assurance.sensitive.fp.location'), value: f.location },
            { label: t('assurance.sensitive.scan.colEngine'), value: engineLabel((f.engine || '').toLowerCase()) },
            { label: t('assurance.sensitive.scan.colColumn'), value: <span className="font-mono">{f.column === '*' ? t('assurance.sensitive.findings.unattributed') : f.column}</span> },
            { label: t('assurance.sensitive.colLabels'), value: <span className="font-medium">{f.label}</span> },
            { label: t('assurance.sensitive.colLevel'), value: <LevelBadge level={f.level} /> },
            { label: t('assurance.sensitive.colScore'), value: fmtNum(f.score) },
            { label: t('assurance.sensitive.regulations'), value: regulationsText(f.regulations, locale, ', ') },
            { label: t('assurance.sensitive.findings.colFirst'), value: fmtTime(f.first_seen) },
            { label: t('assurance.sensitive.findings.colLastSeen'), value: fmtTime(f.last_seen) },
          ]}
        />
        <div className="space-y-3">
          <div>
            <div className="text-sm font-medium mb-1">{t('assurance.sensitive.fp.why')}</div>
            <p className="text-sm leading-relaxed">{why}</p>
          </div>
          {ai && (
            <div className="pt-3 border-t border-border space-y-1.5" data-testid="finding-ai-verdict">
              <div className="text-sm font-medium">{t('sensReview.detail.assessment')}</div>
              <ConfidenceBar v={ai} />
              <p className="text-sm leading-relaxed text-foreground" title={reasonFor(t, locale, ai, f).hover || undefined}>{reasonFor(t, locale, ai, f).text}</p>
              {ai.suggested_label && ai.suggested_label !== f.label && <StatusBadge tone="warn" label={t('sensReview.suggested', { l: ai.suggested_label })} />}
            </div>
          )}
          {canEdit ? (
            <Card variant="setting" heading={t('assurance.sensitive.fp.formTitle')} info={t('assurance.sensitive.fp.formHint', { r: rule })} testId="finding-fp-form">
              <div role="radiogroup" className="space-y-1 text-xs">
                <label className="flex items-center gap-2 cursor-pointer">
                  <input type="radio" name="fp-scope" checked={scope === 'column'} onChange={() => setScope('column')} /> {t('assurance.sensitive.fp.scopeColumn', { c: f.column })}
                </label>
                <label className="flex items-center gap-2 cursor-pointer">
                  <input type="radio" name="fp-scope" checked={scope === 'table'} onChange={() => setScope('table')} /> {t('assurance.sensitive.fp.scopeTable', { o: objectOf(f) })}
                </label>
              </div>
              {f.how === 'name' && f.matched && (
                <div className="space-y-1">
                  <label className="flex items-start gap-2 text-xs cursor-pointer">
                    <input type="checkbox" className="mt-0.5" checked={removeWord} onChange={(e) => setRemoveWord(e.target.checked)} data-testid="finding-fp-remove-word" />
                    <span>{t('assurance.sensitive.fp.removeWord', { w: matchedText(f.matched, locale).replace(/^=/, ''), r: rule })}</span>
                  </label>
                  <Notice>{t('assurance.sensitive.fp.removeWordWarn')}</Notice>
                </div>
              )}
              <Field label={t('assurance.sensitive.fp.reason')}>
                <Textarea value={reason} rows={2} onChange={setReason} placeholder={t('assurance.sensitive.fp.reasonPh')} />
              </Field>
            </Card>
          ) : (
            <p className="text-xs text-muted">{t('assurance.sensitive.fp.adminOnly')}</p>
          )}
        </div>
      </div>
    </Modal>
  );
}
