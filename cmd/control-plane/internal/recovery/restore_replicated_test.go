// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package recovery

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/qubesight/control-plane/internal/chbackup"
	"github.com/qubesight/control-plane/internal/chmirror"
)

// On a cluster node the backup of a replicated table is restored on the same node under a temporary name: it used to fail with "Replica ... already exists"
// (restore verification and full verification). The temporary table is built from the definition in the backup as unreplicated and does not register with Keeper.
// Needs QUBESIGHT_TEST_CH_CLUSTER (first node) and the backup disk "backups" (skipped otherwise).
func TestRestoreReplicatedTableDataIntoLocalTempTable(t *testing.T) {
	addr := strings.Split(os.Getenv("QUBESIGHT_TEST_CH_CLUSTER"), ",")[0]
	if addr == "" {
		t.Skip("QUBESIGHT_TEST_CH_CLUSTER tanımlı değil")
	}
	ctx := context.Background()
	conn, err := chmirror.Open(&clickhouse.Options{Addr: []string{addr}, Auth: clickhouse.Auth{Username: "default", Password: os.Getenv("QUBESIGHT_TEST_CH_CLUSTER_PASSWORD")}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	db := fmt.Sprintf("qs_rr_%d", time.Now().UnixNano()%1_000_000_000)
	exec := func(q string) {
		t.Helper()
		if err := conn.Exec(ctx, q); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	exec("CREATE DATABASE " + db)
	t.Cleanup(func() { _ = conn.Exec(context.Background(), "DROP DATABASE IF EXISTS "+db+" SYNC") })
	exec(fmt.Sprintf("CREATE TABLE %s.ev (k UInt64, v UInt64) ENGINE = ReplicatedReplacingMergeTree('/clickhouse/tables/{shard}/%s/ev', '{replica}', v) ORDER BY k", db, db))
	exec(fmt.Sprintf("INSERT INTO %s.ev SELECT number, 1 FROM numbers(250)", db))
	name := db + "_b"
	exec(fmt.Sprintf("BACKUP TABLE %s.ev TO Disk('backups', '%s')", db, name))
	var def string
	if err := conn.QueryRow(ctx, "SELECT create_table_query FROM system.tables WHERE database = ? AND name = 'ev'", db).Scan(&def); err != nil {
		t.Fatal(err)
	}
	src := fmt.Sprintf("Disk('backups', '%s')", name)
	// Old path: direct RESTORE AS -> replica conflict.
	if err := runRestore(ctx, conn, chbackup.Spec{What: fmt.Sprintf("TABLE %s.ev AS %s.old_way", db, db), Location: src}); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("eski yol kopya çakışmasıyla düşmeliydi (deneyin dayanağı): %v", err)
	}
	if err := RestoreTableData(ctx, conn, def, db, "ev", db, "__qsr_ev", src, ""); err != nil {
		t.Fatalf("yeni yol: %v", err)
	}
	var n uint64
	var engine string
	_ = conn.QueryRow(ctx, fmt.Sprintf("SELECT count() FROM %s.__qsr_ev", db)).Scan(&n)
	_ = conn.QueryRow(ctx, "SELECT engine FROM system.tables WHERE database = ? AND name = '__qsr_ev'", db).Scan(&engine)
	if n != 250 || engine != "ReplacingMergeTree" {
		t.Fatalf("geçici tablo: %d satır, motor %s", n, engine)
	}
}
