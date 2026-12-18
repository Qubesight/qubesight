// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/qubesight/control-plane/internal/backup"
)

// Key rotation: a backup taken with the old (development) server key cannot be verified with the new key; it verifies when the old key is explicitly
// given with BACKUP_LEGACY_SECRETS. The development key is not accepted automatically (so that a forged backup does not pass verification).
func TestBackupLegacySecretsReadArchivesTakenBeforeKeyRotation(t *testing.T) {
	e := newDREnv(t)
	ctx := context.Background()
	t.Setenv("BACKUP_ENCRYPTION_KEY", "")
	t.Setenv("GUARDIUM_SECRET_KEY", "")
	// A backup from before the password (the default password too) existed: the archive with the server's own key.
	path := filepath.Join(t.TempDir(), "qubesight-pg-legacy.qsb")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := backup.Export(ctx, e.a.Backup.db(), f, backupKey(), backup.ExportOptions{Software: "test"}); err != nil {
		t.Fatal(err)
	}
	f.Close()
	t.Setenv("GUARDIUM_SECRET_KEY", "yeni-ozel-anahtar-0123456789abcdef-XYZ")
	if _, err := e.a.Backup.VerifyFile(ctx, path); err == nil {
		t.Fatal("eski anahtarla alınmış yedek, eski anahtar verilmeden doğrulanmamalı")
	}
	t.Setenv("BACKUP_LEGACY_SECRETS", "qubesight-dev-guardium-secret")
	if rep, err := e.a.Backup.VerifyFile(ctx, path); err != nil || !rep.OK {
		t.Fatalf("eski anahtar açıkça verilince doğrulanmalı: %+v %v", rep.Problems, err)
	}
}
