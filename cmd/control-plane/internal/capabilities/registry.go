// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package capabilities

import (
	"fmt"
	"sort"
	"sync"
)

// licenseCheck tells whether the Enterprise-category capabilities are open because a valid Enterprise licence is present. It is installed once at
// process start (control plane and worker: the licence manager). THE GATE STARTS CLOSED: when no check was installed (a build from source, code
// with the line that installs the check deleted, tests) the Enterprise capabilities are off. Tests open it explicitly with EnterpriseForTest.
var (
	licenseMu    sync.RWMutex
	licenseCheck func() bool
)

// SetLicenseCheck ties the Enterprise gate to the licence. A nil check CLOSES the gate (Enterprise capabilities are off).
func SetLicenseCheck(f func() bool) {
	licenseMu.Lock()
	licenseCheck = f
	licenseMu.Unlock()
}

// Licensed reports whether Enterprise features are on in this installation: true only when a check is installed and it reports a valid
// Enterprise licence. With no check installed it is false (the gate starts closed).
func Licensed() bool {
	licenseMu.RLock()
	f := licenseCheck
	licenseMu.RUnlock()
	return f != nil && f()
}

// EnterpriseForTest opens the Enterprise gate for the duration of the test (the check answers "licensed") and restores the previous check when
// the test ends. Production code never calls it; because the gate starts closed, every test that exercises an Enterprise path asks for it.
func EnterpriseForTest(t interface{ Cleanup(func()) }) {
	licenseMu.Lock()
	prev := licenseCheck
	licenseCheck = func() bool { return true }
	licenseMu.Unlock()
	t.Cleanup(func() {
		licenseMu.Lock()
		licenseCheck = prev
		licenseMu.Unlock()
	})
}

// effective is the capability's state today: if it is in the Enterprise category a license is also required.
func effective(c CapabilityInfo) bool {
	return c.Enabled && (c.Category != CategoryEnterprise || Licensed())
}

// Registry manages the registration, enablement, and query of system capabilities.
type Registry struct {
	mu      sync.RWMutex
	edition string
	caps    map[CapabilityID]CapabilityInfo
}

// NewRegistry creates a capability registry with the given edition name.
func NewRegistry(edition string) *Registry {
	if edition == "" {
		edition = "community"
	}
	return &Registry{
		edition: edition,
		caps:    make(map[CapabilityID]CapabilityInfo),
	}
}

// DefaultRegistry creates a registry with all implemented platform capabilities enabled.
// Enterprise-category capabilities are registered as enabled but only take effect with a valid licence check (see Licensed).
func DefaultRegistry() *Registry {
	r := NewRegistry("community")

	defaults := []CapabilityInfo{
		// Core
		{
			ID:          CapAnalytics,
			Name:        "Data Activity Analytics",
			Description: "ClickHouse analytics dashboards, query drilldowns, and pipeline traces",
			Category:    CategoryCore,
			Enabled:     true,
			Required:    true,
		},
		{
			ID:          CapPolicies,
			Name:        "Security & Ingest Policies",
			Description: "Real-time DB alert policies, AST SQL analysis, and ingestion filtering",
			Category:    CategoryCore,
			Enabled:     true,
			Required:    true,
		},
		{
			ID:          CapAuditLogs,
			Name:        "Audit & System Logs",
			Description: "Comprehensive audit logging, unparsed log queue, and SSE log streaming",
			Category:    CategoryCore,
			Enabled:     true,
			Required:    true,
		},
		{
			ID:          CapReports,
			Name:        "Activity & Compliance Reporting",
			Description: "Built-in database audit reports and scheduled compliance summaries",
			Category:    CategoryCore,
			Enabled:     true,
			Required:    true,
		},
		{
			ID:          CapTopology,
			Name:        "System Topology",
			Description: "Dynamic topology visualization and service discovery mapping",
			Category:    CategoryCore,
			Enabled:     true,
			Required:    true,
		},
		{
			ID:          CapIdentity,
			Name:        "Users & Sign-in",
			Description: "Local users, sessions, password policy, LDAP sign-in and built-in MFA",
			Category:    CategoryCore,
			Enabled:     true,
			Required:    true,
		},
		{
			ID:          CapAlerts,
			Name:        "Alerts",
			Description: "Alert rules, alert inbox, e-mail and webhook notifications",
			Category:    CategoryCore,
			Enabled:     true,
			Required:    true,
		},
		{
			ID:          CapBackup,
			Name:        "Backup",
			Description: "Encrypted, verified backups and restore from backup on a single server",
			Category:    CategoryCore,
			Enabled:     true,
			Required:    true,
		},
		{
			ID:          CapOfflineLicense,
			Name:        "License",
			Description: "Edition, licence file upload and monitored database count",
			Category:    CategoryCore,
			Enabled:     true,
			Required:    true,
		},

		// Canonical Ingest Sources (Strictly 5)
		{
			ID:          CapIngestKinesis,
			Name:        "AWS Kinesis Ingestion",
			Description: "Durable streaming ingestion from AWS Kinesis Data Streams",
			Category:    CategoryEnterprise,
			Enabled:     true,
			Required:    false,
		},
		{
			ID:          CapIngestEventHub,
			Name:        "Azure Event Hub Ingestion",
			Description: "Durable streaming ingestion from Azure Event Hubs via Kafka protocol",
			Category:    CategoryEnterprise,
			Enabled:     true,
			Required:    false,
		},
		{
			ID:          CapIngestFilebeat,
			Name:        "Filebeat / Vector Native Ingest",
			Description: "Native carrier ingestion for MongoDB, Couchbase, and PostgreSQL audit logs",
			Category:    CategoryIngest,
			Enabled:     true,
			Required:    false,
		},
		{
			ID:          CapIngestGuardiumLive,
			Name:        "Guardium SNMP Trap Ingest",
			Description: "Real-time Guardium SNMP LEEF trap reception and normalization",
			Category:    CategoryIngest,
			Enabled:     true,
			Required:    false,
		},
		{
			ID:          CapIngestGuardiumRestore,
			Name:        "Guardium Archive Restore",
			Description: "Manual, verifiable decryption and restoration of Guardium archives (automatic daily restore needs Guardium management)",
			Category:    CategoryIngest,
			Enabled:     true,
			Required:    false,
		},

		// Enterprise Modules
		{
			ID:          CapGuardiumManagement,
			Name:        "Guardium Management",
			Description: "Automatic daily archive restore, instant appliance health, agent/policy/group management and one-click ignore rules",
			Category:    CategoryEnterprise,
			Enabled:     true,
			Required:    false,
		},
		{
			ID:          CapEnterpriseAuth,
			Name:        "Enterprise Identity",
			Description: "SSO (OIDC), separation of duties (access manager) and Guardium account review",
			Category:    CategoryEnterprise,
			Enabled:     true,
			Required:    false,
		},
		{
			ID:          CapAlertDelivery,
			Name:        "Advanced Alert Channels",
			Description: "Slack, Microsoft Teams, PagerDuty and syslog/SIEM forwarding of alerts",
			Category:    CategoryEnterprise,
			Enabled:     true,
			Required:    false,
		},
		{
			ID:          CapDeadMansSwitch,
			Name:        "Carrier Dead Man's Switch",
			Description: "Automated heartbeat watchdog to detect silent carriers or broken pipelines",
			Category:    CategoryEnterprise,
			Enabled:     true,
			Required:    false,
		},
		{
			ID:          CapDisasterRecovery,
			Name:        "Disaster Recovery",
			Description: "Restore drills, DR topology and zone-loss assessment, off-site (SFTP) encrypted log copies",
			Category:    CategoryEnterprise,
			Enabled:     true,
			Required:    false,
		},
		{
			ID:          CapHACluster,
			Name:        "High-Availability Cluster",
			Description: "Run QubeSight on several nodes together with replicated storage and automatic failover",
			Category:    CategoryEnterprise,
			Enabled:     true,
			Required:    false,
		},
		{
			ID:          CapImmutableVault,
			Name:        "Immutable Vault",
			Description: "Lock the cold tier on a separate server (object-locked MinIO or any S3 Object Lock store) and deploy the vault server from the product",
			Category:    CategoryEnterprise,
			Enabled:     true,
			Required:    false,
		},
		{
			ID:          CapAutoUpdate,
			Name:        "Automatic Updates",
			Description: "Check, download and apply signed patches from the QubeSight update channel in a maintenance window (Community and Enterprise since 2.0.140; manual patch upload stays)",
			Category:    CategoryCore,
			Enabled:     true,
			Required:    false,
		},
		{
			ID:          CapScheduledReports,
			Name:        "Scheduled Report Delivery",
			Description: "Scheduled PDF/CSV/link report e-mails and compliance report packs",
			Category:    CategoryEnterprise,
			Enabled:     true,
			Required:    false,
		},
		{
			ID:          CapActiveSensitiveScan,
			Name:        "Active Sensitive-Data Scan",
			Description: "Connect to databases and classify sensitive columns (rule-based log discovery is in Community)",
			Category:    CategoryEnterprise,
			Enabled:     true,
			Required:    false,
		},
		{
			ID:          CapChangeReconciliation,
			Name:        "Change Ticket Reconciliation",
			Description: "Sync approved change tickets (ServiceNow, Jira, REST, CSV) and match database changes to them; unapproved changes raise alerts",
			Category:    CategoryEnterprise,
			Enabled:     true,
			Required:    false,
		},
		{
			ID:          CapSensitiveAIReview,
			Name:        "Sensitive-Data Assistant Review",
			Description: "The assistant reviews discovered sensitive-data findings in batches and scores each one (confidence, verdict, reason)",
			Category:    CategoryEnterprise,
			Enabled:     true,
			Required:    false,
		},
		{
			ID:          CapDataMasking,
			Name:        "Data Masking Manager",
			Description: "Suggest, preview, apply and roll back masking rules with the database's own masking feature; track drift and exemptions",
			Category:    CategoryEnterprise,
			Enabled:     true,
			Required:    false,
		},
		{
			ID:          CapAITickets,
			Name:        "Person Tickets by Mail",
			Description: "Open one ticket per person for suspicious account activity, send it by mail, collect the reply in a thread and classify it with the assistant",
			Category:    CategoryEnterprise,
			Enabled:     true,
			Required:    false,
		},
		{
			ID:          CapExternalLLM,
			Name:        "External Language Models",
			Description: "Connect your own large language model (OpenAI, Anthropic, Azure, Gemini, Mistral, Bedrock, Ollama, OpenAI-compatible); the built-in local model is in Community",
			Category:    CategoryEnterprise,
			Enabled:     true,
			Required:    false,
		},
		{
			ID:          CapMCPServer,
			Name:        "MCP Server",
			Description: "Model Context Protocol endpoint and API keys so external assistants can read (and, with a write key, propose changes to) QubeSight",
			Category:    CategoryEnterprise,
			Enabled:     true,
			Required:    false,
		},
		{
			ID:          CapOrchestration,
			Name:        "Orchestration",
			Description: "Agents, flows and automations with run history, approvals and one-click proposals",
			Category:    CategoryEnterprise,
			Enabled:     true,
			Required:    false,
		},
		{
			ID:          CapEntitlements,
			Name:        "Entitlement Inventory",
			Description: "Snapshots of database users, roles and privileges with drift and over-privilege review",
			Category:    CategoryEnterprise,
			Enabled:     true,
			Required:    false,
		},
		{
			ID:          CapReportAlerts,
			Name:        "Report-Based Alerts",
			Description: "Raise an alert when a saved report's result crosses a threshold",
			Category:    CategoryEnterprise,
			Enabled:     true,
			Required:    false,
		},
		{
			ID:          CapAuditExport,
			Name:        "Audit Export & Evidence Pack",
			Description: "Export the product audit trail and download the signed evidence pack",
			Category:    CategoryEnterprise,
			Enabled:     true,
			Required:    false,
		},
	}

	for _, d := range defaults {
		r.Register(d)
	}

	return r
}

// Edition returns the deployment edition: "enterprise" only while the licence check reports a valid Enterprise licence, otherwise "community".
func (r *Registry) Edition() string {
	if Licensed() {
		return "enterprise"
	}
	return "community"
}

// Register adds or updates a capability in the registry.
func (r *Registry) Register(info CapabilityInfo) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.caps[info.ID] = info
}

// IsEnabled checks whether a given capability is enabled.
func (r *Registry) IsEnabled(id CapabilityID) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	c, ok := r.caps[id]
	return ok && effective(c)
}

// SetEnabled enables or disables a capability. Required capabilities cannot be disabled.
func (r *Registry) SetEnabled(id CapabilityID, enabled bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	c, ok := r.caps[id]
	if !ok {
		return fmt.Errorf("capability %q not found", id)
	}
	if c.Required && !enabled {
		return fmt.Errorf("capability %q is required and cannot be disabled", id)
	}
	c.Enabled = enabled
	r.caps[id] = c
	return nil
}

// Get returns the info for a specific capability.
func (r *Registry) Get(id CapabilityID) (CapabilityInfo, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	c, ok := r.caps[id]
	c.Enabled = ok && effective(c)
	return c, ok
}

// GetAll returns a slice of all registered capabilities.
func (r *Registry) GetAll() []CapabilityInfo {
	r.mu.RLock()
	defer r.mu.RUnlock()
	list := make([]CapabilityInfo, 0, len(r.caps))
	for _, c := range r.caps {
		c.Enabled = effective(c)
		list = append(list, c)
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].ID < list[j].ID
	})
	return list
}

// ToMap returns a map of capability ID to boolean enabled state.
func (r *Registry) ToMap() map[CapabilityID]bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	m := make(map[CapabilityID]bool, len(r.caps))
	for id, c := range r.caps {
		m[id] = effective(c)
	}
	return m
}
