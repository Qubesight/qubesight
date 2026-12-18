// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package capabilities

// CapabilitySchemaVersion is the version of the system capabilities JSON contract.
const CapabilitySchemaVersion = 1

// CapabilityID represents a stable, unique identifier for a platform feature or module.
type CapabilityID string

const (
	// Core Capabilities
	CapAnalytics CapabilityID = "analytics"
	CapPolicies  CapabilityID = "policies"
	CapAuditLogs CapabilityID = "audit_logs"
	CapReports   CapabilityID = "reports"
	CapTopology  CapabilityID = "topology"
	// Users, sessions, password policy, login with LDAP and built-in MFA (Community).
	CapIdentity CapabilityID = "identity"
	// Alarm rules, alarm list, e-mail and webhook notification (Community). Advanced channels are in alert_delivery.
	CapAlerts CapabilityID = "alerts"
	// Encrypted backup, verification and restore from backup (Community). Rehearsal, DR topology and remote copies are in disaster_recovery.
	CapBackup CapabilityID = "backup"

	// Canonical Ingest Sources
	CapIngestKinesis         CapabilityID = "ingest_kinesis"
	CapIngestEventHub        CapabilityID = "ingest_eventhub"
	CapIngestFilebeat        CapabilityID = "ingest_filebeat"
	CapIngestGuardiumLive    CapabilityID = "ingest_guardium_live"
	CapIngestGuardiumRestore CapabilityID = "ingest_guardium_restore"

	// Enterprise Modules
	CapGuardiumManagement CapabilityID = "guardium_management"
	CapEnterpriseAuth     CapabilityID = "enterprise_auth"
	CapAlertDelivery      CapabilityID = "alert_delivery"
	CapDeadMansSwitch     CapabilityID = "dead_mans_switch"
	CapOfflineLicense     CapabilityID = "offline_license"
	// Scheduled report delivery (PDF/CSV/link e-mail) and compliance packs (Enterprise).
	CapScheduledReports CapabilityID = "scheduled_reports"
	// Active sensitive data scanning that connects to databases (Enterprise). Rule-based discovery from logs is in Community.
	CapActiveSensitiveScan CapabilityID = "active_sensitive_scan"
	// Export of the audit record and signed evidence package (Enterprise). Viewing is in Community.
	CapAuditExport CapabilityID = "audit_export"
	// Disaster recovery: encrypted backup + verification, restore rehearsal, DR topology and region loss (Enterprise).
	CapDisasterRecovery CapabilityID = "disaster_recovery"
	// High availability cluster: working together on multiple nodes, automatic takeover (Enterprise).
	CapHACluster CapabilityID = "ha_cluster"
	// Locked (WORM) store on a separate server: writing the cold tier to MinIO on another server or to the organization's Object Lock capable store
	// and setting up the vault server from within the product (Enterprise). A locked store on the same server is in Community.
	CapImmutableVault CapabilityID = "immutable_vault"
	// Automatic update: checking, downloading and applying signed patches from the updates.qubesight.io channel in the maintenance window
	// (Enterprise; the channel server also gives packages only with an Enterprise license proof). Manual patch upload is in Community.
	CapAutoUpdate CapabilityID = "auto_update"
	// CapChangeReconciliation: change record (ServiceNow / Jira / REST / CSV) synchronization and matching DB changes with records (Enterprise).
	CapChangeReconciliation CapabilityID = "change_reconciliation"
	// CapSensitiveAIReview: Sensitive Data -> Assistant analysis: bulk review of discovered sensitive data findings with the language model (confidence
	// percentage, decision, rationale) and "Ask the assistant" per finding (Enterprise, 2.0.100).
	CapSensitiveAIReview CapabilityID = "sensitive_ai_review"
	// CapDataMasking: Sensitive Data -> Masking: managing the database's own masking feature (SQL Server DDM, Oracle Data Redaction, PostgreSQL
	// Anonymizer; MySQL/MongoDB masked view) with proposal, preview, apply, rollback, drift tracking and an evidence report (Enterprise, 2.0.101).
	CapDataMasking CapabilityID = "data_masking"
	// CapAITickets: Assurance Center -> Tickets: opening a ticket by e-mail to a person for suspicious activity with an account -> person mapping, the reply chain and AI
	// classification (Enterprise, 2.0.119). The account directory (person mapping) is in Community; ticket opening and sending are Enterprise.
	CapAITickets CapabilityID = "ai_tickets"
	// CapExternalLLM: connecting the organisation's own large language model (OpenAI, Anthropic, Azure, Gemini, Mistral, Bedrock, Ollama, an
	// OpenAI-compatible endpoint) (Enterprise). The local model (Gemma) is Community. Before 2.0.140 only an inline licence check existed.
	CapExternalLLM CapabilityID = "external_llm"
	// CapMCPServer: the MCP server and its API keys (Enterprise). Before 2.0.140 only an inline licence check existed.
	CapMCPServer CapabilityID = "mcp_server"
	// CapOrchestration: orchestration (agents, flows, automations, run history) (Enterprise). Before 2.0.140 it borrowed the ai_tickets id.
	CapOrchestration CapabilityID = "orchestration"
	// CapEntitlements: Assurance Center -> entitlement inventory (database users, roles and privilege snapshots) (Enterprise). It borrowed active_sensitive_scan.
	CapEntitlements CapabilityID = "entitlements"
	// CapReportAlerts: report-based alerts (an alert rule bound to the result of a report) (Enterprise). It borrowed scheduled_reports.
	CapReportAlerts CapabilityID = "report_alerts"
)

// Category groups capabilities by layer.
type Category string

const (
	CategoryCore       Category = "core"
	CategoryIngest     Category = "ingest"
	CategoryEnterprise Category = "enterprise"
)

// CapabilityInfo describes a feature module and its current availability.
type CapabilityInfo struct {
	ID          CapabilityID `json:"id"`
	Name        string       `json:"name"`
	Description string       `json:"description"`
	Category    Category     `json:"category"`
	Enabled     bool         `json:"enabled"`
	Required    bool         `json:"required"` // If true, cannot be disabled
}

// SystemCapabilities is the canonical API response for platform features and ingest states.
type SystemCapabilities struct {
	SchemaVersion      int                   `json:"schema_version"`
	Edition            string                `json:"edition"`
	Capabilities       map[CapabilityID]bool `json:"capabilities"`
	Modules            []CapabilityInfo      `json:"modules"`
	HasGuardiumLive    bool                  `json:"has_guardium_live"`
	HasGuardiumArchive bool                  `json:"has_guardium_archive"`
	HasGuardium        bool                  `json:"has_guardium"`
	FilebeatEnabled    bool                  `json:"filebeat_enabled"`
	EventHubEnabled    bool                  `json:"eventhub_enabled"`
	KinesisEnabled     bool                  `json:"kinesis_enabled"`
	Timestamp          int64                 `json:"timestamp"`
}
