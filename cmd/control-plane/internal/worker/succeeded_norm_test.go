// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/db"
	"github.com/qubesight/control-plane/internal/testutil"
)

func TestNormalizeSucceeded(t *testing.T) {
	cases := map[string]string{
		"1": "TRUE", "0": "FALSE", " 1 ": "TRUE", "true": "TRUE", "TRUE": "TRUE", "false": "FALSE", "FALSE": "FALSE",
		"yes": "TRUE", "No": "FALSE", "success": "TRUE", "failed": "FALSE", "": "", "  ": "", "PARTIAL": "PARTIAL",
	}
	for in, want := range cases {
		if got := normalizeSucceeded(in); got != want {
			t.Errorf("normalizeSucceeded(%q) = %q, want %q", in, got, want)
		}
	}
}

// The Guardium live path and Filebeat wrote "1"/"0": TRUE/FALSE must be written to the event table, and the activity summary's error counter must also count FALSE.
func TestClickHouseSucceededNormalizedOnIngest(t *testing.T) {
	conn := testutil.ClickHouse(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	repo := &db.ClickHouseRepo{Conn: conn}
	if err := repo.EnsureAggregateTables(ctx); err != nil {
		t.Fatal(err)
	}
	w := &IngestionWorker{chConn: conn}
	now := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Minute)
	in := []string{"1", "0", "FALSE", "true", "PARTIAL", ""}
	var rows []RawLog
	for i, s := range in {
		rows = append(rows, RawLog{IsParsed: true, Source: "kafka:raw-db-logs", StreamOrTopic: "raw-db-logs", PartitionOrShard: "0",
			SequenceOrOffset: fmt.Sprint(i + 1), SqlTimestamp: now.Format(time.RFC3339Nano), ReceivedAt: now.Format(time.RFC3339Nano),
			DbUser: "u", DbName: "d", ClientIp: "10.0.0.1", SqlQuery: fmt.Sprintf("SELECT %d", i), RequestType: "DB_SQL", Succeeded: s, LogSource: "guardium"})
	}
	if err := w.flushBatch(ctx, rows, nil); err != nil {
		t.Fatal(err)
	}
	r, err := conn.Query(ctx, "SELECT succeeded FROM global_db_activity_logs FINAL")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for r.Next() {
		var s string
		if err := r.Scan(&s); err != nil {
			t.Fatal(err)
		}
		got = append(got, s)
	}
	r.Close()
	sort.Strings(got)
	if want := []string{"", "FALSE", "FALSE", "PARTIAL", "TRUE", "TRUE"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("stored succeeded %v, want %v", got, want)
	}
	var errs uint64
	if err := conn.QueryRow(ctx, "SELECT sum(errors) FROM activity_stats_v2").Scan(&errs); err != nil {
		t.Fatal(err)
	}
	if errs != 2 {
		t.Fatalf("activity errors = %d, want 2 (the two FALSE rows)", errs)
	}
}

// The view of an old install (succeeded = '0') must be converted in place to the new expression; existing states must be preserved.
func TestClickHouseActivityErrorsExprMigrated(t *testing.T) {
	conn := testutil.ClickHouse(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	repo := &db.ClickHouseRepo{Conn: conn}
	if err := repo.EnsureAggregateTables(ctx); err != nil {
		t.Fatal(err)
	}
	var q string
	if err := conn.QueryRow(ctx, "SELECT create_table_query FROM system.tables WHERE database = currentDatabase() AND name = 'mv_activity_events_v2'").Scan(&q); err != nil {
		t.Fatal(err)
	}
	old := strings.Replace(q, "succeeded IN ('0', 'FALSE', 'false')", "succeeded = '0'", 1)
	if old == q {
		t.Fatalf("new expression not found in view definition: %s", q)
	}
	if err := conn.Exec(ctx, "DROP VIEW mv_activity_events_v2"); err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec(ctx, old); err != nil {
		t.Fatal(err)
	}
	if err := repo.EnsureAggregateTables(ctx); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow(ctx, "SELECT create_table_query FROM system.tables WHERE database = currentDatabase() AND name = 'mv_activity_events_v2'").Scan(&q); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(q, "succeeded = '0'") || !strings.Contains(q, "'FALSE'") {
		t.Fatalf("view not migrated: %s", q)
	}
}
