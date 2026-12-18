// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"context"
	"errors"
	"testing"
)

// pg_dump/psql (musl) cannot resolve a name reliably under split DNS: AdminToolDSN resolves the name with this process's resolver and adds hostaddr.
func TestAdminToolDSNAddsHostaddrForNames(t *testing.T) {
	orig := toolHostLookup
	defer func() { toolHostLookup = orig }()
	toolHostLookup = func(_ context.Context, h string) ([]string, error) {
		switch h {
		case "metadata-db":
			return []string{"fd00::5", "10.89.2.7"}, nil
		case "pg-b":
			return []string{"10.0.0.2"}, nil
		}
		return nil, errors.New("no such host")
	}
	ctx := context.Background()
	c := &MetadataConfig{Host: "metadata-db", Port: "5432", Database: "qubesight_metadata", AdminUser: "qubesight_admin", AdminPassword: "p", SSLMode: "disable"}
	if got, want := c.AdminToolDSN(ctx), c.AdminDSN()+"&hostaddr=10.89.2.7"; got != want {
		t.Fatalf("tek ad:\n got %s\nwant %s", got, want)
	}
	c.Host = "192.0.2.10,pg-b"
	if got, want := c.AdminToolDSN(ctx), c.AdminDSN()+` hostaddr='192.0.2.10,10.0.0.2'`; got != want {
		t.Fatalf("karışık liste:\n got %s\nwant %s", got, want)
	}
	c.Host = "192.0.2.10,192.0.2.183" // IP only: unchanged
	if got := c.AdminToolDSN(ctx); got != c.AdminDSN() {
		t.Fatalf("yalnız IP'de DSN değişmemeli: %s", got)
	}
	c.Host = "metadata-db,unknown" // unresolvable name: left to libpq
	if got := c.AdminToolDSN(ctx); got != c.AdminDSN() {
		t.Fatalf("çözülemeyen adda DSN değişmemeli: %s", got)
	}
	c.Host = "/var/run/postgresql"
	if got := c.AdminToolDSN(ctx); got != c.AdminDSN() {
		t.Fatalf("unix soketinde DSN değişmemeli: %s", got)
	}
}
