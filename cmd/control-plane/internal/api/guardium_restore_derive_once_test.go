// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/db"
	"github.com/qubesight/control-plane/internal/testutil"
)

// 2.0.140: if the same Guardium archive file is processed a second time (a half-done or taken-over restore) the derived events are not rewritten.
// The old code wrote the same event once more with a new received_at on every repeat: two rows until the table merged, a permanent duplicate key in blocks transferred to the archive.
func TestDeriveEventsFromMirrorTwiceWritesOnce(t *testing.T) {
	conn := testutil.ClickHouse(t)
	ctx := context.Background()
	gm := NewGuardiumManager(&db.ClickHouseRepo{Conn: conn})
	_ = gm.ensureRestoreTables(ctx)
	ensureRestoreColumnsForTest(t, conn)
	if err := gm.ensureFidelityColumns(ctx); err != nil {
		t.Fatal(err)
	}
	mirrorCols := func(cols ...string) string {
		parts := make([]string, 0, len(cols)+2)
		for _, c := range cols {
			parts = append(parts, "`"+c+"` Nullable(String)")
		}
		parts = append(parts, "_archive_file String", "_version UInt64 DEFAULT 1")
		return strings.Join(parts, ", ")
	}
	for _, tb := range []string{"ga_gdm_exception", "ga_gdm_policy_violations_log", "ga_gdm_construct", "ga_gdm_sentence", "ga_gdm_object"} {
		_ = conn.Exec(ctx, "DROP TABLE IF EXISTS "+tb)
	}
	for _, ddl := range []string{
		"CREATE TABLE ga_gdm_exception (" + mirrorCols("EXCEPTION_ID", "EXCEPTION_TYPE_ID", "SOURCE_IP", "SOURCE_PORT", "TARGET_IP", "TARGET_PORT", "SESSION_ID", "DB_PROTOCOL",
			"G_ID", "DESCRIPTION", "ERROR_CAUSE", "SQL_STRING", "DB_USER", "APP_USER_NAME", "COUNT", "TIMESTAMP", "ORIGINAL_TIMEZONE", "COLLECTOR_ID") + ") ENGINE = MergeTree ORDER BY _archive_file",
		"CREATE TABLE ga_gdm_policy_violations_log (" + mirrorCols("POLICY_VIOLATION_LOG_ID", "TIMESTAMP", "COLLECTOR_ID", "SESSION_ID", "RULE", "ACCESS_RULE_DESC", "POLICY_DESC",
			"SEVERITY", "VERDICT", "CATEGORY_NAME", "CLASSIFICATION_NAME", "CONSTRUCT_ID", "SQL_STRING", "COUNT", "ORIGINAL_TIMEZONE", "APP_USER_NAME") + ") ENGINE = MergeTree ORDER BY _archive_file",
		"CREATE TABLE ga_gdm_construct (" + mirrorCols("CONSTRUCT_ID", "ORIGINAL_SQL", "FULL_SQL") + ") ENGINE = MergeTree ORDER BY _archive_file",
		"CREATE TABLE ga_gdm_sentence (" + mirrorCols("CONSTRUCT_ID", "DEPTH", "VERB") + ") ENGINE = MergeTree ORDER BY _archive_file",
		"CREATE TABLE ga_gdm_object (" + mirrorCols("CONSTRUCT_ID", "OBJECT_NAME", "OBJECT_TYPE") + ") ENGINE = MergeTree ORDER BY _archive_file",
	} {
		if err := conn.Exec(ctx, ddl); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		for _, tb := range []string{"ga_gdm_exception", "ga_gdm_policy_violations_log", "ga_gdm_construct", "ga_gdm_sentence", "ga_gdm_object"} {
			_ = conn.Exec(context.Background(), "DROP TABLE IF EXISTS "+tb)
		}
		_ = conn.Exec(context.Background(), "ALTER TABLE global_db_activity_logs DELETE WHERE source_file = 'once-test.agg.tar.gz.enc' SETTINGS mutations_sync = 1")
	})
	const file = "once-test.agg.tar.gz.enc"
	if err := conn.Exec(ctx, `INSERT INTO ga_gdm_exception (EXCEPTION_ID, EXCEPTION_TYPE_ID, SOURCE_IP, SESSION_ID, DB_PROTOCOL, G_ID, DESCRIPTION, SQL_STRING, DB_USER, COUNT, TIMESTAMP, ORIGINAL_TIMEZONE, COLLECTOR_ID, _archive_file) VALUES
		('7101', 'SQL_ERROR', '192.0.2.1', '1', 'ORACLE', '1', 'ORA-1', 'SELECT 1 FROM X', 'U', '1', '2026-09-06 20:59:36', '+03:00', '0', ?),
		('7102', 'SQL_ERROR', '192.0.2.1', '1', 'ORACLE', '1', 'ORA-1', 'SELECT 2 FROM X', 'U', '1', '2026-09-06 20:59:37', '+03:00', '0', ?)`, file, file); err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec(ctx, `INSERT INTO ga_gdm_policy_violations_log (POLICY_VIOLATION_LOG_ID, TIMESTAMP, COLLECTOR_ID, SESSION_ID, RULE, ACCESS_RULE_DESC, POLICY_DESC, SEVERITY, VERDICT, CONSTRUCT_ID, SQL_STRING, COUNT, ORIGINAL_TIMEZONE, _archive_file) VALUES
		('7201', '2026-09-06 10:01:00', '0', '7', '3', 'r', 'p', 'HIGH', 'ALERT', '0', 'DROP TABLE T1', '1', '+03:00', ?)`, file); err != nil {
		t.Fatal(err)
	}
	count := func() uint64 {
		var n uint64
		if err := conn.QueryRow(ctx, "SELECT count() FROM global_db_activity_logs WHERE source_file = ?", file).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	gm.deriveEventsFromMirror(ctx, "once.test", file)
	first := count()
	if first != 3 {
		t.Fatalf("ilk işlemde 3 satır beklenir, %d", first)
	}
	gm.deriveEventsFromMirror(ctx, "once.test", file) // the same file a second time (taken-over restore)
	if second := count(); second != first {
		t.Fatalf("aynı dosya ikinci kez işlenince ham satır sayısı %d -> %d (yinelenen yazıldı)", first, second)
	}
}
