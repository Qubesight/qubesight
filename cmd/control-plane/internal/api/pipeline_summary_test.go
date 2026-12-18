// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/db"
	"github.com/qubesight/control-plane/internal/testutil"
)

func pipelineTestManager(t *testing.T) (*PolicyManager, *db.ClickHouseRepo) {
	t.Helper()
	gm, conn := testGM(t)
	pg := testutil.Postgres(t)
	gm.SetDB(pg)
	ctx := context.Background()
	if err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS unparsed_logs_queue (log_id UUID DEFAULT generateUUIDv4(), event_time DateTime64(3), source String, raw_payload String) ENGINE = MergeTree ORDER BY event_time`); err != nil {
		t.Fatal(err)
	}
	repo := &db.ClickHouseRepo{Conn: conn}
	pm := NewPolicyManager(repo)
	pm.SetMetadataDB(gm.MetadataDB)
	return pm, repo
}

// Flow summary: recorded (by parser), unrecognised (queue), ignored (per rule, hourly counter) in a single window; a counter outside the window does not enter.
func TestPipelineSummaryCountsEveryStage(t *testing.T) {
	pm, repo := pipelineTestManager(t)
	ctx := context.Background()
	now := time.Now().UTC()
	ins := func(source, product, raw string, at time.Time) {
		if err := repo.Conn.Exec(ctx, `INSERT INTO global_db_activity_logs (log_id, received_at, sql_timestamp, request_type, source, product, raw_payload, db_user)
			VALUES (generateUUIDv4(), ?, ?, 'DB_SQL', ?, ?, ?, 'u')`, at, at, source, product, raw); err != nil {
			t.Fatal(err)
		}
	}
	ins("kafka:raw-db-logs", "Guardium", "LEEF:1.0|IBM|Guardium|x|y|dbUser=u", now.Add(-time.Hour))
	ins("kafka:raw-db-logs", "Guardium", "LEEF:1.0|IBM|Guardium|x|y|dbUser=u", now.Add(-2*time.Hour))
	ins("restore:env1", "Guardium", "", now.Add(-3*time.Hour))
	ins("kafka:raw-db-logs", "acme-kv", "<134>1 … acmeaudit - - - user=a", now.Add(-time.Hour))
	ins("kafka:raw-db-logs", "Guardium", "LEEF:1.0|old", now.Add(-48*time.Hour)) // outside the window
	for _, ago := range []time.Duration{time.Hour, 30 * time.Hour} {
		if err := repo.Conn.Exec(ctx, `INSERT INTO unparsed_logs_queue (event_time, source, raw_payload) VALUES (?, 'syslog:10.0.0.9', 'garbage')`, now.Add(-ago)); err != nil {
			t.Fatal(err)
		}
	}
	pg, _ := pm.db()
	hour := now.Truncate(time.Hour)
	for _, r := range []struct {
		at         time.Time
		kind, rule string
		n          int
	}{
		{hour, "policy", "Prod #2 batch user", 40},
		{hour.Add(-time.Hour), "policy", "Prod #2 batch user", 2},
		{hour, "raw", "Yoksay: scanner", 7},
		{hour, "builtin", "aws_rdsadmin", 5},
		{hour.Add(-72 * time.Hour), "raw", "Yoksay: scanner", 1000}, // outside the window
		{hour, pipelineLossKind, "redpanda_out", 3},                 // what Vector could not write to Kafka: not ignored but LOST
	} {
		if _, err := pg.Exec(`INSERT INTO pipeline_drop_counts (bucket, kind, rule, n) VALUES ($1, $2, $3, $4)`, r.at, r.kind, r.rule, r.n); err != nil {
			t.Fatal(err)
		}
	}

	rec := httptest.NewRecorder()
	pm.PipelineSummaryHandler(rec, httptest.NewRequest(http.MethodGet, "/api/v1/pipeline/summary", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	var s pipelineSummary
	if err := json.Unmarshal(rec.Body.Bytes(), &s); err != nil {
		t.Fatal(err)
	}
	if s.Errors["stored"] != "" || s.Errors["unrecognized"] != "" || s.Errors["dropped"] != "" {
		t.Fatalf("okunamayan bölüm: %v", s.Errors)
	}
	if s.Stored.Total != 4 {
		t.Fatalf("kaydedilen = %d, 4 bekleniyordu (pencere dışı satır sayılmamalı)", s.Stored.Total)
	}
	by := map[string]uint64{}
	for _, p := range s.Stored.ByParser {
		by[p.ID] = p.Rows
	}
	if by["guardium_leef"] != 2 || by["guardium_restore"] != 1 {
		t.Fatalf("ayrıştırıcıya göre: %v", by)
	}
	if len(s.Stored.UserRules) != 1 || s.Stored.UserRules[0].ID != "acme-kv" || s.Stored.UserRules[0].Rows != 1 {
		t.Fatalf("kullanıcı kuralları: %+v", s.Stored.UserRules)
	}
	if s.Unrecognized.Window != 1 || s.Unrecognized.QueueTotal != 2 {
		t.Fatalf("tanınmayan: %+v", s.Unrecognized)
	}
	if s.Dropped.Total != 54 || s.Dropped.ByKind["policy"] != 42 || s.Dropped.ByKind["raw"] != 7 || s.Dropped.ByKind["builtin"] != 5 {
		t.Fatalf("yoksayılan: %+v", s.Dropped)
	}
	if s.Dropped.Rules[0].Rule != "Prod #2 batch user" || s.Dropped.Rules[0].N != 42 {
		t.Fatalf("en çok yoksayan kural önce: %+v", s.Dropped.Rules)
	}
	if s.Lost.Total != 3 || len(s.Lost.Rules) != 1 || s.Lost.Rules[0].Rule != "redpanda_out" {
		t.Fatalf("kayıp (vector_loss) ayrı sayılmalı, yoksayılana karışmamalı: %+v", s.Lost)
	}
	m, ok := vectorLossMatch(context.Background(), pg)
	if !ok || m.Count != 3 || m.Fingerprint != "component|vector-loss" {
		t.Fatalf("son 24 saatte kayıp varken alarm eşleşmesi: %+v %v", m, ok)
	}

	// A 168-hour window also includes the counter from 72 hours ago; an invalid window is rejected.
	rec = httptest.NewRecorder()
	pm.PipelineSummaryHandler(rec, httptest.NewRequest(http.MethodGet, "/api/v1/pipeline/summary?hours=168", nil))
	_ = json.Unmarshal(rec.Body.Bytes(), &s)
	if s.Dropped.ByKind["raw"] != 1007 {
		t.Fatalf("7 günlük pencere: %+v", s.Dropped.ByKind)
	}
	for _, bad := range []string{"0", "169", "x"} {
		rec = httptest.NewRecorder()
		pm.PipelineSummaryHandler(rec, httptest.NewRequest(http.MethodGet, "/api/v1/pipeline/summary?hours="+bad, nil))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("hours=%s: %d", bad, rec.Code)
		}
	}
}

// Delete from queue: does NOT CREATE a rule, does not touch the event table; first the count (dry_run), then the delete; "contains" needs at least 3 characters.
func TestUnparsedDiscardDeletesOnlyQueueRowsAndCreatesNoRule(t *testing.T) {
	pm, repo := pipelineTestManager(t)
	ctx := context.Background()
	now := time.Now().UTC()
	for _, raw := range []string{"<134>1 a scanner - - - probe 1", "<134>1 a scanner - - - probe 1", "<134>1 b other - - - keep me"} {
		if err := repo.Conn.Exec(ctx, `INSERT INTO unparsed_logs_queue (event_time, source, raw_payload) VALUES (?, 's', ?)`, now, raw); err != nil {
			t.Fatal(err)
		}
	}
	// A UNKNOWN row with the same text in the event table: the old "Legitimate" deleted this too; the new endpoint must not touch it.
	if err := repo.Conn.Exec(ctx, `INSERT INTO global_db_activity_logs (log_id, received_at, sql_timestamp, request_type, raw_payload, query_category, db_user)
		VALUES (generateUUIDv4(), ?, ?, 'DB_SQL', '<134>1 a scanner - - - probe 1', 'UNKNOWN', 'u')`, now, now); err != nil {
		t.Fatal(err)
	}
	call := func(body string) (*httptest.ResponseRecorder, map[string]any) {
		rec := httptest.NewRecorder()
		pm.UnparsedDiscardHandler(rec, httptest.NewRequest(http.MethodPost, "/api/v1/system/unparsed/discard", strings.NewReader(body)))
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec, out
	}
	if rec, out := call(`{"match":"exact","text":"<134>1 a scanner - - - probe 1","dry_run":true}`); rec.Code != 200 || out["queue_rows"].(float64) != 2 || out["deleted"] != false {
		t.Fatalf("dry_run: %d %v", rec.Code, out)
	}
	if n := countOf(t, repo, "unparsed_logs_queue"); n != 3 {
		t.Fatalf("dry_run silmemeli: %d", n)
	}
	for _, bad := range []string{`{"match":"contains","text":"ab"}`, `{"match":"exact","text":"   "}`, `{"match":"regex","text":".*"}`, `{"match":"regex","text":"(x"}`, `{"match":"bogus","text":"abc"}`} {
		if rec, _ := call(bad); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d", bad, rec.Code)
		}
	}
	if rec, out := call(`{"match":"contains","text":" scanner "}`); rec.Code != 200 || out["queue_rows"].(float64) != 2 || out["deleted"] != true {
		t.Fatalf("silme: %d %v", rec.Code, out)
	}
	if n := countOf(t, repo, "unparsed_logs_queue"); n != 1 {
		t.Fatalf("yalnız eşleşen 2 satır silinmeli: %d kaldı", n)
	}
	if n := countOf(t, repo, "global_db_activity_logs"); n != 1 {
		t.Fatalf("olay tablosuna dokunulmamalı: %d", n)
	}
	pg, _ := pm.db()
	var rules int
	_ = pg.QueryRow(`SELECT count(*) FROM system_policies`).Scan(&rules)
	if rules != 0 {
		t.Fatalf("kural oluşmamalı: %d", rules)
	}
}

// scope=queue returns only the queue (saved UNKNOWN events do not stay in the "not saved" list).
func TestRecentLogsQueueScopeReturnsOnlyUnstoredLines(t *testing.T) {
	pm, repo := pipelineTestManager(t)
	ctx := context.Background()
	now := time.Now().UTC()
	if err := repo.Conn.Exec(ctx, `INSERT INTO unparsed_logs_queue (event_time, source, raw_payload) VALUES (?, 's', 'junk')`, now); err != nil {
		t.Fatal(err)
	}
	if err := repo.Conn.Exec(ctx, `INSERT INTO global_db_activity_logs (log_id, received_at, sql_timestamp, request_type, raw_payload, query_category, db_user)
		VALUES (generateUUIDv4(), ?, ?, 'DB_SQL', 'BEGIN', 'UNKNOWN', 'u')`, now, now); err != nil {
		t.Fatal(err)
	}
	for scope, want := range map[string]int{"queue": 1, "unrecognized": 2} {
		logs, err := pm.Repo.GetRecentLogs(ctx, 50, scope)
		if err != nil {
			t.Fatal(err)
		}
		if len(logs) != want {
			t.Fatalf("scope=%s: %d satır, %d bekleniyordu", scope, len(logs), want)
		}
		if scope == "queue" && logs[0].IsParsed {
			t.Fatalf("kuyruk satırı ayrıştırılmış görünmemeli: %+v", logs[0])
		}
	}
}

// Reprocessing does not send rows until Vector has loaded the rule just written: the rows stay in the queue and 503 is returned (it used to pass through the old configuration
// and fall back into the queue, and the screen said "done"). When the load is seen the wait ends.
func TestReprocessWaitsForVectorToLoadTheNewRule(t *testing.T) {
	pm := &PolicyManager{}
	if err := pm.waitVectorApplied(context.Background(), time.Second); err != nil {
		t.Fatalf("hiç yeniden yükleme yokken beklememeli: %v", err)
	}
	pm.lastReload.Store(time.Now().UnixNano())
	calls := 0
	pm.vectorReloaded = func(context.Context, time.Time) (bool, error) { calls++; return calls >= 2, nil }
	if err := pm.waitVectorApplied(context.Background(), 5*time.Second); err != nil || calls < 2 {
		t.Fatalf("yükleme görülünce dönmeli: %v (çağrı %d)", err, calls)
	}
	pm.vectorReloaded = func(context.Context, time.Time) (bool, error) { return false, nil }
	if err := pm.waitVectorApplied(context.Background(), 1500*time.Millisecond); err == nil {
		t.Fatal("Vector yüklemediyse hata dönmeli")
	}

	// From end to end: there is a matching row in the queue, Vector did not load -> 503, the row stays in the queue.
	mgr, repo := pipelineTestManager(t)
	ctx := context.Background()
	if err := repo.Conn.Exec(ctx, `INSERT INTO unparsed_logs_queue (event_time, source, raw_payload) VALUES (now(), 's', 'acmeaudit user=a')`); err != nil {
		t.Fatal(err)
	}
	mgr.lastReload.Store(time.Now().UnixNano())
	mgr.vectorReloaded = func(context.Context, time.Time) (bool, error) {
		return false, fmt.Errorf("Vector yeni yapılandırmayı yükleyemedi")
	}
	rec := httptest.NewRecorder()
	mgr.ReprocessHandler(rec, httptest.NewRequest(http.MethodPost, "/api/v1/system/policies/reprocess", strings.NewReader(`{"pattern":"acmeaudit","policy_type":"PARSER_RULE"}`)))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("503 bekleniyordu: %d %s", rec.Code, rec.Body.String())
	}
	if n := countOf(t, repo, "unparsed_logs_queue"); n != 1 {
		t.Fatalf("satır kuyrukta kalmalı: %d", n)
	}
}
