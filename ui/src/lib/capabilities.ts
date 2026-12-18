// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import {
  createContext,
  createElement,
  useCallback,
  useContext,
  useEffect,
  useRef,
  useState,
} from 'react';
import { fetchWithRetry } from './api';
import { getCached, invalidateCache, setCached } from './cache';
import { translate } from '@/i18n';
import { archiveVerdict, shellReadAllowed } from './roleReads';

const CAPABILITY_SCHEMA_VERSION = 1;
const CAPABILITIES_ENDPOINT = '/api/v1/system/capabilities';
const GUARDIUM_RESTORE_ENVS = '/api/v1/guardium/restore/envs';
/**
 * This UI ignores unknown capabilities and tells the server so. For UIs that do not announce this (old, strict), the control-plane sends only the
 * frozen capability set they know (capabilities.LegacyClientIDs), so an old UI is not locked out during a patch.
 */
const CAPABILITIES_REQUEST = `${CAPABILITIES_ENDPOINT}?forward_compatible=1`;
const CAPABILITIES_TIMEOUT_MS = 10000;
const CAPABILITIES_LAST_GOOD_MS = 5 * 60 * 1000;

export const CAPABILITY_IDS = [
  'analytics',
  'policies',
  'audit_logs',
  'reports',
  'topology',
  'identity',
  'alerts',
  'backup',
  'ingest_kinesis',
  'ingest_eventhub',
  'ingest_filebeat',
  'ingest_guardium_live',
  'ingest_guardium_restore',
  'guardium_management',
  'enterprise_auth',
  'alert_delivery',
  'dead_mans_switch',
  'offline_license',
  'disaster_recovery',
  'ha_cluster',
  'immutable_vault',
  'scheduled_reports',
  'active_sensitive_scan',
  'audit_export',
  'auto_update',
  'change_reconciliation',
  'sensitive_ai_review',
  'data_masking',
  'ai_tickets',
  'external_llm',
  'mcp_server',
  'orchestration',
  'entitlements',
  'report_alerts',
] as const;

export type CapabilityID = (typeof CAPABILITY_IDS)[number];

/** A single capability, or a list where any one is enough. */
export type CapabilityRule = CapabilityID | readonly CapabilityID[];

export function capabilityRuleList(rule?: CapabilityRule): CapabilityID[] {
  if (!rule) return [];
  return (Array.isArray(rule) ? [...rule] : [rule]) as CapabilityID[];
}

/** Whether the rule is satisfied by the given capability checker (for a list any one is enough; no rule means satisfied). */
export function capabilityRuleAllows(rule: CapabilityRule | undefined, has: (id: CapabilityID) => boolean): boolean {
  const list = capabilityRuleList(rule);
  return list.length === 0 || list.some(has);
}

interface CapabilityInfo {
  id: CapabilityID;
  name: string;
  description: string;
  category: 'core' | 'ingest' | 'enterprise';
  enabled: boolean;
  required: boolean;
}

/** The frontend representation of the versioned /system/capabilities contract. */
interface SystemCapabilities {
  schema_version: number;
  edition: string;
  capabilities: Partial<Record<CapabilityID, boolean>>;
  modules: CapabilityInfo[];
  has_guardium_live: boolean;
  has_guardium_archive: boolean;
  has_guardium: boolean;
  filebeat_enabled: boolean;
  eventhub_enabled: boolean;
  kinesis_enabled: boolean;
  timestamp: number;
}

interface CapabilityContextValue {
  capabilities: SystemCapabilities | null;
  loading: boolean;
  error: string | null;
  hasCapability: (capability: CapabilityID) => boolean;
  refresh: () => Promise<void>;
}

export const CapabilityContext = createContext<CapabilityContextValue | undefined>(undefined);

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null;
}

function isCapabilityID(value: string): value is CapabilityID {
  return (CAPABILITY_IDS as readonly string[]).includes(value);
}

/** Warns once when the server announces a capability/module this UI does not know (version skew: during a patch or an old open tab). */
const warnedUnknown = new Set<string>();
function warnUnknown(kind: 'capability' | 'module', id: string): void {
  const key = `${kind}:${id}`;
  if (warnedUnknown.has(key)) return;
  warnedUnknown.add(key);
  if (typeof console !== 'undefined') console.warn(`[capabilities] unknown ${kind} "${id}" ignored (UI/control-plane version skew)`);
}

/**
 * Validate the wire response before it can influence navigation. A malformed or
 * future contract is an API error, not an implicit "all enabled" state.
 *
 * Tolerates version skew: during a patch the control-plane changes first, then the UI; in a cluster nodes are updated in turn;
 * an open tab keeps running old JS. Therefore:
 *   - capability/module ids the UI does not know are ignored (a feature of a newer version; the old UI has no such page anyway),
 *   - capabilities the UI knows but the server does not announce are treated as off (old server; fail-closed),
 * but a broken contract (schema version, non-object response, non-boolean value for a known capability, missing field in a known module) is still an error.
 */
export function parseCapabilities(value: unknown): SystemCapabilities {
  if (!isRecord(value)) {
    throw new Error(translate('i18nExtra.cap.invalidResponse'));
  }
  if (value.schema_version !== CAPABILITY_SCHEMA_VERSION) {
    throw new Error(translate('i18nExtra.cap.unsupportedSchema', { version: String(value.schema_version) }));
  }
  if (typeof value.edition !== 'string' || !isRecord(value.capabilities)) {
    throw new Error(translate('i18nExtra.cap.contractMissing'));
  }

  const capabilities: Partial<Record<CapabilityID, boolean>> = {};
  for (const [id, enabled] of Object.entries(value.capabilities)) {
    if (!isCapabilityID(id)) {
      warnUnknown('capability', id);
      continue;
    }
    if (typeof enabled !== 'boolean') {
      throw new Error(translate('i18nExtra.cap.unknownCapability'));
    }
    capabilities[id] = enabled;
  }
  // Known capability the server does not announce: off (old control-plane or a cluster node not yet updated).
  for (const id of CAPABILITY_IDS) {
    if (!(id in capabilities)) capabilities[id] = false;
  }

  if (!Array.isArray(value.modules)) {
    throw new Error(translate('i18nExtra.cap.modulesMissing'));
  }

  const moduleIDs = new Set<CapabilityID>();
  const modules: CapabilityInfo[] = [];
  for (const mod of value.modules) {
    if (!isRecord(mod) || typeof mod.id !== 'string') {
      throw new Error(translate('i18nExtra.cap.moduleInvalid'));
    }
    if (!isCapabilityID(mod.id)) {
      warnUnknown('module', mod.id);
      continue;
    }
    const moduleID = mod.id;
    if (moduleIDs.has(moduleID)) {
      throw new Error(translate('i18nExtra.cap.moduleDuplicate'));
    }
    moduleIDs.add(moduleID);
    if (
      typeof mod.name !== 'string' ||
      typeof mod.description !== 'string' ||
      !['core', 'ingest', 'enterprise'].includes(String(mod.category)) ||
      typeof mod.enabled !== 'boolean' ||
      typeof mod.required !== 'boolean'
    ) {
      throw new Error(translate('i18nExtra.cap.moduleFieldsMissing'));
    }
    if (capabilities[moduleID] !== mod.enabled) {
      throw new Error(translate('i18nExtra.cap.stateMismatch'));
    }
    modules.push({
      id: moduleID,
      name: mod.name,
      description: mod.description,
      category: mod.category as CapabilityInfo['category'],
      enabled: mod.enabled,
      required: mod.required,
    });
  }

  const booleanField = (field: string): boolean => {
    if (typeof value[field] !== 'boolean') {
      throw new Error(translate('i18nExtra.cap.fieldMissing', { field }));
    }
    return value[field] as boolean;
  };

  if (typeof value.timestamp !== 'number') {
    throw new Error(translate('i18nExtra.cap.timestampMissing'));
  }

  return {
    schema_version: CAPABILITY_SCHEMA_VERSION,
    edition: value.edition,
    capabilities,
    modules,
    has_guardium_live: booleanField('has_guardium_live'),
    has_guardium_archive: booleanField('has_guardium_archive'),
    has_guardium: booleanField('has_guardium'),
    filebeat_enabled: booleanField('filebeat_enabled'),
    eventhub_enabled: booleanField('eventhub_enabled'),
    kinesis_enabled: booleanField('kinesis_enabled'),
    timestamp: value.timestamp,
  };
}

/** Capability state is fail-closed until the versioned API response is valid. */
export function hasCapability(
  capabilities: SystemCapabilities | null | undefined,
  capability: CapabilityID,
): boolean {
  return capabilities?.capabilities[capability] === true;
}

/**
 * Integration presence is separate from the capability switch. The Guardium
 * setup page remains available to configure a source, while its live/archive
 * pages require the corresponding configured integration as well.
 */
export function isCapabilityAvailable(
  capabilities: SystemCapabilities | null | undefined,
  capability: CapabilityID,
): boolean {
  if (!hasCapability(capabilities, capability)) return false;
  if (capability === 'ingest_guardium_live') return capabilities?.has_guardium_live === true;
  if (capability === 'ingest_guardium_restore') return capabilities?.has_guardium_archive === true;
  return true;
}

/** Worker health is part of the live-ingest surface, not the restore surface. */
export function shouldPollWorkerStatus(capabilities: SystemCapabilities | null | undefined): boolean {
  return isCapabilityAvailable(capabilities, 'ingest_guardium_live');
}

/**
 * Every application route whose access is controlled by a capability.
 * Any one of the capabilities of a hub page's tabs is enough; the tab-level check is done inside the page (lib/nav.ts HUB_TABS).
 * Hubs with tabs that need no capability (System and Cluster: update/capacity, Data and Backup: retention, Settings) are not listed here.
 * Old page URLs (e.g. /eventhub, /log-sources) are redirected to the hub pages in next.config.mjs and are not kept here.
 */
const CAPABILITY_ROUTE_MATRIX: ReadonlyArray<{ prefix: string; capability: CapabilityRule }> = [
  { prefix: '/assistant', capability: 'analytics' }, // Assistant: chats (chat additionally needs Enterprise + an enabled model)
  { prefix: '/decisions', capability: 'analytics' }, // Decision Center: what waits for a person
  { prefix: '/dashboards', capability: 'analytics' },
  { prefix: '/pipeline', capability: ['policies', 'analytics'] },
  { prefix: '/stream-sources', capability: ['guardium_management', 'ingest_eventhub', 'ingest_kinesis', 'ingest_filebeat', 'policies'] },
  { prefix: '/guardium', capability: ['guardium_management', 'ingest_guardium_live', 'ingest_guardium_restore', 'enterprise_auth', 'backup'] },
  { prefix: '/reports', capability: ['reports', 'scheduled_reports'] },
  { prefix: '/sources/health', capability: 'dead_mans_switch' },
  { prefix: '/assurance/identity', capability: ['enterprise_auth', 'identity'] },
  { prefix: '/assurance/alerts', capability: 'alerts' },
  { prefix: '/assurance/changes', capability: 'change_reconciliation' },
  { prefix: '/assurance/tickets', capability: 'ai_tickets' },
  // Sensitive Data: union of the tabs' capabilities (the Assistant review tab is Enterprise: sensitive_ai_review; the others audit_logs).
  { prefix: '/assurance/sensitive', capability: ['audit_logs', 'sensitive_ai_review'] },
  // Entitlement inventory (Enterprise): own capability since 2.0.140 (it was the active-scan one).
  { prefix: '/assurance/entitlements', capability: 'entitlements' },
  // Audit and Integrity: events/archive audit_logs; the Compliance tab is Enterprise (audit_export).
  { prefix: '/assurance/audit', capability: ['audit_logs', 'audit_export'] },
  { prefix: '/assurance', capability: 'audit_logs' },
  { prefix: '/', capability: 'analytics' },
];

export function capabilityForPath(pathname: string): CapabilityRule | undefined {
  const route = CAPABILITY_ROUTE_MATRIX.find(({ prefix }) =>
    pathname === prefix || (prefix !== '/' && pathname.startsWith(`${prefix}/`)),
  );
  return route?.capability;
}

function getErrorMessage(error: string | null, status: number): string {
  if (error) {
    try {
      const parsed: unknown = JSON.parse(error);
      if (isRecord(parsed)) {
        const message = parsed.message || parsed.error;
        if (typeof message === 'string' && message.trim()) return message;
      }
    } catch {
      // The API may return plain text; use it below.
    }
    return error;
  }
  return status ? translate('i18nExtra.cap.http', { status }) : translate('i18nExtra.cap.unreachable');
}

/** role: the signed-in user's role. A second verification the role cannot read (archive environments) is not done; see lib/roleReads. */
export function CapabilitiesProvider({ children, role }: { children: React.ReactNode; role?: string }) {
  const [capabilities, setCapabilities] = useState<SystemCapabilities | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const capabilitiesRef = useRef<SystemCapabilities | null>(null);
  const requestRef = useRef<AbortController | null>(null);
  const mountedRef = useRef(true);
  const roleRef = useRef(role);
  roleRef.current = role;

  const refresh = useCallback(async () => {
    requestRef.current?.abort();
    const controller = new AbortController();
    requestRef.current = controller;
    if (!capabilitiesRef.current) setLoading(true);

    try {
      const response = await fetchWithRetry<unknown>(CAPABILITIES_REQUEST, {
        bypassCache: true,
        signal: controller.signal,
        timeoutMs: CAPABILITIES_TIMEOUT_MS,
        maxRetries: 0,
      });
      if (!mountedRef.current || controller.signal.aborted) return;

      if (!response.ok || response.data === null) {
        if (response.status === 401 || response.status === 403) {
          capabilitiesRef.current = null;
          setCapabilities(null);
          invalidateCache(CAPABILITIES_ENDPOINT);
        }
        setError(getErrorMessage(response.error, response.status));
        return;
      }

      const parsed = parseCapabilities(response.data);
      if (parsed.capabilities.ingest_guardium_restore && !parsed.has_guardium_archive && shellReadAllowed(roleRef.current, GUARDIUM_RESTORE_ENVS)) {
        // A transient ClickHouse read failure used to turn a configured archive
        // into "not configured". Confirm absence against the actual env list.
        // A role that cannot read the list (access_manager -> 403) is not asked: the server's answer stands.
        const envResponse = await fetchWithRetry<{ envs: unknown[] }>(GUARDIUM_RESTORE_ENVS, {
          bypassCache: true,
          signal: controller.signal,
          timeoutMs: CAPABILITIES_TIMEOUT_MS,
          maxRetries: 0,
        });
        if (!mountedRef.current || controller.signal.aborted) return;
        const verdict = archiveVerdict(
          { ok: envResponse.ok, status: envResponse.status, envs: envResponse.data?.envs },
          !!capabilitiesRef.current?.has_guardium_archive,
        );
        if (verdict === 'present' || verdict === 'keep') {
          parsed.has_guardium_archive = true;
          parsed.has_guardium = true;
        } else if (verdict === 'unverified') {
          throw new Error(translate('i18nExtra.cap.archiveUnverified'));
        }
      }
      capabilitiesRef.current = parsed;
      setCapabilities(parsed);
      setCached(CAPABILITIES_ENDPOINT, parsed, CAPABILITIES_LAST_GOOD_MS);
      setError(null);
    } catch (caught: unknown) {
      if (!mountedRef.current || controller.signal.aborted) return;
      capabilitiesRef.current = null;
      setCapabilities(null);
      invalidateCache(CAPABILITIES_ENDPOINT);
      setError(caught instanceof Error ? caught.message : translate('i18nExtra.cap.connectFailed'));
    } finally {
      if (mountedRef.current && !controller.signal.aborted) setLoading(false);
    }
  }, []);

  useEffect(() => {
    mountedRef.current = true;
    const cached = getCached<unknown>(CAPABILITIES_ENDPOINT, CAPABILITIES_LAST_GOOD_MS);
    if (cached !== null) {
      try {
        const parsed = parseCapabilities(cached);
        capabilitiesRef.current = parsed;
        setCapabilities(parsed);
        setLoading(false);
      } catch {
        invalidateCache(CAPABILITIES_ENDPOINT);
      }
    }
    void refresh();

    const interval = window.setInterval(() => {
      if (!document.hidden) void refresh();
    }, 30000);
    const onVisibility = () => {
      if (!document.hidden) void refresh();
    };
    document.addEventListener('visibilitychange', onVisibility);

    return () => {
      mountedRef.current = false;
      requestRef.current?.abort();
      window.clearInterval(interval);
      document.removeEventListener('visibilitychange', onVisibility);
    };
  }, [refresh]);

  const checkCapability = useCallback(
    (capability: CapabilityID) => isCapabilityAvailable(capabilities, capability),
    [capabilities],
  );

  return createElement(
    CapabilityContext.Provider,
    { value: { capabilities, loading, error, hasCapability: checkCapability, refresh } },
    children,
  );
}

export function useCapabilities(): CapabilityContextValue {
  const context = useContext(CapabilityContext);
  if (!context) throw new Error('useCapabilities must be used within CapabilitiesProvider');
  return context;
}
