// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"text/template"
	"time"

	"github.com/qubesight/control-plane/internal/auth"

	"github.com/qubesight/control-plane/internal/db"
	"github.com/qubesight/control-plane/internal/ingestallow"
	"github.com/qubesight/control-plane/internal/vectorcheck"
	"github.com/qubesight/control-plane/internal/worker"
)

type ParserRuleTpl struct {
	Name          string
	RegexPattern  string
	FieldMappings map[string]string
	// KV: the pattern has a kv_payload group; the body is split as key=value with the KVField/KVValue separators (the content of a VRL text constant, escaped).
	KV      bool
	KVField string
	KVValue string
}

// PolicyManager manages the system policies. Policies are in PostgreSQL (033); ClickHouse is used only for the unparsable queue and log data
// (retroactive delete, reprocessing).
type PolicyManager struct {
	Repo *db.ClickHouseRepo
	pg   func() *sql.DB
	// audit writes a detailed self-audit record for operations that delete/resend data (SetAuditor); if nil only the server log.
	audit func(r *http.Request, category, action, outcome, targetType, targetID string, details map[string]any)
	// reloadVector sends SIGHUP to Vector after the configuration is written (nil: docker socket; replaced in tests).
	reloadVector func()
	// lastReload is the last SIGHUP moment (UnixNano). Reprocessing waits until Vector loads the new configuration: otherwise the rows expected to be read with the new rule
	// passed through the old configuration and fell back into the queue (10 Nov lab: the rule was written at 19:29:36, Vector loaded it at 19:29:47,
	// the wizard's reprocessing sent in between; the screen said "done").
	lastReload atomic.Int64
	// vectorReloaded says whether Vector loaded the new configuration after the moment since (nil: the Vector container log; replaced in tests).
	vectorReloaded func(ctx context.Context, since time.Time) (bool, error)
	// assistant / aiComplete: the "Parse with AI" suggestion for an unrecognised log pattern (unparsed_ai.go; aiComplete is fake in tests).
	assistant    *AssistantService
	aiComplete   aiCompleteFunc
	aiProviderFn func(ctx context.Context) aiProviderInfo // test only
}

// SetAuditor connects the detailed self-audit records of policy operations to the Assurance Center (number of rows deleted, pattern).
func (pm *PolicyManager) SetAuditor(a *Assurance) {
	if a != nil {
		pm.audit = a.auditReq
		if a.Assistant != nil {
			pm.assistant = a.Assistant
			pm.aiComplete = a.Assistant.largeModelComplete
		}
	}
}

func (pm *PolicyManager) auditReq(r *http.Request, category, action, outcome, targetType, targetID string, details map[string]any) {
	if pm.audit != nil {
		pm.audit(r, category, action, outcome, targetType, targetID, details)
	}
}

func NewPolicyManager(repo *db.ClickHouseRepo) *PolicyManager {
	return &PolicyManager{Repo: repo}
}

// SetMetadataDB supplies the PostgreSQL provider where the policies are stored.
func (pm *PolicyManager) SetMetadataDB(f func() *sql.DB) { pm.pg = f }

func (pm *PolicyManager) db() (*sql.DB, error) {
	if pm.pg != nil {
		if d := pm.pg(); d != nil {
			return d, nil
		}
	}
	return nil, errNoDB
}

func (pm *PolicyManager) listSystemPolicies(ctx context.Context) ([]db.SystemPolicy, error) {
	dbx, err := pm.db()
	if err != nil {
		return nil, err
	}
	rows, err := dbx.QueryContext(ctx, `SELECT id::text, name, regex_pattern, policy_type, severity, field_mappings, created_at, updated_at
		FROM system_policies ORDER BY created_at DESC`)
	if err != nil {
		return nil, fmt.Errorf("query policies: %w", err)
	}
	defer rows.Close()
	policies := []db.SystemPolicy{}
	for rows.Next() {
		var p db.SystemPolicy
		if err := rows.Scan(&p.ID, &p.Name, &p.RegexPattern, &p.PolicyType, &p.Severity, &p.FieldMappings, &p.CreatedAt, &p.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan policy: %w", err)
		}
		policies = append(policies, p)
	}
	return policies, rows.Err()
}

var errDuplicatePolicy = errL("aynı koşullu bir politika zaten var", "a policy with the same condition already exists")

// createSystemPolicy inserts the rule and returns its id.
func (pm *PolicyManager) createSystemPolicy(ctx context.Context, p db.SystemPolicy) (string, error) {
	dbx, err := pm.db()
	if err != nil {
		return "", err
	}
	var id string
	err = dbx.QueryRowContext(ctx, `INSERT INTO system_policies (name, regex_pattern, policy_type, severity, field_mappings) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT DO NOTHING RETURNING id::text`, p.Name, p.RegexPattern, p.PolicyType, p.Severity, orStr(p.FieldMappings, "{}")).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", errDuplicatePolicy
	}
	if err != nil {
		return "", fmt.Errorf("insert policy: %w", err)
	}
	return id, nil
}

func (pm *PolicyManager) updateSystemPolicy(ctx context.Context, p db.SystemPolicy) error {
	dbx, err := pm.db()
	if err != nil {
		return err
	}
	res, err := dbx.ExecContext(ctx, `UPDATE system_policies SET name = $2, regex_pattern = $3, policy_type = $4, severity = $5, field_mappings = $6, updated_at = NOW()
		WHERE id::text = $1`, p.ID, p.Name, p.RegexPattern, p.PolicyType, p.Severity, orStr(p.FieldMappings, "{}"))
	if err != nil {
		if strings.Contains(err.Error(), "system_policies_condition_uq") {
			return errDuplicatePolicy
		}
		return fmt.Errorf("update policy: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errors.New("policy not found")
	}
	return nil
}

// deleteSystemPolicy deletes the rule and returns its name ("" when no rule had that id).
func (pm *PolicyManager) deleteSystemPolicy(ctx context.Context, id string) (string, error) {
	dbx, err := pm.db()
	if err != nil {
		return "", err
	}
	var name string
	err = dbx.QueryRowContext(ctx, `DELETE FROM system_policies WHERE id::text = $1 RETURNING name`, id).Scan(&name)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("delete policy: %w", err)
	}
	return name, nil
}

func (pm *PolicyManager) PoliciesHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		policies, err := pm.listSystemPolicies(r.Context())
		if err != nil {
			writeJSONErrorFrom(w, http.StatusInternalServerError, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(policies)
		return
	}

	if r.Method == http.MethodPost {
		var p db.SystemPolicy
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			log.Printf("JSON Decode Error in POST: %v", err)
			writeJSONErrorLoc(w, http.StatusBadRequest, locPrefix("geçersiz istek gövdesi: ", "invalid request body: ", err))
			return
		}

		if err := validateSystemPolicy(p); err != nil {
			writeJSONErrorFrom(w, http.StatusBadRequest, err)
			return
		}

		newID, err := pm.createSystemPolicy(r.Context(), p)
		if err != nil {
			code := http.StatusInternalServerError
			if errors.Is(err, errDuplicatePolicy) {
				code = http.StatusConflict
			}
			writeJSONErrorFrom(w, code, err)
			return
		}

		// "Run rule now" logic: retroactively remove the exact matching logs from the unparsed queue
		// so the user stops seeing them immediately. The pattern was validated in validateSystemPolicy so that it is not empty / not match-everything.
		// The number of rows deleted is counted with the same condition just before deleting and is written to the self-audit together with the pattern.
		details := map[string]any{"policy_name": p.Name, "policy_type": p.PolicyType, "pattern": p.RegexPattern, "id": newID}
		retroFailed := false
		if strings.HasPrefix(p.RegexPattern, "EXACT:") {
			exactStr := strings.TrimPrefix(p.RegexPattern, "EXACT:")
			var nQueue, nActivity uint64
			_ = pm.Repo.Conn.QueryRow(r.Context(), `SELECT count() FROM unparsed_logs_queue WHERE raw_payload = ?`, exactStr).Scan(&nQueue)
			err := pm.Repo.Conn.Exec(r.Context(), `ALTER TABLE unparsed_logs_queue DELETE WHERE raw_payload = ? SETTINGS mutations_sync = 1`, exactStr)
			if err != nil {
				retroFailed = true
				details["unparsed_queue_error"] = err.Error()
				log.Printf("Failed to retroactively delete logs from unparsed queue: %v", err)
			} else {
				details["unparsed_queue_deleted"] = nQueue
				log.Printf("[policies] %q: %d exactly matching rows deleted from the quarantine queue", p.Name, nQueue)
			}

			// Also delete from global_db_activity_logs where they might have been stored as UNKNOWN
			_ = pm.Repo.Conn.QueryRow(r.Context(), `SELECT count() FROM global_db_activity_logs WHERE raw_payload = ? AND query_category = 'UNKNOWN'`, exactStr).Scan(&nActivity)
			bumpTableGen() // before the mutation (coldtier_tableread.go)
			err2 := pm.Repo.Conn.Exec(r.Context(), `ALTER TABLE global_db_activity_logs DELETE WHERE raw_payload = ? AND query_category = 'UNKNOWN' SETTINGS mutations_sync = 1`, exactStr)
			if err2 != nil {
				retroFailed = true
				details["activity_error"] = err2.Error()
				log.Printf("Failed to retroactively delete logs from global_db_activity_logs: %v", err2)
			} else {
				if nActivity > 0 {
					InvalidateReportExecCache()
				}
				details["activity_unknown_deleted"] = nActivity
				log.Printf("[policies] %q: %d exactly matching UNKNOWN rows deleted from the activity table", p.Name, nActivity)
			}
		} else if p.PolicyType == "IGNORE" && r.URL.Query().Get("retro_queue") != "0" {
			// ?retro_queue=0: the matching rows in the queue are not touched (unrecognised logs -> "ignore those in this pattern", box unchecked).
			// For REGEX IGNORE rules, retroactively delete matching logs from the queue
			re2Pattern := namedGroupRe.ReplaceAllString(p.RegexPattern, "(")
			// The pattern is user input: in a ClickHouse text constant the backslash is also an escape character, folding only quotes is not enough (a pattern like X\') OR 1=1 -- breaks the statement);
			// so it is passed as a bound parameter.
			var nQueue uint64
			_ = pm.Repo.Conn.QueryRow(r.Context(), `SELECT count() FROM unparsed_logs_queue WHERE match(raw_payload, ?)`, re2Pattern).Scan(&nQueue)
			delQuery, delArgs := unparsedIgnoreDeleteQuery(re2Pattern)
			err := pm.Repo.Conn.Exec(r.Context(), delQuery, delArgs...)
			if err != nil {
				retroFailed = true
				details["unparsed_queue_error"] = err.Error()
				log.Printf("Failed to retroactively delete logs from unparsed queue for REGEX IGNORE: %v", err)
			} else {
				details["unparsed_queue_deleted"] = nQueue
				log.Printf("[policies] %q: %d rows deleted from the quarantine queue by the ignore pattern (pattern: %s)", p.Name, nQueue, re2Pattern)
			}
		}
		// One record per created rule with its id; the retroactive queue clean-up (if any) is in its details.
		outcome := "success"
		if retroFailed {
			outcome = "failure"
		}
		pm.auditReq(r, AuditCatConfig, "system_policy_created", outcome, "system_policy", newID, details)

		// Re-generate Vector config
		if err := pm.UpdateVectorConfig(r.Context()); err != nil {
			log.Printf("Failed to update Vector config: %v", err)
		}

		w.WriteHeader(http.StatusCreated)
		return
	}

	if r.Method == http.MethodPut {
		var p db.SystemPolicy
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			log.Printf("JSON Decode Error in PUT: %v", err)
			writeJSONErrorLoc(w, http.StatusBadRequest, locPrefix("geçersiz istek gövdesi: ", "invalid request body: ", err))
			return
		}

		if p.ID == "" {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("politika kimliği eksik", "missing policy id"))
			return
		}

		if err := validateSystemPolicy(p); err != nil {
			writeJSONErrorFrom(w, http.StatusBadRequest, err)
			return
		}

		if err := pm.updateSystemPolicy(r.Context(), p); err != nil {
			code := http.StatusInternalServerError
			if errors.Is(err, errDuplicatePolicy) {
				code = http.StatusConflict
			}
			writeJSONErrorFrom(w, code, err)
			return
		}
		pm.auditReq(r, AuditCatConfig, "system_policy_updated", "success", "system_policy", p.ID,
			map[string]any{"policy_name": p.Name, "policy_type": p.PolicyType, "pattern": p.RegexPattern})

		// Re-generate Vector config
		if err := pm.UpdateVectorConfig(r.Context()); err != nil {
			log.Printf("Failed to update Vector config: %v", err)
		}

		w.WriteHeader(http.StatusOK)
		return
	}

	if r.Method == http.MethodDelete {
		id := r.URL.Query().Get("id")
		if id == "" {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("kimlik eksik", "missing id"))
			return
		}

		name, err := pm.deleteSystemPolicy(r.Context(), id)
		if err != nil {
			writeJSONErrorFrom(w, http.StatusInternalServerError, err)
			return
		}
		pm.auditReq(r, AuditCatConfig, "system_policy_deleted", "success", "system_policy", id, map[string]any{"policy_name": name, "found": name != ""})

		// Re-generate Vector config
		if err := pm.UpdateVectorConfig(r.Context()); err != nil {
			log.Printf("Failed to update Vector config: %v", err)
		}

		w.WriteHeader(http.StatusNoContent)
		return
	}

	writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("yöntem desteklenmiyor", "method not allowed"))
}

func (m *PolicyManager) UnparsedQueueHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("yöntem desteklenmiyor", "method not allowed"))
		return
	}

	limit := 50
	limitStr := r.URL.Query().Get("limit")
	if limitStr != "" {
		fmt.Sscanf(limitStr, "%d", &limit)
	}

	// scope=unrecognized: only the quarantine queue + events whose type could not be determined (UNKNOWN); empty: the old behaviour (queue + newest events).
	// scope=queue: only the queue (rows not saved).
	scope := db.RecentLogsAll
	switch r.URL.Query().Get("scope") {
	case db.RecentLogsUnrecognized:
		scope = db.RecentLogsUnrecognized
	case db.RecentLogsQueue:
		scope = db.RecentLogsQueue
	}
	logs, err := m.Repo.GetRecentLogs(r.Context(), limit, scope)
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(logs)
}

// vectorConfigTpl: the Vector pipeline configuration. The single source is pipeline/vector/vector.yaml; this file is the same as it + the parser/routing rule loops.
// (There used to be a separate, outdated copy: when any system policy changed the configuration was rewritten from that copy and syslog events that lost fields such as sql_timestamp
// fell into quarantine. TestVectorTemplateMatchesRepoPipeline keeps the two files equal.)
//
//go:embed vector.yaml.tmpl
var vectorConfigTpl string

// renderVectorConfigWith produces the Vector configuration from the system policies with the ingest source gate (allow list + internal forwarding token;
// ingest_allowlist.go) (does not write to a file; testable).
//
// The policy texts (name, pattern, field mapping) are user input and are EMBEDDED in the configuration: vrlText / vrlRegex turn each into a single-line constant escaped for its context
// (details: vector_escape.go; including "$" -> "$$": the Vector configuration loader treats "$name" / "${name}" as an environment variable and if it is not found the configuration is NOT LOADED, example:
// "admin.$cmd.hello(...)" in a MongoDB command). Old records containing an invalid regular expression or a field mapping that is not an identifier are skipped so that they do not break the configuration.
func renderVectorConfigWith(policies []db.SystemPolicy, gate ingestGate) ([]byte, error) {
	return renderVectorConfigIngest(policies, gate, "")
}

// renderVectorConfigIngest is the staged external-ingest TLS form of renderVectorConfigWith (ingest: "" | on | only; clusternode/ingesttls.go): with on,
// a TLS syslog input on 6514 is added, with only, plain lines from the network are rejected.
func renderVectorConfigIngest(policies []db.SystemPolicy, gate ingestGate, ingest string) ([]byte, error) {
	if gate.Token != "" && !ingestallow.ValidToken(gate.Token) {
		return nil, fmt.Errorf("iç iletim belirteci geçersiz")
	}
	if gate.Marker == "" {
		gate.Marker = ingestallow.ModeOff
	}
	var parserRules []ParserRuleTpl
	var routingRules []struct{ Condition string }

	for _, p := range policies {
		if p.PolicyType == "DB_ALERT" {
			continue // Handled by Go Ingestion Worker
		}
		if regexPolicyTypes[p.PolicyType] && (p.PolicyType == "PARSER_RULE" || !strings.HasPrefix(p.RegexPattern, "EXACT:")) {
			if _, err := regexp.Compile(p.RegexPattern); err != nil {
				log.Printf("[vector-config] policy %q was not added to the configuration because of an invalid regular expression: %v", p.Name, err)
				continue
			}
		}

		if p.PolicyType == "PARSER_RULE" {
			mappings, dropped, mErr := sanitizeFieldMappings(p.FieldMappings)
			if mErr != nil {
				log.Printf("[vector-config] could not read the field mapping of policy %q, applying it without the mapping: %v", p.Name, mErr)
			}
			if len(dropped) > 0 {
				log.Printf("[vector-config] non-identifier field mappings in policy %q were skipped: %s", p.Name, strings.Join(dropped, ", "))
			}
			kv := parserKVOptions(p.RegexPattern, mappings)
			parserRules = append(parserRules, ParserRuleTpl{
				Name:          vrlText(p.Name),
				RegexPattern:  vrlRegex(p.RegexPattern),
				FieldMappings: kv.Mappings,
				KV:            kv.Enabled,
				KVField:       vrlText(kv.Field),
				KVValue:       vrlText(kv.Value),
			})
			continue
		}

		condition := routingCondition(p)
		name := vrlText(p.Name)

		if p.PolicyType == "IGNORE" {
			// The row is not dropped in Vector: it is marked with the name of the FIRST matching rule, the worker counts it without writing (Pipeline -> Flow "raw-text rule ignored").
			routingRules = append(routingRules, struct{ Condition string }{fmt.Sprintf("if %s { if !exists(.qs_raw_ignore) { .qs_raw_ignore = \"%s\" } }\n", condition, name)})
		} else if p.PolicyType == "SYSTEM_ALERT" {
			routingRules = append(routingRules, struct{ Condition string }{fmt.Sprintf("if %s { .qubesight_kategori = \"System_Alert\"; .qubesight_kural_adi = \"%s\" }\n", condition, name)})
		} else if p.PolicyType == "SYSTEM_INFO" {
			routingRules = append(routingRules, struct{ Condition string }{fmt.Sprintf("if %s { .qubesight_kategori = \"System_Info\"; .qubesight_kural_adi = \"%s\" }\n", condition, name)})
		}
	}

	tmpl, err := template.New("vector").Parse(vectorConfigTpl)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, map[string]interface{}{
		"ParserRules":  parserRules,
		"RoutingRules": routingRules,
		"Gate":         gate,
		"Ingest":       ingest,
		"Route":        gate.Enforce || ingest == ingestTLSOnlyStage,
		"PlainBlocked": ingest == ingestTLSOnlyStage,
	}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (pm *PolicyManager) UpdateVectorConfig(ctx context.Context) error {
	cfg, err := pm.RenderVectorConfig(ctx)
	if err != nil {
		return err
	}
	if err := os.WriteFile(vectorConfigPath(), cfg, 0o644); err != nil {
		return err
	}

	// Restart vector via docker socket (in a hybrid installation vector runs in remote podman)
	pm.lastReload.Store(time.Now().UnixNano())
	if pm.reloadVector != nil {
		pm.reloadVector()
	} else {
		dockerClient(dockerSocketFor("qubesight_vector")).Post("http://unix/containers/qubesight_vector/kill?signal=SIGHUP", "application/json", nil)
	}

	return nil
}

// RenderVectorConfig renders the Vector configuration of THIS release from the policies, the ingest allow list and the ingest TLS stage in PostgreSQL, with the
// content digest stamp, and writes nothing. UpdateVectorConfig writes it; "Update infrastructure" installs the same bytes before the new Vector validates it
// (PrepareVectorConfig, 2.0.141 D10).
func (pm *PolicyManager) RenderVectorConfig(ctx context.Context) ([]byte, error) {
	policies, err := pm.listSystemPolicies(ctx)
	if err != nil {
		return nil, err
	}
	dbx, err := pm.db()
	if err != nil {
		return nil, err
	}
	gate, err := loadIngestGate(ctx, dbx)
	if err != nil {
		return nil, err
	}
	ingest := ingestTLSMode(ctx, dbx)
	gate.Marker = vectorMarker(gate.Marker, policies, ingest)
	cfg, err := renderVectorConfigIngest(policies, gate, ingest)
	if err != nil {
		return nil, err
	}
	// Content digest stamp: if Vector has loaded this file the same digest appears in its metrics (vectorcheck; if the update service / cluster loop sees it
	// was not loaded it restarts Vector).
	return vectorcheck.Stamp(cfg), nil
}

// vectorReloadedFromLogs looks for the reload result in the Vector container's log after the moment since ("Vector has reloaded" or a
// load error). Vector has no queryable API open; the log line is the only reliable sign of the load.
func vectorReloadedFromLogs(ctx context.Context, since time.Time) (bool, error) {
	u := fmt.Sprintf("http://unix/containers/qubesight_vector/logs?stdout=1&stderr=1&since=%d", since.Add(-time.Second).Unix())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return false, err
	}
	res, err := dockerClient(dockerSocketFor("qubesight_vector")).Do(req)
	if err != nil {
		return false, err
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	text := string(b)
	switch {
	case strings.Contains(text, "Vector has reloaded"), strings.Contains(text, "New configuration loaded successfully"):
		return true, nil
	case strings.Contains(text, "Failed to reload"), strings.Contains(text, "Reload was not successful"):
		return false, fmt.Errorf("Vector yeni yapılandırmayı yükleyemedi")
	}
	return false, nil
}

// errNoConfigHash: the configuration on disk has no content digest (an old template or hand-edited): the load cannot be verified from the metrics endpoint.
var errNoConfigHash = errors.New("yapılandırmada içerik özeti yok")

// vectorReloadedFromMetrics checks whether the digest (qs-config-hash) of the configuration on disk is the digest currently loaded (qs_cfg) at Vector's metrics endpoint
// (vectorcheck). Unlike the container log it needs no Docker/podman API: it works in a cluster and on a docker node even if the name
// "remote-docker" does not resolve (2.0.105 lab: this is why reprocessing on rule save said "could not be verified").
func vectorReloadedFromMetrics(ctx context.Context, _ time.Time) (bool, error) {
	b, err := os.ReadFile(vectorConfigPath())
	if err != nil {
		return false, err
	}
	want := vectorcheck.ConfigHash(string(b))
	if want == "" {
		return false, errNoConfigHash
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, vectorMetricsURL(), nil)
	if err != nil {
		return false, err
	}
	resp, err := vectorMetricsHTTP.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("Vector ölçüm ucu HTTP %d", resp.StatusCode)
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if cur := vectorcheck.CurrentHash(string(body)); cur != "" {
		return cur == want, nil
	}
	return vectorcheck.LoadedHashes(string(body))[want], nil
}

// vectorReloadedDefault: first the metrics endpoint (exact digest equality); if there is no digest in the file or the metrics endpoint does not respond, the container log.
func vectorReloadedDefault(ctx context.Context, since time.Time) (bool, error) {
	ok, err := vectorReloadedFromMetrics(ctx, since)
	if err == nil {
		return ok, nil
	}
	okLogs, errLogs := vectorReloadedFromLogs(ctx, since)
	if errLogs != nil {
		return false, fmt.Errorf("ölçüm ucu: %v; günlük: %v", err, errLogs)
	}
	return okLogs, nil
}

// waitVectorApplied waits after the last configuration change until Vector has reloaded (at most timeout). If there was no change in the last 2 minutes it returns immediately.
func (pm *PolicyManager) waitVectorApplied(ctx context.Context, timeout time.Duration) error {
	last := pm.lastReload.Load()
	if last == 0 {
		return nil
	}
	since := time.Unix(0, last)
	if time.Since(since) > 2*time.Minute {
		return nil
	}
	check := pm.vectorReloaded
	if check == nil {
		check = vectorReloadedDefault
	}
	deadline := time.Now().Add(timeout)
	for {
		ok, err := check(ctx, since)
		if ok {
			return nil
		}
		if err != nil && strings.Contains(err.Error(), "yükleyemedi") {
			return err
		}
		if time.Now().After(deadline) {
			if err != nil {
				return fmt.Errorf("Vector'ün yeni yapılandırmayı yüklediği doğrulanamadı: %v", err)
			}
			return fmt.Errorf("Vector yeni yapılandırmayı %s içinde yüklemedi", timeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

type SimulateRequest struct {
	Sql        string `json:"sql"`
	ServerType string `json:"server_type"`
}

type SimulateResponse struct {
	Category string   `json:"category"`
	Tables   []string `json:"tables"`
	Columns  []string `json:"columns"`
	Error    string   `json:"error,omitempty"`
}

func (pm *PolicyManager) SimulateHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("yöntem desteklenmiyor", "method not allowed"))
		return
	}

	var req SimulateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONErrorFrom(w, http.StatusBadRequest, err)
		return
	}

	category, tables, columns, err := worker.ParseQuery(req.Sql, req.ServerType)
	resp := SimulateResponse{
		Category: category,
		Tables:   tables,
		Columns:  columns,
	}
	if err != nil {
		resp.Error = err.Error()
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

var namedGroupRe = regexp.MustCompile(`\(\?P<[^>]+>`)

// unparsedLogsQuery produces the query that selects rows from the quarantine queue for reprocessing. The pattern and the EXACT text are NEVER added to the SQL text, they return as bound parameters (in a ClickHouse text
// constant the backslash is also an escape character: folding only quotes is not enough, a pattern could break the statement and return rows from the queue or another table).
func unparsedLogsQuery(pattern, policyType string) (string, []interface{}) {
	query := `SELECT CAST(log_id AS String), raw_payload, event_time, source FROM unparsed_logs_queue`
	var args []interface{}
	if pattern == "" {
		return query, args
	}
	if strings.HasPrefix(pattern, "EXACT:") {
		query += " WHERE raw_payload = ?"
		args = append(args, strings.TrimPrefix(pattern, "EXACT:"))
		return query, args
	}
	// Strip named capture group syntax (?P<name>) for ClickHouse match
	re2Pattern := namedGroupRe.ReplaceAllString(pattern, "(")
	if policyType != "DB_RULE" && policyType != "DB_ALERT" {
		query += " WHERE match(raw_payload, ?)"
		args = append(args, re2Pattern)
	}
	return query, args
}

// unparsedIgnoreDeleteQuery produces the delete query that applies a REGEX-type ignore rule retroactively to the quarantine queue (the pattern is a bound parameter).
func unparsedIgnoreDeleteQuery(re2Pattern string) (string, []interface{}) {
	return `ALTER TABLE unparsed_logs_queue DELETE WHERE match(raw_payload, ?) SETTINGS mutations_sync = 1`, []interface{}{re2Pattern}
}

// unparsedCountQuery is the query that counts the same rows as unparsedLogsQuery (the pattern is a bound parameter).
func unparsedCountQuery(pattern, policyType string) (string, []interface{}) {
	q, args := unparsedLogsQuery(pattern, policyType)
	return strings.Replace(q, "SELECT CAST(log_id AS String), raw_payload, event_time, source FROM", "SELECT count() FROM", 1), args
}

// validateReprocessPattern verifies that the reprocessing pattern selects only part of the queue: an empty pattern and a regular expression matching everything
// would select the whole quarantine queue. The error message is shown to the user.
func validateReprocessPattern(pattern, policyType string) error {
	if policyType == "DB_RULE" || policyType == "DB_ALERT" {
		// The pattern of these types is a JSON condition; unparsedLogsQuery applies no filter, it would select the whole queue.
		return errL("bu politika türü için yeniden işleme yapılamaz", "reprocessing is not possible for this policy type")
	}
	if strings.TrimSpace(pattern) == "" {
		return fmt.Errorf("desen boş olamaz: yeniden işlenecek kayıtları seçen bir desen gerekli")
	}
	if strings.HasPrefix(pattern, "EXACT:") {
		if strings.TrimSpace(strings.TrimPrefix(pattern, "EXACT:")) == "" {
			return fmt.Errorf("birebir eşleşme metni boş olamaz")
		}
		return nil
	}
	if len(pattern) > policyRegexMax {
		return fmt.Errorf("düzenli ifade en çok %d bayt olabilir", policyRegexMax)
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return fmt.Errorf("geçersiz düzenli ifade: %v", err)
	}
	if regexMatchesEverything(re) {
		return errL("desen her kaydı eşliyor; bütün kuyruk yeniden işlenemez, daha belirgin bir desen yazın", "the pattern matches every record; the whole queue cannot be reprocessed, write a more specific pattern")
	}
	return nil
}

// reprocessMu: a single reprocessing in the same process (so that two concurrent requests do not send the same rows twice and produce duplicate rows in re-quarantine).
var reprocessMu sync.Mutex

// reprocessWait: the longest time to wait after sending for the worker to write the rows and delete them from the queue (the worker's batch interval is 30 s).
var reprocessWait = 90 * time.Second

// reprocessSender: the connection that writes the queue rows to Vector's internal forwarding input (fake in tests).
var reprocessSender = func() (net.Conn, error) { return net.DialTimeout("tcp", "vector:5140", 10*time.Second) }

// reprocessVectorReady verifies that this node's Vector configuration was written with the current template that resolves the QSRQ prefix (the t= digest of the marker in the first row).
// Right after an upgrade the template may stay old for a few minutes because of the side-by-side switch protection (reconcileIngestGate); a row sent at that time
// has its prefix unresolved and would fall back into the queue with its prefix. If it cannot be verified nothing is sent. Fake in tests.
var reprocessVectorReady = func() error {
	cur, exists, err := readVectorMarker(vectorConfigPath())
	if err != nil {
		return fmt.Errorf("Vector yapılandırması okunamadı: %v", err)
	}
	if !exists {
		return fmt.Errorf("bu düğümde Vector yapılandırması yok")
	}
	if !strings.Contains(cur, " t="+vectorTemplateDigest) {
		return fmt.Errorf("Vector yapılandırması henüz yeni sürüme güncellenmedi (birkaç dakika içinde kendiliğinden güncellenir)")
	}
	return nil
}

// ReprocessHandler reprocesses the rows in the unrecognised logs queue with the current rules ("also process those in the queue" on rule save, Your rules ->
// reprocess). count_only: returns only the number of rows in the queue matching the pattern (over the whole queue; not the last 500 rows of the wizard preview).
//
// Losslessness: rows are sent to Vector by internal forwarding (QSINT) with the prefix "QSRQ:<queue id>:<first arrival>:<source> "; the worker deletes the row in the queue AFTER the event
// (or re-quarantine) is durably written (worker/unparsed_reprocess.go). This endpoint deletes no row itself. Since the event id is derived from the queue
// id, a repeated send does not write a duplicate event; if the row has no time the event time is the row's first arrival time. The response waits for the fate of the sent rows
// (at most reprocessWait): written = passed to the event table, remaining = still not matching the rule and left in the queue, pending = not yet
// processed when the time ran out (sitting in the queue, not lost).
func (pm *PolicyManager) ReprocessHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("yöntem desteklenmiyor", "method not allowed"))
		return
	}

	var req struct {
		Pattern    string `json:"pattern"`
		PolicyType string `json:"policy_type"`
		CountOnly  bool   `json:"count_only"`
	}
	if r.Body == nil || json.NewDecoder(r.Body).Decode(&req) != nil {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("geçersiz istek gövdesi", "invalid request body"))
		return
	}
	if err := validateReprocessPattern(req.Pattern, req.PolicyType); err != nil {
		writeJSONErrorFrom(w, http.StatusBadRequest, err)
		return
	}
	countQ, countArgs := unparsedCountQuery(req.Pattern, req.PolicyType)
	if req.CountOnly {
		auth.SuppressRequestAudit(r) // counting is a read, not a configuration change
		var n uint64
		if err := pm.Repo.Conn.QueryRow(r.Context(), countQ, countArgs...).Scan(&n); err != nil {
			writeJSONErrorLoc(w, http.StatusInternalServerError, L("kuyruk sayılamadı: "+err.Error(), "could not count the queue: "+err.Error()))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"matched": n})
		return
	}

	if !reprocessMu.TryLock() {
		writeJSONErrorLoc(w, http.StatusConflict, L("başka bir yeniden işleme sürüyor; bitince tekrar deneyin", "another reprocessing run is in progress; try again when it finishes"))
		return
	}
	defer reprocessMu.Unlock()

	// If the rule was just written, wait until Vector has loaded the new configuration; if it has not loaded, the rows are NOT SENT (they stay in the queue) and an error is returned.
	if err := pm.waitVectorApplied(r.Context(), 45*time.Second); err != nil {
		writeJSONErrorLoc(w, http.StatusServiceUnavailable, L("yeniden işlenmedi, satırlar kuyrukta: "+err.Error(), "not reprocessed, the lines stay in the queue: "+err.Error()))
		return
	}
	if err := reprocessVectorReady(); err != nil {
		writeJSONErrorLoc(w, http.StatusServiceUnavailable, L("yeniden işlenmedi, satırlar kuyrukta: "+err.Error()+"; birazdan tekrar deneyin",
			"not reprocessed, the lines stay in the queue: "+err.Error()+"; try again shortly"))
		return
	}
	// Without the internal forwarding token Vector does not resolve the prefix (the row is not recognised by its prefix and returns to the queue): stop without sending.
	var internalToken string
	if dbx, dbErr := pm.db(); dbErr == nil {
		internalToken, _ = ingestallow.InternalToken(r.Context(), dbx)
	}
	if !ingestallow.ValidToken(internalToken) {
		writeJSONErrorLoc(w, http.StatusServiceUnavailable, L("iç iletim belirteci yok; yeniden işlenmedi, satırlar kuyrukta", "no internal forwarding token; not reprocessed, the lines stay in the queue"))
		return
	}

	query, queryArgs := unparsedLogsQuery(req.Pattern, req.PolicyType)
	rows, err := pm.Repo.Conn.Query(r.Context(), query, queryArgs...)
	if err != nil {
		writeJSONErrorLoc(w, http.StatusInternalServerError, L("kuyruk okunamadı: "+err.Error(), "could not read the queue: "+err.Error()))
		return
	}
	conn, err := reprocessSender()
	if err != nil {
		rows.Close()
		writeJSONErrorLoc(w, http.StatusBadGateway, L("Vector'e bağlanılamadı, satırlar kuyrukta: "+err.Error(), "could not connect to Vector, the lines stay in the queue: "+err.Error()))
		return
	}

	// Rows are sent as a stream (the queue may be large; only the ids are held in memory). Stop at the first write error: the rest stay in the queue.
	var ids []string
	var selected int
	var writeErr error
	for rows.Next() {
		var id, payload, src string
		var first time.Time
		if err := rows.Scan(&id, &payload, &first, &src); err != nil || payload == "" {
			continue
		}
		selected++
		line := worker.EncodeReprocessPrefix(id, first, src) + strings.ReplaceAll(strings.ReplaceAll(payload, "\r", " "), "\n", " ")
		_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		if _, err := conn.Write([]byte(ingestallow.PrefixLine(internalToken, line) + "\n")); err != nil {
			writeErr = err
			break
		}
		ids = append(ids, id)
	}
	rows.Close()
	conn.Close()

	written, remaining, pending := 0, 0, len(ids)
	if len(ids) > 0 {
		written, remaining, pending = pm.awaitReprocessed(r.Context(), ids, countQ, countArgs)
	}

	details := map[string]any{"pattern": req.Pattern, "policy_type": req.PolicyType, "selected": selected, "sent": len(ids),
		"written": written, "remaining": remaining, "pending": pending}
	outcome := "success"
	if writeErr != nil {
		outcome = "failure"
		details["write_error"] = writeErr.Error()
		log.Printf("[policies] reprocessing: %d/%d rows written to Vector, the rest left in the queue: %v", len(ids), selected, writeErr)
	}
	pm.auditReq(r, AuditCatData, "post_system_policies_reprocess", outcome, "unparsed_logs_queue", "", details)
	if written > 0 {
		InvalidateReportExecCache()
	}

	resp := map[string]any{"status": "success", "reprocessed": len(ids), "written": written, "remaining": remaining, "pending": pending}
	w.Header().Set("Content-Type", "application/json")
	if writeErr != nil {
		resp["status"] = "partial"
		resp["error"] = fmt.Sprintf("Vector'e yazma hatası: %v; gönderilemeyen %s kayıt kuyrukta bırakıldı", writeErr, nTR(int64(selected-len(ids))))
		resp["error_en"] = fmt.Sprintf("error writing to Vector: %v; %s records that could not be sent were left in the queue", writeErr, nEN(int64(selected-len(ids))))
		w.WriteHeader(http.StatusBadGateway)
	}
	json.NewEncoder(w).Encode(resp)
}

// awaitReprocessed waits for the worker to process the sent queue rows: when the worker writes each row as an event or puts it back into
// quarantine it deletes the old id. When the time runs out the ids still there are "pending" (in the queue, not lost). remaining: of those processed, the ones that
// still do not match the rule and return to the queue (with a new id, with the first arrival time) = the current number of queue rows matching the pattern - pending.
func (pm *PolicyManager) awaitReprocessed(ctx context.Context, ids []string, countQ string, countArgs []any) (written, remaining, pending int) {
	deadline := time.Now().Add(reprocessWait)
	pending = len(ids)
	for {
		var n uint64
		if err := pm.Repo.Conn.QueryRow(ctx, "SELECT count() FROM unparsed_logs_queue WHERE CAST(log_id AS String) IN (?)", ids).Scan(&n); err == nil {
			pending = int(n)
		}
		if pending == 0 || time.Now().After(deadline) || ctx.Err() != nil {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(2 * time.Second):
		}
	}
	var now uint64
	if err := pm.Repo.Conn.QueryRow(ctx, countQ, countArgs...).Scan(&now); err == nil {
		remaining = int(now) - pending
	}
	if remaining < 0 {
		remaining = 0
	}
	written = len(ids) - pending - remaining
	if written < 0 {
		written = 0
	}
	return written, remaining, pending
}
