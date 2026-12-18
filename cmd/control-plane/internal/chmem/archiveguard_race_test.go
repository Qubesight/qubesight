// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package chmem

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const guardTestQ = "SELECT count() FROM s3('http://x/y','a','b','Parquet','x String')"

func guardFixture(t *testing.T) (*Conn, chan string, *atomic.Int32) {
	t.Helper()
	kills := make(chan string, 8)
	var n atomic.Int32
	c := &Conn{killHook: func(ctx context.Context, qid string) error {
		if ctx.Err() != nil {
			t.Error("KILL must use its own live context")
		}
		n.Add(1)
		kills <- qid
		return nil
	}}
	return c, kills, &n
}

// waitNoKill gives a wrongly-sent KILL time to show up; the guard goroutine decides as soon as done ran, so a short bounded wait is enough.
func waitNoKill(t *testing.T, kills chan string, n *atomic.Int32) {
	t.Helper()
	select {
	case id := <-kills:
		t.Fatalf("unexpected KILL for %s", id)
	case <-time.After(150 * time.Millisecond):
	}
	if n.Load() != 0 {
		t.Fatal("unexpected KILL")
	}
}

func expectKill(t *testing.T, kills chan string, n *atomic.Int32) {
	t.Helper()
	select {
	case id := <-kills:
		if !strings.HasPrefix(id, QueryIDPrefix) {
			t.Fatalf("KILL for unexpected id %q", id)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no KILL sent for a statement whose context ended")
	}
	time.Sleep(100 * time.Millisecond)
	if n.Load() != 1 {
		t.Fatalf("KILL sent %d times, want exactly 1", n.Load())
	}
}

// Context ends first, then the caller's done (the caller wins the race on the deadline error): KILL must still be sent.
func TestArchiveGuardKillsWhenContextEndsBeforeDone(t *testing.T) {
	c, kills, n := guardFixture(t)
	parent, cancel := context.WithCancel(context.Background())
	_, done, err := c.guard(parent, guardTestQ)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	done() // immediately, possibly before the guard goroutine woke
	done()
	expectKill(t, kills, n)
}

// done first, context ends afterwards: the statement completed, no KILL.
func TestArchiveGuardNoKillWhenDoneBeforeContextEnds(t *testing.T) {
	c, kills, n := guardFixture(t)
	parent, cancel := context.WithCancel(context.Background())
	_, done, err := c.guard(parent, guardTestQ)
	if err != nil {
		t.Fatal(err)
	}
	done()
	cancel()
	waitNoKill(t, kills, n)
}

// Success path with a live context, done called twice (defer plus explicit): no KILL.
func TestArchiveGuardNoKillOnSuccessAndDoubleDone(t *testing.T) {
	c, kills, n := guardFixture(t)
	_, done, err := c.guard(context.Background(), guardTestQ)
	if err != nil {
		t.Fatal(err)
	}
	done()
	done()
	waitNoKill(t, kills, n)
}

// A deadline that fires while the caller is still working (rows iteration), then done at the end: exactly one KILL, even when done is called twice.
func TestArchiveGuardKillsWhenDeadlineHitsDuringIteration(t *testing.T) {
	c, kills, n := guardFixture(t)
	parent, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, done, err := c.guard(parent, guardTestQ)
	if err != nil {
		t.Fatal(err)
	}
	<-parent.Done()
	expectKill(t, kills, n)
	done()
	done()
	time.Sleep(100 * time.Millisecond)
	if n.Load() != 1 {
		t.Fatalf("KILL sent %d times, want 1", n.Load())
	}
}

// A statement that does not read the archive is never guarded.
func TestArchiveGuardIgnoresNonArchiveStatements(t *testing.T) {
	c, kills, n := guardFixture(t)
	parent, cancel := context.WithCancel(context.Background())
	_, done, _ := c.guard(parent, "SELECT 1")
	cancel()
	done()
	waitNoKill(t, kills, n)
}

// deadlineOnly reports a deadline but never ends: it models the moment the driver returns on its socket deadline (the same instant) while the
// context's own timer has not yet marked the context done (Err() still nil).
type deadlineOnly struct {
	context.Context
	dl time.Time
}

func (d deadlineOnly) Deadline() (time.Time, bool) { return d.dl, true }

// The caller's done runs after the deadline but before ctx.Err() is set (observed on the lab: the KILL was skipped and the statement ran for ever): KILL must be sent.
func TestArchiveGuardKillsWhenDoneRunsPastTheDeadlineBeforeTheContextIsMarkedDone(t *testing.T) {
	c, kills, n := guardFixture(t)
	parent := deadlineOnly{Context: context.Background(), dl: time.Now().Add(40 * time.Millisecond)}
	_, done, err := c.guard(parent, guardTestQ)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(80 * time.Millisecond)
	if parent.Err() != nil {
		t.Fatal("the fixture context must still report no error")
	}
	done()
	done()
	expectKill(t, kills, n)
}

// A statement that finishes well before its deadline is not killed (the deadline rule must not turn into "always kill").
func TestArchiveGuardNoKillWhenDoneBeforeTheDeadline(t *testing.T) {
	c, kills, n := guardFixture(t)
	parent := deadlineOnly{Context: context.Background(), dl: time.Now().Add(time.Hour)}
	_, done, err := c.guard(parent, guardTestQ)
	if err != nil {
		t.Fatal(err)
	}
	done()
	waitNoKill(t, kills, n)
}
