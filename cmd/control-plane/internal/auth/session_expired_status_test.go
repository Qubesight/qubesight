// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// The UI tells "your session expired" apart from other failures by the 401 status alone (no message matching). An idle-expired or
// max-age-expired session on the Guardium policy endpoints (list, rule changes) must therefore get 401 before the handler runs, for both
// the session cookie and a bearer token.
func TestExpiredSessionOnGuardiumPolicyEndpointsIs401(t *testing.T) {
	store := setupTestStore(t)
	admin, _ := store.GetUser("admin")
	idle, err := store.CreateSessionForUser(admin, 12*time.Hour, "")
	if err != nil {
		t.Fatal(err)
	}
	old, _ := store.CreateSessionForUser(admin, 48*time.Hour, "")
	live, _ := store.CreateSessionForUser(admin, 12*time.Hour, "")
	age(store, idle, 16*time.Minute, time.Hour)
	age(store, old, time.Minute, 13*time.Hour)

	reached := false
	h := AuthMiddleware(store)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached = true
		w.WriteHeader(http.StatusOK)
	}))
	for _, path := range []string{"/api/v1/guardium/policies", "/api/v1/guardium/policies/rules?policy=p", "/api/v1/guardium/policies/sync"} {
		for name, sess := range map[string]*Session{"idle": idle, "max_age": old} {
			for _, viaCookie := range []bool{false, true} {
				reached = false
				req := httptest.NewRequest(http.MethodGet, path, nil)
				if viaCookie {
					req.AddCookie(&http.Cookie{Name: CookieSessionName, Value: sess.Token})
				} else {
					req.Header.Set("Authorization", "Bearer "+sess.Token)
				}
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				if rec.Code != http.StatusUnauthorized || reached {
					t.Fatalf("%s %s (cookie=%v): status %d, handler reached %v; want 401 before the handler", path, name, viaCookie, rec.Code, reached)
				}
			}
		}
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+live.Token)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code == http.StatusUnauthorized {
			t.Fatalf("%s: a live session must not get 401", path)
		}
	}
}
