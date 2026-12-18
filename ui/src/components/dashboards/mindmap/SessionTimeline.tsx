// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useEffect, useMemo, useRef, useState } from 'react';
import { CalendarRange, Minus, Plus, RotateCcw } from 'lucide-react';
import { useI18n } from '@/i18n';
import InfoHint from '@/components/ui/InfoHint';
import { useTimeZone } from '@/lib/timezone';
import type { MmSession } from './types';
import { sessionTone } from './tree';

// Shows sessions as horizontal bars on a time axis: "when it opened, when it closed, which ones overlapped" at a glance.
// Clicking a bar selects the session in the mindmap and opens it. The axis zooms in and out (mouse wheel or +/-) and pans by dragging;
// the visible range becomes the Dashboards time window via "Make this range the window" (the data is reloaded for that range).

const BAR: Record<string, string> = {
  ok: 'bg-success', info: 'bg-info', warn: 'bg-warning', danger: 'bg-danger', default: 'bg-primary', muted: 'bg-surface-2',
};
const LANE_H = 14;
const MAX_LANES = 8;
const MIN_SPAN = 10_000; // maximum zoom: a 10-second axis
const ZOOM = 1.6;

export function SessionTimeline({
  sessions,
  selectedId,
  onSelect,
  onApplyRange,
}: {
  sessions: MmSession[];
  selectedId: string | null;
  onSelect: (id: string) => void;
  /** Makes the visible range the Dashboards time window (ms). */
  onApplyRange?: (fromMs: number, toMs: number) => void;
}) {
  const { t } = useI18n();
  const tz = useTimeZone();

  const model = useMemo(() => {
    const items = sessions.map((s) => {
      const start = Date.parse(s.opened_at);
      let end = Date.parse(s.closed_at || s.last_activity);
      if (!(end > start)) end = start + 1000;
      return { s, start, end };
    }).filter((x) => Number.isFinite(x.start));
    if (items.length === 0) return null;
    let lo = Math.min(...items.map((x) => x.start));
    let hi = Math.max(...items.map((x) => x.end));
    if (hi - lo < 60_000) { lo -= 30_000; hi += 30_000; }
    const pad = (hi - lo) * 0.02;
    lo -= pad; hi += pad;
    const span = hi - lo;
    const laneEnd: number[] = [];
    const gap = span * 0.004;
    const placed = [...items].sort((a, b) => a.start - b.start).map((x) => {
      let lane = laneEnd.findIndex((e) => x.start >= e + gap);
      if (lane < 0) lane = laneEnd.length < MAX_LANES ? laneEnd.length : MAX_LANES - 1;
      laneEnd[lane] = Math.max(laneEnd[lane] ?? 0, x.end);
      return { ...x, lane };
    });
    // Automatic zoom: if there is a gap longer than 25% of the axis between sessions (e.g. 59 sessions in 2024, 1 in 2026) the axis opens at most onto the cluster
    // containing the most sessions (the newest on a tie); the rest are shown as an "out of range" count, "Full range" brings them all back.
    const sorted = [...items].sort((a, b) => a.start - b.start);
    const clusters: { lo: number; hi: number; n: number }[] = [];
    for (const x of sorted) {
      const c = clusters[clusters.length - 1];
      if (c && x.start - c.hi <= span * 0.25) {
        c.hi = Math.max(c.hi, x.end);
        c.n += 1;
      } else clusters.push({ lo: x.start, hi: x.end, n: 1 });
    }
    let auto: [number, number] | null = null;
    if (clusters.length > 1) {
      const best = clusters.reduce((a, b) => (b.n >= a.n ? b : a));
      let a = best.lo;
      let b = best.hi;
      if (b - a < 60_000) { a -= 30_000; b += 30_000; }
      const p2 = (b - a) * 0.03;
      auto = [Math.max(lo, a - p2), Math.min(hi, b + p2)];
    }
    return { placed, lanes: Math.max(1, Math.min(MAX_LANES, laneEnd.length)), lo, hi, auto };
  }, [sessions]);

  // Visible range (ms). When the data changes it returns to the automatic range (or the full range).
  const [view, setView] = useState<[number, number] | null>(null);
  useEffect(() => setView(model?.auto ?? null), [model]);
  const vlo = view ? view[0] : model?.lo ?? 0;
  const vhi = view ? view[1] : model?.hi ?? 1;
  const vspan = Math.max(vhi - vlo, 1);
  const zoomed = !!view && model && (vlo > model.lo + 1 || vhi < model.hi - 1);

  const clamp = (a: number, b: number): [number, number] => {
    if (!model) return [a, b];
    const span = Math.max(b - a, MIN_SPAN);
    const full = model.hi - model.lo;
    if (span >= full) return [model.lo, model.hi];
    if (a < model.lo) a = model.lo;
    if (a + span > model.hi) a = model.hi - span;
    return [a, a + span];
  };
  const zoomAt = (factor: number, frac = 0.5) => {
    const center = vlo + vspan * frac;
    const span = vspan / factor;
    setView(clamp(center - span * frac, center - span * frac + span));
  };

  // Mouse wheel: zooms with the moment under the pointer held fixed (the page does not scroll: non-passive listener).
  const areaRef = useRef<HTMLDivElement>(null);
  const viewRef = useRef({ vlo, vspan });
  viewRef.current = { vlo, vspan };
  useEffect(() => {
    const el = areaRef.current;
    if (!el) return;
    const onWheel = (e: WheelEvent) => {
      if (!model) return;
      e.preventDefault();
      const r = el.getBoundingClientRect();
      const frac = Math.min(1, Math.max(0, (e.clientX - r.left) / r.width));
      const { vlo: lo0, vspan: sp0 } = viewRef.current;
      const factor = e.deltaY < 0 ? ZOOM : 1 / ZOOM;
      const center = lo0 + sp0 * frac;
      const span = sp0 / factor;
      setView(clamp(center - span * frac, center - span * frac + span));
    };
    el.addEventListener('wheel', onWheel, { passive: false });
    return () => el.removeEventListener('wheel', onWheel);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [model]);

  // Drag to pan (when pressing on empty space, not on a bar).
  const drag = useRef<{ x: number; lo: number; moved: boolean } | null>(null);
  const onMouseDown = (e: React.MouseEvent) => {
    if ((e.target as HTMLElement).dataset.sessionId !== undefined) return;
    drag.current = { x: e.clientX, lo: vlo, moved: false };
    const w = areaRef.current?.getBoundingClientRect().width || 1;
    const onMove = (ev: MouseEvent) => {
      if (!drag.current) return;
      const dx = ev.clientX - drag.current.x;
      if (Math.abs(dx) > 2) drag.current.moved = true;
      const lo = drag.current.lo - (dx / w) * vspan;
      setView(clamp(lo, lo + vspan));
    };
    const onUp = () => {
      drag.current = null;
      window.removeEventListener('mousemove', onMove);
      window.removeEventListener('mouseup', onUp);
    };
    window.addEventListener('mousemove', onMove);
    window.addEventListener('mouseup', onUp);
  };

  if (!model) return null;
  const visible = model.placed.filter((x) => x.end >= vlo && x.start <= vhi);
  const outside = model.placed.length - visible.length;
  const ticks = Array.from({ length: 6 }, (_, i) => ({ at: i / 5, ms: vlo + (vspan * i) / 5 }));
  const withSec = vspan < 10 * 60_000;
  const stamp = (ms: number) =>
    tz.formatDateTime(new Date(ms), { year: false, time: withSec ? 'second' : 'minute' });
  const btn = 'p-1 rounded-md border border-border-strong text-muted hover:text-foreground hover:bg-surface-2 cursor-pointer disabled:opacity-40 disabled:cursor-default';
  return (
    <div className="rounded-lg border border-border bg-surface p-3" data-testid="mm-timeline">
      <div className="flex items-center justify-between gap-2 mb-2 flex-wrap">
        <div className="flex items-center gap-2">
          <h4 className="text-sm font-medium text-foreground">{t('mindmap.timeline.title')}</h4>
          <InfoHint text={t('mindmap.timeline.hint')} guide="using/dashboards/" />
          <span className="text-xs text-muted" data-testid="mm-timeline-range">{stamp(vlo)} → {stamp(vhi)}</span>
          {outside > 0 && (
            <button type="button" onClick={() => setView(null)} data-testid="mm-timeline-outside" className="text-xs text-warning hover:underline cursor-pointer">
              {t('mindmap.timeline.outside', { n: outside })}
            </button>
          )}
          <span className="flex items-center gap-1">
            <button type="button" className={btn} onClick={() => zoomAt(ZOOM)} disabled={vspan <= MIN_SPAN} title={t('mindmap.timeline.zoomIn')} aria-label={t('mindmap.timeline.zoomIn')} data-testid="mm-timeline-zoom-in"><Plus className="w-3 h-3" /></button>
            <button type="button" className={btn} onClick={() => zoomAt(1 / ZOOM)} disabled={!zoomed} title={t('mindmap.timeline.zoomOut')} aria-label={t('mindmap.timeline.zoomOut')} data-testid="mm-timeline-zoom-out"><Minus className="w-3 h-3" /></button>
            <button type="button" className={btn} onClick={() => setView(null)} disabled={!zoomed} title={t('mindmap.timeline.reset')} aria-label={t('mindmap.timeline.reset')}><RotateCcw className="w-3 h-3" /></button>
            {onApplyRange && (
              <button type="button" onClick={() => onApplyRange(vlo, vhi)} disabled={!zoomed} title={t('mindmap.timeline.applyHint')} data-testid="mm-timeline-apply"
                className="inline-flex items-center gap-1 text-xs px-2 py-0.5 rounded-md border border-border-strong text-foreground hover:bg-surface-2 cursor-pointer disabled:opacity-40 disabled:cursor-default">
                <CalendarRange className="w-3 h-3" /> {t('mindmap.timeline.apply')}
              </button>
            )}
          </span>
        </div>
        <div className="flex items-center gap-3 text-xs text-muted">
          <span className="flex items-center gap-1"><i className="inline-block w-2.5 h-2.5 rounded-sm bg-success" />{t('mindmap.legend.closed')}</span>
          <span className="flex items-center gap-1"><i className="inline-block w-2.5 h-2.5 rounded-sm bg-info" />{t('mindmap.legend.closedApprox')}</span>
          <span className="flex items-center gap-1"><i className="inline-block w-2.5 h-2.5 rounded-sm bg-warning" />{t('mindmap.legend.noEnd')}</span>
          <span className="flex items-center gap-1"><i className="inline-block w-2.5 h-2.5 rounded-sm bg-danger" />{t('mindmap.legend.attention')}</span>
        </div>
      </div>
      <div
        ref={areaRef}
        onMouseDown={onMouseDown}
        className={`relative overflow-hidden select-none ${zoomed ? 'cursor-grab active:cursor-grabbing' : ''}`}
        style={{ height: model.lanes * LANE_H + 4 }}
        data-testid="mm-timeline-area"
      >
        {visible.map(({ s, lane, start, end }) => {
          const tone = sessionTone(s);
          const left = ((start - vlo) / vspan) * 100;
          const width = Math.max(((end - start) / vspan) * 100, 0.35);
          const title = [
            `${tz.formatDateTime(s.opened_at)} → ${s.closed_at ? tz.formatDateTime(s.closed_at) + (s.closed_approx ? ' ~' : '') : t('mindmap.session.noEndShort')}`,
            s.user ? s.user : '',
            t('mindmap.session.queriesShort', { n: s.queries }),
            [s.client_host || s.client_ip, s.program].filter(Boolean).join(', '),
          ].filter(Boolean).join('\n');
          return (
            <button
              key={s.key || s.id || '(none)'}
              type="button"
              title={title}
              aria-label={title}
              data-session-id={s.id}
              onClick={() => onSelect(s.key)}
              className={`absolute rounded-[3px] cursor-pointer hover:brightness-125 focus:outline-none focus:ring-2 focus:ring-primary ${BAR[tone]} ${selectedId === s.key ? 'ring-2 ring-primary ring-offset-1 ring-offset-surface' : 'opacity-85'}`}
              style={{ left: `${left}%`, width: `${width}%`, top: lane * LANE_H + 2, height: LANE_H - 4 }}
            />
          );
        })}
      </div>
      <div className="relative h-4 mt-1 border-t border-border/60">
        {ticks.map((tk, i) => (
          <span key={i} className="absolute top-0.5 text-xs text-muted whitespace-nowrap" style={{ left: `${tk.at * 100}%`, transform: i === 0 ? 'none' : i === 5 ? 'translateX(-100%)' : 'translateX(-50%)' }}>
            {stamp(tk.ms)}
          </span>
        ))}
      </div>
    </div>
  );
}
