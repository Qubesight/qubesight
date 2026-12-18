// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/testutil"
)

func TestSessionsPersistLastSeenAndListFromDB(t *testing.T) {
	db := testutil.Postgres(t)
	s := setupTestStore(t)
	if err := s.SetDB(db); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.CreateManagedUser(NewUserSpec{Username: "db.sess", Role: RoleAnalyst, Password: "Tr0ub4dor&3-Kv7x"}); err != nil {
		t.Fatal(err)
	}
	sess, _ := s.AuthenticateMeta("db.sess", "Tr0ub4dor&3-Kv7x", LoginMeta{IP: "10.7.7.7", UserAgent: "Agent/9"})
	// Wind persistedSeen back -> at the next verification the last seen is written to the database.
	s.mu.Lock()
	sess.persistedSeen = time.Now().Add(-5 * time.Minute)
	s.mu.Unlock()
	if _, ok := s.ValidateToken(sess.Token); !ok {
		t.Fatal("oturum geçerli olmalı")
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		var seen time.Time
		if err := db.QueryRow(`SELECT last_seen FROM auth_sessions WHERE token_hash = $1`, sess.ID).Scan(&seen); err == nil && time.Since(seen) < 30*time.Second {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("last_seen veritabanına yazılmadı")
		}
		time.Sleep(100 * time.Millisecond)
	}
	// In another process (a new store) the session list and closing work from the database.
	s2 := setupTestStore(t)
	if err := s2.SetDB(db); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, si := range s2.ListSessions() {
		if si.ID == sess.ID && si.IP == "10.7.7.7" && si.UserAgent == "Agent/9" {
			found = true
		}
	}
	if !found {
		t.Fatal("oturum başka süreçten listelenmeli")
	}
	if user, err := s2.RevokeSessionByID(sess.ID); err != nil || user != "db.sess" {
		t.Fatalf("veritabanından kapatma: %v %s", err, user)
	}
	if _, ok := s2.ValidateToken(sess.Token); ok {
		t.Fatal("kapatılan oturum geçersiz olmalı")
	}
}

// On first installation (empty user table) the account manager (access manager) account is also created; if the administrator deleted it, it does not come back.
func TestBootstrapAccessManagerOnFreshInstallOnly(t *testing.T) {
	secrets := t.TempDir()
	t.Setenv("SECRETS_DIR", secrets)
	t.Setenv("BOOTSTRAP_ADMIN_USER", "admin")
	t.Setenv("BOOTSTRAP_ADMIN_PASSWORD", "SecretAdminPass123!")

	t.Run("fresh database creates accessmgr with a generated one-time password", func(t *testing.T) {
		t.Setenv("BOOTSTRAP_ACCESS_MANAGER_USER", "accessmgr")
		db := testutil.Postgres(t)
		s1, err := NewSessionStore()
		if err != nil {
			t.Fatal(err)
		}
		if err := s1.SetDB(db); err != nil {
			t.Fatal(err)
		}
		am, ok := s1.GetUser("accessmgr")
		if !ok || am.Role != RoleAccessManager || !am.MustChangePassword || am.CreatedBy != "bootstrap" || am.AuthSource != "local" {
			t.Fatalf("accessmgr hesabı: %+v", am)
		}
		raw, err := os.ReadFile(filepath.Join(secrets, "accessmgr_password"))
		if err != nil || len(strings.TrimSpace(string(raw))) < 32 {
			t.Fatalf("parola dosyası: %v", err)
		}
		if fi, _ := os.Stat(filepath.Join(secrets, "accessmgr_password")); fi.Mode().Perm() != 0o600 {
			t.Fatalf("parola dosyası 0600 olmalı: %v", fi.Mode().Perm())
		}
		sess, err := s1.Authenticate("accessmgr", strings.TrimSpace(string(raw)))
		if err != nil || sess.Role != RoleAccessManager || !sess.MustChangePassword {
			t.Fatalf("üretilen parolayla ilk giriş parola değişikliği istemeli: %+v %v", sess, err)
		}
		// Persistent: after a restart the same account comes with the same flags.
		s2, err := NewSessionStore()
		if err != nil {
			t.Fatal(err)
		}
		if err := s2.SetDB(db); err != nil {
			t.Fatal(err)
		}
		am2, ok := s2.GetUser("accessmgr")
		if !ok || am2.ID != am.ID || am2.Role != RoleAccessManager || am2.CreatedBy != "bootstrap" || !am2.MustChangePassword {
			t.Fatalf("yeniden başlatma sonrası: %+v", am2)
		}
		// If the administrator deletes the account it does not come back at the next start (created only in an empty table).
		if _, err := s2.DeleteUser(am2.ID); err != nil {
			t.Fatal(err)
		}
		s3, err := NewSessionStore()
		if err != nil {
			t.Fatal(err)
		}
		if err := s3.SetDB(db); err != nil {
			t.Fatal(err)
		}
		if _, ok := s3.GetUser("accessmgr"); ok {
			t.Fatal("silinen accessmgr yeniden başlatmada geri gelmemeli")
		}
	})

	for name, env := range map[string]string{"unset": "", "none": "none"} {
		t.Run("disabled when "+name, func(t *testing.T) {
			t.Setenv("BOOTSTRAP_ACCESS_MANAGER_USER", env)
			db := testutil.Postgres(t)
			s, err := NewSessionStore()
			if err != nil {
				t.Fatal(err)
			}
			if err := s.SetDB(db); err != nil {
				t.Fatal(err)
			}
			if _, ok := s.GetUser("accessmgr"); ok {
				t.Fatal("kapalıyken hesap yöneticisi açılmamalı")
			}
		})
	}

	t.Run("a name that already exists is never overwritten", func(t *testing.T) {
		t.Setenv("BOOTSTRAP_ACCESS_MANAGER_USER", "admin")
		db := testutil.Postgres(t)
		s, err := NewSessionStore()
		if err != nil {
			t.Fatal(err)
		}
		if err := s.SetDB(db); err != nil {
			t.Fatal(err)
		}
		if u, _ := s.GetUser("admin"); u.Role != RoleAdmin {
			t.Fatalf("mevcut yönetici hesabı ezilmemeli: %+v", u)
		}
	})
}

// SEC-02 R2: the setup administrator ("admin") is written only in an EMPTY user table. If the administrators named by the organisation were created and "admin" deleted, the next
// start (patch twin, restart, cluster node) must not bring it back with the setup password, with the admin role and without a mandatory password change.
func TestBootstrapAdminIsNotRecreatedAfterDeletion(t *testing.T) {
	t.Setenv("SECRETS_DIR", t.TempDir())
	t.Setenv("BOOTSTRAP_ACCESS_MANAGER_USER", "none")
	t.Setenv("BOOTSTRAP_ADMIN_USER", "admin")
	const installPass = "SecretAdminPass123!"
	t.Setenv("BOOTSTRAP_ADMIN_PASSWORD", installPass)
	db := testutil.Postgres(t)
	start := func() *SessionStore {
		t.Helper()
		s, err := NewSessionStore()
		if err != nil {
			t.Fatal(err)
		}
		if err := s.SetDB(db); err != nil {
			t.Fatal(err)
		}
		return s
	}

	// First installation: the setup administrator is created in an empty table and logs in with the setup password (a fresh installation is not locked).
	s1 := start()
	adm, ok := s1.GetUser("admin")
	if !ok || adm.Role != RoleAdmin {
		t.Fatalf("ilk kurulumda admin açılmalı: %+v", adm)
	}
	if sess, err := s1.Authenticate("admin", installPass); err != nil || sess.Role != RoleAdmin {
		t.Fatalf("ilk kurulumda kurulum parolasıyla giriş: %+v %v", sess, err)
	}
	// A restart keeps the existing row (the same identity).
	s2 := start()
	if again, ok := s2.GetUser("admin"); !ok || again.ID != adm.ID {
		t.Fatalf("yeniden başlatmada mevcut admin korunmalı: %+v", again)
	}

	// The named administrator is created, "admin" is deleted.
	if _, _, err := s2.CreateManagedUser(NewUserSpec{Username: "alice", Role: RoleAdmin, Password: "Tr0ub4dor&3-Kv7x", CreatedBy: "test"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s2.DeleteUser(adm.ID); err != nil {
		t.Fatal(err)
	}

	for i := 1; i <= 2; i++ {
		s := start()
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM auth_users WHERE LOWER(username) = 'admin'`).Scan(&n); err != nil || n != 0 {
			t.Fatalf("başlatma %d: silinen admin veritabanına geri yazıldı (%d satır) %v", i, n, err)
		}
		if u, ok := s.GetUser("admin"); ok {
			t.Fatalf("başlatma %d: silinen admin bellekte kaldı: %+v", i, u)
		}
		if _, err := s.Authenticate("admin", installPass); !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("başlatma %d: silinen admin kurulum parolasıyla girebildi: %v", i, err)
		}
		if _, err := s.Authenticate("alice", "Tr0ub4dor&3-Kv7x"); err != nil {
			t.Fatalf("başlatma %d: adlı yönetici girebilmeli: %v", i, err)
		}
	}
}
