// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Navigation model: the sidebar and the tabs of "hub" pages are derived from a single data source.
//
// Hierarchy: group (parent) -> page (child) -> tab (grandchild). Similar features are gathered as tabs in one page; only the page level is shown
// in the sidebar. The visibility of each node depends on capability, role and run mode (live/archive) rules; the sidebar,
// the hub page and route protection use the same rules.

import {
  BadgeCheck, BellRing, GitCompareArrows, DatabaseBackup, DatabaseZap, FileText, Fingerprint, Gauge, KeyRound, LayoutDashboard, Radar, Radio, Server,
  Layers, MessagesSquare, Settings2, ShieldAlert, ShieldCheck, Ticket, UserCog, Waypoints, Workflow, type LucideIcon,
} from 'lucide-react';
import { DecisionIcon } from '@/components/icons/DecisionIcon';
import { capabilityRuleAllows, type CapabilityID, type CapabilityRule } from './capabilities';

/** Conditions that determine a node's visibility. */
interface Gate {
  /** Visible if any of the given capabilities is enabled. */
  capability?: CapabilityRule;
  /** All of these must also be enabled (an "all" condition in addition to the "any" rule; e.g. cluster tab: disaster recovery + HA cluster). */
  requires?: readonly CapabilityID[];
  /** Visible only to these roles; if not given, every role except the account manager (access_manager) sees it. */
  roles?: readonly string[];
  /** A Guardium live/archive integration must be configured ('guardium': either one is enough). */
  needs?: 'live' | 'archive' | 'guardium';
}

export interface AccessContext {
  hasCapability: (id: CapabilityID) => boolean;
  hasGuardiumLive: boolean;
  hasGuardiumArchive: boolean;
  /** Canonical role name (admin, analyst, dba, auditor, access_manager). */
  role: string;
}

export const READ_ROLES = ['admin', 'analyst', 'dba', 'auditor'] as const;
export const AUDIT_ROLES = ['admin', 'auditor'] as const;
const IDENTITY_ROLES = ['admin', 'auditor', 'access_manager'] as const;
/** Roles the server lets build a report from a sentence (POST /api/v1/analysis/ask; the role matrix keeps it closed to the auditor).
 *  Reports -> Create with AI carries this gate, so other roles see the role lock instead of a Build button the server refuses. */
export const ASK_ROLES = ['admin', 'analyst', 'dba'] as const;

/** Maps old role aliases (operator, viewer) to the canonical role on the server. */
export function canonicalRole(role?: string): string {
  if (role === 'operator') return 'analyst';
  if (role === 'viewer') return 'auditor';
  return role || '';
}

/** Are the conditions satisfied in this context? */
export function allowed(gate: Gate, ctx: AccessContext): boolean {
  if (!capabilityRuleAllows(gate.capability, ctx.hasCapability)) return false;
  if (gate.requires && !gate.requires.every((id) => ctx.hasCapability(id))) return false;
  if (gate.needs === 'live' && !ctx.hasGuardiumLive) return false;
  if (gate.needs === 'archive' && !ctx.hasGuardiumArchive) return false;
  if (gate.needs === 'guardium' && !ctx.hasGuardiumLive && !ctx.hasGuardiumArchive) return false;
  return roleAllows(gate, ctx);
}

/** Does the role pass this gate? (capability/version not considered) */
export function roleAllows(gate: Pick<Gate, 'roles'>, ctx: Pick<AccessContext, 'role'>): boolean {
  return gate.roles ? gate.roles.includes(ctx.role) : ctx.role !== 'access_manager';
}

/** Why a gate is closed: 'role' = the role cannot use this screen (an administrator grants permission), 'capability' = the capability is missing in this install/version. The role reason takes precedence. */
export type DenialReason = 'role' | 'capability';

export function gateDenial(gate: Gate, ctx: AccessContext): DenialReason | null {
  if (!roleAllows(gate, ctx)) return 'role';
  return allowed(gate, ctx) ? null : 'capability';
}

/** Text keys of the lock card: a role reason never says "Enterprise feature"; that is said only when the capability is missing in Community. */
export function lockKeys(reason: DenialReason, community: boolean, scope: 'tab' | 'page' = 'tab'): { title: string; message: string } {
  if (reason === 'role') return { title: 'hubs.blocked.roleTitle', message: scope === 'page' ? 'hubs.blocked.rolePage' : 'hubs.blocked.role' };
  if (community) return { title: 'edition.lockTitle', message: scope === 'page' ? 'miscUi.capGuard.enterpriseMessage' : 'hubs.blocked.community' };
  return { title: 'miscUi.capGuard.disabledTitle', message: scope === 'page' ? 'miscUi.capGuard.disabledMessage' : 'hubs.blocked.message' };
}

// ---- tabs of hub pages ----

export interface HubTab extends Gate {
  /** The ?tab= value in the URL. */
  id: string;
  /** Translation key (hubs.<hub>.<tab>). */
  labelKey: string;
  /** Goes under the "More" menu when the page shows more tabs than fit one row (see MAX_TABS in PageShell). */
  more?: boolean;
}

export const HUB_TABS = {
  reports: [
    { id: 'catalog', labelKey: 'hubs.reports.catalog', capability: 'reports' },
    // "Build with AI" is a first-class tab (sentence -> understood request -> real report -> save / schedule); the label comes from the aiBuilder dictionary.
    { id: 'create', labelKey: 'aiBuilder.tab', capability: 'reports', roles: ASK_ROLES },
    { id: 'deliveries', labelKey: 'hubs.reports.deliveries', capability: 'scheduled_reports' },
    // 'ask' is not a tab: natural-language report creation lives in the "+ New" -> "Create new report" dialog; ?tab=ask redirects to the catalog.
    // Ask AI is not in Reports: it is the Assistant page at the top of the menu (/assistant). The old /reports?tab=ai link goes there.
    // 'changes' (Change reconciliation) is its own page in the Assurance Center (/assurance/changes; ?tab=changes redirects there).
  ],
  /** Dashboards: three analytics dashboards and the per-person mindmap in one page, with a shared time window. */
  dashboards: [
    // Activity summary (the old home page) is the first tab and the landing screen.
    { id: 'summary', labelKey: 'hubs.nav.home', capability: 'analytics' },
    { id: 'security', labelKey: 'hubs.dashboards.security', capability: 'analytics' },
    { id: 'optimization', labelKey: 'hubs.dashboards.optimization', capability: 'analytics' },
    { id: 'audit', labelKey: 'hubs.dashboards.audit', capability: 'analytics' },
    { id: 'mindmap', labelKey: 'hubs.dashboards.mindmap', capability: 'analytics' },
    { id: 'slow', labelKey: 'hubs.dashboards.slowQueries', capability: 'analytics' },
  ],
  /**
   * Pipeline, in the path of a log line: Flow (overview: what was recorded / not recorded, and why) -> Parsing (reading the line: built-in
   * readers, your rules, unrecognized logs) -> Recording rules (ingest policy, built-in rules, raw text rules) -> Noise management
   * (Guardium ignore + QubeSight summarize) -> Threats and flagging (threat rules, critical flagging, false positives) -> Diagnostics.
   */
  pipeline: [
    { id: 'flow', labelKey: 'hubs.pipeline.flow', capability: 'policies' },
    { id: 'rules', labelKey: 'hubs.pipeline.rules', capability: 'policies' },
    { id: 'ingest', labelKey: 'hubs.pipeline.ingest', capability: 'policies' },
    { id: 'noise', labelKey: 'hubs.pipeline.noise', capability: 'policies', roles: READ_ROLES },
    { id: 'threat-rules', labelKey: 'hubs.pipeline.threatRules', capability: 'analytics', roles: READ_ROLES },
    { id: 'trace', labelKey: 'hubs.pipeline.trace', capability: 'analytics' },
  ],
  /**
   * Flow sources: connection settings of all ingest paths. Guardium integrations (live CM and archive environments; same gate as the Integrations page),
   * Event Hub, Kinesis, CloudWatch Logs (direct read), Filebeat and the source IP allow list of log ingest endpoints
   * (endpoints are admin-only, same gate).
   */
  streams: [
    { id: 'guardium', labelKey: 'hubs.streams.guardium', capability: 'guardium_management' },
    { id: 'eventhub', labelKey: 'hubs.streams.eventhub', capability: 'ingest_eventhub' },
    { id: 'kinesis', labelKey: 'hubs.streams.kinesis', capability: 'ingest_kinesis' },
    { id: 'cloudwatch', labelKey: 'hubs.streams.cloudwatch', capability: 'ingest_kinesis' },
    { id: 'filebeat', labelKey: 'hubs.streams.filebeat', capability: 'ingest_filebeat' },
    { id: 'access', labelKey: 'hubs.streams.access', capability: 'policies', roles: ['admin'] },
    { id: 'slowlogs', labelKey: 'hubs.streams.slowlogs', capability: 'policies' },
  ],
  /**
   * Guardium: health map, live flow, archive, policies, groups (noise management lives in Pipeline: shared by Guardium + QubeSight)
   * and Guardium-side compliance evidence: accounts (same gate as the identity page) and backups (same gate as the Backup and DR page).
   * The auditor sees both read-only. The integrations themselves (connection settings) are in the Flow Sources -> Guardium tab.
   */
  guardium: [
    { id: 'health', labelKey: 'hubs.guardium.health', capability: 'guardium_management' },
    { id: 'live', labelKey: 'hubs.guardium.live', capability: 'ingest_guardium_live', needs: 'live' },
    { id: 'archive', labelKey: 'hubs.guardium.archive', capability: 'ingest_guardium_restore', needs: 'archive' },
    { id: 'policies', labelKey: 'hubs.guardium.policies', capability: 'guardium_management', needs: 'live' },
    { id: 'groups', labelKey: 'hubs.guardium.groups', capability: 'guardium_management' },
    { id: 'accounts', labelKey: 'hubs.guardium.accounts', capability: 'enterprise_auth', roles: IDENTITY_ROLES },
    { id: 'backups', labelKey: 'hubs.guardium.backups', capability: 'backup', roles: AUDIT_ROLES },
  ],
  // ---- Assurance Center pages (drawn with PageShell, which reads their tabs from here) ----
  /** Identity and Access: all tabs carry the page's gate (enterprise_auth + admin/auditor/account manager); write permission is inside the tab. */
  identity: [
    { id: 'overview', labelKey: 'assurance.identity.tabOverview', capability: 'identity', roles: IDENTITY_ROLES },
    { id: 'users', labelKey: 'assurance.identity.tabUsers', capability: 'identity', roles: IDENTITY_ROLES },
    { id: 'policy', labelKey: 'assurance.identity.tabPolicy', capability: 'identity', roles: IDENTITY_ROLES },
    { id: 'mfa', labelKey: 'mfa.tabLabel', capability: 'identity', roles: IDENTITY_ROLES },
    { id: 'directory', labelKey: 'assurance.identity.tabDirectory', capability: 'identity', roles: IDENTITY_ROLES },
    // Account directory: account -> person mapping (LDAP/CSV/manual). The 'directory' tab is the LDAP and SSO source; this is the person mapping.
    { id: 'accounts', labelKey: 'directory.tab', capability: 'identity', roles: IDENTITY_ROLES },
    { id: 'sod', labelKey: 'assurance.identity.tabSod', capability: 'enterprise_auth', roles: IDENTITY_ROLES },
  ],
  /** Sensitive Data: summary, findings, catalog, discovery (scan + log discovery), data sources, masking, assistant review; rules under "More". */
  sensitive: [
    { id: 'overview', labelKey: 'assurance.sensitive.tabOverview', capability: 'audit_logs', roles: READ_ROLES },
    { id: 'findings', labelKey: 'assurance.sensitive.tabFindings', capability: 'audit_logs', roles: READ_ROLES },
    { id: 'catalog', labelKey: 'assurance.sensitive.tabCatalog', capability: 'audit_logs', roles: READ_ROLES },
    { id: 'discovery', labelKey: 'assurance.sensitive.tabDiscovery', capability: 'audit_logs', roles: READ_ROLES },
    // Data sources: the shared connection list of discovery and masking.
    { id: 'sources', labelKey: 'assurance.sensitive.tabSources', capability: 'audit_logs', roles: READ_ROLES },
    // Masking: suggestions are readable in Community; preview/apply/drift/evidence are Enterprise (data_masking) - locked inside the tab.
    { id: 'masking', labelKey: 'masking.tab', capability: 'audit_logs', roles: READ_ROLES },
    // Assistant review (Enterprise): bulk review of discovery findings with a language model.
    { id: 'ai', labelKey: 'sensReview.tab', capability: 'sensitive_ai_review', roles: READ_ROLES },
    // Classification rules are configuration and the least visited tab: under "More" when all eight tabs are visible.
    { id: 'rules', labelKey: 'assurance.sensitive.tabRules', capability: 'audit_logs', roles: READ_ROLES, more: true },
  ],
  /** Entitlement inventory (Enterprise: capability `entitlements`): database users, their roles and privileges. Setup and Scan are admin; reading is for four roles. */
  entitlements: [
    { id: 'principals', labelKey: 'entitlements.tab.principals', capability: 'entitlements', roles: READ_ROLES },
    { id: 'privileged', labelKey: 'entitlements.tab.privileged', capability: 'entitlements', roles: READ_ROLES },
    { id: 'sensitive', labelKey: 'entitlements.tab.sensitive', capability: 'entitlements', roles: READ_ROLES },
    { id: 'changes', labelKey: 'entitlements.tab.changes', capability: 'entitlements', roles: READ_ROLES },
  ],
  /** Alerts and Notification: alerts, rules, scope and notification (channels, SMTP server, delivery queue). */
  alerts: [
    { id: 'alerts', labelKey: 'assurance.alerts.tabAlerts', capability: 'alerts', roles: READ_ROLES },
    { id: 'rules', labelKey: 'assurance.alerts.tabRules', capability: 'alerts', roles: READ_ROLES },
    // Report alerts (Enterprise: capability `report_alerts`): alerts set up via Reports -> "Alert on this".
    { id: 'report-alerts', labelKey: 'reportAlert.tab', capability: 'alerts', requires: ['report_alerts'], roles: READ_ROLES },
    { id: 'coverage', labelKey: 'assurance.alerts.tabCoverage', capability: 'alerts', roles: READ_ROLES },
    { id: 'notify', labelKey: 'assurance.alerts.tabNotify', capability: 'alerts', roles: READ_ROLES },
  ],
  /** Audit and Integrity: the account manager sees only events; the immutable archive is open to admin/auditor. */
  audit: [
    { id: 'events', labelKey: 'assurance.audit.tabEvents', capability: 'audit_logs', roles: IDENTITY_ROLES },
    { id: 'archive', labelKey: 'assurance.coldtier.tab', capability: 'audit_logs', roles: AUDIT_ROLES },
    // Compliance report (Enterprise): framework -> control -> evidence report -> PDF. Control texts carry a note: "a mapping aid, not legal advice".
    { id: 'compliance', labelKey: 'compliance.tab', capability: 'audit_export', roles: AUDIT_ROLES },
  ],
  // ---- Platform ----
  /**
   * System and Cluster: component status, HA cluster (the only place to edit the virtual IP), map, service logs, running AI jobs, update and capacity.
   * Gates: status = platform resource health; cluster = the Backup and DR cluster gate (HA cluster licence also required);
   * map and logs = pipeline operations (the cluster map section also uses the cluster gate); update and capacity = patch management /
   * capacity measurement (admin only).
   */
  system: [
    { id: 'status', labelKey: 'hubs.system.status', capability: 'alerts', roles: READ_ROLES },
    { id: 'cluster', labelKey: 'hubs.system.cluster', capability: 'disaster_recovery', requires: ['ha_cluster'], roles: AUDIT_ROLES },
    { id: 'map', labelKey: 'hubs.system.map', capability: 'analytics' },
    // Service logs: the server does not stream infrastructure logs to the auditor role (logs.go denyAuditor): the tab is also closed for that role with a role lock.
    { id: 'logs', labelKey: 'hubs.system.logs', capability: 'analytics', roles: ['admin', 'analyst', 'dba'] },
    // Running AI jobs (2.0.141): what holds and waits for the local model on each node, with a stop. Administrator only (GET/POST /api/v1/admin/assistant/jobs).
    { id: 'aijobs', labelKey: 'hubs.system.aijobs', capability: 'analytics', roles: ['admin'] },
    { id: 'patch', labelKey: 'hubs.system.patch', roles: ['admin'] },
    { id: 'capacity', labelKey: 'hubs.system.capacity', roles: ['admin'] },
  ],
  /** Data and Backup: backup, backup settings, DR (readiness + drills + topology) and retention (admin only). */
  data: [
    { id: 'backup', labelKey: 'hubs.data.backup', capability: 'backup', roles: AUDIT_ROLES },
    { id: 'config', labelKey: 'hubs.data.config', capability: 'backup', roles: AUDIT_ROLES },
    { id: 'dr', labelKey: 'hubs.data.dr', capability: 'disaster_recovery', roles: AUDIT_ROLES },
    { id: 'retention', labelKey: 'hubs.data.retention', roles: ['admin'] },
  ],
  /** Settings: general, licence and web certificate (HTTPS; admin only). */
  settings: [
    { id: 'general', labelKey: 'hubs.settings.general' },
    { id: 'license', labelKey: 'hubs.settings.license' },
    { id: 'tls', labelKey: 'hubs.settings.tls', roles: ['admin'] },
    // Outgoing notification connections: email server (SMTP), syslog/webhook/Slack/Teams/PagerDuty channels and notification language.
    // The delivery queue stays under Alerts.
    { id: 'notify', labelKey: 'hubs.settings.notify', capability: 'alerts', roles: READ_ROLES },
    // Q&A assistant: server status and the local model (upload, check, remove).
    { id: 'assistant', labelKey: 'hubs.settings.assistant', capability: 'analytics', roles: READ_ROLES },
  ],
} as const satisfies Record<string, readonly HubTab[]>;

export type HubId = keyof typeof HUB_TABS;

export function visibleTabs(tabs: readonly HubTab[], ctx: AccessContext): HubTab[] {
  return tabs.filter((t) => allowed(t, ctx));
}

/** Is this hub tab visible in this context? (e.g. the cluster summary in the Status tab is shown with the Cluster tab's gate.) */
export function hubTabVisible(hub: HubId, id: string, ctx: AccessContext): boolean {
  const tab = (HUB_TABS[hub] as readonly HubTab[]).find((x) => x.id === id);
  return !!tab && allowed(tab, ctx);
}

// ---- sidebar ----

export interface NavLeaf extends Gate {
  id: string;
  /** Translation key. */
  labelKey: string;
  href: string;
  icon: LucideIcon;
  testId?: string;
  /** Counts as active only on an exact match (e.g. home page "/"). */
  exact?: boolean;
  /** If a hub page, its tabs: the page is visible if at least one of its tabs is visible. */
  hub?: HubId;
}

export interface NavGroup {
  id: string;
  labelKey: string;
  icon: LucideIcon;
  items: NavLeaf[];
  /** Group without a header: its pages are listed directly, without a group title and collapse (e.g. the Assistant at the top). */
  flat?: boolean;
}

export const NAV: NavGroup[] = [
  {
    // Assistant: the person's chats (past sessions). Chat needs Enterprise + an enabled large model. The daily briefing is in the Decision Center.
    id: 'assistant',
    labelKey: 'hubs.nav.assistant',
    icon: MessagesSquare,
    flat: true,
    items: [
      { id: 'assistant', labelKey: 'hubs.nav.assistant', href: '/assistant', icon: MessagesSquare, capability: 'analytics', roles: READ_ROLES, exact: true, testId: 'sidebar-nav-assistant' },
      // Decision Center: everything that waits for a person (same gate as Orchestration, whose inbox it reads).
      { id: 'decisions', labelKey: 'decisions.nav', href: '/decisions', icon: DecisionIcon, capability: 'analytics', roles: READ_ROLES, testId: 'sidebar-nav-decisions' },
      // Orchestration: the agents, the automations and the agents' last runs (Community; cards show with their own capability).
      { id: 'ai-hub', labelKey: 'aiHub.nav', href: '/assistant/hub', icon: Waypoints, capability: 'analytics', roles: READ_ROLES, testId: 'sidebar-nav-ai-hub' },
    ],
  },
  {
    id: 'monitor',
    labelKey: 'hubs.groups.monitor',
    icon: Gauge,
    items: [
      { id: 'dashboards', labelKey: 'hubs.nav.dashboards', href: '/dashboards', icon: LayoutDashboard, hub: 'dashboards' },
      { id: 'reports', labelKey: 'hubs.nav.reports', href: '/reports', icon: FileText, capability: 'reports', hub: 'reports' },
    ],
  },
  {
    id: 'assurance',
    labelKey: 'assurance.nav.group',
    icon: BadgeCheck,
    items: [
      { id: 'assurance-overview', labelKey: 'assurance.nav.overview', href: '/assurance', icon: BadgeCheck, capability: 'audit_logs', roles: READ_ROLES, exact: true },
      { id: 'assurance-identity', labelKey: 'assurance.nav.identity', href: '/assurance/identity', icon: UserCog, hub: 'identity', roles: IDENTITY_ROLES },
      { id: 'assurance-sensitive', labelKey: 'assurance.nav.sensitive', href: '/assurance/sensitive', icon: ShieldAlert, hub: 'sensitive', roles: READ_ROLES },
      // Sensitive data groups: policies (alert scope) and reports are built on these groups.
      // Entitlement inventory: who can access what with which role (sensitive objects highlighted) and what changed.
      { id: 'assurance-entitlements', labelKey: 'entitlements.nav', href: '/assurance/entitlements', icon: KeyRound, hub: 'entitlements', roles: READ_ROLES },
      { id: 'assurance-groups', labelKey: 'assurance.nav.groups', href: '/assurance/groups', icon: Layers, capability: 'audit_logs', roles: READ_ROLES },
      { id: 'assurance-alerts', labelKey: 'assurance.nav.alerts', href: '/assurance/alerts', icon: BellRing, hub: 'alerts', roles: READ_ROLES },
      // Change reconciliation: matching approved change records (ServiceNow/Jira/generic) against change commands in the database.
      // Tickets (Enterprise): per-person email tickets and reply chain for suspicious account activity.
      { id: 'assurance-tickets', labelKey: 'personTickets.nav', href: '/assurance/tickets', icon: Ticket, capability: 'ai_tickets', roles: READ_ROLES },
      { id: 'assurance-changes', labelKey: 'assurance.nav.changes', href: '/assurance/changes', icon: GitCompareArrows, capability: 'change_reconciliation' },
      { id: 'assurance-audit', labelKey: 'assurance.nav.audit', href: '/assurance/audit', icon: Fingerprint, hub: 'audit', roles: IDENTITY_ROLES },
    ],
  },
  {
    id: 'sources',
    labelKey: 'hubs.groups.sources',
    icon: DatabaseZap,
    items: [
      // The account manager sees it too: the Guardium accounts tab (identity evidence) is open to that role. Not visible when there is no Guardium integration
      // (live CM or archive environment): integrations are added from Flow Sources -> Guardium.
      { id: 'guardium', labelKey: 'hubs.nav.guardium', href: '/guardium', icon: ShieldCheck, hub: 'guardium', roles: [...READ_ROLES, 'access_manager'], needs: 'guardium', testId: 'sidebar-nav-guardium' },
      { id: 'streams', labelKey: 'hubs.nav.streams', href: '/stream-sources', icon: Radio, hub: 'streams', testId: 'sidebar-nav-streams' },
      { id: 'sources-health', labelKey: 'hubs.nav.sourcesHealth', href: '/sources/health', icon: Radar, capability: 'dead_mans_switch', roles: READ_ROLES },
    ],
  },
  {
    id: 'platform',
    labelKey: 'hubs.groups.platform',
    icon: Settings2,
    items: [
      { id: 'system', labelKey: 'hubs.nav.system', href: '/system', icon: Server, hub: 'system' },
      { id: 'data', labelKey: 'hubs.nav.data', href: '/data', icon: DatabaseBackup, hub: 'data' },
      { id: 'pipeline', labelKey: 'hubs.nav.pipeline', href: '/pipeline', icon: Workflow, hub: 'pipeline', testId: 'sidebar-nav-pipeline' },
      { id: 'settings', labelKey: 'hubs.nav.settings', href: '/settings', icon: Settings2, hub: 'settings' },
    ],
  },
];

/** Is the page (leaf) visible in this context? Hub pages are visible if at least one of their tabs is. */
export function leafVisible(leaf: NavLeaf, ctx: AccessContext): boolean {
  if (leaf.hub) return visibleTabs(HUB_TABS[leaf.hub], ctx).length > 0 && allowed({ roles: leaf.roles, needs: leaf.needs }, ctx);
  return allowed(leaf, ctx);
}

/** Why a page (leaf) is closed; for a hub page 'role' if all its tabs are closed by role. null if open. */
export function leafDenial(leaf: NavLeaf, ctx: AccessContext): DenialReason | null {
  if (!roleAllows({ roles: leaf.roles }, ctx)) return 'role';
  if (leaf.hub) {
    const tabs = HUB_TABS[leaf.hub] as readonly HubTab[];
    if (visibleTabs(tabs, ctx).length > 0) return allowed({ roles: leaf.roles, needs: leaf.needs }, ctx) ? null : 'capability';
    return tabs.every((x) => !roleAllows(x, ctx)) ? 'role' : 'capability';
  }
  return gateDenial(leaf, ctx);
}

/** The most specific menu leaf for a path (route protection finds the role reason with it). */
export function leafForPath(pathname: string): NavLeaf | undefined {
  const hits = NAV.flatMap((g) => g.items).filter((l) => leafActive(l, pathname));
  return hits.sort((a, b) => b.href.length - a.href.length)[0];
}

/** Menu leaf by id (to show a link or page only if it can be opened). */
export function navLeaf(id: string): NavLeaf | undefined {
  return NAV.flatMap((g) => g.items).find((l) => l.id === id);
}

/** Gives the groups and pages visible in this context; a group left empty drops out. */
export function visibleNav(ctx: AccessContext): NavGroup[] {
  return NAV.map((g) => ({ ...g, items: g.items.filter((l) => leafVisible(l, ctx)) })).filter((g) => g.items.length > 0);
}

/** Is the path within this leaf's page? */
export function leafActive(leaf: NavLeaf, pathname: string): boolean {
  if (leaf.exact) return pathname === leaf.href;
  return pathname === leaf.href || pathname.startsWith(`${leaf.href}/`);
}
