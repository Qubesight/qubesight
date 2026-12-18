// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/chmem"
)

// Threat signal feedback: the analyst marks a signal as a "false positive"; the same signal is not counted or listed again.
//
// The match is exact (the model is not retrained): type + rule + SQL pattern (its form with values turned into ?) and, by scope, user/application.
//   - "entity" scope: only that user's or application's that pattern.
//   - "all" scope: that pattern regardless of user (for the same rule; in new behaviour it is counted as known for everyone).
// If the pattern is slightly different (another table, another command) the signal is still evaluated. Exceptions are in PostgreSQL (threat_signal_feedback, migration
// 050); the signal table is not touched, reads (dashboard cards, list) leave the exceptions out, so undoing takes effect instantly.
// Writers: administrator and analyst; every marking and undo is written to the audit record.

type SignalFeedback struct {
	ID           int64     `json:"id"`
	Kind         string    `json:"kind"`
	RuleID       string    `json:"rule_id"`
	RuleName     string    `json:"rule_name,omitempty"`
	EntityKind   string    `json:"entity_kind"`
	Entity       string    `json:"entity"`
	TemplateHash string    `json:"template_hash"`
	Template     string    `json:"template"`
	Note         string    `json:"note"`
	CreatedAt    time.Time `json:"created_at"`
	CreatedBy    string    `json:"created_by"`
	// HitsMoved: only in the marking response, the number of hits moved out of the hit table in the detection category.
	HitsMoved uint64 `json:"hits_moved,omitempty"`
}

var analysisFeedbackRoles = []auth.Role{auth.RoleAdmin, auth.RoleAnalyst}

var errFeedbackNotFound = errors.New("feedback not found")

// False-positive records enter ClickHouse queries (summary, signal list) as arrays: the count and length are kept limited, and the query also runs with the large
// query limit (feedbackQueryCtx). Unlimited records would cause one analyst's summary and signal queries to fall over the size limit.
const (
	feedbackMaxEntity = 256
	feedbackMaxRows   = 2000
)

// feedbackQueryCtx: the large query and AST limit for queries that carry the false-positive arrays.
func feedbackQueryCtx(ctx context.Context) context.Context {
	return chmem.WithSettings(ctx, clickhouse.Settings{"max_query_size": 16 << 20, "max_ast_elements": 1000000, "max_expanded_ast_elements": 1000000})
}

// feedbackKeys: keys for the read condition. exact: type|rule|entity type|entity|pattern; any: type|rule|pattern (for everyone).
func feedbackKeys(list []SignalFeedback) (exact, everyone []string) {
	for _, f := range list {
		if f.Entity == "" {
			everyone = append(everyone, f.Kind+"|"+f.RuleID+"|"+f.TemplateHash)
		} else {
			exact = append(exact, f.Kind+"|"+f.RuleID+"|"+f.EntityKind+"|"+f.Entity+"|"+f.TemplateHash)
		}
	}
	return exact, everyone
}

// feedbackWhere: the exclusion condition to add to the signal query (if empty there is no exception).
func feedbackWhere(list []SignalFeedback) (string, []any) {
	exact, everyone := feedbackKeys(list)
	var conds []string
	var args []any
	if len(exact) > 0 {
		conds = append(conds, "NOT has(?, concat(kind, '|', rule_id, '|', entity_kind, '|', entity, '|', toString(template_hash)))")
		args = append(args, exact)
	}
	if len(everyone) > 0 {
		conds = append(conds, "NOT has(?, concat(kind, '|', rule_id, '|', toString(template_hash)))")
		args = append(args, everyone)
	}
	return strings.Join(conds, " AND "), args
}

func (s *AnalysisService) loadFeedback(ctx context.Context) ([]SignalFeedback, error) {
	db := s.a.GM.getDB()
	if db == nil {
		return nil, nil
	}
	rows, err := db.QueryContext(ctx, `SELECT id, kind, rule_id, entity_kind, entity, template_hash, template, note, created_at, created_by
		FROM threat_signal_feedback ORDER BY created_at DESC, id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SignalFeedback{}
	for rows.Next() {
		var f SignalFeedback
		if err := rows.Scan(&f.ID, &f.Kind, &f.RuleID, &f.EntityKind, &f.Entity, &f.TemplateHash, &f.Template, &f.Note, &f.CreatedAt, &f.CreatedBy); err != nil {
			return nil, err
		}
		f.CreatedAt = f.CreatedAt.UTC()
		out = append(out, f)
	}
	return out, rows.Err()
}

type feedbackInput struct {
	Kind         string `json:"kind"`
	RuleID       string `json:"rule_id"`
	EntityKind   string `json:"entity_kind"`
	Entity       string `json:"entity"`
	TemplateHash string `json:"template_hash"`
	Template     string `json:"template"`
	// Scope: "entity" (only this user/application, default) or "all" (for everyone).
	Scope string `json:"scope"`
	Note  string `json:"note"`
}

func validateFeedbackInput(in *feedbackInput) error {
	in.Kind, in.RuleID, in.Entity = strings.TrimSpace(in.Kind), strings.TrimSpace(in.RuleID), strings.TrimSpace(in.Entity)
	in.TemplateHash, in.Note = strings.TrimSpace(in.TemplateHash), strings.TrimSpace(in.Note)
	switch in.Kind {
	case signalNewTemplate:
		in.RuleID = ""
	case signalRule:
		if in.RuleID == "" {
			return errL("kural isabetinde kural kimliği zorunludur", "rule_id is required for a rule hit")
		}
	case signalDetector:
		if !patternDetector(in.RuleID) {
			return errL("bu tespit kategorisi yanlış pozitif işaretlenemez (yalnız SQL desen tespitleri)", "this detection category cannot be marked as a false positive (SQL pattern detections only)")
		}
		if in.Scope != "all" {
			in.EntityKind = "user"
		}
	default:
		return errL("bilinmeyen sinyal türü", "unknown signal kind")
	}
	if _, err := strconv.ParseUint(in.TemplateHash, 10, 64); err != nil {
		return errL("geçersiz kalıp özeti", "invalid template hash")
	}
	switch in.Scope {
	case "", "entity":
		if in.EntityKind != "user" && in.EntityKind != "program" || in.Entity == "" {
			return errL("kullanıcı ya da uygulama zorunludur (herkes için: scope=all)", "a user or program is required (for everyone: scope=all)")
		}
	case "all":
		in.EntityKind, in.Entity = "", ""
	default:
		return errL("kapsam entity ya da all olmalı", "scope must be entity or all")
	}
	if len(in.Note) > 1000 {
		in.Note = in.Note[:1000]
	}
	if len(in.Template) > 4000 {
		in.Template = in.Template[:4000]
	}
	if len(in.Entity) > feedbackMaxEntity || len(in.RuleID) > 200 {
		return errL("alan çok uzun", "field too long")
	}
	return nil
}

// addFeedback: writes the exception (updates the note if the same exists) and returns the record.
func (s *AnalysisService) addFeedback(ctx context.Context, in feedbackInput, by string) (SignalFeedback, error) {
	db := s.a.GM.getDB()
	if db == nil {
		return SignalFeedback{}, errL("PostgreSQL bağlantısı yok", "no PostgreSQL connection")
	}
	var f SignalFeedback
	err := db.QueryRowContext(ctx, `INSERT INTO threat_signal_feedback (kind, rule_id, entity_kind, entity, template_hash, template, note, created_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (kind, rule_id, entity_kind, entity, template_hash) DO UPDATE SET note = EXCLUDED.note
		RETURNING id, kind, rule_id, entity_kind, entity, template_hash, template, note, created_at, created_by`,
		in.Kind, in.RuleID, in.EntityKind, in.Entity, in.TemplateHash, in.Template, in.Note, by).
		Scan(&f.ID, &f.Kind, &f.RuleID, &f.EntityKind, &f.Entity, &f.TemplateHash, &f.Template, &f.Note, &f.CreatedAt, &f.CreatedBy)
	f.CreatedAt = f.CreatedAt.UTC()
	return f, err
}

func (s *AnalysisService) deleteFeedback(ctx context.Context, id int64) (SignalFeedback, error) {
	db := s.a.GM.getDB()
	if db == nil {
		return SignalFeedback{}, errL("PostgreSQL bağlantısı yok", "no PostgreSQL connection")
	}
	var f SignalFeedback
	err := db.QueryRowContext(ctx, `DELETE FROM threat_signal_feedback WHERE id = $1
		RETURNING id, kind, rule_id, entity_kind, entity, template_hash, template, note, created_at, created_by`, id).
		Scan(&f.ID, &f.Kind, &f.RuleID, &f.EntityKind, &f.Entity, &f.TemplateHash, &f.Template, &f.Note, &f.CreatedAt, &f.CreatedBy)
	if errors.Is(err, sql.ErrNoRows) {
		return f, errFeedbackNotFound
	}
	return f, err
}

func (a *Assurance) registerFeedbackRoutes(mux *http.ServeMux, cap func(http.HandlerFunc) http.HandlerFunc) {
	s := a.Analysis
	mux.HandleFunc("GET /api/v1/analysis/feedback", cap(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireRole(w, r, analysisReaderRoles...); !ok {
			return
		}
		list, err := s.loadFeedback(r.Context())
		if err != nil {
			writeJSONErrorLoc(w, http.StatusBadGateway, locPrefix("yanlış pozitif listesi okunamadı: ", "the false-positive list could not be read: ", err))
			return
		}
		rules, _ := s.loadRules(r.Context())
		names := map[string]string{}
		for _, rl := range rules {
			names[rl.ID] = rl.Name
		}
		for i := range list {
			list[i].RuleName = names[list[i].RuleID]
			if list[i].Kind == signalDetector {
				if d := secDetectorByKey(list[i].RuleID); d != nil {
					list[i].RuleName = d.Label
				}
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"feedback": list})
	}))
	mux.HandleFunc("POST /api/v1/analysis/feedback", cap(func(w http.ResponseWriter, r *http.Request) {
		u, ok := requireRole(w, r, analysisFeedbackRoles...)
		if !ok {
			return
		}
		var in feedbackInput
		if !decodeJSON(w, r, &in) {
			return
		}
		if err := validateFeedbackInput(&in); err != nil {
			writeJSONErrorFrom(w, http.StatusBadRequest, err)
			return
		}
		// Silencing a detection category for everyone (scope=all) also writes no future hits of that SQL pattern at all: administrator only.
		if in.Kind == signalDetector && in.Entity == "" && auth.NormalizeRole(u.Role) != auth.RoleAdmin {
			writeJSONErrorLoc(w, http.StatusForbidden, L("bir tespiti herkes için yanlış pozitif işaretlemek yönetici işidir", "marking a detection as a false positive for everyone requires an administrator"))
			return
		}
		if db := s.a.GM.getDB(); db != nil {
			var n int
			if err := db.QueryRowContext(r.Context(), `SELECT count(*) FROM threat_signal_feedback`).Scan(&n); err == nil && n >= feedbackMaxRows {
				writeJSONErrorLoc(w, http.StatusConflict, L(fmt.Sprintf("en çok %d yanlış pozitif kaydı tutulur; eskilerini kaldırın", feedbackMaxRows), fmt.Sprintf("at most %d false-positive records are kept; remove old ones", feedbackMaxRows)))
				return
			}
		}
		f, err := s.addFeedback(r.Context(), in, u.Username)
		if err != nil {
			writeJSONErrorLoc(w, http.StatusBadGateway, locPrefix("yanlış pozitif kaydedilemedi: ", "the false positive could not be saved: ", err))
			return
		}
		var moved uint64
		if f.Kind == signalDetector {
			// If the existing hits cannot be separated the mark is undone (so it is not left half-done: a record exists but the card keeps counting).
			if moved, err = s.a.GM.suppressDetectorHits(r.Context(), f); err != nil {
				_, _ = s.deleteFeedback(r.Context(), f.ID)
				_ = s.a.GM.restoreDetectorHits(r.Context(), f.ID)
				writeJSONErrorLoc(w, http.StatusBadGateway, locPrefix("yanlış pozitif uygulanamadı: ", "the false positive could not be applied: ", err))
				return
			}
		}
		a.auditReq(r, AuditCatConfig, "threat_signal_false_positive", "success", "threat_signal_feedback", strconv.FormatInt(f.ID, 10), map[string]any{
			"kind": f.Kind, "rule_id": f.RuleID, "entity_kind": f.EntityKind, "entity": f.Entity, "template_hash": f.TemplateHash, "scope": map[bool]string{true: "all", false: "entity"}[f.Entity == ""], "note": f.Note, "hits_moved": moved})
		f.HitsMoved = moved
		writeJSON(w, http.StatusCreated, f)
	}))
	mux.HandleFunc("DELETE /api/v1/analysis/feedback/{id}", cap(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireRole(w, r, analysisFeedbackRoles...); !ok {
			return
		}
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil || id <= 0 {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("geçersiz kimlik", "invalid id"))
			return
		}
		f, err := s.deleteFeedback(r.Context(), id)
		if errors.Is(err, errFeedbackNotFound) {
			writeJSONErrorLoc(w, http.StatusNotFound, L("kayıt bulunamadı", "record not found"))
			return
		}
		if err != nil {
			writeJSONErrorFrom(w, http.StatusInternalServerError, err)
			return
		}
		if f.Kind == signalDetector {
			if err := s.a.GM.restoreDetectorHits(r.Context(), f.ID); err != nil {
				writeJSONErrorLoc(w, http.StatusBadGateway, locPrefix("işaret kaldırıldı ama isabetler geri yazılamadı: ", "the mark was removed but the hits could not be restored: ", err))
				return
			}
		}
		a.auditReq(r, AuditCatConfig, "threat_signal_false_positive_removed", "success", "threat_signal_feedback", strconv.FormatInt(id, 10), map[string]any{
			"kind": f.Kind, "rule_id": f.RuleID, "entity": f.Entity, "template_hash": f.TemplateHash})
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}))
}

// ---- Detection categories (Dashboards > Security: XSS, SQL injection, schema tampering ... pattern detections) ----
//
// kind = "detector": rule_id is the detection key, entity the database user (empty: for everyone), template_hash normalizedQueryHash(sql_query).
// When marked, the matching existing hits are moved from dash_sec_hits to qs_sec_hits_suppressed (cards, lists and threat actors drop
// immediately); the summary job does not write new hits (dash_rollup.go, the same condition also applies in summary repair and rebuild). When undone
// the moved hits, those that do not match the remaining exceptions, are written back.

const signalDetector = "detector"

// patternDetector: a detection that can be marked false positive (pattern based). Behaviour detections (hourly volume) and failed login/brute force
// are not tied to an SQL pattern.
func patternDetector(key string) bool {
	d := secDetectorByKey(key)
	return d != nil && d.Basis == "pattern"
}

// loadDetectorFeedback: only the detection category exceptions (the summary job reads them every round; the table is small).
func (gm *GuardiumManager) loadDetectorFeedback(ctx context.Context) []SignalFeedback {
	db := gm.getDB()
	if db == nil {
		return nil
	}
	rows, err := db.QueryContext(ctx, `SELECT id, kind, rule_id, entity_kind, entity, template_hash FROM threat_signal_feedback WHERE kind = $1`, signalDetector)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []SignalFeedback
	for rows.Next() {
		var f SignalFeedback
		if rows.Scan(&f.ID, &f.Kind, &f.RuleID, &f.EntityKind, &f.Entity, &f.TemplateHash) == nil {
			out = append(out, f)
		}
	}
	return out
}

// detectorExclusion: the condition that excludes a hit matching the exceptions (empty: no exception). detCol/userCol/qhCol: the detection, user and pattern digest columns.
func detectorExclusion(list []SignalFeedback, detCol, userCol, qhCol string) (string, []any) {
	var exact, everyone []string
	for _, f := range list {
		if f.Entity == "" {
			everyone = append(everyone, f.RuleID+"|"+f.TemplateHash)
		} else {
			exact = append(exact, f.RuleID+"|"+f.Entity+"|"+f.TemplateHash)
		}
	}
	var conds []string
	var args []any
	if len(exact) > 0 {
		conds = append(conds, "NOT has(?, concat("+detCol+", '|', "+userCol+", '|', toString("+qhCol+")))")
		args = append(args, exact)
	}
	if len(everyone) > 0 {
		conds = append(conds, "NOT has(?, concat("+detCol+", '|', toString("+qhCol+")))")
		args = append(args, everyone)
	}
	return strings.Join(conds, " AND "), args
}

// detectorFeedbackID: the id of the exception the hit matches (0 if none); if it matches two exceptions, the larger id.
func detectorFeedbackID(list []SignalFeedback, detCol, userCol, qhCol string) (string, []any) {
	var exactK, allK []string
	var exactID, allID []int64
	for _, f := range list {
		if f.Entity == "" {
			allK, allID = append(allK, f.RuleID+"|"+f.TemplateHash), append(allID, f.ID)
		} else {
			exactK, exactID = append(exactK, f.RuleID+"|"+f.Entity+"|"+f.TemplateHash), append(exactID, f.ID)
		}
	}
	if len(exactK) == 0 {
		exactK, exactID = []string{"-"}, []int64{0}
	}
	if len(allK) == 0 {
		allK, allID = []string{"-"}, []int64{0}
	}
	expr := "greatest(transform(concat(" + detCol + ", '|', " + userCol + ", '|', toString(" + qhCol + ")), ?, ?, toInt64(0)), transform(concat(" + detCol + ", '|', toString(" + qhCol + ")), ?, ?, toInt64(0)))"
	return expr, []any{exactK, exactID, allK, allID}
}

// suppressDetectorHits: moves the existing hits matching the exception to the side table; returns the number of hits moved.
func (gm *GuardiumManager) suppressDetectorHits(ctx context.Context, f SignalFeedback) (uint64, error) {
	if err := gm.ensureDashTables(ctx); err != nil {
		return 0, err
	}
	hash, err := strconv.ParseUint(f.TemplateHash, 10, 64)
	if err != nil {
		return 0, err
	}
	conn := gm.Repo.Conn
	where := "detector = ?"
	args := []any{f.RuleID}
	if f.Entity != "" {
		where += " AND db_user = ?"
		args = append(args, f.Entity)
	}
	var n uint64
	var minTS, maxTS time.Time
	var days []uint32
	if err := conn.QueryRow(ctx, "SELECT count(), min(ts), max(ts), groupUniqArray(toYYYYMMDD(ts, 'UTC')) FROM dash_sec_hits WHERE "+where, args...).Scan(&n, &minTS, &maxTS, &days); err != nil {
		return 0, err
	}
	if n == 0 {
		return 0, nil
	}
	// The SQL text is in the raw table; if the hits are older than the hot partition, the locked archive files of only those days are also read (the same path as the event list).
	src := "global_db_activity_logs"
	if gm.ColdSource != nil {
		set := map[string]bool{}
		for _, d := range days {
			set[strconv.FormatUint(uint64(d), 10)] = true
		}
		pctx := context.WithValue(ctx, coldDaysKey{}, &coldPrune{coldDays: set, hotCond: dayRangesCond(set), hotDays: set})
		if sub, ok := gm.ColdSource(pctx, minTS.UTC(), maxTS.UTC().Add(time.Second)); ok {
			src = "(" + sub + ") AS global_db_activity_logs"
		}
	}
	q := `INSERT INTO qs_sec_hits_suppressed (fb_id, ts, log_id, detector, db_user, client_ip, rule, qh)
		SELECT ?, ts, log_id, detector, db_user, client_ip, rule, ? FROM dash_sec_hits WHERE ` + where + ` AND log_id IN (
			SELECT log_id FROM ` + src + ` WHERE sql_timestamp >= ? AND sql_timestamp <= ? AND log_id IN (SELECT log_id FROM dash_sec_hits WHERE ` + where + `)
			AND normalizedQueryHash(sql_query) = ?)`
	qargs := append([]any{f.ID, hash}, args...)
	qargs = append(qargs, minTS, chSecondCeil(maxTS))
	qargs = append(qargs, args...)
	qargs = append(qargs, hash)
	if err := conn.Exec(ctx, q, qargs...); err != nil {
		return 0, fmt.Errorf("isabetler ayrılamadı: %w", err)
	}
	var moved uint64
	if err := conn.QueryRow(ctx, `SELECT count() FROM qs_sec_hits_suppressed WHERE fb_id = ?`, f.ID).Scan(&moved); err != nil {
		return 0, err
	}
	if moved > 0 {
		if err := conn.Exec(ctx, `ALTER TABLE dash_sec_hits DELETE WHERE detector = ? AND log_id IN (SELECT log_id FROM qs_sec_hits_suppressed WHERE fb_id = ?) SETTINGS mutations_sync = 2`, f.RuleID, f.ID); err != nil {
			return moved, fmt.Errorf("isabetler silinemedi: %w", err)
		}
	}
	dashCacheClear()
	return moved, nil
}

// restoreDetectorHits: writes back to the hit table the side-table hits of the undone exception, those that do not match the remaining exceptions.
func (gm *GuardiumManager) restoreDetectorHits(ctx context.Context, fbID int64) error {
	ctx = feedbackQueryCtx(ctx)
	if err := gm.ensureDashTables(ctx); err != nil {
		return err
	}
	conn := gm.Repo.Conn
	cond, cargs := detectorExclusion(gm.loadDetectorFeedback(ctx), "detector", "db_user", "qh")
	// The same hit can be in the side table several times (summary repair reprocesses the same day): each hit is written once and only if it is not in the hit table.
	q := `INSERT INTO dash_sec_hits (ts, log_id, detector, db_user, client_ip, rule) SELECT ts, log_id, detector, db_user, client_ip, rule FROM qs_sec_hits_suppressed
		WHERE fb_id = ? AND (detector, log_id) NOT IN (SELECT detector, log_id FROM dash_sec_hits WHERE detector IN (SELECT detector FROM qs_sec_hits_suppressed WHERE fb_id = ?))`
	args := []any{fbID, fbID}
	if cond != "" {
		q += " AND " + cond
		args = append(args, cargs...)
	}
	q += " LIMIT 1 BY detector, log_id"
	if err := conn.Exec(ctx, q, args...); err != nil {
		return fmt.Errorf("isabetler geri yazılamadı: %w", err)
	}
	// Hits that match a remaining exception are transferred to that exception's record (so that they return when it is undone).
	if cond != "" {
		for _, f := range gm.loadDetectorFeedback(ctx) {
			c1, a1 := detectorExclusion([]SignalFeedback{f}, "detector", "db_user", "qh")
			_ = conn.Exec(ctx, `INSERT INTO qs_sec_hits_suppressed SELECT ?, ts, log_id, detector, db_user, client_ip, rule, qh FROM qs_sec_hits_suppressed WHERE fb_id = ? AND NOT (`+c1+`)`,
				append([]any{f.ID, fbID}, a1...)...)
		}
	}
	if err := conn.Exec(ctx, `ALTER TABLE qs_sec_hits_suppressed DELETE WHERE fb_id = ? SETTINGS mutations_sync = 2`, fbID); err != nil {
		return err
	}
	dashCacheClear()
	return nil
}
