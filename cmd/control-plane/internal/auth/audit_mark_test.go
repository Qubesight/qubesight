// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

// A request turning off its general audit record affects only that request: the mark is in the object the middleware creates for every request,
// not in the X-Request-ID the client sends. Another request that arrives with the same id does not lose its record.
func TestAuditMark_PerRequestNotPerRequestID(t *testing.T) {
	store := setupTestStore(t)
	session, err := store.Authenticate("admin", "SecretAdminPass123!")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	seen := map[string]bool{}
	SetRequestHook(func(r *http.Request, _ *Session, _ int) {
		mu.Lock()
		defer mu.Unlock()
		seen[r.URL.Path] = RequestAuditSuppressed(r)
	})
	t.Cleanup(func() { SetRequestHook(nil) })

	h := AuthMiddleware(store)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("quiet") == "1" && !SuppressRequestAudit(r) {
			t.Error("the handler must see the request's audit mark")
		}
		w.WriteHeader(http.StatusOK)
	}))
	for _, target := range []string{"/api/v1/analytics/overview?quiet=1", "/api/v1/analytics/heatmap"} {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req.Header.Set("Authorization", "Bearer "+session.Token)
		req.Header.Set("X-Request-ID", "same-id")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d", target, rec.Code)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if !seen["/api/v1/analytics/overview"] {
		t.Fatal("the quiet request must reach the hook suppressed")
	}
	if q, ok := seen["/api/v1/analytics/heatmap"]; !ok || q {
		t.Fatalf("another request with the same X-Request-ID must keep its record (seen %v)", seen)
	}

	// A request without a mark (one that did not pass through the middleware): suppression cannot be done, the caller knows this.
	if SuppressRequestAudit(httptest.NewRequest(http.MethodGet, "/", nil)) {
		t.Fatal("a request without a mark cannot be suppressed")
	}
}
