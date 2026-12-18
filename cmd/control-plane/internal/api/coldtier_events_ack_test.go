// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/testutil"
)

// The locked-store intervention event "Reviewed": a note is mandatory, administrator only; a marked event leaves the alarm/count, the record stays, it cannot be marked a second time.
func TestColdStoreEventAcknowledge(t *testing.T) {
	pg := testutil.Postgres(t)
	gm := &GuardiumManager{}
	gm.SetDB(pg)
	a := &Assurance{GM: gm}
	a.Audit = NewAuditService(func() *sql.DB { return pg })
	var id int64
	if err := pg.QueryRow(`INSERT INTO cold_store_events (object_key, kind, detail, healed) VALUES ('daily/v1/d=20261020/day-1.parquet', 'hidden', 'silme işareti', true) RETURNING id`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	req := func(role auth.Role, method, path string, body any, h http.HandlerFunc) *httptest.ResponseRecorder {
		b, _ := json.Marshal(body)
		r := httptest.NewRequest(method, path, bytes.NewReader(b))
		r.SetPathValue("id", strconv.FormatInt(id, 10))
		r = r.WithContext(auth.ContextWithUser(r.Context(), &auth.User{Username: "admin", Role: role}))
		rec := httptest.NewRecorder()
		h(rec, r)
		return rec
	}
	path := "/api/v1/assurance/coldtier/store-events/" + strconv.FormatInt(id, 10) + "/ack"
	if rec := req(auth.RoleAuditor, http.MethodPost, path, map[string]string{"note": "x"}, a.handleColdStoreEventAck); rec.Code != http.StatusForbidden {
		t.Fatalf("denetçi işaretleyememeli: %d", rec.Code)
	}
	if rec := req(auth.RoleAdmin, http.MethodPost, path, map[string]string{"note": "  "}, a.handleColdStoreEventAck); rec.Code != http.StatusBadRequest {
		t.Fatalf("not zorunlu: %d", rec.Code)
	}
	if rec := req(auth.RoleAdmin, http.MethodPost, path, map[string]string{"note": "lab provası: mc rm ile ben yaptım"}, a.handleColdStoreEventAck); rec.Code != http.StatusOK {
		t.Fatalf("işaretleme: %d %s", rec.Code, rec.Body.String())
	}
	if rec := req(auth.RoleAdmin, http.MethodPost, path, map[string]string{"note": "tekrar"}, a.handleColdStoreEventAck); rec.Code != http.StatusNotFound {
		t.Fatalf("ikinci işaretleme reddedilmeli: %d", rec.Code)
	}
	var open int
	_ = pg.QueryRow(`SELECT count(*) FROM cold_store_events WHERE acknowledged_at IS NULL`).Scan(&open)
	if open != 0 {
		t.Fatalf("işaretlenen olay açık sayılmamalı: %d", open)
	}
	rec := req(auth.RoleAuditor, http.MethodGet, "/api/v1/assurance/coldtier/store-events", nil, a.handleColdStoreEvents)
	var out struct {
		Events []ColdStoreEvent `json:"events"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil || len(out.Events) != 1 || out.Events[0].AcknowledgedBy != "admin" || out.Events[0].AckNote == "" {
		t.Fatalf("olay kaydı inceleme bilgisiyle kalmalı: %d %s", rec.Code, rec.Body.String())
	}
}
