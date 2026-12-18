// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLoginCookieSecureOverrideIsDisposableOnly(t *testing.T) {
	t.Setenv("BOOTSTRAP_ADMIN_USER", "cookie-test-admin")
	t.Setenv("BOOTSTRAP_ADMIN_PASSWORD", "CookieTestPassword123!")

	login := func(t *testing.T) *http.Cookie {
		t.Helper()
		store, err := NewSessionStore()
		if err != nil {
			t.Fatalf("NewSessionStore: %v", err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"username":"cookie-test-admin","password":"CookieTestPassword123!"}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		NewAuthHandler(store).LoginHandler(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("login status = %d, body = %s", rec.Code, rec.Body.String())
		}
		for _, cookie := range rec.Result().Cookies() {
			if cookie.Name == CookieSessionName {
				return cookie
			}
		}
		t.Fatal("session cookie missing")
		return nil
	}

	t.Run("production defaults to secure", func(t *testing.T) {
		t.Setenv("ENVIRONMENT", "production")
		t.Setenv("REQUIRE_POSTGRES", "true")
		t.Setenv("CORE04D_DISPOSABLE_PROFILE", "false")
		t.Setenv("CORE04D_PROFILE", "")
		t.Setenv("AUTH_COOKIE_SECURE", "false")
		if cookie := login(t); !cookie.Secure {
			t.Fatal("production session cookie must remain Secure outside the disposable profile")
		}
	})

	t.Run("disposable loopback can opt out", func(t *testing.T) {
		t.Setenv("ENVIRONMENT", "production")
		t.Setenv("REQUIRE_POSTGRES", "true")
		t.Setenv("CORE04D_DISPOSABLE_PROFILE", "true")
		t.Setenv("CORE04D_PROFILE", "enabled")
		t.Setenv("AUTH_COOKIE_SECURE", "false")
		if cookie := login(t); cookie.Secure {
			t.Fatal("disposable loopback session cookie must not be Secure when explicitly overridden")
		}
	})
}
