// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"context"
	"testing"
	"time"
)

// An ON CLUSTER statement of the provisioner waits for the other hosts at most until the installer's deadline (and never for the server's "infinite" profile value).
func TestProvisionCtxBoundsOnlyOnClusterStatements(t *testing.T) {
	stmts, err := GenerateClickHouseDDL("qubesight", "qs")
	if err != nil {
		t.Fatal(err)
	}
	plain, err := GenerateClickHouseDDL("qubesight", "")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	for _, s := range stmts {
		if got := provisionCtx(ctx, s); got == ctx {
			t.Fatalf("an ON CLUSTER statement must get the bound: %.60s", s)
		}
	}
	for _, s := range plain {
		if got := provisionCtx(ctx, s); got != ctx {
			t.Fatalf("a statement without ON CLUSTER must be sent as it is: %.60s", s)
		}
	}
}
