// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"errors"
	"testing"

	"github.com/qubesight/control-plane/internal/testutil"
)

// SEC-02 #0: the control-plane runs in several copies (cluster nodes, old/new copy in a blue/green patch). A disable, password
// reset, role downgrade or permission change made on one copy must not be bypassed by the other copy's stale memory cache: neither at a new login nor in an open session.

func newClusterReplicas(t *testing.T) (a, b *SessionStore) {
	t.Helper()
	db := testutil.Postgres(t)
	return newDBStore(t, db), newDBStore(t, db)
}

func TestStaleReplicaCannotSignInADisabledResetOrDemotedAccount(t *testing.T) {
	a, b := newClusterReplicas(t)
	u := newSettledMFAUser(t, a, "cl.login", RoleAdmin)
	// B takes the account into its cache (logs in once)
	if sess, err := b.AuthenticateMeta(u.Username, mfaPass, mfaMeta0); err != nil || sess.Role != RoleAdmin {
		t.Fatalf("ön koşul: B'de giriş %v", err)
	}

	// disabled on A -> login is rejected on B
	off, on := true, false
	if _, _, err := a.UpdateUser(u.ID, UserUpdate{Disabled: &off}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.AuthenticateMeta(u.Username, mfaPass, mfaMeta0); !errors.Is(err, ErrAccountDisabled) {
		t.Fatalf("A'da devre dışı bırakılan hesap B'de girebildi: %v", err)
	}
	if _, _, err := a.UpdateUser(u.ID, UserUpdate{Disabled: &on}); err != nil {
		t.Fatal(err)
	}

	// role downgrade on A -> a session opened on B has the new role
	auditor := RoleAuditor
	if _, _, err := a.UpdateUser(u.ID, UserUpdate{Role: &auditor}); err != nil {
		t.Fatal(err)
	}
	sess, err := b.AuthenticateMeta(u.Username, mfaPass, mfaMeta0)
	if err != nil {
		t.Fatal(err)
	}
	if sess.Role != RoleAuditor {
		t.Fatalf("A'da düşürülen rol B'de %q olarak açıldı", sess.Role)
	}
	if got, ok := a.ValidateToken(sess.Token); !ok || got.Role != RoleAuditor {
		t.Fatalf("B'de açılan oturum A'da %v %v", got, ok)
	}

	// password reset on A -> the old password does not pass on B
	if _, err := a.ResetPassword(u.ID, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := b.AuthenticateMeta(u.Username, mfaPass, mfaMeta0); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("A'da sıfırlanan eski parola B'de geçti: %v", err)
	}
}

func TestStaleReplicaUpdateDoesNotReEnableAnAccountDisabledElsewhere(t *testing.T) {
	a, b := newClusterReplicas(t)
	u := newSettledMFAUser(t, a, "cl.update", RoleAnalyst)
	if _, ok := b.GetUser(u.Username); !ok { // puts it in the cache
		t.Fatal("ön koşul: B'nin önbelleğinde hesap")
	}
	off := true
	if _, _, err := a.UpdateUser(u.ID, UserUpdate{Disabled: &off}); err != nil {
		t.Fatal(err)
	}
	mail := "yeni@example.org"
	if _, after, err := b.UpdateUser(u.ID, UserUpdate{Email: &mail}); err != nil || !after.Disabled {
		t.Fatalf("B'deki güncelleme bayat kayıttan yapıldı: %+v %v", after, err)
	}
	var disabled bool
	if err := b.getDB().QueryRow(`SELECT disabled FROM auth_users WHERE id = $1`, u.ID).Scan(&disabled); err != nil || !disabled {
		t.Fatalf("A'da devre dışı bırakılan hesap B'deki güncellemeyle yeniden etkinleşti (disabled=%v, %v)", disabled, err)
	}
}

func TestOpenSessionFollowsRoleScopeAndStatusChangedOnAnotherReplica(t *testing.T) {
	a, b := newClusterReplicas(t)
	old := sessionPersistInterval
	sessionPersistInterval = 0
	t.Cleanup(func() { sessionPersistInterval = old })

	u := newSettledMFAUser(t, a, "cl.sess", RoleAdmin)
	perms := []string{"reports:export"}
	if _, _, err := a.UpdateUser(u.ID, UserUpdate{Permissions: &perms}); err != nil {
		t.Fatal(err)
	}
	sess, err := b.AuthenticateMeta(u.Username, mfaPass, mfaMeta0)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := b.ValidateToken(sess.Token); !ok || got.Role != RoleAdmin {
		t.Fatalf("ön koşul: B'de admin oturum %v %v", got, ok)
	}

	// role downgrade + permission removal on A: the open session in B's MEMORY follows too
	auditor, none := RoleAuditor, []string{}
	if _, _, err := a.UpdateUser(u.ID, UserUpdate{Role: &auditor, Permissions: &none}); err != nil {
		t.Fatal(err)
	}
	got, ok := b.ValidateToken(sess.Token)
	if !ok || got.Role != RoleAuditor || len(got.Permissions) != 0 {
		t.Fatalf("B'deki açık oturum A'daki değişikliği izlemedi: %+v %v", got, ok)
	}

	// A copy with no session in memory takes the role/scope from the account's record, not from the session row (even if the row had gone stale some other way)
	db := a.getDB()
	if _, err := db.Exec(`UPDATE auth_sessions SET role = 'admin' WHERE user_id = $1`, u.ID); err != nil {
		t.Fatal(err)
	}
	c := newDBStore(t, db)
	if got, ok := c.ValidateToken(sess.Token); !ok || got.Role != RoleAuditor || len(got.Permissions) != 0 {
		t.Fatalf("yeni kopya bayat oturum satırının rolünü aldı: %+v %v", got, ok)
	}

	// The account is disabled in the database (the session row not yet deleted): B's in-memory session dies too
	if _, err := db.Exec(`UPDATE auth_users SET disabled = TRUE WHERE id = $1`, u.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := b.ValidateToken(sess.Token); ok {
		t.Fatal("devre dışı hesabın açık oturumu B'de yaşıyor")
	}
}
