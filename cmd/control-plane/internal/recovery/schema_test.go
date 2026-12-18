// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package recovery

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/backup"
	"github.com/qubesight/control-plane/internal/metadata"
	"github.com/qubesight/control-plane/internal/testutil"
)

func TestCheckSchemaNamesTheRequiredPackage(t *testing.T) {
	man := &backup.Manifest{Migrations: []int{1, 2, 41}, SoftwareVersion: "2.0.5"}
	var tooNew *SchemaTooNewError
	err := CheckSchema(man, SchemaGuard{Known: 40, SourceVersion: "2.0.3"})
	if !errors.As(err, &tooNew) || tooNew.Backup != 41 || tooNew.Known != 40 || tooNew.RequiredVersion() != "2.0.5" {
		t.Fatalf("yeni şema: %v", err)
	}
	if !strings.Contains(err.Error(), "en az 2.0.5 sürümünün kurulum paketi gerekir") {
		t.Fatalf("ileti: %v", err)
	}
	// If there is no version in the manifest (an old backup) the source version in the key definition; if that is absent too, the generic wording.
	man.SoftwareVersion = ""
	if err := CheckSchema(man, SchemaGuard{Known: 40, SourceVersion: "2.0.3"}); !strings.Contains(err.Error(), "en az 2.0.3 sürümünün") {
		t.Fatalf("yedek sürümü: %v", err)
	}
	if err := CheckSchema(man, SchemaGuard{Known: 40}); err == nil || !strings.Contains(err.Error(), "yedeği alan sürümün") {
		t.Fatalf("sürümsüz: %v", err)
	}
	for _, g := range []SchemaGuard{{Known: 41}, {Known: 50}, {}} {
		if err := CheckSchema(man, g); err != nil {
			t.Fatalf("%+v: eşit/eski şema ya da denetimsiz geçmeli: %v", g, err)
		}
	}
	if MaxMigration(nil) != 0 || CheckSchema(nil, SchemaGuard{Known: 1}) != nil {
		t.Fatal("manifestsiz")
	}
}

// If the backup was taken with a schema this binary does not know (in a newer version) the restore is rejected and nothing is persisted; the same backup
// could be loaded without the check (the old behavior).
func TestRestorePostgresGuardedRefusesNewerSchemaWithoutChangingAnything(t *testing.T) {
	ctx := context.Background()
	src := testutil.Postgres(t)
	dr := testutil.Postgres(t)
	key := backup.KeyFromSecret([]byte("primary-secret"))
	known := metadata.LatestMigration()
	for _, q := range []string{
		`INSERT INTO schema_migrations (version, name, applied_at) VALUES (` + itoa(known+1) + `, 'gelecek_surum', NOW())`,
		`INSERT INTO system_settings (key, value, updated_at) VALUES ('primary_only', '{"x":1}'::jsonb, NOW())`,
	} {
		if _, err := src.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	var buf bytes.Buffer
	if _, _, err := backup.Export(ctx, src, &buf, key, backup.ExportOptions{Software: "test", Version: "2.0.9"}); err != nil {
		t.Fatal(err)
	}
	if _, err := dr.Exec(`INSERT INTO system_settings (key, value, updated_at) VALUES ('dr_only', '{"y":1}'::jsonb, NOW())`); err != nil {
		t.Fatal(err)
	}
	rep, err := RestorePostgresGuarded(ctx, dr, bytes.NewReader(buf.Bytes()), key, SchemaGuard{Known: known, SourceVersion: "2.0.1"})
	var tooNew *SchemaTooNewError
	if !errors.As(err, &tooNew) || tooNew.Version != "2.0.9" || rep.SourceSchema != known+1 || rep.SourceVersion != "2.0.9" {
		t.Fatalf("yeni şemalı yedek reddedilmeli: %+v %v", rep, err)
	}
	var drOnly, primaryOnly int
	_ = dr.QueryRow(`SELECT count(*) FROM system_settings WHERE key = 'dr_only'`).Scan(&drOnly)
	_ = dr.QueryRow(`SELECT count(*) FROM system_settings WHERE key = 'primary_only'`).Scan(&primaryOnly)
	if drOnly != 1 || primaryOnly != 0 {
		t.Fatalf("reddedilen geri yükleme hiçbir şey değiştirmemeli: dr_only=%d primary_only=%d", drOnly, primaryOnly)
	}
	// Without the check (negative control): the same backup loads; without the check the old binary would carry the new schema's record.
	if _, err := RestorePostgresGuarded(ctx, dr, bytes.NewReader(buf.Bytes()), key, SchemaGuard{}); err != nil {
		t.Fatalf("denetimsiz geri yükleme: %v", err)
	}
	var future int
	_ = dr.QueryRow(`SELECT count(*) FROM schema_migrations WHERE version = $1`, known+1).Scan(&future)
	if future != 1 {
		t.Fatalf("denetimsiz yüklemede yeni şemanın kaydı gelir: %d", future)
	}
}

func itoa(n int) string {
	var b [20]byte
	i := len(b)
	for {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
		if n == 0 {
			return string(b[i:])
		}
	}
}
