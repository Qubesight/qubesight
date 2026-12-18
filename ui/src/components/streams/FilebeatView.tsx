// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useState, useEffect, useCallback, useMemo } from 'react';
import { Radio, Copy, Check, FileCode, ListChecks, KeyRound, Eye, EyeOff, Download, ExternalLink, Wrench } from 'lucide-react';
import { usePathname, useRouter, useSearchParams } from 'next/navigation';
import { RemovedStreamNote, useRemovedStreams } from './RemovedStreams';
import { Card, CardHeader } from '@/components/ui/Card';
import Button from '@/components/ui/Button';
import DataTable, { type Column } from '@/components/ui/DataTable';
import RowActions from '@/components/ui/RowActions';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import StatusBadge from '@/components/ui/StatusBadge';
import Switch from '@/components/ui/Switch';
import Toolbar from '@/components/ui/Toolbar';
import InfoHint from '@/components/ui/InfoHint';
import Stepper, { type StepDef } from '@/components/ui/Stepper';
import CopyField from '@/components/ui/CopyField';
import { Skeleton } from '@/components/ui/Skeleton';
import { FitPanel, Pager } from '@/components/assurance/fit';
import { useI18n } from '@/i18n';
import { useAuth } from '@/lib/auth';
import AdminOnlyNote from '@/components/ui/AdminOnlyNote';
import { useConfirm } from '@/components/ui/ConfirmModal';
import { fmtNum, fmtTime, portRanges } from '@/lib/format';
import { useCopyText } from '@/lib/useCopyText';
import { localizeApiBody } from '@/lib/apiError';
import { docsUrl } from '@/lib/docsUrl';

interface FilebeatSourceStat {
  source: string;
  sender_ip?: string;
  event_count: number;
  last_event_at: string;
  /** server_type values the source sent events for; older servers do not send it. */
  engines?: string[];
}

type Loc = { tr: string; en: string };
interface EngineVariant { id: string; label: Loc; block: string; yml: string }
interface EngineMethod { id: 'file' | 'export' | 'winlogbeat'; steps: Loc[]; variants: EngineVariant[] }
interface FilebeatEngine { id: string; name: string; guide: string; export_engine?: string; methods: EngineMethod[] }

interface AuditExportFile { engine: string; name: string; description: string; description_tr?: string; description_en?: string; platform: 'linux' | 'windows'; size: number; sha256: string }

interface FilebeatStatusResponse {
  enabled: boolean;
  kafka_endpoint: string;
  kafka_brokers?: string[];
  /** Virtual-IP cluster: addresses the brokers advertise (<VIP>:1909x): not written into Filebeat, must be open in the firewall. */
  kafka_advertised?: string[] | null;
  topic: string;
  kafka_username?: string;
  kafka_password_set?: boolean;
  kafka_sasl_mechanism?: string;
  /** Admin + ?reveal=1 only (the server writes a self-audit record). */
  kafka_password?: string;
  sources: FilebeatSourceStat[];
  docs: { engines?: FilebeatEngine[] };
}

/** Placeholder of the password in generated files (the server writes it only on the password line). */
const PASSWORD_PLACEHOLDER = '<FILEBEAT_PASSWORD>';
const PAGE = 25;
const ACTIVE_WINDOW_MS = 60 * 60 * 1000;

/** server_type value (upper case, as the worker writes it) -> engine id of the picker. */
function engineOfServerType(st: string): string {
  const u = st.toUpperCase();
  if (u.includes('POSTGRES')) return 'postgresql';
  if (u.includes('MYSQL') || u.includes('MARIADB') || u.includes('PERCONA')) return 'mysql';
  if (u.includes('SQL SERVER') || u === 'MSSQL') return 'mssql';
  if (u.includes('ORACLE')) return 'oracle';
  if (u.includes('HANA')) return 'hana';
  if (u.includes('CLICKHOUSE')) return 'clickhouse';
  if (u.includes('MONGO')) return 'mongodb';
  if (u.includes('COUCHBASE')) return 'couchbase';
  return u.toLowerCase();
}

/** Engine steps come from the server as bilingual prose; commands and snippets in them get a copy field, the rest is split into a short title and a hint. */
const COMMAND_RE = /^(systemctl|Start-Service|sudo) \S[^\n]*$/;
const LABELLED_PATH_RE = /^([^\n:]{3,80}): (\/[^\n]+)$/;
const LABELLED_BLOCK_RE = /^([^\n]{3,80}:)\n([\s\S]+)$/;

export default function FilebeatView() {
  const { t, locale } = useI18n();
  // Sources removed in Source Health are hidden by default (Source Health is the single source of truth); "Show removed" brings them back.
  const rs = useRemovedStreams('filebeat');
  const copyText = useCopyText();
  const { user } = useAuth();
  const isAdmin = user?.role === 'admin';
  const [ask, confirmEl] = useConfirm();
  const [data, setData] = useState<FilebeatStatusResponse | null>(null);
  // The revealed password lives only in this component's memory (the 10 s refresh is a password-less request and does not clear it).
  const [revealed, setRevealed] = useState<string | null>(null);
  const [revealing, setRevealing] = useState(false);
  const [revealError, setRevealError] = useState(false);
  const [copiedPw, setCopiedPw] = useState(false);
  const [loading, setLoading] = useState(true);
  const [toggling, setToggling] = useState(false);
  const [copied, setCopied] = useState<string | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [toggleError, setToggleError] = useState<string | null>(null);
  const [exportJobs, setExportJobs] = useState<{ version: string; files: AuditExportFile[] } | null>(null);
  const [exportJobsError, setExportJobsError] = useState(false);
  const [engineId, setEngineId] = useState('postgresql');
  const [methodId, setMethodId] = useState('');
  const [variantId, setVariantId] = useState('');
  // Detected sources: filters + paging (client-side: the API returns one row per source, a few hundred at most).
  const [q, setQ] = useState('');
  const [fEngine, setFEngine] = useState('');
  const [fStatus, setFStatus] = useState<'' | 'active' | 'quiet'>('');
  const [page, setPage] = useState(0);
  // Sources (daily monitoring) and Setup (one-off instructions) are two views of the tab; `?sub=` keeps the choice linkable.
  const router = useRouter();
  const pathname = usePathname();
  const params = useSearchParams();
  const subParam = params.get('sub');

  useEffect(() => {
    let live = true;
    fetch('/api/v1/audit-export', { cache: 'no-store' })
      .then((r) => (r.ok ? r.json() : Promise.reject(new Error(String(r.status)))))
      .then((b) => { if (live) setExportJobs({ version: String(b.version ?? ''), files: Array.isArray(b.files) ? b.files : [] }); })
      .catch(() => { if (live) setExportJobsError(true); });
    return () => { live = false; };
  }, []);

  const load = useCallback(async () => {
    try {
      const res = await fetch('/api/v1/filebeat/integrations');
      if (res.ok) {
        setData(localizeApiBody(await res.json()));
        setLoadError(null);
      } else {
        const body = localizeApiBody(await res.json().catch(() => ({} as Record<string, unknown>)));
        setLoadError((typeof body.error === 'string' && body.error) || `HTTP ${res.status}`);
      }
    } catch (e) {
      setLoadError(e instanceof Error ? e.message : String(e));
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => { load(); }, [load]);
  useEffect(() => {
    const id = setInterval(load, 10000);
    return () => clearInterval(id);
  }, [load]);

  const handleToggle = async () => {
    if (!data || toggling) return;
    const next = !data.enabled;
    // Turning off loses live logs (messages arriving while off are read and not written, and do not come back): ask first.
    if (!next && !(await ask({ title: t('filebeat.disableConfirmTitle'), body: t('filebeat.disableConfirm'), confirmLabel: t('filebeat.disableConfirmAccept') }))) return;
    setToggling(true);
    setToggleError(null);
    setData({ ...data, enabled: next });
    try {
      const res = await fetch('/api/v1/filebeat/settings', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ enabled: next }),
      });
      if (!res.ok) {
        const body = localizeApiBody(await res.json().catch(() => ({} as Record<string, unknown>)));
        throw new Error((typeof body.error === 'string' && body.error) || (typeof body.detail === 'string' && body.detail) || `HTTP ${res.status}`);
      }
    } catch (e) {
      setData({ ...data, enabled: !next });
      setToggleError(t('filebeat.toggleFailed', { error: e instanceof Error ? e.message : String(e) }));
    } finally {
      setToggling(false);
      load();
    }
  };

  // Reveal the password: admin only; the server writes every reveal to the audit trail.
  const toggleReveal = async () => {
    if (revealed !== null) { setRevealed(null); return; }
    setRevealing(true);
    setRevealError(false);
    try {
      const res = await fetch('/api/v1/filebeat/integrations?reveal=1', { cache: 'no-store' });
      const body: FilebeatStatusResponse | null = res.ok ? localizeApiBody(await res.json()) : null;
      if (body?.kafka_password) setRevealed(body.kafka_password);
      else setRevealError(true);
    } catch {
      setRevealError(true);
    } finally {
      setRevealing(false);
    }
  };

  const copyPassword = async () => {
    if (revealed === null) return;
    if (!(await copyText(revealed))) return;
    setCopiedPw(true);
    setTimeout(() => setCopiedPw(false), 2000);
  };

  // With the password revealed, the placeholder (only on the password line) is replaced by the real value.
  const shown = (raw: string) =>
    revealed === null ? raw : raw.replace(`password: "${PASSWORD_PLACEHOLDER}"`, `password: ${JSON.stringify(revealed)}`);

  const copy = async (key: string, text: string) => {
    if (!(await copyText(text))) return;
    setCopied(key);
    setTimeout(() => setCopied((c) => (c === key ? null : c)), 2000);
  };

  const engines = data?.docs?.engines ?? [];
  const engine = engines.find((e) => e.id === engineId) ?? engines[0];
  const method = engine?.methods.find((m) => m.id === methodId) ?? engine?.methods[0];
  const variant = method?.variants.find((v) => v.id === variantId) ?? method?.variants[0];
  const pickEngine = (id: string) => { setEngineId(id); setMethodId(''); setVariantId(''); };
  const pickMethod = (id: string) => { setMethodId(id); setVariantId(''); };

  const sources = data?.sources ?? [];
  const seg: 'sources' | 'setup' = subParam === 'sources' || subParam === 'setup' ? subParam : sources.length > 0 ? 'sources' : 'setup';
  const setSeg = (v: string) => {
    const next = new URLSearchParams(params.toString());
    next.set('sub', v);
    router.replace(`${pathname}?${next.toString()}`, { scroll: false });
  };
  const brokers = data ? (data.kafka_brokers?.length ? data.kafka_brokers : data.kafka_endpoint.split(',').map((s) => s.trim()).filter(Boolean)) : [];
  const advertised = data?.kafka_advertised ?? [];
  const firewall = (() => {
    const by = new Map<string, number[]>();
    for (const a of [...brokers, ...advertised]) {
      const i = a.lastIndexOf(':');
      if (i <= 0) continue;
      const port = Number(a.slice(i + 1));
      if (!port) continue;
      by.set(a.slice(0, i), [...(by.get(a.slice(0, i)) || []), port]);
    }
    return [...by.entries()].map(([host, ports]) => `${host} → TCP ${portRanges(ports)}`);
  })();

  const nameOf = (s: FilebeatSourceStat) => s.source.replace(/^filebeat:/, '');
  const engineName = (id: string) => engines.find((e) => e.id === id)?.name ?? id.toUpperCase();
  const sourceEngines = (s: FilebeatSourceStat) => [...new Set((s.engines ?? []).map(engineOfServerType))];
  const removedCount = sources.filter((s) => rs.isRemoved(nameOf(s))).length;
  const rows = useMemo(() => {
    const now = Date.now();
    const needle = q.trim().toLowerCase();
    return sources
      .filter((s) => rs.showRemoved || !rs.isRemoved(nameOf(s)))
      .filter((s) => !needle || s.source.toLowerCase().includes(needle) || (s.sender_ip ?? '').includes(needle))
      .filter((s) => !fEngine || sourceEngines(s).includes(fEngine))
      .filter((s) => {
        if (!fStatus) return true;
        const active = now - new Date(s.last_event_at).getTime() <= ACTIVE_WINDOW_MS;
        return fStatus === 'active' ? active : !active;
      })
      .sort((a, b) => {
        // Quiet sources first: a source that stopped sending is what needs attention; newest first inside each group.
        const qa = now - new Date(a.last_event_at).getTime() > ACTIVE_WINDOW_MS;
        const qb = now - new Date(b.last_event_at).getTime() > ACTIVE_WINDOW_MS;
        if (qa !== qb) return qa ? -1 : 1;
        return (b.last_event_at || '').localeCompare(a.last_event_at || '');
      });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [sources, q, fEngine, fStatus, rs.showRemoved, rs.removedByName]);
  const pageRows = rows.slice(page * PAGE, (page + 1) * PAGE);
  useEffect(() => { if (page > 0 && page * PAGE >= rows.length) setPage(0); }, [rows.length, page]);
  const totalEvents = sources.reduce((a, b) => a + (b.event_count || 0), 0);
  const listed = sources.filter((s) => !rs.isRemoved(nameOf(s)));
  const activeCount = listed.filter((s) => Date.now() - new Date(s.last_event_at).getTime() <= ACTIVE_WINDOW_MS).length;

  const field = 'h-8 rounded-md border border-border-strong bg-background px-2 text-sm text-foreground';
  const link = 'inline-flex items-center gap-1 text-xs text-primary hover:underline';
  const methodLabel = (id: string) => (id === 'export' ? t('filebeat.methodExport') : id === 'winlogbeat' ? t('filebeat.methodWinlogbeat') : t('filebeat.methodFile'));
  const exportFiles = (exportJobs?.files ?? []).filter((f) => engine?.export_engine && f.engine === engine.export_engine);

  const copyBtn = (key: string, label: string, text: string, tid: string, primary = false) => (
    <Button type="button" variant={primary ? 'primary' : 'ghost'} size="xs" onClick={() => copy(key, text)} data-testid={tid}>
      {copied === key ? <Check className={`w-3.5 h-3.5 ${primary ? '' : 'text-success'}`} aria-hidden="true" /> : <Copy className="w-3.5 h-3.5" aria-hidden="true" />}
      {copied === key ? t('filebeat.copied') : label}
    </Button>
  );

  const lbl = 'text-xs font-semibold text-muted mb-0.5 flex items-center';
  const connection = data && (
    <Card className="shrink-0" data-testid="filebeat-connection">
      <CardHeader title={t('filebeat.connectionTitle')} info={t('filebeat.connectionShared')} />
      <div className="flex flex-col gap-2.5 p-3">
      <div className="flex items-start gap-2.5">
        <div className="min-w-0 flex-1 space-y-2" data-testid="filebeat-kafka-brokers">
          <div>
            <p className={lbl}>
              {t('filebeat.kafkaHosts')}
              {advertised.length > 0
                ? <InfoHint text={t('filebeat.kafkaVipHint', { ports: portRanges(advertised.map((a) => Number(a.slice(a.lastIndexOf(':') + 1)))) })} testId="filebeat-vip-hint" className="ml-1" />
                : brokers.length > 1 && <InfoHint text={t('filebeat.kafkaBrokersHint')} className="ml-1" />}
            </p>
            <div className="space-y-1">
              {brokers.map((b) => <CopyField key={b} value={b} label={t('filebeat.kafkaHosts')} />)}
            </div>
          </div>
          <div>
            <p className={lbl}>{t('filebeat.kafkaTopicLabel')}</p>
            <CopyField value={data.topic} label={t('filebeat.kafkaTopicLabel')} />
          </div>
          {firewall.length > 0 && (
            <div data-testid="filebeat-firewall">
              <p className={lbl}>{t('filebeat.firewall')}</p>
              <div className="space-y-1">
                {firewall.map((f) => <CopyField key={f} value={f} label={t('filebeat.firewall')} />)}
              </div>
            </div>
          )}
        </div>
      </div>
      {data.kafka_username ? (
        <div className="border-t border-border/60 pt-2.5" data-testid="filebeat-kafka-auth">
          <p className="text-xs font-semibold text-foreground flex items-center gap-1.5"><KeyRound className="w-3.5 h-3.5 text-primary" />{t('filebeat.kafkaAuthTitle')}<InfoHint text={t('filebeat.kafkaAuthHint', { topic: data.topic, placeholder: PASSWORD_PLACEHOLDER })} /></p>
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-2 mt-1.5">
            <div>
              <p className={lbl}>{t('filebeat.kafkaUser')}</p>
              <CopyField value={data.kafka_username} label={t('filebeat.kafkaUser')} />
            </div>
            <div>
              <p className={lbl}>{t('filebeat.kafkaMechanism')}</p>
              <CopyField value={data.kafka_sasl_mechanism || 'SCRAM-SHA-256'} label={t('filebeat.kafkaMechanism')} />
            </div>
          </div>
          <div className="mt-2 flex flex-wrap items-center gap-x-3 gap-y-1 text-xs">
            <span className="text-muted">{t('filebeat.kafkaPassword')}</span>
            {!data.kafka_password_set ? (
              <StatusBadge tone="warn" label={t('filebeat.kafkaPasswordNotSet')} />
            ) : (
              <>
                <span className="font-mono text-foreground break-all" data-testid="filebeat-kafka-password">{revealed ?? '••••••••••••••••'}</span>
                {isAdmin && (
                  <button type="button" onClick={toggleReveal} disabled={revealing} className="text-xs text-muted hover:text-foreground flex items-center gap-1 transition disabled:opacity-60">
                    {revealed !== null ? <EyeOff className="w-3.5 h-3.5" /> : <Eye className="w-3.5 h-3.5" />}
                    {revealed !== null ? t('filebeat.hidePassword') : t('filebeat.showPassword')}
                  </button>
                )}
                {revealed !== null && (
                  <button type="button" onClick={copyPassword} className="text-xs text-muted hover:text-foreground flex items-center gap-1 transition">
                    {copiedPw ? <Check className="w-3.5 h-3.5 text-success" /> : <Copy className="w-3.5 h-3.5" />}
                    {copiedPw ? t('filebeat.copied') : t('filebeat.copyPassword')}
                  </button>
                )}
                {/* Who may reveal and that every reveal is audited: kept as a hint to stay inside the text budget. */}
                <InfoHint text={isAdmin ? t('filebeat.revealAudited') : t('filebeat.revealAdminOnly')} testId="filebeat-reveal-note" />
              </>
            )}
          </div>
          {data.kafka_password_set && revealError && (
            <p className="text-xs text-danger mt-1" role="alert">{t('filebeat.revealFailed')}</p>
          )}
        </div>
      ) : (
        <p className="text-xs text-warning leading-relaxed" data-testid="filebeat-kafka-auth-off">{t('filebeat.kafkaAuthOff')}</p>
      )}
      </div>
    </Card>
  );

  const statusCard = data && (
    <div className="flex shrink-0 flex-col items-end gap-1" data-testid="filebeat-status">
      <div className="flex items-center gap-2">
        <StatusBadge tone={data.enabled ? 'ok' : 'warn'} label={data.enabled ? t('filebeat.enabled') : t('filebeat.disabled')} />
        <InfoHint text={t('filebeat.toggleHint')} />
        <Switch checked={data.enabled} onChange={() => void handleToggle()} disabled={toggling || !isAdmin} label={t('filebeat.switchLabel')} testId="filebeat-toggle" />
      </div>
      {!isAdmin && <AdminOnlyNote />}
      {toggleError && <p className="text-xs text-danger break-words" role="alert" data-testid="filebeat-toggle-error">{toggleError}</p>}
    </div>
  );

  // One toolbar row: status counts (they filter), search, engine, removed sources, event total.
  const sourcesToolbar = (
    <Toolbar
      testId="filebeat-sources-filters"
      segmented={
        <SegmentedFilter
          label={t('filebeat.filterStatus')}
          value={fStatus}
          onChange={(v) => { setFStatus(v as typeof fStatus); setPage(0); }}
          testId="filebeat-source-kpis"
          options={[
            { id: '', label: <span title={t('filebeat.statusAll')}>{t('filebeat.kpiSources')}</span>, count: listed.length, testId: 'filebeat-kpi-all' },
            { id: 'active', label: <span title={t('filebeat.statusActive')}>{t('filebeat.statusActiveShort')}</span>, count: activeCount, testId: 'filebeat-kpi-active' },
            { id: 'quiet', label: <span title={t('filebeat.statusQuiet')}>{t('filebeat.statusQuietShort')}</span>, count: listed.length - activeCount, testId: 'filebeat-kpi-quiet' },
          ]}
        />
      }
      search={{ value: q, onChange: (v) => { setQ(v); setPage(0); }, placeholder: t('filebeat.search'), label: t('filebeat.search'), widthClass: 'w-52' }}
      filters={
        <>
          <select value={fEngine} onChange={(e) => { setFEngine(e.target.value); setPage(0); }} aria-label={t('filebeat.filterEngine')} className={field}>
            <option value="">{t('filebeat.allEngines')}</option>
            {engines.map((e) => <option key={e.id} value={e.id}>{e.name}</option>)}
          </select>
          {removedCount > 0 && (
            <label className="flex items-center gap-1.5 whitespace-nowrap text-xs text-foreground cursor-pointer" data-testid="removed-streams-bar">
              <input type="checkbox" checked={rs.showRemoved} onChange={() => { rs.setShowRemoved(!rs.showRemoved); setPage(0); }} />
              {t('filebeat.showRemoved', { n: removedCount })}
            </label>
          )}
        </>
      }
      meta={`${t('filebeat.kpiEvents')}: ${fmtNum(totalEvents)}`}
    />
  );

  const openSetup = (engineIdToShow?: string) => {
    if (engineIdToShow && engines.some((e) => e.id === engineIdToShow)) pickEngine(engineIdToShow);
    setSeg('setup');
  };

  const sourceColumns: Column<FilebeatSourceStat>[] = [
    {
      key: 'source',
      header: t('filebeat.colSource'),
      render: (s) => (
        <div className="min-w-0">
          {rs.isRemoved(nameOf(s)) && <RemovedStreamNote assets={rs.removedByName.get(nameOf(s))?.removed_assets || []} onRestored={rs.reload} />}
          <span className="block max-w-[22rem] truncate font-mono text-xs" title={nameOf(s)}>{nameOf(s)}</span>
        </div>
      ),
    },
    { key: 'ip', header: t('filebeat.senderIp'), className: 'whitespace-nowrap font-mono text-xs text-muted', render: (s) => s.sender_ip || '—' },
    {
      key: 'state',
      header: t('filebeat.colState'),
      render: (s) => {
        const active = Date.now() - new Date(s.last_event_at).getTime() <= ACTIVE_WINDOW_MS;
        return <StatusBadge tone={active ? 'ok' : 'neutral'} label={active ? t('filebeat.statusActiveShort') : t('filebeat.statusQuietShort')} title={active ? t('filebeat.statusActive') : t('filebeat.statusQuiet')} />;
      },
    },
    { key: 'engine', header: t('filebeat.colEngine'), className: 'whitespace-nowrap text-xs', render: (s) => { const engs = sourceEngines(s); return engs.length ? engs.map(engineName).join(', ') : '—'; } },
    { key: 'events', header: t('filebeat.colEvents'), className: 'text-right tabular-nums text-xs', headerClassName: 'text-right', render: (s) => fmtNum(s.event_count) },
    { key: 'last', header: t('filebeat.colLast'), className: 'whitespace-nowrap tabular-nums text-xs text-muted', render: (s) => fmtTime(s.last_event_at) },
  ];

  const sourcesPanel = (
    <Card variant="static" className="overflow-hidden" testId="filebeat-sources-card">
      <div className="border-b border-border/60 p-3">{sourcesToolbar}</div>
      <div data-testid="filebeat-sources">
        {sources.length === 0 ? (
          <div className="p-6 flex flex-col items-center gap-3 text-center" data-empty-state="">
            <Radio className="w-5 h-5 text-muted" aria-hidden="true" />
            <p className="text-sm text-muted">{t('filebeat.sourcesEmpty')}</p>
            <Button variant="secondary" size="sm" onClick={() => openSetup()}><Wrench className="h-3.5 w-3.5" aria-hidden="true" />{t('filebeat.segSetup')}</Button>
          </div>
        ) : (
          <DataTable
            testId="filebeat-sources-table"
            rowTestId="filebeat-source-row"
            ariaLabel={t('filebeat.sourcesTitle')}
            columns={sourceColumns}
            rows={pageRows}
            rowKey={(s) => s.source}
            rowClassName={(s) => (rs.isRemoved(nameOf(s)) ? 'opacity-60' : '')}
            emptyTitle={t('filebeat.noMatch')}
            dense
            rowActions={(s) => {
              const eng = sourceEngines(s)[0];
              return (
                <RowActions
                  testId={`filebeat-source-actions-${nameOf(s)}`}
                  menuLabel={t('filebeat.rowActionsFor', { name: nameOf(s) })}
                  items={[
                    { id: 'setup', label: t('filebeat.rowSetup', { engine: eng ? engineName(eng) : 'Filebeat' }), icon: Wrench, onSelect: () => openSetup(eng) },
                    { id: 'copy-name', label: t('filebeat.rowCopyName'), icon: Copy, onSelect: () => void copyText(nameOf(s)) },
                    { id: 'copy-ip', label: t('filebeat.rowCopyIp'), icon: Copy, onSelect: () => void copyText(s.sender_ip || ''), hidden: !s.sender_ip },
                  ]}
                />
              );
            }}
          />
        )}
      </div>
      {rows.length > PAGE && <div className="border-t border-border/60"><Pager page={page} size={PAGE} total={rows.length} onPage={setPage} testId="filebeat-sources-pager" /></div>}
    </Card>
  );

  const engineSeen = (id: string) => sources.some((s) => sourceEngines(s).includes(id) && !rs.isRemoved(nameOf(s)));
  const picker = (
    <div className="flex flex-wrap items-center gap-2" data-testid="filebeat-engine-picker">
      <select value={engine?.id ?? ''} onChange={(e) => pickEngine(e.target.value)} aria-label={t('filebeat.enginesTitle')} className={`${field} min-w-[14rem]`} data-testid="filebeat-engine-select">
        {engines.map((e) => (
          <option key={e.id} value={e.id}>{engineSeen(e.id) ? t('filebeat.engineOptionSeen', { engine: e.name }) : e.name}</option>
        ))}
      </select>
      {engine && engineSeen(engine.id) && <StatusBadge tone="ok" label={t('filebeat.engineSeenShort')} title={t('filebeat.engineSeen')} testId="filebeat-engine-seen" />}
      {engine && engine.methods.length > 1 && (
        <SegmentedFilter
          label={t('filebeat.methodLabel')}
          value={method?.id ?? ''}
          onChange={pickMethod}
          testId="filebeat-method-tabs"
          options={engine.methods.map((m) => ({ id: m.id, label: methodLabel(m.id) }))}
        />
      )}
    </div>
  );

  const exportWhy = engine ? t(`filebeat.exportWhy.${engine.id}`) !== `filebeat.exportWhy.${engine.id}` ? t(`filebeat.exportWhy.${engine.id}`) : t('filebeat.exportWhy.other') : '';
  const stepsOf = (steps: Loc[], prefix: string): StepDef[] =>
    steps.map((st, i) => {
      const text = (locale === 'en' ? st.en : st.tr).trim();
      const id = `${prefix}-${i}`;
      const lab = text.match(LABELLED_PATH_RE);
      const blk = text.match(LABELLED_BLOCK_RE);
      if (COMMAND_RE.test(text)) return { id, title: t('filebeat.stepRun'), slot: <CopyField value={text} label={text} /> };
      if (lab) return { id, title: lab[1], slot: <CopyField value={lab[2]} label={lab[1]} /> };
      if (blk) return {
        id, title: blk[1],
        slot: (
          <div className="rounded-lg border border-border bg-background">
            <pre data-code-block="" className="p-2 text-xs leading-relaxed font-mono text-foreground/90 overflow-x-auto custom-scrollbar">{blk[2].replace(/^\n+/, '')}</pre>
            <div className="border-t border-border/60 px-2 py-1">{copyBtn(id, t('info.copy'), blk[2].replace(/^\n+/, ''), `filebeat-step-copy-${i}`)}</div>
          </div>
        ),
      };
      const m = text.match(/^(.+?[.!?])\s+(\S[\s\S]*)$/);
      return m ? { id, title: m[1], info: m[2] } : { id, title: text };
    });
  const isFullFile = !!variant && variant.yml !== variant.block && variant.yml.startsWith('filebeat.inputs');
  const enginePanel = (
    <FitPanel title={t('filebeat.engineSetupTitle')} toolbar={picker} testId="filebeat-engine-panel" bodyClassName="p-4">
      {!engine || !method || !variant ? (
        <p className="text-sm text-muted" data-testid="filebeat-engines-missing">{t('filebeat.enginesMissing')}</p>
      ) : (
        <div className="flex flex-col gap-4" data-testid={`filebeat-engine-body-${engine.id}`}>
          <div className="flex flex-wrap items-center gap-x-4 gap-y-1">
            <a href={docsUrl(engine.guide)} target="_blank" rel="noopener noreferrer" className={link} data-testid="filebeat-guide-link"><ExternalLink className="w-3.5 h-3.5" />{t('filebeat.guide', { engine: engine.name })}</a>
            <a href={docsUrl('integrations/self-managed-common/')} target="_blank" rel="noopener noreferrer" className={link} title={t('filebeat.guideCommon')}><ExternalLink className="w-3.5 h-3.5" />{t('filebeat.guideCommonShort')}</a>
            <span className="inline-flex items-center gap-1 whitespace-nowrap">
              <a href={docsUrl('integrations/ingest-tls/')} target="_blank" rel="noopener noreferrer" className={link}><ExternalLink className="w-3.5 h-3.5" />{t('filebeat.guideTls')}</a>
              <InfoHint text={t('filebeat.guideOnline')} />
            </span>
          </div>

          <div className="border-t border-border pt-3">
            <h4 className="text-sm font-medium mb-2 flex items-center gap-1.5 text-foreground"><ListChecks className="w-3.5 h-3.5" />{t('filebeat.stepsTitle')}</h4>
            <Stepper steps={stepsOf(method.steps, engine.id + method.id)} testId="filebeat-steps" />
          </div>

          {method.id === 'export' && (
            <div data-testid="audit-export-jobs">
              <h4 className="text-sm font-medium mb-1.5 flex items-center gap-1.5 text-foreground"><FileCode className="w-3.5 h-3.5" />{t('filebeat.exportJobsTitle')}<InfoHint text={t('filebeat.exportJobsHint', { version: exportJobs?.version || '' })} /></h4>
              <p className="text-xs text-muted mb-2" data-testid="audit-export-why">{exportWhy}</p>
              {exportJobsError && <p className="text-xs text-danger">{t('filebeat.exportJobsFailed')}</p>}
              <div className="space-y-1.5">
                {exportFiles.map((f) => (
                  <div key={f.engine + '/' + f.name} className="flex items-center justify-between gap-3 border-b border-border py-2">
                    <div className="min-w-0">
                      <p className="text-xs font-mono text-foreground truncate">{f.name} <span className="text-muted">({f.platform === 'windows' ? t('filebeat.exportJobsWindows') : t('filebeat.exportJobsLinux')})</span></p>
                      <p className="text-xs text-muted truncate">{(locale === 'en' ? f.description_en : f.description_tr) || f.description}</p>
                      <p className="text-xs font-mono text-muted/80 truncate" title={f.sha256}>SHA-256 {f.sha256}</p>
                    </div>
                    <a href={`/api/v1/audit-export/${encodeURIComponent(f.engine)}/${encodeURIComponent(f.name)}`} download={f.name} className={`${link} shrink-0`}>
                      <Download className="w-3.5 h-3.5" />{t('filebeat.exportJobsDownload')}
                    </a>
                  </div>
                ))}
              </div>
            </div>
          )}

          <div>
            {method.variants.length > 1 && (
              <SegmentedFilter
                className="mb-2"
                label={t('filebeat.variantLabel')}
                value={variant.id}
                onChange={setVariantId}
                testId="filebeat-variant-tabs"
                options={method.variants.map((v) => ({ id: v.id, label: locale === 'en' ? v.label.en : v.label.tr }))}
              />
            )}
            <div className="rounded-lg border border-border bg-surface overflow-hidden" data-testid="filebeat-config">
              <div className="px-4 py-2 border-b border-border flex flex-wrap items-center justify-between gap-2 bg-surface-2/50">
                <span className="text-xs font-semibold text-foreground">{t('filebeat.configTitle')}{isFullFile && <InfoHint text={t('filebeat.fullYmlHint')} className="ml-1" />}</span>
                <span className="flex items-center gap-2">
                  {copyBtn('block', method.id === 'winlogbeat' ? t('filebeat.copyFile') : t('filebeat.copyBlock'), shown(variant.block), 'filebeat-copy-block', !isFullFile)}
                  {isFullFile && copyBtn('full', t('filebeat.copyFullYml'), shown(variant.yml), 'filebeat-copy-full', true)}
                </span>
              </div>
              <pre data-code-block="" className="p-3 text-xs leading-relaxed font-mono text-foreground/90 overflow-x-auto custom-scrollbar">{shown(variant.block)}</pre>
            </div>
          </div>
        </div>
      )}
    </FitPanel>
  );

  return (
    // No fixed-height boxes: the page region scrolls, so the sources table shows all its rows.
    <div className="flex flex-col gap-4 w-full min-w-0 p-4 sm:p-6">
      <div className="flex flex-wrap items-start justify-between gap-4 shrink-0">
        <div className="flex flex-wrap items-center gap-3">
          {data && (
            <SegmentedFilter
              label={t('filebeat.segLabel')}
              value={seg}
              onChange={setSeg}
              testId="filebeat-segments"
              options={[
                { id: 'sources', label: t('filebeat.segSources'), count: listed.length, testId: 'filebeat-seg-sources' },
                { id: 'setup', label: t('filebeat.segSetup'), testId: 'filebeat-seg-setup' },
              ]}
            />
          )}
          <p className="text-sm text-muted">{t('filebeat.subtitleShort')}<InfoHint text={`${t('filebeat.subtitle')} ${t('filebeat.info')}`} guide="integrations/filebeat-kafka/" className="ml-1" /></p>
        </div>
        {statusCard}
      </div>

      {loading ? (
        <div className="flex flex-col gap-4">
          <Skeleton className="h-20 w-full rounded-lg" />
          <Skeleton className="h-64 w-full rounded-lg" />
        </div>
      ) : !data && loadError ? (
        <Card className="p-5 border-danger/40" data-testid="filebeat-load-error">
          <p className="text-sm font-semibold text-foreground">{t('filebeat.loadFailed')}</p>
          <p className="text-xs text-danger mt-1 break-words">{loadError}</p>
          <Button variant="secondary" size="sm" className="mt-3" onClick={() => { setLoading(true); void load(); }}>
            {t('common.retry')}
          </Button>
        </Card>
      ) : data && (seg === 'sources' ? sourcesPanel : (
        // Setup: shared connection values beside the per-engine instructions.
        <div className="grid gap-4 xl:grid-cols-2 2xl:grid-cols-[minmax(0,5fr)_minmax(0,7fr)] items-start" data-testid="filebeat-setup">
          <div className="min-w-0">{connection}</div>
          <div className="min-w-0">{enginePanel}</div>
        </div>
      ))}
      {confirmEl}
    </div>
  );
}
