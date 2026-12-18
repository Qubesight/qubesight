// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"net/http"
	"sort"
	"strings"
)

// Decision is the result of a role-based decision on a request.
type Decision struct {
	Allowed bool
	Code    string
	// Message is the text that goes to the API in a 403 response (clients may look at it; it does not change).
	Message string
	// MessageTR / MessageEN are the bilingual form of the same reason shown in the UI (role matrix etc.).
	MessageTR string
	MessageEN string
}

var allow = Decision{Allowed: true}

// deny returns the reason together with the API text (msg) and its Turkish/English counterparts for the UI.
func deny(msg, tr, en string) Decision {
	return Decision{Code: "forbidden", Message: msg, MessageTR: tr, MessageEN: en}
}

// Denial reasons: the API text and its bilingual display.
const (
	msgAdminRequired = "Action requires administrator privileges"
	trAdminRequired  = "Bu işlem yönetici yetkisi gerektirir"
)

func denyAdminRequired() Decision { return deny(msgAdminRequired, trAdminRequired, msgAdminRequired) }

// accessManagerAllowed: the access_manager role (account management) can reach only these endpoints; the data, configuration,
// report and alarm endpoints are closed (separation of duties).
func accessManagerAllowed(method, path string) bool {
	switch {
	case path == "/api/v1/auth/me", path == "/api/v1/auth/logout", path == "/api/v1/auth/change-password":
		return true
	case method == http.MethodGet && (path == "/api/v1/auth/password-policy" || path == "/api/v1/system/time-zone" ||
		path == "/api/v1/system/capabilities" || path == "/api/v1/docs/openapi.json"):
		return true // read-only metadata of the UI shell (password requirements, time zone, enabled modules) and the API document
	case IAMPath(path):
		return true
	case strings.HasPrefix(path, "/api/v1/assurance/identity/"):
		return true // the detailed authorisation of write operations is in the handler
	case method == http.MethodGet && path == "/api/v1/assurance/audit/events":
		return true // only account/identity categories (the handler filters)
	}
	return false
}

// Decide decides whether the role can make the (method, path) request. Both the middleware and the role
// matrix evidence use the same function; so the evidence reflects the same rule as the real implementation.
func Decide(role Role, perms []string, method, path string, sod SoDPolicy) Decision {
	role = NormalizeRole(role)
	switch role {
	case RoleAdmin, RoleAnalyst, RoleDBA, RoleAuditor, RoleAccessManager:
	default:
		return deny("Unrecognized role", "Tanınmayan rol", "Unrecognized role")
	}
	mutation := method == http.MethodPost || method == http.MethodPut || method == http.MethodDelete || method == http.MethodPatch

	// Changing the password and managing one's own two-step verification (EE-15): every authenticated role (auditor and access_manager included) can do it for their own account.
	// Personal MCP API keys are for one's own account too (auditor included; the handler rejects access_manager: no data read permission).
	// Assistant chat sessions are personal too (it lists, opens and deletes only its own sessions; auditor included). The handler rejects access_manager.
	// Ending the session is open to every role as well: even though the auditor/viewer is read-only they must be able to end their own session (otherwise logout gives 403,
	// the UI returns to /login but the server session stays open).
	if path == "/api/v1/auth/logout" || path == "/api/v1/auth/change-password" || MFASelfServicePath(path) || MCPKeySelfServicePath(path) || AssistantSessionSelfServicePath(path) || UserPreferencePath(path) {
		return allow
	}

	// 0. access_manager: izin listesi.
	if role == RoleAccessManager {
		if !accessManagerAllowed(method, path) {
			m := "hesap yöneticisi rolü yalnızca hesap ve rol yönetimine yetkilidir (görev ayrılığı)"
			return deny(m, m, "The access manager role is authorized only for account and role management (segregation of duties)")
		}
		return allow
	}

	// 5. The auditor/viewer is read-only. Running a report is POST but does not change data (it only reads): the auditor can run reports;
	// export still requires reports:export under rule 6.4 below.
	// Deliberately NOT admitted (they store state): POST /api/v1/analysis/ask (role matrix) and POST /api/v1/assurance/groups/{id}/review
	// (marking sensitive-group members reviewed); see auditorClosedPosts / postRoleExemptions in internal/api/rbac_post_roles_test.go.
	if mutation && role == RoleAuditor && !reportExecutePath(method, path) && !readOnlyRPCPath(method, path) && !complianceRunPath(method, path) {
		return deny("Auditor/Viewer role cannot perform mutations", "Denetçi/izleyici rolü değişiklik yapamaz", "Auditor/Viewer role cannot perform mutations")
	}

	// 4. Account management endpoints (separation of duties).
	if mutation && IAMPath(path) {
		if role == RoleAdmin && sod.Enforce {
			m := "görev ayrılığı politikası: hesap ve oturum yönetimi hesap yöneticisi rolüne ayrılmıştır"
			return deny(m, m, "Segregation-of-duties policy: account and session management is reserved to the access manager role")
		}
		if role != RoleAdmin {
			return denyAdminRequired()
		}
	}

	// 4b. Only access_manager can change the separation of duties policy (the admin cannot turn it off when it is mandatory).
	if mutation && path == "/api/v1/assurance/identity/sod-policy" {
		if role == RoleAdmin && sod.Enforce {
			m := "görev ayrılığı politikası zorunluyken yalnızca hesap yöneticisi değiştirebilir"
			return deny(m, m, "While the segregation-of-duties policy is enforced, only an access manager can change it")
		}
		if role != RoleAdmin {
			return denyAdminRequired()
		}
	}

	// 6.1 Administrator-only endpoints.
	if strings.HasPrefix(path, "/api/v1/admin/") ||
		path == "/api/v1/system/ingest-allowlist" || strings.HasPrefix(path, "/api/v1/system/ingest-allowlist/") || // source IP allow list of the log ingest endpoints (read included)
		(mutation && (path == "/api/v1/license" || strings.HasPrefix(path, "/api/v1/license/") ||
			path == "/api/v1/guardium/rollback" ||
			path == "/api/v1/system/vector-config")) { // raw Vector configuration: redefines the pipeline that parses all monitored traffic
		if role != RoleAdmin {
			return denyAdminRequired()
		}
	}
	// 6.2 Container logs: the auditor cannot watch.
	if (strings.HasPrefix(path, "/api/v1/system/logs") || strings.HasPrefix(path, "/api/v1/worker/logs")) && role == RoleAuditor {
		return deny("Auditor role cannot stream raw infrastructure logs", "Denetçi rolü ham altyapı günlüklerini izleyemez", "Auditor role cannot stream raw infrastructure logs")
	}
	// 6.3 Restore: the auditor cannot; non-administrators need restore:trigger.
	if strings.HasPrefix(path, "/api/v1/guardium/restore/") && mutation {
		if role == RoleAuditor {
			return deny("Auditor role cannot perform restore actions", "Denetçi rolü geri yükleme işlemi yapamaz", "Auditor role cannot perform restore actions")
		}
		if role != RoleAdmin && !hasPermission(perms, string(ActionTriggerRestore)) {
			return deny("Action requires explicit 'restore:trigger' permission", "Bu işlem açık 'restore:trigger' izni gerektirir", "Action requires explicit 'restore:trigger' permission")
		}
	}
	// 6.4 Report export (including the server-side export of the Guardium report screen).
	// The CSV of sensitive data findings is an export too (up to 200 thousand rows; values masked, their places and rules open).
	// The CSV of the session timeline (2.0.139) is an export too (all statements of the session; recognised sensitive values masked).
	// The permission inventory CSV (2.0.139) is an export too: the list of accounts, roles and permissions.
	if path == "/api/v1/system/reports/export" || (mutation && path == "/api/v1/guardium/reports/export/prepare") || path == "/api/v1/assurance/sensitive/findings/export" ||
		path == "/api/v1/analysis/session-timeline/export" || path == "/api/v1/assurance/entitlements/export" {
		if role != RoleAdmin && !hasPermission(perms, string(ActionExportReports)) {
			return deny("Exporting reports requires explicit 'reports:export' permission", "Rapor dışa aktarmak açık 'reports:export' izni gerektirir", "Exporting reports requires explicit 'reports:export' permission")
		}
	}
	// 6.4b A scheduled report delivery can carry report data outside the organisation by e-mail: defining, changing, deleting and "Send now"
	// require the same permission as export (administrator or reports:export). The preview (the delivery times after the calendar) carries no data.
	if mutation && strings.HasPrefix(path, "/api/v1/reports/deliveries") && path != "/api/v1/reports/deliveries/preview" {
		if role != RoleAdmin && !hasPermission(perms, string(ActionExportReports)) {
			return deny("Scheduling report deliveries requires explicit 'reports:export' permission", "Rapor gönderimi zamanlamak açık 'reports:export' izni gerektirir", "Scheduling report deliveries requires explicit 'reports:export' permission")
		}
	}
	// 6.5 Product and integration configuration is open only to the administrator; the analyst/DBA works with data (runs reports, acknowledges alarms),
	// and does not change settings. Only modifying requests are affected: reads stay with the rules above.
	if mutation && role != RoleAdmin {
		if ConfigMutationPath(path) {
			return deny("Bu ayarı yalnız yönetici değiştirebilir (Action requires administrator privileges)", "Bu ayarı yalnız yönetici değiştirebilir", "Only an administrator can change this setting")
		}
		// Reinstalling the Guardium policy: the administrator or the explicit 'policies:reinstall' permission (the handler applies the same rule).
		if path == "/api/v1/guardium/policies/reinstall" && !hasPermission(perms, string(ActionReinstallPolicy)) {
			return deny("Action requires explicit 'policies:reinstall' permission", "Bu işlem açık 'policies:reinstall' izni gerektirir", "Action requires explicit 'policies:reinstall' permission")
		}
	}
	return allow
}

// configAdminPaths: the exact paths whose modifying requests (POST/PUT/PATCH/DELETE) are open only to the administrator.
var configAdminPaths = map[string]bool{
	"/api/v1/system/time-zone":                           true, // product-wide display time zone
	"/api/v1/assets":                                     true, // monitored database inventory
	"/api/v1/system/reports":                             true, // shared report definition/template catalog (running, /execute, stays with the analyst)
	"/api/v1/system/reports/restore-builtins":            true, // adds deleted built-in templates back to the catalog
	"/api/v1/system/reports/create":                      true, // adds a single report definition (Ask AI / MCP)
	"/api/v1/assistant/org-instructions":                 true, // organisation instructions (text appended to the end of assistant prompts)
	"/api/v1/assistant/org-instructions/preview":         true, // organisation instruction preview (calls the large model)
	"/api/v1/guardium/reports/params":                    true, // the saved filter/column/view definition of a report for everyone (not personal)
	"/api/v1/system/policies":                            true, // system (parsing/classification) rules
	"/api/v1/system/policies/reprocess":                  true, // reprocesses past events with the rules
	"/api/v1/system/unparsed/discard":                    true, // deletes lines from the unrecognised logs queue (does not create a rule)
	"/api/v1/system/unparsed/reevaluate":                 true, // re-evaluates the unrecognised logs queue with the built-in parsers (background job)
	"/api/v1/system/unparsed/span-regex":                 true, // a parsing expression from the selected fields (rule wizard; it does not change anything, but it is the administrator's flow only)
	"/api/v1/system/unparsed/ai-parse":                   true, // AI suggestion for an unrecognised log pattern (calls the language model; does not save)
	"/api/v1/guardium/settings":                          true, // Guardium entegrasyonu (CM, kimlik bilgileri)
	"/api/v1/guardium/bootstrap":                         true,
	"/api/v1/guardium/tls":                               true, // Guardium certificate trust (verification mode, organisation CA)
	"/api/v1/guardium/tls/peer":                          true, // reads the certificate presented by the registered CM (outbound connection)
	"/api/v1/guardium/ingest/mode":                       true,
	"/api/v1/guardium/smtp":                              true,
	"/api/v1/guardium/health/engine-config":              true,
	"/api/v1/guardium/health/agents/delete":              true, // deletes an inactive S-TAP from Guardium (the handler requires the administrator too)
	"/api/v1/guardium/health/snmp/community":             true,
	"/api/v1/guardium/health/buffer-usage":               true, // starts Buff Usage Monitor collection on the appliances (the handler requires the administrator too)
	"/api/v1/guardium/health/buffer-usage/import-status": true, // rolls back the import cursor and imports again (the handler requires the administrator too)
	"/api/v1/guardium/restore/envs":                      true, // archive source environments (server, credentials)
	"/api/v1/guardium/restore/envs/test":                 true,
	"/api/v1/guardium/restore/paths/discover":            true,
	"/api/v1/ingest/slowlogs":                            true, // slow operation log / duration line keys, PostgreSQL log_line_prefix (2.0.101)
	"/api/v1/assurance/cluster/archive/move":             true, // moves the archive to the witness / the company S3, rolls it back, removes the old store (2.0.140; the handler asks for the password too)
	"/api/v1/assurance/cluster/rerender":                 true, // regenerates the cluster node files, recreates the application services (2.0.139; the handler requires the administrator too)
	"/api/v1/assurance/cluster/vip-health":               true, // recreates keepalived on the cluster nodes with the new health check (2.0.141; the handler requires the administrator and the password too)
}

// configAdminPrefixes: all modifying requests under these prefixes are open only to the administrator.
var configAdminPrefixes = []string{
	"/api/v1/ingest/policies",    // ingest policies (add/delete/enable/import from Guardium)
	"/api/v1/filebeat/",          // Filebeat ingest settings
	"/api/v1/eventhub/",          // Azure Event Hub integrations
	"/api/v1/kinesis/",           // AWS Kinesis integrations
	"/api/v1/cloudwatch-logs/",   // AWS CloudWatch Logs direct read (the test and group discovery go to AWS with the registered identity)
	"/api/v1/guardium/snmp/",     // applying the SNMP trap setting to the appliances / test trap
	"/api/v1/guardium/groups",    // Guardium groups and their members, sync
	"/api/v1/guardium/policies/", // policy rules/actions, sync, conflict resolution (reinstall is separate: policies:reinstall)
}

// ConfigMutationPath says whether a modifying request to path counts as product/integration configuration
// (administrator only). Guardium policy reinstall (policies:reinstall), the ignore flow and restore from the archive
// (restore:trigger) are evaluated separately with their own rules.
func ConfigMutationPath(path string) bool {
	if configAdminPaths[path] || path == "/api/v1/guardium/policies" {
		return true
	}
	if path == "/api/v1/guardium/policies/reinstall" {
		return false
	}
	for _, p := range configAdminPrefixes {
		if strings.HasPrefix(path, p) {
			return true
		}
	}
	return false
}

// ConfigMutationRoutes gives, in order, the exact paths and prefixes that ConfigMutationPath counts as administrator changes. Self-audit
// must record every modifying request to these paths; the test in the api package verifies this with this list.
func ConfigMutationRoutes() (paths, prefixes []string) {
	paths = append(paths, "/api/v1/guardium/policies")
	for p := range configAdminPaths {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	prefixes = append(prefixes, configAdminPrefixes...)
	sort.Strings(prefixes)
	return paths, prefixes
}

// reportExecutePath: the report run endpoints (POST but read-only).
// readOnlyRPCPath: endpoints called with POST that only read (MCP: all its tools are read-only, per-tool authorisation is in the handler; Investigate: evidence + evaluation).
func readOnlyRPCPath(method, path string) bool {
	// Ask AI (/api/v1/analysis/chat): runs the MCP tools with the identity of the user in the session; every tool is additionally checked with this decision.
	if method != http.MethodPost {
		return false
	}
	// 2.0.119: explain an alarm with AI (only reads like Investigate, calls the model) and the masked sample of the sensitive data queue (computed on demand
	// from saved expressions, not stored): the handlers allow the auditor, so the middleware must too.
	if path == "/api/v1/assurance/sensitive/ai-review/samples" {
		return true
	}
	if rest, ok := strings.CutPrefix(path, "/api/v1/assurance/alerts/"); ok {
		id, tail, found := strings.Cut(rest, "/")
		return found && tail == "explain" && id != ""
	}
	switch path {
	case MCPPath, "/api/v1/analysis/investigate", "/api/v1/analysis/chat",
		// Notification template preview: renders the given templates with a sample alert; nothing is sent or saved.
		"/api/v1/assurance/notifications/templates/preview",
		// Ticket settings: shows the name forms a normalisation rule produces; nothing is saved.
		"/api/v1/person-tickets/settings/try-name":
		return true
	}
	return false
}

// complianceRunPath: Audit -> Compliance report: starting and cancelling a run (2.0.119). The run reads the monitored data and writes only its own report record;
// it is the auditor's main job. Deletion and the retention setting are NOT in this scope (administrator only; the handler requires it too).
func complianceRunPath(method, path string) bool {
	if method != http.MethodPost {
		return false
	}
	const base = "/api/v1/assurance/compliance/runs"
	if path == base {
		return true
	}
	rest, ok := strings.CutPrefix(path, base+"/")
	if !ok {
		return false
	}
	id, tail, ok := strings.Cut(rest, "/")
	// cancel: cancel the run; notes: reviewer note; bundle: generate the evidence bundle of an old run now; rule-summary: finish with the rule summary without waiting for the model
	// (all are the auditor's job, they write only their own record; the handler allows whoever started the run or the administrator).
	return ok && (tail == "cancel" || tail == "notes" || tail == "bundle" || tail == "rule-summary") && id != "" && !strings.Contains(id, "/")
}

func reportExecutePath(method, path string) bool {
	return method == http.MethodPost && (path == "/api/v1/system/reports/execute" || path == "/api/v1/guardium/reports/execute")
}

// UserPreferencePath: the person's own UI preferences (/api/v1/me/preferences/{key}; e.g. dashboard layout). The row belongs to the user in the session,
// it is not a product setting; so every role, auditor and account manager included, can write.
func UserPreferencePath(path string) bool { return strings.HasPrefix(path, "/api/v1/me/preferences/") }

// AssistantSessionSelfServicePath: the person's own Assistant chat sessions (/api/v1/assistant/sessions...). Sessions are filtered by user name;
// deletion removes only their own chat (the audit record stays), so the auditor's "cannot make changes" rule is not applied here.
func AssistantSessionSelfServicePath(path string) bool {
	return path == "/api/v1/assistant/sessions" || strings.HasPrefix(path, "/api/v1/assistant/sessions/")
}
