// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/qubesight/control-plane/internal/db"
	"github.com/qubesight/control-plane/internal/testutil"
)

// Archive restore and report execution hardening: file/column names coming from the archive were used as MySQL identifiers, stored session ids as a ClickHouse delete condition, and the
// data source address coming from the request as the server the API token would be sent to.

func TestPartitionMemberNamesAreStrictlyValidated(t *testing.T) {
	for _, ok := range []string{"GDM_ACCESS__0", "GDM_SESSION_1", "GDM_CONSTRUCT_TEXT__12", "GDM_SESSION__3"} {
		if !guardiumPartitionMemberName.MatchString(ok) {
			t.Errorf("meşru bölüm üyesi adı reddedildi: %q", ok)
		}
	}
	for _, bad := range []string{"GDM_ACCESS__0`; DROP TABLE x; --", "GDM_ACCESS__0 x", "gdm_access__0", "../GDM_ACCESS__0", "GDM_ACCESS__0.bak", "GDM_ACCESS__0,mysql.user", "GDM_ACCESS__0\nDROP", "GDM_ACCESS", ""} {
		if guardiumPartitionMemberName.MatchString(bad) {
			t.Errorf("kötü niyetli ad kabul edildi: %q", bad)
		}
		// the import rejects without touching the database (and the file system): it does not panic even if db is nil
		if err := importPartitionTablespace(context.Background(), nil, "", "", bad, "GDM_ACCESS"); err == nil {
			t.Errorf("importPartitionTablespace(%q) reddetmeli", bad)
		}
	}
	if err := importPartitionTablespace(context.Background(), nil, "", "", "GDM_ACCESS__0", "NOT_A_TABLE"); err == nil {
		t.Error("tanınmayan temel tablo için reddetmeli")
	}
}

func TestMysqlQuoteColumnsDoublesBackticks(t *testing.T) {
	if got := mysqlQuoteColumns([]string{"ACCESS_ID", "a`b", "x`, (SELECT 1) -- "}); got != "`ACCESS_ID`, `a``b`, `x``, (SELECT 1) -- `" {
		t.Errorf("sütun listesi: %s", got)
	}
}

func TestSessionIDsAreBoundWhenRewritingEnrichedRows(t *testing.T) {
	conn := testutil.ClickHouse(t)
	gm := &GuardiumManager{Repo: &db.ClickHouseRepo{Conn: conn}}
	ctx := context.Background()
	hostile := "x') OR 1=1 --"
	seed := func() {
		t.Helper()
		if err := conn.Exec(ctx, "TRUNCATE TABLE global_db_activity_logs"); err != nil {
			t.Fatal(err)
		}
		if err := conn.Exec(ctx, `INSERT INTO global_db_activity_logs (log_id, received_at, log_source, sql_timestamp, client_ip, session_id, request_type, source) VALUES
			(generateUUIDv4(), now64(3), 'x', now64(3), '', '100', 'DB_SQL', 'restore:t'),
			(generateUUIDv4(), now64(3), 'x', now64(3) + 1, '1.2.3.4', '200', 'DB_SQL', 'restore:t'),
			(generateUUIDv4(), now64(3), 'x', now64(3) + 2, '', ?, 'DB_SQL', 'kafka:raw-db-logs'),
			(generateUUIDv4(), now64(3), 'x', now64(3) + 3, '', '300', 'SESSION_CONNECT', 'restore:t')`, hostile); err != nil {
			t.Fatal(err)
		}
	}
	remaining := func() uint64 {
		t.Helper()
		var n uint64
		if err := conn.QueryRow(ctx, "SELECT count() FROM global_db_activity_logs").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	seed()
	if err := gm.deleteDBSQLRowsWithoutClient(ctx, []string{"100", hostile}); err != nil {
		t.Fatal(err)
	}
	waitForMutations(t, gm.Repo)
	// only DB_SQL rows with an empty client and only the given session ids are deleted: 100 and (as plain text) a malicious id; 200 (client filled) and 300 (another type) remain
	if n := remaining(); n != 2 {
		t.Fatalf("kötü niyetli oturum kimliği koşulu genişletti: %d satır kaldı (2 olmalı)", n)
	}

	// Negative check: the OLD method (concatenating "'" + id + "'") deletes the whole table with the same id; if this does not pass, the verification above proves nothing.
	seed()
	legacy := "ALTER TABLE global_db_activity_logs DELETE WHERE client_ip = '' AND request_type = 'DB_SQL' AND session_id IN ('100','" + hostile + "')"
	if err := conn.Exec(ctx, legacy); err != nil {
		t.Fatalf("olumsuz kontrol: eski silme çalışmalıydı: %v", err)
	}
	waitForMutations(t, gm.Repo)
	if n := remaining(); n != 0 {
		t.Fatalf("olumsuz kontrol: eski yöntem tüm satırları silmeliydi (yük etkisiz: %d kaldı)", n)
	}

	// A large number of ids is split into chunks and all are processed.
	seed()
	many := make([]string, 0, 1200)
	for i := 0; i < 1200; i++ {
		many = append(many, fmt.Sprintf("nope-%d", i))
	}
	many = append(many, "100")
	if err := gm.deleteDBSQLRowsWithoutClient(ctx, many); err != nil {
		t.Fatal(err)
	}
	waitForMutations(t, gm.Repo)
	if n := remaining(); n != 3 {
		t.Fatalf("parçalı silme: %d satır kaldı (3 olmalı)", n)
	}
}

func TestGuardiumReportTargetIsRestrictedToTheCentralManagersDevices(t *testing.T) {
	conn := testutil.ClickHouse(t)
	gm := &GuardiumManager{Repo: &db.ClickHouseRepo{Conn: conn}}
	ctx := context.Background()

	// while the health tables do not yet exist only the Central Manager itself is allowed (rejected on a read error)
	if !gm.guardiumReportTargetAllowed(ctx, "10.0.0.5", "10.0.0.5") {
		t.Error("Central Manager'ın kendisi her zaman izinli olmalı")
	}
	if gm.guardiumReportTargetAllowed(ctx, "10.0.0.5", "10.0.0.6") {
		t.Error("tablolar yokken başka adrese izin verilmemeli")
	}

	for _, ddl := range []string{
		"CREATE TABLE guardium_mu_health (cm_ip String, mu_host String) ENGINE = MergeTree ORDER BY cm_ip",
		"CREATE TABLE guardium_stap_health (cm_ip String, collector_host String) ENGINE = MergeTree ORDER BY cm_ip",
		"INSERT INTO guardium_mu_health VALUES ('10.0.0.5', 'collector1.example'), ('10.9.9.9', 'other-cm-unit')",
		"INSERT INTO guardium_stap_health VALUES ('10.0.0.5', '10.0.0.77')",
	} {
		if err := conn.Exec(ctx, ddl); err != nil {
			t.Fatal(err)
		}
	}
	for host, want := range map[string]bool{
		"10.0.0.5":            true,  // Central Manager
		" 10.0.0.5 ":          true,  // whitespace is dropped
		"collector1.example":  true,  // managed unit
		"10.0.0.77":           true,  // S-TAP collector
		"other-cm-unit":       false, // a unit of another Central Manager
		"evil.example":        false,
		"10.0.0.5:8443/x?y=1": false,
		"attacker.example/..": false,
		"":                    false,
	} {
		if got := gm.guardiumReportTargetAllowed(ctx, "10.0.0.5", host); got != want {
			t.Errorf("guardiumReportTargetAllowed(%q) = %v, beklenen %v", host, got, want)
		}
	}
}

func TestExtraArchiveTablesNeverIncludeThePersistentStagingTables(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{"GDM_ACCESS_DIM.ibd", "GDM_SESSION_MAP.ibd", "gdm_session_map.ibd", "GDM_EXTRA_STUFF.ibd", "GDM_SESSION.ibd", "GDM_ACCESS__0.ibd", "bad`name.ibd"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got := extraArchiveTables(dir)
	if len(got) != 1 || got[0] != "GDM_EXTRA_STUFF" {
		t.Fatalf("yalnız GDM_EXTRA_STUFF içe aktarılabilir (kalıcı yardımcı tablolar, çekirdek/bölüm tabloları ve geçersiz adlar hariç): %v", got)
	}
}
