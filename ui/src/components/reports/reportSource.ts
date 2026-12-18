// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/** Where a report run read its rows from. Mirrors the `source` object of the report execute response (page and count responses). */
export interface ReportSource {
  /** Days of the range read from the ClickHouse table. */
  live_days?: number;
  /** Days whose archive files were in scope. */
  archive_days?: number;
  /** Archive files were actually read for this response. */
  archive_read?: boolean;
  /** The page came from live rows only; the older archive days have not been searched yet. */
  archive_pending?: boolean;
  /** Oldest day (YYYY-MM-DD) from which the range is served from the table without a gap. */
  live_from?: string;
  /** Count responses: the count is not final for the range (the page source stays in charge). Page responses: the archive could not be reached, only live data is shown (with `archive_unreachable`). */
  partial?: boolean;
  /** The archive store cannot be reached from the serving node: the range was answered from live data only. */
  archive_unreachable?: ArchiveUnreachable;
}

/** Why and since when the archive could not be read (mirrors `source.archive_unreachable` of the report response). */
export interface ArchiveUnreachable {
  since?: string;
  /** timeout | refused | dns | tls | http | other */
  reason?: string;
  detail?: string;
  /** Cluster node that could not reach the archive. */
  node?: string;
  endpoint?: string;
  /** Where the archive is, per language ("witness node 192.0.2.5:9400" / the store address). */
  place?: string;
  place_en?: string;
  days_unread?: number;
  /** The server's own sentence (same wording as exports and e-mails). */
  text?: string;
  text_en?: string;
}

export type ReportSourceKind = 'none' | 'live' | 'searching' | 'archive' | 'cold';

export interface ReportSourceView {
  kind: ReportSourceKind;
  live: number;
  archive: number;
  liveFrom: string;
}

const num = (v: unknown): number => (typeof v === 'number' && Number.isFinite(v) && v > 0 ? Math.floor(v) : 0);

/** Normalises a response value: anything that is not an object means "no source" (older servers, some count paths). */
export function readReportSource(v: unknown): ReportSource | null {
  return v && typeof v === 'object' && !Array.isArray(v) ? (v as ReportSource) : null;
}

/**
 * Maps the page response source, the exact-count response source and the old `cold_source` flag to what the footer shows.
 * `countDone`: the exact count of the run has arrived. The count's source replaces the page's only when it is present and
 * not `partial`; a count without a source (hybrid count path) keeps the page's. "live" is shown only when the best
 * available source says no archive day is in scope and nothing was read from the archive.
 */
export function reportSourceView(input: { source?: ReportSource | null; countSource?: ReportSource | null; countDone: boolean; coldSource?: boolean }): ReportSourceView {
  const page = input.source ?? null;
  const final = input.countDone && input.countSource && input.countSource.partial !== true ? input.countSource : null;
  const eff = final ?? page;
  if (!eff) return { kind: input.coldSource ? 'cold' : 'none', live: 0, archive: 0, liveFrom: '' };
  const live = num(eff.live_days);
  const archive = num(eff.archive_days);
  const liveFrom = typeof eff.live_from === 'string' ? eff.live_from : '';
  // The archive store could not be reached: the run shows live data only, whatever the archive days in scope say (the red notice names the days that were not read).
  if (eff.archive_unreachable || page?.archive_unreachable) return { kind: 'live', live, archive: 0, liveFrom };
  // The page said "archive not searched yet": until the count is final the archive is being searched.
  if (!final && eff.archive_pending === true && !input.countDone) return { kind: 'searching', live, archive, liveFrom };
  if (eff.archive_read === true || archive > 0) return { kind: 'archive', live, archive, liveFrom };
  return { kind: 'live', live, archive, liveFrom };
}

export type EmptyNoticeKind = 'none' | 'server';

/**
 * What the single text of an empty result says (shown inside the empty-state card, never as a banner). Source-aware text
 * when the archive was read ("no match in live data or the archive"); otherwise the server's own notice. The server never
 * answers an empty result with `archive_pending`, so there is no "searching" / "found" variant.
 */
export function emptyNoticeKind(input: { source?: ReportSource | null }): EmptyNoticeKind {
  return input.source?.archive_read === true ? 'none' : 'server';
}

/** The archive-unreachable note of a run: the page source decides, the count source is the fallback (the count of a range can be the one that hit the dead archive). Null when the archive was reachable. */
export function archiveUnreachableOf(input: { source?: ReportSource | null; countSource?: ReportSource | null }): ArchiveUnreachable | null {
  const a = input.source?.archive_unreachable ?? input.countSource?.archive_unreachable;
  return a && typeof a === 'object' ? a : null;
}
