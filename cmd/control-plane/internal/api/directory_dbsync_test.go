// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/capabilities"
	"github.com/qubesight/control-plane/internal/dbscan"
	"github.com/qubesight/control-plane/internal/directory"
	"github.com/qubesight/control-plane/internal/dirsync"
	"github.com/qubesight/control-plane/internal/testutil"
)

const dbBase = "/api/v1/assurance/identity/directory/db-sources"

// access_manager is open in the middleware, the auditor cannot reach any modifying endpoint (test, preview and sync included).
func TestDBSyncPathsFollowTheIdentityAccessRules(t *testing.T) {
	sod := auth.DefaultSoDPolicy()
	for _, c := range []struct{ method, path string }{
		{"GET", dbBase}, {"POST", dbBase}, {"GET", dbBase + "/7"}, {"PUT", dbBase + "/7"}, {"DELETE", dbBase + "/7"},
		{"POST", dbBase + "/test"}, {"POST", dbBase + "/preview"}, {"POST", dbBase + "/7/sync"}, {"GET", dbBase + "/7/runs"},
	} {
		if d := auth.Decide(auth.RoleAccessManager, nil, c.method, c.path, sod); !d.Allowed {
			t.Errorf("access_manager %s %s refused by the middleware: %s", c.method, c.path, d.Message)
		}
		if c.method != "GET" {
			if d := auth.Decide(auth.RoleAuditor, nil, c.method, c.path, sod); d.Allowed {
				t.Errorf("auditor %s %s must not mutate", c.method, c.path)
			}
		}
	}
}

func TestDBSyncRoutesWithoutStoreAnswer503(t *testing.T) {
	a := &Assurance{}
	mux := http.NewServeMux()
	a.RegisterDirectoryRoutes(mux, capabilities.DefaultRegistry())
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", dbBase, nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("%d", rec.Code)
	}
}

type dbSyncEnv struct {
	t   *testing.T
	a   *Assurance
	mux *http.ServeMux
	pg  *sql.DB
}

func newDBSyncEnv(t *testing.T) *dbSyncEnv {
	t.Helper()
	pg := testutil.Postgres(t)
	a := &Assurance{Audit: NewAuditService(func() *sql.DB { return pg })}
	a.Directory = directory.NewStore(func() *sql.DB { return pg })
	a.DirSync = dirsync.New(dirsync.NewStore(func() *sql.DB { return pg }), a.Directory)
	a.DirSync.Query = func(ctx context.Context, p dbscan.Params, req dbscan.QueryRequest) (dbscan.QueryResult, error) {
		if p.Password == "bad-pw-123" {
			return dbscan.QueryResult{}, dbscan.Wrap(&dbscan.Error{Kind: dbscan.KindAuth, Msg: "password authentication failed, password=bad-pw-123"}, p.Password)
		}
		return dbscan.QueryResult{Columns: []string{"sicil", "ad", "soyad", "eposta"}, Rows: [][]string{{"u1042", "Ayşe", "YÄ±lmaz", "ayse@example.com"}, {"u0100", "Mehmet", "Kaya", "mehmet@example.com"}}}, nil
	}
	a.DirSync.Open = func(ctx context.Context, p dbscan.Params) (string, error) { return "PostgreSQL 16", nil }
	mux := http.NewServeMux()
	a.RegisterDirectoryRoutes(mux, capabilities.DefaultRegistry())
	return &dbSyncEnv{t: t, a: a, mux: mux, pg: pg}
}

func (e *dbSyncEnv) call(role auth.Role, method, path string, body any) (int, map[string]any, string) {
	e.t.Helper()
	var rd *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	} else {
		rd = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, rd)
	req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{Username: string(role) + "-user", Role: role}))
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out, rec.Body.String()
}

func dbDraft() map[string]any {
	return map[string]any{"name": "HR", "engine": "postgresql", "host": "10.1.2.3", "port": 5432, "database": "hr", "username": "ro", "password": "s3cret-pw-9",
		"tls_mode": "verify", "query": "SELECT sicil, ad, soyad, eposta FROM personel", "schedule_mode": "daily", "schedule_time": "04:15"}
}

func TestDBSyncRoutesRolesRedactionAndSecrets(t *testing.T) {
	e := newDBSyncEnv(t)
	admin, mgr, auditor, analyst := auth.RoleAdmin, auth.RoleAccessManager, auth.RoleAuditor, auth.RoleAnalyst

	// those without write permission: 403 (auditor, analyst), unauthenticated: 401
	for _, role := range []auth.Role{auditor, analyst} {
		for _, c := range []struct{ m, p string }{{"POST", dbBase}, {"PUT", dbBase + "/1"}, {"DELETE", dbBase + "/1"}, {"POST", dbBase + "/test"}, {"POST", dbBase + "/preview"}, {"POST", dbBase + "/1/sync"}} {
			if code, _, _ := e.call(role, c.m, c.p, dbDraft()); code != http.StatusForbidden {
				t.Errorf("%s %s %s: %d, want 403", role, c.m, c.p, code)
			}
		}
	}
	if code, _, _ := e.call(analyst, "GET", dbBase, nil); code != http.StatusForbidden {
		t.Errorf("analyst read: %d", code)
	}

	// creation: the password is not in the response
	code, body, raw := e.call(admin, "POST", dbBase, dbDraft())
	if code != http.StatusCreated || strings.Contains(raw, "s3cret-pw-9") || body["has_password"] != true {
		t.Fatalf("%d %s", code, raw)
	}
	id := int64(body["id"].(float64))
	idp := dbBase + "/" + strconv.FormatInt(id, 10)

	// invalid: an INSERT inside a CTE is rejected at save (bilingual, field = query)
	bad := dbDraft()
	bad["name"], bad["query"] = "bad", "WITH x AS (INSERT INTO t VALUES (1) RETURNING *) SELECT * FROM x"
	if code, body, _ := e.call(admin, "POST", dbBase, bad); code != http.StatusBadRequest || body["field"] != "query" || body["error_en"] == nil || body["error"] == nil {
		t.Fatalf("%d %v", code, body)
	}
	// same name: 409
	if code, _, _ := e.call(mgr, "POST", dbBase, dbDraft()); code != http.StatusConflict {
		t.Fatalf("dup %d", code)
	}

	// read: the administrator sees the connection and the query, the auditor does not
	_, list, raw := e.call(mgr, "GET", dbBase, nil)
	item := list["items"].([]any)[0].(map[string]any)
	if list["can_edit"] != true || item["query"] == "" || item["host"] != "10.1.2.3" || strings.Contains(raw, "s3cret-pw-9") {
		t.Fatalf("%v", item)
	}
	_, list, raw = e.call(auditor, "GET", dbBase, nil)
	item = list["items"].([]any)[0].(map[string]any)
	if list["can_edit"] != false || item["query"] != "" || item["host"] != "" || item["username"] != "" || item["name"] != "HR" || strings.Contains(raw, "personel") {
		t.Fatalf("auditor must not see connection or SELECT: %s", raw)
	}
	if _, one, raw := e.call(auditor, "GET", idp, nil); one["query"] != "" || strings.Contains(raw, "personel") {
		t.Fatalf("auditor single view: %s", raw)
	}

	// test + preview (access_manager can do it too); the saved password is used only when the connection identity is the same
	pv := dbDraft()
	pv["id"], pv["password"] = id, ""
	if code, body, _ := e.call(mgr, "POST", dbBase+"/test", pv); code != http.StatusOK || body["ok"] != true {
		t.Fatalf("%d %v", code, body)
	}
	code, body, _ = e.call(mgr, "POST", dbBase+"/preview", pv)
	counts, _ := body["counts"].(map[string]any)
	if code != http.StatusOK || counts["read"].(float64) != 2 || counts["create"].(float64) != 2 {
		t.Fatalf("%d %v", code, body)
	}
	if code, body, _ := e.call(admin, "GET", "/api/v1/assurance/identity/directory/accounts", nil); code != 200 || len(body["items"].([]any)) != 0 {
		t.Fatalf("preview must not write: %v", body)
	}
	pv["host"] = "10.9.9.9" // another endpoint + no password: the saved password is not sent
	if code, body, _ := e.call(admin, "POST", dbBase+"/test", pv); code != http.StatusBadRequest || body["field"] != "password" {
		t.Fatalf("%d %v", code, body)
	}

	// the error message is bilingual and without the password
	wrong := dbDraft()
	wrong["password"] = "bad-pw-123"
	code, body, raw = e.call(admin, "POST", dbBase+"/preview", wrong)
	if code != http.StatusBadGateway || body["error"] == nil || body["error_en"] == nil || strings.Contains(raw, "bad-pw-123") || body["kind"] != "auth" {
		t.Fatalf("%d %s", code, raw)
	}

	// sync + history + directory row source + directory list source names
	code, body, _ = e.call(mgr, "POST", idp+"/sync", nil)
	if code != http.StatusOK || body["counts"].(map[string]any)["create"].(float64) != 2 {
		t.Fatalf("%d %v", code, body)
	}
	_, acc, _ := e.call(admin, "GET", "/api/v1/assurance/identity/directory/accounts", nil)
	row := acc["items"].([]any)[0].(map[string]any)
	names := acc["db_sources"].(map[string]any)
	if row["source"] != "db" || names[strconv.FormatInt(int64(row["source_id"].(float64)), 10)] != "HR" {
		t.Fatalf("%v %v", row, names)
	}
	if _, runs, _ := e.call(auditor, "GET", idp+"/runs", nil); len(runs["items"].([]any)) != 1 {
		t.Fatalf("%v", runs)
	}

	// audit log: save, test, preview and sync were written, no password
	e.a.Audit.Flush(context.Background())
	var n int
	_ = e.pg.QueryRow(`SELECT count(*) FROM audit_events WHERE action IN ('directory_db_source_create','directory_db_source_test','directory_db_source_preview','directory_db_sync')`).Scan(&n)
	if n < 5 { // create, test, preview (+ failed preview), sync
		t.Fatalf("audit rows: %d", n)
	}
	var leaked int
	_ = e.pg.QueryRow(`SELECT count(*) FROM audit_events WHERE details::text LIKE '%s3cret-pw-9%' OR details::text LIKE '%bad-pw-123%'`).Scan(&leaked)
	if leaked != 0 {
		t.Fatal("a password reached the audit log")
	}

	// delete: the entries remain
	code, body, _ = e.call(admin, "DELETE", idp, nil)
	if code != http.StatusOK || body["entries_kept"].(float64) != 2 {
		t.Fatalf("%d %v", code, body)
	}
	if code, _, _ := e.call(admin, "GET", idp, nil); code != http.StatusNotFound {
		t.Fatalf("%d", code)
	}
	_, acc, _ = e.call(admin, "GET", "/api/v1/assurance/identity/directory/accounts", nil)
	if len(acc["items"].([]any)) != 2 {
		t.Fatalf("entries must stay: %v", acc)
	}
}

// The scheduler obeys the same gate as manual sync (capability identity: core, cannot be turned off); it does not run when there is no capability record.
func TestDirSyncSchedulerFollowsIdentityCapability(t *testing.T) {
	a := &Assurance{}
	svc := a.newDirSync()
	if svc.Enabled() {
		t.Fatal("no capability registry: the scheduler must not run")
	}
	reg := capabilities.DefaultRegistry()
	a.capReg = reg
	if !svc.Enabled() || !reg.IsEnabled(capabilities.CapIdentity) {
		t.Fatal("identity is a core capability: manual and scheduled runs are both allowed")
	}
	if err := reg.SetEnabled(capabilities.CapIdentity, false); err == nil {
		t.Fatal("identity must not be switchable off (the manual gate and the scheduler can never disagree)")
	}
}
