// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Types of the compliance report API (/api/v1/assurance/compliance).

export type ComplianceStatus = 'evidenced' | 'no_events' | 'review' | 'not_evidenced' | 'excluded';
export type RunStatus = 'running' | 'done' | 'failed' | 'cancelled';
export type StepId = 'sources' | 'evidence' | 'bundle' | 'summary' | 'pdf' | 'save' | 'done';

export interface Override {
  framework: string;
  control: string;
  evidence_report?: string;
  evidence_report_en?: string;
  exception_report?: string;
  exception_report_en?: string;
  extra_filters?: KV[];
  excluded?: boolean;
  exclude_reason?: string;
  status_override?: Exclude<ComplianceStatus, 'excluded'> | '';
  status_note?: string;
  updated_by?: string;
  updated_at?: string;
}

export interface CatalogControl {
  id: string;
  /** Stable key inside a framework (id#sub when an id repeats). */
  key: string;
  sub_tr?: string;
  sub_en?: string;
  title_tr: string;
  title_en: string;
  report_tr?: string;
  report_en?: string;
  exception_tr?: string;
  exception_en?: string;
  evidenced: boolean;
  override?: Override;
}

export interface CatalogFramework {
  id: string;
  name_tr: string;
  name_en: string;
  controls: CatalogControl[];
}

export interface Catalog {
  catalog_version: string;
  frameworks: CatalogFramework[];
  legal: { tr: string; en: string };
  keep_runs: number;
  bundle_max_rows?: number;
  organization: string;
  default_days: number;
  max_days: number;
}

export interface RunParams {
  frameworks: string[];
  from: string;
  to: string;
  servers?: string[];
  lang: string;
  organization?: string;
  ai: boolean;
  include_events?: boolean;
  max_rows?: number;
  /** Display time zone of the period (IANA; the viewer's zone at run time or the delivery's zone). Absent (older runs) means UTC. */
  time_zone?: string;
}

export interface RunTotals {
  controls: number;
  evidenced: number;
  /** Recorded, no events in the period (the capability is on; not a failure). */
  no_events?: number;
  review: number;
  not_evidenced: number;
  excluded?: number;
  exceptions: number;
  percent: Record<string, number>;
}

/** Evidence bundle summary (absent on older runs: "generate now"). */
export interface Bundle {
  state: 'generating' | 'ready' | 'failed';
  live: boolean;
  include_events: boolean;
  max_rows: number;
  files: number;
  truncated_files: number;
  bytes: number;
  manifest_sha256?: string;
  created_at: string;
  error?: string;
  error_en?: string;
}

export interface Run {
  id: number;
  created_by: string;
  created_at: string;
  finished_at?: string;
  status: RunStatus;
  step: StepId;
  progress_done: number;
  progress_total: number;
  cancel_requested?: boolean;
  params: RunParams;
  result_sha256?: string;
  pdf_sha256?: string;
  pdf_pages?: number;
  pdf_bytes?: number;
  summary_source?: 'ai' | 'rule';
  error?: string;
  error_en?: string;
  totals?: RunTotals;
  bundle?: Bundle;
}

export interface KV {
  k: string;
  v: string;
}

export interface Applied {
  evidence_from?: string;
  evidence_to?: string;
  exception_from?: string;
  exception_to?: string;
  extra_filters?: KV[];
  excluded?: boolean;
  exclude_reason?: string;
  status_set?: string;
  computed_status?: string;
  status_note?: string;
  by?: string;
  at?: string;
}

/** Follow-up indicator on an alert-evidenced control (does not change the status). */
export interface FollowUp {
  alerts: number;
  handled: number;
  tickets?: number;
  replied?: number;
  closed?: number;
}

export interface ControlResult {
  id: string;
  follow_up?: FollowUp;
  key?: string;
  sub_tr?: string;
  sub_en?: string;
  applied?: Applied;
  exception_file?: string;
  exception_rows?: number;
  exception_truncated?: boolean;
  events_file?: string;
  /** Ticket conversations tied to the control's alerts (evidence bundle, JSON lines). */
  tickets_file?: string;
  tickets_rows?: number;
  tickets_truncated?: boolean;
  title_tr: string;
  title_en: string;
  report_tr?: string;
  report_en?: string;
  report_params?: KV[];
  exception_kind: string;
  exception_tr: string;
  exception_en: string;
  exception_report?: string;
  exception_params?: KV[];
  /** When the evidence is QubeSight's own record (audit log, integrity, alerts, masking) rather than a report: the UI page. */
  platform?: string;
  link?: string;
  link_dated?: boolean;
  events: number;
  exceptions: number;
  status: ComplianceStatus;
  note?: { tr: string; en: string };
  err?: string;
}

export interface FrameworkResult {
  id: string;
  name_tr: string;
  name_en: string;
  controls: ControlResult[];
  evidenced: number;
  no_events?: number;
  review: number;
  not_evidenced: number;
  excluded?: number;
  exceptions: number;
  percent: number;
}

export interface ResultDoc {
  generated_at: string;
  generated_by: string;
  organization: string;
  params: RunParams;
  frameworks: FrameworkResult[];
  totals: { controls: number; evidenced: number; no_events?: number; review: number; not_evidenced: number; excluded?: number; exceptions: number };
  coverage: { sources_total: number; sources_silent: number; total_events: number; gap_days: number; change_reconciliation: boolean; health_available: boolean; scoped: boolean };
  summary: { text: string; findings?: string[]; source: 'ai' | 'rule'; note?: string; model?: string };
  /** Membership of the sensitive-data groups frozen at run start (counts used it; also written in the PDF annex and the bundle). */
  sensitive_groups?: { key: string; name_tr: string; name_en?: string; members: number; sha256: string; resolved_at: string; truncated?: boolean; file?: string; controls?: string[] }[];
  partial: boolean;
}

export interface PageOp {
  t: 't' | 'r' | 'l';
  x: number;
  y: number;
  w?: number;
  h?: number;
  x2?: number;
  y2?: number;
  s?: string;
  sz?: number;
  b?: boolean;
  c: [number, number, number];
  al?: string;
  lw?: number;
}

export interface PagesDoc {
  width: number;
  height: number;
  result_sha256: string;
  doc: { title: string; pages: { ops: PageOp[] }[] };
}

export const BASE = '/api/v1/assurance/compliance';

export interface RunNote {
  framework: string;
  control: string;
  note: string;
  by: string;
  at: string;
}

/** Download link of the control's CSV file in the evidence bundle ("download rows"). */
export function bundleFileHref(runId: number, path: string): string {
  return `${BASE}/runs/${runId}/bundle/file?path=${encodeURIComponent(path)}`;
}

/** Short digest for display (first 12 characters). */
export function shortHash(h?: string): string {
  return h ? `${h.slice(0, 12)}…` : '';
}

/** Link that opens the evidence report on the reports screen with the same filter and range (the ?open=&rp=&rv= deep link). */
export function reportHref(reportTR: string, params: KV[] | undefined, from: string, to: string): string {
  const q = new URLSearchParams();
  q.set('open', reportTR);
  q.set('from', from);
  q.set('to', to);
  for (const p of params || []) {
    q.append('rp', p.k);
    q.append('rv', p.v);
  }
  return `/reports?${q.toString()}`;
}

/** UI page of platform evidence (audit log, integrity, alerts, masking). Dated evidence carries the run's EXACT period (start inclusive, end exclusive,
  *  UTC instants), so the page filters the same window the compliance report counted. */
export function platformHref(c: { platform?: string; link?: string; link_dated?: boolean }, from: string, to: string): string {
  const link = c.link || '';
  const win = `from=${encodeURIComponent(from)}&to=${encodeURIComponent(to)}`;
  switch (c.platform) {
    case 'admin_audit':
      return `/assurance/audit?tab=events&sub=records&category=access,export&${win}`;
    case 'audit_integrity':
      // Verified records = every audit log row of the period: the link opens that list in the same window (the chain check is under the Integrity sub-view).
      return `/assurance/audit?tab=events&sub=records&${win}`;
    case 'alerts_activity':
      return `/assurance/alerts?tab=alerts&status=all&category=policy,data_activity,authentication&raised_from=${encodeURIComponent(from)}&raised_to=${encodeURIComponent(to)}`;
    case 'alerts_platform':
      return `/assurance/alerts?tab=alerts&status=all&category=platform,integrity,source_health&raised_from=${encodeURIComponent(from)}&raised_to=${encodeURIComponent(to)}`;
  }
  if (!c.link_dated) return link;
  return `${link}${link.includes('?') ? '&' : '?'}${win}`;
}

/** Tickets page for the run's period (tickets opened in the period). */
export function ticketsHref(from: string, to: string): string {
  return `/assurance/tickets?filter=all&created_from=${encodeURIComponent(from)}&created_to=${encodeURIComponent(to)}`;
}

/** Last (inclusive) day of the period for display: a run started with picked dates ends at the next day's 00:00 (exclusive); screen and PDF show the last day. */
type PeriodLike = { from: string; to: string; time_zone?: string };

const zoneOf = (p: PeriodLike): string => {
  const z = p.time_zone || 'UTC';
  try { new Intl.DateTimeFormat('en-US', { timeZone: z }); return z; } catch { return 'UTC'; }
};

/** Day (YYYY-MM-DD) of an instant in the given time zone and whether it is midnight. */
function dayIn(ms: number, zone: string): { day: string; midnight: boolean } {
  const parts = new Intl.DateTimeFormat('en-CA', { timeZone: zone, year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', second: '2-digit', hourCycle: 'h23' })
    .formatToParts(new Date(ms));
  const v = (k: string) => parts.find((x) => x.type === k)?.value ?? '';
  return { day: `${v('year')}-${v('month')}-${v('day')}`, midnight: v('hour') === '00' && v('minute') === '00' && v('second') === '00' && ms % 1000 === 0 };
}

/** First day of the period in the run's time zone (same rule as the server's display start; same day as the PDF and the e-mail). */
export function periodFirstDay(p: PeriodLike): string {
  const f = Date.parse(p.from);
  return Number.isFinite(f) ? dayIn(f, zoneOf(p)).day : p.from.slice(0, 10);
}

/** Last (inclusive) day of the period in the run's time zone: the previous day when the end is midnight there (exclusive bound); for a relative run
  * the end's own day (same rule as the server's display end). A period without a zone is UTC. */
export function periodLastDay(p: PeriodLike): string {
  const f = Date.parse(p.from);
  const t = Date.parse(p.to);
  if (!Number.isFinite(t)) return p.to.slice(0, 10);
  const zone = zoneOf(p);
  const end = dayIn(t, zone);
  if (t > f && end.midnight) return dayIn(t - 12 * 3600000, zone).day; // 12 hours before midnight: the previous day (also across a DST change)
  return end.day;
}

/** Address that downloads all evidence events of a control (one CSV per control). */
export function eventsHref(runId: number, framework?: string, control?: string): string {
  const base = `${BASE}/runs/${runId}/events`;
  return framework && control ? `${base}?framework=${encodeURIComponent(framework)}&control=${encodeURIComponent(control)}` : base;
}

/** Turns a run's period into form state: relative periods (30/90/365 days) are presets, the rest are custom dates. */
export function periodFromParams(p: PeriodLike): { preset: '30' | '90' | '365' | 'custom'; from: string; to: string } {
  const f = Date.parse(p.from);
  const t = Date.parse(p.to);
  const dayMs = 86400000;
  const zone = zoneOf(p);
  const days = Math.round((t - f) / dayMs);
  // A run started with picked dates has both ends at midnight in its zone (end = next day 00:00, exclusive); a relative run ends "now".
  if (!(dayIn(f, zone).midnight && dayIn(t, zone).midnight) && (days === 30 || days === 90 || days === 365)) return { preset: String(days) as '30' | '90' | '365', from: '', to: '' };
  return { preset: 'custom', from: periodFirstDay(p), to: periodLastDay(p) };
}

/** Writes plain large numbers (4+ digits) with the language's thousands separator (TR ".", EN ","); date/version/id parts and calendar years stay. Same rule as the server. */
export function formatNumbers(text: string, lang: string): string {
  const sep = lang === 'en' ? ',' : '.';
  return text.replace(/\d{4,}/g, (tok, off: number) => {
    const prev = off > 0 ? text[off - 1] : '';
    const next = text[off + tok.length] ?? '';
    const next2 = text[off + tok.length + 1] ?? '';
    if (/[:/_\-A-Za-z]/.test(prev) || /[:/_\-A-Za-z]/.test(next)) return tok;
    if ((prev === '.' || prev === ',') && /\d/.test(off > 1 ? text[off - 2] : '')) return tok;
    if ((next === '.' || next === ',') && /\d/.test(next2)) return tok;
    const n = Number(tok);
    if (tok.length === 4 && n >= 1990 && n <= 2100) return tok;
    return tok.replace(/\B(?=(\d{3})+(?!\d))/g, sep);
  });
}

/** Fixes singular/plural and number format slips in server texts: EN "1 frameworks" -> "1 framework", "1 exceptions" -> "1 exception", "N exception(s)" -> "N exceptions"; then thousands separators (formatNumbers). Turkish keeps the suffix after a number. */
export function formatComplianceText(text: string, lang: string): string {
  let s = text || '';
  if (lang === 'en') {
    s = s.replace(/\b1 (framework|control|exception|event|row|file|server)s\b/g, '1 $1');
    s = s.replace(/\b(\d[\d.,]*) (framework|control|exception|event|row|file|server)\(s\)/g, (_m, n: string, w: string) => `${n} ${w}${n === '1' ? '' : 's'}`);
  } else {
    s = s.replace(/\(s\)/g, '');
  }
  return formatNumbers(s, lang);
}
