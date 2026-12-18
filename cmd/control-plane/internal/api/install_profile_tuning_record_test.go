// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/qubesight/control-plane/internal/testutil"
)

// Only an entry without tuning is filled; the entry is found by address or public host, a single entry is this server's.
func TestFillMissingTuning(t *testing.T) {
	tun := map[string]string{"CLICKHOUSE_CPUS": "6"}
	one := []InstallProfile{{Address: "192.0.2.1"}}
	if !fillMissingTuning(one, "other", tun) || one[0].Tuning["CLICKHOUSE_CPUS"] != "6" {
		t.Fatalf("single entry: %+v", one)
	}
	two := []InstallProfile{{Address: "192.0.2.1"}, {Address: "192.0.2.2", PublicHost: "node2.example"}}
	if fillMissingTuning(two, "192.0.2.9", tun) {
		t.Fatal("several entries, none matching: nothing")
	}
	if !fillMissingTuning(two, "node2.example", tun) || two[1].Tuning == nil || two[0].Tuning != nil {
		t.Fatalf("public host match: %+v", two)
	}
	if fillMissingTuning(two, "192.0.2.2", map[string]string{"CLICKHOUSE_CPUS": "2"}) || two[1].Tuning["CLICKHOUSE_CPUS"] != "6" {
		t.Fatal("an entry that has tuning is never overwritten")
	}
	if fillMissingTuning([]InstallProfile{{Address: "a"}}, "a", nil) {
		t.Fatal("empty tuning: nothing")
	}
}

// Database path: missing record -> nothing; a record without tuning gets it; a second call does not change it; bad values are refused.
func TestRecordInstallTuningPG(t *testing.T) {
	db := testutil.Postgres(t)
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `DELETE FROM system_settings WHERE key = $1`, settingInstallProfile); err != nil {
		t.Fatal(err)
	}
	if ok, err := RecordInstallTuning(ctx, db, "192.0.2.1", map[string]string{"CLICKHOUSE_CPUS": "6"}); ok || err != nil {
		t.Fatalf("no record: %v %v", ok, err)
	}
	raw := `{"servers":[{"address":"192.0.2.1","public_host":"192.0.2.1","bind_public":"0.0.0.0","ports":{"ui":3000},"profiles":["updater"],"updated_at":"2026-01-01T00:00:00Z"}]}`
	if _, err := db.ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW())`, settingInstallProfile, raw); err != nil {
		t.Fatal(err)
	}
	if _, err := RecordInstallTuning(ctx, db, "192.0.2.1", map[string]string{"CLICKHOUSE_CPUS": "six"}); err == nil {
		t.Fatal("malformed value must be refused")
	}
	if ok, err := RecordInstallTuning(ctx, db, "192.0.2.1", map[string]string{"CLICKHOUSE_CPUS": "6", "CLICKHOUSE_MEMORY": "24G"}); !ok || err != nil {
		t.Fatalf("record: %v %v", ok, err)
	}
	if ok, err := RecordInstallTuning(ctx, db, "192.0.2.1", map[string]string{"CLICKHOUSE_CPUS": "2"}); ok || err != nil {
		t.Fatalf("second call: %v %v", ok, err)
	}
	var got []byte
	if err := db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, settingInstallProfile).Scan(&got); err != nil {
		t.Fatal(err)
	}
	var set installProfileSet
	if err := json.Unmarshal(got, &set); err != nil || len(set.Servers) != 1 || set.Servers[0].Tuning["CLICKHOUSE_CPUS"] != "6" || set.Servers[0].Tuning["CLICKHOUSE_MEMORY"] != "24G" {
		t.Fatalf("stored: %s", got)
	}
}
