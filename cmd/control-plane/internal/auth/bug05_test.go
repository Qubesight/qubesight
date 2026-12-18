// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/secrets"
)

// TestBUG05_AcceptanceCriteria explicitly tests all four acceptance criteria of BUG-05.
func TestBUG05_AcceptanceCriteria(t *testing.T) {
	os.Setenv("BOOTSTRAP_ADMIN_USER", "admin")
	os.Setenv("BOOTSTRAP_ADMIN_PASSWORD", "SuperSecurePassword123!")
	os.Setenv("INTERNAL_API_TOKEN", "worker-internal-secret-token")

	store, err := NewSessionStore()
	if err != nil {
		t.Fatalf("Failed to create session store: %v", err)
	}
	authHandler := NewAuthHandler(store)

	// Create a test viewer user
	_, err = store.CreateUser("test_viewer", "ViewerPass123!", RoleViewer)
	if err != nil {
		t.Fatalf("Failed to create viewer: %v", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"ok"}`))
	})
	mux.HandleFunc("/api/v1/auth/login", authHandler.LoginHandler)
	mux.HandleFunc("/api/v1/auth/logout", authHandler.LogoutHandler)
	mux.HandleFunc("/api/v1/auth/me", authHandler.MeHandler)
	mux.HandleFunc("/api/v1/system/capabilities", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"capabilities":[]}`))
	})
	mux.HandleFunc("/api/v1/assets", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"assets":[]}`))
	})
	mux.HandleFunc("/api/v1/internal/checkpoints", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"saved"}`))
	})

	handler := AuthMiddleware(store)(mux)

	// -------------------------------------------------------------
	// Acceptance 1: Anonymous call 401
	// -------------------------------------------------------------
	t.Run("Kabul 1: Anonim cagri 401", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/assets", nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusUnauthorized {
			t.Errorf("Expected 401 Unauthorized for anonymous request, got %d", rec.Code)
		}

		var errResp map[string]string
		_ = json.Unmarshal(rec.Body.Bytes(), &errResp)
		if errResp["error"] != "unauthorized" {
			t.Errorf("Expected error=unauthorized, got %s", errResp["error"])
		}
	})

	// -------------------------------------------------------------
	// Acceptance 2: Unauthorised call 403 (Viewer mutation)
	// -------------------------------------------------------------
	t.Run("Kabul 2: Yetkisiz cagri 403", func(t *testing.T) {
		viewerSession, err := store.Authenticate("test_viewer", "ViewerPass123!")
		if err != nil {
			t.Fatalf("Viewer login failed: %v", err)
		}

		// Viewer GET should succeed (200)
		reqGet := httptest.NewRequest(http.MethodGet, "/api/v1/assets", nil)
		reqGet.Header.Set("Authorization", "Bearer "+viewerSession.Token)
		recGet := httptest.NewRecorder()
		handler.ServeHTTP(recGet, reqGet)
		if recGet.Code != http.StatusOK {
			t.Errorf("Expected 200 for Viewer GET, got %d", recGet.Code)
		}

		// Viewer POST (mutation) must be rejected with 403 Forbidden
		reqPost := httptest.NewRequest(http.MethodPost, "/api/v1/assets", bytes.NewBufferString(`{"name":"test"}`))
		reqPost.Header.Set("Authorization", "Bearer "+viewerSession.Token)
		recPost := httptest.NewRecorder()
		handler.ServeHTTP(recPost, reqPost)

		if recPost.Code != http.StatusForbidden {
			t.Errorf("Expected 403 Forbidden for Viewer POST mutation, got %d", recPost.Code)
		}

		var errResp map[string]string
		_ = json.Unmarshal(recPost.Body.Bytes(), &errResp)
		if errResp["error"] != "forbidden" {
			t.Errorf("Expected error=forbidden, got %s", errResp["error"])
		}
	})

	// -------------------------------------------------------------
	// Acceptance 3: Secrets are not in the list response / log / SSE
	// -------------------------------------------------------------
	t.Run("Kabul 3: Secret log/liste/SSE redaksiyonu", func(t *testing.T) {
		logPayload := `data: [POSTGRES] Connected to postgres://admin:SuperSecretPostgresPassword123@10.0.0.5:5432/db with token=SecretAuthToken888\n\n`
		redacted := secrets.RedactString(logPayload)

		if strings.Contains(redacted, "SuperSecretPostgresPassword123") {
			t.Errorf("Log redaction failed: raw password found in output: %s", redacted)
		}
		if strings.Contains(redacted, "SecretAuthToken888") {
			t.Errorf("Log redaction failed: raw token found in output: %s", redacted)
		}
		if !strings.Contains(redacted, "postgres://admin:***@10.0.0.5:5432/db") {
			t.Errorf("Expected masked URI in redacted output, got: %s", redacted)
		}
		if !strings.Contains(redacted, "token=***") {
			t.Errorf("Expected masked token in redacted output, got: %s", redacted)
		}
	})

	// -------------------------------------------------------------
	// Acceptance 4: An internal worker call cannot mutate by bypassing the gateway
	// -------------------------------------------------------------
	t.Run("Kabul 4: Ic worker servis kimligi ve gateway mutasyon kontrolu", func(t *testing.T) {
		// Worker attempting to call internal mutation endpoint without token -> 401
		reqNoToken := httptest.NewRequest(http.MethodPost, "/api/v1/internal/checkpoints", bytes.NewBufferString(`{"shard":0}`))
		recNoToken := httptest.NewRecorder()
		handler.ServeHTTP(recNoToken, reqNoToken)
		if recNoToken.Code != http.StatusUnauthorized {
			t.Errorf("Expected 401 for worker call without internal token, got %d", recNoToken.Code)
		}

		// Worker with wrong token -> 401
		reqBadToken := httptest.NewRequest(http.MethodPost, "/api/v1/internal/checkpoints", bytes.NewBufferString(`{"shard":0}`))
		reqBadToken.Header.Set(HeaderInternalToken, "wrong-token")
		recBadToken := httptest.NewRecorder()
		handler.ServeHTTP(recBadToken, reqBadToken)
		if recBadToken.Code != http.StatusUnauthorized {
			t.Errorf("Expected 401 for worker call with wrong token, got %d", recBadToken.Code)
		}

		// Worker with valid X-Internal-Token -> 200
		reqValidToken := httptest.NewRequest(http.MethodPost, "/api/v1/internal/checkpoints", bytes.NewBufferString(`{"shard":0}`))
		reqValidToken.Header.Set(HeaderInternalToken, "worker-internal-secret-token")
		recValidToken := httptest.NewRecorder()
		handler.ServeHTTP(recValidToken, reqValidToken)
		if recValidToken.Code != http.StatusOK {
			t.Errorf("Expected 200 for worker call with valid internal token, got %d", recValidToken.Code)
		}

		// The same service credential cannot impersonate an administrator on
		// user-facing mutation routes.
		reqUserMutation := httptest.NewRequest(http.MethodPost, "/api/v1/assets", bytes.NewBufferString(`{"name":"forbidden"}`))
		reqUserMutation.Header.Set(HeaderInternalToken, "worker-internal-secret-token")
		recUserMutation := httptest.NewRecorder()
		handler.ServeHTTP(recUserMutation, reqUserMutation)
		if recUserMutation.Code != http.StatusForbidden {
			t.Errorf("Expected 403 for internal service token on user mutation, got %d", recUserMutation.Code)
		}
	})
}

// TestBUG05_ProductionDefaultPasswordRejected verifies that default/weak admin passwords are rejected in production.
func TestBUG05_ProductionDefaultPasswordRejected(t *testing.T) {
	origEnv := os.Getenv("ENVIRONMENT")
	origPass := os.Getenv("BOOTSTRAP_ADMIN_PASSWORD")
	defer func() {
		os.Setenv("ENVIRONMENT", origEnv)
		os.Setenv("BOOTSTRAP_ADMIN_PASSWORD", origPass)
	}()

	os.Setenv("ENVIRONMENT", "production")
	os.Setenv("BOOTSTRAP_ADMIN_PASSWORD", "admin")

	_, err := NewSessionStore()
	if err == nil {
		t.Fatal("Expected error when bootstrap admin password is 'admin' in production mode, got nil")
	}
	if !strings.Contains(err.Error(), "prohibits default, weak, or insecure admin passwords") {
		t.Errorf("Unexpected error message: %v", err)
	}
}

// TestBUG05_ProductionAuthBypassRejected verifies that dev/debug bypass flags are rejected in production.
func TestBUG05_ProductionAuthBypassRejected(t *testing.T) {
	origEnv := os.Getenv("ENVIRONMENT")
	origBypass := os.Getenv("AUTH_DISABLED")
	origPass := os.Getenv("BOOTSTRAP_ADMIN_PASSWORD")
	defer func() {
		os.Setenv("ENVIRONMENT", origEnv)
		os.Setenv("AUTH_DISABLED", origBypass)
		os.Setenv("BOOTSTRAP_ADMIN_PASSWORD", origPass)
	}()

	os.Setenv("ENVIRONMENT", "production")
	os.Setenv("BOOTSTRAP_ADMIN_PASSWORD", "SuperSecureProductionPassword123!")
	os.Setenv("AUTH_DISABLED", "true")

	store, err := NewSessionStore()
	if err != nil {
		t.Fatalf("Failed to initialize session store: %v", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/assets", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	handler := AuthMiddleware(store)(mux)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/assets", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Errorf("Expected 500 Security Violation for auth bypass in production, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "Auth bypass flags strictly prohibited in production mode") {
		t.Errorf("Unexpected body: %s", rec.Body.String())
	}
}

// TestBUG05_WorkerDirectAccessProtection verifies that worker HTTP endpoints cannot be bypassed directly without internal token.
func TestBUG05_WorkerDirectAccessProtection(t *testing.T) {
	origSecret := os.Getenv("INTERNAL_API_TOKEN")
	defer os.Setenv("INTERNAL_API_TOKEN", origSecret)
	os.Setenv("INTERNAL_API_TOKEN", "super-secret-internal-worker-token")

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
		w.Write([]byte(`{"status":"started"}`))
	})
	workerMux.HandleFunc("/api/v1/worker/stats", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"stats"}`))
	})

	handler := WorkerAuthMiddleware(workerMux)

	// 1. /healthz and /readyz probes must be public
	for _, probePath := range []string{"/healthz", "/readyz"} {
		req := httptest.NewRequest(http.MethodGet, probePath, nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Errorf("Expected 200 for probe %s, got %d", probePath, rec.Code)
		}
	}

	// 2. Direct operational call without token -> 401
	for _, protectedPath := range []string{"/api/v1/guardium/restore/start", "/api/v1/worker/stats"} {
		req := httptest.NewRequest(http.MethodPost, protectedPath, nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("Expected 401 for direct unauthenticated call to %s, got %d", protectedPath, rec.Code)
		}
	}

	// 3. Direct operational call with wrong token -> 401
	reqWrong := httptest.NewRequest(http.MethodPost, "/api/v1/guardium/restore/start", nil)
	reqWrong.Header.Set(HeaderInternalToken, "attacker-guessed-token")
	recWrong := httptest.NewRecorder()
	handler.ServeHTTP(recWrong, reqWrong)
	if recWrong.Code != http.StatusUnauthorized {
		t.Errorf("Expected 401 for invalid internal token, got %d", recWrong.Code)
	}

	// 4. Direct operational call with valid X-Internal-Token -> 200
	reqValid := httptest.NewRequest(http.MethodPost, "/api/v1/guardium/restore/start", nil)
	reqValid.Header.Set(HeaderInternalToken, "super-secret-internal-worker-token")
	recValid := httptest.NewRecorder()
	handler.ServeHTTP(recValid, reqValid)
	if recValid.Code != http.StatusOK {
		t.Errorf("Expected 200 for valid X-Internal-Token, got %d", recValid.Code)
	}

	// 5. Direct operational call with valid Authorization: Bearer <internal-token> -> 200
	reqBearer := httptest.NewRequest(http.MethodPost, "/api/v1/worker/stats", nil)
	reqBearer.Header.Set("Authorization", "Bearer super-secret-internal-worker-token")
	recBearer := httptest.NewRecorder()
	handler.ServeHTTP(recBearer, reqBearer)
	if recBearer.Code != http.StatusOK {
		t.Errorf("Expected 200 for valid Bearer token, got %d", recBearer.Code)
	}
}

// TestBUG05_CSRFAndCookieSecurity verifies cookie security attributes, CSRF double-submit token protection, and invalidation on logout.
func TestBUG05_CSRFAndCookieSecurity(t *testing.T) {
	os.Setenv("BOOTSTRAP_ADMIN_USER", "admin")
	os.Setenv("BOOTSTRAP_ADMIN_PASSWORD", "SuperSecurePassword123!")

	store, err := NewSessionStore()
	if err != nil {
		t.Fatalf("Failed to initialize session store: %v", err)
	}
	authHandler := NewAuthHandler(store)

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/auth/login", authHandler.LoginHandler)
	mux.HandleFunc("/api/v1/auth/logout", authHandler.LogoutHandler)
	mux.HandleFunc("/api/v1/assets", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"ok"}`))
	})

	handler := AuthMiddleware(store)(mux)

	// Step 1: Login via LoginHandler
	loginBody := `{"username":"admin","password":"SuperSecurePassword123!"}`
	reqLogin := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(loginBody))
	reqLogin.Header.Set("Content-Type", "application/json")
	recLogin := httptest.NewRecorder()
	handler.ServeHTTP(recLogin, reqLogin)

	if recLogin.Code != http.StatusOK {
		t.Fatalf("Login failed: %d, body: %s", recLogin.Code, recLogin.Body.String())
	}

	var loginResp LoginResponse
	if err := json.Unmarshal(recLogin.Body.Bytes(), &loginResp); err != nil {
		t.Fatalf("Failed to parse login response: %v", err)
	}
	if loginResp.CSRFToken == "" {
		t.Fatal("Login response missing csrf_token")
	}

	// Verify Cookies set
	cookies := recLogin.Result().Cookies()
	var sessionCookie *http.Cookie
	var csrfCookie *http.Cookie
	for _, c := range cookies {
		if c.Name == CookieSessionName {
			sessionCookie = c
		}
		if c.Name == CookieCSRFName {
			csrfCookie = c
		}
	}
	if sessionCookie == nil {
		t.Fatal("qubesight_session cookie not found in login response")
	}
	if !sessionCookie.HttpOnly {
		t.Errorf("qubesight_session cookie must be HttpOnly")
	}
	if csrfCookie == nil {
		t.Fatal("qubesight_csrf cookie not found in login response")
	}
	if csrfCookie.HttpOnly {
		t.Errorf("qubesight_csrf cookie must NOT be HttpOnly so frontend can read it")
	}
	if csrfCookie.Value != loginResp.CSRFToken {
		t.Errorf("CSRF cookie value %s != loginResp %s", csrfCookie.Value, loginResp.CSRFToken)
	}

	// Step 2: Cookie-authenticated GET (non-mutation) should succeed without CSRF header
	reqGet := httptest.NewRequest(http.MethodGet, "/api/v1/assets", nil)
	reqGet.AddCookie(sessionCookie)
	recGet := httptest.NewRecorder()
	handler.ServeHTTP(recGet, reqGet)
	if recGet.Code != http.StatusOK {
		t.Errorf("Cookie GET without CSRF should succeed (200), got %d", recGet.Code)
	}

	// Step 3: Cookie-authenticated POST (mutation) WITHOUT CSRF header must be rejected with 403 csrf_invalid
	reqPostNoCSRF := httptest.NewRequest(http.MethodPost, "/api/v1/assets", strings.NewReader(`{}`))
	reqPostNoCSRF.AddCookie(sessionCookie)
	reqPostNoCSRF.AddCookie(csrfCookie)
	recPostNoCSRF := httptest.NewRecorder()
	handler.ServeHTTP(recPostNoCSRF, reqPostNoCSRF)
	if recPostNoCSRF.Code != http.StatusForbidden {
		t.Errorf("Expected 403 Forbidden for cookie mutation without CSRF header, got %d", recPostNoCSRF.Code)
	}
	var errNoCSRF map[string]string
	_ = json.Unmarshal(recPostNoCSRF.Body.Bytes(), &errNoCSRF)
	if errNoCSRF["error"] != "csrf_invalid" {
		t.Errorf("Expected error=csrf_invalid, got %s", errNoCSRF["error"])
	}

	// Step 4: Cookie-authenticated POST with INVALID CSRF header must be rejected with 403 csrf_invalid
	reqPostWrongCSRF := httptest.NewRequest(http.MethodPost, "/api/v1/assets", strings.NewReader(`{}`))
	reqPostWrongCSRF.AddCookie(sessionCookie)
	reqPostWrongCSRF.AddCookie(csrfCookie)
	reqPostWrongCSRF.Header.Set(HeaderCSRFToken, "tampered-csrf-token")
	recPostWrongCSRF := httptest.NewRecorder()
	handler.ServeHTTP(recPostWrongCSRF, reqPostWrongCSRF)
	if recPostWrongCSRF.Code != http.StatusForbidden {
		t.Errorf("Expected 403 Forbidden for cookie mutation with wrong CSRF header, got %d", recPostWrongCSRF.Code)
	}

	// Step 5: Cookie-authenticated POST with MATCHING CSRF header must succeed (200)
	reqPostValidCSRF := httptest.NewRequest(http.MethodPost, "/api/v1/assets", strings.NewReader(`{}`))
	reqPostValidCSRF.AddCookie(sessionCookie)
	reqPostValidCSRF.AddCookie(csrfCookie)
	reqPostValidCSRF.Header.Set(HeaderCSRFToken, csrfCookie.Value)
	recPostValidCSRF := httptest.NewRecorder()
	handler.ServeHTTP(recPostValidCSRF, reqPostValidCSRF)
	if recPostValidCSRF.Code != http.StatusOK {
		t.Errorf("Expected 200 for cookie mutation with valid CSRF header, got %d", recPostValidCSRF.Code)
	}

	// Step 6: Header-authenticated POST (Bearer token) does NOT require CSRF token
	reqBearerPost := httptest.NewRequest(http.MethodPost, "/api/v1/assets", strings.NewReader(`{}`))
	reqBearerPost.Header.Set("Authorization", "Bearer "+loginResp.Token)
	recBearerPost := httptest.NewRecorder()
	handler.ServeHTTP(recBearerPost, reqBearerPost)
	if recBearerPost.Code != http.StatusOK {
		t.Errorf("Expected 200 for Bearer authenticated mutation without CSRF, got %d", recBearerPost.Code)
	}

	// Step 7: Logout invalidates session and clears cookies
	reqLogout := httptest.NewRequest(http.MethodPost, "/api/v1/auth/logout", nil)
	reqLogout.AddCookie(sessionCookie)
	reqLogout.AddCookie(csrfCookie)
	reqLogout.Header.Set(HeaderCSRFToken, csrfCookie.Value)
	recLogout := httptest.NewRecorder()
	handler.ServeHTTP(recLogout, reqLogout)
	if recLogout.Code != http.StatusOK {
		t.Errorf("Expected 200 for Logout, got %d", recLogout.Code)
	}

	// Verify cookies cleared with MaxAge < 0
	logoutCookies := recLogout.Result().Cookies()
	for _, c := range logoutCookies {
		if (c.Name == CookieSessionName || c.Name == CookieCSRFName) && c.MaxAge >= 0 {
			t.Errorf("Cookie %s was not cleared on logout (MaxAge=%d)", c.Name, c.MaxAge)
		}
	}

	// Step 8: Subsequent request using old session token must be rejected with 401 Unauthorized
	reqOldSession := httptest.NewRequest(http.MethodGet, "/api/v1/assets", nil)
	reqOldSession.AddCookie(sessionCookie)
	recOldSession := httptest.NewRecorder()
	handler.ServeHTTP(recOldSession, reqOldSession)
	if recOldSession.Code != http.StatusUnauthorized {
		t.Errorf("Expected 401 Unauthorized for revoked session after logout, got %d", recOldSession.Code)
	}
}

// TestBUG05_GranularRBACMatrix verifies role restrictions on Admin-only, SSE, Restore, and Export endpoints.
func TestBUG05_GranularRBACMatrix(t *testing.T) {
	os.Setenv("BOOTSTRAP_ADMIN_USER", "admin")
	os.Setenv("BOOTSTRAP_ADMIN_PASSWORD", "SuperSecurePassword123!")

	store, err := NewSessionStore()
	if err != nil {
		t.Fatalf("Failed to initialize session store: %v", err)
	}

	// Create test users
	adminUser, _ := store.GetUser("admin")
	adminSession, _ := store.CreateSessionForUser(adminUser, DefaultSessionTTL, "")

	analystPlain, _ := store.CreateUser("analyst_plain", "AnalystPass123!", RoleAnalyst)
	analystPlainSession, _ := store.CreateSessionForUser(analystPlain, DefaultSessionTTL, "")

	analystRestore, _ := store.CreateUser("analyst_restore", "AnalystPass123!", RoleAnalyst)
	analystRestore.Permissions = []string{string(ActionTriggerRestore)}
	analystRestoreSession, _ := store.CreateSessionForUser(analystRestore, DefaultSessionTTL, "")

	analystExport, _ := store.CreateUser("analyst_export", "AnalystPass123!", RoleAnalyst)
	analystExport.Permissions = []string{string(ActionExportReports)}
	analystExportSession, _ := store.CreateSessionForUser(analystExport, DefaultSessionTTL, "")

	auditorUser, _ := store.CreateUser("auditor_test", "AuditorPass123!", RoleAuditor)
	auditorSession, _ := store.CreateSessionForUser(auditorUser, DefaultSessionTTL, "")

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/admin/users", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/api/v1/license", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/api/v1/system/vector-config", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/api/v1/system/logs", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/api/v1/guardium/restore/start", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/api/v1/system/reports/export", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })

	handler := AuthMiddleware(store)(mux)

	// Subtest 1: Admin-only routes (/api/v1/admin/users, POST /api/v1/license, POST /api/v1/system/vector-config)
	t.Run("Admin-only routes", func(t *testing.T) {
		routes := []struct {
			method string
			path   string
		}{
			{http.MethodGet, "/api/v1/admin/users"},
			{http.MethodPost, "/api/v1/license"},
			{http.MethodPost, "/api/v1/system/vector-config"}, // raw Vector configuration: redefines the pipeline that parses all monitored traffic
		}

		for _, r := range routes {
			// Analyst must get 403
			reqAnalyst := httptest.NewRequest(r.method, r.path, nil)
			reqAnalyst.Header.Set("Authorization", "Bearer "+analystPlainSession.Token)
			recAnalyst := httptest.NewRecorder()
			handler.ServeHTTP(recAnalyst, reqAnalyst)
			if recAnalyst.Code != http.StatusForbidden {
				t.Errorf("Expected 403 for Analyst on %s %s, got %d", r.method, r.path, recAnalyst.Code)
			}

			// Admin must get 200
			reqAdmin := httptest.NewRequest(r.method, r.path, nil)
			reqAdmin.Header.Set("Authorization", "Bearer "+adminSession.Token)
			recAdmin := httptest.NewRecorder()
			handler.ServeHTTP(recAdmin, reqAdmin)
			if recAdmin.Code != http.StatusOK {
				t.Errorf("Expected 200 for Admin on %s %s, got %d", r.method, r.path, recAdmin.Code)
			}
		}
	})

	// Subtest 2: SSE Container Logs (/api/v1/system/logs)
	t.Run("SSE container logs", func(t *testing.T) {
		// Auditor must get 403
		reqAuditor := httptest.NewRequest(http.MethodGet, "/api/v1/system/logs?service=control-plane", nil)
		reqAuditor.Header.Set("Authorization", "Bearer "+auditorSession.Token)
		recAuditor := httptest.NewRecorder()
		handler.ServeHTTP(recAuditor, reqAuditor)
		if recAuditor.Code != http.StatusForbidden {
			t.Errorf("Expected 403 for Auditor on system logs, got %d", recAuditor.Code)
		}

		// Analyst must get 200
		reqAnalyst := httptest.NewRequest(http.MethodGet, "/api/v1/system/logs?service=control-plane", nil)
		reqAnalyst.Header.Set("Authorization", "Bearer "+analystPlainSession.Token)
		recAnalyst := httptest.NewRecorder()
		handler.ServeHTTP(recAnalyst, reqAnalyst)
		if recAnalyst.Code != http.StatusOK {
			t.Errorf("Expected 200 for Analyst on system logs, got %d", recAnalyst.Code)
		}
	})

	// Subtest 3: Restore mutations (/api/v1/guardium/restore/start)
	t.Run("Restore mutations", func(t *testing.T) {
		// Auditor must get 403
		reqAuditor := httptest.NewRequest(http.MethodPost, "/api/v1/guardium/restore/start", nil)
		reqAuditor.Header.Set("Authorization", "Bearer "+auditorSession.Token)
		recAuditor := httptest.NewRecorder()
		handler.ServeHTTP(recAuditor, reqAuditor)
		if recAuditor.Code != http.StatusForbidden {
			t.Errorf("Expected 403 for Auditor on restore start, got %d", recAuditor.Code)
		}

		// Plain Analyst without restore:trigger must get 403
		reqAnalystPlain := httptest.NewRequest(http.MethodPost, "/api/v1/guardium/restore/start", nil)
		reqAnalystPlain.Header.Set("Authorization", "Bearer "+analystPlainSession.Token)
		recAnalystPlain := httptest.NewRecorder()
		handler.ServeHTTP(recAnalystPlain, reqAnalystPlain)
		if recAnalystPlain.Code != http.StatusForbidden {
			t.Errorf("Expected 403 for Analyst without restore:trigger, got %d", recAnalystPlain.Code)
		}

		// Analyst with restore:trigger must get 200
		reqAnalystRestore := httptest.NewRequest(http.MethodPost, "/api/v1/guardium/restore/start", nil)
		reqAnalystRestore.Header.Set("Authorization", "Bearer "+analystRestoreSession.Token)
		recAnalystRestore := httptest.NewRecorder()
		handler.ServeHTTP(recAnalystRestore, reqAnalystRestore)
		if recAnalystRestore.Code != http.StatusOK {
			t.Errorf("Expected 200 for Analyst with restore:trigger, got %d", recAnalystRestore.Code)
		}

		// Admin must get 200
		reqAdmin := httptest.NewRequest(http.MethodPost, "/api/v1/guardium/restore/start", nil)
		reqAdmin.Header.Set("Authorization", "Bearer "+adminSession.Token)
		recAdmin := httptest.NewRecorder()
		handler.ServeHTTP(recAdmin, reqAdmin)
		if recAdmin.Code != http.StatusOK {
			t.Errorf("Expected 200 for Admin on restore start, got %d", recAdmin.Code)
		}
	})

	// Subtest 4: Report Export (/api/v1/system/reports/export)
	t.Run("Report export", func(t *testing.T) {
		// Auditor without export permission must get 403
		reqAuditor := httptest.NewRequest(http.MethodGet, "/api/v1/system/reports/export", nil)
		reqAuditor.Header.Set("Authorization", "Bearer "+auditorSession.Token)
		recAuditor := httptest.NewRecorder()
		handler.ServeHTTP(recAuditor, reqAuditor)
		if recAuditor.Code != http.StatusForbidden {
			t.Errorf("Expected 403 for Auditor without export permission, got %d", recAuditor.Code)
		}

		// Analyst without export permission must get 403
		reqAnalystPlain := httptest.NewRequest(http.MethodGet, "/api/v1/system/reports/export", nil)
		reqAnalystPlain.Header.Set("Authorization", "Bearer "+analystPlainSession.Token)
		recAnalystPlain := httptest.NewRecorder()
		handler.ServeHTTP(recAnalystPlain, reqAnalystPlain)
		if recAnalystPlain.Code != http.StatusForbidden {
			t.Errorf("Expected 403 for Analyst without export permission, got %d", recAnalystPlain.Code)
		}

		// Analyst with export permission must get 200
		reqAnalystExport := httptest.NewRequest(http.MethodGet, "/api/v1/system/reports/export", nil)
		reqAnalystExport.Header.Set("Authorization", "Bearer "+analystExportSession.Token)
		recAnalystExport := httptest.NewRecorder()
		handler.ServeHTTP(recAnalystExport, reqAnalystExport)
		if recAnalystExport.Code != http.StatusOK {
			t.Errorf("Expected 200 for Analyst with export permission, got %d", recAnalystExport.Code)
		}

		// Admin must get 200
		reqAdmin := httptest.NewRequest(http.MethodGet, "/api/v1/system/reports/export", nil)
		reqAdmin.Header.Set("Authorization", "Bearer "+adminSession.Token)
		recAdmin := httptest.NewRecorder()
		handler.ServeHTTP(recAdmin, reqAdmin)
		if recAdmin.Code != http.StatusOK {
			t.Errorf("Expected 200 for Admin on report export, got %d", recAdmin.Code)
		}
	})
}
