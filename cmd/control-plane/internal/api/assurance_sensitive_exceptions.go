// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/sensitive"
)

// Editing the sensitive data rules and false alarms (2.0.81).
//
//   - The content of a built-in rule (word and prefix list, value list, pattern, name hints, weight, thresholds) can be changed by the administrator. The identity,
//     target, kind, label and validator come from the definition in code (rules with validators depend on the checksum algorithm). "Return to default"
//     deletes the saved content.
//   - False alarm: when a finding is marked false alarm an exception is added to that rule: "this rule is not applied to this column (or this table)".
//     The finding is deleted at once; the active scan and discovery from the logs do not write a finding matching the exception in later runs; the catalogue is reclassified.
//     If the finding came with column name evidence the matching word can also be removed from the rule's list (it affects all databases; optional).
//     Marking and exception deletion are written to the Assurance audit record.

// RuleException is a place where a rule is not applied. '*' matches everything.
type RuleException struct {
	ID        int64     `json:"id"`
	RuleID    string    `json:"rule_id"`
	Source    string    `json:"source"` // scan | log | *
	DB        string    `json:"db_name"`
	Object    string    `json:"object"`
	Column    string    `json:"column"`
	Reason    string    `json:"reason"`
	Matched   string    `json:"matched"`
	CreatedBy string    `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
}

// applyBuiltinOverride: the editable fields of a built-in rule are replaced with the saved content; the identity/target/kind/label/validator/name from code.
func applyBuiltinOverride(b, o sensitive.Rule) sensitive.Rule {
	b.Tokens, b.Prefixes, b.Values, b.NameHints = o.Tokens, o.Prefixes, o.Values, o.NameHints
	if o.Pattern != "" {
		b.Pattern = o.Pattern
	}
	if o.Weight > 0 {
		b.Weight = o.Weight
	}
	if o.MinRatio > 0 {
		b.MinRatio = o.MinRatio
	}
	if o.MinMatches > 0 {
		b.MinMatches = o.MinMatches
	}
	if o.Match != "" {
		b.Match = o.Match
	}
	return b
}

func builtinRule(id string) (sensitive.Rule, bool) {
	for _, b := range sensitive.AllBuiltinRules() {
		if b.ID == id {
			return b, true
		}
	}
	return sensitive.Rule{}, false
}

func cleanWords(in []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, v := range in {
		v = strings.ToLower(strings.TrimSpace(v))
		if v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

// SaveBuiltinOverride saves the content of a built-in rule (validated with ValidateRule).
func (s *SensitiveService) SaveBuiltinOverride(ctx context.Context, id string, in sensitive.Rule, enabled bool, by string) (sensitive.Rule, error) {
	db := s.pg()
	if db == nil {
		return sensitive.Rule{}, errSensitiveNoDB
	}
	b, ok := builtinRule(id)
	if !ok {
		return sensitive.Rule{}, errors.New("yerleşik kural bulunamadı")
	}
	in.Tokens, in.Prefixes, in.NameHints = cleanWords(in.Tokens), cleanWords(in.Prefixes), cleanWords(in.NameHints)
	vals := []string{}
	for _, v := range in.Values {
		if v = strings.TrimSpace(v); v != "" {
			vals = append(vals, v)
		}
	}
	in.Values, in.Pattern = vals, strings.TrimSpace(in.Pattern)
	if in.Weight < 0 || in.Weight > 100 || in.MinRatio < 0 || in.MinRatio > 100 || in.MinMatches < 0 || in.MinMatches > 1000 {
		return sensitive.Rule{}, errors.New("ağırlık 1-100, en az oran 0-100, en az eşleşme 0-1000 arasında olmalı")
	}
	if in.Match != "" && in.Match != "exact" && in.Match != "token" {
		return sensitive.Rule{}, errors.New("eşleşme türü exact ya da token olmalı")
	}
	merged := applyBuiltinOverride(b, in)
	if merged.EffectiveKind() == sensitive.KindTokens && len(merged.Tokens) == 0 && len(merged.Prefixes) == 0 {
		return sensitive.Rule{}, errors.New("sözcük ya da ön ek listesi boş olamaz (kuralı kapatmak için devre dışı bırakın)")
	}
	if merged.EffectiveKind() == sensitive.KindList && len(merged.Values) == 0 {
		return sensitive.Rule{}, errors.New("değer listesi boş olamaz (kuralı kapatmak için devre dışı bırakın)")
	}
	if err := sensitive.ValidateRule(merged); err != nil {
		return sensitive.Rule{}, err
	}
	_, err := db.ExecContext(ctx, `INSERT INTO sensitivity_rules (id, name, label, built_in, enabled, overridden, weight, tokens, prefixes, list_values, pattern, name_hints,
		min_ratio, min_matches, match_mode, created_by) VALUES ($1, $1, 'x', TRUE, $2, TRUE, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
		ON CONFLICT (id) DO UPDATE SET enabled = $2, overridden = TRUE, weight = $3, tokens = $4, prefixes = $5, list_values = $6, pattern = $7, name_hints = $8,
		min_ratio = $9, min_matches = $10, match_mode = $11, updated_at = NOW()`,
		id, enabled, merged.Weight, jsonOrEmpty(merged.Tokens, "[]"), jsonOrEmpty(merged.Prefixes, "[]"), jsonOrEmpty(merged.Values, "[]"), merged.Pattern,
		jsonOrEmpty(merged.NameHints, "[]"), merged.MinRatio, merged.MinMatches, merged.Match, by)
	return merged, err
}

// ResetBuiltinOverride deletes the saved content of a built-in rule (the definition in code takes effect; the on/off state is kept).
func (s *SensitiveService) ResetBuiltinOverride(ctx context.Context, id string) error {
	db := s.pg()
	if db == nil {
		return errSensitiveNoDB
	}
	if _, ok := builtinRule(id); !ok {
		return sql.ErrNoRows
	}
	_, err := db.ExecContext(ctx, `UPDATE sensitivity_rules SET overridden = FALSE, tokens = '[]', prefixes = '[]', list_values = '[]', pattern = '', name_hints = '[]',
		weight = 0, min_ratio = 0, min_matches = 0, match_mode = '', updated_at = NOW() WHERE id = $1 AND built_in = TRUE`, id)
	return err
}

// ListExceptions returns the rule exceptions by rule id.
func (s *SensitiveService) ListExceptions(ctx context.Context) (map[string][]RuleException, error) {
	db := s.pg()
	if db == nil {
		return nil, errSensitiveNoDB
	}
	rows, err := db.QueryContext(ctx, `SELECT id, rule_id, source, db_name, object, column_name, reason, matched, created_by, created_at FROM sensitivity_rule_exceptions ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]RuleException{}
	for rows.Next() {
		var e RuleException
		if err := rows.Scan(&e.ID, &e.RuleID, &e.Source, &e.DB, &e.Object, &e.Column, &e.Reason, &e.Matched, &e.CreatedBy, &e.CreatedAt); err != nil {
			return nil, err
		}
		e.CreatedAt = e.CreatedAt.UTC()
		out[e.RuleID] = append(out[e.RuleID], e)
	}
	return out, rows.Err()
}

type sqlExecer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// exceptionMatch: whether exception e matches the (db, object, column, source) expressions of the finding row (case-insensitive; '*' matches everything).
func exceptionMatch(src, dbExpr, objExpr, colExpr string) string {
	return `e.rule_id = f.rule_id AND e.source IN ('*', '` + src + `')
		AND (e.db_name = '*' OR lower(e.db_name) = lower(` + dbExpr + `))
		AND (e.object = '*' OR lower(e.object) = lower(` + objExpr + `))
		AND (e.column_name = '*' OR lower(e.column_name) = lower(` + colExpr + `))`
}

const scanFindingObject = `CASE WHEN f.schema_name <> '' THEN f.schema_name || '.' || f.table_name ELSE f.table_name END`

// purgeScanExceptions deletes the scan findings that match the exception (in scan writing and in marking).
func purgeScanExceptions(ctx context.Context, x sqlExecer) (int64, error) {
	res, err := x.ExecContext(ctx, `DELETE FROM scan_findings f USING sensitivity_rule_exceptions e WHERE `+exceptionMatch("scan", "f.db_name", scanFindingObject, "f.column_name"))
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// purgeLogExceptions deletes the log discovery findings that match the exception.
func purgeLogExceptions(ctx context.Context, x sqlExecer) (int64, error) {
	res, err := x.ExecContext(ctx, `DELETE FROM log_findings f USING sensitivity_rule_exceptions e WHERE `+exceptionMatch("log", "f.db_name", "f.obj", "f.column_name"))
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// FalsePositiveRequest is the marking of a finding as a false alarm.
type FalsePositiveRequest struct {
	Source     string `json:"source"` // the source of the finding (scan | log); the exception is applied to both sources
	DB         string `json:"db_name"`
	Object     string `json:"object"`
	Column     string `json:"column"`
	RuleID     string `json:"rule_id"`
	Scope      string `json:"scope"` // column (default) | table
	Reason     string `json:"reason"`
	RemoveWord bool   `json:"remove_word"` // also remove the matched word in the column name evidence from the rule's list
}

// FalsePositiveResult is the result of the marking.
type FalsePositiveResult struct {
	Exception   RuleException `json:"exception"`
	Removed     int64         `json:"removed"`      // deleted finding rows (two sources)
	RemovedWord string        `json:"removed_word"` // the word removed from the rule (empty if none)
	Rule        string        `json:"rule"`
	How         string        `json:"how"`
	Matched     string        `json:"matched"`
}

type fpInputError struct{ error }

// MarkFalsePositive: finds the finding, adds an exception to the rule, (if requested) removes the matched word from the rule, deletes the matching findings.
func (a *Assurance) MarkFalsePositive(ctx context.Context, req FalsePositiveRequest, by string) (FalsePositiveResult, error) {
	db := a.pg()
	if db == nil {
		return FalsePositiveResult{}, errScanNoDB
	}
	if req.Source != "scan" && req.Source != "log" {
		return FalsePositiveResult{}, fpInputError{errors.New("kaynak scan ya da log olmalı")}
	}
	if req.Scope == "" {
		req.Scope = "column"
	}
	if req.Scope != "column" && req.Scope != "table" {
		return FalsePositiveResult{}, fpInputError{errors.New("kapsam column ya da table olmalı")}
	}
	if strings.TrimSpace(req.Object) == "" || strings.TrimSpace(req.RuleID) == "" || strings.TrimSpace(req.Column) == "" {
		return FalsePositiveResult{}, fpInputError{errors.New("nesne, sütun ve kural zorunlu")}
	}
	req.Reason = truncate(strings.TrimSpace(req.Reason), 1000)
	// Does the finding really exist (from the combined list; the evidence and the rule name are written to the marking and the audit record).
	var f SensitiveFinding
	err := db.QueryRowContext(ctx, `SELECT how, matched, rule_name FROM (`+sensitiveFindingsUnion+`) AS u
		WHERE source = $1 AND db_name = $2 AND object = $3 AND column_name = $4 AND rule_id = $5 LIMIT 1`,
		req.Source, req.DB, req.Object, req.Column, req.RuleID).Scan(&f.How, &f.Matched, &f.Rule)
	if errors.Is(err, sql.ErrNoRows) {
		return FalsePositiveResult{}, sql.ErrNoRows
	}
	if err != nil {
		return FalsePositiveResult{}, err
	}
	col := req.Column
	if req.Scope == "table" {
		col = "*"
	}
	res := FalsePositiveResult{Rule: f.Rule, How: f.How, Matched: f.Matched}
	// '*' means "all" in an exception; a value coming from the finding's own data cannot be a wildcard. If the database name is empty the exception is written with an empty name (only to findings with no
	// name); a finding whose object is '*' cannot be marked; if the log discovery's column is '*' (the value could not be bound to a column) the exception is applied
	// only to the log source (so that the active scan does not delete all the column findings in that table).
	if req.Object == "*" {
		return FalsePositiveResult{}, fpInputError{errors.New("nesnesi '*' olan bulgu işaretlenemez")}
	}
	source := "*"
	if req.Column == "*" && req.Scope != "table" {
		source = "log"
	}
	ex := RuleException{RuleID: req.RuleID, Source: source, DB: req.DB, Object: req.Object, Column: col, Reason: req.Reason, Matched: truncate(f.Matched, 64), CreatedBy: by}
	if err := db.QueryRowContext(ctx, `INSERT INTO sensitivity_rule_exceptions (rule_id, source, db_name, object, column_name, reason, matched, created_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (rule_id, source, db_name, object, column_name) DO UPDATE SET reason = EXCLUDED.reason, created_by = EXCLUDED.created_by, created_at = NOW()
		RETURNING id, created_at`, ex.RuleID, ex.Source, truncate(ex.DB, 255), truncate(ex.Object, 255), truncate(ex.Column, 255), ex.Reason, ex.Matched, by).Scan(&ex.ID, &ex.CreatedAt); err != nil {
		return FalsePositiveResult{}, err
	}
	ex.CreatedAt = ex.CreatedAt.UTC()
	res.Exception = ex
	if req.RemoveWord {
		w, err := a.removeRuleWord(ctx, req.RuleID, f, by)
		if err != nil {
			return res, fpInputError{err}
		}
		res.RemovedWord = w
	}
	n1, err := purgeScanExceptions(ctx, db)
	if err != nil {
		return res, err
	}
	n2, err := purgeLogExceptions(ctx, db)
	if err != nil {
		return res, err
	}
	res.Removed = n1 + n2
	a.reclassifyAsync()
	return res, nil
}

// removeRuleWord: for a finding that came with column name evidence removes the matched word from the rule's word/prefix list (as a content record if built-in).
func (a *Assurance) removeRuleWord(ctx context.Context, ruleID string, f SensitiveFinding, by string) (string, error) {
	if f.How != "name" || strings.TrimSpace(f.Matched) == "" {
		return "", errors.New("sözcük yalnız sütun adı kanıtıyla bulunan bulgularda kuraldan çıkarılabilir")
	}
	word := strings.ToLower(strings.TrimSpace(f.Matched))
	infos, err := a.Sensitive.RuleList(ctx)
	if err != nil {
		return "", err
	}
	for _, ri := range infos {
		if ri.ID != ruleID {
			continue
		}
		drop := func(list []string) ([]string, bool) {
			out, hit := []string{}, false
			for _, v := range list {
				lv := strings.ToLower(v)
				if lv == word || lv == "="+word {
					hit = true
					continue
				}
				out = append(out, v)
			}
			return out, hit
		}
		r := ri.Rule
		var hitT, hitP bool
		r.Tokens, hitT = drop(r.Tokens)
		r.Prefixes, hitP = drop(r.Prefixes)
		if !hitT && !hitP {
			return "", fmt.Errorf("%q sözcüğü kuralın listesinde yok (ön ekle eşleşmiş olabilir); istisna eklendi, sözcük çıkarılmadı", word)
		}
		if ri.BuiltIn {
			if _, err := a.Sensitive.SaveBuiltinOverride(ctx, ruleID, r, ri.Enabled, by); err != nil {
				return "", err
			}
		} else if _, err := a.Sensitive.SaveRule(ctx, r, ri.Enabled, by); err != nil {
			return "", err
		}
		return word, nil
	}
	return "", errors.New("kural bulunamadı")
}

// reclassState: the state of the background reclassification. A single job runs at a time; requests arriving while it runs merge into a single extra round.
type reclassState struct {
	mu      sync.Mutex
	running bool
	again   bool
	wg      sync.WaitGroup
}

// reclassifyAsync: the catalogue is reclassified in the background with the changed findings/rules (the request does not wait).
func (a *Assurance) reclassifyAsync() {
	if a.Sensitive == nil {
		return
	}
	st := &a.reclass
	st.mu.Lock()
	if st.running {
		st.again = true
		st.mu.Unlock()
		return
	}
	st.running = true
	st.wg.Add(1)
	st.mu.Unlock()
	go func() {
		defer st.wg.Done()
		for {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			if _, err := a.Sensitive.Reclassify(ctx); err != nil {
				log.Printf("[sensitive] reclassification after a rule/false alarm: %v", err)
			}
			cancel()
			st.mu.Lock()
			if !st.again {
				st.running = false
				st.mu.Unlock()
				return
			}
			st.again = false
			st.mu.Unlock()
		}
	}()
}

// waitReclassify waits for the background reclassification to finish (tests).
func (a *Assurance) waitReclassify() { a.reclass.wg.Wait() }

// DeleteException deletes the exception (the findings can be found again in the next scan/log run).
func (s *SensitiveService) DeleteException(ctx context.Context, id int64) (RuleException, error) {
	db := s.pg()
	if db == nil {
		return RuleException{}, errSensitiveNoDB
	}
	var e RuleException
	err := db.QueryRowContext(ctx, `DELETE FROM sensitivity_rule_exceptions WHERE id = $1 RETURNING id, rule_id, source, db_name, object, column_name, reason, matched, created_by, created_at`, id).
		Scan(&e.ID, &e.RuleID, &e.Source, &e.DB, &e.Object, &e.Column, &e.Reason, &e.Matched, &e.CreatedBy, &e.CreatedAt)
	return e, err
}

// ---- HTTP ----

func (a *Assurance) handleSensitiveFalsePositive(w http.ResponseWriter, r *http.Request) {
	u, ok := requireRole(w, r, auth.RoleAdmin)
	if !ok {
		return
	}
	var req FalsePositiveRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	res, err := a.MarkFalsePositive(r.Context(), req, u.Username)
	var ie fpInputError
	switch {
	case errors.As(err, &ie):
		writeJSONErrorFrom(w, http.StatusBadRequest, ie.error)
		return
	case errors.Is(err, sql.ErrNoRows):
		writeJSONErrorLoc(w, http.StatusNotFound, L("bulgu bulunamadı (silinmiş ya da yeniden taranmış olabilir)", "finding not found (it may have been removed or rescanned)"))
		return
	case err != nil:
		log.Printf("[sensitive] could not mark the false alarm: %v", err)
		writeJSONErrorLoc(w, http.StatusInternalServerError, L("iç hata; ayrıntılar denetim düzlemi günlüğünde", "internal error; details are in the control-plane log"))
		return
	}
	a.auditReq(r, AuditCatSensitive, "sensitive_false_positive_marked", "success", "sensitive_finding",
		fmt.Sprintf("%s.%s.%s", req.DB, req.Object, req.Column), map[string]any{"source": req.Source, "rule_id": req.RuleID, "rule": res.Rule, "how": res.How,
			"matched": res.Matched, "scope": req.Scope, "reason": req.Reason, "exception_id": res.Exception.ID, "removed_findings": res.Removed, "removed_word": res.RemovedWord})
	writeJSON(w, http.StatusOK, res)
}

func (a *Assurance) handleSensitiveExceptionDelete(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, auth.RoleAdmin); !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("geçersiz istisna kimliği", "invalid exception id"))
		return
	}
	e, err := a.Sensitive.DeleteException(r.Context(), id)
	if errors.Is(err, sql.ErrNoRows) {
		writeJSONErrorLoc(w, http.StatusNotFound, L("istisna bulunamadı", "exception not found"))
		return
	}
	if err != nil {
		log.Printf("[sensitive] could not delete the exception: %v", err)
		writeJSONErrorLoc(w, http.StatusInternalServerError, L("iç hata; ayrıntılar denetim düzlemi günlüğünde", "internal error; details are in the control-plane log"))
		return
	}
	a.auditReq(r, AuditCatSensitive, "sensitive_rule_exception_deleted", "success", "sensitivity_rule", e.RuleID,
		map[string]any{"exception_id": e.ID, "db_name": e.DB, "object": e.Object, "column": e.Column})
	writeJSON(w, http.StatusOK, map[string]any{"status": "deleted"})
}
