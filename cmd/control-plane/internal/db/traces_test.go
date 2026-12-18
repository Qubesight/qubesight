// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package db

import (
	"context"
	"os"
	"testing"
	"time"
)

// The Trace tab reads GetPipelineTraces live and the client gives up in 10 s: the query must not sort the whole activity table.
// Skipped if there is no live ClickHouse; with a connection the 20 s limit catches the old (full table UNION ALL) behavior.
func TestPipelineTracesAreBoundedNewestFirstAndFast(t *testing.T) {
	addr := os.Getenv("QUBESIGHT_TEST_CLICKHOUSE_ADDR")
	if addr == "" {
		t.Skip("QUBESIGHT_TEST_CLICKHOUSE_ADDR ayarlanmadı")
	}
	// There is no default ClickHouse password in product code: the test server's password is given explicitly.
	t.Setenv("CLICKHOUSE_PASSWORD", os.Getenv("QUBESIGHT_TEST_CLICKHOUSE_PASSWORD"))
	repo, err := NewClickHouseRepo(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	started := time.Now()
	traces, err := repo.GetPipelineTraces(ctx)
	if err != nil {
		t.Fatalf("iz sürme sorgusu %v sonra başarısız: %v", time.Since(started).Round(time.Millisecond), err)
	}
	if len(traces) > 50 {
		t.Fatalf("en fazla 50 olay beklenirdi, %d geldi", len(traces))
	}
	for i := 1; i < len(traces); i++ {
		if traces[i].EventTime.After(traces[i-1].EventTime) {
			t.Fatalf("olaylar en yeniden eskiye sıralı olmalı: %d. satır %v, önceki %v", i, traces[i].EventTime, traces[i-1].EventTime)
		}
	}
	t.Logf("%d olay, %v", len(traces), time.Since(started).Round(time.Millisecond))
}
