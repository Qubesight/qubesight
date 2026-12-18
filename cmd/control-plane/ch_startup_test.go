// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
)

func TestCHStartupRetryableClassification(t *testing.T) {
	dns := &net.DNSError{Err: "no such host", Name: "clickhouse", IsNotFound: true}
	refused := &net.OpError{Op: "dial", Net: "tcp", Err: &os.SyscallError{Syscall: "connect", Err: syscall.ECONNREFUSED}}
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"dns: the container is stopped", fmt.Errorf("activity v2 schema: %w", dns), true},
		{"dns wrapped as the lab saw it", errors.New("dial tcp: lookup clickhouse on 192.0.2.1:53: no such host"), true},
		{"connection refused", fmt.Errorf("activity v2 schema: %w", refused), true},
		{"deadline", fmt.Errorf("x: %w", context.DeadlineExceeded), true},
		{"eof", fmt.Errorf("read: %w", io.EOF), true},
		{"acquire timeout", clickhouse.ErrAcquireConnTimeout, true},
		{"keeper read-only table", &clickhouse.Exception{Code: 242, Message: "Table is in readonly mode"}, true},
		{"network error code", &clickhouse.Exception{Code: 210, Message: "Connection reset"}, true},
		{"keeper exception", fmt.Errorf("w: %w", &clickhouse.Exception{Code: 999, Message: "Coordination::Exception"}), true},
		{"unknown table is a real schema problem", &clickhouse.Exception{Code: 60, Message: "Table default.x doesn't exist"}, false},
		{"syntax error", &clickhouse.Exception{Code: 62, Message: "Syntax error"}, false},
		{"bad column type", &clickhouse.Exception{Code: 53, Message: "Type mismatch"}, false},
		{"plain error", errors.New("migration step failed: column order"), false},
	}
	for _, c := range cases {
		if got := chStartupRetryable(c.err); got != c.want {
			t.Errorf("%s: retryable=%v, want %v (%v)", c.name, got, c.want, c.err)
		}
	}
}

// recorder builds steps that write their name to a shared log; fails[i] is the list of errors step i returns before it succeeds.
type chRecorder struct {
	mu    sync.Mutex
	calls []string
}

func (r *chRecorder) step(name, fatal string, errs ...error) chStep {
	left := append([]error(nil), errs...)
	return chStep{name: name, fatal: fatal, run: func(context.Context) error {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.calls = append(r.calls, name)
		if len(left) > 0 {
			e := left[0]
			left = left[1:]
			return e
		}
		return nil
	}}
}

func (r *chRecorder) log() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.calls...)
}

type strLog struct {
	mu sync.Mutex
	v  []string
}

func (l *strLog) add(s string) { l.mu.Lock(); l.v = append(l.v, s); l.mu.Unlock() }
func (l *strLog) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.v...)
}

func testBoot() (*chStartup, *strLog, *strLog) {
	fatals, logs := &strLog{}, &strLog{}
	b := newCHStartup()
	b.fatalf = func(f string, a ...any) { fatals.add(fmt.Sprintf(f, a...)) }
	b.logf = func(f string, a ...any) { logs.add(fmt.Sprintf(f, a...)) }
	b.wait = func(time.Duration) {}
	return b, fatals, logs
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out: %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func TestCHStartupHealthyStartIsSynchronousAndInOrder(t *testing.T) {
	b, fatals, _ := testBoot()
	rec := &chRecorder{}
	steps := []chStep{rec.step("alter", ""), rec.step("aggregate", "refusing"), rec.step("session", ""), rec.step("flags", "")}
	var ran []string
	b.WhenReady(func() { ran = append(ran, "queued-before") }) // registered before the steps finish
	if !b.Begin(context.Background(), steps) {
		t.Fatal("a healthy start must be done when Begin returns")
	}
	if !b.Ready() || len(fatals.all()) != 0 {
		t.Fatalf("ready=%v fatals=%v", b.Ready(), fatals.all())
	}
	if got := strings.Join(rec.log(), ","); got != "alter,aggregate,session,flags" {
		t.Fatalf("order %s", got)
	}
	b.WhenReady(func() { ran = append(ran, "after") }) // now: runs at once, in the caller
	if strings.Join(ran, ",") != "queued-before,after" {
		t.Fatalf("WhenReady order: %v", ran)
	}
}

func TestCHStartupUnreachableStartsAndRetriesEachStepOnceInOrder(t *testing.T) {
	b, fatals, logs := testBoot()
	dns := fmt.Errorf("activity v2 schema: %w", &net.DNSError{Err: "no such host", Name: "clickhouse", IsNotFound: true})
	rec := &chRecorder{}
	// alter: ClickHouse not there on the first try; aggregate: not there on the first two tries; the rest succeed.
	steps := []chStep{rec.step("alter", "", dns), rec.step("aggregate", "refusing partial dashboard counts", dns, dns), rec.step("session", ""), rec.step("flags", "")}
	var mu sync.Mutex
	var started []string
	b.WhenReady(func() { mu.Lock(); started = append(started, "warmer"); mu.Unlock() })
	b.WhenReady(func() { mu.Lock(); started = append(started, "rollup"); mu.Unlock() })

	if b.Begin(context.Background(), steps) {
		t.Fatal("ClickHouse is down: the steps are not done when Begin returns")
	}
	// Begin returned: the process goes on to serve. Until the steps are done the node is not ready and the queued starters have not run.
	waitFor(t, "ready after the retries", b.Ready)
	waitFor(t, "queued starters", func() bool { mu.Lock(); defer mu.Unlock(); return len(started) == 2 })
	if len(fatals.all()) != 0 {
		t.Fatalf("an unreachable ClickHouse must not be fatal: %v", fatals.all())
	}
	if got := strings.Join(rec.log(), ","); got != "alter,alter,aggregate,aggregate,aggregate,session,flags" {
		t.Fatalf("a step that failed is repeated, a step that succeeded is not; later steps run after it, in order: %s", got)
	}
	if strings.Join(started, ",") != "warmer,rollup" {
		t.Fatalf("starters run in the order registered: %v", started)
	}
	if len(logs.all()) == 0 || !strings.Contains(logs.all()[0], "not reachable at startup") {
		t.Fatalf("the operator log must say what happens: %v", logs.all())
	}
}

func TestCHStartupNotReadyUntilEveryStepIsDone(t *testing.T) {
	b, _, _ := testBoot()
	gate := make(chan struct{})
	dns := &net.DNSError{Err: "no such host", Name: "clickhouse"}
	var waits atomic.Int32
	b.wait = func(time.Duration) { waits.Add(1); <-gate } // the background loop stops here until the test lets it go
	rec := &chRecorder{}
	b.Begin(context.Background(), []chStep{rec.step("aggregate", "refusing", dns), rec.step("flags", "")})
	waitFor(t, "background loop waiting", func() bool { return waits.Load() == 1 })
	if b.Ready() {
		t.Fatal("not ready while a step is pending")
	}
	gate <- struct{}{}
	waitFor(t, "ready", b.Ready)
}

func TestCHStartupSchemaErrorOfAReachableClickHouseStaysFatal(t *testing.T) {
	b, fatals, _ := testBoot()
	rec := &chRecorder{}
	bad := &clickhouse.Exception{Code: 60, Message: "Table default.activity_stats_v2 doesn't exist"}
	steps := []chStep{rec.step("alter", ""), rec.step("aggregate", "activity aggregate migration failed; refusing partial dashboard counts", bad), rec.step("flags", "")}
	if b.Begin(context.Background(), steps) {
		t.Fatal("must not be done")
	}
	if len(fatals.all()) != 1 || !strings.Contains(fatals.all()[0], "refusing partial dashboard counts") || !strings.Contains(fatals.all()[0], "doesn't exist") {
		t.Fatalf("fail closed with the old reason: %v", fatals.all())
	}
	if b.Ready() {
		t.Fatal("a failed schema must never open the data endpoints")
	}
	time.Sleep(20 * time.Millisecond)
	if got := strings.Join(rec.log(), ","); got != "alter,aggregate" {
		t.Fatalf("nothing runs after the fatal step and nothing is retried: %s", got)
	}
}

func TestCHStartupSchemaErrorFoundDuringTheRetryIsAlsoFatal(t *testing.T) {
	b, fatals, _ := testBoot()
	dns := &net.DNSError{Err: "no such host", Name: "clickhouse"}
	bad := &clickhouse.Exception{Code: 53, Message: "Type mismatch"}
	rec := &chRecorder{}
	b.Begin(context.Background(), []chStep{rec.step("aggregate", "activity aggregate migration failed; refusing partial dashboard counts", dns, bad)})
	waitFor(t, "fatal", func() bool { return len(fatals.all()) == 1 })
	if b.Ready() {
		t.Fatal("must not be ready")
	}
}

func TestCHStartupBestEffortStepNeverBlocksTheStart(t *testing.T) {
	b, fatals, logs := testBoot()
	rec := &chRecorder{}
	steps := []chStep{rec.step("session", "", errors.New("permission denied")), rec.step("flags", "")}
	if !b.Begin(context.Background(), steps) || len(fatals.all()) != 0 {
		t.Fatalf("done=%v fatals=%v", b.Ready(), fatals.all())
	}
	if len(logs.all()) == 0 {
		t.Fatal("the failure is logged")
	}
}

// ---- data endpoints and administration while ClickHouse is not ready ----

func gateServer(ready bool) (http.Handler, *int) {
	b, _, _ := testBoot()
	if ready {
		b.markReady()
	}
	hits := 0
	return chDataGate(b, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits++; w.WriteHeader(http.StatusOK) })), &hits
}

func TestDataEndpointsAnswerAClearBilingual503WhileNotReady(t *testing.T) {
	h, hits := gateServer(false)
	for _, p := range []string{
		"/api/v1/analytics/dash", "/api/v1/analytics/heatmap", "/api/v1/analytics/mindmap/users", "/api/v1/pipeline/summary", "/api/v1/system/reports/execute",
		"/api/v1/guardium/reports/execute", "/api/v1/guardium/reports/export/prepare", "/api/v1/analysis/ask", "/api/v1/analysis/chat", "/api/v1/analysis/session-timeline/export",
		"/api/v1/system/unparsed", "/api/v1/system/unparsed/groups", "/API/V1/Analytics//dash", "/api/v1/x/../analytics/dash",
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("%s: status %d, want 503", p, rec.Code)
			continue
		}
		var body map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		if !strings.Contains(body["error"], "log veritabanı") || !strings.Contains(body["error_en"], "log database") || body["error"] == body["error_en"] {
			t.Errorf("%s: the text must be Turkish and English: %v", p, body)
		}
		if rec.Header().Get("Retry-After") == "" {
			t.Errorf("%s: Retry-After missing", p)
		}
	}
	if *hits != 0 {
		t.Fatalf("a data handler ran %d times while ClickHouse is not ready", *hits)
	}
}

func TestAdministrationKeepsServingWhileClickHouseIsNotReady(t *testing.T) {
	h, hits := gateServer(false)
	paths := []string{
		"/api/v1/auth/login", "/api/v1/auth/me", "/api/v1/auth/login-info", "/api/v1/system/capabilities", "/api/v1/license", "/api/v1/license/end-warnings",
		"/api/v1/admin/infra-update", "/api/v1/admin/infra-update/summary", "/api/v1/admin/infra-update/preview", "/api/v1/admin/patches", "/api/v1/admin/patches/status",
		"/api/v1/assurance/cluster/status", "/api/v1/assurance/cluster/nodes", "/api/v1/assurance/overview", "/api/v1/assurance/identity/users", "/api/v1/system/topology",
		"/api/v1/system/logs", "/api/v1/system/policies", "/api/v1/me/preferences", "/healthz", "/readyz", "/ready", "/api/v1/internal/jobs",
	}
	for _, p := range paths {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != http.StatusOK {
			t.Errorf("%s: status %d, the administration surface must stay open", p, rec.Code)
		}
	}
	if *hits != len(paths) {
		t.Fatalf("handlers reached %d of %d", *hits, len(paths))
	}
}

func TestDataEndpointsOpenOnceReady(t *testing.T) {
	h, hits := gateServer(true)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/analytics/dash", nil))
	if rec.Code != http.StatusOK || *hits != 1 {
		t.Fatalf("a ready node serves data: %d hits=%d", rec.Code, *hits)
	}
}

// ---- readiness values (what /readyz?scope=serving, the gateway's /_qs/ready and the virtual-IP check see) ----

func TestServingReadinessFollowsTheStartupSteps(t *testing.T) {
	b, _, _ := testBoot()
	chPings := 0
	chUp := func(context.Context) error { chPings++; return nil }
	metaUp := func(context.Context) error { return nil }
	s := newServingReadiness(metaUp, chServingPing(b, chUp), nil)

	// ClickHouse answers a ping but the startup steps are not done: not ready, and the ClickHouse is not even asked.
	r := s.check(context.Background())
	if r.Ready || r.ClickHouse || !r.Metadata || chPings != 0 {
		t.Fatalf("steps pending: %+v pings=%d", r, chPings)
	}
	b.markReady()
	s2 := newServingReadiness(metaUp, chServingPing(b, chUp), nil)
	if r := s2.check(context.Background()); !r.Ready || !r.ClickHouse || chPings != 1 {
		t.Fatalf("steps done: %+v pings=%d", r, chPings)
	}
	// steps done but ClickHouse stops later: not ready (as before this change)
	s3 := newServingReadiness(metaUp, chServingPing(b, func(context.Context) error { return errors.New("down") }), nil)
	if r := s3.check(context.Background()); r.Ready {
		t.Fatalf("a stopped ClickHouse is never serving: %+v", r)
	}
	// the public answer is the same 503 the gateway turned a dead control plane into
	rec := httptest.NewRecorder()
	newServingReadiness(metaUp, chServingPing(testBootNotReady(), chUp), nil).handler(rec, httptest.NewRequest(http.MethodGet, "/readyz?scope=serving", nil))
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "not_ready") {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
}

func testBootNotReady() *chStartup { b, _, _ := testBoot(); return b }

// The startup sequence stays in main(): the schema steps run before the metadata/PostgreSQL block (as always), and nothing in main() calls the old fail-fast directly any more.
func TestMainRunsTheClickHouseStepsThroughTheRetryingRunner(t *testing.T) {
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	s := string(src)
	if strings.Contains(s, "repo.EnsureAggregateTables(context.Background())") || strings.Contains(s, `log.Fatalf("activity aggregate migration failed`) {
		t.Fatal("main() must not run the aggregate migration with an exit on every error: use chStartup")
	}
	i, j := strings.Index(s, "chBoot.Begin("), strings.Index(s, "// Metadata & Asset Contract")
	if i < 0 || j < 0 || i > j {
		t.Fatalf("the ClickHouse steps must be started before the metadata block (Begin at %d, metadata at %d)", i, j)
	}
	for _, want := range []string{"chBoot.WhenReady(func() { repo.StartDashWarmer", "gm.StartDashRollup()", "gm.MigrateConfigFromClickHouse(ctx)", "chDataGate(chBoot, http.DefaultServeMux)", "chServingPing(chBoot, repo.Conn.Ping)"} {
		if !strings.Contains(s, want) {
			t.Errorf("main.go lost: %s", want)
		}
	}
	// StartDashRollup/StartFlagBackfill/MigrateConfig live inside WhenReady
	k := strings.Index(s, "chBoot.WhenReady(func() {\n\t\tgm.StartDashRollup()")
	if k < 0 {
		t.Fatal("the roll-up loops must start through chBoot.WhenReady")
	}
}
