// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/lifecycle"
	"github.com/qubesight/control-plane/internal/testutil"
)

// Disk protection (real ClickHouse):
//
//	hold -> nothing is written or counted, ErrStoragePaused is returned to the caller (the batch is held, the position does not advance: no loss);
//	drop -> not written, counted per DB user; an expired or unreadable state does not stop writing.
func TestLifecycleGatePausesLosslesslyDropsOnlyWhenChosenAndExpires(t *testing.T) {
	conn := testutil.ClickHouse(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	t.Cleanup(func() { lifecycleHold.Store(lifecycle.HoldNone); lifecycleExpires.Store(0) })
	if err := lifecycle.EnsureTables(ctx, conn); err != nil {
		t.Fatal(err)
	}
	w := &IngestionWorker{chConn: conn}
	now := time.Now().UTC().Truncate(time.Second)
	ev := func(user, seq string) RawLog {
		return RawLog{IsParsed: true, Source: "kafka:raw-db-logs", SequenceOrOffset: seq, SqlTimestamp: now.Format(time.RFC3339Nano), ReceivedAt: now.Format(time.RFC3339Nano),
			DbUser: user, DbName: "app", ClientIp: "h", SqlQuery: "SELECT " + seq, RequestType: "DB_SQL", Succeeded: "1", LogSource: "kafka"}
	}
	count := func(q string) uint64 {
		t.Helper()
		var n uint64
		if err := conn.QueryRow(ctx, q).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	setState := func(hold string, expires time.Time) {
		t.Helper()
		if err := lifecycle.WriteState(ctx, conn, lifecycle.State{Hold: hold, UsedPercent: 93, Reason: "test", UpdatedAt: time.Now().UTC(), ExpiresAt: expires}); err != nil {
			t.Fatal(err)
		}
		refreshLifecycleState(ctx, conn)
	}

	// 1) Hold: not written, not counted, ErrStoragePaused (the Kafka loop holds the batch and does not advance the position).
	setState(lifecycle.HoldPause, now.Add(lifecycle.StateTTL))
	if LifecycleHold() != lifecycle.HoldPause {
		t.Fatal("beklet kipi okunmalı")
	}
	pauseCtx, pc := context.WithTimeout(ctx, 200*time.Millisecond)
	err := w.flushBatch(pauseCtx, []RawLog{ev("alice", "1"), ev("bob", "2")}, nil)
	pc()
	if !errors.Is(err, ErrStoragePaused) {
		t.Fatalf("beklet kipinde ErrStoragePaused dönmeli: %v", err)
	}
	if n := count("SELECT count() FROM global_db_activity_logs"); n != 0 {
		t.Fatalf("beklet kipinde yazılmamalı: %d", n)
	}
	if n := count("SELECT count() FROM storage_dropped_events"); n != 0 {
		t.Fatalf("beklet kipinde olay düşürülmüş sayılmamalı: %d", n)
	}
	// Space was freed: when the same batch (held by the caller) is retried it is written without loss.
	setState(lifecycle.HoldNone, now.Add(lifecycle.StateTTL))
	if err := w.flushBatch(ctx, []RawLog{ev("alice", "1"), ev("bob", "2")}, nil); err != nil {
		t.Fatal(err)
	}
	if n := count("SELECT count() FROM global_db_activity_logs FINAL"); n != 2 {
		t.Fatalf("bekletilen olaylar yer açılınca yazılmalı: %d", n)
	}

	// 2) Drop (the customer chose it knowingly): not written, counted per DB user.
	setState(lifecycle.HoldDrop, now.Add(lifecycle.StateTTL))
	if err := w.flushBatch(ctx, []RawLog{ev("carol", "3"), ev("carol", "4"), ev("", "5")}, nil); err != nil {
		t.Fatal(err)
	}
	if n := count("SELECT count() FROM global_db_activity_logs FINAL WHERE db_user = 'carol'"); n != 0 {
		t.Fatalf("düşür kipinde yazılmamalı: %d", n)
	}
	if n := count("SELECT sum(events) FROM storage_dropped_events WHERE db_user = 'carol'"); n != 2 {
		t.Fatalf("carol: %d", n)
	}
	if n := count("SELECT sum(events) FROM storage_dropped_events WHERE db_user = '(bilinmiyor)'"); n != 1 {
		t.Fatalf("kullanıcısız olay da sayılmalı: %d", n)
	}
	// The isolated worker (benchmark) is not affected.
	if err := (&IngestionWorker{chConn: conn, isolated: true}).flushBatch(ctx, []RawLog{ev("dave", "6")}, nil); err != nil {
		t.Fatal(err)
	}

	// 3) An expired state does not stop writing; even on a read error the local expiry is checked.
	setState(lifecycle.HoldPause, time.Now().Add(-time.Second))
	if LifecycleHold() != lifecycle.HoldNone {
		t.Fatal("süresi dolmuş durum yok sayılmalı")
	}
	lifecycleHold.Store(lifecycle.HoldPause)
	lifecycleExpires.Store(time.Now().Add(-time.Second).UnixNano()) // the last read state has expired, a new read cannot be made
	if LifecycleHold() != lifecycle.HoldNone {
		t.Fatal("durum okunamasa da süresi dolunca bekletme bitmeli")
	}
	if err := w.flushBatch(ctx, []RawLog{ev("erin", "7")}, nil); err != nil {
		t.Fatal(err)
	}
	if n := count("SELECT count() FROM global_db_activity_logs FINAL WHERE db_user IN ('dave','erin')"); n != 2 {
		t.Fatalf("yalıtılmış işçi ve süresi dolan durumdan sonra olaylar yazılmalı: %d", n)
	}
}
