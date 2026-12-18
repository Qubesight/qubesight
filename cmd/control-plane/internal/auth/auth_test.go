// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"
)

func setupTestStore(t *testing.T) *SessionStore {
	os.Setenv("BOOTSTRAP_ADMIN_USER", "admin")
	os.Setenv("BOOTSTRAP_ADMIN_PASSWORD", "SecretAdminPass123!")
	os.Setenv("INTERNAL_API_TOKEN", "test-internal-token-456")

	store, err := NewSessionStore()
	if err != nil {
		t.Fatalf("Failed to initialize session store: %v", err)
	}

	// Add test operator and viewer users
	_, err = store.CreateUser("operator_user", "OpPass123!", RoleOperator)
	if err != nil {
		t.Fatalf("Failed to create operator user: %v", err)
	}

	_, err = store.CreateUser("viewer_user", "ViewerPass123!", RoleViewer)
	if err != nil {
		t.Fatalf("Failed to create viewer user: %v", err)
	}

	return store
}

func dummyHandler(statusCode int) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(statusCode)
		w.Write([]byte(`{"status":"ok"}`))
	})
}

func TestSessionStore_Authenticate(t *testing.T) {
	store := setupTestStore(t)

	// Valid login
	session, err := store.Authenticate("admin", "SecretAdminPass123!")
	if err != nil {
		t.Fatalf("Failed to authenticate admin: %v", err)
	}
	if len(session.Token) < 64 {
		t.Errorf("Expected >= 64-char token, got %d", len(session.Token))
	}
	if session.Role != RoleAdmin {
		t.Errorf("Expected admin role, got %s", session.Role)
	}

	// Validate token
	validSession, ok := store.ValidateToken(session.Token)
	if !ok || validSession == nil {
		t.Fatalf("Expected token to be valid")
	}

	// Invalid password
	_, err = store.Authenticate("admin", "WrongPass")
	if err == nil {
		t.Errorf("Expected authentication error for wrong password, got nil")
	}

	// Revoke token
	store.RevokeToken(session.Token)
	_, ok = store.ValidateToken(session.Token)
	if ok {
		t.Errorf("Expected token to be invalid after revocation")
	}
}

func TestSessionStore_RejectsLegacyPlaintextPassword(t *testing.T) {
	store := setupTestStore(t)
	store.mu.Lock()
	store.users["legacy"] = &User{
		ID:           "legacy-user",
		Username:     "legacy",
		Role:         RoleAdmin,
		PasswordHash: "LegacyPlaintextPassword!",
		CreatedAt:    time.Now(),
	}
	store.mu.Unlock()

	if _, err := store.Authenticate("legacy", "LegacyPlaintextPassword!"); err == nil {
		t.Fatal("legacy plaintext password must not authenticate")
	}
}

func TestAuthMiddleware_PublicEndpoints(t *testing.T) {
	store := setupTestStore(t)
	mw := AuthMiddleware(store)(dummyHandler(http.StatusOK))

	publicPaths := []string{
		"/healthz",
		"/readyz",
		"/api/v1/auth/login",
	}

	for _, path := range publicPaths {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rr := httptest.NewRecorder()
		mw.ServeHTTP(rr, req)

		if rr.Code != http.StatusOK {
			t.Errorf("Expected 200 for public endpoint %s, got %d", path, rr.Code)
		}
	}
}

func TestAuthMiddleware_AnonymousRejection(t *testing.T) {
	store := setupTestStore(t)
	mw := AuthMiddleware(store)(dummyHandler(http.StatusOK))

	protectedPaths := []string{
		"/api/v1/analytics/overview",
		"/api/v1/analytics/heatmap",
		"/api/v1/analytics/threats",
		"/api/v1/system/reports",
		"/api/v1/system/topology",
		"/api/v1/guardium/settings",
		"/api/v1/assets",
	}

	for _, path := range protectedPaths {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rr := httptest.NewRecorder()
		mw.ServeHTTP(rr, req)

		if rr.Code != http.StatusUnauthorized {
			t.Errorf("Expected 401 Unauthorized for anonymous request to %s, got %d", path, rr.Code)
		}
	}
}

func TestAuthMiddleware_ValidAuthentication(t *testing.T) {
	store := setupTestStore(t)
	session, err := store.Authenticate("admin", "SecretAdminPass123!")
	if err != nil {
		t.Fatalf("Login failed: %v", err)
	}

	mw := AuthMiddleware(store)(dummyHandler(http.StatusOK))

	// 1. Bearer Header
	req := httptest.NewRequest(http.MethodGet, "/api/v1/analytics/overview", nil)
	req.Header.Set("Authorization", "Bearer "+session.Token)
	rr := httptest.NewRecorder()
	mw.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Errorf("Expected 200 for Bearer auth, got %d", rr.Code)
	}

	// 2. Cookie Auth
	reqCookie := httptest.NewRequest(http.MethodGet, "/api/v1/analytics/overview", nil)
	reqCookie.AddCookie(&http.Cookie{
		Name:  CookieSessionName,
		Value: session.Token,
	})
	rrCookie := httptest.NewRecorder()
	mw.ServeHTTP(rrCookie, reqCookie)

	if rrCookie.Code != http.StatusOK {
		t.Errorf("Expected 200 for Cookie auth, got %d", rrCookie.Code)
	}
}

func TestAuthMiddleware_RoleBasedMutations(t *testing.T) {
	store := setupTestStore(t)

	viewerSession, _ := store.Authenticate("viewer_user", "ViewerPass123!")
	adminSession, _ := store.Authenticate("admin", "SecretAdminPass123!")

	mw := AuthMiddleware(store)(dummyHandler(http.StatusOK))

	// Viewer: GET is allowed (200)
	reqGet := httptest.NewRequest(http.MethodGet, "/api/v1/assets", nil)
	reqGet.Header.Set("Authorization", "Bearer "+viewerSession.Token)
	rrGet := httptest.NewRecorder()
	mw.ServeHTTP(rrGet, reqGet)
	if rrGet.Code != http.StatusOK {
		t.Errorf("Expected 200 for Viewer GET, got %d", rrGet.Code)
	}

	// Viewer: POST is forbidden (403)
	reqPost := httptest.NewRequest(http.MethodPost, "/api/v1/assets", bytes.NewBufferString("{}"))
	reqPost.Header.Set("Authorization", "Bearer "+viewerSession.Token)
	rrPost := httptest.NewRecorder()
	mw.ServeHTTP(rrPost, reqPost)
	if rrPost.Code != http.StatusForbidden {
		t.Errorf("Expected 403 Forbidden for Viewer POST, got %d", rrPost.Code)
	}

	// Viewer: DELETE is forbidden (403)
	reqDel := httptest.NewRequest(http.MethodDelete, "/api/v1/assets/asset-123", nil)
	reqDel.Header.Set("Authorization", "Bearer "+viewerSession.Token)
	rrDel := httptest.NewRecorder()
	mw.ServeHTTP(rrDel, reqDel)
	if rrDel.Code != http.StatusForbidden {
		t.Errorf("Expected 403 Forbidden for Viewer DELETE, got %d", rrDel.Code)
	}

	// Admin: POST is allowed (200)
	reqAdminPost := httptest.NewRequest(http.MethodPost, "/api/v1/assets", bytes.NewBufferString("{}"))
	reqAdminPost.Header.Set("Authorization", "Bearer "+adminSession.Token)
	rrAdminPost := httptest.NewRecorder()
	mw.ServeHTTP(rrAdminPost, reqAdminPost)
	if rrAdminPost.Code != http.StatusOK {
		t.Errorf("Expected 200 for Admin POST, got %d", rrAdminPost.Code)
	}
}

func TestAuthMiddleware_InternalRouteProtection(t *testing.T) {
	store := setupTestStore(t)
	mw := AuthMiddleware(store)(dummyHandler(http.StatusOK))

	internalPath := "/api/v1/internal/checkpoints"

	// 1. Anonymous request to internal route -> 401
	reqAnon := httptest.NewRequest(http.MethodGet, internalPath, nil)
	rrAnon := httptest.NewRecorder()
	mw.ServeHTTP(rrAnon, reqAnon)
	if rrAnon.Code != http.StatusUnauthorized {
		t.Errorf("Expected 401 for anonymous internal call, got %d", rrAnon.Code)
	}

	// 2. Regular user session token to internal route -> 401 (service identity required)
	session, _ := store.Authenticate("admin", "SecretAdminPass123!")
	reqUser := httptest.NewRequest(http.MethodGet, internalPath, nil)
	reqUser.Header.Set("Authorization", "Bearer "+session.Token)
	rrUser := httptest.NewRecorder()
	mw.ServeHTTP(rrUser, reqUser)
	if rrUser.Code != http.StatusUnauthorized {
		t.Errorf("Expected 401 for user token on internal route, got %d", rrUser.Code)
	}

	// 3. Valid X-Internal-Token -> 200
	reqInternal := httptest.NewRequest(http.MethodGet, internalPath, nil)
	reqInternal.Header.Set(HeaderInternalToken, "test-internal-token-456")
	rrInternal := httptest.NewRecorder()
	mw.ServeHTTP(rrInternal, reqInternal)
	if rrInternal.Code != http.StatusOK {
		t.Errorf("Expected 200 for valid internal token call, got %d", rrInternal.Code)
	}
}

func TestAuthMiddleware_InternalTokenCannotBecomeAdminOnUserAPI(t *testing.T) {
	store := setupTestStore(t)
	mw := AuthMiddleware(store)(dummyHandler(http.StatusOK))

	for _, header := range []string{HeaderInternalToken, "Authorization"} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/guardium/policies", nil)
		if header == "Authorization" {
			req.Header.Set(header, "Bearer test-internal-token-456")
		} else {
			req.Header.Set(header, "test-internal-token-456")
		}
		rr := httptest.NewRecorder()
		mw.ServeHTTP(rr, req)
		if rr.Code != http.StatusForbidden {
			t.Errorf("internal service token via %s reached user API: got %d, want 403", header, rr.Code)
		}
	}
}

func TestAuthHandlers_LoginLogoutMe(t *testing.T) {
	store := setupTestStore(t)
	handler := NewAuthHandler(store)

	// 1. Login success
	body, _ := json.Marshal(LoginRequest{
		Username: "admin",
		Password: "SecretAdminPass123!",
	})
	reqLogin := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", bytes.NewBuffer(body))
	rrLogin := httptest.NewRecorder()
	handler.LoginHandler(rrLogin, reqLogin)

	if rrLogin.Code != http.StatusOK {
		t.Fatalf("Expected 200 OK on login, got %d: %s", rrLogin.Code, rrLogin.Body.String())
	}

	var resp LoginResponse
	if err := json.NewDecoder(rrLogin.Body).Decode(&resp); err != nil {
		t.Fatalf("Failed to parse login response: %v", err)
	}
	if resp.Token == "" || resp.User.Role != RoleAdmin {
		t.Errorf("Unexpected login response: %+v", resp)
	}

	// 2. Me handler with authenticated context
	reqMe := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
	ctx := ContextWithUser(reqMe.Context(), &User{
		ID:       resp.User.ID,
		Username: resp.User.Username,
		Role:     resp.User.Role,
	})
	rrMe := httptest.NewRecorder()
	handler.MeHandler(rrMe, reqMe.WithContext(ctx))

	if rrMe.Code != http.StatusOK {
		t.Errorf("Expected 200 for /auth/me, got %d", rrMe.Code)
	}

	// 3. Logout handler
	reqLogout := httptest.NewRequest(http.MethodPost, "/api/v1/auth/logout", nil)
	reqLogout.Header.Set("Authorization", "Bearer "+resp.Token)
	rrLogout := httptest.NewRecorder()
	handler.LogoutHandler(rrLogout, reqLogout)

	if rrLogout.Code != http.StatusOK {
		t.Errorf("Expected 200 for /auth/logout, got %d", rrLogout.Code)
	}

	// Verify token is now invalid
	_, ok := store.ValidateToken(resp.Token)
	if ok {
		t.Errorf("Token should be revoked after logout")
	}
}

func TestAuthMiddleware_DEBUGDoesNotBypassAuth(t *testing.T) {
	os.Setenv("DEBUG", "true")
	defer os.Unsetenv("DEBUG")

	store := setupTestStore(t)
	mw := AuthMiddleware(store)(dummyHandler(http.StatusOK))

	// Even with DEBUG=true, anonymous request MUST be rejected with 401 Unauthorized
	req := httptest.NewRequest(http.MethodGet, "/api/v1/guardium/policies", nil)
	rr := httptest.NewRecorder()
	mw.ServeHTTP(rr, req)

	if rr.Code != http.StatusUnauthorized {
		t.Errorf("Expected 401 Unauthorized with DEBUG=true for anonymous request, got %d", rr.Code)
	}

	var errResp map[string]string
	_ = json.Unmarshal(rr.Body.Bytes(), &errResp)
	if errResp["error"] != "unauthorized" {
		t.Errorf("Expected error=unauthorized, got %s", errResp["error"])
	}
}

func TestAuthMiddleware_ExpiredSessionRejected(t *testing.T) {
	store := setupTestStore(t)
	mw := AuthMiddleware(store)(dummyHandler(http.StatusOK))

	// Create an expired session directly in store
	user, ok := store.GetUser("admin")
	if !ok || user == nil {
		t.Fatalf("Failed to get admin user")
	}
	expiredSession, err := store.CreateSessionForUser(user, -10*time.Minute, "")
	if err != nil {
		t.Fatalf("Failed to create expired session: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/guardium/policies", nil)
	req.Header.Set("Authorization", "Bearer "+expiredSession.Token)
	rr := httptest.NewRecorder()
	mw.ServeHTTP(rr, req)

	if rr.Code != http.StatusUnauthorized {
		t.Errorf("Expected 401 Unauthorized for expired session, got %d", rr.Code)
	}

	var errResp map[string]string
	_ = json.Unmarshal(rr.Body.Bytes(), &errResp)
	if errResp["message"] != "Invalid or expired session" {
		t.Errorf("Expected 'Invalid or expired session', got %s", errResp["message"])
	}
}

func TestSessionStore_FailClosedOnMissingSecret(t *testing.T) {
	os.Unsetenv("BOOTSTRAP_ADMIN_PASSWORD")
	os.Unsetenv("BOOTSTRAP_ADMIN_PASSWORD_FILE")
	// Use /dev/null/impossible which is guaranteed to fail with ENOTDIR even for root
	os.Setenv("SECRETS_DIR", "/dev/null/impossible")
	defer func() {
		os.Unsetenv("SECRETS_DIR")
		os.Setenv("BOOTSTRAP_ADMIN_PASSWORD", "SecretAdminPass123!")
	}()

	store, err := NewSessionStore()
	if err == nil {
		t.Fatalf("Expected NewSessionStore to fail closed and return error when secret cannot be created, got store=%+v", store)
	}
}

func TestAuthMiddleware_NoHardcodedInternalToken(t *testing.T) {
	os.Unsetenv("INTERNAL_API_TOKEN")
	os.Unsetenv("INTERNAL_API_TOKEN_FILE")
	os.Unsetenv("WORKER_SHARED_SECRET")
	os.Setenv("SECRETS_DIR", "/nonexistent_secrets_dir")
	defer os.Unsetenv("SECRETS_DIR")

	store := setupTestStore(t)
	mw := AuthMiddleware(store)(dummyHandler(http.StatusOK))

	// Worker attempting to use the old hardcoded secret "qubesight-internal-worker-secret-token" MUST be rejected
	req := httptest.NewRequest(http.MethodPost, "/api/v1/internal/checkpoints", bytes.NewBufferString(`{}`))
	req.Header.Set(HeaderInternalToken, "qubesight-internal-worker-secret-token")
	rr := httptest.NewRecorder()
	mw.ServeHTTP(rr, req)

	if rr.Code != http.StatusUnauthorized {
		t.Errorf("Expected 401 Unauthorized when attempting to use hardcoded internal token, got %d", rr.Code)
	}
}
