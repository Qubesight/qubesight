// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package testutil

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"net/url"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	postgresmigrations "github.com/qubesight/control-plane/migrations/postgres"

	"github.com/google/uuid"
	_ "github.com/lib/pq"
)

// Postgres opens a single-use database and applies all the embedded migrations.
// The test is skipped if QUBESIGHT_TEST_POSTGRES_ADMIN_DSN (a DSN with CREATE DATABASE privilege) is absent; when QUBESIGHT_REQUIRE_WORM_TESTS=1 it is not skipped, it FAILS (a skipped test counts as "did not run").
//
// For speed the migrations are applied once to a template database (qs_tpl_<migration digest>);
// every test takes a clean copy in milliseconds with CREATE DATABASE ... TEMPLATE. If the migration
// files change the digest changes too and a new template is produced (the old templates are deleted).
// The returned connection is in the database owner (admin) role.
func Postgres(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("QUBESIGHT_TEST_POSTGRES_ADMIN_DSN")
	if dsn == "" {
		if os.Getenv("QUBESIGHT_REQUIRE_WORM_TESTS") == "1" {
			t.Fatal("QUBESIGHT_REQUIRE_WORM_TESTS=1 but QUBESIGHT_TEST_POSTGRES_ADMIN_DSN is not set: the test did NOT run")
		}
		t.Skip("QUBESIGHT_TEST_POSTGRES_ADMIN_DSN tanımlı değil; PostgreSQL entegrasyon testi atlandı")
	}
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal("test PostgreSQL açılamadı:", err)
	}
	t.Cleanup(func() { admin.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if err := admin.PingContext(ctx); err != nil {
		t.Fatal("test PostgreSQL erişilemiyor:", err)
	}
	files, digest := migrationFiles(t)
	tpl := "qs_tpl_" + digest
	ensureTemplate(t, ctx, admin, dsn, tpl, files)

	name := "qs_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	if _, err := admin.ExecContext(ctx, "CREATE DATABASE "+name+" TEMPLATE "+tpl); err != nil {
		t.Fatal("test veritabanı oluşturulamadı:", err)
	}
	db, err := sql.Open("postgres", withDB(t, dsn, name))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(10)
	t.Cleanup(func() {
		db.Close()
		c2, cancel2 := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel2()
		_, _ = admin.ExecContext(c2, "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = '"+name+"' AND pid <> pg_backend_pid()")
		if _, err := admin.ExecContext(c2, "DROP DATABASE IF EXISTS "+name); err != nil {
			t.Error("test veritabanı silinemedi:", err)
		}
	})
	return db
}

func withDB(t *testing.T, dsn, name string) string {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	return u.String()
}

type migFile struct {
	name string
	sql  string
}

func migrationFiles(t *testing.T) ([]migFile, string) {
	t.Helper()
	entries, err := postgresmigrations.MigrationFS.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		n := e.Name()
		if strings.HasSuffix(n, ".sql") && !strings.HasSuffix(n, ".down.sql") {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	h := sha256.New()
	var out []migFile
	for _, n := range names {
		raw, err := postgresmigrations.MigrationFS.ReadFile(n)
		if err != nil {
			t.Fatal(err)
		}
		h.Write([]byte(n))
		h.Write(raw)
		out = append(out, migFile{n, string(raw)})
	}
	return out, hex.EncodeToString(h.Sum(nil))[:12]
}

func ensureTemplate(t *testing.T, ctx context.Context, admin *sql.DB, dsn, tpl string, files []migFile) {
	t.Helper()
	var ready string
	err := admin.QueryRowContext(ctx, `SELECT coalesce(shobj_description(oid, 'pg_database'), '') FROM pg_database WHERE datname = $1`, tpl).Scan(&ready)
	if err == nil && ready == "ready" {
		return
	}
	if err == nil {
		// half-finished template: rebuild
		_, _ = admin.ExecContext(ctx, "DROP DATABASE IF EXISTS "+tpl)
	}
	// Clean up the old templates.
	if rows, qerr := admin.QueryContext(ctx, `SELECT datname FROM pg_database WHERE datname LIKE 'qs_tpl_%' AND datname <> $1`, tpl); qerr == nil {
		var old []string
		for rows.Next() {
			var n string
			if rows.Scan(&n) == nil {
				old = append(old, n)
			}
		}
		rows.Close()
		for _, n := range old {
			_, _ = admin.ExecContext(ctx, "DROP DATABASE IF EXISTS "+n)
		}
	}
	if _, err := admin.ExecContext(ctx, "CREATE DATABASE "+tpl); err != nil {
		// Another test process may be creating it at the same time: wait for it to be ready.
		for i := 0; i < 60; i++ {
			time.Sleep(2 * time.Second)
			if admin.QueryRowContext(ctx, `SELECT coalesce(shobj_description(oid, 'pg_database'), '') FROM pg_database WHERE datname = $1`, tpl).Scan(&ready) == nil && ready == "ready" {
				return
			}
		}
		t.Fatal("şablon veritabanı oluşturulamadı:", err)
	}
	tdb, err := sql.Open("postgres", withDB(t, dsn, tpl))
	if err != nil {
		t.Fatal(err)
	}
	defer tdb.Close()
	for _, f := range files {
		if _, err := tdb.ExecContext(ctx, f.sql); err != nil {
			t.Fatalf("migration %s uygulanamadı: %v", f.name, err)
		}
	}
	tdb.Close()
	_, _ = admin.ExecContext(ctx, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = '`+tpl+`' AND pid <> pg_backend_pid()`)
	if _, err := admin.ExecContext(ctx, "COMMENT ON DATABASE "+tpl+" IS 'ready'"); err != nil {
		t.Fatal(err)
	}
}
