// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package chmem

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

const deadStore = "SELECT count() FROM s3('http://localhost:1/qubesight-worm/d=1/x.parquet','a','b','Parquet','x String')"

// cleanArchive: the CI ClickHouse is shared; so that the previous test's statements sent to the dead store (the kill latency in ClickHouse is ~0.7 times the statement's age) do not skew the count.
func cleanArchive(t *testing.T, raw driver.Conn) {
	t.Helper()
	if res := KillArchive(context.Background(), raw, "", 120*time.Second); res.Remaining != 0 {
		t.Fatalf("önceki arşiv ifadeleri temizlenemedi: %+v", res)
	}
	t.Cleanup(func() { KillArchive(context.Background(), raw, "", 120*time.Second) })
}

// While the gate is closed, an archive statement is NEVER sent (four call forms); a non-archive statement is unaffected.
func TestArchiveGateBlocksStatementsWithoutSendingThem(t *testing.T) {
	raw := liveConn(t)
	cleanArchive(t, raw)
	c := Wrap(raw).(*Conn)
	down := errors.New("archive down")
	c.SetArchiveGate(func(context.Context) error { return down })
	ctx := context.Background()
	count := func() uint64 {
		var n uint64
		if err := raw.QueryRow(ctx, "SELECT count() FROM system.processes WHERE query_id LIKE 'qs-arch-%'").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := time.Now()
	var n uint64
	var ns []uint64
	if err := c.QueryRow(ctx, deadStore).Scan(&n); !errors.Is(err, down) {
		t.Fatalf("QueryRow: %v", err)
	}
	if err := c.Select(ctx, &ns, deadStore); !errors.Is(err, down) {
		t.Fatalf("Select: %v", err)
	}
	if _, err := c.Query(ctx, deadStore); !errors.Is(err, down) {
		t.Fatalf("Query: %v", err)
	}
	if err := c.Exec(ctx, "INSERT INTO FUNCTION s3('http://localhost:1/b/x.parquet','a','b','Parquet') SELECT 1"); !errors.Is(err, down) {
		t.Fatalf("Exec: %v", err)
	}
	if d := time.Since(before); d > time.Second {
		t.Fatalf("kapalı kapı anında dönmeli: %s", d)
	}
	if count() != 0 {
		t.Fatal("hiçbir arşiv ifadesi sunucuya gitmemeli")
	}
	var one uint8
	if err := c.QueryRow(ctx, "SELECT 1").Scan(&one); err != nil || one != 1 {
		t.Fatalf("arşiv olmayan ifade kapıdan etkilenmemeli: %v", err)
	}
	// When the gate opens, the statement goes through (and errors/is cut off on a dead store): here we only verify, via the context deadline, that it was sent.
	c.SetArchiveGate(nil)
	sctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := c.QueryRow(sctx, deadStore).Scan(&n); err == nil {
		t.Fatal("ölü depoya giden ifade hata vermeli")
	}
}

// When the gate closes, running archive statements (including those with unbounded contexts) are terminated immediately with KillArchive: when the statement's age is short, the kill finishes within seconds.
func TestKillArchiveEndsRunningStatementsIncludingDeadlineLess(t *testing.T) {
	raw := liveConn(t)
	cleanArchive(t, raw)
	c := Wrap(raw).(*Conn)
	ctx := context.Background() // unbounded context: the guard gives it DefaultArchiveBudget
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() { var n uint64; errs <- c.QueryRow(ctx, deadStore).Scan(&n) }()
	}
	running := func() uint64 {
		var n uint64
		if err := raw.QueryRow(context.Background(), "SELECT count() FROM system.processes WHERE query_id LIKE 'qs-arch-%' AND query LIKE '%localhost:1/qubesight-worm%'").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for dl := time.Now().Add(5 * time.Second); running() < 2 && time.Now().Before(dl); time.Sleep(100 * time.Millisecond) {
	}
	if running() != 2 {
		t.Fatalf("iki arşiv ifadesi çalışmalı (süresiz bağlam da sorgu kimliği alır): %d", running())
	}
	time.Sleep(1500 * time.Millisecond) // so that they do not enter a retry loop
	t0 := time.Now()
	res := KillArchive(ctx, raw, "", 30*time.Second)
	if res.Err != nil || res.Remaining != 0 || time.Since(t0) > 12*time.Second {
		t.Fatalf("kill: %+v (%s)", res, time.Since(t0))
	}
	for i := 0; i < 2; i++ {
		select {
		case err := <-errs:
			if err == nil {
				t.Fatal("öldürülen ifade hata vermeli")
			}
		case <-time.After(10 * time.Second):
			t.Fatal("öldürülen ifadenin istemcisi dönmedi")
		}
	}
	if running() != 0 {
		t.Fatal("ifadeler sunucuda kalmamalı")
	}
}

// Sweeper: kills a registered statement that has exceeded its budget (context deadline + margin); leaves one within budget alone.
func TestSweepArchiveKillsOverBudgetOnly(t *testing.T) {
	raw := liveConn(t)
	cleanArchive(t, raw)
	c := Wrap(raw).(*Conn)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	errc := make(chan error, 1)
	go func() { var n uint64; errc <- c.QueryRow(ctx, deadStore).Scan(&n) }()
	var qid string
	for dl := time.Now().Add(5 * time.Second); qid == "" && time.Now().Before(dl); time.Sleep(100 * time.Millisecond) {
		_ = raw.QueryRow(context.Background(), "SELECT any(query_id) FROM system.processes WHERE query_id LIKE 'qs-arch-%' AND query LIKE '%localhost:1/qubesight-worm%'").Scan(&qid)
	}
	if qid == "" {
		t.Fatal("ifade başlamadı")
	}
	time.Sleep(1200 * time.Millisecond)
	if n, err := SweepArchive(context.Background(), raw); err != nil || n != 0 {
		t.Fatalf("bütçesi dolmamış ifadeye dokunulmamalı: %d %v", n, err)
	}
	inflightMu.Lock()
	inflight[qid] = time.Now().Add(-time.Minute) // as if the budget had expired 1 minute ago
	inflightMu.Unlock()
	n, err := SweepArchive(context.Background(), raw)
	if err != nil || n != 1 {
		t.Fatalf("bütçesini aşan ifade öldürülmeli: %d %v", n, err)
	}
	select {
	case err := <-errc:
		if err == nil {
			t.Fatal("öldürülen ifade hata vermeli")
		}
	case <-time.After(30 * time.Second):
		t.Fatal("süpürgenin öldürdüğü ifadenin istemcisi dönmedi")
	}
}

// A statement probing a candidate store (move node check) is not blocked by the configured store's gate; a context-less statement is (2.0.140 lab: during the "archive is being moved" window
// the gate is closed and the node check could not be sent at all). ClickHouse is not needed: the gate is consulted before the statement is sent.
func TestWithoutArchiveGateSkipsOnlyTheGate(t *testing.T) {
	c := &Conn{}
	down := errors.New("moving")
	c.SetArchiveGate(func(context.Context) error { return down })
	if _, _, err := c.guard(context.Background(), deadStore); !errors.Is(err, down) {
		t.Fatalf("kapalı kapı ifadeyi engellemeli: %v", err)
	}
	ctx, done, err := c.guard(WithoutArchiveGate(context.Background()), deadStore)
	if err != nil {
		t.Fatalf("WithoutArchiveGate kapıyı atlamalı: %v", err)
	}
	if ctx == nil {
		t.Fatal("bağlam dönmeli")
	}
	done()
}

// execCounter: a fake connection that only counts Exec (sending KILL QUERY is counted).
type execCounter struct {
	driver.Conn
	n atomic.Int64
}

func (e *execCounter) Exec(context.Context, string, ...any) error { e.n.Add(1); return nil }

// When done() is called for a finished statement, no KILL QUERY is sent: done first closes stop and then cancels the budget context, and when both channels are ready at once
// select picked at random (KILL half the time even though the statement had finished; a wasted round trip on a real connection, a nil panic in a connectionless test).
func TestGuardDoneNeverSendsKillForACompletedStatement(t *testing.T) {
	fake := &execCounter{}
	c := &Conn{Conn: fake}
	for i := 0; i < 300; i++ {
		_, done, err := c.guard(context.Background(), deadStore)
		if err != nil {
			t.Fatal(err)
		}
		done()
	}
	time.Sleep(300 * time.Millisecond) // so that the goroutines send KILL if there is one
	if n := fake.n.Load(); n != 0 {
		t.Fatalf("biten ifadeler için %d KILL QUERY gönderildi", n)
	}
}
