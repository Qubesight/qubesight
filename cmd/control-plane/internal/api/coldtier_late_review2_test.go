// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lib/pq"
	"github.com/qubesight/control-plane/internal/auth"

	"github.com/qubesight/control-plane/internal/coldtier"
)

// Tests of the fixes from the second independent review (coldtier-review2.md N1..N10). Principle -> test:
//   N1 fencing/failover (production Start path): ProductionStartPath*, SourceIsRebuiltAfterTheSlotIsReserved
//   N2 block-scoped comparison: BlockScopedCompare*
//   N3 set pinning, timeout, atomic copy: AckPinsTheSet*, AckExpires*, AckDuplicateRequestIsAtomic, AckBudget*
//   N4 day re-verification after approval, a block with no transfer record: AckClosesDayViolation*, RowsBeforeFirstExportedBlock*
//   N5 "Seal without N rows": SealWithoutRows*
//   N6/N7 heal_error clearing, no backoff: HealErrorClears*, IncompleteHealDoesNotBackOff
//   N8 record key: RecordKey*
//   N9 wait alarm: HoldAlarm*
//   N10 purged late file, void retry, two languages, note, earlier build objects: Purged*, Void*, Bilingual*, AckNote*, EarlierBuild*

// ---- helpers ----

// startRunner runs the production Start loop (clusterTryLockFenced + runOnce) with a separate ColdTierService; the same PostgreSQL/ClickHouse/store.
func (e lateEnv) newRunner(t *testing.T, node string, now time.Time) *ColdTierService {
	t.Helper()
	a := NewAssurance(e.gm)
	s := a.ColdTier
	s.now = func() time.Time { return now }
	s.node = node
	return s
}

// bulkRows inserts n rows with one statement: received_at = recvBase + (i % spreadSec) s; event time = tsBase + i s.
func (e coldEnv) bulkRows(t *testing.T, n int, tsBase, recvBase time.Time, spreadSec int, tag string) {
	t.Helper()
	q := fmt.Sprintf(`INSERT INTO global_db_activity_logs (log_id, received_at, log_source, sql_timestamp, client_ip, server_ip, db_user, sql_query, request_type, source, product)
		SELECT generateUUIDv4(), fromUnixTimestamp64Milli(%d + (number %% %d) * 1000 + intDiv(number, %d)), 'x', fromUnixTimestamp64Milli(%d + number * 1000), '10.0.0.1', '10.0.0.9', '%s', 'SELECT 1', 'DB_SQL', 'syslog', 'Oracle' FROM numbers(%d)`,
		recvBase.UnixMilli(), spreadSec, spreadSec, tsBase.UnixMilli(), tag, n)
	if err := e.gm.Repo.Conn.Exec(e.ctx, q); err != nil {
		t.Fatal(err)
	}
}

func (e coldEnv) accept(role auth.Role, body any) *httptest.ResponseRecorder {
	b, _ := json.Marshal(body)
	r := httptest.NewRequest(http.MethodPost, "/api/v1/assurance/coldtier/late/accept", bytes.NewReader(b))
	r = r.WithContext(auth.ContextWithUser(r.Context(), &auth.User{Username: testActor, Role: role}))
	rec := httptest.NewRecorder()
	e.a.handleColdLateAccept(rec, r)
	return rec
}

// lateFileTuples is the row count and the unique (log_id, received_at) count of all late files (not purged).
func (e coldEnv) lateFileTuples(t *testing.T) (int64, int64) {
	t.Helper()
	var files []string
	rows, err := e.s.db().QueryContext(e.ctx, `SELECT block_start, days FROM cold_blocks WHERE kind IN ('late', 'latef') AND rows > 0 AND purged_at IS NULL`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var bs time.Time
		var ds pq.StringArray
		_ = rows.Scan(&bs, &ds)
		files = append(files, coldFilesGlob("late", bs.UTC(), []string(ds)))
	}
	rows.Close()
	if len(files) == 0 {
		return 0, 0
	}
	cols, _ := loadColdColumns(e.ctx, e.s)
	var n, u uint64
	q := fmt.Sprintf("SELECT count(), uniqExact(log_id, received_at) FROM %s SETTINGS %s", coldUnionSource(e.st, files, cols), coldParquetLoose)
	if err := e.gm.Repo.Conn.QueryRow(e.ctx, q).Scan(&n, &u); err != nil {
		t.Fatal(err)
	}
	return int64(n), int64(u)
}

func waitUntil(t *testing.T, what string, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("zaman aşımı: %s", what)
}

// logCapture collects the log output for the duration of the test.
type logCapture struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logCapture) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}
func (l *logCapture) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.buf.String() }

func captureLog(t *testing.T) *logCapture {
	t.Helper()
	lc := &logCapture{}
	orig := log.Writer()
	log.SetOutput(io.MultiWriter(orig, lc))
	t.Cleanup(func() { log.SetOutput(orig) })
	return lc
}

// ---- N1: production Start path, PostgreSQL failover ----

// Two runners run with the PRODUCTION Start loop (clusterTryLockFenced, fenced round). While the runner holding the lock is writing a late file its session is
// terminated with pg_terminate_backend (PostgreSQL failover / network outage); the other takes the lock and continues the completion. Expected: no duplicate (log_id, received_at) in the late files, the old runner
// stops writing (after the new owner's lock none of the old runner's slots is recorded), the day is sealed in full.
func TestColdTierProductionStartPathFencesAfterPostgresFailover(t *testing.T) {
	oldSlice, oldTick := coldLateSliceRows, coldTickEvery
	coldLateSliceRows, coldTickEvery = 2, 150*time.Millisecond
	t.Cleanup(func() { coldLateSliceRows, coldTickEvery = oldSlice, oldTick })
	e := newLateEnv(t)
	e.lateTestRows(t, 3, e.old, e.old.Add(time.Minute), "A")
	e.setNow(e.old.Add(3 * time.Hour))
	e.tick(t)
	e.verifyAround(t, e.b)
	e.lateTestRows(t, 9, e.old.Add(time.Hour), e.old.Add(2*time.Minute), "B")
	now := e.old.Add(72 * time.Hour)
	e.setNow(now)
	e.setExportedAt(t, "blk", e.b, now.Add(-time.Hour))
	lc := captureLog(t)

	sA, sB := e.newRunner(t, "node-A", now), e.newRunner(t, "node-B", now)
	var after atomic.Int32
	var killed atomic.Bool
	var holderNode atomic.Value
	var inflight atomic.Value // the slots the old runner was writing at the moment of killing
	lateTestHook = func(stage string) error {
		if stage != "after-file" {
			return nil
		}
		n := after.Add(1)
		if n != 2 || !killed.CompareAndSwap(false, true) {
			return nil
		}
		// The second slice's file was written (the first is recorded): kill the session of the runner holding the lock.
		holder, other, name := sA, sB, "node-A"
		if sA.currentFence() == nil {
			holder, other, name = sB, sA, "node-B"
		}
		holderNode.Store(name)
		fl := holder.currentFence()
		if fl == nil || fl.conn == nil {
			t.Error("kilidi tutan çalıştırıcı bulunamadı")
			return nil
		}
		var pid int
		if err := fl.conn.QueryRowContext(e.ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
			t.Error(err)
			return nil
		}
		var offs []int
		if rows, err := e.s.db().QueryContext(e.ctx, `SELECT off_ms FROM cold_late_slots WHERE reserved_by = $1 AND state = 'writing'`, name); err == nil {
			for rows.Next() {
				var o int
				if rows.Scan(&o) == nil {
					offs = append(offs, o)
				}
			}
			rows.Close()
		}
		inflight.Store(offs)
		if _, err := e.s.db().ExecContext(e.ctx, `SELECT pg_terminate_backend($1)`, pid); err != nil {
			t.Error(err)
			return nil
		}
		// Wait until the other runner takes the lock and records a late slice (at most 30 s), then the old runner continues where it left off.
		var base int64
		_ = e.s.db().QueryRowContext(e.ctx, `SELECT count(*) FROM cold_late_completions`).Scan(&base)
		cctx, cancel := context.WithTimeout(e.ctx, 30*time.Second)
		defer cancel()
		for cctx.Err() == nil {
			var cur int64
			_ = e.s.db().QueryRowContext(cctx, `SELECT count(*) FROM cold_late_slots WHERE reserved_by <> $1 AND state = 'committed'`, name).Scan(&cur)
			if cur > 0 && other.currentFence() != nil {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		return nil
	}
	t.Cleanup(func() { lateTestHook = nil })
	rctx, cancel := context.WithCancel(e.ctx)
	sA.Start(rctx)
	sB.Start(rctx)
	waitUntil(t, "gün mühürlenmeli", 90*time.Second, func() bool {
		n, rows := e.dayBatches(t, e.day)
		return n >= 1 && rows == 12
	})
	cancel()
	time.Sleep(500 * time.Millisecond)
	if !killed.Load() {
		t.Fatal("yük devri hiç simüle edilmedi")
	}
	name, _ := holderNode.Load().(string)
	if n, u := e.lateFileTuples(t); n != 9 || u != 9 {
		t.Fatalf("geç dosyalarda %d satır %d tekil (9/9 beklenir): yük devrinden sonra yinelenen satır var", n, u)
	}
	if rows, uniq := e.coldRowsOfDay(t, e.day); rows != 12 || uniq != 12 {
		t.Fatalf("gün: %d satır %d tekil log_id", rows, uniq)
	}
	// Invariant (independent of timing): when the lock is killed the slot the old runner was writing is NEVER recorded (fencing); the new owner counts it as abandoned. The old runner may LEGITIMATELY retake the lock
	// in later rounds and record other slots: so what is tested is the fate of the in-flight slot, not the "total number of recorded slots".
	offs, _ := inflight.Load().([]int)
	if len(offs) == 0 {
		t.Fatal("öldürme anında uçuşta yuva bulunamadı: test yük devrini simüle edemedi")
	}
	for _, o := range offs {
		var st string
		if err := e.s.db().QueryRowContext(e.ctx, `SELECT state FROM cold_late_slots WHERE base_start = $1 AND late_kind = 'late' AND off_ms = $2`, e.b, o).Scan(&st); err != nil || st == "committed" {
			t.Fatalf("kilidi yitiren çalıştırıcının uçuştaki yuvası (%s, %d ms) kaydedilmemeli: durum %q %v", name, o, st, err)
		}
	}
	if !strings.Contains(lc.String(), "no longer held") && !strings.Contains(lc.String(), "artık tutulmuyor") {
		t.Fatalf("eski çalıştırıcı kilidi yitirdiğini bildirmeli:\n%s", lc.String())
	}
}

// After the slot is RESERVED the locked source is rebuilt: if another runner locked the same rows between the slot reservation and the source build this runner does not write them again.
func TestColdTierSourceIsRebuiltAfterTheSlotIsReserved(t *testing.T) {
	oldSlice := coldLateSliceRows
	coldLateSliceRows = 2
	t.Cleanup(func() { coldLateSliceRows = oldSlice })
	e := newLateEnv(t)
	e.lateTestRows(t, 2, e.old, e.old.Add(time.Minute), "A")
	e.setNow(e.old.Add(3 * time.Hour))
	e.tick(t)
	e.verifyAround(t, e.b)
	e.lateTestRows(t, 6, e.old.Add(time.Hour), e.old.Add(2*time.Minute), "B")
	e.setNow(e.old.Add(72 * time.Hour))
	e.setExportedAt(t, "blk", e.b, e.s.now().Add(-time.Hour))
	st, _ := coldtier.Open(e.cfg)
	mk := func(node string) *coldExporter {
		ex, err := newColdExporter(e.ctx, e.s, e.cfg, st)
		if err != nil {
			t.Fatal(err)
		}
		ex.node = node
		return ex
	}
	a, b := mk("A"), mk("B")
	var fired atomic.Bool
	var bRes healResult
	lateTestHook = func(stage string) error {
		// Only on the first call (A's slot reserved, its source not yet built) B does the whole completion; B's own calls do not re-enter.
		if stage == "slot-reserved" && fired.CompareAndSwap(false, true) {
			var err error
			bRes, err = b.healBlock(e.ctx, lateScope{Kind: "blk", Block: e.b}, lateModeAuto, 0, "system", 0, time.Now().Add(time.Minute))
			if err != nil {
				t.Error(err)
			}
		}
		return nil
	}
	t.Cleanup(func() { lateTestHook = nil })
	res, err := a.healBlock(e.ctx, lateScope{Kind: "blk", Block: e.b}, lateModeAuto, 0, "system", 0, time.Now().Add(time.Minute))
	if err != nil {
		t.Fatalf("A: %v", err)
	}
	if bRes.Written != 6 || res.Written != 0 {
		t.Fatalf("B yazdı %d, A yazdı %d (B 6, A 0 beklenir: A'nın kaynağı yuvadan sonra yeniden kurulmalı)", bRes.Written, res.Written)
	}
	if n, u := e.lateFileTuples(t); n != 6 || u != 6 {
		t.Fatalf("geç dosyalar %d / %d tekil", n, u)
	}
}

// ---- N2: block-scoped comparison does not load a large sealed day ----

// ---- N3: the approval pins the SET ----

// If N rows are replaced with N other rows between approval and execution (the count is the same) the execution is REJECTED; nothing is locked.
func TestColdTierAckPinsTheSetNotTheCount(t *testing.T) {
	e := newLateEnv(t)
	e.sealedShortDay(t, 2)
	e.verifyAround(t, e.b)
	vs := e.openViolations(t)
	if len(vs) == 0 || vs[0].Digest == "" || vs[0].Extra != 2 {
		t.Fatalf("ihlal özeti kayıtlı olmalı: %+v", vs)
	}
	var dayViol ColdViolation
	for _, v := range vs {
		if v.Kind == "day" {
			dayViol = v
		}
	}
	rec := e.complete(auth.RoleAdmin, map[string]any{"scope": "day", "day": e.day, "expected_rows": 2, "expected_digest": dayViol.Digest, "note": "onay"})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("onay: %d %s", rec.Code, rec.Body.String())
	}
	// Between display and execution: two fake rows are deleted, two other rows with the same COUNT are added.
	if err := e.mutate(t, `ALTER TABLE global_db_activity_logs DELETE WHERE db_user = 'B' SETTINGS mutations_sync = 2`); err != nil {
		t.Fatal(err)
	}
	e.lateTestRows(t, 2, e.old.Add(2*time.Hour), e.old.Add(2*time.Minute), "SWAPPED")
	err := e.s.tick(e.ctx, e.cfg)
	if err == nil || !strings.Contains(locOfErr(err).EN, "not the approved one") {
		t.Fatalf("satır takası reddedilmeli: %v", err)
	}
	if n, _ := e.completions(t, ""); n != 0 {
		t.Fatalf("takas edilen satırlar kilitlenmemeli: %d kayıt", n)
	}
	a, _ := e.s.loadAck(e.ctx, 1)
	if a == nil || a.Status != "failed" || a.ErrorEN == "" || a.Error == a.ErrorEN {
		t.Fatalf("istek başarısız olmalı ve iki dilde söylemeli: %+v", a)
	}
	if n, rows := e.dayBatches(t, e.day); n != 1 || rows != 3 {
		t.Fatalf("gün değişmemeli: %d %d", n, rows)
	}
	if vs := e.openViolations(t); len(vs) == 0 {
		t.Fatal("ihlal açık kalmalı")
	}
	if len(auditActions(t, e.a, "cold_late_completion_failed")) != 1 {
		t.Fatal("başarısızlık denetim izine yazılmalı")
	}
}

// If the digest the client showed differs from the recorded digest the request is never written.
func TestColdTierAckRejectsADifferentDisplayedSet(t *testing.T) {
	e := newLateEnv(t)
	e.sealedShortDay(t, 2)
	e.verifyAround(t, e.b)
	rec := e.complete(auth.RoleAdmin, map[string]any{"scope": "day", "day": e.day, "expected_rows": 2, "expected_digest": "2:0000000000000001:0000000000000002", "note": "onay"})
	if rec.Code != http.StatusConflict {
		t.Fatalf("farklı özet reddedilmeli: %d %s", rec.Code, rec.Body.String())
	}
	var n int
	_ = e.s.db().QueryRowContext(e.ctx, `SELECT count(*) FROM cold_late_acks`).Scan(&n)
	if n != 0 {
		t.Fatalf("istek yazılmamalı: %d", n)
	}
}

// An approval request that never started lapses after 24 hours (an old screen's approval does not run later).
func TestColdTierAckExpiresAfter24Hours(t *testing.T) {
	e := newLateEnv(t)
	e.sealedShortDay(t, 2)
	e.verifyAround(t, e.b)
	vs := e.openViolations(t)
	var d string
	for _, v := range vs {
		if v.Kind == "day" {
			d = v.Digest
		}
	}
	if rec := e.complete(auth.RoleAdmin, map[string]any{"scope": "day", "day": e.day, "expected_rows": 2, "expected_digest": d, "note": "onay"}); rec.Code != http.StatusAccepted {
		t.Fatalf("onay: %d %s", rec.Code, rec.Body.String())
	}
	if _, err := e.s.db().ExecContext(e.ctx, `UPDATE cold_late_acks SET requested_at = $1`, e.s.now().Add(-25*time.Hour)); err != nil {
		t.Fatal(err)
	}
	e.tick(t)
	a, _ := e.s.loadAck(e.ctx, 1)
	if a == nil || a.Status != "expired" || a.Error == "" || a.ErrorEN == "" {
		t.Fatalf("istek düşmeli: %+v", a)
	}
	if n, _ := e.completions(t, ""); n != 0 {
		t.Fatalf("süresi dolan istek kilitlememeli: %d", n)
	}
	if len(auditActions(t, e.a, "cold_late_completion_expired")) != 1 {
		t.Fatal("süre aşımı denetim izine yazılmalı")
	}
	vs = e.openViolations(t)
	found := false
	for _, v := range vs {
		if v.Kind == "day" && v.AckStatus == "expired" && v.AckErrorEN != "" {
			found = true
		}
	}
	if !found {
		t.Fatalf("ihlal düşen isteği göstermeli: %+v", vs)
	}
	// Re-approval is possible.
	if rec := e.complete(auth.RoleAdmin, map[string]any{"scope": "day", "day": e.day, "expected_rows": 2, "expected_digest": d, "note": "yeniden"}); rec.Code != http.StatusAccepted {
		t.Fatalf("yeniden onay: %d %s", rec.Code, rec.Body.String())
	}
}

// Concurrent requests for the same scope: the partial unique index accepts only one.
func TestColdTierAckDuplicateRequestIsAtomic(t *testing.T) {
	e := newLateEnv(t)
	e.sealedShortDay(t, 2)
	e.verifyAround(t, e.b)
	var d string
	for _, v := range e.openViolations(t) {
		if v.Kind == "day" {
			d = v.Digest
		}
	}
	var wg sync.WaitGroup
	codes := make([]int, 8)
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			codes[i] = e.complete(auth.RoleAdmin, map[string]any{"scope": "day", "day": e.day, "expected_rows": 2, "expected_digest": d, "note": "eşzamanlı"}).Code
		}(i)
	}
	wg.Wait()
	acc, conf := 0, 0
	for _, c := range codes {
		switch c {
		case http.StatusAccepted:
			acc++
		case http.StatusConflict:
			conf++
		}
	}
	var n int
	_ = e.s.db().QueryRowContext(e.ctx, `SELECT count(*) FROM cold_late_acks`).Scan(&n)
	if acc != 1 || conf != 7 || n != 1 {
		t.Fatalf("yalnız biri kabul edilmeli: kodlar %v, kayıtlı istek %d", codes, n)
	}
}

// If the approved row count WOULD BE EXCEEDED it is rejected before any slice is locked (the count is checked BEFORE locking) and the budget is shared among the blocks of one run:
// in a two-block day approval a row added later to the second block means the FIRST block is not locked either.
func TestColdTierAckBudgetIsCheckedBeforeLockingAndSharedAcrossBlocks(t *testing.T) {
	e := newLateEnv(t)
	e.lateTestRows(t, 3, e.old, e.old.Add(time.Minute), "A")
	e.sealDay(t)
	b2 := e.old.Add(10*time.Minute + 30*time.Second)
	e.lateTestRows(t, 2, e.old.Add(2*time.Hour), e.old.Add(2*time.Minute), "F1")        // late rows into block 1
	e.lateTestRows(t, 2, e.old.Add(2*time.Hour+time.Minute), b2.Add(time.Minute), "F2") // late rows into block 2
	e.verifyAround(t, e.b)
	var d string
	var extra int64
	for _, v := range e.openViolations(t) {
		if v.Kind == "day" {
			d, extra = v.Digest, v.Extra
		}
	}
	if extra != 4 {
		t.Fatalf("gün ihlali 4 satır olmalı: %d", extra)
	}
	// Directly: budget 1, a 2-row block -> an error with nothing locked.
	ex, _ := newColdExporter(e.ctx, e.s, e.cfg, e.st)
	budget := int64(1)
	if _, err := ex.healBlockOpts(e.ctx, lateScope{Kind: "blk", Block: e.b, Day: e.day}, healOpts{Mode: lateModeAcknowledged, AckID: 0, Actor: testActor, Budget: &budget, Deadline: time.Now().Add(time.Minute)}); err == nil ||
		!strings.Contains(locOfErr(err).EN, "nothing was locked") {
		t.Fatalf("bütçe aşımı kilitlemeden reddedilmeli: %v", err)
	}
	if n, _ := e.completions(t, ""); n != 0 {
		t.Fatalf("bütçe aşımında kayıt kalmamalı: %d", n)
	}
	// Approval -> then one more row into the second block: the whole approval is rejected, the first block is not locked either.
	if rec := e.complete(auth.RoleAdmin, map[string]any{"scope": "day", "day": e.day, "expected_rows": 4, "expected_digest": d, "note": "iki blok"}); rec.Code != http.StatusAccepted {
		t.Fatalf("onay: %d %s", rec.Code, rec.Body.String())
	}
	e.lateTestRows(t, 1, e.old.Add(2*time.Hour+2*time.Minute), b2.Add(2*time.Minute), "F3")
	if err := e.s.tick(e.ctx, e.cfg); err == nil {
		t.Fatal("onay reddedilmeli")
	}
	if n, _ := e.completions(t, ""); n != 0 {
		t.Fatalf("kısmi kilit olmamalı (birinci blok da kilitlenmemeli): %d kayıt", n)
	}
}

// ---- N4: after approval the day is re-verified immediately; a block with no transfer record ----

// When the day approval completes the day check is refreshed in the SAME round (it does not wait for the rotating check) and the violation closes; even if the original block is purged: there is no block verification,
// the day check closes it. The administrator's note is copied to the persistent record and the locked object.
func TestColdTierAckClosesDayViolationImmediatelyEvenWhenOriginalBlockIsPurged(t *testing.T) {
	e := newLateEnv(t)
	e.sealedShortDay(t, 2)
	e.verifyAround(t, e.b)
	if _, err := e.s.db().ExecContext(e.ctx, `UPDATE cold_blocks SET purged_at = NOW() WHERE kind = 'blk' AND block_start = $1`, e.b); err != nil {
		t.Fatal(err)
	}
	d := e.dayDigest(t)
	rec := e.complete(auth.RoleAdmin, map[string]any{"scope": "day", "day": e.day, "expected_rows": 2, "expected_digest": d, "note": "kapanış notu"})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("onay: %d %s", rec.Code, rec.Body.String())
	}
	e.tick(t) // a SINGLE round: lock + refresh the day check
	a, _ := e.s.loadAck(e.ctx, 1)
	if a == nil || a.Status != "done" || a.Rows != 2 {
		t.Fatalf("onay tamamlanmalı: %+v", a)
	}
	if st := e.checkStatus(t, e.day); st != "ok" {
		t.Fatalf("gün denetimi aynı turda kapanmalı (dönen denetimi beklememeli): %s", st)
	}
	if vs := e.openViolations(t); len(vs) != 0 {
		t.Fatalf("açık ihlal kalmamalı: %+v", vs)
	}
	var note, key string
	if err := e.s.db().QueryRowContext(e.ctx, `SELECT note, object_key FROM cold_late_completions WHERE mode = 'acknowledged'`).Scan(&note, &key); err != nil || note != "kapanış notu" || key == "" {
		t.Fatalf("not kalıcı kayda kopyalanmalı: %q %q %v", note, key, err)
	}
	var obj lateRecordObject
	if ok, err := e.st.GetJSON(e.ctx, key, &obj); err != nil || !ok || obj.Note != "kapanış notu" || obj.Ack == nil || obj.Ack.Note != "kapanış notu" {
		t.Fatalf("kilitli kayıt nesnesi notu taşımalı: %+v %v %v", obj, ok, err)
	}
}

// blockViolation is the block's recorded violation (a merged block's violation is hidden inside the day check in the list; the record stays in cold_blocks).
func (e coldEnv) blockViolation(t *testing.T, kind string, b time.Time) *ColdViolation {
	t.Helper()
	var raw []byte
	if err := e.s.db().QueryRowContext(e.ctx, `SELECT violation FROM cold_blocks WHERE kind = $1 AND block_start = $2 AND violation IS NOT NULL`, kind, b).Scan(&raw); err != nil {
		return nil
	}
	var v ColdViolation
	if json.Unmarshal(raw, &v) != nil {
		return nil
	}
	return &v
}

func (e coldEnv) dayDigest(t *testing.T) string {
	t.Helper()
	for _, v := range e.openViolations(t) {
		if v.Kind == "day" {
			return v.Digest
		}
	}
	t.Fatal("açık gün ihlali yok")
	return ""
}

// (Fake) rows stamped BEFORE the first transferred block: there is no block record. The approval locks these rows, the request does not become "done" with 0 rows and the violation closes.
func TestColdTierRowsBeforeTheFirstExportedBlockCanBeAcknowledged(t *testing.T) {
	e := newLateEnv(t)
	e.lateTestRows(t, 3, e.old, e.old.Add(time.Minute), "A")
	e.sealDay(t)
	forgedBlock := coldtier.BlockStart(e.old.Add(-40 * time.Minute))
	e.lateTestRows(t, 2, e.old.Add(30*time.Minute), forgedBlock.Add(2*time.Minute), "BEFORE")
	e.verifyAround(t, e.b)
	d := e.dayDigest(t)
	var have bool
	_ = e.s.db().QueryRowContext(e.ctx, `SELECT EXISTS (SELECT 1 FROM cold_blocks WHERE block_start = $1)`, forgedBlock).Scan(&have)
	if have {
		t.Fatal("hazırlık: sahte satırların bloğunun kaydı olmamalı")
	}
	rec := e.complete(auth.RoleAdmin, map[string]any{"scope": "day", "day": e.day, "expected_rows": 2, "expected_digest": d, "note": "kayıtsız blok"})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("onay: %d %s", rec.Code, rec.Body.String())
	}
	e.tick(t)
	a, _ := e.s.loadAck(e.ctx, 1)
	if a == nil || a.Status != "done" || a.Rows != 2 {
		t.Fatalf("onay 2 satırla tamamlanmalı (0 satırla 'done' ve ihlal açık olmamalı): %+v", a)
	}
	var n int
	var bs time.Time
	if err := e.s.db().QueryRowContext(e.ctx, `SELECT count(*), min(block_start) FROM cold_late_completions WHERE mode = 'acknowledged' AND rows = 2`).Scan(&n, &bs); err != nil || n != 1 || !bs.UTC().Equal(forgedBlock) {
		t.Fatalf("kalıcı kayıt: %d %v %v", n, bs, err)
	}
	if st := e.checkStatus(t, e.day); st != "ok" {
		t.Fatalf("gün ihlali kapanmalı: %s", st)
	}
	if vs := e.openViolations(t); len(vs) != 0 {
		t.Fatalf("açık ihlal kalmamalı: %+v", vs)
	}
	if n, u := e.lateFileTuples(t); n != 2 || u != 2 {
		t.Fatalf("geç dosya %d / %d", n, u)
	}
}

// ---- N5: "Seal without N rows" ----

func (e lateEnv) outOfWindowForged(t *testing.T) {
	t.Helper()
	e.lateTestRows(t, 3, e.old, e.old.Add(time.Minute), "A")
	e.setNow(e.old.Add(3 * time.Hour))
	e.tick(t)
	e.verifyAround(t, e.b)
	e.setNow(e.old.Add(72 * time.Hour))
	e.setExportedAt(t, "blk", e.b, e.s.now().Add(-5*time.Hour))
	e.lateTestRows(t, 2, e.old.Add(time.Hour), e.old.Add(2*time.Minute), "FORGED")
	time.Sleep(1100 * time.Millisecond) // the next verification must start AFTER the part's modification second (hot_mod_at has second resolution)
	e.tick(t)                           // the day waits because of rows outside the window; the day violation is written to the record
	e.verifyAround(t, e.b)
}

func TestColdTierSealWithoutRowsDecisionIsRecordedAndMonthProceeds(t *testing.T) {
	e := newLateEnv(t)
	e.stopMerges(t)
	e.outOfWindowForged(t)
	if n, _ := e.dayBatches(t, e.day); n != 0 {
		t.Fatalf("pencere dışı satırlı gün mühürlenmemeli: %d", n)
	}
	var v ColdViolation
	for _, x := range e.openViolations(t) {
		if x.Kind == "day" {
			v = x
		}
	}
	if v.Extra != 2 || v.Digest == "" || !v.Acceptable || !v.Completable || len(v.Days) != 1 || v.Days[0] != e.day {
		t.Fatalf("gün ihlali (kabul edilebilir): %+v", v)
	}
	ok := map[string]any{"day": e.day, "expected_rows": 2, "expected_digest": v.Digest, "note": "test satırları, arşive girmemeli", "confirm": true}
	// Safeguards: administrator only, a note and explicit approval are mandatory, the digest/count are the same as shown.
	if rec := e.accept(auth.RoleAuditor, ok); rec.Code != http.StatusForbidden {
		t.Fatalf("yönetici dışı: %d", rec.Code)
	}
	for name, mut := range map[string]func(m map[string]any){
		"not yok":      func(m map[string]any) { m["note"] = " " },
		"onay yok":     func(m map[string]any) { m["confirm"] = false },
		"sayı farklı":  func(m map[string]any) { m["expected_rows"] = 3 },
		"özet farklı":  func(m map[string]any) { m["expected_digest"] = "2:0000000000000001:0000000000000002" },
		"geçersiz gün": func(m map[string]any) { m["day"] = "2026" },
	} {
		body := map[string]any{}
		for k, val := range ok {
			body[k] = val
		}
		mut(body)
		if rec := e.accept(auth.RoleAdmin, body); rec.Code < 400 {
			t.Fatalf("%s reddedilmeli: %d %s", name, rec.Code, rec.Body.String())
		}
	}
	if n := e.exceptionCount(t); n != 0 {
		t.Fatalf("reddedilen istekler karar bırakmamalı: %d", n)
	}
	rec := e.accept(auth.RoleAdmin, ok)
	if rec.Code != http.StatusCreated {
		t.Fatalf("karar: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.accept(auth.RoleAdmin, ok); rec.Code != http.StatusConflict {
		t.Fatalf("aynı küme için ikinci karar: %d", rec.Code)
	}
	if len(auditActions(t, e.a, "cold_late_rows_accepted_exception")) != 1 {
		t.Fatal("karar denetim izine yazılmalı")
	}
	// Decision PENDING: the quarantine is not locked, the decision is not valid (F4): verification does not count the rows as "known", the month is not dropped.
	if got := e.exceptionState(t, 1); got != exStatePending {
		t.Fatalf("karar önce bekleyen olmalı: %s", got)
	}
	if okd, _ := e.s.HotDropAllowed(e.ctx, e.cfg, e.old.Format("200601")); okd {
		t.Fatal("bekleyen karar ayı düşürmeyi açmamalı")
	}
	// The day is sealed WITHOUT these rows; the rows stay in the locked quarantine.
	e.resetBackoff(t)
	e.tick(t)
	if got := e.exceptionState(t, 1); got != exStateSealed {
		t.Fatalf("tur sonrası karar mühürlü olmalı: %s", got)
	}
	if n, rows := e.dayBatches(t, e.day); n != 1 || rows != 3 {
		t.Fatalf("gün 3 satırla (sahte satırlar olmadan) mühürlenmeli: %d dosya %d satır", n, rows)
	}
	if n, _ := e.completions(t, ""); n != 0 {
		t.Fatalf("kabul edilen satırlar kilitlenmemeli: %d kayıt", n)
	}
	run := e.verifyAround(t, e.b)
	if got := e.checkStatus(t, e.day); got != "ok" {
		t.Fatalf("gün denetimi ok olmalı (istisna kabul edildi): %s", got)
	}
	var detail string
	_ = e.s.db().QueryRowContext(e.ctx, `SELECT detail FROM cold_day_checks WHERE day = $1`, e.day).Scan(&detail)
	if !strings.Contains(detail, "yönetici kararı #1") || coldTextEN(detail) == "" {
		t.Fatalf("günün kaydı kabul edilen istisnayı söylemeli (iki dilde): %q / %q", detail, coldTextEN(detail))
	}
	// The violation is in the PERSISTENT record: in the verification output, in the status, as an object in the locked store, in the day query.
	if len(run.Exceptions) != 1 || run.Exceptions[0].Rows != 2 || run.Exceptions[0].Day != e.day || run.Exceptions[0].DecidedBy != testActor {
		t.Fatalf("doğrulama çıktısı istisnayı göstermeli: %+v", run.Exceptions)
	}
	st, _ := e.s.Status(e.ctx)
	if st.Late.ExceptionsTotal != 1 || st.Late.ExceptionRows != 2 || len(st.Late.Exceptions) != 1 {
		t.Fatalf("durum: %+v", st.Late)
	}
	xs, _ := e.s.lateExceptions(e.ctx, "", nil, 10, true)
	if len(xs) != 1 || xs[0].Violation == nil || xs[0].Violation.Extra != 2 || len(xs[0].Violation.Samples) == 0 || !xs[0].Sealed || xs[0].Note == "" || len(xs[0].Files) != 1 {
		t.Fatalf("kalıcı kayıt (ihlal + örnekler + karantina dosyası dahil): %+v", xs)
	}
	// In the locked store: the decision record (manifest) and the quarantine file, both locked; the manifest carries the digest of the rows, the file the rows themselves.
	var man quarantineManifest
	if found, err := e.st.GetJSON(e.ctx, quarantineManifestKey(xs[0].ID), &man); err != nil || !found || man.Rows != 2 || man.Digest != v.Digest || man.Violation == nil || len(man.Files) != 1 ||
		man.Files[0].Key != quarantineFileKey(xs[0].ID, 1) || quarantineFileKey(xs[0].ID, 1) != "late-exceptions/v1/1/rows.parquet" {
		t.Fatalf("kilitli depodaki karar kaydı: %+v %v %v", man, found, err)
	}
	for _, k := range []string{quarantineManifestKey(xs[0].ID), quarantineFileKey(xs[0].ID, 1)} {
		if mode, until, err := e.st.Retention(e.ctx, k); err != nil || mode != "COMPLIANCE" || until.Before(time.Now().Add(24*time.Hour)) {
			t.Fatalf("%s kilitli değil: %s %v %v", k, mode, until, err)
		}
	}
	if n, tags := e.quarantineContent(t, xs[0].ID); n != 2 || tags != "FORGED" {
		t.Fatalf("karantina dosyası sahte satırları taşımalı: %d satır, db_user=%q", n, tags)
	}
	if st, _ := e.s.Violations(e.ctx, 50); len(st) != 0 {
		// When the day is sealed the block-level violation is inside the day check (the merged block is hidden).
		t.Fatalf("açık ihlal kalmamalı (karar kayıtlı): %+v", st)
	}
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/assurance/coldtier/late?day="+e.day, nil)
	req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{Username: testActor, Role: auth.RoleAuditor}))
	e.a.handleColdLateList(rr, req)
	var listed struct {
		Exceptions []ColdLateException `json:"exceptions"`
	}
	if rr.Code != 200 || json.Unmarshal(rr.Body.Bytes(), &listed) != nil || len(listed.Exceptions) != 1 {
		t.Fatalf("günün kaydı istisnayı göstermeli: %d %s", rr.Code, rr.Body.String())
	}
	// The rows stay unlocked in the hot table (not taken into the archive); the month advances.
	if hot, cold := e.hotRows(t, e.old), int64(3); hot != 5 || cold != 3 {
		t.Fatalf("sahte satırlar sıcak tabloda kalmalı: %d", hot)
	}
	month := e.old.Format("200601")
	if okd, why := e.s.HotDropAllowed(e.ctx, e.cfg, month); !okd {
		t.Fatalf("ay ilerlemeli (düşürme izinli): %s", why)
	}
	// A row was added: ONLY the difference (1 row) becomes a violation; the old decision stays persistent. A decision can be made for a sealed day too (quarantine does not touch the archive record); the decision is again put into quarantine.
	e.lateTestRows(t, 1, e.old.Add(2*time.Hour), e.old.Add(3*time.Minute), "MORE")
	time.Sleep(1100 * time.Millisecond)
	e.verifyAround(t, e.b)
	if got := e.checkStatus(t, e.day); got != "violation" {
		t.Fatalf("küme değişince fark ihlal olmalı: %s", got)
	}
	if okd, _ := e.s.HotDropAllowed(e.ctx, e.cfg, month); okd {
		t.Fatal("açık ihlalde ay düşürülmemeli")
	}
	var v2 ColdViolation
	for _, x := range e.openViolations(t) {
		if x.Kind == "day" {
			v2 = x
		}
	}
	if v2.Extra != 1 || !v2.Acceptable {
		t.Fatalf("yalnız fark (1 satır) ihlal olmalı ve kabul edilebilir olmalı: %+v", v2)
	}
	rec = e.accept(auth.RoleAdmin, map[string]any{"day": e.day, "expected_rows": 1, "expected_digest": v2.Digest, "note": "bir satır daha", "confirm": true})
	if rec.Code != http.StatusCreated {
		t.Fatalf("mühürlü gün için ikinci karar: %d %s", rec.Code, rec.Body.String())
	}
	e.tick(t)
	time.Sleep(1100 * time.Millisecond)
	e.verifyAround(t, e.b)
	if got := e.checkStatus(t, e.day); got != "ok" {
		t.Fatalf("ikinci karardan sonra gün ok olmalı: %s", got)
	}
	if okd, why := e.s.HotDropAllowed(e.ctx, e.cfg, month); !okd {
		t.Fatalf("iki karar da mühürlü: ay ilerlemeli: %s", why)
	}
	if n := e.exceptionCount(t); n != 2 {
		t.Fatalf("iki karar kalıcı kalmalı: %d", n)
	}
	if tot := e.s.exceptionTotals(e.ctx); tot.ActiveRows != 3 || tot.ActiveCount != 2 || tot.PendingCount != 0 {
		t.Fatalf("çift sayım yok: toplam 3 satır / 2 karar olmalı: %+v", tot)
	}
}

func (e coldEnv) exceptionState(t *testing.T, id int64) string {
	t.Helper()
	var st string
	if err := e.s.db().QueryRowContext(e.ctx, `SELECT state FROM cold_late_exceptions WHERE id = $1`, id).Scan(&st); err != nil {
		t.Fatal(err)
	}
	return st
}

// quarantineContent: the row count and db_user values of the quarantine files (the whole of the decision) (that value if single type, otherwise "*").
func (e coldEnv) quarantineContent(t *testing.T, id int64) (int64, string) {
	t.Helper()
	xs, err := e.s.lateExceptions(e.ctx, "id = $1", []any{id}, 1, false)
	if err != nil || len(xs) != 1 {
		t.Fatalf("karar #%d: %v", id, err)
	}
	cols, _ := loadColdColumns(e.ctx, e.s)
	var keys []string
	for _, f := range xs[0].Files {
		keys = append(keys, f.Key)
	}
	var n uint64
	var users []string
	q := fmt.Sprintf("SELECT count(), arraySort(groupUniqArray(db_user)) FROM %s SETTINGS %s", coldUnionSource(e.st, keys, cols), coldParquetLoose)
	if err := e.gm.Repo.Conn.QueryRow(e.ctx, q).Scan(&n, &users); err != nil {
		t.Fatal(err)
	}
	if len(users) == 1 {
		return int64(n), users[0]
	}
	return int64(n), "*"
}

func (e coldEnv) exceptionCount(t *testing.T) int {
	t.Helper()
	var n int
	if err := e.s.db().QueryRowContext(e.ctx, `SELECT count(*) FROM cold_late_exceptions`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A decision can be made for a sealed day too: quarantine does not touch the archive record (the sealed daily file); the rows stay in the locked quarantine, the day becomes violation-free, the month can be dropped.
func TestColdTierSealWithoutRowsIsAllowedForSealedDaysAndLeavesTheDailyFileAlone(t *testing.T) {
	e := newLateEnv(t)
	e.stopMerges(t)
	e.sealedShortDay(t, 2)
	e.verifyAround(t, e.b)
	var v ColdViolation
	for _, x := range e.openViolations(t) {
		if x.Kind == "day" {
			v = x
		}
	}
	if !v.Acceptable || !v.Completable {
		t.Fatalf("mühürlü günün ihlali hem kabul edilebilir hem tamamlanabilir olmalı: %+v", v)
	}
	rec := e.accept(auth.RoleAdmin, map[string]any{"day": e.day, "expected_rows": 2, "expected_digest": v.Digest, "note": "x", "confirm": true})
	if rec.Code != http.StatusCreated {
		t.Fatalf("mühürlü gün: %d %s", rec.Code, rec.Body.String())
	}
	e.tick(t)
	if n, rows := e.dayBatches(t, e.day); n != 1 || rows != 3 {
		t.Fatalf("günlük dosya değişmemeli: %d dosya %d satır", n, rows)
	}
	time.Sleep(1100 * time.Millisecond)
	e.verifyAround(t, e.b)
	if got := e.checkStatus(t, e.day); got != "ok" {
		t.Fatalf("gün ihlalsiz olmalı: %s", got)
	}
	if n, tags := e.quarantineContent(t, 1); n != 2 || tags != "B" {
		t.Fatalf("karantina: %d %q", n, tags)
	}
	if okd, why := e.s.HotDropAllowed(e.ctx, e.cfg, e.old.Format("200601")); !okd {
		t.Fatalf("ay düşebilmeli: %s", why)
	}
}

// ---- N6/N7: heal_error ----

// The completion error appears in the block's record (in two languages) and opens an alarm; when the block is verified ok the error is deleted and the alarm resolved.
func TestColdTierHealErrorClearsWhenTheBlockVerifiesOkAndIsBilingual(t *testing.T) {
	e := newLateEnv(t)
	e.lateTestRows(t, 2, e.old, e.old.Add(time.Minute), "A")
	e.setNow(e.old.Add(3 * time.Hour))
	e.tick(t)
	e.verifyAround(t, e.b)
	e.lateTestRows(t, 1, e.old.Add(time.Hour), e.old.Add(5*time.Minute), "L")
	e.setExportedAt(t, "blk", e.b, e.s.now().Add(-time.Hour))
	e.verifyAround(t, e.b)
	lateTestHook = func(stage string) error {
		if strings.HasPrefix(stage, "heal:") {
			return errL("deneme hatası: depo yanıt vermiyor", "injected failure: the store does not answer")
		}
		return nil
	}
	t.Cleanup(func() { lateTestHook = nil })
	if err := e.s.tick(e.ctx, e.cfg); err == nil {
		t.Fatal("hata bildirilmeli")
	}
	var tr, en string
	if err := e.s.db().QueryRowContext(e.ctx, `SELECT heal_error, heal_error_en FROM cold_blocks WHERE kind = 'blk' AND block_start = $1`, e.b).Scan(&tr, &en); err != nil ||
		!strings.Contains(tr, "deneme hatası") || strings.Contains(tr, "injected") || !strings.Contains(en, "injected failure") || strings.Contains(en, "deneme") {
		t.Fatalf("hata iki dilde saklanmalı: %q / %q %v", tr, en, err)
	}
	st, _ := e.s.Status(e.ctx)
	found := false
	for _, is := range st.Late.Issues {
		if is.Scope == "block" && !is.Hold && strings.Contains(is.Message, "deneme hatası") && strings.Contains(is.MessageEN, "injected failure") {
			found = true
		}
	}
	if !found {
		t.Fatalf("hata durumda iki dilde görünmeli: %+v", st.Late.Issues)
	}
	alarm := false
	for _, m := range coldLagMatches(e.s, st, time.Hour) {
		if strings.HasPrefix(m.Fingerprint, "cold_lag|heal|block|") {
			alarm = true
			if !strings.Contains(m.Summary, "deneme hatası") || strings.Contains(m.Summary, "injected") || !strings.Contains(m.SummaryEN, "injected failure") || strings.Contains(m.SummaryEN, "deneme") {
				t.Fatalf("alarm özeti iki dilde ayrı olmalı: %q / %q", m.Summary, m.SummaryEN)
			}
		}
	}
	if !alarm {
		t.Fatal("alarm açılmalı")
	}
	// The rows leave the hot table (no completion): the block comes out ok in the ROTATING verification. The error is deleted, the alarm resolved (not only blocks that are completion candidates clear their error).
	lateTestHook = nil
	if err := e.mutate(t, `ALTER TABLE global_db_activity_logs DELETE WHERE db_user = 'L' SETTINGS mutations_sync = 2`); err != nil {
		t.Fatal(err)
	}
	e.verifyAround(t, e.b)
	if _, st := e.blockRows(t, coldtier.KindBlock, e.b); st != "ok" {
		t.Fatalf("blok ok doğrulanmalı: %s", st)
	}
	if err := e.s.db().QueryRowContext(e.ctx, `SELECT heal_error, heal_error_en FROM cold_blocks WHERE kind = 'blk' AND block_start = $1`, e.b).Scan(&tr, &en); err != nil || tr != "" || en != "" {
		t.Fatalf("blok ok doğrulanınca hata silinmeli: %q / %q %v", tr, en, err)
	}
	st, _ = e.s.Status(e.ctx)
	if len(st.Late.Issues) != 0 {
		t.Fatalf("hata durumdan kalkmalı: %+v", st.Late.Issues)
	}
	for _, m := range coldLagMatches(e.s, st, time.Hour) {
		if strings.HasPrefix(m.Fingerprint, "cold_lag|heal|block|") {
			t.Fatalf("alarm çözülmeli: %+v", m)
		}
	}
}

// Lab review (2.0.138, round 4): when the lock session is killed with pg_terminate_backend while a block is being completed the error does NOT COUNT as the block's error: heal_error / heal_tried_at is not written
// (the 10-minute backoff does not start), the round ends and the next round continues the completion immediately.
func TestColdTierLostLockDuringBlockHealIsNotRecordedAsTheBlocksErrorAndResumesAtOnce(t *testing.T) {
	e := newLateEnv(t)
	e.lateTestRows(t, 2, e.old, e.old.Add(time.Minute), "A")
	e.setNow(e.old.Add(3 * time.Hour))
	e.tick(t)
	e.verifyAround(t, e.b)
	e.lateTestRows(t, 3, e.old.Add(time.Hour), e.old.Add(5*time.Minute), "L")
	e.setExportedAt(t, "blk", e.b, e.s.now().Add(-time.Hour))
	e.verifyAround(t, e.b)
	pg := e.s.db()
	fl, got, err := clusterTryLockFenced(e.ctx, pg, lockColdTier+98)
	if err != nil || !got {
		t.Fatalf("kilit: %v %v", got, err)
	}
	defer fl.Release()
	killed := false
	lateTestHook = func(stage string) error {
		if !strings.HasPrefix(stage, "heal:") || killed {
			return nil
		}
		killed = true
		var pid int
		if err := fl.conn.QueryRowContext(e.ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
			t.Error(err)
			return nil
		}
		if _, err := pg.ExecContext(e.ctx, `SELECT pg_terminate_backend($1)`, pid); err != nil {
			t.Error(err)
		}
		return errors.New("driver: bad connection")
	}
	t.Cleanup(func() { lateTestHook = nil })
	e.s.setFence(fl)
	_ = e.s.tick(e.ctx, e.cfg) // the lock was lost: the round ends with an error or silently
	e.s.setFence(nil)
	if !killed {
		t.Fatal("tamamlama hiç denenmedi: test kilit yitirmeyi simüle edemedi")
	}
	var tr, en string
	var tried sql.NullTime
	if err := pg.QueryRowContext(e.ctx, `SELECT heal_error, heal_error_en, heal_tried_at FROM cold_blocks WHERE kind = 'blk' AND block_start = $1`, e.b).Scan(&tr, &en, &tried); err != nil {
		t.Fatal(err)
	}
	if tr != "" || en != "" || tried.Valid {
		t.Fatalf("kilit yitirme bloğun hatası olarak yazılmış: %q / %q tried=%v", tr, en, tried)
	}
	// The next round (lock taken, no backoff) continues the completion immediately.
	lateTestHook = nil
	e.tick(t)
	if n, rows := e.completions(t, ""); n < 1 || rows != 3 {
		t.Fatalf("sonraki tur tamamlamayı sürdürmeli: %d kayıt %d satır", n, rows)
	}
}

// When the approval completes the block's old completion error is deleted too.
func TestColdTierHealErrorClearsAfterAcknowledgement(t *testing.T) {
	e := newLateEnv(t)
	e.sealedShortDay(t, 2)
	e.verifyAround(t, e.b)
	if _, err := e.s.db().ExecContext(e.ctx, `UPDATE cold_blocks SET heal_error = 'eski hata', heal_error_en = 'old error' WHERE kind = 'blk' AND block_start = $1`, e.b); err != nil {
		t.Fatal(err)
	}
	var d string
	if v := e.blockViolation(t, "blk", e.b); v != nil {
		d = v.Digest
	}
	if d == "" {
		t.Fatal("blok ihlalinin özeti yok")
	}
	if rec := e.complete(auth.RoleAdmin, map[string]any{"scope": "block", "block_start": e.b.Format(time.RFC3339), "kind": "blk", "expected_rows": 2, "expected_digest": d, "note": "blok"}); rec.Code != http.StatusAccepted {
		t.Fatalf("onay: %d %s", rec.Code, rec.Body.String())
	}
	e.tick(t)
	var tr string
	_ = e.s.db().QueryRowContext(e.ctx, `SELECT heal_error FROM cold_blocks WHERE kind = 'blk' AND block_start = $1`, e.b).Scan(&tr)
	a, _ := e.s.loadAck(e.ctx, 1)
	if a == nil || a.Status != "done" || tr != "" {
		t.Fatalf("onay tamam ve hata silinmiş olmalı: %+v %q", a, tr)
	}
}

// A completion without error but not finished (time/slice limit) is not backed off for 10 minutes: a large late set finishes within the 3-hour window.
func TestColdTierIncompleteHealDoesNotBackOff(t *testing.T) {
	oldSlice := coldLateSliceRows
	coldLateSliceRows = 2
	t.Cleanup(func() { coldLateSliceRows = oldSlice })
	e := newLateEnv(t)
	e.lateTestRows(t, 2, e.old, e.old.Add(time.Minute), "A")
	e.setNow(e.old.Add(3 * time.Hour))
	e.tick(t)
	e.verifyAround(t, e.b)
	e.lateTestRows(t, 9, e.old.Add(time.Hour), e.old.Add(2*time.Minute), "B")
	e.setExportedAt(t, "blk", e.b, e.s.now().Add(-time.Hour))
	e.verifyAround(t, e.b)
	st, _ := coldtier.Open(e.cfg)
	ex, _ := newColdExporter(e.ctx, e.s, e.cfg, st)
	// At each slice write 200 ms is waited when the slot is reserved: the 100 ms duration expires after the first slice (a run without error, not finished).
	lateTestHook = func(stage string) error {
		if stage == "slot-reserved" {
			time.Sleep(200 * time.Millisecond)
		}
		return nil
	}
	t.Cleanup(func() { lateTestHook = nil })
	runs := 0
	for ; runs < 10; runs++ {
		if _, err := ex.healLateRows(e.ctx, time.Now().Add(100*time.Millisecond)); err != nil {
			t.Fatal(err)
		}
		var tried *time.Time
		_ = e.s.db().QueryRowContext(e.ctx, `SELECT heal_tried_at FROM cold_blocks WHERE kind = 'blk' AND block_start = $1`, e.b).Scan(&tried)
		if _, rows := e.completions(t, lateModeAuto); rows == 9 {
			break
		} else if tried != nil {
			t.Fatalf("bitmemiş ama hatasız tamamlama geri çekilmemeli (çalışma %d, %d satır): heal_tried_at=%v", runs+1, rows, tried)
		}
	}
	if _, rows := e.completions(t, lateModeAuto); rows != 9 || runs < 3 {
		t.Fatalf("her çalışma kaldığı yerden sürmeli: %d satır %d çalışma", rows, runs+1)
	}
}

// ---- N8: record key ----

// Return from disaster: the PostgreSQL records are lost, the catalog setup writes them back with the objects' OWN ids and advances the sequence: the next completion does not write over
// an existing record object.
func TestColdTierRecordKeysSurviveCatalogRebuild(t *testing.T) {
	e := newLateEnv(t)
	e.lateTestRows(t, 2, e.old, e.old.Add(time.Minute), "A")
	e.setNow(e.old.Add(3 * time.Hour))
	e.tick(t)
	e.verifyAround(t, e.b)
	e.lateTestRows(t, 3, e.old.Add(time.Hour), e.old.Add(2*time.Minute), "B")
	e.setNow(e.old.Add(72 * time.Hour))
	e.setExportedAt(t, "blk", e.b, e.s.now().Add(-time.Hour))
	e.tick(t)
	var key1 string
	var id1 int64
	if err := e.s.db().QueryRowContext(e.ctx, `SELECT id, object_key FROM cold_late_completions WHERE mode = 'auto'`).Scan(&id1, &key1); err != nil || key1 == "" {
		t.Fatalf("ilk kayıt: %d %q %v", id1, key1, err)
	}
	var before lateRecordObject
	if ok, err := e.st.GetJSON(e.ctx, key1, &before); err != nil || !ok || before.Rows != 3 {
		t.Fatalf("ilk nesne: %+v", before)
	}
	// Disaster: the records and the sequence go.
	if _, err := e.s.db().ExecContext(e.ctx, `DELETE FROM cold_late_completions; ALTER SEQUENCE cold_late_completions_id_seq RESTART WITH 1`); err != nil {
		t.Fatal(err)
	}
	rep, err := e.s.CatalogCatchUp(e.ctx)
	if err != nil || rep.LateRecords != 1 {
		t.Fatalf("katalog: %+v %v", rep, err)
	}
	var restoredID int64
	if err := e.s.db().QueryRowContext(e.ctx, `SELECT id FROM cold_late_completions`).Scan(&restoredID); err != nil || restoredID != id1 {
		t.Fatalf("kayıt NESNENİN kimliğiyle geri yazılmalı: %d (beklenen %d) %v", restoredID, id1, err)
	}
	// A new completion: a new id, a new object key; the old object untouched (a single version, the same content).
	e.lateTestRows(t, 2, e.old.Add(90*time.Minute), e.old.Add(3*time.Minute), "C")
	e.verifyAround(t, e.b)
	e.resetBackoff(t)
	e.tick(t)
	var key2 string
	var id2 int64
	if err := e.s.db().QueryRowContext(e.ctx, `SELECT id, object_key FROM cold_late_completions WHERE id <> $1`, id1).Scan(&id2, &key2); err != nil || key2 == "" || key2 == key1 || id2 <= id1 {
		t.Fatalf("yeni kayıt başka bir anahtar almalı: %d %q (eski %q) %v", id2, key2, key1, err)
	}
	assertRecordObjectUntouched(t, e, key1, before)
}

// Even if the sequence lags behind (id collision) the write NEVER writes a new version over an existing object: it chooses another key.
func TestColdTierRecordKeyCollisionNeverOverwritesAnExistingRecordObject(t *testing.T) {
	e := newLateEnv(t)
	e.lateTestRows(t, 2, e.old, e.old.Add(time.Minute), "A")
	e.setNow(e.old.Add(3 * time.Hour))
	e.tick(t)
	e.verifyAround(t, e.b)
	e.lateTestRows(t, 3, e.old.Add(time.Hour), e.old.Add(2*time.Minute), "B")
	e.setNow(e.old.Add(72 * time.Hour))
	e.setExportedAt(t, "blk", e.b, e.s.now().Add(-time.Hour))
	e.tick(t)
	var key1 string
	_ = e.s.db().QueryRowContext(e.ctx, `SELECT object_key FROM cold_late_completions WHERE mode = 'auto'`).Scan(&key1)
	var before lateRecordObject
	if ok, err := e.st.GetJSON(e.ctx, key1, &before); err != nil || !ok {
		t.Fatalf("ilk nesne: %v %v", ok, err)
	}
	// The sequence is reset, the records are deleted without a catalog: the next record gets the same id (1).
	if _, err := e.s.db().ExecContext(e.ctx, `DELETE FROM cold_late_completions; ALTER SEQUENCE cold_late_completions_id_seq RESTART WITH 1`); err != nil {
		t.Fatal(err)
	}
	e.lateTestRows(t, 2, e.old.Add(90*time.Minute), e.old.Add(3*time.Minute), "C")
	e.verifyAround(t, e.b)
	e.resetBackoff(t)
	e.tick(t)
	var id2 int64
	var key2 string
	if err := e.s.db().QueryRowContext(e.ctx, `SELECT id, object_key FROM cold_late_completions`).Scan(&id2, &key2); err != nil || id2 != 1 || key2 == "" || key2 == key1 {
		t.Fatalf("çakışmada başka anahtar seçilmeli: id=%d %q (eski %q) %v", id2, key2, key1, err)
	}
	assertRecordObjectUntouched(t, e, key1, before)
}

func assertRecordObjectUntouched(t *testing.T, e lateEnv, key string, before lateRecordObject) {
	t.Helper()
	var now lateRecordObject
	if ok, err := e.st.GetJSON(e.ctx, key, &now); err != nil || !ok || now.ID != before.ID || now.Rows != before.Rows || !now.BlockStart.Equal(before.BlockStart) || !now.LockedAt.Equal(before.LockedAt) {
		t.Fatalf("var olan kayıt nesnesi değişmiş: %+v → %+v", before, now)
	}
	if m, err := e.st.ScanStates(e.ctx, key); err != nil || m[key] == nil || m[key].Versions != 1 {
		t.Fatalf("var olan kayıt nesnesinin üstüne yeni sürüm yazılmamalı: %+v %v", m[key], err)
	}
}

// ---- N9: wait alarm ----

// If the transfer wait is shorter than ~10 minutes there is no alarm (ordinary replication); the start is preserved even if the reason text (row count) changes (no flapping); the scope is in two languages.
func TestColdTierHoldAlarmIgnoresShortHoldsAndKeepsItsStart(t *testing.T) {
	e := newColdEnv(t, time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC))
	b := time.Date(2026, 9, 10, 11, 0, 0, 0, time.UTC)
	hold := func(reason string) {
		e.s.noteFloorHold(e.ctx, "blk", b, ColdHold{Reason: "tr " + reason, ReasonEN: "en " + reason, Scope: "yalnız bu düğüm", ScopeEN: "this node only"})
	}
	alarms := func() []Match {
		var out []Match
		for _, m := range evalLagMatches(t, e) {
			if m.Fingerprint == "cold_lag|hold" {
				out = append(out, m)
			}
		}
		return out
	}
	hold("a")
	if len(alarms()) != 0 {
		t.Fatal("yeni bekleme alarm açmamalı")
	}
	e.backdateHold(t, 5*time.Minute)
	hold("b, farklı neden metni")
	if len(alarms()) != 0 {
		t.Fatal("5 dakikalık bekleme alarm açmamalı")
	}
	e.backdateHold(t, coldHoldAlarmAfter+time.Minute)
	hold("c, yine farklı neden metni") // the start must not be reset
	al := alarms()
	if len(al) != 1 {
		t.Fatalf("uzun bekleme alarm açmalı (neden metni değişse de): %+v", al)
	}
	if !strings.Contains(al[0].Summary, "yalnız bu düğüm") || strings.Contains(al[0].Summary, "this node only") || !strings.Contains(al[0].SummaryEN, "this node only") || strings.Contains(al[0].SummaryEN, "yalnız") {
		t.Fatalf("alarm kapsamı iki dilde ayrı olmalı: %q / %q", al[0].Summary, al[0].SummaryEN)
	}
	// The wait ends -> the record is deleted -> a new wait is counted afresh.
	e.s.clearFloorHold(e.ctx)
	hold("d")
	if len(alarms()) != 0 {
		t.Fatal("yeni bekleme (öncekinin bitmesinden sonra) alarm açmamalı")
	}
	if got := coldScopeTR("this node only"); got != "yalnız bu düğüm" {
		t.Fatalf("kapsam çevirisi: %q", got)
	}
	if got := coldScopeTR("2 replicas of cluster qubesight"); !strings.Contains(got, "kümesinin 2 kopyası") {
		t.Fatalf("kapsam çevirisi: %q", got)
	}
	if got := coldScopeTR("1 replica of cluster qubesight"); !strings.Contains(got, "kümesinin 1 kopyası") {
		t.Fatalf("scope translation (singular): %q", got)
	}
}

// If system.part_log cannot be read (missing/unauthorised) the boundary cannot be applied: this is written to the log ONCE, not swallowed silently.
func TestColdTierUnreadablePartLogIsLoggedOnce(t *testing.T) {
	e := newColdEnv(t, time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC))
	coldPartLogWarned.Store(false)
	lc := captureLog(t)
	// Unreadable part_log: a context that breaks the query (cancelled) is used, not a connection pointing at a nonexistent table.
	ctx, cancel := context.WithCancel(e.ctx)
	cancel()
	for i := 0; i < 3; i++ {
		e.s.coldPendingFloor(ctx)
	}
	n := strings.Count(lc.String(), "could not read system.part_log")
	if n != 1 {
		t.Fatalf("günlük tam 1 kez yazılmalı: %d\n%s", n, lc.String())
	}
}

// ---- N10 ----

// (a) A purged late file is not counted "extra" while the original block is not yet merged (a block with two event days): the rows are in the daily files.
func TestColdTierPurgedLateFileDoesNotMakeAFalseExtra(t *testing.T) {
	e := newLateEnv(t)
	d2 := e.old.AddDate(0, 0, 1)
	e.lateTestRows(t, 2, e.old, e.old.Add(time.Minute), "A")
	e.lateTestRows(t, 1, d2, e.old.Add(90*time.Second), "A2") // the 2nd event day in the same block: the block has two days, the second will not merge
	e.setNow(e.old.Add(3 * time.Hour))
	e.tick(t)
	e.verifyAround(t, e.b)
	e.lateTestRows(t, 3, e.old.Add(time.Hour), e.old.Add(2*time.Minute), "B") // late rows into day 1
	e.setNow(e.old.Add(40 * time.Hour))
	e.setExportedAt(t, "blk", e.b, e.s.now().Add(-time.Hour))
	e.tick(t)
	e.verifyAround(t, e.b)
	e.resetBackoff(t)
	e.tick(t)
	if n, rows := e.dayBatches(t, e.day); n != 1 || rows != 5 {
		t.Fatalf("1. gün 5 satırla mühürlenmeli: %d dosya %d satır", n, rows)
	}
	var merged pq.StringArray
	var days pq.StringArray
	_ = e.s.db().QueryRowContext(e.ctx, `SELECT merged_days, days FROM cold_blocks WHERE kind = 'blk' AND block_start = $1`, e.b).Scan(&merged, &days)
	if len(merged) != 1 || len(days) != 2 {
		t.Fatalf("hazırlık: asıl blok birleşmemiş olmalı (merged %v days %v)", merged, days)
	}
	if res, err := e.s.db().ExecContext(e.ctx, `UPDATE cold_blocks SET purged_at = NOW() WHERE kind = 'late'`); err != nil {
		t.Fatal(err)
	} else if n, _ := res.RowsAffected(); n == 0 {
		t.Fatal("hazırlık: geç dosya yok")
	}
	run, err := e.s.Verify(e.ctx, e.cfg, "manual", "test", e.b.Add(-time.Hour), e.b.Add(time.Hour))
	if err != nil || run.Error != "" {
		t.Fatalf("doğrulama: %+v %v", run, err)
	}
	if _, st := e.blockRows(t, coldtier.KindBlock, e.b); st != "ok" {
		t.Fatalf("silinmiş geç dosya yüzünden yanlış 'fazladan' ihlali: blok durumu %s", st)
	}
}

// (b) If the abandoned slot's manifest cannot be invalidated the slot stays void_pending and is retried: the catalog setup does not record the same rows twice.
func TestColdTierVoidFailureIsRetriedUntilTheStaleManifestIsTombstoned(t *testing.T) {
	e := newLateEnv(t)
	e.lateTestRows(t, 2, e.old, e.old.Add(time.Minute), "A")
	e.setNow(e.old.Add(3 * time.Hour))
	e.tick(t)
	e.verifyAround(t, e.b)
	e.lateTestRows(t, 5, e.old.Add(time.Hour), e.old.Add(2*time.Minute), "B")
	e.setNow(e.old.Add(72 * time.Hour))
	e.setExportedAt(t, "blk", e.b, e.s.now().Add(-time.Hour))
	st, _ := coldtier.Open(e.cfg)
	ex, _ := newColdExporter(e.ctx, e.s, e.cfg, st)
	crashed, failVoid := false, false
	lateTestHook = func(s string) error {
		if s == "after-manifest" && !crashed {
			crashed = true
			return errors.New("injected crash")
		}
		if strings.HasPrefix(s, "void:") && failVoid {
			return errors.New("the store is down")
		}
		return nil
	}
	t.Cleanup(func() { lateTestHook = nil })
	if _, err := ex.healBlock(e.ctx, lateScope{Kind: "blk", Block: e.b}, lateModeAuto, 0, "system", 0, time.Now().Add(time.Minute)); err == nil {
		t.Fatal("çökme bildirilmeli")
	}
	failVoid = true
	res, err := ex.healBlock(e.ctx, lateScope{Kind: "blk", Block: e.b}, lateModeAuto, 0, "system", 0, time.Now().Add(time.Minute))
	if err != nil || res.Written != 5 {
		t.Fatalf("yeniden deneme: %+v %v", res, err)
	}
	manifestRows := func() uint64 {
		keys, err := e.st.List(e.ctx, "manifests/v1/", 0)
		if err != nil {
			t.Fatal(err)
		}
		var sum uint64
		for _, k := range keys {
			if kind, _, ok := parseBlockManifestKey(k); ok && kind == "late" {
				var m coldtier.Manifest
				if found, err := e.st.GetJSON(e.ctx, k, &m); err != nil || !found {
					t.Fatalf("manifest: %v %v", found, err)
				}
				sum += m.Rows
			}
		}
		return sum
	}
	var pending int
	_ = e.s.db().QueryRowContext(e.ctx, `SELECT count(*) FROM cold_late_slots WHERE state = 'abandoned' AND void_pending`).Scan(&pending)
	if pending != 1 || manifestRows() != 10 {
		t.Fatalf("geçersiz kılma başarısız: bekleyen %d, katalogun göreceği geç satır %d (10: yarım manifest hâlâ kayıtlanabilir)", pending, manifestRows())
	}
	failVoid = false
	ex.retryVoids(e.ctx)
	_ = e.s.db().QueryRowContext(e.ctx, `SELECT count(*) FROM cold_late_slots WHERE void_pending`).Scan(&pending)
	// F9: the manifest was covered but, because the slot is younger than coldSlotStale, void_pending STAYS (if an old runner writes a late manifest it is covered again every round).
	if pending != 1 || manifestRows() != 5 {
		t.Fatalf("yeniden deneme manifesti geçersiz kılmalı ve yuva izlenmeye devam etmeli: bekleyen %d, katalogun göreceği geç satır %d", pending, manifestRows())
	}
	// When the slot is old enough tracking ends.
	if _, err := e.s.db().ExecContext(e.ctx, `UPDATE cold_late_slots SET reserved_at = NOW() - interval '2 hours' WHERE void_pending`); err != nil {
		t.Fatal(err)
	}
	ex.retryVoids(e.ctx)
	_ = e.s.db().QueryRowContext(e.ctx, `SELECT count(*) FROM cold_late_slots WHERE void_pending`).Scan(&pending)
	if pending != 0 || manifestRows() != 5 {
		t.Fatalf("eski yuvada izleme bitmeli: bekleyen %d, katalogun göreceği geç satır %d", pending, manifestRows())
	}
}

// (e) The earlier build's records are also written to the locked store (late-records/v1/<id>.json); existing locked objects are not touched.
func TestColdTierEarlierBuildRecordsAreWrittenToTheLockedStore(t *testing.T) {
	e := newLateEnv(t)
	e.lateTestRows(t, 3, e.old, e.old.Add(time.Minute), "A")
	e.setNow(e.old.Add(3 * time.Hour))
	e.tick(t)
	before := map[string]int{}
	keys, _ := e.st.List(e.ctx, "", 0)
	for _, k := range keys {
		if m, err := e.st.ScanStates(e.ctx, k); err == nil && m[k] != nil {
			before[k] = m[k].Versions
		}
	}
	if _, err := e.s.db().ExecContext(e.ctx, `INSERT INTO cold_late_completions (block_start, kind, days, mode, rows, locked_at, locked_by, late_blocks, note)
		VALUES ($1, 'blk', ARRAY[$2], 'earlier_build', 4223846, $3, 'earlier build', '[]'::jsonb, 'late rows locked automatically by an earlier build')`, e.b, e.day, e.old.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	e.tick(t)
	var key string
	if err := e.s.db().QueryRowContext(e.ctx, `SELECT object_key FROM cold_late_completions WHERE mode = 'earlier_build'`).Scan(&key); err != nil || key == "" {
		t.Fatalf("önceki derleme kaydı kilitli depoya yazılmalı: %q %v", key, err)
	}
	var obj lateRecordObject
	if ok, err := e.st.GetJSON(e.ctx, key, &obj); err != nil || !ok || obj.Mode != lateModeEarlier || obj.Rows != 4223846 || obj.LockedBy != "earlier build" {
		t.Fatalf("kilitli kayıt nesnesi: %+v %v %v", obj, ok, err)
	}
	if mode, _, err := e.st.Retention(e.ctx, key); err != nil || mode != "COMPLIANCE" {
		t.Fatalf("nesne kilitli değil: %s %v", mode, err)
	}
	for k, v := range before {
		if m, err := e.st.ScanStates(e.ctx, k); err != nil || m[k] == nil || m[k].Versions != v {
			t.Fatalf("var olan kilitli nesne değişti: %s %d → %+v", k, v, m[k])
		}
	}
}

// ---- empty block / new version ----

// A row added later to a block transferred empty is caught in the ROTATING verification (blocks with verified_at set): an empty block (days = {}) must not be excluded from the rotation.
func TestColdTierEmptyBlockIsRecheckedByTheRotation(t *testing.T) {
	e := newLateEnv(t)
	// The blocks between two full blocks are transferred empty (record only), there are no rows between.
	e.lateTestRows(t, 2, e.old, e.old.Add(time.Minute), "A")
	e.lateTestRows(t, 2, e.old.Add(30*time.Minute), e.old.Add(31*time.Minute), "A2")
	e.setNow(e.old.Add(3 * time.Hour))
	e.tick(t)
	emptyBlock := coldtier.BlockStart(e.old.Add(15 * time.Minute))
	var rows int64
	if err := e.s.db().QueryRowContext(e.ctx, `SELECT rows FROM cold_blocks WHERE kind = 'blk' AND block_start = $1`, emptyBlock).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("boş blok kaydı: %d %v", rows, err)
	}
	if _, err := e.s.verifyScheduled(e.ctx, e.cfg, false); err != nil {
		t.Fatal(err)
	}
	var verified *time.Time
	var status string
	_ = e.s.db().QueryRowContext(e.ctx, `SELECT verified_at, status FROM cold_blocks WHERE kind = 'blk' AND block_start = $1`, emptyBlock).Scan(&verified, &status)
	if verified == nil || status != "ok" {
		t.Fatalf("boş blok doğrulanmış olmalı: %v %s", verified, status)
	}
	e.lateTestRows(t, 2, e.old.Add(time.Hour), emptyBlock.Add(3*time.Minute), "FORGED")
	// The rotating verification (rotate=true) re-checks the empty block.
	if _, err := e.s.verifyScheduled(e.ctx, e.cfg, true); err != nil {
		t.Fatal(err)
	}
	_ = e.s.db().QueryRowContext(e.ctx, `SELECT status FROM cold_blocks WHERE kind = 'blk' AND block_start = $1`, emptyBlock).Scan(&status)
	if status != "violation" {
		t.Fatalf("boş bloğa sonradan eklenen satır dönen doğrulamada yakalanmalı: %s", status)
	}
	found := false
	for _, v := range e.openViolations(t) {
		if v.Kind == "blk" && v.BlockStart.Equal(emptyBlock) && v.Extra == 2 && v.Digest != "" {
			found = true
		}
	}
	if !found {
		t.Fatalf("ihlal görünür olmalı: %+v", e.openViolations(t))
	}
}

// A rewritten (new version) row is marked in the approval dialog as "a new version of an archived row" (newer_version in the sample row).
func TestColdTierNewerVersionOfAnArchivedRowIsFlaggedInTheViolation(t *testing.T) {
	e := newLateEnv(t)
	ids := e.lateTestRows(t, 3, e.old, e.old.Add(time.Minute), "A")
	e.sealDay(t)
	// The same log_id is rewritten with a newer received_at in the same block range (restore/enrichment).
	e.insert(t, ids[0], "syslog", "Oracle", "A", "SELECT UPDATED", e.old, e.old.Add(5*time.Minute))
	// And one completely new row.
	e.lateTestRows(t, 1, e.old.Add(time.Hour), e.old.Add(6*time.Minute), "NEW")
	e.verifyAround(t, e.b)
	var v ColdViolation
	for _, x := range e.openViolations(t) {
		if x.Kind == "day" {
			v = x
		}
	}
	if v.Extra != 2 {
		t.Fatalf("2 fazladan satır beklenir: %+v", v)
	}
	newer, fresh := 0, 0
	for _, s := range v.Samples {
		if s.Change != "extra" {
			continue
		}
		if s.NewerVersion {
			newer++
			if !strings.EqualFold(s.LogID, ids[0]) {
				t.Fatalf("yanlış satır 'yeni sürüm' işaretli: %s", s.LogID)
			}
		} else {
			fresh++
		}
	}
	if newer != 1 || fresh != 1 {
		t.Fatalf("örnekler: %d yeni sürüm, %d yeni satır (1/1 beklenir): %+v", newer, fresh, v.Samples)
	}
}
