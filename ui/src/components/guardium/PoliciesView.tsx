// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useState, useEffect, useRef } from 'react';
import { useAuth } from '@/lib/auth';
import { useWholeRowBody } from '@/lib/useWholeRowFit';
import { formatZonedDateTime } from '@/lib/timezone';
import {
  Search,
  RefreshCw,
  ChevronLeft,
  ChevronRight,
  ChevronDown,
  ChevronUp,
  Check,
  ListOrdered,
  RotateCw,
  SlidersHorizontal,
  ExternalLink,
  Layers,
  AlertTriangle,
  GripVertical,
  Pencil,
  Trash2,
  Plus,
  History,
  GitCompare,
  ArrowRight,
  CornerDownRight,
  OctagonX,
} from 'lucide-react';
import { CubeLoader } from '@/components/ui/CubeLoader';
import { SkeletonTable } from '@/components/ui/Skeleton';
import { useI18n } from '@/i18n';
import { fieldLabel, opLabel, actionLabel, ruleTypeLabel, severityLabel, isGroupOp } from './ruleReadable';
import { fetchWithRetry, fetchWithSWR } from '@/lib/api';
import { getCached, invalidateCache } from '@/lib/cache';
import { useCapabilities } from '@/lib/capabilities';
import DriftResolutionModal from '@/components/DriftResolutionModal';
import { Modal } from '@/components/assurance/shared';
import Button from '@/components/ui/Button';
import DataTable, { type Column } from '@/components/ui/DataTable';
import MetaList from '@/components/ui/MetaList';
import Notice from '@/components/ui/Notice';
import RowActions from '@/components/ui/RowActions';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import StatusBadge from '@/components/ui/StatusBadge';
import Toolbar from '@/components/ui/Toolbar';
import { useConfigAccess } from '@/components/shell/useConfigAccess';
import AdminOnlyNote from '@/components/ui/AdminOnlyNote';
import InfoHint from '@/components/ui/InfoHint';
import { useToast } from '@/components/ui/Toast';
import { useConfirm } from '@/components/ui/ConfirmModal';
import RevisionHistoryModal from '@/components/RevisionHistoryModal';
import DetailedDiffModal from '@/components/DetailedDiffModal';
import { CriteriaCategorySection, createEmptyCriteriaRow } from './CriteriaBuilder';
import { CriteriaRow, CriteriaCategory, findParamDefByLabelOrKey } from './criteriaMetadata';
import { localizeApiBody } from '@/lib/apiError';

interface StoredGuardiumPolicy {
  id: number;
  policy_name: string;
  policy_level: string;
  policy_category: string;
  selective_audit_trail: string;
  rules_on_flat: string;
  log_flat: string;
  is_installed: number;
  installed_appliances: string[];
  rules_count: number;
  sync_status: string;
  last_sync_at: string;
}

export interface PolicyRuleParameter {
  group_id?: number;
  parameter_name: string;
  parameter_operator: string;
  parameter_type?: string;
  parameter_value: string;
}

export interface PolicyActionReceiver {
  id_value?: number;
  parameter_name?: string;
  parameter_type: string;
  parameter_value: string;
}

export interface PolicyActionParam {
  id_value?: number;
  parameter_name: string;
  parameter_type: string;
  parameter_value: string;
}

export interface PolicyRuleAction {
  action_code: number;
  action_id: number;
  action_name: string;
  order: number;
  parameters?: PolicyActionParam[];
  receivers?: PolicyActionReceiver[];
}

export interface GuardiumPolicyRule {
  policy_name: string;
  policy_id: number;
  rule_id: number;
  rule_description: string;
  rule_order: number;
  rule_type?: string;
  severity?: string;
  continue_to_next_rule?: boolean;
  parameters?: PolicyRuleParameter[];
  actions?: PolicyRuleAction[];
  sync_status: string;
  last_sync_at: string;
}

interface Notice {
  type: 'success' | 'error' | 'info';
  message: string;
}

export interface RuleFormData {
  rule_desc: string;
  new_desc: string;
  rule_type: string;
  severity: string;
  continue_to_next: boolean;
  action_name: string;
  sessionCriteria: CriteriaRow[];
  sqlCriteria: CriteriaRow[];
  otherCriteria: CriteriaRow[];
}

const initialRuleFormData: RuleFormData = {
  rule_desc: '',
  new_desc: '',
  rule_type: 'Access',
  severity: 'HIGH',
  continue_to_next: true,
  action_name: 'ALERT PER MATCH',
  sessionCriteria: [createEmptyCriteriaRow()],
  sqlCriteria: [createEmptyCriteriaRow()],
  otherCriteria: [createEmptyCriteriaRow()],
};

// One list of Guardium rule actions for every editor (rule action, add/edit action), so the choices never differ between dialogs.
const POLICY_ACTIONS: Array<{ value: string; labelKey: string }> = [
  { value: 'ALERT PER MATCH', labelKey: 'policiesUi.actAlertPerMatch' },
  { value: 'ALERT ONLY', labelKey: 'policiesUi.actAlertOnly' },
  { value: 'ALERT ONCE PER SESSION', labelKey: 'policiesUi.actOptAlertOnce' },
  { value: 'IGNORE S-TAP SESSION', labelKey: 'policiesUi.actIgnoreStap' },
  { value: 'LOG FULL DETAILS', labelKey: 'policiesUi.actLogFull' },
  { value: 'LOG FULL DETAILS WITH VALUES', labelKey: 'policiesUi.actLogFullValues' },
  { value: 'LOG ACCESS ONLY', labelKey: 'policiesUi.actLogAccess' },
  { value: 'AUDIT ONLY', labelKey: 'policiesUi.actOptAuditOnly' },
  { value: 'S-GATE ATTACH', labelKey: 'policiesUi.actSgateAttach' },
  { value: 'S-GATE TERMINATE', labelKey: 'policiesUi.actSgateTerminate' },
  { value: 'BLOCK', labelKey: 'policiesUi.actBlock' },
  { value: 'REDACT', labelKey: 'policiesUi.actRedact' },
];

// Guardium user that receives alert actions when none is given (a neutral default; any Guardium user name works).
const DEFAULT_ALERT_USER = 'admin';

/** GET /guardium/policies response (one page plus the overall counts). */
interface PoliciesResponse {
  policies?: StoredGuardiumPolicy[];
  total_count?: number;
  all_count?: number;
  installed_count?: number;
  has_integration?: boolean;
  is_synced?: boolean;
  last_sync_at?: string;
}

/** A Guardium group as listed by /guardium/groups (only the fields the rule editors use). */
interface GroupListItem { group_id: number; description?: string; group_name?: string; type?: string; group_type?: string }

export default function PoliciesView() {
  const { t } = useI18n();
  // The tab is hidden when no live Guardium exists (nav: needs 'live'); the page never silently redirects to another tab.
  const { capabilities, loading: capabilitiesLoading } = useCapabilities();
  const toast = useToast();
  const [ask, confirmEl] = useConfirm();

  // State - SSR and hydration safe initialization
  const [mounted, setMounted] = useState<boolean>(false);
  const [policies, setPolicies] = useState<StoredGuardiumPolicy[]>([]);
  const [totalCount, setTotalCount] = useState<number>(0);
  const [allCount, setAllCount] = useState<number>(0);
  const [installedCount, setInstalledCount] = useState<number>(0);
  const [page, setPage] = useState<number>(1);
  const [pageSize, setPageSize] = useState<number>(20);
  const [search, setSearch] = useState<string>('');
  const [statusFilter, setStatusFilter] = useState<'ALL' | 'INSTALLED' | 'NOT_INSTALLED'>('ALL');
  const [hasIntegration, setHasIntegration] = useState<boolean>(false);
  const [isSynced, setIsSynced] = useState<boolean>(false);
  const [lastSyncAt, setLastSyncAt] = useState<string>('');
  const [loading, setLoading] = useState<boolean>(true);
  const [syncing, setSyncing] = useState<boolean>(false);
  const [backendError, setBackendError] = useState<string | null>(null);

  // Active Policy Rules Modal State
  const [activePolicy, setActivePolicy] = useState<StoredGuardiumPolicy | null>(null);
  const [rules, setRules] = useState<GuardiumPolicyRule[]>([]);
  const [rulesLoading, setRulesLoading] = useState<boolean>(false);
  const [ruleSearch, setRuleSearch] = useState<string>('');
  const [ruleTypeFilter, setRuleTypeFilter] = useState<string>('ALL');
  const [ruleSeverityFilter, setRuleSeverityFilter] = useState<string>('ALL');
  const deepLinked = useRef(false);
  // The policy list ends on a whole row in the no-scroll layout (no half-cut last row above the pager).
  const policiesBodyRef = useRef<HTMLDivElement>(null);
  useWholeRowBody(policiesBodyRef, [policies, loading, pageSize]);
  const [expandedRules, setExpandedRules] = useState<Record<string | number, boolean>>({});

  // Reordering & Mutation States
  const [policyNeedsReinstall, setPolicyNeedsReinstall] = useState<boolean>(false);
  const [availableGroups, setAvailableGroups] = useState<{ group_id: number; group_name: string; group_type: string }[]>([]);
  const [reordering, setReordering] = useState<boolean>(false);
  const [draggedRuleIndex, setDraggedRuleIndex] = useState<number | null>(null);
  const [dragOverRuleIndex, setDragOverRuleIndex] = useState<number | null>(null);

  // Drift / Difference Modal State
  const [driftModalOpen, setDriftModalOpen] = useState<boolean>(false);
  const [driftPolicyName, setDriftPolicyName] = useState<string>('');
  const [driftPolicyId, setDriftPolicyId] = useState<number | undefined>(undefined);
  const [driftData, setDriftData] = useState<React.ComponentProps<typeof DriftResolutionModal>['driftData']>(null);
  // The last policies fetch failed with 401 (session), as opposed to an unreachable backend.
  const [backendAuthError, setBackendAuthError] = useState(false);
  const [driftLoading, setDriftLoading] = useState<boolean>(false);

  // Edit Rule Modal State
  const [editingRule, setEditingRule] = useState<GuardiumPolicyRule | null>(null);
  const [editForm, setEditForm] = useState<RuleFormData>(initialRuleFormData);
  const [editAccordions, setEditAccordions] = useState<{ definition: boolean; criteria: boolean; action: boolean }>({
    definition: true,
    criteria: true,
    action: true,
  });
  const [savingRule, setSavingRule] = useState<boolean>(false);

  // Create Rule Modal State
  const [isCreatingRule, setIsCreatingRule] = useState<boolean>(false);
  const [createForm, setCreateForm] = useState<RuleFormData>(initialRuleFormData);
  const [createAccordions, setCreateAccordions] = useState<{ definition: boolean; criteria: boolean; action: boolean }>({
    definition: true,
    criteria: true,
    action: true,
  });
  const [creatingRule, setCreatingRule] = useState<boolean>(false);

  // Add Action Modal State
  const [actionRule, setActionRule] = useState<GuardiumPolicyRule | null>(null);
  const [newActionName, setNewActionName] = useState<string>('ALERT ONLY');
  const [newActionTemplate, setNewActionTemplate] = useState<string>('LEEF');
  const [newActionNotifType, setNewActionNotifType] = useState<string>('MAIL');
  const [newActionAlertUser, setNewActionAlertUser] = useState<string>(DEFAULT_ALERT_USER);
  const [addingAction, setAddingAction] = useState<boolean>(false);
  // Editing/deleting an existing action (done in Guardium by rebuilding the rule)
  const [actionEditTarget, setActionEditTarget] = useState<{ rule: GuardiumPolicyRule; action: PolicyRuleAction } | null>(null);
  const [actionDeleteTarget, setActionDeleteTarget] = useState<{ rule: GuardiumPolicyRule; action: PolicyRuleAction } | null>(null);
  const [deletingAction, setDeletingAction] = useState<boolean>(false);

  // Delete Rule State
  const [deletingRule, setDeletingRule] = useState<GuardiumPolicyRule | null>(null);
  const [deleting, setDeleting] = useState<boolean>(false);

  // Reinstalling State
  const [reinstallingPolicy, setReinstallingPolicy] = useState<string | null>(null);

  // User & RBAC State
  const { user: currentUser } = useAuth();
  // Sync, rule/action editing and ordering are admin-only (the server returns 403 for analyst/DBA); reinstall additionally needs the 'policies:reinstall' permission.
  const { canConfigure: canEdit } = useConfigAccess();

  // Revision & Diff Modals
  const [revModalOpen, setRevModalOpen] = useState<boolean>(false);
  const [revTarget, setRevTarget] = useState<{ id: string; name: string } | null>(null);
  const [diffModalOpen, setDiffModalOpen] = useState<boolean>(false);
  const [diffTarget, setDiffTarget] = useState<{ id: string; name: string } | null>(null);

  // While a rule/action editor or a confirm is open, the rules dialog steps aside instead of stacking under it.
  const editorOpen = !!editingRule || isCreatingRule || !!actionRule || !!actionDeleteTarget || !!deletingRule || driftModalOpen || revModalOpen || diffModalOpen;
  const canReinstall = !currentUser || currentUser.role === 'admin' || (currentUser.permissions && currentUser.permissions.includes('policies:reinstall'));

  // Notice Toast State

  // Notices go to the app-wide notification box (Toast).
  const showNotice = (type: Notice['type'], message: string) => toast(message, type);

  const applyPoliciesData = (data: PoliciesResponse | null) => {
    if (!data) return;
    if (data.policies) setPolicies(data.policies);
    if (data.total_count !== undefined) setTotalCount(data.total_count);
    if (data.all_count !== undefined) setAllCount(data.all_count);
    if (data.installed_count !== undefined) setInstalledCount(data.installed_count);
    if (data.has_integration !== undefined) setHasIntegration(data.has_integration);
    if (data.is_synced !== undefined) setIsSynced(data.is_synced);
    if (data.last_sync_at) setLastSyncAt(data.last_sync_at);
  };

  // Deep link: ?policy=<name> opens only that policy (rules collapsed).
  useEffect(() => {
    if (deepLinked.current || policies.length === 0) return;
    const want = new URLSearchParams(window.location.search).get('policy');
    if (!want) return;
    deepLinked.current = true;
    const hit = policies.find(p => p.policy_name === want);
    if (hit) void handleOpenRules(hit);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [policies]);

  // Fetch policies with SWR (instant 0ms render from cache + silent background revalidation)
  const fetchPolicies = async (
    currentPage = page,
    querySearch = search,
    currentFilter = statusFilter,
    forceSync = false
  ) => {
    const params = new URLSearchParams({
      page: String(currentPage),
      page_size: String(pageSize),
      search: querySearch,
      status: currentFilter,
    });
    if (forceSync) {
      params.append('refresh', 'true');
    }
    const url = `/api/v1/guardium/policies?${params.toString()}`;

    // Show loading spinner only if we have no policies in UI and no cached data
    const hasCachedData = getCached(url) !== null;
    if (policies.length === 0 && !hasCachedData) {
      setLoading(true);
    }

    try {
      const res = await fetchWithSWR<PoliciesResponse>(url, {
        bypassCache: forceSync,
        onCached: (cached) => {
          applyPoliciesData(cached);
          setBackendError(null);
          setLoading(false);
        },
        onFresh: (fresh) => {
          applyPoliciesData(fresh);
          setBackendError(null);
          setLoading(false);
        },
        onError: (err) => {
          setBackendError(err);
          showNotice('error', err);
        },
      });
      setBackendAuthError(res.status === 401);
    } catch (err: unknown) {
      const errMsg = err instanceof Error ? err.message : t('policiesUi.fetchError');
      console.error('[policies] fetch error:', err);
      setBackendError(errMsg);
      showNotice('error', errMsg);
    } finally {
      setLoading(false);
    }
  };

  // Hydration-safe initial cache restore on client mount
  useEffect(() => {
    setMounted(true);
    invalidateCache('/api/v1/guardium/policies');

    const cachedGroups = getCached<{ items?: GroupListItem[]; groups?: GroupListItem[] }>('/api/v1/guardium/groups?page_size=500');
    if (cachedGroups) {
      const list = cachedGroups?.items || cachedGroups?.groups || [];
      if (Array.isArray(list) && list.length > 0) {
        setAvailableGroups(
          list.map((g: GroupListItem) => ({
            group_id: g.group_id,
            group_name: g.description || g.group_name || '',
            group_type: g.type || g.group_type || '',
          }))
        );
      }
    }
  }, []);

  // Every page, filter or page-size change refetches; filter changes reset the page to 1 first.
  useEffect(() => {
    fetchPolicies(page, search, statusFilter);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [page, search, statusFilter, pageSize]);

  // Load available groups for rule condition dropdowns
  useEffect(() => {
    fetchWithRetry<{ items?: GroupListItem[]; groups?: GroupListItem[] }>('/api/v1/guardium/groups?page_size=500').then(({ data: d, ok }) => {
      if (ok && d) {
        const list = d.items || d.groups || [];
        if (Array.isArray(list)) {
          setAvailableGroups(
            list.map((g: GroupListItem) => ({
              group_id: g.group_id,
              group_name: g.description || g.group_name || '',
              group_type: g.type || g.group_type || '',
            }))
          );
        }
      }
    });
  }, []);

  // Sync with Guardium
  const handleSync = async () => {
    setSyncing(true);
    try {
      const res = await fetch('/api/v1/guardium/policies/sync', { method: 'POST' });
      const data = localizeApiBody(await res.json());
      if (!res.ok || data.status === 'error') {
        throw new Error(data.message || data.error || t('policiesUi.syncFailed'));
      }
      showNotice('success', data.message || t('policiesUi.syncSuccess'));
      if (data.last_sync_at) setLastSyncAt(data.last_sync_at);
      await fetchPolicies(1, search, statusFilter);
    } catch (err: unknown) {
      const errMsg = err instanceof Error ? err.message : t('policiesUi.syncError');
      showNotice('error', errMsg);
    } finally {
      setSyncing(false);
    }
  };

  // Policy Drift Detection & Resolution
  const handleCheckPolicyDrift = async (policyName: string, policyId?: number) => {
    setDriftPolicyName(policyName);
    setDriftPolicyId(policyId);
    setDriftModalOpen(true);
    setDriftLoading(true);
    setDriftData(null);
    try {
      const res = await fetch(`/api/v1/guardium/policies/drift?policy_name=${encodeURIComponent(policyName)}`);
      const data = localizeApiBody(await res.json());
      if (!res.ok || data.status === 'error') {
        throw new Error(data.error || data.message || t('policiesUi.driftFailed'));
      }
      setDriftData(data);
    } catch (err: unknown) {
      showNotice('error', err instanceof Error ? err.message : t('policiesUi.driftFailed'));
    } finally {
      setDriftLoading(false);
    }
  };

  const handleResolvePolicyDrift = async (action: 'USE_GUARDIUM' | 'USE_QUBESIGHT') => {
    if (!driftPolicyName) return;
    const res = await fetch('/api/v1/guardium/policies/resolve', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        policy_name: driftPolicyName,
        action: action,
      }),
    });
    const data = localizeApiBody(await res.json());
    if (!res.ok || data.status === 'error') {
      throw new Error(data.error || data.message || t('policiesUi.resolveFailed'));
    }
    showNotice('success', data.message || t('policiesUi.resolveSuccess'));
    // Refresh policy list and active policy rules if open
    fetchPolicies(page, search, statusFilter);
    if (activePolicy && activePolicy.policy_name === driftPolicyName) {
      handleOpenRules(activePolicy, true);
    }
  };

  // Open Policy Rules Modal
  const handleOpenRules = async (policy: StoredGuardiumPolicy, refresh = false) => {
    setActivePolicy(policy);
    setRulesLoading(true);
    setRuleSearch('');
    setRuleTypeFilter('ALL');
    setRuleSeverityFilter('ALL');
    try {
      const url = `/api/v1/guardium/policies/rules?policy=${encodeURIComponent(policy.policy_name)}${refresh ? '&refresh=true' : ''}`;
      const res = await fetch(url);
      if (!res.ok) {
        throw new Error(`HTTP ${res.status}`);
      }
      const data = localizeApiBody(await res.json());
      const fetchedRules: GuardiumPolicyRule[] = data.rules || [];
      setRules(fetchedRules);
      // Default: all collapsed. Rules expanded in this session are remembered per policy (sessionStorage).
      setExpandedRules(loadExpanded(policy.policy_name));

      // update rules_count in local state if refreshed
      if (typeof data.rules_count === 'number') {
        setPolicies(prev =>
          prev.map(p => (p.policy_name === policy.policy_name ? { ...p, rules_count: data.rules_count } : p))
        );
      }
    } catch (err: unknown) {
      const errMsg = err instanceof Error ? err.message : t('policiesUi.rulesFetchFailed');
      showNotice('error', t('policiesUi.rulesFetchFailedFor', { name: policy.policy_name, msg: errMsg }));
    } finally {
      setRulesLoading(false);
    }
  };

  const expKey = (name?: string) => `qs-pol-exp:${name || ''}`;
  const loadExpanded = (name: string): Record<string | number, boolean> => {
    try { return JSON.parse(window.sessionStorage.getItem(expKey(name)) || '{}') || {}; } catch { return {}; }
  };
  const saveExpanded = (map: Record<string | number, boolean>) => {
    try { if (activePolicy) window.sessionStorage.setItem(expKey(activePolicy.policy_name), JSON.stringify(map)); } catch { /* no sessionStorage: not remembered */ }
  };
  const toggleRuleExpand = (key: string | number) => {
    const next = { ...expandedRules, [key]: !expandedRules[key] };
    setExpandedRules(next);
    saveExpanded(next);
  };

  const expandAllRules = () => {
    const expMap: Record<string | number, boolean> = {};
    rules.forEach((r, idx) => {
      expMap[r.rule_id || idx] = true;
    });
    setExpandedRules(expMap);
    saveExpanded(expMap);
  };

  const collapseAllRules = () => {
    setExpandedRules({});
    saveExpanded({});
  };

  // Trigger Reinstall Policy
  const handleReinstall = async (policy: StoredGuardiumPolicy) => {
    const confirmMsg = t('policiesUi.reinstallConfirm', { name: policy.policy_name });
    if (!(await ask({ title: t('policiesUi.reinstallConfirmTitle'), body: confirmMsg, confirmLabel: t('policiesUi.reinstall'), tone: 'primary', startOnCancel: true }))) return;

    setReinstallingPolicy(policy.policy_name);
    try {
      const res = await fetch('/api/v1/guardium/policies/reinstall', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ policy: policy.policy_name }),
      });
      const data = localizeApiBody(await res.json());
      if (!res.ok || data.status === 'error') {
        throw new Error(data.message || data.error || t('policiesUi.reinstallFailed'));
      }
      showNotice('success', data.message || t('policiesUi.reinstallSuccess', { name: policy.policy_name }));
      setPolicyNeedsReinstall(false);
      // Refresh list to update timestamps
      fetchPolicies(page, search, statusFilter);
    } catch (err: unknown) {
      const errMsg = err instanceof Error ? err.message : t('policiesUi.reinstallError');
      showNotice('error', errMsg);
    } finally {
      setReinstallingPolicy(null);
    }
  };

  // Reorder Handler (Drag & Drop or Step Arrow)
  const handleMoveRule = async (currentIndex: number, direction: 'up' | 'down') => {
    if (!activePolicy || reordering) return;
    const targetIndex = direction === 'up' ? currentIndex - 1 : currentIndex + 1;
    if (targetIndex < 0 || targetIndex >= rules.length) return;

    const movingRule = rules[currentIndex];
    const targetOrder = targetIndex + 1; // 1-indexed

    const updated = [...rules];
    const [removed] = updated.splice(currentIndex, 1);
    updated.splice(targetIndex, 0, removed);
    const resequenced = updated.map((r, i) => ({ ...r, rule_order: i + 1 }));
    setRules(resequenced);
    setReordering(true);

    try {
      const res = await fetch('/api/v1/guardium/policies/rules/reorder', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          policy_name: activePolicy.policy_name,
          rule_desc: movingRule.rule_description,
          new_order: targetOrder,
        }),
      });
      const data = localizeApiBody(await res.json());
      if (!res.ok || data.status === 'error') {
        throw new Error(data.message || data.error || t('policiesUi.reorderFailed'));
      }
      if (Array.isArray(data.rules) && data.rules.length > 0) {
        setRules(data.rules);
      }
      setPolicyNeedsReinstall(true);
      showNotice('success', t('policiesUi.ruleMovedTo', { name: movingRule.rule_description, order: targetOrder }));
    } catch (err: unknown) {
      const msg = err instanceof Error ? err.message : t('policiesUi.reorderError');
      showNotice('error', msg);
      setRules(rules);
    } finally {
      setReordering(false);
    }
  };

  const handleDragStart = (e: React.DragEvent, index: number) => {
    setDraggedRuleIndex(index);
    e.dataTransfer.effectAllowed = 'move';
    e.dataTransfer.setData('text/plain', String(index));
  };

  const handleDragOver = (e: React.DragEvent, index: number) => {
    e.preventDefault();
    e.dataTransfer.dropEffect = 'move';
    if (dragOverRuleIndex !== index) {
      setDragOverRuleIndex(index);
    }
  };

  const handleDragEnd = () => {
    setDraggedRuleIndex(null);
    setDragOverRuleIndex(null);
  };

  const handleDrop = async (e: React.DragEvent, targetIndex: number) => {
    e.preventDefault();
    if (draggedRuleIndex === null || draggedRuleIndex === targetIndex || !activePolicy || reordering) {
      handleDragEnd();
      return;
    }

    const movingRule = rules[draggedRuleIndex];
    const targetOrder = targetIndex + 1; // 1-indexed

    const updated = [...rules];
    const [removed] = updated.splice(draggedRuleIndex, 1);
    updated.splice(targetIndex, 0, removed);
    const resequenced = updated.map((r, i) => ({ ...r, rule_order: i + 1 }));
    setRules(resequenced);
    setReordering(true);
    handleDragEnd();

    try {
      const res = await fetch('/api/v1/guardium/policies/rules/reorder', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          policy_name: activePolicy.policy_name,
          rule_desc: movingRule.rule_description,
          new_order: targetOrder,
        }),
      });
      const data = localizeApiBody(await res.json());
      if (!res.ok || data.status === 'error') {
        throw new Error(data.message || data.error || t('policiesUi.reorderFailed'));
      }
      if (Array.isArray(data.rules) && data.rules.length > 0) {
        setRules(data.rules);
      }
      setPolicyNeedsReinstall(true);
      showNotice('success', t('policiesUi.ruleMovedTo', { name: movingRule.rule_description, order: targetOrder }));
    } catch (err: unknown) {
      const msg = err instanceof Error ? err.message : t('policiesUi.reorderError');
      showNotice('error', msg);
      setRules(rules);
    } finally {
      setReordering(false);
    }
  };

  // Toggle Continue To Next Rule directly from rule card/row (Guardium style)
  const handleToggleContinue = async (rule: GuardiumPolicyRule) => {
    if (!activePolicy) return;
    const newContinue = !rule.continue_to_next_rule;
    // Optimistic UI update
    setRules(prev =>
      prev.map(r =>
        r.rule_description === rule.rule_description ? { ...r, continue_to_next_rule: newContinue } : r
      )
    );
    try {
      const res = await fetch('/api/v1/guardium/policies/rules/update', {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          policy_name: activePolicy.policy_name,
          rule_desc: rule.rule_description,
          continue_to_next: newContinue ? 'true' : 'false',
        }),
      });
      const data = localizeApiBody(await res.json());
      if (!res.ok || data.status === 'error') {
        throw new Error(data.message || data.error || t('policiesUi.continueUpdateFailed'));
      }
      setPolicyNeedsReinstall(true);
      showNotice(
        'success',
        newContinue
          ? t('policiesUi.continueFlowOn', { name: rule.rule_description })
          : t('policiesUi.continueFlowOff', { name: rule.rule_description })
      );
    } catch (err: unknown) {
      const msg = err instanceof Error ? err.message : t('policiesUi.continueUpdateFailed');
      showNotice('error', msg);
      // Revert optimistic update
      setRules(prev =>
        prev.map(r =>
          r.rule_description === rule.rule_description ? { ...r, continue_to_next_rule: !newContinue } : r
        )
      );
    }
  };

  // Open Edit Modal with full pre-population
  const openEditRule = (rule: GuardiumPolicyRule) => {
    const form: RuleFormData = { ...initialRuleFormData };
    form.rule_desc = rule.rule_description;
    form.new_desc = rule.rule_description;
    form.rule_type = rule.rule_type || 'Access';

    // Normalize severity
    const s = (rule.severity || 'HIGH').toUpperCase();
    if (s.includes('INFO')) form.severity = 'INFO';
    else if (s.includes('LOW')) form.severity = 'LOW';
    else if (s.includes('MED')) form.severity = 'MED';
    else if (s.includes('CRIT')) form.severity = 'CRITICAL';
    else form.severity = 'HIGH';

    form.continue_to_next = !!rule.continue_to_next_rule;

    // Action
    if (rule.actions && rule.actions.length > 0) {
      form.action_name = rule.actions[0].action_name;
    } else {
      form.action_name = 'ALERT PER MATCH';
    }

    form.sessionCriteria = [];
    form.sqlCriteria = [];
    form.otherCriteria = [];

    // Parameters extraction into dynamic rows
    rule.parameters?.forEach(p => {
      const rawName = (p.parameter_name || '').trim();
      const rawOp = (p.parameter_operator || '=').trim();
      const rawVal = (p.parameter_value || '').trim();

      const paramDef = findParamDefByLabelOrKey(rawName);
      const paramKey = paramDef ? paramDef.paramKey : rawName.toLowerCase().replace(/\s+/g, '_');
      const category: CriteriaCategory = paramDef ? paramDef.category : 'Session';

      // Normalize operator
      let op = '=';
      const opLower = rawOp.toLowerCase();
      if (opLower.includes('every')) {
        op = 'Every Member In Group';
      } else if (opLower.includes('not in group') || (opLower.includes('not') && opLower.includes('group'))) {
        op = 'Not In Group';
      } else if (opLower.includes('in group') || opLower.includes('group')) {
        op = 'In Group';
      } else if (opLower === '!=' || opLower.includes('not') || opLower.includes('unequal')) {
        op = '!=';
      } else {
        op = '=';
      }

      // Determine unit if threshold
      let unit = '';
      let val = rawVal;
      if (paramKey === 'records_affected_threshold' || paramKey === 'response_length_threshold') {
        if (rawVal.includes('query')) {
          unit = '/ query';
          val = rawVal.replace(/[^\d-]/g, '');
        } else if (rawVal.includes('session')) {
          unit = '/ session';
          val = rawVal.replace(/[^\d-]/g, '');
        } else {
          unit = '/ session';
        }
      }

      const row: CriteriaRow = {
        id: Math.random().toString(36).substring(2, 9),
        paramKey,
        operator: op,
        value: val.replace(/^-/, ''),
        unit,
      };

      if (category === 'Session') form.sessionCriteria.push(row);
      else if (category === 'SQL') form.sqlCriteria.push(row);
      else form.otherCriteria.push(row);
    });

    // Ensure each category has at least one row ready
    if (form.sessionCriteria.length === 0) form.sessionCriteria.push(createEmptyCriteriaRow());
    if (form.sqlCriteria.length === 0) form.sqlCriteria.push(createEmptyCriteriaRow());
    if (form.otherCriteria.length === 0) form.otherCriteria.push(createEmptyCriteriaRow());

    setEditForm(form);
    setEditAccordions({ definition: true, criteria: true, action: true });
    setEditingRule(rule);
  };

  const submitEditRule = async () => {
    if (!activePolicy || !editingRule || savingRule) return;
    setSavingRule(true);
    try {
      const criteriaPayload = [
        ...editForm.sessionCriteria,
        ...editForm.sqlCriteria,
        ...editForm.otherCriteria,
      ]
        .filter(r => r.paramKey && (r.value || r.paramKey === 'app_event_exists' || r.paramKey === 'trigger_once_per_session'))
        .map(r => ({
          param_key: r.paramKey,
          operator: r.operator,
          value: r.value,
          unit: r.unit,
        }));

      const res = await fetch('/api/v1/guardium/policies/rules/update', {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          policy_name: activePolicy.policy_name,
          rule_desc: editForm.rule_desc,
          new_desc: editForm.new_desc !== editForm.rule_desc ? editForm.new_desc : undefined,
          rule_type: editForm.rule_type,
          severity: editForm.severity,
          continue_to_next: editForm.continue_to_next ? 'true' : 'false',
          action_name: editForm.action_name,
          criteria: criteriaPayload,
        }),
      });
      const data = localizeApiBody(await res.json());
      if (!res.ok || data.status === 'error') {
        throw new Error(data.message || data.error || t('policiesUi.ruleUpdateFailed'));
      }
      if (Array.isArray(data.rules) && data.rules.length > 0) {
        setRules(data.rules);
      }
      setEditingRule(null);
      setPolicyNeedsReinstall(true);
      showNotice('success', t('policiesUi.ruleUpdated', { name: editForm.new_desc || editForm.rule_desc }));
    } catch (err: unknown) {
      const msg = err instanceof Error ? err.message : t('policiesUi.ruleUpdateError');
      showNotice('error', msg);
    } finally {
      setSavingRule(false);
    }
  };

  const submitCreateRule = async () => {
    if (!activePolicy || !createForm.rule_desc.trim() || creatingRule) return;
    setCreatingRule(true);
    try {
      const criteriaPayload = [
        ...createForm.sessionCriteria,
        ...createForm.sqlCriteria,
        ...createForm.otherCriteria,
      ]
        .filter(r => r.paramKey && (r.value || r.paramKey === 'app_event_exists' || r.paramKey === 'trigger_once_per_session'))
        .map(r => ({
          param_key: r.paramKey,
          operator: r.operator,
          value: r.value,
          unit: r.unit,
        }));

      const res = await fetch('/api/v1/guardium/policies/rules/create', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          policy_name: activePolicy.policy_name,
          rule_desc: createForm.rule_desc.trim(),
          rule_type: createForm.rule_type,
          severity: createForm.severity,
          continue_to_next: createForm.continue_to_next ? 'true' : 'false',
          action_name: createForm.action_name,
          criteria: criteriaPayload,
        }),
      });
      const data = localizeApiBody(await res.json());
      if (!res.ok || data.status === 'error') {
        throw new Error(data.message || data.error || t('policiesUi.ruleCreateFailed'));
      }
      if (Array.isArray(data.rules) && data.rules.length > 0) {
        setRules(data.rules);
      }
      setIsCreatingRule(false);
      setCreateForm({ ...initialRuleFormData });
      setPolicyNeedsReinstall(true);
      showNotice('success', t('policiesUi.ruleCreated', { name: createForm.rule_desc }));
    } catch (err: unknown) {
      const msg = err instanceof Error ? err.message : t('policiesUi.ruleCreateError');
      showNotice('error', msg);
    } finally {
      setCreatingRule(false);
    }
  };

  const submitDeleteRule = async () => {
    if (!activePolicy || !deletingRule || deleting) return;
    setDeleting(true);
    try {
      const res = await fetch('/api/v1/guardium/policies/rules/delete', {
        method: 'DELETE',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          policy_name: activePolicy.policy_name,
          rule_desc: deletingRule.rule_description,
        }),
      });
      const data = localizeApiBody(await res.json());
      if (!res.ok || data.status === 'error') {
        throw new Error(data.message || data.error || t('policiesUi.ruleDeleteFailed'));
      }
      if (Array.isArray(data.rules)) {
        setRules(data.rules);
      } else {
        setRules(prev => prev.filter(r => r.rule_description !== deletingRule.rule_description));
      }
      showNotice('success', t('policiesUi.ruleDeleted', { name: deletingRule.rule_description }));
      setDeletingRule(null);
      setPolicyNeedsReinstall(true);
    } catch (err: unknown) {
      const msg = err instanceof Error ? err.message : t('policiesUi.ruleDeleteError');
      showNotice('error', msg);
    } finally {
      setDeleting(false);
    }
  };

  const submitAddAction = async () => {
    if (!activePolicy || !actionRule || !newActionName || addingAction) return;
    setAddingAction(true);
    try {
      const res = await fetch('/api/v1/guardium/policies/rules/actions/add', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          policy_name: activePolicy.policy_name,
          rule_desc: actionRule.rule_description,
          action_name: newActionName,
          // Rule action fields of the original Guardium GUI:
          // * Message Template + * Notification Type (+ MAIL recipient)
          ...(newActionName.startsWith('ALERT') ? {
            message_template: newActionTemplate || undefined,
            notification_type: newActionNotifType || undefined,
            ...(newActionNotifType === 'MAIL' ? { alert_user_login_name: newActionAlertUser || undefined } : {}),
          } : {}),
        }),
      });
      const data = localizeApiBody(await res.json());
      if (!res.ok || data.status === 'error') {
        throw new Error(data.message || data.error || t('policiesUi.actionAddFailed'));
      }
      if (Array.isArray(data.rules) && data.rules.length > 0) {
        setRules(data.rules);
      }
      setActionRule(null);
      setPolicyNeedsReinstall(true);
      showNotice('success', t('policiesUi.actionAdded', { name: newActionName }));
    } catch (err: unknown) {
      const msg = err instanceof Error ? err.message : t('policiesUi.actionAddError');
      showNotice('error', msg);
    } finally {
      setAddingAction(false);
    }
  };

  // Readable action description: "Notification by SNMP using LEEF message template".
  // Built from the Guardium action parameters; LOG actions have no description
  // (it is empty in the Guardium GUI too).
  const describeAction = (act: PolicyRuleAction): string => {
    if (!act.action_name || !act.action_name.toUpperCase().startsWith('ALERT')) return '';
    const tmpl = act.parameters?.find(
      p => p.parameter_type === 'MSG_TMPLT' || /template/i.test(p.parameter_name || '')
    )?.parameter_value || '';
    // The notification type may be in the recipient value (SNMP/SYSLOG) or in the type (MAIL: the value is the recipient name, e.g. "soc").
    const notif = act.receivers?.flatMap(rcv => [(rcv.parameter_value || '').toUpperCase(), (rcv.parameter_type || '').toUpperCase()])
      .find(v => v === 'SNMP' || v === 'MAIL' || v === 'SYSLOG') || '';
    return tmpl
      ? t('policiesUi.actionDescribeTmpl', { notif: notif || '?', tmpl })
      : t('policiesUi.actionDescribe', { notif: notif || '?' });
  };

  // Rule card summary line: the first N conditions in readable language ("Object in group -Critical Tables and Command = SELECT +1 more condition").
  const ruleConditionText = (rule: GuardiumPolicyRule, limit: number): string => {
    const params = rule.parameters || [];
    if (params.length === 0) return t('policiesUi.rdWhenAll');
    const parts = params.slice(0, limit).map(p => `${fieldLabel(t, p.parameter_name)} ${opLabel(t, p.parameter_operator)} ${p.parameter_value}`);
    const more = params.length > limit ? ` ${t('policiesUi.rdMoreConditions', { n: params.length - limit })}` : '';
    return parts.join(` ${t('policiesUi.rdAnd')} `) + more;
  };
  const ruleActionText = (rule: GuardiumPolicyRule): string =>
    rule.actions && rule.actions.length > 0
      ? rule.actions.map(a => actionLabel(t, a.action_name)).join(', ')
      : t('policiesUi.rdNoActionShort');

  // Editability follows the Guardium action metadata: only ALERT actions have
  // Message Template / Notification Type parameters; LOG/BLOCK etc. cannot be edited.
  const isActionEditable = (act: PolicyRuleAction): boolean =>
    !!act.action_name && act.action_name.toUpperCase().startsWith('ALERT');

  const openEditAction = (rule: GuardiumPolicyRule, act: PolicyRuleAction) => {
    const tmpl = act.parameters?.find(p => p.parameter_type === 'MSG_TMPLT' || /template/i.test(p.parameter_name || ''))?.parameter_value || 'LEEF';
    const notif = act.receivers?.map(rcv => (rcv.parameter_value || '').toUpperCase()).find(v => v === 'SNMP' || v === 'MAIL' || v === 'SYSLOG') || 'SNMP';
    const alertUser = act.receivers?.map(rcv => rcv.parameter_value || '').find(v => v && !['SNMP', 'MAIL', 'SYSLOG'].includes(v.toUpperCase())) || DEFAULT_ALERT_USER;
    setNewActionName(act.action_name);
    setNewActionTemplate(tmpl);
    setNewActionNotifType(notif);
    setNewActionAlertUser(alertUser);
    setActionRule(rule);
    setActionEditTarget({ rule, action: act });
  };

  const closeActionModal = () => {
    setActionRule(null);
    setActionEditTarget(null);
  };

  const submitEditAction = async () => {
    if (!activePolicy || !actionEditTarget || addingAction) return;
    setAddingAction(true);
    try {
      const res = await fetch('/api/v1/guardium/policies/rules/actions/update', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          policy_name: activePolicy.policy_name,
          rule_desc: actionEditTarget.rule.rule_description,
          action_name: actionEditTarget.action.action_name,
          message_template: newActionTemplate || undefined,
          notification_type: newActionNotifType || undefined,
          ...(newActionNotifType === 'MAIL' ? { alert_user_login_name: newActionAlertUser || undefined } : {}),
        }),
      });
      const data = localizeApiBody(await res.json());
      if (!res.ok || data.status === 'error') {
        throw new Error(data.message || data.error || t('policiesUi.actionUpdateFailed'));
      }
      if (Array.isArray(data.rules) && data.rules.length > 0) {
        setRules(data.rules);
        const updated = (data.rules as GuardiumPolicyRule[]).find(
          r => r.rule_description === actionEditTarget.rule.rule_description
        );
        if (updated) setEditingRule(updated);
      }
      closeActionModal();
      setPolicyNeedsReinstall(true);
      showNotice('success', t('policiesUi.actionUpdated', { name: actionEditTarget.action.action_name }));
    } catch (err: unknown) {
      const msg = err instanceof Error ? err.message : t('policiesUi.actionUpdateError');
      showNotice('error', msg);
    } finally {
      setAddingAction(false);
    }
  };

  const submitDeleteAction = async () => {
    if (!activePolicy || !actionDeleteTarget || deletingAction) return;
    setDeletingAction(true);
    try {
      const res = await fetch('/api/v1/guardium/policies/rules/actions/delete', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          policy_name: activePolicy.policy_name,
          rule_desc: actionDeleteTarget.rule.rule_description,
          action_name: actionDeleteTarget.action.action_name,
        }),
      });
      const data = localizeApiBody(await res.json());
      if (!res.ok || data.status === 'error') {
        throw new Error(data.message || data.error || t('policiesUi.actionDeleteFailed'));
      }
      if (Array.isArray(data.rules) && data.rules.length > 0) {
        setRules(data.rules);
        const updated = (data.rules as GuardiumPolicyRule[]).find(
          r => r.rule_description === actionDeleteTarget.rule.rule_description
        );
        if (updated) setEditingRule(updated);
      }
      showNotice('success', t('policiesUi.actionDeleted', { name: actionDeleteTarget.action.action_name }));
      setActionDeleteTarget(null);
      setPolicyNeedsReinstall(true);
    } catch (err: unknown) {
      const msg = err instanceof Error ? err.message : t('policiesUi.actionDeleteError');
      showNotice('error', msg);
    } finally {
      setDeletingAction(false);
    }
  };

  // Filter rules inside modal
  const filteredRules = rules.filter(r => {
    if (ruleTypeFilter !== 'ALL' && (r.rule_type || '').toUpperCase() !== ruleTypeFilter.toUpperCase()) {
      return false;
    }
    if (ruleSeverityFilter !== 'ALL' && (r.severity || '').toUpperCase() !== ruleSeverityFilter.toUpperCase()) {
      return false;
    }
    if (!ruleSearch) return true;
    const q = ruleSearch.toLowerCase();
    if (r.rule_description.toLowerCase().includes(q)) return true;
    if (String(r.rule_id).includes(q)) return true;
    if (r.rule_type && r.rule_type.toLowerCase().includes(q)) return true;
    if (r.severity && r.severity.toLowerCase().includes(q)) return true;
    if (r.parameters?.some(p =>
      p.parameter_name.toLowerCase().includes(q) ||
      p.parameter_value.toLowerCase().includes(q) ||
      p.parameter_operator.toLowerCase().includes(q) ||
      (p.group_id && String(p.group_id).includes(q))
    )) return true;
    if (r.actions?.some(a =>
      a.action_name.toLowerCase().includes(q) ||
      a.parameters?.some(ap => ap.parameter_value.toLowerCase().includes(q)) ||
      a.receivers?.some(ar => ar.parameter_value.toLowerCase().includes(q) || ar.parameter_type.toLowerCase().includes(q))
    )) return true;
    return false;
  });

  const totalPages = Math.max(1, Math.ceil(totalCount / pageSize));

  // Rule type / severity / action read as coloured words (status only), never as boxes.
  const getRuleTypeBadge = (ruleType?: string) => {
    const t = (ruleType || '').toUpperCase();
    if (t === 'ACCESS') return 'text-info';
    if (t === 'EXCEPTION' || t === 'EXTRUSION') return 'text-primary';
    return 'text-muted';
  };

  const getSeverityBadge = (severity?: string) => {
    const s = (severity || '').toUpperCase();
    if (s === 'HIGH') return 'text-danger';
    if (s === 'MED' || s === 'MEDIUM') return 'text-warning';
    if (s === 'INFO' || s === 'LOW') return 'text-info';
    return 'text-muted';
  };

  const getActionBadge = (actionName: string) => {
    const u = actionName.toUpperCase();
    if (u.includes('TERMINATE') || u.includes('BLOCK') || u.includes('DISCONNECT')) return 'text-danger';
    if (u.includes('ALERT')) return 'text-warning';
    if (u.includes('REDACT') || u.includes('MASK')) return 'text-primary';
    if (u.includes('LOG')) return 'text-info';
    return 'text-foreground';
  };


  if (!capabilitiesLoading && capabilities?.has_guardium_live === false) {
    return null;
  }

  const levelLabel = (lvl: string) => (lvl === 'Selective' ? t('i18nExtra.policies.levelSelective') : !lvl || lvl === 'Regular' ? t('i18nExtra.policies.levelRegular') : lvl);
  const policyCols: Column<StoredGuardiumPolicy>[] = [
    { key: 'id', header: 'ID', className: 'w-16 font-mono text-xs text-muted', render: (p) => p.id || '—' },
    {
      key: 'name',
      header: t('policiesUi.colName'),
      render: (p) => (
        <div className="min-w-0">
          <p className="flex flex-wrap items-center gap-1.5 break-words font-medium text-foreground">
            {p.policy_name}
            {p.selective_audit_trail === 'true' && <StatusBadge tone="warn" label={t('i18nExtra.policies.levelSelective')} title={t('policiesUi.selectiveTooltip')} />}
          </p>
          {p.policy_category && <p className="text-xs text-muted">{t('policiesUi.category')}: {p.policy_category}</p>}
        </div>
      ),
    },
    { key: 'level', header: t('policiesUi.colLevelType'), className: 'whitespace-nowrap text-muted', render: (p) => levelLabel(p.policy_level) },
    { key: 'rules', header: t('policiesUi.colRules'), className: 'whitespace-nowrap tabular-nums', render: (p) => (p.rules_count > 0 ? p.rules_count : '—') },
    {
      key: 'installed',
      header: t('policiesUi.colInstallStatus'),
      render: (p) => (
        <div className="space-y-0.5">
          <StatusBadge tone={p.is_installed === 1 ? 'ok' : 'neutral'} label={p.is_installed === 1 ? t('policiesUi.installedActive') : t('policiesUi.notInstalled')} />
          {p.is_installed === 1 && p.installed_appliances && p.installed_appliances.length > 0 && (
            <p className="max-w-[220px] truncate font-mono text-xs text-muted" title={p.installed_appliances.join('\n')}>{p.installed_appliances.join(', ')}</p>
          )}
        </div>
      ),
    },
    { key: 'sync', header: t('policiesUi.colLastUpdate'), className: 'whitespace-nowrap text-xs tabular-nums text-muted', render: (p) => (p.last_sync_at ? formatZonedDateTime(p.last_sync_at) : '—') },
  ];
  const sessionError = backendAuthError;

  return (
    <div className="flex-1 flex flex-col h-screen overflow-hidden bg-background">
      {/* On wide, tall screens (fit:) the page does not scroll: toolbar and counts stay fixed and the policy table scrolls inside itself. */}
      <div className="flex-1 overflow-auto p-4 sm:p-6 space-y-3 fit:flex fit:flex-col fit:space-y-0 fit:gap-3 fit:overflow-hidden fit:min-h-0 [&>*]:shrink-0">
        <Toolbar
          search={{ value: search, onChange: (v) => { setSearch(v); setPage(1); }, placeholder: t('policiesUi.searchPlaceholder'), label: t('policiesUi.searchPlaceholder'), testId: 'policies-search' }}
          segmented={
            <SegmentedFilter
              label={t('policiesUi.colInstallStatus')}
              value={statusFilter}
              onChange={(v) => { setStatusFilter(v as typeof statusFilter); setPage(1); }}
              testId="policies-status-filter"
              options={[
                { id: 'ALL', label: t('policiesUi.filterAllShort'), count: allCount },
                { id: 'INSTALLED', label: t('policiesUi.filterInstalledShort'), count: installedCount },
                { id: 'NOT_INSTALLED', label: t('policiesUi.filterNotInstalledShort'), count: Math.max(0, allCount - installedCount) },
              ]}
            />
          }
          meta={
            <span suppressHydrationWarning className="inline-flex items-center gap-2 whitespace-nowrap">
              <span className="tabular-nums" data-testid="policies-counts">{t('policiesUi.countsLine', { n: allCount, m: policies.reduce((a, p) => a + (p.rules_count || 0), 0) })}</span>
              {/* When synced, the sync time moves into the badge tooltip and the hint so the toolbar stays one row at 1280. */}
              {mounted && isSynced && <StatusBadge tone="ok" label={t('policiesUi.syncedBadge')} title={lastSyncAt ? `${t('policiesUi.lastSync')}: ${formatZonedDateTime(lastSyncAt)}` : undefined} />}
              {mounted && !isSynced && lastSyncAt && <span>{t('policiesUi.lastSync')} <span className="tabular-nums text-foreground">{formatZonedDateTime(lastSyncAt)}</span></span>}
              <InfoHint text={mounted && lastSyncAt ? `${t('policiesUi.subtitle')} ${t('policiesUi.lastSync')}: ${formatZonedDateTime(lastSyncAt)}.` : t('policiesUi.subtitle')} testId="policies-subtitle-hint" />
            </span>
          }
          actions={!canEdit ? <AdminOnlyNote /> : (
            <Button
              variant="primary"
              size="sm"
              onClick={handleSync}
              disabled={syncing || !hasIntegration}
              title={!hasIntegration ? t('policiesUi.noIntegrationTitle') : t('policiesUi.syncBtnCm')}
              data-testid="policies-sync"
            >
              <RefreshCw className={`h-3.5 w-3.5 ${syncing ? 'animate-spin' : ''}`} />
              {syncing ? t('policiesUi.syncing') : t('policiesUi.syncBtn')}
            </Button>
          )}
        />

        {backendError && (
          <div className="flex items-start gap-2">
            <div className="min-w-0 flex-1">
              <Notice tone="danger" role="alert" testId="policies-error">
                {sessionError
                  ? <><span className="font-medium">{t('policiesUi.sessionErrorTitle')}</span> {t('policiesUi.sessionErrorBody')}</>
                  : <><span className="font-medium">{t('policiesUi.backendErrorTitle')}</span> {t('policiesUi.backendErrorBody', { msg: backendError })}</>}
              </Notice>
            </div>
            <Button variant="secondary" size="sm" onClick={() => fetchPolicies(page, search, statusFilter, true)}>{t('policiesUi.retry')}</Button>
          </div>
        )}

        <div className="bg-surface border border-border rounded-lg overflow-hidden fit:!shrink fit:min-h-0 fit:flex fit:flex-col">
          <div ref={policiesBodyRef} className="overflow-x-auto fit:flex-1 fit:min-h-0 fit:overflow-auto">
            {loading && policies.length === 0 ? (
              <SkeletonTable rows={6} cols={6} className="border-0 rounded-none" />
            ) : (
              <DataTable
                dense
                stickyHeader
                columns={policyCols}
                rows={policies}
                rowKey={(p) => p.policy_name}
                onRowClick={(p) => void handleOpenRules(p)}
                rowLabel={(p) => p.policy_name}
                testId="policies-table"
                rowTestId="policy-row"
                emptyTitle={backendError ? (sessionError ? t('policiesUi.needLoginTitle') : t('policiesUi.backendUnreachableTitle')) : search || statusFilter !== 'ALL' ? t('policiesUi.noMatchTitle') : t('policiesUi.noPoliciesTitle')}
                emptyDescription={backendError ? undefined : !hasIntegration ? t('policiesUi.noIntegrationHint') : t('policiesUi.syncHint')}
                emptyAction={!backendError && hasIntegration && canEdit && !search && statusFilter === 'ALL' ? (
                  <Button variant="secondary" size="sm" onClick={handleSync} disabled={syncing}>
                    <RefreshCw className={`h-3.5 w-3.5 ${syncing ? 'animate-spin' : ''}`} />
                    {t('policiesUi.startFirstSync')}
                  </Button>
                ) : undefined}
                rowActions={(p) => (
                  <RowActions
                    menuLabel={t('policiesUi.actionsFor', { name: p.policy_name })}
                    items={[
                      { id: 'rules', label: t('policiesUi.rules'), icon: ListOrdered, onSelect: () => void handleOpenRules(p), testId: 'policy-open-rules' },
                      { id: 'drift', label: t('policiesUi.driftCheck'), icon: GitCompare, title: t('policiesUi.driftTooltip'), onSelect: () => void handleCheckPolicyDrift(p.policy_name, p.id), testId: 'policy-drift' },
                      { id: 'revisions', label: t('policiesUi.revisions'), icon: History, title: t('policiesUi.revisionsTooltip'), onSelect: () => { setRevTarget({ id: p.policy_name, name: p.policy_name }); setRevModalOpen(true); }, testId: 'policy-revisions' },
                      {
                        id: 'reinstall',
                        label: reinstallingPolicy === p.policy_name ? t('policiesUi.reinstallingShort') : t('policiesUi.reinstall'),
                        icon: RotateCw,
                        hidden: p.is_installed !== 1,
                        disabled: reinstallingPolicy === p.policy_name || !canReinstall,
                        title: canReinstall ? t('policiesUi.reinstallTooltip') : t('policiesUi.reinstallNoPerm'),
                        onSelect: () => handleReinstall(p),
                        testId: 'policy-reinstall',
                      },
                    ]}
                  />
                )}
              />
            )}
          </div>

          {totalCount > 0 && (
            <div className="flex items-center justify-between px-4 py-2 border-t border-border text-xs text-muted">
              <div className="flex items-center gap-2">
                <span>{t('policiesUi.paginationInfo', { total: totalCount, from: (page - 1) * pageSize + 1, to: Math.min(page * pageSize, totalCount) })}</span>
                <label className="flex items-center gap-1">
                  <span>{t('policiesUi.perPage')}</span>
                  <select
                    value={pageSize}
                    onChange={e => { setPageSize(Number(e.target.value)); setPage(1); }}
                    className="h-7 rounded-md border border-border-strong bg-background px-1.5 text-xs text-foreground focus:outline-none"
                    data-testid="policies-page-size"
                  >
                    {[10, 20, 50, 100].map((n) => <option key={n} value={n}>{n}</option>)}
                  </select>
                </label>
              </div>
              <div className="flex items-center gap-1">
                <Button variant="ghost" size="icon-sm" onClick={() => setPage(p => Math.max(1, p - 1))} disabled={page <= 1} title={t('policiesUi.prevPage')} aria-label={t('policiesUi.prevPage')} data-testid="policies-prev">
                  <ChevronLeft className="h-4 w-4" />
                </Button>
                <span className="px-2 tabular-nums text-foreground">{page} / {totalPages}</span>
                <Button variant="ghost" size="icon-sm" onClick={() => setPage(p => Math.min(totalPages, p + 1))} disabled={page >= totalPages} title={t('policiesUi.nextPage')} aria-label={t('policiesUi.nextPage')} data-testid="policies-next">
                  <ChevronRight className="h-4 w-4" />
                </Button>
              </div>
            </div>
          )}
        </div>
      </div>

      {/* Rules of one policy. Rule and action editors replace this dialog while open (no stacked dialogs); it comes back when they close. */}
      {activePolicy && (
        <Modal
          open={!editorOpen}
          onClose={() => setActivePolicy(null)}
          size="xl"
          bodyClassName="p-0"
          testId="policy-rules-dialog"
          title={<span className="inline-flex flex-wrap items-center gap-2">{activePolicy.policy_name}<StatusBadge tone={activePolicy.is_installed === 1 ? 'ok' : 'neutral'} label={activePolicy.is_installed === 1 ? t('policiesUi.installedActive') : t('policiesUi.notInstalled')} /></span>}
          subtitle={
            <MetaList items={[
              { label: 'ID', value: <span className="font-mono">{activePolicy.id}</span> },
              { label: t('policiesUi.category'), value: activePolicy.policy_category, hidden: !activePolicy.policy_category },
              { label: t('policiesUi.level'), value: ((lvl: string) => (lvl === 'Selective' ? t('i18nExtra.policies.levelSelective') : !lvl || lvl === 'Regular' ? t('i18nExtra.policies.levelRegular') : lvl))(activePolicy.policy_level) },
              { label: t('policiesUi.colRules'), value: rules.length },
            ]} />
          }
          footer={
            <>
              {activePolicy.is_installed === 1 && activePolicy.installed_appliances?.length > 0 && (
                <span className="mr-auto self-center text-xs text-muted">{t('policiesUi.installedAppliances')} <span className="font-mono text-foreground">{activePolicy.installed_appliances.join(', ')}</span></span>
              )}
              <Button variant="secondary" size="sm" onClick={() => setActivePolicy(null)}>{t('policiesUi.close')}</Button>
              {activePolicy.is_installed === 1 && (
                <Button
                  variant="secondary"
                  size="sm"
                  disabled={!canReinstall || reinstallingPolicy === activePolicy.policy_name}
                  title={canReinstall ? t('policiesUi.reinstallTooltip') : t('policiesUi.reinstallNoPerm')}
                  onClick={() => {
                    const p = activePolicy;
                    setActivePolicy(null);
                    handleReinstall(p);
                  }}
                  data-testid="policy-reinstall-full"
                >
                  <RotateCw className="h-3.5 w-3.5" />
                  {t('policiesUi.reinstallFull')}
                </Button>
              )}
            </>
          }
        >
          <div className="flex min-h-0 flex-col">
            {/* Reinstall Banner if rules modified */}
            {policyNeedsReinstall && (
              <div data-keep-visible className="px-6 py-2.5 border-b border-border flex items-center justify-between gap-3">
                <div className="flex items-center gap-2 text-xs text-warning">
                  <AlertTriangle className="h-4 w-4 text-warning shrink-0" />
                  <span>
                    {t('policiesUi.reinstallBanner')}
                  </span>
                </div>
                <button
                  onClick={() => handleReinstall(activePolicy)}
                  disabled={reinstallingPolicy === activePolicy.policy_name || !canReinstall}
                  className="inline-flex h-8 shrink-0 items-center gap-1.5 rounded-md border border-border-strong px-3 text-xs font-medium text-foreground transition hover:bg-surface-2 disabled:opacity-50"
                  title={canReinstall ? t('policiesUi.reinstallNow') : t('policiesUi.reinstallNoPerm')}
                  aria-label={canReinstall ? t('policiesUi.reinstallNow') : t('policiesUi.reinstallNoPerm')}
                >
                  <RotateCw className={`h-3.5 w-3.5 ${reinstallingPolicy === activePolicy.policy_name ? 'animate-spin' : ''}`} />
                  <span>{t('policiesUi.reinstallNow')}</span>
                </button>
              </div>
            )}

            {/* Modal Filter & Controls Bar */}
            <div className="px-6 py-3 border-b border-border bg-surface flex flex-wrap items-center justify-between gap-3 text-xs">
              <div className="flex items-center gap-3 flex-1 min-w-[240px] max-w-sm">
                <div className="relative w-full">
                  <Search className="h-3.5 w-3.5 absolute left-3 top-2.5 text-muted" />
                  <input
                    type="text"
                    value={ruleSearch}
                    onChange={e => setRuleSearch(e.target.value)}
                    placeholder={t('policiesUi.ruleFilterPlaceholder')}
                    className="w-full bg-surface-2 border border-border rounded-md text-xs pl-8 pr-3 py-1.5 text-foreground focus:outline-none focus:border-primary"
                  />
                </div>
              </div>

              {/* Filters: single row, select boxes (no button cloud) */}
              {([
                { label: t('policiesUi.typeLabel'), value: ruleTypeFilter, set: setRuleTypeFilter, opts: ['ALL', 'ACCESS', 'EXCEPTION', 'EXTRUSION'], testId: 'policy-rule-type-filter' },
                { label: t('policiesUi.severityLabel'), value: ruleSeverityFilter, set: setRuleSeverityFilter, opts: ['ALL', 'HIGH', 'MED', 'INFO'], testId: 'policy-rule-severity-filter' },
              ]).map((f) => (
                <label key={f.testId} className="flex items-center gap-1.5 text-xs text-muted">
                  <span>{f.label}</span>
                  <select
                    value={f.value}
                    onChange={(e) => f.set(e.target.value)}
                    data-testid={f.testId}
                    className="h-8 rounded-md border border-border-strong bg-surface px-2 text-sm text-foreground focus:border-primary focus:outline-none"
                  >
                    {f.opts.map((k) => <option key={k} value={k}>{k === 'ALL' ? t('policiesUi.all') : k}</option>)}
                  </select>
                </label>
              ))}

              {/* Action Buttons: Add Rule & Expand/Collapse */}
              <div className="flex items-center gap-3">
                <Button variant="ghost" size="sm" onClick={() => handleCheckPolicyDrift(activePolicy.policy_name, activePolicy.id)} disabled={rulesLoading} title={t('policiesUi.driftAnalyzeTooltip')}>
                  <SlidersHorizontal className="h-3.5 w-3.5" />
                  {t('policiesUi.driftCheck')}
                </Button>
                <Button variant="ghost" size="icon-sm" onClick={() => handleOpenRules(activePolicy, true)} disabled={rulesLoading} title={t('policiesUi.refreshTooltip')} aria-label={t('policiesUi.refreshTooltip')}>
                  <RefreshCw className={`h-3.5 w-3.5 ${rulesLoading ? 'animate-spin' : ''}`} />
                </Button>
                {canEdit && <button
                  onClick={() => {
                    setCreateForm({ ...initialRuleFormData });
                    setCreateAccordions({ definition: true, criteria: true, action: true });
                    setIsCreatingRule(true);
                  }}
                  className="inline-flex h-8 items-center gap-1.5 rounded-md bg-primary px-3 text-sm font-medium text-primary-foreground transition hover:bg-primary-hover"
                  title={t('policiesUi.addRuleTooltip')}
                  aria-label={t('policiesUi.addRuleTooltip')}
                >
                  <Plus className="h-3.5 w-3.5" />
                  <span>{t('policiesUi.addRule')}</span>
                </button>}

                <div className="flex items-center gap-2">
                  <button
                    onClick={expandAllRules}
                    className="text-xs font-medium text-muted hover:text-primary transition underline underline-offset-2"
                  >
                    {t('policiesUi.expandAll')}
                  </button>
                  <span className="text-muted/30">|</span>
                  <button
                    onClick={collapseAllRules}
                    className="text-xs font-medium text-muted hover:text-primary transition underline underline-offset-2"
                  >
                    {t('policiesUi.collapseAll')}
                  </button>
                </div>
              </div>
            </div>

            {/* Rules list */}
            <div className="flex-1 overflow-auto p-6 space-y-3.5 bg-surface/40">
              {rulesLoading ? (
                <div role="status" className="py-20 text-center text-muted">
                  <RefreshCw className="h-7 w-7 animate-spin mx-auto mb-3 text-primary" />
                  <p className="text-sm font-semibold text-foreground">{t('policiesUi.rulesLoading')}</p>
                  <p className="text-xs text-muted mt-1">{t('policiesUi.rulesLoadingSub')}</p>
                </div>
              ) : filteredRules.length === 0 ? (
                <div className="py-16 text-center text-muted">
                  <AlertTriangle className="h-8 w-8 mx-auto mb-2 opacity-40 text-warning" />
                  <p className="text-sm font-semibold text-foreground">{t('policiesUi.noRulesTitle')}</p>
                  <p className="text-xs text-muted mt-1">
                    {ruleSearch || ruleTypeFilter !== 'ALL' || ruleSeverityFilter !== 'ALL'
                      ? t('policiesUi.noRulesFiltered')
                      : t('policiesUi.noRules')}
                  </p>
                </div>
              ) : (
                filteredRules.map((r, index) => {
                  const ruleKey = r.rule_id || index;
                  const isExpanded = !!expandedRules[ruleKey];
                  const isDragOver = dragOverRuleIndex === index;
                  const isDragging = draggedRuleIndex === index;

                  return (
                    <div
                      key={ruleKey}
                      draggable={!reordering && canEdit}
                      onDragStart={e => handleDragStart(e, index)}
                      onDragOver={e => handleDragOver(e, index)}
                      onDragEnd={handleDragEnd}
                      onDrop={e => handleDrop(e, index)}
                      className={`border-b transition ${
                        isDragOver ? 'border-primary bg-surface-2' : 'border-border'
                      } ${isDragging ? 'opacity-40 border-dashed' : 'opacity-100'}`}
                    >
                      {/* Rule Card Header */}
                      <div
                        onClick={() => toggleRuleExpand(ruleKey)}
                        className="group flex cursor-pointer select-none items-start justify-between gap-3 px-2 py-2.5 transition hover:bg-surface-2"
                      >
                        <div className="flex items-start gap-2.5 min-w-0">
                          {/* Drag Handle & Up/Down Arrows */}
                          {canEdit && <div className="flex items-center gap-1 shrink-0 pt-0.5" onClick={e => e.stopPropagation()}>
                            <div
                              className="p-1 rounded hover:bg-surface-2 cursor-grab active:cursor-grabbing text-muted/60 hover:text-foreground"
                              title={t('policiesUi.dragTooltip')}
                            >
                              <GripVertical className="h-4 w-4" />
                            </div>
                            <div className="flex flex-col gap-0.5">
                              <button
                                type="button"
                                disabled={index === 0 || reordering}
                                onClick={() => handleMoveRule(index, 'up')}
                                className="p-0.5 rounded text-muted hover:text-foreground hover:bg-surface disabled:opacity-20 disabled:hover:bg-transparent transition"
                                title={t('policiesUi.moveUp')}
                                aria-label={t('policiesUi.moveUp')}
                              >
                                <ChevronUp className="h-3 w-3" />
                              </button>
                              <button
                                type="button"
                                disabled={index === rules.length - 1 || reordering}
                                onClick={() => handleMoveRule(index, 'down')}
                                className="p-0.5 rounded text-muted hover:text-foreground hover:bg-surface disabled:opacity-20 disabled:hover:bg-transparent transition"
                                title={t('policiesUi.moveDown')}
                                aria-label={t('policiesUi.moveDown')}
                              >
                                <ChevronDown className="h-3 w-3" />
                              </button>
                            </div>
                          </div>}

                          <span
                            className="w-6 shrink-0 text-center text-sm font-medium tabular-nums text-muted"
                            title={t('policiesUi.order', { n: r.rule_order || index + 1 })}
                          >
                            {r.rule_order || index + 1}
                          </span>

                          <div className="min-w-0 flex-1">
                            <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
                              <h3 className="text-sm font-medium text-foreground break-words leading-snug">
                                {r.rule_description}
                              </h3>
                              {r.rule_type && (
                                <span className={`text-xs font-medium ${getRuleTypeBadge(r.rule_type)}`} title={r.rule_type}>
                                  {ruleTypeLabel(t, r.rule_type)}
                                </span>
                              )}
                              {r.severity && (
                                <span className={`text-xs font-medium ${getSeverityBadge(r.severity)}`} title={r.severity}>
                                  {severityLabel(t, r.severity)}
                                </span>
                              )}
                            </div>
                            {/* One-line readable summary: IF ... -> THEN ... and what happens on a match. When the card is open the body shows the same thing
                                    in detail, so the summary is hidden (no duplication). */}
                            {!isExpanded && <div className="mt-1 space-y-0.5 text-xs" data-testid="rule-summary">
                              <div className="flex min-w-0 items-center gap-2">
                                <span className="shrink-0 whitespace-nowrap text-xs text-muted font-medium">{t('policiesUi.rdWhen')}</span>
                                <span className="min-w-0 truncate text-muted" title={ruleConditionText(r, 99)}>{ruleConditionText(r, 2)}</span>
                              </div>
                              <div className="flex min-w-0 items-center gap-2">
                                <span className="shrink-0 whitespace-nowrap text-xs text-muted font-medium">{t('policiesUi.rdThen')}</span>
                                <span className="min-w-0 truncate text-muted" title={ruleActionText(r)}>{ruleActionText(r)}</span>
                              </div>
                            </div>}
                          </div>
                        </div>

                        {/* Right: continue-to-next-rule switch, edit, add action, delete, expand/collapse */}
                        <div className="flex items-center gap-2 shrink-0">
                          <div
                            className="flex items-center gap-1.5 select-none"
                            onClick={e => e.stopPropagation()}
                          >
                            <span className="text-xs font-medium text-muted hidden md:inline">
                              {t('policiesUi.rdContinueName')}
                            </span>
                            <InfoHint text={t('policiesUi.rdContinueToggleTitle')} side="top" />
                            <button
                              type="button"
                              role="switch"
                              aria-checked={!!r.continue_to_next_rule}
                              aria-label={t('policiesUi.rdContinueName')}
                              onClick={() => handleToggleContinue(r)}
                              disabled={!canEdit}
                              className={`relative inline-flex h-4 w-7 shrink-0 cursor-pointer disabled:cursor-not-allowed rounded-full border-2 border-transparent transition-colors duration-200 ease-in-out focus:outline-none focus-visible:ring-2 focus-visible:ring-primary ${
                                r.continue_to_next_rule ? 'bg-primary' : 'bg-surface-2 border-border'
                              }`}
                            >
                              <span
                                className={`pointer-events-none inline-block h-3 w-3 transform rounded-full bg-white ring-0 transition duration-200 ease-in-out ${
                                  r.continue_to_next_rule ? 'translate-x-3' : 'translate-x-0 bg-muted'
                                }`}
                              />
                            </button>
                            <span className={`w-9 text-xs font-semibold ${r.continue_to_next_rule ? 'text-success' : 'text-muted'}`}>
                              {r.continue_to_next_rule ? t('policiesUi.rdContinueYes') : t('policiesUi.rdContinueNo')}
                            </span>
                          </div>

                          {canEdit && <div className="flex items-center gap-1 opacity-60 transition-opacity focus-within:opacity-100 group-hover:opacity-100" onClick={e => e.stopPropagation()}>
                            <button
                              type="button"
                              onClick={() => openEditRule(r)}
                              className="inline-flex items-center gap-1 rounded px-2 py-1 text-xs text-muted transition hover:bg-surface hover:text-foreground"
                              title={t('policiesUi.editRuleTooltip')}
                              aria-label={t('policiesUi.editRuleTooltip')}
                            >
                              <Pencil className="h-3.5 w-3.5" />
                              <span className="hidden sm:inline">{t('policiesUi.edit')}</span>
                            </button>

                            <button
                              type="button"
                              onClick={() => {
                                setActionRule(r);
                                setNewActionName('ALERT ONLY');
                              }}
                              className="inline-flex items-center gap-1 rounded px-2 py-1 text-xs text-muted transition hover:bg-surface hover:text-foreground"
                              title={t('policiesUi.addActionTooltip')}
                              aria-label={t('policiesUi.addActionTooltip')}
                            >
                              <Plus className="h-3.5 w-3.5" />
                              <span className="hidden sm:inline">{t('policiesUi.action')}</span>
                            </button>

                            <button
                              type="button"
                              onClick={() => setDeletingRule(r)}
                              className="p-1 rounded text-muted hover:text-danger hover:bg-danger/10 transition"
                              title={t('policiesUi.deleteRuleTooltip')}
                              aria-label={t('policiesUi.deleteRuleTooltip')}
                            >
                              <Trash2 className="h-3.5 w-3.5" />
                            </button>
                          </div>}

                          <div className="h-4 w-px bg-border mx-0.5" />

                          <div className="p-1 rounded text-muted hover:text-foreground" aria-hidden="true">
                            {isExpanded ? <ChevronUp className="h-4 w-4" /> : <ChevronDown className="h-4 w-4" />}
                          </div>
                        </div>
                      </div>

                      {/* Rule body: IF (conditions) -> THEN (actions), below it NEXT (continue to next rule) */}
                      {isExpanded && (
                        <div className="ml-5 mb-2 border-l border-border pl-4 pb-2 pt-1" data-testid="rule-body">
                          <div className="grid grid-cols-1 gap-3 lg:grid-cols-[minmax(0,1.2fr)_auto_minmax(0,1fr)]">
                            <section className="border-t border-border pt-3" aria-label={t('policiesUi.rdWhen')}>
                              <div className="mb-2 flex items-center gap-2">
                                <span className="text-xs text-muted font-medium">{t('policiesUi.rdWhen')}</span>
                                <span className="text-xs font-semibold text-foreground">
                                  {!r.parameters?.length ? t('policiesUi.rdWhenAll') : r.parameters.length === 1 ? t('policiesUi.rdWhenTitleOne') : t('policiesUi.rdWhenTitle')}
                                </span>
                              </div>
                              {r.parameters && r.parameters.length > 0 && (
                                <ol className="space-y-0.5">
                                  {r.parameters.map((p, pIdx) => (
                                    <li key={pIdx}>
                                      {pIdx > 0 && (
                                        <div className="py-0.5 pl-1 text-xs font-medium text-muted">{t('policiesUi.rdAnd')}</div>
                                      )}
                                      <div className="flex flex-wrap items-center gap-x-2 gap-y-1 border-b border-border px-1 py-1.5 text-sm">
                                        <span className="font-medium text-foreground" title={t('policiesUi.rdOrigName', { name: p.parameter_name })}>
                                          {fieldLabel(t, p.parameter_name)}
                                        </span>
                                        <span className="text-muted" title={p.parameter_operator}>{opLabel(t, p.parameter_operator)}</span>
                                        <span className="font-mono text-xs text-foreground break-all">
                                          {p.parameter_value}
                                        </span>
                                        {p.group_id && p.group_id > 0 && isGroupOp(p.parameter_operator) ? (
                                          <a
                                            href={`/guardium?tab=groups&search=${encodeURIComponent(p.parameter_value.replace(/^-/, ''))}`}
                                            target="_blank"
                                            rel="noopener noreferrer"
                                            className="inline-flex items-center gap-1 rounded px-1 text-xs text-primary transition hover:underline"
                                            title={t('policiesUi.goToGroup')}
                                          >
                                            <Layers className="h-3 w-3" />
                                            <span>{t('policiesUi.rdGroupOpen', { id: p.group_id })}</span>
                                            <ExternalLink className="h-2.5 w-2.5 opacity-70" />
                                          </a>
                                        ) : null}
                                      </div>
                                    </li>
                                  ))}
                                </ol>
                              )}
                            </section>

                            <div className="hidden items-center justify-center lg:flex" aria-hidden="true">
                              <ArrowRight className="h-5 w-5 text-muted" />
                            </div>

                            <section className="border-t border-border pt-3" aria-label={t('policiesUi.rdThen')}>
                              <div className="mb-2 flex items-center gap-2">
                                <span className="text-xs text-muted font-medium">{t('policiesUi.rdThen')}</span>
                                <span className="text-xs font-semibold text-foreground">{r.actions?.length ? t('policiesUi.rdThenTitle') : t('policiesUi.noActions')}</span>
                              </div>
                              {r.actions && r.actions.length > 0 && (
                                <ol className="divide-y-0">
                                  {r.actions.map((a, aIdx) => (
                                    <li key={aIdx} className="flex items-start gap-2 border-b border-border px-1 py-2">
                                      <span className="mt-0.5 w-5 shrink-0 text-center text-sm font-medium tabular-nums text-warning">
                                        {a.order || aIdx + 1}
                                      </span>
                                      <div className="min-w-0 space-y-1">
                                        <div className="text-sm font-medium text-foreground">{actionLabel(t, a.action_name)}</div>
                                        <div className="flex flex-wrap items-center gap-1.5 text-xs text-muted">
                                          <span className={`font-mono text-xs font-medium ${getActionBadge(a.action_name)}`} title={t('policiesUi.rdOrigName', { name: a.action_name })}>
                                            {a.action_name}
                                          </span>
                                          {describeAction(a) && <span>{describeAction(a)}</span>}
                                        </div>
                                        {/* Not repeated when the template is already written in the description line. */}
                                        {(a.parameters || []).some(ap => !(describeAction(a) && ap.parameter_type === 'MSG_TMPLT')) && (
                                          <div className="flex flex-wrap gap-x-3 gap-y-0.5 text-xs text-muted">
                                            {(a.parameters || []).filter(ap => !(describeAction(a) && ap.parameter_type === 'MSG_TMPLT')).map((ap, apIdx) => (
                                              <span key={apIdx}>
                                                {ap.parameter_type === 'MSG_TMPLT' ? t('policiesUi.rdTemplate') : ap.parameter_name}:{' '}
                                                <span className="font-mono font-semibold text-foreground">{ap.parameter_value}</span>
                                              </span>
                                            ))}
                                          </div>
                                        )}
                                        {a.receivers && a.receivers.length > 0 && (
                                          <div className="flex flex-wrap items-center gap-1.5 text-xs text-muted">
                                            <span>{t('policiesUi.rdReceivers')}:</span>
                                            {a.receivers.map((ar, arIdx) => (
                                              <span key={arIdx} className="inline-flex items-center gap-1 font-mono text-foreground">
                                                {ar.parameter_type}: <strong>{ar.parameter_value}</strong>
                                              </span>
                                            ))}
                                          </div>
                                        )}
                                      </div>
                                    </li>
                                  ))}
                                </ol>
                              )}
                            </section>
                          </div>

                          <div
                            className="mt-3 flex flex-wrap items-center gap-2 border-t border-border pt-3 text-sm"
                            data-testid="rule-after"
                          >
                            <span className="text-xs font-medium text-muted">{t('policiesUi.rdAfter')}</span>
                            {r.continue_to_next_rule
                              ? <CornerDownRight className="h-3.5 w-3.5 text-success" aria-hidden="true" />
                              : <OctagonX className="h-3.5 w-3.5 text-muted" aria-hidden="true" />}
                            <span className="font-semibold text-foreground">
                              {t('policiesUi.rdContinueName')}: {r.continue_to_next_rule ? t('policiesUi.rdContinueYes') : t('policiesUi.rdContinueNo')}
                            </span>
                            <InfoHint text={r.continue_to_next_rule ? t('policiesUi.rdContinueOnLong') : t('policiesUi.rdContinueOffLong')} side="top" />
                          </div>
                        </div>
                      )}
                    </div>
                  );
                })
              )}
            </div>

          </div>
        </Modal>
      )}

      {/* Edit Rule Modal - Guardium Native 3-Accordion Style */}
      {editingRule && (
        <Modal open onClose={() => { if (!savingRule) setEditingRule(null); }} size="lg" bodyClassName="p-0" testId="policy-edit-rule" title={<>{t('policiesUi.editRuleTitle')} <span className="font-normal">{editingRule.rule_description}</span></>} subtitle={t('policiesUi.editRuleSub', { name: activePolicy?.policy_name ?? '' })} dismissible={!savingRule}>
          <div className="flex min-h-0 flex-col">
            {/* Modal Body - 3 Accordion Sections */}
            <div className="p-6 space-y-4 overflow-y-auto flex-1">

              {/* Accordion 1: Rule definition */}
              <div className="border-b border-border">
                <div
                  onClick={() => setEditAccordions(prev => ({ ...prev, definition: !prev.definition }))}
                  className="px-1 py-3 hover:bg-surface-2/40 flex items-center justify-between cursor-pointer select-none transition"
                >
                  <div className="flex items-center gap-2.5">
                    <div className="w-5 shrink-0 text-center text-sm font-medium tabular-nums text-muted">
                      <Check className="h-3 w-3" />
                    </div>
                    <div>
                      <h4 className="text-xs font-bold text-foreground">{t('policiesUi.accDefinition')}</h4>
                      <p className="text-xs text-muted">{t('policiesUi.accDefinitionDesc')}</p>
                    </div>
                  </div>
                  <button
                    type="button"
                    className="text-xs font-semibold text-primary hover:underline flex items-center gap-1"
                  >
                    <span>{editAccordions.definition ? t('policiesUi.collapse') : t('policiesUi.expand')}</span>
                    {editAccordions.definition ? <ChevronUp className="h-3.5 w-3.5" /> : <ChevronDown className="h-3.5 w-3.5" />}
                  </button>
                </div>

                {editAccordions.definition && (
                  <div className="px-1 pb-4 pt-1 space-y-3.5">
                    <div className="grid grid-cols-1 md:grid-cols-2 gap-3.5">
                      <div>
                        <label className="block text-xs font-semibold text-foreground mb-1">
                          {t('policiesUi.ruleType')} <span className="text-danger">*</span>
                        </label>
                        <select
                          value={editForm.rule_type}
                          onChange={e => setEditForm(prev => ({ ...prev, rule_type: e.target.value }))}
                          className="w-full bg-surface-2 border border-border rounded-lg px-3 py-2 text-xs text-foreground focus:outline-none focus:border-primary"
                        >
                          <option value="Access">{t('policiesUi.ruleTypeAccess')}</option>
                          <option value="Exception">{t('policiesUi.ruleTypeException')}</option>
                          <option value="Extrusion">{t('policiesUi.ruleTypeExtrusion')}</option>
                        </select>
                      </div>

                      <div>
                        <label className="block text-xs font-semibold text-foreground mb-1">
                          {t('policiesUi.severity')}
                        </label>
                        <select
                          value={editForm.severity}
                          onChange={e => setEditForm(prev => ({ ...prev, severity: e.target.value }))}
                          className="w-full bg-surface-2 border border-border rounded-lg px-3 py-2 text-xs text-foreground focus:outline-none focus:border-primary font-semibold"
                        >
                          <option value="INFO">{t('policiesUi.sevInfo')}</option>
                          <option value="LOW">{t('policiesUi.sevLow')}</option>
                          <option value="MED">{t('policiesUi.sevMed')}</option>
                          <option value="HIGH">{t('policiesUi.sevHigh')}</option>
                          <option value="CRITICAL">{t('policiesUi.sevCritical')}</option>
                        </select>
                      </div>
                    </div>

                    <div>
                      <label className="block text-xs font-semibold text-foreground mb-1">
                        {t('policiesUi.ruleName')} <span className="text-danger">*</span>
                      </label>
                      <input
                        type="text"
                        value={editForm.new_desc}
                        onChange={e => setEditForm(prev => ({ ...prev, new_desc: e.target.value }))}
                        className="w-full bg-surface-2 border border-border rounded-lg px-3 py-2 text-xs text-foreground focus:outline-none focus:border-primary font-medium"
                        placeholder={t('policiesUi.ruleNamePlaceholder')}
                      />
                    </div>

                    <div className="pt-2 border-t border-border/40 flex items-center justify-between">
                      <div>
                        <span className="text-xs font-semibold text-foreground block">{t('policiesUi.continueNextRule')}</span>
                        <span className="text-xs text-muted">{t('policiesUi.continueNextRuleDesc')}</span>
                      </div>
                      <button
                        type="button"
                        onClick={() => setEditForm(prev => ({ ...prev, continue_to_next: !prev.continue_to_next }))}
                        className={`relative inline-flex h-6 w-11 shrink-0 cursor-pointer rounded-full border-2 border-transparent transition-colors duration-200 ease-in-out focus:outline-none ${
                          editForm.continue_to_next ? 'bg-primary' : 'bg-surface-2 border-border'
                        }`}
                      >
                        <span
                          className={`pointer-events-none inline-block h-5 w-5 transform rounded-full bg-white ring-0 transition duration-200 ease-in-out ${
                            editForm.continue_to_next ? 'translate-x-5' : 'translate-x-0 bg-muted'
                          }`}
                        />
                      </button>
                    </div>
                  </div>
                )}
              </div>

              {/* Accordion 2: Rule criteria */}
              <div className="border-b border-border">
                <div
                  onClick={() => setEditAccordions(prev => ({ ...prev, criteria: !prev.criteria }))}
                  className="px-1 py-3 hover:bg-surface-2/40 flex items-center justify-between cursor-pointer select-none transition"
                >
                  <div className="flex items-center gap-2.5">
                    <div className="w-5 shrink-0 text-center text-sm font-medium tabular-nums text-muted">
                      <Check className="h-3 w-3" />
                    </div>
                    <div>
                      <h4 className="text-xs font-bold text-foreground">{t('policiesUi.accCriteria')}</h4>
                      <p className="text-xs text-muted">{t('policiesUi.accCriteriaDesc')}</p>
                    </div>
                  </div>
                  <button
                    type="button"
                    className="text-xs font-semibold text-primary hover:underline flex items-center gap-1"
                  >
                    <span>{editAccordions.criteria ? t('policiesUi.collapse') : t('policiesUi.expand')}</span>
                    {editAccordions.criteria ? <ChevronUp className="h-3.5 w-3.5" /> : <ChevronDown className="h-3.5 w-3.5" />}
                  </button>
                </div>

                {editAccordions.criteria && (
                  <div className="px-1 pb-4 pt-1 space-y-6">
                    <CriteriaCategorySection
                      category="Session"
                      rows={editForm.sessionCriteria}
                      onChangeRows={newRows => setEditForm(prev => ({ ...prev, sessionCriteria: newRows }))}
                      availableGroups={availableGroups}
                    />
                    <CriteriaCategorySection
                      category="SQL"
                      rows={editForm.sqlCriteria}
                      onChangeRows={newRows => setEditForm(prev => ({ ...prev, sqlCriteria: newRows }))}
                      availableGroups={availableGroups}
                    />
                    <CriteriaCategorySection
                      category="Others"
                      rows={editForm.otherCriteria}
                      onChangeRows={newRows => setEditForm(prev => ({ ...prev, otherCriteria: newRows }))}
                      availableGroups={availableGroups}
                    />
                  </div>
                )}
              </div>

              {/* Accordion 3: Rule action */}
              <div className="border-b border-border">
                <div
                  onClick={() => setEditAccordions(prev => ({ ...prev, action: !prev.action }))}
                  className="px-1 py-3 hover:bg-surface-2/40 flex items-center justify-between cursor-pointer select-none transition"
                >
                  <div className="flex items-center gap-2.5">
                    <div className="w-5 shrink-0 text-center text-sm font-medium tabular-nums text-muted">
                      <Check className="h-3 w-3" />
                    </div>
                    <div>
                      <h4 className="text-xs font-bold text-foreground">{t('policiesUi.accAction')}</h4>
                      <p className="text-xs text-muted">{t('policiesUi.accActionDesc')}</p>
                    </div>
                  </div>
                  <button
                    type="button"
                    className="text-xs font-semibold text-primary hover:underline flex items-center gap-1"
                  >
                    <span>{editAccordions.action ? t('policiesUi.collapse') : t('policiesUi.expand')}</span>
                    {editAccordions.action ? <ChevronUp className="h-3.5 w-3.5" /> : <ChevronDown className="h-3.5 w-3.5" />}
                  </button>
                </div>

                {editAccordions.action && (
                  <div className="px-1 pb-4 pt-1 space-y-3.5">
                    <div>
                      <label className="block text-xs font-semibold text-foreground mb-1">
                        {t('policiesUi.actionName')} <span className="text-danger">*</span>
                      </label>
                      <select
                        value={editForm.action_name}
                        onChange={e => setEditForm(prev => ({ ...prev, action_name: e.target.value }))}
                        className="w-full bg-surface-2 border border-border rounded-lg px-3 py-2 text-xs font-mono font-bold text-foreground focus:outline-none focus:border-primary"
                      >
                        {POLICY_ACTIONS.map((a) => <option key={a.value} value={a.value}>{t(a.labelKey)}</option>)}
                      </select>
                    </div>

                    {editingRule.actions && editingRule.actions.length > 0 && (
                      <div className="p-3 rounded-lg bg-surface-2/30 border border-border/50">
                        <span className="text-xs font-semibold text-muted mb-2 flex items-center gap-1">
                          {t('policiesUi.existingActions', { n: editingRule.actions.length })}
                          <InfoHint text={t('policiesUi.actionRebuildNote')} guide="integrations/guardium/" testId="policy-action-rebuild-hint" />
                        </span>
                        <div className="space-y-1.5">
                          {editingRule.actions.map((act, aIdx) => (
                            <div
                              key={aIdx}
                              className="flex items-center gap-2 flex-wrap p-2 rounded-md bg-surface/70 border border-border/50"
                            >
                              <span
                                className={`text-xs font-mono font-medium ${getActionBadge(act.action_name)}`}
                              >
                                #{act.order || aIdx + 1} {act.action_name}
                              </span>
                              {describeAction(act) ? (
                                <span className="text-xs text-muted font-medium">{describeAction(act)}</span>
                              ) : (
                                <span className="text-xs text-muted/70 italic">{t('policiesUi.actionNotEditable')}</span>
                              )}
                              <span className="flex-1" />
                              {isActionEditable(act) && (
                                <button
                                  type="button"
                                  onClick={() => openEditAction(editingRule, act)}
                                  className="flex items-center gap-1 rounded-md border border-border-strong px-2 py-1 text-xs font-medium text-foreground transition hover:bg-surface-2"
                                  title={t('policiesUi.editActionMetaTooltip')}
                                  aria-label={t('policiesUi.editActionMetaTooltip')}
                                >
                                  <Pencil className="h-3 w-3" />
                                  {t('policiesUi.edit')}
                                </button>
                              )}
                              <button
                                type="button"
                                onClick={() => setActionDeleteTarget({ rule: editingRule, action: act })}
                                className="flex items-center gap-1 rounded-md border border-border-strong px-2 py-1 text-xs font-medium text-danger transition hover:bg-danger/10"
                                title={t('policiesUi.deleteActionTooltip')}
                                aria-label={t('policiesUi.deleteActionTooltip')}
                              >
                                <Trash2 className="h-3 w-3" />
                                {t('policiesUi.delete')}
                              </button>
                            </div>
                          ))}
                        </div>
                      </div>
                    )}
                  </div>
                )}
              </div>

            </div>

            {/* Modal Footer */}
            <div className="px-6 py-3 border-t border-border flex items-center justify-end gap-2">
              <button
                onClick={() => setEditingRule(null)}
                disabled={savingRule}
                className="px-4 py-2 rounded-lg text-xs font-semibold bg-surface-2 hover:bg-surface-2/80 text-foreground border border-border transition"
              >
                {t('policiesUi.cancel')}
              </button>
              <button
                onClick={submitEditRule}
                disabled={savingRule || !editForm.new_desc.trim()}
                className="flex items-center gap-1.5 px-5 py-2 rounded-lg text-xs font-semibold bg-primary hover:brightness-110 disabled:opacity-50 text-primary-foreground transition"
              >
                {savingRule ? <CubeLoader className="h-3.5 w-3.5 animate-spin" /> : <Check className="h-3.5 w-3.5" />}
                <span>{savingRule ? t('policiesUi.savingToGuardium') : t('policiesUi.saveChanges')}</span>
              </button>
            </div>
          </div>
        </Modal>
      )}

      {/* Create Rule Modal - Guardium Native 3-Accordion Style */}
      {isCreatingRule && (
        <Modal open onClose={() => setIsCreatingRule(false)} size="lg" bodyClassName="p-0" testId="policy-add-rule" title={t('policiesUi.addRuleTitle')} subtitle={t('policiesUi.addRuleSub', { name: activePolicy?.policy_name ?? '' })} dismissible={!creatingRule}>
          <div className="flex min-h-0 flex-col">
            {/* Modal Body - 3 Accordion Sections */}
            <div className="p-6 space-y-4 overflow-y-auto flex-1">

              {/* Accordion 1: Rule definition */}
              <div className="border-b border-border">
                <div
                  onClick={() => setCreateAccordions(prev => ({ ...prev, definition: !prev.definition }))}
                  className="px-1 py-3 hover:bg-surface-2/40 flex items-center justify-between cursor-pointer select-none transition"
                >
                  <div className="flex items-center gap-2.5">
                    <div className="w-5 shrink-0 text-center text-sm font-medium tabular-nums text-muted">
                      <Check className="h-3 w-3" />
                    </div>
                    <div>
                      <h4 className="text-xs font-bold text-foreground">{t('policiesUi.accDefinition')}</h4>
                      <p className="text-xs text-muted">{t('policiesUi.accDefinitionDesc')}</p>
                    </div>
                  </div>
                  <button
                    type="button"
                    className="text-xs font-semibold text-primary hover:underline flex items-center gap-1"
                  >
                    <span>{createAccordions.definition ? t('policiesUi.collapse') : t('policiesUi.expand')}</span>
                    {createAccordions.definition ? <ChevronUp className="h-3.5 w-3.5" /> : <ChevronDown className="h-3.5 w-3.5" />}
                  </button>
                </div>

                {createAccordions.definition && (
                  <div className="px-1 pb-4 pt-1 space-y-3.5">
                    <div className="grid grid-cols-1 md:grid-cols-2 gap-3.5">
                      <div>
                        <label className="block text-xs font-semibold text-foreground mb-1">
                          {t('policiesUi.ruleType')} <span className="text-danger">*</span>
                        </label>
                        <select
                          value={createForm.rule_type}
                          onChange={e => setCreateForm(prev => ({ ...prev, rule_type: e.target.value }))}
                          className="w-full bg-surface-2 border border-border rounded-lg px-3 py-2 text-xs text-foreground focus:outline-none focus:border-primary"
                        >
                          <option value="Access">{t('policiesUi.ruleTypeAccess')}</option>
                          <option value="Exception">{t('policiesUi.ruleTypeException')}</option>
                          <option value="Extrusion">{t('policiesUi.ruleTypeExtrusion')}</option>
                        </select>
                      </div>

                      <div>
                        <label className="block text-xs font-semibold text-foreground mb-1">
                          {t('policiesUi.severity')}
                        </label>
                        <select
                          value={createForm.severity}
                          onChange={e => setCreateForm(prev => ({ ...prev, severity: e.target.value }))}
                          className="w-full bg-surface-2 border border-border rounded-lg px-3 py-2 text-xs text-foreground focus:outline-none focus:border-primary font-semibold"
                        >
                          <option value="INFO">{t('policiesUi.sevInfo')}</option>
                          <option value="LOW">{t('policiesUi.sevLow')}</option>
                          <option value="MED">{t('policiesUi.sevMed')}</option>
                          <option value="HIGH">{t('policiesUi.sevHigh')}</option>
                          <option value="CRITICAL">{t('policiesUi.sevCritical')}</option>
                        </select>
                      </div>
                    </div>

                    <div>
                      <label className="block text-xs font-semibold text-foreground mb-1">
                        {t('policiesUi.ruleName')} <span className="text-danger">*</span>
                      </label>
                      <input
                        type="text"
                        value={createForm.rule_desc}
                        onChange={e => setCreateForm(prev => ({ ...prev, rule_desc: e.target.value }))}
                        className="w-full bg-surface-2 border border-border rounded-lg px-3 py-2 text-xs text-foreground focus:outline-none focus:border-primary font-medium"
                        placeholder={t('policiesUi.ruleNameExample')}
                      />
                    </div>

                    <div className="pt-2 border-t border-border/40 flex items-center justify-between">
                      <div>
                        <span className="text-xs font-semibold text-foreground block">{t('policiesUi.continueNextRule')}</span>
                        <span className="text-xs text-muted">{t('policiesUi.continueNextRuleDesc')}</span>
                      </div>
                      <button
                        type="button"
                        onClick={() => setCreateForm(prev => ({ ...prev, continue_to_next: !prev.continue_to_next }))}
                        className={`relative inline-flex h-6 w-11 shrink-0 cursor-pointer rounded-full border-2 border-transparent transition-colors duration-200 ease-in-out focus:outline-none ${
                          createForm.continue_to_next ? 'bg-primary' : 'bg-surface-2 border-border'
                        }`}
                      >
                        <span
                          className={`pointer-events-none inline-block h-5 w-5 transform rounded-full bg-white ring-0 transition duration-200 ease-in-out ${
                            createForm.continue_to_next ? 'translate-x-5' : 'translate-x-0 bg-muted'
                          }`}
                        />
                      </button>
                    </div>
                  </div>
                )}
              </div>

              {/* Accordion 2: Rule criteria */}
              <div className="border-b border-border">
                <div
                  onClick={() => setCreateAccordions(prev => ({ ...prev, criteria: !prev.criteria }))}
                  className="px-1 py-3 hover:bg-surface-2/40 flex items-center justify-between cursor-pointer select-none transition"
                >
                  <div className="flex items-center gap-2.5">
                    <div className="w-5 shrink-0 text-center text-sm font-medium tabular-nums text-muted">
                      <Check className="h-3 w-3" />
                    </div>
                    <div>
                      <h4 className="text-xs font-bold text-foreground">{t('policiesUi.accCriteria')}</h4>
                      <p className="text-xs text-muted">{t('policiesUi.accCriteriaDesc')}</p>
                    </div>
                  </div>
                  <button
                    type="button"
                    className="text-xs font-semibold text-primary hover:underline flex items-center gap-1"
                  >
                    <span>{createAccordions.criteria ? t('policiesUi.collapse') : t('policiesUi.expand')}</span>
                    {createAccordions.criteria ? <ChevronUp className="h-3.5 w-3.5" /> : <ChevronDown className="h-3.5 w-3.5" />}
                  </button>
                </div>

                {createAccordions.criteria && (
                  <div className="px-1 pb-4 pt-1 space-y-6">
                    <CriteriaCategorySection
                      category="Session"
                      rows={createForm.sessionCriteria}
                      onChangeRows={newRows => setCreateForm(prev => ({ ...prev, sessionCriteria: newRows }))}
                      availableGroups={availableGroups}
                    />
                    <CriteriaCategorySection
                      category="SQL"
                      rows={createForm.sqlCriteria}
                      onChangeRows={newRows => setCreateForm(prev => ({ ...prev, sqlCriteria: newRows }))}
                      availableGroups={availableGroups}
                    />
                    <CriteriaCategorySection
                      category="Others"
                      rows={createForm.otherCriteria}
                      onChangeRows={newRows => setCreateForm(prev => ({ ...prev, otherCriteria: newRows }))}
                      availableGroups={availableGroups}
                    />
                  </div>
                )}
              </div>

              {/* Accordion 3: Rule action */}
              <div className="border-b border-border">
                <div
                  onClick={() => setCreateAccordions(prev => ({ ...prev, action: !prev.action }))}
                  className="px-1 py-3 hover:bg-surface-2/40 flex items-center justify-between cursor-pointer select-none transition"
                >
                  <div className="flex items-center gap-2.5">
                    <div className="w-5 shrink-0 text-center text-sm font-medium tabular-nums text-muted">
                      <Check className="h-3 w-3" />
                    </div>
                    <div>
                      <h4 className="text-xs font-bold text-foreground">{t('policiesUi.accAction')}</h4>
                      <p className="text-xs text-muted">{t('policiesUi.accActionDesc')}</p>
                    </div>
                  </div>
                  <button
                    type="button"
                    className="text-xs font-semibold text-primary hover:underline flex items-center gap-1"
                  >
                    <span>{createAccordions.action ? t('policiesUi.collapse') : t('policiesUi.expand')}</span>
                    {createAccordions.action ? <ChevronUp className="h-3.5 w-3.5" /> : <ChevronDown className="h-3.5 w-3.5" />}
                  </button>
                </div>

                {createAccordions.action && (
                  <div className="px-1 pb-4 pt-1 space-y-3.5">
                    <div>
                      <label className="block text-xs font-semibold text-foreground mb-1">
                        {t('policiesUi.actionName')} <span className="text-danger">*</span>
                      </label>
                      <select
                        value={createForm.action_name}
                        onChange={e => setCreateForm(prev => ({ ...prev, action_name: e.target.value }))}
                        className="w-full bg-surface-2 border border-border rounded-lg px-3 py-2 text-xs font-mono font-bold text-foreground focus:outline-none focus:border-primary"
                      >
                        {POLICY_ACTIONS.map((a) => <option key={a.value} value={a.value}>{t(a.labelKey)}</option>)}
                      </select>
                    </div>
                  </div>
                )}
              </div>

            </div>

            {/* Modal Footer */}
            <div className="px-6 py-3 border-t border-border flex items-center justify-end gap-2">
              <button
                onClick={() => setIsCreatingRule(false)}
                disabled={creatingRule}
                className="px-4 py-2 rounded-lg text-xs font-semibold bg-surface-2 hover:bg-surface-2/80 text-foreground border border-border transition"
              >
                {t('policiesUi.cancel')}
              </button>
              <button
                onClick={submitCreateRule}
                disabled={creatingRule || !createForm.rule_desc.trim()}
                className="inline-flex h-8 items-center gap-1.5 rounded-md bg-primary px-4 text-sm font-medium text-primary-foreground transition hover:bg-primary-hover disabled:opacity-50"
              >
                {creatingRule ? <CubeLoader className="h-3.5 w-3.5 animate-spin" /> : <Plus className="h-3.5 w-3.5" />}
                <span>{creatingRule ? t('policiesUi.creatingInGuardium') : t('policiesUi.createRule')}</span>
              </button>
            </div>
          </div>
        </Modal>
      )}

      {/* Add Action Modal */}
      {actionRule && (
        <Modal open onClose={closeActionModal} size="md" bodyClassName="p-0" testId="policy-action-dialog" title={actionEditTarget ? t('policiesUi.editActionTitle') : t('policiesUi.addActionTitle')} subtitle={<span className="font-mono">{actionRule.rule_description}</span>} dismissible={!addingAction}>
          <div className="flex min-h-0 flex-col">
            {/* Body */}
            <div className="p-6 space-y-4">
              <div>
                <label className="block text-xs font-semibold text-foreground mb-1.5">
                  {actionEditTarget ? t('policiesUi.actionTypeEdit') : t('policiesUi.actionTypeAdd')}
                </label>
                <select
                  value={newActionName}
                  onChange={e => setNewActionName(e.target.value)}
                  disabled={!!actionEditTarget}
                  className="w-full bg-surface-2 border border-border rounded-md px-3 py-2 text-xs text-foreground focus:outline-none focus:border-primary font-mono disabled:opacity-70 disabled:cursor-not-allowed"
                >
                  {POLICY_ACTIONS.map((a) => <option key={a.value} value={a.value}>{t(a.labelKey)}</option>)}
                </select>
                {actionEditTarget && (
                  <p data-keep-visible className="text-xs text-muted mt-2">{t('policiesUi.actionTypeLockedNote')}</p>
                )}
                {!actionEditTarget && newActionName.toUpperCase().startsWith('ALERT') && (
                  actionRule.actions?.some(a => a.action_name?.toUpperCase().startsWith('ALERT')) ? (
                    <p data-keep-visible className="text-xs text-warning mt-1.5 font-medium">
                      {t('policiesUi.alertExistsWarn')}
                    </p>
                  ) : (
                    <p className="text-xs text-success/90 mt-1.5">
                      {t('policiesUi.alertOk')}
                    </p>
                  )
                )}
              </div>

              {newActionName.startsWith('ALERT') && (
                <>
                  <div>
                    <label className="mb-1.5 flex items-center gap-1 text-xs font-semibold text-foreground">
                      {t('policiesUi.messageTemplate')}
                      <InfoHint text={t('policiesUi.tmplLeefHint')} side="top" testId="policy-template-hint" />
                    </label>
                    <select
                      value={newActionTemplate}
                      onChange={e => setNewActionTemplate(e.target.value)}
                      className="w-full bg-surface-2 border border-border rounded-md px-3 py-2 text-xs text-foreground focus:outline-none focus:border-primary font-mono"
                    >
                      <option value="LEEF">{t('policiesUi.tmplLeef')}</option>
                      <option value="Default">{t('i18nExtra.policies.defaultOption')}</option>
                    </select>
                  </div>
                  <div>
                    <label className="block text-xs font-semibold text-foreground mb-1.5">
                      {t('policiesUi.notificationType')}
                    </label>
                    <select
                      value={newActionNotifType}
                      onChange={e => setNewActionNotifType(e.target.value)}
                      className="w-full bg-surface-2 border border-border rounded-md px-3 py-2 text-xs text-foreground focus:outline-none focus:border-primary font-mono"
                    >
                      <option value="MAIL">{t('policiesUi.notifMail')}</option>
                      <option value="SYSLOG">SYSLOG</option>
                      <option value="SNMP">SNMP</option>
                    </select>
                  </div>
                  {newActionNotifType === 'MAIL' && (
                    <div>
                      <label className="mb-1.5 flex items-center gap-1 text-xs font-semibold text-foreground">
                        {t('policiesUi.alertUser')}
                        <InfoHint text={t('policiesUi.alertUserHint')} side="top" testId="policy-alert-user-hint" />
                      </label>
                      <input
                        type="text"
                        value={newActionAlertUser}
                        onChange={e => setNewActionAlertUser(e.target.value)}
                        placeholder={DEFAULT_ALERT_USER}
                        className="w-full bg-surface-2 border border-border rounded-md px-3 py-2 text-xs text-foreground focus:outline-none focus:border-primary font-mono"
                      />
                    </div>
                  )}
                </>
              )}
            </div>

            {/* Footer */}
            <div className="px-6 py-3 border-t border-border flex items-center justify-end gap-2">
              <button
                onClick={closeActionModal}
                disabled={addingAction}
                className="px-3.5 py-1.5 rounded-md text-xs font-semibold bg-surface-2 hover:bg-surface-2/80 text-foreground border border-border transition"
              >
                {t('policiesUi.cancel')}
              </button>
              {actionEditTarget ? (
                <button
                  onClick={submitEditAction}
                  disabled={addingAction}
                  className="flex items-center gap-1.5 px-4 py-1.5 rounded-md text-xs font-semibold bg-info hover:bg-info disabled:opacity-50 text-info-foreground transition"
                >
                  {addingAction ? <CubeLoader className="h-3.5 w-3.5 animate-spin" /> : <Check className="h-3.5 w-3.5" />}
                  <span>{addingAction ? t('policiesUi.saving') : t('policiesUi.saveChanges')}</span>
                </button>
              ) : (
                <button
                  onClick={submitAddAction}
                  disabled={addingAction}
                  className="inline-flex h-8 items-center gap-1.5 rounded-md bg-primary px-4 text-sm font-medium text-primary-foreground transition hover:bg-primary-hover disabled:opacity-50"
                >
                  {addingAction ? <CubeLoader className="h-3.5 w-3.5 animate-spin" /> : <Plus className="h-3.5 w-3.5" />}
                  <span>{addingAction ? t('policiesUi.adding') : t('policiesUi.addActionBtn')}</span>
                </button>
              )}
            </div>
          </div>
        </Modal>
      )}

      {/* Delete Action Confirmation Modal */}
      {actionDeleteTarget && (
        <Modal open onClose={() => { if (!deletingAction) setActionDeleteTarget(null); }} size="md" bodyClassName="p-0" testId="policy-delete-action" title={t('policiesUi.deleteActionTitle')} subtitle={t('policiesUi.deleteActionSub')} dismissible={!deletingAction}>
          <div className="flex min-h-0 flex-col">
            {/* Body */}
            <div className="p-6 space-y-3">
              <p className="text-xs text-foreground leading-relaxed">
                <strong className="font-semibold text-danger">&quot;{actionDeleteTarget.action.action_name}&quot;</strong>{' '}
                {t('policiesUi.deleteActionMid')}
                <strong className="font-semibold"> &quot;{actionDeleteTarget.rule.rule_description}&quot;</strong>{' '}
                {t('policiesUi.deleteActionTail')}
              </p>
              {describeAction(actionDeleteTarget.action) && (
                <p className="text-xs text-muted font-mono">{describeAction(actionDeleteTarget.action)}</p>
              )}
              <p data-keep-visible className="text-xs text-muted">
                {t('policiesUi.deleteActionNote')}
              </p>
            </div>

            {/* Footer */}
            <div className="px-6 py-3 border-t border-border flex items-center justify-end gap-2">
              <button
                onClick={() => setActionDeleteTarget(null)}
                disabled={deletingAction}
                className="px-3.5 py-1.5 rounded-md text-xs font-semibold bg-surface-2 hover:bg-surface-2/80 text-foreground border border-border transition"
              >
                {t('policiesUi.dismiss')}
              </button>
              <button
                onClick={submitDeleteAction}
                disabled={deletingAction}
                className="flex items-center gap-1.5 px-4 py-1.5 rounded-md text-xs font-semibold bg-danger hover:bg-danger disabled:opacity-50 text-danger-foreground transition"
              >
                {deletingAction ? <CubeLoader className="h-3.5 w-3.5 animate-spin" /> : <Trash2 className="h-3.5 w-3.5" />}
                <span>{deletingAction ? t('policiesUi.deleting') : t('policiesUi.confirmDeleteAction')}</span>
              </button>
            </div>
          </div>
        </Modal>
      )}

      {/* Delete Rule Confirmation Modal */}
      {deletingRule && (
        <Modal open onClose={() => { if (!deleting) setDeletingRule(null); }} size="md" bodyClassName="p-0" testId="policy-delete-rule" title={t('policiesUi.deleteRuleTitle')} subtitle={t('policiesUi.irreversible')} dismissible={!deleting}>
          <div className="flex min-h-0 flex-col">
            {/* Body */}
            <div className="p-6 space-y-3">
              <p className="text-xs text-foreground leading-relaxed">
                <strong className="font-semibold text-danger">"{deletingRule.rule_description}"</strong> {t('policiesUi.deleteRuleTail')}
              </p>
              <p data-keep-visible className="text-xs text-muted">
                {t('policiesUi.deleteRuleNote')}
              </p>
            </div>

            {/* Footer */}
            <div className="px-6 py-3 border-t border-border flex items-center justify-end gap-2">
              <button
                onClick={() => setDeletingRule(null)}
                disabled={deleting}
                className="px-3.5 py-1.5 rounded-md text-xs font-semibold bg-surface-2 hover:bg-surface-2/80 text-foreground border border-border transition"
              >
                {t('policiesUi.dismiss')}
              </button>
              <button
                onClick={submitDeleteRule}
                disabled={deleting}
                className="flex items-center gap-1.5 px-4 py-1.5 rounded-md text-xs font-semibold bg-danger hover:bg-danger disabled:opacity-50 text-danger-foreground transition"
              >
                {deleting ? <CubeLoader className="h-3.5 w-3.5 animate-spin" /> : <Trash2 className="h-3.5 w-3.5" />}
                <span>{deleting ? t('policiesUi.deleting') : t('policiesUi.confirmDeleteRule')}</span>
              </button>
            </div>
          </div>
        </Modal>
      )}








      {/* Policy Drift & Resolution Modal */}
      {driftPolicyName && (
        <DriftResolutionModal
          open={driftModalOpen}
          onClose={() => {
            setDriftModalOpen(false);
            setDriftPolicyName('');
            setDriftPolicyId(undefined);
          }}
          entityName={driftPolicyName}
          entityId={driftPolicyId}
          driftData={driftData}
          loading={driftLoading}
          onResolve={handleResolvePolicyDrift}
          onShowDetails={() => {
            setDiffTarget({ id: driftPolicyName, name: driftPolicyName });
            setDriftModalOpen(false);
            setDiffModalOpen(true);
          }}
        />
      )}

      {/* Policy Revision & Snapshot Modal */}
      {revTarget && (
        <RevisionHistoryModal
          isOpen={revModalOpen}
          onClose={() => {
            setRevModalOpen(false);
            setRevTarget(null);
          }}
          targetType="policy"
          targetID={revTarget.id}
          title={revTarget.name}
          onRollbackSuccess={fetchPolicies}
        />
      )}

      {/* Policy Detailed Diff Modal */}
      {diffTarget && (
        <DetailedDiffModal
          isOpen={diffModalOpen}
          onClose={() => {
            setDiffModalOpen(false);
            setDiffTarget(null);
          }}
          targetType="policy"
          targetID={diffTarget.id}
          title={diffTarget.name}
        />
      )}
      {confirmEl}
    </div>
  );
}
