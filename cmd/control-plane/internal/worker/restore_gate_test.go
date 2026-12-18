// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/restoremode"
	"github.com/qubesight/control-plane/internal/testutil"
)

// While disaster recovery data is arriving (restore mode, in PostgreSQL) the worker does not write to ClickHouse: the batch stays with the caller with ErrStoragePaused
// (the Kafka position does not advance, no loss). When the job finishes the same batch is written. Isolated workers (benchmark) are not affected.
func TestRestoreModeHoldsIngestLosslesslyUntilTheRestoreIsDone(t *testing.T) {
	conn := testutil.ClickHouse(t)
	pg := testutil.Postgres(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	SetConfigDB(func() *sql.DB { return pg })
	t.Cleanup(func() { SetConfigDB(nil); restoreHoldFlag.Store(false) })
	setStatus := func(st string) {
		t.Helper()
		if _, err := pg.ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, jsonb_build_object('status', $2::text), NOW())
			ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`, restoremode.SettingKey, st); err != nil {
			t.Fatal(err)
		}
		refreshRestoreGate(ctx)
	}
	w := &IngestionWorker{chConn: conn}
	now := time.Now().UTC().Truncate(time.Second)
	ev := func(seq string) RawLog {
		return RawLog{IsParsed: true, Source: "kafka:raw-db-logs", SequenceOrOffset: seq, SqlTimestamp: now.Format(time.RFC3339Nano), ReceivedAt: now.Format(time.RFC3339Nano),
			DbUser: "alice", DbName: "app", ClientIp: "h", SqlQuery: "SELECT " + seq, RequestType: "DB_SQL", Succeeded: "1", LogSource: "kafka"}
	}
	count := func() uint64 {
		var n uint64
		if err := conn.QueryRow(ctx, "SELECT count() FROM global_db_activity_logs FINAL").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	setStatus(restoremode.StatusRunning)
	if !RestoreHold() {
		t.Fatal("geri yükleme kipi okunmalı")
	}
	pauseCtx, pc := context.WithTimeout(ctx, 200*time.Millisecond)
	err := w.flushBatch(pauseCtx, []RawLog{ev("1"), ev("2")}, nil)
	pc()
	if !errors.Is(err, ErrStoragePaused) || count() != 0 {
		t.Fatalf("geri yükleme sürerken yazılmamalı, toplu iş çağıranda kalmalı: err=%v satır=%d", err, count())
	}
	if err := (&IngestionWorker{chConn: conn, isolated: true}).flushBatch(ctx, []RawLog{ev("9")}, nil); err != nil {
		t.Fatalf("yalıtılmış işçi beklememeli: %v", err)
	}
	setStatus(restoremode.StatusDone)
	if RestoreHold() {
		t.Fatal("iş bitince kip kapanmalı")
	}
	if err := w.flushBatch(ctx, []RawLog{ev("1"), ev("2")}, nil); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != 3 {
		t.Fatalf("bekletilen olaylar iş bitince yazılmalı (2 + yalıtılmış 1): %d", n)
	}
	setStatus(restoremode.StatusFailed)
	if RestoreHold() {
		t.Fatal("başarısız iş alımı bekletmemeli (sistem normal çalışır)")
	}
}
