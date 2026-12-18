// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"
	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/coldtier"
)

// The HTTP endpoints of the quarantine path (read together with coldtier_quarantine.go; design: docs/IMMUTABLE_ARCHIVE.md "Locked quarantine").
//   POST /api/v1/assurance/coldtier/late/accept                  the "Seal without N rows" decision (administrator only)
//   GET  /api/v1/assurance/coldtier/late/exceptions/{id}/rows    download the quarantine file (administrator only; written to the audit trail SYNCHRONOUSLY, if it cannot be written the download is not given)
//   POST /api/v1/assurance/coldtier/late/exceptions/{id}/withdraw withdraw a pending / invalid decision (administrator only; a note is mandatory; written to the audit trail)

type coldLateAcceptInput struct {
	Scope      string `json:"scope"` // block | day (day if empty)
	BlockStart string `json:"block_start"`
	Kind       string `json:"kind"`
	Day        string `json:"day"`
	// ExpectedRows and ExpectedDigest: the row count and row-set digest of the violation shown in the dialog (violations[].digest). Both are MANDATORY: the decision pins the set that was seen.
	ExpectedRows   int64  `json:"expected_rows"`
	ExpectedDigest string `json:"expected_digest"`
	Note           string `json:"note"`
	Confirm        bool   `json:"confirm"`
}

// handleColdLateAccept is the "Seal without N rows" decision (administrator only; a note, explicit approval, the row count and the row-set digest are mandatory). The violation must consist only of rows added
// later; the digest must match what was shown exactly. The decision is recorded as PENDING; it becomes valid when the rows are written to the locked quarantine and the record and quarantine are locked (the runner round).
// A decision can be made even if the day/block is sealed: quarantine does not touch the archive record.
func (a *Assurance) handleColdLateAccept(w http.ResponseWriter, r *http.Request) {
	u, ok := requireRole(w, r, auth.RoleAdmin)
	if !ok {
		return
	}
	var in coldLateAcceptInput
	if !decodeJSON(w, r, &in) {
		return
	}
	note := strings.TrimSpace(in.Note)
	if note == "" || len([]rune(note)) > 500 {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("karar notu gerekli (en çok 500 karakter): bu satırlar neden arşive alınmıyor", "a decision note is required (at most 500 characters): why these rows are not taken into the archive"))
		return
	}
	if !in.Confirm {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("onay gerekli: satırlar arşive alınmadan, kilitli karantinada saklanarak mühürlenecek (confirm: true)", "confirmation required: the rows will stay out of the archive, kept in a locked quarantine (confirm: true)"))
		return
	}
	if strings.TrimSpace(in.ExpectedDigest) == "" {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("expected_digest zorunlu: iletişim kutusunda gösterilen ihlalin satır kümesi özeti", "expected_digest is required: the row-set digest of the violation shown in the dialog"))
		return
	}
	s := a.ColdTier
	if s.db() == nil {
		writeJSONErrorFrom(w, http.StatusServiceUnavailable, errNoConfigDB)
		return
	}
	if in.Scope == "" {
		in.Scope = "day"
	}
	ctx := r.Context()
	ov, status, msg := s.openViolationFor(ctx, in.Scope, in.BlockStart, in.Kind, in.Day)
	if status != 0 {
		writeJSONErrorLoc(w, status, msg)
		return
	}
	v := ov.V
	if v.Missing != 0 || v.Modified != 0 || v.Extra <= 0 {
		writeJSONErrorLoc(w, http.StatusUnprocessableEntity, L("bu ihlalde silinmiş ya da değiştirilmiş satır var; bu karar yalnız sonradan eklenmiş satırlar içindir", "this violation includes deleted or modified rows; this decision is only for later-added rows"))
		return
	}
	if v.Digest == "" {
		writeJSONErrorLoc(w, http.StatusConflict, L("ihlalin satır kümesi kayıtlı değil: önce doğrulamayı yenileyin", "the violation has no recorded row set: run the verification again first"))
		return
	}
	if in.ExpectedDigest != v.Digest {
		writeJSONErrorLoc(w, http.StatusConflict, L("özet uyuşmuyor: ihlalin satır kümesi, gösterilenden farklı; sayfayı yenileyip yeniden karar verin", "digest mismatch: the violation's row set differs from the one shown; reload and decide again"))
		return
	}
	if in.ExpectedRows != v.Extra {
		writeJSONErrorLoc(w, http.StatusConflict, L(fmt.Sprintf("satır sayısı uyuşmuyor: ihlal şimdi %s satır gösteriyor, %s değil: sayfayı yenileyip yeniden karar verin", nTR(v.Extra), nTR(in.ExpectedRows)),
			fmt.Sprintf("row count mismatch: the violation now shows %s, not %s: reload and decide again", enCount(v.Extra, "row", "rows"), nEN(in.ExpectedRows))))
		return
	}
	// Accept and complete cannot wait together for the same day/block: the check and the insert are done in a SINGLE transaction under a single advisory lock (no check-then-insert race; the block and day scopes are checked
	// against each other through event days; fourth review L2).
	var id int64
	conflict, err := s.insertDecisionExclusive(ctx, ov.ScopeKey, "", decisionDays(ov), "exception", func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `INSERT INTO cold_late_exceptions (scope, day, block_start, kind, scope_key, rows, digest, decided_by, note, violation, state, days) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10::jsonb, 'pending', $11) RETURNING id`,
			in.Scope, ov.Day, ov.BlockStartArg(), ov.Kind, ov.ScopeKey, v.Extra, v.Digest, u.Username, note, string(ov.Raw), pq.Array(decisionDays(ov))).Scan(&id)
	})
	if conflict != "" {
		writeJSONErrorLoc(w, http.StatusConflict, L("bu gün/blok için 'arşivi bu satırlarla tamamla' onayı bekliyor ya da yürüyor ("+conflict+"): iki karar birlikte verilemez", "a 'complete the archive with these rows' acknowledgement is pending or running for this day/block ("+conflict+"): the two decisions cannot be pending together"))
		return
	}
	if err != nil {
		var pe *pq.Error
		if errors.As(err, &pe) && pe.Code == "23505" {
			writeJSONErrorLoc(w, http.StatusConflict, L("bu kapsam için karar zaten bekliyor ya da bu satır kümesi için karar zaten verilmiş", "a decision for this scope is already pending, or a decision for this row set already exists"))
			return
		}
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	// So that the decision does not stay in the wait backoff (10 min): the runner puts it into quarantine in the next round.
	_, _ = s.db().ExecContext(ctx, `UPDATE cold_day_checks SET heal_tried_at = NULL WHERE day = $1 AND $1 <> ''`, ov.Day)
	a.auditReq(r, AuditCatIntegrity, "cold_late_rows_accepted_exception", "success", "cold_late_exception", strconv.FormatInt(id, 10),
		map[string]any{"scope": in.Scope, "day": ov.Day, "block_start": in.BlockStart, "kind": ov.Kind, "rows": v.Extra, "digest": v.Digest, "note": note, "exception_id": id})
	a.invalidateCold()
	writeJSON(w, http.StatusCreated, map[string]any{"id": id, "scope": in.Scope, "day": ov.Day, "rows": v.Extra, "digest": v.Digest, "status": "accepted", "state": exStatePending,
		"valid": false, "note": "the decision becomes valid when the rows are locked in the quarantine (next cold-tier cycle)"})
}

// openViolation: the shared read of the violation handlers (complete / accept): the scope's open violation.
type openViolation struct {
	V        ColdViolation
	Raw      []byte
	Day      string
	Kind     string
	ScopeKey string
	Block    time.Time
}

// BlockStartArg: in block scope the block's start (UTC), nil in day scope.
func (o openViolation) BlockStartArg() any {
	if o.Block.IsZero() {
		return nil
	}
	return o.Block
}

// openViolationFor reads the open violation of the scope (block | day); an error if status != 0 (the response code and a bilingual message).
func (s *ColdTierService) openViolationFor(ctx context.Context, scope, blockStart, kind, day string) (openViolation, int, Loc) {
	var o openViolation
	switch scope {
	case "block":
		bs, err := time.Parse(time.RFC3339, blockStart)
		if err != nil || (kind != coldtier.KindBlock && kind != coldtier.KindFinal) {
			return o, http.StatusBadRequest, L("geçersiz blok", "invalid block")
		}
		bs = bs.UTC()
		err = s.db().QueryRowContext(ctx, `SELECT violation FROM cold_blocks WHERE block_start = $1 AND kind = $2 AND status = 'violation' AND violation IS NOT NULL AND purged_at IS NULL`, bs, kind).Scan(&o.Raw)
		if errors.Is(err, sql.ErrNoRows) {
			return o, http.StatusNotFound, L("bu blokta açık ihlal yok", "there is no open violation on this block")
		} else if err != nil {
			return o, http.StatusInternalServerError, L(err.Error(), err.Error())
		}
		o.Block, o.Kind, o.ScopeKey = bs, kind, "block|"+kind+"|"+bs.Format(time.RFC3339)
	case "day":
		day = strings.TrimSpace(day)
		if !dayRE.MatchString(day) {
			return o, http.StatusBadRequest, L("geçersiz gün (YYYYMMDD)", "invalid day (YYYYMMDD)")
		}
		err := s.db().QueryRowContext(ctx, `SELECT violation FROM cold_day_checks WHERE day = $1 AND status = 'violation' AND violation IS NOT NULL`, day).Scan(&o.Raw)
		if errors.Is(err, sql.ErrNoRows) {
			return o, http.StatusNotFound, L("bu günde açık ihlal yok", "there is no open violation on this day")
		} else if err != nil {
			return o, http.StatusInternalServerError, L(err.Error(), err.Error())
		}
		o.Day, o.ScopeKey = day, "day|"+day
	default:
		return o, http.StatusBadRequest, L("kapsam block ya da day olmalı", "scope must be block or day")
	}
	if err := json.Unmarshal(o.Raw, &o.V); err != nil {
		return o, http.StatusInternalServerError, L(err.Error(), err.Error())
	}
	return o, 0, Loc{}
}

// handleColdQuarantineDownload downloads the quarantine file (administrator only; every download is written to the audit trail). ?part=N (default 1). Only locked (sealed) quarantine is downloaded:
// the file is streamed from the locked store as it is.
func (a *Assurance) handleColdQuarantineDownload(w http.ResponseWriter, r *http.Request) {
	u, ok := requireRole(w, r, auth.RoleAdmin)
	if !ok {
		return
	}
	s := a.ColdTier
	if s.db() == nil {
		writeJSONErrorFrom(w, http.StatusServiceUnavailable, errNoConfigDB)
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("geçersiz karar kimliği", "invalid decision id"))
		return
	}
	part := 1
	if p := strings.TrimSpace(r.URL.Query().Get("part")); p != "" {
		if part, err = strconv.Atoi(p); err != nil || part < 1 {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("geçersiz parça", "invalid part"))
			return
		}
	}
	xs, err := s.lateExceptions(r.Context(), "id = $1", []any{id}, 1, false)
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	if len(xs) == 0 || !xs[0].Sealed {
		writeJSONErrorLoc(w, http.StatusNotFound, L("bu karar için kilitli karantina yok", "there is no locked quarantine for this decision"))
		return
	}
	var file *ColdQuarantineFile
	for i := range xs[0].Files {
		if xs[0].Files[i].Part == part {
			file = &xs[0].Files[i]
		}
	}
	if file == nil {
		writeJSONErrorLoc(w, http.StatusNotFound, L("karantinada bu parça yok", "the quarantine has no such part"))
		return
	}
	cfg, _, err := s.Config(r.Context())
	if err != nil || !cfg.Enabled() {
		writeJSONErrorLoc(w, http.StatusServiceUnavailable, L("soğuk katman devre dışı", "cold tier is disabled"))
		return
	}
	st, err := coldtier.Open(cfg)
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	// The version PINNED when sealing is read (not the topmost version that was written over or hidden); in an old record whose version is not pinned the topmost version (fourth review M4).
	body, err := st.Open(r.Context(), file.Key, file.Version)
	if err != nil {
		writeJSONErrorLoc(w, http.StatusBadGateway, L("karantina dosyası kilitli depodan okunamadı", "the quarantine file could not be read from the locked store"))
		return
	}
	defer body.Close()
	// First the audit trail, SYNCHRONOUSLY (before the download starts, once the record is persistent): if it cannot be written the download is not given (fourth review L4: the asynchronous Enqueue offered no error path).
	if err := a.auditReqSync(r, AuditCatIntegrity, "cold_late_quarantine_downloaded", "success", "cold_late_exception", strconv.FormatInt(id, 10),
		map[string]any{"part": part, "rows": file.Rows, "key": file.Key, "version": file.Version, "day": xs[0].Day, "by": u.Username}); err != nil {
		log.Printf("[coldtier] the quarantine download was not granted (could not write the audit record, #%d): %v", id, err)
		writeJSONErrorLoc(w, http.StatusServiceUnavailable, L("denetim kaydı yazılamadı: karantina dosyası verilmedi, birazdan yeniden deneyin", "the audit record could not be written: the quarantine file was not served, try again shortly"))
		return
	}
	w.Header().Set("Content-Type", "application/vnd.apache.parquet")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="quarantine-%d-part%d.parquet"`, id, part))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Quarantine-Parts", strconv.Itoa(len(xs[0].Files)))
	if _, err := io.Copy(w, body); err != nil {
		log.Printf("[coldtier] the quarantine download was cut off (#%d): %v", id, err)
	}
}

// decisionDays are the event days of a pending decision: in day scope the day itself, in block scope the days of the violation (empty if the digest is truncated: unknown).
func decisionDays(ov openViolation) []string {
	if ov.Day != "" {
		return []string{ov.Day}
	}
	if len(ov.V.Days) >= coldMaxDigestDays {
		return []string{}
	}
	return append([]string{}, ov.V.Days...)
}

// coldDecisionLock: the insert lock of accept/complete decisions (an advisory lock held for the duration of the transaction).
const coldDecisionLock int64 = 0x5153434f4c440d0d

// insertDecisionExclusive ATOMICALLY inserts an accept ("exception") or completion ("ack") decision without conflicting with another pending decision: the advisory lock is taken in a single transaction, the pending opposite decisions
// are queried, and if there is no conflict the insert runs in the same transaction (no check-then-insert race). Conflict: the same scope key, intersecting event days (block scope and day scope are checked against each other),
// or a block decision whose days are unknown (digest truncated) (conservative: it conflicts with every opposite decision). If conflict is not empty there is a conflicting decision and nothing was inserted.
// kind: the type of the inserted decision; the opposite type is checked (accept <-> completion).
func (s *ColdTierService) insertDecisionExclusive(ctx context.Context, scopeKey, day string, days []string, kind string, insert func(tx *sql.Tx) error) (conflict string, err error) {
	tx, err := s.db().BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback() //nolint:errcheck
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, coldDecisionLock); err != nil {
		return "", err
	}
	scopeDays := append([]string{}, days...)
	if day != "" {
		scopeDays = append(scopeDays, day)
	}
	unknown := len(scopeDays) == 0 // a block scope whose days are unknown
	table, pending := "cold_late_acks", "status IN ('requested', 'running')"
	if kind == "ack" {
		table, pending = "cold_late_exceptions", "state = 'pending'"
	}
	q := `SELECT scope_key FROM ` + table + ` WHERE ` + pending + ` AND (scope_key = $1
		OR $2::text[] && (days || CASE WHEN scope = 'day' THEN ARRAY[trim(day)] ELSE '{}'::text[] END)
		OR $3::boolean OR (scope = 'block' AND cardinality(days) = 0)) ORDER BY id LIMIT 1`
	var other string
	switch e := tx.QueryRowContext(ctx, q, scopeKey, pq.Array(scopeDays), unknown).Scan(&other); {
	case e == nil:
		return orStr(other, "?"), nil
	case errors.Is(e, sql.ErrNoRows):
	default:
		return "", e
	}
	if err := insert(tx); err != nil {
		return "", err
	}
	return "", tx.Commit()
}

type coldWithdrawInput struct {
	Note    string `json:"note"`
	Confirm bool   `json:"confirm"`
}

// handleColdExceptionWithdraw withdraws a pending (or invalid: legacy / refused) "Seal without N rows" decision (administrator only; a note and approval are mandatory; written to the audit trail). This is an
// exit path: a decision that cannot be put into quarantine or whose quarantine is broken does not block the month forever. No row is excluded (the decision was not valid anyway); the day/block violation stays open and a
// decision can be made again. A sealed decision cannot be withdrawn (409): locked quarantine cannot be deleted.
func (a *Assurance) handleColdExceptionWithdraw(w http.ResponseWriter, r *http.Request) {
	u, ok := requireRole(w, r, auth.RoleAdmin)
	if !ok {
		return
	}
	var in coldWithdrawInput
	if !decodeJSON(w, r, &in) {
		return
	}
	s := a.ColdTier
	if s.db() == nil {
		writeJSONErrorFrom(w, http.StatusServiceUnavailable, errNoConfigDB)
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("geçersiz karar kimliği", "invalid decision id"))
		return
	}
	note := strings.TrimSpace(in.Note)
	if note == "" || len([]rune(note)) > 500 {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("geri çekme notu gerekli (en çok 500 karakter)", "a withdrawal note is required (at most 500 characters)"))
		return
	}
	if !in.Confirm {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("onay gerekli (confirm: true): karar geri çekilecek, satırlar hariç tutulmayacak", "confirmation required (confirm: true): the decision will be withdrawn and no rows will be excluded"))
		return
	}
	x, err := s.withdrawException(r.Context(), id, u.Username, note)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		writeJSONErrorLoc(w, http.StatusNotFound, L("karar bulunamadı", "decision not found"))
		return
	case errors.Is(err, errExceptionNotWithdrawable):
		writeJSONErrorLoc(w, http.StatusConflict, L(fmt.Sprintf("bu karar geri çekilemez (durum: %s): mühürlü karar kilitli karantinadadır, geri çekilmiş karar zaten geçersizdir", x.State),
			fmt.Sprintf("this decision cannot be withdrawn (state: %s): a sealed decision lives in the locked quarantine, a withdrawn one is already void", x.State)))
		return
	case err != nil:
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	a.auditReq(r, AuditCatIntegrity, "cold_late_exception_withdrawn", "success", "cold_late_exception", strconv.FormatInt(id, 10),
		map[string]any{"scope": x.Scope, "day": x.Day, "block_start": x.BlockStart, "kind": x.Kind, "rows": x.Rows, "digest": x.Digest, "note": note, "state_before": x.State, "by": u.Username})
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "state": exStateWithdrawn, "status": "withdrawn", "note": "the decision is void; no rows were excluded; the violation stays open and can be decided again"})
}
