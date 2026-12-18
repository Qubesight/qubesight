// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Shared building blocks of the Assurance Center pages: API helpers, status marks, table, form fields, modal.

import { SkeletonRows } from '@/components/ui/Skeleton';
import React, { useCallback, useEffect, useRef, useState } from 'react';
import { AlertTriangle, CheckCircle2, Info, RefreshCw, X, XCircle } from 'lucide-react';
import { CubeLoader } from '@/components/ui/CubeLoader';
import { useI18n } from '@/i18n';
import { fetchWithRetry } from '@/lib/api';
import InfoHint from '@/components/ui/InfoHint';
import { useModalFocus } from '@/components/ui/useModalFocus';
import { splitSubtitle } from '@/lib/subtitle';

export type Loc = { tr: string; en: string };
export type Status = 'pass' | 'warn' | 'fail' | 'info';

export interface Check {
  key: string;
  status: Status;
  title: Loc | string;
  detail: Loc | string;
  evidence?: unknown;
}

// ---- language and formatting ----

/** Picks the UI language from a bilingual (TR/EN) server text. */
export function useLoc() {
  const { locale } = useI18n();
  return useCallback(
    (l?: Loc | string | null): string => {
      if (!l) return '';
      if (typeof l === 'string') return l;
      return locale === 'en' && l.en ? l.en : l.tr;
    },
    [locale],
  );
}

// Formatters come from the application's shared set (lib/format); re-exported so screens import them from one place.
export { fmtTime, fmtTimeSec, fmtAgo, fmtRelative, fmtBytes, fmtNum } from '@/lib/format';

// ---- API ----

export interface ApiResult<T = unknown> {
  ok: boolean;
  data: T | null;
  error: string;
  status: number;
}

function parseError(raw: string | null, status: number): string {
  if (!raw) return status ? `HTTP ${status}` : '';
  try {
    const j = JSON.parse(raw);
    if (j && typeof j === 'object') {
      const m = j.detail || j.message || j.error;
      if (typeof m === 'string' && m) return m;
    }
  } catch {
    /* plain text */
  }
  return raw;
}

/** Assurance Center API call (no cache, with CSRF and request id). */
export async function apiCall<T = unknown>(method: string, url: string, body?: unknown, timeoutMs = 60000, signal?: AbortSignal): Promise<ApiResult<T>> {
  const res = await fetchWithRetry<T>(url, {
    method,
    signal,
    useCache: false,
    bypassCache: true,
    timeoutMs,
    headers: body !== undefined ? { 'Content-Type': 'application/json' } : undefined,
    body: body !== undefined ? JSON.stringify(body) : undefined,
  });
  if (res.ok) return { ok: true, data: res.data as T, error: '', status: res.status };
  // Some endpoints put extra data in the error body (e.g. policy violations, LDAP test): parse it so the message is readable.
  return { ok: false, data: null, error: parseError(res.error, res.status), status: res.status };
}

export const apiGet = <T = unknown,>(url: string, signal?: AbortSignal) => apiCall<T>('GET', url, undefined, 60000, signal);

/** For callers that read structured fields of the error body (violations, test...). */
export async function apiCallRaw(method: string, url: string, body?: unknown, timeoutMs = 120000, opts?: { maxRetries?: number }): Promise<{ ok: boolean; status: number; json: any }> {
  const res = await fetchWithRetry<any>(url, {
    method,
    useCache: false,
    bypassCache: true,
    timeoutMs,
    maxRetries: opts?.maxRetries,
    headers: body !== undefined ? { 'Content-Type': 'application/json' } : undefined,
    body: body !== undefined ? JSON.stringify(body) : undefined,
  });
  if (res.ok) return { ok: true, status: res.status, json: res.data };
  let json: any = null;
  try {
    json = res.error ? JSON.parse(res.error) : null;
  } catch {
    json = { error: res.error };
  }
  return { ok: false, status: res.status, json };
}

export interface UseApi<T> {
  data: T | null;
  /** No data to show and the first request is running: draw a skeleton. Stays false while data (cache or previous filter) is shown. */
  loading: boolean;
  /** Refreshing in the background while data is shown: thin progress line on the panel (`Panel busy`). */
  fetching: boolean;
  error: string;
  reload: () => Promise<void>;
  setData: React.Dispatch<React.SetStateAction<T | null>>;
}

// Last data per key (url): returning to a page paints it at once and refreshes it in the background (stale-while-revalidate).
const apiMemo = new Map<string, unknown>();
const API_MEMO_MAX = 200;

/**
 * Loads GET data; waits while url is null.
 * - A url loaded before shows its data at once and refreshes in the background; when a filter or range changes, the previous data stays
 *   visible (`fetching`) until the new data arrives, and the empty skeleton is drawn only when there is no data at all.
 * - Stale requests are aborted (AbortController) and a late answer is never written.
 */
export function useApi<T = unknown>(url: string | null, intervalMs = 0): UseApi<T> {
  const [data, setDataState] = useState<T | null>(() => (url && apiMemo.has(url) ? (apiMemo.get(url) as T) : null));
  const [loading, setLoading] = useState<boolean>(() => !!url && !apiMemo.has(url));
  const [fetching, setFetching] = useState(false);
  const [error, setError] = useState('');
  const seq = useRef(0);
  const ctl = useRef<AbortController | null>(null);
  const setData: React.Dispatch<React.SetStateAction<T | null>> = useCallback(
    (v) => {
      setDataState((prev) => {
        const next = typeof v === 'function' ? (v as (p: T | null) => T | null)(prev) : v;
        if (url && next !== null) apiMemo.set(url, next);
        return next;
      });
    },
    [url],
  );
  const load = useCallback(
    async (silent = false) => {
      if (!url) return;
      const my = ++seq.current;
      ctl.current?.abort();
      const c = new AbortController();
      ctl.current = c;
      if (!silent) setFetching(true);
      const r = await apiGet<T>(url, c.signal);
      if (my !== seq.current) return;
      if (r.ok) {
        if (apiMemo.size >= API_MEMO_MAX) apiMemo.delete(apiMemo.keys().next().value as string);
        apiMemo.set(url, r.data);
        setDataState(r.data);
        setError('');
      } else {
        setError(r.error);
      }
      setLoading(false);
      setFetching(false);
    },
    [url],
  );
  useEffect(() => {
    if (!url) return;
    if (apiMemo.has(url)) {
      setDataState(apiMemo.get(url) as T);
      setLoading(false);
    } else {
      // The filter changed and this key has no data yet: the previous data stays visible; with no data at all, loading (skeleton).
      setLoading((prev) => prev || data === null);
    }
    void load();
    return () => {
      seq.current++;
      ctl.current?.abort();
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [load]);
  useEffect(() => {
    if (!intervalMs || !url) return;
    const id = window.setInterval(() => {
      if (!document.hidden) void load(true);
    }, intervalMs);
    return () => window.clearInterval(id);
  }, [intervalMs, load, url]);
  return { data, loading, fetching, error, reload: () => load(), setData };
}

// ---- view ----

// Status mark of an assurance answer: icon + label. New screens use the shared StatusBadge instead.
const STATUS_CLS: Record<Status, string> = {
  pass: 'text-success',
  warn: 'text-warning',
  fail: 'text-danger',
  info: 'text-muted',
};

export function StatusIcon({ status, className = 'w-4 h-4' }: { status: Status; className?: string }) {
  if (status === 'pass') return <CheckCircle2 className={`${className} text-success`} />;
  if (status === 'warn') return <AlertTriangle className={`${className} text-warning`} />;
  if (status === 'fail') return <XCircle className={`${className} text-danger`} />;
  return <Info className={`${className} text-muted`} />;
}

export function StatusPill({ status, label }: { status: Status; label?: string }) {
  const { t } = useI18n();
  return (
    <span className={`inline-flex items-center gap-1 text-xs font-medium whitespace-nowrap ${STATUS_CLS[status]}`}>
      <StatusIcon status={status} className="w-3 h-3" />
      {label ?? t(`assurance.status.${status}`)}
    </span>
  );
}

export function severityTone(sev: string): 'danger' | 'warning' | 'info' | 'neutral' {
  switch (sev) {
    case 'critical':
    case 'high':
      return 'danger';
    case 'medium':
    case 'warning':
    case 'notice':
      return 'warning';
    case 'low':
    case 'info':
      return 'info';
    default:
      return 'neutral';
  }
}

export function Panel({
  title,
  subtitle,
  info,
  guide,
  actions,
  children,
  className = '',
  bodyClassName = 'p-4',
  fill = false,
  rule = false,
  busy = false,
}: {
  title?: React.ReactNode;
  /** At most one line (<= 90 characters); longer plain text is cut and the full text moves to the title's InfoHint. */
  subtitle?: React.ReactNode;
  /** Explanation behind the (i) next to the title (plus an optional guide path). */
  info?: React.ReactNode;
  guide?: string;
  actions?: React.ReactNode;
  children: React.ReactNode;
  className?: string;
  bodyClassName?: string;
  /** In the one-screen layout the panel fills its grid cell; the body takes the remaining height (min-h-0) and scrolls inside the panel when its content is taller (nothing draws outside the card). */
  fill?: boolean;
  /** Hairline under the title row (so a list panel's title reads as a heading). */
  rule?: boolean;
  /** Refreshing in the background while data is shown: thin progress line on the panel's top edge. */
  busy?: boolean;
}) {
  const sub = splitSubtitle(subtitle, info);
  return (
    <section aria-busy={busy || undefined} className={`relative bg-surface border border-border rounded-lg ${fill ? 'flex h-full min-h-0 flex-col' : ''} ${className}`}>
      {busy && <span aria-hidden="true" className="qs-busy absolute inset-x-0 top-0 h-px" />}
      {(title || actions) && (
        <div className={`flex flex-wrap items-start justify-between gap-3 px-4 pt-3 ${rule ? 'border-b border-border-strong pb-2.5' : 'pb-1'}`}>
          <div className="min-w-[120px] flex-1">
            {title && (
              <h3 className="text-sm font-medium text-foreground leading-tight">
                {title}
                {sub.hint && <InfoHint text={sub.hint} guide={guide} className="ml-1.5" />}
              </h3>
            )}
            {sub.line && <p className={`mt-0.5 text-xs text-muted ${typeof sub.line === 'string' && sub.hint ? 'truncate' : ''}`}>{sub.line}</p>}
          </div>
          {actions && <div className="flex items-center gap-2 shrink-0 max-w-full flex-wrap justify-end">{actions}</div>}
        </div>
      )}
      <div className={`${bodyClassName} ${fill ? 'min-h-0 flex-1 overflow-y-auto custom-scrollbar' : ''}`}>{children}</div>
    </section>
  );
}

export function Stat({ label, value, sub, tone = 'default', reserveCorner = false }: { label: string; value: React.ReactNode; sub?: React.ReactNode; tone?: 'default' | 'ok' | 'warn' | 'danger' | 'info'; reserveCorner?: boolean }) {
  const cls = { default: 'text-foreground', ok: 'text-success', warn: 'text-warning', danger: 'text-danger', info: 'text-info' }[tone];
  return (
    <div className="bg-surface border border-border rounded-lg p-3">
      <p className={`text-xs text-muted ${reserveCorner ? 'pr-6' : ''}`}>{label}</p>
      <p className={`mt-1 text-xl font-medium tabular-nums ${cls}`}>{value}</p>
      {sub && <p className="mt-0.5 text-xs text-muted">{sub}</p>}
    </div>
  );
}

export function Checks({ items, empty }: { items?: Check[] | null; empty?: string }) {
  const loc = useLoc();
  if (!items || items.length === 0) return <p className="text-xs text-muted">{empty}</p>;
  return (
    <ul className="divide-y divide-border">
      {items.map((c) => (
        <li key={c.key} className="py-2.5 flex gap-3">
          <StatusIcon status={c.status} className="w-4 h-4 mt-0.5 shrink-0" />
          <div className="min-w-0">
            <p className="text-sm font-medium text-foreground">{loc(c.title)}</p>
            <p className="text-xs text-muted mt-0.5 leading-relaxed">{loc(c.detail)}</p>
          </div>
        </li>
      ))}
    </ul>
  );
}

/** Loading state: a still row skeleton in the content's shape (no spinner; the layout does not jump when data arrives). */
export function Spinner({ label, rows = 4 }: { label?: string; rows?: number }) {
  const { t } = useI18n();
  return (
    <div role="status" aria-live="polite" aria-busy="true" data-testid="skeleton">
      <span className="sr-only">{label || t('common.loading')}</span>
      <SkeletonRows rows={rows} cols={3} />
    </div>
  );
}

export function ErrorBox({ error, onRetry }: { error: string; onRetry?: () => void }) {
  const { t } = useI18n();
  if (!error) return null;
  return (
    <div className="flex items-start gap-2 p-3 rounded-lg border border-border text-danger text-xs">
      <XCircle className="w-4 h-4 shrink-0 mt-0.5" />
      <div className="flex-1 break-words">{error}</div>
      {onRetry && (
        <button type="button" onClick={onRetry} className="underline cursor-pointer">
          {t('assurance.common.retry')}
        </button>
      )}
    </div>
  );
}

export function Empty({ text }: { text: string }) {
  return <p className="text-xs text-muted py-6 text-center">{text}</p>;
}

// ---- page shell and tabs ---- (from the shared shell; re-exported for the assurance screens)
export { PageShell, WithSuspense, useTab } from '@/components/shell/PageShell';
export type { TabDef, TabAliases } from '@/components/shell/PageShell';

export function RefreshButton({ onClick, loading }: { onClick: () => void; loading?: boolean }) {
  const { t } = useI18n();
  return (
    <button
      type="button"
      onClick={onClick}
      disabled={loading}
      className="flex h-8 items-center gap-1.5 px-3 rounded-md border border-border-strong text-sm text-foreground hover:bg-surface-2 cursor-pointer disabled:opacity-50"
    >
      <RefreshCw className={`w-3.5 h-3.5 ${loading ? 'animate-spin' : ''}`} />
      {t('assurance.common.refresh')}
    </button>
  );
}

// ---- tablo ----

export interface Column<T> {
  key: string;
  header: React.ReactNode;
  render?: (row: T, index: number) => React.ReactNode;
  className?: string;
}

export function Table<T>({
  columns,
  rows,
  empty,
  onRowClick,
  rowKey,
  rowId,
  rowClassName,
  groupHeader,
  dense = true,
  fixed = false,
  minWidth,
}: {
  columns: Column<T>[];
  rows: T[] | null | undefined;
  empty?: string;
  onRowClick?: (row: T) => void;
  rowKey?: (row: T, i: number) => string | number;
  /** DOM id of a row (so a link can scroll to it). */
  rowId?: (row: T) => string | undefined;
  /** Extra row class (e.g. to highlight the row a link opened). */
  rowClassName?: (row: T) => string;
  /** Full-width header row before a row (e.g. a cluster's title); null = none. */
  groupHeader?: (row: T, i: number) => React.ReactNode | null;
  dense?: boolean;
  /** Column widths come from each column's `className` (e.g. `w-[22%]`); long text is cut. Below `minWidth` the table scrolls sideways. */
  fixed?: boolean;
  minWidth?: number;
}) {
  if (!rows || rows.length === 0) return <Empty text={empty || ''} />;
  return (
    <div className="overflow-x-auto">
      <table className={`w-full text-sm border-collapse ${fixed ? 'table-fixed' : ''}`} style={minWidth ? { minWidth } : undefined}>
        <thead>
          <tr className="text-left text-muted border-b border-border">
            {columns.map((c) => (
              <th key={c.key} className={`${dense ? 'py-2' : 'py-3'} px-3 text-xs font-medium whitespace-nowrap ${c.className || ''}`}>
                {c.header}
              </th>
            ))}
          </tr>
        </thead>
        <tbody>
          {rows.map((r, i) => {
            const head = groupHeader ? groupHeader(r, i) : null;
            const row = (
              <tr
                key={rowKey ? rowKey(r, i) : i}
                id={rowId ? rowId(r) : undefined}
                onClick={onRowClick ? () => onRowClick(r) : undefined}
                className={`border-b border-border ${onRowClick ? 'cursor-pointer hover:bg-surface-2' : ''} ${rowClassName ? rowClassName(r) : ''}`}
              >
                {columns.map((c) => (
                  <td key={c.key} className={`${dense ? 'py-2' : 'py-3'} px-3 align-top text-foreground ${c.className || ''}`}>
                    {c.render ? c.render(r, i) : String((r as Record<string, unknown>)[c.key] ?? '—')}
                  </td>
                ))}
              </tr>
            );
            if (head == null) return row;
            return (
              <React.Fragment key={`g-${rowKey ? rowKey(r, i) : i}`}>
                <tr className="border-b border-border bg-surface-2/60">
                  <td colSpan={columns.length} className="px-3 py-1.5 text-xs text-foreground">
                    {head}
                  </td>
                </tr>
                {row}
              </React.Fragment>
            );
          })}
        </tbody>
      </table>
    </div>
  );
}

// ---- form ----

/**
 * Form field: label + (i) explanation + control. `hint` (= `info`) is drawn as an InfoHint next to the label; the text stays in the DOM.
 * `note` is one line that must stay visible, `hintVisible` keeps the hint visible (warnings and irreversible outcomes stay visible).
 * `required`: a visible `*` and aria-required on the control. The label is tied to the control by id, not by wrapping, so the hint
 * button does not join the accessible name: the field's first input/select/textarea is found and given an id when it has none.
 */
export function Field({
  label,
  hint,
  info,
  guide,
  required = false,
  hintVisible = false,
  note,
  children,
  className = '',
}: {
  label: React.ReactNode;
  hint?: React.ReactNode;
  info?: React.ReactNode;
  guide?: string;
  required?: boolean;
  hintVisible?: boolean;
  note?: React.ReactNode;
  children: React.ReactNode;
  className?: string;
}) {
  const { t } = useI18n();
  const wrap = useRef<HTMLDivElement>(null);
  const labelRef = useRef<HTMLLabelElement>(null);
  const uid = React.useId();
  const help = info ?? hint;
  useEffect(() => {
    const el = wrap.current?.querySelector<HTMLElement>('input:not([type=hidden]), select, textarea, [role=combobox], [role=switch]');
    if (!el) return;
    if (!el.id) el.id = `${uid}-ctl`;
    if (labelRef.current) labelRef.current.htmlFor = el.id;
    if (required) el.setAttribute('aria-required', 'true');
    else if (el.getAttribute('aria-required') === 'true' && el.dataset.fieldRequired === '1') el.removeAttribute('aria-required');
    if (required) el.dataset.fieldRequired = '1';
  });
  return (
    <div ref={wrap} className={`block space-y-1 ${className}`}>
      <div className="flex min-h-[20px] items-center gap-1">
        <label ref={labelRef} className="text-xs font-medium text-foreground">
          {label}
          {required && (
            <span aria-hidden className="ml-0.5 text-danger" title={t('info.required')}>
              *
            </span>
          )}
        </label>
        {help && !hintVisible && <InfoHint text={help} guide={guide} side="top" label={typeof label === "string" ? t("info.labelFor", { name: label }) : undefined} />}
      </div>
      {children}
      {help && hintVisible && <span className="block text-xs text-muted normal-case font-normal">{help}</span>}
      {note && <span className="block text-xs text-muted normal-case font-normal">{note}</span>}
    </div>
  );
}

const INPUT_CLS = 'w-full h-8 px-2.5 bg-background border border-border-strong rounded-md text-sm text-foreground placeholder:text-muted focus:outline-none focus:border-primary disabled:opacity-75 disabled:cursor-not-allowed';

export const TextInput = React.forwardRef<HTMLInputElement, React.InputHTMLAttributes<HTMLInputElement>>(function TextInput({ className = '', ...p }, ref) {
  return <input ref={ref} {...p} className={`${INPUT_CLS} ${className}`} />;
});

export function NumInput({ value, onChange, min, max, step = 1, disabled }: { value: number; onChange: (n: number) => void; min?: number; max?: number; step?: number; disabled?: boolean }) {
  return (
    <input
      type="number"
      className={INPUT_CLS}
      value={Number.isFinite(value) ? value : ''}
      min={min}
      max={max}
      step={step}
      disabled={disabled}
      onChange={(e) => onChange(e.target.value === '' ? NaN : Number(e.target.value))}
    />
  );
}

export function Select({ value, onChange, options, disabled, className = '', ariaLabel, testId }: { value: string; onChange: (v: string) => void; options: { value: string; label: string; disabled?: boolean }[]; disabled?: boolean; className?: string; ariaLabel?: string; testId?: string }) {
  return (
    <select className={`${INPUT_CLS} ${className}`} value={value} disabled={disabled} aria-label={ariaLabel} data-testid={testId} onChange={(e) => onChange(e.target.value)}>
      {options.map((o) => (
        <option key={o.value} value={o.value} disabled={o.disabled}>
          {o.label}
        </option>
      ))}
    </select>
  );
}

export function Textarea({ value, onChange, rows = 4, mono = false, placeholder, disabled }: { value: string; onChange: (v: string) => void; rows?: number; mono?: boolean; placeholder?: string; disabled?: boolean }) {
  return <textarea className={`${INPUT_CLS} h-auto py-1.5 ${mono ? 'font-mono text-xs' : ''}`} rows={rows} value={value} placeholder={placeholder} disabled={disabled} spellCheck={mono ? false : undefined} onChange={(e) => onChange(e.target.value)} />;
}

/** On/off switch. Without a visible label (table row) pass ariaLabel, so a screen reader says more than "switch". */
export function Toggle({ checked, onChange, label, disabled, ariaLabel }: { checked: boolean; onChange: (b: boolean) => void; label?: React.ReactNode; disabled?: boolean; ariaLabel?: string }) {
  // The track keeps its size (shrink-0) next to a long label that wraps; the label takes the rest of the row and the whole label is clickable.
  return (
    <label className={`inline-flex min-w-0 max-w-full items-start gap-2 text-xs text-foreground ${disabled ? 'opacity-50' : 'cursor-pointer'}`}>
      <button
        type="button"
        role="switch"
        aria-checked={checked}
        aria-label={ariaLabel}
        title={ariaLabel}
        disabled={disabled}
        onClick={() => onChange(!checked)}
        className={`relative mt-px h-[18px] w-8 shrink-0 rounded-full ${checked ? 'bg-primary' : 'border border-border-strong bg-surface-2'}`}
      >
        <span className={`absolute top-[2px] h-3.5 w-3.5 rounded-full ${checked ? 'left-[16px] bg-primary-foreground' : 'left-[2px] bg-muted'}`} />
      </button>
      {label !== undefined && label !== null && <span className="min-w-0 break-words leading-[18px]">{label}</span>}
    </label>
  );
}

export function Btn({
  children,
  onClick,
  variant = 'secondary',
  disabled,
  loading,
  type = 'button',
  title,
  size = 'md',
  testId,
  initialFocus,
}: {
  children: React.ReactNode;
  onClick?: (e: React.MouseEvent<HTMLButtonElement>) => void;
  variant?: 'primary' | 'secondary' | 'danger' | 'ghost';
  disabled?: boolean;
  loading?: boolean;
  type?: 'button' | 'submit';
  title?: string;
  size?: 'sm' | 'md';
  testId?: string;
  /** Inside a dialog: this button takes the initial focus. */
  initialFocus?: boolean;
}) {
  return (
    <button
      type={type}
      title={title}
      onClick={onClick}
      disabled={disabled || loading}
      data-testid={testId}
      data-autofocus={initialFocus ? '' : undefined}
      className={btnClass(variant, size)}
    >
      {loading && <CubeLoader className="w-3.5 h-3.5 animate-spin" />}
      {children}
    </button>
  );
}

type BtnVariant = 'primary' | 'secondary' | 'danger' | 'ghost';

function btnClass(variant: BtnVariant, size: 'sm' | 'md'): string {
  const cls = {
    primary: 'bg-primary text-primary-foreground hover:bg-primary-hover',
    secondary: 'text-foreground border border-border-strong hover:bg-surface-2',
    danger: 'text-danger border border-border-strong hover:bg-danger/10',
    ghost: 'text-muted hover:text-foreground hover:bg-surface-2',
  }[variant];
  // relative: keeps sr-only text (position: absolute) inside the button; otherwise it escapes a table's scroller and makes the page
  // scroll sideways on a phone.
  return `relative inline-flex items-center justify-center gap-1.5 rounded-md font-medium whitespace-nowrap cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed transition-colors ${
    size === 'sm' ? 'h-7 px-2.5 text-xs' : 'h-8 px-3 text-sm'
  } ${cls}`;
}

/** Link that looks like a button (download, export): one interactive element; a <button> inside an <a> is invalid nesting
 * (two tab stops, read twice by a screen reader). */
export function BtnLink({
  href,
  children,
  variant = 'secondary',
  size = 'md',
  title,
  download,
  testId,
}: {
  href: string;
  children: React.ReactNode;
  variant?: BtnVariant;
  size?: 'sm' | 'md';
  title?: string;
  download?: boolean | string;
  testId?: string;
}) {
  return (
    <a href={href} title={title} download={download === true ? '' : download || undefined} data-testid={testId} className={btnClass(variant, size)}>
      {children}
    </a>
  );
}

const MODAL_WIDTH = { md: 'max-w-xl', lg: 'max-w-3xl', xl: 'max-w-5xl' } as const;

/**
 * Dialog with focus handling: focus moves into the dialog (an `autoFocus` field wins, else the first control), Tab stays inside,
 * Escape closes the topmost dialog only, and focus returns to the opener on close.
 * `dismissible={false}` keeps it open while work is in flight (Escape and the close button do nothing).
 */
export function Modal({
  open,
  onClose,
  title,
  subtitle,
  children,
  footer,
  wide = false,
  size,
  dismissible = true,
  bodyClassName = 'p-4',
  testId,
}: {
  open: boolean;
  onClose: () => void;
  title: React.ReactNode;
  /** One short line under the title (meta, not prose). */
  subtitle?: React.ReactNode;
  children: React.ReactNode;
  footer?: React.ReactNode;
  wide?: boolean;
  /** md (default), lg or xl; `wide` is the older name for lg-ish 4xl. */
  size?: keyof typeof MODAL_WIDTH;
  dismissible?: boolean;
  /** Padding of the scrolling body; p-0 when the content brings its own sections. */
  bodyClassName?: string;
  testId?: string;
}) {
  const { t } = useI18n();
  const id = React.useId();
  const box = useRef<HTMLDivElement>(null);
  useModalFocus(box, open, onClose, { dismissible });

  if (!open) return null;
  const width = size ? MODAL_WIDTH[size] : wide ? 'max-w-4xl' : 'max-w-xl';
  return (
    <div className="fixed inset-0 z-50 flex items-center justify-center p-4 qs-scrim" role="dialog" aria-modal="true" aria-labelledby={`${id}-title`} data-testid={testId}>
      <div ref={box} tabIndex={-1} className={`bg-surface border border-border rounded-lg shadow-overlay w-full ${width} max-h-[90vh] flex flex-col outline-none`}>
        <div className="flex items-start justify-between gap-3 px-4 py-3 border-b border-border">
          <div className="min-w-0">
            <h3 id={`${id}-title`} className="text-sm font-medium text-foreground break-words">{title}</h3>
            {subtitle && <div className="mt-0.5 text-xs text-muted">{subtitle}</div>}
          </div>
          <button type="button" onClick={onClose} disabled={!dismissible} className="shrink-0 text-muted hover:text-foreground cursor-pointer disabled:cursor-not-allowed disabled:opacity-40" aria-label={t('common.close')}>
            <X className="w-4 h-4" />
          </button>
        </div>
        <div className={`${bodyClassName} overflow-y-auto space-y-3`} data-modal-body>{children}</div>
        {footer && <div className="px-4 py-3 border-t border-border flex justify-end gap-2">{footer}</div>}
      </div>
    </div>
  );
}

export function CodeBlock({ children }: { children: React.ReactNode }) {
  return <pre className="text-xs font-mono bg-background border border-border rounded-md p-2.5 overflow-x-auto whitespace-pre-wrap break-all">{children}</pre>;
}

export function Hash({ value, n = 16 }: { value?: string | null; n?: number }) {
  if (!value) return <span className="text-muted">—</span>;
  return (
    <span className="font-mono text-xs text-muted" title={value}>
      {value.slice(0, n)}…
    </span>
  );
}

export function KV({ rows }: { rows: { k: React.ReactNode; v: React.ReactNode }[] }) {
  return (
    <dl className="grid grid-cols-[minmax(120px,auto)_1fr] gap-x-4 gap-y-1.5 text-xs">
      {rows.map((r, i) => (
        <React.Fragment key={i}>
          <dt className="text-muted">{r.k}</dt>
          <dd className="text-foreground break-words">{r.v}</dd>
        </React.Fragment>
      ))}
    </dl>
  );
}

export function useDebounced<T>(value: T, ms = 300): T {
  const [v, setV] = useState(value);
  useEffect(() => {
    const id = window.setTimeout(() => setV(value), ms);
    return () => window.clearTimeout(id);
  }, [value, ms]);
  return v;
}

export function qs(params: Record<string, string | number | boolean | undefined | null>): string {
  const p = new URLSearchParams();
  Object.entries(params).forEach(([k, v]) => {
    if (v !== undefined && v !== null && v !== '' && v !== false) p.set(k, String(v));
  });
  const s = p.toString();
  return s ? `?${s}` : '';
}
