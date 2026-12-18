// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package sensitive

import "testing"

func TestCanonicalObjectPostgresDefaultSchema(t *testing.T) {
	cases := []struct{ engine, in, want string }{
		{"POSTGRESQL", "public.customers", "customers"},
		{"POSTGRESQL", "PUBLIC.customers", "customers"},
		{"POSTGRESQL", `"public".customers`, "customers"},
		{"postgres", "public.Customers", "Customers"},
		{"POSTGRESQL", "customers", "customers"},
		{"POSTGRESQL", "billing.invoices", "billing.invoices"},             // non-default schema stays qualified
		{"POSTGRESQL", "appdb.public.customers", "appdb.public.customers"}, // three-part names are not rewritten
		{"POSTGRESQL", "publicity.customers", "publicity.customers"},
		{"POSTGRESQL", "public", "public"},
		{"POSTGRESQL", "public.", "public."},
		{"MSSQL", "public.customers", "public.customers"}, // other engines unchanged
		{"SQLSERVER", "dbo.customers", "dbo.customers"},
		{"ORACLE", "PUBLIC.X", "PUBLIC.X"},
		{"", "public.customers", "public.customers"},
	}
	for _, c := range cases {
		if got := CanonicalObject(c.engine, c.in); got != c.want {
			t.Errorf("CanonicalObject(%q, %q) = %q, want %q", c.engine, c.in, got, c.want)
		}
	}
}
