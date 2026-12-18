// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useEffect, useMemo, useRef, useState, type PointerEvent as ReactPointerEvent } from 'react';
import {
  CartesianGrid,
  Line,
  LineChart,
  ResponsiveContainer,
  Tooltip,
  XAxis,
  YAxis,
} from 'recharts';
import { ChevronDown, ChevronLeft, ChevronRight, Download, ExternalLink, KeyRound, Search, Table2, ZoomIn, ZoomOut } from 'lucide-react';
import { fetchWithRetry } from '@/lib/api';
import { sshHostKeyPromptOfResult, withSSHHostKeyConfirm } from '@/lib/sshHostKey';
import { formatShape, useTimeZone } from '@/lib/timezone';
import { fromZonedInput, toZonedInput } from '@/lib/zonedInput';
import { useToast } from '@/components/ui/Toast';
import { useI18n, translate } from '@/i18n';
import { fmtDecimal, fmtRate, intlLocale } from '@/lib/format';
import { useConfigAccess } from '@/components/shell/useConfigAccess';
import { useConfirm } from '@/components/ui/ConfirmModal';
import InfoHint from '@/components/ui/InfoHint';
import { Kpi, KpiRow } from '@/components/ui/Kpi';
import Button from '@/components/ui/Button';
import DataTable from '@/components/ui/DataTable';
import EmptyState from '@/components/ui/EmptyState';
import MetaList from '@/components/ui/MetaList';
import Notice from '@/components/ui/Notice';
import RowActions from '@/components/ui/RowActions';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import StatusBadge from '@/components/ui/StatusBadge';
import Toolbar from '@/components/ui/Toolbar';
import { Modal, Panel } from '@/components/assurance/shared';
import { localizeApiBody } from '@/lib/apiError';

export interface GuardiumSNMPDevice {
  collected_at: string;
  cm_ip: string;
  host: string;
  ip: string;
  unit_type: string;
  status: string;
  error?: string;
  metrics: Record<string, number>;
  details?: Record<string, string>;
  interfaces?: Array<{ name: string; index: string; rx_bytes_per_second: number; tx_bytes_per_second: number }>;
}

type GuardiumSNMPResponse = {
  devices: GuardiumSNMPDevice[];
  history: GuardiumSNMPDevice[];
  sample_interval_minutes: number;
  first_collected_at?: string;
  bucket_minutes?: number;
};

type BufferSample = { collected_at: string; report_time?: string; report_at: string; fields: Record<string, string> };
type BufferResponse = { history: BufferSample[]; pid_change_times?: string[]; pid_initial_state?: number; pid_initial_known?: boolean; from?: string; columns: string[]; first_collected_at?: string; bucket_minutes: number; backfill_next_from?: string; backfill_completed?: boolean };
const bufferPIDMetric = 'Sniffer PID durumu (0/1)';

function bufferNumber(value: string | undefined): number | null {
  if (!value) return null;
  const cleaned = value.replace(/,/g, '').replace(/[^0-9.+-]/g, '');
  if (!cleaned) return null;
  const parsed = Number(cleaned);
  return Number.isFinite(parsed) ? parsed : null;
}

const knownMetricOptions = [
  { key: 'cpu_used_percent', labelKey: 'healthC.snmp.metrics.cpu', unit: '%' },
  { key: 'memory_used_percent', labelKey: 'healthC.snmp.metrics.memory', unit: '%' },
  { key: 'root_disk_used_percent', labelKey: 'healthC.snmp.metrics.rootDiskUsed', unit: '%' },
  { key: 'var_disk_used_percent', labelKey: 'healthC.snmp.metrics.varDiskUsed', unit: '%' },
  { key: 'network_rx_bytes_per_second', labelKey: 'healthC.snmp.metrics.netRx', unit: 'B/sn' },
  { key: 'network_tx_bytes_per_second', labelKey: 'healthC.snmp.metrics.netTx', unit: 'B/sn' },
  { key: 'open_sessions', labelKey: 'healthC.snmp.metrics.openSessions', unit: '' },
  { key: 'sniffer_requests', labelKey: 'healthC.snmp.metrics.snifferRequests', unit: '' },
  { key: 'sniffer_memory_kb', labelKey: 'healthC.snmp.metrics.snifferMemory', unit: 'KB' },
  { key: 'uptime_seconds', labelKey: 'healthC.snmp.metrics.uptime', unit: 'sn' },
  { key: 'root_disk_free_kb', labelKey: 'healthC.snmp.metrics.rootDiskFree', unit: 'KB' },
  { key: 'var_disk_free_kb', labelKey: 'healthC.snmp.metrics.varDiskFree', unit: 'KB' },
  { key: 'memory_total_bytes', labelKey: 'healthC.snmp.metrics.memoryTotal', unit: 'B' },
  { key: 'memory_used_bytes', labelKey: 'healthC.snmp.metrics.memoryUsed', unit: 'B' },
];

// Design language 2: at most 3 categorical chart colors (--chart-1..3, fixed order); more than that are drawn in a single neutral color and told apart by line patterns
// (the legend below names each series with a patterned line, the hover tooltip gives the value with the series name).
const neutralDashes = ['', '6 3', '2 3', '8 3 2 3', '1 4'];
const seriesColor = (index: number) => index < 3 ? `var(--chart-${index + 1})` : 'var(--chart-axis)';
const seriesDash = (index: number) => index < 3 ? undefined : (neutralDashes[(index - 3) % neutralDashes.length] || undefined);
const seriesSwatchStyle = (index: number): React.CSSProperties => index < 3
  ? { backgroundColor: seriesColor(index) }
  : { backgroundImage: `repeating-linear-gradient(90deg, var(--chart-axis) 0 ${index % 2 ? 2 : 6}px, transparent ${index % 2 ? 2 : 6}px ${index % 2 ? 5 : 9}px)` };
// The largest preset period is the last 1 year; older data is reachable via "Custom" (the server also caps at 1 year).
type TimeRange = '24h' | '7d' | '30d' | '90d' | '1y' | 'custom';
const SNMP_RANGE_MS: Record<string, number> = { '24h': 24 * 60 * 60_000, '7d': 7 * 24 * 60 * 60_000, '30d': 30 * 24 * 60 * 60_000, '90d': 90 * 24 * 60 * 60_000, '1y': 365 * 24 * 60 * 60_000 };
type ZoomWindow = { from: number; to: number };
const deviceKey = (device: GuardiumSNMPDevice) => `${device.cm_ip}|${device.host}`;

// Unit keys ('B/sn', 'sn') are fixed; display text follows the selected language.
function unitLabel(unit: string): string {
  if (unit === 'B/sn') return `B${translate('i18nExtra.lib.perSecond')}`;
  if (unit === 'sn') return translate('i18nExtra.lib.unitSecond');
  return unit;
}

// Byte amounts use the selected language's decimal separator (TR "1,73 GB"; same format as the percentages on the page).
function fmtBytes(n: number): string {
  if (!Number.isFinite(n)) return '—';
  if (Math.abs(n) < 1024) return `${fmtDecimal(n, 0)} B`;
  const units = ['KB', 'MB', 'GB', 'TB'];
  let v = n / 1024;
  let i = 0;
  while (Math.abs(v) >= 1024 && i < units.length - 1) {
    v /= 1024;
    i++;
  }
  return `${fmtDecimal(v, i < 2 ? 1 : 2)} ${units[i]}`;
}

function formatMetric(value: number | undefined, unit: string) {
  if (value === undefined || !Number.isFinite(value)) return '—';
  if (unit === 'B/sn') return fmtRate(value);
  // Memory/disk amounts arrive in KB or bytes; shown in a readable unit (MB, GB ...).
  if (unit === 'KB') return fmtBytes(value * 1024);
  if (unit === 'B') return fmtBytes(value);
  return `${fmtDecimal(value, 1)}${unit ? ` ${unitLabel(unit)}` : ''}`;
}

/** Response of the SNMP credential apply call (only the fields the dialog reads). */
interface CommunityApplyResult {
  get_verified?: boolean;
  message?: string;
  device?: { status?: string };
}

export default function GuardiumSNMPMonitor({ devices, refreshKey, snmpRefreshKey, onRefresh, lead }: {
  devices: GuardiumSNMPDevice[];
  refreshKey?: string;
  snmpRefreshKey?: string;
  onRefresh?: () => Promise<void>;
  /** Health sub-view switch, drawn first in the toolbar row. */
  lead?: React.ReactNode;
}) {
  const toast = useToast();
  const { t } = useI18n();
  const [ask, confirmEl] = useConfirm();
  const { timeZone, formatDateTime } = useTimeZone();
  // Updating a device's SNMP credentials is admin-only (the server returns 403 to analyst/DBA).
  const { canConfigure } = useConfigAccess();
  const [selectedKey, setSelectedKey] = useState('');
  const [selectedSeriesDevices, setSelectedSeriesDevices] = useState<string[]>([]);
  const [selectedSeriesMetrics, setSelectedSeriesMetrics] = useState<string[]>(['cpu_used_percent']);
  const [selectedBufferMetrics, setSelectedBufferMetrics] = useState<string[]>(['Free Buffer Space', bufferPIDMetric]);
  const [bufferHistory, setBufferHistory] = useState<Record<string, BufferResponse>>({});
  const [bufferError, setBufferError] = useState('');
  const [bufferLoading, setBufferLoading] = useState(false);
  const [deviceSearch, setDeviceSearch] = useState('');
  const [timeRange, setTimeRange] = useState<TimeRange>('24h');
  const [zoomWindow, setZoomWindow] = useState<ZoomWindow | null>(null);
  const [requestedZoomWindow, setRequestedZoomWindow] = useState<ZoomWindow | null>(null);
  // Custom range: start/end in the Settings time zone (datetime-local). The applied range is customWindow; zooming happens inside it.
  const [customFrom, setCustomFrom] = useState('');
  const [customTo, setCustomTo] = useState('');
  const [customWindow, setCustomWindow] = useState<ZoomWindow | null>(null);
  const [customError, setCustomError] = useState('');
  const chartWrapperRef = useRef<HTMLDivElement>(null);
  const panDragRef = useRef<{ startX: number; window: ZoomWindow; latest: ZoomWindow } | null>(null);
  const [normalizeSeries, setNormalizeSeries] = useState(false);
  const [history, setHistory] = useState<GuardiumSNMPDevice[]>([]);
  const [firstCollectedAt, setFirstCollectedAt] = useState('');
  const [bucketMinutes, setBucketMinutes] = useState(10);
  const [historyVersion, setHistoryVersion] = useState(0);
  const [historyError, setHistoryError] = useState('');
  const [historyLoading, setHistoryLoading] = useState(false);
  const [communityModal, setCommunityModal] = useState(false);
  const [latestFor, setLatestFor] = useState<string | null>(null);
  const [communityMode, setCommunityMode] = useState<'v2c' | 'v3'>('v2c');
  const [communityValue, setCommunityValue] = useState('guardiumsnmp');
  const [v3Username, setV3Username] = useState('');
  const [v3AuthProto, setV3AuthProto] = useState<'SHA' | 'MD5'>('SHA');
  const [v3AuthPass, setV3AuthPass] = useState('');
  const [v3PrivProto, setV3PrivProto] = useState<'AES' | 'DES'>('AES');
  const [v3PrivPass, setV3PrivPass] = useState('');
  const [useSavedProfile, setUseSavedProfile] = useState(true);
  const [cliPassword, setCliPassword] = useState('');
  const [communitySaving, setCommunitySaving] = useState(false);
  const [communityError, setCommunityError] = useState('');
  const sortedDevices = useMemo(() => [...devices].sort((a, b) => a.cm_ip.localeCompare(b.cm_ip) || a.host.localeCompare(b.host)), [devices]);
  const deviceStatusLabel = (status: string) => (status === 'up' ? t('healthC.snmp.statusUp') : status === 'down' ? t('healthC.snmp.statusDown') : t('healthC.snmp.statusOther'));
  const bufferMetricLabel = (metric: string) => (metric === bufferPIDMetric ? t('healthC.snmp.bufferPidMetric') : metric);
  const metricOptions = useMemo(() => {
    const known = new Set(knownMetricOptions.map((option) => option.key));
    const extra = new Set<string>();
    sortedDevices.forEach((device) => Object.keys(device.metrics || {}).forEach((key) => { if (!known.has(key)) extra.add(key); }));
    return [
      ...knownMetricOptions.map((option) => ({ key: option.key, label: t(option.labelKey), unit: option.unit })),
      ...Array.from(extra).sort().map((key) => ({ key, label: key.replace(/_/g, ' '), unit: '' })),
    ];
  }, [sortedDevices, t]);
  const selected = sortedDevices.find((device) => `${device.cm_ip}:${device.host}` === selectedKey) || sortedDevices.find((device) => deviceKey(device) === selectedSeriesDevices[0]) || sortedDevices[0];
  const visibleDevices = sortedDevices.filter((device) => `${device.host} ${device.ip} ${device.cm_ip} ${device.unit_type}`.toLocaleLowerCase('tr-TR').includes(deviceSearch.toLocaleLowerCase('tr-TR')));
  const chartDevices = sortedDevices.filter((device) => selectedSeriesDevices.includes(deviceKey(device)));
  const bufferDeviceQueryKey = chartDevices.map(deviceKey).join('\n');
  const chartMetrics = metricOptions.filter((option) => selectedSeriesMetrics.includes(option.key));
  const bufferMetricOptions = useMemo(() => {
    const columns = new Set<string>(['Free Buffer Space', bufferPIDMetric]);
    Object.values(bufferHistory).forEach((result) => result.columns.forEach((column) => {
      if (!['Timestamp', 'TID', 'Sniffer Process ID'].includes(column) && result.history.some((sample) => bufferNumber(sample.fields?.[column]) !== null)) columns.add(column);
    }));
    return Array.from(columns);
  }, [bufferHistory]);
  const activeBufferMetrics = selectedBufferMetrics;
  const snmpSeries = chartDevices.flatMap((device, deviceIndex) => chartMetrics.map((option, metricIndex) => ({
    key: `s${deviceIndex}_${metricIndex}`,
    label: `SNMP ${option.label} (${device.host})`,
    unit: option.unit,
    device: deviceKey(device),
    metric: option.key,
    source: 'snmp' as const,
  })));
  const buffSeries = chartDevices.flatMap((device, deviceIndex) => activeBufferMetrics.map((metric, metricIndex) => ({
    key: `b${deviceIndex}_${metricIndex}`,
    label: `Buff Usage ${bufferMetricLabel(metric)} (${device.host})`,
    unit: metric.startsWith('%') ? '%' : '',
    device: deviceKey(device),
    metric,
    source: 'buffer' as const,
  })));
  const chartSeries = [...snmpSeries, ...buffSeries];
  const seriesCount = chartSeries.length;
  const bufferBucketMinutes = Math.max(1, ...chartDevices.map((device) => bufferHistory[deviceKey(device)]?.bucket_minutes || 1));

  useEffect(() => {
    const timer = window.setTimeout(() => setRequestedZoomWindow(zoomWindow), 220);
    return () => window.clearTimeout(timer);
  }, [zoomWindow?.from, zoomWindow?.to]);

  // Query window: zoom if any, else the custom range. For a custom range the server gets "1y" + from/to (the server treats from/to as authoritative).
  const queryWindow = requestedZoomWindow || (timeRange === 'custom' ? customWindow : null);
  const apiRange = timeRange === 'custom' ? '1y' : timeRange;
  const seriesQuery = useMemo(() => {
    const query = new URLSearchParams({ view: 'series', range: apiRange });
    selectedSeriesDevices.forEach((key) => query.append('device', key));
    selectedSeriesMetrics.forEach((key) => query.append('metric', key));
    if (queryWindow) {
      query.set('from', new Date(queryWindow.from).toISOString());
      query.set('to', new Date(queryWindow.to).toISOString());
    }
    return query;
  }, [selectedSeriesDevices, selectedSeriesMetrics, apiRange, queryWindow?.from, queryWindow?.to]);

  useEffect(() => {
    const valid = new Set(sortedDevices.map(deviceKey));
    setSelectedSeriesDevices((current) => {
      const kept = current.filter((key) => valid.has(key));
      if (kept.length) return kept.length === current.length ? current : kept;
      const initial = sortedDevices.find((device) => /collector/i.test(device.unit_type)) || sortedDevices[0];
      return initial ? [deviceKey(initial)] : [];
    });
  }, [devices]);

  useEffect(() => {
    if (!communityModal || !selected) return;
    let cancelled = false;
    const query = new URLSearchParams({ cm_ip: selected.cm_ip, ip: selected.ip });
    fetch(`/api/v1/guardium/health/snmp/community?${query}`, { credentials: 'same-origin' })
      .then((response) => response.ok ? response.json() : null)
      .then((current) => {
        if (cancelled || !current) return;
        setCommunityMode(current.version === 'v3' ? 'v3' : 'v2c');
        setCommunityValue(current.community_default || 'guardiumsnmp');
        setV3Username(current.username || '');
        setV3AuthProto(current.auth_proto === 'MD5' ? 'MD5' : 'SHA');
        setV3PrivProto(current.priv_proto === 'DES' ? 'DES' : 'AES');
      }).catch(() => {});
    return () => { cancelled = true; };
  }, [communityModal, selected?.cm_ip, selected?.ip]);

  const submitCommunityUpdate = async () => {
    if (!selected || communitySaving) return;
    setCommunitySaving(true);
    setCommunityError('');
    try {
      // If the device's SSH key is not confirmed (409), the fingerprint is requested; once confirmed, the CLI step is repeated with the fingerprint.
      const result = await withSSHHostKeyConfirm(
        (fp?: string) =>
          fetchWithRetry<CommunityApplyResult>('/api/v1/guardium/health/snmp/community', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({
              cm_ip: selected.cm_ip,
              host: selected.host,
              ip: selected.ip,
              version: communityMode,
              apply_to_device: true,
              use_saved_profile: useSavedProfile,
              cli_password: cliPassword,
              host_key_fingerprint: fp,
              ...(communityMode === 'v3'
                ? { v3_username: v3Username, v3_auth_proto: v3AuthProto, v3_auth_password: v3AuthPass, v3_priv_proto: v3PrivProto, v3_priv_password: v3PrivPass }
                : { community: communityValue }),
            }),
            timeoutMs: 180_000,
            maxRetries: 0,
          }),
        sshHostKeyPromptOfResult,
        t,
        ask,
        selected.ip ? `${selected.ip}:22` : ''
      );
      let errorData: { error?: string } | null = null;
      if (!result.ok) {
        try { errorData = JSON.parse(result.error || '{}'); } catch { /* plain-text API error */ }
        throw new Error(errorData?.error || result.error || t('healthC.snmp.updateFailed'));
      }
      const verified = result.data?.get_verified ?? (result.data?.device?.status === 'up');
      toast(verified ? t('healthC.snmp.appliedVerified') : (result.data?.message || t('healthC.snmp.appliedUnverified')), verified ? 'success' : 'warning');
      setV3AuthPass('');
      setV3PrivPass('');
      setCliPassword('');
      setCommunityModal(false);
      setHistoryVersion((version) => version + 1);
      if (onRefresh) void onRefresh().catch(() => toast(t('healthC.snmp.refreshFailed'), 'warning'));
    } catch (error) {
      setCommunityError((error instanceof Error && error.message) || t('healthC.snmp.updateFailed'));
    } finally {
      setCommunitySaving(false);
    }
  };

  useEffect(() => {
    if (selectedSeriesDevices.length === 0 || chartMetrics.length === 0 || seriesCount > 12) {
      setHistory([]);
      return;
    }
    let cancelled = false;
    const controller = new AbortController();
    const load = async () => {
      setHistoryLoading(true);
      setHistoryError('');
      try {
        const response = await fetch(`/api/v1/guardium/health/snmp?${seriesQuery}`, { credentials: 'same-origin', cache: 'no-store', signal: controller.signal });
        if (!response.ok) throw new Error(t('healthC.snmp.historyFailedHttp', { code: response.status }));
        const result = localizeApiBody(await response.json()) as GuardiumSNMPResponse;
        if (!cancelled) {
          setHistory(Array.isArray(result.history) ? result.history : []);
          setFirstCollectedAt(result.first_collected_at || '');
          setBucketMinutes(result.bucket_minutes || 10);
        }
      } catch (error) {
        if (!cancelled) setHistoryError((error instanceof Error && error.message) || t('healthC.snmp.historyFailed'));
      } finally {
        if (!cancelled) setHistoryLoading(false);
      }
    };
    void load();
    return () => { cancelled = true; controller.abort(); };
  }, [seriesQuery, seriesCount, historyVersion, snmpRefreshKey]);

  useEffect(() => {
    if (selectedSeriesDevices.length === 0 || seriesCount > 12) {
      setBufferHistory({});
      return;
    }
    const controller = new AbortController();
    setBufferLoading(true);
    setBufferError('');
    void Promise.allSettled(chartDevices.map(async (device) => {
      const query = new URLSearchParams({ cm_ip: device.cm_ip, device_host: device.host, range: apiRange });
      if (queryWindow) {
        query.set('from', new Date(queryWindow.from).toISOString());
        query.set('to', new Date(queryWindow.to).toISOString());
      }
      const response = await fetch(`/api/v1/guardium/health/buffer-usage?${query}`, { credentials: 'same-origin', cache: 'no-store', signal: controller.signal });
      if (!response.ok) throw new Error(t('healthC.snmp.bufferFailedHttp', { code: response.status }));
      return [deviceKey(device), localizeApiBody(await response.json()) as BufferResponse] as const;
    })).then((results) => {
      if (controller.signal.aborted) return;
      const available = results.flatMap((result) => result.status === 'fulfilled' ? [result.value] : []);
      const failed = results.flatMap((result, index) => result.status === 'rejected' ? [chartDevices[index].host] : []);
      setBufferHistory(Object.fromEntries(available));
      setBufferError(failed.length ? t('healthC.snmp.bufferFailedHosts', { hosts: failed.join(', ') }) : '');
    }).finally(() => {
      if (!controller.signal.aborted) setBufferLoading(false);
    });
    return () => controller.abort();
  }, [bufferDeviceQueryKey, apiRange, refreshKey, queryWindow?.from, queryWindow?.to]);

  const chartData = useMemo(() => {
    const rows = new Map<number, Record<string, number | string>>();
    const bounds = new Map<string, { min: number; max: number }>();
    history.forEach((sample) => {
      const at = new Date(sample.collected_at).getTime();
      if (!Number.isFinite(at)) return;
      const device = deviceKey(sample);
      const row = rows.get(at) || { at };
      const matching = snmpSeries.filter((series) => series.device === device);
      if (sample.status !== 'up') {
        matching.forEach((series) => { row[`missing:${series.key}`] = 1; });
        rows.set(at, row);
        return;
      }
      matching.forEach((series) => {
        const value = sample.metrics?.[series.metric];
        if (value === undefined || !Number.isFinite(value)) {
          row[`missing:${series.key}`] = 1;
          return;
        }
        const key = series.key;
        row[`raw:${key}`] = value;
        const existing = bounds.get(key);
        bounds.set(key, existing ? { min: Math.min(existing.min, value), max: Math.max(existing.max, value) } : { min: value, max: value });
      });
      rows.set(at, row);
    });

    Object.entries(bufferHistory).forEach(([collector, response]) => {
      response.history.forEach((sample) => {
        // Guardium's report Timestamp, persisted as report_time, is the source
        // clock. The API's collected_at is only a graph downsampling bucket.
        const at = new Date(sample.report_time || sample.collected_at).getTime();
        if (!Number.isFinite(at)) return;
        const row = rows.get(at) || { at };
        buffSeries.filter((series) => series.device === collector).forEach((series) => {
          const value = bufferNumber(sample.fields?.[series.metric]);
          if (value === null) {
            row[`missing:${series.key}`] = 1;
            return;
          }
          row[`raw:${series.key}`] = value;
          const existing = bounds.get(series.key);
          bounds.set(series.key, existing ? { min: Math.min(existing.min, value), max: Math.max(existing.max, value) } : { min: value, max: value });
        });
        rows.set(at, row);
      });
      // A PID change flips the persistent 0/1 level at its exact report time.
      // Include events between sampled buckets so the step changes at the
      // source timestamp rather than at the next summary point.
      let pidLevel = response.pid_initial_state === 1 ? 1 : 0;
      if (response.pid_initial_known && response.from) {
        const startAt = new Date(response.from).getTime();
        if (Number.isFinite(startAt)) {
          buffSeries.filter((series) => series.device === collector && series.metric === bufferPIDMetric).forEach((series) => {
            const row = rows.get(startAt) || { at: startAt };
            row[`raw:${series.key}`] = pidLevel;
            rows.set(startAt, row);
          });
        }
      }
      (response.pid_change_times || []).forEach((timestamp) => {
        const at = new Date(timestamp).getTime();
        if (!Number.isFinite(at)) return;
        const previousLevel = pidLevel;
        pidLevel = pidLevel === 0 ? 1 : 0;
        buffSeries.filter((series) => series.device === collector && series.metric === bufferPIDMetric).forEach((series) => {
          for (const [offset, value] of [[-1, previousLevel], [0, pidLevel]]) {
            const pointAt = at + offset;
            const row = rows.get(pointAt) || { at: pointAt };
            row[`raw:${series.key}`] = value;
            rows.set(pointAt, row);
          }
          bounds.set(series.key, { min: 0, max: 1 });
        });
      });
    });
    // A missing poll or a long service outage must break the line instead of
    // drawing a straight segment over a period with no measurements. The gap
    // threshold follows the server's bucket: zoomed out, points are one bucket
    // (e.g. 48 min for 30 days) apart; a fixed 90 s broke every segment and the
    // chart showed isolated dots only (2.0.73 lab).
    const gapTTL = (series: { metric: string; source: 'snmp' | 'buffer' }) => series.metric === bufferPIDMetric
      ? Number.POSITIVE_INFINITY
      : Math.max(90_000, 2.5 * 60_000 * (series.source === 'snmp' ? bucketMinutes : bufferBucketMinutes));
    chartSeries.forEach((series) => {
      const key = `raw:${series.key}`;
      const observed = Array.from(rows.entries()).filter(([, row]) => typeof row[key] === 'number' || row[`missing:${series.key}`] === 1).map(([at]) => at).sort((a, b) => a - b);
      const ttl = gapTTL(series);
      for (let index = 1; index < observed.length; index++) {
        if (observed[index] - observed[index - 1] > ttl) {
          const gapAt = observed[index - 1] + ttl + 1;
          if (!rows.has(gapAt)) rows.set(gapAt, { at: gapAt });
        }
      }
    });
    const latest = new Map<string, { at: number; value: number }>();
    return Array.from(rows.values()).sort((a, b) => Number(a.at) - Number(b.at)).map((row) => {
      const at = Number(row.at);
      chartSeries.forEach((series) => {
        if (row[`missing:${series.key}`] === 1) latest.delete(series.key);
        const observed = row[`raw:${series.key}`];
        if (typeof observed === 'number') latest.set(series.key, { at, value: observed });
        const current = latest.get(series.key);
        const ttl = gapTTL(series);
        if (!current || at - current.at > ttl) return;
        const value = current.value;
        row[`raw:${series.key}`] = value;
        row[`observedAt:${series.key}`] = current.at;
        const bound = bounds.get(series.key);
        row[series.key] = normalizeSeries && series.metric !== bufferPIDMetric && bound ? (bound.max === bound.min ? 50 : (value - bound.min) / (bound.max - bound.min) * 100) : value;
      });
      return row;
    });
  }, [history, bufferHistory, selectedSeriesDevices, selectedSeriesMetrics, selectedBufferMetrics, normalizeSeries, bucketMinutes, bufferBucketMinutes]);

  const dataFrom = chartData.length ? Number(chartData[0].at) : 0;
  const dataTo = chartData.length ? Number(chartData[chartData.length - 1].at) : 0;
  const visibleChartData = useMemo(() => (zoomWindow
    ? chartData.filter((row) => Number(row.at) >= zoomWindow.from && Number(row.at) <= zoomWindow.to)
    : chartData), [chartData, zoomWindow?.from, zoomWindow?.to]);
  const plotData = visibleChartData.length > 0 ? visibleChartData : (historyLoading || bufferLoading || panDragRef.current ? chartData : []);
  const plotWindow = visibleChartData.length > 0 ? zoomWindow : null;
  const bufferFirstAt = Math.min(...chartDevices.map((device) => Date.parse(bufferHistory[deviceKey(device)]?.first_collected_at || '')).filter(Number.isFinite));
  // Current ends of the chart's x axis (selection and wheel convert pixels to time with these).
  // Limit for zoom and pan: the selected period (24 hours, 7 days ... 1 year, or custom range).
  const fullWindow = useMemo<ZoomWindow | null>(() => {
    const now = Date.now();
    if (timeRange === 'custom') return customWindow;
    const duration = SNMP_RANGE_MS[timeRange] ?? 0;
    if (duration) return { from: now - duration, to: now };
    const earliest = Math.min(...[Date.parse(firstCollectedAt), bufferFirstAt, dataFrom].filter((value) => Number.isFinite(value) && value > 0));
    return Number.isFinite(earliest) ? { from: earliest, to: Math.max(now, dataTo) } : null;
  }, [timeRange, customWindow?.from, customWindow?.to, firstCollectedAt, bufferFirstAt, dataFrom, dataTo]);
  // Without zoom the visible range is the whole selected period (not the data extent): after zooming out it is correct even before new data arrives, and
  // the x axis, selection and wheel all use the same ends.
  const dataWindow = dataFrom && dataTo && dataTo > dataFrom ? { from: dataFrom, to: dataTo } : null;
  const displayedWindow = zoomWindow || fullWindow || dataWindow;
  const plotDomain: ZoomWindow | null = plotWindow || fullWindow || dataWindow;
  // The latest view is kept in a ref so event listeners (wheel, drag) are not rebound on every draw.
  const viewRef = useRef<{ displayed: ZoomWindow | null; full: ZoomWindow | null; domain: ZoomWindow | null }>({ displayed: null, full: null, domain: null });
  viewRef.current = { displayed: displayedWindow, full: fullWindow, domain: plotDomain };

  const clampWindow = (from: number, span: number, full: ZoomWindow): ZoomWindow => {
    const start = Math.max(full.from, Math.min(full.to - span, from));
    return { from: start, to: start + span };
  };
  // zoomBy: multiplies the visible range by factor (<1 zooms in); the anchor point (0-1) stays in place. Zoom is cleared on reaching the whole period.
  const zoomBy = (factor: number, anchor = 0.5) => {
    const { displayed, full } = viewRef.current;
    if (!displayed) return;
    const bounds = full || displayed;
    const span = displayed.to - displayed.from;
    const fullSpan = bounds.to - bounds.from;
    const nextSpan = Math.max(2 * 60_000, Math.min(fullSpan, span * factor));
    if (nextSpan >= fullSpan) { setZoomWindow(null); return; }
    setZoomWindow(clampWindow(displayed.from + anchor * span - anchor * nextSpan, nextSpan, bounds));
  };
  // panBy: shifts the visible range by fraction of its width (negative: toward the past).
  const panBy = (fraction: number) => {
    const { displayed, full } = viewRef.current;
    if (!displayed || !full) return;
    const span = displayed.to - displayed.from;
    if (span >= full.to - full.from) return;
    setZoomWindow(clampWindow(displayed.from + fraction * span, span, full));
  };
  const zoomByRef = useRef(zoomBy);
  const panByRef = useRef(panBy);
  zoomByRef.current = zoomBy;
  panByRef.current = panBy;

  // Plot area (excluding axes) in screen coordinates.
  const plotRect = (): DOMRect | null => {
    const grid = chartWrapperRef.current?.querySelector('.recharts-cartesian-grid');
    const rect = grid?.getBoundingClientRect();
    return rect && rect.width > 10 ? rect : null;
  };
  const wheelHintRef = useRef<HTMLDivElement>(null);
  const wheelHintTimer = useRef<number | undefined>(undefined);

  // Wheel: plain wheel scrolls the page (the chart does not swallow scrolling; a short hint shows over it). Ctrl/Cmd + wheel or two-finger
  // pinch zooms keeping the time under the cursor fixed; Shift + wheel or horizontal scroll pans in time. Wheel events arriving in one frame
  // are merged (the chart redraws at most once per frame).
  const hasDevices = sortedDevices.length > 0;
  useEffect(() => {
    const element = chartWrapperRef.current;
    if (!element) return;
    let frame = 0;
    let pendingZoom = 0;
    let pendingPan = 0;
    let anchor = 0.5;
    const flush = () => {
      frame = 0;
      if (pendingZoom) zoomByRef.current(Math.exp(Math.max(-600, Math.min(600, pendingZoom)) / 500), anchor);
      if (pendingPan) panByRef.current(pendingPan / 600);
      pendingZoom = 0;
      pendingPan = 0;
    };
    const onWheel = (event: WheelEvent) => {
      const horizontal = Math.abs(event.deltaX) > Math.abs(event.deltaY);
      if (!event.ctrlKey && !event.metaKey && !event.shiftKey && !horizontal) {
        const hint = wheelHintRef.current;
        if (hint) {
          hint.style.opacity = '1';
          window.clearTimeout(wheelHintTimer.current);
          wheelHintTimer.current = window.setTimeout(() => { hint.style.opacity = '0'; }, 1400);
        }
        return;
      }
      if (!viewRef.current.displayed) return;
      event.preventDefault();
      const unit = event.deltaMode === 1 ? 16 : event.deltaMode === 2 ? 400 : 1;
      if (event.ctrlKey || event.metaKey) {
        const rect = plotRect() || element.getBoundingClientRect();
        anchor = Math.max(0, Math.min(1, (event.clientX - rect.left) / Math.max(rect.width, 1)));
        pendingZoom += event.deltaY * unit;
      } else {
        pendingPan += (horizontal ? event.deltaX : event.deltaY) * unit;
      }
      if (!frame) frame = window.requestAnimationFrame(flush);
    };
    element.addEventListener('wheel', onWheel, { passive: false });
    return () => {
      element.removeEventListener('wheel', onWheel);
      if (frame) window.cancelAnimationFrame(frame);
      window.clearTimeout(wheelHintTimer.current);
    };
  }, [hasDevices]);

  // Range selection: the range dragged with the left button is converted from pixels to time and drawn in an overlay above the chart (the chart is not redrawn
  // on every move, the selection does not snap to a data point, and it continues even if the cursor leaves the chart). On release it zooms to the selected range.
  const selectionRef = useRef<{ startX: number; lastX: number; rect: DOMRect; domain: ZoomWindow } | null>(null);
  const selectionBoxRef = useRef<HTMLDivElement>(null);
  const selectionLabelRef = useRef<HTMLSpanElement>(null);
  const selectionTime = (x: number, selection: { rect: DOMRect; domain: ZoomWindow }) =>
    selection.domain.from + Math.max(0, Math.min(1, (x - selection.rect.left) / selection.rect.width)) * (selection.domain.to - selection.domain.from);
  const drawSelection = () => {
    const selection = selectionRef.current;
    const box = selectionBoxRef.current;
    const wrapper = chartWrapperRef.current;
    if (!box || !wrapper) return;
    if (!selection) { box.style.display = 'none'; return; }
    const outer = wrapper.getBoundingClientRect();
    const left = Math.min(selection.startX, selection.lastX);
    const right = Math.max(selection.startX, selection.lastX);
    box.style.display = 'block';
    box.style.left = `${left - outer.left - wrapper.clientLeft}px`;
    box.style.width = `${Math.max(1, right - left)}px`;
    box.style.top = `${selection.rect.top - outer.top - wrapper.clientTop}px`;
    box.style.height = `${selection.rect.height}px`;
    if (selectionLabelRef.current) {
      const from = selectionTime(left, selection);
      const to = selectionTime(right, selection);
      selectionLabelRef.current.textContent = `${formatDateTime(new Date(from))} – ${formatDateTime(new Date(to))}`;
    }
  };

  const onChartPointerDown = (event: ReactPointerEvent<HTMLDivElement>) => {
    if (event.button === 2) {
      if (!displayedWindow) return;
      event.preventDefault();
      panDragRef.current = { startX: event.clientX, window: displayedWindow, latest: displayedWindow };
      event.currentTarget.setPointerCapture(event.pointerId);
      return;
    }
    if (event.button !== 0 || !plotDomain || plotDomain.to <= plotDomain.from) return;
    const rect = plotRect();
    if (!rect || event.clientX < rect.left || event.clientX > rect.right || event.clientY < rect.top || event.clientY > rect.bottom) return;
    event.preventDefault();
    selectionRef.current = { startX: event.clientX, lastX: event.clientX, rect, domain: plotDomain };
    event.currentTarget.setPointerCapture(event.pointerId);
    drawSelection();
  };

  const onChartPointerMove = (event: ReactPointerEvent<HTMLDivElement>) => {
    const selection = selectionRef.current;
    if (selection) {
      selection.lastX = Math.max(selection.rect.left, Math.min(selection.rect.right, event.clientX));
      drawSelection();
      return;
    }
    const drag = panDragRef.current;
    if (!drag) return;
    event.preventDefault();
    const span = drag.window.to - drag.window.from;
    const bounds = viewRef.current.full;
    const rect = plotRect() || event.currentTarget.getBoundingClientRect();
    const shift = (event.clientX - drag.startX) / Math.max(rect.width, 1) * span;
    drag.latest = bounds && span < bounds.to - bounds.from ? clampWindow(drag.window.from - shift, span, bounds) : drag.window;
    setZoomWindow(drag.latest);
  };

  const onChartPointerUp = (event: ReactPointerEvent<HTMLDivElement>) => {
    if (event.currentTarget.hasPointerCapture(event.pointerId)) event.currentTarget.releasePointerCapture(event.pointerId);
    const selection = selectionRef.current;
    if (selection) {
      selectionRef.current = null;
      drawSelection();
      if (event.type === 'pointercancel' || Math.abs(selection.lastX - selection.startX) < 5) return;
      const from = selectionTime(Math.min(selection.startX, selection.lastX), selection);
      const to = selectionTime(Math.max(selection.startX, selection.lastX), selection);
      if (to - from < 60_000) return;
      const next = { from, to };
      setZoomWindow(next);
      setRequestedZoomWindow(next);
      return;
    }
    const drag = panDragRef.current;
    if (!drag) return;
    panDragRef.current = null;
    if (Math.abs(event.clientX - drag.startX) > 3) setRequestedZoomWindow(drag.latest);
  };

  // Position bar: the whole selected period and the visible range inside it. The visible box is draggable; clicking the bar moves the range there.
  const navigatorRef = useRef<{ offset: number; rect: DOMRect } | null>(null);
  const navigatorAt = (x: number, rect: DOMRect, full: ZoomWindow) => full.from + Math.max(0, Math.min(1, (x - rect.left) / Math.max(rect.width, 1))) * (full.to - full.from);
  const onNavigatorPointerDown = (event: ReactPointerEvent<HTMLDivElement>) => {
    const { displayed, full } = viewRef.current;
    if (event.button !== 0 || !displayed || !full) return;
    event.preventDefault();
    const rect = event.currentTarget.getBoundingClientRect();
    const at = navigatorAt(event.clientX, rect, full);
    const span = displayed.to - displayed.from;
    const inside = at >= displayed.from && at <= displayed.to;
    navigatorRef.current = { offset: inside ? at - displayed.from : span / 2, rect };
    if (!inside && span < full.to - full.from) setZoomWindow(clampWindow(at - span / 2, span, full));
    event.currentTarget.setPointerCapture(event.pointerId);
  };
  const onNavigatorPointerMove = (event: ReactPointerEvent<HTMLDivElement>) => {
    const drag = navigatorRef.current;
    const { displayed, full } = viewRef.current;
    if (!drag || !displayed || !full) return;
    const span = displayed.to - displayed.from;
    if (span >= full.to - full.from) return;
    setZoomWindow(clampWindow(navigatorAt(event.clientX, drag.rect, full) - drag.offset, span, full));
  };
  const onNavigatorPointerUp = (event: ReactPointerEvent<HTMLDivElement>) => {
    navigatorRef.current = null;
    if (event.currentTarget.hasPointerCapture(event.pointerId)) event.currentTarget.releasePointerCapture(event.pointerId);
  };

  const exportQuery = new URLSearchParams(seriesQuery);
  exportQuery.set('format', 'csv');
  if (displayedWindow) {
    exportQuery.set('from', new Date(displayedWindow.from).toISOString());
    exportQuery.set('to', new Date(displayedWindow.to).toISOString());
  }

  const rangeLabel = (range: TimeRange) => (range === '1y' ? t('healthC.snmp.range1y') : range === '24h' ? t('healthC.snmp.range24h') : range === '7d' ? t('healthC.snmp.range7d') : range === '30d' ? t('healthC.snmp.range30d') : range === 'custom' ? t('healthC.snmp.rangeCustom') : t('healthC.snmp.range90d'));
  const pickRange = (range: TimeRange) => {
    setZoomWindow(null); setRequestedZoomWindow(null); setTimeRange(range);
    if (range === 'custom' && !customFrom) {
      // Default custom range: the currently shown range (or the last 24 hours).
      const win = displayedWindow || { from: Date.now() - 24 * 60 * 60_000, to: Date.now() };
      setCustomFrom(toZonedInput(win.from, timeZone)); setCustomTo(toZonedInput(win.to, timeZone));
    }
  };
  const openCommunity = () => { setCommunityMode('v2c'); setCommunityValue('guardiumsnmp'); setV3AuthPass(''); setV3PrivPass(''); setCliPassword(''); setUseSavedProfile(true); setCommunityModal(true); setCommunityError(''); };
  const buffCsvHref = (device: GuardiumSNMPDevice) => {
    const query = new URLSearchParams({ cm_ip: device.cm_ip, device_host: device.host, range: apiRange, format: 'csv' });
    if (displayedWindow) {
      query.set('from', new Date(displayedWindow.from).toISOString());
      query.set('to', new Date(displayedWindow.to).toISOString());
    }
    return `/api/v1/guardium/health/buffer-usage?${query}`;
  };
  const latestDevice = chartDevices.find((device) => deviceKey(device) === latestFor) || null;
  const latestResult = latestDevice ? bufferHistory[deviceKey(latestDevice)] : undefined;
  const deviceTone = (status: string) => (status === 'up' ? 'ok' : status === 'down' ? 'danger' : 'neutral') as 'ok' | 'danger' | 'neutral';
  const limitReached = (extra: number) => seriesCount + extra > 12;

  return (
    <section className="space-y-3" aria-labelledby="guardium-snmp-title">
      <h3 id="guardium-snmp-title" className="sr-only">{t('healthC.snmp.title')}</h3>
      <Toolbar
        segmented={lead}
        filters={
          <>
            <InfoHint text={t('healthC.snmp.descriptionInfo')} guide="integrations/guardium/health/" testId="snmp-monitor-hint" />
          </>
        }
        actions={
          sortedDevices.length > 0 ? (
            <RowActions
              menuLabel={t('healthC.snmp.moreActions')}
              testId="snmp-actions"
              items={[
                { id: 'snmp-csv', label: t('healthC.snmp.snmpCsv'), icon: Download, href: `/api/v1/guardium/health/snmp?${exportQuery}`, download: 'guardium-snmp-history.csv', hidden: snmpSeries.length === 0 },
                ...chartDevices.map((device) => ({ id: `buff-csv-${deviceKey(device)}`, label: t('healthC.snmp.buffCsv', { host: device.host }), icon: Download, href: buffCsvHref(device), download: `buff-usage-${device.host}.csv`, testId: 'snmp-buff-csv' })),
                ...chartDevices.map((device) => ({ id: `buff-latest-${deviceKey(device)}`, label: t('healthC.snmp.buffLatestTitle', { host: device.host }), icon: Table2, hidden: !bufferHistory[deviceKey(device)], onSelect: () => setLatestFor(deviceKey(device)), testId: 'snmp-buff-latest' })),
                { id: 'update-get', label: t('healthC.snmp.updateGet'), icon: KeyRound, hidden: !selected || !canConfigure, onSelect: openCommunity },
              ]}
            />
          ) : undefined
        }
      />

      {sortedDevices.length === 0 ? (
        <Panel><EmptyState title={t('healthC.snmp.emptyDevices')} /></Panel>
      ) : (
        <>
          <div className="flex gap-2 overflow-x-auto pb-1" aria-label={t('healthC.snmp.devicesAria')}>
            {sortedDevices.map((device) => {
              const key = `${device.cm_ip}:${device.host}`;
              const active = !!selected && `${selected.cm_ip}:${selected.host}` === key;
              return (
                <button key={key} type="button" aria-pressed={active} onClick={() => { setSelectedKey(key); setSelectedSeriesDevices([deviceKey(device)]); }} className={`group min-w-44 shrink-0 cursor-pointer rounded-md border px-3 py-2 text-left transition-colors ${active ? 'border-primary/60 bg-primary/10' : 'border-border bg-surface hover:border-border-strong hover:bg-surface-2'}`}>
                  <span className="flex items-center justify-between gap-2">
                    <span className="truncate text-sm font-medium text-foreground">{device.host}</span>
                    <StatusBadge tone={deviceTone(device.status)} label={deviceStatusLabel(device.status)} />
                  </span>
                  <span className="mt-1 block whitespace-nowrap text-xs text-muted">{t('healthC.snmp.deviceCardUsage', { cpu: formatMetric(device.metrics?.cpu_used_percent, '%'), ram: formatMetric(device.metrics?.memory_used_percent, '%') })}</span>
                  {device.status !== 'up' && device.details?.warning_code === 'guardium_snmp_p230_firewall' && <StatusBadge className="mt-1" tone="warn" label={t('healthC.snmp.p230Warning')} />}
                </button>
              );
            })}
          </div>

          {selected && (
            <>
              <KpiRow className="grid-cols-2 sm:grid-cols-3 lg:grid-cols-6" testId="snmp-stats">
                {(() => {
                  // Percentages are fullness (used / total); the free amount is shown too, so "98%" is never read as free space.
                  const m = selected.metrics || {};
                  const memFree = m.memory_total_bytes !== undefined && m.memory_used_bytes !== undefined ? m.memory_total_bytes - m.memory_used_bytes : undefined;
                  const freeOf = (free: number | undefined, total?: number) => free === undefined || !Number.isFinite(free) ? ''
                    : total !== undefined && Number.isFinite(total) ? t('healthC.snmp.statFreeOf', { free: fmtBytes(free), total: fmtBytes(total) }) : t('healthC.snmp.statFree', { free: fmtBytes(free) });
                  const tiles: Array<[string, string, string]> = [
                    [t('healthC.snmp.statCpu'), formatMetric(m.cpu_used_percent, '%'), ''],
                    [t('healthC.snmp.statMemory'), formatMetric(m.memory_used_percent, '%'), freeOf(memFree)],
                    [t('healthC.snmp.statRootDisk'), formatMetric(m.root_disk_used_percent, '%'), freeOf(m.root_disk_free_kb !== undefined ? m.root_disk_free_kb * 1024 : undefined)],
                    [t('healthC.snmp.statVarDisk'), formatMetric(m.var_disk_used_percent, '%'), freeOf(m.var_disk_free_kb !== undefined ? m.var_disk_free_kb * 1024 : undefined)],
                    [t('healthC.snmp.statSessions'), formatMetric(m.open_sessions, ''), ''],
                    [t('healthC.snmp.statSnifferMemory'), formatMetric(m.sniffer_memory_kb, 'KB'), ''],
                  ];
                  return tiles.map(([label, value, sub]) => <Kpi key={label} compact label={label} value={value} sub={sub || undefined} />);
                })()}
              </KpiRow>
              <MetaList
                className="px-1"
                items={[
                  { label: t('healthC.snmp.colState'), value: <StatusBadge tone={deviceTone(selected.status)} label={deviceStatusLabel(selected.status)} title={selected.status !== 'up' ? selected.error : undefined} /> },
                  { label: t('healthC.snmp.colUnit'), value: selected.unit_type },
                  { label: t('healthC.snmp.colIp'), value: selected.ip },
                  { label: t('healthC.snmp.colLastRead'), value: formatDateTime(selected.collected_at) },
                  { label: t('healthC.snmp.memTotal'), value: fmtBytes(selected.metrics?.memory_total_bytes ?? NaN), hidden: selected.metrics?.memory_total_bytes === undefined },
                  { label: t('healthC.snmp.colError'), value: <span className="block max-w-[420px] truncate" title={selected.error}>{selected.error}</span>, hidden: selected.status === 'up' || !selected.error },
                ]}
              />
              {selected.status !== 'up' && selected.details?.warning_code === 'guardium_snmp_p230_firewall' && (
                <Notice variant="strip" tone="warn" role="alert">
                  <Notice tone="warn"><span className="font-medium">{t('healthC.snmp.patchAlertTitle')}</span> {selected.details.warning}</Notice>
                  <a href="https://www.ibm.com/support/pages/node/7285635" target="_blank" rel="noopener noreferrer" className="ml-5 inline-flex items-center gap-1 text-sm text-primary hover:underline">{t('healthC.snmp.ibmPatchNote')}<ExternalLink className="h-3 w-3" /></a>
                </Notice>
              )}
            </>
          )}

          <Panel
            title={t('healthC.snmp.seriesTitle')}
            info={t('healthC.snmp.retentionNote')}
            rule
            actions={
              <div className="flex flex-wrap items-center gap-2">
                <SegmentedFilter
                  label={t('healthC.snmp.rangeLabel')}
                  value={timeRange}
                  onChange={(v) => pickRange(v as TimeRange)}
                  options={(['24h', '7d', '30d', '90d', '1y', 'custom'] as TimeRange[]).map((range) => ({ id: range, label: rangeLabel(range), testId: `snmp-range-${range}` }))}
                />
                {zoomWindow && <Button variant="secondary" size="sm" onClick={() => { setZoomWindow(null); setRequestedZoomWindow(null); }}>{t('healthC.snmp.resetZoom')}</Button>}
              </div>
            }
          >
            <div className="space-y-2">
              <MetaList
                testId="snmp-series-meta"
                items={[
                  { label: t('healthC.snmp.metaSeries'), value: seriesCount },
                  { label: t('healthC.snmp.metaSnmpBucket'), value: t('healthC.snmp.minutes', { n: bucketMinutes }) },
                  { label: t('healthC.snmp.metaBuffBucket'), value: t('healthC.snmp.minutes', { n: bufferBucketMinutes }) },
                  { label: t('healthC.snmp.metaFirstRecord'), value: firstCollectedAt ? formatDateTime(firstCollectedAt) : '—' },
                ]}
              />
              {timeRange === 'custom' && (
                <div className="flex flex-wrap items-center gap-2 text-sm" data-testid="snmp-custom-range">
                  <label className="flex items-center gap-1.5 text-xs text-muted">{t('healthC.snmp.customFrom')}
                    <input type="datetime-local" value={customFrom} onChange={(e) => setCustomFrom(e.target.value)} className="h-8 rounded-md border border-border-strong bg-background px-2 text-sm text-foreground" /></label>
                  <label className="flex items-center gap-1.5 text-xs text-muted">{t('healthC.snmp.customTo')}
                    <input type="datetime-local" value={customTo} onChange={(e) => setCustomTo(e.target.value)} className="h-8 rounded-md border border-border-strong bg-background px-2 text-sm text-foreground" /></label>
                  <Button variant="secondary" size="sm" data-testid="snmp-custom-apply" onClick={() => {
                    const from = fromZonedInput(customFrom, timeZone);
                    const to = fromZonedInput(customTo, timeZone);
                    const now = Date.now();
                    if (!from || !to || from.getTime() >= to.getTime()) { setCustomError(t('healthC.snmp.customInvalid')); return; }
                    setCustomError('');
                    setZoomWindow(null); setRequestedZoomWindow(null);
                    setCustomWindow({ from: from.getTime(), to: Math.min(to.getTime(), now) });
                  }}>{t('healthC.snmp.customApply')}</Button>
                  <span className="text-xs text-muted">{t('healthC.snmp.customZone', { zone: timeZone })}</span>
                  {customError && <Notice tone="danger" size="xs" role="alert">{customError}</Notice>}
                </div>
              )}

              <div className="flex flex-wrap items-center gap-2">
                <Picker label={t('healthC.snmp.devicesPanel', { n: selectedSeriesDevices.length })}>
                  <label className="flex items-center gap-2 rounded-md border border-border-strong bg-background px-2"><Search className="h-3.5 w-3.5 text-muted" /><input aria-label={t('healthC.snmp.deviceSearchAria')} value={deviceSearch} onChange={(event) => setDeviceSearch(event.target.value)} placeholder={t('healthC.snmp.deviceSearchPlaceholder')} className="h-8 w-full min-w-0 bg-transparent text-sm text-foreground outline-none" /></label>
                  <div className="mt-2 max-h-56 space-y-0.5 overflow-y-auto">
                    {visibleDevices.map((device) => {
                      const key = deviceKey(device);
                      return <label key={key} className="flex cursor-pointer items-center gap-2 rounded px-1.5 py-1 text-sm hover:bg-surface-2"><input type="checkbox" checked={selectedSeriesDevices.includes(key)} onChange={(event) => {
                        if (event.target.checked && seriesCount + selectedSeriesMetrics.length + selectedBufferMetrics.length > 12) { toast(t('healthC.snmp.seriesLimit'), 'warning'); return; }
                        setSelectedSeriesDevices((current) => event.target.checked ? [...current, key] : current.filter((item) => item !== key));
                      }} /><span className="min-w-0 truncate text-foreground">{device.host}</span><span className="ml-auto shrink-0 text-xs text-muted">{device.ip}</span></label>;
                    })}
                    {visibleDevices.length === 0 && <EmptyState size="sm" title={t('healthC.snmp.noMatchingDevices')} />}
                  </div>
                </Picker>
                <Picker label={t('healthC.snmp.snmpMetricsTitle', { n: selectedSeriesMetrics.length })} wide>
                  <div className="grid max-h-64 grid-cols-1 gap-0.5 overflow-y-auto sm:grid-cols-2">
                    {metricOptions.map((option) => <label key={option.key} className="flex cursor-pointer items-center gap-2 rounded px-1.5 py-1 text-sm hover:bg-surface-2"><input type="checkbox" checked={selectedSeriesMetrics.includes(option.key)} onChange={(event) => {
                      if (event.target.checked && limitReached(selectedSeriesDevices.length)) { toast(t('healthC.snmp.seriesLimit'), 'warning'); return; }
                      setSelectedSeriesMetrics((current) => event.target.checked ? [...current, option.key] : current.filter((item) => item !== option.key));
                    }} /><span className="text-foreground">{option.label}</span><span className="text-xs text-muted">{unitLabel(option.unit)}</span></label>)}
                  </div>
                </Picker>
                <Picker label={t('healthC.snmp.bufferMetricsTitle', { n: selectedBufferMetrics.length })}>
                  <div className="max-h-64 space-y-0.5 overflow-y-auto">
                    {bufferMetricOptions.map((metric) => <label key={metric} className="flex cursor-pointer items-center gap-2 rounded px-1.5 py-1 text-sm hover:bg-surface-2"><input type="checkbox" checked={selectedBufferMetrics.includes(metric)} onChange={(event) => {
                      if (event.target.checked && limitReached(selectedSeriesDevices.length)) { toast(t('healthC.snmp.seriesLimit'), 'warning'); return; }
                      setSelectedBufferMetrics((current) => event.target.checked ? [...current, metric] : current.filter((item) => item !== metric));
                    }} /><span className="text-foreground">{bufferMetricLabel(metric)}</span></label>)}
                  </div>
                </Picker>
                <label className="flex items-center gap-2 text-sm text-foreground"><input type="checkbox" checked={normalizeSeries} onChange={(event) => setNormalizeSeries(event.target.checked)} />{t('healthC.snmp.normalizeShort')}<InfoHint text={t('healthC.snmp.normalizeLabel')} /></label>
              </div>

              <div className="flex flex-wrap items-center justify-between gap-2" data-testid="snmp-chart-toolbar">
                <p className="text-xs font-medium text-foreground" data-testid="snmp-visible-range">{displayedWindow ? t('healthC.snmp.visibleRange', { from: formatDateTime(new Date(displayedWindow.from)), to: formatDateTime(new Date(displayedWindow.to)) }) : ' '}</p>
                <div className="flex items-center gap-1">
                  {([
                    ['snmp-pan-left', t('healthC.snmp.panLeft'), () => panBy(-0.5), ChevronLeft],
                    ['snmp-zoom-in', t('healthC.snmp.zoomIn'), () => zoomBy(0.5), ZoomIn],
                    ['snmp-zoom-out', t('healthC.snmp.zoomOut'), () => zoomBy(2), ZoomOut],
                    ['snmp-pan-right', t('healthC.snmp.panRight'), () => panBy(0.5), ChevronRight],
                  ] as const).map(([testId, label, action, Glyph]) => <Button key={testId} variant="ghost" size="icon-sm" data-testid={testId} title={label} aria-label={label} disabled={!displayedWindow} onClick={action}><Glyph className="h-3.5 w-3.5" /></Button>)}
                  <InfoHint text={t('healthC.snmp.pointerHelp')} side="top" testId="snmp-pointer-hint" />
                </div>
              </div>
              <div ref={chartWrapperRef} onPointerDown={onChartPointerDown} onPointerMove={onChartPointerMove} onPointerUp={onChartPointerUp} onPointerCancel={onChartPointerUp} onContextMenu={(event) => event.preventDefault()} className="relative h-60 cursor-crosshair select-none rounded-md border border-border bg-surface p-2 touch-none" aria-label={t('healthC.snmp.chartAria')}>
                {(historyLoading || bufferLoading) && plotData.length > 0 && <StatusBadge className="pointer-events-none absolute right-3 top-3 z-10" tone="running" label={t('healthC.snmp.refreshing')} />}
                <div ref={selectionBoxRef} data-testid="snmp-selection" className="pointer-events-none absolute z-10 hidden border-x-2 border-primary bg-primary/15">
                  <span ref={selectionLabelRef} className="absolute left-1/2 top-1 -translate-x-1/2 whitespace-nowrap rounded bg-surface/95 px-1.5 py-0.5 text-xs font-medium text-foreground" />
                </div>
                <div ref={wheelHintRef} data-testid="snmp-wheel-hint" style={{ opacity: 0 }} className="pointer-events-none absolute left-1/2 top-1/2 z-10 -translate-x-1/2 -translate-y-1/2 rounded-md bg-black/75 px-3 py-2 text-xs text-white transition-opacity duration-300">{t('healthC.snmp.wheelHint')}</div>
                {seriesCount === 0 ? <EmptyState size="sm" className="h-full" title={t('healthC.snmp.pickMetricHint')} /> : plotData.length === 0 ? <EmptyState size="sm" className="h-full" title={historyLoading || bufferLoading ? t('healthC.snmp.loadingFirst') : historyError || bufferError || t('healthC.snmp.noSamples')} /> : (
                  <ResponsiveContainer width="100%" height="100%">
                    <LineChart data={plotData} margin={{ top: 10, right: 16, bottom: 4, left: 4 }}>
                      <CartesianGrid stroke="var(--border)" strokeDasharray="3 3" />
                      <XAxis dataKey="at" type="number" domain={plotDomain ? [plotDomain.from, plotDomain.to] : ['dataMin', 'dataMax']} allowDataOverflow scale="time" minTickGap={28} tick={{ fill: 'var(--muted-foreground)', fontSize: 12 }} tickFormatter={(value) => formatShape(Number(value), { year: false }, intlLocale(), timeZone)} />
                      <YAxis yAxisId="snmp" width={58} tick={{ fill: 'var(--muted-foreground)', fontSize: 12 }} tickFormatter={(value) => normalizeSeries ? `${Number(value).toFixed(0)}%` : formatMetric(Number(value), '')} />
                      {!normalizeSeries && buffSeries.some((series) => series.metric !== bufferPIDMetric) && <YAxis yAxisId="buffer" orientation="right" width={58} tick={{ fill: 'var(--muted-foreground)', fontSize: 12 }} />}
                      <YAxis yAxisId="event" hide domain={[0, 1]} ticks={[0, 1]} allowDecimals={false} />
                      <Tooltip content={({ active, label, payload }) => {
                        if (!active || !payload?.length) return null;
                        const row = payload[0].payload as Record<string, number | string>;
                        return <div className="max-h-72 min-w-56 overflow-y-auto rounded-lg border border-border bg-surface p-2 text-xs text-foreground shadow-overlay">
                          <p className="mb-2 font-semibold">{formatDateTime(new Date(Number(label)))}</p>
                          {chartSeries.map((series, index) => {
                            const raw = row[`raw:${series.key}`];
                            const observedAt = row[`observedAt:${series.key}`];
                            return <div key={series.key} className="mb-1 flex items-start gap-2"><span className="mt-1 h-2 w-2 shrink-0 rounded-full" style={seriesSwatchStyle(index)} /><span className="min-w-0 flex-1">{series.label}<span className="block text-muted">{typeof observedAt === 'number' ? t('healthC.snmp.tooltipMeasured', { time: formatShape(observedAt, { date: false, time: 'second' }, intlLocale(), timeZone) }) : t('healthC.snmp.tooltipNoData')}</span></span><strong className="shrink-0 tabular-nums">{typeof raw === 'number' ? formatMetric(raw, series.unit) : '—'}</strong></div>;
                          })}
                        </div>;
                      }} />
                      {chartSeries.map((series, index) => <Line key={series.key} yAxisId={series.metric === bufferPIDMetric ? 'event' : normalizeSeries || series.source === 'snmp' ? 'snmp' : 'buffer'} type={series.metric === bufferPIDMetric ? 'stepAfter' : 'monotone'} dataKey={series.key} name={series.label} stroke={seriesColor(index)} strokeDasharray={seriesDash(index)} strokeWidth={2} dot={false} activeDot={{ r: 4 }} connectNulls={false} isAnimationActive={false} />)}
                    </LineChart>
                  </ResponsiveContainer>
                )}
              </div>
              {fullWindow && displayedWindow && fullWindow.to > fullWindow.from && <div
                data-testid="snmp-navigator" role="slider" aria-label={t('healthC.snmp.navigatorAria')} aria-valuemin={fullWindow.from} aria-valuemax={fullWindow.to} aria-valuenow={displayedWindow.from}
                aria-valuetext={t('healthC.snmp.visibleRange', { from: formatDateTime(new Date(displayedWindow.from)), to: formatDateTime(new Date(displayedWindow.to)) })} tabIndex={0}
                onKeyDown={(event) => { if (event.key === 'ArrowLeft') { event.preventDefault(); panBy(-0.25); } else if (event.key === 'ArrowRight') { event.preventDefault(); panBy(0.25); } }}
                onPointerDown={onNavigatorPointerDown} onPointerMove={onNavigatorPointerMove} onPointerUp={onNavigatorPointerUp} onPointerCancel={onNavigatorPointerUp}
                className="relative h-4 cursor-pointer touch-none select-none rounded border border-border bg-surface-2">
                {(() => {
                  const span = fullWindow.to - fullWindow.from;
                  const left = Math.max(0, Math.min(100, (displayedWindow.from - fullWindow.from) / span * 100));
                  const width = Math.max(1.5, Math.min(100 - left, (displayedWindow.to - displayedWindow.from) / span * 100));
                  return <div data-testid="snmp-navigator-thumb" className="absolute inset-y-0 cursor-grab rounded-sm border border-primary bg-primary/30 active:cursor-grabbing" style={{ left: `${left}%`, width: `${width}%` }} />;
                })()}
              </div>}
              {fullWindow && <div className="flex justify-between text-xs text-muted"><span>{formatDateTime(new Date(fullWindow.from))}</span><span>{formatDateTime(new Date(fullWindow.to))}</span></div>}
              {(historyError || bufferError) && chartData.length > 0 && (
                <Notice variant="strip" tone="warn" role="alert">
                  {[historyError, bufferError].filter(Boolean).map((e) => <Notice key={e} tone="warn" size="xs">{e}</Notice>)}
                </Notice>
              )}
              {chartSeries.length > 0 && <div className="flex flex-wrap gap-x-3 gap-y-1" aria-label={t('healthC.snmp.legendAria')}>{chartSeries.map((series, index) => <span key={series.key} className="flex min-w-0 items-center gap-1 text-xs text-muted" title={series.label}><span className="h-0.5 w-4 shrink-0" style={seriesSwatchStyle(index)} /><span className="max-w-48 truncate">{series.label}</span></span>)}</div>}
            </div>
          </Panel>
        </>
      )}

      {/* Latest Buff Usage report rows of one charted device (opened from the actions menu). */}
      <Modal
        open={!!latestDevice && !!latestResult}
        onClose={() => setLatestFor(null)}
        size="xl"
        testId="snmp-buff-latest-dialog"
        title={latestDevice ? t('healthC.snmp.buffLatestTitle', { host: latestDevice.host }) : ''}
      >
        {latestResult && (
          <div className="space-y-3">
            <MetaList
              items={[
                { label: t('healthC.snmp.oldestLabel'), value: latestResult.first_collected_at ? formatDateTime(latestResult.first_collected_at) : '—' },
                { label: t('healthC.snmp.backfillLabel'), value: <StatusBadge tone={latestResult.backfill_completed ? 'ok' : 'running'} label={latestResult.backfill_completed ? t('healthC.snmp.backfillDone') : t('healthC.snmp.backfillRunning')} /> },
              ]}
            />
            <DataTable
              dense
              stickyHeader
              rows={latestResult.history.slice(-20).reverse()}
              rowKey={(sample, index) => `${sample.report_time || sample.collected_at}-${index}`}
              columns={[
                { key: 'at', header: t('healthC.snmp.reportTime'), className: 'whitespace-nowrap', render: (sample: BufferSample) => (sample.report_time ? formatDateTime(sample.report_time) : sample.report_at) },
                ...activeBufferMetrics.map((metric) => ({ key: metric, header: bufferMetricLabel(metric), className: 'whitespace-nowrap tabular-nums', render: (sample: BufferSample) => sample.fields?.[metric] || '—' })),
              ]}
            />
          </div>
        )}
      </Modal>

      <Modal
        open={communityModal && !!selected && canConfigure}
        onClose={() => setCommunityModal(false)}
        dismissible={!communitySaving}
        testId="snmp-community-dialog"
        title={<span id="snmp-community-title">{t('healthC.snmp.updateGet')}</span>}
        subtitle={selected ? t('healthC.snmp.deviceOption', { host: selected.host, ip: selected.ip, state: selected.unit_type }) : undefined}
        footer={
          <>
            <Button variant="secondary" size="sm" disabled={communitySaving} onClick={() => setCommunityModal(false)}>{t('healthC.snmp.cancel')}</Button>
            <Button variant="primary" size="sm" loading={communitySaving} disabled={communitySaving || (!useSavedProfile && ((communityMode === 'v2c' && !communityValue.trim()) || (communityMode === 'v3' && (!v3Username.trim() || !v3AuthPass || !v3PrivPass))))} onClick={() => void submitCommunityUpdate()}>{communitySaving ? t('healthC.snmp.applying') : t('healthC.snmp.applyAndTest')}</Button>
          </>
        }
      >
        <label className="flex items-start gap-2 text-sm text-foreground"><input type="checkbox" checked={useSavedProfile} onChange={(event) => setUseSavedProfile(event.target.checked)} className="mt-1" /><span>{t('healthC.snmp.useSavedProfile')} <a href="/settings" className="text-primary hover:underline">{t('healthC.snmp.editInSettings')}</a></span></label>
        {!useSavedProfile && (
          <SegmentedFilter
            label={t('healthC.snmp.versionLabel')}
            value={communityMode}
            onChange={(v) => { setCommunityMode(v as 'v2c' | 'v3'); setCommunityError(''); }}
            options={[{ id: 'v2c', label: t('healthC.snmp.v2c') }, { id: 'v3', label: t('healthC.snmp.v3') }]}
          />
        )}
        {!useSavedProfile && (communityMode === 'v2c' ? (
          <div className="space-y-1">
            <div className="flex items-center gap-1">
              <label htmlFor="snmp-community-value" className="block text-xs font-medium text-muted">{t('healthC.snmp.communityTitle')}</label>
              <InfoHint text={`guardiumsnmp${t('healthC.snmp.communityHelp')}`} side="top" testId="snmp-community-hint" />
            </div>
            <input id="snmp-community-value" type="password" autoComplete="new-password" value={communityValue} onChange={(event) => setCommunityValue(event.target.value)} placeholder={t('healthC.snmp.communityPlaceholder')} className="h-8 w-full rounded-md border border-border-strong bg-background px-3 text-sm text-foreground outline-none focus:border-primary" />
          </div>
        ) : (
          <div className="space-y-2 text-sm text-foreground">
            <p className="flex items-center gap-1 text-xs font-medium text-muted">{t('healthC.snmp.v3Title')}<InfoHint text={t('healthC.snmp.v3Intro')} side="top" testId="snmp-v3-hint" /></p>
            <label className="block text-xs font-medium text-muted">{t('healthC.snmp.v3Username')}<input type="text" autoComplete="username" value={v3Username} onChange={(event) => setV3Username(event.target.value)} className="mt-1 h-8 w-full rounded-md border border-border-strong bg-background px-3 text-sm text-foreground" /></label>
            <div className="grid grid-cols-2 gap-2">
              <label className="block text-xs font-medium text-muted">{t('healthC.snmp.authProtocol')}<select value={v3AuthProto} onChange={(event) => setV3AuthProto(event.target.value as 'SHA' | 'MD5')} className="mt-1 h-8 w-full rounded-md border border-border-strong bg-background px-2 text-sm text-foreground"><option value="SHA">SHA</option><option value="MD5">MD5</option></select></label>
              <label className="block text-xs font-medium text-muted">{t('healthC.snmp.authPassword')}<input type="password" autoComplete="new-password" value={v3AuthPass} onChange={(event) => setV3AuthPass(event.target.value)} className="mt-1 h-8 w-full rounded-md border border-border-strong bg-background px-3 text-sm text-foreground" /></label>
              <label className="block text-xs font-medium text-muted">{t('healthC.snmp.privProtocol')}<select value={v3PrivProto} onChange={(event) => setV3PrivProto(event.target.value as 'AES' | 'DES')} className="mt-1 h-8 w-full rounded-md border border-border-strong bg-background px-2 text-sm text-foreground"><option value="AES">AES</option><option value="DES">DES</option></select></label>
              <label className="block text-xs font-medium text-muted">{t('healthC.snmp.privPassword')}<input type="password" autoComplete="new-password" value={v3PrivPass} onChange={(event) => setV3PrivPass(event.target.value)} className="mt-1 h-8 w-full rounded-md border border-border-strong bg-background px-3 text-sm text-foreground" /></label>
            </div>
          </div>
        ))}
        <Notice tone="info" size="xs"><span data-keep-visible>{t('healthC.snmp.applyNote')}</span> <InfoHint text={t('healthC.snmp.applyInfo')} side="top" testId="snmp-apply-hint" /></Notice>
        <label className="block text-xs font-medium text-muted">{t('healthC.snmp.cliPassword')}<input type="password" autoComplete="new-password" value={cliPassword} onChange={(event) => setCliPassword(event.target.value)} className="mt-1 h-8 w-full rounded-md border border-border-strong bg-background px-3 text-sm text-foreground" /></label>
        {communityError && <Notice tone="danger" role="alert">{communityError}</Notice>}
      </Modal>
      {confirmEl}
    </section>
  );
}

/** Dropdown checklist (device and metric pickers): a button that opens a panel below it; a click outside closes it. */
function Picker({ label, wide = false, children }: { label: string; wide?: boolean; children: React.ReactNode }) {
  const ref = useRef<HTMLDetailsElement>(null);
  useEffect(() => {
    const onDown = (e: MouseEvent) => {
      if (ref.current?.open && !ref.current.contains(e.target as Node)) ref.current.open = false;
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape' && ref.current?.open) ref.current.open = false;
    };
    document.addEventListener('mousedown', onDown);
    document.addEventListener('keydown', onKey);
    return () => { document.removeEventListener('mousedown', onDown); document.removeEventListener('keydown', onKey); };
  }, []);
  return (
    <details ref={ref} className="group relative">
      <summary className="inline-flex h-8 cursor-pointer list-none items-center gap-1.5 rounded-md border border-border-strong bg-transparent px-3 text-sm text-foreground hover:bg-surface-2 [&::-webkit-details-marker]:hidden">
        {label}<ChevronDown className="h-3.5 w-3.5 text-muted group-open:rotate-180" aria-hidden="true" />
      </summary>
      <div className={`absolute left-0 top-9 z-30 rounded-md border border-border-strong bg-surface p-2 shadow-overlay ${wide ? 'w-[480px]' : 'w-72'}`}>{children}</div>
    </details>
  );
}
