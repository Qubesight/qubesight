// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package ingestallow

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"sync"
	"time"
)

// The daily counters of the sources that send events to the ingestion endpoints (PostgreSQL ingest_source_seen, 039). The worker collects in memory the accepted syslog events (the TCP peer Vector
// wrote), the rejected syslog connections summarized by Vector and the accept/reject decisions of the SNMP listener, and writes them at short
// intervals. "Fetch suggestions" (the addresses that sent in the last 30 days) and the "dropped sources" view are read from this table.

// overflowIP is the bucket where the count is collected when the number of distinct sources in memory exceeds the limit (e.g. a UDP flood with fake source addresses).
const overflowIP = "*"

// maxSeenKeys is the maximum number of distinct (transport, address, day) kept in a write interval.
const maxSeenKeys = 5000

type seenKey struct {
	transport, ip string
	day           string // YYYY-MM-DD (UTC)
}

type seenAgg struct {
	accepted, rejected int64
	first, last        time.Time
	lastRejected       time.Time
}

// SeenRecorder collects the source counters in memory; Flush writes to PostgreSQL. Safe for concurrent use.
type SeenRecorder struct {
	mu   sync.Mutex
	m    map[seenKey]*seenAgg
	node string
	// kick: a rejected source arrived; Run writes the counters without waiting for the interval (after RejectFlushDelay) (2.0.108: the "Rejected sources"
	// card was waiting for allowed traffic or the 30 s interval to come).
	kick chan struct{}
}

// RejectFlushDelay is the time waited before writing after the first rejected record (records in the same flood are collected into a single write).
var RejectFlushDelay = 2 * time.Second

// NewSeenRecorder builds a counter with the node name (informational in the record).
func NewSeenRecorder(node string) *SeenRecorder {
	return &SeenRecorder{m: map[seenKey]*seenAgg{}, node: node, kick: make(chan struct{}, 1)}
}

func (r *SeenRecorder) agg(transport, ip string, at time.Time) *seenAgg {
	if ip == "" {
		ip = "?"
	}
	k := seenKey{transport: transport, ip: ip, day: at.UTC().Format("2006-01-02")}
	a := r.m[k]
	if a == nil {
		if len(r.m) >= maxSeenKeys {
			k.ip = overflowIP
			if a = r.m[k]; a != nil {
				return a
			}
		}
		a = &seenAgg{first: at, last: at}
		r.m[k] = a
	}
	return a
}

// Accept counts n accepted events.
func (r *SeenRecorder) Accept(transport, ip string, n int64, at time.Time) {
	if r == nil || n <= 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	a := r.agg(transport, ip, at)
	a.accepted += n
	if at.Before(a.first) {
		a.first = at
	}
	if at.After(a.last) {
		a.last = at
	}
}

// Reject counts n rejected events (in the range first..last).
func (r *SeenRecorder) Reject(transport, ip string, n int64, first, last time.Time) {
	if r == nil || n <= 0 {
		return
	}
	if first.IsZero() {
		first = last
	}
	if last.IsZero() {
		last = time.Now()
		if first.IsZero() {
			first = last
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	a := r.agg(transport, ip, last)
	a.rejected += n
	if first.Before(a.first) {
		a.first = first
	}
	if last.After(a.last) {
		a.last = last
	}
	if last.After(a.lastRejected) {
		a.lastRejected = last
	}
	if r.kick != nil {
		select {
		case r.kick <- struct{}{}:
		default:
		}
	}
}

// Pending is the number of records waiting to be written (for tests).
func (r *SeenRecorder) Pending() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.m)
}

// Flush adds the collected counters to PostgreSQL (summed for the same day). Counters that cannot be written are written again at the next attempt.
func (r *SeenRecorder) Flush(ctx context.Context, db *sql.DB) error {
	if r == nil || db == nil {
		return nil
	}
	r.mu.Lock()
	batch := r.m
	r.m = map[seenKey]*seenAgg{}
	r.mu.Unlock()
	if len(batch) == 0 {
		return nil
	}
	var failed error
	for k, a := range batch {
		var lastRej any
		if !a.lastRejected.IsZero() {
			lastRej = a.lastRejected.UTC()
		}
		_, err := db.ExecContext(ctx, `INSERT INTO ingest_source_seen (transport, source_ip, day, accepted, rejected, first_seen, last_seen, last_rejected_at, node)
			VALUES ($1, $2, $3::date, $4, $5, $6, $7, $8, $9)
			ON CONFLICT (transport, source_ip, day) DO UPDATE SET
				accepted = ingest_source_seen.accepted + EXCLUDED.accepted,
				rejected = ingest_source_seen.rejected + EXCLUDED.rejected,
				first_seen = LEAST(ingest_source_seen.first_seen, EXCLUDED.first_seen),
				last_seen = GREATEST(ingest_source_seen.last_seen, EXCLUDED.last_seen),
				last_rejected_at = GREATEST(ingest_source_seen.last_rejected_at, EXCLUDED.last_rejected_at),
				node = EXCLUDED.node`,
			k.transport, k.ip, k.day, a.accepted, a.rejected, a.first.UTC(), a.last.UTC(), lastRej, r.node)
		if err != nil {
			failed = err
			r.mu.Lock()
			if cur := r.m[k]; cur != nil {
				cur.accepted += a.accepted
				cur.rejected += a.rejected
				if a.first.Before(cur.first) {
					cur.first = a.first
				}
				if a.last.After(cur.last) {
					cur.last = a.last
				}
				if a.lastRejected.After(cur.lastRejected) {
					cur.lastRejected = a.lastRejected
				}
			} else {
				r.m[k] = a
			}
			r.mu.Unlock()
		}
	}
	return failed
}

// Run writes the counters at every interval and once a day deletes rows older than 40 days; it writes one last time when the context ends.
func (r *SeenRecorder) Run(ctx context.Context, db func() *sql.DB, every time.Duration) {
	if every <= 0 {
		every = 30 * time.Second
	}
	t := time.NewTicker(every)
	defer t.Stop()
	var lastPrune time.Time
	var lastErrLog time.Time
	for {
		select {
		case <-ctx.Done():
			fctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = r.Flush(fctx, db())
			cancel()
			return
		case <-r.kick:
			// Rejected source: written right after a short collection period (the interval is not waited for).
			select {
			case <-ctx.Done():
				continue
			case <-time.After(RejectFlushDelay):
			}
			if d := db(); d != nil {
				fctx, cancel := context.WithTimeout(ctx, 15*time.Second)
				if err := r.Flush(fctx, d); err != nil && time.Since(lastErrLog) > 10*time.Minute {
					lastErrLog = time.Now()
					log.Printf("[ingest-allowlist] could not write the source counters (will retry): %v", err)
				}
				cancel()
			}
		case <-t.C:
			d := db()
			if d == nil {
				continue
			}
			fctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			if err := r.Flush(fctx, d); err != nil && time.Since(lastErrLog) > 10*time.Minute {
				lastErrLog = time.Now()
				log.Printf("[ingest-allowlist] could not write the source counters (will retry): %v", err)
			}
			if time.Since(lastPrune) > 24*time.Hour {
				lastPrune = time.Now()
				_, _ = d.ExecContext(fctx, `DELETE FROM ingest_source_seen WHERE day < (CURRENT_DATE - 40)`)
			}
			cancel()
		}
	}
}

// SeenRow is the period total of a source.
type SeenRow struct {
	Transport      string     `json:"transport"`
	SourceIP       string     `json:"source_ip"`
	Accepted       int64      `json:"accepted"`
	Rejected       int64      `json:"rejected"`
	FirstSeen      time.Time  `json:"first_seen"`
	LastSeen       time.Time  `json:"last_seen"`
	LastRejectedAt *time.Time `json:"last_rejected_at,omitempty"`
}

// SeenSince collects the sources seen since the given moment (transport + address); the most recently seen first.
func SeenSince(ctx context.Context, db *sql.DB, since time.Time, onlyRejected bool, limit int) ([]SeenRow, error) {
	if db == nil {
		return nil, errors.New("ayar veritabanı (PostgreSQL) bağlı değil")
	}
	if limit <= 0 || limit > 2000 {
		limit = 500
	}
	q := `SELECT transport, source_ip, SUM(accepted)::bigint, SUM(rejected)::bigint, MIN(first_seen), MAX(last_seen), MAX(last_rejected_at)
		FROM ingest_source_seen WHERE day >= $1::date GROUP BY transport, source_ip`
	if onlyRejected {
		q += ` HAVING SUM(rejected) > 0 ORDER BY MAX(last_rejected_at) DESC NULLS LAST LIMIT $2`
	} else {
		q += ` ORDER BY MAX(last_seen) DESC LIMIT $2`
	}
	rows, err := db.QueryContext(ctx, q, since.UTC().Format("2006-01-02"), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SeenRow{}
	for rows.Next() {
		var s SeenRow
		var lr sql.NullTime
		if err := rows.Scan(&s.Transport, &s.SourceIP, &s.Accepted, &s.Rejected, &s.FirstSeen, &s.LastSeen, &lr); err != nil {
			return nil, err
		}
		if lr.Valid {
			t := lr.Time.UTC()
			s.LastRejectedAt = &t
		}
		out = append(out, s)
	}
	return out, rows.Err()
}
