// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	_ "github.com/lib/pq"
	"github.com/qubesight/control-plane/internal/testutil"
)

func newTestAudit(t *testing.T) (*AuditService, *sql.DB) {
	t.Helper()
	db := testutil.Postgres(t)
	return NewAuditService(func() *sql.DB { return db }), db
}

func TestAuditRecordListVerify(t *testing.T) {
	svc, _ := newTestAudit(t)
	ctx := context.Background()
	for i := 0; i < 12; i++ {
		_, err := svc.Record(ctx, AuditEvent{Category: AuditCatAuth, Action: "login_success", Actor: fmt.Sprintf("user%d", i%3), ActorRole: "admin",
			SourceIP: "10.0.0.1", Details: map[string]any{"n": i, "f": 1.5, "nested": map[string]any{"k": "v"}, "list": []string{"a", "b"}}})
		if err != nil {
			t.Fatal(err)
		}
	}
	_, _ = svc.Record(ctx, AuditEvent{Category: AuditCatAuth, Action: "login_failed", Outcome: "failure", Actor: "mallory", SourceIP: "1.2.3.4"})
	_, _ = svc.Record(ctx, AuditEvent{Category: AuditCatConfig, Action: "setting_changed", Actor: "user1", TargetType: "smtp", TargetID: "main", HTTPMethod: "PUT", HTTPPath: "/api/v1/settings", HTTPStatus: 200})

	evs, total, err := svc.List(ctx, AuditFilter{Limit: 5})
	if err != nil || total != 14 || len(evs) != 5 || evs[0].Seq != 14 {
		t.Fatalf("list: total=%d n=%d err=%v", total, len(evs), err)
	}
	if evs[0].Signature == "" || evs[0].KeyID == "" || evs[0].RowHash == "" {
		t.Fatal("imza/hash yok")
	}
	_, total, _ = svc.List(ctx, AuditFilter{Actors: []string{"mallory"}})
	if total != 1 {
		t.Fatalf("aktör süzgeci: %d", total)
	}
	_, total, _ = svc.List(ctx, AuditFilter{Q: "smtp"})
	if total != 1 {
		t.Fatalf("serbest arama: %d", total)
	}
	_, total, _ = svc.List(ctx, AuditFilter{Categories: []string{AuditCatAuth}, Outcomes: []string{"failure"}})
	if total != 1 {
		t.Fatalf("kategori+sonuç süzgeci: %d", total)
	}
	res, err := svc.Verify(ctx, 0, 0)
	if err != nil || !res.OK || res.Checked != 14 || res.Signatures != 14 {
		t.Fatalf("sağlam zincir doğrulanamadı: %+v %v", res, err)
	}
	// Partial verification (a middle range) must work too.
	res, err = svc.Verify(ctx, 5, 9)
	if err != nil || !res.OK || res.Checked != 5 {
		t.Fatalf("kısmi doğrulama: %+v %v", res, err)
	}
	sum, err := svc.Summary(ctx)
	if err != nil || sum.Total != 14 || sum.HeadSeq != 14 || sum.FailedLogin != 1 || sum.ByCategory[AuditCatAuth] != 13 {
		t.Fatalf("özet: %+v %v", sum, err)
	}
}

func TestAuditAppendOnlyAndTamperDetection(t *testing.T) {
	svc, db := newTestAudit(t)
	ctx := context.Background()
	for i := 0; i < 8; i++ {
		if _, err := svc.Record(ctx, AuditEvent{Category: AuditCatAccount, Action: "user_created", Actor: "accessmgr", TargetID: fmt.Sprint(i)}); err != nil {
			t.Fatal(err)
		}
	}
	// 1) UPDATE/DELETE/TRUNCATE with normal privilege is blocked by the trigger (including the owner role).
	for _, stmt := range []string{`UPDATE audit_events SET actor = 'x' WHERE seq = 3`, `DELETE FROM audit_events WHERE seq = 3`, `TRUNCATE audit_events`} {
		if _, err := db.ExecContext(ctx, stmt); err == nil || !strings.Contains(err.Error(), "append-only") {
			t.Fatalf("%q engellenmedi: %v", stmt, err)
		}
	}
	// 2) If an attacker disables the trigger and changes content the chain catches it.
	mustExec := func(q string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	mustExec(`ALTER TABLE audit_events DISABLE TRIGGER USER`)
	mustExec(`UPDATE audit_events SET actor = 'someone-else' WHERE seq = 4`)
	mustExec(`ALTER TABLE audit_events ENABLE TRIGGER USER`)
	res, err := svc.Verify(ctx, 0, 0)
	if err != nil || res.OK || res.FirstBad != 4 || !strings.Contains(res.Reason, "değiştirilmiş") {
		t.Fatalf("içerik değişikliği yakalanmadı: %+v %v", res, err)
	}
	// undo (make it sound again): restore the original value
	mustExec(`ALTER TABLE audit_events DISABLE TRIGGER USER`)
	mustExec(`UPDATE audit_events SET actor = 'accessmgr' WHERE seq = 4`)
	if res, _ = svc.Verify(ctx, 0, 0); !res.OK {
		t.Fatalf("geri alınan zincir sağlam olmalı: %+v", res)
	}
	// 3) Record deletion: a sequence gap
	mustExec(`DELETE FROM audit_events WHERE seq = 5`)
	mustExec(`ALTER TABLE audit_events ENABLE TRIGGER USER`)
	res, _ = svc.Verify(ctx, 0, 0)
	if res.OK || !strings.Contains(res.Reason, "boşluğu") || res.FirstBad != 6 {
		t.Fatalf("silme yakalanmadı: %+v", res)
	}
	// 4) Deletion of the trailing records is not visible in the signature chain but is tracked in the head hash/counter summary (head_seq):
	// since Summary.HeadSeq is forwarded to external systems (syslog) it is comparable.
	sum, _ := svc.Summary(ctx)
	if sum.HeadSeq != 8 {
		t.Fatalf("head seq %d", sum.HeadSeq)
	}
}

func TestAuditRuntimeRoleCannotModify(t *testing.T) {
	svc, db := newTestAudit(t)
	ctx := context.Background()
	if _, err := svc.Record(ctx, AuditEvent{Category: AuditCatSystem, Action: "boot"}); err != nil {
		t.Fatal(err)
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `SET ROLE qubesight_app`); err != nil {
		t.Skipf("qubesight_app rolüne geçilemedi (%v); yetki testi atlandı", err)
	}
	defer conn.ExecContext(ctx, `RESET ROLE`)
	for _, stmt := range []string{`UPDATE audit_events SET actor = 'x'`, `DELETE FROM audit_events`, `TRUNCATE audit_events`} {
		if _, err := conn.ExecContext(ctx, stmt); err == nil || !strings.Contains(err.Error(), "permission denied") {
			t.Fatalf("runtime rolü %q çalıştırabildi: %v", stmt, err)
		}
	}
	if _, err := conn.ExecContext(ctx, `SELECT count(*) FROM audit_events`); err != nil {
		t.Fatalf("runtime rolü okuyabilmeli: %v", err)
	}
}

func TestAuditConcurrentRecordsStayChained(t *testing.T) {
	svc, _ := newTestAudit(t)
	ctx := context.Background()
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if _, err := svc.Record(ctx, AuditEvent{Category: AuditCatConfig, Action: "concurrent", Actor: fmt.Sprintf("u%d", i)}); err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	res, err := svc.Verify(ctx, 0, 0)
	if err != nil || !res.OK || res.Checked != 40 {
		t.Fatalf("eşzamanlı yazımlar zinciri bozdu: %+v %v", res, err)
	}
}

func TestAuditValidationAndDetailsRoundTrip(t *testing.T) {
	svc, _ := newTestAudit(t)
	ctx := context.Background()
	if _, err := svc.Record(ctx, AuditEvent{Category: "", Action: "x"}); err == nil {
		t.Fatal("kategorisiz kayıt kabul edildi")
	}
	long := strings.Repeat("a", 500)
	ev, err := svc.Record(ctx, AuditEvent{Category: AuditCatConfig, Action: "x", UserAgent: long, HTTPPath: long, Details: map[string]any{"big": 12345678901234, "u": uint64(18446744073709551615), "t": time.Unix(0, 0), "b": true, "nil": nil}})
	if err != nil {
		t.Fatal(err)
	}
	if len(ev.UserAgent) != 255 || len(ev.HTTPPath) != 255 {
		t.Fatalf("uzunluk kırpılmadı: %d %d", len(ev.UserAgent), len(ev.HTTPPath))
	}
	if res, _ := svc.Verify(ctx, 0, 0); !res.OK {
		t.Fatalf("ayrıntı gidiş-dönüşü hash'i bozdu: %+v", res)
	}
}

func TestAuditServiceWithoutDatabase(t *testing.T) {
	svc := NewAuditService(func() *sql.DB { return nil })
	if _, err := svc.Record(context.Background(), AuditEvent{Category: "a", Action: "b"}); err != ErrAuditUnavailable {
		t.Fatalf("veritabanı yokken hata beklenirdi: %v", err)
	}
	svc.RecordBestEffort(context.Background(), AuditEvent{Category: "a", Action: "b"})
	if n, _ := svc.FailureCount(); n != 1 {
		t.Fatalf("hata sayacı: %d", n)
	}
}

func TestAuditAsyncQueueBatchesAndKeepsChain(t *testing.T) {
	svc, _ := newTestAudit(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc.Start(ctx)
	started := time.Now()
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				svc.Enqueue(AuditEvent{Category: AuditCatConfig, Action: "queued", Actor: fmt.Sprintf("g%d", g), TargetID: fmt.Sprint(i)})
			}
		}(g)
	}
	wg.Wait()
	enqueueTook := time.Since(started)
	if enqueueTook > 500*time.Millisecond {
		t.Fatalf("Enqueue bloklamamalı: %v", enqueueTook)
	}
	fctx, fcancel := context.WithTimeout(ctx, 60*time.Second)
	defer fcancel()
	if err := svc.Flush(fctx); err != nil {
		t.Fatal(err)
	}
	res, err := svc.Verify(ctx, 0, 0)
	if err != nil || !res.OK || res.Checked != 400 {
		t.Fatalf("kuyruklu yazımlar: %+v %v", res, err)
	}
	if n, _ := svc.FailureCount(); n != 0 {
		t.Fatalf("yazma hatası: %d", n)
	}
}

// 2.0.115 N2: while the database is temporarily not writable (PostgreSQL failover) records are not dropped, they wait in the retry queue and are written when the database
// returns; there is no alarm unless the wait grows long, if it does a "cannot write" alarm states the waiting count, the loss counter stays 0.
func TestAuditKeepsRecordsWhileTheDatabaseIsTemporarilyUnwritable(t *testing.T) {
	good := testutil.Postgres(t)
	dead, err := sql.Open("postgres", "postgres://nobody:x@127.0.0.1:1/none?sslmode=disable&connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dead.Close() })
	var up atomic.Bool
	svc := NewAuditService(func() *sql.DB {
		if up.Load() {
			return good
		}
		return dead
	})
	// let the signing key be ready (like a service that was running before the failover)
	if _, err := svc.Record(context.Background(), AuditEvent{Category: AuditCatConfig, Action: "before"}); err == nil {
		// cannot be written with dead: the call above must fail; load the key with the good database
		t.Fatal("kapalı veritabanına yazılamamalı")
	}
	up.Store(true)
	if _, err := svc.Record(context.Background(), AuditEvent{Category: AuditCatConfig, Action: "warm"}); err != nil {
		t.Fatal(err)
	}
	up.Store(false)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc.Start(ctx)
	for i := 0; i < 5; i++ {
		svc.Enqueue(AuditEvent{Category: AuditCatAuth, Action: "during_outage", TargetID: fmt.Sprint(i)})
	}
	svc.RecordBestEffort(ctx, AuditEvent{Category: AuditCatAuth, Action: "during_outage_sync", TargetID: "s"})
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if q, _ := svc.AuditBacklog(); q == 6 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if q, since := svc.AuditBacklog(); q != 6 || since.IsZero() {
		t.Fatalf("6 kayıt bekleyişte olmalı: %d", q)
	}
	if n, _ := svc.FailureCount(); n != 0 {
		t.Fatalf("geçici hatada kayıt atılmamalı: %d", n)
	}
	up.Store(true)
	fctx, fcancel := context.WithTimeout(ctx, 30*time.Second)
	defer fcancel()
	if err := svc.Flush(fctx); err != nil {
		t.Fatalf("kayıtlar veritabanı dönünce yazılmalı: %v", err)
	}
	if q, _ := svc.AuditBacklog(); q != 0 {
		t.Fatalf("kuyruk boşalmalı: %d", q)
	}
	res, err := svc.Verify(ctx, 0, 0)
	if err != nil || !res.OK || res.Checked != 7 { // warm + 6
		t.Fatalf("zincir: %+v %v", res, err)
	}
	if n, _ := svc.FailureCount(); n != 0 {
		t.Fatalf("kayıp sayacı: %d", n)
	}
}

// An invalid record does not drop the valid ones in the same batch write; only it is dropped and counted.
func TestAuditInvalidEventDoesNotDropItsBatchNeighbours(t *testing.T) {
	svc, _ := newTestAudit(t)
	svc.flushBatch(context.Background(), []AuditEvent{{Category: AuditCatAuth, Action: "ok1"}, {Category: "", Action: ""}, {Category: AuditCatAuth, Action: "ok2"}})
	if res, _ := svc.Verify(context.Background(), 0, 0); res.Checked != 2 {
		t.Fatalf("geçerli iki kayıt yazılmalı: %+v", res)
	}
	if n, _ := svc.FailureCount(); n != 1 {
		t.Fatalf("yalnız geçersiz olan atılmalı: %d", n)
	}
}

// The export cursor (starts with AfterSeq: -1) goes in ascending order from the first page; the default list stays newest first.
func TestAuditListOrderExportCursor(t *testing.T) {
	cases := []struct {
		f    AuditFilter
		want string
	}{
		{AuditFilter{}, "DESC"},
		{AuditFilter{Desc: true}, "DESC"},
		{AuditFilter{AfterSeq: -1}, "ASC"},
		{AuditFilter{AfterSeq: 1000}, "ASC"},
		{AuditFilter{AfterSeq: 1000, Desc: true}, "DESC"},
	}
	for _, c := range cases {
		if got := auditListOrder(c.f); got != c.want {
			t.Errorf("%+v: sıra %s, beklenen %s", c.f, got, c.want)
		}
	}
}
