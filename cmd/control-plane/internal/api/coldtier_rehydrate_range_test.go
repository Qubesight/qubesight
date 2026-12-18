// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/qubesight/control-plane/internal/auth"
)

// When the hot boundary moves to disk mode old months come back in one go: only the days [from, to] are read (days already in hot are not touched),
// the rows are the same as the source and there is no double record on re-running; the hot boundary is pulled down when the job ends (while loading continues those months
// are read from cold). Endpoint: the administrator starts it, the state is queried, only one job at a time, an audit record is written.
func TestColdRehydrateRangeBringsBackOldMonthsOnly(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Hour)
	recv := now.Add(-2 * time.Hour) // like a Guardium archive: the events of old days were taken recently
	e := newColdEnv(t, now)
	old1 := time.Date(now.Year()-1, 3, 10, 12, 0, 0, 0, time.UTC) // March of last year
	old2 := time.Date(now.Year()-1, 4, 20, 12, 0, 0, 0, time.UTC) // April of last year
	recent := now.Add(-30 * time.Hour)
	oldIDs := map[string]bool{}
	for i, ts := range []time.Time{old1, old1.Add(time.Minute), old2, old2.Add(time.Minute), old2.Add(2 * time.Minute)} {
		id := uuid.NewString()
		oldIDs[id] = true
		e.insert(t, id, "syslog", "Oracle", "app", "SELECT 1", ts, recv.Add(time.Duration(i)*time.Second))
	}
	e.insert(t, uuid.NewString(), "syslog", "Oracle", "app", "SELECT 2", recent, recv.Add(10*time.Second))
	if err := e.s.tick(e.ctx, e.cfg); err != nil {
		t.Fatal(err)
	}
	conn := e.gm.Repo.Conn
	count := func(q string, args ...any) uint64 {
		t.Helper()
		var n uint64
		if err := conn.QueryRow(e.ctx, q, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// The old months have dropped from hot: deleted from ClickHouse, the hot boundary at the start of this month.
	if err := conn.Exec(e.ctx, `ALTER TABLE global_db_activity_logs DELETE WHERE sql_timestamp < ? SETTINGS mutations_sync = 2`, recent.Add(-24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	floorNow := recent.Format("200601")
	if _, err := e.s.db().ExecContext(e.ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, to_jsonb($2::text), NOW())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`, settingColdFloor, floorNow); err != nil {
		t.Fatal(err)
	}
	if n := count(`SELECT count() FROM global_db_activity_logs`); n != 1 {
		t.Fatalf("hazırlık: sıcakta yalnız yakın gün kalmalı: %d", n)
	}
	from, to, have, err := e.s.rehydrateDefaultRange(e.ctx)
	if err != nil || !have || from.Format("20060102") != old1.Format("20060102") || to.Format("200601") >= floorNow {
		t.Fatalf("varsayılan aralık: %s → %s %v %v", from, to, have, err)
	}

	// Endpoint: an analyst cannot start; the administrator starts, the job finishes.
	call := func(method string, body any, role auth.Role) *httptest.ResponseRecorder {
		t.Helper()
		b, _ := json.Marshal(body)
		req := httptest.NewRequest(method, "/api/v1/assurance/coldtier/rehydrate", bytes.NewReader(b))
		req = req.WithContext(auth.ContextWithAuditMark(auth.ContextWithUser(req.Context(), &auth.User{Username: "alex", Role: role})))
		rec := httptest.NewRecorder()
		if method == "POST" {
			e.a.handleColdRehydrateStart(rec, req)
		} else {
			e.a.handleColdRehydrateGet(rec, req)
		}
		return rec
	}
	if rec := call("POST", map[string]string{}, auth.RoleAnalyst); rec.Code != 403 {
		t.Fatalf("analist başlatmamalı: %d", rec.Code)
	}
	if rec := call("POST", map[string]string{"from": "2024-13-01"}, auth.RoleAdmin); rec.Code != 400 {
		t.Fatalf("geçersiz tarih: %d", rec.Code)
	}
	if rec := call("POST", map[string]string{}, auth.RoleAdmin); rec.Code != 202 {
		t.Fatalf("başlatma: %d %s", rec.Code, rec.Body.String())
	}
	var job ColdRehydrateJob
	for i := 0; i < 600; i++ {
		_ = json.Unmarshal(call("GET", nil, auth.RoleAdmin).Body.Bytes(), &job)
		if job.State != "running" {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if job.State != "done" || job.Report.Rows != 5 || job.Report.HotFloor != old1.Format("200601") || job.Report.ToDay >= floorNow+"01" {
		t.Fatalf("iş: %+v", job)
	}
	if n := count(`SELECT count() FROM global_db_activity_logs FINAL`); n != 6 {
		t.Fatalf("eski 5 satır geri gelmeli, yakın gün olduğu gibi: %d", n)
	}
	rows, err := conn.Query(e.ctx, `SELECT toString(log_id) FROM global_db_activity_logs WHERE sql_timestamp < ?`, recent.Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		if !oldIDs[id] {
			t.Fatalf("beklenmeyen satır %s", id)
		}
	}
	rows.Close()
	if m, err := e.s.hotFloorMonth(e.ctx); err != nil || m != old1.Format("200601") {
		t.Fatalf("sıcak sınır eski aya inmeli: %s %v", m, err)
	}
	var audited int
	_ = e.s.db().QueryRowContext(e.ctx, `SELECT count(*) FROM audit_events WHERE action = 'cold_rehydrate_started'`).Scan(&audited)
	if audited != 1 {
		t.Fatalf("denetim kaydı: %d", audited)
	}

	// Again: no double record; the boundary is not pulled up with a newer range.
	rep, err := e.s.RehydrateRange(e.ctx, old2, old2, nil)
	if err != nil || rep.Rows != 0 {
		t.Fatalf("tekrar: %+v %v", rep, err)
	}
	if n := count(`SELECT count() FROM global_db_activity_logs FINAL`); n != 6 {
		t.Fatalf("tekrar çift kayıt üretmemeli: %d", n)
	}
	if m, _ := e.s.hotFloorMonth(e.ctx); m != old1.Format("200601") {
		t.Fatalf("sınır yukarı çekilmemeli: %s", m)
	}
}
