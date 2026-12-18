// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
)

// The time of records coming from Kafka has millisecond resolution (11:23:02.476). The event list of the pattern detector gives the min/max time of the hits to the raw table
// as a bound; since the positional parameter truncates to the second, the latest record stayed outside and the card said "1 match" but
// showed "No sample record" (2.0.74 lab: Schema Tampering and XSS). The plain and grouped lists must return the same record as the count.
func TestSecurityEventsListKeepsMillisecondEvents(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	ensureRestoreColumnsForTest(t, conn)
	// insertEvents writes the time with a positional parameter (the milliseconds are lost there too); the records are written with a batch like the ingest path.
	batch, err := conn.PrepareBatch(ctx, `INSERT INTO global_db_activity_logs (log_id, received_at, sql_timestamp, request_type, db_user, client_ip, verb, sql_query, objects,
		db_name, server_type, server_ip, succeeded, event_count, source, session_id)`)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range []struct{ ts, user, ip, verb, sql, obj, typ, server string }{
		{"2026-10-01 11:23:02.476", "PWTEST1", "192.0.2.10", "DROP", "DROP TABLE accounts", "accounts", "POSTGRESQL", "10.0.0.1"},
		{"2026-10-01 11:24:05.913", "web", "192.0.2.11", "SELECT", "SELECT '<script>alert(1)</script>' FROM dual", "dual", "ORACLE", "10.0.0.2"},
	} {
		ts, err := time.ParseInLocation("2006-01-02 15:04:05.000", e.ts, time.UTC)
		if err != nil {
			t.Fatal(err)
		}
		if err := batch.Append(uuid.New(), ts.Add(15*time.Second), ts, "DB_SQL", e.user, e.ip, e.verb, e.sql, e.obj, "d", e.typ, e.server, "TRUE", uint32(1), "kafka:raw-db-logs", "s1"); err != nil {
			t.Fatal(err)
		}
	}
	if err := batch.Send(); err != nil {
		t.Fatal(err)
	}
	var ms uint64
	if err := conn.QueryRow(ctx, `SELECT countIf(toUnixTimestamp64Milli(sql_timestamp) % 1000 != 0) FROM global_db_activity_logs`).Scan(&ms); err != nil || ms != 2 {
		t.Fatalf("milisaniyeli kayıt yazılamadı: %d %v", ms, err)
	}
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"schema_tampering", "xss"} {
		for _, grouped := range []bool{false, true} {
			url := "/api/v1/analytics/dash/events?key=" + key + "&from=2026-10-01T00:00:00Z&to=2026-10-02T00:00:00Z"
			if grouped {
				url += "&group=1"
			}
			rec := httptest.NewRecorder()
			gm.SecurityEventsHandler(rec, httptest.NewRequest("GET", url, nil))
			var body struct {
				Total  uint64            `json:"total"`
				Events []json.RawMessage `json:"events"`
				Groups []json.RawMessage `json:"groups"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("%s: %d %s", key, rec.Code, rec.Body.String())
			}
			rows := len(body.Events)
			if grouped {
				rows = len(body.Groups)
			}
			if body.Total != 1 || rows != 1 {
				t.Fatalf("%s (gruplu=%t): sayı %d, satır %d — %s", key, grouped, body.Total, rows, rec.Body.String())
			}
		}
	}
}
