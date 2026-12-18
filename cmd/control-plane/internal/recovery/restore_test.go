// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package recovery

import (
	"bytes"
	"context"
	"testing"

	"github.com/qubesight/control-plane/internal/backup"
	"github.com/qubesight/control-plane/internal/testutil"
)

// The primary's backup (an older version: no column added later with NOT NULL) is restored into a new DR installation that has its own initial data:
// DR's data is replaced by the primary's, the append-only protections are turned back on, the sequence counters advance, missing columns get their default.
func TestRestorePostgresReplacesDRDataAcrossVersionsAndKeepsProtections(t *testing.T) {
	ctx := context.Background()
	src := testutil.Postgres(t)
	dr := testutil.Postgres(t)
	key := backup.KeyFromSecret([]byte("primary-secret"))

	for _, q := range []string{
		`ALTER TABLE auth_users DROP COLUMN mfa_last_step`, // the primary is an older version
		`INSERT INTO auth_users (id, username, role, password_hash) VALUES ('u1','ayse','admin','h1'), ('u2','mehmet','analyst','h2')`,
		`INSERT INTO system_settings (key, value, updated_at) VALUES ('primary_only', '{"x":1}'::jsonb, NOW())`,
		`INSERT INTO system_settings (key, value, updated_at) VALUES ('backup_config', '{"enabled":true,"schedule_mode":"daily","s3":{"bucket":"ortak"}}'::jsonb, NOW())`,
		`INSERT INTO dr_drills (drill_type, result, scope) VALUES ('restore','pass','birincil-1'), ('restore','pass','birincil-2'), ('restore','fail','birincil-3')`,
		// a table added manually on the primary / test leftover: not in DR's product schema (it really existed in the lab: setup06_test_data)
		`CREATE TABLE setup06_test_data (id int, note text)`,
		`INSERT INTO setup06_test_data VALUES (1,'a'), (2,'b')`,
	} {
		if _, err := src.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	var buf bytes.Buffer
	if _, _, err := backup.Export(ctx, src, &buf, key, backup.ExportOptions{Software: "test"}); err != nil {
		t.Fatal(err)
	}
	// The DR installation's own initial data (e.g. the first admin) must be deleted; the primary's data must arrive.
	if _, err := dr.Exec(`INSERT INTO auth_users (id, username, role, password_hash) VALUES ('dr-admin','admin','admin','drhash')`); err != nil {
		t.Fatal(err)
	}
	rep, err := RestorePostgresGuarded(ctx, dr, &buf, key, SchemaGuard{})
	if err != nil || len(rep.Problems) != 0 {
		t.Fatalf("geri yükleme: %+v %v", rep, err)
	}
	var users []string
	rows, _ := dr.Query(`SELECT username || ':' || mfa_last_step FROM auth_users ORDER BY username`)
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		users = append(users, s)
	}
	rows.Close()
	if len(users) != 2 || users[0] != "ayse:0" || users[1] != "mehmet:0" {
		t.Fatalf("DR'de yalnız birincilin kullanıcıları olmalı, eksik sütun varsayılanı (0) almalı: %v", users)
	}
	var setting int
	if err := dr.QueryRow(`SELECT count(*) FROM system_settings WHERE key = 'primary_only'`).Scan(&setting); err != nil || setting != 1 {
		t.Fatalf("birincilin ayarı gelmeli: %d %v", setting, err)
	}
	// Sequence counter: a new record does not collide with old IDs.
	var id int64
	if err := dr.QueryRow(`INSERT INTO dr_drills (drill_type, result) VALUES ('restore','pass') RETURNING id`).Scan(&id); err != nil || id <= 3 {
		t.Fatalf("yeni kimlik eski kimliklerin üstünde olmalı: %d %v", id, err)
	}
	// The append-only protection is back on.
	if _, err := dr.Exec(`DELETE FROM dr_drills`); err == nil {
		t.Fatal("geri yüklemeden sonra yalnız-ekleme koruması yeniden etkin olmalı")
	}
	if len(rep.Skipped) != 1 || rep.Skipped[0] != "setup06_test_data" {
		t.Fatalf("ürün şemasında olmayan tablo atlanıp raporlanmalı: %+v", rep.Skipped)
	}
	// The primary's backup schedule is off on DR (so it does not write old data to the same bucket and prune the primary's backups); the target is preserved.
	var enabled, bucket string
	if err := dr.QueryRow(`SELECT value->>'enabled', value->'s3'->>'bucket' FROM system_settings WHERE key = 'backup_config'`).Scan(&enabled, &bucket); err != nil ||
		enabled != "false" || bucket != "ortak" || !rep.BackupPaused {
		t.Fatalf("DR'de yedekleme kapanmalı, ayar korunmalı: enabled=%s bucket=%s paused=%v %v", enabled, bucket, rep.BackupPaused, err)
	}
	if rep.Sequences == 0 || rep.Tables == 0 {
		t.Fatalf("rapor: %+v", rep)
	}
}
