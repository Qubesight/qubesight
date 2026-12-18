// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"encoding/json"
	"testing"

	"github.com/qubesight/control-plane/internal/testutil"
)

// Needs PostgreSQL (run on the lab test stack): the progress of a verification RESTORE is merged into the run's detail while the run is "running", and into verify_summary while it says
// "running"; a finished run and a finished verification are never touched, and what was in the column stays.
func TestRestoreProgressIsMergedIntoTheRunRecord(t *testing.T) {
	pg := testutil.Postgres(t)
	gm := &GuardiumManager{}
	gm.SetDB(pg)
	s := &BackupService{a: NewAssurance(gm)}
	var runID, doneID int64
	if err := pg.QueryRow(`INSERT INTO backup_runs (kind, trigger, started_at, status, detail, verify_summary) VALUES ('clickhouse', 'manual', NOW(), 'running', '{"kind":"full"}', '{"status":"running","tables":3}') RETURNING id`).Scan(&runID); err != nil {
		t.Fatal(err)
	}
	if err := pg.QueryRow(`INSERT INTO backup_runs (kind, trigger, started_at, status, detail, verify_summary) VALUES ('clickhouse', 'manual', NOW(), 'success', '{"kind":"full"}', '{"status":"done"}') RETURNING id`).Scan(&doneID); err != nil {
		t.Fatal(err)
	}
	d := map[string]any{"status": "RESTORING", "files_read": 5, "table": "events", "table_no": 1, "tables_total": 3}
	s.writeRunProgress(runID)(d)
	s.writeVerifyProgress(runID)(d)
	s.writeRunProgress(doneID)(d)
	s.writeVerifyProgress(doneID)(d)
	read := func(id int64, col string) map[string]any {
		var raw []byte
		if err := pg.QueryRow(`SELECT `+col+` FROM backup_runs WHERE id = $1`, id).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		return m
	}
	for _, col := range []string{"detail", "verify_summary"} {
		m := read(runID, col)
		p, _ := m["progress"].(map[string]any)
		if p == nil || p["table"] != "events" || p["files_read"] != float64(5) {
			t.Errorf("%s of the running run: %v", col, m)
		}
	}
	if m := read(runID, "detail"); m["kind"] != "full" {
		t.Errorf("the detail lost what it had: %v", m)
	}
	if m := read(runID, "verify_summary"); m["status"] != "running" || m["tables"] != float64(3) {
		t.Errorf("the verification summary lost what it had: %v", m)
	}
	for _, col := range []string{"detail", "verify_summary"} {
		if m := read(doneID, col); m["progress"] != nil {
			t.Errorf("%s of a finished run was written: %v", col, m)
		}
	}
}
