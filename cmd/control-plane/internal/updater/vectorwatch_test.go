// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/vectorcheck"
)

// fakeVector simulates one Vector container: the config on disk (stamped), the digest Vector has loaded, and its log.
type fakeVector struct {
	mu          sync.Mutex
	cfg         string
	mtime       int64
	loaded      string // qs_cfg Vector exports ("" = no exporter in the loaded config)
	logs        string
	validateErr error
	restarts    int
	execs       []string
	clock       *time.Time
}

func (f *fakeVector) Replicas(ctx context.Context, service string) ([]Replica, error) {
	if service != "vector" {
		return nil, nil
	}
	return []Replica{{ID: "abc123", Name: "qubesight_vector", Service: "vector", State: "running"}}, nil
}

func (f *fakeVector) Exec(ctx context.Context, id string, argv ...string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.execs = append(f.execs, strings.Join(argv, " "))
	if argv[0] == "vector" {
		return "", f.validateErr
	}
	if len(argv) != 3 || argv[0] != "sh" || argv[2] != vectorcheck.ProbeScript {
		return "", fmt.Errorf("unexpected exec %v", argv)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "QSMTIME %d\nQSNOW %d\n", f.mtime, f.clock.Unix())
	if f.loaded != "" {
		fmt.Fprintf(&b, "QSMETRICS ok\nqs_cfg=%q\n", f.loaded)
	} else {
		b.WriteString("QSMETRICS down\n")
	}
	b.WriteString("QSCONFIG\n" + f.cfg)
	return b.String(), nil
}

func (f *fakeVector) Logs(ctx context.Context, id string, tail int) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.logs, nil
}

func (f *fakeVector) Restart(ctx context.Context, id string, grace time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.restarts++
	// a restarted Vector loads what is on disk
	f.loaded = vectorcheck.ConfigHash(f.cfg)
	f.logs = f.clock.UTC().Format(time.RFC3339Nano) + "  INFO vector::config::watcher: Creating configuration file watcher.\n"
	return nil
}

const lockLog = `2026-11-18T09:01:14.2Z ERROR vector::topology::builder: Configuration error. error=Sink "redpanda_out": failed to lock buffer.lock; is another Vector process running and using this buffer?
2026-11-18T09:01:15.9Z ERROR vector::internal_events::process: Reload was not successful. error_code="reload"
`

func newWatchFixture(t *testing.T) (*VectorWatch, *fakeVector, *time.Time, *[]string) {
	t.Helper()
	clock := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	newCfg := string(vectorcheck.Stamp([]byte("# qs-config-hash: " + vectorcheck.Placeholder + "\nsinks:\n  qs_metrics_out: {}\n  redpanda_out: {buffer: disk}\n")))
	oldCfg := string(vectorcheck.Stamp([]byte("# qs-config-hash: " + vectorcheck.Placeholder + "\nsinks:\n  qs_metrics_out: {}\n  redpanda_out: {buffer: memory}\n")))
	f := &fakeVector{cfg: newCfg, mtime: clock.Add(-10 * time.Minute).Unix(), loaded: vectorcheck.ConfigHash(oldCfg), clock: &clock}
	var logged []string
	w := &VectorWatch{Docker: f, Logf: func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }}
	return w, f, &clock, &logged
}

func TestVectorWatchRestartsAfterLockedReload(t *testing.T) {
	w, f, clock, logged := newWatchFixture(t)
	f.logs = lockLog
	ctx := context.Background()
	w.Once(ctx, *clock)
	if f.restarts != 0 {
		t.Fatal("a single stale observation must not restart")
	}
	*clock = clock.Add(time.Minute)
	w.Once(ctx, *clock)
	if f.restarts != 1 {
		t.Fatalf("persistent lock failure must restart Vector once, restarts=%d log=%v", f.restarts, *logged)
	}
	for _, e := range f.execs {
		if strings.HasPrefix(e, "vector validate") {
			t.Fatal("a buffer-lock failure is cured by a restart: no config validation needed")
		}
	}
	// the restarted Vector loaded the file: no further restarts
	for i := 0; i < 5; i++ {
		*clock = clock.Add(time.Minute)
		w.Once(ctx, *clock)
	}
	if f.restarts != 1 {
		t.Fatalf("loaded config must not be restarted again, restarts=%d", f.restarts)
	}
}

func TestVectorWatchValidatesBeforeRestart(t *testing.T) {
	w, f, clock, logged := newWatchFixture(t)
	f.validateErr = errors.New("exit status 78\nerror: bad vrl")
	ctx := context.Background()
	for i := 0; i < 4; i++ {
		w.Once(ctx, *clock)
		*clock = clock.Add(time.Minute)
	}
	if f.restarts != 0 {
		t.Fatal("an invalid configuration must never be restarted into (Vector would not start at all)")
	}
	if len(*logged) == 0 || !strings.Contains((*logged)[0], "doğrulanamadı") {
		t.Fatalf("the refusal must be logged: %v", *logged)
	}
	f.validateErr = nil
	w.Once(ctx, *clock)
	if f.restarts != 1 {
		t.Fatalf("a valid configuration that was not loaded must be restarted into, restarts=%d", f.restarts)
	}
}

func TestVectorWatchLeavesHealthyAndBusyAlone(t *testing.T) {
	w, f, clock, _ := newWatchFixture(t)
	f.loaded = vectorcheck.ConfigHash(f.cfg)
	f.logs = lockLog // an old failure followed by a load that succeeded later (the digest matches)
	ctx := context.Background()
	for i := 0; i < 5; i++ {
		w.Once(ctx, *clock)
		*clock = clock.Add(time.Minute)
	}
	if f.restarts != 0 {
		t.Fatal("Vector running the file on disk must not be restarted")
	}
	f.loaded = "0000000000000000"
	busy := true
	w.Busy = func() bool { return busy }
	for i := 0; i < 5; i++ {
		w.Once(ctx, *clock)
		*clock = clock.Add(time.Minute)
	}
	if f.restarts != 0 {
		t.Fatal("the watch must not touch Vector while an update is running")
	}
	busy = false
	w.Once(ctx, *clock)
	*clock = clock.Add(time.Minute)
	w.Once(ctx, *clock)
	if f.restarts != 1 {
		t.Fatalf("after the update the stale Vector is restarted, restarts=%d", f.restarts)
	}
}

func TestVectorWatchFreshFileWaits(t *testing.T) {
	w, f, clock, _ := newWatchFixture(t)
	f.logs = lockLog
	f.mtime = clock.Add(-20 * time.Second).Unix()
	ctx := context.Background()
	w.Once(ctx, *clock)
	*clock = clock.Add(50 * time.Second)
	w.Once(ctx, *clock)
	if f.restarts != 0 {
		t.Fatal("a configuration written moments ago may still be loading: no restart")
	}
}

func TestKickOnNilWatchIsSafe(t *testing.T) {
	var w *VectorWatch
	w.Kick()
	e := &Engine{}
	e.VectorWatch.Kick()
}
