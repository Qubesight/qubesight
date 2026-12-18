// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"
)

// On a clean install the restore drill always failed with "permission denied for database": the drill created a new schema every time,
// and the least-privileged runtime account (qubesight_app) has no CREATE permission on the database. Migration 025 creates the permanent qs_drill schema (owned by the runtime
// account); the drill tables are created and dropped there. This test runs the drill with a real role that does NOT have schema creation permission.
func TestRestoreDrillSucceedsWithTheLeastPrivilegedRuntimeRole(t *testing.T) {
	e := newBackupEnv(t)
	ctx := context.Background()
	if _, err := e.s.RunPostgres(ctx, "manual", "tester"); err != nil { // the administrator connection takes the backup
		t.Fatal(err)
	}
	var dbName string
	if err := e.pg.QueryRow(`SELECT current_database()`).Scan(&dbName); err != nil {
		t.Fatal(err)
	}
	role := fmt.Sprintf("qs_drill_app_%d", time.Now().UnixNano()%1_000_000)
	pass := "pw" + role
	t.Cleanup(func() {
		_, _ = e.pg.Exec(`DROP OWNED BY ` + role + ` CASCADE`)
		_, _ = e.pg.Exec(`ALTER SCHEMA qs_drill OWNER TO CURRENT_USER`)
		_, _ = e.pg.Exec(`DROP ROLE IF EXISTS ` + role)
	})
	for _, q := range []string{
		fmt.Sprintf(`CREATE ROLE %s LOGIN PASSWORD '%s' NOSUPERUSER NOCREATEDB NOCREATEROLE`, role, pass),
		fmt.Sprintf(`REVOKE CREATE ON DATABASE %s FROM PUBLIC`, dbName),
		fmt.Sprintf(`GRANT CONNECT ON DATABASE %s TO %s`, dbName, role),
		fmt.Sprintf(`GRANT USAGE ON SCHEMA public TO %s`, role),
		fmt.Sprintf(`GRANT SELECT ON ALL TABLES IN SCHEMA public TO %s`, role),
		fmt.Sprintf(`GRANT INSERT ON dr_drills, audit_events TO %s`, role),
		fmt.Sprintf(`GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA public TO %s`, role),
		// what migration 025 does in production: the owner of the permanent drill schema is the runtime account
		fmt.Sprintf(`ALTER SCHEMA qs_drill OWNER TO %s`, role),
	} {
		if _, err := e.pg.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	u, err := url.Parse(os.Getenv("QUBESIGHT_TEST_POSTGRES_ADMIN_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	u.Path, u.User = "/"+dbName, url.UserPassword(role, pass)
	app, err := sql.Open("postgres", u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	var canCreate bool
	if err := app.QueryRow(`SELECT has_database_privilege(current_user, current_database(), 'CREATE')`).Scan(&canCreate); err != nil || canCreate {
		t.Fatalf("test ön koşulu: rol şema oluşturamamalı (%v %v)", canCreate, err)
	}

	e.a.GM.SetDB(app) // the drill now runs with the least-privileged role
	dr, err := e.s.RunRestoreDrill(ctx, 0, "system")
	if err != nil || !dr.OK || dr.Rows < 25 {
		t.Fatalf("en az yetkili rolle prova geçmeli: %+v %v", dr, err)
	}
	var left int
	if err := app.QueryRow(`SELECT count(*) FROM information_schema.tables WHERE table_schema = 'qs_drill'`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("prova tabloları silinmeli: %d %v", left, err)
	}
	var schemas int
	if err := app.QueryRow(`SELECT count(*) FROM information_schema.schemata WHERE schema_name LIKE 'qs_drill_%'`).Scan(&schemas); err != nil || schemas != 0 {
		t.Fatalf("geçici şema oluşturulmamalı: %d", schemas)
	}
	// The leftover of a drill left half done does not block the next drill.
	if _, err := app.Exec(`CREATE TABLE qs_drill.audit_events (x int)`); err != nil {
		t.Fatal(err)
	}
	if dr, err := e.s.RunRestoreDrill(ctx, 0, "system"); err != nil || !dr.OK {
		t.Fatalf("artık tablo temizlenip prova geçmeli: %+v %v", dr, err)
	}
}
