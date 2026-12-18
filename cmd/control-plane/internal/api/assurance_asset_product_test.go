// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import "testing"

// The "product" in source health: restore:/guardium: sources are Guardium, streams are the stream kind; the engine for a database server; UNKNOWN if unknown.
func TestAssetProduct(t *testing.T) {
	cases := []struct{ asset, engine, want string }{
		{"restore:collector1.corp.example", "UNKNOWN", "GUARDIUM"},
		{"restore:collector9.corp.example", "MYSQL", "GUARDIUM"},
		{"guardium:10.0.0.5", "", "GUARDIUM"},
		{"kafka:raw-db-logs", "UNKNOWN", "KAFKA"},
		{"eventhub:prod", "", "EVENTHUB"},
		{"kinesis:rds", "POSTGRESQL", "KINESIS"},
		{"filebeat:db1", "mongodb", "MONGODB"},
		{"filebeat:db1", "", "FILEBEAT"},
		{"192.0.2.68", "SQLSERVER", "SQLSERVER"},
		{"172.17.0.2", "", "UNKNOWN"},
		{"172.17.0.2", "UNKNOWN", "UNKNOWN"},
	}
	for _, c := range cases {
		if got := assetProduct(c.asset, c.engine); got != c.want {
			t.Errorf("assetProduct(%q, %q) = %q; beklenen %q", c.asset, c.engine, got, c.want)
		}
	}
}
