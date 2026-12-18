// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Activity summary layout: draws the user's widget layout, the edit mode (drag to reorder, move buttons and arrow keys, width control,
// remove, "Add chart" picker) and keeps the per-user layout in this browser's storage. The pure rules live in activityLayout.ts.

import React, { useEffect, useRef, useState } from 'react';
import { ChevronLeft, ChevronRight, GripVertical, Plus, RotateCcw, X } from 'lucide-react';
import Button from '@/components/ui/Button';
import InfoHint from '@/components/ui/InfoHint';
import { useI18n } from '@/i18n';
import {
  ROW_UNITS, ROW_WEIGHT, TAB_IDS, WIDTHS, fitWidth, hiddenWidgets, isDefaultLayout, legacyRows, packRows, widgetDef,
  type DataFlags, type RowKind, type ShapeRow, type TabId,
} from '@/components/dashboards/activityLayout';
import type { DashLayoutState } from '@/components/dashboards/useDashLayout';
import { DashWidget } from '@/components/dashboards/DashWidgets';

const WIDTH_KEY: Record<number, string> = { 12: 'w12', 15: 'w15', 20: 'w20', 25: 'w25', 30: 'w30', 40: 'w40', 60: 'w60' };
const SOURCE_KEY: Record<TabId, string> = { summary: 'srcSummary', optimization: 'srcPerformance', audit: 'srcAudit', security: 'srcSecurity' };

/** Toolbar of the edit mode: add chart, reset, cancel, save. */
export function ActivityEditBar({ lay }: { lay: DashLayoutState }) {
  const { t } = useI18n();
  const [open, setOpen] = useState(false);
  const hidden = hiddenWidgets(lay.draft);
  // Grouped by the tab the chart comes from, the hosting tab first.
  const bySource = [lay.tab, ...TAB_IDS.filter((x) => x !== lay.tab)]
    .map((s) => ({ s, list: hidden.filter((w) => w.tab === s) })).filter((g) => g.list.length > 0);
  useEffect(() => {
    if (!open) return;
    const onKey = (e: KeyboardEvent) => { if (e.key === 'Escape') { setOpen(false); document.querySelector<HTMLElement>('[data-testid="home-layout-add"]')?.focus(); } };
    document.addEventListener('keydown', onKey);
    return () => document.removeEventListener('keydown', onKey);
  }, [open]);
  return (
    <div className="flex shrink-0 flex-wrap items-center gap-2 rounded-lg border border-border-strong bg-surface-2 px-3 py-2" data-testid="home-layout-bar" role="toolbar" aria-label={t('homeX.layout.barLabel')}>
      <span className="inline-flex items-center gap-1.5 text-sm font-medium text-foreground">
        {t('homeX.layout.editing')}
        <InfoHint text={t('homeX.layout.editHint')} />
      </span>
      <div className="relative">
        <Button variant="outline" size="sm" leftIcon={<Plus className="h-3.5 w-3.5" aria-hidden="true" />} aria-expanded={open} aria-haspopup="dialog" onClick={() => setOpen((o) => !o)} data-testid="home-layout-add">
          {t('homeX.layout.addChart')}
        </Button>
        {open && (
          <div role="dialog" aria-label={t('homeX.layout.addChart')} data-testid="home-layout-picker"
            className="absolute left-0 top-10 z-50 max-h-[60vh] w-80 max-w-[calc(100vw-2rem)] space-y-3 overflow-y-auto rounded-lg border border-border-strong bg-surface p-3 shadow-overlay custom-scrollbar">
            <div className="flex items-center justify-between border-b border-border pb-1.5 text-sm font-medium text-foreground">
              <span>{t('homeX.layout.addChart')}</span>
              <button type="button" aria-label={t('common.close')} onClick={() => setOpen(false)} className="cursor-pointer text-muted hover:text-foreground"><X className="h-3.5 w-3.5" /></button>
            </div>
            {bySource.length === 0 && <p className="text-xs text-muted">{t('homeX.layout.nothingToAdd')}</p>}
            {bySource.map(({ s, list }) => (
              <div key={s}>
                <p className="mb-1 text-xs font-medium text-muted">{t(`homeX.layout.${SOURCE_KEY[s]}`)}</p>
                <ul className="divide-y divide-border">
                  {list.map((w) => (
                    <li key={w.id} className="flex items-center justify-between gap-2 py-1.5">
                      <span className="min-w-0 text-sm text-foreground">{t(w.titleKey)}</span>
                      <Button variant="outline" size="xs" aria-label={t('homeX.layout.addNamed', { name: t(w.titleKey) })} data-testid={`home-layout-add-${w.id}`}
                        onClick={() => { lay.dispatch({ type: 'add', id: w.id }, w.id); lay.setNote(t('homeX.layout.added', { name: t(w.titleKey) })); }}>
                        {t('homeX.layout.add')}
                      </Button>
                    </li>
                  ))}
                </ul>
              </div>
            ))}
          </div>
        )}
      </div>
      <span className="ml-auto flex flex-wrap items-center gap-2">
        <Button variant="ghost" size="sm" leftIcon={<RotateCcw className="h-3.5 w-3.5" aria-hidden="true" />} onClick={lay.reset} data-testid="home-layout-reset">
          {t('homeX.layout.reset')}
        </Button>
        <Button variant="outline" size="sm" onClick={lay.cancel} data-testid="home-layout-cancel">{t('common.cancel')}</Button>
        <Button variant="primary" size="sm" loading={lay.saving} onClick={lay.save} data-testid="home-layout-save">{t('common.save')}</Button>
      </span>
    </div>
  );
}

/**
 * Where the card layout applies. `lg` = the Activity summary (12 columns from 1024 px); `xl` = Performance and Access and activity
 * (from 1280 px); `fit` = Security (two columns only on the no-scroll screen). Below that the cards stack in one column.
 */
export type GridMode = 'lg' | 'xl' | 'fit';

const MODE_ROW: Record<GridMode, string> = {
  lg: 'flex min-h-0 flex-col gap-3 [--gap:0.75rem] lg:flex-row lg:flex-nowrap',
  xl: 'flex min-h-0 flex-col gap-4 [--gap:1rem] fit:gap-3 fit:[--gap:0.75rem] xl:flex-row xl:flex-nowrap',
  fit: 'flex min-h-0 flex-col gap-4 [--gap:1rem] fit:gap-3 fit:[--gap:0.75rem] fit:flex-row fit:flex-nowrap',
};
const MODE_ITEM: Record<GridMode, string> = {
  lg: 'lg:shrink-0 lg:grow-0 lg:basis-[var(--w-lg)]',
  xl: 'xl:shrink-0 xl:grow-0 xl:basis-[var(--w-lg)]',
  fit: 'fit:shrink-0 fit:grow-0 fit:basis-[var(--w-lg)]',
};
/** Items sized by a share of the row (an old column template). */
const FR_ITEM: Record<GridMode, string> = {
  lg: 'lg:min-w-0 lg:shrink lg:basis-0 lg:grow-[var(--fr)] wide:grow-[var(--fr-wide)]',
  xl: 'xl:min-w-0 xl:shrink xl:basis-0 xl:grow-[var(--fr)]',
  fit: 'fit:min-w-0 fit:shrink fit:basis-0 fit:grow-[var(--fr)]',
};
/** A customised row: its share of the free height by weight, never below its minimum (the tab scrolls instead). */
const CUSTOM_ROW: Record<GridMode, string> = {
  lg: 'lg:flex-[var(--row-flex)] lg:min-h-[var(--row-min)]',
  xl: 'fit:flex-[var(--row-flex)] fit:min-h-[var(--row-min)]',
  fit: 'fit:flex-[var(--row-flex)] fit:min-h-[var(--row-min)]',
};

/** Height of a row on a large screen, by the kind of its widgets (the weights of the old fixed layouts). */
const ROW_KIND: Record<'lg' | 'fit', Record<RowKind, string>> = {
  // `ranked` (the bottom row of the Activity summary: breakdown + four ranked lists) has its content height but gives way when the screen is short:
  // the top row keeps its minimum (R6-N2: never 0 px), this row shrinks down to its own minimum and its cards scroll inside (Panel fill), not the page.
  lg: { auto: 'lg:shrink-0', fill: 'lg:flex-1 lg:min-h-[200px]', hourly: 'lg:flex-1', tall: 'lg:flex-1', band1: 'lg:flex-1', band2: 'lg:flex-1', thin: 'lg:flex-1', ranked: 'lg:shrink lg:min-h-[150px]' },
  fit: {
    auto: 'shrink-0', fill: 'fit:flex-1 fit:min-h-[170px]', hourly: 'fit:flex-[0.85] fit:min-h-[150px]', tall: 'fit:flex-[1.4] fit:min-h-[190px]',
    band1: 'fit:flex-[1.2] fit:min-h-[170px]', band2: 'fit:flex-[1.3] fit:min-h-[170px]', thin: 'fit:flex-[0.55] fit:min-h-[100px]', ranked: 'shrink-0',
  },
};

/** The widgets in rows; in edit mode each card gets its move, width and remove controls. */
export function ActivityLayoutGrid({ lay, mode = 'lg', has = null, afterFirstRow, afterRows }: {
  lay: DashLayoutState;
  mode?: GridMode;
  /** Default view only: which default cards have data in the window (cards without data collapse, the others reflow, as before). */
  has?: DataFlags;
  /** Default view only: shown after the first row (the Security scope line). */
  afterFirstRow?: React.ReactNode;
  /** Default view only: shown after the last row (the "nothing in this window" row). */
  afterRows?: React.ReactNode;
}) {
  const { t } = useI18n();
  const { layout, editing, dispatch } = lay;
  // An uncustomised tab keeps its old look and behaviour; the card rules below (minimum heights, scrolling) apply once it is customised.
  const legacy = isDefaultLayout(layout, lay.tab);
  const rows: ShapeRow[] = legacy
    ? legacyRows(lay.tab, editing ? null : has)
    : packRows(layout.items).map((r) => ({ items: r.items.map((i) => ({ id: i.id, w: i.w })), kind: r.kind, minH: r.minH, smCols: 2 as const }));
  const [dragId, setDragId] = useState<string | null>(null);
  const [drop, setDrop] = useState<number | null>(null); // insertion index among the items (0..n)
  const handles = useRef(new Map<string, HTMLButtonElement>());

  // A moved card keeps the focus on its handle.
  useEffect(() => {
    const id = lay.focusId.current;
    if (!id) return;
    lay.focusId.current = null;
    handles.current.get(id)?.focus();
  }, [layout, lay.focusId]);

  const move = (id: string, delta: number) => {
    const from = layout.items.findIndex((i) => i.id === id);
    const to = Math.max(0, Math.min(layout.items.length - 1, from + delta));
    if (from < 0 || to === from) return;
    dispatch({ type: 'move', id, to }, id);
    lay.setNote(t('homeX.layout.movedTo', { name: t(widgetDef(id)?.titleKey ?? ''), n: to + 1, total: layout.items.length }));
  };
  const onHandleKey = (e: React.KeyboardEvent, id: string) => {
    const k = e.key;
    if (k === 'ArrowLeft' || k === 'ArrowUp') { e.preventDefault(); move(id, -1); }
    else if (k === 'ArrowRight' || k === 'ArrowDown') { e.preventDefault(); move(id, 1); }
    else if (k === 'Home') { e.preventDefault(); move(id, -layout.items.length); }
    else if (k === 'End') { e.preventDefault(); move(id, layout.items.length); }
  };
  const endDrag = () => { setDragId(null); setDrop(null); };
  const commitDrop = () => {
    if (dragId !== null && drop !== null) {
      const from = layout.items.findIndex((i) => i.id === dragId);
      const to = drop > from ? drop - 1 : drop;
      if (from >= 0 && to !== from) { dispatch({ type: 'move', id: dragId, to }, dragId); lay.setNote(t('homeX.layout.movedTo', { name: t(widgetDef(dragId)?.titleKey ?? ''), n: to + 1, total: layout.items.length })); }
    }
    endDrag();
  };
  const overItem = (e: React.DragEvent<HTMLElement>, index: number) => {
    if (dragId === null) return;
    e.preventDefault();
    e.dataTransfer.dropEffect = 'move';
    const r = e.currentTarget.getBoundingClientRect();
    // Cards next to each other: left or right half; a card that fills the row: upper or lower half.
    const horizontal = r.width < (e.currentTarget.parentElement?.clientWidth ?? 0) * 0.9;
    const before = horizontal ? e.clientX < r.left + r.width / 2 : e.clientY < r.top + r.height / 2;
    setDrop(index + (before ? 0 : 1));
  };

  return (
    <>
      {rows.map((row, ri) => (
        <React.Fragment key={ri}>
        <div
          className={`${MODE_ROW[mode]} ${row.smCols === 2 && mode === 'lg' ? 'sm:flex-row sm:flex-wrap' : ''} ${legacy ? ROW_KIND[mode === 'lg' ? 'lg' : 'fit'][row.kind] : CUSTOM_ROW[mode]}`}
          style={legacy ? undefined : ({ '--row-flex': row.kind === 'auto' ? '0 0 auto' : `${ROW_WEIGHT[row.kind]} 1 0%`, '--row-min': `${row.kind === 'auto' ? 0 : row.minH}px` } as React.CSSProperties)}
          data-testid="home-layout-row"
        >
          {row.items.map((it) => {
            const i = layout.items.findIndex((x) => x.id === it.id);
            const def = widgetDef(it.id);
            if (!def) return null;
            const name = t(def.titleKey);
            const w = it.w ?? ROW_UNITS;
            const lg = `calc((100% + var(--gap)) * ${w} / ${ROW_UNITS} - var(--gap))`;
            const sm = row.smCols === 2 && (it.fr !== undefined || w <= ROW_UNITS / 2) ? 'calc((100% + var(--gap)) / 2 - var(--gap))' : '100%';
            const style = { '--w-lg': lg, '--w-sm': sm, '--fr': it.fr, '--fr-wide': it.frWide ?? it.fr } as React.CSSProperties;
            const dropBefore = editing && drop === i && dragId !== it.id;
            const dropAfter = editing && drop === i + 1 && i === layout.items.length - 1 && dragId !== it.id;
            return (
              <div
                key={it.id}
                style={style}
                data-widget={it.id}
                data-testid={`home-widget-${it.id}`}
                className={`relative flex min-h-0 min-w-0 flex-col ${row.smCols === 2 && mode === 'lg' ? 'sm:shrink-0 sm:grow-0 sm:basis-[var(--w-sm)]' : ''} ${it.fr !== undefined ? FR_ITEM[mode] : MODE_ITEM[mode]} ${editing ? 'rounded-lg ring-1 ring-border-strong' : ''} ${dragId === it.id ? 'opacity-50' : ''}`}
                draggable={editing}
                onDragStart={editing ? (e) => { setDragId(it.id); e.dataTransfer.effectAllowed = 'move'; e.dataTransfer.setData('text/plain', it.id); } : undefined}
                onDragOver={editing ? (e) => overItem(e, i) : undefined}
                onDrop={editing ? (e) => { e.preventDefault(); commitDrop(); } : undefined}
                onDragEnd={editing ? endDrag : undefined}
              >
                {dropBefore && <span aria-hidden="true" className="pointer-events-none absolute inset-y-0 -left-[7px] z-20 w-[3px] rounded bg-primary" />}
                {dropAfter && <span aria-hidden="true" className="pointer-events-none absolute inset-y-0 -right-[7px] z-20 w-[3px] rounded bg-primary" />}
                {editing && (
                  <div className="flex shrink-0 flex-wrap items-center gap-1 rounded-t-lg border-b border-border bg-surface-2 px-1.5 py-1" data-testid={`home-widget-${it.id}-controls`}>
                    <button
                      type="button"
                      ref={(el) => { if (el) handles.current.set(it.id, el); else handles.current.delete(it.id); }}
                      aria-label={t('homeX.layout.handle', { name })}
                      title={t('homeX.layout.handleTip')}
                      onKeyDown={(e) => onHandleKey(e, it.id)}
                      className="inline-flex h-control-xs w-control-xs cursor-grab items-center justify-center rounded-md text-muted hover:bg-surface hover:text-foreground active:cursor-grabbing"
                      data-testid={`home-widget-${it.id}-handle`}
                    >
                      <GripVertical className="h-4 w-4" aria-hidden="true" />
                    </button>
                    <Button variant="ghost" size="icon-xs" aria-label={t('homeX.layout.earlier', { name })} title={t('homeX.layout.earlierTip')} disabled={i === 0} onClick={() => move(it.id, -1)} data-testid={`home-widget-${it.id}-earlier`}>
                      <ChevronLeft className="h-4 w-4" aria-hidden="true" />
                    </Button>
                    <Button variant="ghost" size="icon-xs" aria-label={t('homeX.layout.later', { name })} title={t('homeX.layout.laterTip')} disabled={i === layout.items.length - 1} onClick={() => move(it.id, 1)} data-testid={`home-widget-${it.id}-later`}>
                      <ChevronRight className="h-4 w-4" aria-hidden="true" />
                    </Button>
                    <select
                      aria-label={t('homeX.layout.width', { name })}
                      value={fitWidth(it.id, it.w)}
                      onChange={(e) => { dispatch({ type: 'resize', id: it.id, w: Number(e.target.value) }, it.id); }}
                      className="h-control-xs min-w-0 rounded-md border border-border-strong bg-background px-1 text-xs text-foreground focus:border-primary focus:outline-none"
                      data-testid={`home-widget-${it.id}-width`}
                    >
                      {WIDTHS.filter((w) => w >= def.minW).map((w) => <option key={w} value={w}>{t(`homeX.layout.${WIDTH_KEY[w]}`)}</option>)}
                    </select>
                    <span className="ml-auto" />
                    <Button variant="ghost" size="icon-xs" aria-label={t('homeX.layout.remove', { name })} title={t('homeX.layout.removeTip')} onClick={() => { dispatch({ type: 'remove', id: it.id }); lay.setNote(t('homeX.layout.removed', { name })); }} data-testid={`home-widget-${it.id}-remove`}>
                      <X className="h-4 w-4" aria-hidden="true" />
                    </Button>
                  </div>
                )}
                <Frame editing={editing}><DashWidget id={it.id} /></Frame>
              </div>
            );
          })}
        </div>
        {ri === 0 && legacy && !editing ? afterFirstRow : null}
        </React.Fragment>
      ))}
      {legacy && !editing ? afterRows : null}
      {editing && (
        <div
          className={`flex min-h-10 shrink-0 items-center justify-center rounded-lg border border-dashed text-xs text-muted ${drop === layout.items.length && dragId !== null ? 'border-primary' : 'border-border-strong'}`}
          onDragOver={(e) => { if (dragId === null) return; e.preventDefault(); setDrop(layout.items.length); }}
          onDrop={(e) => { e.preventDefault(); commitDrop(); }}
          data-testid="home-layout-endzone"
        >
          {t('homeX.layout.dropEnd')}
        </div>
      )}
      <p className="sr-only" role="status" aria-live="polite" data-testid="home-layout-live">{lay.note}</p>
    </>
  );
}

/** Card content: in edit mode it is inert (no clicks, no tab stops) so only the controls act. */
function Frame({ editing, children }: { editing: boolean; children: React.ReactNode }) {
  const ref = useRef<HTMLDivElement>(null);
  useEffect(() => { ref.current?.toggleAttribute('inert', editing); }, [editing]);
  return <div ref={ref} className={`flex min-h-0 flex-1 flex-col [&>*]:flex-1 ${editing ? 'pointer-events-none select-none' : ''}`}>{children}</div>;
}
