// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"testing"

	"github.com/qubesight/control-plane/internal/testutil"
)

// Marketplace first start (Azure 2.0.96 E2E finding): with BOOTSTRAP_ADMIN_MUST_CHANGE the setup administrator is created as "must change the password at first login"
// before the control-plane accepts requests - even the FIRST session opened with the initial password asks for a change; the hint is written at the same time.
// The flag is set only at the first installation: restarting after the customer has changed their password does not force it again.
func TestBootstrapAdminMustChangeOnFirstStart(t *testing.T) {
	t.Setenv("SECRETS_DIR", t.TempDir())
	t.Setenv("BOOTSTRAP_ACCESS_MANAGER_USER", "none")
	t.Setenv("BOOTSTRAP_ADMIN_USER", "admin")
	const installPass = "Qs-1a2b3c4d5e6f-ABCDEF123456"
	t.Setenv("BOOTSTRAP_ADMIN_PASSWORD", installPass)

	t.Run("flag and hint are set before the first login", func(t *testing.T) {
		t.Setenv("BOOTSTRAP_ADMIN_MUST_CHANGE", "true")
		t.Setenv("BOOTSTRAP_ADMIN_CREDENTIALS_IN", "azure-key-vault")
		db := testutil.Postgres(t)
		s, err := NewSessionStore()
		if err != nil {
			t.Fatal(err)
		}
		if err := s.SetDB(db); err != nil {
			t.Fatal(err)
		}
		var must bool
		if err := db.QueryRow(`SELECT must_change_password FROM auth_users WHERE username = 'admin'`).Scan(&must); err != nil || !must {
			t.Fatalf("admin satırı bayraklı yazılmalı: %v %v", must, err)
		}
		sess, err := s.Authenticate("admin", installPass)
		if err != nil || !sess.MustChangePassword {
			t.Fatalf("ilk parolayla ilk oturum parola değişikliği istemeli: %+v %v", sess, err)
		}
		if h := queryFirstLoginHint(db); h.Hint != "azure-key-vault" {
			t.Fatalf("giriş sayfası ipucu: %q", h.Hint)
		}
		// The customer changes their password; a restart (the same environment variables) does not bring the requirement back.
		if err := s.ChangeOwnPassword(sess.UserID, sess.Token, installPass, "Kv7x-Maviler-bardak-9!"); err != nil {
			t.Fatal(err)
		}
		s2, err := NewSessionStore()
		if err != nil {
			t.Fatal(err)
		}
		if err := s2.SetDB(db); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRow(`SELECT must_change_password FROM auth_users WHERE username = 'admin'`).Scan(&must); err != nil || must {
			t.Fatalf("değiştirilmiş parola yeniden başlatmada zorlanmamalı: %v %v", must, err)
		}
		if sess2, err := s2.Authenticate("admin", "Kv7x-Maviler-bardak-9!"); err != nil || sess2.MustChangePassword {
			t.Fatalf("yeni parolayla giriş serbest olmalı: %+v %v", sess2, err)
		}
	})

	t.Run("without the env the old behaviour stays (install.sh / wizard)", func(t *testing.T) {
		t.Setenv("BOOTSTRAP_ADMIN_MUST_CHANGE", "")
		db := testutil.Postgres(t)
		s, err := NewSessionStore()
		if err != nil {
			t.Fatal(err)
		}
		if err := s.SetDB(db); err != nil {
			t.Fatal(err)
		}
		if sess, err := s.Authenticate("admin", installPass); err != nil || sess.MustChangePassword {
			t.Fatalf("bayraksız kurulum değişmemeli: %+v %v", sess, err)
		}
	})

	t.Run("invalid hint fails closed", func(t *testing.T) {
		t.Setenv("BOOTSTRAP_ADMIN_MUST_CHANGE", "true")
		t.Setenv("BOOTSTRAP_ADMIN_CREDENTIALS_IN", "s3-bucket")
		db := testutil.Postgres(t)
		s, err := NewSessionStore()
		if err != nil {
			t.Fatal(err)
		}
		if err := s.SetDB(db); err == nil {
			t.Fatal("geçersiz ipucu yeri açılışı durdurmalı")
		}
	})
}
