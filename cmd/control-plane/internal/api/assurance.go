// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/capabilities"
	"github.com/qubesight/control-plane/internal/directory"
	"github.com/qubesight/control-plane/internal/dirsync"
	"github.com/qubesight/control-plane/internal/license"

	"github.com/qubesight/control-plane/internal/db"
)

// Assurance brings together the components of the "Assurance Center" (self-audit, notification, alarm, sensitive data, integrity, backup/DR,
// identity and separation of duties).
type Assurance struct {
	// infraNote / patchProxy: the standing notice of "Update infrastructure" (infra_notice.go) and the proxy to this server's update service it reads from.
	infraNote  infraNoticeCache
	patchProxy *patchAdmin
	// vectorPrep renders and installs this release's Vector configuration for the Vector step of "Update infrastructure" (infra_vector_prepare.go, D10).
	vectorPrep vectorPreparer
	// minioWatch follows the local MinIO swap of the update service (infra_minio_local.go); appCtx is the context of Start (the job outlives the request).
	minioWatch   minioWatch
	appCtx       context.Context
	moveSkipCaps bool      // only -cluster-archive-move (operator tool): the licence check is skipped
	jobsMgr      aiJobsMgr // AI jobs (ai_jobs.go)
	GM           *GuardiumManager
	Audit        *AuditService
	Notify       *NotifyService
	Sensitive    *SensitiveService
	Scan         *ScanService // hassas veri tarama (nil olabilir)
	LogMine      *LogMiner    // sensitive data discovery from the logs (may be nil)
	// reclass: background reclassification after a false alarm / rule edit (a single job; consecutive requests merge).
	reclass    reclassState
	Alerts     *AlertEngine
	Identity   *IdentityService
	ColdTier   *ColdTierService // hot/cold tier: 10-minute block transfer to the locked (WORM) store and verification
	Backup     *BackupService
	DR         *DRService
	Ignore     *IgnoreService          // excess Guardium activity -> ignore suggestion and action links (EE-13)
	Lifecycle  *LifecycleService       // data lifecycle: retention period and disk protection (EE-21)
	Deliveries *ReportDeliveryService  // scheduled report delivery (Reports > Deliveries)
	Analysis   *AnalysisService        // analysis engine: SQL patterns and the embedded embedding model (Threat Analytics)
	Assistant  *AssistantService       // Q&A assistant (local language model: turns the question into a query plan)
	SIEM       *SIEMService            // forwarding of DB activity events to SIEM (Splunk HEC / syslog)
	Changes    *ChangeService          // change record (ticket) compliance: record sync + matching of change events (Enterprise)
	SensReview *SensitiveReviewService // Sensitive Data > Assistant analysis: bulk review of findings with the language model (Enterprise, 2.0.100)
	DirSync    *dirsync.Service        // Person sync sources from the database (2.0.122)
	Directory  *directory.Store        // Account directory: database account -> person (2.0.119; Resolver contract internal/directory)
	Masking    *MaskingService         // Sensitive Data > Masking: suggest/preview/apply/undo the DB's own mask, drift tracking (Enterprise, 2.0.101)
	Agents     *AgentService           // 2.0.139 job agents (agents.go)
	Flows      *FlowService            // 2.0.139 flows: chained automations (flows.go)
	// Entitlements: the database entitlement inventory (2.0.139, Enterprise; docs/ENTITLEMENT_INVENTORY.md).
	Entitlements *EntitlementService
	// ExplainPrefill: preparing the alarm explanation in advance in the background (2.0.139; alert_explain_prefill.go). Off by default.
	ExplainPrefill *explainPrefillService
	Briefing       *BriefingService // good-morning summary: a short summary of the system's last 24 hours every morning (set up by RegisterBriefingRoutes)

	// PersonTickets: ticket to a person (Enterprise ai_tickets, 2.0.119): an e-mail to the person for suspicious account activity, a response link, an AI evaluation.
	PersonTickets *PersonTicketService
	// Automations: Automations (Enterprise ai_tickets, 2.0.124): activity on a sensitive table -> change record check -> ticket to the person.
	Automations *AutomationService

	// ReportAlerts: report alarms (Reports > "Alarm on this", Alarms > "Report alarms"; 2.0.124).
	ReportAlerts *ReportAlertService

	// licenseOver: licence scope exceeded (license_over.go; SetLicenseOver). nil = no check.
	licenseOver func(context.Context) *license.OverEntitlement

	// zones applies the zone/role assignment to the components (from the DR settings).
	zones func([]Component)

	cache assuranceCaches // read model caches (off if TTL=0)

	storeMu   sync.Mutex
	storeSnap storeSnapshot // a short-lived copy of the store settings (assurance_stores.go)

	started bool
	mux     *http.ServeMux // for the role matrix probe
	capReg  *capabilities.Registry
	// channel: the auto-update controller (update_channel.go); channelRun: there is an update service on this node, the loop runs here.
	channel    *updateChannel
	channelRun bool
}

// SetAuthStore connects the identity governance service to the session store.
func (a *Assurance) SetAuthStore(store *auth.SessionStore) {
	a.Identity = &IdentityService{a: a, store: store}
}

// NewAssurance creates the components (does not start them).
func NewAssurance(gm *GuardiumManager) *Assurance {
	a := &Assurance{GM: gm, cache: defaultAssuranceCaches()}
	db := gm.getDB
	a.Audit = NewAuditService(db)
	gm.SetAuditSink(a.Audit.Enqueue) // Guardium events (SSH host key pinning) are written to the self-audit
	a.Notify = NewNotifyService(db, a.Audit)
	a.PersonTickets = NewPersonTicketService(a)
	a.Automations = NewAutomationService(a)
	a.Sensitive = NewSensitiveService(gm)
	a.Scan = NewScanService(a)
	a.Sensitive.scan = a.Scan
	a.LogMine = NewLogMiner(a)
	a.Sensitive.logmine = a.LogMine
	a.Alerts = NewAlertEngine(gm, a.Notify, a.Audit, a.Sensitive)
	a.Alerts.assurance = a
	a.Alerts.PublicURLFn = a.personTicketBaseURL // the same resolver: the public address in Settings, otherwise QUBESIGHT_PUBLIC_URL
	a.ColdTier = NewColdTierService(a)
	gm.ColdSource = a.ColdTier.SourceSQL
	gm.ColdPrune = a.ColdTier.PruneDays
	gm.HotCutoff = a.ColdTier.enabledHotCutoff
	a.Backup = NewBackupService(a)
	a.DR = NewDRService(a)
	a.Ignore = NewIgnoreService(a)
	a.Lifecycle = NewLifecycleService(a)
	a.Notify.ActionResolver = a.Ignore.resolveActions
	a.Analysis = NewAnalysisService(a)
	a.Assistant = NewAssistantService(a)
	a.SIEM = NewSIEMService(a)
	a.Changes = NewChangeService(a)
	a.SensReview = NewSensitiveReviewService(a)
	a.Masking = NewMaskingService(a)
	a.Entitlements = NewEntitlementService(a)
	a.Directory = directory.NewStore(a.pg)
	a.Agents = NewAgentService(a) // 2.0.139 job agents: set up before Start (the endpoints are connected in RegisterAIHubRoutes)
	a.Flows = NewFlowService(a, a.Agents)
	a.ExplainPrefill = newExplainPrefill(a)
	// new alarm -> alarm-triggered agents are queued + explanation prefill is woken (connected before the alarm engine starts)
	a.Alerts.onNewAlert = func(ctx context.Context, rule AlertRule, al Alert) {
		a.Agents.onAlert(ctx, rule, al)
		a.Flows.onAlert(ctx, rule, al)
		a.ExplainPrefill.onAlert(ctx, rule, al)
	}
	a.Deliveries = NewReportDeliveryService(a) // set up before Start: Register*Routes is called AFTER Start in main.go, if set up late the loop would never start (2.0.124)
	a.ReportAlerts = NewReportAlertService(a)  // set up before Start: the scheduler starts before the routes are registered (2.0.124)
	a.DirSync = a.newDirSync()
	a.wireDirectoryNorm()
	return a
}

// Start starts the background loops and connects the authentication/request hooks.
func (a *Assurance) Start(ctx context.Context) {
	if a.started {
		return
	}
	a.started = true
	a.appCtx = ctx
	a.resumeMinioAtStart(ctx)       // a local MinIO swap the previous process was in the middle of is continued
	a.StartCommandOverrideSync(ctx) // command group assignments (2.0.100): read-time expressions and summaries are built with this table
	// Self-audit disk spool: the control-plane's durable state volume (SECRETS_DIR, present on single-server installs and cluster nodes). Without it
	// records are kept in memory only and the backlog alert comes sooner (AuditService.BacklogAlertAfter).
	if dir := strings.TrimSpace(os.Getenv("SECRETS_DIR")); dir != "" {
		_ = a.Audit.EnableSpool(filepath.Join(dir, "audit-spool"), 0)
	}
	a.Audit.Start(ctx)
	a.Notify.Start(ctx)
	a.Sensitive.Start(ctx)
	if a.Scan != nil {
		a.Scan.Start(ctx)
	}
	if a.LogMine != nil {
		a.LogMine.Start(ctx)
	}
	a.Alerts.Start(ctx)
	a.startLoginHeartbeat(ctx) // login heartbeat trials (single in the cluster; login_heartbeat.go)
	a.Ignore.Start(ctx)
	a.ColdTier.Start(ctx)
	a.Backup.Start(ctx)
	a.startDisasterRestoreJob(ctx) // the ClickHouse part of the disaster restore (continued if left half-done)
	a.Lifecycle.Start(ctx)
	a.StartWitnessRefresh(ctx)
	a.SIEM.Start(ctx)
	if a.Changes != nil {
		a.Changes.Start(ctx)
	}
	if a.Analysis != nil {
		a.Analysis.Start(ctx)
	}
	if a.Assistant != nil {
		a.Assistant.Start(ctx)
	}
	if a.ExplainPrefill != nil {
		a.ExplainPrefill.Start(ctx)
	}
	if a.Deliveries != nil {
		a.Deliveries.Start(ctx)
	}
	if a.ReportAlerts != nil {
		a.ReportAlerts.Start(ctx)
	}
	if a.PersonTickets != nil {
		a.PersonTickets.Start(ctx)
	}
	if a.Automations != nil {
		a.Automations.Start(ctx)
	}
	if a.Agents != nil {
		a.Agents.Start(ctx)
	}
	if a.Flows != nil {
		a.Flows.Start(ctx)
	}
	if a.DirSync != nil {
		a.DirSync.Start(ctx)
	}
	if a.SensReview != nil {
		a.SensReview.Start(ctx)
	}
	if a.Masking != nil {
		a.Masking.Start(ctx)
	}
	if a.Entitlements != nil {
		a.Entitlements.Start(ctx)
	}
	a.startScorecardWarmer(ctx)
	a.startInstallHealthBeat(ctx) // 2.0.140: whether the installation directory or the attached configuration paths are lost (install_health_state.go)
	a.startImageDriftBeat(ctx)    // if there is an update service on this node: a container running with an image different from the configuration (per-node alarm)
	a.startVectorConfigBeat(ctx)  // whether this node's Vector loaded the configuration on disk (per-node alarm state)
	a.startClusterJobs(ctx)       // HA cluster background jobs (Enterprise, ha_cluster): assurance_cluster_routes_ee.go; not in Community
	auth.SetAuditSink(func(c context.Context, e auth.Event) { a.Audit.Enqueue(authEventToAudit(e)) })
	auth.SetRequestHook(a.requestHook)
	a.Audit.Enqueue(AuditEvent{Category: AuditCatSystem, Action: "control_plane_started", Actor: "system", ActorRole: "system", AuthMethod: "system",
		Details: map[string]any{"pid": strconv.Itoa(osGetpid())}})
}

// Shutdown writes the queued self-audit events.
func (a *Assurance) Shutdown(ctx context.Context) {
	a.Audit.Enqueue(AuditEvent{Category: AuditCatSystem, Action: "control_plane_stopping", Actor: "system", ActorRole: "system", AuthMethod: "system"})
	fctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_ = a.Audit.Flush(fctx)
}

func authEventToAudit(e auth.Event) AuditEvent {
	return AuditEvent{Category: e.Category, Action: e.Action, Outcome: e.Outcome, Severity: e.Severity, Actor: e.Actor, ActorRole: e.ActorRole,
		AuthMethod: e.AuthMethod, SourceIP: e.IP, UserAgent: e.UserAgent, TargetType: e.TargetType, TargetID: e.TargetID, RequestID: e.RequestID,
		HTTPMethod: e.Method, HTTPPath: e.Path, HTTPStatus: e.Status, Details: e.Details}
}

// ---- request-level audit ----

var readOnlyPostPrefixes = []string{
	"/api/v1/guardium/reports/execute", "/api/v1/system/reports/execute", "/api/v1/system/reports/suggest",
	"/api/v1/guardium/reports/count", "/api/v1/guardium/restore/progress", "/api/v1/guardium/restore/scan/progress",
	"/api/v1/auth/", "/api/v1/internal/", "/api/v1/guardium/recheck",
}

// readOnlyPostPaths: the EXACT paths of POST endpoints counted as read-only. Not a prefix: under "/api/v1/guardium/health"
// engine-config, snmp/community, buffer-usage and buffer-usage/import-status change the device setting and must be recorded (SEC-02 #15).
var readOnlyPostPaths = map[string]bool{
	"/api/v1/guardium/health/refresh": true, // asks the worker for an immediate health round; changes no setting
	// Previews and dry runs: they compute a result from the request body and change nothing, so they are reads, not configuration
	// changes (2.0.139 rc1: hundreds of "... (preview) created" records). Previews that write their own record keep it.
	"/api/v1/system/policies/preview":                   true, // parse-rule wizard: tries a rule on sample lines
	"/api/v1/system/policies/simulate":                  true, // classifies one SQL statement
	"/api/v1/assurance/notifications/templates/preview": true, // renders templates with a sample alert
	"/api/v1/reports/deliveries/preview":                true, // next run times and file names of a delivery
	"/api/v1/assurance/alert-rules/preview":             true, // what a rule draft would match
	"/api/v1/assurance/report-alerts/preview":           true, // schedule preview of a report alert
	"/api/v1/automations/preview-config":                true, // what an automation draft would pick up
	"/api/v1/person-tickets/settings/try-name":          true, // name forms of a normalisation rule
	"/api/v1/assurance/cluster/rerender/preview":        true, // per-node plan of a re-render; writes no node file (it may record a generation the nodes already run: its own audit record)
	"/api/v1/assurance/cluster/vip-health/preview":      true, // per-node facts and verdict of the virtual IP health-check update; writes nothing
	"/api/v1/admin/infra-update/preview":                true, // plan of the infrastructure update: reads the servers, restarts nothing (it may record a generation the nodes already run: its own audit record)
	"/api/v1/assurance/cluster/archive/move/plan":       true, // read-only plan of an archive move (sizes, objects, checks); writes nothing
	"/api/v1/guardium/ignore/dry-run":                   true, // noise detector with draft thresholds; suggests nothing, sends nothing
	// Admin-only (auth.ConfigMutationPath decides who may call it) but a preview: answers a sample question with the draft text and saves
	// nothing. The model call itself is recorded by the assistant (assistant_chat); there is no configuration change to record.
	"/api/v1/assistant/org-instructions/preview": true,
	"/api/v1/flows/draft":                        true, // model drafts a flow from a sentence; nothing is saved (recorded as flow_draft_requested)
	"/api/v1/agents/draft":                       true, // model drafts an agent from a sentence; nothing is saved (recorded as agent_draft_requested)
	"/api/v1/assurance/sensitive/rules/test":     true, // classification rule "Try": matches a draft rule against sample values; stores nothing
}

// readOnlyPostPatterns: read-only POST routes with a path parameter ({id} = one path segment).
var readOnlyPostPatterns = []string{
	"/api/v1/automations/{id}/preview",             // what a saved automation would pick up now
	"/api/v1/assurance/masking/rules/{id}/preview", // SQL a masking rule would run; the masking history keeps its own "preview" entry
}

// readOnlyPost tells whether a successful POST to path is a read (no generic self-audit record).
func readOnlyPost(path string) bool {
	if hasAnyPrefix(path, readOnlyPostPrefixes) || readOnlyPostPaths[path] {
		return true
	}
	for _, p := range readOnlyPostPatterns {
		if pathMatchesPattern(p, path) {
			return true
		}
	}
	return false
}

// pathMatchesPattern matches a ServeMux-style pattern where "{x}" stands for exactly one non-empty segment.
func pathMatchesPattern(pattern, path string) bool {
	ps, xs := strings.Split(pattern, "/"), strings.Split(path, "/")
	if len(ps) != len(xs) {
		return false
	}
	for i := range ps {
		if strings.HasPrefix(ps[i], "{") && strings.HasSuffix(ps[i], "}") {
			if xs[i] == "" {
				return false
			}
			continue
		}
		if ps[i] != xs[i] {
			return false
		}
	}
	return true
}

var sensitiveReadPrefixes = []string{
	"/api/v1/assurance/audit/events", "/api/v1/assurance/audit/export", "/api/v1/assurance/evidence", "/api/v1/assurance/audit/verify",
	"/api/v1/guardium/reports/export/download",
}

func hasAnyPrefix(path string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(path, p) {
			return true
		}
	}
	return false
}

func isMutationMethod(m string) bool {
	return m == http.MethodPost || m == http.MethodPut || m == http.MethodPatch || m == http.MethodDelete
}

// classifyRequest maps a request to a self-audit category and action.
func classifyRequest(method, path string) (category, action, severity string) {
	trimmed := strings.TrimPrefix(path, "/api/v1/")
	action = strings.ToLower(method) + "_" + strings.NewReplacer("/", "_", "-", "_").Replace(strings.Trim(trimmed, "/"))
	category, severity = AuditCatConfig, "info"
	switch {
	case strings.HasPrefix(path, "/api/v1/guardium/restore/"):
		category = AuditCatData
		action = "restore_" + strings.Trim(strings.ReplaceAll(strings.TrimPrefix(path, "/api/v1/guardium/restore/"), "/", "_"), "_")
		severity = "notice"
	case strings.HasPrefix(path, "/api/v1/guardium/reports/export"):
		category, action, severity = AuditCatExport, "report_"+strings.TrimPrefix(path, "/api/v1/guardium/reports/"), "medium"
		action = strings.NewReplacer("/", "_").Replace(action)
	case strings.HasPrefix(path, "/api/v1/license"):
		category, severity = AuditCatLicense, "high"
	case strings.HasPrefix(path, "/api/v1/assurance/audit"):
		category = AuditCatAccess
	case strings.HasPrefix(path, "/api/v1/assurance/notifications"):
		category, severity = AuditCatNotify, "medium"
	case strings.HasPrefix(path, "/api/v1/assurance/alerts"):
		category = AuditCatAlert
	case strings.HasPrefix(path, "/api/v1/assurance/users"), strings.HasPrefix(path, "/api/v1/assurance/roles"), strings.HasPrefix(path, "/api/v1/assurance/identity"):
		category, severity = AuditCatAccount, "high"
	case strings.HasPrefix(path, "/api/v1/assurance/backup"), strings.HasPrefix(path, "/api/v1/assurance/dr"), strings.HasPrefix(path, "/api/v1/assurance/cluster"):
		category, severity = AuditCatBackup, "medium"
	case strings.HasPrefix(path, "/api/v1/assurance/coldtier"):
		category = AuditCatIntegrity
	case strings.HasPrefix(path, "/api/v1/assurance/sensitive"):
		category, severity = AuditCatSensitive, "medium"
	case strings.HasPrefix(path, "/api/v1/admin/"):
		severity = "high"
	}
	if len(action) > 64 {
		action = action[:64]
	}
	return category, action, severity
}

func (a *Assurance) requestHook(r *http.Request, s *auth.Session, status int) {
	// Every successful change request empties the Decision Center counter caches (the decision was made, so the count is right immediately).
	invalidateCountersOnMutation(r, status)
	// Suppression only with the request's own mark (put by the middleware): the X-Request-ID chosen by the client is never the key;
	// another request carrying the same id cannot make this request's record be lost (SEC-02 #10).
	if auth.RequestAuditSuppressed(r) {
		return // the handler wrote the detailed record or the request is deliberately unrecorded (a patch part)
	}
	reqID := r.Header.Get("X-Request-ID") // written to the record for display only
	path := r.URL.Path
	if strings.HasPrefix(path, "/api/v1/auth/") || strings.HasPrefix(path, "/api/v1/internal/") {
		return
	}
	mutation := isMutationMethod(r.Method)
	denied := status == http.StatusForbidden
	if mutation && readOnlyPost(path) && !denied {
		return
	}
	sensitiveRead := r.Method == http.MethodGet && hasAnyPrefix(path, sensitiveReadPrefixes)
	if !mutation && !denied && !sensitiveRead {
		return
	}
	cat, action, sev := classifyRequest(r.Method, path)
	outcome := "success"
	switch {
	case denied:
		outcome, sev = "denied", "warning"
	case status >= 400:
		outcome = "failure"
	}
	if sensitiveRead {
		cat = AuditCatAccess
		if strings.Contains(path, "/export") {
			cat = AuditCatExport
		}
		action = "view_" + strings.NewReplacer("/", "_", "-", "_").Replace(strings.TrimPrefix(path, "/api/v1/"))
		if len(action) > 64 {
			action = action[:64]
		}
		sev = "notice"
	}
	keys := make([]string, 0, len(r.URL.Query()))
	for k := range r.URL.Query() {
		keys = append(keys, k)
	}
	details := map[string]any{"query_keys": keys}
	// A request that was refused or failed did not do what its path names: it is recorded under its own code, the code the request
	// would have had is kept as attempted_action (a refused DELETE must not read as "deleted" in the trail).
	if status >= 400 {
		details["attempted_action"] = action
		action = refusedRequestAction(status)
	}
	ev := AuditEvent{Category: cat, Action: action, Outcome: outcome, Severity: sev, Actor: s.Username, ActorRole: string(s.Role), AuthMethod: auditAuthMethod(s),
		SourceIP: auth.ClientIP(r), UserAgent: r.UserAgent(), HTTPMethod: r.Method, HTTPPath: path, HTTPStatus: status, RequestID: reqID,
		Details: details}
	a.Audit.Enqueue(ev)
}

// Codes of generic request records whose request did not complete: request_refused (401/403, the caller may not do it) and
// request_failed (any other 4xx/5xx answer).
const (
	AuditActionRequestRefused = "request_refused"
	AuditActionRequestFailed  = "request_failed"
)

func refusedRequestAction(status int) string {
	if status == http.StatusForbidden || status == http.StatusUnauthorized {
		return AuditActionRequestRefused
	}
	return AuditActionRequestFailed
}

// auditAuthMethod: the record's authentication method. A call made with an MCP API key appears as "api_key", not "session" (the session object is the same type).
func auditAuthMethod(s *auth.Session) string {
	if s != nil && s.AuthMethod == "api_key" {
		return "api_key"
	}
	return "session"
}

// auditReq lets the handler write a detailed self-audit record; the general record is skipped for the same request.
func (a *Assurance) auditReq(r *http.Request, category, action, outcome, targetType, targetID string, details map[string]any) {
	a.Audit.Enqueue(a.auditEventFor(r, category, action, outcome, targetType, targetID, details))
}

// auditReqSync is the SYNCHRONOUS form of auditReq: it returns after the record is persistent, gives an error if it cannot be written. The result is for endpoints where a record-bound action (e.g. a quarantine file download) must not
// happen while the record cannot be written (fourth review L4: the asynchronous Enqueue offers no error path).
func (a *Assurance) auditReqSync(r *http.Request, category, action, outcome, targetType, targetID string, details map[string]any) error {
	ev := a.auditEventFor(r, category, action, outcome, targetType, targetID, details)
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	_, err := a.Audit.Record(ctx, ev)
	return err
}

func (a *Assurance) auditEventFor(r *http.Request, category, action, outcome, targetType, targetID string, details map[string]any) AuditEvent {
	var actor, role string
	if u, ok := auth.UserFromContext(r.Context()); ok && u != nil {
		actor, role = u.Username, string(u.Role)
	}
	reqID := r.Header.Get("X-Request-ID")
	// Suppressing the general record is done only with the request's own mark. If there is no mark (a call that did not go through the middleware) no general record
	// is written for this request anyway; the client's X-Request-ID is nowhere kept as a process-wide suppression key.
	auth.SuppressRequestAudit(r)
	sev := "info"
	if outcome != "success" {
		sev = "warning"
	}
	_, _, base := classifyRequest(r.Method, r.URL.Path)
	if sev == "info" && base != "info" {
		sev = base
	}
	var sess *auth.Session
	if s, ok := auth.SessionFromContext(r.Context()); ok {
		sess = s
	}
	return AuditEvent{Category: category, Action: action, Outcome: outcome, Severity: sev, Actor: actor, ActorRole: role, AuthMethod: auditAuthMethod(sess),
		SourceIP: auth.ClientIP(r), UserAgent: r.UserAgent(), TargetType: targetType, TargetID: targetID, HTTPMethod: r.Method, HTTPPath: r.URL.Path,
		HTTPStatus: 200, RequestID: reqID, Details: details}
}

// ---- HTTP helpers ----

// responseAudit is set up only in tests (zz_loc_audit_test.go): every JSON response is also given to this function; Turkish-only user errors
// (with error/detail/message and no English counterpart) are collected and reported when the package's tests finish.
var responseAudit func(status int, v any)

func writeJSON(w http.ResponseWriter, status int, v any) {
	v = autoPairBody(v)
	if responseAudit != nil {
		responseAudit(status, v)
	}
	writeJSONExact(w, status, v)
}

// writeJSONExact: writes the body as it is (adds no English mapping, does not enter the audit); signed bodies (the evidence bundle) use this because they are signed by their byte layout and
// kept in Turkish as the record.
func writeJSONExact(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func queryInt(r *http.Request, key string, def int) int {
	if v := r.URL.Query().Get(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

func queryList(r *http.Request, key string) []string {
	var out []string
	for _, v := range r.URL.Query()[key] {
		for _, p := range strings.Split(v, ",") {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, p)
			}
		}
	}
	return out
}

// boundedFrom: a time filter with no start given is not the whole history but the last 1 year back from the end (from now if none) (2.0.98: no "All";
// older is requested with an explicit start). An explicit start stays as it is.
func boundedFrom(from, to time.Time) time.Time {
	if !from.IsZero() {
		return from
	}
	if to.IsZero() {
		to = time.Now().UTC()
	}
	return to.Add(-time.Duration(db.MaxWindowHours) * time.Hour)
}

func parseTimeParam(v string) time.Time {
	if t, ok := parseDashTime(v); ok {
		return t
	}
	return time.Time{}
}

// requireRole makes it mandatory for the user to have one of the roles.
func requireRole(w http.ResponseWriter, r *http.Request, roles ...auth.Role) (*auth.User, bool) {
	u, ok := auth.UserFromContext(r.Context())
	if !ok || u == nil {
		writeJSONErrorLoc(w, http.StatusUnauthorized, L("kimlik doğrulaması gerekli", "authentication required"))
		return nil, false
	}
	for _, role := range roles {
		if auth.NormalizeRole(role) == auth.NormalizeRole(u.Role) {
			if probing(r) { // role matrix probe: authorised -> 204 without running the handler
				w.WriteHeader(http.StatusNoContent)
				return u, false
			}
			return u, true
		}
	}
	writeJSONErrorLoc(w, http.StatusForbidden, L("bu işlem için yetkiniz yok", "you are not authorized for this operation"))
	return u, false
}

func decodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	if err := dec.Decode(v); err != nil {
		writeJSONErrorLoc(w, http.StatusBadRequest, locPrefix("geçersiz istek gövdesi: ", "invalid request body: ", err))
		return false
	}
	return true
}

// decodeJSONSettings decodes the PUT body that replaces the whole of a settings record. The body must be a JSON object and carry at least one of the fields of the target
// struct: a body of "{}" or of unrelated fields used to return 200 and overwrite the saved setting with defaults (the locked store
// was closing, the address and key were being deleted; the 2.0.138 test). require: fields that must additionally be in the body.
func decodeJSONSettings(w http.ResponseWriter, r *http.Request, v any, require ...string) bool {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		writeJSONErrorLoc(w, http.StatusBadRequest, locPrefix("geçersiz istek gövdesi: ", "invalid request body: ", err))
		return false
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		if json.Valid(raw) {
			// Valid JSON but not an object ([], "x", 5): so that Go's internal error text containing the type name does not leak to the user.
			writeJSONErrorLoc(w, http.StatusBadRequest, L("istek gövdesi bir JSON nesnesi olmalı", "request body must be a JSON object"))
			return false
		}
		writeJSONErrorLoc(w, http.StatusBadRequest, locPrefix("geçersiz istek gövdesi: ", "invalid request body: ", err))
		return false
	}
	known := jsonFieldNames(v)
	found := false
	for k := range obj {
		if known[strings.ToLower(k)] {
			found = true
			break
		}
	}
	if !found {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("istek gövdesi hiçbir ayar içermiyor; kayıtlı ayar değiştirilmedi", "the request body contains no settings; the stored settings were not changed"))
		return false
	}
	for _, name := range require {
		if _, ok := obj[name]; !ok {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("zorunlu alan eksik: "+name+"; kayıtlı ayar değiştirilmedi", "required field missing: "+name+"; the stored settings were not changed"))
			return false
		}
	}
	if err := json.Unmarshal(raw, v); err != nil {
		writeJSONErrorLoc(w, http.StatusBadRequest, locPrefix("geçersiz istek gövdesi: ", "invalid request body: ", err))
		return false
	}
	return true
}

// jsonFieldNames is the JSON field names of a struct pointer (lower case; embedded structs included).
func jsonFieldNames(v any) map[string]bool {
	out := map[string]bool{}
	var walk func(t reflect.Type)
	walk = func(t reflect.Type) {
		for t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		if t.Kind() != reflect.Struct {
			return
		}
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			tag := strings.Split(f.Tag.Get("json"), ",")[0]
			if tag == "-" {
				continue
			}
			if f.Anonymous && tag == "" {
				walk(f.Type)
				continue
			}
			if !f.IsExported() {
				continue
			}
			if tag == "" {
				tag = f.Name
			}
			out[strings.ToLower(tag)] = true
		}
	}
	walk(reflect.TypeOf(v))
	return out
}

// RegisterRoutes registers the Assurance Center endpoints.
func (a *Assurance) RegisterRoutes(mux *http.ServeMux, reg *capabilities.Registry) {
	a.mux = mux
	a.capReg = reg
	cap := func(id capabilities.CapabilityID, h http.HandlerFunc) http.HandlerFunc {
		return capabilities.RequireCapabilityFunc(reg, id, h)
	}
	// Self-audit
	mux.HandleFunc("GET /api/v1/license/end-warnings", a.handleLicenseEndWarnings) // 2.0.140: licence end warning (Community reads; see license_end.go)
	mux.HandleFunc("GET /api/v1/assurance/audit/events", cap(capabilities.CapAuditLogs, a.handleAuditEvents))
	mux.HandleFunc("GET /api/v1/assurance/audit/summary", cap(capabilities.CapAuditLogs, a.handleAuditSummary))
	mux.HandleFunc("GET /api/v1/assurance/audit/verify", cap(capabilities.CapAuditLogs, a.handleAuditVerify))
	mux.HandleFunc("GET /api/v1/assurance/audit/export", cap(capabilities.CapAuditExport, a.handleAuditExport))
	mux.HandleFunc("GET /api/v1/assurance/audit/public-key", cap(capabilities.CapAuditLogs, a.handleAuditPublicKey))
	// Notification channels
	mux.HandleFunc("GET /api/v1/assurance/notifications/channels", cap(capabilities.CapAlerts, a.handleChannelsList))
	a.registerSIEMRoutes(mux, cap) // SIEM forwarding (Enterprise, alert_delivery; list and delete are open in every build): siem_forward_routes_ee.go
	mux.HandleFunc("POST /api/v1/assurance/notifications/channels", cap(capabilities.CapAlerts, a.handleChannelSave))
	mux.HandleFunc("PUT /api/v1/assurance/notifications/channels/{id}", cap(capabilities.CapAlerts, a.handleChannelSave))
	mux.HandleFunc("DELETE /api/v1/assurance/notifications/channels/{id}", cap(capabilities.CapAlerts, a.handleChannelDelete))
	mux.HandleFunc("POST /api/v1/assurance/notifications/channels/{id}/test", cap(capabilities.CapAlerts, a.handleChannelTest))
	mux.HandleFunc("GET /api/v1/assurance/notifications/outbox", cap(capabilities.CapAlerts, a.handleOutboxList))
	mux.HandleFunc("POST /api/v1/assurance/notifications/outbox/{id}/retry", cap(capabilities.CapAlerts, a.handleOutboxRetry))
	mux.HandleFunc("GET /api/v1/assurance/notifications/stats", cap(capabilities.CapAlerts, a.handleNotifyStats))
	// Outgoing mail server (Settings > General): the state of the mail going to rule recipients and the test e-mail
	mux.HandleFunc("GET /api/v1/assurance/notifications/mail-server", cap(capabilities.CapAlerts, a.handleMailServerStatus))
	mux.HandleFunc("POST /api/v1/assurance/notifications/mail-server/test", cap(capabilities.CapAlerts, a.handleMailServerTest))
	// Notification language: alarm/test notifications and report deliveries are written in this language (tr | en)
	mux.HandleFunc("GET /api/v1/assurance/notifications/language", cap(capabilities.CapAlerts, a.handleNotifyLanguageGet))
	mux.HandleFunc("PUT /api/v1/assurance/notifications/language", cap(capabilities.CapAlerts, a.handleNotifyLanguagePut))
	// Notification templates: the alarm e-mail (subject, HTML, text) and the outgoing syslog MSG; an empty template is the built-in form
	mux.HandleFunc("GET /api/v1/assurance/notifications/templates", cap(capabilities.CapAlerts, a.handleNotifyTemplatesGet))
	mux.HandleFunc("PUT /api/v1/assurance/notifications/templates", cap(capabilities.CapAlerts, a.handleNotifyTemplatesPut))
	mux.HandleFunc("POST /api/v1/assurance/notifications/templates/preview", cap(capabilities.CapAlerts, a.handleNotifyTemplatesPreview))
	// Alarmlar ve kurallar
	mux.HandleFunc("GET /api/v1/assurance/alerts", cap(capabilities.CapAlerts, a.handleAlertsList))
	mux.HandleFunc("GET /api/v1/assurance/alerts/{id}", cap(capabilities.CapAlerts, a.handleAlertGet))
	mux.HandleFunc("POST /api/v1/assurance/alerts/{id}/ack", cap(capabilities.CapAlerts, a.handleAlertAction("ack")))
	mux.HandleFunc("POST /api/v1/assurance/alerts/{id}/resolve", cap(capabilities.CapAlerts, a.handleAlertAction("resolve")))
	mux.HandleFunc("GET /api/v1/assurance/alert-rules", cap(capabilities.CapAlerts, a.handleRulesList))
	mux.HandleFunc("POST /api/v1/assurance/alert-rules", cap(capabilities.CapAlerts, a.handleRuleSave))
	mux.HandleFunc("POST /api/v1/assurance/alert-rules/preview", cap(capabilities.CapAlerts, a.handleRulePreview))
	mux.HandleFunc("PUT /api/v1/assurance/alert-rules/{id}", cap(capabilities.CapAlerts, a.handleRuleSave))
	mux.HandleFunc("DELETE /api/v1/assurance/alert-rules/{id}", cap(capabilities.CapAlerts, a.handleRuleDelete))
	mux.HandleFunc("POST /api/v1/assurance/alert-rules/{id}/backtest", cap(capabilities.CapAlerts, a.handleRuleBacktest))
	mux.HandleFunc("POST /api/v1/assurance/alert-rules/{id}/simulate", cap(capabilities.CapAlerts, a.handleRuleSimulate))
	mux.HandleFunc("GET /api/v1/assurance/alert-coverage", cap(capabilities.CapAlerts, a.handleCoverage))
	a.registerSourceSilenceRoutes(mux, cap)  // source health, source clusters, login heartbeat (Enterprise, dead_mans_switch): source_health_http_ee.go
	a.registerSourceWatchdogRoutes(mux, cap) // source removal/undo/flows (Enterprise, dead_mans_switch): source_health_routes_ee.go
	mux.HandleFunc("GET /api/v1/assurance/platform/components", cap(capabilities.CapAlerts, a.handleComponents))
	// Server resources and disk forecast (2.0.139, AM10): the same permission as the component state
	mux.HandleFunc("GET /api/v1/assurance/platform/host-resources", cap(capabilities.CapAlerts, a.handleHostResources))
	a.registerGuardiumManagementRoutes(mux, cap) // Guardium instant health summary, agent deletion, session pull, ignore suggestions (Enterprise, guardium_management): assurance_guardium_routes_ee.go
	// Re-resolving the construct/object/verb of restore rows from the cumulative Guardium mappings (start-of-month rule; 2.0.101, admin only)
	mux.HandleFunc("POST /api/v1/guardium/restore/reresolve", cap(capabilities.CapIngestGuardiumRestore, a.handleGuardiumRestoreReresolve))
	// Noise management (Guardium + QubeSight shared; Pipeline > Noise management): a Guardium licence is not required
	a.registerNoiseRoutes(mux, cap)
	// Sensitive data catalogue
	mux.HandleFunc("GET /api/v1/assurance/sensitive/overview", cap(capabilities.CapAuditLogs, a.handleSensitiveOverview))
	// Sensitive data groups (Assurance Center > Groups)
	mux.HandleFunc("GET /api/v1/assurance/groups", cap(capabilities.CapAuditLogs, a.handleGroupsList))
	mux.HandleFunc("POST /api/v1/assurance/groups", cap(capabilities.CapAuditLogs, a.handleGroupCreate))
	mux.HandleFunc("POST /api/v1/assurance/groups/refresh", cap(capabilities.CapAuditLogs, a.handleGroupsRefresh))
	mux.HandleFunc("GET /api/v1/assurance/groups/history", cap(capabilities.CapAuditLogs, a.handleGroupHistory))
	mux.HandleFunc("GET /api/v1/assurance/groups/{id}", cap(capabilities.CapAuditLogs, a.handleGroupGet))
	mux.HandleFunc("PUT /api/v1/assurance/groups/{id}", cap(capabilities.CapAuditLogs, a.handleGroupUpdate))
	mux.HandleFunc("DELETE /api/v1/assurance/groups/{id}", cap(capabilities.CapAuditLogs, a.handleGroupDelete))
	mux.HandleFunc("POST /api/v1/assurance/groups/{id}/members", cap(capabilities.CapAuditLogs, a.handleGroupMembers(true)))
	mux.HandleFunc("DELETE /api/v1/assurance/groups/{id}/members", cap(capabilities.CapAuditLogs, a.handleGroupMembers(false)))
	mux.HandleFunc("POST /api/v1/assurance/groups/{id}/review", cap(capabilities.CapAuditLogs, a.handleGroupReview))
	mux.HandleFunc("GET /api/v1/assurance/groups/{id}/false-positives", cap(capabilities.CapAuditLogs, a.handleGroupFPList))
	mux.HandleFunc("POST /api/v1/assurance/groups/{id}/false-positives", cap(capabilities.CapAuditLogs, a.handleGroupFP(true)))
	mux.HandleFunc("DELETE /api/v1/assurance/groups/{id}/false-positives", cap(capabilities.CapAuditLogs, a.handleGroupFP(false)))
	mux.HandleFunc("GET /api/v1/assurance/groups/{id}/history", cap(capabilities.CapAuditLogs, a.handleGroupHistory))
	mux.HandleFunc("POST /api/v1/assurance/groups/{id}/pins", cap(capabilities.CapAuditLogs, a.handleGroupPins(true)))
	mux.HandleFunc("DELETE /api/v1/assurance/groups/{id}/pins", cap(capabilities.CapAuditLogs, a.handleGroupPins(false)))
	mux.HandleFunc("GET /api/v1/assurance/command-groups", cap(capabilities.CapAuditLogs, a.handleCommandGroups))
	mux.HandleFunc("PUT /api/v1/assurance/command-groups/overrides", cap(capabilities.CapAuditLogs, a.handleCommandOverrideSet))
	mux.HandleFunc("DELETE /api/v1/assurance/command-groups/overrides", cap(capabilities.CapAuditLogs, a.handleCommandOverrideDelete))
	mux.HandleFunc("POST /api/v1/assurance/command-groups/reset", cap(capabilities.CapAuditLogs, a.handleCommandOverrideReset))
	mux.HandleFunc("GET /api/v1/assurance/sensitive/catalog", cap(capabilities.CapAuditLogs, a.handleSensitiveCatalog))
	mux.HandleFunc("PUT /api/v1/assurance/sensitive/catalog", cap(capabilities.CapAuditLogs, a.handleSensitiveSetManual))
	mux.HandleFunc("DELETE /api/v1/assurance/sensitive/catalog", cap(capabilities.CapAuditLogs, a.handleSensitiveClearManual))
	mux.HandleFunc("POST /api/v1/assurance/sensitive/reclassify", cap(capabilities.CapAuditLogs, a.handleSensitiveReclassify))
	mux.HandleFunc("GET /api/v1/assurance/sensitive/rules", cap(capabilities.CapAuditLogs, a.handleSensitiveRules))
	mux.HandleFunc("POST /api/v1/assurance/sensitive/rules", cap(capabilities.CapAuditLogs, a.handleSensitiveRuleSave))
	mux.HandleFunc("PUT /api/v1/assurance/sensitive/rules/{id}", cap(capabilities.CapAuditLogs, a.handleSensitiveRuleSave))
	mux.HandleFunc("DELETE /api/v1/assurance/sensitive/rules/{id}", cap(capabilities.CapAuditLogs, a.handleSensitiveRuleDelete))
	mux.HandleFunc("POST /api/v1/assurance/sensitive/rules/test", cap(capabilities.CapAuditLogs, a.handleSensitiveRuleTest))
	mux.HandleFunc("GET /api/v1/assurance/sensitive/access", cap(capabilities.CapAuditLogs, a.handleSensitiveAccess))
	a.registerScanRoutes(mux, cap) // Sensitive data scan (Enterprise, active_sensitive_scan): assurance_http_scan_routes_ee.go; roots producing 501 in the Community build
	mux.HandleFunc("GET /api/v1/assurance/sensitive/log/overview", cap(capabilities.CapAuditLogs, a.handleLogMineOverview))
	mux.HandleFunc("GET /api/v1/assurance/sensitive/log/findings", cap(capabilities.CapAuditLogs, a.handleLogMineFindings))
	// Sensitive data: active scan and log discovery findings in a single, paged list; CSV export.
	mux.HandleFunc("GET /api/v1/assurance/sensitive/findings", cap(capabilities.CapAuditLogs, a.handleSensitiveFindings))
	mux.HandleFunc("GET /api/v1/assurance/sensitive/findings/export", cap(capabilities.CapAuditLogs, a.handleSensitiveFindingsExport))
	// False alarm: removes the finding, adds an exception to the rule (optionally removes the matching word from the rule); the exception is deleted from the rule editor.
	mux.HandleFunc("POST /api/v1/assurance/sensitive/findings/false-positive", cap(capabilities.CapAuditLogs, a.handleSensitiveFalsePositive))
	mux.HandleFunc("DELETE /api/v1/assurance/sensitive/rules/exceptions/{id}", cap(capabilities.CapAuditLogs, a.handleSensitiveExceptionDelete))
	mux.HandleFunc("GET /api/v1/assurance/sensitive/log/runs", cap(capabilities.CapAuditLogs, a.handleLogMineRuns))
	mux.HandleFunc("POST /api/v1/assurance/sensitive/log/run", cap(capabilities.CapAuditLogs, a.handleLogMineRun))
	mux.HandleFunc("GET /api/v1/assurance/sensitive/log/settings", cap(capabilities.CapAuditLogs, a.handleLogMineSettingsGet))
	mux.HandleFunc("PUT /api/v1/assurance/sensitive/log/settings", cap(capabilities.CapAuditLogs, a.handleLogMineSettingsSave))
	// Immutable archive: hot/cold tier (locked store)
	a.registerColdTierRoutes(mux, cap)
	// Summary (Q&A card) and the signed evidence bundle
	mux.HandleFunc("GET /api/v1/assurance/overview", cap(capabilities.CapAuditLogs, a.handleOverview))
	a.registerEvidenceRoutes(mux, cap)
	// Backup, DR and Guardium side evidence
	mux.HandleFunc("GET /api/v1/assurance/backup/overview", cap(capabilities.CapBackup, a.handleBackupOverview))
	mux.HandleFunc("GET /api/v1/assurance/backup/runs", cap(capabilities.CapBackup, a.handleBackupRuns))
	mux.HandleFunc("GET /api/v1/assurance/backup/config", cap(capabilities.CapBackup, a.handleBackupConfigGet))
	mux.HandleFunc("PUT /api/v1/assurance/backup/config", cap(capabilities.CapBackup, a.handleBackupConfigPut))
	mux.HandleFunc("GET /api/v1/assurance/backup/key", cap(capabilities.CapBackup, a.handleBackupKeyGet))
	mux.HandleFunc("PUT /api/v1/assurance/backup/key", cap(capabilities.CapBackup, a.handleBackupKeyPut))
	mux.HandleFunc("POST /api/v1/assurance/backup/key/verify", cap(capabilities.CapBackup, a.handleBackupKeyVerify))
	// Disaster restore (ClickHouse in the background): the state to every signed-in user (banner), retry to the administrator.
	mux.HandleFunc("GET /api/v1/assurance/restore/status", a.handleRestoreStatus)
	mux.HandleFunc("POST /api/v1/assurance/restore/retry", cap(capabilities.CapBackup, a.handleRestoreRetry))
	mux.HandleFunc("POST /api/v1/assurance/backup/sftp/test", cap(capabilities.CapBackup, a.handleBackupSFTPTest))
	mux.HandleFunc("POST /api/v1/assurance/backup/run", cap(capabilities.CapBackup, a.handleBackupRun))
	mux.HandleFunc("POST /api/v1/assurance/backup/offsite-logs/run", cap(capabilities.CapBackup, a.handleBackupOffsiteLogsRun))
	a.registerBackupNowRoutes(mux, cap) // "Back up now" job
	mux.HandleFunc("POST /api/v1/assurance/backup/runs/{id}/verify", cap(capabilities.CapBackup, a.handleBackupVerify))
	a.registerDRRoutes(mux, cap)      // DR readiness, topology, drills, "rehearse now" (Enterprise, disaster_recovery): assurance_dr_http_ee.go
	a.registerArchiveMoveRoutes(mux)  // archive move: the gate is in the path (the Community build registers it too; cluster_archive_http.go)
	a.registerClusterRoutes(mux, cap) // HA cluster: state, map, nodes, virtual IP, GUI port, egress IP, archive move (Enterprise, ha_cluster): assurance_cluster_routes_ee.go
	mux.HandleFunc("GET /api/v1/assurance/guardium/backup", cap(capabilities.CapAuditLogs, a.handleGuardiumBackup))
	mux.HandleFunc("GET /api/v1/assurance/identity/guardium", cap(capabilities.CapEnterpriseAuth, a.handleGuardiumIdentity))
	// Identity, account management and separation of duties
	mux.HandleFunc("GET /api/v1/assurance/users", cap(capabilities.CapIdentity, a.handleUsersList))
	mux.HandleFunc("POST /api/v1/assurance/users", cap(capabilities.CapIdentity, a.handleUserCreate))
	mux.HandleFunc("GET /api/v1/assurance/users/{id}", cap(capabilities.CapIdentity, a.handleUserGet))
	mux.HandleFunc("PUT /api/v1/assurance/users/{id}", cap(capabilities.CapIdentity, a.handleUserUpdate))
	mux.HandleFunc("DELETE /api/v1/assurance/users/{id}", cap(capabilities.CapIdentity, a.handleUserDelete))
	mux.HandleFunc("POST /api/v1/assurance/users/{id}/reset-password", cap(capabilities.CapIdentity, a.handleUserResetPassword))
	mux.HandleFunc("POST /api/v1/assurance/users/{id}/unlock", cap(capabilities.CapIdentity, a.handleUserUnlock))
	mux.HandleFunc("GET /api/v1/assurance/sessions", cap(capabilities.CapIdentity, a.handleSessionsList))
	mux.HandleFunc("DELETE /api/v1/assurance/sessions/{id}", cap(capabilities.CapIdentity, a.handleSessionRevoke))
	mux.HandleFunc("GET /api/v1/assurance/identity/overview", cap(capabilities.CapIdentity, a.handleIdentityOverview))
	mux.HandleFunc("GET /api/v1/assurance/identity/access", cap(capabilities.CapIdentity, a.handleIdentityAccess))
	mux.HandleFunc("GET /api/v1/assurance/identity/password-policy", cap(capabilities.CapIdentity, a.handlePolicyGet))
	mux.HandleFunc("PUT /api/v1/assurance/identity/password-policy", cap(capabilities.CapIdentity, a.handlePolicyPut))
	mux.HandleFunc("GET /api/v1/assurance/identity/ldap", cap(capabilities.CapIdentity, a.handleLDAPGet))
	mux.HandleFunc("PUT /api/v1/assurance/identity/ldap", cap(capabilities.CapIdentity, a.handleLDAPPut))
	mux.HandleFunc("POST /api/v1/assurance/identity/ldap/test", cap(capabilities.CapIdentity, a.handleLDAPTest))
	mux.HandleFunc("POST /api/v1/assurance/identity/ldap/test-login", cap(capabilities.CapIdentity, a.handleLDAPTestLogin))
	a.registerSSORoutes(mux, cap) // SSO and separation of duties (Enterprise, enterprise_auth): assurance_http_sso_ee.go
	// Built-in two-step verification (EE-15): policy + coverage summary and resetting an account's MFA. The user's own MFA is in the /api/v1/auth/mfa/* endpoints.
	mux.HandleFunc("GET /api/v1/assurance/identity/mfa-policy", cap(capabilities.CapIdentity, a.handleMFAPolicyGet))
	mux.HandleFunc("PUT /api/v1/assurance/identity/mfa-policy", cap(capabilities.CapIdentity, a.handleMFAPolicyPut))
	mux.HandleFunc("POST /api/v1/assurance/users/{id}/reset-mfa", cap(capabilities.CapIdentity, a.handleUserResetMFA))
}

// invalidateCountersOnMutation: every successful change request under /api/v1 empties the Decision Center counter caches.
func invalidateCountersOnMutation(r *http.Request, status int) {
	if status < 400 && isMutationMethod(r.Method) && strings.HasPrefix(r.URL.Path, "/api/v1/") {
		invalidateDecisionCounters()
	}
}
