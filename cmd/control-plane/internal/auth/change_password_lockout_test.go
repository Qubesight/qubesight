// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

// SEC-02 #1: a wrong current password in a password change is counted on the lock counter like login and re-authentication. Otherwise a stolen session could try the real
// password without limit (the "wrong password" / "password policy" responses would be an oracle), and once found change it and keep the account beyond the session lifetime.

const cpNewPass = "Yeni-Parola-Kv7x-2026!"

func TestChangePasswordWrongCurrentPasswordCountsTowardLockout(t *testing.T) {
	s := newPolicyStore(t, func(p *PasswordPolicy) { p.LockoutThreshold, p.LockoutMinutes = 3, 15 })
	u := newSettledMFAUser(t, s, "cp.lock", RoleAnalyst)
	for i := 1; i <= 2; i++ {
		err := s.ChangeOwnPassword(u.ID, "", fmt.Sprintf("yanlis-%d", i), cpNewPass)
		var locked *LockedError
		if err == nil || errors.As(err, &locked) {
			t.Fatalf("deneme %d: 'mevcut parola hatalı' bekleniyordu: %v", i, err)
		}
	}
	var locked *LockedError
	if err := s.ChangeOwnPassword(u.ID, "", "yanlis-3", cpNewPass); !errors.As(err, &locked) {
		t.Fatalf("eşikteki yanlış mevcut parola hesabı kilitlemeli: %v", err)
	}
	got, _ := s.GetUserByID(u.ID)
	if got.FailedAttempts != 3 || !got.IsLocked(time.Now()) {
		t.Fatalf("sayaç/kilit: failed=%d kilitli=%v", got.FailedAttempts, got.IsLocked(time.Now()))
	}
	// While locked even the CORRECT current password is not tried (no oracle) and the password does not change.
	if err := s.ChangeOwnPassword(u.ID, "", mfaPass, cpNewPass); !errors.As(err, &locked) {
		t.Fatalf("kilitliyken parola değiştirilebildi: %v", err)
	}
	got, _ = s.GetUserByID(u.ID)
	if bcrypt.CompareHashAndPassword([]byte(got.PasswordHash), []byte(mfaPass)) != nil {
		t.Fatal("kilitliyken parola değişti")
	}
	// The same lock closes login too.
	if _, err := s.Authenticate(u.Username, mfaPass); !errors.As(err, &locked) {
		t.Fatalf("parola değiştirmede konan kilit girişte de geçerli olmalı: %v", err)
	}
}

func TestChangePasswordHTTPReturns423WhenWrongCurrentPasswordsLockTheAccount(t *testing.T) {
	e := newMFAHTTP(t)
	pol := e.s.Policy()
	pol.LockoutThreshold, pol.LockoutMinutes = 3, 15
	if err := e.s.SavePolicy(pol); err != nil {
		t.Fatal(err)
	}
	newSettledMFAUser(t, e.s, "cp.http", RoleAnalyst)
	tok := e.signIn("cp.http", mfaPass, "")
	body := map[string]string{"current_password": "yanlis", "new_password": cpNewPass}
	for i := 1; i <= 2; i++ {
		if rec, out := e.do(http.MethodPost, "/api/v1/auth/change-password", tok, body); rec.Code != http.StatusBadRequest || out["error"] != "password_change_failed" {
			t.Fatalf("yanlış %d: %d %s", i, rec.Code, rec.Body.String())
		}
	}
	rec, out := e.do(http.MethodPost, "/api/v1/auth/change-password", tok, body)
	if rec.Code != http.StatusLocked || out["error"] != "account_locked" || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("eşikte 423 account_locked + Retry-After bekleniyordu: %d %s", rec.Code, rec.Body.String())
	}
	body["current_password"] = mfaPass
	if rec, _ := e.do(http.MethodPost, "/api/v1/auth/change-password", tok, body); rec.Code != http.StatusLocked {
		t.Fatalf("kilitliyken doğru parola: %d %s", rec.Code, rec.Body.String())
	}
}
