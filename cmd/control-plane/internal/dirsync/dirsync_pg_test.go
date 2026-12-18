// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package dirsync

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/dbscan"
	"github.com/qubesight/control-plane/internal/directory"
	"github.com/qubesight/control-plane/internal/testutil"
)

// These tests are skipped if QUBESIGHT_TEST_POSTGRES_ADMIN_DSN is absent.
func pgEnv(t *testing.T) (*Service, *directory.Store, *sql.DB) {
	t.Helper()
	db := testutil.Postgres(t)
	dir := directory.NewStore(func() *sql.DB { return db })
	svc := New(NewStore(func() *sql.DB { return db }), dir)
	return svc, dir, db
}

var personCols = []string{"sicil", "ad", "soyad", "eposta", "bolum", "yonetici_sicil"}

func fakeQuery(rows *[][]string, calls *int32) QueryFunc {
	return func(ctx context.Context, p dbscan.Params, req dbscan.QueryRequest) (dbscan.QueryResult, error) {
		atomic.AddInt32(calls, 1)
		return dbscan.QueryResult{Columns: personCols, Rows: *rows}, nil
	}
}

func person(sicil, ad, mail, mgr string) []string {
	return []string{sicil, ad, "Soyad", mail, "Finans", mgr}
}

func TestSyncEndToEndGoneReappearHandEditedAndDelete(t *testing.T) {
	svc, dir, db := pgEnv(t)
	ctx := context.Background()
	rows := [][]string{person("u1042", "Ayşe", "ayse@example.com", "u0100"), person("u0100", "Mehmet", "mehmet@example.com", ""), person("u0300", "Ali", "ali@example.com", ""), person("u0400", "Bozuk", "bozuk", "")}
	var calls int32
	svc.Query = fakeQuery(&rows, &calls)
	// manual entry: u0300 was written manually beforehand
	if _, err := dir.Create(ctx, directory.Account{DBUser: "u0300", Name: "Hand Ali", Mail: "hand@example.com"}, "admin"); err != nil {
		t.Fatal(err)
	}
	in := goodInput()
	src, err := svc.Store.Create(ctx, in, "admin", time.Now())
	if err != nil || !src.HasPassword {
		t.Fatalf("%v %+v", err, src)
	}
	// the password is saved but is not visible in plain text anywhere
	if b, _ := jsonOf(src); strings.Contains(b, "s3cretPW!") || strings.Contains(src.passwordEnc, "s3cretPW!") {
		t.Fatal("password leaked")
	}
	res, err := svc.Sync(ctx, src.ID, "admin", TriggerManual)
	if err != nil {
		t.Fatal(err)
	}
	c := res.Counts
	if c.Read != 4 || c.Create != 2 || c.Protected != 1 || c.Errors != 1 || c.Removed != 0 {
		t.Fatalf("first run: %+v", c)
	}
	got, _ := dir.All(ctx)
	by := map[string]directory.Account{}
	for _, a := range got {
		by[a.DBUser] = a
	}
	if a := by["u1042"]; a.Source != directory.SourceDB || a.SourceID == nil || *a.SourceID != src.ID || a.SourceState != "ok" || a.ManagerMail != "mehmet@example.com" {
		t.Fatalf("%+v", a)
	}
	if a := by["u0300"]; a.Source != directory.SourceManual || a.Mail != "hand@example.com" {
		t.Fatalf("hand-edited entry must be untouched: %+v", a)
	}
	if _, bad := by["u0400"]; bad {
		t.Fatal("row with an invalid mail must not be written")
	}
	// second run, no change: all the same
	if res, err = svc.Sync(ctx, src.ID, "admin", TriggerManual); err != nil || res.Counts.Unchanged != 2 || res.Counts.Create != 0 || res.Counts.Update != 0 {
		t.Fatalf("%v %+v", err, res.Counts)
	}
	// change + loss: u0100 is gone, u1042's mail changed
	rows = [][]string{person("u1042", "Ayşe", "ayse.new@example.com", "u0100"), person("u0300", "Ali", "ali@example.com", ""), person("u0400", "Bozuk", "bozuk", "")}
	if res, err = svc.Sync(ctx, src.ID, "admin", TriggerManual); err != nil || res.Counts.Update != 1 || res.Counts.Removed != 1 {
		t.Fatalf("%v %+v", err, res.Counts)
	}
	got, _ = dir.All(ctx)
	for _, a := range got {
		by[a.DBUser] = a
	}
	if a := by["u0100"]; a.SourceState != "gone" || a.Mail != "mehmet@example.com" {
		t.Fatalf("gone entry stays, flagged: %+v", a)
	}
	if by["u1042"].Mail != "ayse.new@example.com" {
		t.Fatalf("%+v", by["u1042"])
	}
	// the same loss is not counted again
	if res, _ = svc.Sync(ctx, src.ID, "admin", TriggerManual); res.Counts.Removed != 0 {
		t.Fatalf("already gone must not be counted again: %+v", res.Counts)
	}
	// it comes back: the mark is removed
	rows = append(rows, person("u0100", "Mehmet", "mehmet@example.com", ""))
	if res, err = svc.Sync(ctx, src.ID, "admin", TriggerManual); err != nil || res.Counts.Unchanged < 1 {
		t.Fatalf("%v %+v", err, res.Counts)
	}
	got, _ = dir.All(ctx)
	for _, a := range got {
		if a.DBUser == "u0100" && a.SourceState != "ok" {
			t.Fatalf("returned person must leave gone: %+v", a)
		}
	}
	// an empty result breaks nothing (an error) and makes nobody "lost"
	rows = nil
	if _, err = svc.Sync(ctx, src.ID, "admin", TriggerManual); err == nil {
		t.Fatal("empty result must fail")
	}
	got, _ = dir.All(ctx)
	for _, a := range got {
		if a.SourceState == "gone" {
			t.Fatalf("empty result flagged %s", a.DBUser)
		}
	}
	runs, _ := svc.Store.Runs(ctx, src.ID, 30)
	if len(runs) < 6 || runs[0].State != StateFailed || runs[0].Error == "" || runs[0].ErrorEN == "" {
		t.Fatalf("history: %d %+v", len(runs), runs[0])
	}
	// delete the source: the entries stay, they become manually managed
	_, n, err := svc.Store.Delete(ctx, src.ID, "admin")
	if err != nil || n != 2 {
		t.Fatalf("%v n=%d", err, n)
	}
	got, _ = dir.All(ctx)
	for _, a := range got {
		if a.Source == directory.SourceDB || a.SourceID != nil || a.SourceState == "gone" {
			t.Fatalf("after delete: %+v", a)
		}
	}
	var cnt int
	_ = db.QueryRow(`SELECT count(*) FROM account_directory WHERE deleted_at IS NULL`).Scan(&cnt)
	if cnt != 3 { // u1042, u0100, u0300: no person is deleted along with the source
		t.Fatalf("no person may be deleted with the source: %d", cnt)
	}
}

func TestSourceWinsOverwritesHandEdited(t *testing.T) {
	svc, dir, _ := pgEnv(t)
	ctx := context.Background()
	rows := [][]string{person("u0300", "Ali", "ali@example.com", "")}
	var calls int32
	svc.Query = fakeQuery(&rows, &calls)
	_, _ = dir.Create(ctx, directory.Account{DBUser: "u0300", Name: "Hand Ali", Mail: "hand@example.com"}, "admin")
	in := goodInput()
	in.SourceWins = true
	src, err := svc.Store.Create(ctx, in, "admin", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if res, err := svc.Sync(ctx, src.ID, "admin", TriggerManual); err != nil || res.Counts.Update != 1 {
		t.Fatalf("%v %+v", err, res.Counts)
	}
	all, _ := dir.All(ctx)
	if len(all) != 1 || all[0].Source != directory.SourceDB || all[0].Mail != "ali@example.com" {
		t.Fatalf("%+v", all)
	}
}

func TestTwoSourcesDoNotStealEachOthersRows(t *testing.T) {
	svc, dir, _ := pgEnv(t)
	ctx := context.Background()
	rowsA := [][]string{person("u1", "A", "a@example.com", "")}
	rowsB := [][]string{person("u1", "B", "b@example.com", ""), person("u2", "C", "c@example.com", "")}
	var calls int32
	a := goodInput()
	a.Name = "A"
	b := goodInput()
	b.Name = "B"
	sa, _ := svc.Store.Create(ctx, a, "admin", time.Now())
	sb, _ := svc.Store.Create(ctx, b, "admin", time.Now())
	svc.Query = fakeQuery(&rowsA, &calls)
	if _, err := svc.Sync(ctx, sa.ID, "admin", TriggerManual); err != nil {
		t.Fatal(err)
	}
	svc.Query = fakeQuery(&rowsB, &calls)
	res, err := svc.Sync(ctx, sb.ID, "admin", TriggerManual)
	if err != nil || res.Counts.Protected != 1 || res.Counts.Create != 1 {
		t.Fatalf("%v %+v", err, res.Counts)
	}
	all, _ := dir.All(ctx)
	for _, x := range all {
		if x.DBUser == "u1" && (x.Mail != "a@example.com" || *x.SourceID != sa.ID) {
			t.Fatalf("source B must not overwrite source A's row: %+v", x)
		}
	}
	// If u1 disappears from A only A's row is marked (not B's u2)
	rowsA = [][]string{person("u9", "Z", "z@example.com", "")}
	svc.Query = fakeQuery(&rowsA, &calls)
	res, _ = svc.Sync(ctx, sa.ID, "admin", TriggerManual)
	if res.Counts.Removed != 1 {
		t.Fatalf("%+v", res.Counts)
	}
	all, _ = dir.All(ctx)
	for _, x := range all {
		if x.DBUser == "u2" && x.SourceState == "gone" {
			t.Fatal("B's row flagged by A's run")
		}
	}
}

func TestStorePasswordRulesAndDuplicateName(t *testing.T) {
	svc, _, _ := pgEnv(t)
	ctx := context.Background()
	in := goodInput()
	src, err := svc.Store.Create(ctx, in, "admin", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Store.Create(ctx, in, "admin", time.Now()); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("want duplicate, got %v", err)
	}
	// password empty + same connection: the saved password stays
	up := in
	up.Password, up.Query = "", "SELECT sicil FROM personel"
	if got, err := svc.Store.Update(ctx, src.ID, up, "admin", time.Now()); err != nil || !got.HasPassword || got.Query != up.Query {
		t.Fatalf("%v %+v", err, got)
	}
	// address changed + password empty: rejected (the saved password does not go to another endpoint)
	up.Host = "10.9.9.9"
	var ve *ValidationError
	if _, err := svc.Store.Update(ctx, src.ID, up, "admin", time.Now()); !errors.As(err, &ve) || ve.Field != "password" {
		t.Fatalf("want password validation error, got %v", err)
	}
	// the connection test applies the same rule
	if _, err := svc.Test(ctx, src.ID, up); !errors.As(err, &ve) {
		t.Fatalf("test must not reuse the stored password for another host: %v", err)
	}
	if _, err := svc.Preview(ctx, src.ID, up); !errors.As(err, &ve) {
		t.Fatalf("preview likewise: %v", err)
	}
	up.Password = "new-pw-1234"
	if _, err := svc.Store.Update(ctx, src.ID, up, "admin", time.Now()); err != nil {
		t.Fatal(err)
	}
}

func TestClaimIsExclusiveAndTickRunsEachDueSourceOnce(t *testing.T) {
	svc1, dir, db := pgEnv(t)
	svc2 := New(NewStore(func() *sql.DB { return db }), dir) // second node: the same database
	ctx := context.Background()
	rows := [][]string{person("u1", "A", "a@example.com", "")}
	var calls int32
	slow := func(ctx context.Context, p dbscan.Params, req dbscan.QueryRequest) (dbscan.QueryResult, error) {
		atomic.AddInt32(&calls, 1)
		time.Sleep(300 * time.Millisecond)
		return dbscan.QueryResult{Columns: personCols, Rows: rows}, nil
	}
	svc1.Query, svc2.Query = slow, slow
	in := goodInput()
	in.ScheduleMode, in.ScheduleTime = ScheduleDaily, "03:00"
	src, err := svc1.Store.Create(ctx, in, "admin", time.Now())
	if err != nil || src.NextRunAt == nil || !src.NextRunAt.After(time.Now()) {
		t.Fatalf("%v %+v", err, src)
	}
	// count it as due
	if _, err := db.Exec(`UPDATE directory_db_sources SET next_run_at = NOW() - interval '1 minute' WHERE id=$1`, src.ID); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for _, s := range []*Service{svc1, svc2} {
		wg.Add(1)
		go func(s *Service) { defer wg.Done(); s.Tick(ctx) }(s)
	}
	wg.Wait()
	if n := atomic.LoadInt32(&calls); n != 1 {
		t.Fatalf("two nodes ticking at once must run the source once, ran %d", n)
	}
	got, _ := svc1.Store.Get(ctx, src.ID)
	if got.LastState != StateOK || got.NextRunAt == nil || !got.NextRunAt.After(time.Now()) || got.LastRunAt == nil {
		t.Fatalf("%+v", got)
	}
	// second round: not due, does not run
	svc1.Tick(ctx)
	svc2.Tick(ctx)
	if n := atomic.LoadInt32(&calls); n != 1 {
		t.Fatalf("not due: ran %d", n)
	}
	// while a manual run is going on the second is busy
	started := make(chan struct{})
	release := make(chan struct{})
	svc1.Query = func(ctx context.Context, p dbscan.Params, req dbscan.QueryRequest) (dbscan.QueryResult, error) {
		close(started)
		<-release
		return dbscan.QueryResult{Columns: personCols, Rows: rows}, nil
	}
	done := make(chan error, 1)
	go func() { _, err := svc1.Sync(ctx, src.ID, "admin", TriggerManual); done <- err }()
	<-started
	if _, err := svc2.Sync(ctx, src.ID, "admin", TriggerManual); !errors.Is(err, ErrBusy) {
		t.Fatalf("want busy, got %v", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestRunHistoryIsPruned(t *testing.T) {
	svc, _, db := pgEnv(t)
	ctx := context.Background()
	src, _ := svc.Store.Create(ctx, goodInput(), "admin", time.Now())
	for i := 0; i < RunsKept+5; i++ {
		rid, err := svc.Store.StartRun(ctx, src.ID, TriggerManual, "admin")
		if err != nil {
			t.Fatal(err)
		}
		if err := svc.Store.FinishRun(ctx, src.ID, rid, directory.SyncCounts{}, "", "", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	_ = db.QueryRow(`SELECT count(*) FROM directory_db_sync_runs WHERE source_id=$1`, src.ID).Scan(&n)
	if n != RunsKept {
		t.Fatalf("kept %d runs, want %d", n, RunsKept)
	}
}
