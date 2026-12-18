// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"testing"
)

// TestRealRouter_EndpointAuthorityMatrix tests the complete endpoint & authority matrix
// across all roles (Anonymous, Auditor, Analyst, Admin, Internal Service)
// using real HTTP handlers, reverse proxy, and production-grade auth middleware.
func TestRealRouter_EndpointAuthorityMatrix(t *testing.T) {
	origSecret := os.Getenv("INTERNAL_API_TOKEN")
	defer os.Setenv("INTERNAL_API_TOKEN", origSecret)
	internalTokenVal := "matrix-secret-internal-token-12345"
	os.Setenv("INTERNAL_API_TOKEN", internalTokenVal)

	// 1. Initialize Real Session Store
	store, err := NewSessionStore()
	if err != nil {
		t.Fatalf("Failed to initialize session store: %v", err)
	}
	authHandler := NewAuthHandler(store)

	// Create users with appropriate roles and permission sets
	adminUser, _ := store.GetUser("admin")
	adminSession, _ := store.CreateSessionForUser(adminUser, DefaultSessionTTL, "")

	analystPlain, _ := store.CreateUser("analyst_matrix_plain", "SecurePass123!", RoleAnalyst)
	analystPlainSession, _ := store.CreateSessionForUser(analystPlain, DefaultSessionTTL, "")

	analystRestore, _ := store.CreateUser("analyst_matrix_restore", "SecurePass123!", RoleAnalyst)
	analystRestore.Permissions = []string{string(ActionTriggerRestore)}
	analystRestoreSession, _ := store.CreateSessionForUser(analystRestore, DefaultSessionTTL, "")

	analystExport, _ := store.CreateUser("analyst_matrix_export", "SecurePass123!", RoleAnalyst)
	analystExport.Permissions = []string{string(ActionExportReports)}
	analystExportSession, _ := store.CreateSessionForUser(analystExport, DefaultSessionTTL, "")

	auditorUser, _ := store.CreateUser("auditor_matrix", "SecurePass123!", RoleAuditor)
	auditorSession, _ := store.CreateSessionForUser(auditorUser, DefaultSessionTTL, "")

	// 2. Set up Backend Worker HTTP Server with WorkerAuthMiddleware
	workerMux := http.NewServeMux()
	workerMux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"ok"}`))
	})
	workerMux.HandleFunc("/readyz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"ready"}`))
	})
	workerMux.HandleFunc("/api/v1/guardium/restore/start", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"restore_started"}`))
	})
	workerMux.HandleFunc("/api/v1/worker/stats", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"worker_stats"}`))
	})
	workerServer := httptest.NewServer(WorkerAuthMiddleware(workerMux))
	defer workerServer.Close()

	workerURL, err := url.Parse(workerServer.URL)
	if err != nil {
		t.Fatalf("Failed to parse worker server URL: %v", err)
	}

	// 3. Set up Gateway Reverse Proxy with Internal Token Injection
	proxy := httputil.NewSingleHostReverseProxy(workerURL)
	origDirector := proxy.Director
	proxy.Director = func(req *http.Request) {
		origDirector(req)
		if tok := GetInternalServiceToken(); tok != "" {
			req.Header.Set(HeaderInternalToken, tok)
		}
	}
	proxyHandler := func(w http.ResponseWriter, r *http.Request) {
		proxy.ServeHTTP(w, r)
	}

	// 4. Set up Gateway Main Mux with Real Route Registrations
	gatewayMux := http.NewServeMux()

	// Public routes
	gatewayMux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"ok"}`))
	})
	gatewayMux.HandleFunc("/ready", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"ok"}`))
	})
	gatewayMux.HandleFunc("/readyz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"ok"}`))
	})
	gatewayMux.HandleFunc("/api/v1/system/capabilities", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"capabilities":["ingest","reports"]}`))
	})

	// Auth routes
	gatewayMux.HandleFunc("/api/v1/auth/login", authHandler.LoginHandler)
	gatewayMux.HandleFunc("/api/v1/auth/logout", authHandler.LogoutHandler)
	gatewayMux.HandleFunc("/api/v1/auth/me", authHandler.MeHandler)

	// User-facing application routes
	gatewayMux.HandleFunc("/api/v1/assets", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"assets":[]}`))
	})
	gatewayMux.HandleFunc("/api/v1/system/reports/execute", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"data":[]}`))
	})
	gatewayMux.HandleFunc("/api/v1/system/logs", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`data: log line\n\n`))
	})
	gatewayMux.HandleFunc("/api/v1/system/reports/export", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`csv-report-content`))
	})
	gatewayMux.HandleFunc("/api/v1/admin/users", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"users":[]}`))
	})
	gatewayMux.HandleFunc("/api/v1/license", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"license_uploaded"}`))
	})

	// Worker proxied routes (Restore and worker stats)
	gatewayMux.HandleFunc("/api/v1/guardium/restore/start", proxyHandler)
	gatewayMux.HandleFunc("/api/v1/worker/stats", proxyHandler)

	// Internal service routes
	gatewayMux.HandleFunc("/api/v1/internal/checkpoints", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"checkpoint_recorded"}`))
	})

	// Wrap entire Gateway with AuthMiddleware
	gatewayHandler := AuthMiddleware(store)(gatewayMux)

	// -------------------------------------------------------------------------
	// MATRIX VERIFICATION TABLE
	// -------------------------------------------------------------------------
	type MatrixTestRow struct {
		Name           string
		Method         string
		Path           string
		Token          string
		HeaderKey      string
		HeaderVal      string
		UseCookieAuth  bool
		SessionCookie  string
		CSRFCookie     string
		CSRFHeader     string
		Body           string
		ExpectedStatus int
	}

	matrixTests := []MatrixTestRow{
		// 1. Probes & Whitelist (Anonymous -> 200)
		{"Public: GET /healthz", http.MethodGet, "/healthz", "", "", "", false, "", "", "", "", http.StatusOK},
		{"Public: GET /ready", http.MethodGet, "/ready", "", "", "", false, "", "", "", "", http.StatusOK},
		{"Public: GET /readyz", http.MethodGet, "/readyz", "", "", "", false, "", "", "", "", http.StatusOK},
		{"Capabilities require a session: GET /api/v1/system/capabilities", http.MethodGet, "/api/v1/system/capabilities", "", "", "", false, "", "", "", "", http.StatusUnauthorized},

		// 2. Anonymous access to protected endpoints -> 401 Unauthorized
		{"Anonymous: GET /api/v1/assets", http.MethodGet, "/api/v1/assets", "", "", "", false, "", "", "", "", http.StatusUnauthorized},
		{"Anonymous: POST /api/v1/assets", http.MethodPost, "/api/v1/assets", "", "", "", false, "", "", "", `{}`, http.StatusUnauthorized},
		{"Anonymous: GET /api/v1/system/logs", http.MethodGet, "/api/v1/system/logs", "", "", "", false, "", "", "", "", http.StatusUnauthorized},
		{"Anonymous: GET /api/v1/system/reports/export", http.MethodGet, "/api/v1/system/reports/export", "", "", "", false, "", "", "", "", http.StatusUnauthorized},
		{"Anonymous: POST /api/v1/guardium/restore/start", http.MethodPost, "/api/v1/guardium/restore/start", "", "", "", false, "", "", "", `{}`, http.StatusUnauthorized},
		{"Anonymous: GET /api/v1/admin/users", http.MethodGet, "/api/v1/admin/users", "", "", "", false, "", "", "", "", http.StatusUnauthorized},
		{"Anonymous: POST /api/v1/license", http.MethodPost, "/api/v1/license", "", "", "", false, "", "", "", `{}`, http.StatusUnauthorized},
		{"Anonymous: POST /api/v1/internal/checkpoints", http.MethodPost, "/api/v1/internal/checkpoints", "", "", "", false, "", "", "", `{}`, http.StatusUnauthorized},

		// 3. Internal Service Token Boundaries
		// Allowed on /api/v1/internal/*
		{"Internal Service Token on /api/v1/internal/checkpoints", http.MethodPost, "/api/v1/internal/checkpoints", "", HeaderInternalToken, internalTokenVal, false, "", "", "", `{}`, http.StatusOK},
		// Forbidden on User-facing APIs
		{"Internal Service Token on /api/v1/assets (cannot elevate)", http.MethodGet, "/api/v1/assets", "", HeaderInternalToken, internalTokenVal, false, "", "", "", "", http.StatusForbidden},
		{"Internal Service Token on /api/v1/admin/users (cannot elevate)", http.MethodGet, "/api/v1/admin/users", "", HeaderInternalToken, internalTokenVal, false, "", "", "", "", http.StatusForbidden},

		// 4. Auditor Role Restrictions
		{"Auditor: GET /api/v1/assets (read allowed)", http.MethodGet, "/api/v1/assets", auditorSession.Token, "", "", false, "", "", "", "", http.StatusOK},
		{"Auditor: POST /api/v1/assets (mutation forbidden -> 403)", http.MethodPost, "/api/v1/assets", auditorSession.Token, "", "", false, "", "", "", `{}`, http.StatusForbidden},
		{"Auditor: GET /api/v1/system/logs (raw logs forbidden -> 403)", http.MethodGet, "/api/v1/system/logs", auditorSession.Token, "", "", false, "", "", "", "", http.StatusForbidden},
		{"Auditor: POST /api/v1/guardium/restore/start (restore forbidden -> 403)", http.MethodPost, "/api/v1/guardium/restore/start", auditorSession.Token, "", "", false, "", "", "", `{}`, http.StatusForbidden},
		{"Auditor: GET /api/v1/system/reports/export (export forbidden -> 403)", http.MethodGet, "/api/v1/system/reports/export", auditorSession.Token, "", "", false, "", "", "", "", http.StatusForbidden},
		{"Auditor: GET /api/v1/admin/users (admin-only forbidden -> 403)", http.MethodGet, "/api/v1/admin/users", auditorSession.Token, "", "", false, "", "", "", "", http.StatusForbidden},

		// 5. Analyst Role Restrictions & Scopes
		{"Analyst: GET /api/v1/assets (read allowed)", http.MethodGet, "/api/v1/assets", analystPlainSession.Token, "", "", false, "", "", "", "", http.StatusOK},
		// The monitored database inventory is product configuration: the analyst cannot change it (it used to be open as a "general change").
		{"Analyst: POST /api/v1/assets (product configuration -> 403)", http.MethodPost, "/api/v1/assets", analystPlainSession.Token, "", "", false, "", "", "", `{}`, http.StatusForbidden},
		{"Analyst: POST /api/v1/system/reports/execute (daily data work allowed)", http.MethodPost, "/api/v1/system/reports/execute", analystPlainSession.Token, "", "", false, "", "", "", `{}`, http.StatusOK},
		{"Analyst: GET /api/v1/system/logs (logs allowed)", http.MethodGet, "/api/v1/system/logs", analystPlainSession.Token, "", "", false, "", "", "", "", http.StatusOK},
		{"Analyst: GET /api/v1/admin/users (admin-only forbidden -> 403)", http.MethodGet, "/api/v1/admin/users", analystPlainSession.Token, "", "", false, "", "", "", "", http.StatusForbidden},
		{"Analyst: POST /api/v1/license (admin-only forbidden -> 403)", http.MethodPost, "/api/v1/license", analystPlainSession.Token, "", "", false, "", "", "", `{}`, http.StatusForbidden},
		{"Analyst (Plain): POST /api/v1/guardium/restore/start (missing restore:trigger -> 403)", http.MethodPost, "/api/v1/guardium/restore/start", analystPlainSession.Token, "", "", false, "", "", "", `{}`, http.StatusForbidden},
		{"Analyst (With restore:trigger): POST /api/v1/guardium/restore/start (proxied to worker -> 200)", http.MethodPost, "/api/v1/guardium/restore/start", analystRestoreSession.Token, "", "", false, "", "", "", `{}`, http.StatusOK},
		{"Analyst (Plain): GET /api/v1/system/reports/export (missing reports:export -> 403)", http.MethodGet, "/api/v1/system/reports/export", analystPlainSession.Token, "", "", false, "", "", "", "", http.StatusForbidden},
		{"Analyst (With reports:export): GET /api/v1/system/reports/export (export allowed -> 200)", http.MethodGet, "/api/v1/system/reports/export", analystExportSession.Token, "", "", false, "", "", "", "", http.StatusOK},

		// 6. Admin Role Privileges (All allowed)
		{"Admin: GET /api/v1/assets", http.MethodGet, "/api/v1/assets", adminSession.Token, "", "", false, "", "", "", "", http.StatusOK},
		{"Admin: POST /api/v1/assets", http.MethodPost, "/api/v1/assets", adminSession.Token, "", "", false, "", "", "", `{}`, http.StatusOK},
		{"Admin: GET /api/v1/system/logs", http.MethodGet, "/api/v1/system/logs", adminSession.Token, "", "", false, "", "", "", "", http.StatusOK},
		{"Admin: GET /api/v1/admin/users", http.MethodGet, "/api/v1/admin/users", adminSession.Token, "", "", false, "", "", "", "", http.StatusOK},
		{"Admin: POST /api/v1/license", http.MethodPost, "/api/v1/license", adminSession.Token, "", "", false, "", "", "", `{}`, http.StatusOK},
		{"Admin: POST /api/v1/guardium/restore/start (proxied to worker -> 200)", http.MethodPost, "/api/v1/guardium/restore/start", adminSession.Token, "", "", false, "", "", "", `{}`, http.StatusOK},
		{"Admin: GET /api/v1/system/reports/export", http.MethodGet, "/api/v1/system/reports/export", adminSession.Token, "", "", false, "", "", "", "", http.StatusOK},

		// 7. CSRF Double-Submit Protection for Cookie-Authenticated Mutations
		{"Cookie Mutation without CSRF header -> 403", http.MethodPost, "/api/v1/assets", "", "", "", true, adminSession.Token, "csrf-valid-123", "", `{}`, http.StatusForbidden},
		{"Cookie Mutation with mismatched CSRF header -> 403", http.MethodPost, "/api/v1/assets", "", "", "", true, adminSession.Token, "csrf-valid-123", "csrf-wrong-456", `{}`, http.StatusForbidden},
		{"Cookie Mutation with matching CSRF header -> 200", http.MethodPost, "/api/v1/assets", "", "", "", true, adminSession.Token, csrfTokenForSession(adminSession.Token), csrfTokenForSession(adminSession.Token), `{}`, http.StatusOK},
		{"Cookie GET without CSRF header -> 200", http.MethodGet, "/api/v1/assets", "", "", "", true, adminSession.Token, "", "", "", http.StatusOK},
	}

	for _, tc := range matrixTests {
		t.Run(tc.Name, func(t *testing.T) {
			var bodyReader *strings.Reader
			if tc.Body != "" {
				bodyReader = strings.NewReader(tc.Body)
			} else {
				bodyReader = strings.NewReader("")
			}

			req := httptest.NewRequest(tc.Method, tc.Path, bodyReader)

			if tc.Token != "" {
				req.Header.Set("Authorization", "Bearer "+tc.Token)
			}
			if tc.HeaderKey != "" && tc.HeaderVal != "" {
				req.Header.Set(tc.HeaderKey, tc.HeaderVal)
			}
			if tc.UseCookieAuth {
				if tc.SessionCookie != "" {
					req.AddCookie(&http.Cookie{
						Name:  CookieSessionName,
						Value: tc.SessionCookie,
					})
				}
				if tc.CSRFCookie != "" {
					req.AddCookie(&http.Cookie{
						Name:  CookieCSRFName,
						Value: tc.CSRFCookie,
					})
				}
				if tc.CSRFHeader != "" {
					req.Header.Set(HeaderCSRFToken, tc.CSRFHeader)
				}
			}

			rec := httptest.NewRecorder()
			gatewayHandler.ServeHTTP(rec, req)

			if rec.Code != tc.ExpectedStatus {
				t.Errorf("[%s] Expected HTTP status %d, got %d. Body: %s", tc.Name, tc.ExpectedStatus, rec.Code, rec.Body.String())
			}
		})
	}
}

// TestWorkerDirectAccess_CannotBypassGateway verifies that invoking the worker directly
// without passing through the gateway (or without the internal service token) is blocked.
func TestWorkerDirectAccess_CannotBypassGateway(t *testing.T) {
	origSecret := os.Getenv("INTERNAL_API_TOKEN")
	defer os.Setenv("INTERNAL_API_TOKEN", origSecret)
	internalTokenVal := "worker-direct-test-token"
	os.Setenv("INTERNAL_API_TOKEN", internalTokenVal)

	workerMux := http.NewServeMux()
	workerMux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"ok"}`))
	})
	workerMux.HandleFunc("/api/v1/guardium/restore/start", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"restored"}`))
	})

	workerHandler := WorkerAuthMiddleware(workerMux)

	// 1. Direct unauthenticated request to worker restore endpoint -> 401
	reqAnon := httptest.NewRequest(http.MethodPost, "/api/v1/guardium/restore/start", bytes.NewBufferString(`{}`))
	recAnon := httptest.NewRecorder()
	workerHandler.ServeHTTP(recAnon, reqAnon)
	if recAnon.Code != http.StatusUnauthorized {
		t.Errorf("Expected 401 for direct anonymous call to worker, got %d", recAnon.Code)
	}

	// 2. Direct request with fake internal token -> 401
	reqFake := httptest.NewRequest(http.MethodPost, "/api/v1/guardium/restore/start", bytes.NewBufferString(`{}`))
	reqFake.Header.Set(HeaderInternalToken, "wrong-token")
	recFake := httptest.NewRecorder()
	workerHandler.ServeHTTP(recFake, reqFake)
	if recFake.Code != http.StatusUnauthorized {
		t.Errorf("Expected 401 for fake token call to worker, got %d", recFake.Code)
	}

	// 3. Direct request with valid internal service token -> 200
	reqValid := httptest.NewRequest(http.MethodPost, "/api/v1/guardium/restore/start", bytes.NewBufferString(`{}`))
	reqValid.Header.Set(HeaderInternalToken, internalTokenVal)
	recValid := httptest.NewRecorder()
	workerHandler.ServeHTTP(recValid, reqValid)
	if recValid.Code != http.StatusOK {
		t.Errorf("Expected 200 for valid internal token call to worker, got %d", recValid.Code)
	}
}
