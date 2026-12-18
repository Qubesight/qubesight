// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/testutil"
)

func deadAuditDB(t *testing.T) *sql.DB {
	t.Helper()
	d, err := sql.Open("postgres", "postgres://nobody:x@127.0.0.1:1/none?sslmode=disable&connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

func countAudit(t *testing.T, db *sql.DB, action string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM audit_events WHERE action = $1`, action).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func spoolLines(t *testing.T, dir string) int {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(dir, auditSpoolPrefix+"*.jsonl"))
	n := 0
	for _, f := range files {
		b, _ := os.ReadFile(f)
		n += strings.Count(string(b), "\n")
	}
	return n
}

// die: the process dies (its flock is released, the file stays).
func die(s *AuditService) {
	if d := s.diskSpool(); d != nil {
		d.close()
	}
}

func flushAll(t *testing.T, s *AuditService) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	if err := s.Flush(ctx); err != nil {
		t.Fatalf("flush: %v", err)
	}
}

// Crash between enqueue and flush: the records are replayed once at the next start; a record that was already stored before the crash is not duplicated.
func TestAuditSpoolCrashBetweenEnqueueAndFlushReplaysOnce(t *testing.T) {
	good := testutil.Postgres(t)
	dir := t.TempDir()
	var up bool
	a := NewAuditService(func() *sql.DB {
		if up {
			return good
		}
		return deadAuditDB(t)
	})
	// signer key must exist
	up = true
	if _, err := a.Record(context.Background(), AuditEvent{Category: AuditCatConfig, Action: "warm"}); err != nil {
		t.Fatal(err)
	}
	up = false
	if err := a.EnableSpool(dir, 0); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		a.Enqueue(AuditEvent{Category: AuditCatAuth, Action: "crashy", TargetID: fmt.Sprint(i)})
	}
	// a fourth record was written to the database just before the crash but never acknowledged on disk
	stored, err := (func() (AuditEvent, error) {
		up = true
		defer func() { up = false }()
		return a.Record(context.Background(), AuditEvent{EventID: "11111111-1111-4111-8111-111111111111", Category: AuditCatAuth, Action: "crashy", TargetID: "stored"})
	})()
	if err != nil {
		t.Fatal(err)
	}
	if d := a.diskSpool(); d != nil {
		d.append(stored) // still on disk as unacknowledged
	}
	if spoolLines(t, dir) != 4 {
		t.Fatalf("4 lines expected on disk: %d", spoolLines(t, dir))
	}
	die(a)

	b := NewAuditService(func() *sql.DB { return good })
	if err := b.EnableSpool(dir, 0); err != nil {
		t.Fatal(err)
	}
	flushAll(t, b)
	if n := countAudit(t, good, "crashy"); n != 4 {
		t.Fatalf("each record exactly once: %d", n)
	}
	if n := spoolLines(t, dir); n != 0 {
		t.Fatalf("spool must be empty after replay: %d", n)
	}
	if res, _ := b.Verify(context.Background(), 0, 0); !res.OK {
		t.Fatalf("chain: %+v", res)
	}
	// a third start finds nothing to replay
	die(b)
	c := NewAuditService(func() *sql.DB { return good })
	_ = c.EnableSpool(dir, 0)
	flushAll(t, c)
	if n := countAudit(t, good, "crashy"); n != 4 {
		t.Fatalf("no duplicates on a later start: %d", n)
	}
	die(c)
}

// Database down across a restart: the records wait on disk through the restart and are written when the database returns; permissions are 0600/0700.
func TestAuditSpoolDatabaseDownAcrossARestart(t *testing.T) {
	good := testutil.Postgres(t)
	if _, err := NewAuditService(func() *sql.DB { return good }).Record(context.Background(), AuditEvent{Category: AuditCatConfig, Action: "warm"}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "audit-spool")
	a := NewAuditService(func() *sql.DB { return deadAuditDB(t) })
	_ = a.EnableSpool(dir, 0)
	for i := 0; i < 4; i++ {
		a.Enqueue(AuditEvent{Category: AuditCatAuth, Action: "down_restart", TargetID: fmt.Sprint(i)})
	}
	die(a)
	b := NewAuditService(func() *sql.DB { return deadAuditDB(t) }) // restart while the database is still down
	_ = b.EnableSpool(dir, 0)
	if q, _ := b.AuditBacklog(); q != 4 {
		t.Fatalf("replayed into the backlog: %d", q)
	}
	if n := spoolLines(t, dir); n != 4 {
		t.Fatalf("still 4 on disk after the restart: %d", n)
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	for _, f := range files {
		if fi, _ := os.Stat(f); fi.Mode().Perm() != 0o600 {
			t.Fatalf("file mode %v", fi.Mode().Perm())
		}
	}
	if fi, _ := os.Stat(dir); fi.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v", fi.Mode().Perm())
	}
	if n, _ := b.FailureCount(); n != 0 {
		t.Fatalf("nothing dropped: %d", n)
	}
	die(b)
	c := NewAuditService(func() *sql.DB { return good })
	_ = c.EnableSpool(dir, 0)
	flushAll(t, c)
	if n := countAudit(t, good, "down_restart"); n != 4 {
		t.Fatalf("all 4 written once: %d", n)
	}
	die(c)
}

// Cap reached: appends beyond the size cap are refused and counted as dropped (the existing alert); records under the cap are kept.
func TestAuditSpoolCapCountsDroppedRecords(t *testing.T) {
	dir := t.TempDir()
	a := NewAuditService(func() *sql.DB { return deadAuditDB(t) })
	_ = a.EnableSpool(dir, 1500)
	for i := 0; i < 20; i++ {
		a.Enqueue(AuditEvent{Category: AuditCatAuth, Action: "capped", TargetID: fmt.Sprint(i)})
	}
	dropped, _ := a.FailureCount()
	kept := spoolLines(t, dir)
	if dropped == 0 || kept == 0 || int(dropped)+kept != 20 {
		t.Fatalf("dropped=%d kept=%d", dropped, kept)
	}
	if fi, _ := os.Stat(a.diskSpool().path); fi.Size() > 1500 {
		t.Fatalf("file over the cap: %d", fi.Size())
	}
	die(a)
}

// A torn / corrupted line (crash mid-write) is skipped; the valid records before and after it are replayed.
func TestAuditSpoolCorruptedLinesAreIgnored(t *testing.T) {
	good := testutil.Postgres(t)
	if _, err := NewAuditService(func() *sql.DB { return good }).Record(context.Background(), AuditEvent{Category: AuditCatConfig, Action: "warm"}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	l1 := `{"event_id":"22222222-2222-4222-8222-222222222222","category":"auth","action":"torn","outcome":"success"}`
	l2 := `{"event_id":"33333333-3333-4333-8333-333333333333","category":"auth","action":"torn","outcome":"success"}`
	body := l1 + "\nthis is not json\n" + `{"event_id":"","category":"","action":""}` + "\n" + l2 + "\n" + `{"event_id":"44444444-4444-4444-8444-4444444`
	if err := os.WriteFile(filepath.Join(dir, auditSpoolPrefix+"1-1.jsonl"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	a := NewAuditService(func() *sql.DB { return good })
	if err := a.EnableSpool(dir, 0); err != nil {
		t.Fatal(err)
	}
	flushAll(t, a)
	if n := countAudit(t, good, "torn"); n != 2 {
		t.Fatalf("the two valid records only: %d", n)
	}
	die(a)
}

// A live sibling's file (flock held) is never replayed or removed.
func TestAuditSpoolLeavesALiveSiblingsFileAlone(t *testing.T) {
	good := testutil.Postgres(t)
	dir := t.TempDir()
	a := NewAuditService(func() *sql.DB { return deadAuditDB(t) })
	_ = a.EnableSpool(dir, 0)
	a.Enqueue(AuditEvent{Category: AuditCatAuth, Action: "sibling"})
	b := NewAuditService(func() *sql.DB { return good })
	_ = b.EnableSpool(dir, 0)
	if q, _ := b.AuditBacklog(); q != 0 {
		t.Fatalf("live sibling's record must not be replayed: %d", q)
	}
	if spoolLines(t, dir) != 1 {
		t.Fatal("sibling file must stay")
	}
	die(a)
	die(b)
}
