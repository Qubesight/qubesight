// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useState, useEffect, useMemo, useRef } from 'react';
import { apiErrorText } from '@/lib/apiError';
import { useModalFocus } from '@/components/ui/useModalFocus';
import {
  Plus,
  ShieldCheck,
  Terminal,
  Play,
  CheckCircle2,
  XCircle,
  Trash2,
  Layers,
  Check,
  ChevronDown,
  ArchiveRestore,
  Database,
  X,
  Zap,
  ArrowLeft,
  Sparkles,
  FolderOpen,
  ChevronUp,
  Radio,
  RadioTower,
  AlertTriangle,
} from 'lucide-react';
import { CubeLoader } from '@/components/ui/CubeLoader';
import { fetchWithRetry } from '@/lib/api';
import { sshHostKeyPrompt, sshHostKeyPromptOfResult, confirmSSHHostKey, withSSHHostKeyConfirm } from '@/lib/sshHostKey';
import { useConfirm } from '@/components/ui/ConfirmModal';
import { useCapabilities } from '@/lib/capabilities';
import { getCached, getCachedWithMeta, setCached } from '@/lib/cache';
import Button from '@/components/ui/Button';
import { Skeleton, SkeletonPanel, SkeletonPanelFrame, SkeletonRows } from '@/components/ui/Skeleton';
import { useI18n } from '@/i18n';
import { useAutoNotice } from '@/lib/useAutoNotice';
import { useConfigAccess } from '@/components/shell/useConfigAccess';
import IntegrationHealthTopology from '@/components/health/IntegrationHealthTopology';
import GuardiumSNMPMonitor, { type GuardiumSNMPDevice } from '@/components/health/GuardiumSNMPMonitor';
import BuffImportCard from './BuffImportCard';
import GuardiumSourcesPanel from './GuardiumSourcesPanel';
import GuardiumBestPractices from '@/components/health/GuardiumBestPractices';
import GuardiumHealthOverview from '@/components/health/GuardiumHealthOverview';
import { useSubTab } from '@/components/shell/SubTabs';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import Notice from '@/components/ui/Notice';
import MetaList from '@/components/ui/MetaList';
import EmptyState from '@/components/ui/EmptyState';
import { Modal } from '@/components/assurance/shared';
import InfoHint from '@/components/ui/InfoHint';
import { fmtBytes } from '@/lib/format';

interface DiscoveredPath {
  path: string;
  file_count: number;
  sample_files: string[];
}

interface BootstrapStep {
  step: string;
  status: string; // success | error | skipped | running
  description: string;
  command?: string;
  output?: string;
  detail?: string;
  duration_ms?: number;
  // English versions from the server (absent for unknown texts); `step` stays Turkish because it is the step's id.
  step_en?: string;
  description_en?: string;
  detail_en?: string;
}

interface IntegrationItem {
  name: string;
  cm_ip: string;
  cli_username: string;
  status: string;
  status_detail: string;
  client_id: string;
  has_api_token: boolean;
  api_token_masked?: string;
  api_token_type: string;
  api_status: string;
  api_status_detail: string;
  last_checked_at: string;
}

interface ArchiveEnvItem {
  env_id: string;
  name: string;
  source_type: string;
  archive_host: string;
  archive_port: number;
  ssh_user: string;
  archive_path: string;
  shared_secret_count: number;
  linked_cm: string;
  auto_restore_enabled: boolean;
  created_at: string;
}

interface DevicesCollector {
  host: string;
  ip: string;
  status: string;
  unit_type: string;
  version: string;
  last_health_at: string;
  log_volume: number;
  archive_files: number;
  archive_done: number;
  gims: { host: string; ip: string; status: string; unit_type: string; version: string; parent_collector_host?: string; last_health_at: string }[];
  staps: { host: string; collector_host: string; status: string; version: string; os_type: string; last_health_at: string }[];
}

interface DevicesCM {
  cm_ip: string;
  name: string;
  status: string;
  aggregators: { host: string; ip: string; status: string; unit_type: string; version: string; last_health_at: string }[];
  collectors: DevicesCollector[];
  archive_env?: {
    env_id: string;
    name: string;
    source_type: string;
    archive_host: string;
    auto_restore_enabled: boolean;
    auto_restore_hour: number;
  };
  unmatched_archive_devices: { device: string; files: number; done: number }[];
  gims: { host: string; ip: string; status: string; unit_type: string; version: string; parent_collector_host?: string; last_health_at: string }[];
  other_units: { host: string; ip: string; status: string; unit_type: string; version: string; last_health_at: string }[];
  unassigned_staps: { host: string; collector_host: string; status: string; version: string; os_type: string; last_health_at: string }[];
}

interface DevicesResponse {
  cms: DevicesCM[];
  unlinked_envs: { env_id: string; name: string; archive_host: string }[];
}

const DEVICE_HEALTH_CACHE_KEY = '/api/v1/guardium/devices';
const HEALTH_REFRESH_INTERVAL_MS = 10 * 60 * 1000;
const SNMP_REFRESH_INTERVAL_MS = 60 * 1000;

interface GuardiumHealthToggle {
  state: 'enabled' | 'disabled' | 'unknown';
  known: boolean;
  value: boolean;
}

interface GuardiumHealthCollector {
  cm_ip: string;
  collector_host: string;
  collector_ip?: string;
  status: string;
  log_records: GuardiumHealthToggle;
  inspect_data: GuardiumHealthToggle;
  error?: string;
  sample_status?: string;
  last_sample_at?: string;
}

interface GuardiumAlerterHealth {
  cm_ip: string;
  host?: string;
  ip?: string;
  unit_type?: string;
  settings_status?: number;
  settings?: unknown;
  snmp_status?: number;
  snmp?: unknown;
  smtp_status?: number;
  smtp?: unknown;
  runtime_status?: number;
  runtime?: unknown;
  status: string;
  error?: string;
}

interface GuardiumBufferUsageSample {
  collected_at: string;
  cm_ip: string;
  collector_host: string;
  status: string;
  error?: string;
  fields: Record<string, string>;
}

interface GuardiumHealthResponse {
  collectors: GuardiumHealthCollector[];
  managed_units: { cm_ip: string; host: string; ip: string; status: string; unit_type: string; version: string }[];
  alerters: GuardiumAlerterHealth[];
  buffer_usage_history: GuardiumBufferUsageSample[];
  collected_at: string;
  sample_interval_minutes: number;
}

interface GuardiumSNMPResponse {
  devices: GuardiumSNMPDevice[];
  history: GuardiumSNMPDevice[];
  sample_interval_minutes: number;
}

type GuardiumPageView = 'health' | 'integrations';

export default function GuardiumWorkspace({ view = 'health' }: { view?: GuardiumPageView }) {
  const { t, locale } = useI18n();
  const en = locale === 'en';
  const [ask, confirmEl] = useConfirm();
  // Adding, editing and deleting integrations and configuring an archive source need a configuration role (the server answers 403 to
  // analysts and DBAs); re-checking the connections stays open to everyone.
  const { canConfigure } = useConfigAccess();
  const { refresh: refreshCapabilities } = useCapabilities();
  const [integrations, setIntegrations] = useState<IntegrationItem[]>([]);
  const [archiveEnvs, setArchiveEnvs] = useState<ArchiveEnvItem[]>([]);
  const [isLoading, setIsLoading] = useState(true);
  const [selectedCM] = useState<string>('all');

  // Without a live Guardium integration this query is not made and the health section
  // is hidden. Data comes only from the worker's stored 10-minute samples.
  const [healthData, setHealthData] = useState<GuardiumHealthResponse | null>(null);
  const [snmpData, setSnmpData] = useState<GuardiumSNMPResponse | null>(null);
  const [healthLoading, setHealthLoading] = useState(false);
  // The top of the health view is a compact summary; topology, SNMP / Buff Usage charts and engine settings are in the sub-tabs.
  const [healthSub, setHealthSub] = useSubTab(['overview', 'telemetry', 'topology', 'checks'], 'overview');
  const [healthError, setHealthError] = useState('');
  const [engineAction, setEngineAction] = useState<{ cmIP: string; enable: boolean } | null>(null);
  const [cliPasswordPrompt, setCliPasswordPrompt] = useState<{ cmIP: string; enable: boolean; username: string } | null>(null);
  const [actionCliPassword, setActionCliPassword] = useState('');

  // Collector tree (/api/v1/guardium/devices)
  const [devices, setDevices] = useState<DevicesResponse | null>(null);

  const topologyDevices = useMemo(() => {
    if (!devices) return null;
    const configuredCMs = new Set(integrations.map((integration) => integration.cm_ip.trim().toLowerCase()));
    const liveUnits = healthData?.managed_units || [];
    return {
      ...devices,
      cms: devices.cms.filter((cm) => configuredCMs.has(cm.cm_ip.trim().toLowerCase())).map((cm) => {
        const knownHosts = new Set((cm.other_units || []).map((unit) => unit.host.toLowerCase()));
        const discovered = liveUnits
          .filter((unit) => unit.cm_ip === cm.cm_ip && !/collector|aggregator|gim/i.test(unit.unit_type))
          .filter((unit) => !knownHosts.has(unit.host.toLowerCase()))
          .map((unit) => ({ ...unit, last_health_at: healthData?.collected_at || '' }));
        return { ...cm, other_units: [...(cm.other_units || []), ...discovered] };
      }),
    };
  }, [devices, healthData, integrations]);

  // UI Modal / Form states
  const [isModalOpen, setIsModalOpen] = useState(false);
  const [isBootstrapping, setIsBootstrapping] = useState(false);

  // Form inputs
  const [name, setName] = useState('');
  const [cmIp, setCmIp] = useState('');
  const [cliUsername, setCliUsername] = useState('cli');
  const [cliPassword, setCliPassword] = useState('');
  const [adminUsername, setAdminUsername] = useState('admin');
  const [adminPassword, setAdminPassword] = useState('');

  // Hydration safety: the warm cache is applied after mount
  useEffect(() => {
    const s = getCached<any>('/api/v1/guardium/settings');
    if (s) {
      if (Array.isArray(s.integrations)) setIntegrations(s.integrations);
      else if (s.cm_ip && s.status !== 'not_configured') setIntegrations([s]);
    }
    const e = getCached<any>('/api/v1/guardium/restore/envs');
    if (e && Array.isArray(e.envs)) setArchiveEnvs(e.envs);
    const d = getCachedWithMeta<DevicesResponse>(DEVICE_HEALTH_CACHE_KEY, HEALTH_REFRESH_INTERVAL_MS);
    if (d.data) {
      setDevices(d.data);
      setIsLoading(false);
    }
    if (s) setIsLoading(false);
  }, []);

  // Optional archive environment (restore) definition
  const [archiveSource, setArchiveSource] = useState('ssh');
  const [archiveHost, setArchiveHost] = useState('');
  const [archivePort, setArchivePort] = useState(22);
  const [archiveUser, setArchiveUser] = useState('root');
  const [archivePassword, setArchivePassword] = useState('');
  const [archivePath, setArchivePath] = useState('');
  const [archivePaths, setArchivePaths] = useState<string[]>(['']);
  const [discoveredPaths, setDiscoveredPaths] = useState<DiscoveredPath[]>([]);
  const [discoveringPaths, setDiscoveringPaths] = useState(false);
  const [expandedSamples, setExpandedSamples] = useState<Record<string, boolean>>({});
  const [archiveShare, setArchiveShare] = useState('');
  const [archiveDomain, setArchiveDomain] = useState('');
  const [archiveSecrets, setArchiveSecrets] = useState<string[]>(['']);

  const filledPaths = () => archivePaths.map((p) => p.trim()).filter((p) => p !== '');

  // Archive connection test. If the server's SSH key is not confirmed yet (409) the fingerprint is asked; once confirmed the test repeats with it.
  const testArchiveConnection = () =>
    withSSHHostKeyConfirm(
      (fp?: string) =>
        fetchWithRetry('/api/v1/guardium/restore/envs/test', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          timeoutMs: 60_000,
          body: JSON.stringify({
            source_type: archiveSource,
            archive_host: archiveHost,
            archive_port: archivePort,
            ssh_user: archiveUser,
            ssh_password: archivePassword,
            archive_path: filledPaths()[0] || archivePath,
            archive_paths: filledPaths().length > 0 ? filledPaths() : (archivePath ? [archivePath] : []),
            smb_share: archiveShare,
            smb_domain: archiveDomain,
            host_key_fingerprint: fp,
          }),
        }),
      sshHostKeyPromptOfResult,
      t,
      ask,
      archiveHost
    );

  const discoverArchivePaths = async () => {
    setDiscoveringPaths(true);
    setDiscoveredPaths([]);
    setGlobalError('');
    try {
      // If the archive server's SSH key is not confirmed yet (409) the fingerprint is asked; once confirmed the request repeats.
      const { res, data } = await withSSHHostKeyConfirm(
        async (fp?: string) => {
          const r = await fetch('/api/v1/guardium/restore/paths/discover', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({
              source_type: archiveSource,
              archive_host: archiveHost,
              archive_port: archivePort,
              ssh_user: archiveUser,
              ssh_password: archivePassword,
              host_key_fingerprint: fp,
            }),
          });
          return { res: r, data: await r.json().catch(() => ({} as Record<string, any>)) };
        },
        (x) => (x.res.status === 409 ? sshHostKeyPrompt(x.data) : null),
        t,
        ask,
        archiveHost
      );
      if (!res.ok) throw new Error(data.error || data.detail || t('guardWs.discoverFail'));
      const found: DiscoveredPath[] = data.paths || [];
      setDiscoveredPaths(found);
      if (found.length === 0) {
        setGlobalError(t('restore.noPathsDiscovered'));
      }
    } catch (e: unknown) {
      setGlobalError(e instanceof Error ? e.message : t('guardWs.discoverError'));
    } finally {
      setDiscoveringPaths(false);
    }
  };

  const addDiscoveredPath = (p: string) => {
    setArchivePaths((prev) => {
      const existing = prev.map((x) => x.trim()).filter((x) => x !== '');
      if (existing.includes(p)) return prev;
      const next = existing.length === 0 ? [p] : [...existing, p];
      setArchivePath(next[0] || '');
      return next;
    });
  };

  // Add wizard: 1 = source, 2 = data type, 3 = form
  const [wizStep, setWizStep] = useState(1);
  const [wizMode, setWizMode] = useState<'' | 'live' | 'archive' | 'both'>('');

  // Execution terminal output
  const [bootstrapSteps, setBootstrapSteps] = useState<BootstrapStep[]>([]);
  const [globalError, setGlobalError] = useState('');

  // Dashboard Metrics & Tables
  const [dashboardData, setDashboardData] = useState<any>(null);
  const [isLoadingDashboard, setIsLoadingDashboard] = useState(false);
  // A new notice cancels the old one's close timer (useAutoNotice); notices without a timeout are closed by hand.
  const [importNotice, setImportNotice] = useAutoNotice<{ type: 'success' | 'error'; text: string; detail?: string }>();

  const fetchIntegrationsAndDashboard = async (filterCM?: string, bypassCache = false) => {
    setIsLoading(true);
    const cmParam = filterCM !== undefined ? filterCM : selectedCM;
    const dashUrl = cmParam && cmParam !== 'all'
      ? `/api/v1/guardium/dashboard?cm_ip=${encodeURIComponent(cmParam)}`
      : '/api/v1/guardium/dashboard';

    try {
      const [settingsRes, dashRes, envsRes] = await Promise.all([
        fetchWithRetry('/api/v1/guardium/settings', { bypassCache: true }),
        fetchWithRetry(dashUrl, { bypassCache }),
        fetchWithRetry('/api/v1/guardium/restore/envs', { bypassCache: true }),
      ]);

      const settingsResp = settingsRes.data;
      const dashResp = dashRes.data;
      const envsResp = envsRes.data;

      if (settingsResp && Array.isArray(settingsResp.integrations)) {
        setIntegrations(settingsResp.integrations);
      } else if (settingsResp && settingsResp.cm_ip && settingsResp.status !== 'not_configured') {
        setIntegrations([settingsResp]);
      } else {
        setIntegrations([]);
      }

      if (envsResp && Array.isArray(envsResp.envs)) {
        setArchiveEnvs(envsResp.envs);
      } else {
        setArchiveEnvs([]);
      }

      if (dashResp) {
        setDashboardData(dashResp);
      }
    } catch (err) {
      console.error(err);
    } finally {
      setIsLoading(false);
    }
  };

  const connectedCMs = integrations
    .filter((item) => item.status === 'connected')
    .map((item) => item.cm_ip)
    .sort()
    .join(',');

  const fetchGuardiumHealth = async (bypassCache = false) => {
    if (!connectedCMs) {
      setHealthData(null);
      setHealthError('');
      return;
    }
    setHealthLoading(true);
    try {
      const result = await fetchWithRetry<GuardiumHealthResponse>(`/api/v1/guardium/health?history_limit=720${bypassCache ? '&refresh=1' : ''}`, {
        bypassCache,
        cacheTtlMs: 45_000,
      });
      if (!result.ok || !result.data) {
        setHealthError(result.error || t('guardWs.healthFetchFail'));
        return;
      }
      setHealthData(result.data);
      setHealthError(result.error || '');
    } finally {
      setHealthLoading(false);
    }
  };

  const fetchGuardiumSNMP = async (bypassCache = false) => {
    if (!connectedCMs) {
      setSnmpData(null);
      return;
    }
    const result = await fetchWithRetry<GuardiumSNMPResponse>('/api/v1/guardium/health/snmp', {
      bypassCache,
      cacheTtlMs: SNMP_REFRESH_INTERVAL_MS,
    });
    if (result.ok && result.data) setSnmpData(result.data);
  };

  const applyEngineConfig = async (cmIP: string, enable: boolean, cliPassword = '') => {
    setEngineAction({ cmIP, enable });
    try {
      const result = await fetchWithRetry<any>('/api/v1/guardium/health/engine-config', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ cm_ip: cmIP, enable, ...(cliPassword ? { cli_password: cliPassword } : {}) }),
        timeoutMs: 9 * 60 * 1000,
        maxRetries: 0,
      });
      if (!result.ok) {
        let errorData: any = null;
        try { errorData = JSON.parse(result.error || '{}'); } catch { /* a non-JSON error is shown below */ }
        if (result.status === 409 && errorData?.requires_cli_password) {
          const item = integrations.find((integration) => integration.cm_ip === cmIP);
          setCliPasswordPrompt({ cmIP, enable, username: errorData.cli_username || item?.cli_username || 'cli' });
          setActionCliPassword('');
          return;
        }
        throw new Error(errorData?.error || result.error || t('guardWs.engineApplyFail'));
      }
      const failed = Array.isArray(result.data?.results)
        ? result.data.results.filter((item: any) => item.status !== 'updated_and_restarted').length
        : 0;
      setImportNotice({
        type: failed > 0 ? 'error' : 'success',
        text: failed > 0
          ? t('guardWs.engineApplyPartial', { n: failed })
          : t('guardWs.engineApplyOk'),
        detail: cmIP,
      });
      setCliPasswordPrompt(null);
      setActionCliPassword('');
      await fetchGuardiumHealth(true);
    } catch (error: any) {
      setImportNotice({ type: 'error', text: error?.message || t('guardWs.engineApplyFail'), detail: cmIP });
    } finally {
      setEngineAction(null);
    }
  };

  const fetchDevices = async (force = false) => {
    try {
      const cached = getCachedWithMeta<DevicesResponse>(DEVICE_HEALTH_CACHE_KEY, HEALTH_REFRESH_INTERVAL_MS);
      if (cached.data) {
        setDevices(cached.data);
      }
      if (!force && cached.data && !cached.isStale) return;
      const res = await fetch(DEVICE_HEALTH_CACHE_KEY, { cache: 'no-store' });
      if (!res.ok) return;
      const data: DevicesResponse = await res.json();
      setCached(DEVICE_HEALTH_CACHE_KEY, data, HEALTH_REFRESH_INTERVAL_MS);
      setDevices(data);
    } catch {
      /* silent: the tree is an optional view */
    }
  };

  useEffect(() => {
    fetchIntegrationsAndDashboard();
    fetchDevices();
    const dashboardInterval = setInterval(fetchIntegrationsAndDashboard, 25_000);
    const deviceInterval = setInterval(() => fetchDevices(), view === 'health' ? HEALTH_REFRESH_INTERVAL_MS : 25_000);
    return () => {
      clearInterval(dashboardInterval);
      clearInterval(deviceInterval);
    };
  }, [selectedCM, view]);

  useEffect(() => {
    if (view !== 'health' || !connectedCMs) {
      setHealthData(null);
      setHealthError('');
      return;
    }
    fetchGuardiumHealth();
    const interval = setInterval(() => fetchGuardiumHealth(), HEALTH_REFRESH_INTERVAL_MS);
    return () => clearInterval(interval);
    // connectedCMs changes only when the live integration set changes.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [view, connectedCMs]);

  useEffect(() => {
    if (view !== 'health' || !connectedCMs) {
      setSnmpData(null);
      return;
    }
    void fetchGuardiumSNMP(true);
    const interval = setInterval(() => { void fetchGuardiumSNMP(true); }, SNMP_REFRESH_INTERVAL_MS);
    return () => clearInterval(interval);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [view, connectedCMs]);

  const resetArchiveForm = () => {
    setArchiveSource('ssh');
    setArchiveHost('');
    setArchivePort(22);
    setArchiveUser('root');
    setArchivePassword('');
    setArchivePath('');
    setArchivePaths(['']);
    setDiscoveredPaths([]);
    setExpandedSamples({});
    setArchiveShare('');
    setArchiveDomain('');
    setArchiveSecrets(['']);
  };

  const filledSecrets = () => archiveSecrets.filter((s) => s.trim() !== '');

  // Archive field validation, called in the 'archive' and 'both' modes.
  const validateArchiveFields = (): string | null => {
    const paths = filledPaths();
    if (paths.length === 0 && !archivePath.trim()) return t('restore.nameRequired');
    if (archiveSource !== 'local' && !archiveHost) return t('restore.hostRequired');
    if (archiveSource !== 'local' && !archivePassword) return t('restore.passRequired');
    if (archiveSource === 'smb' && !archiveShare) return t('restore.shareRequired');
    return null;
  };

  // After the integration connects, save and scan the optional archive environment.
  // This step never blocks the integration; on error it is marked "skipped".
  const handleArchiveSetup = async (integrationName: string) => {
    const stepName = t('guardium.archiveSection');
    const setStep = (status: string, description: string, detail?: string) => {
      setBootstrapSteps((prev) => {
        const idx = prev.findIndex((s) => s.step === stepName);
        const row: BootstrapStep = { step: stepName, status, description, detail };
        if (idx >= 0) {
          const updated = [...prev];
          updated[idx] = row;
          return updated;
        }
        return [...prev, row];
      });
    };

    setStep('running', t('guardium.savingEnv'));
    try {
      const envRes = await fetchWithRetry<any>('/api/v1/guardium/restore/envs', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        timeoutMs: 30_000,
        body: JSON.stringify({
          name: (integrationName || `CM-${cmIp}`) + t('guardWs.archiveEnvSuffix'),
          linked_cm: cmIp,
          source_type: archiveSource,
          archive_host: archiveHost,
          archive_port: archivePort,
          ssh_user: archiveUser,
          ssh_password: archivePassword,
          archive_path: filledPaths()[0] || archivePath,
          archive_paths: filledPaths().length > 0 ? filledPaths() : (archivePath ? [archivePath] : []),
          shared_secret: filledSecrets()[0] || '',
          shared_secrets: filledSecrets(),
          smb_share: archiveShare,
          smb_domain: archiveDomain,
        }),
      });
      if (!envRes.ok) throw new Error(envRes.error || t('i18nExtra.workspace.envSaveFailed'));
      const envData = envRes.data || {};
      const envId = envData.env_id as string;
      await refreshCapabilities();

      const testRes = await testArchiveConnection();
      if (!testRes.ok) {
        throw new Error(testRes.error || t('i18nExtra.workspace.connTestFailed'));
      }

      setStep('running', t('guardium.scanningArchives'));
      const scanRes = await fetchWithRetry<any>('/api/v1/guardium/restore/scan', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        timeoutMs: 170_000,
        body: JSON.stringify({ env_id: envId, skip_verify: true, force: true }),
      });
      if (!scanRes.ok) throw new Error(apiErrorText(scanRes.error) || t('i18nExtra.workspace.scanFailed'));
      const scanData = scanRes.data || {};
      setStep(
        'success',
        t('guardium.scanDone', { n: scanData.total_files, size: fmtBytes(scanData.total_bytes || 0) }),
        t('guardium.scanDoneHint')
      );
    } catch (err: any) {
      setStep('skipped', t('guardium.archiveStepFailed'), err?.message);
      throw err;
    }
  };

  // "Archive only" mode: no CM / bootstrap - save the environment, test the connection,
  // scan (the shared secret check is skipped on first setup so files list quickly), set the operating mode to archive.
  const handleArchiveOnlySetup = async () => {
    const verr = validateArchiveFields();
    if (verr) {
      setGlobalError(verr);
      return;
    }
    setGlobalError('');
    setIsBootstrapping(true);
    setBootstrapSteps([]);
    const mkStep = (status: string, description: string, detail?: string): BootstrapStep => ({ step: description, status, description, detail });
    try {
      setBootstrapSteps((p) => [...p, mkStep('running', t('guardium.wizStepEnv'))]);
      const envRes = await fetchWithRetry<any>('/api/v1/guardium/restore/envs', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        timeoutMs: 30_000,
        body: JSON.stringify({
          name: name || (archiveSource === 'local' ? t('guardWs.localArchiveName') : t('guardWs.archiveHostNamed', { host: archiveHost })),
          source_type: archiveSource,
          archive_host: archiveHost,
          archive_port: archivePort,
          ssh_user: archiveUser,
          ssh_password: archivePassword,
          archive_path: filledPaths()[0] || archivePath,
          archive_paths: filledPaths().length > 0 ? filledPaths() : (archivePath ? [archivePath] : []),
          shared_secret: filledSecrets()[0] || '',
          shared_secrets: filledSecrets(),
          smb_share: archiveShare,
          smb_domain: archiveDomain,
        }),
      });
      if (!envRes.ok) throw new Error(envRes.error || t('restore.saveFail'));
      const envData = envRes.data || {};
      const envId = envData.env_id as string;
      await refreshCapabilities();
      setBootstrapSteps((p) => p.map((s, i) => (i === 0 ? { ...s, status: 'success' } : s)).concat(mkStep('running', t('guardium.wizStepTest'))));

      const testRes = await testArchiveConnection();
      if (!testRes.ok) {
        throw new Error(testRes.error || t('restore.connectionFail'));
      }
      setBootstrapSteps((p) => p.map((s, i) => (i === p.length - 1 ? { ...s, status: 'success' } : s)).concat(mkStep('running', t('guardium.wizStepScan'))));

      const scanRes = await fetchWithRetry<any>('/api/v1/guardium/restore/scan', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        timeoutMs: 170_000,
        body: JSON.stringify({ env_id: envId, skip_verify: true, force: true }),
      });
      if (!scanRes.ok) throw new Error(apiErrorText(scanRes.error) || t('restore.scanFail'));
      const scanData = scanRes.data || {};
      setBootstrapSteps((p) => p.map((s, i) => (i === p.length - 1 ? { ...s, status: 'success' } : s)));

      setBootstrapSteps((p) => p.map((s, i) => (i === p.length - 1 ? { ...s, status: 'success' } : s)));
      setImportNotice({ type: 'success', text: t('guardium.wizDone'), detail: t('guardWs.wizDoneDetail', { n: scanData.total_files }) }, 8000);

      setTimeout(() => {
        setIsModalOpen(false);
        setName('');
        resetArchiveForm();
        setBootstrapSteps([]);
        setWizStep(1);
        setWizMode('');
        fetchIntegrationsAndDashboard();
        fetchDevices();
      }, 1500);
    } catch (err: any) {
      const msg = err?.message || t('guardium.unknownError');
      setBootstrapSteps((p) => p.map((s) => (s.status === 'running' ? { ...s, status: 'error', detail: msg } : s)));
      setGlobalError(msg);
      setIsBootstrapping(false);
    }
  };

  // hostKeyFingerprint: the fingerprint the admin confirmed when the CM's SSH key asked for confirmation (the request repeats with it).
  const handleExecuteBootstrap = async (e?: React.FormEvent, hostKeyFingerprint?: string): Promise<void> => {
    e?.preventDefault();
    if (!cmIp || !cliPassword || !adminPassword) {
      setGlobalError(t('guardium.fieldRequired'));
      return;
    }
    if (wizMode === 'both') {
      const verr = validateArchiveFields();
      if (verr) {
        setGlobalError(verr);
        return;
      }
    }

    setGlobalError('');
    setIsBootstrapping(true);
    setBootstrapSteps([]);

    try {
      const response = await fetch('/api/v1/guardium/bootstrap', {
        method: 'POST',
        credentials: 'same-origin',
        headers: { 'Content-Type': 'application/json' }, // installCsrfFetch adds the CSRF header
        body: JSON.stringify({
          name: name || `CM-${cmIp}`,
          cm_ip: cmIp,
          cli_username: cliUsername || 'cli',
          cli_password: cliPassword,
          admin_username: adminUsername || 'admin',
          admin_password: adminPassword,
          host_key_fingerprint: hostKeyFingerprint,
        }),
      });

      if (!response.body) {
        throw new Error(t('guardWs.streamStartFail'));
      }

      const reader = response.body.getReader();
      const decoder = new TextDecoder('utf-8');
      let buffer = '';
      let acceptedHostKey = '';

      while (true) {
        const { value, done } = await reader.read();
        if (done) break;

        buffer += decoder.decode(value, { stream: true });
        const lines = buffer.split('\n');
        buffer = lines.pop() || '';

        for (const line of lines) {
          if (!line.trim()) continue;
          try {
            const data = JSON.parse(line);
            if (data.step) {
              setBootstrapSteps((prev) => {
                const existingIndex = prev.findIndex((s) => s.step === data.step);
                if (existingIndex >= 0) {
                  const updated = [...prev];
                  updated[existingIndex] = data;
                  return updated;
                }
                return [...prev, data];
              });
            } else if (data.status && sshHostKeyPrompt(data) && !hostKeyFingerprint) {
              // The CM's SSH key awaits confirmation (no password was sent): the fingerprint is shown and setup repeats once confirmed.
              const hk = sshHostKeyPrompt(data)!;
              if (await confirmSSHHostKey(hk, t, ask, `${cmIp}:22`)) {
                acceptedHostKey = hk.fingerprint;
              } else {
                setGlobalError(t('guardWs.sshHostKeyRejected'));
              }
            } else if (data.status) {
              setIsBootstrapping(false);
              setBootstrapSteps((currentSteps) => {
                const hasError = currentSteps.some((s) => s.status === 'error');
                if (data.status === 'connected' || data.status === 'warning') {
                  if (hasError || data.status === 'warning') {
                    const stepErrors = currentSteps
                      .filter((step) => step.status === 'error')
                      .map((step) => `${(en && step.step_en) || step.step}: ${(en && (step.detail_en || (!step.detail && step.description_en))) || step.detail || step.description}`)
                      .join('\n');
                    setImportNotice({
                      type: 'error',
                      text: t('guardWs.partialSetupNotice'),
                      detail: stepErrors || (en && data.detail_en) || data.detail || t('guardium.someStepsFailed'),
                    }, 15000);
                  }
                  fetchIntegrationsAndDashboard();
                  setTimeout(() => {
                    const finishClose = () => {
                      setIsModalOpen(false);
                      setName('');
                      setCmIp('');
                      setCliPassword('');
                      setAdminPassword('');
                      setBootstrapSteps([]);
                      resetArchiveForm();
                      setWizStep(1);
                      setWizMode('');
                      fetchIntegrationsAndDashboard();
                      fetchDevices(true);
                    };
                    // Integration done: should Guardium groups (name / members / type)
                    // be copied one to one? The user is asked; on yes ->
                    // POST /groups/sync (tam kopya), red -> sadece kapan.
                    const askGroupSyncThenClose = async () => {
                      const wantsGroups = await ask({
                        title: t('guardWs.groupSyncTitle'),
                        body: t('guardWs.groupSyncConfirm'),
                        confirmLabel: t('guardWs.groupSyncAccept'),
                        cancelLabel: t('guardWs.groupSyncSkip'),
                        tone: 'primary',
                      });
                      if (!wantsGroups) { finishClose(); return; }
                      // The sync runs in the background (hundreds of groups can take minutes);
                      // the wizard closes and progress is followed on the Groups page.
                      // An error (e.g. 409: sync could not start) is not shown as "started"; the server's reason is shown.
                      fetch('/api/v1/guardium/groups/sync', { method: 'POST' })
                        .then(async r => ({ ok: r.ok, status: r.status, d: await r.json().catch(() => ({} as Record<string, any>)) }))
                        .then(({ ok, status, d }) => {
                          if (!ok || d.status === 'error' || d.status === 'failed') {
                            setImportNotice({
                              type: 'error',
                              text: t('guardWs.groupSyncFailed'),
                              detail: d.error || d.detail || `HTTP ${status}`,
                            });
                            return;
                          }
                          setImportNotice({
                            type: 'success',
                            text: d.status === 'already_running'
                              ? t('guardWs.groupSyncAlreadyRunning')
                              : t('guardWs.groupSyncStarted'),
                            detail: t('guardWs.groupSyncProgressHint'),
                          }, 10000);
                        })
                        .catch((e: unknown) => {
                          setImportNotice({ type: 'error', text: t('guardWs.groupSyncFailed'), detail: e instanceof Error ? e.message : String(e) });
                        })
                        .finally(finishClose);
                    };
                    // "Both": also save and scan the archive environment and set the mode
                    // to live_archive. "Live": if the system is in archive mode
                    // raise it to live_archive, otherwise leave it live.
                    if (wizMode === 'both' && (filledPaths().length > 0 || archivePath) && (archiveSource === 'local' || archiveHost)) {
                      handleArchiveSetup(name)
                        .then(async () => {
                          setTimeout(() => void askGroupSyncThenClose(), 1500);
                        })
                        .catch((err) => {
                          setGlobalError(t('guardWs.archiveSaveFail', { msg: err?.message || t('guardium.unknownError') }));
                          fetchIntegrationsAndDashboard();
                          fetchDevices();
                        });
                    } else {
                      void askGroupSyncThenClose();
                    }
                  }, 2000);
                } else {
                  setGlobalError((en && data.detail_en) || data.detail || t('guardium.bootstrapFailed'));
                }
                return currentSteps;
              });
            }
          } catch (e) {
            console.error('JSON parse hatası:', e);
          }
        }
      }

      if (acceptedHostKey) {
        await handleExecuteBootstrap(undefined, acceptedHostKey);
        return;
      }

      // If stream ended without explicit status line, ensure state is unblocked
      setIsBootstrapping(false);
      setBootstrapSteps((currentSteps) => {
        const hasRunning = currentSteps.some((s) => s.status === 'running');
        if (hasRunning) {
          setGlobalError(t('guardium.streamCut'));
          return currentSteps.map(s => s.status === 'running' ? { ...s, status: 'error', description: t('guardium.streamCutStep') } : s);
        }
        return currentSteps;
      });
      fetchIntegrationsAndDashboard();
    } catch (err: any) {
      setGlobalError(err.message || t('guardium.unknownError'));
      setIsBootstrapping(false);
    } finally {
      setIsBootstrapping(false);
    }
  };

  const handleDeleteIntegration = async (cmToDelete: string) => {
    if (!(await ask({ title: t('guardium.confirmDeleteCmTitle', { ip: cmToDelete }), body: t('guardium.confirmDeleteCm', { ip: cmToDelete }), confirmLabel: t('common.delete') }))) return;
    const result = await fetchWithRetry(`/api/v1/guardium/settings?cm_ip=${encodeURIComponent(cmToDelete)}`, { method: 'DELETE', timeoutMs: 120_000 });
    if (!result.ok) {
      let detail = result.error || `HTTP ${result.status}`;
      try {
        const errorResponse = JSON.parse(detail);
        detail = errorResponse.message || errorResponse.error || detail;
      } catch { /* The server may return plain text. */ }
      setImportNotice({ type: 'error', text: t('guardWs.deleteIntegrationFail', { ip: cmToDelete }), detail });
      await fetchIntegrationsAndDashboard(undefined, true);
      await refreshCapabilities();
      return;
    }
    setImportNotice({ type: 'success', text: t('guardWs.deleteIntegrationOk', { ip: cmToDelete }) });
    await fetchIntegrationsAndDashboard(undefined, true);
    await refreshCapabilities();
    fetchDevices(true);
  };

  const handleDeleteArchiveEnv = async (envId: string, envName: string) => {
    if (!(await ask({ title: t('guardWs.confirmDeleteEnvTitle', { name: envName }), body: t('guardWs.confirmDeleteEnv'), confirmLabel: t('common.delete') }))) return;
    const result = await fetchWithRetry(`/api/v1/guardium/restore/envs?env_id=${encodeURIComponent(envId)}`, { method: 'DELETE', timeoutMs: 120_000 });
    if (!result.ok) {
      let detail = result.error || `HTTP ${result.status}`;
      try {
        const errorResponse = JSON.parse(detail);
        detail = errorResponse.message || errorResponse.error || detail;
      } catch { /* The server may return plain text. */ }
      setImportNotice({ type: 'error', text: t('guardWs.deleteEnvFail', { name: envName }), detail });
      return;
    }
    setImportNotice({ type: 'success', text: t('guardWs.deleteEnvOk', { name: envName }) });
    await fetchIntegrationsAndDashboard(undefined, true);
    await refreshCapabilities();
    fetchDevices(true);
  };

  // Integration edit: cm_ip is fixed; name, CLI user and CLI password are updated.
  const [editOpen, setEditOpen] = useState(false);
  const [editTargetIp, setEditTargetIp] = useState('');
  const [editName, setEditName] = useState('');
  const [editCliUser, setEditCliUser] = useState('');
  const [editCliPass, setEditCliPass] = useState('');
  const [editSaving, setEditSaving] = useState(false);

  const handleEditSave = async () => {
    setEditSaving(true);
    try {
      const res = await fetch('/api/v1/guardium/settings', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          cm_ip: editTargetIp,
          name: editName,
          cli_username: editCliUser,
          cli_password: editCliPass,
        }),
      });
      const text = await res.text();
      let data: any = {};
      try { data = JSON.parse(text); } catch { data = { error: text.slice(0, 300) }; }
      if (!res.ok) throw new Error(data.error || data.detail || t('guardium.unknownError'));
      setEditOpen(false);
      setImportNotice({ type: 'success', text: t('guardium.editSaved'), detail: editTargetIp }, 6000);
      fetchIntegrationsAndDashboard();
    } catch (err: any) {
      setImportNotice({ type: 'error', text: err?.message || t('guardium.unknownError') });
    } finally {
      setEditSaving(false);
    }
  };

  const handleRecheckAll = () => {
    setIsLoadingDashboard(true);
    fetch('/api/v1/guardium/recheck', { method: 'POST' })
      .then(() => fetchIntegrationsAndDashboard())
      .finally(() => setIsLoadingDashboard(false));
  };

  // Edit and new-integration dialogs: Escape, initial focus, focus trap and focus return (shared dialog behaviour).
  const editDialogRef = useRef<HTMLDivElement>(null);
  useModalFocus(editDialogRef, editOpen && canConfigure, () => setEditOpen(false), { dismissible: !editSaving });
  const wizardDialogRef = useRef<HTMLDivElement>(null);
  useModalFocus(wizardDialogRef, isModalOpen && canConfigure, () => { setIsModalOpen(false); setWizStep(1); setWizMode(''); setBootstrapSteps([]); setGlobalError(''); }, { dismissible: !isBootstrapping });
  if (isLoading && !dashboardData && integrations.length === 0) {
    // First load: a skeleton in the page's shape (integration list or health summary).
    return (
      <div className="p-4 sm:p-6 w-full min-w-0 space-y-4" data-testid="guardium-workspace-loading">
        {view === 'integrations' ? (
          <div className="grid gap-4 lg:grid-cols-2 2xl:grid-cols-3 items-start">
            <Skeleton className="h-56 w-full rounded-lg" />
            <Skeleton className="h-16 w-full" />
            <Skeleton className="h-16 w-full" />
          </div>
        ) : (
          <SkeletonPanel cards={5} rows={4} cols={5} />
        )}
      </div>
    );
  }


  // Health sub-views: a segmented switch inside the tab (not a second tab row); each sub-view draws it first in its own toolbar row.
  const healthLead = (
    <SegmentedFilter
      label={t('guardWs.subLabel')}
      value={healthSub}
      onChange={(v) => setHealthSub(v as typeof healthSub)}
      testId="guardium-health-subtabs"
      options={[
        { id: 'overview', label: t('guardWs.sub.overview'), testId: 'guardium-health-sub-overview' },
        { id: 'telemetry', label: t('guardWs.sub.telemetry'), hidden: !connectedCMs, testId: 'guardium-health-sub-telemetry' },
        { id: 'topology', label: t('guardWs.sub.topology'), testId: 'guardium-health-sub-topology' },
        { id: 'checks', label: t('guardWs.sub.checks'), hidden: !connectedCMs, testId: 'guardium-health-sub-checks' },
      ]}
    />
  );


  return (
    // Full width. On a wide and tall screen (fit:) the health view does not scroll the page: the sub-tab strip stays fixed, the selected
    // sub-tab fills the remaining height and long lists scroll inside their card.
    <div className={`p-4 sm:p-6 w-full min-w-0 space-y-4 ${view === 'health' ? 'fit:flex-1 fit:min-h-0 fit:flex fit:flex-col fit:space-y-0 fit:gap-3 fit:py-4' : ''}`}>
      {/* Notification Banner (Success / Error) */}
      {importNotice && (
        <div className={`flex items-start justify-between gap-3 rounded-lg border border-border bg-surface px-4 py-3 ${
          importNotice.type === 'success' ? 'text-success' : 'text-danger'
        }`}>
          <div className="flex items-start gap-3">
            {importNotice.type === 'success' ? (
              <CheckCircle2 className="w-5 h-5 mt-0.5 shrink-0" />
            ) : (
              <XCircle className="w-5 h-5 mt-0.5 shrink-0" />
            )}
            <div>
              <div className="font-semibold text-sm text-foreground">{importNotice.text}</div>
              {importNotice.detail && (
                <div className="text-xs opacity-80 mt-0.5 font-mono">{importNotice.detail}</div>
              )}
            </div>
          </div>
          <button
            onClick={() => setImportNotice(null)}
            className="text-muted hover:text-foreground p-1 transition"
            aria-label={t('common.close')}
          >
            <X className="w-3.5 h-3.5" />
          </button>
        </div>
      )}

      {view === 'integrations' && (
        <GuardiumSourcesPanel
          live={integrations}
          archives={archiveEnvs}
          canConfigure={canConfigure}
          refreshing={isLoadingDashboard}
          onRefresh={handleRecheckAll}
          onAdd={() => {
            setIsModalOpen(true);
            setBootstrapSteps([]);
            setGlobalError('');
            setWizStep(1);
            setWizMode('');
          }}
          onEditLive={(item) => {
            setEditTargetIp(item.cm_ip);
            setEditName(item.name);
            setEditCliUser(item.cli_username);
            setEditCliPass('');
            setEditOpen(true);
          }}
          onDeleteLive={(cmIP) => handleDeleteIntegration(cmIP)}
          onDeleteArchive={(envId, name) => handleDeleteArchiveEnv(envId, name)}
        />
      )}

      {view === 'health' && healthSub === 'overview' && (
        <div className="min-w-0 fit:flex-1 fit:min-h-0 fit:flex fit:flex-col">
          <GuardiumHealthOverview lead={healthLead} />
        </div>
      )}

      {view === 'health' && healthSub === 'topology' && (
        <IntegrationHealthTopology lead={healthLead} devices={topologyDevices} hasGuardiumIntegration={integrations.length > 0} snmpDevices={snmpData?.devices || []} loading={isLoading} onRefresh={async () => {
          await Promise.all([fetchDevices(true), fetchGuardiumHealth(true)]);
          await fetchGuardiumSNMP(true);
        }} />
      )}

      {/* Telemetry: the time-axis SNMP / Buff Usage chart takes the full row width; below it the Buff Usage history import
          (two months back) is a horizontal strip. Without a device to import, the import card is hidden. */}
      {view === 'health' && healthSub === 'telemetry' && connectedCMs && (
        <div className="min-w-0 flex flex-col gap-3">
          <GuardiumSNMPMonitor lead={healthLead} devices={snmpData?.devices || []} refreshKey={healthData?.collected_at} snmpRefreshKey={snmpData?.devices?.[0]?.collected_at} onRefresh={async () => { await fetchGuardiumSNMP(true); }} />
          <BuffImportCard />
        </div>
      )}

      {/* Health cards of the connected sources are gathered in this view. */}
      {view === 'health' && healthSub === 'checks' && connectedCMs && (
        <section id="source-health" className="w-full min-w-0 scroll-mt-5 space-y-3" aria-labelledby="source-health-title">
          <h2 id="source-health-title" className="sr-only">{t('guardWs.healthCheckTitle')}</h2>
          {healthError && <Notice tone="danger" role="alert">{healthError}</Notice>}
          {healthLoading && !healthData ? (
            <div className="space-y-3">
              {healthLead}
              <div role="status" aria-label={t('guardWs.healthLoading')} className="grid gap-3 md:grid-cols-2 xl:grid-cols-3">
                <SkeletonPanelFrame><SkeletonRows rows={4} cols={2} /></SkeletonPanelFrame>
                <SkeletonPanelFrame><SkeletonRows rows={4} cols={2} /></SkeletonPanelFrame>
                <SkeletonPanelFrame className="hidden xl:block"><SkeletonRows rows={4} cols={2} /></SkeletonPanelFrame>
              </div>
            </div>
          ) : healthData ? (
            <GuardiumBestPractices
              lead={healthLead}
              data={healthData}
              intervalMinutes={healthData.sample_interval_minutes || 10}
              refreshing={healthLoading}
              onRefresh={async () => { await fetchGuardiumHealth(true); await fetchGuardiumSNMP(true); }}
              onFixEngine={async (cmIP) => {
                // The engine setting restarts the CM's collectors one by one: the affected collectors are listed in the confirmation.
                const names = Array.from(new Set((healthData.collectors || []).filter((c) => c.cm_ip === cmIP).map((c) => c.collector_host || c.collector_ip).filter(Boolean)));
                const ok = await ask({
                  title: t('guardWs.engineFixConfirmTitle'),
                  body: t('guardWs.engineFixConfirmBody', { cm: cmIP, list: names.length ? names.join(', ') : cmIP }),
                  confirmLabel: t('guardWs.engineFixConfirmAccept'),
                });
                if (ok) void applyEngineConfig(cmIP, true);
              }}
              busyCM={engineAction?.cmIP}
            />
          ) : (
            <div className="space-y-3">
              {healthLead}
              <EmptyState size="sm" title={t('guardWs.healthWaiting')} />
            </div>
          )}
        </section>
      )}

      {/* The engine fix needs the CLI password when none is stored: asked once for this operation, never kept. */}
      <Modal
        open={!!cliPasswordPrompt}
        onClose={() => { setCliPasswordPrompt(null); setActionCliPassword(''); }}
        dismissible={!engineAction}
        testId="guardium-cli-password-dialog"
        title={<span className="inline-flex items-center gap-1">{t('guardWs.cliPassRequiredTitle')}{cliPasswordPrompt && <InfoHint text={t('guardWs.cliPassRequiredDesc', { ip: cliPasswordPrompt.cmIP })} side="bottom" testId="cli-password-hint" />}</span>}
        footer={
          <>
            <Button type="button" variant="secondary" size="sm" disabled={!!engineAction} onClick={() => { setCliPasswordPrompt(null); setActionCliPassword(''); }}>{t('common.cancel')}</Button>
            <Button type="submit" form="guardium-cli-password-form" variant="primary" size="sm" disabled={!actionCliPassword} loading={!!engineAction}>
              {t('guardWs.applyAndRestart')}
            </Button>
          </>
        }
      >
        {cliPasswordPrompt && (
          <form
            id="guardium-cli-password-form"
            className="space-y-3"
            onSubmit={(event) => {
              event.preventDefault();
              if (actionCliPassword) applyEngineConfig(cliPasswordPrompt.cmIP, cliPasswordPrompt.enable, actionCliPassword);
            }}
          >
            <Notice tone="warn">{t('guardWs.cliPassWarning')}</Notice>
            <MetaList layout="grid" items={[{ label: t('guardWs.cliUserLabel'), value: <span className="font-mono">{cliPasswordPrompt.username}</span> }]} />
            <div>
              <label htmlFor="guardium-action-cli-password" className="mb-1 block text-xs font-medium text-muted">{t('guardWs.cliPassLabel')}</label>
              <input
                id="guardium-action-cli-password"
                type="password"
                autoFocus
                autoComplete="current-password"
                value={actionCliPassword}
                onChange={(event) => setActionCliPassword(event.target.value)}
                className="w-full rounded-md border border-border-strong bg-background px-3 py-1.5 text-sm text-foreground focus:border-primary focus:outline-none"
              />
            </div>
          </form>
        )}
      </Modal>
      {/* Edit integration dialog */}
      {editOpen && canConfigure && (
        <div
          className="fixed inset-0 z-[9999] flex items-center justify-center p-4 bg-black/60"
          onClick={(e) => {
            if (e.target === e.currentTarget && !editSaving) setEditOpen(false);
          }}
        >
          <div ref={editDialogRef} tabIndex={-1} role="dialog" aria-modal="true" aria-label={t('guardium.editTitle')} className="bg-surface border border-border rounded-lg w-full max-w-md shadow-overlay outline-none">
            <div className="px-5 py-4 border-b border-border">
              <h3 className="font-semibold text-foreground text-sm">{t('guardium.editTitle')}</h3>
            </div>
            <div className="p-5 space-y-4">
              <div className="text-xs text-muted">
                <span className="mb-1 flex items-center gap-1 text-xs">{t('guardium.fieldCmIp')}<InfoHint text={t('guardium.editDesc')} testId="guardium-edit-ip-hint" /></span>
                <span className="font-mono text-foreground">{editTargetIp}:8443</span>
              </div>
              <div>
                <label className="block text-xs font-medium text-muted mb-1.5">
                  {t('guardium.fieldName')}
                </label>
                <input
                  type="text"
                  className="w-full bg-surface-2 border border-border rounded-md px-3 py-2 text-sm text-foreground focus:outline-none focus:ring-2 focus:ring-primary/50 focus:border-primary"
                  value={editName}
                  onChange={(e) => setEditName(e.target.value)}
                  placeholder={`CM-${editTargetIp}`}
                />
              </div>
              <div>
                <label className="block text-xs font-medium text-muted mb-1.5">
                  {t('guardium.fieldCliUser')}
                </label>
                <input
                  type="text"
                  className="w-full bg-surface-2 border border-border rounded-md px-3 py-2 text-sm text-foreground focus:outline-none focus:ring-2 focus:ring-primary/50 focus:border-primary font-mono"
                  value={editCliUser}
                  onChange={(e) => setEditCliUser(e.target.value)}
                />
              </div>
              <div>
                <label className="block text-xs font-medium text-muted mb-1.5">
                  {t('guardium.fieldCliPass')} <span className="normal-case font-normal">({t('guardium.passOptional')})</span>
                </label>
                <input
                  type="password"
                  className="w-full bg-surface-2 border border-border rounded-md px-3 py-2 text-sm text-foreground focus:outline-none focus:ring-2 focus:ring-primary/50 focus:border-primary font-mono"
                  value={editCliPass}
                  onChange={(e) => setEditCliPass(e.target.value)}
                  placeholder="••••••••"
                />
              </div>
              <div className="flex justify-end gap-2 pt-1">
                <Button variant="secondary" onClick={() => setEditOpen(false)} disabled={editSaving}>
                  {t('common.cancel')}
                </Button>
                <Button variant="primary" onClick={handleEditSave} disabled={editSaving}>
                  {editSaving && <CubeLoader className="w-4 h-4 animate-spin" />}
                  {t('common.save')}
                </Button>
              </div>
            </div>
          </div>
        </div>
      )}

      {/* New integration wizard: source -> data type -> fields for that form */}
      {isModalOpen && canConfigure && (
        <div
          className="fixed inset-0 z-[9999] flex items-center justify-center p-4 bg-black/60"
          onClick={(e) => {
            if (e.target === e.currentTarget) setIsModalOpen(false);
          }}
        >
          {/* The dialog is never taller than the screen: header and footer buttons stay fixed, the content scrolls. */}
          <div ref={wizardDialogRef} tabIndex={-1} role="dialog" aria-modal="true" aria-label={t('guardium.newIntegration')} className="bg-surface border border-border rounded-lg w-full max-w-3xl max-h-[92vh] flex flex-col overflow-hidden shadow-overlay outline-none">
            <div className="px-6 py-4 border-b border-border flex items-center justify-between shrink-0">
              <div>
                <h3 className="font-semibold text-foreground text-base">{t('guardium.newIntegration')}</h3>
                <p className="text-xs text-muted mt-0.5">
                  {wizStep === 1 && t('guardium.wizSourceTitle')}
                  {wizStep === 2 && t('guardium.wizModeTitle')}
                  {wizStep === 3 && (wizMode === 'archive' ? t('guardium.wizModeArchiveT') : wizMode === 'both' ? t('guardium.wizModeBothT') : t('guardium.wizModeLiveT'))}
                </p>
              </div>
              <div className="flex items-center gap-3">
                <span className="text-xs font-mono text-muted">{wizStep} / 3</span>
                {!isBootstrapping && (
                  <button
                    onClick={() => { setIsModalOpen(false); setWizStep(1); setWizMode(''); setBootstrapSteps([]); setGlobalError(''); }}
                    className="text-muted hover:text-foreground p-1 rounded-md hover:bg-surface-2 transition-colors"
                    aria-label={t('common.close')}
                  >
                    <XCircle className="w-5 h-5" />
                  </button>
                )}
              </div>
            </div>

            <div className="p-6 space-y-6 flex-1 min-h-0 overflow-y-auto custom-scrollbar" data-testid="guardium-wizard-body">
              {/* Live step output: on top, one step per line; command and output under "details" (open on a failed step). */}
              {bootstrapSteps.length > 0 && (
                <div className="space-y-2" data-testid="guardium-wizard-steps">
                  <h4 className="text-xs font-semibold text-muted flex items-center gap-2">
                    <Terminal className="w-4 h-4 text-primary" />
                    {t('guardium.liveSteps')}
                  </h4>
                  <ul className="rounded-md border border-border divide-y divide-border">
                    {bootstrapSteps.map((step, idx) => {
                      const tone = step.status === 'success' ? 'text-success' : step.status === 'error' ? 'text-danger' : step.status === 'skipped' ? 'text-warning' : 'text-primary';
                      const label = step.status === 'running' ? t('guardium.stepRunning') : step.status === 'skipped' ? t('guardium.stepSkipped') : step.status === 'success' ? t('guardium.stepSuccess') : step.status;
                      const hasDetail = !!(step.command || step.output || step.detail);
                      return (
                        <li key={idx} className="px-3 py-2 text-xs">
                          <details open={step.status === 'error'} className="group">
                            <summary className={`flex items-center gap-2 list-none ${hasDetail ? 'cursor-pointer' : 'cursor-default'}`}>
                              {step.status === 'success' ? <CheckCircle2 className={`w-3.5 h-3.5 shrink-0 ${tone}`} /> : step.status === 'error' ? <XCircle className={`w-3.5 h-3.5 shrink-0 ${tone}`} /> : step.status === 'running' ? <CubeLoader className={`w-3.5 h-3.5 shrink-0 animate-spin ${tone}`} /> : <AlertTriangle className={`w-3.5 h-3.5 shrink-0 ${tone}`} />}
                              <span className="font-medium text-foreground truncate">{(en && step.step_en) || step.step}</span>
                              <span className="text-muted truncate hidden sm:inline">— {(en && step.description_en) || step.description}</span>
                              <span className={`ml-auto text-xs shrink-0 ${tone}`}>{label}</span>
                            </summary>
                            {hasDetail && (
                              <div className="mt-2 space-y-1.5 pl-5">
                                <p className="text-muted sm:hidden">{(en && step.description_en) || step.description}</p>
                                {step.command && <div className="bg-black/30 dark:bg-black/40 p-1.5 rounded text-xs text-foreground/80 font-mono break-all">{step.command}</div>}
                                {step.output && <pre className="text-xs text-muted overflow-x-auto whitespace-pre-wrap max-h-32 bg-black/20 dark:bg-black/30 p-1.5 rounded font-mono">{step.output}</pre>}
                                {step.detail && step.status === 'error' && <p className="text-danger break-words font-mono text-xs">{(en && step.detail_en) || step.detail}</p>}
                              </div>
                            )}
                          </details>
                        </li>
                      );
                    })}
                  </ul>
                </div>
              )}

              {/* Step 1: choose the source */}
              {wizStep === 1 && (
                <div className="grid grid-cols-1 sm:grid-cols-2 md:grid-cols-3 gap-3">
                  <button
                    type="button"
                    onClick={() => setWizStep(2)}
                    className="flex flex-col justify-between rounded-lg border border-border-strong p-4 text-left transition-colors hover:bg-surface-2"
                  >
                    <div>
                      <div className="flex items-center justify-between mb-2">
                        <ShieldCheck className="w-5 h-5 text-primary" />
                        <span className="text-xs font-medium text-success">
                          {t('integrations.badgeActive')}
                        </span>
                      </div>
                      <p className="text-sm font-semibold text-foreground">IBM Guardium</p>
                      <p className="text-xs text-muted mt-1 leading-relaxed">{t('guardium.wizSourceGuardiumDesc')}</p>
                    </div>
                  </button>
                  <button
                    type="button"
                    onClick={() => { setIsModalOpen(false); window.location.assign('/stream-sources?tab=eventhub'); }}
                    className="flex flex-col justify-between rounded-lg border border-border-strong p-4 text-left transition-colors hover:bg-surface-2"
                  >
                    <div>
                      <div className="flex items-center justify-between mb-2">
                        <Radio className="w-5 h-5 text-primary" />
                        <span className="text-xs font-medium text-success">
                          {t('integrations.badgeActive')}
                        </span>
                      </div>
                      <p className="text-sm font-semibold text-foreground">Azure Event Hub</p>
                      <p className="text-xs text-muted mt-1 leading-relaxed">{t('guardWs.ehSourceDesc')}</p>
                    </div>
                  </button>
                  <button
                    type="button"
                    onClick={() => { setIsModalOpen(false); window.location.assign('/stream-sources?tab=kinesis'); }}
                    className="flex flex-col justify-between rounded-lg border border-border-strong p-4 text-left transition-colors hover:bg-surface-2"
                  >
                    <div>
                      <div className="flex items-center justify-between mb-2">
                        <RadioTower className="w-5 h-5 text-warning" />
                        <span className="text-xs font-medium text-success">
                          {t('integrations.badgeActive')}
                        </span>
                      </div>
                      <p className="text-sm font-semibold text-foreground">AWS Kinesis</p>
                      <p className="text-xs text-muted mt-1 leading-relaxed">{t('guardWs.kinesisSourceDesc')}</p>
                    </div>
                  </button>
                  {[
                    // Roadmap cards name a generic source type, not other vendors' products.
                    { name: t('guardWs.roadmapDamName'), desc: t('guardWs.roadmapDamDesc') },
                    { name: t('guardWs.roadmapVaultName'), desc: t('guardWs.roadmapVaultDesc') },
                    { name: 'Native DB Audit', desc: 'pgAudit, MySQL, MSSQL Extended Events' },
                    // Syslog intake (TCP 5140) exists; no setup is needed, only the sender address goes into the allowlist.
                    { name: 'Syslog (TCP 5140)', desc: t('guardWs.syslogAllowlistDesc'), badge: t('integrations.badgeAllowlistOnly') },
                  ].map((s) => (
                    <div key={s.name} className="flex cursor-not-allowed flex-col justify-between rounded-lg border border-border p-4 text-left opacity-70">
                      <div>
                        <div className="flex items-center justify-between mb-2">
                          <Database className="w-5 h-5 text-muted" />
                          <span className="text-xs text-muted">
                            {s.badge || t('integrations.badgeComingSoon')}
                          </span>
                        </div>
                        <p className="text-sm font-medium text-muted">{s.name}</p>
                        <p className="text-xs text-muted mt-1">{s.desc}</p>
                      </div>
                    </div>
                  ))}
                </div>
              )}

              {/* Only selects which connection forms to configure; never a global runtime mode. */}
              {wizStep === 2 && (
                <div className="space-y-3">
                  <div className="grid grid-cols-1 md:grid-cols-3 gap-3">
                    {([
                      { v: 'live', title: t('guardium.wizModeLiveT'), desc: t('guardium.wizModeLiveD'), icon: Zap },
                      { v: 'archive', title: t('guardium.wizModeArchiveT'), desc: t('guardium.wizModeArchiveD'), icon: ArchiveRestore },
                      { v: 'both', title: t('guardium.wizModeBothT'), desc: t('guardium.wizModeBothD'), icon: Layers },
                    ] as const).map((m) => {
                      return (
                        <button
                          key={m.v}
                          onClick={() => { setWizMode(m.v); setWizStep(3); }}
                          className="rounded-lg border border-border-strong p-4 text-left transition-colors hover:bg-surface-2"
                        >
                                                    <p className="text-sm font-semibold text-foreground">{m.title}</p>
                          <p className="text-xs text-muted mt-1 leading-relaxed">{m.desc}</p>
                        </button>
                      );
                    })}
                  </div>
                  <Button variant="ghost" size="sm" onClick={() => setWizStep(1)}>
                    <ArrowLeft className="w-3.5 h-3.5" />
                    {t('guardium.wizBack')}
                  </Button>
                </div>
              )}

              {/* Step 3: form for the chosen mode */}
              {wizStep === 3 && (
                <form
                  onSubmit={(e) => {
                    e.preventDefault();
                    if (wizMode === 'archive') {
                      handleArchiveOnlySetup();
                    } else {
                      handleExecuteBootstrap(e);
                    }
                  }}
                  className="space-y-5"
                >
                  {/* Live / Both: CM details */}
                  {wizMode !== 'archive' && (
                    <>
                      <div className="grid grid-cols-1 md:grid-cols-2 gap-4">
                        <div>
                          <label className="block text-xs font-medium text-muted mb-1.5">
                            {t('guardium.fieldName')}
                          </label>
                          <input
                            type="text"
                            placeholder={t('guardium.fieldNamePh')}
                            value={name}
                            onChange={(e) => setName(e.target.value)}
                            disabled={isBootstrapping}
                            className="w-full bg-surface border border-border rounded-md px-3.5 py-2 text-sm text-foreground focus:outline-none focus:ring-2 focus:ring-primary/50 focus:border-primary"
                          />
                        </div>
                        <div>
                          <label className="block text-xs font-medium text-muted mb-1.5">
                            {t('guardium.fieldCmIp')} *
                          </label>
                          <input
                            type="text"
                            placeholder="192.0.2.7"
                            value={cmIp}
                            onChange={(e) => setCmIp(e.target.value)}
                            disabled={isBootstrapping}
                            className="w-full bg-surface border border-border rounded-md px-3.5 py-2 text-sm text-foreground focus:outline-none focus:ring-2 focus:ring-primary/50 focus:border-primary font-mono"
                            required
                          />
                        </div>
                        <div>
                          <label className="block text-xs font-medium text-muted mb-1.5">
                            {t('guardium.fieldCliUser')}
                          </label>
                          <input
                            type="text"
                            value={cliUsername}
                            onChange={(e) => setCliUsername(e.target.value)}
                            disabled={isBootstrapping}
                            className="w-full bg-surface border border-border rounded-md px-3.5 py-2 text-sm text-foreground focus:outline-none focus:ring-2 focus:ring-primary/50 focus:border-primary font-mono"
                          />
                        </div>
                        <div>
                          <label className="block text-xs font-medium text-muted mb-1.5">
                            {t('guardium.fieldCliPass')} *
                          </label>
                          <input
                            type="password"
                            placeholder="••••••••"
                            value={cliPassword}
                            onChange={(e) => setCliPassword(e.target.value)}
                            disabled={isBootstrapping}
                            className="w-full bg-surface border border-border rounded-md px-3.5 py-2 text-sm text-foreground focus:outline-none focus:ring-2 focus:ring-primary/50 focus:border-primary font-mono"
                            required
                          />
                        </div>
                        <div>
                          <label className="block text-xs font-medium text-muted mb-1.5">
                            {t('guardium.fieldAdminUser')}
                          </label>
                          <input
                            type="text"
                            value={adminUsername}
                            onChange={(e) => setAdminUsername(e.target.value)}
                            disabled={isBootstrapping}
                            className="w-full bg-surface border border-border rounded-md px-3.5 py-2 text-sm text-foreground focus:outline-none focus:ring-2 focus:ring-primary/50 focus:border-primary font-mono"
                          />
                        </div>
                        <div>
                          <label className="block text-xs font-medium text-muted mb-1.5">
                            {t('guardium.fieldAdminPass')} *
                          </label>
                          <input
                            type="password"
                            placeholder="••••••••"
                            value={adminPassword}
                            onChange={(e) => setAdminPassword(e.target.value)}
                            disabled={isBootstrapping}
                            className="w-full bg-surface border border-border rounded-md px-3.5 py-2 text-sm text-foreground focus:outline-none focus:ring-2 focus:ring-primary/50 focus:border-primary font-mono"
                            required
                          />
                        </div>
                      </div>

                    </>
                  )}

                  {/* Archive / Both: archive environment */}
                  {wizMode !== 'live' && (
                    <div className="border border-border rounded-lg p-4 space-y-3 bg-background/40">
                      {wizMode === 'archive' && (
                        <div>
                          <label className="block text-xs font-medium text-muted mb-1.5">
                            {t('guardium.wizArchiveName')}
                          </label>
                          <input
                            type="text"
                            placeholder={t('guardium.wizArchiveNamePh')}
                            value={name}
                            onChange={(e) => setName(e.target.value)}
                            disabled={isBootstrapping}
                            className="w-full bg-surface border border-border rounded-md px-3.5 py-2 text-sm text-foreground focus:outline-none focus:ring-2 focus:ring-primary/50 focus:border-primary"
                          />
                        </div>
                      )}
                      <div className="grid grid-cols-1 md:grid-cols-3 gap-3">
                        <div>
                          <label className="block text-xs font-medium text-muted mb-1">{t('guardium.sourceType')}</label>
                          <select
                            value={archiveSource}
                            onChange={(e) => {
                              const sv = e.target.value;
                              setArchiveSource(sv);
                              setArchivePort(sv === 'smb' ? 445 : 22);
                            }}
                            disabled={isBootstrapping}
                            className="w-full bg-surface border border-border rounded-md px-3 py-2 text-sm text-foreground focus:outline-none focus:ring-2 focus:ring-primary/50 cursor-pointer"
                          >
                            <option value="ssh">{t('guardium.srcSsh')}</option>
                            <option value="sftp">{t('guardium.srcSftp')}</option>
                            <option value="smb">{t('guardium.srcSmb')}</option>
                            <option value="local">{t('guardium.srcLocal')}</option>
                          </select>
                        </div>
                        {archiveSource !== 'local' && (
                          <>
                            <div>
                              <label className="block text-xs font-medium text-muted mb-1">{t('guardium.archiveServer')} *</label>
                              <input
                                type="text"
                                placeholder="192.0.2.20"
                                value={archiveHost}
                                onChange={(e) => setArchiveHost(e.target.value)}
                                disabled={isBootstrapping}
                                className="w-full bg-surface border border-border rounded-md px-3.5 py-2 text-sm text-foreground focus:outline-none focus:ring-2 focus:ring-primary/50 font-mono"
                              />
                            </div>
                            <div className="grid grid-cols-2 gap-3">
                              <div>
                                <label className="block text-xs font-medium text-muted mb-1">
                                  {archiveSource === 'smb' ? t('guardium.smbPort') : t('guardium.sshPort')}
                                </label>
                                <input
                                  type="number"
                                  value={archivePort}
                                  onChange={(e) => setArchivePort(parseInt(e.target.value || '0', 10))}
                                  disabled={isBootstrapping}
                                  className="w-full bg-surface border border-border rounded-md px-3.5 py-2 text-sm text-foreground focus:outline-none focus:ring-2 focus:ring-primary/50 font-mono"
                                />
                              </div>
                              <div>
                                <label className="block text-xs font-medium text-muted mb-1">{t('guardium.user')}</label>
                                <input
                                  type="text"
                                  value={archiveUser}
                                  onChange={(e) => setArchiveUser(e.target.value)}
                                  disabled={isBootstrapping}
                                  className="w-full bg-surface border border-border rounded-md px-3.5 py-2 text-sm text-foreground focus:outline-none focus:ring-2 focus:ring-primary/50 font-mono"
                                />
                              </div>
                            </div>
                            {archiveSource === 'smb' && (
                              <>
                                <div>
                                  <label className="block text-xs font-medium text-muted mb-1">{t('guardium.share')} *</label>
                                  <input
                                    type="text"
                                    placeholder="guardium_archive"
                                    value={archiveShare}
                                    onChange={(e) => setArchiveShare(e.target.value)}
                                    disabled={isBootstrapping}
                                    className="w-full bg-surface border border-border rounded-md px-3.5 py-2 text-sm text-foreground focus:outline-none focus:ring-2 focus:ring-primary/50 font-mono"
                                  />
                                </div>
                                <div>
                                  <label className="block text-xs font-medium text-muted mb-1">{t('guardium.domain')}</label>
                                  <input
                                    type="text"
                                    placeholder="WORKGROUP"
                                    value={archiveDomain}
                                    onChange={(e) => setArchiveDomain(e.target.value)}
                                    disabled={isBootstrapping}
                                    className="w-full bg-surface border border-border rounded-md px-3.5 py-2 text-sm text-foreground focus:outline-none focus:ring-2 focus:ring-primary/50 font-mono"
                                  />
                                </div>
                              </>
                            )}
                            <div>
                              <label className="block text-xs font-medium text-muted mb-1">{t('guardium.sourcePass')} *</label>
                              <input
                                type="password"
                                value={archivePassword}
                                onChange={(e) => setArchivePassword(e.target.value)}
                                disabled={isBootstrapping}
                                className="w-full bg-surface border border-border rounded-md px-3.5 py-2 text-sm text-foreground focus:outline-none focus:ring-2 focus:ring-primary/50 font-mono"
                              />
                            </div>
                          </>
                        )}
                        <div className="md:col-span-2 space-y-2">
                          <div className="flex items-center justify-between">
                            <label className="block text-xs font-medium text-muted">
                              {t('restore.archiveDirs')} *
                            </label>
                            {archiveSource !== 'smb' && (
                              <button
                                type="button"
                                onClick={discoverArchivePaths}
                                disabled={discoveringPaths || isBootstrapping || (archiveSource !== 'local' && (!archiveHost || !archivePassword))}
                                className="inline-flex items-center gap-1.5 text-xs text-primary hover:underline font-medium disabled:opacity-50 disabled:no-underline"
                                title={archiveSource !== 'local' && (!archiveHost || !archivePassword) ? t('guardWs.serverAndPassRequired') : ''}
                              >
                                {discoveringPaths ? (
                                  <>
                                    <CubeLoader className="h-3.5 w-3.5 animate-spin" />
                                    {t('restore.discoveringPaths')}
                                  </>
                                ) : (
                                  <>
                                    <Sparkles className="h-3.5 w-3.5" />
                                    {t('restore.discoverPaths')}
                                  </>
                                )}
                              </button>
                            )}
                          </div>

                          {/* Directory fields (two columns so a long list does not stretch the dialog) */}
                          <div className="grid grid-cols-1 sm:grid-cols-2 gap-2">
                            {archivePaths.map((p, idx) => (
                              <div key={idx} className="flex items-center gap-2">
                                <input
                                  type="text"
                                  placeholder={
                                    archiveSource === 'local'
                                      ? '/var/lib/qubesight/archive-drop'
                                      : archiveSource === 'smb'
                                        ? 'guardium\\aggregate'
                                        : '/archive'
                                  }
                                  value={p}
                                  onChange={(e) => {
                                    const next = [...archivePaths];
                                    next[idx] = e.target.value;
                                    setArchivePaths(next);
                                    setArchivePath(next[0] || '');
                                  }}
                                  disabled={isBootstrapping}
                                  className="min-w-0 flex-1 bg-surface border border-border rounded-md px-3.5 py-2 text-sm text-foreground focus:outline-none focus:ring-2 focus:ring-primary/50 font-mono"
                                />
                                {archivePaths.length > 1 && (
                                  <button
                                    type="button"
                                    onClick={() => {
                                      const next = archivePaths.filter((_, i) => i !== idx);
                                      setArchivePaths(next);
                                      setArchivePath(next[0] || '');
                                    }}
                                    className="p-2 text-muted hover:text-danger transition rounded-md"
                                    title={t('restore.removePath')}
                                    disabled={isBootstrapping}
                                  >
                                    <Trash2 className="h-3.5 w-3.5" />
                                  </button>
                                )}
                              </div>
                            ))}
                            <button
                              type="button"
                              onClick={() => setArchivePaths([...archivePaths, ''])}
                              disabled={isBootstrapping}
                              className="inline-flex items-center gap-1.5 text-xs text-primary hover:underline font-medium disabled:opacity-50"
                            >
                              <Plus className="h-3.5 w-3.5" />
                              {t('restore.addPath')}
                            </button>
                          </div>

                          {/* Discovered directories */}
                          {discoveredPaths.length > 0 && (
                            <div className="mt-3 p-3.5 border border-border rounded-md space-y-3">
                              <div className="flex items-center justify-between">
                                <span className="text-xs font-semibold text-foreground flex items-center gap-1.5">
                                  <Sparkles className="h-4 w-4 text-primary" /> {t('restore.discoveredPathsTitle')}
                                </span>
                                <button
                                  type="button"
                                  onClick={() => setDiscoveredPaths([])}
                                  className="text-xs text-muted hover:text-foreground p-1 rounded"
                                >
                                  <X className="h-3.5 w-3.5" />
                                </button>
                              </div>
                              <div className="grid grid-cols-1 gap-2.5 max-h-64 overflow-y-auto pr-1">
                                {discoveredPaths.map((item) => {
                                  const isAdded = archivePaths.map((x) => x.trim()).includes(item.path.trim());
                                  const isExpanded = !!expandedSamples[item.path];
                                  return (
                                    <div key={item.path} className="p-2.5 bg-surface border border-border rounded-md space-y-2">
                                      <div className="flex items-center justify-between gap-2">
                                        <div className="flex items-center gap-2 min-w-0">
                                          <FolderOpen className="h-4 w-4 text-primary shrink-0" />
                                          <span className="font-mono text-xs font-semibold text-foreground truncate" title={item.path}>
                                            {item.path}
                                          </span>
                                          <span className="text-xs font-medium text-primary shrink-0">
                                            {t('restore.filesFound', { n: item.file_count })}
                                          </span>
                                        </div>
                                        <button
                                          type="button"
                                          onClick={() => addDiscoveredPath(item.path)}
                                          disabled={isAdded || isBootstrapping}
                                          className={`flex items-center gap-1 px-2.5 py-1 rounded text-xs font-medium transition shrink-0 ${
                                            isAdded
                                              ? 'bg-success/10 text-success border border-success/20 cursor-default'
                                              : 'bg-primary hover:brightness-110 text-primary-foreground'
                                          }`}
                                        >
                                          {isAdded ? (
                                            <>
                                              <Check className="h-3.5 w-3.5" /> {t('restore.pathAdded')}
                                            </>
                                          ) : (
                                            <>
                                              <Plus className="h-3.5 w-3.5" /> {t('restore.addThisPath')}
                                            </>
                                          )}
                                        </button>
                                      </div>

                                      {/* First 10 files preview */}
                                      {item.sample_files && item.sample_files.length > 0 && (
                                        <div className="pt-1.5 border-t border-border/60 text-xs">
                                          <button
                                            type="button"
                                            onClick={() =>
                                              setExpandedSamples((prev) => ({ ...prev, [item.path]: !prev[item.path] }))
                                            }
                                            className="flex items-center gap-1 text-xs text-muted hover:text-foreground font-medium"
                                          >
                                            {isExpanded ? <ChevronUp className="h-3 w-3" /> : <ChevronDown className="h-3 w-3" />}
                                            <span>{t('restore.sampleFiles')} ({item.sample_files.length})</span>
                                          </button>
                                          {isExpanded && (
                                            <div className="mt-1.5 p-2 bg-surface-2/90 rounded border border-border/70 max-h-36 overflow-y-auto space-y-1">
                                              {item.sample_files.map((sf, sidx) => (
                                                <div key={sidx} className="font-mono text-xs text-muted flex items-center gap-1.5 truncate">
                                                  <span className="text-primary/70">{sidx + 1}.</span>
                                                  <span className="truncate">{sf}</span>
                                                </div>
                                              ))}
                                            </div>
                                          )}
                                        </div>
                                      )}
                                    </div>
                                  );
                                })}
                              </div>
                            </div>
                          )}
                        </div>
                        <div className="md:col-span-2">
                          <div className="mb-1 flex items-center gap-1">
                            <label className="block text-xs font-medium text-muted">
                              {t('guardium.pgpSecret')} *
                            </label>
                            <InfoHint text={t('restore.secretHint')} side="top" testId="archive-secret-hint" />
                          </div>
                          <div className="grid grid-cols-1 sm:grid-cols-2 gap-2">
                            {archiveSecrets.map((sec, idx) => (
                              <div key={idx} className="flex items-center gap-2">
                                <input
                                  type="password"
                                  placeholder={idx === 0 ? t('restore.secretPh') : t('restore.secretPhAlt')}
                                  value={sec}
                                  onChange={(e) => {
                                    const next = [...archiveSecrets];
                                    next[idx] = e.target.value;
                                    setArchiveSecrets(next);
                                  }}
                                  disabled={isBootstrapping}
                                  className="min-w-0 flex-1 bg-surface border border-border rounded-md px-3.5 py-2 text-sm text-foreground focus:outline-none focus:ring-2 focus:ring-primary/50 font-mono"
                                />
                                {archiveSecrets.length > 1 && (
                                  <button
                                    type="button"
                                    onClick={() => setArchiveSecrets(archiveSecrets.filter((_, i) => i !== idx))}
                                    className="p-2 text-muted hover:text-danger transition rounded-md"
                                    title={t('restore.removeSecret')}
                                  >
                                    <Trash2 className="h-3.5 w-3.5" />
                                  </button>
                                )}
                              </div>
                            ))}
                            <button
                              type="button"
                              onClick={() => setArchiveSecrets([...archiveSecrets, ''])}
                              className="inline-flex items-center gap-1.5 text-xs text-primary hover:underline"
                            >
                              <Plus className="h-3.5 w-3.5" />
                              {t('restore.addSecret')}
                            </button>
                          </div>
                        </div>
                      </div>
                    </div>
                  )}

                  <div className="sticky bottom-0 -mx-6 -mb-6 px-6 py-3 bg-surface border-t border-border space-y-2 z-10">
                  {globalError && (
                    <div className="p-2.5 border border-border text-danger text-xs rounded-md flex items-start gap-2 max-h-24 overflow-y-auto">
                      <XCircle className="w-4 h-4 shrink-0 mt-px" />
                      <span className="break-words">{globalError}</span>
                    </div>
                  )}

                  <div className="flex justify-between gap-3">
                    <Button
                      type="button"
                      variant="ghost"
                      onClick={() => { setWizStep(2); setGlobalError(''); }}
                      disabled={isBootstrapping}
                    >
                      <ArrowLeft className="w-3.5 h-3.5" />
                      {t('guardium.wizBack')}
                    </Button>
                    <div className="flex gap-3">
                      <Button
                        type="button"
                        variant="secondary"
                        onClick={() => { setIsModalOpen(false); setWizStep(1); setWizMode(''); setGlobalError(''); }}
                        disabled={isBootstrapping}
                      >
                        {t('common.cancel')}
                      </Button>
                      <Button type="submit" variant="primary" disabled={isBootstrapping}>
                        {isBootstrapping ? (
                          <>
                            <CubeLoader className="w-4 h-4 animate-spin" />
                            {t('guardium.configuring')}
                          </>
                        ) : (
                          <>
                            <Play className="w-4 h-4" />
                            {wizMode === 'archive' ? t('guardium.wizModeArchiveT') : wizMode === 'both' ? t('guardium.wizModeBothT') : t('guardium.connectConfigure')}
                          </>
                        )}
                      </Button>
                    </div>
                  </div>
                  </div>
                </form>
              )}

            </div>
          </div>
        </div>
      )}

      {confirmEl}
    </div>
  );
}
