// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package main

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"path"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/qubesight/control-plane/internal/locerr"
)

// 2.0.141 (F-CP1): the control plane must start and serve when this node's ClickHouse is not running.
//
// Before, the schema steps of the startup (additive ALTER, aggregate tables, session metric tables, resolved-metadata column ...) ran in main() and a failure of
// EnsureAggregateTables ended the process (log.Fatalf "refusing partial dashboard counts"). On a cluster whose ClickHouse update stopped half-way (this node's ClickHouse
// container stopped on the old version, the other node already on the new one) the container name "clickhouse" does not resolve, the control plane restarted every
// 0.35 s and the one thing that can start ClickHouse again (the resume of "Update infrastructure") was unreachable: a deadlock.
//
// Now: the steps run once at startup exactly as before (a healthy install sees no difference: same order, same moment, serving starts after them). When a step fails
// because ClickHouse is UNREACHABLE (refused, no such host, timeout, i/o error, Keeper/read-only errors of a replica that is not up) the control plane starts anyway and
// repeats the remaining steps in the background until ClickHouse answers; each step succeeds once and in the same order. A real schema error of a reachable
// ClickHouse keeps the old fail-closed behaviour (the process exits). While the steps are not done the data endpoints answer a clear 503 (chDataGate) and the node
// does not report itself serving (/readyz?scope=serving), so the virtual IP does not move to it; the administrator surface works.

// chStep is one ClickHouse step of the startup. run returns nil when it is done. A failure that chStartupRetryable accepts keeps the step pending; any other failure is
// fatal with the step's message (fatal "" : the step never fails the start, run itself logs).
type chStep struct {
	name  string
	fatal string
	run   func(ctx context.Context) error
}

// chStartup runs the steps and tells the rest of the process whether they are done.
type chStartup struct {
	fatalf func(format string, args ...any)
	logf   func(format string, args ...any)
	// wait is the pause between two background attempts (a test hook); first and max bound it.
	wait         func(d time.Duration)
	first, limit time.Duration

	mu      sync.Mutex
	ready   bool
	drained bool
	waiting []func()
}

func newCHStartup() *chStartup {
	return &chStartup{fatalf: log.Fatalf, logf: log.Printf, wait: time.Sleep, first: 2 * time.Second, limit: 30 * time.Second}
}

// Ready: every step has succeeded; the aggregate tables exist, dashboard numbers may be served.
func (b *chStartup) Ready() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.ready
}

// WhenReady runs fn now when the steps are done, otherwise after them (in the order the calls were made). It is how things that need the schema (the dashboard warm-up,
// the roll-up loops, the one-time settings migration) keep their place in the startup order without blocking it.
func (b *chStartup) WhenReady(fn func()) {
	b.mu.Lock()
	if b.drained {
		b.mu.Unlock()
		fn()
		return
	}
	b.waiting = append(b.waiting, fn)
	b.mu.Unlock()
}

func (b *chStartup) markReady() {
	b.mu.Lock()
	b.ready = true
	for {
		batch := b.waiting
		b.waiting = nil
		if len(batch) == 0 {
			b.drained = true
			b.mu.Unlock()
			return
		}
		b.mu.Unlock()
		for _, fn := range batch {
			fn()
		}
		b.mu.Lock()
	}
}

// pass runs the steps from index from; it returns the index of the first step that failed and could not be passed (len(steps) when all are done). A step without a fatal
// message that fails for another reason than "ClickHouse is not there" is best effort: it is logged and the next step runs.
func (b *chStartup) pass(ctx context.Context, steps []chStep, from int) (int, error) {
	for i := from; i < len(steps); i++ {
		err := steps[i].run(ctx)
		if err == nil {
			continue
		}
		if !chStartupRetryable(err) && steps[i].fatal == "" {
			b.logf("[clickhouse] startup step %s failed (continuing): %v", steps[i].name, err)
			continue
		}
		return i, err
	}
	return len(steps), nil
}

// Begin runs the steps. The first pass is synchronous, so a healthy start is exactly what it was. It returns true when everything is done.
func (b *chStartup) Begin(ctx context.Context, steps []chStep) bool {
	i, err := b.pass(ctx, steps, 0)
	if err == nil {
		b.markReady()
		return true
	}
	if !b.handle(steps[i], err) {
		return false
	}
	b.logf("[clickhouse] this node's ClickHouse is not reachable at startup (%s: %v); the control plane starts anyway (administration works, data screens answer 503) and repeats the schema steps until ClickHouse answers", steps[i].name, err)
	go b.retry(ctx, steps, i)
	return false
}

// handle decides what a failed step means: true = ClickHouse is unavailable, keep going; false = fatal (the process exits through fatalf; in a test it returns).
func (b *chStartup) handle(s chStep, err error) bool {
	if chStartupRetryable(err) {
		return true
	}
	b.fatalf("%s: %v", s.fatal, err)
	return false
}

func (b *chStartup) retry(ctx context.Context, steps []chStep, from int) {
	d := b.first
	for {
		b.wait(d)
		if ctx.Err() != nil {
			return
		}
		i, err := b.pass(ctx, steps, from)
		if err == nil {
			b.logf("[clickhouse] ClickHouse answers; the schema steps are done, data screens are open")
			b.markReady()
			return
		}
		from = i
		if !b.handle(steps[i], err) {
			return
		}
		if d *= 2; d > b.limit {
			d = b.limit
		}
	}
}

// chRetryableCodes are the server exceptions that mean "ClickHouse (or its Keeper) cannot do this now", not "the schema is wrong".
var chRetryableCodes = map[int32]bool{
	159: true, // TIMEOUT_EXCEEDED
	202: true, // TOO_MANY_SIMULTANEOUS_QUERIES
	209: true, // SOCKET_TIMEOUT
	210: true, // NETWORK_ERROR
	225: true, // NO_ZOOKEEPER
	241: true, // MEMORY_LIMIT_EXCEEDED
	242: true, // TABLE_IS_READ_ONLY (a replica whose Keeper session is gone or whose peer is down)
	999: true, // KEEPER_EXCEPTION
}

// chStartupRetryable: the error says ClickHouse is unreachable or temporarily unable (the step is retried), as opposed to a real schema/statement error of a reachable
// server (fail closed). The names do not resolve while the container is stopped (podman/docker DNS), so a DNS failure counts as unreachable.
func chStartupRetryable(err error) bool {
	if err == nil {
		return false
	}
	var ex *clickhouse.Exception
	if errors.As(err, &ex) {
		return chRetryableCodes[ex.Code]
	}
	var netErr net.Error
	var dnsErr *net.DNSError
	var opErr *net.OpError
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF),
		errors.Is(err, syscall.ECONNREFUSED), errors.Is(err, syscall.ECONNRESET), errors.Is(err, syscall.EPIPE), errors.Is(err, syscall.EHOSTUNREACH), errors.Is(err, syscall.ENETUNREACH),
		errors.Is(err, clickhouse.ErrAcquireConnTimeout), errors.Is(err, clickhouse.ErrConnectionClosed),
		errors.As(err, &dnsErr), errors.As(err, &opErr), errors.As(err, &netErr):
		return true
	}
	// The driver wraps some dial failures with fmt.Errorf without %w.
	s := strings.ToLower(err.Error())
	for _, m := range []string{"no such host", "connection refused", "i/o timeout", "connection reset", "broken pipe", "dial tcp", "unexpected eof", "server misbehaving", "temporary failure in name resolution", "network is unreachable", "no route to host"} {
		if strings.Contains(s, m) {
			return true
		}
	}
	return false
}

// ---- data endpoints while the schema steps are not done ----

// chDataPrefixes are the paths whose answer is numbers or rows read from this node's ClickHouse. While the startup steps are not done they answer 503 with a clear text
// instead of empty or partial numbers. Everything else (sign-in, licence, settings, cluster, patch management, "Update infrastructure", health) keeps serving: the
// deny-list is deliberate, a forgotten data path only behaves as it always did when a query fails, a forgotten administration path would again lock the operator out.
var chDataPrefixes = []string{
	"/api/v1/analytics/",
	"/api/v1/pipeline/",
	"/api/v1/analysis/ask",
	"/api/v1/analysis/chat",
	"/api/v1/analysis/investigate",
	"/api/v1/analysis/session-timeline",
	"/api/v1/analysis/signals",
	"/api/v1/analysis/briefing",
	"/api/v1/system/reports/execute",
	"/api/v1/system/unparsed",
	"/api/v1/guardium/reports/execute",
	"/api/v1/guardium/reports/export/",
}

func isCHDataPath(p string) bool {
	clean := strings.ToLower(path.Clean("/" + p))
	for _, pre := range chDataPrefixes {
		if strings.HasSuffix(pre, "/") {
			if strings.HasPrefix(clean, pre) || clean == strings.TrimSuffix(pre, "/") {
				return true
			}
			continue
		}
		if clean == pre || strings.HasPrefix(clean, pre+"/") {
			return true
		}
	}
	return false
}

const (
	chNotReadyTR = "Bu düğümün log veritabanı (ClickHouse) çalışmıyor ya da hazırlanıyor; veri ekranları şimdilik kullanılamıyor. Yönetim ekranları (Sistem ve Küme, Altyapıyı güncelle dahil) açıktır."
	chNotReadyEN = "This node's log database (ClickHouse) is not running or is still being prepared; the data screens are not available for now. The administration screens (System and Cluster, including Update infrastructure) work."
)

// chDataGate answers 503 on the data paths until the startup steps are done.
func chDataGate(boot *chStartup, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !boot.Ready() && isCHDataPath(r.URL.Path) {
			w.Header().Set("Retry-After", "5")
			w.Header().Set("Cache-Control", "no-store")
			locerr.WriteError(w, http.StatusServiceUnavailable, chNotReadyTR, chNotReadyEN)
			return
		}
		next.ServeHTTP(w, r)
	})
}

var errCHStarting = errors.New("the ClickHouse schema steps of the startup are not done")

// chServingPing is the ClickHouse part of the serving view (/readyz?scope=serving, the gateway's /_qs/ready, the virtual-IP check): the node serves data only when ClickHouse
// answers AND the startup steps are done. A node whose ClickHouse is down is therefore not "fit" for the virtual IP, although its control plane runs and serves administration.
func chServingPing(boot *chStartup, ping func(context.Context) error) func(context.Context) error {
	return func(ctx context.Context) error {
		if !boot.Ready() {
			return errCHStarting
		}
		return ping(ctx)
	}
}
