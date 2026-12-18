// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package chmem

import (
	"context"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// "Memory limit (for user) exceeded" is a different failure from the other two memory errors (code 241 for all three):
//   - (for query) / (total): the query (or the server) really needs more memory than it may use; a lower tier (fewer threads, smaller blocks, earlier spill) helps.
//   - (for user): ClickHouse adds the memory of all running queries of the SAME user. When queries of that user never end (lab, December 14: seven
//     `ALTER TABLE ... DELETE ... mutations_sync = 2` waiting for a mutation that could not run, for up to 34,000 s) the counter keeps what they allocated and drifts
//     up to max_memory_usage_for_user (12 GiB) while the server's real MemoryTracking is 0.85 GiB. From then on every query of the user fails, however small:
//     a lower tier cannot help and every retry only adds the waits (1 s + 3 s + 15 s) to every request.
//
// So when the server-wide memory is low the error is not retried with lower tiers; it is returned as a *UserMemoryStuckError that names the cause and lists the oldest
// running queries of the user (what holds the counter). Nothing is killed automatically.

// UserMemoryStuckError: the per-user memory counter is at its limit while the server is nearly empty.
type UserMemoryStuckError struct {
	Err           error // the ClickHouse error (code 241, "(for user)")
	LimitBytes    uint64
	ServerBytes   uint64 // the server's tracked memory when it was read
	ServerKnown   bool
	Oldest        []LongQuery
	OldestReadErr string
}

// LongQuery: a running query of the same user.
type LongQuery struct {
	ID        string
	Elapsed   time.Duration
	Cancelled bool
	Memory    uint64
	Kind      string
	Text      string
}

func (e *UserMemoryStuckError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "ClickHouse kullanıcı bellek sayacı takıldı: kullanıcı sınırı %s doldu, oysa sunucunun gerçek belleği %s; bellek kademesi düşürmek yardım etmez (uzun süredir bitmeyen aynı kullanıcı sorguları sayacı tutuyor) / "+
		"ClickHouse per-user memory counter stuck: the user limit of %s is reached while the server's real memory is %s; a lower memory tier cannot help (long-running queries of the same user hold the counter)",
		fmtBytes(e.LimitBytes), fmtBytes(e.ServerBytes), fmtBytes(e.LimitBytes), fmtBytes(e.ServerBytes))
	if len(e.Oldest) > 0 {
		b.WriteString("; oldest running queries of the user: ")
		for i, q := range e.Oldest {
			if i > 0 {
				b.WriteString(" | ")
			}
			fmt.Fprintf(&b, "%s %s%s %s", q.ID, q.Elapsed.Round(time.Second), map[bool]string{true: " cancelled", false: ""}[q.Cancelled], short(q.Text, 90))
		}
	}
	if e.Err != nil {
		b.WriteString(": " + short(e.Err.Error(), 200))
	}
	return b.String()
}

func (e *UserMemoryStuckError) Unwrap() error { return e.Err }

// isUserLimit: the error is the per-user memory limit (not the query's or the server's). The text differs by server line: 24.3 says
// "Memory limit (for user) exceeded", 26.8 says "User memory limit exceeded" (reproducer docs/testing/2.0.141/clickhouse-26.8/memory-limit-texts.sql); the exception code is
// 241 for both, and the code alone cannot tell the three counters apart.
func isUserLimit(err error) bool {
	if err == nil || !IsMemoryErr(err) {
		return false
	}
	m := err.Error()
	return strings.Contains(m, "(for user)") || strings.Contains(m, "User memory limit exceeded")
}

var (
	wouldUseRE = regexp.MustCompile(`would use ([0-9.]+) ?(B|KiB|MiB|GiB|TiB)`)
	maximumRE  = regexp.MustCompile(`maximum: ([0-9.]+) ?(B|KiB|MiB|GiB|TiB)`)
)

func parseSize(num, unit string) uint64 {
	f, err := strconv.ParseFloat(num, 64)
	if err != nil {
		return 0
	}
	mul := map[string]float64{"B": 1, "KiB": 1 << 10, "MiB": 1 << 20, "GiB": 1 << 30, "TiB": 1 << 40}[unit]
	return uint64(f * mul)
}

// userLimitOf reads the limit ("maximum: 12.00 GiB") out of the error text; 0 when it is not there.
func userLimitOf(err error) uint64 {
	if m := maximumRE.FindStringSubmatch(err.Error()); m != nil {
		return parseSize(m[1], m[2])
	}
	return 0
}

// userCounterStuck decides from the error and the server's tracked memory whether the user counter is stuck: the limit is reached while the server uses
// less than half of it. serverKnown=false (the server memory could not be read: with the counter at its limit even this tiny query can fail) decides nothing here.
func userCounterStuck(err error, serverBytes uint64, serverKnown bool) (stuck bool, limit uint64) {
	if !isUserLimit(err) {
		return false, 0
	}
	limit = userLimitOf(err)
	if !serverKnown {
		return false, limit
	}
	if limit == 0 {
		return serverBytes < 2<<30, limit
	}
	return serverBytes < limit/2, limit
}

func fmtBytes(n uint64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.2f GiB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	}
	return fmt.Sprintf("%d B", n)
}

// How long a stuck finding is reused without asking the (failing) server again, and how often it is logged.
const (
	stuckReuse = 2 * time.Minute
	stuckLog   = time.Minute
)

type stuckState struct {
	at  time.Time
	err *UserMemoryStuckError
}

var (
	lastStuck   atomic.Pointer[stuckState]
	lastStuckAt atomic.Int64
)

// userMemoryStuck returns a *UserMemoryStuckError when err is the per-user limit and the server is nearly empty; nil otherwise (the caller goes on with the tiers).
// It asks the server two small questions; both may themselves fail while the counter is at its limit, in which case an earlier finding (2 minutes) is reused.
func (c *Conn) userMemoryStuck(ctx context.Context, err error) *UserMemoryStuckError {
	if !isUserLimit(err) {
		return nil
	}
	if s := lastStuck.Load(); s != nil && time.Since(s.at) < stuckReuse {
		cp := *s.err
		cp.Err = err
		return &cp
	}
	pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	var tracked int64
	known := true
	if qerr := c.Conn.QueryRow(pctx, `SELECT value FROM system.metrics WHERE metric = 'MemoryTracking'`).Scan(&tracked); qerr != nil || tracked < 0 {
		known = false
	}
	stuck, limit := userCounterStuck(err, uint64(max(tracked, 0)), known)
	if !stuck {
		return nil
	}
	se := &UserMemoryStuckError{Err: err, LimitBytes: limit, ServerBytes: uint64(tracked), ServerKnown: true}
	se.Oldest, se.OldestReadErr = c.oldestOfUser(pctx)
	lastStuck.Store(&stuckState{at: time.Now(), err: se})
	now := time.Now().UnixNano()
	if prev := lastStuckAt.Load(); now-prev > int64(stuckLog) && lastStuckAt.CompareAndSwap(prev, now) {
		log.Printf("[chmem] ClickHouse user memory counter stuck: limit %s reached while the server's real memory is %s; not retrying with lower tiers. Oldest running queries of this user: %s",
			fmtBytes(limit), fmtBytes(uint64(tracked)), describeOldest(se.Oldest, se.OldestReadErr))
	}
	return se
}

func describeOldest(qs []LongQuery, readErr string) string {
	if len(qs) == 0 {
		if readErr != "" {
			return "(could not be listed: " + short(readErr, 100) + ")"
		}
		return "(none listed)"
	}
	parts := make([]string, 0, len(qs))
	for _, q := range qs {
		parts = append(parts, fmt.Sprintf("%s %s %s", q.ID, q.Elapsed.Round(time.Second), short(q.Text, 90)))
	}
	return strings.Join(parts, " | ")
}

// oldestOfUser lists the five longest-running queries of the current user (what keeps the counter up). Failing to list them is not an error of its own.
func (c *Conn) oldestOfUser(ctx context.Context) ([]LongQuery, string) {
	rows, err := c.Conn.Query(ctx, `SELECT query_id, elapsed, is_cancelled, memory_usage, query_kind, substring(query, 1, 200) FROM system.processes
		WHERE user = currentUser() AND query_id != queryID() ORDER BY elapsed DESC LIMIT 5`)
	if err != nil {
		return nil, err.Error()
	}
	defer rows.Close()
	var out []LongQuery
	for rows.Next() {
		var q LongQuery
		var el float64
		var cancelled uint8
		var mem int64
		if err := rows.Scan(&q.ID, &el, &cancelled, &mem, &q.Kind, &q.Text); err != nil {
			return out, err.Error()
		}
		q.Elapsed, q.Cancelled, q.Memory = time.Duration(el*float64(time.Second)), cancelled != 0, uint64(max(mem, 0))
		out = append(out, q)
	}
	if err := rows.Err(); err != nil {
		return out, err.Error()
	}
	return out, ""
}

// IsUserMemoryStuck reports whether err is (or wraps) the stuck user memory counter finding.
func IsUserMemoryStuck(err error) bool {
	var se *UserMemoryStuckError
	return errors.As(err, &se)
}
