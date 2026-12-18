// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"database/sql"
	"errors"
	"net/http"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/sensitive"
)

func (a *Assurance) handleSensitiveOverview(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, alertReaderRoles...); !ok {
		return
	}
	ov, err := a.Sensitive.Overview(r.Context(), queryInt(r, "days", 30), r.URL.Query().Get("min_level"))
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, ov)
}

func (a *Assurance) handleSensitiveCatalog(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, alertReaderRoles...); !ok {
		return
	}
	q := r.URL.Query()
	list, total, err := a.Sensitive.List(r.Context(), CatalogFilter{Level: q.Get("level"), MinLevel: q.Get("min_level"), Label: q.Get("label"), Source: q.Get("source"), Q: q.Get("q"),
		Limit: queryInt(r, "limit", 100), Offset: queryInt(r, "offset", 0)})
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"total": total, "entries": list})
}

func (a *Assurance) handleSensitiveSetManual(w http.ResponseWriter, r *http.Request) {
	u, ok := requireRole(w, r, auth.RoleAdmin)
	if !ok {
		return
	}
	var body struct {
		DBName string   `json:"db_name"`
		Object string   `json:"object"`
		Level  string   `json:"level"`
		Labels []string `json:"labels"`
		Note   string   `json:"note"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if err := a.Sensitive.SetManual(r.Context(), body.DBName, body.Object, body.Level, body.Labels, body.Note, u.Username); err != nil {
		writeJSONErrorFrom(w, http.StatusBadRequest, err)
		return
	}
	a.auditReq(r, AuditCatSensitive, "label_set", "success", "object", body.DBName+"."+body.Object, map[string]any{"level": body.Level, "labels": body.Labels, "note": body.Note})
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

func (a *Assurance) handleSensitiveClearManual(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, auth.RoleAdmin); !ok {
		return
	}
	dbn, obj := r.URL.Query().Get("db_name"), r.URL.Query().Get("object")
	if err := a.Sensitive.ClearManual(r.Context(), dbn, obj); err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	a.auditReq(r, AuditCatSensitive, "label_cleared", "success", "object", dbn+"."+obj, nil)
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

func (a *Assurance) handleSensitiveReclassify(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, auth.RoleAdmin, auth.RoleAnalyst); !ok {
		return
	}
	res, err := a.Sensitive.Reclassify(r.Context())
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	a.auditReq(r, AuditCatSensitive, "reclassify", "success", "catalog", "", map[string]any{"classified": res.Classified, "inventory": res.Inventory})
	writeJSON(w, http.StatusOK, res)
}

func (a *Assurance) handleSensitiveRules(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, alertReaderRoles...); !ok {
		return
	}
	rules, err := a.Sensitive.RuleList(r.Context())
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	if ex, err := a.Sensitive.ListExceptions(r.Context()); err == nil {
		for i := range rules {
			rules[i].Exceptions = ex[rules[i].ID]
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"rules": rules})
}

func (a *Assurance) handleSensitiveRuleSave(w http.ResponseWriter, r *http.Request) {
	u, ok := requireRole(w, r, auth.RoleAdmin)
	if !ok {
		return
	}
	var body struct {
		sensitive.Rule
		Enabled *bool `json:"enabled"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	body.Rule.ID = r.PathValue("id")
	enabled := true
	if body.Enabled != nil {
		enabled = *body.Enabled
	}
	// Built-in rule: if content was sent (name filled) its editable fields are saved; if only "enabled" was sent it is turned on/off.
	for _, b := range sensitive.AllBuiltinRules() {
		if b.ID == body.Rule.ID && body.Rule.Name != "" {
			merged, err := a.Sensitive.SaveBuiltinOverride(r.Context(), b.ID, body.Rule, enabled, u.Username)
			if err != nil {
				writeJSONErrorFrom(w, http.StatusBadRequest, err)
				return
			}
			a.auditReq(r, AuditCatSensitive, "rule_saved", "success", "sensitivity_rule", b.ID, map[string]any{"built_in": true, "name": b.Name,
				"tokens": len(merged.Tokens), "prefixes": len(merged.Prefixes), "values": len(merged.Values), "weight": merged.Weight})
			a.reclassifyAsync()
			writeJSON(w, http.StatusOK, RuleInfo{Rule: merged, Enabled: enabled, BuiltIn: true, Overridden: true})
			return
		}
		if b.ID == body.Rule.ID {
			if err := a.Sensitive.SetBuiltinRuleEnabled(r.Context(), b.ID, enabled); err != nil {
				writeJSONErrorFrom(w, http.StatusBadRequest, err)
				return
			}
			a.auditReq(r, AuditCatSensitive, "rule_toggled", "success", "sensitivity_rule", b.ID, map[string]any{"enabled": enabled})
			writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
			return
		}
	}
	// On a custom rule, if only "enabled" was sent (the key in the list) the rule is only enabled/disabled without changing its content.
	// A new rule (POST, no id) with an empty name does not come here: instead of "rule not found" the save validation says "rule name is required" (2.0.133 rehearsal finding).
	if isCustomRuleToggle(body.Rule.ID, body.Rule.Name, body.Enabled != nil) {
		if err := a.Sensitive.SetCustomRuleEnabled(r.Context(), body.Rule.ID, enabled); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				writeJSONErrorLoc(w, http.StatusNotFound, L("kural bulunamadı", "rule not found"))
				return
			}
			writeJSONErrorFrom(w, http.StatusBadRequest, err)
			return
		}
		a.auditReq(r, AuditCatSensitive, "rule_toggled", "success", "sensitivity_rule", body.Rule.ID, map[string]any{"enabled": enabled})
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
		return
	}
	ri, err := a.Sensitive.SaveRule(r.Context(), body.Rule, enabled, u.Username)
	if err != nil {
		writeJSONErrorFrom(w, http.StatusBadRequest, err)
		return
	}
	a.auditReq(r, AuditCatSensitive, "rule_saved", "success", "sensitivity_rule", ri.ID, map[string]any{"name": ri.Name, "label": ri.Label, "weight": ri.Weight})
	writeJSON(w, http.StatusOK, ri)
}

// handleSensitiveRuleTest tries a rule (without saving) on sample values: which values matched, the ratio, the evidence. Raw values are not stored.
func (a *Assurance) handleSensitiveRuleTest(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, auth.RoleAdmin, auth.RoleAnalyst); !ok {
		return
	}
	var body struct {
		Rule       sensitive.Rule `json:"rule"`
		ColumnName string         `json:"column_name"`
		ColumnType string         `json:"column_type"`
		Values     []string       `json:"values"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if len(body.Values) > 500 {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("en çok 500 örnek değer denenebilir", "at most 500 sample values can be tested"))
		return
	}
	rule := body.Rule.Normalize()
	rule.ID = "test_rule"
	if rule.Name == "" {
		rule.Name = "Sınama kuralı"
	}
	if rule.Label == "" {
		rule.Label = sensitive.LabelPII
	}
	if rule.Weight < 1 || rule.Weight > 100 {
		rule.Weight = 60
	}
	if err := sensitive.ValidateRule(rule); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"valid": false, "error": err.Error()})
		return
	}
	sc, errs := sensitive.NewScanner([]sensitive.Rule{rule})
	if len(errs) > 0 {
		writeJSON(w, http.StatusOK, map[string]any{"valid": false, "error": errs[0].Error()})
		return
	}
	colType := body.ColumnType
	if colType == "" {
		colType = "text"
	}
	meta := sensitive.ColumnMeta{Name: body.ColumnName, Type: colType, Kind: sensitive.KindOfType(colType)}
	res := sc.Evaluate(meta, body.Values)
	flags := sc.MatchFlags(body.Values)
	matches := 0
	for _, f := range flags {
		if f {
			matches++
		}
	}
	// So that a column name rule can be tried too: the name evidence also returns.
	writeJSON(w, http.StatusOK, map[string]any{"valid": true, "error": "", "flags": flags, "matches": matches, "sampled": len(body.Values), "result": res})
}

func (a *Assurance) handleSensitiveRuleDelete(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, auth.RoleAdmin); !ok {
		return
	}
	// A built-in rule is not deleted: its saved content is deleted (return to the default).
	if _, ok := builtinRule(r.PathValue("id")); ok {
		if err := a.Sensitive.ResetBuiltinOverride(r.Context(), r.PathValue("id")); err != nil {
			writeJSONErrorLoc(w, http.StatusInternalServerError, L("kural varsayılana döndürülemedi", "the rule could not be reset"))
			return
		}
		a.auditReq(r, AuditCatSensitive, "rule_reset", "success", "sensitivity_rule", r.PathValue("id"), nil)
		a.reclassifyAsync()
		writeJSON(w, http.StatusOK, map[string]any{"status": "reset"})
		return
	}
	if err := a.Sensitive.DeleteRule(r.Context(), r.PathValue("id")); err != nil {
		code := http.StatusInternalServerError
		if errors.Is(err, sql.ErrNoRows) {
			code = http.StatusNotFound
		}
		writeJSONErrorLoc(w, code, L("kural silinemedi", "rule could not be deleted"))
		return
	}
	a.auditReq(r, AuditCatSensitive, "rule_deleted", "success", "sensitivity_rule", r.PathValue("id"), nil)
	writeJSON(w, http.StatusOK, map[string]any{"status": "deleted"})
}

func (a *Assurance) handleSensitiveAccess(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, alertReaderRoles...); !ok {
		return
	}
	q := r.URL.Query()
	if q.Get("object") == "" {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("object parametresi zorunlu", "the object parameter is required"))
		return
	}
	rows, err := a.Sensitive.ObjectAccessMatrix(r.Context(), q.Get("db_name"), q.Get("object"), queryInt(r, "days", 0))
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	if rows == nil {
		rows = []AccessEvent{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"access": rows})
}

// isCustomRuleToggle: if the body carries only "enabled" (name empty) and targets an existing rule (path id) the custom rule is only enabled/disabled.
func isCustomRuleToggle(id, name string, hasEnabled bool) bool {
	return id != "" && name == "" && hasEnabled
}
