// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useState, useEffect, useCallback, useMemo, useRef } from 'react';
import {
  Plus,
  Trash2,
  Play,
  Square,
  RefreshCw,
  CheckCircle2,
  AlertCircle,
  HardDrive,
  Server,
  KeyRound,
  Key,
  FolderOpen,
  ChevronDown,
  ChevronUp,
  Filter,
  X,
  Pencil,
  Check,
  Sparkles,
  Copy,
  ArrowUp,
  ArrowDown,
  ArrowUpDown,
  Eye,
  Fingerprint,
  ShieldCheck,
} from 'lucide-react';
import { CubeLoader } from '@/components/ui/CubeLoader';
import { SkeletonRows, SkeletonTable } from '@/components/ui/Skeleton';
import { useI18n } from '@/i18n';
import { useConfigAccess } from '@/components/shell/useConfigAccess';
import AdminOnlyNote from '@/components/ui/AdminOnlyNote';
import { IgnoredSideBySide, IgnoredStatsPanel, MirrorStatsPanel, ProofBadge, parseIgnoredPayload, type IgnoredColumnDiff, type ProofStatus } from './IgnoredCompare';
import { shouldPollWorkerStatus, useCapabilities } from '@/lib/capabilities';
import { fetchWithRetry } from '@/lib/api';
import { sshHostKeyPromptOfResult, withSSHHostKeyConfirm } from '@/lib/sshHostKey';
import { fmtBytes, fmtDay, fmtDuration, fmtNum, fmtPct } from '@/lib/format';
import { useCopyText } from '@/lib/useCopyText';
import { restoreErrorText } from '@/lib/restoreErrorText';
import { useConfirm } from '@/components/ui/ConfirmModal';
import InfoHint from '@/components/ui/InfoHint';
import { Modal, Panel } from '@/components/assurance/shared';
import Button from '@/components/ui/Button';
import { Card } from '@/components/ui/Card';
import DataTable, { type Column } from '@/components/ui/DataTable';
import { Kpi, KpiRow } from '@/components/ui/Kpi';
import MetaList from '@/components/ui/MetaList';
import Notice from '@/components/ui/Notice';
import RowActions from '@/components/ui/RowActions';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import StatusBadge, { type BadgeTone } from '@/components/ui/StatusBadge';
import Toolbar from '@/components/ui/Toolbar';
import { apiErrorText, localizeApiBody } from '@/lib/apiError';

interface RestoreEnv {
  env_id: string;
  name: string;
  source_type: string;
  archive_host: string;
  archive_port: number;
  ssh_user: string;
  ssh_password_set: boolean;
  archive_path: string;
  archive_paths?: string[];
  shared_secret_set: boolean;
  shared_secret_count?: number;
  smb_share: string;
  smb_domain: string;
  auto_restore_enabled: boolean;
  auto_restore_hour: number;
  auto_restore_minute: number;
  auto_restore_frequency: 'daily' | 'weekly' | 'monthly';
  auto_restore_weekdays: number[];
  auto_restore_month_day: number;
  last_auto_restore_date: string;
  created_at: string;
  updated_at: string;
}

interface DiscoveredPath {
  path: string;
  file_count: number;
  sample_files: string[];
}

export interface IgnoredRecordSample {
  hash_hex?: string;
  log_id?: string;
  signature_payload?: string;
  session_id: string;
  time: string;
  sql_query: string;
  verb: string;
  db_user: string;
  db_name?: string;
  client_ip: string;
  server_ip?: string;
  service_name?: string;
  source_program?: string;
  os_user?: string;
  client_hostname?: string;
  session_start?: string;
  session_end?: string;
  succeeded?: string;
  rule_desc?: string;
  objects?: string;
  request_type?: string;
  reason: string;
  reason_en?: string;
  existing_log_id?: string;
  existing_signature_hash?: string;
  existing_source?: string;
  existing_received_at?: string;
  existing_time?: string;
  existing_sql?: string;
  existing_client_ip?: string;
  existing_server_ip?: string;
  existing_db_user?: string;
  existing_db_name?: string;
  existing_service_name?: string;
  existing_source_program?: string;
  existing_session_id?: string;
  existing_session_start?: string;
  existing_succeeded?: string;
  existing_rule_desc?: string;
  existing_request_type?: string;
  key?: string;
  verdict?: string;
  existing_source_file?: string;
  columns?: IgnoredColumnDiff[];
}

interface RestoreFile {
  env_id: string;
  file_name: string;
  file_path?: string;
  device: string;
  data_date: string;
  format_version: number;
  size_bytes: number;
  status: string;
  sessions: number;
  sqls: number;
  duplicates?: number;
  last_error: string;
  restored_at: string;
  restore_duration_sec?: number;
  ignored_samples?: string;
  has_samples?: boolean;
  updated_at: string;
}

interface RestoreProgress {
  env_id: string;
  is_running: boolean;
  current_file: string;
  current_stage: string;
  current_file_date?: string;
  files_total: number;
  files_done: number;
  total_sessions: number;
  total_sqls: number;
  current_file_total_sqls?: number;
  current_file_sqls?: number;
  last_error: string;
  updated_at: string;
  ignored_samples?: IgnoredRecordSample[];
  // The job runs on another cluster node's worker: progress comes from the job record, no session/SQL breakdown.
  remote?: boolean;
  events_processed?: number;
}

// Number of rows drawn per page in the archive file table.
const FILES_PAGE_SIZE = 100;
// The server evaluates auto-restore schedules in this fixed zone (not the display zone), so the time field names it.
/** Shortens a long file name in the middle (start...end) so the device prefix and the date/extension tail both stay readable on one line. */
function middleEllipsis(name: string, max: number): string {
  if (!name || name.length <= max) return name;
  const tail = Math.floor((max - 1) / 2);
  return `${name.slice(0, max - 1 - tail)}…${name.slice(name.length - tail)}`;
}

const RESTORE_SCHEDULE_TIME_ZONE = 'Europe/Istanbul';

const progressKey = (p: RestoreProgress) => `${p.env_id}|${p.current_stage}|${p.last_error}|${p.files_done}`;

interface ScanProgress {
  env_id: string;
  running: boolean;
  phase: string;
  total_files: number;
  tested_files: number;
  available_count: number;
  error_count: number;
  current_file: string;
  last_error?: string;
  finished_at?: string;
  // Result summary of the scan (same fields as the scan response, without the file list); read from here
  // when the scan request returned 202.
  result?: ScanResult;
}

/** Scan response (short scan) or the progress result summary (long scan). */
interface ScanResult {
  cancelled?: boolean;
  async?: boolean;
  inserted?: number;
  total_files?: number;
  total_bytes?: number;
  available_count?: number;
  error_count?: number;
  secret_verified?: boolean;
  secret_index?: number;
  secret_count?: number;
  mismatched_devices?: string[];
  error?: string;
  detail?: string;
  /** English text of error / detail of a failed scan. */
  error_en?: string;
  detail_en?: string;
}

interface WorkerStatus {
  service: string;
  status: string;
  uptime_seconds?: number;
  memory_alloc_mb?: number;
  go_routines?: number;
  clickhouse_addr?: string;
  timestamp?: string;
}

const SOURCE_TYPES = [
  { value: 'ssh', labelKey: 'guardium.srcSsh', hintKey: 'restore.srcSshHint' },
  { value: 'sftp', labelKey: 'guardium.srcSftp', hintKey: 'restore.srcSftpHint' },
  { value: 'smb', labelKey: 'guardium.srcSmb', hintKey: 'restore.srcSmbHint' },
  { value: 'local', labelKey: 'guardium.srcLocal', hintKey: 'restore.srcLocalHint' },
];
const WEEKDAY_KEYS = [
  'restore.weekdayMon', 'restore.weekdayTue', 'restore.weekdayWed',
  'restore.weekdayThu', 'restore.weekdayFri', 'restore.weekdaySat', 'restore.weekdaySun',
] as const;

const emptyForm = {
  env_id: '',
  name: '',
  source_type: 'ssh',
  archive_host: '',
  archive_port: 22,
  ssh_user: 'root',
  ssh_password: '',
  // Suggested directory for a new environment (language-independent name). Existing environments open with their own saved directories; the archive scan also keeps
  // looking in /arsiv.
  archive_path: '/archive',
  archive_paths: ['/archive'] as string[],
  shared_secrets: [] as string[],
  smb_share: '',
  smb_domain: '',
  auto_restore_enabled: false,
  auto_restore_hour: 2,
  auto_restore_minute: 0,
  auto_restore_frequency: 'daily',
  auto_restore_weekdays: [1, 2, 3, 4, 5, 6, 7] as number[],
  auto_restore_month_day: 1,
};

// Stage labels are resolved through i18n (restore.stage* keys).
const stageKeyMap: Record<string, string> = {
  downloading: 'restore.stageDownloading',
  importing: 'restore.stageImporting',
  transforming: 'restore.stageTransforming',
  writing: 'restore.stageWriting',
  streaming: 'restore.stageWriting',
  completed: 'restore.stageCompleted',
};

export default function ArchiveView() {
  const { t, locale } = useI18n();
  const copyText = useCopyText();
  const [ask, confirmEl] = useConfirm();
  // Only the admin configures archive source environments (server, credentials, paths, automatic restore schedule);
  // the 'restore:trigger' permission only opens scan/restore operations (same as the server rule).
  const { canConfigure, can } = useConfigAccess();
  // Scan and restore operations: admin or the restore:trigger permission (same as the server rule); buttons are disabled for unauthorized users.
  const canRestore = can('restore:trigger');
  // Display name of the archive file status (discovered, available, restoring, ...); the raw value if not in the dictionary.
  const fileStatusLabel = (st: string) => {
    const k = `restoreUi.fileStatus.${st}`;
    const v = t(k);
    return v === k ? st : v;
  };
  const autoScheduleLabel = (env: RestoreEnv) => {
    const time = `${String(env.auto_restore_hour ?? 3).padStart(2, '0')}:${String(env.auto_restore_minute ?? 0).padStart(2, '0')}`;
    if (env.auto_restore_frequency === 'weekly') {
      const days = (env.auto_restore_weekdays || []).map((day) => t(WEEKDAY_KEYS[day - 1])).join(', ');
      return `${t('restore.scheduleWeekly')}: ${days}, ${time}`;
    }
    if (env.auto_restore_frequency === 'monthly') {
      const day = env.auto_restore_month_day === 0 ? t('restore.monthLastDay') : String(env.auto_restore_month_day ?? 1);
      return `${t('restore.scheduleMonthly')}: ${day}, ${time}`;
    }
    return `${t('restore.scheduleDaily')}, ${time}`;
  };
  const { capabilities, refresh: refreshCapabilities } = useCapabilities();
  const [envs, setEnvs] = useState<RestoreEnv[]>([]);
  const [selectedEnv, setSelectedEnv] = useState<string>('');
  const [files, setFiles] = useState<RestoreFile[]>([]);
  // Until the first load finishes, a skeleton is shown in the environment/file lists instead of "none".
  const [envsLoaded, setEnvsLoaded] = useState(false);
  const [filesLoaded, setFilesLoaded] = useState(false);
  const [progress, setProgress] = useState<RestoreProgress | null>(null);
  // A fingerprint of the dismissed (failed/cancelled) progress card is kept so it does not come back on the next poll.
  const [dismissedProgress, setDismissedProgress] = useState('');
  const [selectedFiles, setSelectedFiles] = useState<Set<string>>(new Set());
  const [rangeFrom, setRangeFrom] = useState('');
  const [rangeTo, setRangeTo] = useState('');
  const [showForm, setShowForm] = useState(false);
  const [form, setForm] = useState(emptyForm);
  const [editingEnv, setEditingEnv] = useState<RestoreEnv | null>(null);
  const [replaceSecrets, setReplaceSecrets] = useState<boolean>(false);
  const [busy, setBusy] = useState<string>('');
  const [msg, setMsg] = useState<{ ok: boolean; text: string } | null>(null);
  const [scanProgress, setScanProgress] = useState<ScanProgress | null>(null);
  // The result callback is invoked through a ref so the progress polling (an effect) is not re-created on every render.
  const reportScanResultRef = useRef<(data: ScanResult) => void>(() => {});
  const [workerStatus, setWorkerStatus] = useState<WorkerStatus | null>(null);
  const [workerOnline, setWorkerOnline] = useState<boolean | null>(null);
  // Device filter coming from the collector tree (?device=...) - the file list
  // shows only the archives of that device.
  const [deviceFilter, setDeviceFilter] = useState<string>('');
  // Automatic directory discovery results
  const [discoveredPaths, setDiscoveredPaths] = useState<DiscoveredPath[]>([]);
  const [discoveringPaths, setDiscoveringPaths] = useState(false);
  const [expandedSamples, setExpandedSamples] = useState<Record<string, boolean>>({});
  const [errorModalFile, setErrorModalFile] = useState<RestoreFile | null>(null);
  const [copiedError, setCopiedError] = useState(false);
  const [ignoredModalFile, setIgnoredModalFile] = useState<RestoreFile | null>(null);
  // Integrity evidence: archive hash and status per file (env|file -> status).
  const [proofs, setProofs] = useState<Record<string, { status: ProofStatus; file_sha256?: string }>>({});
  const [proofTick, setProofTick] = useState(0);
  const [verifyState, setVerifyState] = useState<{ running: boolean; files_done: number; files?: string[]; current_file?: string; last_error?: string } | null>(null);
  const [progressSamplesOpen, setProgressSamplesOpen] = useState(true);
  const [expandedRawSig, setExpandedRawSig] = useState<Record<number, boolean>>({});

  type SortField =
    | 'data_date'
    | 'device'
    | 'file_path'
    | 'file_name'
    | 'size_bytes'
    | 'format_version'
    | 'status'
    | 'sessions'
    | 'duplicates'
    | 'restore_duration_sec';

  const [sortField, setSortField] = useState<SortField>('data_date');
  const [sortDir, setSortDir] = useState<'asc' | 'desc'>('desc');

  const isSecretError = (f: RestoreFile): boolean => {
    if (f.status === 'secret_error') return true;
    if (f.status !== 'error') return false;
    const err = (f.last_error || '').toLowerCase();
    return (
      err.includes('shared secret') ||
      err.includes('secret') ||
      err.includes('bad session key') ||
      err.includes('decryption failed') ||
      err.includes('decrypt')
    );
  };

  const handleSort = (field: SortField) => {
    if (sortField === field) {
      setSortDir((prev) => (prev === 'asc' ? 'desc' : 'asc'));
    } else {
      setSortField(field);
      setSortDir(
        field === 'data_date' || field === 'size_bytes' || field === 'sessions' || field === 'restore_duration_sec'
          ? 'desc'
          : 'asc'
      );
    }
  };

  const sortedFiles = useMemo(() => {
    const list = [...files];
    list.sort((a, b) => {
      let cmp = 0;
      switch (sortField) {
        case 'file_name':
          cmp = a.file_name.localeCompare(b.file_name);
          break;
        case 'device':
          cmp = (a.device || '').localeCompare(b.device || '');
          break;
        case 'file_path':
          cmp = (a.file_path || '').localeCompare(b.file_path || '');
          break;
        case 'data_date':
          cmp = (a.data_date || '').localeCompare(b.data_date || '');
          break;
        case 'size_bytes':
          cmp = (a.size_bytes || 0) - (b.size_bytes || 0);
          break;
        case 'format_version':
          cmp = (a.format_version || 0) - (b.format_version || 0);
          break;
        case 'status': {
          const sa = isSecretError(a) ? 'secret_error' : a.status;
          const sb = isSecretError(b) ? 'secret_error' : b.status;
          cmp = sa.localeCompare(sb);
          break;
        }
        case 'sessions':
          cmp = (a.sessions || 0) - (b.sessions || 0);
          break;
        case 'duplicates':
          cmp = (a.duplicates || 0) - (b.duplicates || 0);
          break;
        case 'restore_duration_sec':
          cmp = (a.restore_duration_sec || 0) - (b.restore_duration_sec || 0);
          break;
        default:
          cmp = 0;
      }
      return sortDir === 'asc' ? cmp : -cmp;
    });
    return list;
  }, [files, sortField, sortDir]);

  // File list filter and paging: thousands of archive files are not drawn at once (each row is dozens of DOM nodes). The full list
  // stays in memory; bulk selections (all, available, date range, incomplete) still work on the full list or on everything matching the filter,
  // only the visible page is drawn.
  const [fileQuery, setFileQuery] = useState('');
  const [fileStatusFilter, setFileStatusFilter] = useState('');
  const [filePage, setFilePage] = useState(0);
  const fileStatusKey = (f: RestoreFile) => (isSecretError(f) ? 'secret_error' : f.status);
  const fileStatusOptions = useMemo(() => {
    const s = new Set<string>();
    for (const f of files) s.add(fileStatusKey(f));
    return Array.from(s).sort();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [files]);
  const filteredFiles = useMemo(() => {
    const q = fileQuery.trim().toLowerCase();
    if (!q && !fileStatusFilter) return sortedFiles;
    return sortedFiles.filter((f) => {
      if (fileStatusFilter && fileStatusKey(f) !== fileStatusFilter) return false;
      if (!q) return true;
      return (
        f.file_name.toLowerCase().includes(q) ||
        (f.device || '').toLowerCase().includes(q) ||
        (f.file_path || '').toLowerCase().includes(q) ||
        (f.data_date || '').slice(0, 10).includes(q) ||
        fmtDay(f.data_date).toLowerCase().includes(q)
      );
    });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [sortedFiles, fileQuery, fileStatusFilter]);
  const filePageCount = Math.max(1, Math.ceil(filteredFiles.length / FILES_PAGE_SIZE));
  const safeFilePage = Math.min(filePage, filePageCount - 1);
  const pagedFiles = useMemo(
    () => filteredFiles.slice(safeFilePage * FILES_PAGE_SIZE, (safeFilePage + 1) * FILES_PAGE_SIZE),
    [filteredFiles, safeFilePage]
  );
  useEffect(() => {
    setFilePage(0);
  }, [selectedEnv, deviceFilter, fileQuery, fileStatusFilter, sortField, sortDir]);

  const checkWorkerStatus = useCallback(async () => {
    // Worker status belongs to the live-ingest surface. Restore remains
    // usable when restore is enabled but live ingest is deliberately off;
    // do not turn that expected 501 into a misleading "offline" badge.
    if (!shouldPollWorkerStatus(capabilities)) {
      setWorkerStatus(null);
      setWorkerOnline(null);
      return;
    }

    try {
      const res = await fetch('/api/v1/worker/status');
      if (res.ok) {
        const data = localizeApiBody(await res.json());
        setWorkerStatus(data);
        setWorkerOnline(data.status === 'healthy');
      } else {
        setWorkerOnline(false);
      }
    } catch {
      setWorkerOnline(false);
    }
  }, [capabilities]);

  useEffect(() => {
    checkWorkerStatus();
    const wIv = setInterval(checkWorkerStatus, 10000);
    return () => clearInterval(wIv);
  }, [checkWorkerStatus]);

  // The environment list is fetched from one place (first load, 30 s refresh, after save/delete); the returned list also determines the initial selection.
  const loadEnvs = useCallback(async (): Promise<RestoreEnv[] | null> => {
    try {
      const res = await fetch('/api/v1/guardium/restore/envs');
      if (!res.ok) return null;
      const data = localizeApiBody(await res.json());
      if (!Array.isArray(data.envs)) return null;
      setEnvs(data.envs);
      return data.envs as RestoreEnv[];
    } catch {
      /* transient */
      return null;
    } finally {
      setEnvsLoaded(true);
    }
  }, []);

  // First load: the device filter from the URL, the environment to edit (?edit=) or the selection of the only environment. The environment list is fetched ONCE here;
  // polling effects (those re-created when the selection or capabilities change) do not request the list again.
  useEffect(() => {
    const params = new URLSearchParams(window.location.search);
    const d = params.get('device');
    const editId = params.get('edit');
    if (d) setDeviceFilter(d);
    void loadEnvs().then((list) => {
      if (!list) return;
      if (editId) {
        const found = list.find((e) => e.env_id === editId);
        if (found) {
          editEnv(found);
          setSelectedEnv(found.env_id);
        }
      } else if (list.length === 1) {
        setSelectedEnv(list[0].env_id);
      }
    });
    const envRefresh = setInterval(() => void loadEnvs(), 30000);
    return () => clearInterval(envRefresh);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [loadEnvs]);

  // The full list is fetched once when the env/device changes; later polls only ask for changed
  // records (since) and merge them into the current list. Re-sending thousands of files
  // from scratch every 3 s would slow the page.
  const filesCursorRef = useRef<{ key: string; since: string }>({ key: '', since: '' });

  const loadFiles = useCallback(async (envId: string, device?: string, incremental = false) => {
    const dev = device ?? deviceFilter;
    if (!envId && !dev) {
      setFiles([]);
      setFilesLoaded(true);
      return;
    }
    try {
      const key = `${envId}|${dev}`;
      const useSince = incremental && filesCursorRef.current.key === key && filesCursorRef.current.since !== '';
      const params = new URLSearchParams();
      if (envId) params.set('env_id', envId);
      if (dev) params.set('device', dev);
      if (useSince) params.set('since', filesCursorRef.current.since);
      const res = await fetch(`/api/v1/guardium/restore/files?${params.toString()}`);
      if (!res.ok) return;
      const data = localizeApiBody(await res.json());
      if (!Array.isArray(data.files)) return;
      const incoming: RestoreFile[] = data.files;
      const newest = incoming.reduce((m, f) => (f.updated_at > m ? f.updated_at : m), useSince ? filesCursorRef.current.since : '');
      if (useSince && data.incremental) {
        if (incoming.length === 0) return;
        setFiles((prev) => {
          const byKey = new Map(prev.map((f) => [`${f.env_id}|${f.file_name}`, f]));
          for (const f of incoming) byKey.set(`${f.env_id}|${f.file_name}`, f);
          return Array.from(byKey.values()).sort((a, b) => (a.data_date < b.data_date ? -1 : a.data_date > b.data_date ? 1 : 0));
        });
      } else {
        setFiles(incoming);
      }
      filesCursorRef.current = { key, since: newest };
    } catch {
      /* transient */
    } finally {
      setFilesLoaded(true);
    }
  }, [deviceFilter]);

  // Evidence states are re-read when the completed file count or the last update changes.
  const proofKey = useMemo(() => {
    const envs = Array.from(new Set(files.map((f) => f.env_id).filter(Boolean))).sort();
    const done = files.filter((f) => f.status === 'done');
    const last = done.reduce((m, f) => (f.updated_at > m ? f.updated_at : m), '');
    return `${envs.join(',')}|${done.length}|${last}|${proofTick}`;
  }, [files, proofTick]);

  // Re-verification against the archive: once started, the status is polled until it finishes, then the evidence states are refreshed.
  const pollVerify = useCallback(async () => {
    try {
      const res = await fetch('/api/v1/guardium/restore/verify');
      if (!res.ok) return null;
      const data = await res.json();
      setVerifyState(data);
      return data as { running: boolean; files_done: number; last_error?: string };
    } catch {
      return null;
    }
  }, []);
  useEffect(() => {
    void pollVerify();
  }, [pollVerify]);
  useEffect(() => {
    if (!verifyState?.running) return;
    const id = setInterval(async () => {
      const d = await pollVerify();
      if (d && !d.running) {
        setProofTick((x) => x + 1);
        notify(!d.last_error, d.last_error || t('restoreUi.verifyDone', { n: d.files_done }));
      }
    }, 3000);
    return () => clearInterval(id);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [verifyState?.running, pollVerify]);
  useEffect(() => {
    let cancelled = false;
    const envs = proofKey.split('|')[0].split(',').filter(Boolean);
    if (envs.length === 0) {
      setProofs({});
      return;
    }
    void Promise.all(
      envs.map(async (env) => {
        try {
          const res = await fetch(`/api/v1/guardium/restore/proofs?env_id=${encodeURIComponent(env)}`);
          if (!res.ok) return [] as [string, { status: ProofStatus; file_sha256?: string }][];
          const data = await res.json();
          return Object.entries((data?.files || {}) as Record<string, { status: ProofStatus; file_sha256?: string }>).map(
            ([fn, v]) => [`${env}|${fn}`, v] as [string, { status: ProofStatus; file_sha256?: string }],
          );
        } catch {
          return [] as [string, { status: ProofStatus; file_sha256?: string }][];
        }
      }),
    ).then((parts) => {
      if (!cancelled) setProofs(Object.fromEntries(parts.flat()));
    });
    return () => {
      cancelled = true;
    };
  }, [proofKey]);

  // File details (skipped samples, table summaries, integrity evidence). The list does not carry sample texts; they are fetched now for a single file.
  const openFileDetail = useCallback(async (f: RestoreFile) => {
    if (f.ignored_samples) {
      setIgnoredModalFile(f);
      return;
    }
    setIgnoredModalFile({ ...f, ignored_samples: '' });
    try {
      const res = await fetch(`/api/v1/guardium/restore/files?env_id=${encodeURIComponent(f.env_id)}&file_name=${encodeURIComponent(f.file_name)}&include_samples=1`);
      if (res.ok) {
        const data = localizeApiBody(await res.json());
        const full = Array.isArray(data.files) ? data.files[0] : null;
        if (full) setIgnoredModalFile({ ...f, ignored_samples: full.ignored_samples || '' });
      }
    } catch {
      /* the modal stays open but empty if the samples fail to load */
    }
  }, []);

  const loadProgress = useCallback(async () => {
    try {
      const res = await fetch('/api/v1/guardium/restore/progress');
      if (!res.ok) return;
      setProgress(localizeApiBody(await res.json()));
    } catch {
      /* transient */
    }
  }, []);

  const loadScanProgress = useCallback(async () => {
    try {
      const res = await fetch('/api/v1/guardium/restore/scan/progress');
      if (res.ok) {
        const data: ScanProgress = localizeApiBody(await res.json());
        if (data && data.running) {
          setScanProgress(data);
          if (!selectedEnv && data.env_id) {
            setSelectedEnv(data.env_id);
          }
          return true;
        } else {
          setScanProgress((prev) => (prev?.running ? null : prev));
          return false;
        }
      }
    } catch {
      /* transient */
    }
    return false;
  }, [selectedEnv]);

  useEffect(() => {
    loadProgress();
    loadScanProgress();
    const t = setInterval(() => {
      loadProgress();
      loadScanProgress();
      // keep the file list live so status flips to "done" or "available" without a manual scan
      if (selectedEnv) loadFiles(selectedEnv, undefined, true);
    }, 3000);
    return () => clearInterval(t);
  }, [loadProgress, loadScanProgress, loadFiles, selectedEnv]);

  useEffect(() => {
    loadFiles(selectedEnv);
    setSelectedFiles(new Set());
  }, [selectedEnv, loadFiles]);

  useEffect(() => {
    const isScanActive = busy === 'scan' || scanProgress?.running === true;
    if (!isScanActive) return;
    const poll = async () => {
      try {
        const res = await fetch('/api/v1/guardium/restore/scan/progress');
        if (res.ok) {
          const data: ScanProgress = localizeApiBody(await res.json());
          if (data && data.running) {
            setScanProgress(data);
          } else {
            setScanProgress(null);
            if (busy === 'scan') {
              setBusy('');
              if (data?.result) reportScanResultRef.current(data.result);
              else if (data?.phase === 'error' && data.last_error) notify(false, (locale === 'en' && (data.result?.error_en || data.result?.detail_en)) || restoreErrorText(data.last_error, locale));
            }
            if (selectedEnv) loadFiles(selectedEnv);
          }
        }
      } catch {
        /* transient */
      }
    };
    poll();
    const t = setInterval(poll, 1000);
    return () => clearInterval(t);
  }, [busy, scanProgress?.running, selectedEnv, loadFiles, locale]);

  const notify = (ok: boolean, text: string, duration?: number) => {
    setMsg({ ok, text });
    const d = duration ?? (ok ? 6000 : 18000);
    if (d > 0) {
      setTimeout(() => setMsg(null), d);
    }
  };

  const submitForm = async () => {
    const paths = form.archive_paths.map((p) => p.trim()).filter((p) => p !== '');
    if (!form.name || paths.length === 0) {
      notify(false, t('restore.nameRequired'));
      return;
    }
    if (form.source_type !== 'local' && !form.archive_host) {
      notify(false, t('restore.hostRequired'));
      return;
    }
    if (form.source_type === 'smb' && !form.smb_share) {
      notify(false, t('restore.shareRequired'));
      return;
    }
    if (!form.env_id && form.source_type !== 'local' && !form.ssh_password) {
      notify(false, t('restore.passRequired'));
      return;
    }
    if (form.auto_restore_enabled && form.auto_restore_frequency === 'weekly' && form.auto_restore_weekdays.length === 0) {
      notify(false, t('restore.weekdayRequired'));
      return;
    }
    const secrets = form.shared_secrets.filter((s) => s.trim() !== '');
    setBusy('form');
    try {
      const res = await fetchWithRetry<{ env_id?: string }>('/api/v1/guardium/restore/envs', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        timeoutMs: 30_000,
        body: JSON.stringify({
          env_id: form.env_id,
          name: form.name,
          source_type: form.source_type,
          archive_host: form.archive_host,
          archive_port: form.archive_port,
          ssh_user: form.ssh_user,
          ssh_password: form.ssh_password,
          archive_path: paths[0],
          archive_paths: paths,
          shared_secret: secrets[0] || '',
          shared_secrets: secrets,
          replace_secrets: replaceSecrets,
          smb_share: form.smb_share,
          smb_domain: form.smb_domain,
          auto_restore_enabled: form.auto_restore_enabled,
          auto_restore_hour: form.auto_restore_hour,
          auto_restore_minute: form.auto_restore_minute,
          auto_restore_frequency: form.auto_restore_frequency,
          auto_restore_weekdays: form.auto_restore_weekdays,
          auto_restore_month_day: form.auto_restore_month_day,
        }),
      });
      if (!res.ok) throw new Error(res.error || t('restore.saveFail'));
      await refreshCapabilities();
      notify(true, form.env_id ? t('restore.envUpdated') : t('restore.envAdded'));
      setShowForm(false);
      setForm(emptyForm);
      setEditingEnv(null);
      setReplaceSecrets(false);
      setDiscoveredPaths([]);
      await loadEnvs();
    } catch (e: unknown) {
      notify(false, e instanceof Error ? e.message : t('restore.saveFail'));
    } finally {
      setBusy('');
    }
  };

  const testForm = async () => {
    setBusy('test');
    const paths = form.archive_paths.map((p) => p.trim()).filter((p) => p !== '');
    try {
      // If the server's SSH key is unconfirmed (409), the fingerprint is asked; once confirmed, the test is repeated with the fingerprint.
      const res = await withSSHHostKeyConfirm(
        (fp?: string) =>
          fetchWithRetry('/api/v1/guardium/restore/envs/test', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            timeoutMs: 60_000,
            body: JSON.stringify({
              source_type: form.source_type,
              archive_host: form.archive_host,
              archive_port: form.archive_port,
              ssh_user: form.ssh_user,
              ssh_password: form.ssh_password,
              archive_path: paths[0] || form.archive_path,
              archive_paths: paths,
              smb_share: form.smb_share,
              smb_domain: form.smb_domain,
              host_key_fingerprint: fp,
            }),
          }),
        sshHostKeyPromptOfResult,
        t,
        ask,
        form.archive_host
      );
      const data = res.data || {};
      if (!res.ok) throw new Error(data.error || data.detail || res.error || t('restore.connectionFail'));
      notify(true, t('restore.connectionOk'));
    } catch (e: unknown) {
      notify(false, e instanceof Error ? e.message : t('restore.connectionFail'));
    } finally {
      setBusy('');
    }
  };

  const discoverArchivePaths = async () => {
    setDiscoveringPaths(true);
    setDiscoveredPaths([]);
    try {
      const res = await withSSHHostKeyConfirm(
        (fp?: string) =>
          fetchWithRetry('/api/v1/guardium/restore/paths/discover', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            timeoutMs: 120_000,
            body: JSON.stringify({
              env_id: form.env_id,
              source_type: form.source_type,
              archive_host: form.archive_host,
              archive_port: form.archive_port,
              ssh_user: form.ssh_user,
              ssh_password: form.ssh_password,
              host_key_fingerprint: fp,
            }),
          }),
        sshHostKeyPromptOfResult,
        t,
        ask,
        form.archive_host
      );
      const data = res.data || {};
      if (!res.ok) throw new Error(data.error || data.detail || res.error || t('restoreUi.discoverFail'));
      const found: DiscoveredPath[] = data.paths || [];
      setDiscoveredPaths(found);
      if (found.length === 0) {
        notify(false, t('restore.noPathsDiscovered'));
      } else {
        notify(true, t('restoreUi.pathsDiscovered', { n: found.length }));
      }
    } catch (e: unknown) {
      notify(false, e instanceof Error ? e.message : t('restoreUi.discoverError'));
    } finally {
      setDiscoveringPaths(false);
    }
  };

  const addDiscoveredPath = (p: string) => {
    setForm((prev) => {
      const existing = prev.archive_paths.map((x) => x.trim()).filter((x) => x !== '');
      if (existing.includes(p)) return prev;
      return {
        ...prev,
        archive_paths: existing.length === 0 ? [p] : [...existing, p],
      };
    });
  };

  const deleteEnv = async (envId: string) => {
    const envName = envs.find((e) => e.env_id === envId)?.name || envId;
    if (!(await ask({ title: t('restore.deleteConfirmTitle', { name: envName }), body: t('restore.deleteConfirm'), confirmLabel: t('common.delete') }))) return;
    setBusy('del-' + envId);
    try {
      setProgress((prev) => (prev?.env_id === envId ? null : prev));
      if (selectedEnv === envId) {
        setSelectedEnv('');
        setFiles([]);
        setSelectedFiles(new Set());
      }
      const result = await fetchWithRetry(`/api/v1/guardium/restore/envs?env_id=${encodeURIComponent(envId)}`, { method: 'DELETE', timeoutMs: 30_000 });
      if (!result.ok) throw new Error(result.error || t('restoreUi.envDeleteFail'));
      notify(true, t('restoreUi.envDeleted'));
      await refreshCapabilities();
      await loadEnvs();
      await loadProgress();
    } catch (error) {
      notify(false, error instanceof Error ? error.message : t('restoreUi.envDeleteFail'));
    } finally {
      setBusy('');
    }
  };

  const editEnv = (env: RestoreEnv) => {
    setEditingEnv(env);
    setReplaceSecrets(false);
    const paths = env.archive_paths && env.archive_paths.length > 0
      ? env.archive_paths
      : (env.archive_path ? [env.archive_path] : ['']);
    setForm({
      env_id: env.env_id,
      name: env.name,
      source_type: env.source_type || 'ssh',
      archive_host: env.archive_host,
      archive_port: env.archive_port,
      ssh_user: env.ssh_user,
      ssh_password: '',
      archive_path: paths[0] || '',
      archive_paths: paths,
      shared_secrets: [''],
      smb_share: env.smb_share || '',
      smb_domain: env.smb_domain || '',
      auto_restore_enabled: env.auto_restore_enabled || false,
      auto_restore_hour: env.auto_restore_hour ?? 3,
      auto_restore_minute: env.auto_restore_minute ?? 0,
      auto_restore_frequency: env.auto_restore_frequency || 'daily',
      auto_restore_weekdays: env.auto_restore_weekdays || [1, 2, 3, 4, 5, 6, 7],
      auto_restore_month_day: env.auto_restore_month_day ?? 1,
    });
    setDiscoveredPaths([]);
    setShowForm(true);
  };

  const toggleAutoRestore = async (env: RestoreEnv) => {
    setBusy('auto-' + env.env_id);
    try {
      const result = await fetchWithRetry('/api/v1/guardium/restore/envs', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        timeoutMs: 30_000,
        body: JSON.stringify({
          env_id: env.env_id,
          name: env.name,
          source_type: env.source_type || 'ssh',
          archive_host: env.archive_host,
          archive_port: env.archive_port,
          ssh_user: env.ssh_user,
          archive_path: env.archive_path,
          smb_share: env.smb_share,
          smb_domain: env.smb_domain,
          auto_restore_enabled: !env.auto_restore_enabled,
          auto_restore_hour: env.auto_restore_hour ?? 3,
          auto_restore_minute: env.auto_restore_minute ?? 0,
          auto_restore_frequency: env.auto_restore_frequency || 'daily',
          auto_restore_weekdays: env.auto_restore_weekdays || [1, 2, 3, 4, 5, 6, 7],
          auto_restore_month_day: env.auto_restore_month_day ?? 1,
        }),
      });
      if (!result.ok) throw new Error(result.error || t('restore.saveFail'));
      await refreshCapabilities();
      await loadEnvs();
    } catch (error) {
      notify(false, error instanceof Error ? error.message : t('restore.saveFail'));
    } finally {
      setBusy('');
    }
  };

  const triggerAutoRestoreNow = async (env: RestoreEnv) => {
    setBusy('trigger-' + env.env_id);
    try {
      const res = await fetchWithRetry('/api/v1/guardium/restore/auto/trigger', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ env_id: env.env_id }),
      });
      if (!res.ok) throw new Error(res.error || t('restoreUi.autoTriggerFail'));
      await loadEnvs();
      if (selectedEnv) await loadFiles(selectedEnv);
    } catch (e: unknown) {
      notify(false, e instanceof Error ? e.message : t('restoreUi.autoTriggerFail'));
    } finally {
      setBusy('');
    }
  };

  // Reports the scan result: called from the request response for a short scan, and from the progress result summary for a long scan (the server
  // returns 202 and the scan continues in the background).
  function reportScanResult(data: ScanResult) {
    const secretIndex = data.secret_index ?? -1;
    const totalFiles = data.total_files ?? 0;
    if (data.error && !data.cancelled) {
      // A failed background scan: its summary carries the error text (TR) and the English one.
      notify(false, (locale === 'en' && (data.error_en || data.detail_en)) || restoreErrorText(data.error, locale));
    } else if (data.cancelled) {
      notify(false, t('restore.scanCancelled', { n: data.inserted ?? 0 }));
    } else if (data.available_count !== undefined) {
      const secretText = data.secret_verified
        ? ', ' +
          (secretIndex >= 0 && secretIndex < (data.secret_count ?? 0)
            ? t('restore.secretVerified', { n: (data.secret_index ?? 0) + 1 })
            : t('restore.emptySecretVerified'))
        : '';
      notify(
        true,
        t('restore.scanDone', { n: totalFiles, size: fmtBytes(data.total_bytes || 0), added: data.inserted ?? 0 }) +
          t('restoreUi.scanStatsTail', { available: data.available_count ?? 0, error: data.error_count ?? 0 }) +
          secretText,
        10000
      );
    } else if (data.mismatched_devices && data.mismatched_devices.length > 0) {
      notify(
        false,
        t('restore.scanDoneMismatched', {
          n: totalFiles,
          devices: data.mismatched_devices.join(', '),
        }),
        20000
      );
    } else if (data.secret_verified === false) {
      notify(
        false,
        t('restore.scanDoneNoSecret', { n: totalFiles }),
        20000
      );
    } else {
      notify(
        true,
        t('restore.scanDone', { n: totalFiles, size: fmtBytes(data.total_bytes || 0), added: data.inserted ?? 0 }) +
          (data.secret_verified
            ? ', ' +
              (secretIndex >= 0 && secretIndex < (data.secret_count ?? 0)
                ? t('restore.secretVerified', { n: (data.secret_index ?? 0) + 1 })
                : t('restore.emptySecretVerified'))
            : '')
      );
    }
  }

  reportScanResultRef.current = reportScanResult;

  const scan = async () => {
    if (!selectedEnv) return;
    setBusy('scan');
    let background = false;
    try {
      const res = await fetchWithRetry('/api/v1/guardium/restore/scan', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        // The server responds within ~45 s at most; a longer scan continues in the background.
        timeoutMs: 2 * 60_000,
        body: JSON.stringify({ env_id: selectedEnv }),
      });
      const data = (res.data || {}) as ScanResult;
      if (!res.ok) {
        if (res.status === 409) {
          await loadScanProgress();
          notify(false, t('restore.scanAlreadyRunning'), 8000);
          return;
        }
        // A failed scan answers {error, detail, error_en, detail_en}; fetchWithRetry leaves the body as text in res.error.
        throw new Error(apiErrorText(res.error) || data.error || data.detail || t('restore.scanFail'));
      }
      if (res.status === 202 || data.async) {
        // The result is reported when the progress polling sees the scan finish.
        background = true;
        await loadScanProgress();
        return;
      }
      reportScanResult(data);
      await loadFiles(selectedEnv);
    } catch (e: unknown) {
      notify(false, e instanceof Error ? e.message : t('restore.scanFail'));
    } finally {
      if (!background) setBusy('');
    }
  };

  const cancelScan = async () => {
    try {
      setBusy('');
      setScanProgress(null);
      const res = await fetchWithRetry('/api/v1/guardium/restore/scan/cancel', { method: 'POST' });
      if (!res.ok) throw new Error(res.error || t('restoreUi.scanStopFail'));
      notify(false, t('restoreUi.scanStopped'));
      if (selectedEnv) {
        await loadFiles(selectedEnv);
      }
    } catch (e: unknown) {
      notify(false, e instanceof Error ? e.message : t('restoreUi.scanStopFail'));
    }
  };

  const toggleFile = (name: string) => {
    setSelectedFiles((prev) => {
      const next = new Set(prev);
      if (next.has(name)) next.delete(name);
      else next.add(name);
      return next;
    });
  };

  // The header "all" checkbox covers ALL files matching the filter (not just the visible page); with no filter it is the whole list.
  const allFilteredSelected = filteredFiles.length > 0 && filteredFiles.every((f) => selectedFiles.has(f.file_name));
  const toggleAll = () => {
    if (allFilteredSelected) {
      setSelectedFiles((prev) => {
        const next = new Set(prev);
        for (const f of filteredFiles) next.delete(f.file_name);
        return next;
      });
    } else {
      setSelectedFiles((prev) => {
        const next = new Set(prev);
        for (const f of filteredFiles) next.add(f.file_name);
        return next;
      });
    }
  };

  const selectPending = () => {
    setSelectedFiles(new Set(files.filter((f) => f.status !== 'done').map((f) => f.file_name)));
  };

  // Selects the not-yet-completed files whose data date is within [rangeFrom, rangeTo].
  const selectDateRange = () => {
    const picked = files.filter((f) => {
      const d = (f.data_date || '').slice(0, 10);
      if (!d || f.status === 'done' || f.status === 'error') return false;
      if (rangeFrom && d < rangeFrom) return false;
      if (rangeTo && d > rangeTo) return false;
      return true;
    });
    setSelectedFiles(new Set(picked.map((f) => f.file_name)));
    notify(picked.length > 0, picked.length > 0 ? t('restoreUi.rangeCount', { n: picked.length }) : t('restoreUi.rangeNone'));
  };

  const selectAvailable = () => {
    const availableList = files
      .filter((f) => f.status === 'available')
      .map((f) => f.file_name);
    if (availableList.length === 0) return;
    const allSelected =
      availableList.every((name) => selectedFiles.has(name)) &&
      selectedFiles.size === availableList.length;
    if (allSelected) {
      setSelectedFiles(new Set());
    } else {
      setSelectedFiles(new Set(availableList));
    }
  };

  const queueRestore = async (fileNames: string[]) => {
    const result = await fetchWithRetry<{ status: string; files: number; companions?: string[] }>('/api/v1/guardium/restore/start', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ env_id: selectedEnv, files: fileNames }),
      timeoutMs: 30_000,
    });
    if (!result.ok || result.data?.status !== 'started') {
      throw new Error(result.error || t('restore.startFail'));
    }
    return { files: result.data.files, companions: result.data.companions?.length ?? 0 };
  };

  const selectedDone = useMemo(() => files.filter((f) => selectedFiles.has(f.file_name) && f.status === 'done').map((f) => f.file_name), [files, selectedFiles]);
  const startVerify = async () => {
    if (!selectedEnv || selectedDone.length === 0) return;
    setBusy('verify');
    try {
      const res = await fetchWithRetry<{ status: string; files: number }>('/api/v1/guardium/restore/verify', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ env_id: selectedEnv, files: selectedDone }),
        timeoutMs: 30_000,
      });
      if (!res.ok || res.data?.status !== 'started') throw new Error(res.error || t('restore.startFail'));
      setVerifyState({ running: true, files_done: 0, files: selectedDone });
      notify(true, t('restoreUi.verifyStarted', { n: res.data.files }));
    } catch (e: unknown) {
      notify(false, e instanceof Error ? e.message : t('restore.startFail'));
    } finally {
      setBusy('');
    }
  };

  const startRestore = async () => {
    if (!selectedEnv || selectedFiles.size === 0) return;
    setBusy('start');
    try {
      const queued = await queueRestore(Array.from(selectedFiles));
      notify(true, queued.companions > 0
        ? t('restoreUi.queuedWithMonthStart', { n: queued.files, m: queued.companions })
        : t('restoreUi.queuedForFiles', { n: queued.files }));
      loadProgress();
    } catch (e: unknown) {
      notify(false, e instanceof Error ? e.message : t('restore.startFail'));
    } finally {
      setBusy('');
    }
  };

  // Resume: the not-yet-completed files of the last selection (for a stopped/failed restore).
  const [resumeRemaining, setResumeRemaining] = useState(0);
  const loadResumeInfo = useCallback(async (envId: string) => {
    if (!envId) { setResumeRemaining(0); return; }
    try {
      const res = await fetch(`/api/v1/guardium/restore/resume?env_id=${encodeURIComponent(envId)}`);
      if (!res.ok) { setResumeRemaining(0); return; }
      const data = localizeApiBody(await res.json());
      setResumeRemaining(typeof data.remaining === 'number' ? data.remaining : 0);
    } catch {
      setResumeRemaining(0);
    }
  }, []);

  const resumeRestore = async () => {
    const envId = progress?.env_id || selectedEnv;
    if (!envId || busy === 'resume') return;
    setBusy('resume');
    try {
      const res = await fetchWithRetry<{ status: string; files: number }>('/api/v1/guardium/restore/resume', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ env_id: envId }),
        timeoutMs: 30_000,
      });
      if (!res.ok || res.data?.status !== 'started') throw new Error((res.data as { error?: string } | undefined)?.error || res.error || t('i18nExtra.restore.resumeFail'));
      notify(true, t('i18nExtra.restore.resumeStarted', { n: res.data.files }));
      await loadProgress();
      if (selectedEnv) await loadFiles(selectedEnv);
    } catch (e: unknown) {
      notify(false, e instanceof Error ? e.message : t('i18nExtra.restore.resumeFail'));
    } finally {
      setBusy('');
    }
  };

  const stopRestore = async () => {
    setBusy('stop');
    try {
      // We do not show "stopped" before the server confirms: first "stopping", then the real state.
      setProgress((prev) => (prev ? { ...prev, current_stage: 'stopping' } : prev));
      const res = await fetchWithRetry('/api/v1/guardium/restore/stop', { method: 'POST' });
      if (!res.ok) throw new Error(res.error || t('restoreUi.stopFail'));
      notify(true, t('restore.stopping'));
      // Depending on the stage (import/stream), stopping can take a few seconds: the status is polled.
      for (let i = 0; i < 40; i++) {
        await loadProgress();
        const latest = await fetch('/api/v1/guardium/restore/progress').then((r) => (r.ok ? r.json() : null)).catch(() => null);
        if (latest && latest.is_running === false) break;
        await new Promise((resolve) => setTimeout(resolve, 1500));
      }
      await loadProgress();
      if (selectedEnv) {
        await loadFiles(selectedEnv);
      }
    } catch (e: unknown) {
      notify(false, e instanceof Error ? e.message : t('restoreUi.stopFail'));
      await loadProgress();
    } finally {
      setBusy('');
    }
  };

  const handleRemoveSecretErrors = async () => {
    const count = files.filter(isSecretError).length;
    // The server rejects a request without an environment; nothing is deleted unless an environment is selected.
    if (count === 0 || !selectedEnv) return;
    if (!(await ask({ title: t('restore.removeSecretErrors'), body: t('restore.removeSecretErrorsConfirm', { n: count }), confirmLabel: t('restore.removeSecretErrors') }))) {
      return;
    }
    setBusy('remove_secret_errors');
    try {
      const res = await fetchWithRetry('/api/v1/guardium/restore/files/delete-secret-errors', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ env_id: selectedEnv }),
      });
      if (res.ok) {
        const data = res.data || {};
        const removed = data.deleted_count ?? count;
        notify(true, t('restore.removeSecretErrorsDone', { n: removed }));
        setSelectedFiles((prev) => {
          const next = new Set(prev);
          for (const f of files) {
            if (isSecretError(f)) {
              next.delete(f.file_name);
            }
          }
          return next;
        });
        if (selectedEnv) {
          await loadFiles(selectedEnv, deviceFilter);
        } else {
          setFiles((prev) => prev.filter((f) => !isSecretError(f)));
        }
      } else {
        notify(false, t('restoreUi.removeSecretErrorsFail', { err: res.error || `HTTP ${res.status}` }));
      }
    } catch (err: unknown) {
      notify(false, err instanceof Error ? err.message : t('restoreUi.actionFail'));
    } finally {
      setBusy('');
    }
  };

  const currentEnv = envs.find((e) => e.env_id === selectedEnv);
  const isScanning = busy === 'scan' || scanProgress?.running === true;
  const scanEnv = scanProgress?.env_id ? envs.find((e) => e.env_id === scanProgress.env_id) : currentEnv;
  const totalBytes = files.reduce((a, f) => a + (f.size_bytes || 0), 0);
  const doneCount = files.filter((f) => f.status === 'done').length;
  const errorCount = files.filter((f) => f.status === 'error').length;
  const secretErrorCount = files.filter(isSecretError).length;
  const availableCount = files.filter((f) => f.status === 'available').length;
  const discoveredCount = files.filter((f) => f.status === 'discovered').length;
  const isRunning = progress?.is_running === true;
  useEffect(() => {
    if (isRunning) { setResumeRemaining(0); return; }
    void loadResumeInfo(progress?.env_id || selectedEnv);
  }, [isRunning, progress?.env_id, progress?.current_stage, selectedEnv, loadResumeInfo]);

  // File status -> badge tone (secret errors are a warning: fixable by adding the right shared secret).
  const FILE_TONE: Record<string, BadgeTone> = { available: 'ok', discovered: 'neutral', restoring: 'running', done: 'ok', error: 'danger', secret_error: 'warn' };
  const fileState = (f: RestoreFile) => (isSecretError(f) ? 'secret_error' : f.status);
  const sortHeader = (field: SortField, label: string, align: 'left' | 'right' = 'left') => (
    <button
      type="button"
      onClick={() => handleSort(field)}
      title={t('restore.clickToSort')}
      aria-sort={sortField === field ? (sortDir === 'asc' ? 'ascending' : 'descending') : undefined}
      className={`group inline-flex items-center gap-1 hover:text-foreground ${align === 'right' ? 'justify-end w-full' : ''}`}
    >
      <span>{label}</span>
      {sortField === field
        ? sortDir === 'asc' ? <ArrowUp className="h-3 w-3 text-primary shrink-0" /> : <ArrowDown className="h-3 w-3 text-primary shrink-0" />
        : <ArrowUpDown className="h-3 w-3 opacity-0 group-hover:opacity-40 transition-opacity shrink-0" />}
    </button>
  );
  const restoreOne = async (targetName: string) => {
    setSelectedFiles(new Set([targetName]));
    setErrorModalFile(null);
    setBusy('start');
    try {
      await queueRestore([targetName]);
      notify(true, t('restoreUi.fileRestoreStarted', { name: targetName }));
      await loadProgress();
    } catch (err) {
      notify(false, err instanceof Error ? err.message : t('restore.startFail'));
    } finally {
      setBusy('');
    }
  };
  const closeForm = () => {
    setShowForm(false);
    setForm(emptyForm);
    setEditingEnv(null);
    setDiscoveredPaths([]);
  };
  const inputCls = 'w-full rounded-md border border-border-strong bg-background px-3 py-1.5 text-sm text-foreground focus:border-primary focus:outline-none';
  const scanPct = scanProgress && scanProgress.total_files > 0 ? Math.round((scanProgress.tested_files / scanProgress.total_files) * 100) : 0;
  const statusCounts = files.reduce<Record<string, number>>((acc, f) => { acc[f.status] = (acc[f.status] || 0) + 1; return acc; }, {});

  const envCols: Column<RestoreEnv>[] = [
    {
      key: 'name',
      header: t('restore.colEnv'),
      render: (env) => (
        <div className="min-w-0">
          <p className="max-w-[260px] truncate font-medium text-foreground" title={env.name}>{env.name}</p>
          <p className="font-mono text-xs text-muted">{env.source_type || 'ssh'}</p>
        </div>
      ),
    },
    {
      key: 'where',
      header: t('restore.colLocation'),
      render: (env) => (
        <div className="min-w-0 text-xs text-muted space-y-0.5">
          {env.archive_host && <p className="flex items-center gap-1"><HardDrive className="h-3.5 w-3.5" />{env.archive_host}:{env.archive_port}</p>}
          <p className="flex items-center gap-1" title={(env.archive_paths || []).join('\n') || undefined}>
            <FolderOpen className="h-3.5 w-3.5" />
            {env.archive_paths && env.archive_paths.length > 1
              ? <>{env.archive_paths[0]} <span className="font-medium text-foreground">{t('restoreUi.moreDirs', { n: env.archive_paths.length - 1 })}</span></>
              : env.archive_path}
          </p>
        </div>
      ),
    },
    {
      key: 'auto',
      header: <span className="inline-flex items-center gap-1">{t('restore.colSchedule')}<InfoHint text={t('restore.autoRestoreTip')} side="top" testId="archive-auto-restore-hint" /></span>,
      render: (env) => (
        <div className="space-y-0.5">
          <StatusBadge tone={env.auto_restore_enabled ? 'ok' : 'neutral'} label={env.auto_restore_enabled ? autoScheduleLabel(env) : t('restore.autoOff')} />
          {env.auto_restore_enabled && env.last_auto_restore_date && !env.last_auto_restore_date.startsWith('1970') && (
            <p className="text-xs text-muted">{t('restore.autoLastRun', { date: fmtDay(env.last_auto_restore_date) })}</p>
          )}
        </div>
      ),
    },
  ];

  const fileCols: Column<RestoreFile>[] = [
    {
      // Date and device share a cell (both sortable) so the file name has room at 1280.
      key: 'date',
      header: <span className="inline-flex items-center gap-2">{sortHeader('data_date', t('restore.colDataDate'))}{sortHeader('device', t('restore.colDevice'))}</span>,
      render: (f) => (
        <div className="min-w-0">
          <p className="whitespace-nowrap tabular-nums text-foreground">{fmtDay(f.data_date)}</p>
          <p className="whitespace-nowrap text-xs text-muted">{f.device}</p>
        </div>
      ),
    },
    {
      key: 'file',
      header: sortHeader('file_name', t('restore.colFile')),
      render: (f) => (
        <div className="min-w-0">
          <p className="whitespace-nowrap text-foreground" title={[f.file_name, restoreErrorText(f.last_error, locale)].filter(Boolean).join('\n')}>{middleEllipsis(f.file_name, 36)}</p>
          <p className="max-w-[360px] truncate font-mono text-xs text-muted" title={f.file_path || ''}>{f.file_path || '—'}<span className="ml-2">.{f.format_version}</span></p>
        </div>
      ),
    },
    { key: 'size', header: sortHeader('size_bytes', t('restore.colSize'), 'right'), className: 'whitespace-nowrap text-right tabular-nums text-muted', headerClassName: 'text-right', render: (f) => fmtBytes(f.size_bytes) },
    {
      key: 'status',
      header: <span className="inline-flex items-center gap-2">{sortHeader('status', t('restore.colStatus'))}{sortHeader('restore_duration_sec', t('restore.colDuration'))}</span>,
      className: 'whitespace-nowrap',
      render: (f) => {
        const st = fileState(f);
        return (
          <div>
            <StatusBadge
              tone={FILE_TONE[st] ?? 'neutral'}
              pulse={st === 'restoring'}
              label={st === 'secret_error' ? t('restore.statusSecretError') : fileStatusLabel(f.status)}
              title={f.last_error ? restoreErrorText(f.last_error, locale) : undefined}
            />
            {f.status === 'done' && f.restore_duration_sec ? <p className="mt-0.5 text-xs tabular-nums text-muted">{fmtDuration(f.restore_duration_sec, locale)}</p> : null}
            {isRunning && progress?.current_file === f.file_name && (
              <p className="mt-0.5 text-xs text-muted">
                {progress.current_stage && stageKeyMap[progress.current_stage] ? t(stageKeyMap[progress.current_stage]) : progress.current_stage}
                {progress.current_file_total_sqls && progress.current_file_total_sqls > 0 ? ` ${Math.round(((progress.current_file_sqls || 0) / progress.current_file_total_sqls) * 100)}%` : ''}
              </p>
            )}
          </div>
        );
      },
    },
    {
      // Sessions/SQL with the ignored count under it; both stay sortable from the header.
      key: 'sql',
      header: <span className="inline-flex items-center justify-end gap-2 w-full">{sortHeader('sessions', t('restore.colSessionSql'))}{sortHeader('duplicates', t('restore.colIgnored'))}</span>,
      headerClassName: 'text-right',
      className: 'whitespace-nowrap text-right tabular-nums',
      render: (f) => (
        <div>
          <p>{f.sessions > 0 ? `${f.sessions} / ${f.sqls}` : '—'}</p>
          {f.status === 'done' && <p className="text-xs text-muted">{t('restore.ignoredN', { n: fmtNum(f.duplicates || 0) })}</p>}
        </div>
      ),
    },
    {
      key: 'proof',
      header: <span title={t('restoreUi.integrityTip')}>{t('restoreUi.colIntegrity')}</span>,
      className: 'whitespace-nowrap',
      render: (f) => f.status === 'done' ? (
        <ProofBadge
          status={proofs[`${f.env_id}|${f.file_name}`]?.status || 'none'}
          title={proofs[`${f.env_id}|${f.file_name}`]?.file_sha256 ? `SHA-256 ${proofs[`${f.env_id}|${f.file_name}`]?.file_sha256}` : t('restoreUi.integrityTip')}
          onClick={(e) => { e.stopPropagation(); void openFileDetail(f); }}
        />
      ) : <span className="text-muted">—</span>,
    },
  ];

  return (
    <div className="space-y-3 p-4 sm:p-6">
      {/* The hub header already names the page: here only the worker state, a hint and the setup action. */}
      <Toolbar
        filters={
          <span className="inline-flex items-center gap-1.5">
            {workerOnline !== null && (
              <StatusBadge
                tone={workerOnline ? 'ok' : 'danger'}
                label={workerOnline ? t('restoreUi.workerActive') : t('restoreUi.workerOffline')}
                title={workerStatus
                  ? t('restoreUi.workerTip', { service: workerStatus.service, uptime: Math.round((workerStatus.uptime_seconds || 0) / 60), ram: Math.round(workerStatus.memory_alloc_mb || 0) })
                  : t('restoreUi.workerUnreachable')}
                testId="archive-worker-state"
              />
            )}
            <InfoHint text={t('restore.subtitle')} guide="integrations/guardium/archive/" testId="archive-subtitle-hint" />
          </span>
        }
        actions={!canConfigure ? <AdminOnlyNote /> : (
          <Button variant="secondary" size="sm" onClick={() => { setForm(emptyForm); setEditingEnv(null); setShowForm(true); }} data-testid="archive-add-env">
            <Plus className="h-3.5 w-3.5" />
            {t('restore.addEnv')}
          </Button>
        )}
      />

      {msg && (
        <div className="flex items-start gap-2">
          <div className="min-w-0 flex-1"><Notice tone={msg.ok ? 'ok' : 'danger'} role={msg.ok ? 'status' : 'alert'} testId="archive-notice">{msg.text}</Notice></div>
          <Button variant="ghost" size="icon-sm" onClick={() => setMsg(null)} aria-label={t('restore.close')} title={t('restore.close')}><X className="h-3.5 w-3.5" /></Button>
        </div>
      )}

      {/* Scan progress, shown once while a scan runs. */}
      {scanProgress?.running && (
        <Card
          variant="setting"
          testId="archive-scan-progress"
          heading={<span className="inline-flex items-center gap-2"><StatusBadge tone="running" pulse label={scanProgress.phase === 'discovering' ? t('restore.scanProgressPhaseDiscovering') : t('restore.scanProgressPhaseVerifying')} />{scanEnv && <span className="text-xs text-muted">{scanEnv.name} ({scanEnv.archive_host})</span>}</span>}
          actions={<Button variant="danger" size="sm" onClick={cancelScan} disabled={!canRestore}><Square className="h-3.5 w-3.5 fill-current" />{t('restore.cancelScan')}</Button>}
        >
          <KpiRow className="grid-cols-3">
            <Kpi compact label={t('restoreUi.scanTested')} value={scanProgress.total_files > 0 ? `${scanProgress.tested_files}/${scanProgress.total_files}` : '—'} sub={scanProgress.total_files > 0 ? `${scanPct}%` : undefined} />
            <Kpi compact label={t('restoreUi.scanAvailable')} value={scanProgress.available_count} tone="success" />
            <Kpi compact label={t('restoreUi.scanSecretErrorsLabel')} value={scanProgress.error_count} tone={scanProgress.error_count > 0 ? 'warning' : 'default'} />
          </KpiRow>
          {scanProgress.total_files > 0 && (
            <div className="mt-3 h-1.5 w-full overflow-hidden rounded-full bg-surface-2" role="progressbar" aria-valuenow={scanPct} aria-valuemin={0} aria-valuemax={100}>
              <div className="h-full rounded-full bg-primary transition-all duration-300" style={{ width: `${Math.max(2, scanPct)}%` }} />
            </div>
          )}
          {scanProgress.current_file && <p className="mt-2 truncate font-mono text-xs text-muted" title={scanProgress.current_file}>{scanProgress.current_file}</p>}
        </Card>
      )}

      <Panel
        title={t('restore.envsTitle')}
        rule
        bodyClassName="p-0"
        actions={<span className="text-xs text-muted tabular-nums">{t('restore.envCount', { n: envs.length })}</span>}
      >
        {!envsLoaded ? (
          <SkeletonRows rows={2} cols={3} />
        ) : (
          <DataTable
            dense
            columns={envCols}
            rows={envs}
            rowKey={(env) => env.env_id}
            onRowClick={(env) => setSelectedEnv(env.env_id)}
            rowCurrent={(env) => env.env_id === selectedEnv}
            rowLabel={(env) => env.name}
            testId="archive-envs"
            rowTestId="archive-env-row"
            emptyTitle={t('restore.noEnv')}
            rowActions={(env) => (
              <RowActions
                menuLabel={t('restore.envActions', { name: env.name })}
                toggle={{ checked: !!env.auto_restore_enabled, onChange: () => void toggleAutoRestore(env), label: t('restore.autoRestore'), disabled: busy === 'auto-' + env.env_id || !canConfigure, testId: 'archive-auto-toggle' }}
                items={[
                  { id: 'run', label: t('restore.autoRunNow'), icon: Play, title: t('restore.autoRunNowTip'), hidden: !env.auto_restore_enabled, disabled: !canRestore || busy === 'trigger-' + env.env_id || isRunning, onSelect: () => void triggerAutoRestoreNow(env), testId: 'archive-run-now' },
                  { id: 'edit', label: t('restore.editEnv'), icon: Pencil, hidden: !canConfigure, onSelect: () => editEnv(env), testId: 'archive-edit-env' },
                  { id: 'delete', label: t('common.delete'), icon: Trash2, danger: true, hidden: !canConfigure, disabled: busy === 'del-' + env.env_id, onSelect: () => void deleteEnv(env.env_id), testId: 'archive-delete-env' },
                ]}
              />
            )}
          />
        )}
      </Panel>

      {progress && (progress.is_running || progressKey(progress) !== dismissedProgress) && (progress.is_running || !!progress.last_error || (progress.files_done > 0 && envs.some((e) => e.env_id === progress.env_id))) && (() => {
        const fileFraction = progress.current_file_total_sqls && progress.current_file_total_sqls > 0 ? (progress.current_file_sqls || 0) / progress.current_file_total_sqls : 0;
        const overallPct = progress.files_total ? Math.min(100, Math.round(((progress.files_done + fileFraction) / progress.files_total) * 100)) : 0;
        const stage = progress.current_stage && stageKeyMap[progress.current_stage] ? t(stageKeyMap[progress.current_stage]) : progress.current_stage || '—';
        return (
          <Card
            variant="setting"
            testId="archive-restore-progress"
            heading={<span className="inline-flex items-center gap-2">{t('restore.progressTitle')}<StatusBadge tone={isRunning ? 'running' : progress.last_error ? 'danger' : 'ok'} pulse={isRunning} label={isRunning ? stage : progress.last_error ? t('restoreUi.progressErrorTag') : t('restore.progressDone')} /></span>}
            actions={
              <>
                {isRunning && (
                  <Button variant="danger" size="sm" onClick={stopRestore} disabled={!canRestore || busy === 'stop' || progress.current_stage === 'stopping'} title={t('i18nExtra.restore.stopTip')}>
                    <Square className="h-3.5 w-3.5 fill-current" />
                    {busy === 'stop' || progress.current_stage === 'stopping' ? t('i18nExtra.restore.stopping') : t('common.stop')}
                  </Button>
                )}
                {!isRunning && resumeRemaining > 0 && (
                  <Button variant="secondary" size="sm" onClick={resumeRestore} loading={busy === 'resume'} disabled={!canRestore || busy === 'resume'} title={t('i18nExtra.restore.resumeTip', { n: resumeRemaining })}>
                    {busy !== 'resume' && <Play className="h-3.5 w-3.5" />}
                    {t('i18nExtra.restore.resume', { n: resumeRemaining })}
                  </Button>
                )}
                {!isRunning && progress.last_error && (
                  <Button variant="ghost" size="icon-sm" onClick={() => setDismissedProgress(progressKey(progress))} aria-label={t('restore.close')} title={t('restore.close')}><X className="h-3.5 w-3.5" /></Button>
                )}
              </>
            }
          >
            <KpiRow className={progress.remote ? 'grid-cols-2' : 'grid-cols-3'}>
              <Kpi compact label={t('restore.pFiles')} value={`${progress.files_done}/${progress.files_total}`} sub={`${overallPct}%`} />
              {progress.remote ? (
                <Kpi compact label={t('restoreUi.remoteEvents')} value={fmtNum(progress.events_processed ?? 0)} />
              ) : (
                <>
                  <Kpi compact label={t('restore.pSessions')} value={fmtNum(progress.total_sessions)} />
                  <Kpi compact label={t('restore.pSql')} value={fmtNum(progress.total_sqls)} />
                </>
              )}
            </KpiRow>
            <div className="mt-3 h-1.5 overflow-hidden rounded-full bg-surface-2" role="progressbar" aria-valuenow={overallPct} aria-valuemin={0} aria-valuemax={100}>
              <div className="h-full bg-primary transition-all duration-300" style={{ width: `${overallPct}%` }} />
            </div>
            {(progress.current_file || progress.current_file_date) && (
              <MetaList
                className="mt-2"
                items={[
                  { label: t('restoreUi.progressDate'), value: <span className="font-mono">{progress.current_file_date}</span>, hidden: !progress.current_file_date },
                  { label: t('restore.colFile'), value: <span className="block max-w-[420px] truncate font-mono" title={progress.current_file}>{progress.current_file}</span>, hidden: !progress.current_file },
                  { label: t('restore.colSessionSql'), value: `${fmtNum(progress.current_file_sqls || 0)} / ${fmtNum(progress.current_file_total_sqls || 0)} (${fmtPct(fileFraction * 100, 0)})`, hidden: !(progress.current_file_total_sqls && progress.current_file_total_sqls > 0) },
                ]}
              />
            )}
            {progress.remote && <p className="mt-2 text-xs text-muted">{t('restoreUi.remoteRunning')}</p>}
            {progress.last_error && <div className="mt-2"><Notice tone="danger" role="alert">{restoreErrorText(progress.last_error, locale)}</Notice></div>}
            {progress.ignored_samples && progress.ignored_samples.length > 0 && (
              <div className="mt-3 border-t border-border/50 pt-3 text-xs">
                <Button variant="ghost" size="sm" onClick={() => setProgressSamplesOpen((prev) => !prev)} aria-expanded={progressSamplesOpen}>
                  {progressSamplesOpen ? <ChevronUp className="h-3.5 w-3.5" /> : <ChevronDown className="h-3.5 w-3.5" />}
                  {t('restoreUi.ignoredSamplesTitle', { n: progress.ignored_samples.length })}
                </Button>
                <InfoHint text={t('restoreUi.comparedWithClickHouse')} side="top" />
                {progressSamplesOpen && (
                  <div className="mt-2 grid grid-cols-1 gap-2.5 md:grid-cols-3">
                    {progress.ignored_samples.map((s, idx) => (
                      <div key={idx} className="space-y-1.5 rounded border border-border/70 bg-surface-2/70 p-3 text-xs">
                        <div className="flex items-center justify-between border-b border-border/40 pb-1">
                          <span className="font-mono font-medium text-foreground">{t('restoreUi.sampleNo', { n: idx + 1 })}</span>
                          <span className="font-mono text-xs text-muted">{s.verb || 'SQL'}</span>
                        </div>
                        <MetaList layout="grid" items={[
                          { label: t('restoreUi.lblTime').replace(/:$/, ''), value: <span className="font-mono">{s.time}</span> },
                          { label: 'Session', value: <span className="font-mono">{s.session_id}</span> },
                          { label: t('restoreUi.lblUser').replace(/:$/, ''), value: `${s.db_user || '—'} (${s.client_ip || '—'})` },
                          { label: t('restoreUi.lblFirstWritten').replace(/:$/, ''), value: <span className="font-mono">{s.existing_received_at}</span>, hidden: !s.existing_received_at },
                        ]} />
                        <div className="max-h-16 overflow-y-auto break-all rounded bg-surface/90 p-1.5 font-mono text-xs text-foreground" title={s.sql_query}>{s.sql_query || '—'}</div>
                        <p className="text-xs text-muted">{locale === 'en' && s.reason_en ? s.reason_en : s.reason}</p>
                      </div>
                    ))}
                  </div>
                )}
              </div>
            )}
          </Card>
        );
      })()}

      {(currentEnv || deviceFilter) && (
        <div data-testid="archive-files"><Panel
          rule
          bodyClassName="p-0"
          title={deviceFilter
            ? currentEnv ? t('restore.deviceFilesTitle', { device: deviceFilter, env: currentEnv.name }) : t('restore.deviceFilesNoEnv', { device: deviceFilter })
            : t('restore.filesTitle')}
          actions={deviceFilter ? (
            <Button
              variant="ghost"
              size="sm"
              onClick={() => {
                setDeviceFilter('');
                window.history.replaceState({}, '', `${window.location.pathname}?tab=archive`);
                loadFiles(selectedEnv, '');
              }}
              title={t('restore.clearDeviceFilter')}
            >
              <Filter className="h-3.5 w-3.5" />
              {t('restore.deviceFilter', { device: deviceFilter })}
              <X className="h-3.5 w-3.5" />
            </Button>
          ) : undefined}
        >
          <div className="border-b border-border px-4 py-2">
            <KpiRow className="grid-cols-3 md:grid-cols-6" testId="archive-files-kpis">
              <Kpi compact label={t('restore.kpiFiles')} value={files.length} sub={fmtBytes(totalBytes)} />
              <Kpi compact label={t('restore.kpiAvailable')} value={availableCount} tone={availableCount ? 'success' : 'default'} />
              <Kpi compact label={t('restore.kpiDiscovered')} value={discoveredCount} />
              <Kpi compact label={t('restore.kpiDone')} value={doneCount} />
              <Kpi compact label={t('restore.kpiError')} value={errorCount} tone={errorCount ? 'danger' : 'default'} />
              <Kpi compact label={t('restore.kpiSecret')} value={secretErrorCount} tone={secretErrorCount ? 'warning' : 'default'} />
            </KpiRow>
          </div>
          <div className="border-b border-border px-4 py-2">
            <Toolbar
              search={{ value: fileQuery, onChange: setFileQuery, placeholder: t('restoreUi.filesFilterPlaceholder'), label: t('restoreUi.filesFilterLabel'), testId: 'archive-file-search' }}
              segmented={
                <SegmentedFilter
                  label={t('restoreUi.filesStatusLabel')}
                  value={fileStatusFilter || 'all'}
                  onChange={(v) => setFileStatusFilter(v === 'all' ? '' : v)}
                  testId="archive-file-status"
                  options={[
                    { id: 'all', label: t('restoreUi.filesStatusAll'), count: files.length },
                    ...fileStatusOptions.map((st) => ({ id: st, label: fileStatusLabel(st), count: statusCounts[st] || 0 })),
                  ]}
                />
              }
              meta={selectedFiles.size > 0 ? t('restoreUi.filesSelectedInfo', { n: selectedFiles.size }) : undefined}
              actions={
                <>
                  <Button variant="secondary" size="sm" onClick={scan} loading={isScanning} disabled={!canRestore || isScanning || !selectedEnv} title={selectedEnv ? t('restore.scanTip') : t('restore.scanNeedsEnv')} data-testid="archive-scan">
                    {!isScanning && <RefreshCw className="h-3.5 w-3.5" />}
                    {isScanning ? t('restore.scanning') : t('restore.scanServer')}
                  </Button>
                  <Button variant="primary" size="sm" onClick={startRestore} loading={busy === 'start'} disabled={!canRestore || busy === 'start' || isRunning || selectedFiles.size === 0 || !selectedEnv} data-testid="archive-restore-selected">
                    {busy !== 'start' && <Play className="h-3.5 w-3.5" />}
                    {t('restore.restoreSelected', { n: selectedFiles.size })}
                  </Button>
                  <RowActions
                    menuLabel={t('restore.filesMore')}
                    testId="archive-files-actions"
                    items={[
                      { id: 'sel-available', label: `${t('restore.selectAvailable')} (${availableCount})`, icon: CheckCircle2, title: t('restore.selectAvailableTip'), disabled: isRunning || availableCount === 0, onSelect: selectAvailable },
                      { id: 'sel-pending', label: t('restore.selectPending'), icon: ChevronDown, title: t('restore.selectPendingTip'), disabled: isRunning || files.every((f) => f.status === 'done'), onSelect: selectPending },
                      {
                        id: 'verify',
                        label: verifyState?.running ? t('restoreUi.verifyProgress', { d: verifyState.files_done, n: verifyState.files?.length || 0 }) : t('restoreUi.verifySelected', { n: selectedDone.length }),
                        icon: ShieldCheck,
                        title: t('restoreUi.verifySelectedTip'),
                        disabled: !canRestore || busy === 'verify' || isRunning || !!verifyState?.running || selectedDone.length === 0 || !selectedEnv,
                        onSelect: () => void startVerify(),
                        testId: 'archive-verify',
                      },
                      { id: 'remove-secret', label: `${t('restore.removeSecretErrors')} (${secretErrorCount})`, icon: Key, disabled: !canRestore || isRunning || !selectedEnv || secretErrorCount === 0 || busy === 'remove_secret_errors', onSelect: () => void handleRemoveSecretErrors(), testId: 'archive-remove-secret-errors' },
                    ]}
                  />
                  <InfoHint text={t('restoreUi.verifySelectedTip')} side="top" testId="archive-verify-hint" />
                </>
              }
            />
            <div className="mt-2">
              <span className="inline-flex items-center gap-1.5 whitespace-nowrap text-xs" title={t('restoreUi.rangeSelectTip')}>
                  <span className="text-muted">{t('restoreUi.rangeLabel')}</span>
                  <input type="date" value={rangeFrom} max={rangeTo || undefined} onChange={(e) => setRangeFrom(e.target.value)} aria-label={t('restoreUi.rangeFrom')} className="h-8 rounded-md border border-border-strong bg-background px-2 text-xs text-foreground" />
                  <span className="text-muted">–</span>
                  <input type="date" value={rangeTo} min={rangeFrom || undefined} onChange={(e) => setRangeTo(e.target.value)} aria-label={t('restoreUi.rangeTo')} className="h-8 rounded-md border border-border-strong bg-background px-2 text-xs text-foreground" />
                  <Button variant="secondary" size="sm" onClick={selectDateRange} disabled={isRunning || (!rangeFrom && !rangeTo)}>{t('restoreUi.rangeSelect')}</Button>
                  {(rangeFrom || rangeTo) && <Button variant="ghost" size="sm" onClick={() => { setRangeFrom(''); setRangeTo(''); }}>{t('restoreUi.rangeClear')}</Button>}
                </span>
            </div>
          </div>
          {files.length === 0 && !filesLoaded && (selectedEnv || deviceFilter) ? (
            <SkeletonTable rows={5} cols={6} className="m-4" />
          ) : (
            <div className="max-h-[480px] overflow-auto">
              <DataTable
                dense
                stickyHeader
                columns={fileCols}
                rows={pagedFiles}
                rowKey={(f) => f.file_name}
                testId="archive-files-table"
                rowTestId="archive-file-row"
                emptyTitle={files.length === 0 ? t('restore.noFiles') : t('restoreUi.filesNoMatch')}
                selectable={{
                  isSelected: (f) => selectedFiles.has(f.file_name),
                  onToggleRow: (f) => toggleFile(f.file_name),
                  allSelected: allFilteredSelected,
                  onToggleAll: toggleAll,
                }}
                rowActions={(f) => (
                  <RowActions
                    menuLabel={t('restore.fileActions', { name: f.file_name })}
                    items={[
                      { id: 'error', label: t('restore.errorReason'), icon: AlertCircle, hidden: !(f.status === 'error' || isSecretError(f)), onSelect: () => setErrorModalFile(f), testId: 'archive-file-error' },
                      { id: 'samples', label: t('restoreUi.samples'), icon: Eye, title: t('restoreUi.samplesTip'), hidden: f.status !== 'done', onSelect: () => void openFileDetail(f), testId: 'archive-file-samples' },
                      { id: 'restore', label: t('restoreUi.restoreThisFile'), icon: Play, disabled: !canRestore || busy === 'start' || isRunning || !selectedEnv, onSelect: () => void restoreOne(f.file_name), testId: 'archive-file-restore' },
                    ]}
                  />
                )}
              />
            </div>
          )}
          {filteredFiles.length > 0 && (
            <div className="flex items-center justify-end gap-2 border-t border-border px-4 py-1.5 text-xs text-muted">
              <span>{t('restoreUi.filesPageInfo', { from: safeFilePage * FILES_PAGE_SIZE + 1, to: Math.min((safeFilePage + 1) * FILES_PAGE_SIZE, filteredFiles.length), total: filteredFiles.length })}</span>
              {filePageCount > 1 && (
                <>
                  <Button variant="ghost" size="icon-sm" onClick={() => setFilePage(Math.max(0, safeFilePage - 1))} disabled={safeFilePage === 0} aria-label={t('restoreUi.filesPrev')} title={t('restoreUi.filesPrev')}>‹</Button>
                  <span className="tabular-nums">{safeFilePage + 1} / {filePageCount}</span>
                  <Button variant="ghost" size="icon-sm" onClick={() => setFilePage(Math.min(filePageCount - 1, safeFilePage + 1))} disabled={safeFilePage >= filePageCount - 1} aria-label={t('restoreUi.filesNext')} title={t('restoreUi.filesNext')}>›</Button>
                </>
              )}
            </div>
          )}
        </Panel></div>
      )}

      {/* Environment form: add or edit an archive source (connection, directories, shared secrets, schedule). */}
      <Modal
        open={showForm && canConfigure}
        onClose={closeForm}
        size="xl"
        testId="archive-env-dialog"
        title={form.env_id ? t('restore.editEnvTitleWithName', { name: form.name }) : t('restore.newEnv')}
        footer={
          <>
            <Button variant="ghost" size="sm" onClick={closeForm}>{t('common.cancel')}</Button>
            <Button variant="secondary" size="sm" onClick={testForm} loading={busy === 'test'} disabled={busy === 'test' || (form.source_type !== 'local' && !form.archive_host)}>
              {busy !== 'test' && <Server className="h-3.5 w-3.5" />}
              {t('restore.connectionTest')}
            </Button>
            <Button variant="primary" size="sm" onClick={submitForm} loading={busy === 'form'} disabled={busy === 'form'} data-testid="archive-env-save">
              {t('common.save')}
            </Button>
          </>
        }
      >
        <div className="space-y-4">
          <div className="grid grid-cols-2 gap-4">
            <div>
              <label className="block text-xs text-muted mb-1">{t('restore.envName')}</label>
              <input
                className={inputCls}
                value={form.name}
                onChange={(e) => setForm({ ...form, name: e.target.value })}
                placeholder={t('restore.envNamePh')}
              />
            </div>
            <div>
              <label className="block text-xs text-muted mb-1">{t('guardium.sourceType')}</label>
              <select
                className={inputCls}
                value={form.source_type}
                onChange={(e) => {
                  const sv = e.target.value;
                  setForm({ ...form, source_type: sv, archive_port: sv === 'smb' ? 445 : 22 });
                }}
              >
                {SOURCE_TYPES.map((st) => (
                  <option key={st.value} value={st.value}>{t(st.labelKey)}</option>
                ))}
              </select>
              <p className="text-xs text-muted mt-1">
                {t(SOURCE_TYPES.find((st) => st.value === form.source_type)?.hintKey ?? '')}
              </p>
            </div>
            {form.source_type !== 'local' && (
              <>
                <div>
                  <label className="block text-xs text-muted mb-1">
                    {form.source_type === 'smb' ? t('restore.smbServerIp') : t('restore.archiveServerIp')}
                  </label>
                  <input
                    className={inputCls}
                    value={form.archive_host}
                    onChange={(e) => setForm({ ...form, archive_host: e.target.value })}
                    placeholder="192.0.2.20"
                  />
                </div>
                <div className="grid grid-cols-2 gap-4">
                  <div>
                    <label className="block text-xs text-muted mb-1">
                      {form.source_type === 'smb' ? t('restore.smbPort') : t('restore.sshPort')}
                    </label>
                    <input
                      type="number"
                      className={inputCls}
                      value={form.archive_port}
                      onChange={(e) => setForm({ ...form, archive_port: parseInt(e.target.value || '0', 10) })}
                    />
                  </div>
                  <div>
                    <label className="block text-xs text-muted mb-1">
                      {form.source_type === 'smb' ? t('restore.smbUser') : t('restore.sshUser')}
                    </label>
                    <input
                      className={inputCls}
                      value={form.ssh_user}
                      onChange={(e) => setForm({ ...form, ssh_user: e.target.value })}
                    />
                  </div>
                </div>
              </>
            )}
            {form.source_type === 'smb' && (
              <>
                <div>
                  <label className="block text-xs text-muted mb-1">{t('restore.share')}</label>
                  <input
                    className={inputCls}
                    value={form.smb_share}
                    onChange={(e) => setForm({ ...form, smb_share: e.target.value })}
                    placeholder="guardium_archive"
                  />
                </div>
                <div>
                  <label className="block text-xs text-muted mb-1">{t('restore.domain')}</label>
                  <input
                    className={inputCls}
                    value={form.smb_domain}
                    onChange={(e) => setForm({ ...form, smb_domain: e.target.value })}
                    placeholder="WORKGROUP"
                  />
                </div>
              </>
            )}

            {/* Archive directories and automatic directory discovery */}
            <div className="col-span-2 space-y-3 pt-1 border-t border-border">
              <div className="flex items-center justify-between">
                <div>
                  <div className="flex items-center gap-1">
                    <label className="block text-xs font-semibold text-foreground flex items-center gap-1.5">
                      <FolderOpen className="h-3.5 w-3.5 text-primary" /> {t('restore.archiveDirs')}
                    </label>
                    <InfoHint text={t('restoreUi.multiDirHint')} guide="integrations/guardium/archive/" side="top" testId="archive-dirs-hint" />
                  </div>
                </div>
                {form.source_type !== 'smb' && (
                  <button
                    type="button"
                    onClick={discoverArchivePaths}
                    disabled={discoveringPaths || (form.source_type !== 'local' && !form.archive_host)}
                    className="inline-flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium hover:bg-primary/20 text-primary border border-border rounded-md transition disabled:opacity-50 cursor-pointer"
                    title={t('restore.discoverPaths')}
                  >
                    {discoveringPaths ? (
                      <CubeLoader className="h-3.5 w-3.5 animate-spin" />
                    ) : (
                      <Sparkles className="h-3.5 w-3.5 text-primary" />
                    )}
                    <span>{discoveringPaths ? t('restore.discoveringPaths') : t('restore.discoverPaths')}</span>
                  </button>
                )}
              </div>

              {/* Directory input fields */}
              <div className="space-y-2">
                {form.archive_paths.map((p, idx) => (
                  <div key={idx} className="flex items-center gap-2">
                    <input
                      className={`${inputCls} min-w-0 flex-1 font-mono`}
                      value={p}
                      onChange={(e) => {
                        const next = [...form.archive_paths];
                        next[idx] = e.target.value;
                        setForm({ ...form, archive_paths: next, archive_path: next[0] || '' });
                      }}
                      placeholder={
                        form.source_type === 'local'
                          ? '/var/lib/qubesight/archive-drop'
                          : form.source_type === 'smb'
                            ? 'guardium\\aggregate'
                            : '/archive'
                      }
                    />
                    {form.archive_paths.length > 1 && (
                      <button
                        type="button"
                        onClick={() => {
                          const next = form.archive_paths.filter((_, i) => i !== idx);
                          setForm({ ...form, archive_paths: next, archive_path: next[0] || '' });
                        }}
                        className="p-2 text-muted hover:text-danger transition rounded"
                        title={t('restore.removePath')}
                      >
                        <Trash2 className="h-3.5 w-3.5" />
                      </button>
                    )}
                  </div>
                ))}
                <button
                  type="button"
                  onClick={() => setForm({ ...form, archive_paths: [...form.archive_paths, ''] })}
                  className="inline-flex items-center gap-1.5 text-xs text-primary hover:underline font-medium"
                >
                  <Plus className="h-3.5 w-3.5" />
                  {t('restore.addPath')}
                </button>
              </div>

              {/* Discovered directories panel */}
              {discoveredPaths.length > 0 && (
                <div className="mt-3 space-y-3 border-t border-border pt-3">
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
                  <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
                    {discoveredPaths.map((item) => {
                      const isAdded = form.archive_paths.map((x) => x.trim()).includes(item.path.trim());
                      const isExpanded = !!expandedSamples[item.path];
                      return (
                        <div key={item.path} className="p-3 bg-surface border border-border rounded-md space-y-2.5">
                          <div className="flex items-center justify-between gap-2">
                            <div className="flex items-center gap-2 min-w-0">
                              <FolderOpen className="h-4 w-4 text-primary shrink-0" />
                              <span className="font-mono text-sm font-semibold text-foreground truncate" title={item.path}>
                                {item.path}
                              </span>
                              <span className="text-xs font-medium text-primary shrink-0">
                                {t('restore.filesFound', { n: item.file_count })}
                              </span>
                            </div>
                            <button
                              type="button"
                              onClick={() => addDiscoveredPath(item.path)}
                              disabled={isAdded}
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

                          {/* Preview of the first 10 files */}
                          {item.sample_files && item.sample_files.length > 0 && (
                            <div className="pt-2 border-t border-border/60 text-xs">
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

            {form.source_type !== 'local' && (
              <div>
                <label className="block text-xs text-muted mb-1 flex items-center gap-1">
                  <KeyRound className="h-3 w-3" /> {t('restore.pass')}
                </label>
                <input
                  type="password"
                  className={`${inputCls} font-mono`}
                  value={form.ssh_password}
                  onChange={(e) => setForm({ ...form, ssh_password: e.target.value })}
                  placeholder={form.env_id ? t('restore.passKept') : '••••••••'}
                />
              </div>
            )}
            <div className="col-span-2 space-y-2">
              <div className="flex items-center gap-1">
                <label className="block text-xs text-muted flex items-center gap-1">
                  <KeyRound className="h-3 w-3" /> {t('restore.pgpSecret')}
                </label>
                <InfoHint text={t('restore.secretHint')} guide="integrations/guardium/archive/" side="top" testId="archive-secret-hint" />
              </div>

              {form.env_id && (editingEnv?.shared_secret_count ?? 0) > 0 && (
                <div
                  className={`p-2.5 rounded-md border text-xs ${
                    replaceSecrets
                      ? 'bg-danger/10 border-danger/30 text-danger'
                      : 'bg-primary/5 border-primary/20 text-foreground'
                  }`}
                >
                  <div className="flex items-center justify-between gap-2">
                    <div className="flex items-center gap-2">
                      <Sparkles className={`h-4 w-4 shrink-0 ${replaceSecrets ? 'text-danger' : 'text-primary'}`} />
                      <span className="font-medium text-xs sm:text-xs">
                        {replaceSecrets
                          ? t('restore.secretsResetWarning')
                          : t('restore.secretsKeptAppend', { n: editingEnv?.shared_secret_count ?? 0 })}
                      </span>
                    </div>
                    <button
                      type="button"
                      onClick={() => setReplaceSecrets(!replaceSecrets)}
                      className={`text-xs underline shrink-0 cursor-pointer font-medium ${
                        replaceSecrets ? 'text-foreground hover:text-primary' : 'text-danger/80 hover:text-danger'
                      }`}
                    >
                      {replaceSecrets ? t('restore.secretsAppendMode') : t('restore.secretsResetMode')}
                    </button>
                  </div>
                </div>
              )}

              <div className="space-y-2">
                {form.shared_secrets.map((sec, idx) => (
                  <div key={idx} className="flex items-center gap-2">
                    <input
                      type="password"
                      className={`${inputCls} min-w-0 flex-1 font-mono`}
                      value={sec}
                      placeholder={
                        form.env_id && (editingEnv?.shared_secret_count ?? 0) > 0 && !replaceSecrets
                          ? t('restore.newSecretPh')
                          : idx === 0
                            ? t('restore.secretPh')
                            : t('restore.secretPhAlt')
                      }
                      onChange={(e) => {
                        const next = [...form.shared_secrets];
                        next[idx] = e.target.value;
                        setForm({ ...form, shared_secrets: next });
                      }}
                    />
                    {form.shared_secrets.length > 1 && (
                      <button
                        type="button"
                        onClick={() =>
                          setForm({ ...form, shared_secrets: form.shared_secrets.filter((_, i) => i !== idx) })
                        }
                        className="p-2 text-muted hover:text-danger transition rounded"
                        title={t('restore.removeSecret')}
                      >
                        <Trash2 className="h-3.5 w-3.5" />
                      </button>
                    )}
                  </div>
                ))}

                <div className="flex items-center justify-between pt-0.5">
                  <button
                    type="button"
                    onClick={() => setForm({ ...form, shared_secrets: [...form.shared_secrets, ''] })}
                    className="inline-flex items-center gap-1.5 text-xs text-primary hover:underline font-medium"
                  >
                    <Plus className="h-3.5 w-3.5" />
                    {t('restore.addSecret')}
                  </button>

                  {form.env_id && (editingEnv?.shared_secret_count ?? 0) > 0 && !replaceSecrets && (() => {
                    const newCount = form.shared_secrets.filter((s) => s.trim() !== '').length;
                    if (newCount === 0) return null;
                    const kept = editingEnv?.shared_secret_count ?? 0;
                    return (
                      <span className="text-xs text-success font-medium flex items-center gap-1">
                        <Check className="h-3 w-3" />
                        {t('restore.secretsAppendPreview', { kept, added: newCount, total: kept + newCount })}
                      </span>
                    );
                  })()}
                </div>
              </div>
            </div>
          </div>
          <div className="space-y-3 pt-3 border-t border-border">
            <label className="flex items-center gap-2 text-sm text-foreground cursor-pointer">
              <input
                type="checkbox"
                checked={form.auto_restore_enabled}
                onChange={(e) => setForm({ ...form, auto_restore_enabled: e.target.checked })}
              />
              {t('restore.autoRestore')}
            </label>
            {form.auto_restore_enabled && (
              <div className="space-y-3 rounded-md border border-border bg-surface-2/40 p-3">
                <div className="flex flex-wrap items-end gap-3">
                  <label className="flex flex-col gap-1 text-xs text-muted">
                    {t('restore.scheduleFrequency')}
                    <select
                      className="bg-surface-2 border border-border rounded-sm px-2 py-1.5 text-xs text-foreground"
                      value={form.auto_restore_frequency}
                      onChange={(e) => setForm({ ...form, auto_restore_frequency: e.target.value })}
                    >
                      <option value="daily">{t('restore.scheduleDaily')}</option>
                      <option value="weekly">{t('restore.scheduleWeekly')}</option>
                      <option value="monthly">{t('restore.scheduleMonthly')}</option>
                    </select>
                  </label>
                  <label className="flex flex-col gap-1 text-xs text-muted">
                    {t('restore.scheduleTime', { tz: RESTORE_SCHEDULE_TIME_ZONE })}
                    <input
                      type="time"
                      step="60"
                      className="bg-surface-2 border border-border rounded-sm px-2 py-1.5 text-xs text-foreground"
                      value={`${String(form.auto_restore_hour).padStart(2, '0')}:${String(form.auto_restore_minute).padStart(2, '0')}`}
                      onChange={(e) => {
                        const [hour, minute] = e.target.value.split(':').map(Number);
                        if (Number.isInteger(hour) && Number.isInteger(minute)) {
                          setForm({ ...form, auto_restore_hour: hour, auto_restore_minute: minute });
                        }
                      }}
                    />
                  </label>
                </div>
                {form.auto_restore_frequency === 'weekly' && (
                  <div className="space-y-1">
                    <span className="text-xs text-muted">{t('restore.scheduleWeekdays')}</span>
                    <div className="flex flex-wrap gap-1.5">
                      {WEEKDAY_KEYS.map((key, index) => {
                        const day = index + 1;
                        const selected = form.auto_restore_weekdays.includes(day);
                        return (
                          <button
                            key={key}
                            type="button"
                            aria-pressed={selected}
                            onClick={() => setForm({ ...form, auto_restore_weekdays: selected
                              ? form.auto_restore_weekdays.filter((value) => value !== day)
                              : [...form.auto_restore_weekdays, day].sort((a, b) => a - b) })}
                            className={`rounded border px-2 py-1 text-xs transition-colors ${selected
                              ? 'border-primary bg-primary/15 text-primary'
                              : 'border-border bg-surface-2 text-muted hover:text-foreground'}`}
                          >
                            {t(key)}
                          </button>
                        );
                      })}
                    </div>
                  </div>
                )}
                {form.auto_restore_frequency === 'monthly' && (
                  <label className="flex flex-col gap-1 text-xs text-muted">
                    {t('restore.scheduleMonthDay')}
                    <select
                      className="w-fit bg-surface-2 border border-border rounded-sm px-2 py-1.5 text-xs text-foreground"
                      value={form.auto_restore_month_day}
                      onChange={(e) => setForm({ ...form, auto_restore_month_day: Number(e.target.value) })}
                    >
                      {Array.from({ length: 31 }, (_, index) => (
                        <option key={index + 1} value={index + 1}>{index + 1}</option>
                      ))}
                      <option value={0}>{t('restore.monthLastDay')}</option>
                    </select>
                    <span className="text-xs text-muted">{t('restore.monthDayHint')}</span>
                  </label>
                )}
              </div>
            )}
          </div>
        </div>
      </Modal>

      {/* Error detail: the file, the raw reason (copyable) and a hint when it looks like a wrong shared secret. */}
      <Modal
        open={!!errorModalFile}
        onClose={() => setErrorModalFile(null)}
        testId="archive-error-dialog"
        title={t('restore.errorDetail')}
        footer={errorModalFile ? (
          <>
            <Button variant="secondary" size="sm" onClick={() => setErrorModalFile(null)}>{t('restore.close')}</Button>
            <Button variant="primary" size="sm" onClick={() => void restoreOne(errorModalFile.file_name)} disabled={!canRestore || busy === 'start' || isRunning || !selectedEnv}>
              <Play className="h-3.5 w-3.5" />
              {t('restoreUi.restoreThisFile')}
            </Button>
          </>
        ) : undefined}
      >
        {errorModalFile && (
          <div className="space-y-3">
            <MetaList layout="grid" items={[
              { label: t('restore.colFile'), value: <span className="block max-w-[320px] truncate font-mono" title={errorModalFile.file_name}>{errorModalFile.file_name}</span> },
              { label: t('restore.colPath'), value: <span className="font-mono">{errorModalFile.file_path}</span>, hidden: !errorModalFile.file_path },
              { label: t('restore.colDevice'), value: errorModalFile.device || '—' },
              { label: t('restore.colDataDate'), value: fmtDay(errorModalFile.data_date) },
            ]} />
            <div>
              <div className="mb-1.5 flex items-center justify-between">
                <span className="text-xs font-medium text-foreground">{t('restore.errorReason')}</span>
                <Button
                  variant="ghost"
                  size="sm"
                  onClick={async () => {
                    if (errorModalFile.last_error && (await copyText(errorModalFile.last_error))) {
                      setCopiedError(true);
                      setTimeout(() => setCopiedError(false), 2000);
                    }
                  }}
                >
                  {copiedError ? <Check className="h-3.5 w-3.5 text-success" /> : <Copy className="h-3.5 w-3.5" />}
                  {copiedError ? t('restore.copied') : t('restore.copyError')}
                </Button>
              </div>
              <pre data-code-block="" className="max-h-52 overflow-y-auto whitespace-pre-wrap break-all rounded border border-border p-3 font-mono text-xs leading-relaxed text-danger custom-scrollbar">
                {restoreErrorText(errorModalFile.last_error, locale) || t('restoreUi.noErrorDesc')}
              </pre>
            </div>
            {isSecretError(errorModalFile) || /gpg|gzip/i.test(errorModalFile.last_error || '') ? (
              <Notice tone="warn">
                <span className="inline-flex items-center gap-1">{t('restore.secretTipTitle')}
                  <InfoHint side="top" text={errorModalFile.device ? t('restore.secretTipDevice', { device: errorModalFile.device }) : t('restore.secretTip')} />
                </span>
              </Notice>
            ) : null}
          </div>
        )}
      </Modal>

      {/* Ignored records review: why each skipped record was a duplicate (integrity evidence, side-by-side columns). */}
      {ignoredModalFile && (() => {
        const { stats: ignoredStats, samples } = parseIgnoredPayload<IgnoredRecordSample>(ignoredModalFile.ignored_samples);

        return (
          <Modal
            open
            onClose={() => setIgnoredModalFile(null)}
            size="xl"
            testId="archive-dedup-dialog"
            title={<span className="inline-flex items-center gap-2"><Fingerprint className="h-4 w-4 shrink-0 text-primary" />{t('restoreUi.dedupModalTitle')}</span>}
            footer={<Button variant="secondary" size="sm" onClick={() => setIgnoredModalFile(null)}>{t('restore.close')}</Button>}
          >
              <div className="space-y-4">
                {/* File and device summary */}
                <div className="grid grid-cols-1 sm:grid-cols-3 gap-3 text-xs bg-surface-2 p-3 rounded border border-border">
                  <div>
                    <span className="text-muted block text-xs">{t('restoreUi.lblFileName')}</span>
                    <span className="font-mono text-foreground font-medium truncate block max-w-full" title={ignoredModalFile.file_name}>
                      {ignoredModalFile.file_name}
                    </span>
                  </div>
                  <div>
                    <span className="text-muted block text-xs">{t('restoreUi.lblDeviceDate')}</span>
                    <span className="text-foreground font-medium">
                      {ignoredModalFile.device || '—'}, {fmtDay(ignoredModalFile.data_date)}
                    </span>
                  </div>
                  <div>
                    <span className="text-muted block text-xs">{t('restoreUi.lblIgnoredDup')}</span>
                    <span className="text-warning font-semibold font-mono">
                      {t('restoreUi.recordsCount', { n: ignoredModalFile.duplicates ? fmtNum(ignoredModalFile.duplicates) : '0' })}
                    </span>
                  </div>
                </div>

                {/* Integrity evidence and table summaries at the top */}
                <MirrorStatsPanel envId={ignoredModalFile.env_id} fileName={ignoredModalFile.file_name} />

                {/* Info box: dedup never looks at SQL alone */}
                <div className="space-y-1.5 border-t border-border pt-3 text-xs leading-relaxed text-muted">
                  <div className="font-medium text-foreground flex items-center gap-1.5">
                    <ShieldCheck className="h-4 w-4 text-primary shrink-0" />
                    <span>{t('restoreUi.dedupHowTitle')}</span>
                    <InfoHint text={`${t('restoreUi.dedupExplain1')}${t('restoreUi.dedupExplainStrong1')}${t('restoreUi.dedupExplain2')}${t('restoreUi.dedupExplainStrong2')}${t('restoreUi.dedupExplain3')}${t('restoreUi.dedupExplainStrong3')}${t('restoreUi.dedupExplain4')}`} side="top" />
                  </div>
                </div>

                {ignoredStats && <IgnoredStatsPanel stats={ignoredStats} />}

                {samples.length === 0 ? (
                  <div className="text-center py-6 text-xs text-muted">
                    {t('restoreUi.noSamplesYet')}
                  </div>
                ) : (
                  <div className="space-y-4">
                    {samples.map((s, idx) => {
                      if (s.columns && s.columns.length > 0) {
                        return <IgnoredSideBySide key={idx} sample={s} index={idx} />;
                      }
                      // A duplicate inside the same archive file has no earlier ClickHouse write time.
                      const isInternalDup = !s.existing_received_at;
                      return (
                      <div key={idx} className="border border-border/80 rounded-lg p-4 bg-surface-2/40 space-y-3.5">
                        {/* Header: sample no + verb + matched badge */}
                        <div className="flex items-center justify-between border-b border-border/60 pb-2.5">
                          <div className="flex items-center gap-2">
                            <span className="font-mono font-semibold text-xs text-foreground flex items-center gap-1.5">
                              <span className="h-2 w-2 rounded-full bg-primary" />
                              {t('restoreUi.sampleNo', { n: idx + 1 })}
                            </span>
                            <span className="text-xs text-warning font-mono font-semibold">
                              {s.verb || 'SQL'}
                            </span>
                          </div>
                          {isInternalDup ? (
                            <span className="text-xs font-medium text-warning flex items-center gap-1">
                              <AlertCircle className="h-3 w-3" /> {t('restoreUi.internalDupBadge')}
                            </span>
                          ) : (
                            <span className="text-xs font-medium text-success flex items-center gap-1">
                              <Check className="h-3 w-3" /> {t('restoreUi.identicalBadge')}
                            </span>
                          )}
                        </div>

                        {/* Cryptographic SHA-256 hash comparison card */}
                        <div className="bg-surface rounded-md border border-primary/20 p-3 space-y-2">
                          <div className="text-xs font-semibold text-foreground flex items-center gap-1.5 border-b border-border/50 pb-1.5">
                            <Fingerprint className="h-3.5 w-3.5 text-primary" />
                            <span>
                              {isInternalDup
                                ? t('restoreUi.shaInternalTitle')
                                : t('restoreUi.shaMatchTitle')}
                            </span>
                          </div>
                          <div className="grid grid-cols-1 md:grid-cols-2 gap-3 text-xs">
                            <div className="space-y-1">
                              <span className="text-xs text-muted font-medium block">{t('restoreUi.lblArchiveHash')}</span>
                              <div className="bg-surface-2 p-1.5 rounded font-mono text-xs text-primary break-all select-all font-semibold border border-primary/20">
                                {s.hash_hex || s.log_id || '—'}
                              </div>
                              <div className="text-xs text-muted flex items-center gap-1">
                                <span>{t('i18nExtra.restore.logIdUuid')}</span>
                                <span className="font-mono text-foreground select-all">{s.log_id || '—'}</span>
                              </div>
                            </div>
                            <div className="space-y-1">
                              <span className="text-xs text-muted font-medium block">
                                {isInternalDup ? t('restoreUi.lblFirstRowHash') : t('restoreUi.lblExistingHash')}
                              </span>
                              <div className={`bg-surface-2 p-1.5 rounded font-mono text-xs break-all select-all font-semibold border ${isInternalDup ? 'text-warning border-warning/20' : 'text-success border-success/20'}`}>
                                {s.existing_signature_hash || s.hash_hex || '—'}
                              </div>
                              <div className="text-xs text-muted flex items-center gap-1">
                                <span>{isInternalDup ? t('restoreUi.lblAction') : t('i18nExtra.restore.logIdUuid')}</span>
                                <span className="font-mono text-foreground select-all">
                                  {isInternalDup ? t('restoreUi.internalDupAction') : s.existing_log_id || s.log_id || '—'}
                                </span>
                              </div>
                            </div>
                          </div>

                          {/* Verification status */}
                          <div className={`flex items-center gap-1.5 text-xs px-2.5 py-1 rounded mt-1 font-medium border ${isInternalDup ? 'text-warning bg-warning/10 border-warning/20' : 'text-success bg-success/10 border-success/20'}`}>
                            {isInternalDup ? <AlertCircle className="h-3.5 w-3.5 text-warning shrink-0" /> : <CheckCircle2 className="h-3.5 w-3.5 text-success shrink-0" />}
                            <span>{(locale === 'en' && s.reason_en ? s.reason_en : s.reason) || (isInternalDup ? t('restoreUi.internalDupReason') : t('restoreUi.identicalReason'))}</span>
                          </div>
                        </div>

                        {/* Raw signature string input (24 parameters, pipe-separated) */}
                        {s.signature_payload && (
                          <div className="space-y-1">
                            <button
                              type="button"
                              onClick={() => setExpandedRawSig((prev) => ({ ...prev, [idx]: !prev[idx] }))}
                              className="text-xs font-medium text-primary hover:underline flex items-center gap-1 transition cursor-pointer"
                            >
                              {expandedRawSig[idx] ? <ChevronUp className="h-3.5 w-3.5" /> : <ChevronDown className="h-3.5 w-3.5" />}
                              <span>{t('restoreUi.rawSigToggle')}</span>
                            </button>
                            {expandedRawSig[idx] && (
                              <div className="bg-surface-2 p-2.5 rounded border border-border font-mono text-xs text-foreground select-all break-all leading-relaxed space-y-1">
                                <div className="text-muted text-xs font-sans">
                                  {t('restoreUi.rawSigNote')}
                                </div>
                                <div className="text-success bg-black/30 p-2 rounded border border-success/20">
                                  {s.signature_payload}
                                </div>
                              </div>
                            )}
                          </div>
                        )}

                        {/* Side-by-side comparison table of the 24 parameters */}
                        <div className="border border-border/60 rounded-md overflow-hidden bg-surface">
                          <div className="bg-surface-2/80 px-3 py-1.5 border-b border-border text-xs font-semibold text-foreground flex items-center justify-between">
                            <span>{t('restoreUi.paramCompareTitle')}</span>
                            <span className="text-xs text-muted font-normal">{isInternalDup ? t('restoreUi.internalDupAnalysis') : t('restoreUi.allFields')}</span>
                          </div>
                          <div className="overflow-x-auto">
                            <table className="w-full text-left text-xs">
                              <thead className="bg-surface-2/40 text-muted border-b border-border/40 text-xs font-semibold">
                                <tr>
                                  <th className="py-1.5 px-3 w-36">{t('restoreUi.thParam')}</th>
                                  <th className="py-1.5 px-3">{t('restoreUi.thFromArchive')}</th>
                                  <th className="py-1.5 px-3">{isInternalDup ? t('restoreUi.thInternalFirstRow') : t('restoreUi.thClickHouseRecord')}</th>
                                  <th className="py-1.5 px-2 text-center w-20">{t('restoreUi.thState')}</th>
                                </tr>
                              </thead>
                              <tbody className="divide-y divide-border/30">
                                <tr className="hover:bg-surface-2/30 transition">
                                  <td className="py-1.5 px-3 font-medium text-muted">{t('restoreUi.paramSql')}</td>
                                  <td className="py-1.5 px-3 font-mono text-xs text-foreground max-w-[260px] truncate" title={s.sql_query}>
                                    {s.sql_query || '—'}
                                  </td>
                                  <td className="py-1.5 px-3 font-mono text-xs text-foreground max-w-[260px] truncate" title={s.existing_sql || s.sql_query}>
                                    {s.existing_sql || s.sql_query || '—'}
                                  </td>
                                  <td className="py-1.5 px-2 text-center">
                                    <span className="inline-flex items-center text-xs text-success font-medium"><Check className="h-3 w-3 mr-0.5" /> {t('restoreUi.same')}</span>
                                  </td>
                                </tr>
                                <tr className="hover:bg-surface-2/30 transition">
                                  <td className="py-1.5 px-3 font-medium text-muted">{t('restoreUi.paramSession')}</td>
                                  <td className="py-1.5 px-3 font-mono text-xs text-foreground">{s.session_id}</td>
                                  <td className="py-1.5 px-3 font-mono text-xs text-foreground">{s.existing_session_id || s.session_id}</td>
                                  <td className="py-1.5 px-2 text-center">
                                    <span className="inline-flex items-center text-xs text-success font-medium"><Check className="h-3 w-3 mr-0.5" /> {t('restoreUi.same')}</span>
                                  </td>
                                </tr>
                                <tr className="hover:bg-surface-2/30 transition">
                                  <td className="py-1.5 px-3 font-medium text-muted">{t('restoreUi.paramTime')}</td>
                                  <td className="py-1.5 px-3 font-mono text-xs text-foreground">{s.time}</td>
                                  <td className="py-1.5 px-3 font-mono text-xs text-foreground">{s.existing_time || s.time}</td>
                                  <td className="py-1.5 px-2 text-center">
                                    <span className="inline-flex items-center text-xs text-success font-medium"><Check className="h-3 w-3 mr-0.5" /> {t('restoreUi.same')}</span>
                                  </td>
                                </tr>
                                <tr className="hover:bg-surface-2/30 transition">
                                  <td className="py-1.5 px-3 font-medium text-muted">{t('restoreUi.paramClientIp')}</td>
                                  <td className="py-1.5 px-3 font-mono text-xs text-foreground">{s.client_ip || '—'}</td>
                                  <td className="py-1.5 px-3 font-mono text-xs text-foreground">{s.existing_client_ip || s.client_ip || '—'}</td>
                                  <td className="py-1.5 px-2 text-center">
                                    <span className="inline-flex items-center text-xs text-success font-medium"><Check className="h-3 w-3 mr-0.5" /> {t('restoreUi.same')}</span>
                                  </td>
                                </tr>
                                <tr className="hover:bg-surface-2/30 transition">
                                  <td className="py-1.5 px-3 font-medium text-muted">{t('restoreUi.paramServerIp')}</td>
                                  <td className="py-1.5 px-3 font-mono text-xs text-foreground">{s.server_ip || '—'}</td>
                                  <td className="py-1.5 px-3 font-mono text-xs text-foreground">{s.existing_server_ip || s.server_ip || '—'}</td>
                                  <td className="py-1.5 px-2 text-center">
                                    <span className="inline-flex items-center text-xs text-success font-medium"><Check className="h-3 w-3 mr-0.5" /> {t('restoreUi.same')}</span>
                                  </td>
                                </tr>
                                <tr className="hover:bg-surface-2/30 transition">
                                  <td className="py-1.5 px-3 font-medium text-muted">{t('restoreUi.paramDbUser')}</td>
                                  <td className="py-1.5 px-3 text-foreground">{s.db_user || '—'}</td>
                                  <td className="py-1.5 px-3 text-foreground">{s.existing_db_user || s.db_user || '—'}</td>
                                  <td className="py-1.5 px-2 text-center">
                                    <span className="inline-flex items-center text-xs text-success font-medium"><Check className="h-3 w-3 mr-0.5" /> {t('restoreUi.same')}</span>
                                  </td>
                                </tr>
                                <tr className="hover:bg-surface-2/30 transition">
                                  <td className="py-1.5 px-3 font-medium text-muted">{t('restoreUi.paramService')}</td>
                                  <td className="py-1.5 px-3 text-foreground">{s.service_name || '—'}</td>
                                  <td className="py-1.5 px-3 text-foreground">{s.existing_service_name || s.service_name || '—'}</td>
                                  <td className="py-1.5 px-2 text-center">
                                    <span className="inline-flex items-center text-xs text-success font-medium"><Check className="h-3 w-3 mr-0.5" /> {t('restoreUi.same')}</span>
                                  </td>
                                </tr>
                                <tr className="hover:bg-surface-2/30 transition">
                                  <td className="py-1.5 px-3 font-medium text-muted">{t('restoreUi.paramSourceProgram')}</td>
                                  <td className="py-1.5 px-3 text-foreground">{s.source_program || '—'}</td>
                                  <td className="py-1.5 px-3 text-foreground">{s.existing_source_program || s.source_program || '—'}</td>
                                  <td className="py-1.5 px-2 text-center">
                                    <span className="inline-flex items-center text-xs text-success font-medium"><Check className="h-3 w-3 mr-0.5" /> {t('restoreUi.same')}</span>
                                  </td>
                                </tr>
                                <tr className="hover:bg-surface-2/30 transition">
                                  <td className="py-1.5 px-3 font-medium text-muted">{t('restoreUi.paramSessionStart')}</td>
                                  <td className="py-1.5 px-3 font-mono text-xs text-foreground">{s.session_start || '—'}</td>
                                  <td className="py-1.5 px-3 font-mono text-xs text-foreground">{s.existing_session_start || s.session_start || '—'}</td>
                                  <td className="py-1.5 px-2 text-center">
                                    <span className="inline-flex items-center text-xs text-success font-medium"><Check className="h-3 w-3 mr-0.5" /> {t('restoreUi.same')}</span>
                                  </td>
                                </tr>
                                <tr className="hover:bg-surface-2/30 transition">
                                  <td className="py-1.5 px-3 font-medium text-muted">{t('restoreUi.paramRule')}</td>
                                  <td className="py-1.5 px-3 text-foreground">{s.rule_desc || '—'}</td>
                                  <td className="py-1.5 px-3 text-foreground">{s.existing_rule_desc || s.rule_desc || '—'}</td>
                                  <td className="py-1.5 px-2 text-center">
                                    <span className="inline-flex items-center text-xs text-success font-medium"><Check className="h-3 w-3 mr-0.5" /> {t('restoreUi.same')}</span>
                                  </td>
                                </tr>
                                <tr className="hover:bg-surface-2/30 transition">
                                  <td className="py-1.5 px-3 font-medium text-muted">{t('restoreUi.paramSucceeded')}</td>
                                  <td className="py-1.5 px-3 text-foreground">{s.succeeded || 'TRUE'}</td>
                                  <td className="py-1.5 px-3 text-foreground">{s.existing_succeeded || s.succeeded || 'TRUE'}</td>
                                  <td className="py-1.5 px-2 text-center">
                                    <span className="inline-flex items-center text-xs text-success font-medium"><Check className="h-3 w-3 mr-0.5" /> {t('restoreUi.same')}</span>
                                  </td>
                                </tr>
                                <tr className="hover:bg-surface-2/30 transition">
                                  <td className="py-1.5 px-3 font-medium text-muted">{t('restoreUi.paramClientHost')}</td>
                                  <td className="py-1.5 px-3 text-foreground">{s.client_hostname || '—'}</td>
                                  <td className="py-1.5 px-3 text-foreground">{s.client_hostname || '—'}</td>
                                  <td className="py-1.5 px-2 text-center">
                                    <span className="inline-flex items-center text-xs text-success font-medium"><Check className="h-3 w-3 mr-0.5" /> {t('restoreUi.same')}</span>
                                  </td>
                                </tr>
                                <tr className="hover:bg-surface-2/30 transition">
                                  <td className="py-1.5 px-3 font-medium text-muted">{t('restoreUi.paramFirstDbTime')}</td>
                                  <td className="py-1.5 px-3 text-muted">—</td>
                                  <td className="py-1.5 px-3 font-mono text-xs text-success font-semibold">
                                    {isInternalDup ? t('restoreUi.processedInRestore') : (s.existing_received_at || '—')}
                                  </td>
                                  <td className="py-1.5 px-2 text-center">
                                    <span className="inline-flex items-center text-xs text-primary font-medium">
                                      {isInternalDup ? t('restoreUi.srcInternal') : 'ClickHouse'}
                                    </span>
                                  </td>
                                </tr>
                                <tr className="hover:bg-surface-2/30 transition">
                                  <td className="py-1.5 px-3 font-medium text-muted">{t('restoreUi.paramMatchedSource')}</td>
                                  <td className="py-1.5 px-3 text-muted">—</td>
                                  <td className="py-1.5 px-3 font-mono text-xs text-foreground">
                                    {isInternalDup ? t('restoreUi.sameFileFirstRow') : (s.existing_source || '—')}
                                  </td>
                                  <td className="py-1.5 px-2 text-center">
                                    <span className="inline-flex items-center text-xs text-primary font-medium">
                                      {isInternalDup ? t('restoreUi.srcInternal') : 'ClickHouse'}
                                    </span>
                                  </td>
                                </tr>
                              </tbody>
                            </table>
                          </div>
                        </div>
                      </div>
                      );
                    })}
                  </div>
                )}
              </div>

          </Modal>
        );
      })()}
      {confirmEl}
    </div>
  );
}
