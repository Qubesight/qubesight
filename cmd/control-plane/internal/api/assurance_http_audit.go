// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
)

func osGetpid() int { return os.Getpid() }

func auditFilterFromRequest(r *http.Request) AuditFilter {
	q := r.URL.Query()
	return AuditFilter{
		From: parseTimeParam(q.Get("from")), To: parseTimeParam(q.Get("to")),
		Categories: queryList(r, "category"), Actions: queryList(r, "action"), Actors: queryList(r, "actor"),
		Outcomes: queryList(r, "outcome"), Severities: queryList(r, "severity"), Q: q.Get("q"),
		Limit: queryInt(r, "limit", 100), Offset: queryInt(r, "offset", 0), Desc: true,
	}
}

// Roles that can read self-audit data: administrator and auditor. The account manager (access_manager) sees only the
// account/identity categories (on the events endpoint); the summary, verification and export are closed to it.
var auditReaderRoles = []auth.Role{auth.RoleAdmin, auth.RoleAuditor}

func (a *Assurance) handleAuditEvents(w http.ResponseWriter, r *http.Request) {
	u, ok := requireRole(w, r, append([]auth.Role{auth.RoleAccessManager}, auditReaderRoles...)...)
	if !ok {
		return
	}
	f := auditFilterFromRequest(r)
	if auth.NormalizeRole(u.Role) == auth.RoleAccessManager {
		f.Categories = []string{AuditCatAccount, AuditCatAuth}
	}
	evs, total, err := a.Audit.List(r.Context(), f)
	if err != nil {
		writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("denetim kayıtları okunamadı: ", "audit records could not be read: ", err))
		return
	}
	if evs == nil {
		evs = []AuditEvent{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"total": total, "events": evs})
}

func (a *Assurance) handleAuditSummary(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, auditReaderRoles...); !ok {
		return
	}
	sum, err := a.Audit.Summary(r.Context())
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	failures, last := a.Audit.FailureCount()
	// If there is no write error at all the time returns null (not "0001-01-01T00:00:00Z"; the UI used to show this as a date).
	var lastAt *time.Time
	if !last.IsZero() {
		lastAt = &last
	}
	writeJSON(w, http.StatusOK, map[string]any{"summary": sum, "write_failures": failures, "last_write_failure": lastAt})
}

func (a *Assurance) handleAuditVerify(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, auditReaderRoles...); !ok {
		return
	}
	res, err := a.Audit.Verify(r.Context(), int64(queryInt(r, "from_seq", 0)), int64(queryInt(r, "to_seq", 0)))
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	res.ReasonEN = auditChainReasonEN(res.Reason)
	writeJSON(w, http.StatusOK, res)
}

func (a *Assurance) handleAuditPublicKey(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, auditReaderRoles...); !ok {
		return
	}
	db := a.GM.getDB()
	if db == nil {
		writeJSONErrorFrom(w, http.StatusServiceUnavailable, ErrAuditUnavailable)
		return
	}
	if _, err := a.Audit.Signer(r.Context()); err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	rows, err := db.QueryContext(r.Context(), `SELECT key_id, algorithm, public_pem, status, created_at FROM assurance_keys ORDER BY created_at`)
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	defer rows.Close()
	type keyInfo struct {
		KeyID     string    `json:"key_id"`
		Algorithm string    `json:"algorithm"`
		PublicPEM string    `json:"public_pem"`
		Status    string    `json:"status"`
		CreatedAt time.Time `json:"created_at"`
	}
	keys := []keyInfo{}
	for rows.Next() {
		var k keyInfo
		if rows.Scan(&k.KeyID, &k.Algorithm, &k.PublicPEM, &k.Status, &k.CreatedAt) == nil {
			keys = append(keys, k)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"keys": keys,
		"verification": L("SHA-256 zinciri: hash_n = SHA256(hash_{n-1} + \"\\n\" + canonical_json(kayıt)); imza: Ed25519(hash_n). Açık anahtarla üçüncü taraf doğrulayabilir.",
			"SHA-256 chain: hash_n = SHA256(hash_{n-1} + \"\\n\" + canonical_json(record)); signature: Ed25519(hash_n). A third party can verify it with the public key.")})
}

// handleAuditExport streams all records that match the filter (hash + signature included) as CSV or JSON.
func (a *Assurance) handleAuditExport(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, auditReaderRoles...); !ok {
		return
	}
	format := r.URL.Query().Get("format")
	if format != "json" {
		format = "csv"
	}
	f := auditFilterFromRequest(r)
	f.Limit, f.Offset, f.Desc = 1000, 0, false
	name := fmt.Sprintf("qubesight_self_audit_%s.%s", time.Now().UTC().Format("20060102T150405Z"), format)
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, name))
	flusher, _ := w.(http.Flusher)
	var cw *csv.Writer
	if format == "csv" {
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		_, _ = w.Write([]byte("\xef\xbb\xbf"))
		cw = csv.NewWriter(w)
		_ = cw.Write([]string{"seq", "occurred_at", "category", "action", "outcome", "severity", "actor", "actor_role", "auth_method", "source_ip", "target_type", "target_id", "http_method", "http_path", "http_status", "request_id", "details", "prev_hash", "row_hash", "signature", "key_id"})
	} else {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write([]byte("[\n"))
	}
	first := true
	cursor := int64(-1) // -1: from the start, in ascending order (see AuditService.List)
	for {
		f.AfterSeq = cursor
		evs, _, err := a.Audit.List(r.Context(), f)
		if err != nil || len(evs) == 0 {
			break
		}
		for _, e := range evs {
			if cw != nil {
				det, _ := json.Marshal(e.Details)
				// Text columns (user name, target, path, request id ...) can contain client input: e.g. a failed login made to the unauthenticated login endpoint with the user name "=HYPERLINK(...)" ends up
				// in the audit record as "actor". CSV is for human reading: these columns are made formula-safe; the chain/signature columns and the JSON export stay canonical.
				fs := csvFormulaSafe
				_ = cw.Write([]string{strconv.FormatInt(e.Seq, 10), e.OccurredAt.Format(time.RFC3339Nano), fs(e.Category), fs(e.Action), fs(e.Outcome), fs(e.Severity), fs(e.Actor), fs(e.ActorRole),
					fs(e.AuthMethod), fs(e.SourceIP), fs(e.TargetType), fs(e.TargetID), fs(e.HTTPMethod), fs(e.HTTPPath), strconv.Itoa(e.HTTPStatus), fs(e.RequestID), fs(string(det)), e.PrevHash, e.RowHash, e.Signature, e.KeyID})
			} else {
				if !first {
					_, _ = w.Write([]byte(",\n"))
				}
				b, _ := json.Marshal(e)
				_, _ = w.Write(b)
			}
			first = false
			cursor = e.Seq
		}
		if cw != nil {
			cw.Flush()
		}
		if flusher != nil {
			flusher.Flush()
		}
		if len(evs) < f.Limit {
			break
		}
	}
	if cw != nil {
		cw.Flush()
	} else {
		_, _ = w.Write([]byte("\n]\n"))
	}
}

// decodeJSONOptional decodes for requests whose body may be empty.
func decodeJSONOptional(r *http.Request, v any) error {
	if r.Body == nil {
		return nil
	}
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	if err := dec.Decode(v); err != nil && err.Error() != "EOF" {
		return err
	}
	return nil
}
