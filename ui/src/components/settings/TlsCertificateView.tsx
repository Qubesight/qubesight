// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Settings -> Web certificate (HTTPS). Shows the certificate the gateway serves the UI and the API with, checks and activates an
// organisation certificate (chain + private key) without a restart, creates a CSR whose private key stays on the server, rolls back to the
// previous certificate and renews the self-signed one. The private key lives only in this component's memory state: it never goes to
// browser storage, the URL or a log, and it is cleared after a successful activation. In an HA cluster the certificate is one for the whole
// cluster: a change spreads to every node, and the cluster card shows the fingerprint each node's gateway serves.

import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { AlertTriangle, Copy, Download, Eye, EyeOff, Info, RefreshCw, RotateCcw, ShieldCheck, Trash2, X, XCircle } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useTimeZone, type DateShape } from '@/lib/timezone';
import { useCopyText } from '@/lib/useCopyText';
import Button from '@/components/ui/Button';
import InfoHint from '@/components/ui/InfoHint';
import InfoBox from '@/components/ui/InfoBox';
import CopyField from '@/components/ui/CopyField';
import { Card, CardHeader } from '@/components/ui/Card';
import { Kpi, KpiRow } from '@/components/ui/Kpi';
import MetaList from '@/components/ui/MetaList';
import Notice, { type NoticeTone } from '@/components/ui/Notice';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import StatusBadge, { type BadgeTone } from '@/components/ui/StatusBadge';
import Toolbar from '@/components/ui/Toolbar';
import DataTable, { type Column } from '@/components/ui/DataTable';
import { useConfirm } from '@/components/ui/ConfirmModal';
import { Field } from '@/components/assurance/shared';
import { Skeleton, SkeletonText } from '@/components/ui/Skeleton';
import {
  MAX_PEM_BYTES, errorCode, groupFindings, splitHosts,
  type CertInfo, type ClusterNode, type ClusterResult, type ClusterView, type Finding, type Report, type SelfCheck, type TlsState,
} from './tlsTypes';
import { localizeApiBody } from '@/lib/apiError';
import { useSubTab } from '@/components/shell/SubTabs';

const BASE = '/api/v1/admin/tls';
const OS_TABS = ['mac', 'win', 'linux', 'firefox'] as const;
const OS_KEY = { mac: 'tls.rootca.howMac', win: 'tls.rootca.howWin', linux: 'tls.rootca.howLinux', firefox: 'tls.rootca.howFirefox' } as const;
const DATE_ONLY: DateShape = { time: 'none' };

interface ApiResult<T> {
  ok: boolean;
  status: number;
  data: T | null;
  /** Machine-readable error code (a tls.err.* key); empty on success. */
  code: string;
  /** The server's explanation (only its own validation texts; never key or certificate material). */
  message: string;
}

async function call<T>(path: string, init: RequestInit = {}): Promise<ApiResult<T>> {
  try {
    const res = await fetch(path, { credentials: 'include', cache: 'no-store', ...init });
    let body: unknown = null;
    try {
      body = localizeApiBody(await res.json());
    } catch {
      /* no body or not JSON */
    }
    if (res.ok) return { ok: true, status: res.status, data: body as T, code: '', message: '' };
    if (res.status === 401 && typeof window !== 'undefined') window.dispatchEvent(new CustomEvent('qubesight:unauthorized'));
    const b = (body ?? {}) as { error?: unknown; message?: unknown };
    const raw = typeof b.error === 'string' ? b.error : '';
    return {
      ok: false,
      status: res.status,
      data: body as T,
      code: raw || (res.status === 403 || res.status === 401 ? 'forbidden' : 'internal'),
      message: typeof b.message === 'string' ? b.message : '',
    };
  } catch {
    return { ok: false, status: 0, data: null, code: 'network', message: '' };
  }
}

function postJSON<T>(path: string, body: unknown): Promise<ApiResult<T>> {
  return call<T>(path, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) });
}

type TFn = (key: string, params?: Record<string, string | number>) => string;
type FormatDateTime = (value: string, shape?: DateShape) => string;

const LOCAL_NAMES = new Set(['localhost', '127.0.0.1', '::1']);

function daysTone(days: number): 'success' | 'warning' | 'danger' {
  if (days < 0) return 'danger';
  if (days < 30) return 'warning';
  return 'success';
}

function downloadText(filename: string, text: string) {
  const url = URL.createObjectURL(new Blob([text], { type: 'application/x-pem-file' }));
  const a = document.createElement('a');
  a.href = url;
  a.download = filename;
  document.body.appendChild(a);
  a.click();
  a.remove();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}

const shortFp = (fp?: string) => (fp ? `${fp.slice(0, 23)}…` : '—');
const DOWNLOAD_CLS = 'inline-flex items-center justify-center gap-1.5 h-control-sm px-3 text-xs font-medium rounded-md border border-border-strong text-foreground hover:bg-surface-2 transition-colors';
const AREA_CLS = 'w-full rounded-md border border-border bg-background px-3 py-2.5 text-xs font-mono text-foreground';

export default function TlsCertificateView() {
  const { t } = useI18n();
  const copyText = useCopyText();
  const { formatDateTime } = useTimeZone();
  const [ask, confirmEl] = useConfirm();

  const [state, setState] = useState<TlsState | null>(null);
  const [loaded, setLoaded] = useState(false);
  const [loadCode, setLoadCode] = useState('');
  const [notice, setNotice] = useState<{ tone: NoticeTone; text: string } | null>(null);
  const [busy, setBusy] = useState('');
  const [sub, setSub] = useSubTab(['current', 'change'], 'current');
  const [os, setOs] = useState<(typeof OS_TABS)[number]>('mac');

  const [certText, setCertText] = useState('');
  const [keyText, setKeyText] = useState('');
  const [showKey, setShowKey] = useState(false);
  const [report, setReport] = useState<Report | null>(null);

  const [regenHosts, setRegenHosts] = useState('');
  const [csrCN, setCsrCN] = useState('');
  const [csrHosts, setCsrHosts] = useState('');
  const [csrKeyType, setCsrKeyType] = useState('ecdsa-p256');
  const [copied, setCopied] = useState('');

  const certFile = useRef<HTMLInputElement>(null);
  const keyFile = useRef<HTMLInputElement>(null);
  const prefilled = useRef(false);

  const errText = useCallback((code: string, detail = '') => t(`tls.err.${errorCode(code)}`, { detail }), [t]);

  const load = useCallback(async () => {
    const r = await call<TlsState>(BASE);
    if (r.ok && r.data) {
      setState(r.data);
      setLoadCode('');
    } else {
      setLoadCode(r.code);
    }
    setLoaded(true);
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  // The renew and CSR forms start with the address the administrator connected through and the certificate's current names (first load only).
  const status = state?.status;
  const defaultHosts = useMemo(() => {
    const names = [...(status?.active.dns_names ?? []), ...(status?.active.ip_addresses ?? [])].filter((n) => !LOCAL_NAMES.has(n.toLowerCase()));
    const host = state?.current_host;
    if (host && !LOCAL_NAMES.has(host.toLowerCase()) && !names.some((n) => n.toLowerCase() === host.toLowerCase())) names.push(host);
    return names;
  }, [status, state?.current_host]);
  useEffect(() => {
    if (!loaded || prefilled.current || !status) return;
    prefilled.current = true;
    setRegenHosts((prev) => prev || defaultHosts.join(', '));
    // In a cluster the request covers every cluster name (node addresses, virtual IP, DNS name), so the signed certificate is valid on any node.
    const clusterHosts = state?.cluster?.error ? [] : (state?.cluster?.hosts ?? []);
    const here = state?.current_host && !LOCAL_NAMES.has(state.current_host.toLowerCase()) ? state.current_host : '';
    const csrDefault = clusterHosts.length > 0 ? [...(here && !clusterHosts.some((h) => h.toLowerCase() === here.toLowerCase()) ? [here] : []), ...clusterHosts].join(', ') : here || defaultHosts.join(', ');
    setCsrHosts((prev) => prev || csrDefault);
  }, [loaded, status, defaultHosts, state?.current_host, state?.cluster]);

  const findingText = useCallback(
    (f: Finding): string => {
      let detail = f.detail ?? '';
      if ((f.code === 'expired' || f.code === 'not_yet_valid') && detail && !Number.isNaN(Date.parse(detail))) detail = formatDateTime(detail);
      const key = `tls.finding.${f.code}`;
      const text = t(key, { detail });
      return text === key ? `${f.code}${f.detail ? `: ${f.detail}` : ''}` : text;
    },
    [t, formatDateTime],
  );

  const flash = useCallback((id: string) => {
    setCopied(id);
    setTimeout(() => setCopied((cur) => (cur === id ? '' : cur)), 1500);
  }, []);

  const readFileInto = async (file: File | undefined, set: (s: string) => void) => {
    if (!file) return;
    if (file.size > MAX_PEM_BYTES) {
      setNotice({ tone: 'danger', text: t('tls.upload.tooLarge') });
      return;
    }
    set(await file.text());
    setReport(null);
  };

  const check = async () => {
    if (!certText.trim()) {
      setNotice({ tone: 'warn', text: t('tls.upload.needCertificate') });
      return;
    }
    setBusy('check');
    const r = await postJSON<Report>(`${BASE}/validate`, { certificate: certText, private_key: keyText, hosts: [] });
    setBusy('');
    if (r.ok && r.data) {
      setReport(r.data);
      setNotice(null);
    } else {
      setNotice({ tone: 'danger', text: errText(r.code, r.message) });
    }
  };

  const apply = async () => {
    setBusy('apply');
    const r = await postJSON<{ ok: boolean; info?: CertInfo; report?: Report; self_check?: SelfCheck; cluster?: ClusterResult }>(`${BASE}/apply`, { certificate: certText, private_key: keyText, hosts: [] });
    setBusy('');
    if (r.ok && r.data?.ok) {
      setKeyText('');
      setCertText('');
      setShowKey(false);
      setReport(null);
      const sc = r.data.self_check;
      const base = t('tls.upload.applied');
      const spread = r.data.cluster ? ` ${t('tls.cluster.spreads')}` : '';
      if (r.data.cluster && !r.data.cluster.stored) {
        // The cluster record could not be written: the other nodes will not get it and this node returns to the old cluster certificate.
        setNotice({ tone: 'warn', text: `${base} ${t('tls.cluster.notStored')}` });
      } else if (sc && !sc.skipped) {
        setNotice(sc.ok ? { tone: 'ok', text: `${base} ${t('tls.upload.appliedCheck')}${spread}` } : { tone: 'warn', text: `${base} ${t('tls.upload.appliedCheckFailed', { detail: sc.detail ?? '' })}` });
      } else {
        setNotice({ tone: 'ok', text: `${base}${spread}` });
      }
      await load();
      return;
    }
    if (r.status === 422 && r.data?.report) {
      setReport(r.data.report);
      setNotice({ tone: 'danger', text: t('tls.findings.notOk') });
      return;
    }
    setNotice({ tone: 'danger', text: errText(r.code, r.message) });
  };

  const rollback = async () => {
    setBusy('rollback');
    const r = await postJSON<{ ok: boolean; cluster?: ClusterResult }>(`${BASE}/rollback`, {});
    setBusy('');
    if (r.ok) {
      setNotice({ tone: 'ok', text: r.data?.cluster ? `${t('tls.previous.done')} ${t('tls.cluster.spreads')}` : t('tls.previous.done') });
      await load();
    } else {
      setNotice({ tone: 'danger', text: errText(r.code, r.message) });
    }
  };

  const regenerate = async (hostsText: string) => {
    setBusy('regen');
    const r = await postJSON<{ ok: boolean; cluster?: ClusterResult }>(`${BASE}/regenerate`, { hosts: splitHosts(hostsText) });
    setBusy('');
    if (r.ok) {
      setNotice({ tone: 'ok', text: r.data?.cluster ? `${t('tls.regen.done')} ${t('tls.cluster.spreads')}` : t('tls.regen.done') });
      await load();
    } else {
      setNotice({ tone: 'danger', text: errText(r.code, r.message) });
    }
  };

  const createCsr = async () => {
    setBusy('csr');
    const r = await postJSON<{ ok: boolean }>(`${BASE}/csr`, { common_name: csrCN.trim(), hosts: splitHosts(csrHosts), key_type: csrKeyType });
    setBusy('');
    if (r.ok) {
      setNotice({ tone: 'ok', text: t('tls.csr.created') });
      await load();
    } else {
      setNotice({ tone: 'danger', text: errText(r.code, r.message) });
    }
  };

  const discardCsr = async () => {
    setBusy('discard');
    const r = await call<{ ok: boolean }>(`${BASE}/csr`, { method: 'DELETE' });
    setBusy('');
    if (r.ok) {
      setNotice({ tone: 'ok', text: t('tls.csr.discarded') });
      await load();
    } else {
      setNotice({ tone: 'danger', text: errText(r.code, r.message) });
    }
  };

  // Every certificate change asks first; the dialog keeps the test ids the TLS smoke test relies on.
  const confirmIds = { dialog: 'tls-confirm', ok: 'tls-confirm-yes', cancel: 'tls-confirm-no' };
  const askApply = async () => {
    if (await ask({ title: t('tls.upload.confirmTitle'), body: t('tls.upload.confirmBody'), confirmLabel: t('tls.upload.confirmYes'), cancelLabel: t('tls.confirm.no'), tone: 'primary', startOnCancel: true, testIds: confirmIds })) void apply();
  };
  const askRollback = async () => {
    if (await ask({ title: t('tls.previous.confirmTitle'), body: t('tls.previous.confirmBody'), confirmLabel: t('tls.previous.confirmYes'), cancelLabel: t('tls.confirm.no'), tone: 'danger', testIds: confirmIds })) void rollback();
  };
  const askRegen = async () => {
    const body = (
      <>
        {t('tls.regen.body')}
        <code className="mt-2 block break-all rounded-md bg-surface-2 px-3 py-2 font-mono text-xs text-foreground">{splitHosts(regenHosts).join(', ') || '—'}</code>
      </>
    );
    if (await ask({ title: t('tls.regen.title'), body, confirmLabel: t('tls.regen.confirmYes'), cancelLabel: t('tls.confirm.no'), tone: 'primary', startOnCancel: true, testIds: confirmIds })) void regenerate(regenHosts);
  };
  const askDiscard = async () => {
    if (await ask({ title: t('tls.csr.discardTitle'), body: t('tls.csr.discardBody'), confirmLabel: t('tls.csr.discardYes'), cancelLabel: t('tls.confirm.no'), tone: 'danger', testIds: confirmIds })) void discardCsr();
  };

  const active = status?.active;
  const previous = status?.previous ?? null;
  const pending = status?.pending_csr ?? null;
  const manageable = !!state?.manageable && state.enabled !== false && !!status;
  const hostWarning = manageable && !!state?.current_host && state.current_host_covered === false;
  const days = active?.days_left ?? 0;
  const blocked = !!busy;
  const cluster = state?.cluster ?? null;
  const showTabs = manageable && (!!state?.product_ca || !!active);
  const view = active ? sub : 'current';
  const unavailableKey = state?.reason === 'token_mismatch' ? 'tokenMismatch' : state?.reason === 'gateway_unreachable' ? 'gatewayUnreachable' : 'notConfigured';
  const names = [...(active?.dns_names ?? []), ...(active?.ip_addresses ?? [])];

  return (
    <div className="p-5 space-y-4 w-full min-w-0" data-testid="tls-view" data-loaded={loaded ? 'true' : 'false'}>
      <Toolbar
        segmented={
          showTabs ? (
            <SegmentedFilter
              label={t('hubs.settings.tls')}
              value={view}
              onChange={setSub}
              testId="tls-subtabs"
              options={[
                { id: 'current', label: t('tls.sub.current'), testId: 'subtab-current' },
                { id: 'change', label: t('tls.sub.change'), testId: 'subtab-change', hidden: !active },
              ]}
            />
          ) : undefined
        }
        meta={<InfoHint text={`${t('tls.subtitle')} ${t('tls.audit')}`} guide="administration/https-certificate/" testId="tls-audit-hint" />}
        actions={
          <Button variant="outline" size="sm" leftIcon={<RefreshCw className="h-4 w-4" />} onClick={() => void load()} disabled={blocked} data-testid="tls-refresh">
            {t('tls.refresh')}
          </Button>
        }
      />

      {notice && (
        <Notice variant="strip" tone={notice.tone} role="alert" testId="tls-notice" className="max-w-5xl">
          <div className="flex items-start justify-between gap-3">
            <Notice tone={notice.tone}>{notice.text}</Notice>
            <button type="button" aria-label={t('tls.confirm.no')} onClick={() => setNotice(null)} className="shrink-0 text-muted hover:text-foreground">
              <X className="h-4 w-4" />
            </button>
          </div>
        </Notice>
      )}

      {!loaded && <TlsSkeleton />}

      {loaded && loadCode && (
        <Notice variant="strip" tone="danger" role="alert" testId="tls-load-error">
          <Notice tone="danger">{errText(loadCode)}</Notice>
        </Notice>
      )}

      {state && !state.manageable && (
        <Notice variant="strip" tone="warn" role="alert" testId="tls-unavailable" state={state.reason || ''} className="max-w-5xl">
          <div data-reason={state.reason || ''}>
            <Notice tone="warn"><span className="font-medium">{t(`tls.unavailable.${unavailableKey}`)}</span></Notice>
            <p className="pl-5 text-sm text-muted">{t(`tls.unavailable.${unavailableKey}Help`)}</p>
          </div>
        </Notice>
      )}

      {state && state.manageable && state.enabled === false && (
        <Notice variant="strip" tone="warn" role="alert" testId="tls-off" className="max-w-5xl">
          <Notice tone="warn"><span className="font-medium">{t('tls.unavailable.off')}</span></Notice>
          <p className="pl-5 text-sm text-muted">{t('tls.unavailable.offHelp')}</p>
        </Notice>
      )}

      {showTabs && view === 'current' && (
        <div className="space-y-4">
          {active && (
            <KpiRow className={cluster && !cluster.error ? 'grid-cols-2 lg:grid-cols-4' : 'grid-cols-3'} testId="tls-kpis">
              <div className="contents" data-testid="tls-days-left" data-days={days}>
                <Kpi
                  label={t('tls.active.daysLeftLabel')}
                  value={days < 0 ? Math.abs(days) : days}
                  sub={days < 0 ? t('tls.active.expiredDays', { days: Math.abs(days) }) : undefined}
                  tone={daysTone(days)}
                />
              </div>
              <Kpi label={t('tls.active.validUntil')} value={formatDateTime(active.not_after, DATE_ONLY)} />
              <Kpi label={t('tls.active.names')} value={names.length} />
              {cluster && !cluster.error && (
                <Kpi
                  label={t('tls.cluster.inSyncLabel')}
                  value={`${cluster.in_sync ?? 0} / ${cluster.total ?? (cluster.nodes ?? []).length}`}
                  tone={cluster.certificate && (cluster.total ?? 0) > 0 && cluster.in_sync === cluster.total ? 'success' : 'warning'}
                />
              )}
            </KpiRow>
          )}

          {active && (
            <Card testId="tls-active">
              <CardHeader
                title={t('tls.active.title')}
                info={active.self_signed ? t('tls.selfSignedHelp') : undefined}
                actions={
                  <>
                    <span data-testid="tls-source" data-source={active.source || ''}>
                      <StatusBadge
                        tone={active.source === 'custom' || active.source === 'cluster' ? 'info' : 'neutral'}
                        label={t(`tls.source.${active.source === 'custom' || active.source === 'installer' || active.source === 'cluster' ? active.source : 'self-signed'}`)}
                      />
                    </span>
                    <a href={`${BASE}/certificate`} download="qubesight-gui-certificate.pem" className={DOWNLOAD_CLS} data-testid="tls-download" title={t('tls.active.downloadHelp')}>
                      <Download className="h-3.5 w-3.5" /> {t('tls.active.download')}
                    </a>
                  </>
                }
              />
              <div className="space-y-4 p-4">
                {((status && !status.persistent) || days < 30 || hostWarning) && (
                  <Notice variant="strip" tone={days < 0 ? 'danger' : 'warn'} role="alert">
                    {status && !status.persistent && <Notice tone="warn" testId="tls-not-stored">{t('tls.active.notStored')}</Notice>}
                    {days < 0 && <Notice tone="danger" testId="tls-expired">{t('tls.active.expired')}</Notice>}
                    {days >= 0 && days < 30 && <Notice tone="warn" testId="tls-expiring">{t('tls.active.expiringSoon')}</Notice>}
                    {hostWarning && state?.current_host && (
                      <div className="space-y-2" data-testid="tls-host-warning">
                        <Notice tone="warn">
                          <span className="font-medium">{t('tls.host.notCovered', { host: state.current_host })}</span>
                          <InfoHint text={t('tls.host.notCoveredHelp')} className="ml-1.5" />
                        </Notice>
                        {active.source !== 'custom' && (
                          <Button variant="outline" size="sm" className="ml-5" disabled={blocked} onClick={() => void regenerate(defaultHosts.join(', '))} data-testid="tls-regen-for-host">
                            {t('tls.host.regenerateForHost')}
                          </Button>
                        )}
                      </div>
                    )}
                  </Notice>
                )}

                <MetaList
                  items={[
                    { label: t('tls.active.subject'), value: active.common_name || active.subject, testId: 'tls-subject' },
                    { label: t('tls.active.issuer'), value: `${active.issuer_common_name || active.issuer}${active.self_signed ? ` (${t('tls.active.selfSignedTag')})` : ''}`, testId: 'tls-issuer' },
                    { label: t('tls.active.validFrom'), value: formatDateTime(active.not_before) },
                    { label: t('tls.active.keyType'), value: active.key_type },
                    { label: t('tls.active.signature'), value: active.signature_algorithm },
                  ]}
                />
                <Labeled label={t('tls.active.fingerprint')} hint={t('tls.active.fingerprintHelp')}>
                  <span className="flex flex-wrap items-center gap-x-2">
                    <code className="min-w-0 break-all font-mono text-xs leading-5" data-testid="tls-fingerprint">{active.fingerprint_sha256}</code>
                    <button
                      type="button"
                      className="inline-flex shrink-0 items-center gap-1 rounded px-1 text-xs text-muted hover:text-foreground"
                      aria-label={t('tls.csr.copy')}
                      onClick={async () => {
                        if (await copyText(active.fingerprint_sha256)) flash('fp');
                      }}
                    >
                      <Copy className="h-3 w-3" /> {copied === 'fp' ? t('tls.csr.copied') : t('tls.csr.copy')}
                    </button>
                  </span>
                </Labeled>
                <div className="grid items-start gap-x-8 gap-y-4 lg:grid-cols-2">
                  <Labeled label={t('tls.active.names')}>
                    <span className="flex flex-wrap gap-1.5" data-testid="tls-names">
                      {names.map((n) => (
                        <span key={n} className="flex rounded border border-border bg-surface-2 px-1.5 font-mono text-xs leading-5 text-foreground">{n}</span>
                      ))}
                    </span>
                  </Labeled>
                  {(active.chain ?? []).length > 0 && (
                    <Labeled label={t('tls.active.chain')}>
                      <span className="block space-y-1.5" data-testid="tls-chain">
                        {(active.chain ?? []).map((c, i) => (
                          <div key={`${c.fingerprint_sha256}-${i}`} className="grid grid-cols-[auto_minmax(0,1fr)] items-start gap-x-2 text-xs">
                            <StatusBadge tone="neutral" dot={false} label={i === 0 ? t('tls.active.chainLeaf') : t('tls.active.chainCA')} />
                            <div className="min-w-0">
                              <code className="block break-all font-mono text-foreground">{c.subject}</code>
                              <code className="block break-all font-mono text-muted">← {c.issuer}</code>
                            </div>
                          </div>
                        ))}
                      </span>
                    </Labeled>
                  )}
                </div>
              </div>
            </Card>
          )}

          <div className="grid grid-cols-1 xl:grid-cols-2 gap-4 items-start">
            {(state?.product_ca || previous) && (
              <div className="space-y-4 min-w-0">
                {state?.product_ca && (
                  <Card testId="tls-root-ca">
                    <CardHeader
                      title={t('tls.rootca.title')}
                      info={t('tls.rootca.intro')}
                      guide="operations/certificates/"
                      actions={
                        <a href={state.product_ca.download} download="qubesight-root-ca.crt" className={DOWNLOAD_CLS} data-testid="tls-root-ca-download">
                          <Download className="h-3.5 w-3.5" /> {t('tls.rootca.download')}
                        </a>
                      }
                    />
                    <div className="space-y-3 p-4">
                      <MetaList
                        items={[
                          { label: t('tls.rootca.name'), value: state.product_ca.common_name, testId: 'tls-root-ca-name' },
                          {
                            label: t('tls.rootca.servedFrom'),
                            value: (
                              <StatusBadge
                                tone={state.product_ca.active_from_ca ? 'ok' : 'neutral'}
                                label={state.product_ca.active_from_ca ? t('tls.rootca.fromYes') : t('tls.rootca.fromNo')}
                                title={state.product_ca.active_from_ca ? t('tls.rootca.activeFrom') : t('tls.rootca.activeNotFrom')}
                              />
                            ),
                            hint: state.product_ca.active_from_ca ? undefined : t('tls.rootca.activeNotFrom'),
                          },
                        ]}
                      />
                      <Labeled label={t('tls.rootca.fingerprint')}>
                        <code className="break-all font-mono text-xs leading-5" data-testid="tls-root-ca-fp">{state.product_ca.fingerprint_sha256}</code>
                      </Labeled>
                      <InfoBox id="tls-root-trust" title={t('tls.rootca.howTitle')} defaultCollapsed testId="tls-root-ca-how">
                        <div className="space-y-2">
                          <SegmentedFilter
                            label={t('tls.rootca.howTitle')}
                            value={os}
                            onChange={(id) => setOs(id as (typeof OS_TABS)[number])}
                            options={OS_TABS.map((o) => ({ id: o, label: t(`tls.rootca.os.${o}`) }))}
                          />
                          <p>{t(OS_KEY[os])}</p>
                          <p>{t('tls.rootca.scope')}</p>
                        </div>
                      </InfoBox>
                    </div>
                  </Card>
                )}

                {active && previous && (
                  <Card testId="tls-previous">
                    <CardHeader
                      title={t('tls.previous.title')}
                      info={t('tls.previous.body')}
                      actions={
                        <Button variant="danger-outline" size="sm" leftIcon={<RotateCcw className="h-3.5 w-3.5" />} loading={busy === 'rollback'} disabled={blocked} onClick={() => void askRollback()} data-testid="tls-rollback">
                          {t('tls.previous.rollback')}
                        </Button>
                      }
                    />
                    <div className="p-4">
                      <MetaList
                        items={[
                          { label: t('tls.active.subject'), value: previous.common_name || previous.subject },
                          { label: t('tls.active.fingerprint'), value: <code className="font-mono text-xs">{shortFp(previous.fingerprint_sha256)}</code>, title: previous.fingerprint_sha256 },
                          { label: t('tls.active.validUntil'), value: previous.not_after ? formatDateTime(previous.not_after, DATE_ONLY) : '' },
                        ]}
                      />
                    </div>
                  </Card>
                )}
              </div>
            )}
            {active && cluster && (
              <div className="min-w-0">
                <ClusterSection cluster={cluster} activeFingerprint={active.fingerprint_sha256} t={t} formatDateTime={formatDateTime} />
              </div>
            )}
          </div>
        </div>
      )}

      {showTabs && view === 'change' && active && (
        <div className="space-y-4">
          <Card
            variant="setting"
            testId="tls-upload"
            heading={<>{t('tls.upload.title')}<InfoHint text={t('tls.upload.help')} guide="administration/https-certificate/" className="ml-1.5" testId="tls-upload-hint" /></>}
            footer={
              <>
                <Button
                  variant="ghost"
                  size="sm"
                  className="mr-auto"
                  disabled={blocked || (!certText && !keyText)}
                  onClick={() => {
                    setCertText('');
                    setKeyText('');
                    setReport(null);
                  }}
                >
                  {t('tls.upload.clear')}
                </Button>
                <Button variant="outline" size="sm" loading={busy === 'check'} disabled={blocked || !certText.trim()} onClick={() => void check()} data-testid="tls-check">
                  {t('tls.upload.check')}
                </Button>
                {/* A failed check keeps Activate off until the certificate or key changes (any edit clears the check result). */}
                <Button variant="primary" size="sm" leftIcon={<ShieldCheck className="h-4 w-4" />} loading={busy === 'apply'} disabled={blocked || !certText.trim() || (report !== null && !report.ok)} onClick={() => void askApply()} data-testid="tls-apply">
                  {t('tls.upload.apply')}
                </Button>
              </>
            }
          >
            <div className="grid gap-4 lg:grid-cols-2">
              <Field label={t('tls.upload.certificate')} required hint={t('tls.upload.certificateHelp')}>
                <textarea
                  id="tls-cert"
                  value={certText}
                  onChange={(e) => {
                    setCertText(e.target.value);
                    setReport(null);
                  }}
                  rows={7}
                  spellCheck={false}
                  autoComplete="off"
                  autoCapitalize="off"
                  placeholder={t('tls.upload.certificatePlaceholder')}
                  data-testid="tls-cert-input"
                  className={AREA_CLS}
                />
                <input ref={certFile} type="file" accept=".pem,.crt,.cer,.txt,text/plain" className="hidden" data-testid="tls-cert-file" onChange={(e) => { void readFileInto(e.target.files?.[0], setCertText); e.target.value = ''; }} />
                <Button variant="outline" size="sm" onClick={() => certFile.current?.click()} disabled={blocked}>{t('tls.upload.chooseFile')}</Button>
              </Field>

              <Field label={t('tls.upload.key')} hint={t('tls.upload.keyHelp')}>
                <textarea
                  id="tls-key"
                  value={keyText}
                  onChange={(e) => {
                    setKeyText(e.target.value);
                    setReport(null);
                  }}
                  rows={7}
                  spellCheck={false}
                  autoComplete="off"
                  autoCapitalize="off"
                  autoCorrect="off"
                  data-lpignore="true"
                  data-1p-ignore="true"
                  placeholder={t('tls.upload.keyPlaceholder')}
                  data-testid="tls-key-input"
                  className={`${AREA_CLS} ${showKey ? '' : '[-webkit-text-security:disc]'}`}
                />
                {pending && <Notice tone="info" size="xs" role="status" testId="tls-key-pending-hint">{t('tls.upload.keyPending')}</Notice>}
                <input ref={keyFile} type="file" accept=".pem,.key,.txt,text/plain" className="hidden" data-testid="tls-key-file" onChange={(e) => { void readFileInto(e.target.files?.[0], setKeyText); e.target.value = ''; }} />
                <div className="flex flex-wrap gap-2">
                  <Button variant="outline" size="sm" onClick={() => keyFile.current?.click()} disabled={blocked}>{t('tls.upload.chooseFile')}</Button>
                  <Button variant="ghost" size="sm" leftIcon={showKey ? <EyeOff className="h-4 w-4" /> : <Eye className="h-4 w-4" />} onClick={() => setShowKey((v) => !v)}>
                    {showKey ? t('tls.upload.hideKey') : t('tls.upload.showKey')}
                  </Button>
                </div>
              </Field>
            </div>
            {report && <FindingsList report={report} findingText={findingText} t={t} />}
          </Card>

          <div className="grid grid-cols-1 xl:grid-cols-2 gap-4 items-start">
            <Card
              variant="setting"
              testId="tls-csr"
              heading={<>{t('tls.csr.title')}<InfoHint text={cluster && !cluster.error ? `${t('tls.csr.help')} ${t('tls.cluster.csrHint')}` : t('tls.csr.help')} guide="administration/https-certificate/" className="ml-1.5" testId="tls-csr-cluster-hint" /></>}
              footer={
                pending ? (
                  <>
                    <Button
                      variant="outline"
                      size="sm"
                      leftIcon={<Copy className="h-3.5 w-3.5" />}
                      onClick={async () => {
                        if (await copyText(pending.csr_pem)) flash('csr');
                      }}
                    >
                      {copied === 'csr' ? t('tls.csr.copied') : t('tls.csr.copy')}
                    </Button>
                    <Button variant="outline" size="sm" leftIcon={<Download className="h-3.5 w-3.5" />} onClick={() => downloadText('qubesight.csr', pending.csr_pem)}>
                      {t('tls.csr.download')}
                    </Button>
                    <Button variant="danger-outline" size="sm" leftIcon={<Trash2 className="h-3.5 w-3.5" />} loading={busy === 'discard'} disabled={blocked} onClick={() => void askDiscard()} data-testid="tls-csr-discard">
                      {t('tls.csr.discard')}
                    </Button>
                  </>
                ) : (
                  <Button variant="outline" size="sm" loading={busy === 'csr'} disabled={blocked || splitHosts(csrHosts).length === 0} onClick={() => void createCsr()} data-testid="tls-csr-create">
                    {t('tls.csr.create')}
                  </Button>
                )
              }
            >
              {pending ? (
                <div className="space-y-3" data-testid="tls-csr-pending">
                  <div className="flex items-center gap-2">
                    <StatusBadge tone="running" label={t('tls.csr.pending')} />
                    <InfoHint text={t('tls.csr.pendingBody')} />
                  </div>
                  <MetaList
                    items={[
                      { label: t('tls.csr.createdAt'), value: formatDateTime(pending.created_at) },
                      { label: t('tls.csr.keyType'), value: pending.key_type },
                      { label: t('tls.csr.hosts'), value: <span className="whitespace-normal">{(pending.hosts ?? []).join(', ')}</span> },
                    ]}
                  />
                  <textarea readOnly rows={6} value={pending.csr_pem} aria-label={t('tls.csr.pending')} data-testid="tls-csr-pem" className={AREA_CLS} />
                </div>
              ) : (
                <div className="grid gap-4 md:grid-cols-2">
                  <Field label={t('tls.csr.commonName')} hint={t('tls.csr.commonNameHelp')}>
                    <input id="tls-csr-cn" value={csrCN} onChange={(e) => setCsrCN(e.target.value.slice(0, 64))} data-testid="tls-csr-cn" className="w-full h-8 rounded-md border border-border bg-background px-2.5 text-sm text-foreground" />
                  </Field>
                  <Field label={t('tls.csr.keyType')}>
                    <select id="tls-csr-keytype" value={csrKeyType} onChange={(e) => setCsrKeyType(e.target.value)} data-testid="tls-csr-keytype" className="w-full h-8 rounded-md border border-border bg-background px-2.5 text-sm text-foreground">
                      <option value="ecdsa-p256">{t('tls.csr.keyEcdsa')}</option>
                      <option value="rsa-2048">{t('tls.csr.keyRsa2048')}</option>
                      <option value="rsa-3072">{t('tls.csr.keyRsa3072')}</option>
                    </select>
                  </Field>
                  <Field label={t('tls.csr.hosts')} required hint={t('tls.csr.hostsHelp')} className="md:col-span-2">
                    <textarea id="tls-csr-hosts" rows={2} value={csrHosts} onChange={(e) => setCsrHosts(e.target.value)} spellCheck={false} data-testid="tls-csr-hosts" className={AREA_CLS} />
                  </Field>
                </div>
              )}
            </Card>

            <Card
              variant="setting"
              testId="tls-regen"
              heading={<>{t('tls.regen.title')}<InfoHint text={cluster && !cluster.error ? `${t('tls.regen.body')} ${t('tls.cluster.regenHint', { names: (cluster.hosts ?? []).join(', ') || '—' })}` : t('tls.regen.body')} className="ml-1.5" testId="tls-regen-cluster-hint" /></>}
              footer={
                <Button variant="outline" size="sm" leftIcon={<RotateCcw className="h-3.5 w-3.5" />} loading={busy === 'regen'} disabled={blocked} onClick={() => void askRegen()} data-testid="tls-regen-button">
                  {t('tls.regen.button')}
                </Button>
              }
            >
              <Field label={t('tls.regen.hosts')} hint={t('tls.regen.hostsHelp')}>
                <textarea id="tls-regen-hosts" rows={2} value={regenHosts} onChange={(e) => setRegenHosts(e.target.value)} spellCheck={false} data-testid="tls-regen-hosts" className={AREA_CLS} />
              </Field>
            </Card>
          </div>

          <InfoBox id="tls-recovery" title={t('tls.recovery.title')} defaultCollapsed testId="tls-recovery">
            <div className="space-y-2">
              <p>{t('tls.recovery.body')}</p>
              <CopyField value={t('tls.recovery.command')} label={t('tls.recovery.title')} testId="tls-recovery-command" />
              <p>{t('tls.recovery.body2')}</p>
              <p>{t('tls.recovery.hsts')}</p>
            </div>
          </InfoBox>
        </div>
      )}

      {confirmEl}
    </div>
  );
}

/** Label over value, like MetaList's inline layout, for values that wrap (chips, chains, fingerprints) and must not be cut. */
function Labeled({ label, hint, children }: { label: string; hint?: string; children: React.ReactNode }) {
  return (
    <div className="min-w-0">
      <div className="flex items-center gap-1 text-xs text-muted">
        {label}
        {hint && <InfoHint text={hint} />}
      </div>
      <div className="mt-1 text-sm text-foreground">{children}</div>
    </div>
  );
}

const LEVEL_ICON = {
  error: { icon: XCircle, cls: 'text-danger' },
  warning: { icon: AlertTriangle, cls: 'text-warning' },
  info: { icon: Info, cls: 'text-muted' },
} as const;

function FindingsList({ report, findingText, t }: { report: Report; findingText: (f: Finding) => string; t: TFn }) {
  const groups = groupFindings(report.findings);
  const rows: { level: 'error' | 'warning' | 'info'; title: string }[] = [
    { level: 'error', title: t('tls.findings.errors') },
    { level: 'warning', title: t('tls.findings.warnings') },
    { level: 'info', title: t('tls.findings.notes') },
  ];
  return (
    <div className="space-y-3 rounded-md border border-border p-3" data-testid="tls-findings" data-ok={report.ok ? 'true' : 'false'}>
      <Notice tone={report.ok ? 'ok' : 'danger'} role="status"><span className="font-medium">{report.ok ? t('tls.findings.ok') : t('tls.findings.notOk')}</span></Notice>
      {rows.map(({ level, title }) => {
        if (groups[level].length === 0) return null;
        const { icon: Icon, cls } = LEVEL_ICON[level];
        return (
          <div key={level} className="space-y-1" data-level={level}>
            <div className="text-xs font-medium text-muted">{title}</div>
            <ul className="space-y-1 text-sm">
              {groups[level].map((f, i) => (
                <li key={`${f.code}-${i}`} className="flex items-start gap-2" data-code={f.code}>
                  <Icon className={`h-4 w-4 mt-0.5 shrink-0 ${cls}`} aria-hidden="true" />
                  <span>{findingText(f)}</span>
                </li>
              ))}
            </ul>
          </div>
        );
      })}
    </div>
  );
}

/** Skeleton in the shape of the summary tiles and the certificate card, shown on the first load only. */
function TlsSkeleton() {
  return (
    <div className="space-y-4" data-testid="tls-skeleton">
      <div className="grid grid-cols-3 gap-3">
        {Array.from({ length: 3 }, (_, i) => <Skeleton key={i} className="h-20 w-full" />)}
      </div>
      <div className="rounded-lg border border-border bg-surface p-4 space-y-4">
        <Skeleton className="h-5 w-48" />
        <div className="grid gap-x-8 gap-y-4 sm:grid-cols-2">
          {Array.from({ length: 4 }, (_, i) => (
            <div key={i} className="space-y-2">
              <Skeleton className="h-2.5 w-24" />
              <Skeleton className="h-3.5 w-3/4" />
            </div>
          ))}
        </div>
        <SkeletonText lines={2} />
      </div>
    </div>
  );
}

const NODE_TONE: Record<string, BadgeTone> = {
  in_sync: 'ok',
  different: 'warn',
  error: 'danger',
  stale: 'warn',
  unknown: 'neutral',
  pending: 'neutral',
};

const NODE_STATES = new Set(['in_sync', 'different', 'error', 'stale', 'unknown', 'pending']);
const NODE_ERRORS = new Set([
  'gateway_unreachable', 'token_mismatch', 'tls_disabled', 'store_unavailable', 'awaiting_adoption', 'export_failed', 'adopt_failed', 'renew_failed', 'key_unreadable', 'install_failed',
]);
const CHANGE_REASONS = new Set(['adopt', 'apply', 'regenerate', 'rollback', 'renew']);

/** The cluster certificate and the fingerprint each node's gateway serves (HA cluster only). */
function ClusterSection({ cluster, activeFingerprint, t, formatDateTime }: { cluster: ClusterView; activeFingerprint: string; t: TFn; formatDateTime: FormatDateTime }) {
  if (cluster.error) {
    return (
      <Notice variant="strip" tone="warn" role="alert" testId="tls-cluster" state={cluster.error}>
        <Notice tone="warn">{t('tls.cluster.unavailable')}</Notice>
      </Notice>
    );
  }
  const nodes = cluster.nodes ?? [];
  const total = cluster.total ?? nodes.length;
  const inSync = cluster.in_sync ?? 0;
  const off = nodes.filter((n) => n.state !== 'in_sync');
  const cc = cluster.certificate;
  const uncovered = cluster.uncovered_hosts ?? [];
  const localPending = !!cc && cc.fingerprint_sha256 !== activeFingerprint;
  const columns: Column<ClusterNode>[] = [
    {
      key: 'node',
      header: t('tls.cluster.col.node'),
      render: (n) => (
        <span className="flex flex-wrap items-center gap-x-2 gap-y-1">
          <span className="font-medium">{n.name}</span>
          <span className="font-mono text-xs text-muted">{n.address}</span>
          {n.current && <StatusBadge tone="info" dot={false} label={t('tls.cluster.thisNode')} />}
        </span>
      ),
    },
    {
      key: 'state',
      header: t('tls.cluster.col.state'),
      render: (n) => {
        const st = NODE_STATES.has(n.state) ? n.state : 'unknown';
        return (
          <span className="block" data-node={n.name} data-state={st}>
            <StatusBadge tone={NODE_TONE[st] ?? 'neutral'} label={t(`tls.cluster.state.${st}`)} />
            {n.error && st !== 'in_sync' && <span className="mt-1 block text-xs text-muted">{NODE_ERRORS.has(n.error) ? t(`tls.cluster.nodeError.${n.error}`) : n.error}</span>}
          </span>
        );
      },
    },
    { key: 'fp', header: t('tls.cluster.col.fingerprint'), render: (n) => <code className="font-mono text-xs" title={n.fingerprint_sha256}>{shortFp(n.fingerprint_sha256)}</code> },
    { key: 'checked', header: t('tls.cluster.col.checked'), render: (n) => <span className="whitespace-nowrap text-xs text-muted">{n.checked_at ? formatDateTime(n.checked_at) : '—'}</span> },
  ];
  return (
    <Card testId="tls-cluster" data-in-sync={inSync} data-total={total}>
      <CardHeader
        title={t('tls.cluster.title')}
        info={`${t('tls.cluster.help')} ${t('tls.cluster.newNode')}`}
        actions={
          <span data-testid="tls-cluster-summary">
            <StatusBadge tone={cc && total > 0 && inSync === total ? 'ok' : 'warn'} label={t('tls.cluster.summary', { inSync, total })} />
          </span>
        }
      />
      <div className="space-y-3 p-4">
        {!cc ? (
          <Notice tone="info" role="status" testId="tls-cluster-pending">{t('tls.cluster.pending')}</Notice>
        ) : (
          <>
            {(off.length > 0 || uncovered.length > 0) && (
              <Notice variant="strip" tone="warn" role="alert">
                {off.length > 0 && <Notice tone="warn" testId="tls-cluster-different">{t('tls.cluster.different', { nodes: off.map((n) => n.name).join(', ') })}</Notice>}
                {uncovered.length > 0 && <Notice tone="warn" testId="tls-cluster-uncovered">{t('tls.cluster.uncovered', { names: uncovered.join(', ') })}</Notice>}
              </Notice>
            )}
            {localPending && <Notice tone="info" role="status" testId="tls-cluster-local-pending">{t('tls.cluster.localPending')}</Notice>}
            <MetaList
              testId="tls-cluster-cert"
              items={[
                { label: t('tls.cluster.certLabel'), value: cc.common_name || '—' },
                { label: t('tls.active.fingerprint'), value: <code className="font-mono text-xs">{shortFp(cc.fingerprint_sha256)}</code>, title: cc.fingerprint_sha256 },
                { label: t('tls.cluster.changedAt'), value: cc.set_at ? formatDateTime(cc.set_at) : '—' },
                { label: t('tls.cluster.changedBy'), value: cc.set_by === 'system' ? t('tls.cluster.system') : cc.set_by || '—' },
                { label: t('tls.cluster.change'), value: t(`tls.cluster.reason.${CHANGE_REASONS.has(cc.reason) ? cc.reason : 'apply'}`) },
              ]}
            />
          </>
        )}
        <DataTable columns={columns} rows={nodes} rowKey={(n) => n.name} testId="tls-cluster-nodes" dense />
      </div>
    </Card>
  );
}
