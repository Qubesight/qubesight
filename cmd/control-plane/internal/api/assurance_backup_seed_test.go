// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"testing"

	"github.com/qubesight/control-plane/internal/testutil"
)

// The install's backup selection (.env) is written to PostgreSQL once if the setting was never saved; every node in a cluster reads the same setting. If there is no selection or
// the setting is already saved it is not touched.
func TestBackupInstallChoiceIsSeededIntoPostgresOnce(t *testing.T) {
	pg := testutil.Postgres(t)
	gm := &GuardiumManager{}
	gm.SetDB(pg)
	s := NewBackupService(&Assurance{GM: gm})
	ctx := context.Background()

	t.Setenv("QUBESIGHT_BACKUP_METHOD", "")
	s.seedInstallConfig(ctx)
	if s.Configured(ctx) {
		t.Fatal("kurulumda seçim yokken kaydedilmemeli")
	}
	t.Setenv("QUBESIGHT_BACKUP_METHOD", "minio")
	t.Setenv("QUBESIGHT_BACKUP_LOCK_DAYS", "30")
	s.seedInstallConfig(ctx)
	c := s.Config(ctx)
	if !s.Configured(ctx) || c.Method != BackupMethodMinIO || c.PGLockDays != 30 || !c.ClickHouse.Enabled || c.ClickHouse.Scope != "database" || !c.ClickHouse.Incremental {
		t.Fatalf("kurulumun seçimi kaydedilmeli: %+v", c)
	}
	// Another node (no selection in its environment) reads the saved setting.
	t.Setenv("QUBESIGHT_BACKUP_METHOD", "")
	if c2 := s.Config(ctx); c2.Method != BackupMethodMinIO {
		t.Fatalf("kayıtlı ayar ortamdan bağımsız okunmalı: %+v", c2)
	}
	// The saved setting is not touched again.
	c.PGLockDays = 45
	if err := s.SaveConfig(ctx, c); err != nil {
		t.Fatal(err)
	}
	t.Setenv("QUBESIGHT_BACKUP_METHOD", "minio")
	s.seedInstallConfig(ctx)
	if got := s.Config(ctx); got.PGLockDays != 45 {
		t.Fatalf("kayıtlı ayar ezilmemeli: %+v", got)
	}
}
