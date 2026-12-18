// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Decision Center list: the live waiting items and the briefing's checklist merged into one set of rows (pure; no React, no i18n).

import type { Briefing, BriefingItem, BriefingLive, BriefingSeverity, Loc } from './briefing';
import type { DecisionItem } from './useDecisionCounts';

/** One row of "Things to check". */
export interface CheckRow {
  /** 'waiting': a live count from the inbox sources; 'briefing': a checklist item of today's briefing (a snapshot taken when the briefing was written). */
  kind: 'waiting' | 'briefing';
  /** Stable key. */
  id: string;
  /** Inbox source id, or 'open_alerts' (waiting rows only). */
  source?: string;
  severity: BriefingSeverity;
  count: number;
  /** The live figure of this source is not known right now (shown as a dash; read again on the next poll). */
  unknown?: boolean;
  link: string;
  /** Briefing text: the title of a briefing row, or the detail line of a waiting row that absorbed checklist items. */
  text?: Loc;
  /** The action sentence of a briefing row. */
  note?: Loc;
}

/** Where the checklist comes from: the live endpoint when it answers, otherwise (older server: 404, or no answer) the stored briefing, a snapshot. */
export function resolveChecklist(live: { data: BriefingLive | null; unavailable: boolean }, stored: Briefing | null): { items: BriefingItem[]; stamp: string; live: boolean } {
  if (live.data) return { items: live.data.items, stamp: live.data.generated_at, live: true };
  if (stored?.status === 'ready') return { items: stored.items, stamp: stored.generated_at ?? '', live: false };
  return { items: [], stamp: '', live: false };
}

/** A leading number in both languages ("12 open alerts") becomes the count and is dropped from the title ("Open alerts"); texts without a matching leading number keep count 0. */
export function splitLeadingCount(text: Loc): { count: number; text: Loc } {
  const m = (s: string) => /^(\d{1,3}(?:[.,]\d{3})+|\d+)\s+(\S[\s\S]*)$/.exec(s);
  const a = m(text.tr);
  const b = m(text.en);
  const num = (s: string) => Number(s.replace(/[.,]/g, ''));
  if (!a || !b || num(a[1]) !== num(b[1])) return { count: 0, text };
  const up = (s: string) => s.charAt(0).toLocaleUpperCase() + s.slice(1);
  return { count: num(a[1]), text: { tr: up(a[2]), en: up(b[2]) } };
}

const RANK: Record<BriefingSeverity, number> = { critical: 3, high: 2, medium: 1, info: 0 };

/** How urgent a live source is when the briefing has nothing to say about it: open alerts first, the rest are routine reviews. */
const WAITING_SEVERITY: Record<string, BriefingSeverity> = { open_alerts: 'high' };

/** Address without query and hash ("/assurance/alerts?tab=alerts" -> "/assurance/alerts"), no trailing slash, so two links to one screen compare equal. */
export function linkPath(link: string): string {
  const path = link.split('#')[0].split('?')[0];
  return path.length > 1 ? path.replace(/\/+$/, '') : path;
}

const worse = (a: BriefingSeverity, b: BriefingSeverity): BriefingSeverity => (RANK[a] >= RANK[b] ? a : b);

/**
 * One list from two feeds. Waiting items with a zero count are dropped, except a source whose figure is unknown (kept, shown as a dash). A checklist item whose link has the same path as a waiting row is not
 * a second row: its text becomes that row's detail line (several items for one path are joined, in checklist order) and its severity can raise the
 * row. The remaining checklist items are rows of their own. Order: highest severity first, then the larger count, then the original order.
 */
export function mergeDecisionRows(waiting: readonly DecisionItem[], checklist: readonly BriefingItem[]): CheckRow[] {
  const rows: CheckRow[] = waiting
    .filter((w) => w.count > 0 || w.unknown)
    .map((w) => ({ kind: 'waiting' as const, id: `w:${w.source}`, source: w.source, severity: WAITING_SEVERITY[w.source] ?? 'medium', count: w.count, unknown: w.unknown, link: w.link }));
  const byPath = new Map<string, CheckRow>();
  for (const r of rows) if (!byPath.has(linkPath(r.link))) byPath.set(linkPath(r.link), r);
  const own: CheckRow[] = [];
  for (const it of checklist) {
    const host = byPath.get(linkPath(it.link));
    if (!host) {
      const { count, text } = splitLeadingCount(it.text);
      own.push({ kind: 'briefing', id: `b:${it.id}`, severity: it.severity, count, link: it.link, text, note: it.note });
      continue;
    }
    host.severity = worse(host.severity, it.severity);
    host.text = host.text ? { tr: `${host.text.tr} · ${it.text.tr}`, en: `${host.text.en} · ${it.text.en}` } : it.text;
  }
  const all = [...rows, ...own];
  return all
    .map((r, i) => ({ r, i }))
    .sort((a, b) => RANK[b.r.severity] - RANK[a.r.severity] || b.r.count - a.r.count || a.i - b.i)
    .map((x) => x.r);
}
