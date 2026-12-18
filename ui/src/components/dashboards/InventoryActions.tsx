// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Shared actions for the lists of the Access and Activity dashboard (Databases, DB Users, Accessed Objects, Client IPs, Top Errors, source systems
// and devices, login attempts, Session and Query Type cards) and for the SQL class distribution:
//  - right-click (or click) menu: "Interactive investigate" (person and database; same window in the Interactive Investigation tab), "View in report"
//    (the matching ready-made report with this filter and the dashboard's time window), "Copy name";
//  - full list window: /api/v1/analytics/dash/list (paged, searchable, CSV), same menu on its rows.
// Report names are catalog keys (report_catalog.go, report_default_audit.go); they are translated to the selected language on screen.

import React, { useCallback, useEffect, useRef, useState } from 'react';
import { useRouter } from 'next/navigation';
import { ChevronLeft, ChevronRight, Copy, Download, FileText, Network, Search } from 'lucide-react';
import { useI18n } from '@/i18n';
import { fetchWithRetry } from '@/lib/api';
import { fmtDateTime } from '@/lib/format';
import { useCopyText } from '@/lib/useCopyText';
import { verbParam } from '@/lib/verbFilter';
import { BtnLink, Modal, TextInput } from '@/components/assurance/shared';
import type { RowAction } from '@/components/ui/RowActions';
import { fmtNum } from '@/components/dashboards/shared';

export type InvKind = 'dbs' | 'users' | 'objects' | 'clients' | 'errors' | 'log_sources' | 'devices' | 'logins' | 'logins_ok' | 'failed_logins' | 'sessions' | 'verbs';
export type InspectSubject = 'user' | 'db';
export type ReportParam = { key: string; value: string };
export interface ReportTarget {
  name: string;
  params: ReportParam[];
}

export const REP = {
  all: 'Tüm Aktivite (Özet)',
  sql: 'SQL Aktivitesi (Tümü)',
  select: 'Veri Okuma (SELECT)',
  dml: 'Veri Değişikliği (DML: INSERT / UPDATE / DELETE)',
  ddl: 'Şema Değişiklikleri (DDL: CREATE / ALTER / DROP)',
  dcl: 'Yetki Değişiklikleri (DCL: GRANT / REVOKE)',
  exec: 'Saklı Yordam ve Komut Çalıştırma (EXEC / CALL)',
  violations: 'Politika İhlalleri (Alarmlar)',
  errors: 'Hatalar ve Başarısız İşlemler',
  sessions: 'Tüm Oturumlar (Kaynak ve Süre)',
  failedLogins: 'Başarısız Oturum Açma Denemeleri',
  failedSql: 'Başarısız SQL Komutları',
  sessionTimeline: 'Oturum Zaman Çizelgesi (Tek Oturum)',
} as const;

/** Placeholders for empty values from the dashboard server: no investigation/report filter is built for them. */
const PLACEHOLDERS = new Set(['', '(yok)', 'Bilinmeyen', '(bilinmeyen)', '?']);
export const invActionable = (name: string) => !PLACEHOLDERS.has(name.trim());

export const UNKNOWN_CLIENT_RE = String.raw`(?i)^\s*(|\?|n/a|na|null|none|\(none\)|unknown|\(unknown\)|\(yok\)|bilinmeyen|\(bilinmeyen\))\s*$`;
const UNKNOWN_CLIENT_TOKENS = new Set(['', '?', 'n/a', 'na', 'null', 'none', '(none)', 'unknown', '(unknown)', '(yok)', 'bilinmeyen', '(bilinmeyen)']);
export const isUnknownClient = (v: string) => UNKNOWN_CLIENT_TOKENS.has(v.trim().toLowerCase());

const reEscape = (s: string) => s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
const eq = (key: string, v: string): ReportParam => ({ key, value: `=${v}` });

/** A list row -> which report, which filter; for a person/database it is also an Interactive Investigation subject. */
const KIND: Record<InvKind, { report: string; param: (n: string) => ReportParam; inspect?: InspectSubject }> = {
  dbs: { report: REP.all, param: (n) => eq('db_name', n), inspect: 'db' },
  users: { report: REP.all, param: (n) => eq('db_user', n), inspect: 'user' },
  // The object column in the report is a comma-separated list: match the exact name (case-insensitive).
  objects: { report: REP.all, param: (n) => ({ key: 'objects', value: `~(?i)(^|,)\\s*(${reEscape(n)})\\s*(,|$)` }) },
  // An unknown-client row (empty, "Unknown", "(none)" ...; server db/clientkey.go) opens with a regular expression that fetches all the raw values it counted;
  // real values such as "local machine" match exactly. The expression is identical to the server's UnknownClientRegex (ui/scripts/client-label.test.cjs).
  // The list counts only SQL events (DB_SQL/DB_ACCESS): the report is also "SQL Activity (All)" (its own saved filter is request_type; merge=1 keeps it) so the row count equals the list count.
  clients: { report: REP.sql, param: (n) => (isUnknownClient(n) ? { key: 'client_ip', value: `~${UNKNOWN_CLIENT_RE}` } : eq('client_ip', n)) },
  // The error text on the dashboard is the first 160 characters: the report fetches errors starting with this prefix.
  errors: { report: REP.errors, param: (n) => ({ key: 'error', value: `~^${reEscape(n)}` }) },
  log_sources: { report: REP.all, param: (n) => eq('log_source', n) },
  devices: { report: REP.all, param: (n) => eq('source', n) },
  logins: { report: REP.sessions, param: (n) => eq('db_user', n), inspect: 'user' },
  logins_ok: { report: REP.sessions, param: (n) => eq('db_user', n), inspect: 'user' },
  failed_logins: { report: REP.failedLogins, param: (n) => eq('db_user', n), inspect: 'user' },
  sessions: { report: REP.sessions, param: (n) => eq('db_user', n), inspect: 'user' },
  // Query type: the server uppercases the verb and counts it (analytics_dash_list.go): the report filter is a case-insensitive exact verb
  // (lib/verbFilter.ts; the SELECT row also finds events written as select, but not "SELECT INTO").
  verbs: { report: REP.all, param: (n) => verbParam(n) },
};

/** SQL class distribution slice (the server's fixed key) -> report. */
export function classReport(key: string): ReportTarget {
  switch (key) {
    case 'SELECT': return { name: REP.select, params: [] };
    case 'DML': return { name: REP.dml, params: [] };
    case 'DDL': return { name: REP.ddl, params: [] };
    case 'DCL': return { name: REP.dcl, params: [] };
    case 'EXEC': return { name: REP.exec, params: [] };
    // Command classes without their own compliance report: the SQL report, filtered by command class.
    case 'TCL': case 'SESSION': case 'PROC': case 'ADMIN': case 'OTHER':
      return { name: REP.sql, params: [{ key: 'command_class', value: `=${key}` }] };
    case 'LOGIN': return { name: REP.sessions, params: [] };
    case 'ERROR': return { name: REP.errors, params: [] };
    case 'VIOLATION': return { name: REP.violations, params: [] };
    default: return { name: REP.all, params: [] };
  }
}

/**
 * Deep link to the Reports page (read by ReportsHub): report, filters and time range. merge=1: the report's own saved filters
 * (e.g. "failed logins only") are kept and the ones given here are added (on a duplicate key the one given here wins).
 */
export function reportHref(target: ReportTarget, from: string, to: string): string {
  const p = new URLSearchParams({ tab: 'catalog', open: target.name, from, to, merge: '1' });
  for (const rp of target.params) {
    p.append('rp', rp.key);
    p.append('rv', rp.value);
  }
  return `/reports?${p.toString()}`;
}

export interface InvMenuState {
  x: number;
  y: number;
  title: string;
  inspect?: { subject: InspectSubject; name: string };
  report?: ReportTarget;
  /** The report's time window (ISO); when omitted, the menu's from/to (the dashboard's window). E.g. the clicked bucket of the hourly flow. */
  from?: string;
  to?: string;
  /** Extra report rows (e.g. "View errors in report", "View session in report"); each with its own window or the menu's window. */
  more?: { label: string; report: ReportTarget; from?: string; to?: string; testId?: string }[];
  /** Text to copy and its label (default: the title, "Copy name"). */
  copy?: { text: string; label: string };
}

/** Menu state of a list row (placeholder names have no investigation/report). */
export function invMenu(e: { clientX: number; clientY: number }, kind: InvKind, name: string): InvMenuState {
  const k = KIND[kind];
  const ok = invActionable(name);
  return {
    x: e.clientX,
    y: e.clientY,
    title: name,
    inspect: ok && k.inspect ? { subject: k.inspect, name } : undefined,
    report: ok ? { name: k.report, params: [k.param(name)] } : undefined,
  };
}

/** Right-click menu. from/to: the dashboard's (or list's) time window, ISO. */
export function InvContextMenu({ menu, onClose, onInspect, from, to }: {
  menu: InvMenuState | null;
  onClose: () => void;
  onInspect?: (subject: InspectSubject, name: string) => void;
  from?: string;
  to?: string;
}) {
  const { t } = useI18n();
  const router = useRouter();
  const copyText = useCopyText();
  const ref = useRef<HTMLDivElement>(null);
  // The control that had focus when the menu opened (the row "..." button); Escape gives the focus back to it.
  const opener = useRef<HTMLElement | null>(null);
  // Keyboard: when the menu opens the first enabled item gets focus; up/down arrows move between items (Escape closes).
  useEffect(() => {
    if (!menu) return;
    const active = document.activeElement;
    if (active instanceof HTMLElement && active !== document.body && !ref.current?.contains(active)) opener.current = active;
    ref.current?.querySelector<HTMLButtonElement>('button[role="menuitem"]:not([disabled])')?.focus();
  }, [menu]);
  const onMenuKey = (e: React.KeyboardEvent) => {
    if (e.key !== 'ArrowDown' && e.key !== 'ArrowUp') return;
    e.preventDefault();
    const items = Array.from(ref.current?.querySelectorAll<HTMLButtonElement>('button[role="menuitem"]:not([disabled])') || []);
    if (!items.length) return;
    const i = items.indexOf(document.activeElement as HTMLButtonElement);
    items[(i + (e.key === 'ArrowDown' ? 1 : items.length - 1)) % items.length]?.focus();
  };
  useEffect(() => {
    if (!menu) return undefined;
    const close = (e: Event) => {
      if (e instanceof MouseEvent && ref.current?.contains(e.target as Node)) return;
      onClose();
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== 'Escape') return;
      onClose();
      const back = opener.current;
      if (back?.isConnected) back.focus();
    };
    window.addEventListener('mousedown', close);
    window.addEventListener('scroll', close, true);
    window.addEventListener('resize', close);
    window.addEventListener('keydown', onKey);
    return () => {
      window.removeEventListener('mousedown', close);
      window.removeEventListener('scroll', close, true);
      window.removeEventListener('resize', close);
      window.removeEventListener('keydown', onKey);
    };
  }, [menu, onClose]);
  if (!menu) return null;
  const canInspect = !!menu.inspect && !!onInspect;
  const repFrom = menu.from || from;
  const repTo = menu.to || to;
  const canReport = !!menu.report && !!repFrom && !!repTo;
  const item = 'w-full text-left px-2.5 py-1.5 rounded-lg flex items-center gap-2 transition-colors';
  const on = `${item} hover:bg-surface-2 text-foreground cursor-pointer`;
  const off = `${item} text-muted opacity-50 cursor-not-allowed`;
  return (
    <div
      ref={ref}
      role="menu"
      onKeyDown={onMenuKey}
      style={{ top: Math.max(4, Math.min(menu.y, window.innerHeight - 170 - 34 * (menu.more?.length || 0))), left: Math.min(menu.x, window.innerWidth - 240) }}
      className="fixed bg-surface border border-border rounded-lg shadow-overlay p-1 z-popover min-w-[220px] max-w-[340px] font-sans select-none text-xs"
      data-testid="inv-context-menu"
    >
      <div className="px-2.5 py-1.5 border-b border-border/60 mb-1 font-mono text-xs font-medium text-foreground truncate" title={menu.title}>{menu.title}</div>
      {menu.inspect && onInspect && (
        <button type="button" role="menuitem" disabled={!canInspect} title={t('dashAudit.inv.inspectHint')} className={canInspect ? on : off} data-testid="inv-inspect"
          onClick={() => { onClose(); if (menu.inspect) onInspect(menu.inspect.subject, menu.inspect.name); }}>
          <Network className="w-3.5 h-3.5 text-primary" /> {t('dashAudit.inv.inspect')}
        </button>
      )}
      <button type="button" role="menuitem" disabled={!canReport} title={t('dashAudit.inv.reportHint')} className={canReport ? on : off} data-testid="inv-report"
        onClick={() => { onClose(); if (menu.report && repFrom && repTo) router.push(reportHref(menu.report, repFrom, repTo)); }}>
        <FileText className="w-3.5 h-3.5 text-info" /> {t('dashAudit.inv.report')}
      </button>
      {(menu.more || []).map((m, i) => {
        const mf = m.from || repFrom;
        const mt = m.to || repTo;
        const ok = !!mf && !!mt;
        return (
          <button key={i} type="button" role="menuitem" disabled={!ok} className={ok ? on : off} data-testid={m.testId}
            onClick={() => { onClose(); if (mf && mt) router.push(reportHref(m.report, mf, mt)); }}>
            <FileText className="w-3.5 h-3.5 text-info" /> {m.label}
          </button>
        );
      })}
      <div className="my-1 border-t border-border/60" />
      <button type="button" role="menuitem" className={on} onClick={() => { onClose(); void copyText(menu.copy?.text ?? menu.title); }}>
        <Copy className="w-3.5 h-3.5 text-muted" /> {menu.copy?.label ?? t('dashAudit.inv.copy')}
      </button>
    </div>
  );
}

/** Panel menu item "Open in report" for a section's report and the dashboard window (hidden until the window is known). */
export function reportMenuItem(t: (k: string) => string, target: ReportTarget | undefined, from?: string, to?: string, id = 'open-report'): RowAction {
  return {
    id,
    label: t('dashAudit.inv.openReport'),
    icon: FileText,
    href: target && from && to ? reportHref(target, from, to) : undefined,
    hidden: !target || !from || !to,
  };
}

interface InvPage {
  total: number;
  items: { name: string; count: number }[];
  from: string;
  to: string;
}

/** Page size from the screen height: the window fits without scrolling (row ~29 px; header, search, hint, table head and bottom bar ~330 px). */
function fitPageSize(): number {
  if (typeof window === 'undefined') return 15;
  return Math.max(6, Math.min(30, Math.floor((window.innerHeight * 0.9 - 330) / 29)));
}

/** Full list window: the dashboard's time window (rangeQuery: &hours=.. or &from=..&to=..), paged, searchable, CSV. */
export function InventoryModal({ kind, title, rangeQuery, label, countLabel, onClose, onInspect }: {
  kind: InvKind | null;
  title: string;
  rangeQuery: string;
  label?: (name: string) => string;
  countLabel?: string;
  onClose: () => void;
  onInspect?: (subject: InspectSubject, name: string) => void;
}) {
  const { t } = useI18n();
  const [qInput, setQInput] = useState('');
  const [q, setQ] = useState('');
  const [offset, setOffset] = useState(0);
  const [data, setData] = useState<InvPage | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [loading, setLoading] = useState(false);
  const [menu, setMenu] = useState<InvMenuState | null>(null);
  const [PAGE, setPage] = useState(fitPageSize);
  const seq = useRef(0);
  useEffect(() => {
    const onResize = () => { setPage(fitPageSize()); setOffset(0); };
    window.addEventListener('resize', onResize);
    return () => window.removeEventListener('resize', onResize);
  }, []);

  useEffect(() => {
    setQInput(''); setQ(''); setOffset(0); setData(null); setError(null);
  }, [kind]);
  useEffect(() => {
    const id = window.setTimeout(() => { setQ(qInput.trim()); setOffset(0); }, 300);
    return () => window.clearTimeout(id);
  }, [qInput]);
  useEffect(() => {
    if (!kind) return;
    const my = ++seq.current;
    setLoading(true);
    const qs = `list=${kind}${rangeQuery}&limit=${PAGE}&offset=${offset}${q ? `&q=${encodeURIComponent(q)}` : ''}`;
    void fetchWithRetry<InvPage>(`/api/v1/analytics/dash/list?${qs}`, { bypassCache: true, maxRetries: 0 }).then((r) => {
      if (my !== seq.current) return;
      setLoading(false);
      if (r.ok && r.data) { setData(r.data); setError(null); } else { setError(r.error || `HTTP ${r.status}`); }
    });
  }, [kind, rangeQuery, offset, q, PAGE]);

  const openMenu = useCallback((e: React.MouseEvent, name: string) => {
    if (!kind) return;
    e.preventDefault();
    setMenu(invMenu(e, kind, name));
  }, [kind]);

  if (!kind) return null;
  const total = data?.total ?? 0;
  const max = data?.items[0]?.count || 1;
  const csvHref = `/api/v1/analytics/dash/list?list=${kind}${rangeQuery}&format=csv${q ? `&q=${encodeURIComponent(q)}` : ''}`;
  const pageNo = Math.floor(offset / PAGE) + 1;
  const pages = Math.max(1, Math.ceil(total / PAGE));
  return (
    <Modal
      open
      wide
      onClose={onClose}
      title={title}
      footer={
        <div className="flex w-full items-center justify-between gap-3 text-xs">
          <span className="text-muted">{data ? t('dashAudit.inv.window', { from: fmtDateTime(data.from), to: fmtDateTime(data.to) }) : ''}</span>
          <div className="flex items-center gap-2">
            <button type="button" className="p-1 rounded hover:bg-surface-2 disabled:opacity-40 cursor-pointer" disabled={offset === 0 || loading} onClick={() => setOffset(Math.max(0, offset - PAGE))} aria-label="prev">
              <ChevronLeft className="w-4 h-4" />
            </button>
            <span className="font-mono text-muted">{pageNo} / {pages}</span>
            <button type="button" className="p-1 rounded hover:bg-surface-2 disabled:opacity-40 cursor-pointer" disabled={offset + PAGE >= total || loading} onClick={() => setOffset(offset + PAGE)} aria-label="next">
              <ChevronRight className="w-4 h-4" />
            </button>
          </div>
        </div>
      }
    >
      <div className="flex flex-wrap items-center gap-2">
        <div className="relative flex-1 min-w-[220px]">
          <Search className="w-3.5 h-3.5 text-muted absolute left-2.5 top-1/2 -translate-y-1/2" />
          <TextInput value={qInput} onChange={(e) => setQInput(e.target.value)} placeholder={t('dashAudit.inv.search')} maxLength={200} className="pl-8" data-testid="inv-search" />
        </div>
        <span className="text-xs text-muted">{t('dashAudit.inv.total', { n: fmtNum(total) })}</span>
        <BtnLink href={csvHref} download title={t('dashAudit.inv.exportHint')} testId="inv-export">
          <Download className="w-3.5 h-3.5" /> {t('dashAudit.inv.exportCsv')}
        </BtnLink>
      </div>
      <p className="text-xs text-muted">{t('dashAudit.inv.listHint')}</p>
      {error && <p className="text-xs text-danger">{error}</p>}
      <div className={`border border-border rounded-lg overflow-hidden ${loading ? 'opacity-60' : ''}`}>
        <table className="w-full text-xs table-fixed" data-testid="inv-table">
          <thead className="bg-surface-2/60 text-muted">
            <tr>
              <th className="text-left font-medium px-3 py-2 w-14">#</th>
              <th className="text-left font-medium px-3 py-2">{t('dashAudit.inv.colName')}</th>
              <th className="text-right font-medium px-3 py-2 w-28">{countLabel || t('dashAudit.inv.colEvents')}</th>
              <th className="w-40" aria-hidden="true" />
              <th className="w-10" aria-label={t('dashAudit.inv.actions')} />
            </tr>
          </thead>
          <tbody>
            {(data?.items || []).map((r, i) => (
              <tr key={`${offset}-${r.name}`} className="border-t border-border/50 hover:bg-surface-2/50 cursor-pointer" onClick={(e) => openMenu(e, r.name)} onContextMenu={(e) => openMenu(e, r.name)}>
                <td className="px-3 py-1.5 font-mono text-muted">{offset + i + 1}</td>
                <td className="px-3 py-1.5 font-mono text-foreground truncate" title={r.name}>{label ? label(r.name) : r.name}</td>
                <td className="px-3 py-1.5 font-mono text-right text-foreground">{fmtNum(r.count)}</td>
                <td className="px-3 py-1.5">
                  <div className="h-1.5 rounded-full bg-surface-2 overflow-hidden">
                    <div className="h-full rounded-full bg-primary/70" style={{ width: `${Math.max(2, (r.count / max) * 100)}%` }} />
                  </div>
                </td>
                <td className="px-1 py-1.5 text-right">
                  <button type="button" className="px-1.5 py-0.5 rounded hover:bg-surface-2 text-muted cursor-pointer" title={t('dashAudit.inv.actions')} aria-label={t('dashAudit.inv.actions')} aria-haspopup="menu" onClick={(e) => { e.stopPropagation(); openMenu(e, r.name); }}>⋯</button>
                </td>
              </tr>
            ))}
            {data && data.items.length === 0 && (
              <tr><td colSpan={5} className="px-3 py-6 text-center text-muted">{t('dashAudit.inv.empty')}</td></tr>
            )}
          </tbody>
        </table>
      </div>
      <InvContextMenu menu={menu} onClose={() => setMenu(null)} onInspect={onInspect ? (s, n) => { onClose(); onInspect(s, n); } : undefined} from={data?.from} to={data?.to} />
    </Modal>
  );
}
