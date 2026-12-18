// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestLoginRejectsCrossSiteBrowserSubmissions(t *testing.T) {
	h := AuthMiddleware(setupTestStore(t))(dummyHandler(http.StatusNoContent))
	for _, path := range []string{"/api/v1/auth/login", "/api/v1/auth/mfa/verify"} {
		for _, tc := range []struct {
			site, origin, contentType string
			want                      int
		}{
			{"cross-site", "https://attacker.test", "application/json", http.StatusForbidden},
			{"", "https://attacker.test", "text/plain", http.StatusForbidden},
			{"", "null", "", http.StatusForbidden},
			{"same-origin", "https://qubesight.test", "application/json; charset=utf-8", http.StatusNoContent},
			{"", "", "", http.StatusNoContent},
		} {
			r := httptest.NewRequest(http.MethodPost, path, nil)
			r.Header.Set("Sec-Fetch-Site", tc.site)
			r.Header.Set("Origin", tc.origin)
			r.Header.Set("Content-Type", tc.contentType)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.want {
				t.Fatalf("%s %+v: %d", path, tc, w.Code)
			}
		}
	}
}

func TestCSRFTokensAreBoundToTheSessionAndProtectLogout(t *testing.T) {
	store := setupTestStore(t)
	user, _ := store.GetUser("admin")
	first, err := store.CreateSessionForUser(user, DefaultSessionTTL, "")
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.CreateSessionForUser(user, DefaultSessionTTL, "")
	if err != nil {
		t.Fatal(err)
	}
	h := AuthMiddleware(store)(dummyHandler(http.StatusNoContent))
	for _, path := range []string{"/api/v1/auth/logout", "/api/v1/auth/change-password"} {
		for _, tc := range []struct {
			name, csrf string
			status     int
		}{
			{"missing", "", http.StatusForbidden},
			{"planted matching cookie and header", "attacker-controlled", http.StatusForbidden},
			{"different session", csrfTokenForSession(second.Token), http.StatusForbidden},
			{"correct session", csrfTokenForSession(first.Token), http.StatusNoContent},
		} {
			t.Run(path+"/"+tc.name, func(t *testing.T) {
				r := httptest.NewRequest(http.MethodPost, path, nil)
				r.AddCookie(&http.Cookie{Name: CookieSessionName, Value: first.Token})
				r.AddCookie(&http.Cookie{Name: CookieCSRFName, Value: tc.csrf})
				r.Header.Set(HeaderCSRFToken, tc.csrf)
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				if w.Code != tc.status {
					t.Fatalf("got %d, want %d: %s", w.Code, tc.status, w.Body.String())
				}
			})
		}
		// Explicit bearer credentials do not need a browser CSRF token.
		r := httptest.NewRequest(http.MethodPost, path, nil)
		r.Header.Set("Authorization", "Bearer "+first.Token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusNoContent {
			t.Fatalf("bearer: %d", w.Code)
		}
	}
}

// SEC-02 #2: logout is POST only. Since the CSRF check is done only on modifying methods, a logout by GET would let another site end the user's session with a top-level link
// (the SameSite=Lax session cookie is sent).
func TestLogoutIsPostOnlySoCrossSiteNavigationCannotSignTheUserOut(t *testing.T) {
	store := setupTestStore(t)
	user, _ := store.GetUser("admin")
	sess, err := store.CreateSessionForUser(user, DefaultSessionTTL, "")
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/auth/logout", NewAuthHandler(store).LogoutHandler)
	h := AuthMiddleware(store)(mux)
	send := func(method, csrf string) int {
		r := httptest.NewRequest(method, "/api/v1/auth/logout", nil)
		r.Header.Set("Sec-Fetch-Site", "cross-site")
		r.AddCookie(&http.Cookie{Name: CookieSessionName, Value: sess.Token})
		if csrf != "" {
			r.AddCookie(&http.Cookie{Name: CookieCSRFName, Value: csrf})
			r.Header.Set(HeaderCSRFToken, csrf)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	for _, m := range []string{http.MethodGet, http.MethodHead} {
		if code := send(m, ""); code != http.StatusMethodNotAllowed {
			t.Fatalf("%s çıkış: %d, 405 bekleniyordu", m, code)
		}
		if _, ok := store.ValidateToken(sess.Token); !ok {
			t.Fatalf("%s isteği oturumu kapattı", m)
		}
	}
	if code := send(http.MethodPost, ""); code != http.StatusForbidden {
		t.Fatalf("CSRF'siz POST: %d", code)
	}
	if code := send(http.MethodPost, csrfTokenForSession(sess.Token)); code != http.StatusOK {
		t.Fatalf("geçerli POST çıkış: %d", code)
	}
	if _, ok := store.ValidateToken(sess.Token); ok {
		t.Fatal("POST çıkıştan sonra oturum hâlâ geçerli")
	}
}

func TestUnknownRolesFailClosedEvenOnSelfServicePaths(t *testing.T) {
	for _, role := range []Role{"", "super_admin", "corrupt"} {
		for _, path := range []string{"/api/v1/assets", "/api/v1/auth/change-password", "/api/v1/system/policies"} {
			for _, method := range []string{http.MethodGet, http.MethodPost} {
				if Decide(role, nil, method, path, DefaultSoDPolicy()).Allowed {
					t.Fatalf("unknown role %q allowed on %s", role, path)
				}
			}
		}
	}
}
