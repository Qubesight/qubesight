// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// In the lab return from disaster (ClickHouse total limit 2.4 GB) loading a day from the store ended with "Memory limit (total) exceeded". Since loading
// is repeatable (a row already there is not rewritten), on a memory error it waits and is retried with small blocks; any other error returns without waiting.
func TestColdDayLoadRetriesMemoryLimitWithSmallerBlocks(t *testing.T) {
	old := coldDayRetryWaits
	coldDayRetryWaits = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
	defer func() { coldDayRetryWaits = old }()
	const q = "INSERT INTO global_db_activity_logs (a) SELECT a FROM s3(...) SETTINGS max_threads = 1"
	memErr := errors.New("code: 241, message: Memory limit (total) exceeded: would use 2.67 GiB, maximum: 2.40 GiB")

	var got []string
	err := execColdDay(context.Background(), func(_ context.Context, s string, _ ...any) error {
		got = append(got, s)
		if len(got) < 3 {
			return memErr
		}
		return nil
	}, q, time.Date(2026, 6, 10, 0, 0, 0, 0, time.UTC))
	if err != nil || len(got) != 3 {
		t.Fatalf("bellek hatası yeniden denenmeli: err=%v deneme=%d", err, len(got))
	}
	if got[0] != q || !strings.HasPrefix(got[2], q+", max_block_size = 8192") {
		t.Fatalf("ilk deneme olduğu gibi, sonrakiler küçük bloklarla olmalı: %q / %q", got[0], got[2])
	}

	got = nil
	err = execColdDay(context.Background(), func(_ context.Context, s string, _ ...any) error {
		got = append(got, s)
		return memErr
	}, q, time.Now())
	if err == nil || len(got) != 4 {
		t.Fatalf("hep düşen bellek hatası sınırlı sayıda denenmeli: %d deneme", len(got))
	}

	got = nil
	err = execColdDay(context.Background(), func(_ context.Context, s string, _ ...any) error {
		got = append(got, s)
		return errors.New("code: 499, message: The specified key does not exist")
	}, q, time.Now())
	if err == nil || len(got) != 1 {
		t.Fatalf("başka hata yeniden denenmemeli: %d deneme", len(got))
	}
}
