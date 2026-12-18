// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/testutil"
)

// SEC-05 #14: the last active administrator is not locked out by wrong passwords; it is locked out when there is another active administrator.
func TestLastAdminIsNotLockedButOthersAre(t *testing.T) {
	s := newPolicyStore(t, func(p *PasswordPolicy) { p.LockoutThreshold, p.LockoutMinutes = 3, 5 })
	// The installation's admin account is the only administrator.
	for i := 0; i < 6; i++ {
		if _, err := s.Authenticate("admin", "wrong"); !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("son yönetici kilitlenmemeli (deneme %d): %v", i, err)
		}
	}
	if _, err := s.Authenticate("admin", "SecretAdminPass123!"); err != nil {
		t.Fatalf("son yönetici doğru parolayla girebilmeli: %v", err)
	}
	// With a second active administrator the threshold applies.
	ops, _, err := s.CreateManagedUser(NewUserSpec{Username: "ops.admin", Role: RoleAdmin, Password: "Tr0ub4dor&3-Kv7x", CreatedBy: "test"})
	if err != nil {
		t.Fatal(err)
	}
	var locked *LockedError
	for i := 0; i < 3; i++ {
		_, err = s.Authenticate("ops.admin", "wrong")
	}
	if !errors.As(err, &locked) {
		t.Fatalf("başka yönetici varken kilitlenmeli: %v", err)
	}
	// When ops.admin is disabled admin is again the last active administrator.
	dis := true
	if _, _, err := s.UpdateUser(ops.ID, UserUpdate{Disabled: &dis}); err != nil {
		t.Fatal(err)
	}
	a, _ := s.GetUser("admin")
	if !s.lockoutExempt(a) {
		t.Fatal("devre dışı ikinci yönetici sayılmamalı")
	}
	an, _, _ := s.CreateManagedUser(NewUserSpec{Username: "an.lyst", Role: RoleAnalyst, Password: "Tr0ub4dor&3-Kv7x", CreatedBy: "test"})
	if s.lockoutExempt(an) {
		t.Fatal("analist muaf olmamalı")
	}
}

// SEC-05 #14: 429 after 20 failed logins from the same source; another source is not affected; it opens when the window ends.
func TestLoginIPLimiter(t *testing.T) {
	h := NewAuthHandler(newPolicyStore(t, func(p *PasswordPolicy) { p.LockoutThreshold = 0 }))
	now := time.Now()
	h.ipLimit.now = func() time.Time { return now }
	login := func(ip, user, pw string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"username":"`+user+`","password":"`+pw+`"}`))
		r.RemoteAddr = ip + ":40000"
		w := httptest.NewRecorder()
		h.LoginHandler(w, r)
		return w
	}
	for i := 0; i < loginIPMaxFailures; i++ {
		if c := login("203.0.113.9", "user"+string(rune('a'+i%26)), "x").Code; c != http.StatusUnauthorized {
			t.Fatalf("deneme %d: %d", i, c)
		}
	}
	w := login("203.0.113.9", "admin", "SecretAdminPass123!")
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" {
		t.Fatalf("sınırda 429 beklenir (doğru parolayla da): %d", w.Code)
	}
	if c := login("198.51.100.7", "admin", "SecretAdminPass123!").Code; c != http.StatusOK {
		t.Fatalf("başka kaynak etkilenmemeli: %d", c)
	}
	now = now.Add(loginIPWindow + time.Second)
	if c := login("203.0.113.9", "admin", "SecretAdminPass123!").Code; c != http.StatusOK {
		t.Fatalf("pencere bitince açılmalı: %d", c)
	}
}

// The same on a real PostgreSQL (the exemption count is read from the source).
func TestLastAdminExemptionPostgres(t *testing.T) {
	db := testutil.Postgres(t)
	s := newDBStore(t, db)
	p := DefaultPasswordPolicy()
	p.LockoutThreshold, p.LockoutMinutes = 3, 5
	if err := s.SavePolicy(p); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		if _, err := s.Authenticate("admin", "wrong"); !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("son yönetici kilitlenmemeli (deneme %d): %v", i, err)
		}
	}
	if _, _, err := s.CreateManagedUser(NewUserSpec{Username: "ops.admin", Role: RoleAdmin, Password: "Tr0ub4dor&3-Kv7x", CreatedBy: "test"}); err != nil {
		t.Fatal(err)
	}
	var locked *LockedError
	var err error
	for i := 0; i < 3; i++ {
		_, err = s.Authenticate("admin", "wrong")
	}
	if !errors.As(err, &locked) {
		t.Fatalf("ikinci yönetici varken kilitlenmeli: %v", err)
	}
}
