// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package chbackup

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

// ---- fake server ----

type fakeRows struct {
	driver.Rows
	data [][]any
	i    int
}

func (r *fakeRows) Next() bool   { r.i++; return r.i <= len(r.data) }
func (r *fakeRows) Close() error { return nil }
func (r *fakeRows) Err() error   { return nil }
func (r *fakeRows) Scan(dest ...any) error {
	row := r.data[r.i-1]
	for i, d := range dest {
		switch p := d.(type) {
		case *string:
			*p = row[i].(string)
		case *uint64:
			*p = row[i].(uint64)
		default:
			panic(fmt.Sprintf("fake: dest %T", d))
		}
	}
	return nil
}

// fakeServer scripts system.backups for one operation.
type fakeServer struct {
	mu        sync.Mutex
	columns   []string
	others    [][2]string // other running operations
	submitErr error
	statement string
	execs     []string
	// the operation
	registered bool
	status     string
	errText    string
	reads      int
	steps      []string // statuses returned by successive reads before the last one sticks; "" = the row is gone
	killStops  bool     // a KILL QUERY moves the operation to cancelStatus
	cancelTo   string
	files      uint64
	readErr    error // every state read fails
	vanishAt   int   // the row disappears from this read on (0 = never)
}

func (f *fakeServer) Exec(_ context.Context, q string, _ ...any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.execs = append(f.execs, q)
	if strings.HasPrefix(q, "KILL QUERY") && f.killStops && f.registered {
		f.steps, f.status = nil, f.cancelTo
	}
	return nil
}

func (f *fakeServer) Query(_ context.Context, q string, args ...any) (driver.Rows, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case strings.HasPrefix(q, "BACKUP") || strings.HasPrefix(q, "RESTORE"):
		f.statement = q
		if f.submitErr != nil {
			return nil, f.submitErr
		}
		f.registered = true
		f.status = StatusCreating
		if strings.HasPrefix(q, "RESTORE") {
			f.status = StatusRestoring
		}
		m := regexp.MustCompile(`id = '([^']+)' ASYNC$`).FindStringSubmatch(q)
		return &fakeRows{data: [][]any{{m[1], f.status}}}, nil
	case strings.Contains(q, "FROM system.columns"):
		var d [][]any
		for _, c := range f.columns {
			d = append(d, []any{c})
		}
		return &fakeRows{data: d}, nil
	case strings.Contains(q, "IN ('CREATING_BACKUP', 'RESTORING')"):
		var d [][]any
		for _, o := range f.others {
			d = append(d, []any{o[0], o[1]})
		}
		return &fakeRows{data: d}, nil
	case strings.Contains(q, "FROM system.backups WHERE id = ?"):
		if f.readErr != nil {
			return nil, f.readErr
		}
		f.reads++
		if !f.registered || f.vanishAt > 0 && f.reads >= f.vanishAt {
			return &fakeRows{}, nil
		}
		if len(f.steps) > 0 {
			f.status, f.steps = f.steps[0], f.steps[1:]
		}
		nums := strings.Count(q, "toUInt64(")
		row := []any{f.status, f.errText}
		for i := 0; i < nums; i++ {
			row = append(row, f.files)
		}
		return &fakeRows{data: [][]any{row}}, nil
	}
	return nil, fmt.Errorf("fake: unexpected query %q", q)
}

func fast(t *testing.T) {
	t.Helper()
	of, om, rg, kg, kr, ae, fg, ce, cp := pollFirst, pollMax, readFailGrace, killGrace, killRetry, abortEvery, findGrace, progressEvery, cancelPoll
	pollFirst, pollMax, readFailGrace, killGrace, killRetry, abortEvery, findGrace, progressEvery, cancelPoll = time.Millisecond, time.Millisecond, 150*time.Millisecond, 300*time.Millisecond, 10*time.Millisecond, 5*time.Millisecond, 100*time.Millisecond, time.Hour, 5*time.Millisecond
	t.Cleanup(func() {
		pollFirst, pollMax, readFailGrace, killGrace, killRetry, abortEvery, findGrace, progressEvery, cancelPoll = of, om, rg, kg, kr, ae, fg, ce, cp
	})
}

var spec = Spec{Verb: "BACKUP", What: "TABLE `d`.`t`", Location: "S3('http://h/b/p/', 'AK', 'SK')", Settings: []string{"base_backup = S3('http://h/b/base/', 'AK', 'SK')"}}

func TestStatementIsAsyncWithOwnID(t *testing.T) {
	got := spec.Statement("11111111-2222-3333-4444-555555555555")
	want := "BACKUP TABLE `d`.`t` TO S3('http://h/b/p/', 'AK', 'SK') SETTINGS base_backup = S3('http://h/b/base/', 'AK', 'SK'), id = '11111111-2222-3333-4444-555555555555' ASYNC"
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	r := Spec{Verb: "RESTORE", What: "TABLE `a`.`t` AS `b`.`t2`", Location: "S3('u', 'k', 's')", Settings: []string{"create_table = 0"}}
	if g := r.Statement("i"); g != "RESTORE TABLE `a`.`t` AS `b`.`t2` FROM S3('u', 'k', 's') SETTINGS create_table = 0, id = 'i' ASYNC" {
		t.Fatalf("restore: %s", g)
	}
	if g := (Spec{Verb: "BACKUP", What: "DATABASE `d`", Location: "S3('u')"}).Statement("i"); g != "BACKUP DATABASE `d` TO S3('u') SETTINGS id = 'i' ASYNC" {
		t.Fatalf("no settings: %s", g)
	}
}

func TestSuccessAfterPolling(t *testing.T) {
	fast(t)
	f := &fakeServer{columns: progressColumns, steps: []string{StatusCreating, StatusCreating, StatusCreated}, files: 7}
	var seen []Progress
	ctx := WithProgress(context.Background(), func(p Progress) { seen = append(seen, p) })
	res, err := Run(ctx, f, spec, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != StatusCreated || res.Progress.Files != 7 {
		t.Fatalf("%+v", res)
	}
	if !strings.HasSuffix(f.statement, "ASYNC") || !strings.Contains(f.statement, "id = '"+res.ID+"'") {
		t.Fatalf("statement: %s", f.statement)
	}
	if len(seen) == 0 || seen[0].Files != 7 {
		t.Fatalf("progress not reported: %+v", seen)
	}
	if len(f.execs) != 0 {
		t.Fatalf("a successful run must not send KILL: %v", f.execs)
	}
}

func TestSuccessOnServerWithoutProgressColumns(t *testing.T) {
	fast(t)
	f := &fakeServer{columns: nil, steps: []string{StatusRestoring, StatusRestored}}
	res, err := Run(context.Background(), f, Spec{Verb: "RESTORE", What: "TABLE `a`.`t`", Location: "S3('u')"}, Options{})
	if err != nil || res.Status != StatusRestored {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestFailedStatusCarriesRedactedServerText(t *testing.T) {
	fast(t)
	f := &fakeServer{steps: []string{StatusBackupFailed}, errText: "Code: 499. S3('http://h/b/p/', 'AK', 'SK') failed: connection refused"}
	_, err := Run(context.Background(), f, spec, Options{})
	var e *Error
	if !errors.As(err, &e) || e.Kind != KindFailed {
		t.Fatalf("err: %v", err)
	}
	if strings.Contains(err.Error(), "SK") || !strings.Contains(err.Error(), "S3(***)") || !strings.Contains(err.Error(), "connection refused") {
		t.Fatalf("secret not redacted or text lost: %v", err)
	}
	tr, en := e.Texts()
	if !strings.Contains(tr, "başarısız") || !strings.Contains(en, "failed after") || !strings.Contains(en, ".backup") {
		t.Fatalf("texts: %q / %q", tr, en)
	}
	if !errors.Is(err, ErrNotFinished) {
		t.Fatal("ErrNotFinished")
	}
}

func TestCancelledByOthersIsNeverSuccess(t *testing.T) {
	fast(t)
	for _, st := range []string{StatusBackupCancelled, StatusRestoreCancelled, "SOME_FUTURE_STATUS"} {
		f := &fakeServer{steps: []string{st}}
		_, err := Run(context.Background(), f, spec, Options{})
		var e *Error
		if !errors.As(err, &e) || e.Kind != KindFailed || !strings.Contains(e.ServerErr, st) {
			t.Fatalf("%s: %v", st, err)
		}
	}
}

func TestRunningOperationRefusesNewOne(t *testing.T) {
	fast(t)
	f := &fakeServer{others: [][2]string{{"old-id", StatusCreating}}}
	_, err := Run(context.Background(), f, spec, Options{})
	var e *Error
	if !errors.As(err, &e) || e.Kind != KindNotSubmitted || !strings.Contains(err.Error(), "old-id") {
		t.Fatalf("err: %v", err)
	}
	if f.statement != "" {
		t.Fatal("nothing may be sent while another operation runs")
	}
	if tr, _ := e.Texts(); !strings.Contains(tr, "başlatılmadı") || !strings.Contains(tr, "hâlâ çalışıyor") {
		t.Fatalf("tr: %s", tr)
	}
}

func TestUnreadableSystemBackupsBeforeSubmitSendsNothing(t *testing.T) {
	fast(t)
	f := &fakeServer{}
	g := &errQuery{fakeServer: f}
	_, err := Run(context.Background(), g, spec, Options{})
	var e *Error
	if !errors.As(err, &e) || e.Kind != KindNotSubmitted || f.statement != "" {
		t.Fatalf("err: %v statement %q", err, f.statement)
	}
}

type errQuery struct{ *fakeServer }

func (g *errQuery) Query(ctx context.Context, q string, a ...any) (driver.Rows, error) {
	if strings.Contains(q, "IN ('CREATING_BACKUP', 'RESTORING')") {
		return nil, errors.New("code: 497 access denied")
	}
	return g.fakeServer.Query(ctx, q, a...)
}

func TestCallerDeadlineCancelsOnServerAndConfirms(t *testing.T) {
	fast(t)
	f := &fakeServer{steps: nil, killStops: true, cancelTo: StatusBackupCancelled}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	_, err := Run(ctx, f, spec, Options{})
	var e *Error
	if !errors.As(err, &e) || e.Kind != KindStopped || e.Status != StatusBackupCancelled {
		t.Fatalf("err: %v", err)
	}
	if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, ErrNotFinished) {
		t.Fatalf("the caller's deadline must still match: %v", err)
	}
	if len(f.execs) == 0 || !strings.HasPrefix(f.execs[0], "KILL QUERY WHERE query_id = ?") || !strings.HasSuffix(f.execs[0], "ASYNC") {
		t.Fatalf("no KILL QUERY on the query id: %v", f.execs)
	}
	tr, en := e.Texts()
	if !strings.Contains(en, "cancelled on the server") || !strings.Contains(en, "never valid") || !strings.Contains(tr, "durduruldu") || !strings.Contains(tr, "geçerli sayılmaz") {
		t.Fatalf("texts: %q / %q", tr, en)
	}
}

func TestCancellationOfCallerContext(t *testing.T) {
	fast(t)
	f := &fakeServer{killStops: true, cancelTo: StatusRestoreCancelled}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(40 * time.Millisecond); cancel() }()
	_, err := Run(ctx, f, Spec{Verb: "RESTORE", What: "TABLE `a`.`t`", Location: "S3('u')"}, Options{})
	var e *Error
	if !errors.As(err, &e) || e.Kind != KindStopped || e.Reason != "cancelled" || !errors.Is(err, context.Canceled) {
		t.Fatalf("err: %v", err)
	}
	if _, en := e.Texts(); !strings.Contains(en, "half-filled") {
		t.Fatalf("a RESTORE must say what state the table is left in: %s", en)
	}
}

func TestKillThatDoesNotStopIsUnconfirmed(t *testing.T) {
	fast(t)
	f := &fakeServer{killStops: false}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	_, err := Run(ctx, f, spec, Options{})
	var e *Error
	if !errors.As(err, &e) || e.Kind != KindUnconfirmed || e.Status != StatusCreating {
		t.Fatalf("err: %v", err)
	}
	if n := len(f.execs); n < 2 {
		t.Fatalf("the cancellation must be repeated within the grace, got %d", n)
	}
	if _, en := e.Texts(); !strings.Contains(en, "may still be running") || !strings.Contains(en, "no new BACKUP/RESTORE is started") {
		t.Fatalf("en: %s", en)
	}
}

func TestHardCapEndsTheWait(t *testing.T) {
	fast(t)
	t.Setenv("QUBESIGHT_CH_BACKUP_WAIT_SEC", "1")
	f := &fakeServer{killStops: true, cancelTo: StatusBackupCancelled}
	start := time.Now()
	_, err := Run(context.Background(), f, spec, Options{})
	var e *Error
	if !errors.As(err, &e) || e.Kind != KindStopped || e.Reason != "time cap reached" {
		t.Fatalf("err: %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("took %v", time.Since(start))
	}
	if tr, _ := e.Texts(); !strings.Contains(tr, "üst süre doldu") {
		t.Fatalf("tr: %s", tr)
	}
}

func TestVanishedOperationIsLostNotSuccess(t *testing.T) {
	fast(t)
	f := &fakeServer{vanishAt: 3}
	_, err := Run(context.Background(), f, spec, Options{})
	var e *Error
	if !errors.As(err, &e) || e.Kind != KindLost {
		t.Fatalf("err: %v", err)
	}
}

func TestLongUnreadableStateCancels(t *testing.T) {
	fast(t)
	f := &fakeServer{}
	g := &flaky{fakeServer: f}
	_, err := Run(context.Background(), g, spec, Options{})
	var e *Error
	if !errors.As(err, &e) || (e.Kind != KindUnconfirmed && e.Kind != KindStopped) || e.Reason != "system.backups could not be read" {
		t.Fatalf("err: %v", err)
	}
	if len(f.execs) == 0 {
		t.Fatal("KILL QUERY must be attempted")
	}
}

// flaky: system.backups answers once (so the operation is seen) and then never again.
type flaky struct {
	*fakeServer
	n int
}

func (g *flaky) Query(ctx context.Context, q string, a ...any) (driver.Rows, error) {
	if strings.Contains(q, "FROM system.backups WHERE id = ?") {
		g.n++
		if g.n > 1 {
			return nil, errors.New("connection reset")
		}
	}
	return g.fakeServer.Query(ctx, q, a...)
}

func TestAbortHookStopsTheOperation(t *testing.T) {
	fast(t)
	f := &fakeServer{killStops: true, cancelTo: StatusBackupCancelled}
	down := errors.New("store unreachable")
	_, err := Run(context.Background(), f, spec, Options{Abort: func(context.Context) error { return down }})
	var e *Error
	if !errors.As(err, &e) || e.Kind != KindStopped || !errors.Is(err, down) || e.Reason != "store unreachable" {
		t.Fatalf("err: %v", err)
	}
}

func TestServerRefusalOfTheStatement(t *testing.T) {
	fast(t)
	f := &fakeServer{submitErr: &clickhouse.Exception{Code: 598, Message: "Backup already exists S3('http://h/b/p/', 'AK', 'SK')"}}
	_, err := Run(context.Background(), f, spec, Options{})
	var e *Error
	if !errors.As(err, &e) || e.Kind != KindSubmit || strings.Contains(err.Error(), "SK") {
		t.Fatalf("err: %v", err)
	}
}

func TestConnectionErrorOnSubmitLooksUpAndCancels(t *testing.T) {
	fast(t)
	// The statement reached the server (registered) but the answer was lost.
	f := &fakeServer{killStops: true, cancelTo: StatusBackupCancelled}
	g := &lostAnswer{fakeServer: f}
	_, err := Run(context.Background(), g, spec, Options{})
	var e *Error
	if !errors.As(err, &e) || e.Kind != KindStopped || !strings.HasPrefix(e.Reason, "connection error while starting") {
		t.Fatalf("err: %v", err)
	}
	if len(f.execs) == 0 {
		t.Fatal("the possibly registered operation must be cancelled")
	}
	// ... and when nothing was registered, nothing is claimed to have run.
	f2 := &fakeServer{}
	g2 := &lostAnswer{fakeServer: f2, dropBeforeRegister: true}
	_, err = Run(context.Background(), g2, spec, Options{})
	if !errors.As(err, &e) || e.Kind != KindNotSubmitted {
		t.Fatalf("err: %v", err)
	}
	if tr, _ := e.Texts(); !strings.Contains(tr, "başlatılırken bağlantı hatası") {
		t.Fatalf("tr: %s", tr)
	}
}

type lostAnswer struct {
	*fakeServer
	dropBeforeRegister bool
}

func (g *lostAnswer) Query(ctx context.Context, q string, a ...any) (driver.Rows, error) {
	if strings.HasPrefix(q, "BACKUP") || strings.HasPrefix(q, "RESTORE") {
		if !g.dropBeforeRegister {
			_, _ = g.fakeServer.Query(ctx, q, a...)
		}
		return nil, errors.New("read: connection reset by peer")
	}
	return g.fakeServer.Query(ctx, q, a...)
}

func TestMaxWaitEnv(t *testing.T) {
	t.Setenv("QUBESIGHT_CH_BACKUP_WAIT_SEC", "")
	if MaxWait() != 12*time.Hour {
		t.Fatalf("default = %v", MaxWait())
	}
	t.Setenv("QUBESIGHT_CH_BACKUP_WAIT_SEC", "3600")
	if MaxWait() != time.Hour {
		t.Fatalf("env = %v", MaxWait())
	}
	t.Setenv("QUBESIGHT_CH_BACKUP_WAIT_SEC", "9999999")
	if MaxWait() != 23*time.Hour {
		t.Fatalf("a cap above the stale-run age must be clamped: %v", MaxWait())
	}
	t.Setenv("QUBESIGHT_CH_BACKUP_WAIT_SEC", "nonsense")
	if MaxWait() != 12*time.Hour {
		t.Fatalf("bad env must fall back: %v", MaxWait())
	}
}

func TestIncompleteSpecIsNotSent(t *testing.T) {
	f := &fakeServer{}
	_, err := Run(context.Background(), f, Spec{Verb: "BACKUP"}, Options{})
	var e *Error
	if !errors.As(err, &e) || e.Kind != KindNotSubmitted || f.statement != "" {
		t.Fatalf("err: %v", err)
	}
}

// A server that ignores the id setting reports its own id in the answer; the poll then uses that one.
type renamed struct {
	*fakeServer
	polled []string
}

func (g *renamed) Query(ctx context.Context, q string, a ...any) (driver.Rows, error) {
	if strings.HasPrefix(q, "BACKUP") {
		_, _ = g.fakeServer.Query(ctx, q, a...)
		return &fakeRows{data: [][]any{{"server-chose-this", StatusCreating}}}, nil
	}
	if strings.Contains(q, "FROM system.backups WHERE id = ?") {
		g.polled = append(g.polled, a[0].(string))
	}
	return g.fakeServer.Query(ctx, q, a...)
}

func TestPollUsesTheIDTheServerReports(t *testing.T) {
	fast(t)
	g := &renamed{fakeServer: &fakeServer{steps: []string{StatusCreating, StatusCreated}}}
	res, err := Run(context.Background(), g, spec, Options{})
	if err != nil || res.ID != "server-chose-this" {
		t.Fatalf("%+v %v", res, err)
	}
	for _, id := range g.polled {
		if id != "server-chose-this" {
			t.Fatalf("polled %q", id)
		}
	}
}
