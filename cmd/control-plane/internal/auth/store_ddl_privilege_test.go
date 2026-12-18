// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/qubesight/control-plane/internal/testutil"
)

// 2.0.138 EC2 P10: with the least privileged runtime role, auth DDL is not attempted at startup (the PostgreSQL log got "permission denied
// for schema public" at every startup); the old behavior continues for a table-owner role. Skipped if QUBESIGHT_TEST_POSTGRES_ADMIN_DSN is absent.
func TestAuthDDLSkippedForLeastPrivilegeRole(t *testing.T) {
	owner := testutil.Postgres(t)
	if !authDDLAllowed(owner) {
		t.Fatal("tablo sahibi (veritabanı sahibi) rol DDL yapabilmeli")
	}
	var dbName string
	if err := owner.QueryRow(`SELECT current_database()`).Scan(&dbName); err != nil {
		t.Fatal(err)
	}
	role := "qs_lp_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	pass := strings.ReplaceAll(uuid.NewString(), "-", "")
	for _, q := range []string{
		fmt.Sprintf(`CREATE ROLE %s LOGIN PASSWORD '%s'`, role, pass),
		fmt.Sprintf(`GRANT CONNECT ON DATABASE %s TO %s`, dbName, role),
		`REVOKE CREATE ON SCHEMA public FROM PUBLIC`,
		fmt.Sprintf(`GRANT USAGE ON SCHEMA public TO %s`, role),
		fmt.Sprintf(`GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO %s`, role),
	} {
		if _, err := owner.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	t.Cleanup(func() {
		_, _ = owner.Exec(`DROP OWNED BY ` + role)
		_, _ = owner.Exec(`DROP ROLE IF EXISTS ` + role)
	})
	u, err := url.Parse(os.Getenv("QUBESIGHT_TEST_POSTGRES_ADMIN_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(role, pass)
	u.Path = "/" + dbName
	lp, err := sql.Open("postgres", u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { lp.Close() })
	if authDDLAllowed(lp) {
		t.Fatal("şemada CREATE yetkisi olmayan rol için DDL denenmemeli")
	}
	// Startup must succeed even though DDL is not attempted (the tables come with migrations).
	store, err := NewSessionStore()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetDB(lp); err != nil {
		t.Fatalf("en az yetkili rolle açılış: %v", err)
	}
	// If the tables are missing, startup stops with a clear error (no DDL privilege, migrations have not run).
	if _, err := owner.Exec(`DROP TABLE auth_users CASCADE`); err != nil {
		t.Fatal(err)
	}
	store2, _ := NewSessionStore()
	if err := store2.SetDB(lp); err == nil || !strings.Contains(err.Error(), "run the migrations") {
		t.Fatalf("tablo yokken açık hata beklenirdi: %v", err)
	}
}
