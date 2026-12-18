// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"context"
	"testing"

	"github.com/lib/pq"
	"github.com/qubesight/control-plane/internal/testutil"
)

func TestRollbackBaselineQuotesUntrustedCatalogIdentifiers(t *testing.T) {
	db := testutil.Postgres(t)
	ctx := context.Background()
	const marker = "security_marker"
	const hostile = "security_marker; DROP TABLE public.security_marker; --"
	for _, name := range []string{marker, hostile} {
		if _, err := db.ExecContext(ctx, "CREATE TABLE public."+pq.QuoteIdentifier(name)+" (id integer)"); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, "INSERT INTO public."+pq.QuoteIdentifier(name)+" VALUES (1)"); err != nil {
			t.Fatal(err)
		}
	}
	baseline, err := captureBaselineState(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if baseline.Tables[hostile].RowCount != 1 {
		t.Fatal("hostile catalog identifier was not treated as a literal table name")
	}
	var rows int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM public.security_marker").Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("catalog identifier modified the marker table: %v", err)
	}
}
