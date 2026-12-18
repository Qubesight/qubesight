// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// So that the password change screen can show the requirements beforehand the policy endpoint is open to every authenticated role
// (including a session awaiting a mandatory password change); an unauthenticated request and write methods are rejected.
func TestPasswordPolicyEndpoint(t *testing.T) {
	s := newPolicyStore(t, func(p *PasswordPolicy) { p.MinLength, p.HistoryCount = 14, 6 })
	h := NewAuthHandler(s)
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/auth/password-policy", h.PasswordPolicyHandler)
	protected := AuthMiddleware(s)(mux)

	call := func(method, token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/api/v1/auth/password-policy", nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		protected.ServeHTTP(rec, req)
		return rec
	}

	if rec := call(http.MethodGet, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("kimliksiz istek reddedilmeli, kod=%d", rec.Code)
	}

	// An account awaiting a mandatory password change must be able to read the policy too (other endpoints stay closed).
	u, temp, err := s.CreateManagedUser(NewUserSpec{Username: "forced.user", Role: RoleAnalyst, CreatedBy: "iam"})
	if err != nil || !u.MustChangePassword {
		t.Fatalf("hesap: %v %+v", err, u)
	}
	sess, err := s.Authenticate("forced.user", temp)
	if err != nil || !sess.MustChangePassword {
		t.Fatalf("giriş: %v", err)
	}
	rec := call(http.MethodGet, sess.Token)
	if rec.Code != http.StatusOK {
		t.Fatalf("zorunlu değişiklik bekleyen oturum politikayı okuyabilmeli, kod=%d gövde=%s", rec.Code, rec.Body.String())
	}
	var got PasswordPolicy
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.MinLength != 14 || got.HistoryCount != 6 {
		t.Fatalf("politika yanıtı beklenenden farklı: %+v %v", got, err)
	}
	if rec := call(http.MethodPost, sess.Token); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("yazma yöntemi reddedilmeli, kod=%d", rec.Code)
	}
}
