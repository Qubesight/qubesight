// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/chbackup"
	"github.com/qubesight/control-plane/internal/s3lite"
	"github.com/qubesight/control-plane/internal/s3lite/s3litetest"
)

// A BACKUP / RESTORE that did not finish reaches the run record in Turkish with its English twin, the secret key never in either, and still matches chbackup.ErrNotFinished.
func TestChBackupErrIsBilingualMaskedAndMatchable(t *testing.T) {
	raw := &chbackup.Error{Verb: "BACKUP", ID: "11111111-2222", Kind: chbackup.KindFailed, Waited: 90 * time.Second, ServerErr: "Code: 499. key SKSECRET refused"}
	err := chBackupErr(raw, "SKSECRET")
	if strings.Contains(err.Error(), "SKSECRET") {
		t.Fatalf("secret leaked: %v", err)
	}
	if !strings.Contains(err.Error(), "başarısız oldu") || strings.Contains(err.Error(), "failed after") {
		t.Fatalf("the stored text is Turkish: %q", err.Error())
	}
	l := locOfErr(err)
	if !strings.Contains(l.EN, "failed after 1m30s") || strings.Contains(l.EN, "SKSECRET") || textLooksTurkish(l.EN) {
		t.Fatalf("EN: %q", l.EN)
	}
	if !errors.Is(err, chbackup.ErrNotFinished) {
		t.Fatal("ErrNotFinished must survive the wrapping")
	}
	// The stored (Turkish) text alone is enough to show the English later (the run record, the verification summary).
	if en := backupRunTextEN(err.Error()); !strings.Contains(en, "failed after") {
		t.Fatalf("stored text without English: %q", en)
	}
	// A wrapped one keeps its frame in Turkish and gets the English of the inner part.
	w := locOfErr(fmt.Errorf("yedek koşusu: %w", raw))
	if !strings.HasPrefix(w.TR, "yedek koşusu: ") || !strings.Contains(w.TR, "başarısız") || !strings.Contains(w.EN, "failed after") {
		t.Fatalf("wrapped: %q / %q", w.TR, w.EN)
	}
}

// The Turkish text says "durduruldu" (stopped): the UI term standard (ui/scripts/tr-terms.test.cjs, owner decision Dec 9) allows "iptal" only for revoking a key, session or record, never for a job that was stopped.
func TestChRestoreProblemCarriesPrefixAndTwin(t *testing.T) {
	raw := &chbackup.Error{Verb: "RESTORE", ID: "x", Kind: chbackup.KindStopped, Reason: "deadline exceeded", Status: chbackup.StatusRestoreCancelled, Waited: time.Minute, Cause: context.DeadlineExceeded}
	tr := chRestoreProblemFor("global_db_activity_logs: ", raw, "SK")
	if !strings.HasPrefix(tr, "global_db_activity_logs: ") || !strings.Contains(tr, "durduruldu") || !strings.Contains(tr, "yarım dolu") {
		t.Fatalf("tr: %q", tr)
	}
	if en := backupRunTextEN(tr); !strings.Contains(en, "cancelled on the server") || !strings.Contains(en, "half-filled") || !strings.HasPrefix(en, "global_db_activity_logs: ") {
		t.Fatalf("en: %q", en)
	}
	// A plain error passes through unchanged.
	if got := chRestoreProblem(errors.New("x"), "SK"); got != "x" {
		t.Fatalf("plain: %q", got)
	}
	if chRestoreProblem(nil, "SK") != "" {
		t.Fatal("nil")
	}
}

// What the failed run record says about the destination, per outcome: never "good", never a deletion while the server may still be writing.
func TestChBackupFailureDetailStatesTheDestination(t *testing.T) {
	s := &BackupService{}
	cfg := BackupConfig{} // S3 not enabled: a sweep cannot even list
	ctx := context.Background()
	cases := []struct {
		e    *chbackup.Error
		want string
	}{
		{&chbackup.Error{Verb: "BACKUP", Kind: chbackup.KindNotSubmitted, Reason: "another BACKUP/RESTORE is still running on the server"}, "untouched"},
		{&chbackup.Error{Verb: "BACKUP", Kind: chbackup.KindSubmit, ServerErr: "refused"}, "untouched"},
		{&chbackup.Error{Verb: "BACKUP", ID: "i", Kind: chbackup.KindUnconfirmed, Status: chbackup.StatusCreating}, "unknown"},
		{&chbackup.Error{Verb: "BACKUP", ID: "i", Kind: chbackup.KindLost}, "unknown"},
		{&chbackup.Error{Verb: "BACKUP", ID: "i", Kind: chbackup.KindStopped, Status: chbackup.StatusBackupCancelled}, "partial_left"}, // the store cannot be listed here
	}
	for _, c := range cases {
		d := s.chBackupFailureDetail(ctx, cfg, "backups/clickhouse/20261215-010000", c.e)
		if d["destination"] != c.want {
			t.Errorf("%v: destination = %v, want %s", c.e.Kind, d["destination"], c.want)
		}
	}
	if d := s.chBackupFailureDetail(ctx, cfg, "x", &chbackup.Error{Kind: chbackup.KindUnconfirmed}); d["may_still_run"] != true {
		t.Fatalf("an unconfirmed cancellation must say the operation may still run: %v", d)
	}
	if d := s.chBackupFailureDetail(ctx, cfg, "x", errors.New("other")); d["destination"] != "unknown" {
		t.Fatalf("a foreign error says nothing about the destination: %v", d)
	}
}

func TestFailureDetailCarriesTheKindAndTheReasonAsCodes(t *testing.T) {
	s := &BackupService{}
	for _, c := range []struct {
		e            *chbackup.Error
		kind, reason string
	}{
		{&chbackup.Error{Verb: "BACKUP", Kind: chbackup.KindStopped, Reason: "deadline exceeded", Waited: 90 * time.Second}, "stopped", "deadline"},
		{&chbackup.Error{Verb: "BACKUP", Kind: chbackup.KindStopped, Reason: "time cap reached"}, "stopped", "cap"},
		{&chbackup.Error{Verb: "BACKUP", Kind: chbackup.KindUnconfirmed, Reason: "cancelled"}, "unconfirmed", "cancelled"},
		{&chbackup.Error{Verb: "BACKUP", Kind: chbackup.KindStopped, Reason: "the archive is unreachable"}, "stopped", "other"},
		{&chbackup.Error{Verb: "BACKUP", Kind: chbackup.KindFailed, ServerErr: "x"}, "failed", ""},
		{&chbackup.Error{Verb: "BACKUP", Kind: chbackup.KindLost}, "lost", ""},
		{&chbackup.Error{Verb: "BACKUP", Kind: chbackup.KindNotSubmitted, Reason: "system.backups could not be read"}, "not_submitted", "other"},
	} {
		d := s.chBackupFailureDetail(context.Background(), BackupConfig{}, "x", c.e)
		if d["error_kind"] != c.kind || d["stop_reason"] != c.reason {
			t.Errorf("%v/%q: %v / %v, want %s / %s", c.e.Kind, c.e.Reason, d["error_kind"], d["stop_reason"], c.kind, c.reason)
		}
	}
}

func TestProgressDetailCarriesTheCapAndRestoreCounters(t *testing.T) {
	t.Setenv("QUBESIGHT_CH_BACKUP_WAIT_SEC", "7200")
	d := progressDetail(chbackup.Progress{Status: "RESTORING", FilesRead: 7, BytesRead: 4096, Elapsed: time.Minute})
	if d["cap_s"] != int64(7200) || d["files_read"] != uint64(7) || d["bytes_read"] != uint64(4096) {
		t.Fatalf("%v", d)
	}
}

func TestSweepPartialRemovesAFolderWithoutBackupFileOnly(t *testing.T) {
	srv := s3litetest.Start(t)
	ctx := context.Background()
	cl := srv.Client
	put := func(key string) {
		t.Helper()
		if err := cl.Put(ctx, "b", key, strings.NewReader("x"), 1, "2d711642b726b04401627ca9fbac32f5c8530fb1903cc4db02258717921a4881"); err != nil {
			t.Fatal(err)
		}
	}
	// An empty folder.
	if st, n := sweepPartialIn(ctx, cl, "b", "backups/clickhouse/empty"); st != "clean" || n != 0 {
		t.Fatalf("empty: %s %d", st, n)
	}
	// A partial backup: data files, no .backup. Its neighbour (a finished backup with a similar name prefix) is untouched.
	put("backups/clickhouse/20261215-010000/data/db/t/all_1_1_0/data.bin")
	put("backups/clickhouse/20261215-010000/metadata/db/t.sql")
	put("backups/clickhouse/20261215-0100005/.backup")
	if st, n := sweepPartialIn(ctx, cl, "b", "backups/clickhouse/20261215-010000"); st != "partial_removed" || n != 0 {
		t.Fatalf("partial: %s %d", st, n)
	}
	objs, _ := cl.List(ctx, "b", "backups/clickhouse/")
	if len(objs) != 1 || objs[0].Key != "backups/clickhouse/20261215-0100005/.backup" {
		t.Fatalf("only the unfinished folder may go: %+v", objs)
	}
	// A folder whose .backup was written: complete, kept (it is a usable backup the run record does not claim).
	put("backups/clickhouse/20261216-010000/data/db/t/all_1_1_0/data.bin")
	put("backups/clickhouse/20261216-010000/.backup")
	if st, n := sweepPartialIn(ctx, cl, "b", "backups/clickhouse/20261216-010000"); st != "complete" || n != 2 {
		t.Fatalf("complete: %s %d", st, n)
	}
	if objs, _ := cl.List(ctx, "b", "backups/clickhouse/20261216-010000/"); len(objs) != 2 {
		t.Fatalf("a complete backup must not be deleted: %+v", objs)
	}
}

// A store that refuses the delete (the locked store before its retention ends) leaves the files and says so.
type refusingStore struct{ objs []s3lite.Object }

func (r refusingStore) List(context.Context, string, string) ([]s3lite.Object, error) {
	return r.objs, nil
}
func (refusingStore) Delete(context.Context, string, string) error {
	return errors.New("object is locked")
}

func TestSweepPartialReportsWhatItCouldNotDelete(t *testing.T) {
	st, n := sweepPartialIn(context.Background(), refusingStore{objs: []s3lite.Object{{Key: "p/a"}, {Key: "p/b"}}}, "b", "p")
	if st != "partial_left" || n != 2 {
		t.Fatalf("%s %d", st, n)
	}
}

func TestProgressDetailOmitsUnknownCounters(t *testing.T) {
	d := progressDetail(chbackup.Progress{Status: chbackup.StatusCreating, Files: 3, TotalSize: 1 << 20, Elapsed: 90 * time.Second})
	if d["files"] != uint64(3) || d["bytes"] != uint64(1<<20) || d["elapsed_s"] != 90.0 {
		t.Fatalf("%v", d)
	}
	if _, ok := d["compressed_bytes"]; ok {
		t.Fatalf("an unknown counter must be left out: %v", d)
	}
}
