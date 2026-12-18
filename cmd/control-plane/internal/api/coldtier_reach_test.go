// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/chmem"
	"github.com/qubesight/control-plane/internal/coldtier"
)

// scriptedProbe: returns the results given in order (repeats the last when exhausted); keeps the call count.
type scriptedProbe struct {
	mu      sync.Mutex
	results []coldtier.Health
	calls   int
}

func (p *scriptedProbe) fn(context.Context, coldtier.Config) coldtier.Health {
	p.mu.Lock()
	defer p.mu.Unlock()
	i := p.calls
	p.calls++
	if i >= len(p.results) {
		i = len(p.results) - 1
	}
	return p.results[i]
}

func (p *scriptedProbe) n() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

func okH() coldtier.Health { return coldtier.Health{OK: true} }
func failH(reason string) coldtier.Health {
	return coldtier.Health{Reason: reason, Detail: "boom"}
}

func reachWait(t *testing.T, what string, d time.Duration, cond func() bool) {
	t.Helper()
	for dl := time.Now().Add(d); time.Now().Before(dl); time.Sleep(20 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("zaman aşımı: %s", what)
}

func reachTestService(p *scriptedProbe, kills *atomic.Int32) *ColdTierService {
	s := NewColdTierService(&Assurance{GM: NewGuardiumManager(nil)})
	s.reach.probe = p.fn
	s.reach.kill = func(context.Context) { kills.Add(1) }
	return s
}

var reachCfg = coldtier.Config{Mode: coldtier.ModeExternal, Endpoint: "192.0.2.10:9400", Secure: true, Bucket: "qubesight-worm", AccessKey: "k", SecretKey: "s"}

func makeDue(s *ColdTierService) {
	s.reach.mu.Lock()
	s.reach.lastAt = time.Now().Add(-time.Hour)
	s.reach.mu.Unlock()
}

// State machine: two consecutive failures = closed (confirmed) and kill exactly once; the first failure is "suspect" (no statement is sent but no kill/alarm); one success = open.
func TestReachGateStateMachine(t *testing.T) {
	ctx := context.Background()
	var kills atomic.Int32
	p := &scriptedProbe{results: []coldtier.Health{okH(), failH(coldtier.ReasonTimeout), failH(coldtier.ReasonTimeout), failH(coldtier.ReasonTimeout), okH()}}
	s := reachTestService(p, &kills)

	if d := s.reachCheck(ctx, reachCfg, true); !d.Up || d.Confirmed {
		t.Fatalf("ilk yoklama başarılı: %+v", d)
	}
	// Taze karar bellekten: yeni yoklama yok.
	if s.reachCheck(ctx, reachCfg, true); p.n() != 1 {
		t.Fatalf("taze kararda yeniden yoklama olmamalı: %d", p.n())
	}
	makeDue(s)
	d := s.reachCheck(ctx, reachCfg, true) // 2nd probe: the first failure
	if d.Up || d.Confirmed || d.Reason != coldtier.ReasonTimeout {
		t.Fatalf("ilk başarısızlık: şüpheli (ifade gönderilmez) ama onaylı değil: %+v", d)
	}
	if kills.Load() != 0 {
		t.Fatal("ilk başarısızlıkta kill/kayıt yapılmamalı")
	}
	// The confirming second probe comes by itself (250 ms): closed + exactly one kill.
	reachWait(t, "onaylı kapalı", 3*time.Second, func() bool { d, ok := s.reachCached(); return ok && !d.Up && d.Confirmed })
	reachWait(t, "kill", 2*time.Second, func() bool { return kills.Load() == 1 })
	if s.reach.transitions != 1 {
		t.Fatalf("kapanma geçişi bir kez: %d", s.reach.transitions)
	}
	// A continuing failure does not count as a new closure (the kill is not repeated).
	makeDue(s)
	if d := s.reachCheck(ctx, reachCfg, true); d.Up || !d.Confirmed {
		t.Fatalf("kapalı sürüyor: %+v", d)
	}
	time.Sleep(100 * time.Millisecond)
	if kills.Load() != 1 {
		t.Fatalf("kill yalnız geçişte: %d", kills.Load())
	}
	// A single success = open; since is reset.
	makeDue(s)
	if d := s.reachCheck(ctx, reachCfg, true); !d.Up || d.Confirmed {
		t.Fatalf("tek başarı açar: %+v", d)
	}
}

// A momentary flap (one failure, the confirming probe succeeds) never counts as a closure: no kill.
func TestReachGateSingleFailureDoesNotKill(t *testing.T) {
	ctx := context.Background()
	var kills atomic.Int32
	p := &scriptedProbe{results: []coldtier.Health{okH(), failH(coldtier.ReasonRefused), okH()}}
	s := reachTestService(p, &kills)
	s.reachCheck(ctx, reachCfg, true)
	makeDue(s)
	if d := s.reachCheck(ctx, reachCfg, true); d.Up {
		t.Fatalf("şüpheli iken ifade gönderilmemeli: %+v", d)
	}
	reachWait(t, "onaylayan yoklama", 3*time.Second, func() bool { d, ok := s.reachCached(); return ok && d.Up })
	time.Sleep(200 * time.Millisecond)
	if kills.Load() != 0 || s.reach.transitions != 0 {
		t.Fatalf("dalgalanma kill üretmemeli: kills=%d transitions=%d", kills.Load(), s.reach.transitions)
	}
}

// If there is no store setting/it is off the gate is always open; if the cache is too old the chmem gate does not decide (unknown).
func TestReachGateDisabledAndStale(t *testing.T) {
	var kills atomic.Int32
	p := &scriptedProbe{results: []coldtier.Health{failH(coldtier.ReasonDNS)}}
	s := reachTestService(p, &kills)
	if d := s.reachCheck(context.Background(), coldtier.Config{Mode: coldtier.ModeOff}, true); !d.Up || p.n() != 0 {
		t.Fatalf("kapalı arşiv: %+v çağrı=%d", d, p.n())
	}
	s.reachCheck(context.Background(), reachCfg, true)
	reachWait(t, "onaylı", 3*time.Second, func() bool { d, ok := s.reachCached(); return ok && d.Confirmed })
	gate := s.archiveGateFn()
	err := gate(context.Background())
	if !errors.Is(err, chmem.ErrArchiveUnreachable) || errTextEN(err) == "" {
		t.Fatalf("kapalıyken kapı hata vermeli (iki dilli): %v", err)
	}
	s.reach.mu.Lock()
	s.reach.lastAt = time.Now().Add(-10 * time.Minute)
	s.reach.mu.Unlock()
	if err := gate(context.Background()); err != nil {
		t.Fatalf("eski önbellek karar vermemeli: %v", err)
	}
}

// When the configuration (address/CA) changes the old decision is invalid.
func TestReachGateResetsOnConfigChange(t *testing.T) {
	ctx := context.Background()
	var kills atomic.Int32
	p := &scriptedProbe{results: []coldtier.Health{failH(coldtier.ReasonDNS), failH(coldtier.ReasonDNS), okH()}}
	s := reachTestService(p, &kills)
	s.reachCheck(ctx, reachCfg, true)
	reachWait(t, "onaylı", 3*time.Second, func() bool { d, ok := s.reachCached(); return ok && d.Confirmed })
	other := reachCfg
	other.Endpoint = "192.0.2.11:9400"
	if d := s.reachCheck(ctx, other, true); !d.Up {
		t.Fatalf("yeni adreste eski kapalı karar sürmemeli: %+v", d)
	}
}

// reachForceUp: counts the gate as open in tests that run with fake store endpoints (the gate's own behaviour is tested in the tests in this file).
func reachForceUp(s *ColdTierService) {
	s.reach.probe = func(context.Context, coldtier.Config) coldtier.Health { return coldtier.Health{OK: true} }
}

type persistedReach struct {
	mu   sync.Mutex
	recs []string // endpoint of every persisted record, in order
}

func (p *persistedReach) hook(cfg coldtier.Config, _ coldtier.Health, _ reachDecision, _ bool) {
	p.mu.Lock()
	p.recs = append(p.recs, cfg.Endpoint)
	p.mu.Unlock()
}

func (p *persistedReach) get() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.recs...)
}

// The endpoint changes while a confirming probe of the old endpoint is pending: that probe's result must not re-key the gate or overwrite the record, and the first
// result for the new endpoint must be persisted although the 30 s throttle has just written the old endpoint's record.
func TestReachGateDropsStaleConfirmAfterEndpointChange(t *testing.T) {
	ctx := context.Background()
	var kills atomic.Int32
	pa := &scriptedProbe{results: []coldtier.Health{failH(coldtier.ReasonTimeout)}}
	var pb persistedReach
	s := reachTestService(pa, &kills)
	s.reach.persist = pb.hook
	endpointB := reachCfg
	endpointB.Endpoint = "192.0.2.11:9400"
	s.reach.probe = func(c context.Context, cfg coldtier.Config) coldtier.Health {
		if cfg.Endpoint == endpointB.Endpoint {
			return okH()
		}
		return pa.fn(c, cfg)
	}

	// A: first failure, a confirming probe is scheduled (reachConfirmIn).
	if d := s.reachCheck(ctx, reachCfg, true); d.Up {
		t.Fatalf("A ilk başarısızlık şüpheli olmalı: %+v", d)
	}
	// Switch to B before the confirm fires.
	if d := s.reachCheck(ctx, endpointB, true); !d.Up || d.Endpoint != endpointB.Endpoint {
		t.Fatalf("B açık olmalı: %+v", d)
	}
	// A's late results (the cancelled timer's probe, or one already in flight) arrive now.
	s.reachApply(ctx, reachCfg, failH(coldtier.ReasonTimeout))
	s.reachApply(ctx, reachCfg, failH(coldtier.ReasonTimeout))
	time.Sleep(3 * reachConfirmIn) // no pending confirm may fire for A either
	if n := pa.n(); n != 1 {
		t.Fatalf("A için ikinci yoklama yapılmamalı: %d", n)
	}
	d, ok := s.reachCached()
	if !ok || !d.Up || d.Endpoint != endpointB.Endpoint || d.Confirmed {
		t.Fatalf("kapı B'nin durumunda kalmalı: %+v ok=%v", d, ok)
	}
	s.reach.mu.Lock()
	key, fails := s.reach.key, s.reach.fails
	s.reach.mu.Unlock()
	if key != reachKey(endpointB) || fails != 0 {
		t.Fatalf("kapı anahtarı B olmalı: %q fails=%d", key, fails)
	}
	if kills.Load() != 0 {
		t.Fatal("eski uç noktanın gecikmiş sonucu kapıyı kapatıp kill göndermemeli")
	}
	recs := pb.get()
	if len(recs) != 2 || recs[0] != reachCfg.Endpoint || recs[1] != endpointB.Endpoint {
		t.Fatalf("kayıtlar [A ilk, B] olmalı, A'nın gecikmiş sonucu yazılmamalı: %v", recs)
	}
}

// The stale probe is already IN FLIGHT when the endpoint changes: its result is dropped at apply time and B's state is correct afterwards.
func TestReachGateDropsInFlightProbeOfOldEndpoint(t *testing.T) {
	ctx := context.Background()
	var kills atomic.Int32
	p := &scriptedProbe{results: []coldtier.Health{okH()}}
	var pb persistedReach
	s := reachTestService(p, &kills)
	s.reach.persist = pb.hook
	endpointB := reachCfg
	endpointB.Endpoint = "192.0.2.11:9400"
	started, release := make(chan struct{}), make(chan struct{})
	s.reach.probe = func(c context.Context, cfg coldtier.Config) coldtier.Health {
		if cfg.Endpoint == reachCfg.Endpoint {
			close(started)
			<-release
			return failH(coldtier.ReasonTimeout)
		}
		return okH()
	}
	aDone := make(chan struct{})
	go func() { s.reachRun(ctx, reachCfg); close(aDone) }()
	<-started
	bDone := make(chan struct{})
	go func() { s.reachCheck(ctx, endpointB, true); close(bDone) }() // marks B current, then waits for A's flight
	reachWait(t, "B güncel", 3*time.Second, func() bool {
		s.reach.mu.Lock()
		defer s.reach.mu.Unlock()
		return s.reach.want == reachKey(endpointB)
	})
	close(release)
	<-bDone
	<-aDone
	d := s.reachCheck(ctx, endpointB, true)
	if !d.Up || d.Endpoint != endpointB.Endpoint {
		t.Fatalf("B açık olmalı: %+v", d)
	}
	s.reach.mu.Lock()
	key := s.reach.key
	s.reach.mu.Unlock()
	if key != reachKey(endpointB) {
		t.Fatalf("kapı anahtarı B olmalı: %q", key)
	}
	for _, e := range pb.get() {
		if e != endpointB.Endpoint {
			t.Fatalf("yalnız B'nin kaydı yazılmalı: %v", pb.get())
		}
	}
	if len(pb.get()) == 0 {
		t.Fatal("B'nin ilk sonucu yazılmalı")
	}
}
