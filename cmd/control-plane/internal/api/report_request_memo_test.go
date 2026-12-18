// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"sync"
	"testing"
)

func TestReqMemoRunsOncePerRequestAndNeverAcrossRequests(t *testing.T) {
	calls := 0
	fn := func() int { calls++; return calls }
	// No memo: every call runs.
	if memoDo(context.Background(), "k", fn) != 1 || memoDo(context.Background(), "k", fn) != 2 {
		t.Fatal("bellek yokken doğrudan çalışmalı")
	}
	calls = 0
	r1 := withReqMemo(context.Background())
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); memoDo(r1, "k", fn) }()
	}
	wg.Wait()
	if calls != 1 {
		t.Fatalf("aynı istekte %d kez çalıştı", calls)
	}
	// A child context shares the same memo (progressive slices).
	sub, cancel := context.WithCancel(r1)
	defer cancel()
	if memoDo(sub, "k", fn) != 1 || calls != 1 {
		t.Fatal("alt bağlam belleği paylaşmalı")
	}
	// Another request: recomputed (no staleness).
	if v := memoDo(withReqMemo(context.Background()), "k", fn); v != 2 {
		t.Fatalf("yeni istek yeniden hesaplamalı: %d", v)
	}
}
