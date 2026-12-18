// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func clearMetadataEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"POSTGRES_METADATA_DSN", "POSTGRES_HOST", "POSTGRES_PORT", "POSTGRES_DB", "POSTGRES_USER",
		"POSTGRES_PASSWORD", "POSTGRES_PASSWORD_FILE", "POSTGRES_ADMIN_USER", "POSTGRES_ADMIN_PASSWORD_FILE",
		"POSTGRES_RUNTIME_USER", "POSTGRES_RUNTIME_PASSWORD_FILE", "POSTGRES_SSLMODE",
	} {
		t.Setenv(key, "")
	}
}

// At startup the worker must use only the working role (qubesight_app), the password must stay in the secret file rather than in an environment variable,
// and the admin password must not leak into the DSN.
func TestMetadataRuntimeDSNFromEnv_ComposeSecretFiles(t *testing.T) {
	clearMetadataEnv(t)
	dir := t.TempDir()
	adminFile := filepath.Join(dir, "metadata_db_password")
	appFile := filepath.Join(dir, "metadata_db_app_password")
	if err := os.WriteFile(adminFile, []byte("admin-secret-value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(appFile, []byte("app/secret+1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("POSTGRES_HOST", "metadata-db")
	t.Setenv("POSTGRES_PORT", "5432")
	t.Setenv("POSTGRES_DB", "qubesight_metadata")
	t.Setenv("POSTGRES_USER", "qubesight_admin")
	t.Setenv("POSTGRES_PASSWORD_FILE", adminFile)
	t.Setenv("POSTGRES_RUNTIME_USER", "qubesight_app")
	t.Setenv("POSTGRES_RUNTIME_PASSWORD_FILE", appFile)

	dsn := MetadataRuntimeDSNFromEnv()
	if dsn == "" {
		t.Fatal("beklenen DSN üretilemedi")
	}
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("DSN çözümlenemedi: %v", err)
	}
	if parsed.User.Username() != "qubesight_app" {
		t.Fatalf("worker çalışma rolüyle bağlanmalı, kullanıcı: %q", parsed.User.Username())
	}
	if password, _ := parsed.User.Password(); password != "app/secret+1" {
		t.Fatalf("çalışma rolü parolası secret dosyasından okunmalı (özel karakterler kaçışlı), alınan: %q", password)
	}
	if parsed.Host != "metadata-db:5432" || strings.TrimPrefix(parsed.Path, "/") != "qubesight_metadata" {
		t.Fatalf("beklenmeyen hedef: %s", MaskDSN(dsn))
	}
	if strings.Contains(dsn, "admin-secret-value") {
		t.Fatal("yönetici parolası çalışma DSN'ine sızdı")
	}
}

func TestMetadataRuntimeDSNFromEnv_ExplicitDSNWinsAndEmptyIsEmpty(t *testing.T) {
	clearMetadataEnv(t)
	if got := MetadataRuntimeDSNFromEnv(); got != "" {
		t.Fatalf("hiç PostgreSQL ayarı yokken boş dönmeli, alınan: %q", MaskDSN(got))
	}
	t.Setenv("POSTGRES_HOST", "metadata-db")
	t.Setenv("POSTGRES_METADATA_DSN", "postgres://qubesight_app:explicit@db.internal:5432/qubesight_metadata?sslmode=disable")
	if got := MetadataRuntimeDSNFromEnv(); !strings.Contains(got, "explicit@db.internal") {
		t.Fatalf("açık POSTGRES_METADATA_DSN önceliklidir, alınan: %q", MaskDSN(got))
	}
}
