// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/qubesight/control-plane/internal/db"
	"github.com/qubesight/control-plane/internal/humantime"
)

// Ingest policies: a Guardium-style ordered rule set that decides which events from all integrations are logged and which are ignored.
// Policies and rules are in PostgreSQL (031); the single active policy is protected by a partial unique index, changes are made in a single
// transaction. The worker reads the active policy from PostgreSQL every 30 s (internal/worker/ingestpolicy.go). A one-to-one import from a
// Guardium policy is supported (the source rules are for now read from the Guardium policy cache in ClickHouse).

type IngestPolicyManager struct {
	Repo *db.ClickHouseRepo
	GM   *GuardiumManager
	// audit writes the specific self-audit record of a change (SetAuditor); nil: only the generic request record.
	audit func(r *http.Request, category, action, outcome, targetType, targetID string, details map[string]any)
}

// SetAuditor connects the self-audit: save, activate, deactivate, delete and import are recorded with the policy as target.
func (pm *IngestPolicyManager) SetAuditor(a *Assurance) {
	if a != nil {
		pm.audit = a.auditReq
	}
}

func (pm *IngestPolicyManager) auditReq(r *http.Request, action, targetID string, details map[string]any) {
	if pm.audit != nil {
		pm.audit(r, AuditCatConfig, action, "success", "ingest_policy", targetID, details)
	}
}

func NewIngestPolicyManager(repo *db.ClickHouseRepo, gm *GuardiumManager) *IngestPolicyManager {
	return &IngestPolicyManager{Repo: repo, GM: gm}
}

func (pm *IngestPolicyManager) pg() (*sql.DB, error) {
	if pm.GM == nil {
		return nil, errNoDB
	}
	if d := pm.GM.getDB(); d != nil {
		return d, nil
	}
	return nil, errNoDB
}

type ingestCriterionDTO struct {
	Field    string `json:"field"`
	Operator string `json:"operator"`
	Value    string `json:"value,omitempty"`
	Group    string `json:"group,omitempty"`
}

type ingestRuleDTO struct {
	Order       int                  `json:"order"`
	Description string               `json:"description"`
	Action      string               `json:"action"`
	Criteria    []ingestCriterionDTO `json:"criteria"`
	// Mask: "masked record" - the SQL values of the matching event are replaced with a placeholder before storage.
	Mask   bool                `json:"mask"`
	Params ingestRuleParamsDTO `json:"params"`
}

// ingestRuleParamsDTO holds the action-specific settings. Trigger: an extra trigger pattern (regular expression) for SESSION_GATE.
type ingestRuleParamsDTO struct {
	Trigger string `json:"trigger,omitempty"`
	// Tag: the rule tag (letters, digits, _ . : -; at most 64). For actions other than IGNORE it is written to the matching event's additional_info.qs_tag field.
	Tag string `json:"tag,omitempty"`
}

type ingestPolicyDTO struct {
	ID                 string          `json:"id"`
	Name               string          `json:"name"`
	Source             string          `json:"source"`
	GuardiumPolicyName string          `json:"guardium_policy_name,omitempty"`
	Description        string          `json:"description"`
	Enabled            bool            `json:"enabled"`
	RuleCount          int             `json:"rule_count"`
	Rules              []ingestRuleDTO `json:"rules,omitempty"`
	UpdatedAt          time.Time       `json:"updated_at"`
}

// normalizeIngestAction: DIRECT = "write directly" (written as is, without SQL parsing and DB_ALERT); SESSION_GATE = "session-conditional
// recording" (not written until the identity changes in the session). Every unknown value becomes LOG.
func normalizeIngestAction(a string) string {
	a = strings.ToUpper(strings.TrimSpace(a))
	switch a {
	case "IGNORE", "DIRECT", "SESSION_GATE":
		return a
	}
	return "LOG"
}

var ingestRuleTagRE = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,64}$`)

// validateIngestRules checks the rule settings before saving (an invalid trigger pattern would stop the policy from loading on the worker).
// Returns: a (Turkish, English) error message; if both are empty the rules are valid.
func validateIngestRules(rules []ingestRuleDTO) (string, string) {
	for i, r := range rules {
		if tag := strings.TrimSpace(r.Params.Tag); tag != "" && !ingestRuleTagRE.MatchString(tag) {
			return fmt.Sprintf("kural %d: etiket yalnız harf, rakam ve _ . : - içerebilir (en çok 64 karakter)", i+1),
				fmt.Sprintf("rule %d: a tag may only contain letters, digits and _ . : - (at most 64 characters)", i+1)
		}
		t := strings.TrimSpace(r.Params.Trigger)
		if t == "" {
			continue
		}
		if normalizeIngestAction(r.Action) != "SESSION_GATE" {
			return fmt.Sprintf("kural %d: tetik deseni yalnız oturum koşullu kayıt (SESSION_GATE) eyleminde kullanılır", i+1),
				fmt.Sprintf("rule %d: a trigger pattern is only used with session-conditional recording (SESSION_GATE)", i+1)
		}
		if _, err := regexp.Compile("(?is)" + t); err != nil {
			return fmt.Sprintf("kural %d: tetik deseni geçersiz: %v", i+1, err), fmt.Sprintf("rule %d: invalid trigger pattern: %v", i+1, err)
		}
	}
	return "", ""
}

// savePolicy writes the policy and its rules in a single transaction (a policy with the same name is updated). enable: makes the policy the single active policy.
func (pm *IngestPolicyManager) savePolicy(ctx context.Context, p ingestPolicyDTO, rules []ingestRuleDTO, keepOrder bool, enable bool) (string, error) {
	dbx, err := pm.pg()
	if err != nil {
		return "", err
	}
	tx, err := dbx.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback() //nolint:errcheck
	id := strings.TrimSpace(p.ID)
	if id == "" {
		_ = tx.QueryRowContext(ctx, `SELECT id FROM ingest_policies WHERE name = $1`, p.Name).Scan(&id)
	}
	if id == "" {
		id = uuid.NewString()
	}
	if enable {
		if _, err := tx.ExecContext(ctx, `UPDATE ingest_policies SET enabled = FALSE, updated_at = NOW() WHERE enabled AND id <> $1`, id); err != nil {
			return "", err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO ingest_policies (id, name, source, guardium_policy_name, description, enabled, rule_count, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, NOW())
		ON CONFLICT (id) DO UPDATE SET name = EXCLUDED.name, source = EXCLUDED.source, guardium_policy_name = EXCLUDED.guardium_policy_name,
			description = EXCLUDED.description, enabled = EXCLUDED.enabled, rule_count = EXCLUDED.rule_count, updated_at = NOW()`,
		id, p.Name, orStr(p.Source, "qubesight"), p.GuardiumPolicyName, p.Description, enable, len(rules)); err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM ingest_policy_rules WHERE policy_id = $1`, id); err != nil {
		return "", err
	}
	for i, r := range rules {
		order := i + 1
		if keepOrder && r.Order > 0 {
			order = r.Order
		}
		if r.Criteria == nil {
			r.Criteria = []ingestCriterionDTO{}
		}
		cj, _ := json.Marshal(r.Criteria)
		act := normalizeIngestAction(r.Action)
		params := r.Params
		params.Trigger = strings.TrimSpace(params.Trigger)
		params.Tag = strings.TrimSpace(params.Tag)
		if act != "SESSION_GATE" {
			params.Trigger = ""
		}
		if act == "IGNORE" {
			params.Tag = "" // an event that is not written has no tag
		}
		pj, _ := json.Marshal(params)
		mask := r.Mask && act != "IGNORE"
		if _, err := tx.ExecContext(ctx, `INSERT INTO ingest_policy_rules (policy_id, rule_order, description, action, criteria, mask, params) VALUES ($1, $2, $3, $4, $5::jsonb, $6, $7::jsonb)
			ON CONFLICT (policy_id, rule_order) DO UPDATE SET description = EXCLUDED.description, action = EXCLUDED.action, criteria = EXCLUDED.criteria,
				mask = EXCLUDED.mask, params = EXCLUDED.params, updated_at = NOW()`,
			id, order, strings.TrimSpace(r.Description), act, string(cj), mask, string(pj)); err != nil {
			return "", err
		}
	}
	return id, tx.Commit()
}

// IngestPoliciesHandler handles GET/POST/DELETE /api/v1/ingest/policies.
func (pm *IngestPolicyManager) IngestPoliciesHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	switch r.Method {
	case http.MethodGet:
		list, err := pm.listPolicies(ctx, r.URL.Query().Get("id"))
		if err != nil {
			writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("listeleme başarısız: ", "listing failed: ", err))
			return
		}
		json.NewEncoder(w).Encode(map[string]interface{}{"policies": list})
		return

	case http.MethodPost:
		var req struct {
			ID          string          `json:"id,omitempty"`
			Name        string          `json:"name"`
			Description string          `json:"description"`
			Enabled     *bool           `json:"enabled,omitempty"`
			Rules       []ingestRuleDTO `json:"rules"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONErrorLoc(w, http.StatusBadRequest, locPrefix("Geçersiz istek gövdesi: ", "Invalid request body: ", err))
			return
		}
		name := strings.TrimSpace(req.Name)
		if name == "" {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("name zorunludur", "name is required"))
			return
		}
		if tr, en := validateIngestRules(req.Rules); tr != "" {
			writeJSONErrorLoc(w, http.StatusBadRequest, L(tr, en))
			return
		}
		enabled := req.Enabled != nil && *req.Enabled
		id, err := pm.savePolicy(ctx, ingestPolicyDTO{ID: req.ID, Name: name, Source: "qubesight", Description: req.Description}, req.Rules, false, enabled)
		if err != nil {
			writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("kayıt başarısız: ", "save failed: ", err))
			return
		}
		pm.auditReq(r, "ingest_policy_saved", id, map[string]any{"name": name, "rules": len(req.Rules), "enabled": enabled})
		json.NewEncoder(w).Encode(map[string]interface{}{
			"status": "success",
			"message": fmt.Sprintf("'%s' politikası kaydedildi (%d kural)%s", name, len(req.Rules),
				map[bool]string{true: " ve ETKİN hale getirildi — worker 30 sn içinde uygulamaya alır", false: ""}[enabled]),
			"message_en": fmt.Sprintf("Policy '%s' saved (%s)%s", name, enCount(len(req.Rules), "rule", "rules"),
				map[bool]string{true: " and ACTIVATED — the worker applies it within 30 s", false: ""}[enabled]),
			"id": id,
		})
		return

	case http.MethodDelete:
		id := strings.TrimSpace(r.URL.Query().Get("id"))
		if id == "" {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("id zorunludur", "id is required"))
			return
		}
		dbx, err := pm.pg()
		if err != nil {
			writeJSONErrorFrom(w, http.StatusServiceUnavailable, err)
			return
		}
		var name string
		if err := dbx.QueryRowContext(ctx, `DELETE FROM ingest_policies WHERE id = $1 RETURNING name`, id).Scan(&name); err != nil && !errors.Is(err, sql.ErrNoRows) {
			writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("silme başarısız: ", "delete failed: ", err))
			return
		}
		pm.auditReq(r, "ingest_policy_deleted", id, map[string]any{"name": name, "found": name != ""})
		json.NewEncoder(w).Encode(map[string]interface{}{"status": "success", "message": "Politika silindi", "message_en": "Policy deleted"})
		return
	}
	writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("GET/POST/DELETE kullanın", "Use GET/POST/DELETE"))
}

func (pm *IngestPolicyManager) listPolicies(ctx context.Context, onlyID string) ([]ingestPolicyDTO, error) {
	dbx, err := pm.pg()
	if err != nil {
		return nil, err
	}
	rows, err := dbx.QueryContext(ctx, `SELECT id, name, source, guardium_policy_name, description, enabled, rule_count, updated_at
		FROM ingest_policies WHERE ($1 = '' OR id = $1) ORDER BY updated_at DESC`, onlyID)
	if err != nil {
		return nil, err
	}
	out := make([]ingestPolicyDTO, 0)
	for rows.Next() {
		var p ingestPolicyDTO
		if err := rows.Scan(&p.ID, &p.Name, &p.Source, &p.GuardiumPolicyName, &p.Description, &p.Enabled, &p.RuleCount, &p.UpdatedAt); err == nil {
			out = append(out, p)
		}
	}
	rows.Close()
	for i := range out {
		rules, err := loadIngestPolicyRules(ctx, dbx, out[i].ID)
		if err != nil {
			continue
		}
		out[i].Rules = rules
		out[i].RuleCount = len(rules)
	}
	return out, nil
}

func loadIngestPolicyRules(ctx context.Context, dbx *sql.DB, policyID string) ([]ingestRuleDTO, error) {
	rows, err := dbx.QueryContext(ctx, `SELECT rule_order, description, action, criteria, mask, params FROM ingest_policy_rules WHERE policy_id = $1 ORDER BY rule_order`, policyID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	rules := make([]ingestRuleDTO, 0)
	for rows.Next() {
		var r ingestRuleDTO
		var cj, pj []byte
		if rows.Scan(&r.Order, &r.Description, &r.Action, &cj, &r.Mask, &pj) == nil {
			_ = json.Unmarshal(cj, &r.Criteria)
			_ = json.Unmarshal(pj, &r.Params)
			if r.Criteria == nil {
				r.Criteria = []ingestCriterionDTO{}
			}
			rules = append(rules, r)
		}
	}
	return rules, rows.Err()
}

// setActive makes the policy the single active policy (enable=false: all policies are turned off; events are written without a policy).
func (pm *IngestPolicyManager) setActive(ctx context.Context, id string, enable bool) error {
	dbx, err := pm.pg()
	if err != nil {
		return err
	}
	tx, err := dbx.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	if _, err := tx.ExecContext(ctx, `UPDATE ingest_policies SET enabled = FALSE, updated_at = NOW() WHERE enabled`); err != nil {
		return err
	}
	if enable {
		res, err := tx.ExecContext(ctx, `UPDATE ingest_policies SET enabled = TRUE, updated_at = NOW() WHERE id = $1`, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return errL("politika bulunamadı", "policy not found")
		}
	}
	return tx.Commit()
}

// IngestPolicyActivateHandler handles POST /api/v1/ingest/policies/activate {id, enabled}.
func (pm *IngestPolicyManager) IngestPolicyActivateHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.Method != http.MethodPost {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("POST gerekli", "POST required"))
		return
	}
	var req struct {
		ID     string `json:"id"`
		Enable *bool  `json:"enable"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ID == "" {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("id zorunludur", "id is required"))
		return
	}
	enable := true
	if req.Enable != nil {
		enable = *req.Enable
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if err := pm.setActive(ctx, req.ID, enable); err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	msg := L("Politika kapatıldı — tüm olaylar yazılır", "Policy turned off — every event is recorded")
	action := "ingest_policy_deactivated"
	if enable {
		msg = L("Politika ETKİN — worker 30 sn içinde uygulamaya alır", "Policy ACTIVE — the worker applies it within 30 s")
		action = "ingest_policy_activated"
	}
	pm.auditReq(r, action, req.ID, map[string]any{"enabled": enable})
	json.NewEncoder(w).Encode(map[string]interface{}{"status": "success", "message": msg.TR, "message_en": msg.EN, "enabled": enable})
}

// IngestPolicyGuardiumListHandler handles GET /api/v1/ingest/policies/guardium -
// lists the Guardium policies synchronized to QubeSight (with rule counts).
func (pm *IngestPolicyManager) IngestPolicyGuardiumListHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()

	rows, err := pm.Repo.Conn.Query(ctx, `
		SELECT p.policy_name AS name, countIf(r.policy_name != '') AS rules
		FROM (SELECT policy_name FROM guardium_policies FINAL) p
		LEFT JOIN (SELECT policy_name FROM guardium_policy_rules FINAL) r
		ON r.policy_name = p.policy_name
		GROUP BY name
		ORDER BY rules DESC
		LIMIT 100`)
	if err != nil {
		writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("Guardium politikaları okunamadı: ", "Guardium policies could not be read: ", err))
		return
	}
	defer rows.Close()
	type gp struct {
		Name  string `json:"name"`
		Rules uint64 `json:"rules"`
	}
	list := make([]gp, 0)
	for rows.Next() {
		var g gp
		if rows.Scan(&g.Name, &g.Rules) == nil {
			list = append(list, g)
		}
	}
	json.NewEncoder(w).Encode(map[string]interface{}{"guardium_policies": list})
}

// IngestPolicyGuardiumImportHandler handles POST /api/v1/ingest/policies/guardium/import
// {policy_name, activate} - converts the rules of the selected Guardium policy one to one
// into a QubeSight ingest policy (action + criteria + group references).
func (pm *IngestPolicyManager) IngestPolicyGuardiumImportHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.Method != http.MethodPost {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("POST gerekli", "POST required"))
		return
	}
	var req struct {
		PolicyName string `json:"policy_name"`
		Activate   *bool  `json:"activate"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.PolicyName) == "" {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("policy_name zorunludur", "policy_name is required"))
		return
	}
	activate := true
	if req.Activate != nil {
		activate = *req.Activate
	}

	ctx, cancel := context.WithTimeout(r.Context(), 120*time.Second)
	defer cancel()

	// 1) Fetch the Guardium rules
	rows, err := pm.Repo.Conn.Query(ctx, `
		SELECT rule_order, rule_description, actions_json, parameters_json
		FROM guardium_policy_rules FINAL
		WHERE policy_name = ?
		ORDER BY rule_order`, req.PolicyName)
	if err != nil {
		writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("Guardium kuralları okunamadı: ", "Guardium rules could not be read: ", err))
		return
	}
	type grule struct {
		Order       int    `ch:"rule_order"`
		Description string `ch:"rule_description"`
		ActionsJSON string `ch:"actions_json"`
		ParamsJSON  string `ch:"parameters_json"`
	}
	grules := make([]grule, 0)
	for rows.Next() {
		var g grule
		var order uint32
		if rows.Scan(&order, &g.Description, &g.ActionsJSON, &g.ParamsJSON) == nil {
			g.Order = int(order)
			grules = append(grules, g)
		}
	}
	rows.Close()
	if len(grules) == 0 {
		writeJSONErrorLoc(w, http.StatusBadRequest, Lf("'%s' politikasında kural bulunamadı (önce Entegrasyonlar > Politika Senkronizasyonu)", "No rules found in policy '%s' (run Integrations > Policy Sync first)", req.PolicyName))
		return
	}

	// 2) Convert the rule criteria and actions
	newName := "Guardium: " + req.PolicyName
	paramField := func(name string) string {
		n := strings.ToLower(strings.TrimSpace(name))
		switch {
		case strings.Contains(n, "source program"):
			return "source_program"
		case strings.Contains(n, "client ip"):
			return "client_ip"
		case strings.Contains(n, "server ip"):
			return "server_ip"
		case strings.Contains(n, "client host"):
			return "client_hostname"
		case strings.Contains(n, "server host"):
			return "server_hostname"
		case strings.Contains(n, "os user"):
			return "os_user"
		case strings.Contains(n, "service name"):
			return "service_name"
		case strings.Contains(n, "database type") || strings.Contains(n, "db type"):
			return "server_type"
		case n == "database name" || n == "db name" || strings.Contains(n, "database name"):
			return "db_name"
		case n == "database user" || n == "db user" || strings.Contains(n, "db user") || strings.Contains(n, "database user"):
			return "db_user"
		case n == "object" || strings.Contains(n, "object"):
			return "objects"
		case n == "command" || strings.Contains(n, "command"):
			return "command"
		}
		return ""
	}

	mapped, skipped := 0, 0
	var rules []ingestRuleDTO
	for _, g := range grules {
		action := "LOG"
		var actions []struct {
			ActionName string `json:"action_name"`
		}
		if json.Unmarshal([]byte(g.ActionsJSON), &actions) == nil {
			for _, a := range actions {
				an := strings.ToUpper(a.ActionName)
				if strings.Contains(an, "IGNORE") {
					action = "IGNORE"
					break
				}
			}
		}

		var params []struct {
			ParameterName     string `json:"parameter_name"`
			ParameterOperator string `json:"parameter_operator"`
			ParameterValue    string `json:"parameter_value"`
			GroupID           int64  `json:"group_id"`
		}
		if g.ParamsJSON != "" && g.ParamsJSON != "null" {
			_ = json.Unmarshal([]byte(g.ParamsJSON), &params)
		}
		criteria := make([]ingestCriterionDTO, 0, len(params))
		for _, p := range params {
			field := paramField(p.ParameterName)
			if field == "" || strings.TrimSpace(p.ParameterValue) == "" {
				skipped++
				continue
			}
			op := strings.ToLower(p.ParameterOperator)
			c := ingestCriterionDTO{Field: field}
			if strings.Contains(op, "group") {
				c.Operator = "in_group"
				if strings.Contains(op, "not") {
					c.Operator = "not_in_group"
				}
				c.Group = p.ParameterValue
			} else {
				c.Operator = "eq"
				if strings.Contains(op, "not") {
					c.Operator = "neq"
				}
				c.Value = p.ParameterValue
			}
			criteria = append(criteria, c)
		}

		rules = append(rules, ingestRuleDTO{Order: g.Order, Description: g.Description, Action: action, Criteria: criteria})
		mapped++
	}
	id, err := pm.savePolicy(ctx, ingestPolicyDTO{Name: newName, Source: "guardium", GuardiumPolicyName: req.PolicyName,
		Description: fmt.Sprintf("Guardium '%s' politikasından birebir aktarıldı (%s)", req.PolicyName, humantime.DateTime(time.Now(), "tr"))}, rules, true, activate)
	if err != nil {
		writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("politika kaydı başarısız: ", "saving the policy failed: ", err))
		return
	}

	pm.auditReq(r, "ingest_policy_imported", id, map[string]any{"name": newName, "guardium_policy": req.PolicyName, "mapped": mapped, "skipped": skipped, "enabled": activate})
	msg := fmt.Sprintf("Guardium '%s' → %s kural birebir aktarıldı (%s desteklenmeyen kriter atlandı)", req.PolicyName, nTR(int64(mapped)), nTR(int64(skipped)))
	msgEN := fmt.Sprintf("Guardium '%s' → %s imported one to one (%s skipped)", req.PolicyName, enCount(mapped, "rule", "rules"), enCount(skipped, "unsupported criterion", "unsupported criteria"))
	if activate {
		msg += " ve ETKİN hale getirildi — worker 30 sn içinde uygular"
		msgEN += " and ACTIVATED — the worker applies it within 30 s"
	}
	json.NewEncoder(w).Encode(map[string]interface{}{
		"status": "success", "message": msg, "message_en": msgEN, "id": id, "mapped": mapped, "skipped": skipped,
	})
}
