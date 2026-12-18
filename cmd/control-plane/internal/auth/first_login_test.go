// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	_ "github.com/lib/pq"
)

func TestLoginInfoEndpointIsPublicAndNarrow(t *testing.T) {
	t.Setenv("QUBESIGHT_DEFAULT_LANGUAGE", "")
	if !IsPublicEndpoint("/api/v1/auth/login-info") {
		t.Fatal("giriş sayfası bilgisi oturumsuz okunabilmeli")
	}
	store, err := NewSessionStore()
	if err != nil {
		t.Fatal(err)
	}
	get := func(h *AuthHandler) map[string]any {
		t.Helper()
		rec := httptest.NewRecorder()
		h.LoginInfoHandler(rec, httptest.NewRequest(http.MethodGet, "/api/v1/auth/login-info", nil))
		if rec.Code != 200 || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("HTTP %d, cache %q", rec.Code, rec.Header().Get("Cache-Control"))
		}
		var got map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || len(got) != 2 {
			t.Fatalf("yalnız edition + first_login_hint beklenirdi: %s", rec.Body.String())
		}
		return got
	}
	h := &AuthHandler{store: store}
	if got := get(h); got["edition"] != "" || got["first_login_hint"] != "" {
		t.Fatalf("kaynak yokken boş: %v", got)
	}
	// The edition label comes from the licence-tied source (on a Community installation the card must not say "Enterprise"); an unknown value is not shown.
	for in, want := range map[string]string{"community": "community", "Enterprise": "enterprise", "standard": "", "": ""} {
		v := in
		h.SetEditionSource(func() string { return v })
		if got := get(h); got["edition"] != want {
			t.Fatalf("kaynak %q: edition %v, beklenen %q", in, got["edition"], want)
		}
	}
	rec := httptest.NewRecorder()
	h.LoginInfoHandler(rec, httptest.NewRequest(http.MethodPost, "/api/v1/auth/login-info", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST: HTTP %d", rec.Code)
	}
}

// AWS first start: the password the installation generated must be changed at first login. The flag is written to the database at the END of the installation (the cluster setup uses the admin
// API until then); two copies (cluster nodes) must see the flag without a restart, a session opened before the flag must close,
// the login page's hint must disappear when the password changes and when the command runs again the customer's password must not be forced again.
func TestRequireInitialPasswordChangeAcrossCopies(t *testing.T) {
	dsn := os.Getenv("POSTGRES_METADATA_DSN")
	if dsn == "" {
		t.Skip("POSTGRES_METADATA_DSN not set")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Ping(); err != nil {
		t.Skipf("Postgres unreachable (%v)", err)
	}
	// There is no system_settings in an empty (migration not applied) test database (CI's temporary PostgreSQL): the same definition as migrations/postgres/005.
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS system_settings (key VARCHAR(128) PRIMARY KEY, value JSONB NOT NULL, updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW())`); err != nil {
		t.Fatal(err)
	}
	newStore := func() *SessionStore {
		s, err := NewSessionStore()
		if err != nil {
			t.Fatal(err)
		}
		if err := s.SetDB(db); err != nil {
			t.Fatal(err)
		}
		return s
	}
	var prevSetting sql.NullString
	_ = db.QueryRow(`SELECT value::text FROM system_settings WHERE key = $1`, settingInitialCredentials).Scan(&prevSetting)
	user := fmt.Sprintf("fl_admin_%d", time.Now().UnixNano()%1_000_000_000)
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM auth_users WHERE LOWER(username) = LOWER($1)`, user)
		if prevSetting.Valid {
			_, _ = db.Exec(`UPDATE system_settings SET value = $2::jsonb WHERE key = $1`, settingInitialCredentials, prevSetting.String)
		} else {
			_, _ = db.Exec(`DELETE FROM system_settings WHERE key = $1`, settingInitialCredentials)
		}
	})

	nodeA, nodeB := newStore(), newStore()
	const pass = "Qs-1a2b3c4d5e6f-ABCDEF123456"
	if _, err := nodeA.CreateUserWithScopes(user, pass, RoleAdmin, nil); err != nil {
		t.Fatal(err)
	}
	// State of the setup administrator: the password has never been changed, no flag.
	if _, err := db.Exec(`UPDATE auth_users SET password_changed_at = NULL, must_change_password = FALSE WHERE LOWER(username) = LOWER($1)`, user); err != nil {
		t.Fatal(err)
	}
	early, err := nodeB.Authenticate(user, pass) // the first start's own login (or an early customer login): B's cache warms up
	if err != nil || early.MustChangePassword {
		t.Fatalf("bayraktan önce giriş: %v, must_change=%v", err, early != nil && early.MustChangePassword)
	}
	if h := queryFirstLoginHint(db); h.Hint != "" {
		// it may be a setting written for another setup administrator; not for this test's account
		t.Logf("önceden ipucu var (başka hesap): %q", h.Hint)
	}

	res, err := RequireInitialPasswordChange(db, user, "aws-secrets-manager")
	if err != nil || !res.Marked || res.AlreadyChanged || res.SessionsDropped < 1 {
		t.Fatalf("işaretleme: %+v, %v", res, err)
	}
	if h := queryFirstLoginHint(db); h.Hint != "aws-secrets-manager" {
		t.Fatalf("giriş sayfası ipucu: %q", h.Hint)
	}
	if _, ok := newStore().ValidateToken(early.Token); ok {
		t.Fatal("bayraktan önce açılan oturum kapanmalıydı")
	}

	// The other copy (B) sees the flag without a restart; until the change is made only the password endpoint is open.
	sess, err := nodeB.Authenticate(user, pass)
	if err != nil || !sess.MustChangePassword {
		t.Fatalf("B kopyasında giriş parola değişikliği istemeli: %v, %+v", err, sess)
	}
	const newPass = "Yeni-Musteri-Parolasi-2026!x"
	if err := nodeB.ChangeOwnPassword(sess.UserID, sess.Token, pass, newPass); err != nil {
		t.Fatalf("parola değişikliği: %v", err)
	}
	if h := queryFirstLoginHint(db); h.Hint != "" {
		t.Fatalf("parola değişince ipucu kaybolmalı: %q", h.Hint)
	}
	// Copy A logs in without the flag with the new password (the old password no longer passes).
	if s, err := nodeA.Authenticate(user, newPass); err != nil || s.MustChangePassword {
		t.Fatalf("A kopyasında yeni parola: %v, %+v", err, s)
	}
	if _, err := nodeA.Authenticate(user, pass); err == nil {
		t.Fatal("eski parola geçmemeli")
	}

	// If the first start script runs again the customer's password is not forced again.
	res, err = RequireInitialPasswordChange(db, user, "aws-secrets-manager")
	if err != nil || res.Marked || !res.AlreadyChanged {
		t.Fatalf("ikinci çalıştırma: %+v, %v", res, err)
	}
	if s, err := nodeB.Authenticate(user, newPass); err != nil || s.MustChangePassword {
		t.Fatalf("ikinci çalıştırmadan sonra bayrak olmamalı: %v, %+v", err, s)
	}

	if _, err := RequireInitialPasswordChange(db, "fl_yok_"+user, ""); !errors.Is(err, ErrNoSuchLocalUser) {
		t.Fatalf("olmayan hesap: %v", err)
	}
	if _, err := RequireInitialPasswordChange(db, user, "s3://elsewhere"); err == nil {
		t.Fatal("bilinmeyen yer reddedilmeli")
	}
}

// 2.0.108 (2.0.107 cloud test): after the English wizard the login page opened in Turkish. The installation's language (QUBESIGHT_DEFAULT_LANGUAGE)
// returns in the login page information; the UI opens in this language if the user has not chosen a language. An unknown value is not sent.
func TestLoginInfoCarriesTheInstallationLanguage(t *testing.T) {
	store, err := NewSessionStore()
	if err != nil {
		t.Fatal(err)
	}
	h := &AuthHandler{store: store}
	for env, want := range map[string]any{"en": "en", " EN ": "en", "tr": "tr", "de": nil, "": nil} {
		t.Setenv("QUBESIGHT_DEFAULT_LANGUAGE", env)
		rec := httptest.NewRecorder()
		h.LoginInfoHandler(rec, httptest.NewRequest(http.MethodGet, "/api/v1/auth/login-info", nil))
		var got map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got["default_language"] != want {
			t.Errorf("QUBESIGHT_DEFAULT_LANGUAGE=%q: default_language %v, beklenen %v", env, got["default_language"], want)
		}
	}
}
