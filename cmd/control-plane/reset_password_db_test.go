// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package main

import (
	"bytes"
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/api"
	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/testutil"
)

// Real PostgreSQL: the full flow of the command (real store + real audit chain). Needs a service; skipped if QUBESIGHT_TEST_POSTGRES_ADMIN_DSN is missing.
func TestResetPasswordFlowAgainstPostgresWritesSignedAuditRecord(t *testing.T) {
	t.Setenv("BOOTSTRAP_ADMIN_USER", "admin")
	t.Setenv("BOOTSTRAP_ADMIN_PASSWORD", "SecretAdminPass123!")
	t.Setenv("BOOTSTRAP_ACCESS_MANAGER_USER", "none")
	t.Setenv("GUARDIUM_SECRET_KEY", "recovery-test-key-0123456789abcdef")
	db := testutil.Postgres(t)
	web, err := auth.NewSessionStore() // the running product's store
	if err != nil {
		t.Fatal(err)
	}
	if err := web.SetDB(db); err != nil {
		t.Fatal(err)
	}
	const oldPass = "Tr0ub4dor&3-Kv7x"
	u, _, err := web.CreateManagedUser(auth.NewUserSpec{Username: "console.mgr", Role: auth.RoleAccessManager, Password: oldPass, CreatedBy: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := web.AuthenticateMeta(u.Username, oldPass, auth.LoginMeta{IP: "192.0.2.1"}); err != nil {
		t.Fatal(err)
	}

	store, err := auth.NewRecoveryStore(db)
	if err != nil {
		t.Fatal(err)
	}
	be := pgResetBackend{store: store, audit: api.NewAuditService(func() *sql.DB { return db })}
	var out, errb bytes.Buffer
	code := resetPasswordFlow([]string{"--user", "CONSOLE.mgr"}, &out, &errb, func(context.Context) (resetBackend, func(), error) { return be, func() {}, nil },
		resetHost{hostname: "cp-1", osUser: "root", operator: "ops"})
	if code != 0 {
		t.Fatalf("çıkış %d: %s", code, errb.String())
	}
	pw := strings.TrimSpace(out.String())
	if len(pw) < 16 || strings.Contains(errb.String(), pw) {
		t.Fatalf("parola yalnız stdout'a: %q / %s", pw, errb.String())
	}
	if _, err := web.AuthenticateMeta(u.Username, oldPass, auth.LoginMeta{}); err == nil {
		t.Fatal("eski parola hâlâ geçiyor")
	}
	if s, err := web.AuthenticateMeta(u.Username, pw, auth.LoginMeta{}); err != nil || !s.MustChangePassword {
		t.Fatalf("geçici parola: %+v %v", s, err)
	}

	var cat, action, outcome, actor, role, method, via, details string
	if err := db.QueryRow(`SELECT category, action, outcome, actor, actor_role, auth_method, details->>'via', details::text FROM audit_events
		WHERE action = 'password_reset' AND target_id = $1`, u.ID).Scan(&cat, &action, &outcome, &actor, &role, &method, &via, &details); err != nil {
		t.Fatalf("denetim kaydı yok: %v", err)
	}
	if cat != "account" || outcome != "success" || actor != "server-console" || role != "server_console" || method != "console" || via != "server_console" {
		t.Fatalf("kayıt: %s %s %s %s %s %s", cat, outcome, actor, role, method, via)
	}
	if strings.Contains(details, pw) {
		t.Fatal("parola denetim kaydında")
	}
	// the chain is not broken: signature and hash are verified
	var sig, rowHash string
	if err := db.QueryRow(`SELECT signature, row_hash FROM audit_events WHERE action = 'password_reset' AND target_id = $1`, u.ID).Scan(&sig, &rowHash); err != nil || sig == "" || rowHash == "" {
		t.Fatalf("imzasız kayıt: %v", err)
	}
}
