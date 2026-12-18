// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/chbackup"
	"github.com/qubesight/control-plane/internal/s3lite"
)

// ClickHouse BACKUP / RESTORE run as asynchronous operations observed from here (internal/chbackup): the server never waits, the wait is bounded by the request's deadline and by
// QUBESIGHT_CH_BACKUP_WAIT_SEC, and an operation that outlives the wait is cancelled on the server. This file is the product's side of it: progress for the run record, the
// reachability abort, the bilingual error and the state the destination is left in.

// chRunProgressEvery: the run record is refreshed at most this often.
const chRunProgressEvery = 15 * time.Second

// chRunProgressLogEvery: a log line at most this often (a long backup shows signs of life without filling the log).
const chRunProgressLogEvery = 5 * time.Minute

// progressDetail is the progress of a running operation as it is written into the run record and the job stage ("progress" key).
func progressDetail(p chbackup.Progress) map[string]any {
	// cap_s is the hard cap of the wait (QUBESIGHT_CH_BACKUP_WAIT_SEC): the screen shows "elapsed of at most cap" so a long operation is not mistaken for a hung one.
	d := map[string]any{"status": p.Status, "elapsed_s": round2(p.Elapsed.Seconds()), "updated_at": time.Now().UTC().Format(time.RFC3339), "cap_s": int64(chbackup.MaxWait().Seconds())}
	if p.FilesRead > 0 { // RESTORE: what has been read from the backup
		d["files_read"] = p.FilesRead
	}
	if p.BytesRead > 0 {
		d["bytes_read"] = p.BytesRead
	}
	if p.Files > 0 {
		d["files"] = p.Files
	}
	if p.TotalSize > 0 {
		d["bytes"] = p.TotalSize
	}
	if p.Uncompressed > 0 {
		d["uncompressed_bytes"] = p.Uncompressed
	}
	if p.Compressed > 0 {
		d["compressed_bytes"] = p.Compressed
	}
	return d
}

// chRunProgress writes the progress of the running BACKUP into the run's detail (detail.progress) so that a backup of many hours does not look dead; finishRun replaces the detail
// at the end. Throttled; a failed write is ignored.
func (s *BackupService) chRunProgress(runID int64) func(chbackup.Progress) {
	var mu sync.Mutex
	var lastWrite, lastLog time.Time
	return func(p chbackup.Progress) {
		mu.Lock()
		now := time.Now()
		write := now.Sub(lastWrite) >= chRunProgressEvery
		logIt := now.Sub(lastLog) >= chRunProgressLogEvery
		if write {
			lastWrite = now
		}
		if logIt {
			lastLog = now
		}
		mu.Unlock()
		if logIt && p.Elapsed > time.Minute {
			log.Printf("[backup] ClickHouse BACKUP %s is running: %d files, %d MB written, %s", p.ID, p.Files, p.TotalSize>>20, p.Elapsed.Round(time.Second))
		}
		if !write || runID == 0 || s.db() == nil {
			return
		}
		b, err := json.Marshal(map[string]any{"progress": progressDetail(p)})
		if err != nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = s.db().ExecContext(ctx, `UPDATE backup_runs SET detail = detail || $2::jsonb WHERE id = $1 AND status = 'running'`, runID, string(b))
	}
}

// chRestoreProgress is the callback of one running RESTORE (a verification restore, a disaster restore): the same record as a BACKUP writes (progressDetail: files and bytes read from the
// backup, time against the cap) plus the table it belongs to ("table", "table_no" of "tables_total"), passed to write at most every `every`. The screens render both with one compact line
// (ui backupProgress.ts). chbackup calls it from the goroutine that waits for the RESTORE, so a write needs no lock of its own.
func chRestoreProgress(table string, no, total int, every time.Duration, write func(map[string]any)) func(chbackup.Progress) {
	var last time.Time
	return func(p chbackup.Progress) {
		if !last.IsZero() && time.Since(last) < every {
			return
		}
		last = time.Now()
		d := progressDetail(p)
		if table != "" {
			d["table"] = table
		}
		if total > 0 {
			d["table_no"], d["tables_total"] = no, total
		}
		write(d)
	}
}

// writeRunProgress stores a restore's progress in the detail of the backup run that is verifying itself (the run stays "running" until the verification ends; closeRun replaces the detail).
func (s *BackupService) writeRunProgress(runID int64) func(map[string]any) {
	return func(d map[string]any) { s.mergeProgress(runID, "detail", `status = 'running'`, d) }
}

// writeVerifyProgress stores the progress of a full verification in the run's verify_summary (it carries status "running" until setVerification replaces it).
func (s *BackupService) writeVerifyProgress(runID int64) func(map[string]any) {
	return func(d map[string]any) {
		s.mergeProgress(runID, "verify_summary", `verify_summary->>'status' = 'running'`, d)
	}
}

// mergeProgress sets the "progress" key of a jsonb column of a run. column and guard are constants of this file, never input. A failed write is ignored.
func (s *BackupService) mergeProgress(runID int64, column, guard string, d map[string]any) {
	if runID == 0 || s.db() == nil {
		return
	}
	b, err := json.Marshal(map[string]any{"progress": d})
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _ = s.db().ExecContext(ctx, `UPDATE backup_runs SET `+column+` = COALESCE(`+column+`, '{}'::jsonb) || $2::jsonb WHERE id = $1 AND `+guard, runID, string(b))
}

// chBackupAbort: while the backup location is the locked store the reachability gate of the archive also guards the backup: the moment the store becomes unreachable the
// BACKUP is cancelled instead of waiting for the cap (the same rule as for the archive statements, chmem/archiveguard.go). nil for any other location.
func (s *BackupService) chBackupAbort(cfg BackupConfig) func(context.Context) error {
	if cfg.Method != BackupMethodMinIO || s.a == nil || s.a.ColdTier == nil {
		return nil
	}
	return func(context.Context) error {
		if d, ok := s.a.ColdTier.reachCached(); ok && !d.Up {
			return archiveDownError(d)
		}
		return nil
	}
}

// chBackupErr turns the outcome of chbackup into a bilingual error (Error() is the Turkish text stored in the run record; the English twin is registered so that a stored text can be
// shown in English). The secret key is masked in both.
func chBackupErr(err error, secret string) error {
	if err == nil {
		return nil
	}
	l := locOfErr(err)
	tr, en := maskSecret(l.TR, secret), maskSecret(l.EN, secret)
	locRegister(tr, en)
	return &locErr{tr: tr, en: en, cause: err}
}

// chRestoreProblem is the text of a failed RESTORE for a verification summary (Turkish, the English twin registered), secret masked.
func chRestoreProblem(err error, secret string) string { return chRestoreProblemFor("", err, secret) }

// chRestoreProblemFor is chRestoreProblem behind a prefix ("table: ") that is the same in both languages.
func chRestoreProblemFor(prefix string, err error, secret string) string {
	if err == nil {
		return ""
	}
	l := locOfErr(err)
	tr, en := prefix+maskSecret(l.TR, secret), prefix+maskSecret(l.EN, secret)
	locRegister(tr, en)
	return tr
}

// chBackupFailureDetail says in which state the destination was left after a BACKUP that did not finish and removes what can be removed. It is the "detail" of the failed run record:
//
//	destination = "untouched"          nothing was sent (a running operation, an unreadable system.backups) or the server refused the statement
//	              "clean"              the operation ended and the folder holds no file
//	              "partial_removed"    the operation ended without a .backup file and its files were deleted (never valid)
//	              "partial_left"       the same, but the files could not be deleted (locked store, store unreachable): the folder has no .backup file, so it is never used as a base
//	              "complete"           the operation ended after the .backup file was written: a usable backup that the run record does not claim (kept, not deleted)
//	              "unknown"            the server may still be running the operation (the cancellation was not confirmed, the operation vanished): nothing is touched
//
// A failed or cancelled backup is never recorded as good: the run is closed as failed with the error text.
func (s *BackupService) chBackupFailureDetail(ctx context.Context, cfg BackupConfig, sub string, err error) map[string]any {
	d := map[string]any{"folder": sub + "/", "failed_kind": "clickhouse_backup"}
	var e *chbackup.Error
	if !errors.As(err, &e) {
		d["destination"] = "unknown"
		return d
	}
	if e.ID != "" {
		d["clickhouse_backup_id"] = e.ID
	}
	// The kind and the stop reason as codes: the screen renders the outcome in the language of the user from these, not from the (stored) text.
	d["error_kind"], d["stop_reason"] = chErrorKindCode(e.Kind), chStopReasonCode(e.Reason)
	d["waited_s"] = int64(e.Waited.Seconds())
	if e.Status != "" {
		d["clickhouse_status"] = e.Status
	}
	switch e.Kind {
	case chbackup.KindNotSubmitted, chbackup.KindSubmit:
		d["destination"] = "untouched"
	case chbackup.KindUnconfirmed, chbackup.KindLost:
		d["destination"] = "unknown"
		if e.Kind == chbackup.KindUnconfirmed {
			d["may_still_run"] = true
		}
	default: // KindFailed, KindStopped: the operation has ended
		d["destination"], d["objects_left"] = s.sweepPartialCH(ctx, cfg, sub)
	}
	return d
}

// chErrorKindCode is the code of how an operation ended without a result (the UI keys assurance.continuity.chFail.kind.*).
func chErrorKindCode(k chbackup.Kind) string {
	switch k {
	case chbackup.KindNotSubmitted:
		return "not_submitted"
	case chbackup.KindSubmit:
		return "submit"
	case chbackup.KindFailed:
		return "failed"
	case chbackup.KindStopped:
		return "stopped"
	case chbackup.KindUnconfirmed:
		return "unconfirmed"
	case chbackup.KindLost:
		return "lost"
	}
	return "unknown"
}

// chStopReasonCode is the code of why this side ended the wait ("" when it did not: the server ended the operation).
func chStopReasonCode(reason string) string {
	switch reason {
	case "":
		return ""
	case "deadline exceeded":
		return "deadline"
	case "cancelled":
		return "cancelled"
	case "time cap reached":
		return "cap"
	}
	return "other" // a caller's Abort text (the locked store became unreachable), an unreadable system.backups, ...
}

// sweepPartialCH removes the files of an ended backup that has no .backup file. The folder is unique to the run (its name is the start time), nothing else writes there.
func (s *BackupService) sweepPartialCH(ctx context.Context, cfg BackupConfig, sub string) (string, int) {
	cl, err := cfg.s3Client()
	if err != nil {
		return "partial_left", -1
	}
	return sweepPartialIn(ctx, cl, cfg.S3.Bucket, sub)
}

// chObjectStore is the part of the S3 client the sweep needs.
type chObjectStore interface {
	List(ctx context.Context, bucket, prefix string) ([]s3lite.Object, error)
	Delete(ctx context.Context, bucket, key string) error
}

func sweepPartialIn(ctx context.Context, cl chObjectStore, bucket, sub string) (string, int) {
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	objs, err := cl.List(sctx, bucket, sub+"/")
	if err != nil {
		return "partial_left", -1
	}
	if len(objs) == 0 {
		return "clean", 0
	}
	for _, o := range objs {
		if o.Key == sub+"/.backup" {
			return "complete", len(objs)
		}
	}
	left := 0
	for _, o := range objs {
		if err := cl.Delete(sctx, bucket, o.Key); err != nil {
			left++
		}
	}
	if left > 0 {
		log.Printf("[backup] the unfinished ClickHouse backup folder %s could not be fully removed (%d of %d objects left): it has no .backup file and is never used", sub, left, len(objs))
		return "partial_left", left
	}
	log.Printf("[backup] the unfinished ClickHouse backup folder %s was removed (%d objects)", sub, len(objs))
	return "partial_removed", 0
}

// backupNowProgress is the callback the "Back up now" job registers for its stage: the stage detail shows the running BACKUP (the job record is saved at most every chRunProgressEvery).
func backupNowProgress(st *BackupNowStage, save func()) func(chbackup.Progress) {
	var last time.Time
	return func(p chbackup.Progress) {
		if time.Since(last) < chRunProgressEvery {
			return
		}
		last = time.Now()
		st.Detail = map[string]any{"progress": progressDetail(p)}
		save()
	}
}
