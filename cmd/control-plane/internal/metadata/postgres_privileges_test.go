// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package metadata

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

// TestPostgres_Init_LeastPrivilegedRoleOnCurrentSchema verifies the most critical order of a clean install:
// the control-plane prepares the schema with the admin role, while the worker calls Init with only the DML-privileged qubesight_app role.
// On a role without CREATE on the PostgreSQL public schema, "CREATE TABLE IF NOT EXISTS" gives "permission denied" even if the
// table exists; since Init runs no DDL when the schema is current the worker can start, and if a migration is pending it still fails (with a privilege error) -- there is no silent success.
func TestPostgres_Init_LeastPrivilegedRoleOnCurrentSchema(t *testing.T) {
	adminDSN := os.Getenv("QUBESIGHT_TEST_POSTGRES_ADMIN_DSN")
	if adminDSN == "" {
		adminDSN = os.Getenv("POSTGRES_METADATA_DSN")
	}
	if adminDSN == "" {
		t.Skip("QUBESIGHT_TEST_POSTGRES_ADMIN_DSN (veya POSTGRES_METADATA_DSN) yok")
	}
	base, err := url.Parse(adminDSN)
	if err != nil {
		t.Fatalf("yönetici DSN çözümlenemedi: %v", err)
	}

	suffix := fmt.Sprintf("%d", time.Now().UnixNano()%1000000)
	dbName := "qs_priv_test_" + suffix
	roleName := "qs_priv_app_" + suffix
	rolePass := "pw" + suffix + "x"

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	control, err := sql.Open("postgres", adminDSN)
	if err != nil {
		t.Fatalf("yönetici bağlantısı açılamadı: %v", err)
	}
	defer control.Close()
	if _, err := control.ExecContext(ctx, fmt.Sprintf("CREATE DATABASE %s", dbName)); err != nil {
		t.Skipf("tek kullanımlık veritabanı oluşturulamadı: %v", err)
	}
	defer func() {
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer dropCancel()
		_, _ = control.ExecContext(dropCtx, fmt.Sprintf("DROP DATABASE IF EXISTS %s WITH (FORCE)", dbName))
		_, _ = control.ExecContext(dropCtx, fmt.Sprintf("DROP ROLE IF EXISTS %s", roleName))
	}()
	if _, err := control.ExecContext(ctx, fmt.Sprintf("CREATE ROLE %s LOGIN PASSWORD '%s' NOSUPERUSER NOCREATEDB NOCREATEROLE", roleName, rolePass)); err != nil {
		t.Skipf("tek kullanımlık rol oluşturulamadı: %v", err)
	}

	withDB := func(user, password string) string {
		u := *base
		u.Path = "/" + dbName
		if user != "" {
			u.User = url.UserPassword(user, password)
		}
		return u.String()
	}

	// Admin role: prepares the schema and gives the runtime role only DML privileges (no CREATE on public).
	adminRepo, err := NewPostgresRepositoryFromDSN(withDB("", ""))
	if err != nil {
		t.Fatalf("yönetici repository açılamadı: %v", err)
	}
	defer adminRepo.Close()
	if _, err := adminRepo.DB().ExecContext(ctx, "REVOKE CREATE ON SCHEMA public FROM PUBLIC"); err != nil {
		t.Fatalf("public şemasında CREATE kaldırılamadı: %v", err)
	}
	var adminUser string
	if err := adminRepo.DB().QueryRowContext(ctx, "SELECT current_user").Scan(&adminUser); err != nil {
		t.Fatalf("yönetici rolü okunamadı: %v", err)
	}
	for _, stmt := range []string{
		fmt.Sprintf("GRANT CONNECT ON DATABASE %s TO %s", dbName, roleName),
		fmt.Sprintf("GRANT USAGE ON SCHEMA public TO %s", roleName),
		fmt.Sprintf("ALTER DEFAULT PRIVILEGES FOR ROLE %s IN SCHEMA public GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO %s", adminUser, roleName),
		fmt.Sprintf("ALTER DEFAULT PRIVILEGES FOR ROLE %s IN SCHEMA public GRANT USAGE, SELECT, UPDATE ON SEQUENCES TO %s", adminUser, roleName),
	} {
		if _, err := adminRepo.DB().ExecContext(ctx, stmt); err != nil {
			t.Fatalf("yetki hazırlığı başarısız (%s): %v", stmt, err)
		}
	}
	if err := adminRepo.Init(ctx); err != nil {
		t.Fatalf("yönetici Init başarısız: %v", err)
	}

	appRepo, err := NewPostgresRepositoryFromDSN(withDB(roleName, rolePass))
	if err != nil {
		t.Fatalf("çalışma rolü repository açılamadı: %v", err)
	}
	defer appRepo.Close()

	// 1. Schema current: a role without DDL privileges must get through Init.
	if err := appRepo.Init(ctx); err != nil {
		t.Fatalf("şema güncelken DDL yetkisiz rolün Init'i başarısız oldu (worker açılamaz): %v", err)
	}

	// 2. Pending migration: the current-schema check must not hide it.
	last := migrations[len(migrations)-1].Version
	if _, err := adminRepo.DB().ExecContext(ctx, "DELETE FROM schema_migrations WHERE version = $1", last); err != nil {
		t.Fatalf("geçiş kaydı silinemedi: %v", err)
	}
	if err := appRepo.Init(ctx); err == nil {
		t.Fatalf("bekleyen geçiş varken DDL yetkisiz rolün Init'i sessizce başarılı oldu")
	} else if !strings.Contains(strings.ToLower(err.Error()), "permission denied") {
		t.Fatalf("beklenen hata 'permission denied', alınan: %v", err)
	}

	// 3. The admin role completes the missing migration; then the runtime role passes again.
	if err := adminRepo.Init(ctx); err != nil {
		t.Fatalf("yönetici Init eksik geçişi tamamlayamadı: %v", err)
	}
	if err := appRepo.Init(ctx); err != nil {
		t.Fatalf("geçiş tamamlandıktan sonra çalışma rolü Init'i başarısız: %v", err)
	}
}
