// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"testing"
	"time"
)

func logEv(db, obj, serverType, ip, port string) testEvent {
	return testEvent{user: "app", verb: "SELECT", objects: obj, sql: "SELECT 1 FROM " + obj, db: db, serverType: serverType, serverIP: ip, serverPort: port,
		tsAgo: 2 * time.Hour, source: "restore:col1"}
}

func catalogOf(t *testing.T, env scanEnv, q string) map[string]CatalogEntry {
	t.Helper()
	list, _, err := env.sens.List(context.Background(), CatalogFilter{Q: q, Limit: 500})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]CatalogEntry{}
	for _, e := range list {
		out[e.DBName+"."+e.Object] = e
	}
	return out
}

func mirrorKeys(t *testing.T, env scanEnv) map[string]bool {
	t.Helper()
	rows, err := env.conn.Query(context.Background(), `SELECT db_name, obj FROM qs_sensitive_objects FINAL WHERE rank > 0`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var d, o string
		if err := rows.Scan(&d, &o); err != nil {
			t.Fatal(err)
		}
		out[d+"."+o] = true
	}
	return out
}
