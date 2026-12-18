// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"sync"
	"testing"

	"github.com/qubesight/control-plane/internal/testutil"
)

func TestInstallIDIsCreatedOnceAndShared(t *testing.T) {
	db := testutil.Postgres(t)
	ctx := context.Background()
	first, err := InstallID(ctx, db)
	if err != nil || !installIDRe.MatchString(first) || first[:4] != "qsi-" {
		t.Fatalf("first: %q %v", first, err)
	}
	var wg sync.WaitGroup
	got := make([]string, 8)
	for i := range got {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			got[i], _ = InstallID(ctx, db)
		}(i)
	}
	wg.Wait()
	for i, g := range got {
		if g != first {
			t.Fatalf("call %d returned %q, want the stored %q", i, g, first)
		}
	}
	if _, err := InstallID(ctx, nil); err == nil {
		t.Error("no database must be an error, not an invented id")
	}
}

// Two fresh nodes racing on an empty table end up with one id.
func TestInstallIDRaceOnEmptyTable(t *testing.T) {
	db := testutil.Postgres(t)
	ctx := context.Background()
	var wg sync.WaitGroup
	got := make([]string, 8)
	for i := range got {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			got[i], _ = InstallID(ctx, db)
		}(i)
	}
	wg.Wait()
	for i := range got {
		if got[i] == "" || got[i] != got[0] {
			t.Fatalf("racing nodes disagree: %v", got)
		}
	}
}
