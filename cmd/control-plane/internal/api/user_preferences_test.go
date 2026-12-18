// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/testutil"
)

func prefEnv(t *testing.T) (*http.ServeMux, *Assurance) {
	t.Helper()
	pg := testutil.Postgres(t)
	gm := &GuardiumManager{}
	gm.SetDB(pg)
	a := &Assurance{GM: gm}
	mux := http.NewServeMux()
	a.RegisterUserPreferenceRoutes(mux)
	return mux, a
}

const prefKey = "/api/v1/me/preferences/dashboard.layout.home"

func TestUserPreferencesIsolationRolesAndLifecycle(t *testing.T) {
	mux, a := prefEnv(t)
	ana := &auth.User{ID: "u1", Username: "ana", Role: auth.RoleAnalyst}
	bob := &auth.User{ID: "u2", Username: "bob", Role: auth.RoleAdmin}
	if rec, out := sessDo(t, mux, ana, http.MethodGet, prefKey, ""); rec.Code != 200 || out["key"] != "dashboard.layout.home" || out["value"] != nil || out["updated_at"] != nil {
		t.Fatalf("empty get = %d %v", rec.Code, out)
	}
	rec, out := sessDo(t, mux, ana, http.MethodPut, prefKey, `{"value":{"cols":3,"tiles":["a","b"]}}`)
	if rec.Code != 200 || out["key"] != "dashboard.layout.home" || out["updated_at"] == nil {
		t.Fatalf("put = %d %v", rec.Code, out)
	}
	if rec, out := sessDo(t, mux, ana, http.MethodGet, prefKey, ""); rec.Code != 200 || out["value"].(map[string]any)["cols"] != float64(3) {
		t.Fatalf("get = %d %v", rec.Code, out)
	}
	// Two accounts do not share rows; the identity comes from the session, not from the body/query.
	if rec, out := sessDo(t, mux, bob, http.MethodGet, prefKey+"?username=ana", ""); rec.Code != 200 || out["value"] != nil {
		t.Fatalf("bob must not see ana's row: %d", rec.Code)
	}
	if rec, _ := sessDo(t, mux, bob, http.MethodPut, prefKey, `{"username":"ana","value":"bob"}`); rec.Code != 200 {
		t.Fatalf("bob put = %d", rec.Code)
	}
	if _, out := sessDo(t, mux, ana, http.MethodGet, prefKey, ""); out["value"] == "bob" {
		t.Fatal("bob overwrote ana")
	}
	if n := prefCountRows(t, a, `SELECT COUNT(*) FROM user_preferences`); n != 2 {
		t.Fatalf("rows = %d", n)
	}
	// Delete deletes only its own row; the second delete is 204 too.
	if rec, _ := sessDo(t, mux, bob, http.MethodDelete, prefKey, ""); rec.Code != 204 {
		t.Fatalf("delete = %d", rec.Code)
	}
	if rec, _ := sessDo(t, mux, bob, http.MethodDelete, prefKey, ""); rec.Code != 204 {
		t.Fatalf("second delete = %d", rec.Code)
	}
	if rec, out := sessDo(t, mux, ana, http.MethodGet, prefKey, ""); rec.Code != 200 || out["value"] == nil {
		t.Fatalf("ana's row must survive: %d", rec.Code)
	}
	// Every role (auditor and account manager included) writes its own preference; the role matrix (auth.Decide) allows it too.
	for _, role := range []auth.Role{auth.RoleAdmin, auth.RoleAnalyst, auth.RoleDBA, auth.RoleAuditor, auth.RoleAccessManager} {
		u := &auth.User{ID: "r-" + string(role), Username: "u-" + string(role), Role: role}
		if rec, _ := sessDo(t, mux, u, http.MethodPut, prefKey, `{"value":1}`); rec.Code != 200 {
			t.Fatalf("%s put = %d", role, rec.Code)
		}
		for _, m := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
			if d := auth.Decide(role, nil, m, prefKey, auth.SoDPolicy{}); !d.Allowed {
				t.Fatalf("%s %s denied by the role matrix: %s", role, m, d.Message)
			}
		}
	}
}

func prefCountRows(t *testing.T, a *Assurance, q string) int {
	t.Helper()
	var n int
	if err := a.pg().QueryRow(q).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestUserPreferencesValidationAndLimits(t *testing.T) {
	mux, a := prefEnv(t)
	u := &auth.User{ID: "u1", Username: "ana", Role: auth.RoleAnalyst}
	for _, k := range []string{"dashboard.layout.", "other.thing", "Dashboard.layout.x", "dashboard.layout.a%20b", "dashboard.layout." + strings.Repeat("a", 80), "dashboard.layout.x%2Fy", "dashboard.layout.UP"} {
		rec, out := sessDo(t, mux, u, http.MethodPut, "/api/v1/me/preferences/"+k, `{"value":1}`)
		if rec.Code != 400 && rec.Code != 404 || out["error_en"] == nil && rec.Code == 400 {
			t.Fatalf("key %q = %d %v", k, rec.Code, out)
		}
		if rec.Code == 200 {
			t.Fatalf("key %q accepted", k)
		}
	}
	if rec, _ := sessDo(t, mux, u, http.MethodPut, prefKey, `{"nope":1}`); rec.Code != 400 {
		t.Fatalf("missing value = %d", rec.Code)
	}
	if rec, _ := sessDo(t, mux, u, http.MethodPut, prefKey, `not json`); rec.Code != 400 {
		t.Fatalf("bad body = %d", rec.Code)
	}
	// 32 KB limit: accepted at exactly the limit, 413 for one byte more (the compacted JSON length is counted).
	atLimit := `"` + strings.Repeat("x", userPrefMaxBytes-2) + `"`
	if rec, _ := sessDo(t, mux, u, http.MethodPut, prefKey, `{"value": `+atLimit+`}`); rec.Code != 200 {
		t.Fatalf("32 KB value = %d", rec.Code)
	}
	if rec, out := sessDo(t, mux, u, http.MethodPut, prefKey, `{"value":"`+strings.Repeat("x", userPrefMaxBytes)+`"}`); rec.Code != 413 || out["error_en"] == nil {
		t.Fatalf("over 32 KB = %d %v", rec.Code, out)
	}
	// 50-key limit: the 51st new key is 409, updating an existing one is free, another account is not affected.
	for i := 1; i < userPrefMaxKeys; i++ { // prefKey is already 1
		p := "/api/v1/me/preferences/dashboard.layout.k" + strings.Repeat("a", i%5) + string(rune('a'+i/5)) + string(rune('a'+i%5))
		if rec, _ := sessDo(t, mux, u, http.MethodPut, p, `{"value":1}`); rec.Code != 200 {
			t.Fatalf("key %d = %d", i, rec.Code)
		}
	}
	if n := prefCountRows(t, a, `SELECT COUNT(*) FROM user_preferences WHERE username='ana'`); n != userPrefMaxKeys {
		t.Fatalf("rows = %d", n)
	}
	if rec, out := sessDo(t, mux, u, http.MethodPut, "/api/v1/me/preferences/dashboard.layout.one-more", `{"value":1}`); rec.Code != 409 || out["error_en"] == nil {
		t.Fatalf("51st = %d %v", rec.Code, out)
	}
	if rec, _ := sessDo(t, mux, u, http.MethodPut, prefKey, `{"value":2}`); rec.Code != 200 {
		t.Fatalf("update at the cap = %d", rec.Code)
	}
	if rec, _ := sessDo(t, mux, &auth.User{ID: "u2", Username: "bob", Role: auth.RoleAuditor}, http.MethodPut, "/api/v1/me/preferences/dashboard.layout.one-more", `{"value":1}`); rec.Code != 200 {
		t.Fatalf("other account at its own cap = %d", rec.Code)
	}
}

func TestUserPreferencesUnauthenticated(t *testing.T) {
	mux, _ := prefEnv(t)
	for _, m := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
		req := httptest.NewRequest(m, prefKey, strings.NewReader(`{"value":1}`))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s without a session = %d", m, rec.Code)
		}
	}
}
