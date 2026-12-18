// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
)

func TestExactReportCountCoalescesAndInvalidates(t *testing.T) {
	store := newReportCountStore()
	started, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	query := func() (uint64, error) { calls.Add(1); close(started); <-release; return 900001, nil }
	result := make(chan uint64, 1)
	go func() {
		count, err := store.get(context.Background(), "same filters", query)
		if err != nil {
			result <- 0
		} else {
			result <- count
		}
	}()
	<-started
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := store.get(ctx, "same filters", query); !errors.Is(err, context.Canceled) {
		t.Fatalf("waiting caller: %v", err)
	}
	close(release)
	if count := <-result; count != 900001 {
		t.Fatalf("leader count %d", count)
	}
	count, err := store.get(context.Background(), "same filters", query)
	if err != nil || count != 900001 || calls.Load() != 1 {
		t.Fatalf("cached count: %d, %v; calls=%d", count, err, calls.Load())
	}
	store.clear()
	count, err = store.get(context.Background(), "same filters", func() (uint64, error) { return 900002, nil })
	if err != nil || count != 900002 {
		t.Fatalf("invalidated count: %d, %v", count, err)
	}
}

func TestExactReportCountRetriesFailedScans(t *testing.T) {
	store := newReportCountStore()
	_, err := store.get(context.Background(), "filters", func() (uint64, error) { return 0, errors.New("scan failed") })
	if err == nil {
		t.Fatal("failure suppressed")
	}
	count, err := store.get(context.Background(), "filters", func() (uint64, error) { return 7500, nil })
	if err != nil || count != 7500 {
		t.Fatalf("failed count was cached: %d %v", count, err)
	}
}
