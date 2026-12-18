// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use strict';
// Screens that send a write the server refuses to some role the screen is open to, and the role check that keeps the control away
// from that role (scripts/role-post-actions.test.cjs). `routes`: the refused writes the file sends (found from the source; a new one
// fails the test until it is reviewed and added). `guards`: where the check is (the file itself when `in` is empty, else a parent or
// page that passes it down) and a pattern of its exact text.
module.exports = {
  'app/a/[token]/page.tsx': {
    routes: ['POST /api/v1/noise/token/confirm'],
    guards: [
      { in: '', re: /disabled=\{!canApply \|\|/, why: 'the confirm button is disabled and a role note shown outside DATA_ACTION_ROLES' },
    ],
  },
  'components/agents/AgentRunModal.tsx': {
    routes: ['POST /api/v1/agents/runs/{run}/cancel', 'POST /api/v1/agents/{id}/preview', 'POST /api/v1/agents/{id}/run'],
    guards: [
      { in: '', re: /live && canAct \?/, why: 'cancel only with canAct' },
    ],
  },
  'components/assurance/alerts/AlertsTab.tsx': {
    routes: ['POST /api/v1/assurance/alerts/{id}/ack', 'POST /api/v1/assurance/alerts/{id}/resolve'],
    guards: [
      { in: '', re: /canAct && a && a\.status !== 'resolved' \?/, why: 'ack/resolve only with canAct (page: admin, analyst, dba)' },
    ],
  },
  'components/assurance/alerts/ChannelsTab.tsx': {
    routes: ['DELETE /api/v1/assurance/notifications/channels/{id}', 'POST /api/v1/assurance/notifications/channels/{id}/test', 'PUT /api/v1/assurance/notifications/channels/{id}'],
    guards: [
      { in: 'components/settings/NotificationSettingsView.tsx', re: /<ChannelsTab canEdit=\{isAdmin\}/, why: 'edit/test/delete only with canEdit (admin)' },
    ],
  },
  'components/assurance/alerts/MailServerCard.tsx': {
    routes: ['POST /api/v1/assurance/notifications/mail-server/test'],
    guards: [
      { in: '', re: /canEdit \? \(/, why: 'test only with canEdit (admin)' },
    ],
  },
  'components/assurance/alerts/OutboxTab.tsx': {
    routes: ['POST /api/v1/assurance/notifications/outbox/{id}/retry'],
    guards: [
      { in: 'components/assurance/alerts/NotifyTab.tsx', re: /<OutboxTab canRetry=\{isAdmin\}/, why: 'retry only for the admin' },
    ],
  },
  'components/assurance/alerts/RuleKindGuide.tsx': {
    routes: ['POST /api/v1/assurance/alert-rules/preview'],
    guards: [
      { in: 'components/assurance/alerts/RulesTab.tsx', re: /canPreview=\{canEdit\}/, why: 'preview only in the admin editor' },
    ],
  },
  'components/assurance/alerts/RulesTab.tsx': {
    routes: ['DELETE /api/v1/assurance/alert-rules/{id}', 'POST /api/v1/assurance/alert-rules/preview', 'POST /api/v1/assurance/alert-rules/{id}/backtest', 'POST /api/v1/assurance/alert-rules/{id}/simulate', 'PUT /api/v1/assurance/alert-rules/{id}'],
    guards: [
      { in: 'app/assurance/alerts/page.tsx', re: /<RulesTab canEdit=\{isAdmin\} canTest=\{isAdmin\} canBacktest=\{canBacktest\}/, why: 'edit/simulate admin, backtest admin+analyst' },
    ],
  },
  'components/assurance/alerts/SIEMForwardersTab.tsx': {
    routes: ['DELETE /api/v1/assurance/siem/forwarders/{id}', 'POST /api/v1/assurance/siem/forwarders/{id}/test', 'PUT /api/v1/assurance/siem/forwarders/{id}'],
    guards: [
      { in: 'components/settings/NotificationSettingsView.tsx', re: /<SIEMForwardersTab canEdit=\{isAdmin\}/, why: 'edit/test/delete only with canEdit (admin)' },
    ],
  },
  'components/assurance/archive/StoreEventsPanel.tsx': {
    routes: ['POST /api/v1/assurance/coldtier/store-events/{id}/ack'],
    guards: [
      { in: 'app/assurance/audit/page.tsx', re: /<ArchiveTab canVerify=\{role === 'admin'\}/, why: 'acknowledge only for the admin' },
    ],
  },
  'components/assurance/changes/ChangeReconciliation.tsx': {
    routes: ['DELETE /api/v1/changes/sources/{id}', 'POST /api/v1/changes/matches/{log_id}/decision', 'POST /api/v1/changes/sources/test', 'POST /api/v1/changes/sources/{id}/sync', 'POST /api/v1/changes/sources/{id}/upload', 'PUT /api/v1/changes/settings', 'PUT /api/v1/changes/sources/{id}'],
    guards: [
      { in: '', re: /\{view === 'sources' && isAdmin && <SourcesView \/>\}/, why: 'sources/settings views admin only; decisions behind canDecide (not the auditor)' },
    ],
  },
  'components/assurance/continuity/BackupDestinationPanel.tsx': {
    routes: ['POST /api/v1/assurance/backup/sftp/test'],
    guards: [
      { in: 'app/data/page.tsx', re: /<ConfigTab canEdit=\{isAdmin\}/, why: 'SFTP test only when not read-only (admin)' },
    ],
  },
  'components/assurance/continuity/BackupKeyPanel.tsx': {
    routes: ['POST /api/v1/assurance/backup/key/verify', 'PUT /api/v1/assurance/backup/key'],
    guards: [
      { in: '', re: /canEdit && !open && \(/, why: 'key forms only with canEdit (admin)' },
    ],
  },
  'components/assurance/continuity/BackupTab.tsx': {
    routes: ['POST /api/v1/assurance/backup/drill', 'POST /api/v1/assurance/backup/offsite-logs/run', 'POST /api/v1/assurance/backup/run', 'POST /api/v1/assurance/backup/runs/{id}/verify'],
    guards: [
      { in: 'app/data/page.tsx', re: /<BackupTab canAct=\{isAdmin\}/, why: 'run/drill/verify only with canAct (admin)' },
    ],
  },
  'components/assurance/continuity/ClusterEgressPanel.tsx': {
    routes: ['POST /api/v1/assurance/cluster/egress'],
    guards: [
      { in: 'app/system/page.tsx', re: /<ClusterTab canEdit=\{isAdmin\}/, why: 'edit only with canEdit (admin)' },
    ],
  },
  'components/assurance/continuity/ClusterNodesPanel.tsx': {
    routes: ['POST /api/v1/assurance/cluster/nodes', 'POST /api/v1/assurance/cluster/nodes/hostkey', 'DELETE /api/v1/assurance/cluster/nodes/{id}/rejoin-kit', 'POST /api/v1/assurance/cluster/nodes/{id}/detach', 'POST /api/v1/assurance/cluster/nodes/{id}/init', 'POST /api/v1/assurance/cluster/nodes/{id}/join', 'POST /api/v1/assurance/cluster/nodes/{id}/preflight', 'POST /api/v1/assurance/cluster/nodes/{id}/rejoin-kit', 'POST /api/v1/assurance/cluster/nodes/{id}/update', 'POST /api/v1/assurance/cluster/vip', 'POST /api/v1/assurance/cluster/vip/check'],
    guards: [
      { in: 'app/system/page.tsx', re: /<ClusterTab canEdit=\{isAdmin\}/, why: 'node and VIP actions only with canEdit (admin)' },
    ],
  },
  'components/assurance/continuity/ClusterRerenderPanel.tsx': {
    routes: ['POST /api/v1/assurance/cluster/rerender', 'POST /api/v1/assurance/cluster/rerender/preview'],
    guards: [
      { in: 'components/assurance/continuity/ClusterTab.tsx', re: /\{canEdit && <ClusterRerenderPanel/, why: 'panel only for the admin' },
    ],
  },
  'components/assurance/continuity/ConfigTab.tsx': {
    routes: ['PUT /api/v1/assurance/backup/config'],
    guards: [
      { in: 'app/data/page.tsx', re: /<ConfigTab canEdit=\{isAdmin\}/, why: 'save bar only with canEdit (admin)' },
    ],
  },
  'components/assurance/continuity/DrillsTab.tsx': {
    routes: ['POST /api/v1/assurance/dr/drills'],
    guards: [
      { in: 'app/data/page.tsx', re: /<DrPane canEdit=\{isAdmin\}/, why: 'record drill only with canEdit (admin)' },
    ],
  },
  'components/assurance/continuity/GuiPortPanel.tsx': {
    routes: ['POST /api/v1/assurance/cluster/gui-port', 'POST /api/v1/assurance/cluster/gui-port/check', 'POST /api/v1/assurance/cluster/gui-port/keepalived'],
    guards: [
      { in: 'components/assurance/continuity/ClusterTab.tsx', re: /\{canEdit && <GuiPortPanel/, why: 'panel only for the admin' },
    ],
  },
  'components/assurance/continuity/TopologyTab.tsx': {
    routes: ['PUT /api/v1/assurance/dr/topology'],
    guards: [
      { in: '', re: /!ro \? \(/, why: 'save only when not read-only (admin)' },
    ],
  },
  'components/assurance/groups/GroupsView.tsx': {
    routes: ['DELETE /api/v1/assurance/groups/{id}', 'POST /api/v1/assurance/groups/refresh', 'POST /api/v1/assurance/groups/{id}/false-positives', 'POST /api/v1/assurance/groups/{id}/pins', 'POST /api/v1/assurance/groups/{id}/review'],
    guards: [
      { in: 'app/assurance/groups/page.tsx', re: /<GroupsView canEdit=\{role === 'admin'\} canReview=\{role === 'admin'\}/, why: 'writes only with canEdit/canReview (admin)' },
    ],
  },
  'components/assurance/identity/AccessPanels.tsx': {
    routes: ['DELETE /api/v1/assurance/sessions/{id}'],
    guards: [
      { in: 'app/assurance/identity/page.tsx', re: /<ActiveSessions canRevoke=\{canWrite\}/, why: 'end session only with canWrite (account manager, admin without SoD)' },
    ],
  },
  'components/assurance/identity/LdapTab.tsx': {
    routes: ['POST /api/v1/assurance/identity/ldap/test', 'POST /api/v1/assurance/identity/ldap/test-login', 'PUT /api/v1/assurance/identity/ldap'],
    guards: [
      { in: 'app/assurance/identity/page.tsx', re: /<DirectoryTab canEdit=\{canEditIdentitySource\} canTestLogin=\{isAdmin\}/, why: 'edit/test with canEdit, test sign-in admin only' },
    ],
  },
  'components/assurance/identity/MfaTab.tsx': {
    routes: ['PUT /api/v1/assurance/identity/mfa-policy'],
    guards: [
      { in: 'app/assurance/identity/page.tsx', re: /<MfaTab canEdit=\{isAdmin\}/, why: 'save only with canEdit (admin)' },
    ],
  },
  'components/assurance/identity/PolicyTab.tsx': {
    routes: ['PUT /api/v1/assurance/identity/password-policy'],
    guards: [
      { in: 'app/assurance/identity/page.tsx', re: /<PolicyTab canEdit=\{isAdmin\}/, why: 'save only with canEdit (admin)' },
    ],
  },
  'components/assurance/identity/SodTab.tsx': {
    routes: ['PUT /api/v1/assurance/identity/sod-policy'],
    guards: [
      { in: 'app/assurance/identity/page.tsx', re: /<SodTab canToggle=\{canToggleSod\}/, why: 'toggle only with canToggle' },
    ],
  },
  'components/assurance/identity/SsoTab.tsx': {
    routes: ['POST /api/v1/assurance/identity/sso/test', 'PUT /api/v1/assurance/identity/sso'],
    guards: [
      { in: 'app/assurance/identity/page.tsx', re: /<DirectoryTab canEdit=\{canEditIdentitySource\}/, why: 'test/save only with canEdit' },
    ],
  },
  'components/assurance/identity/UsersTab.tsx': {
    routes: ['DELETE /api/v1/assurance/users/{id}', 'POST /api/v1/assurance/users', 'POST /api/v1/assurance/users/{id}/reset-mfa', 'POST /api/v1/assurance/users/{id}/reset-password', 'POST /api/v1/assurance/users/{id}/unlock', 'PUT /api/v1/assurance/users/{id}'],
    guards: [
      { in: 'app/assurance/identity/page.tsx', re: /<UsersTab canWrite=\{canWrite\}/, why: 'account actions only with canWrite' },
    ],
  },
  'components/assurance/sensitive/AddTargetDialog.tsx': {
    routes: ['POST /api/v1/assurance/sensitive/scan/targets'],
    guards: [
      { in: 'components/assurance/sensitive/DataSourcesTab.tsx', re: /canEdit \? <Btn variant="primary" onClick=\{\(\) => setShowAdd\(true\)\}/, why: 'opens only from the admin Add button' },
    ],
  },
  'components/assurance/sensitive/CatalogTab.tsx': {
    routes: ['POST /api/v1/assurance/sensitive/reclassify', 'PUT /api/v1/assurance/sensitive/catalog'],
    guards: [
      { in: 'app/assurance/sensitive/page.tsx', re: /canReclassify=\{isAdmin \|\| role === 'analyst'\}/, why: 'reclassify admin+analyst, manual save canEdit (admin)' },
    ],
  },
  'components/assurance/sensitive/DataSourcesTab.tsx': {
    routes: ['POST /api/v1/assurance/sensitive/scan/targets/{id}/scan'],
    guards: [
      { in: '', re: /const canScan = canEdit &&/, why: 'scan only with canEdit (admin)' },
    ],
  },
  'components/assurance/sensitive/FindingsTab.tsx': {
    routes: ['POST /api/v1/assurance/sensitive/findings/false-positive'],
    guards: [
      { in: 'app/assurance/sensitive/page.tsx', re: /<FindingsTab initialSource=\{findingsSource\} canEdit=\{isAdmin\}/, why: 'false-positive mark only with canEdit (admin)' },
    ],
  },
  'components/assurance/sensitive/LogDiscoveryTab.tsx': {
    routes: ['POST /api/v1/assurance/sensitive/log/run'],
    guards: [
      { in: '', re: /\{canEdit && <Btn variant="primary" onClick=\{\(\) => start\(\)\}/, why: 'run only with canEdit (admin)' },
    ],
  },
  'components/assurance/sensitive/LogSettingsDialog.tsx': {
    routes: ['PUT /api/v1/assurance/sensitive/log/settings'],
    guards: [
      { in: 'components/assurance/sensitive/LogDiscoveryTab.tsx', re: /\{canEdit && \(/, why: 'opens only from the admin settings item' },
    ],
  },
  'components/assurance/sensitive/RulesTab.tsx': {
    routes: ['DELETE /api/v1/assurance/sensitive/rules/exceptions/{id}', 'DELETE /api/v1/assurance/sensitive/rules/{id}', 'POST /api/v1/assurance/sensitive/rules/test', 'PUT /api/v1/assurance/sensitive/rules/{id}'],
    guards: [
      { in: 'app/assurance/sensitive/page.tsx', re: /<RulesTab canEdit=\{isAdmin\} canTest=\{isAdmin \|\| role === 'analyst'\} \/>/, why: 'edits admin only; sample test admin+analyst (canTest)' },
    ],
  },
  'components/assurance/sensitive/ScanSettingsDialog.tsx': {
    routes: ['PUT /api/v1/assurance/sensitive/scan/settings'],
    guards: [
      { in: 'components/assurance/sensitive/ScanTab.tsx', re: /hidden: !canEdit, testId: 'scan-settings'/, why: 'opens only from the admin settings item' },
    ],
  },
  'components/assurance/sensitive/ScanTab.tsx': {
    routes: ['POST /api/v1/assurance/sensitive/scan/discover'],
    guards: [
      { in: '', re: /onSelect: discover, hidden: !canEdit/, why: 'discover only with canEdit (admin)' },
    ],
  },
  'components/assurance/sensitive/ScanTargetDialog.tsx': {
    routes: ['POST /api/v1/assurance/sensitive/scan/targets/{id}/scan', 'POST /api/v1/assurance/sensitive/scan/targets/{id}/test'],
    guards: [
      { in: '', re: /const showForm = canEdit &&/, why: 'test/scan only with canEdit (admin)' },
    ],
  },
  'components/assurance/sources/LoginHeartbeat.tsx': {
    routes: ['DELETE /api/v1/assurance/sources/heartbeats/{id}', 'POST /api/v1/assurance/sources/heartbeats', 'POST /api/v1/assurance/sources/heartbeats/{id}/try', 'PUT /api/v1/assurance/sources/heartbeats/settings', 'PUT /api/v1/assurance/sources/heartbeats/{id}'],
    guards: [
      { in: 'components/assurance/sources/SourcesTab.tsx', re: /const isAdmin = useAuth\(\)\.user\?\.role === 'admin';/, why: 'heartbeat writes only with isAdmin' },
    ],
  },
  'components/assurance/sources/SourceClusters.tsx': {
    routes: ['DELETE /api/v1/assurance/sources/clusters/{id}', 'POST /api/v1/assurance/sources/clusters', 'POST /api/v1/assurance/sources/clusters/suggestions/dismiss', 'PUT /api/v1/assurance/sources/clusters/{id}'],
    guards: [
      { in: 'components/assurance/sources/SourcesTab.tsx', re: /const isAdmin = useAuth\(\)\.user\?\.role === 'admin';/, why: 'cluster writes only with isAdmin' },
    ],
  },
  'components/assurance/sources/SourceRemove.tsx': {
    routes: ['POST /api/v1/assurance/sources/remove', 'POST /api/v1/assurance/sources/restore'],
    guards: [
      { in: 'components/assurance/sources/SourcesTab.tsx', re: /\{isAdmin && removedCount > 0 && \(/, why: 'remove/restore open only from admin controls' },
    ],
  },
  'components/orchestration/flows/FlowsScreen.tsx': {
    routes: ['POST /api/v1/agents', 'POST /api/v1/agents/draft', 'POST /api/v1/agents/pause', 'POST /api/v1/agents/{id}/preview', 'POST /api/v1/agents/{id}/run', 'POST /api/v1/automations', 'POST /api/v1/automations/pause', 'POST /api/v1/automations/preview-config', 'POST /api/v1/automations/{id}/preview', 'PUT /api/v1/agents/{id}', 'PUT /api/v1/automations/{id}'],
    guards: [
      { in: '', re: /const canAdmin = role === 'admin';/, why: 'new, save, enable and delete are admin only (the New button is hidden, the panel is a disabled fieldset)' },
      { in: '', re: /const canAct = role === 'admin' \|\| role === 'analyst' \|\| role === 'dba';/, why: 'try and run-now are disabled without canAct' },
      { in: 'components/orchestration/flows/FlowSettings.tsx', re: /disabled=\{!p\.canAct \|\| p\.busy/, why: 'the Try and Run now buttons are disabled without canAct' },
    ],
  },
  'components/orchestration/flows/FlowBuilder.tsx': {
    routes: ['POST /api/v1/flows/{id}/preview', 'POST /api/v1/flows/{id}/run'],
    guards: [
      { in: '', re: /flow && p\.canAct && <Btn[^\n]*void tryIt\(\)/, why: 'preview only with canAct (admin, analyst, dba)' },
      { in: '', re: /flow && canAdmin && <Btn[^\n]*void runNow\(\)/, why: 'the live run is admin only' },
    ],
  },
  'components/orchestration/flows/FlowRuns.tsx': {
    routes: ['POST /api/v1/agents/runs/{run}/cancel'],
    guards: [
      { in: '', re: /canAct && \(r\.result === 'queued'/, why: 'cancel only with canAct (admin, analyst, dba)' },
    ],
  },
  'components/orchestration/flows/AgentsScreen.tsx': {
    routes: ['POST /api/v1/agents'],
    guards: [
      { in: '', re: /canAdmin && !creating/, why: 'the New agent button (and so the form) is admin only' },
    ],
  },
  'components/dashboards/FalsePositiveForm.tsx': {
    routes: ['POST /api/v1/analysis/feedback'],
    guards: [
      { in: 'components/dashboards/SecWidgets.tsx', re: /const canFeedback = user\?\.role === 'admin' \|\| user\?\.role === 'analyst'/, why: 'mounted only under canFeedback' },
    ],
  },
  'components/guardium/NoiseView.tsx': {
    routes: ['POST /api/v1/guardium/ignore/dry-run', 'POST /api/v1/guardium/ignore/preflight', 'POST /api/v1/guardium/ignore/proposals/{id}/link', 'POST /api/v1/guardium/ignore/rules/{id}/revert', 'POST /api/v1/noise/manual', 'POST /api/v1/noise/proposals/{id}/apply', 'POST /api/v1/noise/proposals/{id}/decline', 'POST /api/v1/noise/qs-rules/{id}/end', 'PUT /api/v1/noise/settings'],
    guards: [
      { in: '', re: /const canAct = role === 'admin' \|\| role === 'analyst' \|\| role === 'dba'/, why: 'openers disabled without canAct; settings save admin only' },
    ],
  },
  'components/guardium/noise/SettingsPanel.tsx': {
    routes: ['PUT /api/v1/noise/settings'],
    guards: [
      { in: 'components/guardium/NoiseView.tsx', re: /<SettingsPanel overview=\{ov as unknown as IgnoreOverview\} canEdit=\{isAdmin\}/, why: 'save disabled without canEdit (admin)' },
    ],
  },
  'components/health/GuardiumHealthOverview.tsx': {
    routes: ['POST /api/v1/guardium/health/agents/delete', 'POST /api/v1/guardium/health/refresh'],
    guards: [
      { in: '', re: /disabled=\{!!checking \|\| requesting \|\| !canCheck\}/, why: 'Check now disabled outside DATA_ACTION_ROLES; agent delete admin only' },
    ],
  },
  'components/orchestration/DecisionsPanel.tsx': {
    routes: ['POST /api/v1/agents/proposals/{id}/decision', 'POST /api/v1/analysis/mcp/proposals/{id}/decision', 'POST /api/v1/automations/proposals/decide'],
    guards: [
      { in: '', re: /const canAct = !!api\.data\?\.can_act/, why: 'decisions only when the server says can_act' },
    ],
  },
  'components/orchestration/PauseAll.tsx': {
    routes: ['POST /api/v1/agents/pause'],
    guards: [
      { in: '', re: /canonicalRole\(user\?\.role\) !== 'admin'/, why: 'pause all admin only' },
    ],
  },
  'components/reports/AssistantAsk.tsx': {
    routes: ['POST /api/v1/analysis/ask'],
    guards: [
      { in: 'app/reports/page.tsx', re: /if \(isAdminUser\) setSemanticWanted\(true\);/, why: 'the create-from-a-sentence dialog opens for administrators only (also from old ?tab=ask links)' },
    ],
  },
  'components/reports/ReportDeliveries.tsx': {
    routes: ['DELETE /api/v1/reports/deliveries/{id}', 'POST /api/v1/reports/deliveries/preview', 'POST /api/v1/reports/deliveries/{id}/enabled', 'POST /api/v1/reports/deliveries/{id}/send'],
    guards: [
      { in: '', re: /const canManage = can\('reports:export'\)/, why: 'delivery writes need reports:export' },
    ],
  },
  'components/streams/RemovedStreams.tsx': {
    routes: ['POST /api/v1/assurance/sources/restore'],
    guards: [
      { in: '', re: /\{user\?\.role === 'admin' && \(/, why: 'restore admin only' },
    ],
  },
  'components/threats/AssistantContextControl.tsx': {
    routes: ['PUT /api/v1/analysis/assistant/local-context'],
    guards: [
      { in: '', re: /\{canEdit \? \(/, why: 'the size select and Apply are drawn only with canEdit' },
      { in: 'components/threats/AssistantModelCard.tsx', re: /<AssistantContextControl ctx=\{st\.context\} canEdit=\{canEdit\} reload=\{reload\} \/>/, why: 'canEdit comes from the assistant card' },
    ],
  },
  'components/threats/FalsePositivesView.tsx': {
    routes: ['DELETE /api/v1/analysis/feedback/{id}'],
    guards: [
      { in: 'app/pipeline/page.tsx', re: /<FalsePositivesView canEdit=\{user\?\.role === 'admin' \|\| user\?\.role === 'analyst'\} \/>/, why: 'undo only with canEdit' },
    ],
  },
  'components/threats/RulesView.tsx': {
    routes: ['DELETE /api/v1/analysis/rules/{id}', 'PUT /api/v1/analysis/rules/{id}'],
    guards: [
      { in: 'app/pipeline/page.tsx', re: /<ThreatRulesView canEdit=\{user\?\.role === 'admin'\} \/>/, why: 'edits admin only' },
    ],
  },
  'components/tickets/PersonTicketPlanDialog.tsx': {
    routes: ['POST /api/v1/person-tickets/create', 'POST /api/v1/person-tickets/plan'],
    guards: [
      { in: 'components/tickets/TicketsPage.tsx', re: /\{canAct && <Btn variant="primary" onClick=\{\(\) => setPlan\(true\)\}/, why: 'Tickets page: canAct' },
      { in: 'app/reports/page.tsx', re: /const ticketsOn = useCapabilities\(\)\.hasCapability\('ai_tickets'\) && roleMayRead\(canonicalRole\(ticketUser\?\.role\), DATA_ACTION_ROLES\);/, why: 'report rows: DATA_ACTION_ROLES' },
      { in: 'components/assurance/alerts/AlertExplainBox.tsx', re: /hasCapability\('ai_tickets'\) && roleMayRead\(canonicalRole\(user\?\.role\), DATA_ACTION_ROLES\)/, why: 'alert explanation: DATA_ACTION_ROLES' },
    ],
  },
  'components/tickets/TicketDetail.tsx': {
    routes: ['POST /api/v1/person-tickets/create', 'POST /api/v1/person-tickets/plan'],
    guards: [
      { in: '', re: /\{canAct && !closed && \(/, why: 'ticket actions only with canAct' },
    ],
  },
  'components/tickets/TicketSettings.tsx': {
    routes: ['PUT /api/v1/person-tickets/settings'],
    guards: [
      { in: 'components/tickets/TicketsPage.tsx', re: /canEdit=\{role === 'admin'\}/, why: 'save only with canEdit (admin)' },
    ],
  },
  'lib/aiChat.ts': {
    routes: ['POST /api/v1/analysis/chat/confirm'],
    guards: [
      { in: 'components/assistant/AiChat.tsx', re: /\(m\.proposals \|\| \[\]\)\.map/, why: 'confirm cards exist only for proposals the server sent; the server never proposes changes to the auditor (ai_changes.go proposeChange checks auth.Decide)' },
    ],
  },
};
