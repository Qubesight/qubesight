// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/testutil"
)

// Password recovery from the server console (control-plane -reset-password) on a real PostgreSQL: the command is a SEPARATE process (NewRecoveryStore), accounts and
// sessions stay in other "copies" (newDBStore); the recovery result must be seen by all of them.

func recoveryAPIKey(t *testing.T, db *sql.DB, u *User) string {
	t.Helper()
	_, prefix, hash, err := NewAPIKey()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO api_keys (user_id, username, name, prefix, hash, expires_at) VALUES ($1,$2,'t',$3,$4,$5)`, u.ID, u.Username, prefix, hash, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	return prefix
}

func TestRecoveryStoreDoesNotWriteAnythingOnAFreshDatabase(t *testing.T) {
	db := testutil.Postgres(t)
	var before int
	_ = db.QueryRow(`SELECT COUNT(*) FROM auth_users`).Scan(&before)
	s, err := NewRecoveryStore(db)
	if err != nil {
		t.Fatal(err)
	}
	// the setup administrator/account manager accounts are not produced even in an empty table; the secrets file is not touched either
	if _, err := s.RecoveryTargetFor("admin"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("hesap yok bekleniyordu: %v", err)
	}
	var after int
	_ = db.QueryRow(`SELECT COUNT(*) FROM auth_users`).Scan(&after)
	if after != before {
		t.Fatalf("kurtarma deposu kullanıcı yazdı: %d -> %d", before, after)
	}
	if _, err := NewRecoveryStore(nil); !errors.Is(err, ErrRecoveryNoDatabase) {
		t.Fatalf("bağlantısız depo reddedilmeli: %v", err)
	}
}

func TestRecoveryResetPasswordEndToEndAcrossReplicas(t *testing.T) {
	old := sessionPersistInterval
	sessionPersistInterval = 0
	t.Cleanup(func() { sessionPersistInterval = old })
	db := testutil.Postgres(t)
	a, nodeB := newDBStore(t, db), newDBStore(t, db) // a: the copy the account was created on, nodeB: the other node in the cluster
	u := newSettledMFAUser(t, a, "rec.mgr", RoleAccessManager)

	// an open session + API key + locked account on the other node
	sess, err := nodeB.AuthenticateMeta(u.Username, mfaPass, mfaMeta0)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := nodeB.ValidateToken(sess.Token); !ok {
		t.Fatal("ön koşul: oturum geçerli")
	}
	prefix := recoveryAPIKey(t, db, u)
	if _, err := db.Exec(`UPDATE auth_users SET failed_attempts = 10, locked_until = NOW() + INTERVAL '1 hour' WHERE id = $1`, u.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := nodeB.AuthenticateMeta(u.Username, mfaPass, mfaMeta0); err == nil {
		t.Fatal("ön koşul: hesap kilitli olmalı")
	}

	cmd, err := NewRecoveryStore(db) // command: separate process, empty cache
	if err != nil {
		t.Fatal(err)
	}
	target, err := cmd.RecoveryTargetFor("REC.MGR") // case-insensitive
	if err != nil || target.ID != u.ID || !target.Locked || target.Role != RoleAccessManager {
		t.Fatalf("hedef: %+v %v", target, err)
	}
	res, err := cmd.RecoveryResetPassword(target.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.TemporaryPassword) < 16 || !res.WasLocked || res.SessionsRevoked != 1 || res.APIKeysRevoked != 1 || res.MFAReset {
		t.Fatalf("sonuç: %+v", res)
	}
	// the temporary password complies with the CURRENT policy (the same generator as the reset in the UI)
	if v := cmd.Policy().Validate(u.Username, res.TemporaryPassword); len(v) != 0 {
		t.Fatalf("üretilen parola politikaya uymuyor: %v", v)
	}

	// the other node: the old password does not work, the temporary password works and changing it is MANDATORY, the old session is dead, the lock is released
	if _, err := nodeB.AuthenticateMeta(u.Username, mfaPass, mfaMeta0); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("eski parola başka düğümde geçti: %v", err)
	}
	if _, ok := nodeB.ValidateToken(sess.Token); ok {
		t.Fatal("başka düğümdeki açık oturum kurtarmadan sonra hâlâ geçerli")
	}
	ns, err := nodeB.AuthenticateMeta(u.Username, res.TemporaryPassword, mfaMeta0)
	if err != nil || !ns.MustChangePassword {
		t.Fatalf("geçici parola ile giriş / zorunlu değişiklik: %+v %v", ns, err)
	}
	var must bool
	var failed int
	var locked sql.NullTime
	var changed sql.NullTime
	if err := db.QueryRow(`SELECT must_change_password, failed_attempts, locked_until, password_changed_at FROM auth_users WHERE id = $1`, u.ID).Scan(&must, &failed, &locked, &changed); err != nil {
		t.Fatal(err)
	}
	if !must || failed != 0 || locked.Valid || !changed.Valid {
		t.Fatalf("hesap satırı: must=%v failed=%d locked=%v changed=%v", must, failed, locked, changed)
	}
	var revokedAt sql.NullTime
	var revokedBy sql.NullString
	if err := db.QueryRow(`SELECT revoked_at, revoked_by FROM api_keys WHERE prefix = $1`, prefix).Scan(&revokedAt, &revokedBy); err != nil || !revokedAt.Valid {
		t.Fatalf("API anahtarı geri alınmadı: %v %v", revokedAt, err)
	}
	// the mandatory change at first sign-in really works: it is changed with a new password and the flag is cleared
	if err := nodeB.ChangeOwnPassword(u.ID, ns.Token, res.TemporaryPassword, "Yeni-Parola-9x!Qw7#"); err != nil {
		t.Fatalf("zorunlu değiştirme: %v", err)
	}

	// a second recovery generates a different password (the password is not fixed)
	res2, err := cmd.RecoveryResetPassword(u.ID, false)
	if err != nil || res2.TemporaryPassword == res.TemporaryPassword {
		t.Fatalf("ikinci sıfırlama: %v", err)
	}
	if res2.WasLocked {
		t.Fatal("kilit zaten açılmıştı")
	}
}

func TestRecoveryResetMFAAlongsidePassword(t *testing.T) {
	clock := useMFAClock(t)
	old := sessionPersistInterval
	sessionPersistInterval = 0
	t.Cleanup(func() { sessionPersistInterval = old })
	db := testutil.Postgres(t)
	a, nodeB := newDBStore(t, db), newDBStore(t, db)
	u := newSettledMFAUser(t, a, "rec.mfa", RoleAdmin)
	enrollMFA(t, a, clock, u)
	if _, err := nodeB.AuthenticateMeta(u.Username, mfaPass, mfaMeta0); err == nil {
		t.Fatal("ön koşul: ikinci adım gerekmeli")
	}
	cmd, _ := NewRecoveryStore(db)
	target, err := cmd.RecoveryTargetFor(u.Username)
	if err != nil || !target.MFA {
		t.Fatalf("hedefte MFA görünmeli: %+v %v", target, err)
	}
	// reset without MFA: the second step REMAINS
	res, err := cmd.RecoveryResetPassword(u.ID, false)
	if err != nil || res.MFAReset {
		t.Fatal(err)
	}
	var req *MFARequiredError
	if _, err := nodeB.AuthenticateMeta(u.Username, res.TemporaryPassword, mfaMeta0); !errors.As(err, &req) {
		t.Fatalf("MFA kayıtlıyken ikinci adım beklenir: %v", err)
	}
	// with MFA: the registration is deleted, the user signs in with the temporary password (without a second step)
	res, err = cmd.RecoveryResetPassword(u.ID, true)
	if err != nil || !res.MFAReset || !res.MFAWasEnrolled {
		t.Fatalf("MFA sıfırlanmalı: %+v %v", res, err)
	}
	if st, _ := nodeB.MFAStatusFor(u.ID); st.Enrolled {
		t.Fatal("MFA kaydı hâlâ var")
	}
	if _, err := nodeB.AuthenticateMeta(u.Username, res.TemporaryPassword, mfaMeta0); err != nil {
		t.Fatalf("MFA sıfırlandıktan sonra giriş: %v", err)
	}
}

func TestRecoveryRefusals(t *testing.T) {
	db := testutil.Postgres(t)
	a := newDBStore(t, db)
	cmd, _ := NewRecoveryStore(db)
	hashOf := func(id string) string {
		var h string
		_ = db.QueryRow(`SELECT password_hash FROM auth_users WHERE id = $1`, id).Scan(&h)
		return h
	}
	for _, src := range []string{"ldap", "oidc"} {
		u := newSettledMFAUser(t, a, "rec."+src, RoleAnalyst)
		if _, err := db.Exec(`UPDATE auth_users SET auth_source = $2 WHERE id = $1`, u.ID, src); err != nil {
			t.Fatal(err)
		}
		before := hashOf(u.ID)
		if _, err := cmd.RecoveryTargetFor(u.Username); !errors.Is(err, ErrRecoveryNotLocal) {
			t.Errorf("%s: ön denetim reddetmeli: %v", src, err)
		}
		// a call that skips the pre-check is refused too (defence in depth)
		if res, err := cmd.RecoveryResetPassword(u.ID, true); res != nil || !errors.Is(err, ErrRecoveryNotLocal) {
			t.Errorf("%s: sıfırlama reddetmeli: %+v %v", src, res, err)
		}
		if hashOf(u.ID) != before {
			t.Errorf("%s: reddedilen hesabın parolası değişti", src)
		}
	}
	d := newSettledMFAUser(t, a, "rec.off", RoleAdmin)
	if _, err := db.Exec(`UPDATE auth_users SET disabled = TRUE WHERE id = $1`, d.ID); err != nil {
		t.Fatal(err)
	}
	before := hashOf(d.ID)
	if _, err := cmd.RecoveryTargetFor(d.Username); !errors.Is(err, ErrAccountDisabled) {
		t.Errorf("devre dışı: %v", err)
	}
	if res, err := cmd.RecoveryResetPassword(d.ID, false); res != nil || !errors.Is(err, ErrAccountDisabled) {
		t.Errorf("devre dışı hesap sıfırlanmamalı: %+v %v", res, err)
	}
	var disabled bool
	_ = db.QueryRow(`SELECT disabled FROM auth_users WHERE id = $1`, d.ID).Scan(&disabled)
	if !disabled || hashOf(d.ID) != before {
		t.Error("kurtarma devre dışı hesabı açmamalı ve parolasına dokunmamalı")
	}
	if _, err := cmd.RecoveryTargetFor("yok.boyle.biri"); !errors.Is(err, ErrNotFound) {
		t.Errorf("olmayan hesap: %v", err)
	}
	if _, err := cmd.RecoveryTargetFor("   "); !errors.Is(err, ErrNotFound) {
		t.Errorf("boş ad: %v", err)
	}
}
