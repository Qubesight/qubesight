// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/db"
	"github.com/qubesight/control-plane/internal/testutil"
)

// SQL injection regression tests. In a ClickHouse text constant the backslash is also an escape character: folding only the single quote ("''") is not enough, a value like "X\') OR 1=1 --" breaks
// the statement. The tests in this file verify (1) that user text never enters the SQL text (bound parameter) and (2) that on real ClickHouse the same payload returns/deletes all rows with the OLD method
// (negative control) while it touches nothing with the new one.

var sqliPayloads = []string{
	`X\') OR 1=1 --`,
	`x\' OR \'1\'=\'1`,
	`\') OR (SELECT count() FROM system.tables) > 0 --`,
}

func TestGuardiumDashboardQueriesNeverEmbedTheCMAddress(t *testing.T) {
	cms := []string{"", "10.0.0.9"}
	for _, hostile := range []string{"x' UNION SELECT name FROM system.tables-- -", `a\' OR 1=1 --`, "10.0.0.1"} {
		mu, stap, args := guardiumDashboardQueries(hostile, cms)
		if strings.Contains(mu, hostile) || strings.Contains(stap, hostile) {
			t.Fatalf("cm_ip sorgu metnine girmiş: %q", hostile)
		}
		if len(args) != 2 || args[0] != hostile || strings.Count(mu, "?") != 2 || strings.Count(stap, "?") != 2 {
			t.Fatalf("cm_ip ve CM listesi bağlı parametre olmalı: %v", args)
		}
	}
	for _, all := range []string{"", "all"} {
		mu, stap, args := guardiumDashboardQueries(all, cms)
		if len(args) != 1 || strings.Count(mu, "?") != 1 || strings.Count(stap, "?") != 1 {
			t.Fatalf("hepsi seçiliyken yalnız CM listesi parametre olmalı (%q)", all)
		}
	}
}

func sqliTestTables(t *testing.T) *db.ClickHouseRepo {
	t.Helper()
	conn := testutil.ClickHouse(t)
	ctx := context.Background()
	for _, ddl := range []string{
		`CREATE TABLE unparsed_logs_queue (log_id UUID DEFAULT generateUUIDv4(), event_time DateTime64(3), source String, raw_payload String) ENGINE = MergeTree ORDER BY event_time`,
		`CREATE TABLE ingest_policies (id String, name String, source LowCardinality(String) DEFAULT 'qubesight', guardium_policy_name String DEFAULT '', description String DEFAULT '', enabled UInt8 DEFAULT 0,
			rule_count UInt32 DEFAULT 0, created_at DateTime DEFAULT now(), updated_at DateTime DEFAULT now()) ENGINE = ReplacingMergeTree(updated_at) ORDER BY id`,
	} {
		if err := conn.Exec(ctx, ddl); err != nil {
			t.Fatal(err)
		}
	}
	return &db.ClickHouseRepo{Conn: conn}
}

func countOf(t *testing.T, repo *db.ClickHouseRepo, table string) uint64 {
	t.Helper()
	var n uint64
	if err := repo.Conn.QueryRow(context.Background(), "SELECT count() FROM "+table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// killMutations cancels the pending mutations in the table (e.g. one that never finishes because of an invalid regular expression): a mutation that never finishes also blocks later mutations.
func killMutations(t *testing.T, repo *db.ClickHouseRepo, table string) {
	t.Helper()
	if err := repo.Conn.Exec(context.Background(), "KILL MUTATION WHERE database = currentDatabase() AND table = '"+table+"' SYNC"); err != nil {
		t.Fatal(err)
	}
}

// waitForMutations waits for the pending ALTER ... DELETE mutations to finish.
func waitForMutations(t *testing.T, repo *db.ClickHouseRepo) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		var pending uint64
		if err := repo.Conn.QueryRow(context.Background(), "SELECT count() FROM system.mutations WHERE database = currentDatabase() AND NOT is_done").Scan(&pending); err != nil {
			t.Fatal(err)
		}
		if pending == 0 {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatal("mutasyonlar zamanında bitmedi")
}

func seedUnparsed(t *testing.T, repo *db.ClickHouseRepo) {
	t.Helper()
	if err := repo.Conn.Exec(context.Background(), `INSERT INTO unparsed_logs_queue (event_time, source, raw_payload) VALUES (now64(3), 's', 'alpha one'), (now64(3), 's', 'beta two'), (now64(3), 's', 'gamma three')`); err != nil {
		t.Fatal(err)
	}
}

func rowsReturned(t *testing.T, repo *db.ClickHouseRepo, query string, args ...interface{}) (int, error) {
	t.Helper()
	rows, err := repo.Conn.Query(context.Background(), query, args...)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		n++
	}
	return n, rows.Err()
}

func TestPolicyQueryBuildersBindUserTextAndNeverConcatenateIt(t *testing.T) {
	repo := sqliTestTables(t)
	seedUnparsed(t, repo)

	for _, payload := range sqliPayloads {
		for _, pattern := range []string{payload, "EXACT:" + payload} {
			q, args := unparsedLogsQuery(pattern, "IGNORE")
			if strings.Contains(q, payload) {
				t.Fatalf("desen sorgu metnine girmiş: %q", payload)
			}
			if got, err := rowsReturned(t, repo, q, args...); err == nil && got != 0 {
				t.Errorf("%q: yeniden işleme sorgusu %d satır döndürdü (0 olmalı)", pattern, got)
			}
		}
	}

	// Negative control: the OLD method (folding only the quote) returns ALL rows with the same payload on real ClickHouse. If this check does not pass the verification above proves nothing.
	legacy := fmt.Sprintf("SELECT CAST(log_id AS String), raw_payload FROM unparsed_logs_queue WHERE raw_payload = '%s'", strings.ReplaceAll(`x\' OR 1=1 --`, "'", "''"))
	if got, err := rowsReturned(t, repo, legacy); err != nil || got != 3 {
		t.Fatalf("olumsuz kontrol: eski yöntem tüm satırları döndürmeliydi (yük etkisiz: %d satır, hata %v)", got, err)
	}

	// Retroactive delete of an IGNORE rule: a malicious pattern must delete nothing.
	for _, payload := range sqliPayloads {
		q, args := unparsedIgnoreDeleteQuery(payload)
		if strings.Contains(q, payload) {
			t.Fatalf("desen silme sorgusu metnine girmiş: %q", payload)
		}
		_ = repo.Conn.Exec(context.Background(), q, args...) // invalid regular expression: the mutation is accepted but never finishes; what matters is that the rows stay
		killMutations(t, repo, "unparsed_logs_queue")
	}
	if n := countOf(t, repo, "unparsed_logs_queue"); n != 3 {
		t.Fatalf("kötü niyetli desenler satır sildi: %d kaldı (3 olmalı)", n)
	}
	// A legitimate pattern still works.
	q, args := unparsedIgnoreDeleteQuery("^alpha")
	if err := repo.Conn.Exec(context.Background(), q, args...); err != nil {
		t.Fatal(err)
	}
	waitForMutations(t, repo)
	if n := countOf(t, repo, "unparsed_logs_queue"); n != 2 {
		t.Fatalf("meşru desen yalnız eşleşen satırı silmeli: %d kaldı", n)
	}
	// Negative control: the old delete method clears the whole table with the same payload.
	legacyDel := fmt.Sprintf(`ALTER TABLE unparsed_logs_queue DELETE WHERE match(raw_payload, '%s') SETTINGS mutations_sync = 1`, strings.ReplaceAll(`X\') OR 1=1 --`, "'", "''"))
	if err := repo.Conn.Exec(context.Background(), legacyDel); err != nil {
		t.Fatalf("olumsuz kontrol: eski silme çalışmalıydı: %v", err)
	}
	waitForMutations(t, repo)
	if n := countOf(t, repo, "unparsed_logs_queue"); n != 0 {
		t.Fatalf("olumsuz kontrol: eski yöntem tüm satırları silmeliydi (yük etkisiz: %d kaldı)", n)
	}
}
