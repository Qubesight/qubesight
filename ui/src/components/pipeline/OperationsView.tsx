// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Platform diagnostics used by System and cluster: the component topology in pipeline order (Map tab on a single server) and the live
// logs of the services (Service logs tab).

import React, { useState, useEffect, useCallback } from 'react';
import { fetchWithRetry } from '@/lib/api';
import { getCached } from '@/lib/cache';
import { Card, CardHeader } from '@/components/ui/Card';
import { useI18n } from '@/i18n';
import { useAuth } from '@/lib/auth';
import { Download } from 'lucide-react';
import { Skeleton } from '@/components/ui/Skeleton';
import Button from '@/components/ui/Button';
import Notice from '@/components/ui/Notice';
import StatusBadge from '@/components/ui/StatusBadge';
import Switch from '@/components/ui/Switch';

interface NodeStatus {
  id: string;
  status: string;
  host?: string;
}

interface Topology {
  nodes: NodeStatus[];
}

// Live logs: the service list comes from the server (services installed on this node); stream states arrive as "notice" events with codes.
interface LogServiceInfo {
  name: string;
  replica?: string;
  running: boolean;
}

interface LogServicesResponse {
  services: LogServiceInfo[];
  status: string;
  node?: string;
  relayed: boolean;
}

interface LogNotice {
  code: string;
  service?: string;
  replica?: string;
  node?: string;
  relayed?: boolean;
  via?: string;
  reason?: string;
  n?: number;
  final?: boolean;
}

// Server status codes -> dictionary key (an unknown code falls back to the generic connection error).
const LOG_STATUS_KEYS: Record<string, string> = {
  no_updater: 'commandCenter.logNoUpdater',
  updater_unavailable: 'commandCenter.logUpdaterUnavailable',
  updater_outdated: 'commandCenter.logUpdaterOutdated',
  updater_rejected: 'commandCenter.logUpdaterRejected',
  docker_unavailable: 'commandCenter.logDockerUnavailable',
  relay_unreachable: 'commandCenter.logRelayUnreachable',
  not_deployed: 'commandCenter.logNotDeployed',
  not_running: 'commandCenter.logNotRunning',
  busy: 'commandCenter.logBusy',
  unknown_service: 'commandCenter.logUnknownService',
};

const STREAM_END_KEYS: Record<string, string> = {
  exited: 'commandCenter.logEndExited',
  max_duration: 'commandCenter.logEndLimit',
  max_bytes: 'commandCenter.logEndLimit',
  error: 'commandCenter.logEndError',
};

const TOPOLOGY_ORDER = [
  'database-clients',
  'vector',
  'redpanda',
  'control-plane',
  'ui',
  'worker',
  'restore-mysql',
  'clickhouse',
  'locked-store',
  'minio-s3',
] as const;

/** Topology of the platform components (/system/topology), refreshed every 5 s; components that are not installed are not listed. */
export function PlatformTopologyCard({ className = 'h-[420px]' }: { className?: string }) {
  const { t } = useI18n();
  // Hydration safety: the first render is deterministic; the warm cache is applied after mount.
  const [topology, setTopology] = useState<Topology>({ nodes: [] } as Topology);
  const [loading, setLoading] = useState(true);

  const fetchTopology = useCallback(async () => {
    try {
      // The 5 s poll must not read the 60 s client cache; bypassCache still refreshes it (for the warm view on the next open).
      const topRes = await fetchWithRetry<Topology>('/api/v1/system/topology', { bypassCache: true });
      if (topRes.ok && topRes.data) setTopology(topRes.data);
    } catch {
      // A failed poll keeps the last topology; the next poll tries again.
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    const cTop = getCached<Topology>('/api/v1/system/topology');
    if (cTop?.nodes?.length) { setTopology(cTop); setLoading(false); }
  }, []);

  useEffect(() => {
    fetchTopology();
    const interval = setInterval(() => {
      if (typeof document !== 'undefined' && document.hidden) return;
      fetchTopology();
    }, 5000);
    const onVis = () => {
      if (typeof document !== 'undefined' && !document.hidden) fetchTopology();
    };
    if (typeof document !== 'undefined') document.addEventListener('visibilitychange', onVis);
    return () => {
      clearInterval(interval);
      if (typeof document !== 'undefined') document.removeEventListener('visibilitychange', onVis);
    };
  }, [fetchTopology]);

  return (
    <Card className={`${className} flex flex-col`}>
      <CardHeader title={t('dashboard.topology')} />
      <div className="flex-1 overflow-auto custom-scrollbar p-3">
        {topology.nodes && topology.nodes.length > 0 ? (
          <div className="flex flex-col items-center gap-1" data-testid="platform-topology">
            {/* The server omits components that are not installed: connectors are drawn only between visible boxes. */}
            {TOPOLOGY_ORDER.flatMap((id) => topology.nodes.filter((n) => n.id === id)).map((node, index, visible) => (
              <React.Fragment key={node.id}>
                <TopologyNode node={node} />
                {index < visible.length - 1 && <div className="h-2 w-px bg-border/80" />}
              </React.Fragment>
            ))}
          </div>
        ) : loading ? (
          <div className="flex flex-col items-center gap-3 pt-1" role="status" aria-busy="true">
            <span className="sr-only">{t('common.loading')}</span>
            {Array.from({ length: 6 }, (_, i) => <Skeleton key={i} className="h-10 w-full max-w-xs" />)}
          </div>
        ) : (
          <p className="mt-8 text-center text-xs text-muted">{t('dashboard.waitingData')}</p>
        )}
      </div>
    </Card>
  );
}

/** Live logs of the services (SSE): services installed on this node, the stream of the chosen one and a readable state line. */
export function ServiceLogsCard({ className = 'h-[360px]' }: { className?: string }) {
  const { t } = useI18n();
  const [logs, setLogs] = useState<string[]>([]);
  const [activeService, setActiveService] = useState<string>('');
  const [logServices, setLogServices] = useState<LogServicesResponse | null>(null);
  const [logServicesError, setLogServicesError] = useState('');
  const [logNotice, setLogNotice] = useState<LogNotice | null>(null);
  const [showDebug, setShowDebug] = useState(false);
  // Support bundle: the latest logs of every service (masked) plus a manifest, downloaded as a zip for a support case. Admin only.
  const { user } = useAuth();
  const [bundleBusy, setBundleBusy] = useState(false);
  const [bundleMsg, setBundleMsg] = useState<{ tone: 'ok' | 'err'; text: string } | null>(null);
  const downloadBundle = async () => {
    setBundleBusy(true);
    setBundleMsg(null);
    try {
      const res = await fetch('/api/v1/system/logs/bundle', { cache: 'no-store' });
      if (!res.ok) {
        let detail = `HTTP ${res.status}`;
        try { const j = await res.json(); detail = j.detail || j.message || j.error || detail; } catch { /* neither a zip nor JSON */ }
        throw new Error(detail);
      }
      const blob = await res.blob();
      const cd = res.headers.get('Content-Disposition') || '';
      const name = /filename="([^"]+)"/.exec(cd)?.[1] || 'qubesight-support.zip';
      const href = URL.createObjectURL(blob);
      const a = document.createElement('a');
      a.href = href;
      a.download = name;
      document.body.appendChild(a);
      a.click();
      a.remove();
      setTimeout(() => URL.revokeObjectURL(href), 10000);
      setBundleMsg({ tone: 'ok', text: t('commandCenter.bundleDone', { name, size: (blob.size / 1024).toFixed(0) }) });
    } catch (e) {
      setBundleMsg({ tone: 'err', text: t('commandCenter.bundleFailed', { detail: e instanceof Error ? e.message : String(e) }) });
    } finally {
      setBundleBusy(false);
    }
  };

  // First the services installed on this node (or on the relayed source node), then the SSE stream of the chosen service.
  const fetchLogServices = useCallback(async () => {
    const res = await fetchWithRetry<LogServicesResponse>('/api/v1/system/logs/services', { useCache: false }, 1);
    if (res.ok && res.data && Array.isArray(res.data.services)) {
      const data = res.data;
      setLogServices(data);
      setLogServicesError('');
      setActiveService((cur) => {
        if (cur && data.services.some((s) => s.name === cur)) return cur;
        const first = data.services.find((s) => s.name === 'control-plane') ?? data.services.find((s) => s.running) ?? data.services[0];
        return first ? first.name : '';
      });
      return;
    }
    setLogServicesError(res.status === 403 ? t('commandCenter.logForbidden') : t('commandCenter.logConnError'));
  }, [t]);

  // The list is refreshed regularly (services installed or removed, the update service coming back); more often while it is incomplete.
  const logListHealthy = logServices?.status === 'ok' && !logServicesError;
  useEffect(() => {
    fetchLogServices();
    const interval = setInterval(() => {
      if (typeof document !== 'undefined' && document.hidden) return;
      fetchLogServices();
    }, logListHealthy ? 60000 : 15000);
    return () => clearInterval(interval);
  }, [fetchLogServices, logListHealthy]);

  useEffect(() => {
    setLogs([]);
    setLogNotice(null);
    if (!activeService) return;
    const evtSource = new EventSource(`/api/v1/system/logs?service=${encodeURIComponent(activeService)}`);
    let final = false;
    // On every connection the server sends the last lines (tail) again. The first line after a reconnect replaces the buffer, so real
    // repeated lines are kept and the re-sent tail is not doubled.
    let reconnected = false;

    evtSource.onmessage = (event) => {
      if (reconnected) {
        reconnected = false;
        setLogs([event.data]);
        return;
      }
      setLogs((prev) => [...prev.slice(-100), event.data]);
    };

    evtSource.addEventListener('notice', (event) => {
      let notice: LogNotice;
      try {
        notice = JSON.parse((event as MessageEvent).data) as LogNotice;
      } catch {
        return;
      }
      if (notice.code === 'dropped') {
        setLogs((prev) => [...prev.slice(-100), t('commandCenter.logDropped', { n: notice.n ?? 0 })]);
        return;
      }
      setLogNotice(notice);
      if (notice.final) {
        // Retrying would not change the result (service not installed, update service missing or too old): close the stream.
        final = true;
        evtSource.close();
      }
    });

    evtSource.onerror = () => {
      if (final) return;
      reconnected = true;
      setLogs((prev) => prev.length > 0 ? prev : [t('commandCenter.logConnError')]);
    };

    return () => {
      evtSource.close();
    };
  }, [activeService, t]);

  // State line of the stream: which replica is followed and why nothing flows (a translated state, not a raw error).
  const logNoticeText = (n: LogNotice | null): { text: string; tone: 'info' | 'warn' } | null => {
    if (!n) return null;
    if (n.code === 'streaming') {
      if (n.via === 'worker') return { text: t('commandCenter.logViaWorker'), tone: 'info' };
      if (n.via === 'mysql') return { text: t('commandCenter.logViaMySQL'), tone: 'info' };
      return n.replica ? { text: t('commandCenter.logFollowing', { replica: n.replica }), tone: 'info' } : null;
    }
    if (n.code === 'stream_end') {
      return { text: t(STREAM_END_KEYS[n.reason ?? ''] ?? 'commandCenter.logEndError'), tone: n.reason === 'exited' || n.reason === 'error' ? 'warn' : 'info' };
    }
    return { text: t(LOG_STATUS_KEYS[n.code] ?? 'commandCenter.logConnError', { service: n.service ?? activeService }), tone: 'warn' };
  };
  const streamNotice = logNoticeText(logNotice);
  const relayedFrom = logServices?.relayed ? (logServices.node || t('commandCenter.logSourceNode')) : '';
  const listStatus = logServices && logServices.status !== 'ok' ? logServices.status : '';

  const filteredLogs = logs.filter(l => {
    if (showDebug) return true;
    const lower = l.toLowerCase();
    if (lower.includes('level=debug') || lower.includes('debug=true') || lower.includes('level=trace')) return false;
    if (lower.startsWith('debug') || lower.startsWith('trace') || lower.includes(' debug ') || lower.includes(' trace ') || lower.includes('[debug]') || lower.includes('[trace]')) return false;
    return true;
  });
  // Consecutive identical lines are shown once with a repeat count, so a looping message does not push everything else out of view.
  const groups = filteredLogs.reduce<{ line: string; n: number }[]>((acc, l) => {
    const last = acc[acc.length - 1];
    if (last && last.line === l) last.n++;
    else acc.push({ line: l, n: 1 });
    return acc;
  }, []);

  return (
    <Card className={`${className} flex flex-col`} testId="service-logs">
      <CardHeader
        title={t('dashboard.liveLogs')}
        actions={
          <div className="flex flex-wrap items-center justify-end gap-3">
            {logServices && logServices.services.length > 0 && (
              <select
                value={activeService}
                onChange={(e) => setActiveService(e.target.value)}
                aria-label={t('commandCenter.logServiceLabel')}
                data-testid="service-logs-service"
                className="h-8 cursor-pointer rounded-md border border-border-strong bg-background px-2 text-sm text-foreground focus:outline-none focus:ring-2 focus:ring-primary/50"
              >
                {logServices.services.map((s) => (
                  <option key={s.name} value={s.name}>
                    {s.running ? s.name : t('commandCenter.logServiceStopped', { service: s.name })}
                  </option>
                ))}
              </select>
            )}
            <Switch checked={showDebug} onChange={setShowDebug} label={t('dashboard.debug')} showLabel testId="service-logs-debug" />
            {user?.role === 'admin' && (
              <Button size="sm" onClick={downloadBundle} loading={bundleBusy} title={t('commandCenter.bundleTitle')} data-testid="support-bundle" icon={<Download className="h-3.5 w-3.5" />}>
                {bundleBusy ? t('commandCenter.bundleBusy') : t('commandCenter.bundle')}
              </Button>
            )}
          </div>
        }
      />
      {(bundleMsg || relayedFrom || listStatus || streamNotice) && (
        <div className="space-y-0.5 border-t border-border px-3 py-1.5">
          {bundleMsg && <Notice role="status" tone={bundleMsg.tone === 'ok' ? 'ok' : 'danger'} size="xs" testId="support-bundle-msg">{bundleMsg.text}</Notice>}
          {relayedFrom && <Notice tone="warn" size="xs">{t('commandCenter.logRelayed', { node: relayedFrom })}</Notice>}
          {listStatus && <Notice tone="warn" size="xs">{t(LOG_STATUS_KEYS[listStatus] ?? 'commandCenter.logConnError', { service: '' })}</Notice>}
          {streamNotice && <Notice tone={streamNotice.tone === 'warn' ? 'warn' : 'neutral'} size="xs" testId="service-logs-state">{streamNotice.text}</Notice>}
        </div>
      )}
      <div className="custom-scrollbar flex-1 overflow-y-auto border-t border-border bg-background p-3 font-mono text-xs leading-relaxed text-foreground">
        {logServicesError && <span className="text-muted">{logServicesError}</span>}
        {!logServicesError && logServices && logServices.services.length === 0 && (
          <span className="text-muted">{t('commandCenter.logNoServices')}</span>
        )}
        {!logServicesError && (activeService || !logServices) && logs.length === 0 && !(logNotice && logNotice.code !== 'streaming') && (
          logNotice?.code === 'streaming' ? (
            <div data-testid="logs-waiting" data-empty-state className="space-y-1 font-sans text-sm">
              <p className="text-foreground">{t('commandCenter.logWaiting', { service: activeService })}</p>
              <p className="text-muted">{t('commandCenter.logWaitingHint')}</p>
            </div>
          ) : (
            <div role="status" aria-busy="true" data-testid="logs-connecting" className="space-y-2.5 font-sans">
              <span className="sr-only">{t('dashboard.connecting')}</span>
              {[92, 78, 85, 60, 88, 70].map((w, i) => <div key={i} style={{ width: `${w}%` }}><Skeleton className="h-3" /></div>)}
              <p className="text-sm text-muted">{t('dashboard.connecting')}</p>
            </div>
          )
        )}
        {groups.length > 0 && (
          <table className="w-full" aria-label={t('commandCenter.logLinesLabel')} data-testid="service-log-lines">
            <tbody>
              {groups.map((g, i) => (
                <tr key={i} className="border-b border-border align-top last:border-0">
                  <td className="break-all py-1 pr-2">{g.line}</td>
                  <td className="w-12 py-1 text-right">{g.n > 1 && <StatusBadge tone="neutral" dot={false} label={`×${g.n}`} title={t('commandCenter.logRepeat', { n: g.n })} />}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>
    </Card>
  );
}

function TopologyNode({ node }: { node?: NodeStatus }) {
  const { t } = useI18n();
  if (!node) return null;
  const idle = node.status === 'idle';
  const isUp = node.status === 'online' || node.status === 'connected';
  return (
    <div className="flex w-full max-w-[320px] items-center justify-between gap-3 rounded-md border border-border bg-surface px-3 py-1.5" data-testid={`platform-topology-${node.id}`}>
      <div className="flex min-w-0 flex-col text-left">
        <span className="truncate text-xs font-semibold text-foreground">{node.id === 'locked-store' ? t('dashboard.nodeLockedStore') : node.id}</span>
        {node.host && <span className="font-mono text-xs text-muted">{node.host}</span>}
      </div>
      <StatusBadge tone={idle ? 'warn' : isUp ? 'ok' : 'danger'} label={idle ? t('dashboard.nodeIdle') : isUp ? t('dashboard.nodeOk') : t('dashboard.nodeErr')} />
    </div>
  );
}
