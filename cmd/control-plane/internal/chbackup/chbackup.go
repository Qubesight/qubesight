// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package chbackup runs ClickHouse BACKUP and RESTORE without ever waiting for them on the server.
//
// Why: a synchronous BACKUP / RESTORE holds its statement (and its memory and its per-user memory share) until the operation ends. The client cannot end that wait: when the Go
// side gives up (context deadline, cancelled request) the server-side operation goes on. Against a store that does not answer (a dead S3 / MinIO endpoint) it can go on for hours
// ("BACKUP hangs for hours on a dead store", lab job 12), and a stuck statement piles up exactly like the mutation waits of the 14 December incident (see internal/chmut).
//
// The rule is the one of chmut: the server never waits, the caller does, and the caller's wait is bounded.
//
//   - The statement is sent as `BACKUP|RESTORE ... SETTINGS ..., id = '<uuid>' ASYNC` with a query id of our own. The server answers at once with (id, CREATING_BACKUP|RESTORING)
//     and runs the operation in the background (https://clickhouse.com/docs/operations/backup, "Synchronous vs asynchronous backups").
//   - Completion is observed from Go by polling system.backups by id (https://clickhouse.com/docs/operations/system-tables/backups): status CREATING_BACKUP / RESTORING = running,
//     BACKUP_CREATED / RESTORED = done, BACKUP_FAILED / RESTORE_FAILED / BACKUP_CANCELLED / RESTORE_CANCELLED = ended without a result. Anything else is NOT a success.
//   - The poll is bounded by the caller's context and by a hard cap (QUBESIGHT_CH_BACKUP_WAIT_SEC, default 12 h, see MaxWait). When either ends the wait, the operation is
//     CANCELLED on the server (KILL QUERY on our query id; the docs name KILL QUERY as the way to cancel an ASYNC backup, see the description of fsync_backup_files in the page above)
//     and the cancellation is confirmed from system.backups before the call returns. The returned *Error says what state the destination is in.
//   - An operation that is still running on the server is never started a second time: ClickHouse allows one BACKUP and one RESTORE at a time by default (allow_concurrent_backups /
//     allow_concurrent_restores, same page), so a new statement is refused with a clear message while system.backups shows a running one.
//
// What the destination looks like after each outcome (the only thing a caller may rely on):
//   - success: complete (the backup's .backup file is written last, a restore has attached every part). Only this outcome may be recorded as good.
//   - failed / cancelled / stopped: a BACKUP is incomplete. ClickHouse removes the files of a failed backup on a best-effort basis (not documented per version); a folder that has no
//     .backup file is never usable and the product never picks it as a base. A RESTORE is not transactional (https://clickhouse.com/docs/operations/system-tables/backups, "Restore
//     atomicity"): parts of a table may be attached already, so the target table must be treated as half-filled (the callers restore into a temporary table and drop it, or redo the table).
//   - unconfirmed: the server still reports the operation as running after the cancellation request (an old server that does not stop an ASYNC operation on KILL QUERY, or an
//     unreachable server). Nothing is known about the destination; the next BACKUP / RESTORE is refused until system.backups shows the operation ended.
//
// The package has no dependency on the rest of the product.
package chbackup

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/google/uuid"
)

// Conn is the part of the ClickHouse driver connection the package needs.
type Conn interface {
	Exec(ctx context.Context, query string, args ...any) error
	Query(ctx context.Context, query string, args ...any) (driver.Rows, error)
}

// Status values of system.backups.status (Enum8).
const (
	StatusCreating         = "CREATING_BACKUP"
	StatusCreated          = "BACKUP_CREATED"
	StatusBackupFailed     = "BACKUP_FAILED"
	StatusRestoring        = "RESTORING"
	StatusRestored         = "RESTORED"
	StatusRestoreFailed    = "RESTORE_FAILED"
	StatusBackupCancelled  = "BACKUP_CANCELLED"
	StatusRestoreCancelled = "RESTORE_CANCELLED"
)

func running(status string) bool { return status == StatusCreating || status == StatusRestoring }
func succeeded(status string) bool {
	return status == StatusCreated || status == StatusRestored
}

// QueryIDPrefix: the query id of every statement sent by this package starts with it (the id continues with the operation id).
const QueryIDPrefix = "qs-bkp-"

// ---- configuration ----

const (
	defaultMaxWait = 12 * time.Hour
	// maxWaitCeiling: the "Back up now" record and the stale-run sweep (assurance_backup.go staleRunAge) treat a run older than 24 h as interrupted; a cap above 23 h would let that
	// sweep close the record of a run that is still going.
	maxWaitCeiling = 23 * time.Hour
)

// MaxWait is the hard cap of the wait for one BACKUP or RESTORE (QUBESIGHT_CH_BACKUP_WAIT_SEC, default 43200 s = 12 h, at most 82800 s = 23 h); the caller's own deadline wins when it is
// shorter. When the cap ends the wait the operation is cancelled on the server.
func MaxWait() time.Duration {
	if v := strings.TrimSpace(os.Getenv("QUBESIGHT_CH_BACKUP_WAIT_SEC")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			d := time.Duration(n) * time.Second
			if d > maxWaitCeiling {
				d = maxWaitCeiling
			}
			return d
		}
	}
	return defaultMaxWait
}

// Test hooks (production values below).
var (
	pollFirst = 500 * time.Millisecond
	pollMax   = 5 * time.Second
	// readFailGrace: how long system.backups may stay unreadable before the operation is cancelled (a short network blip must not cost a multi-hour backup).
	readFailGrace = 3 * time.Minute
	// killGrace: how long, after the cancellation request, the operation may take to show as ended in system.backups.
	killGrace = 90 * time.Second
	// killRetry: the cancellation request is repeated this often within killGrace.
	killRetry = 5 * time.Second
	// abortEvery: how often the caller's Abort check is asked while the operation runs.
	abortEvery = 10 * time.Second
	// findGrace: how long a just-submitted operation may take to show up in system.backups.
	findGrace = 30 * time.Second
	// progressEvery: the progress callback is called at least this often (and at once when a counter changed).
	progressEvery = 30 * time.Second
	// cancelPoll: how often system.backups is read while a cancellation is confirmed.
	cancelPoll = time.Second
	// detached: the time given to the checks and the cancellation that run after the caller's context ended.
	detached = 20 * time.Second
)

// ---- statement ----

// Spec is a BACKUP or RESTORE statement without the parts this package owns (the id setting and ASYNC).
type Spec struct {
	Verb     string   // "BACKUP" or "RESTORE"
	What     string   // "TABLE `db`.`t`", "DATABASE `db` EXCEPT TABLES ...", "TABLE `a`.`t` AS `b`.`t2`"
	Location string   // "S3('...', '...', '...')": the destination of a BACKUP, the source of a RESTORE
	Settings []string // "base_backup = S3(...)", "create_table = 0": every setting but id and async
}

func (s Spec) valid() bool {
	return (s.Verb == "BACKUP" || s.Verb == "RESTORE") && strings.TrimSpace(s.What) != "" && strings.TrimSpace(s.Location) != ""
}

// Statement is the text sent to the server for operation id.
func (s Spec) Statement(id string) string {
	dir := "TO"
	if s.Verb == "RESTORE" {
		dir = "FROM"
	}
	settings := append(append([]string{}, s.Settings...), "id = '"+id+"'")
	return fmt.Sprintf("%s %s %s %s SETTINGS %s ASYNC", s.Verb, s.What, dir, s.Location, strings.Join(settings, ", "))
}

// ---- progress ----

// Progress is what system.backups says about the running operation. A column the server does not have stays 0.
type Progress struct {
	ID           string
	Status       string
	Files        uint64 // num_files: files written to the backup so far
	TotalSize    uint64 // total_size: bytes of the backup's files
	Uncompressed uint64
	Compressed   uint64
	FilesRead    uint64 // RESTORE: files read from the backup
	BytesRead    uint64 // RESTORE: bytes read from the backup
	Elapsed      time.Duration
}

type progressKey struct{}

// WithProgress registers a callback that receives the progress of every operation run with ctx (called from the polling goroutine; keep it short). It is called when a counter changed
// and at least every 30 s, so that a long operation shows signs of life.
// A context that already carries a callback keeps it: both are called (the run record and the "Back up now" job each report their own).
func WithProgress(ctx context.Context, fn func(Progress)) context.Context {
	if prev := progressFn(ctx); prev != nil {
		inner := fn
		fn = func(p Progress) { prev(p); inner(p) }
	}
	return context.WithValue(ctx, progressKey{}, fn)
}

func progressFn(ctx context.Context) func(Progress) {
	fn, _ := ctx.Value(progressKey{}).(func(Progress))
	return fn
}

// Options tune one Run.
type Options struct {
	// Redact is applied to every text that came from the server (and to the statement) before it goes into an error or a log line (secret keys). nil = DefaultRedact.
	Redact func(string) string
	// Abort is asked every few seconds while the operation runs; a non-nil result cancels the operation and is returned as the cause (the archive reachability gate: a backup that
	// writes to the locked store is stopped the moment the store becomes unreachable instead of waiting for the cap).
	Abort func(ctx context.Context) error
}

// Result of a successful Run.
type Result struct {
	ID       string
	Status   string // BACKUP_CREATED or RESTORED
	Elapsed  time.Duration
	Progress Progress // the last reading
}

// ---- errors ----

// Kind says how an operation ended without a result.
type Kind int

const (
	// KindNotSubmitted: nothing was sent (a running operation exists, system.backups is unreadable, the statement is malformed). The destination is untouched.
	KindNotSubmitted Kind = iota + 1
	// KindSubmit: the server refused the statement (the text is the server's).
	KindSubmit
	// KindFailed: the server ended the operation with BACKUP_FAILED / RESTORE_FAILED.
	KindFailed
	// KindStopped: this side ended the wait (deadline, cancellation, cap, Abort) and the server confirmed that the operation ended.
	KindStopped
	// KindUnconfirmed: this side ended the wait and asked the server to cancel, but the server still reports the operation as running (or cannot be asked).
	KindUnconfirmed
	// KindLost: the operation is no longer in system.backups (the server restarted: the table is not persistent).
	KindLost
)

// ErrNotFinished matches (errors.Is) every *Error: the operation did not end with a result.
var ErrNotFinished = errors.New("clickhouse backup/restore not finished")

// errWaitCap is the cause of a stop that ran into the hard cap (no caller deadline came first).
var errWaitCap = errors.New("backup/restore wait cap reached")

// Error is the outcome of an operation that did not finish with a result.
type Error struct {
	Verb      string // BACKUP or RESTORE
	ID        string
	Kind      Kind
	Waited    time.Duration
	Status    string // the last status system.backups showed ("" = never read)
	ServerErr string // the server's own text (redacted)
	Reason    string // why this side stopped (deadline / cancelled / cap / abort text)
	Cause     error
}

func (e *Error) Is(target error) bool { return target == ErrNotFinished }
func (e *Error) Unwrap() error        { return e.Cause }

// Error is the English text (the convention of chmut.PendingError; the API layer shows the pair from Texts).
func (e *Error) Error() string { _, en := e.Texts(); return en }

// Texts is the message in both languages.
func (e *Error) Texts() (tr, en string) {
	verb := e.Verb
	if verb == "" {
		verb = "BACKUP"
	}
	id := ""
	if e.ID != "" {
		id = " (" + e.ID + ")"
	}
	w := e.Waited.Round(time.Second)
	var destTR, destEN string
	switch e.Verb {
	case "RESTORE":
		destTR = "Geri yüklenen tablo yarım dolu sayılır (RESTORE geri alınmaz): geçici tablo atılır ya da tablo yeniden yüklenir."
		destEN = "The restored table counts as half-filled (RESTORE is not rolled back): the temporary table is dropped or the table is restored again."
	default:
		destTR = "Yedek yeri: yarım yedek geçerli sayılmaz; .backup dosyası olmayan klasör hiçbir zaman taban olarak kullanılmaz."
		destEN = "Destination: a partial backup is never valid; a folder without a .backup file is never used as a base."
	}
	switch e.Kind {
	case KindNotSubmitted:
		en = fmt.Sprintf("ClickHouse %s was NOT started: %s", verb, e.Reason)
		tr = fmt.Sprintf("ClickHouse %s başlatılmadı: %s", verb, e.reasonTR())
		if e.ServerErr != "" {
			en += " (" + e.ServerErr + ")"
			tr += " (" + e.ServerErr + ")"
		}
	case KindSubmit:
		en = fmt.Sprintf("ClickHouse %s was refused by the server: %s", verb, e.ServerErr)
		tr = fmt.Sprintf("ClickHouse %s sunucu tarafından reddedildi: %s", verb, e.ServerErr)
	case KindFailed:
		en = fmt.Sprintf("ClickHouse %s%s failed after %s: %s. %s", verb, id, w, e.ServerErr, destEN)
		tr = fmt.Sprintf("ClickHouse %s%s %s sonra başarısız oldu: %s. %s", verb, id, w, e.ServerErr, destTR)
	case KindStopped:
		en = fmt.Sprintf("ClickHouse %s%s did not finish (%s after %s) and was cancelled on the server (status %s). %s", verb, id, e.Reason, w, e.Status, destEN)
		tr = fmt.Sprintf("ClickHouse %s%s bitmedi (%s, %s sonra) ve sunucuda durduruldu (durum %s). %s", verb, id, e.reasonTR(), w, e.Status, destTR)
	case KindUnconfirmed:
		en = fmt.Sprintf("ClickHouse %s%s did not finish (%s after %s); it was asked to cancel but the server still reports it as running (status %s). It may still be running and may still write; its destination state is unknown and no new BACKUP/RESTORE is started until it ends",
			verb, id, e.Reason, w, e.Status)
		tr = fmt.Sprintf("ClickHouse %s%s bitmedi (%s, %s sonra); durdurma istendi ama sunucu hâlâ çalışıyor diyor (durum %s). Çalışmaya ve yazmaya devam ediyor olabilir; yedek yerinin durumu bilinmiyor, bitene kadar yeni BACKUP/RESTORE başlatılmaz",
			verb, id, e.reasonTR(), w, e.Status)
	case KindLost:
		en = fmt.Sprintf("ClickHouse %s%s is no longer listed in system.backups (the server restarted: the table is not persistent); it did not finish. %s", verb, id, destEN)
		tr = fmt.Sprintf("ClickHouse %s%s artık system.backups içinde yok (sunucu yeniden başladı: tablo kalıcı değil); bitmedi. %s", verb, id, destTR)
	default:
		en, tr = "ClickHouse "+verb+" did not finish", "ClickHouse "+verb+" bitmedi"
	}
	return tr, en
}

// reasonTR is the Turkish of the stop reason (the reasons this package produces; a caller's Abort text stays as it is).
func (e *Error) reasonTR() string {
	switch e.Reason {
	case "deadline exceeded":
		return "süre doldu"
	case "cancelled":
		return "istekten vazgeçildi"
	case "time cap reached":
		return "üst süre doldu"
	case "system.backups could not be read":
		return "system.backups okunamadı"
	case "another BACKUP/RESTORE is still running on the server":
		return "sunucuda başka bir BACKUP/RESTORE hâlâ çalışıyor"
	case "the statement is incomplete":
		return "ifade eksik"
	case "the operation was not registered on the server":
		return "işlem sunucuda kaydedilmedi"
	}
	for _, p := range [][2]string{
		{"connection error while starting: ", "başlatılırken bağlantı hatası: "},
		{"the operation did not show up in system.backups within ", "işlem system.backups içinde şu sürede görünmedi: "},
	} {
		if rest, ok := strings.CutPrefix(e.Reason, p[0]); ok {
			return p[1] + rest
		}
	}
	return e.Reason
}

// DefaultRedact hides the credentials of S3('url', 'key', 'secret') in a text.
func DefaultRedact(s string) string { return s3ArgsRE.ReplaceAllString(s, "S3(***)") }

// ---- reads of system.backups ----

type state struct {
	status string
	err    string
	p      Progress
	found  bool
}

var progressColumns = []string{"num_files", "total_size", "uncompressed_size", "compressed_size", "files_read", "bytes_read"}

// presentColumns: which of the progress columns this server's system.backups has (the set grew over the versions; a missing one only means less progress detail).
func presentColumns(ctx context.Context, c Conn) []string {
	rows, err := c.Query(ctx, `SELECT name FROM system.columns WHERE database = 'system' AND table = 'backups'`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	have := map[string]bool{}
	for rows.Next() {
		var n string
		if rows.Scan(&n) == nil {
			have[n] = true
		}
	}
	var out []string
	for _, col := range progressColumns {
		if have[col] {
			out = append(out, col)
		}
	}
	return out
}

func readState(ctx context.Context, c Conn, id string, cols []string) (state, error) {
	sel := "toString(status), error"
	for _, col := range cols {
		sel += ", toUInt64(" + col + ")"
	}
	rows, err := c.Query(ctx, "SELECT "+sel+" FROM system.backups WHERE id = ?", id)
	if err != nil {
		return state{}, err
	}
	defer rows.Close()
	var st state
	if rows.Next() {
		nums := make([]uint64, len(cols))
		dest := []any{&st.status, &st.err}
		for i := range nums {
			dest = append(dest, &nums[i])
		}
		if err := rows.Scan(dest...); err != nil {
			return state{}, err
		}
		st.found = true
		st.p = Progress{ID: id, Status: st.status}
		for i, col := range cols {
			switch col {
			case "num_files":
				st.p.Files = nums[i]
			case "total_size":
				st.p.TotalSize = nums[i]
			case "uncompressed_size":
				st.p.Uncompressed = nums[i]
			case "compressed_size":
				st.p.Compressed = nums[i]
			case "files_read":
				st.p.FilesRead = nums[i]
			case "bytes_read":
				st.p.BytesRead = nums[i]
			}
		}
	}
	return st, rows.Err()
}

// RunningOps lists the BACKUP / RESTORE operations the server reports as running (id, status).
func RunningOps(ctx context.Context, c Conn) ([][2]string, error) {
	rows, err := c.Query(ctx, `SELECT id, toString(status) FROM system.backups WHERE toString(status) IN ('CREATING_BACKUP', 'RESTORING')`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out [][2]string
	for rows.Next() {
		var id, st string
		if err := rows.Scan(&id, &st); err != nil {
			return nil, err
		}
		out = append(out, [2]string{id, st})
	}
	return out, rows.Err()
}

// ---- run ----

func reasonOf(ctx context.Context, cause error) (string, error) {
	switch {
	case errors.Is(cause, errWaitCap):
		return "time cap reached", cause
	case ctx.Err() != nil && errors.Is(ctx.Err(), context.DeadlineExceeded):
		return "deadline exceeded", ctx.Err()
	case ctx.Err() != nil:
		return "cancelled", ctx.Err()
	}
	return cause.Error(), cause
}

// Run executes the statement as an asynchronous operation and returns when it has ended, see the package comment. A nil error means the server reported BACKUP_CREATED / RESTORED.
func Run(ctx context.Context, c Conn, spec Spec, opt Options) (Result, error) {
	redact := opt.Redact
	if redact == nil {
		redact = DefaultRedact
	}
	started := time.Now()
	e := &Error{Verb: spec.Verb}
	if !spec.valid() {
		e.Kind, e.Reason = KindNotSubmitted, "the statement is incomplete"
		return Result{}, e
	}
	id := uuid.NewString()
	qid := QueryIDPrefix + id
	e.ID = id
	wctx, cancel := context.WithTimeout(ctx, MaxWait())
	defer cancel()
	notSubmitted := func(reason string, cause error) (Result, error) {
		e.Kind, e.Reason, e.Cause, e.Waited = KindNotSubmitted, reason, cause, time.Since(started)
		e.ID = ""
		return Result{}, e
	}

	// One operation at a time: ClickHouse refuses a second one by default; naming the running one is clearer than CONCURRENT_ACCESS_NOT_SUPPORTED, and a stuck one is never stacked.
	busy, err := RunningOps(wctx, c)
	if err != nil {
		return notSubmitted("system.backups could not be read", err)
	}
	if len(busy) > 0 {
		var ids []string
		for _, b := range busy {
			ids = append(ids, b[0]+" "+b[1])
		}
		e.ID, e.Kind, e.Reason, e.ServerErr = "", KindNotSubmitted, "another BACKUP/RESTORE is still running on the server", strings.Join(ids, ", ")
		return Result{}, e
	}
	cols := presentColumns(wctx, c)

	// Submit. The id is ours, so a submit that fails half-way can still be looked up and cancelled.
	stmt := spec.Statement(id)
	sctx := clickhouse.Context(wctx, clickhouse.WithQueryID(qid))
	var gotID, gotStatus string
	rows, err := c.Query(sctx, stmt)
	if err == nil {
		for rows.Next() {
			_ = rows.Scan(&gotID, &gotStatus)
		}
		err = rows.Err()
		rows.Close()
	}
	if err != nil {
		var ex *clickhouse.Exception
		switch {
		case wctx.Err() != nil:
			// The wait ended during the submit: the operation may have been registered all the same; look it up and cancel it.
			return Result{}, finishStopped(ctx, c, e, qid, cols, started, redact)
		case errors.As(err, &ex):
			// The server answered with an error: nothing runs (an ASYNC statement that fails before it is registered).
			e.Kind, e.ServerErr, e.Cause, e.Waited = KindSubmit, redact(err.Error()), err, time.Since(started)
			return Result{}, e
		default:
			// A connection error: the server may or may not have registered the operation. Look it up by our id and cancel it if it runs.
			e.Reason = "connection error while starting: " + redact(err.Error())
			return Result{}, stopWith(ctx, c, e, qid, cols, started, redact, err)
		}
	}
	if gotID != "" && gotID != id {
		id = gotID // a server that ignores the id setting reports its own; poll by that one
		e.ID = id
	}

	return poll(ctx, wctx, c, e, id, qid, cols, started, redact, opt)
}

func poll(ctx, wctx context.Context, c Conn, e *Error, id, qid string, cols []string, started time.Time, redact func(string) string, opt Options) (Result, error) {
	delay := pollFirst
	var lastAbort, lastProgress time.Time
	var lastCounters Progress
	var unreadableSince time.Time
	progress := progressFn(ctx)
	seen := false
	for {
		st, err := readState(wctx, c, id, cols)
		switch {
		case wctx.Err() != nil:
			return Result{}, finishStopped(ctx, c, e, qid, cols, started, redact)
		case err != nil:
			if unreadableSince.IsZero() {
				unreadableSince = time.Now()
			}
			if time.Since(unreadableSince) > readFailGrace {
				e.Reason = "system.backups could not be read"
				return Result{}, stopWith(ctx, c, e, qid, cols, started, redact, fmt.Errorf("system.backups unreadable for %s: %w", readFailGrace, err))
			}
		default:
			unreadableSince = time.Time{}
			if !st.found {
				if seen {
					e.Kind, e.Waited = KindLost, time.Since(started)
					return Result{}, e
				}
				if time.Since(started) > findGrace {
					e.Kind, e.Reason, e.Waited = KindNotSubmitted, "the operation did not show up in system.backups within "+findGrace.String(), time.Since(started)
					e.Status = ""
					return Result{}, e
				}
			} else {
				seen = true
				e.Status = st.status
				st.p.Elapsed = time.Since(started)
				if progress != nil && (time.Since(lastProgress) >= progressEvery || counters(st.p) != counters(lastCounters)) {
					lastProgress, lastCounters = time.Now(), st.p
					progress(st.p)
				}
				switch {
				case succeeded(st.status):
					return Result{ID: id, Status: st.status, Elapsed: time.Since(started), Progress: st.p}, nil
				case !running(st.status):
					// failed, cancelled by someone else (KILL QUERY from outside, a server shutdown) or a status this version does not know: never a success.
					e.Waited = time.Since(started)
					e.Kind, e.ServerErr = KindFailed, redact(strings.TrimSpace(st.err))
					if e.ServerErr == "" {
						e.ServerErr = "the operation ended with status " + st.status
					}
					return Result{}, e
				}
			}
		}
		if opt.Abort != nil && time.Since(lastAbort) >= abortEvery {
			lastAbort = time.Now()
			if aerr := opt.Abort(wctx); aerr != nil {
				e.Reason = redact(aerr.Error())
				return Result{}, stopWith(ctx, c, e, qid, cols, started, redact, aerr)
			}
		}
		t := time.NewTimer(delay)
		select {
		case <-wctx.Done():
			t.Stop()
		case <-t.C:
		}
		if delay < pollMax {
			delay *= 2
			if delay > pollMax {
				delay = pollMax
			}
		}
	}
}

func counters(p Progress) [6]uint64 {
	return [6]uint64{p.Files, p.TotalSize, p.Uncompressed, p.Compressed, p.FilesRead, p.BytesRead}
}

// finishStopped ends an operation whose wait ran out (the caller's deadline, a cancellation, the cap).
func finishStopped(ctx context.Context, c Conn, e *Error, qid string, cols []string, started time.Time, redact func(string) string) error {
	cause := ctx.Err()
	if cause == nil {
		cause = errWaitCap
	}
	reason, cause := reasonOf(ctx, cause)
	e.Reason = reason
	return stopWith(ctx, c, e, qid, cols, started, redact, cause)
}

// stopWith cancels the operation on the server and confirms it. It uses a context of its own: the caller's is over.
func stopWith(ctx context.Context, c Conn, e *Error, qid string, cols []string, started time.Time, redact func(string) string, cause error) error {
	e.Cause = cause
	kctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), killGrace+detached)
	defer cancel()
	final, ok := cancelOp(kctx, c, e.ID, qid, cols)
	e.Waited = time.Since(started)
	if final.status != "" {
		e.Status = final.status
	}
	switch {
	case ok:
		e.Kind = KindStopped
		if !final.found {
			// never registered: nothing was started
			e.Kind, e.Status = KindNotSubmitted, ""
			if e.Reason == "" {
				e.Reason = "the operation was not registered on the server"
			}
		}
	default:
		e.Kind = KindUnconfirmed
		log.Printf("[chbackup] %s %s: cancellation not confirmed after %s (status %q); the server may still be running it", e.Verb, e.ID, killGrace, final.status)
	}
	if final.err != "" && e.ServerErr == "" {
		e.ServerErr = redact(strings.TrimSpace(final.err))
	}
	return e
}

// cancelOp asks the server to cancel the operation and waits for system.backups to show it ended. ok: ended, or never registered.
func cancelOp(ctx context.Context, c Conn, id, qid string, cols []string) (state, bool) {
	var last state
	deadline := time.Now().Add(killGrace)
	lastKill := time.Time{}
	for {
		st, err := readState(ctx, c, id, cols)
		if err == nil {
			last = st
			if !st.found || !running(st.status) {
				return last, true
			}
		}
		if time.Since(lastKill) >= killRetry {
			lastKill = time.Now()
			// KILL QUERY on the query id the operation was started with (https://clickhouse.com/docs/operations/backup names KILL QUERY as the way to cancel an ASYNC operation);
			// ASYNC: the statement returns at once, the confirmation is the status in system.backups.
			kctx, kcancel := context.WithTimeout(ctx, 10*time.Second)
			_ = c.Exec(kctx, "KILL QUERY WHERE query_id = ? ASYNC", qid)
			kcancel()
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return last, false
		}
		select {
		case <-ctx.Done():
		case <-time.After(cancelPoll):
		}
	}
}

var s3ArgsRE = regexp.MustCompile(`S3\('[^)]*\)`)
