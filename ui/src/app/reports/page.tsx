// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

"use client";

import React, { useState, useEffect, useMemo, useRef, useCallback } from 'react';
import { useModalFocus } from '@/components/ui/useModalFocus';
import {
  Play,
  Search,
  Database,
  Check,
  X,
  AlertCircle,
  Info,
  Plus,
  Sparkles,
  FileText,
  Copy,
  Pencil,
  Trash2,
  MoreVertical,
  ChevronDown,
  RotateCcw,
  Folder,
  Save,
  Square,
  Snowflake,
  CalendarClock,
  ChevronRight,
  ArrowRight,
  PanelLeftClose,
  PanelLeftOpen,
  Pin,
  PinOff,
  CheckCircle2,
  BellRing,
  ArrowLeft,
  Ticket,
} from 'lucide-react';
import { CubeLoader } from '@/components/ui/CubeLoader';
import InfoHint from '@/components/ui/InfoHint';
import { ReportSourceChip } from '@/components/reports/ReportSourceChip';
import { ReportArchiveNotice } from '@/components/reports/ReportArchiveNotice';
import { archiveUnreachableOf, emptyNoticeKind, readReportSource, reportSourceView, type ReportSource } from '@/components/reports/reportSource';
import { NOT_EMPTY_DEFAULT, NOT_EMPTY_PATTERNS, specialText } from '@/components/reports/filterText';
import { buildHighlight } from '@/components/reports/searchHighlight';
import { FULL_SQL_URL_KEY, fullSqlState, fullSqlApplies, readFullSqlUrl, writeFullSqlUrl, readReportUrl, writeReportUrl, REPORT_URL_KEY, RANGE_URL_KEY, type ReportUrlState } from '@/components/reports/fullSql';
import RowActions from '@/components/ui/RowActions';
import StatusBadge from '@/components/ui/StatusBadge';
import { fmtMs, fmtNum, fmtWallClock } from '@/lib/format';
import ReportCatalog, { type CatalogGroup } from '@/components/reports/ReportCatalog';
import { useI18n } from '@/i18n';
import { useCapabilities } from '@/lib/capabilities';
import PersonTicketPlanDialog from '@/components/tickets/PersonTicketPlanDialog';
import type { TicketScope } from '@/components/tickets/types';
import { reportRowsToScope } from '@/components/tickets/reportRows';
import { useReportText } from '@/components/reports/reportText';
import { PageHeader, WithSuspense } from '@/components/shell/PageShell';
import { usePathname, useRouter, useSearchParams } from 'next/navigation';
import { HubBlocked, useHub } from '@/components/shell/HubShell';
import AssistantAsk from '@/components/reports/AssistantAsk';
import AIReportBuilder, { type BuilderMode } from '@/components/reports/AIReportBuilder';
import ReportDeliveries, { type DeliveryPrefill } from '@/components/reports/ReportDeliveries';
import ReportAlertDialog from '@/components/reports/ReportAlertDialog';
import ReportUsageDialog from '@/components/reports/ReportUsageDialog';
import { uniqueCopyName, usageCount, usageOf, type ReportUsage } from '@/components/reports/reportUsage';
import type { AlertPrefill, ReportAlertMeta } from '@/components/reports/reportAlert';
import { TimeRangePicker, type TimeRangeKey, type TimeRangeOption } from '@/components/shell/TimeRangePicker';
import { normalizeReportPreset } from '@/lib/reportPreset';
import { parseReportSearch } from '@/lib/reportSearch';
import { useConfigAccess } from '@/components/shell/useConfigAccess';
import { invalidateRelatedCache, getCached, setCached } from '@/lib/cache';
import { autoReportName, relativePresetFor } from '@/lib/reportAutoName';
import { fetchWithRetry } from '@/lib/api';
import { apiErrorText, isDefiniteFailure } from '@/lib/apiError';
import { getActiveTimeZone, formatZonedDateTime, useTimeZone } from '@/lib/timezone';
import { fromZonedInput, isZonedInstant, toZonedInput } from '@/lib/zonedInput';
import { ReportDataTable } from '@/components/reports/data-table';
import type { SortingState } from '@tanstack/react-table';
import { DATA_ACTION_ROLES, roleMayRead } from '@/lib/roleReads';
import { useAuth } from '@/lib/auth';
import { canonicalRole } from '@/lib/nav';
import {
  InlineCreateReport,
  toCleanColumnKey,
  REPORT_CATEGORIES,
  useColumnLabel,
} from '@/components/reports/InlineCreateReport';

type GuardiumReportParamItem = {
  key: string;
  value: string;
};

// "contains" is the default operator (an unprefixed value means search-inside). "equals"
// matches exactly; % is a wildcard (Guardium behaviour: =%app% matches values containing
// "app").
// gte / lt: numeric fields use "at least" / "less than"; the server receives a one-sided range (range:a.. / range:..b).
type FilterOp = 'contains' | 'eq' | 'neq' | 'ingroup' | 'notin' | 'range' | 'gte' | 'lt' | 'notempty';

// Numeric fields: "Add filter" defaults to the "at least" operator and the operator list starts with the numeric ones.
const NUMERIC_FILTER_KEYS = new Set(['response_time', 'records_affected', 'response_length', 'returned_data_count', 'client_port', 'server_port']);
function isNumericFilterKey(k: string): boolean {
  return NUMERIC_FILTER_KEYS.has(k.toLowerCase());
}

type GuardiumGroupInfo = {
  id?: number;
  description: string;
  type?: string;
  member_count?: number;
  /** Sensitive-data group: resolved only on object and affected-table columns. */
  sensitive?: boolean;
  /** Stable key of the sensitive-data group (e.g. sens.all) and its English name: a filter bound by "@key" shows the name. */
  key?: string;
  name_en?: string;
};

// Value prefix <-> operator mapping (mirrors the backend parseFilterValue):
// "group:<name>" in group, "!group:<name>" not in group, "=x" equals,
// "!=x" not equal; an unprefixed value means "contains".
function parseFilterValueUI(v: string): { op: FilterOp; operand: string } {
  // "range:a..b": numeric range (a inclusive, b exclusive; e.g. the response-time bucket of the performance dashboard).
  if (v.startsWith('range:')) {
    const r = v.slice(6).trim();
    // One-sided range: "a.." means at least a, "..b" means less than b; an empty ".." is a "at least" filter with no operand entered.
    if (r === '..') return { op: 'gte', operand: '' };
    let m = r.match(/^([^.]+)\.\.$/);
    if (m) return { op: 'gte', operand: m[1].trim() };
    m = r.match(/^\.\.([^.]+)$/);
    if (m) return { op: 'lt', operand: m[1].trim() };
    return { op: 'range', operand: r };
  }
  // The server's "not empty" regexes (~. and ~\S): shown as an operator with no operand; the operand keeps the stored pattern so the filter still counts as filled and round-trips unchanged.
  if (NOT_EMPTY_PATTERNS.includes(v.trim())) return { op: 'notempty', operand: v.trim() };
  if (v.startsWith('!group:')) return { op: 'notin', operand: v.slice(7).trim() };
  if (v.startsWith('group:')) return { op: 'ingroup', operand: v.slice(6).trim() };
  if (v.startsWith('!=')) return { op: 'neq', operand: v.slice(2).trim() };
  if (v.startsWith('=')) return { op: 'eq', operand: v.slice(1).trim() };
  return { op: 'contains', operand: v.trim() };
}

function buildFilterValue(op: FilterOp, operand: string): string {
  switch (op) {
    case 'ingroup': return `group:${operand}`;
    case 'notin': return `!group:${operand}`;
    case 'eq': return `=${operand}`;
    case 'neq': return `!=${operand}`;
    case 'range': return `range:${operand}`;
    case 'gte': return `range:${operand.trim()}..`;
    case 'lt': return `range:..${operand.trim()}`;
    case 'notempty': return NOT_EMPTY_PATTERNS.includes(operand) ? operand : NOT_EMPTY_DEFAULT;
    default:
      // A contains-value that merely looks like a prefix must not be taken for an operator.
      return /^(=|!=|!?group:|range:)/.test(operand) ? `%${operand}` : operand;
  }
}

function normParamKey(k: string): string {
  return k.toLowerCase().replace(/[\s_]/g, '');
}

// Column <-> Guardium group type mapping: when the "in group" operator is chosen, groups of this
// type are suggested first; if none match, all groups are listed.
const GROUP_TYPES_BY_PARAM: Record<string, string[]> = {
  dbuser: ['USERS'], dbuserlike: ['USERS'], user: ['USERS'],
  object: ['OBJECTS'], objects: ['OBJECTS'], objectname: ['OBJECTS'], affectedtables: ['OBJECTS'],
  verb: ['COMMANDS'], commands: ['COMMANDS'], sqlverb: ['COMMANDS'],
  sourceprogram: ['SOURCE PROGRAM'],
  error: ['DB ERROR CODES'],
};

// Operator values go to the backend (do not change); labels are resolved with
// t() at render time.
const OPERATOR_OPTIONS: { value: FilterOp; labelKey: string }[] = [
  { value: 'contains', labelKey: 'reportsPage.op.contains' },
  { value: 'eq', labelKey: 'reportsPage.op.eq' },
  { value: 'neq', labelKey: 'reportsPage.op.neq' },
  { value: 'ingroup', labelKey: 'reportsPage.op.ingroup' },
  { value: 'notin', labelKey: 'reportsPage.op.notin' },
  { value: 'range', labelKey: 'reportsPage.op.range' },
  { value: 'gte', labelKey: 'reportsPage.op.gte' },
  { value: 'lt', labelKey: 'reportsPage.op.lt' },
  { value: 'notempty', labelKey: 'reportsPage.op.notempty' },
];

/** Operators of a field: numeric fields list >= / < / range / equals first; text fields do not offer "at least / less than". */
function operatorOptionsFor(paramKey: string): { value: FilterOp; labelKey: string }[] {
  if (!isNumericFilterKey(paramKey)) return OPERATOR_OPTIONS.filter(o => o.value !== 'gte' && o.value !== 'lt');
  const order: FilterOp[] = ['gte', 'lt', 'range', 'eq', 'neq', 'contains'];
  return order.map(v => OPERATOR_OPTIONS.find(o => o.value === v)!).filter(Boolean);
}

type GuardiumReportMeta = {
  report_name: string;
  description?: string;
  category?: string;
  is_qubesight?: boolean;
  saved_params?: GuardiumReportParamItem[];
  columns?: string[];
  time_range?: string;
  sort_column?: string;
  sort_order?: string;
  builtin?: boolean;
  // Summary reports (user | session | rule | ...) are already grouped, so count mode is not offered.
  summary?: string;
  // "ai" = created with AI; source_prompt = the sentence that led to the report.
  source?: string;
  source_prompt?: string;
  // English display text of built-in reports (report_name stays the same as the identity).
  name_en?: string;
  description_en?: string;
  category_en?: string;
};

// Sidebar groups: the user's own reports first, then uncategorised built-in reports, then built-in template categories.
const GROUP_MINE = '__mine';
const GROUP_GENERAL = '__general';
function reportGroupKey(r: GuardiumReportMeta): string {
  if (r.category && r.category !== 'Özel Raporlar') return r.category;
  return r.builtin ? GROUP_GENERAL : GROUP_MINE;
}
const COLLAPSED_KEY = 'qs_reports_collapsed_groups';

// Stored report definition: the fields read here are typed; the rest of an existing definition passes through untouched.
type StoredReportDef = {
  name?: string;
  description?: string;
  category?: string;
  columns?: string[];
  source?: string;
  source_prompt?: string;
  [field: string]: unknown;
};

function errorMessage(e: unknown): string {
  return e instanceof Error ? e.message : '';
}

function isAbortError(e: unknown): boolean {
  return e instanceof Error && e.name === 'AbortError';
}

// v2: the list is pinned by default (it does not collapse when a report is selected). Older keys are ignored so a "collapsed"
// value auto-written by the previous behaviour cannot hide the new default.
// v3: the report list pane starts collapsed to a rail in the report view (the catalogue view lists every report); a stored "0" keeps it open.
const LIST_COLLAPSED_KEY = 'qs_reports_list_collapsed_v3';
const LIST_PINNED_KEY = 'qs_reports_list_pinned_v2';
function readCollapsed(): Record<string, boolean> {
  try {
    return JSON.parse(window.localStorage.getItem(COLLAPSED_KEY) || '{}') || {};
  } catch {
    return {};
  }
}

const DEFAULT_REPORT_COLUMNS: Record<string, string[]> = {
  'qubesight full sql': [
    'Session ID', 'Timestamp', 'Full Sql', 'SQL Verb', 'Object Name', 'Succeeded', 'Access Rule Description', '[QS] Source (Archive)'
  ],
  'qubesight sessions': [
    'Session ID', 'Timestamp', 'Session Start', 'Session End', 'Client IP', 'Client Host Name', 'OS User', 'Source Program', 
    'Server IP', 'Sender IP', 'DB User Name', 'Service Name', 'Database Name', 'Session Ignored', 'Uid Chain', 
    'Login Succeeded', 'Client Port', 'Server Port', 'Server Type', '[QS] Source (Archive)'
  ],
  'qubesight guardium logins': [
    'Timestamp', 'Client IP', 'Client Host Name', 'DB User Name', 'OS User', 'Server IP', 'Server Host Name', 
    'Database Name', 'Service Name', 'Login Succeeded', 'Source Program', '[QS] Source (Archive)'
  ],
  'qubesight birleşik rapor': [
    'Session ID', 'Timestamp', 'Full Sql', 'SQL Verb', 'Object Name', 'Succeeded', 'Access Rule Description', 
    'Client IP', 'Client Host Name', 'Client Port', 'Server IP', 'Server Host Name', 'Server Port', 
    'DB User Name', 'OS User', 'Database Name', 'Service Name', 'Source Program', 
    'Session Start', 'Session End', 'Session Ignored', 'Uid Chain', 'Login Succeeded', 'Server Type', '[QS] Source (Archive)'
  ],
  'qubesight': [
    'Timestamp', 'Full Sql', 'SQL Verb', 'Object Name', 'DB User Name', 'Client IP', 'Server IP', 'Database Name'
  ],
  'qubesight core': [
    'Timestamp', 'Full Sql', 'SQL Verb', 'Object Name', 'DB User Name', 'Client IP', 'Server IP', 'Database Name'
  ],
  'tüm kolonlar': [
    'Session ID', 'Timestamp', 'Full Sql', 'SQL Verb', 'Object Name', 'DB User Name', 'Client IP', 'Server IP', 'Succeeded'
  ],
};

function getReportDefaultColumns(report: GuardiumReportMeta | null): string[] {
  if (!report) return [];
  if (Array.isArray(report.columns) && report.columns.length > 0) {
    return Array.from(new Set(report.columns.filter(Boolean)));
  }
  const key = report.report_name.toLowerCase();
  for (const [k, cols] of Object.entries(DEFAULT_REPORT_COLUMNS)) {
    if (key.includes(k) || k.includes(key)) {
      return cols;
    }
  }
  return ['Timestamp', 'Full Sql', 'SQL Verb', 'Object Name', 'DB User Name', 'Client IP', 'Server IP'];
}

function getReportColumnOrder(report: GuardiumReportMeta | null, activeColumns?: string[]): string[] {
  if (!report) return [];

  // 1. Check if user customized column order via table drag-and-drop in localStorage
  if (typeof window !== 'undefined') {
    try {
      const saved = localStorage.getItem(`qubesight_col_order_${report.report_name}`);
      if (saved) {
        const parsed = JSON.parse(saved);
        if (Array.isArray(parsed) && parsed.length > 0) {
          const cleanSaved = parsed
            .filter((k: string) => k && k !== '_index' && k !== '_actions')
            .map((k: string) => toCleanColumnKey(k))
            .filter(Boolean);
          if (cleanSaved.length > 0) {
            return Array.from(new Set(cleanSaved));
          }
        }
      }
    } catch {}
  }

  // 2. If the report is currently rendered on screen with active table columns
  if (activeColumns && activeColumns.length > 0) {
    const cleanActive = activeColumns.map(c => toCleanColumnKey(c)).filter(Boolean);
    if (cleanActive.length > 0) {
      return Array.from(new Set(cleanActive));
    }
  }

  // 3. If report has defined columns array (from backend or custom definition)
  if (Array.isArray(report.columns) && report.columns.length > 0) {
    const cleanCols = report.columns.map(c => toCleanColumnKey(c)).filter(Boolean);
    if (cleanCols.length > 0) {
      return Array.from(new Set(cleanCols));
    }
  }

  // 4. Default report column order
  const defaultCols = getReportDefaultColumns(report);
  return Array.from(new Set(defaultCols.map(c => toCleanColumnKey(c)).filter(Boolean)));
}

// Pickers and presets show the wall-clock time of the time zone set in Settings (the result table does too); the browser
// time zone is not used.
function toLocalDatetimeInput(d: Date): string {
  return toZonedInput(d, getActiveTimeZone());
}

// Second precision (datetime-local format): on an explicit refresh, truncating the window end to the minute would drop the last <60 s.
function toLocalDatetimeSeconds(d: Date): string {
  return toZonedInput(d, getActiveTimeZone(), true);
}

// Time picker in the command bar (shared TimeRangePicker): report values match the shared vocabulary and go to the server as-is. The largest
// preset is "Last 1 year": unbounded scans over terabytes of data are dangerous (server: validReportTimeRanges).
// Older data is requested only with a "Custom" start-end range.
const REPORT_RANGES: readonly TimeRangeOption<TimeRangeKey>[] = (['1h', '24h', '7d', '30d', '1y', 'custom'] as const).map((k) => [k, k] as const);
type ReportPreset = TimeRangeKey;

// Length of relative time ranges (ms); "custom" is not relative.
const RELATIVE_SPAN_MS: Record<string, number> = { '1h': 3600e3, '24h': 86400e3, '7d': 7 * 86400e3, '30d': 30 * 86400e3, '1y': 365 * 86400e3 };

function formatGuardiumDate(val: string): string {
  if (!val) return '';
  // The picker value is wall-clock time in the Settings time zone; convert it to an exact instant (RFC3339). The server normalises it
  // to ClickHouse UTC and filters by event time (sql_timestamp).
  const d = fromZonedInput(val, getActiveTimeZone()) ?? new Date(val);
  if (isNaN(d.getTime())) return val;
  return d.toISOString();
}

function ParamValueInputWithSuggest({
  paramKey,
  value,
  onChange,
  onSubmit,
  fromDate,
  toDate,
  placeholder,
}: {
  paramKey: string;
  value: string;
  onChange: (val: string) => void;
  onSubmit?: () => void;
  fromDate?: string;
  toDate?: string;
  placeholder?: string;
}) {
  const [suggestions, setSuggestions] = useState<string[]>([]);
  const [loading, setLoading] = useState(false);
  const [open, setOpen] = useState(false);
  // Keyboard suggestion selection: -1 = no highlight (Enter runs the report)
  const [highlight, setHighlight] = useState(-1);
  const containerRef = useRef<HTMLDivElement>(null);
  const { t } = useI18n();

  // A new request cancels the previous one: pending suggestion queries do not pile up
  // in ClickHouse while typing fast, and a late stale response cannot overwrite a newer one.
  const suggestAbortRef = useRef<AbortController | null>(null);
  useEffect(() => () => suggestAbortRef.current?.abort(), []);

  const fetchSuggestions = useCallback(async (query: string) => {
    suggestAbortRef.current?.abort();
    const controller = new AbortController();
    suggestAbortRef.current = controller;
    setLoading(true);
    setHighlight(-1);
    try {
      const qVal = (query === '%' || !query) ? '' : query;
      let url = `/api/v1/system/reports/suggest?column=${encodeURIComponent(paramKey)}&q=${encodeURIComponent(qVal)}&limit=10`;
      if (fromDate) url += `&from=${encodeURIComponent(formatGuardiumDate(fromDate))}`;
      if (toDate) url += `&to=${encodeURIComponent(formatGuardiumDate(toDate))}`;
      const res = await fetch(url, { signal: controller.signal });
      if (controller.signal.aborted) return;
      if (res.ok) {
        const data = await res.json();
        setSuggestions(Array.isArray(data.suggestions) ? data.suggestions : []);
      } else {
        setSuggestions([]);
      }
    } catch (err: unknown) {
      if (isAbortError(err)) return;
      setSuggestions([]);
    } finally {
      if (suggestAbortRef.current === controller) setLoading(false);
    }
  }, [paramKey, fromDate, toDate]);

  useEffect(() => {
    if (!open) return;
    const timer = setTimeout(() => {
      fetchSuggestions(value);
    }, 300);
    return () => clearTimeout(timer);
  }, [value, open, fetchSuggestions]);

  useEffect(() => {
    const handleClickOutside = (e: MouseEvent) => {
      const insideKeepZone = e.target instanceof Element && !!e.target.closest('[data-keep-filter-editor]');
      if (containerRef.current && !containerRef.current.contains(e.target as Node) && !insideKeepZone) {
        setOpen(false);
      }
    };
    document.addEventListener('mousedown', handleClickOutside);
    return () => document.removeEventListener('mousedown', handleClickOutside);
  }, []);

  return (
    <div ref={containerRef} className="relative w-full">
      <div className="relative flex items-center">
        <input
          type="text"
          value={value}
          onChange={e => {
            onChange(e.target.value);
            setOpen(true);
          }}
          onFocus={() => {
            setOpen(true);
            fetchSuggestions(value);
          }}
          onKeyDown={e => {
            if (e.key === 'Escape') { setOpen(false); return; }
            if (open && suggestions.length > 0) {
              if (e.key === 'ArrowDown') {
                e.preventDefault();
                setHighlight(h => (h + 1) % suggestions.length);
                return;
              }
              if (e.key === 'ArrowUp') {
                e.preventDefault();
                setHighlight(h => (h <= 0 ? suggestions.length - 1 : h - 1));
                return;
              }
              if (e.key === 'Enter' && highlight >= 0 && highlight < suggestions.length) {
                e.preventDefault();
                onChange(suggestions[highlight]);
                setOpen(false);
                return;
              }
            }
            if (e.key === 'Enter') {
              setOpen(false);
              if (onSubmit) onSubmit();
            }
          }}
          placeholder={placeholder || t('reportsPage.suggest.placeholder')}
          className="min-w-0 w-full bg-surface border border-border rounded-lg pl-2.5 pr-7 py-1 text-xs font-mono text-foreground placeholder:text-muted/60 focus:outline-none focus:border-primary transition"
        />
        {value ? (
          <button
            type="button"
            onClick={() => {
              onChange('');
              setOpen(true);
              fetchSuggestions('');
            }}
            className="absolute right-2 text-muted hover:text-foreground cursor-pointer"
            title={t('reportsPage.suggest.clearValueTitle')}
          >
            <X className="w-3 h-3" />
          </button>
        ) : (
          <Search className="absolute right-2 w-3 h-3 text-muted/40 pointer-events-none" />
        )}
      </div>

      {open && (
        <div className="absolute z-50 left-0 right-0 top-full mt-1 bg-surface border border-border rounded-xl shadow-overlay overflow-hidden animate-in fade-in min-w-[240px] max-w-full">
          <div className="px-2.5 py-1.5 bg-surface-2 border-b border-border text-2xs text-muted flex items-center justify-between select-none">
            <span className="font-semibold flex items-center gap-1 text-foreground">
              <Sparkles className="w-3 h-3 text-primary" /> {t('reportsPage.suggest.suggestedTitle')}
            </span>
            {loading ? (
              <CubeLoader className="w-3 h-3 animate-spin text-primary" />
            ) : (
              <span className="font-mono text-2xs">{t('reportsPage.suggest.recordCount', { n: suggestions.length })}</span>
            )}
          </div>

          {suggestions.length > 0 ? (
            <ul className="max-h-48 overflow-y-auto custom-scrollbar divide-y divide-border/30" role="listbox">
              {suggestions.map((s, sIdx) => (
                <li key={sIdx}>
                  <button
                    type="button"
                    role="option"
                    aria-selected={sIdx === highlight || value === s}
                    onMouseDown={e => {
                      e.preventDefault();
                      onChange(s);
                      setOpen(false);
                    }}
                    onMouseEnter={() => setHighlight(sIdx)}
                    className={`w-full text-left px-3 py-1.5 text-xs font-mono transition-colors flex items-center justify-between cursor-pointer ${
                      sIdx === highlight
                        ? 'bg-primary/15 text-primary font-bold'
                        : value === s
                          ? 'bg-primary/10 text-primary font-semibold'
                          : 'text-foreground hover:bg-primary/10 hover:text-primary'
                    }`}
                    title={s}
                  >
                    <span className="truncate pr-2">{s}</span>
                    {value === s && <Check className="w-3.5 h-3.5 text-primary shrink-0" />}
                  </button>
                </li>
              ))}
            </ul>
          ) : loading ? (
            <div className="p-3 text-center text-xs text-muted flex items-center justify-center gap-1.5">
              <CubeLoader className="w-3 h-3 animate-spin text-primary" />
              <span>{t('reportsPage.suggest.scanning')}</span>
            </div>
          ) : (
            <div className="p-3 text-center text-xs text-muted">
              {t('reportsPage.suggest.noMatch')}
              {fromDate && toDate && (
                <div className="text-2xs text-muted/70 mt-1">
                  {t('reportsPage.suggest.dateRangeHint')}
                </div>
              )}
            </div>
          )}
        </div>
      )}
    </div>
  );
}

// Filterable field catalogue: grouped by category, searchable (79 columns).
const FIELD_CATALOG = REPORT_CATEGORIES.flatMap(c => c.columns.map(col => ({ ...col, category: c.name, catId: c.id })));

// Fields analysts touch first: one click adds a row.
// Chip labels are kept short (long names live in the field combo).
// `key` goes to the backend (do not change); only `short` is the visible label and
// is resolved with t() at render time.
const QUICK_FILTER_FIELDS: { key: string; shortKey: string }[] = [
  { key: 'db_user', shortKey: 'reportsPage.quick.dbUser' },
  { key: 'client_ip', shortKey: 'reportsPage.quick.clientIp' },
  { key: 'server_ip', shortKey: 'reportsPage.quick.serverIp' },
  { key: 'verb', shortKey: 'reportsPage.quick.sqlVerb' },
  { key: 'objects', shortKey: 'reportsPage.quick.object' },
  { key: 'db_name', shortKey: 'reportsPage.quick.database' },
  { key: 'source_program', shortKey: 'reportsPage.quick.program' },
];

// Searchable field picker. Two modes:
// - "inline": the field cell of a filter row; shows the field name when closed,
//   opens a search on click, and swaps the row's field in place.
// - "picker": an always-open search (from the add-row button).
// Enter takes the first match; fields already in use are marked and cannot be picked again.
function FieldCombobox({
  value,
  onPick,
  usedKeys,
  mode = 'inline',
}: {
  value?: string;
  onPick: (key: string) => void;
  usedKeys: Set<string>;
  mode?: 'inline' | 'picker';
}) {
  const [q, setQ] = useState('');
  const [open, setOpen] = useState(mode === 'picker');
  const boxRef = useRef<HTMLDivElement>(null);
  const { t } = useI18n();

  // Catalogue constants are the Turkish fallback; the i18n label takes precedence when displayed.
  const fieldLabel = (key: string, fallback: string) => {
    const v = t(`reportsUi.inline.col.${key}.label`);
    return v === `reportsUi.inline.col.${key}.label` ? fallback : v;
  };
  const fieldDesc = (key: string, fallback: string) => {
    const v = t(`reportsUi.inline.col.${key}.desc`);
    return v === `reportsUi.inline.col.${key}.desc` ? fallback : v;
  };
  // Category headings are looked up in the dictionary by REPORT_CATEGORIES id.
  const catLabel = (catId: string, fallback: string) => {
    const v = t(`reportsUi.inline.category.${catId}`);
    return v === `reportsUi.inline.category.${catId}` ? fallback : v;
  };

  const current = FIELD_CATALOG.find(c => c.key === value);
  const matches = useMemo(() => {
    const s = q.trim().toLowerCase();
    if (!s) return FIELD_CATALOG;
    return FIELD_CATALOG.filter(c =>
      c.label.toLowerCase().includes(s) || c.key.toLowerCase().includes(s) || c.desc.toLowerCase().includes(s)
    );
  }, [q]);

  const grouped = useMemo(() => {
    const map = new Map<string, typeof matches>();
    for (const c of matches) {
      const list = map.get(c.catId) || [];
      list.push(c);
      map.set(c.catId, list);
    }
    return Array.from(map.entries());
  }, [matches]);

  useEffect(() => {
    const handleClickOutside = (e: MouseEvent) => {
      if (boxRef.current && !boxRef.current.contains(e.target as Node)) setOpen(false);
    };
    document.addEventListener('mousedown', handleClickOutside);
    return () => document.removeEventListener('mousedown', handleClickOutside);
  }, []);

  const pick = (key: string) => {
    onPick(key);
    setOpen(false);
    setQ('');
  };

  if (mode === 'inline' && !open) {
    return (
      <button
        type="button"
        onClick={() => setOpen(true)}
        className="w-full h-[30px] px-2 bg-surface-2 border border-border rounded-lg text-xs font-semibold text-foreground text-left flex items-center justify-between gap-1 hover:border-primary/60 transition cursor-pointer"
        title={t('reportsPage.fieldCombobox.inlineTitle', { field: current?.key || value || '' })}
      >
        {/* Filter-only fields missing from the column catalogue (e.g. local_dow_hour) use the dictionary label, falling back to the key itself. */}
        <span className="truncate">{current ? fieldLabel(current.key, current.label) : fieldLabel(value || '', value || '')}</span>
        <ChevronDown className="w-3 h-3 text-muted shrink-0" />
      </button>
    );
  }

  return (
    <div ref={boxRef} className="relative">
      <div className="relative flex items-center">
        <Search className="w-3 h-3 absolute left-2 text-muted pointer-events-none" />
        <input
          autoFocus
          type="text"
          value={q}
          onChange={e => setQ(e.target.value)}
          onKeyDown={e => {
            if (e.key === 'Escape') setOpen(false);
            if (e.key === 'Enter' && matches.length > 0) {
              e.preventDefault();
              pick(matches[0].key);
            }
          }}
          placeholder={t('reportsPage.fieldCombobox.searchPlaceholder')}
          className="min-w-0 w-full h-[30px] bg-surface border border-primary/60 rounded-lg pl-7 pr-2 text-xs text-foreground placeholder:text-muted/60 focus:outline-none"
        />
      </div>
      <div className="absolute z-50 left-0 right-0 top-full mt-1 bg-surface border border-border rounded-xl shadow-overlay overflow-hidden animate-in fade-in min-w-[300px]">
        <div className="px-2.5 py-1 bg-surface-2 border-b border-border text-2xs text-muted font-semibold">
          {t('reportsPage.fieldCombobox.matchCount', { n: matches.length })}
        </div>
        <div className="max-h-72 overflow-y-auto custom-scrollbar">
          {grouped.map(([catId, cols]) => (
            <div key={catId}>
              <div className="px-2.5 py-1 text-2xs font-bold text-muted/80 bg-surface-2/60 sticky top-0">{catLabel(catId, cols[0]?.category || catId)}</div>
              {cols.map(c => {
                const used = usedKeys.has(c.key.toLowerCase()) && c.key !== value;
                return (
                  <button
                    key={c.key}
                    type="button"
                    onMouseDown={e => {
                      e.preventDefault();
                      if (!used) pick(c.key);
                    }}
                    className={`w-full text-left px-3 py-1.5 text-xs hover:bg-primary/10 transition-colors flex items-center gap-2 cursor-pointer ${used ? 'opacity-50' : ''}`}
                    title={fieldDesc(c.key, c.desc)}
                  >
                    {used ? <Check className="w-3 h-3 text-primary shrink-0" /> : <Plus className="w-3 h-3 text-muted shrink-0" />}
                    <span className="font-semibold text-foreground truncate">{fieldLabel(c.key, c.label)}</span>
                    <span className="font-mono text-2xs text-muted ml-auto shrink-0">{c.key}</span>
                  </button>
                );
              })}
            </div>
          ))}
          {matches.length === 0 && (
            <div className="p-3 text-center text-xs text-muted">{t('reportsPage.fieldCombobox.noMatch', { q })}</div>
          )}
        </div>
      </div>
    </div>
  );
}

// "+ Add filter": pressing the button opens the searchable field picker.
function AddFilterMenu({ onPick, usedKeys }: { onPick: (key: string) => void; usedKeys: Set<string> }) {
  const [open, setOpen] = useState(false);
  const boxRef = useRef<HTMLDivElement>(null);
  const { t } = useI18n();
  useEffect(() => {
    const onDown = (e: MouseEvent) => {
      if (boxRef.current && !boxRef.current.contains(e.target as Node)) setOpen(false);
    };
    document.addEventListener('mousedown', onDown);
    return () => document.removeEventListener('mousedown', onDown);
  }, []);
  return (
    <div ref={boxRef} className="relative">
      <button
        type="button"
        onClick={() => setOpen(o => !o)}
        aria-expanded={open}
        aria-haspopup="listbox"
        data-testid="report-add-filter"
        className="h-8 px-2.5 rounded-md border border-border-strong hover:bg-surface-2 text-sm font-medium text-foreground flex items-center gap-1.5 transition-colors cursor-pointer"
      >
        <Plus className="w-4 h-4 text-muted" />
        {t('reportsPage.bar.addFilter')}
      </button>
      {open && (
        <div className="absolute left-0 top-9 z-50 w-80">
          <FieldCombobox mode="picker" onPick={k => { onPick(k); setOpen(false); }} usedKeys={usedKeys} />
        </div>
      )}
    </div>
  );
}

// Quick filter: common fields in one menu; the chosen field adds an empty filter row.
function QuickFilterMenu({ onPick, usedKeys }: { onPick: (key: string) => void; usedKeys: Set<string> }) {
  const [open, setOpen] = useState(false);
  const boxRef = useRef<HTMLDivElement>(null);
  const { t } = useI18n();
  useEffect(() => {
    const onDown = (e: MouseEvent) => {
      if (boxRef.current && !boxRef.current.contains(e.target as Node)) setOpen(false);
    };
    document.addEventListener('mousedown', onDown);
    return () => document.removeEventListener('mousedown', onDown);
  }, []);
  return (
    <div ref={boxRef} className="relative">
      <button
        type="button"
        onClick={() => setOpen(o => !o)}
        aria-expanded={open}
        aria-haspopup="menu"
        data-testid="report-quick-filter"
        className="h-8 px-2.5 rounded-md text-sm font-medium text-muted hover:text-foreground hover:bg-surface-2 flex items-center gap-1 transition-colors cursor-pointer"
      >
        {t('reportsPage.bar.quickFilters')}
        <ChevronDown className="w-3.5 h-3.5" />
      </button>
      {open && (
        <div role="menu" className="absolute left-0 top-9 z-50 min-w-[200px] rounded-lg border border-border bg-surface shadow-overlay p-1">
          {QUICK_FILTER_FIELDS.map(({ key: k, shortKey }) => {
            const used = usedKeys.has(k.toLowerCase());
            return (
              <button
                key={k}
                type="button"
                role="menuitem"
                disabled={used}
                onClick={() => { setOpen(false); onPick(k); }}
                className="w-full text-left px-2.5 py-1.5 rounded-md text-sm text-foreground hover:bg-surface-2 disabled:opacity-50 disabled:cursor-default flex items-center gap-2 cursor-pointer"
              >
                {used ? <Check className="w-3.5 h-3.5 text-muted shrink-0" /> : <Plus className="w-3.5 h-3.5 text-muted shrink-0" />}
                {t(shortKey)}
              </button>
            );
          })}
        </div>
      )}
    </div>
  );
}

// Single filter row on a grid: [Field][Operator][Value][x]
// Tableau/Power BI/Guardium layout: the same columns align at the same x in every row,
// so the eye scans the operator/value columns vertically.
function FilterRowEditor({
  paramKey,
  value,
  onValueChange,
  onFieldChange,
  onRemove,
  onRun,
  groups,
  groupsLoading,
  fromDate,
  toDate,
  usedKeys,
}: {
  paramKey: string;
  value: string;
  onValueChange: (v: string) => void;
  onFieldChange: (key: string) => void;
  onRemove: () => void;
  onRun: () => void;
  groups: GuardiumGroupInfo[];
  groupsLoading: boolean;
  fromDate?: string;
  toDate?: string;
  usedKeys: Set<string>;
}) {
  const { op, operand } = parseFilterValueUI(value);
  const isGroup = op === 'ingroup' || op === 'notin';
  const { t, locale } = useI18n();
  const groupLabel = (g: GuardiumGroupInfo) => (locale === 'en' && g.name_en ? g.name_en : g.description);

  const wantedTypes = GROUP_TYPES_BY_PARAM[normParamKey(paramKey)];
  // Dynamic sensitive-data groups resolve only on object / affected-table columns; other columns make the server return 400, so do not suggest them.
  const objectLike = ['object', 'objects', 'objectname', 'affectedtables', 'test'].includes(normParamKey(paramKey));
  const groupChoices = useMemo(() => {
    const pool = objectLike ? groups : groups.filter(g => !g.sensitive);
    if (wantedTypes && wantedTypes.length > 0) {
      const wantedLower = wantedTypes.map(wt => wt.toLowerCase());
      const matched = pool.filter(g => wantedLower.includes((g.type || '').toLowerCase()));
      if (matched.length > 0) return matched;
    }
    return pool;
  }, [groups, wantedTypes, objectLike]);

  // Filter bound by "@key" (a report opened from compliance evidence): the picker shows the group name (TR/EN) instead of the raw key; the binding stays on the key.
  const keyBound = operand.startsWith('@') ? groupChoices.find(g => g.key && `@${g.key}` === operand) : undefined;

  return (
    <div className="grid grid-cols-[minmax(150px,220px)_minmax(86px,auto)_minmax(160px,1fr)_26px] gap-1.5 items-center">
      <FieldCombobox value={paramKey} onPick={onFieldChange} usedKeys={usedKeys} mode="inline" />

      <div className="flex items-center gap-0.5 min-w-0">
        <select
          value={op}
          onChange={e => onValueChange(buildFilterValue(e.target.value as FilterOp, op === 'notempty' ? '' : operand))}
          className="min-w-0 h-[30px] bg-surface-2 border border-border rounded-lg px-1.5 text-xs font-semibold text-foreground focus:outline-none focus:border-primary cursor-pointer"
          aria-label={t('reportsPage.filterRow.opTitle')}
        >
          {operatorOptionsFor(paramKey).map(o => (
            <option key={o.value} value={o.value}>{t(o.labelKey)}</option>
          ))}
        </select>
        {op === 'eq' && <InfoHint text={t('reportsPage.filterRow.eqHint')} label={t('reportsPage.filterRow.opTitle')} />}
      </div>

      {op === 'notempty' ? (
        <span className="text-xs text-muted" data-testid="report-filter-notempty">{t('reportsPage.filterText.notEmptyHint')}</span>
      ) : isGroup ? (
        <div className="flex items-center gap-1.5 min-w-0">
          <Folder className="w-3.5 h-3.5 text-warning shrink-0" />
          <select
            value={operand}
            onChange={e => onValueChange(buildFilterValue(op, e.target.value))}
            className="min-w-0 w-full h-[30px] bg-surface-2 border border-border rounded-lg px-2 text-xs font-mono text-foreground focus:outline-none focus:border-primary cursor-pointer"
          >
            <option value="">{groupsLoading ? t('reportsPage.filterRow.groupsLoading') : t('reportsPage.filterRow.groupPlaceholder')}</option>
            {keyBound && (
              <option key={`bound_${keyBound.key}`} value={operand}>
                {groupLabel(keyBound)} ({keyBound.type || t('reportsPage.filterRow.groupTypeFallback')} · {t('reportsPage.filterRow.members', { n: keyBound.member_count ?? '?' })})
              </option>
            )}
            {groupChoices.map(g => (
              <option key={`${g.id}_${g.description}`} value={g.description}>
                {groupLabel(g)} ({g.type || t('reportsPage.filterRow.groupTypeFallback')} · {t('reportsPage.filterRow.members', { n: g.member_count ?? '?' })})
              </option>
            ))}
          </select>
        </div>
      ) : op === 'gte' || op === 'lt' ? (
        // Numeric threshold: no value suggestions (the list covered the "Apply and Run" button, and suggestions are meaningless for a number).
        <input
          type="number"
          inputMode="decimal"
          value={operand}
          onChange={e => onValueChange(buildFilterValue(op, e.target.value))}
          onKeyDown={e => { if (e.key === 'Enter') onRun(); }}
          placeholder={t('reportsPage.filterRow.numberPlaceholder')}
          aria-label={t('reportsPage.filterRow.numberPlaceholder')}
          autoFocus
          className="w-full h-[30px] bg-surface-2 border border-border rounded-lg px-2 text-xs font-mono text-foreground focus:outline-none focus:border-primary"
          data-testid="report-filter-number"
        />
      ) : (
        <ParamValueInputWithSuggest
          paramKey={paramKey}
          value={operand}
          onChange={v => onValueChange(buildFilterValue(op, v))}
          onSubmit={onRun}
          fromDate={fromDate}
          toDate={toDate}
          placeholder={op === 'eq' ? t('reportsPage.filterRow.valuePlaceholderSearch') : t('reportsPage.filterRow.valuePlaceholder')}
        />
      )}

      <button
        type="button"
        onClick={onRemove}
        className="w-[26px] h-[26px] flex items-center justify-center rounded-lg text-muted hover:text-danger hover:bg-danger/10 transition cursor-pointer shrink-0"
        title={t('reportsPage.filterRow.removeTitle')}
      >
        <Trash2 className="w-3.5 h-3.5" />
      </button>

      {op === 'eq' && operand !== '' && !operand.includes('%') && (
        <span
          className="col-start-3 text-2xs text-warning/90 font-medium pl-1"
          title={t('reportsPage.filterRow.exactMatchTitle', { value: `%${operand}%` })}
        >
          {t('reportsPage.filterRow.exactMatchHint', { value: operand.length > 16 ? t('reportsPage.filterRow.valueWord') : operand })}
        </span>
      )}
    </div>
  );
}

// merge: the report's own saved filters are kept and params are added (params win on the same key); otherwise params replace the saved ones.
// preset: '1y' opens the report with the "Last 1 year" range (also legacy win=all links); otherwise from/to become a "Custom" range.
// draft: the report opens as a new-report draft (saving creates a new report; the "describe in natural language" path).
// create: the report is auto-saved to My reports as a new report and opened; the value is a name suggestion (usually the question). The "open in report" path.
export type ReportOpenOverride = { params: GuardiumReportParamItem[]; from: string; to: string; group_by?: string; merge?: boolean; preset?: '1y'; /** Relative range to apply (restore after a reload). */ relPreset?: Exclude<ReportPreset, 'custom'>; draft?: boolean; create?: string; /** Created with AI (the report definition gets source:"ai" + the sentence). */ source?: 'ai'; /** Open the delivery form after saving. */ schedule?: boolean; /** Open the report alert dialog after saving. */ alert?: boolean; /** "Open report" link of a report alert (toex=1): the range runs half-open [from, to) like the alert, so the count matches the alert's. */ toExclusive?: boolean };

/** Dimensions of count mode (server: report_aggregate.go aggDims; the group_by values of question answering). */
const REPORT_GROUP_DIMS = ['user', 'object', 'database', 'server', 'client', 'program', 'operation'] as const;

/**
 * Whether a language model is available for natural-language report creation: the local assistant service answers, or an enabled large-model provider exists
 * (GET /api/v1/analysis/assistant). Asked once when `enabled`; without permission or on error the option is hidden.
 */
function useSemanticReportAvailable(enabled: boolean): boolean {
  const [ok, setOk] = useState(false);
  const asked = useRef(false);
  useEffect(() => {
    if (!enabled || asked.current) return;
    asked.current = true;
    void fetchWithRetry<{ reachable?: boolean; llm?: { active?: boolean } }>('/api/v1/analysis/assistant', { maxRetries: 0, bypassCache: true }).then((r) => {
      setOk(!!(r.ok && r.data && (r.data.reachable || r.data.llm?.active)));
    });
  }, [enabled]);
  return ok;
}

type ReportsConsoleProps = {
  /** "Schedule": moves the visible report and its filters to the Scheduled Deliveries tab. */
  onSchedule?: (p: DeliveryPrefill) => void;
  /** Report requested by "Open report" from the Deliveries tab. */
  openReportName?: string | null;
  /** Filters and time range (RFC 3339) of a report opened from question answering; the template's own when omitted. */
  openReportOverride?: ReportOpenOverride | null;
  onOpenedReport?: () => void;
  /** Reports that have a scheduled delivery (clock icon in the list). */
  scheduledReports?: Set<string>;
  /** "Alert": moves the visible report and its filters to the report alert dialog (Enterprise + admin). */
  onAlert?: (p: AlertPrefill) => void;
  /** Number of report alerts per report (the "N alerts" indicator in the list). */
  alertCounts?: Map<string, number>;
  /** "New report" -> "Describe in natural language" (opens the dialog that turns a question into a report draft). Hidden when there is no model. */
  onSemanticCreate?: () => void;
  /** Alerts and deliveries that use a report (fresh read); without it (Community) editing never asks. */
  loadUsage?: (reportName: string) => Promise<ReportUsage>;
};

function ReportsConsole({ onSchedule, openReportName, openReportOverride, onOpenedReport, scheduledReports, onSemanticCreate, onAlert, alertCounts, loadUsage }: ReportsConsoleProps) {
  const { t, locale } = useI18n();
  const { label: columnLabel } = useColumnLabel();
  const rt = useReportText();
  const { timeZone } = useTimeZone();
  // Running a report is open to everyone; saving/deleting shared report templates (definition, filter, columns) is admin-only,
  // and export needs admin or the 'reports:export' permission (same as the server rule).
  const { canConfigure: canEditTemplates, can } = useConfigAccess();
  const canExport = can('reports:export');
  // A scheduled delivery carries data by e-mail: same permission as export.
  const canSchedule = can('reports:export');
  // Person ticket (Enterprise ai_tickets): opens tickets for the people behind the visible rows (at most 500 rows; the server caps it too).
  // Planning tickets is a write the server refuses to the auditor.
  const { user: ticketUser } = useAuth();
  const ticketsOn = useCapabilities().hasCapability('ai_tickets') && roleMayRead(canonicalRole(ticketUser?.role), DATA_ACTION_ROLES);
  const [ticketScope, setTicketScope] = useState<TicketScope | null>(null);

  // The tab opens on the catalogue (every report in one table); opening a report switches to the report view (runner + result).
  const [consoleView, setConsoleView] = useState<'catalog' | 'report'>('catalog');
  const [catalogLoaded, setCatalogLoaded] = useState(false);
  const [guardiumReports, setGuardiumReports] = useState<GuardiumReportMeta[]>([]);
  const [selectedGuardiumReport, setSelectedGuardiumReport] = useState<GuardiumReportMeta | null>(null);
  const [, setReportsBackendError] = useState<string | null>(null);
  const [guardiumSidebarSearch, setGuardiumSidebarSearch] = useState('');
  // Only reports created with AI.
  const [aiOnly, setAiOnly] = useState(false);

  const [sidebarWidth, setSidebarWidth] = useState(320);
  const [isResizingSidebar, setIsResizingSidebar] = useState(false);

  const [guardiumTimePreset, setGuardiumTimePreset] = useState<ReportPreset>('24h');
  const [guardiumFromDate, setGuardiumFromDate] = useState(() => {
    const d = new Date();
    d.setHours(d.getHours() - 24);
    return toLocalDatetimeInput(d);
  });
  const [guardiumToDate, setGuardiumToDate] = useState(() => toLocalDatetimeInput(new Date()));
  // Initial values are produced before the product time zone setting arrives (with the default zone). When the setting arrives or changes, the
  // wall-clock values in the pickers are converted to the new zone so they show the same instant; otherwise a "custom" range would be queried shifted by the zone difference.
  const pickerZoneRef = useRef(timeZone);
  useEffect(() => {
    const prev = pickerZoneRef.current;
    if (prev === timeZone) return;
    pickerZoneRef.current = timeZone;
    const shift = (v: string) => {
      const d = fromZonedInput(v, prev);
      return d ? toZonedInput(d, timeZone, v.length > 16) : v;
    };
    setGuardiumFromDate(shift);
    setGuardiumToDate(shift);
  }, [timeZone]);
  const [guardiumFetchSize, setGuardiumFetchSize] = useState(250);
  // "Only full SQL" is a VIEW toggle: while on, every run adds the server's `sql_query` not-empty filter (rows, count, paging, sort and export all follow). It is not part of
  // guardiumExtraParams, so it never marks the report as changed and Save/Save as/Schedule/Alert never store it; it lives in the URL (fsql=1) so reload and sharing keep it.
  const [fullSQLOnly, setFullSQLOnlyState] = useState(() => readFullSqlUrl());
  const fullSQLOnlyRef = useRef(fullSQLOnly);
  const sqlUrlPending = useRef(true);
  const setFullSQLOnly = (on: boolean) => { fullSQLOnlyRef.current = on; setFullSQLOnlyState(on); writeFullSqlUrl(on); };
  // Count mode: '' is the row list; with a dimension, rows are grouped by it and counted (event count instead of the time column). It is read
  // at run time, so it is also kept in a ref (selection and run happen in the same event).
  const [reportGroupBy, setReportGroupByState] = useState('');
  const reportGroupByRef = useRef('');
  const setReportGroupBy = (v: string) => { reportGroupByRef.current = v; setReportGroupByState(v); };
  const [guardiumPageIndex, setGuardiumPageIndex] = useState(0);
  const [guardiumSorting, setGuardiumSorting] = useState<SortingState>([]);
  const [guardiumExtraParams, setGuardiumExtraParams] = useState<GuardiumReportParamItem[]>([]);
  // Global search: searches SQL, user, object, client IP and database name.
  const [guardiumSearch, setGuardiumSearch] = useState('');
  // Search text and filters of the run whose rows are on screen: what the cells mark (never the box content before it is run).
  const [appliedView, setAppliedView] = useState<{ search: string; params: Record<string, unknown> }>({ search: '', params: {} });
  const resultHighlight = useMemo(() => buildHighlight(appliedView.search, appliedView.params, toCleanColumnKey), [appliedView]);
  const guardiumSearchRef = useRef('');
  // End of the range opened from a report alert link (toex=1), as an instant (ms): while the picker end shows this instant, the request (and export) carries to_exclusive.
  // The instant is kept, not text: when the time zone setting arrives later the picker text is rewritten, and comparing text would silently turn the half-open
  // range into a closed one and count the event on the boundary extra.
  const exclusiveToRef = useRef(NaN);
  // When the search term looks like an identifier (session id, record id, IP, user:), the box shows how it is searched.
  const searchKind = parseReportSearch(guardiumSearch).kind;
  const searchKindLabel = searchKind && searchKind !== 'text' ? t(`reportsPage.bar.searchAs.${searchKind}`) : '';
  // Filter chip being edited and the template menu
  const [editingFilterIdx, setEditingFilterIdx] = useState<number | null>(null);
  const [templateMenuOpen, setTemplateMenuOpen] = useState(false);
  const templateMenuRef = useRef<HTMLDivElement>(null);
  const filterEditorRef = useRef<HTMLDivElement>(null);
  // View at template load time, for the "has changes" indicator. Columns count only if the user reordered them: the column names the server
  // returns do not match the template keys one to one, and including them would show "unsaved" as soon as a report opens.
  const [templateSnapshot, setTemplateSnapshot] = useState('');
  const [columnsTouched, setColumnsTouched] = useState(false);
  // "New" -> "Start from an existing report": the chosen report opens as a draft; saving creates a new report.
  const [newChooserOpen, setNewChooserOpen] = useState(false);
  const [newBase, setNewBase] = useState('');
  const [draftFrom, setDraftFrom] = useState<string | null>(null);
  // Natural-language report creation is offered only when a language model exists (the local assistant service answers or an enabled large-model provider exists).
  // The status is asked up front when the page opens: when asked on opening the dialog, the option appeared ~0.5 s later and shifted the layout.
  const semanticAvailable = useSemanticReportAvailable(!!onSemanticCreate);
  // The report list (left column) is collapsible. It is pinned by default: it stays open when a report is selected; once unpinned, selecting a report
  // shrinks it to a thin rail and leaves room for the report. The report can also be changed from the "Change report" picker in the header.
  // Both preferences are remembered in the browser; on narrow screens (phones) the list does not collapse.
  const [listCollapsed, setListCollapsed] = useState(true);
  const [listPinned, setListPinned] = useState(true);
  useEffect(() => {
    try {
      setListCollapsed(window.localStorage.getItem(LIST_COLLAPSED_KEY) !== '0');
      setListPinned(window.localStorage.getItem(LIST_PINNED_KEY) !== '0');
    } catch {
      /* persistence is best effort */
    }
  }, []);
  const persistFlag = (key: string, v: boolean) => {
    try {
      window.localStorage.setItem(key, v ? '1' : '0');
    } catch {
      /* persistence is best effort */
    }
  };
  const collapseList = (v: boolean) => { setListCollapsed(v); persistFlag(LIST_COLLAPSED_KEY, v); };
  const pinList = (v: boolean) => { setListPinned(v); persistFlag(LIST_PINNED_KEY, v); if (v) collapseList(false); };
  const [switcherOpen, setSwitcherOpen] = useState(false);
  const [switcherQuery, setSwitcherQuery] = useState('');
  const switcherRef = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (!switcherOpen) return;
    const onDown = (e: MouseEvent) => { if (switcherRef.current && !switcherRef.current.contains(e.target as Node)) setSwitcherOpen(false); };
    const onKey = (e: KeyboardEvent) => { if (e.key === 'Escape') setSwitcherOpen(false); };
    document.addEventListener('mousedown', onDown);
    document.addEventListener('keydown', onKey);
    return () => { document.removeEventListener('mousedown', onDown); document.removeEventListener('keydown', onKey); };
  }, [switcherOpen]);
  const [collapsedGroups, setCollapsedGroups] = useState<Record<string, boolean>>({});
  useEffect(() => setCollapsedGroups(readCollapsed()), []);
  // When a report is selected elsewhere (link, after "New", search), its closed group opens once so the selected report is visible in the list; the
  // selection on first open does not reopen a group the user closed.
  const prevSelectedReport = useRef<string | null>(null);
  useEffect(() => {
    const name = selectedGuardiumReport?.report_name || null;
    const prev = prevSelectedReport.current;
    prevSelectedReport.current = name;
    if (!name || prev === null || prev === name || !selectedGuardiumReport) return;
    const key = reportGroupKey(selectedGuardiumReport);
    setCollapsedGroups((cur) => (cur[key] ? { ...cur, [key]: false } : cur));
  }, [selectedGuardiumReport?.report_name]);
  const toggleGroup = (key: string) =>
    setCollapsedGroups((prev) => {
      const next = { ...prev, [key]: !prev[key] };
      try {
        window.localStorage.setItem(COLLAPSED_KEY, JSON.stringify(next));
      } catch {
        /* persistence is best effort */
      }
      return next;
    });

  const [savingReportFilters, setSavingReportFilters] = useState<boolean>(false);
  const [isSaveAsOpen, setIsSaveAsOpen] = useState<boolean>(false);
  const [saveAsName, setSaveAsName] = useState<string>('');
  const [saveAsDesc, setSaveAsDesc] = useState<string>('');
  const [saveAsSaving, setSaveAsSaving] = useState<boolean>(false);

  // Filter panel group catalogue (Guardium groups, for the "in group" operator)
  const [filterGroups, setFilterGroups] = useState<GuardiumGroupInfo[]>([]);
  const [filterGroupsLoading, setFilterGroupsLoading] = useState(false);
  // Value of a filter bound by "@key" -> the group name (TR/EN); null when the group is not found (the raw value is shown).
  const boundGroupName = (operand: string): string | null => {
    const g = operand.startsWith('@') ? filterGroups.find(x => x.key && `@${x.key}` === operand) : undefined;
    return g ? (locale === 'en' && g.name_en ? g.name_en : g.description) : null;
  };

  const [showFilterSection, setShowFilterSection] = useState(false);
  const [showCustomDatePopover, setShowCustomDatePopover] = useState(false);
  // Draft of the custom range dialog: entered dates are not applied to the report until "Apply". Clicking outside the dialog by accident does not close it
  // (dates used to vanish); Esc closes it but keeps the draft (same dates on reopening), X cancels (draft discarded).
  const [customDraft, setCustomDraft] = useState<{ from: string; to: string } | null>(null);
  const openCustomDatePopover = (from: string, to: string) => {
    setCustomDraft((d) => d ?? { from, to });
    setShowCustomDatePopover(true);
  };
  const datePopoverRef = useRef<HTMLDivElement>(null);
  // Opening the custom range moves the focus to its first field (keyboard users land inside the popover); closing it gives the focus
  // back to the control that opened it when the focus would otherwise drop to the page.
  useEffect(() => {
    if (!showCustomDatePopover) return undefined;
    const opener = document.activeElement instanceof HTMLElement && document.activeElement !== document.body ? document.activeElement : null;
    const raf = requestAnimationFrame(() => datePopoverRef.current?.querySelector<HTMLInputElement>('[data-testid="reports-custom-from"]')?.focus());
    return () => {
      cancelAnimationFrame(raf);
      const active = document.activeElement;
      if (opener?.isConnected && (!active || active === document.body || !active.isConnected)) opener.focus();
    };
  }, [showCustomDatePopover]);
  const reportContextMenuRef = useRef<HTMLDivElement>(null);
  // The "..." menu in the template list header (rarely used actions).
  const listMenuRef = useRef<HTMLDivElement>(null);
  const [listMenuOpen, setListMenuOpen] = useState(false);
  // The "..." menu was clipped by the list pane's overflow-hidden (its text showed half cut off on the left): the menu opens at a fixed screen position,
  // below the button and inside the pane.
  const [listMenuPos, setListMenuPos] = useState<{ top: number; left: number } | null>(null);

  // Fetch the groups once when the panel first opens.
  useEffect(() => {
    const keyBoundChip = guardiumExtraParams.some(p => parseFilterValueUI(p.value).operand.startsWith('@'));
    if (!(showFilterSection || editingFilterIdx !== null || keyBoundChip) || filterGroups.length > 0 || filterGroupsLoading) return;
    setFilterGroupsLoading(true);
    // Guardium type groups + sensitive-data groups (Assurance Center -> Groups; used with "in group" on the object filter).
    const guardium = fetch('/api/v1/guardium/groups?page_size=500')
      .then(r => (r.ok ? r.json() : { groups: [] }))
      .then(d => (Array.isArray(d.groups) ? (d.groups as GuardiumGroupInfo[]) : []))
      .catch(() => [] as GuardiumGroupInfo[]);
    const sensitive = fetch('/api/v1/assurance/groups')
      .then(r => (r.ok ? r.json() : { groups: [] }))
      .then(d =>
        (Array.isArray(d.groups) ? d.groups : []).map((g: { id: number; key?: string; name: string; name_en?: string; members: number }) => ({ id: g.id, key: g.key, name_en: g.name_en, description: g.name, type: 'OBJECTS', member_count: g.members, sensitive: true }) as GuardiumGroupInfo),
      )
      .catch(() => [] as GuardiumGroupInfo[]);
    Promise.all([sensitive, guardium])
      .then(([a, b]) => setFilterGroups([...a, ...b]))
      .finally(() => setFilterGroupsLoading(false));
  }, [showFilterSection, editingFilterIdx, guardiumExtraParams]);

  // Chip editor and template menu: close on outside click.
  useEffect(() => {
    const onDown = (e: MouseEvent) => {
      const target = e.target as Node;
      // A click on an element that this same click removed from the DOM (e.g. the field chosen in the "Add filter" list) does not count as outside: React opens
      // the editor in the same event and this listener runs afterwards, which closed the just-opened editor immediately.
      if (!target.isConnected) return;
      if (templateMenuRef.current && !templateMenuRef.current.contains(target)) setTemplateMenuOpen(false);
      // The time range control is part of the filter editor: when the range changes
      // the editor stays open and suggestions are searched again for the new range.
      const insideKeepZone = target instanceof Element && !!target.closest('[data-keep-filter-editor]');
      if (filterEditorRef.current && !filterEditorRef.current.contains(target) && !insideKeepZone) setEditingFilterIdx(null);
    };
    document.addEventListener('mousedown', onDown);
    return () => document.removeEventListener('mousedown', onDown);
  }, []);

  const [inlineReportConfig, setInlineReportConfig] = useState<{
    isOpen: boolean;
    isEditing: boolean;
    reportName: string;
    reportDesc: string;
    columns: string[];
    timeRange: string;
    originalName?: string;
    nameLocked?: boolean;
  }>({
    isOpen: false,
    isEditing: false,
    reportName: '',
    reportDesc: '',
    columns: [],
    timeRange: '24h',
    originalName: '',
  });

  const [reportContextMenu, setReportContextMenu] = useState<{
    x: number;
    y: number;
    report: GuardiumReportMeta;
  } | null>(null);

  const [reportToDelete, setReportToDelete] = useState<GuardiumReportMeta | null>(null);
  const [isDeletingReport, setIsDeletingReport] = useState(false);

  const [guardiumResults, setGuardiumResults] = useState<Record<string, unknown>[]>([]);
  const [guardiumColumns, setGuardiumColumns] = useState<string[]>([]);
  const fullSQLColumn = useMemo(() => guardiumColumns.find((column) => toCleanColumnKey(column) === 'sql_query'), [guardiumColumns]);
  // free: the toggle controls the filter; locked: the report already has the same not-empty filter (toggle shows on, the chip removes it); hidden: another sql_query filter is set.
  const sqlToggle = fullSqlState(guardiumExtraParams);
  const [guardiumTotalCount, setGuardiumTotalCount] = useState<number | null>(null);
  const [guardiumTotalCountExact, setGuardiumTotalCountExact] = useState(true);
  const [guardiumHasMore, setGuardiumHasMore] = useState(false);
  const [guardiumCounting, setGuardiumCounting] = useState(false);
  const [guardiumCountError, setGuardiumCountError] = useState<string | null>(null);
  const activeCountKeyRef = useRef('');
  const activeCountPayloadRef = useRef<Record<string, unknown> | null>(null);
  const reportRequestVersionRef = useRef(0);
  // Abort controllers for the running report query and the total-count loop. The backend cuts the
  // ClickHouse query itself when the client disconnects (r.Context()), so abort() stops the DB side too.
  const reportAbortRef = useRef<AbortController | null>(null);
  const countAbortRef = useRef<AbortController | null>(null);
  // If the page is closed/unmounted, in-flight queries must not keep running for nothing.
  useEffect(() => () => {
    reportAbortRef.current?.abort();
    countAbortRef.current?.abort();
  }, []);
  const countCacheRef = useRef(new Map<string, { total: number; at: number; exact: boolean; source?: ReportSource | null }>());
  // Source of the page response and of the final count response (where the rows came from: live table or archive).
  const [guardiumSource, setGuardiumSource] = useState<ReportSource | null>(null);
  const [guardiumCountSource, setGuardiumCountSource] = useState<ReportSource | null>(null);
  const [guardiumLoading, setGuardiumLoading] = useState(false);
  // When the last run finished: an explicit refresh visibly ran on screen even if the result is identical.
  const [guardiumDurationMs, setGuardiumDurationMs] = useState<number | null>(null);
  // Badge shown when part of the result was read from locked cold storage because it is older than the hot window (optional cold_source: true in the response).
  const [guardiumColdSource, setGuardiumColdSource] = useState(false);
  const [guardiumRequestPending, setGuardiumRequestPending] = useState(false);
  const [guardiumElapsedSeconds, setGuardiumElapsedSeconds] = useState(0);
  const [, setGuardiumResponseMs] = useState<number | null>(null);
  const reportStartedAtRef = useRef<number | null>(null);

  useEffect(() => {
    if (!guardiumRequestPending) return;
    const timer = window.setInterval(() => {
      if (reportStartedAtRef.current !== null) {
        setGuardiumElapsedSeconds(Math.floor((performance.now() - reportStartedAtRef.current) / 1000));
      }
    }, 1000);
    return () => window.clearInterval(timer);
  }, [guardiumRequestPending]);
  const [guardiumNotice, setGuardiumNotice] = useState<{ type: 'error' | 'success' | 'info' | 'warning'; text: string; empty?: boolean } | null>(null);

  const startResizingSidebar = useCallback((e: React.MouseEvent) => {
    e.preventDefault();
    setIsResizingSidebar(true);
  }, []);

  useEffect(() => {
    const handleMouseMove = (e: MouseEvent) => {
      if (!isResizingSidebar) return;
      const newWidth = Math.max(220, Math.min(600, e.clientX));
      setSidebarWidth(newWidth);
    };

    const handleMouseUp = () => {
      setIsResizingSidebar(false);
    };

    if (isResizingSidebar) {
      window.addEventListener('mousemove', handleMouseMove);
      window.addEventListener('mouseup', handleMouseUp);
    }
    return () => {
      window.removeEventListener('mousemove', handleMouseMove);
      window.removeEventListener('mouseup', handleMouseUp);
    };
  }, [isResizingSidebar]);

  // While the custom range dialog is open Esc closes it; draft dates are kept (same dates on reopening).
  useEffect(() => {
    if (!showCustomDatePopover) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') { setShowCustomDatePopover(false); }
    };
    document.addEventListener('keydown', onKey);
    return () => document.removeEventListener('keydown', onKey);
  }, [showCustomDatePopover]);

  useEffect(() => {
    const handleClickOutside = (e: MouseEvent) => {
      // The custom range dialog does not close on outside click (only X / Esc / Apply) so entered dates are not lost.
      if (reportContextMenuRef.current && !reportContextMenuRef.current.contains(e.target as Node)) {
        setReportContextMenu(null);
      }
      if (listMenuRef.current && !listMenuRef.current.contains(e.target as Node)) {
        setListMenuOpen(false);
      }
    };
    document.addEventListener('mousedown', handleClickOutside);
    return () => document.removeEventListener('mousedown', handleClickOutside);
  }, []);

  const handleGuardiumPreset = (preset: ReportPreset) => {
    setGuardiumTimePreset(preset);
    const now = new Date();
    const toExact = toLocalDatetimeSeconds(now);
    setGuardiumToDate(toExact);

    let fDate = '';
    if (preset in RELATIVE_SPAN_MS) {
      fDate = toLocalDatetimeSeconds(new Date(now.getTime() - RELATIVE_SPAN_MS[preset]));
    } else if (preset === 'custom') {
      openCustomDatePopover(guardiumFromDate, toExact);
      return;
    }
    setGuardiumFromDate(fDate);
    if (selectedGuardiumReport) {
      executeGuardiumReport(1, selectedGuardiumReport, guardiumExtraParams, fDate, toExact, undefined, undefined, true);
    }
  };

  const applyTimePreset = handleGuardiumPreset;

  // The backend writes this Turkish phrase into custom reports that have no description;
  // the UI maps it to its own key on match so it reads consistently in both languages.
  const templateDesc = (rep?: GuardiumReportMeta | null) => {
    const desc = rt.description(rep);
    if (!desc) return desc;
    const m = desc.match(/^Kullanıcı tanımlı özel rapor \((\d+) seçili kolon\)\.$/);
    if (m) return t('reportsPage.templates.customDesc', { n: Number(m[1]) });
    return desc;
  };

  // Old report names (reports merged into one in 2.0.140) -> the name that now holds them; old deep links (?open=<old name>) and ?report= still open.
  const reportAliasesRef = useRef<Record<string, string>>({});
  const resolveReportAlias = (name: string): string => reportAliasesRef.current[name] ?? name;

  const applyReportsData = (data: { reports?: GuardiumReportMeta[]; aliases?: Record<string, string> } | null | undefined) => {
    if (!data) return;
    reportAliasesRef.current = data.aliases && typeof data.aliases === 'object' ? data.aliases : {};
    const reps: GuardiumReportMeta[] = Array.isArray(data.reports) ? data.reports : [];
    const qubeReps = reps.filter(
      r => r.is_qubesight || r.report_name.toLowerCase().startsWith('qubesight') || r.category === 'Özel Raporlar'
    );
    setGuardiumReports(qubeReps);
  };

  // The template catalog is a small PostgreSQL query. Read its current state
  // directly so additions/deletions on another session are visible immediately.
  const fetchGuardiumReports = async (_forceSync = false) => {
    try {
      const result = await fetchWithRetry<{ reports: GuardiumReportMeta[]; aliases?: Record<string, string> }>('/api/v1/system/reports/catalog', {
        useCache: false,
        maxRetries: 0,
      });
      if (!result.ok || !result.data) throw new Error(apiErrorText(result.error) || `HTTP ${result.status}`);
      applyReportsData(result.data);
      setReportsBackendError(null);
    } catch (e: unknown) {
      setReportsBackendError(errorMessage(e) || t('reportsPage.msg.backendConnError'));
    } finally {
      setCatalogLoaded(true);
    }
  };

  useEffect(() => {
    fetchGuardiumReports();
  }, []);

  // When a report is clicked: load its columns and auto-execute
  const selectGuardiumReport = (gr: GuardiumReportMeta, ov?: ReportOpenOverride | null) => {
    setInlineReportConfig(prev => ({ ...prev, isOpen: false }));
    // Switching to another report closes the "saved, rename it" strip (shown only on first open of a newly saved report).
    setAutoCreated(null);

    linkRef.current = null;
    setSelectedGuardiumReport(gr);
    setConsoleView('report');
    setGuardiumResults([]);
    setGuardiumTotalCount(null);
    setGuardiumTotalCountExact(false);
    setGuardiumSource(null);
    setGuardiumCountSource(null);
    setGuardiumHasMore(false);
    setGuardiumCounting(false);
    setGuardiumCountError(null);
    setGuardiumDurationMs(null);
    setGuardiumNotice(null);
    setGuardiumSorting([]);
    // The first report opened from a link keeps ?fsql=1; opening another report starts with the toggle off.
    const keepSql = sqlUrlPending.current && readFullSqlUrl();
    sqlUrlPending.current = false;
    setFullSQLOnly(keepSql);

    const initialCols = getReportDefaultColumns(gr);
    setGuardiumColumns(initialCols);

    const saved = ov ? (Array.isArray(ov.params) ? ov.params : []) : Array.isArray(gr.saved_params) ? gr.saved_params : [];
    const params = saved.filter(p => p.key !== 'search' && p.key !== 'group_by');
    // The "top ..." answer of question answering opens the report in count mode on the same dimension; summary reports have no mode.
    // A saved view carries the mode in the "group_by" parameter.
    const wantGroup = ov ? ov.group_by : saved.find(p => p.key === 'group_by')?.value;
    const groupBy = !gr.summary && wantGroup && (REPORT_GROUP_DIMS as readonly string[]).includes(wantGroup) ? wantGroup : '';
    setReportGroupBy(groupBy);
    const searchText = saved.find(p => p.key === 'search')?.value ?? '';
    setGuardiumExtraParams(params);
    setGuardiumSearch(searchText);
    guardiumSearchRef.current = searchText;
    setEditingFilterIdx(null);

    // The time range and sort stored in the template are applied.
    const tplPreset = normalizeReportPreset(gr.time_range) ?? (guardiumTimePreset === 'custom' ? '24h' : guardiumTimePreset);
    // For a report saved from the assistant ("open in report", create), when the window matches a preset (e.g. "last 7 days") that preset is selected: the
    // saved report then opens with the same relative range later (a custom range is not stored).
    const preset: ReportPreset = ov ? (ov.preset === '1y' ? '1y' : ov.relPreset ?? (ov.create !== undefined ? relativePresetFor(ov.from, ov.to) : null) ?? 'custom') : tplPreset;
    const now = new Date();
    const spans: Record<string, number> = { '1h': 3600e3, '24h': 86400e3, '7d': 7 * 86400e3, '30d': 30 * 86400e3, '1y': 365 * 86400e3 };
    // The range from question answering has second precision: the first/last event the summary knew about must not fall on the boundary.
    const fromStr = ov && preset === 'custom' ? toLocalDatetimeSeconds(new Date(ov.from)) : toLocalDatetimeInput(new Date(now.getTime() - spans[preset as keyof typeof spans]));
    const toStr = ov && preset === 'custom' ? toLocalDatetimeSeconds(new Date(ov.to)) : toLocalDatetimeInput(now);
    setGuardiumTimePreset(preset);
    setGuardiumFromDate(fromStr);
    setGuardiumToDate(toStr);
    const sorting: SortingState = gr.sort_column && gr.sort_column !== 'time'
      ? [{ id: gr.sort_column, desc: (gr.sort_order || 'DESC').toUpperCase() !== 'ASC' }]
      : [];
    setGuardiumSorting(sorting);
    setTemplateSnapshot(snapshotOf(params, searchText, preset, sorting, groupBy));
    // The alert link's half-open range applies only while this end value stays: when the user changes the range it reverts to the usual (closed) range.
    exclusiveToRef.current = ov?.toExclusive && preset === 'custom' ? fromZonedInput(toStr, getActiveTimeZone())?.getTime() ?? NaN : NaN;
    setColumnsTouched(false);
    setDraftFrom(prev => (prev && prev === gr.report_name ? prev : null));

    executeGuardiumReport(1, gr, params, fromStr, toStr, undefined, sorting);
  };

  // An open report that disappeared from the catalogue (deleted in another session) returns the tab to the catalogue view.
  useEffect(() => {
    if (guardiumReports.length === 0 || !selectedGuardiumReport) return;
    const selectedExists = guardiumReports.some(
      report => report.report_name.toLowerCase() === selectedGuardiumReport.report_name.toLowerCase()
    );
    if (selectedExists) return;
    setSelectedGuardiumReport(null);
    setConsoleView('catalog');
  }, [guardiumReports, selectedGuardiumReport?.report_name]);

  const filteredGuardiumReports = useMemo(() => {
    const base = aiOnly ? guardiumReports.filter(r => r.source === 'ai') : guardiumReports;
    if (!guardiumSidebarSearch.trim()) return base;
    const q = guardiumSidebarSearch.toLowerCase();
    return base.filter(r =>
      r.report_name.toLowerCase().includes(q) ||
      rt.name(r).toLowerCase().includes(q) ||
      (r.description && r.description.toLowerCase().includes(q)) ||
      (rt.description(r) || '').toLowerCase().includes(q) ||
      (r.category && r.category.toLowerCase().includes(q)) ||
      (rt.category(r) || '').toLowerCase().includes(q)
    );
  }, [guardiumReports, guardiumSidebarSearch, rt, aiOnly]);

  const reportGroups = useMemo(() => {
    const map = new Map<string, GuardiumReportMeta[]>();
    for (const r of filteredGuardiumReports) {
      const key = reportGroupKey(r);
      if (!map.has(key)) map.set(key, []);
      map.get(key)!.push(r);
    }
    const rank = (k: string) => (k === GROUP_MINE ? 0 : k === GROUP_GENERAL ? 1 : 2);
    return [...map.entries()].sort((a, b) => rank(a[0]) - rank(b[0]));
  }, [filteredGuardiumReports]);

  // "Change report" picker: all reports, with its own search (independent of the list search), same groups.
  const switcherGroups = useMemo(() => {
    const q = switcherQuery.trim().toLocaleLowerCase();
    const map = new Map<string, GuardiumReportMeta[]>();
    for (const r of guardiumReports) {
      if (q && !`${rt.name(r)} ${r.report_name} ${templateDesc(r)}`.toLocaleLowerCase().includes(q)) continue;
      const key = reportGroupKey(r);
      if (!map.has(key)) map.set(key, []);
      map.get(key)!.push(r);
    }
    const rank = (k: string) => (k === GROUP_MINE ? 0 : k === GROUP_GENERAL ? 1 : 2);
    return [...map.entries()].sort((a, b) => rank(a[0]) - rank(b[0]));
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [guardiumReports, switcherQuery]);

  // The group key is the Turkish category (the collapsed state is tied to it); the heading is shown per language.
  // Template categories arrive as "Framework <middle dot> Area" (e.g. Audit / SQL Activity); every audit category shares the framework, so the
  // label is the area alone.
  const groupLabel = (groupKey: string, list: GuardiumReportMeta[]) => {
    if (groupKey === GROUP_MINE) return t('reportsPage.sidebar.groupMine');
    if (groupKey === GROUP_GENERAL) return t('reportsPage.sidebar.groupGeneral');
    const full = rt.category(list[0]) || groupKey;
    return full.split(' · ').pop() || full;
  };
  const catalogGroups = useMemo<CatalogGroup<GuardiumReportMeta>[]>(() => {
    const map = new Map<string, GuardiumReportMeta[]>();
    for (const r of guardiumReports) {
      const key = reportGroupKey(r);
      if (!map.has(key)) map.set(key, []);
      map.get(key)!.push(r);
    }
    const rank = (k: string) => (k === GROUP_MINE ? 0 : k === GROUP_GENERAL ? 1 : 2);
    return [...map.entries()]
      .sort((a, b) => rank(a[0]) - rank(b[0]))
      .map(([key, reports]) => ({ key, label: groupLabel(key, reports), mine: key === GROUP_MINE, reports }));
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [guardiumReports, rt]);

  const addCustomParam = (keyName: string, defaultVal = '') => {
    const cleanKey = keyName.trim();
    if (!cleanKey) return;
    if (guardiumExtraParams.some(p => p.key.toLowerCase() === cleanKey.toLowerCase())) {
      setShowFilterSection(true);
      return;
    }
    setGuardiumExtraParams(prev => [...prev, { key: cleanKey, value: defaultVal }]);
    setShowFilterSection(true);
  };

  const updateGuardiumParam = (index: number, key: string, value: string) => {
    setGuardiumExtraParams(prev => {
      const next = [...prev];
      if (next[index]) next[index] = { key, value };
      return next;
    });
  };

  // Changes the row's filter field in place: the operator is kept and the value is reset
  // (values are column-specific, so the old value is not carried over).
  const changeGuardiumParamField = (index: number, newKey: string) => {
    setGuardiumExtraParams(prev => {
      const next = [...prev];
      const row = next[index];
      if (!row) return prev;
      const { op } = parseFilterValueUI(row.value);
      next[index] = { key: newKey, value: buildFilterValue(op, '') };
      return next;
    });
  };

  const removeGuardiumParam = (index: number) => {
    const next = guardiumExtraParams.filter((_, i) => i !== index);
    setGuardiumExtraParams(next);
    if (selectedGuardiumReport) {
      executeGuardiumReport(1, selectedGuardiumReport, next);
    }
  };

  const loadReportTotal = async (key: string, payload: Record<string, unknown>) => {
    // The count loop is cancellable like the main run: after Stop or leaving the page, consecutive count requests
    // must not keep ClickHouse busy.
    const countController = new AbortController();
    countAbortRef.current?.abort();
    countAbortRef.current = countController;
    const cached = countCacheRef.current.get(key);
    if (cached?.exact && Date.now() - cached.at < 30000) {
      if (activeCountKeyRef.current === key) {
        setGuardiumTotalCount(cached.total);
        setGuardiumTotalCountExact(true);
        setGuardiumCountSource(cached.source ?? null);
        setGuardiumCounting(false);
      }
      return;
    }
    if (activeCountKeyRef.current === key) {
      setGuardiumCounting(true);
      setGuardiumCountError(null);
    }
    try {
      // Counting continues while you stay on the page (and the filter does not change); only a definite error
      // reported by the server or consecutive polling failures stop it.
      let transientFailures = 0;
      for (let attempt = 0; ; attempt++) {
        if (activeCountKeyRef.current !== key) return;
        if (countController.signal.aborted) return;
        const res = await fetchWithRetry<any>('/api/v1/guardium/reports/execute', {
          method: 'POST', timeoutMs: 30000, maxRetries: 0, signal: countController.signal,
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ ...payload, count_only: true, index_from: 1, fetch_size: 1 }),
        });
        if (!res.ok) {
          if (countController.signal.aborted) return;
          // On a failed response the body is in res.error (data is null). A definite server rejection (4xx, except 429) is reported
          // immediately; transient conditions such as network/timeout, 429 and 5xx are retried a few more times.
          if (isDefiniteFailure(res.status) || ++transientFailures > 6) {
            throw new Error(apiErrorText(res.error) || t('reportsPage.msg.countFailed'));
          }
          await new Promise(resolve => setTimeout(resolve, 3000));
          continue;
        }
        transientFailures = 0;
        if (res.data?.total_count_exact === true && typeof res.data.total_count === 'number') {
          if (countCacheRef.current.size > 100) countCacheRef.current.clear();
          const countSource = readReportSource(res.data.source);
          countCacheRef.current.set(key, { total: res.data.total_count, at: Date.now(), exact: true, source: countSource });
          if (activeCountKeyRef.current === key) {
            setGuardiumTotalCount(res.data.total_count);
            setGuardiumTotalCountExact(true);
            setGuardiumCountSource(countSource);
          }
          return;
        }
        if (res.data?.count_pending !== true) throw new Error(t('reportsPage.msg.countFailed'));
        if (typeof res.data.total_count === 'number') {
          countCacheRef.current.set(key, { total: res.data.total_count, at: Date.now(), exact: false });
          if (activeCountKeyRef.current === key) {
            setGuardiumTotalCount(res.data.total_count);
            setGuardiumTotalCountExact(false);
          }
        }
        await new Promise(resolve => setTimeout(resolve, attempt < 30 ? 2000 : 5000));
      }
    } catch (error: unknown) {
      if (countController.signal.aborted || isAbortError(error)) return;
      if (activeCountKeyRef.current === key) {
        setGuardiumCountError(errorMessage(error));
      }
    } finally {
      if (activeCountKeyRef.current === key && countAbortRef.current === countController) setGuardiumCounting(false);
    }
  };

  // forceFresh: explicit run/refresh action; skips the local result and count caches (a stale result appearing instantly would look like "nothing ran").
  const executeGuardiumReport = async (
    targetPage = 1,
    activeReport?: GuardiumReportMeta | null,
    overrideParams?: GuardiumReportParamItem[],
    overrideFrom?: string,
    overrideTo?: string,
    overridePageSize?: number,
    overrideSorting?: SortingState,
    forceFresh = false
  ) => {
    const rep = activeReport !== undefined ? activeReport : selectedGuardiumReport;
    if (!rep) return;
    const requestVersion = ++reportRequestVersionRef.current;
    // Cancel the previous run's pending request; the new version owns its own lifecycle
    // (Stop button and page leave included).
    reportAbortRef.current?.abort();
    const execController = new AbortController();
    reportAbortRef.current = execController;
    const startedAt = performance.now();
    reportStartedAtRef.current = startedAt;
    setGuardiumElapsedSeconds(0);
    setGuardiumResponseMs(null);
    setGuardiumRequestPending(true);
    setGuardiumDurationMs(null);

    setGuardiumLoading(true);
    setGuardiumNotice(null);
    setGuardiumColdSource(false);
    setGuardiumSource(null);
    setGuardiumCountSource(null);

    const fetchSize = overridePageSize !== undefined ? overridePageSize : (Number(guardiumFetchSize) || 250);
    const effectiveParams = overrideParams !== undefined ? overrideParams : guardiumExtraParams;
    const fDate = overrideFrom || guardiumFromDate;
    const tDate = overrideTo || guardiumToDate;
    const toExclusive = isZonedInstant(tDate, getActiveTimeZone(), exclusiveToRef.current);
    const pageNum = Math.max(1, targetPage);
    const indexFrom = (pageNum - 1) * fetchSize + 1;

    const effSorting = overrideSorting !== undefined ? overrideSorting : guardiumSorting;
    let sortCol = 'time';
    let sortDir: 'ASC' | 'DESC' = 'DESC';
    if (effSorting.length > 0) {
      sortCol = effSorting[0].id;
      sortDir = effSorting[0].desc ? 'DESC' : 'ASC';
    }

    let appliedFromCache = false;
    try {
      const paramsObj: Record<string, any> = {};
      effectiveParams.forEach(p => {
        if (p.key.trim()) {
          // Rows with no value entered are not part of the filter (the backend skips empty ones too).
          if (parseFilterValueUI(p.value).operand === '') return;
          paramsObj[p.key.trim()] = p.value;
        }
      });
      // View toggle: the same stored "not empty" filter the default reports use, unless the report already filters sql_query itself.
      if (fullSqlApplies(fullSQLOnlyRef.current, rep.summary, getReportDefaultColumns(rep), paramsObj)) paramsObj.sql_query = NOT_EMPTY_DEFAULT;

      // Execute cache: the same report+date+parameter+page combination requested again within 30 s
      // (clicking back to the report, returning from paging) renders instantly.
      const searchText = guardiumSearchRef.current.trim();
      const groupBy = rep.summary ? '' : reportGroupByRef.current;
      const countKey = `${rep.report_name}|${formatGuardiumDate(fDate)}|${formatGuardiumDate(tDate)}${toExclusive ? '|x' : ''}|${JSON.stringify(paramsObj)}|${searchText}|${fullSQLOnly}|g=${groupBy}`;
      activeCountKeyRef.current = countKey;
      const payload = {
        target_ip: 'qubesight', datasource_type: 'qubesight',
        datasource_name: 'QubeSight Cluster (ClickHouse)', report_name: rep.report_name,
        from_date: formatGuardiumDate(fDate), to_date: formatGuardiumDate(tDate),
        fetch_size: fetchSize, index_from: indexFrom, parameters: paramsObj, search: searchText,
        sort_column: sortCol, sort_order: sortDir, full_sql_only: false,
        ...(groupBy ? { group_by: groupBy } : {}),
        ...(toExclusive ? { to_exclusive: true } : {}),
      };
      activeCountPayloadRef.current = payload;
      setGuardiumCountError(null);
      if (forceFresh) countCacheRef.current.delete(countKey);
      const knownCount = countCacheRef.current.get(countKey);
      if (knownCount) {
        setGuardiumTotalCount(knownCount.total);
        const exact = knownCount.exact && Date.now() - knownCount.at < 30000;
        setGuardiumTotalCountExact(exact);
        setGuardiumCounting(!exact);
      } else {
        setGuardiumTotalCount(null);
        setGuardiumTotalCountExact(false);
        setGuardiumCounting(true);
      }
      const execCacheKey = `qs_exec:pagination_v4:${countKey}|${fetchSize}|${indexFrom}|${sortCol}|${sortDir}`;
      const cachedExec = forceFresh ? null : getCached<any>(execCacheKey);
      if (cachedExec) {
        applyExecuteData(cachedExec, rep, pageNum, countKey);
        appliedFromCache = true;
      }
      setGuardiumLoading(!cachedExec);

      // Progressive search when the first page is sorted by time: the server scans window by window from newest backwards; if the page is not full after ~8 s it returns
      // the rows found as "partial". Rows show at once, the search resumes where it stopped (scan_resume) and rows are appended to the page.
      const progressive = pageNum === 1 && !groupBy && /^(time|timestamp|sql_timestamp)$/i.test(sortCol);
      const execPayload = progressive ? { ...payload, progressive: true } : payload;
      const runExec = (body: Record<string, unknown>) => fetchWithRetry<any>('/api/v1/guardium/reports/execute', {
        method: 'POST',
        timeoutMs: 65000,
        signal: execController.signal,
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(body),
      });
      const res = await runExec(execPayload);
      if (requestVersion !== reportRequestVersionRef.current) return;
      let data = res.data || {};
      if (!res.ok) {
        throw new Error(data.error || apiErrorText(res.error) || t('reportsPage.msg.runFailed'));
      }
      applyExecuteData(data, rep, pageNum, countKey);
      let countStarted = false;
      if (data.partial === true) {
        // Show what was found (the loading overlay lifts); the total count starts together with the search. Rows found stay on Stop.
        setGuardiumLoading(false);
        appliedFromCache = true;
        if (data.total_count_exact !== true) { countStarted = true; void loadReportTotal(countKey, payload); }
        while (data.partial === true && typeof data.scan_resume === 'string' && data.scan_resume) {
          const found: Record<string, unknown>[] = Array.isArray(data.data) ? data.data : [];
          const more = await runExec({ ...execPayload, fetch_size: Math.max(1, fetchSize - found.length), scan_resume: data.scan_resume });
          if (requestVersion !== reportRequestVersionRef.current) return;
          const next = more.data || {};
          if (!more.ok) {
            throw new Error(next.error || apiErrorText(more.error) || t('reportsPage.msg.runFailed'));
          }
          const nextRows: Record<string, unknown>[] = Array.isArray(next.data) ? next.data : [];
          const rows = [...found, ...nextRows];
          data = {
            ...next,
            data: rows,
            columns: Array.isArray(data.columns) && data.columns.length > 0 ? data.columns : next.columns,
            total_count: rows.length,
            duration_ms: (Number(data.duration_ms) || 0) + (Number(next.duration_ms) || 0),
          };
          applyExecuteData(data, rep, pageNum, countKey);
        }
      }
      if (data.partial !== true) setCached(execCacheKey, data, 30000);
      if (data.total_count_exact !== true && !countStarted) void loadReportTotal(countKey, payload);
    } catch (err: unknown) {
      if (requestVersion !== reportRequestVersionRef.current) return;
      if (execController.signal.aborted || isAbortError(err)) {
        setGuardiumNotice({ type: 'info', text: t('reportsPage.msg.runCancelled') });
      } else {
        setGuardiumNotice({ type: 'error', text: errorMessage(err) });
      }
      setGuardiumCounting(false);
      if (!appliedFromCache) setGuardiumResults([]);
    } finally {
      if (requestVersion === reportRequestVersionRef.current) {
        const elapsedMs = Math.max(0, performance.now() - startedAt);
        setGuardiumElapsedSeconds(Math.floor(elapsedMs / 1000));
        setGuardiumResponseMs(elapsedMs);
        setGuardiumRequestPending(false);
        setGuardiumLoading(false);
      }
    }
  };

  // Explicit "run/refresh" action (Run, Refresh, Enter, Apply and Run, Clear, Refresh in the table): truly re-runs the report.
  //  - A relative time range (1h/24h/7d/30d/1y) is rebuilt relative to "now"; otherwise the window end stays fixed at the first click and new events would never appear.
  //    The end has second precision and the same value is kept in state so later pages see the same window. A custom range stays as is.
  //  - The local cache is skipped; a running query is cancelled and restarted (the buttons can be pressed while running).
  const refreshReport = (opts?: { page?: number; params?: GuardiumReportParamItem[] }) => {
    const rep = selectedGuardiumReport;
    if (!rep) return;
    let from = guardiumFromDate;
    let to = guardiumToDate;
    if (guardiumTimePreset !== 'custom') {
      const now = new Date();
      from = toLocalDatetimeSeconds(new Date(now.getTime() - (RELATIVE_SPAN_MS[guardiumTimePreset] ?? RELATIVE_SPAN_MS['24h'])));
      to = toLocalDatetimeSeconds(now);
      setGuardiumFromDate(from);
      setGuardiumToDate(to);
    }
    executeGuardiumReport(opts?.page ?? 1, rep, opts?.params ?? guardiumExtraParams, from, to, undefined, undefined, true);
  };

  // Export: the last run query is streamed to a file on the server; the browser only starts the download.
  const serverExportReport = async (format: 'csv' | 'json' | 'pdf', columns: string[], filename: string) => {
    // CSV/PDF headers in the UI language: the same header text as the table (column name -> translated label).
    const column_labels: Record<string, string> = {};
    for (const c of columns) {
      const l = columnLabel(c);
      if (l && l !== c) column_labels[c] = l;
    }
    const base = activeCountPayloadRef.current;
    if (!base) throw new Error(t('reportsPage.msg.runFailed'));
    // The PDF "Filters" line names each filter in the UI language too (keyed by the filter key).
    for (const k of Object.keys((base.parameters as Record<string, unknown> | undefined) || {})) {
      const l = columnLabel(k);
      if (l && l !== k && !column_labels[k]) column_labels[k] = l;
    }
    const res = await fetchWithRetry<{ token?: string; error?: string }>('/api/v1/guardium/reports/export/prepare', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ request: { ...base, index_from: 1 }, format, columns, column_labels, filename, lang: locale }),
    });
    const data = res.data || {};
    if (!res.ok || !data.token) throw new Error(data.error || apiErrorText(res.error) || t('reportsPage.msg.runFailed'));
    const a = document.createElement('a');
    a.href = `/api/v1/guardium/reports/export/download?token=${encodeURIComponent(data.token)}`;
    a.rel = 'noopener';
    document.body.appendChild(a);
    a.click();
    a.remove();
  };

  // Cancels the running report query and the total-count loop: the fetch stops on the browser
  // side and, when the connection closes, the backend cuts the ClickHouse query via r.Context() cancellation,
  // so the query does not keep running in the DB for nothing.
  const stopReportExecution = () => {
    reportAbortRef.current?.abort();
    countAbortRef.current?.abort();
    activeCountKeyRef.current = '';
    setGuardiumCounting(false);
  };

  // Applies the execute response to UI state (shared by the cached and fresh paths).
  const applyExecuteData = (data: any, rep: GuardiumReportMeta, pageNum: number, countKey: string) => {    const rows: Record<string, unknown>[] = Array.isArray(data.data) ? data.data : [];
    let cols: string[] = Array.isArray(data.columns) && data.columns.length > 0
      ? data.columns
      : (rows.length > 0 ? Object.keys(rows[0]) : getReportDefaultColumns(rep));

    cols = Array.from(new Set(cols.filter(Boolean)));

    const appliedPayload = activeCountPayloadRef.current;
    setAppliedView({ search: String(appliedPayload?.search ?? ''), params: (appliedPayload?.parameters ?? {}) as Record<string, unknown> });
    setGuardiumResults(rows);
    setGuardiumColumns(cols);
    // The sort key from the template ("error") is bound to the real column ("Error").
    setGuardiumSorting(prev => {
      if (prev.length === 0 || cols.includes(prev[0].id)) return prev;
      const match = cols.find(c => toCleanColumnKey(c) === toCleanColumnKey(prev[0].id));
      return match ? [{ id: match, desc: prev[0].desc }] : prev;
    });
    setGuardiumDurationMs(data.duration_ms ?? null);
    setGuardiumColdSource(data?.cold_source === true);
    const pageSource = readReportSource(data?.source);
    setGuardiumSource(pageSource);
    setGuardiumPageIndex(pageNum - 1);
    if (data.total_count_exact === true && typeof data.total_count === 'number') {
      countCacheRef.current.set(countKey, { total: data.total_count, at: Date.now(), exact: true, source: pageSource });
    }
    const cachedCount = countCacheRef.current.get(countKey);
    const total = cachedCount?.total ?? null;
    setGuardiumTotalCount(total);
    const exact = total !== null && cachedCount?.exact === true && Date.now() - cachedCount.at < 30000;
    setGuardiumTotalCountExact(exact);
    if (exact) { setGuardiumCounting(false); setGuardiumCountSource(cachedCount?.source ?? null); }
    setGuardiumHasMore(data.has_more === true);
    // Server messages arrive in Turkish and English (message/message_en, notice/notice_en); when there is no English one, the dictionary text is used.
    const en = locale === 'en';
    if (data.partial === true) {
      // Progressive search in progress: number of rows found and the scanned boundary (in the display time zone).
      const date = typeof data.scanned_to === 'string' && data.scanned_to ? formatZonedDateTime(data.scanned_to, en ? 'en-US' : 'tr-TR') : '';
      setGuardiumNotice({ type: 'info', text: t('reportsPage.msg.searchingMore', { n: String(rows.length), date }) });
    } else if (rows.length === 0) {
      // One text for an empty result, shown inside the empty-state card (the banner stays out of it): source-aware when the archive was read, else the server's own notice.
      const groupWarn = en ? data.group_warning_en : data.group_warning;
      const serverText = (typeof groupWarn === 'string' && groupWarn) || (en ? data.message_en : data.message) || t('reportsPage.msg.noRecords');
      const kind = groupWarn ? 'server' : emptyNoticeKind({ source: pageSource });
      setGuardiumNotice({ type: groupWarn ? 'warning' : 'info', empty: true, text: kind === 'none' ? t('reportsPage.source.emptyNone') : String(serverText) });
    } else {
      const notice = en ? data.notice_en : data.notice;
      const groupWarn = en ? data.group_warning_en : data.group_warning;
      if (typeof groupWarn === 'string' && groupWarn) setGuardiumNotice({ type: 'warning', text: groupWarn });
      else setGuardiumNotice(typeof notice === 'string' && notice ? { type: 'info', text: notice } : null);
    }
  };

  // View stored with the template: filters + global search (under the special "search"
  // key) + time range + sort.
  const currentTemplateParams = (): GuardiumReportParamItem[] => {
    const list = guardiumExtraParams.filter(p => p.key !== 'search' && p.key !== 'group_by');
    const text = guardiumSearchRef.current.trim();
    const withSearch = text ? [...list, { key: 'search', value: text }] : list;
    return reportGroupByRef.current ? [...withSearch, { key: 'group_by', value: reportGroupByRef.current }] : withSearch;
  };
  const currentTemplateView = () => ({
    ...(guardiumTimePreset !== 'custom' ? { time_range: guardiumTimePreset } : {}),
    sort_column: guardiumSorting.length > 0 ? toCleanColumnKey(guardiumSorting[0].id) : 'time',
    sort_order: guardiumSorting.length > 0 && !guardiumSorting[0].desc ? 'ASC' : 'DESC',
  });
  const snapshotOf = (params: GuardiumReportParamItem[], search: string, preset: string, sorting: SortingState, groupBy: string) =>
    JSON.stringify({
      p: params.filter(x => x.key !== 'search' && x.key !== 'group_by' && parseFilterValueUI(x.value).operand !== '').map(x => [x.key, x.value]),
      s: search.trim(),
      t: preset,
      o: sorting.length > 0 ? [toCleanColumnKey(sorting[0].id), !!sorting[0].desc] : null,
      g: groupBy,
    });
  const templateDirty = !!selectedGuardiumReport && templateSnapshot !== '' &&
    (columnsTouched || snapshotOf(guardiumExtraParams, guardiumSearch, guardiumTimePreset, guardiumSorting, reportGroupBy) !== templateSnapshot);

  // Human-readable summary of the view being saved (Save As dialog).
  const viewSummary = () => {
    const filters = guardiumExtraParams
      .filter(p => p.key !== 'search' && parseFilterValueUI(p.value).operand !== '')
      .map(p => {
        const { op, operand } = parseFilterValueUI(p.value);
        const dict = t(`reportsUi.inline.col.${p.key}.label`);
        const label = dict !== `reportsUi.inline.col.${p.key}.label` ? dict : p.key;
        return specialText(t, p.key, p.value, label) ?? `${label} ${t(`reportsPage.op.${op}`)} ${operand}`;
      });
    return { filters, search: guardiumSearchRef.current.trim() };
  };

  const openTicketsFromRows = () => {
    if (!selectedGuardiumReport) return;
    const { rows } = reportRowsToScope(guardiumResults, getActiveTimeZone());
    setTicketScope({ origin: 'report', report: selectedGuardiumReport.report_name, rows });
  };

  // "Schedule": the visible report, its filters, search and (if the user changed it) column order are carried to the delivery editor.
  const scheduleCurrent = () => {
    if (!selectedGuardiumReport || !onSchedule) return;
    const view = currentTemplateView();
    onSchedule({
      report_name: selectedGuardiumReport.report_name,
      params: [
        ...guardiumExtraParams.filter(p => p.key !== 'search' && p.key !== 'group_by' && parseFilterValueUI(p.value).operand !== ''),
        ...(reportGroupByRef.current ? [{ key: 'group_by', value: reportGroupByRef.current }] : []),
      ],
      search: guardiumSearchRef.current.trim(),
      columns: columnsTouched && !reportGroupByRef.current ? guardiumColumns : [],
      sort_column: view.sort_column,
      sort_order: view.sort_order,
    });
  };

  // "Alert": the report alert dialog opens with the same report, filters, search and column order (the server takes the snapshot).
  const alertCurrent = () => {
    if (!selectedGuardiumReport || !onAlert) return;
    const view = currentTemplateView();
    onAlert({
      report_name: selectedGuardiumReport.report_name,
      label: rt.name(selectedGuardiumReport),
      params: [
        ...guardiumExtraParams.filter(p => p.key !== 'search' && p.key !== 'group_by' && parseFilterValueUI(p.value).operand !== ''),
        ...(reportGroupByRef.current ? [{ key: 'group_by', value: reportGroupByRef.current }] : []),
      ],
      search: guardiumSearchRef.current.trim(),
      columns: columnsTouched && !reportGroupByRef.current ? guardiumColumns : [],
      sort_column: view.sort_column,
      sort_order: view.sort_order,
    });
  };

  // "Open report" from the Deliveries tab.
  useEffect(() => {
    if (!openReportName || guardiumReports.length === 0) return;
    const target = guardiumReports.find(r => r.report_name === resolveReportAlias(openReportName));
    if (target) {
      let ov = openReportOverride;
      if (ov?.merge) {
        const own = (Array.isArray(target.saved_params) ? target.saved_params : []).filter((p) => !ov!.params.some((o) => o.key === p.key));
        ov = { ...ov, params: [...own, ...ov.params] };
      }
      const linkOv = openReportOverride;
      selectGuardiumReport(target, ov);
      linkRef.current = linkOv && linkOv.create === undefined && (linkOv.params.length > 0 || linkOv.merge || linkOv.group_by) ? { params: linkOv.params, merge: !!linkOv.merge, group_by: linkOv.group_by } : null;
      setLinkVersion(v => v + 1);
      setAutoCreated(null);
      if (ov?.create !== undefined && canEditTemplates) setPendingAutoCreate({ from: target.report_name, hint: ov.create, source: ov.source, schedule: ov.schedule, alert: ov.alert });
      else if (ov?.draft || ov?.create !== undefined) setDraftFrom(target.report_name);
    }
    onOpenedReport?.();
  }, [openReportName, openReportOverride, guardiumReports]);

  // The open report lives in the URL (?report=<name>, replaceState): a reload reopens it (U6). Written only when the open report changes, so a
  // ?report= that is still waiting to be restored is not erased by the first render; restored once, when the catalogue has loaded, unless a
  // deep link (?open=) is opening a report or another tab than the catalogue is showing. An unknown name (deleted report) is dropped.
  const linkRef = useRef<{ params: GuardiumReportParamItem[]; merge: boolean; group_by?: string } | null>(null);
  const [linkVersion, setLinkVersion] = useState(0);
  const reportUrlPrev = useRef<string | null>(null);
  const urlSearch = useSearchParams().toString();
  const reportRestored = useRef(false);
  useEffect(() => {
    const name = consoleView === 'report' && selectedGuardiumReport ? selectedGuardiumReport.report_name : null;
    if (name === null && reportUrlPrev.current === null) return;
    const zone = getActiveTimeZone();
    const state: ReportUrlState | null = name === null ? null : {
      name,
      range: guardiumTimePreset,
      from: guardiumTimePreset === 'custom' ? fromZonedInput(guardiumFromDate, zone)?.toISOString() : undefined,
      to: guardiumTimePreset === 'custom' ? fromZonedInput(guardiumToDate, zone)?.toISOString() : undefined,
      link: linkRef.current ?? undefined,
    };
    reportUrlPrev.current = name;
    writeReportUrl(state); // no-op when the URL already says this (also re-asserted after the deep-link cleanup rewrote the URL)
  }, [consoleView, selectedGuardiumReport?.report_name, guardiumTimePreset, guardiumFromDate, guardiumToDate, linkVersion, urlSearch]);
  useEffect(() => {
    if (reportRestored.current || guardiumReports.length === 0) return;
    reportRestored.current = true;
    const want = readReportUrl();
    if (!want.name || want.open || openReportName) return;
    if (want.tab && want.tab !== 'catalog') return;
    const target = guardiumReports.find(r => r.report_name === resolveReportAlias(want.name!));
    if (!target) { writeReportUrl(null); return; }
    const own = (Array.isArray(target.saved_params) ? target.saved_params : []);
    const link = want.link;
    // A link with filters replaces the report's own (as the deep link did) unless it was a merge; a plain open keeps them.
    const params = link && link.params.length > 0 && !link.merge ? link.params : [...own.filter(p => !(link?.params ?? []).some(o => o.key === p.key)), ...(link?.params ?? [])];
    const relative = want.range && want.range !== 'custom' ? want.range : undefined;
    const customOk = want.range === 'custom' && want.from && want.to && !Number.isNaN(Date.parse(want.from)) && !Number.isNaN(Date.parse(want.to));
    const nowIso = new Date().toISOString();
    const ov: ReportOpenOverride = {
      params, from: customOk ? want.from! : nowIso, to: customOk ? want.to! : nowIso,
      group_by: link?.group_by ?? own.find(p => p.key === 'group_by')?.value,
      relPreset: relative as ReportOpenOverride['relPreset'],
    };
    // Without a restorable range the report's own default applies (no override at all unless the link carried filters).
    if (!customOk && !relative) { selectGuardiumReport(target, link ? ov : null); }
    else selectGuardiumReport(target, ov);
    linkRef.current = link ?? null;
    setLinkVersion(v => v + 1);
  }, [guardiumReports]);

  // Saves the filter set under the given report name (shared by Save and Save As).
  const saveReportFiltersTo = async (reportName: string, columns: string[]): Promise<boolean> => {
    const res = await fetchWithRetry<{ status?: string; error?: string; message?: string }>('/api/v1/guardium/reports/params', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        report_name: reportName,
        params: currentTemplateParams(),
        ...(columns.length > 0 ? { columns } : {}),
        ...currentTemplateView(),
      }),
    });
    const data = res.data || {};
    if (!res.ok || data.status === 'error') {
      throw new Error(data.error || data.message || apiErrorText(res.error) || t('reportsPage.msg.saveFiltersFailed'));
    }
    return true;
  };

  // Save: overwrites the selected report with the current filters.
  const handleSaveReportFilters = async () => {
    if (!selectedGuardiumReport || savingReportFilters) return;
    setSavingReportFilters(true);
    try {
      // In count mode the on-screen columns are the count's columns: columns are not sent, the report's row columns are kept.
      await saveReportFiltersTo(selectedGuardiumReport.report_name, reportGroupByRef.current ? [] : guardiumColumns);
      setTemplateSnapshot(snapshotOf(guardiumExtraParams, guardiumSearch, guardiumTimePreset, guardiumSorting, reportGroupBy));
      setColumnsTouched(false);
      setTemplateMenuOpen(false);
      setGuardiumNotice({ type: 'success', text: t('reportsPage.msg.savedNotice', { name: rt.name(selectedGuardiumReport) }) });
      await fetchGuardiumReports(true);
    } catch (err: unknown) {
      setGuardiumNotice({ type: 'error', text: errorMessage(err) || t('reportsPage.msg.reportSaveFailed') });
    } finally {
      setSavingReportFilters(false);
    }
  };

  // Saves the current view (filters, search, columns, sort, time range) as a new report and selects it. When replaceName is given,
  // that report definition is removed from the list (rename: when renaming a report the assistant saved). Save As and "open in report"
  // (assistant / natural-language create -> My reports) share this path.
  const persistViewAsReport = async (newName: string, description: string, replaceName?: string, ai?: { prompt: string }): Promise<GuardiumReportMeta> => {
    if (!selectedGuardiumReport) throw new Error(t('reportsPage.msg.saveAsFailed'));
    // 1) Create/update the report definition (clone the existing one, or build it from the visible columns) so the new report shows in the list.
    const getRes = await fetchWithRetry<StoredReportDef[]>('/api/v1/system/reports', {
      useCache: false,
      bypassCache: true,
    });
    // The save replaces the whole list: if the current list could not be read, do not save (other reports would be deleted).
    if (!getRes.ok || !Array.isArray(getRes.data)) {
      throw new Error(t('reportsPage.msg.newDefSaveFailed', { msg: (apiErrorText(getRes.error) || `HTTP ${getRes.status}`).slice(0, 200) }));
    }
    const currentReports: StoredReportDef[] = getRes.data;
    const origName = selectedGuardiumReport.report_name;
    const origLower = origName.toLowerCase().trim();
    const existingDef = currentReports.find(r => (r.name || '').toLowerCase().trim() === origLower);
    const desc = description.trim() || t('reportsPage.msg.filteredCopyDesc', { name: rt.name(selectedGuardiumReport) });
    const newDef: StoredReportDef = existingDef
      // The category is not copied: the new report is the user's own, so it shows under "My reports", not in the template's group (a report saved from
      // a categorised template would otherwise land in that template's group).
      ? { ...existingDef, id: 'rep_' + Date.now(), name: newName, description: desc, category: undefined }
      : {
          id: 'rep_' + Date.now(),
          name: newName,
          description: desc,
          is_aggregated: false,
          // In count mode the on-screen columns are the count's columns (dimension, event count ...): the report is saved with its own row columns.
          columns: (guardiumColumns.length > 0 && !reportGroupByRef.current ? guardiumColumns : getReportDefaultColumns(selectedGuardiumReport))
            .map(toCleanColumnKey).filter(Boolean),
          group_by: [],
          aggregations: [],
          sort: { column: 'time', order: 'DESC' },
          time_range: 'custom',
          limit: 1000,
        };
    // A report created with AI carries source:"ai" + the sentence in its definition (JSONB; shown with an "AI" label in the catalogue).
    if (ai) {
      newDef.source = 'ai';
      newDef.source_prompt = ai.prompt.slice(0, 500);
    }
    const drop = new Set([newName.toLowerCase().trim(), ...(replaceName ? [replaceName.toLowerCase().trim()] : [])]);
    const updatedReports = [...currentReports.filter(r => !drop.has((r.name || '').toLowerCase().trim())), newDef];
    const defRes = await fetchWithRetry('/api/v1/system/reports', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(updatedReports),
    });
    if (!defRes.ok) throw new Error(t('reportsPage.msg.newDefSaveFailed', { msg: (apiErrorText(defRes.error) || `HTTP ${defRes.status}`).slice(0, 200) }));

    // 2) Write the filters under the new report name
    await saveReportFiltersTo(newName, newDef.columns || []);

    // 3) Refresh the list and select the new report (the on-screen result and filters stay as they are)
    invalidateRelatedCache('/api/v1/system/reports');
    await fetchGuardiumReports(true);
    const newMeta: GuardiumReportMeta = {
      report_name: newName,
      description: newDef.description,
      category: 'Özel Raporlar',
      is_qubesight: true,
      saved_params: guardiumExtraParams,
      columns: newDef.columns,
      source: newDef.source,
      source_prompt: newDef.source_prompt,
    };
    setSelectedGuardiumReport(newMeta);
    setTemplateSnapshot(snapshotOf(guardiumExtraParams, guardiumSearch, guardiumTimePreset, guardiumSorting, reportGroupBy));
    setColumnsTouched(false);
    setDraftFrom(null);
    return newMeta;
  };

  // Save As: saves the current filters as a new report.
  const submitSaveAsReport = async () => {
    if (!selectedGuardiumReport || !saveAsName.trim() || saveAsSaving) return;
    const newName = saveAsName.trim();
    setSaveAsSaving(true);
    try {
      await persistViewAsReport(newName, saveAsDesc);
      setIsSaveAsOpen(false);
      setAutoCreated(null);
      setGuardiumNotice({ type: 'success', text: t('reportsPage.msg.saveAsSuccess', { name: newName }) });
    } catch (err: unknown) {
      setGuardiumNotice({ type: 'error', text: errorMessage(err) || t('reportsPage.msg.saveAsFailed') });
    } finally {
      setSaveAsSaving(false);
    }
  };

  // "Open in report" (assistant chat, natural-language create): the report is auto-saved to My reports as a new named report and opened, not left as a draft.
  // The name is derived from the question; if it exists, (2), (3) ... is appended. The user can rename it from the strip in the header.
  // Without permission to change report definitions, the draft behaviour remains (saving permission is not required).
  const [pendingAutoCreate, setPendingAutoCreate] = useState<{ from: string; hint: string; source?: 'ai'; schedule?: boolean; alert?: boolean } | null>(null);
  const [autoCreated, setAutoCreated] = useState<{ name: string } | null>(null);
  const [renameDraft, setRenameDraft] = useState('');
  const [renameSaving, setRenameSaving] = useState(false);
  const autoCreateBusy = useRef(false);
  useEffect(() => {
    const pending = pendingAutoCreate;
    if (!pending || autoCreateBusy.current || !selectedGuardiumReport || selectedGuardiumReport.report_name !== pending.from) return;
    autoCreateBusy.current = true;
    setPendingAutoCreate(null);
    const taken = new Set(guardiumReports.map(r => r.report_name.toLowerCase().trim()));
    const name = autoReportName(pending.hint, taken, t('reportsPage.autoName.fallback', { name: rt.name(selectedGuardiumReport) }));
    void (async () => {
      try {
        await persistViewAsReport(name, pending.hint ? t('reportsPage.autoName.desc', { q: pending.hint.slice(0, 300) }) : '', undefined, pending.source === 'ai' ? { prompt: pending.hint } : undefined);
        setAutoCreated({ name });
        setRenameDraft(name);
        // "Schedule delivery" (create with AI): the report was saved; the delivery form opens with this report.
        if (pending.schedule && onSchedule) {
          const view = currentTemplateView();
          onSchedule({
            report_name: name,
            params: [
              ...guardiumExtraParams.filter(p => p.key !== 'search' && p.key !== 'group_by' && parseFilterValueUI(p.value).operand !== ''),
              ...(reportGroupByRef.current ? [{ key: 'group_by', value: reportGroupByRef.current }] : []),
            ],
            search: '',
            columns: [],
            sort_column: view.sort_column,
            sort_order: view.sort_order,
          });
        }
        // "Alert" (create with AI): the report was saved; the report alert dialog opens with this report.
        if (pending.alert && onAlert) {
          const view = currentTemplateView();
          onAlert({
            report_name: name,
            label: name,
            params: [
              ...guardiumExtraParams.filter(p => p.key !== 'search' && p.key !== 'group_by' && parseFilterValueUI(p.value).operand !== ''),
              ...(reportGroupByRef.current ? [{ key: 'group_by', value: reportGroupByRef.current }] : []),
            ],
            search: '',
            columns: [],
            sort_column: view.sort_column,
            sort_order: view.sort_order,
          });
        }
      } catch (err: unknown) {
        // If saving fails the report stays on screen as a draft; the user can save it manually with "Save as new report".
        setDraftFrom(pending.from);
        setGuardiumNotice({ type: 'error', text: t('reportsPage.autoName.failed', { msg: errorMessage(err) }) });
      } finally {
        autoCreateBusy.current = false;
      }
    })();
  }, [pendingAutoCreate, selectedGuardiumReport?.report_name]);

  const submitRename = async () => {
    const cur = autoCreated?.name;
    const next = renameDraft.trim();
    if (!cur || !next || renameSaving) return;
    if (next === cur) { setAutoCreated(null); return; }
    if (guardiumReports.some(r => r.report_name.toLowerCase().trim() === next.toLowerCase() && r.report_name !== cur)) {
      setGuardiumNotice({ type: 'error', text: t('reportsPage.autoName.nameTaken', { name: next }) });
      return;
    }
    setRenameSaving(true);
    try {
      await persistViewAsReport(next, selectedGuardiumReport?.description || '', cur);
      setAutoCreated(null);
      setGuardiumNotice({ type: 'success', text: t('reportsPage.autoName.renamed', { name: next }) });
    } catch (err: unknown) {
      setGuardiumNotice({ type: 'error', text: errorMessage(err) || t('reportsPage.msg.saveAsFailed') });
    } finally {
      setRenameSaving(false);
    }
  };

  const handleReportContextMenu = (e: React.MouseEvent, gr: GuardiumReportMeta) => {
    e.preventDefault();
    e.stopPropagation();
    const x = Math.min(e.clientX, window.innerWidth - 220);
    const y = Math.min(e.clientY, window.innerHeight - 180);
    setReportContextMenu({ x, y, report: gr });
  };

  // Opened from the run view: the range, filters and search of the run are kept and the report runs again with them after the save.
  const editRestoreRef = useRef<ReportOpenOverride | null>(null);
  const [usageAsk, setUsageAsk] = useState<{ rep: GuardiumReportMeta; usage: ReportUsage } | null>(null);

  // Every "Edit" entry point (catalogue row, list menu, right click, run view menu) goes through here: a report that report alerts or scheduled
  // deliveries use (they point at it by name) asks first; an unused one opens the editor at once.
  const requestEdit = async (rep: GuardiumReportMeta) => {
    setReportContextMenu(null);
    let usage: ReportUsage | null = null;
    if (loadUsage) {
      try { usage = await loadUsage(rep.report_name); } catch { usage = null; }
    }
    if (usage && usageCount(usage) > 0) setUsageAsk({ rep, usage });
    else handleEditReport(rep);
  };

  const handleEditReport = (rep: GuardiumReportMeta, locked = false) => {
    setReportContextMenu(null);
    setUsageAsk(null);
    const fromRun = consoleView === 'report' && selectedGuardiumReport?.report_name === rep.report_name;
    editRestoreRef.current = fromRun
      ? {
          params: [...guardiumExtraParams.filter(p => p.key !== 'search'), { key: 'search', value: guardiumSearchRef.current }],
          from: guardiumFromDate,
          to: guardiumToDate,
          group_by: reportGroupByRef.current || undefined,
          ...(guardiumTimePreset !== 'custom' && guardiumTimePreset !== '1y' ? { relPreset: guardiumTimePreset } : {}),
          ...(guardiumTimePreset === '1y' ? { preset: '1y' as const } : {}),
        }
      : null;

    const isCurrent = selectedGuardiumReport?.report_name === rep.report_name;
    const orderedCols = getReportColumnOrder(rep, isCurrent ? guardiumColumns : undefined);

    setInlineReportConfig({
      isOpen: true,
      isEditing: true,
      reportName: rep.report_name,
      reportDesc: rep.description || '',
      columns: orderedCols,
      timeRange: '24h',
      originalName: rep.report_name,
      nameLocked: locked,
    });
  };

  const handleCopyReport = (rep: GuardiumReportMeta, uniqueName = false) => {
    setReportContextMenu(null);
    setUsageAsk(null);
    editRestoreRef.current = null;

    const isCurrent = selectedGuardiumReport?.report_name === rep.report_name;
    const orderedCols = getReportColumnOrder(rep, isCurrent ? guardiumColumns : undefined);
    // The copy is the user's new report: it starts with the visible (per-language) name and description.
    const newReportName = uniqueName
      ? uniqueCopyName(rt.name(rep), guardiumReports.flatMap(r => [r.report_name, rt.name(r)]), t('reportsPage.usage.copyWord'))
      : `${rt.name(rep)} - Copy`;
    const copyDesc = rt.description(rep);

    if (typeof window !== 'undefined') {
      try {
        const saved = localStorage.getItem(`qubesight_col_order_${rep.report_name}`);
        if (saved) {
          localStorage.setItem(`qubesight_col_order_${newReportName}`, saved);
        }
      } catch {}
    }

    setInlineReportConfig({
      isOpen: true,
      isEditing: false,
      reportName: newReportName,
      reportDesc: copyDesc ? `${copyDesc} ${t('reportsPage.msg.copySuffix')}` : t('reportsPage.msg.copyDefaultDesc'),
      columns: orderedCols,
      timeRange: '24h',
      originalName: '',
    });
  };

  const handleDeleteReport = (rep: GuardiumReportMeta) => {
    setReportContextMenu(null);
    setReportToDelete(rep);
  };

  // Restore built-in templates: deleted built-in templates (and built-in reports) come back; the server does not touch modified templates or the user's own.
  // Admin only (same as the server rule).
  const [isRestoringBuiltins, setIsRestoringBuiltins] = useState(false);
  const restoreBuiltinTemplates = async () => {
    setIsRestoringBuiltins(true);
    try {
      const res = await fetchWithRetry<{ restored?: string[] }>('/api/v1/system/reports/restore-builtins', { method: 'POST' });
      if (!res.ok) throw new Error(apiErrorText(res.error) || t('reportsPage.sidebar.restoreFailed'));
      const n = res.data?.restored?.length ?? 0;
      setGuardiumNotice({
        type: 'success',
        text: n > 0 ? t('reportsPage.sidebar.restoredNotice', { n }) : t('reportsPage.sidebar.restoredNone'),
      });
      invalidateRelatedCache('/api/v1/system/reports');
      await fetchGuardiumReports(true);
    } catch (err: unknown) {
      setGuardiumNotice({ type: 'error', text: errorMessage(err) || t('reportsPage.sidebar.restoreFailed') });
    } finally {
      setIsRestoringBuiltins(false);
    }
  };

  const confirmDeleteReport = async () => {
    if (!reportToDelete) return;
    const rep = reportToDelete;
    const targetName = rep.report_name.trim();

    setIsDeletingReport(true);

    // Optimistic removal: drop it from state at once so it vanishes from the UI without lag.
    const remaining = guardiumReports.filter(r => r.report_name.trim().toLowerCase() !== targetName.toLowerCase());
    setGuardiumReports(remaining);

    setReportToDelete(null);

    // Deleting the open report returns to the catalogue.
    if (selectedGuardiumReport && selectedGuardiumReport.report_name.trim().toLowerCase() === targetName.toLowerCase()) {
      setSelectedGuardiumReport(null);
      setGuardiumResults([]);
      setConsoleView('catalog');
    }

    try {
      const res = await fetchWithRetry(`/api/v1/system/reports?name=${encodeURIComponent(targetName)}`, {
        method: 'DELETE',
        headers: {
          'Cache-Control': 'no-cache',
        },
      });
      if (!res.ok) {
        const errJson = res.data as { error?: string } | null;
        throw new Error(errJson?.error || apiErrorText(res.error) || t('reportsPage.msg.deleteFailed'));
      }

      setGuardiumNotice({ type: 'success', text: t('reportsPage.msg.deletedNotice', { name: rt.name(rep) }) });

      invalidateRelatedCache('/api/v1/guardium/reports/list');
      invalidateRelatedCache('/api/v1/system/reports');

      // Re-sync from the server with a timestamp so a stale cached list is never shown
      await fetchGuardiumReports(true);
    } catch (err: unknown) {
      setGuardiumNotice({ type: 'error', text: errorMessage(err) || t('reportsPage.msg.deleteError') });
      await fetchGuardiumReports(true);
    } finally {
      setIsDeletingReport(false);
    }
  };

  // Result notices (saved, deleted, restored, errors) show above the catalogue and above the report alike.
  const noticeBanner = guardiumNotice && !(guardiumNotice.empty && guardiumColumns.length > 0) && (
    <div role={guardiumNotice.type === 'error' ? 'alert' : 'status'} className={`px-4 py-2 border-b flex items-center justify-between text-xs shrink-0 ${
      guardiumNotice.type === 'error'
        ? 'bg-danger/10 border-danger/30 text-danger'
        : guardiumNotice.type === 'success'
        ? 'bg-success/10 border-success/30 text-success'
        : guardiumNotice.type === 'warning'
        ? 'bg-warning/10 border-warning/30 text-warning'
        : 'bg-info/10 border-info/30 text-info'
    }`}>
      <div className="flex items-center gap-2 min-w-0 break-words [overflow-wrap:anywhere]">
        {guardiumNotice.type === 'error' || guardiumNotice.type === 'warning' ? (
          <AlertCircle className="w-4 h-4 shrink-0" />
        ) : (
          <Info className="w-4 h-4 shrink-0" />
        )}
        <span>{guardiumNotice.text}</span>
      </div>
      <button type="button" onClick={() => setGuardiumNotice(null)} aria-label={t('common.close')} className="p-0.5 hover:opacity-75 cursor-pointer">
        <X className="w-3.5 h-3.5" />
      </button>
    </div>
  );

  // Save as, new-report chooser and delete confirmation: Escape, initial focus, focus trap and focus return (shared dialog behaviour).
  const saveAsRef = useRef<HTMLDivElement>(null);
  useModalFocus(saveAsRef, isSaveAsOpen, () => setIsSaveAsOpen(false), { dismissible: !saveAsSaving });
  const chooserRef = useRef<HTMLDivElement>(null);
  useModalFocus(chooserRef, newChooserOpen, () => setNewChooserOpen(false));
  const deleteRef = useRef<HTMLDivElement>(null);
  useModalFocus(deleteRef, !!reportToDelete, () => setReportToDelete(null), { dismissible: !isDeletingReport });
  return (
    <div className="flex-1 flex flex-col bg-background text-foreground font-sans overflow-hidden min-h-0">

      {/* On narrow screens (phones) the two panes stack: the list on top (~42% of the screen) until a report is open; an open report takes the whole screen (its header has the back button and the report switcher) and, if toolbar + table are taller than the screen, the report column scrolls. */}
      <div className="flex flex-col md:flex-row flex-1 overflow-hidden relative min-h-0">
        {consoleView === 'report' && <div
          style={{ '--reports-sidebar-w': `${sidebarWidth}px` } as React.CSSProperties}
          className={`bg-surface border-b md:border-b-0 md:border-r border-border flex flex-col overflow-hidden shrink-0 select-none relative w-full ${selectedGuardiumReport ? '[@media(max-width:767px)]:hidden' : '[@media(max-width:767px)]:h-[42%]'} ${listCollapsed ? 'md:w-11' : 'md:w-[var(--reports-sidebar-w)]'}`}
          data-testid="report-list-pane"
          data-collapsed={listCollapsed ? '1' : '0'}
        >
          {/* Collapsed list (wide screens only): buttons to expand and to change report. */}
          {listCollapsed && (
            <div className="hidden md:flex flex-col items-center gap-2 py-3" data-testid="report-list-rail">
              <button type="button" onClick={() => setConsoleView('catalog')} title={t('reportsPage.bar.back')} aria-label={t('reportsPage.bar.back')}
                className="p-1.5 rounded-md text-muted hover:text-foreground hover:bg-surface-2 cursor-pointer" data-testid="report-list-catalog">
                <ArrowLeft className="w-4 h-4" />
              </button>
              <button type="button" onClick={() => collapseList(false)} title={t('reportsPage.sidebar.expand')} aria-label={t('reportsPage.sidebar.expand')}
                className="p-1.5 rounded-md text-muted hover:text-foreground hover:bg-surface-2 cursor-pointer" data-testid="report-list-expand">
                <PanelLeftOpen className="w-4 h-4" />
              </button>
              <button type="button" onClick={() => { setSwitcherQuery(''); setSwitcherOpen(true); }} title={t('reportsPage.sidebar.switch')} aria-label={t('reportsPage.sidebar.switch')}
                className="p-1.5 rounded-md text-muted hover:text-foreground hover:bg-surface-2 cursor-pointer">
                <Search className="w-4 h-4" />
              </button>
            </div>
          )}
          <div className={`flex flex-col flex-1 min-h-0 ${listCollapsed ? 'md:hidden' : ''}`}>
          {/* List header: title, "New" and the "..." menu for rarely used actions (restore built-in templates). */}
          <div className="h-11 px-3 border-b border-border flex items-center justify-between shrink-0">
            <h2 className="text-sm font-medium text-foreground">{t('reportsPage.sidebar.title')}</h2>

            <div className="flex items-center gap-1.5">
            {canEditTemplates && (
              <div className="relative" ref={listMenuRef}>
                <button
                  type="button"
                  onClick={(e) => {
                    const r = (e.currentTarget as HTMLElement).getBoundingClientRect();
                    setListMenuPos({ top: r.bottom + 4, left: Math.max(8, r.left - 4) });
                    setListMenuOpen((v) => !v);
                  }}
                  className="p-1 rounded-md text-muted hover:text-foreground hover:bg-surface-2 cursor-pointer transition-colors"
                  title={t('reportsPage.sidebar.options')}
                  aria-label={t('reportsPage.sidebar.options')}
                  aria-haspopup="menu"
                  aria-expanded={listMenuOpen}
                  data-testid="report-list-menu"
                >
                  {isRestoringBuiltins ? <CubeLoader className="w-3.5 h-3.5 animate-spin" /> : <MoreVertical className="w-3.5 h-3.5" />}
                </button>
                {listMenuOpen && (
                  <div role="menu" style={listMenuPos ? { top: listMenuPos.top, left: listMenuPos.left } : undefined}
                    className="fixed z-popover w-max min-w-[220px] max-w-[300px] bg-surface border border-border rounded-lg shadow-overlay p-1 text-xs" data-testid="report-list-menu-popup">
                    <button
                      type="button"
                      role="menuitem"
                      onClick={() => { setListMenuOpen(false); void restoreBuiltinTemplates(); }}
                      disabled={isRestoringBuiltins}
                      title={t('reportsPage.sidebar.restoreBuiltinsTip')}
                      className="w-full text-left px-3 py-2 rounded-md hover:bg-surface-2 text-foreground flex items-center gap-2.5 whitespace-nowrap transition-colors cursor-pointer disabled:opacity-50"
                    >
                      <RotateCcw className="w-3.5 h-3.5 text-muted shrink-0" />
                      <span className="font-medium">{t('reportsPage.sidebar.restoreBuiltins')}</span>
                    </button>
                  </div>
                )}
              </div>
            )}
            <button type="button" onClick={() => pinList(!listPinned)} aria-pressed={listPinned}
              title={listPinned ? t('reportsPage.sidebar.unpin') : t('reportsPage.sidebar.pin')} aria-label={listPinned ? t('reportsPage.sidebar.unpin') : t('reportsPage.sidebar.pin')}
              className={`hidden md:inline-flex p-1 rounded-md cursor-pointer transition-colors ${listPinned ? 'text-foreground bg-surface-2' : 'text-muted hover:text-foreground hover:bg-surface-2'}`} data-testid="report-list-pin">
              {listPinned ? <Pin className="w-3.5 h-3.5" /> : <PinOff className="w-3.5 h-3.5" />}
            </button>
            <button type="button" onClick={() => collapseList(true)} title={t('reportsPage.sidebar.collapse')} aria-label={t('reportsPage.sidebar.collapse')}
              className="hidden md:inline-flex p-1 rounded-md text-muted hover:text-foreground hover:bg-surface-2 cursor-pointer" data-testid="report-list-collapse">
              <PanelLeftClose className="w-3.5 h-3.5" />
            </button>
            {/* "New" button: does not navigate away, opens InlineCreateReport in place */}
            {canEditTemplates && <button
              type="button"
              onClick={() => {
                setNewBase(selectedGuardiumReport?.report_name || guardiumReports[0]?.report_name || '');
                setNewChooserOpen(true);
              }}
              data-testid="report-new"
              className="h-7 px-2.5 border border-border-strong text-foreground hover:bg-surface-2 font-medium rounded-md text-xs flex items-center gap-1 cursor-pointer transition-colors"
              title={t('reportsPage.sidebar.newReportTitle')}
            >
              <Plus className="w-3.5 h-3.5" />
              <span>{t('reportsPage.sidebar.new')}</span>
            </button>}
            </div>
          </div>

          <div className="px-3 py-2 border-b border-border shrink-0 flex items-center gap-2">
            <div className="relative flex-1 min-w-0">
              <Search className="w-3.5 h-3.5 absolute left-2.5 top-1/2 -translate-y-1/2 text-muted" />
              <input
                type="text"
                value={guardiumSidebarSearch}
                onChange={e => setGuardiumSidebarSearch(e.target.value)}
                placeholder={t('reportsPage.sidebar.searchPlaceholder')}
                className="w-full h-8 pl-8 pr-2.5 bg-background border border-border rounded-md text-sm text-foreground placeholder:text-muted focus:outline-none focus:border-primary"
              />
            </div>
            {guardiumReports.some(r => r.source === 'ai') && (
              <button type="button" onClick={() => setAiOnly(v => !v)} aria-pressed={aiOnly} title={t('aiBuilder.filterAiTitle')} data-testid="report-filter-ai"
                className={`shrink-0 h-8 inline-flex items-center gap-1 rounded-md px-2 text-xs font-medium cursor-pointer ${aiOnly ? 'bg-surface-2 text-foreground' : 'text-muted hover:text-foreground hover:bg-surface-2'}`}>
                <Sparkles className="w-3.5 h-3.5" /> {t('aiBuilder.filterAi')}
              </button>
            )}
          </div>

          {/* Report list: groups are collapsible (my reports, base reports, built-in template categories); all are open while searching. */}
          <div className="flex-1 overflow-y-auto custom-scrollbar">
            {filteredGuardiumReports.length > 0 ? (
              reportGroups.map(([groupKey, list]) => {
                const label = groupLabel(groupKey, list);
                // The selected report's group can also be closed (clicking used to do nothing when the selected report was in the group); when a report is selected
                // from elsewhere its group opens once (see the effect below).
                const collapsed = !guardiumSidebarSearch.trim() && !!collapsedGroups[groupKey];
                return (
                  <div key={groupKey}>
                    <button
                      type="button"
                      onClick={() => toggleGroup(groupKey)}
                      aria-expanded={!collapsed}
                      className="sticky top-0 z-10 w-full flex items-center gap-1.5 px-3 h-8 text-xs font-medium text-muted bg-surface-2 border-y border-border first:border-t-0 hover:text-foreground cursor-pointer transition-colors"
                      data-testid="report-group"
                    >
                      <ChevronRight className={`w-3.5 h-3.5 shrink-0 transition-transform ${collapsed ? '' : 'rotate-90'}`} />
                      <span className="truncate">{label}</span>
                      <span className="ml-auto text-xs tabular-nums text-muted">{list.length}</span>
                    </button>
                    {!collapsed && list.map((gr) => {
                      const isSelected = selectedGuardiumReport?.report_name === gr.report_name && !inlineReportConfig.isOpen;
                      const isEditingThis = inlineReportConfig.isOpen && inlineReportConfig.originalName === gr.report_name;
                      const scheduled = scheduledReports?.has(gr.report_name);
                      return (
                        <div
                          key={gr.report_name}
                          role="button"
                          tabIndex={0}
                          aria-current={isSelected || isEditingThis ? 'true' : undefined}
                          onClick={() => { selectGuardiumReport(gr); if (!listPinned && window.matchMedia?.('(min-width: 768px)').matches) collapseList(true); }}
                          onKeyDown={(e) => { if (e.target === e.currentTarget && (e.key === 'Enter' || e.key === ' ')) { e.preventDefault(); selectGuardiumReport(gr); } }}
                          onContextMenu={canEditTemplates ? (e) => handleReportContextMenu(e, gr) : undefined}
                          title={templateDesc(gr) || rt.name(gr)}
                          className={`w-full text-left pl-3 pr-1.5 h-9 flex items-center justify-between gap-2 transition-colors cursor-pointer border-l-2 group relative focus:outline-none focus-visible:bg-surface-2 ${
                            isSelected || isEditingThis
                              ? 'border-l-primary bg-surface-2 text-foreground'
                              : 'border-l-transparent hover:bg-surface-2 text-foreground'
                          }`}
                          data-testid="report-item"
                        >
                          <span className={`min-w-0 flex-1 truncate text-sm ${isSelected || isEditingThis ? 'font-medium text-primary' : ''}`}>{rt.name(gr)}</span>
                          <span className="flex items-center gap-1 shrink-0">
                            {gr.source === 'ai' && (
                              <span title={t('aiBuilder.chipAiTitle', { q: gr.source_prompt || '' })} data-testid="report-ai-chip" className="text-muted">
                                <Sparkles className="w-3.5 h-3.5" aria-label={t('aiBuilder.chipAi')} />
                              </span>
                            )}
                            {scheduled && (
                              <span title={t('reportsPage.sidebar.scheduled')} className="text-muted" data-testid="report-scheduled">
                                <CalendarClock className="w-3.5 h-3.5" />
                              </span>
                            )}
                            {(alertCounts?.get(gr.report_name) || 0) > 0 && (
                              <a
                                href="/assurance/alerts?tab=report-alerts"
                                onClick={(e) => e.stopPropagation()}
                                title={t('reportAlert.badgeTitle')}
                                className="inline-flex"
                                data-testid="report-alert-count"
                              >
                                <StatusBadge tone="info" icon={BellRing} label={alertCounts?.get(gr.report_name) || 0} className="cursor-pointer" />
                              </a>
                            )}
                            {canEditTemplates && (
                              <RowActions
                                className={isSelected ? '' : 'opacity-0 group-hover:opacity-100 group-focus-within:opacity-100'}
                                menuLabel={t('reportsPage.catalog.actionsFor', { name: rt.name(gr) })}
                                items={[
                                  { id: 'edit', label: t('reportsPage.ctx.edit'), icon: Pencil, onSelect: () => void requestEdit(gr) },
                                  { id: 'copy', label: t('reportsPage.ctx.copy'), icon: Copy, onSelect: () => handleCopyReport(gr) },
                                  { id: 'delete', label: t('reportsPage.ctx.delete'), icon: Trash2, onSelect: () => handleDeleteReport(gr), danger: true },
                                ]}
                              />
                            )}
                          </span>
                        </div>
                      );
                    })}
                  </div>
                );
              })
            ) : (
              <div className="p-4 text-center text-xs text-muted">
                {t('reportsPage.sidebar.noMatch')}
              </div>
            )}
          </div>

          </div>

          <div
            onMouseDown={startResizingSidebar}
            className={`${listCollapsed ? 'hidden' : 'hidden md:block'} absolute top-0 right-0 w-1.5 h-full cursor-col-resize hover:bg-primary/50 transition-colors z-20 select-none`}
            title={t('reportsPage.sidebar.resizeHint')}
          />
        </div>}

        {/* Right pane: query runner or InlineCreateReport (min-w-0: a long error text must not widen the pane and push it below the list) */}
        <div className="flex-1 flex flex-col overflow-hidden bg-background min-h-0 min-w-0">
          {inlineReportConfig.isOpen && canEditTemplates ? (
            <InlineCreateReport
              key={`${inlineReportConfig.reportName}_${inlineReportConfig.isEditing ? 'edit' : 'copy'}`}
              initialReportName={inlineReportConfig.reportName}
              initialReportDesc={inlineReportConfig.reportDesc}
              initialColumns={inlineReportConfig.columns}
              initialTimeRange={inlineReportConfig.timeRange}
              isEditing={inlineReportConfig.isEditing}
              originalReportName={inlineReportConfig.originalName}
              nameLocked={!!inlineReportConfig.nameLocked}
              onCancel={() => {
                setInlineReportConfig(prev => ({ ...prev, isOpen: false }));
              }}
              onSuccess={(savedReport) => {
                setInlineReportConfig(prev => ({ ...prev, isOpen: false }));
                const newMeta: GuardiumReportMeta = {
                  report_name: savedReport.name,
                  description: savedReport.description,
                  category: 'Özel Raporlar',
                  is_qubesight: true,
                  columns: savedReport.columns,
                };
                setGuardiumReports(prev => {
                  const existingIdx = prev.findIndex(r => r.report_name === savedReport.name || (inlineReportConfig.isEditing && r.report_name === inlineReportConfig.originalName));
                  if (existingIdx >= 0) {
                    const next = [...prev];
                    next[existingIdx] = newMeta;
                    return next;
                  }
                  return [newMeta, ...prev];
                });
                // From the run view: same range, filters and search, runs again with the new definition.
                const restore = editRestoreRef.current;
                editRestoreRef.current = null;
                selectGuardiumReport(newMeta, restore);
                fetchGuardiumReports(true);
                setGuardiumNotice({
                  type: 'success',
                  text: t('reportsPage.inline.savedNotice', {
                    name: savedReport.name,
                    verb: t(inlineReportConfig.isEditing ? 'reportsPage.inline.verbUpdated' : 'reportsPage.inline.verbSaved'),
                  }),
                });
              }}
            />
          ) : consoleView === 'catalog' ? (
            <div className="flex-1 flex flex-col min-h-0">
            {noticeBanner}
            <ReportCatalog
              groups={catalogGroups}
              loaded={catalogLoaded}
              name={rt.name}
              description={templateDesc}
              scheduled={scheduledReports}
              alertCounts={alertCounts}
              canEdit={canEditTemplates}
              restoring={isRestoringBuiltins}
              onOpen={(r) => selectGuardiumReport(r)}
              onEdit={(r) => void requestEdit(r)}
              onCopy={handleCopyReport}
              onDelete={handleDeleteReport}
              onNew={() => {
                setNewBase(selectedGuardiumReport?.report_name || guardiumReports[0]?.report_name || '');
                setNewChooserOpen(true);
              }}
              onRestoreBuiltins={() => void restoreBuiltinTemplates()}
              onContextMenu={handleReportContextMenu}
            />
            </div>
          ) : selectedGuardiumReport ? (
            <div className="flex-1 flex flex-col overflow-hidden [@media(max-width:767px)]:overflow-y-auto min-h-0" data-testid="report-column">
              {/* Header, template actions and command bar */}
              <div className="relative z-30 border-b border-border bg-surface shrink-0">
                <div className="px-4 py-2.5 flex flex-wrap items-center justify-between gap-x-4 gap-y-2">
                  <div className="min-w-[220px] flex-1 flex items-center gap-2 min-w-0">
                    <button type="button" onClick={() => setConsoleView('catalog')} title={t('reportsPage.bar.back')}
                      className="h-8 px-2 -ml-2 rounded-md text-sm text-muted hover:text-foreground hover:bg-surface-2 inline-flex items-center gap-1.5 shrink-0 cursor-pointer"
                      data-testid="report-back">
                      <ArrowLeft className="w-4 h-4" />
                      <span>{t('reportsPage.bar.back')}</span>
                    </button>
                    <span className="text-muted shrink-0" aria-hidden="true">/</span>
                    <h2 className="text-base font-medium text-foreground truncate" title={rt.name(selectedGuardiumReport)}>
                      {rt.name(selectedGuardiumReport)}
                    </h2>
                    <InfoHint
                      testId="report-description"
                      text={selectedGuardiumReport.source === 'ai' && selectedGuardiumReport.source_prompt
                        ? t('aiBuilder.sourceLine', { q: selectedGuardiumReport.source_prompt })
                        : templateDesc(selectedGuardiumReport) || t('reportsPage.bar.noDescription')}
                    />
                    <div className="relative shrink-0" ref={switcherRef}>
                      <button type="button" onClick={() => { setSwitcherQuery(''); setSwitcherOpen((v) => !v); }} aria-haspopup="listbox" aria-expanded={switcherOpen}
                        title={t('reportsPage.sidebar.switch')} aria-label={t('reportsPage.sidebar.switch')} data-testid="report-switcher"
                        className="p-1 rounded-md text-muted hover:text-foreground hover:bg-surface-2 cursor-pointer">
                        <ChevronDown className={`w-4 h-4 transition-transform ${switcherOpen ? 'rotate-180' : ''}`} />
                      </button>
                      {switcherOpen && (
                        <div className="absolute left-0 top-full mt-1 z-50 w-[360px] max-w-[80vw] rounded-lg border border-border bg-surface shadow-overlay p-2" data-testid="report-switcher-menu">
                          <label className="flex items-center gap-2 rounded-md border border-border bg-background px-2">
                            <Search className="w-3.5 h-3.5 text-muted" />
                            <input autoFocus value={switcherQuery} onChange={(e) => setSwitcherQuery(e.target.value)} placeholder={t('reportsPage.sidebar.switchSearch')}
                              className="min-w-0 h-8 w-full bg-transparent text-sm text-foreground outline-none" data-testid="report-switcher-search" />
                          </label>
                          <div className="mt-2 max-h-[60vh] overflow-y-auto" role="listbox">
                            {switcherGroups.length === 0 && <p className="px-2 py-3 text-xs text-muted">{t('reportsPage.sidebar.noMatch')}</p>}
                            {switcherGroups.map(([groupKey, list]) => (
                              <div key={groupKey}>
                                <p className="px-2 pt-2 pb-1 text-xs font-medium text-muted border-t border-border first:border-t-0">{groupLabel(groupKey, list)}</p>
                                {list.map((gr) => {
                                  const active = gr.report_name === selectedGuardiumReport.report_name;
                                  return (
                                    <button key={gr.report_name} type="button" role="option" aria-selected={active}
                                      onClick={() => { setSwitcherOpen(false); selectGuardiumReport(gr); }}
                                      className={`w-full text-left px-2 py-1.5 rounded-md text-sm cursor-pointer ${active ? 'bg-surface-2 text-primary font-medium' : 'text-foreground hover:bg-surface-2'}`}
                                      title={templateDesc(gr) || rt.name(gr)}>
                                      {rt.name(gr)}
                                    </button>
                                  );
                                })}
                              </div>
                            ))}
                          </div>
                        </div>
                      )}
                    </div>
                    {selectedGuardiumReport.source === 'ai' && (
                      <StatusBadge tone="info" icon={Sparkles} label={t('aiBuilder.chipAi')} testId="report-ai-badge" className="shrink-0" />
                    )}
                    {templateDirty && canEditTemplates && (
                      <StatusBadge tone="warn" label={t('reportsPage.bar.unsavedShort')} title={t('reportsPage.bar.unsaved')} testId="report-unsaved" className="shrink-0" />
                    )}
                  </div>
                  <div className="flex items-center gap-2 shrink-0">
                    {canEditTemplates && <div ref={templateMenuRef} className="relative flex">
                      {/* Save: enabled only when there are changes; the arrow menu offers "save as new report". */}
                      <button
                        type="button"
                        onClick={handleSaveReportFilters}
                        disabled={!templateDirty || savingReportFilters || guardiumLoading || !!draftFrom}
                        title={templateDirty ? t('reportsPage.bar.saveChangesDesc', { name: rt.name(selectedGuardiumReport) }) : t('reportsPage.bar.noChanges')}
                        className="h-8 pl-3 pr-2.5 rounded-l-md border border-border-strong hover:bg-surface-2 text-sm font-medium text-foreground flex items-center gap-2 transition-colors cursor-pointer disabled:opacity-50 disabled:cursor-default"
                        data-testid="report-save"
                      >
                        {savingReportFilters ? <CubeLoader className="w-4 h-4 animate-spin" /> : <Save className="w-4 h-4 text-muted" />}
                        <span>{t('reportsPage.bar.save')}</span>
                      </button>
                      <button
                        type="button"
                        onClick={() => setTemplateMenuOpen(o => !o)}
                        className="h-8 px-2 rounded-r-md border border-l-0 border-border-strong hover:bg-surface-2 text-muted flex items-center transition-colors cursor-pointer"
                        aria-haspopup="menu"
                        aria-expanded={templateMenuOpen}
                        aria-label={t('reportsPage.bar.moreSave')}
                        title={t('reportsPage.bar.moreSave')}
                        data-testid="report-save-menu"
                      >
                        <ChevronDown className="w-3.5 h-3.5" />
                      </button>
                      {templateMenuOpen && (
                        <div role="menu" className="absolute right-0 top-9 z-50 w-72 rounded-lg border border-border bg-surface shadow-overlay p-1 text-sm">
                          <button
                            type="button"
                            role="menuitem"
                            onClick={() => { setTemplateMenuOpen(false); setSaveAsName(''); setSaveAsDesc(''); setIsSaveAsOpen(true); }}
                            disabled={savingReportFilters || guardiumLoading}
                            className="w-full text-left px-3 py-2 rounded-md hover:bg-surface-2 flex items-start gap-2.5 disabled:opacity-50 cursor-pointer"
                            data-testid="report-save-as"
                          >
                            <Copy className="w-4 h-4 mt-0.5 text-muted" />
                            <span>
                              <span className="block font-medium text-foreground">{t('reportsPage.bar.saveAsNew')}</span>
                              <span className="block text-xs text-muted">{t('reportsPage.bar.saveAsNewDesc')}</span>
                            </span>
                          </button>
                        </div>
                      )}
                    </div>}
                    {ticketScope && <PersonTicketPlanDialog open scope={ticketScope} onClose={() => setTicketScope(null)} />}
                    {/* One primary action (Run); the less frequent report actions share one overflow menu with their own role gates. */}
                    <RowActions
                      testId="report-more"
                      menuLabel={t('reportsPage.bar.more')}
                      items={[
                        { id: 'report-schedule', label: t('reportsPage.bar.schedule'), icon: CalendarClock, onSelect: scheduleCurrent, hidden: !(canSchedule && onSchedule) },
                        { id: 'report-alert', label: t('reportAlert.button'), icon: BellRing, onSelect: alertCurrent, hidden: !onAlert },
                        { id: 'report-open-tickets', label: t('reportsPage.bar.openTickets'), icon: Ticket, onSelect: openTicketsFromRows, hidden: !(ticketsOn && guardiumResults.length > 0) },
                        { id: 'report-edit', label: t('reportsPage.ctx.edit'), icon: Pencil, onSelect: () => void requestEdit(selectedGuardiumReport), hidden: !canEditTemplates, separatorBefore: true, testId: 'report-more-edit' },
                      ]}
                    />
                    <button
                      type="button"
                      onClick={() => refreshReport()}
                      title={t('reportsPage.controls.runTitle')}
                      aria-busy={guardiumLoading}
                      data-testid="report-run"
                      className="h-8 px-4 rounded-md bg-primary hover:bg-primary-hover text-primary-foreground text-sm font-medium flex items-center gap-2 transition-colors cursor-pointer"
                    >
                      {guardiumLoading ? <CubeLoader className="w-4 h-4 animate-spin" /> : <Play className="w-4 h-4 fill-current" />}
                      <span>{guardiumLoading ? t('reportsPage.controls.running') : t('reportsPage.controls.run')}</span>
                    </button>
                    {(guardiumLoading || guardiumCounting) && (
                      <button
                        type="button"
                        onClick={stopReportExecution}
                        className="h-8 px-3 rounded-md border border-danger/40 text-danger hover:bg-danger/10 text-sm font-medium flex items-center gap-2 transition cursor-pointer"
                        title={t('reportsPage.controls.stopTitle')}
                        data-testid="report-stop"
                      >
                        <Square className="w-3.5 h-3.5 fill-current" />
                        <span>{t('reportsPage.controls.stop')}</span>
                      </button>
                    )}
                  </div>
                </div>

                {draftFrom && draftFrom === selectedGuardiumReport.report_name && (
                  <div className="px-4 py-2 border-t border-border flex flex-wrap items-center gap-3 text-sm" data-testid="report-draft-banner">
                    <Sparkles className="w-4 h-4 text-muted shrink-0" />
                    <span className="flex-1 min-w-[240px] text-foreground">{t('reportsPage.draft.banner', { name: draftFrom })}</span>
                    <button
                      type="button"
                      onClick={() => { setSaveAsName(''); setSaveAsDesc(''); setIsSaveAsOpen(true); }}
                      className="h-8 px-3 rounded-md border border-border-strong text-foreground hover:bg-surface-2 text-xs font-medium flex items-center gap-1.5 cursor-pointer"
                    >
                      <Save className="w-3.5 h-3.5" />
                      {t('reportsPage.bar.saveAsNew')}
                    </button>
                    <button type="button" onClick={() => setDraftFrom(null)} className="h-8 px-2.5 text-xs text-muted hover:text-foreground cursor-pointer">
                      {t('reportsPage.draft.cancel')}
                    </button>
                  </div>
                )}

                {autoCreated && autoCreated.name === selectedGuardiumReport.report_name && (
                  <form
                    onSubmit={(e) => { e.preventDefault(); void submitRename(); }}
                    className="px-4 py-2 border-t border-border flex flex-wrap items-center gap-2 text-sm"
                    data-testid="report-auto-created"
                  >
                    <CheckCircle2 className="w-4 h-4 text-success shrink-0" />
                    <span className="text-foreground">{t('reportsPage.autoName.banner')}</span>
                    <label className="sr-only" htmlFor="report-auto-name">{t('reportsPage.autoName.nameLabel')}</label>
                    <input
                      id="report-auto-name"
                      value={renameDraft}
                      onChange={(e) => setRenameDraft(e.target.value)}
                      maxLength={120}
                      className="h-8 min-w-[220px] flex-1 max-w-md rounded-md border border-border bg-background px-2.5 text-sm text-foreground focus:outline-none focus:border-primary"
                      data-testid="report-auto-name"
                    />
                    <button
                      type="submit"
                      disabled={renameSaving || !renameDraft.trim() || renameDraft.trim() === autoCreated.name}
                      className="h-8 px-3 rounded-md border border-border-strong text-foreground hover:bg-surface-2 text-xs font-medium flex items-center gap-1.5 cursor-pointer disabled:opacity-50 disabled:cursor-default"
                      data-testid="report-auto-rename"
                    >
                      {renameSaving ? <CubeLoader className="w-3.5 h-3.5 animate-spin" /> : <Pencil className="w-3.5 h-3.5" />}
                      {t('reportsPage.autoName.rename')}
                    </button>
                    <button type="button" onClick={() => setAutoCreated(null)} className="h-8 px-2.5 text-xs text-muted hover:text-foreground cursor-pointer" data-testid="report-auto-dismiss">
                      {t('reportsPage.autoName.ok')}
                    </button>
                  </form>
                )}

                {/* Command bar: search, time range, add filter */}
                <div className="px-4 py-2 border-t border-border flex flex-wrap items-center gap-2">
                  <div className="relative flex-1 min-w-[200px] max-w-sm">
                    <Search className="w-4 h-4 text-muted absolute left-3 top-1/2 -translate-y-1/2 pointer-events-none" />
                    <input
                      type="text"
                      value={guardiumSearch}
                      onChange={e => { setGuardiumSearch(e.target.value); guardiumSearchRef.current = e.target.value; }}
                      onKeyDown={e => { if (e.key === 'Enter') refreshReport(); }}
                      placeholder={t('reportsPage.bar.searchPlaceholder')}
                      aria-label={t('reportsPage.bar.searchLabel')}
                      className={`w-full h-8 bg-background border border-border rounded-md pl-9 ${searchKindLabel ? 'pr-36' : 'pr-8'} text-sm text-foreground placeholder:text-muted focus:outline-none focus:border-primary`}
                    />
                    {searchKindLabel && (
                      // A term that looks like an identifier is searched as an exact match on the relevant column (server: report_search.go); the user sees this.
                      <span className="absolute right-8 top-1/2 -translate-y-1/2 inline-flex items-center gap-0.5">
                        <span
                          className="max-w-[7.5rem] truncate text-xs font-medium text-muted"
                          data-testid="report-search-kind"
                        >
                          {searchKindLabel}
                        </span>
                        <InfoHint text={t('reportsPage.bar.searchAs.hint', { kind: searchKindLabel })} />
                      </span>
                    )}
                    {guardiumSearch && (
                      <button
                        type="button"
                        onClick={() => { setGuardiumSearch(''); guardiumSearchRef.current = ''; refreshReport(); }}
                        className="absolute right-2 top-1/2 -translate-y-1/2 p-1 rounded text-muted hover:text-foreground cursor-pointer"
                        title={t('reportsPage.bar.clearSearch')}
                      >
                        <X className="w-3.5 h-3.5" />
                      </button>
                    )}
                  </div>
                  <InfoHint text={t('reportsPage.bar.searchRules')} label={t('reportsPage.bar.searchLabel')} />

                  <div className="relative flex items-center gap-2" data-keep-filter-editor>
                    <TimeRangePicker
                      options={REPORT_RANGES}
                      value={guardiumTimePreset}
                      onChange={handleGuardiumPreset}
                      ariaLabel={t('reportsPage.bar.timeRange')}
                      size="md"
                    />
                  {/* A custom (often deep-linked) range is stated next to the control so the effective period is never silent. */}
                  {guardiumTimePreset === 'custom' && guardiumFromDate && guardiumToDate && (
                    <span className="whitespace-nowrap text-xs text-muted tabular-nums" data-testid="reports-effective-range">{fmtWallClock(guardiumFromDate)} – {fmtWallClock(guardiumToDate)}</span>
                  )}
                  {showCustomDatePopover && customDraft && (
                    <div ref={datePopoverRef} data-testid="reports-custom-range" role="dialog" aria-label={t('reportsPage.customDate.title')}
                      className="absolute left-0 top-9 bg-surface border border-border rounded-lg shadow-overlay p-3 z-50 space-y-2 w-72">
                      <div className="flex items-center justify-between pb-2 border-b border-border text-sm font-medium">
                        <span>{t('reportsPage.customDate.title')}</span>
                        <button type="button" data-testid="reports-custom-range-close" aria-label={t('common.close')} onClick={() => { setShowCustomDatePopover(false); setCustomDraft(null); }} className="text-muted hover:text-foreground cursor-pointer">
                          <X className="w-3.5 h-3.5" />
                        </button>
                      </div>
                      <div className="space-y-1.5 text-xs">
                        <div>
                          <label className="text-xs text-muted block mb-1">{t('reports.from')}</label>
                          <input
                            type="datetime-local"
                            value={customDraft.from}
                            onChange={e => { const v = e.target.value; setCustomDraft((d) => ({ from: v, to: d?.to ?? '' })); }}
                            data-testid="reports-custom-from"
                            className="w-full bg-background border border-border rounded-md px-2 h-8 text-xs font-mono text-foreground focus:outline-none focus:border-primary"
                          />
                        </div>
                        <div>
                          <label className="text-xs text-muted block mb-1">{t('reports.to')}</label>
                          <input
                            type="datetime-local"
                            value={customDraft.to}
                            onChange={e => { const v = e.target.value; setCustomDraft((d) => ({ from: d?.from ?? '', to: v })); }}
                            data-testid="reports-custom-to"
                            className="w-full bg-background border border-border rounded-md px-2 h-8 text-xs font-mono text-foreground focus:outline-none focus:border-primary"
                          />
                        </div>
                        <p className="text-xs text-muted" data-testid="reports-zone-hint">{t('reportsPage.bar.zoneHint', { zone: timeZone })}</p>
                      </div>
                      <button
                        type="button"
                        data-testid="reports-custom-apply"
                        onClick={() => {
                          const { from, to } = customDraft;
                          setGuardiumFromDate(from);
                          setGuardiumToDate(to);
                          setShowCustomDatePopover(false);
                          setCustomDraft(null);
                          executeGuardiumReport(1, selectedGuardiumReport, guardiumExtraParams, from, to, undefined, undefined, true);
                        }}
                        className="w-full h-8 border border-border-strong text-foreground hover:bg-surface-2 text-sm font-medium rounded-md mt-1 cursor-pointer"
                      >
                        {t('reportsPage.controls.applyAndRun')}
                      </button>
                    </div>
                  )}

                  </div>

                  {/* "Add filter" at the start of the row: every field (e.g. Response Time) is added from here; quick filters sit to its right. */}
                  <AddFilterMenu
                    onPick={keyName => {
                      const idx = guardiumExtraParams.length;
                      const exists = guardiumExtraParams.findIndex(p => p.key.toLowerCase() === keyName.toLowerCase());
                      addCustomParam(keyName, isNumericFilterKey(keyName) ? buildFilterValue('gte', '') : '');
                      setEditingFilterIdx(exists >= 0 ? exists : idx);
                    }}
                    usedKeys={new Set(guardiumExtraParams.map(p => p.key.toLowerCase()))}
                  />
                  <QuickFilterMenu
                    onPick={k => { addCustomParam(k, ''); setEditingFilterIdx(guardiumExtraParams.length); }}
                    usedKeys={new Set(guardiumExtraParams.map(p => p.key.toLowerCase()))}
                  />
                  {guardiumExtraParams.map((param, idx) => {
                    const { op, operand } = parseFilterValueUI(param.value);
                    const field = FIELD_CATALOG.find(c => c.key === param.key);
                    const dictLabel = t(`reportsUi.inline.col.${param.key}.label`);
                    const label = param.key.startsWith('qs_') ? t(`aiBuilder.qs.${param.key}`) : dictLabel !== `reportsUi.inline.col.${param.key}.label` ? dictLabel : (field?.label || param.key);
                    const active = editingFilterIdx === idx;
                    return (
                      <span
                        key={`${param.key}_${idx}`}
                        className={`inline-flex items-center h-8 rounded-md border text-sm transition-colors ${
                          active ? 'border-primary bg-surface-2' : operand ? 'border-border-strong' : 'border-dashed border-warning'
                        }`}
                      >
                        <button
                          type="button"
                          onClick={() => setEditingFilterIdx(active ? null : idx)}
                          className="h-full pl-2.5 pr-1.5 flex items-center gap-1.5 cursor-pointer max-w-[360px]"
                          title={t('reportsPage.bar.editFilter')}
                        >
                          {specialText(t, param.key, param.value, label) ? (
                            <span className="font-medium text-foreground truncate" data-testid="report-filter-chip-special">{specialText(t, param.key, param.value, label)}</span>
                          ) : (<>
                          <span className="font-medium text-foreground truncate">{label}</span>
                          <span className="text-muted text-xs shrink-0">{t(`reportsPage.op.${op}`)}</span>
                          </>)}
                          <span className={`font-mono text-xs truncate ${operand ? 'text-foreground' : 'text-warning'} ${specialText(t, param.key, param.value, label) ? 'hidden' : ''}`}>
                            {operand ? (boundGroupName(operand) ?? (param.key === 'login_attempt' && t(`reportsPage.loginAttempt.${operand}`) !== `reportsPage.loginAttempt.${operand}` ? t(`reportsPage.loginAttempt.${operand}`) : operand)) : t('reportsPage.bar.enterValue')}
                          </span>
                        </button>
                        <button
                          type="button"
                          onClick={() => { removeGuardiumParam(idx); setEditingFilterIdx(null); }}
                          className="h-full pr-2 pl-1 text-muted hover:text-danger cursor-pointer"
                          aria-label={t('reportsPage.filterRow.removeTitle')}
                          title={t('reportsPage.filterRow.removeTitle')}
                        >
                          <X className="w-3.5 h-3.5" />
                        </button>
                      </span>
                    );
                  })}
                  {(guardiumExtraParams.length > 0 || guardiumSearch || fullSQLOnly || reportGroupBy) && (
                    <button
                      type="button"
                      onClick={() => {
                        setGuardiumExtraParams([]);
                        setGuardiumSearch('');
                        guardiumSearchRef.current = '';
                        setFullSQLOnly(false);
                        setReportGroupBy('');
                        setEditingFilterIdx(null);
                        refreshReport({ params: [] });
                      }}
                      className="h-8 px-2 text-sm text-muted hover:text-danger flex items-center gap-1.5 transition-colors cursor-pointer"
                      title={t('reportsPage.panel.resetAllTitle')}
                    >
                      <RotateCcw className="w-3.5 h-3.5" />
                      {t('reportsPage.panel.clear')}
                    </button>
                  )}

                  {/* Editor of the selected filter */}
                  {editingFilterIdx !== null && guardiumExtraParams[editingFilterIdx] && (
                    <div
                      ref={filterEditorRef}
                      className="absolute left-4 right-4 top-full -mt-1 z-40 rounded-lg border border-border bg-surface shadow-overlay p-4 space-y-3 max-w-3xl"
                    >
                      <FilterRowEditor
                        paramKey={guardiumExtraParams[editingFilterIdx].key}
                        value={guardiumExtraParams[editingFilterIdx].value}
                        onValueChange={newVal => updateGuardiumParam(editingFilterIdx, guardiumExtraParams[editingFilterIdx].key, newVal)}
                        onFieldChange={newKey => changeGuardiumParamField(editingFilterIdx, newKey)}
                        onRemove={() => { removeGuardiumParam(editingFilterIdx); setEditingFilterIdx(null); }}
                        onRun={() => { setEditingFilterIdx(null); refreshReport(); }}
                        groups={filterGroups}
                        groupsLoading={filterGroupsLoading}
                        fromDate={guardiumFromDate}
                        toDate={guardiumToDate}
                        usedKeys={new Set(guardiumExtraParams.map(p => p.key.toLowerCase()))}
                      />
                      <div className="flex items-center justify-between gap-3">
                        <span className="text-xs text-muted">{isNumericFilterKey(guardiumExtraParams[editingFilterIdx].key) ? t('reportsPage.panel.hintNumeric') : t('reportsPage.panel.hintDefault')}</span>
                        <button
                          type="button"
                          onClick={() => { setEditingFilterIdx(null); refreshReport(); }}
                          className="h-8 px-3 rounded-md border border-border-strong text-foreground hover:bg-surface-2 text-sm font-medium flex items-center gap-1.5 cursor-pointer"
                        >
                          <Play className="w-3.5 h-3.5 fill-current" />
                          {t('reportsPage.controls.applyAndRun')}
                        </button>
                      </div>
                    </div>
                  )}
                </div>
              </div>


              {noticeBanner}
              <ReportArchiveNotice info={archiveUnreachableOf({ source: guardiumSource, countSource: guardiumCountSource })} />

              <div className="flex-1 flex flex-col overflow-hidden relative min-h-0 [@media(max-width:767px)]:min-h-[30rem] bg-background">
                {guardiumColumns.length > 0 ? (
                  <ReportDataTable
                    data={guardiumResults}
                    columns={guardiumColumns}
                    reportName={selectedGuardiumReport.report_name}
                    exportName={rt.name(selectedGuardiumReport)}
                    isLoading={guardiumLoading}
                    emptyMessage={guardiumNotice?.empty ? guardiumNotice.text : undefined}
                    fullSqlOnly={fullSQLOnly || sqlToggle === 'locked'}
                    highlight={resultHighlight}
                    loadingElapsedSeconds={guardiumElapsedSeconds}
                    totalServerCount={guardiumTotalCount ?? undefined}
                    totalServerCountExact={guardiumTotalCountExact}
                    hasMore={guardiumHasMore}
                    isCounting={guardiumCounting}
                    countError={guardiumCountError}
                    footerMeta={{
                      duration: guardiumDurationMs !== null ? t('reportsPage.kpi.duration', { d: fmtMs(guardiumDurationMs) }) : undefined,
                      zone: timeZone,
                      cold: <ReportSourceChip view={reportSourceView({ source: guardiumSource, countSource: guardiumCountSource, countDone: guardiumTotalCountExact && !guardiumCounting, coldSource: guardiumColdSource })} />,
                    }}
                    onRetryCount={() => {
                      if (activeCountPayloadRef.current) void loadReportTotal(activeCountKeyRef.current, activeCountPayloadRef.current);
                    }}
                    timePreset={guardiumTimePreset}
                    fromDate={guardiumFromDate}
                    toDate={guardiumToDate}
                    onServerExport={canExport ? serverExportReport : undefined}
                    pageIndex={guardiumPageIndex}
                    pageSize={guardiumFetchSize}
                    sorting={guardiumSorting}
                    onSortingChange={(newSorting) => {
                      setGuardiumSorting(newSorting);
                      executeGuardiumReport(1, undefined, undefined, undefined, undefined, undefined, newSorting);
                    }}
                    onPageChange={(newPageIndex) => {
                      executeGuardiumReport(newPageIndex + 1);
                    }}
                    onPageSizeChange={(newPageSize) => {
                      setGuardiumFetchSize(newPageSize);
                      executeGuardiumReport(1, undefined, undefined, undefined, undefined, newPageSize);
                    }}
                    onRefresh={() => refreshReport({ page: guardiumPageIndex + 1 })}
                    onApplyTimePreset={applyTimePreset}
                    onColumnOrderChange={(newOrder) => {
                      setGuardiumColumns(newOrder);
                      setColumnsTouched(true);
                    }}
                    className="flex-1 h-full min-h-0"
                    toolbarLeading={<>
                      {fullSQLColumn && sqlToggle !== 'hidden' && (
                        <button
                          type="button"
                          aria-pressed={fullSQLOnly || sqlToggle === 'locked'}
                          disabled={sqlToggle === 'locked'}
                          title={sqlToggle === 'locked' ? t('reportsPage.panel.fullSqlLocked') : t('reportsPage.panel.fullSqlTitle')}
                          data-testid="report-full-sql"
                          onClick={() => { setFullSQLOnly(!fullSQLOnly); refreshReport({ page: 1 }); }}
                          className={`h-8 px-2.5 rounded-md border text-sm font-medium transition-colors cursor-pointer ${
                            fullSQLOnly || sqlToggle === 'locked' ? 'border-primary bg-surface-2 text-foreground' : 'border-border-strong text-muted hover:text-foreground hover:bg-surface-2'
                          }`}
                        >
                          {t('reportsPage.panel.fullSqlOnly')}
                        </button>
                      )}
                      {selectedGuardiumReport?.summary === 'sessions' && (
                        <InfoHint text={t('reportsPage.panel.sessionsHint')} testId="report-sessions-info" />
                      )}
                      {selectedGuardiumReport && !selectedGuardiumReport.summary && (
                        <label
                          className={`h-8 pl-2.5 pr-1 rounded-md border text-sm font-medium flex items-center gap-1.5 transition-colors ${
                            reportGroupBy ? 'border-primary bg-surface-2 text-foreground' : 'border-border-strong text-muted hover:text-foreground'
                          }`}
                          title={t('reportsPage.panel.groupByTitle')}
                        >
                          {t('reportsPage.panel.groupBy')}
                          <select
                            value={reportGroupBy}
                            onChange={e => { setReportGroupBy(e.target.value); refreshReport(); }}
                            className="bg-transparent outline-none cursor-pointer text-sm"
                            aria-label={t('reportsPage.panel.groupByTitle')}
                          >
                            <option value="">{t('reportsPage.panel.groupByOff')}</option>
                            {REPORT_GROUP_DIMS.map(d => (
                              <option key={d} value={d}>{t(`reportsPage.panel.groupDims.${d}`)}</option>
                            ))}
                          </select>
                        </label>
                      )}
                    </>}
                  />
                ) : guardiumLoading ? (
                  <div className="flex flex-col items-center justify-center flex-1 py-24 text-muted">
                    <CubeLoader className="w-8 h-8 animate-spin text-primary mb-2" />
                    <p className="text-xs font-semibold text-foreground">{t('reportsPage.canvas.loading', { n: guardiumElapsedSeconds })}</p>
                    <p className="text-xs text-muted mt-0.5 font-mono">{rt.name(selectedGuardiumReport)}</p>
                  </div>
                ) : (
                  <div className="flex flex-col items-center justify-center flex-1 py-20 text-muted">
                    <Database className="w-10 h-10 mb-2.5 opacity-25 text-primary" />
                    <p className="text-sm font-semibold text-foreground">{t('reportsPage.canvas.readyTitle')}</p>
                    {/* No separate "Run" button: the Run in the top bar is used. */}
                    <p className="text-xs text-muted mt-1">{t('reportsPage.canvas.readyHint')}</p>
                  </div>
                )}
              </div>
            </div>
          ) : (
            <div className="flex-1 flex flex-col items-center justify-center text-muted p-8">
              <FileText className="w-12 h-12 mb-3 opacity-20" />
              <p className="text-sm font-semibold text-foreground">{t('reportsPage.empty.selectTitle')}</p>
              <p className="text-xs text-muted mt-1">{t('reportsPage.empty.selectDesc')}</p>
            </div>
          )}
        </div>
      </div>

      {usageAsk && (
        <ReportUsageDialog
          reportName={rt.name(usageAsk.rep)}
          usage={usageAsk.usage}
          onEdit={() => handleEditReport(usageAsk.rep, true)}
          onCopy={() => handleCopyReport(usageAsk.rep, true)}
          onCancel={() => setUsageAsk(null)}
        />
      )}

      {reportContextMenu && (
        <div
          ref={reportContextMenuRef}
          style={{ top: reportContextMenu.y, left: reportContextMenu.x }}
          className="fixed bg-surface border border-border rounded-lg shadow-overlay p-1 z-[9999] min-w-[200px] font-sans select-none text-sm"
          onClick={(e) => e.stopPropagation()}
          onMouseDown={(e) => e.stopPropagation()}
        >
          <div className="px-2.5 py-1.5 border-b border-border mb-1 flex items-center justify-between gap-2">
            <span className="font-medium text-sm text-foreground truncate max-w-[180px]" title={rt.name(reportContextMenu.report)}>
              {rt.name(reportContextMenu.report)}
            </span>
          </div>

          <button
            type="button"
            onClick={() => void requestEdit(reportContextMenu.report)}
            className="w-full text-left px-2.5 py-1.5 rounded-md hover:bg-surface-2 text-foreground flex items-center gap-2 transition-colors cursor-pointer"
          >
            <Pencil className="w-3.5 h-3.5 text-muted" />
            <span>{t('reportsPage.ctx.edit')}</span>
          </button>

          <button
            type="button"
            onClick={() => handleCopyReport(reportContextMenu.report)}
            className="w-full text-left px-2.5 py-1.5 rounded-md hover:bg-surface-2 text-foreground flex items-center gap-2 transition-colors cursor-pointer"
          >
            <Copy className="w-3.5 h-3.5 text-muted" />
            <span>{t('reportsPage.ctx.copy')}</span>
          </button>

          <div className="my-1 border-t border-border" />

          <button
            type="button"
            onClick={() => handleDeleteReport(reportContextMenu.report)}
            className="w-full text-left px-2.5 py-1.5 rounded-md hover:bg-danger/10 text-danger flex items-center gap-2 transition-colors cursor-pointer"
          >
            <Trash2 className="w-3.5 h-3.5" />
            <span>{t('reportsPage.ctx.delete')}</span>
          </button>
        </div>
      )}

      {isSaveAsOpen && (
        <div
          className="fixed inset-0 bg-black/50 z-[99999] flex items-center justify-center p-4"
          onClick={() => { if (!saveAsSaving) setIsSaveAsOpen(false); }}
        >
          <div
            ref={saveAsRef}
            tabIndex={-1}
            role="dialog"
            aria-modal="true"
            aria-label={t('reportsPage.controls.saveAs')}
            className="bg-surface border border-border rounded-lg shadow-overlay max-w-md w-full text-foreground outline-none"
            onClick={(e) => e.stopPropagation()}
          >
            <div className="px-5 py-3 border-b border-border">
              <h3 className="text-sm font-medium">{t('reportsPage.controls.saveAs')}</h3>
              <p className="text-xs text-muted mt-0.5 leading-relaxed">
                <strong className="font-medium text-foreground">{rt.name(selectedGuardiumReport)}</strong> {t('reportsPage.saveAs.body', { n: guardiumExtraParams.length })}
              </p>
            </div>

            <div className="p-5 space-y-3">
              <div>
                <label className="block text-xs font-medium text-muted mb-1">
                  {t('reportsPage.saveAs.nameLabel')} <span className="text-danger">*</span>
                </label>
                <input
                  type="text"
                  value={saveAsName}
                  autoFocus
                  onChange={e => setSaveAsName(e.target.value)}
                  onKeyDown={e => { if (e.key === 'Enter' && saveAsName.trim()) submitSaveAsReport(); }}
                  placeholder={t('reportsPage.saveAs.namePlaceholder')}
                  className="w-full h-8 bg-background border border-border rounded-md px-3 text-sm text-foreground placeholder:text-muted focus:outline-none focus:border-primary transition"
                />
              </div>
              <div>
                <label className="block text-xs font-medium text-muted mb-1">
                  {t('reportsPage.saveAs.descLabel')}
                </label>
                <input
                  type="text"
                  value={saveAsDesc}
                  onChange={e => setSaveAsDesc(e.target.value)}
                  placeholder={t('reportsPage.saveAs.descPlaceholder')}
                  className="w-full h-8 bg-background border border-border rounded-md px-3 text-sm text-foreground placeholder:text-muted focus:outline-none focus:border-primary transition"
                />
              </div>
              {(() => {
                const sum = viewSummary();
                return (
                  <div className="border-t border-border pt-3 text-xs space-y-1" data-testid="save-as-summary">
                    <div className="font-medium text-foreground">{t('reportsPage.saveAs.summaryTitle')}</div>
                    <div><span className="text-muted">{t('reportsPage.saveAs.sumFilters')}: </span>{sum.filters.length ? sum.filters.join('; ') : t('reportsPage.saveAs.none')}</div>
                    {sum.search && <div><span className="text-muted">{t('reportsPage.saveAs.sumSearch')}: </span>{sum.search}</div>}
                    <div><span className="text-muted">{t('reportsPage.saveAs.sumRange')}: </span>{guardiumTimePreset === 'custom' ? t('reportsPage.saveAs.customRange') : t(`timeRange.${guardiumTimePreset}`)}</div>
                    {reportGroupBy && <div><span className="text-muted">{t('reportsPage.panel.groupBy')}: </span>{t(`reportsPage.panel.groupDims.${reportGroupBy}`)}</div>}
                    {/* In count mode the on-screen columns are the count's columns; the report keeps its row columns. */}
                    <div><span className="text-muted">{t('reportsPage.saveAs.sumColumns')}: </span>{reportGroupBy ? getReportDefaultColumns(selectedGuardiumReport).length : (guardiumColumns.length || getReportDefaultColumns(selectedGuardiumReport).length)}</div>
                  </div>
                );
              })()}
            </div>

            <div className="px-5 py-3 border-t border-border flex items-center justify-end gap-2">
              <button
                type="button"
                disabled={saveAsSaving}
                onClick={() => setIsSaveAsOpen(false)}
                className="h-8 px-3 rounded-md border border-border-strong hover:bg-surface-2 text-foreground text-sm font-medium transition-colors cursor-pointer disabled:opacity-50"
              >
                {t('reportsPage.saveAs.cancel')}
              </button>
              <button
                type="button"
                disabled={saveAsSaving || !saveAsName.trim()}
                onClick={submitSaveAsReport}
                className="h-8 px-3 rounded-md bg-primary hover:bg-primary-hover text-primary-foreground text-sm font-medium flex items-center gap-1.5 transition-colors cursor-pointer disabled:opacity-50"
              >
                {saveAsSaving ? <CubeLoader className="w-3.5 h-3.5 animate-spin" /> : <Save className="w-3.5 h-3.5" />}
                <span>{saveAsSaving ? t('reportsPage.saveAs.saving') : t('reportsPage.saveAs.saveButton')}</span>
              </button>
            </div>
          </div>
        </div>
      )}

      {newChooserOpen && (
        <div className="fixed inset-0 bg-black/50 z-[99999] flex items-center justify-center p-4" onClick={() => setNewChooserOpen(false)}>
          <div ref={chooserRef} tabIndex={-1} role="dialog" aria-modal="true" aria-label={t('reportsPage.newChooser.title')} className="bg-surface border border-border rounded-lg shadow-overlay max-w-lg w-full text-foreground outline-none" onClick={(e) => e.stopPropagation()} data-testid="report-new-chooser">
            <div className="flex items-center justify-between gap-3 px-5 py-3 border-b border-border">
              <h3 className="text-sm font-medium">{t('reportsPage.newChooser.title')}</h3>
              <button type="button" onClick={() => setNewChooserOpen(false)} className="p-1 rounded-md text-muted hover:text-foreground hover:bg-surface-2 cursor-pointer" aria-label={t('reportsPage.saveAs.cancel')}>
                <X className="w-4 h-4" />
              </button>
            </div>
            <div className="px-5 py-4 space-y-2 border-b border-border">
              <div className="flex items-baseline gap-2">
                <span className="text-sm font-medium">{t('reportsPage.newChooser.fromExisting')}</span>
                <span className="text-xs text-muted">{t('reportsPage.newChooser.recommended')}</span>
              </div>
              <p className="text-xs text-muted">{t('reportsPage.newChooser.fromExistingDesc')}</p>
              <div className="flex gap-2">
                {/* min-w-0: the <select> could not shrink below its longest option and pushed the "Start" button out of the card. */}
                <select
                  value={newBase}
                  onChange={(e) => setNewBase(e.target.value)}
                  className="flex-1 min-w-0 h-8 bg-background border border-border rounded-md px-2 text-sm"
                  data-testid="report-new-base"
                >
                  {reportGroups.map(([groupKey, list]) => (
                    <optgroup key={groupKey} label={groupLabel(groupKey, list)}>
                      {list.map((r) => (
                        <option key={r.report_name} value={r.report_name}>{rt.name(r)}</option>
                      ))}
                    </optgroup>
                  ))}
                </select>
                <button
                  type="button"
                  disabled={!newBase}
                  onClick={() => {
                    const base = guardiumReports.find(r => r.report_name === newBase);
                    if (!base) return;
                    setNewChooserOpen(false);
                    setDraftFrom(base.report_name);
                    selectGuardiumReport(base);
                  }}
                  className="h-8 px-3 shrink-0 whitespace-nowrap rounded-md bg-primary hover:bg-primary-hover text-primary-foreground text-sm font-medium flex items-center gap-1.5 cursor-pointer disabled:opacity-50"
                  data-testid="report-new-start"
                >
                  {t('reportsPage.newChooser.start')}
                  <ArrowRight className="w-4 h-4" />
                </button>
              </div>
            </div>
            {onSemanticCreate && semanticAvailable && (
              <button
                type="button"
                onClick={() => {
                  setNewChooserOpen(false);
                  onSemanticCreate();
                }}
                className="w-full text-left px-5 py-3 border-b border-border last:border-b-0 hover:bg-surface-2 cursor-pointer"
                data-testid="report-new-semantic"
              >
                <div className="text-sm font-medium">{t('reportsPage.newChooser.semantic')}</div>
                <div className="text-xs text-muted mt-0.5">{t('reportsPage.newChooser.semanticDesc')}</div>
              </button>
            )}
            <button
              type="button"
              onClick={() => {
                setNewChooserOpen(false);
                setInlineReportConfig({ isOpen: true, isEditing: false, reportName: '', reportDesc: '', columns: [], timeRange: '24h', originalName: '' });
              }}
              className="w-full text-left px-5 py-3 border-b border-border last:border-b-0 hover:bg-surface-2 cursor-pointer"
              data-testid="report-new-blank"
            >
              <div className="text-sm font-medium">{t('reportsPage.newChooser.blank')}</div>
              <div className="text-xs text-muted mt-0.5">{t('reportsPage.newChooser.blankDesc')}</div>
            </button>
          </div>
        </div>
      )}

      {reportToDelete && (
        <div 
          className="fixed inset-0 bg-black/50 z-[99999] flex items-center justify-center p-4"
          onClick={() => {
            if (!isDeletingReport) setReportToDelete(null);
          }}
        >
          <div
            ref={deleteRef}
            tabIndex={-1}
            role="dialog"
            aria-modal="true"
            className="bg-surface border border-border rounded-lg shadow-overlay max-w-md w-full text-foreground outline-none"
            onClick={(e) => e.stopPropagation()}
          >
            <div className="px-5 py-4">
              <div className="flex-1 min-w-0">
                <h3 className="text-sm font-medium text-foreground">
                  {t('reportsPage.ctx.delete')}
                </h3>
                <p className="text-sm text-muted mt-1 leading-relaxed">
                  {t('reportsPage.deleteModal.confirmPrefix')}<strong className="text-foreground font-medium font-mono break-all">{rt.name(reportToDelete)}</strong>{t('reportsPage.deleteModal.confirmSuffix')}
                </p>
                <p className="text-xs text-danger mt-1 font-medium">
                  {t('reportsPage.deleteModal.warning')}
                </p>
              </div>
            </div>

            <div className="px-5 py-3 border-t border-border flex items-center justify-end gap-2">
              <button
                type="button"
                disabled={isDeletingReport}
                onClick={() => setReportToDelete(null)}
                className="h-8 px-3 rounded-md border border-border-strong hover:bg-surface-2 text-foreground text-sm font-medium transition-colors cursor-pointer disabled:opacity-50"
              >
                {t('reportsPage.saveAs.cancel')}
              </button>
              <button
                type="button"
                disabled={isDeletingReport}
                onClick={confirmDeleteReport}
                className="h-8 px-3 rounded-md bg-danger hover:brightness-110 text-danger-foreground text-sm font-medium transition flex items-center gap-1.5 cursor-pointer disabled:opacity-50"
              >
                {isDeletingReport ? (
                  <>
                    <CubeLoader className="w-3.5 h-3.5 animate-spin" />
                    <span>{t('reportsPage.deleteModal.deleting')}</span>
                  </>
                ) : (
                  <>
                    <Trash2 className="w-3.5 h-3.5" />
                    <span>{t('reportsPage.deleteModal.confirmButton')}</span>
                  </>
                )}
              </button>
            </div>
          </div>
        </div>
      )}
    </div>
  );
}

// Reports: the report screen and scheduled deliveries are two tabs. The report screen stays mounted across tab switches (selected report, filters and
// result are kept); the deliveries tab loads on first open.
function ReportsHub() {
  const { t } = useI18n();
  const hub = useHub('reports');
  const [prefill, setPrefill] = useState<DeliveryPrefill | null>(null);
  const [openName, setOpenName] = useState<string | null>(null);
  const [openOverride, setOpenOverride] = useState<ReportOpenOverride | null>(null);
  const [deliveriesMounted, setDeliveriesMounted] = useState(false);
  const [createMounted, setCreateMounted] = useState(false);
  const [scheduled, setScheduled] = useState<Set<string>>(new Set());
  // "New report" -> "Describe in natural language": the dialog that turns a question into a report draft.
  const [semanticOpen, setSemanticOpen] = useState(false);
  const [semanticWanted, setSemanticWanted] = useState(false);
  const semanticReady = useSemanticReportAvailable(semanticWanted);
  const active = hub.active;
  // Scheduled delivery is Enterprise (scheduled_reports): Community does not request the "Schedule" button or the delivery list.
  const scheduleOn = useCapabilities().hasCapability('scheduled_reports');
  // Report alert: same capability as scheduled delivery + alerts; creating one is open to admins (same as creating an alert rule).
  const alertCaps = useCapabilities();
  const { canConfigure: isAdminUser } = useConfigAccess();
  const alertOn = scheduleOn && alertCaps.hasCapability('alerts') && isAdminUser;
  const [alertPrefill, setAlertPrefill] = useState<AlertPrefill | null>(null);
  const [alertMeta, setAlertMeta] = useState<ReportAlertMeta | null>(null);
  const loadAlerts = useCallback(async () => {
    const res = await fetchWithRetry<ReportAlertMeta>('/api/v1/assurance/report-alerts', { useCache: false, maxRetries: 0 });
    if (res.ok && res.data) setAlertMeta(res.data);
  }, []);
  useEffect(() => {
    if (active === 'catalog' && scheduleOn) void loadAlerts();
  }, [active, scheduleOn, loadAlerts]);
  const alertCounts = useMemo(() => {
    const m = new Map<string, number>();
    for (const a of alertMeta?.alerts || []) m.set(a.report_name, (m.get(a.report_name) || 0) + 1);
    return m;
  }, [alertMeta]);
  useEffect(() => {
    if (active === 'deliveries') setDeliveriesMounted(true);
    if (active === 'create') setCreateMounted(true);
    if (active !== 'catalog' || !scheduleOn) return;
    let alive = true;
    void fetchWithRetry<{ deliveries: { name: string; report_name: string; enabled: boolean }[] }>('/api/v1/reports/deliveries', { useCache: false, maxRetries: 0 }).then((res) => {
      if (alive && res.ok && res.data) {
        deliveryListRef.current = (res.data.deliveries || []) as { name: string; report_name: string }[];
        setScheduled(new Set((res.data.deliveries || []).filter(d => d.enabled).map(d => d.report_name)));
      }
    });
    return () => {
      alive = false;
    };
  }, [active, scheduleOn]);
  // Where a report is used (alerts and deliveries point at it by name): read fresh when "Edit" is chosen; the last lists are the fallback.
  const deliveryListRef = useRef<{ name: string; report_name: string }[]>([]);
  const alertListRef = useRef<{ name: string; report_name: string }[]>([]);
  useEffect(() => { alertListRef.current = alertMeta?.alerts || []; }, [alertMeta]);
  const loadUsage = useCallback(async (reportName: string): Promise<ReportUsage> => {
    const [al, dl] = await Promise.all([
      fetchWithRetry<ReportAlertMeta>('/api/v1/assurance/report-alerts', { useCache: false, maxRetries: 0 }),
      fetchWithRetry<{ deliveries: { name: string; report_name: string }[] }>('/api/v1/reports/deliveries', { useCache: false, maxRetries: 0 }),
    ]);
    if (al.ok && al.data) alertListRef.current = al.data.alerts || [];
    if (dl.ok && dl.data) deliveryListRef.current = dl.data.deliveries || [];
    return usageOf(reportName, alertListRef.current, deliveryListRef.current);
  }, []);
  const clearPrefill = useCallback(() => setPrefill(null), []);
  // "Create with AI" -> open / save / schedule the report: same save-and-open path (create) and catalogue viewer; the saved report carries source:"ai".
  const openFromBuilder = useCallback((r: { name: string; params: { key: string; value: string }[]; from: string; to: string; group_by?: string }, question: string, mode: BuilderMode) => {
    setOpenOverride({ params: r.params, from: r.from, to: r.to, group_by: r.group_by, ...(mode === 'open' ? {} : { create: question, source: 'ai' as const, schedule: mode === 'schedule', alert: mode === 'alert' }) });
    setOpenName(r.name);
    hub.setTab('catalog');
  }, [hub]);
  const openSemantic = useCallback(() => setSemanticOpen(true), []);
  // Deep link (Dashboards -> Access and Activity -> right-click "View in report"): ?open=<report>&from=<ISO>&to=<ISO>&rp=<filter>&rv=<value>[...].
  // The report opens with this filter and range (same path as the assistant's "open in report"); the parameters are removed from the URL (so a refresh does not reopen it).
  const sp = useSearchParams();
  const router = useRouter();
  const pathname = usePathname();
  // Legacy links (/reports?tab=ai) go to the Assistant page.
  useEffect(() => {
    if (sp.get('tab') === 'ai') router.replace('/assistant');
  }, [sp, router]);
  useEffect(() => {
    const name = sp.get('open');
    if (!name) return;
    const from = sp.get('from') || '';
    const to = sp.get('to') || '';
    const keys = sp.getAll('rp');
    const vals = sp.getAll('rv');
    const params = keys.map((k, i) => ({ key: k, value: vals[i] ?? '' })).filter((x) => x.key && x.value);
    if (from && to && !Number.isNaN(Date.parse(from)) && !Number.isNaN(Date.parse(to))) {
      // new=1 (assistant "open in report"): the report is saved to My reports as a new report; nt = name suggestion (the question).
      const create = sp.get('new') === '1' ? (sp.get('nt') || '') : undefined;
      setOpenOverride({ params, from, to, merge: sp.get('merge') === '1', preset: sp.get('win') === 'all' || sp.get('win') === '1y' ? '1y' : undefined, group_by: sp.get('group_by') || undefined, create, source: create !== undefined ? 'ai' : undefined, toExclusive: sp.get('toex') === '1' });
    } else {
      setOpenOverride(null);
    }
    setOpenName(name);
    const rest = new URLSearchParams(sp.toString());
    for (const k of ['open', 'from', 'to', 'toex', 'win', 'new', 'nt']) rest.delete(k);
    // Kept for the reload (read back by the console): the link's filters (rp / rv / merge / group_by) and its range as rr / rf / rt.
    if (from && to && !Number.isNaN(Date.parse(from)) && !Number.isNaN(Date.parse(to))) {
      const all = sp.get('win') === 'all' || sp.get('win') === '1y';
      rest.set(RANGE_URL_KEY, all ? '1y' : 'custom');
      if (!all) { rest.set('rf', from); rest.set('rt', to); }
    }
    rest.set('tab', 'catalog');
    // The report being opened stays in the URL (?report=), so a reload reopens it; the open console writes the same value once it is selected.
    rest.set(REPORT_URL_KEY, name);
    router.replace(`${pathname}?${rest.toString()}`);
  }, [sp, router, pathname]);
  // Legacy Reports -> Change compliance links (?tab=changes, including those in alert e-mails): go to Assurance Center -> Change compliance;
  // the status/user filters are kept.
  useEffect(() => {
    if (sp.get('tab') !== 'changes') return;
    const rest = new URLSearchParams(sp.toString());
    rest.delete('tab');
    const q = rest.toString();
    router.replace(`/assurance/changes${q ? `?${q}` : ''}`);
  }, [sp, router]);
  // Legacy Reports -> Ask links (?tab=ask): the catalogue opens, and the natural-language create dialog appears when a model exists.
  useEffect(() => {
    if (sp.get('tab') !== 'ask') return;
    // Same gate as "+ New" -> "Create new report" (administrators); other roles land on the catalogue only.
    if (isAdminUser) setSemanticWanted(true);
    const rest = new URLSearchParams(sp.toString());
    rest.set('tab', 'catalog');
    router.replace(`${pathname}?${rest.toString()}`);
  }, [sp, router, pathname, isAdminUser]);
  useEffect(() => {
    if (semanticWanted && semanticReady) {
      setSemanticOpen(true);
      setSemanticWanted(false);
    }
  }, [semanticWanted, semanticReady]);
  const semanticRef = useRef<HTMLDivElement>(null);
  useModalFocus(semanticRef, semanticOpen, () => setSemanticOpen(false));
  return (
    <div className="flex-1 flex flex-col bg-background h-screen max-h-screen text-foreground font-sans overflow-hidden">
      <PageHeader icon={FileText} title={t('reports.title')} info={t('reportsPage.pageInfo')} guide="using/reports/" tabs={hub.tabs} active={active} onTab={hub.setTab} />
      {hub.blocked || hub.tabs.length === 0 ? (
        <div className="p-5"><HubBlocked reason={hub.reason} /></div>
      ) : (
        <>
          <div className={active === 'catalog' ? 'flex-1 flex flex-col min-h-0' : 'hidden'}>
            <ReportsConsole
              onSchedule={scheduleOn ? (p) => { setPrefill(p); hub.setTab('deliveries'); } : undefined}
              openReportName={openName}
              openReportOverride={openOverride}
              onOpenedReport={() => { setOpenName(null); setOpenOverride(null); }}
              scheduledReports={scheduled}
              onSemanticCreate={openSemantic}
              onAlert={alertOn ? setAlertPrefill : undefined}
              alertCounts={alertCounts}
              loadUsage={scheduleOn ? loadUsage : undefined}
            />
            {alertOn && (
              <ReportAlertDialog
                open={!!alertPrefill}
                onClose={() => setAlertPrefill(null)}
                prefill={alertPrefill}
                zone={alertMeta?.time_zone || 'Europe/Istanbul'}
                mailOK={alertMeta?.mail_configured ?? true}
                onSaved={() => { setAlertPrefill(null); void loadAlerts(); }}
              />
            )}
          </div>
          {(createMounted || active === 'create') && (
            <div className={active === 'create' ? 'flex-1 flex flex-col min-h-0' : 'hidden'}>
              <AIReportBuilder onOpen={openFromBuilder} />
            </div>
          )}
          {semanticOpen && (
            // Closes with X or Escape only: an outside click must not lose the typed question and the answer.
            <div className="fixed inset-0 bg-black/50 z-[99999] flex items-center justify-center p-4" data-testid="report-semantic-dialog">
              <div ref={semanticRef} tabIndex={-1} role="dialog" aria-modal="true" aria-label={t('reportsPage.newChooser.semantic')} className="bg-surface border border-border rounded-lg shadow-overlay w-full max-w-5xl max-h-[90vh] flex flex-col text-foreground outline-none">
                <div className="flex items-center justify-between gap-3 px-5 py-3 mb-3 border-b border-border">
                  <div className="min-w-0">
                    <h3 className="text-sm font-medium inline-flex items-center gap-1.5">
                      {t('reportsPage.newChooser.semantic')}
                      <InfoHint text={t('reportsPage.newChooser.semanticDialogBody')} guide="using/reports/" testId="report-semantic-info" />
                    </h3>
                  </div>
                  <button type="button" onClick={() => setSemanticOpen(false)} className="p-1 rounded-md text-muted hover:text-foreground hover:bg-surface-2 cursor-pointer shrink-0" aria-label={t('reportsPage.saveAs.cancel')} data-testid="report-semantic-close">
                    <X className="w-4 h-4" />
                  </button>
                </div>
                <div className="flex-1 min-h-0 overflow-y-auto px-5 pb-5">
                  <AssistantAsk
                    onOpenReport={(r, question) => {
                      // Opens as a new report named from the question, saved to My reports (a draft without permission).
                      setOpenOverride({ params: r.params, from: r.from, to: r.to, group_by: r.group_by, create: question || '', source: 'ai' });
                      setOpenName(r.name);
                      setSemanticOpen(false);
                      hub.setTab('catalog');
                    }}
                  />
                </div>
              </div>
            </div>
          )}
          {(deliveriesMounted || active === 'deliveries') && (
            <div className={active === 'deliveries' ? 'flex-1 flex flex-col min-h-0' : 'hidden'}>
              <ReportDeliveries prefill={prefill} onPrefillUsed={clearPrefill} onOpenReport={(name) => { setOpenOverride(null); setOpenName(name); hub.setTab('catalog'); }} />
            </div>
          )}
        </>
      )}
    </div>
  );
}

export default function ReportsPage() {
  return (
    <WithSuspense>
      <ReportsHub />
    </WithSuspense>
  );
}
